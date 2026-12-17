package openapi

import (
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/nevindra/bites/internal/wire"
)

var (
	snakeCasePtr = reflect.ValueOf(wire.SnakeCase).Pointer()
	camelCasePtr = reflect.ValueOf(wire.CamelCase).Pointer()

	globalCompCache sync.Map // compCacheKey -> *cachedComp
)

type compBaseKey struct {
	policy     uint8
	hasDescs   bool
	hasDeprec  bool
	formatsKey string
	schemasKey string
}

type compCacheKey struct {
	base compBaseKey
	k    key
}

type cachedComp struct {
	entry    *entry
	variants []*entry
	deps     []key
}

func makeCompBaseKey(o Options) (compBaseKey, bool) {
	if (o.Descriptions != nil || o.DeprecatedFields != nil) && !o.CacheDescriptions {
		return compBaseKey{}, false
	}
	var pid uint8
	switch {
	case o.Names == nil || reflect.ValueOf(o.Names).Pointer() == snakeCasePtr:
		pid = 1
	case reflect.ValueOf(o.Names).Pointer() == camelCasePtr:
		pid = 2
	default:
		return compBaseKey{}, false
	}
	return compBaseKey{
		policy:     pid,
		hasDescs:   o.Descriptions != nil,
		hasDeprec:  o.DeprecatedFields != nil,
		formatsKey: formatsKey(o.Formats),
		schemasKey: schemasKey(o.JSONSchemas),
	}, true
}

func cacheTypeID(t reflect.Type) string {
	rv := reflect.ValueOf(t)
	if rv.Kind() == reflect.Pointer {
		return strconv.FormatUint(uint64(rv.Pointer()), 16)
	}
	return t.PkgPath() + "." + t.String()
}

func formatsKey(f wire.Formats) string {
	if len(f) == 0 {
		return ""
	}
	type pair struct{ id, fmt string }
	ps := make([]pair, 0, len(f))
	for t, name := range f {
		ps = append(ps, pair{cacheTypeID(t), name})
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

func schemasKey(s wire.JSONSchemas) string {
	if len(s) == 0 {
		return ""
	}
	type pair struct {
		id string
		js wire.JSONSchema
	}
	ps := make([]pair, 0, len(s))
	for t, js := range s {
		ps = append(ps, pair{cacheTypeID(t), js})
	}
	slices.SortFunc(ps, func(a, b pair) int { return strings.Compare(a.id, b.id) })
	var b strings.Builder
	for _, p := range ps {
		b.WriteString(p.id)
		b.WriteByte('=')
		appendSchemaKey(&b, p.js)
		b.WriteByte(';')
	}
	return b.String()
}

func appendSchemaKey(b *strings.Builder, s wire.JSONSchema) {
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
		appendSchemaKey(b, p.Schema)
		b.WriteByte(',')
	}
	b.WriteByte('|')
	if s.Items != nil {
		appendSchemaKey(b, *s.Items)
	}
	b.WriteByte('|')
	for _, o := range s.OneOf {
		appendSchemaKey(b, o)
		b.WriteByte(',')
	}
	b.WriteByte('}')
}

// collectDirectRefs appends every component key referenced inside v (excluding self).
func collectDirectRefs(v any, self key, seen map[key]bool, out *[]key) {
	switch x := v.(type) {
	case Schema:
		for _, val := range x {
			if r, ok := val.(refTo); ok {
				if r.k != self && !seen[r.k] {
					seen[r.k] = true
					*out = append(*out, r.k)
				}
				continue
			}
			collectDirectRefs(val, self, seen, out)
		}
	case []any:
		for _, el := range x {
			collectDirectRefs(el, self, seen, out)
		}
	}
}
