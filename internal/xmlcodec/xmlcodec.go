// Package xmlcodec is the XML codec of ADR 0120: a struct with an XMLName field is compiled once,
// at Registration, into a plan of element and attribute names, offsets and the text decoders of
// internal/wire, and a body is read through the plan over a zero-allocation streaming pull-tokenizer
// (tok.go), never with encoding/xml.
//
// Why not encoding/xml: xml.Unmarshal ignores an element or an attribute the type does not have,
// lets the last of two elements win, accepts anything after the root element, skips unknown
// elements to any depth and names no field in its errors (docs/research/xml-decode), and RawToken
// allocates per token and links ~124 KiB of encoding/xml into every binary. Our own pull-tokenizer
// checks XML 1.0 syntax and UTF-8, refuses DTDs, undefined entities and non-UTF-8 encodings, and
// borrows slices from the request buffer with zero allocations.
//
// The rules of a member are the core's own: its validate, pattern and example tags are parsed by
// wire.ParseFieldRules for a Body member, and a scalar is decoded by wire.CompileTextRules, so
// an XML value and a query value fail with the same sentence and rule code (ADR 0012, ADR 0021).
//
// Allocation: nothing in the pooled decoder state escapes to user code (ADR 0008): string values
// from elements and attributes are copied into the request's slab, so a typed XML POST allocates
// the same 2 objects as a typed JSON POST (ADR 0003).
package xmlcodec

import (
	"encoding"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/nevindra/bites/internal/wire"
)

// Options configure a compiled plan. The zero value is usable.
type Options struct {
	// Formats names the format of a type the app registered with TextFormat, as for a text value.
	Formats wire.Formats
	// AllowUnknown accepts elements and attributes the type does not have (AcceptUnknownMembers).
	// The default refuses them with "unknown field".
	AllowUnknown bool
	// MaxDepth is the deepest nesting of elements a body may have, counting elements the plan
	// skips. Default 64.
	MaxDepth int
	// MaxErrors bounds the errors one Decode appends. Default 20 (ADR 0012).
	MaxErrors int
}

func (o Options) withDefaults() Options {
	if o.MaxDepth <= 0 {
		o.MaxDepth = 64
	}
	if o.MaxErrors <= 0 {
		o.MaxErrors = 20
	}
	return o
}

// maxMembers is the most members one struct (or one a>b group) may have: its seen-mask is a word.
const maxMembers = 64

var (
	timeType    = reflect.TypeFor[time.Time]()
	textUnmarsh = reflect.TypeFor[encoding.TextUnmarshaler]()
)

// isXMLName reports whether t is encoding/xml.Name without importing encoding/xml into the core.
func isXMLName(t reflect.Type) bool {
	return t.Kind() == reflect.Struct && t.PkgPath() == "encoding/xml" && t.Name() == "Name"
}

// writesText reports whether a value of t writes itself as text, with AppendText or MarshalText.
func writesText(t reflect.Type) bool {
	if t.Kind() == reflect.Pointer {
		return false
	}
	pt := reflect.PointerTo(t)
	return pt.Implements(textAppender) || pt.Implements(textMarshaler)
}

// IsXML reports whether t is a type read and written as XML: a struct with a field named XMLName
// (ADR 0120). An Opt or a Raw around it is the caller's to see through.
func IsXML(t reflect.Type) bool {
	if t.Kind() != reflect.Struct {
		return false
	}
	for i := range t.NumField() {
		if t.Field(i).Name == "XMLName" {
			return true
		}
	}
	return false
}

type mkind uint8

const (
	mLeaf       mkind = iota + 1 // a scalar element, attribute or chardata
	mStruct                      // an element read into a struct
	mList                        // repeated scalar elements
	mStructList                  // repeated elements read into structs
	mGroup                       // the a of a>b: an element with no field of its own
)

// member is one element, attribute or the text of a struct.
type member struct {
	idx      int
	goPath   string // Order.Lines, for refusals and the API document
	space    string // the namespace the tag gives; "" matches any element, and only an attribute with none
	local    string
	loc      string // the location segment: Qty, or @id for an attribute
	kind     mkind
	attr     bool
	text     bool // ,chardata
	off      uintptr
	ft       reflect.Type // the field's type as declared
	vt       reflect.Type // the value: a leaf's type without Opt, a list's element, a struct's type
	opt      bool
	valOff   uintptr // Opt: where the value is
	flagOff  uintptr // Opt: where the presence flag is
	dec      wire.TextDecoder
	keep     bool // the decoded value keeps the text (a string): it is copied into the slab
	trim     bool // the value is not a string: XML whitespace around it is dropped
	sub      *node
	elemSize uintptr
	items    *wire.Items
	readOnly bool
	required bool
	rules    wire.FieldRules
	enc      textEncoder // a leaf: writes the value as text
	nsAttr   string      // encoding: the prefix of a namespaced attribute
}

