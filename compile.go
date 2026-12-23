package bites

import (
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unsafe"

	"github.com/nevindra/bites/internal/coreapi"

	"github.com/nevindra/bites/internal/jsoncodec"
	"github.com/nevindra/bites/internal/wire"
	"github.com/nevindra/bites/internal/xmlcodec"
)

// Registration reads an Input type once and turns it into a plan: for each section, its fields'
// wire names, offsets and compiled decoders (ADR 0007). Everything in this file runs when a
// route is added; nothing here runs per request. Every mistake is returned as a refusal whose
// text is the reason, and register adds the route and the file and line.

const (
	maxSectionFields = 64 // fields of one section (path, query, header, cookie or Form): its seen-mask is one machine word
	maxLists         = 8  // lists in one section, counted on the stack while decoding
	maxMaps          = 4  // maps (deepObject) in one Query section
)

type secKind uint8

const (
	secPath secKind = iota
	secQuery
	secHeader
	secCookie
	secForm      // the fields of a Form section with no file, read as a urlencoded body (ADR 0044)
	secMultipart // the fields and files of a Form section that holds a file, read as multipart (ADR 0044)

	secNone secKind = 255 // a field with no source tag
)

var secNames = [...]string{"path", "query", "header", "cookie", "form", "form"}

// textField is one text value of an Input (a field tagged path, query, header or cookie) or one
// member of a Form.
type textField struct {
	goPath   string // ListNotes.Limit, for messages
	wire     string // the name a client uses
	loc      string // query.page, the location in a 400
	off      uintptr
	dec      wire.TextDecoder
	required bool
	list     int // -1 for a scalar, else the index in the section's lists
	sliceT   reflect.Type
	elemSize uintptr
	listOff  uintptr // where the slice header is, relative to the section
	flagOff  uintptr // Opt[[]T]: the presence flag; valid when hasFlag
	hasFlag  bool
	csv      bool         // a CSV: one value split at commas, not repeated keys
	items    *wire.Items  // a list: its type's Items bound (ADR 0021), nil when it has none
	typ      reflect.Type // the type the text holds, for the API description: the element's for an Opt, the slice for a list
	file     *fileSpec    // a multipart Form: the field holds files, not text; dec is nil
	ifMatch  bool         // an IfMatch: the If-Match header, which may be absent (ADR 0089)
	ft       reflect.Type // the field's Go type as declared: Opt[int], []string, a FormFile
	rules    wire.FieldRules
	hasEx    bool          // the field has an example tag, decoded into exVal at Registration
	exVal    reflect.Value // the example decoded once at Registration, for the API description only
	hasDef   bool          // the field has a default tag (ADR 0041)
	def      string        // the default as a client would send it, decoded again on each request that omits the field
	defVal   reflect.Value // the default decoded once at Registration, for the API description only
	scalar   bool          // the value is a number or a bool read by a decoder that keeps none of its text, so it may be parsed where it lies
	mapField               // a map in a Query: the members of a deepObject (ADR 0042); zero for any other field
}

type textSection struct {
	maps    int // the Query's map fields (deepObject), counted and filled in two passes
	kind    secKind
	off     uintptr // of the section inside the Input: 0 for the text values of an Input, whose fields count from it; the Form field's for a Form
	fields  []textField
	byName  map[string]int // lower-cased for a header, as written otherwise
	keys    []string       // byName's keys in field order, scanned instead of the map when few
	folded  []string       // keys through foldKey, to find the one a misspelt query key meant
	lists   int
	typ     reflect.Type // the struct the fields are read from: the Input, a Form's struct, a Provider's section
	goPath  string       // GetUser, or GetUser.Form, for messages
	pathMap []int        // Path: the field for each wildcard of the pattern, in pattern order
	scalars bool         // every field is a scalar number or bool: a plain value is parsed where it lies, never copied into the slab
	unknown bool         // Form: a field the type does not have is accepted (AcceptUnknownMembers)
	strict  bool         // Query: a key the type does not have is a 400 (RejectUnknownQueryKeys)
	// elsewhere are the query keys the route's Providers read, which a strict Query lets through.
	elsewhere []string
}

// lookup finds the field whose key is name. A section of a few fields is scanned, which is
// cheaper than hashing the name (docs/research/hotpath-mac at 4d6702c); a larger one uses the map.
func (s *textSection) lookup(name []byte) (int, bool) {
	if len(s.keys) <= 8 {
		for i, k := range s.keys {
			if k == string(name) {
				return i, true
			}
		}
		return 0, false
	}
	i, ok := s.byName[string(name)]
	return i, ok
}

type bodyKind uint8

const (
	bodyJSON bodyKind = iota
	bodyRaw
	bodyBytes
	bodyForm      // a Form section with no file, urlencoded: see form.go
	bodyUpload    // an Upload: read by the handler, part by part (ADR 0044)
	bodyMultipart // a Form section that holds a file, multipart: see multipart.go
	bodyReader    // a BodyReader: the body as an io.Reader, read by the handler as it arrives (ADR 0044)
	bodyXML       // a struct with an XMLName field, read as XML (ADR 0120)
)

type bodyPlan struct {
	kind   bodyKind
	off    uintptr
	dec    *jsoncodec.Decoder
	xdec   *xmlcodec.Decoder // an XML Body, or a Raw[T] of an XML struct (ADR 0120); nil for every other
	rawOff uintptr           // Raw[T]: where the exact bytes are kept
	valOff uintptr           // Raw[T]: where the decoded value is
	form   *textSection      // a Form section: the fields, compiled like a query section
	opt    bool              // Opt[T]: a request with no body leaves it unset (ADR 0044)
	optOff uintptr           // Opt[T]: where its presence flag is
	rules  wire.FieldRules   // the Body field's own rule tags, checked on the whole body and stated in the API document
}

// inputPlan is everything known about an Input at Registration.
type inputPlan struct {
	path, query, header, cookie *textSection
	body                        *bodyPlan
	provs                       []provStep     // the Providers the route runs, in order; nil when none
	validates                   bool           // the Input has a Validate() error (ADR 0021)
	ifMatch                     []ifMatchField // the IfMatch header fields (ADR 0089); nil when none
	inT                         reflect.Type   // the Input type
	spots                       []fieldSpot    // the fields Invalid may point to, when the Input has a Validate
	needsSlab                   bool           // some text of the request outlives decoding (a string, a list, a header, a body, a Provider): false lets a request skip the slab's allocation
	reqOffs                     []uintptr      // the fields of type Request, filled with the request view; nil when none
}

// ifMatchField is where an IfMatch sits in the Input, and its name for a message.
type ifMatchField struct {
	off    uintptr
	goPath string
}

type compiler struct {
	a       *App
	method  string
	inName  string   // GetUser
	params  []string // the named wildcards of the route's whole pattern, its Router's prefix first
	nPrefix int      // how many of params the Router's prefix holds: every route under it has them
	cfg     routeConfig

	provDefs []*providerDef // the Providers the route runs, in order, for the API document (ADR 0069)
	provSecs []*textSection // the Header and Cookie sections the route's Providers read, for the API document (ADR 0023)

	// browserOpened is a route a browser opens with no header of its own (a WebSocket, an
	// EventSource), where a Provider may read a Query section; provQueryKeys are its keys, which a
	// strict Input query lets through.
	browserOpened bool
	provQueryKeys []string
	socket        bool // the route is a WebSocket one, which cannot be made a POST
}

// eventStream reports whether t is an answer a browser reads with EventSource: an Events[T].
func eventStream(t reflect.Type) bool {
	return t.PkgPath() == ownPkg && strings.HasPrefix(t.Name(), "Events[")
}

func typeLabel(t reflect.Type) string {
	if n := t.Name(); n != "" {
		return n
	}
	return t.String()
}

// patternParams lists the named wildcards of a pattern in order: {id} is "id" and {rest...} is
// "rest". {$} and a trailing slash name nothing.
func patternParams(p string) []string {
	var out []string
	for {
		i := strings.IndexByte(p, '{')
		if i < 0 {
			return out
		}
		j := strings.IndexByte(p[i:], '}')
		if j < 0 {
			return out
		}
		name := p[i+1 : i+j]
		p = p[i+j+1:]
		if name == "$" {
			continue
		}
		out = append(out, strings.TrimSuffix(name, "..."))
	}
}

var bodyless = map[string]bool{"GET": true, "HEAD": true, "DELETE": true}

