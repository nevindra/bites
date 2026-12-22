package openapi

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// finalized is the naming of every component, computed when the types are all known.
type finalized struct {
	names   map[key]string
	primary map[string]key    // component name -> representative key (built during finalize)
	comps   map[string]Schema // materialized lazily when Components / SharedComponents is called
}

// ref is what a reference to k becomes: the component's "#/components/schemas/Name".
func (f *finalized) ref(k key) string {
	return "#/components/schemas/" + f.names[k]
}

// Check validates component naming and collisions without rendering the full document.
func (r *Registry) Check() error {
	_, err := r.finalize()
	return err
}

func (r *Registry) ensureComps(f *finalized) map[string]Schema {
	if f.comps != nil {
		return f.comps
	}
	f.comps = make(map[string]Schema, len(f.primary))
	for n, k := range f.primary {
		v, _ := renderCOW(r.named[k].schema, f.ref)
		f.comps[n] = v.(Schema)
	}
	return f.comps
}

// SharedComponents returns the finalized component schemas map directly without copying.
// Callers must treat the returned map as read-only.
func (r *Registry) SharedComponents() (map[string]Schema, error) {
	f, err := r.finalize()
	if err != nil {
		return nil, err
	}
	return r.ensureComps(f), nil
}

// Components returns every component schema by name, with references resolved.
//
// Names are decided here, from the set of types and not from the order they were added in:
//
//   - the name is the Go type name; a generic instance has its type arguments appended
//     (Page[users.User] is Page_User), and anything outside A-Z a-z 0-9 . - _ becomes "_";
//   - two different types with one name are told apart by the last element of their package
//     path (users.User and billing.User), then by the whole path with "/" written as ".";
//   - two types still alike (same package path and name, such as one type declared inside two
//     functions) are refused, because no stable name exists for them;
//   - the app's schema namer, when it has one, is asked once for each type with its package
//     path and the name above; a name it returns is the type's name, in every case and not only
//     on a collision, and the types it leaves alone (it returns "") follow the rules above among
//     themselves. A name outside A-Z a-z 0-9 . - _, one given to two types, or one that is the
//     name another type has without the namer, is an error;
//   - a type used in more than one mode whose schemas differ (a struct with an omitempty field
//     is optional in a response and required in a request) gets one component per mode, named
//     Name.Request, Name.RequestOpen or Name.Response; when the schemas are equal there is one.
func (r *Registry) Components() (map[string]Schema, error) {
	f, err := r.finalize()
	if err != nil {
		return nil, err
	}
	comps := r.ensureComps(f)
	out := make(map[string]Schema, len(comps))
	for k, v := range comps {
		out[k] = v
	}
	return out, nil
}

// Resolve returns s with every reference to a component replaced by its
// "#/components/schemas/Name" form. Subtrees without refTo are reused without cloning.
func (r *Registry) Resolve(s Schema) (Schema, error) {
	f, err := r.finalize()
	if err != nil {
		return nil, err
	}
	v, _ := renderCOW(s, f.ref)
	return v.(Schema), nil
}

// renderCOW resolves every refTo in v, allocating a new Schema or slice only along paths that
// actually contain a refTo.
func renderCOW(v any, ref func(key) string) (any, bool) {
	switch x := v.(type) {
	case refTo:
		return ref(x.k), true
	case Schema:
		var out Schema
		for k, e := range x {
			if r, ok := e.(refTo); ok {
				if out == nil {
					out = maps.Clone(x)
				}
				out[k] = ref(r.k)
				continue
			}
			nv, changed := renderCOW(e, ref)
			if changed {
				if out == nil {
					out = maps.Clone(x)
				}
				out[k] = nv
			}
		}
		if out != nil {
			return out, true
		}
		return x, false
	case []any:
		var out []any
		for i, e := range x {
			nv, changed := renderCOW(e, ref)
			if changed {
				if out == nil {
					out = slices.Clone(x)
				}
				out[i] = nv
			}
		}
		if out != nil {
			return out, true
		}
		return x, false
	}
	return v, false
}

