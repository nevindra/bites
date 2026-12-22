package storage_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/storage"
)

func serveS3List(t *testing.T, keys []string, useToken bool) *httptest.Server {
	t.Helper()
	sorted := slices.Clone(keys)
	slices.Sort(sorted)
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("list-type") != "2" || q.Get("encoding-type") != "url" {
			http.Error(w, "unexpected list query", 400)
			return
		}
		maxKeys, _ := strconv.Atoi(q.Get("max-keys"))
		if maxKeys <= 0 {
			maxKeys = 1000
		}
		prefix := q.Get("prefix")
		start := 0
		if tok := q.Get("continuation-token"); tok != "" {
			idx, err := strconv.Atoi(tok)
			if err != nil {
				http.Error(w, "bad token", 400)
				return
			}
			start = idx
		} else if after := q.Get("start-after"); after != "" {
			for start < len(sorted) && sorted[start] <= after {
				start++
			}
		}
		var b strings.Builder
		b.WriteString(`<ListBucketResult><EncodingType>url</EncodingType>`)
		count := 0
		i := start
		for ; i < len(sorted) && count < maxKeys; i++ {
			k := sorted[i]
			if prefix != "" && !strings.HasPrefix(k, prefix) {
				continue
			}
			// AWS S3 encoding-type=url encodes space as "+" and literal "+" as "%2B".
			enc := url.QueryEscape(k)
			enc = strings.ReplaceAll(enc, "%2F", "/")
			fmt.Fprintf(&b, `<Contents><Key>%s</Key><Size>1</Size><LastModified>2026-01-01T00:00:00Z</LastModified><ETag>"e"</ETag></Contents>`, enc)
			count++
		}
		truncated := false
		for j := i; j < len(sorted); j++ {
			if prefix == "" || strings.HasPrefix(sorted[j], prefix) {
				truncated = true
				break
			}
		}
		if truncated {
			b.WriteString(`<IsTruncated>true</IsTruncated>`)
			if useToken {
				fmt.Fprintf(&b, `<NextContinuationToken>%d</NextContinuationToken>`, i)
			}
		} else {
			b.WriteString(`<IsTruncated>false</IsTruncated>`)
		}
		b.WriteString(`</ListBucketResult>`)
		w.Header().Set("Content-Type", "application/xml")
		w.Write([]byte(b.String()))
	}))
}

