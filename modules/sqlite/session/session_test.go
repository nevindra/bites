package session_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/job"
	"github.com/nevindra/bites/modules/sqlite"
	"github.com/nevindra/bites/modules/sqlite/session"
	"github.com/nevindra/bites/modules/sqlite/sqlitetest"
	coresession "github.com/nevindra/bites/session"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

var ctx = context.Background()

// newStore returns a Store on a database file of its own to the test (sqlitetest.Open), with its
// table made.
func newStore(t *testing.T, o session.Options) (*session.Store, *sqlite.Pool) {
	t.Helper()
	pool := sqlitetest.Open(t)
	if o.Log == nil {
		o.Log = quiet
	}
	st := session.NewWith(pool, o)
	sqlitetest.Migrate(t, pool, st.Migrations())
	return st, pool
}

// testQueries are the tests' own reads of the table, declared on first use as the Store's are, so
// the test that links the package without making a Store sees no declaration of bites_sessions.
type testQueries struct {
	countRows, countByHash *sqlite.Query[int64]
	firstHash              *sqlite.Query[[]byte]
	storedExpiry, indexes  *sqlite.Query[string]
}

var tq = sync.OnceValue(func() testQueries {
	return testQueries{
		countRows:    sqlite.NewQuery[int64](`SELECT count(*) FROM bites_sessions`),
		countByHash:  sqlite.NewQuery[int64](`SELECT count(*) FROM bites_sessions WHERE id_hash = $1`),
		firstHash:    sqlite.NewQuery[[]byte](`SELECT id_hash FROM bites_sessions LIMIT 1`),
		storedExpiry: sqlite.NewQuery[string](`SELECT expires FROM bites_sessions LIMIT 1`),
		indexes:      sqlite.NewQuery[string](`SELECT name FROM sqlite_schema WHERE type = 'index' AND tbl_name = 'bites_sessions' AND sql IS NOT NULL ORDER BY name`),
	}
})

