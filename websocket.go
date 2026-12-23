package bites

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"reflect"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
	"unsafe"

	"github.com/nevindra/bites/internal/engine"
	"github.com/nevindra/bites/internal/jsoncodec"
	"github.com/nevindra/bites/internal/openapi"
	"github.com/nevindra/bites/internal/realtimehook"
	"github.com/nevindra/bites/internal/reqctx"
	"github.com/nevindra/bites/internal/router"
	"github.com/nevindra/bites/internal/wire"
	"github.com/nevindra/bites/internal/ws"
)

// WebSockets (ADR 0035 to ADR 0040, ADR 0046, ADR 0047). A WebSocket route is registered like a
// typed route and its handshake is an HTTP request that goes through the same pipeline, so the
// Origin is checked first and then the middleware, the Providers and the Input run as for any
// GET, and the handler's error is the answer, all before the 101.

// ErrSocketClosed is what a Socket returns once its connection is closed or closing, and what a
// Socket kept after its connection ended always returns: a Socket is never reused for another
// connection (ADR 0047).
var ErrSocketClosed = engine.ErrWSClosed

// CloseError is an error OnMessage or OnMalformed returns to close the socket with a status of its
// own instead of 1011 (ADR 0047). It is found through wrapping with errors.As, as a StatusError is
// (ADR 0049). The status must be one a server may send (1000 to 1003, 1007 to 1014, 3000 to 4999)
// and the reason at most 123 bytes of UTF-8; one that is not cannot be caught before the error is
// returned, so the socket is then closed with 1011 and the mistake logged.
//
//	return &bites.CloseError{Status: 4001, Reason: "token expired"}
type CloseError struct {
	// Status is the close status sent to the client: 1000 to 1003, 1007 to 1014 or 3000 to 4999.
	Status uint16
	// Reason is the text sent to the client, at most 123 bytes of UTF-8.
	Reason string
}

// Error is the status and the reason the socket is closed with.
func (e *CloseError) Error() string {
	return "bites: close the socket with " + strconv.Itoa(int(e.Status)) + ": " + e.Reason
}

// closeError gives the engine the status of a CloseError anywhere in err's chain.
func closeError(err error) error {
	if err == nil {
		return nil
	}
	var ce *CloseError
	if errors.As(err, &ce) {
		return &engine.WSError{Code: ce.Status, Reason: ce.Reason, Checked: true}
	}
	return err
}

// ErrSendQueueFull is what Send returns when the message would overflow the socket's send queue
// (Limits.SendQueue), or the app's (Limits.SendBudget) while the sender holds the most or still
// does not fit after the one holding the most was closed; the sender is closed (ADR 0037). A send
// the budget refuses while another socket, or an event reader, holds the most closes that one and
// succeeds.
var ErrSendQueueFull = engine.ErrWSQueueFull

// ErrMalformedMessage is matched by errors.Is on the error an Inbox's OnMalformed receives.
var ErrMalformedMessage = errors.New("bites: malformed message")

// MalformedError is why a message did not decode into the route's message type: the located
// errors, in the message's wire names. A message that is JSON for the type but breaks a rule of
// its validate or pattern tags is malformed too, located the same way.
type MalformedError struct {
	// Errors are the located decoding errors, each at message.<field>.
	Errors []FieldError
}

// Error is ErrMalformedMessage's text and the first of Errors.
func (e *MalformedError) Error() string {
	if len(e.Errors) == 0 {
		return ErrMalformedMessage.Error()
	}
	return ErrMalformedMessage.Error() + ": " + e.Errors[0].Error()
}

func (e *MalformedError) Is(target error) bool { return target == ErrMalformedMessage }

// CloseInfo says how a WebSocket ended: the status and reason (the client's when it closed, the
// server's when the server did, 1006 for a connection that ended with no close handshake), whether
// the client started the close, the fixed Cause (ADR 0063), and the error that ended an abnormal
// one.
type CloseInfo struct {
	// Status is the close status: the client's when it closed, the server's when it did, 1006
	// when the connection ended with no close handshake.
	Status uint16
	// Cause is why it ended: CauseClient, CauseServer, CauseHandlerError, CauseQueueFull,
	// CausePongTimeout, CauseShutdown, CauseClientFault or CauseLost.
	Cause CloseCause
	// Reason is the text that came with the status.
	Reason string
	// Remote is true when the client started the close.
	Remote bool
	// Err is why a connection ended with no close handshake: the read or write error.
	Err error
}

// CloseCause says why a WebSocket ended (ADR 0063): it is CloseInfo.Cause, and what an Observer's
// SocketClosed is told. The set is fixed, so String, its one method, is safe as a metric label:
// "client", "server", "handler_error", "queue_full", "pong_timeout", "shutdown", "client_fault" or
// "lost". The zero value is not a cause.
type CloseCause = engine.WSCause

// The causes a WebSocket ends with. The first thing to start the close stands: a client close that
// arrives after the server's own is not the cause.
const (
	// CauseClient: the client started the close handshake.
	CauseClient = engine.WSCauseClient
	// CauseServer: the application closed it, with Socket.Close or a CloseError.
	CauseServer = engine.WSCauseServer
	// CauseHandlerError: OnMessage or OnMalformed returned an error or panicked (close status 1011).
	CauseHandlerError = engine.WSCauseHandlerError
	// CauseQueueFull: a send overflowed the socket's queue (Limits.SendQueue) or the app's send
	// budget (Limits.SendBudget), the case Send reports as ErrSendQueueFull, or the socket held the
	// most when the app's budget refused another frame. A reader too slow.
	CauseQueueFull = engine.WSCauseQueueFull
	// CausePongTimeout: the client missed Limits.MissedPongs pings in a row.
	CausePongTimeout = engine.WSCausePongTimeout
	// CauseShutdown: the server was shutting down (close status 1001).
	CauseShutdown = engine.WSCauseShutdown
	// CauseClientFault: the client broke the protocol or a limit on what it may send: a message
	// too large or unfinished, a binary frame to a text route, a malformed message with no
	// OnMalformed, a message to a socket that takes none.
	CauseClientFault = engine.WSCauseClientFault
	// CauseLost: the connection ended with no close handshake (status 1006).
	CauseLost = engine.WSCauseLost
)

