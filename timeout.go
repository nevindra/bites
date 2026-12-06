package bites

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nevindra/bites/internal/clock"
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
		case c.timeoutSet:
			c.refuse("Timeout is given twice: a route has one deadline, so keep the one you want")
		default:
			c.timeoutSet = true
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
		dl.st.Store(0)
		dl.ctx = req.run.ex.Context()
		dl.arm(d)
		returned := false
		defer func() {
			if !returned { // a panic: nothing is waiting for the timer any more
				dl.timer.Stop()
			}
		}()
		res := next.Call(ctx)
		returned = true
		if dl.st.CompareAndSwap(deadlineArmed, deadlineDone) {
			if dl.timer.Stop() && dl.reusable {
				dl.ctx = nil
				pool.Put(dl)
			}
			return res, nil
		}
		// The deadline passed first. The handler has returned now.
		ran := d + time.Duration(a.clk.Now().UnixNano()-dl.at.Load())
		if st := res.Status(); st >= 200 && st < 400 && !res.stream {
			// A success is kept: the work is done, and a 503 would make the client retry it
			// (ADR 0032, design review 2026-12-06 item 22).
			a.log.Warn("bites: a handler returned a success after its Timeout; the answer was kept because the work is done",
				"method", req.Method(), "path", req.Path(), "timeout", d, "ran", ran, "status", st, "request_id", req.RequestID())
			return res, nil
		}
		if ran > 2*d {
			a.log.Warn("bites: a handler returned long after its Timeout",
				"method", req.Method(), "path", req.Path(), "timeout", d, "ran", ran, "request_id", req.RequestID())
		}
		return problemResponse(503, "the request did not finish in time"), nil
	})}
}

// defaultHandlerTimeout gives a typed route that states no Timeout the app's Limits.HandlerTimeout,
// outermost among the route's middleware so it bounds them and the handler (design review
// 2026-12-06 item 35). A route with a body gets the time of its body on top, which is its own BodyTimeout:
// the body is read inside the chain, and a slow upload is the body timeout's to cut, not the
// handler's. The middleware has no Describe: the 503
// is not listed on every route of the API document, as the drain's and a Concurrency limit's are
// not.
func (a *App) defaultHandlerTimeout(cfg *routeConfig, in *inputPlan) {
	if cfg.timeoutSet || cfg.noDefaultTimeout {
		return
	}
	d := a.limits.HandlerTimeout
	if in.body != nil {
		d += cfg.bodyTimeout
	}
	m := newTimeout(d).(timeoutMiddleware).f
	cfg.mw = append([]Middleware{m}, cfg.mw...)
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
