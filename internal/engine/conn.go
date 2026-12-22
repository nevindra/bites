package engine

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net"
	"os"
	"reflect"
	"runtime/debug"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"github.com/nevindra/bites/internal/h1"
	"github.com/nevindra/bites/internal/reqctx"
	"github.com/nevindra/bites/internal/wire"
)

// Connection states, for Shutdown to tell an idle connection from a busy one (ADR 0029).
const (
	stActive  int32 = iota
	stIdle          // blocked on the one-byte read, holding no buffer
	stClosing       // claimed by Shutdown, which is closing it
	// stWS is a connection that has become a WebSocket: neither idle nor a request in flight.
	// Shutdown sends it a Close 1001 (ADR 0029).
	stWS
	// stLive is a connection whose request is a live stream (SSE, or a Stream declared Live)
	// running its function. Shutdown cancels the request's context with ErrServerClosed. It is
	// stored when such a stream starts and put back to stActive when its function returns, so a
	// plain request, and a plain Stream, never touch it (ADR 0029).
	stLive
)

// watch modes, chosen when a request first arms.
const (
	modeNone = iota
	modeEpoll
	modeMem
	modeReader
	modeHeld // armed while a body is being read: the reader goroutine waits for the body to end (holdBody)
)

// scratch is everything the engine pools: what a request needs while it is read and answered,
// and which no handler can hold (ADR 0008).
// watchState is the arming state of one connection; mu guards it. onHangup takes no lock (the
// watcher calls it under its own).
type watchState struct {
	mu         sync.Mutex
	mode       int
	armed      bool
	registered bool
	handle     reqctx.WatchHandle
	raw        syscall.RawConn
	hangup     func()
	stop       chan struct{} // memconn helper
	fbDone     chan struct{} // reader goroutine
	fbStop     atomic.Bool
	pendBuf    [1]byte
}

type scratch struct {
	buf    []byte // read buffer; the head and any pipelined bytes live here
	r0, r1 int    // unconsumed bytes of buf are buf[r0:r1]
	aux    []byte // chunked input and body draining; made on first use
	req    h1.Request
	resp   Response
	ex     Exchange     // the request in flight; in scratch so idle connections carry none of it
	sw     StreamWriter // reused only by framework-owned sized streams (File) that never expose it to user code
	mp     *Multipart   // the upload being read, set by OpenMultipart; in the pooled scratch so an idle connection carries nothing for it (ADR 0044)
	slab   wire.Slab    // the header a WebSocket message is decoded with; cleared after each message (ADR 0046)
	// wdl is the write deadline the connection's goroutine last set while it held this scratch,
	// in monotonic nanoseconds since Server.epoch, or 0 for none: write re-arms it only when less
	// than half of WriteTimeout is left, and it is cleared when the scratch leaves the connection
	// (dropScratch).
	wdl int64
	// rdl is the read deadline await last armed for a hot wait while the connection held this
	// scratch, in monotonic nanoseconds since Server.epoch, or 0 when another read since set its
	// own (setReadDeadline): a hot wait re-arms only when less than half of moveAfter is left.
	rdl  int64
	iov  [2][]byte   // the head and body of a large answer, for one writev (write)
	bufs net.Buffers // iov while it is written
	// auxRest is the pipelined bytes left in aux after a chunked body, moved to buf by recycle.
	auxRest []byte
	// io is the raw read and write of a bare TCP socket (rawio_linux.go), and welapsed the
	// monotonic clock reading of the answer write wrote without waiting (valid when hasWnow is
	// true), which the next wait takes as its start instead of reading the clock again (await).
	io       rawIO
	welapsed int64
	hasWnow  bool
	// wsSeen is true when a WebSocket's hot wait has read bytes since rdl was armed: a timeout
	// then is not a quiet moveAfter, and the wait arms again instead of parking (await).
	wsSeen bool
}

func newScratch() *scratch {
	sc := &scratch{buf: make([]byte, bufSize)}
	sc.io.init()
	return sc
}

// Owner-goroutine-only bits packed into conn.flags (idle wait state) and conn.rcFlags (set once
// on first answer) so conn stays in the 128-byte size class while keeping pad and rcFlags in
// their own bytes, separate from per-wait writes to flags.
const (
	flagWaiting uint8 = 1 << iota // an idle wait is in progress: its state and idleUntil are set (ADR 0005)
	flagMoved                     // the idle wait was handed to this goroutine after moveAfter
)

const (
	rcFlagTried uint8 = 1 << iota // c.rc was looked for by findRawConn
	rcFlagRawOK                   // c.rc may be used by rawIO (bare TCP, !noInline)
)

// conn is one connection: its goroutine's state and the reqctx.Watch. Pointer-bearing fields come
// first so GC stops scanning before the trailing scalar fields and idle/parked connections stay
// compact (Exchange lives in the pooled scratch; conn fits in 128 bytes).
type conn struct {
	srv        *Server
	nc         net.Conn
	prev, next *conn
	sc         *scratch
	// rc is the socket's RawConn, shared between rawIO (only when flagRawOK is set, bare TCP
	// without PROXY or TLS) and parking (any TCP or Unix socket, including TLS and PROXY).
	rc  syscall.RawConn
	ws  atomic.Pointer[WS]         // set when the connection has become a WebSocket (ADR 0036); atomic for Shutdown/largest
	cur atomic.Pointer[reqctx.Ctx] // the request in flight, for onHangup and Shutdown
	// Disconnect-watch state, made on the first Arm so a connection whose handlers never look at
	// their context does not carry it (it is about 100 bytes of every idle connection).
	w  atomic.Pointer[watchState]
	ps *parkState // made the first time the connection parks

	// Non-pointer tail: never scanned by the GC.
	idleUntil int64 // when the idle wait in progress ends (monotonic ns since Server.epoch, 0 for none)
	state     atomic.Int32
	pk        atomic.Int32 // who owns the connection: a goroutine, or the poller while it is parked (park.go)
	// held is set while the request's body is read from the socket (holdBody): the reader-goroutine
	// fallback must not read then, or it takes a byte of the body.
	held    atomic.Bool
	parked  bool  // true when on shard.parked instead of shard.active (guarded by shard.mu)
	shard   uint8 // shard index in Server.shards
	one     [1]byte
	pending byte // the byte the reader goroutine took; used by the next request
	hasPend bool
	px      uint8 // the PROXY protocol: pxNone, pxDue or pxRead (proxy.go)
	flags   uint8 // owner-goroutine-only wait flags (flagWaiting, flagMoved)
	pad     uint8 // the padding a hot wait blocks under (waitHot): a tier, the goroutine's, so serve resets it
	rcFlags uint8 // set once on the first hot read/answer (rcFlagTried, rcFlagRawOK)
}

