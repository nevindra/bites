package bites

import (
	"bytes"
	"context"
	"fmt"
	"iter"
	"log/slog"
	"net/netip"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/nevindra/bites/internal/engine"
	"github.com/nevindra/bites/internal/h1"
	"github.com/nevindra/bites/internal/reqctx"
	"github.com/nevindra/bites/internal/router"
	"github.com/nevindra/bites/internal/wire"
)

// Middleware wraps the rest of the chain (ADR 0022). Its Serve sees a read-only view of the
// request, calls next to run what is inside it, and returns the Response it wants sent. It
// short-circuits by returning without calling next, and passes a value inward by calling next
// with a wrapped context. An error it returns is answered as a problem+json like a handler's
// (ADR 0049), and the middleware outside it then sees that answer as a Response.
//
// A function is made a Middleware with MiddlewareFunc. A Middleware that may answer a status of
// its own (a 429), or that belongs only on the app or only on a group or a route, says so by also
// implementing Describer: the API document and the placement refusals read that MiddlewareInfo and
// nothing else, and the first-party middleware declare theirs the same way. Wrap keeps a
// MiddlewareInfo when a middleware is wrapped in a function.
//
// Order (ADR 0048): app middleware (App.Use) runs before the route is matched, so it sees 404,
// 405 and a preflight; group and route middleware run after the match, outermost group first.
type Middleware interface {
	Serve(ctx context.Context, req Request, next Next) (Response, error)
}

// Next runs the rest of the chain. It is a small value, not a function, because a function value
// made for each request and layer is an allocation a request that the budget of ADR 0003 does
// not have. It belongs to the goroutine Serve runs on and is valid until Serve returns: Call after
// that returns a 500 Response and logs, and runs no handler, this request's or another's.
type Next struct {
	run  *chainRun
	open uint64 // the word of the layer it was made for (layer.state) while no Call of it runs
	step int32
}

// Call runs the rest of the chain with ctx and returns what it produced. It never returns an
// error: an error from the handler, a Provider or an inner middleware is already a problem+json
// Response here, so the middleware outside always sees the final status (ADR 0022).
//
// Call it on the goroutine Serve runs on. A Serve that starts it on another goroutine and returns
// first, to answer a 503 on a timer, answers no sooner: the request waits for the Call to return,
// since the handler still uses the request, and an Error is logged. Use the route option Timeout
// to bound a handler's time.
//
// Call may be called again once it has returned, to try again: the rest of the chain runs a second
// time and its answer replaces the first, so return the Response of the last Call. An earlier one
// is answered as a 500 and logged. Two Calls at once are refused: the second returns a 500
// Response and logs.
func (n Next) Call(ctx context.Context) Response {
	r := n.run
	if r == nil {
		return Response{kind: kindProblem, status: 500}
	}
	l := &r.layers[n.step-1]
	if !l.state.CompareAndSwap(n.open, n.open+1) {
		if l.state.Load() == n.open+1 {
			r.a.log.Error("bites: next.Call was called while another Call of the same Next is running: the rest of the chain runs once at a time, so call it again only after it has returned")
		} else {
			r.a.log.Error("bites: next.Call was called after the middleware it was given to had returned: call it before returning, on the goroutine Serve runs on")
		}
		return Response{kind: kindProblem, status: 500}
	}
	defer l.leave(n.open)
	return r.step(ctx, int(n.step))
}

// layer is the state of one middleware of a chain, which decides whether a Call of its Next may
// run what is inside it (ADR 0022). state is one word so that entering a Call and closing the
// layer are each one atomic step: turn<<2, a number the layer never uses twice, plus layerClosed
// (its Serve is not running), layerOpen (it is) or layerBusy (it is, and so is a Call). A Next
// holds the open word of its turn, so one kept past its Serve matches nothing, whatever request
// the pooled run answers by then (specs/middleware-call).
type layer struct {
	state atomic.Uint64
	// gate is locked, except from the end of a Call whose layer was closed meanwhile until the
	// middleware's goroutine, waiting for that Call, locks it again.
	gate sync.Mutex
}

const (
	layerClosed = iota
	layerOpen
	layerBusy
	layerTurn = 4
)

// leave ends a Call: the layer is open again, or its middleware has returned and waits.
func (l *layer) leave(open uint64) {
	if !l.state.CompareAndSwap(open+1, open) {
		l.gate.Unlock()
	}
}

// makeLayers gives the run a layer for each step a request of the app can take: the app's
// middleware, the match, whose layer is never opened, and the most any route has of its own.
func (r *chainRun) makeLayers() {
	r.layers = make([]layer, len(r.a.mw)+1+r.a.routeLayers)
	for i := range r.layers {
		r.layers[i].gate.Lock()
	}
}

