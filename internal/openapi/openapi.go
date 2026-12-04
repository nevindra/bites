// Package openapi turns a Go type into a JSON Schema 2020-12 schema, the dialect of OpenAPI
// 3.1, at Registration (ADR 0020). It is a pure function of the type and the naming policy
// and does not know about routes, parameters or responses: those are the document's job.
//
// It does not walk structs itself. Field lists, wire names, presence, enums and the
// classification of every type come from jsoncodec.Describe, which reads the same code the
// codec's decoder and encoder are compiled from, so the schema cannot name a field the wire
// does not carry. The root type is also compiled by the codec first, so a type the codec
// refuses is refused here with the codec's own message.
//
// Named structs and enums become components, so a repeated or recursive type is one schema and
// a $ref. A Registry collects them and names them when asked, once every type is known, so the
// names do not depend on the order types were added in.
package openapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/nevindra/bites/internal/jsoncodec"
	"github.com/nevindra/bites/internal/wire"
)

// Mode says which way a value travels, because the codec's two plans accept different types
// and a response field can be left out for reasons a request field cannot.
type Mode uint8

const (
	// Request is a body or section a client sends. Unknown members are refused, which the
	// schema states with additionalProperties: false.
	Request Mode = iota + 1
	// RequestOpen is a Request whose route accepts unknown members (the codec's AllowUnknown).
	RequestOpen
	// Response is a value a handler returns. A field with omitempty or omitzero is not
	// required, a pointer is nullable.
	Response
)

func (m Mode) String() string {
	switch m {
	case Request:
		return "Request"
	case RequestOpen:
		return "RequestOpen"
	case Response:
		return "Response"
	}
	return "Mode(" + strconv.Itoa(int(m)) + ")"
}

func (m Mode) dir() jsoncodec.Direction {
	if m == Response {
		return jsoncodec.Encoding
	}
	return jsoncodec.Decoding
}

// Schema is one JSON Schema object. Maps marshal with sorted keys, so a Schema is
// deterministic bytes. A Schema from Registry.Schema may hold references to components that
// are not named yet; pass it through Registry.Resolve before it goes into a document.
type Schema = map[string]any

// Options configure a Registry.
type Options struct {
	// Names is the app's naming policy (ADR 0011). Nil means wire.SnakeCase.
	Names wire.Policy
	// Body, when set, is asked about the root type of every Schema call and may return the
	// type to describe instead. The app uses it to see through Raw[T] (ADR 0044), which this
	// package cannot import.
	Body func(reflect.Type) (reflect.Type, bool)
	// Descriptions, when set, is asked about every struct type and returns its field
	// descriptions by Go field name (ADR 0020). A name that is not a wire field of the struct
	// is a *DescriptionError, so a description cannot outlive its field.
	Descriptions func(reflect.Type) map[string]string
	// DeprecatedFields, when set, is asked about every struct type and returns the Go names of the
	// fields to mark deprecated (ADR 0020). A name that is not a wire field of the struct is a
	// *DescriptionError with Method "DeprecatedFields".
	DeprecatedFields func(reflect.Type) []string
	// Namer, when set, is asked once for each type that becomes a component, with its package
	// path and its default short name, and returns the component name or "" to keep the
	// default rules (names.go). The per-mode suffixes are added after it.
	Namer func(pkgPath, name string) string
	// Formats is the app's TextFormat registrations: a type listed here is described as a
	// string with the format given.
	Formats wire.Formats
	// JSONSchemas is the app's JSONSchemaOf registrations: a type listed here is described
	// as the schema given.
	JSONSchemas wire.JSONSchemas
	// Files, when set, reports the types that are a file of a multipart form (ADR 0044): each is
	// described as {"type": "string", "format": "binary"}.
	Files func(reflect.Type) bool
}

// DescriptionError is a field description that names a field its struct does not have on the
// wire.
type DescriptionError struct {
	Type   reflect.Type
	Method string // the method that names the field; empty means Descriptions
	Name   string
	Fields []string // the Go names of the wire fields, in wire order
}