// What awaitRequest found.
const (
	waitServe      = iota // a request's first byte is in hand
	waitEnd               // the connection is over
	waitMove              // idle for moveAfter: the wait goes on on a fresh goroutine
	waitPark              // idle for moveAfter: the connection parks and its goroutine ends
	waitMsgTimeout        // a WebSocket message did not arrive whole in time (ADR 0046)
)

// serve runs the connection's requests on one goroutine until the connection has been idle for
// moveAfter, then parks it, ending the goroutine, or where it cannot park hands the rest of the
// wait to a fresh goroutine and returns (ADR 0005). Go never shrinks the stack a request grew while
// its goroutine is blocked in a read, so an idle connection would otherwise keep the 4 KiB or more
// its last request left; a busy one never pays for either.
func (c *conn) serve() {
	c.pad = 0 // a fresh goroutine, a fresh stack (waitHot)
	for {
		switch c.await() {
		case waitPark:
			if c.park() {
				return
			}
			continue // woken while it registered: read what woke it
		case waitMove:
			go c.serve()
			return
		case waitEnd:
			c.finish()
			return
		case waitMsgTimeout:
			c.ws.Load().messageTimedOut()
			continue
		}
		if c.px == pxDue {
			if !c.readProxy() {
				c.finish()
				return
			}
			continue // the first request is in the buffer already, or is awaited idle
		}
		if c.ws.Load() != nil {
			if !c.wsInput() {
				c.finish()
				return
			}
			continue
		}
		if !c.readHead() || !c.handle() {
			c.finish()
			return
		}
		c.recycle()
	}
}

// errNotHTTP11 is a handshake that ended on a protocol the engine does not speak.
var errNotHTTP11 = errors.New("bites: the client negotiated a protocol other than http/1.1")

// handshake is the first thing a TLS connection's goroutine does, once per connection (ADR 0017):
// the handshake under HandshakeTimeout on the engine's clock, then the connection joins the
// ordinary serve loop. It reads no deadline or clock on the request path; the two deadline calls
// here are the connection's, not a request's. The connection counts against MaxConns from accept,
// and is stIdle meanwhile, so Shutdown closes a handshake in progress as it does an idle wait
// (it has no request to finish).
func (c *conn) handshake() {
	s := c.srv
	tc := c.nc.(*tls.Conn)
	c.state.Store(stIdle)
	tc.SetDeadline(s.now().Add(s.o.HandshakeTimeout))
	if c.px == pxDue && !c.readProxyTLS() {
		c.finish() // the PROXY header comes before the ClientHello, under the same deadline (ADR 0058)
		return
	}
	err := tc.Handshake()
	if err == nil {
		// Never speak HTTP/1 to a client that negotiated something else. NextProtos is forced to
		// http/1.1, so this holds only if a config path escaped that; it is cheap and final. A
		// tls-alpn-01 challenge is answered by the handshake itself: it ends here, quietly, and is
		// not a failed handshake (ADR 0017).
		switch p := tc.ConnectionState().NegotiatedProtocol; p {
		case "", "http/1.1":
		case ACMEProto:
			c.finish()
			return
		default:
			err = errNotHTTP11
		}
	}
	if err != nil {
		c.handshakeFailed(err)
		c.finish()
		return
	}
	tc.SetDeadline(time.Time{})
	if !c.state.CompareAndSwap(stIdle, stActive) {
		c.finish() // Shutdown claimed it while it handshook
		return
	}
	c.serve()
}

// warnEvery is the least time between two log lines of one kind that a client can cause.
const warnEvery = time.Minute

// handshakeFailed logs a handshake that did not complete (ADR 0017). A failure caused by a
// received client alert that rejects the certificate (bad_certificate, unsupported_certificate,
// certificate_revoked, certificate_expired, certificate_unknown, unknown_ca) is the one that
// points at the operator's certificate, so it is a Warn, at most one a minute on the engine's
// clock, the ones skipped counted into suppressed=N. Every other failure is internet noise (a
// port scan, plain HTTP, an old client, a GetCertificate error under autocert) and is a Debug
// line, built only when Debug is enabled: the remote address is not formatted otherwise.
func (c *conn) handshakeFailed(err error) {
	s := c.srv
	lg := s.o.Logger
	if clientRejectedCertificate(err) {
		now := s.now().UnixNano()
		last := s.hsWarnAt.Load()
		if last != 0 && now-last < int64(warnEvery) || !s.hsWarnAt.CompareAndSwap(last, now) {
			s.hsSuppressed.Add(1)
			return
		}
		lg.Warn("bites: a client rejected the TLS certificate (expired, wrong name or untrusted?)",
			"err", err, "remote", c.nc.RemoteAddr().String(), "suppressed", s.hsSuppressed.Swap(0))
		return
	}
	if lg.Enabled(context.Background(), slog.LevelDebug) {
		lg.Debug("bites: TLS handshake failed", "err", err, "remote", c.nc.RemoteAddr().String())
	}
}

// clientRejectedCertificate reports whether err carries a received TLS alert that rejects the
// server's certificate. crypto/tls reports a received alert as a *net.OpError with Op "remote
// error" whose Err is its unexported alert type, a uint8 (only the QUIC path wraps the exported
// tls.AlertError, which is accepted too), so the number is read with reflect: no string is
// matched, and nothing is allocated, because this runs on every failed handshake. The chain is
// walked by hand because errors.As would make its target escape.
func clientRejectedCertificate(err error) bool {
	for ; err != nil; err = errors.Unwrap(err) {
		var code uint8
		switch e := err.(type) {
		case tls.AlertError:
			code = uint8(e)
		case *net.OpError:
			if e.Op != "remote error" {
				continue
			}
			v := reflect.ValueOf(e.Err)
			if v.Kind() != reflect.Uint8 {
				return false
			}
			code = uint8(v.Uint())
		default:
			continue
		}
		switch code {
		case 42, 43, 44, 45, 46, 48: // bad_certificate .. unknown_ca, RFC 8446 section 6.2
			return true
		}
		return false
	}
	return false
}

// raw is the connection under TLS and under the PROXY protocol's wrapper, or c.nc itself for a
// plain one. The disconnect watcher, parking and the linger close reach the kernel's socket
// through it; everything that moves bytes uses c.nc.
func (c *conn) raw() net.Conn {
	nc := c.nc
	if tc, ok := nc.(*tls.Conn); ok {
		nc = tc.NetConn()
	}
	if pc, ok := nc.(*proxyConn); ok {
		return pc.Conn
	}
	return nc
}

func (c *conn) finish() {
	if w := c.ws.Load(); w != nil {
		w.end()
	}
	if c.sc != nil {
		c.srv.putScratch(c.sc)
		c.sc = nil
	}
	c.cur.Store(nil)
	c.disarm()
	c.closeWatch()
	c.unpark()
	c.nc.Close()
	c.srv.remove(c)
	<-c.srv.sem
}

