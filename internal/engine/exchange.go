package engine

import (
	"bytes"
	"errors"
	"math"
	"net"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nevindra/bites/internal/h1"
	"github.com/nevindra/bites/internal/reqctx"
	"github.com/nevindra/bites/internal/wire"
)

const (
	bodyNone uint8 = iota
	bodyUnread
	bodyRead
)

// The refusals ReadBody returns. They are *h1.Error so the framework can answer with
// errors.As; Close is true on all of them because the body's framing is no longer trusted
// (ADR 0045), and the engine closes after the response whatever the framework answers.
var (
	ErrBodyTimeout = &h1.Error{Status: 408, Close: true, Reason: "request body too slow"}
	ErrBodyShort   = &h1.Error{Status: 400, Close: true, Reason: "request body ended early"}
)

// BodyTooLarge is the 413 of a body over max bytes. Its reason names the limit, so a client, or
// an agent reading the answer, knows how far to cut the body without reading the server's code.
func BodyTooLarge(max int64) *h1.Error {
	return &h1.Error{Status: 413, Close: true, Reason: "request body too large: this route reads at most " + strconv.FormatInt(max, 10) + " bytes"}
}

// Exchange is one request in flight. The engine owns it inside the pooled scratch and reuses it
// for the next request on the connection, so an idle connection carries none of it and it never
// reaches user code (ADR 0008): the framework copies what users see into the slab.
type Exchange struct {
	// Pointer-bearing fields first so GC stops scanning before the trailing scalar fields.
	c     *conn
	ctx   *reqctx.Ctx
	ws    *WS   // the WebSocket the route is opening, between NewWS and the end of the request (ws.go)
	ender Ender // set by the framework with Observe (ADR 0051)
	slab  wire.Slab
	body  []byte
	reqID string

	readN       int64 // body bytes read from the client
	wrote       int64 // body bytes written, after gzip
	headLen     int
	slabSize    int // what the slab will be made with, until the first call of Slab
	bodyState   uint8
	sent100     bool
	closeAfter  bool
	slabReady   bool // the slab has its buffer
	writeFailed bool // a write of the answer failed: the client left or stopped reading
}

// Ender is told once that an observed request has really ended (ADR 0051): after the last byte
// of its answer was written, after the 101 of an upgrade, or once the engine gave the connection
// up. End runs on the connection's goroutine, before the connection reads its next request, and
// reports whether the connection may carry on; false closes it (an Observer panicked in End and
// the engine cannot tell what state it left).
type Ender interface {
	End(ex *Exchange, e Ended) bool
}

// Ended is what the engine knows of a request once it has ended.
type Ended struct {
	Status    int    // the status sent; the status the chain left when nothing was sent (0 for none)
	Read      int64  // body bytes read from the client
	Written   int64  // body bytes written, after gzip; 0 for a HEAD and when nothing reached the client
	Streamed  bool   // the answer was a Stream or an Events
	Upgraded  bool   // the answer was the 101 of a WebSocket upgrade
	Panicked  bool   // the handler, a middleware, an Observer's Start or the stream function panicked
	Abandoned bool   // the client left, or stopped reading, before the answer reached it whole
	Err       error  // a stream function's error after its first byte, which cut the stream
	Panic     any    // the value recovered when Panicked
	Stack     []byte // the stack of the goroutine that panicked; a fresh slice
}

// fault is what the engine recovered or was told while serving one request, kept in handle's
// frame and not in the connection, so an idle connection holds nothing for it.
type fault struct {
	err   error
	val   any
	stack []byte
}

// ErrorNoter is optionally implemented by an Ender that wants to be told, as it happens, of each
// error the framework answered (ADR 0051).
type ErrorNoter interface{ NoteError(err error) }

// NoteError tells the request's Ender, when it takes errors, that the framework answered err. It
// does nothing for a request nobody observes, and allocates nothing.
func (ex *Exchange) NoteError(err error) {
	if n, ok := ex.ender.(ErrorNoter); ok {
		n.NoteError(err)
	}
}

// Observe asks the engine to call e.End once this request has ended. The framework calls it
// before anything of its own can panic, so that End runs whatever happens; the value is dropped
// when End has run.
func (ex *Exchange) Observe(e Ender) { ex.ender = e }

