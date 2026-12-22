package jobs_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/sqlite"
	"github.com/nevindra/bites/modules/sqlite/jobs"
)

func TestRetryRunsAFailedJobAgainAndCancelStopsAnAvailableOne(t *testing.T) {
	w := newWorld(t)
	c := w.client(jobs.Options{})
	fail := true
	k := c.Kind("send", func(context.Context, jobs.Job[mail]) error {
		if fail {
			return jobs.Fail(errors.New("no"))
		}
		return nil
	})
	e := enqueue(t, k, w.pool, mail{})
	work(t, c)
	if r := get(t, c, e.ID); r.State != jobs.StateFailed {
		t.Fatalf("the job is %s", r.State)
	}
	fail = false
	if err := c.Retry(ctx, w.pool, e.ID); err != nil {
		t.Fatal(err)
	}
	work(t, c)
	if r := get(t, c, e.ID); r.State != jobs.StateCompleted || r.Attempt != 1 {
		t.Fatalf("the retried job is %s, attempt %d", r.State, r.Attempt)
	}
	other := enqueue(t, k, w.pool, mail{}, jobs.EnqueueOptions{Delay: time.Hour})
	if err := c.Cancel(ctx, w.pool, other.ID); err != nil {
		t.Fatal(err)
	}
	if r := get(t, c, other.ID); r.State != jobs.StateCancelled || r.FinishedAt.IsZero() {
		t.Fatalf("the cancelled job is %s", r.State)
	}
	if err := c.Cancel(ctx, w.pool, other.ID); !errors.Is(err, jobs.ErrFinished) {
		t.Fatalf("a second Cancel: %v", err)
	}
	if err := c.Cancel(ctx, w.pool, uuid.New()); !errors.Is(err, jobs.ErrNotFound) {
		t.Fatalf("Cancel of no job: %v", err)
	}
	if err := c.Retry(ctx, w.pool, uuid.New()); !errors.Is(err, jobs.ErrNotFound) {
		t.Fatalf("Retry of no job: %v", err)
	}
	if _, err := c.Get(ctx, uuid.New()); !errors.Is(err, jobs.ErrNotFound) {
		t.Fatalf("Get of no job: %v", err)
	}
}

func TestRetryRefusesAJobWhoseUniqueKeyAnotherJobNowHolds(t *testing.T) {
	w := newWorld(t)
	c := w.client(jobs.Options{})
	k := c.Kind("sync", func(context.Context, jobs.Job[mail]) error { return nil })
	first := enqueue(t, k, w.pool, mail{}, jobs.EnqueueOptions{UniqueKey: "u"})
	work(t, c)
	enqueue(t, k, w.pool, mail{}, jobs.EnqueueOptions{UniqueKey: "u", Delay: time.Hour})
	if err := c.Retry(ctx, w.pool, first.ID); err == nil || !strings.Contains(err.Error(), "holds its unique key") {
		t.Fatalf("Retry: %v", err)
	}
}

func TestCancelTellsARunningJobThroughItsContextAndItsResultIsNotRecorded(t *testing.T) {
	w := newWorld(t)
	c := w.client(jobs.Options{PollEvery: 20 * time.Millisecond})
	started := make(chan uuid.UUID, 1)
	var cause error
	done := make(chan struct{})
	k := c.Kind("long", func(ctx context.Context, job jobs.Job[mail]) error {
		started <- job.ID
		<-ctx.Done()
		cause = context.Cause(ctx)
		close(done)
		return nil
	})
	enqueue(t, k, w.pool, mail{})
	serve(t, c)
	id := <-started
	if err := c.Cancel(ctx, w.pool, id); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second): // the first heartbeat, which would tell it too, comes after ten
		t.Fatal("five seconds after Cancel through the pool the job of this process has not been told")
	}
	if !errors.Is(cause, jobs.ErrLost) {
		t.Fatalf("the running job's ctx ended with %v, want ErrLost", cause)
	}
	waitFor(t, "the attempt to end", func() bool { return strings.Contains(w.logs.String(), "was no longer this worker's") })
	if r := get(t, c, id); r.State != jobs.StateCancelled {
		t.Fatalf("the job is %s: the handler's nil after Cancel was recorded", r.State)
	}
}

