package storage_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/httpclient"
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
	s := storage.NewS3(storage.S3Options{Endpoint: srv.URL, Region: "us-east-1", Bucket: "bucket", Credentials: storage.StaticCredentials("a", "b", "")})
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

func TestS3SignsEveryRequestWithTheCredentialsTheFunctionGivesThen(t *testing.T) {
	f := &fakeS3{objs: map[string]fakeObject{}}
	var seen []string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get("Authorization")+"|"+r.Header.Get("X-Amz-Security-Token"))
		mu.Unlock()
		f.ServeHTTP(w, r)
	}))
	defer srv.Close()
	n := 0
	s := storage.NewS3(storage.S3Options{Endpoint: srv.URL, Region: "us-east-1", Bucket: "bucket",
		Credentials: func(ctx context.Context) (storage.Credentials, error) {
			n++
			return storage.Credentials{AccessKey: "AK" + string(rune('0'+n)), SecretKey: "s", SessionToken: "tok" + string(rune('0'+n))}, nil
		}})
	ctx := context.Background()
	for range 2 {
		if _, err := s.Put(ctx, "k", strings.NewReader("x"), storage.PutOptions{Size: 1}); err != nil {
			t.Fatal(err)
		}
	}
	if len(seen) != 2 || !strings.Contains(seen[0], "Credential=AK1/") || !strings.HasSuffix(seen[0], "|tok1") || !strings.Contains(seen[1], "Credential=AK2/") || !strings.HasSuffix(seen[1], "|tok2") {
		t.Errorf("requests were signed with %q, want the keys the function gave at each call", seen)
	}
	u, err := s.PresignGet(ctx, "k", storage.GetURL{})
	if err != nil || !strings.Contains(u.URL, "AK3") {
		t.Errorf("PresignGet = %v, %v, want the third credentials in the URL", u.URL, err)
	}
}

func TestS3WhoseCredentialsFunctionFailsSendsNothingAndSaysSo(t *testing.T) {
	hit := false
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit = true }))
	defer srv.Close()
	boom := errors.New("role expired")
	s := storage.NewS3(storage.S3Options{Endpoint: srv.URL, Region: "us-east-1", Bucket: "bucket",
		Credentials: func(context.Context) (storage.Credentials, error) { return storage.Credentials{}, boom }})
	_, err := s.Stat(context.Background(), "k")
	var e *storage.Error
	if !errors.As(err, &e) || e.Sent || !errors.Is(err, boom) || hit {
		t.Fatalf("Stat = %v (sent request: %v), want an *Error with Sent false wrapping the function's error", err, hit)
	}
	s = storage.NewS3(storage.S3Options{Endpoint: srv.URL, Region: "us-east-1", Bucket: "bucket",
		Credentials: func(context.Context) (storage.Credentials, error) { return storage.Credentials{}, nil }})
	if _, err := s.Stat(context.Background(), "k"); err == nil || !strings.Contains(err.Error(), "empty AccessKey or SecretKey") || hit {
		t.Fatalf("Stat with empty credentials = %v", err)
	}
}

