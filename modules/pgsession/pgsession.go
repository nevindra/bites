// Package pgsession is a bites.OwnerSessionStore over Postgres: an application that runs only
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
// Make the table by running Migrations with pgmigrate.Run before the app starts, give the Store to
// bites.SessionOptions, and register its Service so expired rows are deleted:
//
//	store := pgsession.New(pgsession.Options{DB: pool})
//	err := pgmigrate.Run(ctx, pool, store.Migrations())
//	app.Service(store.Service())
//	carts := bites.NewSessions[Login](bites.SessionOptions{Keys: keys, Store: store})
package pgsession

import (
	"context"
	"crypto/sha256"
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
	_ bites.OwnerSessionStore = (*Store)(nil)
	_ bites.OwnerSessionStore = (*Bound)(nil)
)

// Options are the settings of New.
type Options struct {
	// DB is where the Store runs its statements: the application's *pgxpool.Pool, or any pg.DB.
	// Required. The Store never closes it; close the Store's Service (stop the app) before a
	// pool. Sweep and the schema check always run on it, and so does every other call of the Store
	// itself; a call that must run on a transaction is made on Store.On(tx).
	DB DB
	// Table is the table the sessions are kept in: a plain identifier of letters, digits and
	// underscores that does not start with a digit, at most 50 bytes. Empty means
	// "bites_sessions". Applications that share a database and want separate sessions use
	// different tables.
	Table string
	// SweepEvery is how often the Service deletes expired rows. Zero means 10 minutes. An expired
	// row is never loaded whether or not it was swept; the sweep only frees the space.
	SweepEvery time.Duration
	// Log receives each failed sweep and each sweep that deleted rows. Nil means slog.Default().
	Log *slog.Logger
}

// Store implements bites.OwnerSessionStore over Postgres. Make one with New; the zero value is
// not usable. It is safe for concurrent use, and any number of instances may share a table.
type Store struct {
	opt   Options
	table string // quoted
	q     queries

	mu     sync.Mutex
	cancel context.CancelFunc
}

type queries struct{ load, save, touch, del, delOwner, sweep, schema string }

// New returns a Store; it connects nothing and creates nothing. It panics, naming the line that
// called it, when DB is nil, Table is not a plain identifier of at most 50 bytes, or SweepEvery
// is negative.
func New(o Options) *Store {
	_, file, line, _ := runtime.Caller(1)
	where := fmt.Sprintf("%s:%d", filepath.Base(file), line)
	fail := func(format string, args ...any) {
		panic(fmt.Sprintf("pgsession.New: %s\n\tregistered at %s", fmt.Sprintf(format, args...), where))
	}
	if o.DB == nil {
		fail("DB is nil: give the application's *pgxpool.Pool, such as pgxpool.New(ctx, url), or any pg.DB")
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
		load:     `SELECT data FROM ` + t + ` WHERE id_hash = $1 AND expires > $2`,
		save:     `INSERT INTO ` + t + ` (id_hash, owner, data, expires) VALUES ($1, NULLIF($2, ''), $3, $4) ON CONFLICT (id_hash) DO UPDATE SET owner = EXCLUDED.owner, data = EXCLUDED.data, expires = EXCLUDED.expires`,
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
	return s
}

// Migrations is the schema of the Store's table as a migrate.Set named "pgsession/<table>": version
// 1 creates the table and its two indexes, each statement with IF NOT EXISTS, so a table made before versions existed
// is taken up as version 1. Run it with pgmigrate.Run before the app starts, beside the
// application's own Set; the Service refuses to start on a table behind it. A release that changes
// the table adds a version and never changes one that was released.
func (s *Store) Migrations() migrate.Set {
	return migrate.Set{Name: "pgsession/" + s.opt.Table, Migrations: []migrate.Migration{{Version: 1, SQL: s.q.schema}}}
}

// checkVersion is the Service's check at Start: an error naming pgmigrate.Run for a table behind
// Migrations, nil otherwise.
func (s *Store) checkVersion(ctx context.Context) error {
	set := s.Migrations()
	var exists bool
	if err := s.opt.DB.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, migrate.Table).Scan(&exists); err != nil {
		return fmt.Errorf("pgsession: read the schema version of %s: %w", s.opt.Table, err)
	}
	v := 0
	if exists {
		if err := s.opt.DB.QueryRow(ctx, `SELECT coalesce(max(version), 0) FROM `+migrate.Table+` WHERE set_name = $1`, set.Name).Scan(&v); err != nil {
			return fmt.Errorf("pgsession: read the schema version of %s: %w", s.opt.Table, err)
		}
	}
	if err := set.Behind(v); err != nil {
		return fmt.Errorf("pgsession: %w", err)
	}
	return nil
}

