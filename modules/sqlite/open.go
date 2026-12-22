package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/migrate"
	msqlite "modernc.org/sqlite"
)

// Options are the limits of the Pool Open makes, and what it reports of the statements it runs.
// The zero Options is the safe default: a busy timeout, so a second writer waits for the first
// rather than failing at once, one writer connection, and readers bounded by twice the number of
// CPUs.
type Options struct {
	// MaxConns is the most reading connections the pool opens, beside the one it writes on; 0 is
	// twice the number of CPUs (runtime.NumCPU), at least 4, all kept open when idle. SQLite serves
	// any number of readers beside its one writer (WAL), each on a connection of its own, and a read
	// spends part of its time in the file system, so reads in parallel gain past the CPUs: measured
	// in the module's TestThePoolSizeIsTwiceTheCPUs on 4 CPUs, 1, 2, 4, 8 and 16 connections read
	// about 23k, 37k, 71k, 94k and 99k rows a second, the last within the spread of 8. A negative
	// value is refused by Open. Writers wait for the one writer without holding a reader, so they
	// never make reads wait. A read on the pool from inside a read-only sqlite.WithTx needs a second
	// reader, which MaxConns 1 never has: run it on the tx.
	MaxConns int
	// BusyTimeout is how long a write waits for this pool's writer, and then how long a statement
	// or a BEGIN waits for a lock another process holds (SQLite's busy_timeout), before it is
	// ErrContention, a 503; 0 is 5 seconds, a negative value none, so a second writer fails at once.
	BusyTimeout time.Duration
	// Durable makes a commit reach the disk before it is acknowledged: synchronous FULL, where the
	// zero value is NORMAL. With NORMAL in WAL mode a power loss or an operating-system crash can lose
	// the last commits that were acknowledged (the file stays consistent, and a process crash loses
	// nothing), which can drop an enqueued sqlite/jobs job or a session just written. Set it when
	// losing an acknowledged commit is worse than an fsync on every commit.
	Durable bool
	// SlowQuery is how long a statement may take before Open's pool logs it at Warn, with its
	// declaration, duration, row count and number of arguments, never the arguments; 0 is 500
	// milliseconds, a negative value none, which with Log nil turns the pool's log off.
	SlowQuery time.Duration
	// Log is the logger the lines of the pool go to. Nil sends the slow statements to the logger of
	// the request (bites.Logger of the statement's context) and writes nothing else. A logger given
	// here also receives every statement as a Debug line, which its handler shows or drops.
	Log *slog.Logger
	// Observers are told of every statement the pool runs, in the order given, after the logging of
	// SlowQuery and Log, which they do not replace: for metrics, spans or a log of your own. Nil or
	// empty adds nothing. A nil Observer in it is refused by Open.
	Observers []Observer
	// Database is the database file this pool reaches, the Database a declaration's sqlite.On
	// names. Nil is the default database, which the declarations with no sqlite.On belong to. Check
	// prepares only the declarations of this pool's database, refuses a declaration whose database
	// has no pool, and refuses a second pool for one database. The default database's pool is the
	// app's Migrator, given to app.Manage itself; the pool of another database is given as
	// Pool.Secondary.
	Database *Database
}

