package sqlite

import (
	"context"
	"database/sql/driver"
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	msqlite "modernc.org/sqlite"
)

// The Pool's connections are modernc's, behind a wrapper of this package's (the way pgx's tracer
// sits under modules/pg): it binds the arguments SQLite has no form for, keeps a read-only
// transaction from writing, tells the Observers of every statement, and describes a statement
// for Check without running it. Every optional interface modernc's connection has is forwarded,
// so database/sql keeps its fast paths (modernc's connector.go lists them).

// connector opens modernc's connections and wraps each.
type connector struct {
	inner    driver.Connector
	obs      Observer   // nil: no Observer
	gate     *writeGate // the writer's; nil for readers
	readOnly bool       // the readers', opened with query_only on
}

func (c *connector) Connect(ctx context.Context) (driver.Conn, error) {
	dc, err := c.inner.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &conn{inner: dc.(innerConn), obs: c.obs, gate: c.gate, readOnly: c.readOnly, turn: c.gate.current()}, nil
}

func (c *connector) Driver() driver.Driver { return c.inner.Driver() }

// errConnector is the connector of a Pool whose path Open refused: every connection is its error.
type errConnector struct{ err error }

func (c errConnector) Connect(context.Context) (driver.Conn, error) { return nil, c.err }
func (c errConnector) Driver() driver.Driver                        { return &msqlite.Driver{} }

// innerConn is what modernc's connection is, as the wrapper uses it.
type innerConn interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ConnPrepareContext
	driver.ExecerContext
	driver.QueryerContext
	driver.Pinger
	driver.SessionResetter
	driver.Validator
	ColumnInfo(query string) ([]msqlite.ColumnInfo, error)
}

// conn is one connection of the Pool.
type conn struct {
	inner    innerConn
	obs      Observer
	gate     *writeGate  // given back when database/sql hands this connection back or closes it
	readOnly bool        // query_only is on for good
	bad      atomic.Bool // a read-only transaction's query_only could not be turned off: discard it
	// turn is the writeGate take currently bound to this connection, or 0 while idle, discarded, or
	// returning driver.ErrBadConn to database/sql's retry loop. database/sql serializes all methods
	// on a connection under its own lock.
	turn uint64
	inTx bool
	// failed is what the last statement to fail in the transaction answered, until rolledBack has
	// asked SQLite whether that failure ended it; dead is the error of everything after it did.
	failed, dead error
	wtx          writerTx // reused across write transactions on this conn (one active tx at a time)
	txr          txRows   // reused by the statements of a transaction that are read one at a time
}

var (
	_ driver.Conn               = (*conn)(nil)
	_ driver.ConnBeginTx        = (*conn)(nil)
	_ driver.ConnPrepareContext = (*conn)(nil)
	_ driver.ExecerContext      = (*conn)(nil)
	_ driver.QueryerContext     = (*conn)(nil)
	_ driver.Pinger             = (*conn)(nil)
	_ driver.SessionResetter    = (*conn)(nil)
	_ driver.Validator          = (*conn)(nil)
	_ driver.NamedValueChecker  = (*conn)(nil)
)

// Unwrap is modernc's connection, which its Limit reaches through a wrapper.
func (c *conn) Unwrap() driver.Conn { return c.inner }

func (c *conn) bindTurn() {
	if c.turn == 0 {
		c.turn = c.gate.current()
	}
}

func (c *conn) releaseTurn() {
	turn := c.turn
	c.turn = 0
	c.gate.done(turn)
}

// retryBad drops this connection's turn when a non-transactional call answers driver.ErrBadConn:
// database/sql closes the connection and retries on a new one in the same call (or returns the
// error to Pool, which calls writeGate.done), so Close must not release the caller's turn early.
func (c *conn) retryBad(err error) {
	if !c.inTx && errors.Is(err, driver.ErrBadConn) {
		c.turn = 0
	}
}

// endTx forgets the transaction that ended.
func (c *conn) endTx() { c.inTx, c.failed, c.dead = false, nil, nil }

// note remembers the failure of a statement in a transaction, which rolledBack looks into.
func (c *conn) note(err error) {
	if c.inTx && c.dead == nil && err != nil && err != io.EOF {
		c.failed = err
	}
}