// Request is a read-only view of the request head (ADR 0022). Every string in it is a copy made
// for this request, never the engine's read buffer (ADR 0008), so a middleware that keeps one
// keeps that request's own bytes and no other request's. The body is not part of the view.
//
// A handler gets the view as a field of its Input, `Request bites.Request`, with no tag and no
// Provider; the API document says nothing of it. A Provider and a policy ask for it in their
// dependencies. Read a header, a cookie or a query value through a tagged Input field instead,
// which is checked and documented.
//
// The methods that reach the request itself (RemoteAddr, RequestID, SetRequestID) check that the
// request is still the one running and do nothing, or answer with a zero value, after it has been
// answered: a Request kept past the call holds no pooled object it can read. The time on the
// app's clock is read from the context beside it, with Now(ctx).
type Request struct {
	run                 *chainRun
	gen                 uint64
	method, path, query string
	headers             string       // HTTP requests: header lines as received, "Name: value\r\n" each, copied
	guardHeaders        []headerPair // Guard requests: validated header pairs without HTTP/1.1 re-serialization
	host                string       // an absolute-form or CONNECT target's authority; "" when the Host header says it
}

// Method is the request method, an interned constant for the nine standard ones.
func (r Request) Method() string { return r.method }

// Path is the raw request path, still percent-encoded.
func (r Request) Path() string { return r.path }

// RawQuery is the query after the '?', still percent-encoded; empty when there is none.
func (r Request) RawQuery() string { return r.query }

// Host is the host the request was sent to: the Host header, or the authority of an
// absolute-form target ("GET http://host/path"), which replaces the header (RFC 9112 section
// 3.2.2). It is what Options.Hosts and a WebSocket's Origin check read.
func (r Request) Host() string {
	if r.host != "" {
		return r.host
	}
	return r.Header("host")
}

// Header returns the first value of the header called name (matched without regard to case), or
// "" when the request has none. It scans the copy of the head line by line without allocating:
// quick for one or two lookups.
func (r Request) Header(name string) string {
	for k, v := range r.Headers() {
		if foldEq(k, name) {
			return v
		}
	}
	return ""
}

// Cookie returns the value of the first cookie called name (matched exactly: cookie names are
// case-sensitive) across the request's Cookie header fields, in the order the client sent them,
// and whether there was one. One pair of double quotes around the value is removed and the value
// is not percent-decoded. A pair with no '=' or an empty name is skipped, and an empty name
// returns "", false. The parsing is the one an Input's cookie fields use, so a handler's
// cookie field and this method read the same header the same way (ADR 0043). The value is a substring of the
// request's copy of the head and nothing is allocated; like Header it keeps working on a Request
// kept past the call, and returns what that request sent. A handler reads its cookies through a
// field of its Input tagged cookie:"name" instead; this is for a middleware that decides before the Input exists.
func (r Request) Cookie(name string) (value string, ok bool) {
	if name == "" {
		return "", false
	}
	for k, v := range r.Headers() {
		if !foldEq(k, "cookie") {
			continue
		}
		for len(v) > 0 {
			var n, val string
			var good bool
			n, val, v, good = nextCookie(v)
			if good && n == name {
				return val, true
			}
		}
	}
	return "", false
}

// foldPrefix reports whether line starts with name, ignoring ASCII case.
func foldPrefix(line, name string) bool {
	for j := 0; j < len(name); j++ {
		a, b := line[j], name[j]
		if a == b {
			continue
		}
		if 'A' <= a && a <= 'Z' {
			a += 'a' - 'A'
		}
		if 'A' <= b && b <= 'Z' {
			b += 'a' - 'A'
		}
		if a != b {
			return false
		}
	}
	return true
}

// RemoteAddr is the client's address as the connection reports it (the address of a proxy, when
// there is one in front). The zero AddrPort after the request was answered.
func (r Request) RemoteAddr() netip.AddrPort {
	run := r.lock()
	if run == nil {
		return netip.AddrPort{}
	}
	var ap netip.AddrPort
	if g := run.guard; g != nil {
		ap = g.peer
	} else {
		ap = run.ex.RemoteAddrPort()
	}
	run.mu.Unlock()
	return ap
}

// RequestID is the id a middleware gave this request with SetRequestID, or "". An Observer's End
// reads it too: the run keeps its own copy after the engine has let go of the answer.
func (r Request) RequestID() string {
	run := r.lock()
	if run == nil {
		return ""
	}
	id := run.reqID
	run.mu.Unlock()
	return id
}

// SetRequestID gives the request an id. Every problem+json answer written afterwards, by the
// framework or the engine, carries it as request_id (ADR 0012). The request-ID middleware of
// ADR 0032 is its caller; it does not touch the response headers, which are the middleware's.
func (r Request) SetRequestID(id string) {
	run := r.lock()
	if run == nil {
		return
	}
	run.reqID = id
	if run.guard == nil {
		run.ex.SetRequestID(id)
		run.ex.Context().SetRequestID(id)
	}
	run.mu.Unlock()
}

