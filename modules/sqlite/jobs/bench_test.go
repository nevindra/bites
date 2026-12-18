package jobs_test

import (
	"context"
	"fmt"
	"testing"
	"time"
	"uuid"

	"github.com/nevindra/bites/modules/sqlite"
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

func BenchmarkList20k(b *testing.B) {
	w := newWorld(b)
	c := w.client(jobs.Options{})
	c.Kind("send", func(context.Context, jobs.Job[mail]) error { return nil })
	var midID uuid.UUID
	now := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	ins := sqlite.NewStatement(`INSERT INTO bites_jobs (id, kind, queue, state, args, priority, attempt, max_attempts, scheduled_at, run_at, created_at)
				 VALUES ($1, 'send', 'default', $2, '{"to":"a@b"}', 0, 0, 5, $3, $3, $3)`)
	if err := sqlite.WithTx(ctx, w.pool, sqlite.TxOptions{}, func(tx sqlite.Tx) error {
		for i := range 20000 {
			var id uuid.UUID
			id[0] = byte(i >> 24)
			id[1] = byte(i >> 16)
			id[2] = byte(i >> 8)
			id[3] = byte(i)
			id[6] = 0x70
			id[8] = 0x80
			if i == 10000 {
				midID = id
			}
			state := "completed"
			if i >= 19950 {
				state = "available"
			}
			if _, err := ins.Exec(ctx, tx, id.String(), state, now); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		b.Fatal(err)
	}
	b.Run("before", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			rows, err := c.List(ctx, jobs.ListOptions{Before: midID, Limit: 50})
			if err != nil || len(rows) != 50 {
				b.Fatal(len(rows), err)
			}
		}
	})
	b.Run("state=available", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			rows, err := c.List(ctx, jobs.ListOptions{State: jobs.StateAvailable, Limit: 50})
			if err != nil || len(rows) != 50 {
				b.Fatal(len(rows), err)
			}
		}
	})
	_ = fmt.Sprint()
}
