package pg

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/migrate"
	pgmigrate "github.com/nevindra/bites/modules/pg/migrate"
)

// Options are the limits of the Pool Open makes, and what it reports of the statements it runs. The zero Options is the safe default: a connect
// timeout, a statement timeout and an idle-in-transaction timeout, so a database that does not
// answer, a statement that runs away and a transaction left open each end. A setting the URL gives
// (statement_timeout=..., connect_timeout=..., pool_max_conns=...) is kept where its Option is
// zero; an Option that is set wins over the URL.
type Options struct {
	// MaxConns is the most connections the pool opens; 0 is 10, or the URL's pool_max_conns when it
	// gives one. It is a fixed number on purpose: a default that follows the number of CPUs is the
	// node's, not the container's, and many replicas of it ask the database for more connections than
	// it has. Give the most the database may serve this app, which is its max_connections less the
	// other users, divided by the replicas. A negative value is refused by Open.
	MaxConns int32
	// AcquireTimeout bounds the wait for a free connection when all MaxConns are in use; 0 is 5
	// seconds, a negative value none (the wait lasts as long as the statement's context). A wait that
	// ends is ErrBusy, a 503 with Retry-After, never a statement that ran.
	AcquireTimeout time.Duration
	// ConnectTimeout bounds opening one connection; 0 is 5 seconds.
	ConnectTimeout time.Duration
	// StatementTimeout is the server's statement_timeout for every connection; 0 is 30 seconds, a
	// negative value none.
	StatementTimeout time.Duration
	// IdleInTransactionTimeout is the server's idle_in_transaction_session_timeout, which ends a
	// session whose transaction waits on the application; 0 is 60 seconds, a negative value none.
	IdleInTransactionTimeout time.Duration
	// SlowQuery is how long a statement may take before Open's pool logs it at Warn, with its
	// declaration, duration, row count and number of arguments, never the arguments; 0 is 500
	// milliseconds, a negative value none, which with Log nil turns the pool's log off.
	SlowQuery time.Duration
	// Log is the logger the lines of the pool go to. Nil sends the slow statements to the logger of
	// the request (bites.Logger of the statement's context) and writes nothing else. A logger given
	// here also receives every statement as a Debug line, which its handler shows or drops, since
	// asking the logger of the request whether Debug is on would cost an allocation for each
	// statement.
	Log *slog.Logger
	// Observers are told of every statement the pool runs, in the order given, after the logging of
	// SlowQuery and Log, which they do not replace: for metrics, spans (modules/otelpg) or a log of
	// your own (ADR 0099). Nil or empty adds nothing. A nil Observer in it is refused by Open.
	Observers []Observer
	// Database is the database this pool reaches, the Database a declaration's pg.On names. Nil is
	// the default database, which the declarations with no pg.On belong to. Check prepares only the
	// declarations of this pool's database, refuses a declaration whose database has no pool, and
	// refuses a second pool for one database. The default database's pool is the app's Migrator,
	// given to app.Manage itself; the pool of another database is given as Pool.Secondary.
	Database *Database
	// DisableReadiness opts this pool out of gating /readyz: when true, Ready (and Secondary.Ready)
	// always returns true for a non-nil pool instead of waiting for Check or flipping false on
	// Close. The zero value (false) keeps /readyz gated on the pool. Use this in HA deployments
	// where multiple nodes share one Postgres behind a floating IP or keepalived probe on /readyz,
	// so apps keep Open's pool limits, timeouts, slow-query logging and Migrator without tying
	// /readyz to the shared database. Check, Migrate and Close still run as usual.
	DisableReadiness bool
}

