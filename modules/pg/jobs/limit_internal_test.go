package jobs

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
	k := c.Kind("upload", func(context.Context, Job[struct{}]) error { return nil }, KindOptions{MaxRunningPerKey: 1})
	if _, err := k.Enqueue(ctx, pool, struct{}{}, EnqueueOptions{LimitKey: "alice"}); err != nil {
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
	var took int
	rows, err := tx.Query(ctx, c.q.claimLimited, c.at(), micros(time.Minute), [16]byte(newID(c.now())), DefaultQueue, []string{"upload"}, 10, [][16]byte{}, []string{"upload"}, []int32{1})
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		took++
	}
	if rows.Err() != nil || took != 1 {
		t.Fatalf("the first claim took %d jobs of alice (%v), want 1", took, rows.Err())
	}
	if _, err := k.Enqueue(ctx, pool, struct{}{}, EnqueueOptions{LimitKey: "alice", Priority: 10}); err != nil {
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

// Issue #206 (twins-1): a queue that is no limited kind's own pays for the limit only when it holds
// jobs a limited kind left there. Its other jobs are claimed without the queue's lock, which here
// another claim holds, and the job left behind only under it.
func TestAQueueALimitedKindMovedFromTakesTheLocksOnlyForTheJobsLeftThere(t *testing.T) {
	_, pool := pauseWorld(t)
	ctx := context.Background()
	qs := map[string]int{DefaultQueue: 5, "uploads": 5}
	nop := func(context.Context, Job[struct{}]) error { return nil }
	old := NewWith(pool, Options{Queues: qs}).Kind("upload", nop, KindOptions{MaxRunningPerKey: 1})
	c := NewWith(pool, Options{Queues: qs})
	c.Kind("upload", nop, KindOptions{MaxRunningPerKey: 1, Queue: c.Named("uploads")})
	other := c.Kind("other", nop)
	for range 2 {
		if _, err := old.Enqueue(ctx, pool, struct{}{}, EnqueueOptions{LimitKey: "alice"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := other.Enqueue(ctx, pool, struct{}{}); err != nil {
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
	soon, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	kinds := []string{"other", "upload"}
	recs, _, err := c.claim(soon, DefaultQueue, 10, kinds, nil)
	if err != nil || len(recs) != 1 || recs[0].Kind != "other" {
		t.Fatalf("beside a claim that holds the queue's lock a claim took %d jobs (%v), want the one job of the kind with no limit", len(recs), err)
	}
	short, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	if recs, _, err := c.claim(short, DefaultQueue, 10, kinds, nil); err == nil {
		t.Fatalf("the claim of the jobs left behind took %d without waiting for the queue's lock", len(recs))
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if recs, _, err := c.claim(ctx, DefaultQueue, 10, kinds, nil); err != nil || len(recs) != 1 || recs[0].LimitKey != "alice" {
		t.Fatalf("with the lock free the claim took %d of alice's jobs (%v), want 1", len(recs), err)
	}
}