func TestS3ListDecodesSpacesAndLiteralPlusWithoutCorruption(t *testing.T) {
	srv := serveS3List(t, []string{"a b.txt", "a+b.txt", "a + b.txt", "dir/sub file+1.txt"}, true)
	defer srv.Close()
	s := storage.NewS3(storage.S3Options{
		Endpoint:    srv.URL,
		Region:      "us-east-1",
		Bucket:      "b",
		Credentials: storage.StaticCredentials("a", "s", ""),
	})
	page, err := s.List(context.Background(), storage.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, o := range page.Objects {
		got = append(got, o.Key)
	}
	want := []string{"a + b.txt", "a b.txt", "a+b.txt", "dir/sub file+1.txt"}
	if !slices.Equal(got, want) {
		t.Fatalf("List keys = %q, want %q", got, want)
	}
}

func TestS3ListSkipsFolderMarkersAndInvalidKeysAcrossPageBoundaries(t *testing.T) {
	keys := []string{
		".DS_Store",
		"a.txt",
		"dir/",
		"dir/.hidden",
		"dir/b.txt",
		"empty/",
		"empty2/",
		"empty3/",
		"z.txt",
		"zz/",
	}
	want := []string{"a.txt", "dir/b.txt", "z.txt"}
	for _, useToken := range []bool{true, false} {
		for _, limit := range []int{1, 2, 3} {
			name := fmt.Sprintf("token=%v/limit=%d", useToken, limit)
			t.Run(name, func(t *testing.T) {
				srv := serveS3List(t, keys, useToken)
				defer srv.Close()
				s := storage.NewS3(storage.S3Options{
					Endpoint:    srv.URL,
					Region:      "us-east-1",
					Bucket:      "b",
					Credentials: storage.StaticCredentials("a", "s", ""),
				})
				var got []string
				after := ""
				for rounds := 0; rounds < 20; rounds++ {
					page, err := s.List(context.Background(), storage.ListOptions{After: after, Limit: limit})
					if err != nil {
						t.Fatalf("List(after=%q, limit=%d): %v", after, limit, err)
					}
					if len(page.Objects) > limit {
						t.Fatalf("page returned %d objects, over limit %d", len(page.Objects), limit)
					}
					for _, o := range page.Objects {
						got = append(got, o.Key)
					}
					if page.Next == "" {
						break
					}
					after = page.Next
				}
				if !slices.Equal(got, want) {
					t.Fatalf("paginated keys = %q, want %q", got, want)
				}
			})
		}
	}
}

func TestS3ListReturnsEmptyPageWhenAllPagesContainOnlyInvalidKeys(t *testing.T) {
	srv := serveS3List(t, []string{".DS_Store", "a/", "b/", "c/"}, true)
	defer srv.Close()
	s := storage.NewS3(storage.S3Options{
		Endpoint:    srv.URL,
		Region:      "us-east-1",
		Bucket:      "b",
		Credentials: storage.StaticCredentials("a", "s", ""),
	})
	page, err := s.List(context.Background(), storage.ListOptions{Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Objects) != 0 || page.Next != "" {
		t.Fatalf("List = %+v, want empty page with empty Next", page)
	}
}

func TestS3ServeFullDownloadIssuesAtMostOneHeadAndOneGet(t *testing.T) {
	body := strings.Repeat("0123456789", 100)
	var heads, gets atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		switch r.Method {
		case http.MethodHead:
			heads.Add(1)
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			gets.Add(1)
			if r.Header.Get("Range") != "" {
				t.Errorf("unexpected Range header on full download: %q", r.Header.Get("Range"))
			}
			io.WriteString(w, body)
		}
	}))
	defer srv.Close()
	s := storage.NewS3(storage.S3Options{
		Endpoint:    srv.URL,
		Region:      "us-east-1",
		Bucket:      "b",
		Credentials: storage.StaticCredentials("a", "s", ""),
	})
	app := bites.New()
	app.Public().Get("/f/{key...}", func(ctx context.Context, in struct {
		Key string `path:"key"`
	}) (bites.File, error) {
		return storage.Serve(ctx, s, in.Key)
	})
	r := bitetest.New(t, app).Get("/f/doc.txt").Expect(200)
	if r.Text() != body {
		t.Fatalf("body length %d, want %d", len(r.Text()), len(body))
	}
	if heads.Load() != 1 || gets.Load() != 1 {
		t.Fatalf("HEAD=%d GET=%d, want 1 HEAD and 1 GET", heads.Load(), gets.Load())
	}
}

