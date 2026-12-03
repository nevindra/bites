// Package pgratelimit is a limit.Store over Postgres: an application that runs several instances
// behind one balancer keeps the buckets of its limit.Rate limiters in the Postgres it already has,
// so a limit holds for the application and not for each instance (ADR 0085, ADR 0055).
//
// A bucket is one row: the SHA-256 of the limiter's Name and the key (keys hold emails and IP
// addresses, which a dump of the table then does not hand out) and one number, the time the bucket is next full (GCRA, the
// algorithm of the in-memory store). Take is one statement, and so one round trip, that spends a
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
// Take.Limiter and is hashed in front of the key, so two limiters never share a bucket. Make the
// table by running Migrations with pgmigrate.Run before the app starts, give the Store to
// limit.RateOptions, and register its Service so idle rows are deleted:
//
//	store := pgratelimit.New(pgratelimit.Options{DB: pool})
//	err := pgmigrate.Run(ctx, pool, store.Migrations())
//	app.Service(store.Service())
//	perEmail := limit.NewRate(limit.RateOptions{Name: "login", Limit: 5, Period: time.Minute, Store: store})
package pgratelimit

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
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/limit"
	"github.com/nevindra/bites/migrate"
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

// maxTable keeps the index name, which adds a suffix, inside Postgres's 63 bytes.
const maxTable = 50

var tableName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

var _ limit.Store = (*Store)(nil)

// DB is where the Store runs its statements: the two methods of pgx it calls, so a *pgxpool.Pool,
// a *pgx.Conn and a pg.DB (a pg.Observe-d pool) all satisfy it, and nothing needs wrapping.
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
	// Table is the table the buckets are kept in: a plain identifier of letters, digits and
	// underscores that does not start with a digit, at most 50 bytes. Empty means
	// "bites_ratelimit".
	Table string
	// SweepEvery is how often the Service deletes idle rows. Zero means 10 minutes. A row that is
	// idle is the same as no row, so the sweep only frees space.
	SweepEvery time.Duration
	// Log receives each failed sweep and each sweep that deleted rows. Nil means slog.Default().
	Log *slog.Logger
}

// Store implements limit.Store over Postgres. Make one with New; the zero value is not usable. It
// is safe for concurrent use, any number of limiters may share it, and any number of instances
// may share a table.
type Store struct {
	opt   Options
	table string // quoted
	q     queries

	mu     sync.Mutex
	cancel context.CancelFunc
}

type queries struct{ take, read, sweep, schema string }