func (ex *Exchange) begin(c *conn, headLen int) {
	ex.c = c
	ex.headLen = headLen
	if ex.reqID != "" {
		ex.reqID = ""
	}
	if ex.body != nil {
		ex.body = nil
	}
	sc := c.sc
	if sc.mp != nil {
		sc.mp = nil
	}
	ex.sent100, ex.closeAfter = false, false
	if ex.ws != nil {
		ex.ws = nil
	}
	if ex.ender != nil {
		ex.ender = nil
	}
	ex.readN, ex.wrote, ex.writeFailed = 0, 0, false
	req := &sc.req
	ex.bodyState = bodyNone
	if req.Chunked || req.ContentLength > 0 {
		ex.bodyState = bodyUnread
	}
	r := &sc.resp
	r.reset()
	if r.lateName != "" || r.late != "" || r.lateSent != nil {
		r.lateName, r.late, r.lateSent = "", "", nil
	}
	if len(r.extraLate) > 0 {
		r.extraLate = r.extraLate[:0]
	}
	r.private, r.varyCookie = false, false
	if len(r.fault) > 0 {
		r.fault = r.fault[:0]
	}
	r.faultFlags = 0
}

// AddFaultHeader records a header line for the 500 the engine writes after a panic, which no
// middleware decorates because the chain never returned (ADR 0028): a middleware that adds a
// header on the way out records it here before it calls the next layer (the request id, the CORS
// headers of ADR 0032). The line is copied into the scratch, cleaned as Header cleans, and kept
// until the next request begins; it is never on an answer the chain returned. Of two lines with
// one name the last recorded, the inner middleware's, is written, as on an answer the chain
// returned; Vary and Set-Cookie keep every line.
func (ex *Exchange) AddFaultHeader(name, value string) {
	if !headerName(name) {
		return
	}
	r := &ex.c.sc.resp
	r.faultFlags |= headerFlag(name, value)
	r.fault = appendClean(r.fault, name)
	r.fault = append(r.fault, ':', ' ')
	r.fault = appendClean(r.fault, value)
	r.fault = append(r.fault, '\r', '\n')
}

// appendFault appends the recorded fault lines to head, leaving out one whose header a later line
// replaces. It looks for them here, when a request has panicked, and not as they are recorded,
// which every request does.
func (r *Response) appendFault(head []byte) []byte {
	for rest := r.fault; len(rest) > 0; {
		end := bytes.IndexByte(rest, '\n') + 1
		line := rest[:end]
		rest = rest[end:]
		name := line[:bytes.IndexByte(line, ':')+1]
		if !recordsAgain(rest, name) || foldEq(name, "vary:") || foldEq(name, "set-cookie:") {
			head = append(head, line...)
		}
	}
	return head
}

// recordsAgain reports whether one of lines starts with name, which ends in its colon.
func recordsAgain(lines, name []byte) bool {
	for len(lines) > 0 {
		if len(lines) >= len(name) && bytes.EqualFold(lines[:len(name)], name) {
			return true
		}
		lines = lines[bytes.IndexByte(lines, '\n')+1:]
	}
	return false
}

// SetLateCookie asks for the Set-Cookie value to be added to this request's answer when its head
// is completed, unless the answer's status is 400 or more or the answer already sets a cookie
// called name (the handler's own change wins). A second call with the same name replaces the
// first; a call with a different name is kept alongside it so multiple Providers with After
// hooks (e.g. two sessions) do not clobber each other. sent, when not nil, is called once as the
// head is completed, on the request's goroutine and before the head is written, with whether the
// cookie went into it.
func (ex *Exchange) SetLateCookie(name, value string, sent func(bool)) {
	r := &ex.c.sc.resp
	if r.lateName == "" || r.lateName == name {
		r.lateName, r.late, r.lateSent = name, value, sent
		return
	}
	for i := range r.extraLate {
		if r.extraLate[i].name == name {
			r.extraLate[i] = lateCookie{name: name, value: value, sent: sent}
			return
		}
	}
	r.extraLate = append(r.extraLate, lateCookie{name: name, value: value, sent: sent})
}

