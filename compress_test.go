package bites_test

import (
	"context"
	"math"
	"strings"
	"testing"

	"github.com/nevindra/bites"
)

func TestAMaxBodyOfMaxInt64DecodesAGzipBodyAndOneByteOverASmallOneIsStillA413(t *testing.T) {
	// Compressible, since the compressed bytes are held to MaxBody too (ADR 0044).
	body := `{"cells":["` + strings.Repeat("a", 200) + `","b"]}`
	count := func(_ context.Context, in struct{ Body sheetPaste }) (int, error) { return len(in.Body.Cells), nil }
	srv := startWith(t, func(app *bites.App) {
		app.Public().Post("/nolimit", count, bites.Decompress(), bites.MaxBody(math.MaxInt64))
		app.Public().Post("/exact", count, bites.Decompress(), bites.MaxBody(int64(len(body))))
		app.Public().Post("/over", count, bites.Decompress(), bites.MaxBody(int64(len(body))-1))
	})
	for _, target := range []string{"/nolimit", "/exact"} {
		if r := srv.Do(gzReq(target, gz(t, body), "gzip")); r.Status != 200 || r.Text() != "2" {
			t.Errorf("%s: %d %s, want 200 2", target, r.Status, r.Text())
		}
	}
	if r := srv.Do(gzReq("/over", gz(t, body), "gzip")); r.Status != 413 {
		t.Errorf("one byte over MaxBody: %d %s, want 413", r.Status, r.Text())
	}
}

func TestLimitsMaxBodyOfMaxInt64DecodesAGzipBody(t *testing.T) {
	srv := startWith(t, func(app *bites.App) {
		app.Public().Post("/paste", func(_ context.Context, in struct{ Body sheetPaste }) (int, error) { return len(in.Body.Cells), nil }, bites.Decompress())
	}, func(o *bites.Options) { o.Limits.MaxBody = math.MaxInt64 })
	if r := srv.Do(gzReq("/paste", gz(t, `{"cells":["a"]}`), "gzip")); r.Status != 200 || r.Text() != "1" {
		t.Errorf("%d %s, want 200 1", r.Status, r.Text())
	}
}
