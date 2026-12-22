package realtime

import (
	"errors"
	"log/slog"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/internal/clock"
	"github.com/nevindra/bites/internal/engine"
	"github.com/nevindra/bites/internal/jsoncodec"
	"github.com/nevindra/bites/internal/realtimehook"
)

// topic is one key of a Topics: the Sockets, the event readers and the functions of Listen that
// one published message reaches (ADR 0047, ADR 0038). PublishLocal encodes and frames the message
// once for the Sockets and once for the readers and queues the same bytes on every one of them; a
// Socket leaves every topic it is in when it closes, so nothing of the application's leaks a
// closed socket. Every Socket of a topic must be a Socket[Out] of the same app, and so must every
// reader's stream: the first one's encoder is used.
type topic[Out any] struct {
	ts   *Topics[Out]
	key  string
	name string // the prefix and the key: the name on the broker

	mu      sync.RWMutex
	subs    map[*engine.WS]*realtimehook.Socket
	skips   map[*engine.WS]func(Out) bool // SubscribeUnless's functions, only for the Sockets that have one
	fns     map[*listener[Out]]struct{}
	readers map[*engine.EventQueue]*realtimehook.Events
	leaveFn func(*engine.WS)
	snap    atomic.Pointer[topicSnap[Out]] // immutable copy-on-write snapshot for lock-free publishLocal
	onEmpty func()                         // the family's: called when the last Socket, reader or function leaves

	// order is held while one message is queued on every Socket and reader, and over nothing else,
	// so two Publish calls at once reach all of them in one order (ADR 0047). It is taken with no
	// other lock of the topic held, and nothing under it blocks or calls the application.
	order sync.Mutex

	lmu    sync.Mutex // guards stop and failed: the topic listens to the broker while it has a subscriber
	stop   func()
	failed *atomic.Bool // set by the Fail of the subscription stop ends

	delay      time.Duration // guarded by mu: the last wait before subscribing again for Listen, 0 at first
	clk        clock.Clock   // guarded by mu: app clock captured from a Socket or EventStream, nil until seen
	retryTimer clock.Timer   // guarded by mu: pending retryListeners timer, stopped when listeners leave or topic stops
}

// The waits before a key that only Listen holds is subscribed again after its broker ended the
// subscription: they double from the first to the most, and start over once a subscription has
// lasted the most. Variables so a test need not wait.
var (
	resubscribeFirst = 100 * time.Millisecond
	resubscribeMost  = 10 * time.Second
)

// listener is one function Listen added; its address is its identity, so the same function
// listened to twice is two listeners, each stopped by its own stop.
type listener[Out any] struct{ fn func(Out) }

// topicSnap is an immutable copy-on-write snapshot rebuilt lazily after membership changes so
// steady-state publishLocal reads subscribers lock-free without map iteration.
type topicSnap[Out any] struct {
	ws      []*engine.WS
	skip    []func(Out) bool // non-nil only when at least one subscriber has SubscribeUnless
	first   *realtimehook.Socket
	readers []*engine.EventQueue
	ev      *realtimehook.Events
	hasFns  bool
}

type skipBuf struct {
	ws []*engine.WS
}

func (t *topic[Out]) log() *slog.Logger { return t.ts.o.Log }

// clockLocked returns the topic's app clock if one has been seen, else the real clock. Caller holds mu.
func (t *topic[Out]) clockLocked() clock.Clock {
	if t.clk != nil {
		return t.clk
	}
	return clock.Real()
}

func (t *topic[Out]) leave() func(*engine.WS) {
	if t.leaveFn == nil {
		t.leaveFn = func(w *engine.WS) {
			t.mu.Lock()
			delete(t.subs, w)
			delete(t.skips, w)
			t.snap.Store(nil)
			t.mu.Unlock()
			t.changed()
		}
	}
	return t.leaveFn
}

// changed follows a Socket, a reader or a function joining or leaving: the topic listens to its
// broker while it has one, and is dropped from its family when it has none.
func (t *topic[Out]) changed() {
	t.sync(false)
	if t.onEmpty != nil && t.count() == 0 {
		t.onEmpty()
	}
}

// count is what keeps a topic listening and held: its Sockets, its readers and its functions.
func (t *topic[Out]) count() int {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return len(t.subs) + len(t.fns) + len(t.readers)
}

func (t *topic[Out]) len() int {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return len(t.subs)
}

