package ratelimit_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/job"
	"github.com/nevindra/bites/limit"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pg/pgtest"
	"github.com/nevindra/bites/modules/pg/ratelimit"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

// newStore returns a Store on a pool of its own to the test (pgtest.Open: a schema that is dropped
// at the end, so tests run in parallel without hearing each other), with its table made.
func newStore(t *testing.T, o ratelimit.Options) (*ratelimit.Store, *pg.Pool) {
	t.Helper()
	pool := pgtest.Open(t)
	if o.Log == nil {
		o.Log = quiet
	}
	st := ratelimit.NewWith(pool, o)
	pgtest.Migrate(t, pool, st.Migrations())
	return st, pool
}

// secondInstance is a second pool on the schema of pool, as another instance of the application
// has: a pool of its own on the same database.
func secondInstance(t *testing.T, pool *pg.Pool) *pg.Pool {
	t.Helper()
	other := pg.Open(bites.NewSecret(pool.ConnConfig().ConnString()), pg.Options{})
	t.Cleanup(func() { other.Close() })
	return other
}

// lazyPool is a pool of a database that is not there: nothing connects until a statement runs.
func lazyPool() *pg.Pool {
	return pg.Open(bites.NewSecret("postgres://u@127.0.0.1:1/none"), pg.Options{})
}

// tableOf reads the quoted table name out of the first migration, so a test needs no second name for it.
func tableOf(st *ratelimit.Store) string {
	s := st.Migrations().Migrations[0].SQL
	s = s[strings.Index(s, `"`):]
	return s[:strings.Index(s[1:], `"`)+2]
}

