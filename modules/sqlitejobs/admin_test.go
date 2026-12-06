package sqlitejobs_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/sqlitejobs"
)

func TestRetryRunsAFailedJobAgainAndCancelStopsAnAvailableOne(t *testing.T) {
	w := newWorld(t)
	c := w.client(sqlitejobs.Options{})
	fail := true
	k := c.Kind("send", func(context.Context, sqlitejobs.Job[mail]) error {
		if fail {
			return sqlitejobs.Fail(errors.New("no"))
		}
		return nil
	})
	e := enqueue(t, k, w.pool, mail{})
	work(t, c)
	if r := get(t, c, e.ID); r.State != sqlitejobs.StateFailed {
		t.Fatalf("the job is %s", r.State)
	}
	fail = false
	if err := c.Retry(ctx, e.ID); err != nil {
		t.Fatal(err)
	}
	work(t, c)
	if r := get(t, c, e.ID); r.State != sqlitejobs.StateCompleted || r.Attempt != 1 {
		t.Fatalf("the retried job is %s, attempt %d", r.State, r.Attempt)
	}
	other := enqueue(t, k, w.pool, mail{}, sqlitejobs.EnqueueOptions{Delay: time.Hour})
	if err := c.Cancel(ctx, other.ID); err != nil {
		t.Fatal(err)
	}
	if r := get(t, c, other.ID); r.State != sqlitejobs.StateCancelled || r.FinishedAt.IsZero() {
		t.Fatalf("the cancelled job is %s", r.State)
	}
	if err := c.Cancel(ctx, other.ID); !errors.Is(err, sqlitejobs.ErrFinished) {
		t.Fatalf("a second Cancel: %v", err)
	}
	if err := c.Cancel(ctx, uuid.New()); !errors.Is(err, sqlitejobs.ErrNotFound) {
		t.Fatalf("Cancel of no job: %v", err)
	}
	if err := c.Retry(ctx, uuid.New()); !errors.Is(err, sqlitejobs.ErrNotFound) {
		t.Fatalf("Retry of no job: %v", err)
	}
	if _, err := c.Get(ctx, uuid.New()); !errors.Is(err, sqlitejobs.ErrNotFound) {
		t.Fatalf("Get of no job: %v", err)
	}
}

func TestRetryRefusesAJobWhoseUniqueKeyAnotherJobNowHolds(t *testing.T) {
	w := newWorld(t)
	c := w.client(sqlitejobs.Options{})
	k := c.Kind("sync", func(context.Context, sqlitejobs.Job[mail]) error { return nil })
	first := enqueue(t, k, w.pool, mail{}, sqlitejobs.EnqueueOptions{UniqueKey: "u"})
	work(t, c)
	enqueue(t, k, w.pool, mail{}, sqlitejobs.EnqueueOptions{UniqueKey: "u", Delay: time.Hour})
	if err := c.Retry(ctx, first.ID); err == nil || !strings.Contains(err.Error(), "holds its unique key") {
		t.Fatalf("Retry: %v", err)
	}
}

func TestCancelTellsARunningJobThroughItsContextAndItsResultIsNotRecorded(t *testing.T) {
	w := newWorld(t)
	c := w.client(sqlitejobs.Options{PollEvery: 20 * time.Millisecond})
	started := make(chan uuid.UUID, 1)
	var cause error
	done := make(chan struct{})
	k := c.Kind("long", func(ctx context.Context, job sqlitejobs.Job[mail]) error {
		started <- job.ID
		<-ctx.Done()
		cause = context.Cause(ctx)
		close(done)
		return nil
	})
	enqueue(t, k, w.pool, mail{})
	serve(t, c)
	id := <-started
	if err := c.Cancel(ctx, id); err != nil {
		t.Fatal(err)
	}
	<-done
	if !errors.Is(cause, sqlitejobs.ErrLost) {
		t.Fatalf("the running job's ctx ended with %v, want ErrLost", cause)
	}
	waitFor(t, "the attempt to end", func() bool { return strings.Contains(w.logs.String(), "was no longer this worker's") })
	if r := get(t, c, id); r.State != sqlitejobs.StateCancelled {
		t.Fatalf("the job is %s: the handler's nil after Cancel was recorded", r.State)
	}
}