func (r *Registry) finalize() (*finalized, error) {
	if r.final != nil {
		return r.final, nil
	}
	keys := make([]key, 0, len(r.named))
	for k := range r.named {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b key) int {
		at, bt := a.tid(), b.tid()
		if c := strings.Compare(at.sortKey(), bt.sortKey()); c != 0 {
			return c
		}
		if c := strings.Compare(at.pkg(), bt.pkg()); c != 0 {
			return c
		}
		if c := strings.Compare(a.v, b.v); c != 0 {
			return c
		}
		if c := strings.Compare(a.d, b.d); c != 0 {
			return c
		}
		if c := int(a.m) - int(b.m); c != 0 {
			return c
		}
		return boolInt(a.f) - boolInt(b.f)
	})

	// Group the modes of one type, then split a group whose members differ, until stable.
	group := make(map[key]int, len(keys))
	byType := make(map[ident2]int, len(keys))
	next := 0
	for _, k := range keys {
		g, ok := byType[k.id()]
		if !ok {
			g = next
			next++
			byType[k.id()] = g
		}
		group[k] = g
	}
	// Build reverse dependencies (which multi-member groups reference which keys) so subsequent
	// passes only re-check groups that actually reference a group that split.
	members := make(map[int][]key, next)
	for _, k := range keys {
		members[group[k]] = append(members[group[k]], k)
	}
	var dirty []int
	for g := range next {
		if len(members[g]) >= 2 {
			dirty = append(dirty, g)
		}
	}
	var refByKey map[key][]key
	var buf []byte
	for len(dirty) > 0 {
		var splitKeys []key
		for _, g := range dirty {
			ms := members[g]
			if len(ms) < 2 {
				continue
			}
			byNorm := make(map[string]int, len(ms))
			norms := make([]string, len(ms))
			parts := 0
			for i, k := range ms {
				buf = appendCanonical(buf[:0], r.named[k].schema, group)
				nm := string(buf)
				norms[i] = nm
				if _, ok := byNorm[nm]; !ok {
					if parts == 0 {
						byNorm[nm] = g
					} else {
						byNorm[nm] = next
						next++
					}
					parts++
				}
			}
			if parts > 1 {
				splitKeys = append(splitKeys, ms...)
				delete(members, g)
				for i, k := range ms {
					ng := byNorm[norms[i]]
					group[k] = ng
					members[ng] = append(members[ng], k)
				}
			}
		}
		if len(splitKeys) == 0 {
			break
		}
		// Lazily compute reverse key dependencies only when a split actually occurred and
		// multi-member groups still remain. Keying by immutable component key ensures transitive
		// splits across newly created group IDs are always caught.
		hasMulti := false
		for _, ms := range members {
			if len(ms) >= 2 {
				hasMulti = true
				break
			}
		}
		if !hasMulti {
			break
		}
		if refByKey == nil {
			refByKey = make(map[key][]key, len(keys))
			for _, ms := range members {
				if len(ms) < 2 {
					continue
				}
				for _, src := range ms {
					seenRef := map[key]bool{}
					collectRefKeys(r.named[src].schema, seenRef)
					for dst := range seenRef {
						refByKey[dst] = append(refByKey[dst], src)
					}
				}
			}
		}
		nextDirtySet := map[int]bool{}
		for _, sk := range splitKeys {
			for _, src := range refByKey[sk] {
				g := group[src]
				if len(members[g]) >= 2 {
					nextDirtySet[g] = true
				}
			}
		}
		dirty = dirty[:0]
		for g := range nextDirtySet {
			dirty = append(dirty, g)
		}
		slices.Sort(dirty)
	}

	// Names per component type identity, then per group.
	types := map[typeID]bool{}
	for _, k := range keys {
		types[k.tid()] = true
	}
	// The app's namer is asked once per component type, in a fixed order, and what it names is out
	// of the default rules: those then run over the types it left alone.
	typeName := map[typeID]string{}
	chosen := map[string]typeID{}
	if r.opt.Namer != nil {
		sorted := slices.SortedFunc(maps.Keys(types), func(a, b typeID) int {
			return strings.Compare(a.goType(), b.goType())
		})
		// Instances that share a package and a short name are given to the namer with their type
		// arguments' packages, so that it can tell them apart.
		same := map[[2]string][]typeID{}
		for _, t := range sorted {
			k := [2]string{t.pkg(), t.short()}
			same[k] = append(same[k], t)
		}
		asked := map[typeID]string{}
		for k, ts := range same {
			for _, t := range ts {
				asked[t] = k[1]
			}
			for _, q := range []argName{argLast, argFull} {
				if !duplicated(ts, asked) {
					break
				}
				for _, t := range ts {
					asked[t] = t.name(q)
				}
			}
		}
		for _, t := range sorted {
			n := r.opt.Namer(t.pkg(), asked[t])
			if n == "" {
				continue
			}
			if n != sanitize(n) {
				return nil, fmt.Errorf("openapi: the schema namer named %s %q, but a component name may use only A-Z a-z 0-9 . - and _", t.goType(), n)
			}
			if prev, ok := chosen[n]; ok {
				return nil, fmt.Errorf("openapi: the schema namer gave %s and %s the same name %q, but each component needs its own", prev.goType(), t.goType(), n)
			}
			chosen[n], typeName[t] = t, n
		}
	}
	short := map[string][]typeID{}
	for t := range types {
		if _, ok := typeName[t]; !ok {
			short[t.short()] = append(short[t.short()], t)
		}
	}
	// A name shared by several types is made longer until each type has one of its own: the
	// package of the type, then the packages of its type arguments, then both.
	steps := []func(t typeID) string{
		func(t typeID) string { return sanitize(lastElem(t.pkg())) + "." + t.short() },
		func(t typeID) string { return t.name(argLast) },
		func(t typeID) string {
			return sanitize(strings.ReplaceAll(t.pkg(), "/", ".")) + "." + t.short()
		},
		func(t typeID) string { return sanitize(lastElem(t.pkg())) + "." + t.name(argLast) },
		func(t typeID) string {
			return sanitize(strings.ReplaceAll(t.pkg(), "/", ".")) + "." + t.name(argFull)
		},
	}
	for base, ts := range short {
		if len(ts) == 1 {
			typeName[ts[0]] = base
			continue
		}
		left := ts
		for _, step := range steps {
			by := map[string][]typeID{}
			for _, t := range left {
				n := step(t)
				by[n] = append(by[n], t)
			}
			left = nil
			for n, us := range by {
				if len(us) == 1 {
					typeName[us[0]] = n
				} else {
					left = append(left, us...)
				}
			}
			if len(left) == 0 {
				break
			}
		}
		if len(left) > 0 {
			slices.SortFunc(left, func(a, b typeID) int { return strings.Compare(a.goType(), b.goType()) })
			return nil, fmt.Errorf("openapi: two different types are both named %s in package %q, so they cannot get distinct component names; give one of them another name", steps[2](left[0]), left[0].pkg())
		}
	}
	for _, t := range slices.SortedFunc(maps.Keys(types), func(a, b typeID) int {
		return strings.Compare(a.goType(), b.goType())
	}) {
		if prev, ok := chosen[typeName[t]]; ok && prev != t {
			return nil, fmt.Errorf("openapi: the schema namer named %s %q, which is the name %s has without it: name both or neither", prev.goType(), typeName[t], t.goType())
		}
	}
	// A type with more than one group is split; count distinct groups.
	groupsOf := map[ident2]map[int]bool{}
	for _, k := range keys {
		if groupsOf[k.id()] == nil {
			groupsOf[k.id()] = map[int]bool{}
		}
		groupsOf[k.id()][group[k]] = true
	}
	hasPlain := map[ident2]bool{}
	for _, k := range keys {
		if !k.f {
			hasPlain[k.id()] = true
		}
	}
	// A reference to a type with no component would be written as "#/components/schemas/".
	refs := map[key]bool{}
	for _, k := range keys {
		clear(refs)
		collectRefKeys(r.named[k].schema, refs)
		for to := range refs {
			if r.named[to] == nil {
				from, gone := k.tid(), to.tid()
				return nil, fmt.Errorf("openapi: the schema of %s refers to %s, which was never made a component, so the document would hold a $ref that names nothing: this is a bug in bites, report it with the two types", from.goType(), gone.goType())
			}
		}
	}
	f := &finalized{names: make(map[key]string, len(keys))}
	used := map[string]key{}
	for _, k := range keys {
		n := typeName[k.tid()]
		if k.v != "" {
			if p := pascal(k.v); p != "" {
				n += "." + p
			} else {
				n += "." + sanitize(k.v) // a tag of punctuation only, such as "_"
			}
		}
		if len(groupsOf[k.id()]) > 1 {
			n += "." + k.m.String()
			// A Form and a JSON Body of one type in one mode differ by the names of their members.
			if k.f && hasPlain[k.id()] {
				n += "Form"
			}
		}
		f.names[k] = n
	}
	// Members of one group share the name of the group's first key.
	first := map[int]string{}
	for _, k := range keys {
		g := group[k]
		if n, ok := first[g]; ok {
			f.names[k] = n
		} else {
			first[g] = f.names[k]
		}
	}
	f.primary = make(map[string]key, len(keys))
	for _, k := range keys {
		n := f.names[k]
		if prev, ok := used[n]; ok && group[prev] != group[k] {
			return nil, fmt.Errorf("openapi: component name %s is taken by two different schemas", n)
		}
		if _, ok := used[n]; ok {
			continue
		}
		used[n] = k
		f.primary[n] = k
	}
	r.final = f
	return f, nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// duplicated reports whether two of ts have one name in names.
