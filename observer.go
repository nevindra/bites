package bites

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"runtime/debug"
	"time"
	"unsafe"

	"github.com/nevindra/bites/internal/engine"
	"github.com/nevindra/bites/internal/reqctx"
	"github.com/nevindra/bites/internal/traceparent"
)

// Observer is told when a request starts and when it has really ended (ADR 0051). It is what the
// access log, the metrics and tracing are built on, in the core or in a module, and it is given to
// the app with Options.Observers. An Observer watches; it never answers.
//
// Start runs once the head is parsed, before app middleware. The context it returns is the one
// the middleware, the Providers and the handler get, so a tracer puts its span there; an
// Observer that has nothing to add returns ctx as it is.
//
// End runs once, after the last byte of the answer was written (a stream's last chunk, the
// compressed body, the 500 after a panic, the problem+json a middleware returned), at the 101 of
// a WebSocket upgrade, or once the connection was given up. It gets the context its own Start
// returned and the same Request. It runs on the connection's goroutine, before the connection
// reads its next request, so an End that blocks holds the connection.
//
// Observers run in the order given for Start and in reverse for End, so the first one given wraps
// the others. A panic in Start is the request's panic: recovered, answered 500 and logged
// (ADR 0028), and End still runs for every Observer whose Start had returned. A panic in End is
// recovered and logged, the other Observers' End still run, and the connection is closed.
//
// A request the engine refuses before its head is parsed (a request line that is not HTTP, a
// head over its limit), an OPTIONS * and the health and readiness answers of Options.Health are not
// observed.
type Observer interface {
	Start(ctx context.Context, req Request) context.Context
	End(ctx context.Context, req Request, out Outcome)
}

// SocketObserver is implemented, besides Observer, by an Observer that wants to know of the
// WebSockets of the app (ADR 0063); Options.Observers finds it, so there is nothing more to register.
// It is told what a chat watches first: sockets open, why each closed, and pongs missed. The
// callbacks run once the facts are known, on the connection's goroutine (SocketOpened and
// SocketClosed) or the heartbeat's (SocketPongMissed), so they must not block; a panic in one is
// recovered and logged and the socket is unaffected. Nothing is passed from a pooled object
// (ADR 0008). An app with no SocketObserver pays nothing per socket.
//
// route is the pattern of the WebSocket route, "/rooms/{id}", with its group's prefix: bounded by
// the app, safe as a metric label.
type SocketObserver interface {
	// SocketOpened is called once the 101 is written. A handshake that is refused (a 403 for its
	// Origin, a 400, a handler error) never opens a socket and is seen only by Observer.End.
	SocketOpened(route string)
	// SocketClosed is called once for every socket SocketOpened was called for, after OnClose
	// has returned. info.Cause says why, info.Status and info.Reason what was sent or received.
	SocketClosed(route string, info CloseInfo)
	// SocketPongMissed is called each time a heartbeat tick finds the last ping unanswered. A
	// socket that misses Limits.MissedPongs in a row is then closed with CausePongTimeout.
	SocketPongMissed(route string)
}

// socketWatch returns what a WebSocket route at pattern tells the app's SocketObservers, or nil
// when none of the app's Observers is one.
func (a *App) socketWatch(pattern string) *socketWatch {
	var obs []SocketObserver
	for _, o := range a.obs {
		if so, ok := o.(SocketObserver); ok {
			obs = append(obs, so)
		}
	}
	if obs == nil {
		return nil
	}
	return &socketWatch{obs: obs, route: pattern, log: a.log}
}

