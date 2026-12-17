package jsoncodec

import (
	"encoding"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"reflect"
	"strings"
	"time"
	"uuid"

	"github.com/nevindra/bites/internal/wire"
)

var (
	timeType = reflect.TypeFor[time.Time]()
	uuidType = reflect.TypeFor[uuid.UUID]()
	dateType = reflect.TypeFor[wire.Date]()
	ulidType = reflect.TypeFor[wire.ULID]()

	jsonUnmarshalerType = reflect.TypeFor[json.Unmarshaler]()
	fromUnmarshalerType = reflect.TypeFor[jsonv2.UnmarshalerFrom]()
	textUnmarshalerType = reflect.TypeFor[encoding.TextUnmarshaler]()

	jsonMarshalerType = reflect.TypeFor[json.Marshaler]()
	toMarshalerType   = reflect.TypeFor[jsonv2.MarshalerTo]()
	textMarshalerType = reflect.TypeFor[encoding.TextMarshaler]()

	rawMessageType = reflect.TypeFor[json.RawMessage]()
	jsontextValue  = reflect.TypeFor[jsontext.Value]()

	isZeroerType = reflect.TypeFor[interface{ IsZero() bool }]()
)

// hasUnmarshaler reports whether *t decodes itself (json, json/v2 or text).
func hasUnmarshaler(t reflect.Type) bool {
	p := reflect.PointerTo(t)
	return p.Implements(jsonUnmarshalerType) || p.Implements(fromUnmarshalerType) ||
		p.Implements(textUnmarshalerType)
}

// hasMarshaler reports whether t, or *t, encodes itself.
func hasMarshaler(t reflect.Type) bool {
	p := reflect.PointerTo(t)
	return p.Implements(jsonMarshalerType) || p.Implements(toMarshalerType) ||
		p.Implements(textMarshalerType)
}

func hasOwnJSON(t reflect.Type) bool { return hasUnmarshaler(t) || hasMarshaler(t) }

// Inlined reports whether the codec reads f's fields as members of the struct that embeds it:
// an embedded struct by value, with no JSON name of its own, not left out with "-", and not a
// type that reads or writes itself. The API document describes such a struct's fields where the
// codec puts them, so it asks the same question here rather than repeating the rule.
func Inlined(f reflect.StructField) bool {
	if !f.Anonymous || f.Type.Kind() != reflect.Struct {
		return false
	}
	tag := f.Tag.Get("json")
	if tag == "-" {
		return false
	}
	if name, _, _ := strings.Cut(tag, ","); name != "" {
		return false
	}
	if k, _, _, _ := wire.PresenceOf(f.Type); k != wire.None {
		return false
	}
	return !hasOwnJSON(f.Type)
}

// isByteSeq reports whether t is a []byte or a [N]byte, which v2 writes as base64 and this
// package leaves to it.
func isByteSeq(t reflect.Type) bool {
	return (t.Kind() == reflect.Slice || t.Kind() == reflect.Array) && t.Elem().Kind() == reflect.Uint8 &&
		!hasOwnJSON(t.Elem())
}

// opaque reports whether t writes (Encoding) or reads (Decoding) its own JSON in a way the API
// document cannot see, and the app has not said what it is: it has a JSON method, or a text one
// beside a JSON one, and is neither registered nor one of the two types that mean free-form
// JSON by name. A text-only type is a string and is not this case (ADR 0076). The error is a
// schema the app did give t that cannot stand (declared).
func (o Options) opaque(t reflect.Type, dir Direction) (bool, error) {
	if t == rawMessageType || t == jsontextValue || o.Undescribed || isRawJSON(t) {
		return false, nil
	}
	if _, ok, err := o.declared(t, dir); ok || err != nil {
		return false, err
	}
	if dir == Decoding {
		return hasUnmarshaler(t) && delegateKind(t, true) == KindAny, nil
	}
	return hasMarshaler(t) && delegateKind(t, false) == KindAny, nil
}