func (t *topic[Out]) subscribe(s *realtimehook.Socket, skip func(Out) bool) {
	t.mu.Lock()
	if t.clk == nil && s.W != nil {
		t.clk = s.W.Clock()
	}
	if t.subs == nil {
		t.subs = map[*engine.WS]*realtimehook.Socket{}
	}
	_, had := t.subs[s.W]
	t.subs[s.W] = s
	if skip != nil {
		if t.skips == nil {
			t.skips = map[*engine.WS]func(Out) bool{}
		}
		t.skips[s.W] = skip
	} else if t.skips != nil {
		delete(t.skips, s.W)
	}
	t.snap.Store(nil)
	// The map and the socket's own list change under one lock, so an Unsubscribe on another
	// goroutine never forgets before the join it undoes (t.mu, then the socket's: the socket calls
	// a leave function with no lock of its own held).
	if !had && !s.W.Join(t, t.leave()) {
		delete(t.subs, s.W) // a socket that has ended is in no topic
		delete(t.skips, s.W)
	}
	t.mu.Unlock()
	t.sync(true)
}

// has reports whether the socket is in the topic.
func (t *topic[Out]) has(s *realtimehook.Socket) bool {
	t.mu.RLock()
	_, ok := t.subs[s.W]
	t.mu.RUnlock()
	return ok
}

func (t *topic[Out]) unsubscribe(s *realtimehook.Socket) {
	t.mu.Lock()
	_, had := t.subs[s.W]
	delete(t.subs, s.W)
	delete(t.skips, s.W)
	t.snap.Store(nil)
	if had {
		s.W.Forget(t)
	}
	t.mu.Unlock()
	t.changed()
}

func (t *topic[Out]) listen(fn func(Out)) (stop func()) {
	l := &listener[Out]{fn: fn}
	t.mu.Lock()
	if t.fns == nil {
		t.fns = map[*listener[Out]]struct{}{}
	}
	t.fns[l] = struct{}{}
	t.snap.Store(nil)
	t.mu.Unlock()
	t.sync(true)
	var once sync.Once
	return func() {
		once.Do(func() {
			t.mu.Lock()
			delete(t.fns, l)
			if len(t.fns) == 0 && t.retryTimer != nil {
				t.retryTimer.Stop()
				t.retryTimer = nil
			}
			t.snap.Store(nil)
			t.mu.Unlock()
			t.changed()
		})
	}
}

func (t *topic[Out]) addReader(q *engine.EventQueue, ev *realtimehook.Events) {
	t.mu.Lock()
	if t.clk == nil && ev.Clock != nil {
		t.clk = ev.Clock
	}
	if t.readers == nil {
		t.readers = map[*engine.EventQueue]*realtimehook.Events{}
	}
	t.readers[q] = ev
	t.snap.Store(nil)
	t.mu.Unlock()
	t.sync(true)
}

func (t *topic[Out]) removeReader(q *engine.EventQueue) {
	t.mu.Lock()
	delete(t.readers, q)
	t.snap.Store(nil)
	t.mu.Unlock()
	t.changed()
}

func (t *topic[Out]) loadSnap() *topicSnap[Out] {
	if s := t.snap.Load(); s != nil {
		return s
	}
	t.mu.Lock()
	if s := t.snap.Load(); s != nil {
		t.mu.Unlock()
		return s
	}
	s := &topicSnap[Out]{hasFns: len(t.fns) > 0}
	if len(t.subs) > 0 {
		s.ws = make([]*engine.WS, 0, len(t.subs))
		for w, sock := range t.subs {
			s.ws = append(s.ws, w)
			s.first = sock
		}
		if len(t.skips) > 0 {
			s.skip = make([]func(Out) bool, len(s.ws))
			for i, w := range s.ws {
				s.skip[i] = t.skips[w]
			}
		}
	}
	if len(t.readers) > 0 {
		s.readers = make([]*engine.EventQueue, 0, len(t.readers))
		for r, e := range t.readers {
			s.readers = append(s.readers, r)
			s.ev = e
		}
	}
	t.snap.Store(s)
	t.mu.Unlock()
	return s
}

