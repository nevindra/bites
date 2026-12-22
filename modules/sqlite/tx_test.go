package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
)

var (
	addToBalance = NewStatement(`UPDATE accounts SET balance = balance + $1 WHERE id = $2`)
	setBalance   = NewStatement(`UPDATE accounts SET balance = $1 WHERE id = $2`)
)

func TestTxCommitsWhenTheFunctionReturnsNilAndRollsBackOnAnErrorOrAPanic(t *testing.T) {
	t.Parallel()
	db := open(t)
	if err := WithTx(ctx, db, TxOptions{}, func(tx Tx) error {
		_, err := accounts.Insert(ctx, tx, Account{ID: 1, Balance: 10})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	boom := errors.New("boom")
	if err := WithTx(ctx, db, TxOptions{}, func(tx Tx) error {
		accounts.Insert(ctx, tx, Account{ID: 2, Balance: 20})
		return boom
	}); err != boom {
		t.Fatalf("Tx = %v; want the function's error as it is", err)
	}
	func() {
		defer func() { recover() }()
		WithTx(ctx, db, TxOptions{}, func(tx Tx) error {
			accounts.Insert(ctx, tx, Account{ID: 3, Balance: 30})
			panic("in fn")
		})
	}()
	for id, want := range map[int64]bool{1: true, 2: false, 3: false} {
		_, err := findAccount.One(ctx, db, id)
		if (err == nil) != want {
			t.Errorf("account %d: %v; committed should be %v", id, err, want)
		}
	}
	mustContain(t, WithTx(ctx, nil, TxOptions{}, func(Tx) error { return nil }), "the DB is nil")
	mustContain(t, WithTx(ctx, db, TxOptions{}, nil), "the function is nil")
	mustContain(t, WithTx(ctx, struct{ DB }{db}, TxOptions{}, func(Tx) error { return nil }), "cannot begin a transaction", "*sqlite.Pool")
}

func TestTxInsideATransactionIsASavepointThatRollsBackAlone(t *testing.T) {
	t.Parallel()
	db := open(t)
	err := WithTx(ctx, db, TxOptions{}, func(tx Tx) error {
		if _, err := accounts.Insert(ctx, tx, Account{ID: 1, Balance: 1}); err != nil {
			return err
		}
		inner := WithTx(ctx, tx, TxOptions{}, func(tx Tx) error {
			if _, err := accounts.Insert(ctx, tx, Account{ID: 2, Balance: 2}); err != nil {
				return err
			}
			return errors.New("inner fails")
		})
		if inner == nil {
			t.Error("the inner Tx did not fail")
		}
		mustContain(t, WithTx(ctx, tx, TxOptions{ReadOnly: true}, func(Tx) error { return nil }), "inside a transaction, which is a savepoint")
		_, err := accounts.Insert(ctx, tx, Account{ID: 3, Balance: 3})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[int64]bool{1: true, 2: false, 3: true} {
		if _, err := findAccount.One(ctx, db, id); (err == nil) != want {
			t.Errorf("account %d: %v; kept should be %v (only the savepoint's work is rolled back)", id, err, want)
		}
	}
}

func TestTwoTransactionsThatReadThenWriteBothCommitSinceEachBeginsImmediate(t *testing.T) {
	t.Parallel()
	db := open(t)
	if _, err := accounts.Insert(ctx, db, Account{ID: 1, Balance: 0}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Go(func() {
			errs <- WithTx(ctx, db, TxOptions{}, func(tx Tx) error {
				a, err := findAccount.One(ctx, tx, int64(1))
				if err != nil {
					return err
				}
				time.Sleep(2 * time.Millisecond) // another transaction would read the same balance here
				return setBalance.ExecOne(ctx, tx, a.Balance+1, int64(1))
			})
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("a transaction that read then wrote failed: %v (a deferred BEGIN fails the second writer with SQLITE_BUSY)", err)
		}
	}
	a, _ := findAccount.One(ctx, db, int64(1))
	if a.Balance != 8 {
		t.Fatalf("the balance is %d after 8 increments; a lost update means the transactions overlapped", a.Balance)
	}
}

func TestAWriterThatWaitsPastTheBusyTimeoutIsErrContentionAnswering503WithRetryAfter(t *testing.T) {
	t.Parallel()
	db := openWith(t, Options{BusyTimeout: 50 * time.Millisecond})
	if _, err := accounts.Insert(ctx, db, Account{ID: 1, Balance: 0}); err != nil {
		t.Fatal(err)
	}
	holding := make(chan struct{})
	release := make(chan struct{})
	go WithTx(ctx, db, TxOptions{}, func(tx Tx) error {
		close(holding)
		<-release
		return nil
	})
	<-holding
	defer close(release)
	ran := false
	err := WithTx(ctx, db, TxOptions{}, func(tx Tx) error { ran = true; return nil })
	if !errors.Is(err, ErrContention) || ran {
		t.Fatalf("a second writer = %v (fn ran: %v); want ErrContention before fn runs", err, ran)
	}
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	app.Public().Get("/busy", func(context.Context, struct{}) (bites.NoContent, error) { return bites.NoContent{}, err })
	if r := bitetest.New(t, app).Get("/busy"); r.Status != 503 || r.Get("retry-after") != "1" {
		t.Fatalf("the contention answers %d retry-after %q; want a 503 with Retry-After: 1", r.Status, r.Get("retry-after"))
	}
	_, err = addToBalance.Exec(ctx, db, int64(1), int64(1))
	if !errors.Is(err, ErrContention) {
		t.Fatalf("a write outside a transaction = %v; want ErrContention", err)
	}
	mustContain(t, err, "tx_test.go:", "busy timeout")
}

func TestAReadOnlyTransactionDoesNotWaitForAWriterRefusesAWriteAndLeavesItsConnectionWritable(t *testing.T) {
	t.Parallel()
	db := openWith(t, Options{BusyTimeout: 2 * time.Second, MaxConns: 2})
	if _, err := accounts.Insert(ctx, db, Account{ID: 1, Balance: 7}); err != nil {
		t.Fatal(err)
	}
	holding := make(chan struct{})
	release := make(chan struct{})
	writerDone := make(chan error)
	go func() {
		writerDone <- WithTx(ctx, db, TxOptions{}, func(tx Tx) error {
			if err := setBalance.ExecOne(ctx, tx, int64(8), int64(1)); err != nil {
				return err
			}
			close(holding)
			<-release
			return nil
		})
	}()
	<-holding
	start := time.Now()
	var seen int64
	err := WithTx(ctx, db, TxOptions{ReadOnly: true}, func(tx Tx) error {
		a, err := findAccount.One(ctx, tx, int64(1))
		seen = a.Balance
		if err != nil {
			return err
		}
		_, werr := addToBalance.Exec(ctx, tx, int64(1), int64(1))
		if werr == nil || !strings.Contains(werr.Error(), "readonly") {
			t.Errorf("a write in a read-only transaction = %v; want it refused", werr)
		}
		return nil
	})
	if err != nil || seen != 7 || time.Since(start) > time.Second {
		t.Fatalf("a read-only transaction beside a writer: %v, balance %d after %v; want the committed 7 at once", err, seen, time.Since(start))
	}
	close(release)
	if err := <-writerDone; err != nil {
		t.Fatal(err)
	}
	// Every connection of the pool (MaxConns 2) writes again: after a commit, after a panic and
	// after a cancelled context, a read-only transaction leaves no connection with query_only on.
	func() {
		defer func() { recover() }()
		WithTx(ctx, db, TxOptions{ReadOnly: true}, func(tx Tx) error { panic("in fn") })
	}()
	cctx, cancel := context.WithCancel(ctx)
	WithTx(cctx, db, TxOptions{ReadOnly: true}, func(tx Tx) error {
		cancel()
		_, err := findAccount.One(cctx, tx, int64(1))
		return err
	})
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			if err := WithTx(ctx, db, TxOptions{}, func(tx Tx) error {
				time.Sleep(5 * time.Millisecond)
				return addToBalance.ExecOne(ctx, tx, int64(1), int64(1))
			}); err != nil {
				t.Errorf("a write after the read-only transactions: %v", err)
			}
		})
	}
	wg.Wait()
	// The writer can write, and the readers, where the read-only transactions ran, never can.
	for handle, want := range map[*sql.DB]int{db.db: 0, db.rdb: 1} {
		var on int
		if err := handle.QueryRowContext(ctx, `PRAGMA query_only`).Scan(&on); err != nil || on != want {
			t.Errorf("query_only %d (%v); want %d", on, err, want)
		}
	}
}

func TestAFunctionThatEndsItsGoroutineRollsBackItsTransactionAndItsSavepoint(t *testing.T) {
	t.Parallel()
	db := open(t)
	goexit := func(db DB, id int64) {
		done := make(chan struct{})
		go func() {
			defer close(done)
			WithTx(ctx, db, TxOptions{}, func(tx Tx) error {
				if _, err := accounts.Insert(ctx, tx, Account{ID: id}); err != nil {
					t.Error(err)
				}
				runtime.Goexit()
				return nil
			})
		}()
		<-done
	}
	goexit(db, 1)
	// The write lock is free again, or this waits for it past the busy timeout.
	if err := WithTx(ctx, db, TxOptions{}, func(tx Tx) error {
		goexit(tx, 2)
		_, err := accounts.Insert(ctx, tx, Account{ID: 3})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[int64]bool{1: false, 2: false, 3: true} {
		if _, err := findAccount.One(ctx, db, id); (err == nil) != want {
			t.Errorf("account %d: %v; committed should be %v", id, err, want)
		}
	}
}

func TestATransactionWhoseContextEndsBeforeTheCommitSaysSoAndNotThatFnEndedIt(t *testing.T) {
	t.Parallel()
	db := open(t)
	// rolledBack waits until database/sql has ended the transaction of a cancelled context.
	rolledBack := func(tx Tx) {
		for {
			if _, err := tx.ExecContext(context.Background(), `SELECT 1`); errors.Is(err, sql.ErrTxDone) {
				return
			}
			time.Sleep(time.Millisecond)
		}
	}
	for _, nested := range []bool{false, true} {
		c, cancel := context.WithCancel(ctx)
		fn := func(tx Tx) error {
			cancel()
			rolledBack(tx)
			return nil
		}
		var err error
		if nested {
			WithTx(c, db, TxOptions{}, func(tx Tx) error {
				err = WithTx(c, tx, TxOptions{}, fn)
				return err
			})
		} else {
			err = WithTx(c, db, TxOptions{}, fn)
		}
		if !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "must not call Commit") {
			t.Errorf("nested %v: err = %v; want context.Canceled", nested, err)
		}
	}
}

// cutDB is two accounts of 100 and an empty table a long write fills.
func cutDB(t *testing.T) *Pool {
	t.Helper()
	db := open(t)
	if _, err := db.ExecContext(ctx, `INSERT INTO accounts (id, balance) VALUES (1, 100), (2, 100); CREATE TABLE sink (n INTEGER) STRICT`); err != nil {
		t.Fatal(err)
	}
	return db
}

// longWrite does not end in the life of a test: only its context ends it.
const longWrite = `INSERT INTO sink WITH RECURSIVE r(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM r WHERE i < 1000000000) SELECT count(*) FROM r`

func cutShort(t *testing.T, db DB) {
	t.Helper()
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := db.ExecContext(short, longWrite); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the long write: %v; want its context's deadline", err)
	}
}

func balances(t *testing.T, db DB) string {
	t.Helper()
	var s string
	if err := db.QueryRowContext(ctx, `SELECT group_concat(balance, ' ') || ', sink ' || (SELECT count(*) FROM sink) FROM (SELECT balance FROM accounts ORDER BY id)`).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

const (
	debit  = `UPDATE accounts SET balance = balance - 100 WHERE id = 1`
	credit = `UPDATE accounts SET balance = balance + 10 WHERE id = 2`
)

func TestAStatementAfterACutShortWriteInATransactionIsRefusedAndNothingIsKept(t *testing.T) {
	t.Parallel()
	db := cutDB(t)
	rejected := errors.New("rejected")
	err := WithTx(ctx, db, TxOptions{}, func(tx Tx) error {
		if _, err := tx.ExecContext(ctx, debit); err != nil {
			return err
		}
		cutShort(t, tx) // a best-effort step whose failure fn goes on from
		_, err := tx.ExecContext(ctx, credit)
		mustContain(t, err, "rolled back", "nothing of it is kept", "deadline")
		_, err = accounts.Insert(ctx, tx, Account{ID: 3, Balance: 1})
		mustContain(t, err, "rolled back")
		_, err = findAccount.One(ctx, tx, 1)
		mustContain(t, err, "rolled back")
		return rejected
	})
	if err != rejected {
		t.Fatalf("WithTx = %v; want fn's error", err)
	}
	if got := balances(t, db); got != "100 100, sink 0" {
		t.Fatalf("after the transaction: %s; want 100 100, sink 0", got)
	}
}

func TestATransactionWhoseWriteWasCutShortDoesNotCommitAndTheNextOneRuns(t *testing.T) {
	t.Parallel()
	db := cutDB(t)
	err := WithTx(ctx, db, TxOptions{}, func(tx Tx) error {
		if _, err := tx.ExecContext(ctx, debit); err != nil {
			return err
		}
		cutShort(t, tx)
		return nil
	})
	mustContain(t, err, "rolled back")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Commit's error %v is not the deadline that rolled the transaction back", err)
	}
	if got := balances(t, db); got != "100 100, sink 0" {
		t.Fatalf("after the transaction: %s; want 100 100, sink 0", got)
	}
	if err := WithTx(ctx, db, TxOptions{}, func(tx Tx) error {
		_, err := tx.ExecContext(ctx, debit)
		return err
	}); err != nil || balances(t, db) != "0 100, sink 0" {
		t.Fatalf("the next transaction: %v, %s", err, balances(t, db))
	}
}

func TestEveryWaySQLiteRollsATransactionBackRefusesWhatComesAfter(t *testing.T) {
	t.Parallel()
	for name, fail := range map[string]func(t *testing.T, tx Tx){
		"a cut-short query": func(t *testing.T, tx Tx) {
			short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
			defer cancel()
			if _, err := tx.QueryContext(short, longWrite+` RETURNING n`); err == nil {
				t.Fatal("the long write ended")
			}
		},
		"ON CONFLICT ROLLBACK": func(t *testing.T, tx Tx) {
			if _, err := tx.ExecContext(ctx, `INSERT OR ROLLBACK INTO accounts (id, balance) VALUES (2, 0)`); err == nil {
				t.Fatal("a duplicate key was inserted")
			}
		},
		"a savepoint whose write was cut": func(t *testing.T, tx Tx) {
			short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
			defer cancel()
			if err := WithTx(short, tx, TxOptions{}, func(tx Tx) error {
				_, err := tx.ExecContext(short, longWrite)
				return err
			}); err == nil {
				t.Fatal("the long write ended")
			}
		},
		"a prepared statement's cut": func(t *testing.T, tx Tx) {
			st, err := tx.(interface {
				PrepareContext(context.Context, string) (*sql.Stmt, error)
			}).PrepareContext(ctx, longWrite)
			if err != nil {
				t.Fatal(err)
			}
			short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
			defer cancel()
			if _, err := st.ExecContext(short); err == nil {
				t.Fatal("the long write ended")
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := cutDB(t)
			err := WithTx(ctx, db, TxOptions{}, func(tx Tx) error {
				if _, err := tx.ExecContext(ctx, debit); err != nil {
					return err
				}
				st, err := tx.(interface {
					PrepareContext(context.Context, string) (*sql.Stmt, error)
				}).PrepareContext(ctx, credit)
				if err != nil {
					return err
				}
				fail(t, tx)
				_, err = tx.ExecContext(ctx, credit)
				mustContain(t, err, "rolled back")
				_, err = st.ExecContext(ctx)
				mustContain(t, err, "rolled back")
				return nil
			})
			mustContain(t, err, "rolled back")
			if got := balances(t, db); got != "100 100, sink 0" {
				t.Fatalf("after the transaction: %s; want 100 100, sink 0", got)
			}
		})
	}
}

func TestAnInterruptedReadAndAFailedStatementDoNotEndTheTransaction(t *testing.T) {
	t.Parallel()
	db := cutDB(t)
	err := WithTx(ctx, db, TxOptions{}, func(tx Tx) error {
		if _, err := tx.ExecContext(ctx, debit); err != nil {
			return err
		}
		short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
		defer cancel()
		var n int
		if err := tx.QueryRowContext(short, `WITH RECURSIVE r(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM r WHERE i < 1000000000) SELECT count(*) FROM r`).Scan(&n); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("the long read: %v", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO accounts (id, balance) VALUES (2, 0)`); err == nil {
			t.Fatal("a duplicate key was inserted")
		}
		if _, err := tx.ExecContext(short, debit); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("a statement whose context had ended: %v", err)
		}
		_, err := tx.ExecContext(ctx, credit)
		return err
	})
	if err != nil || balances(t, db) != "0 110, sink 0" {
		t.Fatalf("WithTx = %v, %s; want nil and 0 110", err, balances(t, db))
	}
}

func TestAWriteInAReadOnlyTransactionSaysItIsReadOnly(t *testing.T) {
	t.Parallel()
	db := cutDB(t)
	err := WithTx(ctx, db, TxOptions{ReadOnly: true}, func(tx Tx) error {
		_, err := accounts.Insert(ctx, tx, Account{ID: 9})
		return err
	})
	mustContain(t, err, "attempt to write a readonly database", "sqlite.TxOptions{ReadOnly: true}")
}
