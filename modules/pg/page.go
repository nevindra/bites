package pg

import (
	"context"
	"crypto/sha256"
	"database/sql/driver"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nevindra/bites"
)

// Order is the order of a Feed or a Page: columns of T, all ascending or all descending. Make one
// with Asc or Desc; the zero Order has no column and is refused.
type Order struct {
	desc bool
	cols []string
}

// Asc orders by the columns, ascending, the first deciding. The last column must be unique among
// the rows (an id), or rows that tie on every column can be skipped or repeated between pages.
func Asc(columns ...string) Order { return Order{cols: columns} }

// Desc orders by the columns, descending, the first deciding: Desc("created_at", "id") is newest
// first. The last column must be unique among the rows (an id), as for Asc.
func Desc(columns ...string) Order { return Order{desc: true, cols: columns} }

func (o Order) by() string {
	dir := " ASC"
	if o.desc {
		dir = " DESC"
	}
	parts := make([]string, len(o.cols))
	for i, c := range o.cols {
		parts[i] = "q." + quote(c) + dir
	}
	return strings.Join(parts, ", ")
}

// check refuses an order that cannot page T, naming where it was declared.
func (o Order) check(where string, rt *rowType) []int {
	if len(o.cols) == 0 {
		panic(fmt.Errorf("%s: the order has no column: give pg.Desc(\"created_at\", \"id\") or pg.Asc(\"id\"), ending with a column unique among the rows", where))
	}
	if rt.scalar {
		panic(fmt.Errorf("%s: %s is one value, not a row: a page is read into a struct whose fields include the order's columns", where, rt.t))
	}
	idx := make([]int, len(o.cols))
	for i, c := range o.cols {
		j, ok := rt.byCol[c]
		if !ok {
			panic(fmt.Errorf("%s: the order's column %q is not a column of %s: order by columns the query selects, since the next page starts after the last row's values", where, c, rt.t))
		}
		f := rt.fields[j]
		if f.opt || f.typ.Kind() == reflect.Pointer {
			panic(fmt.Errorf("%s: the order's column %q is %s, which may be NULL, and a row with NULL there would never be paged past: declare %s as its plain type, not a bites.Opt or a pointer, and make the column NOT NULL in a migration, add %s IS NOT NULL to the WHERE, or select coalesce(%s, <value>) AS %s", where, c, f.goName, f.goName, c, c, c))
		}
		idx[i] = j
	}
	return idx
}

// refuseTail panics for SQL with an ORDER BY, a LIMIT, an OFFSET or a FETCH of its own: what is
// declared wraps the SQL in a query that orders and limits the rows, which drops the inner order in
// silence, and an inner limit cuts the list short.
func refuseTail(where string, facts sqlFacts, what string) {
	if facts.tail == "" {
		return
	}
	panic(fmt.Errorf("%s: the SQL has its own %s, and a %s orders and limits the rows itself: leave it out, and give the order as pg.Asc or pg.Desc; to list only some rows of another order, put that part in a subquery, SELECT * FROM (SELECT ... ORDER BY ... LIMIT 100) AS t", where, facts.tail, what))
}

// Cursor is where the next page of a Feed starts, as opaque text a client sends back in a query
// parameter: Items.Next of one answer is the After of the next request. It holds the values of
// the order's columns in the last row, readable by anyone who decodes it, and is not signed: a
// changed cursor can only start the list somewhere else the query already allows. A cursor is 1 to
// 1024 characters of the base64url alphabet; FeedQuery.After states it, so text outside that is a
// 400 naming query.after. A cursor inside the alphabet that is not one this list gave (cut,
// changed, another list's, with values of the wrong type) is the same 400 naming query.after, from
// Fetch. The zero Cursor is not a cursor.
type Cursor string

// maxLimit is the most rows one page holds, the bound a client cannot raise, and maxOffset the
// deepest offset a Page skips: a deeper offset makes Postgres read and throw away every row
// before it, a cost a client would control. FeedQuery and PageQuery state both as tags, so a
// request outside them is a 400 naming the query parameter, and Fetch refuses a hand-built value
// outside them with an error.
const (
	maxLimit  = 100
	maxOffset = 10000
)