func duplicated(ts []typeID, names map[typeID]string) bool {
	seen := map[string]bool{}
	for _, t := range ts {
		if seen[names[t]] {
			return true
		}
		seen[names[t]] = true
	}
	return false
}

// typeID identifies one component type: either a named Go type (owner == nil), or an anonymous
// Body or Form struct owned by a named Input (owner != nil, suf is "Body" or "Form").
type typeID struct {
	t     reflect.Type
	owner reflect.Type
	suf   string
}

func (k key) tid() typeID { return typeID{t: k.t, owner: k.owner, suf: k.suf} }

func (id typeID) pkg() string {
	if id.owner != nil {
		return id.owner.PkgPath()
	}
	return id.t.PkgPath()
}

func (id typeID) short() string { return id.name(argShort) }

// name is the default name of id, with the packages of its type arguments (an anonymous section's
// are its Input's) kept as q says.
func (id typeID) name(q argName) string {
	if id.owner != nil {
		return genericName(id.owner, q) + id.suf
	}
	return genericName(id.t, q)
}

func (id typeID) goType() string {
	if id.owner != nil {
		if id.owner.PkgPath() == "" {
			return shortName(id.owner) + id.suf
		}
		return id.owner.PkgPath() + "." + shortName(id.owner) + id.suf
	}
	return goType(id.t)
}

