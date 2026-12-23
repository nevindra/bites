// Package stdhttp mounts a plain net/http handler on a bites route: the slow path of ADR 0019,
// for pprof, expvar, a third-party handler or an http.FileServer, and for an existing net/http
// application while its routes are being moved. It is the only package of the module that imports
// net/http, so an application that does not use it links nothing of it.
//
//	stdhttp.Handle(app.Require(bites.Allow(operators)), "/debug/pprof/", http.DefaultServeMux)
//	stdhttp.Handle(app.Public(), "GET /healthz", health)
//	stdhttp.Handle(app.Public(), "/", oldMux) // everything not moved yet
//
// There is no way to serve an App as an http.Handler: the App owns the listener
// (app.ListenAndServe), so mount the old application's mux in it at "/" as above, and test it
// with bitetest rather than httptest.
//
// Each request builds an *http.Request and an http.ResponseWriter over the engine's exchange and
// runs the handler on a goroutine of its own, which is what lets a handler stream and flush while
// the engine keeps the connection. These routes are outside the allocation budget of ADR 0003;
// a hot route does not belong here. What is supported, and what is not:
//
//   - Method, path (decoded, with RawPath when it differs), query, every header, Host, RemoteAddr
//     and the request's context, which is cancelled when the client leaves (ADR 0016).
//   - The request body, on any method (a GET, HEAD or DELETE that sends one too), is read whole
//     before the handler runs, up to the route's MaxBody (over it is a 413) and within its
//     BodyTimeout; chunked too. A request with none has http.NoBody. A body sent with a
//     Content-Encoding is a 415 unless the app decodes it (Options.Decompression, or Decompress on
//     the mount); decoded, it comes with no Content-Encoding and its own length. Request.TLS is nil.
//   - Write, WriteHeader, Header and Flush (also http.NewResponseController(w).Flush). A write or a
//     flush after the handler returned is an error.
//   - A handler that panics: a 500 before the first flush and a cut connection after it, logged with
//     its stack. A panic with http.ErrAbortHandler cuts the answer at either time and logs nothing.
//   - A response the handler finishes before its first Flush and before 32 KiB is written is
//     buffered and sent with a Content-Length; a longer or flushed one is streamed, chunked
//     (ADR 0030).
//   - HEAD is served by the GET mount with the body dropped, never held: it is answered when the
//     handler returns, flushes or has written 32 KiB, with the Content-Length the handler set, or
//     the length of a body it finished. A handler still running then has its context cancelled and
//     its writes fail, so an endless body ends.
//   - Not supported: Hijack (the engine owns the connection, ADR 0008), trailers (dropped), 1xx
//     informational responses (dropped), HTTP/2 push, per-request deadlines through
//     http.ResponseController, a Content-Length the handler sets on any answer but a HEAD's
//     (the engine's own is sent), and path wildcards: Handle refuses a pattern with one, and
//     Request.PathValue and Request.Pattern are empty until an http.ServeMux inside h sets them.
package stdhttp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/textproto"
	"net/url"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"weak"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/internal/place"
	"github.com/nevindra/bites/internal/servehook"
)

// call is the request a mounted handler serves, built from the engine's view of the head by a
// Provider (ADR 0023) that Handle registers for each Router it mounts on.
type call struct{ req *http.Request }

// input is the Input of every mounted route, whatever its method: a route of a mount reads a body
// on GET, HEAD and DELETE too (servehook.Mounted).
type input struct {
	Call call
	Body []byte
}

