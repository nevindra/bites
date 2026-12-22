package storage

import (
	"bufio"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/httpclient"
	"github.com/nevindra/bites/internal/place"
	"github.com/nevindra/bites/internal/servehook"
)

const (
	s3MaxObject      int64 = 5 << 30 // the most one PUT, and one copy, takes
	s3PartSize             = 8 << 20 // a part of an upload whose size is not known (the least S3 takes is 5 MiB)
	s3ErrorBody            = 64 << 10
	s3KeepaliveBytes       = 1 << 20 // leading whitespace keepalives S3 sends during CompleteMultipartUpload / CopyObject
)

// Credentials are the keys a request to the store is signed with. The zero value has no keys.
type Credentials struct {
	// AccessKey and SecretKey are the key pair. Both are required.
	AccessKey, SecretKey string
	// SessionToken is the third part of temporary credentials, empty for a long-lived key.
	SessionToken string
}

// CredentialsFunc returns the credentials to sign one request with. S3 calls it for every request
// and every temporary URL, never holding the result, so a function that fetches rotating
// credentials (an instance role, a web identity, a vault) caches them itself until shortly before
// they expire. It must be safe for concurrent use and return quickly: it runs on the request's
// path, with the request's context. An error fails the call before anything is sent, with
// Error.Sent false. Most applications give StaticCredentials.
type CredentialsFunc func(ctx context.Context) (Credentials, error)

// StaticCredentials returns a CredentialsFunc that always answers with these keys, read by the
// application from its configuration ([config] keeps a secret out of a log). sessionToken is empty
// for a long-lived key. It panics, "storage.StaticCredentials: reason" and "registered at file.go:N" on the
// next line, when the access key or the secret key is empty.
func StaticCredentials(accessKey, secretKey, sessionToken string) CredentialsFunc {
	if accessKey == "" || secretKey == "" {
		_, file, line, _ := runtime.Caller(1)
		panic(fmt.Sprintf("storage.StaticCredentials: the access key or the secret key is empty: give the credentials from the application's configuration\n\tregistered at %s", place.Of(file, line)))
	}
	c := Credentials{AccessKey: accessKey, SecretKey: secretKey, SessionToken: sessionToken}
	return func(context.Context) (Credentials, error) { return c, nil }
}

// S3Options configure the S3 disk. Region, Bucket and Credentials are required.
type S3Options struct {
	// Endpoint is the address of the store, "https://s3.eu-west-1.amazonaws.com" or
	// "http://127.0.0.1:9000", with a scheme and a host and no path. Empty is AWS in Region:
	// "https://s3.<Region>.amazonaws.com". Cloudflare R2 is "https://<account>.r2.cloudflarestorage.com"
	// with Region "auto"; MinIO is its address with any Region ("us-east-1").
	Endpoint string
	// Region is the region the requests are signed for. Required.
	Region string
	// Bucket is the bucket that holds the objects, addressed in the path ("<endpoint>/<bucket>/<key>"),
	// which every S3 API accepts. Required.
	Bucket string
	// Credentials gives the keys every request is signed with. Required: StaticCredentials for a
	// key read from the application's configuration, or a CredentialsFunc of the application's for
	// rotating credentials (an instance role, IRSA or a web identity, which this package does not
	// fetch itself; ADR 0106 says why and what the door is). Nothing is looked up in the
	// environment.
	Credentials CredentialsFunc
	// MaxSize is the largest object Put accepts, in bytes. Zero is DefaultMaxSize (1 GiB); above
	// 5 GiB, which S3 takes in one request, or negative is refused.
	MaxSize int64
	// HTTPClient makes the requests: an *http.Client, or the httpclient module's *Client, whose
	// failures say whether the request was sent and which retries what is safe. Give S3 a Client of
	// its own: NewS3 refuses an httpclient.Client whose Timeout is zero (30 seconds for each attempt
	// from the request to the last byte of its body) or whose MaxResponseBody is under MaxSize, since
	// either stops a large object. The calls that do the same work when repeated (all but the two
	// that begin and end a multipart upload, and a Put with IfNoneMatch) are declared idempotent with
	// httpclient.Idempotent, and a part held in memory has GetBody, so a Client with Retry repeats
	// them; a body streamed from the caller is sent once. A Put with IfNoneMatch whose answer is lost
	// is an error with Sent true, and the object may be stored. Nil is a
	// *http.Client with a transport that keeps up to 32 idle connections to the store and waits 60
	// seconds for its answer, and no timeout of its own: an object is streamed, so the request's
	// context is the bound. A client given has the same responsibility, and must not follow
	// redirects, which would send the signature somewhere the store did not name. An Error's Sent is
	// read from the request's trace, which both clients fire.
	HTTPClient httpclient.Doer
	// Clock gives the time a request or a temporary URL is signed at. Nil is the system clock.
	Clock bites.Clock
}

