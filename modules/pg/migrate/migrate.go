// Package migrate runs the migrations of bites on Postgres (ADR 0098): the Sets of the modules
// that keep tables (pg/jobs, pg/session, pg/ratelimit) and the application's own, read with
// migrate.FS. Each version is applied in a transaction of its own, under an advisory lock, and
// recorded in migrate.Table with its checksum, so instances that start together apply it once and
// a migration changed after it was applied is refused. A file whose first line is
// "-- bites:no-transaction" holds one statement that cannot run in a transaction, such as
// CREATE INDEX CONCURRENTLY, and runs alone on one connection under a session advisory lock.
//
// An application does not call it: it gives its sets to app.Manage beside the Component that runs
// them at start, before any Check: a pg.Pool, whose Migrate runs them through Run, or, for an
// application that holds a plain *pgxpool.Pool, Migrator(pool). Run is for a program that is not
// an app, such as a migration tool a deploy runs before the instances start:
//
//	import pgmigrate "github.com/nevindra/bites/modules/pg/migrate"
//
//	//go:embed migrations/*.sql
//	var files embed.FS
//
//	err := pgmigrate.Run(ctx, pool, migrate.FS("app", files, "migrations"))
package migrate

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/migrate"
)

// DB is what Run applies migrations through: the one method it calls, Begin, since each version is
// a transaction of its own under an advisory lock (taken with pg_try_advisory_xact_lock, retried until it is held, so the lock
// ends with the transaction and no pooled connection has to be held). A *pg.Pool, a
// *pgxpool.Pool, a *pgx.Conn and a pg.DB all satisfy it, so no Acquire is needed. Run takes the DB as an argument: it has no
// Options.
type DB interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

// Migrator returns the Component that runs the migration sets of an application on db, for one that
// holds a *pgxpool.Pool of its own and not a modules/pg pool (whose Migrate already does this).
// Give it to app.Manage beside the Components that bring sets, and the app applies them through Run
// at start, before any Check:
//
//	app.Manage(pgmigrate.Migrator(pool), orders)
//
// An app has one Migrator, so app.Check refuses a second, and refuses a Component that brings a
// set when none is given. The Migrator does not own db: the application closes its pool.
//
// Given a *pgxpool.Pool, it runs on one connection of its own, opened for the migrations and closed
// after them, with statement_timeout set to 0 and no tracer: a statement that takes minutes is not
// stopped by a timeout the pool sets on every connection, a version marked NoTransaction has the
// one connection it needs, and the waits for the lock of another instance hold no connection the
// app serves requests on. Given any other DB (a *pgx.Conn) it runs on db as it is, and then a
// timeout of db's own applies. What bounds a run is the context the app gives, whose limit is
// Options.ComponentTimeout (30 seconds unless set): when a migration outlasts it, the error says to
// raise the option or to apply the migrations before the deploy with Run in a job. A nil db
// panics at this call.
func Migrator(db DB) bites.Migrator {
	if db == nil {
		panic("pg/migrate.Migrator: db is nil: give the *pgxpool.Pool the app's queries use")
	}
	return migrator{db: db}
}

// migrator is the bites.Migrator Migrator returns.
type migrator struct{ db DB }

// ComponentName is "pgmigrate", which makes it a Component of the app.
func (migrator) ComponentName() string { return "pgmigrate" }

// Migrate applies sets in order through Run, on a connection of its own when db is a pool.
func (m migrator) Migrate(ctx context.Context, sets ...migrate.Set) error {
	var db DB = m.db
	if p, ok := m.db.(interface{ Config() *pgxpool.Config }); ok {
		cfg := p.Config().ConnConfig.Copy()
		if cfg.RuntimeParams == nil {
			cfg.RuntimeParams = map[string]string{}
		}
		cfg.RuntimeParams["statement_timeout"] = "0"
		cfg.Tracer = nil
		conn, err := pgx.ConnectConfig(ctx, cfg)
		if err != nil {
			return fmt.Errorf("pg/migrate: cannot open the connection the migrations run on: %w", err)
		}
		defer func() {
			c, cancel := cleanupCtx(ctx)
			defer cancel()
			conn.Close(c)
		}()
		db = conn
	}
	err := Run(ctx, db, sets...)
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("pg/migrate: the migrations did not finish in the time the app gives a Component to migrate (Options.ComponentTimeout, 30 seconds unless set): raise it for a migration that takes longer, or apply the migrations before the deploy with pg/migrate.Run in a job, and the app finds them applied: %w", err)
	}
	return err
}

