package openapi

import (
	"maps"
	"reflect"
	"slices"

	"github.com/nevindra/bites/internal/wire"
	"github.com/nevindra/bites/internal/xmlcodec"
)

// MediaXML is the media type an XML body is described with (ADR 0120).
const MediaXML = "application/xml"

// XMLSchema describes t, a struct with an XMLName field, as the XML codec reads (m Request or
// RequestOpen) or writes it (m Response): an object whose properties carry the OpenAPI xml object
// (name, namespace, attribute, wrapped), from the codec's own plan, so the document cannot name an
// element the wire does not carry. The struct is written in place, not as a component: a component
// is a JSON shape, and the same Go type is never both. The text of an element (,chardata), which
// the xml object of OpenAPI 3.1 cannot state, is a property marked x-nodeType text, the name
// OpenAPI 3.2 gives it.
func (r *Registry) XMLSchema(t reflect.Type, m Mode) (Schema, error) {
	return r.XMLBodySchema(t, m, nil)
}

// XMLBodySchema is XMLSchema for the Body of an Input, whose own Descriptions and
// DeprecatedFields (docs, which may be nil) describe the fields of an anonymous struct.
func (r *Registry) XMLBodySchema(t reflect.Type, m Mode, docs *SectionDocs) (Schema, error) {
	o := xmlcodec.Options{AllowUnknown: m == RequestOpen, Formats: r.opt.Formats}
	describe := xmlcodec.Describe
	if m == Response {
		describe = xmlcodec.DescribeAnswer
	}
	sh, err := describe(t, o)
	if err != nil {
		return nil, err
	}
	// g carries the docs of the unnamed structs, and which keys named a field (gen.unusedDocs).
	g := &gen{r: r, m: m}
	if !docs.empty() {
		g.docs, g.docUsed = docs, map[string]bool{}
	}
	s, err := g.xmlObject(sh, "")
	if err != nil {
		return nil, err
	}
	if g.docs != nil {
		if err := g.unusedDocs(); err != nil {
			return nil, err
		}
	}
	x := Schema{"name": sh.Local}
	if sh.Space != "" {
		x["namespace"] = sh.Space
	}
	s["xml"] = x
	return s, nil
}

// xmlStruct is what a member needs of the struct that holds it: a group's members are the fields
// of the struct that holds the group.
type xmlStruct struct {
	t          reflect.Type
	goPath     string
	descs      map[string]string
	deprecated map[string]bool
}

// xmlObject is the object schema of a struct; space is the namespace its element is in, which a
// member element in the same one does not repeat.
func (g *gen) xmlObject(sh *xmlcodec.Shape, space string) (Schema, error) {
	st := xmlStruct{t: sh.Type, goPath: sh.GoPath}
	if sh.Space != "" {
		space = sh.Space
	}
	var rels []string
	var walk func(members []xmlcodec.Member)
	walk = func(members []xmlcodec.Member) {
		for _, mb := range members {
			if mb.Group {
				walk(mb.Struct.Members)
				continue
			}
			rels = append(rels, st.rel(mb.GoPath))
		}
	}
	walk(sh.Members)
	if g.r.opt.Descriptions != nil {
		st.descs = g.r.opt.Descriptions(st.t)
		if err := checkDocKeys(st.t, "", slices.Sorted(maps.Keys(st.descs)), rels); err != nil {
			return nil, err
		}
	}
	if g.r.opt.DeprecatedFields != nil {
		names := slices.Sorted(slices.Values(g.r.opt.DeprecatedFields(st.t)))
		if err := checkDocKeys(st.t, "DeprecatedFields", names, rels); err != nil {
			return nil, err
		}
		st.deprecated = map[string]bool{}
		for _, n := range names {
			st.deprecated[n] = true
		}
	}
	// The Input's keys describe an unnamed struct; a named one describes its own.
	docs := g.docs
	if docs != nil && st.t.Name() != "" {
		g.docs = nil
	}
	if g.docs != nil {
		g.walked = true
	}
	defer func() { g.docs = docs }()
	return g.xmlMembers(sh.Members, st, space)
}

func (st xmlStruct) rel(goPath string) string {
	if len(goPath) > len(st.goPath)+1 && goPath[:len(st.goPath)] == st.goPath && goPath[len(st.goPath)] == '.' {
		return goPath[len(st.goPath)+1:]
	}
	return goName(goPath)
}

