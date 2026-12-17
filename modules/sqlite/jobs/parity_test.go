package jobs_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/sqlite"
	"github.com/nevindra/bites/modules/sqlite/jobs"
	"github.com/nevindra/bites/modules/sqlite/sqlitetest"
)

// holdWriteLock opens an IMMEDIATE write transaction on holder and returns a release function
// once the lock is held.
func holdWriteLock(t *testing.T, holder *sqlite.Pool) (release func()) {
	t.Helper()
	tx, err := holder.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	release = func() { once.Do(func() { _ = tx.Rollback() }) }
	t.Cleanup(release)
	return release
}

func TestContentionRetriesOnClaimRescuePrunePeriodicAndAdminOperations(t *testing.T) {
	path := filepath.Join(t.TempDir(), "contention.db")
	// Short BusyTimeout so a 90ms held write lock forces sqlite.ErrContention on the first attempt.
	fast := sqlite.Open(path, sqlite.Options{BusyTimeout: 20 * time.Millisecond})
	t.Cleanup(func() { fast.Close() })
	holder := sqlite.Open(path, sqlite.Options{BusyTimeout: time.Second})
	t.Cleanup(func() { holder.Close() })

	sqlitetest.Migrate(t, fast, jobs.Migrations())
	clk := bitetest.NewClock()
	c := jobs.NewWith(fast, jobs.Options{
		Clock:         clk,
		Lease:         time.Second,
		KeepCompleted: time.Hour,
	})
	var ran atomic.Int32
	k := c.Kind("work", func(context.Context, jobs.Job[mail]) error {
		ran.Add(1)
		return nil
	})
	k.Every(time.Minute, mail{To: "periodic@x"})

	withBriefContention := func(name string, op func() error) {
		t.Helper()
		rel := holdWriteLock(t, holder)
		go func() {
			time.Sleep(80 * time.Millisecond)
			rel()
		}()
		opCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		_ = opCtx
		if err := op(); err != nil {
			t.Fatalf("%s failed under brief writer contention: %v", name, err)
		}
	}

	// 1. Pause & Resume under contention.
	withBriefContention("Pause", func() error {
		_, err := c.Pause(ctx, fast, jobs.DefaultQueue, "busy")
		return err
	})
	withBriefContention("Resume", func() error {
		return c.Resume(ctx, fast, jobs.DefaultQueue)
	})

	// 2. claim + claimPeriod (via Work) under contention.
	e := enqueue(t, k, fast, mail{To: "due@x"})
	withBriefContention("Work(claim+claimPeriod)", func() error {
		n, err := c.Work(ctx)
		if err != nil {
			return err
		}
		if n < 1 {
			return errors.New("expected at least 1 job run")
		}
		return nil
	})
	if r := get(t, c, e.ID); r.State != jobs.StateCompleted {
		t.Fatalf("after Work under contention: state = %s, want completed", r.State)
	}

	// 3. Retry & Cancel under contention.
	withBriefContention("Retry", func() error {
		return c.Retry(ctx, fast, e.ID)
	})
	withBriefContention("Cancel", func() error {
		return c.Cancel(ctx, fast, e.ID)
	})
	if r := get(t, c, e.ID); r.State != jobs.StateCancelled {
		t.Fatalf("after Cancel under contention: state = %s, want cancelled", r.State)
	}

	// 4. Rescue under contention: put a job into running with an expired lease.
	e2 := enqueue(t, k, fast, mail{To: "stuck@x"})
	if _, err := holder.ExecContext(ctx, `UPDATE bites_jobs SET state = 'running', attempt = 1, lease_until = $1, claim = $2 WHERE id = $3`,
		clk.Now().Add(-time.Second), uuid.New().String(), e2.ID.String()); err != nil {
		t.Fatal(err)
	}
	withBriefContention("Rescue", func() error {
		n, err := c.Rescue(ctx)
		if err != nil {
			return err
		}
		if n != 1 {
			return errors.New("expected 1 rescued job")
		}
		return nil
	})
	if r := get(t, c, e2.ID); r.State != jobs.StateAvailable {
		t.Fatalf("after Rescue under contention: state = %s, want available", r.State)
	}

	// 5. Prune under contention.
	clk.Advance(8 * 24 * time.Hour)
	withBriefContention("Prune", func() error {
		n, err := c.Prune(ctx)
		if err != nil {
			return err
		}
		if n < 1 {
			return errors.New("expected at least 1 pruned job")
		}
		return nil
	})
}