// addFaultHeader records a header for the 500 the engine writes after a panic, which the
// middleware that adds it on the way out never sees (ADR 0028, ADR 0032). The first-party
// middleware that decorate every answer call it before next: RequestID and CORS.
func (r Request) addFaultHeader(name, value string) {
	run := r.lock()
	if run == nil {
		return
	}
	if run.guard == nil {
		run.ex.AddFaultHeader(name, value)
	}
	run.mu.Unlock()
}

// AddLogAttrs adds attributes to this request's log record (ADR 0023). A Provider calls it with
// what it found, the user's ID for one, and the access log, an Observer, writes them when the
// request has ended (ADR 0051). The attributes are copied; nothing happens after
// the request was answered.
func (r Request) AddLogAttrs(attrs ...slog.Attr) {
	run := r.lock()
	if run == nil {
		return
	}
	run.attrs = append(run.attrs, attrs...)
	run.mu.Unlock()
}

// AppendLogAttrs appends the attributes added to this request so far to dst and returns the
// result, as append does. It copies them, so the slice it returns is the caller's own.
func (r Request) AppendLogAttrs(dst []slog.Attr) []slog.Attr {
	run := r.lock()
	if run == nil {
		return dst
	}
	dst = append(dst, run.attrs...)
	if rc := run.rc; rc != nil {
		dst = rc.AppendLogAttrs(dst)
	}
	run.mu.Unlock()
	return dst
}

func (r Request) live() bool { return r.run != nil && r.run.gen.Load() == r.gen }

// lock returns r.run with its mutex held if r still belongs to the active request, or nil after
// the request has been released. This closes the TOCTOU window between live() and release().
func (r Request) lock() *chainRun {
	run := r.run
	if run == nil {
		return nil
	}
	run.mu.Lock()
	if run.gen.Load() != r.gen {
		run.mu.Unlock()
		return nil
	}
	return run
}

type respKind uint8

const (
	kindNone    respKind = iota // the zero Response: not an answer
	kindInner                   // what the rest of the chain produced, already in the engine's buffer
	kindFresh                   // built by a middleware, written when the chain returns
	kindProblem                 // a fresh problem+json, written with the request id
)

type headerPair struct{ name, value string }

// Response is the answer as middleware sees it (ADR 0022): a status, a content type, the headers
// middleware added, and the size of the body. The body bytes are not part of it: they are
// written once into the engine's own buffer by the innermost step, so no pooled buffer reaches a
// middleware and nothing here can be used to read or rewrite them.
//
// The value is 80 bytes because the headers middleware added are not in it: those of an answer
// from next are kept in the chain's own list, and the Response holds the range that is its
// (this keeps what is copied across each layer small; a Response of 272 B with six pairs inline
// cost 45 ns a request). A fresh Response, which has no chain yet, holds its headers
// on the heap, which is the short-circuit path and not budgeted.
//
// Methods that change it take a pointer, so a middleware writes
//
//	res := next.Call(ctx)
//	res.AddHeader("X-Served-By", "a")
//	return res, nil
//
// A header the handler itself set (a wrapper's Header, Location, Set-Cookie) is not visible here
// and cannot be replaced; a middleware can add headers and change the status. To replace more,
// return a fresh Response (NewResponse) or an error, and the inner answer is dropped. A Response
// used after its request has been answered has no headers and ignores AddHeader.
type Response struct {
	size   int64
	lo, hi int32 // the range of run.hdr that is this Response's headers
	status int32
	kind   respKind
	stream bool   // the answer is a Stream: its body is written after the chain returns, Size is 0
	answer uint16 // which answer of the request it is (chainRun.answer)
	gen    uint64
	run    *chainRun
	ctype  string
	text   string // a fresh body, or a problem's detail
	fresh  *[]headerPair
}

// NewResponse returns a fresh Response with status and no body, to return instead of calling
// next. The status must be 200 to 599; any other is answered as a 500 and logged (a 1xx is not an
// answer: the client would wait for the one after it).
func NewResponse(status int) Response { return Response{kind: kindFresh, status: int32(status)} }

// problemResponse is a fresh problem+json Response with detail (ADR 0012), carrying the request id
// like every other error answer. A first-party middleware that answers a status of its own
// builds it; a middleware of the application's returns an error instead (ADR 0022).
func problemResponse(status int, detail string) Response {
	return Response{kind: kindProblem, status: int32(status), text: detail, ctype: problemType}
}

// Status is the status code. It is 0 for the zero Response and when nothing was answered.
func (r *Response) Status() int { return int(r.status) }

// SetStatus changes the status; the body and headers stay. The status must be 200 to 599; any
// other is answered as a 500 and logged.
func (r *Response) SetStatus(status int) { r.status = int32(status) }

