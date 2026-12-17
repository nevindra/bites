package pg

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nevindra/bites"
)

// Event is one statement that ran, as an Observer sees it. It never holds the arguments of the
// statement, which may be a password or an email: only how many there were.
type Event struct {
	// Where is the declaration that ran, as every error of it begins: "users.go:12
	// pg.NewQuery[app.User]", or for a table's write "users.go:20 pg.NewTable[app.User](\"users\").Insert".
	// It is empty for a statement not declared with this package (a raw db.Query, whose SQL pg does
	// not hold and Pool.Check does not see).
	Where string
	// Verb is the first word of the SQL in upper case (SELECT, INSERT, UPDATE, DELETE, WITH ...).
	Verb string
	// Duration is how long the statement took from sending it to its last row read or its answer.
	Duration time.Duration
	// Rows is the rows the statement read or changed; 0 when it failed.
	Rows int64
	// Args is how many arguments the call gave.
	Args int
	// Err is what the statement failed with, as the driver gave it (not yet translated by pg).
	// It can quote values of the row (Postgres's detail of a unique violation does), so an
	// Observer that writes it to a log writes what it has chosen to.
	Err error
}

// Observer is told of each statement after it ran, on the goroutine that ran it, with the context
// the statement was given (so bites.Logger(ctx) names the request). It must be quick and safe for
// concurrent use, and must not run statements through the DB it observes.
type Observer func(ctx context.Context, e Event)

// sites maps the SQL a declaration sends to where it was declared: a copy-on-write map read with
// no lock and no allocation by an observed statement, written when a declaration is made.
var sites struct {
	mu sync.Mutex
	m  atomic.Pointer[map[string]string]
}

func noteSite(sql, where string) {
	sites.mu.Lock()
	defer sites.mu.Unlock()
	old := sites.m.Load()
	if old != nil {
		if _, ok := (*old)[sql]; ok {
			return // two declarations of one text: the first is the one named
		}
	}
	next := make(map[string]string, 1+len(*orEmpty(old)))
	for k, v := range *orEmpty(old) {
		next[k] = v
	}
	next[sql] = where
	sites.m.Store(&next)
}

func orEmpty(m *map[string]string) *map[string]string {
	if m == nil {
		return &map[string]string{}
	}
	return m
}

func siteOf(sql string) string {
	if m := sites.m.Load(); m != nil {
		return (*m)[sql]
	}
	return ""
}

// ours reports whether the SQL is one pg or pgx sends for a transaction: the savepoints pg.WithTx
// makes, and BEGIN, COMMIT and ROLLBACK. No Observer is told of them, so the count of statements
// a function ran is the count its code wrote.
func ours(sql string) bool {
	if len(sql) < 5 {
		return false
	}
	switch sql[0] {
	case 'S':
		return strings.HasPrefix(sql, "SAVEPOINT bites_pg_")
	case 'R':
		return strings.HasPrefix(sql, "ROLLBACK TO SAVEPOINT bites_pg_") || strings.HasPrefix(sql, "RELEASE SAVEPOINT bites_pg_") || sql == "ROLLBACK"
	case 'b':
		// pgx's BEGIN and its options, one statement: a user's "begin; delete ..." is told.
		return (sql == "begin" || strings.HasPrefix(sql, "begin ")) && !strings.Contains(sql, ";")
	case 'c':
		return sql == "commit"
	case 'r':
		return sql == "rollback"
	}
	return false
}

func verbOf(sql string) string {
	i, n := 0, len(sql)
	for i < n {
		c := sql[i]
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			i++
			continue
		}
		if c == '-' && i+1 < n && sql[i+1] == '-' {
			i += 2
			for i < n && sql[i] != '\n' {
				i++
			}
			continue
		}
		if c == '/' && i+1 < n && sql[i+1] == '*' {
			depth := 1
			i += 2
			for i < n && depth > 0 {
				if sql[i] == '/' && i+1 < n && sql[i+1] == '*' {
					depth++
					i += 2
				} else if sql[i] == '*' && i+1 < n && sql[i+1] == '/' {
					depth--
					i += 2
				} else {
					i++
				}
			}
			continue
		}
		break
	}
	s := sql[i:]
	end := strings.IndexAny(s, " \t\r\n(;")
	if end < 0 {
		end = len(s)
	}
	if end > 12 {
		end = 12
	}
	return strings.ToUpper(s[:end])
}

