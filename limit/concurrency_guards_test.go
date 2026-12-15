package limit_test

import (
	"context"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/limit"
)

// The guards of a Concurrency that specs/concurrency-limiter holds to its model (ADR 0096):
// each test is bounded in real time, so a limiter with its guard taken out fails the test instead
// of leaving a request waiting on a clock that never moves.

// hookClock is a clock that calls a function once, the first time the limiter's wait reads the
// time. wait reads it after its first look at the running count and before the waiter joins the
// backlog, so the hook runs between the two, while the limiter's lock is held: a request that
// finishes inside the hook frees its slot in that window.
type hookClock struct {
	bites.Clock
	hook atomic.Pointer[func()]
}

func (c *hookClock) Now() time.Time {
	if h := c.hook.Load(); h != nil && inLimiterWait() && c.hook.CompareAndSwap(h, nil) {
		(*h)()
	}
	return c.Clock.Now()
}

func inLimiterWait() bool {
	pcs := make([]uintptr, 24)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	for {
		f, more := frames.Next()
		if strings.HasSuffix(f.Function, "(*Concurrency).wait") {
			return true
		}
		if !more {
			return false
		}
	}
}

func TestARequestThatFindsLimitRunningWaitsInsteadOfRunningBesideThem(t *testing.T) {
	rig := newLimiterRig()
	lim := limit.NewConcurrency(limit.ConcurrencyOptions{Name: "reports", Limit: 2, Backlog: 2, MaxWait: time.Minute})
	srv := startWith(t, func(app *bites.App) { app.Public().Get("/r", rig.handler, bites.Use(lim)) })
	var chs []<-chan *bitetest.Response
	for range 3 {
		chs = append(chs, doAsync(srv, req("GET", "/r")))
	}
	limiterUntil(t, "two requests running and the third waiting", func() bool {
		s := lim.Stats()
		return s.Running == 2 && s.Waiting == 1
	})
	if p := rig.peak.Load(); p > 2 {
		t.Fatalf("%d handlers ran at once, over the limit 2", p)
	}
	close(rig.release)
	for _, ch := range chs {
		if r := wait(t, ch); r.Status != 200 {
			t.Fatalf("%d %s", r.Status, r.Text())
		}
	}
}

func TestARequestThatFindsTheBacklogFullIsRefusedAtOnceAndNeverJoinsIt(t *testing.T) {
	rig := newLimiterRig()
	lim := limit.NewConcurrency(limit.ConcurrencyOptions{Name: "reports", Limit: 1, Backlog: 1, MaxWait: time.Minute})
	srv := startWith(t, func(app *bites.App) { app.Public().Get("/r", rig.handler, bites.Use(lim)) })
	running := doAsync(srv, req("GET", "/r"))
	<-rig.entered
	waiting := doAsync(srv, req("GET", "/r"))
	limiterUntil(t, "one request waiting", func() bool { return lim.Stats().Waiting == 1 })
	if r := wait(t, doAsync(srv, req("GET", "/r"))); r.Status != 503 {
		t.Fatalf("the third request got %d, want it refused with 503", r.Status)
	}
	if s := lim.Stats(); s.ShedFull != 1 || s.Waiting != 1 || s.Running != 1 {
		t.Fatalf("%+v", s)
	}
	close(rig.release)
	for _, ch := range []<-chan *bitetest.Response{running, waiting} {
		if r := wait(t, ch); r.Status != 200 {
			t.Fatalf("%d", r.Status)
		}
	}
}

