package roundtrip

import (
	"encoding"
	"encoding/json"
	"reflect"

	"github.com/nevindra/bites/internal/wire"
)

// Omitted is why each field of t, at any depth, whose omitempty would change the value is refused,
// and nil when there is none. It is Mistake's one rule that also holds for a Topic's payload, which
// the framework's codec writes and reads with the types a Socket sends, an interface among them. name
// is what t is called in the messages. A type that writes itself is not looked into.
func Omitted(t reflect.Type, name string) []string {
	var out []string
	omitted(t, name, map[reflect.Type]bool{}, &out)
	return out
}

func omitted(t reflect.Type, at string, seen map[reflect.Type]bool, out *[]string) {
	if k, elem, _, _ := wire.PresenceOf(t); k != wire.None {
		omitted(elem, at, seen, out)
		return
	}
	if seen[t] || writesItself(t) {
		return
	}
	seen[t] = true
	switch t.Kind() {
	case reflect.Pointer:
		omitted(t.Elem(), at, seen, out)
	case reflect.Slice, reflect.Array, reflect.Map:
		omitted(t.Elem(), at+"[]", seen, out)
	case reflect.Struct:
		for i := range t.NumField() {
			f := t.Field(i)
			if f.Tag.Get("json") == "-" || !f.IsExported() && !f.Anonymous {
				continue
			}
			here := at + "." + f.Name
			if m := wire.OmitEmptyMistake(here, f, true); m != "" {
				*out = append(*out, m)
			}
			omitted(f.Type, here, seen, out)
		}
	}
}

// writesItself reports a type whose JSON is a method's: its fields are its own.
func writesItself(t reflect.Type) bool {
	if t.Kind() == reflect.Pointer || t.Kind() == reflect.Interface {
		return false
	}
	p := reflect.PointerTo(t)
	return p.Implements(reflect.TypeFor[json.Marshaler]()) || p.Implements(reflect.TypeFor[encoding.TextMarshaler]())
}
