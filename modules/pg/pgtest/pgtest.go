// Package pgtest gives a test of code on package pg a transaction of its own and a check of every
// declaration (ADR 0099).
//
//	func TestCreatingAUserWithATakenEmailIsA409(t *testing.T) {
//		t.Parallel()
//		db := pgtest.Begin(t, pool) // rolled back when the test ends
//		h := &Users{db: db}
//		...
//	}
//
//	func TestEveryDeclarationFitsTheDatabase(t *testing.T) { pgtest.Check(t, pool) }
package pgtest

import (
	"context"
	"testing"

	"github.com/nevindra/bites/modules/pg"
)

// Begin begins a transaction on db and rolls it back when the test ends, so what the test writes
// is seen by the test alone and never kept: tests that each Begin their own run in parallel with
// t.Parallel on one database. Give the result to the code under test as its pg.DB; a pg.Tx in that
// code makes a savepoint in it, and a row lock (FOR UPDATE) is allowed, since it is a transaction.
// A statement that fails outside a pg.Tx aborts the whole transaction, as in Postgres, so the
// statements after it fail: a test that goes on after an expected failure runs the failing
// statement inside pg.Tx. A db that cannot begin fails the test.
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

// Check runs pg.Check on db and fails the test with its error, which lists every declaration that
// does not fit the database with the line that declared it. One test in each package that
// declares statements, or one for the app, is enough: Check reads every declaration linked into
// the test binary.
func Check(t testing.TB, db pg.DB) {
	t.Helper()
	if err := pg.Check(context.Background(), db); err != nil {
		t.Fatal(err)
	}
}