func (s *Server) getScratch() *scratch { return s.pool.Get().(*scratch) }

func (s *Server) putScratch(sc *scratch) {
	if cap(sc.buf) != bufSize {
		sc.buf = make([]byte, bufSize)
	}
	s.trimResponse(sc)
	clear(sc.req.Headers)
	sc.req = h1.Request{Headers: sc.req.Headers[:0]}
	sc.ex = Exchange{}
	sc.slab = wire.Slab{}
	sc.r0, sc.r1 = 0, 0
	sc.auxRest = nil
	sc.hasWnow = false
	sc.wsSeen = false
	sc.wdl, sc.rdl = 0, 0
	s.pool.Put(sc)
}

// cleanScratch readies a scratch for another WebSocket read while kept by its connection.
func (s *Server) cleanScratch(sc *scratch) {
	if cap(sc.buf) > wsHotBuf {
		sc.buf = make([]byte, bufSize) // a head that grew past MaxHead's buffer is not kept
	}
	s.trimResponse(sc)
	sc.slab = wire.Slab{}
	sc.auxRest = nil
	sc.hasWnow = false
	sc.wsSeen = false
}

// trimResponse returns oversized response buffers without touching sc.buf, sc.ex, sc.req, or
// sc.hasWnow, so pipelined bytes and the write timestamp survive into the next await and ParseHead
// / Exchange.begin overwrite per-request fields without an extra wbZero pass.
func (s *Server) trimResponse(sc *scratch) {
	if cap(sc.resp.head) > maxPooled {
		sc.resp.head = nil
	}
	if cap(sc.resp.body) > maxPooled {
		putBig(sc.resp.body)
		sc.resp.body = sc.resp.spare
	}
	if sc.resp.spare != nil {
		sc.resp.spare = nil
	}
}

// dropScratch gives the connection's scratch back when it goes quiet, clearing the write deadline
// write left armed (an armed deadline is a runtime timer an idle socket would carry) and the last
// request's context, which handle leaves in cur for a busy connection's next request to replace:
// an idle connection keeps neither.
func (c *conn) dropScratch() {
	if c.sc.wdl != 0 {
		c.nc.SetWriteDeadline(time.Time{})
	}
	c.srv.putScratch(c.sc)
	c.sc = nil
	c.cur.Store(nil)
}

// waitStartNs is when a wait begins in monotonic nanoseconds since Server.epoch: the reading of
// the answer just written when write took it without waiting (scratch.hasWnow), or else the clock.
// A busy TCP connection reads the clock once a request instead of twice.
func (c *conn) waitStartNs() int64 {
	if sc := c.sc; sc != nil && sc.hasWnow {
		sc.hasWnow = false
		return sc.welapsed
	}
	return c.srv.elapsedNs()
}

// findRawConn looks for rc once, at the first hot read or answer: the PROXY protocol header and
// TLS are behind by then.
func (c *conn) findRawConn() {
	if c.rcFlags&rcFlagTried == 0 {
		c.rcFlags |= rcFlagTried
		if !c.srv.noInline {
			if rc := rawConnOf(c.nc); rc != nil {
				c.rc = rc
				c.rcFlags |= rcFlagRawOK
			}
		}
	}
}

// readHot is the read of a hot wait: raw on a bare TCP socket (rawio_linux.go), else the
// net.Conn's.
func (c *conn) readHot(b []byte) (int, error) {
	c.findRawConn()
	if c.rcFlags&rcFlagRawOK == 0 {
		return c.nc.Read(b)
	}
	o := &c.sc.io
	o.b, o.n, o.err = b, 0, nil
	err := c.rc.Read(o.readFn)
	o.b = nil
	if err == nil {
		err = o.err
	}
	return o.n, err
}

// The collector halves the stack of a goroutine that uses less than a quarter of it (the runtime's
// shrinkstack), and a goroutine blocked in a hot wait's read uses about 1.7 KiB counting the
// runtime's guard. A connection whose requests grew its stack to 8 KiB or more (a typed route
// does, three middleware take it to 16) had it halved at every cycle, about a hundred a second
// under load, and the next request grew it back with a copy: 21% of a typed route's p99, 26%
// behind three middleware (docs/research/stack-shrink/ at 4d6702c). So a hot wait blocks under a frame of
// padding sized to keep it above that quarter, nothing at first: a wait that finds the stack
// moved under it (shrunk, since a blocked goroutine does not grow) takes the next tier, 1 KiB
// for a stack of 8 KiB, 3 KiB for 16, 7 KiB for 32. A larger stack is still halved. The tier
// only rises once the stack is large enough to be shrunk at the tier below, so the padding
// never grows the stack itself, and serve resets it, since each goroutine starts on a fresh
// stack. The padding costs no memory a connection would otherwise give back: a hot wait lasts
// at most moveAfter, then the connection parks or moves and its goroutine ends with its stack
// (ADR 0005); and it is not zeroed, so a wait costs one comparison of stack addresses.
const maxPad = 3

func (c *conn) waitHot(b []byte) (n int, err error) {
	at := stackAt()
	switch c.pad {
	case 0:
		n, err = c.readHot(b)
	case 1:
		n, err = c.readHotPad1(b)
	case 2:
		n, err = c.readHotPad3(b)
	default:
		n, err = c.readHotPad7(b)
	}
	if c.pad < maxPad && stackAt() != at {
		c.pad++
	}
	return n, err
}

// stackAt is an address in its own frame: called twice from one frame, it differs only when the
// goroutine's stack was copied in between.
//
//go:noinline
func stackAt() uintptr {
	var b byte
	return uintptr(unsafe.Pointer(&b))
}

// padNever is never set: the padding of readHotPad* is declared under it so that the frame holds
// the room and nothing zeroes it.
var padNever bool

//go:noinline
func padKeep(p []byte) { _ = p }

//go:noinline
func (c *conn) readHotPad1(b []byte) (int, error) {
	if padNever {
		var p [1 << 10]byte
		padKeep(p[:])
	}
	return c.readHot(b)
}

//go:noinline
func (c *conn) readHotPad3(b []byte) (int, error) {
	if padNever {
		var p [3 << 10]byte
		padKeep(p[:])
	}
	return c.readHot(b)
}

//go:noinline
func (c *conn) readHotPad7(b []byte) (int, error) {
	if padNever {
		var p [7 << 10]byte
		padKeep(p[:])
	}
	return c.readHot(b)
}