// New returns a Store; it connects nothing and creates nothing. It panics, naming the line that
// called it, when DB is nil, Table is not a plain identifier of at most 50 bytes, or SweepEvery
// is negative.
func New(o Options) *Store {
	_, file, line, _ := runtime.Caller(1)
	where := fmt.Sprintf("%s:%d", filepath.Base(file), line)
	fail := func(format string, args ...any) {
		panic(fmt.Sprintf("pgratelimit.New: %s\n\tregistered at %s", fmt.Sprintf(format, args...), where))
	}
	if o.DB == nil {
		fail("DB is nil: give the application's *pgxpool.Pool, such as pgxpool.New(ctx, url), or a pg.DB")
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
	s := &Store{opt: o, table: t}
	s.q = queries{
		// $1 key hash, $2 now, $3 the spend (cost intervals), $4 the bucket's length (burst
		// intervals), all in nanoseconds. up is the spend: the insert of a new key (always
		// allowed, since a cost of at most the burst is checked before the call) or the update of
		// a key whose bucket, after this spend, is at most the bucket's length ahead of now. When
		// the WHERE is false the row is locked and left as it is (no new version is written),
		// and up is empty; cur is the row as the statement began, which is what a refused
		// request reports. cur is empty only when the key was created by another statement
		// during this one, and Take then reads the row.
		take: `WITH cur AS (SELECT tat FROM ` + t + ` WHERE key_hash = $1),
up AS (
	INSERT INTO ` + t + ` AS t (key_hash, tat) VALUES ($1, $2::bigint + $3::bigint)
	ON CONFLICT (key_hash) DO UPDATE SET tat = GREATEST(t.tat, $2::bigint) + $3::bigint
	WHERE GREATEST(t.tat, $2::bigint) + $3::bigint - $2::bigint <= $4::bigint
	RETURNING tat
)
SELECT (SELECT tat FROM up), (SELECT tat FROM cur)`,
		read:  `SELECT tat FROM ` + t + ` WHERE key_hash = $1`,
		sweep: fmt.Sprintf(`DELETE FROM %[1]s WHERE key_hash IN (SELECT key_hash FROM %[1]s WHERE tat < $1 LIMIT %d FOR UPDATE SKIP LOCKED)`, t, sweepBatch),
		schema: fmt.Sprintf(`CREATE UNLOGGED TABLE IF NOT EXISTS %[1]s (
	key_hash bytea PRIMARY KEY,
	tat      bigint NOT NULL
);
CREATE INDEX IF NOT EXISTS "%[2]s_tat_idx" ON %[1]s (tat);
`, t, o.Table),
	}
	return s
}

// Migrations is the schema of the Store's table as a migrate.Set named "pgratelimit/<table>": version
// 1 creates the table (UNLOGGED, so a crash of Postgres empties it and every bucket is full again) and its index, each statement with IF NOT EXISTS, so a table made before versions existed
// is taken up as version 1. Run it with pgmigrate.Run before the app starts, beside the
// application's own Set; the Service refuses to start on a table behind it. A release that changes
// the table adds a version and never changes one that was released.
func (s *Store) Migrations() migrate.Set {
	return migrate.Set{Name: "pgratelimit/" + s.opt.Table, Migrations: []migrate.Migration{{Version: 1, SQL: s.q.schema}}}
}

// checkVersion is the Service's check at Start: an error naming pgmigrate.Run for a table behind
// Migrations, nil otherwise.
func (s *Store) checkVersion(ctx context.Context) error {
	set := s.Migrations()
	var exists bool
	if err := s.opt.DB.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, migrate.Table).Scan(&exists); err != nil {
		return fmt.Errorf("pgratelimit: read the schema version of %s: %w", s.opt.Table, err)
	}
	v := 0
	if exists {
		if err := s.opt.DB.QueryRow(ctx, `SELECT coalesce(max(version), 0) FROM `+migrate.Table+` WHERE set_name = $1`, set.Name).Scan(&v); err != nil {
			return fmt.Errorf("pgratelimit: read the schema version of %s: %w", s.opt.Table, err)
		}
	}
	if err := set.Behind(v); err != nil {
		return fmt.Errorf("pgratelimit: %w", err)
	}
	return nil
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
// statement and so one round trip (two in the instant two instances create the same key), and says
// what is left (see limit.Store). It is atomic for a limiter and a key across every instance that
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
		return limit.Decision{}, fmt.Errorf("pgratelimit: burst is %d: a bucket holds at least one request", burst)
	case interval <= 0:
		return limit.Decision{}, fmt.Errorf("pgratelimit: interval is %v: a request must take a positive time to earn back", interval)
	case tk.Cost < 0 || cost > burst:
		return limit.Decision{}, fmt.Errorf("pgratelimit: a cost of %d from a bucket of %d can never be allowed: give a cost from 1 to the burst", tk.Cost, burst)
	case int64(burst) > math.MaxInt64/4/int64(interval):
		return limit.Decision{}, fmt.Errorf("pgratelimit: a burst of %d at one request every %v does not fit in an int64 of nanoseconds: give a shorter interval or a smaller burst", burst, interval)
	}
	t, iv, length := bites.Now(ctx).UnixNano(), int64(interval), int64(burst)*int64(interval)
	spend := int64(cost) * iv
	key := hash(tk.Limiter, tk.Key)
	var up, cur *int64
	if err := s.opt.DB.QueryRow(ctx, s.q.take, key, t, spend, length).Scan(&up, &cur); err != nil {
		return limit.Decision{}, fmt.Errorf("pgratelimit: take: %w", err)
	}
	if up != nil {
		return limit.Decision{
			Allowed:   true,
			Remaining: int((length - (*up - t)) / iv),
			Reset:     time.Duration(*up - t),
		}, nil
	}
	if cur == nil {
		// Two instances created the key in the same instant: this statement lost the insert,
		// so its snapshot has no row yet and the row it was refused by does. Read it once.
		if err := s.opt.DB.QueryRow(ctx, s.q.read, key).Scan(&cur); err != nil {
			return limit.Decision{}, fmt.Errorf("pgratelimit: take: %w", err)
		}
	}
	tat := *cur
	if t > tat {
		tat = t
	}
	// The row was read as the statement began; a request that changed it since can leave this
	// a little early, never negative.
	retry := tat + spend - t - length
	if retry < 1 {
		retry = 1
	}
	return limit.Decision{
		RetryAfter: time.Duration(retry),
		Reset:      time.Duration(tat - t),
	}, nil
}

// Sweep deletes the rows whose bucket has been full for longer than sweepGrace, in batches of
// 1000, and returns how many. It is what the Service runs every SweepEvery; call it directly to
// sweep at a moment of the application's choosing. Several instances may sweep at once: a row
// being deleted by one is skipped by the others. It decides with bites.Now(ctx), the application's
// clock (the Service's ctx carries it; any other ctx reads time.Now()), the clock Take reads.
func (s *Store) Sweep(ctx context.Context) (int, error) {
	cutoff := bites.Now(ctx).Add(-sweepGrace).UnixNano()
	total := 0
	for {
		tag, err := s.opt.DB.Exec(ctx, s.q.sweep, cutoff)
		if err != nil {
			return total, fmt.Errorf("pgratelimit: sweep: %w", err)
		}
		n := int(tag.RowsAffected())
		total += n
		if n < sweepBatch {
			return total, nil
		}
	}
}

// Service returns the bites.Service that sweeps idle rows every SweepEvery: register it with
// app.Service. It is a bites.Every named "pgratelimit/<table>": Start reads the table's schema
// version once, refusing a table behind Migrations, and the sweeping goes on until Stop, which
// waits for a sweep in progress. It sweeps first after one SweepEvery, not at start, and on the
// app's clock. A failed sweep is logged at Warn by Every, with the app's logger, and tried again at
// the next tick. The Store serves one Service at a time.
//
// A sweep deletes the idle rows of every limiter in the table, so one Store on a table, serving
// every limiter, registers one Service. Two Stores on two tables have Services of two names; two
// Stores on one table would register two Services of one name, which the app refuses.
func (s *Store) Service() bites.Service {
	svc := taskService("pgratelimit/"+s.opt.Table, bites.Every("pgratelimit/"+s.opt.Table, s.opt.SweepEvery, func(ctx context.Context) error {
		n, err := s.Sweep(ctx)
		if err != nil {
			return fmt.Errorf("%w (table %s, %d rows deleted before it failed)", err, s.opt.Table, n)
		}
		if n > 0 {
			s.opt.Log.Info("pgratelimit: swept idle rate limit buckets", "table", s.opt.Table, "deleted", n)
		}
		return nil
	}))
	start, stop := svc.Start, svc.Stop
	svc.Start = func(ctx context.Context) error {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.cancel != nil {
			return errors.New("pgratelimit: the Service is already started: register one Service per Store")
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