type lateCookie struct {
	name, value string
	sent        func(bool)
}

// MarkPrivate says this request's answer is personal: it was made for a credential the request
// carried (a session, a cookie a Provider reads, a token), so a cache must not keep it. The head
// then gets Cache-Control: private, no-store unless the answer already has a Cache-Control of its
// own. It costs one store, and a request that never calls it pays nothing.
func (ex *Exchange) MarkPrivate() { ex.c.sc.resp.private = true }

// VaryCookie says this request's answer was made from its Cookie header, or could have been (a
// route that reads or writes a session, whether or not a cookie came): the head then lists Cookie
// in Vary, unless a Vary it has lists Cookie or * already. It costs one store.
func (ex *Exchange) VaryCookie() { ex.c.sc.resp.varyCookie = true }

// appendLate adds the late Set-Cookie line to head when SetLateCookie's conditions hold, and tells
// the sent function of SetLateCookie whether it did. An answer that carries a late cookie, or that
// MarkPrivate marked, also gets Cache-Control: private, no-store when it has no Cache-Control, and
// one that VaryCookie marked gets Vary: Cookie.
func (r *Response) appendLate(head []byte) []byte {
	if r.lateName == "" && r.lateSent == nil && len(r.extraLate) == 0 && !r.private && !r.varyCookie {
		return head
	}
	anyCookie := false
	applyOne := func(name, value string, sent func(bool)) {
		ok := name != "" && r.status < 400 && (r.hdrFlags&hdrSetCookie == 0 || !setsCookie(head, name))
		if sent != nil {
			sent(ok)
		}
		if ok {
			anyCookie = true
			r.hdrFlags |= hdrSetCookie
			head = append(head, "Set-Cookie: "...)
			head = appendClean(head, value)
			head = append(head, '\r', '\n')
		}
	}
	if r.lateName != "" || r.lateSent != nil {
		name, value, sent := r.lateName, r.late, r.lateSent
		r.lateName, r.late, r.lateSent = "", "", nil
		applyOne(name, value, sent)
	}
	for i := range r.extraLate {
		lc := r.extraLate[i]
		r.extraLate[i] = lateCookie{}
		applyOne(lc.name, lc.value, lc.sent)
	}
	r.extraLate = r.extraLate[:0]
	if (anyCookie || r.private) && r.status >= 200 && r.hdrFlags&hdrCacheControl == 0 {
		r.hdrFlags |= hdrCacheControl
		head = append(head, "Cache-Control: private, no-store\r\n"...)
	}
	if r.varyCookie && r.status >= 200 && r.hdrFlags&hdrVaryCookie == 0 {
		r.hdrFlags |= hdrVaryCookie
		head = append(head, "Vary: Cookie\r\n"...)
	}
	return head
}

// setsCookie reports whether head has a Set-Cookie line for the cookie called name.
func setsCookie(head []byte, name string) bool {
	const key = "set-cookie:"
	for len(head) > 0 {
		i := bytes.IndexByte(head, '\n')
		if i < 0 {
			break
		}
		line := head[:i]
		head = head[i+1:]
		if len(line) <= len(key) || !strings.EqualFold(string(line[:len(key)]), key) {
			continue
		}
		v := bytes.TrimLeft(line[len(key):], " \t")
		if len(v) > len(name) && string(v[:len(name)]) == name && v[len(name)] == '=' {
			return true
		}
	}
	return false
}

// Head is the parsed request head. It borrows the read buffer and is valid until the response
// is written.
func (ex *Exchange) Head() *h1.Request { return &ex.c.sc.req }

// RemoteAddr is the client's address as the connection reports it.
func (ex *Exchange) RemoteAddr() net.Addr { return ex.c.nc.RemoteAddr() }

// Slab is this request's text buffer: one allocation sized to the head, plus the declared
// Content-Length when the whole body was already in the read buffer with the head (ADR 0008,
// ADR 0044). A body still to arrive is read into a region of its own that grows with the bytes.
// The buffer is made on the first call, so AddSlab can still change its size before that.
func (ex *Exchange) Slab() *wire.Slab {
	if !ex.slabReady {
		ex.slabReady = true
		ex.slab.Init(ex.slabSize)
	}
	return &ex.slab
}