func rows(t *testing.T, pool *pg.Pool, st *ratelimit.Store) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM `+tableOf(st)).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// The DB of a Store is the *pg.Pool of pg.Open, which the module does not import outside its
// tests, and what pgx gives: a pool, a connection.
var (
	_ ratelimit.DB = (*pg.Pool)(nil)
	_ ratelimit.DB = (*pgxpool.Pool)(nil)
	_ ratelimit.DB = (*pgx.Conn)(nil)
	_ ratelimit.DB = pg.DB(nil)
)

var ctx = context.Background()

// fixedClock is a bites.Clock that reads one time; its timers are a bitetest.Clock's, which never fire.
type fixedClock struct {
	bites.Clock
	now time.Time
}

func (c fixedClock) Now() time.Time { return c.now }

// clockAt holds, for each time a test takes at, a context bites.Now reads as that time: the
// context of a Worker of an App on a fixedClock, kept for the life of the test binary.
var clockAt sync.Map // time.Time (UTC) -> context.Context

// at returns a context that bites.Now reads as now, which is how a Store learns the time (I12).
func at(now time.Time) context.Context {
	now = now.UTC()
	if c, ok := clockAt.Load(now); ok {
		return c.(context.Context)
	}
	got := make(chan context.Context, 1)
	app := bites.New(bites.Options{Clock: fixedClock{bitetest.NewClock(), now}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

	app.Manage(job.Worker("clock", func(ctx context.Context) error { got <- ctx; <-ctx.Done(); return nil }))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	go app.Serve(context.Background(), ln)
	c, _ := clockAt.LoadOrStore(now, <-got)
	return c.(context.Context)
}

// take is st.Take at now on the app's clock.
func take(st *ratelimit.Store, now time.Time, tk limit.Take) (limit.Decision, error) {
	return st.Take(at(now), tk)
}

func TestTheStoreKeepsTheContractOfEveryRateLimitStore(t *testing.T) {
	bitetest.TestRateLimitStore(t, func(t *testing.T) limit.Store {
		st, _ := newStore(t, ratelimit.Options{})
		return st
	})
}

func TestAnAllowedTakeIsOneRoundTripAndARefusedOneIsTwo(t *testing.T) {
	t.Parallel()
	_, base := newStore(t, ratelimit.Options{})
	var n atomic.Int32
	counted := pg.Open(bites.NewSecret(base.ConnConfig().ConnString()), pg.Options{SlowQuery: -1, Observers: []pg.Observer{func(context.Context, pg.Event) { n.Add(1) }}})
	defer counted.Close()
	st := ratelimit.New(counted)
	now := time.Unix(1_700_000_000, 0)
	take(st, now, limit.Take{Limiter: "login", Key: "warm", Burst: 1, Interval: time.Hour}) // the first use prepares the statement
	for i, want := range []bool{true, true, false, false} {
		before := n.Load()
		d, err := take(st, now, limit.Take{Limiter: "login", Key: "k", Burst: 2, Interval: time.Hour})
		if err != nil || d.Allowed != want {
			t.Fatalf("take %d: %+v, %v", i, d, err)
		}
		queries := int32(2) // the take, then the read of what refused it
		if want {
			queries = 1
		}
		if got := n.Load() - before; got != queries {
			t.Fatalf("take %d (allowed %v) sent %d queries, want %d", i, d.Allowed, got, queries)
		}
	}
}

// A refusal that waited for the take that spent the last request reports that take's bucket, not
// the one it saw when its statement began.
func TestARefusalThatWaitedForTheLastRequestSaysHowLongToWaitFromIt(t *testing.T) {
	t.Parallel()
	st, pool := newStore(t, ratelimit.Options{})
	now := time.Unix(1_700_000_000, 0)
	tk := limit.Take{Limiter: "login", Key: "k", Burst: 5, Interval: time.Hour}
	for range 4 {
		if d, err := take(st, now, tk); err != nil || !d.Allowed {
			t.Fatalf("%+v, %v", d, err)
		}
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var holder int
	if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&holder); err != nil {
		t.Fatal(err)
	}
	if d, err := ratelimit.New(tx).Take(at(now), tk); err != nil || !d.Allowed {
		t.Fatalf("the fifth: %+v, %v", d, err)
	}
	got := make(chan limit.Decision, 1)
	go func() {
		d, err := take(st, now, tk)
		if err != nil {
			t.Error(err)
		}
		got <- d
	}()
	for start := time.Now(); ; time.Sleep(5 * time.Millisecond) {
		var waiting bool
		if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)))`, holder).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Since(start) > 10*time.Second {
			t.Fatal("the sixth take did not wait for the fifth")
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	d := <-got
	if d.Allowed || d.RetryAfter != time.Hour || d.Reset != 5*time.Hour {
		t.Fatalf("the sixth = %+v; want refused, retry after 1h, full again in 5h", d)
	}
}

// vanishing is a DB whose read of a refused bucket finds the row deleted, by Reset for the first
// times reads.
type vanishing struct {
	ratelimit.DB
	gone func()
}

func (v *vanishing) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if strings.HasPrefix(sql, "SELECT tat") && v.gone != nil {
		v.gone()
	}
	return v.DB.QueryRow(ctx, sql, args...)
}

func TestATakeWhoseRowIsResetBeforeItCanBeReadIsTriedAgain(t *testing.T) {
	t.Parallel()
	st, pool := newStore(t, ratelimit.Options{})
	now := time.Unix(1_700_000_000, 0)
	tk := limit.Take{Limiter: "login", Key: "k", Burst: 1, Interval: time.Hour}
	take(st, now, tk)
	db := &vanishing{DB: pool}
	db.gone = func() {
		db.gone = nil
		if err := st.Reset(ctx, "login", "k"); err != nil {
			t.Error(err)
		}
	}
	d, err := ratelimit.New(db).Take(at(now), tk)
	if err != nil || !d.Allowed {
		t.Fatalf("Take = %+v, %v; want allowed, the bucket was reset", d, err)
	}
}

// emptied is a DB whose read of a refused bucket never finds it.
type emptied struct{ ratelimit.DB }

func (e emptied) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if strings.HasPrefix(sql, "SELECT tat") {
		return e.DB.QueryRow(ctx, "SELECT 1 WHERE false")
	}
	return e.DB.QueryRow(ctx, sql, args...)
}