// Outcome is what an Observer's End is told (ADR 0051). It is passed by value and holds no
// pointer to pooled memory.
type Outcome struct {
	// Route is the pattern of the route that matched, "/users/{id}", with its group's prefix; ""
	// for a 404, a 405, a path that is not normalised, and an answer a middleware gave before the
	// route was matched (a CORS preflight).
	Route string
	// Status is what was sent: 500 after a panic, the 503 of Timeout, 101 for an upgrade. For an
	// abandoned request nothing was sent, and it is the status the chain left, 0 when none.
	Status int
	// Read is the number of body bytes read from the client.
	Read int64
	// Written is the number of body bytes written, after gzip; 0 for a HEAD, and 0 when the
	// request was abandoned. A stream's is the bytes its function sent, without the chunk framing.
	Written int64
	// Duration is the time from Start to End, on the app's clock.
	Duration time.Duration
	// Streamed: the answer was a Stream or an Events (ADR 0030).
	Streamed bool
	// Upgraded: the answer was the 101 of a WebSocket upgrade; the socket's life is not in it, an
	// Observer that implements SocketObserver is told it (ADR 0051).
	Upgraded bool
	// Panicked: the handler, a middleware, a Provider, an Observer's Start or a stream's function
	// panicked.
	Panicked bool
	// Panic is the value recovered when Panicked is true, as recover returned it: a panic(nil)
	// arrives as a *runtime.PanicNilError. It is nil when nothing panicked. It is the
	// application's own value, not a copy, and not pooled (ADR 0008).
	Panic any
	// Stack is the stack of the goroutine that panicked, as runtime/debug.Stack returned it inside
	// the recovery, so it names the panicking function; nil when nothing panicked. It is a fresh
	// slice, not pooled; the Observers of one request share it, so copy it before changing it.
	Stack []byte
	// Err is the error the application returned that the framework answered: from a handler, a
	// middleware, a Provider or a stream's function before its first byte, whatever its status
	// (a returned HasStatus 404 and an unmapped error answered 500 both), and a stream
	// function's error after its first byte (the cut stream). Nil when no error was returned. It
	// is the value returned, unwrapped by nothing, so errors.As finds the application's types in
	// it. The framework's own answers are not in it: a 400 for a body that does not decode, a
	// 404, a 405, and a panic (that is Panic). The last error answered stands; and when a
	// middleware replaces the answer to an error with a status below 400, the error was handled
	// and Err is nil. A client that left is not an error: nothing is answered, and Err is nil.
	// The value is the application's own (ADR 0008).
	Err error
	// Abandoned: the client left, or stopped reading, before the answer reached it whole
	// (ADR 0049).
	Abandoned bool
}

// withObserver is the option of Options.Observers (ADR 0051), in order: Start runs in the order
// given and End in reverse. A nil Observer makes New panic.
//
// With no Observer a request pays one length check. With Observers it takes the chain's path, as
// a route with middleware does (the head is copied once into the request's slab, which costs no
// allocation), and pays two calls per Observer and two reads of the app's clock; an Observer that
// allocates nothing itself costs no allocation (ADR 0003).
func withObserver(obs []Observer, where string) option {
	return func(a *App) {
		for i, o := range obs {
			if isNilObserver(o) {
				panic(&RegistrationError{msg: fmt.Sprintf("Options.Observers: Observers[%d] is nil\n\tregistered at %s", i, where)})
			}
		}
		a.obs = append([]Observer(nil), obs...)
		a.info.Observed = len(a.obs) > 0 // New builds info after its settings; a test applies an option to a built app
		a.custom["observers"] = true
	}
}

// observe begins observing the request: the engine is asked to call End, then every Observer's
// Start runs in order, each given the context the one before returned. It returns the context the
// chain gets.
func (r *chainRun) observe(ctx context.Context) context.Context {
	r.began = r.a.clk.Now()
	for _, o := range r.a.obs {
		if next := o.Start(ctx, r.req); next != nil {
			ctx = next
		}
		r.ctxs = append(r.ctxs, ctx)
	}
	return ctx
}

func isNilObserver(o Observer) bool {
	if o == nil {
		return true
	}
	v := reflect.ValueOf(o)
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Func, reflect.Map, reflect.Slice, reflect.Chan:
		return v.IsNil()
	}
	return false
}

// NoteError is the engine's word that the framework answered err (engine.ErrorNoter): the last
// one stands, and End tells it as Outcome.Err.
func (r *chainRun) NoteError(err error) { r.err = err }

// End is the engine's call when the observed request has ended (engine.Ender). Every Observer
// whose Start returned has its End run, in reverse order, and then the run is released, so the
// Request the Observers were given answers zero values from here on.
func (r *chainRun) End(_ *engine.Exchange, e engine.Ended) bool {
	defer r.release()
	r.ended = r.a.clk.Now()
	out := Outcome{
		Status: e.Status, Read: e.Read, Written: e.Written,
		Duration: r.ended.Sub(r.began),
		Streamed: e.Streamed, Upgraded: e.Upgraded, Panicked: e.Panicked, Abandoned: e.Abandoned,
		Panic: e.Panic, Stack: e.Stack, Err: e.Err,
	}
	if out.Err == nil {
		out.Err = r.err
	}
	if out.Err != nil && e.Status >= 200 && e.Status < 400 && !e.Streamed {
		out.Err = nil // a middleware replaced the answer with a success: the error was handled
	}
	if r.rt != nil {
		out.Route = r.rt.pattern
	}
	ok := true
	for i := len(r.ctxs) - 1; i >= 0; i-- {
		if !r.endOne(i, &out) {
			ok = false
		}
	}
	return ok
}