// SlabIfUsed is the slab without making its buffer: a zero Slab, which allocates on its own for
// any text that is copied into it. A route whose Input keeps no text decodes with it and saves
// the buffer's allocation. A later call of Slab still makes the buffer, with what is left to it.
func (ex *Exchange) SlabIfUsed() *wire.Slab { return &ex.slab }

// AddSlab makes the slab n bytes larger, for a request whose route copies the head into it
// (ADR 0022). It has an effect only before the first call of Slab; afterwards the copy falls
// back to allocations of its own, which is correct and costs more.
func (ex *Exchange) AddSlab(n int) {
	if !ex.slabReady {
		ex.slabSize += n
	}
}

// RawHead is the request line and header block exactly as received, in the connection's read
// buffer: pooled memory the framework may copy but never keep (ADR 0008). It is valid until the
// response is written.
func (ex *Exchange) RawHead() []byte { return ex.c.sc.buf[:ex.headLen] }

// HeadLen is the size of the request line and header block as received.
func (ex *Exchange) HeadLen() int { return ex.headLen }

// SetRequestID records the id a middleware gave this request, so every problem+json answer
// carries it, including the 500 the engine writes after a panic (ADR 0012). The string is the
// caller's and is never modified.
func (ex *Exchange) SetRequestID(id string) { ex.reqID = id }

// RequestID is what SetRequestID recorded for this request, or "".
func (ex *Exchange) RequestID() string { return ex.reqID }

// RemoteAddrPort is the client's address without allocating for the usual connections: the
// client a PROXY header named (ADR 0058), or the connection's peer. A Unix socket's peer has no
// address and is the zero AddrPort (ADR 0068).
func (ex *Exchange) RemoteAddrPort() netip.AddrPort {
	if pc := ex.c.proxyConn(); pc != nil && pc.named {
		return pc.peer
	}
	ap, _ := peerOf(ex.c.raw())
	return ap
}

// PeerIsUnix reports whether the request's peer is the process at the other end of a Unix
// socket: the connection is a Unix socket and no PROXY header named another client. It is what
// trusting a Unix peer as a proxy starts from (ADR 0058), and allocates nothing.
func (ex *Exchange) PeerIsUnix() bool {
	if pc := ex.c.proxyConn(); pc != nil && pc.named {
		return false
	}
	_, unix := peerOf(ex.c.raw())
	return unix
}

// Pending is the response as built so far, for the framework to read its status, size and
// content type, and to change its status. It belongs to the engine's pool: the framework must
// not keep it past the end of Serve.
func (ex *Exchange) Pending() *Response { return &ex.c.sc.resp }

// Context is this request's context, created with the connection as its Watch (ADR 0016).
func (ex *Exchange) Context() *reqctx.Ctx { return ex.ctx }

// ReadBody reads the whole body into the slab. It sends 100 Continue first when the client
// asked for it, answers 413 without reading when the body is over max, and 408 when it takes
// longer than timeout. The engine never modifies them afterwards; the framework may, as a
// Form body is unescaped in place (form.go), since the slab is this request's own. A second call
// returns the same bytes. The errors are *h1.Error.
func (ex *Exchange) ReadBody(max int64, timeout time.Duration) ([]byte, error) {
	if ex.bodyState == bodyRead {
		return ex.body, nil
	}
	c := ex.c
	req := &c.sc.req
	if ex.bodyState == bodyNone {
		return nil, nil
	}
	if max <= 0 {
		max = DefaultBodyLimit
	}
	if timeout <= 0 {
		timeout = DefaultBodyTimeout
	}
	fail := func(e *h1.Error) ([]byte, error) { ex.closeAfter = true; return nil, e }
	if !req.Chunked && req.ContentLength > max {
		return fail(BodyTooLarge(max))
	}
	s := c.srv
	if err := ex.send100Continue(); err != nil {
		return fail(ErrBodyShort)
	}
	// A body already whole in the read buffer is not waited for, so it needs no deadline: the
	// usual small POST skips a clock read and two timer changes (docs/research/hotpath-mac at 4d6702c).
	if req.Chunked || int64(c.sc.r1-c.sc.r0) < req.ContentLength {
		c.holdBody() // before the deadline: stopping a reader goroutine moves it
		c.setReadDeadline(s.now().Add(timeout))
	}
	var body []byte
	var err error
	if req.Chunked {
		body, err = ex.readChunked(max)
	} else {
		body, err = ex.readLength(int(req.ContentLength))
	}
	if err != nil {
		ex.closeAfter = true
		if errors.Is(err, os.ErrDeadlineExceeded) {
			c.releaseBody(false)
			return nil, ErrBodyTimeout
		}
		var he *h1.Error
		if errors.As(err, &he) {
			c.releaseBody(false)
			return nil, he
		}
		c.releaseBody(true)
		return nil, ErrBodyShort
	}
	c.releaseBody(false)
	ex.bodyState, ex.body = bodyRead, body
	ex.readN = int64(len(body))
	return body, nil
}

