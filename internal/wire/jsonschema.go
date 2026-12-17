package wire

import (
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unsafe"
)

// JSONSchema is the shape an app declares for a type that writes or reads its own JSON, with
// JSONSchemaOf or a JSONSchema method on the type (ADR 0076). The codec cannot see inside such a
// type, so the app says what it is once, and the API document states it wherever the type appears.
type JSONSchema struct {
	// Type is the JSON type: "string", "number", "integer", "boolean", "object" or "array", or
	// "any" for a value that is free-form JSON, described as {}. Leave empty when using Types or OneOf.
	Type string
	// Types lists several JSON Schema types the value may have ("string", "number", "integer",
	// "boolean", "object", "array" or "null"), written as an OpenAPI 3.1 type array such as
	// ["number", "string"]. The zero value (nil) uses Type or OneOf.
	Types []string
	// OneOf lists alternative schemas the value may match, written as JSON Schema "oneOf". The
	// zero value (nil) states no alternatives.
	OneOf []JSONSchema
	// Enum lists the fixed values the schema allows, written as JSON Schema "enum". Each value
	// must match Type or Types (string, integer, number, boolean or null, with no duplicates) and
	// cannot be combined with OneOf, Properties, Open, Items or Type "any". The zero value (nil)
	// states no fixed set of values.
	Enum []any
	// Format is the OpenAPI format of a "string", "number" or "integer" type.
	Format string
	// Nullable says the type's own methods can write null (or read it), so the document
	// allows null beside Type or Types (never on a request's value itself).
	Nullable bool
	// Properties are the members an "object" has, each with its own schema, in the order the
	// document lists them. Empty for an object whose members are not stated, described as a bare
	// "object". When it is set, Open says whether members beyond these may appear.
	Properties []JSONProperty
	// Open says an "object" with Properties may carry members that are not listed, which the
	// document states as additionalProperties: true, as for a type that keeps every field a client
	// sent. False states additionalProperties: false: the listed members are all there are. It is
	// only for an object with Properties.
	Open bool
	// Items is the schema of each element of an "array". Nil leaves the elements unstated.
	Items *JSONSchema
}

// JSONProperty is one named member of a JSONSchema of Type "object".
type JSONProperty struct {
	// Name is the member's name on the wire, as the type's own methods write it.
	Name string
	// Schema is the shape of its value.
	Schema JSONSchema
	// Required says a value of the type always has the member.
	Required bool
}

// JSONSchemas maps a type to the schema its author gave it with JSONSchemaOf.
type JSONSchemas map[reflect.Type]JSONSchema

// JSONTypes lists the Type values a JSONSchema may have.
var JSONTypes = []string{"string", "number", "integer", "boolean", "object", "array", "any"}

// JSONMultiTypes lists the JSON Schema type names a JSONSchema.Types slice may hold.
var JSONMultiTypes = []string{"string", "number", "integer", "boolean", "object", "array", "null"}

// Check says what is wrong with s, or nil: its own rules, then those of each property, of its
// items, and of each OneOf alternative. A message names the property by its path from s, such as
// properties "meta.tags".
func (s JSONSchema) Check() error { return s.check("", map[any]bool{}) }

