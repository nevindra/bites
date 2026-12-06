package sqlitejobs_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/sqlitejobs"
)

// effects makes the table a handler writes its effect to, keyed on the job.
func (w *world) effects() {
	w.t.Helper()
	if _, err := w.pool.ExecContext(ctx, `CREATE TABLE effects (job TEXT PRIMARY KEY) STRICT`); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) effectCount() int {
	w.t.Helper()
	var n int
	if err := w.pool.QueryRowContext(ctx, `SELECT count(*) FROM effects`).Scan(&n); err != nil {
		w.t.Fatal(err)
	}
	return n
}

func TestCompleteInTheHandlersTransactionCommitsTheEffectAndTheCompletionTogetherOrNeither(t *testing.T) {
	w := newWorld(t)
	w.effects()
	clk := bitetest.NewClock()
	c := w.client(sqlitejobs.Options{Clock: clk})
	rollBack := true
	k := c.Kind("write", func(ctx context.Context, job sqlitejobs.Job[mail]) error {
		tx, err := w.pool.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(ctx, `INSERT INTO effects (job) VALUES ($1)`, job.ID.String()); err != nil {
			return err
		}
		if err := job.Complete(ctx, tx); err != nil {
			return err
		}
		if rollBack {
			return errors.New("the effect's transaction rolled back")
		}
		return tx.Commit()
	})
	e := enqueue(t, k, w.pool, mail{})
	work(t, c)
	if r := get(t, c, e.ID); r.State != sqlitejobs.StateAvailable || r.Attempt != 1 || w.effectCount() != 0 {
		t.Fatalf("after a rollback the job is %s, attempt %d, with %d effects: neither may commit", r.State, r.Attempt, w.effectCount())
	}
	rollBack = false
	clk.Advance(2 * time.Second)
	work(t, c)
	r := get(t, c, e.ID)
	if r.State != sqlitejobs.StateCompleted || r.Attempt != 2 || w.effectCount() != 1 || !r.LeaseUntil.IsZero() {
		t.Fatalf("after a commit the job is %s, attempt %d, lease %v, with %d effects: both must commit", r.State, r.Attempt, r.LeaseUntil, w.effectCount())
	}
	if !strings.Contains(w.logs.String(), "sqlitejobs: job completed") {
		t.Fatalf("the completion was not recorded as one:\n%s", w.logs)
	}
}

func TestAnErrorAfterACommittedCompleteIsLoggedAndTheJobStaysCompleted(t *testing.T) {
	w := newWorld(t)
	c := w.client(sqlitejobs.Options{})
	k := c.Kind("write", func(ctx context.Context, job sqlitejobs.Job[mail]) error {
		tx, err := w.pool.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if err := job.Complete(ctx, tx); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		return errors.New("a mistake after the commit")
	})
	e := enqueue(t, k, w.pool, mail{})
	work(t, c)
	if r := get(t, c, e.ID); r.State != sqlitejobs.StateCompleted || r.Attempt != 1 {
		t.Fatalf("the job is %s, attempt %d", r.State, r.Attempt)
	}
	if !strings.Contains(w.logs.String(), "completed the job in its transaction and then returned an error") {
		t.Fatalf("the error after the commit was not logged:\n%s", w.logs)
	}
}

func TestARunThatLostItsJobCannotFenceOrCompleteAndAReadOnlyTransactionCannotFence(t *testing.T) {
	w := newWorld(t)
	c := w.client(sqlitejobs.Options{})
	var fenced, completed, readOnly error
	k := c.Kind("lost", func(ctx context.Context, job sqlitejobs.Job[mail]) error {
		ro, err := w.pool.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			return err
		}
		readOnly = job.Fence(ctx, ro)
		ro.Rollback()
		if err := c.Cancel(ctx, job.ID); err != nil {
			return err
		}
		tx, err := w.pool.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		fenced = job.Fence(ctx, tx)
		completed = job.Complete(ctx, tx)
		return nil
	})
	e := enqueue(t, k, w.pool, mail{})
	work(t, c)
	if !errors.Is(fenced, sqlitejobs.ErrLost) || !errors.Is(completed, sqlitejobs.ErrLost) {
		t.Fatalf("Fence %v, Complete %v: want ErrLost for a cancelled job", fenced, completed)
	}
	if readOnly == nil || errors.Is(readOnly, sqlitejobs.ErrLost) {
		t.Fatalf("Fence in a read-only transaction: %v, want SQLite's refusal of the write", readOnly)
	}
	if r := get(t, c, e.ID); r.State != sqlitejobs.StateCancelled {
		t.Fatalf("the job is %s", r.State)
	}
}

func TestFenceAndCompleteRefuseAJobNotGivenBySqlitejobsAndANilTx(t *testing.T) {
	w := newWorld(t)
	var made sqlitejobs.Job[mail]
	tx, err := w.pool.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := made.Fence(ctx, tx); err == nil || !strings.Contains(err.Error(), "was not given to a handler by sqlitejobs") {
		t.Fatalf("Fence: %v", err)
	}
	if err := made.Complete(ctx, tx); err == nil || !strings.Contains(err.Error(), "was not given to a handler by sqlitejobs") {
		t.Fatalf("Complete: %v", err)
	}
	tx.Rollback()
	c := w.client(sqlitejobs.Options{})
	var nilTx error
	k := c.Kind("x", func(ctx context.Context, job sqlitejobs.Job[mail]) error {
		nilTx = job.Complete(ctx, nil)
		return nil
	})
	enqueue(t, k, w.pool, mail{})
	work(t, c)
	if nilTx == nil || !strings.Contains(nilTx.Error(), "tx is nil: give the transaction of the handler's writes, begun with pool.BeginTx(ctx, nil)") {
		t.Fatalf("Complete(nil): %v", nilTx)
	}
}

// ADR 0095: a job taken back after its second attempt waits a back-off before it runs again, so a
// job that kills its process does not run its attempts one after another as fast as they are claimed.
func TestAJobTakenBackAfterItsSecondAttemptWaitsBeforeItRunsAgain(t *testing.T) {
	w := newWorld(t)
	clk := bitetest.NewClock()
	c := w.client(sqlitejobs.Options{Clock: clk, Lease: time.Second})
	started := make(chan int, 4)
	block := make(chan struct{})
	k := c.Kind("crashy", func(ctx context.Context, job sqlitejobs.Job[mail]) error {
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
		clk.Advance(2 * time.Second) // its lease runs out: the process is taken to have died
	}
	if n := work(t, c); n != 0 {
		t.Fatalf("a Work ran %d attempts at the moment the second attempt was taken back, want none until its back-off has passed", n)
	}
	if r := get(t, c, e.ID); r.State != sqlitejobs.StateAvailable || r.Attempt != 2 {
		t.Fatalf("the job is %s, attempt %d; want available, attempt 2", r.State, r.Attempt)
	}
	clk.Advance(2 * time.Second)
	runs.Go(func() { c.Work(context.Background()) })
	if got := <-started; got != 3 {
		t.Fatalf("after the back-off the job ran attempt %d, want 3", got)
	}
}
