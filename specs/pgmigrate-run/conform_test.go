// Package pgmigraterun checks modules/pg/migrate.Run against MigrateRun.tla (ADR 0098, ADR 0096).
package pgmigraterun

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
	"testing"
	"time"

	"github.com/nevindra/bites/migrate"
	"github.com/nevindra/bites/modules/pg"
	pgmigrate "github.com/nevindra/bites/modules/pg/migrate"
	"github.com/nevindra/bites/modules/pg/pgtest"
	"github.com/nevindra/bites/specs/spectest"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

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
		t.Skip("BITES_PG_URL names no Postgres, so pg/migrate conformance to MigrateRun.tla is not checked")
	}
	return u
}

func conform(t *testing.T, f spectest.Folder, rec *spectest.Recorder) {
	t.Helper()
	bin := spectest.Checker(t)
	cfg := f.ConfigNamed(t, "MigrateRun.cfg")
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

var twoVersions = migrate.Set{
	Name: "app",
	Migrations: []migrate.Migration{
		{Version: 1, SQL: `CREATE TABLE fx (v INTEGER NOT NULL); INSERT INTO fx VALUES (1)`},
		{Version: 2, SQL: `INSERT INTO fx VALUES (2)`},
	},
}

func recordedVersion(t *testing.T, pool *pg.Pool) int {
	t.Helper()
	var exists bool
	if err := pool.QueryRow(context.Background(), `SELECT to_regclass($1) IS NOT NULL`, migrate.Table).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if !exists {
		return 0
	}
	var v int
	if err := pool.QueryRow(context.Background(), `SELECT coalesce(max(version), 0) FROM `+migrate.Table+` WHERE set_name = 'app'`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// TestThreeInstancesMigratingConcurrentlyAllSucceedAndConform runs three concurrent pg/migrate.Run
// callers against a fresh Postgres schema across seeded start orders, checking NoRunFails,
// single application of each version, and conformance to MigrateRun.cfg via tlz conform.
func TestThreeInstancesMigratingConcurrentlyAllSucceedAndConform(t *testing.T) {
	f := folder(t)
	spectest.Checker(t)
	pgURL(t)

	names := []string{"i1", "i2", "i3"}
	for seed := uint64(1); seed <= 6; seed++ {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			rnd := rand.New(rand.NewPCG(seed, 98))
			pool := pgtest.Open(t)
			ctx := context.Background()

			var rec spectest.Recorder
			rec.Observe("", map[string]any{
				"recorded": 0,
				"pc":       map[string]any{"i1": "begin", "i2": "begin", "i3": "begin"},
			})

			var (
				wg   sync.WaitGroup
				errs [3]error
			)
			start := make(chan struct{})
			for i := range 3 {
				delay := time.Duration(rnd.IntN(4)) * time.Millisecond
				wg.Add(1)
				go func(idx int, d time.Duration) {
					defer wg.Done()
					<-start
					if d > 0 {
						time.Sleep(d)
					}
					errs[idx] = pgmigrate.Run(ctx, pool, twoVersions)
				}(i, delay)
			}
			close(start)
			wg.Wait()

			for i, err := range errs {
				if err != nil {
					t.Fatalf("instance %s: pgmigrate.Run failed: %v", names[i], err)
				}
			}

			gotRec := recordedVersion(t, pool)
			if gotRec != 2 {
				t.Fatalf("recorded version = %d, want 2", gotRec)
			}
			for v := 1; v <= 2; v++ {
				var count int
				if err := pool.QueryRow(ctx, `SELECT count(*) FROM fx WHERE v = $1`, v).Scan(&count); err != nil {
					t.Fatal(err)
				}
				if count != 1 {
					t.Fatalf("version %d applied %d times, want 1", v, count)
				}
			}

			rec.Observe("", map[string]any{
				"recorded": 2,
				"pc":       map[string]any{"i1": "done", "i2": "done", "i3": "done"},
			})
			conform(t, f, &rec)
		})
	}
}
