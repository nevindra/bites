package wire

import (
	"fmt"
	"reflect"
	"strconv"
	"strings"
)

// Before the rule tags, a type carried its rules in methods of fixed names (Length, Range,
// Items, Members, MultipleOf, ExclusiveMin, ExclusiveMax, Unique, Pattern, Format, Values, Check,
// Example, ServerOnly), read once at Registration (ADR 0021 as it was). Those methods are no
// longer read. A type that still declares one would have its rule skipped in silence, so
// RuleMethodRefusal refuses it, with the tag that states the same rule when the method can be
// called to say what it was.

// RuleMethodRefusal returns why t may not be decoded, encoded or described: it declares one of
// the rule methods that are no longer read, with the signature the rule had. A method of one of
// those names with another signature is the domain's own and is left alone, as is any method on
// a struct but Check, Example and ServerOnly, which a struct could carry. Two framework types
// are left alone: JSONSchema, whose Check checks a declared schema, and a type of a module whose
// Values lists what SQL reads too (pg.Sort, decisions D1). Nil when t carries none.
func RuleMethodRefusal(t reflect.Type) error {
	if t == nil || t.Name() == "" || t.Kind() == reflect.Pointer || t.Kind() == reflect.Interface || t == jsonSchemaType {
		return nil
	}
	if Canonical(t) != t {
		return nil
	}
	k := t.Kind()
	scalar := k != reflect.Struct
	sig := func(name string, outs ...reflect.Kind) (reflect.Method, bool) {
		m, ok := methodOf(t, name)
		if !ok || m.Type.NumIn() != 1 || m.Type.NumOut() != len(outs) {
			return reflect.Method{}, false
		}
		for i, o := range outs {
			if m.Type.Out(i).Kind() != o {
				return reflect.Method{}, false
			}
		}
		return m, true
	}
	refuse := func(name, tag, field string) error {
		article := "a"
		if strings.ContainsRune("AEIO", rune(name[0])) {
			article = "an"
		}
		return fmt.Errorf("%s has %s %s method, which is no longer read: rules are tags of the field (ADR 0021), so remove the method and write %s on %s", PublicName(t), article, name, tag, field)
	}
	field := "each field of type " + PublicName(t)
	isInt := k >= reflect.Int && k <= reflect.Int64
	isNum := isInt || k >= reflect.Uint && k <= reflect.Uint64 || k == reflect.Float32 || k == reflect.Float64
	if scalar {
		for _, name := range []string{"Length", "Range", "Items", "Members"} {
			for _, out := range []reflect.Kind{reflect.Int, reflect.Int64, reflect.Float64} {
				if m, ok := sig(name, out, out); ok {
					lo, hi := callPairText(m, t)
					tag := "validate:\"min=N,max=M\""
					if lo != "" {
						tag = "validate:\"min=" + lo + ",max=" + hi + "\""
						if name == "Length" && lo == hi {
							tag = "validate:\"len=" + lo + "\""
						}
					}
					return refuse(name, tag, field)
				}
			}
		}
		for _, r := range []struct{ name, word string }{{"MultipleOf", "multipleof"}, {"ExclusiveMin", "gt"}, {"ExclusiveMax", "lt"}} {
			for _, out := range []reflect.Kind{reflect.Int64, reflect.Float64} {
				if m, ok := sig(r.name, out); ok {
					v := callText(m, t)
					if v == "" {
						v = "N"
					}
					return refuse(r.name, "validate:\""+r.word+"="+v+"\"", field)
				}
			}
		}
		if _, ok := sig("Unique", reflect.Bool); ok {
			return refuse("Unique", "validate:\"unique\"", field)
		}
		if m, ok := sig("Pattern", reflect.String); ok {
			src := callText(m, t)
			if src == "" {
				return refuse("Pattern", "pattern:\"...\"", field)
			}
			return refuse("Pattern", "pattern:"+strconv.Quote(src), field+" (the tag is a quoted Go string, so a backslash is written twice)")
		}
		if m, ok := sig("Format", reflect.String); ok && (k == reflect.String || isNum) {
			name := callText(m, t)
			if w := formatWordOf(name); w != "" {
				return refuse("Format", "validate:\""+w+"\"", field)
			}
			return fmt.Errorf("%s has a Format method, which is no longer read: a format the framework checks is a validate word (%s), and %q is not one, so remove the method", PublicName(t), strings.Join(sortedFormatWords(), ", "), name)
		}
		if _, framework := frameworkValues(t); framework {
			return nil
		}
		if m, ok := sig("Values", reflect.Slice); ok && k == reflect.String {
			vals := callList(m, t)
			tag := "validate:\"oneof=a b c\""
			if len(vals) > 0 {
				tag = "validate:\"oneof=" + strings.Join(vals, " ") + "\""
			}
			return refuse("Values", tag, field)
		}
	}
	if _, ok := sig("Check", reflect.Interface); ok {
		if m, _ := methodOf(t, "Check"); m.Type.Out(0) == reflect.TypeFor[error]() {
			return fmt.Errorf("%s has a Check method, which is no longer read: state the rule as a tag of the field (validate:\"email\", pattern:\"...\"), parse and check the value in the type's UnmarshalText, or check it in the Input's Validate", PublicName(t))
		}
	}
	if m, ok := methodOf(t, "Example"); ok && m.Type.NumIn() == 1 && m.Type.NumOut() == 1 && m.Type.Out(0) == t {
		if v := callText(m, t); v != "" && scalar {
			return refuse("Example", "example:"+strconv.Quote(v), field)
		}
		return fmt.Errorf("%s has an Example method, which is no longer read: give each field an example tag (example:\"ada@example.com\"), which the API document states beside the field", PublicName(t))
	}
	if m, ok := sig("ServerOnly", reflect.Slice); ok && k == reflect.Struct {
		names := callList(m, t)
		which := "each variant field only the server sends"
		if len(names) > 0 {
			which = "the variant fields " + strings.Join(names, ", ")
		}
		return fmt.Errorf("%s has a ServerOnly method, which is no longer read: remove it and write validate:\"readonly\" on %s", PublicName(t), which)
	}
	return nil
}

