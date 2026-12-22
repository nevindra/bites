package sqlite

import (
	"database/sql"
	"database/sql/driver"
	"encoding"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/nevindra/bites"
)

// rowType is what a T read from rows or written to a table is: one value (a scalar, read from a
// query of one column) or a struct whose exported fields are columns.
type rowType struct {
	t      reflect.Type
	scalar bool
	kind   destKind // a scalar's
	fields []field  // in declaration order; empty for a scalar
	byCol  map[string]int
}

// destKind is how a column is read into a value: by database/sql itself, or by this package for
// what database/sql cannot read from SQLite's text (a time, a type read from its text form).
type destKind uint8

const (
	destPlain destKind = iota // a pointer to the value, read by database/sql
	destTime                  // a time.Time, read from its text by readTime
	destText                  // an encoding.TextUnmarshaler that is not a sql.Scanner (uuid.UUID, bites.Date)
	destJSON                  // a json.RawMessage, copied from the column's text or bytes
)

// fastKind identifies concrete field types (or Opt element types) that scan without reflect.NewAt.
type fastKind uint8

const (
	fastOther fastKind = iota
	fastInt64
	fastInt
	fastInt32
	fastInt16
	fastUint64
	fastUint32
	fastFloat64
	fastFloat32
	fastBool
	fastString
	fastBytes
)

func fastKindOf(t reflect.Type) fastKind {
	switch t {
	case int64Type:
		return fastInt64
	case intType:
		return fastInt
	case int32Type:
		return fastInt32
	case int16Type:
		return fastInt16
	case uint64Type:
		return fastUint64
	case uint32Type:
		return fastUint32
	case float64Type:
		return fastFloat64
	case float32Type:
		return fastFloat32
	case boolType:
		return fastBool
	case stringType:
		return fastString
	case bytesType:
		return fastBytes
	default:
		return fastOther
	}
}

// field is one column of a row struct.
type field struct {
	column       string
	goName       string // Type.Field, for an error that names it
	index        []int  // reflect index path, through embedded structs
	typ          reflect.Type
	offset       uintptr      // byte offset from struct base
	optValOffset uintptr      // byte offset of Opt.value from struct base
	optSetOffset uintptr      // byte offset of Opt.set from struct base
	opt          bool         // a bites.Opt[E]: read as NULL or E, written as NULL or E
	optElem      reflect.Type // E
	ptr          bool         // typ is *E where E is scanned via reader (destTime or destText)
	ptrElem      reflect.Type // E when ptr
	kind         destKind     // of typ, or of E for an Opt or ptr
	fast         fastKind     // fastKind of typ, or of optElem when opt (for destPlain)
	key          bool         // tag option key
	def          bool         // tag option default
	upd          bool         // tag option updated: set by the database, never written by Insert
}

var rowTypes sync.Map // reflect.Type -> *rowType or string (the refusal)

// rowTypeOf describes T once. It returns the refusal as an error for a T that cannot be a row.
func rowTypeOf(t reflect.Type) (*rowType, error) {
	if v, ok := rowTypes.Load(t); ok {
		if rt, ok := v.(*rowType); ok {
			return rt, nil
		}
		return nil, fmt.Errorf("%s", v.(string))
	}
	rt, err := buildRowType(t)
	if err != nil {
		rowTypes.Store(t, err.Error())
		return nil, err
	}
	rowTypes.Store(t, rt)
	return rt, nil
}

var (
	scannerType   = reflect.TypeFor[sql.Scanner]()
	valuerType    = reflect.TypeFor[driver.Valuer]()
	unmarshalType = reflect.TypeFor[encoding.TextUnmarshaler]()
	marshalType   = reflect.TypeFor[encoding.TextMarshaler]()
	timeType      = reflect.TypeFor[time.Time]()
	int64Type     = reflect.TypeFor[int64]()
	intType       = reflect.TypeFor[int]()
	int32Type     = reflect.TypeFor[int32]()
	int16Type     = reflect.TypeFor[int16]()
	uint64Type    = reflect.TypeFor[uint64]()
	uint32Type    = reflect.TypeFor[uint32]()
	float64Type   = reflect.TypeFor[float64]()
	float32Type   = reflect.TypeFor[float32]()
	boolType      = reflect.TypeFor[bool]()
	stringType    = reflect.TypeFor[string]()
	bytesType     = reflect.TypeFor[[]byte]()
	rawType       = reflect.TypeFor[json.RawMessage]()
)

