package pgjobs_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nevindra/bites/modules/pgjobs"
)

// ADR 0095, "A queue is paused and resumed": a paused queue is not claimed, its jobs are stored and
// wait, Pauses says why, and Resume lets them run.
func TestAPausedQueueIsNotClaimedAndItsJobsRunOnceItIsResumed(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	c := w.client(pgjobs.Options{Queues: map[string]int{"mail": 1, "scan": 1}})
	ran := map[string]int{}
	mailK := c.Kind("send", func(context.Context, pgjobs.Job[mail]) error { ran["mail"]++; return nil }, pgjobs.KindOptions{Queue: c.Named("mail")})
	scanK := c.Kind("scan", func(context.Context, pgjobs.Job[mail]) error { ran["scan"]++; return nil }, pgjobs.KindOptions{Queue: c.Named("scan")})
	if was, err := c.Pause(ctx, w.pool, "mail", "the provider's quota is spent"); err != nil || was {
		t.Fatalf("Pause = %v, %v; want false, nil", was, err)
	}
	e := enqueue(t, mailK, w.pool, mail{})
	enqueue(t, scanK, w.pool, mail{})
	if n := work(t, c); n != 1 || ran["mail"] != 0 || ran["scan"] != 1 {
		t.Fatalf("with mail paused Work ran %d (%v); want only the scan", n, ran)
	}
	ps, err := c.Pauses(ctx)
	if err != nil || len(ps) != 1 || ps[0].Queue != "mail" || ps[0].Reason != "the provider's quota is spent" || ps[0].Since.IsZero() {
		t.Fatalf("Pauses = %+v, %v", ps, err)
	}
	since := ps[0].Since
	if was, err := c.Pause(ctx, w.pool, "mail", "still spent"); err != nil || !was {
		t.Fatalf("Pause of a paused queue = %v, %v; want true, nil", was, err)
	}
	if ps, _ := c.Pauses(ctx); ps[0].Reason != "the provider's quota is spent" || !ps[0].Since.Equal(since) {
		t.Fatalf("pausing again gave %+v; want the first reason and time kept", ps[0])
	}
	if !strings.Contains(w.logs.String(), "the queue is paused") || !strings.Contains(w.logs.String(), "quota is spent") {
		t.Fatalf("Pause was not logged with its reason:\n%s", w.logs)
	}
	if err := c.Resume(ctx, w.pool, "mail"); err != nil {
		t.Fatal(err)
	}
	if err := c.Resume(ctx, w.pool, "mail"); err != nil {
		t.Fatalf("resuming a queue that is not paused: %v", err)
	}
	if n := work(t, c); n != 1 || get(t, c, e.ID).State != pgjobs.StateCompleted {
		t.Fatalf("after Resume Work ran %d and the job is %s", n, get(t, c, e.ID).State)
	}
	if ps, _ := c.Pauses(ctx); len(ps) != 0 {
		t.Fatalf("Pauses after Resume = %+v", ps)
	}
}

// ADR 0095: a pause stops the claiming, not the jobs already running.
func TestAJobAlreadyRunningGoesOnToItsEndWhenItsQueueIsPaused(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	c := w.client(pgjobs.Options{})
	k := c.Kind("pausing", func(ctx context.Context, job pgjobs.Job[mail]) error {
		_, err := c.Pause(ctx, w.pool, pgjobs.DefaultQueue, "paused from inside a running job")
		return err
	})
	e := enqueue(t, k, w.pool, mail{})
	work(t, c)
	if r := get(t, c, e.ID); r.State != pgjobs.StateCompleted {
		t.Fatalf("the running job is %s after its queue was paused, want completed", r.State)
	}
}

