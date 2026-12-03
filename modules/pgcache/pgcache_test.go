package pgcache_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nevindra/bites/modules/cache"
	"github.com/nevindra/bites/modules/cache/cachetest"
	"github.com/nevindra/bites/modules/pgcache"
)

// pgDB has the four methods of modules/pg's DB (which this module does not import), so what
// satisfies it, such as the transaction of pgtest.Begin, is accepted as the DB of an Options.
type pgDB interface {
	Begin(ctx context.Context) (pgx.Tx, error)
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

var (
	_ pgcache.DB = (*pgxpool.Pool)(nil)
	_ pgcache.DB = pgx.Tx(nil)
	_ pgcache.DB = pgDB(nil)
)

var ctx = context.Background()

// pgURL is the Postgres the integration tests use. They are skipped without it, with a message
// naming the variable.
func pgURL(t *testing.T) string {
	t.Helper()
	u := os.Getenv("BITES_PG_URL")
	if u == "" {
		t.Skip("BITES_PG_URL names no Postgres, so this test that needs one is skipped; for example BITES_PG_URL=postgres://postgres:pg@127.0.0.1:55433/postgres")
	}
	return u
}

var tableSeq atomic.Int32

// newStore returns a Store on a table of its own to the test, created now and dropped at the end.
func newStore(t *testing.T, o pgcache.Options) (*pgcache.Store, *pgxpool.Pool, string) {
	t.Helper()
	pool, err := pgxpool.New(ctx, pgURL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	o.DB = pool
	o.Table = fmt.Sprintf("t_cache_%d_%d", os.Getpid(), tableSeq.Add(1))
	if o.Log == nil {
		o.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	st := pgcache.New(o)
	if err := pgcache.ApplyForTest(ctx, pool, st.Migrations()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pgcache.DropForTest(pool, o.Table) })
	return st, pool, o.Table
}

func rows(t *testing.T, pool *pgxpool.Pool, table string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM "`+table+`"`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestTheStoreKeepsTheContractOfEveryCacheStore(t *testing.T) {
	cachetest.TestStore(t, func(t *testing.T) cache.Store {
		st, _, _ := newStore(t, pgcache.Options{})
		return st
	})
}

func TestNewRefusesWhatCannotWork(t *testing.T) {
	check := func(want string, o pgcache.Options) {
		t.Helper()
		defer func() {
			msg := fmt.Sprint(recover())
			if !strings.Contains(msg, want) || !strings.Contains(msg, "registered at pgcache_test.go:") {
				t.Errorf("panic = %q; want it to contain %q and the line", msg, want)
			}
		}()
		pgcache.New(o)
	}
	check("pgcache.New: DB is nil: give the application's *pgxpool.Pool", pgcache.Options{})
	pool, _ := pgxpool.New(ctx, "postgres://u@127.0.0.1:1/x") // lazy: connects nothing
	defer pool.Close()
	check(`Table "a-b" is not a plain identifier: give letters, digits and underscores, not starting with a digit, at most 50 bytes, or leave it empty for "bites_cache"`, pgcache.Options{DB: pool, Table: "a-b"})
	check("SweepEvery is -1s, which is not a time", pgcache.Options{DB: pool, SweepEvery: -time.Second})
}

func TestTheSweepDeletesExpiredRowsOnTheAppClockAndTheServiceStartsOnce(t *testing.T) {
	st, pool, table := newStore(t, pgcache.Options{SweepEvery: 20 * time.Millisecond})
	c, clk := cachetest.Context(t)
	st.Set(c, "old", []byte("v"), time.Second)
	st.Set(c, "fresh", []byte("v"), time.Hour)
	clk.Advance(time.Minute)
	if n, err := st.Sweep(c); err != nil || n != 1 {
		t.Fatalf("Sweep = (%d, %v); want 1 expired row deleted", n, err)
	}
	if got := rows(t, pool, table); got != 1 {
		t.Fatalf("%d rows after the sweep; want the one that has not ended", got)
	}
	svc := st.Service()
	if err := svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := svc.Start(ctx); err == nil || !strings.Contains(err.Error(), "one Service per Store") {
		t.Fatalf("a second Start = %v", err)
	}
	if err := svc.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if err := svc.Stop(ctx); err != nil {
		t.Fatalf("a second Stop: %v", err)
	}
}

func TestTheServiceRefusesToStartOnATableBehindItsMigrations(t *testing.T) {
	pool, err := pgxpool.New(ctx, pgURL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	st := pgcache.New(pgcache.Options{DB: pool, Table: fmt.Sprintf("t_behind_%d", os.Getpid())})
	err = st.Service().Start(ctx)
	if err == nil {
		t.Fatal("the Service started on a database without its table")
	}
	for _, want := range []string{`set "pgcache/t_behind_`, "at version 0", "needs version 1", "pgmigrate.Run"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal %q does not say %q", err, want)
		}
	}
}