func TestStorageServeReturnsErrChangedOnSameSizeOverwrite(t *testing.T) {
	for _, enforceIfMatch := range []bool{true, false} {
		name := fmt.Sprintf("s3/enforceIfMatch=%v", enforceIfMatch)
		t.Run(name, func(t *testing.T) {
			var mu sync.Mutex
			etag := `"v1"`
			body := "aaaaa"
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				curETag, curBody := etag, body
				if r.Method == http.MethodHead {
					// Simulate a same-size overwrite right after Stat.
					etag = `"v2"`
					body = "bbbbb"
				}
				mu.Unlock()
				if r.Method == http.MethodGet && enforceIfMatch {
					if im := r.Header.Get("If-Match"); im != "" && im != curETag {
						w.WriteHeader(http.StatusPreconditionFailed)
						io.WriteString(w, `<Error><Code>PreconditionFailed</Code><Message>changed</Message></Error>`)
						return
					}
				}
				w.Header().Set("ETag", curETag)
				w.Header().Set("Content-Type", "text/plain")
				w.Header().Set("Content-Length", strconv.Itoa(len(curBody)))
				if r.Method == http.MethodHead {
					w.WriteHeader(http.StatusOK)
					return
				}
				io.WriteString(w, curBody)
			}))
			defer srv.Close()
			s := storage.NewS3(storage.S3Options{
				Endpoint:    srv.URL,
				Region:      "us-east-1",
				Bucket:      "b",
				Credentials: storage.StaticCredentials("a", "s", ""),
			})
			var logBuf bytes.Buffer
			app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(&logBuf, nil))})
			app.Public().Get("/f/{key...}", func(ctx context.Context, in struct {
				Key string `path:"key"`
			}) (bites.File, error) {
				return storage.Serve(ctx, s, in.Key)
			})
			bitetest.New(t, app).Get("/f/same.txt").Expect(500)
			if !strings.Contains(logBuf.String(), storage.ErrChanged.Error()) {
				t.Fatalf("log = %q, want it to contain ErrChanged (%q)", logBuf.String(), storage.ErrChanged.Error())
			}
		})
	}

	t.Run("memory-wrapped", func(t *testing.T) {
		m := storage.NewMemory(storage.MemoryOptions{})
		ctx := context.Background()
		if _, err := m.Put(ctx, "same.txt", strings.NewReader("aaaaa"), storage.PutOptions{Size: 5}); err != nil {
			t.Fatal(err)
		}
		wrapped := &raceStore{
			Store: m,
			beforeOpen: func() {
				m.Put(ctx, "same.txt", strings.NewReader("bbbbb"), storage.PutOptions{Size: 5})
			},
		}
		var logBuf bytes.Buffer
		app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(&logBuf, nil))})
		app.Public().Get("/f/{key...}", func(ctx context.Context, in struct {
			Key string `path:"key"`
		}) (bites.File, error) {
			return storage.Serve(ctx, wrapped, in.Key)
		})
		bitetest.New(t, app).Get("/f/same.txt").Expect(500)
		if !strings.Contains(logBuf.String(), storage.ErrChanged.Error()) {
			t.Fatalf("log = %q, want it to contain ErrChanged", logBuf.String())
		}
	})
}

type raceStore struct {
	storage.Store
	beforeOpen func()
}

func (r *raceStore) Open(ctx context.Context, key string) (io.ReadSeekCloser, error) {
	if r.beforeOpen != nil {
		r.beforeOpen()
	}
	return r.Store.Open(ctx, key)
}

func TestS3OpenHandlesUnknownContentLengthAndEmptyETag(t *testing.T) {
	var sawEmptyIfMatch atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := r.Header["If-Match"]; ok && r.Header.Get("If-Match") == "" {
			sawEmptyIfMatch.Store(true)
		}
		// Flush headers first so Go's HTTP server uses chunked encoding (ContentLength == -1) and no ETag.
		if rng := r.Header.Get("Range"); rng == "bytes=5-" {
			w.WriteHeader(http.StatusPartialContent)
			w.(http.Flusher).Flush()
			io.WriteString(w, "world")
			return
		}
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		io.WriteString(w, "helloworld")
	}))
	defer srv.Close()
	s := storage.NewS3(storage.S3Options{
		Endpoint:    srv.URL,
		Region:      "us-east-1",
		Bucket:      "b",
		Credentials: storage.StaticCredentials("a", "s", ""),
	})
	rc, err := s.Open(context.Background(), "chunked.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	if _, err := rc.Seek(0, io.SeekEnd); err == nil {
		t.Fatal("SeekEnd on unknown ContentLength succeeded, want error")
	}
	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("ReadAll on chunked body: %v", err)
	}
	if string(got) != "helloworld" {
		t.Fatalf("got %q, want %q", got, "helloworld")
	}
	if _, err := rc.Seek(5, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	part, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("ReadAll after SeekStart: %v", err)
	}
	if string(part) != "world" {
		t.Fatalf("after seek got %q, want %q", part, "world")
	}
	if sawEmptyIfMatch.Load() {
		t.Fatal("sent an empty If-Match header when ETag was empty")
	}
}

