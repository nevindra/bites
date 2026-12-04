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
	if err := c.Pause(ctx, "mail", "the provider's quota is spent"); err != nil {
		t.Fatal(err)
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
	if err := c.Pause(ctx, "mail", "still spent"); err != nil {
		t.Fatal(err)
	}
	if ps, _ := c.Pauses(ctx); ps[0].Reason != "still spent" || !ps[0].Since.Equal(since) {
		t.Fatalf("pausing again gave %+v; want the new reason and the first time", ps[0])
	}
	if !strings.Contains(w.logs.String(), "the queue is paused") || !strings.Contains(w.logs.String(), "quota is spent") {
		t.Fatalf("Pause was not logged with its reason:\n%s", w.logs)
	}
	if err := c.Resume(ctx, "mail"); err != nil {
		t.Fatal(err)
	}
	if err := c.Resume(ctx, "mail"); err != nil {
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
		return c.Pause(ctx, pgjobs.DefaultQueue, "paused from inside a running job")
	})
	e := enqueue(t, k, w.pool, mail{})
	work(t, c)
	if r := get(t, c, e.ID); r.State != pgjobs.StateCompleted {
		t.Fatalf("the running job is %s after its queue was paused, want completed", r.State)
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
		if err := c.Pause(ctx, tc.queue, tc.reason); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("Pause(%q, %q) = %v, want %q", tc.queue, tc.reason, err, tc.want)
		}
	}
	if err := c.Resume(ctx, "nope"); err == nil || !strings.Contains(err.Error(), "not one of Options.Queues") {
		t.Errorf("Resume of an undeclared queue = %v", err)
	}
}

// ADR 0095: an instance that starts while a queue is paused says so.
func TestTheQueuesCheckLogsThePausedQueuesWhenTheAppStarts(t *testing.T) {
	w := newWorld(t)
	c := w.client(pgjobs.Options{PollEvery: 10 * time.Millisecond})
	c.Kind("k", func(context.Context, pgjobs.Job[mail]) error { return nil })
	if err := c.Pause(ctx, pgjobs.DefaultQueue, "maintenance window"); err != nil {
		t.Fatal(err)
	}
	if err := c.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(w.logs.String(), "the queue is paused, so its jobs wait") || !strings.Contains(w.logs.String(), "maintenance window") {
		t.Fatalf("Check did not log the paused queue and its reason:\n%s", w.logs)
	}
}
