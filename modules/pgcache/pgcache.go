// Package pgcache is a cache.Store over Postgres: an application that runs several instances
// behind one balancer and has no Redis keeps its cache, its counters and its locks in the Postgres it
// already has, so they are one for the application and not one for each instance (ADR 0105).
//
// An entry is one row: the key, the bytes and the end of the entry in microseconds on the app's clock
// (bites.Now(ctx)), the clock the cache computed it with, never Postgres's, so a test on a
// bitetest.Clock moves it and instances whose clocks differ differ in their entries by that skew.
// Every change is one statement and so one round trip, atomic for the key across every instance: an
// INSERT ... ON CONFLICT DO UPDATE that takes the row lock decides who adds a free key and how a
// counter adds up, and a DELETE or an UPDATE that names the value is how a lock is released or
// extended by its owner only. An
// expired row is never returned; the Service deletes it to free the space. The package depends on
// github.com/jackc/pgx/v5.
//
// The table is UNLOGGED: a cache is state that costs nothing to lose, and skipping the write-ahead
// log makes a write several times cheaper. A crash of Postgres, or a failover to a replica, empties
// it, and with it the locks held in it: the holders of those locks keep working and another
// caller may take them. Make the table by running Migrations with pgmigrate.Run before the app
// starts, and register the Service so expired rows are deleted:
//
//	store := pgcache.New(pgcache.Options{DB: pool})
//	err := pgmigrate.Run(ctx, pool, store.Migrations())
//	app.Service(store.Service())
//	c := cache.New(cache.Options{Store: store})
package pgcache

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
	"github.com/nevindra/bites/migrate"
	"github.com/nevindra/bites/modules/cache"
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

// DB is where the Store runs its statements: the two methods of pgx it calls, so a *pgxpool.Pool,
// a pgx.Tx, a *pgx.Conn and a pg.DB (the transaction of pgtest.Begin, a pg.Observe-d pool) all
// satisfy it, and nothing needs wrapping.
type DB interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Options are the settings of New.
type Options struct {
	// DB is where the Store runs its statements: the application's *pgxpool.Pool, or any pg.DB.
	// Required. The Store never closes it; stop the app (which stops the Service) before closing a
	// pool. The Service's sweep and the schema check run on it too, so give a pool or a
	// connection, not a transaction that ends before the app does.
	DB DB
	// Table is the table the entries are kept in: a plain identifier of letters, digits and
	// underscores that does not start with a digit, at most 50 bytes. Empty means "bites_cache".
	// Caches that must not meet use different Prefixes, or different tables.
	Table string
	// SweepEvery is how often the Service deletes expired rows. Zero means 10 minutes. An expired
	// row is never read, so the sweep only frees space.
	SweepEvery time.Duration
	// Log receives each failed sweep and each sweep that deleted rows. Nil means slog.Default().
	Log *slog.Logger
}

// Store implements cache.Store over Postgres. Make one with New; the zero value is not usable. It is
// safe for concurrent use, and any number of instances may share a table.
type Store struct {
	opt   Options
	table string // quoted
	q     queries

	mu     sync.Mutex
	cancel context.CancelFunc
}

type queries struct{ get, set, add, del, delIf, extendIf, incr, sweep, schema string }