// refuseBody is the refusal of the Body or Form at where on a route whose method has no request
// body, and nil on any other route. A mounted http.Handler is given what its client sent on every
// method (ADR 0019).
func (c *compiler) refuseBody(where string) error {
	if !bodyless[c.method] || c.cfg.mounted {
		return nil
	}
	after := ", or make the route a POST"
	if c.socket {
		after = "; what a client sends after the handshake is a message of the Socket"
	}
	return refusalf("%s is the request body, but a %s route has no request body: put the values in the query (a field tagged query:\"name\")%s", where, c.method, after)
}

// compileInput builds the plan for the Input type t of a route (ADR 0010). An Input is a flat
// struct: a field tagged path, query, header or cookie is a text value of that source, a field
// named Body or Form is the request body, an embedded struct's fields join the Input with their
// own tags, and any other field is filled by the Provider of its type. The text fields of one
// source are gathered into one textSection whose offsets count from the Input, so the plan the
// decoder reads has the shape the sections of earlier versions gave it, and nothing is read by
// reflection per request (decisions D2).
type parsedInputKey struct {
	t        reflect.Type
	policy   uint8
	typesKey string
	unknown  bool
	maxDepth int
	// maxFields is the default bound of a query map, which the plan holds.
	maxFields int
}

// parsedInput is the pure type-level reflection of an Input struct, shared across routes and Apps.
// Route-specific fields (pathMap, query strict/elsewhere, providers, method bodyless and MaxBody
// checks) are applied onto a shallow copy per route.
type parsedInput struct {
	path, query, header, cookie *textSection
	body                        *bodyPlan
	bodyAt                      string
	untagged                    []providedField
	ifMatch                     []ifMatchField
	reqOffs                     []uintptr
	validates                   bool
	spots                       []fieldSpot
}

var parsedInputCache sync.Map // parsedInputKey -> *parsedInput

// parseInput runs the pure type-level reflection of Input struct t (cached across Apps).
func (c *compiler) parseInput(t reflect.Type) (*parsedInput, error) {
	pid, cacheable := c.a.codecCachePolicy()
	var ck parsedInputKey
	if cacheable {
		ck = parsedInputKey{
			t:         t,
			policy:    pid,
			typesKey:  c.a.typesFingerprint(),
			unknown:   c.cfg.unknown,
			maxDepth:  c.a.limits.MaxDepth,
			maxFields: c.a.limits.MaxFields,
		}
		if v, ok := parsedInputCache.Load(ck); ok {
			return v.(*parsedInput), nil
		}
	}
	pi := &parsedInput{}
	sec := func(kind secKind) *textSection {
		var at **textSection
		switch kind {
		case secPath:
			at = &pi.path
		case secQuery:
			at = &pi.query
		case secHeader:
			at = &pi.header
		case secCookie:
			at = &pi.cookie
		}
		if *at == nil {
			*at = &textSection{kind: kind, byName: map[string]int{}, typ: t, goPath: c.inName}
		}
		return *at
	}
	// Each field's mistake is kept and the next field is read, so that Check lists them all at once
	// (ADR 0007). A field that failed is in no section and among no untagged fields, so nothing
	// later is said about it.
	var bad mistakes
	var walk func(st reflect.Type, base uintptr, goPath string)
	walk = func(st reflect.Type, base uintptr, goPath string) {
		field := func(f reflect.StructField) error {
			where := goPath + "." + f.Name
			off := base + f.Offset
			if f.Anonymous && f.Type.Kind() == reflect.Pointer && f.Type.Elem().Kind() == reflect.Struct && holdsSources(f.Type.Elem()) {
				return refusalf("%s is an embedded pointer, which cannot be inlined; embed the struct by value", where)
			}
			if f.Anonymous && f.Type.Kind() == reflect.Struct && holdsSources(f.Type) {
				if f.Tag != "" {
					return refusalf("%s is an embedded struct whose fields join the Input, so its own tag %s is read by nothing: drop it, and tag the fields inside", where, "`"+string(f.Tag)+"`")
				}
				walk(f.Type, off, where)
				return nil
			}
			if !f.IsExported() {
				return refusalf("%s is unexported, so nothing can fill it", where)
			}
			if isRequestField(f.Type) {
				if err := refuseRequestField(where, f); err != nil {
					return err
				}
				pi.reqOffs = append(pi.reqOffs, off)
				return nil
			}
			src, err := inputTag(where, f)
			if err != nil {
				return err
			}
			switch {
			case src.kind != secNone:
				s := sec(src.kind)
				tf, err := c.taggedField(src, where, f, off)
				if err != nil {
					return err
				}
				if err := s.add(tf, where); err != nil {
					return err
				}
				if src.kind == secHeader && tf.ifMatch {
					pi.ifMatch = append(pi.ifMatch, ifMatchField{off: tf.off, goPath: tf.goPath})
				}
			case f.Name == "Body" || f.Name == "Form":
				// A Body that decodes itself may have a Validate of its own, for its own use; an XML
				// struct is read by the plan whatever methods it has.
				// Kept with what follows, so the mistakes of the body's members are listed too.
				var rest mistakes
				if hasValidate(f.Type) && !(f.Name == "Body" && selfDecodes(f.Type) && !xmlcodec.IsXML(f.Type)) {
					rest.add(refusalf("%s has a Validate method, but only the Input's Validate runs: move the checks to (*%s).Validate", where, c.inName))
				} else {
					for _, n := range nestedValidate(f.Type, where) {
						rest.add(refusalf("%s: %s has a Validate method, but only the Input's Validate runs: move the checks to (*%s).Validate", n.path, typeLabel(n.t), c.inName))
					}
				}
				if pi.bodyAt != "" {
					return refusalf("%s has both %s and %s, and a request has one body: keep Form for a form (urlencoded, or multipart when it holds a file), or Body for JSON, Raw[T], []byte, Upload or BodyReader", c.inName, pi.bodyAt, where)
				}
				pi.bodyAt = where
				if holdsRequest(f.Type) {
					return refusalf("%s holds a bites.Request, which is the request view and is no part of a body: put Request bites.Request on the Input itself, beside %s", where, f.Name)
				}
				if err := c.refuseBody(where); err != nil {
					return err
				}
				var bodyRules wire.FieldRules
				if f.Name != "Form" {
					// The Body field's own tags are the rules of the whole body (Body []Item `validate:"max=100"`).
					r, err := wire.ParseFieldRules(f, wire.PlaceBody)
					if err != nil {
						return refusalf("%s: %v", where, err)
					}
					switch {
					case r.ReadOnly:
						return refusalf("%s: readonly marks a member only the server sends, and the Body is what the client sends: drop readonly", where)
					case r.HasExample:
						return refusalf("%s: the whole Body has no example tag: give its members example tags, which the API document states beside each", where)
					}
					bodyRules = r
				}
				var b *bodyPlan
				if f.Name == "Form" {
					b, err = c.formSection(where, f.Type, off)
				} else {
					b, err = c.body(where, f.Type, off, &bodyRules)
				}
				rest.add(err)
				if len(rest) > 0 {
					return rest.err()
				}
				b.rules = bodyRules
				pi.body = b
			default:
				pi.untagged = append(pi.untagged, providedField{goPath: where, t: f.Type, off: off})
			}
			return nil
		}
		for i := range st.NumField() {
			bad.add(keyed(field(st.Field(i)), st, st.Field(i).Name))
		}
	}
	walk(t, 0, c.inName)
	bad.add(refuseNearRuleNames(t, c.inName))
	v, err := validateOf(t)
	bad.add(err)
	if len(bad) > 0 {
		return pi, bad.err()
	}
	pi.validates = v
	if v {
		tmp := &inputPlan{
			path: pi.path, query: pi.query, header: pi.header, cookie: pi.cookie,
			body: pi.body, inT: t,
		}
		pi.spots = c.spotsOf(tmp)
	}
	if cacheable {
		actual, _ := parsedInputCache.LoadOrStore(ck, pi)
		return actual.(*parsedInput), nil
	}
	return pi, nil
}

