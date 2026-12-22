package vet

import (
	"go/ast"
	"go/token"
	"go/types"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// sources are the tag keys that say where a field's value comes from.
var sources = []string{"path", "query", "header", "cookie"}

// inputField is one text value of an Input.
type inputField struct {
	name   string // the wire name
	goName string
	typ    types.Type
	pos    token.Pos
}

// input is an Input struct as the framework reads it (ADR 0010).
type input struct {
	name     string
	named    *types.Named // nil for an anonymous Input
	fields   map[string][]inputField
	body     types.Type // the Body field's type, or nil
	form     types.Type // the Form field's type, or nil
	provided bool       // a field a Provider fills, which reads query, header and cookie keys of its own
}

// input reads t as an Input, or returns nil for a type that is not a struct (the framework
// refuses it, or it is a type parameter the source does not fix).
func (a *analysis) input(t types.Type) *input {
	t = types.Unalias(t)
	st, ok := t.Underlying().(*types.Struct)
	if !ok || bitesNamed(t) == "Request" {
		return nil
	}
	in := &input{name: typeName(t), fields: map[string][]inputField{}}
	in.named, _ = t.(*types.Named)
	var walk func(st *types.Struct, seen map[*types.Struct]bool)
	walk = func(st *types.Struct, seen map[*types.Struct]bool) {
		if seen[st] {
			return
		}
		seen[st] = true
		for i := range st.NumFields() {
			f := st.Field(i)
			tag := reflect.StructTag(st.Tag(i))
			if f.Anonymous() {
				if inner, ok := f.Type().Underlying().(*types.Struct); ok && holdsSources(inner) {
					walk(inner, seen)
					continue
				}
			}
			source, value := "", ""
			for _, k := range sources {
				if v, ok := tag.Lookup(k); ok {
					source, value = k, v
					break
				}
			}
			switch {
			case bitesNamed(f.Type()) == "Request":
			case source != "":
				name, _, _ := strings.Cut(value, ",")
				in.fields[source] = append(in.fields[source], inputField{name: name, goName: f.Name(), typ: f.Type(), pos: f.Pos()})
			case f.Name() == "Body":
				in.body = f.Type()
			case f.Name() == "Form":
				in.form = f.Type()
			default:
				in.provided = true
			}
		}
	}
	walk(st, map[*types.Struct]bool{})
	return in
}

// holdsSources reports whether an embedded struct's fields join the Input.
func holdsSources(st *types.Struct) bool {
	for i := range st.NumFields() {
		f := st.Field(i)
		if f.Name() == "Body" || f.Name() == "Form" || bitesNamed(f.Type()) == "Request" {
			return true
		}
		tag := reflect.StructTag(st.Tag(i))
		for _, k := range sources {
			if _, ok := tag.Lookup(k); ok {
				return true
			}
		}
		if f.Anonymous() {
			if inner, ok := f.Type().Underlying().(*types.Struct); ok && holdsSources(inner) {
				return true
			}
		}
	}
	return false
}

// typeName is a type as it is written in Go source, without import paths.
func typeName(t types.Type) string {
	return types.TypeString(t, func(p *types.Package) string { return "" })
}

// invalidAt checks every InvalidAt the handler, or the Input's Validate method, calls with a
// constant location against the Input's wire names.
func (a *analysis) invalidAt(h handler, in *input) {
	if h.body != nil {
		a.invalidAtIn(h.p, h.body, in)
	}
	if in.named == nil {
		return
	}
	for i := range in.named.NumMethods() {
		m := in.named.Method(i)
		if m.Name() != "Validate" {
			continue
		}
		// The Input's package may be one of the loaded ones, whose names are its FullName.
		if f, ok := a.funcs[m.Origin().FullName()]; ok {
			a.invalidAtIn(f.p, f.decl.Body, in)
		}
	}
}

func (a *analysis) invalidAtIn(p *pkg, body *ast.BlockStmt, in *input) {
	ast.Inspect(body, func(n ast.Node) bool {
		c, ok := n.(*ast.CallExpr)
		if !ok || len(c.Args) == 0 {
			return true
		}
		fn, _ := a.callee(p, c)
		if fn == nil || !isBites(fn.Pkg()) || fn.Name() != "InvalidAt" {
			return true
		}
		loc, ok := constString(p, c.Args[0])
		if !ok {
			return true
		}
		if why := a.lacks(in, loc); why != "" {
			a.report(c.Args[0].Pos(), CheckInvalidAt, "InvalidAt(%q) names nothing in the Input %s of the route: %s", loc, in.name, why)
		}
		return true
	})
}

// lacks says why loc is not a wire location of in, or "" when it is one. What the types cannot
// say (a map's keys, an any, a type that decodes itself) is accepted.
func (a *analysis) lacks(in *input, loc string) string {
	section, rest := loc, ""
	if i := strings.IndexAny(loc, ".["); i >= 0 {
		section, rest = loc[:i], loc[i:]
	}
	section = strings.ToLower(section)
	switch section {
	case "path", "query", "header", "cookie":
		if in.provided && section != "path" {
			return ""
		}
		return textLacks(section, rest, in.fields[section])
	case "body":
		if in.body == nil {
			return "it has no Body field"
		}
		if rest == "" {
			return ""
		}
		return a.bodyLacks(in.body, rest)
	case "form":
		if in.form == nil {
			return "it has no Form field"
		}
		if rest == "" {
			return ""
		}
		return a.formLacks(in.form, rest)
	}
	return "a location starts with path, query, header, cookie, body or form"
}

func textLacks(section, rest string, fields []inputField) string {
	names := make([]string, len(fields))
	for i, f := range fields {
		names[i] = f.name
	}
	have := func() string {
		if len(names) == 0 {
			return "it has no field tagged " + section
		}
		return "its " + section + " fields are " + strings.Join(names, ", ")
	}
	if rest == "" {
		if len(fields) == 0 {
			return have()
		}
		return ""
	}
	name, ok := strings.CutPrefix(rest, ".")
	if !ok {
		return have()
	}
	for _, f := range fields {
		if len(name) < len(f.name) || !strings.EqualFold(name[:len(f.name)], f.name) {
			continue
		}
		tail := name[len(f.name):]
		if tail == "" || isIndexes(tail) {
			return ""
		}
		if _, isMap := f.typ.Underlying().(*types.Map); isMap && (tail[0] == '.' || tail[0] == '[') {
			return ""
		}
	}
	return have()
}

// isIndexes reports whether s is one or more list indexes, [2] or [].
func isIndexes(s string) bool {
	for s != "" {
		end := strings.IndexByte(s, ']')
		if s[0] != '[' || end < 0 {
			return false
		}
		if _, err := strconv.Atoi(s[1:end]); err != nil && end != 1 {
			return false
		}
		s = s[end+1:]
	}
	return true
}

// member is one member a struct has on the wire.
type member struct {
	name   string // the tag's name, or the Go name when tagged is false
	tagged bool
	typ    types.Type
}

// members lists the members of a struct as tag (json or form) names them.
func members(st *types.Struct, tag string, seen map[*types.Struct]bool) []member {
	if seen[st] {
		return nil
	}
	seen[st] = true
	var out []member
	for i := range st.NumFields() {
		f := st.Field(i)
		v, has := reflect.StructTag(st.Tag(i)).Lookup(tag)
		name, _, _ := strings.Cut(v, ",")
		if name == "-" {
			continue
		}
		if f.Anonymous() && name == "" {
			t := f.Type()
			if p, ok := t.Underlying().(*types.Pointer); ok {
				t = p.Elem()
			}
			if inner, ok := t.Underlying().(*types.Struct); ok && bitesNamed(t) == "" {
				out = append(out, members(inner, tag, seen)...)
				continue
			}
		}
		if !f.Exported() {
			continue
		}
		if has && name != "" {
			out = append(out, member{name, true, f.Type()})
		} else {
			out = append(out, member{f.Name(), false, f.Type()})
		}
	}
	return out
}

// matches reports whether seg, a segment of a location, is the wire name of m. An untagged member
// is named by the app's naming policy and compared with that name exactly. When the source does
// not say which of snake_case and camelCase applies, the two differ only in case and underscores,
// which are ignored; with a policy of the app's own any name is accepted.
func (a *analysis) matches(m member, seg string) bool {
	if m.tagged {
		return strings.EqualFold(m.name, seg)
	}
	if a.custom {
		return true
	}
	if policy := a.policy(); policy != nil {
		return policy(m.name) == seg
	}
	return fold(m.name) == fold(seg)
}

func fold(s string) string {
	return strings.ToLower(strings.NewReplacer("_", "", "-", "").Replace(s))
}

// bodyLacks walks a Body type by rest, such as .items[2].qty.
func (a *analysis) bodyLacks(t types.Type, rest string) string {
	for rest != "" {
		t = types.Unalias(t)
		switch bitesNamed(t) {
		case "Opt", "Null", "Raw", "RawJSON":
			if args := t.(*types.Named).TypeArgs(); args.Len() == 1 {
				t = args.At(0)
				continue
			}
		case "Upload", "BodyReader":
			return "a " + bitesNamed(t) + " body has no members"
		}
		if p, ok := t.Underlying().(*types.Pointer); ok {
			t = p.Elem()
			continue
		}
		if opaque(t) {
			return ""
		}
		switch u := t.Underlying().(type) {
		case *types.Interface, *types.Map, *types.TypeParam:
			return ""
		case *types.Slice:
			if isByte(u.Elem()) {
				return "a []byte has no members"
			}
			tail, ok := cutIndex(rest)
			if !ok {
				return "it is a list, so name an element first, as [0]"
			}
			t, rest = u.Elem(), tail
		case *types.Array:
			tail, ok := cutIndex(rest)
			if !ok {
				return "it is a list, so name an element first, as [0]"
			}
			t, rest = u.Elem(), tail
		case *types.Struct:
			name, ok := strings.CutPrefix(rest, ".")
			if !ok {
				return typeName(t) + " is not a list"
			}
			ms := members(u, "json", map[*types.Struct]bool{})
			if slices.ContainsFunc(ms, func(m member) bool { return m.name == "XMLName" }) {
				return ""
			}
			seg, tail := name, ""
			if i := strings.IndexAny(name, ".["); i >= 0 {
				seg, tail = name[:i], name[i:]
			}
			i := slices.IndexFunc(ms, func(m member) bool { return a.matches(m, seg) })
			if i < 0 {
				return typeName(t) + " has no member " + strconv.Quote(seg) + "; it has " + a.memberNames(ms)
			}
			t, rest = ms[i].typ, tail
		default:
			return typeName(t) + " has no members"
		}
	}
	return ""
}

func (a *analysis) formLacks(t types.Type, rest string) string {
	st, ok := t.Underlying().(*types.Struct)
	if !ok {
		return ""
	}
	name, ok := strings.CutPrefix(rest, ".")
	if !ok {
		return "a form member is named form.<name>"
	}
	seg, tail := name, ""
	if i := strings.IndexByte(name, '['); i >= 0 {
		seg, tail = name[:i], name[i:]
	}
	ms := members(st, "form", map[*types.Struct]bool{})
	if !slices.ContainsFunc(ms, func(m member) bool { return a.matches(m, seg) }) || (tail != "" && !isIndexes(tail)) {
		return "the Form has no member " + strconv.Quote(name) + "; it has " + a.memberNames(ms)
	}
	return ""
}

func (a *analysis) memberNames(ms []member) string {
	if len(ms) == 0 {
		return "none"
	}
	names := make([]string, len(ms))
	for i, m := range ms {
		names[i] = m.name
		switch policy := a.policy(); {
		case m.tagged:
		case policy != nil && !a.custom:
			names[i] = policy(m.name)
		default:
			names[i] = m.name + " (named by the app's naming policy)"
		}
	}
	return strings.Join(names, ", ")
}

// opaque reports whether t reads itself, so its members are not the struct's.
func opaque(t types.Type) bool {
	if _, ok := t.Underlying().(*types.Interface); ok {
		return true
	}
	for _, name := range []string{"UnmarshalJSON", "UnmarshalText", "UnmarshalJSONFrom"} {
		if o, _, _ := types.LookupFieldOrMethod(t, true, nil, name); o != nil {
			if _, ok := o.(*types.Func); ok {
				return true
			}
		}
	}
	return false
}

func isByte(t types.Type) bool {
	b, ok := t.Underlying().(*types.Basic)
	return ok && b.Kind() == types.Uint8
}

func cutIndex(rest string) (string, bool) {
	if !strings.HasPrefix(rest, "[") {
		return rest, false
	}
	end := strings.IndexByte(rest, ']')
	if end < 0 || !isIndexes(rest[:end+1]) {
		return rest, false
	}
	return rest[end+1:], true
}