// Methods returns the set Handle registers for a pattern with no method: the methods whose
// requests a mounted handler may serve, in a slice of the caller's own. A HEAD request is
// served by the GET route.
func Methods() []string { return []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"} }

// Handle serves h on pattern, which is written as an http.ServeMux pattern without wildcards: an
// optional method, a space and a path ("GET /metrics"); a path that ends in a slash covers a
// subtree ("/debug/pprof/"), and one that ends in "/{$}" only itself. For a path with a value in it
// ("/items/{id}"), mount "/items/" and give an http.ServeMux with that pattern as h, or write a
// typed route. A pattern with no method serves every method of Methods; "GET /x" serves GET and
// HEAD only, and any other method is a 405 with an Allow header. A method outside Methods is
// allowed (a WebDAV handler: "PROPFIND /dav/"), written in upper case. The request the handler sees
// has the full path, the Router's prefix included; wrap h in http.StripPrefix to hand it the rest.
//
// A mounted handler gets the body its client sent on every method, a GET, HEAD or DELETE with one
// included, up to the route's MaxBody (over it is a 413), where a typed route on those methods may
// have no Body. Each route has RouteInfo.Mounted set, which is what a UseEach function that refuses
// what it does not know exempts it by, since it has no OperationID.
//
// A mounted handler is not bounded by Limits.HandlerTimeout, the 30 s a typed route gets by
// default: pprof's CPU profile and a reverse proxy take longer. Give a Timeout in opts to bound
// one. A mounted handler also takes any query key (AcceptUnknownQueryKeys is put before opts), and
// a RejectUnknownQueryKeys in opts wins.
//
// opts are the route options of the typed routes (MaxBody, Timeout, Use), and like every route a
// mount states who may call it by the Router it is given: app.Public() or app.Require(policy)
// (ADR 0102); pprof behind a policy is the usual case. A Router made by Group puts its prefix in
// front of pattern, and its policies, middleware and Providers apply. The mounted routes are
// left out of the app's API document (ADR 0069), since a handler's types do not say what it
// serves; a Summary or Description given here is refused for that reason.
//
// Handle panics, naming the pattern and the line that called it, for a nil Router, a nil handler, a
// pattern whose method is empty or not upper case, a path that does not start with a slash (a host
// is not supported), and a path with a wildcard ({id}, {rest...}). A pattern that conflicts with
// another route is refused by Check as for any route.
func Handle(r *bites.Router, pattern string, h http.Handler, opts ...bites.RouteOption) {
	where := callerWhere()
	if r == nil {
		refuse(pattern, where, "the Router is nil: get one from app.Public() or app.Require(policy)")
	}
	if h == nil {
		refuse(pattern, where, "the handler is nil: give an http.Handler, or http.NotFoundHandler() for a path that answers nothing")
	}
	methods, path := Methods(), pattern
	if m, rest, found := strings.Cut(pattern, " "); found {
		path = strings.TrimLeft(rest, " \t")
		switch {
		case m == "":
			refuse(pattern, where, "the pattern starts with a space, which leaves the method empty: write \"GET /path\" or just \"/path\" for every method")
		case !upperToken(m):
			refuse(pattern, where, fmt.Sprintf("the method %q is not upper case: write %q, since a request's method matches exactly", m, strings.ToUpper(m)+" "+path))
		}
		methods = []string{m}
	}
	if !strings.HasPrefix(path, "/") {
		refuse(pattern, where, fmt.Sprintf("the path %q must start with a slash: a host in the pattern is not supported, the engine routes by method and path; write \"/path\" or \"GET /path\"", path))
	}
	if i := strings.IndexByte(strings.TrimSuffix(path, "/{$}"), '{'); i >= 0 {
		refuse(pattern, where, fmt.Sprintf("stdhttp.Handle mounts a handler for a literal path or a subtree: mount %q and use an http.ServeMux inside, or write a typed route", path[:strings.LastIndexByte(path[:i], '/')+1]))
	}
	provideCall(r)
	opts = withAnswers(opts)
	opts = append([]bites.RouteOption{servehook.Mounted().(bites.RouteOption)}, opts...)
	for _, m := range methods {
		r.Handle(m, path, serve(h), opts...)
	}
}

func upperToken(m string) bool {
	for i := 0; i < len(m); i++ {
		if c := m[i]; !(c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// refuse panics with a Registration message in the shape of the core's: what was refused, what
// to change, and the line that called Handle.
func refuse(pattern, where, why string) {
	panic(fmt.Sprintf("stdhttp.Handle %q: %s\n\tregistered at %s", pattern, why, where))
}

// callerWhere is "file.go:line" of the application's call to Handle.
func callerWhere() string {
	_, file, line, _ := runtime.Caller(2)
	return place.Of(file, line)
}

// provided is the Routers whose routes already have the Provider of a mounted request: a Router
// is given it once, however many handlers are mounted on it (a scope has one Provider for a type).
// Its keys are weak, so a Router that is dropped is not kept alive by it.
var provided sync.Map

func provideCall(r *bites.Router) {
	key := weak.Make(r)
	if _, loaded := provided.LoadOrStore(key, true); !loaded {
		runtime.AddCleanup(r, func(k weak.Pointer[bites.Router]) { provided.Delete(k) }, key)
		r.Provide(provider)
	}
}

// withAnswers adds the types a mounted handler's answer may be, and leaves the routes out of the
// API document: a net/http handler's types say nothing about what it reads or answers
// (ADR 0019, ADR 0069).
func withAnswers(opts []bites.RouteOption) []bites.RouteOption {
	// A mounted handler reads the whole query itself, so it takes any key; a caller's own
	// RejectUnknownQueryKeys comes after this and wins.
	return append([]bites.RouteOption{bites.AcceptUnknownQueryKeys()}, append(opts[:len(opts):len(opts)], bites.Undocumented(),
		bites.Returns[bites.Bytes](), bites.Returns[bites.Stream](),
		bites.Returns[bites.NoContent](), bites.Returns[bites.NotModified]())...)
}

// serve is the handler of one mounted route.
func serve(h http.Handler) func(context.Context, input) (any, error) {
	return func(ctx context.Context, in input) (any, error) { return run(ctx, h, in.Call.req, in.Body) }
}

// provider builds the *http.Request from the engine's view of the head.
func provider(_ context.Context, r bites.Request) (call, error) {
	path, err := url.PathUnescape(r.Path())
	if err != nil {
		return call{}, bites.BadRequest("the path is not valid percent-encoding")
	}
	u := &url.URL{Path: path, RawQuery: r.RawQuery()}
	if raw := r.Path(); raw != path {
		u.RawPath = raw
	}
	uri := r.Path()
	if q := r.RawQuery(); q != "" {
		uri += "?" + q
	}
	req := &http.Request{
		Method:     r.Method(),
		URL:        u,
		RequestURI: uri,
		Proto:      "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header:     http.Header{},
		Host:       r.Host(),
		RemoteAddr: r.RemoteAddr().String(),
	}
	for k, v := range r.Headers() {
		k = textproto.CanonicalMIMEHeaderKey(k)
		switch k {
		case "Host":
			continue
		case "Transfer-Encoding":
			req.TransferEncoding = append(req.TransferEncoding, v)
			continue
		}
		req.Header[k] = append(req.Header[k], v)
	}
	return call{req}, nil
}

const (
	commitSize = 32 << 10
	sniffSize  = 512 // what http.DetectContentType reads
)

// chunk is bytes for the stream, or a flush.
type chunk struct {
	data  []byte
	flush bool
}

// writer is the ResponseWriter. The handler runs on its own goroutine; the first of a flush, a
// write past commitSize and the handler's return decides how the response is sent, and until then
// everything is held here.
type writer struct {
	mu        sync.Mutex
	header    http.Header
	status    int
	snapshot  http.Header // the header as it was at WriteHeader
	buf       bytes.Buffer
	committed bool          // the response is a stream: the head and buf go out now, the rest as chunks
	ended     bool          // the handler returned
	panicked  *panicError   // the handler's panic, nil when there was none
	head      bool          // a HEAD request: once committed, what is written is dropped
	decided   chan struct{} // closed by the first of commit and end
	isDecided bool
	chunks    chan chunk    // unbuffered: a write returns when the stream took it
	fin       chan struct{} // closed when the handler returned
	gone      chan struct{} // closed when nothing will take chunks any more
	goneOnce  sync.Once
}

// panicError is a handler's panic with the stack it came from, which is on the handler's own
// goroutine: the engine logs the error, and would log its own goroutine's stack.
type panicError struct {
	value any
	stack []byte
}

func (p *panicError) Error() string {
	return fmt.Sprintf("stdhttp: the handler panicked: %v\n%s", p.value, p.stack)
}

// aborted reports a panic with http.ErrAbortHandler, which asks for the answer to be cut and for
// nothing to be logged.
func (p *panicError) aborted() bool { return p != nil && p.value == http.ErrAbortHandler }

var errReturned = errors.New("stdhttp: the handler of this request has returned: nothing more can be written")

// logPanic logs a panic that no answer carries: the client left, or its HEAD is answered.
func (w *writer) logPanic(ctx context.Context) {
	if p := w.panicked; p != nil && !p.aborted() { // read after fin
		bites.Logger(ctx).Error("panic in a mounted handler", "panic", p.value, "stack", string(p.stack))
	}
}

func (w *writer) Header() http.Header { return w.header }

func (w *writer) WriteHeader(code int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.writeHeaderLocked(code)
}

func (w *writer) writeHeaderLocked(code int) {
	if w.status != 0 || code < 200 { // 1xx are dropped; the real status comes later
		return
	}
	if code > 999 {
		panic(fmt.Sprintf("invalid WriteHeader code %v", code))
	}
	w.status = code
	w.snapshot = w.header.Clone()
}

func (w *writer) decideLocked() {
	if !w.isDecided {
		w.isDecided = true
		close(w.decided)
	}
}

func (w *writer) Write(p []byte) (int, error) {
	w.mu.Lock()
	if w.ended {
		w.mu.Unlock()
		return 0, errReturned
	}
	if w.status == 0 {
		w.writeHeaderLocked(200)
	}
	if w.status == 204 || w.status == 304 {
		w.mu.Unlock()
		return 0, http.ErrBodyNotAllowed
	}
	if !w.committed {
		full := w.buf.Len()+len(p) > commitSize
		keep := p
		if full && w.head { // nothing of it is sent: keep only what the type is sniffed from
			keep = p[:min(len(p), max(0, sniffSize-w.buf.Len()))]
		}
		w.buf.Write(keep)
		if full {
			w.committed = true
			w.decideLocked()
		}
		w.mu.Unlock()
		return len(p), nil
	}
	w.mu.Unlock()
	if w.head {
		if err := w.over(); err != nil {
			return 0, err
		}
		return len(p), nil
	}
	if err := w.send(chunk{data: bytes.Clone(p)}); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (w *writer) send(c chunk) error {
	select {
	case w.chunks <- c:
		return nil
	case <-w.gone:
		return context.Canceled
	}
}

// over is the error of a write to an answer that is over, and nil before that.
func (w *writer) over() error {
	select {
	case <-w.gone:
		return context.Canceled
	default:
		return nil
	}
}

// FlushError is what http.NewResponseController(w).Flush calls.
func (w *writer) FlushError() error {
	w.mu.Lock()
	if w.ended {
		w.mu.Unlock()
		return errReturned
	}
	if w.status == 0 {
		w.writeHeaderLocked(200)
	}
	if w.status == 204 || w.status == 304 {
		w.mu.Unlock()
		return nil
	}
	if !w.committed {
		w.committed = true
		w.decideLocked()
		w.mu.Unlock()
		return nil
	}
	w.mu.Unlock()
	if w.head {
		return w.over()
	}
	return w.send(chunk{flush: true})
}

// Flush implements http.Flusher.
func (w *writer) Flush() { _ = w.FlushError() }

func (w *writer) cut() { w.goneOnce.Do(func() { close(w.gone) }) }

// run serves one request with h and returns the bites response: Bytes, NoContent, NotModified or
// a Stream.
func run(ctx context.Context, h http.Handler, req *http.Request, body []byte) (any, error) {
	if req.Method != http.MethodHead {
		return answer(ctx, nil, h, req, body)
	}
	// A HEAD is answered before its handler ends when the handler flushes or writes much, and
	// nothing it does after that can be sent: its context is then cancelled, so an endless body ends.
	ctx, cancel := context.WithCancel(ctx)
	out, err := answer(ctx, cancel, h, req, body)
	if s, ok := out.(bites.Stream); !ok || s.Done == nil {
		cancel()
	}
	return out, err
}

// dropDecoded makes the head of r, whose body is n bytes long, say what that body is once the app
// has decoded it: no Content-Encoding, which a handler would decode by a second time and a proxy
// would send on with plain bytes, and the length of what the handler reads. A body that was sent
// in a coding reached this route decoded, or it was answered 415, so the header with a body is
// enough to know. A request that was sent no body keeps its head as it was. The map is the
// request's own (provider), never the engine's.
func dropDecoded(r *http.Request, n int) {
	if r.Header["Content-Encoding"] == nil {
		return
	}
	sent := r.Header.Get("Content-Length")
	if len(r.TransferEncoding) == 0 && (sent == "" || sent == "0") {
		return
	}
	delete(r.Header, "Content-Encoding")
	if sent != "" {
		r.Header.Set("Content-Length", strconv.Itoa(n))
	}
}

// answer is run; cancel, which ends ctx, is given for a HEAD request only.
func answer(ctx context.Context, cancel context.CancelFunc, h http.Handler, req *http.Request, body []byte) (any, error) {
	r := req.WithContext(ctx)
	if len(body) > 0 {
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))
	} else {
		r.Body = http.NoBody
	}
	if len(r.TransferEncoding) > 0 {
		r.ContentLength = -1
	}
	dropDecoded(r, len(body))
	w := &writer{
		header: http.Header{}, head: cancel != nil,
		decided: make(chan struct{}), chunks: make(chan chunk), fin: make(chan struct{}), gone: make(chan struct{}),
	}
	stop := context.AfterFunc(ctx, w.cut)
	go func() {
		defer func() {
			var p *panicError
			if v := recover(); v != nil {
				p = &panicError{value: v}
				if !p.aborted() {
					p.stack = debug.Stack()
				}
			}
			w.mu.Lock()
			w.ended, w.panicked = true, p
			w.decideLocked()
			w.mu.Unlock()
			close(w.fin)
		}()
		h.ServeHTTP(w, r)
	}()
	select {
	case <-w.decided:
	case <-ctx.Done():
		w.cut()
		<-w.fin
		stop()
		w.logPanic(ctx)
		return nil, bites.Cause(ctx)
	}
	w.mu.Lock()
	status, hdr, committed, ended, panicked := w.status, w.snapshot, w.committed, w.ended, w.panicked
	if status == 0 { // the handler wrote nothing at all
		status, hdr = 200, w.header.Clone()
		if panicked.aborted() {
			status = 500
		}
	}
	prefix := w.buf.Bytes()
	w.mu.Unlock()
	if !committed {
		stop()
		if !ended {
			// cannot happen: decided without commit means the handler ended
			<-w.fin
		}
		if panicked != nil && !panicked.aborted() {
			if bites.Cause(ctx) == bites.ErrClientGone { // the error of a request nobody waits for is not logged
				w.logPanic(ctx)
			}
			return nil, panicked
		}
		if panicked.aborted() && !w.head && status != 204 && status != 304 {
			return abortOf(status, hdr, prefix), nil
		}
		if w.head && len(prefix) == 0 && status != 204 && status != 304 {
			return headOnlyOf(status, hdr, nil), nil
		}
		return buffered(status, hdr, prefix), nil
	}
	if w.head {
		out := headOnlyOf(status, hdr, prefix)
		out.Done = func() { // after the head is written, or in place of it
			stop()
			cancel()
			w.cut()
			<-w.fin // the handler may not use the request after its answer is over
			w.logPanic(ctx)
		}
		return out, nil
	}
	out := streamOf(status, hdr, prefix)
	out.Write = func(ctx context.Context, sw *bites.StreamWriter) error {
		defer stop()
		err := pump(ctx, w, sw, prefix)
		w.cut() // a goroutine the handler left behind may still be in a write
		<-w.fin // the handler may not use the request after the stream is gone
		if err != error(w.panicked) || bites.Cause(ctx) == bites.ErrClientGone {
			w.logPanic(ctx) // the engine logs the error returned here, unless the client left
		}
		return err
	}
	return out, nil
}

func pump(ctx context.Context, w *writer, sw *bites.StreamWriter, prefix []byte) error {
	if len(prefix) > 0 {
		if _, err := sw.Write(prefix); err != nil {
			return err
		}
	}
	if err := sw.Flush(); err != nil { // the commit was a flush, or the buffer reached its size
		return err
	}
	for {
		select {
		case c := <-w.chunks:
			if len(c.data) > 0 {
				if _, err := sw.Write(c.data); err != nil {
					return err
				}
			}
			if c.flush {
				if err := sw.Flush(); err != nil {
					return err
				}
			}
		case <-w.fin:
			w.mu.Lock()
			p := w.panicked
			w.mu.Unlock()
			switch {
			case p.aborted():
				return context.Canceled // the engine cuts the answer and logs nothing
			case p != nil:
				return p
			}
			return nil
		case <-ctx.Done():
			// Err, not bites.Cause: a stream the drain cut is not a failure, and
			// ErrServerClosed returned here would be logged as one.
			return ctx.Err()
		}
	}
}

// abortOf is the answer of a handler that panicked with http.ErrAbortHandler before it flushed: its
// head, and a body that is cut before its first byte, so the client does not take it for an answer.
func abortOf(status int, h http.Header, body []byte) bites.Stream {
	out := streamOf(status, h, body)
	out.Write = func(_ context.Context, sw *bites.StreamWriter) error {
		if err := sw.Flush(); err != nil {
			return err
		}
		return context.Canceled
	}
	return out
}

// buffered is the answer of a handler that finished before it flushed.
func buffered(status int, h http.Header, body []byte) any {
	switch {
	case status == 204:
		return bites.NoContent{Header: convert(h, true, nil)}
	case status == 304:
		return bites.NotModified{Header: convert(h, true, nil)}
	}
	ct := h.Get("Content-Type")
	if ct == "" {
		ct = sniff(body)
	}
	return bites.Bytes{Status: status, ContentType: ct, Body: bytes.Clone(body), Header: convert(h, false, nil)}
}

func sniff(body []byte) string {
	if len(body) == 0 {
		return "application/octet-stream"
	}
	return http.DetectContentType(body)
}

// headOnlyOf is the answer to a HEAD whose body the handler did not finish or did not write: with
// the Content-Length the handler set, or none, since the length of the GET's body is not known.
func headOnlyOf(status int, h http.Header, first []byte) bites.Stream {
	out := streamOf(status, h, first)
	out.Write = func(context.Context, *bites.StreamWriter) error { return nil } // not run for a HEAD
	if n, err := strconv.ParseInt(h.Get("Content-Length"), 10, 64); err == nil && n >= 0 {
		out = servehook.HeadLength(out, n).(bites.Stream)
	}
	return out
}

// streamOf is the Stream that carries a handler's status and headers: the handler's
// Content-Type (or the one sniffed from first, or application/octet-stream when there is nothing
// to sniff) goes in ContentType, the one place a Stream takes it, and the rest in Header.
func streamOf(status int, h http.Header, first []byte) bites.Stream {
	hdr := convert(h, true, first)
	ct := "application/octet-stream"
	if v := hdr["Content-Type"]; len(v) > 0 && v[0] != "" {
		ct = v[0]
	}
	delete(hdr, "Content-Type")
	return bites.Stream{Status: status, ContentType: ct, Header: hdr}
}

// convert copies h without the fields the engine writes itself. keepType keeps Content-Type,
// which a Bytes carries in its own field; for a stream without one, the type is sniffed from the
// first bytes as net/http does.
func convert(h http.Header, keepType bool, first []byte) bites.Header {
	out := make(bites.Header, len(h)+1)
	for k, v := range h {
		switch k {
		case "Content-Length", "Transfer-Encoding", "Connection", "Date", "Trailer":
			continue
		case "Content-Type":
			if !keepType {
				continue
			}
		}
		if len(k) > len(http.TrailerPrefix) && k[:len(http.TrailerPrefix)] == http.TrailerPrefix {
			continue
		}
		out[k] = append([]string(nil), v...)
	}
	if keepType && out["Content-Type"] == nil && len(first) > 0 {
		out["Content-Type"] = []string{http.DetectContentType(first)}
	}
	return out
}