func TestAnS3DiskMakesItsRequestsWithAnyHTTPClientDoer(t *testing.T) {
	f := &fakeS3{objs: map[string]fakeObject{}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	d := &countingDoer{c: srv.Client()}
	s := storage.NewS3(storage.S3Options{Endpoint: srv.URL, Region: "us-east-1", Bucket: "bucket",
		Credentials: storage.StaticCredentials("a", "b", ""), HTTPClient: d})
	if _, err := s.Put(context.Background(), "k", strings.NewReader("x"), storage.PutOptions{Size: 1}); err != nil || d.n != 1 {
		t.Fatalf("Put = %v after %d calls of the Doer, want 1", err, d.n)
	}
}

type countingDoer struct {
	c *http.Client
	n int
}

func (d *countingDoer) Do(r *http.Request) (*http.Response, error) { d.n++; return d.c.Do(r) }

func TestNewS3RefusesAnHTTPClientWhoseTimeoutOrResponseCapCannotCarryMaxSize(t *testing.T) {
	for name, c := range map[string]struct {
		hc   *httpclient.Client
		max  int64
		want string
	}{
		"the default timeout":         {httpclient.New(httpclient.Options{MaxResponseBody: 2 << 30}), 0, "Timeout"},
		"a cap under MaxSize":         {httpclient.New(httpclient.Options{Timeout: time.Hour, MaxResponseBody: 1 << 20}), 0, "MaxResponseBody"},
		"the default cap under 1 GiB": {httpclient.New(httpclient.Options{Timeout: time.Hour}), 0, "MaxResponseBody"},
	} {
		func() {
			defer func() {
				p, _ := recover().(string)
				if !strings.HasPrefix(p, "storage.NewS3: ") || !strings.Contains(p, c.want) || !strings.Contains(p, "registered at s3options_test.go:") {
					t.Errorf("%s: panic %q", name, p)
				}
			}()
			storage.NewS3(storage.S3Options{Region: "us-east-1", Bucket: "b", Credentials: storage.StaticCredentials("a", "b", ""), HTTPClient: c.hc, MaxSize: c.max})
		}()
	}
	// A client that carries the largest object is accepted, and so is a small MaxSize with the defaults.
	storage.NewS3(storage.S3Options{Region: "us-east-1", Bucket: "b", Credentials: storage.StaticCredentials("a", "b", ""), HTTPClient: httpclient.New(httpclient.Options{Timeout: time.Hour, MaxResponseBody: 2 << 30})})
	storage.NewS3(storage.S3Options{Region: "us-east-1", Bucket: "b", Credentials: storage.StaticCredentials("a", "b", ""), HTTPClient: httpclient.New(httpclient.Options{}), MaxSize: 5 << 20})
}

func TestAnS3ClientWithRetriesRepeatsAReadThatAnsweredAnUnavailableStatus(t *testing.T) {
	var gets atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "GET":
			if gets.Add(1) == 1 {
				w.WriteHeader(503)
				return
			}
			w.Write([]byte("hello"))
		}
	}))
	defer srv.Close()
	hc := httpclient.New(httpclient.Options{Timeout: time.Hour, MaxResponseBody: 2 << 30, Retry: httpclient.Retry{MaxAttempts: 2, BaseDelay: time.Millisecond, MaxDelay: time.Millisecond}})
	s := storage.NewS3(storage.S3Options{Endpoint: srv.URL, Region: "us-east-1", Bucket: "b", Credentials: storage.StaticCredentials("a", "b", ""), HTTPClient: hc})
	rc, err := s.Open(context.Background(), "k")
	if err != nil {
		t.Fatalf("Open after a 503 returned %v, want the GET repeated", err)
	}
	rc.Close()
	if gets.Load() < 2 {
		t.Fatalf("%d GETs, want the 503 repeated", gets.Load())
	}
}

func TestStaticCredentialsWithAnEmptyKeyPanicsNamingTheLine(t *testing.T) {
	defer func() {
		p, _ := recover().(string)
		if !strings.HasPrefix(p, "storage.StaticCredentials: ") || !strings.Contains(p, "registered at s3options_test.go:") {
			t.Errorf("panic %q", p)
		}
	}()
	storage.StaticCredentials("a", "", "")
}

func TestAnS3DiskStoresAFormFileWithTheSniffedTypeAndTheSizeItReceived(t *testing.T) {
	f := &fakeS3{objs: map[string]fakeObject{}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	s := storage.NewS3(storage.S3Options{Endpoint: srv.URL, Region: "us-east-1", Bucket: "bucket", Credentials: storage.StaticCredentials("a", "b", "")})
	type in struct {
		Form struct {
			File bites.FormFile `validate:"maxsize=1MiB"`
		}
	}
	app := bites.New()
	app.Public().Post("/put", func(ctx context.Context, in in) (bites.OK[storage.Object], error) {
		o, err := s.PutFile(ctx, "up/a.dat", in.Form.File)
		return bites.OK[storage.Object]{Body: o}, err
	})
	png := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 40)...)
	r := bitetest.New(t, app).PostForm("/put", bitetest.Form{"file": bitetest.FileField{Name: "a.txt", ContentType: "text/plain", Data: png}}).Expect(200)
	if got := bitetest.JSON[storage.Object](r); got.Size != int64(len(png)) {
		t.Fatalf("PutFile returned %+v, want size %d", got, len(png))
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	o, ok := f.objs["up/a.dat"]
	if !ok || len(o.body) != len(png) || o.header.Get("Content-Type") != "image/png" {
		t.Fatalf("the store holds %d bytes of type %q (found: %v), want %d bytes of image/png: the type is the sniffed one, not the client's text/plain", len(o.body), o.header.Get("Content-Type"), ok, len(png))
	}
}
