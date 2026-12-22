package jobs_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites/modules/pg/jobs"
	"github.com/nevindra/bites/modules/pg/notify"
)

// BenchmarkEnqueue is one Enqueue through the pool, one at a time, without and with the wake-up
// notification (a second statement).
func BenchmarkEnqueue(b *testing.B) {
	for _, notify := range []bool{false, true} {
		b.Run(fmt.Sprintf("notify=%v", notify), func(b *testing.B) {
			w := newWorld(b)
			o := jobs.Options{Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
			if notify {
				o.Notify = newNotifier(w)
			}
			c := w.client(o)
			k := c.Kind("send", func(context.Context, jobs.Job[mail]) error { return nil })
			b.ResetTimer()
			for b.Loop() {
				if _, err := k.Enqueue(ctx, w.pool, mail{To: "someone@example.com"}); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "jobs/s")
		})
	}
}

// done counts attempts that have been recorded and closes ch at want.
type done struct {
	n    atomic.Int64
	want int64
	ch   chan struct{}
}

func (d *done) Start(ctx context.Context, _ jobs.Record) context.Context { return ctx }
func (d *done) End(context.Context, jobs.Record, jobs.Outcome) {
	if d.n.Add(1) == d.want {
		close(d.ch)
	}
}

// BenchmarkComplete is the throughput of the Service on jobs that are already stored, from the
// first claim to the last completion recorded, with one and with eight workers on one instance.
// The handler does nothing, so this is the queue's own cost: a claim of up to the free workers, an
// UPDATE that records each completion, and the heartbeat.
func BenchmarkComplete(b *testing.B) {
	for _, workers := range []int{1, 8} {
		b.Run(fmt.Sprintf("workers=%d", workers), func(b *testing.B) {
			w := newWorld(b)
			d := &done{want: int64(b.N), ch: make(chan struct{})}
			c := w.client(jobs.Options{Queues: map[string]int{"default": workers}, Observers: []jobs.Observer{d}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
			k := c.Kind("noop", func(context.Context, jobs.Job[int]) error { return nil })
			for i := range b.N {
				enqueue(b, k, w.pool, i)
			}
			b.ResetTimer()
			serve(b, c)
			select {
			case <-d.ch:
			case <-time.After(5 * time.Minute):
				b.Fatalf("%d of %d jobs completed", d.n.Load(), b.N)
			}
			b.StopTimer()
			b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "jobs/s")
		})
	}
}

func BenchmarkEnqueueWithNotifyBroker(b *testing.B) {
	w := newWorld(b)
	broker := notify.New(notify.Options{Config: w.pool.ConnConfig(), Channel: "jobs_" + w.table, Pool: w.pool, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	b.Cleanup(func() { broker.Close() })
	c := w.client(jobs.Options{Notify: broker, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	k := c.Kind("send", func(context.Context, jobs.Job[mail]) error { return nil })
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := k.Enqueue(ctx, w.pool, mail{To: "someone@example.com"}); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "jobs/s")
}

func BenchmarkWork200(b *testing.B) {
	w := newWorld(b)
	c := w.client(jobs.Options{Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	c.Kind("noop", func(context.Context, jobs.Job[int]) error { return nil })
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		b.StopTimer()
		if _, err := w.pool.Exec(ctx, `DELETE FROM "`+w.table+`"`); err != nil {
			b.Fatal(err)
		}
		if _, err := w.pool.Exec(ctx, `INSERT INTO "`+w.table+`" (id, kind, queue, state, args, priority, attempt, max_attempts, scheduled_at, run_at, created_at)
			SELECT gen_random_uuid(), 'noop', 'default', 'available', '1', 0, 0, 5, now(), now(), now() FROM generate_series(1, 200)`); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
		n, err := c.Work(ctx)
		if err != nil || n != 200 {
			b.Fatalf("Work = (%d, %v)", n, err)
		}
	}
}

func BenchmarkRescue10kRunning(b *testing.B) {
	w := newWorld(b)
	c := w.client(jobs.Options{Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	c.Kind("noop", func(context.Context, jobs.Job[int]) error { return nil })
	if _, err := w.pool.Exec(ctx, `INSERT INTO "`+w.table+`" (id, kind, queue, state, args, priority, attempt, max_attempts, scheduled_at, run_at, created_at, attempted_at, lease_until, claim)
		SELECT gen_random_uuid(), 'noop', 'default', 'running', '1', 0, 1, 5, now(), now(), now(), now(), now() + interval '1 hour', gen_random_uuid()
		FROM generate_series(1, 10000)`); err != nil {
		b.Fatal(err)
	}
	if _, err := w.pool.Exec(ctx, `ANALYZE "`+w.table+`"`); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		n, err := c.Rescue(ctx)
		if err != nil || n != 0 {
			b.Fatalf("Rescue = (%d, %v)", n, err)
		}
	}
}