// ContentType is the Content-Type the answer was given, or "" when it has none.
func (r *Response) ContentType() string { return r.ctype }

// Size is the number of body bytes the answer has. It is 0 for a stream, whose body is written
// after every middleware has returned and whose size nobody knows yet: ask Streaming.
func (r *Response) Size() int { return int(r.size) }

// Streaming reports whether the answer is a Stream or an Events (ADR 0030). A middleware sees its
// status, its Content-Type and the headers it adds, as for any answer; it can change the status
// and add headers, which go out with the head, before the first byte. It cannot see the body, as
// with any answer, and a stream answered by a fresh Response is dropped without its function
// running.
func (r *Response) Streaming() bool { return r.stream }

// live is the chain's list of headers when this Response is an answer from next whose request is
// still running, and nil otherwise.
func (r *Response) live() *chainRun {
	if r.kind == kindInner && r.run != nil && r.run.gen.Load() == r.gen {
		return r.run
	}
	return nil
}

// pairs is the headers this Response has.
func (r *Response) pairs() []headerPair {
	if run := r.live(); run != nil {
		return run.hdr[r.lo:r.hi]
	}
	if r.fresh != nil {
		return *r.fresh
	}
	return nil
}

// SetBody gives a fresh Response a body and its content type. It is for a short answer a
// middleware writes itself; the text is copied when the chain returns. On an answer from next it
// replaces the answer: the inner status, headers and body are dropped.
func (r *Response) SetBody(contentType, body string) {
	if r.kind != kindFresh {
		hs := append([]headerPair(nil), r.pairs()...) // the inner body is dropped, the headers middleware added stay
		*r = Response{kind: kindFresh, status: r.status}
		if len(hs) > 0 {
			r.fresh = &hs
		}
	}
	r.ctype, r.text, r.size = contentType, body, int64(len(body))
}

// Header returns the first value of a header a middleware set on this Response, matched without
// regard to case, and whether there is one. HeaderValues returns every value.
func (r *Response) Header(name string) (string, bool) {
	for _, p := range r.pairs() {
		if foldEq(p.name, name) {
			return p.value, true
		}
	}
	return "", false
}

// HeaderValues returns every value of a header a middleware set on this Response, matched
// without regard to case, in the order they were added, or nil when there is none. It is the read
// for a header sent on several lines, such as Set-Cookie, where Header gives the first only; the
// slice is new on each call, and the Response is not changed through it.
func (r *Response) HeaderValues(name string) []string {
	var vs []string
	for _, p := range r.pairs() {
		if foldEq(p.name, name) {
			vs = append(vs, p.value)
		}
	}
	return vs
}

// AddHeader adds a header line, after any with the same name. A name that is not an HTTP token,
// and Content-Length, Transfer-Encoding, Connection or Date, which the engine writes itself, are
// left out of the answer and logged at Error.
func (r *Response) AddHeader(name, value string) {
	p := headerPair{name, value}
	if run := r.live(); run != nil {
		if int(r.hi) != len(run.hdr) {
			// Something was added after this range, by another Response: move the range to the end.
			start := len(run.hdr)
			run.hdr = append(run.hdr, run.hdr[r.lo:r.hi]...)
			r.lo, r.hi = int32(start), int32(len(run.hdr))
		}
		run.hdr = append(run.hdr, p)
		r.hi++
		return
	}
	if r.kind == kindInner {
		return // the request was answered; there is nothing to add to
	}
	if r.fresh == nil {
		r.fresh = new([]headerPair)
	}
	*r.fresh = append(*r.fresh, p)
}

// SetHeader sets a header: it replaces every value of that name this Response already carries from
// a middleware, and adds it otherwise.
func (r *Response) SetHeader(name, value string) {
	if run := r.live(); run != nil {
		ps := run.hdr[r.lo:r.hi]
		first := -1
		for i := range ps {
			if foldEq(ps[i].name, name) {
				first = i
				break
			}
		}
		if first < 0 {
			r.AddHeader(name, value)
			return
		}
		// Always append to the tail of run.hdr rather than mutating in place, so any copy of this
		// Response still sees its own headers and duplicate lines for name are collapsed into one.
		start := len(run.hdr)
		for i, p := range ps {
			if i == first {
				run.hdr = append(run.hdr, headerPair{p.name, value})
			} else if !foldEq(p.name, name) {
				run.hdr = append(run.hdr, p)
			}
		}
		r.lo, r.hi = int32(start), int32(len(run.hdr))
		return
	}
	if r.kind == kindInner {
		return // the request was answered; there is nothing to add to
	}
	if r.fresh == nil {
		r.AddHeader(name, value)
		return
	}
	ps := *r.fresh
	first := -1
	for i := range ps {
		if foldEq(ps[i].name, name) {
			first = i
			break
		}
	}
	if first < 0 {
		r.AddHeader(name, value)
		return
	}
	ns := make([]headerPair, 0, len(ps))
	for i, p := range ps {
		if i == first {
			ns = append(ns, headerPair{p.name, value})
		} else if !foldEq(p.name, name) {
			ns = append(ns, p)
		}
	}
	r.fresh = &ns
}

