package jobs_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/pg/jobs"
)

// effects is a table of the handler's own writes, one row per write, beside the world's jobs.
func (w *world) effects() string {
	w.t.Helper()
	name := w.table + "_effects"
	if _, err := w.pool.Exec(ctx, `CREATE TABLE "`+name+`" (job uuid NOT NULL, attempt int NOT NULL)`); err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(func() { w.pool.Exec(context.Background(), `DROP TABLE IF EXISTS "`+name+`"`) })
	return name
}

func (w *world) count(table string) int {
	w.t.Helper()
	var n int
	if err := w.pool.QueryRow(ctx, `SELECT count(*) FROM "`+table+`"`).Scan(&n); err != nil {
		w.t.Fatal(err)
	}
	return n
}

// ADR 0095, "A handler's writes can be fenced and its job completed in its own transaction": the
// effect and the completion commit together, and a rollback leaves neither.
func TestAJobCompletedInTheHandlersTransactionCommitsWithItsWriteOrNotAtAll(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	fx := w.effects()
	c := w.client(jobs.Options{})
	rollback := true
	k := c.Kind("write", func(ctx context.Context, job jobs.Job[mail]) error {
		tx, err := w.pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `INSERT INTO "`+fx+`" VALUES ($1, $2)`, job.ID.String(), job.Attempt); err != nil {
			return err
		}
		if err := job.Complete(ctx, tx); err != nil {
			return err
		}
		if rollback {
			return errors.New("the handler rolls back after Complete")
		}
		return tx.Commit(ctx)
	})
	e := enqueue(t, k, w.pool, mail{})
	work(t, c)
	if r := get(t, c, e.ID); r.State != jobs.StateAvailable || w.count(fx) != 0 {
		t.Fatalf("after a rollback the job is %s with %d writes; want available with none", r.State, w.count(fx))
	}
	rollback = false
	// The back-off of the failed attempt is on the real clock; make the job due now.
	if _, err := w.pool.Exec(ctx, `UPDATE "`+w.table+`" SET run_at = now() - interval '1 minute'`); err != nil {
		t.Fatal(err)
	}
	work(t, c)
	if r := get(t, c, e.ID); r.State != jobs.StateCompleted || w.count(fx) != 1 || r.FinishedAt.IsZero() {
		t.Fatalf("after a commit the job is %s with %d writes; want completed with one", r.State, w.count(fx))
	}
	if strings.Contains(w.logs.String(), "no longer this worker's") {
		t.Fatalf("a job completed in its transaction was logged as lost:\n%s", w.logs)
	}
}