type captureDoer struct {
	mu  sync.Mutex
	req *http.Request
}

func (d *captureDoer) Do(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		io.Copy(io.Discard, r.Body)
		r.Body.Close()
	}
	d.mu.Lock()
	d.req = r.Clone(r.Context())
	d.mu.Unlock()
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Etag": {`"e"`}},
		Body:       io.NopCloser(strings.NewReader("")),
	}, nil
}

func TestS3SigV4CollapsesSequentialSpacesInCanonicalHeaders(t *testing.T) {
	clk := bitetest.NewClock()

	signFor := func(metaVal string) string {
		d := &captureDoer{}
		s := storage.NewS3(storage.S3Options{
			Endpoint:    "https://s3.example.com",
			Region:      "us-east-1",
			Bucket:      "b",
			Credentials: storage.StaticCredentials("AKIAEXAMPLE", "SECRETEXAMPLE", ""),
			HTTPClient:  d,
			Clock:       clk,
		})
		_, err := s.Put(context.Background(), "k.txt", strings.NewReader("hi"), storage.PutOptions{
			Size:     2,
			Metadata: map[string]string{"note": metaVal},
		})
		if err != nil {
			t.Fatalf("Put(%q): %v", metaVal, err)
		}
		return d.req.Header.Get("Authorization")
	}

	base := signFor("a b")
	for _, v := range []string{"a  b", "a    b", "  a   b  "} {
		if got := signFor(v); got != base {
			t.Fatalf("Authorization for metadata %q = %q, want %q (same as collapsed \"a b\")", v, got, base)
		}
	}
}

func TestS3SigV4LowercasesHostAndStripsDefaultPorts(t *testing.T) {
	clk := bitetest.NewClock()
	ctx := context.Background()

	makeStore := func(endpoint string) (*storage.S3, *captureDoer) {
		d := &captureDoer{}
		return storage.NewS3(storage.S3Options{
			Endpoint:    endpoint,
			Region:      "us-east-1",
			Bucket:      "b",
			Credentials: storage.StaticCredentials("AKIAEXAMPLE", "SECRETEXAMPLE", ""),
			HTTPClient:  d,
			Clock:       clk,
		}), d
	}

	for _, tc := range []struct {
		name      string
		canonical string
		variants  []string
		wantHost  string
	}{
		{
			name:      "https default port 443",
			canonical: "https://s3.example.com",
			variants:  []string{"https://S3.EXAMPLE.COM", "https://S3.Example.Com:443", "https://s3.example.com:443"},
			wantHost:  "s3.example.com",
		},
		{
			name:      "http default port 80",
			canonical: "http://s3.example.com",
			variants:  []string{"http://S3.EXAMPLE.COM", "http://S3.Example.Com:80", "http://s3.example.com:80"},
			wantHost:  "s3.example.com",
		},
		{
			name:      "https non-default port preserved and lowercased",
			canonical: "https://s3.example.com:8443",
			variants:  []string{"https://S3.EXAMPLE.COM:8443"},
			wantHost:  "s3.example.com:8443",
		},
		{
			name:      "http non-default port preserved and lowercased",
			canonical: "http://s3.example.com:443",
			variants:  []string{"http://S3.EXAMPLE.COM:443"},
			wantHost:  "s3.example.com:443",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			canonS, canonD := makeStore(tc.canonical)
			if _, err := canonS.Stat(ctx, "k.txt"); err != nil {
				t.Fatal(err)
			}
			canonAuth := canonD.req.Header.Get("Authorization")
			canonGet, err := canonS.PresignGet(ctx, "k.txt", storage.GetURL{Expires: time.Minute})
			if err != nil {
				t.Fatal(err)
			}
			canonPut, err := canonS.PresignPut(ctx, "k.txt", storage.PutURL{Expires: time.Minute, Size: 5})
			if err != nil {
				t.Fatal(err)
			}

			for _, ep := range tc.variants {
				s, d := makeStore(ep)
				if _, err := s.Stat(ctx, "k.txt"); err != nil {
					t.Fatal(err)
				}
				if d.req.URL.Host != tc.wantHost {
					t.Errorf("%s: request URL host = %q, want %q", ep, d.req.URL.Host, tc.wantHost)
				}
				if got := d.req.Header.Get("Authorization"); got != canonAuth {
					t.Errorf("%s: Authorization = %q, want %q", ep, got, canonAuth)
				}
				g, err := s.PresignGet(ctx, "k.txt", storage.GetURL{Expires: time.Minute})
				if err != nil {
					t.Fatal(err)
				}
				if g.URL != canonGet.URL {
					t.Errorf("%s: PresignGet URL = %q, want %q", ep, g.URL, canonGet.URL)
				}
				p, err := s.PresignPut(ctx, "k.txt", storage.PutURL{Expires: time.Minute, Size: 5})
				if err != nil {
					t.Fatal(err)
				}
				if p.URL != canonPut.URL {
					t.Errorf("%s: PresignPut URL = %q, want %q", ep, p.URL, canonPut.URL)
				}
			}
		})
	}
}