// rolledBack is the error of a statement or a commit on a transaction SQLite has already rolled
// back, or nil while it is open. SQLite ends the whole transaction, not the statement alone, for a
// write interrupted by its context, a full disk, an I/O error, no memory, RAISE(ROLLBACK) and ON
// CONFLICT ROLLBACK: the connection is then in autocommit, and what ran on it next would be
// committed by itself and survive the Rollback. modernc does not say which it is
// (sqlite3_get_autocommit is not exported), so after a failure a BEGIN asks: SQLite refuses it
// inside a transaction, and one that succeeds is rolled back at once.
func (c *conn) rolledBack() error {
	if c.failed == nil {
		return c.dead
	}
	cause := c.failed
	c.failed = nil
	_, err := c.inner.ExecContext(context.Background(), "BEGIN", nil)
	if err != nil && strings.Contains(err.Error(), "within a transaction") {
		return nil
	}
	if err == nil {
		if _, err := c.inner.ExecContext(context.Background(), "ROLLBACK", nil); err != nil {
			c.bad.Store(true)
		}
	}
	c.dead = &rolledBackError{cause: cause}
	return c.dead
}

// rolledBackError is what rolledBack answers. It matches the context error of a statement that was
// cut short, and nothing else of its cause, which the statement itself answered.
type rolledBackError struct{ cause error }

func (e *rolledBackError) Error() string {
	return fmt.Sprintf("the transaction was rolled back by SQLite when a statement in it failed (%v), so nothing of it is kept and no statement runs in it: return the error and run the whole transaction again", e.cause)
}

func (e *rolledBackError) Is(target error) bool {
	return (target == context.Canceled || target == context.DeadlineExceeded) && errors.Is(e.cause, target)
}

// prepared is a prepared statement of a conn, held to rolledBack as the conn's own are.
type prepared struct {
	innerStmt
	c *conn
}

// innerStmt is what modernc's statement is, as the wrapper forwards it.
type innerStmt interface {
	driver.Stmt
	driver.StmtExecContext
	driver.StmtQueryContext
}

func (p *prepared) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	if err := p.c.rolledBack(); err != nil {
		return nil, err
	}
	r, err := p.innerStmt.ExecContext(ctx, args)
	p.c.note(err)
	return r, err
}

func (p *prepared) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	if err := p.c.rolledBack(); err != nil {
		return nil, err
	}
	rows, err := p.innerStmt.QueryContext(ctx, args)
	if err != nil {
		p.c.note(err)
		return nil, err
	}
	return p.c.noting(rows), nil
}

// noting is rows whose failure is noted, when they are read in a transaction. The conn's own txr
// serves while it is free, so reading a transaction's rows costs no allocation; rows open beside
// those get one of their own.
func (c *conn) noting(rows driver.Rows) driver.Rows {
	if !c.inTx {
		return rows
	}
	r := &c.txr
	if r.innerRows != nil {
		r = &txRows{}
	}
	r.innerRows, r.c = rows.(innerRows), c
	return r
}

type txRows struct {
	innerRows
	c *conn
}

func (r *txRows) Next(dest []driver.Value) error {
	err := r.innerRows.Next(dest)
	r.c.note(err)
	return err
}

// Close is called once: database/sql calls nothing of rows it has closed.
func (r *txRows) Close() error {
	err := r.innerRows.Close()
	r.c.note(err)
	r.innerRows = nil
	return err
}

func (c *conn) Prepare(query string) (driver.Stmt, error) {
	return c.PrepareContext(context.Background(), query)
}

func (c *conn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	c.bindTurn()
	st, err := c.inner.PrepareContext(ctx, query)
	c.retryBad(err)
	if err != nil {
		return nil, err
	}
	return &prepared{innerStmt: st.(innerStmt), c: c}, nil
}

// Close gives the writer's turn back for a connection database/sql discards without asking IsValid,
// as it does an active connection (tx, rows, or Raw) that answered driver.ErrBadConn, while leaving
// the turn intact when closing an idle connection or one failing a retryable call.
func (c *conn) Close() error {
	c.endTx()
	if c.turn != 0 {
		defer c.releaseTurn() // after the close, or a panic of it
	}
	return c.inner.Close()
}

// Begin is driver.Conn's; database/sql calls BeginTx.
func (c *conn) Begin() (driver.Tx, error) { return c.BeginTx(context.Background(), driver.TxOptions{}) }

func (c *conn) Ping(ctx context.Context) error {
	c.bindTurn()
	err := c.inner.Ping(ctx)
	c.retryBad(err)
	return err
}

func (c *conn) ResetSession(ctx context.Context) error {
	if c.bad.Load() {
		c.turn = 0
		return driver.ErrBadConn
	}
	err := c.inner.ResetSession(ctx)
	if errors.Is(err, driver.ErrBadConn) {
		c.turn = 0
		return err
	}
	c.turn = c.gate.current()
	return err
}