// New returns a Store; it connects nothing and creates nothing. It panics, naming the line that
// called it, when DB is nil, Table is not a plain identifier of at most 50 bytes, or SweepEvery is
// negative.
func New(o Options) *Store {
	_, file, line, _ := runtime.Caller(1)
	where := fmt.Sprintf("%s:%d", filepath.Base(file), line)
	fail := func(format string, args ...any) {
		panic(fmt.Sprintf("pgcache.New: %s\n\tregistered at %s", fmt.Sprintf(format, args...), where))
	}
	if o.DB == nil {
		fail("DB is nil: give the application's *pgxpool.Pool, such as pgxpool.New(ctx, url), or any pg.DB")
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
	s := &Store{opt: o, table: t}
	s.q = queries{
		// $1 key, $2 now, in microseconds; expires is a bigint of microseconds. A row is live
		// while expires > now.
		get: `SELECT value, expires FROM ` + t + ` WHERE key = $1 AND expires > $2`,
		// $1 key, $2 value, $3 expires
		set: `INSERT INTO ` + t + ` (key, value, expires) VALUES ($1, $2, $3)
ON CONFLICT (key) DO UPDATE SET value = excluded.value, expires = excluded.expires`,
		// $4 now: the conflicting row is replaced only when it has expired; otherwise the
		// statement holds the row's lock, writes nothing and affects no row.
		add: `INSERT INTO ` + t + ` AS t (key, value, expires) VALUES ($1, $2, $3)
ON CONFLICT (key) DO UPDATE SET value = excluded.value, expires = excluded.expires WHERE t.expires <= $4`,
		del:   `WITH d AS (DELETE FROM ` + t + ` WHERE key = $1 RETURNING expires) SELECT coalesce(bool_or(expires > $2), false) FROM d`,
		delIf: `DELETE FROM ` + t + ` WHERE key = $1 AND value = $2 AND expires > $3`,
		// $1 key, $2 value, $3 now, $4 the new end: only a live row holding the value moves.
		extendIf: `UPDATE ` + t + ` SET expires = $4 WHERE key = $1 AND expires > $3 AND value = $2`,
		// $1 key, $2 delta, $3 now, $4 the end of a new counter. A new or expired counter starts
		// at the delta and takes the new end; a live one adds and keeps its end. The cast refuses
		// a value that is not an integer and a sum past an int64, and the statement then changes
		// nothing.
		incr: `INSERT INTO ` + t + ` AS t (key, value, expires) VALUES ($1, convert_to($2::bigint::text, 'UTF8'), $4)
ON CONFLICT (key) DO UPDATE SET
	value = CASE WHEN t.expires <= $3 THEN excluded.value ELSE convert_to((convert_from(t.value, 'UTF8')::bigint + $2::bigint)::text, 'UTF8') END,
	expires = CASE WHEN t.expires <= $3 THEN excluded.expires ELSE t.expires END
RETURNING convert_from(value, 'UTF8')::bigint`,
		sweep: fmt.Sprintf(`DELETE FROM %[1]s WHERE key IN (SELECT key FROM %[1]s WHERE expires <= $1 LIMIT %d FOR UPDATE SKIP LOCKED)`, t, sweepBatch),
		schema: fmt.Sprintf(`CREATE UNLOGGED TABLE IF NOT EXISTS %[1]s (
	key     text PRIMARY KEY,
	value   bytea NOT NULL,
	expires bigint NOT NULL
);
CREATE INDEX IF NOT EXISTS "%[2]s_expires_idx" ON %[1]s (expires);
`, t, o.Table),
	}
	return s
}

// Migrations is the schema of the Store's table as a migrate.Set named "pgcache/<table>": version 1
// creates the table (UNLOGGED, so a crash of Postgres empties it) and its index, each statement
// with IF NOT EXISTS. Run it with pgmigrate.Run before the app starts, beside the application's own
// Set; the Service refuses to start on a table behind it. A release that changes the table adds a
// version and never changes one that was released.
func (s *Store) Migrations() migrate.Set {
	return migrate.Set{Name: "pgcache/" + s.opt.Table, Migrations: []migrate.Migration{{Version: 1, SQL: s.q.schema}}}
}

func (s *Store) checkVersion(ctx context.Context) error {
	set := s.Migrations()
	var exists bool
	if err := s.opt.DB.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, migrate.Table).Scan(&exists); err != nil {
		return fmt.Errorf("pgcache: read the schema version of %s: %w", s.opt.Table, err)
	}
	v := 0
	if exists {
		if err := s.opt.DB.QueryRow(ctx, `SELECT coalesce(max(version), 0) FROM `+migrate.Table+` WHERE set_name = $1`, set.Name).Scan(&v); err != nil {
			return fmt.Errorf("pgcache: read the schema version of %s: %w", s.opt.Table, err)
		}
	}
	if err := set.Behind(v); err != nil {
		return fmt.Errorf("pgcache: %w", err)
	}
	return nil
}

// when checks the context and the ttl and returns now and the end in microseconds.
func when(ctx context.Context, ttl time.Duration) (now, end int64, err error) {
	if err := ctx.Err(); err != nil {
		return 0, 0, err
	}
	if ttl <= 0 {
		return 0, 0, fmt.Errorf("pgcache: ttl is %v: an entry must live a positive time", ttl)
	}
	t := bites.Now(ctx)
	return t.UnixMicro(), t.Add(ttl).UnixMicro(), nil
}

// Get returns the live entry under key.
func (s *Store) Get(ctx context.Context, key string) (cache.Entry, bool, error) {
	if err := ctx.Err(); err != nil {
		return cache.Entry{}, false, err
	}
	var (
		v []byte
		e int64
	)
	err := s.opt.DB.QueryRow(ctx, s.q.get, key, bites.Now(ctx).UnixMicro()).Scan(&v, &e)
	if errors.Is(err, pgx.ErrNoRows) {
		return cache.Entry{}, false, nil
	}
	if err != nil {
		return cache.Entry{}, false, fmt.Errorf("pgcache: get: %w", err)
	}
	return cache.Entry{Value: v, Expires: time.UnixMicro(e)}, true, nil
}

// Set replaces key with value, ending ttl from now.
func (s *Store) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	_, end, err := when(ctx, ttl)
	if err != nil {
		return err
	}
	if value == nil {
		value = []byte{}
	}
	if _, err := s.opt.DB.Exec(ctx, s.q.set, key, value, end); err != nil {
		return fmt.Errorf("pgcache: set: %w", err)
	}
	return nil
}

