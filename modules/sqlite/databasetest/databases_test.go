// Package databasetest holds the tests of an app that reaches two database files. Its declarations
// are linked into this test binary alone, so the pools of the other tests of package sqlite never
// meet a declaration for a database they have no pool for.
package databasetest

import (
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/sqlite"
	"github.com/nevindra/bites/modules/sqlite/jobs"
	"github.com/nevindra/bites/modules/sqlite/session"
	"github.com/nevindra/bites/modules/sqlite/sqlitetest"
)

var Analytics = sqlite.NewDatabase("analytics")

type Account struct {
	ID    int64
	Email string
}

type Visit struct {
	ID   int64
	Path string
}

var (
	findAccounts = sqlite.NewQuery[Account](`SELECT id, email FROM accounts ORDER BY id`)
	findVisits   = sqlite.NewQuery[Visit](`SELECT id, path FROM visits ORDER BY id`, sqlite.On(Analytics))
	visitsTable  = sqlite.NewTable[Visit]("visits", sqlite.On(Analytics))
)

func migrateBoth(t *testing.T, main, analytics *sqlite.Pool) {
	t.Helper()
	ctx := context.Background()
	if _, err := main.ExecContext(ctx, `CREATE TABLE accounts (id INTEGER PRIMARY KEY, email TEXT NOT NULL) STRICT`); err != nil {
		t.Fatal(err)
	}
	if _, err := analytics.ExecContext(ctx, `CREATE TABLE visits (id INTEGER PRIMARY KEY, path TEXT NOT NULL) STRICT`); err != nil {
		t.Fatal(err)
	}
}

func TestTwoDatabasesAreEachPreparedOnTheirOwnPool(t *testing.T) {
	main, analytics := sqlitetest.Open(t), sqlitetest.OpenDatabase(t, Analytics)
	migrateBoth(t, main, analytics)
	sqlitetest.Check(t, main)
	sqlitetest.Check(t, analytics)
	ctx := context.Background()
	if _, err := visitsTable.Insert(ctx, analytics, Visit{ID: 1, Path: "/"}); err != nil {
		t.Fatal(err)
	}
	rows, err := findVisits.All(ctx, analytics)
	if err != nil || len(rows) != 1 || rows[0].Path != "/" {
		t.Fatalf("visits = %v, %v", rows, err)
	}
}

func TestADeclarationRunOnThePoolOfAnotherDatabaseIsAnErrorNamingBoth(t *testing.T) {
	main, analytics := sqlitetest.Open(t), sqlitetest.OpenDatabase(t, Analytics)
	migrateBoth(t, main, analytics)
	ctx := context.Background()
	_, err := findVisits.All(ctx, main)
	if err == nil || !strings.Contains(err.Error(), `the database "analytics"`) || !strings.Contains(err.Error(), "the default database") || !strings.Contains(err.Error(), "databases_test.go:") {
		t.Fatalf("Query on the default pool: %v", err)
	}
	if _, err := findAccounts.All(ctx, analytics); err == nil || !strings.Contains(err.Error(), "the default database") {
		t.Fatalf("Query of the default database on the analytics pool: %v", err)
	}
	if _, err := visitsTable.Insert(ctx, main, Visit{ID: 2, Path: "/x"}); err == nil || !strings.Contains(err.Error(), `"analytics"`) {
		t.Fatalf("Table.Insert on the default pool: %v", err)
	}
	obs := sqlite.Observe(main, func(context.Context, sqlite.Event) {})
	if _, err := findVisits.All(ctx, obs); err == nil || !strings.Contains(err.Error(), `"analytics"`) {
		t.Fatalf("Query on an observed default pool: %v", err)
	}
}

func openRaw(t *testing.T, name string, o sqlite.Options) *sqlite.Pool {
	t.Helper()
	p := sqlite.Open(filepath.Join(t.TempDir(), name+".db"), o)
	t.Cleanup(func() { p.Close() })
	return p
}

func TestADeclarationWhoseDatabaseHasNoPoolIsRefusedAtCheckNamingItsLineAndTheDatabase(t *testing.T) {
	main := openRaw(t, "main", sqlite.Options{})
	if _, err := main.ExecContext(context.Background(), `CREATE TABLE accounts (id INTEGER PRIMARY KEY, email TEXT NOT NULL) STRICT`); err != nil {
		t.Fatal(err)
	}
	err := main.Check(context.Background())
	if err == nil {
		t.Fatal("Check passed with no pool for the analytics database")
	}
	for _, want := range []string{`the database "analytics"`, "databases_test.go:", "no pool is open for it", "Options{Database"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal lacks %q:\n%v", want, err)
		}
	}
}

func TestTwoPoolsForOneDatabaseAreRefusedAtCheck(t *testing.T) {
	main := openRaw(t, "main", sqlite.Options{})
	analytics := openRaw(t, "a1", sqlite.Options{Database: Analytics})
	twin := openRaw(t, "a2", sqlite.Options{Database: Analytics})
	ctx := context.Background()
	migrateBoth(t, main, analytics)
	if _, err := twin.ExecContext(ctx, `CREATE TABLE visits (id INTEGER PRIMARY KEY, path TEXT NOT NULL) STRICT`); err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]*sqlite.Pool{"main": main, "first analytics": analytics} {
		if err := p.Check(ctx); err != nil {
			t.Fatalf("Check of the %s pool: %v", name, err)
		}
	}
	err := twin.Check(ctx)
	if err == nil || !strings.Contains(err.Error(), `two pools are open for the database "analytics"`) {
		t.Fatalf("Check of the second analytics pool: %v", err)
	}
}