func TestATakeThatNeverFindsTheRowThatRefusedItIsAnErrorNotALoop(t *testing.T) {
	t.Parallel()
	st, pool := newStore(t, ratelimit.Options{})
	now := time.Unix(1_700_000_000, 0)
	tk := limit.Take{Limiter: "login", Key: "k", Burst: 1, Interval: time.Hour}
	take(st, now, tk)
	_, err := ratelimit.New(emptied{pool}).Take(at(now), tk)
	if err == nil || !strings.Contains(err.Error(), "deleted 3 times") {
		t.Fatalf("Take = %v; want the error that says the row kept vanishing", err)
	}
}

func TestCheckRefusesAStoreWhoseTableIsNotInTheCurrentSchema(t *testing.T) {
	t.Parallel()
	st, pool := newStore(t, ratelimit.Options{})
	if _, err := pool.Exec(ctx, `DROP TABLE bites_ratelimit`); err != nil {
		t.Fatal(err)
	}
	if err := st.Check(ctx); err == nil || !strings.Contains(err.Error(), "pg/ratelimit: the table bites_ratelimit is not in the schema") {
		t.Fatalf("Check = %v", err)
	}
}

func TestTwoStoresOnOneTableShareTheirBucketsAndNeverBothGetTheLastRequest(t *testing.T) {
	t.Parallel()
	a, pool := newStore(t, ratelimit.Options{})
	b := ratelimit.New(secondInstance(t, pool)) // a second instance has a pool of its own
	now := time.Unix(1_700_000_000, 0)
	for round := range 40 {
		key := fmt.Sprint("shared-", round)
		var allowed atomic.Int32
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := range 8 {
			st := []*ratelimit.Store{a, b}[i%2]
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				if d, err := take(st, now, limit.Take{Limiter: "login", Key: key, Burst: 3, Interval: time.Hour}); err != nil {
					t.Error(err)
				} else if d.Allowed {
					allowed.Add(1)
				}
			}()
		}
		close(start)
		wg.Wait()
		if allowed.Load() != 3 {
			t.Fatalf("round %d: two instances were allowed %d requests of a burst of 3", round, allowed.Load())
		}
	}
}

func TestARateOnTwoInstancesLimitsOnceNotTwice(t *testing.T) {
	t.Parallel()
	a, pool := newStore(t, ratelimit.Options{})
	b := ratelimit.New(secondInstance(t, pool))
	opts := func(s limit.Store) limit.RateOptions {
		return limit.RateOptions{Name: "login", Limit: 3, Period: time.Minute, Store: s, OnStoreError: limit.FailClosed}
	}
	one, two := limit.NewRate(opts(a)), limit.NewRate(opts(b))
	for i := range 3 {
		l := []*limit.Rate{one, two}[i%2]
		if err := l.Allow(ctx, "ana@example.com"); err != nil {
			t.Fatalf("request %d: %v", i+1, err)
		}
	}
	var se *bites.StatusError
	for _, l := range []*limit.Rate{one, two} {
		if err := l.Allow(ctx, "ana@example.com"); !errors.As(err, &se) || se.Status != 429 {
			t.Fatalf("the fourth request, on either instance, was %v, want a 429", err)
		}
	}
	if err := two.Allow(ctx, "budi@example.com"); err != nil {
		t.Fatalf("another key was limited: %v", err)
	}
}

func TestLimitersWithDifferentNamesOnOneStoreDoNotShareABucket(t *testing.T) {
	t.Parallel()
	st, _ := newStore(t, ratelimit.Options{})
	now := time.Unix(1_700_000_000, 0)
	as := func(limiter, key string) limit.Take {
		return limit.Take{Limiter: limiter, Key: key, Burst: 1, Interval: time.Hour}
	}
	if d, _ := take(st, now, as("login", "ana@example.com")); !d.Allowed {
		t.Fatal("the first request was refused")
	}
	if d, _ := take(st, now, as("login", "ana@example.com")); d.Allowed {
		t.Fatal("the second request of one name was allowed")
	}
	if d, err := take(st, now, as("invite", "ana@example.com")); err != nil || !d.Allowed {
		t.Fatalf("the same key under another Limiter shared the bucket: %+v, %v", d, err)
	}
	// A Limiter that ends where a key begins is not the same bucket as the two joined.
	take(st, now, as("a", "b\x00c"))
	if d, _ := take(st, now, as("a\x00b", "c")); !d.Allowed {
		t.Fatal("a Limiter and a key were shifted into one another")
	}
}