func TestS3CompleteMultipartUploadHandlesErrorsKeepalivesAndAborts(t *testing.T) {
	payload := make([]byte, (8<<20)+1) // > 1 part triggers multipart upload
	for _, tc := range []struct {
		name      string
		respond   func(w http.ResponseWriter)
		wantErr   bool
		wantAbort bool
	}{
		{
			name: "200 embedded XML error aborts upload",
			respond: func(w http.ResponseWriter) {
				w.WriteHeader(http.StatusOK)
				io.WriteString(w, `<Error><Code>InternalError</Code><Message>boom</Message></Error>`)
			},
			wantErr:   true,
			wantAbort: true,
		},
		{
			name: "truncated XML body fails and aborts upload",
			respond: func(w http.ResponseWriter) {
				w.WriteHeader(http.StatusOK)
				io.WriteString(w, `<CompleteMultipartUploadResult><ETag>"abc"`)
			},
			wantErr:   true,
			wantAbort: true,
		},
		{
			name: "mid-stream disconnect fails and aborts upload",
			respond: func(w http.ResponseWriter) {
				w.Header().Set("Content-Length", "100")
				w.WriteHeader(http.StatusOK)
				io.WriteString(w, "   ")
				if hj, ok := w.(http.Hijacker); ok {
					conn, _, err := hj.Hijack()
					if err == nil {
						conn.Close()
					}
				}
			},
			wantErr:   true,
			wantAbort: true,
		},
		{
			name: "large whitespace keepalive before valid result succeeds",
			respond: func(w http.ResponseWriter) {
				w.WriteHeader(http.StatusOK)
				w.Write(bytes.Repeat([]byte(" "), 100<<10))
				io.WriteString(w, `<CompleteMultipartUploadResult><ETag>"done-etag"</ETag></CompleteMultipartUploadResult>`)
			},
			wantErr:   false,
			wantAbort: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var aborted atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				switch {
				case r.Method == http.MethodPost && q.Has("uploads"):
					w.WriteHeader(http.StatusOK)
					io.WriteString(w, `<InitiateMultipartUploadResult><UploadId>u1</UploadId></InitiateMultipartUploadResult>`)
				case r.Method == http.MethodPut && q.Get("uploadId") == "u1":
					io.Copy(io.Discard, r.Body)
					w.Header().Set("ETag", `"p1"`)
					w.WriteHeader(http.StatusOK)
				case r.Method == http.MethodPost && q.Get("uploadId") == "u1":
					io.Copy(io.Discard, r.Body)
					tc.respond(w)
				case r.Method == http.MethodDelete && q.Get("uploadId") == "u1":
					aborted.Store(true)
					w.WriteHeader(http.StatusNoContent)
				default:
					http.Error(w, "unexpected", 400)
				}
			}))
			defer srv.Close()
			s := storage.NewS3(storage.S3Options{
				Endpoint:    srv.URL,
				Region:      "us-east-1",
				Bucket:      "b",
				Credentials: storage.StaticCredentials("a", "s", ""),
			})
			obj, err := s.Put(context.Background(), "big.bin", bytes.NewReader(payload), storage.PutOptions{})
			if (err != nil) != tc.wantErr {
				t.Fatalf("Put err = %v, wantErr %v", err, tc.wantErr)
			}
			if aborted.Load() != tc.wantAbort {
				t.Fatalf("aborted = %v, want %v", aborted.Load(), tc.wantAbort)
			}
			if !tc.wantErr && obj.ETag != "done-etag" {
				t.Fatalf("ETag = %q, want done-etag", obj.ETag)
			}
		})
	}
}

