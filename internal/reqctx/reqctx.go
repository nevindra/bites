// Package reqctx is the context a handler receives, and the Linux watcher that tells it the
// client has gone.
//
// ADR 0016 says the handler's context is cancelled when the connection closes while the handler
// runs and when the handler returns. ADR 0003 prices that at one allocation for the context and
// one for its done channel, made only when someone asks for it. context.WithCancel costs two
// allocations before a handler has done anything, so Ctx is a context of its own.
//
// Ctx implements AfterFunc, the method the context package looks for (context.go afterFuncer).
// Without it every context.WithCancel or WithTimeout a handler derives from Ctx starts a goroutine
// that waits on Done; with it the derived context registers a callback here and nothing runs.
//
// The first Done or AfterFunc call arms the connection's Watch (the epoll registration in
// watcher_linux.go); a handler that never looks at its context pays nothing. Finish, called when
// the handler returns, cancels, disarms, and lets go of the Watch, so a Ctx a handler kept after
// its request (ADR 0008 allows that) can never reach the connection or a later request.
//
// A Ctx is made for each request and never pooled, so one a handler kept (ADR 0008) only adds to
// its own AddLogAttrs list, which nobody reads once the line is written.
//
// context.Cause: the context package finds a cause through an unexported key that only its own
// types answer, so context.Cause(c) on a Ctx returns c.Err() (context.Canceled), not
// ErrClientGone. Use (*Ctx).Cause for the cause.
package reqctx

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/nevindra/bites/internal/clock"
	"github.com/nevindra/bites/internal/idgen"
)

// ErrClientGone is the cancel cause when the client disconnects.
var ErrClientGone = errors.New("bites: client disconnected")

// Watch is implemented by the engine's per-connection state. Arm is called at most once per Ctx,
// the first time anyone calls Done() or AfterFunc on it; from then until Disarm, the engine must
// call c.Cancel(ErrClientGone) if the client disconnects. Disarm is called when the Ctx finishes.
type Watch interface {
	Arm(c *Ctx)
	Disarm()
}

// The values of Ctx.state.
const (
	stCanceled    = 1  // cancelled, Err is context.Canceled, the cause is in Ctx.cause
	stDeadline    = 2  // cancelled, Err is context.DeadlineExceeded, the cause is in Ctx.cause
	stFinished    = 3  // Finish cancelled a context nobody looked at: Err and Cause are context.Canceled
	stDone        = 3  // the mask of the three above: nonzero once cancelled
	stLooked      = 4  // the done channel was made or an AfterFunc registered (look): Finish takes the locks
	stArmed       = 8  // someone asked for arming (arm), which only follows a look
	stExternalDue = 16 // due holds a tick owned by an external timer (bites.Timeout), ignored by Expire
	stDeadlineExt = 32 // ext holds an explicit time.Time deadline (for timeouts past DueMaxMillis)
)

// DueMask and DueFired encode Ctx.due: a tick in the low 31 bits, and the top bit set once the
// deadline fired.
const (
	DueMask  = 1<<31 - 1
	DueFired = 1 << 31
)

var closedchan = func() chan struct{} {
	c := make(chan struct{})
	close(c)
	return c
}()