func TestATableWrittenWhenTheNameWasAnOptionKeepsItsBuckets(t *testing.T) {
	t.Parallel()
	// Before the redesign the Store's own Options.Name was hashed in front of the key; it is now
	// Take.Limiter, hashed the same way, so a bucket written then is the bucket read now.
	st, pool := newStore(t, ratelimit.Options{})
	h := sha256.New()
	h.Write(binary.BigEndian.AppendUint64(nil, uint64(len("login"))))
	h.Write([]byte("login"))
	h.Write([]byte("ana@example.com"))
	now := time.Unix(1_700_000_000, 0)
	if _, err := pool.Exec(ctx, `INSERT INTO `+tableOf(st)+` (key_hash, tat) VALUES ($1, $2)`, h.Sum(nil), now.Add(time.Hour).UnixNano()); err != nil {
		t.Fatal(err)
	}
	if d, err := take(st, now, limit.Take{Limiter: "login", Key: "ana@example.com", Burst: 1, Interval: time.Hour}); err != nil || d.Allowed {
		t.Fatalf("the bucket written under the old hash was not found: %+v, %v", d, err)
	}
}

func TestACostSpendsThatManyRequestsInOneStatement(t *testing.T) {
	t.Parallel()
	st, _ := newStore(t, ratelimit.Options{})
	now := time.Unix(1_700_000_000, 0)
	if d, err := take(st, now, limit.Take{Limiter: "export", Key: "k", Burst: 10, Interval: time.Second, Cost: 7}); err != nil || !d.Allowed || d.Remaining != 3 {
		t.Fatalf("a Cost of 7 from 10: %+v, %v", d, err)
	}
	if d, err := take(st, now, limit.Take{Limiter: "export", Key: "k", Burst: 10, Interval: time.Second, Cost: 4}); err != nil || d.Allowed {
		t.Fatalf("a Cost of 4 with 3 left: %+v, %v", d, err)
	}
}

func TestTheKeyIsNotStoredInTheClear(t *testing.T) {
	t.Parallel()
	st, pool := newStore(t, ratelimit.Options{})
	take(st, time.Now(), limit.Take{Limiter: "login", Key: "ana@example.com", Burst: 3, Interval: time.Minute})
	var id []byte
	if err := pool.QueryRow(ctx, `SELECT key_hash FROM `+tableOf(st)).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if len(id) != 32 || bytes.Contains(id, []byte("ana")) {
		t.Fatalf("the key is %x, not a SHA-256", id)
	}
	var n int
	pool.QueryRow(ctx, `SELECT count(*) FROM `+tableOf(st)+` WHERE key_hash = $1`, []byte("ana@example.com")).Scan(&n)
	if n != 0 {
		t.Fatal("the raw key is a key in the table")
	}
}

func TestARefusedTakeWritesNothingToTheTable(t *testing.T) {
	t.Parallel()
	st, pool := newStore(t, ratelimit.Options{})
	now := time.Unix(1_700_000_000, 0)
	take(st, now, limit.Take{Limiter: "login", Key: "k", Burst: 1, Interval: time.Hour})
	var before string
	pool.QueryRow(ctx, `SELECT ctid::text FROM `+tableOf(st)).Scan(&before)
	for range 20 {
		if d, _ := take(st, now, limit.Take{Limiter: "login", Key: "k", Burst: 1, Interval: time.Hour}); d.Allowed {
			t.Fatal("a request over the burst was allowed")
		}
	}
	var after string
	pool.QueryRow(ctx, `SELECT ctid::text FROM `+tableOf(st)).Scan(&after)
	if before != after {
		t.Fatalf("refused requests wrote new versions of the row: ctid %s became %s", before, after)
	}
}

