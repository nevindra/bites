package jobs_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pg/jobs"
)

// Issue #206 (pgjobs-4): the heartbeat is one statement for every job of the instance, so a row
// another transaction holds must not hold back the leases of the others.
func TestATransactionThatHoldsOneRunningJobsRowDoesNotCostTheInstanceItsOtherJobs(t *testing.T) {
	for _, row := range []struct {
		name string
		hold func(c *jobs.Queue, tx pg.Tx, id [16]byte) error
	}{
		{"a Cancel not committed", func(c *jobs.Queue, tx pg.Tx, id [16]byte) error { return c.Cancel(ctx, tx, id) }},
		{"an operator's SELECT FOR UPDATE", func(c *jobs.Queue, tx pg.Tx, id [16]byte) error {
			_, err := tx.Exec(ctx, `SELECT 1 FROM "bites_jobs_held" WHERE id = $1 FOR UPDATE`, id)
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			const lease = 1500 * time.Millisecond
			w := newWorld(t)
			w.table = "bites_jobs_held"
			c := w.client(jobs.Options{PollEvery: 20 * time.Millisecond, Lease: lease})
			type end struct {
				name  string
				cause error
			}
			started, finish, ends := make(chan struct{}, 5), make(chan struct{}), make(chan end, 5)
			k := c.Kind("k", func(ctx context.Context, job jobs.Job[mail]) error {
				started <- struct{}{}
				select {
				case <-ctx.Done():
				case <-finish:
				}
				ends <- end{job.Args.To, context.Cause(ctx)}
				return ctx.Err()
			})
			held := enqueue(t, k, w.pool, mail{To: "held"})
			for i := range 4 {
				enqueue(t, k, w.pool, mail{To: fmt.Sprint("innocent ", i)})
			}
			serve(t, c)
			for range 5 {
				<-started
			}
			tx := must(w.pool.Begin(ctx))
			defer tx.Rollback(ctx)
			if err := row.hold(c, tx, held.ID); err != nil {
				t.Fatal(err)
			}
			time.Sleep(lease + time.Second)
			if err := tx.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			close(finish)
			for range 5 {
				e := <-ends
				if e.name == "held" {
					if !errors.Is(e.cause, jobs.ErrLost) {
						t.Errorf("the job whose row was held past its lease ended with cause %v, want ErrLost", e.cause)
					}
					continue
				}
				if e.cause != nil {
					t.Errorf("%s, whose row nobody held, ended with cause %v", e.name, e.cause)
				}
			}
			waitFor(t, "the log line that names the held job", func() bool {
				return strings.Contains(w.logs.String(), "another transaction holds the job's row") && strings.Contains(w.logs.String(), held.ID.String())
			})
		})
	}
}

// A row held for less than the lease costs nothing: the heartbeat after it extends the lease.
func TestAJobWhoseRowIsHeldForLessThanItsLeaseKeepsRunning(t *testing.T) {
	const lease = 3 * time.Second
	w := newWorld(t)
	c := w.client(jobs.Options{PollEvery: 20 * time.Millisecond, Lease: lease})
	started, finish, cause := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	k := c.Kind("k", func(ctx context.Context, _ jobs.Job[mail]) error {
		close(started)
		select {
		case <-ctx.Done():
		case <-finish:
		}
		cause <- context.Cause(ctx)
		return ctx.Err()
	})
	e := enqueue(t, k, w.pool, mail{})
	serve(t, c)
	<-started
	tx := must(w.pool.Begin(ctx))
	defer tx.Rollback(ctx)
	if err := c.Cancel(ctx, tx, e.ID); err != nil {
		t.Fatal(err)
	}
	time.Sleep(lease / 2) // one heartbeat passes over the row
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	time.Sleep(lease)
	close(finish)
	if err := <-cause; err != nil {
		t.Fatalf("the handler's ctx ended with %v, want a job that kept its lease", err)
	}
	waitFor(t, "the job to complete", func() bool { return get(t, c, e.ID).State == jobs.StateCompleted })
}

// The claim of a job is another worker's once its lease ran out and it was rescued and claimed
// again: the next heartbeat finds that, and ends the handler's ctx before the lease it had runs out.
func TestTheHeartbeatTellsAJobWhoseClaimAnotherWorkerTook(t *testing.T) {
	t.Parallel()
	const lease = 6 * time.Second // a heartbeat every two
	w := newWorld(t)
	c := w.client(jobs.Options{PollEvery: 20 * time.Millisecond, Lease: lease})
	started, cause := make(chan struct{}, 1), make(chan error, 1)
	k := c.Kind("k", func(ctx context.Context, _ jobs.Job[mail]) error {
		started <- struct{}{}
		<-ctx.Done()
		cause <- context.Cause(ctx)
		return nil
	})
	e := enqueue(t, k, w.pool, mail{})
	serve(t, c)
	<-started
	if _, err := w.pool.Exec(ctx, `UPDATE "`+w.table+`" SET claim = gen_random_uuid() WHERE id = $1`, [16]byte(e.ID)); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-cause:
		if !errors.Is(err, jobs.ErrLost) {
			t.Fatalf("the handler's ctx ended with %v, want ErrLost", err)
		}
	case <-time.After(lease - 2*time.Second):
		t.Fatal("two heartbeats after another worker took the claim, the handler's ctx has not ended")
	}
	// The other worker's claim and its result are left alone.
	waitFor(t, "the attempt to end", func() bool { return strings.Contains(w.logs.String(), "was no longer this worker's") })
	if r := get(t, c, e.ID); r.State != jobs.StateRunning {
		t.Fatalf("the job is %s: the attempt that lost its claim wrote its result", r.State)
	}
}

func TestRescueTakesBackEveryExpiredJobInBatchesOfAThousand(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	c := w.client(jobs.Options{Log: slog.New(slog.DiscardHandler)})
	c.Kind("k", func(context.Context, jobs.Job[mail]) error { return nil })
	for _, n := range []int{1000, 1001, 2500} {
		if _, err := w.pool.Exec(ctx, `INSERT INTO "`+w.table+`" (id, kind, queue, state, args, priority, attempt, max_attempts, scheduled_at, run_at, created_at, lease_until, claim)
			SELECT gen_random_uuid(), 'k', 'default', 'running', '{}', 0, 1, 20, now(), now(), now(), now() - interval '1 minute', gen_random_uuid() FROM generate_series(1, $1)`, n); err != nil {
			t.Fatal(err)
		}
		if got, err := c.Rescue(ctx); err != nil || got != n {
			t.Fatalf("Rescue took back %d of %d jobs whose lease had run out (%v)", got, n, err)
		}
	}
}
