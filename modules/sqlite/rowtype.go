package sqlite

import (
	"database/sql"
	"database/sql/driver"
	"encoding"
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
)

// field is one column of a row struct.
type field struct {
	column  string
	goName  string // Type.Field, for an error that names it
	index   []int  // reflect index path, through embedded structs
	typ     reflect.Type
	opt     bool         // a bites.Opt[E]: read as NULL or E, written as NULL or E
	optElem reflect.Type // E
	kind    destKind     // of typ, or of E for an Opt
	key     bool         // tag option key
	def     bool         // tag option default
	upd     bool         // tag option updated: set by the database, never written by Insert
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
)

// kindOf is how a value of t is read from a column.
func kindOf(t reflect.Type) destKind {
	pt := reflect.PointerTo(t)
	switch {
	case pt.Implements(scannerType):
		return destPlain
	case t == timeType:
		return destTime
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
	if err := rt.addFields(t, nil); err != nil {
		return nil, err
	}
	if len(rt.fields) == 0 {
		return nil, fmt.Errorf("%s has no exported field, so no column can fill it: export the fields that are columns", t)
	}
	return rt, nil
}

func (rt *rowType) addFields(t reflect.Type, index []int) error {
	for i := 0; i < t.NumField(); i++ {
		sf := t.Field(i)
		idx := append(index[:len(index):len(index)], i)
		tag, tagged := sf.Tag.Lookup("db")
		if sf.Anonymous && !tagged {
			ft := sf.Type
			if ft.Kind() == reflect.Pointer {
				return fmt.Errorf("%s.%s is an embedded pointer: embed the struct itself, so its columns always have somewhere to go", rt.t, sf.Name)
			}
			if ft.Kind() == reflect.Struct && !isValue(ft) {
				if err := rt.addFields(ft, idx); err != nil {
					return err
				}
				continue
			}
		}
		if !sf.IsExported() {
			continue
		}
		if tag == "-" {
			continue
		}
		name, opts, _ := strings.Cut(tag, ",")
		f := field{column: name, goName: rt.t.Name() + "." + sf.Name, index: idx, typ: sf.Type}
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
		if f.key && f.def {
			return fmt.Errorf("%s is tagged both key and default: a key is what Update finds the row by, so it is always written; tag it key only", f.goName)
		}
		if f.upd && (f.key || f.def) {
			return fmt.Errorf("%s is tagged updated with key or default: an updated column is set by the database, so it cannot be the key and is never written from the field; tag it updated only", f.goName)
		}
		elem := sf.Type
		if isOpt(sf.Type) {
			f.opt = true
			m, _ := sf.Type.MethodByName("Get")
			f.optElem = m.Type.Out(0)
			elem = f.optElem
		}
		f.kind = kindOf(elem)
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
	out := v.MethodByName("Get").Call(nil)
	if !out[1].Bool() {
		return nil
	}
	return out[0].Interface()
}
