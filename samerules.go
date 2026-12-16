package bites

import (
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"

	"github.com/nevindra/bites/internal/jsoncodec"
	"github.com/nevindra/bites/internal/wire"
	"github.com/nevindra/bites/internal/xmlcodec"
)

// The fields of one type carry one set of rules (ADR 0123). A rule is a tag on each field
// (decisions D1), so a named type used in several fields is bounded only where a tag says so: a
// field that leaves the tag out accepts what its siblings refuse, and nothing says so. Check
// compares the value rules of every field of a named type across every Input of the app, and
// refuses a type whose fields disagree, naming each field, its rules and the line of its route.
// It runs once, at Check, over the plans the routes compiled; nothing of it runs per request.

// ruleSite is one field of a compared type: where it is and the rules it carries, as text.
type ruleSite struct {
	route, where string // "POST /keyspaces" and the file and line of its call
	goPath, loc  string // CreateKeyspace.Body.Name and body.name
	rules        string // `validate:"min=1,max=64"`, or "" for no rule
}

// ruleSites collects the sites of every compared type, in the order the types are first seen.
type ruleSites struct {
	naming wire.Policy
	byType map[reflect.Type][]ruleSite
	order  []reflect.Type
	seen   map[reflect.Type]bool // the struct types already walked: their members' tags are fixed

	route, where string // the route being walked
}

// checkSameRules is the comparison of ADR 0123, over every typed route Check compiled.
func (a *App) checkSameRules() []*RegistrationError {
	a.mu.Lock()
	wires, sockets := a.wires, a.sockets
	naming := a.naming
	a.mu.Unlock()
	s := &ruleSites{naming: naming, byType: map[reflect.Type][]ruleSite{}, seen: map[reflect.Type]bool{}}
	for _, w := range wires {
		s.route, s.where = w.method+" "+w.pattern, w.where
		s.input(w.inT, w.in)
	}
	for _, sk := range sockets {
		s.route, s.where = sk.route, sk.where
		s.input(sk.inT, sk.in)
		s.json(sk.msgT, nil, typeLabel(sk.msgT), "message")
	}
	var errs []*RegistrationError
	for _, t := range s.order {
		sites := s.byType[t]
		differ := false
		for _, st := range sites[1:] {
			if st.rules != sites[0].rules {
				differ = true
				break
			}
		}
		if differ {
			errs = append(errs, sameRulesRefusal(t, sites))
		}
	}
	return errs
}

// sameRulesRefusal is the message of a type whose fields carry different rules: the type, what to
// change, then one line a field.
func sameRulesRefusal(t reflect.Type, sites []ruleSite) *RegistrationError {
	var b strings.Builder
	base := "its base type"
	if k := t.Kind(); k != reflect.Slice && k != reflect.Map {
		base = "plain " + k.String()
	}
	fmt.Fprintf(&b, "the fields of type %s carry different rules, so one accepts a value another refuses: put the same validate and pattern tags on each, or check the value in an UnmarshalText of %s and drop the tags; a field whose rules differ on purpose takes another type (%s, or a type of its own)", t, t, base)
	for _, st := range sites {
		rules := st.rules
		if rules == "" {
			rules = "no rule"
		}
		fmt.Fprintf(&b, "\n\t%s: %s (%s): %s, registered at %s", st.route, st.goPath, st.loc, rules, st.where)
	}
	return &RegistrationError{msg: b.String()}
}

// isFrameworkPkg reports whether pkg is the core module or one of its framework packages or
// first-party modules, whose named types are framework vocabulary rather than application types.
func isFrameworkPkg(pkg string) bool {
	if pkg == wire.PublicPath {
		return true
	}
	sub, ok := strings.CutPrefix(pkg, wire.PublicPath+"/")
	if !ok {
		return false
	}
	head, _, _ := strings.Cut(sub, "/")
	switch head {
	case "bitetest", "httpclient", "idempotency", "internal", "job", "limit",
		"middleware", "migrate", "modules", "observe", "realtime", "seal",
		"session", "stdhttp", "storage":
		return true
	}
	return false
}

// comparedType reports whether the fields of t are compared: a named type of the application
// whose values a rule tag can bound (a string, a number, a list or a map). A type that decodes
// itself takes no rule tag, so its fields cannot disagree; the framework's own types (Opt, the
// modules' types) are its vocabulary, not the application's.
func comparedType(t reflect.Type) bool {
	if t.Name() == "" || t.PkgPath() == "" {
		return false // unnamed, or predeclared: string, int
	}
	if isFrameworkPkg(t.PkgPath()) {
		return false
	}
	switch k := t.Kind(); {
	case k == reflect.String, k >= reflect.Int && k <= reflect.Uint64, k == reflect.Float32, k == reflect.Float64:
	case k == reflect.Slice && t.Elem().Kind() != reflect.Uint8, k == reflect.Map:
	default:
		return false
	}
	pt := reflect.PointerTo(t)
	return !pt.Implements(textUnmarshalerType) && !pt.Implements(jsonUnmarshalerType)
}

