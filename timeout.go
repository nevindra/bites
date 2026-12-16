package bites

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nevindra/bites/internal/clock"
	"github.com/nevindra/bites/internal/engine"
	"github.com/nevindra/bites/internal/reqctx"
)

// Timeout ends the handler's context after d and answers the route 503 unless the handler returned a success (ADR 0032, ADR 0049):
//
//	r.Get("/report", report, bites.Timeout(2*time.Second))
//
// It is a RouteOption, given to a route; to give one to several routes keep it in a
// []bites.RouteOption and pass it to each with opts.... The API document states the 503 on the
// route. It is a middleware inside, run at the place the option has among the route's Use options,
// so the time it bounds is that of what comes after it: the other middleware given after it, the
// route's Providers and the handler. A request no route matched (a 404, a preflight) has no
// timeout: the app's own deadlines are Options.Limits.
//
// When the rest of the chain has not returned after d, measured on the app's clock with
// AfterFunc (so a test moves bitetest.Clock instead of waiting), the request's context is
// cancelled with context.DeadlineExceeded as its cause, and the route keeps waiting. The
// handler is never abandoned: Go cannot stop a goroutine, and answering while it still runs
// would put a second goroutine on the request and write a response while the handler might
// still act (ADR 0009). When the handler returns, a success it returned (a 2xx or 3xx value) is
// kept and the overrun is logged at Warn every time, because the work is done and a 503 would
// make the client retry it. Anything else it returned (an error, a 4xx, a Stream) is replaced by
// a 503 problem+json and dropped; a handler that ignores its context is therefore late, visibly.
// One that ran more than twice the deadline is logged at Warn with how long it ran. A handler that returns before the deadline is not affected, and
// the timer is stopped.
//
// The context is the request's own: cancelling it also reaches a Provider's work and any
// middleware inside the deadline, and the middleware outside it if it keeps using ctx after Call,
// all of which is the intent of a deadline. An earlier cancellation (the client left) wins and
// stays the cause; then the 503 is written to nobody.
//
// A route that returns a Stream or Events is refused a Timeout (ADR 0030): its function runs after
// every middleware has returned, so the deadline could bound only the time to produce the stream,
// and Limits.HandlerTimeout does that. A stream that must end by a time ends itself on its context
// or its own timer.
//
// It allocates nothing for a request that finishes in time after the first: the timer, its
// callback and its state are reused. d must be positive and a route is given one Timeout; both
// are refused at Registration, naming the route.
func Timeout(d time.Duration) RouteOption {
	return func(c *routeConfig) {
		switch {
		case d <= 0:
			c.refuse("Timeout(%v) is not a deadline: give a positive duration such as 2*time.Second", d)
		case c.timeoutSet && c.timeoutDepth == c.depth:
			c.refuse("Timeout is given twice: a route has one deadline, so keep the one you want")
		case c.timeoutSet:
			c.mw[c.timeoutMWIdx] = newTimeout(d)
			c.timeoutDepth = c.depth
		default:
			c.timeoutSet = true
			c.timeoutDepth = c.depth
			c.timeoutMWIdx = len(c.mw)
			c.mw = append(c.mw, newTimeout(d))
		}
	}
}

// newTimeout is the middleware a Timeout option adds to its route.
func newTimeout(d time.Duration) Middleware {
	var pool sync.Pool
	return timeoutMiddleware{MiddlewareFunc(func(ctx context.Context, req Request, next Next) (Response, error) {
		a := req.run.a
		dl, _ := pool.Get().(*deadline)
		if dl == nil || dl.clk != a.clk {
			dl = newDeadline(a.clk)
		}
		ex := req.run.ex
		dl.st.Store(0)
		dl.ctx = ex.Context()
		ex.SetExternalDeadline(d)
		dl.arm(d)
		returned := false
		defer func() {
			if !returned { // a panic: nothing is waiting for the timer any more
				ex.ClearExternalDeadline()
				dl.timer.Stop()
			}
		}()
		res := next.Call(ctx)
		returned = true
		ex.ClearExternalDeadline()
		if dl.st.CompareAndSwap(deadlineArmed, deadlineDone) {
			if dl.timer.Stop() && dl.reusable {
				dl.ctx = nil
				pool.Put(dl)
			}
			return res, nil
		}
		// The deadline passed first. The handler has returned now.
		ran := d + time.Duration(a.clk.Now().UnixNano()-dl.at.Load())
		if a.lateKept(req.Method(), req.Path(), req.RequestID(), d, ran, res.Status(), res.stream) {
			return res, nil
		}
		return problemResponse(503, timeoutDetail), nil
	})}
}

// timeoutDetail is the detail of the 503 a deadline answers.
const timeoutDetail = "the request did not finish in time"