// NoTransaction is the first line of a migration file that runs outside a transaction: the file
// holds one statement, written to be run again (CREATE INDEX CONCURRENTLY IF NOT EXISTS), since the
// statement and its record in migrate.Table are two steps.
const NoTransaction = "-- bites:no-transaction"

const (
	// lockTimeout is the lock_timeout a migration's transaction runs under once it holds the
	// advisory lock: a statement that cannot take its table lock in this time fails and the version
	// is tried again, so a migration waiting behind a long read does not queue the traffic of its
	// table behind it.
	lockTimeout = "3s"
	// lockAttempts is how many times a version is tried when its statement hits lockTimeout.
	lockAttempts = 5
	// recordTimeout bounds the record of a version that ran outside a transaction, which is written
	// even when the caller's context has ended: the statement is done and only the row says so.
	recordTimeout = 10 * time.Second
	// cleanupTimeout bounds rollback, close and unlock calls after ctx has ended.
	cleanupTimeout = 5 * time.Second
)

func cleanupCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
}

// lockKey is the advisory lock every Run takes, whatever its Sets: migrations of one database are
// applied one at a time.
const lockKey = "bites/pgmigrate"

const (
	qLock  = `SELECT pg_try_advisory_xact_lock(hashtextextended($1, 0))`
	qTable = `CREATE TABLE IF NOT EXISTS ` + migrate.Table + ` (
	set_name   text NOT NULL,
	version    integer NOT NULL,
	checksum   text NOT NULL,
	applied_at timestamptz NOT NULL DEFAULT now(),
	PRIMARY KEY (set_name, version)
)`
	qLockTimeout = `SET LOCAL lock_timeout = '` + lockTimeout + `'`
	qExists      = `SELECT to_regclass($1::text) IS NOT NULL`
	qApplied     = `SELECT version, checksum FROM ` + migrate.Table + ` WHERE set_name = $1 ORDER BY version`
	// qAppliedUnlocked is qApplied with other text, so a connection keeps a prepared statement of its
	// own for the read before the lock: its table name is resolved once, and a table of this name
	// made in an earlier schema of the search_path afterwards would not be seen by the same text.
	qAppliedUnlocked = qApplied + ` /* before the lock */`
	qRecord          = `INSERT INTO ` + migrate.Table + ` (set_name, version, checksum) VALUES ($1, $2, $3)`
)

// Run applies, set by set in the order given, every migration of sets that the database has not
// recorded, and returns once all are applied. Each version is one transaction: it takes the
// advisory lock, reads what is recorded, applies the next version's SQL and records it, so an
// instance that waited for another's lock finds the version applied and goes on; a version that
// fails rolls back alone, and the ones before it stay applied. A version holding a statement that
// begins or ends a transaction is not run (migrate.Migration.Check). Each applied version is logged on
// the app's logger (bites.Logger of ctx, slog.Default outside a Service's life) at Info.
//
// It returns an error, and applies nothing, for a Set that migrate.Set.Check refuses and two Sets
// of one name; it stops with an error at a recorded migration whose checksum differs from the
// Set's (a migration changed after it was applied: add a version instead), and at a migration
// that fails, naming its set and version. A Set whose recorded version is higher than its own
// (an older instance during a rolling deploy) is logged at Info and left as it is.
//
// When every set is already applied, Run only reads migrate.Table, takes no lock and writes
// nothing, so an app whose role may not create tables starts after a deploy job applied the
// migrations. Otherwise each version runs under a lock_timeout of 3 seconds once it holds the
// lock, and one whose statement cannot take its table lock is rolled back and tried again, up to 5
// times, so a migration waiting behind a long read does not queue the traffic of its table. Run
// sets no statement_timeout: the DB given decides, and the pool of pg.Open has 30 seconds, so a
// program that applies a longer migration gives Run a connection of its own (pg.Pool.Migrate does).
//
// A file whose first line is NoTransaction runs outside a transaction, alone on one connection
// under a session advisory lock; it needs db to be a *pgx.Conn or to have the Acquire method of a
// *pgxpool.Pool, and Run refuses it for any other DB. Before a CREATE INDEX CONCURRENTLY runs, an
// invalid index left by a build of it that failed, of the name and on the table the statement
// gives, is dropped.
func Run(ctx context.Context, db DB, sets ...migrate.Set) error {
	seen := map[string]bool{}
	for _, s := range sets {
		if err := s.Check(); err != nil {
			return fmt.Errorf("pg/migrate: %w", err)
		}
		if seen[s.Name] {
			return fmt.Errorf("pg/migrate: two sets are named %q; each set's name is the key of its versions, so give each owner of tables a name of its own", s.Name)
		}
		seen[s.Name] = true
	}
	if ok, err := upToDate(ctx, db, sets); err != nil || ok {
		return err
	}
	for _, s := range sets {
		for {
			done, err := stepRetrying(ctx, db, s)
			if err != nil {
				return err
			}
			if done {
				break
			}
		}
	}
	return nil
}

