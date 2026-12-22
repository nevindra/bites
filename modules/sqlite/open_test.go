package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/migrate"
)

func TestOpenRefusesAnInMemoryDatabaseAnEmptyPathANegativeMaxConnsAndANilObserverNamingTheLine(t *testing.T) {
	t.Parallel()
	for _, path := range []string{":memory:", "file::memory:?cache=shared", "file:app?mode=memory", "", "  "} {
		mustPanic(t, path, func() { Open(path, Options{}) }, "open_test.go:", "sqlite.Open", "in-memory database", "sqlitetest.Open")
	}
	mustPanic(t, "MaxConns", func() { Open("app.db", Options{MaxConns: -1}) }, "open_test.go:", "Options.MaxConns is -1")
	mustPanic(t, "a nil Observer", func() { Open("app.db", Options{Observers: []Observer{func(context.Context, Event) {}, nil}}) }, "open_test.go:", "Options.Observers[1] is nil")
}

func TestAPoolOfAFileThatCannotBeOpenedFailsCheckAndMigrateAndEveryStatementNamingThePath(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "no-such-folder", "app.db")
	p := Open(path, Options{})
	defer p.Close()
	mustContain(t, p.Check(ctx), "sqlite: cannot open the database", path, "does not exist", "SQLite makes the file, not its folder")
	mustContain(t, p.Migrate(ctx, schema), "sqlite: cannot open the database", path)
	_, err := countUsers.One(ctx, p)
	mustContain(t, err, "main_test.go:", "sqlite.NewQuery[int64]", "unable to open database file")
	if p.Ready() {
		t.Fatal("a pool whose file cannot be opened is ready")
	}
	q := Open(filepath.Join(t.TempDir(), "app.db?mode=ro"), Options{})
	defer q.Close()
	mustContain(t, q.Check(ctx), "holds a query or is a URI", "give the path of the file alone")
	mustContain(t, (&Pool{}).Check(ctx), "the Pool is the zero value: make one with sqlite.Open")
}

func TestDurableMakesEveryConnectionSynchronousFull(t *testing.T) {
	t.Parallel()
	for durable, want := range map[bool]string{false: "1", true: "2"} {
		p := openWith(t, Options{Durable: durable})
		var got string
		if err := p.QueryRowContext(ctx, "PRAGMA synchronous").Scan(&got); err != nil || got != want {
			t.Errorf("Durable %v: PRAGMA synchronous = %q, %v; want %q", durable, got, err, want)
		}
	}
}

func TestOpenSetsWhatSQLiteLeavesOffOnEveryConnection(t *testing.T) {
	t.Parallel()
	p := openWith(t, Options{BusyTimeout: 1234 * time.Millisecond})
	for pragma, want := range map[string]string{"foreign_keys": "1", "journal_mode": "wal", "busy_timeout": "1234", "synchronous": "1"} {
		for _, handle := range []*sql.DB{p.db, p.rdb} {
			var got string
			if err := handle.QueryRowContext(ctx, "PRAGMA "+pragma).Scan(&got); err != nil || got != want {
				t.Errorf("PRAGMA %s = %q, %v; want %q", pragma, got, err, want)
			}
		}
	}
	var s string
	err := p.QueryRowContext(ctx, `SELECT "no_such_column" FROM users`).Scan(&s)
	mustContain(t, err, `no such column: "no_such_column"`)
	none := openWith(t, Options{BusyTimeout: -1})
	var busy int
	if err := none.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&busy); err != nil || busy != 0 {
		t.Errorf("a negative BusyTimeout: busy_timeout %d, %v; want 0", busy, err)
	}
	def := open(t)
	if w, r := def.db.Stats().MaxOpenConnections, def.rdb.Stats().MaxOpenConnections; w != 1 || r != max(4, 2*runtime.NumCPU()) {
		t.Errorf("the default pool opens %d writers and %d readers; want 1, and twice the CPUs, at least 4", w, r)
	}
	path := filepath.Join(t.TempDir(), "a #b %20c.db")
	odd := Open(path, Options{})
	defer odd.Close()
	if err := odd.ping(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("a path with # and %% is not opened as given: %v", err)
	}
}

// Not parallel: it narrows the registry of declarations while it runs (withOnly).
func TestAPoolChecksItsDeclarationsAtStartIsReadyAfterwardsAndNotAfterClose(t *testing.T) {
	p := open(t)
	if p.Ready() {
		t.Fatal("a pool is ready before Check")
	}
	var err error
	withOnly(t, []declared{users, findUser}, func() { err = p.Check(ctx) })
	if err != nil {
		t.Fatal(err)
	}
	if !p.Ready() {
		t.Error("the pool is not ready after a Check that passed")
	}
	bad := NewQuery[User](`SELECT id, emial FROM users`)
	withOnly(t, []declared{bad}, func() { err = p.Check(ctx) })
	mustContain(t, err, "open_test.go:", "sqlite.NewQuery[sqlite.User]", "no such column: emial")
	p.Close()
	if p.Ready() {
		t.Error("the pool is ready after Close")
	}
}

