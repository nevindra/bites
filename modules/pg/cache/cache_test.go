package cache_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/cache"
	"github.com/nevindra/bites/cache/cachetest"
	"github.com/nevindra/bites/modules/pg"
	pgcache "github.com/nevindra/bites/modules/pg/cache"
	"github.com/nevindra/bites/modules/pg/pgtest"
)

var ctx = context.Background()

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

// newStore returns a Store on a schema of its own to the test, with its table made.
func newStore(t *testing.T, o pgcache.Options) (*pgcache.Store, *pg.Pool) {
	t.Helper()
	pool := pgtest.Open(t)
	if o.Log == nil {
		o.Log = quiet
	}
	st := pgcache.NewWith(pool, o)
	pgtest.Migrate(t, pool, st.Migrations())
	return st, pool
}

func rows(t *testing.T, pool *pg.Pool, table string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM "`+table+`"`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestTheStoreKeepsTheContractOfEveryCacheStore(t *testing.T) {
	cachetest.TestStore(t, func(t *testing.T) cache.Store {
		st, _ := newStore(t, pgcache.Options{})
		return st
	})
}

func TestNewRefusesWhatCannotWork(t *testing.T) {
	check := func(want string, f func()) {
		t.Helper()
		defer func() {
			msg := fmt.Sprint(recover())
			if !strings.Contains(msg, want) || !strings.Contains(msg, "registered at cache_test.go:") {
				t.Errorf("panic = %q; want it to contain %q and the line", msg, want)
			}
		}()
		f()
	}
	check("pg/cache.New: db is nil: give the application's pool", func() { pgcache.New(nil) })
	var typedNil *pg.Pool
	check("pg/cache.New: db is nil", func() { pgcache.New(typedNil) })
	pool := pg.Open(bites.NewSecret("postgres://u@127.0.0.1:1/x"), pg.Options{}) // lazy: connects nothing
	defer pool.Close()
	check(`Table "a-b" is not a plain identifier: give letters, digits and underscores, not starting with a digit, at most 50 bytes, or leave it empty for "bites_cache"`, func() { pgcache.NewWith(pool, pgcache.Options{Table: "a-b"}) })
	check("SweepEvery is -1s, which is not a time", func() { pgcache.NewWith(pool, pgcache.Options{SweepEvery: -time.Second}) })
}

func TestTheSweepDeletesExpiredRowsOnTheAppClock(t *testing.T) {
	st, pool := newStore(t, pgcache.Options{})
	c, clk := cachetest.Context(t)
	st.Set(c, "old", []byte("v"), time.Second)
	st.Set(c, "fresh", []byte("v"), time.Hour)
	clk.Advance(time.Minute)
	if n, err := st.Sweep(c); err != nil || n != 1 {
		t.Fatalf("Sweep = (%d, %v); want 1 expired row deleted", n, err)
	}
	if got := rows(t, pool, pgcache.DefaultTable); got != 1 {
		t.Fatalf("%d rows after the sweep; want the one that has not ended", got)
	}
}

func TestRunSweepsEverySweepEveryOnTheAppClockUntilItsContextEndsAndRefusesASecondRun(t *testing.T) {
	st, pool := newStore(t, pgcache.Options{SweepEvery: time.Minute})
	c, clk := cachetest.Context(t)
	st.Set(c, "old", []byte("v"), time.Second)
	st.Set(c, "fresh", []byte("v"), 24*time.Hour)
	run, cancel := context.WithCancel(c)
	done := make(chan error, 1)
	go func() { done <- st.Run(run) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		clk.Advance(time.Minute)
		if rows(t, pool, pgcache.DefaultTable) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Run did not delete the expired row after SweepEvery passed on the app's clock")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := st.Run(c); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("a second Run = %v; want it refused, saying the Store is already running", err)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run after its ctx ended = %v; want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after its ctx ended")
	}
}

func TestCheckRefusesATableBehindItsMigrationsAndSaysToGiveTheStoreToManage(t *testing.T) {
	pool := pgtest.Open(t)
	st := pgcache.NewWith(pool, pgcache.Options{Table: fmt.Sprintf("t_behind_%d", os.Getpid())})
	err := st.Check(ctx)
	if err == nil {
		t.Fatal("Check passed on a database without its table")
	}
	for _, want := range []string{`set "pgcache/t_behind_`, "are at version 0", "needs version 1", "give the set to app.Manage beside the database pool"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal %q does not say %q", err, want)
		}
	}
}