func eventOf(sql string, nargs int, d time.Duration, rows int64, err error) Event {
	if err != nil {
		rows = 0
	}
	return Event{Where: siteOf(sql), Verb: verbOf(sql), Duration: d, Rows: rows, Args: nargs, Err: err}
}

// Observe returns a DB that runs every statement on db and tells fn of each after it ran: its
// declaration, duration, row count and error, never its arguments.
//
//	db := pg.Observe(pool, func(ctx context.Context, e pg.Event) { metrics.Observe(e.Where, e.Duration) })
//
// A transaction begun on the result, a pg.WithTx on it and a savepoint in it are observed too, and the
// result is a pgx.Tx exactly when db is one, so pg.WithTx and the row lock check treat it as db. The
// savepoints pg.WithTx makes are not reported. A copy, a batch or a prepared statement made with the
// pgx.Tx the result gives is not observed: declare the statement instead. Observe costs a call of
// the function and, for a query, one allocation for the rows it wraps; a DB that is not wrapped
// costs nothing. It panics, naming the line, for a nil db or fn, since both are a mistake of the
// wiring. The pool Open makes already reports to its Options.Observers and its log, so wrapping
// that pool for the same purpose reports each statement twice.
func Observe(db DB, fn Observer) DB {
	if db == nil || fn == nil {
		panic("pg.Observe: " + callerWhere() + ": give the DB to observe and the function that is told of each statement")
	}
	if tx, ok := db.(pgx.Tx); ok {
		return &obsTx{Tx: tx, fn: fn}
	}
	o := obsDB{DB: db, fn: fn}
	if b, ok := db.(interface {
		BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
	}); ok {
		return &obsPool{obsDB: o, begin: b}
	}
	return &o
}

type obsDB struct {
	DB
	fn Observer
}

func (o *obsDB) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := o.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &obsTx{Tx: tx, fn: o.fn}, nil
}

func (o *obsDB) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return observeExec(ctx, o.fn, o.DB, sql, args)
}

func (o *obsDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return observeQuery(ctx, o.fn, o.DB, sql, args)
}

func (o *obsDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return observeQueryRow(ctx, o.fn, o.DB, sql, args)
}

// obsPool is an observed DB whose database can begin a transaction with options, which pg.WithTx asks
// the DB for.
type obsPool struct {
	obsDB
	begin interface {
		BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
	}
}

func (o *obsPool) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	tx, err := o.begin.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &obsTx{Tx: tx, fn: o.fn}, nil
}

type obsTx struct {
	pgx.Tx
	fn Observer
}

func (o *obsTx) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := o.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &obsTx{Tx: tx, fn: o.fn}, nil
}

func (o *obsTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return observeExec(ctx, o.fn, o.Tx, sql, args)
}

func (o *obsTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return observeQuery(ctx, o.fn, o.Tx, sql, args)
}

func (o *obsTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return observeQueryRow(ctx, o.fn, o.Tx, sql, args)
}

func observeExec(ctx context.Context, fn Observer, db DB, sql string, args []any) (pgconn.CommandTag, error) {
	if ours(sql) {
		return db.Exec(ctx, sql, args...)
	}
	start := time.Now()
	tag, err := db.Exec(ctx, sql, args...)
	fn(ctx, eventOf(sql, len(args), time.Since(start), tag.RowsAffected(), err))
	return tag, err
}

func observeQuery(ctx context.Context, fn Observer, db DB, sql string, args []any) (pgx.Rows, error) {
	if ours(sql) {
		return db.Query(ctx, sql, args...)
	}
	start := time.Now()
	rows, err := db.Query(ctx, sql, args...)
	if err != nil {
		fn(ctx, eventOf(sql, len(args), time.Since(start), 0, err))
		return rows, err
	}
	return &obsRows{Rows: rows, fn: fn, ctx: ctx, sql: sql, nargs: len(args), start: start}, nil
}

func observeQueryRow(ctx context.Context, fn Observer, db DB, sql string, args []any) pgx.Row {
	if ours(sql) {
		return db.QueryRow(ctx, sql, args...)
	}
	start := time.Now()
	return &obsRow{Row: db.QueryRow(ctx, sql, args...), fn: fn, ctx: ctx, sql: sql, nargs: len(args), start: start}
}

// obsRows counts the rows read and tells the Observer when the rows are closed, which is when the
// statement is over for the database.
type obsRows struct {
	pgx.Rows
	fn    Observer
	ctx   context.Context
	sql   string
	nargs int
	start time.Time
	n     int64
	done  bool
}