var continueLine = []byte("HTTP/1.1 100 Continue\r\n\r\n")

// firstBody is the most a body region holds before a byte of the body has proved the client is
// sending it (ADR 0044): a client that declares a large Content-Length and goes quiet holds this
// much, not what it declared.
const firstBody = 64 << 10

// readLength reads a Content-Length body of n bytes.
//
// Where the body lives. When the slab was sized for it (the whole body was already in the read
// buffer when the head was parsed, the common case) the body is reserved in the slab and nothing
// is allocated here. Otherwise the body goes in a region of its own, starting at
// min(n, firstBody) and doubling, capped at n, as bytes arrive. Growing moves bytes, which is
// safe only because nothing points into the region until this function returns: the framework
// makes strings over the body (JSON decoding takes views of it) after ReadBody, never during.
// The slab itself never grows, so the head's copies, made before ReadBody, never move (ADR 0008).
func (ex *Exchange) readLength(n int) ([]byte, error) {
	c := ex.c
	sc := c.sc
	have := min(sc.r1-sc.r0, n)
	var dst []byte
	if slab := ex.Slab(); n <= slab.Remaining() {
		dst = slab.Reserve(n)
	} else {
		dst = make([]byte, min(n, max(firstBody, have)))
	}
	got := copy(dst, sc.buf[sc.r0:sc.r0+have])
	sc.r0 += got
	for got < n {
		if got == len(dst) {
			nb := make([]byte, min(n, 2*len(dst)))
			copy(nb, dst[:got])
			dst = nb
		}
		m, err := c.nc.Read(dst[got:])
		got += m
		if err != nil && got < n {
			return nil, err
		}
	}
	return dst, nil
}

// readChunked decodes a chunked body straight into a region that doubles as bytes arrive, capped
// at limit+1 (one byte over the limit is enough to refuse it). The region is the body the
// framework keeps, so nothing is staged and nothing is copied afterwards; it starts at 4 KiB so
// a client that sends the head and goes quiet holds that, not the limit.
// send100Continue writes "100 Continue" once if the request asked for it.
func (ex *Exchange) send100Continue() error {
	c := ex.c
	if !c.sc.req.Expect100 || ex.sent100 {
		return nil
	}
	ex.sent100 = true
	c.setWriteDeadline(c.srv.now().Add(c.srv.o.WriteTimeout))
	_, err := c.nc.Write(continueLine)
	return err
}

// readAux reads the next wire chunk into the scratch's aux buffer, marking the initial read
// buffer consumed. Shared by Exchange.readChunked and uploadSource.fillChunked.
func (c *conn) readAux() ([]byte, error) {
	sc := c.sc
	if sc.aux == nil {
		sc.aux = make([]byte, bufSize)
	}
	m, err := c.nc.Read(sc.aux)
	if m == 0 {
		return nil, err
	}
	sc.r0 = sc.r1 // everything in buf is consumed from here on
	return sc.aux[:m], nil
}

// saveChunkedTail records any pipelined bytes that arrived after the final chunk.
func (c *conn) saveChunkedTail(rest []byte, fromAux bool) {
	if fromAux {
		c.sc.auxRest = rest
	} else {
		c.sc.r0 = c.sc.r1 - len(rest)
	}
}