func (c *compiler) compileInput(t reflect.Type) (*inputPlan, error) {
	if t.Kind() == reflect.Pointer {
		return nil, refusalf("the handler takes %s, a pointer; an Input is taken by value, because a pointer cannot say whether nil meant absent or null (use Opt[T] or Null[T] for a field)", t)
	}
	if t.Kind() != reflect.Struct {
		return nil, refusalf("the handler's input must be a struct whose fields say where each value comes from (a path, query, header or cookie tag, a field named Body or Form, or a provided type), not %s", t)
	}
	c.inName = inputLabel(t)
	if t == requestType {
		return nil, refusalf("the handler takes bites.Request as its Input, which is a field of an Input, not the Input: take struct{ Request bites.Request }, or a named struct with that field")
	}
	pi, err := c.parseInput(t)
	if err != nil {
		var all mistakes
		all.add(err)
		all.add(c.unsourced(pi.untagged))
		return nil, all.err()
	}
	if pi.body != nil {
		if err := c.refuseBody(pi.bodyAt); err != nil {
			return nil, err
		}
		if pi.body.kind == bodyReader && !c.cfg.maxBodySet {
			return nil, refusalf("%s is a BodyReader, but the route has no MaxBody: how much a route may receive is the application's decision (a part wants 8 MiB, a video 2 GiB), so there is no default; give the route MaxBody(n)", pi.bodyAt)
		}
		if pi.body.kind == bodyUpload && !c.cfg.maxBodySet {
			return nil, refusalf("%s is an Upload, but the route has no MaxBody: how much a route may receive is the application's decision (an avatar wants 2 MiB, a video 2 GiB), so there is no default; give the route MaxBody(n)", pi.bodyAt)
		}
		if c.cfg.decodersSet && (pi.body.kind == bodyReader || pi.body.kind == bodyUpload || pi.body.kind == bodyMultipart) {
			return nil, refusalf("%s is read as a stream, which the framework does not decode, but the route is given Decompress: a compressed multipart Form, Upload or BodyReader body is not supported, so drop Decompress from this route (an app-wide Options.Decompression leaves such a route alone)", pi.bodyAt)
		}
		if pi.body.kind == bodyMultipart {
			if err := c.formMaxBody(pi.bodyAt, pi.body.form); err != nil {
				return nil, err
			}
		}
	}
	if err := c.unsourced(pi.untagged); err != nil {
		return nil, err
	}
	p := &inputPlan{
		header:    pi.header,
		cookie:    pi.cookie,
		body:      pi.body,
		ifMatch:   pi.ifMatch,
		reqOffs:   pi.reqOffs,
		validates: pi.validates,
		spots:     pi.spots,
		inT:       t,
	}
	if pi.path != nil {
		cp := *pi.path
		p.path = &cp
	}
	if pi.query != nil {
		cp := *pi.query
		p.query = &cp
	}
	if c.cfg.unknownQuery == queryReject || (c.cfg.unknownQuery == queryInherit && !c.a.acceptUnknownQuery) {
		if p.query == nil {
			// A route without a query field takes no query: an empty section makes the same check,
			// so a misspelled key is no more welcome here than where it has neighbours.
			p.query = &textSection{kind: secQuery, typ: t, goPath: c.inName}
		}
		p.query.strict = true
	}
	if p.body != nil && (p.body.kind == bodyMultipart || p.body.kind == bodyForm) {
		for _, f := range pi.untagged {
			if containsUpload(f.t) {
				return nil, refusalf("%s holds a Form and an Upload; a request body is read one way", typeLabel(t))
			}
		}
	}
	if err := c.matchPattern(p); err != nil {
		return nil, err
	}
	steps, err := c.planProviders(pi.untagged)
	if err != nil {
		return nil, err
	}
	p.provs = steps
	if c.cfg.signer != nil {
		for _, name := range []string{coreapi.SignExpiresParam, coreapi.SignSignatureParam} {
			inQuery := false
			if p.query != nil {
				_, inQuery = p.query.byName[name]
			}
			if inQuery || slices.Contains(c.provQueryKeys, name) {
				return nil, refusalf("%s: the route is behind SignedURL, whose URL carries a query parameter %q of its own, and a query field or a Provider also reads %q: rename that parameter, since the two would be one", c.inName, name, name)
			}
		}
	}
	if p.query != nil && p.query.strict {
		p.query.elsewhere = c.provQueryKeys
		if c.cfg.signer != nil {
			p.query.elsewhere = append(slices.Clone(c.provQueryKeys), coreapi.SignExpiresParam, coreapi.SignSignatureParam)
		}
	}
	p.needsSlab = p.needsText()
	return p, nil
}

// unsourced refuses each field with no source tag that no Provider fills.
func (c *compiler) unsourced(fields []providedField) error {
	var bad mistakes
	for _, f := range fields {
		if c.providerOf(f.t) != nil {
			continue
		}
		ft := f.t
		if ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		switch {
		case f.t == uploadType || f.t == bodyReaderType:
			bad.add(refusalf("%s has type %s, which reads the request body, but only the field named Body is the body: rename it Body", f.goPath, typeLabel(f.t)))
		case c.optOfProvided(f.t):
			// planProviders answers with its own sentence.
		case ft.Kind() == reflect.Struct && slices.ContainsFunc(sourcesOf(ft), func(s string) bool { return slices.Contains(sourceKeys, s) }):
			bad.add(refusalf("%s is %s, a struct of tagged fields, but a named field reads none of them: embed it, writing %s with no field name, so that its fields join the Input", f.goPath, typeLabel(f.t), typeLabel(ft)))
		default:
			bad.add(refusalf("%s has no source: give it a path, query, header or cookie tag, name it Body or Form, or provide its type %s with app.Provide", f.goPath, typeLabel(f.t)))
		}
	}
	return bad.err()
}

// mistakes is every reason one Input was refused, each of which Check reports as a
// RegistrationError of its own (ADR 0007).
type mistakes []error

func (m mistakes) Error() string {
	var b strings.Builder
	for i, err := range m {
		if i > 0 {
			b.WriteString("; ")
		}
		b.WriteString(err.Error())
	}
	return b.String()
}

// add appends err, or the mistakes it holds; a nil err adds nothing, and nor does a mistake m
// already has word for word.
func (m *mistakes) add(err error) {
	switch e := err.(type) {
	case nil:
	case mistakes:
		for _, one := range e {
			m.add(one)
		}
	default:
		text := e.Error()
		if !slices.ContainsFunc(*m, func(have error) bool { return have.Error() == text }) {
			*m = append(*m, e)
		}
	}
}

// addNew is add for the mistakes of another plan of the same route (the answer after the Input, a
// Socket's messages): one of a field m already has a mistake of is not said again.
func (m *mistakes) addNew(err error) {
	have := map[fieldKey]bool{}
	for _, e := range *m {
		if r, ok := e.(*refusal); ok && r.at != (fieldKey{}) {
			have[r.at] = true
		}
	}
	var more mistakes
	more.add(err)
	for _, e := range more {
		if r, ok := e.(*refusal); !ok || !have[r.at] {
			m.add(e)
		}
	}
}

// fieldKey names a field of a struct type, by its Go name.
type fieldKey struct {
	t    reflect.Type
	name string
}

// keyed marks err, or each mistake it holds, as a mistake of the field name of t, unless it
// already names the field it is about.
func keyed(err error, t reflect.Type, name string) error {
	switch e := err.(type) {
	case mistakes:
		for _, one := range e {
			keyed(one, t, name)
		}
	case *refusal:
		if e.at == (fieldKey{}) {
			e.at = fieldKey{t, name}
		}
	}
	return err
}

// reworded is err with text applied to the reason of each mistake it holds, those of a codec's
// plan included, so that each is a mistake of its own to Check.
func reworded(err error, text func(string) string) error {
	var out mistakes
	switch e := err.(type) {
	case nil:
	case mistakes:
		for _, one := range e {
			out.add(reworded(one, text))
		}
	case wire.Mistakes:
		for _, one := range e {
			out.add(reworded(one, text))
		}
	case *wire.FieldMistake:
		out.add(&refusal{reason: text(e.Error()), at: fieldKey{e.Type, e.Field}})
	case *refusal:
		out.add(&refusal{reason: text(e.reason), at: e.at})
	default:
		out.add(&refusal{reason: text(e.Error())})
	}
	return out.err()
}

// withTagMistakes joins what the tag walk found in a type (tags, with the fields whose tags it has
// said all about) with the codec's error, which text words.
func withTagMistakes(tags mistakes, said map[fieldKey]bool, err error, text func(string) string) error {
	var all mistakes
	all.add(tags.err())
	codec, ok := err.(wire.Mistakes)
	if !ok && err != nil {
		codec = wire.Mistakes{err}
	}
	for _, e := range codec {
		if f, ok := e.(*wire.FieldMistake); ok && f.Tag && said[fieldKey{f.Type, f.Field}] {
			continue
		}
		all.add(reworded(e, text))
	}
	return all.err()
}