func TestClockIsReadUnderWriteLockInRescuePruneRetryAndCancel(t *testing.T) {
	w := newWorld(t)
	holder := w.open()
	clk := bitetest.NewClock()
	c := w.client(jobs.Options{
		Clock:         clk,
		Lease:         time.Second,
		KeepCompleted: time.Hour,
		KeepFailed:    time.Hour,
	})
	k := c.Kind("work", func(context.Context, jobs.Job[mail]) error { return nil })

	// Advance clock while holder holds the write lock; op must see the post-lock time.
	runWhileAdvancing := func(jump time.Duration, op func() error) {
		t.Helper()
		rel := holdWriteLock(t, holder)
		done := make(chan error, 1)
		go func() { done <- op() }()
		time.Sleep(40 * time.Millisecond)
		clk.Advance(jump)
		rel()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}

	// Cancel records FinishedAt from after acquiring the lock.
	eCancel := enqueue(t, k, w.pool, mail{To: "c@x"})
	beforeCancel := clk.Now()
	runWhileAdvancing(5*time.Minute, func() error {
		return c.Cancel(ctx, w.pool, eCancel.ID)
	})
	if r := get(t, c, eCancel.ID); r.FinishedAt.Before(beforeCancel.Add(5 * time.Minute)) {
		t.Fatalf("Cancel recorded FinishedAt %v, want >= %v (clock read under lock)", r.FinishedAt, beforeCancel.Add(5*time.Minute))
	}

	// Retry records RunAt from after acquiring the lock.
	beforeRetry := clk.Now()
	runWhileAdvancing(5*time.Minute, func() error {
		return c.Retry(ctx, w.pool, eCancel.ID)
	})
	if r := get(t, c, eCancel.ID); r.RunAt.Before(beforeRetry.Add(5 * time.Minute)) {
		t.Fatalf("Retry recorded RunAt %v, want >= %v (clock read under lock)", r.RunAt, beforeRetry.Add(5*time.Minute))
	}

	// Rescue records FinishedAt (on final attempt) from after acquiring the lock.
	eRescue := enqueue(t, k, w.pool, mail{To: "r@x"}, jobs.EnqueueOptions{MaxAttempts: 1})
	if _, err := holder.ExecContext(ctx, `UPDATE bites_jobs SET state = 'running', attempt = 1, lease_until = $1, claim = $2 WHERE id = $3`,
		clk.Now().Add(-time.Second), uuid.New().String(), eRescue.ID.String()); err != nil {
		t.Fatal(err)
	}
	beforeRescue := clk.Now()
	runWhileAdvancing(5*time.Minute, func() error {
		n, err := c.Rescue(ctx)
		if err != nil {
			return err
		}
		if n != 1 {
			return errors.New("expected 1 rescued job")
		}
		return nil
	})
	if r := get(t, c, eRescue.ID); r.State != jobs.StateFailed || r.FinishedAt.Before(beforeRescue.Add(5*time.Minute)) {
		t.Fatalf("Rescue state=%s FinishedAt=%v, want failed with FinishedAt >= %v", r.State, r.FinishedAt, beforeRescue.Add(5*time.Minute))
	}

	// Prune uses post-lock time so a job crossing KeepFailed while Prune waits is deleted.
	// eRescue failed at clk.Now(); advance 59m (not yet expired), then advance 2m under the lock.
	clk.Advance(59 * time.Minute)
	var pruned int
	runWhileAdvancing(2*time.Minute, func() error {
		var err error
		pruned, err = c.Prune(ctx)
		return err
	})
	if pruned != 1 {
		t.Fatalf("Prune deleted %d jobs, want 1 (crossed KeepFailed while waiting for write lock)", pruned)
	}
}

