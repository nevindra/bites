// Package idempotency is an idempotency.Store over Postgres: an application that runs several
// instances behind one balancer keeps the claims and the answers of bites/idempotency in the
// Postgres it already has, so a request sent again to another instance is answered with the first
// answer and the handler's work is done once for the application, not once for each instance (ADR
// 0118, ADR 0090).
//
// A key is one row: the SHA-256 of the store's key, the fingerprint of the request, the claim's
// token while a request runs (NULL once an answer is kept), the end of the entry in microseconds
// on the app's clock (bites.Now(ctx), never Postgres's, so a test on a bitetest.Clock moves it),
// and the answer's status, Content-Type, headers and body. The Content-Type and the headers are
// kept as bytes, so any a handler wrote is replayed as it was. Claim is one INSERT ... ON CONFLICT DO
// UPDATE that takes the row's lock and replaces the row only when its entry has ended, so of
// several instances claiming one key at once exactly one is told Claimed; Complete is one upsert
// that replaces whatever the key holds; Release is one DELETE that names the claim's token. The
// package depends on github.com/jackc/pgx/v5 and modules/pg.
//
// The table is logged, unlike pg/cache's and pg/ratelimit's: a claim lost to a crash of Postgres or a
// failover to a replica would let a request sent again run beside the one it repeats, which is the
// double charge the middleware exists to prevent, so each Claim and Complete pays a commit. The
// Store is a Component: give it to app.Manage beside the pool, which makes its table at start
// (Migrations), checks it (Check) and runs the sweep of ended rows (Run):
//
//	import pgidempotency "github.com/nevindra/bites/modules/pg/idempotency"
//
//	pool := pg.Open(url, pg.Options{})
//	store := pgidempotency.New(pool)
//	app.Manage(pool, store)
//	pay := idempotency.New(idempotency.Options{Required: true, Store: store})
//
// db is a pool (or a connection), never a transaction: a claim taken in a transaction is seen by
// the other instances only when it commits.
package idempotency

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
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
	"github.com/nevindra/bites/idempotency"
	"github.com/nevindra/bites/job"
	"github.com/nevindra/bites/migrate"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pg/internal/checkhook"
	"github.com/nevindra/bites/modules/pg/internal/store"
)

// DefaultTable is the table used when Options.Table is empty.
const DefaultTable = "bites_idempotency"

// DefaultSweepEvery is how often ended rows are deleted when Options.SweepEvery is zero.
const DefaultSweepEvery = 10 * time.Minute

// sweepBatch is how many rows one DELETE removes, so a sweep after a long outage holds no lock on the
// whole table and no long transaction.
const sweepBatch = 1000

// claimTries is how many times Claim runs its INSERT and its read: the read finds no live row only
// when the claim it lost to was released or ended between the two statements, and the key is then
// free, so the INSERT is tried again.
const claimTries = 3

// maxTable keeps the index name, which adds a suffix, inside Postgres's 63 bytes.
const maxTable = 50

var tableName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

var _ idempotency.Store = (*Store)(nil)

