package jobs_test

import (
	"context"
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
