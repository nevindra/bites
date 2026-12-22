// Package cache is a cache.Store over Postgres: an application that runs several instances
// behind one balancer and has no Redis keeps its cache, its counters and its locks in the Postgres it
// already has, so they are one for the application and not one for each instance (ADR 0105).
//
// An entry is one row: the key, the bytes and the end of the entry in microseconds. By default
// every expiration is judged on Postgres's clock (statement_timestamp()) so instances whose clocks
// differ agree on every lock and TTL; when ctx carries a test clock (bitetest.Clock), bites.Now(ctx)
// is used so advancing the test clock moves the store. What Get returns as Entry.Expires is on the
// app's clock: bites.Now(ctx) plus the life the row has left.
// Every change is one statement and so one round trip, atomic for the key across every instance: an
// INSERT ... ON CONFLICT DO UPDATE that takes the row lock decides who adds a free key and how a
// counter adds up, and a DELETE or an UPDATE that names the value is how a lock is released or
// extended by its owner only. An expired row is never returned; the Store's Run deletes it to free
// the space. The package depends on github.com/jackc/pgx/v5 and modules/pg.
//
// The table is UNLOGGED: a cache is state that costs nothing to lose, and skipping the write-ahead
// log makes a write several times cheaper. A crash of Postgres, or a failover to a replica, empties
// it, and with it the locks held in it: the holders of those locks keep working and another
// caller may take them. The Store is a Component: give it to app.Manage beside the pool, which
// makes its table at start (Migrations) and checks it (Check), and whose Run deletes the expired
// rows:
//
//	import pgcache "github.com/nevindra/bites/modules/pg/cache"
//
//	pool := pg.Open(url, pg.Options{})
//	store := pgcache.New(pool)
//	app.Manage(pool, store)
//	c := cache.New(cache.Options{Store: store})
package cache

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"regexp"
	"runtime"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/cache"
	"github.com/nevindra/bites/job"
	"github.com/nevindra/bites/migrate"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pg/internal/checkhook"
	"github.com/nevindra/bites/modules/pg/internal/store"
)

// DefaultTable is the table used when Options.Table is empty.
const DefaultTable = "bites_cache"

// DefaultSweepEvery is how often expired rows are deleted when Options.SweepEvery is zero.
const DefaultSweepEvery = 10 * time.Minute

// sweepBatch is how many rows one DELETE removes, so a sweep after a long outage holds no lock on the
// whole table and no long transaction.
const sweepBatch = 1000

// maxTable keeps the index name, which adds a suffix, inside Postgres's 63 bytes.
const maxTable = 50

var tableName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

var _ cache.Store = (*Store)(nil)