func (ex *Exchange) readChunked(limit int64) ([]byte, error) {
	c := ex.c
	sc := c.sc
	var dec h1.ChunkedDecoder
	dec.Reset(c.srv.o.Limits.MaxHead)
	maxAlloc := int64(math.MaxInt) - 1
	lim := int(min(limit, maxAlloc)) + 1
	var body []byte
	in := sc.buf[sc.r0:sc.r1]
	fromAux := false
	for {
		if len(in) == 0 {
			var err error
			in, err = c.readAux()
			if err != nil {
				return nil, err
			}
			fromAux = true
		}
		if cap(body)-len(body) < 4096 && cap(body) < lim {
			nb := make([]byte, len(body), min(lim, max(4096, 2*cap(body))))
			copy(nb, body)
			body = nb
		}
		consumed, outN, done, err := dec.Decode(in, body[len(body):cap(body)])
		body = body[:len(body)+outN]
		in = in[consumed:]
		if int64(len(body)) > limit {
			return nil, BodyTooLarge(limit)
		}
		if err != nil {
			return nil, err
		}
		if done {
			break
		}
		if consumed == 0 && outN == 0 && len(body) >= lim {
			return nil, BodyTooLarge(limit)
		}
	}
	c.saveChunkedTail(in, fromAux)
	return body[:len(body):len(body)], nil
}

// Header presence bitmask maintained on Response.hdrFlags as headers are appended so appendLate
// and negotiate skip rescanning Response.head on the hot path.
const (
	hdrSetCookie uint8 = 1 << iota
	hdrCacheControl
	hdrNoTransform
	hdrVaryCookie
	hdrVaryAcceptEncoding
	hdrContentEncoding
	hdrContentRange
	hdrETag
)

func headerFlag(name, value string) uint8 {
	switch len(name) {
	case 4:
		if strings.EqualFold(name, "vary") {
			var f uint8
			if hasTokenStr(value, "*") {
				return hdrVaryCookie | hdrVaryAcceptEncoding
			}
			if hasTokenStr(value, "cookie") {
				f |= hdrVaryCookie
			}
			if hasTokenStr(value, "accept-encoding") {
				f |= hdrVaryAcceptEncoding
			}
			return f
		}
		if strings.EqualFold(name, "etag") {
			return hdrETag
		}
	case 10:
		if strings.EqualFold(name, "set-cookie") {
			return hdrSetCookie
		}
	case 13:
		if strings.EqualFold(name, "cache-control") {
			if hasTokenStr(value, "no-transform") {
				return hdrCacheControl | hdrNoTransform
			}
			return hdrCacheControl
		}
		if strings.EqualFold(name, "content-range") {
			return hdrContentRange
		}
	case 16:
		if strings.EqualFold(name, "content-encoding") {
			return hdrContentEncoding
		}
	}
	return 0
}

func headerFlagBytes(name string, value []byte) uint8 {
	switch len(name) {
	case 4:
		if strings.EqualFold(name, "vary") {
			var f uint8
			if hasToken(value, "*") {
				return hdrVaryCookie | hdrVaryAcceptEncoding
			}
			if hasToken(value, "cookie") {
				f |= hdrVaryCookie
			}
			if hasToken(value, "accept-encoding") {
				f |= hdrVaryAcceptEncoding
			}
			return f
		}
		if strings.EqualFold(name, "etag") {
			return hdrETag
		}
	case 10:
		if strings.EqualFold(name, "set-cookie") {
			return hdrSetCookie
		}
	case 13:
		if strings.EqualFold(name, "cache-control") {
			if hasToken(value, "no-transform") {
				return hdrCacheControl | hdrNoTransform
			}
			return hdrCacheControl
		}
		if strings.EqualFold(name, "content-range") {
			return hdrContentRange
		}
	case 16:
		if strings.EqualFold(name, "content-encoding") {
			return hdrContentEncoding
		}
	}
	return 0
}

