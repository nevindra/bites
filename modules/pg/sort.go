package pg

import (
	"context"
	"fmt"
	"strings"

	"github.com/nevindra/bites"
)

// sorts is what a SortedFeed and a SortedPage share: the allow-list of columns, as the values a
// client sends (name, -name) and the Order each one means.
type sorts[S ~string] struct {
	where  string
	values []S
	orders map[S]Order
}

// newSorts builds the allow-list: for each column its value, ascending, and its value with a
// minus sign, descending, each ordered by the column and then by unique, which breaks ties.
func newSorts[S ~string, T any](where, unique string, columns []string) *sorts[S] {
	if len(columns) == 0 {
		panic(fmt.Errorf("%s: no column may be sorted by: list the columns of %s a client may order by, for example pg.NewSortedFeed[%s, Sort](sql, \"id\", \"name\", \"created_at\")", where, typeName[T](), typeName[T]()))
	}
	rt := rowTypeFor[T](where)
	if rt.scalar {
		panic(fmt.Errorf("%s: %s is one value, not a row: a sorted list is read into a struct whose fields include the columns", where, rt.t))
	}
	s := &sorts[S]{where: where, orders: map[S]Order{}}
	for _, c := range append([]string{unique}, columns...) {
		if c == "" {
			panic(fmt.Errorf("%s: the unique column is empty: name a column of %s that is unique among the rows (an id), which ends every order so rows that tie on the sorted column are neither skipped nor repeated between pages", where, rt.t))
		}
		if strings.HasPrefix(c, "-") {
			panic(fmt.Errorf("%s: the column %q begins with a minus sign, which a client sends for descending: list the column's name without it", where, c))
		}
		if _, ok := rt.byCol[c]; !ok {
			panic(fmt.Errorf("%s: the column %q is not a column of %s: list the columns the query selects, since the order is applied to its rows", where, c, rt.t))
		}
	}
	for _, c := range columns {
		asc, desc := Asc(c, unique), Desc(c, unique)
		if c == unique {
			asc, desc = Asc(c), Desc(c)
		}
		if _, dup := s.orders[S(c)]; dup {
			panic(fmt.Errorf("%s: the column %q is listed twice: list each column once", where, c))
		}
		s.orders[S(c)], s.orders[S("-"+c)] = asc, desc
		s.values = append(s.values, S(c), S("-"+c))
	}
	return s
}

// order is the Order of a value, or the 400 that a Fetch answers for one the allow-list lacks.
func (s *sorts[S]) order(v S, named string) (Order, error) {
	if v == "" {
		return Order{}, fmt.Errorf("pg: %s: the sort is empty: give the Query section's Sort a default with Defaults (map[string]string{\"Sort\": %q}), so a request that sends none is sorted by a value the list allows", named, string(s.values[0]))
	}
	o, ok := s.orders[v]
	if !ok {
		return Order{}, fmt.Errorf("pg: %s: the sort %q is not in the allow-list (%s): make the Sort type's Values method return the declaration's Values(), so the request is refused as query.sort before it gets here: %w", named, string(v), joinValues(s.values), bites.BadRequest("the sort is not one this list allows"))
	}
	return o, nil
}

func joinValues[S ~string](vs []S) string {
	p := make([]string, len(vs))
	for i, v := range vs {
		p[i] = string(v)
	}
	return strings.Join(p, ", ")
}

// SortedFeed is a Feed whose order the client chooses among the columns the declaration allows.
// Make one with NewSortedFeed at package level; its zero value is not usable.
type SortedFeed[T any, S ~string] struct {
	s     *sorts[S]
	feeds map[S]*Feed[T]
}