// Pool is the database of an application: a sqlite.DB that opens its connections to one SQLite
// file as the statements need them, and a Component the app starts and stops (ADR 0122). Make one
// with Open and give it to app.Manage before everything that uses it:
//
//	db := sqlite.Open("data/app.db", sqlite.Options{})
//	app.Manage(db, migrate.FS("app", migrations, "migrations"))
//
// Given to Manage, the pool runs the migration sets the app brings (it is the app's Migrator),
// then in its Check opens the file and prepares every statement declared with NewQuery,
// NewStatement, NewTable, NewFeed, NewPage and NewKeyed against it, so a file that cannot be
// opened and a statement that does not fit the schema stop the start naming the cause; it feeds
// /readyz with Ready and is closed after the app has drained. The zero Pool is not usable: make
// one with Open. A *Pool is safe for use from many goroutines.
//
// The pool writes on one connection and reads on others (Options.MaxConns). A read-only
// sqlite.WithTx and a statement that only reads (a SELECT, a VALUES, an EXPLAIN, or a WITH with no
// INSERT, UPDATE, DELETE or REPLACE) run on a reader, which has PRAGMA query_only on; every other
// statement and every read-write transaction take turns on the writer. So a write on the pool from
// inside sqlite.WithTx waits for its own transaction and is ErrContention: run it on the tx. A
// write's rows hold the writer until they are closed.
//
// Each connection is opened with foreign_keys on (SQLite's default is off, which ignores a
// foreign key; Migrate alone turns it off, while a version runs), journal_mode WAL (readers go on beside the one writer), synchronous NORMAL (FULL
// with Options.Durable: see there for what NORMAL can lose), busy_timeout of Options.BusyTimeout, SQLite's double-quoted string literals off (so a
// misspelled "column" is an error, not a string), and every read-write transaction begun
// IMMEDIATE (see Tx).
type Pool struct {
	db     *sql.DB // the writer: one connection, taken in turns (gate)
	rdb    *sql.DB // the readers; nil, as gate is, when Open refused the path
	gate   *writeGate
	path   string
	ready  atomic.Bool
	closed atomic.Bool

	database *Database // the database it reaches; nil is the default
	test     bool      // opened by sqlitetest: not counted for the refusal of two pools of one database
	checked  bool      // its Check passed; held by pools.mu
}

// ComponentName is how the log and the errors of the app call the Pool, which makes it a Component:
// "sqlite", or "sqlite " and the name of its Database for a second one.
func (p *Pool) ComponentName() string {
	if p == nil || p.database == nil {
		return "sqlite"
	}
	return "sqlite " + p.database.name
}

var (
	_ DB             = (*Pool)(nil)
	_ bites.Checker  = (*Pool)(nil)
	_ bites.Migrator = (*Pool)(nil)
	_ bites.Readier  = (*Pool)(nil)
	_ io.Closer      = (*Pool)(nil)
)

// Open makes the Pool for the SQLite file at path ("data/app.db"; created when it does not exist,
// in a folder that must) with the limits of o. It opens no connection and returns no error, so a
// file that cannot be opened is not a crash of main: the app's start reports it. The pool's Check
// opens the file and fails the start when it cannot, and every statement run on such a pool
// answers the same error. path is a path, not a DSN: one that holds ? or begins with file: is
// refused the same way, by Check, since the pool sets the connection's options itself.
//
// Open panics, naming the line, for what cannot be a setting: an in-memory database (":memory:",
// "file::memory:", mode=memory) and an empty path, each of which gives every connection of the
// pool a database of its own (a test uses sqlitetest.Open, a file in t.TempDir()), a negative
// MaxConns, and a nil Observer in Observers. A Pool that is never given to app.Manage is closed
// with Close.
func Open(path string, o Options) *Pool {
	p := openPool(path, o, callerWhere())
	p.database = o.Database
	pools.mu.Lock()
	pools.live = append(pools.live, p)
	pools.mu.Unlock()
	return p
}