// writeAnswer writes all of b, raw on a bare TCP socket (rawio_linux.go), else through the
// net.Conn. waited is true when the write had to wait for room in the kernel's buffer, and
// whenever it went through the net.Conn, which does not say.
func (c *conn) writeAnswer(b []byte) (waited bool, err error) {
	c.findRawConn()
	if c.rcFlags&rcFlagRawOK == 0 {
		_, err = c.nc.Write(b)
		return true, err
	}
	o := &c.sc.io
	o.b, o.n, o.err, o.waited = b, 0, nil, false
	err = c.rc.Write(o.writeFn)
	o.b = nil
	if err == nil {
		err = o.err
	}
	return o.waited, err
}

// setReadDeadline sets the socket's read deadline from the connection's goroutine for any read
// but a hot wait's, and forgets the one a hot wait armed, so the next hot wait arms its own.
func (c *conn) setReadDeadline(t time.Time) {
	c.nc.SetReadDeadline(t)
	if c.sc != nil {
		c.sc.rdl = 0
	}
}

// setWriteDeadline sets the socket's write deadline from the connection's goroutine and records
// it in the scratch, so write knows what is armed. A zero t clears it.
func (c *conn) setWriteDeadline(t time.Time) {
	c.nc.SetWriteDeadline(t)
	if c.sc != nil {
		if t.IsZero() {
			c.sc.wdl = 0
		} else {
			c.sc.wdl = nonZeroNs(int64(t.Sub(c.srv.epoch)))
		}
	}
}

// setWriteDeadlineNs arms the write deadline at monotonic ns since Server.epoch without calling time.Now.
func (c *conn) setWriteDeadlineNs(ns int64) {
	c.nc.SetWriteDeadline(c.srv.at(ns))
	if c.sc != nil {
		c.sc.wdl = nonZeroNs(ns)
	}
}

// await is the one place a connection waits for its next bytes, plain, TLS or WebSocket
// (ADR 0005), and the one place it decides to park (park.go). For TLS the read below is on the
// *tls.Conn, which reads a whole record from the kernel and hands back one byte, so bytes the
// client sent can sit decrypted inside crypto/tls while the kernel's socket shows nothing
// readable. A TLS connection is parked only after this read timed out with no byte, which
// tls.Conn.Read does only when it holds no decrypted byte and no whole record (park.go, "TLS").
//
// A WebSocket waits the same way, holding no buffer, and differs in three things: the wait has
// no idle timeout (the heartbeat on the wheel judges a dead peer, ADR 0039), only the deadline of
// a message that did not arrive whole (ADR 0046); it is not stIdle, so Shutdown does not close
// it as an idle connection; and what follows the first byte is the frame reader, not the head
// parser.
//
// await blocks until a request's first byte is in hand, either already buffered (pipelining),
// stashed by the reader goroutine, or arriving on the one-byte idle read. The idle read first
// waits only moveAfter; a connection still idle then returns waitPark when it can park, or
// waitMove, staying stIdle so Shutdown can claim it. A parked connection's idle timeout is on the
// wheel; a moved one's next goroutine waits out the rest of IdleTimeout. A connection woken from
// parking comes back here with its wait still in progress (waiting), and reads for at most
// moveAfter again before it parks again: what woke it is usually already there.
func (c *conn) await() int {
	s := c.srv
	w := c.ws.Load()
	if c.hasPend {
		if c.sc == nil {
			c.sc = s.getScratch()
			c.sc.r0, c.sc.r1 = 0, 0
		}
		if c.sc.r1 == len(c.sc.buf) {
			c.growBuf()
		}
		c.sc.buf[c.sc.r1] = c.pending
		c.sc.r1++
		c.hasPend = false
		return waitServe
	}
	if c.sc != nil && c.sc.r1 > c.sc.r0 {
		return waitServe
	}
	untilNs := c.idleUntil
	hot := false
	if c.flags&(flagMoved|flagWaiting) == 0 && w != nil && c.sc != nil && c.sc.rdl != 0 && w.msgDue == 0 {
		// A busy WebSocket between messages: the hot wait keeps the deadline the last one armed
		// and reads no clock. A timeout with bytes read since it was armed (wsSeen) is not a
		// quiet moveAfter, and the wait arms again (below), so a quiet socket parks after between
		// one and two moveAfter, and a busy one reads the clock once a moveAfter, not a message.
		c.idleUntil = 0
		c.flags |= flagWaiting
		hot = true
		untilNs = c.sc.rdl
	} else if c.flags&flagMoved == 0 {
		nowNs := c.waitStartNs()
		if c.flags&flagWaiting == 0 {
			if w == nil {
				if s.shutting.Load() {
					return waitEnd
				}
				c.state.Store(stIdle)
				if s.shutting.Load() && c.state.CompareAndSwap(stIdle, stClosing) {
					return waitEnd
				}
				c.idleUntil = nonZeroNs(nowNs + int64(s.o.IdleTimeout))
			} else {
				c.idleUntil = w.msgDue // zero: no deadline, the heartbeat watches
			}
			c.flags |= flagWaiting
			// A wait that begins with the last request's scratch still held is hot: until it moves
			// it reads straight into the scratch, one read for the next request instead of a byte
			// and then the rest. It holds the scratch only for the moveAfter it already holds a
			// goroutine and its stack for; parked or moved, it holds nothing (ADR 0005).
			hot = c.sc != nil
		}
		untilNs = nonZeroNs(nowNs + int64(moveAfter))
		if c.idleUntil != 0 && c.idleUntil < untilNs {
			untilNs = c.idleUntil
		}
		if hot {
			// The deadline the last hot wait armed is kept while at least half of moveAfter is
			// left of it and it falls before until: a busy connection changes its read deadline
			// every moveAfter/2 instead of on each request. The wait ends a little earlier than
			// moveAfter, which only moves or parks it sooner; it never ends past idleUntil.
			if d := c.sc.rdl; d != 0 && d <= untilNs && d-nowNs >= int64(moveAfter/2) {
				untilNs = d
			} else {
				c.nc.SetReadDeadline(s.at(untilNs))
				c.sc.rdl = untilNs
				c.sc.wsSeen = false
			}
		} else {
			c.setReadDeadline(s.at(untilNs))
		}
	} else {
		if untilNs != 0 {
			c.setReadDeadline(s.at(untilNs))
		} else {
			c.setReadDeadline(time.Time{})
		}
	}
	var n int
	var err error
	if hot {
		n, err = c.waitHot(c.sc.buf)
		if n == 0 && w != nil && c.sc.wsSeen && errors.Is(err, os.ErrDeadlineExceeded) {
			c.sc.rdl, c.sc.wsSeen = 0, false
			c.flags &^= flagWaiting
			return c.await() // not quiet: arm from the clock and wait again
		}
		if n == 0 {
			c.dropScratch()
		} else if w != nil {
			c.sc.wsSeen = true
		}
	} else {
		n, err = c.nc.Read(c.one[:])
	}
	if n == 0 && c.flags&flagMoved == 0 && errors.Is(err, os.ErrDeadlineExceeded) && (c.idleUntil == 0 || untilNs < c.idleUntil) {
		if c.parkable() {
			return waitPark
		}
		c.flags |= flagMoved
		return waitMove
	}
	c.flags &^= flagMoved | flagWaiting
	if w == nil && !c.state.CompareAndSwap(stIdle, stActive) {
		return waitEnd // Shutdown claimed it
	}
	if n == 0 {
		if w != nil {
			if errors.Is(err, os.ErrDeadlineExceeded) && c.idleUntil != 0 {
				return waitMsgTimeout
			}
			w.readErr = err
		}
		return waitEnd
	}
	if hot {
		c.sc.r0, c.sc.r1 = 0, n
		if w != nil && n == len(c.sc.buf) && n < wsHotBuf {
			// A WebSocket whose messages fill the buffer reads them in pieces, each piece a read
			// and the message an assembly: the buffer doubles, up to wsHotBuf, for the next one.
			// It stays while the socket is hot and goes back to bufSize with the scratch.
			nb := make([]byte, min(2*n, wsHotBuf))
			copy(nb, c.sc.buf[:n])
			c.sc.buf = nb
		}
		return waitServe
	}
	c.sc = s.getScratch()
	c.sc.buf[0] = c.one[0]
	c.sc.r0, c.sc.r1 = 0, 1
	return waitServe
}

