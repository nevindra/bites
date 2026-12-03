package storage_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/nevindra/bites/modules/storage"
)

// fakeS3 keeps single-request objects and the headers the S3 disk sent, which is all the
// promises of PutOptions on S3 need; the whole interface runs against a real store in
// TestS3IsHeldToTheStoreInterface.
type fakeS3 struct {
	mu   sync.Mutex
	objs map[string]fakeObject
}

type fakeObject struct {
	body   []byte
	header http.Header
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := strings.TrimPrefix(r.URL.Path, "/bucket/")
	switch r.Method {
	case http.MethodPut:
		if _, ok := f.objs[key]; ok && r.Header.Get("If-None-Match") == "*" {
			w.WriteHeader(http.StatusPreconditionFailed)
			io.WriteString(w, `<Error><Code>PreconditionFailed</Code><Message>exists</Message></Error>`)
			return
		}
		b, _ := io.ReadAll(r.Body)
		h := http.Header{}
		for k, v := range r.Header {
			if k == "Content-Type" || k == "Cache-Control" || strings.HasPrefix(k, "X-Amz-Meta-") {
				h[k] = v
			}
		}
		f.objs[key] = fakeObject{body: b, header: h}
		w.Header().Set("ETag", `"abc"`)
	case http.MethodHead, http.MethodGet:
		o, ok := f.objs[key]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		for k, v := range o.header {
			w.Header()[k] = v
		}
		w.Header().Set("ETag", `"abc"`)
		if r.Method == http.MethodGet {
			w.Write(o.body)
		} else {
			w.Header().Set("Content-Length", "5")
		}
	}
}

func TestS3SendsTheTypeCacheControlMetadataAndConditionOfAPutAndReadsThemBackFromStat(t *testing.T) {
	f := &fakeS3{objs: map[string]fakeObject{}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	s := storage.NewS3(storage.S3Options{Endpoint: srv.URL, Region: "us-east-1", Bucket: "bucket", AccessKey: "a", SecretKey: "b"})
	ctx := context.Background()

	obj, err := s.Put(ctx, "a/b.txt", strings.NewReader("hello"), storage.PutOptions{
		Size: 5, ContentType: "text/html", CacheControl: "max-age=9", Metadata: map[string]string{"owner": "42"}, IfNoneMatch: true,
	})
	if err != nil || obj.ContentType != "text/html" || obj.CacheControl != "max-age=9" || obj.Metadata["owner"] != "42" {
		t.Fatalf("Put = %+v, %v", obj, err)
	}
	sent := f.objs["a/b.txt"].header
	if sent.Get("Content-Type") != "text/html" || sent.Get("Cache-Control") != "max-age=9" || sent.Get("X-Amz-Meta-Owner") != "42" {
		t.Fatalf("the store was sent %v", sent)
	}
	st, err := s.Stat(ctx, "a/b.txt")
	if err != nil || st.ContentType != "text/html" || st.CacheControl != "max-age=9" || st.Metadata["owner"] != "42" {
		t.Fatalf("Stat = %+v, %v", st, err)
	}
	_, err = s.Put(ctx, "a/b.txt", strings.NewReader("again"), storage.PutOptions{Size: 5, IfNoneMatch: true})
	if !errors.Is(err, storage.ErrExists) {
		t.Fatalf("a create-only Put of a key that is taken: %v, want ErrExists", err)
	}
	if got := string(f.objs["a/b.txt"].body); got != "hello" {
		t.Fatalf("object is %q after a refused create-only Put", got)
	}
	// With no ContentType the type of the extension is sent, so the store never invents one.
	if _, err := s.Put(ctx, "p.png", strings.NewReader("x"), storage.PutOptions{Size: 1}); err != nil {
		t.Fatal(err)
	}
	if got := f.objs["p.png"].header.Get("Content-Type"); got != "image/png" {
		t.Fatalf("Content-Type sent %q, want image/png", got)
	}
}