// kindOf is how a value of t is read from a column.
func kindOf(t reflect.Type) destKind {
	pt := reflect.PointerTo(t)
	switch {
	case pt.Implements(scannerType):
		return destPlain
	case t == timeType:
		return destTime
	case t == rawType:
		return destJSON
	case pt.Implements(unmarshalType):
		return destText
	}
	return destPlain
}

// isValue reports whether a struct type is read as one column, not as a row: time.Time, a
// sql.Scanner, a type read from its text (bites.Date), or a bites.Opt.
func isValue(t reflect.Type) bool {
	if t.Kind() != reflect.Struct || t == timeType || isOpt(t) {
		return true
	}
	pt := reflect.PointerTo(t)
	return pt.Implements(scannerType) || pt.Implements(unmarshalType)
}

// optPkg is the package of bites.Opt, an alias of a type in the core's internal package.
var optPkg = reflect.TypeFor[bites.Opt[int]]().PkgPath()

// isOpt reports whether t is an instance of bites.Opt. Opt is an alias of a type in the core's
// internal package, so it is known by its package, its name and its methods.
func isOpt(t reflect.Type) bool {
	if t.Kind() != reflect.Struct || t.PkgPath() != optPkg || !strings.HasPrefix(t.Name(), "Opt[") {
		return false
	}
	_, get := t.MethodByName("Get")
	_, isSet := t.MethodByName("IsSet")
	_, set := reflect.PointerTo(t).MethodByName("Set")
	return get && isSet && set
}

func buildRowType(t reflect.Type) (*rowType, error) {
	switch t.Kind() {
	case reflect.Pointer:
		return nil, fmt.Errorf("%s is a pointer: give the type itself (sqlite.NewQuery[%s]); a row that may be missing is One's ErrNotFound, and a column that may be NULL is a field of type bites.Opt", t, t.Elem())
	case reflect.Interface, reflect.Func, reflect.Chan, reflect.UnsafePointer, reflect.Invalid:
		return nil, fmt.Errorf("%s cannot hold a column: give a struct whose exported fields are the columns, or one scalar type (int64, string, time.Time ...) for a query of one column", t)
	}
	rt := &rowType{t: t, byCol: map[string]int{}}
	if isValue(t) {
		rt.scalar = true
		rt.kind = kindOf(t)
		if isOpt(t) {
			return nil, fmt.Errorf("%s is one optional value: a query of one column that may be NULL reads it into a struct with one bites.Opt field, or selects coalesce(...)", t)
		}
		return rt, nil
	}
	var cands []fieldCandidate
	if err := rt.collectFields(t, nil, 0, &cands); err != nil {
		return nil, err
	}
	if err := rt.resolveFields(cands); err != nil {
		return nil, err
	}
	if len(rt.fields) == 0 {
		return nil, fmt.Errorf("%s has no exported field, so no column can fill it: export the fields that are columns", t)
	}
	return rt, nil
}

type fieldCandidate struct {
	sf      reflect.StructField
	index   []int
	offset  uintptr
	tag     string
	skipped bool
}

func (rt *rowType) collectFields(t reflect.Type, index []int, baseOffset uintptr, out *[]fieldCandidate) error {
	for i := 0; i < t.NumField(); i++ {
		sf := t.Field(i)
		idx := append(index[:len(index):len(index)], i)
		off := baseOffset + sf.Offset
		tag, tagged := sf.Tag.Lookup("db")
		if sf.Anonymous && !tagged {
			ft := sf.Type
			if ft.Kind() == reflect.Pointer {
				return fmt.Errorf("%s.%s is an embedded pointer: embed the struct itself, so its columns always have somewhere to go", rt.t, sf.Name)
			}
			if ft.Kind() == reflect.Struct && !isValue(ft) {
				if err := rt.collectFields(ft, idx, off, out); err != nil {
					return err
				}
				continue
			}
		}
		if !sf.IsExported() {
			continue
		}
		*out = append(*out, fieldCandidate{sf: sf, index: idx, offset: off, tag: tag, skipped: tag == "-"})
	}
	return nil
}