// Next reports the statement when it answers false, since pgx closes the rows itself then and a
// caller that read them all need not call Close.
func (r *obsRows) Next() bool {
	if r.Rows.Next() {
		r.n++
		return true
	}
	r.report()
	return false
}

func (r *obsRows) Close() {
	r.Rows.Close()
	r.report()
}

func (r *obsRows) report() {
	if r.done {
		return
	}
	r.done = true
	r.fn(r.ctx, eventOf(r.sql, r.nargs, time.Since(r.start), r.n, r.Rows.Err()))
}

type obsRow struct {
	pgx.Row
	fn    Observer
	ctx   context.Context
	sql   string
	nargs int
	start time.Time
}

func (r *obsRow) Scan(dest ...any) error {
	err := r.Row.Scan(dest...)
	n := int64(1)
	if errors.Is(err, pgx.ErrNoRows) {
		n = 0
	}
	r.fn(r.ctx, eventOf(r.sql, r.nargs, time.Since(r.start), n, err))
	return err
}

// tracer is the pgx tracer Open installs on the pool, so every statement of every connection is
// reported, in a transaction or out of one, with no wrapper. The start of a statement is kept in
// the context it returns, in a pooled struct that is not seen by user code.
type tracer struct{ fn Observer }

type traceKey struct{}

type traceStart struct {
	t     time.Time
	sql   string
	nargs int
}

var traceStarts = sync.Pool{New: func() any { return new(traceStart) }}

func (t *tracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	if ours(d.SQL) {
		// An Observer that runs a statement on another observed pool gives it the context of its own,
		// whose traceStart is back in the pool: hide it, so TraceQueryEnd does not read it.
		if ctx.Value(traceKey{}) != nil {
			return context.WithValue(ctx, traceKey{}, nil)
		}
		return ctx
	}
	s := traceStarts.Get().(*traceStart)
	s.t, s.sql, s.nargs = time.Now(), d.SQL, len(d.Args)
	return context.WithValue(ctx, traceKey{}, s)
}

func (t *tracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryEndData) {
	s, ok := ctx.Value(traceKey{}).(*traceStart)
	if !ok {
		return
	}
	e := eventOf(s.sql, s.nargs, time.Since(s.t), d.CommandTag.RowsAffected(), d.Err)
	t.fn(ctx, e)
	*s = traceStart{}
	traceStarts.Put(s)
}

// observeAll is one Observer that tells each of obs in order, nil for none: the one itself when
// there is one, so the pool's default log costs no more than before.
func observeAll(obs []Observer) Observer {
	switch len(obs) {
	case 0:
		return nil
	case 1:
		return obs[0]
	}
	return func(ctx context.Context, e Event) {
		for _, fn := range obs {
			fn(ctx, e)
		}
	}
}

// logObserver is what Open reports to unless SlowQuery is negative and Log nil: a statement at least slow long
// is a Warn line on the logger of the request, and with a logger given, every statement is a Debug
// line on it too. Neither line holds an argument, nor the error's text, which can quote a value:
// only its SQLSTATE.
func logObserver(log *slog.Logger, slow time.Duration) Observer {
	return func(ctx context.Context, e Event) {
		isSlow := slow > 0 && e.Duration >= slow
		l := log
		if !isSlow {
			if log == nil || !log.Enabled(ctx, slog.LevelDebug) {
				return
			}
		} else if l == nil {
			l = bites.Logger(ctx)
		}
		attrs := []any{slog.String("verb", e.Verb), slog.Duration("duration", e.Duration), slog.Int64("rows", e.Rows), slog.Int("args", e.Args)}
		if e.Where != "" {
			attrs = append(attrs, slog.String("where", e.Where))
		} else {
			attrs = append(attrs, slog.String("hint", "this statement is not declared with pg, so Pool.Check does not see it and the log cannot name its line"))
		}
		var pe *pgconn.PgError
		if errors.As(e.Err, &pe) {
			attrs = append(attrs, slog.String("sqlstate", pe.Code))
		} else if e.Err != nil {
			attrs = append(attrs, slog.String("failed", "the statement did not reach an answer"))
		}
		if isSlow {
			l.Warn("pg: slow statement", append(attrs, slog.Duration("threshold", slow))...)
			return
		}
		l.Debug("pg: statement", attrs...)
	}
}
