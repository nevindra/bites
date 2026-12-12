package bites_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	pngenc "image/png"
	"io"
	"runtime"
	"strings"
	"testing"

	"github.com/nevindra/bites"
)

// The content of a file, not its name or the type the client declared, decides what it is (ADR 0044),
// through the in-memory connections.

type picOut struct {
	Sniffed string `json:"sniffed"`
	Type    string `json:"type"`
	Size    int64  `json:"size"`
}

func startPic(t *testing.T, l bites.Limits) func(string) string {
	t.Helper()
	srv := startMP(t, func(a *bites.App) {
		a.Public().Post("/pic", func(_ context.Context, in struct {
			Form struct {
				// a profile picture: a PNG, a JPEG or a GIF between 20 and 200 pixels each way
				Pic bites.FormFile `validate:"accept=image/png image/jpeg image/gif,maxsize=1MiB,width=20-200,height=20-200"`
			}
		}) (picOut, error) {
			f := in.Form.Pic
			return picOut{f.ContentType, f.DeclaredType, f.Size}, nil
		}, bites.MaxBody(8<<20))
		a.Public().Post("/any", func(_ context.Context, in struct {
			Form struct {
				File bites.FormFile `validate:"maxsize=4MiB"`
			}
		}) (picOut, error) {
			f := in.Form.File
			return picOut{f.ContentType, f.DeclaredType, f.Size}, nil
		}, bites.MaxBody(8<<20))
	}, l)
	return func(raw string) string {
		r := doRaw(t, srv, raw)
		return fmt.Sprintf("%d %s", r.Status, r.Text())
	}
}

func encoded(t *testing.T, kind string, w, h int) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for x := range w {
		img.Set(x, 0, color.RGBA{R: uint8(x), A: 255})
	}
	var b bytes.Buffer
	var err error
	switch kind {
	case "png":
		err = pngenc.Encode(&b, img)
	case "jpeg":
		err = jpeg.Encode(&b, img, nil)
	case "gif":
		err = gif.Encode(&b, img, nil)
	}
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// pngDeclaring is the header of a PNG that declares w by h pixels and holds none: a few dozen bytes
// that would take gigabytes to decode.
func pngDeclaring(w, h uint32) string {
	var ihdr bytes.Buffer
	binary.Write(&ihdr, binary.BigEndian, [2]uint32{w, h})
	ihdr.Write([]byte{8, 2, 0, 0, 0})
	chunk := append([]byte("IHDR"), ihdr.Bytes()...)
	var b bytes.Buffer
	b.WriteString(pngMagic)
	binary.Write(&b, binary.BigEndian, uint32(ihdr.Len()))
	b.Write(chunk)
	binary.Write(&b, binary.BigEndian, crc32.ChecksumIEEE(chunk))
	return b.String()
}

func picRequest(declared, data string) string {
	return mpRequest("/pic", fileField("pic", "p.bin", declared, data)+closing())
}

func TestAFileWhoseContentIsNotInAcceptIsA400NamingBodyCoverAndSayingWhatItIs(t *testing.T) {
	bites.NeedsRuleTags(t)
	srv := startMP(t, mpApp(nil), bites.Limits{})
	// Declared as a PNG, a PDF by its bytes.
	r := doRaw(t, srv, mpRequest("/mp", field("title", "x")+field("price", "1")+fileField("cover", "c.png", "image/png", "%PDF-1.7 hello")+closing()))
	problemAt(t, r, 400, "form.cover", "the file must be image/png or image/jpeg, and its content is application/pdf")
	if strings.Contains(r.Text(), "required") {
		t.Fatalf("a file refused for its content is not also missing: %s", r.Text())
	}
	// Declared as a GIF, a GIF by its bytes: not in this Accept.
	r = doRaw(t, srv, mpRequest("/mp", field("title", "x")+field("price", "1")+fileField("cover", "c.gif", "image/gif", "GIF89a....")+closing()))
	problemAt(t, r, 400, "form.cover", "the file must be image/png or image/jpeg, and its content is image/gif")
	// Plain text, and bytes that match nothing and are not text.
	r = doRaw(t, srv, mpRequest("/mp", field("title", "x")+field("price", "1")+fileField("cover", "c.png", "image/png", "<svg onload=alert(1)/>")+closing()))
	problemAt(t, r, 400, "form.cover", "the file must be image/png or image/jpeg, and its content is text/plain")
	r = doRaw(t, srv, mpRequest("/mp", field("title", "x")+field("price", "1")+fileField("cover", "c.png", "image/png", "\x00\x01\x02")+closing()))
	problemAt(t, r, 400, "form.cover", "the file must be image/png or image/jpeg, and its content is application/octet-stream")
	// An empty file is no image.
	r = doRaw(t, srv, mpRequest("/mp", field("title", "x")+field("price", "1")+fileField("cover", "c.png", "image/png", "")+closing()))
	problemAt(t, r, 400, "form.cover", "the file must be image/png or image/jpeg, and its content is application/octet-stream")
}

