// Package roundtrip says whether encoding/json/v2 reads back what it writes of a type, for the
// values bites keeps as JSON and reads again later: a session, a sealed value and the
// arguments of a job.
package roundtrip

import (
	"encoding"
	"encoding/json"
	"encoding/json/jsontext"
	"reflect"
	"time"

	"github.com/nevindra/bites/internal/wire"
)

// Mistake is the first part of t that would not be read back as it was written, as "Login.role: ...
// : what to change", and "" when there is none. name is what t is called in the message. A type
// that decodes itself (UnmarshalJSON, UnmarshalJSONFrom, UnmarshalText) is not looked into.
func Mistake(t reflect.Type, name string) string {
	return walk(t, name, map[reflect.Type]bool{})
}

func walk(t reflect.Type, at string, seen map[reflect.Type]bool) string {
	switch {
	case masked(t):
		return at + " is a " + t.String() + ", which writes itself as a mask and not as its value, so the value is lost: keep the text in a string"
	case t == reflect.TypeFor[time.Duration]():
		return at + " is a time.Duration, which has no JSON form: keep an int64 of seconds and convert it"
	}
	if k, elem, _, _ := wire.PresenceOf(t); k != wire.None {
		return walk(elem, at, seen) // an Opt and a Null read back whatever the value they hold does
	}
	if t.Kind() == reflect.Interface {
		return at + " is an interface (" + t.String() + "), which JSON cannot read back as the type it was: use a concrete type, or json.RawMessage for a value you decode yourself"
	}
	if decodesItself(t) || seen[t] {
		return ""
	}
	seen[t] = true
	switch t.Kind() {
	case reflect.Chan, reflect.Func, reflect.Complex64, reflect.Complex128, reflect.UnsafePointer:
		return at + " is a " + t.Kind().String() + ", which has no JSON form: drop it, or tag it json:\"-\""
	case reflect.Pointer:
		return walk(t.Elem(), at, seen)
	case reflect.Slice, reflect.Array:
		return walk(t.Elem(), at+"[]", seen)
	case reflect.Map:
		if m := keyMistake(t.Key(), at); m != "" {
			return m
		}
		return walk(t.Elem(), at+"[]", seen)
	case reflect.Struct:
		return fields(t, at, seen)
	}
	return ""
}

func fields(t reflect.Type, at string, seen map[reflect.Type]bool) string {
	for i := range t.NumField() {
		f := t.Field(i)
		tag := f.Tag.Get("json")
		// A blank field and a field of no size hold nothing to lose.
		if tag == "-" || f.Name == "_" || !f.IsExported() && f.Type.Size() == 0 {
			continue
		}
		here := at + "." + f.Name
		ft := f.Type
		if ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		if f.Anonymous && ft.Kind() == reflect.Struct && (tag == "" || tag[0] == ',') && !decodesItself(ft) {
			// Its fields are promoted into the owner, an unexported struct's too.
			if f.Type.Kind() == reflect.Pointer && !f.IsExported() {
				return here + " embeds a pointer to an unexported struct, which cannot be made when it is read: embed " + ft.Name() + " by value"
			}
			if seen[ft] {
				continue
			}
			seen[ft] = true
			if m := fields(ft, here, seen); m != "" {
				return m
			}
			continue
		}
		if !f.IsExported() {
			return here + " is unexported, so it is not written and reads back empty: export it, or tag it json:\"-\" to leave it out on purpose"
		}
		if m := walk(f.Type, here, seen); m != "" {
			return m
		}
		if m := wire.OmitEmptyMistake(here, f, true); m != "" {
			return m
		}
	}
	return ""
}

// keyMistake is Mistake for the key of a map: a JSON object's names are strings, which json/v2
// makes of a string, a number, a byte array and a type that writes itself as text.
func keyMistake(k reflect.Type, at string) string {
	if decodesItself(k) {
		return ""
	}
	switch k.Kind() {
	case reflect.String, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64:
		return ""
	case reflect.Array:
		if k.Elem().Kind() == reflect.Uint8 {
			return ""
		}
	}
	return at + " has keys of " + k.String() + ", which are not JSON object names: key the map by a string or a number"
}

// masked reports whether t is bites.Secret or bites.Key, which never write their value.
func masked(t reflect.Type) bool {
	return t.PkgPath() == "github.com/nevindra/bites" && (t.Name() == "Secret" || t.Name() == "Key")
}

func decodesItself(t reflect.Type) bool {
	p := t
	if t.Kind() != reflect.Pointer {
		p = reflect.PointerTo(t)
	}
	return p.Implements(reflect.TypeFor[json.Unmarshaler]()) ||
		p.Implements(reflect.TypeFor[encoding.TextUnmarshaler]()) ||
		p.Implements(reflect.TypeFor[interface{ UnmarshalJSONFrom(*jsontext.Decoder) error }]())
}