// publishLocal sends v to the Sockets and the readers of this instance and never blocks: a Socket
// or a reader whose queue is full is closed (ADR 0037) and does not hold the others. The functions
// Listen added are called with v too, after the Sockets and readers have it queued. Calls at once
// queue their messages in one order on every Socket and reader. The error is
// the encoding's, or a *PayloadError when v is larger than one of them may ever have waiting: then
// nobody was given it, the functions included.
func (t *topic[Out]) publishLocal(v Out) error {
	snap := t.loadSnap()
	var over *PayloadError
	if snap.hasFns {
		defer func() {
			if over == nil {
				t.callListeners(v)
			}
		}()
	}
	targets := snap.ws
	if len(snap.skip) > 0 {
		sb, _ := t.ts.skipBufs.Get().(*skipBuf)
		if sb == nil {
			sb = &skipBuf{}
		}
		targets = t.unskipped(sb.ws[:0], snap.ws, snap.skip, v)
		defer func() {
			clear(targets)
			sb.ws = targets[:0]
			t.ts.skipBufs.Put(sb)
		}()
	}
	// Both forms are built, and their sizes checked, before the first Socket is sent one.
	var frame, event []byte
	var err, rerr error
	if len(targets) > 0 {
		frame, err = snap.first.SharedFrame(noescapeP(unsafe.Pointer(&v))) // every subscriber's queue may keep it
		if max := targets[0].SendQueue(); int64(len(frame)) > max {
			over = t.overSendQueue(len(frame), max)
			return over
		}
	}
	if len(snap.readers) > 0 {
		event, rerr = snap.ev.Frame(noescapeP(unsafe.Pointer(&v))) // one buffer every reader's queue shares
		if int64(len(event)) > snap.ev.Queue {
			over = t.overSendQueue(len(event), snap.ev.Queue)
			return over
		}
	}
	if err != nil {
		targets = nil
	}
	readers := snap.readers
	if rerr != nil {
		readers = nil
		if err == nil {
			err = rerr
		}
	}
	cf := engine.Deflated(targets, frame) // before the lock, which is held over the queueing alone
	t.order.Lock()
	engine.Broadcast(targets, frame, cf)
	for _, r := range readers {
		r.Push(event)
	}
	t.order.Unlock()
	return err
}

// overSendQueue is the error of a message of size bytes, as a Socket or a reader is sent it.
func (t *topic[Out]) overSendQueue(size int, max int64) *PayloadError {
	return &PayloadError{Name: t.name, Size: size, Limit: int(max), sendQueue: true}
}

// unskipped appends to dst the Sockets of targets whose SubscribeUnless function keeps them in v.
func (t *topic[Out]) unskipped(dst, targets []*engine.WS, skips []func(Out) bool, v Out) []*engine.WS {
	for i, w := range targets {
		if f := skips[i]; f == nil || !t.runSkip(f, v) {
			dst = append(dst, w)
		}
	}
	return dst
}

// runSkip calls a SubscribeUnless function; a panic is logged and leaves the Socket out.
func (t *topic[Out]) runSkip(f func(Out) bool, v Out) (skip bool) {
	defer func() {
		if r := recover(); r != nil {
			t.log().Error("realtime: a function given to Topics.SubscribeUnless panicked; the socket was left out of the message", "topic", t.name, "panic", r)
			skip = true
		}
	}()
	return f(v)
}

// callListeners calls each function Listen added with v, taking the list under the lock and
// calling outside it, so a function may call Listen, stop or Publish.
func (t *topic[Out]) callListeners(v Out) {
	var buf [4]*listener[Out]
	t.mu.RLock()
	ls := buf[:0]
	for l := range t.fns {
		ls = append(ls, l)
	}
	t.mu.RUnlock()
	for _, l := range ls {
		t.mu.RLock()
		_, live := t.fns[l]
		t.mu.RUnlock()
		if live {
			t.callOne(l, v)
		}
	}
}

func (t *topic[Out]) callOne(l *listener[Out], v Out) {
	defer func() {
		if r := recover(); r != nil {
			t.log().Error("realtime: a function given to Topics.Listen panicked", "topic", t.name, "panic", r)
		}
	}()
	l.fn(v)
}

// resolve runs the family's Resolve on v, recovering a panic, which drops the message.
func (t *topic[Out]) resolve(v Out) (out Out, ok bool) {
	fn := t.ts.o.Resolve
	if fn == nil {
		return v, true
	}
	defer func() {
		if r := recover(); r != nil {
			t.log().Error("realtime: TopicsOptions.Resolve panicked; the message was dropped on this instance", "topic", t.name, "panic", r)
			ok = false
		}
	}()
	return fn(t.key, v)
}

