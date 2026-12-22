// Package ratelimit is a limit.Store over Postgres: an application that runs several instances
// behind one balancer keeps the buckets of its limit.Rate limiters in the Postgres it already has,
// so a limit holds for the application and not for each instance (ADR 0085, ADR 0055).
//
// A bucket is one row: the SHA-256 of the limiter's Name and the key (keys hold emails and IP
// addresses, which a dump of the table then does not hand out) and one number, the time the bucket is next full (GCRA, the
// algorithm of the in-memory store). Take is one statement, and so one round trip when it allows
// (a refusal reads the row in a second one, for how long to wait), that spends a
// request atomically with INSERT ... ON CONFLICT DO UPDATE: two instances taking at once cannot
// both get the last request, with no lock held beyond the statement. The time is bites.Now(ctx),
// the application's clock, not Postgres's, so instances whose clocks differ by a skew differ in
// their limit by at most that skew. The package depends on github.com/jackc/pgx/v5.
//
// The table is UNLOGGED: a bucket is state that costs nothing to lose (an empty table is every
// bucket full), and skipping the write-ahead log makes a Take about forty times cheaper. A crash of
// Postgres, or a failover to a replica, empties it.
//
// One Store serves every limiter of the application: each limit.Rate's Name reaches Take in
// Take.Limiter and is hashed in front of the key, so two limiters never share a bucket.
//
// A Store is a Component (ADR 0079): give it to app.Manage after the pg.Pool it runs on, and the
// app makes its table at start (the Pool applies Migrations), refuses to start on a table behind
// them (Check), and deletes idle rows while it serves (Run); there is no migration to run by hand
// and no sweep to start:
//
//	db := pg.Open(cfg.DatabaseURL, pg.Options{})
//	store := ratelimit.New(db)
//	app.Manage(db, store)
//	perEmail := limit.NewRate(limit.RateOptions{Name: "login", Limit: 5, Period: time.Minute, Store: store, OnStoreError: limit.FailClosed})
package ratelimit

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"path/filepath"
	"regexp"
	"runtime"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/job"
	"github.com/nevindra/bites/limit"
	"github.com/nevindra/bites/migrate"
	"github.com/nevindra/bites/modules/pg/internal/checkhook"
	"github.com/nevindra/bites/modules/pg/internal/store"
)

// defaultTable is the table used when Options.Table is empty: "bites_ratelimit".
const defaultTable = "bites_ratelimit"

// defaultSweepEvery is how often idle rows are deleted when Options.SweepEvery is zero: 10 minutes.
const defaultSweepEvery = 10 * time.Minute

// sweepGrace is how long a bucket must have been full before the sweep deletes its row. A full
// bucket is what a new key gets, so deleting it loses nothing; the grace keeps that true when the
// clock of the instance that sweeps is ahead of the clock of the one that wrote the row.
const sweepGrace = time.Minute

// sweepBatch is how many idle rows one DELETE removes, so a sweep after a long outage holds no
// lock on the whole table and no long transaction.
const sweepBatch = 1000

// takeTries is how many times Take runs its statement when the row it was refused by is deleted
// before it can be read.
const takeTries = 3

// maxTable keeps the index name, which adds a suffix, inside Postgres's 63 bytes.
const maxTable = 50

var tableName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

var _ limit.Store = (*Store)(nil)