func count(t *testing.T, db sqlite.DB) int {
	t.Helper()
	n, err := tq().countRows.One(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	return int(n)
}

// saveMany saves n sessions in one transaction, so a test of the sweep does not pay a commit each.
func saveMany(t *testing.T, st *session.Store, pool *sqlite.Pool, prefix, owner string, n int, expires time.Time) {
	t.Helper()
	err := sqlite.WithTx(ctx, pool, sqlite.TxOptions{}, func(tx sqlite.Tx) error {
		for i := range n {
			if err := st.On(tx).Save(ctx, fmt.Sprint(prefix, i), owner, []byte("x"), expires); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func key(b byte) bites.Key { return bites.Key(bytes.Repeat([]byte{b}, 32)) }

// This test must stay the first of the package and not parallel: it runs before any other test has
// made a Store, which is what a program that links the package and never calls New is.
func TestAProgramThatLinksThePackageButMakesNoStorePassesCheckOnADatabaseWithoutTheTable(t *testing.T) {
	pool := sqlitetest.Open(t)
	sqlitetest.Check(t, pool)
	if err := pool.Check(ctx); err != nil {
		t.Fatalf("Pool.Check of a program that made no Store = %v", err)
	}
	// Once a Store is made, its statements are declared and the same database fails the check.
	session.New(pool)
	if err := pool.Check(ctx); err == nil || !strings.Contains(err.Error(), "no such table: bites_sessions") || !strings.Contains(err.Error(), "session.go:") {
		t.Fatalf("Pool.Check after New on a database without the table = %v; want the Store's statements refused", err)
	}
}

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

func TestASessionSavedWithNoDataIsLoadedAsEmptyData(t *testing.T) {
	t.Parallel()
	st, _ := newStore(t, session.Options{})
	for _, data := range [][]byte{nil, {}} {
		if err := st.Save(ctx, "empty", "", data, time.Now().Add(time.Hour)); err != nil {
			t.Fatalf("Save of %#v: %v", data, err)
		}
		got, found, err := st.Load(ctx, "empty")
		if err != nil || !found || got == nil || len(got) != 0 {
			t.Fatalf("Load after saving %#v = %#v, %v, %v; want empty data, found", data, got, found, err)
		}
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

func TestTheExpiryIsStoredAsUTCTextToTheMillisecond(t *testing.T) {
	t.Parallel()
	st, pool := newStore(t, session.Options{})
	at := time.Date(2030, 5, 6, 14, 7, 8, 123456789, time.FixedZone("WIB", 7*3600))
	if err := st.Save(ctx, "a", "", []byte("x"), at); err != nil {
		t.Fatal(err)
	}
	got, err := tq().storedExpiry.One(ctx, pool)
	if err != nil || got != "2030-05-06T07:07:08.123Z" {
		t.Fatalf("expires is stored as %q (%v); want 2030-05-06T07:07:08.123Z", got, err)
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

func TestAnOwnerWithANulByteOrInvalidUTF8IsStoredAsGivenAndFoundByTheSameBytes(t *testing.T) {
	t.Parallel()
	st, _ := newStore(t, session.Options{})
	exp := time.Now().Add(time.Hour)
	for _, owner := range []string{"a\x00b", "\xff\xfe"} {
		if err := st.Save(ctx, "s-"+owner, owner, []byte("x"), exp); err != nil {
			t.Fatalf("Save with owner %q: %v", owner, err)
		}
	}
	if n, err := st.DeleteOwner(ctx, "a", ""); n != 0 || err != nil {
		t.Fatalf("the owner %q was found by its prefix before the NUL: %d, %v", "a\x00b", n, err)
	}
	for _, owner := range []string{"a\x00b", "\xff\xfe"} {
		if n, err := st.DeleteOwner(ctx, owner, ""); n != 1 || err != nil {
			t.Fatalf("DeleteOwner(%q) = %d, %v; want 1", owner, n, err)
		}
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
	saveMany(t, st, pool, "dead", "ana", 2500, time.Now().Add(-time.Minute))
	st.Save(ctx, "live1", "", []byte("x"), time.Now().Add(time.Hour))
	st.Save(ctx, "live2", "ana", []byte("x"), time.Now().Add(time.Hour))
	n, err := st.Sweep(ctx)
	if err != nil || n != 2500 {
		t.Fatalf("Sweep = %d, %v; want 2500 (more than one batch)", n, err)
	}
	if live := count(t, pool); live != 2 {
		t.Fatalf("%d rows left; want the 2 live ones", live)
	}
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
	for count(t, pool) != 0 {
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

func TestSweepsOfSeveralStoresAtOnceTakeTheWriteLockInTurnAndDeleteEachRowOnce(t *testing.T) {
	t.Parallel()
	st, pool := newStore(t, session.Options{})
	saveMany(t, st, pool, "dead", "", 3000, time.Now().Add(-time.Minute))
	var wg sync.WaitGroup
	var total atomic.Int32
	for range 4 {
		wg.Go(func() {
			n, err := session.New(pool).Sweep(ctx)
			if err != nil {
				t.Error(err)
			}
			total.Add(int32(n))
		})
	}
	wg.Wait()
	if total.Load() != 3000 {
		t.Fatalf("the sweeps deleted %d rows between them; want 3000", total.Load())
	}
}

func TestTheSessionIdIsNotStoredInTheClear(t *testing.T) {
	t.Parallel()
	st, pool := newStore(t, session.Options{})
	st.Save(ctx, "secret-session-id", "", []byte("payload"), time.Now().Add(time.Hour))
	if n, err := tq().countByHash.One(ctx, pool, []byte("secret-session-id")); err != nil || n != 0 {
		t.Fatalf("the raw id is a key in the table: %d, %v", n, err)
	}
	id, err := tq().firstHash.One(ctx, pool)
	if err != nil || len(id) != 32 || bytes.Contains(id, []byte("secret")) {
		t.Fatalf("the key is %x (%v), not a SHA-256", id, err)
	}
}

func TestMigrationsIsTheSetOfTheStrictTableAndItsIndexesAndItsVersionOneRunsAgainOnIt(t *testing.T) {
	t.Parallel()
	st, pool := newStore(t, session.Options{})
	s := st.Migrations()
	if err := s.Check(); err != nil || s.Name != "sqlitesession/bites_sessions" || s.Version() != 1 {
		t.Fatalf("Migrations() is %q at version %d (%v)", s.Name, s.Version(), err)
	}
	if _, err := pool.ExecContext(ctx, s.Migrations[0].SQL); err != nil {
		t.Fatalf("version 1 run again on its table: %v", err)
	}
	for _, want := range []string{"CREATE TABLE IF NOT EXISTS", "id_hash BLOB NOT NULL PRIMARY KEY", ") STRICT;", "WHERE owner IS NOT NULL"} {
		if !strings.Contains(s.Migrations[0].SQL, want) {
			t.Errorf("version 1 lacks %q:\n%s", want, s.Migrations[0].SQL)
		}
	}
	idx, err := tq().indexes.All(ctx, pool)
	if err != nil || strings.Join(idx, ",") != "bites_sessions_expires_idx,bites_sessions_owner_idx" {
		t.Fatalf("the indexes of the table are %v (%v); want the expires and the owner index", idx, err)
	}
}

func TestEveryStatementOfTheStoreFitsTheTableItsMigrationsMake(t *testing.T) {
	t.Parallel()
	_, pool := newStore(t, session.Options{})
	sqlitetest.Check(t, pool)
}

// ADR 0098: Check refuses a table its Migrations were not run for, naming what to give app.Manage.
func TestCheckRefusesATableBehindItsMigrations(t *testing.T) {
	t.Parallel()
	pool := sqlitetest.Open(t)
	st := session.New(pool)
	err := st.Check(ctx)
	if err == nil {
		t.Fatal("Check passed on a database without its table")
	}
	for _, want := range []string{`set "sqlitesession/bites_sessions"`, "at version 0", "needs version 1", "app.Manage beside the sqlite.Pool"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal %q does not say %q", err, want)
		}
	}
	sqlitetest.Migrate(t, pool, st.Migrations())
	if err := st.Check(ctx); err != nil {
		t.Fatalf("Check on a table at its version: %v", err)
	}
}

// ADR 0079: the Store is a Component. Given to Manage beside the pool, the app makes the table at
// start, checks it and sweeps it on the app's clock, with nothing run by hand.
func TestAStoreGivenToManageBesideItsPoolHasItsTableMadeAndIsSwept(t *testing.T) {
	t.Parallel()
	pool := sqlitetest.Open(t)
	st := session.NewWith(pool, session.Options{SweepEvery: time.Minute, Log: quiet})
	clk := bitetest.NewClock()
	app := bites.New(bites.Options{Clock: clk, Logger: quiet})
	app.Manage(pool, st)
	bitetest.New(t, app)
	// Expired for the app's clock after two minutes, live for the machine's for years.
	if err := st.Save(ctx, "a", "", []byte("x"), clk.Now().Add(90*time.Second)); err != nil {
		t.Fatal(err)
	}
	for range 100 {
		clk.Advance(time.Minute)
		time.Sleep(20 * time.Millisecond)
		if count(t, pool) == 0 {
			return
		}
	}
	t.Fatal("the app did not sweep a row that expired on the app's clock")
}

func TestAStoreErrorIsWrappedWithTheOperation(t *testing.T) {
	t.Parallel()
	st := session.New(sqlitetest.Open(t)) // no table
	_, _, err := st.Load(ctx, "x")
	if err == nil || !strings.HasPrefix(err.Error(), "sqlite/session: load: ") {
		t.Fatalf("Load on a missing table = %v", err)
	}
	if err := st.Save(ctx, "x", "", nil, time.Now()); err == nil || !strings.HasPrefix(err.Error(), "sqlite/session: save: ") {
		t.Fatalf("Save = %v", err)
	}
	if _, err := st.Touch(ctx, "x", time.Now()); err == nil || !strings.HasPrefix(err.Error(), "sqlite/session: touch: ") {
		t.Fatalf("Touch = %v", err)
	}
	if err := st.Delete(ctx, "x"); err == nil || !strings.HasPrefix(err.Error(), "sqlite/session: delete: ") {
		t.Fatalf("Delete = %v", err)
	}
	if _, err := st.DeleteOwner(ctx, "o", ""); err == nil || !strings.HasPrefix(err.Error(), "sqlite/session: delete owner: ") {
		t.Fatalf("DeleteOwner = %v", err)
	}
	if _, err := st.Sweep(ctx); err == nil || !strings.HasPrefix(err.Error(), "sqlite/session: sweep: ") {
		t.Fatalf("Sweep = %v", err)
	}
}

func TestNewAndNewWithRefuseABadArgumentAndSayWhatToChange(t *testing.T) {
	t.Parallel()
	pool := sqlitetest.Open(t)
	for _, c := range []struct {
		name string
		make func()
		want string
	}{
		{"a nil db", func() { session.New(nil) }, "sqlite/session.New: db is nil: give the application's pool, the *sqlite.Pool that sqlite.Open(path, sqlite.Options{}) returns"},
		{"a nil db with options", func() { session.NewWith(nil, session.Options{}) }, "sqlite/session.NewWith: db is nil"},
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
	app.Public().Post("/logout", func(_ context.Context, in struct{ S coresession.Session[Login] }) (bites.NoContent, error) {
		in.S.Clear()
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
		t.Fatal("the sessions were not kept in SQLite")
	}
	if n := count(t, pool); n != 3 {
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

	// Clear deletes the row: a copy of the cookie taken before the sign-out opens nothing.
	other := login("citra")
	var jar []string
	for _, ck := range other.Cookies() {
		jar = append(jar, ck.Name+"="+ck.Value)
	}
	stolen := srv.Fresh().WithHeader("Cookie", strings.Join(jar, "; "))
	if me(stolen) != "citra" {
		t.Fatal("the copied cookie did not open the session before the sign-out")
	}
	other.Post("/logout", nil).Expect(204)
	if me(stolen) != "anonymous" {
		t.Fatal("a copy of the cookie opened a session that was cleared")
	}
	if n := count(t, pool); n != 1 {
		t.Fatalf("%d rows after the sign-out; want budi's alone", n)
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
	app := bites.New(bites.Options{Clock: clk, Logger: quiet})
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

func TestExpiryIsJudgedOnTheAppClockNotSQLitesClock(t *testing.T) {
	t.Parallel()
	st, pool := newStore(t, session.Options{})
	actx, clk := appCtx(t) // 2026-01-01: long before the machine's now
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
	if ok, err := st.Touch(actx, "a", clk.Now().Add(time.Hour)); ok || err != nil {
		t.Fatalf("Touch brought back a session expired on the app's clock: %v, %v", ok, err)
	}
	if n := count(t, pool); n != 1 {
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

	tx, err := pool.BeginTx(ctx, nil)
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
	if err := tx.Rollback(); err != nil {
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

	err = sqlite.WithTx(ctx, pool, sqlite.TxOptions{}, func(tx sqlite.Tx) error {
		if n, err := st.On(tx).DeleteOwner(ctx, "ana", "a1"); err != nil || n != 2 {
			return fmt.Errorf("DeleteOwner = %d, %v", n, err)
		}
		if err := st.On(tx).Delete(ctx, "b1"); err != nil {
			return err
		}
		if ok, err := st.On(tx).Touch(ctx, "a1", exp.Add(time.Hour)); err != nil || !ok {
			return fmt.Errorf("Touch in the transaction = %v, %v", ok, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{"a1": true, "a2": false, "a3": false, "b1": false} {
		if _, found, _ := st.Load(ctx, id); found != want {
			t.Fatalf("after commit, %s found = %v; want %v", id, found, want)
		}
	}
}

func TestACallOnAStoreBoundToAnEndedTransactionIsTheWrappedErrTxDoneAndNeverFallsBackToThePool(t *testing.T) {
	t.Parallel()
	st, pool := newStore(t, session.Options{})
	st.Save(ctx, "a1", "ana", []byte("x"), time.Now().Add(time.Hour))
	tx, err := pool.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	bound := st.On(tx)
	tx.Rollback()
	if _, _, err := bound.Load(ctx, "a1"); !errors.Is(err, sql.ErrTxDone) || !strings.HasPrefix(err.Error(), "sqlite/session: load: ") {
		t.Fatalf("Load = %v", err)
	}
	if err := bound.Save(ctx, "a2", "", nil, time.Now()); !errors.Is(err, sql.ErrTxDone) {
		t.Fatalf("Save = %v", err)
	}
	if _, err := bound.DeleteOwner(ctx, "ana", ""); !errors.Is(err, sql.ErrTxDone) {
		t.Fatalf("DeleteOwner = %v", err)
	}
	if _, found, _ := st.Load(ctx, "a1"); !found {
		t.Fatal("a session was lost")
	}
}

func TestAWriteOnThePoolWhileABoundTransactionIsOpenWaitsAndFailsWithContention(t *testing.T) {
	t.Parallel()
	st, pool := newStore(t, session.Options{})
	tx, err := pool.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := st.On(tx).Save(ctx, "in-tx", "", []byte("x"), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	err = st.Save(ctx, "on-pool", "", []byte("x"), time.Now().Add(time.Hour))
	if !errors.Is(err, sqlite.ErrContention) || !strings.HasPrefix(err.Error(), "sqlite/session: save: ") {
		t.Fatalf("a write on the pool beside an open transaction = %v; want sqlite.ErrContention", err)
	}
}

func TestOnRefusesANilDBAndSaysWhatToGive(t *testing.T) {
	t.Parallel()
	st, _ := newStore(t, session.Options{})
	defer func() {
		r := fmt.Sprint(recover())
		if !strings.Contains(r, "sqlite/session.Store.On: db is nil: give the application's transaction") {
			t.Fatalf("panic = %q", r)
		}
	}()
	st.On(nil)
	t.Fatal("On(nil) did not panic")
}

var errRollback = errors.New("roll back")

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
		err := sqlite.WithTx(ctx, pool, sqlite.TxOptions{}, func(tx sqlite.Tx) error {
			// every other session of the owner ends in the transaction; this one is kept by its id,
			// and the Set once the transaction has committed gives it a new id
			if _, err := st.On(tx).DeleteOwner(ctx, login.UserID, in.S.StoreID()); err != nil {
				return err
			}
			if in.Outcome != "commit" {
				return errRollback
			}
			return nil
		})
		if errors.Is(err, errRollback) {
			return bites.NoContent{}, nil
		}
		if err != nil {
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
	if n := count(t, pool); n != 1 {
		t.Fatalf("%d rows after the commit; want only the caller's new session", n)
	}
}

func TestTheStoreIsNamedByItsModuleAndTable(t *testing.T) {
	t.Parallel()
	if got := session.New(sqlitetest.Open(t)).ComponentName(); got != "sqlitesession/bites_sessions" {
		t.Fatalf("the Store is named %q", got)
	}
}

func TestAStoreNeverGivenToManageFailsItsFirstUseSayingToGiveItToManage(t *testing.T) {
	t.Parallel()
	st := session.New(sqlitetest.Open(t)) // no sqlitetest.Migrate: nothing made the table
	_, _, err := st.Load(ctx, "an-id")
	if err == nil || !strings.Contains(err.Error(), "sqlite/session: load:") || !strings.Contains(err.Error(), "give the Store to app.Manage beside the pool, as app.Manage(db, store)") {
		t.Fatalf("%v", err)
	}
}

var analytics = sqlite.NewDatabase("analytics")

// keepPools opens a pool for each database and leaves it open: a Check refuses a declaration whose
// database has no pool, and the statements of a Store stay declared for the rest of the binary.
// Neither connects, so neither makes a file.
var keepPools = sync.OnceFunc(func() {
	path := filepath.Join(os.TempDir(), "bites-never-opened.db")
	sqlite.Open(path, sqlite.Options{})
	sqlite.Open(path, sqlite.Options{Database: analytics})
})

func TestAStoreOnThePoolOfASecondDatabaseKeepsItsSessionsThere(t *testing.T) {
	keepPools()
	pool := sqlite.Open(filepath.Join(t.TempDir(), "analytics.db"), sqlite.Options{Database: analytics})
	t.Cleanup(func() { pool.Close() })
	st := session.New(pool)
	if err := pool.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := st.Check(ctx); err == nil || !strings.Contains(err.Error(), `in the database "analytics"`) || !strings.Contains(err.Error(), "pool.Secondary()") {
		t.Fatalf("Check of a table not made = %v; want how to make it on a second database", err)
	}
	if err := pool.Migrate(ctx, st.Migrations()); err != nil {
		t.Fatal(err)
	}
	if err := st.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if err := pool.Check(ctx); err != nil {
		t.Fatalf("the pool's Check of the Store's statements: %v", err)
	}
	if err := st.Save(ctx, "id", "ann", []byte("d"), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if data, ok, err := st.Load(ctx, "id"); err != nil || !ok || string(data) != "d" {
		t.Fatalf("Load = %q, %v, %v", data, ok, err)
	}
	if n, err := st.DeleteOwner(ctx, "ann", ""); err != nil || n != 1 {
		t.Fatalf("DeleteOwner = %d, %v", n, err)
	}
}

func TestAnExpiryPastTheYear9999DoesNotReadAsExpired(t *testing.T) {
	t.Parallel()
	st, _ := newStore(t, session.Options{})
	far := time.Date(12000, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := st.Save(ctx, "id", "ann", []byte("d"), far); err != nil {
		t.Fatal(err)
	}
	if ok, err := st.Touch(ctx, "id", far); err != nil || !ok {
		t.Fatalf("Touch = %v, %v", ok, err)
	}
	if ok, err := st.Renew(ctx, "id", "id2", "ann", []byte("d"), far); err != nil || !ok {
		t.Fatalf("Renew = %v, %v", ok, err)
	}
	for _, id := range []string{"id", "id2"} {
		if _, ok, err := st.Load(ctx, id); err != nil || !ok {
			t.Errorf("Load(%s) = %v, %v; want the session", id, ok, err)
		}
	}
	if n, err := st.Sweep(ctx); err != nil || n != 0 {
		t.Errorf("Sweep = %d, %v; want nothing expired", n, err)
	}
}

func TestNewAndOnRefuseANilPointerInTheInterface(t *testing.T) {
	t.Parallel()
	refused := func(name string, fn func()) {
		defer func() {
			if p := recover(); p == nil || !strings.Contains(fmt.Sprint(p), "nil") || !strings.Contains(fmt.Sprint(p), "sqlite.Open") && !strings.Contains(fmt.Sprint(p), "sqlite.WithTx") {
				t.Errorf("%s with a nil pointer: panic %v", name, p)
			}
		}()
		fn()
	}
	refused("New", func() { session.New((*sqlite.Pool)(nil)) })
	refused("NewWith", func() { session.NewWith((*sqlite.Pool)(nil), session.Options{}) })
	refused("On", func() { session.New(sqlitetest.Open(t)).On((*sql.Tx)(nil)) })
}

func TestDeleteOwnerWithAnEmptyKeepDeletesTheSessionWhoseIDIsEmptyToo(t *testing.T) {
	t.Parallel()
	st, _ := newStore(t, session.Options{})
	exp := time.Now().Add(time.Hour)
	st.Save(ctx, "", "ana", []byte("x"), exp)
	st.Save(ctx, "a1", "ana", []byte("y"), exp)
	if n, err := st.DeleteOwner(ctx, "ana", ""); n != 2 || err != nil {
		t.Fatalf("DeleteOwner keeping none = %d, %v; want 2", n, err)
	}
	if _, found, _ := st.Load(ctx, ""); found {
		t.Fatal(`the session whose id is "" survived`)
	}
}