// xmlMembers is the object whose properties are members, of the struct st or a group in it.
func (g *gen) xmlMembers(members []xmlcodec.Member, st xmlStruct, space string) (Schema, error) {
	s := Schema{"type": "object"}
	props := Schema{}
	var required []any
	for _, mb := range members {
		ms, err := g.xmlMember(mb, st, space)
		if err != nil {
			return nil, err
		}
		key := mb.Local
		if mb.Text {
			key = "#text" // the text has no name of its own; x-nodeType says what it is
		}
		if _, exists := props[key]; exists {
			if mb.Attr {
				key = "@" + key
			} else if mb.Space != "" {
				key = mb.Space + ":" + key
			}
		}
		props[key] = ms
		if xmlRequired(mb, g.m) && !slices.Contains(required, any(key)) {
			required = append(required, key)
		}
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

// xmlRequired reports whether a document always holds mb: one a client must send (Request), or
// one the encoder always writes (Response).
func xmlRequired(mb xmlcodec.Member, m Mode) bool {
	if mb.Group {
		// The element of a group is written and demanded only for what is in it.
		return slices.ContainsFunc(mb.Struct.Members, func(in xmlcodec.Member) bool { return xmlRequired(in, m) })
	}
	k, _, _, _ := wire.PresenceOf(mb.Field)
	switch {
	case mb.ReadOnly: // the server's: it always answers one that cannot be absent
		return m == Response && k != wire.Optional && !mb.List
	case mb.List: // an empty list writes nothing, and only a count rule demands one of a client
		return m != Response && mb.Rules.Items != nil && mb.Rules.Items.Min > 0
	}
	return !mb.Optional
}

// xmlMember is the schema of one member, with its xml object.
func (g *gen) xmlMember(mb xmlcodec.Member, st xmlStruct, space string) (Schema, error) {
	x := Schema{}
	// An element in its parent's namespace inherits it; an attribute with no prefix is in no
	// namespace whatever its element's is (XML Namespaces 1.0 §6.2), so it states its own.
	if mb.Space != "" && (mb.Attr || mb.Space != space) {
		x["namespace"] = mb.Space
	}
	childSpace := space
	if mb.Space != "" {
		childSpace = mb.Space
	}
	rel := ""
	if !mb.Group {
		rel = st.rel(mb.GoPath)
	}
	dotted := g.path + goName(mb.GoPath)
	path := g.path
	if g.docs != nil && !mb.Group {
		g.docSeen = append(g.docSeen, dotted)
		g.path = dotted + "."
	}
	defer func() { g.path = path }()

	var s Schema
	var err error
	switch {
	case mb.Group:
		inner := mb.Struct.Members
		if len(inner) == 1 && inner[0].List {
			// Items>Item: a list wrapped in an element of its own, which OpenAPI states as a wrapped array.
			arr, err := g.xmlMember(inner[0], st, childSpace)
			if err != nil {
				return nil, err
			}
			ax, _ := arr["xml"].(Schema)
			if ax == nil {
				ax = Schema{}
			}
			ax["name"], ax["wrapped"] = mb.Local, true
			arr["xml"] = ax
			return arr, nil
		}
		if s, err = g.xmlMembers(inner, st, childSpace); err != nil {
			return nil, err
		}
	case mb.List:
		var item Schema
		if mb.Struct != nil {
			item, err = g.xmlObject(mb.Struct, childSpace)
		} else {
			item, err = g.r.xmlLeaf(mb.Value, g.m)
		}
		if err != nil {
			return nil, err
		}
		ix := Schema{"name": mb.Local}
		if ns, ok := x["namespace"]; ok {
			ix["namespace"] = ns
		}
		item["xml"] = ix
		s = Schema{"type": "array", "items": item}
		if s, err = g.r.WithRules(s, mb.GoPath, mb.Field, &mb.Rules, g.m, true); err != nil {
			return nil, err
		}
		x["wrapped"] = false
		delete(x, "namespace")
	case mb.Struct != nil:
		s, err = g.xmlObject(mb.Struct, childSpace)
		if err != nil {
			return nil, err
		}
	default:
		s, err = g.r.xmlLeaf(mb.Value, g.m)
		if err != nil {
			return nil, err
		}
		if s, err = g.r.WithRules(s, mb.GoPath, mb.Field, &mb.Rules, g.m, true); err != nil {
			return nil, err
		}
	}
	switch {
	case mb.Attr:
		x["attribute"] = true
	case mb.Text:
		x = Schema{"x-nodeType": "text"}
	}
	if mb.ReadOnly {
		s["readOnly"] = true
	}
	if len(x) > 0 {
		s["xml"] = x
	}
	if mb.Group {
		return s, nil
	}
	if d, ok := lookup(st.descs, rel); ok {
		s["description"] = d
	}
	if _, ok := lookup(st.deprecated, rel); ok {
		s["deprecated"] = true
	}
	if g.docs != nil {
		if d, ok := g.docs.Descriptions[dotted]; ok {
			s["description"] = d
			g.docUsed["Descriptions\x00"+dotted] = true
		}
		if g.docs.Deprecated[dotted] {
			s["deprecated"] = true
			g.docUsed["DeprecatedFields\x00"+dotted] = true
		}
	}
	return s, nil
}

// xmlLeaf is the schema of a scalar in an XML document. A type with a text form of its own is
// read and written as that text, whatever JSON methods it also has, so it is a string unless the
// JSON schema already says so more precisely.
func (r *Registry) xmlLeaf(t reflect.Type, m Mode) (Schema, error) {
	s, err := r.Schema(t, m)
	if s["type"] == "string" {
		return s, err
	}
	p := reflect.PointerTo(t)
	if t.Kind() == reflect.Pointer || !(p.Implements(textUnmarshalerType) || p.Implements(textMarshalerType) || p.Implements(textAppenderType)) {
		return s, err
	}
	s = Schema{"type": "string"}
	if f := r.opt.Formats[t]; f != "" {
		s["format"] = f
	}
	return s, nil
}