// S3 keeps objects in a bucket of an S3-compatible store, speaking the S3 REST API with its own
// request signer (ADR 0106). It is private: an object is reached through the application's own
// handlers or through a temporary URL.
//
// Put streams a body of known size in one request without holding it, and a body of unknown size
// in parts of 8 MiB, aborting the upload when it fails so no part stays billed. A body sent over a
// URL that is not https is not signed (the payload hash is "UNSIGNED-PAYLOAD"), so use https to a
// store you do not own. S3 is a Presigner. It does not retry: wrap what needs it in the
// application, where it knows which calls are safe to repeat; an Error says whether the request
// was sent.
type S3 struct {
	creds  CredentialsFunc
	region string
	base   *url.URL
	bucket string
	max    int64
	hc     httpclient.Doer
	clock  bites.Clock
}

// ComponentName is "s3storage", which makes it a Component of the app.
func (s *S3) ComponentName() string { return "s3storage" }

// NewS3 returns the S3 disk. It panics, "storage.NewS3: reason" and "registered at file.go:N" on
// the next line, when Region or Bucket is empty, Credentials is nil, the Endpoint is not an
// http or https address without a path, the Bucket has a character a path-style address cannot
// carry, or MaxSize is negative or over 5 GiB. It calls nothing: use Check at start to learn that
// the credentials and the bucket work.
func NewS3(o S3Options) *S3 {
	refuse := func(format string, args ...any) {
		_, file, line, _ := runtime.Caller(2)
		panic(fmt.Sprintf("storage.NewS3: %s\n\tregistered at %s", fmt.Sprintf(format, args...), place.Of(file, line)))
	}
	switch {
	case o.Region == "":
		refuse(`Region is empty: give the region the bucket is in ("eu-west-1"), "auto" for R2, or "us-east-1" for MinIO`)
	case badBucket(o.Bucket):
		refuse("Bucket %q is not a bucket name: give the name alone, without a slash or control character", o.Bucket)
	case o.Credentials == nil:
		refuse("Credentials is nil: give storage.StaticCredentials(accessKey, secretKey, \"\") with the keys from the application's configuration, or a CredentialsFunc")
	case o.MaxSize < 0 || o.MaxSize > s3MaxObject:
		refuse("MaxSize %d is outside 0 to %d: S3 takes an object of at most 5 GiB in one request; give 0 for %d", o.MaxSize, s3MaxObject, DefaultMaxSize)
	}
	if o.MaxSize == 0 {
		o.MaxSize = DefaultMaxSize
	}
	if o.Endpoint == "" {
		o.Endpoint = "https://s3." + o.Region + ".amazonaws.com"
	}
	u, err := url.Parse(o.Endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.User != nil {
		refuse("Endpoint %q is not an address: give it as https://host or http://host:port, with no path", o.Endpoint)
	}
	u.Path = ""
	u.Host = canonicalHost(u.Scheme, u.Host)
	hc := o.HTTPClient
	if hc == nil {
		var tr *http.Transport
		if dt, ok := http.DefaultTransport.(*http.Transport); ok && dt != nil {
			tr = dt.Clone()
		} else {
			tr = &http.Transport{}
		}
		tr.MaxIdleConnsPerHost = 32
		tr.ResponseHeaderTimeout = 60 * time.Second
		hc = &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	if c, ok := hc.(*httpclient.Client); ok {
		if co := c.Options(); co.Timeout == 0 && o.MaxSize > 30<<20 {
			refuse("HTTPClient is an httpclient.Client with the default Timeout, 30 seconds for each attempt from the request to the last byte of its body, which stops an object that takes longer to stream: give S3 an httpclient.Client of its own with Timeout set for the largest object over your slowest link (MaxSize is %d bytes, which takes %s at 1 MiB/s), or lower MaxSize to 30 MiB or less", o.MaxSize, (time.Duration(o.MaxSize>>20) * time.Second))
		} else if co.MaxResponseBody != 0 && co.MaxResponseBody < o.MaxSize || co.MaxResponseBody == 0 && 10<<20 < o.MaxSize {
			refuse("HTTPClient is an httpclient.Client whose MaxResponseBody (%s) is under S3Options.MaxSize (%d bytes), so Open fails on a large object: raise its MaxResponseBody to at least MaxSize in an httpclient.Client of its own for S3, or lower MaxSize", capText(co.MaxResponseBody), o.MaxSize)
		}
	}
	return &S3{
		creds:  o.Credentials,
		region: o.Region,
		base:   u,
		bucket: o.Bucket,
		max:    o.MaxSize,
		hc:     hc,
		clock:  o.Clock,
	}
}

func canonicalHost(scheme, host string) string {
	h, port, err := net.SplitHostPort(host)
	if err != nil {
		return strings.ToLower(host)
	}
	h = strings.ToLower(h)
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		if strings.Contains(h, ":") {
			return "[" + h + "]"
		}
		return h
	}
	return net.JoinHostPort(h, port)
}

func capText(n int64) string {
	if n == 0 {
		return "10 MiB, the default"
	}
	return fmt.Sprintf("%d bytes", n)
}

// signer returns the signer for one request, with the credentials the application's function gives
// now. A failure or an empty key is an *Error with Sent false: nothing was sent.
func (s *S3) signer(ctx context.Context, op, key string) (signer, error) {
	c, err := s.creds(ctx)
	if err != nil {
		return signer{}, &Error{Op: op, Key: key, Err: fmt.Errorf("the credentials could not be fetched: %w", err)}
	}
	if c.AccessKey == "" || c.SecretKey == "" {
		return signer{}, &Error{Op: op, Key: key, Err: errors.New("the credentials function returned an empty AccessKey or SecretKey; it must return both, with SessionToken for temporary credentials")}
	}
	return signer{access: c.AccessKey, secret: c.SecretKey, token: c.SessionToken, region: s.region}, nil
}

func (s *S3) now() time.Time {
	if s.clock != nil {
		return s.clock.Now()
	}
	return time.Now()
}

func badBucket(b string) bool {
	if b == "" || strings.ContainsAny(b, "/?#% \\") {
		return true
	}
	for _, r := range b {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func (s *S3) path(key string) string {
	b := uriEncode(s.bucket, false)
	if key == "" {
		return "/" + b
	}
	return "/" + b + "/" + uriEncode(key, true)
}

// call is one request to the store.
type call struct {
	op, key, method string
	query           url.Values
	header          map[string]string
	body            io.Reader
	length          int64 // of body; 0 with a nil body
}

// send signs and makes a request. A response with a status of 300 or more is read into an *Error
// and closed; the caller gets a response only for a success.
func (s *S3) send(ctx context.Context, c call) (*http.Response, error) {
	cp := s.path(c.key)
	cq := canonicalQuery(c.query)
	u := s.base.String() + cp
	if cq != "" {
		u += "?" + cq
	}
	sg, err := s.signer(ctx, c.op, c.key)
	if err != nil {
		return nil, err
	}
	var sent atomic.Bool
	// Every call but the two that begin and end a multipart upload does the same work when it is
	// repeated (a PUT of the same bytes, a DELETE, a GET), so an httpclient.Client may repeat it after
	// it was sent; it is a declaration only that client reads. A create-only call is not one of them:
	// when its first answer is lost, the second finds the object the first made and says it exists.
	ctx = httpclient.Idempotent(ctx, c.method != "POST" && c.header["If-None-Match"] == "")
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{WroteHeaders: func() { sent.Store(true) }})
	req, err := http.NewRequestWithContext(ctx, c.method, u, nil)
	if err != nil {
		return nil, refused(c.op, c.key, err)
	}
	t := s.now()
	payload := emptyPayload
	if c.body != nil {
		payload = unsignedPayload
		req.Body = io.NopCloser(c.body)
		if br, ok := c.body.(*bytes.Reader); ok {
			// A part held in memory can be sent again, so the retries of an httpclient.Client apply
			// to it; a body streamed from the caller cannot, and is sent once. Snapshot the reader
			// value before sending so concurrent retries never race on a shared *bytes.Reader.
			orig := *br
			req.GetBody = func() (io.ReadCloser, error) {
				cp := orig
				cp.Seek(0, io.SeekStart)
				return io.NopCloser(&cp), nil
			}
		}
		req.ContentLength = c.length
		if c.length == 0 {
			req.Body = http.NoBody
		}
	}
	signed := map[string]string{
		"host":                 req.URL.Host,
		"x-amz-content-sha256": payload,
		"x-amz-date":           t.UTC().Format("20060102T150405Z"),
	}
	if sg.token != "" {
		signed["x-amz-security-token"] = sg.token
	}
	for k, v := range c.header {
		if strings.HasPrefix(k, "x-amz-") {
			signed[k] = v
		}
		req.Header.Set(k, v)
	}
	for k, v := range signed {
		if k != "host" {
			req.Header.Set(k, v)
		}
	}
	// The object is wanted as it is stored: without this net/http asks for gzip on a GET and not on a
	// HEAD, and unpacks an object stored with Content-Encoding: gzip, so its length is not Stat's.
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("Authorization", sg.authorize(c.method, cp, cq, signed, payload, t))
	resp, err := s.hc.Do(req)
	if err != nil {
		return nil, &Error{Op: c.op, Key: c.key, Sent: sent.Load(), Err: err}
	}
	if resp.StatusCode >= 300 {
		return nil, s.fail(c, resp)
	}
	return resp, nil
}

type s3Failure struct {
	XMLName   xml.Name `xml:"Error"`
	Code      string   `xml:"Code"`
	Message   string   `xml:"Message"`
	RequestID string   `xml:"RequestId"`
}

// fail reads the store's error answer and closes it.
func (s *S3) fail(c call, resp *http.Response) error {
	defer resp.Body.Close()
	var f s3Failure
	b, _ := io.ReadAll(io.LimitReader(resp.Body, s3ErrorBody))
	xml.Unmarshal(b, &f)
	return s.failure(c, resp.StatusCode, f)
}

func (s *S3) failure(c call, status int, f s3Failure) error {
	e := &Error{Op: c.op, Key: c.key, Status: status, Code: f.Code, Sent: true}
	switch {
	case status == 404 && (f.Code == "" || f.Code == "NoSuchKey" || f.Code == "NotFound"):
		e.Err = ErrNotFound
	case (status == 412 || (status == 409 && f.Code == "ConditionalRequestConflict")) && c.op == "put":
		e.Err = ErrExists
	case status == 412:
		e.Err = ErrChanged
	// S3 itself takes any key that passed checkKey. A store that keeps objects as files takes no
	// part longer than a file name: it can be written under no such key, and holds nothing there.
	case f.Code == "KeyTooLongError" && (c.op == "put" || c.op == "copy"):
		e.Err = invalidKey("a part of it is longer than the store holds")
	case f.Code == "KeyTooLongError":
		e.Err = ErrNotFound
	default:
		msg := f.Message
		if msg == "" {
			msg = http.StatusText(status)
		}
		if f.RequestID != "" {
			msg += " (request id " + f.RequestID + ")"
		}
		switch f.Code {
		case "AccessDenied":
			msg += ": check that the credentials may do this on the bucket"
		case "InvalidAccessKeyId", "SignatureDoesNotMatch":
			msg += ": check Credentials and Region of S3Options"
		case "NoSuchBucket":
			msg += ": the bucket does not exist at this Endpoint and Region"
		}
		e.Err = errors.New(msg)
	}
	return e
}

func etagOf(h http.Header) string { return strings.Trim(strings.TrimPrefix(h.Get("Etag"), "W/"), `"`) }

// storedEncoding is the Content-Encoding of the object's bytes. "aws-chunked" is how some clients
// frame an upload, which a few stores keep and give back though the bytes are not framed.
func storedEncoding(h http.Header) string {
	var out []string
	for _, v := range h.Values("Content-Encoding") {
		for enc := range strings.SplitSeq(v, ",") {
			if enc = strings.TrimSpace(enc); enc != "" && !strings.EqualFold(enc, "aws-chunked") && !strings.EqualFold(enc, "identity") {
				out = append(out, enc)
			}
		}
	}
	return strings.Join(out, ", ")
}

func (s *S3) object(key string, h http.Header, size int64) Object {
	o := Object{Key: key, Size: size, ETag: etagOf(h), ContentType: h.Get("Content-Type"), CacheControl: h.Get("Cache-Control"), ContentEncoding: storedEncoding(h)}
	for k, v := range h {
		if name, ok := strings.CutPrefix(strings.ToLower(k), "x-amz-meta-"); ok && len(v) > 0 {
			if o.Metadata == nil {
				o.Metadata = map[string]string{}
			}
			o.Metadata[name] = v[0]
		}
	}
	if t, err := http.ParseTime(h.Get("Last-Modified")); err == nil {
		o.ModTime = t
	} else if t, err := http.ParseTime(h.Get("Date")); err == nil {
		o.ModTime = t
	}
	return o
}

// Check makes one request that lists nothing, and returns the error that says why the credentials,
// the bucket or the endpoint do not work. Call it when the application starts.
func (s *S3) Check(ctx context.Context) error {
	resp, err := s.send(ctx, call{op: "check", method: "GET", query: url.Values{"list-type": {"2"}, "max-keys": {"1"}}})
	if err != nil {
		return err
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, s3ErrorBody))
	return resp.Body.Close()
}

// PutFile implements Store.
func (s *S3) PutFile(ctx context.Context, key string, f bites.FormFile) (Object, error) {
	return putFile(ctx, s, key, f)
}

// Put implements Store.
func (s *S3) Put(ctx context.Context, key string, r io.Reader, po PutOptions) (Object, error) {
	if err := checkKey("put", key); err != nil {
		return Object{}, err
	}
	po, err := checkPut(key, po, s.max)
	if err != nil {
		return Object{}, err
	}
	if err := ctx.Err(); err != nil {
		return Object{}, notSent("put", key, err)
	}
	size := sizeOf(po)
	b := newBody(ctx, r, size, s.max)
	if size < 0 {
		return s.putUnknown(ctx, key, b, po)
	}
	o, err := s.putOne(ctx, key, b, size, po)
	if err != nil {
		return Object{}, s.putFailure(key, b, err)
	}
	if err := b.verify(); err != nil { // cannot be reached with a short body: the request would have failed
		return Object{}, newErr("put", key, err)
	}
	return o, nil
}

// putFailure prefers the reason the body gave (too long, too short) to the transport's report of it.
func (s *S3) putFailure(key string, b *body, err error) error {
	if b.err != nil {
		return newErr("put", key, b.err)
	}
	if b.short {
		return newErr("put", key, fmt.Errorf("%w: the reader held %d bytes and the size said %d", ErrSizeMismatch, b.n, b.size))
	}
	return err
}

// putHeaders are the headers that store what PutOptions says: the type, Cache-Control and
// metadata with the object, and a condition that it be new. The names of x-amz headers are
// lowercase, as send signs them as given.
func putHeaders(po PutOptions, withCondition bool) map[string]string {
	h := map[string]string{"Content-Type": po.ContentType}
	if po.CacheControl != "" {
		h["Cache-Control"] = po.CacheControl
	}
	for k, v := range po.Metadata {
		h["x-amz-meta-"+k] = v
	}
	if po.IfNoneMatch && withCondition {
		h["If-None-Match"] = "*"
	}
	return h
}

// stored is the Object a successful put returns: what the store answered, and what was stored.
func stored(o Object, po PutOptions) Object {
	o.ContentType, o.CacheControl, o.Metadata = po.ContentType, po.CacheControl, cloneMeta(po.Metadata)
	return o
}

func (s *S3) putOne(ctx context.Context, key string, r io.Reader, n int64, po PutOptions) (Object, error) {
	resp, err := s.send(ctx, call{op: "put", key: key, method: "PUT", body: r, length: n, header: putHeaders(po, true)})
	if err != nil {
		return Object{}, err
	}
	resp.Body.Close()
	return stored(Object{Key: key, Size: n, ETag: etagOf(resp.Header), ModTime: s.object(key, resp.Header, n).ModTime}, po), nil
}

type s3Part struct {
	N    int    `xml:"PartNumber"`
	ETag string `xml:"ETag"`
}

// putUnknown reads the body in parts: a body that ends inside the first part is one request, and
// a longer one a multipart upload that is aborted when anything fails.
func (s *S3) putUnknown(ctx context.Context, key string, b *body, po PutOptions) (Object, error) {
	buf := make([]byte, s3PartSize)
	n, err := io.ReadFull(b, buf)
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		o, err := s.putOne(ctx, key, bytes.NewReader(buf[:n]), int64(n), po)
		if err != nil {
			return Object{}, err
		}
		return o, nil
	}
	if err != nil {
		return Object{}, newErr("put", key, err)
	}
	resp, err := s.send(ctx, call{op: "put", key: key, method: "POST", query: url.Values{"uploads": {""}},
		header: putHeaders(po, false)})
	if err != nil {
		return Object{}, err
	}
	var init struct {
		UploadID string `xml:"UploadId"`
	}
	err = xml.NewDecoder(io.LimitReader(resp.Body, s3ErrorBody)).Decode(&init)
	resp.Body.Close()
	if err != nil || init.UploadID == "" {
		return Object{}, newErr("put", key, fmt.Errorf("the store did not answer the start of a multipart upload with an upload id: %v", err))
	}
	abort := func() {
		ac, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		if r, err := s.send(ac, call{op: "put", key: key, method: "DELETE", query: url.Values{"uploadId": {init.UploadID}}}); err == nil {
			r.Body.Close()
		}
	}
	var parts []s3Part
	var total int64
	for num := 1; ; num++ {
		q := url.Values{"partNumber": {strconv.Itoa(num)}, "uploadId": {init.UploadID}}
		resp, err := s.send(ctx, call{op: "put", key: key, method: "PUT", query: q, body: bytes.NewReader(buf[:n]), length: int64(n)})
		if err != nil {
			abort()
			return Object{}, err
		}
		resp.Body.Close()
		parts = append(parts, s3Part{N: num, ETag: resp.Header.Get("Etag")})
		total += int64(n)
		if n < len(buf) {
			break
		}
		n, err = io.ReadFull(b, buf)
		if err == io.EOF {
			break
		}
		if err != nil && err != io.ErrUnexpectedEOF {
			abort()
			return Object{}, newErr("put", key, err)
		}
	}
	var doc bytes.Buffer
	doc.WriteString("<CompleteMultipartUpload>")
	for _, p := range parts {
		fmt.Fprintf(&doc, "<Part><PartNumber>%d</PartNumber><ETag>%s</ETag></Part>", p.N, xmlEscape(p.ETag))
	}
	doc.WriteString("</CompleteMultipartUpload>")
	var cond map[string]string
	if po.IfNoneMatch {
		cond = map[string]string{"If-None-Match": "*"}
	}
	resp, err = s.send(ctx, call{op: "put", key: key, method: "POST", query: url.Values{"uploadId": {init.UploadID}},
		body: bytes.NewReader(doc.Bytes()), length: int64(doc.Len()), header: cond})
	if err != nil {
		abort()
		return Object{}, err
	}
	defer resp.Body.Close()
	raw, err := readS3XML(resp.Body, s3ErrorBody)
	if err != nil {
		abort()
		return Object{}, newErr("put", key, fmt.Errorf("reading CompleteMultipartUpload answer: %w", err))
	}
	// A 200 can carry an error: the store answers before it has finished.
	var f s3Failure
	if xml.Unmarshal(raw, &f) == nil && f.Code != "" {
		abort()
		return Object{}, s.failure(call{op: "put", key: key}, 200, f)
	}
	var done struct {
		XMLName xml.Name `xml:"CompleteMultipartUploadResult"`
		ETag    string   `xml:"ETag"`
	}
	if err := xml.Unmarshal(raw, &done); err != nil {
		abort()
		return Object{}, newErr("put", key, fmt.Errorf("decoding CompleteMultipartUpload answer: %w", err))
	}
	return stored(Object{Key: key, Size: total, ModTime: s.now(), ETag: strings.Trim(done.ETag, `"`)}, po), nil
}