func (e *DescriptionError) Error() string {
	label := e.Type.Name()
	if label == "" {
		label = e.Type.String()
	}
	method := e.Method
	if method == "" {
		method = "Descriptions"
	}
	return fmt.Sprintf("%s.%s names %s, which is not a field of %s on the wire (its fields: %s)", label, method, e.Name, label, strings.Join(e.Fields, ", "))
}

// Media types a request body is described with.
const (
	MediaJSON      = "application/json"
	MediaForm      = "application/x-www-form-urlencoded"
	MediaMultipart = "multipart/form-data"
)

// BodySchema describes the JSON Body section of a route's Input (application/json). m is Request
// or RequestOpen.
//
// input is the Input struct that holds the Body. When the body's type is an anonymous struct and
// the Input is named, the struct becomes a component called after the Input, Body appended
// (CreateUser's is CreateUserBody). Two Inputs that write the same anonymous struct hold one Go
// type, and a component named after one of them would name the other's body wrongly (an update's
// body called CreateRoomBody), so such a struct is written in place in each operation, where a
// client generator names it after the operation.
func (r *Registry) BodySchema(t reflect.Type, m Mode, input reflect.Type, docs *SectionDocs) (Schema, error) {
	if r.opt.Body != nil {
		if bt, ok := r.opt.Body(t); ok {
			t = bt
		}
	}
	return r.sectionSchema(t, m, input, "Body", docs)
}

// FormSchema describes the Form section of a route's Input, sent as MediaForm or, when it holds a
// file, as multipart/form-data (ADR 0044): an object with the same properties and rules as the
// JSON body of the same struct (a list is repeated keys, which is how OpenAPI's form style reads
// an array, and a file is a string with format binary). An anonymous struct is named after the
// Input as BodySchema names one, Form appended (UploadFile's is UploadFileForm).
func (r *Registry) FormSchema(t reflect.Type, m Mode, input reflect.Type, docs *SectionDocs) (Schema, error) {
	return r.sectionSchema(t, m, input, "Form", docs)
}

// SectionDocs are what the Input's own Descriptions and DeprecatedFields say about the fields of an
// anonymous Body or Form struct, which has no type to carry a method of its own (ADR 0020): keys are
// the dotted Go names of the fields from the section's struct ("Title", "Inner.N"), where the
// Input wrote "Body.Title" and "Body.Inner.N". A key that is not a wire field of the section's
// unnamed structs is a *DocKeyError; a named struct inside describes its own fields.
type SectionDocs struct {
	Descriptions map[string]string
	Deprecated   map[string]bool
}

func (d *SectionDocs) empty() bool { return d == nil || len(d.Descriptions)+len(d.Deprecated) == 0 }

// fingerprint tells two sets of docs apart, so that one anonymous struct that two Inputs describe
// in different words is two components, not the first one's.
func (d *SectionDocs) fingerprint() string {
	if d.empty() {
		return ""
	}
	var b strings.Builder
	for _, k := range slices.Sorted(maps.Keys(d.Descriptions)) {
		fmt.Fprintf(&b, "d%q=%q;", k, d.Descriptions[k])
	}
	for _, k := range slices.Sorted(maps.Keys(d.Deprecated)) {
		fmt.Fprintf(&b, "x%q;", k)
	}
	return b.String()
}

// DocKeyError is a key of SectionDocs that names no wire field of the section's unnamed structs.
type DocKeyError struct {
	Method string   // Descriptions or DeprecatedFields
	Key    string   // the dotted name, from the section's struct
	Fields []string // the dotted names of the wire fields an unnamed struct of the section has
}

func (e *DocKeyError) Error() string {
	return fmt.Sprintf("%s names %s, which is not a field of the section on the wire (its fields: %s)", e.Method, e.Key, strings.Join(e.Fields, ", "))
}

