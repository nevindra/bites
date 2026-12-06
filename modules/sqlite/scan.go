package sqlite

import (
	"database/sql"
	"encoding"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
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

func (c *planCache) get(rt *rowType, cols []string, extra int, where string) (*scanPlan, error) {
	if p := c.p.Load(); p != nil && !noPlanCache && sameNames(p.names, cols) {
		return p, nil
	}
	p, err := buildPlan(rt, cols, extra, where)
	if err != nil {
		return nil, err
	}
	c.p.Store(p)
	return p, nil
}

func sameNames(names, cols []string) bool {
	if len(names) != len(cols) {
		return false
	}
	for i := range cols {
		if names[i] != cols[i] {
			return false
		}
	}
	return true
}

// buildPlan matches the columns of a result with the fields of T. A column T has no field for, a
// field no column fills, and a column named twice are each an error naming them.
func buildPlan(rt *rowType, names []string, extra int, where string) (*scanPlan, error) {
	p := &scanPlan{names: append([]string(nil), names...), extra: extra}
	cols := p.names[:len(p.names)-extra]
	if rt.scalar {
		if len(cols) != 1 {
			return nil, fmt.Errorf("sqlite: %s answers %d columns (%s) and reads them into %s, which holds one: select one column, or declare it with a struct whose fields are the columns", where, len(cols), strings.Join(cols, ", "), rt.t)
		}
		p.field = []int{-1}
		return p, nil
	}
	if msg := matchColumns(rt, cols); msg != "" {
		return nil, fmt.Errorf("sqlite: %s %s", where, msg)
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
			problems = append(problems, fmt.Sprintf("answers the column %q, which %s has no field for: add a field (its name in snake_case is the column, or tag it db:%q), or leave the column out of the select list (an expression is named with AS)", c, rt.t, c))
		}
	}
	for _, f := range rt.fields {
		if !seen[f.column] {
			problems = append(problems, fmt.Sprintf("answers no column %q for %s: select it, give the field db:\"-\" when no query fills it, or rename it with a db tag", f.column, f.goName))
		}
	}
	return strings.Join(problems, "; ")
}

// scanner fills Ts from rows with one plan, reusing its argument slice, its Opt scratch values and
// the readers of times and text forms.
type scanner struct {
	rt      *rowType
	p       *scanPlan
	dests   []any
	scratch []reflect.Value // per column: a **E for an Opt of a plain E, a *E for an Opt read by a reader
	readers []*reader       // per column: the reader of a time or a text form, else nil
	total   int64           // the trailing count of a Page, when p.extra is 1
	where   string
}

func newScanner(rt *rowType, p *scanPlan, where string) *scanner {
	s := &scanner{rt: rt, p: p, dests: make([]any, len(p.names)), where: where}
	for i, fi := range p.field {
		var kind destKind
		var opt bool
		var elem reflect.Type
		if fi < 0 {
			kind = rt.kind
		} else {
			f := &rt.fields[fi]
			kind, opt, elem = f.kind, f.opt, f.optElem
		}
		if kind != destPlain {
			if s.readers == nil {
				s.readers = make([]*reader, len(p.field))
			}
			s.readers[i] = &reader{kind: kind, opt: opt}
		}
		if opt {
			if s.scratch == nil {
				s.scratch = make([]reflect.Value, len(p.field))
			}
			if kind == destPlain {
				s.scratch[i] = reflect.New(reflect.PointerTo(elem))
			} else {
				s.scratch[i] = reflect.New(elem)
				s.readers[i].point(s.scratch[i])
			}
		}
	}
	if p.extra == 1 {
		s.dests[len(s.dests)-1] = &s.total
	}
	return s
}

// scanner reads rows through this, which database/sql's *sql.Rows is.
type rowScanner interface {
	Scan(dest ...any) error
}

// scan reads the current row into *dst.
func (s *scanner) scan(rows rowScanner, dst any) error {
	row := reflect.ValueOf(dst).Elem()
	for i, fi := range s.p.field {
		var r *reader
		if s.readers != nil {
			r = s.readers[i]
		}
		if fi < 0 {
			if r != nil {
				r.point(row.Addr())
				s.dests[i] = r
			} else {
				s.dests[i] = dst
			}
			continue
		}
		f := &s.rt.fields[fi]
		switch {
		case f.opt && r != nil:
			r.null = false
			s.dests[i] = r
		case f.opt:
			s.dests[i] = s.scratch[i].Interface()
		case r != nil:
			r.point(row.FieldByIndex(f.index).Addr())
			s.dests[i] = r
		default:
			s.dests[i] = row.FieldByIndex(f.index).Addr().Interface()
		}
	}
	if err := rows.Scan(s.dests...); err != nil {
		return s.scanError(err)
	}
	if s.scratch == nil {
		return nil
	}
	for i, fi := range s.p.field {
		if fi < 0 || !s.rt.fields[fi].opt {
			continue
		}
		o := row.FieldByIndex(s.rt.fields[fi].index)
		var v reflect.Value // the value read, invalid for NULL
		if r := s.readers; r != nil && r[i] != nil {
			if !r[i].null {
				v = s.scratch[i].Elem()
			}
		} else if p := s.scratch[i].Elem(); !p.IsNil() {
			v = p.Elem()
		}
		if !v.IsValid() {
			o.SetZero()
			continue
		}
		o.Addr().MethodByName("Set").Call([]reflect.Value{v})
	}
	return nil
}