func TestAPausedQueueIsNotClaimedAndItsJobsRunOnceItIsResumed(t *testing.T) {
	w := newWorld(t)
	c := w.client(jobs.Options{})
	k := c.Kind("send", func(context.Context, jobs.Job[mail]) error { return nil })
	if was, err := c.Pause(ctx, w.pool, "default", "the mail provider's quota is spent"); err != nil || was {
		t.Fatalf("Pause = %v, %v; want false, nil", was, err)
	}
	enqueue(t, k, w.pool, mail{})
	if n := work(t, c); n != 0 {
		t.Fatalf("a paused queue ran %d jobs", n)
	}
	ps := must(c.Pauses(ctx, w.pool))
	if len(ps) != 1 || ps[0].Queue != "default" || ps[0].Reason != "the mail provider's quota is spent" || ps[0].Since.IsZero() {
		t.Fatalf("Pauses = %+v", ps)
	}
	if err := c.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(w.logs.String(), "sqlite/jobs: the queue is paused, so its jobs wait") || !strings.Contains(w.logs.String(), "quota is spent") {
		t.Fatalf("Check did not log the pause and its reason:\n%s", w.logs)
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
	if err := c.Resume(ctx, w.pool, "smtp"); err == nil || !strings.Contains(err.Error(), "not one of Options.Queues") {
		t.Fatalf("Resume of an undeclared queue: %v", err)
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
	c := w.client(jobs.Options{})
	k := c.Kind("send", func(context.Context, jobs.Job[mail]) error { return nil })
	tx := must(w.pool.BeginTx(ctx, nil))
	if _, err := c.Pause(ctx, tx, "default", "rolled back"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	enqueue(t, k, w.pool, mail{})
	if n := work(t, c); n != 1 || len(must(c.Pauses(ctx, w.pool))) != 0 {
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
// waiting for their time, and OldestDue is the run time of the due job that has waited longest.
func TestCountsSaysHowManyAvailableJobsAreDueHowManyWaitAndSinceWhenTheOldestDueWaited(t *testing.T) {
	w := newWorld(t)
	c := w.client(jobs.Options{})
	k := c.Kind("send", func(context.Context, jobs.Job[mail]) error { return nil })
	first := enqueue(t, k, w.pool, mail{})
	enqueue(t, k, w.pool, mail{})
	enqueue(t, k, w.pool, mail{}, jobs.EnqueueOptions{Delay: time.Hour})
	want := jobs.Count{Queue: "default", State: jobs.StateAvailable, Jobs: 3, Due: 2, OldestDue: get(t, c, first.ID).RunAt}
	if got := must(c.Counts(ctx)); len(got) != 1 || got[0].Jobs != want.Jobs || got[0].Due != want.Due || !got[0].OldestDue.Equal(want.OldestDue) {
		t.Fatalf("Counts = %+v, want %+v", got, want)
	}
}

func TestPruneDeletesCompletedAndFailedJobsPastTheirRetention(t *testing.T) {
	w := newWorld(t)
	clk := bitetest.NewClock()
	c := w.client(jobs.Options{Clock: clk, KeepCompleted: time.Hour, KeepFailed: 2 * time.Hour})
	k := c.Kind("send", func(_ context.Context, job jobs.Job[mail]) error {
		if job.Args.To == "fail" {
			return jobs.Fail(errors.New("no"))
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

func TestPruneDeletesEveryOldJobInBatchesOfAThousand(t *testing.T) {
	w := newWorld(t)
	c := w.client(jobs.Options{})
	old := time.Now().Add(-30 * 24 * time.Hour).UTC().Format("2006-01-02T15:04:05.000Z")
	for _, n := range []int{1000, 1001, 2500} {
		if _, err := w.pool.ExecContext(ctx, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < $1)
			INSERT INTO bites_jobs (id, kind, queue, state, args, priority, attempt, max_attempts, scheduled_at, run_at, created_at, finished_at)
			SELECT printf('00000000-0000-7000-8000-%012x', i), 'k', 'default', 'completed', '{}', 0, 1, 20, $2, $2, $2, $2 FROM n`, n, old); err != nil {
			t.Fatal(err)
		}
		if got := must(c.Prune(ctx)); got != n || w.count() != 0 {
			t.Fatalf("Prune deleted %d of %d old jobs, %d left", got, n, w.count())
		}
	}
}

func TestListPagesThroughTheJobsNewestFirstAndFiltersByStateAndKind(t *testing.T) {
	w := newWorld(t)
	c := w.client(jobs.Options{})
	a := c.Kind("a", func(context.Context, jobs.Job[mail]) error { return nil })
	b := c.Kind("b", func(context.Context, jobs.Job[mail]) error { return nil })
	for range 3 {
		enqueue(t, a, w.pool, mail{})
	}
	enqueue(t, b, w.pool, mail{})
	page := must(c.List(ctx, jobs.ListOptions{Kind: "a", Limit: 2}))
	next := must(c.List(ctx, jobs.ListOptions{Kind: "a", Limit: 2, Before: page[1].ID}))
	if len(page) != 2 || len(next) != 1 || page[0].ID.String() < page[1].ID.String() || next[0].ID.String() > page[1].ID.String() {
		t.Fatalf("pages %v and %v", page, next)
	}
	if got := must(c.List(ctx, jobs.ListOptions{State: jobs.StateAvailable})); len(got) != 4 {
		t.Fatalf("%d available jobs listed, want 4", len(got))
	}
	if _, err := c.List(ctx, jobs.ListOptions{Limit: 1001}); err == nil {
		t.Fatal("a Limit over 1000 was taken")
	}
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
	type planRow struct {
		ID      int64  `db:"id"`
		Parent  int64  `db:"parent"`
		Notused int64  `db:"notused"`
		Detail  string `db:"detail"`
	}
	planQ := sqlite.NewQuery[planRow](`EXPLAIN QUERY PLAN SELECT id FROM bites_jobs WHERE id < $1 ORDER BY id DESC LIMIT $2`)
	plan, err := planQ.All(ctx, w.pool, before.String(), 10)
	if err != nil {
		t.Fatal(err)
	}
	var details []string
	for _, r := range plan {
		details = append(details, r.Detail)
	}
	joined := strings.Join(details, " | ")
	if !strings.Contains(joined, "SEARCH bites_jobs USING") || !strings.Contains(joined, "id<?") {
		t.Fatalf("expected PK index range seek for keyset pagination, got: %s", joined)
	}
}

// ADR 0095, "A queue is paused and resumed": the last Pause says why the queue waits, so an
// operator's Pause replaces the reason of an automatic one, reports that the queue was paused, and
// keeps the time the queue was first paused.
func TestAnOperatorsPauseReplacesAnAutomaticPausesReasonAndKeepsItsTime(t *testing.T) {
	w := newWorld(t)
	clk := bitetest.NewClock()
	c := w.client(jobs.Options{Clock: clk})
	if was, err := c.Pause(ctx, w.pool, "default", "probe: the provider answers 503"); err != nil || was {
		t.Fatalf("the probe's Pause = %v, %v; want false, nil", was, err)
	}
	first := must(c.Pauses(ctx, w.pool))[0]
	clk.Advance(time.Minute)
	if was, err := c.Pause(ctx, w.pool, "default", "operator: the contract is renegotiated"); err != nil || !was {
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

// ADR 0095: a PauseOf in the caller's transaction, begun IMMEDIATE, holds off a Pause of another
// process on the file until the transaction commits, so a probe that read its own automatic pause
// and resumes it cannot undo an operator's Pause made in between, and a probe that read "not
// paused" cannot overwrite one.
func TestAPauseOfInATransactionHoldsOffAConcurrentPauseUntilCommit(t *testing.T) {
	for _, tc := range []struct {
		name     string
		paused   bool
		thenDoes func(c *jobs.Queue, tx sqlite.DB) error
	}{
		{"the probe resumes its own pause", true, func(c *jobs.Queue, tx sqlite.DB) error { return c.Resume(ctx, tx, "default") }},
		{"the probe pauses a queue it read as not paused", false, func(c *jobs.Queue, tx sqlite.DB) error {
			_, err := c.Pause(ctx, tx, "default", "probe: down")
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			c := w.client(jobs.Options{})
			operator := w.clientOn(w.open(), jobs.Options{})
			if tc.paused {
				must(c.Pause(ctx, w.pool, "default", "probe: down"))
			}
			tx := must(w.pool.BeginTx(ctx, nil))
			defer tx.Rollback()
			if p, paused, err := c.PauseOf(ctx, tx, "default"); err != nil || paused != tc.paused || (paused && p.Reason != "probe: down") {
				t.Fatalf("PauseOf = %+v, %v, %v; want paused %v", p, paused, err, tc.paused)
			}
			done := make(chan error, 1)
			other := w.open()
			go func() {
				_, err := operator.Pause(ctx, other, "default", "operator: hold")
				done <- err
			}()
			select {
			case err := <-done:
				t.Fatalf("the operator's Pause returned (%v) while the probe's transaction held the write lock", err)
			case <-time.After(300 * time.Millisecond):
			}
			if err := tc.thenDoes(c, tx); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if ps := must(c.Pauses(ctx, w.pool)); len(ps) != 1 || ps[0].Reason != "operator: hold" {
				t.Fatalf("Pauses = %+v; want the operator's pause", ps)
			}
		})
	}
}

// ADR 0095: Pause and Resume in the caller's transaction write no log line, since the commit is not
// known when they return, so a rolled-back one leaves none; Pauses in that transaction sees its own
// pause.
func TestARolledBackPauseInATransactionWritesNoLogLine(t *testing.T) {
	w := newWorld(t)
	c := w.client(jobs.Options{Queues: map[string]int{"mail": 1, "scan": 1}})
	must(c.Pause(ctx, w.pool, "scan", "paused through the pool"))
	tx := must(w.pool.BeginTx(ctx, nil))
	defer tx.Rollback()
	if _, err := c.Pause(ctx, tx, "mail", "never committed"); err != nil {
		t.Fatal(err)
	}
	if err := c.Resume(ctx, tx, "scan"); err != nil {
		t.Fatal(err)
	}
	if ps := must(c.Pauses(ctx, tx)); len(ps) != 1 || ps[0].Queue != "mail" {
		t.Fatalf("Pauses in the transaction = %+v; want its own pause of mail and scan resumed", ps)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	logs := w.logs.String()
	if strings.Contains(logs, "never committed") || strings.Contains(logs, "the queue is resumed") {
		t.Fatalf("a Pause or Resume in a rolled-back transaction was logged:\n%s", logs)
	}
	if !strings.Contains(logs, "paused through the pool") {
		t.Fatalf("the Pause through the pool was not logged:\n%s", logs)
	}
	if _, _, err := c.PauseOf(ctx, w.pool, "smtp"); err == nil || !strings.Contains(err.Error(), "not one of Options.Queues") {
		t.Fatalf("PauseOf of an undeclared queue: %v", err)
	}
	if _, _, err := c.PauseOf(ctx, nil, "mail"); err == nil || !strings.Contains(err.Error(), "db is nil") {
		t.Fatalf("PauseOf through a nil db: %v", err)
	}
	if _, err := c.Pauses(ctx, nil); err == nil || !strings.Contains(err.Error(), "db is nil") {
		t.Fatalf("Pauses through a nil db: %v", err)
	}
}

// With a poll of an hour, only the wake-up of Retry and of Resume can start these jobs in time.
func TestRetryAndResumeWakeAWorkerThatWaitsForItsNextPoll(t *testing.T) {
	w := newWorld(t)
	c := w.client(jobs.Options{PollEvery: time.Hour})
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
