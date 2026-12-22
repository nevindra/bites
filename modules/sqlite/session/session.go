// Package session is a session.SessionStore over SQLite: an application that keeps its
// data in a SQLite file keeps its sessions there, and ends every session of a User with
// Sessions.RevokeOwner, without writing a store of its own (ADR 0122, ADR 0082, ADR 0056). It is
// modules/pg/session on modules/sqlite, with pg/session's names and behaviour, so what an agent
// learned on one is right on the other.
//
// The session id is kept only as its SHA-256, so a copy of the file hands out no id that a cookie
// could be forged from. One row holds the id's hash, the owner, the data and the expiry; the owner
// and the expiry are indexed, so ending an owner's sessions and sweeping expired rows do not scan
// the table.
//
// Whether a session has expired is judged on the application's clock, bites.Now(ctx), never on
// SQLite's. To end sessions in the same transaction as the application's own change, such as a
// password change, run the calls on Store.On(tx), a store bound to the transaction.
//
// A Store is a Component (ADR 0079): give it to app.Manage after the sqlite.Pool it runs on, and
// the app makes its table at start (the Pool applies Migrations), refuses to start on a table
// behind them (Check), and deletes expired rows while it serves (Run); there is no migration to run
// by hand and no sweep to start:
//
//	db := sqlite.Open(cfg.DatabasePath, sqlite.Options{})
//	store := session.New(db)
//	app.Manage(db, store)
//	logins := session.NewSessions[Login](app, session.SessionOptions{Keys: keys, Store: store})
//
// What differs from pg/session is what SQLite or modules/sqlite forces:
//
//   - The table is always bites_sessions, and Options has no Table: every statement is a sqlite
//     declaration, which Pool.Check prepares against the database, and a declaration's SQL is fixed
//     text. Two Sessions types on one Store share the table, so
//     Sessions.RevokeOwner of one ends the sessions of that owner in both.
//   - The table is STRICT, the id's hash and the data are BLOBs, and expires is TEXT, in UTC to the
//     millisecond, as modules/sqlite binds every time.Time: an expiry is truncated to the
//     millisecond when it is saved.
//   - New and On take a sqlite.DB; there is no session.DB, since sqlite.DB is already the
//     interface a pool, a transaction and a connection share.
//   - There is no row lock: every write runs in a sqlite.WithTx, which holds the database's one write
//     lock from its BEGIN IMMEDIATE (a savepoint when the Store is bound to a transaction), so
//     sweeps on several Stores at once run one after the other, not side by side as pg/session's
//     FOR UPDATE SKIP LOCKED lets them.
//
// The statements are declared by the first New or NewWith, not when the package is linked, so a
// program that imports the package and makes no Store has nothing of it checked. A Store on the pool
// of a second database (sqlite.Options.Database) declares them on that database, and app.Manage
// applies its Migrations there when the pool's Secondary() is given too:
// app.Manage(db, analytics.Secondary(), store). Once a Store is
// made, Pool.Check and sqlitetest.Check prepare its statements (a declaration made after a Check is
// checked by the next), and fail with "no such table: bites_sessions" on a database that has not
// applied the Store's Migrations. The app applies them when the Store is given to app.Manage; a test
// applies them beside its own set:
//
//	sqlitetest.Migrate(t, pool, appSet, store.Migrations())
package session

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/job"
	"github.com/nevindra/bites/migrate"
	"github.com/nevindra/bites/modules/sqlite"
	"github.com/nevindra/bites/modules/sqlite/internal/hook"
	"github.com/nevindra/bites/session"
)

// table is the table the sessions are kept in.
const table = "bites_sessions"

// defaultSweepEvery is how often expired rows are deleted when Options.SweepEvery is zero: 10
// minutes.
const defaultSweepEvery = 10 * time.Minute

// sweepBatch is how many expired rows one DELETE removes, so a sweep after a long outage holds the
// database's write lock for one batch at a time, never for the whole sweep.
const sweepBatch = 1000

