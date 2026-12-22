package jobs_test

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites/modules/sqlite/jobs"
)

// Issue #206 (twins-1): a release that moves a limited kind to a queue of its own leaves the jobs
// stored before it in the old queue, and they are claimed there under the limit still, beside the
// ones in the new queue.
func TestJobsLeftInTheOldQueueOfALimitedKindThatMovedKeepItsLimit(t *testing.T) {
	w := newWorld(t)
	qs := map[string]int{jobs.DefaultQueue: 5, "uploads": 5}
	old := w.client(jobs.Options{Queues: qs}).Kind("upload", func(context.Context, jobs.Job[mail]) error { return nil }, jobs.KindOptions{MaxRunningPerKey: 1})
	for range 5 {
		enqueue(t, old, w.pool, mail{}, jobs.EnqueueOptions{LimitKey: "alice"})
	}
	var now, most, done atomic.Int32
	c := w.client(jobs.Options{Queues: qs, PollEvery: 10 * time.Millisecond})
	k := c.Kind("upload", func(context.Context, jobs.Job[mail]) error {
		n := now.Add(1)
		for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
		}
		time.Sleep(30 * time.Millisecond)
		now.Add(-1)
		done.Add(1)
		return nil
	}, jobs.KindOptions{MaxRunningPerKey: 1, Queue: c.Named("uploads")})
	enqueue(t, k, w.pool, mail{}, jobs.EnqueueOptions{LimitKey: "alice"})
	serve(t, c)
	waitFor(t, "every job to run", func() bool { return done.Load() == 6 })
	if most.Load() != 1 {
		t.Fatalf("%d jobs of one key ran at once after the kind moved to a queue of its own, want 1", most.Load())
	}
}

// ADR 0095: a key on a kind with no limit, a key on another queue, a key too long and a negative
// limit are refused, each naming what to change.
func TestALimitKeyIsRefusedWhereNoLimitCountsIt(t *testing.T) {
	w := newWorld(t)
	c := w.client(jobs.Options{Queues: map[string]int{jobs.DefaultQueue: 1, "other": 1}})
	free := c.Kind("free", func(context.Context, jobs.Job[mail]) error { return nil })
	limited := c.Kind("limited", func(context.Context, jobs.Job[mail]) error { return nil }, jobs.KindOptions{MaxRunningPerKey: 1})
	for _, tc := range []struct {
		k    *jobs.Kind[mail]
		o    jobs.EnqueueOptions
		want string
	}{
		{free, jobs.EnqueueOptions{LimitKey: "a"}, "the kind has no MaxRunningPerKey"},
		{limited, jobs.EnqueueOptions{LimitKey: "a", Queue: c.Named("other")}, "goes on its kind's queue"},
		{limited, jobs.EnqueueOptions{LimitKey: strings.Repeat("x", 513)}, "the limit key is 513 bytes"},
	} {
		if _, err := tc.k.Enqueue(ctx, w.pool, mail{}, tc.o); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("Enqueue(%+v) = %v, want %q", tc.o, err, tc.want)
		}
	}
	defer func() {
		if v := fmt.Sprint(recover()); !strings.Contains(v, "MaxRunningPerKey is -1") {
			t.Fatalf("a negative MaxRunningPerKey panicked with %q", v)
		}
	}()
	c.Kind("bad", func(context.Context, jobs.Job[mail]) error { return nil }, jobs.KindOptions{MaxRunningPerKey: -1})
}
