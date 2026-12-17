package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nevindra/bites"
	msqlite "modernc.org/sqlite"
)

// Event is one statement that ran, as an Observer sees it. It never holds the arguments of the
// statement, which may be a password or an email: only how many there were.
type Event struct {
	// Where is the declaration that ran, as every error of it begins: "users.go:12
	// sqlite.NewQuery[app.User]", or for a table's write "users.go:20
	// sqlite.NewTable[app.User](\"users\").Insert". It is empty for a statement not declared with
	// this package (a raw db.QueryContext, whose SQL sqlite does not hold and Pool.Check does not
	// see).
	Where string
	// Verb is the first word of the SQL in upper case (SELECT, INSERT, UPDATE, DELETE, WITH ...).
	Verb string
	// Duration is how long the statement took: for the Pool's Observers, from sending it to its
	// last row read or its answer; for Observe, until database/sql returned the rows, which is
	// before they are read.
	Duration time.Duration
	// Rows is the rows the statement read or changed; 0 when it failed. A query seen through
	// Observe is -1, since database/sql's *sql.Rows cannot be wrapped to count them: the Pool's
	// Options.Observers count them.
	Rows int64
	// Args is how many arguments the call gave.
	Args int
	// Err is what the statement failed with, as the driver gave it (not yet translated by sqlite).
	// It can quote values of the row, so an Observer that writes it to a log writes what it has
	// chosen to.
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

// savepointPrefix begins the name of every savepoint sqlite.WithTx makes.
const savepointPrefix = "bites_sqlite_"

// ours reports whether the SQL is one this package sends for a transaction: the savepoints
// sqlite.WithTx makes. No Observer is told of them, so the count of statements a function ran is the
// count its code wrote. BEGIN, COMMIT and ROLLBACK are run by the driver itself and never reach
// an Observer.
func ours(sql string) bool {
	if len(sql) < 9 {
		return false
	}
	switch sql[0] {
	case 'S':
		return strings.HasPrefix(sql, "SAVEPOINT "+savepointPrefix)
	case 'R':
		return strings.HasPrefix(sql, "ROLLBACK TO SAVEPOINT "+savepointPrefix) || strings.HasPrefix(sql, "RELEASE SAVEPOINT "+savepointPrefix)
	case 0:
		return strings.HasPrefix(sql, describePrefix)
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
			if end := strings.Index(sql[i+2:], "*/"); end >= 0 {
				i += 2 + end + 2
			} else {
				i = n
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
//	db := sqlite.Observe(pool, func(ctx context.Context, e sqlite.Event) { metrics.Observe(e.Where, e.Duration) })
//
// A transaction sqlite.WithTx begins on the result, and a savepoint in it, are observed too, and
// the result is a Tx exactly when db is one, so sqlite.WithTx makes a savepoint in it. The
// savepoints sqlite.WithTx makes are not reported. database/sql's *sql.Rows is a struct, not an
// interface, so a query seen here is reported when database/sql returns its rows, with Rows -1;
// the Pool's Options.Observers see each statement at the driver and count its rows. It panics,
// naming the line, for a nil db or fn, since both are a mistake of the wiring. The pool Open
// makes already reports to its Options.Observers and its log, so wrapping that pool for the same
// purpose reports each statement twice.
func Observe(db DB, fn Observer) DB {
	if db == nil || fn == nil {
		panic("sqlite.Observe: " + callerWhere() + ": give the DB to observe and the function that is told of each statement")
	}
	if tx, ok := db.(Tx); ok {
		return &observedTx{observed{DB: tx, fn: fn}}
	}
	return &observed{DB: db, fn: fn}
}

// observedTx is an observed Tx, which keeps its Commit and Rollback.
type observedTx struct{ observed }

func (o *observedTx) Commit() error   { return o.DB.(Tx).Commit() }
func (o *observedTx) Rollback() error { return o.DB.(Tx).Rollback() }

// observedOf is the wrapper Observe made of db, and whether db is one.
func observedOf(db DB) (*observed, bool) {
	switch v := db.(type) {
	case *observed:
		return v, true
	case *observedTx:
		return &v.observed, true
	}
	return nil, false
}

// observed is a DB that tells fn of each statement.
type observed struct {
	DB
	fn Observer
}

func (o *observed) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if ours(query) {
		return o.DB.ExecContext(ctx, query, args...)
	}
	start := time.Now()
	r, err := o.DB.ExecContext(ctx, query, args...)
	var n int64
	if err == nil {
		n, _ = r.RowsAffected()
	}
	o.fn(ctx, eventOf(query, len(args), time.Since(start), n, err))
	return r, err
}

func (o *observed) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if ours(query) {
		return o.DB.QueryContext(ctx, query, args...)
	}
	start := time.Now()
	rows, err := o.DB.QueryContext(ctx, query, args...)
	o.fn(ctx, eventOf(query, len(args), time.Since(start), -1, err))
	return rows, err
}

func (o *observed) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if ours(query) {
		return o.DB.QueryRowContext(ctx, query, args...)
	}
	start := time.Now()
	row := o.DB.QueryRowContext(ctx, query, args...)
	o.fn(ctx, eventOf(query, len(args), time.Since(start), -1, row.Err()))
	return row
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

// logObserver is what Open reports to unless SlowQuery is negative and Log nil: a statement at
// least slow long is a Warn line on the logger of the request, and with a logger given, every
// statement is a Debug line on it too. Neither line holds an argument, nor the error's text, which
// can quote a value: only SQLite's result code.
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
			attrs = append(attrs, slog.String("hint", "this statement is not declared with sqlite, so Pool.Check does not see it and the log cannot name its line"))
		}
		var se *msqlite.Error
		if errors.As(e.Err, &se) {
			attrs = append(attrs, slog.String("code", strconv.Itoa(se.Code())))
		} else if e.Err != nil {
			attrs = append(attrs, slog.String("failed", "the statement did not reach an answer"))
		}
		if isSlow {
			l.Warn("sqlite: slow statement", append(attrs, slog.Duration("threshold", slow))...)
			return
		}
		l.Debug("sqlite: statement", attrs...)
	}
}