func TestAPausedQueueIsNotClaimedAndItsJobsRunOnceItIsResumed(t *testing.T) {
	w := newWorld(t)
	c := w.client(sqlitejobs.Options{})
	k := c.Kind("send", func(context.Context, sqlitejobs.Job[mail]) error { return nil })
	if was, err := c.Pause(ctx, w.pool, "default", "the mail provider's quota is spent"); err != nil || was {
		t.Fatalf("Pause = %v, %v; want false, nil", was, err)
	}
	enqueue(t, k, w.pool, mail{})
	if n := work(t, c); n != 0 {
		t.Fatalf("a paused queue ran %d jobs", n)
	}
	ps := must(c.Pauses(ctx))
	if len(ps) != 1 || ps[0].Queue != "default" || ps[0].Reason != "the mail provider's quota is spent" || ps[0].Since.IsZero() {
		t.Fatalf("Pauses = %+v", ps)
	}
	if was, err := c.Pause(ctx, w.pool, "default", "still spent"); err != nil || !was {
		t.Fatalf("Pause of a paused queue = %v, %v; want true, nil", was, err)
	}
	if again := must(c.Pauses(ctx)); again[0] != ps[0] {
		t.Fatalf("pausing again gave %+v; want the first reason and time kept, %+v", again[0], ps[0])
	}
	if err := c.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(w.logs.String(), "sqlitejobs: the queue is paused, so its jobs wait") {
		t.Fatalf("Check did not log the pause:\n%s", w.logs)
	}
	if err := c.Resume(ctx, w.pool, "default"); err != nil {
		t.Fatal(err)
	}
	if n := work(t, c); n != 1 {
		t.Fatalf("after Resume Work ran %d jobs", n)
	}
	if _, err := c.Pause(ctx, w.pool, "smtp", "x"); err == nil || !strings.Contains(err.Error(), "not one of Options.Queues") {
		t.Fatalf("Pause of an undeclared queue: %v", err)
	}
	if _, err := c.Pause(ctx, w.pool, "default", " "); err == nil || !strings.Contains(err.Error(), "the reason is empty") {
		t.Fatalf("Pause with no reason: %v", err)
	}
	if _, err := c.Pause(ctx, nil, "default", "x"); err == nil || !strings.Contains(err.Error(), "db is nil") {
		t.Fatalf("Pause through a nil db: %v", err)
	}
	if err := c.Resume(ctx, nil, "default"); err == nil || !strings.Contains(err.Error(), "db is nil") {
		t.Fatalf("Resume through a nil db: %v", err)
	}
}

