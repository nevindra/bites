package jobs_test

import (
	"context"
	"testing"

	"github.com/nevindra/bites/modules/sqlite/jobs"
)

func BenchmarkEnqueue(b *testing.B) {
	w := newWorld(b)
	c := w.client(jobs.Options{})
	k := c.Kind("send", func(context.Context, jobs.Job[mail]) error { return nil })
	b.ReportAllocs()
	for b.Loop() {
		if _, err := k.Enqueue(ctx, w.pool, mail{To: "a@b"}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkEnqueueAndWork(b *testing.B) {
	w := newWorld(b)
	c := w.client(jobs.Options{})
	k := c.Kind("send", func(context.Context, jobs.Job[mail]) error { return nil })
	b.ReportAllocs()
	for b.Loop() {
		if _, err := k.Enqueue(ctx, w.pool, mail{To: "a@b"}); err != nil {
			b.Fatal(err)
		}
		if n, err := c.Work(ctx); err != nil || n != 1 {
			b.Fatal(n, err)
		}
	}
}