// node is a struct, or the group of the a of a>b, whose members share one base.
type node struct {
	typ          reflect.Type // nil for a group
	goPath       string       // the Go path its members' paths start with; "" for a group
	space, local string       // the XMLName of a struct type; "" for a group
	nameOff      uintptr      // where XMLName is
	hasName      bool
	elems        []*member
	byLocal      map[string]*member // populated when len(elems) > 8; nil entry marks shared local name across namespaces
	attrs        []*member
	text         *member
	all          []*member // every member, by idx
}

func (n *node) elem(space, local string) *member {
	if n.byLocal != nil {
		m, ok := n.byLocal[local]
		if !ok {
			return nil
		}
		if m != nil {
			if m.space == "" || m.space == space {
				return m
			}
			return nil
		}
	}
	for _, m := range n.elems {
		if m.local == local && (m.space == "" || m.space == space) {
			return m
		}
	}
	return nil
}

// attr is the member of the attribute named space and local. Unlike an element's, an attribute's
// namespace must be the tag's exactly: an attribute with no prefix is in no namespace, so a
// prefixed one is another attribute (XML Namespaces 1.0 §6.2).
func (n *node) attr(space, local string) *member {
	for _, m := range n.attrs {
		if m.local == local && m.space == space {
			return m
		}
	}
	return nil
}

// tag is a parsed xml tag.
type tag struct {
	space, local string
	path         []string // the a of a>b, outermost first
	attr, text   bool
	skip         bool // xml:"-"
}

func refusal(path, format string, args ...any) error {
	return fmt.Errorf("%s %s", path, fmt.Sprintf(format, args...))
}

// parseTag reads the xml tag of f, refusing the forms bites does not read with what to write.
func parseTag(goPath string, f reflect.StructField) (tag, error) {
	v, ok := f.Tag.Lookup("xml")
	if !ok {
		return tag{}, refusal(goPath, "has no xml tag; an XML element is named by its integration, not by a naming policy, so write xml:%q (or xml:%q for an attribute)", f.Name, strings.ToLower(f.Name)+",attr")
	}
	if v == "-" {
		return tag{skip: true}, nil
	}
	name, opts, _ := strings.Cut(v, ",")
	var t tag
	for o := range strings.SplitSeq(opts, ",") {
		switch o {
		case "":
		case "attr":
			t.attr = true
		case "chardata":
			t.text = true
		case "omitempty":
			return tag{}, refusal(goPath, "is tagged ,omitempty, which bites does not read: a member that may be absent is an Opt[T], left out when it is unset, so drop ,omitempty and make the field Opt[%s]", sourceName(f.Type))
		case "innerxml":
			return tag{}, refusal(goPath, "is tagged ,innerxml, which bites does not read: the raw markup of an element is mixed content no type can check; type its children as members, or take the whole body as Raw[T] or []byte")
		case "any":
			return tag{}, refusal(goPath, "is tagged ,any, which bites does not read: a member that takes any element is one no type can check; name each element the integration sends with a member of its own")
		case "comment":
			return tag{}, refusal(goPath, "is tagged ,comment, which bites does not read: a comment carries no data; drop the field")
		case "cdata":
			return tag{}, refusal(goPath, "is tagged ,cdata, which bites does not read: text in a CDATA section is read as any text is; tag it ,chardata")
		default:
			return tag{}, refusal(goPath, "has the xml tag option %q, which bites does not read: a member is xml:\"name\", xml:\"namespace name\", xml:\"name,attr\", xml:\",chardata\" or xml:\"a>b\"", o)
		}
	}
	if t.attr && t.text {
		return tag{}, refusal(goPath, "is tagged both ,attr and ,chardata: a member is an attribute or the element's text, so keep one")
	}
	if sp, l, ok := strings.Cut(name, " "); ok {
		t.space, name = sp, l
		if strings.Contains(name, ">") {
			return tag{}, refusal(goPath, "has a namespace and an a>b path, which bites does not read together: give the namespace to a struct of its own for the outer element")
		}
	}
	if t.text {
		if name != "" {
			return tag{}, refusal(goPath, "is tagged ,chardata with the name %q: the text of an element has no name, so write xml:\",chardata\"", name)
		}
		return t, nil
	}
	if strings.Contains(name, ">") {
		if t.attr {
			return tag{}, refusal(goPath, "is an attribute with an a>b path: an attribute belongs to the element it is on, so give that element a struct of its own")
		}
		parts := strings.Split(name, ">")
		if slices.Contains(parts, "") {
			return tag{}, refusal(goPath, "has the path %q with an empty element name: write each name, as xml:\"Items>Item\"", name)
		}
		t.path, name = parts[:len(parts)-1], parts[len(parts)-1]
	}
	if name == "" {
		return tag{}, refusal(goPath, "has an xml tag with no name; an XML element is named by its integration, so write xml:%q", f.Name)
	}
	if err := checkNamespace(goPath, t.space, t.attr); err != nil {
		return tag{}, err
	}
	for _, p := range t.path {
		if err := checkName(goPath, p); err != nil {
			return tag{}, err
		}
	}
	if err := checkName(goPath, name); err != nil {
		return tag{}, err
	}
	if t.attr && name == "xmlns" {
		return tag{}, refusal(goPath, "is the attribute xmlns, which declares a namespace and carries no value: give the namespace in the tag of the XMLName or of the element, as xml:\"urn:example Name\"")
	}
	t.local = name
	return t, nil
}