// schema is version 1 of Migrations.
const schema = `CREATE TABLE IF NOT EXISTS bites_sessions (
	id_hash BLOB NOT NULL PRIMARY KEY,
	owner   TEXT,
	data    BLOB NOT NULL,
	expires TEXT NOT NULL
) STRICT;
CREATE INDEX IF NOT EXISTS bites_sessions_owner_idx ON bites_sessions (owner) WHERE owner IS NOT NULL;
CREATE INDEX IF NOT EXISTS bites_sessions_expires_idx ON bites_sessions (expires);
`

// statements are the statements of the Stores on one database, declared once by the first New or
// NewWith of a Store on it (declare), so Pool.Check prepares each against that database, only in a
// program that makes a Store, never in one that only links the package.
type statements struct {
	loadQuery    *sqlite.Query[[]byte]
	saveStmt     *sqlite.Statement
	renewStmt    *sqlite.Statement
	touchStmt    *sqlite.Statement
	deleteStmt   *sqlite.Statement
	ownerStmt    *sqlite.Statement
	sweepStmt    *sqlite.Statement
	hasMigrated  *sqlite.Query[int64]
	versionQuery *sqlite.Query[int64]
}

var declared struct {
	mu sync.Mutex
	by map[*sqlite.Database]*statements // nil is the default database
}

// declare is the statements on the database at, declaring them the first time.
func declare(at *sqlite.Database) *statements {
	declared.mu.Lock()
	defer declared.mu.Unlock()
	if s := declared.by[at]; s != nil {
		return s
	}
	var on []sqlite.DeclOption
	if at != nil {
		on = []sqlite.DeclOption{sqlite.On(at)}
	}
	s := &statements{
		loadQuery: sqlite.NewQuery[[]byte](`SELECT data FROM bites_sessions WHERE id_hash = $1 AND expires > $2`, on...),
		saveStmt: sqlite.NewStatement(`INSERT INTO bites_sessions (id_hash, owner, data, expires) VALUES ($1, NULLIF($2, ''), $3, $4)
	ON CONFLICT (id_hash) DO UPDATE SET owner = excluded.owner, data = excluded.data, expires = excluded.expires`, on...),
		renewStmt: sqlite.NewStatement(`INSERT INTO bites_sessions (id_hash, owner, data, expires) SELECT $1, NULLIF($2, ''), $3, $4
	WHERE EXISTS (SELECT 1 FROM bites_sessions WHERE id_hash = $5 AND expires > $6)
	ON CONFLICT (id_hash) DO UPDATE SET owner = excluded.owner, data = excluded.data, expires = excluded.expires`, on...),
		touchStmt:    sqlite.NewStatement(`UPDATE bites_sessions SET expires = $3 WHERE id_hash = $1 AND expires > $2`, on...),
		deleteStmt:   sqlite.NewStatement(`DELETE FROM bites_sessions WHERE id_hash = $1`, on...),
		ownerStmt:    sqlite.NewStatement(`DELETE FROM bites_sessions WHERE owner = $1 AND ($2 IS NULL OR id_hash <> $2)`, on...),
		sweepStmt:    sqlite.NewStatement(`DELETE FROM bites_sessions WHERE id_hash IN (SELECT id_hash FROM bites_sessions WHERE expires <= $1 LIMIT 1000)`, on...),
		hasMigrated:  sqlite.NewQuery[int64](`SELECT count(*) FROM sqlite_schema WHERE type = 'table' AND name = 'bites_migrations'`, on...),
		versionQuery: sqlite.NewQuery[int64](`SELECT coalesce(max(version), 0) FROM bites_migrations WHERE set_name = $1`, on...),
	}
	if declared.by == nil {
		declared.by = map[*sqlite.Database]*statements{}
	}
	declared.by[at] = s
	return s
}

var (
	_ session.SessionStore = (*Store)(nil)
	_ session.SessionStore = (*Bound)(nil)
)

// Options are the settings of NewWith. The zero Options is New's: a sweep every ten minutes, the
// default logger. There is no Table, unlike pg/session's: the table is always bites_sessions (see
// the package doc).
type Options struct {
	// SweepEvery is how often Run deletes expired rows. Zero means 10 minutes. An expired row is
	// never loaded whether or not it was swept; the sweep only frees the space.
	SweepEvery time.Duration
	// Log receives each sweep that deleted rows, at Info. Nil means slog.Default(). A failed sweep
	// is logged at Warn by job.Every with the app's logger.
	Log *slog.Logger
}

