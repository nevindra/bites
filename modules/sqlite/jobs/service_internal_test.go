package jobs

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"testing"
	"time"
	"uuid"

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
	got := make(chan []Record, 1)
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
