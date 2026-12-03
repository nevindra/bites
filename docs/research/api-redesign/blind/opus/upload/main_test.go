//go:build ignore

package main

import (
	"bytes"
	"image"
	"image/png"
	"strings"
	"testing"

	"bites.dev/bites/bitetest"
	"bites.dev/storage"
)

const token = "test-token"

var signKey = bytes.Repeat([]byte{3}, 32)

func tinyPNG(t *testing.T) []byte {
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 8, 8))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func start(t *testing.T) *bitetest.Client {
	store, err := storage.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return bitetest.New(t, newApp(store, token, signKey)).WithHeader("Authorization", "Bearer "+token)
}

func TestUpload(t *testing.T) {
	c := start(t)
	img := tinyPNG(t)

	var meta FileMeta
	var location string

	t.Run("an image is a 201 with its Location", func(t *testing.T) {
		res := c.PostForm("/files", bitetest.Form{
			"title": "a dot",
			"file":  bitetest.File("dot.png", img),
		}).Expect(t, 201)
		res.JSON(t, &meta)
		location = res.Header.Get("Location")
		if meta.ContentType != "image/png" || !strings.HasSuffix(meta.Key, ".png") || location != "/files/"+meta.Key {
			t.Errorf("meta is %+v, Location %q", meta, location)
		}
	})

	t.Run("the file is served whole and by range", func(t *testing.T) {
		res := c.Get(location).Expect(t, 200)
		if !bytes.Equal(res.Body, img) || res.Header.Get("Content-Type") != "image/png" {
			t.Errorf("served %d bytes as %q", len(res.Body), res.Header.Get("Content-Type"))
		}
		res = c.WithHeader("Range", "bytes=0-3").Get(location).Expect(t, 206)
		if !bytes.Equal(res.Body, img[:4]) {
			t.Errorf("range is %x", res.Body)
		}
	})

	t.Run("a text file is a 400 naming form.file", func(t *testing.T) {
		c.PostForm("/files", bitetest.Form{
			"title": "notes",
			"file":  bitetest.File("notes.png", []byte("just some text")),
		}).Expect(t, 400).Problem(t).WantField(t, "form.file")
	})

	t.Run("a file over 5 MiB is a 413", func(t *testing.T) {
		big := append(tinyPNG(t), make([]byte, 5<<20)...)
		c.PostForm("/files", bitetest.Form{"title": "big", "file": bitetest.File("big.png", big)}).Expect(t, 413)
	})

	t.Run("a request without the token is a 401", func(t *testing.T) {
		c.WithHeader("Authorization", "").Get(location).Expect(t, 401)
	})

	t.Run("a signed link works without the token until it is changed", func(t *testing.T) {
		var link Link
		c.Get(location+"/link").Expect(t, 200).JSON(t, &link)

		anon := c.WithHeader("Authorization", "")
		anon.Get(link.URL).Expect(t, 200)
		anon.Get(strings.Replace(link.URL, meta.Key, "other.png", 1)).Expect(t, 403)
	})

	t.Run("a link to a missing file is a 404", func(t *testing.T) {
		c.Get("/files/missing.png/link").Expect(t, 404)
	})
}