// IsValid is what database/sql calls as it hands a connection back to its pool, so it is where the
// writer's turn is given back.
func (c *conn) IsValid() bool {
	c.endTx()
	c.releaseTurn()
	return !c.bad.Load() && c.inner.IsValid()
}

// BeginTx begins IMMEDIATE (the DSN's _txlock), so a write transaction waits for the database's
// write lock at BEGIN and never fails halfway with SQLITE_BUSY. A read-only one begins deferred,
// which modernc does for ReadOnly whatever _txlock says, so it never waits for a writer, and it
// runs with PRAGMA query_only, so a write in it is refused; the pragma is turned off when it ends,
// and a connection where that fails is discarded. A reader of the Pool, where a read-only one runs,
// has query_only on for good.
func (c *conn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	c.bindTurn()
	if !opts.ReadOnly || c.readOnly {
		tx, err := c.inner.BeginTx(ctx, opts)
		if err != nil {
			c.retryBad(err)
			return nil, err
		}
		c.inTx = true
		c.wtx.inner = tx
		c.wtx.c = c
		return &c.wtx, nil
	}
	if _, err := c.inner.ExecContext(ctx, "PRAGMA query_only = 1", nil); err != nil {
		c.retryBad(err)
		return nil, err
	}
	tx, err := c.inner.BeginTx(ctx, opts)
	if err != nil {
		c.writable()
		c.retryBad(err)
		return nil, err
	}
	c.inTx = true
	return &readOnlyTx{inner: tx, c: c}, nil
}

type writerTx struct {
	inner driver.Tx
	c     *conn
}

func (t *writerTx) Commit() error   { return t.c.commit(t.inner) }
func (t *writerTx) Rollback() error { return t.c.rollback(t.inner) }

// commit commits tx, unless SQLite has already rolled it back, which the error says.
func (c *conn) commit(tx driver.Tx) error {
	dead := c.rolledBack()
	c.endTx()
	if dead != nil {
		tx.Rollback() // there is none to end, and database/sql's is over either way
		return dead
	}
	return tx.Commit()
}

// rollback rolls tx back, which is done already when SQLite ended it.
func (c *conn) rollback(tx driver.Tx) error {
	dead := c.rolledBack()
	c.endTx()
	if dead != nil {
		tx.Rollback()
		return nil
	}
	return tx.Rollback()
}

// setForeignKeys turns this connection's foreign_keys on or off and reads it back, since SQLite
// ignores the pragma inside a transaction without a word. It and checkForeignKeys are Migrate's,
// and no Observer is told of them.
func (c *conn) setForeignKeys(ctx context.Context, on bool) error {
	q, want := "PRAGMA foreign_keys = OFF", int64(0)
	if on {
		q, want = "PRAGMA foreign_keys = ON", 1
	}
	if _, err := c.inner.ExecContext(ctx, q, nil); err != nil {
		return err
	}
	rows, err := c.inner.QueryContext(ctx, "PRAGMA foreign_keys", nil)
	if err != nil {
		return err
	}
	defer rows.Close()
	got := []driver.Value{nil}
	if err := rows.Next(got); err != nil {
		return err
	}
	if got[0] != want {
		return fmt.Errorf("sqlite: %s left foreign_keys at %v, as it does inside a transaction", q, got[0])
	}
	return nil
}

// namedDangling is how many rows the refusal of checkForeignKeys names.
const namedDangling = 10

// checkForeignKeys is PRAGMA foreign_key_check over the whole database: nil when every row refers
// to a row that exists, else an error naming the rows.
func (c *conn) checkForeignKeys(ctx context.Context) error {
	rows, err := c.inner.QueryContext(ctx, "PRAGMA foreign_key_check", nil)
	if err != nil {
		return fmt.Errorf("PRAGMA foreign_key_check: %w", err)
	}
	defer rows.Close()
	var named []string
	n := 0
	row := make([]driver.Value, 4) // the table, its rowid, the table referred to, the key's number
	for {
		err := rows.Next(row)
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("PRAGMA foreign_key_check: %w", err)
		}
		if n++; n > namedDangling {
			continue
		}
		which := fmt.Sprintf("rowid %v", row[1])
		if row[1] == nil {
			which = "(a row of a WITHOUT ROWID table)"
		}
		named = append(named, fmt.Sprintf("table %q %s refers to no row of %q", row[0], which, row[2]))
	}
	if n == 0 {
		return nil
	}
	list := strings.Join(named, "; ")
	if n > namedDangling {
		list += fmt.Sprintf("; and %d more", n-namedDangling)
	}
	what := "rows refer"
	if n == 1 {
		what = "row refers"
	}
	return fmt.Errorf("PRAGMA foreign_key_check: %d %s to a row that does not exist: %s. Delete or repair them in this version (foreign keys are off while it runs, so no ON DELETE or ON UPDATE fires; a row that was dangling before this version counts too)", n, what, list)
}