func TestAFilesDeclaredTypeAndNameAreNeverChecked(t *testing.T) {
	bites.NeedsRuleTags(t)
	srv := startMP(t, mpApp(nil), bites.Limits{})
	// A PNG by its bytes passes however the client names it.
	for _, declared := range []string{"text/plain", "application/octet-stream", "", "image/gif"} {
		r := doRaw(t, srv, mpRequest("/mp", field("title", "x")+field("price", "1")+fileField("cover", "notes.txt", declared, pngMagic+"x")+closing()))
		if r.Status != 200 {
			t.Fatalf("declared %q: %d %s", declared, r.Status, r.Text())
		}
	}
}

func TestAnImageWildcardAcceptsEveryImageTypeTheSnifferKnowsAndNeitherSvgNorHtml(t *testing.T) {
	bites.NeedsRuleTags(t)
	srv := startMP(t, func(a *bites.App) {
		a.Public().Post("/img", func(_ context.Context, in struct {
			Form struct {
				F bites.FormFile `validate:"accept=image/*,maxsize=512KiB"`
			}
		}) (picOut, error) {
			return picOut{Sniffed: in.Form.F.ContentType}, nil
		}, bites.MaxBody(1<<20))
	}, bites.Limits{})
	for data, want := range map[string]string{
		"RIFF\x00\x00\x00\x00WEBPVP8 ": "image/webp", "\x00\x00\x00\x14ftypavif\x00\x00\x00\x00mif1": "image/avif", "BM\x00\x00\x00\x00\x00\x00\x00\x00\x36\x00\x00\x00": "image/bmp",
	} {
		r := doRaw(t, srv, mpRequest("/img", fileField("f", "a", "x/y", data)+closing()))
		if r.Status != 200 || !strings.Contains(r.Text(), `"sniffed":"`+want+`"`) {
			t.Errorf("%s: %d %s", want, r.Status, r.Text())
		}
	}
	for _, data := range []string{"<svg xmlns='http://www.w3.org/2000/svg'/>", "<!doctype html><script>x</script>"} {
		r := doRaw(t, srv, mpRequest("/img", fileField("f", "a.svg", "image/svg+xml", data)+closing()))
		problemAt(t, r, 400, "form.f", "the file must be image/*, and its content is text/plain")
	}
}

func TestAFilesSniffedTypeIsKeptOnTheFormFileWhetherOrNotTheTypeHasAccept(t *testing.T) {
	bites.NeedsRuleTags(t)
	post := startPic(t, bites.Limits{})
	r := post(mpRequest("/any", fileField("file", "a.dat", "application/x-whatever", "%PDF-1.4")+closing()))
	if r != `200 {"sniffed":"application/pdf","type":"application/x-whatever","size":8}` {
		t.Fatal(r)
	}
	r = post(picRequest("text/plain", encoded(t, "png", 100, 50)))
	if !strings.HasPrefix(r, `200 {"sniffed":"image/png","type":"text/plain","size":`) {
		t.Fatal(r)
	}
}

func TestAnImageOutsideDimensionsIsA400NamingBodyPicAndSayingTheSizeItHas(t *testing.T) {
	bites.NeedsRuleTags(t)
	post := startPic(t, bites.Limits{})
	for _, kind := range []string{"png", "jpeg", "gif"} {
		if r := post(picRequest("image/"+kind, encoded(t, kind, 100, 50))); !strings.HasPrefix(r, `200 {"sniffed":"image/`+kind+`"`) {
			t.Errorf("%s of 100 by 50: %s", kind, r)
		}
		for _, c := range []struct {
			w, h int
			msg  string
		}{
			{201, 50, "the image is 201 pixels wide, at most 200 are allowed"},
			{100, 201, "the image is 201 pixels high, at most 200 are allowed"},
			{19, 50, "the image is 19 pixels wide, at least 20 are required"},
			{100, 19, "the image is 19 pixels high, at least 20 are required"},
		} {
			r := post(picRequest("image/"+kind, encoded(t, kind, c.w, c.h)))
			if !strings.HasPrefix(r, "400 ") || !strings.Contains(r, `"location":"form.pic","message":"`+c.msg+`"`) {
				t.Errorf("%s %dx%d: %s", kind, c.w, c.h, r)
			}
		}
	}
	// The bounds are inclusive.
	for _, wh := range [][2]int{{200, 200}, {20, 20}} {
		if r := post(picRequest("image/png", encoded(t, "png", wh[0], wh[1]))); !strings.HasPrefix(r, "200 ") {
			t.Errorf("%v: %s", wh, r)
		}
	}
}

