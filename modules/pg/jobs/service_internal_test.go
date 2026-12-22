package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pg/pgtest"
)

// lostBeatDB is a database whose heartbeat fails after during has run: a statement that hung and
// then lost its connection. Only Query, the heartbeat's method, may be called.
type lostBeatDB struct {
	pg.DB
	during func()
}

func (d lostBeatDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	d.during()
	return nil, errors.New("the connection was lost")
}

func TestAFailedHeartbeatCancelsAJobWhoseLeaseRanOutWhileTheStatementWaited(t *testing.T) {
	clk := bitetest.NewClock()
	c := NewWith(lostBeatDB{during: func() { clk.Advance(2 * time.Second) }}, Options{Clock: clk, Lease: 6 * time.Second, Log: slog.New(slog.DiscardHandler)})
	ranOut, cancelRanOut := context.WithCancelCause(context.Background())
	holds, cancelHolds := context.WithCancelCause(context.Background())
	r := &runner{c: c, vals: context.Background(), held: map[uuid.UUID]*held{
		{1}: {until: clk.Now().Add(time.Second), cancel: cancelRanOut}, // ends during the statement
		{2}: {until: clk.Now().Add(time.Minute), cancel: cancelHolds},
	}}
	r.beat()
	if !errors.Is(context.Cause(ranOut), ErrLost) {
		t.Fatalf("the job whose lease ran out during the failed heartbeat has cause %v, want ErrLost", context.Cause(ranOut))
	}
	if holds.Err() != nil {
		t.Fatalf("the job whose lease still holds was cancelled: %v", context.Cause(holds))
	}
}