func TestS3CopyHandlesReadErrorsTruncatedXMLAndKeepalives(t *testing.T) {
	for _, tc := range []struct {
		name    string
		respond func(w http.ResponseWriter)
		wantErr bool
	}{
		{
			name: "truncated XML returns error",
			respond: func(w http.ResponseWriter) {
				w.WriteHeader(http.StatusOK)
				io.WriteString(w, `<CopyObjectResult><ETag>"abc"`)
			},
			wantErr: true,
		},
		{
			name: "empty 200 body returns error",
			respond: func(w http.ResponseWriter) {
				w.WriteHeader(http.StatusOK)
			},
			wantErr: true,
		},
		{
			name: "mid-stream disconnect returns error",
			respond: func(w http.ResponseWriter) {
				w.Header().Set("Content-Length", "100")
				w.WriteHeader(http.StatusOK)
				if hj, ok := w.(http.Hijacker); ok {
					conn, _, err := hj.Hijack()
					if err == nil {
						conn.Close()
					}
				}
			},
			wantErr: true,
		},
		{
			name: "200 embedded error returns error",
			respond: func(w http.ResponseWriter) {
				w.WriteHeader(http.StatusOK)
				io.WriteString(w, `<Error><Code>InternalError</Code><Message>copy failed</Message></Error>`)
			},
			wantErr: true,
		},
		{
			name: "large whitespace keepalive before CopyObjectResult succeeds",
			respond: func(w http.ResponseWriter) {
				w.WriteHeader(http.StatusOK)
				w.Write(bytes.Repeat([]byte(" \n"), 50<<10))
				io.WriteString(w, `<CopyObjectResult><ETag>"ok"</ETag></CopyObjectResult>`)
			},
			wantErr: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				tc.respond(w)
			}))
			defer srv.Close()
			s := storage.NewS3(storage.S3Options{
				Endpoint:    srv.URL,
				Region:      "us-east-1",
				Bucket:      "b",
				Credentials: storage.StaticCredentials("a", "s", ""),
			})
			err := s.Copy(context.Background(), "from.txt", "to.txt")
			if (err != nil) != tc.wantErr {
				t.Fatalf("Copy err = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func TestS3Maps409ConditionalRequestConflictToErrExists(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusConflict)
		io.WriteString(w, `<Error><Code>ConditionalRequestConflict</Code><Message>conflict</Message></Error>`)
	}))
	defer srv.Close()
	s := storage.NewS3(storage.S3Options{
		Endpoint:    srv.URL,
		Region:      "us-east-1",
		Bucket:      "b",
		Credentials: storage.StaticCredentials("a", "s", ""),
	})
	_, err := s.Put(context.Background(), "k.txt", strings.NewReader("hi"), storage.PutOptions{Size: 2, IfNoneMatch: true})
	if !errors.Is(err, storage.ErrExists) {
		t.Fatalf("Put 409 ConditionalRequestConflict = %v, want ErrExists", err)
	}
}