func (id typeID) sortKey() string {
	if id.owner != nil {
		return id.owner.String() + "\x00" + id.suf
	}
	return id.t.String()
}

// ident2 is what a component is one of: a component type identity, or a variant of a tagged union.
type ident2 struct {
	id typeID
	v  string
}

func (k key) id() ident2 { return ident2{k.tid(), k.v} }

// pascal is a tag written in Pascal case, for the name of a union's variant component: "draft_ref"
// is DraftRef. Anything outside A-Z a-z 0-9 ends a word.
func pascal(tag string) string {
	var b strings.Builder
	up := true
	for _, r := range tag {
		switch {
		case r >= 'a' && r <= 'z':
			if up {
				r -= 'a' - 'A'
			}
			b.WriteRune(r)
			up = false
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
			up = false
		default:
			up = true
		}
	}
	return b.String()
}

// goType says which Go type a message means: its package path and name.
func goType(t reflect.Type) string {
	if t.PkgPath() == "" {
		return t.String()
	}
	return t.PkgPath() + "." + t.Name()
}

func collectRefKeys(v any, out map[key]bool) {
	switch x := v.(type) {
	case refTo:
		out[x.k] = true
	case Schema:
		for _, e := range x {
			collectRefKeys(e, out)
		}
	case []any:
		for _, e := range x {
			collectRefKeys(e, out)
		}
	}
}

