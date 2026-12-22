package jwt

import (
	"encoding"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/nevindra/bites"
)

// claimsMistake walks the claims type t and every type a claim is decoded into, and says what
// encoding/json/v2 would not read as the application meant: a field with no name in its json tag,
// which would be read only from a member spelled exactly as the Go name and stay zero for any other
// spelling, and a definition v2 refuses, which would make every token a 401. It is empty for a type
// with no mistake. A type that decodes itself is not looked into.
func claimsMistake(t reflect.Type, seen map[reflect.Type]bool) string {
	if t == reflect.TypeFor[time.Duration]() {
		return "it holds a time.Duration, which has no JSON form and would make every token that has the claim a 401: read the claim into an int64 and convert it"
	}
	// An Opt and a Null decode themselves by encoding/json's rules, which match a name without
	// regard to case, so a claim of another spelling would fill the struct one holds.
	if isPresence(t) {
		return fmt.Sprintf("it holds a %s, which is not read by exact claim names: use a pointer, which is nil when the claim is absent or null", t)
	}
	if seen[t] || decodesItself(t) {
		return ""
	}
	seen[t] = true
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map:
		return claimsMistake(t.Elem(), seen)
	case reflect.Struct:
	default:
		return ""
	}
	if m := fieldMistake(t, seen); m != "" {
		return m
	}
	// json/v2 checks a struct's definition when it first decodes one (two fields of one name, a
	// struct with no exported field), so decode an empty object into it here, not in a request.
	if err := jsonv2.Unmarshal([]byte("{}"), reflect.New(t).Interface()); err != nil {
		return fmt.Sprintf("encoding/json/v2 cannot decode into %s, so every token would be a 401: %v", t, err)
	}
	return ""
}

// isPresence reports whether t is a bites.Opt or a bites.Null, known by its package and name since
// a generic type has no other mark.
func isPresence(t reflect.Type) bool {
	return t.PkgPath() == reflect.TypeFor[bites.Date]().PkgPath() &&
		(strings.HasPrefix(t.Name(), "Opt[") || strings.HasPrefix(t.Name(), "Null["))
}

// fieldMistake is claimsMistake for the fields of the struct t.
func fieldMistake(t reflect.Type, seen map[reflect.Type]bool) string {
	for i := range t.NumField() {
		f := t.Field(i)
		tag := f.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, options, _ := strings.Cut(tag, ",")
		opts := strings.Split(options, ",")
		ft := f.Type
		if ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		if f.Anonymous && name == "" && ft.Kind() == reflect.Struct {
			// Its fields are promoted into the owner, so it needs no name of its own.
			if !seen[ft] && !decodesItself(ft) {
				seen[ft] = true
				m := fieldMistake(ft, seen)
				delete(seen, ft) // a named field of the same type is probed on its own
				if m != "" {
					return m
				}
			}
			continue
		}
		if !f.IsExported() {
			continue
		}
		at := fmt.Sprintf("the field %s of %s", f.Name, t)
		switch {
		case slices.Contains(opts, "embed"):
		case name == "":
			return at + " has no json tag that names its claim, so it would be read only from a member spelled exactly " + f.Name + " and stay zero for any other: add `json:\"...\"` with the claim's name, or `json:\"-\"` to never read it"
		case slices.Contains(opts, "case:ignore"):
			return at + " has case:ignore, and a claim's name is case-sensitive (RFC 7519): drop the option and write the name as the issuer does"
		case slices.Contains(opts, "string") && !isNumber(ft) && !decodesItself(ft):
			return at + " has the string option, which encoding/json/v2 takes on a number only, so every token with the claim would be a 401: drop the option"
		}
		if m := claimsMistake(f.Type, seen); m != "" {
			return m
		}
	}
	return ""
}

// decodesItself reports whether encoding/json/v2 hands a value of t to a method of t's.
func decodesItself(t reflect.Type) bool {
	p := t
	if t.Kind() != reflect.Pointer {
		p = reflect.PointerTo(t)
	}
	return p.Implements(reflect.TypeFor[json.Unmarshaler]()) ||
		p.Implements(reflect.TypeFor[encoding.TextUnmarshaler]()) ||
		p.Implements(reflect.TypeFor[interface{ UnmarshalJSONFrom(*jsontext.Decoder) error }]())
}

func isNumber(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64:
		return true
	}
	return false
}
