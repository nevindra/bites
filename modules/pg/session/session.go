// Package session is a session.SessionStore over Postgres: an application that runs only
// Postgres keeps its sessions there, and ends every session of a User with
// Sessions.RevokeOwner, without writing a store of its own (ADR 0082, ADR 0056).
//
// The session id is kept only as its SHA-256, so a dump of the table hands out no id that a
// cookie could be forged from. One row holds the id's hash, the owner, the data and the expiry;
// the owner and the expiry are indexed, so ending an owner's sessions and sweeping expired rows
// do not scan the table. Several instances share one table. Renew and DeleteOwner of one owner take
// turns under a Postgres advisory lock held to the end of their transaction, so a session renewed
// while its owner is revoked does not survive the revocation. The package depends on
// github.com/jackc/pgx/v5.
//
// Whether a session has expired is judged on the application's clock, bites.Now(ctx), never on
// Postgres's. To end sessions in the same transaction as the application's own change, such as a
// password change, run the calls on Store.On(tx), a store bound to the transaction.
//
// A Store is a Component (ADR 0079): give it to app.Manage after the pg.Pool it runs on, and the
// app makes its table at start (the Pool applies Migrations), refuses to start on a table behind
// them (Check), and deletes expired rows while it serves (Run); there is no migration to run by
// hand and no sweep to start:
//
//	db := pg.Open(cfg.DatabaseURL, pg.Options{})
//	store := session.New(db)
//	app.Manage(db, store)
//	carts := session.NewSessions[Login](app, session.SessionOptions{Keys: keys, Store: store})
package session

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"regexp"
	"runtime"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/job"
	"github.com/nevindra/bites/migrate"
	"github.com/nevindra/bites/modules/pg/internal/checkhook"
	"github.com/nevindra/bites/modules/pg/internal/store"
	"github.com/nevindra/bites/session"
)

// defaultTable is the table used when Options.Table is empty: "bites_sessions".
const defaultTable = "bites_sessions"

// defaultSweepEvery is how often expired rows are deleted when Options.SweepEvery is zero: 10
// minutes.
const defaultSweepEvery = 10 * time.Minute

// sweepBatch is how many expired rows one DELETE removes, so a sweep after a long outage holds
// no lock on the whole table and no long transaction.
const sweepBatch = 1000

// maxTable keeps the index names, which add a suffix, inside Postgres's 63 bytes.
const maxTable = 50

var tableName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

var (
	_ session.SessionStore = (*Store)(nil)
	_ session.SessionStore = (*Bound)(nil)
)

// Options are the settings of NewWith. The zero Options is New's: the default table, a sweep every
// ten minutes, the default logger.
type Options struct {
	// Table is the table the sessions are kept in: a plain identifier of letters, digits and
	// underscores that does not start with a digit, at most 50 bytes. Empty means
	// "bites_sessions". Applications that share a database and want separate sessions use
	// different tables.
	Table string
	// SweepEvery is how often Run deletes expired rows. Zero means 10 minutes. An expired row is
	// never loaded whether or not it was swept; the sweep only frees the space.
	SweepEvery time.Duration
	// Log receives each sweep that deleted rows, at Info. A failed sweep is logged by job.Every at
	// Warn on the app's logger, not here. Nil means slog.Default().
	Log *slog.Logger
	// ExternalSchema tells the Store that its table is created and migrated outside bites (for
	// example by goose, atlas or sqlc). When true, Store.Migrations returns the zero migrate.Set{}
	// so app.Manage does not run bites migrations or create bites_migrations, and Check verifies
	// via Postgres catalogs that the table and every required column exist instead of reading
	// bites_migrations. Use the package-level Migrations function to obtain the DDL for your
	// migration tool. Zero (false) lets app.Manage apply Migrations and checks bites_migrations at
	// start.
	ExternalSchema bool
}

// Store implements session.SessionStore over Postgres. Make one with New; the zero value is
// not usable. It is safe for concurrent use, and any number of instances may share a table.
type Store struct {
	db     DB
	opt    Options
	table  string // quoted
	q      queries
	target bites.Migrator // the pool of a second database, nil for the default one

	sweeper job.Task
	running atomic.Bool
}