// The close statuses of RFC 6455 that the framework itself sends, by name, for Socket.Close,
// CloseError, SocketOwners.Close and a comparison with CloseInfo.Status. Any other status a server
// may send (1000 to 1003, 1007 to 1014, 3000 to 4999) is written as its number.
const (
	// CloseNormal (1000): the purpose of the connection is fulfilled.
	CloseNormal uint16 = ws.CloseNormal
	// CloseUnauthorized (4401): the credential that opened the socket is no longer good: the User
	// signed out (session.Sessions.RevokeOwner sends it), was disabled, or the token expired (Socket.CloseAt
	// at the token's exp). A client does not reconnect with the same credential.
	CloseUnauthorized uint16 = 4401
	// CloseGoingAway (1001): the server is going away; Shutdown sends it to every socket.
	CloseGoingAway uint16 = ws.CloseGoingAway
	// CloseUnsupportedData (1003): the socket takes no message of this kind; sent for any message
	// to an Inbox with no OnMessage, and for a binary frame to a route whose message is not []byte.
	CloseUnsupportedData uint16 = ws.CloseUnsupported
	// CloseInvalidData (1007): a message did not decode and the Inbox has no OnMalformed, or a
	// text message is not valid UTF-8.
	CloseInvalidData uint16 = ws.CloseInvalidData
	// ClosePolicyViolation (1008): the client broke a rule of the server: a send queue it let
	// fill (Limits.SendQueue), missed pongs, a message not finished in time.
	ClosePolicyViolation uint16 = ws.ClosePolicy
	// CloseMessageTooBig (1009): a message over MaxMessage.
	CloseMessageTooBig uint16 = ws.CloseTooBig
	// CloseInternalError (1011): OnMessage or OnMalformed failed or panicked, or the broker ended a
	// topic's subscription for good.
	CloseInternalError uint16 = ws.CloseInternal
	// CloseServiceRestart (1012): reconnect; a SocketOwners sends it to every socket it holds when
	// its broker may have lost a sign-out.
	CloseServiceRestart uint16 = ws.CloseRestart
	// CloseTryAgainLater (1013): the server is over a budget of its own (Limits.SendBudget,
	// Limits.ReassemblyBudget); reconnect later.
	CloseTryAgainLater uint16 = ws.CloseTryAgain
)

// Inbox is what a WebSocket route's handler returns on upgrade: the functions the engine calls
// with the socket's messages and its close (ADR 0035, ADR 0047). The handler was given the Socket
// and the callbacks close over it, as they close over the Input, so a callback that answers or
// closes uses the handler's `s`; the engine passes nothing else. The engine owns the read loop;
// there is no Read for user code. Msg is the type a message from the client is decoded into; the
// type the server sends is the Socket's.
//
// A function that is nil is skipped, with two exceptions: a malformed message with no OnMalformed
// closes the socket with CloseInvalidData (1007), and any message to an Inbox with no OnMessage
// closes it with CloseUnsupportedData (1003) and the reason "this socket takes no messages". A
// socket the client only listens on returns SendOnly.
type Inbox[Msg any] struct {
	// OnMessage receives each message, decoded from JSON into Msg (a []byte Msg receives the
	// bytes of a text or binary frame, a Raw[T] keeps the exact bytes). It runs for one socket's
	// messages one at a time and in order, on the connection's own goroutine, and may block: that
	// pauses reading from this socket alone, which is the inbound backpressure. An error closes
	// the socket with CloseInternalError (1011) and is logged at Error with the route, its text
	// never sent to the client; a CloseError it wraps closes with that status instead and is not
	// logged. A panic closes with 1011 too, recovered and logged (ADR 0028).
	//
	// The context is cancelled when the socket starts to close, and while OnMessage runs also when
	// the client closes its connection or the connection is reset, on Linux; Cause(ctx) is then
	// ErrClientGone. Work that must finish all the same takes context.WithoutCancel(ctx). Nothing
	// is read while OnMessage runs, so a Close frame of a client that keeps its connection open is
	// seen when it returns, and a client that vanished without a word only when a ping cannot be
	// delivered: give slow work a timeout of its own. The context carries the app's clock and
	// logger, so Now(ctx) and Logger(ctx) answer as in the handler.
	//
	// Nil means the socket only sends: a message from the client then closes it with
	// CloseUnsupportedData (1003).
	OnMessage func(ctx context.Context, msg Msg) error
	// OnMalformed receives a message that did not decode, or that broke a rule of Msg's validate or
	// pattern tags: its bytes, which are its own, and the *MalformedError. Returning nil drops the message and keeps the socket; an error closes it
	// as OnMessage's does. Nil means a malformed message closes the socket with CloseInvalidData
	// (1007).
	OnMalformed func(ctx context.Context, raw []byte, err error) error
	// OnClose is called once, after the last OnMessage, when the connection has ended, with how it
	// ended. The Socket the handler was given then only returns ErrSocketClosed, and is the same
	// pointer, so a callback that closes over it finds it in the application's own sets. The
	// handler's context and the Socket's Context have both ended by then, so a query given either
	// fails with context.Canceled; cleanup runs on one that has not:
	//
	//	ctx, cancel := context.WithTimeout(context.WithoutCancel(s.Context()), 5*time.Second)
	//	defer cancel()
	OnClose func(info CloseInfo)
}

// SendOnly is what the handler of a socket the client only listens on returns: an Inbox with no
// OnMessage, so a message from the client closes the socket with CloseUnsupportedData (1003) and
// the reason "this socket takes no messages". Its zero value is the whole answer:
//
//	return bites.SendOnly{}, topic.Subscribe(key, s)
//
// Its fields are those of Inbox (go doc does not list a field through an alias, so they are here):
//
//	OnMessage   func(ctx context.Context, msg struct{}) error  leave nil: a message then closes the socket with 1003
//	OnMalformed func(ctx context.Context, raw []byte, err error) error  leave nil: a frame that is no message closes with 1003 as well
//	OnClose     func(info CloseInfo)  called once when the connection has ended; set it when the socket's end matters, and give its cleanup context.WithoutCancel(s.Context()), since every context of the socket has ended
type SendOnly = Inbox[struct{}]

// Socket is the handle a WebSocket route's handler is given for sending to one client (ADR 0047).
// It is safe to use from any goroutine and safe to keep: it is never reused for another
// connection, so a Socket kept after its connection closed only returns ErrSocketClosed.
type Socket[Out any] struct {
	c realtimehook.Socket // the connection and the encoder of Out; its W is nil for a Socket that never opened
}

// hookSocket is how bites/realtime reaches the connection of a Socket (internal/realtimehook).
func (s *Socket[Out]) hookSocket() *realtimehook.Socket {
	if s == nil || s.c.W == nil {
		return nil
	}
	return &s.c
}