// Options are the settings of New.
type Options struct {
	// Table is the table the entries are kept in: a plain identifier of letters, digits and
	// underscores that does not start with a digit, at most 50 bytes. Empty means "bites_cache".
	// Caches that must not meet use different Prefixes, or different tables.
	Table string
	// SweepEvery is how often Run deletes expired rows. Zero means 10 minutes. An expired
	// row is never read, so the sweep only frees space.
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

// Store implements cache.Store over Postgres. Make one with New; the zero value is not usable. It is
// safe for concurrent use, and any number of instances may share a table.
type Store struct {
	db     pg.DB
	opt    Options
	table  string // quoted
	q      queries
	target bites.Migrator // the pool of a second database, nil for the default one

	mu      sync.Mutex
	running bool
}

type queries struct{ get, set, add, del, delIf, extendIf, incr, sweep, schema string }

// New returns a Store on db with the defaults of Options: the table "bites_cache", a sweep every
// ten minutes. It connects nothing and creates nothing: give the Store to app.Manage beside the
// pool, which makes its table and checks it at start. It panics, naming the line that called it,
// when db is nil.
func New(db pg.DB) *Store {
	return newStore(db, Options{}, callerWhere(2))
}

// NewWith is New with the knobs of Options. It panics, naming the line that called it, when db is
// nil, Table is not a plain identifier of at most 50 bytes, or SweepEvery is negative.
func NewWith(db pg.DB, o Options) *Store {
	return newStore(db, o, callerWhere(2))
}

// callerWhere is "file.go:N" of the caller skip frames up.
func callerWhere(skip int) string {
	_, file, line, _ := runtime.Caller(skip)
	return fmt.Sprintf("%s:%d", filepath.Base(file), line)
}

func newStore(db pg.DB, o Options, where string) *Store {
	fail := func(format string, args ...any) {
		panic(fmt.Sprintf("pg/cache.New: %s\n\tregistered at %s", fmt.Sprintf(format, args...), where))
	}
	if db == nil || store.NilPointer(db) {
		fail("db is nil: give the application's pool, such as the *pg.Pool of pg.Open(url, pg.Options{}), or any pg.DB")
	}
	if o.Table == "" {
		o.Table = DefaultTable
	}
	if len(o.Table) > maxTable || !tableName.MatchString(o.Table) {
		fail("Table %q is not a plain identifier: give letters, digits and underscores, not starting with a digit, at most %d bytes, or leave it empty for %q", o.Table, maxTable, DefaultTable)
	}
	if o.SweepEvery < 0 {
		fail("SweepEvery is %v, which is not a time: give a positive duration, or zero for %v", o.SweepEvery, DefaultSweepEvery)
	}
	if o.SweepEvery == 0 {
		o.SweepEvery = DefaultSweepEvery
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	t := `"` + o.Table + `"`
	s := &Store{db: db, opt: o, table: t}
	s.target = checkhook.Target(db)
	// $N is NULL unless ctx carries a custom clock (such as bitetest.Clock), else Postgres's
	// statement_timestamp() in Unix microseconds, so instances with skewed clocks agree on every
	// lock and TTL.
	nowSQL := func(n int) string {
		return fmt.Sprintf("coalesce($%d::bigint, trunc(extract(epoch from statement_timestamp()) * 1000000)::bigint)", n)
	}
	s.q = queries{
		// $1 key, $2 now (microseconds, or NULL for statement_timestamp()). A row is live while
		// expires > now. It answers the life the row has left, not its end, which is on this
		// statement's clock and not the app's.
		get: `SELECT value, expires - ` + nowSQL(2) + ` FROM ` + t + ` WHERE key = $1 AND expires > ` + nowSQL(2),
		// $1 key, $2 value, $3 now (or NULL), $4 ttl in microseconds
		set: `INSERT INTO ` + t + ` (key, value, expires) VALUES ($1, $2, ` + nowSQL(3) + ` + $4)
ON CONFLICT (key) DO UPDATE SET value = excluded.value, expires = excluded.expires`,
		// $1 key, $2 value, $3 now (or NULL), $4 ttl in microseconds: the conflicting row is
		// replaced only when it has expired; otherwise the statement holds the row's lock, writes
		// nothing and affects no row.
		add: `INSERT INTO ` + t + ` AS t (key, value, expires) VALUES ($1, $2, ` + nowSQL(3) + ` + $4)
ON CONFLICT (key) DO UPDATE SET value = excluded.value, expires = excluded.expires WHERE t.expires <= ` + nowSQL(3),
		del:   `WITH d AS (DELETE FROM ` + t + ` WHERE key = $1 RETURNING expires) SELECT coalesce(bool_or(expires > ` + nowSQL(2) + `), false) FROM d`,
		delIf: `DELETE FROM ` + t + ` WHERE key = $1 AND value = $2 AND expires > ` + nowSQL(3),
		// $1 key, $2 value, $3 now (or NULL), $4 ttl in microseconds: only a live row holding the
		// value moves.
		extendIf: `UPDATE ` + t + ` SET expires = ` + nowSQL(3) + ` + $4 WHERE key = $1 AND expires > ` + nowSQL(3) + ` AND value = $2`,
		// $1 key, $2 delta, $3 now (or NULL), $4 ttl in microseconds for a new counter. A new or
		// expired counter starts at the delta and takes the new end; a live one adds and keeps its
		// end. The cast refuses a value that is not an integer and a sum past an int64, and the
		// statement then changes nothing.
		incr: `INSERT INTO ` + t + ` AS t (key, value, expires) VALUES ($1, convert_to($2::bigint::text, 'UTF8'), ` + nowSQL(3) + ` + $4)
ON CONFLICT (key) DO UPDATE SET
	value = CASE WHEN t.expires <= ` + nowSQL(3) + ` THEN excluded.value ELSE convert_to((convert_from(t.value, 'UTF8')::bigint + $2::bigint)::text, 'UTF8') END,
	expires = CASE WHEN t.expires <= ` + nowSQL(3) + ` THEN excluded.expires ELSE t.expires END
RETURNING convert_from(value, 'UTF8')::bigint`,
		sweep:  fmt.Sprintf(`DELETE FROM %[1]s WHERE key IN (SELECT key FROM %[1]s WHERE expires <= %s LIMIT %d FOR UPDATE SKIP LOCKED)`, t, nowSQL(1), sweepBatch),
		schema: schemaSQL(o.Table),
	}
	return s
}

func schemaSQL(table string) string {
	t := `"` + table + `"`
	return fmt.Sprintf(`CREATE UNLOGGED TABLE IF NOT EXISTS %[1]s (
	key     text PRIMARY KEY,
	value   bytea NOT NULL,
	expires bigint NOT NULL
);
CREATE INDEX IF NOT EXISTS "%[2]s_expires_idx" ON %[1]s (expires);
`, t, table)
}

// Migrations returns the schema of the cache table as a migrate.Set named "pgcache/<table>"
// without instantiating a Store, for tools and startup paths that run pg/migrate.Run before
// constructing Components. Omit table (or pass "") for the default table ("bites_cache"), or pass
// one plain identifier matching Options.Table. It panics, naming the line that called it, if more
// than one table is given or the table name is not a plain identifier of at most 50 bytes.
func Migrations(table ...string) migrate.Set {
	_, file, line, _ := runtime.Caller(1)
	where := fmt.Sprintf("%s:%d", filepath.Base(file), line)
	if len(table) > 1 {
		panic(fmt.Sprintf("pg/cache.Migrations: takes at most one table name, got %d: omit it for %q, or give one table name\n\tregistered at %s", len(table), DefaultTable, where))
	}
	name := DefaultTable
	if len(table) == 1 && table[0] != "" {
		name = table[0]
	}
	if len(name) > maxTable || !tableName.MatchString(name) {
		panic(fmt.Sprintf("pg/cache.Migrations: Table %q is not a plain identifier: give letters, digits and underscores, not starting with a digit, at most %d bytes, or leave it empty for %q\n\tregistered at %s", name, maxTable, DefaultTable, where))
	}
	return migrate.Set{Name: "pgcache/" + name, Migrations: []migrate.Migration{{Version: 1, SQL: schemaSQL(name)}}}
}

// Migrations is the schema of the Store's table as a migrate.Set named "pgcache/<table>": version 1
// creates the table (UNLOGGED, so a crash of Postgres empties it) and its index, each statement
// with IF NOT EXISTS. The app runs it at start when the Store is given to Manage beside the pool.
// When Options.ExternalSchema is true, it returns the zero migrate.Set{} so app.Manage does not run
// bites migrations or create bites_migrations; use the package-level Migrations function to obtain
// the DDL. A release that changes the table adds a version and never changes one that was released.
func (s *Store) Migrations() migrate.Set {
	if s.opt.ExternalSchema {
		return migrate.Set{}
	}
	return migrate.Set{Name: "pgcache/" + s.opt.Table, Migrations: []migrate.Migration{{Version: 1, SQL: s.q.schema}}}
}

// MigrationTarget is the pool of the second database (pg.Options.Database) the Store was made on, and
// nil for the default database's or a DB that is not a pg.Pool: what makes the Store a
// bites.MigrationTarget, so app.Manage applies Migrations on that database. It needs the pool's
// Secondary() given to Manage.
func (s *Store) MigrationTarget() bites.Migrator { return s.target }

// ComponentName is how the log and the errors of the app call the Store: "pgcache/<table>" (Options.Table,
// so "pgcache/bites_cache" by default).
func (s *Store) ComponentName() string { return "pgcache/" + s.opt.Table }

var requiredColumns = []string{"key", "value", "expires"}

// Check is the Store's start-up check, run by the app after it has run the migrations: it reads the
// table's schema version and looks for the table in the current schema, and refuses a table behind
// Migrations, with the error of migrate.Set.Behind, which says to give the Store to app.Manage
// beside the pool, or one that is not there. When Options.ExternalSchema is true, it verifies via
// Postgres catalogs that the table and every required column exist instead of reading
// bites_migrations. A Store that is not given to Manage at all fails at its first call.
func (s *Store) Check(ctx context.Context) error {
	if s.opt.ExternalSchema {
		return store.CheckExternal(ctx, s.db, "pg/cache", store.TableSpec{Name: s.opt.Table, Columns: requiredColumns})
	}
	return store.Check(ctx, s.db, "pg/cache", s.Migrations(), s.opt.Table)
}

// customNow reports whether ctx carries a non-real clock (such as bitetest.Clock, which has no
// monotonic reading, unlike time.Now()). When true it returns that clock's time; otherwise the
// store lets Postgres decide the time with statement_timestamp().
func customNow(ctx context.Context) (time.Time, bool) {
	t := bites.Now(ctx)
	if t == t.Round(0) {
		return t, true
	}
	return time.Time{}, false
}

func nowArg(ctx context.Context) any {
	if t, ok := customNow(ctx); ok {
		return t.UnixMicro()
	}
	return nil
}

// when checks the context and the ttl and returns the now SQL argument (microseconds when a custom
// clock is active, nil for statement_timestamp()) and the ttl in microseconds. A ttl under a
// microsecond is one, so the entry does not end as it is made.
func when(ctx context.Context, ttl time.Duration) (now any, ttlUs int64, err error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	if ttl <= 0 {
		return nil, 0, fmt.Errorf("pg/cache: ttl is %v: an entry must live a positive time", ttl)
	}
	ttl = max(ttl, time.Microsecond)
	if t, ok := customNow(ctx); ok {
		n := t.UnixMicro()
		return n, t.Add(ttl).UnixMicro() - n, nil
	}
	return nil, ttl.Microseconds(), nil
}

// Get returns the live entry under key.
func (s *Store) Get(ctx context.Context, key string) (cache.Entry, bool, error) {
	if err := ctx.Err(); err != nil {
		return cache.Entry{}, false, err
	}
	var (
		v    []byte
		left int64
	)
	// Read before the query, so Expires is never later than the end the server holds.
	now := bites.Now(ctx)
	err := s.db.QueryRow(ctx, s.q.get, key, nowArg(ctx)).Scan(&v, &left)
	if errors.Is(err, pgx.ErrNoRows) {
		return cache.Entry{}, false, nil
	}
	if err != nil {
		return cache.Entry{}, false, fmt.Errorf("pg/cache: get: %w", s.unmanaged(err))
	}
	return cache.Entry{Value: v, Expires: now.Add(time.Duration(left) * time.Microsecond)}, true, nil
}

// Set replaces key with value, ending ttl from now.
func (s *Store) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	now, ttlUs, err := when(ctx, ttl)
	if err != nil {
		return err
	}
	if value == nil {
		value = []byte{}
	}
	if _, err := s.db.Exec(ctx, s.q.set, key, value, now, ttlUs); err != nil {
		return fmt.Errorf("pg/cache: set: %w", s.unmanaged(err))
	}
	return nil
}

// Add sets key only when no live entry holds it: one statement that locks the row.
func (s *Store) Add(ctx context.Context, key string, value []byte, ttl time.Duration) (bool, error) {
	now, ttlUs, err := when(ctx, ttl)
	if err != nil {
		return false, err
	}
	if value == nil {
		value = []byte{}
	}
	tag, err := s.db.Exec(ctx, s.q.add, key, value, now, ttlUs)
	if err != nil {
		return false, fmt.Errorf("pg/cache: add: %w", s.unmanaged(err))
	}
	return tag.RowsAffected() == 1, nil
}

// Delete removes key and says whether a live entry was removed.
func (s *Store) Delete(ctx context.Context, key string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	var live bool
	if err := s.db.QueryRow(ctx, s.q.del, key, nowArg(ctx)).Scan(&live); err != nil {
		return false, fmt.Errorf("pg/cache: delete: %w", s.unmanaged(err))
	}
	return live, nil
}

// DeleteIf removes key only when its live entry holds exactly value.
func (s *Store) DeleteIf(ctx context.Context, key string, value []byte) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if value == nil {
		value = []byte{}
	}
	tag, err := s.db.Exec(ctx, s.q.delIf, key, value, nowArg(ctx))
	if err != nil {
		return false, fmt.Errorf("pg/cache: delete if: %w", s.unmanaged(err))
	}
	return tag.RowsAffected() == 1, nil
}