// Ctx is one request's context. See the package comment. Pointer-bearing fields come first so the
// GC stops scanning at the end of reqID's pointer word, skipping the mutexes, atomics and flags.
type Ctx struct {
	parent context.Context
	cause  error
	done   unsafe.Pointer // the chan struct{} made on first Done, read and written atomically (loadDone, storeDone)
	ext    *ctxExt        // what AfterFunc and a cancellable parent need, made by the first of them
	w      Watch
	app    *App
	origin *Origin

	// trace is the request's W3C trace context as the root package encodes it (trace.go), "" when
	// it has none. It is the request's own memory (its slab, or a string of its own), never the
	// engine's buffer, so a Ctx kept after its request keeps it (ADR 0008). It is set before the
	// handler runs, by the framework or an Observer's Start, and read afterwards.
	trace string
	// reqID is what RequestIDFrom answers from, set before the handler runs; it is a string of the
	// request's own slab so a Ctx kept after its request answers with its own id (ADR 0008).
	reqID string

	// Non-pointer tail: never scanned by the GC.
	mu  sync.Mutex // guards ext and the transition to cancelled
	wmu sync.Mutex // serialises Arm, Disarm and Finish so Disarm never races an Arm in flight
	// state holds, in its low two bits, 0 while live and once cancelled stCanceled,
	// stDeadline (cause says why) or stFinished (Finish's fast path: the cause is
	// context.Canceled and is not written); stLooked once the done channel was made or an
	// AfterFunc registered; and stArmed once someone asked for the Watch to be armed. cause is written before the cancelled state is stored, and is read
	// only once state says stCanceled or stDeadline.
	state atomic.Uint32
	// due is the engine's watchdog tick the request is due at (SetDue), 0 when it has no
	// deadline, or DueFired with the tick it fired at.
	due       atomic.Uint32
	parentRun bool // parent can be cancelled (parent.Done() != nil), fixed at New
	armedW    bool // w.Arm ran (under wmu)
	finished  bool // under wmu
}

// App is what a request's context knows of its app: the logger, the clock and the generator of
// identifiers (ADR 0109). The framework keeps one for each app and a request points at it, so the
// Ctx holds one pointer for all.
type App struct {
	Log   *slog.Logger
	Clock clock.Clock
	IDs   *idgen.Gen
	Epoch time.Time // the engine server's start time on Clock, used to decode Ctx.due into a Deadline
	// Observed is true when the app has an Observer, the only reader of the attributes AddLogAttrs
	// keeps: without one a request has no line to carry them and AddLogAttrs keeps nothing.
	Observed bool
	// Owner is the *bites.App these are of, which only package bites reads (ADR 0079): what a
	// store used with a context of the app is checked against.
	Owner any
}

// Origin is the method a request came with and the pattern of the route it matched ("" before
// the match or when none did), as a request's logger names them. The framework keeps one for each
// method of each route, made at Registration, so a request points at it instead of holding two
// strings of its own: the Ctx stays in a smaller size class. It is never changed once a Ctx
// points at it.
type Origin struct {
	Method, Route string
}

// SetRequestID records the id a middleware gave the request.
func (c *Ctx) SetRequestID(id string) { c.reqID = id }

// RequestID is what SetRequestID recorded, or "".
func (c *Ctx) RequestID() string { return c.reqID }

// SetRequest records the request's app and origin.
func (c *Ctx) SetRequest(app *App, o *Origin) { c.app, c.origin = app, o }

// SetOrigin records the request's origin once its route matched.
func (c *Ctx) SetOrigin(o *Origin) { c.origin = o }

// Request returns what SetRequest and SetOrigin recorded: the logger (nil when none), the method
// and the route pattern ("" for either when none was recorded).
func (c *Ctx) Request() (log *slog.Logger, method, route string) {
	if c.app != nil {
		log = c.app.Log
	}
	if o := c.origin; o != nil {
		return log, o.Method, o.Route
	}
	return log, "", ""
}

// App is what SetRequest recorded of the request's app, or nil.
func (c *Ctx) App() *App { return c.app }

// Clock is the clock of the request's app, or nil when SetRequest recorded none.
func (c *Ctx) Clock() clock.Clock {
	if c.app != nil {
		return c.app.Clock
	}
	return nil
}

// IDs is the identifier generator of the request's app, or nil when SetRequest recorded none.
func (c *Ctx) IDs() *idgen.Gen {
	if c.app != nil {
		return c.app.IDs
	}
	return nil
}

// SetTrace records the request's encoded trace context.
func (c *Ctx) SetTrace(s string) { c.trace = s }

// Trace is what SetTrace recorded, or "".
func (c *Ctx) Trace() string { return c.trace }