// check is Check of the schema at path. above holds the Items pointers and Properties/OneOf arrays
// of the schemas s is inside, so one that points back at them is refused instead of walked for ever.
func (s JSONSchema) check(path string, above map[any]bool) error {
	at := ""
	if path != "" {
		at = " (property " + strconv.Quote(path) + ")"
	}
	cycle := errors.New("the schema holds itself through Items, Properties or OneOf, so it never ends: a JSONSchema is a tree, so write each level out, and leave the last one without Items, Properties or OneOf" + at)
	hasTypes := s.Types != nil
	hasOneOf := s.OneOf != nil
	hasEnum := s.Enum != nil
	switch {
	case s.Type != "" && hasTypes:
		return errors.New("both Type and Types are set: give Type for one type or Types for several" + at)
	case hasOneOf && (s.Type != "" || hasTypes):
		return errors.New("OneOf cannot be combined with Type or Types: state the type on each element of OneOf" + at)
	case hasOneOf:
		switch {
		case len(s.OneOf) < 2:
			return errors.New("OneOf needs at least two schemas: for one schema, write it directly" + at)
		case hasEnum:
			return errors.New("Enum belongs on an element of OneOf, not beside OneOf" + at)
		case s.Format != "":
			return errors.New("Format belongs on an element of OneOf, not beside OneOf" + at)
		case len(s.Properties) > 0 || s.Open:
			return errors.New("Properties and Open belong on an object element of OneOf, not beside OneOf" + at)
		case s.Items != nil:
			return errors.New("Items belongs on an array element of OneOf, not beside OneOf" + at)
		}
		key := unsafe.SliceData(s.OneOf)
		if above[key] {
			return cycle
		}
		above[key] = true
		defer delete(above, key)
		for i, sub := range s.OneOf {
			elem := "oneOf[" + strconv.Itoa(i) + "]"
			if path != "" {
				elem = path + "." + elem
			}
			if err := sub.check(elem, above); err != nil {
				return err
			}
		}
		return nil
	case hasTypes:
		if len(s.Types) < 2 {
			return errors.New("Types needs at least two types: for one type, set Type instead" + at)
		}
		seen := make(map[string]bool, len(s.Types))
		var hasScalar, hasObject, hasArray, hasNull bool
		for _, t := range s.Types {
			if !slices.Contains(JSONMultiTypes, t) {
				return fmt.Errorf("Types contains %q, which is not a JSON Schema type: give one of %s%s", t, strings.Join(JSONMultiTypes, ", "), at)
			}
			if seen[t] {
				return fmt.Errorf("Types lists %q twice: list each JSON Schema type once%s", t, at)
			}
			seen[t] = true
			switch t {
			case "string", "number", "integer":
				hasScalar = true
			case "object":
				hasObject = true
			case "array":
				hasArray = true
			case "null":
				hasNull = true
			}
		}
		switch {
		case s.Nullable && hasNull:
			return errors.New(`Types already includes "null": drop Nullable` + at)
		case s.Format != "" && !hasScalar:
			return errors.New("a format belongs to a string, number or integer, and Types has none of them" + at)
		case (len(s.Properties) > 0 || s.Open) && !hasObject:
			return errors.New(`Properties and Open belong to an object, and Types does not include "object"` + at)
		case s.Open && len(s.Properties) == 0:
			return errors.New("Open is set but there are no Properties: Open says an object with Properties has members beyond them; for an object whose members are not stated, give Type \"object\" alone" + at)
		case s.Items != nil && !hasArray:
			return errors.New(`Items belongs to an array, and Types does not include "array"` + at)
		case hasEnum && (len(s.Properties) > 0 || s.Open || s.Items != nil):
			return errors.New("Enum cannot be combined with Properties, Open or Items" + at)
		}
		if hasEnum {
			if err := checkEnum(s.Enum, "", s.Types, seen, s.Nullable, at); err != nil {
				return err
			}
		}
	default:
		switch {
		case !slices.Contains(JSONTypes, s.Type):
			return errors.New("the type is " + strconv.Quote(s.Type) + ", which is not a JSON type: give one of " + strings.Join(JSONTypes, ", ") + at)
		case s.Format != "" && s.Type != "string" && s.Type != "number" && s.Type != "integer":
			return errors.New("a format belongs to a string, number or integer, and the type is " + strconv.Quote(s.Type) + at)
		case s.Type == "any" && s.Nullable:
			return errors.New("a free-form value already admits null: drop Nullable" + at)
		case (len(s.Properties) > 0 || s.Open) && s.Type != "object":
			return errors.New("Properties and Open belong to an object, and the type is " + strconv.Quote(s.Type) + at)
		case s.Open && len(s.Properties) == 0:
			return errors.New("Open is set but there are no Properties: Open says an object with Properties has members beyond them; for an object whose members are not stated, give Type \"object\" alone" + at)
		case s.Items != nil && s.Type != "array":
			return errors.New("Items belongs to an array, and the type is " + strconv.Quote(s.Type) + at)
		case hasEnum && s.Type == "any":
			return errors.New(`Enum cannot be combined with Type "any": set Type or Types to the JSON type of the values` + at)
		case hasEnum && (s.Type == "object" || s.Type == "array"):
			return errors.New("Enum belongs to a string, integer, number or boolean type, and the type is " + strconv.Quote(s.Type) + at)
		}
		if hasEnum {
			if err := checkEnum(s.Enum, s.Type, nil, nil, s.Nullable, at); err != nil {
				return err
			}
		}
	}
	if len(s.Properties) > 0 {
		key := unsafe.SliceData(s.Properties)
		if above[key] {
			return cycle
		}
		above[key] = true
		defer delete(above, key)
	}
	seen := map[string]bool{}
	for _, p := range s.Properties {
		name := p.Name
		if path != "" {
			name = path + "." + p.Name
		}
		switch {
		case p.Name == "":
			return errors.New("a property has no Name: give the member's name on the wire" + at)
		case seen[p.Name]:
			return fmt.Errorf("the property %q is listed twice%s", p.Name, at)
		}
		seen[p.Name] = true
		if err := p.Schema.check(name, above); err != nil {
			return err
		}
	}
	if s.Items != nil {
		item := "[]"
		if path != "" {
			item = path + "[]"
		}
		if above[s.Items] {
			return cycle
		}
		above[s.Items] = true
		defer delete(above, s.Items)
		return s.Items.check(item, above)
	}
	return nil
}

