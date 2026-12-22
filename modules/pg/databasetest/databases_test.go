// Package databasetest holds the tests of an app that reaches two databases. Its declarations are
// linked into this test binary alone, so the pools of the other tests of package pg never meet a
// declaration for a database they have no pool for.
package databasetest

import (
	"context"
	"log/slog"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pg/cache"
	"github.com/nevindra/bites/modules/pg/idempotency"
	"github.com/nevindra/bites/modules/pg/jobs"
	"github.com/nevindra/bites/modules/pg/pgtest"
	"github.com/nevindra/bites/modules/pg/ratelimit"
	"github.com/nevindra/bites/modules/pg/session"
)

var Analytics = pg.NewDatabase("analytics")

type Account struct {
	ID    int64
	Email string
}

type Visit struct {
	ID   int64
	Path string
}

var (
	findAccounts = pg.NewQuery[Account](`SELECT id, email FROM accounts ORDER BY id`)
	findVisits   = pg.NewQuery[Visit](`SELECT id, path FROM visits ORDER BY id`, pg.On(Analytics))
	countVisits  = pg.NewQuery[int64](`SELECT count(*) FROM visits`, pg.On(Analytics))
	visitsTable  = pg.NewTable[Visit]("visits", pg.On(Analytics))
)

func migrateBoth(t *testing.T, main, analytics *pg.Pool) {
	t.Helper()
	ctx := context.Background()
	if _, err := main.Exec(ctx, `CREATE TABLE accounts (id bigint PRIMARY KEY, email text NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := analytics.Exec(ctx, `CREATE TABLE visits (id bigint PRIMARY KEY, path text NOT NULL)`); err != nil {
		t.Fatal(err)
	}
}

func TestTwoDatabasesAreEachPreparedOnTheirOwnPool(t *testing.T) {
	main, analytics := pgtest.Open(t), pgtest.OpenDatabase(t, Analytics)
	migrateBoth(t, main, analytics)
	pgtest.Check(t, main)      // accounts only: visits is not in this schema, and is not asked for
	pgtest.Check(t, analytics) // visits only
	ctx := context.Background()
	if _, err := visitsTable.Insert(ctx, analytics, Visit{ID: 1, Path: "/"}); err != nil {
		t.Fatal(err)
	}
	rows, err := findVisits.All(ctx, analytics)
	if err != nil || len(rows) != 1 || rows[0].Path != "/" {
		t.Fatalf("visits = %v, %v", rows, err)
	}
	if _, err := findAccounts.All(ctx, main); err != nil {
		t.Fatal(err)
	}
}

func TestADeclarationRunOnThePoolOfAnotherDatabaseIsAnErrorNamingBoth(t *testing.T) {
	main, analytics := pgtest.Open(t), pgtest.OpenDatabase(t, Analytics)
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
	tx := pgtest.Begin(t, main)
	if _, err := countVisits.One(ctx, tx); err == nil || !strings.Contains(err.Error(), `"analytics"`) {
		t.Fatalf("Query in a transaction of the default pool: %v", err)
	}
	err = pg.WithTx(ctx, observed(main), pg.TxOptions{}, func(tx pg.Tx) error {
		_, err := countVisits.One(ctx, tx)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), `"analytics"`) {
		t.Fatalf("Query in a pg.WithTx of an observed default pool: %v", err)
	}
}

func observed(db pg.DB) pg.DB { return pg.Observe(db, func(context.Context, pg.Event) {}) }

// openRaw is a pool of this package's own, which Check counts, on a schema of its own.
func openRaw(t *testing.T, schema string, o pg.Options) *pg.Pool {
	t.Helper()
	base := os.Getenv("BITES_PG_URL")
	if base == "" {
		t.Skip("BITES_PG_URL names no Postgres, so this test is skipped")
	}
	ctx := context.Background()
	c, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	if _, err := c.Exec(ctx, `CREATE SCHEMA IF NOT EXISTS `+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c, err := pgx.Connect(context.Background(), base)
		if err == nil {
			c.Exec(context.Background(), `DROP SCHEMA IF EXISTS `+schema+` CASCADE`)
			c.Close(context.Background())
		}
	})
	p := pg.Open(bites.NewSecret(withSchema(base, schema)), o)
	t.Cleanup(func() { p.Close() })
	return p
}

func TestADeclarationWhoseDatabaseHasNoPoolIsRefusedAtCheckNamingItsLineAndTheDatabase(t *testing.T) {
	main := openRaw(t, "dbt_nopool", pg.Options{})
	if _, err := main.Exec(context.Background(), `CREATE TABLE accounts (id bigint PRIMARY KEY, email text NOT NULL)`); err != nil {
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
	main := openRaw(t, "dbt_twin_main", pg.Options{})
	analytics := openRaw(t, "dbt_twin_a1", pg.Options{Database: Analytics})
	twin := openRaw(t, "dbt_twin_a2", pg.Options{Database: Analytics})
	ctx := context.Background()
	migrateBoth(t, main, analytics)
	if _, err := twin.Exec(ctx, `CREATE TABLE visits (id bigint PRIMARY KEY, path text NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]*pg.Pool{"main": main, "first analytics": analytics} {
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
	main := openRaw(t, "dbt_sec_main", pg.Options{})
	analytics := openRaw(t, "dbt_sec_a", pg.Options{Database: Analytics})
	migrateBoth(t, main, analytics)
	ctx := context.Background()
	s := analytics.Secondary()
	if err := main.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := any(s).(bites.Migrator); ok {
		t.Fatal("a Secondary is a Migrator, so app.Manage would refuse it as a second one")
	}
	if err := s.Check(ctx); err != nil || !s.Ready() || s.ComponentName() != "pg analytics" {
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
		"a taken name":      func() { pg.NewDatabase("analytics") },
		"an empty name":     func() { pg.NewDatabase("") },
		"a name with space": func() { pg.NewDatabase("my db") },
		"On(nil)":           func() { pg.On(nil) },
		"two On":            func() { pg.NewQuery[int64](`SELECT 1`, pg.On(Analytics), pg.On(Analytics)) },
		"the zero option":   func() { pg.NewQuery[int64](`SELECT 1`, pg.DeclOption{}) },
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
	if (*pg.Database)(nil).Name() != "default" || Analytics.Name() != "analytics" {
		t.Error("Name of the default and of analytics")
	}
}

func TestAStoreOnThePoolOfASecondDatabaseHasItsTablesMadeThereByManageAndNotInTheDefaultOne(t *testing.T) {
	main, analytics := pgtest.Open(t), pgtest.OpenDatabase(t, Analytics)
	migrateBoth(t, main, analytics)
	app := bites.New(bites.Options{Logger: slog.New(slog.DiscardHandler)})
	app.Manage(main, analytics.Secondary(),
		cache.New(analytics), idempotency.New(analytics), jobs.New(analytics),
		ratelimit.New(analytics), session.New(observed(analytics)))
	bitetest.New(t, app) // every store's Check has passed, so its tables are there
	ctx := context.Background()
	for _, table := range []string{cache.DefaultTable, idempotency.DefaultTable, jobs.DefaultTable, "bites_ratelimit", "bites_sessions"} {
		for _, at := range []struct {
			pool *pg.Pool
			want bool
		}{{analytics, true}, {main, false}} {
			var there bool
			if err := at.pool.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, table).Scan(&there); err != nil {
				t.Fatal(err)
			}
			if there != at.want {
				t.Errorf("%s in its own schema = %v, want %v", table, there, at.want)
			}
		}
	}
}

func TestAStoreOnASecondDatabaseWhoseSecondaryIsNotManagedIsRefusedAtCheck(t *testing.T) {
	main, analytics := pgtest.Open(t), pgtest.OpenDatabase(t, Analytics)
	app := bites.New(bites.Options{Logger: slog.New(slog.DiscardHandler)})
	app.Manage(main, session.New(analytics))
	err := app.Check()
	if err == nil || !strings.Contains(err.Error(), "pgsession/bites_sessions keeps its tables in the database of") || !strings.Contains(err.Error(), "pool.Secondary()") {
		t.Fatalf("Check = %v; want the store and the Secondary() to give", err)
	}
}

// withSchema is conn, a URL or key=value text, with its search_path set to schema.
func withSchema(conn, schema string) string {
	if u, err := url.Parse(conn); err == nil && strings.Contains(conn, "://") {
		q := u.Query()
		q.Set("search_path", schema)
		u.RawQuery = q.Encode()
		return u.String()
	}
	return conn + " search_path=" + schema
}