// Pool is the database of an application: a pg.DB that opens its connections as the statements
// need them, and a Component the app starts and stops (ADR 0099). Make one with Open and give it to
// app.Manage before everything that uses it:
//
//	db := pg.Open(cfg.DatabaseURL, pg.Options{})
//	app.Manage(db, migrate.FS("app", migrations, "migrations"))
//
// Given to Manage, the pool runs the migration sets the app brings (it is the app's Migrator),
// then in its Check connects to the database and prepares every statement declared with
// NewQuery, NewStatement, NewTable, NewFeed, NewPage and NewKeyed against it, so an unreachable database,
// a malformed URL and a statement that does not fit the schema stop the start naming the cause;
// it feeds /readyz with Ready and is closed after the app has drained. The zero Pool is not
// usable: make one with Open. A *Pool is safe for use from many goroutines.
type Pool struct {
	pool    *pgxpool.Pool
	err     error // why there is no pool: the URL could not be read
	acquire time.Duration
	max     int32        // MaxConns of the pool
	inUse   atomic.Int32 // connections taken, or being taken, through conn: counted here because pgxpool.Stat allocates on every statement
	ready   atomic.Bool
	closed  atomic.Bool

	database         *Database // the database it reaches; nil is the default
	disableReadiness bool      // Options.DisableReadiness: Ready always answers true
	test             bool      // opened by pgtest: not counted for the refusal of two pools of one database
	checked          bool      // its Check passed; held by pools.mu
}

// ComponentName is how the log and the errors of the app call the Pool, which makes it a Component:
// "pg", or "pg " and the name of its Database for a second one.
func (p *Pool) ComponentName() string {
	if p == nil || p.database == nil {
		return "pg"
	}
	return "pg " + p.database.name
}

var (
	_ DB             = (*Pool)(nil)
	_ pgmigrate.DB   = (*Pool)(nil)
	_ bites.Checker  = (*Pool)(nil)
	_ bites.Migrator = (*Pool)(nil)
	_ bites.Readier  = (*Pool)(nil)
	_ io.Closer      = (*Pool)(nil)
)

// Open makes the Pool for url (postgres://user:pass@host:5432/db?sslmode=...) with the limits of
// o. It opens no connection and returns no error, so a database that is down when the program
// starts is not a crash of main: the app's start reports it. The pool's Check connects and fails
// the start when the database cannot be reached, a malformed url fails it the same way, and
// every statement run on a Pool that has no database answers the same error. url is a
// bites.Secret, so it never prints in a log: read it with config.Load into a bites.Secret field,
// or wrap a string with bites.NewSecret.
//
// Open panics, naming the line, for what cannot be a setting: a negative MaxConns, and a nil
// Observer in Observers. A Pool reaches one database, Options.Database, which is the default
// database when nil; see Database for an app with a second. A Pool that is never given to app.Manage is closed with Close.
func Open(url bites.Secret, o Options) *Pool {
	p := openPool(url, o, callerWhere())
	p.database = o.Database
	pools.mu.Lock()
	pools.live = append(pools.live, p)
	pools.mu.Unlock()
	return p
}

func openPool(url bites.Secret, o Options, where string) *Pool {
	if o.MaxConns < 0 {
		panic(fmt.Errorf("%s: pg.Open: Options.MaxConns is %d, which is not a number of connections: leave it 0 for the default (10), or give the most the database may serve this app", where, o.MaxConns))
	}
	for i, ob := range o.Observers {
		if ob == nil {
			panic(fmt.Errorf("%s: pg.Open: Options.Observers[%d] is nil: give the function that is told of each statement, or leave it out", where, i))
		}
	}
	cfg, err := pgxpool.ParseConfig(url.Reveal())
	if err != nil {
		// pgx's own words can quote the URL with its password (a malformed one is the case where they
		// do), so the message is ours and says what usually makes a URL malformed.
		return &Pool{
			err:              fmt.Errorf("pg.Open: the database URL (%s) is not a Postgres connection string: give postgres://user:password@host:5432/database; a user or password that holds @ : / ? # or a space must be percent-encoded (%%40 %%3A %%2F %%3F %%23 %%20), and the port must be a number", where),
			disableReadiness: o.DisableReadiness,
		}
	}
	switch {
	case o.MaxConns > 0:
		cfg.MaxConns = o.MaxConns
	case !givesMaxConns(url.Reveal()):
		cfg.MaxConns = defaultMaxConns
	}
	acquire := durationOr(o.AcquireTimeout, 5*time.Second)
	if o.AcquireTimeout < 0 {
		acquire = 0
	}
	if o.ConnectTimeout > 0 || cfg.ConnConfig.ConnectTimeout == 0 {
		cfg.ConnConfig.ConnectTimeout = durationOr(o.ConnectTimeout, 5*time.Second)
	}
	setParam(cfg, "statement_timeout", o.StatementTimeout, 30*time.Second)
	setParam(cfg, "idle_in_transaction_session_timeout", o.IdleInTransactionTimeout, 60*time.Second)
	var obs []Observer
	if o.SlowQuery >= 0 || o.Log != nil {
		slow := o.SlowQuery
		if slow == 0 {
			slow = 500 * time.Millisecond
		}
		obs = append(obs, logObserver(o.Log, slow))
	}
	obs = append(obs, o.Observers...)
	if fn := observeAll(obs); fn != nil {
		cfg.ConnConfig.Tracer = &tracer{fn: fn}
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		return &Pool{
			err:              fmt.Errorf("pg.Open: the pool could not be made from the database URL and Options given at %s: %v", where, err),
			disableReadiness: o.DisableReadiness,
		}
	}
	return &Pool{pool: pool, acquire: acquire, max: cfg.MaxConns, disableReadiness: o.DisableReadiness}
}