// appendCanonical appends a deterministic canonical representation of v to dst without cloning
// maps or invoking encoding/json reflection, replacing each refTo with its current group id.
func appendCanonical(dst []byte, v any, group map[key]int) []byte {
	switch x := v.(type) {
	case nil:
		return append(dst, "null"...)
	case refTo:
		dst = append(dst, `"#g`...)
		dst = strconv.AppendInt(dst, int64(group[x.k]), 10)
		return append(dst, '"')
	case Schema:
		dst = append(dst, '{')
		var keyBuf [16]string
		ks := keyBuf[:0]
		if len(x) > len(keyBuf) {
			ks = make([]string, 0, len(x))
		}
		for k := range x {
			ks = append(ks, k)
		}
		slices.Sort(ks)
		for i, k := range ks {
			if i > 0 {
				dst = append(dst, ',')
			}
			dst = strconv.AppendQuote(dst, k)
			dst = append(dst, ':')
			dst = appendCanonical(dst, x[k], group)
		}
		return append(dst, '}')
	case []any:
		dst = append(dst, '[')
		for i, e := range x {
			if i > 0 {
				dst = append(dst, ',')
			}
			dst = appendCanonical(dst, e, group)
		}
		return append(dst, ']')
	case []string:
		dst = append(dst, '[')
		for i, s := range x {
			if i > 0 {
				dst = append(dst, ',')
			}
			dst = strconv.AppendQuote(dst, s)
		}
		return append(dst, ']')
	case string:
		return strconv.AppendQuote(dst, x)
	case bool:
		return strconv.AppendBool(dst, x)
	case int:
		return strconv.AppendInt(dst, int64(x), 10)
	case int64:
		return strconv.AppendInt(dst, x, 10)
	case uint64:
		return strconv.AppendUint(dst, x, 10)
	case float64:
		return strconv.AppendFloat(dst, x, 'g', -1, 64)
	default:
		b, _ := json.Marshal(x)
		return append(dst, b...)
	}
}

func lastElem(p string) string {
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		return p[i+1:]
	}
	return p
}

// shortName is the type name without its package, with a generic instance's type arguments
// reduced to their own short names: Page[example.com/users.User] is Page_User, Page[[]users.User]
// is Page_ListUser and Page[*users.User] is Page_PtrUser.
func shortName(t reflect.Type) string { return genericName(t, argShort) }

// argName says how much of a type argument's package a name keeps.
type argName int

const (
	argShort argName = iota // User
	argLast                 // users.User
	argFull                 // example.com.users.User
)

// genericName is the type's name with each type argument written as q says.
func genericName(t reflect.Type, q argName) string {
	// A slice and a pointer are written as marks, which survive the split at brackets.
	n := strings.ReplaceAll(t.Name(), "[]", "\x01")
	n = strings.ReplaceAll(n, "*", "\x02")
	var parts []string
	for tok := range strings.FieldsFuncSeq(n, func(r rune) bool { return r == '[' || r == ']' || r == ',' }) {
		var mods strings.Builder
		for len(tok) > 0 && (tok[0] == '\x01' || tok[0] == '\x02') {
			if tok[0] == '\x01' {
				mods.WriteString("List")
			} else {
				mods.WriteString("Ptr")
			}
			tok = tok[1:]
		}
		full := tok
		tok = lastElem(tok)
		if i := strings.LastIndexByte(tok, '.'); i >= 0 {
			switch q {
			case argShort:
				tok = tok[i+1:]
			case argFull:
				tok = strings.ReplaceAll(full, "/", ".")
			}
		}
		if tok = mods.String() + tok; tok != "" {
			parts = append(parts, sanitize(tok))
		}
	}
	return strings.Join(parts, "_")
}

// sanitize keeps the characters OpenAPI allows in a component name.
func sanitize(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-', r == '_':
			return r
		}
		return '_'
	}, s)
}
