package storage_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/seal"
	"github.com/nevindra/bites/storage"
	"github.com/nevindra/bites/storage/storagetest"
)

func TestLocalAndMemoryWithTheirDefaultMaxSizeStoreABodyOfSeveralParts(t *testing.T) {
	storagetest.TestStore(t, func(t *testing.T) storage.Store {
		l := storage.NewLocal(t.TempDir())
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
	if err := os.Mkdir(filepath.Join(dir, "root"), 0o750); err != nil {
		t.Fatal(err)
	}
	l := storage.NewLocalWith(filepath.Join(dir, "root"), storage.LocalOptions{MaxSize: 1 << 20})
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

func recoverPanic(f func()) (msg string) {
	defer func() {
		if r := recover(); r != nil {
			msg, _ = r.(string)
		}
	}()
	f()
	return ""
}

func TestALocalDiskThatCannotWorkIsRefusedAtRegistrationNamingTheLine(t *testing.T) {
	link := func(string, string, time.Time) (string, error) { return "/x", nil }
	putLink := func(string, int64, time.Time) (string, error) { return "/x", nil }
	for name, tc := range map[string]struct {
		build func()
		want  string
	}{
		"an empty dir":       {func() { storage.NewLocal("") }, "storage.NewLocal: dir is empty"},
		"an empty dir, with": {func() { storage.NewLocalWith("", storage.LocalOptions{}) }, "storage.NewLocalWith: dir is empty"},
		"a negative MaxSize": {func() { storage.NewLocalWith("d", storage.LocalOptions{MaxSize: -1}) }, "MaxSize -1 is negative"},
		"a GetLink alone": {func() {
			storage.NewLocalWith("d", storage.LocalOptions{GetLink: func(string, string, time.Time) (string, error) { return "", nil }})
		}, "GetLink and PutLink go together"},
		"a PutLink alone": {func() { storage.NewLocalWith("d", storage.LocalOptions{PutLink: putLink}) }, "GetLink and PutLink go together"},
		"both links are fine": {func() {
			storage.NewLocalWith("d", storage.LocalOptions{GetLink: func(string, string, time.Time) (string, error) { return "", nil }, PutLink: putLink})
		}, ""},
	} {
		_ = link
		msg := recoverPanic(tc.build)
		switch {
		case tc.want == "" && msg != "":
			t.Errorf("%s: panic %q", name, msg)
		case tc.want != "" && (!strings.Contains(msg, tc.want) || !strings.Contains(msg, "\n\tregistered at storage/handlers_test.go:")):
			t.Errorf("%s: panic %q, want it to hold %q and the line of the call", name, msg, tc.want)
		}
	}
}

func TestALocalDiskWhoseDirectoryIsMissingFailsItsCheckNamingTheDirectoryAndEveryCallSaysTheSame(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "uploads")
	l := storage.NewLocal(dir) // touches nothing: the directory does not exist yet
	defer l.Close()
	err := l.Check(context.Background())
	if err == nil || !strings.Contains(err.Error(), dir) || !strings.Contains(err.Error(), "does not exist") || !strings.Contains(err.Error(), "mkdir -p") {
		t.Fatalf("Check = %v, want it to name the directory and say to create it", err)
	}
	if _, statErr := os.Stat(dir); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("Check created the directory: %v", statErr)
	}
	_, err = l.Put(context.Background(), "a.txt", strings.NewReader("x"), storage.PutOptions{})
	var e *storage.Error
	if !errors.As(err, &e) || e.Sent || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("Put = %v, want a refused call that says the directory is missing", err)
	}
	if err := os.Mkdir(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := l.Check(context.Background()); err != nil {
		t.Fatalf("Check after the directory was made = %v", err)
	}
	if _, err := l.Put(context.Background(), "a.txt", strings.NewReader("x"), storage.PutOptions{}); err != nil {
		t.Fatalf("Put after the directory was made = %v", err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".put-*")); len(left) != 0 {
		t.Fatalf("Check left %v behind", left)
	}
}

func TestALocalDiskInADirectoryThatCannotBeWrittenFailsItsCheck(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes to a read-only directory: run as another user to run this test")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o700)
	l := storage.NewLocal(dir)
	defer l.Close()
	if err := l.Check(context.Background()); err == nil || !strings.Contains(err.Error(), "cannot be written") {
		t.Fatalf("Check = %v, want it to say the directory cannot be written", err)
	}
}

func TestAnAppThatManagesALocalDiskWithAMissingDirectoryDoesNotStartAndOneWithTheDirectoryDoes(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "uploads")
	start := func() error {
		app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
		l := storage.NewLocal(dir)
		app.Manage(l)
		ctx, cancel := context.WithCancel(context.Background())
		go func() { time.Sleep(200 * time.Millisecond); cancel() }()
		return app.ListenAndServe(ctx, "127.0.0.1:0")
	}
	err := start()
	if err == nil || !strings.Contains(err.Error(), dir) || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("ListenAndServe with a missing directory = %v, want a refused start naming %s", err, dir)
	}
	if _, statErr := os.Stat(dir); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("the start created the directory: %v", statErr)
	}
	if err := os.Mkdir(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := start(); err != nil {
		t.Fatalf("ListenAndServe with the directory made = %v", err)
	}
}