func foldEq(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		x, y := a[i], b[i]
		if 'A' <= x && x <= 'Z' {
			x += 'a' - 'A'
		}
		if 'A' <= y && y <= 'Z' {
			y += 'a' - 'A'
		}
		if x != y {
			return false
		}
	}
	return true
}

// chainRun is the state of one request's walk through its middleware. It is pooled and never
// reaches user code: Next and Request hold a pointer to it and a generation, and every use checks
// the generation, which release moves on when the request is answered (ADR 0008).
type chainRun struct {
	// Pointer-bearing fields first so the GC stops scanning before the trailing scalar fields.
	a     *App
	ex    *engine.Exchange
	rt    *route
	rc    *reqctx.Ctx // the request's context, which holds what AddLogAttrs(ctx, ...) kept, read at End
	guard *guardConn  // a Guard's check (ADR 0121): ex is nil, and the connection is read from here
	err   error       // the last error answered (NoteError), told to Observers at End
	reqID string      // SetRequestID, kept until End (the engine clears its own once the answer is built)
	hdr   []headerPair
	attrs []slog.Attr
	// layers are the chain's layers, indexed as step counts them (makeLayers): made for the run's
	// first request and kept, turns included, for its others.
	layers []layer
	ctxs   []context.Context
	req    Request
	ps     router.Params
	// Observers (ADR 0051): when Start and End ran.
	began, ended time.Time

	// answer counts what was put in the engine's buffer for this request. A Response from next
	// carries the count of its own: a middleware that called next twice holds two, and only the
	// last is still in the buffer.
	answer uint16
	// probe is probeOn while the chain is run to ask whether the route would let the request in,
	// with the Input and the handler left out (ADR 0090, coreapi.ReqHooks.SetProbe).
	probe probeState

	mu  sync.Mutex // guards live Request reads/writes against release() and pool reuse
	gen atomic.Uint64
}

type probeState uint8

const (
	probeOff     probeState = iota
	probeOn                 // the route is run with the Input and the handler left out
	probeReached            // and got past its Providers and policies
)

// runSeq gives each chainRun its own range of generations: a run the pool dropped and a new one
// must never hold the same number, or a Response kept from the dropped one would pass for the
// new one's.
var runSeq atomic.Uint64

func newRun(a *App) func() any {
	return func() any {
		r := &chainRun{a: a}
		r.gen.Store(runSeq.Add(1) << 32)
		return r
	}
}

// release ends the run: Next and Request values made for it stop working.
func (r *chainRun) release() {
	r.mu.Lock()
	r.gen.Add(1)
	r.ex, r.rt, r.req, r.reqID, r.err, r.rc, r.guard = nil, nil, Request{}, "", nil, nil, nil
	r.probe = probeOff
	clear(r.ctxs)
	r.ctxs = r.ctxs[:0]
	clear(r.ps.Values[:r.ps.N])
	r.ps.Names = nil
	r.ps.N = 0
	clear(r.hdr)
	r.hdr = r.hdr[:0]
	clear(r.attrs)
	r.attrs = r.attrs[:0]
	r.mu.Unlock()
	r.a.runs.Put(r)
}

// serveChain answers a request that has middleware or Observers: the app's (rt is nil, the route
// is matched inside the chain) or only its route's (rt and ps are the match). An observed request
// keeps its run until the engine calls End, after the last byte, which releases it. A misdirected
// request (ADR 0119; rt is nil) is answered its 421, misdirected being the detail, once the
// Observers have started, and runs no middleware.
func (a *App) serveChain(ex *engine.Exchange, rt *route, ps *router.Params, misdirected string) {
	r := a.runs.Get().(*chainRun)
	observed := len(a.obs) > 0
	if observed {
		ex.Observe(r) // first, so that End runs whatever panics below
	} else {
		defer r.release()
	}
	r.mu.Lock()
	r.ex, r.rt = ex, rt
	r.mu.Unlock()
	if r.layers == nil {
		r.makeLayers()
	}
	if rt != nil {
		r.ps.N = ps.N // only the wildcards the match filled, not the whole array
		r.ps.Names = ps.Names
		copy(r.ps.Values[:ps.N], ps.Values[:ps.N])
	}
	// The Input reads its header, cookie and plain path and query values out of the copy of the
	// head (Slab.Alias), so the slab needs room only for what is decoded: at most the target, and
	// nothing when the target has no percent escape and no '+'.
	if t := ex.Head().Target; bytes.IndexByte(t, '%') >= 0 || bytes.IndexByte(t, '+') >= 0 {
		ex.AddSlab(len(t))
	}
	// Room for what the first-party middleware of this chain write into the slab, counted at
	// Registration (slabRoom): nothing for a chain without RequestID or a limit.Rate, since every
	// byte a request allocates brings the next collection nearer (ADR 0003).
	// buildRequest copies the head into the slab, which a route outside the chain does not, and
	// takes the room a route outside the chain decodes into: for a request with a body, room is
	// added back for the text a multipart form or a JSON string with escapes copies out of the
	// body, so it costs no allocation of its own (ADR 0003). That text is never longer than the
	// body, so a body shorter than the head adds its own length, not the head's.
	if h := ex.Head(); h.Chunked {
		ex.AddSlab(ex.HeadLen())
	} else if h.ContentLength > 0 {
		ex.AddSlab(int(min(h.ContentLength, int64(ex.HeadLen()))))
	}
	room := a.room
	if rt != nil {
		room = rt.room
	}
	ex.AddSlab(room)
	if a.traceOn {
		a.beginTrace(ex)
	}
	r.buildRequest()
	rc := ex.Context()
	rc.SetRequest(&a.info, rt.originFor(r.req.method))
	r.rc = rc
	var ctx context.Context = rc
	if observed {
		ctx = r.observe(ctx)
	}
	if misdirected != "" {
		problem(ex, 421, misdirected)
		return
	}
	if rt != nil {
		r.finish(r.routeLayers(ctx))
		return
	}
	r.finish(r.step(ctx, 0))
}