func TestATakeThatCannotWorkIsAnErrorSayingWhatToChange(t *testing.T) {
	t.Parallel()
	st, _ := newStore(t, ratelimit.Options{})
	now := time.Now()
	for name, c := range map[string]struct {
		burst    int
		interval time.Duration
		want     string
	}{
		"no burst":     {0, time.Second, "burst is 0: a bucket holds at least one request"},
		"no interval":  {1, 0, "interval is 0s"},
		"a huge burst": {1 << 40, 24 * time.Hour, "does not fit in an int64 of nanoseconds: give a shorter interval or a smaller burst"},
	} {
		if _, err := take(st, now, limit.Take{Limiter: "login", Key: "k", Burst: c.burst, Interval: c.interval}); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: Take = %v, want it to say %q", name, err, c.want)
		}
	}
}

func TestTheSweepDeletesBucketsThatHaveBeenFullForAWhileAndKeepsTheOthers(t *testing.T) {
	t.Parallel()
	st, pool := newStore(t, ratelimit.Options{})
	now := time.Now()
	for i := range 2500 {
		take(st, now.Add(-time.Hour), limit.Take{Limiter: "login", Key: fmt.Sprint("idle", i), Burst: 1, Interval: time.Second}) // full for an hour
	}
	take(st, now.Add(-10*time.Second), limit.Take{Limiter: "login", Key: "recent", Burst: 1, Interval: time.Second}) // full 9 s ago: inside the grace
	take(st, now, limit.Take{Limiter: "login", Key: "limited", Burst: 3, Interval: time.Hour})                       // not full for 3 hours
	n, err := st.Sweep(ctx)
	if err != nil || n != 2500 {
		t.Fatalf("Sweep = %d, %v; want 2500 (more than one batch)", n, err)
	}
	if left := rows(t, pool, st); left != 2 {
		t.Fatalf("%d rows left; want the recent and the limited one", left)
	}
	if d, _ := take(st, now, limit.Take{Limiter: "login", Key: "limited", Burst: 3, Interval: time.Hour}); d.Remaining != 1 {
		t.Fatalf("a limited key lost its spent requests to the sweep: %+v", d)
	}
}

func TestRunSweepsOnItsIntervalUntilItsContextEndsAndRunsOnlyOnce(t *testing.T) {
	t.Parallel()
	st, pool := newStore(t, ratelimit.Options{SweepEvery: 20 * time.Millisecond})
	take(st, time.Now().Add(-time.Hour), limit.Take{Limiter: "login", Key: "idle", Burst: 1, Interval: time.Second})
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 1)
	go func() { done <- st.Run(runCtx) }()
	deadline := time.Now().Add(5 * time.Second)
	for rows(t, pool, st) != 0 {
		if time.Now().After(deadline) {
			t.Fatal("Run did not sweep the idle row")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := st.Run(ctx); err == nil || !strings.Contains(err.Error(), "give it to app.Manage once") {
		t.Fatalf("a second Run = %v", err)
	}
	stop()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned %v after its context ended", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return when its context ended")
	}
}

func TestSweepsOnSeveralInstancesAtOnceDeleteEachRowOnce(t *testing.T) {
	t.Parallel()
	st, pool := newStore(t, ratelimit.Options{})
	hourAgo := time.Now().Add(-time.Hour)
	for i := range 3000 {
		take(st, hourAgo, limit.Take{Limiter: "login", Key: fmt.Sprint("idle", i), Burst: 1, Interval: time.Second})
	}
	var wg sync.WaitGroup
	var total atomic.Int32
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n, err := ratelimit.NewWith(pool, ratelimit.Options{Table: strings.Trim(tableOf(st), `"`)}).Sweep(ctx)
			if err != nil {
				t.Error(err)
			}
			total.Add(int32(n))
		}()
	}
	wg.Wait()
	if total.Load() != 3000 {
		t.Fatalf("the sweeps deleted %d rows between them; want 3000", total.Load())
	}
}

