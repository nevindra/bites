package sqlitetest

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nevindra/bites/modules/sqlite"
)

// Exists fails the test unless the declared query finds at least one row for args. The query is
// one the test declares at package level, so sqlitetest.Check holds it to the database like any other:
//
//	var userByEmail = sqlite.NewQuery[User](`SELECT id, email, name FROM users WHERE email = $1`)
//
//	sqlitetest.Exists(t, db, userByEmail, "ana@example.test")
func Exists[T any](t testing.TB, db sqlite.DB, q *sqlite.Query[T], args ...any) {
	t.Helper()
	if n, ok := rows(t, db, q, args); ok && n == 0 {
		t.Fatalf("sqlitetest.Exists: the query found no row%s: the row was expected to be there", withArgs(len(args)))
	}
}

// Missing fails the test if the declared query finds a row for args, saying how many it found.
func Missing[T any](t testing.TB, db sqlite.DB, q *sqlite.Query[T], args ...any) {
	t.Helper()
	if n, ok := rows(t, db, q, args); ok && n > 0 {
		t.Fatalf("sqlitetest.Missing: the query found %d row(s)%s: no row was expected", n, withArgs(len(args)))
	}
}

// Rows fails the test unless the declared query finds exactly want rows for args, saying how many
// it found. A query of one count(*) column is read with One as usual; Rows counts the rows a query
// returns.
func Rows[T any](t testing.TB, db sqlite.DB, q *sqlite.Query[T], want int, args ...any) {
	t.Helper()
	if n, ok := rows(t, db, q, args); ok && n != want {
		t.Fatalf("sqlitetest.Rows: the query found %d row(s)%s, want %d", n, withArgs(len(args)), want)
	}
}

func rows[T any](t testing.TB, db sqlite.DB, q *sqlite.Query[T], args []any) (int, bool) {
	t.Helper()
	if q == nil {
		t.Fatal("sqlitetest: the query is nil: give a query declared with sqlite.NewQuery")
		return 0, false
	}
	got, err := q.All(context.Background(), db, args...)
	if err != nil {
		t.Fatalf("sqlitetest: %v", err)
		return 0, false
	}
	return len(got), true
}

// withArgs says how many arguments were given, never their values, which may be private.
func withArgs(n int) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprintf(" for its %d argument(s)", n)
}

// Insert inserts a row of the factory, with the overrides applied, and returns it as stored; a
// failure fails the test with the error. It is Factory.Insert for a test, which would otherwise
// write the check of the error each time.
func Insert[T any](t testing.TB, db sqlite.DB, f *sqlite.Factory[T], overrides ...func(*T)) T {
	t.Helper()
	if f == nil {
		t.Fatal("sqlitetest.Insert: the factory is nil: give one made with sqlite.NewFactory")
		var zero T
		return zero
	}
	v, err := f.Insert(context.Background(), db, overrides...)
	if err != nil {
		t.Fatalf("sqlitetest.Insert: %v", err)
	}
	return v
}

// Statements runs fn with a DB that counts the statements run through it, and fails the test
// unless they are want, listing each declaration that ran and how many times. It is the guard
// against a list that asks the database once for each row it shows:
//
//	sqlitetest.Statements(t, db, 2, func(db sqlite.DB) {
//		srv := bitetest.New(t, newApp(&Orders{db: db}))
//		srv.Do(bitetest.Request{Method: "GET", Target: "/orders"})
//	})
//
// The count is of statements that reached the database from the DB fn was given, including those
// of a transaction begun on it; the savepoints sqlite.WithTx makes are not counted. Statements run
// through another DB are not. fn may run requests concurrently.
func Statements(t testing.TB, db sqlite.DB, want int, fn func(db sqlite.DB)) {
	t.Helper()
	if db == nil || fn == nil {
		t.Fatal("sqlitetest.Statements: give the test's DB and the function whose statements are counted")
	}
	var mu sync.Mutex
	var events []sqlite.Event
	fn(sqlite.Observe(db, func(_ context.Context, e sqlite.Event) {
		mu.Lock()
		events = append(events, e)
		mu.Unlock()
	}))
	if len(events) == want {
		return
	}
	type group struct {
		what  string
		n     int
		total time.Duration
	}
	var groups []*group
	byWhat := map[string]*group{}
	for _, e := range events {
		what := e.Where
		if what == "" {
			what = e.Verb + " (not declared with sqlite)"
		}
		g := byWhat[what]
		if g == nil {
			g = &group{what: what}
			byWhat[what] = g
			groups = append(groups, g)
		}
		g.n++
		g.total += e.Duration
	}
	var b strings.Builder
	fmt.Fprintf(&b, "sqlitetest.Statements: %d statements ran, want %d", len(events), want)
	for _, g := range groups {
		fmt.Fprintf(&b, "\n\t%d x %s (%s in all)", g.n, g.what, g.total.Round(time.Microsecond))
	}
	t.Fatal(b.String())
}

