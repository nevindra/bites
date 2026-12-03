package storage_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/storage"
	"github.com/nevindra/bites/modules/storage/storagetest"
)

func TestLocalAndMemoryWithTheirDefaultMaxSizeStoreABodyOfSeveralParts(t *testing.T) {
	storagetest.TestStore(t, func(t *testing.T) storage.Store {
		l, err := storage.NewLocal(t.TempDir(), storage.LocalOptions{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Close() })
		return l
	})
	storagetest.TestStore(t, func(t *testing.T) storage.Store { return storage.NewMemory(storage.MemoryOptions{}) })
}

func TestLocalAndMemoryRefuseAKeyThatIsAlsoAFolder(t *testing.T) {
	ctx := context.Background()
	for name, mk := range map[string]func(*testing.T) storage.Store{"local": newLocal, "memory": newMemory} {
		t.Run(name, func(t *testing.T) {
			s := mk(t)
			if _, err := s.Put(ctx, "a/b.txt", strings.NewReader("x"), storage.PutOptions{Size: 1}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Put(ctx, "a", strings.NewReader("x"), storage.PutOptions{Size: 1}); !errors.Is(err, storage.ErrConflict) {
				t.Errorf("Put of a key that is a folder: %v, want ErrConflict", err)
			}
			if _, err := s.Put(ctx, "a/b.txt/c", strings.NewReader("x"), storage.PutOptions{Size: 1}); !errors.Is(err, storage.ErrConflict) {
				t.Errorf("Put inside an object: %v, want ErrConflict", err)
			}
			if got, err := s.Stat(ctx, "a/b.txt"); err != nil || got.Size != 1 {
				t.Errorf("the object is damaged: %+v, %v", got, err)
			}
			if _, err := s.Stat(ctx, "a/b.txt/c"); !errors.Is(err, storage.ErrNotFound) {
				t.Errorf("Stat inside an object: %v, want ErrNotFound", err)
			}
		})
	}
}

func TestLocalLeavesNoTemporaryFileAndNeverWritesOutsideItsDirectory(t *testing.T) {
	dir := t.TempDir()
	l, err := storage.NewLocal(filepath.Join(dir, "root"), storage.LocalOptions{MaxSize: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	ctx := context.Background()
	l.Put(ctx, "a/ok.txt", strings.NewReader("1234"), storage.PutOptions{Size: 4})
	l.Put(ctx, "a/bad.txt", strings.NewReader("12"), storage.PutOptions{Size: 4}) // fails: too short
	entries, _ := os.ReadDir(filepath.Join(dir, "root", "a"))
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if len(names) != 1 || names[0] != "ok.txt" {
		t.Fatalf("the folder holds %q, want only ok.txt", names)
	}
	// A symbolic link inside the directory that points out is not followed.
	secret := filepath.Join(dir, "secret.txt")
	os.WriteFile(secret, []byte("s3cret"), 0o600)
	if err := os.Symlink(secret, filepath.Join(dir, "root", "link.txt")); err != nil {
		t.Skip("no symbolic links here")
	}
	if _, err := l.Open(ctx, "link.txt"); err == nil {
		t.Fatal("Open followed a link out of the directory")
	}
	if _, err := l.Put(ctx, "link.txt", strings.NewReader("x"), storage.PutOptions{Size: 1}); err == nil {
		if b, _ := os.ReadFile(secret); string(b) != "s3cret" {
			t.Fatalf("Put wrote through the link: %q", b)
		}
	}
}

func TestADirectoryThatCannotBeUsedIsRefusedWithTheReason(t *testing.T) {
	if _, err := storage.NewLocal("", storage.LocalOptions{}); err == nil || !strings.Contains(err.Error(), "dir is empty") {
		t.Errorf("empty dir: %v", err)
	}
	if _, err := storage.NewLocal(t.TempDir(), storage.LocalOptions{MaxSize: -1}); err == nil || !strings.Contains(err.Error(), "MaxSize") {
		t.Errorf("negative MaxSize: %v", err)
	}
	if _, err := storage.NewLocal(t.TempDir(), storage.LocalOptions{Signer: testSigner()}); err == nil || !strings.Contains(err.Error(), "go together") {
		t.Errorf("a Signer without a URL: %v", err)
	}
	if _, err := storage.NewLocal(t.TempDir(), storage.LocalOptions{Signer: testSigner(), URL: "/files/"}); err == nil {
		t.Error("a URL with a trailing slash was accepted")
	}
}

func TestALocalDiskWithNoSignerSaysHowToMakeTemporaryURLs(t *testing.T) {
	p := newLocal(t).(storage.Presigner)
	_, err := p.PresignGet(context.Background(), "a.txt", storage.GetURL{})
	if err == nil || !strings.Contains(err.Error(), "give LocalOptions a Signer") {
		t.Fatalf("PresignGet: %v", err)
	}
}

func TestMemoryTemporaryURLsNameTheKeyTheMethodTheExpiryAndTheSizeOnTheClockItIsGiven(t *testing.T) {
	clk := bitetest.NewClock()
	m := storage.NewMemory(storage.MemoryOptions{Clock: clk})
	g, _ := m.PresignGet(context.Background(), "a/b.png", storage.GetURL{Expires: time.Hour, Attachment: "x/y.png"})
	if !g.Expires.Equal(clk.Now().Add(time.Hour)) || !strings.HasPrefix(g.URL, "memory://a/b.png?") || !strings.Contains(g.URL, "attachment=y.png") || !strings.Contains(g.URL, "method=GET") {
		t.Fatalf("%+v", g)
	}
	p, _ := m.PresignPut(context.Background(), "a/b.png", storage.PutURL{Size: 9})
	if !strings.Contains(p.URL, "size=9") || p.Header["Content-Type"] != "image/png" {
		t.Fatalf("%+v", p)
	}
}

// --- a handler serves and receives a file ---

type getIn struct {
	Path struct{ Key string } // {key...}
}

type putIn struct {
	Path struct{ Key string }
	Body bites.BodyReader
}

func fileApp(store storage.Store) func(a *bites.App) {
	return func(a *bites.App) {
		a.Public() // the application's own Policy goes here
		a.Get("/files/{key...}", func(ctx context.Context, in getIn) (bites.File, error) {
			return storage.Serve(ctx, store, in.Path.Key)
		})
		a.Put("/files/{key...}", func(ctx context.Context, in putIn) (bites.NoContent, error) {
			_, err := store.Put(ctx, in.Path.Key, in.Body, storage.PutOptions{})
			return bites.NoContent{}, err
		}, bites.MaxBody(1<<20))
	}
}

func start(t *testing.T, setup func(*bites.App)) *bitetest.Server {
	t.Helper()
	app := bites.New()
	setup(app)
	return bitetest.Start(t, app)
}

func TestAHandlerServesAStoredObjectWithRangesAndValidators(t *testing.T) {
	for name, mk := range map[string]func(*testing.T) storage.Store{"local": newLocal, "memory": newMemory} {
		t.Run(name, func(t *testing.T) {
			s := mk(t)
			s.Put(context.Background(), "docs/a.txt", strings.NewReader("0123456789"), storage.PutOptions{Size: 10})
			srv := start(t, fileApp(s))
			r := srv.Do(bitetest.Request{Method: "GET", Target: "/files/docs/a.txt"})
			etag := r.Get("etag")
			if r.Status != 200 || r.Text() != "0123456789" || etag == "" || !strings.HasPrefix(r.Get("content-type"), "text/plain") || r.Get("accept-ranges") != "bytes" {
				t.Fatalf("%d %v %q", r.Status, r.Header, r.Text())
			}
			r = srv.Do(bitetest.Request{Method: "GET", Target: "/files/docs/a.txt", Header: map[string][]string{"Range": {"bytes=2-4"}}})
			if r.Status != 206 || r.Text() != "234" {
				t.Fatalf("range: %d %q", r.Status, r.Text())
			}
			r = srv.Do(bitetest.Request{Method: "GET", Target: "/files/docs/a.txt", Header: map[string][]string{"If-None-Match": {etag}}})
			if r.Status != 304 {
				t.Fatalf("If-None-Match: %d", r.Status)
			}
			r = srv.Do(bitetest.Request{Method: "GET", Target: "/files/docs/none.txt"})
			if r.Status != 404 || r.Get("content-type") != "application/problem+json" {
				t.Fatalf("missing: %d %v", r.Status, r.Header)
			}
			r = srv.Do(bitetest.Request{Method: "GET", Target: "/files/docs/.hidden"})
			if r.Status != 400 {
				t.Fatalf("invalid key: %d %s", r.Status, r.Text())
			}
		})
	}
}

func TestAHandlerStreamsAnUploadStraightIntoTheStore(t *testing.T) {
	s := newMemory(t)
	srv := start(t, fileApp(s))
	body := strings.Repeat("abcdefgh", 4000)
	r := srv.Do(bitetest.Request{Method: "PUT", Target: "/files/up/x.bin", Body: []byte(body), Header: map[string][]string{"Content-Type": {"application/octet-stream"}}})
	if r.Status != 204 {
		t.Fatalf("PUT: %d %s", r.Status, r.Text())
	}
	o, err := s.Stat(context.Background(), "up/x.bin")
	if err != nil || o.Size != int64(len(body)) {
		t.Fatalf("Stat = %+v, %v", o, err)
	}
	r = srv.Do(bitetest.Request{Method: "PUT", Target: "/files/up/big.bin", Body: []byte(strings.Repeat("z", 1<<20+5))})
	if r.Status != 413 {
		t.Fatalf("a body over MaxBody: %d, want 413", r.Status)
	}
	if _, err := s.Stat(context.Background(), "up/big.bin"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("a refused upload left an object: %v", err)
	}
}

// A body over the disk's MaxSize through a route with a larger MaxBody is the disk's 413.
func TestAnUploadOverTheDisksMaxSizeIsA413FromTheStore(t *testing.T) {
	s := newMemory(t) // 100 KiB
	srv := start(t, fileApp(s))
	r := srv.Do(bitetest.Request{Method: "PUT", Target: "/files/up/m.bin", Body: []byte(strings.Repeat("z", 200<<10))})
	if r.Status != 413 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

func TestALocalDiskServesAndTakesFilesThroughSignedURLsOfRoutesTheApplicationRegisters(t *testing.T) {
	clk := bitetest.NewClock()
	signer := testSigner()
	l, err := storage.NewLocal(t.TempDir(), storage.LocalOptions{MaxSize: smallMax, Signer: signer, URL: "/files", Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	app := bites.New(bites.WithClock(clk))
	type getQ struct {
		Path  struct{ Key string }
		Query struct{ Attachment string }
	}
	type putQ struct {
		Path  struct{ Key string }
		Query struct{ Size int64 }
		Body  bites.BodyReader
	}
	app.Get("/files/{key...}", func(ctx context.Context, in getQ) (bites.File, error) {
		f, err := storage.Serve(ctx, l, in.Path.Key)
		f.Attachment = in.Query.Attachment
		return f, err
	}, bites.SignedBy(signer), bites.Public())
	app.Put("/files/{key...}", func(ctx context.Context, in putQ) (bites.NoContent, error) {
		_, err := l.Put(ctx, in.Path.Key, in.Body, storage.PutOptions{Size: in.Query.Size})
		return bites.NoContent{}, err
	}, bites.SignedBy(signer), bites.Public(), bites.MaxBody(smallMax))
	srv := bitetest.Start(t, app)

	put, err := l.PresignPut(context.Background(), "in/new file.txt", storage.PutURL{Size: 5})
	if err != nil {
		t.Fatal(err)
	}
	r := srv.Do(bitetest.Request{Method: "PUT", Target: put.URL, Body: []byte("hello")})
	if r.Status != 204 {
		t.Fatalf("PUT %s: %d %s", put.URL, r.Status, r.Text())
	}
	forged := strings.Replace(put.URL, "size=5", "size=6", 1)
	if r := srv.Do(bitetest.Request{Method: "PUT", Target: forged, Body: []byte("hello!")}); r.Status != 403 {
		t.Fatalf("a size the signature does not cover: %d, want 403", r.Status)
	}
	if r := srv.Do(bitetest.Request{Method: "PUT", Target: put.URL, Body: []byte("hello!")}); r.Status != 500 {
		t.Fatalf("a body of another length than the signed size: %d, want the 500 of ErrSizeMismatch", r.Status)
	}
	get, _ := l.PresignGet(context.Background(), "in/new file.txt", storage.GetURL{Expires: time.Minute, Attachment: "saved.txt"})
	r = srv.Do(bitetest.Request{Method: "GET", Target: get.URL})
	if r.Status != 200 || r.Text() != "hello" || !strings.Contains(r.Get("content-disposition"), "saved.txt") {
		t.Fatalf("GET %s: %d %q %v", get.URL, r.Status, r.Text(), r.Header)
	}

	if r := srv.Do(bitetest.Request{Method: "GET", Target: strings.Replace(get.URL, "in/new%20file.txt", "other.txt", 1)}); r.Status != 403 {
		t.Fatalf("a signature of another key: %d, want 403", r.Status)
	}
	clk.Advance(2 * time.Minute)
	if r := srv.Do(bitetest.Request{Method: "GET", Target: get.URL}); r.Status != 410 {
		t.Fatalf("after the expiry: %d, want 410", r.Status)
	}
}

// What memory a large Put and a large Open need: bounded by buffers, not by the object.
func TestAPutAndAnOpenOfALargeObjectHoldOnlyABuffer(t *testing.T) {
	if testing.Short() {
		t.Skip("-short")
	}
	const size = 256 << 20
	l, err := storage.NewLocal(t.TempDir(), storage.LocalOptions{MaxSize: size})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	ctx := context.Background()
	var peak uint64
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		var m runtime.MemStats
		for {
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
				runtime.ReadMemStats(&m)
				peak = max(peak, m.HeapAlloc)
			}
		}
	}()
	runtime.GC()
	var base runtime.MemStats
	runtime.ReadMemStats(&base)
	if _, err := l.Put(ctx, "big.bin", io.LimitReader(patternReader{}, size), storage.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	r, err := l.Open(ctx, "big.bin")
	if err != nil {
		t.Fatal(err)
	}
	n, err := io.Copy(io.Discard, r)
	r.Close()
	close(stop)
	<-done
	if err != nil || n != size {
		t.Fatalf("read %d, %v", n, err)
	}
	grown := int64(peak) - int64(base.HeapAlloc)
	t.Logf("a Put and an Open of %d MiB: heap grew by at most %d KiB", size>>20, grown>>10)
	if grown > 8<<20 {
		t.Fatalf("heap grew by %d bytes for a %d byte object: the object is being held", grown, size)
	}
	_ = fmt.Sprint
}

type patternReader struct{}

func (patternReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = byte(i)
	}
	return len(p), nil
}