// ADR 0095, "A queue is paused and resumed": Pause and Resume in the caller's transaction commit with
// it. A rolled-back Pause leaves the queue running, a committed one pauses it, and a Resume in a
// transaction lets no claim take a job before it commits.
func TestAPauseAndAResumeInTheCallersTransactionTakeEffectWhenItCommits(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	c := w.client(pgjobs.Options{})
	ran := 0
	k := c.Kind("k", func(context.Context, pgjobs.Job[mail]) error { ran++; return nil })
	tx := must(w.pool.Begin(ctx))
	if was, err := c.Pause(ctx, tx, pgjobs.DefaultQueue, "rolled back"); err != nil || was {
		t.Fatalf("Pause in a transaction = %v, %v", was, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	enqueue(t, k, w.pool, mail{})
	if n := work(t, c); n != 1 || len(must(c.Pauses(ctx))) != 0 {
		t.Fatalf("after a rolled-back Pause Work ran %d and Pauses = %v; want the job run and no pause", n, must(c.Pauses(ctx)))
	}
	tx = must(w.pool.Begin(ctx))
	if _, err := c.Pause(ctx, tx, pgjobs.DefaultQueue, "committed"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	enqueue(t, k, w.pool, mail{})
	if n := work(t, c); n != 0 {
		t.Fatalf("after a committed Pause Work ran %d", n)
	}
	tx = must(w.pool.Begin(ctx))
	defer tx.Rollback(ctx)
	if err := c.Resume(ctx, tx, pgjobs.DefaultQueue); err != nil {
		t.Fatal(err)
	}
	done := make(chan int, 1)
	go func() {
		n, _ := c.Work(ctx)
		done <- n
	}()
	select {
	case n := <-done:
		t.Fatalf("Work ran %d jobs while the Resume was not committed; its claim must wait for it", n)
	case <-time.After(300 * time.Millisecond):
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if n := <-done; n != 1 || ran != 2 {
		t.Fatalf("once the Resume committed the waiting claim ran %d jobs (%d in all), want 1 (2)", n, ran)
	}
}

// ADR 0095: Pause refuses a queue that is not declared and a pause with no reason.
func TestPauseRefusesAnUndeclaredQueueAndAnEmptyReason(t *testing.T) {
	w := newWorld(t)
	c := w.client(pgjobs.Options{})
	for _, tc := range []struct{ queue, reason, want string }{
		{"nope", "x", "not one of Options.Queues"},
		{pgjobs.DefaultQueue, " ", "the reason is empty"},
	} {
		if _, err := c.Pause(ctx, w.pool, tc.queue, tc.reason); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("Pause(%q, %q) = %v, want %q", tc.queue, tc.reason, err, tc.want)
		}
	}
	if err := c.Resume(ctx, w.pool, "nope"); err == nil || !strings.Contains(err.Error(), "not one of Options.Queues") {
		t.Errorf("Resume of an undeclared queue = %v", err)
	}
	if _, err := c.Pause(ctx, nil, pgjobs.DefaultQueue, "x"); err == nil || !strings.Contains(err.Error(), "q is nil") {
		t.Errorf("Pause through a nil q = %v", err)
	}
	if err := c.Resume(ctx, nil, pgjobs.DefaultQueue); err == nil || !strings.Contains(err.Error(), "q is nil") {
		t.Errorf("Resume through a nil q = %v", err)
	}
}

// ADR 0095: an instance that starts while a queue is paused says so.
func TestTheQueuesCheckLogsThePausedQueuesWhenTheAppStarts(t *testing.T) {
	w := newWorld(t)
	c := w.client(pgjobs.Options{PollEvery: 10 * time.Millisecond})
	c.Kind("k", func(context.Context, pgjobs.Job[mail]) error { return nil })
	if _, err := c.Pause(ctx, w.pool, pgjobs.DefaultQueue, "maintenance window"); err != nil {
		t.Fatal(err)
	}
	if err := c.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(w.logs.String(), "the queue is paused, so its jobs wait") || !strings.Contains(w.logs.String(), "maintenance window") {
		t.Fatalf("Check did not log the paused queue and its reason:\n%s", w.logs)
	}
}