func (c *conn) growBuf() {
	sc := c.sc
	n := min(len(sc.buf)*2, max(c.srv.o.Limits.MaxHead, len(sc.buf)+1))
	nb := make([]byte, n)
	copy(nb, sc.buf[:sc.r1])
	sc.buf = nb
}

// readHead reads and parses one head into c.sc.req. It reports false when the connection is
// over: closed silently on a timeout or a short read, or after answering a refusal.
func (c *conn) readHead() bool {
	s := c.srv
	sc := c.sc
	// HeadTimeout is armed only when the head did not come whole with the first read. Otherwise
	// the wait's deadline is left as it is: every read after the head (a body, a drain, the
	// reader-goroutine watch, the next wait) arms or clears its own.
	armed := false
	for {
		n, err := h1.ParseHead(sc.buf[:sc.r1], &sc.req, s.o.Limits)
		switch {
		case err == nil:
			sc.ex.begin(c, n)
			sc.r0 = n
			if armed {
				c.setReadDeadline(time.Time{}) // body reads and draining set their own
			}
			return true
		case err == h1.ErrNeedMore:
			if !armed {
				c.setReadDeadline(s.now().Add(s.o.HeadTimeout))
				armed = true
			}
			if sc.r1 == len(sc.buf) {
				if len(sc.buf) >= s.o.Limits.MaxHead {
					c.refuse(431, c.headTooLarge())
					return false
				}
				c.growBuf()
				sc = c.sc
			}
			m, rerr := c.nc.Read(sc.buf[sc.r1:])
			sc.r1 += m
			if rerr != nil && m == 0 {
				return false // timeout, EOF or reset: ADR 0024 says closed, not answered
			}
		default:
			status, detail := 400, ""
			var he *h1.Error
			if errors.As(err, &he) {
				status, detail = he.Status, c.headDetail(he)
			}
			c.refuse(status, detail)
			return false
		}
	}
}

// refuse answers a refused request, says so in the log and ends the connection (ADR 0045).
// detail is the framework's own text: nothing the client sent goes into the answer or the log.
func (c *conn) refuse(status int, detail string) {
	s := c.srv
	gate := &s.headGate
	if status == 431 {
		gate = &s.headLimitGate // over a limit is the operator's to fix: malformed heads do not hide it
	}
	if skipped, ok := gate.allow(s.now()); ok {
		s.o.Logger.Warn("bites: refused a request head", "status", status, "reason", detail,
			"remote", c.nc.RemoteAddr().String(), "suppressed", skipped)
	}
	r := c.sc.resp.start(status)
	r.Header("Content-Type", "application/problem+json")
	r.body = appendProblem(r.body, status, detail, "")
	c.write(false)
	c.lingerClose()
}

// headDetail is what a refused head's answer says: the parser's reason, and for a head over a
// limit the limit it is over.
func (c *conn) headDetail(he *h1.Error) string {
	switch {
	case he.Status != 431:
		return he.Reason
	case he.Reason == "too many header fields":
		return he.Reason + ": this server reads at most " + strconv.Itoa(c.srv.o.Limits.MaxFields) + " (Limits.MaxFields)"
	}
	return c.headTooLarge()
}

func (c *conn) headTooLarge() string {
	return "request head too large: this server reads at most " + strconv.Itoa(c.srv.o.Limits.MaxHead) + " bytes of request line and headers (Limits.MaxHead)"
}

// goexit is what the log says of a handler, or a stream function, that ended its goroutine.
const goexit = "(runtime.Goexit; t.Fatal in a handler?)"

// exited ends a connection whose goroutine user code is ending with runtime.Goexit. The frames
// above are unwinding, so nothing after the call into user code runs: this is what ends the
// request and gives back the connection's socket and its place under MaxConns.
func (c *conn) exited(what string, streamed bool) {
	s := c.srv
	ex := &c.sc.ex
	req := &c.sc.req
	if skipped, ok := s.goexitGate.allow(s.now()); ok {
		s.o.Logger.Error(what+" "+goexit, "method", string(req.Method), "target", string(req.Target),
			"remote", c.nc.RemoteAddr().String(), "suppressed", skipped)
	}
	ex.closeAfter = true // the connection ends: a body still arriving is not drained
	ex.finishUpload()
	if w := ex.ws; w != nil {
		ex.ws, c.sc.resp.upgrade = nil, nil
		w.Abort()
	}
	c.sc.resp.dropStream()
	ex.ctx.Finish()
	c.disarm()
	c.ended(Ended{Status: c.sc.resp.Status(), Streamed: streamed, Abandoned: true})
	ex.ctx = nil
	c.finish()
}

// call runs the handler with the engine's recovery around it (ADR 0028).
func (c *conn) call(f *fault) (panicked bool) {
	returned := false
	defer func() {
		v := recover()
		if v == nil && !returned {
			c.exited("the handler ended its goroutine", false)
		}
		if v != nil {
			panicked = true
			st := debug.Stack()
			f.val, f.stack = v, st
			req := &c.sc.req
			c.srv.o.Logger.Error("panic serving request", "panic", v, "stack", string(st),
				"method", string(req.Method), "target", string(req.Target), "remote", c.nc.RemoteAddr().String())
		}
	}()
	c.srv.h.Serve(&c.sc.ex)
	returned = true
	return false
}