// slabRoom is the room in a request's slab that the middleware among mw declared they write
// into: the id RequestID generates (ADR 0032) and the RateLimit header of each limit.Rate
// (ADR 0055), so that neither costs an allocation, kept through Wrap. A MiddlewareInfo made outside
// this package cannot reserve room, so other middleware reserve nothing.
func slabRoom(mw []Middleware) int {
	n := 0
	for _, m := range mw {
		n += infoOf(m).room
	}
	return n
}

// useOn gives rt its middleware and the slab room they need, and keeps the largest room of any
// route for a request matched inside the app's chain, whose route is not known when its slab is
// sized.
func (a *App) useOn(rt *route, mw []Middleware) {
	rt.mw = mw
	if len(mw) > 0 {
		a.hasRouteMW = true
	}
	a.routeLayers = max(a.routeLayers, len(mw))
	rt.room = slabRoom(mw)
	a.routeRoom = max(a.routeRoom, rt.room)
}

// step runs layer i of the chain: the app's middleware, then the match, then the route's
// middleware, then the route.
func (r *chainRun) step(ctx context.Context, i int) Response {
	na := len(r.a.mw)
	switch {
	case i < na:
		return r.call(r.a.mw[i], ctx, i)
	case i == na:
		return r.dispatch(ctx)
	}
	j := i - na - 1
	if j < len(r.rt.mw) {
		return r.call(r.rt.mw[j], ctx, i)
	}
	return r.serveRoute(ctx)
}

// serveRoute runs the route, whose answer replaces any before it.
func (r *chainRun) serveRoute(ctx context.Context) Response {
	r.answer++ // before it runs: a panic a middleware recovers leaves the buffer in any state
	if r.probe != probeOff {
		r.probeRoute(ctx)
	} else {
		r.rt.serve(r.a, r.ex, &r.ps, ctx, &r.req)
	}
	return r.capture()
}

// probeRoute answers the route as serveRoute would up to where the handler would run: it runs the
// route's Providers and policies, which answer a refusal themselves, and then stops.
func (r *chainRun) probeRoute(ctx context.Context) {
	r.probe = probeOn // a second Call is judged by its own run
	if r.rt.steps == nil {
		r.letThrough()
		return
	}
	f := provFrame{a: r.a, ex: r.ex, ps: &r.ps, ctx: ctx, req: &r.req, steps: r.rt.steps, tail: probeTail{}}
	noescape(&f).runFrom(0)
}

// letThrough notes that a probed request got past the route's Providers and policies, and leaves a
// 204 where the handler's answer would be, which the middleware that asked drops.
func (r *chainRun) letThrough() {
	r.probe = probeReached
	r.ex.Respond(204)
}

// probeTail is the rest of a probed route with Providers or policies. No handler runs after it, so
// runAfter runs no Provider's After for a frame with this tail.
type probeTail struct{}

func (probeTail) afterProviders(f *provFrame) { f.req.run.letThrough() }

// call runs one middleware. Its error becomes the answer here, and so does a Response that is no
// longer what the engine's buffer holds, so the caller above sees the final status.
func (r *chainRun) call(m Middleware, ctx context.Context, i int) Response {
	res, err := r.serveLayer(m, ctx, i)
	if err != nil {
		r.answer++
		r.a.answerError(r.ex, err)
		return r.capture()
	}
	if res.kind == kindInner && (res.gen != r.gen.Load() || res.answer != r.answer) {
		if res.gen != r.gen.Load() {
			r.a.log.Error("bites: a middleware returned a Response kept from another request")
		} else {
			r.a.log.Error("bites: a middleware called next.Call again and returned the Response of an earlier Call, whose body the later one replaced: return the Response of the last Call", "middleware", middlewareName(m))
		}
		r.answer++
		problem(r.ex, 500, "")
		return r.capture()
	}
	return res
}