func (r *Registry) sectionSchema(t reflect.Type, m Mode, input reflect.Type, suffix string, docs *SectionDocs) (Schema, error) {
	if t.Kind() == reflect.Struct && t.Name() == "" && input != nil && input.Name() != "" {
		id := ident{pkg: input.PkgPath(), name: shortName(input) + suffix}
		prev, ok := r.anon[t]
		if ok && prev != id {
			r.shared[t] = true
			r.final = nil
		}
		if !ok || id.name < prev.name {
			r.anon[t] = id
			r.final = nil
		}
	}
	s, err := r.schema(t, m, suffix == "Form", docs)
	var ee *ExampleError
	if err != nil && t.Name() == "" && input != nil && input.Name() != "" && errors.As(err, &ee) && strings.HasPrefix(ee.Field, t.String()+".") {
		// An anonymous section's member is named from the Input, as every other refusal names it.
		ee.Field = shortName(input) + "." + suffix + ee.Field[len(t.String()):]
	}
	return s, err
}

// key is one component: a type in a mode, or, with v set, the variant of the tagged union t whose
// tag is v, which the document names as a component of its own (ADR 0083).
type key struct {
	t reflect.Type
	m Mode
	v string
	d string // the fingerprint of the SectionDocs an anonymous Body or Form was described with
}

type entry struct {
	k      key
	schema Schema
	forced bool // a named non-struct type that refers to itself
	done   bool
}

// Registry collects the components of the schemas built through it. It is not safe for
// concurrent use: Registration is single-threaded.
type Registry struct {
	opt     Options
	entries map[key]*entry
	named   map[key]*entry // components, a subset of entries
	final   *finalized
	anon    map[reflect.Type]ident // anonymous structs given a component name
	shared  map[reflect.Type]bool  // anonymous Bodies of several Inputs, written in place
}

// New returns an empty Registry.
func New(o Options) *Registry {
	if o.Names == nil {
		o.Names = wire.SnakeCase
	}
	return &Registry{opt: o, entries: map[key]*entry{}, named: map[key]*entry{}, anon: map[reflect.Type]ident{}, shared: map[reflect.Type]bool{}}
}

func (r *Registry) codecOptions(m Mode) jsoncodec.Options {
	return jsoncodec.Options{Names: r.opt.Names, AllowUnknown: m == RequestOpen, Formats: r.opt.Formats, JSONSchemas: r.opt.JSONSchemas, Binary: r.opt.Files}
}

// Schema returns the schema of t for mode m. The codec compiles t first: whatever it refuses
// is returned as its error, unchanged. Components the schema needs are added to the Registry.
func (r *Registry) Schema(t reflect.Type, m Mode) (Schema, error) {
	return r.schema(t, m, false, nil)
}

// schema is Schema for a Body (form false) or a Form (form true), whose members' rule tags are
// read as a Form member's.
func (r *Registry) schema(t reflect.Type, m Mode, form bool, docs *SectionDocs) (Schema, error) {
	if r.opt.Body != nil {
		if bt, ok := r.opt.Body(t); ok {
			t = bt
		}
	}
	o := r.codecOptions(m)
	o.Form = form
	var err error
	if m == Response {
		_, err = jsoncodec.CompileEncoder(t, o)
	} else {
		_, err = jsoncodec.CompileDecoder(t, o)
	}
	if err != nil {
		return nil, err
	}
	r.final = nil
	g := &gen{r: r, m: m, o: o, building: map[key]*entry{}}
	if !docs.empty() {
		g.docs, g.docRoot, g.docUsed = docs, t, map[string]bool{}
	}
	sch, err := g.schema(t)
	if err != nil {
		return nil, err
	}
	if g.docs != nil {
		if err := g.unusedDocs(); err != nil {
			return nil, err
		}
	}
	return sch, nil
}

type gen struct {
	r        *Registry
	m        Mode
	o        jsoncodec.Options
	building map[key]*entry

	// docs are the descriptions of the fields of the unnamed structs of a Body or Form (SectionDocs);
	// path is the dotted name of the struct being described from the section's, and docSeen the dotted
	// names of the wire fields of those structs, for a refusal that lists them.
	docs    *SectionDocs
	docRoot reflect.Type
	path    string
	docUsed map[string]bool
	docSeen []string
}

