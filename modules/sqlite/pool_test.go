package sqlite

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestReadsAreNotStarvedByWritersWaitingForTheOneWriter(t *testing.T) {
	t.Parallel()
	p := openWith(t, Options{MaxConns: 4})
	holder, err := p.BeginTx(ctx, nil) // holds the database's one write lock
	if err != nil {
		t.Fatal(err)
	}
	var writers sync.WaitGroup
	errs := make(chan error, 12)
	for range cap(errs) { // three times as many writers as the pool has readers
		writers.Go(func() {
			_, err := p.ExecContext(ctx, `UPDATE users SET name = name`)
			errs <- err
		})
	}
	time.Sleep(200 * time.Millisecond) // let them queue
	within, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	for range 8 {
		var n int
		if err := p.QueryRowContext(within, `SELECT count(*) FROM users`).Scan(&n); err != nil {
			t.Fatalf("a read beside waiting writers: %v; want it answered at once", err)
		}
	}
	if err := WithTx(within, p, TxOptions{ReadOnly: true}, func(tx Tx) error {
		var n int
		return tx.QueryRowContext(within, `SELECT count(*) FROM users`).Scan(&n)
	}); err != nil {
		t.Fatalf("a read-only transaction beside waiting writers: %v", err)
	}
	if err := holder.Rollback(); err != nil {
		t.Fatal(err)
	}
	writers.Wait()
	for range cap(errs) {
		if err := <-errs; err != nil {
			t.Errorf("a writer that waited: %v", err)
		}
	}
}