// sourceName is t as Go source writes it, for a refusal.
func sourceName(t reflect.Type) string {
	s := t.String()
	s = strings.ReplaceAll(s, "github.com/nevindra/bites/internal/wire.", "bites.")
	s = strings.ReplaceAll(s, "github.com/nevindra/bites.", "bites.")
	return s
}

func typeName(t reflect.Type) string {
	if n := t.Name(); n != "" {
		return n
	}
	return t.String()
}

type compiler struct {
	o        Options
	building map[reflect.Type]bool
	encoding bool
	// describing is Describe's: the decoder's plan, but a type that only writes itself as text
	// and cannot be read as a struct of members is a scalar, so an answer holding one is
	// described. Describe is not told whether the type is read or written.
	describing bool

	bad    wire.Mistakes // of the members met so far; a plan with any is never used
	walked map[reflect.Type]bool
}

// leaf reports whether a value of t is text in this plan's direction: an encoder also takes a
// type that only writes itself, which a decoder cannot read from text.
func (c *compiler) leaf(t reflect.Type) bool {
	switch {
	case isLeaf(t):
		return true
	case !writesText(t):
		return false
	case c.encoding:
		return true
	case !c.describing:
		return false
	}
	switch t.Kind() {
	case reflect.Struct:
		// A probe: what is wrong inside the type makes it a scalar and is no mistake of the plan.
		probe := &compiler{o: c.o, building: c.building, describing: true}
		sub, err := probe.compileStruct(t, typeName(t))
		return err != nil || len(probe.bad) > 0 || len(sub.all) == 0
	case reflect.Slice:
		return t.Elem().Kind() == reflect.Uint8 // bytes that write themselves are no list of numbers
	case reflect.Array, reflect.Map, reflect.Interface:
		return true
	}
	return false
}

// rootName reads the XMLName field of the struct t: its tag gives the element's name and
// namespace.
func rootName(t reflect.Type, goPath string) (space, local string, off uintptr, err error) {
	f, ok := t.FieldByName("XMLName")
	if !ok || len(f.Index) != 1 {
		return "", "", 0, refusal(goPath, "has no XMLName field: an XML struct names its element with XMLName xml.Name `xml:\"Name\"`")
	}
	if !isXMLName(f.Type) {
		return "", "", 0, refusal(goPath+".XMLName", "is %s; XMLName names the element and is an xml.Name, as XMLName xml.Name `xml:\"%s\"`", sourceName(f.Type), typeName(t))
	}
	v, ok := f.Tag.Lookup("xml")
	if !ok || v == "" {
		return "", "", 0, refusal(goPath+".XMLName", "has no xml tag; the root element is named by its integration, so write xml:%q, or xml:%q with its namespace", typeName(t), "urn:example "+typeName(t))
	}
	if strings.ContainsAny(v, ",>") {
		return "", "", 0, refusal(goPath+".XMLName", "is tagged xml:%q; XMLName takes the element's name and its namespace only, as xml:%q", v, "urn:example "+typeName(t))
	}
	sp, l, ok := strings.Cut(v, " ")
	if !ok {
		sp, l = "", v
	}
	if err := checkNamespace(goPath+".XMLName", sp, false); err != nil {
		return "", "", 0, err
	}
	if err := checkName(goPath+".XMLName", l); err != nil {
		return "", "", 0, err
	}
	return sp, l, f.Offset, nil
}