// ADR 0095: a handler that completes its job in its transaction and then returns an error leaves
// the job completed, and the error is logged rather than lost or recorded as a failed attempt.
func TestAnErrorAfterACommittedCompleteIsLoggedAndTheJobStaysCompleted(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	c := w.client(jobs.Options{})
	k := c.Kind("late-error", func(ctx context.Context, job jobs.Job[mail]) error {
		tx, err := w.pool.Begin(ctx)
		if err != nil {
			return err
		}
		if err := job.Complete(ctx, tx); err != nil {
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		return errors.New("a mistake after the commit")
	})
	e := enqueue(t, k, w.pool, mail{})
	work(t, c)
	if r := get(t, c, e.ID); r.State != jobs.StateCompleted || r.LastError != "" || !r.LeaseUntil.IsZero() {
		t.Fatalf("the job is %s with last error %q and lease %v; want completed with neither", r.State, r.LastError, r.LeaseUntil)
	}
	if !strings.Contains(w.logs.String(), "completed the job in its transaction and then returned an error") || !strings.Contains(w.logs.String(), "a mistake after the commit") {
		t.Fatalf("the late error was not logged:\n%s", w.logs)
	}
}

// ADR 0095: a run whose lease ran out and whose job was taken back by a second run cannot fence
// or complete; its write is refused with ErrLost, and the second run's stands alone.
func TestARunThatLostItsJobCannotFenceOrCompleteAndItsWriteIsRefused(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	fx := w.effects()
	clk := bitetest.NewClock()
	c := w.client(jobs.Options{Clock: clk, Lease: time.Second})
	started := make(chan int, 2)
	release := make(chan struct{})
	results := make(chan error, 2)
	k := c.Kind("slow", func(ctx context.Context, job jobs.Job[mail]) error {
		started <- job.Attempt
		if job.Attempt == 1 {
			<-release
		}
		tx, err := w.pool.Begin(context.WithoutCancel(ctx))
		if err != nil {
			return err
		}
		defer tx.Rollback(context.WithoutCancel(ctx))
		ferr := job.Fence(context.WithoutCancel(ctx), tx)
		if ferr == nil {
			tx.Exec(ctx, `INSERT INTO "`+fx+`" VALUES ($1, $2)`, job.ID.String(), job.Attempt)
			ferr = job.Complete(context.WithoutCancel(ctx), tx)
		}
		if ferr == nil {
			ferr = tx.Commit(context.WithoutCancel(ctx))
		}
		results <- ferr
		return ferr
	})
	enqueue(t, k, w.pool, mail{})
	first := make(chan struct{})
	go func() { defer close(first); c.Work(context.Background()) }()
	if a := <-started; a != 1 {
		t.Fatalf("the first run is attempt %d", a)
	}
	clk.Advance(2 * time.Second) // the first run's lease runs out: Work has no heartbeat
	work(t, c)                   // takes the job back and runs it as attempt 2
	if a := <-started; a != 2 {
		t.Fatalf("the second run is attempt %d", a)
	}
	if err := <-results; err != nil {
		t.Fatalf("the second run could not fence and complete: %v", err)
	}
	close(release)
	<-first
	if err := <-results; !errors.Is(err, jobs.ErrLost) {
		t.Fatalf("the first run's fence returned %v, want ErrLost", err)
	}
	var attempts []int
	rows, _ := w.pool.Query(ctx, `SELECT attempt FROM "`+fx+`"`)
	for rows.Next() {
		var a int
		rows.Scan(&a)
		attempts = append(attempts, a)
	}
	if len(attempts) != 1 || attempts[0] != 2 {
		t.Fatalf("the writes that landed are of attempts %v; want only attempt 2's", attempts)
	}
}

// ADR 0095: while a run holds the fence its job is not taken back, even once its lease has run
// out; once the transaction ends the job is taken back as usual.
func TestAFencedJobIsNotTakenBackWhileTheTransactionIsOpen(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	clk := bitetest.NewClock()
	c := w.client(jobs.Options{Clock: clk, Lease: time.Second})
	fenced := make(chan pgx.Tx)
	done := make(chan struct{})
	k := c.Kind("fenced", func(ctx context.Context, job jobs.Job[mail]) error {
		if job.Attempt > 1 {
			return nil
		}
		tx, err := w.pool.Begin(context.WithoutCancel(ctx))
		if err != nil {
			return err
		}
		if err := job.Fence(ctx, tx); err != nil {
			return err
		}
		fenced <- tx
		<-done
		return nil
	})
	e := enqueue(t, k, w.pool, mail{})
	first := make(chan struct{})
	go func() { defer close(first); c.Work(context.Background()) }()
	tx := <-fenced
	clk.Advance(2 * time.Second)
	if n := work(t, c); n != 0 {
		t.Fatalf("a second Work ran %d attempts while the first run held the fence", n)
	}
	if r := get(t, c, e.ID); r.State != jobs.StateRunning || r.Attempt != 1 {
		t.Fatalf("the fenced job is %s, attempt %d; want running, attempt 1", r.State, r.Attempt)
	}
	tx.Rollback(ctx)
	if n := work(t, c); n != 1 {
		t.Fatalf("after the fence ended a Work ran %d attempts, want the job taken back and run once", n)
	}
	close(done)
	<-first
}

// ADR 0095: the fence does not hold the heartbeat, so a run that keeps its transaction open past
// its lease keeps its job.
func TestTheHeartbeatGoesOnWhileAHandlerHoldsTheFence(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	c := w.client(jobs.Options{Lease: time.Second, PollEvery: 20 * time.Millisecond})
	outcome := make(chan error, 1)
	k := c.Kind("long-fence", func(ctx context.Context, job jobs.Job[mail]) error {
		tx, err := w.pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(context.WithoutCancel(ctx))
		if err := job.Fence(ctx, tx); err != nil {
			return err
		}
		select {
		case <-time.After(1800 * time.Millisecond):
		case <-ctx.Done():
			outcome <- context.Cause(ctx)
			return context.Cause(ctx)
		}
		err = job.Complete(ctx, tx)
		if err == nil {
			err = tx.Commit(ctx)
		}
		outcome <- err
		return err
	})
	e := enqueue(t, k, w.pool, mail{})
	serve(t, c)
	if err := <-outcome; err != nil {
		t.Fatalf("a handler that held the fence past its lease ended with %v", err)
	}
	waitFor(t, "the job to complete", func() bool { return get(t, c, e.ID).State == jobs.StateCompleted })
	if r := get(t, c, e.ID); r.Attempt != 1 {
		t.Fatalf("the job ran %d times", r.Attempt)
	}
}

// ADR 0095: Fence and Complete on a Job a test made, or with a nil tx, return an error naming the
// mistake rather than a write that is never checked.
func TestFenceAndCompleteRefuseAJobNotGivenByPgjobsAndANilTx(t *testing.T) {
	var job jobs.Job[mail]
	for name, err := range map[string]error{"Fence": job.Fence(ctx, nil), "Complete": job.Complete(ctx, nil)} {
		if err == nil || !strings.Contains(err.Error(), "was not given to a handler by pg/jobs") {
			t.Errorf("%s on a Job a test made returned %v", name, err)
		}
	}
	w := newWorld(t)
	c := w.client(jobs.Options{})
	got := make(chan error, 1)
	k := c.Kind("nil-tx", func(ctx context.Context, job jobs.Job[mail]) error {
		got <- job.Fence(ctx, nil)
		return nil
	})
	enqueue(t, k, w.pool, mail{})
	work(t, c)
	if err := <-got; err == nil || !strings.Contains(err.Error(), "tx is nil") {
		t.Fatalf("Fence with a nil tx returned %v", err)
	}
}

// ADR 0095: Cancel waits for a transaction that holds the fence, so the fenced write commits before
// Cancel returns or not at all, never after it.
func TestCancelWaitsForATransactionThatHoldsTheFence(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	fx := w.effects()
	c := w.client(jobs.Options{})
	fenced := make(chan pgx.Tx)
	release := make(chan struct{})
	k := c.Kind("fenced-cancel", func(ctx context.Context, job jobs.Job[mail]) error {
		tx, err := w.pool.Begin(context.WithoutCancel(ctx))
		if err != nil {
			return err
		}
		if err := job.Fence(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO "`+fx+`" VALUES ($1, $2)`, job.ID.String(), job.Attempt); err != nil {
			return err
		}
		fenced <- tx
		<-release
		return nil
	})
	e := enqueue(t, k, w.pool, mail{})
	worked := make(chan struct{})
	go func() { defer close(worked); c.Work(context.Background()) }()
	tx := <-fenced
	var once sync.Once
	end := func() { once.Do(func() { tx.Rollback(ctx); close(release); <-worked }) }
	defer end()
	cancelled := make(chan error, 1)
	go func() { cancelled <- c.Cancel(ctx, w.pool, e.ID) }()
	select {
	case err := <-cancelled:
		t.Fatalf("Cancel returned %v while the handler's transaction held the fence; it must wait for it", err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-cancelled; err != nil {
		t.Fatalf("Cancel after the fenced transaction committed: %v", err)
	}
	end()
	if r := get(t, c, e.ID); r.State != jobs.StateCancelled || w.count(fx) != 1 {
		t.Fatalf("the job is %s with %d writes; want cancelled, with the write that committed before Cancel returned", r.State, w.count(fx))
	}
}

func TestAJobFailedInTheHandlersTransactionCommitsWithItsWriteOrNotAtAll(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	fx := w.effects()
	c := w.client(jobs.Options{})
	rollback := true
	k := c.Kind("fail-in-tx", func(ctx context.Context, job jobs.Job[mail]) error {
		tx, err := w.pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `INSERT INTO "`+fx+`" VALUES ($1, $2)`, job.ID.String(), job.Attempt); err != nil {
			return err
		}
		if err := job.Fail(ctx, tx, errors.New("permanent decline")); err != nil {
			return err
		}
		if rollback {
			return errors.New("roll back after Fail")
		}
		// Returning nil after tx.Commit (as pg.WithTx does) must keep the job failed, not overwrite it as completed.
		return tx.Commit(ctx)
	})
	e := enqueue(t, k, w.pool, mail{})
	work(t, c)
	if r := get(t, c, e.ID); r.State != jobs.StateAvailable || w.count(fx) != 0 {
		t.Fatalf("after a rollback the job is %s with %d writes; want available with none", r.State, w.count(fx))
	}
	rollback = false
	if _, err := w.pool.Exec(ctx, `UPDATE "`+w.table+`" SET run_at = now() - interval '1 minute'`); err != nil {
		t.Fatal(err)
	}
	work(t, c)
	r := get(t, c, e.ID)
	if r.State != jobs.StateFailed || w.count(fx) != 1 || r.FinishedAt.IsZero() || r.LastError != "permanent decline" {
		t.Fatalf("after a commit the job is %s with %d writes, finished=%v, last_error=%q; want failed with 1 write and last_error", r.State, w.count(fx), r.FinishedAt, r.LastError)
	}
	if strings.Contains(w.logs.String(), "no longer this worker's") {
		t.Fatalf("a job failed in its transaction was logged as lost:\n%s", w.logs)
	}
	// Verify claim was cleared on the failed row so a later Retry works cleanly.
	var claim *[16]byte
	if err := w.pool.QueryRow(ctx, `SELECT claim FROM "`+w.table+`" WHERE id = $1`, [16]byte(e.ID)).Scan(&claim); err != nil {
		t.Fatal(err)
	}
	if claim != nil {
		t.Fatalf("claim on finished failed job was not cleared")
	}
}

func TestJobFailRefusesZeroJobNilTxAndNilCauseAndCancelWaitsForIt(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	var zero jobs.Job[mail]
	if err := zero.Fail(ctx, nil, errors.New("x")); err == nil || !strings.Contains(err.Error(), "not given to a handler") {
		t.Fatalf("zero Job.Fail: %v", err)
	}
	c := w.client(jobs.Options{})
	var nilTxErr, nilCauseErr error
	held := make(chan pgx.Tx)
	release := make(chan struct{})
	k := c.Kind("fail-checks", func(ctx context.Context, job jobs.Job[mail]) error {
		nilTxErr = job.Fail(ctx, nil, errors.New("x"))
		tx, err := w.pool.Begin(context.WithoutCancel(ctx))
		if err != nil {
			return err
		}
		nilCauseErr = job.Fail(ctx, tx, nil)
		if err := job.Fail(ctx, tx, errors.New("terminal")); err != nil {
			tx.Rollback(context.WithoutCancel(ctx))
			return err
		}
		held <- tx
		<-release
		return nil
	})
	e := enqueue(t, k, w.pool, mail{})
	worked := make(chan struct{})
	go func() { defer close(worked); c.Work(context.Background()) }()
	tx := <-held
	cancelled := make(chan error, 1)
	go func() { cancelled <- c.Cancel(ctx, w.pool, e.ID) }()
	select {
	case err := <-cancelled:
		t.Fatalf("Cancel returned %v while Job.Fail tx was open; it must wait", err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-cancelled; !errors.Is(err, jobs.ErrFinished) {
		t.Fatalf("Cancel after Job.Fail committed = %v, want ErrFinished", err)
	}
	close(release)
	<-worked
	if nilTxErr == nil || !strings.Contains(nilTxErr.Error(), "tx is nil") {
		t.Fatalf("nil tx error = %v", nilTxErr)
	}
	if nilCauseErr == nil || !strings.Contains(nilCauseErr.Error(), "err is nil") {
		t.Fatalf("nil cause error = %v", nilCauseErr)
	}
	if r := get(t, c, e.ID); r.State != jobs.StateFailed || r.LastError != "terminal" {
		t.Fatalf("job is %s (%q), want failed (terminal)", r.State, r.LastError)
	}
}

// ADR 0095: a job taken back after its second attempt waits a back-off before it runs again, so a
// job that kills its instance does not run its attempts one after another as fast as they are claimed.
func TestAJobTakenBackAfterItsSecondAttemptWaitsBeforeItRunsAgain(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	clk := bitetest.NewClock()
	c := w.client(jobs.Options{Clock: clk, Lease: time.Second})
	started := make(chan int, 4)
	block := make(chan struct{})
	k := c.Kind("crashy", func(ctx context.Context, job jobs.Job[mail]) error {
		started <- job.Attempt
		<-block
		return nil
	})
	e := enqueue(t, k, w.pool, mail{})
	var runs sync.WaitGroup
	defer runs.Wait()
	defer close(block)
	for attempt := 1; attempt <= 2; attempt++ {
		runs.Go(func() { c.Work(context.Background()) })
		if got := <-started; got != attempt {
			t.Fatalf("the run %d claimed attempt %d", attempt, got)
		}
		clk.Advance(2 * time.Second) // its lease runs out: the instance is taken to have died
	}
	if n := work(t, c); n != 0 {
		t.Fatalf("a Work ran %d attempts at the moment the second attempt was taken back, want none until its back-off has passed", n)
	}
	if r := get(t, c, e.ID); r.State != jobs.StateAvailable || r.Attempt != 2 {
		t.Fatalf("the job is %s, attempt %d; want available, attempt 2", r.State, r.Attempt)
	}
	clk.Advance(2 * time.Second)
	runs.Go(func() { c.Work(context.Background()) })
	if got := <-started; got != 3 {
		t.Fatalf("after the back-off the job ran attempt %d, want 3", got)
	}
}