// endOne runs one Observer's End, with its own recovery, so a panic in one leaves the others to
// run and only closes the connection.
func (r *chainRun) endOne(i int, out *Outcome) (ok bool) {
	defer func() {
		if v := recover(); v != nil {
			ok = false
			r.a.log.Error("bites: panic in an Observer's End; the connection is closed", "panic", v, "stack", string(debug.Stack()),
				"observer", fmt.Sprintf("%T", r.a.obs[i]), "method", r.req.method, "path", r.req.path)
		}
	}()
	r.a.obs[i].End(r.ctxs[i], r.req, *out)
	return true
}

// TraceContext is Options.TraceContext: how the app takes part in W3C Trace Context (ADR 0059).
// The zero value reads none. The trace it reads is what observe.TraceFrom returns.
type TraceContext struct {
	// On reads every request's traceparent and tracestate headers before any Observer's Start and
	// any middleware: a request with a valid traceparent gets a trace with a new span id of its
	// own, which observe.TraceFrom returns. Nothing is added to the answer. observe.AccessLog
	// writes trace_id and span_id when the request has a trace. It costs a scan of the header
	// lines for the two names and, when a trace is found or begun, its encoding in the request's
	// slab (66 bytes and the tracestate), which allocates nothing. False, the zero value, reads
	// none.
	On bool

	// Begin makes a request that arrives with no valid traceparent begin a trace here: a new trace
	// id, a span id, no parent, and the flags 0 (not sampled), so every request has a trace id for
	// its log lines and its outgoing calls. Without it such a request has no trace and an
	// outgoing call carries none, which leaves beginning a trace to the next service. Begin
	// implies On.
	Begin bool
}

// withTraceContext is the option of Options.TraceContext.
func withTraceContext(tc TraceContext, where string) option {
	return func(a *App) {
		a.traceOn, a.traceBegin = true, tc.Begin
		a.custom["trace context"] = true
	}
}

// TraceContext returns the W3C Trace Context setting configured in Options.TraceContext (ADR 0059),
// so a transport module such as modules/grpcbites reads incoming traceparent metadata or begins a
// root trace under the same rule as HTTP routes.
func (a *App) TraceContext() TraceContext {
	if a == nil {
		return TraceContext{}
	}
	return TraceContext{On: a.traceOn, Begin: a.traceBegin}
}

// CallContext returns a child of ctx carrying the app's logger, clock, method and request ID so
// bites.Logger, bites.Now, bites.AddLogAttrs and middleware.RequestIDFrom work in a transport
// module such as modules/grpcbites the way they do in an HTTP handler (ADR 0121). Call the
// returned finish function when the call ends to append any attributes added with bites.AddLogAttrs
// to dst and release the context's link to its parent.
func (a *App) CallContext(ctx context.Context, method, requestID string) (context.Context, func([]slog.Attr) []slog.Attr) {
	if a == nil {
		return ctx, func(dst []slog.Attr) []slog.Attr { return dst }
	}
	info := a.info
	info.Observed = true
	c := reqctx.New(ctx, nil)
	c.SetRequest(&info, &reqctx.Origin{Method: method})
	if requestID != "" {
		c.SetRequestID(requestID)
	}
	return c, func(dst []slog.Attr) []slog.Attr {
		if dst != nil {
			dst = c.AppendLogAttrs(dst)
		}
		c.Finish()
		return dst
	}
}