// step applies the next version of s, under the lock; done is true when there is none.
func step(ctx context.Context, db DB, s migrate.Set) (done bool, err error) {
	tx, err := lockedTx(ctx, db, s)
	if err != nil {
		return false, err
	}
	defer func() {
		c, cancel := cleanupCtx(ctx)
		defer cancel()
		tx.Rollback(c)
	}()
	if _, err := tx.Exec(ctx, qLockTimeout); err != nil {
		return false, fmt.Errorf("pg/migrate: set %q: setting lock_timeout: %w", s.Name, err)
	}
	if _, err := tx.Exec(ctx, qTable); err != nil {
		return false, fmt.Errorf("pg/migrate: creating %s: %w", migrate.Table, err)
	}
	at, err := applied(ctx, tx, qApplied, s)
	if err != nil {
		return false, err
	}
	if at >= s.Version() {
		if at > s.Version() {
			bites.Logger(ctx).Info("pg/migrate: the database is at a higher version of the set than this code (an older instance during a rolling deploy?), so nothing is applied", "set", s.Name, "database", at, "code", s.Version())
		}
		return true, tx.Commit(ctx)
	}
	m := s.Migrations[at]
	if err := m.Check(); err != nil {
		return false, fmt.Errorf("pg/migrate: set %q version %d was not run, and the versions before it stay applied: %w", s.Name, m.Version, err)
	}
	if isNoTransaction(m.SQL) {
		if err := tx.Commit(ctx); err != nil {
			return false, fmt.Errorf("pg/migrate: set %q version %d: %w", s.Name, m.Version, err)
		}
		return false, outsideTransaction(ctx, db, s, m)
	}
	if _, err := tx.Exec(ctx, m.SQL); err != nil {
		return false, fmt.Errorf("pg/migrate: set %q version %d failed and was rolled back, and the versions before it stay applied: %w", s.Name, m.Version, err)
	}
	if _, err := tx.Exec(ctx, qRecord, s.Name, m.Version, m.Checksum()); err != nil {
		return false, fmt.Errorf("pg/migrate: set %q version %d: recording it: %w", s.Name, m.Version, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("pg/migrate: set %q version %d: %w", s.Name, m.Version, err)
	}
	bites.Logger(ctx).Info("pg/migrate: applied", "set", s.Name, "version", m.Version)
	return m.Version == s.Version(), nil
}

// lockedTx begins a transaction that holds the advisory lock. The lock is tried and the transaction
// ended while another holds it, never waited for inside an open transaction: a version marked
// NoTransaction (CREATE INDEX CONCURRENTLY) waits for every open transaction to end while it holds
// the lock, so a transaction waiting for that lock would deadlock with it.
func lockedTx(ctx context.Context, db DB, s migrate.Set) (pgx.Tx, error) {
	for {
		tx, err := db.Begin(ctx)
		if err != nil {
			return nil, fmt.Errorf("pg/migrate: set %q: %w", s.Name, err)
		}
		var got bool
		if err := tx.QueryRow(ctx, qLock, lockKey).Scan(&got); err != nil {
			c, cancel := cleanupCtx(ctx)
			tx.Rollback(c)
			cancel()
			return nil, fmt.Errorf("pg/migrate: set %q: taking the lock: %w", s.Name, err)
		}
		if got {
			return tx, nil
		}
		c, cancel := cleanupCtx(ctx)
		tx.Rollback(c)
		cancel()
		select {
		case <-time.After(20 * time.Millisecond):
		case <-ctx.Done():
			return nil, fmt.Errorf("pg/migrate: set %q: waiting for the lock: %w", s.Name, ctx.Err())
		}
	}
}

// applied reads the versions of s the database has recorded, checks their checksums against s,
// and returns the highest.
func applied(ctx context.Context, tx querier, query string, s migrate.Set) (int, error) {
	rows, err := tx.Query(ctx, query, s.Name)
	if err != nil {
		return 0, fmt.Errorf("pg/migrate: set %q: reading %s: %w", s.Name, migrate.Table, err)
	}
	defer rows.Close()
	at := 0
	for rows.Next() {
		var v int
		var sum string
		if err := rows.Scan(&v, &sum); err != nil {
			return 0, fmt.Errorf("pg/migrate: set %q: %w", s.Name, err)
		}
		if v != at+1 {
			return 0, fmt.Errorf("pg/migrate: set %q: %s records version %d after version %d; a version was deleted from it by hand, so put its row back", s.Name, migrate.Table, v, at)
		}
		if v <= s.Version() && !s.Migrations[v-1].Matches(sum) {
			return 0, fmt.Errorf("pg/migrate: set %q: version %d was changed after it was applied (its checksum is %s in %s and %s in the code): a migration that was applied never changes, so bring its SQL back and add the change as version %d", s.Name, v, sum, migrate.Table, s.Migrations[v-1].Checksum(), s.Version()+1)
		}
		at = v
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("pg/migrate: set %q: %w", s.Name, err)
	}
	return at, nil
}

// querier is what applied reads through: a transaction or a connection.
type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// stepRetrying is step, run again when the statement of the version could not take its lock in
// lockTimeout (SQLSTATE 55P03), up to lockAttempts times with a wait that grows.
func stepRetrying(ctx context.Context, db DB, s migrate.Set) (bool, error) {
	for attempt := 1; ; attempt++ {
		done, err := step(ctx, db, s)
		var pe *pgconn.PgError
		if err == nil || !errors.As(err, &pe) || pe.Code != "55P03" || attempt >= lockAttempts {
			if err != nil && errors.As(err, &pe) && pe.Code == "55P03" {
				err = fmt.Errorf("%w (the statement could not take its lock in %s on each of %d attempts: run the migration when the table is less busy, or write it to take a lock for less time)", err, lockTimeout, lockAttempts)
			}
			return done, err
		}
		wait := time.Duration(attempt) * 500 * time.Millisecond
		bites.Logger(ctx).Warn("pg/migrate: a migration could not take its lock in "+lockTimeout+" and is tried again", "set", s.Name, "attempt", attempt, "of", lockAttempts, "wait", wait)
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return false, fmt.Errorf("pg/migrate: set %q: %w", s.Name, ctx.Err())
		}
	}
}