// readS3XML skips leading ASCII whitespace keepalives that S3 sends while assembling a multipart
// upload or copying an object, then reads up to maxXML bytes of XML.
func readS3XML(r io.Reader, maxXML int64) ([]byte, error) {
	br := bufio.NewReaderSize(r, 4096)
	var skipped int64
	for {
		b, err := br.ReadByte()
		if err == io.EOF {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if b == ' ' || b == '\t' || b == '\r' || b == '\n' {
			skipped++
			if skipped > s3KeepaliveBytes {
				return nil, fmt.Errorf("more than %d bytes of leading whitespace", s3KeepaliveBytes)
			}
			continue
		}
		if err := br.UnreadByte(); err != nil {
			return nil, err
		}
		break
	}
	raw, err := io.ReadAll(io.LimitReader(br, maxXML+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > maxXML {
		return nil, fmt.Errorf("XML response exceeded %d bytes", maxXML)
	}
	return raw, nil
}

func xmlEscape(s string) string {
	var b bytes.Buffer
	xml.EscapeText(&b, []byte(s))
	return b.String()
}

// Open implements Store.
func (s *S3) Open(ctx context.Context, key string) (io.ReadSeekCloser, error) {
	if err := checkKey("open", key); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, notSent("open", key, err)
	}
	resp, err := s.send(ctx, call{op: "open", key: key, method: "GET"})
	if err != nil {
		return nil, err
	}
	return &s3Reader{s: s, ctx: ctx, key: key, etag: resp.Header.Get("Etag"), size: resp.ContentLength, end: -1, body: resp.Body}, nil
}

// openIfMatch is Open for Serve, which has just asked Stat: it asks the store nothing. The first
// Read does, for the range Serve sends and on the condition that the object is still the one with
// wantETag, so a ranged answer is one HEAD and one GET.
func (s *S3) openIfMatch(ctx context.Context, key, wantETag string, size int64) (io.ReadSeekCloser, error) {
	if err := checkKey("open", key); err != nil {
		return nil, err
	}
	return &s3Reader{s: s, ctx: ctx, key: key, etag: `"` + wantETag + `"`, size: size, end: -1}, nil
}

// s3Reader is one object of the store: Seek only updates the logical offset, and Read closes and
// reopens the stream at the requested range only when the logical offset diverges from the open
// response body's offset, or when there is no stream yet.
type s3Reader struct {
	s       *S3
	ctx     context.Context
	key     string
	etag    string // as the store wrote it, quotes included
	size    int64  // of the object; -1 when unknown
	off     int64  // logical offset
	end     int64  // where the reader of it will stop, when it said so (LimitRead); -1 when not
	bodyOff int64  // offset of body stream
	body    io.ReadCloser
}

func (r *s3Reader) objectETag() string {
	return strings.Trim(strings.TrimPrefix(r.etag, "W/"), `"`)
}

// LimitRead implements servehook.LimitedReader.
func (r *s3Reader) LimitRead(n servehook.ReadLimit) { r.end = r.off + int64(n) }

func (r *s3Reader) Read(p []byte) (int, error) {
	if r.size >= 0 && r.off >= r.size {
		return 0, io.EOF
	}
	if r.body != nil && r.off != r.bodyOff {
		r.body.Close()
		r.body = nil
	}
	if r.body == nil {
		if err := r.openAt(); err != nil {
			return 0, err
		}
	}
	n, err := r.body.Read(p)
	r.off += int64(n)
	r.bodyOff += int64(n)
	if err == io.EOF && r.size >= 0 && r.off < r.size {
		if r.off != r.end {
			return n, io.ErrUnexpectedEOF
		}
		// The range asked for is over and the object is not: a Read past it asks for the rest.
		r.body.Close()
		r.body, err = nil, nil
	}
	return n, err
}

// openAt asks the store for the object from the logical offset to where the reader will stop, or
// to its end.
func (r *s3Reader) openAt() error {
	h := map[string]string{}
	last := ""
	if r.end > r.off && r.end <= r.size && (r.off > 0 || r.end < r.size) { // the whole object is a plain GET
		last = strconv.FormatInt(r.end-1, 10)
	}
	if r.off > 0 || last != "" {
		h["Range"] = "bytes=" + strconv.FormatInt(r.off, 10) + "-" + last
	}
	if r.etag != "" {
		h["If-Match"] = r.etag
	}
	resp, err := r.s.send(r.ctx, call{op: "open", key: r.key, method: "GET", header: h})
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusPartialContent && !(r.off == 0 && resp.StatusCode == http.StatusOK) {
		resp.Body.Close()
		return newErr("open", r.key, fmt.Errorf("the store answered %d to a range request, not 206", resp.StatusCode))
	}
	if got := etagOf(resp.Header); got != "" && r.etag != "" && got != r.objectETag() {
		resp.Body.Close()
		return newErr("open", r.key, ErrChanged) // a store that ignores If-Match
	}
	r.body, r.bodyOff = resp.Body, r.off
	return nil
}

func (r *s3Reader) Seek(offset int64, whence int) (int64, error) {
	var n int64
	switch whence {
	case io.SeekStart:
		n = offset
	case io.SeekCurrent:
		n = r.off + offset
	case io.SeekEnd:
		if r.size < 0 {
			return 0, errors.New("storage: Seek: object length is unknown")
		}
		n = r.size + offset
	default:
		return 0, errors.New("storage: Seek: invalid whence")
	}
	if n < 0 {
		return 0, errors.New("storage: Seek: negative position")
	}
	r.off = n
	return n, nil
}

func (r *s3Reader) Close() error {
	if r.body != nil {
		err := r.body.Close()
		r.body = nil
		return err
	}
	return nil
}

// Stat implements Store.
func (s *S3) Stat(ctx context.Context, key string) (Object, error) {
	if err := checkKey("stat", key); err != nil {
		return Object{}, err
	}
	if err := ctx.Err(); err != nil {
		return Object{}, notSent("stat", key, err)
	}
	resp, err := s.send(ctx, call{op: "stat", key: key, method: "HEAD"})
	if err != nil {
		return Object{}, err
	}
	resp.Body.Close()
	return s.object(key, resp.Header, resp.ContentLength), nil
}

// Delete implements Store.
func (s *S3) Delete(ctx context.Context, key string) error {
	if err := checkKey("delete", key); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return notSent("delete", key, err)
	}
	resp, err := s.send(ctx, call{op: "delete", key: key, method: "DELETE"})
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		return err
	}
	return resp.Body.Close()
}

