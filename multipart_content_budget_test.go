package bites

import (
	"bytes"
	"context"
	"github.com/nevindra/bites/internal/sniff"
	"image"
	"image/png"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/nevindra/bites/internal/clock"
	"github.com/nevindra/bites/internal/memconn"
)

// The cost of checking a file by its content (ADR 0044, ADR 0003).

type budgetNoRuleIn struct {
	Form struct {
		Pic FormFile `validate:"maxsize=512KiB"`
	}
}
type budgetSniffedIn struct {
	Form struct {
		Pic FormFile `validate:"accept=image/png image/jpeg,maxsize=512KiB"`
	}
}
type budgetMeasuredIn struct {
	Form struct {
		Pic FormFile `validate:"accept=image/png,maxsize=512KiB,width=8-4096,height=8-4096"`
	}
}

func budgetPNGForm(path string, w, h int) []byte {
	var img bytes.Buffer
	png.Encode(&img, image.NewRGBA(image.Rect(0, 0, w, h)))
	const b = "budget-boundary"
	body := "--" + b + "\r\nContent-Disposition: form-data; name=\"pic\"; filename=\"a.png\"\r\nContent-Type: image/png\r\n\r\n" + img.String() + "\r\n--" + b + "--\r\n"
	return []byte("POST " + path + " HTTP/1.1\r\nHost: x\r\nContent-Type: multipart/form-data; boundary=" + b +
		"\r\nContent-Length: " + strconv.Itoa(len(body)) + "\r\n\r\n" + body)
}

func TestACheckOfAFilesContentCostsNoAllocationAndItsPixelBoundsCostTheHeaderReader(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	NeedsRuleTags(t)
	a := New(Options{Clock: clock.NewFake(time.Now()), Logger: quiet(), Limits: Limits{UploadDir: t.TempDir()}})

	a.Public().Post("/plain", func(context.Context, budgetNoRuleIn) (Text, error) { return Text{Body: "ok"}, nil }, MaxBody(1<<20))
	a.Public().Post("/sniffed", func(context.Context, budgetSniffedIn) (Text, error) { return Text{Body: "ok"}, nil }, MaxBody(1<<20))
	a.Public().Post("/measured", func(context.Context, budgetMeasuredIn) (Text, error) { return Text{Body: "ok"}, nil }, MaxBody(1<<20))
	ln := memconn.Listen(a.clk)
	go a.Serve(context.Background(), ln)
	t.Cleanup(func() { a.close() })
	c, err := ln.Dial(memconn.Addr{Name: "203.0.113.9:4000"})
	if err != nil {
		t.Fatal(err)
	}
	net_ := net.Conn(c)
	got := func(path string) float64 {
		return keepAlive(t, net_, budgetPNGForm(path, 64, 64), "HTTP/1.1 200 OK")
	}
	plain, sniffed, measured := got("/plain"), got("/sniffed"), got("/measured")
	t.Logf("one PNG of 64 x 64 in memory: %v allocations with no rule, %v with Accept, %v with Accept and Dimensions", plain, sniffed, measured)
	if sniffed != plain {
		t.Errorf("Accept costs %v allocations more than a bare FormFile, want none: the type is named from the window already read", sniffed-plain)
	}
	if want := plain + 5; measured != want {
		t.Errorf("Dimensions costs %v allocations more, want 5 (the reader, the image package's buffered reader and its 4 KiB buffer, and its decoder)", measured-plain)
	}
}

func TestEveryTypeTheSnifferReturnsHasAnExtAndNoOtherTypeHasOne(t *testing.T) {
	for _, ty := range sniff.Types {
		if ext := (FormFile{ContentType: ty}).Ext(); len(ext) < 2 || ext[0] != '.' {
			t.Errorf("Ext of %s = %q, want a dot and a name", ty, ext)
		}
	}
	if len(sniffedExt) != len(sniff.Types) {
		t.Errorf("sniffedExt has %d types, the sniffer %d", len(sniffedExt), len(sniff.Types))
	}
	if got := (FormFile{ContentType: "image/png", DeclaredType: "image/gif", FileName: "a.gif"}).Ext(); got != ".png" {
		t.Errorf("Ext follows what the client declared: %q", got)
	}
	if got := (FormFile{}).Ext(); got != "" {
		t.Errorf("Ext of a FormFile that holds no file = %q", got)
	}
}
