package jsoncodec

import (
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/nevindra/bites/internal/wire"
)

// Compiled plans and type descriptions are immutable once built and safe for concurrent use, so
// successful plans for standard naming policies (SnakeCase, CamelCase) without a custom Binary
// predicate are shared across routes and across App instances.
//
// Refusals are never cached: their error text includes the caller's Go field path from the root
// being compiled.

var (
	snakeCasePtr = reflect.ValueOf(wire.SnakeCase).Pointer()
	camelCasePtr = reflect.ValueOf(wire.CamelCase).Pointer()

	encNodeCache sync.Map // encKey -> *enode
	decNodeCache sync.Map // decKey -> cachedDec
	descCache    sync.Map // descKey -> Shape
)

type cachedDec struct {
	node *dnode
	fast bool
}

type encKey struct {
	t              reflect.Type
	policy         uint8
	undescribed    bool
	serverVariants bool
	form           bool
	schemasKey     string
}

type decKey struct {
	t              reflect.Type
	policy         uint8
	undescribed    bool
	serverVariants bool
	form           bool
	formatsKey     string
	schemasKey     string
}

type descKey struct {
	t           reflect.Type
	dir         Direction
	policy      uint8
	undescribed bool
	form        bool
	formatsKey  string
	schemasKey  string
}

func policyID(p wire.Policy) (uint8, bool) {
	if p == nil {
		return 1, true
	}
	switch reflect.ValueOf(p).Pointer() {
	case snakeCasePtr:
		return 1, true
	case camelCasePtr:
		return 2, true
	default:
		return 0, false
	}
}

func encBaseKey(o Options) (encKey, bool) {
	if o.Binary != nil {
		return encKey{}, false
	}
	pid, ok := policyID(o.Names)
	if !ok {
		return encKey{}, false
	}
	return encKey{
		policy:         pid,
		undescribed:    o.Undescribed,
		serverVariants: o.ServerVariants,
		form:           o.Form,
		schemasKey:     schemasFingerprint(o.JSONSchemas),
	}, true
}

func decBaseKey(o Options) (decKey, bool) {
	if o.Binary != nil {
		return decKey{}, false
	}
	pid, ok := policyID(o.Names)
	if !ok {
		return decKey{}, false
	}
	return decKey{
		policy:         pid,
		undescribed:    o.Undescribed,
		serverVariants: o.ServerVariants,
		form:           o.Form,
		formatsKey:     formatsFingerprint(o.Formats),
		schemasKey:     schemasFingerprint(o.JSONSchemas),
	}, true
}

func descKeyOf(t reflect.Type, o Options, dir Direction) (descKey, bool) {
	if o.Binary != nil {
		return descKey{}, false
	}
	pid, ok := policyID(o.Names)
	if !ok {
		return descKey{}, false
	}
	return descKey{
		t:           t,
		dir:         dir,
		policy:      pid,
		undescribed: o.Undescribed,
		form:        o.Form,
		formatsKey:  formatsFingerprint(o.Formats),
		schemasKey:  schemasFingerprint(o.JSONSchemas),
	}, true
}

func typeIdentity(t reflect.Type) string {
	rv := reflect.ValueOf(t)
	if rv.Kind() == reflect.Pointer {
		return strconv.FormatUint(uint64(rv.Pointer()), 16)
	}
	return t.PkgPath() + "." + t.String()
}

func formatsFingerprint(f wire.Formats) string {
	if len(f) == 0 {
		return ""
	}
	type pair struct {
		id  string
		fmt string
	}
	ps := make([]pair, 0, len(f))
	for t, name := range f {
		ps = append(ps, pair{id: typeIdentity(t), fmt: name})
	}
	slices.SortFunc(ps, func(a, b pair) int { return strings.Compare(a.id, b.id) })
	var b strings.Builder
	for _, p := range ps {
		b.WriteString(p.id)
		b.WriteByte('=')
		b.WriteString(p.fmt)
		b.WriteByte(';')
	}
	return b.String()
}

func schemasFingerprint(s wire.JSONSchemas) string {
	if len(s) == 0 {
		return ""
	}
	type pair struct {
		id string
		js wire.JSONSchema
	}
	ps := make([]pair, 0, len(s))
	for t, js := range s {
		ps = append(ps, pair{id: typeIdentity(t), js: js})
	}
	slices.SortFunc(ps, func(a, b pair) int { return strings.Compare(a.id, b.id) })
	var b strings.Builder
	for _, p := range ps {
		b.WriteString(p.id)
		b.WriteByte('=')
		appendJSONSchemaKey(&b, p.js)
		b.WriteByte(';')
	}
	return b.String()
}

func appendJSONSchemaKey(b *strings.Builder, s wire.JSONSchema) {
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
	for _, p := range s.Properties {
		b.WriteString(p.Name)
		if p.Required {
			b.WriteByte('!')
		}
		b.WriteByte(':')
		appendJSONSchemaKey(b, p.Schema)
		b.WriteByte(',')
	}
	b.WriteByte('|')
	if s.Items != nil {
		appendJSONSchemaKey(b, *s.Items)
	}
	b.WriteByte('|')
	for _, o := range s.OneOf {
		appendJSONSchemaKey(b, o)
		b.WriteByte(',')
	}
	b.WriteByte('}')
}
