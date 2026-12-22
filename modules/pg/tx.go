package pg

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Isolation is the isolation level of a transaction pg.WithTx begins.
type Isolation string

// The isolation levels of Postgres. The zero Isolation is the database's default, read committed
// unless the server is set otherwise.
const (
	ReadCommitted  Isolation = "read committed"
	RepeatableRead Isolation = "repeatable read"
	Serializable   Isolation = "serializable"
)

// TxOptions says what a transaction pg.WithTx begins is. The zero TxOptions is a read-write
// transaction at the database's default isolation, which is what most transactions are.
type TxOptions struct {
	// Isolation is the isolation level; the zero value is the database's default.
	Isolation Isolation
	// ReadOnly makes the transaction refuse every write; false is a read-write transaction.
	ReadOnly bool
}

// Tx is a transaction in progress: what WithTx gives its function, and what Pool.Begin returns
// (a pgx.Tx is one). It is a DB, so every declaration runs on it, pg/session's Store.On takes it
// and a job is enqueued on it, and it is what pg/jobs' Job.Complete and Job.Fence take. A *Pool
// and a *pgx.Conn have no Commit, so they are not one and do not compile there. Inside WithTx do
// not call Commit or Rollback: WithTx does, and reports a function that did. Its zero value is nil,
// which every function that takes a Tx refuses.
type Tx interface {
	DB
	// Commit commits the transaction; call it only on a Tx you began with Pool.Begin.
	Commit(ctx context.Context) error
	// Rollback rolls the transaction back, and does nothing but return pgx.ErrTxClosed after it
	// ended, so it is safe to defer; call it only on a Tx you began with Pool.Begin.
	Rollback(ctx context.Context) error
}

// WithTx runs fn in a transaction and commits it when fn returns nil:
//
//	err := pg.WithTx(ctx, h.db, pg.TxOptions{}, func(tx pg.Tx) error {
//		acct, err := lockAccount.One(ctx, tx, id) // SELECT ... FOR UPDATE
//		if err != nil {
//			return err
//		}
//		_, err = accounts.Update(ctx, tx, acct.Debit(amount))
//		return err
//	})
//
// Every statement fn runs goes through tx, from one goroutine: a transaction is one connection,
// and a statement run while another is running on it fails (conn busy). When db is already a transaction (the tx of an outer
// WithTx, or the transaction of pgtest.Begin), WithTx makes a savepoint, so a failure of fn rolls
// back fn's work alone. When fn returns an error or panics, the transaction is rolled back with a
// context that is not cancelled (a client that left does not leave it open), and the error is
// returned or the panic goes on. A commit that fails returns its error, translated as a
// statement's: a deferred constraint is a *ConstraintError, a serialization failure ErrContention.
// WithTx never runs fn again: a contention is answered 503 with Retry-After, or run again by the
// caller that knows fn can be.
//
// Options other than the zero TxOptions on a db that is already a transaction are an error, since
// a savepoint takes the transaction's own. An Isolation that is not one of the three constants (or
// empty) is an error before anything is sent. The transaction is rolled back as well when fn ends
// its goroutine with runtime.Goexit (a t.FailNow in a test).
func WithTx(ctx context.Context, db DB, opts TxOptions, fn func(tx Tx) error) (err error) {
	where := callerWhere() + " pg.WithTx"
	if db == nil {
		return fmt.Errorf("pg: %s: the DB is nil: give the pool, or the tx of an outer pg.WithTx", where)
	}
	if fn == nil {
		return fmt.Errorf("pg: %s: the function is nil: give the function whose statements run in the transaction", where)
	}
	switch opts.Isolation {
	case "", ReadCommitted, RepeatableRead, Serializable:
	default:
		// pgx writes the level into the text of BEGIN as it is, so nothing but these is let through.
		return fmt.Errorf("pg: %s: TxOptions.Isolation %q is not an isolation level: give pg.ReadCommitted, pg.RepeatableRead or pg.Serializable, or leave it empty for the database's default", where, string(opts.Isolation))
	}
	if outer, nested := db.(Tx); nested {
		if opts != (TxOptions{}) {
			return fmt.Errorf("pg: %s: TxOptions %+v were given for a transaction inside a transaction, which is a savepoint and keeps the outer one's isolation and access: give pg.TxOptions{} here, and the options to the outer pg.WithTx", where, opts)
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
			return fmt.Errorf("pg: %s: %T cannot begin a transaction with options: give the *pg.Pool or the *pgx.Conn", where, db)
		}
		mode := pgx.ReadWrite
		if opts.ReadOnly {
			mode = pgx.ReadOnly
		}
		tx, err = b.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.TxIsoLevel(opts.Isolation), AccessMode: mode})
	}
	if err != nil {
		return translate(ended(ctx, err), where+": begin")
	}
	rollback := func() {
		c, cancel := cleanupCtx(ctx)
		defer cancel()
		tx.Rollback(c)
	}
	// returned stays false when fn panics or calls runtime.Goexit; a deferred call runs for both.
	returned := false
	defer func() {
		if !returned {
			rollback()
		}
	}()
	err = fn(tx)
	returned = true
	if err != nil {
		rollback()
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		rollback()
		if errors.Is(err, pgx.ErrTxClosed) {
			return endedByFn(where, err)
		}
		if errors.Is(err, pgx.ErrTxCommitRollback) {
			return fmt.Errorf("pg: %s: the transaction was rolled back at commit, because a statement in it failed and fn returned nil: return the statement's error from fn: %w", where, err)
		}
		return translate(ended(ctx, err), where+": commit")
	}
	return nil
}

// endedByFn is the error of a transaction that was no longer open when WithTx came to end it.
func endedByFn(where string, err error) error {
	return fmt.Errorf("pg: %s: the transaction was already ended when fn returned: fn must not call Commit or Rollback on tx, since WithTx commits when fn returns nil and rolls back when it returns an error: remove the call: %w", where, err)
}

var savepoints atomic.Uint64

// savepoint runs fn inside a savepoint of the transaction outer, and gives fn outer itself, so the
// statements of fn are the transaction's. pgx's own nested transaction is not used, because after
// a RELEASE that fails it can no longer roll back to its savepoint, and the outer transaction
// would stay aborted.
func savepoint(ctx context.Context, outer Tx, where string, fn func(tx Tx) error) error {
	name := "bites_pg_" + strconv.FormatUint(savepoints.Add(1), 10)
	if _, err := outer.Exec(ctx, "SAVEPOINT "+name); err != nil {
		return translate(ended(ctx, err), where+": savepoint")
	}
	back := func() {
		c, cancel := cleanupCtx(ctx)
		defer cancel()
		outer.Exec(c, "ROLLBACK TO SAVEPOINT "+name)
		outer.Exec(c, "RELEASE SAVEPOINT "+name)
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
	if _, err := outer.Exec(ctx, "RELEASE SAVEPOINT "+name); err != nil {
		back()
		if errors.Is(err, pgx.ErrTxClosed) {
			return endedByFn(where, err)
		}
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "25P02" {
			return fmt.Errorf("pg: %s: the savepoint was rolled back, because a statement in it failed and fn returned nil: return the statement's error from fn: %w", where, err)
		}
		return translate(ended(ctx, err), where+": release savepoint")
	}
	return nil
}

const cleanupTimeout = 5 * time.Second

// cleanupCtx returns a bounded context for rollback, close, or unlock cleanup that must still run
// after ctx has been cancelled, without hanging indefinitely if the database stops answering.
func cleanupCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
}
