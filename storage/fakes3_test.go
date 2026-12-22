package storage_test

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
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

	"github.com/nevindra/bites/httpclient"
	"github.com/nevindra/bites/storage"
)

// s3Server is a store in this process that speaks as much of the S3 API as the S3 disk uses, so the
// disk is held to storage.Store with no store to start. It answers as AWS documents, and rawKeys
// makes it one that ignores encoding-type.
type s3Server struct {
	srv     *httptest.Server
	rawKeys bool
	conns   atomic.Int32
	written atomic.Int64 // bytes of bodies sent

	mu      sync.Mutex
	objs    map[string]fakeObject
	mod     map[string]time.Time
	uploads map[string]*s3Upload
	seq     int
	log     []string // "GET bytes=0-9" for each request
}

type s3Upload struct {
	key    string
	header http.Header
	parts  map[int][]byte
}

func startS3(t *testing.T) *s3Server {
	t.Helper()
	f := &s3Server{objs: map[string]fakeObject{}, mod: map[string]time.Time{}, uploads: map[string]*s3Upload{}}
	f.srv = httptest.NewUnstartedServer(f)
	f.srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			f.conns.Add(1)
		}
	}
	f.srv.Start()
	t.Cleanup(f.srv.Close)
	return f
}

// disk is an S3 disk on f with the given client, nil for the default one.
func (f *s3Server) disk(max int64, hc httpclient.Doer) *storage.S3 {
	return storage.NewS3(storage.S3Options{Endpoint: f.srv.URL, Region: "us-east-1", Bucket: "bucket",
		Credentials: storage.StaticCredentials("a", "b", ""), MaxSize: max, HTTPClient: hc})
}

func (f *s3Server) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.log)
}

func (f *s3Server) fail(w http.ResponseWriter, status int, code string) {
	w.WriteHeader(status)
	fmt.Fprintf(w, "<Error><Code>%s</Code><Message>%s</Message></Error>", code, code)
}

func storedHeaders(h http.Header) http.Header {
	out := http.Header{}
	for k, v := range h {
		if k == "Content-Type" || k == "Cache-Control" || k == "Content-Encoding" || strings.HasPrefix(k, "X-Amz-Meta-") {
			out[k] = v
		}
	}
	return out
}

func etagOfBody(b []byte) string { s := md5.Sum(b); return `"` + hex.EncodeToString(s[:]) + `"` }

func (f *s3Server) put(key string, b []byte, h http.Header) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.objs[key], f.mod[key] = fakeObject{body: b, header: h}, time.Now()
}

type countWriter struct {
	http.ResponseWriter
	n *atomic.Int64
}

func (c countWriter) Write(p []byte) (int, error) {
	n, err := c.ResponseWriter.Write(p)
	c.n.Add(int64(n))
	return n, err
}