// SchemaMethodName is the method a type may have to state its own schema.
const SchemaMethodName = "JSONSchema"

// DeclaredOf returns the schema t states through its own JSONSchema method, and whether it has
// the method. The method is called on a zero value, once, at Registration, so it must not depend
// on the value. An error says the method has the wrong signature or states a schema that is
// not valid, so that the mistake is refused instead of ignored.
//
// A nil, pointer or interface type states none: a pointer's method set holds its element's value
// methods, which cannot be called on a nil pointer, so a caller asks about the element.
func DeclaredOf(t reflect.Type) (schema JSONSchema, has bool, err error) {
	if t == nil || t.Kind() == reflect.Pointer || t.Kind() == reflect.Interface {
		return JSONSchema{}, false, nil
	}
	m, ok := t.MethodByName(SchemaMethodName)
	recvIsPtr := false
	if !ok {
		m, ok = reflect.PointerTo(t).MethodByName(SchemaMethodName)
		recvIsPtr = true
	}
	if !ok {
		return JSONSchema{}, false, nil
	}
	if mt := m.Type; mt.NumIn() != 1 || mt.NumOut() != 1 || !isSchemaType(mt.Out(0)) {
		return JSONSchema{}, true, fmt.Errorf("%s has a JSONSchema method that is not func() bites.JSONSchema, so it would never be read: change its signature to return the shape its own JSON methods write, or rename it", t)
	}
	recv := reflect.New(t)
	if !recvIsPtr {
		recv = recv.Elem()
	}
	// A method promoted from an embedded nil pointer panics on the zero value.
	defer func() {
		if r := recover(); r != nil {
			schema, has, err = JSONSchema{}, true, fmt.Errorf("the JSONSchema method of %s panics on a zero value (%v): it is called once, at Registration, so return the schema without reading the receiver", t, r)
		}
	}()
	s := SchemaFrom(m.Func.Call([]reflect.Value{recv})[0])
	if err := s.Check(); err != nil {
		return JSONSchema{}, true, fmt.Errorf("the JSONSchema method of %s states a schema that is not valid: %w", t, err)
	}
	return s, true, nil
}

// isSchemaType reports whether t is the root package's JSONSchema or this package's twin of it.
func isSchemaType(t reflect.Type) bool {
	return t == reflect.TypeFor[JSONSchema]() || (t.PkgPath() == PublicPath && t.Name() == "JSONSchema" && t.Kind() == reflect.Struct)
}

// SchemaFrom copies a value of the root package's JSONSchema, or of this package's own, into this
// package's, member by member and by name: the two declare the same exported fields, and the
// root's Properties and Items hold the root's types, which this package cannot name. It runs at
// Registration only. A schema that holds itself is copied as one that holds itself, for Check to
// refuse.
func SchemaFrom(v reflect.Value) JSONSchema { return schemaFrom(v, map[schemaPart]reflect.Value{}) }

// schemaPart is an Items pointer (kind 0), a Properties slice (kind 1) or a OneOf slice (kind 2).
type schemaPart struct {
	kind uint8
	p    uintptr
	n    int
}