// handle serves the request whose head was just read, and reports whether the connection
// continues.
func (c *conn) handle() bool {
	s := c.srv
	sc := c.sc
	ex := &sc.ex
	req := &sc.req

	// The slab holds the head's copies, and the body too only when all of it is already in the
	// read buffer: then it is one allocation and costs no more than what the client has sent. A
	// body still to arrive is not reserved on the strength of a header (ADR 0044): ReadBody
	// grows a region of its own as bytes come, so a client that declares 1 MiB and sends nothing
	// holds nothing, and a route that never reads the body reserves nothing for it.
	size := ex.headLen
	if cl := req.ContentLength; cl > 0 && cl <= DefaultBodyLimit && int64(sc.r1-sc.r0) >= cl {
		size += int(cl)
	}
	ex.slabSize, ex.slabReady = size, false
	sc.hasWnow = false // only this request's answer may start the next wait (waitStartNs)
	ctx := reqctx.New(context.Background(), c)
	ex.ctx = ctx
	c.cur.Store(ctx)

	var f fault
	panicked := c.call(&f)
	ex.finishUpload()

	// A stream's function runs now, after every middleware has decorated the head, and the
	// request's context stays live until it returns.
	streamed := streamFallback
	isStream := !panicked && sc.resp.set && sc.resp.stream != nil
	if isStream {
		streamed, panicked = c.runStream(&f)
	} else {
		sc.resp.dropStream() // a panic after the terminal step: the function will never run
	}

	ctx.Finish()
	gone := ctx.Cause() == reqctx.ErrClientGone
	// cur keeps the finished context until the next request replaces it, one atomic store a
	// request instead of two: a finished context cannot be armed and cancelling it again does
	// nothing, so onHangup and Shutdown are not misled. A connection that goes quiet, upgrades or
	// ends clears it (dropScratch, upgraded below, finish), so an idle one pins none of its text.
	c.disarm()
	ex.ctx = nil
	ex.slab, ex.slabReady = wire.Slab{}, false // drop the buffer: an idle connection must not pin a request's text

	// An upgrade (ADR 0036): the route accepted the handshake and its handler returned an Inbox.
	// A middleware may have changed the status since, and then the answer is that status.
	if w := ex.ws; w != nil {
		ex.ws = nil
		c.cur.Store(nil)
		sc.hasWnow = false
		if !panicked && sc.resp.set && sc.resp.upgrade == w && sc.resp.status == 101 {
			ok := c.upgraded(w)
			// An Observer is told at the 101 (ADR 0051): the socket's life is not the request's.
			return c.ended(Ended{Status: 101, Upgraded: true, Abandoned: !ok}) && ok
		}
		w.Abort()
		sc.resp.upgrade = nil
	}

	r := &sc.resp
	if streamed == streamAbort {
		c.ended(Ended{Status: r.status, Streamed: true, Panicked: panicked, Err: f.err, Panic: f.val, Stack: f.stack, Abandoned: gone || ex.writeFailed})
		return false // bytes are out and no 500 can follow: closing is the only honest end
	}
	switch {
	case streamed == streamKeep || streamed == streamClose:
		// The response is on the wire already.
	case panicked || !r.set:
		if gone {
			// Nobody is waiting (ADR 0049): the engine's own 500 is not written, to a closed
			// socket or to one only half-closed, and the connection ends here. A panic was
			// already logged with its stack by call.
			ex.reqID = ""
			c.ended(Ended{Status: r.Status(), Streamed: isStream, Panicked: panicked, Err: f.err, Panic: f.val, Stack: f.stack, Abandoned: true})
			return false
		}
		r.start(500)
		r.Header("Content-Type", "application/problem+json")
		r.head = r.appendFault(r.head) // what the middleware left would have added on the way out
		r.hdrFlags |= r.faultFlags
		r.body = appendProblem(r.body, 500, "", ex.reqID)
	}

	ex.reqID = "" // the answer is built; an idle connection must not pin the id

	if streamed == streamKeep || streamed == streamClose {
		ok := c.ended(Ended{Status: r.status, Streamed: true, Abandoned: gone})
		if streamed == streamClose || !ok {
			c.lingerClose()
			return false
		}
		return true
	}

	keep := req.KeepAlive && !ex.closeAfter && !panicked && !s.shutting.Load() && !s.retiring.Load()
	drain := int64(0)
	if keep && ex.bodyState == bodyUnread {
		switch {
		case req.Chunked, req.Expect100 && !ex.sent100:
			keep = false // the rest of the body cannot be found, or was never invited
		default:
			rest := req.ContentLength - min(int64(sc.r1-sc.r0), req.ContentLength)
			if rest > s.o.MaxRefusedDrain {
				keep = false
			}
			drain = rest
		}
	}
	wrote := c.write(keep)
	if !c.ended(Ended{Status: r.status, Streamed: isStream, Panicked: panicked, Err: f.err, Panic: f.val, Stack: f.stack, Abandoned: gone || !wrote}) {
		keep = false
	}
	if !wrote {
		return false
	}
	if !keep {
		c.lingerClose()
		return false
	}
	if ex.bodyState == bodyUnread && !c.skipBody(drain) {
		return false
	}
	return true
}

// ended tells the request's Observers, through the framework's Ender, that the request has ended
// (ADR 0051), and reports whether the connection may carry on. It does nothing for a request
// nobody observes. A panic that escapes the Ender is recovered and logged here, and closes the
// connection: the answer is already out, and the engine cannot tell what state was left.
func (c *conn) ended(e Ended) (ok bool) {
	ex := &c.sc.ex
	en := ex.ender
	if en == nil {
		return true
	}
	if c.sc != nil {
		c.sc.hasWnow = false // an Observer's End runs for as long as it runs: the next wait reads the clock
	}
	ex.ender = nil
	e.Read, e.Written = ex.readN, ex.wrote
	if e.Abandoned {
		e.Written = 0
	}
	defer func() {
		if v := recover(); v != nil {
			ok = false
			req := &c.sc.req
			c.srv.o.Logger.Error("panic in an Observer's End", "panic", v, "stack", string(debug.Stack()),
				"method", string(req.Method), "target", string(req.Target), "remote", c.nc.RemoteAddr().String())
		}
	}()
	return en.End(ex, e)
}

