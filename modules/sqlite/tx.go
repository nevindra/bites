package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"sync/atomic"
)

// TxOptions says what a transaction sqlite.WithTx begins is. The zero TxOptions is a read-write
// transaction, which is what most transactions are. SQLite runs every transaction serializable,
// so there is no isolation level to choose, and modules/pg's Isolation has no counterpart here.
type TxOptions struct {
	// ReadOnly makes the transaction refuse every write (PRAGMA query_only), and begins it
	// deferred, so it never waits for a writer and reads one snapshot of the database; false is a
	// read-write transaction, begun IMMEDIATE.
	ReadOnly bool
}

// Tx is a transaction in progress: what WithTx gives its function, and what Pool.BeginTx returns
// (a *sql.Tx is one, and so is one wrapped by Observe; in an app with a second database the Tx of
// WithTx is not a *sql.Tx, since it also holds its pool's database). It is a DB, so every declaration runs on
// it, sqlite/session's Store.On takes it and a job is enqueued on it, and it is what sqlite/jobs'
// Job.Complete and Job.Fence take. A *Pool and a *sql.Conn have no Commit, so they are not one and
// do not compile there. Inside WithTx do not call Commit or Rollback: WithTx does, and reports a
// function that did. Its zero value is nil, which every function that takes a Tx refuses.
type Tx interface {
	DB
	// Commit commits the transaction; call it only on a Tx you began with Pool.BeginTx.
	Commit() error
	// Rollback rolls the transaction back, and does nothing but return sql.ErrTxDone after it
	// ended, so it is safe to defer; call it only on a Tx you began with Pool.BeginTx.
	Rollback() error
}

// WithTx runs fn in a transaction and commits it when fn returns nil:
//
//	err := sqlite.WithTx(ctx, h.db, sqlite.TxOptions{}, func(tx sqlite.Tx) error {
//		acct, err := findAccount.One(ctx, tx, id)
//		if err != nil {
//			return err
//		}
//		_, err = accounts.Update(ctx, tx, acct.Debit(amount))
//		return err
//	})
//
// Every statement fn runs goes through tx. A read-write transaction begins IMMEDIATE: it takes
// the database's one write lock at BEGIN, waiting up to Options.BusyTimeout for another writer, so
// what fn reads is not changed by another connection before fn writes, and the transaction never
// fails halfway for a lock. That is what a row lock is for in modules/pg, and SQLite has none. A
// write lock not had in time is ErrContention, a 503 with Retry-After, before fn runs.
//
// When db is already a transaction (the tx of an outer WithTx, or the transaction of
// sqlitetest.Begin), WithTx makes a savepoint, so a failure of fn rolls back fn's work alone. When fn
// returns an error, panics or ends its goroutine with runtime.Goexit, the transaction is rolled
// back, and the error is returned or the panic goes on. A ctx that ends rolls the transaction back
// too (database/sql does), and the error then errors.Is ctx.Err(). A commit that fails returns its error, translated as a statement's: a deferred
// foreign key is a *ConstraintError. WithTx never runs fn again.
//
// SQLite rolls the whole transaction back, not the one statement, for a write cut short by its
// context, a full disk, an I/O error, no memory, ON CONFLICT ROLLBACK and RAISE(ROLLBACK). Every
// later statement in it, and the commit, is then an error saying so: return it, and run the whole
// transaction again. A read cut short does not end the transaction. A declaration bound to another
// database (On) is refused in tx as it is on the pool.
//
// db is a *sqlite.Pool, a Tx, or one of them wrapped by Observe; another DB is an error saying so.
// Options other than the zero TxOptions on a db that is already a transaction are an error, since
// a savepoint takes the transaction's own.
func WithTx(ctx context.Context, db DB, opts TxOptions, fn func(tx Tx) error) (err error) {
	where := callerWhere() + " sqlite.WithTx"
	if db == nil {
		return fmt.Errorf("sqlite: %s: the DB is nil: give the pool, or the tx of an outer sqlite.WithTx", where)
	}
	if fn == nil {
		return fmt.Errorf("sqlite: %s: the function is nil: give the function whose statements run in the transaction", where)
	}
	base, wrap := unwrap(db)
	var begin func(context.Context, *sql.TxOptions) (*sql.Tx, error)
	var pool *Pool
	switch b := base.(type) {
	case Tx:
		if opts != (TxOptions{}) {
			return fmt.Errorf("sqlite: %s: TxOptions %+v were given for a transaction inside a transaction, which is a savepoint and keeps the outer one's access: give sqlite.TxOptions{} here, and the options to the outer sqlite.WithTx", where, opts)
		}
		return savepoint(ctx, db.(Tx), where, fn)
	case *Pool:
		begin, pool = b.BeginTx, b
	case *sql.Conn:
		begin = b.BeginTx
	default:
		return fmt.Errorf("sqlite: %s: %T cannot begin a transaction: give the *sqlite.Pool, or the tx of sqlite.WithTx", where, base)
	}
	tx, err := begin(ctx, &sql.TxOptions{ReadOnly: opts.ReadOnly})
	if err != nil {
		return translate(err, where+": begin", "BEGIN")
	}
	// returned stays false when fn panics or calls runtime.Goexit; a deferred call runs for both.
	returned := false
	defer func() {
		if !returned {
			tx.Rollback()
		}
	}()
	err = fn(wrap(held(tx, pool)))
	returned = true
	if err != nil {
		tx.Rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		tx.Rollback()
		if errors.Is(err, sql.ErrTxDone) {
			if ctx.Err() != nil {
				return endedByContext(ctx, where)
			}
			return endedByFn(where, err)
		}
		return translate(err, where+": commit", "COMMIT")
	}
	return nil
}

