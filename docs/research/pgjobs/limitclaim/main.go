// Command limitclaim times a claim of a queue whose kind has a MaxRunningPerKey, with a deep
// backlog of due jobs (ADR 0095, "Jobs of one key run at most so many at once"). It answers the
// risk review of 2026-12-03: how long does a claim take when every key of the backlog is at its
// limit, and when one free key's job sits behind them all.
//
//	BITES_PG_URL=postgres://... go run . [-jobs 200000] [-keys 10] [-reps 15]
//	BITES_PG_URL=postgres://... go run -modfile=before.mod .   # against the code before the change
//
// Each scenario prints the time of Client.Work (its rescue, then one claim; the free key's run
// also runs the job), as the median and the range of -reps runs.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nevindra/bites/migrate"
	"github.com/nevindra/bites/modules/pgjobs"
	"github.com/nevindra/bites/modules/pgmigrate"
)

func main() {
	jobs := flag.Int("jobs", 200_000, "due jobs in the backlog")
	keys := flag.Int("keys", 10, "concurrency keys the backlog is spread over")
	reps := flag.Int("reps", 15, "runs of each scenario")
	flag.Parse()
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, os.Getenv("BITES_PG_URL"))
	must(err)
	defer pool.Close()
	table := fmt.Sprintf("limitclaim_%d", os.Getpid())
	defer pool.Exec(ctx, `DROP TABLE IF EXISTS "`+table+`", "`+table+`_periodic", "`+table+`_queues"`)
	c := pgjobs.New(pgjobs.Options{Pool: pool, Table: table, Log: slog.New(slog.DiscardHandler)})
	must(pgmigrate.Run(ctx, pool, c.Migrations()))
	defer pool.Exec(ctx, `DELETE FROM `+migrate.Table+` WHERE set_name = $1`, "pgjobs/"+table)
	k := pgjobs.Register(c, "upload", func(context.Context, pgjobs.Job[struct{}]) error { return nil }, pgjobs.KindOptions{MaxRunningPerKey: 1})
	// One running job of each key puts every key at its limit.
	for i := range *keys {
		e, err := k.Enqueue(ctx, pool, struct{}{}, pgjobs.EnqueueOptions{ConcurrencyKey: fmt.Sprint("key", i)})
		must(err)
		_, err = pool.Exec(ctx, `UPDATE "`+table+`" SET state = 'running', lease_until = now() + interval '1 hour', claim = gen_random_uuid() WHERE id = $1`, [16]byte(e.ID))
		must(err)
	}
	_, err = pool.Exec(ctx, `INSERT INTO "`+table+`" (id, kind, queue, state, args, priority, attempt, max_attempts, scheduled_at, run_at, created_at, concurrency_key)
SELECT gen_random_uuid(), 'upload', 'default', 'available', '{}', 0, 0, 25, now() - interval '1 hour', now() - interval '1 hour' + g * interval '1 microsecond', now(), 'key' || (g % $2)
FROM generate_series(1, $1) AS g`, *jobs, *keys)
	must(err)
	_, err = pool.Exec(ctx, `ANALYZE "`+table+`"`)
	must(err)

	time1 := func(want int) time.Duration {
		start := time.Now()
		n, err := c.Work(ctx)
		d := time.Since(start)
		must(err)
		if n != want {
			panic(fmt.Sprintf("Work ran %d jobs, want %d", n, want))
		}
		return d
	}
	report := func(name string, ds []time.Duration) {
		slices.Sort(ds)
		fmt.Printf("%-40s median %8.2f ms  range %.2f to %.2f ms\n", name, ms(ds[len(ds)/2]), ms(ds[0]), ms(ds[len(ds)-1]))
	}

	var full []time.Duration
	for range *reps {
		full = append(full, time1(0))
	}
	report(fmt.Sprintf("every key at its limit (%d due)", *jobs), full)

	// A free key's job behind the whole backlog: the claim must reach it.
	var behind []time.Duration
	for range *reps {
		_, err := k.Enqueue(ctx, pool, struct{}{}, pgjobs.EnqueueOptions{ConcurrencyKey: "free", Priority: -1})
		must(err)
		behind = append(behind, time1(1))
		_, err = pool.Exec(ctx, `DELETE FROM "`+table+`" WHERE concurrency_key = 'free'`)
		must(err)
	}
	report("one free key behind them", behind)
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

func must(err error) {
	if err != nil {
		panic(err)
	}
}