// deliver is what the broker hands every payload of this topic to.
func (t *topic[Out]) deliver(payload []byte) {
	ts := t.ts
	if len(payload) > ts.o.MaxPayload {
		t.log().Warn("realtime: a message was dropped, it is over MaxPayload", "topic", t.name, "bytes", len(payload), "max", ts.o.MaxPayload)
		return
	}
	var v Out
	if err := decodePayload(ts.codec.dec, payload, unsafe.Pointer(&v)); err != nil {
		t.log().Warn("realtime: a message was dropped, it did not decode as the family's type; every instance must use the same Out type", "topic", t.name, "bytes", len(payload), "err", err)
		return
	}
	t.deliverValue(v)
}

// deliverValue resolves v and gives it to this instance's Sockets, readers and functions.
func (t *topic[Out]) deliverValue(v Out) error {
	v, ok := t.resolve(v)
	if !ok {
		return nil
	}
	err := t.publishLocal(v)
	if err != nil {
		var so *jsoncodec.ServerOnlyError
		var over *PayloadError
		switch {
		case errors.As(err, &so):
			t.warnServerOnly(so)
		case errors.As(err, &over):
			t.log().Warn("realtime: a delivered message was sent to no socket and no reader of this instance, only to the functions of Listen: it is larger than one of them may have waiting", "topic", t.name, "err", err)
			t.callListeners(v)
		default:
			t.log().Warn("realtime: a delivered message could not be encoded for the sockets and readers", "topic", t.name, "err", err)
		}
	}
	return err
}

func (t *topic[Out]) warnServerOnly(so *jsoncodec.ServerOnlyError) {
	t.log().Warn("realtime: a message holding a server-only variant was not sent to the sockets and readers of this instance, which still pass it to Listen; give the Topics a Resolve that turns it into a variant a client is sent", "topic", t.name, "variant", so.Variant, "union", so.Union.String())
}

// gap is the broker's word that payloads of this topic may have been lost.
func (t *topic[Out]) gap() {
	ts := t.ts
	if ts.o.GapNotice == nil {
		if !ts.logDue(&ts.gapLog) {
			return
		}
		t.log().Warn("realtime: the broker may have lost messages; set TopicsOptions.GapNotice to tell clients to reload", "topics", ts.prefix)
		return
	}
	v, ok := t.notice()
	if !ok {
		return
	}
	if err := t.publishLocal(v); err != nil {
		t.log().Warn("realtime: the gap notice was not sent to the sockets and readers", "topic", t.name, "err", err)
		var over *PayloadError
		if errors.As(err, &over) {
			t.callListeners(v)
		}
	}
}

// notice calls GapNotice for this key, recovering a panic.
func (t *topic[Out]) notice() (v Out, ok bool) {
	defer func() {
		if r := recover(); r != nil {
			t.log().Error("realtime: TopicsOptions.GapNotice panicked", "topic", t.name, "panic", r)
			ok = false
		}
	}()
	return t.ts.o.GapNotice(t.key), true
}

// fail is the broker's word that a subscription is dead for good. It runs on any goroutine, and on
// the goroutine of Subscribe when the broker is already closed, which holds the topic's lmu, so the
// sockets are closed on a goroutine of their own: closing one makes it leave, which takes that
// lock. failed is that subscription's mark, set before the sockets and readers are listed, so one
// that joins and is not listed finds it and subscribes anew. born is when it was made.
func (t *topic[Out]) fail(failed *atomic.Bool, born int64, err error) {
	failed.Store(true)
	retrying, again := t.retryListeners(failed, born, err)
	// A retry that fails again says so once a second at most, whatever the number of keys.
	if !again || t.ts.logDue(&t.ts.failLog) {
		t.log().Error("realtime: the broker ended this topic's subscription for good, so its sockets are closed with 1011, its event readers are ended, and the next one to join subscribes again; the functions of Listen are subscribed again after a wait unless the broker was closed; check the broker's own log and its credentials", "topic", t.name, "listeners_resubscribe", retrying, "err", err)
	}
	t.closeAll()
}