// FeedQuery is the paging of a list read after a cursor, as the query parameters a client sends:
// embed it in the Input of the route, or use it as the Input, and give it to Feed.Fetch:
//
//	type ListOrders struct {
//		UserID int64 `path:"user_id"`
//		pg.FeedQuery        // ?after=<cursor>&limit=50
//	}
//
//	page, err := ordersOf.Fetch(ctx, h.db, in.FeedQuery, in.UserID)
//
// The rules are its tags, so a limit outside 1 to 100 and text that is not a cursor are a 400
// naming query.limit or query.after, and the API document states the bounds and the default of 50.
// Its zero value is not a request: Fetch refuses a Limit outside 1 to 100.
type FeedQuery struct {
	// After is the Cursor of the page before this one, the Next of its answer; absent for the first
	// page.
	After bites.Opt[Cursor] `query:"after" validate:"min=1,max=1024" pattern:"^[A-Za-z0-9_-]+$"`
	// Limit is how many rows the page holds, 1 to 100; a request that sends none gets 50.
	Limit int `query:"limit" default:"50" validate:"min=1,max=100"`
}

// PageQuery is the paging of a list read by offset, as the query parameters a client sends: embed
// it in the Input of the route, or use it as the Input, and give it to Page.Fetch:
//
//	type ListUsers struct {
//		pg.PageQuery // ?offset=100&limit=50
//	}
//
//	page, err := usersByName.Fetch(ctx, h.db, in.PageQuery, orgID)
//
// The rules are its tags, so an offset outside 0 to 10000 and a limit outside 1 to 100 are a 400
// naming query.offset or query.limit. A list deeper than the offset allows is a Feed. Its zero
// value is not a request: Fetch refuses a Limit outside 1 to 100.
type PageQuery struct {
	// Offset is how many rows come before the page, 0 to 10000; a request that sends none gets 0.
	Offset int `query:"offset" default:"0" validate:"min=0,max=10000"`
	// Limit is how many rows the page holds, 1 to 100; a request that sends none gets 50.
	Limit int `query:"limit" default:"50" validate:"min=1,max=100"`
}

// FeedPage is a page of a Feed: the rows, and the cursor of the next page, absent on the last.
type FeedPage[T any] struct {
	// Items are the rows of the page, in the Feed's order; empty, never nil, when there are none.
	Items []T
	// Next is the cursor the next page starts after; absent when this page is the last.
	Next bites.Opt[Cursor]
}

// Feed is a declared query read a page at a time in keyset order: each page starts after the last
// row of the one before, so a page deep in the list costs what the first does and a row inserted
// meanwhile is neither skipped nor shown twice. Make one with NewFeed at package level.
type Feed[T any] struct {
	decl
	rt    *rowType
	order Order
	cols  []int // the fields of the order's columns
	tag   string
	first string // the SQL of the first page
	after string // the SQL of a page after a cursor
	plans planCache
}

// NewFeed declares a query read in pages after a cursor, ordered by order, at package level so
// Pool.Check prepares it before the first request:
//
//	var ordersOf = pg.NewFeed[Order](`SELECT id, total, created_at FROM orders WHERE user_id = $1`,
//		pg.Desc("created_at", "id"))
//
// The SQL is the query without ORDER BY or LIMIT: pg wraps it as a subquery,
// SELECT * FROM (sql) AS q WHERE (q.created_at, q.id) < ($2, $3) ORDER BY q.created_at DESC,
// q.id DESC LIMIT $4, which Postgres flattens, so an index on (user_id, created_at, id) serves it.
// NewFeed panics, naming the line, for what NewQuery panics for, an order with no column, an
// order column T has no field for, and one whose field may be NULL. Pool.Check refuses an order
// column that the table allows to be NULL, unless the SQL holds "column IS NOT NULL"; an order by
// an expression that may be NULL, unless it holds coalesce(, count( or exists(, or the SQL holds
// "name IS NOT NULL"; and a float8 or numeric column read into a float field that cannot hold
// every value of it. The option pg.On binds it to a database other than the default (see
// Database).
func NewFeed[T any](sql string, order Order, opts ...DeclOption) *Feed[T] {
	kind := "pg.NewFeed[" + typeName[T]() + "]"
	return newFeed[T](kind, sql, order, databaseOpt(kind, opts))
}