func TestAPoolOfASecondDatabaseIsManagedAsASecondaryThatHasNoMigrate(t *testing.T) {
	main := openRaw(t, "main", sqlite.Options{})
	analytics := openRaw(t, "a", sqlite.Options{Database: Analytics})
	migrateBoth(t, main, analytics)
	ctx := context.Background()
	s := analytics.Secondary()
	if _, ok := any(s).(bites.Migrator); ok {
		t.Fatal("a Secondary is a Migrator, so app.Manage would refuse it as a second one")
	}
	if err := main.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.Check(ctx); err != nil || !s.Ready() || s.ComponentName() != "sqlite analytics" {
		t.Fatalf("Check %v, Ready %v, Name %q", err, s.Ready(), s.ComponentName())
	}
	func() {
		defer func() {
			if r := recover(); r == nil || !strings.Contains(r.(error).Error(), "databases_test.go:") {
				t.Fatalf("Secondary on the default pool panicked with %v", r)
			}
		}()
		main.Secondary()
	}()
	if err := s.Close(); err != nil || s.Ready() {
		t.Fatalf("Close %v, Ready %v", err, s.Ready())
	}
}

func TestADatabaseNeedsAUniqueNameAndAnOptionNeedsADatabase(t *testing.T) {
	for name, fn := range map[string]func(){
		"a taken name":      func() { sqlite.NewDatabase("analytics") },
		"an empty name":     func() { sqlite.NewDatabase("") },
		"a name with space": func() { sqlite.NewDatabase("my db") },
		"On(nil)":           func() { sqlite.On(nil) },
		"two On":            func() { sqlite.NewQuery[int64](`SELECT 1`, sqlite.On(Analytics), sqlite.On(Analytics)) },
		"the zero option":   func() { sqlite.NewQuery[int64](`SELECT 1`, sqlite.DeclOption{}) },
	} {
		func() {
			defer func() {
				r := recover()
				err, ok := r.(error)
				if !ok || !strings.Contains(err.Error(), "databases_test.go:") {
					t.Errorf("%s: panicked with %v, which does not name the line", name, r)
				}
			}()
			fn()
		}()
	}
	if (*sqlite.Database)(nil).Name() != "default" || Analytics.Name() != "analytics" {
		t.Error("Name of the default and of analytics")
	}
}

func TestAStoreOnThePoolOfASecondDatabaseHasItsTablesMadeThereByManageAndNotInTheDefaultOne(t *testing.T) {
	main, analytics := sqlitetest.Open(t), sqlitetest.OpenDatabase(t, Analytics)
	migrateBoth(t, main, analytics)
	app := bites.New(bites.Options{Logger: slog.New(slog.DiscardHandler)})
	app.Manage(main, analytics.Secondary(), jobs.New(analytics), session.New(sqlite.Observe(analytics, func(context.Context, sqlite.Event) {})))
	bitetest.New(t, app) // every store's Check has passed, so its tables are there
	for _, table := range []string{"bites_jobs", "bites_sessions"} {
		for pool, want := range map[*sqlite.Pool]int{analytics: 1, main: 0} {
			var n int
			if err := pool.QueryRowContext(context.Background(), `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, table).Scan(&n); err != nil || n != want {
				t.Errorf("tables named %s = %d (%v), want %d", table, n, err, want)
			}
		}
	}
}

func TestAStoreOnASecondDatabaseWhoseSecondaryIsNotManagedIsRefusedAtCheck(t *testing.T) {
	main, analytics := sqlitetest.Open(t), sqlitetest.OpenDatabase(t, Analytics)
	app := bites.New(bites.Options{Logger: slog.New(slog.DiscardHandler)})
	app.Manage(main, session.New(analytics))
	err := app.Check()
	if err == nil || !strings.Contains(err.Error(), "sqlitesession/bites_sessions keeps its tables in the database of") || !strings.Contains(err.Error(), "pool.Secondary()") {
		t.Fatalf("Check = %v; want the store and the Secondary() to give", err)
	}
}

func TestADeclarationRunInATransactionOfAnotherDatabaseIsTheErrorItIsOnThePool(t *testing.T) {
	main, analytics := sqlitetest.Open(t), sqlitetest.OpenDatabase(t, Analytics)
	migrateBoth(t, main, analytics)
	ctx := context.Background()
	// The same table in both files, so only the declaration's database can refuse the row.
	if _, err := main.ExecContext(ctx, `CREATE TABLE visits (id INTEGER PRIMARY KEY, path TEXT NOT NULL) STRICT`); err != nil {
		t.Fatal(err)
	}
	_, onPool := visitsTable.Insert(ctx, main, Visit{ID: 1, Path: "/pool"})
	if onPool == nil {
		t.Fatal("the pool of the default database took a row of the analytics table")
	}
	observed := sqlite.Observe(main, func(context.Context, sqlite.Event) {})
	for name, db := range map[string]sqlite.DB{"the pool": main, "an observed pool": observed} {
		err := sqlite.WithTx(ctx, db, sqlite.TxOptions{}, func(tx sqlite.Tx) error {
			if _, err := visitsTable.Insert(ctx, tx, Visit{ID: 2, Path: "/tx"}); err == nil || err.Error() != onPool.Error() {
				t.Errorf("%s: Table.Insert in a transaction: %v; want %v", name, err, onPool)
			}
			// A savepoint keeps the pool of its transaction.
			return sqlite.WithTx(ctx, tx, sqlite.TxOptions{}, func(tx sqlite.Tx) error {
				if _, err := findVisits.All(ctx, tx); err == nil || !strings.Contains(err.Error(), `"analytics"`) {
					t.Errorf("%s: a Query in a savepoint: %v", name, err)
				}
				_, err := findAccounts.All(ctx, tx)
				return err
			})
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := main.QueryRowContext(ctx, `SELECT count(*) FROM visits`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("the other database's file has %d visits, %v; want 0", n, err)
	}
}
