package wire

import (
	"errors"
	"fmt"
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
	// "any" for a value that is free-form JSON, described as {}.
	Type string
	// Format is the OpenAPI format of a "string", "number" or "integer" type.
	Format string
	// Nullable says the type's own methods can write null (or read it), so the document
	// allows null beside Type (never on a request's value itself).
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

// Check says what is wrong with s, or nil: its own rules, then those of each property and of its
// items. A message names the property by its path from s, such as properties "meta.tags".
func (s JSONSchema) Check() error { return s.check("", map[any]bool{}) }

// check is Check of the schema at path. above holds the Items pointers and Properties arrays of the
// schemas s is inside, so one that points back at them is refused instead of walked for ever.
func (s JSONSchema) check(path string, above map[any]bool) error {
	at := ""
	if path != "" {
		at = " (property " + strconv.Quote(path) + ")"
	}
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
	}
	cycle := errors.New("the schema holds itself through Items or Properties, so it never ends: a JSONSchema is a tree, so write each level out, and leave the last one without Items or Properties" + at)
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

// schemaPart is an Items pointer (n is -1) or a Properties array of the schema being copied.
type schemaPart struct {
	p uintptr
	n int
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
	if props := v.FieldByName("Properties"); props.Len() > 0 {
		key := schemaPart{props.Pointer(), props.Len()}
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
		key := schemaPart{items.Pointer(), -1}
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
