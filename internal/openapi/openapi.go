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
	// FilesKey is a stable identifier for Files when Files is a pure, deterministic predicate,
	// allowing Form schemas and jsoncodec plans to be cached across routes and Registries.
	FilesKey string
	// CacheDescriptions says Descriptions and DeprecatedFields are pure functions of reflect.Type
	// (no per-Registry mutable state), so named component schemas may be shared across Registries.
	CacheDescriptions bool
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
// (CreateUser's is CreateUserBody). Two named Inputs that write the same anonymous struct each get
// their own component named after their own Input (CreateThingBody and UpdateThingBody), rather
// than sharing one component or losing their names.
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
	var owner reflect.Type
	var suf string
	if t.Kind() == reflect.Struct && t.Name() == "" && input != nil && input.Name() != "" {
		owner, suf = input, suffix
	}
	s, err := r.schema(t, m, suffix == "Form", docs, owner, suf)
	var ee *ExampleError
	if err != nil && t.Name() == "" && input != nil && input.Name() != "" && errors.As(err, &ee) && strings.HasPrefix(ee.Field, t.String()+".") {
		// An anonymous section's member is named from the Input, as every other refusal names it.
		ee.Field = shortName(input) + "." + suffix + ee.Field[len(t.String()):]
	}
	return s, err
}

// key is one component: a type in a mode, or, with v set, the variant of the tagged union t whose
// tag is v, which the document names as a component of its own (ADR 0083). For an anonymous Body
// or Form struct of a named Input, owner is that Input and suf is "Body" or "Form", so two Inputs
// with identical anonymous struct shapes keep distinct components named after each Input.
type key struct {
	t     reflect.Type
	owner reflect.Type
	suf   string
	m     Mode
	v     string
	d     string // the fingerprint of the SectionDocs an anonymous Body or Form was described with
	f     bool   // described as a Form, whose member names are form tags and not json tags
}

type entry struct {
	k      key
	schema Schema
	done   bool
}

// Registry collects the components of the schemas built through it. It is not safe for
// concurrent use: Registration is single-threaded.
type Registry struct {
	opt        Options
	entries    map[key]*entry
	named      map[key]*entry // components, a subset of entries
	final      *finalized
	formatsKey string
	schemasKey string
	cacheBase  compBaseKey
	cacheable  bool
}

// New returns an empty Registry.
func New(o Options) *Registry {
	if o.Names == nil {
		o.Names = wire.SnakeCase
	}
	fk := jsoncodec.FormatsFingerprint(o.Formats)
	sk := jsoncodec.SchemasFingerprint(o.JSONSchemas)
	base, ok := makeCompBaseKey(o, fk, sk)
	return &Registry{
		opt:        o,
		entries:    map[key]*entry{},
		named:      map[key]*entry{},
		formatsKey: fk,
		schemasKey: sk,
		cacheBase:  base,
		cacheable:  ok,
	}
}

func (r *Registry) codecOptions(m Mode, form bool) jsoncodec.Options {
	o := jsoncodec.Options{
		Names:        r.opt.Names,
		AllowUnknown: m == RequestOpen,
		Formats:      r.opt.Formats,
		FormatsKey:   r.formatsKey,
		JSONSchemas:  r.opt.JSONSchemas,
		SchemasKey:   r.schemasKey,
		Form:         form,
	}
	if form {
		o.Binary = r.opt.Files
		o.BinaryKey = r.opt.FilesKey
	}
	return o
}

// Schema returns the schema of t for mode m. The codec compiles t first: whatever it refuses
// is returned as its error, unchanged. Components the schema needs are added to the Registry.
func (r *Registry) Schema(t reflect.Type, m Mode) (Schema, error) {
	return r.schema(t, m, false, nil, nil, "")
}

