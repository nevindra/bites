//go:build ignore

package main

import (
	"strings"
	"testing"
	"time"

	"bites.dev/bites"
	"bites.dev/bites/bitetest"
	"bites.dev/bites/config"
	"bites.dev/bites/storage"
)

const token = "s3cret"

// The PNG signature is enough for the sniffer.
var png = "\x89PNG\r\n\x1a\n" + strings.Repeat("x", 100)

func start(t *testing.T, opts ...bites.Option) *bitetest.Client {
	app := newApp(storage.Memory(), token, config.TestKey(), opts...)
	c := bitetest.New(t, app)
	c.Header("Authorization", "Bearer "+token)
	return c
}

func upload(c *bitetest.Client, title, content string) *bitetest.Response {
	return c.Post("/images", bitetest.Multipart(
		map[string]string{"title": title},
		bitetest.FilePart{Field: "image", Name: "a.png", Data: []byte(content)},
	))
}

func TestUploadingAPngAnswers201WithALocationToTheFile(t *testing.T) {
	c := start(t)
	res := upload(c, "cat", png).Expect(201)
	meta := bitetest.Body[Meta](res)
	if meta.ContentType != "image/png" || !strings.HasSuffix(meta.Key, ".png") || meta.Size != int64(len(png)) {
		t.Fatalf("meta = %+v", meta)
	}
	if res.Header("Location") != "/files/"+meta.Key {
		t.Fatalf("location = %q", res.Header("Location"))
	}
}

func TestAFileThatIsNotAnImageIsA400NamingFormImage(t *testing.T) {
	c := start(t)
	upload(c, "cat", "just text").Problem(400).HasLocation("form.image")
}

func TestAFileOver5MiBIsA413(t *testing.T) {
	c := start(t)
	upload(c, "big", png+strings.Repeat("x", 5<<20)).Problem(413)
}

func TestAMissingTitleIsA400NamingFormTitle(t *testing.T) {
	c := start(t)
	c.Post("/images", bitetest.Multipart(nil,
		bitetest.FilePart{Field: "image", Name: "a.png", Data: []byte(png)},
	)).Problem(400).HasLocation("form.title")
}

func TestUploadNeedsTheBearerToken(t *testing.T) {
	c := start(t)
	c.Header("Authorization", "")
	upload(c, "cat", png).Problem(401)
}

func TestDownloadHonoursARange(t *testing.T) {
	c := start(t)
	meta := bitetest.Body[Meta](upload(c, "cat", png).Expect(201))
	res := c.Get("/files/"+meta.Key, bitetest.Header("Range", "bytes=0-7")).Expect(206)
	if string(res.Body()) != png[:8] || res.Header("ETag") == "" {
		t.Fatalf("body %q etag %q", res.Body(), res.Header("ETag"))
	}
	c.Get("/files/"+meta.Key, bitetest.Header("If-None-Match", res.Header("ETag"))).Expect(304)
}

func TestAMissingFileIs404(t *testing.T) {
	c := start(t)
	c.Get("/files/nope.png").Problem(404)
	c.Get("/images/nope.png/link").Problem(404)
}

func TestASignedLinkDownloadsWithoutTheTokenUntilItExpires(t *testing.T) {
	clk := bitetest.NewClock(time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC))
	c := start(t, bites.WithClock(clk))
	meta := bitetest.Body[Meta](upload(c, "cat", png).Expect(201))
	link := bitetest.Body[Link](c.Get("/images/" + meta.Key + "/link").Expect(200))

	anon := c.Fresh() // same app, no default headers, no cookies
	anon.Get(link.URL).Expect(200)
	anon.Get(strings.Replace(link.URL, "sig=", "sig=0", 1)).Problem(403) // tampered
	anon.Get("/files/" + meta.Key).Problem(401)                          // no token, no signature

	clk.Advance(11 * time.Minute)
	anon.Get(link.URL).Problem(403) // expired
}
