package jobs_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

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

// The claim of a job is another worker's once its lease ran out and it was rescued and claimed
// again: the next heartbeat finds that, and ends the handler's ctx before the lease it had runs out.
func TestTheHeartbeatTellsAJobWhoseClaimAnotherWorkerTook(t *testing.T) {
	const lease = 6 * time.Second // a heartbeat every two
	w := newWorld(t)
	c := w.client(jobs.Options{PollEvery: 20 * time.Millisecond, Lease: lease})
	started, cause := make(chan struct{}, 1), make(chan error, 1)
	k := c.Kind("k", func(ctx context.Context, _ jobs.Job[mail]) error {
		started <- struct{}{}
		<-ctx.Done()
		cause <- context.Cause(ctx)
		return nil
	})
	e := enqueue(t, k, w.pool, mail{})
	serve(t, c)
	<-started
	if _, err := w.pool.ExecContext(ctx, `UPDATE bites_jobs SET claim = $1 WHERE id = $2`, uuid.NewV7().String(), e.ID.String()); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-cause:
		if !errors.Is(err, jobs.ErrLost) {
			t.Fatalf("the handler's ctx ended with %v, want ErrLost", err)
		}
	case <-time.After(lease - 2*time.Second):
		t.Fatal("two heartbeats after another worker took the claim, the handler's ctx has not ended")
	}
	// The other worker's claim and its result are left alone.
	waitFor(t, "the attempt to end", func() bool { return strings.Contains(w.logs.String(), "was no longer this worker's") })
	if r := get(t, c, e.ID); r.State != jobs.StateRunning {
		t.Fatalf("the job is %s: the attempt that lost its claim wrote its result", r.State)
	}
}
