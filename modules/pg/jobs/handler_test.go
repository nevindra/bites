package jobs_test

import (
	"context"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/pg/jobs"
)

// errorLines are the lines of the world's log at Error that hold s.
func (w *world) errorLines(s string) (lines []string) {
	for line := range strings.Lines(w.logs.String()) {
		if strings.Contains(line, "level=ERROR") && strings.Contains(line, s) {
			lines = append(lines, line)
		}
	}
	return lines
}

// Issue #206 (pgjobs-5): Go cannot stop a handler that ignores its ctx, so the Queue says that one
// holds a worker, some seconds after its Timeout and once a minute from then.
func TestAHandlerStillRunningPastItsTimeoutIsLoggedAtErrorOnceAMinute(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	clk := bitetest.NewClock()
	c := w.client(jobs.Options{Clock: clk, Lease: 24 * time.Hour, PollEvery: time.Hour})
	started, finish := make(chan struct{}), make(chan struct{})
	k := c.Kind("stuck", func(context.Context, jobs.Job[mail]) error { close(started); <-finish; return nil }, jobs.KindOptions{Timeout: 30 * time.Second})
	e := enqueue(t, k, w.pool, mail{})
	ended := make(chan error, 1)
	go func() { _, err := c.Work(ctx); ended <- err }()
	<-started
	const said = "still running past its Timeout"
	for _, step := range []struct {
		advance time.Duration
		lines   int
	}{{30 * time.Second, 0}, {4 * time.Second, 0}, {time.Second, 1}, {59 * time.Second, 1}, {time.Second, 2}, {time.Minute, 3}} {
		clk.Advance(step.advance)
		if n := len(w.errorLines(said)); n != step.lines {
			t.Errorf("the log has %d such lines after a further %v, want %d", n, step.advance, step.lines)
		}
	}
	lines := w.errorLines(said)
	if len(lines) == 0 || !strings.Contains(lines[0], e.ID.String()) || !strings.Contains(lines[0], "kind=stuck") || !strings.Contains(lines[0], "running=35s") {
		t.Errorf("want the job's id, its kind and how long it has run in the first line of %q", lines)
	}
	close(finish)
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Hour)
	if n := len(w.errorLines(said)); n != 3 {
		t.Errorf("the log has %d such lines after the handler returned, want the 3 of before", n)
	}
}

// Issue #206 (pgjobs-13).
func TestAHandlerThatEndsItsGoroutineIsAFailedAttemptAndFreesItsWorker(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	c := w.client(jobs.Options{Queues: map[string]int{jobs.DefaultQueue: 1}, PollEvery: 20 * time.Millisecond})
	k := c.Kind("exits", func(context.Context, jobs.Job[mail]) error { runtime.Goexit(); return nil }, jobs.KindOptions{MaxAttempts: 1})
	var after atomic.Bool
	next := c.Kind("next", func(context.Context, jobs.Job[mail]) error { after.Store(true); return nil })
	e := enqueue(t, k, w.pool, mail{})
	enqueue(t, next, w.pool, mail{}, jobs.EnqueueOptions{Priority: -1})
	stop := run(t, c)
	waitFor(t, "the only worker to run the next job", after.Load)
	if r := get(t, c, e.ID); r.State != jobs.StateFailed || !strings.Contains(r.LastError, "runtime.Goexit") {
		t.Errorf("the job is %s (%s), want failed, saying that its handler called runtime.Goexit", r.State, r.LastError)
	}
	if lines := w.errorLines("runtime.Goexit"); len(lines) == 0 || !strings.Contains(lines[0], e.ID.String()) {
		t.Errorf("the log says nothing of the job at Error: %q", lines)
	}
	if took := stop(); took > 5*time.Second {
		t.Errorf("Run took %v to return, as if the job were still running", took)
	}
}

func TestAnOnFailedThatEndsItsGoroutineDoesNotKeepTheOthersFromBeingCalled(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	var called atomic.Int32
	c := w.client(jobs.Options{PollEvery: 20 * time.Millisecond, OnFailed: func(context.Context, jobs.Record, error) {
		called.Add(1)
		runtime.Goexit()
	}})
	w.crashed(c.Kind("send", func(context.Context, jobs.Job[mail]) error { return nil }), 20)
	stop := run(t, c)
	waitFor(t, "OnFailed to be called for the 20 jobs", func() bool { return called.Load() == 20 })
	if took := stop(); took > 5*time.Second {
		t.Errorf("Run took %v to return after every OnFailed had ended", took)
	}
	if n := len(w.errorLines("runtime.Goexit")); n != 20 {
		t.Errorf("%d lines at Error say an OnFailed ended its goroutine, want 20", n)
	}
}