// givesMaxConns reports whether the URL has the setting pool_max_conns, as opposed to the text in
// a password or a name. pgxpool.ParseConfig takes the setting out of what it returns, and pgx's
// keeps it.
func givesMaxConns(url string) bool {
	cfg, err := pgconn.ParseConfig(url)
	if err != nil {
		return false
	}
	_, ok := cfg.RuntimeParams["pool_max_conns"]
	return ok
}

// defaultMaxConns is the size of the pool when neither Options.MaxConns nor the URL says.
const defaultMaxConns = 10

func durationOr(d, def time.Duration) time.Duration {
	if d == 0 {
		return def
	}
	return d
}

// setParam sets a server setting in milliseconds: the Option when set (negative: 0, which is
// none), else the URL's, else the default.
func setParam(cfg *pgxpool.Config, name string, opt, def time.Duration) {
	p := cfg.ConnConfig.RuntimeParams
	_, inURL := p[name]
	switch {
	case opt < 0:
		p[name] = "0"
	case opt > 0:
		p[name] = strconv.FormatInt(opt.Milliseconds(), 10)
	case !inURL:
		p[name] = strconv.FormatInt(def.Milliseconds(), 10)
	}
}

// Check is the start-up check the app runs once the migrations are applied: it connects to the
// database and prepares every declared statement against it (see checkDecls). It returns the
// error of a URL Open could not read, the error of a database it cannot reach, or one error that
// lists every declaration that does not fit the schema, each with the line that declared it:
//
//	pg: 2 of 31 declarations do not fit the database:
//		users.go:12 pg.NewQuery[app.User]: column "emial" does not exist (SQLSTATE 42703)
//		users.go:20 pg.NewTable[app.User]("users"): the column "age" is text and cannot be read into User.Age (int)
//
// Preparing is Postgres's own parse and describe (no row is read or written), so an unknown
// table or column, a syntax error and a parameter whose type cannot be worked out are reported in
// its words. Each result is then compared with its T: a column T has no field for, a field no
// column fills, a column whose type cannot be read into its field, and a column the table allows to
// be NULL that is read into a field that takes no NULL while no condition of the SQL names it (an
// expression, a view and a generated column are not judged). A table's insert and
// update are prepared too, its fields' types held to its columns', and its columns read from
// pg_attribute: a NOT NULL column with no default that T has no field for (an Insert would fail),
// and a field tagged default whose column has none. A declaration that answers rows must be a
// NewQuery and one that answers none a NewStatement. Each is prepared in a transaction that is
// rolled back. A declaration made after Check ran is usable, and is checked by the next Check; a
// test runs it with pgtest.Check. Check does not hold a Feed to an index (CheckIndexes does, in
// pgtest.Check and before a deploy), so a missing index never stops the app from starting.
//
// It prepares only the declarations of the pool's database (Options.Database). It refuses, naming
// the line, a declaration whose database has no pool opened, and a second checked pool of one
// database (pools opened by pgtest are not counted, so tests that each make a pool run side by
// side).
func (p *Pool) Check(ctx context.Context) error {
	if err := p.ping(ctx); err != nil {
		return err
	}
	p.warnMaxConns(ctx)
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

// unopened is the error of a Pool that Open did not make.
func (p *Pool) unopened() error {
	if p == nil || (p.pool == nil && p.err == nil) {
		return errors.New("pg: the Pool is nil or the zero value: make one with pg.Open")
	}
	return nil
}

// warnMaxConns logs at Warn when MaxConns alone is more than the max_connections of the server:
// with replicas it is worse, so the line says to divide.
func (p *Pool) warnMaxConns(ctx context.Context) {
	var v string
	if p.pool.QueryRow(ctx, "SHOW max_connections").Scan(&v) != nil {
		return
	}
	if n, err := strconv.Atoi(v); err == nil && n > 0 && int(p.pool.Config().MaxConns) > n {
		slog.Default().Warn("pg: Options.MaxConns is more than the max_connections of the database, so the pool cannot open its connections: give MaxConns the share of max_connections this app and each of its replicas may use", "MaxConns", p.pool.Config().MaxConns, "max_connections", n)
	}
}

// Ready is whether the database was reachable and every declaration fitted it when Check ran, and
// the pool has not been closed: what /readyz reads, so no traffic is sent to an app whose
// database was never reached. When Options.DisableReadiness is true, Ready always returns true for
// a non-nil pool so /readyz does not depend on it. It reads a flag and does no I/O.
func (p *Pool) Ready() bool { return p != nil && (p.disableReadiness || p.ready.Load()) }

// Migrate applies the migration sets in order, each version in a transaction of its own under an
// advisory lock, so instances that start together apply it once (see pg/migrate.Run, which it
// runs): the app calls it with every set the Components of Manage bring, before any Check. The
// pool is the one Migrator of an app: a second is refused by app.Check.
//
// It runs on a connection of its own, opened for the migrations and closed after them, with no
// statement_timeout, so a statement that takes minutes is not stopped by the 30 seconds of the
// pool, and the waits of the lock of another instance do not use a connection the app needs. What
// bounds it is the context the app gives, whose limit is Options.ComponentTimeout (30 seconds
// unless set): a migration that needs longer is run before the deploy by pg/migrate.Run in a job, or
// the option is raised, and the error says so. When every set is already applied it reads
// bites_migrations and writes nothing. A version marked pg/migrate.NoTransaction (CREATE INDEX
// CONCURRENTLY) runs alone on that connection.
func (p *Pool) Migrate(ctx context.Context, sets ...migrate.Set) error {
	if err := p.ping(ctx); err != nil {
		return err
	}
	cfg := p.pool.Config().ConnConfig.Copy()
	cfg.RuntimeParams["statement_timeout"] = "0"
	cfg.Tracer = nil
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return fmt.Errorf("pg: cannot open the connection the migrations run on: %w", err)
	}
	defer func() {
		c, cancel := cleanupCtx(ctx)
		defer cancel()
		conn.Close(c)
	}()
	err = pgmigrate.Run(ctx, conn, sets...)
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("pg: the migrations did not finish in the time the app gives a Component to migrate (Options.ComponentTimeout, 30 seconds unless set): raise it for a migration that takes longer, or apply the migrations before the deploy with pg/migrate.Run in a job, and the app finds them applied: %w", err)
	}
	return err
}