// newFeed is NewFeed under the kind a declaration is named by, so the feeds of a SortedFeed say
// which sort they are.
func newFeed[T any](kind, sql string, order Order, db *Database) *Feed[T] {
	f := &Feed[T]{decl: newDecl(kind, sql, db), order: order}
	f.rt = rowTypeFor[T](f.where)
	f.cols = order.check(f.where, f.rt)
	refuseTail(f.where, f.facts, "Feed")
	inner := "SELECT * FROM (\n" + trimSQL(sql) + "\n) AS q"
	n := f.facts.params
	keys := make([]string, len(order.cols))
	ph := make([]string, len(order.cols))
	for i, c := range order.cols {
		keys[i] = "q." + quote(c)
		ph[i] = "$" + strconv.Itoa(n+1+i)
	}
	cmp := " > "
	if order.desc {
		cmp = " < "
	}
	f.first = inner + " ORDER BY " + order.by() + " LIMIT $" + strconv.Itoa(n+1)
	f.after = inner + " WHERE (" + strings.Join(keys, ", ") + ")" + cmp + "(" + strings.Join(ph, ", ") + ") ORDER BY " + order.by() + " LIMIT $" + strconv.Itoa(n+1+len(order.cols))
	sum := sha256.Sum256([]byte(f.after))
	f.tag = hex.EncodeToString(sum[:4])
	register(f)
	return f
}

func (f *Feed[T]) declaredAt() string { return f.where }
func (f *Feed[T]) statements() []stmt {
	return []stmt{{sql: f.first, rt: f.rt, order: f.order.cols, orderSQL: f.sql}, {sql: f.after, rt: f.rt}}
}

// Fetch reads the page q asks for: the rows after q.After (absent: the first page), at most
// q.Limit of them. The arguments fill the declaration's own $1, $2 ... as for Query.All. A cursor
// that is not one this Feed gave is a 400; a Limit outside 1 to 100 is an error that says to give
// the FeedQuery the request decoded.
func (f *Feed[T]) Fetch(ctx context.Context, db DB, q FeedQuery, args ...any) (FeedPage[T], error) {
	var out FeedPage[T]
	if err := f.before(db, len(args)); err != nil {
		return out, err
	}
	limit := q.Limit
	if limit < 1 || limit > maxLimit {
		return out, fmt.Errorf("pg: %s: the limit %d is outside 1 to %d: pass the pg.FeedQuery the request decoded, whose default is 50, not a FeedQuery{} built by hand", f.named(), limit, maxLimit)
	}
	send := pgArgs(args)
	sql := f.first
	if c, ok := q.After.Get(); ok {
		vals, err := f.decode(c)
		if err != nil {
			return out, fmt.Errorf("pg: %s: %v: %w", f.named(), err, bites.InvalidAt("query.after", "is not a cursor this list gave (%s): send the next cursor of an answer of this list unchanged, or none to start from the first page", err))
		}
		send = append(send[:len(send):len(send)], vals...)
		sql = f.after
	}
	send = append(send[:len(send):len(send)], int64(limit)+1)
	items, err := readAll[T](ctx, db, &f.decl, f.rt, &f.plans, sql, send, 0, nil)
	if err != nil {
		// Only the first page has no cursor, so there a value refused is the arguments'.
		if f.badCursorValue(err) && q.After.IsSet() {
			return out, fmt.Errorf("pg: %s: %w: %w", f.named(), bites.InvalidAt("query.after", "is not a cursor this list gave (a value in it is not one its column takes): send the next cursor of an answer of this list unchanged, or none to start from the first page"), err)
		}
		return out, err
	}
	if len(items) > limit {
		items = items[:limit]
		c, err := f.encode(items[len(items)-1])
		if err != nil {
			return out, err
		}
		out.Next = bites.Some(c)
	}
	out.Items = items
	return out, nil
}

