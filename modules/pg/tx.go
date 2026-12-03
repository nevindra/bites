package pg

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Isolation is the isolation level of a transaction pg.Tx begins.
type Isolation string

// The isolation levels of Postgres. The zero Isolation is the database's default, read committed
// unless the server is set otherwise.
const (
	ReadCommitted  Isolation = "read committed"
	RepeatableRead Isolation = "repeatable read"
	Serializable   Isolation = "serializable"
)

// TxOptions says what a transaction pg.Tx begins is. The zero TxOptions is a read-write
// transaction at the database's default isolation, which is what most transactions are.
type TxOptions struct {
	// Isolation is the isolation level; the zero value is the database's default.
	Isolation Isolation
	// ReadOnly makes the transaction refuse every write; false is a read-write transaction.
	ReadOnly bool
}

// Tx runs fn in a transaction and commits it when fn returns nil:
//
//	err := pg.Tx(ctx, h.db, pg.TxOptions{}, func(tx pg.DB) error {
//		acct, err := lockAccount.One(ctx, tx, id) // SELECT ... FOR UPDATE
//		if err != nil {
//			return err
//		}
//		_, err = accounts.Update(ctx, tx, acct.Debit(amount))
//		return err
//	})
//
// Every statement fn runs goes through tx. When db is already a transaction (a pg.Tx inside
// another, or the transaction of pgtest.Begin), Tx makes a savepoint, so a failure of fn rolls
// back fn's work alone. When fn returns an error or panics, the transaction is rolled back with a
// context that is not cancelled (a client that left does not leave it open), and the error is
// returned or the panic goes on. A commit that fails returns its error, translated as a
// statement's: a deferred constraint is a *ConstraintError, a serialization failure ErrContention.
// Tx never runs fn again: a contention is answered 503 with Retry-After, or run again by the
// caller that knows fn can be.
//
// Options other than the zero TxOptions on a db that is already a transaction are an error, since
// a savepoint takes the transaction's own.
func Tx(ctx context.Context, db DB, opts TxOptions, fn func(tx DB) error) (err error) {
	where := callerWhere() + " pg.Tx"
	if db == nil {
		return fmt.Errorf("pg: %s: the DB is nil: give the pool, or the transaction of pg.Tx", where)
	}
	if fn == nil {
		return fmt.Errorf("pg: %s: the function is nil: give the function whose statements run in the transaction", where)
	}
	if outer, nested := db.(pgx.Tx); nested {
		if opts != (TxOptions{}) {
			return fmt.Errorf("pg: %s: TxOptions %+v were given for a transaction inside a transaction, which is a savepoint and keeps the outer one's isolation and access: give pg.TxOptions{} here, and the options to the outer pg.Tx", where, opts)
		}
		return savepoint(ctx, outer, where, fn)
	}
	var tx pgx.Tx
	if opts == (TxOptions{}) {
		tx, err = db.Begin(ctx)
	} else {
		b, ok := db.(interface {
			BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
		})
		if !ok {
			return fmt.Errorf("pg: %s: %T cannot begin a transaction with options: give the *pgxpool.Pool or the *pgx.Conn", where, db)
		}
		mode := pgx.ReadWrite
		if opts.ReadOnly {
			mode = pgx.ReadOnly
		}
		tx, err = b.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.TxIsoLevel(opts.Isolation), AccessMode: mode})
	}
	if err != nil {
		return translate(err, where+": begin")
	}
	rollback := func() {
		tx.Rollback(context.WithoutCancel(ctx))
	}
	defer func() {
		if p := recover(); p != nil {
			rollback()
			panic(p)
		}
	}()
	if err := fn(tx); err != nil {
		rollback()
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		rollback()
		if errors.Is(err, pgx.ErrTxCommitRollback) {
			return fmt.Errorf("pg: %s: the transaction was rolled back at commit, because a statement in it failed and fn returned nil: return the statement's error from fn: %w", where, err)
		}
		return translate(err, where+": commit")
	}
	return nil
}

var savepoints atomic.Uint64

// savepoint runs fn inside a savepoint of the transaction outer, and gives fn outer itself, so the
// statements of fn are the transaction's. pgx's own nested transaction is not used, because after
// a RELEASE that fails it can no longer roll back to its savepoint, and the outer transaction
// would stay aborted.
func savepoint(ctx context.Context, outer pgx.Tx, where string, fn func(tx DB) error) error {
	name := "bites_pg_" + strconv.FormatUint(savepoints.Add(1), 10)
	if _, err := outer.Exec(ctx, "SAVEPOINT "+name); err != nil {
		return translate(err, where+": savepoint")
	}
	back := func() {
		c := context.WithoutCancel(ctx)
		outer.Exec(c, "ROLLBACK TO SAVEPOINT "+name)
		outer.Exec(c, "RELEASE SAVEPOINT "+name)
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
	if _, err := outer.Exec(ctx, "RELEASE SAVEPOINT "+name); err != nil {
		back()
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "25P02" {
			return fmt.Errorf("pg: %s: the savepoint was rolled back, because a statement in it failed and fn returned nil: return the statement's error from fn: %w", where, err)
		}
		return translate(err, where+": release savepoint")
	}
	return nil
}
