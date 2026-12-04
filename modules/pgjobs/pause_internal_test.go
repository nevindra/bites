package pgjobs

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pg/pgtest"
)

// ADR 0095, "A queue is paused and resumed", and specs/pgjobs-pause (ClaimLocksQueue): a claim that
// meets a Pause not yet committed waits for it, and once it has committed claims nothing. Without
// the claim's FOR SHARE the claim reads the queue as it was before the Pause and takes the job, and
// a Pause that has returned would not keep the queue's jobs from being claimed.
func TestAClaimThatMeetsAPauseInFlightWaitsForItAndClaimsNothing(t *testing.T) {
	c, pool := pauseWorld(t)
	ctx := context.Background()
	// The queue's row exists, as it does once this instance has claimed: the claim alone meets the
	// Pause, not the INSERT that makes the row.
	if _, _, err := c.claim(ctx, DefaultQueue, 0, []string{"none"}, nil); err != nil {
		t.Fatal(err)
	}
	claimMeetsPause(t, c, pool)
}

// specs/pgjobs-pause (EnsureRows): a claimer makes its queues' rows before it claims, so a Pause
// that inserts the row of a queue no claim has made yet is waited for too. Without it the claim
// finds no row, reads it as not paused, and takes the job.
func TestAClaimOfAQueueWhoseRowAPauseIsMakingWaitsForThePause(t *testing.T) {
	c, pool := pauseWorld(t)
	claimMeetsPause(t, c, pool)
}

// pauseWorld is a Queue on a table of its own with one job due.
func pauseWorld(t *testing.T) (*Queue, *pg.Pool) {
	ctx := context.Background()
	pool := pgtest.Open(t)
	c := NewWith(pool, Options{Log: slog.New(slog.DiscardHandler)})
	pgtest.Migrate(t, pool, c.Migrations())
	k := c.Kind("k", func(context.Context, Job[struct{}]) error { return nil })
	if _, err := k.Enqueue(ctx, pool, struct{}{}); err != nil {
		t.Fatal(err)
	}
	return c, pool
}

// claimMeetsPause holds a Pause uncommitted, runs Work beside it, and asserts that Work waits for
// the Pause and, once it has committed, claims nothing.
func claimMeetsPause(t *testing.T, c *Queue, pool *pg.Pool) {
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, c.q.pause, DefaultQueue, c.now(), "in flight"); err != nil {
		t.Fatal(err)
	}
	ran := make(chan int, 1)
	go func() {
		n, _ := c.Work(ctx)
		ran <- n
	}()
	select {
	case n := <-ran:
		t.Fatalf("Work ran %d jobs while a Pause was in flight; its claim must wait for the Pause", n)
	case <-time.After(300 * time.Millisecond):
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if n := <-ran; n != 0 {
		t.Fatalf("once the Pause committed the waiting claim ran %d jobs, want none", n)
	}
}