// upToDate reads migrate.Table without the lock and says whether every set is applied to its
// version, so an app that starts after a deploy job applied the migrations writes nothing and
// needs no right to create a table. A checksum that differs is the same error step gives. A table
// that does not exist yet, or a set that is behind, is false.
func upToDate(ctx context.Context, db DB, sets []migrate.Set) (bool, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("pg/migrate: %w", err)
	}
	defer func() {
		c, cancel := cleanupCtx(ctx)
		defer cancel()
		tx.Rollback(c)
	}()
	var exists bool
	if err := tx.QueryRow(ctx, qExists, migrate.Table).Scan(&exists); err != nil {
		return false, fmt.Errorf("pg/migrate: looking for %s: %w", migrate.Table, err)
	}
	if !exists {
		return false, nil
	}
	allUpToDate := true
	type newerSet struct {
		name     string
		at, code int
	}
	var newer []newerSet
	for _, s := range sets {
		at, err := applied(ctx, tx, qAppliedUnlocked, s)
		if err != nil {
			return false, err
		}
		if at < s.Version() {
			allUpToDate = false
			continue
		}
		if at > s.Version() {
			newer = append(newer, newerSet{name: s.Name, at: at, code: s.Version()})
		}
	}
	if !allUpToDate {
		return false, nil
	}
	for _, n := range newer {
		bites.Logger(ctx).Info("pg/migrate: the database is at a higher version of the set than this code (an older instance during a rolling deploy?), so nothing is applied", "set", n.name, "database", n.at, "code", n.code)
	}
	return true, tx.Commit(ctx)
}

// isNoTransaction says whether sql is a file that runs outside a transaction: its first line is
// NoTransaction.
func isNoTransaction(sql string) bool {
	first, _, _ := strings.Cut(sql, "\n")
	return strings.TrimSpace(first) == NoTransaction
}