// checkName refuses a name a tag gives that is not an XML NCName, which the encoder would write
// into a document no parser reads.
func checkName(goPath, name string) error {
	if before, after, ok := strings.Cut(name, ":"); ok {
		want := "urn:example " + after
		if before == "xml" {
			want = xmlNS + " " + after + ",attr"
		}
		return refusal(goPath, "has the name %q: a tag takes no prefix, so give the namespace itself, as xml:%q", name, want)
	}
	if !isValidNCName(name) {
		return refusal(goPath, "has the name %q, which is not an XML name: it starts with a letter or _ and holds letters, digits, _, - and . only, so write the name the integration's schema gives", name)
	}
	return nil
}

// checkNamespace refuses the two namespaces XML reserves where a document cannot hold them: the
// one of namespace declarations anywhere, and the xml one on an element, whose names it has none.
func checkNamespace(goPath, space string, attr bool) error {
	switch {
	case space == xmlnsNS:
		return refusal(goPath, "has the namespace %q, which is the one of namespace declarations and names nothing a document holds: give the namespace the integration's schema declares, or none", space)
	case space == xmlNS && !attr:
		return refusal(goPath, "has the namespace %q, which holds only the attributes xml:lang, xml:space, xml:base and xml:id, never an element: tag an attribute with it, or give the element the namespace its schema declares", space)
	}
	return nil
}

// compileStruct builds the node of the struct t. space and local are the name its element has,
// from its XMLName or from the tag of the field that holds it.
func (c *compiler) compileStruct(t reflect.Type, goPath string) (*node, error) {
	if c.building[t] {
		return nil, refusal(goPath, "holds %s again inside itself; a recursive XML type is not read: give the inner element a type of its own", typeName(t))
	}
	c.building[t] = true
	defer delete(c.building, t)
	n := &node{typ: t, goPath: goPath}
	if _, ok := t.FieldByName("XMLName"); ok {
		sp, l, off, err := rootName(t, goPath)
		if err != nil {
			return nil, err
		}
		n.space, n.local, n.nameOff, n.hasName = sp, l, off, true
	}
	c.fields(n, t, 0, goPath)
	return n, nil
}

// fields adds the fields of the struct t at base to n, inlining embedded structs. A field's
// mistake is kept in c.bad and the next field is read; a type read a second time has had its
// mistakes said.
func (c *compiler) fields(n *node, t reflect.Type, base uintptr, goPath string) {
	said := c.walked[t]
	if c.walked == nil {
		c.walked = map[reflect.Type]bool{}
	}
	c.walked[t] = true
	field := func(f reflect.StructField, report func(tag bool, err error)) error {
		fpath := goPath + "." + f.Name
		if f.Name == "XMLName" {
			return nil // the element's name, read by rootName
		}
		named := false // the field is refused for a tag that is not xml's, so it has said its name
		if _, ok := f.Tag.Lookup("json"); ok {
			named = true
			report(true, refusal(fpath, "has a json tag inside an XML struct, which reads xml tags only: drop the json tag, or give the JSON shape a type of its own"))
		}
		for _, src := range [...]string{"path", "query", "header", "cookie", "form"} {
			if _, ok := f.Tag.Lookup(src); ok {
				named = true
				report(true, refusal(fpath, "has a %s tag, but a member of an XML struct takes its name from xml, not %s: write xml:%q, or move the field out of the Body onto the Input", src, src, f.Name))
			}
		}
		if f.Anonymous && f.Tag == "" {
			ft := f.Type
			if ft.Kind() == reflect.Pointer {
				return refusal(fpath, "is an embedded pointer, which cannot be inlined; embed the struct by value")
			}
			if ft.Kind() == reflect.Struct {
				if k, _, _, _ := wire.PresenceOf(ft); k == wire.None {
					if _, named := ft.FieldByName("XMLName"); named {
						return refusal(fpath, "is an embedded struct with an XMLName, which would be ignored: the outer struct names the element, so drop XMLName from %s, or make it a named field tagged with its element", typeName(ft))
					}
					// The embedded struct stays in the path, which tells two of its fields apart.
					c.fields(n, ft, base+f.Offset, fpath)
					return nil
				}
			}
		}
		if !f.IsExported() && f.Tag.Get("xml") != "-" {
			return refusal(fpath, "is unexported, so nothing can fill it: export it, or tag it xml:\"-\" to leave it off the wire")
		}
		tg, err := parseTag(fpath, f)
		if _, ok := f.Tag.Lookup("xml"); named && !ok {
			// That it has no xml tag follows from the other; its type is still read.
			tg, err = tag{local: f.Name}, nil
		}
		if err != nil {
			return err
		}
		if tg.skip {
			return nil
		}
		rules, err := wire.ParseFieldRules(f, wire.PlaceBody)
		if err != nil {
			// The type is still read, for what is wrong inside it; what it is itself refused
			// for may only be that the rules do not fit it.
			report(true, refusal(fpath+":", "%v", err))
			c.member(n, tg, f, base, fpath, wire.FieldRules{})
			return nil
		}
		return c.member(n, tg, f, base, fpath, rules)
	}
	for i := range t.NumField() {
		f := t.Field(i)
		report := func(tag bool, err error) {
			if !said {
				c.bad.Add(&wire.FieldMistake{Type: t, Field: f.Name, Tag: tag, Cause: err})
			}
		}
		if err := field(f, report); err != nil {
			report(false, err)
		}
	}
}