func notesSet(name string) migrate.Set {
	return migrate.Set{Name: name, Migrations: []migrate.Migration{
		{Version: 1, SQL: `CREATE TABLE pool_notes (id INTEGER PRIMARY KEY) STRICT`},
		{Version: 2, SQL: `ALTER TABLE pool_notes ADD COLUMN body TEXT; INSERT INTO pool_notes (id, body) VALUES (1000, 'from the migration');`},
	}}
}

func TestAPoolMigratesTheSetsItIsGivenOnceAndRefusesAChangedVersion(t *testing.T) {
	t.Parallel()
	p := open(t)
	set := notesSet("pool-test")
	if err := p.Migrate(ctx, set); err != nil {
		t.Fatal(err)
	}
	if err := p.Migrate(ctx, set); err != nil {
		t.Fatalf("a second Migrate of the same set = %v; want nothing to apply", err)
	}
	if _, err := p.ExecContext(ctx, `INSERT INTO pool_notes (id, body) VALUES (1, 'x')`); err != nil {
		t.Fatalf("the table of the set is not there: %v", err)
	}
	var applied int
	if err := p.QueryRowContext(ctx, `SELECT count(*) FROM `+migrate.Table+` WHERE set_name = 'pool-test'`).Scan(&applied); err != nil || applied != 2 {
		t.Fatalf("%d versions recorded, %v; want 2", applied, err)
	}
	err := p.Migrate(ctx, migrate.Set{Name: "pool-test", Migrations: []migrate.Migration{{Version: 1, SQL: `CREATE TABLE changed (id INTEGER) STRICT`}}})
	mustContain(t, err, "version 1 was changed after it was applied")
	err = p.Migrate(ctx, migrate.Set{Name: "broken", Migrations: []migrate.Migration{{Version: 1, SQL: `CREATE TABLE ok_one (id INTEGER) STRICT`}, {Version: 2, SQL: `CREATE TABLE nope (`}}})
	mustContain(t, err, `set "broken" version 2 failed and was rolled back`)
	if _, err := p.ExecContext(ctx, `INSERT INTO ok_one VALUES (1)`); err != nil {
		t.Fatalf("the version before the one that failed was not kept: %v", err)
	}
	mustContain(t, p.Migrate(ctx, set, set), "two sets are named")
}

// Processes that start together each call Migrate on their own pool of one file, and none fails
// on another's work, even when a migration holds the lock longer than the busy timeout.
func TestPoolsThatMigrateTheSameFileAtTheSameTimeApplyEachVersionOnceAndNoneFails(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "shared.db")
	var pools []*Pool
	for range 4 {
		p := Open(path, Options{BusyTimeout: 20 * time.Millisecond})
		defer p.Close()
		pools = append(pools, p)
	}
	slow := migrate.Set{Name: "together", Migrations: []migrate.Migration{
		{Version: 1, SQL: `CREATE TABLE together (id INTEGER PRIMARY KEY) STRICT; WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 300000) INSERT INTO together SELECT i FROM n;`},
		{Version: 2, SQL: `CREATE TABLE together_b (id INTEGER PRIMARY KEY) STRICT`},
	}}
	errs := make([]error, len(pools))
	var wg sync.WaitGroup
	for i, p := range pools {
		wg.Go(func() { errs[i] = p.Migrate(ctx, slow) })
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("process %d: %v", i, err)
		}
	}
	var applied, rows int
	if err := pools[0].QueryRowContext(ctx, `SELECT count(*) FROM `+migrate.Table+` WHERE set_name = 'together'`).Scan(&applied); err != nil || applied != 2 {
		t.Fatalf("%d versions recorded, %v; want 2, each once", applied, err)
	}
	if err := pools[0].QueryRowContext(ctx, `SELECT count(*) FROM together`).Scan(&rows); err != nil || rows != 300000 {
		t.Fatalf("%d rows, %v; want version 1 applied once", rows, err)
	}
}