// AddLogAttrs adds attrs to the access log line of this request, which reads them with LogAttrs
// when the line is written. They are kept in the lazily made ext, so a request that never calls it
// pays nothing (nor does one of an app without an Observer, which has no line to carry them), and one that does pays that one allocation and the slice's growth. A Ctx is made
// for one request and never pooled, so one kept after its request only adds to its own ext, which
// nobody reads any more (ADR 0008). The attributes are copied.
func (c *Ctx) AddLogAttrs(attrs []slog.Attr) {
	if len(attrs) == 0 || c.app == nil || !c.app.Observed {
		return
	}
	c.mu.Lock()
	e := c.extLocked()
	e.attrs = append(e.attrs, attrs...)
	c.mu.Unlock()
}

// AppendLogAttrs appends the attributes AddLogAttrs kept to dst, in the order they were added, and
// returns the result as append does; the slice is the caller's own.
func (c *Ctx) AppendLogAttrs(dst []slog.Attr) []slog.Attr {
	c.mu.Lock()
	if c.ext != nil {
		dst = append(dst, c.ext.attrs...)
	}
	c.mu.Unlock()
	return dst
}

// ctxExt is the part of a Ctx most requests never use: a handler that registers no AfterFunc (and
// derives no WithCancel or WithTimeout context from it) under a parent that cannot be cancelled,
// and adds no log attribute, never makes one, so every request's Ctx is smaller by its size (ADR 0003). Guarded by Ctx.mu.
type ctxExt struct {
	// first is the first AfterFunc's node, held here so the usual one (a derived context, a
	// mounted net/http handler) needs no node and no slice of its own; later ones go to callbacks.
	first      afterNode
	firstUsed  bool
	callbacks  []*afterNode
	stopParent func() bool
	linked     bool        // the parent registration was attempted
	attrs      []slog.Attr // AddLogAttrs: what a handler added to its request's access log line
	deadline   time.Time   // explicit deadline when Timeout exceeds DueMaxMillis
}

// extLocked returns c.ext, making it first. c.mu is held.
func (c *Ctx) extLocked() *ctxExt {
	if c.ext == nil {
		c.ext = new(ctxExt)
	}
	return c.ext
}

func (c *Ctx) loadDone() chan struct{} {
	p := atomic.LoadPointer(&c.done)
	if p == nil {
		return nil
	}
	return *(*chan struct{})(unsafe.Pointer(&p))
}

func (c *Ctx) storeDone(d chan struct{}) {
	atomic.StorePointer(&c.done, *(*unsafe.Pointer)(unsafe.Pointer(&d)))
}

type afterNode struct {
	f       func()
	settled bool // run or stopped, under Ctx.mu
}

// New returns the context for one request: exactly one allocation. parent supplies Value lookups
// and its own cancellation (server shutdown); w may be nil.
func New(parent context.Context, w Watch) *Ctx {
	if parent == nil {
		parent = context.Background()
	}
	return &Ctx{parent: parent, parentRun: parent.Done() != nil, w: w}
}

// Deadline returns the earlier of this request's deadline (from Limits.HandlerTimeout or
// bites.Timeout) and its parent context's deadline, anchored to time.Now() so stdlib context
// derivation (context.WithTimeout, time.Until) works under both real and fake clocks.
func (c *Ctx) Deadline() (time.Time, bool) {
	var dl time.Time
	var ok bool
	if w := c.due.Load(); w != 0 && c.app != nil && !c.app.Epoch.IsZero() {
		nowMs := uint32(clock.Since(c.app.Clock, c.app.Epoch)/time.Millisecond) & DueMask
		dueMs := w & DueMask
		diff := (dueMs - nowMs) & DueMask
		var delta time.Duration
		if diff >= 1<<30 {
			delta = -time.Duration((nowMs-dueMs)&DueMask) * time.Millisecond
		} else {
			delta = time.Duration(diff) * time.Millisecond
		}
		dl, ok = time.Now().Add(delta), true
	} else if c.state.Load()&stDeadlineExt != 0 {
		c.mu.Lock()
		if c.ext != nil && !c.ext.deadline.IsZero() {
			dl, ok = c.ext.deadline, true
		}
		c.mu.Unlock()
	}
	if pdl, pok := c.parent.Deadline(); pok && (!ok || pdl.Before(dl)) {
		return pdl, true
	}
	return dl, ok
}

