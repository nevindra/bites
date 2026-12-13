package pg

import (
	"database/sql"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nevindra/bites"
)

// rowType is what a T read from rows or written to a table is: one value (a scalar, read from a
// query of one column) or a struct whose exported fields are columns.
type rowType struct {
	t      reflect.Type
	scalar bool
	fields []field // in declaration order; empty for a scalar
	byCol  map[string]int
}

// field is one column of a row struct.
type field struct {
	column  string
	goName  string // Type.Field, for an error that names it
	index   []int  // reflect index path, through embedded structs
	typ     reflect.Type
	opt     bool         // a bites.Opt[E]: read as NULL or E, written as NULL or E
	optElem reflect.Type // E
	key     bool         // tag option key
	def     bool         // tag option default
	upd     bool         // tag option updated: set by the database, never written by Table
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
	scannerType = reflect.TypeFor[sql.Scanner]()
	timeType    = reflect.TypeFor[time.Time]()
	typeMap     = pgtype.NewMap()
	optPkg      = reflect.TypeFor[bites.Opt[int]]().PkgPath()
)

// isValue reports whether a struct type is read as one column, not as a row: time.Time, a type pgx
// knows (pgtype.Numeric, pgtype.Interval ...), a sql.Scanner, or a bites.Opt.
func isValue(t reflect.Type) bool {
	if t.Kind() != reflect.Struct || t == timeType || isOpt(t) {
		return true
	}
	if reflect.PointerTo(t).Implements(scannerType) {
		return true
	}
	_, ok := typeMap.TypeForValue(reflect.New(t).Interface())
	return ok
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
		if f.key && f.def {
			return fmt.Errorf("%s is tagged both key and default: a key is what Update finds the row by, so it is always written; tag it key only", f.goName)
		}
		if f.upd && (f.key || f.def) {
			return fmt.Errorf("%s is tagged updated with key or default: an updated column is never written, since the database sets it, so it cannot be the key and is left out whatever it holds; tag it updated only", f.goName)
		}
		if isOpt(sf.Type) {
			f.opt = true
			m, _ := sf.Type.MethodByName("Get")
			f.optElem = m.Type.Out(0)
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

// target is a pointer to the field's storage, or for an Opt field to the scratch *E the column is
// read into first. It is what pgx scans the column into.
func (f *field) target(row reflect.Value, scratch reflect.Value) any {
	if f.opt {
		return scratch.Interface()
	}
	return row.FieldByIndex(f.index).Addr().Interface()
}

// setOpt moves what was read into the scratch **E into the Opt field: absent for NULL.
func (f *field) setOpt(row reflect.Value, scratch reflect.Value) {
	p := scratch.Elem() // *E
	o := row.FieldByIndex(f.index)
	if p.IsNil() {
		o.SetZero()
		return
	}
	o.Addr().MethodByName("Set").Call([]reflect.Value{p.Elem()})
}

// value is what a field holds, as an argument pgx encodes: an Opt is nil or its value.
func (f *field) value(row reflect.Value) any {
	v := row.FieldByIndex(f.index)
	if f.opt {
		return optArg(v)
	}
	return v.Interface()
}

// optArg turns an Opt into what pgx encodes: nil when absent, its value when present.
func optArg(v reflect.Value) any {
	out := v.MethodByName("Get").Call(nil)
	if !out[1].Bool() {
		return nil
	}
	return out[0].Interface()
}

var optTypes sync.Map // reflect.Type -> bool

// args turns the arguments of a call into what pgx encodes: a bites.Opt is NULL when absent and its
// value when present, so an optional query field is passed as it is.
func args(in []any) []any {
	var out []any
	for i, a := range in {
		if a == nil {
			continue
		}
		t := reflect.TypeOf(a)
		if t.Kind() != reflect.Struct {
			continue
		}
		is, ok := optTypes.Load(t)
		if !ok {
			is = isOpt(t)
			optTypes.Store(t, is)
		}
		if !is.(bool) {
			continue
		}
		if out == nil {
			out = append([]any(nil), in...)
		}
		out[i] = optArg(reflect.ValueOf(a))
	}
	if out == nil {
		return in
	}
	return out
}