// DB is where the Store runs its statements: the two methods of pgx it calls, so the *pg.Pool of
// pg.Open, a *pgxpool.Pool, a *pgx.Conn and a pg.DB all satisfy it, and nothing needs wrapping. The
// Store never closes it: the app closes the pool after it has stopped the Store.
type DB interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Options are the settings of NewWith. The zero Options is New's: the default table, a sweep every
// ten minutes, the default logger.
type Options struct {
	// Table is the table the buckets are kept in: a plain identifier of letters, digits and
	// underscores that does not start with a digit, at most 50 bytes. Empty means
	// "bites_ratelimit".
	Table string
	// SweepEvery is how often Run deletes idle rows. Zero means 10 minutes. A row that is idle is
	// the same as no row, so the sweep only frees space.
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

// Store implements limit.Store over Postgres. Make one with New; the zero value is not usable. It
// is safe for concurrent use, any number of limiters may share it, and any number of instances
// may share a table.
type Store struct {
	db     DB
	opt    Options
	table  string // quoted
	q      queries
	target bites.Migrator // the pool of a second database, nil for the default one

	sweeper job.Task
	running atomic.Bool
}

type queries struct{ take, read, reset, sweep, schema string }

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
		panic(fmt.Sprintf("pg/ratelimit.%s: %s\n\tregistered at %s", fn, fmt.Sprintf(format, args...), where))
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
		// $1 key hash, $2 now, $3 the spend (cost intervals), $4 the bucket's length (burst
		// intervals), all in nanoseconds. The spend is the insert of a new key (always allowed,
		// since a cost of at most the burst is checked before the call) or the update of a key
		// whose bucket, after this spend, is at most the bucket's length ahead of now. When the
		// WHERE is false the row is locked and left as it is (no new version is written) and the
		// statement returns no row: the request is refused, and read asks what the row holds.
		take: `INSERT INTO ` + t + ` AS t (key_hash, tat) VALUES ($1, $2::bigint + $3::bigint)
	ON CONFLICT (key_hash) DO UPDATE SET tat = GREATEST(t.tat, $2::bigint) + $3::bigint
	WHERE GREATEST(t.tat, $2::bigint) + $3::bigint - $2::bigint <= $4::bigint
	RETURNING tat`,
		read:   `SELECT tat FROM ` + t + ` WHERE key_hash = $1`,
		reset:  `DELETE FROM ` + t + ` WHERE key_hash = $1`,
		sweep:  fmt.Sprintf(`DELETE FROM %[1]s WHERE key_hash IN (SELECT key_hash FROM %[1]s WHERE tat < $1 LIMIT %d FOR UPDATE SKIP LOCKED)`, t, sweepBatch),
		schema: schemaSQL(o.Table),
	}
	s.sweeper = job.Every(s.ComponentName(), o.SweepEvery, func(ctx context.Context) error {
		n, err := s.Sweep(ctx)
		if err != nil {
			return fmt.Errorf("%w (table %s, %d rows deleted before it failed)", err, s.opt.Table, n)
		}
		if n > 0 {
			s.opt.Log.Info("pg/ratelimit: swept idle rate limit buckets", "table", s.opt.Table, "deleted", n)
		}
		return nil
	})
	return s
}

func schemaSQL(table string) string {
	t := `"` + table + `"`
	return fmt.Sprintf(`CREATE UNLOGGED TABLE IF NOT EXISTS %[1]s (
	key_hash bytea PRIMARY KEY,
	tat      bigint NOT NULL
);
CREATE INDEX IF NOT EXISTS "%[2]s_tat_idx" ON %[1]s (tat);
`, t, table)
}

// Migrations returns the schema of the rate limit table as a migrate.Set named
// "pgratelimit/<table>" without instantiating a Store, for tools and startup paths that run
// pg/migrate.Run before constructing Components. Omit table (or pass "") for the default table
// ("bites_ratelimit"), or pass one plain identifier matching Options.Table. It panics, naming the
// line that called it, if more than one table is given or the table name is not a plain identifier
// of at most 50 bytes.
func Migrations(table ...string) migrate.Set {
	_, file, line, _ := runtime.Caller(1)
	where := fmt.Sprintf("%s:%d", filepath.Base(file), line)
	if len(table) > 1 {
		panic(fmt.Sprintf("pg/ratelimit.Migrations: takes at most one table name, got %d: omit it for %q, or give one table name\n\tregistered at %s", len(table), defaultTable, where))
	}
	name := defaultTable
	if len(table) == 1 && table[0] != "" {
		name = table[0]
	}
	if len(name) > maxTable || !tableName.MatchString(name) {
		panic(fmt.Sprintf("pg/ratelimit.Migrations: Table %q is not a plain identifier: give letters, digits and underscores, not starting with a digit, at most %d bytes, or leave it empty for %q\n\tregistered at %s", name, maxTable, defaultTable, where))
	}
	return migrate.Set{Name: "pgratelimit/" + name, Migrations: []migrate.Migration{{Version: 1, SQL: schemaSQL(name)}}}
}

