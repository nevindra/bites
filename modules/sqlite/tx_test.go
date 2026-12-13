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
	conns := make([]*sql.Conn, 2)
	for i := range conns {
		c, err := db.db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		conns[i] = c
		var on int
		if err := c.QueryRowContext(ctx, `PRAGMA query_only`).Scan(&on); err != nil || on != 0 {
			t.Errorf("connection %d has query_only %d (%v); want 0", i, on, err)
		}
	}
	for _, c := range conns {
		c.Close()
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
