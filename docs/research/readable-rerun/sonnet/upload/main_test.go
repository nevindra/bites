package main

import (
	"bytes"
	"image"
	"image/png"
	"os"
	"strings"
	"testing"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
)

const token = "test-token"

func newClient(t *testing.T) *bitetest.Client {
	t.Helper()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return bitetest.New(t, newApp(root, bites.NewSecret(token), bitetest.Key()))
}

func smallPNG(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 4, 4))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func upload(c *bitetest.Client, name string, data []byte) *bitetest.Response {
	return c.Do(bitetest.Request{Method: "POST", Target: "/files", Form: bitetest.Form{
		"title": "a picture", "file": bitetest.File(name, data),
	}})
}

func TestAPNGIsUploadedAndDownloadedUnchanged(t *testing.T) {
	c := newClient(t)
	data := smallPNG(t)
	authed := c.WithHeader("Authorization", "Bearer "+token)
	r := upload(authed, "pic.png", data).Expect(201)
	stored := bitetest.JSON[Stored](r)
	if stored.Title != "a picture" || stored.ContentType != "image/png" || stored.Size != int64(len(data)) {
		t.Fatalf("stored = %+v", stored)
	}
	loc := r.Get("location")
	if loc != "/files/"+stored.Key {
		t.Fatalf("location = %q", loc)
	}
	got := authed.Get(loc).Expect(200).ExpectHeader("content-type", "image/png")
	if !bytes.Equal(got.Body, data) {
		t.Fatal("downloaded bytes differ")
	}
	authed.Get("/files/missing.png").Expect(404)
}

func TestATextFileIsA400NamingTheFileField(t *testing.T) {
	c := newClient(t).WithHeader("Authorization", "Bearer "+token)
	upload(c, "notes.png", []byte("just some text, not an image")).Expect(400).ExpectInvalid("form.file")
}

func TestWithoutTheTokenUploadAndDownloadAre401(t *testing.T) {
	c := newClient(t)
	upload(c, "pic.png", smallPNG(t)).Expect(401)
	c.Get("/files/anything.png").Expect(401)
}

func TestASignedLinkDownloadsWithoutTheTokenAndAnAlteredOneIsA403(t *testing.T) {
	c := newClient(t)
	data := smallPNG(t)
	authed := c.WithHeader("Authorization", "Bearer "+token)
	stored := bitetest.JSON[Stored](upload(authed, "pic.png", data).Expect(201))

	authed.Get("/files/nothing.png/link").Expect(404)
	link := bitetest.JSON[Link](authed.Get("/files/" + stored.Key + "/link").Expect(200))
	if !strings.HasPrefix(link.URL, "/files/"+stored.Key+"?") || link.Expires.IsZero() {
		t.Fatalf("link = %+v", link)
	}
	got := c.Get(link.URL).Expect(200).ExpectHeader("content-type", "image/png")
	if !bytes.Equal(got.Body, data) {
		t.Fatal("downloaded bytes differ")
	}
	c.Get(link.URL + "x").Expect(403)
}
