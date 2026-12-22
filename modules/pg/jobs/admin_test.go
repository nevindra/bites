package jobs_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/pg/jobs"
)

func TestPruneDeletesCompletedAndFailedJobsPastTheirRetentionInBatches(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	clk := bitetest.NewClock()
	c := w.client(jobs.Options{Clock: clk, KeepCompleted: time.Hour, KeepFailed: 24 * time.Hour})
	k := c.Kind("j", func(_ context.Context, job jobs.Job[string]) error {
		if job.Args == "fail" {
			return jobs.Fail(errors.New("no"))
		}
		return nil
	})
	enqueue(t, k, w.pool, "ok")
	enqueue(t, k, w.pool, "fail")
	cancelled := enqueue(t, k, w.pool, "cancel", jobs.EnqueueOptions{Delay: time.Hour})
	pending := enqueue(t, k, w.pool, "pending", jobs.EnqueueOptions{Delay: 1000 * time.Hour})
	c.Cancel(ctx, w.pool, cancelled.ID)
	work(t, c)
	// 2,500 completed rows from long ago, more than two batches.
	if _, err := w.pool.Exec(ctx, `INSERT INTO "`+w.table+`" (id, kind, queue, state, args, priority, attempt, max_attempts, scheduled_at, run_at, created_at, finished_at)
		SELECT gen_random_uuid(), 'j', 'default', 'completed', '"old"', 0, 1, 20, $1, $1, $1, $1 FROM generate_series(1, 2500)`, clk.Now().Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if n, err := c.Prune(ctx); err != nil || n != 2500 {
		t.Fatalf("Prune = %d, %v; want the 2500 old completed rows", n, err)
	}
	clk.Advance(time.Hour + time.Second)
	if n, _ := c.Prune(ctx); n != 1 {
		t.Fatalf("an hour later Prune deleted %d, want the one completed job", n)
	}
	clk.Advance(24 * time.Hour)
	if n, _ := c.Prune(ctx); n != 2 {
		t.Fatalf("a day later Prune deleted %d, want the failed and the cancelled job", n)
	}
	if rs := must(c.List(ctx, jobs.ListOptions{})); len(rs) != 1 || rs[0].ID != pending.ID {
		t.Fatalf("left %d jobs; only the pending one should be", len(rs))
	}
}

func TestRetryRunsAFailedJobAgainWithFreshAttemptsAndRefusesARunningOne(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	c := w.client(jobs.Options{})
	fail := true
	var retryErr error
	var k *jobs.Kind[string]
	k = c.Kind("j", func(_ context.Context, job jobs.Job[string]) error {
		if job.Args == "self" {
			retryErr = c.Retry(ctx, w.pool, job.ID)
			return nil
		}
		if fail {
			return errors.New("down")
		}
		return nil
	}, jobs.KindOptions{MaxAttempts: 1})
	e := enqueue(t, k, w.pool, "x")
	work(t, c)
	if r := get(t, c, e.ID); r.State != jobs.StateFailed {
		t.Fatalf("the job is %s", r.State)
	}
	if err := c.Retry(ctx, w.pool, e.ID); err != nil {
		t.Fatal(err)
	}
	r := get(t, c, e.ID)
	if r.State != jobs.StateAvailable || r.Attempt != 0 || !r.FinishedAt.IsZero() || r.LastError != "down" {
		t.Fatalf("a retried job is %s, attempt %d, finished %v, %q", r.State, r.Attempt, r.FinishedAt, r.LastError)
	}
	fail = false
	if n := work(t, c); n != 1 || get(t, c, e.ID).State != jobs.StateCompleted {
		t.Fatal("the retried job did not run to completion")
	}
	enqueue(t, k, w.pool, "self")
	work(t, c)
	if !errors.Is(retryErr, jobs.ErrRunning) {
		t.Fatalf("Retry of a running job: %v, want ErrRunning", retryErr)
	}
	if err := c.Retry(ctx, w.pool, uuid.UUID{9}); !errors.Is(err, jobs.ErrNotFound) {
		t.Fatalf("Retry of no job: %v", err)
	}
	// A retried job whose key another job now holds is refused, naming why.
	keyed := enqueue(t, k, w.pool, "x", jobs.EnqueueOptions{UniqueKey: "k", MaxAttempts: 1})
	fail = true
	work(t, c)
	enqueue(t, k, w.pool, "y", jobs.EnqueueOptions{UniqueKey: "k", Delay: time.Hour})
	if err := c.Retry(ctx, w.pool, keyed.ID); err == nil || !strings.Contains(err.Error(), "holds its unique key") {
		t.Fatalf("Retry under a held key: %v", err)
	}
	if err := c.Retry(ctx, nil, e.ID); err == nil || !strings.Contains(err.Error(), "q is nil") {
		t.Fatalf("Retry with nil q: %v", err)
	}
	if err := c.Cancel(ctx, nil, e.ID); err == nil || !strings.Contains(err.Error(), "q is nil") {
		t.Fatalf("Cancel with nil q: %v", err)
	}
}

func TestARetryRefusedForItsUniqueKeyLeavesTheCallersTransactionUsable(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	c := w.client(jobs.Options{})
	k := c.Kind("j", func(context.Context, jobs.Job[string]) error { return jobs.Fail(errors.New("down")) })
	old := enqueue(t, k, w.pool, "old", jobs.EnqueueOptions{UniqueKey: "u"})
	work(t, c)
	holder := enqueue(t, k, w.pool, "holder", jobs.EnqueueOptions{UniqueKey: "u"})
	tx, err := w.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := c.Retry(ctx, tx, old.ID); err == nil || !strings.Contains(err.Error(), "holds its unique key; cancel that one first") {
		t.Fatalf("Retry while another job holds the key: %v", err)
	}
	// What the refusal says to do, in the same transaction.
	if err := c.Cancel(ctx, tx, holder.ID); err != nil {
		t.Fatalf("Cancel in the transaction the refusal was in: %v", err)
	}
	if err := c.Retry(ctx, tx, old.ID); err != nil {
		t.Fatalf("Retry once the key is free: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if o, h := get(t, c, old.ID), get(t, c, holder.ID); o.State != jobs.StateAvailable || h.State != jobs.StateCancelled {
		t.Fatalf("the retried job is %s and the holder %s, want available and cancelled", o.State, h.State)
	}
}

func TestRetryAndCancelInATransactionCommitOrRollBackWithTheCallersWrites(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	fx := w.effects()
	c := w.client(jobs.Options{})
	k := c.Kind("j", func(_ context.Context, _ jobs.Job[string]) error {
		return jobs.Fail(errors.New("down"))
	})
	e := enqueue(t, k, w.pool, "x")
	work(t, c)
	if r := get(t, c, e.ID); r.State != jobs.StateFailed {
		t.Fatalf("job is %s, want failed", r.State)
	}

	// A Retry in a transaction that rolls back leaves the job failed and the caller's write undone.
	tx, err := w.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO "`+fx+`" VALUES ($1, 1)`, e.ID.String()); err != nil {
		t.Fatal(err)
	}
	if err := c.Retry(ctx, tx, e.ID); err != nil {
		t.Fatalf("Retry in tx: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if r := get(t, c, e.ID); r.State != jobs.StateFailed || w.count(fx) != 0 {
		t.Fatalf("after rollback: state=%s writes=%d; want failed with 0 writes", r.State, w.count(fx))
	}

	// A Retry in a transaction that commits lands atomically with the caller's write.
	tx, err = w.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO "`+fx+`" VALUES ($1, 2)`, e.ID.String()); err != nil {
		t.Fatal(err)
	}
	if err := c.Retry(ctx, tx, e.ID); err != nil {
		t.Fatalf("Retry in tx: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if r := get(t, c, e.ID); r.State != jobs.StateAvailable || w.count(fx) != 1 {
		t.Fatalf("after commit: state=%s writes=%d; want available with 1 write", r.State, w.count(fx))
	}

	// A Cancel in a transaction that rolls back leaves the job available; one that commits cancels it.
	tx, err = w.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Cancel(ctx, tx, e.ID); err != nil {
		t.Fatalf("Cancel in tx: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if r := get(t, c, e.ID); r.State != jobs.StateAvailable {
		t.Fatalf("after Cancel rollback: state=%s, want available", r.State)
	}
	tx, err = w.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO "`+fx+`" VALUES ($1, 3)`, e.ID.String()); err != nil {
		t.Fatal(err)
	}
	if err := c.Cancel(ctx, tx, e.ID); err != nil {
		t.Fatalf("Cancel in tx: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if r := get(t, c, e.ID); r.State != jobs.StateCancelled || w.count(fx) != 2 {
		t.Fatalf("after Cancel commit: state=%s writes=%d; want cancelled with 2 writes", r.State, w.count(fx))
	}
}

// ADR 0095, "What an operator page needs": Counts splits the available jobs due now from those
// waiting for their time, so a queue that is behind reads apart from one that holds delayed jobs, and
// OldestDue is the run time of the due job that has waited longest, so how far behind it is reads too.
func TestCountsSaysHowManyAvailableJobsAreDueHowManyWaitAndSinceWhenTheOldestDueWaited(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	c := w.client(jobs.Options{})
	k := c.Kind("send", func(context.Context, jobs.Job[mail]) error { return nil })
	first := enqueue(t, k, w.pool, mail{})
	enqueue(t, k, w.pool, mail{})
	enqueue(t, k, w.pool, mail{}, jobs.EnqueueOptions{Delay: time.Hour})
	want := jobs.Count{Queue: jobs.DefaultQueue, State: jobs.StateAvailable, Jobs: 3, Due: 2, OldestDue: get(t, c, first.ID).RunAt}
	got := must(c.Counts(ctx))
	if len(got) != 1 || got[0].Jobs != want.Jobs || got[0].Due != want.Due || !got[0].OldestDue.Equal(want.OldestDue) {
		t.Fatalf("Counts = %+v, want %+v", got, want)
	}
}

func TestCountsListAndGetDescribeTheJobsOfEachQueueAndState(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	c := w.client(jobs.Options{Queues: map[string]int{"mail": 1, "text": 1}})
	k := c.Kind("send", func(context.Context, jobs.Job[mail]) error { return nil }, jobs.KindOptions{Queue: c.Named("mail")})
	var ids []uuid.UUID
	for range 3 {
		ids = append(ids, enqueue(t, k, w.pool, mail{To: "a@b"}).ID)
	}
	later := enqueue(t, k, w.pool, mail{}, jobs.EnqueueOptions{Queue: c.Named("text"), Delay: time.Hour, Priority: 7, UniqueKey: "u"})
	work(t, c)
	want := []jobs.Count{{Queue: "mail", State: jobs.StateCompleted, Jobs: 3}, {Queue: "text", State: jobs.StateAvailable, Jobs: 1}}
	if got := must(c.Counts(ctx)); len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("Counts = %+v, want %+v", got, want)
	}
	all := must(c.List(ctx, jobs.ListOptions{}))
	if len(all) != 4 || all[0].ID != later.ID || all[3].ID != ids[0] {
		t.Fatalf("List is not newest first: %v", all)
	}
	page := must(c.List(ctx, jobs.ListOptions{Limit: 2}))
	next := must(c.List(ctx, jobs.ListOptions{Limit: 2, Before: page[1].ID}))
	if len(page) != 2 || len(next) != 2 || next[0].ID != ids[1] || next[1].ID != ids[0] {
		t.Fatalf("paging gave %v then %v", page, next)
	}
	if rs := must(c.List(ctx, jobs.ListOptions{State: jobs.StateAvailable, Queue: "text", Kind: "send"})); len(rs) != 1 || rs[0].ID != later.ID {
		t.Fatalf("List by state, queue and kind gave %v", rs)
	}
	r := get(t, c, later.ID)
	if r.Kind != "send" || r.Queue != "text" || r.Priority != 7 || r.UniqueKey != "u" || r.MaxAttempts != jobs.DefaultMaxAttempts || !r.ScheduledAt.Equal(r.RunAt) || !r.RunAt.After(r.CreatedAt) || !r.AttemptedAt.IsZero() {
		t.Fatalf("Get = %+v", r)
	}
	if _, err := c.Get(ctx, uuid.UUID{}); !errors.Is(err, jobs.ErrNotFound) {
		t.Fatalf("Get of no job: %v", err)
	}
	if _, err := c.List(ctx, jobs.ListOptions{Limit: 1001}); err == nil {
		t.Fatal("a limit over 1000 was taken")
	}
}

func TestTheErrorsOfAnAdminCallThatBlameTheCallerStateTheirStatus(t *testing.T) {
	for want, err := range map[int]error{404: jobs.ErrNotFound, 409: jobs.ErrRunning} {
		var hs bites.HasStatus
		if !errors.As(err, &hs) || hs.HTTPError().Status != want {
			t.Errorf("%v: want status %d", err, want)
		}
	}
	var hs bites.HasStatus
	if !errors.As(jobs.ErrFinished, &hs) || hs.HTTPError().Status != 409 {
		t.Errorf("ErrFinished is not a 409")
	}
}

// With a poll of an hour, only the wake-up of Retry and of Resume can start these jobs in time.
func TestRetryAndResumeWakeAWorkerThatWaitsForItsNextPoll(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	c := w.client(jobs.Options{Notify: newNotifier(w), PollEvery: time.Hour})
	ran := make(chan string, 4)
	k := c.Kind("k", func(_ context.Context, job jobs.Job[mail]) error {
		ran <- job.Args.To
		return jobs.Fail(errors.New("no"))
	})
	first := enqueue(t, k, w.pool, mail{To: "retried"})
	serve(t, c)
	want := func(what, name string) {
		t.Helper()
		select {
		case got := <-ran:
			if got != name {
				t.Fatalf("%s ran %q, want %q", what, got, name)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("five seconds after %s the Worker has not claimed: nothing woke it", what)
		}
	}
	// idle returns once the Worker has looked for jobs, found none and waits.
	idle := func() { time.Sleep(300 * time.Millisecond) }

	want("the start", "retried")
	waitFor(t, "the first attempt to be recorded", func() bool { return get(t, c, first.ID).State == jobs.StateFailed })
	idle()
	if err := c.Retry(ctx, w.pool, first.ID); err != nil {
		t.Fatal(err)
	}
	want("Retry", "retried")

	if _, err := c.Pause(ctx, w.pool, jobs.DefaultQueue, "a test"); err != nil {
		t.Fatal(err)
	}
	enqueue(t, k, w.pool, mail{To: "paused"})
	idle()
	select {
	case got := <-ran:
		t.Fatalf("%q ran while its queue was paused", got)
	default:
	}
	if err := c.Resume(ctx, w.pool, jobs.DefaultQueue); err != nil {
		t.Fatal(err)
	}
	want("Resume", "paused")
}

func TestListCoversAllFilterCombinationsAndUsesPrimaryKeyIndexForKeysetPagination(t *testing.T) {
	w := newWorld(t)
	c := w.client(jobs.Options{Queues: map[string]int{"default": 1, "mail": 1}})
	// One job of each kind in each queue in each state, twice: a filter that is not applied, or is
	// applied to another column, lists a job it should not.
	kinds := []*jobs.Kind[mail]{
		c.Kind("a", func(context.Context, jobs.Job[mail]) error { return nil }),
		c.Kind("b", func(context.Context, jobs.Job[mail]) error { return nil }),
	}
	type stored struct {
		id                 uuid.UUID
		state, queue, kind string
	}
	var all []stored // oldest first
	for range 2 {
		for i := range 8 {
			k, queue, state := kinds[i&1], []string{"default", "mail"}[i>>1&1], jobs.StateAvailable
			e := enqueue(t, k, w.pool, mail{}, jobs.EnqueueOptions{Queue: c.Named(queue)})
			if i&4 != 0 {
				state = jobs.StateCancelled
				if err := c.Cancel(ctx, w.pool, e.ID); err != nil {
					t.Fatal(err)
				}
			}
			all = append(all, stored{e.ID, string(state), queue, k.Name()})
		}
	}
	slices.SortFunc(all, func(a, b stored) int { return strings.Compare(a.id.String(), b.id.String()) })
	before := all[12].id
	for mask := range 16 {
		var o jobs.ListOptions
		if mask&8 != 0 {
			o.State = jobs.StateAvailable
		}
		if mask&4 != 0 {
			o.Queue = "default"
		}
		if mask&2 != 0 {
			o.Kind = "a"
		}
		if mask&1 != 0 {
			o.Before = before
		}
		rows, err := c.List(ctx, o)
		if err != nil {
			t.Fatalf("mask=%d List(%+v): %v", mask, o, err)
		}
		var got, want []uuid.UUID
		for _, r := range rows {
			got = append(got, r.ID)
		}
		for _, j := range slices.Backward(all) {
			if (o.State == "" || j.state == string(o.State)) && (o.Queue == "" || j.queue == o.Queue) &&
				(o.Kind == "" || j.kind == o.Kind) && (mask&1 == 0 || j.id.String() < before.String()) {
				want = append(want, j.id)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("mask=%d: List(%+v) returned %d jobs, want %d, newest first:\n got %v\nwant %v", mask, o, len(got), len(want), got, want)
		}
	}
	// A page after Before is a range of the primary key. A table of sixteen rows is read whole
	// whatever it has, so the sequential scan is turned off to see what else there is.
	tx, err := w.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SET LOCAL enable_seqscan = off`); err != nil {
		t.Fatal(err)
	}
	found, err := tx.Query(ctx, `EXPLAIN (COSTS OFF) SELECT id FROM "`+w.table+`" WHERE id < $1 ORDER BY id DESC LIMIT $2`, [16]byte(before), 10)
	if err != nil {
		t.Fatal(err)
	}
	lines, err := pgx.CollectRows(found, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if plan := strings.Join(lines, "\n"); !strings.Contains(plan, "_pkey") || !strings.Contains(plan, "Index Cond: (id < ") || strings.Contains(plan, "Sort") {
		t.Fatalf("a page after Before is not a range of the primary key:\n%s", plan)
	}
}