// An app that gives the pool and a set to Manage starts migrated and checked, serves /readyz as the
// pool's Ready, and a start whose file cannot be opened is refused naming the pool.
func TestAnAppManagingAPoolAndASetStartsMigratedAndCheckedAndReady(t *testing.T) {
	p := Open(filepath.Join(t.TempDir(), "app.db"), Options{})
	defer p.Close()
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	app.Manage(p, notesSet("pool-app"))
	insert := NewStatement(`INSERT INTO pool_notes (id) VALUES ($1)`) // the Check prepares it, so the set was applied first
	withOnly(t, []declared{insert}, func() {
		srv := bitetest.New(t, app)
		srv.Get("/readyz").Expect(200)
		if !p.Ready() {
			t.Error("the pool is not ready once the app is")
		}
		if err := insert.ExecOne(ctx, p, 1); err != nil {
			t.Fatalf("the app did not migrate its set: %v", err)
		}
	})
}

func TestAnAppWhoseFileCannotBeOpenedRefusesToStartNamingThePoolAndTheCause(t *testing.T) {
	t.Parallel()
	p := Open(filepath.Join(t.TempDir(), "missing", "app.db"), Options{})
	defer p.Close()
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	app.Manage(p, notesSet("pool-down"))
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	err := app.ListenAndServe(ctx, "127.0.0.1:0")
	if err == nil || !strings.Contains(err.Error(), `service "sqlite"`) || !strings.Contains(err.Error(), "sqlite: cannot open the database") {
		t.Fatalf("ListenAndServe = %v; want a refusal that names the pool and that it cannot open the database", err)
	}
}

// ADR 0122, the pool's size: SQLite serves readers beside its one writer, each on a connection,
// and a read waits in part on the file system, so parallel reads gain past the CPUs. This
// measures reads of one row on 1 to 16 connections from 32 goroutines, and logs the reads per
// second; the default is twice the CPUs, at least 4. Run with -v to read the numbers; -short
// skips it.
func TestThePoolSizeIsTwiceTheCPUs(t *testing.T) {
	if testing.Short() {
		t.Skip("a measurement, skipped by -short")
	}
	path := filepath.Join(t.TempDir(), "size.db")
	setup := Open(path, Options{})
	defer setup.Close()
	if err := setup.Migrate(ctx, schema); err != nil {
		t.Fatal(err)
	}
	for i := range 1000 {
		mustInsertUser(t, setup, fmt.Sprintf("size%d@x", i), "size")
	}
	var lines []string
	for _, n := range []int{1, 2, 4, 8, 16} {
		p := Open(path, Options{MaxConns: n, SlowQuery: -1})
		var total int
		var mu sync.Mutex
		deadline := time.Now().Add(300 * time.Millisecond)
		var wg sync.WaitGroup
		for g := range 32 {
			wg.Go(func() {
				count := 0
				for i := g; time.Now().Before(deadline); i++ {
					if _, err := findUser.One(ctx, p, int64(1+i%1000)); err != nil {
						t.Error(err)
						return
					}
					count++
				}
				mu.Lock()
				total += count
				mu.Unlock()
			})
		}
		wg.Wait()
		p.Close()
		lines = append(lines, fmt.Sprintf("%d conns: %d reads/s", n, total*1000/300))
	}
	t.Logf("GOMAXPROCS %d, NumCPU %d: %s", runtime.GOMAXPROCS(0), runtime.NumCPU(), strings.Join(lines, "; "))
}

func TestMigrateOfAnUpToDateDatabaseDoesNotWaitForAWriter(t *testing.T) {
	t.Parallel()
	db := open(t)
	if err := WithTx(ctx, db, TxOptions{}, func(Tx) error {
		c, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		return db.Migrate(c, schema)
	}); err != nil {
		t.Fatalf("Migrate beside a writer = %v; want nil, since every version is recorded", err)
	}
}

func TestOfTwoPoolsOfOneDatabaseCheckedAtOnceOnlyOnePasses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "twin.db")
	for range 5 {
		a, b := Open(path, Options{}), Open(path, Options{})
		errs := make([]error, 2)
		var wg sync.WaitGroup
		for _, p := range []*Pool{a, b} { // open the file one after the other, so neither finds it locked
			if _, err := p.ExecContext(ctx, `PRAGMA user_version`); err != nil {
				t.Fatal(err)
			}
		}
		withOnly(t, nil, func() {
			// Declarations to prepare, so that one Check is still checking when the other asks.
			for i := range 50 {
				NewQuery[int64](fmt.Sprintf(`SELECT %d AS twin_check`, i))
			}
			for i, p := range []*Pool{a, b} {
				wg.Add(1)
				go func() { defer wg.Done(); errs[i] = p.Check(ctx) }()
			}
			wg.Wait()
		})
		a.Close()
		b.Close()
		passed := 0
		for _, err := range errs {
			if err == nil {
				passed++
			} else if !strings.Contains(err.Error(), "two pools are open") {
				t.Fatalf("Check = %v", err)
			}
		}
		if passed > 1 {
			t.Fatal("both pools of one database passed Check")
		}
	}
}