func (f *s3Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return // the client left in the middle: nothing is stored
	}
	q := r.URL.Query()
	key, isKey := strings.CutPrefix(r.URL.Path, "/bucket/")
	f.mu.Lock()
	f.log = append(f.log, strings.TrimSpace(r.Method+" "+r.Header.Get("Range")))
	o, ok := f.objs[key]
	mod := f.mod[key]
	up := f.uploads[q.Get("uploadId")]
	f.mu.Unlock()
	taken := func() bool { // under f.mu
		_, ok := f.objs[key]
		return ok && r.Header.Get("If-None-Match") == "*"
	}
	switch {
	case !isKey && r.Method == "GET":
		f.list(w, q)
	case !isKey:
	case r.Method == "POST" && q.Has("uploads"):
		f.mu.Lock()
		f.seq++
		id := strconv.Itoa(f.seq)
		f.uploads[id] = &s3Upload{key: key, header: storedHeaders(r.Header), parts: map[int][]byte{}}
		f.mu.Unlock()
		fmt.Fprintf(w, "<InitiateMultipartUploadResult><UploadId>%s</UploadId></InitiateMultipartUploadResult>", id)
	case q.Has("uploadId") && up == nil:
		f.fail(w, 404, "NoSuchUpload")
	case q.Has("uploadId") && r.Method == "PUT":
		n, _ := strconv.Atoi(q.Get("partNumber"))
		f.mu.Lock()
		up.parts[n] = body
		f.mu.Unlock()
		w.Header().Set("ETag", etagOfBody(body))
	case q.Has("uploadId") && r.Method == "DELETE":
		f.mu.Lock()
		delete(f.uploads, q.Get("uploadId"))
		f.mu.Unlock()
		w.WriteHeader(204)
	case q.Has("uploadId"):
		var whole []byte
		f.mu.Lock()
		defer f.mu.Unlock()
		if taken() {
			f.fail(w, 412, "PreconditionFailed")
			return
		}
		for i := 1; i <= len(up.parts); i++ {
			whole = append(whole, up.parts[i]...)
		}
		f.objs[key], f.mod[key] = fakeObject{body: whole, header: up.header}, time.Now()
		delete(f.uploads, q.Get("uploadId"))
		fmt.Fprintf(w, "<CompleteMultipartUploadResult><ETag>%s</ETag></CompleteMultipartUploadResult>", etagOfBody(whole))
	case r.Method == "PUT" && r.Header.Get("X-Amz-Copy-Source") != "":
		from, _ := url.PathUnescape(strings.TrimPrefix(r.Header.Get("X-Amz-Copy-Source"), "/bucket/"))
		f.mu.Lock()
		src, ok := f.objs[from]
		if ok {
			f.objs[key], f.mod[key] = src, time.Now()
		}
		f.mu.Unlock()
		if !ok {
			f.fail(w, 404, "NoSuchKey")
			return
		}
		io.WriteString(w, "<CopyObjectResult></CopyObjectResult>")
	case r.Method == "PUT":
		f.mu.Lock()
		defer f.mu.Unlock()
		if taken() {
			f.fail(w, 412, "PreconditionFailed")
			return
		}
		f.objs[key], f.mod[key] = fakeObject{body: body, header: storedHeaders(r.Header)}, time.Now()
		w.Header().Set("ETag", etagOfBody(body))
	case r.Method == "DELETE":
		f.mu.Lock()
		delete(f.objs, key)
		f.mu.Unlock()
		w.WriteHeader(204)
	case !ok:
		f.fail(w, 404, "NoSuchKey")
	default:
		for k, v := range o.header {
			w.Header()[k] = v
		}
		w.Header().Set("ETag", etagOfBody(o.body))
		w.Header().Set("Content-Length", strconv.Itoa(len(o.body)))
		http.ServeContent(countWriter{w, &f.written}, r, "", mod, bytes.NewReader(o.body))
	}
}

func (f *s3Server) list(w http.ResponseWriter, q url.Values) {
	limit, _ := strconv.Atoi(q.Get("max-keys"))
	after := q.Get("start-after") + q.Get("continuation-token")
	f.mu.Lock()
	defer f.mu.Unlock()
	var keys []string
	for k := range f.objs {
		if strings.HasPrefix(k, q.Get("prefix")) && k > after {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	io.WriteString(w, "<ListBucketResult>")
	enc := func(k string) string { var b bytes.Buffer; xml.EscapeText(&b, []byte(k)); return b.String() }
	if q.Get("encoding-type") == "url" && !f.rawKeys {
		io.WriteString(w, "<EncodingType>url</EncodingType>")
		enc = func(k string) string { return strings.ReplaceAll(url.QueryEscape(k), "%2F", "/") }
	}
	if len(keys) > limit {
		keys = keys[:limit]
		var next bytes.Buffer
		xml.EscapeText(&next, []byte(keys[limit-1]))
		fmt.Fprintf(w, "<IsTruncated>true</IsTruncated><NextContinuationToken>%s</NextContinuationToken>", next.String())
	}
	for _, k := range keys {
		fmt.Fprintf(w, "<Contents><Key>%s</Key><Size>%d</Size><LastModified>%s</LastModified><ETag>%s</ETag></Contents>",
			enc(k), len(f.objs[k].body), f.mod[k].UTC().Format("2006-01-02T15:04:05.000Z"), etagOfBody(f.objs[k].body))
	}
	io.WriteString(w, "</ListBucketResult>")
}

var errReplyLost = errors.New("the connection was lost before the answer came")

// losesReplies makes a request and then loses its answer, every other time a request like it is
// made, when lose says it may.
type losesReplies struct {
	lose func(*http.Request) bool
	mu   sync.Mutex
	seen map[string]int
	lost int
}

func (l *losesReplies) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := http.DefaultTransport.RoundTrip(r)
	if err != nil || !l.lose(r) {
		return resp, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.seen == nil {
		l.seen = map[string]int{}
	}
	id := r.Method + r.URL.String()
	l.seen[id]++
	if l.seen[id]%2 == 0 {
		return resp, nil
	}
	l.lost++
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return nil, errReplyLost
}

// retrying is an httpclient.Client that repeats what is safe over rt, and can carry any object.
func retrying(rt http.RoundTripper) *httpclient.Client {
	return httpclient.New(httpclient.Options{Transport: rt, Log: slog.New(slog.DiscardHandler), Timeout: time.Hour, MaxResponseBody: 2 << 30,
		Retry: httpclient.Retry{MaxAttempts: 6, BaseDelay: time.Millisecond, MaxDelay: time.Millisecond}})
}

var bg = context.Background()
