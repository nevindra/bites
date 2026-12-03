//go:build ignore

package main

import (
	"bytes"
	"image"
	"image/png"
	"testing"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
)

const token = "s3cret"

func newClient(t *testing.T) *bitetest.Client {
	return bitetest.New(t, newApp(Settings{StorageDir: t.TempDir(), Token: bites.NewSecret(token), SignKey: bitetest.Key()}))
}

func smallPNG(t *testing.T) []byte {
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func upload(c *bitetest.Client, title string, file []byte) *bitetest.Response {
	return c.PostForm("/files", bitetest.Form{"title": title, "file": bitetest.File("x.png", file)})
}

func TestAPNGIsUploadedAndDownloaded(t *testing.T) {
	c := newClient(t).WithHeader("Authorization", "Bearer "+token)
	img := smallPNG(t)
	r := upload(c, "dot", img).Expect(201)
	meta := bitetest.JSON[Meta](r)
	if meta.Title != "dot" || meta.ContentType != "image/png" || meta.Size != int64(len(img)) {
		t.Fatalf("%+v", meta)
	}
	r.ExpectHeader("Location", "/files/"+meta.Key)
	d := c.Get(r.Get("Location")).Expect(200).ExpectHeader("Content-Type", "image/png")
	if !bytes.Equal(d.Body, img) {
		t.Fatal("the downloaded bytes differ")
	}
}

func TestAFileThatIsNotAnImageIsA400NamingTheField(t *testing.T) {
	c := newClient(t).WithHeader("Authorization", "Bearer "+token)
	upload(c, "notes", []byte("just text")).ExpectInvalid("body.file")
}

func TestARequestWithoutTheTokenIsA401(t *testing.T) {
	c := newClient(t)
	upload(c, "dot", smallPNG(t)).Expect(401)
	c.Get("/files/x.png").Expect(401)
}

func TestASignedLinkDownloadsWithoutATokenAndAnAlteredOneIsA403(t *testing.T) {
	c := newClient(t)
	authed := c.WithHeader("Authorization", "Bearer "+token)
	img := smallPNG(t)
	meta := bitetest.JSON[Meta](upload(authed, "dot", img).Expect(201))
	link := bitetest.JSON[Link](authed.Get("/files/" + meta.Key + "/link").Expect(200))

	if d := c.Get(link.URL).Expect(200); !bytes.Equal(d.Body, img) {
		t.Fatal("the linked bytes differ")
	}
	c.Get(link.URL + "0").Expect(403)
}