// DB is where the Store runs its statements, and what Store.On accepts: the two methods of pgx it calls, so a *pgxpool.Pool,
// a pgx.Tx, a *pgx.Conn and a pg.DB (the transaction of pgtest.Begin, a pg.Observe-d pool) all
// satisfy it, and nothing needs wrapping.
type DB interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Bound is a Store bound to one DB, usually the application's transaction: every call of it runs
// on that DB and nowhere else, so a session change commits or rolls back with the application's
// own statements. Make one with Store.On; its zero value is not usable. It implements
// bites.OwnerSessionStore as the Store does, and has no Sweep, Service or Migrations: those are
// the Store's, which always runs them on the pool.
type Bound struct {
	s  *Store
	db DB
}

// On returns the Store bound to db: Load, Save, SaveOwned, Touch, Delete and DeleteOwner of the
// result run on db instead of on the pool, so a password change sets the hash and ends the other
// sessions of the owner in one transaction,
//
//	err := pg.Tx(ctx, pool, pg.TxOptions{}, func(tx pg.DB) error {
//		// UPDATE users SET password_hash = ... run on tx
//		_, err := store.On(tx).DeleteOwner(ctx, owner, "")
//		return err
//	})
//
// The binding is a value, not a ctx: a call made on the Store itself runs on the pool, and one
// made on the Bound runs on db, so nothing runs outside the transaction without the code saying
// which. The Store does not begin, commit or roll back db. A db whose transaction has ended makes
// each call return the pgx error (pgx.ErrTxClosed), wrapped as "pgsession: <operation>: ...", and
// does not fall back to the pool. It panics when db is nil, since a nil would fail only at the
// first call, far from the line that made it.
func (s *Store) On(db DB) *Bound {
	if db == nil {
		panic("pgsession.Store.On: db is nil: give the application's transaction, such as the tx of pg.Tx or the pgx.Tx that pool.Begin(ctx) returned")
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
	return s.load(ctx, s.opt.DB, id)
}

func (s *Store) load(ctx context.Context, db DB, id string) ([]byte, bool, error) {
	var data []byte
	err := db.QueryRow(ctx, s.q.load, hash(id), bites.Now(ctx)).Scan(&data)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("pgsession: load: %w", err)
	}
	return data, true, nil
}

// Save keeps data for id until expires with no owner, replacing what id had, owner included. The
// framework calls SaveOwned, not Save, for a session type that states an owner.
func (s *Store) Save(ctx context.Context, id string, data []byte, expires time.Time) error {
	return s.saveOwned(ctx, s.opt.DB, id, "", data, expires)
}

// SaveOwned is Save that also records owner for id, replacing the owner id had. An empty owner
// is stored as NULL: the session is kept and DeleteOwner never finds it. An owner is text
// Postgres can store: one with a NUL byte or invalid UTF-8 is an error from the database, which
// the framework answers as a 500; a User's id is neither.
func (s *Store) SaveOwned(ctx context.Context, id, owner string, data []byte, expires time.Time) error {
	return s.saveOwned(ctx, s.opt.DB, id, owner, data, expires)
}

func (s *Store) saveOwned(ctx context.Context, db DB, id, owner string, data []byte, expires time.Time) error {
	if _, err := db.Exec(ctx, s.q.save, hash(id), owner, data, expires); err != nil {
		return fmt.Errorf("pgsession: save: %w", err)
	}
	return nil
}

