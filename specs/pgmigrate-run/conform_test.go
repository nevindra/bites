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

	"github.com/jackc/pgx/v5"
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

func conform(t *testing.T, f spectest.Folder, config string, rec *spectest.Recorder) {
	t.Helper()
	bin := spectest.Checker(t)
	cfg := f.ConfigNamed(t, config)
	trace := filepath.Join(t.TempDir(), "run.jsonl")
	if err := os.WriteFile(trace, []byte(rec.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "conform", "-hidden", "30", "-stutter", "-trace", trace, "-config", cfg.Path, f.Name+".tla")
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
	migrateThreeAtOnce(t, "MigrateRun.cfg", twoVersions, `SELECT count(*) FROM fx WHERE v = 2`)
}

// TestThreeInstancesMigratingAVersionOutsideATransactionAllSucceedAndConform is the same with
// version 2 marked NoTransaction, held to MigrateRunNoTx.cfg.
func TestThreeInstancesMigratingAVersionOutsideATransactionAllSucceedAndConform(t *testing.T) {
	migrateThreeAtOnce(t, "MigrateRunNoTx.cfg", migrate.Set{Name: "app", Migrations: []migrate.Migration{
		twoVersions.Migrations[0],
		{Version: 2, SQL: pgmigrate.NoTransaction + "\nCREATE INDEX CONCURRENTLY IF NOT EXISTS fx_v_idx ON fx (v)"},
	}}, `SELECT count(*) FROM pg_index WHERE indexrelid = to_regclass('fx_v_idx') AND indisvalid`)
}

// migrateThreeAtOnce runs set from three instances at once and checks the run against config.
// second counts what version 2 made, which is 1 when it was applied once.
func migrateThreeAtOnce(t *testing.T, config string, set migrate.Set, second string) {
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
					// A connection of its own, as Pool.Migrate opens: a version outside a
					// transaction needs one.
					conn, err := pgx.ConnectConfig(ctx, pool.ConnConfig())
					if err != nil {
						errs[idx] = err
						return
					}
					defer conn.Close(ctx)
					if d > 0 {
						time.Sleep(d)
					}
					errs[idx] = pgmigrate.Run(ctx, conn, set)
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
			for v, q := range []string{`SELECT count(*) FROM fx WHERE v = 1`, second} {
				var count int
				if err := pool.QueryRow(ctx, q).Scan(&count); err != nil {
					t.Fatal(err)
				}
				if count != 1 {
					t.Fatalf("version %d applied %d times, want 1", v+1, count)
				}
			}

			rec.Observe("", map[string]any{
				"recorded": 2,
				"pc":       map[string]any{"i1": "done", "i2": "done", "i3": "done"},
			})
			conform(t, f, config, &rec)
		})
	}
}