// writable turns query_only off again, or marks the connection to be discarded.
func (c *conn) writable() {
	if _, err := c.inner.ExecContext(context.Background(), "PRAGMA query_only = 0", nil); err != nil {
		c.bad.Store(true)
	}
}

type readOnlyTx struct {
	inner driver.Tx
	c     *conn
}

func (t *readOnlyTx) Commit() error {
	err := t.c.commit(t.inner)
	t.c.writable()
	return err
}

func (t *readOnlyTx) Rollback() error {
	err := t.c.rollback(t.inner)
	t.c.writable()
	return err
}

// describePrefix marks a query that asks for the columns of a statement, not its rows: the conn
// answers it with one row per result column of the statement after the prefix, prepared and never
// run (modernc's ColumnInfo), so Check describes a declaration through a *Pool, a *sql.Conn and a
// *sql.Tx alike, the last seeing the transaction's own tables.
const describePrefix = "\x00bites-sqlite-describe\x00"

func (c *conn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.bindTurn()
	if c.obs == nil || ours(query) {
		return c.exec(ctx, query, args)
	}
	start := time.Now()
	r, err := c.exec(ctx, query, args)
	var n int64
	if err == nil {
		n, _ = r.RowsAffected()
	}
	c.obs(ctx, eventOf(query, len(args), time.Since(start), n, err))
	return r, err
}

// exec is modernc's, on a transaction that is still open.
func (c *conn) exec(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if err := c.rolledBack(); err != nil {
		return nil, err
	}
	r, err := c.inner.ExecContext(ctx, query, args)
	c.retryBad(err)
	c.note(err)
	return r, err
}

// query is exec for a statement that answers rows.
func (c *conn) query(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if err := c.rolledBack(); err != nil {
		return nil, err
	}
	rows, err := c.inner.QueryContext(ctx, query, args)
	c.retryBad(err)
	c.note(err)
	return rows, err
}

func (c *conn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.bindTurn()
	if strings.HasPrefix(query, describePrefix) {
		info, err := c.inner.ColumnInfo(query[len(describePrefix):])
		if err != nil {
			c.retryBad(err)
			return nil, err
		}
		return &infoRows{info: info}, nil
	}
	if c.obs == nil || ours(query) {
		rows, err := c.query(ctx, query, args)
		if err != nil {
			return nil, err
		}
		return c.noting(rows), nil
	}
	start := time.Now()
	rows, err := c.query(ctx, query, args)
	if err != nil {
		c.obs(ctx, eventOf(query, len(args), time.Since(start), 0, err))
		return nil, err
	}
	return &obsRows{inner: c.noting(rows).(innerRows), fn: c.obs, ctx: ctx, sql: query, nargs: len(args), start: start}, nil
}

// CheckNamedValue binds what SQLite has no form for, and what modernc would bind in a form that
// neither sorts nor reads back: a time.Time as UTC text to the millisecond (writeTime), a
// json.RawMessage as text, a bites.Opt as NULL or its value, and a type with a text form that is not a driver.Valuer
// (uuid.UUID, bites.Date) as its text. Everything else goes to database/sql's own conversion.
func (c *conn) CheckNamedValue(nv *driver.NamedValue) error {
	v, ok, err := bindValue(nv.Value)
	if err != nil {
		return err
	}
	if !ok {
		return driver.ErrSkip
	}
	nv.Value = v
	return nil
}

