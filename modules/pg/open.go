package pg

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/migrate"
	"github.com/nevindra/bites/modules/pgmigrate"
)

// Options are the limits of the Pool Open makes, and what it reports of the statements it runs. The zero Options is the safe default: a connect
// timeout, a statement timeout and an idle-in-transaction timeout, so a database that does not
// answer, a statement that runs away and a transaction left open each end. A setting the URL gives
// (statement_timeout=..., connect_timeout=..., pool_max_conns=...) is kept where its Option is
// zero; an Option that is set wins over the URL.
type Options struct {
	// MaxConns is the most connections the pool opens; 0 is pgxpool's default, the larger of 4 and
	// the number of CPUs. A negative value is refused by Open.
	MaxConns int32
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
	pool   *pgxpool.Pool
	err    error // why there is no pool: the URL could not be read
	ready  atomic.Bool
	closed atomic.Bool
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
// Observer in Observers. A Pool that is never given to app.Manage is closed with Close.
func Open(url bites.Secret, o Options) *Pool {
	where := callerWhere()
	if o.MaxConns < 0 {
		panic(fmt.Errorf("%s: pg.Open: Options.MaxConns is %d, which is not a number of connections: leave it 0 for the default (the larger of 4 and the number of CPUs), or give the most the database may serve this app", where, o.MaxConns))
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
		return &Pool{err: fmt.Errorf("pg.Open: the database URL (%s) is not a Postgres connection string: give postgres://user:password@host:5432/database; a user or password that holds @ : / ? # or a space must be percent-encoded (%%40 %%3A %%2F %%3F %%23 %%20), and the port must be a number", where)}
	}
	if o.MaxConns > 0 {
		cfg.MaxConns = o.MaxConns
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
		return &Pool{err: fmt.Errorf("pg.Open: the pool could not be made from the database URL and Options given at %s: %v", where, err)}
	}
	return &Pool{pool: pool}
}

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
// column fills, and a column whose type cannot be read into its field. A table's insert and
// update are prepared too, its fields' types held to its columns', and its columns read from
// pg_attribute: a NOT NULL column with no default that T has no field for (an Insert would fail),
// and a field tagged default whose column has none. A declaration that answers rows must be a
// NewQuery and one that answers none a NewStatement. Each is prepared in a transaction that is
// rolled back. A declaration made after Check ran is usable, and is checked by the next Check; a
// test runs it with pgtest.Check. Check does not hold a Feed to an index (CheckIndexes does, in
// pgtest.Check and before a deploy), so a missing index never stops the app from starting.
func (p *Pool) Check(ctx context.Context) error {
	if p == nil || (p.pool == nil && p.err == nil) {
		return errors.New("pg: the Pool is the zero value: make one with pg.Open")
	}
	if err := p.ping(ctx); err != nil {
		return err
	}
	if err := checkDecls(ctx, p); err != nil {
		return err
	}
	p.ready.Store(!p.closed.Load())
	return nil
}

// Ready is whether the database was reachable and every declaration fitted it when Check ran, and
// the pool has not been closed: what /readyz reads, so no traffic is sent to an app whose
// database was never reached. It reads a flag and does no I/O.
func (p *Pool) Ready() bool { return p != nil && p.ready.Load() }

// Migrate applies the migration sets in order, each version in a transaction of its own under an
// advisory lock, so instances that start together apply it once (see pgmigrate.Run, which it
// runs through the pool): the app calls it with every set the Components of Manage bring, before
// any Check. The pool is the one Migrator of an app: a second is refused by app.Check.
func (p *Pool) Migrate(ctx context.Context, sets ...migrate.Set) error {
	if err := p.ping(ctx); err != nil {
		return err
	}
	return pgmigrate.Run(ctx, p, sets...)
}

// ping is the error of a pool that has no database: the URL Open could not read, or a database
// that does not answer. Migrate runs before Check, so it says what Check says.
func (p *Pool) ping(ctx context.Context) error {
	if p.err != nil {
		return p.err
	}
	if err := p.pool.Ping(ctx); err != nil {
		return fmt.Errorf("pg: cannot reach the database: %w", err)
	}
	return nil
}

// Close closes the connections once the statements running on them have finished, after which
// Ready is false. The app calls it last, once it has drained, so a statement still running at
// shutdown finishes; calling it again is harmless.
func (p *Pool) Close() error {
	p.closed.Store(true)
	p.ready.Store(false)
	if p.pool != nil {
		p.pool.Close()
	}
	return nil
}

// Begin starts a transaction on a connection of the pool.
func (p *Pool) Begin(ctx context.Context) (pgx.Tx, error) {
	if p.err != nil {
		return nil, p.err
	}
	return p.pool.Begin(ctx)
}

// BeginTx starts a transaction with the isolation level and access mode of opts; pg.Tx calls it.
func (p *Pool) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	if p.err != nil {
		return nil, p.err
	}
	return p.pool.BeginTx(ctx, opts)
}

// Exec runs a statement that answers no rows.
func (p *Pool) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if p.err != nil {
		return pgconn.CommandTag{}, p.err
	}
	return p.pool.Exec(ctx, sql, args...)
}

// Query runs a statement and answers its rows.
func (p *Pool) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if p.err != nil {
		return nil, p.err
	}
	return p.pool.Query(ctx, sql, args...)
}

// QueryRow runs a statement and answers its first row.
func (p *Pool) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if p.err != nil {
		return errRow{p.err}
	}
	return p.pool.QueryRow(ctx, sql, args...)
}

type errRow struct{ err error }

func (r errRow) Scan(...any) error { return r.err }

// ConnConfig is a copy of the configuration the pool connects with (host, user, the settings of
// Options), for a connection made apart from the pool, such as the one that LISTENs. It carries
// the password: do not log it. It is nil for a Pool whose URL could not be read.
func (p *Pool) ConnConfig() *pgx.ConnConfig {
	if p.pool == nil {
		return nil
	}
	return p.pool.Config().ConnConfig.Copy()
}