// retryListeners arms the wait after which a subscription the broker ended is made again for the
// functions of Listen, which nothing else would tell to join again. retrying reports that it did,
// and again that the ended subscription was itself one of a retry.
func (t *topic[Out]) retryListeners(failed *atomic.Bool, born int64, err error) (retrying, again bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	clk := t.clockLocked()
	if time.Duration(clk.Now().UnixNano()-born) >= resubscribeMost {
		t.delay = 0
	}
	again = t.delay > 0
	if len(t.fns) == 0 || errors.Is(err, ErrBrokerClosed) {
		if t.retryTimer != nil {
			t.retryTimer.Stop()
			t.retryTimer = nil
		}
		return false, again
	}
	t.delay = min(max(2*t.delay, resubscribeFirst), resubscribeMost)
	if t.retryTimer != nil {
		t.retryTimer.Stop()
	}
	t.retryTimer = clk.AfterFunc(t.delay+rand.N(t.delay/5+1), func() { t.resubscribe(failed) })
	return true, again
}

// resubscribe replaces the ended subscription whose mark is failed, if no join has replaced it
// already and a function of Listen still wants the key. The key missed what was published in
// between, so it is told of a gap, unless the new subscription was ended as it was made.
func (t *topic[Out]) resubscribe(failed *atomic.Bool) {
	t.lmu.Lock()
	t.mu.Lock()
	wanted := len(t.fns) > 0
	t.mu.Unlock()
	if !wanted || t.failed != failed || t.stop == nil {
		t.lmu.Unlock()
		return
	}
	t.stop()
	t.listenToBroker()
	ended := t.failed.Load()
	t.lmu.Unlock()
	if !ended {
		t.gap()
	}
}

// listenToBroker makes the topic's subscription; the caller holds lmu.
func (t *topic[Out]) listenToBroker() {
	t.mu.RLock()
	born := t.clockLocked().Now().UnixNano()
	t.mu.RUnlock()
	failed := new(atomic.Bool)
	t.failed = failed
	t.stop = t.ts.broker.Subscribe(t.name, Subscriber{Deliver: t.deliver, Gap: t.gap, Fail: func(err error) { t.fail(failed, born, err) }})
}

// closeAll closes every Socket the topic has now with 1011, spread as a go-away is, and ends every
// reader: the broker ended the subscription for good, so the topic can no longer deliver to them,
// and a client that reconnects joins again, which subscribes anew. Functions of Listen have no
// connection to close: retryListeners subscribes for them again.
func (t *topic[Out]) closeAll() {
	t.mu.Lock()
	targets := make([]*engine.WS, 0, len(t.subs))
	for w := range t.subs {
		targets = append(targets, w)
	}
	rs := make([]*engine.EventQueue, 0, len(t.readers))
	for r := range t.readers {
		rs = append(rs, r)
	}
	t.mu.Unlock()
	for _, r := range rs {
		r.End(engine.QueueFailed)
	}
	if len(targets) > 0 {
		go spreadClose(targets, bites.CloseInternalError, "the broker failed")
	}
}

// sync starts or ends the broker subscription to match the number of local subscribers, counted
// under lmu so a join and a leave that race end in the right state. joining is true when a Socket,
// a reader or a function has just joined: it replaces a subscription the broker ended for good,
// which a leave does not, so the sockets closed for the failure do not subscribe again on their way
// out. (retryListeners replaces it for the functions of Listen.) A family on a LocalBroker subscribes to nothing: its Publish reaches the topic directly.
func (t *topic[Out]) sync(joining bool) {
	if t.ts.local {
		return
	}
	t.lmu.Lock()
	defer t.lmu.Unlock()
	n := t.count()
	if t.stop != nil && (n == 0 || joining && t.failed.Load()) {
		t.mu.Lock()
		if t.retryTimer != nil {
			t.retryTimer.Stop()
			t.retryTimer = nil
		}
		t.mu.Unlock()
		t.stop()
		t.stop = nil
	}
	if n > 0 && t.stop == nil {
		t.listenToBroker()
	}
}

// spreadClose closes every socket in targets with status, each after a random share of the window
// the server allows (1 ms a socket, at most the app's go-away spread), so the clients do not
// reconnect together; it returns the window. targets must not be empty. Each timer runs on its
// socket's app clock through CloseAt and is stopped automatically if the socket ends early so
// closed sockets are never pinned.
func spreadClose(targets []*engine.WS, status uint16, reason string) time.Duration {
	win := targets[0].GoAwayWindow(len(targets))
	if win <= 0 || len(targets) == 1 {
		for _, w := range targets {
			_ = w.Close(status, reason)
		}
		return win
	}
	for _, w := range targets {
		delay := rand.N(win)
		if delay <= 0 {
			_ = w.Close(status, reason)
			continue
		}
		_ = w.CloseAt(w.Clock().Now().Add(delay), status, reason)
	}
	return win
}
