package pgjobs

import (
	"context"
	"testing"
	"time"
)

// ADR 0095, "Jobs of one key run at most so many at once", and specs/pgjobs-limit (SerializeClaims):
// a claim of a queue with a limited kind waits for another claim of the queue under way, and then
// counts the job that one took. The ranking alone keeps two claims of the same rows apart (each
// ranks the uncommitted claim's job first and takes at most that one, which SKIP LOCKED passes
// over); it does not when a job of the key ranked higher arrives meanwhile. Here alice#1 is taken
// by a claim not yet committed, alice#2 with a higher priority is enqueued, and a second claim
// starts: without the lock its snapshot sees no alice running and alice#2 ranked first, and it
// takes alice#2, two of alice at once with a limit of one.
func TestAClaimThatWaitsForAnotherClaimOfTheQueueCountsTheJobsItTook(t *testing.T) {
	c, pool := pauseWorld(t)
	ctx := context.Background()
	k := Register(c, "upload", func(context.Context, Job[struct{}]) error { return nil }, KindOptions{MaxRunningPerKey: 1})
	if _, err := k.Enqueue(ctx, pool, struct{}{}, EnqueueOptions{ConcurrencyKey: "alice"}); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, c.q.claimLock, "bites/pgjobs/claim/"+c.table+"/"+DefaultQueue); err != nil {
		t.Fatal(err)
	}
	now := c.now()
	var took int
	rows, err := tx.Query(ctx, c.q.claimLimited, now, now.Add(time.Minute), [16]byte(newID(now)), DefaultQueue, []string{"upload"}, 10, [][16]byte{}, []string{"upload"}, []int32{1})
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		took++
	}
	if rows.Err() != nil || took != 1 {
		t.Fatalf("the first claim took %d jobs of alice (%v), want 1", took, rows.Err())
	}
	if _, err := k.Enqueue(ctx, pool, struct{}{}, EnqueueOptions{ConcurrencyKey: "alice", Priority: 10}); err != nil {
		t.Fatal(err)
	}
	got := make(chan int, 1)
	go func() {
		recs, _, err := c.claim(ctx, DefaultQueue, 10, []string{"upload"}, nil)
		if err != nil {
			t.Error(err)
		}
		got <- len(recs)
	}()
	early := false
	select {
	case n := <-got:
		early = true
		got <- n
	case <-time.After(300 * time.Millisecond):
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if n := <-got; n != 0 {
		t.Fatalf("a second claim took %d job of alice while one was running, over the limit of one (it returned before the first claim committed: %v)", n, early)
	}
	if early {
		t.Fatal("a second claim returned while the first was under way; it must wait for it")
	}
}