func TestAWriteOnThePoolFromInsideItsOwnTransactionIsErrContentionAfterTheBusyTimeoutAndNeverAHang(t *testing.T) {
	t.Parallel()
	for _, busy := range []time.Duration{50 * time.Millisecond, -1} {
		p := openWith(t, Options{BusyTimeout: busy})
		err := WithTx(ctx, p, TxOptions{}, func(Tx) error {
			_, err := accounts.Insert(ctx, p, Account{ID: 1}) // on the pool, not the tx
			if !errors.Is(err, ErrContention) {
				t.Errorf("BusyTimeout %v: an insert on the pool = %v; want ErrContention", busy, err)
			} else {
				mustContain(t, err, "main_test.go:", "run it on the tx")
			}
			_, err = p.ExecContext(ctx, `UPDATE users SET name = name`)
			if !errors.Is(err, ErrContention) {
				t.Errorf("BusyTimeout %v: ExecContext = %v; want ErrContention", busy, err)
			}
			_, err = p.QueryContext(ctx, `UPDATE users SET name = name RETURNING id`)
			if !errors.Is(err, ErrContention) {
				t.Errorf("BusyTimeout %v: QueryContext = %v; want ErrContention", busy, err)
			}
			var id int64
			if err := p.QueryRowContext(ctx, `DELETE FROM users RETURNING id`).Scan(&id); !errors.Is(err, ErrContention) {
				t.Errorf("BusyTimeout %v: QueryRowContext = %v; want ErrContention", busy, err)
			}
			if _, err := p.BeginTx(ctx, nil); !errors.Is(err, ErrContention) {
				t.Errorf("BusyTimeout %v: BeginTx = %v; want ErrContention", busy, err)
			}
			within, cancel := context.WithTimeout(ctx, -time.Second)
			defer cancel()
			if _, err := p.ExecContext(within, `UPDATE users SET name = name`); err == nil {
				t.Errorf("BusyTimeout %v: a write whose context ended was run", busy)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// Every way a use of the writer can end gives its turn back: a pool with no wait for the writer
// (BusyTimeout -1) refuses the next write if one did not.
func TestTheNextWriteRunsAfterEveryWayAWriteCanEnd(t *testing.T) {
	t.Parallel()
	p := openWith(t, Options{BusyTimeout: -1})
	next := func(after string) {
		t.Helper()
		var err error
		for range 200 { // database/sql ends what a context ended on a goroutine of its own
			if _, err = p.ExecContext(ctx, `UPDATE users SET name = name`); !errors.Is(err, ErrContention) {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		if err != nil {
			t.Fatalf("the write after %s: %v", after, err)
		}
	}
	p.ExecContext(ctx, `UPDATE nothing SET x = 1`)
	next("an Exec that failed")
	p.QueryContext(ctx, `UPDATE nothing SET x = 1 RETURNING x`)
	next("a Query that failed")
	p.QueryRowContext(ctx, `UPDATE nothing SET x = 1 RETURNING x`)
	next("a QueryRow that failed")
	var id int64
	p.QueryRowContext(ctx, `UPDATE users SET name = name WHERE id = -1 RETURNING id`).Scan(&id)
	next("a QueryRow with no row")
	ended, cancel := context.WithCancel(ctx)
	cancel()
	p.ExecContext(ended, `UPDATE users SET name = name`)
	p.BeginTx(ended, nil)
	p.QueryRowContext(ended, `DELETE FROM users RETURNING id`)
	next("calls whose context had ended")

	mustInsertUser(t, p, "a@x", "A")
	mustInsertUser(t, p, "b@x", "B")
	rows, err := p.QueryContext(ctx, `UPDATE users SET name = name RETURNING id`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.ExecContext(ctx, `UPDATE users SET name = name`); !errors.Is(err, ErrContention) {
		t.Fatalf("a write while the rows of a write are open = %v; want ErrContention", err)
	}
	rows.Close()
	next("rows closed early")

	cctx, stop := context.WithCancel(ctx)
	rows, err = p.QueryContext(cctx, `UPDATE users SET name = name RETURNING id`)
	if err != nil {
		t.Fatal(err)
	}
	stop()
	next("rows ended by their context")
	rows.Close()

	cctx, stop = context.WithCancel(ctx)
	if _, err := p.BeginTx(cctx, nil); err != nil {
		t.Fatal(err)
	}
	stop()
	next("a transaction ended by its context")

	func() {
		defer func() { recover() }()
		WithTx(ctx, p, TxOptions{}, func(Tx) error { panic("in fn") })
	}()
	next("a transaction whose function panicked")

	tx, err := p.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	tx.Rollback()
	if _, err := p.ExecContext(ctx, `SELECT 1`); err == nil || errors.Is(err, ErrContention) {
		t.Fatalf("a write after Close = %v; want the database closed", err)
	}
}

// database/sql closes a connection that answered driver.ErrBadConn without asking IsValid.
func TestAWriterConnectionDiscardedAsBadGivesItsTurnBack(t *testing.T) {
	t.Parallel()
	p := openWith(t, Options{BusyTimeout: -1})
	if _, err := p.gate.take(ctx); err != nil {
		t.Fatal(err)
	}
	c, err := p.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Raw(func(any) error { return driver.ErrBadConn }); !errors.Is(err, driver.ErrBadConn) {
		t.Fatal(err)
	}
	if _, err := p.ExecContext(ctx, `UPDATE users SET name = name`); err != nil {
		t.Fatalf("the write after the connection was discarded: %v", err)
	}
}

// IsValid gives the turn back, then database/sql closes a connection it answered false for. By
// then another write may hold the turn, which the close leaves with it.
func TestAWriterConnectionHandedBackAsInvalidGivesItsTurnBackOnce(t *testing.T) {
	t.Parallel()
	p := openWith(t, Options{BusyTimeout: -1})
	if _, err := p.gate.take(ctx); err != nil {
		t.Fatal(err)
	}
	raw, err := p.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	var next error
	if err := raw.Raw(func(dc any) error {
		c := dc.(*conn)
		c.bad.Store(true)
		if c.IsValid() {
			t.Error("a bad connection is valid")
		}
		_, next = p.gate.take(ctx) // the write that runs between the two
		c.Close()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if next != nil {
		t.Fatalf("the turn after IsValid: %v", next)
	}
	if _, free := p.gate.try(); free {
		t.Fatal("closing the invalid connection gave back the turn of the write that came after it")
	}
}

func TestACallGivesBackOnlyTheTurnItTook(t *testing.T) {
	t.Parallel()
	g := newWriteGate(0)
	first, err := g.take(ctx)
	if err != nil {
		t.Fatal(err)
	}
	g.release() // its connection came back
	if _, err := g.take(ctx); err != nil {
		t.Fatal(err)
	}
	g.done(first) // late, on the call's error path
	if _, free := g.try(); free {
		t.Fatal("a call gave back the turn of the call after it")
	}
}

func TestAReaderRefusesAWriteAlsoAfterAReadOnlyTransactionEnded(t *testing.T) {
	t.Parallel()
	p := openWith(t, Options{MaxConns: 1})
	refused := func() {
		t.Helper()
		_, err := p.rdb.ExecContext(ctx, `UPDATE users SET name = name`)
		mustContain(t, err, "readonly database")
	}
	refused()
	if err := WithTx(ctx, p, TxOptions{ReadOnly: true}, func(tx Tx) error {
		_, err := countUsers.One(ctx, tx)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	refused()
}

// Not parallel: it counts allocations.
func TestOnlyAStatementThatCanOnlyReadIsGivenToAReader(t *testing.T) {
	for sql, want := range map[string]bool{
		"SELECT 1":            true,
		"  select\n* from t;": true,
		"SELECT 1; -- done":   true,
		"-- users.go\n/* by id */ SELECT id FROM users": true,
		"VALUES (1), (2)":                                         true,
		"EXPLAIN QUERY PLAN DELETE FROM t":                        true,
		"SELECT ';', \"a;b\", `c;`, [d;] FROM t":                  true,
		"SELECT 'DELETE FROM t'":                                  true,
		"WITH a AS (SELECT 1) SELECT * FROM a":                    true,
		"WITH a AS (SELECT replace(x, 'a', 'b') FROM t) SELECT 1": true,
		"WITH a AS (SELECT 'update', deleted FROM t) SELECT 1":    true,
		describePrefix + "DELETE FROM t":                          true,
		"WITH a AS (SELECT 1) UPDATE t SET x = 1 RETURNING x":     false,
		"with a as (select 1) delete from t":                      false,
		"WITH a AS (SELECT 1) INSERT INTO t SELECT * FROM a":      false,
		"WITH a AS (SELECT 1) REPLACE INTO t SELECT * FROM a":     false,
		"INSERT INTO t VALUES (1)":                                false,
		"/* SELECT */ DELETE FROM t":                              false,
		"-- SELECT\nUPDATE t SET x = 1":                           false,
		"SELECT 1; DELETE FROM t":                                 false,
		"SELECT ''; DELETE FROM t":                                false,
		"PRAGMA user_version = 2":                                 false,
		"CREATE TABLE t (x)":                                      false,
		"BEGIN":                                                   false,
		"SELECTED":                                                false,
		"(SELECT 1)":                                              false,
		"":                                                        false,
		"  -- nothing":                                            false,
		"/* open SELECT 1":                                        false,
		"REPLACE INTO t VALUES (1)":                               false,
		"ROLLBACK TO SAVEPOINT a":                                 false,
		"SAVEPOINT a":                                             false,
		"DROP TABLE t":                                            false,
		"VACUUM":                                                  false,
		"ATTACH 'x.db' AS x":                                      false,
		"WITH a AS (SELECT '--') SELECT 1; UPDATE t SET x = 1":    false,
		"WITH a AS (SELECT 1) SELECT 1 FROM a WHERE x = '/*'":     true,
		"SELECT 1 /* ; DELETE FROM t */":                          true,
		"SELECT 1 -- ; DELETE FROM t\n":                           true,
		"SELECT 'it''s; fine'":                                    true,
		"WITH a AS (SELECT 1 AS \"insert\") SELECT \"insert\" FROM a": true,
	} {
		if got := readsOnly(sql); got != want {
			t.Errorf("readsOnly(%q) = %v, want %v", sql, got, want)
		}
	}
	if n := testing.AllocsPerRun(100, func() { readsOnly("WITH a AS (SELECT 'x' FROM t) select * FROM a") }); n != 0 {
		t.Errorf("readsOnly allocates %v times", n)
	}
}

// When ResetSession returns driver.ErrBadConn, database/sql closes the idle connection and retries
// on a fresh one in the same call. Closing the discarded idle connection must not release the
// caller's writeGate turn early while concurrent writers are waiting.
func TestResetSessionErrBadConnKeepsWriterTurnUnderConcurrentWriters(t *testing.T) {
	t.Parallel()
	p := openWith(t, Options{BusyTimeout: 5 * time.Second, SlowQuery: -1})

	// Capture the idle writer *conn and mark it bad while it is idle in freeConn.
	getIdleConn := func() *conn {
		turn, err := p.gate.take(ctx)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := p.db.Conn(ctx)
		if err != nil {
			p.gate.done(turn)
			t.Fatal(err)
		}
		var got *conn
		if err := raw.Raw(func(dc any) error {
			got = dc.(*conn)
			return nil
		}); err != nil {
			raw.Close()
			p.gate.done(turn)
			t.Fatal(err)
		}
		if err := raw.Close(); err != nil {
			p.gate.done(turn)
			t.Fatal(err)
		}
		p.gate.done(turn)
		return got
	}

	// Single deterministic check: ResetSession -> ErrBadConn -> retry -> BeginTx keeps turn held.
	idle := getIdleConn()
	idle.bad.Store(true)
	tx, err := p.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("BeginTx after ResetSession ErrBadConn: %v", err)
	}
	if _, free := p.gate.try(); free {
		tx.Rollback()
		t.Fatal("writeGate turn was released prematurely when ResetSession returned ErrBadConn")
	}
	// A concurrent writer waits on the gate until tx commits, then succeeds cleanly.
	done := make(chan error, 1)
	go func() {
		_, err := p.ExecContext(ctx, `UPDATE users SET name = name`)
		done <- err
	}()
	select {
	case err := <-done:
		tx.Rollback()
		t.Fatalf("concurrent writer finished before tx committed: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("tx.Commit: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("concurrent writer after commit: %v", err)
	}

	// Concurrent stress with -race: repeatedly poison the idle connection while writers contend.
	for range 10 {
		c := getIdleConn()
		c.bad.Store(true)
		var wg sync.WaitGroup
		errs := make(chan error, 6)
		for range 6 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				tx, err := p.BeginTx(ctx, nil)
				if err != nil {
					errs <- err
					return
				}
				if _, err := tx.ExecContext(ctx, `UPDATE users SET name = name`); err != nil {
					tx.Rollback()
					errs <- err
					return
				}
				if err := tx.Commit(); err != nil {
					errs <- err
				}
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatalf("concurrent write failed across ResetSession ErrBadConn retry: %v", err)
		}
	}
}

func TestNilPoolGuardsDoNotPanic(t *testing.T) {
	t.Parallel()
	var p *Pool
	if err := p.Close(); err != nil {
		t.Fatalf("(*Pool)(nil).Close() = %v; want nil", err)
	}
	if p.Ready() {
		t.Fatal("(*Pool)(nil).Ready() = true; want false")
	}
	if p.ComponentName() != "sqlite" {
		t.Fatalf("(*Pool)(nil).ComponentName() = %q; want sqlite", p.ComponentName())
	}
	if got, ok := databaseOf(p); got != nil || ok {
		t.Fatalf("databaseOf((*Pool)(nil)) = (%v, %v); want (nil, false)", got, ok)
	}
	mustContain(t, p.Check(ctx), "the Pool is nil")
	mustContain(t, p.Migrate(ctx), "the Pool is nil")
	if _, err := p.BeginTx(ctx, nil); err == nil {
		t.Fatal("(*Pool)(nil).BeginTx succeeded; want error")
	}
	if _, err := p.ExecContext(ctx, `SELECT 1`); err == nil {
		t.Fatal("(*Pool)(nil).ExecContext succeeded; want error")
	}
	if _, err := p.QueryContext(ctx, `SELECT 1`); err == nil {
		t.Fatal("(*Pool)(nil).QueryContext succeeded; want error")
	}
	if err := p.QueryRowContext(ctx, `SELECT 1`).Scan(new(int)); err == nil {
		t.Fatal("(*Pool)(nil).QueryRowContext.Scan succeeded; want error")
	}
	func() {
		defer func() {
			r := recover()
			if r == nil {
				t.Fatal("(*Pool)(nil).Secondary() did not panic")
			}
			if !strings.Contains(fmt.Sprint(r), "Pool.Secondary") {
				t.Fatalf("(*Pool)(nil).Secondary() panic = %v; want Pool.Secondary", r)
			}
		}()
		_ = p.Secondary()
	}()
}