// Send encodes v on the calling goroutine and queues the frame; it never blocks. An Out of []byte
// is sent as a binary frame and every other Out as a text frame holding its JSON (ADR 0036). It
// fails with ErrSocketClosed once the socket is closing or closed, and with ErrSendQueueFull,
// closing the socket with ClosePolicyViolation (1008), when its queue would pass Limits.SendQueue (ADR 0037).
// A message whose frame alone is larger than Limits.SendQueue, compressed when the client agreed to
// compression, is an error that names both sizes: nothing is sent and the socket stays open. A value of
// a tagged union whose present variant is marked with a readonly struct tag is an error and nothing is
// sent: that variant is only the server's (ADR 0083).
func (s *Socket[Out]) Send(v Out) error {
	if s == nil || s.c.W == nil {
		return ErrSocketClosed
	}
	fb := framePool.Get().(*frameBuf)
	f, buf, err := s.c.Frame(fb.b, noescapeP(unsafe.Pointer(&v)))
	if err != nil {
		framePool.Put(fb)
		return err
	}
	err = s.c.W.SendFrame(f)
	if fb.b = buf[:0]; cap(buf) > maxPooledFrame {
		fb.b = nil
	}
	framePool.Put(fb)
	return err
}

// framePool holds the buffers Send builds a frame in. A frame written inline, the usual case, is
// on the wire before SendFrame returns, and one the engine queues is copied into the queue at its
// own size (ADR 0037), so the buffer is used again for the next Send instead of being left to the
// collector. A buffer never reaches the application (ADR 0008).
var framePool = sync.Pool{New: func() any { return new(frameBuf) }}

type frameBuf struct{ b []byte }

// maxPooledFrame is the largest frame buffer kept in framePool.
const maxPooledFrame = 64 << 10

// Close starts the close handshake with a status and a reason. The status must be one a server
// may send (1000 to 1003, 1007 to 1014, 3000 to 4999) and the reason at most 123 bytes of UTF-8.
// Later sends fail with ErrSocketClosed; the connection ends when the client answers or after
// five seconds.
func (s *Socket[Out]) Close(status uint16, reason string) error {
	if s == nil || s.c.W == nil {
		return ErrSocketClosed
	}
	return s.c.W.Close(status, reason)
}

// CloseAt closes the socket as Close does when the app's clock (Options.Clock) reaches t, and at
// once when t has passed. A socket is authenticated once, at the handshake, so a socket that
// outlives its credential must be closed by the handler: call CloseAt with the credential's
// expiry, as s.CloseAt(claims.ExpiresAt(), bites.CloseUnauthorized, "token expired") for a JWT,
// and the client connects again with a new token. It checks the status and the reason as Close
// does and returns that error at once, and ErrSocketClosed for a socket that is closing or has
// ended. The timer exists only for a socket that calls CloseAt and is stopped when the socket ends,
// so a socket that never calls it costs nothing, and it does not count against
// TopicsOptions.MaxKeysPerSocket. Calling it again keeps the earliest time, with its status and
// reason: a later one changes nothing.
func (s *Socket[Out]) CloseAt(t time.Time, status uint16, reason string) error {
	if s == nil || s.c.W == nil {
		return ErrSocketClosed
	}
	if !ws.ServerCloseCode(status) {
		return ws.ErrCloseStatus
	}
	if len(reason) > 123 {
		return ws.ErrControlTooLong
	}
	if !utf8.ValidString(reason) {
		return errors.New("bites: a close reason must be valid UTF-8")
	}
	return s.c.W.CloseAt(t, status, reason)
}

// Context is cancelled when the socket starts to close, so it has ended when OnClose runs: cleanup
// there uses context.WithoutCancel(s.Context()), with a timeout. It is the context OnMessage is
// given, which also ends when the client's connection closes while OnMessage runs, and it carries
// the app's clock and logger, so Now(s.Context()) and Logger(s.Context()) answer with them.
func (s *Socket[Out]) Context() context.Context {
	if s == nil || s.c.W == nil {
		return closedContext
	}
	if ctx, ok := s.c.W.Handler().(context.Context); ok {
		return ctx
	}
	return s.c.W.Context()
}

var closedContext = func() context.Context {
	c, cancel := context.WithCancelCause(context.Background())
	cancel(ErrSocketClosed)
	return c
}()

// ---- the message handler the engine calls ----

// wsPlan is what Registration made of a WebSocket route's message and output types.
type wsPlan struct {
	lim      *ws.Limits
	spec     engine.WSSpec
	enc      *jsoncodec.Encoder // the Socket's Out; nil for []byte
	outBin   bool
	hint     atomic.Int32
	msgKind  bodyKind // bodyJSON, bodyRaw or bodyBytes
	dec      *jsoncodec.Decoder
	valOff   uintptr // Raw[T]: where the decoded value is
	rawOff   uintptr // Raw[T]: where the exact bytes are kept
	origin   *originPolicy
	pattern  string
	validate bool
	addrs    *wsAddrCount // the app's count of open sockets by client address (ADR 0037)
	app      *reqctx.App  // the app's logger and clock, which a callback's context answers with
	watch    *socketWatch // the Observers that watch sockets; nil when no Observer does (ADR 0063)
}

// socketWatch is what a route tells the SocketObservers of the app about its sockets.
type socketWatch struct {
	obs   []SocketObserver
	route string
	log   *slog.Logger
}

// guard runs one Observer callback with its own recovery: a panic in one is logged and the others
// still run, as for an Observer's End (ADR 0051). The callbacks run on the connection's or the
// heartbeat's goroutine, which must not die of an Observer.
func (sw *socketWatch) guard(o SocketObserver, what string) {
	if v := recover(); v != nil {
		sw.log.Error("bites: panic in a SocketObserver; the socket is unaffected", "panic", v, "stack", string(debug.Stack()),
			"observer", fmt.Sprintf("%T", o), "callback", what, "route", sw.route)
	}
}

func (sw *socketWatch) opened() {
	for _, o := range sw.obs {
		func() {
			defer sw.guard(o, "SocketOpened")
			o.SocketOpened(sw.route)
		}()
	}
}

func (sw *socketWatch) closed(info CloseInfo) {
	for i := len(sw.obs) - 1; i >= 0; i-- {
		func() {
			defer sw.guard(sw.obs[i], "SocketClosed")
			sw.obs[i].SocketClosed(sw.route, info)
		}()
	}
}

func (sw *socketWatch) pongMissed() {
	for _, o := range sw.obs {
		func() {
			defer sw.guard(o, "SocketPongMissed")
			o.SocketPongMissed(sw.route)
		}()
	}
}

// Opened and PongMissed are the engine's word of a socket's life (engine.WSWatcher). They do
// nothing for a route no Observer watches.
func (h *wsHandler[Out, Msg]) Opened(w *engine.WS) {
	if sw := h.plan.watch; sw != nil {
		sw.opened()
	}
}

func (h *wsHandler[Out, Msg]) PongMissed(w *engine.WS) {
	if sw := h.plan.watch; sw != nil {
		sw.pongMissed()
	}
}