func TestJobFailCommitsAtomicallyWithDomainWritesAndCompleteGuardPreservesFailedState(t *testing.T) {
	w := newWorld(t)
	if _, err := w.pool.ExecContext(ctx, `CREATE TABLE notes (id TEXT PRIMARY KEY, body TEXT NOT NULL) STRICT`); err != nil {
		t.Fatal(err)
	}

	var failedMu sync.Mutex
	var failedRec jobs.Record
	var failedErr error
	var failedCalls int
	c := w.client(jobs.Options{
		OnFailed: func(_ context.Context, rec jobs.Record, err error) {
			failedMu.Lock()
			failedCalls++
			failedRec = rec
			failedErr = err
			failedMu.Unlock()
		},
	})

	// 1. Rollback undoes both Job.Fail and domain write; commit persists both; returning nil
	// keeps StateFailed (qComplete state guard) and fires OnFailed.
	var nilCauseErr, nilTxErr error
	k := c.Kind("fail-in-tx", func(ctx context.Context, job jobs.Job[mail]) error {
		nilTxErr = job.Fail(ctx, nil, errors.New("boom"))
		// First try inside a rolled-back transaction: neither the note nor StateFailed commits.
		_ = sqlite.WithTx(ctx, w.pool, sqlite.TxOptions{}, func(tx sqlite.Tx) error {
			nilCauseErr = job.Fail(ctx, tx, nil)
			if _, err := tx.ExecContext(ctx, `INSERT INTO notes VALUES ('rolled-back', 'no')`); err != nil {
				return err
			}
			if err := job.Fail(ctx, tx, errors.New("rolled back failure")); err != nil {
				return err
			}
			return errors.New("abort tx")
		})
		// Now commit Job.Fail alongside a domain write, and return nil from the handler.
		return sqlite.WithTx(ctx, w.pool, sqlite.TxOptions{}, func(tx sqlite.Tx) error {
			if _, err := tx.ExecContext(ctx, `INSERT INTO notes VALUES ('committed', 'yes')`); err != nil {
				return err
			}
			return job.Fail(ctx, tx, errors.New("permanent domain failure"))
		})
	})

	e := enqueue(t, k, w.pool, mail{To: "a@b"})
	work(t, c)

	if nilTxErr == nil || !strings.Contains(nilTxErr.Error(), "tx is nil") {
		t.Fatalf("Job.Fail(nil tx) = %v, want nil-tx error", nilTxErr)
	}
	if nilCauseErr == nil || !strings.Contains(nilCauseErr.Error(), "err is nil") {
		t.Fatalf("Job.Fail(nil cause) = %v, want nil-err refusal", nilCauseErr)
	}
	r := get(t, c, e.ID)
	if r.State != jobs.StateFailed {
		t.Fatalf("job state = %s, want failed (qComplete must not overwrite failed with completed)", r.State)
	}
	if r.LastError != "permanent domain failure" || r.FinishedAt.IsZero() {
		t.Fatalf("job LastError=%q FinishedAt=%v", r.LastError, r.FinishedAt)
	}
	var claim sql.NullString
	if err := w.pool.QueryRowContext(ctx, `SELECT claim FROM bites_jobs WHERE id = $1`, e.ID.String()).Scan(&claim); err != nil {
		t.Fatal(err)
	}
	if claim.Valid {
		t.Fatalf("claim was not cleared after Job.Fail: %q", claim.String)
	}
	var noteCount int
	if err := w.pool.QueryRowContext(ctx, `SELECT count(*) FROM notes WHERE id = 'committed'`).Scan(&noteCount); err != nil || noteCount != 1 {
		t.Fatalf("committed note count = %d, err = %v", noteCount, err)
	}
	if err := w.pool.QueryRowContext(ctx, `SELECT count(*) FROM notes WHERE id = 'rolled-back'`).Scan(&noteCount); err != nil || noteCount != 0 {
		t.Fatalf("rolled-back note count = %d, err = %v", noteCount, err)
	}
	failedMu.Lock()
	if failedCalls != 1 || failedRec.ID != e.ID || failedRec.State != jobs.StateFailed || failedErr == nil || !strings.Contains(failedErr.Error(), "permanent domain failure") {
		t.Fatalf("OnFailed: calls=%d rec=%+v err=%v", failedCalls, failedRec, failedErr)
	}
	failedMu.Unlock()

	// 2. Job.Fail after Cancel returns ErrLost.
	var lostErr error
	kLost := c.Kind("fail-after-cancel", func(ctx context.Context, job jobs.Job[mail]) error {
		if err := c.Cancel(ctx, w.pool, job.ID); err != nil {
			return err
		}
		return sqlite.WithTx(ctx, w.pool, sqlite.TxOptions{}, func(tx sqlite.Tx) error {
			lostErr = job.Fail(ctx, tx, errors.New("late"))
			return nil
		})
	})
	enqueue(t, kLost, w.pool, mail{})
	work(t, c)
	if !errors.Is(lostErr, jobs.ErrLost) {
		t.Fatalf("Job.Fail after Cancel = %v, want ErrLost", lostErr)
	}
}