// Options are the settings of NewWith. The zero Options is New's: the default table, a sweep every
// ten minutes, the default logger.
type Options struct {
	// Table is the table the claims and answers are kept in: a plain identifier of letters, digits
	// and underscores that does not start with a digit, at most 50 bytes. Empty means
	// "bites_idempotency". Two Stores on one table share their keys, which the middleware already
	// keeps apart by route and scope.
	Table string
	// SweepEvery is how often Run deletes the rows whose entry has ended. Zero means 10 minutes. An
	// ended row is never returned whether or not it was swept, so the sweep only frees space.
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

// Store implements idempotency.Store over Postgres. Make one with New; the zero value is not usable.
// It is safe for concurrent use, and any number of instances may share a table.
type Store struct {
	db     pg.DB
	opt    Options
	table  string // quoted
	q      queries
	target bites.Migrator // the pool of a second database, nil for the default one

	mu      sync.Mutex
	running bool
}

type queries struct{ claim, read, complete, release, sweep, schema, rawAnswers string }

// New returns a Store on db with the defaults of Options: the table "bites_idempotency", a sweep
// every ten minutes. It connects nothing and creates nothing: give the Store to app.Manage beside the
// pool, which makes its table and checks it at start. It panics, naming the line that called it,
// when db is nil.
func New(db pg.DB) *Store { return newStore("New", db, Options{}) }

// NewWith is New with the knobs of Options. It panics, naming the line that called it, when db is
// nil, Table is not a plain identifier of at most 50 bytes, or SweepEvery is negative.
func NewWith(db pg.DB, o Options) *Store { return newStore("NewWith", db, o) }

func newStore(fn string, db pg.DB, o Options) *Store {
	_, file, line, _ := runtime.Caller(2)
	where := fmt.Sprintf("%s:%d", filepath.Base(file), line)
	fail := func(format string, args ...any) {
		panic(fmt.Sprintf("pg/idempotency.%s: %s\n\tregistered at %s", fn, fmt.Sprintf(format, args...), where))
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
	s.q = queries{
		// $1 key, $2 fingerprint, $3 token, $4 the claim's end, $5 now, in microseconds. The
		// conflicting row is replaced only when its entry has ended; otherwise the statement holds
		// the row's lock, writes nothing and affects no row.
		claim: `INSERT INTO ` + t + ` AS t (key, fingerprint, token, expires) VALUES ($1, $2, $3, $4)
ON CONFLICT (key) DO UPDATE SET fingerprint = excluded.fingerprint, token = excluded.token, expires = excluded.expires,
	status = 0, content_type = '', headers = NULL, body = NULL, too_large = false WHERE t.expires <= $5`,
		// $1 key, $2 now: the live entry a Claim that affected no row lost to.
		read: `SELECT fingerprint, token IS NULL, status, content_type, headers, body, too_large FROM ` + t + ` WHERE key = $1 AND expires > $2`,
		// $1 key, $2 fingerprint, $3 end, $4 status, $5 content type, $6 headers, $7 body, $8 too
		// large: whatever the key holds is replaced, a claim of any token included.
		complete: `INSERT INTO ` + t + ` AS t (key, fingerprint, token, expires, status, content_type, headers, body, too_large) VALUES ($1, $2, NULL, $3, $4, $5, $6, $7, $8)
ON CONFLICT (key) DO UPDATE SET fingerprint = excluded.fingerprint, token = NULL, expires = excluded.expires,
	status = excluded.status, content_type = excluded.content_type, headers = excluded.headers, body = excluded.body, too_large = excluded.too_large`,
		// $1 key, $2 token: a kept answer has no token, so it is never removed.
		release:    `DELETE FROM ` + t + ` WHERE key = $1 AND token = $2`,
		sweep:      fmt.Sprintf(`DELETE FROM %[1]s WHERE key IN (SELECT key FROM %[1]s WHERE expires <= $1 LIMIT %d FOR UPDATE SKIP LOCKED)`, t, sweepBatch),
		schema:     schemaSQL(o.Table),
		rawAnswers: rawAnswersSQL(o.Table),
	}
	return s
}

func schemaSQL(table string) string {
	t := `"` + table + `"`
	return fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %[1]s (
	key          bytea PRIMARY KEY,
	fingerprint  text NOT NULL,
	token        bytea NULL,
	expires      bigint NOT NULL,
	status       integer NOT NULL DEFAULT 0,
	content_type text NOT NULL DEFAULT '',
	headers      text[] NULL,
	body         bytea NULL,
	too_large    boolean NOT NULL DEFAULT false
);
CREATE INDEX IF NOT EXISTS "%[2]s_expires_idx" ON %[1]s (expires);
`, t, table)
}

// Version 2: the Content-Type and the headers become bytes, as text refuses a NUL byte and
// bytes that are not UTF-8. A kept header list is rewritten in the encoding of
// appendHeaders (a 4-byte big-endian length, then the bytes, for each name and value), so
// no claim and no answer is lost.
func rawAnswersSQL(table string) string {
	t := `"` + table + `"`
	return fmt.Sprintf(`ALTER TABLE %[1]s ADD COLUMN headers_raw bytea;
UPDATE %[1]s AS r SET headers_raw = coalesce((SELECT string_agg(int4send(octet_length(convert_to(h.v, 'UTF8'))) || convert_to(h.v, 'UTF8'), ''::bytea ORDER BY h.n) FROM unnest(r.headers) WITH ORDINALITY AS h(v, n)), ''::bytea) WHERE headers IS NOT NULL;
ALTER TABLE %[1]s DROP COLUMN headers;
ALTER TABLE %[1]s RENAME COLUMN headers_raw TO headers;
ALTER TABLE %[1]s ALTER COLUMN content_type DROP DEFAULT, ALTER COLUMN content_type TYPE bytea USING convert_to(content_type, 'UTF8'), ALTER COLUMN content_type SET DEFAULT ''::bytea;
`, t)
}

// Migrations returns the schema of the idempotency table as a migrate.Set named
// "pgidempotency/<table>" without instantiating a Store, for tools and startup paths that run
// pg/migrate.Run before constructing Components. Omit table (or pass "") for the default table
// ("bites_idempotency"), or pass one plain identifier matching Options.Table. It panics, naming the
// line that called it, if more than one table is given or the table name is not a plain identifier
// of at most 50 bytes.
func Migrations(table ...string) migrate.Set {
	_, file, line, _ := runtime.Caller(1)
	where := fmt.Sprintf("%s:%d", filepath.Base(file), line)
	if len(table) > 1 {
		panic(fmt.Sprintf("pg/idempotency.Migrations: takes at most one table name, got %d: omit it for %q, or give one table name\n\tregistered at %s", len(table), DefaultTable, where))
	}
	name := DefaultTable
	if len(table) == 1 && table[0] != "" {
		name = table[0]
	}
	if len(name) > maxTable || !tableName.MatchString(name) {
		panic(fmt.Sprintf("pg/idempotency.Migrations: Table %q is not a plain identifier: give letters, digits and underscores, not starting with a digit, at most %d bytes, or leave it empty for %q\n\tregistered at %s", name, maxTable, DefaultTable, where))
	}
	return migrate.Set{Name: "pgidempotency/" + name, Migrations: []migrate.Migration{
		{Version: 1, SQL: schemaSQL(name)},
		{Version: 2, SQL: rawAnswersSQL(name)},
	}}
}

// Migrations is the schema of the Store's table as a migrate.Set named "pgidempotency/<table>":
// version 1 creates the table (logged, so a crash or a failover keeps every claim) and its index on
// the end of each entry, and version 2 makes the Content-Type and the headers of a kept answer
// bytea, rewriting the rows that are there. An instance of code that knows only version 1 cannot
// keep an answer in a table at version 2, so upgrade every instance together. The app runs the set
// at start when the Store is given to Manage beside the pool. When Options.ExternalSchema is true,
// it returns the zero migrate.Set{} so app.Manage does not run bites migrations or create
// bites_migrations; use the package-level Migrations function to obtain the DDL. A release that
// changes the table adds a version and never changes one that was released.
func (s *Store) Migrations() migrate.Set {
	if s.opt.ExternalSchema {
		return migrate.Set{}
	}
	return migrate.Set{Name: "pgidempotency/" + s.opt.Table, Migrations: []migrate.Migration{
		{Version: 1, SQL: s.q.schema},
		{Version: 2, SQL: s.q.rawAnswers},
	}}
}

// MigrationTarget is the pool of the second database (pg.Options.Database) the Store was made on, and
// nil for the default database's or a DB that is not a pg.Pool: what makes the Store a
// bites.MigrationTarget, so app.Manage applies Migrations on that database. It needs the pool's
// Secondary() given to Manage.
func (s *Store) MigrationTarget() bites.Migrator { return s.target }

// ComponentName is how the log and the errors of the app call the Store: "pgidempotency/<table>"
// (Options.Table, so "pgidempotency/bites_idempotency" by default).
func (s *Store) ComponentName() string { return "pgidempotency/" + s.opt.Table }

var requiredColumns = []string{"key", "fingerprint", "token", "expires", "status", "content_type", "headers", "body", "too_large"}

// Check is the Store's start-up check, run by the app after it has run the migrations: it reads the
// table's schema version and looks for the table in the current schema, and refuses a table behind
// Migrations, with the error of migrate.Set.Behind, which says to give the Store to app.Manage
// beside the pool, or one that is not there. When Options.ExternalSchema is true, it verifies via
// Postgres catalogs that the table and every required column exist instead of reading
// bites_migrations. A Store that is not given to Manage at all fails at its first call, saying so.
func (s *Store) Check(ctx context.Context) error {
	if s.opt.ExternalSchema {
		return store.CheckExternal(ctx, s.db, "pg/idempotency", store.TableSpec{Name: s.opt.Table, Columns: requiredColumns})
	}
	return store.Check(ctx, s.db, "pg/idempotency", s.Migrations(), s.opt.Table)
}

// rowKey is what a key is stored as: its SHA-256, so a row has a fixed width whatever the key.
func rowKey(key string) []byte {
	h := sha256.Sum256([]byte(key))
	return h[:]
}

// ends returns bites.Now(ctx) and d after it, in microseconds, refusing a d that is not positive. A
// d under a microsecond is one, so the entry does not end as it is made.
func ends(ctx context.Context, d time.Duration, what string) (now, end int64, err error) {
	if err := ctx.Err(); err != nil {
		return 0, 0, err
	}
	if d <= 0 {
		return 0, 0, fmt.Errorf("pg/idempotency: %s is %v: an entry must live a positive time", what, d)
	}
	d = max(d, time.Microsecond)
	t := bites.Now(ctx)
	return t.UnixMicro(), t.Add(d).UnixMicro(), nil
}

// Claim records a claim of c.Key for c.Token until c.InFlight from bites.Now(ctx), when the key
// holds no live entry, and otherwise returns what holds it (see idempotency.Store.Claim). It is one
// INSERT when the key is free, and an INSERT and a SELECT when it is not. A database out of disk
// space is an error that matches idempotency.ErrStoreFull, which the middleware answers 503.
func (s *Store) Claim(ctx context.Context, c idempotency.Claim) (idempotency.Entry, error) {
	key := rowKey(c.Key)
	for range claimTries {
		// Read the time again each try: a claim that waited for a row lock must end InFlight
		// after it is made, and judge the live row by the time it is read.
		now, end, err := ends(ctx, c.InFlight, "InFlight")
		if err != nil {
			return idempotency.Entry{}, err
		}
		tag, err := s.db.Exec(ctx, s.q.claim, key, c.Fingerprint, c.Token[:], end, now)
		if err != nil {
			return idempotency.Entry{}, fmt.Errorf("pg/idempotency: claim: %w", s.explain(err))
		}
		if tag.RowsAffected() == 1 {
			return idempotency.Entry{State: idempotency.Claimed}, nil
		}
		var (
			e                    idempotency.Entry
			done                 bool
			contentType, headers []byte
		)
		err = s.db.QueryRow(ctx, s.q.read, key, now).Scan(&e.Fingerprint, &done, &e.Answer.Status, &contentType, &headers, &e.Answer.Body, &e.Answer.TooLarge)
		if errors.Is(err, pgx.ErrNoRows) {
			continue // released or ended since the INSERT: the key is free again
		}
		if err != nil {
			return idempotency.Entry{}, fmt.Errorf("pg/idempotency: claim: %w", s.explain(err))
		}
		if !done {
			return idempotency.Entry{State: idempotency.Running, Fingerprint: e.Fingerprint}, nil
		}
		e.Answer.ContentType = string(contentType)
		if e.Answer.Headers, err = readHeaders(headers); err != nil {
			return idempotency.Entry{}, fmt.Errorf("pg/idempotency: claim: the answer kept for the key has headers that %w: the row was not written by this store", err)
		}
		e.State = idempotency.Done
		return e, nil
	}
	return idempotency.Entry{}, fmt.Errorf("pg/idempotency: claim: the key was freed and taken again %d times while it was being claimed: are requests with this key being released in a loop?", claimTries)
}

// appendHeaders is the bytes a header list is kept as: each name and value in order, a 4-byte
// big-endian length and then the bytes. A nil list is NULL and an empty one no bytes, so each comes
// back as it went in. Version 2 of Migrations writes the same.
func appendHeaders(headers []idempotency.Header) []byte {
	if headers == nil {
		return nil
	}
	b := []byte{}
	for _, h := range headers {
		for _, v := range [2]string{h.Name, h.Value} {
			b = binary.BigEndian.AppendUint32(b, uint32(len(v)))
			b = append(b, v...)
		}
	}
	return b
}

var errHeaders = errors.New("end inside a field")

// readHeaders is the list appendHeaders wrote.
func readHeaders(b []byte) ([]idempotency.Header, error) {
	if b == nil {
		return nil, nil
	}
	next := func() (string, error) {
		if len(b) < 4 || uint64(binary.BigEndian.Uint32(b)) > uint64(len(b)-4) {
			return "", errHeaders
		}
		n := int(binary.BigEndian.Uint32(b))
		v := string(b[4 : 4+n])
		b = b[4+n:]
		return v, nil
	}
	out := []idempotency.Header{}
	for len(b) > 0 {
		name, err := next()
		if err != nil {
			return nil, err
		}
		value, err := next()
		if err != nil {
			return nil, err
		}
		out = append(out, idempotency.Header{Name: name, Value: value})
	}
	return out, nil
}

// Complete keeps c.Answer for c.Key until c.TTL from bites.Now(ctx), replacing whatever the key
// holds, a claim of another request included: one upsert.
func (s *Store) Complete(ctx context.Context, c idempotency.Completion) error {
	_, end, err := ends(ctx, c.TTL, "TTL")
	if err != nil {
		return err
	}
	a := c.Answer
	if _, err := s.db.Exec(ctx, s.q.complete, rowKey(c.Key), c.Fingerprint, end, a.Status, []byte(a.ContentType), appendHeaders(a.Headers), a.Body, a.TooLarge); err != nil {
		return fmt.Errorf("pg/idempotency: complete: %w", s.explain(err))
	}
	return nil
}

// Release removes the claim of key when it holds token, and nothing else: one DELETE.
func (s *Store) Release(ctx context.Context, key string, token idempotency.Token) error {
	if _, err := s.db.Exec(ctx, s.q.release, rowKey(key), token[:]); err != nil {
		return fmt.Errorf("pg/idempotency: release: %w", s.explain(err))
	}
	return nil
}

// Sweep deletes the rows whose entry has ended, in batches of 1000, and returns how many. It is what
// Run does every SweepEvery. Several instances may sweep at once: a row being deleted by one is
// skipped by the others. It decides with bites.Now(ctx), the app's clock.
func (s *Store) Sweep(ctx context.Context) (int, error) {
	now := bites.Now(ctx).UnixMicro()
	total := 0
	for {
		tag, err := s.db.Exec(ctx, s.q.sweep, now)
		if err != nil {
			return total, fmt.Errorf("pg/idempotency: sweep: %w", s.explain(err))
		}
		n := int(tag.RowsAffected())
		total += n
		if n < sweepBatch {
			return total, nil
		}
	}
}

// Run deletes the ended rows every SweepEvery until ctx ends, and returns once a sweep in progress
// has returned: the app calls it, in its own goroutine, when the Store is given to Manage. It sweeps
// first after one SweepEvery, on the app's clock. A failed sweep is logged and tried again at the
// next tick. A Store is run once at a time: a second Run while one goes on returns an error.
func (s *Store) Run(ctx context.Context) error {
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return errors.New("pg/idempotency: the Store is already running: give Manage one Store for a table, not two, and not the same Store twice")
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
			s.opt.Log.Info("pg/idempotency: swept ended idempotency rows", "table", s.opt.Table, "deleted", n)
		}
		return nil
	}).Run(ctx)
}

// explain adds to an error what usually makes it: a table that does not exist (42P01) means the
// Store was not given to app.Manage beside the pool, and a disk that is full (53100) is a store that
// cannot take a new key, so the error matches idempotency.ErrStoreFull and the middleware answers
// 503 with Retry-After. It costs a type assertion on an error, never on a call that succeeds.
func (s *Store) explain(err error) error {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		switch pe.Code {
		case "42P01":
			if s.opt.ExternalSchema {
				return fmt.Errorf("%w; ExternalSchema is true, so apply the DDL from pg/idempotency.Migrations() with your external migration tool for table %s", err, s.opt.Table)
			}
			return fmt.Errorf("%w; the table %s is made by the Store's migrations: give the Store to app.Manage beside the pool, as app.Manage(db, store)", err, s.opt.Table)
		case "53100":
			return fmt.Errorf("%w: %w", idempotency.ErrStoreFull, err)
		}
	}
	return err
}
