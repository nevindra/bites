package storage_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/httpclient"
	"github.com/nevindra/bites/storage"
	"github.com/nevindra/bites/storage/storagetest"
)

func TestS3IsHeldToTheStoreInterfaceOnAStoreInThisProcess(t *testing.T) {
	t.Run("small", func(t *testing.T) {
		storagetest.TestStore(t, func(t *testing.T) storage.Store { return startS3(t).disk(smallMax, nil) }, storagetest.Options{MaxSize: smallMax})
	})
	t.Run("default MaxSize", func(t *testing.T) {
		storagetest.TestStore(t, func(t *testing.T) storage.Store { return startS3(t).disk(0, nil) })
	})
}

func TestS3IsHeldToTheStoreInterfaceWhenTheReplyToWhatMayBeRepeatedIsLostAndRetried(t *testing.T) {
	lost := 0
	for _, max := range []int64{smallMax, 0} {
		o := storagetest.Options{MaxSize: max}
		storagetest.TestStore(t, func(t *testing.T) storage.Store {
			rt := &losesReplies{lose: func(r *http.Request) bool {
				return r.Method != "POST" && r.Header.Get("If-None-Match") == "" && (r.Body == nil || r.Body == http.NoBody || r.GetBody != nil)
			}}
			t.Cleanup(func() { lost += rt.lost })
			return startS3(t).disk(max, retrying(rt))
		}, o)
	}
	if lost < 100 {
		t.Fatalf("%d replies were lost, so the suite did not test a retry", lost)
	}
}

func TestACreateOnlyPutWhoseFirstAnswerIsLostIsNotRetriedAndSaysItWasSent(t *testing.T) {
	for name, size := range map[string]int{"one request": 100, "a multipart upload": 9 << 20} {
		t.Run(name, func(t *testing.T) {
			f := startS3(t)
			rt := &losesReplies{lose: func(r *http.Request) bool { return r.Header.Get("If-None-Match") != "" }}
			s := f.disk(0, retrying(rt))
			// A context that says its calls are idempotent does not speak for a create-only one.
			_, err := s.Put(httpclient.Idempotent(bg, true), "k", bytes.NewReader(make([]byte, size)), storage.PutOptions{IfNoneMatch: true})
			var e *storage.Error
			if !errors.As(err, &e) || !e.Sent || errors.Is(err, storage.ErrExists) || !errors.Is(err, errReplyLost) {
				t.Fatalf("Put = %v, want the lost answer, sent, and not ErrExists", err)
			}
			if rt.lost != 1 {
				t.Fatalf("the create-only request was made %d times, want once", rt.lost)
			}
			if o, err := f.disk(0, nil).Stat(bg, "k"); err != nil || o.Size != int64(size) {
				t.Fatalf("Stat = %+v, %v; the object was stored", o, err)
			}
		})
	}
}

func serveApp(t *testing.T, s storage.Store) *bitetest.Client {
	t.Helper()
	app := bites.New()
	app.Public().Get("/f/{key...}", func(ctx context.Context, in struct {
		Key string `path:"key"`
	}) (bites.File, error) {
		return storage.Serve(ctx, s, in.Key)
	})
	return bitetest.New(t, app)
}

func TestAnObjectStoredWithGzipIsStattedOpenedAndServedWithItsStoredLengthAndContentEncoding(t *testing.T) {
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	io.WriteString(zw, strings.Repeat("0123456789", 800))
	zw.Close()
	f := startS3(t)
	f.put("app.js", gz.Bytes(), http.Header{"Content-Type": {"text/javascript"}, "Content-Encoding": {"gzip"}})
	for name, s := range map[string]*storage.S3{"the default client": f.disk(0, nil), "an httpclient.Client": f.disk(0, retrying(nil)), "http.DefaultClient": f.disk(0, http.DefaultClient)} {
		t.Run(name, func(t *testing.T) {
			o, err := s.Stat(bg, "app.js")
			if err != nil || o.Size != int64(gz.Len()) || o.ContentEncoding != "gzip" {
				t.Fatalf("Stat = %+v, %v; want %d bytes with the encoding gzip", o, err, gz.Len())
			}
			r, err := s.Open(bg, "app.js")
			if err != nil {
				t.Fatal(err)
			}
			b, err := io.ReadAll(r)
			r.Close()
			if err != nil || !bytes.Equal(b, gz.Bytes()) {
				t.Fatalf("Open gave %d bytes, %v; want the %d stored", len(b), err, gz.Len())
			}
			c := serveApp(t, s)
			res := c.Get("/f/app.js").Expect(200).ExpectHeader("Content-Encoding", "gzip")
			if !bytes.Equal(res.Body, gz.Bytes()) {
				t.Fatalf("Serve sent %d bytes, want the %d stored", len(res.Body), gz.Len())
			}
			// A slice of a gzip body does not decode on its own, which the contract check asks of it.
			res = c.WithoutContractCheck().Do(bitetest.Request{Method: "GET", Target: "/f/app.js", Header: map[string][]string{"Range": {"bytes=2-5"}}})
			if res.Status != 206 || !bytes.Equal(res.Body, gz.Bytes()[2:6]) || res.Get("content-encoding") != "gzip" {
				t.Fatalf("a range: %d %v", res.Status, res.Header)
			}
			if err := storage.Copy(bg, s, "app.js", "copy.js"); err != nil {
				t.Fatal(err)
			}
			if o, err := s.Stat(bg, "copy.js"); err != nil || o.ContentEncoding != "gzip" || o.Size != int64(gz.Len()) {
				t.Fatalf("Stat of the copy = %+v, %v", o, err)
			}
			err = storage.Copy(bg, struct{ storage.Store }{s}, "app.js", "read-and-written.js")
			if err == nil || !strings.Contains(err.Error(), "Content-Encoding") {
				t.Fatalf("a copy that would drop the encoding: %v", err)
			}
			if _, err := s.Stat(bg, "read-and-written.js"); !errors.Is(err, storage.ErrNotFound) {
				t.Fatalf("the refused copy stored something: %v", err)
			}
		})
	}
	f.put("chunked", []byte("plain"), http.Header{"Content-Encoding": {"aws-chunked"}})
	f.put("both", gz.Bytes(), http.Header{"Content-Encoding": {"aws-chunked, gzip"}})
	for key, want := range map[string]string{"chunked": "", "both": "gzip"} {
		if o, err := f.disk(0, nil).Stat(bg, key); err != nil || o.ContentEncoding != want {
			t.Errorf("Stat %q = %+v, %v; aws-chunked is how an upload was framed, not an encoding of the object: want %q", key, o, err, want)
		}
	}
}

