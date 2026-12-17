package session_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/job"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pg/pgtest"
	"github.com/nevindra/bites/modules/pg/session"
	coresession "github.com/nevindra/bites/session"
)

// The DB of a Store is the *pg.Pool of pg.Open, which the module does not import outside its
// tests, and what pgx gives: a pool, a transaction.
var (
	_ session.DB = (*pg.Pool)(nil)
	_ session.DB = (*pgxpool.Pool)(nil)
	_ session.DB = pgx.Tx(nil)
	_ session.DB = pg.DB(nil)
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

// newStore returns a Store on a pool of its own to the test (pgtest.Open: a schema that is dropped
// at the end, so tests run in parallel without hearing each other), with its table made.
func newStore(t *testing.T, o session.Options) (*session.Store, *pg.Pool) {
	t.Helper()
	pool := pgtest.Open(t)
	if o.Log == nil {
		o.Log = quiet
	}
	st := session.NewWith(pool, o)
	pgtest.Migrate(t, pool, st.Migrations())
	return st, pool
}

func count(t *testing.T, pool *pg.Pool, table string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM "`+table+`"`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// lazyPool is a pool of a database that is not there: nothing connects until a statement runs.
func lazyPool() *pg.Pool {
	return pg.Open(bites.NewSecret("postgres://u@127.0.0.1:1/none"), pg.Options{})
}

func key(b byte) bites.Key { return bites.Key(bytes.Repeat([]byte{b}, 32)) }

var ctx = context.Background()

func TestASavedSessionIsLoadedWithItsData(t *testing.T) {
	t.Parallel()
	st, _ := newStore(t, session.Options{})
	if err := st.Save(ctx, "id-1", "", []byte(`{"a":1}`), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	data, found, err := st.Load(ctx, "id-1")
	if err != nil || !found || string(data) != `{"a":1}` {
		t.Fatalf("Load = %q, %v, %v", data, found, err)
	}
	if _, found, _ := st.Load(ctx, "other"); found {
		t.Fatal("an id that was never saved was found")
	}
	if err := st.Save(ctx, "id-1", "", []byte("v2"), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if data, _, _ := st.Load(ctx, "id-1"); string(data) != "v2" {
		t.Fatalf("a second Save did not replace the data: %q", data)
	}
}

func TestAnExpiredSessionIsNotLoaded(t *testing.T) {
	t.Parallel()
	st, _ := newStore(t, session.Options{})
	if err := st.Save(ctx, "old", "", []byte("x"), time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, found, err := st.Load(ctx, "old"); found || err != nil {
		t.Fatalf("an expired row loaded: found=%v err=%v", found, err)
	}
}

func TestDeletingASessionThatIsNotThereIsNotAnError(t *testing.T) {
	t.Parallel()
	st, _ := newStore(t, session.Options{})
	if err := st.Delete(ctx, "nothing"); err != nil {
		t.Fatalf("Delete of nothing: %v", err)
	}
	st.Save(ctx, "a", "", []byte("x"), time.Now().Add(time.Hour))
	if err := st.Delete(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := st.Load(ctx, "a"); found {
		t.Fatal("a deleted session loaded")
	}
}

func TestSaveReplacesTheOwnerTheIdHad(t *testing.T) {
	t.Parallel()
	st, _ := newStore(t, session.Options{})
	exp := time.Now().Add(time.Hour)
	st.Save(ctx, "s", "ana", []byte("1"), exp)
	st.Save(ctx, "s", "budi", []byte("2"), exp)
	if n, err := st.DeleteOwner(ctx, "ana", ""); n != 0 || err != nil {
		t.Fatalf("the old owner still found it: %d, %v", n, err)
	}
	if n, err := st.DeleteOwner(ctx, "budi", ""); n != 1 || err != nil {
		t.Fatalf("the new owner did not find it: %d, %v", n, err)
	}
	st.Save(ctx, "s", "ana", []byte("1"), exp)
	st.Save(ctx, "s", "", []byte("3"), exp)
	if n, _ := st.DeleteOwner(ctx, "ana", ""); n != 0 {
		t.Fatal("a plain Save left the owner on the session")
	}
}

func TestDeleteOwnerDeletesOnlyThatOwnersSessionsAndReturnsTheCount(t *testing.T) {
	t.Parallel()
	st, _ := newStore(t, session.Options{})
	exp := time.Now().Add(time.Hour)
	for _, id := range []string{"a1", "a2", "a3"} {
		st.Save(ctx, id, "ana", []byte(id), exp)
	}
	st.Save(ctx, "b1", "budi", []byte("b1"), exp)
	n, err := st.DeleteOwner(ctx, "ana", "")
	if err != nil || n != 3 {
		t.Fatalf("DeleteOwner = %d, %v; want 3", n, err)
	}
	for _, id := range []string{"a1", "a2", "a3"} {
		if _, found, _ := st.Load(ctx, id); found {
			t.Fatalf("%s survived", id)
		}
	}
	if _, found, _ := st.Load(ctx, "b1"); !found {
		t.Fatal("another owner's session was deleted")
	}
	if n, err := st.DeleteOwner(ctx, "ana", ""); n != 0 || err != nil {
		t.Fatalf("an owner with nothing = %d, %v; want 0, nil", n, err)
	}
}

func TestDeleteOwnerKeepsTheSessionItIsToldToKeep(t *testing.T) {
	t.Parallel()
	st, _ := newStore(t, session.Options{})
	exp := time.Now().Add(time.Hour)
	for _, id := range []string{"a1", "a2", "a3"} {
		st.Save(ctx, id, "ana", []byte(id), exp)
	}
	if n, err := st.DeleteOwner(ctx, "ana", "a2"); n != 2 || err != nil {
		t.Fatalf("DeleteOwner keeping a2 = %d, %v; want 2", n, err)
	}
	if _, found, _ := st.Load(ctx, "a2"); !found {
		t.Fatal("the session to keep was deleted")
	}
	if _, found, _ := st.Load(ctx, "a1"); found {
		t.Fatal("a session not kept survived")
	}
}

func TestAnEmptyOwnerIsNeverFoundByDeleteOwner(t *testing.T) {
	t.Parallel()
	st, _ := newStore(t, session.Options{})
	exp := time.Now().Add(time.Hour)
	st.Save(ctx, "anon1", "", []byte("x"), exp)
	st.Save(ctx, "anon2", "", []byte("y"), exp)
	if n, err := st.DeleteOwner(ctx, "", ""); n != 0 || err != nil {
		t.Fatalf("DeleteOwner(\"\") = %d, %v", n, err)
	}
	for _, id := range []string{"anon1", "anon2"} {
		if _, found, _ := st.Load(ctx, id); !found {
			t.Fatalf("%s, an anonymous session, was deleted", id)
		}
	}
}

func TestTheSweepDeletesExpiredRowsAndKeepsLiveOnes(t *testing.T) {
	t.Parallel()
	st, pool := newStore(t, session.Options{})
	for i := range 2500 {
		st.Save(ctx, fmt.Sprint("dead", i), "ana", []byte("x"), time.Now().Add(-time.Minute))
	}
	st.Save(ctx, "live1", "", []byte("x"), time.Now().Add(time.Hour))
	st.Save(ctx, "live2", "ana", []byte("x"), time.Now().Add(time.Hour))
	n, err := st.Sweep(ctx)
	if err != nil || n != 2500 {
		t.Fatalf("Sweep = %d, %v; want 2500 (more than one batch)", n, err)
	}
	var live int
	pool.QueryRow(ctx, `SELECT count(*) FROM `+tableOf(st)).Scan(&live)
	if live != 2 {
		t.Fatalf("%d rows left; want the 2 live ones", live)
	}
}

// tableOf reads the quoted table name out of the first migration, so a test needs no second name for it.
func tableOf(st *session.Store) string {
	s := st.Migrations().Migrations[0].SQL
	s = s[strings.Index(s, `"`):]
	return s[:strings.Index(s[1:], `"`)+2]
}

func TestRunSweepsOnItsIntervalUntilItsContextEndsAndRunsOnlyOnce(t *testing.T) {
	t.Parallel()
	st, pool := newStore(t, session.Options{SweepEvery: 20 * time.Millisecond})
	st.Save(ctx, "dead", "", []byte("x"), time.Now().Add(-time.Minute))
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 1)
	go func() { done <- st.Run(runCtx) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var n int
		pool.QueryRow(ctx, `SELECT count(*) FROM `+tableOf(st)).Scan(&n)
		if n == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Run did not sweep the expired row")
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
	st, pool := newStore(t, session.Options{})
	for i := range 3000 {
		st.Save(ctx, fmt.Sprint("dead", i), "", []byte("x"), time.Now().Add(-time.Minute))
	}
	var wg sync.WaitGroup
	var total atomic.Int32
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n, err := session.NewWith(pool, session.Options{Table: tableName(st)}).Sweep(ctx)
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

func tableName(st *session.Store) string { return strings.Trim(tableOf(st), `"`) }

func TestTheSessionIdIsNotStoredInTheClear(t *testing.T) {
	t.Parallel()
	st, pool := newStore(t, session.Options{})
	st.Save(ctx, "secret-session-id", "", []byte("payload"), time.Now().Add(time.Hour))
	var n int
	pool.QueryRow(ctx, `SELECT count(*) FROM `+tableOf(st)+` WHERE id_hash = $1`, []byte("secret-session-id")).Scan(&n)
	if n != 0 {
		t.Fatal("the raw id is a key in the table")
	}
	var id []byte
	pool.QueryRow(ctx, `SELECT id_hash FROM `+tableOf(st)).Scan(&id)
	if len(id) != 32 || bytes.Contains(id, []byte("secret")) {
		t.Fatalf("the key is %x, not a SHA-256", id)
	}
}

func TestMigrationsIsTheSetOfTheTableAndItsVersionOneRunsAgainOnIt(t *testing.T) {
	t.Parallel()
	st, pool := newStore(t, session.Options{})
	s := st.Migrations()
	if err := s.Check(); err != nil || s.Name != "pgsession/"+tableName(st) || s.Version() != 1 {
		t.Fatalf("Migrations() is %q at version %d (%v)", s.Name, s.Version(), err)
	}
	if _, err := pool.Exec(ctx, s.Migrations[0].SQL); err != nil {
		t.Fatalf("version 1 run again on its table: %v", err)
	}
	for _, want := range []string{"CREATE TABLE IF NOT EXISTS", "id_hash bytea PRIMARY KEY", "_owner_idx", "WHERE owner IS NOT NULL", "_expires_idx"} {
		if !strings.Contains(s.Migrations[0].SQL, want) {
			t.Errorf("version 1 lacks %q:\n%s", want, s.Migrations[0].SQL)
		}
	}
}

// ADR 0098: Check refuses a table its Migrations were not run for, naming what to give app.Manage.
func TestCheckRefusesATableBehindItsMigrations(t *testing.T) {
	t.Parallel()
	pool := pgtest.Open(t)
	st := session.New(pool)
	// The refusal is read on a connection of its own: a pool's connection keeps the plan of the
	// version query, and with a migrations table left in public by another package's tests that
	// plan would still name public's table after Migrate makes the schema's own.
	conn, err := pgx.ConnectConfig(ctx, pool.ConnConfig())
	if err != nil {
		t.Fatal(err)
	}
	err = session.New(conn).Check(ctx)
	conn.Close(ctx)
	if err == nil {
		t.Fatal("Check passed on a database without its table")
	}
	for _, want := range []string{`set "pgsession/bites_sessions"`, "at version 0", "needs version 1", "app.Manage"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal %q does not say %q", err, want)
		}
	}
	pgtest.Migrate(t, pool, st.Migrations())
	if err := st.Check(ctx); err != nil {
		t.Fatalf("Check on a table at its version: %v", err)
	}
}

// ADR 0079: the Store is a Component. Given to Manage beside the pool, the app makes the table
// at start, checks it and sweeps it on the app's clock, with nothing run by hand.
func TestAStoreGivenToManageBesideItsPoolHasItsTableMadeAndIsSwept(t *testing.T) {
	t.Parallel()
	pool := pgtest.Open(t)
	st := session.NewWith(pool, session.Options{SweepEvery: time.Minute, Log: quiet})
	clk := bitetest.NewClock()
	app := bites.New(bites.Options{Clock: clk, Logger: quiet})
	app.Manage(pool, st)
	bitetest.New(t, app)
	// Expired for the app's clock after two minutes, live for the database's for years.
	if err := st.Save(ctx, "a", "", []byte("x"), clk.Now().Add(90*time.Second)); err != nil {
		t.Fatal(err)
	}
	for range 100 {
		clk.Advance(time.Minute)
		time.Sleep(20 * time.Millisecond)
		if count(t, pool, "bites_sessions") == 0 {
			return
		}
	}
	t.Fatal("the app did not sweep a row that expired on the app's clock")
}

func TestAStoreErrorIsWrappedWithTheOperation(t *testing.T) {
	t.Parallel()
	st := session.New(pgtest.Open(t)) // no table
	_, _, err := st.Load(ctx, "x")
	if err == nil || !strings.HasPrefix(err.Error(), "pg/session: load: ") {
		t.Fatalf("Load on a missing table = %v", err)
	}
	if err := st.Save(ctx, "x", "", nil, time.Now()); err == nil || !strings.HasPrefix(err.Error(), "pg/session: save: ") {
		t.Fatalf("Save = %v", err)
	}
	if _, err := st.DeleteOwner(ctx, "o", ""); err == nil || !strings.HasPrefix(err.Error(), "pg/session: delete owner: ") {
		t.Fatalf("DeleteOwner = %v", err)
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
		{"a nil db", func() { session.New(nil) }, "pg/session.New: db is nil: give the application's pool, the *pg.Pool that pg.Open(url, pg.Options{}) returns"},
		{"a nil db with options", func() { session.NewWith(nil, session.Options{}) }, "pg/session.NewWith: db is nil"},
		{"a nil pointer in the interface", func() { session.New((*pg.Pool)(nil)) }, "pg/session.New: db is nil"},
		{"a table with a dash", func() { session.NewWith(pool, session.Options{Table: "my-sessions"}) }, `Table "my-sessions" is not a plain identifier`},
		{"a table with a quote", func() { session.NewWith(pool, session.Options{Table: `a"; drop table x; --`}) }, "is not a plain identifier"},
		{"a table that starts with a digit", func() { session.NewWith(pool, session.Options{Table: "1st"}) }, "is not a plain identifier"},
		{"a table over 50 bytes", func() { session.NewWith(pool, session.Options{Table: strings.Repeat("a", 51)}) }, "at most 50 bytes"},
		{"a negative sweep", func() { session.NewWith(pool, session.Options{SweepEvery: -time.Second}) }, "SweepEvery is -1s, which is not a time: give a positive duration, or zero for 10m0s"},
	} {
		func() {
			defer func() {
				msg, _ := recover().(string)
				if !strings.Contains(msg, c.want) || !strings.Contains(msg, "registered at session_test.go:") {
					t.Errorf("%s: panic = %q; want it to contain %q and the caller's line", c.name, msg, c.want)
				}
			}()
			c.make()
			t.Errorf("%s: the constructor did not panic", c.name)
		}()
	}
}

// Login is a session type that states its owner.
type Login struct {
	UserID string `json:"user_id"`
}

func (l Login) SessionOwner() string { return l.UserID }

func TestARevokedOwnerIsSignedOutOnTheNextRequestThroughBites(t *testing.T) {
	t.Parallel()
	st, pool := newStore(t, session.Options{})
	app := bites.New(bites.Options{Logger: quiet})

	logins := coresession.NewSessions[Login](app, coresession.SessionOptions{Keys: []bites.Key{key(7)}, Store: st})
	app.Public().Post("/login/{user}", func(_ context.Context, in struct {
		S    coresession.Session[Login]
		User string `path:"user"`
	}) (bites.NoContent, error) {
		in.S.Set(Login{UserID: in.User})
		return bites.NoContent{}, nil
	})
	app.Public().Get("/me", func(_ context.Context, in struct{ S coresession.Session[Login] }) (string, error) {
		if v, ok := in.S.Get(); ok {
			return v.UserID, nil
		}
		return "anonymous", nil
	})
	srv := bitetest.New(t, app)
	login := func(user string) *bitetest.Client { // a browser of its own
		c := srv.Fresh()
		c.Post("/login/"+user, nil).Expect(204)
		return c
	}
	me := func(c *bitetest.Client) string { return strings.Trim(c.Get("/me").Expect(200).Text(), `"`) }
	laptop, phone, budi := login("ana"), login("ana"), login("budi")
	if me(laptop) != "ana" || me(phone) != "ana" || me(budi) != "budi" {
		t.Fatal("the sessions were not kept in Postgres")
	}
	if n := count(t, pool, "bites_sessions"); n != 3 {
		t.Fatalf("%d rows; want 3", n)
	}
	n, err := logins.RevokeOwner(ctx, "ana")
	if err != nil || n != 2 {
		t.Fatalf("RevokeOwner = %d, %v; want 2", n, err)
	}
	if me(laptop) != "anonymous" || me(phone) != "anonymous" {
		t.Fatal("a revoked session was still signed in on the next request")
	}
	if me(budi) != "budi" {
		t.Fatal("another owner was signed out")
	}
}

// countingDB is a DB that counts the statements sent through it, each a round trip, the BEGIN
// and COMMIT of the transactions it makes included.
type countingDB struct {
	session.DB
	n atomic.Int32
}

func (d *countingDB) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	d.n.Add(1)
	return d.DB.Exec(ctx, sql, args...)
}

