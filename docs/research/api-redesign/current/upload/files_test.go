package main

import (
	"bytes"
	"image"
	"image/png"
	"mime/multipart"
	"net/textproto"
	"strings"
	"testing"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
)

const token = "s3cret"

func testServer(t *testing.T) *bitetest.Server {
	t.Helper()
	app, err := newApp(Config{StorageDir: t.TempDir(), Token: token, SignKey: bytes.Repeat([]byte{7}, bites.SignKeyLen)})
	if err != nil {
		t.Fatal(err)
	}
	return bitetest.Start(t, app)
}

func smallPNG(t *testing.T) []byte {
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func upload(srv *bitetest.Server, auth, title string, file []byte) bitetest.Response {
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	w.WriteField("title", title)
	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition", `form-data; name="file"; filename="x.png"`)
	h.Set("Content-Type", "image/png")
	part, _ := w.CreatePart(h)
	part.Write(file)
	w.Close()
	hdr := map[string][]string{"Content-Type": {w.FormDataContentType()}}
	if auth != "" {
		hdr["Authorization"] = []string{"Bearer " + auth}
	}
	return srv.Do(bitetest.Request{Method: "POST", Target: "/files", Header: hdr, Body: body.Bytes()})
}

func authed() map[string][]string { return map[string][]string{"Authorization": {"Bearer " + token}} }

func TestAPNGIsUploadedAndDownloaded(t *testing.T) {
	srv := testServer(t)
	img := smallPNG(t)

	r := upload(srv, token, "dot", img)
	if r.Status != 201 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	meta := bitetest.JSON[Meta](t, r)
	if meta.Title != "dot" || meta.ContentType != "image/png" || meta.Size != int64(len(img)) || r.Get("Location") != "/files/"+meta.Key {
		t.Fatalf("%+v %s", meta, r.Get("Location"))
	}

	d := srv.Do(bitetest.Request{Method: "GET", Target: r.Get("Location"), Header: authed()})
	if d.Status != 200 || !bytes.Equal(d.Body, img) || d.Get("Content-Type") != "image/png" {
		t.Fatalf("%d %s", d.Status, d.Get("Content-Type"))
	}
}

func TestAFileThatIsNotAnImageIsA400NamingTheField(t *testing.T) {
	r := upload(testServer(t), token, "notes", []byte("just text"))
	if r.Status != 400 || !strings.Contains(r.Text(), "body.file") {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

func TestARequestWithoutTheTokenIsA401(t *testing.T) {
	srv := testServer(t)
	if r := upload(srv, "", "dot", smallPNG(t)); r.Status != 401 {
		t.Fatalf("upload: %d", r.Status)
	}
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/files/x.png"}); r.Status != 401 {
		t.Fatalf("download: %d", r.Status)
	}
}

func TestASignedLinkDownloadsWithoutATokenAndAnAlteredOneIsA403(t *testing.T) {
	srv := testServer(t)
	img := smallPNG(t)
	meta := bitetest.JSON[Meta](t, upload(srv, token, "dot", img))

	l := srv.Do(bitetest.Request{Method: "GET", Target: "/files/" + meta.Key + "/link", Header: authed()})
	if l.Status != 200 {
		t.Fatalf("%d %s", l.Status, l.Text())
	}
	link := bitetest.JSON[Link](t, l)

	if d := srv.Do(bitetest.Request{Method: "GET", Target: link.URL}); d.Status != 200 || !bytes.Equal(d.Body, img) {
		t.Fatalf("link: %d", d.Status)
	}
	if d := srv.Do(bitetest.Request{Method: "GET", Target: link.URL + "0"}); d.Status != 403 {
		t.Fatalf("altered link: %d", d.Status)
	}
}