// Migrations is the schema of the Store's table as a migrate.Set named "pgratelimit/<table>": version
// 1 creates the table (UNLOGGED, so a crash of Postgres empties it and every bucket is full again) and its index, each statement with IF NOT EXISTS, so a table made before versions existed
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
	return migrate.Set{Name: "pgratelimit/" + s.opt.Table, Migrations: []migrate.Migration{{Version: 1, SQL: s.q.schema}}}
}

// MigrationTarget is the pool of the second database (pg.Options.Database) the Store was made on, and
// nil for the default database's or a DB that is not a pg.Pool: what makes the Store a
// bites.MigrationTarget, so app.Manage applies Migrations on that database. It needs the pool's
// Secondary() given to Manage.
func (s *Store) MigrationTarget() bites.Migrator { return s.target }

// ComponentName is what the log and the errors of a failed start call the Store by:
// "pgratelimit/<table>" (Options.Table, so "pgratelimit/bites_ratelimit" by default).
func (s *Store) ComponentName() string { return "pgratelimit/" + s.opt.Table }

var requiredColumns = []string{"key_hash", "tat"}

// Check is the Store's check at start, run by app.Manage after the pool has migrated: it reads the
// schema version of the table and looks for the table in the current schema, and fails the start,
// naming the Store, for a table behind Migrations (the Store was not given to app.Manage beside the
// pool, or the pool is not the one the Store runs on) or one that is not there. When
// Options.ExternalSchema is true, it verifies via Postgres catalogs that the table and every
// required column exist instead of reading bites_migrations. It returns nil otherwise.
func (s *Store) Check(ctx context.Context) error {
	if s.opt.ExternalSchema {
		return store.CheckExternal(ctx, s.db, "pg/ratelimit", store.TableSpec{Name: s.opt.Table, Columns: requiredColumns})
	}
	return store.Check(ctx, s.db, "pg/ratelimit", s.Migrations(), s.opt.Table)
}

// hash is the key a bucket is stored under: the key is never written to the table. The limiter's
// Name is hashed in front of it with its length, so a Name and a key cannot be shifted into one
// another. It is the hash the Store wrote when the Name was an option of the Store, so a table
// made then keeps its buckets.
func hash(limiter, key string) []byte {
	h := sha256.New()
	h.Write(binary.BigEndian.AppendUint64(nil, uint64(len(limiter))))
	h.Write([]byte(limiter))
	h.Write([]byte(key))
	return h.Sum(nil)
}

// Take spends t.Cost requests (one when 0) of the bucket of t.Key for the limiter t.Limiter at
// bites.Now(ctx), for a bucket of t.Burst requests that earns one back every t.Interval, with one
// statement and so one round trip when it allows, and says what is left (see limit.Store). A
// refusal reads the row in a second statement, after the one that refused it, so RetryAfter and
// Reset are what the bucket holds then, not what it held before the takes it waited for; when a
// Reset or a Sweep deleted the row between the two, the take is tried again, three times at most. It is atomic for a limiter and a key across every instance that
// shares the table. A request that is refused changes nothing, so a client that keeps trying does
// not push its own retry time away. The time is the application's clock, never Postgres's: see
// ADR 0085 for what a skew between instances does. A burst under one, an interval that is not
// positive, a cost that is negative or above the burst, or a bucket whose length does not fit in
// nanoseconds in an int64 is an error that says so, as is any failure of the database, which a
// limit.Rate answers as a 500.
func (s *Store) Take(ctx context.Context, tk limit.Take) (limit.Decision, error) {
	burst, interval, cost := tk.Burst, tk.Interval, max(tk.Cost, 1)
	switch {
	case burst < 1:
		return limit.Decision{}, fmt.Errorf("pg/ratelimit: burst is %d: a bucket holds at least one request", burst)
	case interval <= 0:
		return limit.Decision{}, fmt.Errorf("pg/ratelimit: interval is %v: a request must take a positive time to earn back", interval)
	case tk.Cost < 0 || cost > burst:
		return limit.Decision{}, fmt.Errorf("pg/ratelimit: a cost of %d from a bucket of %d can never be allowed: give a cost from 1 to the burst", tk.Cost, burst)
	case int64(burst) > math.MaxInt64/4/int64(interval):
		return limit.Decision{}, fmt.Errorf("pg/ratelimit: a burst of %d at one request every %v does not fit in an int64 of nanoseconds: give a shorter interval or a smaller burst", burst, interval)
	}
	t, iv, length := bites.Now(ctx).UnixNano(), int64(interval), int64(burst)*int64(interval)
	spend := int64(cost) * iv
	key := hash(tk.Limiter, tk.Key)
	for range takeTries {
		var up int64
		err := s.db.QueryRow(ctx, s.q.take, key, t, spend, length).Scan(&up)
		if err == nil {
			return limit.Decision{
				Allowed:   true,
				Remaining: int((length - (up - t)) / iv),
				Reset:     time.Duration(up - t),
			}, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return limit.Decision{}, fmt.Errorf("pg/ratelimit: take: %w", s.unmanaged(err))
		}
		// Refused. A statement of its own sees every take that committed before it, the one that
		// refused this request among them, which the statement that refused did not.
		var tat int64
		err = s.db.QueryRow(ctx, s.q.read, key).Scan(&tat)
		if errors.Is(err, pgx.ErrNoRows) {
			continue // a Reset or a Sweep deleted the row since: the bucket is full again
		}
		if err != nil {
			return limit.Decision{}, fmt.Errorf("pg/ratelimit: take: %w", s.unmanaged(err))
		}
		tat = max(tat, t)
		// The row can change again between the two statements, never to make this negative.
		return limit.Decision{
			RetryAfter: time.Duration(max(tat+spend-t-length, 1)),
			Reset:      time.Duration(tat - t),
		}, nil
	}
	return limit.Decision{}, fmt.Errorf("pg/ratelimit: take: the bucket of the key was deleted %d times while it was being read: is its key being Reset in a loop?", takeTries)
}

