package storage_test

import (
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/storage"
)

func TestPresignPutRefusesZeroSizeAndLocalIncludesContentType(t *testing.T) {
	ctx := context.Background()
	l := storage.NewLocalWith(t.TempDir(), storage.LocalOptions{
		MaxSize: smallMax,
		GetLink: func(key, _ string, _ time.Time) (string, error) { return "/get/" + key, nil },
		PutLink: func(key string, size int64, _ time.Time) (string, error) {
			return "/put/" + key + "?size=" + strconv.FormatInt(size, 10), nil
		},
	})
	defer l.Close()
	m := storage.NewMemory(storage.MemoryOptions{MaxSize: smallMax})
	s := storage.NewS3(storage.S3Options{
		Endpoint:    "https://s3.example.com",
		Region:      "us-east-1",
		Bucket:      "b",
		Credentials: storage.StaticCredentials("a", "s", ""),
		MaxSize:     smallMax,
	})
	for name, p := range map[string]storage.Presigner{"local": l, "memory": m, "s3": s} {
		if _, err := p.PresignPut(ctx, "a.png", storage.PutURL{Size: 0}); err == nil {
			t.Errorf("%s: PresignPut accepted Size: 0", name)
		}
		sg, err := p.PresignPut(ctx, "a.png", storage.PutURL{Size: 5})
		if err != nil {
			t.Fatalf("%s: PresignPut(Size: 5): %v", name, err)
		}
		if sg.Header["Content-Type"] != "image/png" || sg.Header["Content-Length"] != "5" {
			t.Errorf("%s: PresignPut Header = %v, want Content-Type=image/png and Content-Length=5", name, sg.Header)
		}
	}
}

func TestLocalETagChangesOnRapidSameSizeOverwrites(t *testing.T) {
	l := storage.NewLocal(t.TempDir())
	defer l.Close()
	ctx := context.Background()
	prev := ""
	for i := range 20 {
		o, err := l.Put(ctx, "same.txt", strings.NewReader("12345"), storage.PutOptions{Size: 5})
		if err != nil {
			t.Fatal(err)
		}
		if o.ETag == prev {
			t.Fatalf("iteration %d: same-size overwrite kept identical ETag %q", i, o.ETag)
		}
		prev = o.ETag
	}
}

func TestLocalConcurrentPutAndStatKeepConsistentSidecars(t *testing.T) {
	l := storage.NewLocal(t.TempDir())
	defer l.Close()
	ctx := context.Background()
	if _, err := l.Put(ctx, "k.bin", strings.NewReader("init"), storage.PutOptions{
		Size:        4,
		ContentType: "application/octet-stream",
		Metadata:    map[string]string{"v": "0"},
	}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for w := range 4 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			v := strconv.Itoa(id + 1)
			for range 25 {
				if _, err := l.Put(ctx, "k.bin", strings.NewReader("data"), storage.PutOptions{
					Size:        4,
					ContentType: "text/plain",
					Metadata:    map[string]string{"v": v},
				}); err != nil {
					t.Errorf("Put: %v", err)
					return
				}
			}
		}(w)
	}
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				st, err := l.Stat(ctx, "k.bin")
				if err != nil {
					t.Errorf("Stat: %v", err)
					return
				}
				if st.ContentType == "" || st.Metadata["v"] == "" {
					t.Errorf("Stat lost sidecar metadata: %+v", st)
					return
				}
			}
		}()
	}
	wg.Wait()
}

func TestLocalDeletePrunesEmptyDirectoriesSoKeyCanBeReused(t *testing.T) {
	l := storage.NewLocal(t.TempDir())
	defer l.Close()
	ctx := context.Background()

	if _, err := l.Put(ctx, "a/b/c.txt", strings.NewReader("x"), storage.PutOptions{Size: 1}); err != nil {
		t.Fatal(err)
	}
	if err := l.Delete(ctx, "a/b/c.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Put(ctx, "a", strings.NewReader("file"), storage.PutOptions{Size: 4}); err != nil {
		t.Fatalf("Put(\"a\") after Delete(\"a/b/c.txt\") = %v, want nil", err)
	}

	// Concurrent Put and Delete in the same folder do not fail each other.
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(2)
		keyA := "race/a-" + strconv.Itoa(i) + ".txt"
		keyB := "race/b-" + strconv.Itoa(i) + ".txt"
		go func() {
			defer wg.Done()
			if _, err := l.Put(ctx, keyA, strings.NewReader("a"), storage.PutOptions{Size: 1}); err != nil {
				t.Errorf("Put(%s): %v", keyA, err)
			}
		}()
		go func() {
			defer wg.Done()
			if _, err := l.Put(ctx, keyB, strings.NewReader("b"), storage.PutOptions{Size: 1}); err != nil {
				t.Errorf("Put(%s): %v", keyB, err)
			}
			if err := l.Delete(ctx, keyB); err != nil {
				t.Errorf("Delete(%s): %v", keyB, err)
			}
		}()
	}
	wg.Wait()
}