// resolveFields applies Go's struct field promotion rules (a shallower field shadows deeper
// embedded fields of the same Go name) while preserving declaration order.
func (rt *rowType) resolveFields(cands []fieldCandidate) error {
	minDepth := make(map[string]int, len(cands))
	for _, c := range cands {
		d := len(c.index)
		if prev, ok := minDepth[c.sf.Name]; !ok || d < prev {
			minDepth[c.sf.Name] = d
		}
	}
	for _, c := range cands {
		if len(c.index) > minDepth[c.sf.Name] || c.skipped {
			continue
		}
		sf, idx, off, tag := c.sf, c.index, c.offset, c.tag
		name, opts, _ := strings.Cut(tag, ",")
		f := field{column: name, goName: rt.t.Name() + "." + sf.Name, index: idx, typ: sf.Type, offset: off}
		if f.column == "" {
			f.column = bites.SnakeCase(sf.Name)
		} else if !isIdent(f.column) {
			return fmt.Errorf("%s has the tag db:%q, whose column %q is not a lower-case SQL name (letters, digits and _): write the column as the table has it, in lower case, as modules/pg does", f.goName, tag, f.column)
		}
		for o := range strings.SplitSeq(opts, ",") {
			switch o {
			case "":
			case "key":
				f.key = true
			case "default":
				f.def = true
			case "updated":
				f.upd = true
			default:
				return fmt.Errorf("%s has the tag db:%q, whose option %q is not one sqlite knows: the options are key (the column Update finds the row by), default (left out of Insert and Update while the field is zero, so the column's default applies) and updated (never written by Insert, set to the database's clock by Update and by a trigger)", f.goName, tag, o)
			}
		}
		if f.upd && (f.key || f.def) {
			return fmt.Errorf("%s is tagged updated with key or default: an updated column is set by the database, so it cannot be the key and is never written from the field; tag it updated only", f.goName)
		}
		if isOpt(sf.Type) {
			f.opt = true
			f.optElem = sf.Type.Field(0).Type
			f.optValOffset = off + sf.Type.Field(0).Offset
			f.optSetOffset = off + sf.Type.Field(1).Offset
			f.kind = kindOf(f.optElem)
			if f.kind == destPlain {
				f.fast = fastKindOf(f.optElem)
			}
		} else if sf.Type.Kind() == reflect.Pointer {
			elem := sf.Type.Elem()
			if k := kindOf(elem); k != destPlain {
				f.ptr = true
				f.ptrElem = elem
				f.kind = k
			} else {
				f.kind = destPlain
			}
		} else {
			f.kind = kindOf(sf.Type)
			if f.kind == destPlain {
				f.fast = fastKindOf(sf.Type)
			}
		}
		if j, dup := rt.byCol[f.column]; dup {
			return fmt.Errorf("%s and %s are both the column %q: rename one with a db tag, or leave one out with db:\"-\"", rt.fields[j].goName, f.goName, f.column)
		}
		rt.byCol[f.column] = len(rt.fields)
		rt.fields = append(rt.fields, f)
	}
	return nil
}

// columns lists the row's columns, comma separated, quoted.
func (rt *rowType) columns(prefix string) string {
	var b strings.Builder
	for i, f := range rt.fields {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(prefix + quote(f.column))
	}
	return b.String()
}

// value is what a field holds, as an argument: the driver's converter (see bindValue) writes an
// Opt as NULL or its value, a time as text and a type with a text form as its text.
func (f *field) value(row reflect.Value) any {
	return row.FieldByIndex(f.index).Interface()
}

// optArg turns an Opt into its value, nil when absent.
func optArg(v reflect.Value) any {
	if !v.Field(1).Bool() {
		return nil
	}
	out := v.MethodByName("Get").Call(nil)
	return out[0].Interface()
}