// err is m as an error: nil when it is empty, and the one mistake itself when there is one.
func (m mistakes) err() error {
	switch len(m) {
	case 0:
		return nil
	case 1:
		return m[0]
	}
	return m
}

// refused is what a route returns for an Input refused with err: a RegistrationError for each
// mistake, each with the route and the line.
func refused(label string, err error, where string) error {
	all, ok := err.(mistakes)
	if !ok {
		return registrationFailure(label, err, where)
	}
	out := make(RegistrationErrors, len(all))
	for i, e := range all {
		out[i] = registrationFailure(label, e, where)
	}
	return out
}

// inputLabel is what a refusal calls the Input type: its name, or "Input" for a struct written
// in the handler's signature, whose own text is all of its fields.
func inputLabel(t reflect.Type) string {
	if t.Name() == "" && t.Kind() == reflect.Struct {
		return "Input"
	}
	return typeLabel(t)
}

// isRequestField reports whether t is Request, or a pointer to it or an Opt of it, which
// refuseRequestField refuses.
func isRequestField(t reflect.Type) bool {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	} else if k, elem, _, _ := wire.PresenceOf(t); k != wire.None {
		t = elem
	}
	return t == requestType
}

var cleanHoldsRequest sync.Map // reflect.Type -> struct{}: types proven not to hold Request

// holdsRequest reports whether a value of t read from a body could hold a Request: t is one, or
// an exported or embedded part of it is.
func holdsRequest(t reflect.Type) bool {
	if _, ok := cleanHoldsRequest.Load(t); ok {
		return false
	}
	seen := map[reflect.Type]bool{}
	if holdsRequestWalk(t, seen) {
		return true
	}
	for u := range seen {
		cleanHoldsRequest.Store(u, struct{}{})
	}
	return false
}

func holdsRequestWalk(t reflect.Type, seen map[reflect.Type]bool) bool {
	if t == requestType {
		return true
	}
	if _, ok := cleanHoldsRequest.Load(t); ok {
		return false
	}
	if seen[t] {
		return false
	}
	seen[t] = true
	if k, elem, _, _ := wire.PresenceOf(t); k != wire.None {
		return holdsRequestWalk(elem, seen)
	}
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array:
		return holdsRequestWalk(t.Elem(), seen)
	case reflect.Map:
		return holdsRequestWalk(t.Key(), seen) || holdsRequestWalk(t.Elem(), seen)
	case reflect.Struct:
		for i := range t.NumField() {
			if f := t.Field(i); (f.IsExported() || f.Anonymous) && holdsRequestWalk(f.Type, seen) {
				return true
			}
		}
	}
	return false
}

// refuseRequestField refuses every way to write a field of the request view but the one the
// framework fills: an exported field of type Request, named neither Body nor Form, with no tag.
func refuseRequestField(where string, f reflect.StructField) error {
	switch {
	case f.Type != requestType:
		return refusalf("%s is %s, but the request view is always there and is taken by value: write %s bites.Request", where, sourceType(f.Type), f.Name)
	case f.Name == "Body" || f.Name == "Form":
		return refusalf("%s is bites.Request, but a field named %s is the request body: name the field Request", where, f.Name)
	case f.Tag != "":
		return refusalf("%s is bites.Request, the request view the framework fills, so its tag %s is read by nothing: drop it, and read a header, a cookie or a query value through a field of its own with that tag", where, "`"+string(f.Tag)+"`")
	}
	return nil
}

// fillRequest writes the request view into the Input's Request fields.
func (p *inputPlan) fillRequest(in unsafe.Pointer, req *Request) {
	for _, off := range p.reqOffs {
		*(*Request)(unsafe.Add(in, off)) = *req
	}
}

// optOfProvided reports whether t is an Opt of a type a Provider covers, which planProviders
// answers with its own sentence.
func (c *compiler) optOfProvided(t reflect.Type) bool {
	k, elem, _, _ := wire.PresenceOf(t)
	return k == wire.Optional && c.cfg.provIndex(elem) >= 0
}

// add appends tf to the section, refusing a second field with its wire name and keeping the
// counts of lists and maps the decoder sizes its run by.
func (s *textSection) add(tf textField, where string) error {
	key := tf.wire
	if s.kind == secHeader {
		key = strings.ToLower(key)
	}
	if prev, dup := s.byName[key]; dup {
		return refusalf("%s and %s both have the wire name %q", s.fields[prev].goPath, where, tf.wire)
	}
	holder := "an Input can hold at most %d " + secNames[s.kind]
	if s.kind == secForm || s.kind == secMultipart {
		holder = "a Form can hold at most %d"
	}
	if tf.list >= 0 {
		if s.lists == maxLists {
			return refusalf("%s: "+holder+" lists", where, maxLists)
		}
		tf.list = s.lists
		s.lists++
	}
	if tf.mapT != nil {
		if s.maps == maxMaps {
			return refusalf("%s: an Input can hold at most %d query maps", where, maxMaps)
		}
		tf.mapIdx = s.maps
		s.maps++
	}
	if len(s.fields) == maxSectionFields {
		return refusalf("%s: "+holder+" fields", where, maxSectionFields)
	}
	s.byName[key] = len(s.fields)
	s.keys = append(s.keys, key)
	s.folded = append(s.folded, foldKey(key))
	s.fields = append(s.fields, tf)
	return nil
}

// taggedField compiles one field with a source tag: its rule tags are parsed by
// wire.ParseFieldRules for the field's place, and its decoder checks them.
func (c *compiler) taggedField(src sourceTag, where string, f reflect.StructField, off uintptr) (textField, error) {
	place := map[secKind]wire.FieldPlace{secPath: wire.PlacePath, secQuery: wire.PlaceQuery, secHeader: wire.PlaceHeader, secCookie: wire.PlaceCookie}[src.kind]
	if _, ok := f.Tag.Lookup(wire.TagDefault); ok && src.kind == secPath {
		return textField{}, refusalf("%s has a default, but a path parameter is always present", where)
	}
	rules, err := wire.ParseFieldRules(f, place)
	if err != nil {
		return textField{}, refusalf("%s: %v", where, err)
	}
	return c.textField(src.kind, where, f.Type, off, src.name, &rules, src.comma)
}

// holdsSources reports whether the struct t, embedded in an Input, holds what an Input reads: a
// field with a source tag, a field named Body or Form, or a section of an earlier version (which
// compileInput then refuses with the tags to write), directly or through its own embedded structs.
// An embedded struct that holds none of these is a provided type like any other field.
func holdsSources(t reflect.Type) bool {
	return holdsSourcesSeen(t, nil)
}

func holdsSourcesSeen(t reflect.Type, seen map[reflect.Type]bool) bool {
	if k, _, _, _ := wire.PresenceOf(t); k != wire.None {
		return false
	}
	if seen[t] {
		return false
	}
	for i := range t.NumField() {
		f := t.Field(i)
		if f.Name == "Body" || f.Name == "Form" || (f.IsExported() && isRequestField(f.Type)) {
			return true
		}
		for _, k := range sourceKeys {
			if _, ok := f.Tag.Lookup(k); ok {
				return true
			}
		}
		if f.Anonymous {
			ft := f.Type
			if ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			if ft.Kind() == reflect.Struct {
				if seen == nil {
					seen = map[reflect.Type]bool{t: true}
				} else {
					seen[t] = true
				}
				if holdsSourcesSeen(ft, seen) {
					return true
				}
			}
		}
	}
	return false
}

// importPath matches the import path before a package name in a type's string, which Go source
// never writes: "bites.Opt[github.com/nevindra/bites/modules/pg.Cursor]" holds one.
var importPath = regexp.MustCompile(`[\w.\-]+(?:/[\w.\-]+)*/`)

// sourceType is t as it is written in Go source, each type named by its package name alone.
func sourceType(t reflect.Type) string { return importPath.ReplaceAllString(t.String(), "") }