// serveLayer runs m as layer i, open for as long as m's Serve runs. A Call that Serve left running
// on another goroutine still uses the request, so it is waited for, as Timeout waits for a handler
// past its deadline (ADR 0049), before anything else touches the run or gives it back.
func (r *chainRun) serveLayer(m Middleware, ctx context.Context, i int) (Response, error) {
	l := &r.layers[i]
	open := l.state.Load() + layerTurn + layerOpen // the layer is closed: layerClosed is 0
	l.state.Store(open)
	defer func() { // also when Serve panics or ends its goroutine
		if l.state.Swap(open-layerOpen) == open+1 {
			r.a.log.Error("bites: a middleware returned while its next.Call was still running on another goroutine; the answer waits for that Call. Call next on the goroutine Serve runs on, and bound a handler's time with the route option bites.Timeout",
				"middleware", middlewareName(m), "method", r.req.method, "path", r.req.path)
			l.gate.Lock()
		}
	}()
	return m.Serve(ctx, r.req, Next{run: r, open: open, step: int32(i + 1)})
}

// middlewareName names m in a log line: its MiddlewareInfo.Name, the function a MiddlewareFunc
// holds, or its type.
func middlewareName(m Middleware) string {
	if d := infoOf(m); d.Name != "" {
		return d.Name
	}
	if reflect.ValueOf(m).Kind() == reflect.Func {
		return funcName(m)
	}
	return fmt.Sprintf("%T", m)
}

// dispatch matches the route inside the app's chain, so a 404, 405 and a preflight are seen by
// the app's middleware.
func (r *chainRun) dispatch(ctx context.Context) Response {
	head := r.ex.Head()
	rt, res, allow := r.a.router.Lookup(head.Method, head.Path, &r.ps)
	if res != router.Found {
		r.answer++
		r.a.unmatched(r.ex, res, allow)
		return r.capture()
	}
	r.rt = rt
	r.ex.Context().SetOrigin(rt.originFor(r.req.method))
	return r.routeLayers(ctx)
}

// routeLayers runs the matched route's middleware and the route, under the route's default
// handler deadline when it has one (timeout.go): the deadline bounds them all, as the outermost
// of the route's middleware would.
func (r *chainRun) routeLayers(ctx context.Context) Response {
	rt := r.rt
	if rt.due != 0 {
		r.ex.SetDue(rt.due)
	}
	var res Response
	if len(rt.mw) == 0 {
		res = r.serveRoute(ctx)
	} else {
		res = r.step(ctx, len(r.a.mw)+1)
	}
	if rt.due != 0 {
		if late, ago := r.ex.EndDue(); late && !r.a.lateKept(r.req.method, r.req.path, r.req.RequestID(), rt.dueD, rt.dueD+ago, res.Status(), res.stream) {
			return problemResponse(503, timeoutDetail)
		}
	}
	return res
}

// capture turns what the engine's buffer holds into the Response value.
func (r *chainRun) capture() Response {
	p := r.ex.Pending()
	return Response{
		kind: kindInner, gen: r.gen.Load(), run: r, answer: r.answer,
		lo: int32(len(r.hdr)), hi: int32(len(r.hdr)),
		status: int32(p.Status()), size: int64(p.BodyLen()),
		ctype: p.ContentType(), stream: p.Streaming(),
	}
}

// finish writes the Response the outermost layer returned into the engine's buffer.
func (r *chainRun) finish(res Response) {
	ex := r.ex
	st := int(res.status)
	switch res.kind {
	case kindInner: // call has checked that it is what the buffer holds
		if st != 0 && st != ex.Pending().Status() { // unchanged, it may be the 101 of a WebSocket
			if badStatus(st) {
				r.a.log.Error("bites: a middleware set a status that is not a status", "status", st)
				problem(ex, 500, "")
				return
			}
			ex.Pending().SetStatus(st)
		}
	case kindFresh, kindProblem:
		if badStatus(st) {
			r.a.log.Error("bites: a middleware returned a Response with a status that is not a status", "status", st)
			problem(ex, 500, "")
			return
		}
		if res.kind == kindProblem {
			problem(ex, st, res.text)
			break
		}
		w := ex.Respond(st)
		if res.ctype != "" {
			w.Header("Content-Type", res.ctype)
		}
		if res.text != "" {
			b := w.Body()
			*b = append(*b, res.text...)
		}
	default:
		r.a.log.Error("bites: a middleware returned the zero Response and no error; return next.Call(ctx), a NewResponse or an error")
		problem(ex, 500, "")
		return
	}
	w := ex.Pending()
	for _, p := range res.pairs() {
		w.Header(p.name, p.value)
	}
}