func TestAnImageThatCannotBeReadIsA400AndNeverDecodedTheHeaderOfAHugeOneIsRefusedBeforeAnyPixelIsAllocated(t *testing.T) {
	bites.NeedsRuleTags(t)
	post := startPic(t, bites.Limits{})
	// The signature of a PNG and nothing after it.
	r := post(picRequest("image/png", pngMagic+"not a png"))
	if !strings.Contains(r, `"message":"the image header cannot be read: the file is not a valid image/png"`) {
		t.Fatal(r)
	}
	// A JPEG that stops after its first bytes.
	if r := post(picRequest("image/jpeg", jpgMagic+"\x00\x10JFIF")); !strings.Contains(r, "the image header cannot be read") {
		t.Fatal(r)
	}
	// A decompression bomb: 60000 by 60000 pixels, which is 14 GB as RGBA, in 33 bytes of header.
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	r = post(picRequest("image/png", pngDeclaring(60000, 60000)))
	runtime.ReadMemStats(&after)
	if !strings.Contains(r, `"message":"the image is 60000 pixels wide, at most 200 are allowed"`) {
		t.Fatal(r)
	}
	if grew := after.TotalAlloc - before.TotalAlloc; grew > 4<<20 {
		t.Fatalf("a header declaring 60000 x 60000 pixels allocated %d bytes: the bound must refuse it before the pixels", grew)
	}
}

func TestAFileOfTheWrongTypeIsNeverKeptNotInMemoryAndNotOnDisk(t *testing.T) {
	bites.NeedsRuleTags(t)
	dir := t.TempDir()
	srv := startMP(t, mpApp(nil), bites.Limits{UploadDir: dir})
	pdf := func(p string) string {
		return field("title", "x") + field("price", "1") + "--" + bnd + "\r\nContent-Disposition: form-data; name=\"cover\"; filename=\"c.png\"\r\nContent-Type: image/png\r\n\r\n" + p
	}
	half := 600 << 10
	// A control: the same file as a PNG is held on disk while its bytes arrive.
	for _, c := range []struct {
		magic string
		spill int
	}{{pngMagic, 1}, {"%PDF-1.7 ", 0}} {
		partial := pdf(c.magic + filler(half))
		total := len(partial) + half + 200
		conn := srv.Conn("203.0.113.9:7000")
		fmt.Fprint(conn, upHead("POST", "/mp", fmt.Sprintf("Content-Length: %d\r\n\r\n", total))+partial)
		mpWaitFor(t, func() bool { return spills(t, dir) == c.spill })
		if c.spill == 0 {
			// Give a late spill the time to show: the file is not on its way to disk.
			runtime.Gosched()
			if n := spills(t, dir); n != 0 {
				t.Fatalf("%d files on disk for a file of the wrong type", n)
			}
		}
		conn.Close()
		mpWaitFor(t, func() bool { return spills(t, dir) == 0 })
	}
}

func TestSniffMediaTypeNamesTheFirstBytesAndYieldsTheWholeFileAgain(t *testing.T) {
	for _, n := range []int{0, 5, 511, 512, 513, 100 << 10} {
		data := pngMagic + filler(n)
		typ, whole, err := bites.SniffMediaType(strings.NewReader(data))
		if err != nil || typ != "image/png" {
			t.Fatalf("%d bytes: %s %v", n, typ, err)
		}
		got, err := io.ReadAll(whole)
		if err != nil || string(got) != data {
			t.Fatalf("%d bytes: the reader yielded %d bytes of %d (%v)", n, len(got), len(data), err)
		}
	}
	if typ, whole, _ := bites.SniffMediaType(strings.NewReader("")); typ != "application/octet-stream" {
		t.Fatalf("an empty reader is %s", typ)
	} else if b, _ := io.ReadAll(whole); len(b) != 0 {
		t.Fatal("an empty reader yielded bytes")
	}
	// An Upload part is sniffed and stored whole.
	srv := startWith(t, func(a *bites.App) {
		a.Public().Post("/up", func(_ context.Context, in struct{ Body bites.Upload }) (picOut, error) {
			var out picOut
			for {
				p, err := in.Body.NextPart()
				if err == io.EOF {
					return out, nil
				}
				if err != nil {
					return out, err
				}
				typ, whole, err := bites.SniffMediaType(p)
				if err != nil {
					return out, err
				}
				n, err := io.Copy(io.Discard, whole)
				out = picOut{Sniffed: typ, Size: n}
				if err != nil {
					return out, err
				}
			}
		}, bites.MaxBody(1<<20))
	})
	data := pngMagic + filler(70<<10)
	r := doRaw(t, srv, upRequest("/up", fileField("f", "a", "text/plain", data)+closing()))
	if want := fmt.Sprintf(`{"sniffed":"image/png","type":"","size":%d}`, len(data)); r.Status != 200 || r.Text() != want {
		t.Fatalf("%d %s want %s", r.Status, r.Text(), want)
	}
}
