package main

import (
	"bytes"
	"image"
	"image/png"
	"strings"
	"testing"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
)

const testToken = "test-token"

func newClient(t *testing.T) *bitetest.Client {
	t.Helper()
	app := newApp(Config{Dir: t.TempDir(), Token: bites.NewSecret(testToken), Key: bitetest.Key()})
	return bitetest.New(t, app)
}

func smallPNG(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 4, 4))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func upload(c *bitetest.Client, name string, data []byte) *bitetest.Response {
	return c.PostForm("/files", bitetest.Form{"title": "dot", "file": bitetest.File(name, data)})
}

func TestUploadAndDownloadWithTheToken(t *testing.T) {
	c := newClient(t)
	api := c.WithHeader("Authorization", "Bearer "+testToken)
	data := smallPNG(t)

	resp := upload(api, "x.png", data).Expect(201)
	got := bitetest.JSON[Stored](resp)
	if got.Title != "dot" || got.ContentType != "image/png" || got.Size != int64(len(data)) || got.Key == "" {
		t.Fatalf("stored = %+v", got)
	}
	for _, key := range []string{`"key":`, `"title":"dot"`, `"content_type":"image/png"`, `"size":`} {
		if !strings.Contains(resp.Text(), key) {
			t.Fatalf("the answer has no %s: %s", key, resp.Text())
		}
	}
	loc := resp.Get("Location")
	if loc != "/files/"+got.Key {
		t.Fatalf("Location = %q, key %q", loc, got.Key)
	}
	dl := api.Get(loc).Expect(200)
	dl.ExpectHeader("Content-Type", "image/png")
	if !bytes.Equal(dl.Body, data) {
		t.Fatal("the downloaded bytes differ")
	}
	api.Get("/files/nope.png").Expect(404)
}

func TestATextFileIsA400NamingTheFileField(t *testing.T) {
	c := newClient(t).WithHeader("Authorization", "Bearer "+testToken)
	upload(c, "x.png", []byte("just some text, claiming to be a png")).ExpectInvalid("body.file")
}

func TestWithoutTheTokenUploadAndDownloadAre401(t *testing.T) {
	c := newClient(t)
	api := c.WithHeader("Authorization", "Bearer "+testToken)
	key := bitetest.JSON[Stored](upload(api, "x.png", smallPNG(t)).Expect(201)).Key

	upload(c, "x.png", smallPNG(t)).Expect(401)
	c.Get("/files/" + key).Expect(401)
	c.Get("/files/" + key + "/link").Expect(401)
	c.WithHeader("Authorization", "Bearer wrong").Get("/files/" + key).Expect(401)
}

func TestASignedLinkDownloadsWithoutTheTokenAndAnAlteredOneIs403(t *testing.T) {
	c := newClient(t)
	api := c.WithHeader("Authorization", "Bearer "+testToken)
	data := smallPNG(t)
	key := bitetest.JSON[Stored](upload(api, "x.png", data).Expect(201)).Key

	api.Get("/files/nope.png/link").Expect(404)
	raw := api.Get("/files/" + key + "/link").Expect(200)
	if !strings.Contains(raw.Text(), `"url":`) || !strings.Contains(raw.Text(), `"expires":`) {
		t.Fatalf("the link answer has no url and expires: %s", raw.Text())
	}
	link := bitetest.JSON[Link](raw)
	if link.URL == "" || link.Expires.IsZero() {
		t.Fatalf("link = %+v", link)
	}
	dl := c.Get(link.URL).Expect(200)
	if !bytes.Equal(dl.Body, data) {
		t.Fatal("the bytes of the signed link differ")
	}
	c.Get(link.URL + "x").Expect(403)
}

func TestAFileOverFiveMiBIsRefused(t *testing.T) {
	c := newClient(t).WithHeader("Authorization", "Bearer "+testToken)
	big := append(smallPNG(t), make([]byte, 5<<20)...)
	upload(c, "big.png", big).Expect(413)
}