type queries struct {
	load, save, renew, renewTx, lockRenew, lockRenewTx, lockOwner, lockOwnerTx, touch, del, delOwner, delOwnerTx, sweep, schema string
}

// lockSpace keeps the advisory locks of one table apart from those of another and from the
// application's own; the owner follows it.
func (s *Store) lockSpace() string { return "pgsession/" + s.opt.Table + ":" }

// New returns a Store on db with the default table and sweep; it connects nothing and creates
// nothing. db is the application's pool, the *pg.Pool of pg.Open, or any DB. New panics, naming
// the line that called it, when db is nil.
func New(db DB) *Store { return newStore("New", db, Options{}) }

// NewWith is New with the settings of o. It panics, naming the line that called it, when db is
// nil, Table is not a plain identifier of at most 50 bytes, or SweepEvery is negative.
func NewWith(db DB, o Options) *Store { return newStore("NewWith", db, o) }

func newStore(fn string, db DB, o Options) *Store {
	_, file, line, _ := runtime.Caller(2)
	where := fmt.Sprintf("%s:%d", filepath.Base(file), line)
	fail := func(format string, args ...any) {
		panic(fmt.Sprintf("pg/session.%s: %s\n\tregistered at %s", fn, fmt.Sprintf(format, args...), where))
	}
	if db == nil || store.NilPointer(db) {
		fail("db is nil: give the application's pool, the *pg.Pool that pg.Open(url, pg.Options{}) returns, or any DB")
	}
	if o.Table == "" {
		o.Table = defaultTable
	}
	if len(o.Table) > maxTable || !tableName.MatchString(o.Table) {
		fail("Table %q is not a plain identifier: give letters, digits and underscores, not starting with a digit, at most %d bytes, or leave it empty for %q", o.Table, maxTable, defaultTable)
	}
	if o.SweepEvery < 0 {
		fail("SweepEvery is %v, which is not a time: give a positive duration, or zero for %v", o.SweepEvery, defaultSweepEvery)
	}
	if o.SweepEvery == 0 {
		o.SweepEvery = defaultSweepEvery
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	t := `"` + o.Table + `"`
	s := &Store{db: db, opt: o, table: t}
	s.target = checkhook.Target(db)
	s.q = queries{
		load: `SELECT data FROM ` + t + ` WHERE id_hash = $1 AND expires > $2`,
		save: `INSERT INTO ` + t + ` (id_hash, owner, data, expires) VALUES ($1, NULLIF($2, ''), $3, $4) ON CONFLICT (id_hash) DO UPDATE SET owner = EXCLUDED.owner, data = EXCLUDED.data, expires = EXCLUDED.expires`,
		// $1 to $4 as save, $5 the old id's hash, $6 now. The old row is read FOR SHARE: a DELETE
		// of it that holds its lock makes this wait and then see it gone.
		renew: `INSERT INTO ` + t + ` (id_hash, owner, data, expires) SELECT $1::bytea, NULLIF($2::text, ''), $3::bytea, $4::timestamptz
	WHERE EXISTS (SELECT 1 FROM ` + t + ` WHERE id_hash = $5 AND expires > $6 FOR SHARE)
	ON CONFLICT (id_hash) DO UPDATE SET owner = EXCLUDED.owner, data = EXCLUDED.data, expires = EXCLUDED.expires`,
		renewTx: `INSERT INTO ` + t + ` (id_hash, owner, data, expires) SELECT $1::bytea, NULLIF($2::text, ''), $3::bytea, $4::timestamptz
	WHERE current_setting('transaction_isolation') IN ('read committed', 'read uncommitted')
	  AND EXISTS (SELECT 1 FROM ` + t + ` WHERE id_hash = $5 AND expires > $6 FOR SHARE)
	ON CONFLICT (id_hash) DO UPDATE SET owner = EXCLUDED.owner, data = EXCLUDED.data, expires = EXCLUDED.expires`,
		// $1 the lock space, $2 the new owner, $3 the old id's hash. It locks the new owner and the
		// owner the old row has, in the order of the lock keys, so two renewals never wait for each
		// other in a circle. It is a statement of its own: the ones after it see what a transaction
		// it waited for committed, which a statement that also waited would not.
		lockRenew: `SELECT current_setting('transaction_isolation'), pg_advisory_xact_lock(k) FROM (
	SELECT DISTINCT hashtextextended($1::text || o, 0) AS k
	FROM (VALUES ($2::text), ((SELECT owner FROM ` + t + ` WHERE id_hash = $3))) v(o)
	WHERE o IS NOT NULL
	ORDER BY k) l`,
		lockRenewTx: `SELECT current_setting('transaction_isolation'), CASE WHEN current_setting('transaction_isolation') IN ('read committed', 'read uncommitted') THEN pg_advisory_xact_lock(k) IS NOT NULL ELSE false END FROM (
	SELECT DISTINCT hashtextextended($1::text || o, 0) AS k
	FROM (VALUES ($2::text), ((SELECT owner FROM ` + t + ` WHERE id_hash = $3))) v(o)
	WHERE o IS NOT NULL
	ORDER BY k) l`,
		// $1 the lock space, $2 the owner.
		lockOwner:   `SELECT current_setting('transaction_isolation'), pg_advisory_xact_lock(hashtextextended($1::text || $2::text, 0))`,
		lockOwnerTx: `SELECT current_setting('transaction_isolation'), CASE WHEN current_setting('transaction_isolation') IN ('read committed', 'read uncommitted') THEN pg_advisory_xact_lock(hashtextextended($1::text || $2::text, 0)) IS NOT NULL ELSE false END`,
		touch:       `UPDATE ` + t + ` SET expires = $3 WHERE id_hash = $1 AND expires > $2`,
		del:         `DELETE FROM ` + t + ` WHERE id_hash = $1`,
		delOwner:    `DELETE FROM ` + t + ` WHERE owner = $1 AND ($2::bytea IS NULL OR id_hash <> $2)`,
		delOwnerTx:  `DELETE FROM ` + t + ` WHERE current_setting('transaction_isolation') IN ('read committed', 'read uncommitted') AND owner = $1 AND ($2::bytea IS NULL OR id_hash <> $2)`,
		sweep:       fmt.Sprintf(`DELETE FROM %[1]s WHERE id_hash IN (SELECT id_hash FROM %[1]s WHERE expires <= $1 LIMIT %d FOR UPDATE SKIP LOCKED)`, t, sweepBatch),
		schema:      schemaSQL(o.Table),
	}
	s.sweeper = job.Every(s.ComponentName(), o.SweepEvery, func(ctx context.Context) error {
		n, err := s.Sweep(ctx)
		if err != nil {
			return fmt.Errorf("%w (table %s, %d rows deleted before it failed)", err, s.opt.Table, n)
		}
		if n > 0 {
			s.opt.Log.Info("pg/session: swept expired sessions", "table", s.opt.Table, "deleted", n)
		}
		return nil
	})
	return s
}

func schemaSQL(table string) string {
	t := `"` + table + `"`
	return fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %[1]s (
	id_hash bytea PRIMARY KEY,
	owner   text,
	data    bytea NOT NULL,
	expires timestamptz NOT NULL
);
CREATE INDEX IF NOT EXISTS "%[2]s_owner_idx" ON %[1]s (owner) WHERE owner IS NOT NULL;
CREATE INDEX IF NOT EXISTS "%[2]s_expires_idx" ON %[1]s (expires);
`, t, table)
}

// Migrations returns the schema of the session table as a migrate.Set named "pgsession/<table>"
// without instantiating a Store, for tools and startup paths that run pg/migrate.Run before
// constructing Components. Omit table (or pass "") for the default table ("bites_sessions"), or
// pass one plain identifier matching Options.Table. It panics, naming the line that called it, if
// more than one table is given or the table name is not a plain identifier of at most 50 bytes.
func Migrations(table ...string) migrate.Set {
	_, file, line, _ := runtime.Caller(1)
	where := fmt.Sprintf("%s:%d", filepath.Base(file), line)
	if len(table) > 1 {
		panic(fmt.Sprintf("pg/session.Migrations: takes at most one table name, got %d: omit it for %q, or give one table name\n\tregistered at %s", len(table), defaultTable, where))
	}
	name := defaultTable
	if len(table) == 1 && table[0] != "" {
		name = table[0]
	}
	if len(name) > maxTable || !tableName.MatchString(name) {
		panic(fmt.Sprintf("pg/session.Migrations: Table %q is not a plain identifier: give letters, digits and underscores, not starting with a digit, at most %d bytes, or leave it empty for %q\n\tregistered at %s", name, maxTable, defaultTable, where))
	}
	return migrate.Set{Name: "pgsession/" + name, Migrations: []migrate.Migration{{Version: 1, SQL: schemaSQL(name)}}}
}

// Migrations is the schema of the Store's table as a migrate.Set named "pgsession/<table>": version
// 1 creates the table and its two indexes, each statement with IF NOT EXISTS, so a table made before versions existed
// is taken up as version 1. It makes the Store a bites.MigrationSource: app.Manage gives the set to
// the pg.Pool, which applies it at start, beside the application's own. When Options.ExternalSchema
// is true, it returns the zero migrate.Set{} so app.Manage does not run bites migrations or create
// bites_migrations; use the package-level Migrations function to obtain the DDL. A tool that is not
// an app runs it with pg/migrate.Run. A release that changes the table adds a version and never
// changes one that was released.
func (s *Store) Migrations() migrate.Set {
	if s.opt.ExternalSchema {
		return migrate.Set{}
	}
	return migrate.Set{Name: "pgsession/" + s.opt.Table, Migrations: []migrate.Migration{{Version: 1, SQL: s.q.schema}}}
}

// MigrationTarget is the pool of the second database (pg.Options.Database) the Store was made on, and
// nil for the default database's or a DB that is not a pg.Pool: what makes the Store a
// bites.MigrationTarget, so app.Manage applies Migrations on that database. It needs the pool's
// Secondary() given to Manage.
func (s *Store) MigrationTarget() bites.Migrator { return s.target }

// ComponentName is what the log and the errors of a failed start call the Store by:
// "pgsession/<table>" (Options.Table, so "pgsession/bites_sessions" by default).
func (s *Store) ComponentName() string { return "pgsession/" + s.opt.Table }

var requiredColumns = []string{"id_hash", "owner", "data", "expires"}

// Check is the Store's check at start, run by app.Manage after the pool has migrated: it reads the
// schema version of the table and looks for the table in the current schema, and fails the start,
// naming the Store, for a table behind Migrations (the Store was not given to app.Manage beside the
// pool, or the pool is not the one the Store runs on) or one that is not there. When
// Options.ExternalSchema is true, it verifies via Postgres catalogs that the table and every
// required column exist instead of reading bites_migrations. It returns nil otherwise.
func (s *Store) Check(ctx context.Context) error {
	if s.opt.ExternalSchema {
		return store.CheckExternal(ctx, s.db, "pg/session", store.TableSpec{Name: s.opt.Table, Columns: requiredColumns})
	}
	return store.Check(ctx, s.db, "pg/session", s.Migrations(), s.opt.Table)
}

// DB is where the Store runs its statements, and what Store.On accepts: the three methods of pgx it
// calls, so the *pg.Pool of pg.Open, a *pgxpool.Pool, a pg.Tx (every pgx.Tx is one), a *pgx.Conn
// and a pg.DB (the transaction of pgtest.Begin) all satisfy it, and nothing needs wrapping. Begin is
// what Renew and DeleteOwner make their transaction with; on a transaction it is a savepoint. A DB
// that also has BeginTx (a pool or a connection) is asked for a READ COMMITTED transaction. The
// Store never closes it: the app closes the pool after it has stopped the Store.
type DB interface {
	Begin(ctx context.Context) (pgx.Tx, error)
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Bound is a Store bound to one DB, usually the application's transaction: every call of it runs
// on that DB and nowhere else, so a session change commits or rolls back with the application's
// own statements. Make one with Store.On; its zero value is not usable. It implements
// session.SessionStore as the Store does, and has no Sweep, Run, Check or Migrations: those are
// the Store's, which always runs them on the pool.
type Bound struct {
	s  *Store
	db DB
}

// On returns the Store bound to db: Load, Save, Renew, Touch, Delete and DeleteOwner of the
// result run on db instead of on the pool, so a password change sets the hash and ends the other
// sessions of the owner in one transaction,
//
//	err := pg.WithTx(ctx, pool, pg.TxOptions{}, func(tx pg.Tx) error {
//		// UPDATE users SET password_hash = ... run on tx
//		_, err := store.On(tx).DeleteOwner(ctx, owner, in.S.StoreID())
//		return err
//	})
//
// The binding is a value, not a ctx: a call made on the Store itself runs on the pool, and one
// made on the Bound runs on db, so nothing runs outside the transaction without the code saying
// which. The Store does not begin, commit or roll back db. A db whose transaction has ended makes
// each call return the pgx error (pgx.ErrTxClosed), wrapped as "pg/session: <operation>: ...", and
// does not fall back to the pool.
//
// Renew and DeleteOwner on the result hold the owner's lock until db commits or rolls back, so a
// renewal of that owner waits for it. They need a READ COMMITTED transaction, Postgres's default:
// in a REPEATABLE READ or SERIALIZABLE one a session renewed after the transaction began cannot be
// seen, so both return an error that says so and change nothing. It panics when db is nil, since a nil would fail only at the
// first call, far from the line that made it.
func (s *Store) On(db DB) *Bound {
	if db == nil || store.NilPointer(db) {
		panic("pg/session.Store.On: db is nil: give the application's transaction, such as the tx of pg.WithTx or the one pool.Begin(ctx) returned")
	}
	return &Bound{s: s, db: db}
}

// hash is the key a session is stored under: the id is never written to the table.
func hash(id string) []byte { h := sha256.Sum256([]byte(id)); return h[:] }

// Load returns the data saved for id, and false when there is none or it has expired. Whether a
// row has expired is judged on the application's clock, bites.Now(ctx), which is the same clock
// that computed the expiry and that checks the one sealed in the cookie, and never on Postgres's:
// a database whose clock drifts from the application's, or an application on a test clock, does
// not disagree with the cookie. A ctx that carries no app (a test's context.Background) reads
// time.Now().
func (s *Store) Load(ctx context.Context, id string) ([]byte, bool, error) {
	return s.load(ctx, s.db, id)
}

func (s *Store) load(ctx context.Context, db DB, id string) ([]byte, bool, error) {
	var data []byte
	err := db.QueryRow(ctx, s.q.load, hash(id), bites.Now(ctx)).Scan(&data)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("pg/session: load: %w", s.unmanaged(err))
	}
	return data, true, nil
}

// Save keeps data for id until expires under owner, replacing what id had, owner included. An
// empty owner is stored as NULL: the session is kept and DeleteOwner never finds it. An owner is
// text Postgres can store: one with a NUL byte or invalid UTF-8 is an error from the database,
// which the framework answers as a 500; a User's id is neither.
func (s *Store) Save(ctx context.Context, id, owner string, data []byte, expires time.Time) error {
	return s.save(ctx, s.db, id, owner, data, expires)
}

func (s *Store) save(ctx context.Context, db DB, id, owner string, data []byte, expires time.Time) error {
	if data == nil {
		data = []byte{} // the column is NOT NULL and a nil slice is a NULL
	}
	if _, err := db.Exec(ctx, s.q.save, hash(id), owner, data, expires); err != nil {
		return fmt.Errorf("pg/session: save: %w", s.unmanaged(err))
	}
	return nil
}

// Renew keeps data for id until expires under owner, as Save does (an empty owner is NULL), only
// when old has a row that has not expired on bites.Now(ctx), and says whether it did; it leaves old
// as it was. With an owner it is one transaction: it takes the advisory lock of owner and of the
// owner old has, then, in a later statement, reads old FOR SHARE and inserts id. That is the one
// atomic step session.SessionStore asks for: a DeleteOwner of either owner runs before it, and then
// old is seen gone and nothing is written, or after it, and then finds id. With no owner, which no
// DeleteOwner finds, it is the one statement alone. Either takes one round trip on a *pg.Pool, a
// *pgxpool.Pool, a *pgx.Conn or a pgx.Tx, whose statements go in one batch. Any other DB, one
// pg.Observe wraps included, takes four for the transaction with an owner.
func (s *Store) Renew(ctx context.Context, old, id, owner string, data []byte, expires time.Time) (bool, error) {
	return s.renew(ctx, s.db, old, id, owner, data, expires)
}

func (s *Store) renew(ctx context.Context, db DB, old, id, owner string, data []byte, expires time.Time) (bool, error) {
	if data == nil {
		data = []byte{}
	}
	args := []any{hash(id), owner, data, expires, hash(old), bites.Now(ctx)}
	var tag pgconn.CommandTag
	var err error
	if owner == "" {
		tag, err = db.Exec(ctx, s.q.renew, args...)
	} else {
		tag, err = s.lockedExec(ctx, db, s.q.lockRenew, s.q.lockRenewTx, []any{s.lockSpace(), owner, hash(old)}, s.q.renew, s.q.renewTx, args)
	}
	if err != nil {
		return false, fmt.Errorf("pg/session: renew: %w", s.unmanaged(err))
	}
	return tag.RowsAffected() == 1, nil
}

func isolationErr(isolation string) error {
	return fmt.Errorf("the transaction is %s, which cannot see a session saved after it began, so a revocation could miss a renewed one: give Store.On a READ COMMITTED transaction, as pg.WithTx with pg.TxOptions{} makes on a database whose default_transaction_isolation is read committed", isolation)
}

// lockedExec runs lock followed by mut inside a READ COMMITTED transaction so mut takes its
// snapshot after the advisory locks have been acquired. When db supports pipelining (*pg.Pool,
// *pgxpool.Pool, *pgx.Conn, or pgx.Tx via Store.On), all statements go in one pgx.Batch (1 RTT).
func (s *Store) lockedExec(ctx context.Context, db DB, lockSQL, lockTxSQL string, lockArgs []any, mutSQL, mutTxSQL string, mutArgs []any) (pgconn.CommandTag, error) {
	// Case 1: *pg.Pool via internal checkhook (4 statements in 1 RTT).
	var poolBatch pgx.Batch
	poolBatch.Queue("BEGIN TRANSACTION ISOLATION LEVEL READ COMMITTED")
	poolBatch.Queue(lockSQL, lockArgs...)
	poolBatch.Queue(mutSQL, mutArgs...)
	poolBatch.Queue("COMMIT")
	if br, ok, err := checkhook.SendBatch(ctx, db, &poolBatch); ok {
		if err != nil {
			return pgconn.CommandTag{}, err
		}
		return readPoolBatch(br)
	}

	// Case 2: pgx.Tx (Store.On(tx)) — 2 statements in 1 RTT without aborting tx on non-READ COMMITTED.
	if tx, ok := db.(pgx.Tx); ok {
		var txBatch pgx.Batch
		txBatch.Queue(lockTxSQL, lockArgs...)
		txBatch.Queue(mutTxSQL, mutArgs...)
		return readTxBatch(tx.SendBatch(ctx, &txBatch))
	}

	// Case 3: *pgxpool.Pool or *pgx.Conn directly — 4 statements in 1 RTT.
	if bdb, ok := db.(interface {
		BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
		SendBatch(context.Context, *pgx.Batch) pgx.BatchResults
	}); ok {
		tag, err := readPoolBatch(bdb.SendBatch(ctx, &poolBatch))
		if err != nil {
			if conn, isConn := db.(*pgx.Conn); isConn {
				if pgc := conn.PgConn(); !pgc.IsClosed() && !pgc.IsBusy() && pgc.TxStatus() != 'I' {
					_, _ = conn.Exec(context.WithoutCancel(ctx), "ROLLBACK")
				}
			}
		}
		return tag, err
	}

	// Fallback for any custom DB (e.g. observed pool or minimal 3-method DB).
	tx, err := begin(ctx, db)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	var isolation string
	if err := tx.QueryRow(ctx, lockSQL, lockArgs...).Scan(&isolation, nil); err != nil {
		return pgconn.CommandTag{}, err
	}
	if isolation != "read committed" && isolation != "read uncommitted" {
		return pgconn.CommandTag{}, isolationErr(isolation)
	}
	tag, err := tx.Exec(ctx, mutSQL, mutArgs...)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return pgconn.CommandTag{}, err
	}
	return tag, nil
}

func readPoolBatch(br pgx.BatchResults) (pgconn.CommandTag, error) {
	defer br.Close()
	if _, err := br.Exec(); err != nil { // BEGIN
		return pgconn.CommandTag{}, err
	}
	rows, err := br.Query() // lock (may return 1 or 2 rows in lock-key order)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	for rows.Next() {
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return pgconn.CommandTag{}, err
	}
	rows.Close()
	tag, err := br.Exec() // renew / delOwner
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	if _, err := br.Exec(); err != nil { // COMMIT
		return pgconn.CommandTag{}, err
	}
	if err := br.Close(); err != nil {
		return pgconn.CommandTag{}, err
	}
	return tag, nil
}

func readTxBatch(br pgx.BatchResults) (pgconn.CommandTag, error) {
	defer br.Close()
	rows, err := br.Query() // lockTx
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	var isolation string
	for rows.Next() {
		if err := rows.Scan(&isolation, nil); err != nil {
			rows.Close()
			return pgconn.CommandTag{}, err
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return pgconn.CommandTag{}, err
	}
	rows.Close()
	tag, err := br.Exec() // renewTx / delOwnerTx
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	if err := br.Close(); err != nil {
		return pgconn.CommandTag{}, err
	}
	if isolation != "read committed" && isolation != "read uncommitted" {
		return pgconn.CommandTag{}, isolationErr(isolation)
	}
	return tag, nil
}

// begin makes the transaction of locked: READ COMMITTED on a pool or a connection, whatever the
// database's default is, and a savepoint on a transaction, which keeps the outer one's level.
func begin(ctx context.Context, db DB) (pgx.Tx, error) {
	if p, ok := db.(interface {
		BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
	}); ok {
		return p.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	}
	return db.Begin(ctx)
}

// Touch moves the expiry of id to expires and changes nothing else, owner and data included. It is
// an UPDATE of the live row, never an insert, so a session that was deleted, swept or has expired on
// the application's clock stays gone and Touch returns false; the framework calls it to slide a
// session, so a slide that races Sessions.RevokeOwner cannot bring the session back.
func (s *Store) Touch(ctx context.Context, id string, expires time.Time) (bool, error) {
	return s.touch(ctx, s.db, id, expires)
}

func (s *Store) touch(ctx context.Context, db DB, id string, expires time.Time) (bool, error) {
	tag, err := db.Exec(ctx, s.q.touch, hash(id), bites.Now(ctx), expires)
	if err != nil {
		return false, fmt.Errorf("pg/session: touch: %w", s.unmanaged(err))
	}
	return tag.RowsAffected() == 1, nil
}

// Delete forgets id. Deleting an id that has nothing is not an error.
func (s *Store) Delete(ctx context.Context, id string) error {
	return s.del(ctx, s.db, id)
}

func (s *Store) del(ctx context.Context, db DB, id string) error {
	if _, err := db.Exec(ctx, s.q.del, hash(id)); err != nil {
		return fmt.Errorf("pg/session: delete: %w", s.unmanaged(err))
	}
	return nil
}

// DeleteOwner forgets every session of owner but the one whose id is keep, expired rows not yet
// swept included, and returns how many rows it deleted. An empty keep keeps none, a session whose
// id is "" included. It is one transaction that takes owner's advisory lock before it deletes, so a
// Renew of owner's that was under way has committed and its row is deleted too, in the round trips
// Renew says. The empty owner, which names no one, is (0, nil) without a query.
func (s *Store) DeleteOwner(ctx context.Context, owner, keep string) (int, error) {
	return s.deleteOwner(ctx, s.db, owner, keep)
}

func (s *Store) deleteOwner(ctx context.Context, db DB, owner, keep string) (int, error) {
	if owner == "" {
		return 0, nil
	}
	var kept []byte
	if keep != "" {
		kept = hash(keep)
	}
	tag, err := s.lockedExec(ctx, db, s.q.lockOwner, s.q.lockOwnerTx, []any{s.lockSpace(), owner}, s.q.delOwner, s.q.delOwnerTx, []any{owner, kept})
	if err != nil {
		return 0, fmt.Errorf("pg/session: delete owner: %w", s.unmanaged(err))
	}
	return int(tag.RowsAffected()), nil
}

// Load is Store.Load on the bound DB.
func (b *Bound) Load(ctx context.Context, id string) ([]byte, bool, error) {
	return b.s.load(ctx, b.db, id)
}

// Save is Store.Save on the bound DB.
func (b *Bound) Save(ctx context.Context, id, owner string, data []byte, expires time.Time) error {
	return b.s.save(ctx, b.db, id, owner, data, expires)
}

// Renew is Store.Renew on the bound DB.
func (b *Bound) Renew(ctx context.Context, old, id, owner string, data []byte, expires time.Time) (bool, error) {
	return b.s.renew(ctx, b.db, old, id, owner, data, expires)
}

// Touch is Store.Touch on the bound DB.
func (b *Bound) Touch(ctx context.Context, id string, expires time.Time) (bool, error) {
	return b.s.touch(ctx, b.db, id, expires)
}

// Delete is Store.Delete on the bound DB.
func (b *Bound) Delete(ctx context.Context, id string) error { return b.s.del(ctx, b.db, id) }

// DeleteOwner is Store.DeleteOwner on the bound DB.
func (b *Bound) DeleteOwner(ctx context.Context, owner, keep string) (int, error) {
	return b.s.deleteOwner(ctx, b.db, owner, keep)
}

// Sweep deletes the rows that have expired on the application's clock, bites.Now(ctx) (Run's ctx
// carries it; any other ctx reads time.Now()), in batches of 1000, and returns how many. It always
// runs on the pool, never on a Bound. It is what Run does every SweepEvery; call it directly to
// sweep at a moment of the application's choosing. Several instances may sweep at once: a row
// being deleted by one is skipped by the others.
func (s *Store) Sweep(ctx context.Context) (int, error) {
	now := bites.Now(ctx)
	total := 0
	for {
		tag, err := s.db.Exec(ctx, s.q.sweep, now)
		if err != nil {
			return total, fmt.Errorf("pg/session: sweep: %w", s.unmanaged(err))
		}
		n := int(tag.RowsAffected())
		total += n
		if n < sweepBatch {
			return total, nil
		}
	}
}

// Run deletes expired rows every SweepEvery, on the application's clock, until ctx ends, and
// returns once a sweep in progress has ended: it is what makes the Store a bites.Runner, which
// app.Manage runs for the life of the app. It sweeps first after one SweepEvery, not at start. A
// failed sweep is logged at Warn with the app's logger and tried again at the next tick. Run
// returns an error, doing nothing, when it has run before: a Store has one sweep, so give it to
// app.Manage once.
func (s *Store) Run(ctx context.Context) error {
	if !s.running.CompareAndSwap(false, true) {
		return errors.New("pg/session: Run is already running, or has run: a Store has one sweep, so give it to app.Manage once")
	}
	return s.sweeper.Run(ctx)
}

// unmanaged adds to the error of a table that does not exist (42P01) what usually makes it: the
// Store was not given to app.Manage beside the pool, so its migrations never ran. It costs a
// type assertion on an error, never on a request that succeeds.
func (s *Store) unmanaged(err error) error {
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "42P01" {
		if s.opt.ExternalSchema {
			return fmt.Errorf("%w; ExternalSchema is true, so apply the DDL from pg/session.Migrations() with your external migration tool for table %s", err, s.opt.Table)
		}
		return fmt.Errorf("%w; the table %s is made by the Store's migrations: give the Store to app.Manage beside the pool, as app.Manage(db, store)", err, s.opt.Table)
	}
	return err
}
