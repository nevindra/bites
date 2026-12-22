package pg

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
	"unsafe"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nevindra/bites"
)

// rowType is what a T read from rows or written to a table is: one value (a scalar, read from a
// query of one column) or a struct whose exported fields are columns.
type rowType struct {
	t      reflect.Type
	scalar bool
	text   bool    // scalar scanned via encoding.TextUnmarshaler
	fields []field // in declaration order; empty for a scalar
	byCol  map[string]int
}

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
	fastTime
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
	case timeType:
		return fastTime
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
	offset       uintptr      // byte offset from struct base (valid because embedded pointers are refused)
	optValOffset uintptr      // byte offset of Opt.value from struct base
	optSetOffset uintptr      // byte offset of Opt.set from struct base
	opt          bool         // a bites.Opt[E]: read as NULL or E, written as NULL or E
	optElem      reflect.Type // E
	text         bool         // scanned via encoding.TextUnmarshaler (typ, optElem, or ptrElem)
	ptr          bool         // typ is *E where E is scanned via encoding.TextUnmarshaler
	ptrElem      reflect.Type // E when ptr
	fast         fastKind     // fastKind of typ, or of optElem when opt
	key          bool         // tag option key
	def          bool         // tag option default
	upd          bool         // tag option updated: set by the database, never written by Table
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
	dateType      = reflect.TypeFor[bites.Date]()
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
	typeMapMu     sync.Mutex
	typeMap       = pgtype.NewMap()
	optPkg        = reflect.TypeFor[bites.Opt[int]]().PkgPath()
)

func init() {
	// Prime pgx's lazy reflectTypeToType map before any concurrent rowTypeOf call.
	typeMap.TypeForValue(nil)
}

func pgxKnows(t reflect.Type) bool {
	typeMapMu.Lock()
	_, ok := typeMap.TypeForValue(reflect.New(t).Interface())
	typeMapMu.Unlock()
	return ok
}

// isTextScanner reports whether a struct value type is scanned through encoding.TextUnmarshaler
// rather than natively by pgx or sql.Scanner (for example bites.Date).
func isTextScanner(t reflect.Type) bool {
	if t.Kind() != reflect.Struct || t == timeType || isOpt(t) {
		return false
	}
	pt := reflect.PointerTo(t)
	if pt.Implements(scannerType) || !pt.Implements(unmarshalType) {
		return false
	}
	return !pgxKnows(t)
}

// isTextMarshaler reports whether a struct value type is encoded through encoding.TextMarshaler
// rather than natively by pgx or driver.Valuer (for example bites.Date).
func isTextMarshaler(t reflect.Type) bool {
	if t.Kind() != reflect.Struct || t == timeType || isOpt(t) {
		return false
	}
	if t.Implements(valuerType) || !t.Implements(marshalType) {
		return false
	}
	return !pgxKnows(t)
}