// wsHandler is a connection's handler and its Socket in one allocation: the Socket the route's
// handler is given is the one inside it, so a socket costs one object and not two (ADR 0003).
type wsHandler[Out, Msg any] struct {
	plan  *wsPlan
	sock  Socket[Out]
	inbox Inbox[Msg]
}

// The handler is the context its Inbox's callbacks are given (nothing is allocated for it): the
// connection's own, which is cancelled when the socket starts to close and carries nothing, with
// the app's clock and logger found as a Component's context carries them, so Now(ctx) and
// Logger(ctx) answer in OnMessage and OnMalformed as they do in the handler.
func (h *wsHandler[Out, Msg]) Deadline() (time.Time, bool) { return h.sock.c.W.Context().Deadline() }
func (h *wsHandler[Out, Msg]) Done() <-chan struct{}       { return h.sock.c.W.Done() }
func (h *wsHandler[Out, Msg]) Err() error                  { return h.sock.c.W.Err() }
func (h *wsHandler[Out, Msg]) Cause() error                { return h.sock.c.W.Cause() }
func (h *wsHandler[Out, Msg]) Value(key any) any {
	if _, ok := key.(serviceAppKey); ok {
		return h.plan.app
	}
	return h.sock.c.W.Context().Value(key)
}

// Route is the route's pattern, for the line the engine logs when a callback returns an error.
func (h *wsHandler[Out, Msg]) Route() string { return h.plan.pattern }

// noMessages is the close reason of a socket with no OnMessage that was sent a message.
const noMessages = "this socket takes no messages"

// Message decodes one message and calls OnMessage. The message is its own buffer, so the strings
// in the decoded value point into it and nothing pooled reaches the handler (ADR 0008, ADR 0046);
// that buffer is the one allocation of an OnMessage.
func (h *wsHandler[Out, Msg]) Message(w *engine.WS, op ws.Opcode, msg []byte, slab *wire.Slab) error {
	in := &h.inbox
	if in.OnMessage == nil {
		// A socket that only sends was given a message: closing says so to the client, where
		// dropping it would leave both sides believing it was read (ADR 0035).
		return &engine.WSError{Code: CloseUnsupportedData, Reason: noMessages}
	}
	var m Msg
	p := h.plan
	if p.msgKind == bodyBytes {
		*(*[]byte)(unsafe.Pointer(&m)) = msg[:len(msg):len(msg)]
		return closeError(in.OnMessage(h, m))
	}
	slab.Adopt(msg, len(msg))
	st := getState()
	mp := noescapeP(unsafe.Pointer(&m))
	val := mp
	if p.msgKind == bodyRaw {
		*(*[]byte)(unsafe.Add(val, p.rawOff)) = msg[:len(msg):len(msg)]
		val = unsafe.Add(val, p.valOff)
	}
	err := p.dec.Decode(msg, val, slab, &st.errs)
	if err != nil || len(st.errs.List) > 0 {
		me := &MalformedError{}
		if err != nil {
			var se *jsoncodec.SyntaxError
			switch {
			case errors.As(err, &se):
				me.Errors = append(me.Errors, FieldError{Location: "message", Message: se.Error()})
			case errors.Is(err, jsoncodec.ErrDepth):
				me.Errors = append(me.Errors, FieldError{Location: "message", Message: msgNested})
			default:
				me.Errors = append(me.Errors, FieldError{Location: "message", Message: "expected valid JSON"})
			}
		}
		for _, e := range st.errs.List {
			me.Errors = append(me.Errors, FieldError{Location: messageLocation(e.Location), Message: e.Message})
		}
		putState(st)
		if in.OnMalformed != nil {
			// Capped, so an append by the callback never writes into the slab's scratch behind it.
			return closeError(in.OnMalformed(h, msg[:len(msg):len(msg)], me))
		}
		return &engine.WSError{Code: CloseInvalidData, Reason: closeReason("malformed message", me.Errors[0])}
	}
	putState(st)
	return closeError(in.OnMessage(h, *(*Msg)(mp)))
}

// messageLocation prefixes a location relative to the message root with "message".
func messageLocation(loc string) string {
	switch {
	case loc == "":
		return "message"
	case loc[0] == '[':
		return "message" + loc
	}
	return "message." + loc
}

// closeReason is a close reason that names the first thing wrong, within the 123 bytes a Close
// frame has.
func closeReason(prefix string, e FieldError) string {
	r := prefix + ": " + e.Location + ": " + e.Message
	if len(r) > 123 {
		r = r[:123]
		for !utf8.ValidString(r) {
			r = r[:len(r)-1]
		}
	}
	return r
}

func (h *wsHandler[Out, Msg]) Closed(w *engine.WS, raw engine.WSCloseInfo) {
	h.plan.addrs.release(&h.sock.c.Slot)
	info := CloseInfo{
		Status: raw.Status,
		Cause:  raw.Cause,
		Reason: raw.Reason,
		Remote: raw.Remote,
		Err:    raw.Err,
	}
	if sw := h.plan.watch; sw != nil {
		defer sw.closed(info) // after OnClose, whether it returns or panics
	}
	if h.inbox.OnClose != nil {
		h.inbox.OnClose(info)
	}
}

// Aborted is called by the engine when a socket whose handler returned never opened (the 101 was
// not sent): Closed does not run for it, so the client address's count is given back here.
func (h *wsHandler[Out, Msg]) Aborted() {
	h.plan.addrs.release(&h.sock.c.Slot)
}

// wsClientAddr is Request.ClientAddr for an upgrade, which has no Request when no middleware
// runs: the peer, or a trusted proxy's forwarded address read from the head.
func (a *App) wsClientAddr(ex *engine.Exchange, req *Request) netip.Addr {
	if req != nil {
		return req.ClientAddr()
	}
	peer, trusted := a.proxies.peer(ex)
	if !trusted {
		return peer
	}
	return a.proxies.forwardedClient(peer, h1RevHeaders(ex.Head().Headers))
}

// wsAddrCount counts the open WebSockets of each client address (ADR 0037): one lock for the
// app, touched at an upgrade and at the end of a socket, never by a frame. A socket holds the
// index of its address's entry (realtimehook.Socket.Slot), so it carries no pointer; an entry
// exists only while its address has a socket open.
type wsAddrCount struct {
	mu    sync.Mutex
	index map[netip.Addr]uint32 // the entry of each address
	slots []wsAddrSlot          // slots[i-1] is entry i; 0 is no entry
	free  []uint32              // entries to reuse
}

// wsAddrSlot is the count of one address, which every socket of that address points to.
type wsAddrSlot struct {
	addr netip.Addr
	n    int
}

// wsAddrKey is what an address is counted as: an IPv6 address as its /64, since one subscriber
// is handed a whole /64 and could otherwise open a socket cap from each address in it. The zero
// Addr (a request whose address is unknown) is one address of its own.
func wsAddrKey(a netip.Addr) netip.Addr {
	a = a.WithZone("")
	if a.Is6() && !a.Is4In6() {
		return netip.PrefixFrom(a, 64).Masked().Addr()
	}
	return a.Unmap()
}