// lateKept applies the rules of a deadline that passed before the handler returned, to what the
// route answered (status, and whether it is a stream), and logs what it decided. It reports true
// when the answer is kept: a success, since the work is done and a 503 would make the client retry
// it (ADR 0032, design review 2026-12-06 item 22). Anything else is to become the 503, and one that
// ran more than twice its deadline is logged.
func (a *App) lateKept(method, path, reqID string, d, ran time.Duration, status int, stream bool) bool {
	if status >= 200 && status < 400 && !stream {
		a.log.Warn("bites: a handler returned a success after its Timeout; the answer was kept because the work is done",
			"method", method, "path", path, "timeout", d, "ran", ran, "status", status, "request_id", reqID)
		return true
	}
	if ran > 2*d {
		a.log.Warn("bites: a handler returned long after its Timeout",
			"method", method, "path", path, "timeout", d, "ran", ran, "request_id", reqID)
	}
	return false
}

// defaultHandlerTimeout gives a typed route that states no Timeout the app's Limits.HandlerTimeout
// (design review 2026-12-06 item 35). A route with a body gets the time of its body on top, which
// is its own BodyTimeout: the body is read inside the route, and a slow upload is the body
// timeout's to cut, not the handler's. It bounds the route's middleware, its Providers and the
// handler, as the outermost of the route's middleware would, and has no Describe: the 503 is not
// listed on every route of the API document, as the drain's and a Concurrency limit's are not.
//
// It is held by the engine and not by a timer of each request (internal/engine/due.go, ADR 0003):
// the request stores the millisecond it is due at in its context, and one watchdog of the engine,
// armed for the earliest due time in flight, cancels the context of a request past it. A route
// with no middleware keeps the path of one. The deadline never fires early; it fires on time, or
// late by at most dueTick when several pass within dueTick of each other. A deadline longer than
// the engine counts (engine.DueMaxMillis, about six days) is the exact middleware of Timeout
// instead.
func (a *App) defaultHandlerTimeout(rt *route, cfg *routeConfig, in *inputPlan) {
	if cfg.timeoutSet || cfg.noDefaultTimeout {
		return
	}
	d := a.limits.HandlerTimeout
	if in.body != nil {
		d += cfg.bodyTimeout
	}
	if ms := (d + time.Millisecond - 1) / time.Millisecond; ms <= engine.DueMaxMillis {
		rt.due, rt.dueD = uint32(ms), d
		return
	}
	m := newTimeout(d).(timeoutMiddleware).f
	cfg.mw = append([]Middleware{m}, cfg.mw...)
}

// dueTick is the least time between two wakes of the engine's watchdog: an eighth of
// Limits.HandlerTimeout, at most one second and at least a millisecond. A burst of deadlines then
// costs at most one walk of the connections a dueTick, and one of them fires at most an eighth of
// HandlerTimeout late, a second for the default 30 s.
func (a *App) dueTick() time.Duration {
	return min(time.Second, max(a.limits.HandlerTimeout/8, time.Millisecond))
}

// endDueDirect ends the default deadline of a route served with no middleware, which has written
// its answer into the engine's buffer: past the deadline, a success is kept and anything else is
// replaced by the 503 (lateKept).
func (a *App) endDueDirect(ex *engine.Exchange, rt *route) {
	late, ago := ex.EndDue()
	if !late {
		return
	}
	p := ex.Pending()
	h := ex.Head()
	if !a.lateKept(internMethod(h.Method, nil), string(h.Path), ex.RequestID(), rt.dueD, rt.dueD+ago, p.Status(), p.Streaming()) {
		problem(ex, 503, timeoutDetail)
	}
}

// timeoutMiddleware is the Middleware of a Timeout option. It declares the 503 it answers when the deadline
// passes, so every route behind it states that answer in the API document (ADR 0069).
type timeoutMiddleware struct{ f MiddlewareFunc }

func (m timeoutMiddleware) Serve(ctx context.Context, req Request, next Next) (Response, error) {
	return m.f(ctx, req, next)
}

func (timeoutMiddleware) Describe() MiddlewareInfo {
	return MiddlewareInfo{Name: "Timeout", Answers: []int{503}}
}

const (
	deadlineArmed = iota
	deadlineDone  // the chain returned first
	deadlineFired // the timer won
)

// deadline is one request's timer and its state. It is reused while a request ends in time and
// Stop reports the callback will never run; one whose callback might still be running is left to
// the garbage collector, so a late callback can never touch a later request's.
type deadline struct {
	clk      clock.Clock
	timer    clock.Timer
	reusable bool // the timer can be re-armed in place
	st       atomic.Uint32
	at       atomic.Int64 // clk.Now() in nanoseconds when the callback ran
	ctx      *reqctx.Ctx
	fire     func()
}

func newDeadline(clk clock.Clock) *deadline {
	dl := &deadline{clk: clk}
	dl.fire = dl.expire
	return dl
}

func (dl *deadline) arm(d time.Duration) {
	if dl.timer != nil {
		if r, ok := dl.timer.(clock.Resetter); ok {
			r.Reset(d)
			return
		}
	}
	dl.timer = dl.clk.AfterFunc(d, dl.fire)
	_, dl.reusable = dl.timer.(clock.Resetter)
}

// expire is the timer's callback. The time is stored before the race is decided, so a reader
// that lost the race sees it.
func (dl *deadline) expire() {
	dl.at.Store(dl.clk.Now().UnixNano())
	if dl.st.CompareAndSwap(deadlineArmed, deadlineFired) {
		dl.ctx.Cancel(context.DeadlineExceeded)
	}
}