func (d *countingDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	d.n.Add(1)
	return d.DB.QueryRow(ctx, sql, args...)
}

func (d *countingDB) Begin(ctx context.Context) (pgx.Tx, error) {
	d.n.Add(1)
	tx, err := d.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &countingTx{Tx: tx, n: &d.n}, nil
}

type countingTx struct {
	pgx.Tx
	n *atomic.Int32
}

func (t *countingTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	t.n.Add(1)
	return t.Tx.Exec(ctx, sql, args...)
}

func (t *countingTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	t.n.Add(1)
	return t.Tx.QueryRow(ctx, sql, args...)
}

func (t *countingTx) Commit(ctx context.Context) error {
	t.n.Add(1)
	return t.Tx.Commit(ctx)
}

func TestASetFromALoadedSessionIsTheLoadTheRenewsTransactionAndTheDeleteOfTheOldId(t *testing.T) {
	t.Parallel()
	_, pool := newStore(t, session.Options{})
	db := &countingDB{DB: pool}
	st := session.New(db)
	app := bites.New(bites.Options{Logger: quiet})
	coresession.NewSessions[Login](app, coresession.SessionOptions{Keys: []bites.Key{key(7)}, Store: st})
	app.Public().Post("/login/{user}", func(_ context.Context, in struct {
		S    coresession.Session[Login]
		User string `path:"user"`
	}) (bites.NoContent, error) {
		in.S.Set(Login{UserID: in.User})
		return bites.NoContent{}, nil
	})
	browser := bitetest.New(t, app).Fresh()
	browser.Post("/login/ana", nil).Expect(204)
	if n := db.n.Swap(0); n != 1 {
		t.Fatalf("a sign-in with no session made %d statements; want the one save", n)
	}
	browser.Post("/login/ana", nil).Expect(204)
	if n := db.n.Load(); n != 6 {
		t.Fatalf("a Set from a loaded session made %d statements; want 6: the load, the four of the renew and the delete of the old id", n)
	}
	if n := count(t, pool, "bites_sessions"); n != 1 {
		t.Fatalf("%d rows after the renew; want only the new one", n)
	}
}