// schema is Schema for a Body (form false) or a Form (form true), whose members' rule tags are
// read as a Form member's. owner and suf name the Input and section ("Body" or "Form") when t is
// an anonymous section struct that becomes a component named after its Input.
func (r *Registry) schema(t reflect.Type, m Mode, form bool, docs *SectionDocs, owner reflect.Type, suf string) (Schema, error) {
	if r.opt.Body != nil {
		if bt, ok := r.opt.Body(t); ok {
			t = bt
		}
	}
	if docs.empty() && (t.Name() != "" || owner != nil) {
		k := key{t: t, owner: owner, suf: suf, m: m, f: form}
		if _, ok := r.named[k]; ok {
			return Schema{"$ref": refTo{k}}, nil
		}
	}
	o := r.codecOptions(m, form)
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
	g := &gen{r: r, m: m, o: o, owner: owner, suf: suf}
	if owner != nil {
		g.section = t
	}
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
	if len(g.built) > 0 && r.cacheable && (!form || r.opt.Files == nil || r.opt.FilesKey != "") && g.docs == nil {
		g.publishBuilt()
	}
	return sch, nil
}

type builtComp struct {
	k        key
	entry    *entry
	variants []*entry
}

type gen struct {
	r         *Registry
	m         Mode
	o         jsoncodec.Options
	section   reflect.Type // the anonymous section struct that is a component here, or nil
	owner     reflect.Type // the named Input owning section, or nil
	suf       string       // "Body" or "Form" when owner != nil
	built     []builtComp  // newly built cacheable components, published once the top-level schema succeeds
	descCache map[reflect.Type]jsoncodec.Shape
	recMemo   map[reflect.Type]bool

	// docs are the descriptions of the fields of the unnamed structs of a Body or Form (SectionDocs);
	// path is the dotted name of the struct being described from the section's, and docSeen the dotted
	// names of the wire fields of those structs, for a refusal that lists them.
	docs    *SectionDocs
	docRoot reflect.Type
	path    string
	docUsed map[string]bool
	docSeen []string
	walked  bool // an unnamed struct of the section was described here, so its keys can be checked
}