func TestMigrationsIsTheSetOfTheTableAndItsVersionOneRunsAgainOnIt(t *testing.T) {
	t.Parallel()
	st, pool := newStore(t, ratelimit.Options{})
	s := st.Migrations()
	if err := s.Check(); err != nil || s.Name != "pgratelimit/bites_ratelimit" || s.Version() != 1 {
		t.Fatalf("Migrations() is %q at version %d (%v)", s.Name, s.Version(), err)
	}
	if _, err := pool.Exec(ctx, s.Migrations[0].SQL); err != nil {
		t.Fatalf("version 1 run again on its table: %v", err)
	}
	for _, want := range []string{"CREATE UNLOGGED TABLE IF NOT EXISTS", "key_hash bytea PRIMARY KEY", "tat      bigint NOT NULL", "_tat_idx"} {
		if !strings.Contains(s.Migrations[0].SQL, want) {
			t.Errorf("version 1 lacks %q:\n%s", want, s.Migrations[0].SQL)
		}
	}
}

// ADR 0098: Check refuses a table its Migrations were not run for, naming what to give app.Manage.
func TestCheckRefusesATableBehindItsMigrations(t *testing.T) {
	t.Parallel()
	pool := pgtest.Open(t)
	st := ratelimit.New(pool)
	// The refusal is read on a connection of its own: a pool's connection keeps the plan of the
	// version query, and with a migrations table left in public by another package's tests that
	// plan would still name public's table after Migrate makes the schema's own.
	conn, err := pgx.ConnectConfig(ctx, pool.ConnConfig())
	if err != nil {
		t.Fatal(err)
	}
	err = ratelimit.New(conn).Check(ctx)
	conn.Close(ctx)
	if err == nil {
		t.Fatal("Check passed on a database without its table")
	}
	for _, want := range []string{`set "pgratelimit/bites_ratelimit"`, "at version 0", "needs version 1", "app.Manage"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal %q does not say %q", err, want)
		}
	}
	pgtest.Migrate(t, pool, st.Migrations())
	if err := st.Check(ctx); err != nil {
		t.Fatalf("Check on a table at its version: %v", err)
	}
}

func TestAStoreErrorIsWrappedWithTheOperation(t *testing.T) {
	t.Parallel()
	st := ratelimit.New(pgtest.Open(t)) // no table
	if _, err := take(st, time.Now(), limit.Take{Limiter: "login", Key: "x", Burst: 1, Interval: time.Second}); err == nil || !strings.HasPrefix(err.Error(), "pg/ratelimit: take: ") {
		t.Fatalf("Take on a missing table = %v", err)
	}
	if _, err := st.Sweep(ctx); err == nil || !strings.HasPrefix(err.Error(), "pg/ratelimit: sweep: ") {
		t.Fatalf("Sweep on a missing table = %v", err)
	}
}

