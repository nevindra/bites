package main

import (
	"bytes"
	"image"
	"image/png"
	"testing"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/storage"
)

const testToken = "test-token"

func newTestClient(t *testing.T) *bitetest.Client {
	t.Helper()
	app := newApp(Config{
		Store:   storage.NewLocal(t.TempDir()),
		Token:   bites.NewSecret(testToken),
		SignKey: bitetest.Key(),
		Clock:   bitetest.NewClock(),
	})
	return bitetest.New(t, app)
}

func smallPNG(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestAPNGIsUploadedAndDownloadedWithTheToken(t *testing.T) {
	c := newTestClient(t).WithHeader("Authorization", "Bearer "+testToken)
	img := smallPNG(t)

	res := c.PostForm("/files", bitetest.Form{"title": "dot", "file": bitetest.File("dot.png", img)}).Expect(201)
	got := bitetest.JSON[Stored](res)
	if got.Title != "dot" || got.ContentType != "image/png" || got.Size != int64(len(img)) {
		t.Fatalf("stored = %+v", got)
	}
	if loc := res.Get("Location"); loc != "/files/"+got.Key {
		t.Fatalf("Location = %q, want /files/%s", loc, got.Key)
	}

	dl := c.Get(res.Get("Location")).Expect(200).ExpectHeader("Content-Type", "image/png")
	if !bytes.Equal(dl.Body, img) {
		t.Fatalf("downloaded %d bytes, not the %d uploaded", len(dl.Body), len(img))
	}
}

func TestATextFileIsA400NamingTheFileField(t *testing.T) {
	c := newTestClient(t).WithHeader("Authorization", "Bearer "+testToken)
	c.PostForm("/files", bitetest.Form{"title": "notes", "file": bitetest.File("notes.png", []byte("just some text"))}).
		ExpectInvalid("form.file")
}

func TestWithoutTheTokenAnUploadAndADownloadAre401(t *testing.T) {
	c := newTestClient(t)
	authed := c.WithHeader("Authorization", "Bearer "+testToken)
	res := authed.PostForm("/files", bitetest.Form{"title": "dot", "file": bitetest.File("dot.png", smallPNG(t))}).Expect(201)

	anon := c.Fresh()
	anon.PostForm("/files", bitetest.Form{"title": "dot", "file": bitetest.File("dot.png", smallPNG(t))}).Expect(401)
	anon.Get(res.Get("Location")).Expect(401)
}

func TestASignedLinkDownloadsWithoutTheTokenAndAnAlteredOneIs403(t *testing.T) {
	c := newTestClient(t)
	authed := c.WithHeader("Authorization", "Bearer "+testToken)
	img := smallPNG(t)
	stored := bitetest.JSON[Stored](authed.PostForm("/files", bitetest.Form{"title": "dot", "file": bitetest.File("dot.png", img)}).Expect(201))

	link := bitetest.JSON[Link](authed.Get("/files/" + stored.Key + "/link").Expect(200))
	anon := c.Fresh()
	dl := anon.Get(link.URL).Expect(200)
	if !bytes.Equal(dl.Body, img) {
		t.Fatalf("the link downloaded %d bytes, not the %d uploaded", len(dl.Body), len(img))
	}
	anon.Get(link.URL + "x").Expect(403)
}