// acquire counts one more socket for the address and returns its entry, or 0 when the address
// already has max.
func (c *wsAddrCount) acquire(addr netip.Addr, max int) uint32 {
	addr = wsAddrKey(addr)
	c.mu.Lock()
	defer c.mu.Unlock()
	i, ok := c.index[addr]
	if !ok {
		if c.index == nil {
			c.index = map[netip.Addr]uint32{}
		}
		if n := len(c.free); n > 0 {
			i, c.free = c.free[n-1], c.free[:n-1]
			c.slots[i-1] = wsAddrSlot{addr: addr}
		} else {
			c.slots = append(c.slots, wsAddrSlot{addr: addr})
			i = uint32(len(c.slots))
		}
		c.index[addr] = i
	}
	if s := &c.slots[i-1]; s.n < max {
		s.n++
		return i
	}
	return 0
}

// release gives back the place held by *slot and clears it; a zero slot does nothing, so a
// second call is harmless.
func (c *wsAddrCount) release(slot *uint32) {
	i := *slot
	if i == 0 {
		return
	}
	*slot = 0
	c.mu.Lock()
	s := &c.slots[i-1]
	if s.n--; s.n <= 0 {
		delete(c.index, s.addr)
		*s = wsAddrSlot{}
		c.free = append(c.free, i)
	}
	c.mu.Unlock()
}

// ---- Origin (ADR 0046) ----

// originPolicy decides which Origins may open a WebSocket on a route: the request's own
// authority always (its Host, and the X-Forwarded-Host a trusted proxy wrote), and the listed
// origins or any.
type originPolicy struct {
	any  bool
	list []string // full origins, lower-cased
}

// allows reports whether a handshake from origin to the host named by Host, or by fwd, the
// X-Forwarded-Host a trusted proxy wrote ("" when none), may proceed. scheme is the scheme the
// app knows the connection has ("https" over its own TLS, or what a trusted proxy's
// X-Forwarded-Proto says), "" when it knows none; a known scheme must be the Origin's.
func (p *originPolicy) allows(origin, host, fwd, scheme string) bool {
	if sameAuthority(origin, host, scheme) || (fwd != "" && sameAuthority(origin, fwd, scheme)) {
		return true
	}
	if p == nil {
		return false
	}
	return p.any || slices.Contains(p.list, strings.ToLower(origin))
}

// sameAuthority compares the Origin's authority with the request's Host without case, dropping a
// port only when it is the default of the Origin's own scheme, and never inferring the scheme of
// the connection: behind a TLS-terminating proxy the engine sees plain HTTP while the browser's
// Origin says https. When the scheme is known (known is not ""), the Origin's must equal it, so a
// page on http://host cannot open a socket on a host the app serves over https. Only http and
// https origins are compared; "null", a path, a userinfo or another scheme never match.
func sameAuthority(origin, host, known string) bool {
	scheme, rest, ok := strings.Cut(origin, "://")
	if !ok || (scheme != "http" && scheme != "https") || rest == "" || strings.ContainsAny(rest, "/?#@ ") {
		return false
	}
	if known != "" && scheme != known {
		return false
	}
	def := ":80"
	if scheme == "https" {
		def = ":443"
	}
	return strings.EqualFold(strings.TrimSuffix(rest, def), strings.TrimSuffix(host, def))
}

// checkOriginEntry says why entry cannot be an allowed origin, or "" (ADR 0046).
func checkOriginEntry(fn, entry string) string {
	switch {
	case entry == "*":
		return fn + `("*") is refused: an Origin check that lets every site in is AllowAnyOrigin(), which says so in the code; use it if that is what you mean`
	case entry == "null":
		return fn + `("null") is refused: a sandboxed iframe or a file:// page sends Origin: null, so every such page would pass; list the sites that may connect`
	case strings.Contains(entry, "*"):
		return fmt.Sprintf("%s(%q) has a wildcard, which is not supported: list each origin in full", fn, entry)
	}
	scheme, rest, ok := strings.Cut(entry, "://")
	switch {
	case !ok || scheme == "":
		return fmt.Sprintf("%s(%q) has no scheme: an origin is scheme://host[:port], such as https://app.example.com", fn, entry)
	case rest == "" || strings.ContainsAny(rest, "/?#@ "):
		return fmt.Sprintf("%s(%q) has a path, a trailing slash, a userinfo or a space: an origin is scheme://host[:port] and nothing after it", fn, entry)
	}
	if why := badOrigin(entry); why != "" {
		return fmt.Sprintf("%s(%q) is not a full origin: %s", fn, entry, why)
	}
	return ""
}

func lowerAll(ss []string) []string {
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = strings.ToLower(s)
	}
	return out
}

const (
	originInherited uint8 = iota
	originListed
	originAny
)

// AllowOrigins lets the listed origins open a WebSocket on this route, or on every WebSocket
// route of this group, besides the request's own host: its Host, and the X-Forwarded-Host a
// trusted proxy wrote when TrustedProxies.ForwardedHost is set (ADR 0046). Each is a full origin,
// scheme://host[:port], compared exactly after lower-casing, so a host with a trailing dot is
// another origin. "*", "null", an entry with no scheme, a path, a wildcard or the scheme's default
// port, which a browser leaves out, are refused at Registration, and so is AllowAnyOrigin in the same scope.
// A nearer scope's list replaces an enclosing one's. Given to a route that is not a WebSocket it is
// refused by Check; middleware.CORS is what lets another site call an HTTP route.
func AllowOrigins(origins ...string) RouteOption {
	return func(c *routeConfig) {
		if len(origins) == 0 {
			c.refuse("AllowOrigins is given no origin: list the sites that may connect, or use AllowAnyOrigin() to say any may")
			return
		}
		for _, o := range origins {
			if msg := checkOriginEntry("AllowOrigins", o); msg != "" {
				c.refuse("%s", msg)
				return
			}
		}
		if c.originKind == originAny && c.givenAt[optOrigins] == c.depth {
			c.refuse("AllowOrigins and AllowAnyOrigin() are both given in this scope: AllowAnyOrigin lets every site in, so the list would mean nothing; keep one")
			return
		}
		p := &originPolicy{}
		if c.originKind == originListed && c.givenAt[optOrigins] == c.depth {
			p.list = slices.Clone(c.origin.list)
		}
		p.list = append(p.list, lowerAll(origins)...)
		c.origin, c.originKind = p, originListed
		c.gave(optOrigins)
	}
}