// unwrap is the DB under the Observe wrappers of db, and the function that wraps a transaction in
// them again, so the transaction WithTx begins on an observed pool is observed too.
func unwrap(db DB) (DB, func(Tx) Tx) {
	var fns []Observer
	for {
		o, ok := observedOf(db)
		if !ok {
			break
		}
		fns = append(fns, o.fn)
		db = o.DB
	}
	return db, func(tx Tx) Tx {
		for i := len(fns) - 1; i >= 0; i-- {
			tx = &observedTx{observed{DB: tx, fn: fns[i]}}
		}
		return tx
	}
}

// endedByContext is the error of a transaction database/sql rolled back because its context ended,
// which it can do after fn has returned nil and before the commit.
func endedByContext(ctx context.Context, where string) error {
	return fmt.Errorf("sqlite: %s: the context ended before the commit, so database/sql rolled the transaction back: %w", where, ctx.Err())
}

// endedByFn is the error of a transaction that was no longer open when WithTx came to end it.
func endedByFn(where string, err error) error {
	return fmt.Errorf("sqlite: %s: the transaction was already ended when fn returned: fn must not call Commit or Rollback on tx, since WithTx commits when fn returns nil and rolls back when it returns an error: remove the call: %w", where, err)
}

var savepoints atomic.Uint64

// savepoint runs fn inside a savepoint of the transaction outer, and gives fn outer itself, so the
// statements of fn are the transaction's.
func savepoint(ctx context.Context, outer Tx, where string, fn func(tx Tx) error) error {
	name := savepointPrefix + strconv.FormatUint(savepoints.Add(1), 10)
	if _, err := outer.ExecContext(ctx, "SAVEPOINT "+name); err != nil {
		return translate(err, where+": savepoint", "SAVEPOINT")
	}
	back := func() {
		c := context.WithoutCancel(ctx)
		outer.ExecContext(c, "ROLLBACK TO SAVEPOINT "+name)
		outer.ExecContext(c, "RELEASE SAVEPOINT "+name)
	}
	returned := false
	defer func() {
		if !returned {
			back()
		}
	}()
	err := fn(outer)
	returned = true
	if err != nil {
		back()
		return err
	}
	if _, err := outer.ExecContext(ctx, "RELEASE SAVEPOINT "+name); err != nil {
		back()
		if errors.Is(err, sql.ErrTxDone) {
			if ctx.Err() != nil {
				return endedByContext(ctx, where)
			}
			return endedByFn(where, err)
		}
		return translate(err, where+": release savepoint", "RELEASE")
	}
	return nil
}