// unusedDocs is the refusal of the first key of the docs that named no wire field of an unnamed struct.
func (g *gen) unusedDocs() error {
	if len(g.docSeen) == 0 {
		return nil // the section's component was built by an earlier route of the same Input, which checked the keys
	}
	for _, c := range []struct {
		method string
		keys   []string
	}{{"Descriptions", slices.Sorted(maps.Keys(g.docs.Descriptions))}, {"DeprecatedFields", slices.Sorted(maps.Keys(g.docs.Deprecated))}} {
		for _, k := range c.keys {
			if !g.docUsed[c.method+"\x00"+k] {
				return &DocKeyError{Method: c.method, Key: k, Fields: g.docSeen}
			}
		}
	}
	return nil
}

// refTo stands for "#/components/schemas/<name>" until the names are known.
type refTo struct{ k key }

func (g *gen) ref(k key) Schema { return Schema{"$ref": refTo{k}} }

// schema describes t.
func (g *gen) schema(t reflect.Type) (Schema, error) {
	sh, err := jsoncodec.Describe(t, g.o, g.m.dir())
	if err != nil {
		return nil, err
	}
	k := key{t: t, m: g.m}
	if g.docs != nil && t == g.docRoot {
		k.d = g.docs.fingerprint()
	}
	_, isAnon := g.r.anon[t]
	named := t.Name() != "" || isAnon
	switch sh.Kind {
	case jsoncodec.KindOpt, jsoncodec.KindNull, jsoncodec.KindPtr:
		inner, err := g.schema(sh.Elem)
		if err != nil {
			return nil, err
		}
		if sh.Kind == jsoncodec.KindOpt {
			return inner, nil
		}
		return nullable(inner), nil
	case jsoncodec.KindRaw:
		// Any JSON, null included, that the app says has the shape of Elem (ADR 0084).
		inner, err := g.schema(sh.Elem)
		if err != nil {
			return nil, err
		}
		return nullable(inner), nil
	case jsoncodec.KindStruct, jsoncodec.KindEnum, jsoncodec.KindUnion:
		if !named {
			return g.build(t, sh)
		}
		return g.component(k, t, sh)
	case jsoncodec.KindSlice, jsoncodec.KindArray, jsoncodec.KindMap:
		if !named {
			return g.build(t, sh)
		}
		if e, ok := g.building[k]; ok {
			e.forced = true
			return g.ref(k), nil
		}
		e := &entry{k: k}
		g.building[k] = e
		s, err := g.build(t, sh)
		delete(g.building, k)
		if err != nil {
			return nil, err
		}
		if !e.forced {
			return s, nil
		}
		e.schema, e.done = s, true
		g.r.entries[k], g.r.named[k] = e, e
		return g.ref(k), nil
	}
	return g.build(t, sh)
}

// component builds a named type once per mode and returns a reference to it.
func (g *gen) component(k key, t reflect.Type, sh jsoncodec.Shape) (Schema, error) {
	if _, ok := g.r.named[k]; ok {
		return g.ref(k), nil
	}
	e := &entry{k: k}
	g.r.entries[k], g.r.named[k] = e, e // before the fields, so a recursive type finds itself
	s, err := g.build(t, sh)
	if err != nil {
		delete(g.r.entries, k)
		delete(g.r.named, k)
		return nil, err
	}
	e.schema, e.done = s, true
	return g.ref(k), nil
}

// build describes t by its kind. What a field states about its value (its rules and its
// example) is added where the field is described, by WithRules.
func (g *gen) build(t reflect.Type, sh jsoncodec.Shape) (Schema, error) {
	return g.buildKind(t, sh)
}

