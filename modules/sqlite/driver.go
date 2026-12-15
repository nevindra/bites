package sqlite

import (
	"context"
	"database/sql/driver"
	"encoding"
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
	return &conn{inner: dc.(innerConn), obs: c.obs, gate: c.gate, readOnly: c.readOnly}, nil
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
	// discarded is set as IsValid answers false, after which database/sql closes the connection,
	// whose turn IsValid gave back already. database/sql calls both under the connection's lock.
	discarded bool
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

func (c *conn) Prepare(query string) (driver.Stmt, error) { return c.inner.Prepare(query) }
func (c *conn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	return c.inner.PrepareContext(ctx, query)
}

// Close gives the writer's turn back for a connection database/sql discards without asking IsValid,
// as it does one that answered driver.ErrBadConn.
func (c *conn) Close() error {
	if !c.discarded {
		defer c.gate.release() // after the close, or a panic of it
	}
	return c.inner.Close()
}

// Begin is driver.Conn's; database/sql calls BeginTx.
func (c *conn) Begin() (driver.Tx, error) { return c.BeginTx(context.Background(), driver.TxOptions{}) }

func (c *conn) Ping(ctx context.Context) error { return c.inner.Ping(ctx) }

func (c *conn) ResetSession(ctx context.Context) error {
	if c.bad.Load() {
		return driver.ErrBadConn
	}
	return c.inner.ResetSession(ctx)
}

// IsValid is what database/sql calls as it hands a connection back to its pool, so it is where the
// writer's turn is given back.
func (c *conn) IsValid() bool {
	c.gate.release()
	ok := !c.bad.Load() && c.inner.IsValid()
	c.discarded = !ok
	return ok
}

// BeginTx begins IMMEDIATE (the DSN's _txlock), so a write transaction waits for the database's
// write lock at BEGIN and never fails halfway with SQLITE_BUSY. A read-only one begins deferred,
// which modernc does for ReadOnly whatever _txlock says, so it never waits for a writer, and it
// runs with PRAGMA query_only, so a write in it is refused; the pragma is turned off when it ends,
// and a connection where that fails is discarded. A reader of the Pool, where a read-only one runs,
// has query_only on for good.
func (c *conn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if !opts.ReadOnly || c.readOnly {
		return c.inner.BeginTx(ctx, opts)
	}
	if _, err := c.inner.ExecContext(ctx, "PRAGMA query_only = 1", nil); err != nil {
		return nil, err
	}
	tx, err := c.inner.BeginTx(ctx, opts)
	if err != nil {
		c.writable()
		return nil, err
	}
	return &readOnlyTx{inner: tx, c: c}, nil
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
	err := t.inner.Commit()
	t.c.writable()
	return err
}

func (t *readOnlyTx) Rollback() error {
	err := t.inner.Rollback()
	t.c.writable()
	return err
}

// describePrefix marks a query that asks for the columns of a statement, not its rows: the conn
// answers it with one row per result column of the statement after the prefix, prepared and never
// run (modernc's ColumnInfo), so Check describes a declaration through a *Pool, a *sql.Conn and a
// *sql.Tx alike, the last seeing the transaction's own tables.
const describePrefix = "\x00bites-sqlite-describe\x00"

func (c *conn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if c.obs == nil || ours(query) {
		return c.inner.ExecContext(ctx, query, args)
	}
	start := time.Now()
	r, err := c.inner.ExecContext(ctx, query, args)
	var n int64
	if err == nil {
		n, _ = r.RowsAffected()
	}
	c.obs(ctx, eventOf(query, len(args), time.Since(start), n, err))
	return r, err
}

func (c *conn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if strings.HasPrefix(query, describePrefix) {
		info, err := c.inner.ColumnInfo(query[len(describePrefix):])
		if err != nil {
			return nil, err
		}
		return &infoRows{info: info}, nil
	}
	if c.obs == nil || ours(query) {
		return c.inner.QueryContext(ctx, query, args)
	}
	start := time.Now()
	rows, err := c.inner.QueryContext(ctx, query, args)
	if err != nil {
		c.obs(ctx, eventOf(query, len(args), time.Since(start), 0, err))
		return nil, err
	}
	return &obsRows{inner: rows.(innerRows), fn: c.obs, ctx: ctx, sql: query, nargs: len(args), start: start}, nil
}

// CheckNamedValue binds what SQLite has no form for, and what modernc would bind in a form that
// neither sorts nor reads back: a time.Time as UTC text to the millisecond (writeTime), a
// bites.Opt as NULL or its value, and a type with a text form that is not a driver.Valuer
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
		return writeTime(x), true, nil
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
		if t := p.Type().Elem(); t == timeType || t.Implements(marshalType) {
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