// unusedDocs is the refusal of the first key of the docs that named no wire field of an unnamed struct.
func (g *gen) unusedDocs() error {
	if !g.walked {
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

func (g *gen) describe(t reflect.Type) (jsoncodec.Shape, error) {
	if g.descCache != nil {
		if sh, ok := g.descCache[t]; ok {
			return sh, nil
		}
	}
	sh, err := jsoncodec.Describe(t, g.o, g.m.dir())
	if err != nil {
		return sh, err
	}
	if g.descCache == nil {
		g.descCache = make(map[reflect.Type]jsoncodec.Shape, 8)
	}
	g.descCache[t] = sh
	return sh, nil
}

// schema describes t.
func (g *gen) schema(t reflect.Type) (Schema, error) {
	sh, err := g.describe(t)
	if err != nil {
		return nil, err
	}
	k := key{t: t, m: g.m, f: g.o.Form}
	if g.owner != nil && t == g.section {
		k.owner = g.owner
		k.suf = g.suf
		// Only the root anonymous section struct inherits the Input's component identity; any
		// nested anonymous struct stays inline.
		g.section = nil
	}
	if g.docs != nil && t == g.docRoot {
		k.d = g.docs.fingerprint()
	}
	named := t.Name() != "" || k.owner != nil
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
	case jsoncodec.KindDeclared:
		if named && len(sh.Declared.Enum) > 0 {
			return g.component(k, t, sh)
		}
		return g.build(t, sh)
	case jsoncodec.KindSlice, jsoncodec.KindArray, jsoncodec.KindMap:
		if !named || !g.recursive(t) {
			return g.build(t, sh)
		}
		return g.component(k, t, sh)
	}
	return g.build(t, sh)
}

// recursive reports whether a value of t can hold a value of t, by the shapes the codec reads.
func (g *gen) recursive(t reflect.Type) bool {
	if g.recMemo != nil {
		if res, ok := g.recMemo[t]; ok {
			return res
		}
	}
	seen := map[reflect.Type]bool{}
	var reaches func(u reflect.Type) bool
	reaches = func(u reflect.Type) bool {
		sh, err := g.describe(u)
		if err != nil {
			return false // the build of u reports it
		}
		var next []reflect.Type
		if sh.Elem != nil {
			next = append(next, sh.Elem)
		}
		for _, f := range sh.Fields {
			next = append(next, f.Type)
		}
		for _, n := range next {
			if n == t {
				return true
			}
			if !seen[n] {
				seen[n] = true
				if reaches(n) {
					return true
				}
			}
		}
		return false
	}
	res := reaches(t)
	if g.recMemo == nil {
		g.recMemo = map[reflect.Type]bool{}
	}
	g.recMemo[t] = res
	return res
}

// component builds a named type once per mode and returns a reference to it.
func (g *gen) component(k key, t reflect.Type, sh jsoncodec.Shape) (Schema, error) {
	if _, ok := g.r.named[k]; ok {
		return g.ref(k), nil
	}
	canCache := g.r.cacheable && (!g.o.Form || g.r.opt.Files == nil || g.r.opt.FilesKey != "") && g.docs == nil && k.d == "" && k.v == ""
	if canCache && g.attachCached(k) {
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
	if canCache {
		var variants []*entry
		if sh.Kind == jsoncodec.KindUnion {
			for _, f := range sh.Fields {
				vk := key{t: t, m: g.m, v: f.Name, f: g.o.Form}
				if ve, ok := g.r.named[vk]; ok {
					variants = append(variants, ve)
				}
			}
		}
		g.built = append(g.built, builtComp{k: k, entry: e, variants: variants})
	}
	return g.ref(k), nil
}

// attachCached installs k and every component it refers to from the global cache into g.r, or
// installs nothing and returns false when one of them is neither in g.r nor cached: a component
// built where nothing is cached (under SectionDocs) may be referred to by one that is, and it is
// in the Registry that built it only, so k is built again here.
func (g *gen) attachCached(k key) bool {
	var added []key
	if g.attach(k, &added) {
		return true
	}
	for _, a := range added {
		delete(g.r.entries, a)
		delete(g.r.named, a)
	}
	return false
}

// attach is attachCached without the undo: it notes in added every key it installs.
func (g *gen) attach(k key, added *[]key) bool {
	v, ok := globalCompCache.Load(compCacheKey{base: g.r.cacheBase, k: k})
	if !ok {
		return false
	}
	cc := v.(*cachedComp)
	install := func(e *entry) {
		if _, has := g.r.named[e.k]; !has {
			g.r.entries[e.k], g.r.named[e.k] = e, e
			*added = append(*added, e.k)
		}
	}
	install(cc.entry)
	for _, ve := range cc.variants {
		install(ve)
	}
	for _, dk := range cc.deps {
		if _, has := g.r.named[dk]; !has && !g.attach(dk, added) {
			return false
		}
	}
	return true
}

func (g *gen) publishBuilt() {
	for _, bc := range g.built {
		ck := compCacheKey{base: g.r.cacheBase, k: bc.k}
		if _, ok := globalCompCache.Load(ck); ok {
			continue
		}
		seen := map[key]bool{}
		var deps []key
		if len(bc.variants) > 0 {
			for _, ve := range bc.variants {
				seen[ve.k] = true
			}
			for _, ve := range bc.variants {
				collectDirectRefs(ve.schema, bc.k, seen, &deps)
			}
		} else {
			collectDirectRefs(bc.entry.schema, bc.k, seen, &deps)
		}
		globalCompCache.LoadOrStore(ck, &cachedComp{
			entry:    bc.entry,
			variants: bc.variants,
			deps:     deps,
		})
	}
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
		return declaredSchema(sh.Declared, g.m == Response, false), nil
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
	var added []key
	done := false
	defer func() {
		if !done {
			for _, k := range added {
				delete(g.r.entries, k)
				delete(g.r.named, k)
			}
		}
	}()
	for _, f := range sh.Fields {
		vsh, err := g.describe(f.Type)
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
		vk := key{t: t, m: g.m, v: f.Name, f: g.o.Form}
		if _, ok := g.r.named[vk]; !ok {
			e := &entry{k: vk, schema: v, done: true}
			g.r.entries[vk], g.r.named[vk] = e, e
			added = append(added, vk)
		}
		variants = append(variants, g.ref(vk))
		mapping[f.Name] = refTo{vk}
	}
	done = true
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
	if g.docs != nil {
		g.walked = true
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
		// omitzero leaves out a nil pointer and a null Null, so an answer that holds the member
		// holds what is inside, which keeps a null of its own when it can write one (a set
		// Opt[Null[T]] does).
		written := f.Type
		if g.m == Response && f.OmitZero && !f.OmitEmpty {
			outer, err := g.describe(f.Type)
			if err != nil {
				return nil, err
			}
			if outer.Kind == jsoncodec.KindPtr || outer.Kind == jsoncodec.KindNull {
				written = outer.Elem
			}
		}
		fs, err := g.schema(written)
		g.path = path
		if err != nil {
			return nil, err
		}
		// omitempty leaves out whatever would be written as null, whoever writes it (ADR 0041).
		if g.m == Response && f.OmitEmpty {
			fs = nonNull(fs)
		}
		if fs, err = g.r.WithRules(fs, f.GoPath, f.Type, &f.Rules, g.m, g.o.Form); err != nil {
			return nil, err
		}
		formDefault := g.o.Form && f.Rules.HasDefault
		if formDefault {
			v, err := g.r.textExample(f.Type, &f.Rules, f.Rules.Default, g.m)
			if err != nil {
				return nil, fmt.Errorf("openapi: %s: default:%q %v", f.GoPath, f.Rules.Default, err)
			}
			fs = maps.Clone(fs)
			fs["default"] = v
		}
		rel := relPath(t, f.GoPath)
		if d, ok := lookup(descs, rel); ok {
			fs["description"] = d
		}
		if fr := f.Rules.File; fr != nil && fr.MaxSize > 0 {
			// OpenAPI 3.1 has no keyword for the bytes of a binary string, so the description
			// says it (ADR 0044), after whatever else it says.
			note := "At most " + strconv.FormatInt(fr.MaxSize, 10) + " bytes."
			if prev, _ := fs["description"].(string); prev != "" {
				note = prev + " " + note
			}
			fs = maps.Clone(fs)
			fs["description"] = note
		}
		if _, ok := lookup(deprecated, rel); ok {
			fs["deprecated"] = true
		}
		props[f.Name] = fs
		fsh, err := g.describe(f.Type)
		if err != nil {
			return nil, err
		}
		// The decoder demands every field that is not an Opt. The encoder writes every field
		// that is not an empty Opt and not left out by omitempty or omitzero.
		if fsh.Kind == jsoncodec.KindOpt {
			continue
		}
		// A Form field with a default is optional: the framework fills it (ADR 0041).
		if formDefault {
			continue
		}
		// A readonly member is the server's: a request leaves it out (ADR 0083).
		if f.Rules.ReadOnly && g.m != Response {
			continue
		}
		// A list of files may be empty (ADR 0044) unless its count rule asks for one, unlike a
		// list of text, which a form requires.
		if fsh.Kind == jsoncodec.KindSlice && g.o.Binary != nil && g.o.Binary(fsh.Elem) && (f.Rules.Items == nil || f.Rules.Items.Min == 0) {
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
	rels := make([]string, len(sh.Fields))
	for i, f := range sh.Fields {
		rels[i] = relPath(t, f.GoPath)
	}
	if err := checkDocKeys(t, "", slices.Sorted(maps.Keys(descs)), rels); err != nil {
		return nil, err
	}
	return descs, nil
}

// relPath is a field's Go path from its struct t: its name, after the names of the embedded
// structs it comes through (A.Name), which tell two fields of one name apart.
func relPath(t reflect.Type, goPath string) string {
	name := t.Name()
	if name == "" {
		name = t.String()
	}
	if rest, ok := strings.CutPrefix(goPath, name+"."); ok {
		return rest
	}
	return goName(goPath)
}

// candidates are the keys a per-field method may name the field at rel by, the outer struct's
// own first: its Go name, then behind each embedded struct it comes through, which is where a
// method of that struct files it.
func candidates(rel string) []string {
	parts := strings.Split(rel, ".")
	last := parts[len(parts)-1]
	out := []string{last}
	for i := 1; i < len(parts); i++ {
		out = append(out, strings.Join(parts[:i], ".")+"."+last)
	}
	return out
}

// lookup is what m says of the field at rel.
func lookup[V any](m map[string]V, rel string) (V, bool) {
	for _, k := range candidates(rel) {
		if v, ok := m[k]; ok {
			return v, true
		}
	}
	var zero V
	return zero, false
}

// checkDocKeys refuses the first key, of those a per-field method (Descriptions, or method when
// set) gave for t, that names none of the fields at rels.
func checkDocKeys(t reflect.Type, method string, keys, rels []string) error {
	have := map[string]bool{}
	names := make([]string, len(rels))
	for i, rel := range rels {
		names[i] = goName(rel)
		for _, c := range candidates(rel) {
			have[c] = true
		}
	}
	for _, k := range keys {
		if !have[k] {
			return &DescriptionError{Type: t, Method: method, Name: goName(k), Fields: names}
		}
	}
	return nil
}

// deprecated returns the keys of t's deprecated fields (relPath), after checking that every name
// is a wire field.
func (g *gen) deprecated(t reflect.Type, sh jsoncodec.Shape) (map[string]bool, error) {
	if g.r.opt.DeprecatedFields == nil {
		return nil, nil
	}
	names := g.r.opt.DeprecatedFields(t)
	if len(names) == 0 {
		return nil, nil
	}
	rels := make([]string, len(sh.Fields))
	for i, f := range sh.Fields {
		rels[i] = relPath(t, f.GoPath)
	}
	sorted := slices.Sorted(slices.Values(names))
	if err := checkDocKeys(t, "DeprecatedFields", sorted, rels); err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, n := range sorted {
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
	if ts, ok := s["type"].([]any); ok {
		if slices.Contains(ts, any("null")) {
			return s // a declared type that already admits null (ADR 0076)
		}
		out := maps.Clone(s)
		out["type"] = append(slices.Clone(ts), "null")
		if enum, ok := s["enum"].([]any); ok && !slices.Contains(enum, any(nil)) {
			out["enum"] = append(append([]any{}, enum...), nil)
		}
		return out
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
	if enum, ok := s["enum"].([]any); ok && !slices.Contains(enum, any(nil)) {
		out["enum"] = append(append([]any{}, enum...), nil)
	}
	return out
}

// nonNull is s without the null it admits, the reverse of nullable. A null stated inside a
// component s refers to stays.
func nonNull(s Schema) Schema {
	isNull := func(v any) bool {
		alt, ok := v.(Schema)
		return ok && len(alt) == 1 && alt["type"] == "null"
	}
	if alts, ok := s["anyOf"].([]any); ok && len(alts) == 2 && isNull(alts[1]) {
		if inner, ok := alts[0].(Schema); ok {
			return nonNull(inner)
		}
	}
	if alts, ok := s["oneOf"].([]any); ok && slices.ContainsFunc(alts, isNull) {
		out := maps.Clone(s)
		out["oneOf"] = slices.DeleteFunc(slices.Clone(alts), isNull)
		return out
	}
	ts, ok := s["type"].([]any)
	if !ok || !slices.Contains(ts, any("null")) {
		return s
	}
	out := maps.Clone(s)
	rest := slices.DeleteFunc(slices.Clone(ts), func(v any) bool { return v == "null" })
	if len(rest) == 1 {
		out["type"] = rest[0]
	} else {
		out["type"] = rest
	}
	if enum, ok := s["enum"].([]any); ok {
		out["enum"] = slices.DeleteFunc(slices.Clone(enum), func(v any) bool { return v == nil })
	}
	return out
}

// declaredSchema is the schema of what the app declared for a type that writes or reads itself
// (ADR 0076). The decoder refuses a null for a field that is not a Null before the type's own
// method is asked, so a request's value is never null; a member or an element inside it (nested)
// is read by the method, which may well accept one.
func declaredSchema(d wire.JSONSchema, response, nested bool) Schema {
	if d.Type == "any" {
		return Schema{}
	}
	var s Schema
	switch {
	case len(d.OneOf) > 0:
		alts := make([]any, len(d.OneOf))
		for i, sub := range d.OneOf {
			alts[i] = declaredSchema(sub, response, true)
		}
		s = Schema{"oneOf": alts}
	case len(d.Types) > 0:
		ts := make([]any, len(d.Types))
		for i, t := range d.Types {
			ts[i] = t
		}
		s = Schema{"type": ts}
	default:
		s = Schema{"type": d.Type}
	}
	if d.Format != "" {
		s["format"] = d.Format
	}
	if len(d.Enum) > 0 {
		s["enum"] = wire.NormalizeEnum(d.Enum)
	}
	if len(d.Properties) > 0 {
		props := make(Schema, len(d.Properties))
		var required []any
		for _, p := range d.Properties {
			props[p.Name] = declaredSchema(p.Schema, response, true)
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
		s["items"] = declaredSchema(*d.Items, response, true)
	}
	if d.Nullable && (response || nested) {
		return nullable(s)
	}
	return s
}