func (f *Feed[T]) encode(last T) (Cursor, error) {
	row := reflect.ValueOf(&last).Elem()
	vals := make([]any, 0, 1+len(f.cols))
	vals = append(vals, f.tag)
	for n, i := range f.cols {
		v := row.FieldByIndex(f.rt.fields[i].index).Interface()
		if isNull(v) {
			return "", fmt.Errorf("pg: %s: the order's column %q is NULL in the last row of the page, and no cursor can start after a NULL: order by NOT NULL columns, or select coalesce(...) in the SQL", f.named(), f.order.cols[n])
		}
		vals = append(vals, v)
	}
	b, err := json.Marshal(vals)
	if err != nil {
		return "", fmt.Errorf("pg: %s: the order's values of the last row cannot be written into a cursor: %w", f.named(), err)
	}
	return Cursor(base64.RawURLEncoding.EncodeToString(b)), nil
}

func (f *Feed[T]) decode(c Cursor) ([]any, error) {
	b, err := base64.RawURLEncoding.DecodeString(string(c))
	if err != nil {
		return nil, fmt.Errorf("the cursor is not base64url")
	}
	var parts []json.RawMessage
	if err := json.Unmarshal(b, &parts); err != nil || len(parts) != 1+len(f.cols) {
		return nil, fmt.Errorf("the cursor does not hold %d values", len(f.cols))
	}
	var tag string
	if json.Unmarshal(parts[0], &tag) != nil || tag != f.tag {
		return nil, fmt.Errorf("the cursor was made by another list")
	}
	vals := make([]any, len(f.cols))
	for i, fi := range f.cols {
		v := reflect.New(f.rt.fields[fi].typ)
		// encoding/json reads null into any type and says nothing, leaving the zero value.
		if err := json.Unmarshal(parts[1+i], v.Interface()); err != nil || string(parts[1+i]) == "null" || isNull(v.Elem().Interface()) {
			return nil, fmt.Errorf("the cursor's value for %q is not a %s", f.order.cols[i], f.rt.fields[fi].typ)
		}
		// Postgres takes no NUL byte in text.
		if e := v.Elem(); e.Kind() == reflect.String && strings.IndexByte(e.String(), 0) >= 0 {
			return nil, fmt.Errorf("the cursor's value for %q holds a NUL byte", f.order.cols[i])
		}
		vals[i] = v.Elem().Interface()
	}
	return vals, nil
}

// isNull reports whether v is bound as NULL: a nil slice, or a driver.Valuer with no value (an
// invalid pgtype or sql.Null type).
func isNull(v any) bool {
	if r := reflect.ValueOf(v); r.Kind() == reflect.Slice {
		return r.IsNil()
	}
	if vr, ok := v.(driver.Valuer); ok {
		x, err := vr.Value()
		return err == nil && x == nil
	}
	return false
}

var bindParam = regexp.MustCompile(`\$(\d+)`)

// badCursorValue reports whether err is Postgres or pgx refusing one of the cursor's values as it
// was bound: a data exception (class 22) in the context of one of the cursor's parameters, or a
// value pgx cannot encode for one. The cursor's parameters follow the declaration's own.
func (f *Feed[T]) badCursorValue(err error) bool {
	first, last := f.facts.params+1, f.facts.params+len(f.cols)
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		m := bindParam.FindStringSubmatch(pe.Where)
		if m == nil || !strings.HasPrefix(pe.Code, "22") {
			return false
		}
		n, _ := strconv.Atoi(m[1])
		return n >= first && n <= last
	}
	_, after, ok := strings.Cut(err.Error(), "failed to encode args[")
	if !ok {
		return false
	}
	digits, _, _ := strings.Cut(after, "]")
	n, aerr := strconv.Atoi(digits) // counts from 0
	return aerr == nil && n+1 >= first && n+1 <= last
}

// OffsetPage is a page of a Page: the rows, how many rows the query has in all, and where the page
// starts.
type OffsetPage[T any] struct {
	// Items are the rows of the page, in the Page's order; empty, never nil, when there are none.
	Items []T
	// Total is how many rows the query answers in all, counted in the same statement as the page.
	Total int64
	// Offset is how many rows come before the page.
	Offset int
}