// ADR 0095 and issue #50: a claim of a limited queue waits for the queue's lock before it reads the
// Queue's clock, so its lease does not count from before the wait.
func TestAClaimThatWaitedForTheLimitsLockLeasesFromTheTimeItGotIt(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.Open(t)
	clk := bitetest.NewClock()
	c := NewWith(pool, Options{Table: fmt.Sprintf("t_jobs_lockclock_%d", os.Getpid()), Clock: clk, Lease: 2 * time.Second, Log: slog.New(slog.DiscardHandler)})
	pgtest.Migrate(t, pool, c.Migrations())
	k := c.Kind("send", func(context.Context, Job[struct{}]) error { return nil }, KindOptions{MaxRunningPerKey: 1})
	if _, err := k.Enqueue(ctx, pool, struct{}{}, EnqueueOptions{LimitKey: "u1"}); err != nil {
		t.Fatal(err)
	}
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	var pid int
	if err := holder.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, c.q.claimLock, "bites/pgjobs/claim/"+c.table+"/"+DefaultQueue); err != nil {
		t.Fatal(err)
	}
	got := make(chan []claimed, 1)
	go func() {
		recs, _, err := c.claim(ctx, DefaultQueue, 1, []string{"send"}, nil)
		if err != nil {
			t.Error(err)
		}
		got <- recs
	}()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		var waiting int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid))`, pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the claim never waited for the lock")
		}
	}
	clk.Advance(time.Hour) // longer than the lease
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	recs := <-got
	if len(recs) != 1 {
		t.Fatalf("the claim took %d jobs, want 1", len(recs))
	}
	if want := clk.Now().Add(2 * time.Second); recs[0].LeaseUntil.Sub(want).Abs() > time.Millisecond || recs[0].AttemptedAt.Sub(clk.Now()).Abs() > time.Millisecond {
		t.Fatalf("the claim is at %v with a lease until %v, want %v and %v: both count from when the claim got the lock", recs[0].AttemptedAt, recs[0].LeaseUntil, clk.Now(), want)
	}
}

// Issue #206 (twins-3): a claim with no Options.Clock that waited for a lock, the limit's or the
// queue's row, runs its job under a whole lease, in the row and as the instance counts it.
func TestAClaimThatWaitedLongerThanTheLeaseRunsItsJobUnderAWholeLease(t *testing.T) {
	ctx := context.Background()
	for _, row := range []struct {
		name string
		kind KindOptions
		enq  EnqueueOptions
		hold func(c *Queue, tx pg.Tx) error
	}{
		{"for the limit's lock", KindOptions{MaxAttempts: 1, MaxRunningPerKey: 1}, EnqueueOptions{LimitKey: "u1"}, func(c *Queue, tx pg.Tx) error {
			_, err := tx.Exec(ctx, c.q.claimLock, "bites/pgjobs/claim/"+c.table+"/"+DefaultQueue)
			return err
		}},
		{"for a PauseOf", KindOptions{MaxAttempts: 1}, EnqueueOptions{}, func(c *Queue, tx pg.Tx) error {
			_, _, err := c.PauseOf(ctx, tx, DefaultQueue)
			return err
		}},
		{"for a PauseOf, of a kind with a limit", KindOptions{MaxAttempts: 1, MaxRunningPerKey: 1}, EnqueueOptions{LimitKey: "u1"}, func(c *Queue, tx pg.Tx) error {
			_, _, err := c.PauseOf(ctx, tx, DefaultQueue)
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			const lease = time.Second
			pool := pgtest.Open(t)
			c := NewWith(pool, Options{Lease: lease, PollEvery: 20 * time.Millisecond, Log: slog.New(slog.DiscardHandler)})
			pgtest.Migrate(t, pool, c.Migrations())
			type seen struct {
				cause   error
				written time.Duration // what is left of the lease in the row, on the database's clock
				counted time.Duration // what is left of it as the Worker counts it
			}
			got := make(chan seen, 1)
			k := c.Kind("send", func(ctx context.Context, job Job[struct{}]) error {
				var s seen
				if err := pool.QueryRow(context.WithoutCancel(ctx), `SELECT (extract(epoch FROM lease_until - clock_timestamp()) * 1000000)::bigint * 1000 FROM bites_jobs WHERE id = $1`, [16]byte(job.ID)).Scan(&s.written); err != nil {
					t.Error(err)
				}
				c.run.mu.Lock()
				s.counted = time.Until(c.run.held[job.ID].until)
				c.run.mu.Unlock()
				s.cause = context.Cause(ctx)
				got <- s
				return ctx.Err()
			}, row.kind)
			if _, err := pool.Exec(ctx, c.q.ensureQueues, c.queues); err != nil {
				t.Fatal(err)
			}
			holder, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(ctx)
			if err := row.hold(c, holder); err != nil {
				t.Fatal(err)
			}
			e, err := k.Enqueue(ctx, pool, struct{}{}, row.enq)
			if err != nil {
				t.Fatal(err)
			}
			app := bites.New(bites.Options{Logger: slog.New(slog.DiscardHandler)})
			app.Manage(c.Worker())
			bitetest.New(t, app)
			time.Sleep(lease + 300*time.Millisecond)
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			s := <-got
			if s.cause != nil {
				t.Errorf("the handler began with its ctx ended: %v", s.cause)
			}
			if s.written < lease/2 || s.counted < lease/2 {
				t.Errorf("the handler began with %v of its lease written and %v counted, want most of %v", s.written, s.counted, lease)
			}
			if s.counted > s.written+20*time.Millisecond {
				t.Errorf("the instance counts on %v of the lease and the row has %v: another instance may take the job first", s.counted, s.written)
			}
			for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
				rec, err := c.Get(ctx, e.ID)
				if err != nil {
					t.Fatal(err)
				}
				if rec.State == StateCompleted {
					break
				}
				if rec.State == StateFailed || time.Now().After(deadline) {
					t.Fatalf("the job is %s (%s), want completed", rec.State, rec.LastError)
				}
			}
		})
	}
}

func TestLocalLeaseTimerCancelsContextPromptlyAtExpiryWithoutWaitingForBeat(t *testing.T) {
	clk := bitetest.NewClock()
	c := NewWith(lostBeatDB{during: func() {}}, Options{Clock: clk, Lease: 6 * time.Second, Log: slog.New(slog.DiscardHandler)})
	ctx, cancel := context.WithCancelCause(context.Background())
	h := &held{cancel: cancel}
	h.armLocked(c, clk.Now().Add(6*time.Second))
	defer h.stopTimerLocked()

	clk.Advance(5 * time.Second)
	if ctx.Err() != nil {
		t.Fatalf("ctx cancelled early at 5s: %v", context.Cause(ctx))
	}
	clk.Advance(time.Second)
	if !errors.Is(context.Cause(ctx), ErrLost) {
		t.Fatalf("ctx cause at lease expiry = %v; want ErrLost promptly at h.until", context.Cause(ctx))
	}
}

func TestAPerQueueWakeUpMarksOnlyThatQueueDirty(t *testing.T) {
	r := &runner{
		wake:  make(chan struct{}, 1),
		free:  map[string]int{"billing": 2, "emails": 4},
		dirty: map[string]bool{},
	}
	r.pokeQueue("emails")
	if r.dirtyAll || !r.dirty["emails"] || r.dirty["billing"] {
		t.Fatalf("after pokeQueue(emails): dirtyAll=%v dirty=%v", r.dirtyAll, r.dirty)
	}
	select {
	case <-r.wake:
	default:
		t.Fatal("pokeQueue(emails) did not signal wake")
	}
	r.pokeQueue("unknown")
	select {
	case <-r.wake:
		t.Fatal("pokeQueue(unknown) should not wake worker")
	default:
	}
	r.pokeQueue("")
	if !r.dirtyAll {
		t.Fatal("pokeQueue(\"\") did not set dirtyAll")
	}
}
