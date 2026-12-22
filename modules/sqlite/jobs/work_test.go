package jobs_test

import (
	"context"
	"errors"
	"log/slog"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites/modules/sqlite"
	"github.com/nevindra/bites/modules/sqlite/jobs"
)

// Issue #206 (sqlite-6): an OnFailed that calls Retry makes the job due again at once, and Work attempts
// a job at most once by one call.
func TestWorkAttemptsAJobOnceACallThoughItsOnFailedRetriesIt(t *testing.T) {
	w := newWorld(t)
	var c *jobs.Queue
	c = w.client(jobs.Options{OnFailed: func(ctx context.Context, job jobs.Record, _ error) {
		if err := c.Retry(ctx, w.pool, job.ID); err != nil {
			t.Error(err)
		}
	}})
	runs := 0
	k := c.Kind("fails", func(context.Context, jobs.Job[mail]) error { runs++; return errors.New("no") }, jobs.KindOptions{MaxAttempts: 1})
	e := enqueue(t, k, w.pool, mail{})
	behind := c.Kind("behind", func(context.Context, jobs.Job[mail]) error { return nil })
	enqueue(t, behind, w.pool, mail{})
	soon, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for call := 1; call <= 2; call++ {
		n, err := c.Work(soon)
		if err != nil {
			t.Fatalf("Work ended with %v after %d attempts", err, n)
		}
		if want := 3 - call; n != want || runs != call {
			t.Fatalf("call %d of Work ran %d attempts, want %d, and the job has run %d times", call, n, want, runs)
		}
		if r := get(t, c, e.ID); r.State != jobs.StateAvailable || r.Attempt != 0 {
			t.Fatalf("after Work the job OnFailed retried is %s with %d attempts counted, want available with none", r.State, r.Attempt)
		}
	}
}

func TestAJobWhoseBackoffPassesWhileWorkRunsAnotherIsNotAttemptedAgainInTheCall(t *testing.T) {
	w := newWorld(t)
	c := w.client(jobs.Options{})
	k := c.Kind("fails", func(context.Context, jobs.Job[mail]) error { return errors.New("no") },
		jobs.KindOptions{Backoff: func(int) time.Duration { return 20 * time.Millisecond }})
	slow := c.Kind("slow", func(context.Context, jobs.Job[mail]) error { time.Sleep(200 * time.Millisecond); return nil })
	e := enqueue(t, k, w.pool, mail{})
	enqueue(t, slow, w.pool, mail{})
	if n := work(t, c); n != 2 {
		t.Fatalf("Work ran %d attempts of two jobs, want 2", n)
	}
	if r := get(t, c, e.ID); r.State != jobs.StateAvailable || r.Attempt != 1 || r.LastError != "no" {
		t.Fatalf("the job whose back-off passed is %s, attempt %d (%s), want available, its one attempt counted", r.State, r.Attempt, r.LastError)
	}
}

// The cost of a job in Work does not grow with the jobs the call has run: a claim is told of none that
// has ended, or that waits for its time. What each claim is told is what it allocates.
func TestTheCostOfAJobInWorkDoesNotGrowWithTheJobsRun(t *testing.T) {
	perJob := func(n int) uint64 {
		w := newWorld(t)
		c := w.client(jobs.Options{Log: slog.New(slog.DiscardHandler)})
		ok := c.Kind("ok", func(context.Context, jobs.Job[mail]) error { return nil })
		again := c.Kind("again", func(context.Context, jobs.Job[mail]) error { return errors.New("no") }, jobs.KindOptions{Backoff: func(int) time.Duration { return time.Hour }})
		for range n / 2 {
			enqueue(t, ok, w.pool, mail{})
			enqueue(t, again, w.pool, mail{})
		}
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		if ran := work(t, c); ran != n {
			t.Fatalf("Work ran %d attempts, want %d", ran, n)
		}
		runtime.ReadMemStats(&after)
		return (after.TotalAlloc - before.TotalAlloc) / uint64(n)
	}
	if few, many := perJob(200), perJob(1000); many > few*3/2 {
		t.Fatalf("a job in a Work of 1000 allocates %d bytes and one in a Work of 200 %d, want about the same", many, few)
	}
}

func TestAWakeUpOfOneQueueDoesNotReadTheOthers(t *testing.T) {
	w := newWorld(t)
	var reads atomic.Int32
	db := sqlite.Observe(w.pool, func(_ context.Context, e sqlite.Event) {
		if e.Verb == "SELECT" && e.Args == 4 { // whether a job of the queue is due: queue, time, kinds, left out
			reads.Add(1)
		}
	})
	// More workers of mail than there are jobs, since a claim that takes the last free one is followed
	// by another read when a worker is free again.
	c := w.clientOn(db, jobs.Options{Queues: map[string]int{"mail": 10, "billing": 2, "reports": 2}, PollEvery: time.Hour})
	done := make(chan struct{}, 1)
	k := c.Kind("send", func(context.Context, jobs.Job[mail]) error { done <- struct{}{}; return nil }, jobs.KindOptions{Queue: c.Named("mail")})
	run(t, c)
	waitFor(t, "the first poll of the three queues", func() bool { return reads.Load() == 3 })
	for range 5 {
		enqueue(t, k, w.pool, mail{})
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("an Enqueue did not wake the Worker for its queue")
		}
	}
	time.Sleep(50 * time.Millisecond)
	if n := reads.Load() - 3; n != 5 {
		t.Fatalf("five wake-ups of one queue of three read a queue %d times, want 5", n)
	}
}