func (c *Ctx) Value(key any) any {
	if key == (selfKey{}) {
		return c
	}
	return c.parent.Value(key)
}

// selfKey makes Value answer with the Ctx itself, so that Of finds it through a context derived
// from it with WithValue or WithCancel, whose own Cause would hide the request's (ADR 0016).
type selfKey struct{}

// Of returns the request context ctx is or derives from, or nil.
func Of(ctx context.Context) *Ctx {
	c, _ := ctx.Value(selfKey{}).(*Ctx)
	return c
}

// Err returns context.Canceled after any cancel, and context.DeadlineExceeded when the cause is
// that. A cancelled parent is noticed here too, so Err and Done agree even before the parent link
// exists.
func (c *Ctx) Err() error {
	if err := c.stateErr(); err != nil {
		c.awaitDone()
		return err
	}
	if c.parentRun && c.parent.Err() != nil {
		c.Cancel(context.Cause(c.parent))
		err := c.stateErr()
		c.awaitDone()
		return err
	}
	return nil
}

// awaitDone returns once the done channel, if one was made, is closed. It is called after state
// says cancelled, which Cancel stores just before it closes the channel: Err must not answer
// non-nil while Done is still open.
func (c *Ctx) awaitDone() {
	if d := c.loadDone(); d != nil {
		<-d
	}
}

func (c *Ctx) stateErr() error {
	switch c.state.Load() & stDone {
	case 0:
		return nil
	case stDeadline:
		return context.DeadlineExceeded
	}
	return context.Canceled
}

// Cause returns why the context was cancelled: ErrClientGone, the parent's cause, the cause given
// to Cancel, or context.Canceled from Finish. It is nil while the context is live.
func (c *Ctx) Cause() error {
	s := c.state.Load()
	if s&stDone == 0 {
		if c.Err() == nil {
			return nil
		}
		s = c.state.Load()
	}
	c.awaitDone()
	if s&stDone == stFinished {
		return context.Canceled
	}
	return c.cause
}

// Done returns the channel closed on cancellation. It is made on first use (one allocation) and
// arms the Watch.
func (c *Ctx) Done() <-chan struct{} {
	if d := c.loadDone(); d != nil {
		return d
	}
	c.noticeParent()
	c.mu.Lock()
	d := c.loadDone()
	if d == nil {
		if c.look() {
			d = make(chan struct{})
		} else {
			d = closedchan
		}
		c.storeDone(d)
	}
	c.mu.Unlock()
	c.arm()
	return d
}

// AfterFunc arranges for f to run in its own goroutine once c is cancelled, as context.AfterFunc
// does; if c is already cancelled f runs at once. stop reports whether it prevented f from running.
func (c *Ctx) AfterFunc(f func()) (stop func() bool) {
	c.noticeParent()
	c.mu.Lock()
	if !c.look() {
		c.mu.Unlock()
		go f()
		return func() bool { return false }
	}
	e := c.extLocked()
	var n *afterNode
	if !e.firstUsed {
		e.firstUsed = true
		n = &e.first
		n.f = f
	} else {
		n = &afterNode{f: f}
		e.callbacks = append(e.callbacks, n)
	}
	c.mu.Unlock()
	c.arm()
	return func() bool { return c.stopNode(n) }
}

// noticeParent cancels c now when its parent is cancelled already, before Done or AfterFunc
// would hand out an open channel or queue f behind a parent link that answers later.
func (c *Ctx) noticeParent() {
	if c.parentRun {
		c.Err()
	}
}