func TestACallOnAClosedLocalDiskIsAnErrorAndNeverAPanic(t *testing.T) {
	l := storage.NewLocal(t.TempDir())
	ctx := context.Background()
	if _, err := l.Put(ctx, "a.txt", strings.NewReader("x"), storage.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{
		"Stat":  func() error { _, err := l.Stat(ctx, "a.txt"); return err }(),
		"Put":   func() error { _, err := l.Put(ctx, "b.txt", strings.NewReader("x"), storage.PutOptions{}); return err }(),
		"Open":  func() error { _, err := l.Open(ctx, "a.txt"); return err }(),
		"List":  func() error { _, err := l.List(ctx, storage.ListOptions{}); return err }(),
		"Check": l.Check(ctx),
	} {
		if err == nil || !strings.Contains(err.Error(), "closed") {
			t.Errorf("%s after Close = %v, want an error that says the disk is closed", name, err)
		}
	}
	if err := l.Close(); err != nil {
		t.Errorf("a second Close = %v, want nil", err)
	}
}

func TestALocalDiskWithNoLinksSaysHowToMakeTemporaryURLs(t *testing.T) {
	p := newLocal(t).(storage.Presigner)
	_, err := p.PresignGet(context.Background(), "a.txt", storage.GetURL{})
	if err == nil || !strings.Contains(err.Error(), "give NewLocalWith the GetLink and PutLink") {
		t.Fatalf("PresignGet: %v", err)
	}
	if _, err := p.PresignPut(context.Background(), "a.txt", storage.PutURL{Size: 1}); err == nil || !strings.Contains(err.Error(), "GetLink and PutLink") {
		t.Fatalf("PresignPut: %v", err)
	}
}

func TestALocalDiskThatCannotSignSaysWhichLinkFailed(t *testing.T) {
	boom := errors.New("the route is not behind SignedURL")
	l := storage.NewLocalWith(t.TempDir(), storage.LocalOptions{
		GetLink: func(string, string, time.Time) (string, error) { return "", boom },
		PutLink: func(string, int64, time.Time) (string, error) { return "", boom },
	})
	defer l.Close()
	if _, err := l.PresignGet(context.Background(), "a.txt", storage.GetURL{}); !errors.Is(err, boom) || !strings.Contains(err.Error(), "GetLink failed") {
		t.Fatalf("PresignGet = %v", err)
	}
	if _, err := l.PresignPut(context.Background(), "a.txt", storage.PutURL{Size: 1}); !errors.Is(err, boom) || !strings.Contains(err.Error(), "PutLink failed") {
		t.Fatalf("PresignPut = %v", err)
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
	Key string `path:"key"` // {key...}
}

type putIn struct {
	Key  string `path:"key"`
	Body bites.BodyReader
}

func fileApp(store storage.Store) func(a *bites.App) {
	return func(a *bites.App) {
		// the application's own Policy goes here
		a.Public().Get("/files/{key...}", func(ctx context.Context, in getIn) (bites.File, error) {
			return storage.Serve(ctx, store, in.Key)
		})
		a.Public().Put("/files/{key...}", func(ctx context.Context, in putIn) (bites.NoContent, error) {
			_, err := store.Put(ctx, in.Key, in.Body, storage.PutOptions{})
			return bites.NoContent{}, err
		}, bites.MaxBody(1<<20))
	}
}

func start(t *testing.T, setup func(*bites.App)) *bitetest.Client {
	t.Helper()
	app := bites.New()
	setup(app)
	return bitetest.New(t, app)
}

func TestAHandlerServesAStoredObjectWithRangesAndValidators(t *testing.T) {
	for name, mk := range map[string]func(*testing.T) storage.Store{"local": newLocal, "memory": newMemory} {
		t.Run(name, func(t *testing.T) {
			s := mk(t)
			s.Put(context.Background(), "docs/a.txt", strings.NewReader("0123456789"), storage.PutOptions{Size: 10})
			srv := start(t, fileApp(s))
			r := srv.Get("/files/docs/a.txt").Expect(200)
			etag := r.Get("etag")
			if r.Text() != "0123456789" || etag == "" || !strings.HasPrefix(r.Get("content-type"), "text/plain") || r.Get("accept-ranges") != "bytes" {
				t.Fatalf("%v %q", r.Header, r.Text())
			}
			if r := srv.WithHeader("Range", "bytes=2-4").Get("/files/docs/a.txt").Expect(206); r.Text() != "234" {
				t.Fatalf("range: %q", r.Text())
			}
			srv.WithHeader("If-None-Match", etag).Get("/files/docs/a.txt").Expect(304)
			r = srv.Get("/files/docs/none.txt").Expect(404)
			if r.Get("content-type") != "application/problem+json" {
				t.Fatalf("missing: %v", r.Header)
			}
			srv.Get("/files/docs/.hidden").Expect(400)
		})
	}
}

func TestAHandlerServesAnUploadedPageOrSVGAsASandboxedDownloadAndAnImageInline(t *testing.T) {
	for name, mk := range map[string]func(*testing.T) storage.Store{"local": newLocal, "memory": newMemory} {
		t.Run(name, func(t *testing.T) {
			s := mk(t)
			ctx := context.Background()
			s.Put(ctx, "up/page.html", strings.NewReader("<script>1</script>"), storage.PutOptions{Size: 18, ContentType: "text/html"})
			s.Put(ctx, "up/logo.svg", strings.NewReader("<svg/>"), storage.PutOptions{Size: 6, ContentType: "image/svg+xml"})
			s.Put(ctx, "up/blob", strings.NewReader("x"), storage.PutOptions{Size: 1})
			s.Put(ctx, "up/a.png", strings.NewReader("png"), storage.PutOptions{Size: 3, ContentType: "image/png"})
			s.Put(ctx, "up/a.pdf", strings.NewReader("pdf"), storage.PutOptions{Size: 3, ContentType: "application/pdf"})
			srv := start(t, fileApp(s))
			for _, key := range []string{"up/page.html", "up/logo.svg", "up/blob"} {
				r := srv.Get("/files/" + key).Expect(200)
				if !strings.HasPrefix(r.Get("content-disposition"), "attachment") || r.Get("content-security-policy") != "sandbox" || r.Get("x-content-type-options") != "nosniff" {
					t.Fatalf("%s: %v", key, r.Header)
				}
			}
			for _, key := range []string{"up/a.png", "up/a.pdf"} {
				r := srv.Get("/files/" + key).Expect(200)
				if r.Get("content-disposition") != "" || r.Get("content-security-policy") != "" || r.Get("x-content-type-options") != "nosniff" {
					t.Fatalf("%s: %v", key, r.Header)
				}
			}
		})
	}
}

func TestAHandlerStreamsAnUploadStraightIntoTheStore(t *testing.T) {
	s := newMemory(t)
	srv := start(t, fileApp(s))
	body := strings.Repeat("abcdefgh", 4000)
	srv.Do(bitetest.Request{Method: "PUT", Target: "/files/up/x.bin", Body: []byte(body), Header: map[string][]string{"Content-Type": {"application/octet-stream"}}}).Expect(204)
	o, err := s.Stat(context.Background(), "up/x.bin")
	if err != nil || o.Size != int64(len(body)) {
		t.Fatalf("Stat = %+v, %v", o, err)
	}
	srv.Do(bitetest.Request{Method: "PUT", Target: "/files/up/big.bin", Body: []byte(strings.Repeat("z", 1<<20+5))}).Expect(413)
	if _, err := s.Stat(context.Background(), "up/big.bin"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("a refused upload left an object: %v", err)
	}
}

// A body over the disk's MaxSize through a route with a larger MaxBody is the disk's 413.
func TestAnUploadOverTheDisksMaxSizeIsA413FromTheStore(t *testing.T) {
	s := newMemory(t) // 100 KiB
	srv := start(t, fileApp(s))
	srv.Do(bitetest.Request{Method: "PUT", Target: "/files/up/m.bin", Body: []byte(strings.Repeat("z", 200<<10))}).Expect(413)
}

func TestALocalDiskServesAndTakesFilesThroughSignedURLsOfRoutesTheApplicationRegisters(t *testing.T) {
	clk := bitetest.NewClock()
	signer := testSigner()
	app := bites.New(bites.Options{Clock: clk, Hosts: []string{"test"}})
	type getQ struct {
		Key        string `path:"key"`
		Attachment string `query:"attachment"`
	}
	type putQ struct {
		Key  string `path:"key"`
		Size int64  `query:"size"`
		Body bites.BodyReader
	}
	var show bites.Route[getQ]
	var put bites.Route[putQ]
	l := storage.NewLocalWith(t.TempDir(), storage.LocalOptions{MaxSize: smallMax, Clock: clk,
		GetLink: func(key, attachment string, exp time.Time) (string, error) {
			return signer.SignURL(show, getQ{Key: key, Attachment: attachment}, exp)
		},
		PutLink: func(key string, size int64, exp time.Time) (string, error) {
			return signer.SignURL(put, putQ{Key: key, Size: size}, exp)
		},
	})
	defer l.Close()
	signed := app.Require(seal.SignedURL(signer))
	show = signed.Get("/files/{key...}", func(ctx context.Context, in getQ) (bites.File, error) {
		f, err := storage.Serve(ctx, l, in.Key)
		f.Attachment = in.Attachment
		return f, err
	})
	put = signed.Put("/files/{key...}", func(ctx context.Context, in putQ) (bites.NoContent, error) {
		_, err := l.Put(ctx, in.Key, in.Body, storage.PutOptions{Size: in.Size})
		return bites.NoContent{}, err
	}, bites.MaxBody(smallMax))
	srv := bitetest.New(t, app)

	up, err := l.PresignPut(context.Background(), "in/new file.txt", storage.PutURL{Size: 5})
	if err != nil {
		t.Fatal(err)
	}
	srv.Do(bitetest.Request{Method: "PUT", Target: up.URL, Body: []byte("hello")}).Expect(204)
	forged := strings.Replace(up.URL, "size=5", "size=6", 1)
	srv.Do(bitetest.Request{Method: "PUT", Target: forged, Body: []byte("hello!")}).Expect(403)
	srv.Do(bitetest.Request{Method: "PUT", Target: up.URL, Body: []byte("hello!")}).Expect(500) // the ErrSizeMismatch of a body longer than the signed size
	get, err := l.PresignGet(context.Background(), "in/new file.txt", storage.GetURL{Expires: time.Minute, Attachment: "saved.txt"})
	if err != nil {
		t.Fatal(err)
	}
	r := srv.Get(get.URL).Expect(200)
	if r.Text() != "hello" || !strings.Contains(r.Get("content-disposition"), "saved.txt") {
		t.Fatalf("GET %s: %q %v", get.URL, r.Text(), r.Header)
	}
	srv.Get(strings.Replace(get.URL, "in/new%20file.txt", "other.txt", 1)).Expect(403) // a signature of another key
	srv.Get("/files/in/new%20file.txt").Expect(401)                                    // no signature at all
	clk.Advance(2 * time.Minute)
	srv.Get(get.URL).Expect(403) // after the expiry on the app's clock
}

// What memory a large Put and a large Open need: bounded by buffers, not by the object.
func TestAPutAndAnOpenOfALargeObjectHoldOnlyABuffer(t *testing.T) {
	if testing.Short() {
		t.Skip("-short")
	}
	if raceEnabled {
		t.Skip("the race detector's own allocations move the heap this test measures")
	}
	const size = 256 << 20
	l := storage.NewLocalWith(t.TempDir(), storage.LocalOptions{MaxSize: size})
	defer l.Close()
	ctx := context.Background()
	var peak uint64
	stop := make(chan struct{})
	done := make(chan struct{})
	// The heap is settled and base read before the poller starts, or peak holds what earlier tests
	// left uncollected. Twice: a finalizer run by the first collection frees at the second.
	runtime.GC()
	runtime.GC()
	var base runtime.MemStats
	runtime.ReadMemStats(&base)
	go func() {
		defer close(done)
		var m runtime.MemStats
		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				runtime.ReadMemStats(&m)
				peak = max(peak, m.HeapAlloc)
			}
		}
	}()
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