func TestNewAndNewWithRefuseABadArgumentAndSayWhatToChange(t *testing.T) {
	t.Parallel()
	pool := lazyPool()
	defer pool.Close()
	for _, c := range []struct {
		name string
		make func()
		want string
	}{
		{"a nil db", func() { ratelimit.New(nil) }, "pg/ratelimit.New: db is nil: give the application's pool, the *pg.Pool that pg.Open(url, pg.Options{}) returns"},
		{"a nil db with options", func() { ratelimit.NewWith(nil, ratelimit.Options{}) }, "pg/ratelimit.NewWith: db is nil"},
		{"a nil pointer in the interface", func() { ratelimit.New((*pg.Pool)(nil)) }, "pg/ratelimit.New: db is nil"},
		{"a table with a dash", func() { ratelimit.NewWith(pool, ratelimit.Options{Table: "my-limits"}) }, `Table "my-limits" is not a plain identifier`},
		{"a table with a quote", func() { ratelimit.NewWith(pool, ratelimit.Options{Table: `a"; drop table x; --`}) }, "is not a plain identifier"},
		{"a table that starts with a digit", func() { ratelimit.NewWith(pool, ratelimit.Options{Table: "1st"}) }, "is not a plain identifier"},
		{"a table over 50 bytes", func() { ratelimit.NewWith(pool, ratelimit.Options{Table: strings.Repeat("a", 51)}) }, "at most 50 bytes"},
		{"a negative sweep", func() { ratelimit.NewWith(pool, ratelimit.Options{SweepEvery: -time.Second}) }, "SweepEvery is -1s, which is not a time: give a positive duration, or zero for 10m0s"},
	} {
		func() {
			defer func() {
				msg, _ := recover().(string)
				if !strings.Contains(msg, c.want) || !strings.Contains(msg, "registered at ratelimit_test.go:") {
					t.Errorf("%s: panic = %q; want it to contain %q and the caller's line", c.name, msg, c.want)
				}
			}()
			c.make()
			t.Errorf("%s: the constructor did not panic", c.name)
		}()
	}
}

func TestTheStoreIsNamedByItsTableSoTwoTablesAreTwoComponents(t *testing.T) {
	t.Parallel()
	pool := lazyPool()
	defer pool.Close()
	if got := ratelimit.New(pool).ComponentName(); got != "pgratelimit/bites_ratelimit" {
		t.Fatalf("the default table's Store is named %q", got)
	}
	if got := ratelimit.NewWith(pool, ratelimit.Options{Table: "t_a"}).ComponentName(); got != "pgratelimit/t_a" {
		t.Fatalf("a Store on t_a is named %q", got)
	}
}