// value notes a field's value of type t and the rules r that apply to it, and the elements of a
// list or a map with r's rules after dive. It does not look into a struct: the codec walks do.
func (s *ruleSites) value(t reflect.Type, r *wire.FieldRules, goPath, loc string) {
	for {
		k, elem, _, _ := wire.PresenceOf(t)
		if k == wire.None {
			break
		}
		t = elem
	}
	if comparedType(t) {
		if _, ok := s.byType[t]; !ok {
			s.order = append(s.order, t)
		}
		s.byType[t] = append(s.byType[t], ruleSite{route: s.route, where: s.where, goPath: goPath, loc: loc, rules: ruleText(r)})
	}
	switch t.Kind() {
	case reflect.Slice, reflect.Array, reflect.Map:
		if t == bytesType || implementsText(t) {
			return
		}
		var er *wire.FieldRules
		if r != nil {
			er = r.Elem
		}
		s.value(t.Elem(), er, goPath+"[]", loc+"[]")
	}
}

// socketRules is what a WebSocket route keeps for checkSameRules: its Input and the type of the
// messages a client sends, which decode as a Body does.
type socketRules struct {
	route, where string
	inT          reflect.Type
	in           *inputPlan
	msgT         reflect.Type
}

// input notes every field of a route's Input of type inT, compiled as p: its text fields, its
// Form members, and its Body with every member at any depth.
func (s *ruleSites) input(inT reflect.Type, p *inputPlan) {
	for _, sec := range []*textSection{p.path, p.query, p.header, p.cookie} {
		s.section(sec)
	}
	b := p.body
	if b == nil {
		return
	}
	label := typeLabel(inT)
	switch b.kind {
	case bodyForm, bodyMultipart:
		s.section(b.form)
	case bodyJSON, bodyRaw, bodyXML:
		bf, ok := inT.FieldByName("Body")
		if !ok {
			return
		}
		t := bodyValueType(bf.Type)
		if isOwn(t, "Raw[") {
			t = t.Field(0).Type
		}
		if b.xdec != nil {
			if sh, err := xmlcodec.Describe(t, xmlcodec.Options{}); err == nil {
				s.xml(sh, label+".Body", "body")
			}
			return
		}
		s.json(t, &b.rules, label+".Body", "body")
	}
}

// section notes the fields of a path, query, header or cookie section, or of a Form.
func (s *ruleSites) section(sec *textSection) {
	if sec == nil {
		return
	}
	for i := range sec.fields {
		f := &sec.fields[i]
		if f.file != nil {
			continue
		}
		s.value(f.ft, &f.rules, f.goPath, f.loc)
	}
}

// json notes a JSON value of type t with rules r, and its members by the names the codec gives
// them. A struct type is walked once for the whole app, since its members' tags are its own.
func (s *ruleSites) json(t reflect.Type, r *wire.FieldRules, goPath, loc string) {
	s.value(t, r, goPath, loc)
	for {
		k, elem, _, _ := wire.PresenceOf(t)
		if k == wire.None {
			break
		}
		t = elem
	}
	switch t.Kind() {
	case reflect.Slice, reflect.Array, reflect.Map:
		if t == bytesType || implementsText(t) {
			return
		}
		s.jsonStruct(t.Elem(), goPath+"[]", loc+"[]")
	case reflect.Struct:
		s.jsonStruct(t, goPath, loc)
	}
}

// jsonStruct walks the members of t when it is a struct the JSON codec reads member by member.
// The rules of the value that holds t were noted by json; an element that is a list again is
// walked through json with no rules, which value has already noted.
func (s *ruleSites) jsonStruct(t reflect.Type, goPath, loc string) {
	for {
		k, elem, _, _ := wire.PresenceOf(t)
		if k == wire.None {
			break
		}
		t = elem
	}
	switch t.Kind() {
	case reflect.Slice, reflect.Array, reflect.Map:
		if t != bytesType && !implementsText(t) {
			s.jsonStruct(t.Elem(), goPath+"[]", loc+"[]")
		}
		return
	case reflect.Struct:
	default:
		return
	}
	if s.seen[t] || implementsText(t) || reflect.PointerTo(t).Implements(jsonUnmarshalerType) {
		return
	}
	s.seen[t] = true
	for i := range t.NumField() {
		f := t.Field(i)
		if jsoncodec.Inlined(f) {
			s.jsonStruct(f.Type, goPath, loc)
			continue
		}
		if !f.IsExported() {
			continue
		}
		name := s.naming(f.Name)
		if v, ok := f.Tag.Lookup("json"); ok {
			n, _, _ := strings.Cut(v, ",")
			if n == "-" {
				continue
			}
			if n != "" {
				name = n
			}
		}
		// The route compiled, so the tags parse; a member whose tags do not is the route's
		// refusal already.
		r, _ := wire.ParseFieldRules(f, wire.PlaceBody)
		s.json(f.Type, &r, goPath+"."+f.Name, loc+"."+name)
	}
}

