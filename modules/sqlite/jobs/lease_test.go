package jobs_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/modules/sqlite/jobs"
)

// setClock is the machine's clock, set forward by off, as by the first NTP sync of a board with no
// battery: the timers already armed are not moved by it.
type setClock struct{ off atomic.Int64 }

func (c *setClock) Now() time.Time { return time.Now().Add(time.Duration(c.off.Load())) }
func (c *setClock) AfterFunc(d time.Duration, f func()) bites.Timer {
	return time.AfterFunc(d, f)
}

// Issue #206 (twins-4).
func TestAJobIsNotTakenBackFromItsOwnProcessWhenTheClockIsSetForwardWhileItRuns(t *testing.T) {
	w := newWorld(t)
	clk := &setClock{}
	c := w.client(jobs.Options{Clock: clk, PollEvery: 20 * time.Millisecond, Lease: 3 * time.Second})
	var runs atomic.Int32
	started, cause := make(chan struct{}, 9), make(chan error, 9)
	k := c.Kind("long", func(ctx context.Context, _ jobs.Job[mail]) error {
		runs.Add(1)
		started <- struct{}{}
		time.Sleep(1500 * time.Millisecond) // many polls, and one heartbeat
		cause <- context.Cause(ctx)
		return nil
	}, jobs.KindOptions{MaxAttempts: 1})
	e := enqueue(t, k, w.pool, mail{})
	serve(t, c)
	<-started
	clk.off.Store(int64(time.Hour))
	if err := <-cause; err != nil {
		t.Errorf("the handler's ctx ended with %v", err)
	}
	waitFor(t, "the job to end", func() bool { return get(t, c, e.ID).State != jobs.StateRunning })
	if r := get(t, c, e.ID); r.State != jobs.StateCompleted || r.Attempt != 1 || runs.Load() != 1 {
		t.Fatalf("the job is %s after %d runs, attempt %d (%s), want completed after 1", r.State, runs.Load(), r.Attempt, r.LastError)
	}
}

// Rescue and Work, called beside the process's Worker, leave its jobs too.
func TestARescueBesideTheWorkerLeavesTheJobsItsProcessRuns(t *testing.T) {
	w := newWorld(t)
	clk := &setClock{}
	c := w.client(jobs.Options{Clock: clk, PollEvery: time.Hour, Lease: time.Hour})
	started, finish := make(chan struct{}), make(chan struct{})
	k := c.Kind("long", func(context.Context, jobs.Job[mail]) error { close(started); <-finish; return nil })
	e := enqueue(t, k, w.pool, mail{})
	serve(t, c)
	<-started
	clk.off.Store(int64(2 * time.Hour))
	if n, err := c.Rescue(ctx); n != 0 || err != nil {
		t.Errorf("Rescue took back %d jobs (%v) while the process's Worker runs the only one", n, err)
	}
	close(finish)
	waitFor(t, "the job to complete", func() bool { return get(t, c, e.ID).State == jobs.StateCompleted })
	if r := get(t, c, e.ID); r.Attempt != 1 {
		t.Fatalf("the job completed on attempt %d, want 1", r.Attempt)
	}
}
