// Package pgjobspause checks modules/pg/jobs Queue.Pause against QueuePause.tla (ADR 0095, ADR 0096).
package pgjobspause

import (
	"context"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pg/jobs"
	"github.com/nevindra/bites/modules/pg/pgtest"
	"github.com/nevindra/bites/specs/spectest"
)

const queue = jobs.DefaultQueue

var seq atomic.Int32

func folder(t *testing.T) spectest.Folder {
	_, file, _, _ := runtime.Caller(0)
	f, err := spectest.Load(filepath.Dir(file))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func pgURL(t *testing.T) string {
	u := os.Getenv("BITES_PG_URL")
	if u == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("CI is set, so a missing service is a failure and not a skip: BITES_PG_URL names no Postgres")
		}
		t.Skip("BITES_PG_URL names no Postgres, so pg/jobs conformance to QueuePause.tla is not checked")
	}
	return u
}

func conform(t *testing.T, f spectest.Folder, rec *spectest.Recorder) {
	t.Helper()
	bin := spectest.Checker(t)
	cfg := f.ConfigNamed(t, "QueuePause.cfg")
	trace := filepath.Join(t.TempDir(), "run.jsonl")
	if err := os.WriteFile(trace, []byte(rec.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "conform", "-hidden", "14", "-stutter", "-trace", trace, "-config", cfg.Path, f.Name+".tla")
	cmd.Dir = f.Dir
	if outp, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the recorded run is not a behaviour of %s under %s (%v):\n%s\nthe run:\n%s", f.Name, cfg.Base(), err, outp, rec)
	}
}

type rig struct {
	t     *testing.T
	pool  *pg.Pool
	table string
	admin *jobs.Queue
	kind  *jobs.Kind[struct{}]
	c1    *jobs.Queue
	c2    *jobs.Queue
	rec   spectest.Recorder
}

func newRig(t *testing.T) *rig {
	pgURL(t)
	pool := pgtest.Open(t)
	table := fmt.Sprintf("t_pause_%d_%d", os.Getpid(), seq.Add(1))
	clk := bitetest.NewClock()
	opts := jobs.Options{Table: table, Clock: clk, Log: slog.New(slog.DiscardHandler)}
	r := &rig{
		t:     t,
		pool:  pool,
		table: table,
		admin: jobs.NewWith(pool, opts),
		c1:    jobs.NewWith(pool, opts),
		c2:    jobs.NewWith(pool, opts),
	}
	pgtest.Migrate(t, pool, r.admin.Migrations())
	noop := func(context.Context, jobs.Job[struct{}]) error { return nil }
	r.kind = r.admin.Kind("work", noop)
	r.c1.Kind("work", noop)
	r.c2.Kind("work", noop)
	r.observe(map[string]any{"pause": "idle", "late": false})
	return r
}

func (r *rig) enqueue() {
	if _, err := r.kind.Enqueue(context.Background(), r.pool, struct{}{}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) readDB() (rowExists, paused bool) {
	var pausedAt *time.Time
	err := r.pool.QueryRow(context.Background(), `SELECT paused_at FROM "`+r.table+`_queues" WHERE queue = $1`, queue).Scan(&pausedAt)
	if err == pgx.ErrNoRows {
		return false, false
	}
	if err != nil {
		r.t.Fatal(err)
	}
	return true, pausedAt != nil
}

func (r *rig) observe(extra map[string]any) {
	rowExists, paused := r.readDB()
	m := map[string]any{"rowExists": rowExists, "paused": paused}
	for k, v := range extra {
		m[k] = v
	}
	r.rec.Observe("", m)
}

// TestPauseInFlightBlocksConcurrentClaimAndCommitsNoLateJob covers both ClaimLocksQueue (existing
// row) and EnsureRows (no row yet): an in-flight Pause tx holds the queue row so a concurrent
// claim waits for its Commit and claims zero jobs.
func TestPauseInFlightBlocksConcurrentClaimAndCommitsNoLateJob(t *testing.T) {
	f := folder(t)
	spectest.Checker(t)
	for _, preEnsure := range []bool{false, true} {
		name := "no_row_yet"
		if preEnsure {
			name = "row_exists"
		}
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			ctx := context.Background()
			if preEnsure {
				// Let c1 claim one job so the queue row exists (EnsureRows) before Pause begins.
				r.enqueue()
				if n, err := r.c1.Work(ctx); err != nil || n != 1 {
					t.Fatalf("warmup Work = (%d, %v), want (1, nil)", n, err)
				}
				r.observe(map[string]any{"pause": "idle", "late": false})
			}
			r.enqueue()

			// Start an uncommitted Pause transaction holding the queue row.
			tx, err := r.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if _, err := r.admin.Pause(ctx, tx, queue, "op"); err != nil {
				t.Fatal(err)
			}
			r.observe(map[string]any{"pause": "holding", "late": false})

			// Concurrent claim by c2 must block on the Pause transaction's lock.
			claimDone := make(chan int, 1)
			claimErr := make(chan error, 1)
			go func() {
				n, err := r.c2.Work(ctx)
				claimErr <- err
				claimDone <- n
			}()
			select {
			case n := <-claimDone:
				t.Fatalf("claim returned %d while Pause transaction was uncommitted", n)
			case <-time.After(60 * time.Millisecond):
			}

			// Commit the Pause; c2 must unblock and claim zero jobs (NoClaimAfterPause).
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			r.observe(map[string]any{"pause": "committed", "late": false})

			if err := <-claimErr; err != nil {
				t.Fatalf("c2.Work: %v", err)
			}
			if n := <-claimDone; n != 0 {
				t.Fatalf("c2 claimed %d job(s) after Pause committed; want 0", n)
			}
			r.observe(map[string]any{"pause": "committed", "late": false})
			conform(t, f, &r.rec)
		})
	}
}

// TestRolledBackPauseAllowsWaitingClaimAndSeededOrders checks rollback and seeded interleavings.
func TestRolledBackPauseAllowsWaitingClaimAndSeededOrders(t *testing.T) {
	f := folder(t)
	spectest.Checker(t)
	for seed := uint64(1); seed <= 6; seed++ {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			rnd := rand.New(rand.NewPCG(seed, 95))
			r := newRig(t)
			ctx := context.Background()

			// Optionally let c1 claim before Pause begins.
			if rnd.IntN(2) == 0 {
				r.enqueue()
				if _, err := r.c1.Work(ctx); err != nil {
					t.Fatal(err)
				}
				r.observe(map[string]any{"pause": "idle", "late": false})
			}
			r.enqueue()

			tx, err := r.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.admin.Pause(ctx, tx, queue, "op"); err != nil {
				tx.Rollback(ctx)
				t.Fatal(err)
			}
			r.observe(map[string]any{"pause": "holding", "late": false})

			claimDone := make(chan int, 1)
			go func() {
				n, _ := r.c2.Work(ctx)
				claimDone <- n
			}()
			time.Sleep(30 * time.Millisecond)

			commit := rnd.IntN(2) == 0
			if commit {
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				n := <-claimDone
				if n != 0 {
					t.Fatalf("claimed %d after Pause commit", n)
				}
				r.observe(map[string]any{"pause": "committed", "late": false})
			} else {
				if err := tx.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				n := <-claimDone
				if n != 1 {
					t.Fatalf("claimed %d after Pause rollback, want 1", n)
				}
				r.observe(map[string]any{"pause": "rolledback", "late": false})
			}
			conform(t, f, &r.rec)
		})
	}
}