func TestOnFailedFiresOnLastAttemptFailAndRescuedFinalAttemptAndRecoversPanics(t *testing.T) {
	w := newWorld(t)
	clk := bitetest.NewClock()
	var mu sync.Mutex
	seen := map[uuid.UUID]jobs.Record{}
	c := w.client(jobs.Options{
		Clock: clk,
		Lease: time.Second,
		OnFailed: func(_ context.Context, rec jobs.Record, _ error) {
			mu.Lock()
			seen[rec.ID] = rec
			mu.Unlock()
			if rec.Kind == "panic-hook" {
				panic("hook blew up")
			}
		},
	})

	kLast := c.Kind("last", func(context.Context, jobs.Job[mail]) error {
		return errors.New("transient")
	}, jobs.KindOptions{MaxAttempts: 2})
	kFail := c.Kind("fail", func(context.Context, jobs.Job[mail]) error {
		return jobs.Fail(errors.New("permanent"))
	})
	kPanicHook := c.Kind("panic-hook", func(context.Context, jobs.Job[mail]) error {
		return jobs.Fail(errors.New("trigger panic hook"))
	})

	eLast := enqueue(t, kLast, w.pool, mail{})
	eFail := enqueue(t, kFail, w.pool, mail{})
	ePanic := enqueue(t, kPanicHook, w.pool, mail{})
	work(t, c)

	mu.Lock()
	if _, ok := seen[eLast.ID]; ok {
		t.Fatalf("OnFailed fired before final attempt of %s", eLast.ID)
	}
	if _, ok := seen[eFail.ID]; !ok {
		t.Fatalf("OnFailed did not fire on jobs.Fail")
	}
	if _, ok := seen[ePanic.ID]; !ok {
		t.Fatalf("OnFailed did not fire for panic-hook")
	}
	mu.Unlock()
	if !strings.Contains(w.logs.String(), "panic in Options.OnFailed") {
		t.Fatalf("panic in OnFailed was not logged:\n%s", w.logs)
	}

	// Second (final) attempt of eLast fails -> OnFailed fires.
	clk.Advance(time.Hour)
	work(t, c)
	mu.Lock()
	if _, ok := seen[eLast.ID]; !ok {
		t.Fatalf("OnFailed did not fire on final attempt failure")
	}
	mu.Unlock()

	// Final-attempt expired lease rescued via Queue.Rescue -> OnFailed fires.
	eRescued := enqueue(t, kFail, w.pool, mail{}, jobs.EnqueueOptions{MaxAttempts: 1})
	if _, err := w.pool.ExecContext(ctx, `UPDATE bites_jobs SET state = 'running', attempt = 1, lease_until = $1, claim = $2 WHERE id = $3`,
		clk.Now().Add(-time.Second), uuid.New().String(), eRescued.ID.String()); err != nil {
		t.Fatal(err)
	}
	n, err := c.Rescue(ctx)
	if err != nil || n != 1 {
		t.Fatalf("Rescue = %d, %v; want 1, nil", n, err)
	}
	mu.Lock()
	rec, ok := seen[eRescued.ID]
	mu.Unlock()
	if !ok || rec.State != jobs.StateFailed || !strings.Contains(rec.LastError, "lease ran out") {
		t.Fatalf("OnFailed for rescued final attempt: ok=%v rec=%+v", ok, rec)
	}
}

