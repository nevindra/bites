package sqlite

import (
	"context"
	"fmt"
	"strings"

	"github.com/nevindra/bites"
)

// SortBy says which columns a client may sort a list by, and which column ends every order. It is
// what a SortSpec returns:
//
//	type UserSort struct{}
//
//	func (UserSort) SortBy() sqlite.SortBy {
//		return sqlite.SortBy{Unique: "id", Columns: []string{"name", "created_at"}}
//	}
type SortBy struct {
	// Unique is a column that is unique among the rows (an id). Every order ends with it, so rows
	// that tie on the sorted column are neither skipped nor repeated between pages. Required.
	Unique string
	// Columns are the columns of T a client may order by, each as its own name (ascending) and its
	// name with a minus sign (descending). At least one; the Unique column may be one of them.
	Columns []string
}

// SortSpec is a type that states what a client may sort a list by. Its SortBy method is called on
// the zero value of the type, so it holds no state: a struct{} type with the one method.
type SortSpec interface {
	// SortBy returns the same answer every time.
	SortBy() SortBy
}

// Sort is the sort a client chose for a list declared with NewSortedFeed or NewSortedPage of the
// spec P: one of the spec's columns, "name" for ascending or "-name" for descending. Make it the
// type of an Input's Sort query field; it is an enum whose Values are the spec's, so the core
// answers a value the spec does not list as a 400 naming query.sort with the values allowed, and
// the API document lists them. Its zero value is the empty sort, which Fetch refuses: give the
// field a default tag, as `query:"sort" default:"-created_at"`.
type Sort[P SortSpec] string

// Values are the sorts P allows, each column ascending then descending, in the order the columns
// are listed: what the core reads as the enum of a Sort field. The slice is new on each call.
func (Sort[P]) Values() []Sort[P] {
	var spec P
	return sortValues[Sort[P]](spec.SortBy().Columns)
}

func sortValues[S ~string](columns []string) []S {
	var vs []S
	for _, c := range columns {
		vs = append(vs, S(c), S("-"+c))
	}
	return vs
}

// sorts is what a SortedFeed and a SortedPage share: the allow-list of columns, as the values a
// client sends (name, -name) and the Order each one means.
type sorts[S ~string] struct {
	where  string
	values []S
	orders map[S]Order
}