func (g *gen) buildKind(t reflect.Type, sh jsoncodec.Shape) (Schema, error) {
	switch sh.Kind {
	case jsoncodec.KindBool:
		return Schema{"type": "boolean"}, nil
	case jsoncodec.KindInt:
		s := intSchema(sh.Bits)
		addConstraint(s, sh.Constraint)
		return s, nil
	case jsoncodec.KindUint:
		return uintSchema(sh.Bits), nil
	case jsoncodec.KindFloat:
		s := Schema{"type": "number", "format": "double"}
		if sh.Bits == 32 {
			s["format"] = "float"
		}
		addConstraint(s, sh.Constraint)
		return s, nil
	case jsoncodec.KindString, jsoncodec.KindText:
		s := Schema{"type": "string"}
		addConstraint(s, sh.Constraint)
		if sh.Format != "" {
			s["format"] = sh.Format
		}
		return s, nil
	case jsoncodec.KindEnum:
		vals := make([]any, len(sh.Enum))
		for i, v := range sh.Enum {
			vals[i] = v
		}
		s := Schema{"type": "string", "enum": vals}
		if sh.Format != "" {
			s["format"] = sh.Format
		}
		return s, nil
	case jsoncodec.KindULID:
		return Schema{"type": "string", "format": "ulid", "pattern": wire.ULIDPattern, "minLength": wire.ULIDLen, "maxLength": wire.ULIDLen}, nil
	case jsoncodec.KindUUID:
		return Schema{"type": "string", "format": "uuid"}, nil
	case jsoncodec.KindTime:
		return Schema{"type": "string", "format": "date-time"}, nil
	case jsoncodec.KindDate:
		return Schema{"type": "string", "format": "date"}, nil
	case jsoncodec.KindBytes:
		return Schema{"type": "string", "contentEncoding": "base64"}, nil
	case jsoncodec.KindAny:
		return Schema{}, nil
	case jsoncodec.KindDeclared:
		return declaredSchema(sh.Declared, g.m == Response), nil
	case jsoncodec.KindSlice, jsoncodec.KindArray:
		items, err := g.schema(sh.Elem)
		if err != nil {
			return nil, err
		}
		s := Schema{"type": "array", "items": items}
		if sh.Kind == jsoncodec.KindArray {
			s["minItems"], s["maxItems"] = sh.Len, sh.Len
		}
		return s, nil
	case jsoncodec.KindMap:
		v, err := g.schema(sh.Elem)
		if err != nil {
			return nil, err
		}
		return Schema{"type": "object", "additionalProperties": v}, nil
	case jsoncodec.KindStruct:
		return g.object(t, sh)
	case jsoncodec.KindUnion:
		return g.union(t, sh)
	}
	return nil, fmt.Errorf("openapi: %s: kind %d has no schema", t, sh.Kind)
}

// union is oneOf the variants, each a component of its own named after the union and the tag
// (ServerFrame.Ready), with a discriminator that maps each tag to its component (ADR 0083). A
// variant component is its object with the discriminator as a required member of one constant
// value, and is not the schema of the variant's struct: a request's object refuses members it
// does not list, and the discriminator is a member of the variant only inside the union, so a
// reference to the struct's own component with the member beside it would describe a body the
// schema refuses. A generator turns each variant component into a type with a name.
func (g *gen) union(t reflect.Type, sh jsoncodec.Shape) (Schema, error) {
	variants := make([]any, 0, len(sh.Fields))
	mapping := Schema{}
	for _, f := range sh.Fields {
		vsh, err := jsoncodec.Describe(f.Type, g.o, g.m.dir())
		if err != nil {
			return nil, err
		}
		v, err := g.object(f.Type, vsh)
		if err != nil {
			return nil, err
		}
		props, _ := v["properties"].(Schema)
		if props == nil {
			props = Schema{}
		}
		withTag := Schema{sh.Tag: Schema{"type": "string", "const": f.Name}}
		for k, p := range props {
			withTag[k] = p
		}
		v["properties"] = withTag
		req, _ := v["required"].([]any)
		v["required"] = append([]any{sh.Tag}, req...)
		v["title"] = f.Name
		vk := key{t: t, m: g.m, v: f.Name}
		if _, ok := g.r.named[vk]; !ok {
			e := &entry{k: vk, schema: v, done: true}
			g.r.entries[vk], g.r.named[vk] = e, e
		}
		variants = append(variants, g.ref(vk))
		mapping[f.Name] = refTo{vk}
	}
	return Schema{"oneOf": variants, "discriminator": Schema{"propertyName": sh.Tag, "mapping": mapping}}, nil
}