func TestCheckPassesOnATableMigratedToItsVersion(t *testing.T) {
	st, _ := newStore(t, pgcache.Options{})
	if err := st.Check(ctx); err != nil {
		t.Fatalf("Check after the migration = %v", err)
	}
}

func TestTwoStoresOnOneTableShareTheirEntriesAndNeverBothTakeALock(t *testing.T) {
	a, pool := newStore(t, pgcache.Options{})
	b := pgcache.NewWith(pool, pgcache.Options{Log: quiet})
	c, _ := cachetest.Context(t)
	ca, cb := cache.New(cache.Options{Store: a}), cache.New(cache.Options{Store: b})
	for round := range 40 {
		key := fmt.Sprintf("job%d", round)
		la, ea := ca.TryLock(c, key, time.Minute)
		lb, eb := cb.TryLock(c, key, time.Minute)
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
	ca.Set(c, "shared", 7, time.Minute)
	if v, ok, err := cb.Get[int](c, "shared"); err != nil || !ok || v != 7 {
		t.Fatalf("the other instance read (%d, %v, %v)", v, ok, err)
	}
}

func BenchmarkGet(b *testing.B) {
	st, _ := func() (*pgcache.Store, *pg.Pool) {
		pool := pgtest.Open(b)
		st := pgcache.New(pool)
		pgtest.Migrate(b, pool, st.Migrations())
		return st, pool
	}()
	st.Set(ctx, "k", []byte(`{"id":1}`), time.Hour)
	b.ReportAllocs()
	for b.Loop() {
		st.Get(ctx, "k")
	}
}

func TestTheStoreHoldsTheLockSpec(t *testing.T) {
	cachetest.TestLock(t, func(t *testing.T) cache.Store {
		st, _ := newStore(t, pgcache.Options{})
		return st
	})
}

func TestTheStoreIsNamedByItsTableSoTwoTablesAreTwoComponents(t *testing.T) {
	pool := pg.Open(bites.NewSecret("postgres://u@127.0.0.1:1/none"), pg.Options{})
	defer pool.Close()
	if got := pgcache.New(pool).ComponentName(); got != "pgcache/"+pgcache.DefaultTable {
		t.Fatalf("the default table's Store is named %q", got)
	}
	a := pgcache.NewWith(pool, pgcache.Options{Table: "t_a"}).ComponentName()
	b := pgcache.NewWith(pool, pgcache.Options{Table: "t_b"}).ComponentName()
	if a != "pgcache/t_a" || b != "pgcache/t_b" {
		t.Fatalf("Stores are named %q and %q, want pgcache/t_a and pgcache/t_b", a, b)
	}
}

func TestAStoreNeverGivenToManageFailsItsFirstUseSayingToGiveItToManage(t *testing.T) {
	pool := pgtest.Open(t)
	st := pgcache.New(pool) // no pgtest.Migrate: nothing made the table
	_, _, err := st.Get(ctx, "k")
	if err == nil || !strings.Contains(err.Error(), "pg/cache: get:") || !strings.Contains(err.Error(), "give the Store to app.Manage beside the pool, as app.Manage(db, store)") {
		t.Fatalf("%v", err)
	}
}

func TestAnIncrementOfSomethingThatIsNotAnIntegerSaysSoAndOtherFailuresSayWhatFailed(t *testing.T) {
	st, pool := newStore(t, pgcache.Options{})
	for key, value := range map[string][]byte{"word": []byte("ten"), "bytes": {0xff, 0}, "full": []byte("9223372036854775807")} {
		if err := st.Set(ctx, key, value, time.Hour); err != nil {
			t.Fatal(err)
		}
		if _, err := st.Increment(ctx, key, 1, time.Hour); err == nil || !strings.Contains(err.Error(), "not an integer, or the sum overflows") {
			t.Errorf("Increment of %s = %v; want it to say it is not an integer", key, err)
		}
	}
	if _, err := pool.Exec(ctx, `DROP TABLE bites_cache`); err != nil {
		t.Fatal(err)
	}
	_, err := st.Increment(ctx, "n", 1, time.Hour)
	if err == nil || strings.Contains(err.Error(), "not an integer") || !strings.Contains(err.Error(), "pg/cache: increment:") || !strings.Contains(err.Error(), "give the Store to app.Manage beside the pool") {
		t.Fatalf("Increment on a missing table = %v; want the error of the database and what to do", err)
	}
}

func TestATTLUnderAMicrosecondIsOneAndNotNone(t *testing.T) {
	st, _ := newStore(t, pgcache.Options{})
	c, _ := cachetest.Context(t)
	if err := st.Set(c, "k", []byte("v"), time.Nanosecond); err != nil {
		t.Fatal(err)
	}
	if _, found, err := st.Get(c, "k"); err != nil || !found {
		t.Fatalf("Get at the time of a 1ns Set = %v, %v; want the entry", found, err)
	}
	if n, err := st.Increment(c, "n", 1, time.Nanosecond); err != nil || n != 1 {
		t.Fatalf("Increment = %d, %v", n, err)
	}
	if n, err := st.Increment(c, "n", 1, time.Hour); err != nil || n != 2 {
		t.Fatalf("a second Increment at the same time = %d, %v; want 2", n, err)
	}
}

func TestCheckRefusesAStoreWhoseTableIsNotInTheCurrentSchema(t *testing.T) {
	st, pool := newStore(t, pgcache.Options{})
	if _, err := pool.Exec(ctx, `DROP TABLE bites_cache`); err != nil {
		t.Fatal(err)
	}
	if err := st.Check(ctx); err == nil || !strings.Contains(err.Error(), "pg/cache: the table bites_cache is not in the schema") {
		t.Fatalf("Check = %v", err)
	}
}

func TestPackageMigrationsMatchesStoreMigrationsAndRefusesInvalidTable(t *testing.T) {
	pool := pg.Open(bites.NewSecret("postgres://u:p@127.0.0.1:1/app"), pg.Options{})
	defer pool.Close()

	def := pgcache.Migrations()
	wantDef := pgcache.New(pool).Migrations()
	if def.Name != wantDef.Name || len(def.Migrations) != len(wantDef.Migrations) || def.Migrations[0] != wantDef.Migrations[0] {
		t.Fatalf("Migrations() = %+v, want %+v", def, wantDef)
	}
	custom := pgcache.Migrations("custom_cache")
	wantCustom := pgcache.NewWith(pool, pgcache.Options{Table: "custom_cache"}).Migrations()
	if custom.Name != wantCustom.Name || custom.Migrations[0] != wantCustom.Migrations[0] {
		t.Fatalf("Migrations(\"custom_cache\") = %+v, want %+v", custom, wantCustom)
	}
	for name, fn := range map[string]func(){
		"too many":  func() { pgcache.Migrations("a", "b") },
		"bad table": func() { pgcache.Migrations("1bad") },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				r := recover()
				if r == nil || !strings.Contains(fmt.Sprint(r), "cache_test.go:") {
					t.Fatalf("recover = %v, want panic naming cache_test.go", r)
				}
			}()
			fn()
		})
	}
}