// member compiles one field and adds it to n, or to the group of its a>b path.
func (c *compiler) member(n *node, tg tag, f reflect.StructField, base uintptr, fpath string, rules wire.FieldRules) error {
	var err error
	m := &member{goPath: fpath, space: tg.space, local: tg.local, loc: tg.local, attr: tg.attr, text: tg.text, off: base + f.Offset, ft: f.Type, rules: rules, required: true}
	if tg.attr {
		m.loc = "@" + tg.local
	}
	if rules.ReadOnly {
		m.readOnly, m.required = true, false
	}
	t := f.Type
	switch t.Kind() {
	case reflect.Pointer:
		return refusal(fpath, "is a pointer, which cannot say whether nil meant absent: use Opt[%s] for an element that may be absent", sourceName(t.Elem()))
	case reflect.Interface:
		return refusal(fpath, "is an interface, whose shape no type states: give it the type of the element the integration sends")
	case reflect.Map:
		return refusal(fpath, "is a map, which XML has no form for: use a slice of a struct, with the key as an attribute")
	}
	k, elem, vOff, fOff := wire.PresenceOf(t)
	switch k {
	case wire.Nullable:
		return refusal(fpath, "is a Null, but xsi:nil is not read yet: use Opt[%s] for an element that may be absent", sourceName(elem))
	case wire.Optional:
		if ek, _, _, _ := wire.PresenceOf(elem); ek != wire.None {
			return refusal(fpath, "is an Opt of %s; an XML member is an Opt of a plain value", sourceName(elem))
		}
		if elem.Kind() == reflect.Slice && !c.leaf(elem) {
			return refusal(fpath, "is an Opt of a list; an XML list is its repeated elements and none is an empty list, so drop the Opt (and write validate:\"min=1\" when one is required)")
		}
		if elem.Kind() == reflect.Pointer || elem.Kind() == reflect.Interface || elem.Kind() == reflect.Map {
			return refusal(fpath, "is an Opt of %s, which XML has no form for", sourceName(elem))
		}
		m.opt, m.valOff, m.flagOff, m.required = true, vOff, fOff, false
		t = elem
	}
	m.vt = t
	switch {
	case c.leaf(t):
		m.kind = mLeaf
		switch {
		case c.encoding:
			if m.enc, err = compileText(t, fpath); err != nil {
				return refusal(fpath+":", "%v", err)
			}
		case c.describing && !isLeaf(t):
			// Only written, so it has no decoder, and Describe's plan reads nothing.
		default:
			// The decoder of the field's own type: an Opt's sets its flag, so the member reads as a
			// text value does.
			if m.dec, err = wire.CompileTextRules(f.Type, c.o.Formats, &rules); err != nil {
				return refusal(fpath+":", "%v", err)
			}
		}
		m.keep = t.Kind() == reflect.String
		m.trim = t.Kind() != reflect.String
	case tg.attr || tg.text:
		what := "an attribute"
		if tg.text {
			what = "the text of an element"
		}
		return refusal(fpath, "is %s and holds %s; %s holds one scalar value, so make it a string, a number or a type with UnmarshalText", sourceName(t), what, what)
	case t.Kind() == reflect.Struct:
		m.kind = mStruct
		sub, err := c.compileStruct(t, fpath)
		if err != nil {
			return err
		}
		if err := nestedName(fpath, sub, m); err != nil {
			return err
		}
		m.sub = sub
	case t.Kind() == reflect.Slice:
		et := t.Elem()
		m.elemSize, m.items, m.required = et.Size(), rules.Items, false
		if ek, _, _, _ := wire.PresenceOf(et); ek != wire.None {
			return refusal(fpath, "is a list of %s; an element that is absent is not sent, so make it a list of the value", sourceName(et))
		}
		switch {
		case c.leaf(et):
			m.kind, m.vt = mList, et
			m.keep, m.trim = et.Kind() == reflect.String, et.Kind() != reflect.String
			switch {
			case c.encoding:
				if m.enc, err = compileText(et, fpath); err != nil {
					return refusal(fpath+":", "%v", err)
				}
			case c.describing && !isLeaf(et):
			default:
				if m.dec, err = wire.CompileTextRules(et, c.o.Formats, rules.Elem); err != nil {
					return refusal(fpath+":", "%v", err)
				}
			}
		case et.Kind() == reflect.Struct:
			m.kind, m.vt = mStructList, et
			sub, err := c.compileStruct(et, fpath+"[]")
			if err != nil {
				return err
			}
			if err := nestedName(fpath, sub, m); err != nil {
				return err
			}
			m.sub = sub
		default:
			return refusal(fpath, "is a list of %s, which XML has no form for: a list is repeated elements of a scalar or a struct", sourceName(et))
		}
	case t.Kind() == reflect.Array:
		return refusal(fpath, "is an array; an XML list is repeated elements of any count, so make it a slice and bound it with validate:\"len=%d\"", t.Len())
	default:
		return refusal(fpath, "is %s, which XML has no form for", sourceName(t))
	}
	return n.add(m, tg.path, fpath)
}