// Page is a declared query read a page at a time by offset, with the total in the same statement
// (count(*) OVER ()), for a list a person pages through by number. Make one with NewPage at package
// level. A list read to its end or deeper than Offset allows is a Feed.
type Page[T any] struct {
	decl
	sorted  []string // the order's columns
	rt      *rowType
	count   string // the SQL of the total alone, for an offset past the last row
	paged   string
	plans   planCache
	countRT *rowType
	cplans  planCache
}

// NewPage declares a query read in pages by offset with its total, ordered by order, at package
// level so Pool.Check prepares it before the first request:
//
//	var usersByName = pg.NewPage[User](`SELECT id, name FROM users WHERE org_id = $1`, pg.Asc("name", "id"))
//
// The SQL is the query without ORDER BY, LIMIT or OFFSET: pg wraps it as
// SELECT q.*, count(*) OVER () FROM (sql) AS q ORDER BY ... LIMIT ... OFFSET .... NewPage panics as
// NewFeed does, and the option pg.On binds it to a database other than the default (see Database).
func NewPage[T any](sql string, order Order, opts ...DeclOption) *Page[T] {
	kind := "pg.NewPage[" + typeName[T]() + "]"
	return newPage[T](kind, sql, order, databaseOpt(kind, opts))
}

// newPage is NewPage under the kind a declaration is named by (see newFeed).
func newPage[T any](kind, sql string, order Order, db *Database) *Page[T] {
	p := &Page[T]{decl: newDecl(kind, sql, db), sorted: order.cols}
	p.rt = rowTypeFor[T](p.where)
	order.check(p.where, p.rt)
	refuseTail(p.where, p.facts, "Page")
	n := p.facts.params
	p.paged = "SELECT q.*, count(*) OVER () AS bites_total FROM (\n" + trimSQL(sql) + "\n) AS q ORDER BY " + order.by() + " LIMIT $" + strconv.Itoa(n+1) + " OFFSET $" + strconv.Itoa(n+2)
	p.count = "SELECT count(*) FROM (\n" + trimSQL(sql) + "\n) AS q"
	p.countRT, _ = rowTypeOf(reflect.TypeFor[int64]())
	register(p)
	return p
}

func (p *Page[T]) declaredAt() string { return p.where }
func (p *Page[T]) statements() []stmt {
	return []stmt{{sql: p.paged, rt: p.rt, extra: 1, sorted: p.sorted}, {sql: p.count, rt: p.countRT}}
}

// Fetch reads the page q asks for: at most q.Limit rows after q.Offset rows, and the total. The
// arguments fill the declaration's own $1, $2 ... as for Query.All. An offset past the last row
// is an empty page with the total, read by a second statement. A Limit outside 1 to 100 or an
// Offset outside 0 to 10000 is an error that says to give the PageQuery the request decoded.
func (p *Page[T]) Fetch(ctx context.Context, db DB, q PageQuery, args ...any) (OffsetPage[T], error) {
	offset, limit := q.Offset, q.Limit
	out := OffsetPage[T]{Offset: offset}
	if err := p.before(db, len(args)); err != nil {
		return out, err
	}
	if limit < 1 || limit > maxLimit || offset < 0 || offset > maxOffset {
		return out, fmt.Errorf("pg: %s: the limit %d or the offset %d is outside its range (1 to %d, 0 to %d): pass the pg.PageQuery the request decoded, whose default is limit 50 and offset 0, not a PageQuery{} built by hand", p.named(), limit, offset, maxLimit, maxOffset)
	}
	send := append(pgArgs(args)[:len(args):len(args)], int64(limit), int64(offset))
	items, err := readAll[T](ctx, db, &p.decl, p.rt, &p.plans, p.paged, send, 1, &out.Total)
	if err != nil {
		return out, err
	}
	out.Items = items
	if len(items) == 0 && offset > 0 {
		totals, err := readAll[int64](ctx, db, &p.decl, p.countRT, &p.cplans, p.count, pgArgs(args), 0, nil)
		if err != nil {
			return out, err
		}
		if len(totals) == 1 {
			out.Total = totals[0]
		}
	}
	return out, nil
}

// trimSQL drops the spaces and semicolons that end a statement, so it can be wrapped.
func trimSQL(sql string) string { return strings.TrimRight(sql, " \t\r\n;") }
