// Package pgjobspauseof checks modules/pg/jobs Queue.PauseOf against PauseOf.tla (ADR 0095, ADR 0096).
package pgjobspauseof

import (
	"context"
	"fmt"
	"log/slog"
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
		t.Skip("BITES_PG_URL names no Postgres, so pg/jobs conformance to PauseOf.tla is not checked")
	}
	return u
}

func conform(t *testing.T, f spectest.Folder, rec *spectest.Recorder) {
	t.Helper()
	bin := spectest.Checker(t)
	cfg := f.ConfigNamed(t, "PauseOf.cfg")
	trace := filepath.Join(t.TempDir(), "run.jsonl")
	if err := os.WriteFile(trace, []byte(rec.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "conform", "-hidden", "10", "-stutter", "-trace", trace, "-config", cfg.Path, f.Name+".tla")
	cmd.Dir = f.Dir
	if outp, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the recorded run is not a behaviour of %s under %s (%v):\n%s\nthe run:\n%s", f.Name, cfg.Base(), err, outp, rec)
	}
}

func readRow(t *testing.T, pool *pg.Pool, table string) (rowExists, paused bool, reason string) {
	t.Helper()
	var pausedAt *time.Time
	var r *string
	err := pool.QueryRow(context.Background(), `SELECT paused_at, reason FROM "`+table+`_queues" WHERE queue = $1`, queue).Scan(&pausedAt, &r)
	if err == pgx.ErrNoRows {
		return false, false, "none"
	}
	if err != nil {
		t.Fatal(err)
	}
	if pausedAt == nil || r == nil {
		return true, false, "none"
	}
	return true, true, *r
}

// TestPauseOfInTransactionBesideOperatorPauseFromEveryStartState tests all four initial queue
// states of PauseOf.tla (no row, unpaused row, auto-paused row, operator-paused row) with both
// interleavings (probe-first and operator-first), verifying NoDecisionOnAStaleRead and
// OperatorPauseHolds with tlz conform.
func TestPauseOfInTransactionBesideOperatorPauseFromEveryStartState(t *testing.T) {
	f := folder(t)
	spectest.Checker(t)
	pgURL(t)

	starts := []struct {
		name      string
		rowExists bool
		paused    bool
		reason    string
	}{
		{"no_row", false, false, "none"},
		{"unpaused", true, false, "none"},
		{"paused_auto", true, true, "auto"},
		{"paused_op", true, true, "op"},
	}

	for _, st := range starts {
		for _, probeFirst := range []bool{true, false} {
			order := "op_first"
			if probeFirst {
				order = "probe_first"
			}
			t.Run(st.name+"/"+order, func(t *testing.T) {
				pool := pgtest.Open(t)
				table := fmt.Sprintf("t_pauseof_%d_%d", os.Getpid(), seq.Add(1))
				q := jobs.NewWith(pool, jobs.Options{Table: table, Clock: bitetest.NewClock(), Log: slog.New(slog.DiscardHandler)})
				pgtest.Migrate(t, pool, q.Migrations())
				ctx := context.Background()

				// Prepare the initial queue row state.
				if st.rowExists {
					if st.paused {
						if _, err := q.Pause(ctx, pool, queue, st.reason); err != nil {
							t.Fatal(err)
						}
					} else {
						if _, err := q.Pause(ctx, pool, queue, "auto"); err != nil {
							t.Fatal(err)
						}
						if err := q.Resume(ctx, pool, queue); err != nil {
							t.Fatal(err)
						}
					}
				}

				var rec spectest.Recorder
				obs := func(probe, op string) {
					re, p, r := readRow(t, pool, table)
					rec.Observe("", map[string]any{
						"rowExists": re,
						"paused":    p,
						"reason":    r,
						"probe":     probe,
						"op":        op,
						"stale":     false,
					})
				}
				obs("idle", "idle")

				if probeFirst {
					// Probe opens tx, calls PauseOf (locks/creates row), holding off operator Pause.
					tx, err := pool.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer tx.Rollback(ctx)
					p, paused, err := q.PauseOf(ctx, tx, queue)
					if err != nil {
						t.Fatal(err)
					}
					obs("read", "idle")

					// Launch operator Pause concurrently; it must block until probe commits.
					opDone := make(chan error, 1)
					go func() {
						_, err := q.Pause(ctx, pool, queue, "op")
						opDone <- err
					}()
					select {
					case err := <-opDone:
						t.Fatalf("operator Pause returned (%v) while probe held PauseOf lock", err)
					case <-time.After(50 * time.Millisecond):
					}

					// Probe acts on what PauseOf read and commits.
					switch {
					case paused && p.Reason == "auto":
						if err := q.Resume(ctx, tx, queue); err != nil {
							t.Fatal(err)
						}
					case !paused:
						if _, err := q.Pause(ctx, tx, queue, "auto"); err != nil {
							t.Fatal(err)
						}
					}
					if err := tx.Commit(ctx); err != nil {
						t.Fatal(err)
					}
					if err := <-opDone; err != nil {
						t.Fatalf("operator Pause: %v", err)
					}
					obs("done", "done")
				} else {
					// Operator Pause runs in a tx first, holding off probe's PauseOf until commit.
					opTx, err := pool.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer opTx.Rollback(ctx)
					if _, err := q.Pause(ctx, opTx, queue, "op"); err != nil {
						t.Fatal(err)
					}
					obs("idle", "holding")

					probeDone := make(chan error, 1)
					go func() {
						tx, err := pool.Begin(ctx)
						if err != nil {
							probeDone <- err
							return
						}
						defer tx.Rollback(ctx)
						p, paused, err := q.PauseOf(ctx, tx, queue)
						if err != nil {
							probeDone <- err
							return
						}
						switch {
						case paused && p.Reason == "auto":
							if err := q.Resume(ctx, tx, queue); err != nil {
								probeDone <- err
								return
							}
						case !paused:
							if _, err := q.Pause(ctx, tx, queue, "auto"); err != nil {
								probeDone <- err
								return
							}
						}
						probeDone <- tx.Commit(ctx)
					}()
					time.Sleep(40 * time.Millisecond)

					if err := opTx.Commit(ctx); err != nil {
						t.Fatal(err)
					}
					if err := <-probeDone; err != nil {
						t.Fatalf("probe tx: %v", err)
					}
					obs("done", "done")
				}

				re, paused, reason := readRow(t, pool, table)
				if !re || !paused || reason != "op" {
					t.Fatalf("after both committed: rowExists=%v paused=%v reason=%q; want true, true, \"op\"", re, paused, reason)
				}
				conform(t, f, &rec)
			})
		}
	}
}