// BenchmarkTake is the cost of one Take against a Postgres on this machine, over distinct keys and
// over one key shared by every goroutine (the worst case for the row lock).
func BenchmarkTake(b *testing.B) {
	if os.Getenv("BITES_PG_URL") == "" {
		b.Skip("BITES_PG_URL names no Postgres")
	}
	pool := pgtest.Open(b)
	st := ratelimit.New(pool)
	pgtest.Migrate(b, pool, st.Migrations())
	now := time.Now()
	b.Run("distinct keys, one caller", func(b *testing.B) {
		for i := 0; b.Loop(); i++ {
			if _, err := take(st, now, limit.Take{Limiter: "login", Key: fmt.Sprint("k", i), Burst: 5, Interval: time.Minute}); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("one key refused, one caller", func(b *testing.B) {
		take(st, now, limit.Take{Limiter: "login", Key: "hot", Burst: 1, Interval: time.Hour})
		for b.Loop() {
			if _, err := take(st, now, limit.Take{Limiter: "login", Key: "hot", Burst: 1, Interval: time.Hour}); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("one key, parallel callers", func(b *testing.B) {
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				if _, err := take(st, now, limit.Take{Limiter: "login", Key: "shared", Burst: 1000, Interval: time.Millisecond}); err != nil {
					b.Error(err)
					return
				}
			}
		})
	})
}

func TestTheSweepOfAnAppsStoreJudgesIdleOnTheAppClock(t *testing.T) {
	t.Parallel()
	pool := pgtest.Open(t)
	st := ratelimit.NewWith(pool, ratelimit.Options{SweepEvery: time.Minute, Log: quiet})
	clk := bitetest.NewClock() // 2026-01-01: far from the real now
	app := bites.New(bites.Options{Clock: clk, Logger: quiet})
	app.Manage(pool, st) // the pool makes the table at start
	bitetest.New(t, app)
	// A bucket that is full from 2026-01-01 00:00:10 on the app's clock.
	take(st, clk.Now().Add(-time.Hour+10*time.Second), limit.Take{Limiter: "login", Key: "k", Burst: 1, Interval: time.Second})
	take(st, clk.Now(), limit.Take{Limiter: "login", Key: "k2", Burst: 1, Interval: time.Hour}) // full at 01:00:00
	for range 100 {
		clk.Advance(time.Minute)
		time.Sleep(20 * time.Millisecond)
		if rows(t, pool, st) == 1 {
			break
		}
	}
	if left := rows(t, pool, st); left != 1 {
		t.Fatalf("%d rows left on the app's clock after the sweeps; want only the bucket that is not yet full", left)
	}
}

func TestAStoreNeverGivenToManageFailsItsFirstUseSayingToGiveItToManage(t *testing.T) {
	pool := pgtest.Open(t)
	st := ratelimit.New(pool) // no pgtest.Migrate: nothing made the table
	_, err := take(st, time.Now(), limit.Take{Limiter: "login", Key: "k", Burst: 1, Interval: time.Hour})
	if err == nil || !strings.Contains(err.Error(), "pg/ratelimit: take:") || !strings.Contains(err.Error(), "give the Store to app.Manage beside the pool, as app.Manage(db, store)") {
		t.Fatalf("%v", err)
	}
}

func TestPackageMigrationsMatchesStoreMigrationsAndRefusesInvalidTable(t *testing.T) {
	pool := lazyPool()
	defer pool.Close()

	def := ratelimit.Migrations()
	wantDef := ratelimit.New(pool).Migrations()
	if def.Name != wantDef.Name || len(def.Migrations) != len(wantDef.Migrations) || def.Migrations[0] != wantDef.Migrations[0] {
		t.Fatalf("Migrations() = %+v, want %+v", def, wantDef)
	}
	if empty := ratelimit.Migrations(""); empty.Name != def.Name || empty.Migrations[0] != def.Migrations[0] {
		t.Fatalf("Migrations(\"\") = %+v, want %+v", empty, def)
	}
	custom := ratelimit.Migrations("custom_limits")
	wantCustom := ratelimit.NewWith(pool, ratelimit.Options{Table: "custom_limits"}).Migrations()
	if custom.Name != wantCustom.Name || custom.Migrations[0] != wantCustom.Migrations[0] {
		t.Fatalf("Migrations(\"custom_limits\") = %+v, want %+v", custom, wantCustom)
	}
	for name, fn := range map[string]func(){
		"too many":  func() { ratelimit.Migrations("a", "b") },
		"bad table": func() { ratelimit.Migrations("bad-table") },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				r := recover()
				if r == nil || !strings.Contains(fmt.Sprint(r), "ratelimit_test.go:") {
					t.Fatalf("recover = %v, want panic naming ratelimit_test.go", r)
				}
			}()
			fn()
		})
	}
}

func TestExternalSchemaVerifiesTableAndColumnsWithoutBitesMigrations(t *testing.T) {
	t.Parallel()
	pool := pgtest.Open(t)
	ctx := context.Background()

	ext := ratelimit.NewWith(pool, ratelimit.Options{ExternalSchema: true, Log: quiet})
	if m := ext.Migrations(); m.Name != "" || len(m.Migrations) != 0 {
		t.Fatalf("ExternalSchema Migrations() = %+v, want zero Set", m)
	}
	if err := ext.Check(ctx); err == nil || !strings.Contains(err.Error(), "pg/ratelimit") || !strings.Contains(err.Error(), "bites_ratelimit") {
		t.Fatalf("Check before DDL = %v, want missing table error", err)
	}

	for _, m := range ratelimit.Migrations().Migrations {
		if _, err := pool.Exec(ctx, m.SQL); err != nil {
			t.Fatalf("apply migration %d: %v", m.Version, err)
		}
	}

	managed := ratelimit.NewWith(pool, ratelimit.Options{Log: quiet})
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

	if _, err := pool.Exec(ctx, `ALTER TABLE bites_ratelimit DROP COLUMN tat`); err != nil {
		t.Fatal(err)
	}
	if err := ext.Check(ctx); err == nil || !strings.Contains(err.Error(), "pg/ratelimit") || !strings.Contains(err.Error(), "bites_ratelimit") || !strings.Contains(err.Error(), "tat") {
		t.Fatalf("Check after dropping tat = %v, want error naming table and tat", err)
	}
}
