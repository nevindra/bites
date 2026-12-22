package jobs

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"path/filepath"
	"testing"
	"time"
	"uuid"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/sqlite"
	"github.com/nevindra/bites/modules/sqlite/sqlitetest"
)

// lockedWorld is a Queue on a file of its own, its test clock, and lock, which takes the file's
// write lock on another connection and returns the function that gives it back.
func lockedWorld(t *testing.T, lease, busyTimeout time.Duration) (c *Queue, pool *sqlite.Pool, clk *bitetest.Clock, lock func() func()) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "jobs.db")
	open := func() *sqlite.Pool {
		p := sqlite.Open(path, sqlite.Options{BusyTimeout: busyTimeout, Log: slog.New(slog.DiscardHandler)})
		t.Cleanup(func() { p.Close() })
		return p
	}
	pool, other := open(), open()
	clk = bitetest.NewClock()
	c = NewWith(pool, Options{Clock: clk, Lease: lease, Log: slog.New(slog.DiscardHandler)})
	sqlitetest.Migrate(t, pool, c.Migrations())
	return c, pool, clk, func() func() {
		tx, err := other.BeginTx(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		return func() { tx.Rollback() }
	}
}

// claimable enqueues one job of a kind and returns the kinds to claim it with.
func claimable(t *testing.T, c *Queue, pool *sqlite.Pool) []string {
	t.Helper()
	k := c.Kind("send", func(context.Context, Job[struct{}]) error { return nil })
	if _, err := k.Enqueue(context.Background(), pool, struct{}{}); err != nil {
		t.Fatal(err)
	}
	return []string{"send"}
}

// ADR 0095 and specs/sqlitejobs-lease (ClaimReadsClockUnderLock): a claim writes its lease from the
// time it holds the write lock, not from before it waited for it, so it never commits a lease that
// is already shortened by the wait.
func TestAClaimThatWaitedForTheWriteLockLeasesFromTheTimeItGotIt(t *testing.T) {
	c, pool, clk, lock := lockedWorld(t, 2*time.Second, 10*time.Second)
	kinds := claimable(t, c, pool)
	unlock := lock()
	got := make(chan []claimed, 1)
	go func() {
		recs, _, err := c.claim(context.Background(), DefaultQueue, 1, kinds, nil)
		if err != nil {
			t.Error(err)
		}
		got <- recs
	}()
	time.Sleep(200 * time.Millisecond) // the claim is waiting for the lock
	clk.Advance(3 * time.Second)       // longer than the lease
	unlock()
	recs := <-got
	if len(recs) != 1 {
		t.Fatalf("the claim took %d jobs, want 1", len(recs))
	}
	if want := clk.Now().Add(2 * time.Second); recs[0].LeaseUntil.Before(want.Add(-time.Millisecond)) {
		t.Fatalf("the lease ends at %v, want %v: the lease counts from when the claim got the lock, or the job is taken back while it runs", recs[0].LeaseUntil, want)
	}
}