func (o Options) opaqueRefusal(path string, t reflect.Type, dir Direction) error {
	verb, methods := "encodes", "MarshalJSON"
	if dir == Decoding {
		verb, methods = "decodes", "UnmarshalJSON"
	}
	return refusal(path, "%s %s itself through its own %s, so the API document cannot see its shape and would describe it as {}: register it with JSONSchemaOf[%[4]s](JSONSchema{Type: ..., Format: ...}), or, for a type of your own, give it a method func (%[4]s) JSONSchema() JSONSchema, or state JSONSchema{Type: \"any\"} if it really is free-form JSON", t, verb, methods, t)
}

// OwnJSON reports whether t, or *t, has a json or json/v2 method in either direction, which is
// what JSONSchemaOf registers. A type with text methods alone is TextFormat's.
func OwnJSON(t reflect.Type) bool {
	p := reflect.PointerTo(t)
	return p.Implements(jsonUnmarshalerType) || p.Implements(fromUnmarshalerType) ||
		p.Implements(jsonMarshalerType) || p.Implements(toMarshalerType)
}

func isRawJSON(t reflect.Type) bool {
	_, ok := wire.RawJSONOf(t)
	return ok
}

// checkRawJSON refuses a RawJSON whose T cannot be described: the document would say less than
// the author meant. T is then compiled in the direction of the plan, so it is refused for the
// same reasons as a field of that type.
func checkRawJSON(t reflect.Type, path string) error {
	elem, ok := wire.RawJSONOf(t)
	if !ok {
		return nil
	}
	switch {
	case elem.Kind() == reflect.Interface:
		return refusal(path, "%s names no shape: an interface has none, so use json.RawMessage for any JSON", wire.PublicName(t))
	case elem.Kind() == reflect.Pointer:
		return refusal(path, "%s: null is already accepted, so name the type itself, RawJSON[%s]", wire.PublicName(t), wire.PublicName(elem.Elem()))
	case elem == rawMessageType || elem == jsontextValue || isRawJSON(elem):
		return refusal(path, "%s: T is itself free-form JSON; use json.RawMessage, or name the shape the value has", wire.PublicName(t))
	}
	return nil
}

// declared is the schema the app gave t for dir: the one it registered with JSONSchemaOf, or the
// one t states through its own JSONSchema method. It is an error, with ok false, for a method of
// the wrong signature or an invalid schema, for a type with both the method and a registration,
// and for a method on a type no method of its own writes or reads, whose fields it would hide
// (ADR 0076).
//
// The schema says what t's own methods read or write, so it holds only in a direction that has
// one. In a direction with a JSON method it is the answer; with a text method alone the value is
// a string, and the schema holds when its Type says so; with neither, the codec goes by the
// fields, and so does the document: ok is false with no error.
func (o Options) declared(t reflect.Type, dir Direction) (wire.JSONSchema, bool, error) {
	none := wire.JSONSchema{}
	reg, registered := o.JSONSchemas[t]
	m, has, err := wire.DeclaredOf(t)
	switch {
	case err != nil:
		return none, false, err
	case has && registered:
		return none, false, fmt.Errorf("%s states its schema through a JSONSchema method and is also registered with JSONSchemaOf, and a type is described one way: drop one", t)
	case has && !hasOwnJSON(t):
		return none, false, fmt.Errorf("%s has a JSONSchema method but no JSON method of its own, so its JSON is written from its fields and the method would hide them: drop the method, or give the type MarshalJSON", t)
	case !has && !registered:
		return none, false, nil
	case has:
		reg = m
	}
	decoding := dir == Decoding
	own := hasMarshaler(t)
	if decoding {
		own = hasUnmarshaler(t)
	}
	text := delegateKind(t, decoding) == KindText
	// A named string type that validates itself through UnmarshalText alone writes as a plain
	// JSON string on encode, so its string-typed JSONSchema (for example an Enum) applies to
	// responses too without forcing a boilerplate MarshalText method (ADR 0076, ADR 0123).
	if !decoding && !own && t.Kind() == reflect.String && hasUnmarshaler(t) && delegateKind(t, true) == KindText {
		own, text = true, true
	}
	switch {
	case !own:
		return none, false, nil
	case !text || reg.Type == "string" || reg.Type == "any":
		return reg, true, nil
	case OwnJSON(t):
		return none, false, nil // the schema is of the other direction's JSON method
	}
	return none, false, fmt.Errorf("%s has only text methods, so it is a string, but its JSON schema says %q: state Type \"string\"", t, reg.Type)
}