func TestLocalListFiltersInvalidKeysAndCheckAndListHonorContext(t *testing.T) {
	dir := t.TempDir()
	l := storage.NewLocal(dir)
	defer l.Close()
	ctx := context.Background()
	if _, err := l.Put(ctx, "good.txt", strings.NewReader("ok"), storage.PutOptions{Size: 2}); err != nil {
		t.Fatal(err)
	}
	// Place files on disk that violate keyProblem (backslash and control char).
	if err := os.WriteFile(filepath.Join(dir, `bad\name.txt`), []byte("x"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bad\nname.txt"), []byte("x"), 0o640); err != nil {
		t.Fatal(err)
	}
	page, err := l.List(ctx, storage.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Objects) != 1 || page.Objects[0].Key != "good.txt" {
		t.Fatalf("List = %+v, want only good.txt", page.Objects)
	}

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := l.Check(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("Check(canceled) = %v, want context.Canceled", err)
	}
	missing := storage.NewLocal(filepath.Join(t.TempDir(), "does-not-exist"))
	defer missing.Close()
	if _, err := missing.List(canceled, storage.ListOptions{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("List(canceled) on missing dir = %v, want context.Canceled before ready()", err)
	}
}

func TestMemoryPutDoesNotEagerlyAllocateDeclaredSizeAndEscapesPresignKeys(t *testing.T) {
	m := storage.NewMemory(storage.MemoryOptions{MaxSize: 64 << 20})
	ctx := context.Background()

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := m.Put(ctx, "fake.bin", strings.NewReader(""), storage.PutOptions{Size: 64 << 20})
	runtime.ReadMemStats(&after)
	if !errors.Is(err, storage.ErrSizeMismatch) {
		t.Fatalf("Put = %v, want ErrSizeMismatch", err)
	}
	if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 2<<20 {
		t.Fatalf("Put with fake Size=64MiB allocated %d bytes before reading, want capped initial grow", alloc)
	}

	key := "dir/a?foo=1#frag.txt"
	g, err := m.PresignGet(ctx, key, storage.GetURL{})
	if err != nil {
		t.Fatal(err)
	}
	ug, err := url.Parse(g.URL)
	if err != nil || ug.Query().Get("method") != "GET" || ug.Fragment != "" {
		t.Fatalf("PresignGet URL = %q parsed err=%v query=%v frag=%q", g.URL, err, ug.Query(), ug.Fragment)
	}
	p, err := m.PresignPut(ctx, key, storage.PutURL{Size: 5})
	if err != nil {
		t.Fatal(err)
	}
	up, err := url.Parse(p.URL)
	if err != nil || up.Query().Get("method") != "PUT" || up.Query().Get("size") != "5" || up.Fragment != "" {
		t.Fatalf("PresignPut URL = %q parsed err=%v query=%v frag=%q", p.URL, err, up.Query(), up.Fragment)
	}
}

func TestServeInlineSafeUsesExplicitRasterImageAllowlist(t *testing.T) {
	m := storage.NewMemory(storage.MemoryOptions{})
	ctx := context.Background()
	inlineTypes := []string{
		"image/png", "image/jpeg", "image/gif", "image/webp", "image/avif", "image/bmp", "image/x-icon",
		"application/pdf", "video/mp4", "audio/mpeg",
	}
	downloadTypes := []string{
		"image/svg+xml", "image/svg", "image/tiff", "image/vnd.adobe.photoshop", "text/html", "application/javascript",
	}
	for i, ct := range inlineTypes {
		k := "in/" + strconv.Itoa(i) + ".bin"
		if _, err := m.Put(ctx, k, strings.NewReader("x"), storage.PutOptions{Size: 1, ContentType: ct}); err != nil {
			t.Fatal(err)
		}
	}
	for i, ct := range downloadTypes {
		k := "dl/" + strconv.Itoa(i) + ".bin"
		if _, err := m.Put(ctx, k, strings.NewReader("x"), storage.PutOptions{Size: 1, ContentType: ct}); err != nil {
			t.Fatal(err)
		}
	}
	app := bites.New()
	app.Public().Get("/f/{key...}", func(ctx context.Context, in struct {
		Key string `path:"key"`
	}) (bites.File, error) {
		return storage.Serve(ctx, m, in.Key)
	})
	c := bitetest.New(t, app)
	for i, ct := range inlineTypes {
		r := c.Get("/f/in/" + strconv.Itoa(i) + ".bin").Expect(200)
		if r.Get("content-disposition") != "" || r.Get("content-security-policy") != "" {
			t.Errorf("%s should be inline, got headers %v", ct, r.Header)
		}
	}
	for i, ct := range downloadTypes {
		r := c.Get("/f/dl/" + strconv.Itoa(i) + ".bin").Expect(200)
		if !strings.HasPrefix(r.Get("content-disposition"), "attachment") || r.Get("content-security-policy") != "sandbox" {
			t.Errorf("%s should be sandboxed attachment, got headers %v", ct, r.Header)
		}
	}
}
