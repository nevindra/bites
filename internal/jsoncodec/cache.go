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
	binaryKey      string
	schemasKey     string
}

type decKey struct {
	t              reflect.Type
	policy         uint8
	undescribed    bool
	serverVariants bool
	form           bool
	binaryKey      string
	formatsKey     string
	schemasKey     string
}

type descKey struct {
	t           reflect.Type
	dir         Direction
	policy      uint8
	undescribed bool
	form        bool
	binaryKey   string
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

func (o Options) formatsKey() string {
	if len(o.Formats) == 0 {
		return ""
	}
	if o.FormatsKey != "" {
		return o.FormatsKey
	}
	return FormatsFingerprint(o.Formats)
}

func (o Options) schemasKey() string {
	if len(o.JSONSchemas) == 0 {
		return ""
	}
	if o.SchemasKey != "" {
		return o.SchemasKey
	}
	return SchemasFingerprint(o.JSONSchemas)
}

func encBaseKey(o Options) (encKey, bool) {
	if o.Binary != nil && o.BinaryKey == "" {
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
		binaryKey:      o.BinaryKey,
		schemasKey:     o.schemasKey(),
	}, true
}

func decBaseKey(o Options) (decKey, bool) {
	if o.Binary != nil && o.BinaryKey == "" {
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
		binaryKey:      o.BinaryKey,
		formatsKey:     o.formatsKey(),
		schemasKey:     o.schemasKey(),
	}, true
}

func descKeyOf(t reflect.Type, o Options, dir Direction) (descKey, bool) {
	if o.Binary != nil && o.BinaryKey == "" {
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
		binaryKey:   o.BinaryKey,
		formatsKey:  o.formatsKey(),
		schemasKey:  o.schemasKey(),
	}, true
}

func typeIdentity(t reflect.Type) string {
	rv := reflect.ValueOf(t)
	if rv.Kind() == reflect.Pointer {
		return strconv.FormatUint(uint64(rv.Pointer()), 16)
	}
	return t.PkgPath() + "." + t.String()
}

// FormatsFingerprint returns a stable cache key for f.
func FormatsFingerprint(f wire.Formats) string {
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

// SchemasFingerprint returns a stable cache key for s.
func SchemasFingerprint(s wire.JSONSchemas) string {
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
		wire.AppendJSONSchemaKey(&b, p.js)
		b.WriteByte(';')
	}
	return b.String()
}