// ExtendIf makes key's live entry end ttl from now only when it holds exactly value: one UPDATE.
func (s *Store) ExtendIf(ctx context.Context, key string, value []byte, ttl time.Duration) (bool, error) {
	now, ttlUs, err := when(ctx, ttl)
	if err != nil {
		return false, err
	}
	if value == nil {
		value = []byte{}
	}
	tag, err := s.db.Exec(ctx, s.q.extendIf, key, value, now, ttlUs)
	if err != nil {
		return false, fmt.Errorf("pg/cache: extend if: %w", s.unmanaged(err))
	}
	return tag.RowsAffected() == 1, nil
}

// Increment adds delta to the integer under key; see cache.Store.Increment.
func (s *Store) Increment(ctx context.Context, key string, delta int64, ttl time.Duration) (int64, error) {
	now, ttlUs, err := when(ctx, ttl)
	if err != nil {
		return 0, err
	}
	var n int64
	if err := s.db.QueryRow(ctx, s.q.incr, key, delta, now, ttlUs).Scan(&n); err != nil {
		// 22P02 is a value that is not a number, 22003 one past an int64 and 22021 one that is not
		// text, each from the casts of queries.incr.
		var pe *pgconn.PgError
		if errors.As(err, &pe) && (pe.Code == "22P02" || pe.Code == "22003" || pe.Code == "22021") {
			return 0, fmt.Errorf("pg/cache: increment: the entry is not an integer, or the sum overflows an int64, so nothing changed: increment only keys that Increment made (%w)", err)
		}
		return 0, fmt.Errorf("pg/cache: increment: %w", s.unmanaged(err))
	}
	return n, nil
}

