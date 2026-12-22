package migrate

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nevindra/bites/migrate"
)

// ADR 0098 and specs/pgmigrate-run (LockFirst): a Run that starts while another instance's
// transaction has recorded a version and not yet committed waits for it, then finds the version
// applied and goes on. Without the lock it reads no version recorded, applies version 1 again,
// and fails on the other's record once that commits: the run the model gives with LockFirst
// FALSE, played here with the other instance's transaction held open by the test.
func TestARunThatMeetsAnotherInstancesVersionInFlightWaitsAndSucceeds(t *testing.T) {
	u := os.Getenv("BITES_PG_URL")
	if u == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("CI is set, so a missing service is a failure and not a skip: " + "BITES_PG_URL names no Postgres, so this test that needs one is skipped; for example BITES_PG_URL=postgres://postgres:pg@127.0.0.1:55433/postgres")
		}
		t.Skip("BITES_PG_URL names no Postgres, so this test that needs one is skipped; for example BITES_PG_URL=postgres://postgres:pg@127.0.0.1:55433/postgres")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, u)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("m%d_inflight", os.Getpid())
	s := migrate.Set{Name: "test/" + name, Migrations: []migrate.Migration{
		{Version: 1, SQL: `CREATE TABLE ` + name + `_a (n int)`},
		{Version: 2, SQL: `CREATE TABLE ` + name + `_b (n int)`},
	}}
	t.Cleanup(func() {
		pool.Exec(context.Background(), `DELETE FROM `+migrate.Table+` WHERE set_name = $1`, s.Name)
		pool.Exec(context.Background(), `DROP TABLE IF EXISTS `+name+`_a, `+name+`_b`)
		pool.Close()
	})
	if _, err := pool.Exec(ctx, qTable); err != nil {
		t.Fatal(err)
	}
	// The other instance: its step has taken the lock, applied version 1 and recorded it.
	other, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Rollback(ctx)
	for _, q := range []struct {
		sql  string
		args []any
	}{{qLock, []any{lockKey}}, {s.Migrations[0].SQL, nil}, {qRecord, []any{s.Name, 1, s.Migrations[0].Checksum()}}} {
		if _, err := other.Exec(ctx, q.sql, q.args...); err != nil {
			t.Fatal(err)
		}
	}
	done := make(chan error, 1)
	go func() { done <- Run(ctx, pool, s) }()
	time.Sleep(300 * time.Millisecond)
	if err := other.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("a Run that met another instance's version in flight failed: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return after the other instance committed")
	}
	var n int
	pool.QueryRow(ctx, `SELECT count(*) FROM `+migrate.Table+` WHERE set_name = $1`, s.Name).Scan(&n)
	if n != 2 {
		t.Fatalf("%d versions recorded, want 2", n)
	}
}

// ADR 0098 and specs/pgmigrate-run (PollSession): two instances that both found a version marked
// NoTransaction next wait for its session lock with no statement open, so the CREATE INDEX
// CONCURRENTLY of the one that gets it, which waits for every older snapshot, never waits for the
// other. A blocking pg_advisory_lock holds a snapshot, and Postgres ends one of the two with
// "deadlock detected". The test holds the lock until both are waiting.
func TestTwoInstancesAtANoTransactionVersionWaitForItsLockWithNoStatementOpen(t *testing.T) {
	u := os.Getenv("BITES_PG_URL")
	if u == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("CI is set, so a missing service is a failure and not a skip: BITES_PG_URL names no Postgres")
		}
		t.Skip("BITES_PG_URL names no Postgres, so this test that needs one is skipped")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, u)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("m%d_twice", os.Getpid())
	s := migrate.Set{Name: "test/" + name, Migrations: []migrate.Migration{
		{Version: 1, SQL: NoTransaction + "\nCREATE INDEX CONCURRENTLY IF NOT EXISTS " + name + "_idx ON " + name + " (n)"},
	}}
	t.Cleanup(func() {
		pool.Exec(context.Background(), `DELETE FROM `+migrate.Table+` WHERE set_name = $1`, s.Name)
		pool.Exec(context.Background(), `DROP TABLE IF EXISTS `+name)
		pool.Close()
	})
	for _, q := range []string{qTable, `CREATE TABLE ` + name + ` (n int)`} {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	other, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Release()
	if _, err := other.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended($1, 0))`, lockKey); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 2)
	for range 2 {
		go func() { done <- outsideTransaction(ctx, pool, s, s.Migrations[0]) }()
	}
	time.Sleep(300 * time.Millisecond)
	if _, err := other.Exec(ctx, qSessionUnlock, lockKey); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("an instance that waited beside another for a version outside a transaction failed: %v", err)
			}
		case <-time.After(20 * time.Second):
			t.Fatal("outsideTransaction did not return")
		}
	}
	var n int
	pool.QueryRow(ctx, `SELECT count(*) FROM `+migrate.Table+` WHERE set_name = $1`, s.Name).Scan(&n)
	if n != 1 {
		t.Fatalf("%d versions recorded, want 1", n)
	}
}