// Touch moves the expiry of id to expires and changes nothing else, owner and data included. It is
// an UPDATE of the live row, never an insert, so a session that was deleted, swept or has expired on
// the application's clock stays gone and Touch returns false; the framework calls it to slide a
// session, so a slide that races Sessions.RevokeOwner cannot bring the session back.
func (s *Store) Touch(ctx context.Context, id string, expires time.Time) (bool, error) {
	return s.touch(ctx, s.opt.DB, id, expires)
}

func (s *Store) touch(ctx context.Context, db DB, id string, expires time.Time) (bool, error) {
	tag, err := db.Exec(ctx, s.q.touch, hash(id), bites.Now(ctx), expires)
	if err != nil {
		return false, fmt.Errorf("pgsession: touch: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// Delete forgets id. Deleting an id that has nothing is not an error.
func (s *Store) Delete(ctx context.Context, id string) error {
	return s.del(ctx, s.opt.DB, id)
}

func (s *Store) del(ctx context.Context, db DB, id string) error {
	if _, err := db.Exec(ctx, s.q.del, hash(id)); err != nil {
		return fmt.Errorf("pgsession: delete: %w", err)
	}
	return nil
}

// DeleteOwner forgets every session of owner but the one whose id is keep, expired rows not yet
// swept included, and returns how many rows it deleted. An empty keep keeps none: no id hashes to
// the digest of "". An owner with no session, and the empty owner, which names no one, are
// (0, nil) without a query.
func (s *Store) DeleteOwner(ctx context.Context, owner, keep string) (int, error) {
	return s.deleteOwner(ctx, s.opt.DB, owner, keep)
}

func (s *Store) deleteOwner(ctx context.Context, db DB, owner, keep string) (int, error) {
	if owner == "" {
		return 0, nil
	}
	tag, err := db.Exec(ctx, s.q.delOwner, owner, hash(keep))
	if err != nil {
		return 0, fmt.Errorf("pgsession: delete owner: %w", err)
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

// Sweep deletes the rows that have expired on the application's clock, bites.Now(ctx) (the
// Service's ctx carries it; any other ctx reads time.Now()), in batches of 1000, and returns how
// many. It always runs on the pool, never on a Bound. It is what
// the Service runs every SweepEvery; call it directly to sweep at a moment of the application's
// choosing. Several instances may sweep at once: a row being deleted by one is skipped by the
// others.
func (s *Store) Sweep(ctx context.Context) (int, error) {
	now := bites.Now(ctx)
	total := 0
	for {
		tag, err := s.opt.DB.Exec(ctx, s.q.sweep, now)
		if err != nil {
			return total, fmt.Errorf("pgsession: sweep: %w", err)
		}
		n := int(tag.RowsAffected())
		total += n
		if n < sweepBatch {
			return total, nil
		}
	}
}

// Service returns the bites.Service that sweeps expired rows every SweepEvery: register it with
// app.Service. It is a bites.Every named "pgsession/<table>" (Options.Table, so "pgsession/bites_sessions" by default): Start reads the table's schema version once,
// refusing a table behind Migrations, and the sweeping goes on until Stop, which waits for a sweep in progress to end. It sweeps first after one SweepEvery,
// not at start, and on the app's clock. A failed sweep
// is logged at Warn by Every, with the app's logger, and tried again at the next tick. The Store
// serves one Service at a time. Stores on one table share a name and a sweep: register the
// Service of one only.
func (s *Store) Service() bites.Service {
	svc := taskService("pgsession/"+s.opt.Table, bites.Every("pgsession/"+s.opt.Table, s.opt.SweepEvery, func(ctx context.Context) error {
		n, err := s.Sweep(ctx)
		if err != nil {
			return fmt.Errorf("%w (table %s, %d rows deleted before it failed)", err, s.opt.Table, n)
		}
		if n > 0 {
			s.opt.Log.Info("pgsession: swept expired sessions", "table", s.opt.Table, "deleted", n)
		}
		return nil
	}))
	start, stop := svc.Start, svc.Stop
	svc.Start = func(ctx context.Context) error {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.cancel != nil {
			return errors.New("pgsession: the Service is already started: register one Service per Store")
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