func (g *gen) object(t reflect.Type, sh jsoncodec.Shape) (Schema, error) {
	s := Schema{"type": "object"}
	props := Schema{}
	var required []any
	descs, err := g.descriptions(t, sh)
	if err != nil {
		return nil, err
	}
	deprecated, err := g.deprecated(t, sh)
	if err != nil {
		return nil, err
	}
	// An unnamed struct of a Body or a Form has no method: the Input's own keys describe its fields,
	// by dotted name. A named struct describes its own, and what is inside it is not the section's.
	docs, path := g.docs, g.path
	if docs != nil && t.Name() != "" {
		g.docs = nil
	}
	defer func() { g.docs, g.path = docs, path }()
	for _, f := range sh.Fields {
		dotted := g.path + goName(f.GoPath)
		if g.docs != nil {
			g.docSeen = append(g.docSeen, dotted)
			if d, ok := g.docs.Descriptions[dotted]; ok {
				if descs == nil {
					descs = map[string]string{}
				}
				descs[goName(f.GoPath)] = d
				g.docUsed["Descriptions\x00"+dotted] = true
			}
			if g.docs.Deprecated[dotted] {
				if deprecated == nil {
					deprecated = map[string]bool{}
				}
				deprecated[goName(f.GoPath)] = true
				g.docUsed["DeprecatedFields\x00"+dotted] = true
			}
			g.path = dotted + "."
		}
		fs, err := g.schema(f.Type)
		g.path = path
		if err != nil {
			return nil, err
		}
		if fs, err = g.r.WithRules(fs, f.GoPath, f.Type, &f.Rules, g.m, g.o.Form); err != nil {
			return nil, err
		}
		if d, ok := descs[goName(f.GoPath)]; ok {
			fs["description"] = d
		}
		if deprecated[goName(f.GoPath)] {
			fs["deprecated"] = true
		}
		props[f.Name] = fs
		fsh, err := jsoncodec.Describe(f.Type, g.o, g.m.dir())
		if err != nil {
			return nil, err
		}
		// The decoder demands every field that is not an Opt. The encoder writes every field
		// that is not an empty Opt and not left out by omitempty or omitzero.
		if fsh.Kind == jsoncodec.KindOpt {
			continue
		}
		// A readonly member is the server's: a request leaves it out (ADR 0083).
		if f.Rules.ReadOnly && g.m != Response {
			continue
		}
		// A list of files may be empty (ADR 0044), unlike a list of text, which a form requires.
		if fsh.Kind == jsoncodec.KindSlice && g.o.Binary != nil && g.o.Binary(fsh.Elem) {
			continue
		}
		if g.m == Response && (f.OmitEmpty || f.OmitZero) {
			continue
		}
		required = append(required, f.Name)
	}
	if len(props) > 0 {
		s["properties"] = props
	}
	if len(required) > 0 {
		s["required"] = required
	}
	if g.m == Request {
		s["additionalProperties"] = false
	}
	return s, nil
}

// descriptions returns t's field descriptions, after checking that every name is a wire field.
func (g *gen) descriptions(t reflect.Type, sh jsoncodec.Shape) (map[string]string, error) {
	if g.r.opt.Descriptions == nil {
		return nil, nil
	}
	descs := g.r.opt.Descriptions(t)
	if len(descs) == 0 {
		return nil, nil
	}
	names := make([]string, len(sh.Fields))
	have := map[string]bool{}
	for i, f := range sh.Fields {
		names[i] = goName(f.GoPath)
		have[names[i]] = true
	}
	keys := make([]string, 0, len(descs))
	for k := range descs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !have[k] {
			return nil, &DescriptionError{Type: t, Name: k, Fields: names}
		}
	}
	return descs, nil
}

