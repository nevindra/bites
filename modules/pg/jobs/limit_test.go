package jobs_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites/modules/pg/jobs"
)

type upload struct {
	User string
}

// ADR 0095, "Jobs of one key run at most so many at once": two instances with four workers each
// never run two jobs of one key at once, run the jobs of two keys side by side, and run them all.
func TestJobsOfOneKeyRunAtMostTheKindsLimitAtOnceAcrossInstances(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	var mu sync.Mutex
	running, most := map[string]int{}, map[string]int{}
	together, done := 0, 0
	handle := func(ctx context.Context, job jobs.Job[upload]) error {
		mu.Lock()
		running[job.LimitKey]++
		most[job.LimitKey] = max(most[job.LimitKey], running[job.LimitKey])
		together = max(together, running["alice"]+running["bob"])
		mu.Unlock()
		time.Sleep(15 * time.Millisecond)
		mu.Lock()
		running[job.LimitKey]--
		done++
		mu.Unlock()
		return nil
	}
	var k *jobs.Kind[upload]
	for i := range 2 {
		c := w.client(jobs.Options{Queues: map[string]int{jobs.DefaultQueue: 4}, PollEvery: 10 * time.Millisecond})
		kk := c.Kind("upload", handle, jobs.KindOptions{MaxRunningPerKey: 1})
		if i == 0 {
			k = kk
		}
		serve(t, c)
	}
	for i := range 16 {
		user := []string{"alice", "bob"}[i%2]
		enqueue(t, k, w.pool, upload{User: user}, jobs.EnqueueOptions{LimitKey: user})
	}
	waitFor(t, "every job to run", func() bool { mu.Lock(); defer mu.Unlock(); return done == 16 })
	if most["alice"] != 1 || most["bob"] != 1 {
		t.Fatalf("at most %v jobs of one key ran at once, want 1 each", most)
	}
	if together < 2 {
		t.Fatalf("the jobs of two keys never ran side by side (%d at most); a limit per key must not hold the others back", together)
	}
}

// ADR 0095: a claim of a batch takes no more of a key than its free places.
func TestABatchClaimTakesNoMoreOfAKeyThanItsFreePlaces(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	c := w.client(jobs.Options{Queues: map[string]int{jobs.DefaultQueue: 10}, PollEvery: 10 * time.Millisecond})
	release := make(chan struct{})
	started := make(chan string, 10)
	k := c.Kind("upload", func(ctx context.Context, job jobs.Job[upload]) error {
		started <- job.LimitKey
		<-release
		return nil
	}, jobs.KindOptions{MaxRunningPerKey: 2})
	for range 5 {
		enqueue(t, k, w.pool, upload{}, jobs.EnqueueOptions{LimitKey: "alice"})
	}
	enqueue(t, k, w.pool, upload{}, jobs.EnqueueOptions{})
	serve(t, c)
	defer close(release)
	got := map[string]int{}
	for range 3 {
		select {
		case key := <-started:
			got[key]++
		case <-time.After(10 * time.Second):
			t.Fatalf("only %v started", got)
		}
	}
	select {
	case key := <-started:
		t.Fatalf("a fourth job (key %q) started beside %v; the limit of two for alice must hold", key, got)
	case <-time.After(200 * time.Millisecond):
	}
	if got["alice"] != 2 || got[""] != 1 {
		t.Fatalf("the jobs that started are %v, want two of alice and the one without a key", got)
	}
}

// ADR 0095: a key on a kind with no limit, a key on another queue, and a negative limit are refused,
// each naming what to change.
func TestALimitKeyIsRefusedWhereNoLimitCountsIt(t *testing.T) {
	w := newWorld(t)
	c := w.client(jobs.Options{Queues: map[string]int{jobs.DefaultQueue: 1, "other": 1}})
	free := c.Kind("free", func(context.Context, jobs.Job[upload]) error { return nil })
	limited := c.Kind("limited", func(context.Context, jobs.Job[upload]) error { return nil }, jobs.KindOptions{MaxRunningPerKey: 1})
	for _, tc := range []struct {
		k    *jobs.Kind[upload]
		o    jobs.EnqueueOptions
		want string
	}{
		{free, jobs.EnqueueOptions{LimitKey: "a"}, "the kind has no MaxRunningPerKey"},
		{limited, jobs.EnqueueOptions{LimitKey: "a", Queue: c.Named("other")}, "goes on its kind's queue"},
		{limited, jobs.EnqueueOptions{LimitKey: strings.Repeat("x", 513)}, "the limit key is 513 bytes"},
	} {
		if _, err := tc.k.Enqueue(ctx, w.pool, upload{}, tc.o); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("Enqueue(%+v) = %v, want %q", tc.o, err, tc.want)
		}
	}
	defer func() {
		if v := fmt.Sprint(recover()); !strings.Contains(v, "MaxRunningPerKey is -1") {
			t.Fatalf("a negative MaxRunningPerKey panicked with %q", v)
		}
	}()
	c.Kind("bad", func(context.Context, jobs.Job[upload]) error { return nil }, jobs.KindOptions{MaxRunningPerKey: -1})
}

// Issue #206 (twins-1): a release that moves a limited kind to a queue of its own leaves the jobs
// stored before it in the old queue, and they are claimed there under the limit still, by every
// instance and beside the ones in the new queue that this instance runs.
func TestJobsLeftInTheOldQueueOfALimitedKindThatMovedKeepItsLimit(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	qs := map[string]int{jobs.DefaultQueue: 5, "uploads": 5}
	old := w.client(jobs.Options{Queues: qs}).Kind("upload", func(context.Context, jobs.Job[upload]) error { return nil }, jobs.KindOptions{MaxRunningPerKey: 1})
	for range 5 {
		enqueue(t, old, w.pool, upload{}, jobs.EnqueueOptions{LimitKey: "alice"})
	}
	var now, most, done atomic.Int32
	c := w.client(jobs.Options{Queues: qs, PollEvery: 10 * time.Millisecond})
	k := c.Kind("upload", func(context.Context, jobs.Job[upload]) error {
		n := now.Add(1)
		for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
		}
		time.Sleep(30 * time.Millisecond)
		now.Add(-1)
		done.Add(1)
		return nil
	}, jobs.KindOptions{MaxRunningPerKey: 1, Queue: c.Named("uploads")})
	enqueue(t, k, w.pool, upload{}, jobs.EnqueueOptions{LimitKey: "alice"})
	serve(t, c)
	waitFor(t, "every job to run", func() bool { return done.Load() == 6 })
	if most.Load() != 1 {
		t.Fatalf("%d jobs of one key ran at once after the kind moved to a queue of its own, want 1", most.Load())
	}
}
