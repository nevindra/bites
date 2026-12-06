package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"sync/atomic"
)

// TxOptions says what a transaction sqlite.Tx begins is. The zero TxOptions is a read-write
// transaction, which is what most transactions are. SQLite runs every transaction serializable,
// so there is no isolation level to choose, and modules/pg's Isolation has no counterpart here.
type TxOptions struct {
	// ReadOnly makes the transaction refuse every write (PRAGMA query_only), and begins it
	// deferred, so it never waits for a writer and reads one snapshot of the database; false is a
	// read-write transaction, begun IMMEDIATE.
	ReadOnly bool
}

// Tx runs fn in a transaction and commits it when fn returns nil:
//
//	err := sqlite.Tx(ctx, h.db, sqlite.TxOptions{}, func(tx sqlite.DB) error {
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
// When db is already a transaction (a *sql.Tx: a sqlite.Tx inside another, or the transaction of
// sqlitetest.Begin), Tx makes a savepoint, so a failure of fn rolls back fn's work alone. When fn
// returns an error or panics, the transaction is rolled back, and the error is returned or the
// panic goes on. A commit that fails returns its error, translated as a statement's: a deferred
// foreign key is a *ConstraintError. Tx never runs fn again.
//
// db is a *sqlite.Pool, a *sql.Conn of the pool, a *sql.Tx, or one of them wrapped by Observe;
// another DB is an error saying so. Options other than the zero TxOptions on a db that is already
// a transaction are an error, since a savepoint takes the transaction's own.
func Tx(ctx context.Context, db DB, opts TxOptions, fn func(tx DB) error) (err error) {
	where := callerWhere() + " sqlite.Tx"
	if db == nil {
		return fmt.Errorf("sqlite: %s: the DB is nil: give the pool, or the transaction of sqlite.Tx", where)
	}
	if fn == nil {
		return fmt.Errorf("sqlite: %s: the function is nil: give the function whose statements run in the transaction", where)
	}
	base, wrap := unwrap(db)
	var begin func(context.Context, *sql.TxOptions) (*sql.Tx, error)
	switch b := base.(type) {
	case *sql.Tx:
		if opts != (TxOptions{}) {
			return fmt.Errorf("sqlite: %s: TxOptions %+v were given for a transaction inside a transaction, which is a savepoint and keeps the outer one's access: give sqlite.TxOptions{} here, and the options to the outer sqlite.Tx", where, opts)
		}
		return savepoint(ctx, db, where, fn)
	case *Pool:
		begin = b.BeginTx
	case *sql.Conn:
		begin = b.BeginTx
	default:
		return fmt.Errorf("sqlite: %s: %T cannot begin a transaction: give the *sqlite.Pool, a *sql.Conn of it, or a *sql.Tx", where, base)
	}
	tx, err := begin(ctx, &sql.TxOptions{ReadOnly: opts.ReadOnly})
	if err != nil {
		return translate(err, where+": begin", "BEGIN")
	}
	defer func() {
		if p := recover(); p != nil {
			tx.Rollback()
			panic(p)
		}
	}()
	if err := fn(wrap(tx)); err != nil {
		tx.Rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		tx.Rollback()
		return translate(err, where+": commit", "COMMIT")
	}
	return nil
}

// unwrap is the DB under the Observe wrappers of db, and the function that wraps another DB in
// them again, so the transaction Tx begins on an observed pool is observed too.
func unwrap(db DB) (DB, func(DB) DB) {
	var fns []Observer
	for {
		o, ok := db.(*observed)
		if !ok {
			break
		}
		fns = append(fns, o.fn)
		db = o.DB
	}
	return db, func(d DB) DB {
		for i := len(fns) - 1; i >= 0; i-- {
			d = &observed{DB: d, fn: fns[i]}
		}
		return d
	}
}

var savepoints atomic.Uint64

// savepoint runs fn inside a savepoint of the transaction outer, and gives fn outer itself, so the
// statements of fn are the transaction's.
func savepoint(ctx context.Context, outer DB, where string, fn func(tx DB) error) error {
	name := savepointPrefix + strconv.FormatUint(savepoints.Add(1), 10)
	if _, err := outer.ExecContext(ctx, "SAVEPOINT "+name); err != nil {
		return translate(err, where+": savepoint", "SAVEPOINT")
	}
	back := func() {
		c := context.WithoutCancel(ctx)
		outer.ExecContext(c, "ROLLBACK TO SAVEPOINT "+name)
		outer.ExecContext(c, "RELEASE SAVEPOINT "+name)
	}
	defer func() {
		if p := recover(); p != nil {
			back()
			panic(p)
		}
	}()
	if err := fn(outer); err != nil {
		back()
		return err
	}
	if _, err := outer.ExecContext(ctx, "RELEASE SAVEPOINT "+name); err != nil {
		back()
		return translate(err, where+": release savepoint", "RELEASE")
	}
	return nil
}