// matchPattern checks the path fields against the pattern's wildcards, both ways (ADR 0007): a
// {name} of the route's own pattern with no field would run the handler with a zero, and a field
// with no {name} would never be filled. A wildcard of the Router's prefix needs no field, since
// the route has it whether the Input reads it or not; one that has a field is filled.
func (c *compiler) matchPattern(p *inputPlan) error {
	own := c.params[min(c.nPrefix, len(c.params)):]
	if p.path == nil {
		if len(own) > 0 {
			return refusalf("the pattern has {%s}, but %s has no field tagged path:%q: add one, as %s string `path:%q`", own[0], c.inName, own[0], exportedName(own[0]), own[0])
		}
		return nil
	}
	s := p.path
	s.pathMap = make([]int, len(c.params))
	for pi, name := range c.params {
		idx, ok := s.byName[name]
		switch {
		case ok:
			s.pathMap[pi] = idx
		case pi < c.nPrefix:
			s.pathMap[pi] = -1
		default:
			return refusalf("the pattern has {%s}, but %s has no field tagged path:%q: add one, as %s string `path:%q`", name, c.inName, name, exportedName(name), name)
		}
	}
	for _, f := range s.fields {
		if !slices.Contains(c.params, f.wire) {
			return refusalf("%s is tagged path:%q, but the pattern has no {%s}: add the wildcard to the pattern, or read the value from the query", f.goPath, f.wire, f.wire)
		}
	}
	return nil
}

// exportedName is a Go field name for a wire name, for an example in a refusal: room_id is RoomID.
func exportedName(wireName string) string {
	var b strings.Builder
	up := true
	for _, r := range wireName {
		if r == '_' || r == '-' || r == '.' {
			up = true
			continue
		}
		if up {
			b.WriteString(strings.ToUpper(string(r)))
			up = false
			continue
		}
		b.WriteRune(r)
	}
	s := b.String()
	if strings.HasSuffix(s, "Id") {
		s = strings.TrimSuffix(s, "Id") + "ID"
	}
	if s == "" {
		return "Value"
	}
	return s
}

type wireNamer interface{ WireNames() map[string]string }

var wireNamerType = reflect.TypeFor[wireNamer]()

// wireNamesOf is the WireNames method of a struct type, if its method set has one, promoted or not.
func wireNamesOf(t reflect.Type) map[string]string {
	if t.Kind() != reflect.Struct || !reflect.PointerTo(t).Implements(wireNamerType) {
		return nil
	}
	return reflect.New(t).Interface().(wireNamer).WireNames()
}

// declaredMap is what a map-returning method of t (WireNames, Descriptions) says about t itself:
// nil when t has no such method, or only one promoted from an embedded struct. Promotion hides
// the difference from the method set, and a promoted method would be read as the outer struct's
// own, so the two are told apart by what the method returns: a map equal to the one an embedded
// struct's method returns is that struct's. When t does declare a method returning exactly that
// map, reading it as the embedded one's gives the same entries and accepts the same keys (every
// field of the embedded struct is a field of t), so the answer cannot differ, and nothing about
// how the compiler builds a promoted method is relied on (ADR 0011, ADR 0020).
func declaredMap(t reflect.Type, get func(reflect.Type) map[string]string) map[string]string {
	own := get(t)
	if own == nil || t.Kind() != reflect.Struct {
		return own
	}
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.Anonymous || f.Type.Kind() != reflect.Struct {
			continue
		}
		if sub := get(f.Type); sub != nil && maps.Equal(own, sub) {
			return nil
		}
	}
	return own
}

// checkWireNames refuses a WireNames key that names no field of the struct whose method gave it.
func checkWireNames(t reflect.Type, names map[string]string, goPath string) error {
	for _, name := range slices.Sorted(maps.Keys(names)) {
		if _, ok := t.FieldByName(name); !ok {
			return refusalf("%s.WireNames names %s, which is not a field", goPath, name)
		}
	}
	return nil
}

// fieldPlace is where a field of a section of kind sits, for its rule tags.
func fieldPlace(kind secKind) wire.FieldPlace {
	switch kind {
	case secPath:
		return wire.PlacePath
	case secQuery:
		return wire.PlaceQuery
	case secHeader:
		return wire.PlaceHeader
	case secCookie:
		return wire.PlaceCookie
	}
	return wire.PlaceForm
}