// skipBody discards the rest of an unread Content-Length body so the next request starts at
// its head: what is buffered first, then up to MaxRefusedDrain more, briefly (ADR 0045).
func (c *conn) skipBody(rest int64) bool {
	sc := c.sc
	cl := sc.req.ContentLength
	sc.r0 += int(min(int64(sc.r1-sc.r0), cl))
	if rest > 0 && c.hasPend {
		// The reader-goroutine fallback took the byte after the buffer, which is the body's.
		c.hasPend = false
		rest--
	}
	if rest <= 0 {
		return true
	}
	sc.hasWnow = false // draining waits for the client: the next wait reads the clock
	if sc.aux == nil {
		sc.aux = make([]byte, bufSize)
	}
	c.setReadDeadline(c.srv.now().Add(drainTimeout))
	for rest > 0 {
		m, err := c.nc.Read(sc.aux[:min(int64(len(sc.aux)), rest)])
		rest -= int64(m)
		if err != nil && rest > 0 {
			return false
		}
	}
	return true
}

// recycle readies the connection for the next request: pipelined bytes move to the front of
// the buffer, which is kept; with none, the scratch is cleaned and kept for the next wait, which
// gives it back if the connection stays quiet (await, dropScratch).
func (c *conn) recycle() {
	sc := c.sc
	sc.ex.bodyState, sc.ex.sent100, sc.ex.closeAfter = bodyNone, false, false
	if sc.ex.body != nil {
		sc.ex.body = nil // would pin the request's slab while the connection idles
	}
	if len(sc.auxRest) > 0 && sc.r0 == sc.r1 {
		if len(sc.auxRest) > len(sc.buf) {
			sc.buf = make([]byte, len(sc.auxRest))
		}
		sc.r0, sc.r1 = 0, copy(sc.buf, sc.auxRest)
		sc.auxRest = nil
		sc.wsSeen = false
		c.srv.trimResponse(sc)
		return
	}
	if sc.auxRest != nil {
		sc.auxRest = nil
	}
	if sc.r1 > sc.r0 {
		sc.r1 = copy(sc.buf, sc.buf[sc.r0:sc.r1])
		sc.r0 = 0
		sc.wsSeen = false
		c.srv.trimResponse(sc)
		return
	}
	// Kept for the next wait, which reads into it for hotWait (await). Preserve sc.hasWnow so
	// waitStartNs reuses the write clock reading on bare TCP.
	if cap(sc.buf) > wsHotBuf {
		sc.buf = make([]byte, bufSize) // a head that grew past MaxHead's buffer is not kept
		clear(sc.req.Headers)
		sc.req = h1.Request{Headers: sc.req.Headers[:0]}
	}
	sc.wsSeen = false
	c.srv.trimResponse(sc)
	sc.r0, sc.r1 = 0, 0
}

// write builds the response once and writes it with one call (head and a small body in one
// buffer, a large body as a second buffer of the same writev).
func (c *conn) write(keep bool) bool {
	s := c.srv
	sc := c.sc
	r := &sc.resp
	req := &sc.req
	head := r.head
	payload := r.body
	if len(s.coders) > 0 {
		// ADR 0031, ADR 0061: the decision and the encoder are the engine's, made from the
		// finished response; the pooled buffer is given back once the bytes are written.
		var eb *encBuf
		head, eb = c.negotiate(head)
		if eb != nil {
			defer s.putEncBuf(eb)
			payload = eb.b
		}
	}
	elapsed := s.elapsedNs()
	c.logDropped()
	head = r.appendLate(head)
	head = append(head, s.dateLine(elapsed)...)
	hasBody := r.status >= 200 && r.status != 204 && r.status != 304
	if hasBody {
		head = append(head, "Content-Length: "...)
		head = strconv.AppendInt(head, int64(len(payload)), 10)
		head = append(head, '\r', '\n')
	}
	switch {
	case !keep:
		head = append(head, "Connection: close\r\n"...)
	case req.Minor == 0:
		head = append(head, "Connection: keep-alive\r\n"...)
	}
	head = append(head, '\r', '\n')
	var body []byte
	if hasBody && !bytes.Equal(req.Method, headMethod) {
		body = payload
	}
	// The write deadline stays armed between the requests of a busy connection and is moved only
	// when less than half of WriteTimeout is left, so a write has between half and all of it; it
	// is cleared when the connection goes quiet (dropScratch). Arming and clearing it on every
	// answer was two runtime-timer changes a request.
	if d := sc.wdl; d == 0 || d-elapsed < int64(s.o.WriteTimeout/2) {
		c.setWriteDeadlineNs(elapsed + int64(s.o.WriteTimeout))
	}
	var err error
	if len(body) <= 4<<10 {
		head = append(head, body...)
		var waited bool
		if waited, err = c.writeAnswer(head); !waited && err == nil {
			sc.welapsed, sc.hasWnow = elapsed, true // the next wait starts from it (waitStartNs)
		}
	} else {
		// The two-slice vector lives in the scratch: a local net.Buffers escapes through WriteTo's
		// pointer receiver, two allocations an answer. It is cleared after so it pins nothing.
		sc.iov[0], sc.iov[1] = head, body
		sc.bufs = sc.iov[:]
		_, err = sc.bufs.WriteTo(c.nc)
		sc.iov, sc.bufs = [2][]byte{}, nil
	}
	r.head = head[:0]
	if err != nil {
		sc.ex.writeFailed = true
		return false
	}
	sc.ex.wrote = int64(len(body))
	return true
}

func (s *Server) until(deadlineNs int64) time.Duration {
	return time.Duration(deadlineNs - s.elapsedNs())
}

var headMethod = []byte("HEAD")

// lingerClose ends a connection after an answer the client may not have finished sending
// for. Closing a socket with unread bytes in its receive buffer sends a reset that can destroy
// the response before the client reads it, so a TCP connection half-closes and discards for a
// moment first. An in-memory connection has no reset to fear.
func (c *conn) lingerClose() {
	limit := c.srv.o.MaxRefusedDrain
	until := c.srv.now().Add(lingerTime)
	if t, ok := c.nc.(*tls.Conn); ok {
		t.SetWriteDeadline(until) // bounded: a closed stream cleared the write deadline
		t.CloseWrite()            // close_notify: a clean end for the client, before the socket's half-close
	}
	// A TCP socket, and a Unix stream socket (ADR 0068): both half-close, and a Unix socket closed
	// with unread bytes resets its peer as TCP does. Each has its own loop so that the buffer stays
	// on the stack: a read through an interface would move it to the heap.
	switch sk := c.raw().(type) {
	case *net.TCPConn:
		sk.CloseWrite()
		sk.SetReadDeadline(until)
		var b [512]byte
		for total := int64(0); total < limit; {
			n, err := sk.Read(b[:min(int64(len(b)), limit-total)])
			total += int64(n)
			if err != nil {
				return
			}
		}
	case *net.UnixConn:
		sk.CloseWrite()
		sk.SetReadDeadline(until)
		var b [512]byte
		for total := int64(0); total < limit; {
			n, err := sk.Read(b[:min(int64(len(b)), limit-total)])
			total += int64(n)
			if err != nil {
				return
			}
		}
	}
}

// ---- reqctx.Watch ----

