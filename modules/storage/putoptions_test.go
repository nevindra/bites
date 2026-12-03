package storage_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/storage"
)

func TestAHandlerServesTheContentTypeAndCacheControlStoredWithTheObject(t *testing.T) {
	for name, mk := range map[string]func(*testing.T) storage.Store{"local": newLocal, "memory": newMemory} {
		t.Run(name, func(t *testing.T) {
			s := mk(t)
			ctx := context.Background()
			// The key says .txt, the stored type says otherwise: the stored type wins.
			s.Put(ctx, "docs/a.txt", strings.NewReader("<b>hi</b>"), storage.PutOptions{ContentType: "text/html; charset=utf-8", CacheControl: "public, max-age=60"})
			srv := start(t, fileApp(s))
			r := srv.Do(bitetest.Request{Method: "GET", Target: "/files/docs/a.txt"})
			if r.Status != 200 || r.Get("content-type") != "text/html; charset=utf-8" || r.Get("cache-control") != "public, max-age=60" {
				t.Fatalf("%d content-type %q cache-control %q", r.Status, r.Get("content-type"), r.Get("cache-control"))
			}
		})
	}
}

func TestALocalObjectPutByHandHasNoStoredTypeSoFileSendsTheTypeOfItsExtension(t *testing.T) {
	dir := t.TempDir()
	l, err := storage.NewLocal(dir, storage.LocalOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := os.WriteFile(filepath.Join(dir, "hand.png"), []byte("png"), 0o640); err != nil {
		t.Fatal(err)
	}
	o, err := l.Stat(context.Background(), "hand.png")
	if err != nil || o.ContentType != "" {
		t.Fatalf("Stat = %+v, %v; want no stored type", o, err)
	}
	r := start(t, fileApp(l)).Do(bitetest.Request{Method: "GET", Target: "/files/hand.png"})
	if r.Status != 200 || r.Get("content-type") != "image/png" {
		t.Fatalf("%d %q", r.Status, r.Get("content-type"))
	}
}

func TestALocalSidecarIsHiddenFromListingsGoneWithItsObjectAndIgnoredWhenItDescribesAnotherObject(t *testing.T) {
	dir := t.TempDir()
	l, err := storage.NewLocal(dir, storage.LocalOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	ctx := context.Background()
	if _, err := l.Put(ctx, "a/b.bin", strings.NewReader("one"), storage.PutOptions{ContentType: "application/x-one", Metadata: map[string]string{"k": "v"}}); err != nil {
		t.Fatal(err)
	}
	sidecar := filepath.Join(dir, ".meta", "a", ".b.bin.json")
	if _, err := os.Stat(sidecar); err != nil {
		t.Fatalf("the sidecar is not where the package doc says: %v", err)
	}
	pg, err := l.List(ctx, storage.ListOptions{})
	if err != nil || len(pg.Objects) != 1 || pg.Objects[0].Key != "a/b.bin" || pg.Objects[0].ContentType != "" {
		t.Fatalf("List = %+v, %v; want the object alone, with no stored field", pg, err)
	}
	// A file replaced by hand: the sidecar described the old one and is not believed.
	if err := os.WriteFile(filepath.Join(dir, "a", "b.bin"), []byte("replaced by hand, longer"), 0o640); err != nil {
		t.Fatal(err)
	}
	if o, err := l.Stat(ctx, "a/b.bin"); err != nil || o.ContentType != "" || o.Metadata != nil {
		t.Fatalf("Stat = %+v, %v; want no stored type for an object the sidecar does not describe", o, err)
	}
	if err := l.Delete(ctx, "a/b.bin"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(sidecar); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the sidecar outlived its object: %v", err)
	}
}