// section compiles a struct whose fields are text values of one kind: the members of a Form
// (ADR 0044), named by a form tag or the naming policy, with their rule tags; or a Provider's
// Header, Query or Cookie section (ADR 0023), whose fields are named by the naming policy or a
// WireNames method and may have a Defaults method. Embedded structs are inlined. Offsets count
// from t, and the section's off is where t sits in the Input.
func (c *compiler) section(kind secKind, goPath string, t reflect.Type, off uintptr) (*textSection, error) {
	form := kind == secForm || kind == secMultipart
	s := &textSection{kind: kind, off: off, byName: map[string]int{}, typ: t, goPath: goPath}
	var override map[string]string
	if !form {
		override = declaredMap(t, wireNamesOf)
		if err := checkWireNames(t, override, goPath); err != nil {
			return nil, err
		}
	}
	var bad mistakes
	var walk func(t reflect.Type, base uintptr, goPath string, override map[string]string)
	walk = func(t reflect.Type, base uintptr, goPath string, override map[string]string) {
		member := func(f reflect.StructField) error {
			fpath := goPath + "." + f.Name
			if f.Anonymous && f.Type.Kind() == reflect.Pointer {
				return refusalf("%s is an embedded pointer, which cannot be inlined; embed the struct by value", fpath)
			}
			if f.Anonymous && f.Type.Kind() == reflect.Struct && !isFormFileType(f.Type) {
				if k, _, _, _ := wire.PresenceOf(f.Type); k == wire.None {
					var merged map[string]string
					if !form {
						inner := declaredMap(f.Type, wireNamesOf)
						if err := checkWireNames(f.Type, inner, fpath); err != nil {
							return err
						}
						merged = maps.Clone(inner)
						if merged == nil {
							merged = map[string]string{}
						}
						maps.Copy(merged, override)
					}
					walk(f.Type, base+f.Offset, fpath, merged)
					return nil
				}
			}
			if !f.IsExported() {
				return refusalf("%s is unexported, so nothing can fill it", fpath)
			}
			var name string
			var rules wire.FieldRules
			if form {
				n, err := c.formMemberName(fpath, f)
				if err != nil {
					return err
				}
				name = n
				place := wire.PlaceForm
				if kind == secMultipart && holdsFile(f.Type, map[reflect.Type]bool{}) {
					place = wire.PlaceFile
					if err := refuseWrappedFile(fpath, f.Type); err != nil {
						return err
					}
					if !fileShapeOK(f.Type) {
						return badFileShape(fpath, f.Type)
					}
				}
				if rules, err = wire.ParseFieldRules(f, place); err != nil {
					return refusalf("%s: %v", fpath, err)
				}
			} else {
				if err := refuseProviderTag(fpath, kind, f.Tag); err != nil {
					return err
				}
				var err error
				if rules, err = wire.ParseFieldRules(f, fieldPlace(kind)); err != nil {
					return refusalf("%s: %v", fpath, err)
				}
				n, ok := override[f.Name]
				switch {
				case ok:
				case kind == secHeader:
					n = wire.HeaderName(f.Name)
				default:
					n = c.a.naming(f.Name)
				}
				name = n
			}
			if err := refuseJSONRename(fpath, kind, f.Tag, name); err != nil {
				return err
			}
			tf, err := c.textField(kind, fpath, f.Type, base+f.Offset, name, &rules, false)
			if err != nil {
				return err
			}
			return s.add(tf, fpath)
		}
		for i := range t.NumField() {
			bad.add(keyed(member(t.Field(i)), t, t.Field(i).Name))
		}
	}
	walk(t, 0, goPath, override)
	if len(bad) > 0 {
		return nil, bad.err()
	}
	if !form {
		if err := sectionDefaults(s); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// defaulter is the optional method of a Section's struct that states what an omitted field
// means (ADR 0041).
type defaulter interface{ Defaults() map[string]string }

var defaulterType = reflect.TypeFor[defaulter]()

// fieldDefaults is the Defaults method of a struct type, if its method set has one.
func fieldDefaults(t reflect.Type) map[string]string {
	if t.Kind() != reflect.Struct || !reflect.PointerTo(t).Implements(defaulterType) {
		return nil
	}
	return reflect.New(t).Interface().(defaulter).Defaults()
}

// sectionDefaults reads the Defaults methods of a text section's struct and of every struct it
// embeds (ADR 0041): each embedded struct's own method states the defaults of its own fields, and
// the section struct's own method wins for a field both name, as Descriptions and WireNames do.
// Each entry is decoded here by the field's own text decoder, so a default its type refuses is
// refused at Registration, and the same decoder fills the field on every request that omits it.
func sectionDefaults(s *textSection) error {
	var collect func(t reflect.Type, prefix, label string) (map[int]string, error)
	collect = func(t reflect.Type, prefix, label string) (map[int]string, error) {
		merged := map[int]string{}
		for i := range t.NumField() {
			f := t.Field(i)
			if !f.Anonymous || f.Type.Kind() != reflect.Struct {
				continue
			}
			if k, _, _, _ := wire.PresenceOf(f.Type); k != wire.None {
				continue
			}
			sub, err := collect(f.Type, prefix+"."+f.Name, typeLabel(f.Type))
			if err != nil {
				return nil, err
			}
			maps.Copy(merged, sub)
		}
		own := declaredMap(t, fieldDefaults)
		if len(own) == 0 {
			return merged, nil
		}
		var names []string
		for _, f := range s.fields {
			if rest, ok := strings.CutPrefix(f.goPath, prefix+"."); ok {
				names = append(names, lastName(rest))
			}
		}
		for _, k := range sortedKeys(own) {
			idx := -1
			for i, f := range s.fields {
				if f.goPath == prefix+"."+k {
					idx = i
					break
				}
			}
			if idx < 0 {
				for i, f := range s.fields {
					if strings.HasPrefix(f.goPath, prefix+".") && lastName(f.goPath) == k {
						idx = i
						break
					}
				}
			}
			if idx < 0 {
				return nil, refusalf("%s.Defaults names %s, which is not a field of %s (its fields: %s)", label, k, typeLabel(t), strings.Join(names, ", "))
			}
			merged[idx] = own[k]
		}
		return merged, nil
	}
	label := sectionLabel(s)
	chosen, err := collect(s.typ, label, label)
	if err != nil {
		return err
	}
	for _, idx := range slices.Sorted(maps.Keys(chosen)) {
		f := &s.fields[idx]
		text := chosen[idx]
		switch {
		case s.kind == secPath:
			return refusalf("%s has a default, but a path parameter is always present", f.goPath)
		case f.mapT != nil:
			return refusalf("%s is a map and has a default: a default would be one map shared by every request or a copy made for each, so a map has none", f.goPath)
		case f.list >= 0 || f.csv:
			return refusalf("%s is a list and has a default: a list default would be one slice shared by every request or a copy made for each, so a list has none", f.goPath)
		case !f.required:
			return refusalf("%s is an Opt and has a default: a default removes the absence an Opt exists to report, so make it a plain %s", f.goPath, typeLabel(f.typ))
		}
		v := reflect.New(f.typ)
		if err := f.dec(v.UnsafePointer(), text); err != nil {
			return refusalf("%s has the default %q, which its own type refuses: %v", f.goPath, text, err)
		}
		f.hasDef, f.def, f.defVal, f.required = true, text, v.Elem(), false
	}
	return nil
}

// textField reads one field's type and its rules. A scalar is decoded by wire.CompileTextRules,
// which also checks the field's rules; a slice is filled from repeated keys, or from one
// comma-separated value when comma is set (a query tag's ",comma"), with its element compiled the
// same way (ADR 0042). rules is the field's parsed rule tags, never nil.
func (c *compiler) textField(kind secKind, fpath string, t reflect.Type, off uintptr, name string, rules *wire.FieldRules, comma bool) (textField, error) {
	tf, err := c.textValue(kind, fpath, t, off, name, rules, comma)
	if err != nil {
		return tf, err
	}
	if err := c.fieldTexts(kind, &tf); err != nil {
		return tf, err
	}
	return tf, nil
}

func (c *compiler) textValue(kind secKind, fpath string, t reflect.Type, off uintptr, name string, rules *wire.FieldRules, comma bool) (textField, error) {
	tf := textField{goPath: fpath, wire: name, off: off, list: -1, required: true, ft: t, rules: *rules}
	tf.loc = secNames[kind] + "." + name
	if kind == secMultipart {
		if ft, ok, err := c.fileField(tf, t, off); ok {
			return ft, err
		}
	} else if holdsFile(t, map[reflect.Type]bool{}) {
		return tf, refusalf("%s is a FormFile outside a Form; a file is a part of a multipart body, so make it a member of the Input's Form field", fpath)
	}
	if t == ifMatchType {
		if !rules.IsZero() {
			return tf, refusalf("%s is an IfMatch, which the framework parses and the handler checks with Check; it takes no rule tag", fpath)
		}
		return c.ifMatchField(kind, tf, name)
	}
	pk, elem, vOff, fOff := wire.PresenceOf(t)
	inner := t
	switch pk {
	case wire.Nullable:
		return tf, refusalf("%s is a Null; text has no null, so the type would promise a state no request can produce: use Opt[T] for a value that may be missing", fpath)
	case wire.Optional:
		if elem == ifMatchType {
			return tf, refusalf("%s is an Opt of IfMatch, but an IfMatch is already absent when the request sent no If-Match: make the field an IfMatch and ask Present() in the handler", fpath)
		}
		if k, _, _, _ := wire.PresenceOf(elem); k != wire.None {
			return tf, refusalf("%s: an Opt of %s is not allowed in a text value; text has no null", fpath, typeLabel(elem))
		}
		tf.required = false
		inner = elem
	}
	if kind == secPath && pk == wire.Optional {
		return tf, refusalf("%s is an Opt, but a path parameter is always present", fpath)
	}
	if inner.Kind() == reflect.Slice && inner.Elem() == byteType && !implementsText(inner) {
		return tf, refusalf("%s is []byte, which a %s value cannot fill: text is a string, so write string (and decode it in the handler), or a type of your own with UnmarshalText", fpath, secNames[kind])
	}
	if inner.Kind() == reflect.Array && !implementsText(inner) {
		if kind == secPath {
			return tf, refusalf("%s is %s, an array, but a path parameter holds one value: give each one its own wildcard and field", fpath, typeLabel(inner))
		}
		return tf, refusalf("%s is %s, an array, which no text value fills: write []%s (a repeated key, or a header's comma list) with validate:\"len=%d\"", fpath, typeLabel(inner), typeLabel(inner.Elem()), inner.Len())
	}
	if inner.Kind() == reflect.Map && !implementsText(inner) {
		return c.mapFieldOf(kind, tf, inner, pk, off, vOff, fOff)
	}
	if comma {
		if inner.Kind() != reflect.Slice || implementsText(inner) {
			return tf, refusalf("%s is tagged ,comma, which reads one comma-separated value into a slice, but it is a %s: make it a slice, or drop ,comma", fpath, typeLabel(inner))
		}
		return c.csvField(kind, tf, inner, pk, off, vOff, fOff)
	}
	if inner.Kind() == reflect.Slice && !implementsText(inner) {
		if kind == secPath {
			return tf, refusalf("%s is a list, but a path parameter holds one value", fpath)
		}
		et := inner.Elem()
		if et == ifMatchType {
			return tf, refusalf("%s is a list of IfMatch, but If-Match is one header whose value is already a list of entity-tags: make the field an IfMatch", fpath)
		}
		if k, _, _, _ := wire.PresenceOf(et); k != wire.None {
			return tf, refusalf("%s: a list element cannot be %s, absence means nothing there", fpath, typeLabel(et))
		}
		dec, err := wire.CompileTextRules(et, c.a.formats, rules.Elem)
		if err != nil {
			return tf, refusalf("%s: %v", fpath, err)
		}
		c.noteFormatless(et, fpath)
		tf.items = rules.Items
		tf.dec, tf.sliceT, tf.elemSize, tf.typ = dec, inner, et.Size(), inner
		tf.list = 0 // assigned by the section
		tf.listOff = off
		if pk == wire.Optional {
			tf.listOff, tf.flagOff, tf.hasFlag = off+vOff, off+fOff, true
		}
		return tf, nil
	}
	dec, err := wire.CompileTextRules(t, c.a.formats, rules)
	if err != nil {
		return tf, refusalf("%s: %v", fpath, err)
	}
	c.noteFormatless(inner, fpath)
	tf.dec, tf.typ = dec, inner
	tf.scalar = keepsNoText(inner)
	return tf, nil
}

// fieldTexts decodes a field's default and example tags with the field's own decoder, once, at
// Registration (ADR 0041): a default its own type or rules refuse is refused here, and the same
// decoder fills the field on every request that omits it.
func (c *compiler) fieldTexts(kind secKind, f *textField) error {
	r := &f.rules
	if r.HasDefault {
		switch {
		case kind == secPath:
			return refusalf("%s has a default, but a path parameter is always present", f.goPath)
		case f.file != nil:
			return refusalf("%s is a file and has a default: a file is sent or it is not, so make it an Opt[FormFile] when it may be missing", f.goPath)
		case f.ifMatch:
			return refusalf("%s is an IfMatch and has a default: an absent If-Match is what Present reports", f.goPath)
		case f.mapT != nil:
			return refusalf("%s is a map and has a default: a default would be one map shared by every request or a copy made for each, so a map has none", f.goPath)
		case f.list >= 0 || f.csv:
			return refusalf("%s is a list and has a default: a list default would be one slice shared by every request or a copy made for each, so a list has none", f.goPath)
		case !f.required:
			return refusalf("%s is an Opt and has a default: a default removes the absence an Opt exists to report, so make it a plain %s", f.goPath, typeLabel(f.typ))
		}
		v := reflect.New(f.typ)
		if err := f.dec(v.UnsafePointer(), r.Default); err != nil {
			return refusalf("%s has default:%q, which its own type or rules refuse: %v", f.goPath, r.Default, err)
		}
		f.hasDef, f.def, f.defVal, f.required = true, r.Default, v.Elem(), false
	}
	if r.HasExample {
		switch {
		case f.file != nil || f.ifMatch || f.mapT != nil:
			return refusalf("%s has an example tag, but an example is written for a scalar or a list value only", f.goPath)
		case f.list >= 0 || f.csv:
			v := reflect.MakeSlice(f.sliceT, 0, 0)
			for part := range strings.SplitSeq(r.Example, ",") {
				e := reflect.New(f.sliceT.Elem())
				if err := f.dec(e.UnsafePointer(), strings.TrimSpace(part)); err != nil {
					return refusalf("%s has example:%q, which its own type or rules refuse: %v", f.goPath, r.Example, err)
				}
				v = reflect.Append(v, e.Elem())
			}
			f.hasEx, f.exVal = true, v
		default:
			v := reflect.New(f.ft)
			if err := f.dec(v.UnsafePointer(), r.Example); err != nil {
				return refusalf("%s has example:%q, which its own type or rules refuse: %v", f.goPath, r.Example, err)
			}
			ev := v.Elem()
			if k, elem, vOff, _ := wire.PresenceOf(f.ft); k == wire.Optional {
				ev = reflect.NewAt(elem, unsafe.Add(v.UnsafePointer(), vOff)).Elem()
			}
			f.hasEx, f.exVal = true, ev
		}
	}
	return nil
}

// noteFormatless records a text field whose type is a uuid, or a ULID, of a package other than the standard
// library's, which the core reads as a plain TextUnmarshaler: a value that does not decode is told
// "expected a valid value" and the document says string with no format. The app says so once per
// type when it starts, with the option that fixes it (TextFormat), since nothing else would.
func (c *compiler) noteFormatless(t reflect.Type, fpath string) {
	uuidLike := t.Name() == "UUID" && t.PkgPath() != "uuid" && strings.Contains(t.PkgPath(), "uuid")
	ulidLike := t.Name() == "ULID" && strings.Contains(t.PkgPath(), "ulid")
	if !uuidLike && !ulidLike {
		return
	}
	if _, ok := c.a.formats[t]; ok {
		return
	}
	c.a.formatless.LoadOrStore(t, c.method+" "+fpath)
}

// csvField compiles a comma-separated list, a field tagged query:"tags,comma" (ADR 0042). It is
// decoded as one value, so it takes the scalar path for presence and repeats (a second key is
// "sent more than once"); only its storage is a list.
func (c *compiler) csvField(kind secKind, tf textField, t reflect.Type, pk wire.PresenceKind, off, vOff, fOff uintptr) (textField, error) {
	if kind != secQuery && kind != secHeader {
		return tf, refusalf("%s is tagged ,comma, which only a query or a header value reads; a %s holds one value, and a repeated field is a plain []%s", tf.goPath, secNames[kind], typeLabel(t.Elem()))
	}
	et := t.Elem()
	if k, _, _, _ := wire.PresenceOf(et); k != wire.None {
		return tf, refusalf("%s: a list element cannot be %s, absence means nothing there", tf.goPath, typeLabel(et))
	}
	dec, err := wire.CompileTextRules(et, c.a.formats, tf.rules.Elem)
	if err != nil {
		return tf, refusalf("%s: %v", tf.goPath, err)
	}
	c.noteFormatless(et, tf.goPath)
	tf.items = tf.rules.Items
	tf.dec, tf.sliceT, tf.elemSize, tf.typ, tf.csv = dec, t, et.Size(), t, true
	tf.listOff = off
	if pk == wire.Optional {
		tf.listOff, tf.flagOff, tf.hasFlag = off+vOff, off+fOff, true
	}
	return tf, nil
}

// mapFieldOf compiles a map in the query, the members of a deepObject: `filter[name]=x&filter[age]=3`
// fills map[string]V (ADR 0042). The key is decoded by the key type's own text decoding, so a key type
// whose UnmarshalText accepts only some keys lists the keys that are allowed, and the value by V's, as any text value is.
func (c *compiler) mapFieldOf(kind secKind, tf textField, t reflect.Type, pk wire.PresenceKind, off, vOff, fOff uintptr) (textField, error) {
	if kind != secQuery {
		return tf, refusalf("%s is a map, which only a query value reads, as ?%s[key]=value; a %s holds one value for each name, so give each key its own field", tf.goPath, tf.wire, secNames[kind])
	}
	kt, vt := t.Key(), t.Elem()
	if kt.Kind() != reflect.String {
		return tf, refusalf("%s: the key of a query map is a string, because it is the text a client writes in the brackets, and %s is not: use map[string]%s", tf.goPath, typeLabel(kt), typeLabel(vt))
	}
	if k, _, _, _ := wire.PresenceOf(vt); k != wire.None {
		return tf, refusalf("%s: a map value cannot be %s, absence means nothing there", tf.goPath, typeLabel(vt))
	}
	if k := vt.Kind(); (k == reflect.Slice || k == reflect.Array) && !implementsText(vt) {
		return tf, refusalf("%s: a query map holds one value for each key, and %s is a %s; a key sent twice is a 400, so there is no list under a key", tf.goPath, typeLabel(vt), k)
	}
	keyDec, err := wire.CompileTextWith(kt, c.a.formats)
	if err != nil {
		return tf, refusalf("%s: the key: %v", tf.goPath, err)
	}
	dec, err := wire.CompileTextRules(vt, c.a.formats, tf.rules.Elem)
	if err != nil {
		return tf, refusalf("%s: %v", tf.goPath, err)
	}
	c.noteFormatless(vt, tf.goPath)
	var mem wire.Members
	if tf.rules.Members != nil {
		mem = *tf.rules.Members
	} else {
		// The head is bounded already, but a client may fit a thousand short members in 8 KiB: the
		// count is bounded by default, as every limit is (ADR 0024).
		mem = wire.Members{Max: c.a.limits.MaxFields, Message: wire.CountMessage(0, c.a.limits.MaxFields, "member")}
	}
	tf.dec, tf.typ = dec, t
	tf.mapT, tf.keyT, tf.valT, tf.keyDec, tf.members = t, kt, vt, keyDec, &mem
	switch t {
	case mapStringStringType:
		tf.mapKind = mapKindStringString
	case mapStringIntType:
		tf.mapKind = mapKindStringInt
	case mapStringInt64Type:
		tf.mapKind = mapKindStringInt64
	default:
		pair := reflect.StructOf([]reflect.StructField{{Name: "K", Type: kt}, {Name: "V", Type: vt}})
		tf.pairT, tf.pairV = pair, pair.Field(1).Offset
	}
	tf.listOff = off
	if pk == wire.Optional {
		tf.listOff, tf.flagOff, tf.hasFlag = off+vOff, off+fOff, true
	}
	return tf, nil
}

var (
	mapStringStringType = reflect.TypeFor[map[string]string]()
	mapStringIntType    = reflect.TypeFor[map[string]int]()
	mapStringInt64Type  = reflect.TypeFor[map[string]int64]()
)

var textUnmarshalerType = reflect.TypeFor[interface{ UnmarshalText([]byte) error }]()

// keepsNoText reports whether t is a number or a bool decoded by the framework's own decoder,
// which parses its text and keeps none of it: a type with an UnmarshalText of its own, or a
// framework constraint type, is not.
func keepsNoText(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64:
	default:
		return false
	}
	if implementsText(t) {
		return false
	}
	c, err := wire.ConstraintOf(t)
	return err == nil && c.Kind == wire.ConNone
}

// needsText reports whether the plan keeps any text of the request, and marks the path and
// query sections whose fields are all scalars (see textSection.scalars).
func (p *inputPlan) needsText() bool {
	need := p.body != nil || len(p.provs) > 0 || p.header != nil || p.cookie != nil || len(p.ifMatch) > 0
	for _, s := range []*textSection{p.path, p.query} {
		if s == nil {
			continue
		}
		s.scalars = s.lists == 0 && s.maps == 0
		for i := range s.fields {
			if !s.fields[i].scalar || s.fields[i].list >= 0 || s.fields[i].csv {
				s.scalars = false
			}
		}
		need = need || !s.scalars
	}
	return need
}

func implementsText(t reflect.Type) bool {
	return t.Kind() != reflect.Pointer && reflect.PointerTo(t).Implements(textUnmarshalerType)
}

var (
	bytesType = reflect.TypeFor[[]byte]()
	byteType  = reflect.TypeFor[byte]()
	ownPkg    = reflect.TypeFor[Raw[int]]().PkgPath()
)

// Raw is a Body that keeps the exact bytes beside the decoded value (ADR 0044), for a webhook
// whose signature covers the bytes as sent: re-encoding Value does not reproduce them. The
// handler checks Bytes against the signature with the secret its struct holds.
type Raw[T any] struct {
	// Value is the request body decoded into T.
	Value T
	raw   []byte
}

// Bytes is the request body exactly as it arrived. It is not modified afterwards and not
// reused for another request (ADR 0008). Do not write to it: the strings of Value are views of
// these bytes, so a write changes Value too.
func (r Raw[T]) Bytes() []byte { return r.raw }

func isOwn(t reflect.Type, prefix string) bool {
	return t.Kind() == reflect.Struct && t.PkgPath() == ownPkg && strings.HasPrefix(t.Name(), prefix)
}

// replacePath replaces old with new in msg where old starts a Go path: at the start of msg or
// after a byte that cannot end an identifier, so a field SubOrder is not read as the type Order.
func replacePath(msg, old, new string) string {
	var b strings.Builder
	for {
		i := strings.Index(msg, old)
		if i < 0 {
			b.WriteString(msg)
			return b.String()
		}
		c := byte(' ')
		if i > 0 {
			c = msg[i-1]
		}
		b.WriteString(msg[:i])
		if c == '_' || c == '.' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' {
			b.WriteString(old)
		} else {
			b.WriteString(new)
		}
		msg = msg[i+len(old):]
	}
}