func TestExternalSchemaVerifiesTableAndColumnsWithoutBitesMigrations(t *testing.T) {
	t.Parallel()
	pool := pgtest.Open(t)

	ext := pgcache.NewWith(pool, pgcache.Options{ExternalSchema: true, Log: quiet})
	if m := ext.Migrations(); m.Name != "" || len(m.Migrations) != 0 {
		t.Fatalf("ExternalSchema Migrations() = %+v, want zero Set", m)
	}
	if err := ext.Check(ctx); err == nil || !strings.Contains(err.Error(), "pg/cache") || !strings.Contains(err.Error(), pgcache.DefaultTable) {
		t.Fatalf("Check before DDL = %v, want missing table error", err)
	}

	for _, m := range pgcache.Migrations().Migrations {
		if _, err := pool.Exec(ctx, m.SQL); err != nil {
			t.Fatalf("apply migration %d: %v", m.Version, err)
		}
	}

	managed := pgcache.NewWith(pool, pgcache.Options{Log: quiet})
	if err := managed.Check(ctx); err == nil || !strings.Contains(err.Error(), "at version 0") {
		t.Fatalf("ExternalSchema: false Check = %v, want version 0 error", err)
	}

	if err := ext.Check(ctx); err != nil {
		t.Fatalf("ExternalSchema: true Check = %v", err)
	}
	app := bites.New(bites.Options{Logger: quiet})
	app.Manage(pool, ext)
	bitetest.New(t, app)

	var hasMigTable bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('bites_migrations') IS NOT NULL`).Scan(&hasMigTable); err != nil {
		t.Fatal(err)
	}
	if hasMigTable {
		t.Fatal("bites_migrations was created despite ExternalSchema: true")
	}

	if _, err := pool.Exec(ctx, `ALTER TABLE bites_cache DROP COLUMN expires`); err != nil {
		t.Fatal(err)
	}
	if err := ext.Check(ctx); err == nil || !strings.Contains(err.Error(), "pg/cache") || !strings.Contains(err.Error(), "bites_cache") || !strings.Contains(err.Error(), "expires") {
		t.Fatalf("Check after dropping expires = %v, want error naming table and expires", err)
	}
}

// shiftedClockDB rewrites statement_timestamp() in every query to simulate a Postgres server whose
// clock is shifted ahead of the application instance's wall clock.
type shiftedClockDB struct {
	pg.DB
	shift string
}

func (d shiftedClockDB) rewrite(sql string) string {
	return strings.ReplaceAll(sql, "statement_timestamp()", "(statement_timestamp() + interval '"+d.shift+"')")
}

func (d shiftedClockDB) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return d.DB.Exec(ctx, d.rewrite(sql), args...)
}

func (d shiftedClockDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return d.DB.Query(ctx, d.rewrite(sql), args...)
}

func (d shiftedClockDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return d.DB.QueryRow(ctx, d.rewrite(sql), args...)
}

func TestServerClockIsUsedByDefaultWhenNoCustomClockIsInjected(t *testing.T) {
	plain, pool := newStore(t, pgcache.Options{})
	shifted := pgcache.NewWith(shiftedClockDB{DB: pool, shift: "1 hour"}, pgcache.Options{Log: quiet})
	// Using plain context.Background() (no bitetest.Clock): expiry must be computed on Postgres's
	// statement_timestamp() (+1h), not local time.Now().
	before := time.Now()
	if err := shifted.Set(context.Background(), "srv", []byte("v"), time.Minute); err != nil {
		t.Fatal(err)
	}
	e, ok, err := shifted.Get(context.Background(), "srv")
	if err != nil || !ok {
		t.Fatalf("Get on shifted server clock = (%+v, %v, %v); want hit", e, ok, err)
	}
	// Expires is on the app's clock: the minute the entry has left, not the server's instant.
	if d := e.Expires.Sub(before); d < 50*time.Second || d > 70*time.Second {
		t.Fatalf("Expires - localNow = %v; want ~1m, the life left added to the app's now", d)
	}
	// An entry the unshifted server wrote for a minute has ended for one that is an hour ahead.
	if err := plain.Set(context.Background(), "plain", []byte("v"), time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := shifted.Get(context.Background(), "plain"); err != nil || ok {
		t.Fatalf("Get an hour ahead of the server that wrote a minute's entry = (%v, %v); want a miss", ok, err)
	}
	// Locking and extending also agree on Postgres's clock.
	if ok, err := shifted.Add(context.Background(), "lock", []byte("tok"), time.Minute); err != nil || !ok {
		t.Fatalf("Add on server clock = (%v, %v); want (true, nil)", ok, err)
	}
	if ok, err := shifted.ExtendIf(context.Background(), "lock", []byte("tok"), 2*time.Minute); err != nil || !ok {
		t.Fatalf("ExtendIf on server clock = (%v, %v); want (true, nil)", ok, err)
	}
	if ok, err := shifted.DeleteIf(context.Background(), "lock", []byte("tok")); err != nil || !ok {
		t.Fatalf("DeleteIf on server clock = (%v, %v); want (true, nil)", ok, err)
	}
}
