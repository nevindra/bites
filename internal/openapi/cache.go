package openapi

import (
	"reflect"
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
	filesKey   string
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

func makeCompBaseKey(o Options, formatsKey, schemasKey string) (compBaseKey, bool) {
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
		filesKey:   o.FilesKey,
		formatsKey: formatsKey,
		schemasKey: schemasKey,
	}, true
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