// badStatus reports whether s is not the status of an answer. A 1xx is not: it announces one, and
// the client reads the next answer on the connection as this request's.
func badStatus(s int) bool { return s < 200 || s > 599 }

// buildRequest copies the request line and the header block once into the slab (ADR 0022), the
// slab having been sized for it by AddSlab, as one copy of the bytes as received. The path and
// the query are substrings of that copy. Nothing in the Request points at the engine's read buffer.
func (r *chainRun) buildRequest() {
	ex := r.ex
	h := ex.Head()
	slab := ex.Slab()
	raw := ex.RawHead()
	all := slab.Copy(raw)
	slab.Alias(raw, all)
	var headers string
	if i := strings.IndexByte(all, '\n'); i >= 0 {
		headers = all[i+1:]
	}
	r.req = Request{
		run: r, gen: r.gen.Load(),
		method:  internMethod(h.Method, slab),
		path:    slab.Copy(h.Path),
		query:   slab.Copy(h.RawQuery),
		headers: headers,
	}
	// An origin-form target, the usual one, leaves the Host header to say it.
	if t := h.Target; len(t) > 0 && t[0] != '/' && !h.Asterisk {
		r.req.host = slab.Copy(h.Host)
	}
}

// internMethod gives the method as a string: a constant for the nine standard ones, else a copy
// in slab, or a string of its own when slab is nil.
func internMethod(m []byte, slab *wire.Slab) string {
	switch string(m) {
	case "GET":
		return "GET"
	case "HEAD":
		return "HEAD"
	case "POST":
		return "POST"
	case "PUT":
		return "PUT"
	case "DELETE":
		return "DELETE"
	case "CONNECT":
		return "CONNECT"
	case "OPTIONS":
		return "OPTIONS"
	case "TRACE":
		return "TRACE"
	case "PATCH":
		return "PATCH"
	}
	if slab == nil {
		return string(m)
	}
	return slab.Copy(m)
}

// Headers yields every header field of the request as received, in order: the name with the
// capitalisation the client used, and the value with the whitespace around it trimmed. A field
// sent twice is yielded twice. The strings are the copies the view holds (ADR 0008), so keeping
// one is safe; the iteration allocates nothing.
//
// It exists for code that must hand the whole head to something else, such as the
// bites/stdhttp package building an http.Request (ADR 0019); a middleware that wants one field
// uses Header.
func (r Request) Headers() iter.Seq2[string, string] {
	return func(yield func(name, value string) bool) {
		if r.guardHeaders != nil {
			for _, p := range r.guardHeaders {
				if !yield(p.name, trimOWS(p.value)) {
					return
				}
			}
			return
		}
		b := r.headers
		for len(b) > 0 {
			i := strings.IndexByte(b, '\n')
			if i < 0 {
				return
			}
			line := b[:i]
			b = b[i+1:]
			if len(line) <= 1 { // the blank line that ends the block
				return
			}
			c := strings.IndexByte(line, ':')
			if c <= 0 {
				continue
			}
			if !yield(line[:c], trimOWS(line[c+1:])) {
				return
			}
		}
	}
}

// revHeaders walks a request's header fields in reverse order without allocating, whether they
// come from an HTTP Request's raw head, a Guard's pairs, or a parsed h1.Header slice.
type revHeaders struct {
	raw   string
	pairs []headerPair
	h1    []h1.Header
	idx   int
}

func (r Request) revHeaders() revHeaders {
	if r.guardHeaders != nil {
		return revHeaders{pairs: r.guardHeaders, idx: len(r.guardHeaders)}
	}
	return revHeaders{raw: r.headers}
}

func h1RevHeaders(hs []h1.Header) revHeaders {
	return revHeaders{h1: hs, idx: len(hs)}
}

func (h *revHeaders) next() (name, value string, ok bool) {
	if h.pairs != nil {
		if h.idx <= 0 {
			return "", "", false
		}
		h.idx--
		p := h.pairs[h.idx]
		return p.name, trimOWS(p.value), true
	}
	if h.h1 != nil {
		if h.idx <= 0 {
			return "", "", false
		}
		h.idx--
		f := &h.h1[h.idx]
		return unsafe.String(unsafe.SliceData(f.Name), len(f.Name)), trimOWS(unsafe.String(unsafe.SliceData(f.Value), len(f.Value))), true
	}
	for len(h.raw) > 0 {
		var line string
		line, h.raw = lastLine(h.raw)
		c := strings.IndexByte(line, ':')
		if c <= 0 {
			continue
		}
		return line[:c], trimOWS(line[c+1:]), true
	}
	return "", "", false
}