// Sweep deletes the rows whose entry has ended, in batches of 1000, and returns how many. It is what
// Run does every SweepEvery. Several instances may sweep at once: a row being deleted by one
// is skipped by the others. It uses Postgres's clock (statement_timestamp()), or bites.Now(ctx) when
// ctx carries a test clock.
func (s *Store) Sweep(ctx context.Context) (int, error) {
	now := nowArg(ctx)
	total := 0
	for {
		tag, err := s.db.Exec(ctx, s.q.sweep, now)
		if err != nil {
			return total, fmt.Errorf("pg/cache: sweep: %w", s.unmanaged(err))
		}
		n := int(tag.RowsAffected())
		total += n
		if n < sweepBatch {
			return total, nil
		}
	}
}

// Run deletes the expired rows every SweepEvery until ctx ends, and returns once a sweep in progress
// has returned: the app calls it, in its own goroutine, when the Store is given to Manage. It
// sweeps first after one SweepEvery, on the app's clock. A failed sweep is logged and tried again at
// the next tick. A sweep deletes the expired rows of every Cache in the table, so an application
// with several Stores on one table gives Manage one of them only; Stores on different tables each
// run their own. A Store is run once at a time: a second Run while one goes on returns an error.
func (s *Store) Run(ctx context.Context) error {
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return errors.New("pg/cache: the Store is already running: give Manage one Store for a table, not two, and not the same Store twice")
	}
	s.running = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.running = false
		s.mu.Unlock()
	}()
	return job.Every(s.ComponentName(), s.opt.SweepEvery, func(ctx context.Context) error {
		n, err := s.Sweep(ctx)
		if err != nil {
			return fmt.Errorf("%w (table %s, %d rows deleted before it failed)", err, s.opt.Table, n)
		}
		if n > 0 {
			s.opt.Log.Info("pg/cache: swept expired cache rows", "table", s.opt.Table, "deleted", n)
		}
		return nil
	}).Run(ctx)
}

// unmanaged adds to the error of a table that does not exist (42P01) what usually makes it: the
// Store was not given to app.Manage beside the pool, so its migrations never ran. It costs a
// type assertion on an error, never on a request that succeeds.
func (s *Store) unmanaged(err error) error {
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "42P01" {
		if s.opt.ExternalSchema {
			return fmt.Errorf("%w; ExternalSchema is true, so apply the DDL from pg/cache.Migrations() with your external migration tool for table %s", err, s.opt.Table)
		}
		return fmt.Errorf("%w; the table %s is made by the Store's migrations: give the Store to app.Manage beside the pool, as app.Manage(db, store)", err, s.opt.Table)
	}
	return err
}