// ping is the error of a pool that has no database: the URL Open could not read, or a database
// that does not answer. Migrate runs before Check, so it says what Check says.
func (p *Pool) ping(ctx context.Context) error {
	if err := p.unopened(); err != nil {
		return err
	}
	if p.err != nil {
		return p.err
	}
	if err := p.pool.Ping(ctx); err != nil {
		return fmt.Errorf("pg: cannot reach the database: %w%s", err, poolerHint(err))
	}
	return nil
}

// poolerHint says what to change when the server refused a startup parameter, which is what a
// connection pooler such as PgBouncer does with the statement_timeout and
// idle_in_transaction_session_timeout the pool sends on every connection: its words are "unsupported
// startup parameter". It is empty for any other error.
func poolerHint(err error) string {
	if err == nil || !strings.Contains(err.Error(), "unsupported startup parameter") {
		return ""
	}
	return ": the server, most likely a connection pooler such as PgBouncer, refuses the settings the pool sends when it connects (statement_timeout and idle_in_transaction_session_timeout): list them in the pooler's ignore_startup_parameters (PgBouncer: ignore_startup_parameters = statement_timeout,idle_in_transaction_session_timeout) and set them on the role instead (ALTER ROLE app SET statement_timeout = '30s'); behind a pooler in transaction mode also add default_query_exec_mode=cache_describe to the URL (PgBouncer 1.21 and later with max_prepared_statements set needs no change to it), and run the migrations on the database's own address, not the pooler's"
}