// look marks c as looked at (stLooked), so Finish takes its slow path, which closes the done
// channel and runs the AfterFunc callbacks; it reports false when c is cancelled already. c.mu is
// held, so the only change to state that can race it is Finish's fast path, from 0 to stFinished,
// and a CAS that loses to it sees the cancellation on the next load.
func (c *Ctx) look() bool {
	for {
		s := c.state.Load()
		if s&stDone != 0 {
			return false
		}
		if s&stLooked != 0 || c.state.CompareAndSwap(s, s|stLooked) {
			return true
		}
	}
}

func (c *Ctx) stopNode(n *afterNode) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if n.settled {
		return false
	}
	n.settled = true
	n.f = nil  // let go of what f holds: the node may live as long as c
	e := c.ext // not nil: n is in it
	if n == &e.first {
		return true
	}
	for i, x := range e.callbacks {
		if x == n {
			last := len(e.callbacks) - 1
			e.callbacks[i] = e.callbacks[last]
			e.callbacks[last] = nil
			e.callbacks = e.callbacks[:last]
			break
		}
	}
	return true
}

// arm links the parent's cancellation and arms the Watch, each at most once, and only now that
// somebody is looking at the context.
func (c *Ctx) arm() {
	if c.parentRun {
		c.linkParent()
	}
	for {
		s := c.state.Load()
		if s&(stDone|stArmed) != 0 {
			return
		}
		if c.state.CompareAndSwap(s, s|stArmed) {
			break
		}
	}
	c.wmu.Lock()
	if !c.finished && c.w != nil && c.state.Load()&stDone == 0 {
		c.w.Arm(c)
		c.armedW = true
	}
	c.wmu.Unlock()
}

func (c *Ctx) linkParent() {
	c.mu.Lock()
	if c.state.Load()&stDone != 0 || (c.ext != nil && c.ext.linked) {
		c.mu.Unlock()
		return
	}
	c.extLocked().linked = true
	c.mu.Unlock()
	// context.AfterFunc takes the parent's lock, so it runs outside c.mu.
	stop := context.AfterFunc(c.parent, func() { c.Cancel(context.Cause(c.parent)) })
	c.mu.Lock()
	if c.state.Load()&stDone != 0 {
		c.mu.Unlock()
		stop()
		return
	}
	c.ext.stopParent = stop
	c.mu.Unlock()
}

// Cancel cancels with cause; the first cause wins. A nil cause means context.Canceled. Safe from
// any goroutine and idempotent.
func (c *Ctx) Cancel(cause error) {
	if cause == nil {
		cause = context.Canceled
	}
	st := uint32(stCanceled)
	if cause != context.Canceled && errors.Is(cause, context.DeadlineExceeded) {
		st = stDeadline
	}
	c.mu.Lock()
	if c.state.Load()&stDone != 0 {
		c.mu.Unlock()
		return
	}
	// Written before the state that lets it be read. Under c.mu, state changes only by arm's
	// stArmed (a CAS that failed for it is tried again) and Finish's fast path from 0 to
	// stFinished, after which nobody had looked and there is nothing to close or run; the cause
	// written here is then never read.
	c.cause = cause
	for {
		s := c.state.Load()
		if s&stDone != 0 {
			c.mu.Unlock()
			return
		}
		if c.state.CompareAndSwap(s, s|st) {
			break
		}
	}
	if d := c.loadDone(); d != nil {
		close(d)
	}
	var cbs []*afterNode
	var first func()
	var stop func() bool
	if e := c.ext; e != nil {
		if e.firstUsed && !e.first.settled {
			e.first.settled = true
			first, e.first.f = e.first.f, nil
		}
		cbs, e.callbacks = e.callbacks, nil
		for _, n := range cbs {
			n.settled = true
		}
		stop, e.stopParent = e.stopParent, nil
	}
	c.mu.Unlock()

	if first != nil {
		go first()
	}
	for _, n := range cbs {
		go n.f()
	}
	if stop != nil {
		stop()
	}
}