// ADR 0095, "A queue is paused and resumed": Pause and Resume in the caller's transaction commit
// with it; one that rolls back leaves the queue as it was.
func TestAPauseAndAResumeInTheCallersTransactionTakeEffectWhenItCommits(t *testing.T) {
	w := newWorld(t)
	c := w.client(sqlitejobs.Options{})
	k := c.Kind("send", func(context.Context, sqlitejobs.Job[mail]) error { return nil })
	tx := must(w.pool.BeginTx(ctx, nil))
	if _, err := c.Pause(ctx, tx, "default", "rolled back"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	enqueue(t, k, w.pool, mail{})
	if n := work(t, c); n != 1 || len(must(c.Pauses(ctx))) != 0 {
		t.Fatalf("after a rolled-back Pause Work ran %d jobs; want 1 and no pause", n)
	}
	tx = must(w.pool.BeginTx(ctx, nil))
	if _, err := c.Pause(ctx, tx, "default", "committed"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	enqueue(t, k, w.pool, mail{})
	if n := work(t, c); n != 0 {
		t.Fatalf("after a committed Pause Work ran %d jobs", n)
	}
	tx = must(w.pool.BeginTx(ctx, nil))
	if err := c.Resume(ctx, tx, "default"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if n := work(t, c); n != 0 {
		t.Fatalf("after a rolled-back Resume Work ran %d jobs", n)
	}
	tx = must(w.pool.BeginTx(ctx, nil))
	if err := c.Resume(ctx, tx, "default"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if n := work(t, c); n != 1 {
		t.Fatalf("after a committed Resume Work ran %d jobs", n)
	}
}

// ADR 0095, "What an operator page needs": Counts splits the available jobs due now from those
// waiting for their time.
func TestCountsSaysHowManyAvailableJobsAreDueAndHowManyWait(t *testing.T) {
	w := newWorld(t)
	c := w.client(sqlitejobs.Options{})
	k := c.Kind("send", func(context.Context, sqlitejobs.Job[mail]) error { return nil })
	for range 2 {
		enqueue(t, k, w.pool, mail{})
	}
	enqueue(t, k, w.pool, mail{}, sqlitejobs.EnqueueOptions{Delay: time.Hour})
	want := sqlitejobs.Count{Queue: "default", State: sqlitejobs.StateAvailable, Jobs: 3, Due: 2}
	if got := must(c.Counts(ctx)); len(got) != 1 || got[0] != want {
		t.Fatalf("Counts = %+v, want %+v", got, want)
	}
}

func TestPruneDeletesCompletedAndFailedJobsPastTheirRetention(t *testing.T) {
	w := newWorld(t)
	clk := bitetest.NewClock()
	c := w.client(sqlitejobs.Options{Clock: clk, KeepCompleted: time.Hour, KeepFailed: 2 * time.Hour})
	k := c.Kind("send", func(_ context.Context, job sqlitejobs.Job[mail]) error {
		if job.Args.To == "fail" {
			return sqlitejobs.Fail(errors.New("no"))
		}
		return nil
	})
	enqueue(t, k, w.pool, mail{To: "ok"})
	enqueue(t, k, w.pool, mail{To: "fail"})
	work(t, c)
	clk.Advance(90 * time.Minute)
	if n := must(c.Prune(ctx)); n != 1 {
		t.Fatalf("Prune deleted %d after 90 minutes, want the completed job", n)
	}
	clk.Advance(time.Hour)
	if n := must(c.Prune(ctx)); n != 1 || w.count() != 0 {
		t.Fatalf("Prune deleted %d after 150 minutes, %d left", n, w.count())
	}
}

func TestListPagesThroughTheJobsNewestFirstAndFiltersByStateAndKind(t *testing.T) {
	w := newWorld(t)
	c := w.client(sqlitejobs.Options{})
	a := c.Kind("a", func(context.Context, sqlitejobs.Job[mail]) error { return nil })
	b := c.Kind("b", func(context.Context, sqlitejobs.Job[mail]) error { return nil })
	for range 3 {
		enqueue(t, a, w.pool, mail{})
	}
	enqueue(t, b, w.pool, mail{})
	page := must(c.List(ctx, sqlitejobs.ListOptions{Kind: "a", Limit: 2}))
	next := must(c.List(ctx, sqlitejobs.ListOptions{Kind: "a", Limit: 2, Before: page[1].ID}))
	if len(page) != 2 || len(next) != 1 || page[0].ID.String() < page[1].ID.String() || next[0].ID.String() > page[1].ID.String() {
		t.Fatalf("pages %v and %v", page, next)
	}
	if got := must(c.List(ctx, sqlitejobs.ListOptions{State: sqlitejobs.StateAvailable})); len(got) != 4 {
		t.Fatalf("%d available jobs listed, want 4", len(got))
	}
	if _, err := c.List(ctx, sqlitejobs.ListOptions{Limit: 1001}); err == nil {
		t.Fatal("a Limit over 1000 was taken")
	}
}