// Close closes the connections once the statements running on them have finished, after which
// Ready is false. The app calls it last, once it has drained, so a statement still running at
// shutdown finishes; calling it again is harmless.
func (p *Pool) Close() error {
	if p == nil {
		return nil
	}
	pools.mu.Lock()
	p.closed.Store(true)
	p.ready.Store(false)
	pools.live = slices.DeleteFunc(pools.live, func(o *Pool) bool { return o == p })
	pools.mu.Unlock()
	if p.pool != nil {
		p.pool.Close()
	}
	return nil
}

// ErrBusy is what a statement or a transaction answers when every connection of the pool stayed
// in use for Options.AcquireTimeout: the statement was not sent. Returned from a handler it is a
// 503 problem+json with Retry-After: 1. errors.Is(err, pg.ErrBusy) finds it.
var ErrBusy error = busy{}

type busy struct{}

func (busy) Error() string {
	return "pg: every connection of the pool is in use (Options.MaxConns), and none came free in time (Options.AcquireTimeout)"
}
func (busy) HTTPError() *bites.StatusError {
	return bites.ServiceUnavailable("the database is busy; send the request again").WithHeader("Retry-After", "1")
}

// conn gives a connection of the pool: one when the pool has room is taken with no timer, and a wait
// for one while every connection is in use is bounded by Options.AcquireTimeout, which ends as
// ErrBusy. Its release is the caller's, through p.release. The connections in use are counted here
// with an atomic, because asking the pgxpool.Pool (Stat) allocates on every statement.
func (p *Pool) conn(ctx context.Context) (*pgxpool.Conn, error) {
	if err := p.unopened(); err != nil {
		return nil, err
	}
	if p.err != nil {
		return nil, p.err
	}
	n := p.inUse.Add(1)
	if p.acquire <= 0 || n <= p.max {
		c, err := p.pool.Acquire(ctx)
		if err != nil {
			p.inUse.Add(-1)
		}
		return c, err
	}
	actx, cancel := context.WithTimeout(ctx, p.acquire)
	defer cancel()
	c, err := p.pool.Acquire(actx)
	if err != nil {
		p.inUse.Add(-1)
		if ctx.Err() == nil && actx.Err() != nil {
			return nil, ErrBusy
		}
	}
	return c, err
}

// release gives a connection taken with conn back to the pool. A connection pgxpool destroys (one a
// cancelled statement closed, or one left in a transaction) keeps its place until pgx has cleaned
// it up, which takes up to 15 seconds when the server does not answer, so it is counted as in use
// until then and a statement that has to wait for the place waits under AcquireTimeout.
func (p *Pool) release(c *pgxpool.Conn) {
	conn := c.Conn().PgConn()
	if conn.IsClosed() || conn.IsBusy() || conn.TxStatus() != 'I' {
		done := conn.CleanupDone()
		c.Release()
		go func() {
			<-done
			p.inUse.Add(-1)
		}()
		return
	}
	c.Release()
	p.inUse.Add(-1)
}