// xml notes the members of an XML struct, located as the XML codec locates them.
func (s *ruleSites) xml(sh *xmlcodec.Shape, goPath, loc string) {
	if sh.Type != nil {
		if s.seen[sh.Type] {
			return
		}
		s.seen[sh.Type] = true
	}
	for i := range sh.Members {
		m := &sh.Members[i]
		mloc := loc + "." + m.Loc
		if m.Text {
			mloc = loc
		}
		gp := m.GoPath
		if gp == "" {
			gp = goPath
		}
		if !m.Group {
			s.value(m.Field, &m.Rules, gp, mloc)
		}
		if m.Struct != nil {
			s.xml(m.Struct, gp, mloc)
		}
	}
}

// ruleText is the value rules of r as the tags that state them, in one order whatever order they
// were written in, so two fields compare equal when their rules are: `validate:"min=1,max=64"`,
// `validate:"dive,email"`, `pattern:"^[a-z]+$"`. A default, an example and readonly are not
// value rules and are left out. "" is no rule.
func ruleText(r *wire.FieldRules) string {
	var words []string
	var pat string
	for lv, first := r, true; lv != nil; lv, first = lv.Elem, false {
		if !first {
			words = append(words, "dive")
		}
		words = append(words, levelWords(lv)...)
		if lv.Con.Pat != nil {
			pat = lv.Con.Pat.Src
		}
	}
	for len(words) > 0 && words[len(words)-1] == "dive" {
		words = words[:len(words)-1]
	}
	var out []string
	if len(words) > 0 {
		out = append(out, "validate:"+strconv.Quote(strings.Join(words, ",")))
	}
	if pat != "" {
		out = append(out, "pattern:"+strconv.Quote(pat))
	}
	return strings.Join(out, " ")
}

// levelWords is the validate words of one level of r: the value's own, or one after a dive.
func levelWords(r *wire.FieldRules) []string {
	var w []string
	count := func(lo, hi int, unbounded bool) {
		switch {
		case !unbounded && lo == hi:
			w = append(w, "len="+strconv.Itoa(lo))
		default:
			if lo > 0 {
				w = append(w, "min="+strconv.Itoa(lo))
			}
			if !unbounded {
				w = append(w, "max="+strconv.Itoa(hi))
			}
		}
	}
	c := &r.Con
	switch c.Kind {
	case wire.ConLength:
		count(c.MinLen, c.MaxLen, c.MaxLen < 0)
	case wire.ConMin:
		if !c.NoMin {
			w = append(w, "min="+strconv.FormatInt(c.MinInt, 10))
		}
		if c.HasMax {
			w = append(w, "max="+strconv.FormatInt(c.MaxInt, 10))
		}
		if c.MulInt != 0 {
			w = append(w, "multipleof="+strconv.FormatInt(c.MulInt, 10))
		}
	case wire.ConFloat:
		f := func(v float64) string { return strconv.FormatFloat(v, 'g', -1, 64) }
		if !c.NoMin {
			if c.ExMin {
				w = append(w, "gt="+f(c.MinF))
			} else {
				w = append(w, "min="+f(c.MinF))
			}
		}
		if c.HasMax {
			if c.ExMax {
				w = append(w, "lt="+f(c.MaxF))
			} else {
				w = append(w, "max="+f(c.MaxF))
			}
		}
		if c.MulF != 0 {
			w = append(w, "multipleof="+f(c.MulF))
		}
	}
	if c.Fmt != nil {
		w = append(w, strings.ReplaceAll(c.Fmt.Name, "-", ""))
	}
	if it := r.Items; it != nil {
		if it.Bounded {
			count(it.Min, it.Max, it.Max == math.MaxInt)
		}
		if it.Dup != nil {
			w = append(w, "unique")
		}
	}
	if m := r.Members; m != nil {
		count(m.Min, m.Max, m.Max == math.MaxInt)
	}
	if len(r.Enum) > 0 {
		w = append(w, "oneof="+strings.Join(r.Enum, " "))
	}
	if r.Elem == nil && len(w) == 0 {
		return nil
	}
	return w
}