// Finish is called by the engine when the handler has returned. It cancels with context.Canceled
// if not yet cancelled, disarms the Watch if armed, and drops the Watch and the parent link, so a
// kept Ctx can never touch the connection or a later request (ADR 0008).
//
// A context nobody looked at (no done channel, no AfterFunc, so never armed and never linked to
// its parent) and nobody cancelled, the usual one, is finished by one CAS of state from 0 to
// stFinished, with no lock: there is nothing to close, run or disarm. Every way of looking sets
// stLooked under c.mu first (look), and arm runs only after it, so once the CAS succeeds nobody
// can arm the Watch, and a later Done, AfterFunc or Cancel sees the context cancelled.
func (c *Ctx) Finish() {
	if c.state.CompareAndSwap(0, stFinished) {
		c.w = nil // no arm can be running or come: see above
		return
	}
	c.Cancel(context.Canceled)
	c.wmu.Lock()
	c.finished = true
	w := c.w
	armed := c.armedW
	c.w = nil
	c.armedW = false
	c.wmu.Unlock()
	if armed {
		w.Disarm()
	}
}

// SetDue records the time at which the request's deadline passes, as the engine's watchdog counts
// it (engine due.go): a millisecond within DueMask, nonzero.
func (c *Ctx) SetDue(t uint32) { c.due.Store(t) }

// SetExternalDue records a deadline millisecond owned by an external timer (bites.Timeout), so
// Deadline() returns it with zero allocations while the engine watchdog's Expire skips it.
func (c *Ctx) SetExternalDue(t uint32) {
	for {
		s := c.state.Load()
		if s&stExternalDue != 0 || c.state.CompareAndSwap(s, s|stExternalDue) {
			break
		}
	}
	c.due.Store(t)
}

// ClearExternalDue clears an external deadline previously recorded by SetExternalDue or SetDeadline.
func (c *Ctx) ClearExternalDue() {
	c.due.Store(0)
	for {
		s := c.state.Load()
		if s&(stExternalDue|stDeadlineExt) == 0 {
			return
		}
		if s&stDeadlineExt != 0 {
			c.mu.Lock()
			if c.ext != nil {
				c.ext.deadline = time.Time{}
			}
			c.mu.Unlock()
		}
		if c.state.CompareAndSwap(s, s&^(stExternalDue|stDeadlineExt)) {
			return
		}
	}
}

// SetDeadline records an explicit time.Time deadline for timeouts longer than DueMaxMillis.
func (c *Ctx) SetDeadline(t time.Time) {
	c.mu.Lock()
	c.extLocked().deadline = t
	c.mu.Unlock()
	for {
		s := c.state.Load()
		if s&stDeadlineExt != 0 || c.state.CompareAndSwap(s, s|stDeadlineExt) {
			return
		}
	}
}

// EndDue ends the deadline SetDue recorded and returns what the word held: DueFired with the
// millisecond it fired at when the watchdog cancelled the context first, else the due time or 0.
func (c *Ctx) EndDue() uint32 { return c.due.Swap(0) }

// Expire is the watchdog's look at c at millisecond now: when c's deadline has passed it marks it
// fired and cancels c with context.DeadlineExceeded. It returns the due time of a deadline still to
// pass, 0 when there is none. The mark is a CAS, so it either comes before EndDue, which then sees
// it, or loses to it and nothing is cancelled.
func (c *Ctx) Expire(now uint32) (due uint32) {
	// due is read before the flag: SetExternalDue sets the flag first, so a due of its own is never
	// seen without it. The other way round, one set between the two reads was taken for the engine's.
	w := c.due.Load()
	switch {
	case w == 0 || w&DueFired != 0:
		return 0
	case c.state.Load()&stExternalDue != 0:
		return 0
	case (now-w)&DueMask >= 1<<30: // not yet: a due time ahead reads as a large difference
		return w
	}
	if c.due.CompareAndSwap(w, DueFired|now&DueMask) {
		c.Cancel(context.DeadlineExceeded)
	}
	return 0
}