// Begin starts a transaction on a connection of the pool.
func (p *Pool) Begin(ctx context.Context) (pgx.Tx, error) {
	return p.BeginTx(ctx, pgx.TxOptions{})
}

// BeginTx starts a transaction with the isolation level and access mode of opts; pg.WithTx calls it.
func (p *Pool) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	c, err := p.conn(ctx)
	if err != nil {
		return nil, err
	}
	tx, err := c.BeginTx(ctx, opts)
	if err != nil {
		p.release(c)
		return nil, err
	}
	return &poolTx{Tx: tx, p: p, c: c}, nil
}

// poolTx gives its connection back to the pool when the transaction ends.
type poolTx struct {
	pgx.Tx
	p *Pool
	c *pgxpool.Conn
}

func (t *poolTx) Commit(ctx context.Context) error {
	err := t.Tx.Commit(ctx)
	t.release()
	return err
}

func (t *poolTx) Rollback(ctx context.Context) error {
	err := t.Tx.Rollback(ctx)
	t.release()
	return err
}

func (t *poolTx) release() {
	if t.c != nil {
		t.p.release(t.c)
		t.c = nil
	}
}

// Exec runs a statement that answers no rows. It takes SQL as a string and so skips Check and
// the translation of errors that the declarations (NewQuery, NewStatement, NewTable) give: it is
// for the modules of the core, a migration and a program that has no declaration to make, never
// for a handler (ADR 0099).
func (p *Pool) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c, err := p.conn(ctx)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	defer p.release(c)
	return c.Exec(ctx, sql, args...)
}

// Query runs a statement and answers its rows. Like Exec it takes SQL as a string, for the modules
// and for a program that has no declaration to make; a handler declares its statement with NewQuery.
func (p *Pool) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c, err := p.conn(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := c.Query(ctx, sql, args...)
	if err != nil {
		p.release(c)
		return nil, err
	}
	return &poolRows{Rows: rows, p: p, c: c}, nil
}

// poolRows gives its connection back to the pool when the rows are closed.
type poolRows struct {
	pgx.Rows
	p *Pool
	c *pgxpool.Conn
}

func (r *poolRows) Close() {
	r.Rows.Close()
	r.release()
}

// Next closes the rows of pgx itself when it answers false, which does not reach Close above, so a
// caller that reads to the end without a Close gives the connection back all the same.
func (r *poolRows) Next() bool {
	if r.Rows.Next() {
		return true
	}
	r.release()
	return false
}

func (r *poolRows) release() {
	if r.c != nil {
		r.p.release(r.c)
		r.c = nil
	}
}

// QueryRow runs a statement and answers its first row. Like Exec it takes SQL as a string, for the
// modules and for a program that has no declaration to make; a handler declares its statement with
// NewQuery.
func (p *Pool) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	rows, err := p.Query(ctx, sql, args...)
	if err != nil {
		return errRow{err}
	}
	return &poolRow{rows: rows}
}

// poolRow reads the first row of rows and closes them, which gives the connection back.
type poolRow struct{ rows pgx.Rows }

func (r *poolRow) Scan(dest ...any) error {
	defer r.rows.Close()
	if !r.rows.Next() {
		if err := r.rows.Err(); err != nil {
			return err
		}
		return pgx.ErrNoRows
	}
	if err := r.rows.Scan(dest...); err != nil {
		return err
	}
	r.rows.Close()
	return r.rows.Err()
}

type errRow struct{ err error }

func (r errRow) Scan(...any) error { return r.err }

// ConnConfig is a copy of the configuration the pool connects with (host, user, the settings of
// Options), for a connection made apart from the pool, such as the one that LISTENs. It carries
// the password: do not log it. It is nil for a Pool whose URL could not be read, and for a nil or zero
// Pool.
func (p *Pool) ConnConfig() *pgx.ConnConfig {
	if p == nil || p.pool == nil {
		return nil
	}
	return p.pool.Config().ConnConfig.Copy()
}