func openPool(path string, o Options, where string) *Pool {
	if strings.TrimSpace(path) == "" || path == ":memory:" || strings.HasPrefix(path, "file::memory:") || strings.Contains(path, "mode=memory") {
		panic(fmt.Errorf("%s: sqlite.Open: %q is an in-memory database, and each connection of the pool would open a database of its own: give the path of a file (\"data/app.db\"); a test uses sqlitetest.Open(t), a fresh file in t.TempDir()", where, path))
	}
	if o.MaxConns < 0 {
		panic(fmt.Errorf("%s: sqlite.Open: Options.MaxConns is %d, which is not a number of connections: leave it 0 for the default (twice the number of CPUs, at least 4), or give the most reading connections the pool may open", where, o.MaxConns))
	}
	for i, ob := range o.Observers {
		if ob == nil {
			panic(fmt.Errorf("%s: sqlite.Open: Options.Observers[%d] is nil: give the function that is told of each statement, or leave it out", where, i))
		}
	}
	var obs []Observer
	if o.SlowQuery >= 0 || o.Log != nil {
		slow := o.SlowQuery
		if slow == 0 {
			slow = 500 * time.Millisecond
		}
		obs = append(obs, logObserver(o.Log, slow))
	}
	obs = append(obs, o.Observers...)
	p := &Pool{path: path}
	if strings.ContainsRune(path, '?') || strings.HasPrefix(path, "file:") {
		p.db = sql.OpenDB(errConnector{fmt.Errorf("sqlite.Open: the path %q given at %s holds a query or is a URI, and the pool sets the connection's options itself: give the path of the file alone (\"data/app.db\")", path, where)})
		return p
	}
	inner, err := msqlite.NewConnector(dsn(path, o, false))
	var readers driver.Connector
	if err == nil {
		readers, err = msqlite.NewConnector(dsn(path, o, true))
	}
	if err != nil {
		p.db = sql.OpenDB(errConnector{fmt.Errorf("sqlite.Open: the path %q given at %s cannot be opened: %v", path, where, err)})
		return p
	}
	told := observeAll(obs)
	p.gate = newWriteGate(busyTimeout(o))
	p.db = sql.OpenDB(&connector{inner: inner, obs: told, gate: p.gate})
	p.db.SetMaxOpenConns(1)
	p.db.SetMaxIdleConns(1)
	n := o.MaxConns
	if n == 0 {
		n = max(4, 2*runtime.NumCPU())
	}
	p.rdb = sql.OpenDB(&connector{inner: readers, obs: told, readOnly: true})
	p.rdb.SetMaxOpenConns(n)
	p.rdb.SetMaxIdleConns(n)
	return p
}

// busyTimeout is Options.BusyTimeout with its zero and negative values read.
func busyTimeout(o Options) time.Duration {
	switch {
	case o.BusyTimeout == 0:
		return 5 * time.Second
	case o.BusyTimeout < 0:
		return 0
	}
	return o.BusyTimeout
}

