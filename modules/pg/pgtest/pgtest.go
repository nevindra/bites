// Package pgtest gives a test of code on package pg a database of its own, a transaction of its own
// and a check of every declaration (ADR 0099). migrate in the examples is the core's package
// github.com/nevindra/bites/migrate.
//
//	func TestCreatingAUserWithATakenEmailIsA409(t *testing.T) {
//		t.Parallel()
//		pool := pgtest.Open(t)                        // a fresh schema of BITES_PG_URL, dropped at the end
//		pgtest.Migrate(t, pool, migrate.FS("app", migrations, "migrations"))
//		db := pgtest.Begin(t, pool)                   // rolled back when the test ends
//		h := &Users{db: db}
//		...
//	}
//
//	func TestEveryDeclarationFitsTheDatabase(t *testing.T) {
//		pool := pgtest.Open(t)
//		pgtest.Migrate(t, pool, migrate.FS("app", migrations, "migrations"))
//		pgtest.Check(t, pool)
//	}
package pgtest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/migrate"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pg/internal/checkhook"
	pgmigrate "github.com/nevindra/bites/modules/pg/migrate"
)

// Open makes a pool on a schema of its own in the database BITES_PG_URL names, so tests that each
// Open run side by side without meeting one another's tables, and drops the schema, with
// everything in it, when the test ends. The pool reaches the schema through its search_path, so
// statements name their tables unqualified as the application's do, and nothing else is on the
// path, so a table the test did not make is an error and never a table of the same name in public
// (public is added only when an extension is installed there, for its types and functions). It has no tables yet: give
// it the app's with Migrate. The test is skipped, saying how to run it, when BITES_PG_URL is not
// set, unless the variable CI is set (a CI run), when the missing variable fails the test so a green run
// cannot have tested no database, and fails when the database cannot be reached.
func Open(t testing.TB) *pg.Pool {
	t.Helper()
	return OpenDatabase(t, nil)
}

// OpenDatabase is Open for the pool of a database other than the default: the pool has
// Options.Database set to db, so Check prepares the declarations bound to db with pg.On, and a
// declaration of another database run on it is an error. A nil db is the default database, which is
// what Open makes. Each call makes a schema of its own in the one BITES_PG_URL, which stands in for
// the second database. A pool of pgtest is not counted when Pool.Check refuses two pools for one
// database.
func OpenDatabase(t testing.TB, db *pg.Database) *pg.Pool {
	t.Helper()
	base := os.Getenv("BITES_PG_URL")
	if base == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("CI is set, so a missing service is a failure and not a skip: " + "BITES_PG_URL names no Postgres, so this test that needs one is skipped; for example BITES_PG_URL=postgres://postgres:pg@127.0.0.1:55433/postgres")
		}
		t.Skip("BITES_PG_URL names no Postgres, so this test that needs one is skipped; for example BITES_PG_URL=postgres://postgres:pg@127.0.0.1:55433/postgres")
	}
	ctx := context.Background()
	var id [8]byte
	if _, err := rand.Read(id[:]); err != nil {
		t.Fatalf("pgtest.Open: %v", err)
	}
	schema := "pgtest_" + hex.EncodeToString(id[:])
	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatalf("pgtest.Open: cannot reach the database BITES_PG_URL names: %v", err)
	}
	// Closed here and opened again to drop the schema: a connection held for each call until the
	// test ends runs a server out of connections.
	defer admin.Close(ctx)
	if _, err := admin.Exec(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatalf("pgtest.Open: making the schema %s: %v", schema, err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		admin, err := pgx.Connect(ctx, base)
		if err == nil {
			defer admin.Close(ctx)
			_, err = admin.Exec(ctx, `DROP SCHEMA IF EXISTS `+schema+` CASCADE`)
		}
		if err != nil {
			t.Errorf("pgtest.Open: dropping the schema %s: %v", schema, err)
		}
	})
	// A table missing from the test's schema must be an error, not a same-named table another run
	// left in public: public is on the path only for the types and functions of an extension that
	// lives there.
	var ext bool
	if err := admin.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_extension e JOIN pg_namespace n ON n.oid = e.extnamespace WHERE n.nspname = 'public')`).Scan(&ext); err != nil {
		t.Fatalf("pgtest.Open: reading the extensions of the database: %v", err)
	}
	pool := pg.Open(bites.NewSecret(withSearchPath(base, schema, ext)), pg.Options{Database: db})
	checkhook.Isolate(pool)
	t.Cleanup(func() { pool.Close() })
	return pool
}

// withSearchPath is the connection string with the server setting search_path = schema: the test's
// own tables alone, so a table it lacks is an error. With public true (an extension is installed in
// public) the path is schema, public, and a same-named table in public would then be reached.
func withSearchPath(conn, schema string, public bool) string {
	value := schema
	if public {
		value += ",public"
	}
	if strings.Contains(conn, "://") {
		if u, err := url.Parse(conn); err == nil {
			q := u.Query()
			q.Set("search_path", value)
			u.RawQuery = q.Encode()
			return u.String()
		}
	}
	return conn + " search_path='" + value + "'"
}

// Migrate runs the migration sets on db and fails the test with the error of the one that does not
// apply, naming its set and version. It is what the app does at start for the sets given to
// app.Manage (the app's own and those of the stores), so a test sees the tables the app has.
func Migrate(t testing.TB, db pg.DB, sets ...migrate.Set) {
	t.Helper()
	if db == nil {
		t.Fatal("pgtest.Migrate: the DB is nil: give the pool of pgtest.Open")
	}
	if err := pgmigrate.Run(context.Background(), db, sets...); err != nil {
		t.Fatal(err)
	}
}

// Begin begins a transaction on db and rolls it back when the test ends, so what the test writes
// is seen by the test alone and never kept: tests that each Begin their own run in parallel with
// t.Parallel on one database. Give the result to the code under test as its pg.DB; a pg.WithTx in that
// code makes a savepoint in it, and a row lock (FOR UPDATE) is allowed, since it is a transaction.
// A statement that fails outside a pg.WithTx aborts the whole transaction, as in Postgres, so the
// statements after it fail: a test that goes on after an expected failure runs the failing
// statement inside pg.WithTx. A db that cannot begin fails the test.
func Begin(t testing.TB, db pg.DB) pg.DB {
	t.Helper()
	if db == nil {
		t.Fatal("pgtest.Begin: the DB is nil: give the test's pool")
	}
	tx, err := db.Begin(context.Background())
	if err != nil {
		t.Fatalf("pgtest.Begin: %v", err)
	}
	t.Cleanup(func() { tx.Rollback(context.Background()) })
	return tx
}

// Check prepares every declaration linked into the test binary against the database db reaches,
// and fails the test with an error that lists every one that does not fit, with the line that
// declared it: what pool.Check does at the start of the app, in a test, so `go test` fails before
// a deploy does. Then it holds every Feed to an index that serves its order (pg.CheckIndexes),
// which pool.Check does not do at start, and fails the test with each that has none and the
// CREATE INDEX to add. One test in each package that declares statements, or one for the app, is
// enough. Give it the pool of pgtest.Open after Migrate, or the transaction of Begin.
func Check(t testing.TB, db pg.DB) {
	t.Helper()
	if db == nil {
		t.Fatal("pgtest.Check: the DB is nil: give the pool of pgtest.Open")
	}
	if err := checkhook.Decls(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	if err := pg.CheckIndexes(context.Background(), db); err != nil {
		t.Fatal(err)
	}
}