func TestARunningRequestThatEndsWithAWaiterHandsItsSlotToTheWaiterAtOnce(t *testing.T) {
	rig := newLimiterRig()
	lim := limit.NewConcurrency(limit.ConcurrencyOptions{Name: "reports", Limit: 1, Backlog: 2, MaxWait: time.Minute})
	srv := startWith(t, func(app *bites.App) { app.Public().Get("/r", rig.handler, bites.Use(lim)) })
	first := doAsync(srv, req("GET", "/r?id=a"))
	<-rig.entered
	second := doAsync(srv, req("GET", "/r?id=b"))
	limiterUntil(t, "one request waiting", func() bool { return lim.Stats().Waiting == 1 })
	rig.release <- struct{}{}
	select {
	case id := <-rig.entered:
		if id != "b" {
			t.Fatalf("the handler of %q ran, want the waiter b", id)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("the waiter was not given the slot that freed: %+v", lim.Stats())
	}
	if s := lim.Stats(); s.Running != 1 || s.Waiting != 0 || s.Waited != 1 {
		t.Fatalf("%+v", s)
	}
	close(rig.release)
	for _, ch := range []<-chan *bitetest.Response{first, second} {
		if r := wait(t, ch); r.Status != 200 {
			t.Fatalf("%d", r.Status)
		}
	}
}

func TestARequestThatFindsItsSlotFreedBetweenItsLookAndItsJoinTakesTheSlotInsteadOfWaitingForOne(t *testing.T) {
	rig := newLimiterRig()
	clk := &hookClock{Clock: bitetest.NewClock()}
	lim := limit.NewConcurrency(limit.ConcurrencyOptions{Name: "reports", Limit: 1, Backlog: 1, MaxWait: time.Minute})
	srv := startWith(t, func(app *bites.App) { app.Public().Get("/r", rig.handler, bites.Use(lim)) }, func(o *bites.Options) { o.Clock = clk })
	first := doAsync(srv, req("GET", "/r?id=a"))
	<-rig.entered
	firstDone := make(chan *bitetest.Response, 1)
	hook := func() {
		// The second request holds the limiter's lock and has seen the slot taken. The first
		// finishes now: nobody waits, so it gives its slot back without the lock.
		rig.release <- struct{}{}
		select {
		case r := <-first:
			firstDone <- r
		case <-time.After(5 * time.Second):
		}
	}
	clk.hook.Store(&hook)
	second := doAsync(srv, req("GET", "/r?id=b"))
	select {
	case id := <-rig.entered:
		if id != "b" {
			t.Fatalf("the handler of %q ran, want b", id)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("the request joined the backlog with a free slot, and nobody will hand it one: %+v", lim.Stats())
	}
	if r := <-firstDone; r.Status != 200 {
		t.Fatalf("%d", r.Status)
	}
	if s := lim.Stats(); s.Running != 1 || s.Waiting != 0 || s.Queued != 0 {
		t.Fatalf("%+v", s)
	}
	close(rig.release)
	if r := wait(t, second); r.Status != 200 {
		t.Fatalf("%d", r.Status)
	}
}

func TestAClockThatPanicsInTheQueueLeavesTheLimiterUnlockedAndItsSlotsAndPlacesFree(t *testing.T) {
	rig := newLimiterRig()
	clk := &hookClock{Clock: bitetest.NewClock()}
	lim := limit.NewConcurrency(limit.ConcurrencyOptions{Name: "reports", Limit: 1, Backlog: 1, MaxWait: time.Minute})
	srv := startWith(t, func(app *bites.App) { app.Public().Get("/r", rig.handler, bites.Use(lim)) },
		func(o *bites.Options) { o.Clock = clk })
	boom := func() { panic("the clock failed") }

	first := doAsync(srv, req("GET", "/r"))
	limiterUntil(t, "one request running", func() bool { return lim.Stats().Running == 1 })

	// Before the request joins the backlog: the lock is held.
	clk.hook.Store(&boom)
	if r := wait(t, doAsync(srv, req("GET", "/r"))); r.Status != 500 {
		t.Fatalf("the request whose clock panicked: %d %s", r.Status, r.Text())
	}
	limiterUntil(t, "nobody waiting", func() bool { s := lim.Stats(); return s.Running == 1 && s.Waiting == 0 })

	// After it was handed a slot: the slot goes back.
	second := doAsync(srv, req("GET", "/r"))
	limiterUntil(t, "the second request waiting", func() bool { return lim.Stats().Waiting == 1 })
	clk.hook.Store(&boom)
	rig.release <- struct{}{}
	if r := wait(t, first); r.Status != 200 {
		t.Fatalf("the first request: %d %s", r.Status, r.Text())
	}
	if r := wait(t, second); r.Status != 500 {
		t.Fatalf("the request whose clock panicked: %d %s", r.Status, r.Text())
	}
	limiterUntil(t, "nothing running or waiting", func() bool { s := lim.Stats(); return s.Running == 0 && s.Waiting == 0 })
}

func TestAConcurrencyRunWithARequestNoAppIsServingAnswersAnErrorAndStaysUnlocked(t *testing.T) {
	lim := limit.NewConcurrency(limit.ConcurrencyOptions{Name: "reports", Limit: 1, NoBacklog: true})
	for range 2 {
		_, err := lim.Serve(context.Background(), bites.Request{}, bites.Next{})
		if err == nil || !strings.Contains(err.Error(), `"reports"`) || !strings.Contains(err.Error(), "no app is serving") {
			t.Fatalf("got %v", err)
		}
	}
	if s := lim.Stats(); s.Running != 0 || s.Waiting != 0 {
		t.Fatalf("%+v", s)
	}
}