// Store implements session.SessionStore over SQLite. Make one with New; the zero value is not
// usable. It is safe for concurrent use.
type Store struct {
	db     sqlite.DB
	opt    Options
	at     *sqlite.Database // the database db reaches; nil is the default
	target bites.Migrator   // the pool of a second database, nil for the default database's
	q      *statements

	sweeper job.Task
	running atomic.Bool
}

// New returns a Store on db with the default sweep; it opens nothing and creates nothing. The first
// New or NewWith on a database declares the Store's statements on it, which the Check of its pool then
// prepares. db is the application's pool, the *sqlite.Pool of sqlite.Open (of the default database or
// of an Options.Database), or that pool wrapped by sqlite.Observe; a transaction does not say which
// database it is in, so a Store on one is of the default database:
// each write runs in a sqlite.WithTx on it, and a DB sqlite.WithTx cannot begin on is that write's error.
// New panics, naming the line that called it, when db is nil.
func New(db sqlite.DB) *Store { return newStore("New", db, Options{}) }

// NewWith is New with the settings of o. It panics, naming the line that called it, when db is nil
// or SweepEvery is negative.
func NewWith(db sqlite.DB, o Options) *Store { return newStore("NewWith", db, o) }

func newStore(fn string, db sqlite.DB, o Options) *Store {
	_, file, line, _ := runtime.Caller(2)
	where := fmt.Sprintf("%s:%d", filepath.Base(file), line)
	fail := func(format string, args ...any) {
		panic(fmt.Sprintf("sqlite/session.%s: %s\n\tregistered at %s", fn, fmt.Sprintf(format, args...), where))
	}
	if isNil(db) {
		fail("db is nil: give the application's pool, the *sqlite.Pool that sqlite.Open(path, sqlite.Options{}) returns, or any sqlite.DB")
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
	at, _ := hook.DatabaseOf(db).(*sqlite.Database)
	s := &Store{db: db, opt: o, at: at, target: hook.Target(db), q: declare(at)}
	s.sweeper = job.Every(s.ComponentName(), o.SweepEvery, func(ctx context.Context) error {
		n, err := s.Sweep(ctx)
		if err != nil {
			return fmt.Errorf("%w (table %s, %d rows deleted before it failed)", err, table, n)
		}
		if n > 0 {
			s.opt.Log.Info("sqlite/session: swept expired sessions", "table", table, "deleted", n)
		}
		return nil
	})
	return s
}

// Migrations is the schema of the Store's table as a migrate.Set named
// "sqlitesession/bites_sessions": version 1 creates the STRICT table and its two indexes, each
// statement with IF NOT EXISTS. It makes the Store a bites.MigrationSource: app.Manage gives the set
// to the sqlite.Pool, which applies it at start, beside the application's own. A test applies it
// with sqlitetest.Migrate. A release that changes the table adds a version and never changes one
// that was released.
func (s *Store) Migrations() migrate.Set {
	return migrate.Set{Name: s.ComponentName(), Migrations: []migrate.Migration{{Version: 1, SQL: schema}}}
}

// MigrationTarget is the pool of the second database (sqlite.Options.Database) the Store was made
// on, and nil for the default database's: what makes the Store a bites.MigrationTarget, so
// app.Manage applies Migrations on that database. It needs the pool's Secondary() given to Manage.
func (s *Store) MigrationTarget() bites.Migrator { return s.target }

// ComponentName is what the log and the errors of a failed start call the Store by:
// "sqlitesession/bites_sessions", in pg/session's form "<module>/<table>".
func (s *Store) ComponentName() string { return "sqlitesession/" + table }

// Check is the Store's check at start, run by app.Manage after the pool has migrated: it reads the
// schema version of the table once and fails the start, naming the Store, for a table behind
// Migrations (the Store was not given to app.Manage beside the pool, or the pool is not the one the
// Store runs on). It returns nil otherwise. That every statement of the Store fits the table is the
// pool's Check, which prepares them.
func (s *Store) Check(ctx context.Context) error {
	set := s.Migrations()
	v := int64(0)
	n, err := s.q.hasMigrated.One(ctx, s.db)
	if err != nil {
		return fmt.Errorf("sqlite/session: read the schema version of %s: %w", table, err)
	}
	if n > 0 {
		if v, err = s.q.versionQuery.One(ctx, s.db, set.Name); err != nil {
			return fmt.Errorf("sqlite/session: read the schema version of %s: %w", table, err)
		}
	}
	if int(v) < set.Version() {
		if s.at != nil {
			return fmt.Errorf("sqlite/session: the table of set %q in the database %q is at version %d and this code needs version %d: give the Store to app.Manage beside that database's pool.Secondary(), which applies the set when the app starts (a test runs sqlitetest.Migrate on the pool with store.Migrations())", set.Name, s.at.Name(), v, set.Version())
		}
		return fmt.Errorf("sqlite/session: the table of set %q is at version %d and this code needs version %d: give the Store to app.Manage beside the sqlite.Pool it runs on, as app.Manage(db, store), which applies the set when the app starts (a test runs sqlitetest.Migrate with store.Migrations())", set.Name, v, set.Version())
	}
	return nil
}

// Bound is a Store bound to one sqlite.DB, usually the application's transaction: every call of it
// runs on that DB and nowhere else, so a session change commits or rolls back with the
// application's own statements. Make one with Store.On; its zero value is not usable. It implements
// session.SessionStore as the Store does, and has no Sweep, Run, Check or Migrations: those are
// the Store's, which always runs them on the pool.
type Bound struct {
	s  *Store
	db sqlite.DB
}

// On returns the Store bound to db: Load, Save, Renew, Touch, Delete and DeleteOwner of the
// result run on db instead of on the pool, so a password change sets the hash and ends the other
// sessions of the owner in one transaction,
//
//	err := sqlite.WithTx(ctx, pool, sqlite.TxOptions{}, func(tx sqlite.Tx) error {
//		// UPDATE users SET password_hash = ... run on tx
//		_, err := store.On(tx).DeleteOwner(ctx, owner, in.S.StoreID())
//		return err
//	})
//
// Each write of the Bound is a savepoint of db, so a write that fails leaves the transaction as it
// was. The binding is a value, not a ctx: a call made on the Store itself runs on the pool, and one made
// on the Bound runs on db, so nothing runs outside the transaction without the code saying which.
// The Store does not begin, commit or roll back db. A db whose transaction has ended makes each call
// return database/sql's error (sql.ErrTxDone), wrapped as "sqlite/session: <operation>: ...", and
// does not fall back to the pool.
//
// Unlike Postgres, SQLite has one writer: a read-write sqlite.WithTx holds the database's write lock
// from its BEGIN, so a write made on the Store itself (the pool) while that transaction is open
// waits for it, and past the pool's busy timeout fails with sqlite.ErrContention. Inside the
// transaction, make every session change on the Bound. On panics when db is nil, since a nil would
// fail only at the first call, far from the line that made it.
func (s *Store) On(db sqlite.DB) *Bound {
	if isNil(db) {
		panic("sqlite/session.Store.On: db is nil: give the application's transaction, the tx that sqlite.WithTx gives its function")
	}
	return &Bound{s: s, db: db}
}

// isNil reports whether db is nil, or a nil pointer held in the interface, which is not == nil.
func isNil(db sqlite.DB) bool {
	v := reflect.ValueOf(db)
	return db == nil || v.Kind() == reflect.Pointer && v.IsNil()
}

// latest is the last instant the column orders: it holds the time as text, and a year of five
// digits sorts before every year of four.
var latest = time.Date(9999, time.December, 31, 23, 59, 59, 999_000_000, time.UTC)

// stored is the expiry as it is saved: one past latest is latest, so it never reads as expired.
func stored(expires time.Time) time.Time {
	if expires.After(latest) {
		return latest
	}
	return expires
}

// hash is the key a session is stored under: the id is never written to the table.
func hash(id string) []byte { h := sha256.Sum256([]byte(id)); return h[:] }

// Load returns the data saved for id, and false when there is none or it has expired. Whether a row
// has expired is judged on the application's clock, bites.Now(ctx), which is the same clock that
// computed the expiry and that checks the one sealed in the cookie, and never on SQLite's: an
// application on a test clock does not disagree with the cookie. A ctx that carries no app (a
// test's context.Background) reads time.Now().
func (s *Store) Load(ctx context.Context, id string) ([]byte, bool, error) {
	return s.load(ctx, s.db, id)
}

func (s *Store) load(ctx context.Context, db sqlite.DB, id string) ([]byte, bool, error) {
	data, err := s.q.loadQuery.One(ctx, db, hash(id), bites.Now(ctx))
	if errors.Is(err, sqlite.ErrNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("sqlite/session: load: %w", unmanaged(err))
	}
	if data == nil {
		data = []byte{}
	}
	return data, true, nil
}

// Save keeps data for id until expires under owner, replacing what id had, owner included. An
// empty owner is stored as NULL: the session is kept and DeleteOwner never finds it. SQLite stores
// any owner text as it is given, a NUL byte and invalid UTF-8 included, and DeleteOwner finds it by
// the same bytes. expires is stored to the millisecond, truncated, and one past the year 9999 as the
// end of it.
func (s *Store) Save(ctx context.Context, id, owner string, data []byte, expires time.Time) error {
	return s.save(ctx, s.db, id, owner, data, expires)
}

func (s *Store) save(ctx context.Context, db sqlite.DB, id, owner string, data []byte, expires time.Time) error {
	if data == nil {
		data = []byte{} // the column is NOT NULL: no data is the empty BLOB, not NULL
	}
	err := write(ctx, db, func(tx sqlite.DB) error {
		_, err := s.q.saveStmt.Exec(ctx, tx, hash(id), owner, data, stored(expires))
		return err
	})
	if err != nil {
		return fmt.Errorf("sqlite/session: save: %w", unmanaged(err))
	}
	return nil
}

// Renew keeps data for id until expires under owner, as Save does (an empty owner is NULL), only
// when old has a row that has not expired on bites.Now(ctx), and says whether it did; it leaves old
// as it was. It is one INSERT ... SELECT ... WHERE EXISTS in one write transaction, which holds the
// database's write lock, so it is the one atomic step session.SessionStore asks for: a DeleteOwner
// or Delete of old that committed first is seen and nothing is written, and one after it finds id
// under the owner. expires is stored as Save stores it.
func (s *Store) Renew(ctx context.Context, old, id, owner string, data []byte, expires time.Time) (bool, error) {
	return s.renew(ctx, s.db, old, id, owner, data, expires)
}

func (s *Store) renew(ctx context.Context, db sqlite.DB, old, id, owner string, data []byte, expires time.Time) (bool, error) {
	if data == nil {
		data = []byte{} // the column is NOT NULL: no data is the empty BLOB, not NULL
	}
	var n int64
	err := write(ctx, db, func(tx sqlite.DB) (err error) {
		n, err = s.q.renewStmt.Exec(ctx, tx, hash(id), owner, data, stored(expires), hash(old), bites.Now(ctx))
		return err
	})
	if err != nil {
		return false, fmt.Errorf("sqlite/session: renew: %w", unmanaged(err))
	}
	return n == 1, nil
}

// Touch moves the expiry of id to expires and changes nothing else, owner and data included. It is
// an UPDATE of the live row, never an insert, so a session that was deleted, swept or has expired
// on the application's clock stays gone and Touch returns false; the framework calls it to slide a
// session, so a slide that races Sessions.RevokeOwner cannot bring the session back.
func (s *Store) Touch(ctx context.Context, id string, expires time.Time) (bool, error) {
	return s.touch(ctx, s.db, id, expires)
}

func (s *Store) touch(ctx context.Context, db sqlite.DB, id string, expires time.Time) (bool, error) {
	var n int64
	err := write(ctx, db, func(tx sqlite.DB) (err error) {
		n, err = s.q.touchStmt.Exec(ctx, tx, hash(id), bites.Now(ctx), stored(expires))
		return err
	})
	if err != nil {
		return false, fmt.Errorf("sqlite/session: touch: %w", unmanaged(err))
	}
	return n == 1, nil
}

// Delete forgets id. Deleting an id that has nothing is not an error.
func (s *Store) Delete(ctx context.Context, id string) error {
	return s.del(ctx, s.db, id)
}

func (s *Store) del(ctx context.Context, db sqlite.DB, id string) error {
	err := write(ctx, db, func(tx sqlite.DB) error {
		_, err := s.q.deleteStmt.Exec(ctx, tx, hash(id))
		return err
	})
	if err != nil {
		return fmt.Errorf("sqlite/session: delete: %w", unmanaged(err))
	}
	return nil
}

// DeleteOwner forgets every session of owner but the one whose id is keep, expired rows not yet
// swept included, and returns how many rows it deleted. An empty keep keeps none, a session whose
// id is "" included. An owner with no session is (0, nil), and so is the empty owner, which names
// no one and runs no query.
func (s *Store) DeleteOwner(ctx context.Context, owner, keep string) (int, error) {
	return s.deleteOwner(ctx, s.db, owner, keep)
}

func (s *Store) deleteOwner(ctx context.Context, db sqlite.DB, owner, keep string) (int, error) {
	if owner == "" {
		return 0, nil
	}
	var kept any // NULL keeps none; hash("") would keep the session whose id is ""
	if keep != "" {
		kept = hash(keep)
	}
	var n int64
	err := write(ctx, db, func(tx sqlite.DB) (err error) {
		n, err = s.q.ownerStmt.Exec(ctx, tx, owner, kept)
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("sqlite/session: delete owner: %w", unmanaged(err))
	}
	return int(n), nil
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
// sweep at a moment of the application's choosing.
//
// Each batch is one DELETE in a sqlite.WithTx of its own, which holds the database's one write lock from
// its BEGIN IMMEDIATE and commits, so a request's write waits for one batch at most, never for the
// whole sweep. SQLite has no row lock and no SKIP LOCKED: several Stores that sweep at once (two
// processes on one file) take the lock in turn, so each row is deleted once, and a batch that waits
// past the pool's busy timeout fails the sweep with sqlite.ErrContention, tried again at the next
// tick.
func (s *Store) Sweep(ctx context.Context) (int, error) {
	now := bites.Now(ctx)
	total := 0
	for {
		var n int64
		err := write(ctx, s.db, func(tx sqlite.DB) (err error) {
			n, err = s.q.sweepStmt.Exec(ctx, tx, now)
			return err
		})
		if err != nil {
			return total, fmt.Errorf("sqlite/session: sweep: %w", unmanaged(err))
		}
		total += int(n)
		if n < sweepBatch {
			return total, nil
		}
	}
}

// Run deletes expired rows every SweepEvery, on the application's clock, until ctx ends, and
// returns once a sweep in progress has ended: it is what makes the Store a bites.Runner, which
// app.Manage runs for the life of the app. It is built on job.Every, named as the Store, so it
// sweeps first after one SweepEvery, not at start. A failed sweep is logged at Warn with the app's
// logger and tried again at the next tick. Run returns an error, doing nothing, when it has run
// before: a Store has one sweep, so give it to app.Manage once.
func (s *Store) Run(ctx context.Context) error {
	if !s.running.CompareAndSwap(false, true) {
		return errors.New("sqlite/session: Run is already running, or has run: a Store has one sweep, so give it to app.Manage once")
	}
	return s.sweeper.Run(ctx)
}

// write runs fn in a sqlite.WithTx on db: on the pool a transaction begun IMMEDIATE, which holds the
// database's one write lock from its BEGIN, waiting up to the pool's busy timeout for another
// writer; on a transaction (a Bound's) a savepoint of it, so a write that fails leaves the
// application's transaction as it was.
func write(ctx context.Context, db sqlite.DB, fn func(tx sqlite.DB) error) error {
	return sqlite.WithTx(ctx, db, sqlite.TxOptions{}, func(tx sqlite.Tx) error { return fn(tx) })
}

// unmanaged adds to the error of a table that does not exist what usually makes it: the Store was
// not given to app.Manage beside the pool, so its migrations never ran. It reads the error's text
// only on an error, never on a call that succeeds.
func unmanaged(err error) error {
	if strings.Contains(err.Error(), "no such table: "+table) {
		return fmt.Errorf("%w; the table %s is made by the Store's migrations: give the Store to app.Manage beside the pool, as app.Manage(db, store)", err, table)
	}
	return err
}