// AllowAnyOrigin lets a page on any site open a WebSocket on this route, or on every WebSocket
// route of this group. It is its own name, not AllowOrigins("*"), so the choice shows in review
// and in a search: a browser attaches cookies to a WebSocket handshake from any site, so a route
// that authenticates by cookie is then open to cross-site hijacking (ADR 0046). Given to a route
// that is not a WebSocket it is refused by Check.
func AllowAnyOrigin() RouteOption {
	return func(c *routeConfig) {
		if c.originKind == originListed && c.givenAt[optOrigins] == c.depth {
			c.refuse("AllowAnyOrigin() and AllowOrigins are both given in this scope: AllowAnyOrigin lets every site in, so the list would mean nothing; keep one")
			return
		}
		c.origin, c.originKind = &originPolicy{any: true}, originAny
		c.gave(optOrigins)
	}
}

// withAllowOrigins is the option of Options.Origins: AllowOrigins for every WebSocket
// route of the app. A route's own AllowOrigins replaces it for that route. A bad entry panics in
// New, naming its call.
func withAllowOrigins(origins []string, where string) option {
	for _, o := range origins {
		if msg := checkOriginEntry("Options.Origins", o); msg != "" {
			panic(&RegistrationError{msg: msg + "\n\tregistered at " + where})
		}
	}
	if len(origins) == 0 {
		panic(&RegistrationError{msg: "Options.Origins is empty: list the sites that may connect, set AnyOrigin to say any may, or leave it nil for the route's own host only\n\tregistered at " + where})
	}
	return func(a *App) {
		a.origin = &originPolicy{list: lowerAll(origins)}
		a.originWhere = where
	}
}

// withAllowAnyOrigin is the option of Options.AnyOrigin: AllowAnyOrigin for every
// WebSocket route of the app.
func withAllowAnyOrigin(where string) option {
	return func(a *App) {
		a.origin = &originPolicy{any: true}
		a.originWhere = where
	}
}

// withWebSocketCloseSpread is the option of Options.WebSocketCloseSpread: the longest window over which the drain
// spreads the Close 1001 it sends every open WebSocket, so that the clients do not all reconnect
// to the next instance in the same moment (ADR 0029). The window is 1 ms for each open socket, at
// most d, and at most half of what is left of the grace, whichever is shortest; each socket is
// told after a random share of it. The default is 3 s, which spreads 3,000 sockets and more over
// 3 s: give a larger d when the instances that take the reconnects cannot take as many as that a
// second. d is a ceiling, not a delay. The drain logs the window it used, with a warning that says
// so when the grace cut it. It has no effect on an app with no WebSocket route. New panics for a
// negative d.
func withWebSocketCloseSpread(d time.Duration, where string) option {
	return func(a *App) {
		if d <= 0 {
			panic(&RegistrationError{msg: fmt.Sprintf("Options.WebSocketCloseSpread: the window is %v, which is not a window: give a positive duration such as 10*time.Second, or zero for the default of 3s\n\tregistered at %s", d, where)})
		}
		a.webSocketCloseSpread = d
	}
}

// MaxMessage sets the most bytes of one message, reassembled, this WebSocket route (or every
// WebSocket route of this group) accepts; over it the socket is closed with 1009 (ADR 0046). It
// must be positive and not above the app's Limits.ReassemblyBudget, since a larger message could
// never be assembled. Given to a route that is not a WebSocket it is refused by Check; one from
// Router.Defaults is skipped.
func MaxMessage(n int) RouteOption {
	return func(c *routeConfig) {
		if n <= 0 {
			c.refuse("MaxMessage(%d) is not a limit: it must be a positive number of bytes", n)
			return
		}
		c.maxMessage = n
		c.gave(optMaxMessage)
	}
}

// originOf is the Origin header of the handshake, whether there is one, and bad when there are
// two (ADR 0046). A header that is there and empty is an Origin, and no origin the route allows.
func originOf(ex *engine.Exchange) (origin string, sent, bad bool) {
	n := 0
	for i := range ex.Head().Headers {
		h := &ex.Head().Headers[i]
		if equalFold(h.Name, "origin") {
			n++
			origin = string(h.Value)
		}
	}
	return origin, n > 0, n > 1
}

// ---- Registration ----

type wsRoute[In, Out, Msg any] struct {
	h        func(context.Context, In, *Socket[Out]) (Inbox[Msg], error)
	in       *inputPlan
	cfg      routeConfig
	plan     *wsPlan
	validate func(*In) error
}