func TestTwoStoresOnOneTableShareTheirEntriesAndNeverBothTakeALock(t *testing.T) {
	a, _, table := newStore(t, pgcache.Options{})
	other, err := pgxpool.New(ctx, pgURL(t)) // a second instance has a pool of its own
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	b := pgcache.New(pgcache.Options{DB: other, Table: table})
	c, _ := cachetest.Context(t)
	ca, cb := cache.New(cache.Options{Store: a}), cache.New(cache.Options{Store: b})
	for round := range 40 {
		key := fmt.Sprintf("job%d", round)
		la, ea := ca.Lock(c, key, time.Minute, 0)
		lb, eb := cb.Lock(c, key, time.Minute, 0)
		if (ea == nil) == (eb == nil) {
			t.Fatalf("round %d: instance a got the lock = %v, instance b = %v; want exactly one", round, ea == nil, eb == nil)
		}
		if la != nil {
			la.Release(c)
		}
		if lb != nil {
			lb.Release(c)
		}
	}
	cache.Set(c, ca, "shared", 7, time.Minute)
	if v, ok, err := cache.Get[int](c, cb, "shared"); err != nil || !ok || v != 7 {
		t.Fatalf("the other instance read (%d, %v, %v)", v, ok, err)
	}
}

func BenchmarkGet(b *testing.B) {
	u := os.Getenv("BITES_PG_URL")
	if u == "" {
		b.Skip("BITES_PG_URL names no Postgres")
	}
	pool, err := pgxpool.New(ctx, u)
	if err != nil {
		b.Fatal(err)
	}
	defer pool.Close()
	table := fmt.Sprintf("t_cache_bench_%d", os.Getpid())
	st := pgcache.New(pgcache.Options{DB: pool, Table: table})
	if err := pgcache.ApplyForTest(ctx, pool, st.Migrations()); err != nil {
		b.Fatal(err)
	}
	defer pgcache.DropForTest(pool, table)
	st.Set(ctx, "k", []byte(`{"id":1}`), time.Hour)
	b.ReportAllocs()
	for b.Loop() {
		st.Get(ctx, "k")
	}
}

func TestTheStoreHoldsTheLockSpec(t *testing.T) {
	cachetest.TestLock(t, func(t *testing.T) cache.Store {
		st, _, _ := newStore(t, pgcache.Options{})
		return st
	})
}

func TestTheServiceIsNamedByItsTableSoTwoTablesRegisterAndTwoStoresOfOneTableShareAName(t *testing.T) {
	pool, err := pgxpool.New(ctx, "postgres://u@127.0.0.1:1/none")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if got := pgcache.New(pgcache.Options{DB: pool}).Service().Name; got != "pgcache/"+pgcache.DefaultTable {
		t.Fatalf("the default table's Service is named %q", got)
	}
	a := pgcache.New(pgcache.Options{DB: pool, Table: "t_a"}).Service().Name
	b := pgcache.New(pgcache.Options{DB: pool, Table: "t_b"}).Service().Name
	if a != "pgcache/t_a" || b != "pgcache/t_b" {
		t.Fatalf("Services are named %q and %q, want pgcache/t_a and pgcache/t_b", a, b)
	}
}