// beginTrace reads the request's trace context into its context (ADR 0059). The slab is made
// here when it is not yet, so callers size it first with AddSlab.
func (a *App) beginTrace(ex *engine.Exchange) {
	h := ex.Head()
	var tp []byte
	parents, stateLen, states := 0, 0, 0
	for i := range h.Headers {
		hd := &h.Headers[i]
		switch {
		case len(hd.Name) == 11 && foldBytes(hd.Name, "traceparent"):
			tp = hd.Value
			parents++
		case len(hd.Name) == 10 && foldBytes(hd.Name, "tracestate"):
			if len(hd.Value) > 0 {
				stateLen += len(hd.Value)
				states++
			}
		}
	}
	t, ok := traceparent.Fields{}, false
	if parents == 1 {
		t, ok = traceparent.Parse(tp)
	}
	if !ok {
		if !a.traceBegin {
			return
		}
		t = traceparent.Fields{ID: traceparent.NewID()}
		stateLen, states = 0, 0 // a tracestate without a valid traceparent is not carried
	}
	t.Span = traceparent.NewSpan()
	n := traceparent.Len + stateLen
	if states > 1 {
		n += states - 1
	}
	ex.AddSlab(n)
	b := ex.Slab().Reserve(n)
	traceparent.Encode(b, &t)
	if states > 0 {
		w := traceparent.Len
		for i := range h.Headers {
			hd := &h.Headers[i]
			if len(hd.Name) == 10 && len(hd.Value) > 0 && foldBytes(hd.Name, "tracestate") {
				if w > traceparent.Len {
					b[w] = ','
					w++
				}
				w += copy(b[w:], hd.Value)
			}
		}
	}
	ex.Context().SetTrace(unsafe.String(&b[0], len(b)))
}

func foldBytes(b []byte, lower string) bool {
	for i := range len(lower) {
		c := b[i]
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lower[i] {
			return false
		}
	}
	return true
}

// Logger returns the app's logger (the one Options.Logger gave, else slog.Default() as it was when
// the app was made) with the attributes of the request ctx belongs to: request_id when a
// middleware gave the request an id, method, and route, the pattern that matched, when one did.
// request_id and method are the names of the access log (observe.AccessLog), so a line a handler writes
// and the access line of the same request are joined on request_id.
//
// On a Service's life (the ctx its Start receives, and what it derives) it returns the app's logger
// without request attributes. On any other context that is not a request's it returns slog.Default(). It works
// on a context the handler derived and on one kept after the request ended, which still names its
// own request.
//
// It allocates when it is called (the With of the attributes), and a request that does not call
// it pays nothing. Call it once in the handler and keep the logger for its lines.
func Logger(ctx context.Context) *slog.Logger {
	if ctx == nil {
		return slog.Default()
	}
	c := reqctx.Of(ctx)
	if c == nil {
		if a := serviceApp(ctx); a != nil && a.Log != nil {
			return a.Log
		}
		return slog.Default()
	}
	lg, method, route := c.Request()
	if lg == nil {
		lg = slog.Default()
	}
	var buf [3]any
	args := buf[:0]
	if id := c.RequestID(); id != "" {
		args = append(args, slog.String("request_id", id))
	}
	args = append(args, slog.String("method", method))
	if route != "" {
		args = append(args, slog.String("route", route))
	}
	return lg.With(args...)
}

// AddLogAttrs adds attributes to the access log line of the request ctx belongs to (observe.AccessLog,
// ADR 0032), the way a Provider or a middleware does with Request.AddLogAttrs (ADR 0023). A handler
// has only its ctx, so it is how a handler says what the line should carry, such as the id of what
// it changed:
//
//	bites.AddLogAttrs(ctx, slog.Int64("order", o.ID))
//
// The attributes follow the line's own (method, path, status, ...) and those a Provider or a
// middleware added, in the order they were added. It is safe from any goroutine, but a call after the
// line was written adds to nothing. It does nothing on a context that is not a request's, and on an
// app with no Observer, which has no line to carry them. The attributes are copied. A request that
// does not call it pays nothing; one that does pays one allocation for the part of its context that
// holds them and the growth of their slice (ADR 0032).
func AddLogAttrs(ctx context.Context, attrs ...slog.Attr) {
	if ctx == nil || len(attrs) == 0 {
		return
	}
	if c := reqctx.Of(ctx); c != nil {
		c.AddLogAttrs(attrs)
	}
}

// Clock reads the time and schedules a function; the app takes one with Options.Clock so a timeout, a
// heartbeat or an idle limit is tested by moving time forward instead of waiting for it
// (ADR 0027). The machine's clock is the default, and bitetest.NewClock is the one a test moves.
type Clock interface {
	// Now returns the current time.
	Now() time.Time
	// AfterFunc runs f once d has passed, on a goroutine of the clock's choosing; Stop on the
	// Timer it returns cancels a call that has not run.
	AfterFunc(d time.Duration, f func()) Timer
}

// Timer is a pending Clock.AfterFunc: Stop prevents the function from running and reports whether
// it stopped a call that had not run. *time.Timer is one. It is the interface literal itself, so a
// Clock written by an application names it as Timer or as interface{ Stop() bool }.
type Timer = interface{ Stop() bool }