// body compiles the Body section; its type decides how the request body is read (ADR 0044).
func (c *compiler) body(goPath string, t reflect.Type, off uintptr, rules *wire.FieldRules) (*bodyPlan, error) {
	if o := findOneOf(t); o != nil {
		return nil, refusalf("%s holds a %s; a OneOf is a handler's return type, not a request body", goPath, oneOfName(o))
	}
	opts := jsoncodec.Options{
		Formats:      c.a.formats,
		FormatsKey:   c.a.formatsKey(),
		JSONSchemas:  c.a.jsonSchemas,
		SchemasKey:   c.a.schemasKey(),
		Names:        c.a.naming,
		AllowUnknown: c.cfg.unknown,
		MaxDepth:     c.a.limits.MaxDepth,
	}
	if rules.Checks() {
		opts.Rules = rules
	}
	compile := func(dt reflect.Type) (*jsoncodec.Decoder, error) {
		tags, said := refuseForeignTagsIn(goPath, dt, inBody)
		d, err := jsoncodec.CompileDecoder(dt, opts)
		err = withTagMistakes(tags, said, err, func(msg string) string {
			if rest, ok := strings.CutPrefix(msg, typeLabel(dt)); ok && dt == t {
				return goPath + rest
			}
			return msg
		})
		if err != nil {
			return nil, err
		}
		return d, nil
	}
	compileXML := func(dt reflect.Type) (*xmlcodec.Decoder, error) {
		if rules.Checks() {
			return nil, refusalf("%s is an XML struct, whose Body field takes no rule of its own: put the rules on its members", goPath)
		}
		tags, said := refuseForeignTagsIn(goPath, dt, inXMLBody)
		d, err := xmlcodec.CompileDecoder(dt, xmlcodec.Options{Formats: c.a.formats, AllowUnknown: c.cfg.unknown, MaxDepth: c.a.limits.MaxDepth, MaxErrors: maxErrors})
		err = withTagMistakes(tags, said, err, func(msg string) string {
			if dt == t {
				// The plan names a field from its type; the Input names it from the Body field,
				// in every place the message names one.
				return replacePath(msg, typeLabel(dt)+".", goPath+".")
			}
			return msg
		})
		if err != nil {
			return nil, err
		}
		return d, nil
	}
	if k, elem, vOff, fOff := wire.PresenceOf(t); k == wire.Optional {
		if k2, _, _, _ := wire.PresenceOf(elem); k2 == wire.Optional {
			return nil, refusalf("%s is Opt[%s]; a Body cannot be Opt of Opt: use Opt[%s] once", goPath, typeLabel(elem), typeLabel(elem))
		}
		switch elem.Kind() {
		case reflect.Struct, reflect.Slice, reflect.Map, reflect.Array:
		default:
			return nil, refusalf("%s is Opt[%s]; an Opt Body is a JSON body that may be absent, so it holds a struct, slice or map", goPath, typeLabel(elem))
		}
		b, err := c.body(goPath, elem, off+vOff, rules)
		if err != nil {
			return nil, err
		}
		if b.kind != bodyJSON && b.kind != bodyXML {
			return nil, refusalf("%s is Opt[%s]; an Opt Body is a JSON body that may be absent, and a %[2]s is a Body of its own: give it without Opt", goPath, typeLabel(elem))
		}
		b.opt, b.optOff = true, off+fOff
		return b, nil
	}
	switch {
	case t == bytesType:
		return &bodyPlan{kind: bodyBytes, off: off}, nil
	case t == uploadType:
		return &bodyPlan{kind: bodyUpload, off: off}, nil
	case t == bodyReaderType:
		return &bodyPlan{kind: bodyReader, off: off}, nil
	case containsType(t, bodyReaderType):
		return nil, refusalf("%s holds a BodyReader; a BodyReader is the whole Body, read as it arrives, not a field of a JSON body", goPath)
	case containsUpload(t):
		return nil, refusalf("%s holds an Upload; an Upload is the whole Body, read part by part, not a field of a JSON body", goPath)
	case isOwn(t, "Raw[") && xmlcodec.IsXML(t.Field(0).Type):
		d, err := compileXML(t.Field(0).Type)
		if err != nil {
			return nil, err
		}
		return &bodyPlan{kind: bodyRaw, off: off, xdec: d, valOff: t.Field(0).Offset, rawOff: t.Field(1).Offset}, nil
	case xmlcodec.IsXML(t):
		d, err := compileXML(t)
		if err != nil {
			return nil, err
		}
		return &bodyPlan{kind: bodyXML, off: off, xdec: d}, nil
	case isOwn(t, "Raw["):
		d, err := compile(t.Field(0).Type)
		if err != nil {
			return nil, err
		}
		return &bodyPlan{kind: bodyRaw, off: off, dec: d, valOff: t.Field(0).Offset, rawOff: t.Field(1).Offset}, nil
	}
	if p := firstFile(goPath, t); p != "" {
		return nil, refusalf("%s is a FormFile in a JSON body; a file is a part of a multipart body, so move the fields to the Input's Form field, which is read as multipart/form-data when it holds a file", p)
	}
	switch t.Kind() {
	case reflect.Struct, reflect.Slice, reflect.Map, reflect.Array:
		d, err := compile(t)
		if err != nil {
			return nil, err
		}
		return &bodyPlan{kind: bodyJSON, off: off, dec: d}, nil
	}
	return nil, refusalf("%s is %s; a Body is a struct, slice or map (read as JSON), a struct with an XMLName field (read as XML), []byte, Raw[T], Upload or BodyReader, and a form is a Form section beside it", goPath, t)
}