// isValue reports whether a struct type is read as one column, not as a row: time.Time, a type pgx
// knows (pgtype.Numeric, pgtype.Interval ...), a sql.Scanner, an encoding.TextUnmarshaler
// (bites.Date), or a bites.Opt.
func isValue(t reflect.Type) bool {
	if t.Kind() != reflect.Struct || t == timeType || isOpt(t) {
		return true
	}
	pt := reflect.PointerTo(t)
	if pt.Implements(scannerType) || pt.Implements(unmarshalType) {
		return true
	}
	return pgxKnows(t)
}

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
		return nil, fmt.Errorf("%s is a pointer: give the type itself (pg.NewQuery[%s]); a row that may be missing is One's ErrNotFound, and a column that may be NULL is a field of type bites.Opt", t, t.Elem())
	case reflect.Interface, reflect.Func, reflect.Chan, reflect.UnsafePointer, reflect.Invalid:
		return nil, fmt.Errorf("%s cannot hold a column: give a struct whose exported fields are the columns, or one scalar type (int64, string, time.Time ...) for a query of one column", t)
	}
	rt := &rowType{t: t, byCol: map[string]int{}}
	if isValue(t) {
		rt.scalar = true
		if isOpt(t) {
			return nil, fmt.Errorf("%s is one optional value: a query of one column that may be NULL reads it into a struct with one bites.Opt field, or selects coalesce(...)", t)
		}
		rt.text = isTextScanner(t)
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
			return fmt.Errorf("%s has the tag db:%q, whose column %q is not a lower-case SQL name (letters, digits and _): Postgres folds an unquoted name to lower case, so write the column as the table has it", f.goName, tag, f.column)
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
				return fmt.Errorf("%s has the tag db:%q, whose option %q is not one pg knows: the options are key (the column Update finds the row by), default (left out of Insert and Update while the field is zero, so the column's default applies) and updated (never written: the column's default and a trigger set it on every insert and update)", f.goName, tag, o)
			}
		}
		if f.upd && (f.key || f.def) {
			return fmt.Errorf("%s is tagged updated with key or default: an updated column is never written, since the database sets it, so it cannot be the key and is left out whatever it holds; tag it updated only", f.goName)
		}
		if isOpt(sf.Type) {
			f.opt = true
			f.optElem = sf.Type.Field(0).Type
			f.optValOffset = off + sf.Type.Field(0).Offset
			f.optSetOffset = off + sf.Type.Field(1).Offset
			f.text = isTextScanner(f.optElem)
			if !f.text {
				f.fast = fastKindOf(f.optElem)
			}
		} else if sf.Type.Kind() == reflect.Pointer && isTextScanner(sf.Type.Elem()) {
			f.ptr = true
			f.ptrElem = sf.Type.Elem()
			f.text = true
		} else if isTextScanner(sf.Type) {
			f.text = true
		} else {
			f.fast = fastKindOf(sf.Type)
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

// value is what a field holds, as an argument pgx encodes: an Opt is nil or its value, and a
// TextMarshaler value type (bites.Date) is encoded through its text form.
func (f *field) value(row reflect.Value) any {
	if f.opt {
		if row.CanAddr() {
			base := row.Addr().UnsafePointer()
			if !*(*bool)(unsafe.Add(base, f.optSetOffset)) {
				return nil
			}
			return encodeArg(readFast(f.fast, f.optElem, unsafe.Add(base, f.optValOffset)))
		}
		v := row.FieldByIndex(f.index)
		if !v.Field(1).Bool() {
			return nil
		}
		return encodeArg(optArg(v))
	}
	return encodeArg(row.FieldByIndex(f.index).Interface())
}

func readFast(fk fastKind, typ reflect.Type, p unsafe.Pointer) any {
	switch fk {
	case fastInt64:
		return *(*int64)(p)
	case fastInt:
		return *(*int)(p)
	case fastInt32:
		return *(*int32)(p)
	case fastInt16:
		return *(*int16)(p)
	case fastUint64:
		return *(*uint64)(p)
	case fastUint32:
		return *(*uint32)(p)
	case fastFloat64:
		return *(*float64)(p)
	case fastFloat32:
		return *(*float32)(p)
	case fastBool:
		return *(*bool)(p)
	case fastString:
		return *(*string)(p)
	case fastBytes:
		return *(*[]byte)(p)
	case fastTime:
		return *(*time.Time)(p)
	default:
		return reflect.NewAt(typ, p).Elem().Interface()
	}
}

// optArg turns an Opt into what pgx encodes: nil when absent, its value when present.
func optArg(v reflect.Value) any {
	if !v.Field(1).Bool() {
		return nil
	}
	out := v.MethodByName("Get").Call(nil)
	return out[0].Interface()
}

type argKind uint8

const (
	argPlain argKind = iota
	argOpt
	argText
	argTextPtr
	argStrings // a slice of a named string type, sent as []string
)

var argKinds sync.Map // reflect.Type -> argKind

func argKindOf(t reflect.Type) argKind {
	if v, ok := argKinds.Load(t); ok {
		return v.(argKind)
	}
	var k argKind
	switch t.Kind() {
	case reflect.Slice:
		if e := t.Elem(); e.Kind() == reflect.String && e != reflect.TypeFor[string]() && !encodesItself(e) && !encodesItself(t) {
			k = argStrings
		}
	case reflect.Struct:
		switch {
		case isOpt(t):
			k = argOpt
		case isTextMarshaler(t):
			k = argText
		}
	case reflect.Pointer:
		elem := t.Elem()
		if elem.Kind() == reflect.Struct && elem != timeType && !isOpt(elem) && !t.Implements(valuerType) && t.Implements(marshalType) && !pgxKnows(elem) {
			k = argTextPtr
		}
	}
	argKinds.Store(t, k)
	return k
}

// encodesItself says whether a value of t says how it is sent, which a []string in its place
// would lose.
func encodesItself(t reflect.Type) bool {
	return t.Implements(valuerType) || t.Implements(marshalType) || t.Implements(reflect.TypeFor[json.Marshaler]()) || t.Implements(reflect.TypeFor[pgtype.TextValuer]())
}

// textValuer adapts an encoding.TextMarshaler to driver.Valuer so pgx encodes it in either text
// or binary format (including Postgres date columns for bites.Date) and propagates MarshalText errors.
type textValuer struct {
	m encoding.TextMarshaler
}

func (v textValuer) Value() (driver.Value, error) {
	b, err := v.m.MarshalText()
	if err != nil {
		return nil, err
	}
	return string(b), nil
}

func encodeArg(a any) any {
	if a == nil {
		return nil
	}
	t := reflect.TypeOf(a)
	if k := t.Kind(); k != reflect.Struct && k != reflect.Pointer && k != reflect.Slice {
		return a
	}
	switch argKindOf(t) {
	case argStrings:
		// pgx does not know the OID of an enum, so it has no plan for a slice of a named string
		// type; a []string it sends as the text Postgres reads.
		rv := reflect.ValueOf(a)
		if rv.IsNil() {
			return []string(nil)
		}
		out := make([]string, rv.Len())
		for i := range out {
			out[i] = rv.Index(i).String()
		}
		return out
	case argOpt:
		v := optArg(reflect.ValueOf(a))
		if v == nil {
			return nil
		}
		return encodeArg(v)
	case argText:
		return textValuer{m: a.(encoding.TextMarshaler)}
	case argTextPtr:
		rv := reflect.ValueOf(a)
		if rv.IsNil() {
			return nil
		}
		return textValuer{m: a.(encoding.TextMarshaler)}
	}
	return a
}

// args turns the arguments of a call into what pgx encodes: a bites.Opt is NULL when absent and its
// value when present, an encoding.TextMarshaler value type (bites.Date) is encoded via text, and a
// slice of a named string type as []string.
func args(in []any) []any {
	var out []any
	for i, a := range in {
		if a == nil {
			continue
		}
		t := reflect.TypeOf(a)
		if k := t.Kind(); k != reflect.Struct && k != reflect.Pointer && k != reflect.Slice {
			continue
		}
		k := argKindOf(t)
		if k == argPlain {
			continue
		}
		if out == nil {
			out = append([]any(nil), in...)
		}
		out[i] = encodeArg(a)
	}
	if out == nil {
		return in
	}
	return out
}