// isLeaf reports whether t is read from text: a scalar, a time, a uuid, a Date or a ULID, or a
// type with UnmarshalText.
func isLeaf(t reflect.Type) bool {
	switch wire.Canonical(t) {
	case timeType:
		return true
	}
	if t.Kind() != reflect.Pointer && reflect.PointerTo(t).Implements(textUnmarsh) {
		return true
	}
	switch t.Kind() {
	case reflect.Struct, reflect.Slice, reflect.Array, reflect.Map, reflect.Pointer, reflect.Interface, reflect.Func, reflect.Chan, reflect.UnsafePointer:
		return false
	}
	return true
}

// nestedName checks a nested struct's own XMLName against the tag of the field that holds it: the
// tag names the element, and an XMLName that says otherwise is a contradiction.
func nestedName(fpath string, sub *node, m *member) error {
	if !sub.hasName {
		return nil
	}
	if sub.local != m.local || (m.space != "" && sub.space != "" && sub.space != m.space) {
		return refusal(fpath, "is tagged xml:%q, but its type %s names its element %q with XMLName: the field's tag names the element, so make the two agree or drop XMLName from %s", strings.TrimSpace(m.space+" "+m.local), typeName(sub.typ), strings.TrimSpace(sub.space+" "+sub.local), typeName(sub.typ))
	}
	if m.space == "" {
		m.space = sub.space
	}
	return nil
}