// A store that keeps objects as files refuses a part of a key longer than a file name holds, which
// S3 itself accepts, with KeyTooLongError.
func TestS3AnswersAKeyTheStoreHoldsNoNameForAsTheStoreInterfaceSays(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, `<Error><Code>KeyTooLongError</Code><Message>Your key is too long.</Message></Error>`)
	}))
	defer srv.Close()
	s := storage.NewS3(storage.S3Options{
		Endpoint:    srv.URL,
		Region:      "us-east-1",
		Bucket:      "b",
		Credentials: storage.StaticCredentials("a", "s", ""),
	})
	ctx := context.Background()
	key := strings.Repeat("n", 300)
	_, put := s.Put(ctx, key, strings.NewReader("hi"), storage.PutOptions{Size: 2})
	_, multipart := s.Put(ctx, key, strings.NewReader("hi"), storage.PutOptions{})
	for call, err := range map[string]error{"Put": put, "multipart Put": multipart, "Copy": s.Copy(ctx, "a.txt", key)} {
		var hs bites.HasStatus
		if !errors.Is(err, storage.ErrInvalidKey) || !errors.As(err, &hs) || hs.HTTPError().Status != 400 {
			t.Errorf("%s = %v, want ErrInvalidKey, a 400", call, err)
		} else if strings.Contains(hs.HTTPError().Message, "nnn") {
			t.Errorf("%s answers the client with the key: %q", call, hs.HTTPError().Message)
		}
	}
	if _, err := s.Open(ctx, key); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("Open = %v, want ErrNotFound: the store holds nothing under such a key", err)
	}
	if err := s.Delete(ctx, key); err != nil {
		t.Errorf("Delete = %v, want nil", err)
	}
}

type concurrentGetBodyDoer struct{}

func (concurrentGetBodyDoer) Do(r *http.Request) (*http.Response, error) {
	if r.GetBody == nil {
		return nil, errors.New("expected GetBody to be set")
	}
	var wg sync.WaitGroup
	wg.Add(3)
	// Concurrently read req.Body and two GetBody clones to expose any shared *bytes.Reader race under -race.
	go func() {
		defer wg.Done()
		io.Copy(io.Discard, r.Body)
		r.Body.Close()
	}()
	for range 2 {
		go func() {
			defer wg.Done()
			rc, err := r.GetBody()
			if err != nil {
				return
			}
			io.Copy(io.Discard, rc)
			rc.Close()
		}()
	}
	wg.Wait()
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Etag": {`"e"`}},
		Body:       io.NopCloser(strings.NewReader("")),
	}, nil
}

func TestS3GetBodyDoesNotRaceAcrossConcurrentRetries(t *testing.T) {
	s := storage.NewS3(storage.S3Options{
		Endpoint:    "https://s3.example.com",
		Region:      "us-east-1",
		Bucket:      "b",
		Credentials: storage.StaticCredentials("a", "s", ""),
		HTTPClient:  concurrentGetBodyDoer{},
	})
	// Unknown size <= 8 MiB buffers into a *bytes.Reader and sets req.GetBody.
	if _, err := s.Put(context.Background(), "k.txt", strings.NewReader("hello world"), storage.PutOptions{}); err != nil {
		t.Fatal(err)
	}
}

