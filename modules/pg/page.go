package pg

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"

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
			panic(fmt.Errorf("%s: the order's column %q is %s, which may be NULL, and a row with NULL there would never be paged past: order by NOT NULL columns", where, c, f.goName))
		}
		idx[i] = j
	}
	return idx
}

// Cursor is where the next page of a Feed starts, as opaque text a client sends back in a query
// parameter: Items.Next of one answer is the After of the next request. It holds the values of
// the order's columns in the last row, readable by anyone who decodes it, and is not signed: a
// changed cursor can only start the list somewhere else the query already allows. A cursor is 1 to
// 1024 characters of the base64url alphabet; the field that holds one states it, so text that is
// not a cursor is a 400 naming the parameter:
//
//	After bites.Opt[pg.Cursor] `query:"after" validate:"min=1,max=1024" pattern:"^[A-Za-z0-9_-]+$"`
//
// A cursor of another list or with values of the wrong type is a 400 from Fetch. The zero Cursor
// is not a cursor.
type Cursor string

// Limit is how many rows a page holds, from 1 to 200, the bound a client cannot raise. The field
// that holds one states the bound, so a value outside it is a 400 naming the parameter, and the
// default it wants with a default tag (ADR 0041), so the API document states both:
//
//	Limit pg.Limit `query:"limit" validate:"min=1,max=200" default:"50"`
//
// Fetch refuses a limit outside 1 to 200 with an error.
type Limit int

// Offset is how many rows a Page skips, from 0 to 10000: a deeper offset makes Postgres read and
// throw away every row before it, a cost a client would control. A list deeper than that is a
// Feed. The field that holds one states the bound (Offset pg.Offset `query:"offset" validate:"min=0,max=10000"`);
// Fetch refuses an offset outside it with an error.
type Offset int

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
// pg.Check prepares it before the first request:
//
//	var ordersOf = pg.NewFeed[Order](`SELECT id, total, created_at FROM orders WHERE user_id = $1`,
//		pg.Desc("created_at", "id"))
//
// The SQL is the query without ORDER BY or LIMIT: pg wraps it as a subquery,
// SELECT * FROM (sql) AS q WHERE (q.created_at, q.id) < ($2, $3) ORDER BY q.created_at DESC,
// q.id DESC LIMIT $4, which Postgres flattens, so an index on (user_id, created_at, id) serves it.
// NewFeed panics, naming the line, for what NewQuery panics for, an order with no column, an
// order column T has no field for, and one whose field may be NULL.
func NewFeed[T any](sql string, order Order) *Feed[T] {
	return newFeed[T]("pg.NewFeed["+typeName[T]()+"]", sql, order)
}

// newFeed is NewFeed under the kind a declaration is named by, so the feeds of a SortedFeed say
// which sort they are.
func newFeed[T any](kind, sql string, order Order) *Feed[T] {
	f := &Feed[T]{decl: newDecl(kind, sql), order: order}
	f.rt = rowTypeFor[T](f.where)
	f.cols = order.check(f.where, f.rt)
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
	return []stmt{{sql: f.first, rt: f.rt}, {sql: f.after, rt: f.rt}}
}

