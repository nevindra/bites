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
	ps, err := c.Pauses(ctx, w.pool)
	if err != nil || len(ps) != 1 || ps[0].Queue != "mail" || ps[0].Reason != "the provider's quota is spent" || ps[0].Since.IsZero() {
		t.Fatalf("Pauses = %+v, %v", ps, err)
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
	if ps, _ := c.Pauses(ctx, w.pool); len(ps) != 0 {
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
	if n := work(t, c); n != 1 || len(must(c.Pauses(ctx, w.pool))) != 0 {
		t.Fatalf("after a rolled-back Pause Work ran %d and Pauses = %v; want the job run and no pause", n, must(c.Pauses(ctx, w.pool)))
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

// ADR 0095, "A queue is paused and resumed": the last Pause says why the queue waits, so an
// operator's Pause replaces the reason of an automatic one, reports that the queue was paused, and
// keeps the time the queue was first paused.
func TestAnOperatorsPauseReplacesAnAutomaticPausesReasonAndKeepsItsTime(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	c := w.client(pgjobs.Options{})
	if was, err := c.Pause(ctx, w.pool, pgjobs.DefaultQueue, "probe: the provider answers 503"); err != nil || was {
		t.Fatalf("the probe's Pause = %v, %v; want false, nil", was, err)
	}
	first := must(c.Pauses(ctx, w.pool))[0]
	if was, err := c.Pause(ctx, w.pool, pgjobs.DefaultQueue, "operator: the contract is renegotiated"); err != nil || !was {
		t.Fatalf("the operator's Pause = %v, %v; want true, nil", was, err)
	}
	ps := must(c.Pauses(ctx, w.pool))
	if len(ps) != 1 || ps[0].Reason != "operator: the contract is renegotiated" || !ps[0].Since.Equal(first.Since) {
		t.Fatalf("after the operator's Pause Pauses = %+v; want its reason and the time %v kept", ps, first.Since)
	}
	if !strings.Contains(w.logs.String(), "its reason is replaced") || !strings.Contains(w.logs.String(), "probe: the provider answers 503") {
		t.Fatalf("the replaced reason was not logged:\n%s", w.logs)
	}
}

// specs/pgjobs-pause-of (PauseOfLocks): a PauseOf in the caller's transaction holds the queue's row
// until the transaction ends, so a probe that read its own automatic pause and resumes it cannot
// undo an operator's Pause made in between: the operator's Pause waits for the commit and pauses the
// queue after the resume. Without the lock the operator's Pause commits first and the probe's
// Resume, decided on a reason no longer there, takes the operator's pause away.
func TestAPauseOfInATransactionHoldsOffAConcurrentPauseUntilCommit(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	c := w.client(pgjobs.Options{})
	must(c.Pause(ctx, w.pool, pgjobs.DefaultQueue, "probe: down"))
	tx := must(w.pool.Begin(ctx))
	defer tx.Rollback(ctx)
	if p, paused, err := c.PauseOf(ctx, tx, pgjobs.DefaultQueue); err != nil || !paused || p.Reason != "probe: down" || p.Queue != pgjobs.DefaultQueue {
		t.Fatalf("PauseOf = %+v, %v, %v; want the probe's pause", p, paused, err)
	}
	operatorPauses(t, c, w, func() {
		if err := c.Resume(ctx, tx, pgjobs.DefaultQueue); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	})
}

// specs/pgjobs-pause-of (PauseOfMakesRow): a PauseOf of a queue that has no row yet makes it, and
// the new row holds off a concurrent Pause as the lock does, so a probe that read "not paused" and
// pauses cannot overwrite an operator's Pause made in between. Without the row the operator's
// Pause inserts it and commits first, and the probe's Pause replaces its reason.
func TestAPauseOfAQueueWithNoRowYetHoldsOffAConcurrentPauseUntilCommit(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	c := w.client(pgjobs.Options{})
	var rows int
	if err := w.pool.QueryRow(ctx, `SELECT count(*) FROM "`+w.table+`_queues"`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("the table of queues has %d rows (%v); the test needs none", rows, err)
	}
	tx := must(w.pool.Begin(ctx))
	defer tx.Rollback(ctx)
	if p, paused, err := c.PauseOf(ctx, tx, pgjobs.DefaultQueue); err != nil || paused || p != (pgjobs.Paused{}) {
		t.Fatalf("PauseOf = %+v, %v, %v; want not paused", p, paused, err)
	}
	operatorPauses(t, c, w, func() {
		if was, err := c.Pause(ctx, tx, pgjobs.DefaultQueue, "probe: down"); err != nil || was {
			t.Fatalf("the probe's Pause = %v, %v; want false, nil", was, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	})
}

// operatorPauses runs an operator's Pause through the pool beside a transaction that holds the
// queue's row, asserts that it waits until probe (which ends that transaction) has run, and that
// the queue is then paused with the operator's reason.
func operatorPauses(t *testing.T, c *pgjobs.Queue, w *world, probe func()) {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		_, err := c.Pause(ctx, w.pool, pgjobs.DefaultQueue, "operator: hold")
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("the operator's Pause returned (%v) while a PauseOf held the queue's row; it must wait for the commit", err)
	case <-time.After(300 * time.Millisecond):
	}
	probe()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if ps := must(c.Pauses(ctx, w.pool)); len(ps) != 1 || ps[0].Reason != "operator: hold" {
		t.Fatalf("after the probe committed and the operator's Pause ran Pauses = %+v; want the operator's pause", ps)
	}
}

// ADR 0095: Pause and Resume in the caller's transaction write no log line, since the commit is not
// known when they return, so a rolled-back one leaves none; Pauses in that transaction sees its own
// pause, and through the pool it does not.
func TestARolledBackPauseInATransactionWritesNoLogLine(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	c := w.client(pgjobs.Options{Queues: map[string]int{"mail": 1, "scan": 1}})
	must(c.Pause(ctx, w.pool, "scan", "paused through the pool"))
	tx := must(w.pool.Begin(ctx))
	defer tx.Rollback(ctx)
	if _, err := c.Pause(ctx, tx, "mail", "never committed"); err != nil {
		t.Fatal(err)
	}
	if err := c.Resume(ctx, tx, "scan"); err != nil {
		t.Fatal(err)
	}
	if ps := must(c.Pauses(ctx, tx)); len(ps) != 1 || ps[0].Queue != "mail" {
		t.Fatalf("Pauses in the transaction = %+v; want its own pause of mail and scan resumed", ps)
	}
	if ps := must(c.Pauses(ctx, w.pool)); len(ps) != 1 || ps[0].Queue != "scan" {
		t.Fatalf("Pauses through the pool = %+v; want only the committed pause of scan", ps)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	logs := w.logs.String()
	if strings.Contains(logs, "never committed") || strings.Contains(logs, "the queue is resumed") {
		t.Fatalf("a Pause or Resume in a rolled-back transaction was logged:\n%s", logs)
	}
	if !strings.Contains(logs, "paused through the pool") {
		t.Fatalf("the Pause through the pool was not logged:\n%s", logs)
	}
}

// ADR 0095: PauseOf and Pauses refuse what Pause refuses.
func TestPauseOfRefusesAnUndeclaredQueueAndANilQuerier(t *testing.T) {
	w := newWorld(t)
	c := w.client(pgjobs.Options{})
	if _, _, err := c.PauseOf(ctx, w.pool, "nope"); err == nil || !strings.Contains(err.Error(), "not one of Options.Queues") {
		t.Errorf("PauseOf of an undeclared queue = %v", err)
	}
	if _, _, err := c.PauseOf(ctx, nil, pgjobs.DefaultQueue); err == nil || !strings.Contains(err.Error(), "q is nil") {
		t.Errorf("PauseOf through a nil q = %v", err)
	}
	if _, err := c.Pauses(ctx, nil); err == nil || !strings.Contains(err.Error(), "q is nil") {
		t.Errorf("Pauses through a nil q = %v", err)
	}
}
