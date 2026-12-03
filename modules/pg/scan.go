package pg

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// scanPlan is how the columns of one result fill a T: for each column, the field it fills. It is
// built from the first result a declaration reads and kept, and a later result is checked against
// its column names, so a plan is built again only when the statement answers other columns.
type scanPlan struct {
	names []string // the columns, as the result named them
	field []int    // field[i] is the index in rowType.fields column i fills; -1 for a scalar
	extra int      // trailing columns read apart (Page's total): 0 or 1
}

// planCache holds the last plan of one declaration.
type planCache struct {
	p atomic.Pointer[scanPlan]
}

// noPlanCache is set by a test to measure what the cache saves.
var noPlanCache bool

func (c *planCache) get(rt *rowType, fds []pgconn.FieldDescription, extra int, where string) (*scanPlan, error) {
	if p := c.p.Load(); p != nil && !noPlanCache && sameNames(p.names, fds) {
		return p, nil
	}
	p, err := buildPlan(rt, fds, extra, where)
	if err != nil {
		return nil, err
	}
	c.p.Store(p)
	return p, nil
}

func sameNames(names []string, fds []pgconn.FieldDescription) bool {
	if len(names) != len(fds) {
		return false
	}
	for i := range fds {
		if names[i] != fds[i].Name {
			return false
		}
	}
	return true
}

// buildPlan matches the columns of a result with the fields of T. A column T has no field for, a
// field no column fills, and a column named twice are each an error naming them.
func buildPlan(rt *rowType, fds []pgconn.FieldDescription, extra int, where string) (*scanPlan, error) {
	p := &scanPlan{names: make([]string, len(fds)), extra: extra}
	for i := range fds {
		p.names[i] = fds[i].Name
	}
	cols := p.names[:len(p.names)-extra]
	if rt.scalar {
		if len(cols) != 1 {
			return nil, fmt.Errorf("pg: %s answers %d columns (%s) and reads them into %s, which holds one: select one column, or declare it with a struct whose fields are the columns", where, len(cols), strings.Join(cols, ", "), rt.t)
		}
		p.field = []int{-1}
		return p, nil
	}
	if msg := matchColumns(rt, cols); msg != "" {
		return nil, fmt.Errorf("pg: %s %s", where, msg)
	}
	p.field = make([]int, len(cols))
	for i, c := range cols {
		p.field[i] = rt.byCol[c]
	}
	return p, nil
}

// matchColumns says what does not fit between the columns a statement answers and the fields of a
// row struct; "" when every column has its field and every field its column.
func matchColumns(rt *rowType, cols []string) string {
	var problems []string
	seen := make(map[string]bool, len(cols))
	for _, c := range cols {
		if seen[c] {
			problems = append(problems, fmt.Sprintf("answers the column %q twice: give one of them another name with AS", c))
			continue
		}
		seen[c] = true
		if _, ok := rt.byCol[c]; !ok {
			problems = append(problems, fmt.Sprintf("answers the column %q, which %s has no field for: add a field (its name in snake_case is the column, or tag it db:%q), or leave the column out of the select list", c, rt.t, c))
		}
	}
	for _, f := range rt.fields {
		if !seen[f.column] {
			problems = append(problems, fmt.Sprintf("answers no column %q for %s: select it, give the field db:\"-\" when no query fills it, or rename it with a db tag", f.column, f.goName))
		}
	}
	return strings.Join(problems, "; ")
}

// scanner fills Ts from rows with one plan, reusing its argument slice and Opt scratch values.
type scanner struct {
	rt      *rowType
	p       *scanPlan
	dests   []any
	scratch []reflect.Value // per column: a **E for an Opt field, else invalid
	total   int64           // the trailing count of a Page, when p.extra is 1
	where   string
}

func newScanner(rt *rowType, p *scanPlan, where string) *scanner {
	s := &scanner{rt: rt, p: p, dests: make([]any, len(p.names)), where: where}
	for i, fi := range p.field {
		if fi >= 0 && rt.fields[fi].opt {
			if s.scratch == nil {
				s.scratch = make([]reflect.Value, len(p.field))
			}
			s.scratch[i] = reflect.New(reflect.PointerTo(rt.fields[fi].optElem))
		}
	}
	if p.extra == 1 {
		s.dests[len(s.dests)-1] = &s.total
	}
	return s
}

// scan reads the current row into *dst.
func (s *scanner) scan(rows pgx.Rows, dst any) error {
	row := reflect.ValueOf(dst).Elem()
	for i, fi := range s.p.field {
		if fi < 0 {
			s.dests[i] = dst
			continue
		}
		var sc reflect.Value
		if s.scratch != nil {
			sc = s.scratch[i]
		}
		s.dests[i] = s.rt.fields[fi].target(row, sc)
	}
	if err := rows.Scan(s.dests...); err != nil {
		return s.scanError(err)
	}
	for i, fi := range s.p.field {
		if fi >= 0 && s.rt.fields[fi].opt {
			s.rt.fields[fi].setOpt(row, s.scratch[i])
		}
	}
	return nil
}

// scanError names the column and the field a value could not be read into.
func (s *scanner) scanError(err error) error {
	var se pgx.ScanArgError
	if errors.As(err, &se) && se.ColumnIndex < len(s.p.field) {
		col := s.p.names[se.ColumnIndex]
		into := s.rt.t.String()
		if fi := s.p.field[se.ColumnIndex]; fi >= 0 {
			into = s.rt.fields[fi].goName + " (" + s.rt.fields[fi].typ.String() + ")"
		}
		hint := "change the field's type to one the column's type reads into, or cast the column in the SQL"
		if strings.Contains(se.Err.Error(), "NULL") {
			hint = "the column was NULL: make the field a bites.Opt, or select coalesce(...) in the SQL"
		}
		return fmt.Errorf("pg: %s: the column %q cannot be read into %s: %w; %s", s.where, col, into, se.Err, hint)
	}
	return fmt.Errorf("pg: %s: %w", s.where, err)
}
