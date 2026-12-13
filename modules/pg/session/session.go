// Package session is a session.OwnerSessionStore over Postgres: an application that runs only
// Postgres keeps its sessions there, and ends every session of a User with
// Sessions.RevokeOwner, without writing a store of its own (ADR 0082, ADR 0056).
//
// The session id is kept only as its SHA-256, so a dump of the table hands out no id that a
// cookie could be forged from. One row holds the id's hash, the owner, the data and the expiry;
// the owner and the expiry are indexed, so ending an owner's sessions and sweeping expired rows
// do not scan the table. Several instances share one table without coordinating. The package
// depends on github.com/jackc/pgx/v5.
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
	_ session.OwnerSessionStore = (*Store)(nil)
	_ session.OwnerSessionStore = (*Bound)(nil)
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
	// Log receives each failed sweep and each sweep that deleted rows. Nil means slog.Default().
	Log *slog.Logger
}

// Store implements session.OwnerSessionStore over Postgres. Make one with New; the zero value is
// not usable. It is safe for concurrent use, and any number of instances may share a table.
type Store struct {
	db    DB
	opt   Options
	table string // quoted
	q     queries

	sweeper job.Task
	running atomic.Bool
}

type queries struct{ load, save, renew, touch, del, delOwner, sweep, schema string }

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
	if db == nil {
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
	s.q = queries{
		load: `SELECT data FROM ` + t + ` WHERE id_hash = $1 AND expires > $2`,
		save: `INSERT INTO ` + t + ` (id_hash, owner, data, expires) VALUES ($1, NULLIF($2, ''), $3, $4) ON CONFLICT (id_hash) DO UPDATE SET owner = EXCLUDED.owner, data = EXCLUDED.data, expires = EXCLUDED.expires`,
		// $1 to $4 as save, $5 the old id's hash, $6 now. The old row is read FOR SHARE: a DELETE
		// that holds its lock makes this wait and then see it gone, and a DELETE that starts after
		// this commits finds the new row under the owner too.
		renew: `INSERT INTO ` + t + ` (id_hash, owner, data, expires) SELECT $1::bytea, NULLIF($2::text, ''), $3::bytea, $4::timestamptz
	WHERE EXISTS (SELECT 1 FROM ` + t + ` WHERE id_hash = $5 AND expires > $6 FOR SHARE)
	ON CONFLICT (id_hash) DO UPDATE SET owner = EXCLUDED.owner, data = EXCLUDED.data, expires = EXCLUDED.expires`,
		touch:    `UPDATE ` + t + ` SET expires = $3 WHERE id_hash = $1 AND expires > $2`,
		del:      `DELETE FROM ` + t + ` WHERE id_hash = $1`,
		delOwner: `DELETE FROM ` + t + ` WHERE owner = $1 AND id_hash <> $2`,
		sweep:    fmt.Sprintf(`DELETE FROM %[1]s WHERE id_hash IN (SELECT id_hash FROM %[1]s WHERE expires <= $1 LIMIT %d FOR UPDATE SKIP LOCKED)`, t, sweepBatch),
		schema: fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %[1]s (
	id_hash bytea PRIMARY KEY,
	owner   text,
	data    bytea NOT NULL,
	expires timestamptz NOT NULL
);
CREATE INDEX IF NOT EXISTS "%[2]s_owner_idx" ON %[1]s (owner) WHERE owner IS NOT NULL;
CREATE INDEX IF NOT EXISTS "%[2]s_expires_idx" ON %[1]s (expires);
`, t, o.Table),
	}
	s.sweeper = job.Every(s.Name(), o.SweepEvery, func(ctx context.Context) error {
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

// Migrations is the schema of the Store's table as a migrate.Set named "pgsession/<table>": version
// 1 creates the table and its two indexes, each statement with IF NOT EXISTS, so a table made before versions existed
// is taken up as version 1. It makes the Store a bites.MigrationSource: app.Manage gives the set to
// the pg.Pool, which applies it at start, beside the application's own. A tool that is not an app
// runs it with pg/migrate.Run. A release that changes the table adds a version and never changes
// one that was released.
func (s *Store) Migrations() migrate.Set {
	return migrate.Set{Name: "pgsession/" + s.opt.Table, Migrations: []migrate.Migration{{Version: 1, SQL: s.q.schema}}}
}

// Name is what the log and the errors of a failed start call the Store by: "pgsession/<table>"
// (Options.Table, so "pgsession/bites_sessions" by default).
func (s *Store) Name() string { return "pgsession/" + s.opt.Table }

// Check is the Store's check at start, run by app.Manage after the pool has migrated: it reads the
// schema version of the table once and fails the start, naming the Store, for a table behind
// Migrations (the Store was not given to app.Manage beside the pool, or the pool is not the one the
// Store runs on). It returns nil otherwise.
func (s *Store) Check(ctx context.Context) error {
	set := s.Migrations()
	var exists bool
	if err := s.db.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, migrate.Table).Scan(&exists); err != nil {
		return fmt.Errorf("pg/session: read the schema version of %s: %w", s.opt.Table, err)
	}
	v := 0
	if exists {
		if err := s.db.QueryRow(ctx, `SELECT coalesce(max(version), 0) FROM `+migrate.Table+` WHERE set_name = $1`, set.Name).Scan(&v); err != nil {
			return fmt.Errorf("pg/session: read the schema version of %s: %w", s.opt.Table, err)
		}
	}
	if err := set.Behind(v); err != nil {
		return fmt.Errorf("pg/session: %w", err)
	}
	return nil
}

// DB is where the Store runs its statements, and what Store.On accepts: the two methods of pgx it
// calls, so the *pg.Pool of pg.Open, a *pgxpool.Pool, a pgx.Tx, a *pgx.Conn and a pg.DB (the
// transaction of pgtest.Begin) all satisfy it, and nothing needs wrapping. The Store never closes
// it: the app closes the pool after it has stopped the Store.
type DB interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Bound is a Store bound to one DB, usually the application's transaction: every call of it runs
// on that DB and nowhere else, so a session change commits or rolls back with the application's
// own statements. Make one with Store.On; its zero value is not usable. It implements
// session.OwnerSessionStore as the Store does, and has no Sweep, Run, Check or Migrations: those are
// the Store's, which always runs them on the pool.
type Bound struct {
	s  *Store
	db DB
}

// On returns the Store bound to db: Load, Save, SaveOwned, Renew, Touch, Delete and DeleteOwner of the
// result run on db instead of on the pool, so a password change sets the hash and ends the other
// sessions of the owner in one transaction,
//
//	err := pg.Tx(ctx, pool, pg.TxOptions{}, func(tx pg.DB) error {
//		// UPDATE users SET password_hash = ... run on tx
//		_, err := store.On(tx).DeleteOwner(ctx, owner, in.S.StoreID())
//		return err
//	})
//
// The binding is a value, not a ctx: a call made on the Store itself runs on the pool, and one
// made on the Bound runs on db, so nothing runs outside the transaction without the code saying
// which. The Store does not begin, commit or roll back db. A db whose transaction has ended makes
// each call return the pgx error (pgx.ErrTxClosed), wrapped as "pg/session: <operation>: ...", and
// does not fall back to the pool. It panics when db is nil, since a nil would fail only at the
// first call, far from the line that made it.
func (s *Store) On(db DB) *Bound {
	if db == nil {
		panic("pg/session.Store.On: db is nil: give the application's transaction, such as the tx of pg.Tx or the pgx.Tx that pool.Begin(ctx) returned")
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

// Save keeps data for id until expires with no owner, replacing what id had, owner included. The
// framework calls SaveOwned, not Save, for a session type that states an owner.
func (s *Store) Save(ctx context.Context, id string, data []byte, expires time.Time) error {
	return s.saveOwned(ctx, s.db, id, "", data, expires)
}

// SaveOwned is Save that also records owner for id, replacing the owner id had. An empty owner
// is stored as NULL: the session is kept and DeleteOwner never finds it. An owner is text
// Postgres can store: one with a NUL byte or invalid UTF-8 is an error from the database, which
// the framework answers as a 500; a User's id is neither.
func (s *Store) SaveOwned(ctx context.Context, id, owner string, data []byte, expires time.Time) error {
	return s.saveOwned(ctx, s.db, id, owner, data, expires)
}

func (s *Store) saveOwned(ctx context.Context, db DB, id, owner string, data []byte, expires time.Time) error {
	if _, err := db.Exec(ctx, s.q.save, hash(id), owner, data, expires); err != nil {
		return fmt.Errorf("pg/session: save: %w", s.unmanaged(err))
	}
	return nil
}

// Renew keeps data for id until expires under owner, as SaveOwned does (an empty owner is Save's
// NULL), only when old has a row that has not expired on bites.Now(ctx), and says whether it did;
// it leaves old as it was. It is one INSERT ... SELECT ... WHERE EXISTS that reads the old row FOR
// SHARE, one round trip, so the framework's Set from a loaded session needs no Load of the old id
// after the save: a DeleteOwner or Delete of old that committed first, or that held old's lock, is
// seen and nothing is written. It is what makes the Store a session.RenewSessionStore.
func (s *Store) Renew(ctx context.Context, old, id, owner string, data []byte, expires time.Time) (bool, error) {
	return s.renew(ctx, s.db, old, id, owner, data, expires)
}

func (s *Store) renew(ctx context.Context, db DB, old, id, owner string, data []byte, expires time.Time) (bool, error) {
	tag, err := db.Exec(ctx, s.q.renew, hash(id), owner, data, expires, hash(old), bites.Now(ctx))
	if err != nil {
		return false, fmt.Errorf("pg/session: renew: %w", s.unmanaged(err))
	}
	return tag.RowsAffected() == 1, nil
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
// swept included, and returns how many rows it deleted. An empty keep keeps none: no id hashes to
// the digest of "". An owner with no session, and the empty owner, which names no one, are
// (0, nil) without a query.
func (s *Store) DeleteOwner(ctx context.Context, owner, keep string) (int, error) {
	return s.deleteOwner(ctx, s.db, owner, keep)
}

func (s *Store) deleteOwner(ctx context.Context, db DB, owner, keep string) (int, error) {
	if owner == "" {
		return 0, nil
	}
	tag, err := db.Exec(ctx, s.q.delOwner, owner, hash(keep))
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
func (b *Bound) Save(ctx context.Context, id string, data []byte, expires time.Time) error {
	return b.s.saveOwned(ctx, b.db, id, "", data, expires)
}

// SaveOwned is Store.SaveOwned on the bound DB.
func (b *Bound) SaveOwned(ctx context.Context, id, owner string, data []byte, expires time.Time) error {
	return b.s.saveOwned(ctx, b.db, id, owner, data, expires)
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
		return fmt.Errorf("%w; the table %s is made by the Store's migrations: give the Store to app.Manage beside the pool, as app.Manage(db, store)", err, s.opt.Table)
	}
	return err
}