// schemaFrom is SchemaFrom; copied holds the copy of each part already met.
func schemaFrom(v reflect.Value, copied map[schemaPart]reflect.Value) JSONSchema {
	if s, ok := v.Interface().(JSONSchema); ok {
		return s
	}
	s := JSONSchema{
		Type:     v.FieldByName("Type").String(),
		Format:   v.FieldByName("Format").String(),
		Nullable: v.FieldByName("Nullable").Bool(),
		Open:     v.FieldByName("Open").Bool(),
	}
	if ts := v.FieldByName("Types"); ts.IsValid() && !ts.IsNil() {
		s.Types = make([]string, ts.Len())
		for i := range ts.Len() {
			s.Types[i] = ts.Index(i).String()
		}
	}
	if enum := v.FieldByName("Enum"); enum.IsValid() && !enum.IsNil() {
		s.Enum = make([]any, enum.Len())
		for i := range enum.Len() {
			raw := enum.Index(i).Interface()
			if val, _, _, ok := normalizeEnumValue(raw); ok {
				s.Enum[i] = val
			} else {
				s.Enum[i] = raw
			}
		}
	}
	if oneOf := v.FieldByName("OneOf"); oneOf.IsValid() && !oneOf.IsNil() {
		if oneOf.Len() == 0 {
			s.OneOf = []JSONSchema{}
		} else {
			key := schemaPart{2, oneOf.Pointer(), oneOf.Len()}
			if done, ok := copied[key]; ok {
				s.OneOf = done.Interface().([]JSONSchema)
			} else {
				s.OneOf = make([]JSONSchema, oneOf.Len())
				copied[key] = reflect.ValueOf(s.OneOf)
				for i := range oneOf.Len() {
					s.OneOf[i] = schemaFrom(oneOf.Index(i), copied)
				}
			}
		}
	}
	if props := v.FieldByName("Properties"); props.Len() > 0 {
		key := schemaPart{1, props.Pointer(), props.Len()}
		if done, ok := copied[key]; ok {
			s.Properties = done.Interface().([]JSONProperty)
		} else {
			s.Properties = make([]JSONProperty, props.Len())
			copied[key] = reflect.ValueOf(s.Properties)
			for i := range props.Len() {
				p := props.Index(i)
				s.Properties[i] = JSONProperty{Name: p.FieldByName("Name").String(), Schema: schemaFrom(p.FieldByName("Schema"), copied), Required: p.FieldByName("Required").Bool()}
			}
		}
	}
	if items := v.FieldByName("Items"); !items.IsNil() {
		key := schemaPart{0, items.Pointer(), -1}
		if done, ok := copied[key]; ok {
			s.Items = done.Interface().(*JSONSchema)
		} else {
			s.Items = new(JSONSchema)
			copied[key] = reflect.ValueOf(s.Items)
			*s.Items = schemaFrom(items.Elem(), copied)
		}
	}
	return s
}

type (
	enumNullKey  struct{}
	enumBoolKey  bool
	enumStrKey   string
	enumIntKey   int64
	enumUintKey  uint64
	enumFloatKey float64
)

// normalizeEnumValue turns a Go scalar (including a named scalar type such as type Theme string)
// into its canonical JSON scalar value, JSON Schema type name, and comparable duplicate key.
func normalizeEnumValue(v any) (val any, jsonType string, key any, ok bool) {
	if v == nil {
		return nil, "null", enumNullKey{}, true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.String:
		s := rv.String()
		return s, "string", enumStrKey(s), true
	case reflect.Bool:
		b := rv.Bool()
		return b, "boolean", enumBoolKey(b), true
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n := rv.Int()
		return n, "integer", enumIntKey(n), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		u := rv.Uint()
		if u <= math.MaxInt64 {
			n := int64(u)
			return n, "integer", enumIntKey(n), true
		}
		return u, "integer", enumUintKey(u), true
	case reflect.Float32, reflect.Float64:
		f := rv.Float()
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, "invalid-float", nil, false
		}
		if f == 0 {
			f = 0
		}
		if f >= -9223372036854775808.0 && f < 9223372036854775808.0 && math.Trunc(f) == f {
			return f, "number", enumIntKey(int64(f)), true
		}
		return f, "number", enumFloatKey(f), true
	}
	return nil, "", nil, false
}

// NormalizeEnum returns a copy of enum with every named Go scalar normalized to its underlying
// JSON scalar value (string, bool, int64, uint64, float64 or nil).
func NormalizeEnum(enum []any) []any {
	out := make([]any, len(enum))
	for i, e := range enum {
		if val, _, _, ok := normalizeEnumValue(e); ok {
			out[i] = val
		} else {
			out[i] = e
		}
	}
	return out
}