func TestARenewWaitingOnARevokeThatHoldsTheOldRowSeesItGoneAndWritesNothing(t *testing.T) {
	t.Parallel()
	st, pool := newStore(t, session.Options{})
	if err := st.Save(ctx, "old-id", "ana", []byte("x"), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if n, err := st.On(tx).DeleteOwner(ctx, "ana", ""); err != nil || n != 1 {
		t.Fatalf("DeleteOwner = (%d, %v); want 1", n, err)
	}
	kept := make(chan bool, 1)
	go func() {
		k, err := st.Renew(ctx, "old-id", "new-id", "ana", []byte("y"), time.Now().Add(time.Hour))
		if err != nil {
			t.Error(err)
		}
		kept <- k
	}()
	time.Sleep(100 * time.Millisecond) // the Renew's snapshot still holds the old row, and it waits on its lock
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if <-kept {
		t.Fatal("a Renew that waited on the revoke of its old id kept the new one")
	}
	if n := count(t, pool, "bites_sessions"); n != 0 {
		t.Fatalf("%d rows after the revoke and the Renew; want none", n)
	}
}

func TestTheStoreKeepsTheContractOfEverySessionStore(t *testing.T) {
	newStoreOf := func(t *testing.T) coresession.SessionStore {
		st, _ := newStore(t, session.Options{})
		return st
	}
	bitetest.TestSessionStore(t, newStoreOf)
}

// appCtx returns a ctx that bites.Now reads as clk: the ctx of a Worker in an app on a
// bitetest.Clock, which is what the sweep runs under.
func appCtx(t *testing.T) (context.Context, *bitetest.Clock) {
	t.Helper()
	clk := bitetest.NewClock()
	got := make(chan context.Context, 1)
	app := bites.New(bites.Options{Clock: clk})
	app.Manage(job.Worker("clock", func(c context.Context) error { got <- c; <-c.Done(); return nil }))
	bitetest.New(t, app)
	select {
	case c := <-got:
		return c, clk
	case <-time.After(5 * time.Second):
		t.Fatal("the app did not start")
		return nil, nil
	}
}

func TestExpiryIsJudgedOnTheAppClockNotPostgresClock(t *testing.T) {
	t.Parallel()
	st, pool := newStore(t, session.Options{})
	actx, clk := appCtx(t) // 2026-01-01: long before the database's now()
	if err := st.Save(actx, "a", "", []byte("x"), clk.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, found, err := st.Load(actx, "a"); err != nil || !found {
		t.Fatalf("a session live on the app's clock was not loaded: found=%v err=%v", found, err)
	}
	if n, err := st.Sweep(actx); err != nil || n != 0 {
		t.Fatalf("a sweep on the app's clock deleted a live session: %d, %v", n, err)
	}
	clk.Advance(2 * time.Hour)
	if _, found, _ := st.Load(actx, "a"); found {
		t.Fatal("a session past its expiry on the app's clock was loaded")
	}
	if n := count(t, pool, tableName(st)); n != 1 {
		t.Fatalf("%d rows before the sweep; want the expired one still there", n)
	}
	if n, err := st.Sweep(actx); err != nil || n != 1 {
		t.Fatalf("Sweep = %d, %v; want the expired row deleted on the app's clock", n, err)
	}
}

func TestAStoreBoundToATransactionHoldsTheSessionChangesUntilItCommits(t *testing.T) {
	t.Parallel()
	st, pool := newStore(t, session.Options{})
	exp := time.Now().Add(time.Hour)
	for _, id := range []string{"a1", "a2", "a3"} {
		st.Save(ctx, id, "ana", []byte(id), exp)
	}
	st.Save(ctx, "b1", "budi", []byte("b1"), exp)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	bound := st.On(tx)
	if n, err := bound.DeleteOwner(ctx, "ana", "a1"); err != nil || n != 2 {
		t.Fatalf("DeleteOwner in the transaction = %d, %v", n, err)
	}
	if err := bound.Save(ctx, "a4", "ana", []byte("a4"), exp); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := bound.Load(ctx, "a2"); found {
		t.Fatal("the transaction does not see its own delete")
	}
	if _, found, _ := bound.Load(ctx, "a4"); !found {
		t.Fatal("the transaction does not see its own save")
	}
	if _, found, _ := st.Load(ctx, "a2"); !found {
		t.Fatal("a delete inside an open transaction reached the pool before commit")
	}
	if _, found, _ := st.Load(ctx, "a4"); found {
		t.Fatal("a save inside an open transaction reached the pool before commit")
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a1", "a2", "a3", "b1"} {
		if _, found, _ := st.Load(ctx, id); !found {
			t.Fatalf("%s was lost by a rolled-back transaction", id)
		}
	}
	if _, found, _ := st.Load(ctx, "a4"); found {
		t.Fatal("a rolled-back save is in the table")
	}

	tx, _ = pool.Begin(ctx)
	if n, err := st.On(tx).DeleteOwner(ctx, "ana", "a1"); err != nil || n != 2 {
		t.Fatalf("DeleteOwner = %d, %v", n, err)
	}
	if err := st.On(tx).Delete(ctx, "b1"); err != nil {
		t.Fatal(err)
	}
	if ok, err := st.On(tx).Touch(ctx, "a1", exp.Add(time.Hour)); err != nil || !ok {
		t.Fatalf("Touch in the transaction = %v, %v", ok, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{"a1": true, "a2": false, "a3": false, "b1": false} {
		if _, found, _ := st.Load(ctx, id); found != want {
			t.Fatalf("after commit, %s found = %v; want %v", id, found, want)
		}
	}
}

func TestACallOnAStoreBoundToAnEndedTransactionIsTheWrappedPgxErrorAndNeverFallsBackToThePool(t *testing.T) {
	t.Parallel()
	st, pool := newStore(t, session.Options{})
	st.Save(ctx, "a1", "ana", []byte("x"), time.Now().Add(time.Hour))
	tx, _ := pool.Begin(ctx)
	bound := st.On(tx)
	tx.Rollback(ctx)
	if _, _, err := bound.Load(ctx, "a1"); !errors.Is(err, pgx.ErrTxClosed) || !strings.HasPrefix(err.Error(), "pg/session: load: ") {
		t.Fatalf("Load = %v", err)
	}
	if err := bound.Save(ctx, "a2", "", nil, time.Now()); !errors.Is(err, pgx.ErrTxClosed) {
		t.Fatalf("Save = %v", err)
	}
	if _, err := bound.DeleteOwner(ctx, "ana", ""); !errors.Is(err, pgx.ErrTxClosed) {
		t.Fatalf("DeleteOwner = %v", err)
	}
	if _, found, _ := st.Load(ctx, "a1"); !found {
		t.Fatal("a session was lost")
	}
}

func TestAStoreCanBeBoundToAConnectionInsteadOfATransaction(t *testing.T) {
	t.Parallel()
	st, pool := newStore(t, session.Options{})
	conn, err := pgx.ConnectConfig(ctx, pool.ConnConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	bound := st.On(conn)
	if err := bound.Save(ctx, "a", "", []byte("x"), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, found, err := bound.Load(ctx, "a"); err != nil || !found {
		t.Fatalf("Load on a connection = %v, %v", found, err)
	}
}

func TestOnRefusesANilDBAndSaysWhatToGive(t *testing.T) {
	t.Parallel()
	st, _ := newStore(t, session.Options{})
	defer func() {
		r := fmt.Sprint(recover())
		if !strings.Contains(r, "pg/session.Store.On: db is nil: give the application's transaction") {
			t.Fatalf("panic = %q", r)
		}
	}()
	st.On(nil)
	t.Fatal("On(nil) did not panic")
}

func TestOnRefusesANilPointerInTheInterface(t *testing.T) {
	t.Parallel()
	pool := lazyPool()
	defer pool.Close()
	defer func() {
		if r := fmt.Sprint(recover()); !strings.Contains(r, "pg/session.Store.On: db is nil") {
			t.Fatalf("panic = %q", r)
		}
	}()
	session.New(pool).On((*pg.Pool)(nil))
	t.Fatal("On of a nil pointer did not panic")
}

func TestASessionWithNoDataIsSavedAndRenewedAsEmpty(t *testing.T) {
	t.Parallel()
	st, _ := newStore(t, session.Options{})
	exp := time.Now().Add(time.Hour)
	for _, owner := range []string{"", "ana"} {
		old, id := "old-"+owner, "new-"+owner
		if err := st.Save(ctx, old, owner, nil, exp); err != nil {
			t.Fatalf("Save of nil data: %v", err)
		}
		if ok, err := st.Renew(ctx, old, id, owner, nil, exp); !ok || err != nil {
			t.Fatalf("Renew of nil data = %v, %v", ok, err)
		}
		data, found, err := st.Load(ctx, id)
		if err != nil || !found || len(data) != 0 {
			t.Fatalf("Load = %q, %v, %v; want empty data", data, found, err)
		}
	}
}

func TestDeleteOwnerWithNothingToKeepDeletesTheSessionWithTheEmptyID(t *testing.T) {
	t.Parallel()
	st, _ := newStore(t, session.Options{})
	exp := time.Now().Add(time.Hour)
	st.Save(ctx, "", "ana", []byte("x"), exp)
	st.Save(ctx, "a1", "ana", []byte("y"), exp)
	if n, err := st.DeleteOwner(ctx, "ana", ""); n != 2 || err != nil {
		t.Fatalf("DeleteOwner(ana, \"\") = %d, %v; want 2", n, err)
	}
}

// The advisory lock cannot make a statement see a row committed after the transaction's snapshot,
// so a transaction that keeps one is refused.
func TestOnARepeatableReadTransactionRenewAndDeleteOwnerAreRefused(t *testing.T) {
	t.Parallel()
	st, pool := newStore(t, session.Options{})
	exp := time.Now().Add(time.Hour)
	st.Save(ctx, "a1", "ana", []byte("x"), exp)
	for _, level := range []pg.Isolation{pg.RepeatableRead, pg.Serializable} {
		err := pg.WithTx(ctx, pool, pg.TxOptions{Isolation: level}, func(tx pg.Tx) error {
			_, derr := st.On(tx).DeleteOwner(ctx, "ana", "")
			_, rerr := st.On(tx).Renew(ctx, "a1", "a2", "ana", []byte("y"), exp)
			for _, err := range []error{derr, rerr} {
				if err == nil || !strings.Contains(err.Error(), "the transaction is "+string(level)) || !strings.Contains(err.Error(), "READ COMMITTED") {
					t.Errorf("%s: err = %v; want it to name the level and READ COMMITTED", level, err)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("%s: %v", level, err)
		}
	}
	if _, found, _ := st.Load(ctx, "a1"); !found {
		t.Fatal("a refused call changed the table")
	}
}

// A pool whose database defaults to REPEATABLE READ still renews and revokes, in a READ COMMITTED
// transaction of the Store's own.
func TestAPoolThatDefaultsToRepeatableReadStillRenewsAndRevokes(t *testing.T) {
	t.Parallel()
	_, pool := newStore(t, session.Options{})
	u, err := url.Parse(pool.ConnConfig().ConnString())
	if err != nil {
		t.Skip("BITES_PG_URL is not a URL:", err)
	}
	q := u.Query()
	q.Set("default_transaction_isolation", "repeatable read")
	u.RawQuery = q.Encode()
	strict := pg.Open(bites.NewSecret(u.String()), pg.Options{})
	t.Cleanup(func() { strict.Close() })
	st := session.New(strict)
	exp := time.Now().Add(time.Hour)
	st.Save(ctx, "a1", "ana", []byte("x"), exp)
	if ok, err := st.Renew(ctx, "a1", "a2", "ana", []byte("y"), exp); !ok || err != nil {
		t.Fatalf("Renew = %v, %v", ok, err)
	}
	if n, err := st.DeleteOwner(ctx, "ana", ""); n != 2 || err != nil {
		t.Fatalf("DeleteOwner = %d, %v; want 2", n, err)
	}
}

// A revocation committed in the application's transaction holds the owner until the commit, and a
// renewal of that owner waits for it.
func TestARenewalWaitsForTheApplicationsTransactionThatRevokedTheOwner(t *testing.T) {
	t.Parallel()
	st, pool := newStore(t, session.Options{})
	exp := time.Now().Add(time.Hour)
	st.Save(ctx, "a1", "ana", []byte("x"), exp)
	st.Save(ctx, "b1", "budi", []byte("x"), exp)
	renewed := make(chan bool, 1)
	err := pg.WithTx(ctx, pool, pg.TxOptions{}, func(tx pg.Tx) error {
		if _, err := st.On(tx).DeleteOwner(ctx, "ana", ""); err != nil {
			return err
		}
		// b1 is moved to ana: the owner a renewal locks is the new one too.
		go func() {
			ok, err := st.Renew(ctx, "b1", "b2", "ana", []byte("y"), exp)
			if err != nil {
				t.Error(err)
			}
			renewed <- ok
		}()
		select {
		case ok := <-renewed:
			t.Errorf("the renewal returned (%v) while the revocation was not committed", ok)
		case <-time.After(200 * time.Millisecond):
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if ok := <-renewed; !ok {
		t.Fatal("a renewal of a session the revocation did not end was not kept")
	}
}

// ADR 0098: a table that was dropped, or a bites_migrations further down the search_path, does not
// stand in for the store's own.
func TestCheckRefusesAStoreWhoseTableIsNotInTheCurrentSchema(t *testing.T) {
	t.Parallel()
	st, pool := newStore(t, session.Options{})
	if err := st.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DROP TABLE bites_sessions`); err != nil {
		t.Fatal(err)
	}
	err := st.Check(ctx)
	if err == nil {
		t.Fatal("Check passed with the store's table dropped")
	}
	for _, want := range []string{"the table bites_sessions is not in the schema", `set "pgsession/bites_sessions" at version 1`, "search_path", "bites_migrations"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal %q does not say %q", err, want)
		}
	}
}

func TestCheckDoesNotTakeTheMigrationsTableOfASchemaFurtherDownTheSearchPath(t *testing.T) {
	t.Parallel()
	_, pool := newStore(t, session.Options{})
	var first string
	if err := pool.QueryRow(ctx, `SELECT current_schema()`).Scan(&first); err != nil {
		t.Fatal(err)
	}
	// A schema ahead of the test's own, which has no tables of the store: the migrated ones stay
	// reachable behind it on the search_path, and must not count.
	ahead := first + "_ahead"
	if _, err := pool.Exec(ctx, `CREATE SCHEMA `+ahead); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Exec(context.Background(), `DROP SCHEMA `+ahead+` CASCADE`) })
	u, err := url.Parse(pool.ConnConfig().ConnString())
	if err != nil {
		t.Skip("BITES_PG_URL is not a URL:", err)
	}
	q := u.Query()
	q.Set("search_path", ahead+","+first)
	u.RawQuery = q.Encode()
	other := pg.Open(bites.NewSecret(u.String()), pg.Options{})
	t.Cleanup(func() { other.Close() })
	err = session.New(other).Check(ctx)
	if err == nil || !strings.Contains(err.Error(), "at version 0") {
		t.Fatalf("Check = %v; want the table behind, since the current schema holds none", err)
	}
}

func TestAPasswordChangeEndsTheSessionsOnlyWhenItsTransactionCommitsAndTheCallerStaysSignedIn(t *testing.T) {
	t.Parallel()
	st, pool := newStore(t, session.Options{})
	app := bites.New(bites.Options{Logger: quiet})

	coresession.NewSessions[Login](app, coresession.SessionOptions{Keys: []bites.Key{key(7)}, Store: st})
	app.Public().Post("/login/{user}", func(_ context.Context, in struct {
		S    coresession.Session[Login]
		User string `path:"user"`
	}) (bites.NoContent, error) {
		in.S.Set(Login{UserID: in.User})
		return bites.NoContent{}, nil
	})
	app.Public().Post("/password/{outcome}", func(ctx context.Context, in struct {
		S       coresession.Session[Login]
		Outcome string `path:"outcome"`
	}) (bites.NoContent, error) {
		login, _ := in.S.Get()
		tx, err := pool.Begin(ctx)
		if err != nil {
			return bites.NoContent{}, err
		}
		defer tx.Rollback(ctx)
		// every other session of the owner ends in the transaction; this one is kept by its id, and
		// the Set once the transaction has committed gives it a new id
		if _, err := st.On(tx).DeleteOwner(ctx, login.UserID, in.S.StoreID()); err != nil {
			return bites.NoContent{}, err
		}
		if in.Outcome != "commit" {
			return bites.NoContent{}, nil
		}
		if err := tx.Commit(ctx); err != nil {
			return bites.NoContent{}, err
		}
		in.S.Set(login)
		return bites.NoContent{}, nil
	})
	app.Public().Get("/me", func(_ context.Context, in struct{ S coresession.Session[Login] }) (string, error) {
		if v, ok := in.S.Get(); ok {
			return v.UserID, nil
		}
		return "anonymous", nil
	})
	srv := bitetest.New(t, app)
	login := func() *bitetest.Client {
		c := srv.Fresh()
		c.Post("/login/ana", nil).Expect(204)
		return c
	}
	me := func(c *bitetest.Client) string { return strings.Trim(c.Get("/me").Expect(200).Text(), `"`) }
	laptop, phone := login(), login()
	laptop.Post("/password/rollback", nil).Expect(204)
	if me(phone) != "ana" {
		t.Fatal("the other session ended although the transaction rolled back")
	}
	if me(laptop) != "ana" {
		t.Fatal("the session ended although the transaction rolled back")
	}
	laptop.Post("/password/commit", nil).Expect(204) // the client keeps the new cookie
	if me(phone) != "anonymous" {
		t.Fatal("the other session survived a committed transaction")
	}
	if me(laptop) != "ana" {
		t.Fatal("the caller is not signed in with the new session")
	}
	if n := count(t, pool, "bites_sessions"); n != 1 {
		t.Fatalf("%d rows after the commit; want only the caller's new session", n)
	}
}

func TestTheStoreIsNamedByItsTableSoTwoTablesAreTwoComponents(t *testing.T) {
	t.Parallel()
	pool := lazyPool()
	defer pool.Close()
	if got := session.New(pool).ComponentName(); got != "pgsession/bites_sessions" {
		t.Fatalf("the default table's Store is named %q", got)
	}
	a := session.NewWith(pool, session.Options{Table: "t_a"}).ComponentName()
	b := session.NewWith(pool, session.Options{Table: "t_b"}).ComponentName()
	if a != "pgsession/t_a" || b != "pgsession/t_b" {
		t.Fatalf("Stores are named %q and %q, want pgsession/t_a and pgsession/t_b", a, b)
	}
}

func TestAStoreNeverGivenToManageFailsItsFirstUseSayingToGiveItToManage(t *testing.T) {
	pool := pgtest.Open(t)
	st := session.New(pool) // no pgtest.Migrate: nothing made the table
	_, _, err := st.Load(ctx, "an-id")
	if err == nil || !strings.Contains(err.Error(), "pg/session: load:") || !strings.Contains(err.Error(), "give the Store to app.Manage beside the pool, as app.Manage(db, store)") {
		t.Fatalf("%v", err)
	}
}

func TestPackageMigrationsMatchesStoreMigrationsAndRefusesInvalidTable(t *testing.T) {
	pool := lazyPool()
	defer pool.Close()

	def := session.Migrations()
	wantDef := session.New(pool).Migrations()
	if def.Name != wantDef.Name || len(def.Migrations) != len(wantDef.Migrations) || def.Migrations[0] != wantDef.Migrations[0] {
		t.Fatalf("Migrations() = %+v, want %+v", def, wantDef)
	}
	if empty := session.Migrations(""); empty.Name != def.Name || empty.Migrations[0] != def.Migrations[0] {
		t.Fatalf("Migrations(\"\") = %+v, want %+v", empty, def)
	}
	custom := session.Migrations("custom_sessions")
	wantCustom := session.NewWith(pool, session.Options{Table: "custom_sessions"}).Migrations()
	if custom.Name != wantCustom.Name || custom.Migrations[0] != wantCustom.Migrations[0] {
		t.Fatalf("Migrations(\"custom_sessions\") = %+v, want %+v", custom, wantCustom)
	}
	for name, fn := range map[string]func(){
		"too many":  func() { session.Migrations("a", "b") },
		"bad table": func() { session.Migrations("1bad") },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				r := recover()
				if r == nil || !strings.Contains(fmt.Sprint(r), "session_test.go:") {
					t.Fatalf("recover = %v, want panic naming session_test.go", r)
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

	ext := session.NewWith(pool, session.Options{ExternalSchema: true, Log: quiet})
	if m := ext.Migrations(); m.Name != "" || len(m.Migrations) != 0 {
		t.Fatalf("ExternalSchema Migrations() = %+v, want zero Set", m)
	}
	if err := ext.Check(ctx); err == nil || !strings.Contains(err.Error(), "pg/session") || !strings.Contains(err.Error(), "bites_sessions") {
		t.Fatalf("Check before DDL = %v, want missing table error", err)
	}

	for _, m := range session.Migrations().Migrations {
		if _, err := pool.Exec(ctx, m.SQL); err != nil {
			t.Fatalf("apply migration %d: %v", m.Version, err)
		}
	}

	managed := session.NewWith(pool, session.Options{Log: quiet})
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

	if _, err := pool.Exec(ctx, `ALTER TABLE bites_sessions DROP COLUMN owner`); err != nil {
		t.Fatal(err)
	}
	if err := ext.Check(ctx); err == nil || !strings.Contains(err.Error(), "pg/session") || !strings.Contains(err.Error(), "bites_sessions") || !strings.Contains(err.Error(), "owner") {
		t.Fatalf("Check after dropping owner = %v, want error naming table and owner", err)
	}
}
