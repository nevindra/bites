package pg

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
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

// optSlot holds the **E pointer pgx scans into for one Opt[E] column so common Opt types scan
// directly into the row's Opt.value without reflection or MethodByName("Set").Call.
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
	pTime    *time.Time
	generic  reflect.Value // **E for non-primitive Opt[E], created once per pooled scanner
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
	case fastTime:
		o.pTime = nil
	default:
		if o.generic.IsValid() {
			o.generic.Elem().SetZero()
		}
	}
}

// scanner fills Ts from rows with one plan, reusing its argument slice and Opt slots across calls
// via scanPlan.pool.
type scanner struct {
	rt    *rowType
	p     *scanPlan
	dests []any
	opts  []optSlot // per column when p.hasOpt
	total int64     // the trailing count of a Page, when p.extra is 1
	where string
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
		if fi >= 0 && s.rt.fields[fi].opt {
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
		for i, fi := range p.field {
			if fi < 0 || !rt.fields[fi].opt {
				continue
			}
			slot := &s.opts[i]
			switch rt.fields[fi].fast {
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
			case fastTime:
				s.dests[i] = &slot.pTime
			default:
				slot.generic = reflect.New(reflect.PointerTo(rt.fields[fi].optElem))
				s.dests[i] = slot.generic.Interface()
			}
		}
	}
	if p.extra == 1 {
		s.dests[len(s.dests)-1] = &s.total
	}
	return s
}

// scan reads the current row into *dst (base is unsafe.Pointer(dst); dst is only needed for scalar rows).
func (s *scanner) scan(rows pgx.Rows, base unsafe.Pointer, scalarDst any) error {
	fields := s.rt.fields
	for i, fi := range s.p.field {
		if fi < 0 {
			s.dests[i] = scalarDst
			continue
		}
		f := &fields[fi]
		if f.opt {
			p := unsafe.Add(base, f.optValOffset)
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
			case fastTime:
				slot.pTime = (*time.Time)(p)
			default:
				slot.generic.Elem().Set(reflect.NewAt(f.optElem, p))
			}
			continue
		}
		p := unsafe.Add(base, f.offset)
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
		case fastTime:
			s.dests[i] = (*time.Time)(p)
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
		case fastTime:
			if slot.pTime == nil {
				*(*time.Time)(p) = time.Time{}
				*setPtr = false
			} else {
				if slot.pTime != (*time.Time)(p) {
					*(*time.Time)(p) = *slot.pTime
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