// jsonSchemaType is JSONSchema, whose Check checks the schema an application declares and is
// not a rule of a value.
var jsonSchemaType = reflect.TypeFor[JSONSchema]()

// frameworkValues returns the list of a framework string type's Values method, the one enum a
// type still states itself: pg.Sort's, whose list is also the SQL's (decisions D1).
func frameworkValues(t reflect.Type) ([]string, bool) {
	if t.Kind() != reflect.String || !strings.HasPrefix(t.PkgPath(), PublicPath+"/modules/") {
		return nil, false
	}
	m, ok := methodOf(t, "Values")
	if !ok || m.Type.NumIn() != 1 || m.Type.NumOut() != 1 || m.Type.Out(0).Kind() != reflect.Slice {
		return nil, false
	}
	vals := callList(m, t)
	return vals, len(vals) > 0
}

// EnumOf returns the values of a framework type that lists them itself (pg.Sort), and whether t
// is one. An application's own enum is the oneof rule of its field.
func EnumOf(t reflect.Type) ([]string, bool) { return frameworkValues(t) }

func formatWordOf(name string) string {
	for w, n := range formatWords {
		if n == name && w != "url" {
			return w
		}
	}
	return ""
}

func sortedFormatWords() []string {
	var out []string
	for _, w := range RuleWords {
		if _, ok := formatWords[w]; ok {
			out = append(out, w)
		}
	}
	return out
}

// callOn calls m on a zero t and returns its results, or nil when the method panics: a domain
// method need not be written for a zero receiver.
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

func callText(m reflect.Method, t reflect.Type) string {
	out := callOn(m, t)
	if len(out) != 1 {
		return ""
	}
	return valueText(out[0])
}

func callPairText(m reflect.Method, t reflect.Type) (string, string) {
	out := callOn(m, t)
	if len(out) != 2 {
		return "", ""
	}
	return valueText(out[0]), valueText(out[1])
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