// CheckSeed holds seeds to the rule that makes them safe to run on a database that already has
// their rows: it runs them twice, in a transaction it rolls back before it returns, and fails the
// test when the second run fails or leaves any table with more rows than the first left, naming
// the table and both counts. It counts the rows of every table of the database, not their
// values, so a seed that rewrites a row differently each run is not seen. Run it on a database
// the migrations made, as the test's:
//
//	func TestTheSeedsAreSafeToRunAgain(t *testing.T) { sqlitetest.CheckSeed(t, pool, seedPlans, seedAdmin) }
func CheckSeed(t testing.TB, db sqlite.DB, seeds ...sqlite.SeedFunc) {
	t.Helper()
	ctx := context.Background()
	b, ok := db.(interface {
		BeginTx(context.Context, *sql.TxOptions) (*sql.Tx, error)
	})
	if !ok {
		t.Fatalf("sqlitetest.CheckSeed: %T cannot begin a transaction: give the pool of sqlitetest.Open", db)
		return
	}
	tx, err := b.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("sqlitetest.CheckSeed: %v", err)
		return
	}
	defer tx.Rollback() // now, not when the test ends: the transaction holds the database's write lock
	if err := sqlite.Seed(ctx, tx, seeds...); err != nil {
		t.Fatalf("sqlitetest.CheckSeed: the first run failed: %v", err)
		return
	}
	first, err := countRows(ctx, tx)
	if err != nil {
		t.Fatalf("sqlitetest.CheckSeed: %v", err)
		return
	}
	if err := sqlite.Seed(ctx, tx, seeds...); err != nil {
		t.Fatalf("sqlitetest.CheckSeed: the second run failed, so the seeds are not safe to run again: %v", err)
		return
	}
	second, err := countRows(ctx, tx)
	if err != nil {
		t.Fatalf("sqlitetest.CheckSeed: %v", err)
		return
	}
	var grew []string
	for _, c := range second {
		for _, f := range first {
			if f.table == c.table && c.n > f.n {
				grew = append(grew, fmt.Sprintf("%s has %d rows after the first run and %d after the second", c.table, f.n, c.n))
			}
		}
	}
	if len(grew) > 0 {
		t.Fatalf("sqlitetest.CheckSeed: the seeds are not safe to run again, since a second run added rows:\n\t%s\nwrite each insert as INSERT ... ON CONFLICT DO NOTHING, or look the row up before inserting it", strings.Join(grew, "\n\t"))
		return
	}
}

type tableCount struct {
	table string
	n     int64
}

func countRows(ctx context.Context, db sqlite.DB) ([]tableCount, error) {
	rs, err := db.QueryContext(ctx, `SELECT name FROM sqlite_schema WHERE type = 'table' AND name NOT LIKE 'sqlite\_%' ESCAPE '\' ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("listing the tables: %w", err)
	}
	var names []string
	for rs.Next() {
		var n string
		if err := rs.Scan(&n); err != nil {
			rs.Close()
			return nil, err
		}
		names = append(names, n)
	}
	rs.Close()
	if err := rs.Err(); err != nil {
		return nil, fmt.Errorf("listing the tables: %w", err)
	}
	out := make([]tableCount, 0, len(names))
	for _, n := range names {
		var c int64
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM "`+strings.ReplaceAll(n, `"`, `""`)+`"`).Scan(&c); err != nil {
			return nil, fmt.Errorf("counting the rows of %s: %w", n, err)
		}
		out = append(out, tableCount{n, c})
	}
	return out, nil
}