// Add sets key only when no live entry holds it: one statement that locks the row.
func (s *Store) Add(ctx context.Context, key string, value []byte, ttl time.Duration) (bool, error) {
	now, end, err := when(ctx, ttl)
	if err != nil {
		return false, err
	}
	if value == nil {
		value = []byte{}
	}
	tag, err := s.opt.DB.Exec(ctx, s.q.add, key, value, end, now)
	if err != nil {
		return false, fmt.Errorf("pgcache: add: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// Delete removes key and says whether a live entry was removed.
func (s *Store) Delete(ctx context.Context, key string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	var live bool
	if err := s.opt.DB.QueryRow(ctx, s.q.del, key, bites.Now(ctx).UnixMicro()).Scan(&live); err != nil {
		return false, fmt.Errorf("pgcache: delete: %w", err)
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
	tag, err := s.opt.DB.Exec(ctx, s.q.delIf, key, value, bites.Now(ctx).UnixMicro())
	if err != nil {
		return false, fmt.Errorf("pgcache: delete if: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// ExtendIf makes key's live entry end ttl from now only when it holds exactly value: one UPDATE.
func (s *Store) ExtendIf(ctx context.Context, key string, value []byte, ttl time.Duration) (bool, error) {
	now, end, err := when(ctx, ttl)
	if err != nil {
		return false, err
	}
	if value == nil {
		value = []byte{}
	}
	tag, err := s.opt.DB.Exec(ctx, s.q.extendIf, key, value, now, end)
	if err != nil {
		return false, fmt.Errorf("pgcache: extend if: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// Increment adds delta to the integer under key; see cache.Store.Increment.
func (s *Store) Increment(ctx context.Context, key string, delta int64, ttl time.Duration) (int64, error) {
	now, end, err := when(ctx, ttl)
	if err != nil {
		return 0, err
	}
	var n int64
	if err := s.opt.DB.QueryRow(ctx, s.q.incr, key, delta, now, end).Scan(&n); err != nil {
		return 0, fmt.Errorf("pgcache: increment: the entry is not an integer, or the sum overflows an int64, so nothing changed: increment only keys that Increment made (%w)", err)
	}
	return n, nil
}

// Sweep deletes the rows whose entry has ended, in batches of 1000, and returns how many. It is what
// the Service runs every SweepEvery. Several instances may sweep at once: a row being deleted by one
// is skipped by the others. It decides with bites.Now(ctx), the app's clock.
func (s *Store) Sweep(ctx context.Context) (int, error) {
	now := bites.Now(ctx).UnixMicro()
	total := 0
	for {
		tag, err := s.opt.DB.Exec(ctx, s.q.sweep, now)
		if err != nil {
			return total, fmt.Errorf("pgcache: sweep: %w", err)
		}
		n := int(tag.RowsAffected())
		total += n
		if n < sweepBatch {
			return total, nil
		}
	}
}

// Service returns the bites.Service that deletes expired rows every SweepEvery: register it with
// app.Service. It is a bites.Every named "pgcache/<table>" (Options.Table, so "pgcache/bites_cache" by default): Start reads the table's schema version once,
// refusing a table behind Migrations, and the sweeping goes on until Stop, which waits for a sweep in
// progress. It sweeps first after one SweepEvery, and on the app's clock. A failed sweep is logged
// by Every and tried again at the next tick. A sweep deletes the expired rows of every Cache in the
// table, so an application with several Stores on one table registers the Service of one only
// (they share a name, so registering two is refused); Stores on different tables each register
// their own, and their names differ. The Store serves one Service at a time.
func (s *Store) Service() bites.Service {
	svc := taskService("pgcache/"+s.opt.Table, bites.Every("pgcache/"+s.opt.Table, s.opt.SweepEvery, func(ctx context.Context) error {
		n, err := s.Sweep(ctx)
		if err != nil {
			return fmt.Errorf("%w (table %s, %d rows deleted before it failed)", err, s.opt.Table, n)
		}
		if n > 0 {
			s.opt.Log.Info("pgcache: swept expired cache rows", "table", s.opt.Table, "deleted", n)
		}
		return nil
	}))
	start, stop := svc.Start, svc.Stop
	svc.Start = func(ctx context.Context) error {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.cancel != nil {
			return errors.New("pgcache: the Service is already started: register one Service per Store")
		}
		if err := s.checkVersion(ctx); err != nil {
			return err
		}
		ctx, cancel := context.WithCancel(ctx)
		if err := start(ctx); err != nil {
			cancel()
			return err
		}
		s.cancel = cancel
		return nil
	}
	svc.Stop = func(ctx context.Context) error {
		s.mu.Lock()
		cancel := s.cancel
		s.cancel = nil
		s.mu.Unlock()
		if cancel == nil {
			return nil
		}
		cancel()
		return stop(ctx)
	}
	return svc
}

// taskService runs t as the bites.Service named name: Start runs it on its own goroutine with
// the app's life context, Stop cancels it and waits for its work in progress. It is how this
// module's Service is built from a bites.Task while modules still return a Service.
func taskService(name string, t bites.Task) bites.Service {
	var cancel context.CancelFunc
	var done chan error
	return bites.Service{
		Name: name,
		Start: func(life context.Context) error {
			ctx, c := context.WithCancel(life)
			cancel, done = c, make(chan error, 1)
			go func() { done <- t.Run(ctx) }()
			return nil
		},
		Stop: func(ctx context.Context) error {
			if cancel == nil {
				return nil
			}
			cancel()
			select {
			case err := <-done:
				return err
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	}
}