// bindValue is the value an argument binds as, with ok true, or ok false when database/sql's own
// conversion applies. A time.Time is checked first, since it is also a TextMarshaler, then a
// driver.Valuer (bites.ULID), which says its own form.
func bindValue(a any) (v any, ok bool, err error) {
	switch x := a.(type) {
	case nil, int64, int, float64, bool, []byte, string:
		return nil, false, nil
	case time.Time:
		// A year of more or fewer than four digits would be stored in a text that neither sorts
		// with the others nor reads back.
		if y := x.UTC().Year(); y < 0 || y > 9999 {
			return nil, false, fmt.Errorf("the time %s is outside the years 0000 to 9999 a stored time holds: give a time up to 9999-12-31T23:59:59.999Z, or a bites.Opt that is absent for none", x.UTC().Format(time.RFC3339))
		}
		return writeTime(x), true, nil
	case json.RawMessage: // as TEXT, which SQLite's JSON functions read and a STRICT TEXT column takes
		if x == nil {
			return nil, true, nil
		}
		return string(x), true, nil
	case driver.Valuer:
		return nil, false, nil
	}
	if t := reflect.TypeOf(a); t.Kind() == reflect.Struct && optType(t) {
		inner := optArg(reflect.ValueOf(a))
		if inner == nil {
			return nil, true, nil
		}
		if v, ok, err := bindValue(inner); ok || err != nil {
			return v, ok, err
		}
		v, err := driver.DefaultParameterConverter.ConvertValue(inner)
		return v, true, err
	}
	if p := reflect.ValueOf(a); p.Kind() == reflect.Pointer {
		if p.IsNil() {
			return nil, true, nil // MarshalText of a value receiver would panic on it
		}
		// A *time.Time is stored as a time.Time is, not in its text form.
		if t := p.Type().Elem(); t == timeType || t == bytesType || t == rawType || t.Implements(marshalType) {
			if t == bytesType {
				return p.Elem().Interface(), true, nil
			}
			return bindValue(p.Elem().Interface())
		}
	}
	if m, ok := a.(encoding.TextMarshaler); ok {
		b, err := m.MarshalText()
		return string(b), true, err
	}
	return nil, false, nil
}

// optType reports whether t is a bites.Opt, once per type.
func optType(t reflect.Type) bool {
	if is, ok := optTypes.Load(t); ok {
		return is.(bool)
	}
	is := isOpt(t)
	optTypes.Store(t, is)
	return is
}

var optTypes sync.Map // reflect.Type -> bool

// innerRows is what modernc's rows are, as the wrapper forwards them.
type innerRows interface {
	driver.Rows
	driver.RowsColumnTypeDatabaseTypeName
	driver.RowsColumnTypeLength
	driver.RowsColumnTypeNullable
	driver.RowsColumnTypePrecisionScale
	driver.RowsColumnTypeScanType
}

// obsRows counts the rows read and tells the Observer when the rows are closed, which is when the
// statement is over for the database.
type obsRows struct {
	inner innerRows
	fn    Observer
	ctx   context.Context
	sql   string
	nargs int
	start time.Time
	n     int64
	err   error
	done  bool
}

func (r *obsRows) Columns() []string { return r.inner.Columns() }

func (r *obsRows) Next(dest []driver.Value) error {
	err := r.inner.Next(dest)
	switch {
	case err == nil:
		r.n++
	case err != io.EOF:
		r.err = err
	}
	return err
}

func (r *obsRows) Close() error {
	err := r.inner.Close()
	if !r.done {
		r.done = true
		if r.err == nil {
			r.err = err // an autocommit statement's RETURNING rows report a constraint or busy here
		}
		r.fn(r.ctx, eventOf(r.sql, r.nargs, time.Since(r.start), r.n, r.err))
	}
	return err
}

func (r *obsRows) ColumnTypeDatabaseTypeName(i int) string {
	return r.inner.ColumnTypeDatabaseTypeName(i)
}
func (r *obsRows) ColumnTypeLength(i int) (int64, bool)  { return r.inner.ColumnTypeLength(i) }
func (r *obsRows) ColumnTypeNullable(i int) (bool, bool) { return r.inner.ColumnTypeNullable(i) }
func (r *obsRows) ColumnTypePrecisionScale(i int) (int64, int64, bool) {
	return r.inner.ColumnTypePrecisionScale(i)
}
func (r *obsRows) ColumnTypeScanType(i int) reflect.Type { return r.inner.ColumnTypeScanType(i) }

// infoRows is the answer to a describe: per result column, its name, declared type, table and
// the table's column it comes from (both empty for an expression).
type infoRows struct {
	info []msqlite.ColumnInfo
	i    int
}

func (r *infoRows) Columns() []string { return []string{"name", "decltype", "table", "origin"} }
func (r *infoRows) Close() error      { return nil }
func (r *infoRows) Next(dest []driver.Value) error {
	if r.i >= len(r.info) {
		return io.EOF
	}
	c := r.info[r.i]
	r.i++
	dest[0], dest[1], dest[2], dest[3] = c.Name, c.DeclType, c.TableName, c.OriginName
	return nil
}