// newSorts builds the allow-list: for each column its value, ascending, and its value with a
// minus sign, descending, each ordered by the column and then by unique, which breaks ties.
func newSorts[S ~string, T any](where string, by SortBy) *sorts[S] {
	unique, columns := by.Unique, by.Columns
	if len(columns) == 0 {
		panic(fmt.Errorf("%s: no column may be sorted by: list the columns of %s a client may order by in SortBy.Columns, for example sqlite.SortBy{Unique: \"id\", Columns: []string{\"name\", \"created_at\"}}", where, typeName[T]()))
	}
	rt := rowTypeFor[T](where)
	if rt.scalar {
		panic(fmt.Errorf("%s: %s is one value, not a row: a sorted list is read into a struct whose fields include the columns", where, rt.t))
	}
	s := &sorts[S]{where: where, orders: map[S]Order{}}
	for _, c := range append([]string{unique}, columns...) {
		if c == "" {
			panic(fmt.Errorf("%s: a column of SortBy is empty (SortBy.Unique is the likeliest): name a column of %s that is unique among the rows (an id), which ends every order so rows that tie on the sorted column are neither skipped nor repeated between pages", where, rt.t))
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
		return Order{}, fmt.Errorf("sqlite: %s: the sort is empty: give the Sort field a default tag (`query:\"sort\" default:\"%s\"`), so a request that sends none is sorted by a value the list allows", named, string(s.values[0]))
	}
	o, ok := s.orders[v]
	if !ok {
		return Order{}, fmt.Errorf("sqlite: %s: the sort %q is not in the allow-list (%s): the Sort field must be a sqlite.Sort of the declaration's spec, so the request is refused as query.sort before it gets here, and a string converted by hand must be one of them: %w", named, string(v), joinValues(s.values), bites.BadRequest("the sort is not one this list allows"))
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

// SortedFeed is a Feed whose order the client chooses among the columns the spec allows. Make one
// with NewSortedFeed at package level; its zero value is not usable.
type SortedFeed[T any, P SortSpec] struct {
	s     *sorts[Sort[P]]
	feeds map[Sort[P]]*Feed[T]
}

// NewSortedFeed declares a query read in pages after a cursor, ordered by a column a client names
// from the list the spec P holds, at package level so Pool.Check prepares it before the first
// request:
//
//	type UserSort struct{}
//
//	func (UserSort) SortBy() sqlite.SortBy {
//		return sqlite.SortBy{Unique: "id", Columns: []string{"name", "created_at"}}
//	}
//
//	var usersList = sqlite.NewSortedFeed[User, UserSort](`SELECT id, name, created_at FROM users WHERE org_id = $1`)
//
//	type ListUsers struct {
//		Sort sqlite.Sort[UserSort] `query:"sort" default:"-created_at"` // ?sort=name ascending, ?sort=-created_at descending
//		sqlite.FeedQuery           // ?after=<cursor>&limit=50
//	}
//
// P.SortBy().Unique is a column that is unique among the rows (an id): every order ends with it,
// so rows that tie on the sorted column are neither skipped nor repeated between pages, and the
// last column of a Feed's order must be so. P.SortBy().Columns are the columns of T a client may
// order by, each as its own name (ascending) and its name with a minus sign (descending); a
// client's value is one of them or a 400 naming the query field with the values
// allowed, because sqlite.Sort[P] is an enum whose values are the spec's, the one source of the
// document and the SQL. Each value is a Feed of its own, declared and checked as NewFeed's, so an
// index per sort serves it. A cursor belongs to the sort that made it: one sent with another sort
// is a 400 from Fetch. NewSortedFeed panics, naming the line, for what NewFeed panics for, no
// column, an empty Unique, a column T has no field for, a column listed twice and a column that
// begins with a minus sign. The option sqlite.On binds every sort to a database other than the
// default (see Database).
func NewSortedFeed[T any, P SortSpec](sql string, opts ...DeclOption) *SortedFeed[T, P] {
	kind := "sqlite.NewSortedFeed[" + typeName[T]() + ", " + typeName[P]() + "]"
	db := databaseOpt(kind, opts)
	var spec P
	f := &SortedFeed[T, P]{s: newSorts[Sort[P], T](callerWhere()+" "+kind, spec.SortBy()), feeds: map[Sort[P]]*Feed[T]{}}
	for _, v := range f.s.values {
		// newDecl puts the file and line before the kind, so the kind is given without them.
		f.feeds[v] = newFeed[T](kind+" sort "+string(v), sql, f.s.orders[v], db)
	}
	return f
}

// Fetch is Feed.Fetch of the sort: the page q asks for, in the order sort names. A sort the spec does not list, and an empty one, are errors that
// say what to change.
func (f *SortedFeed[T, P]) Fetch(ctx context.Context, db DB, sort Sort[P], q FeedQuery, args ...any) (FeedPage[T], error) {
	if _, err := f.s.order(sort, f.s.where); err != nil {
		return FeedPage[T]{}, err
	}
	return f.feeds[sort].Fetch(ctx, db, q, args...)
}

// SortedPage is a Page whose order the client chooses among the columns the spec allows. Make one
// with NewSortedPage at package level; its zero value is not usable.
type SortedPage[T any, P SortSpec] struct {
	s     *sorts[Sort[P]]
	pages map[Sort[P]]*Page[T]
}

// NewSortedPage declares a query read in pages by offset with its total, ordered by a column a
// client names from the list the spec P holds, at package level so Pool.Check prepares it before
// the first request. Everything is as NewSortedFeed's: the spec, its Unique and Columns, the
// values (name and -name), the sqlite.Sort field with its default tag, a Page of its own for
// each value, and the panics.
func NewSortedPage[T any, P SortSpec](sql string, opts ...DeclOption) *SortedPage[T, P] {
	kind := "sqlite.NewSortedPage[" + typeName[T]() + ", " + typeName[P]() + "]"
	db := databaseOpt(kind, opts)
	var spec P
	p := &SortedPage[T, P]{s: newSorts[Sort[P], T](callerWhere()+" "+kind, spec.SortBy()), pages: map[Sort[P]]*Page[T]{}}
	for _, v := range p.s.values {
		p.pages[v] = newPage[T](kind+" sort "+string(v), sql, p.s.orders[v], db)
	}
	return p
}

// Fetch is Page.Fetch of the sort: the page q asks for, in the order sort names, and the total. A sort the spec does not list, and an empty one, are errors that say
// what to change.
func (p *SortedPage[T, P]) Fetch(ctx context.Context, db DB, sort Sort[P], q PageQuery, args ...any) (OffsetPage[T], error) {
	if _, err := p.s.order(sort, p.s.where); err != nil {
		return OffsetPage[T]{Offset: q.Offset}, err
	}
	return p.pages[sort].Fetch(ctx, db, q, args...)
}
