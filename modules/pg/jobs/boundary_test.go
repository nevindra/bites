package jobs_test

import (
	"context"
	"math"
	"strings"
	"testing"

	"github.com/nevindra/bites/modules/pg/jobs"
)

// The row of the boundary table (issue #215) that is pg/jobs' alone: KindOptions.MaxAttempts and
// EnqueueOptions.MaxAttempts are stored in an integer column, so past math.MaxInt32 they are
// refused where they are given and not at the insert.
func TestAKindsOrAnEnqueuesMaxAttemptsPastTheColumnIsRefused(t *testing.T) {
	w := newWorld(t)
	c := w.client(jobs.Options{})
	handle := func(context.Context, jobs.Job[mail]) error { return nil }
	mustPanic(t, "a kind", "more than the integer column of the jobs table holds: give at most 2147483647", func() {
		c.Kind("big", handle, jobs.KindOptions{MaxAttempts: math.MaxInt32 + 1})
	})
	k := c.Kind("k", handle)
	if _, err := k.Enqueue(ctx, w.pool, mail{}, jobs.EnqueueOptions{MaxAttempts: math.MaxInt32}); err != nil {
		t.Fatalf("an enqueue of MaxInt32 attempts returned %v", err)
	}
	if _, err := k.Enqueue(ctx, w.pool, mail{}, jobs.EnqueueOptions{MaxAttempts: math.MaxInt32 + 1}); err == nil || !strings.Contains(err.Error(), "give at most 2147483647") {
		t.Fatalf("an enqueue past MaxInt32 attempts returned %v", err)
	}
}