// scanError names the column and the field a value could not be read into. database/sql says
// which column in its text only ("sql: Scan error on column index 2, name \"age\": ..."), so the
// index is read from it.
func (s *scanner) scanError(err error) error {
	msg := err.Error()
	if rest, ok := strings.CutPrefix(msg, "sql: Scan error on column index "); ok {
		end := strings.IndexByte(rest, ',')
		if i, aerr := strconv.Atoi(rest[:max(end, 0)]); aerr == nil && i < len(s.p.field) {
			inner := errors.Unwrap(err)
			if inner == nil {
				inner = err
			}
			col := s.p.names[i]
			into := s.rt.t.String()
			if fi := s.p.field[i]; fi >= 0 {
				into = s.rt.fields[fi].goName + " (" + s.rt.fields[fi].typ.String() + ")"
			}
			hint := "change the field's type to one the column's values read into, or cast the column in the SQL"
			if strings.Contains(inner.Error(), "NULL") {
				hint = "the column was NULL: make the field a bites.Opt, or select coalesce(...) in the SQL"
			}
			return fmt.Errorf("sqlite: %s: the column %q cannot be read into %s: %w; %s", s.where, col, into, inner, hint)
		}
	}
	return fmt.Errorf("sqlite: %s: %w", s.where, err)
}

// reader is the sql.Scanner a column is read through when database/sql cannot read it into its
// field: a time.Time from SQLite's text, or a type from its text form (uuid.UUID, bites.Date).
type reader struct {
	kind destKind
	opt  bool // a NULL is the absent Opt (null is set), not an error
	null bool
	t    *time.Time
	u    encoding.TextUnmarshaler
}

// point aims the reader at the value p points to.
func (r *reader) point(p reflect.Value) {
	if r.kind == destTime {
		r.t = p.Interface().(*time.Time)
		return
	}
	r.u = p.Interface().(encoding.TextUnmarshaler)
}

func (r *reader) Scan(src any) error {
	if src == nil {
		if r.opt {
			r.null = true
			return nil
		}
		return errors.New("converting NULL to a value is unsupported")
	}
	if r.kind == destTime {
		switch v := src.(type) {
		case string:
			t, err := readTime(v)
			if err != nil {
				return err
			}
			*r.t = t
		case []byte:
			t, err := readTime(string(v))
			if err != nil {
				return err
			}
			*r.t = t
		case time.Time:
			*r.t = v.UTC()
		default:
			return fmt.Errorf("the column holds %T, and a time is stored as text (%s)", src, timeLayout)
		}
		return nil
	}
	switch v := src.(type) {
	case string:
		return r.u.UnmarshalText([]byte(v))
	case []byte:
		return r.u.UnmarshalText(v)
	}
	return fmt.Errorf("the column holds %T, and the field is read from its text form", src)
}

var _ sql.Scanner = (*reader)(nil)

// timeLayout is how a time is written: UTC, to the millisecond, so text order is time order and a
// time written by the application compares with one SQLite's clock wrote,
// strftime('%Y-%m-%dT%H:%M:%fZ','now').
const timeLayout = "2006-01-02T15:04:05.000Z"

// writeTime is t as it is stored: in UTC, truncated to the millisecond.
func writeTime(t time.Time) string {
	var b [32]byte
	return string(t.UTC().Truncate(time.Millisecond).AppendFormat(b[:0], timeLayout))
}

// readTime reads a time as it is stored (2026-12-06T03:11:12.123Z), any RFC 3339 time, and SQLite's
// own YYYY-MM-DD HH:MM:SS[.SSS] and YYYY-MM-DD (what datetime('now') and date('now') give, read as
// UTC). The result is in UTC.
func readTime(s string) (time.Time, error) {
	if len(s) >= 11 && s[10] == 'T' {
		t, err := time.Parse(time.RFC3339Nano, s)
		if err == nil {
			return t.UTC(), nil
		}
	}
	for _, layout := range [...]string{"2006-01-02 15:04:05.999999999", "2006-01-02 15:04:05.999999999Z07:00", "2006-01-02T15:04:05.999999999", "2006-01-02 15:04", "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, s, time.UTC); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("the text %q is not a time: a time is stored as %s (write strftime('%%Y-%%m-%%dT%%H:%%M:%%fZ','now') for SQLite's clock), RFC 3339, or SQLite's YYYY-MM-DD HH:MM:SS", short(s), timeLayout)
}
