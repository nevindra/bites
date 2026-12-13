package bites

import (
	"reflect"

	"github.com/nevindra/bites/internal/wire"
)

// JSONSchema is the shape of a type that writes or reads its own JSON, declared once with
// JSONSchemaOf or, for a type of the app's own, by a method func() JSONSchema named JSONSchema
// on the type (ADR 0076). The codec cannot see inside such a type, so the app says what it is once
// and the API document states it wherever the type appears. The type's own methods still decide
// what is valid: the schema states and does not enforce. The zero JSONSchema has no Type and is
// refused by Check.
type JSONSchema struct {
	// Type is the JSON type: "string", "number", "integer", "boolean", "object" or "array", or
	// "any" for a value that is free-form JSON, described as {}.
	Type string
	// Format is the OpenAPI format of a "string", "number" or "integer" type. Empty states none.
	Format string
	// Nullable says the type's own methods can write null (or read it), so the document allows
	// null beside Type: in a response, and on a member or an element nested in a request's value
	// (never on the value itself, where a null is refused before the type's method is asked).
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

// Check returns what is wrong with s, or nil: the same rules a schema given by JSONSchemaOf or a
// JSONSchema method is held to at Registration, for a program that builds a schema. A message names a property by its path
// from s, such as properties "meta.tags".
func (s JSONSchema) Check() error { return s.wire().Check() }

// wire is s as the codec and the API document read it.
func (s JSONSchema) wire() wire.JSONSchema { return wire.SchemaFrom(reflect.ValueOf(s)) }