// deprecated returns the Go names of t's deprecated fields, after checking that every name is a
// wire field.
func (g *gen) deprecated(t reflect.Type, sh jsoncodec.Shape) (map[string]bool, error) {
	if g.r.opt.DeprecatedFields == nil {
		return nil, nil
	}
	names := g.r.opt.DeprecatedFields(t)
	if len(names) == 0 {
		return nil, nil
	}
	fields := make([]string, len(sh.Fields))
	have := map[string]bool{}
	for i, f := range sh.Fields {
		fields[i] = goName(f.GoPath)
		have[fields[i]] = true
	}
	out := map[string]bool{}
	for _, n := range slices.Sorted(slices.Values(names)) {
		if !have[n] {
			return nil, &DescriptionError{Type: t, Method: "DeprecatedFields", Name: n, Fields: fields}
		}
		out[n] = true
	}
	return out, nil
}

// goName is the last element of a field's Go path: the name its struct gives it.
func goName(goPath string) string {
	if i := strings.LastIndexByte(goPath, '.'); i >= 0 {
		return goPath[i+1:]
	}
	return goPath
}

func intSchema(bits int) Schema {
	switch bits {
	case 8, 16:
		return Schema{"type": "integer", "minimum": -(int64(1) << (bits - 1)), "maximum": int64(1)<<(bits-1) - 1}
	case 32:
		return Schema{"type": "integer", "format": "int32"}
	}
	return Schema{"type": "integer", "format": "int64"}
}

func uintSchema(bits int) Schema {
	var max json.Number
	if bits == 64 {
		max = json.Number(strconv.FormatUint(math.MaxUint64, 10))
	} else {
		max = json.Number(strconv.FormatUint(uint64(1)<<bits-1, 10))
	}
	return Schema{"type": "integer", "minimum": 0, "maximum": max}
}

// nullable lets a schema accept null as well, in the form 2020-12 gives it: "null" joins the
// type. A schema without a plain type (a reference, a union) is wrapped in anyOf, and the
// empty schema already accepts null.
func nullable(s Schema) Schema {
	if len(s) == 0 {
		return s
	}
	if ts, ok := s["type"].([]any); ok && slices.Contains(ts, any("null")) {
		return s // a declared type that already admits null (ADR 0076)
	}
	if alts, ok := s["anyOf"].([]any); ok && len(alts) == 2 {
		if n, ok := alts[1].(Schema); ok && len(n) == 1 && n["type"] == "null" {
			return s // already nullable
		}
	}
	typ, ok := s["type"].(string)
	if !ok {
		return Schema{"anyOf": []any{s, Schema{"type": "null"}}}
	}
	out := Schema{}
	for k, v := range s {
		out[k] = v
	}
	out["type"] = []any{typ, "null"}
	if enum, ok := s["enum"].([]any); ok {
		out["enum"] = append(append([]any{}, enum...), nil)
	}
	return out
}

// declaredSchema is the schema of what the app declared for a type that writes or reads itself
// (ADR 0076). Only a response can carry a null: the decoder refuses a null for a field that is not
// a Null, before the type's own method is asked, so a request that sent it would be a 400.
func declaredSchema(d wire.JSONSchema, response bool) Schema {
	if d.Type == "any" {
		return Schema{}
	}
	s := Schema{"type": d.Type}
	if d.Format != "" {
		s["format"] = d.Format
	}
	if len(d.Properties) > 0 {
		props := make(Schema, len(d.Properties))
		var required []any
		for _, p := range d.Properties {
			props[p.Name] = declaredSchema(p.Schema, response)
			if p.Required {
				required = append(required, p.Name)
			}
		}
		s["properties"] = props
		s["additionalProperties"] = d.Open
		if required != nil {
			s["required"] = required
		}
	}
	if d.Items != nil {
		s["items"] = declaredSchema(*d.Items, response)
	}
	if d.Nullable && response {
		return nullable(s)
	}
	return s
}