func TestPresignRejectsSubSecondExpires(t *testing.T) {
	ctx := context.Background()
	s3Store := storage.NewS3(storage.S3Options{
		Endpoint:    "https://s3.example.com",
		Region:      "us-east-1",
		Bucket:      "b",
		Credentials: storage.StaticCredentials("a", "s", ""),
	})
	memStore := storage.NewMemory(storage.MemoryOptions{})
	for name, p := range map[string]storage.Presigner{"s3": s3Store, "memory": memStore} {
		if _, err := p.PresignGet(ctx, "k.txt", storage.GetURL{Expires: 500 * time.Millisecond}); err == nil {
			t.Errorf("%s: PresignGet accepted 500ms Expires", name)
		}
		if _, err := p.PresignPut(ctx, "k.txt", storage.PutURL{Expires: 500 * time.Millisecond, Size: 1}); err == nil {
			t.Errorf("%s: PresignPut accepted 500ms Expires", name)
		}
	}
}

type failAtEOFReader struct {
	data []byte
	err  error
}

func (r *failAtEOFReader) Read(p []byte) (int, error) {
	if len(r.data) > 0 {
		n := copy(p, r.data)
		r.data = r.data[n:]
		return n, nil
	}
	return 0, r.err
}

func TestPutPropagatesReadErrorAtExactSizeOrMaxSizeBoundary(t *testing.T) {
	boom := errors.New("connection reset")
	m := storage.NewMemory(storage.MemoryOptions{MaxSize: 5})
	ctx := context.Background()
	if _, err := m.Put(ctx, "exact.txt", &failAtEOFReader{data: []byte("12345"), err: boom}, storage.PutOptions{Size: 5}); !errors.Is(err, boom) {
		t.Fatalf("Put at exact Size boundary = %v, want %v", err, boom)
	}
	if _, err := m.Put(ctx, "max.txt", &failAtEOFReader{data: []byte("12345"), err: boom}, storage.PutOptions{}); !errors.Is(err, boom) {
		t.Fatalf("Put at exact MaxSize boundary = %v, want %v", err, boom)
	}
}

type dummyRoundTripper struct{}

func (dummyRoundTripper) RoundTrip(*http.Request) (*http.Response, error) { return nil, nil }

func TestNewS3HandlesCustomDefaultTransportBucketValidationAndAttachmentDotNames(t *testing.T) {
	orig := http.DefaultTransport
	http.DefaultTransport = dummyRoundTripper{}
	defer func() { http.DefaultTransport = orig }()

	// Must not panic when http.DefaultTransport is not *http.Transport.
	s := storage.NewS3(storage.S3Options{
		Endpoint:    "https://s3.example.com",
		Region:      "us-east-1",
		Bucket:      "my+bucket",
		Credentials: storage.StaticCredentials("a", "s", ""),
	})

	// Bucket is uriEncoded in path.
	g, err := s.PresignGet(context.Background(), "a.txt", storage.GetURL{Attachment: "dir/.."})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(g.URL, "/my%2Bbucket/a.txt?") {
		t.Fatalf("PresignGet URL = %q, want uri-encoded bucket /my%%2Bbucket/", g.URL)
	}
	if strings.Contains(g.URL, "filename") {
		t.Fatalf("PresignGet URL = %q, must not emit filename=.. for Attachment \"dir/..\"", g.URL)
	}

	// Control chars in Bucket are refused.
	func() {
		defer func() {
			if recover() == nil {
				t.Error("NewS3 accepted control character in Bucket")
			}
		}()
		storage.NewS3(storage.S3Options{
			Endpoint:    "https://s3.example.com",
			Region:      "us-east-1",
			Bucket:      "bad\nbucket",
			Credentials: storage.StaticCredentials("a", "s", ""),
		})
	}()

	// Memory.PresignGet rejects "." and ".." attachment names.
	m := storage.NewMemory(storage.MemoryOptions{})
	for _, att := range []string{".", "..", "a/.", "a/..", `a\..`} {
		sg, err := m.PresignGet(context.Background(), "a.txt", storage.GetURL{Attachment: att})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(sg.URL, "attachment=") {
			t.Errorf("Memory.PresignGet(Attachment=%q) emitted attachment param: %s", att, sg.URL)
		}
	}
}