// dsn is the name modernc opens: the path as a file: URI (so a path with % or # is read as given)
// with the options of the pool: the writer's, or with reader those of a reader.
func dsn(path string, o Options, reader bool) string {
	busy := busyTimeout(o)
	u := url.URL{Scheme: "file", Opaque: (&url.URL{Path: path}).EscapedPath()}
	q := url.Values{}
	q.Set("_busy_timeout", strconv.FormatInt(busy.Milliseconds(), 10))
	q.Set("_foreign_keys", "1")
	q.Set("_journal_mode", "WAL")
	if o.Durable {
		q.Set("_synchronous", "FULL")
	} else {
		q.Set("_synchronous", "NORMAL")
	}
	q.Set("_txlock", "immediate")
	q.Set("_dqs", "0")
	if reader {
		q.Del("_txlock")
		q.Set("_query_only", "1") // applied last, after journal_mode: a misrouted write is refused
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// Check is the start-up check the app runs once the migrations are applied: it opens the file and
// prepares every declared statement against it (see checkDecls). It returns the error of a file
// it cannot open, or one error that lists every declaration that does not fit the schema and
// every table that is not STRICT, each declaration with the line that declared it:
//
//	sqlite: 2 of 31 declarations do not fit the database:
//		users.go:12 sqlite.NewQuery[app.User]: no such column: emial
//		users.go:20 sqlite.NewTable[app.User]("users"): the column "age" is TEXT and cannot be read into User.Age (int)
//
// Preparing is SQLite's own (no row is read or written), so an unknown table or column and a
// syntax error are reported in its words. Each result is then compared with its T by name, and a
// column of a table by its declared type: an INTEGER column into a string field, a TEXT one into
// an int; and a nullable column into a field that takes no NULL while no condition of the SQL
// names it (an expression, a view, a virtual table and a generated column are not judged). A
// table's insert, update and delete are prepared too, and its columns read from PRAGMA
// table_xinfo: a NOT NULL column with no default that T has no field for (an Insert would fail),
// a field tagged default whose column has none, and a field tagged updated whose column has no
// default or whose table has no UPDATE trigger that sets it. A declaration that answers rows must
// be a NewQuery and one that answers none a NewStatement.
//
// Every table of the database must be STRICT (CREATE TABLE ... STRICT): without it SQLite stores
// the text 'abc' in an INTEGER column, and a field reads it as an error at run time or as a
// value of the wrong type. A declaration made after Check ran is usable, and is checked by the
// next Check; a test runs it with sqlitetest.Check. It prepares only the declarations of the pool's
// database (Options.Database), refuses, naming the line, a declaration whose database has no pool
// opened, and refuses a second checked pool of one database (pools opened by sqlitetest are not
// counted). Check does not hold a Feed to an index
// (CheckIndexes does, in sqlitetest.Check), so a missing index never stops the app from starting.
func (p *Pool) Check(ctx context.Context) error {
	if err := p.unopened(); err != nil {
		return err
	}
	if err := p.ping(ctx); err != nil {
		return err
	}
	// refuseDatabases marks this pool checked, so a Check of a twin running beside this one sees it;
	// a Check that fails takes the mark back.
	pools.mu.Lock()
	was, passed := p.checked, false
	pools.mu.Unlock()
	defer func() {
		if !passed {
			pools.mu.Lock()
			p.checked = was
			pools.mu.Unlock()
		}
	}()
	if err := p.refuseDatabases(); err != nil {
		return err
	}
	if err := checkDecls(ctx, p); err != nil {
		return err
	}
	passed = true
	pools.mu.Lock() // beside Close, which sets both under it
	p.ready.Store(!p.closed.Load())
	pools.mu.Unlock()
	return nil
}

// Ready is whether the file could be opened and every declaration fitted it when Check ran, and
// the pool has not been closed: what /readyz reads. It reads a flag and does no I/O.
func (p *Pool) Ready() bool { return p != nil && p.ready.Load() }

// Migrate applies the migration sets in order, each version in one IMMEDIATE transaction with its
// row in bites_migrations (set_name, version, checksum), so a second process that starts on the
// same file waits for the first and finds the version applied (see migrate.Set): the app calls it
// with every set the Components of Manage bring, before any Check. A set's version that is
// recorded with another checksum is refused (a migration changed after it was applied: add a
// version instead), and a version that fails is rolled back alone, naming its set and version. A
// version holding a statement that begins or ends a transaction is not run (migrate.Migration.Check).
// The pool is the one Migrator of an app: a second is refused by app.Check.
//
// The wait for another process's migration is not bounded by BusyTimeout: a BEGIN that gets
// SQLITE_BUSY is tried again until ctx ends.
//
// A version runs with foreign keys off, so that it can rebuild a table (CREATE the new one, INSERT
// ... SELECT, DROP the old, RENAME) without the DROP firing the ON DELETE of the rows that refer to
// it. No ON DELETE or ON UPDATE action fires while it runs, a DELETE of a parent row included: a
// version deletes or updates the children itself. Before the commit, PRAGMA foreign_key_check reads
// the whole database, and a version that leaves a row referring to nothing is refused and rolled
// back, naming the rows. Foreign keys are on again afterwards, however the version ended. A version
// that holds PRAGMA foreign_keys or a -- bites:no-transaction line is refused before it runs.
func (p *Pool) Migrate(ctx context.Context, sets ...migrate.Set) error {
	for {
		err := p.ping(ctx)
		if err == nil {
			break
		}
		// Processes that open a new file together can find it locked while one of them makes it a
		// WAL database; that is waited out as another's migration is.
		if !errors.Is(translate(err, "open", ""), ErrContention) {
			return err
		}
		select {
		case <-ctx.Done():
			return errors.Join(err, ctx.Err())
		case <-time.After(50 * time.Millisecond):
		}
	}
	return runMigrations(ctx, p, sets)
}

// unopened is the error of a Pool that Open did not make.
func (p *Pool) unopened() error {
	if p == nil {
		return errors.New("sqlite: the Pool is nil: make one with sqlite.Open")
	}
	if p.db == nil {
		return errors.New("sqlite: the Pool is the zero value: make one with sqlite.Open")
	}
	return nil
}

// cannotOpen is the error of a database file no connection could be opened on, which names a
// folder that is not there: SQLite says only that it could not open the file.
func (p *Pool) cannotOpen(err error) error {
	dir := filepath.Dir(p.path)
	if _, serr := os.Stat(dir); errors.Is(serr, fs.ErrNotExist) {
		return fmt.Errorf("sqlite: cannot open the database %s: the folder %q does not exist: make it, since SQLite makes the file, not its folder: %w", p.path, dir, err)
	}
	return fmt.Errorf("sqlite: cannot open the database %s: %w", p.path, err)
}

// ping is the error of a pool whose file cannot be opened. Migrate runs before Check, so it says
// what Check says.
func (p *Pool) ping(ctx context.Context) error {
	if err := p.unopened(); err != nil {
		return err
	}
	// The writer first, so a new file is made a WAL database by the connection that writes. A turn
	// that is taken means the writer is open and in use, so there is nothing to ping.
	if turn, free := p.gate.try(); free {
		err := p.db.PingContext(ctx)
		p.gate.done(turn)
		if err != nil {
			return p.cannotOpen(err)
		}
	}
	if p.rdb != nil {
		if err := p.rdb.PingContext(ctx); err != nil {
			return p.cannotOpen(err)
		}
	}
	return nil
}

// Close closes the connections once the statements running on them have finished, after which
// Ready is false. The app calls it last, once it has drained; calling it again is harmless.
func (p *Pool) Close() error {
	if p == nil {
		return nil
	}
	pools.mu.Lock()
	p.closed.Store(true)
	p.ready.Store(false)
	pools.live = slices.DeleteFunc(pools.live, func(o *Pool) bool { return o == p })
	pools.mu.Unlock()
	var errs []error
	if p.rdb != nil {
		errs = append(errs, p.rdb.Close()) // readers first: the last connection to close removes the WAL
	}
	if p.db != nil {
		errs = append(errs, p.db.Close())
	}
	return errors.Join(errs...)
}

// BeginTx begins a transaction on a connection of the pool: IMMEDIATE on the writer, or with
// opts.ReadOnly a deferred one on a reader, where writes are refused (see TxOptions);
// opts.Isolation is ignored, since SQLite's transactions are serializable. A read-write one waits
// up to Options.BusyTimeout for the writer. sqlite.WithTx calls it, and is what an application
// calls.
func (p *Pool) BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error) {
	if err := p.unopened(); err != nil {
		return nil, err
	}
	if opts != nil && opts.ReadOnly && p.rdb != nil {
		return p.rdb.BeginTx(ctx, opts)
	}
	turn, err := p.gate.take(ctx)
	if err != nil {
		return nil, err
	}
	tx, err := p.db.BeginTx(ctx, opts)
	if err != nil {
		p.gate.done(turn)
	}
	return tx, err // the turn is given back when the transaction ends
}

// ExecContext runs a statement that answers no rows, on the writer.
func (p *Pool) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if err := p.unopened(); err != nil {
		return nil, err
	}
	turn, err := p.gate.take(ctx)
	if err != nil {
		return nil, err
	}
	defer p.gate.done(turn)
	return p.db.ExecContext(ctx, query, args...)
}

// QueryContext runs a statement and answers its rows: on a reader for a statement that only
// reads, and on the writer, which it holds until the rows are closed, for every other.
func (p *Pool) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if err := p.unopened(); err != nil {
		return nil, err
	}
	if p.rdb != nil && readsOnly(query) {
		return p.rdb.QueryContext(ctx, query, args...)
	}
	turn, err := p.gate.take(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := p.db.QueryContext(ctx, query, args...)
	if err != nil {
		p.gate.done(turn)
	}
	return rows, err
}

// QueryRowContext runs a statement and answers its first row, on the connection QueryContext
// would.
func (p *Pool) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if p == nil {
		return nilPoolDB().QueryRowContext(ctx, query)
	}
	if p.db == nil {
		return zeroPoolDB().QueryRowContext(ctx, query)
	}
	if p.rdb != nil && readsOnly(query) {
		return p.rdb.QueryRowContext(ctx, query, args...)
	}
	turn, err := p.gate.take(ctx)
	if err != nil {
		return turnedAway().QueryRowContext(ctx, query)
	}
	row := p.db.QueryRowContext(ctx, query, args...)
	if row.Err() != nil {
		p.gate.done(turn)
	}
	return row
}