// NewSortedFeed declares a query read in pages after a cursor, ordered by a column a client names
// from a list the declaration holds, at package level so pg.Check prepares it before the first
// request:
//
//	type UserSort string
//
//	func (UserSort) Values() []UserSort { return usersList.Values() } // the enum the core decodes
//
//	var usersList = pg.NewSortedFeed[User, UserSort](`SELECT id, name, created_at FROM users WHERE org_id = $1`,
//		"id", "name", "created_at")
//
//	type ListQuery struct {
//		Sort  UserSort           // ?sort=name ascending, ?sort=-created_at descending
//		After bites.Opt[pg.Cursor]
//		Limit pg.Limit
//	}
//
//	func (ListQuery) Defaults() map[string]string { return map[string]string{"Sort": "-created_at", "Limit": "50"} }
//
// unique is a column that is unique among the rows (an id): every order ends with it, so rows that
// tie on the sorted column are neither skipped nor repeated between pages, and the last column of
// a Feed's order must be so. columns are the columns of T a client may order by, each as its own
// name (ascending) and its name with a minus sign (descending); a client's value is one of them
// or a 400 naming the Query section's field with the values allowed, because S has the Values
// method of an enum (a named string type, whose Values returns the declaration's). Each value is
// a Feed of its own, declared and checked as NewFeed's, so an index per sort serves it. A cursor
// belongs to the sort that made it: one sent with another sort is a 400 from Fetch. NewSortedFeed
// panics, naming the line, for what NewFeed panics for, no column, an empty unique, a column T has
// no field for, a column listed twice and a column that begins with a minus sign.
func NewSortedFeed[T any, S ~string](sql string, unique string, columns ...string) *SortedFeed[T, S] {
	where := callerWhere() + " pg.NewSortedFeed[" + typeName[T]() + ", " + typeName[S]() + "]"
	f := &SortedFeed[T, S]{s: newSorts[S, T](where, unique, columns), feeds: map[S]*Feed[T]{}}
	for _, v := range f.s.values {
		f.feeds[v] = newFeed[T](where+" sort "+string(v), sql, f.s.orders[v])
	}
	return f
}

// Values are the sorts the declaration allows, each column ascending then descending, in the
// order the columns were given: what the Sort type's Values method returns. The slice is a copy.
func (f *SortedFeed[T, S]) Values() []S { return append([]S(nil), f.s.values...) }

// Fetch is Feed.Fetch of the sort: the page after after (absent: the first page) of at most limit
// rows in the order sort names. A sort the list does not allow, and an empty one, are errors that
// say what to change.
func (f *SortedFeed[T, S]) Fetch(ctx context.Context, db DB, sort S, after bites.Opt[Cursor], limit Limit, args ...any) (Items[T], error) {
	if _, err := f.s.order(sort, f.s.where); err != nil {
		return Items[T]{}, err
	}
	return f.feeds[sort].Fetch(ctx, db, after, limit, args...)
}

// SortedPage is a Page whose order the client chooses among the columns the declaration allows.
// Make one with NewSortedPage at package level; its zero value is not usable.
type SortedPage[T any, S ~string] struct {
	s     *sorts[S]
	pages map[S]*Page[T]
}

// NewSortedPage declares a query read in pages by offset with its total, ordered by a column a
// client names from a list the declaration holds, at package level so pg.Check prepares it before
// the first request. Everything is as NewSortedFeed's: unique, columns, the values (name and
// -name), the Sort type with its Values method and its default in Defaults, a Page of its own for
// each value, and the panics.
func NewSortedPage[T any, S ~string](sql string, unique string, columns ...string) *SortedPage[T, S] {
	where := callerWhere() + " pg.NewSortedPage[" + typeName[T]() + ", " + typeName[S]() + "]"
	p := &SortedPage[T, S]{s: newSorts[S, T](where, unique, columns), pages: map[S]*Page[T]{}}
	for _, v := range p.s.values {
		p.pages[v] = newPage[T](where+" sort "+string(v), sql, p.s.orders[v])
	}
	return p
}

// Values are the sorts the declaration allows (see SortedFeed.Values).
func (p *SortedPage[T, S]) Values() []S { return append([]S(nil), p.s.values...) }

// Fetch is Page.Fetch of the sort: the page of at most limit rows after offset rows in the order
// sort names, and the total. A sort the list does not allow, and an empty one, are errors that
// say what to change.
func (p *SortedPage[T, S]) Fetch(ctx context.Context, db DB, sort S, offset Offset, limit Limit, args ...any) (Counted[T], error) {
	if _, err := p.s.order(sort, p.s.where); err != nil {
		return Counted[T]{Offset: offset}, err
	}
	return p.pages[sort].Fetch(ctx, db, offset, limit, args...)
}