func showEnumVal(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case string:
		return strconv.Quote(x)
	case bool:
		return strconv.FormatBool(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case uint64:
		return strconv.FormatUint(x, 10)
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	}
	return fmt.Sprint(v)
}

func checkEnum(enum []any, singleType string, multiTypes []string, multiSeen map[string]bool, nullable bool, at string) error {
	if len(enum) == 0 {
		return errors.New("Enum is empty: list at least one allowed value, or leave Enum nil" + at)
	}
	seen := make(map[any]bool, len(enum))
	for i, e := range enum {
		val, jt, key, ok := normalizeEnumValue(e)
		if !ok {
			if jt == "invalid-float" {
				return fmt.Errorf("Enum[%d] is %v, which is not a JSON number: give a finite number%s", i, e, at)
			}
			return fmt.Errorf("Enum[%d] has Go type %T, which is not a JSON scalar: give a string, integer, number, boolean or nil%s", i, e, at)
		}
		if jt == "null" {
			if nullable {
				return errors.New("Enum lists nil, which Nullable already adds: drop nil from Enum" + at)
			}
			if multiSeen == nil {
				return fmt.Errorf("Enum[%d] is nil, which does not match type %q: drop nil, or set Nullable%s", i, singleType, at)
			}
			if !multiSeen["null"] {
				return fmt.Errorf("Enum[%d] is nil, and Types (%s) does not include \"null\"%s", i, strings.Join(multiTypes, ", "), at)
			}
		} else if multiSeen != nil {
			matched := multiSeen[jt] || (jt == "integer" && multiSeen["number"])
			if !matched {
				return fmt.Errorf("Enum[%d] (%s) is a JSON %s, which is not in Types (%s)%s", i, showEnumVal(val), jt, strings.Join(multiTypes, ", "), at)
			}
		} else {
			matched := jt == singleType || (jt == "integer" && singleType == "number")
			if !matched {
				return fmt.Errorf("Enum[%d] (%s) is a JSON %s, and the type is %q%s", i, showEnumVal(val), jt, singleType, at)
			}
		}
		if seen[key] {
			return fmt.Errorf("Enum lists %s twice: list each allowed value once%s", showEnumVal(val), at)
		}
		seen[key] = true
	}
	return nil
}

// AppendJSONSchemaKey appends a canonical, injective fingerprint of s to b for cache keys.
func AppendJSONSchemaKey(b *strings.Builder, s JSONSchema) {
	b.WriteByte('{')
	b.WriteString(s.Type)
	b.WriteByte('|')
	for i, t := range s.Types {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(t)
	}
	b.WriteByte('|')
	b.WriteString(s.Format)
	b.WriteByte('|')
	if s.Nullable {
		b.WriteByte('N')
	}
	if s.Open {
		b.WriteByte('O')
	}
	b.WriteByte('|')
	for i, e := range s.Enum {
		if i > 0 {
			b.WriteByte(',')
		}
		val, _, _, ok := normalizeEnumValue(e)
		if !ok {
			b.WriteByte('?')
			b.WriteString(fmt.Sprint(e))
			continue
		}
		switch x := val.(type) {
		case nil:
			b.WriteByte('N')
		case bool:
			if x {
				b.WriteString("B1")
			} else {
				b.WriteString("B0")
			}
		case string:
			b.WriteByte('S')
			b.WriteString(strconv.Quote(x))
		case int64:
			b.WriteByte('I')
			b.WriteString(strconv.FormatInt(x, 10))
		case uint64:
			b.WriteByte('U')
			b.WriteString(strconv.FormatUint(x, 10))
		case float64:
			b.WriteByte('F')
			b.WriteString(strconv.FormatUint(math.Float64bits(x), 16))
		}
	}
	b.WriteByte('|')
	for _, p := range s.Properties {
		b.WriteString(p.Name)
		if p.Required {
			b.WriteByte('!')
		}
		b.WriteByte(':')
		AppendJSONSchemaKey(b, p.Schema)
		b.WriteByte(',')
	}
	b.WriteByte('|')
	if s.Items != nil {
		AppendJSONSchemaKey(b, *s.Items)
	}
	b.WriteByte('|')
	for _, o := range s.OneOf {
		AppendJSONSchemaKey(b, o)
		b.WriteByte(',')
	}
	b.WriteByte('}')
}
