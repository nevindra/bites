package sqlitejobs_test

import (
	"context"
	"testing"

	"github.com/nevindra/bites/modules/sqlitejobs"
)

func BenchmarkEnqueue(b *testing.B) {
	w := newWorld(b)
	c := w.client(sqlitejobs.Options{})
	k := c.Kind("send", func(context.Context, sqlitejobs.Job[mail]) error { return nil })
	b.ReportAllocs()
	for b.Loop() {
		if _, err := k.Enqueue(ctx, w.pool, mail{To: "a@b"}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkEnqueueAndWork(b *testing.B) {
	w := newWorld(b)
	c := w.client(sqlitejobs.Options{})
	k := c.Kind("send", func(context.Context, sqlitejobs.Job[mail]) error { return nil })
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