func TestRetryAndCancelAcceptCallerTransactionsAndRefuseNilDB(t *testing.T) {
	w := newWorld(t)
	c := w.client(jobs.Options{PollEvery: 20 * time.Millisecond})
	var nilPool *sqlite.Pool

	if err := c.Retry(ctx, nil, uuid.New()); err == nil || !strings.Contains(err.Error(), "db is nil") {
		t.Fatalf("Retry(nil) = %v", err)
	}
	if err := c.Retry(ctx, nilPool, uuid.New()); err == nil || !strings.Contains(err.Error(), "db is nil") {
		t.Fatalf("Retry(typed nil) = %v", err)
	}
	if err := c.Cancel(ctx, nil, uuid.New()); err == nil || !strings.Contains(err.Error(), "db is nil") {
		t.Fatalf("Cancel(nil) = %v", err)
	}
	if err := c.Cancel(ctx, nilPool, uuid.New()); err == nil || !strings.Contains(err.Error(), "db is nil") {
		t.Fatalf("Cancel(typed nil) = %v", err)
	}

	// Retry inside a rolled-back transaction leaves the failed job failed; committed retries it.
	kFail := c.Kind("fail", func(context.Context, jobs.Job[mail]) error {
		return jobs.Fail(errors.New("nope"))
	})
	e := enqueue(t, kFail, w.pool, mail{})
	work(t, c)
	if err := sqlite.WithTx(ctx, w.pool, sqlite.TxOptions{}, func(tx sqlite.Tx) error {
		if err := c.Retry(ctx, tx, e.ID); err != nil {
			return err
		}
		return errors.New("rollback")
	}); err == nil {
		t.Fatal("expected rollback error")
	}
	if r := get(t, c, e.ID); r.State != jobs.StateFailed {
		t.Fatalf("rolled-back Retry left state %s, want failed", r.State)
	}
	if err := sqlite.WithTx(ctx, w.pool, sqlite.TxOptions{}, func(tx sqlite.Tx) error {
		return c.Retry(ctx, tx, e.ID)
	}); err != nil {
		t.Fatal(err)
	}
	if r := get(t, c, e.ID); r.State != jobs.StateAvailable {
		t.Fatalf("committed Retry left state %s, want available", r.State)
	}

	// Cancel inside a rolled-back transaction does NOT cancel the running job's in-memory ctx!
	started := make(chan uuid.UUID, 1)
	release := make(chan struct{})
	var ctxWasDone atomic.Bool
	kRun := c.Kind("run", func(ctx context.Context, job jobs.Job[mail]) error {
		started <- job.ID
		<-release
		ctxWasDone.Store(ctx.Err() != nil)
		return nil
	})
	enqueue(t, kRun, w.pool, mail{})
	serve(t, c)
	runID := <-started
	_ = sqlite.WithTx(ctx, w.pool, sqlite.TxOptions{}, func(tx sqlite.Tx) error {
		if err := c.Cancel(ctx, tx, runID); err != nil {
			t.Fatalf("Cancel in tx: %v", err)
		}
		return errors.New("rollback cancel")
	})
	close(release)
	waitFor(t, "running job completes after rolled-back Cancel", func() bool {
		return get(t, c, runID).State == jobs.StateCompleted
	})
	if ctxWasDone.Load() {
		t.Fatal("rolled-back transactional Cancel cancelled the running job's context")
	}
}

func TestPackageLevelMigrationsMatchesQueueMigrations(t *testing.T) {
	pool := sqlitetest.Open(t)
	pkgSet := jobs.Migrations()
	sqlitetest.Migrate(t, pool, pkgSet)
	q := jobs.New(pool)
	qSet := q.Migrations()
	if pkgSet.Name != qSet.Name || pkgSet.Version() != qSet.Version() || len(pkgSet.Migrations) != len(qSet.Migrations) {
		t.Fatalf("package Migrations() = %+v, Queue.Migrations() = %+v", pkgSet, qSet)
	}
	if err := q.Check(ctx); err != nil {
		t.Fatalf("Queue.Check after package-level Migrations(): %v", err)
	}
}