type peerCloser interface{ PeerClosed() <-chan struct{} }

// Arm is called the first time a handler looks at its context (ADR 0016).
func (c *conn) Arm(x *reqctx.Ctx) {
	w := c.w.Load()
	if w == nil {
		nw := new(watchState)
		if c.w.CompareAndSwap(nil, nw) {
			w = nw
		} else {
			w = c.w.Load()
		}
	}
	w.mu.Lock()
	if w.armed || c.cur.Load() != x {
		w.mu.Unlock()
		return
	}
	if w.registered {
		w.mode, w.armed = modeEpoll, true
		hung := w.handle.Arm(w.hangup)
		w.mu.Unlock()
		if hung {
			x.Cancel(reqctx.ErrClientGone)
		}
		return
	}
	raw := c.raw()
	if pc, ok := raw.(peerCloser); ok {
		stop := make(chan struct{})
		peer := pc.PeerClosed()
		w.mode, w.stop, w.armed = modeMem, stop, true
		w.mu.Unlock()
		go func() {
			select {
			case <-peer:
				x.Cancel(reqctx.ErrClientGone)
			case <-stop:
			}
		}()
		return
	}
	if sk, ok := socketOf(raw); ok && !c.srv.forceFallback {
		if ew := c.srv.getWatcher(); ew != nil {
			if w.raw == nil {
				if rc, err := sk.SyscallConn(); err == nil {
					w.raw = rc
				}
			}
			if w.raw != nil {
				if w.hangup == nil {
					w.hangup = c.onHangup
				}
				if h, err := ew.Register(w.raw); err == nil {
					w.handle, w.registered = h, true
					w.mode, w.armed = modeEpoll, true
					hung := w.handle.Arm(w.hangup)
					w.mu.Unlock()
					if hung {
						x.Cancel(reqctx.ErrClientGone)
					}
					return
				}
			}
		}
	}
	if c.held.Load() {
		// The body is being read from the socket: a reader goroutine would take its next byte.
		// The watch starts when the body is over, and until then the body's read sees the client
		// go (releaseBody).
		w.mode, w.armed = modeHeld, true
		w.mu.Unlock()
		return
	}
	c.armReader(w, x)
	w.mu.Unlock()
}

// holdBody is called before the request's body is read from the socket, by whichever goroutine
// reads it. Until releaseBody, the reader-goroutine fallback does not read: one already running is
// stopped, and the byte it took, the body's next, goes back to the read buffer. The epoll and
// in-memory watches read nothing, so they carry on.
func (c *conn) holdBody() {
	c.held.Store(true)
	w := c.w.Load()
	if w == nil {
		return // an Arm from now on sees held (both are sequentially consistent atomics)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.armed || w.mode != modeReader {
		return
	}
	w.fbStop.Store(true)
	c.setReadDeadline(time.Unix(1, 0)) // interrupts the blocked read; the body's read sets its own
	<-w.fbDone
	w.fbDone = nil
	w.mode = modeHeld
	if c.hasPend {
		if c.sc.r1 == len(c.sc.buf) {
			c.growBuf()
		}
		c.sc.buf[c.sc.r1] = c.pending
		c.sc.r1++
		c.hasPend = false
	}
}

// releaseBody ends holdBody once the body is over, whole or not. A watch asked for meanwhile
// starts now; gone says the body's read saw the client leave, which is then the context's
// cause, as the watch would have made it. It does nothing when the body was not held.
func (c *conn) releaseBody(gone bool) {
	if !c.held.Swap(false) {
		return
	}
	w := c.w.Load()
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.armed || w.mode != modeHeld {
		return
	}
	x := c.cur.Load()
	if x == nil {
		w.mode, w.armed = modeNone, false
		return
	}
	if gone {
		x.Cancel(reqctx.ErrClientGone)
		return // stays armed in modeHeld, so nothing reads: the client is gone
	}
	c.armReader(w, x)
}

// onHangup runs on the watcher goroutine, under its lock: it must not take the state mutex.
func (c *conn) onHangup() {
	if w := c.ws.Load(); w != nil {
		w.ctx.Cancel(reqctx.ErrClientGone) // while OnMessage runs (wswatch.go)
		return
	}
	if x := c.cur.Load(); x != nil {
		x.Cancel(reqctx.ErrClientGone)
	}
}

// armReader is the portable fallback: a goroutine reads one byte. A byte means the client
// pipelined its next request, which is kept for the next read and ends the watching (the
// kernel cannot tell us more without consuming it); an error means the client left.
func (c *conn) armReader(w *watchState, x *reqctx.Ctx) {
	c.nc.SetReadDeadline(time.Time{})
	done := make(chan struct{})
	w.mode, w.fbDone, w.armed = modeReader, done, true
	w.fbStop.Store(false)
	go func() {
		defer close(done)
		for {
			n, err := c.nc.Read(w.pendBuf[:])
			if n == 1 {
				c.pending, c.hasPend = w.pendBuf[0], true
				return
			}
			if err == nil || w.fbStop.Load() {
				return
			}
			// A deadline is not a client that left: one set for the connection's own reads (an
			// upload's drain, lockKick cutting short a goroutine left reading an upload) must not
			// cancel the context, nor end the watch. Only disarm stops it, with fbStop.
			if errors.Is(err, os.ErrDeadlineExceeded) {
				c.nc.SetReadDeadline(time.Time{})
				// disarm stores fbStop before it sets its deadline, so a stop that raced this
				// reset is seen here, or its deadline comes after the reset and ends the next read.
				if w.fbStop.Load() {
					return
				}
				continue
			}
			x.Cancel(reqctx.ErrClientGone)
			return
		}
	}()
}

// Disarm is called when the Ctx finishes; the engine also calls it, so it is idempotent.
func (c *conn) Disarm() { c.disarm() }

func (c *conn) disarm() {
	if c.held.Load() {
		c.held.Store(false) // the request is over, whatever its body read did
	}
	w := c.w.Load()
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.armed {
		return
	}
	w.armed = false
	switch w.mode {
	case modeEpoll:
		w.handle.Disarm()
	case modeMem:
		close(w.stop)
		w.stop = nil
	case modeReader:
		w.fbStop.Store(true)
		c.setReadDeadline(time.Unix(1, 0)) // interrupts the blocked read
		<-w.fbDone
		w.fbDone = nil
	case modeHeld:
		// nothing is reading
	}
	w.mode = modeNone
}

// closeWatch removes any persistent epoll registration when the connection closes.
func (c *conn) closeWatch() {
	w := c.w.Load()
	if w == nil {
		return
	}
	w.mu.Lock()
	if w.registered {
		w.handle.Close()
		w.registered = false
		w.handle = reqctx.WatchHandle{}
	}
	w.mu.Unlock()
}