// The same for the heartbeat (specs/sqlitejobs-lease, HeartbeatReadsClockUnderLock).
func TestAHeartbeatThatWaitedForTheWriteLockLeasesFromTheTimeItGotIt(t *testing.T) {
	c, pool, clk, lock := lockedWorld(t, 6*time.Second, 10*time.Second)
	recs, claim, err := c.claim(context.Background(), DefaultQueue, 1, claimable(t, c, pool), nil)
	if err != nil || len(recs) != 1 {
		t.Fatalf("claim: %d jobs, %v", len(recs), err)
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	h := &held{claim: claim, until: recs[0].LeaseUntil, cancel: cancel}
	r := &runner{c: c, vals: context.Background(), held: map[uuid.UUID]*held{recs[0].ID: h}}
	unlock := lock()
	done := make(chan struct{})
	go func() { defer close(done); r.beat() }()
	time.Sleep(200 * time.Millisecond) // the heartbeat is waiting for the lock
	clk.Advance(10 * time.Second)      // longer than the lease
	unlock()
	<-done
	if ctx.Err() != nil {
		t.Fatalf("the heartbeat cancelled the job: %v", context.Cause(ctx))
	}
	rec, err := c.Get(context.Background(), recs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if want := clk.Now().Add(6 * time.Second); rec.LeaseUntil.Before(want.Add(-time.Millisecond)) || h.until.Before(want.Add(-time.Millisecond)) {
		t.Fatalf("the heartbeat wrote a lease until %v (counted on as %v), want %v", rec.LeaseUntil, h.until, want)
	}
}

func TestAFailedHeartbeatCancelsAJobWhoseLeaseRanOutWhileTheStatementWaited(t *testing.T) {
	c, _, clk, lock := lockedWorld(t, 3*time.Second, 2*time.Second) // the heartbeat waits a third of the lease, 1s
	ranOut, cancelRanOut := context.WithCancelCause(context.Background())
	holds, cancelHolds := context.WithCancelCause(context.Background())
	r := &runner{c: c, vals: context.Background(), held: map[uuid.UUID]*held{
		{1}: {until: clk.Now().Add(time.Second), cancel: cancelRanOut}, // ends during the wait
		{2}: {until: clk.Now().Add(time.Minute), cancel: cancelHolds},
	}}
	defer lock()()
	done := make(chan struct{})
	go func() { defer close(done); r.beat() }()
	time.Sleep(200 * time.Millisecond) // the heartbeat is waiting for the lock
	clk.Advance(2 * time.Second)
	<-done
	if !errors.Is(context.Cause(ranOut), ErrLost) {
		t.Fatalf("the job whose lease ran out during the failed heartbeat has cause %v, want ErrLost", context.Cause(ranOut))
	}
	if holds.Err() != nil {
		t.Fatalf("the job whose lease still holds was cancelled: %v", context.Cause(holds))
	}
}

// lastOutcome is an Observer that keeps the last Outcome it was given.
type lastOutcome struct{ out Outcome }

func (l *lastOutcome) Start(ctx context.Context, _ Record) context.Context { return ctx }
func (l *lastOutcome) End(_ context.Context, _ Record, out Outcome)        { l.out = out }

// ADR 0095 and issue #50: the times an attempt is recorded with are read once the write lock is
// held, so a finished_at and a run_at do not count from before the wait for it.
func TestAnAttemptRecordedAfterAWaitForTheWriteLockIsTimedFromWhenItGotIt(t *testing.T) {
	for _, row := range []struct {
		name string
		// end is what the handler returns; stop cancels the ctx given to Work.
		end   func(stop context.CancelFunc) error
		state State
		// next is how long after the lock the job is due; a completed job has a finished_at instead.
		next time.Duration
		// busy is the pools' busy timeout: under the wait, the record's transaction is tried again.
		busy time.Duration
	}{
		{"a completion", func(context.CancelFunc) error { return nil }, StateCompleted, 0, 10 * time.Second},
		{"a failed attempt and its backoff", func(context.CancelFunc) error { return errors.New("no") }, StateAvailable, time.Minute, 10 * time.Second},
		{"a snooze", func(context.CancelFunc) error { return Snooze(time.Hour) }, StateAvailable, time.Hour, 10 * time.Second},
		{"a failure for good", func(context.CancelFunc) error { return Fail(errors.New("no")) }, StateFailed, 0, 10 * time.Second},
		{"a release at shutdown", func(stop context.CancelFunc) error { stop(); return context.Canceled }, StateAvailable, 0, 10 * time.Second},
		{"a snooze whose transaction is tried again past the busy timeout", func(context.CancelFunc) error { return Snooze(time.Hour) }, StateAvailable, time.Hour, 20 * time.Millisecond},
	} {
		t.Run(row.name, func(t *testing.T) {
			c, pool, clk, lock := lockedWorld(t, time.Hour, row.busy)
			var seen lastOutcome
			c.opt.Observers = []Observer{&seen}
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			running, finish := make(chan struct{}), make(chan struct{})
			k := c.Kind("send", func(context.Context, Job[struct{}]) error {
				close(running)
				<-finish
				return row.end(stop)
			}, KindOptions{Backoff: func(int) time.Duration { return time.Minute }})
			e, err := k.Enqueue(context.Background(), pool, struct{}{})
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			go func() { defer close(done); c.Work(ctx) }() // its error is that of the stop
			<-running
			unlock := lock()
			close(finish)
			time.Sleep(200 * time.Millisecond) // the record is waiting for the lock
			clk.Advance(10 * time.Minute)
			unlock()
			<-done
			rec, err := c.Get(context.Background(), e.ID)
			if err != nil {
				t.Fatal(err)
			}
			if rec.State != row.state {
				t.Fatalf("the job is %s, want %s", rec.State, row.state)
			}
			got, want := rec.RunAt, clk.Now().Add(row.next)
			if row.state != StateAvailable {
				got = rec.FinishedAt
			}
			if got.Sub(want).Abs() > time.Millisecond {
				t.Fatalf("the recorded time is %v, want %v: it counts from when the record got the lock", got, want)
			}
			if row.state == StateAvailable && seen.out.Next.Sub(want).Abs() > time.Millisecond {
				t.Fatalf("the Outcome's Next is %v, want %v", seen.out.Next, want)
			}
		})
	}
}

func TestLocalLeaseTimerCancelsContextPromptlyAtExpiryWithoutWaitingForBeat(t *testing.T) {
	c, _, clk, _ := lockedWorld(t, 6*time.Second, 2*time.Second)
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

// Issue #206 (twins-3): a claim with no Options.Clock that waited for the write lock, another
// writer's or a PauseOf's, runs its job under a whole lease, in the row and as the instance counts
// it.
func TestAClaimThatWaitedLongerThanTheLeaseRunsItsJobUnderAWholeLease(t *testing.T) {
	ctx := context.Background()
	pauseOf := func(c *Queue, tx *sql.Tx) error {
		_, _, err := c.PauseOf(ctx, tx, DefaultQueue)
		return err
	}
	for _, row := range []struct {
		name string
		kind KindOptions
		enq  EnqueueOptions
		hold func(c *Queue, tx *sql.Tx) error
	}{
		{"for another writer", KindOptions{MaxAttempts: 1}, EnqueueOptions{}, func(*Queue, *sql.Tx) error { return nil }},
		{"for a PauseOf", KindOptions{MaxAttempts: 1}, EnqueueOptions{}, pauseOf},
		{"for a PauseOf, of a kind with a limit", KindOptions{MaxAttempts: 1, MaxRunningPerKey: 1}, EnqueueOptions{LimitKey: "u1"}, pauseOf},
	} {
		t.Run(row.name, func(t *testing.T) {
			const lease = time.Second
			path := filepath.Join(t.TempDir(), "jobs.db")
			open := func() *sqlite.Pool {
				p := sqlite.Open(path, sqlite.Options{BusyTimeout: 10 * time.Second, Log: slog.New(slog.DiscardHandler)})
				t.Cleanup(func() { p.Close() })
				return p
			}
			pool, other := open(), open()
			c := NewWith(pool, Options{Lease: lease, PollEvery: 20 * time.Millisecond, Log: slog.New(slog.DiscardHandler)})
			sqlitetest.Migrate(t, pool, c.Migrations())
			type seen struct {
				cause   error
				written time.Duration // what is left of the lease in the row
				counted time.Duration // what is left of it as the Worker counts it
			}
			got := make(chan seen, 1)
			k := c.Kind("send", func(ctx context.Context, job Job[struct{}]) error {
				var s seen
				if r, err := c.Get(context.WithoutCancel(ctx), job.ID); err != nil {
					t.Error(err)
				} else {
					s.written = time.Until(r.LeaseUntil)
				}
				c.run.mu.Lock()
				s.counted = time.Until(c.run.held[job.ID].until)
				c.run.mu.Unlock()
				s.cause = context.Cause(ctx)
				got <- s
				return ctx.Err()
			}, row.kind)
			app := bites.New(bites.Options{Logger: slog.New(slog.DiscardHandler)})
			app.Manage(c.Worker())
			bitetest.New(t, app)
			// Due a moment from now: the Worker has started, and the writer takes the lock before
			// the claim that finds the job.
			row.enq.Delay = 300 * time.Millisecond
			e, err := k.Enqueue(ctx, pool, struct{}{}, row.enq)
			if err != nil {
				t.Fatal(err)
			}
			holder, err := other.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback()
			if err := row.hold(c, holder); err != nil {
				t.Fatal(err)
			}
			time.Sleep(row.enq.Delay + lease + 300*time.Millisecond)
			if err := holder.Rollback(); err != nil {
				t.Fatal(err)
			}
			var s seen
			select {
			case s = <-got:
			case <-time.After(10 * time.Second):
				t.Fatal("the job did not run after the writer let go")
			}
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