// add puts m in n, under the groups of its a>b path, refusing a name used twice.
func (n *node) add(m *member, path []string, fpath string) error {
	at := n
	for _, g := range path {
		var grp *member
		for _, e := range at.elems {
			if e.local == g {
				grp = e
			}
		}
		if grp == nil {
			for _, e := range at.attrs {
				if e.local == g {
					return refusal(fpath, "is tagged with a path through %q, but %s is the attribute %q; the API document names a member once, so rename one of them", g, e.goPath, g)
				}
			}
		}
		switch {
		case grp == nil:
			grp = &member{goPath: fpath, local: g, loc: g, kind: mGroup, sub: &node{}}
			if err := at.push(grp, fpath); err != nil {
				return err
			}
		case grp.kind != mGroup:
			return refusal(fpath, "is tagged with a path through %q, but %s is the element %q itself: an element is a value or a group of members, so move %s into the struct of %s", g, grp.goPath, g, fpath, grp.goPath)
		}
		at = grp.sub
	}
	if !m.attr && !m.text {
		for _, e := range at.elems {
			if e.local == m.local && (e.space == "" || m.space == "" || e.space == m.space) {
				if e.kind == mGroup {
					return refusal(fpath, "is the element %q, but %s reads elements inside %q with an a>b path: an element is a value or a group of members, so move them into a struct", m.local, e.goPath, m.local)
				}
				return refusal(fpath, "and %s are both the element %q", e.goPath, m.local)
			}
		}
	}
	if m.attr {
		for _, e := range at.attrs {
			if e.local == m.local && (e.space == "" || m.space == "" || e.space == m.space) {
				return refusal(fpath, "and %s are both the attribute %q", e.goPath, m.local)
			}
		}
		for _, e := range at.elems {
			if e.local == m.local {
				return refusal(fpath, "is the attribute %q and %s the element %q; the API document names a member once, so rename one of them", m.local, e.goPath, m.local)
			}
		}
	} else if !m.text {
		for _, e := range at.attrs {
			if e.local == m.local {
				return refusal(fpath, "is the element %q and %s the attribute %q; the API document names a member once, so rename one of them", m.local, e.goPath, m.local)
			}
		}
	}
	if m.text && at.text != nil {
		return refusal(fpath, "and %s are both tagged ,chardata; an element has one text", at.text.goPath)
	}
	return at.push(m, fpath)
}

func (n *node) push(m *member, fpath string) error {
	if len(n.all) == maxMembers {
		return refusal(fpath, "is past the %d members an XML struct may hold", maxMembers)
	}
	m.idx = len(n.all)
	n.all = append(n.all, m)
	switch {
	case m.attr:
		m.nsAttr = fmt.Sprintf("a%d", len(n.attrs))
		n.attrs = append(n.attrs, m)
	case m.text:
		n.text = m
		if m.kind == mLeaf && m.opt {
			m.required = false
		}
	default:
		n.elems = append(n.elems, m)
		if len(n.elems) > 8 {
			if n.byLocal == nil {
				n.byLocal = make(map[string]*member, len(n.elems))
				for _, prev := range n.elems[:len(n.elems)-1] {
					if _, dup := n.byLocal[prev.local]; dup {
						n.byLocal[prev.local] = nil
					} else {
						n.byLocal[prev.local] = prev
					}
				}
			}
			if _, dup := n.byLocal[m.local]; dup {
				n.byLocal[m.local] = nil
			} else {
				n.byLocal[m.local] = m
			}
		}
	}
	return nil
}

// root compiles t, which must be an XML struct, refusing what the plan cannot read.
func (c *compiler) root(t reflect.Type) (*node, error) {
	if !IsXML(t) {
		return nil, refusal(typeName(t), "has no XMLName field: an XML struct names its element with XMLName xml.Name `xml:\"Name\"`")
	}
	root, err := c.compileStruct(t, typeName(t))
	c.bad.Add(err)
	if len(c.bad) > 0 {
		return nil, c.bad.Err()
	}
	return root, nil
}

// Decoder is a compiled plan for reading one XML type. It is safe for concurrent use.
type Decoder struct {
	root *node
	o    Options
}

// CompileDecoder builds the plan for reading t, a struct with an XMLName field. The error is a
// Registration refusal naming the field by its Go path.
func CompileDecoder(t reflect.Type, o Options) (*Decoder, error) {
	return compileDecoder(t, &compiler{o: o.withDefaults(), building: map[reflect.Type]bool{}})
}

func compileDecoder(t reflect.Type, c *compiler) (*Decoder, error) {
	n, err := c.root(t)
	if err != nil {
		return nil, err
	}
	return &Decoder{root: n, o: c.o}, nil
}

// Encoder is a compiled plan for writing one XML type. It is safe for concurrent use.
type Encoder struct {
	root *node
}

// CompileEncoder builds the plan for writing t, a struct with an XMLName field.
func CompileEncoder(t reflect.Type) (*Encoder, error) {
	c := &compiler{building: map[reflect.Type]bool{}, encoding: true}
	n, err := c.root(t)
	if err != nil {
		return nil, err
	}
	return &Encoder{root: n}, nil
}