// Copy implements Store.
func (s *S3) Copy(ctx context.Context, from, to string) error {
	if err := checkKey("copy", from); err != nil {
		return err
	}
	if err := checkKey("copy", to); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return notSent("copy", from, err)
	}
	resp, err := s.send(ctx, call{op: "copy", key: to, method: "PUT",
		header: map[string]string{"x-amz-copy-source": s.path(from)}})
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return &Error{Op: "copy", Key: from, Status: 404, Code: "NoSuchKey", Sent: true, Err: ErrNotFound}
		}
		return err
	}
	defer resp.Body.Close()
	raw, err := readS3XML(resp.Body, s3ErrorBody)
	if err != nil {
		return newErr("copy", from, fmt.Errorf("reading CopyObject answer: %w", err))
	}
	var f s3Failure
	if xml.Unmarshal(raw, &f) == nil && f.Code != "" { // an error inside a 200
		return s.failure(call{op: "copy", key: from}, 200, f)
	}
	var done struct {
		XMLName xml.Name `xml:"CopyObjectResult"`
	}
	if err := xml.Unmarshal(raw, &done); err != nil {
		return newErr("copy", from, fmt.Errorf("decoding CopyObject answer: %w", err))
	}
	return nil
}

type s3List struct {
	EncodingType          string `xml:"EncodingType"` // "url" when the store did as encoding-type asked
	IsTruncated           bool   `xml:"IsTruncated"`
	NextContinuationToken string `xml:"NextContinuationToken"`
	Contents              []struct {
		Key          string    `xml:"Key"`
		Size         int64     `xml:"Size"`
		LastModified time.Time `xml:"LastModified"`
		ETag         string    `xml:"ETag"`
	} `xml:"Contents"`
}