func hasTokenStr(v, want string) bool {
	for len(v) > 0 {
		var item string
		if i := strings.IndexByte(v, ','); i >= 0 {
			item, v = v[:i], v[i+1:]
		} else {
			item, v = v, ""
		}
		if i := strings.IndexAny(item, ";="); i >= 0 {
			item = item[:i]
		}
		item = strings.TrimSpace(item)
		if len(item) == len(want) && strings.EqualFold(item, want) {
			return true
		}
	}
	return false
}

// Response is the answer being built. It lives in the pooled scratch, so the framework fills
// it and returns; the engine writes it once after Serve returns (ADR 0009).
type Response struct {
	status     int
	set        bool
	hdrFlags   uint8
	faultFlags uint8
	head       []byte
	body       []byte
	spare      []byte       // the scratch's own body buffer while Reserve has put a large one in body
	ctype      string       // the last Content-Type given to Header
	stream     StreamRunner // set when the body is a stream, written after Serve returns (ADR 0030)
	live       bool
	sized      bool // the stream has a length it declared, sent as Content-Length (a File, ADR 0043)
	length     int64

	upgrade *WS // set when the answer is the 101 of a WebSocket handshake (ws.go)

	// A Set-Cookie value the framework asked for while serving (a session's refresh, ADR 0056),
	// added when the head is completed unless the answer failed or sets a cookie of lateName
	// itself. Kept across Respond, which a later step calls, and cleared when a request begins.
	lateName, late string
	lateSent       func(bool) // told whether the late cookie went into the head; nil for none
	extraLate      []lateCookie

	// private is set by MarkPrivate: the answer is personal and gets Cache-Control: private,
	// no-store when the handler set none. Cleared when a request begins.
	private bool

	// varyCookie is set by VaryCookie: the head lists Cookie in Vary. Cleared when a request
	// begins.
	varyCookie bool

	// fault is the header lines AddFaultHeader recorded, added to the 500 the engine writes
	// after a panic. Kept across Respond and reset, and emptied when a request begins; its buffer
	// stays with the scratch, so recording costs no allocation once it has grown.
	fault []byte

	dropped string // the first name Header refused, quoted, until it is logged
}

func (r *Response) reset() {
	if r.stream != nil {
		r.dropStream()
		r.stream = nil
	}
	r.set, r.status, r.hdrFlags, r.head, r.body = false, 0, 0, r.head[:0], r.body[:0]
	if r.ctype != "" {
		r.ctype = ""
	}
	r.live, r.sized, r.length = false, false, 0
	if r.upgrade != nil {
		r.upgrade = nil
	}
	if r.dropped != "" {
		r.dropped = ""
	}
}

func (r *Response) start(status int) *Response {
	if r.set || len(r.head) != 0 || len(r.body) != 0 {
		r.reset()
	}
	r.set, r.status = true, status
	r.head = appendStatusLine(r.head, status)
	return r
}

// Respond begins the response with status, discarding any earlier call's headers and body.
func (ex *Exchange) Respond(status int) *Response { return ex.c.sc.resp.start(status) }

// SetJSON appends the static Content-Type: application/json header line directly, skipping
// per-request token validation and CR/LF scanning on the hot JSON response path.
func (r *Response) SetJSON() {
	r.ctype = "application/json"
	r.head = append(r.head, "Content-Type: application/json\r\n"...)
}

// Header appends a header line. A CR, LF or NUL in the value is replaced by a space, because a
// value that reached here from a client would otherwise split the response. A name that is not
// an HTTP token, or one that frames the response and so is the engine's alone (Content-Length,
// Transfer-Encoding, Connection, Date), is left out, and logged at Error when the answer is
// written: two framing lines are read differently by a client and a proxy.
func (r *Response) Header(name, value string) {
	if !headerName(name) {
		if r.dropped == "" {
			r.dropped = strconv.Quote(name)
		}
		return
	}
	r.line(name, value)
}

// headerName reports whether a header called name may be written by anyone but the engine.
func headerName(name string) bool {
	switch len(name) {
	case 4:
		if strings.EqualFold(name, "date") {
			return false
		}
	case 10:
		if strings.EqualFold(name, "connection") {
			return false
		}
	case 14:
		if strings.EqualFold(name, "content-length") {
			return false
		}
	case 17:
		if strings.EqualFold(name, "transfer-encoding") {
			return false
		}
	}
	return h1.IsToken(name)
}