func TestARangedServeFromS3IsOneHEADAndOneRangedGETOnOneConnection(t *testing.T) {
	f := startS3(t)
	data := make([]byte, 2<<20)
	for i := range data {
		data[i] = byte(i % 251)
	}
	f.put("v.mp4", data, http.Header{"Content-Type": {"video/mp4"}})
	c := serveApp(t, f.disk(0, nil))
	var want []string
	for _, rng := range []struct {
		ask, get string
		off, n   int
	}{
		{"bytes=1000000-1000099", "bytes=1000000-1000099", 1000000, 100},
		{"bytes=0-99", "bytes=0-99", 0, 100},
		{"bytes=-100", "bytes=2097052-2097151", len(data) - 100, 100},
		{"bytes=2097151-", "bytes=2097151-2097151", len(data) - 1, 1},
		{"bytes=500-99999999", "bytes=500-2097151", 500, len(data) - 500},
	} {
		r := c.Do(bitetest.Request{Method: "GET", Target: "/f/v.mp4", Header: map[string][]string{"Range": {rng.ask}}})
		if r.Status != 206 || !bytes.Equal(r.Body, data[rng.off:rng.off+rng.n]) {
			t.Fatalf("%s: %d, %d bytes", rng.ask, r.Status, len(r.Body))
		}
		want = append(want, "HEAD", "GET "+rng.get)
	}
	if got := f.requests(); !slices.Equal(got, want) {
		t.Fatalf("the store was asked %q, want %q", got, want)
	}
	// The store counts a write once it has returned, and the client may have read it by then.
	ranges := int64(100 + 100 + 100 + 1 + len(data) - 500)
	for end := time.Now().Add(5 * time.Second); f.written.Load() < ranges && time.Now().Before(end); {
		time.Sleep(time.Millisecond)
	}
	if n, sent := f.conns.Load(), f.written.Load(); n != 1 || sent != ranges {
		t.Fatalf("%d connections and %d bytes sent, want one connection and only the ranges", n, sent)
	}
}

func TestAServeOfAnObjectDeletedOrReplacedSinceStatIsNeverAMixAndAFullOneIsOneGET(t *testing.T) {
	f := startS3(t)
	f.put("a", []byte("hello"), http.Header{"Content-Type": {"image/png"}})
	s := f.disk(0, nil)
	if r := serveApp(t, s).Get("/f/a").Expect(200); r.Text() != "hello" {
		t.Fatalf("%q", r.Text())
	}
	if got := f.requests(); !slices.Equal(got, []string{"HEAD", "GET"}) {
		t.Fatalf("a full download asked %q", got)
	}
	gone := &afterStat{S3: s, then: func() { s.Delete(bg, "a") }}
	serveApp(t, gone).Get("/f/a").Expect(404)
}

// afterStat does something between Serve's Stat and its Open.
type afterStat struct {
	*storage.S3
	then func()
}

func (a *afterStat) Stat(ctx context.Context, key string) (storage.Object, error) {
	o, err := a.S3.Stat(ctx, key)
	a.then()
	return o, err
}

func TestAReaderOfS3ThatSeeksReadsTheObjectWhateverItReadBefore(t *testing.T) {
	f := startS3(t)
	f.put("k", []byte("0123456789"), http.Header{})
	r, err := f.disk(0, nil).Open(bg, "k")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for _, off := range []int64{4, 0, 9, 10, 3} {
		r.Seek(off, io.SeekStart)
		if b, err := io.ReadAll(r); err != nil || string(b) != "0123456789"[off:] {
			t.Fatalf("from %d: %q %v", off, b, err)
		}
	}
}

