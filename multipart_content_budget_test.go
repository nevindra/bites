package bites

import (
	"bytes"
	"context"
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

type budgetNoRule struct{ FormFile }

type budgetSniffed struct{ FormFile }

func (budgetSniffed) Accept() []string { return []string{"image/png", "image/jpeg"} }

type budgetMeasured struct{ FormFile }

func (budgetMeasured) Accept() []string { return []string{"image/png"} }
func (budgetMeasured) Dimensions() Dimensions {
	return Dimensions{MaxWidth: 4096, MaxHeight: 4096, MinWidth: 8, MinHeight: 8}
}

type budgetNoRuleIn struct {
	Body Multipart[struct{ Pic budgetNoRule }]
}
type budgetSniffedIn struct {
	Body Multipart[struct{ Pic budgetSniffed }]
}
type budgetMeasuredIn struct {
	Body Multipart[struct{ Pic budgetMeasured }]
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
	a := New(WithClock(clock.NewFake(time.Now())), WithLogger(quiet()), WithLimits(Limits{UploadDir: t.TempDir()}))
	a.Public()
	a.Post("/plain", func(context.Context, budgetNoRuleIn) (Text, error) { return Text{Body: "ok"}, nil }, MaxBody(1<<20))
	a.Post("/sniffed", func(context.Context, budgetSniffedIn) (Text, error) { return Text{Body: "ok"}, nil }, MaxBody(1<<20))
	a.Post("/measured", func(context.Context, budgetMeasuredIn) (Text, error) { return Text{Body: "ok"}, nil }, MaxBody(1<<20))
	ln := memconn.Listen(a.Clock())
	go a.Serve(ln)
	t.Cleanup(func() { a.Close() })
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