// List implements Store.
func (s *S3) List(ctx context.Context, o ListOptions) (Page, error) {
	if err := checkList(o); err != nil {
		return Page{}, err
	}
	if err := ctx.Err(); err != nil {
		return Page{}, notSent("list", "", err)
	}
	limit := limitOf(o)
	var page Page
	token := ""
	prevToken := ""
	prevRaw := o.After
	after := o.After
	for {
		q := url.Values{"list-type": {"2"}, "encoding-type": {"url"}, "max-keys": {strconv.Itoa(limit)}}
		if o.Prefix != "" {
			q.Set("prefix", o.Prefix)
		}
		if token != "" {
			q.Set("continuation-token", token)
		} else if after != "" {
			q.Set("start-after", after)
		}
		resp, err := s.send(ctx, call{op: "list", method: "GET", query: q})
		if err != nil {
			return Page{}, err
		}
		var l s3List
		err = xml.NewDecoder(resp.Body).Decode(&l)
		resp.Body.Close()
		if err != nil {
			return Page{}, newErr("list", "", fmt.Errorf("the listing is not the XML of a ListObjectsV2 answer: %w", err))
		}
		lastRaw := ""
		hasMore := false
		for _, c := range l.Contents {
			k := c.Key
			if strings.EqualFold(l.EncodingType, "url") {
				if k, err = url.QueryUnescape(c.Key); err != nil {
					return Page{}, newErr("list", "", fmt.Errorf("the store said the keys are URL encoded and %s is not: %w", printable(c.Key), err))
				}
			}
			lastRaw = k
			if keyProblem(k, false) != "" {
				continue
			}
			if len(page.Objects) == limit {
				hasMore = true
				break
			}
			page.Objects = append(page.Objects, Object{Key: k, Size: c.Size, ModTime: c.LastModified, ETag: strings.Trim(c.ETag, `"`)})
		}
		if hasMore {
			page.Next = page.Objects[len(page.Objects)-1].Key
			return page, nil
		}
		if !l.IsTruncated {
			return page, nil
		}
		if len(page.Objects) == limit {
			page.Next = page.Objects[len(page.Objects)-1].Key
			return page, nil
		}
		if l.NextContinuationToken != "" {
			if l.NextContinuationToken == prevToken {
				if len(page.Objects) > 0 {
					page.Next = page.Objects[len(page.Objects)-1].Key
				}
				return page, nil
			}
			prevToken = l.NextContinuationToken
			token = l.NextContinuationToken
		} else {
			if lastRaw == "" || lastRaw == prevRaw {
				if len(page.Objects) > 0 {
					page.Next = page.Objects[len(page.Objects)-1].Key
				}
				return page, nil
			}
			prevRaw = lastRaw
			after = lastRaw
		}
	}
}