// outsideTransaction runs a version marked NoTransaction: alone on one connection, under a
// session advisory lock, its statement and then its record, each outside a transaction.
func outsideTransaction(ctx context.Context, db DB, s migrate.Set, m migrate.Migration) error {
	c, release, err := connOf(ctx, db)
	if err != nil {
		return fmt.Errorf("pg/migrate: set %q version %d is marked %s: %w", s.Name, m.Version, NoTransaction, err)
	}
	defer release()
	if err := sessionLock(ctx, c); err != nil {
		return fmt.Errorf("pg/migrate: set %q version %d: taking the lock: %w", s.Name, m.Version, err)
	}
	defer func() {
		uctx, cancel := cleanupCtx(ctx)
		defer cancel()
		c.Exec(uctx, qSessionUnlock, lockKey)
	}()
	at, err := applied(ctx, c, qApplied, s)
	if err != nil {
		return err
	}
	if at >= m.Version {
		return nil // another instance applied it while this one waited for the lock
	}
	if err := dropInvalidIndexes(ctx, c, m.SQL); err != nil {
		return fmt.Errorf("pg/migrate: set %q version %d: %w", s.Name, m.Version, err)
	}
	if _, err := c.Exec(ctx, m.SQL); err != nil {
		return fmt.Errorf("pg/migrate: set %q version %d failed outside a transaction, so nothing of it was rolled back and an index it left half built is dropped when it runs again: %w", s.Name, m.Version, err)
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	if _, err := c.Exec(rctx, qRecord, s.Name, m.Version, m.Checksum()); err != nil {
		return fmt.Errorf("pg/migrate: set %q version %d: recording it: %w", s.Name, m.Version, err)
	}
	bites.Logger(ctx).Info("pg/migrate: applied", "set", s.Name, "version", m.Version, "transaction", false)
	return nil
}

// sessionLock takes the session advisory lock of a version that runs outside a transaction on c.
// The lock is tried, and while another holds it tried again after a pause with no statement open,
// never waited for in the database: a statement that waits holds a snapshot, and the CREATE INDEX
// CONCURRENTLY of the instance that holds the lock waits for every older snapshot to end, so the
// two would deadlock. The pause grows from 20 milliseconds to half a second, since a build of an
// index takes long, and is jittered so instances that started together do not ask together.
func sessionLock(ctx context.Context, c *pgx.Conn) error {
	for pause := 20 * time.Millisecond; ; pause = min(2*pause, 500*time.Millisecond) {
		var got bool
		if err := c.QueryRow(ctx, qSessionLock, lockKey).Scan(&got); err != nil {
			return err
		}
		if got {
			return nil
		}
		select {
		case <-time.After(pause/2 + rand.N(pause/2+1)):
		case <-ctx.Done():
			return fmt.Errorf("waiting for another instance to finish its version: %w", ctx.Err())
		}
	}
}

const (
	qSessionLock   = `SELECT pg_try_advisory_lock(hashtextextended($1, 0))`
	qSessionUnlock = `SELECT pg_advisory_unlock(hashtextextended($1, 0))`
	qInvalid       = `SELECT format('%I.%I', n.nspname, c.relname)
		FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE NOT i.indisvalid AND i.indrelid = to_regclass($1::text) AND c.relname = $2::text::name`
)

// connOf is the one connection a version outside a transaction runs on, and what gives it back.
func connOf(ctx context.Context, db DB) (*pgx.Conn, func(), error) {
	switch d := db.(type) {
	case *pgx.Conn:
		return d, func() {}, nil
	case interface {
		Acquire(context.Context) (*pgxpool.Conn, error)
	}:
		pc, err := d.Acquire(ctx)
		if err != nil {
			return nil, nil, err
		}
		return pc.Conn(), pc.Release, nil
	}
	return nil, nil, fmt.Errorf("the DB given to Run is a %T, which is not one connection, and a session lock needs one: give Run a *pgx.Conn (pgx.Connect) or a *pgxpool.Pool, or let pg.Pool.Migrate run it", db)
}

// dropInvalidIndexes drops what a CREATE INDEX CONCURRENTLY that failed leaves behind, which IF
// NOT EXISTS would take for the index: the invalid index of the name the statement gives, on the
// table it names, resolved on the search_path as the statement resolves it. No other index is
// touched, since it may be another build still running.
func dropInvalidIndexes(ctx context.Context, c *pgx.Conn, sql string) error {
	name, table, ok := concurrentIndex(sql)
	if !ok {
		return nil
	}
	var index string
	switch err := c.QueryRow(ctx, qInvalid, table, name).Scan(&index); {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("looking for an invalid index: %w", err)
	}
	if _, err := c.Exec(ctx, `DROP INDEX CONCURRENTLY IF EXISTS `+index); err != nil {
		return fmt.Errorf("dropping the invalid index %s left by a build that failed: %w", index, err)
	}
	bites.Logger(ctx).Warn("pg/migrate: dropped an invalid index a failed build left, before it is built again", "index", index)
	return nil
}
