package sqlite

import (
	"bytes"
	"database/sql"
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"
)

// scanPlan is how the columns of one result fill a T: for each column, the field it fills. It is
// built from the first result a declaration reads and kept, and a later result is checked against
// its column names, so a plan is built again only when the statement answers other columns.
type scanPlan struct {
	names  []string // the columns, as the result named them
	field  []int    // field[i] is the index in rowType.fields column i fills; -1 for a scalar
	extra  int      // trailing columns read apart (Page's total): 0 or 1
	hasOpt bool     // true when any column fills a bites.Opt field
	pool   sync.Pool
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
		fi := rt.byCol[c]
		p.field[i] = fi
		if rt.fields[fi].opt {
			p.hasOpt = true
		}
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

// optSlot holds the **E pointer database/sql scans into for one plain Opt[E] column so common Opt
// types scan directly into the row's Opt.value without reflection or MethodByName("Set").Call.
type optSlot struct {
	pInt64   *int64
	pInt     *int
	pInt32   *int32
	pInt16   *int16
	pUint64  *uint64
	pUint32  *uint32
	pFloat64 *float64
	pFloat32 *float32
	pBool    *bool
	pString  *string
	pBytes   *[]byte
	generic  reflect.Value // **E for non-primitive plain Opt[E]
}

func (o *optSlot) clear(fk fastKind) {
	switch fk {
	case fastInt64:
		o.pInt64 = nil
	case fastInt:
		o.pInt = nil
	case fastInt32:
		o.pInt32 = nil
	case fastInt16:
		o.pInt16 = nil
	case fastUint64:
		o.pUint64 = nil
	case fastUint32:
		o.pUint32 = nil
	case fastFloat64:
		o.pFloat64 = nil
	case fastFloat32:
		o.pFloat32 = nil
	case fastBool:
		o.pBool = nil
	case fastString:
		o.pString = nil
	case fastBytes:
		o.pBytes = nil
	default:
		if o.generic.IsValid() {
			o.generic.Elem().SetZero()
		}
	}
}

// scanner fills Ts from rows with one plan, reusing its argument slice, its Opt slots and the
// readers of times and text forms via scanPlan.pool.
type scanner struct {
	rt      *rowType
	p       *scanPlan
	dests   []any
	opts    []optSlot // per column when p.hasOpt (for destPlain Opt fields)
	readers []*reader // per column: the reader of a time or a text form, else nil
	total   int64     // the trailing count of a Page, when p.extra is 1
	where   string
}

func getScanner(rt *rowType, p *scanPlan, where string) *scanner {
	if v := p.pool.Get(); v != nil {
		s := v.(*scanner)
		s.where = where
		s.total = 0
		return s
	}
	return newScanner(rt, p, where)
}

func putScanner(s *scanner) {
	if s == nil {
		return
	}
	for i, fi := range s.p.field {
		if s.readers != nil && s.readers[i] != nil {
			s.readers[i].t = nil
			s.readers[i].u = nil
			s.readers[i].raw = nil
			s.readers[i].dstPtr = nil
			s.readers[i].null = false
		} else if fi >= 0 && s.rt.fields[fi].opt {
			s.opts[i].clear(s.rt.fields[fi].fast)
		} else {
			s.dests[i] = nil
		}
	}
	s.where = ""
	s.total = 0
	s.p.pool.Put(s)
}

func newScanner(rt *rowType, p *scanPlan, where string) *scanner {
	s := &scanner{rt: rt, p: p, dests: make([]any, len(p.names)), where: where}
	if p.hasOpt {
		s.opts = make([]optSlot, len(p.field))
	}
	for i, fi := range p.field {
		var kind destKind
		var opt, ptr bool
		var elem, ptrElem reflect.Type
		var fk fastKind
		if fi < 0 {
			kind = rt.kind
		} else {
			f := &rt.fields[fi]
			kind, opt, ptr, elem, ptrElem, fk = f.kind, f.opt, f.ptr, f.optElem, f.ptrElem, f.fast
		}
		if kind != destPlain {
			if s.readers == nil {
				s.readers = make([]*reader, len(p.field))
			}
			r := &reader{kind: kind, opt: opt, ptr: ptr, elem: ptrElem}
			s.readers[i] = r
			s.dests[i] = r
		} else if opt {
			slot := &s.opts[i]
			switch fk {
			case fastInt64:
				s.dests[i] = &slot.pInt64
			case fastInt:
				s.dests[i] = &slot.pInt
			case fastInt32:
				s.dests[i] = &slot.pInt32
			case fastInt16:
				s.dests[i] = &slot.pInt16
			case fastUint64:
				s.dests[i] = &slot.pUint64
			case fastUint32:
				s.dests[i] = &slot.pUint32
			case fastFloat64:
				s.dests[i] = &slot.pFloat64
			case fastFloat32:
				s.dests[i] = &slot.pFloat32
			case fastBool:
				s.dests[i] = &slot.pBool
			case fastString:
				s.dests[i] = &slot.pString
			case fastBytes:
				s.dests[i] = &slot.pBytes
			default:
				slot.generic = reflect.New(reflect.PointerTo(elem))
				s.dests[i] = slot.generic.Interface()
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

// scan reads the current row into *dst (base is unsafe.Pointer(dst); scalarDst is only needed for scalar rows).
func (s *scanner) scan(rows rowScanner, base unsafe.Pointer, scalarDst any) error {
	fields := s.rt.fields
	for i, fi := range s.p.field {
		var r *reader
		if s.readers != nil {
			r = s.readers[i]
		}
		if fi < 0 {
			if r != nil {
				r.pointPtr(base, s.rt.t)
			} else {
				s.dests[i] = scalarDst
			}
			continue
		}
		f := &fields[fi]
		if f.opt {
			p := unsafe.Add(base, f.optValOffset)
			if r != nil {
				r.null = false
				r.pointPtr(p, f.optElem)
				continue
			}
			slot := &s.opts[i]
			switch f.fast {
			case fastInt64:
				slot.pInt64 = (*int64)(p)
			case fastInt:
				slot.pInt = (*int)(p)
			case fastInt32:
				slot.pInt32 = (*int32)(p)
			case fastInt16:
				slot.pInt16 = (*int16)(p)
			case fastUint64:
				slot.pUint64 = (*uint64)(p)
			case fastUint32:
				slot.pUint32 = (*uint32)(p)
			case fastFloat64:
				slot.pFloat64 = (*float64)(p)
			case fastFloat32:
				slot.pFloat32 = (*float32)(p)
			case fastBool:
				slot.pBool = (*bool)(p)
			case fastString:
				slot.pString = (*string)(p)
			case fastBytes:
				slot.pBytes = (*[]byte)(p)
			default:
				slot.generic.Elem().Set(reflect.NewAt(f.optElem, p))
			}
			continue
		}
		p := unsafe.Add(base, f.offset)
		if r != nil {
			if f.ptr {
				r.dstPtr = p
			} else {
				r.pointPtr(p, f.typ)
			}
			continue
		}
		switch f.fast {
		case fastInt64:
			s.dests[i] = (*int64)(p)
		case fastInt:
			s.dests[i] = (*int)(p)
		case fastInt32:
			s.dests[i] = (*int32)(p)
		case fastInt16:
			s.dests[i] = (*int16)(p)
		case fastUint64:
			s.dests[i] = (*uint64)(p)
		case fastUint32:
			s.dests[i] = (*uint32)(p)
		case fastFloat64:
			s.dests[i] = (*float64)(p)
		case fastFloat32:
			s.dests[i] = (*float32)(p)
		case fastBool:
			s.dests[i] = (*bool)(p)
		case fastString:
			s.dests[i] = (*string)(p)
		case fastBytes:
			s.dests[i] = (*[]byte)(p)
		default:
			s.dests[i] = reflect.NewAt(f.typ, p).Interface()
		}
	}
	if err := rows.Scan(s.dests...); err != nil {
		return s.scanError(err)
	}
	if !s.p.hasOpt {
		return nil
	}
	for i, fi := range s.p.field {
		if fi < 0 {
			continue
		}
		f := &fields[fi]
		if !f.opt {
			continue
		}
		p := unsafe.Add(base, f.optValOffset)
		setPtr := (*bool)(unsafe.Add(base, f.optSetOffset))
		if s.readers != nil && s.readers[i] != nil {
			if s.readers[i].null {
				if f.kind == destTime {
					*(*time.Time)(p) = time.Time{}
				} else {
					reflect.NewAt(f.optElem, p).Elem().SetZero()
				}
				*setPtr = false
			} else {
				*setPtr = true
			}
			continue
		}
		slot := &s.opts[i]
		switch f.fast {
		case fastInt64:
			if slot.pInt64 == nil {
				*(*int64)(p) = 0
				*setPtr = false
			} else {
				if slot.pInt64 != (*int64)(p) {
					*(*int64)(p) = *slot.pInt64
				}
				*setPtr = true
			}
		case fastInt:
			if slot.pInt == nil {
				*(*int)(p) = 0
				*setPtr = false
			} else {
				if slot.pInt != (*int)(p) {
					*(*int)(p) = *slot.pInt
				}
				*setPtr = true
			}
		case fastInt32:
			if slot.pInt32 == nil {
				*(*int32)(p) = 0
				*setPtr = false
			} else {
				if slot.pInt32 != (*int32)(p) {
					*(*int32)(p) = *slot.pInt32
				}
				*setPtr = true
			}
		case fastInt16:
			if slot.pInt16 == nil {
				*(*int16)(p) = 0
				*setPtr = false
			} else {
				if slot.pInt16 != (*int16)(p) {
					*(*int16)(p) = *slot.pInt16
				}
				*setPtr = true
			}
		case fastUint64:
			if slot.pUint64 == nil {
				*(*uint64)(p) = 0
				*setPtr = false
			} else {
				if slot.pUint64 != (*uint64)(p) {
					*(*uint64)(p) = *slot.pUint64
				}
				*setPtr = true
			}
		case fastUint32:
			if slot.pUint32 == nil {
				*(*uint32)(p) = 0
				*setPtr = false
			} else {
				if slot.pUint32 != (*uint32)(p) {
					*(*uint32)(p) = *slot.pUint32
				}
				*setPtr = true
			}
		case fastFloat64:
			if slot.pFloat64 == nil {
				*(*float64)(p) = 0
				*setPtr = false
			} else {
				if slot.pFloat64 != (*float64)(p) {
					*(*float64)(p) = *slot.pFloat64
				}
				*setPtr = true
			}
		case fastFloat32:
			if slot.pFloat32 == nil {
				*(*float32)(p) = 0
				*setPtr = false
			} else {
				if slot.pFloat32 != (*float32)(p) {
					*(*float32)(p) = *slot.pFloat32
				}
				*setPtr = true
			}
		case fastBool:
			if slot.pBool == nil {
				*(*bool)(p) = false
				*setPtr = false
			} else {
				if slot.pBool != (*bool)(p) {
					*(*bool)(p) = *slot.pBool
				}
				*setPtr = true
			}
		case fastString:
			if slot.pString == nil {
				*(*string)(p) = ""
				*setPtr = false
			} else {
				if slot.pString != (*string)(p) {
					*(*string)(p) = *slot.pString
				}
				*setPtr = true
			}
		case fastBytes:
			if slot.pBytes == nil {
				*(*[]byte)(p) = nil
				*setPtr = false
			} else {
				if slot.pBytes != (*[]byte)(p) {
					*(*[]byte)(p) = *slot.pBytes
				}
				*setPtr = true
			}
		default:
			ptr := slot.generic.Elem()
			if ptr.IsNil() {
				reflect.NewAt(f.typ, unsafe.Add(base, f.offset)).Elem().SetZero()
			} else {
				if ptr.UnsafePointer() != p {
					reflect.NewAt(f.optElem, p).Elem().Set(ptr.Elem())
				}
				*setPtr = true
			}
		}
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
// field: a time.Time from SQLite's text, a type from its text form (uuid.UUID, bites.Date), or a
// json.RawMessage from its text or bytes.
type reader struct {
	kind   destKind
	opt    bool // a NULL is the absent Opt (null is set), not an error
	ptr    bool // destination is *E: NULL sets nil, non-NULL allocates E
	elem   reflect.Type
	dstPtr unsafe.Pointer
	null   bool
	loose  string // the last text read into a time that is not in the form a time is stored in
	t      *time.Time
	u      encoding.TextUnmarshaler
	raw    *json.RawMessage
}

// pointPtr aims the reader directly at the field storage p points to.
func (r *reader) pointPtr(p unsafe.Pointer, typ reflect.Type) {
	if r.kind == destTime {
		r.t = (*time.Time)(p)
		return
	}
	if r.kind == destJSON {
		r.raw = (*json.RawMessage)(p)
		return
	}
	r.u = reflect.NewAt(typ, p).Interface().(encoding.TextUnmarshaler)
}

func (r *reader) Scan(src any) error {
	if src == nil {
		if r.ptr {
			*(*unsafe.Pointer)(r.dstPtr) = nil
			return nil
		}
		if r.opt {
			r.null = true
			return nil
		}
		if r.kind == destJSON {
			*r.raw = nil
			return nil
		}
		return errors.New("converting NULL to a value is unsupported")
	}
	if r.kind == destTime {
		var parsed time.Time
		switch v := src.(type) {
		case string:
			t, err := readTime(v)
			if err != nil {
				return err
			}
			if !storedForm(v) {
				r.loose = v
			}
			parsed = t
		case []byte:
			t, err := readTime(string(v))
			if err != nil {
				return err
			}
			if !storedForm(string(v)) {
				r.loose = string(v)
			}
			parsed = t
		case time.Time:
			parsed = v.UTC()
		default:
			return fmt.Errorf("the column holds %T, and a time is stored as text (%s)", src, timeLayout)
		}
		if r.ptr {
			p := new(time.Time)
			*p = parsed
			*(**time.Time)(r.dstPtr) = p
		} else {
			*r.t = parsed
		}
		return nil
	}
	if r.kind == destJSON {
		var raw json.RawMessage
		switch v := src.(type) {
		case string:
			raw = json.RawMessage(v)
		case []byte:
			raw = bytes.Clone(v) // the driver's, until the next row
		default:
			return fmt.Errorf("the column holds %T, and a json.RawMessage is read from TEXT or a BLOB", src)
		}
		if r.ptr {
			*(**json.RawMessage)(r.dstPtr) = &raw
		} else {
			*r.raw = raw
		}
		return nil
	}
	u := r.u
	var allocated reflect.Value
	if r.ptr {
		allocated = reflect.New(r.elem)
		u = allocated.Interface().(encoding.TextUnmarshaler)
	}
	var err error
	switch v := src.(type) {
	case string:
		err = u.UnmarshalText([]byte(v))
	case []byte:
		err = u.UnmarshalText(v)
	default:
		return fmt.Errorf("the column holds %T, and the field is read from its text form", src)
	}
	if err != nil {
		return err
	}
	if r.ptr {
		reflect.NewAt(reflect.PointerTo(r.elem), r.dstPtr).Elem().Set(allocated)
	}
	return nil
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

// storedForm reports whether s, a time readTime took, is in timeLayout.
func storedForm(s string) bool {
	return len(s) == len(timeLayout) && s[10] == 'T' && s[19] == '.' && s[23] == 'Z'
}

// watchRow is asked of readAll by a Feed: the row whose stored times its cursor is made from, and
// the first of the order's columns there that is not in the stored form.
type watchRow struct {
	row    int
	fields []int // the fields of the order's columns
	field  int   // the field of the column found
	text   string
}

// forget drops what the readers noted of the rows before.
func (s *scanner) forget() {
	for _, r := range s.readers {
		if r != nil {
			r.loose = ""
		}
	}
}

// note keeps the first order column of the row just scanned whose text is not in the stored form.
func (s *scanner) note(w *watchRow) {
	for i, fi := range s.p.field {
		if s.readers != nil && s.readers[i] != nil && s.readers[i].loose != "" && slices.Contains(w.fields, fi) {
			w.field, w.text = fi, s.readers[i].loose
			return
		}
	}
}

// readTime reads a time as it is stored (2026-12-06T03:11:12.123Z), any RFC 3339 time, and SQLite's
// own YYYY-MM-DD HH:MM:SS[.SSS] and YYYY-MM-DD (what datetime('now') and date('now') give, read as
// UTC). The result is in UTC.
func readTime(s string) (time.Time, error) {
	if t, ok := parseFastUTC(s); ok {
		return t, nil
	}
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

// parseFastUTC parses fixed-width UTC timestamps ("YYYY-MM-DDTHH:MM:SS[.frac]Z" and SQLite's
// "YYYY-MM-DD HH:MM:SS[.frac]") directly from ASCII bytes, returning false for offsets or other
// layouts so readTime falls back to time.Parse.
func parseFastUTC(s string) (time.Time, bool) {
	n := len(s)
	if n < 19 || s[4] != '-' || s[7] != '-' || (s[10] != 'T' && s[10] != ' ') || s[13] != ':' || s[16] != ':' {
		return time.Time{}, false
	}
	y1, ok1 := parse2(s[0], s[1])
	y2, ok2 := parse2(s[2], s[3])
	mon, ok3 := parse2(s[5], s[6])
	day, ok4 := parse2(s[8], s[9])
	hr, ok5 := parse2(s[11], s[12])
	min, ok6 := parse2(s[14], s[15])
	sec, ok7 := parse2(s[17], s[18])
	if !(ok1 && ok2 && ok3 && ok4 && ok5 && ok6 && ok7) {
		return time.Time{}, false
	}
	year := y1*100 + y2
	if mon < 1 || mon > 12 || day < 1 || day > daysInMonth(year, mon) || hr > 23 || min > 59 || sec > 59 {
		return time.Time{}, false
	}
	i := 19
	nsec := 0
	if i < n && s[i] == '.' {
		i++
		start := i
		scale := 100_000_000
		for i < n && s[i] >= '0' && s[i] <= '9' {
			if scale == 0 {
				return time.Time{}, false
			}
			nsec += int(s[i]-'0') * scale
			scale /= 10
			i++
		}
		if i == start {
			return time.Time{}, false
		}
	}
	if i < n && s[i] == 'Z' {
		i++
	}
	if i != n {
		return time.Time{}, false
	}
	return time.Date(year, time.Month(mon), day, hr, min, sec, nsec, time.UTC), true
}

func parse2(a, b byte) (int, bool) {
	if a < '0' || a > '9' || b < '0' || b > '9' {
		return 0, false
	}
	return int(a-'0')*10 + int(b-'0'), true
}

func daysInMonth(year, mon int) int {
	switch mon {
	case 4, 6, 9, 11:
		return 30
	case 2:
		if year%4 == 0 && (year%100 != 0 || year%400 == 0) {
			return 29
		}
		return 28
	default:
		return 31
	}
}