// Reset deletes the bucket of key for limiter, so the key's next Take finds a full one (see
// limit.Store). A key with no row is not an error. Any failure of the database is an error, which
// a limit.Rate handles as OnStoreError says.
func (s *Store) Reset(ctx context.Context, limiter, key string) error {
	if _, err := s.db.Exec(ctx, s.q.reset, hash(limiter, key)); err != nil {
		return fmt.Errorf("pg/ratelimit: reset: %w", s.unmanaged(err))
	}
	return nil
}

// Sweep deletes the rows whose bucket has been full for longer than sweepGrace, in batches of
// 1000, and returns how many. It is what Run does every SweepEvery; call it directly to sweep at a
// moment of the application's choosing. Several instances may sweep at once: a row being deleted
// by one is skipped by the others. It decides with bites.Now(ctx), the application's clock (Run's
// ctx carries it; any other ctx reads time.Now()), the clock Take reads.
func (s *Store) Sweep(ctx context.Context) (int, error) {
	cutoff := bites.Now(ctx).Add(-sweepGrace).UnixNano()
	total := 0
	for {
		tag, err := s.db.Exec(ctx, s.q.sweep, cutoff)
		if err != nil {
			return total, fmt.Errorf("pg/ratelimit: sweep: %w", s.unmanaged(err))
		}
		n := int(tag.RowsAffected())
		total += n
		if n < sweepBatch {
			return total, nil
		}
	}
}

// Run deletes idle rows every SweepEvery, on the application's clock, until ctx ends, and returns
// once a sweep in progress has ended: it is what makes the Store a bites.Runner, which app.Manage
// runs for the life of the app. It sweeps first after one SweepEvery, not at start. A failed sweep
// is logged at Warn with the app's logger and tried again at the next tick. Run returns an error,
// doing nothing, when it has run before: a Store has one sweep, so give it to app.Manage once.
//
// A sweep deletes the idle rows of every limiter in the table, so one Store on a table, serving
// every limiter, is given to Manage once. Two Stores on two tables sweep two tables.
func (s *Store) Run(ctx context.Context) error {
	if !s.running.CompareAndSwap(false, true) {
		return errors.New("pg/ratelimit: Run is already running, or has run: a Store has one sweep, so give it to app.Manage once")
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
			return fmt.Errorf("%w; ExternalSchema is true, so apply the DDL from pg/ratelimit.Migrations() with your external migration tool for table %s", err, s.opt.Table)
		}
		return fmt.Errorf("%w; the table %s is made by the Store's migrations: give the Store to app.Manage beside the pool, as app.Manage(db, store)", err, s.opt.Table)
	}
	return err
}
