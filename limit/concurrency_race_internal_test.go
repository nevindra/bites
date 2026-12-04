package limit

import (
	"context"
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/internal/servehook"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites/internal/clock"
	"github.com/nevindra/bites/internal/memconn"
)

// The orders of specs/concurrency-limiter (ADR 0096) that a test cannot reach through the exported
// API: a step that happens inside one locked section, or between a timer's firing and the
// waiter's return to the pool. The test takes the limiter's lock itself and plays the part of the
// request that frees a slot, so the order is the one the model's run gives and not one a
// scheduler happens to pick.

// stubTimer is a timer whose Stop says what the test wants: false is a timer that has fired.
type stubTimer struct{ stopped bool }

func (s stubTimer) Stop() bool { return s.stopped }

type raceRig struct {
	fake    *clock.Fake
	lim     *Concurrency
	ln      *memconn.Listener
	entered atomic.Int32
}

// newRaceRig serves GET /r behind lim (inside a Timeout when timeout is above zero), on a clock
// that moves only when told to.
func newRaceRig(t *testing.T, o ConcurrencyOptions, timeout time.Duration) *raceRig {
	t.Helper()
	r := &raceRig{fake: clock.NewFake(time.Now()), lim: NewConcurrency(o)}
	app := bites.New(bites.Options{Clock: r.fake, Logger: quiet()})

	opts := []bites.RouteOption{bites.Use(r.lim)}
	if timeout > 0 {
		opts = []bites.RouteOption{bites.Timeout(timeout), bites.Use(r.lim)}
	}
	app.Public().Get("/r", func(context.Context, GetPlainNoPath) (budgetOut, error) {
		r.entered.Add(1)
		return budgetOut{}, nil
	}, opts...)
	r.ln = memconn.Listen(servehook.Clock(app).(bites.Clock))
	go app.Serve(context.Background(), r.ln)
	t.Cleanup(func() { servehook.Close(app) })
	return r
}

func (r *raceRig) send(t *testing.T) net.Conn {
	t.Helper()
	c, err := r.ln.Dial(memconn.Addr{Name: "203.0.113.9:4000"})
	if err != nil {
		t.Fatal(err)
	}
	c.Write([]byte("GET /r HTTP/1.1\r\nHost: x\r\n\r\n"))
	return c
}

// status reads the status line of the answer on c, and fails the test when none comes in five
// real seconds, as a request that waits on a clock nobody moves would never answer.
func status(t *testing.T, c net.Conn, what string) string {
	t.Helper()
	got := make(chan string, 1)
	go func() {
		buf := make([]byte, 16<<10)
		n, _ := c.Read(buf)
		line, _, _ := strings.Cut(string(buf[:n]), "\r\n")
		got <- line
	}()
	select {
	case s := <-got:
		return s
	case <-time.After(5 * time.Second):
		t.Fatalf("no answer in 5 s: %s", what)
		return ""
	}
}

func TestASlotHandedToARequestAsItsContextEndsIsHandedOnAndTheRequestNeverRuns(t *testing.T) {
	r := newRaceRig(t, ConcurrencyOptions{Name: "t", Limit: 1, Backlog: 1, MaxWait: time.Minute}, time.Second)
	if !r.lim.tryAcquire() { // the test is the request that holds the slot
		t.Fatal("no free slot")
	}
	c := r.send(t)
	spin(t, func() bool { return r.lim.Stats().Waiting == 1 })
	r.lim.mu.Lock()
	r.lim.handOnLocked() // the slot is the waiting request's, which wakes and waits for the lock
	r.fake.Advance(time.Second)
	r.lim.mu.Unlock()
	status(t, c, "the request whose context ended as it was handed a slot")
	s := r.lim.Stats()
	if n := r.entered.Load(); n != 0 {
		t.Fatalf("the handler ran %d times for a request nobody waited for: %+v", n, s)
	}
	if s.Left != 1 || s.Waited != 0 || s.Running != 0 || s.Waiting != 0 {
		t.Fatalf("the slot was not handed on, or the request was counted as served: %+v", s)
	}
}

func TestATimerThatFiresAfterAWaiterWasGrantedItsSlotChangesNothing(t *testing.T) {
	r := newRaceRig(t, ConcurrencyOptions{Name: "t", Limit: 1, Backlog: 1, MaxWait: time.Minute}, 0)
	if !r.lim.tryAcquire() {
		t.Fatal("no free slot")
	}
	c := r.send(t)
	spin(t, func() bool { return r.lim.Stats().Waiting == 1 })
	r.lim.mu.Lock()
	w := r.lim.head
	r.lim.handOnLocked()
	expired := make(chan struct{})
	go func() { w.expire(); close(expired) }() // MaxWait passed, and the callback waits for the lock the hand-over holds
	r.lim.mu.Unlock()
	if s := status(t, c, "the request that was granted a slot as its timer fired"); s != "HTTP/1.1 200 OK" {
		t.Fatalf("the granted request was answered %q", s)
	}
	<-expired
	s := r.lim.Stats()
	if s.ShedWait != 0 || s.Waiting != 0 || s.Running != 0 || s.Waited != 1 {
		t.Fatalf("the timer acted on a waiter that was no longer waiting: %+v", s)
	}
}

func TestARequestThatWouldHaveToWaitAfterDrainIsRefusedAtOnce(t *testing.T) {
	r := newRaceRig(t, ConcurrencyOptions{Name: "t", Limit: 1, Backlog: 1, MaxWait: time.Minute}, 0)
	if !r.lim.tryAcquire() {
		t.Fatal("no free slot")
	}
	r.lim.drain()
	c := r.send(t)
	if s := status(t, c, "a request that arrived after the limiter drained, and would have to wait"); s != "HTTP/1.1 503 Service Unavailable" {
		t.Fatalf("answered %q", s)
	}
	if s := r.lim.Stats(); s.ShedShutdown != 1 || s.Waiting != 0 || s.Queued != 0 {
		t.Fatalf("%+v", s)
	}
}

func TestAWaiterWhoseTimerMayStillFireIsNotGivenBackToThePool(t *testing.T) {
	lim := NewConcurrency(ConcurrencyOptions{Name: "t", Limit: 1})
	for range 64 { // the race detector makes a pool drop some of what it is given
		w := &waiter{l: lim, ch: make(chan struct{}, 1)}
		w.timer = stubTimer{stopped: false} // fired, and its callback may not have run
		w.state = wGranted                  // so the callback has not timed this wait out
		lim.finish(w)
	}
	if got := lim.pool.Get(); got != nil {
		t.Fatal("a waiter whose timer fired for this wait went back to the pool: the callback would time out the next request that uses it")
	}
}

func TestAWaiterGivenBackToThePoolHoldsNoTokenInItsChannel(t *testing.T) {
	lim := NewConcurrency(ConcurrencyOptions{Name: "t", Limit: 1})
	w := &waiter{l: lim, ch: make(chan struct{}, 1)}
	w.timer = stubTimer{stopped: true}
	w.state = wGranted
	w.ch <- struct{}{} // the request left on its context while the token was sent
	lim.finish(w)
	if n := len(w.ch); n != 0 {
		t.Fatalf("the waiter went back to the pool with %d token in its channel: the next request that uses it would wake at once, and the next token sent would block under the lock", n)
	}
}