// logDropped reports the header Header left out of the answer being written, if any.
func (c *conn) logDropped() {
	name := c.sc.resp.dropped
	if name == "" {
		return
	}
	c.sc.resp.dropped = ""
	req := &c.sc.req
	c.srv.o.Logger.Error("bites: a response header was left out: its name is not an HTTP token, or the engine writes it itself (Content-Length, Transfer-Encoding, Connection, Date); remove it or correct the name",
		"header", name, "method", string(req.Method), "path", string(req.Path))
}

// line appends a header line whose name is known to be good.
func (r *Response) line(name, value string) {
	if len(name) == 12 && strings.EqualFold(name, "content-type") {
		r.ctype = value
	} else {
		r.hdrFlags |= headerFlag(name, value)
	}
	r.head = appendClean(r.head, name)
	r.head = append(r.head, ':', ' ')
	r.head = appendClean(r.head, value)
	r.head = append(r.head, '\r', '\n')
}

func appendClean(b []byte, s string) []byte {
	// The usual header has nothing to replace: look first, eight bytes at a time, then copy it in
	// one append. Three IndexByte calls cost more than the whole scan on a header this short.
	if !mayNeedClean(s) {
		return append(b, s...)
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if (ch < 0x20 && ch != '\t') || ch == 0x7f {
			ch = ' '
		}
		b = append(b, ch)
	}
	return b
}

// mayNeedClean reports whether s may hold a control character (< 0x20 or 0x7f): false is certain,
// true means a byte below 0x20 (including tab) or 0x7f is present, and appendClean inspects each.
func mayNeedClean(s string) bool {
	const ones, high, del = 0x0101010101010101, 0x8080808080808080, 0x7f7f7f7f7f7f7f7f
	i := 0
	for ; i+8 <= len(s); i += 8 {
		x := uint64(s[i]) | uint64(s[i+1])<<8 | uint64(s[i+2])<<16 | uint64(s[i+3])<<24 |
			uint64(s[i+4])<<32 | uint64(s[i+5])<<40 | uint64(s[i+6])<<48 | uint64(s[i+7])<<56
		if (x-ones*0x20)&^x&high != 0 {
			return true
		}
		z := x ^ del
		if (z-ones)&^z&high != 0 {
			return true
		}
	}
	for ; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

// Body is where the body is appended (a JSON encoder appends to it). The slice belongs to the
// engine's pool: the framework must not keep it past the end of Serve.
func (r *Response) Body() *[]byte { return &r.body }

// Reserve makes room for n more body bytes at once, from the engine's pools of large buffers
// (bigbuf.go), so an answer the framework expects to be large is not grown by doubling from the
// scratch's buffer, copying and leaving garbage at each step. It does nothing when the room is
// there. The bytes already in the body are kept.
func (r *Response) Reserve(n int) {
	need := len(r.body) + n
	if need <= cap(r.body) {
		return
	}
	nb := append(takeBig(need), r.body...)
	if cap(r.body) <= maxPooled && r.spare == nil {
		r.spare = r.body[:0]
	} else {
		putBig(r.body)
	}
	r.body = nb
}

// Status is the status of the response so far, or 0 when none has been begun.
func (r *Response) Status() int {
	if !r.set {
		return 0
	}
	return r.status
}

// BodyLen is the number of body bytes written so far.
func (r *Response) BodyLen() int { return len(r.body) }

// SetStatus changes the status line of a response already begun, keeping its headers and body.
func (r *Response) SetStatus(status int) {
	if !r.set || r.status == status {
		return
	}
	i := bytes.Index(r.head, []byte("\r\n"))
	if i < 0 {
		return
	}
	var tmp [64]byte
	line := appendStatusLine(tmp[:0], status)
	r.head = slices.Replace(r.head, 0, i+2, line...)
	r.status = status
}

// ContentType is the value of the Content-Type the response was given, or "" when it has none.
// It is the string the framework passed to Header, never a view of the pooled head.
func (r *Response) ContentType() string { return r.ctype }
