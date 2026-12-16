package wire

import (
	"reflect"
	"strconv"
	"strings"
)

// frameworkValues returns the list of a framework string type's Values method, the one enum a
// type still states itself: pg.Sort's, whose list is also the SQL's (decisions D1).
func frameworkValues(t reflect.Type) ([]string, bool) {
	if t.Kind() != reflect.String || !strings.HasPrefix(t.PkgPath(), PublicPath+"/modules/") {
		return nil, false
	}
	m, ok := methodOf(t, "Values")
	if !ok || m.Type.NumIn() != 1 || m.Type.NumOut() != 1 || m.Type.Out(0).Kind() != reflect.Slice || m.Type.Out(0).Elem().Kind() != reflect.String {
		return nil, false
	}
	vals := callList(m, t)
	return vals, len(vals) > 0
}

// EnumOf returns the values of a framework type that lists them itself (pg.Sort), and whether t
// is one. An application's own enum is the oneof rule of its field.
func EnumOf(t reflect.Type) ([]string, bool) { return frameworkValues(t) }

// callOn calls m on a zero t and returns its results, or nil when the method panics.
func callOn(m reflect.Method, t reflect.Type) (out []reflect.Value) {
	defer func() {
		if recover() != nil {
			out = nil
		}
	}()
	return m.Func.Call([]reflect.Value{reflect.New(t)})
}

func valueText(v reflect.Value) string {
	switch v.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return strconv.FormatInt(v.Int(), 10)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return strconv.FormatUint(v.Uint(), 10)
	case reflect.Float32, reflect.Float64:
		return fmtFloat(v.Float())
	case reflect.String:
		return v.String()
	case reflect.Bool:
		return strconv.FormatBool(v.Bool())
	}
	return ""
}

func callList(m reflect.Method, t reflect.Type) []string {
	out := callOn(m, t)
	if len(out) != 1 || out[0].Kind() != reflect.Slice {
		return nil
	}
	vals := make([]string, out[0].Len())
	for i := range vals {
		vals[i] = valueText(out[0].Index(i))
	}
	return vals
}