// PresignGet implements Presigner. The store answers with the content type stored with the object,
// and with Content-Disposition when Attachment is given.
func (s *S3) PresignGet(ctx context.Context, key string, o GetURL) (Signed, error) {
	if err := checkKey("presign", key); err != nil {
		return Signed{}, err
	}
	d, err := checkExpires(o.Expires)
	if err != nil {
		return Signed{}, err
	}
	sg, err := s.signer(ctx, "presign", key)
	if err != nil {
		return Signed{}, err
	}
	now := s.now()
	var q url.Values
	if o.Attachment != "" {
		q = url.Values{}
		if name := attachmentName(o.Attachment); name != "" {
			q.Set("response-content-disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
		} else {
			q.Set("response-content-disposition", "attachment")
		}
	}
	cp := s.path(key)
	qs := sg.presign("GET", cp, q, map[string]string{"host": s.base.Host}, d, now)
	return Signed{Method: "GET", URL: s.base.String() + cp + "?" + qs, Expires: now.Add(d)}, nil
}

// PresignPut implements Presigner. The signature covers Content-Type (the type of the key's
// extension) and Content-Length, so the client must send both as Signed.Header says.
func (s *S3) PresignPut(ctx context.Context, key string, o PutURL) (Signed, error) {
	if err := checkKey("presign", key); err != nil {
		return Signed{}, err
	}
	d, err := checkExpires(o.Expires)
	if err != nil {
		return Signed{}, err
	}
	if err := checkPutURLSize(key, o.Size, s.max); err != nil {
		return Signed{}, err
	}
	sg, err := s.signer(ctx, "presign", key)
	if err != nil {
		return Signed{}, err
	}
	now := s.now()
	h := map[string]string{"Content-Type": typeOf(key), "Content-Length": strconv.FormatInt(o.Size, 10)}
	cp := s.path(key)
	qs := sg.presign("PUT", cp, nil, map[string]string{
		"host": s.base.Host, "content-type": h["Content-Type"], "content-length": h["Content-Length"],
	}, d, now)
	return Signed{Method: "PUT", URL: s.base.String() + cp + "?" + qs, Header: h, Expires: now.Add(d)}, nil
}

var _ Store = (*S3)(nil)
var _ Presigner = (*S3)(nil)
var _ Copier = (*S3)(nil)