// Fetch reads the page after after (absent: the first page) of at most limit rows. The arguments
// fill the declaration's own $1, $2 ... as for Query.All. A cursor that is not one this Feed gave
// is a 400.
func (f *Feed[T]) Fetch(ctx context.Context, db DB, after bites.Opt[Cursor], limit Limit, args ...any) (FeedPage[T], error) {
	var out FeedPage[T]
	if err := f.before(db, len(args)); err != nil {
		return out, err
	}
	if limit < 1 || limit > 200 {
		return out, fmt.Errorf("pg: %s: the limit %d is outside 1 to 200: pass the pg.Limit the query field decoded", f.named(), limit)
	}
	send := pgArgs(args)
	sql := f.first
	if c, ok := after.Get(); ok {
		vals, err := f.decode(c)
		if err != nil {
			return out, fmt.Errorf("pg: %s: %v: %w", f.named(), err, bites.BadRequest("the cursor is not one this list gave: send the next cursor of an answer of this list, or none to start from the first page"))
		}
		send = append(send[:len(send):len(send)], vals...)
		sql = f.after
	}
	send = append(send[:len(send):len(send)], int64(limit)+1)
	items, err := readAll[T](ctx, db, &f.decl, f.rt, &f.plans, sql, send, 0, nil)
	if err != nil {
		return out, err
	}
	if len(items) > int(limit) {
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
	for _, i := range f.cols {
		vals = append(vals, row.FieldByIndex(f.rt.fields[i].index).Interface())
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
		if err := json.Unmarshal(parts[1+i], v.Interface()); err != nil {
			return nil, fmt.Errorf("the cursor's value for %q is not a %s", f.order.cols[i], f.rt.fields[fi].typ)
		}
		vals[i] = v.Elem().Interface()
	}
	return vals, nil
}

// OffsetPage is a page of a Page: the rows, how many rows the query has in all, and where the page
// starts.
type OffsetPage[T any] struct {
	// Items are the rows of the page, in the Page's order; empty, never nil, when there are none.
	Items []T
	// Total is how many rows the query answers in all, counted in the same statement as the page.
	Total int64
	// Offset is how many rows come before the page.
	Offset Offset
}

// Page is a declared query read a page at a time by offset, with the total in the same statement
// (count(*) OVER ()), for a list a person pages through by number. Make one with NewPage at package
// level. A list read to its end or deeper than Offset allows is a Feed.
type Page[T any] struct {
	decl
	rt      *rowType
	count   string // the SQL of the total alone, for an offset past the last row
	paged   string
	plans   planCache
	countRT *rowType
	cplans  planCache
}

// NewPage declares a query read in pages by offset with its total, ordered by order, at package
// level so pg.Check prepares it before the first request:
//
//	var usersByName = pg.NewPage[User](`SELECT id, name FROM users WHERE org_id = $1`, pg.Asc("name", "id"))
//
// The SQL is the query without ORDER BY, LIMIT or OFFSET: pg wraps it as
// SELECT q.*, count(*) OVER () FROM (sql) AS q ORDER BY ... LIMIT ... OFFSET .... NewPage panics as
// NewFeed does.
func NewPage[T any](sql string, order Order) *Page[T] {
	return newPage[T]("pg.NewPage["+typeName[T]()+"]", sql, order)
}

// newPage is NewPage under the kind a declaration is named by (see newFeed).
func newPage[T any](kind, sql string, order Order) *Page[T] {
	p := &Page[T]{decl: newDecl(kind, sql)}
	p.rt = rowTypeFor[T](p.where)
	order.check(p.where, p.rt)
	n := p.facts.params
	p.paged = "SELECT q.*, count(*) OVER () AS bites_total FROM (\n" + trimSQL(sql) + "\n) AS q ORDER BY " + order.by() + " LIMIT $" + strconv.Itoa(n+1) + " OFFSET $" + strconv.Itoa(n+2)
	p.count = "SELECT count(*) FROM (\n" + trimSQL(sql) + "\n) AS q"
	p.countRT, _ = rowTypeOf(reflect.TypeFor[int64]())
	register(p)
	return p
}

func (p *Page[T]) declaredAt() string { return p.where }
func (p *Page[T]) statements() []stmt {
	return []stmt{{sql: p.paged, rt: p.rt, extra: 1}, {sql: p.count, rt: p.countRT}}
}

// Fetch reads the page of at most limit rows after offset rows, and the total. The arguments fill
// the declaration's own $1, $2 ... as for Query.All. An offset past the last row is an empty page
// with the total, read by a second statement.
func (p *Page[T]) Fetch(ctx context.Context, db DB, offset Offset, limit Limit, args ...any) (OffsetPage[T], error) {
	out := OffsetPage[T]{Offset: offset}
	if err := p.before(db, len(args)); err != nil {
		return out, err
	}
	if limit < 1 || limit > 200 || offset < 0 || offset > 10000 {
		return out, fmt.Errorf("pg: %s: the limit %d or the offset %d is outside its range (1 to 200, 0 to 10000): pass the pg.Limit and pg.Offset the query fields decoded", p.named(), limit, offset)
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
