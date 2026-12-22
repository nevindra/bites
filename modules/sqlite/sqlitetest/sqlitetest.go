// Package sqlitetest gives a test of code on package sqlite a database of its own, a transaction of
// its own and a check of every declaration (ADR 0122), in the names of modules/pg/pgtest. migrate
// in the examples is the core's package github.com/nevindra/bites/migrate.
//
//	func TestCreatingAUserWithATakenEmailIsA409(t *testing.T) {
//		t.Parallel()
//		pool := sqlitetest.Open(t)                   // a fresh file in t.TempDir()
//		sqlitetest.Migrate(t, pool, migrate.FS("app", migrations, "migrations"))
//		h := &Users{db: pool}
//		...
//	}
//
//	func TestEveryDeclarationFitsTheDatabase(t *testing.T) {
//		pool := sqlitetest.Open(t)
//		sqlitetest.Migrate(t, pool, migrate.FS("app", migrations, "migrations"))
//		sqlitetest.Check(t, pool)
//	}
//
// Unlike pgtest, nothing is skipped and no variable names a server: SQLite is a file, so every
// test has a database of its own.
package sqlitetest

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/nevindra/bites/migrate"
	"github.com/nevindra/bites/modules/sqlite"
	"github.com/nevindra/bites/modules/sqlite/internal/hook"
)

// Open makes a pool on a new database file in t.TempDir(), so tests that each Open run side by
// side without meeting one another's tables, and closes it when the test ends (the folder is
// removed by the testing package). It has no tables yet: give it the app's with Migrate. Its
// Options are sqlite.Options{} but a BusyTimeout of 1 second, so a test that waits on a lock it
// holds itself fails in a second, not five. The file is opened by the first statement; a file
// that cannot be made fails that statement.
func Open(t testing.TB) *sqlite.Pool {
	t.Helper()
	return OpenDatabase(t, nil)
}

// OpenDatabase is Open for the pool of a database other than the default: the pool has
// Options.Database set to db, so Check prepares the declarations bound to db with sqlite.On, and a
// declaration of another database run on it is an error. A nil db is the default database, which is
// what Open makes. Each call makes a file of its own. A pool of sqlitetest is not counted when
// Pool.Check refuses two pools for one database. Give Check the pool, not a transaction of it: a
// transaction does not say which database it is of, so it is checked as the default's.
func OpenDatabase(t testing.TB, db *sqlite.Database) *sqlite.Pool {
	t.Helper()
	pool := sqlite.Open(filepath.Join(t.TempDir(), "test.db"), sqlite.Options{BusyTimeout: time.Second, Database: db})
	hook.Isolate(pool)
	t.Cleanup(func() { pool.Close() })
	if err := pool.QueryRowContext(context.Background(), `SELECT 1`).Err(); err != nil {
		t.Fatalf("sqlitetest.Open: %v", err)
	}
	return pool
}

// Migrate runs the migration sets on db and fails the test with the error of the one that does not
// apply, naming its set and version. It is what the app does at start for the sets given to
// app.Manage (the app's own and those of the stores), so a test sees the tables the app has. db is
// the pool of Open, or the transaction of Begin, in which each version is a savepoint. Give it the
// pool for a version that rebuilds a table: inside a transaction SQLite cannot turn foreign keys
// off, so they stay on, a DROP TABLE fires the ON DELETE of the rows that refer to it, and no
// PRAGMA foreign_key_check is made, unlike what Pool.Migrate does at the start of the app.
func Migrate(t testing.TB, db sqlite.DB, sets ...migrate.Set) {
	t.Helper()
	if db == nil {
		t.Fatal("sqlitetest.Migrate: the DB is nil: give the pool of sqlitetest.Open")
	}
	if err := hook.Migrate(context.Background(), db, sets); err != nil {
		t.Fatal(err)
	}
}

// Begin begins a transaction on db and rolls it back when the test ends, so what the test writes
// is never kept. Give the result to the code under test as its sqlite.DB; a sqlite.WithTx in that code
// makes a savepoint in it. db is the pool of Open.
//
// The transaction is IMMEDIATE, as every read-write transaction of the pool is: it holds the
// database's one write lock until the test ends. A write through the pool itself, or a second
// Begin on it, waits for that lock and fails after the pool's busy timeout (1 second for the pool
// of Open) with sqlite.ErrContention. So code under test is given the transaction, never the pool
// beside it; a test that needs several writers opens a database of its own instead. A db that
// cannot begin fails the test.
func Begin(t testing.TB, db sqlite.DB) sqlite.DB {
	t.Helper()
	b, ok := db.(interface {
		BeginTx(context.Context, *sql.TxOptions) (*sql.Tx, error)
	})
	if !ok {
		t.Fatalf("sqlitetest.Begin: %T cannot begin a transaction: give the pool of sqlitetest.Open", db)
		return nil
	}
	tx, err := b.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("sqlitetest.Begin: %v", err)
	}
	t.Cleanup(func() { tx.Rollback() })
	return tx
}

// Check prepares every declaration linked into the test binary against the database db reaches,
// and fails the test with an error that lists every one that does not fit, with the line that
// declared it, and every table that is not STRICT: what pool.Check does at the start of the app,
// in a test, so `go test` fails before a deploy does. Then it holds every Feed to an index that
// serves its order (sqlite.CheckIndexes), which pool.Check does not do at start, and fails the test
// with each that has none and the CREATE INDEX to add. One test in each package that declares
// statements, or one for the app, is enough. Give it the pool of Open after Migrate, or the
// transaction of Begin.
func Check(t testing.TB, db sqlite.DB) {
	t.Helper()
	if db == nil {
		t.Fatal("sqlitetest.Check: the DB is nil: give the pool of sqlitetest.Open")
	}
	if err := hook.Decls(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	if err := sqlite.CheckIndexes(context.Background(), db); err != nil {
		t.Fatal(err)
	}
}
