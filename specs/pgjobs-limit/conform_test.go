// Package pgjobslimit checks modules/pg/jobs per-key concurrency limits against KeyLimit.tla
// (ADR 0095, ADR 0096).
package pgjobslimit

import (
	"context"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/pg/jobs"
	"github.com/nevindra/bites/modules/pg/pgtest"
	"github.com/nevindra/bites/specs/spectest"
)

var (
	jobNames = []string{"j1", "j2", "j3"}
	seq      atomic.Int32
)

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
		t.Skip("BITES_PG_URL names no Postgres, so pg/jobs conformance to KeyLimit.tla is not checked")
	}
	return u
}

func conform(t *testing.T, f spectest.Folder, rec *spectest.Recorder) {
	t.Helper()
	bin := spectest.Checker(t)
	cfg := f.ConfigNamed(t, "KeyLimit.cfg")
	trace := filepath.Join(t.TempDir(), "run.jsonl")
	if err := os.WriteFile(trace, []byte(rec.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "conform", "-hidden", "12", "-stutter", "-trace", trace, "-config", cfg.Path, f.Name+".tla")
	cmd.Dir = f.Dir
	if outp, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the recorded run is not a behaviour of %s under %s (%v):\n%s\nthe run:\n%s", f.Name, cfg.Base(), err, outp, rec)
	}
}

// TestConcurrentClaimsNeverExceedKeyLimitAndConformToKeyLimit drives two concurrent claimers
// against three jobs sharing one LimitKey with MaxRunningPerKey = 1, asserting AtMostLimitRunning
// on every step and checking every recorded run against KeyLimit.cfg via tlz conform.
func TestConcurrentClaimsNeverExceedKeyLimitAndConformToKeyLimit(t *testing.T) {
	f := folder(t)
	spectest.Checker(t)
	pgURL(t)

	for seed := uint64(1); seed <= 6; seed++ {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			rnd := rand.New(rand.NewPCG(seed, 95))
			pool := pgtest.Open(t)
			table := fmt.Sprintf("t_limit_%d_%d", os.Getpid(), seq.Add(1))
			clk := bitetest.NewClock()
			ctx, cancel := context.WithCancel(context.Background())

			var (
				runningNow atomic.Int32
				maxRunning atomic.Int32
				mu         sync.Mutex
				release    = map[uuid.UUID]chan struct{}{}
				startedCh  = make(chan uuid.UUID, len(jobNames))
				wg         sync.WaitGroup
			)

			handle := func(hctx context.Context, job jobs.Job[struct{}]) error {
				cur := runningNow.Add(1)
				for {
					prev := maxRunning.Load()
					if cur <= prev || maxRunning.CompareAndSwap(prev, cur) {
						break
					}
				}
				ch := make(chan struct{})
				mu.Lock()
				release[job.ID] = ch
				mu.Unlock()
				startedCh <- job.ID
				select {
				case <-ch:
				case <-hctx.Done():
				}
				runningNow.Add(-1)
				return nil
			}

			opts := jobs.Options{Table: table, Clock: clk, Log: slog.New(slog.DiscardHandler)}
			c1 := jobs.NewWith(pool, opts)
			c2 := jobs.NewWith(pool, opts)
			pgtest.Migrate(t, pool, c1.Migrations())
			k1 := c1.Kind("upload", handle, jobs.KindOptions{MaxRunningPerKey: 1})
			c2.Kind("upload", handle, jobs.KindOptions{MaxRunningPerKey: 1})

			ids := map[string]uuid.UUID{}
			for _, j := range jobNames {
				e, err := k1.Enqueue(ctx, pool, struct{}{}, jobs.EnqueueOptions{LimitKey: "alice"})
				if err != nil {
					t.Fatal(err)
				}
				ids[j] = e.ID
				clk.Advance(time.Millisecond)
			}

			t.Cleanup(func() {
				cancel()
				mu.Lock()
				for _, ch := range release {
					select {
					case <-ch:
					default:
						close(ch)
					}
				}
				mu.Unlock()
				wg.Wait()
			})

			readStatus := func() map[string]any {
				st := map[string]any{}
				runCount := 0
				for _, j := range jobNames {
					rec, err := c1.Get(context.Background(), ids[j])
					if err != nil {
						t.Fatal(err)
					}
					switch rec.State {
					case jobs.StateAvailable:
						st[j] = "available"
					case jobs.StateRunning:
						st[j] = "running"
						runCount++
					default:
						st[j] = "done"
					}
				}
				if runCount > 1 {
					t.Fatalf("AtMostLimitRunning violated: %d running (%v)", runCount, st)
				}
				return st
			}

			var rec spectest.Recorder
			rec.Observe("", map[string]any{"status": readStatus()})

			// Drive all 3 jobs to completion while both c1 and c2 race to claim on every round.
			for round := range len(jobNames) {
				startClaim := func(q *jobs.Queue) {
					wg.Add(1)
					go func() {
						defer wg.Done()
						_, _ = q.Work(ctx)
					}()
				}
				if rnd.IntN(2) == 0 {
					startClaim(c1)
					startClaim(c2)
				} else {
					startClaim(c2)
					startClaim(c1)
				}

				// Exactly one job must start running; a second must never start while it runs.
				var claimedID uuid.UUID
				select {
				case claimedID = <-startedCh:
				case <-time.After(5 * time.Second):
					t.Fatalf("round %d: no claimer took a job", round)
				}
				select {
				case extra := <-startedCh:
					t.Fatalf("round %d: AtMostLimitRunning violated: second job %s started while %s was running", round, extra, claimedID)
				case <-time.After(25 * time.Millisecond):
				}
				rec.Observe("", map[string]any{"status": readStatus()})

				// Finish the running job and wait until the database records it done.
				mu.Lock()
				close(release[claimedID])
				mu.Unlock()
				deadline := time.Now().Add(5 * time.Second)
				for {
					r, err := c1.Get(context.Background(), claimedID)
					if err != nil {
						t.Fatal(err)
					}
					if r.State != jobs.StateRunning {
						break
					}
					if time.Now().After(deadline) {
						t.Fatalf("round %d: job %s did not finish", round, claimedID)
					}
					time.Sleep(5 * time.Millisecond)
				}
				rec.Observe("", map[string]any{"status": readStatus()})
			}

			wg.Wait()

			if got := maxRunning.Load(); got > 1 {
				t.Fatalf("max concurrent running jobs = %d, want <= 1", got)
			}
			conform(t, f, &rec)
		})
	}
}