func TestS3ListKeepsTheKeysOfAStoreThatIgnoresEncodingType(t *testing.T) {
	for _, raw := range []bool{true, false} {
		f := startS3(t)
		f.rawKeys = raw
		want := []string{"100%.txt", "a b.txt", "a%20b.txt", "a+b.txt", "x&y<z.txt"}
		for _, k := range want {
			f.put(k, []byte("x"), http.Header{})
		}
		p, err := f.disk(0, nil).List(bg, storage.ListOptions{})
		var got []string
		for _, o := range p.Objects {
			got = append(got, o.Key)
		}
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("raw keys %v: listed %q, %v; want %q", raw, got, err, want)
		}
	}
}

func TestAnInvalidKeyIsA400WhoseDetailSaysTheRuleAndNeverTheKey(t *testing.T) {
	c := serveApp(t, storage.NewMemory(storage.MemoryOptions{}))
	for key, rule := range map[string]string{
		".hidden-secret":                      `starts with \".\"`,
		"secret/" + strings.Repeat("s", 1024): "over the 1024 bytes",
		"secret%5Cname":                       "backslash",
		"secret%0aname":                       "control character",
	} {
		r := c.Get("/f/" + key).Expect(400)
		if s := r.Text(); !strings.Contains(s, `"detail":"invalid file name: `) || !strings.Contains(s, rule) || strings.Contains(s, "secret") || strings.Contains(s, "sss") {
			t.Errorf("%.20s: %s, want the rule %q and no part of the key", key, s, rule)
		}
	}
}

func TestOnlyACallThatFailedAfterTheChecksIsSaidToBeSafeToRepeat(t *testing.T) {
	const safe = "repeating it is safe"
	s := storage.NewMemory(storage.MemoryOptions{MaxSize: 10})
	put := func(key string, o storage.PutOptions) error {
		_, err := s.Put(bg, key, strings.NewReader("x"), o)
		return err
	}
	_, limit := s.List(bg, storage.ListOptions{Limit: -1})
	_, expires := s.PresignGet(bg, "k", storage.GetURL{Expires: -1})
	_, noLinks := storage.NewLocal(t.TempDir()).PresignGet(bg, "k", storage.GetURL{})
	for name, err := range map[string]error{
		"a bad key": put("../x", storage.PutOptions{}), "a size over MaxSize": put("k", storage.PutOptions{Size: 11}),
		"a bad option": put("k", storage.PutOptions{ContentType: "not a type"}), "a bad limit": limit, "a bad expiry": expires, "no links": noLinks,
	} {
		var e *storage.Error
		if err == nil || strings.Contains(err.Error(), safe) || !errors.As(err, &e) || e.Sent {
			t.Errorf("%s: %v; repeating it never helps, and nothing was sent", name, err)
		}
	}
	ctx, cancel := context.WithCancel(bg)
	cancel()
	if _, err := s.Stat(ctx, "k"); err == nil || !strings.Contains(err.Error(), safe) {
		t.Errorf("a context that is done: %v, want it said to be safe to repeat", err)
	}
	_, err := storage.NewLocal(t.TempDir()+"/missing").Stat(bg, "k")
	if err == nil || !strings.Contains(err.Error(), safe) {
		t.Errorf("a directory that is missing: %v, want it said to be safe to repeat", err)
	}
}

func TestALocalDiskAnswersANameTooLongForAFileWithA404OnReadAndA400NamingTheLimitOnPut(t *testing.T) {
	dir := t.TempDir()
	l := storage.NewLocal(dir)
	t.Cleanup(func() { l.Close() })
	c := serveApp(t, l)
	c.Get("/f/" + strings.Repeat("n", 300)).Expect(404)
	c.Get("/f/" + strings.Repeat("d", 300) + "/x").Expect(404)
	for key, limit := range map[string]string{strings.Repeat("n", 250): "249", strings.Repeat("d", 256) + "/x": "255"} {
		_, err := l.Put(bg, key, strings.NewReader("x"), storage.PutOptions{})
		var hs bites.HasStatus
		if !errors.Is(err, storage.ErrInvalidKey) || !errors.As(err, &hs) || hs.HTTPError().Status != 400 || !strings.Contains(hs.HTTPError().Message, limit) {
			t.Errorf("Put of %d bytes: %v, want a 400 naming %s", len(key), err, limit)
		}
	}
	if _, err := l.Put(bg, strings.Repeat("d", 255)+"/"+strings.Repeat("n", 249), strings.NewReader("x"), storage.PutOptions{ContentType: "image/x-a"}); err != nil {
		t.Errorf("the longest names: %v", err)
	}
	// A file put by hand under a name too long for a sidecar is still read and deleted.
	name := strings.Repeat("h", 255)
	if err := os.WriteFile(filepath.Join(dir, name), []byte("by hand"), 0o600); err != nil {
		t.Fatal(err)
	}
	if o, err := l.Stat(bg, name); err != nil || o.Size != 7 {
		t.Errorf("Stat = %+v, %v", o, err)
	}
	if err := l.Delete(bg, name); err != nil {
		t.Errorf("Delete: %v", err)
	}
}