func registerWS[In, Out, Msg any](a *App, prefix, pattern string, h func(context.Context, In, *Socket[Out]) (Inbox[Msg], error), opts []RouteOption, where string, dst *routePlan) error {
	full := prefix + pattern
	label := "WebSocket " + full
	fail := func(err error) *RegistrationError { return registrationFailure(label, err, where) }
	if h == nil {
		return fail(refusalf("the handler is nil"))
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	rt, rerr := a.addRoute("GET", full, label, where)
	if rerr != nil {
		return rerr
	}
	cfg := routeConfig{maxBody: a.limits.MaxBody, bodyTimeout: a.limits.BodyTimeout, maxMessage: a.limits.MaxMessage, origin: a.origin}
	if a.origin != nil {
		cfg.originKind = originListed
		if a.origin.any {
			cfg.originKind = originAny
		}
	}
	if err := applyOptions(&cfg, opts); err != nil {
		return fail(err)
	}
	if len(cfg.returns) > 0 {
		return fail(refusalf("Returns lists the answers of a handler that returns an interface, but a WebSocket handler returns an Inbox and answers 101: its messages are the Socket's and the Inbox's types"))
	}
	if cfg.own(optMediaType, optSendsHeader) {
		name := "MediaType"
		if !cfg.own(optMediaType) {
			name = "SendsHeader"
		}
		return fail(refusalf("%s states what a handler's answer sends, but a WebSocket route answers 101 with no body, and its messages are the Socket's type", name))
	}
	cfg.mediaType, cfg.sendsHeaders = "", nil // a Router's Defaults, skipped: a 101 states neither
	if err := cfg.checkUndocumented(); err != nil {
		return fail(err)
	}
	info := RouteInfo{Method: "GET", Pattern: full, OperationID: routeOperationID(&cfg, "GET", full), Tags: slices.Clone(cfg.tags), Deprecated: cfg.deprecated, WebSocket: true, requires: cfg.requires()}
	a.noteRoute(info)
	if len(cfg.each) > 0 {
		if err := cfg.addEach(info, label, where); err != nil {
			return err
		}
	}
	if int64(cfg.maxMessage) > a.limits.ReassemblyBudget {
		return fail(refusalf("MaxMessage is %d bytes, above the app's reassembly budget of %d bytes (Limits.ReassemblyBudget), so a message of that size could never be assembled: lower MaxMessage or raise the budget", cfg.maxMessage, a.limits.ReassemblyBudget))
	}
	c := &compiler{a: a, method: "GET", params: patternParams(full), nPrefix: len(patternParams(prefix)), cfg: cfg, browserOpened: true, socket: true}
	in, inErr := c.compileInput(reflect.TypeFor[In]())
	plan := &wsPlan{origin: cfg.origin, pattern: full, addrs: &a.wsAddrs, app: &a.info, watch: a.socketWatch(full)}
	lim := ws.DefaultLimits()
	lim.MaxMessage = cfg.maxMessage
	plan.lim = &lim
	// The messages are read whether or not the Input is refused, so that one Check lists the
	// mistakes of all three (ADR 0007).
	var bad mistakes
	bad.add(inErr)
	bad.addNew(a.compileSocket(plan, reflect.TypeFor[Out]()))
	bad.addNew(a.compileMessage(plan, reflect.TypeFor[Msg](), cfg.unknown))
	if len(bad) > 0 {
		return refused(label, bad.err(), where)
	}
	if err := cfg.unused(routeUse{socket: true, method: "GET", members: plan.msgKind != bodyBytes}); err != nil {
		return refused(label, err, where)
	}
	if err := a.checkNarrowed(&cfg); err != nil {
		return fail(err)
	}
	plan.spec = engine.WSSpec{Limits: plan.lim, AcceptsBinary: plan.msgKind == bodyBytes}
	if !cfg.undocumented {
		if err := cfg.keepErrorBodies(nil, nil); err != nil {
			return fail(err)
		}
		op, err := a.describeRoute("GET", full, where, reflect.TypeFor[In](), in, nil, nil, &cfg, c.provDefs, c.provSecs)
		if err != nil {
			return fail(err)
		}
		if err := a.describeMessages(op, reflect.TypeFor[Out](), reflect.TypeFor[Msg](), cfg.unknown); err != nil {
			return fail(err)
		}
		rt.doc = op
		a.docs = append(a.docs, op)
	}
	a.methods["GET"] = true
	a.sockets = append(a.sockets, socketRules{route: label, where: where, inT: reflect.TypeFor[In](), in: in, msgT: reflect.TypeFor[Msg]()})
	wr := &wsRoute[In, Out, Msg]{h: h, in: in, cfg: cfg, plan: plan}
	wr.validate = validatorOf[In](in)
	rt.serve, rt.steps = wr.serve, in.provs
	if err := a.bindMiddleware(cfg.mw, where); err != nil {
		return fail(err)
	}
	if err := a.checkSignedHosts(&cfg); err != nil {
		return fail(err)
	}
	if err := cfg.statesPolicy(howRoute); err != nil {
		return fail(err)
	}
	a.useOn(rt, cfg.mw)
	rt.chain = len(cfg.mw) > 0 || len(in.provs) > 0 || in.reqOffs != nil
	a.wsRoutes++
	*dst = *newRoutePlan("GET", full, where, in, reflect.TypeFor[In](), cfg.signer)
	dst.requires = info.requires
	return nil
}

// describeMessages states a WebSocket route's messages under x-websocket, since OpenAPI 3.1 has no
// keyword for them (ADR 0020): what the client sends (the Inbox's type) and what the server sends
// (the Socket's), as JSON schemas, or a binary string for []byte.
func (a *App) describeMessages(op *routeDoc, out, msg reflect.Type, unknown bool) error {
	reg := a.registry()
	schema := func(t reflect.Type, m openapi.Mode) (any, error) {
		if t == bytesType {
			return map[string]any{"type": "string", "contentEncoding": "binary"}, nil
		}
		s, err := reg.Schema(t, m)
		if err != nil {
			return nil, refusalf("the API description cannot describe the WebSocket's messages: %v", err)
		}
		return s, nil
	}
	mode := openapi.Request
	if unknown {
		mode = openapi.RequestOpen
	}
	client, err := schema(msg, mode)
	if err != nil {
		return err
	}
	server, err := schema(out, openapi.Response)
	if err != nil {
		return err
	}
	op.op["x-websocket"] = map[string]any{"clientMessage": client, "serverMessage": server}
	return nil
}

// compileSocket reads the type a Socket sends (ADR 0036): any type that can be written as JSON,
// or []byte, which is sent as a binary frame.
func (a *App) compileSocket(p *wsPlan, t reflect.Type) error {
	if t == bytesType {
		p.outBin = true
		return nil
	}
	if t.PkgPath() == ownPkg && t.Kind() == reflect.Struct {
		return refusalf("the handler's Socket sends %s, one of the framework's response types; a WebSocket message is a plain value, written as JSON (or []byte, written as a binary frame), and has no status or headers", typeLabel(t))
	}
	if o := findOneOf(t); o != nil {
		return refusalf("the handler's Socket sends %s, which holds a %s; a OneOf is a handler's return type, not a WebSocket message", typeLabel(t), oneOfName(o))
	}
	tags, said := refuseForeignTagsIn(typeLabel(t), t, inAnswer)
	e, err := jsoncodec.CompileEncoder(t, jsoncodec.Options{Names: a.naming, Formats: a.formats, FormatsKey: a.formatsKey(), JSONSchemas: a.jsonSchemas, SchemasKey: a.schemasKey()})
	err = withTagMistakes(tags, said, err, func(msg string) string { return "the Socket's message type cannot be written as JSON: " + msg })
	if err != nil {
		return err
	}
	p.enc = e
	return nil
}

// compileMessage reads the Inbox's message type: a struct, slice, map or array read as JSON,
// []byte, which takes text and binary frames, or Raw[T] (ADR 0036).
func (a *App) compileMessage(p *wsPlan, t reflect.Type, unknown bool) error {
	if o := findOneOf(t); o != nil {
		return refusalf("the Inbox's message type holds a %s; a OneOf is a handler's return type, not a WebSocket message", oneOfName(o))
	}
	if isOwn(t, "Raw[") && hasValidate(t.Field(0).Type) || hasValidate(t) {
		// Only an Input's Validate runs (ADR 0021): one on a message would be skipped in silence.
		return refusalf("the Inbox's message type %s has a Validate method, which is not run on a message: state a rule of one field in its validate or pattern tag (a message that breaks one is malformed, 1007), and check across fields in OnMessage, returning &bites.CloseError{Status: bites.CloseInvalidData, Reason: \"...\"} to close the socket or sending an answer to keep it", typeLabel(t))
	}
	opts := jsoncodec.Options{Names: a.naming, Formats: a.formats, FormatsKey: a.formatsKey(), JSONSchemas: a.jsonSchemas, SchemasKey: a.schemasKey(), AllowUnknown: unknown, MaxDepth: a.limits.MaxDepth}
	compile := func(dt reflect.Type) (*jsoncodec.Decoder, error) {
		tags, said := refuseForeignTagsIn(typeLabel(dt), dt, inMessage)
		d, err := jsoncodec.CompileDecoder(dt, opts)
		err = withTagMistakes(tags, said, err, func(msg string) string { return "the Inbox's message type cannot be read from JSON: " + msg })
		if err != nil {
			return nil, err
		}
		return d, nil
	}
	switch {
	case t == bytesType:
		p.msgKind = bodyBytes
		return nil
	case isOwn(t, "Raw["):
		d, err := compile(t.Field(0).Type)
		if err != nil {
			return err
		}
		p.msgKind, p.dec, p.valOff, p.rawOff = bodyRaw, d, t.Field(0).Offset, t.Field(1).Offset
		return nil
	case t == uploadType || t == bodyReaderType || containsUpload(t):
		return refusalf("the Inbox's message type holds %s, which is a kind of request body; a message is JSON, []byte or Raw[T]", typeLabel(t))
	}
	switch t.Kind() {
	case reflect.Struct, reflect.Slice, reflect.Map, reflect.Array:
		d, err := compile(t)
		if err != nil {
			return err
		}
		p.msgKind, p.dec = bodyJSON, d
		return nil
	}
	return refusalf("the Inbox's message type is %s; a message is a struct, slice or map (read as JSON), []byte or Raw[T]", t)
}

// refuseHandshake answers a handshake the codec refused with the status ADR 0046 gives it, the
// problem naming the route as a WebSocket route.
func (p *wsPlan) refuseHandshake(ex *engine.Exchange, he *ws.HandshakeError) {
	r := problem(ex, he.Status, "WebSocket route "+p.pattern+": "+he.Reason)
	if he.Status == 405 {
		r.Header("Allow", "GET")
	}
	if he.WantVersion {
		r.Header("Sec-WebSocket-Version", "13")
	}
}

// serve is the whole of a WebSocket route's request: the handshake, the Origin, then the Providers,
// the Input and the handler as for a typed route, and the upgrade.
func (rt *wsRoute[In, Out, Msg]) serve(a *App, ex *engine.Exchange, ps *router.Params, ctx context.Context, req *Request) {
	p := rt.plan
	head := ex.Head()
	key, he := ws.CheckHandshake(head)
	if he == nil && (head.Chunked || head.ContentLength > 0) {
		he = &ws.HandshakeError{Status: 400, Reason: "a WebSocket handshake has no body"}
	}
	if he != nil {
		p.refuseHandshake(ex, he)
		return
	}
	origin, sent, bad := originOf(ex)
	if bad || (sent && !p.origin.allows(origin, string(head.Host), a.proxies.forwardedHost(ex, a.hosts), a.proxies.knownScheme(ex))) {
		problem(ex, 403, "WebSocket route "+p.pattern+": the Origin of this handshake is not allowed")
		return
	}
	var in In
	if rt.in.reqOffs != nil {
		rt.in.fillRequest(unsafe.Pointer(&in), req)
	}
	if steps := rt.in.provs; steps != nil {
		f := provFrame{a: a, ex: ex, ps: ps, ctx: ctx, req: req, in: noescapeP(unsafe.Pointer(&in)), steps: steps, tail: rt, key: key}
		noescape(&f).runFrom(0)
		return
	}
	if !rt.in.decode(a, ex, ps, unsafe.Pointer(&in), &rt.cfg) {
		return
	}
	rt.call(a, ex, ctx, req, in, key)
}

func (rt *wsRoute[In, Out, Msg]) afterProviders(f *provFrame) {
	in := (*In)(f.in)
	if !rt.in.decode(f.a, f.ex, f.ps, unsafe.Pointer(in), &rt.cfg) {
		return
	}
	rt.call(f.a, f.ex, f.ctx, f.req, *in, f.key)
}

// call runs Validate and the handler, and upgrades when the handler returns an Inbox.
func (rt *wsRoute[In, Out, Msg]) call(a *App, ex *engine.Exchange, ctx context.Context, req *Request, in In, key []byte) {
	if rt.validate != nil {
		if err := rt.validate(&in); err != nil {
			a.answerInvalid(ex, err)
			return
		}
	}
	p := rt.plan
	slot := a.wsAddrs.acquire(a.wsClientAddr(ex, req), a.limits.MaxSocketsPerAddr)
	if slot == 0 {
		problem(ex, 429, fmt.Sprintf("WebSocket route %s: this client address already has %d WebSockets open, the most Limits.MaxSocketsPerAddr allows: close one, or raise the limit in Options.Limits", p.pattern, a.limits.MaxSocketsPerAddr))
		return
	}
	w := ex.NewWS(p.spec)
	h := &wsHandler[Out, Msg]{plan: p, sock: Socket[Out]{c: realtimehook.Socket{W: w, Enc: p.enc, Bin: p.outBin, Slot: slot, Hint: &p.hint}}}
	w.BindHandler(h)
	handed := false
	defer func() {
		if !handed { // the handler failed or panicked: the socket never opens
			p.addrs.release(&h.sock.c.Slot)
		}
	}()
	inbox, err := rt.h(ctx, in, &h.sock)
	if err != nil {
		w.Abort()
		a.answerError(ex, err)
		return
	}
	h.inbox = inbox
	handed = true // Closed or Aborted gives the count back from here
	ex.Upgrade(w, key, h)
}

// The door bites/realtime reaches a Socket, an EventSender and a refusal through
// (internal/realtimehook), so the fan-out lives in its own package while what a Socket holds stays
// unexported here.
func init() {
	realtimehook.SocketOf = func(s any) *realtimehook.Socket {
		if h, ok := s.(interface{ hookSocket() *realtimehook.Socket }); ok {
			return h.hookSocket()
		}
		return nil
	}
	realtimehook.EventsOf = func(e any) *realtimehook.Events {
		if h, ok := e.(interface{ hookEvents() *realtimehook.Events }); ok {
			return h.hookEvents()
		}
		return nil
	}
	realtimehook.Refusal = func(msg string) error { return &RegistrationError{msg: msg} }
	realtimehook.ErrBadEvent = ErrBadEvent
}

// decodePayload decodes JSON bytes into dst, the strings of the value pointing into b, which the
// caller gives up: bitetest's reading of an answer (internal/testcodec).
func decodePayload(dec *jsoncodec.Decoder, b []byte, dst unsafe.Pointer) error {
	var slab wire.Slab
	slab.Adopt(b, len(b))
	var errs jsoncodec.Errors
	if err := dec.Decode(b, dst, &slab, &errs); err != nil {
		return err
	}
	if len(errs.List) > 0 {
		e := errs.List[0]
		return fmt.Errorf("%s: %s", e.Location, e.Message)
	}
	return nil
}
