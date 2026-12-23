package bites

import (
	"fmt"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/nevindra/bites/internal/jsoncodec"
	"github.com/nevindra/bites/internal/wire"
	"github.com/nevindra/bites/internal/xmlcodec"
)

// The tags of an Input (decisions D1, D2). A field says where its value comes from with one source
// tag, path, query, header or cookie, whose value is the name a client sends; the rule tags of
// wire.RuleTags (validate, pattern, default, example) say what it must hold. A member of a Form is
// named by a form tag, a member of a JSON Body by a json tag. Every tag key on an Input field is
// read or refused: a key bites does not read would state a place or a rule that nothing keeps, so
// a request that breaks it would be accepted without a word (the silent wire: tag of the sweep's
// S4). Inside a Body, a WebSocket message and an answer, a key that states a rule or a description
// to another framework is refused the same way, and keys that say nothing about the JSON (db,
// gorm, xml, yaml) are left alone, because a shared type may carry them for another reader.

// sourceKeys are the tag keys that say where a field's value comes from, in the order a refusal
// lists them.
var sourceKeys = []string{"path", "query", "header", "cookie"}

var sourceKinds = map[string]secKind{"path": secPath, "query": secQuery, "header": secHeader, "cookie": secCookie}

// inputKeys are the tag keys an Input field may carry.
var inputKeys = append(slices.Clone(sourceKeys), wire.RuleTags...)

// formKeys are the tag keys a member of a Form may carry; json is let through when it agrees with
// the form name (refuseJSONRename).
var formKeys = append([]string{"form", "json"}, wire.RuleTags...)

// bodyKeys are the tag keys a member of a JSON Body is read by (default is refused there, by
// foreignTags).
var bodyKeys = []string{"json", wire.TagValidate, wire.TagPattern, wire.TagExample}

// otherReaders are tag keys other libraries read that a shared type may carry in a Body or an
// answer, let through there and never taken for a misspelling of a key bites reads.
var otherReaders = []string{"bson", "yaml", "xml", "toml", "db", "gorm", "form", "mapstructure", "msgpack", "protobuf", "sql", "csv", "env"}

// sourceTag is what a field's source tag says.
type sourceTag struct {
	kind  secKind // secNone for a field with no source tag
	name  string  // the wire name: the {name} of the pattern, the query key, the header, the cookie
	comma bool    // ,comma: one comma-separated value read into a slice
}

// A foreignTag is a struct tag key that another Go framework or validator reads and bites does not:
// each group says what bites reads in its place.
type foreignTag struct {
	keys    []string
	instead string
	// answer is what is said on a member of an answer, when instead does not fit there; noAnswer
	// is a key that says nothing of a value that is written, and is let through there.
	answer   string
	noAnswer bool
	// rule says instead is a validate tag, which a pointer does not take.
	rule bool
}

// answerBound is what is said of a bound on a member of an answer, which bites does not check.
const answerBound = "an answer's bounds are not checked, and the API document does not state them: drop the tag, or write it as a validate tag if the type is a Body too"

var foreignTags = []foreignTag{
	{[]string{"binding"}, `bites reads rules from a validate tag, in the same words: validate:"min=1,max=200"`, answerBound, false, true},
	{[]string{"uri", "param", "params"}, `a path value is a field tagged path:"id"`, "", true, false},
	{[]string{"reqHeader"}, `a header is a field tagged header:"X-Token"`, "", true, false},
	{[]string{"minLength", "maxLength"}, `a length is validate:"min=1,max=200"`, answerBound, false, true},
	{[]string{"minimum", "maximum"}, `a bound is validate:"min=1,max=100"`, answerBound, false, true},
	{[]string{"exclusiveMinimum", "exclusiveMaximum"}, `an exclusive bound of a float is validate:"gt=0,lt=1" (an integer's is min or max with the next integer)`, answerBound, false, true},
	{[]string{"multipleOf"}, `a step is validate:"multipleof=0.01"`, answerBound, false, true},
	{[]string{"minItems", "maxItems"}, `a list's count is validate:"min=1,max=10"`, answerBound, false, true},
	{[]string{"uniqueItems"}, `a list that holds no value twice is validate:"unique"`, answerBound, false, true},
	{[]string{"minProperties", "maxProperties"}, `a map's count is validate:"min=1,max=10"`, answerBound, false, true},
	{[]string{"format"}, `a checked format is validate:"email" (or url, uri, uuid, hostname, ipv4, ipv6, ip), a day is a bites.Date and an instant a time.Time`, "", false, true},
	{[]string{"timeFormat"}, "a time.Time is RFC 3339 and a day is a bites.Date; another text is a type of your own with MarshalText and UnmarshalText", "", false, false},
	{[]string{"enum"}, `the values a field may hold are validate:"oneof=draft published"`, "", false, true},
	{[]string{"const"}, `the one value a field may hold is validate:"oneof=draft"`, "", false, true},
	{[]string{"required"}, "a plain field is required and an Opt[T] may be absent", "a member of an answer is always written, unless it is an Opt[T] or its json tag has omitempty or omitzero: drop the tag", false, false},
	{[]string{"dependentRequired"}, "a rule across fields is the Validate method of the Input", answerBound, false, false},
	{[]string{"doc", "description"}, "a field's description is its doc comment, read by bites-doc", "", false, false},
	{[]string{"patternDescription"}, "what a pattern means is said in the field's doc comment, read by bites-doc", "", false, false},
	{[]string{"deprecated"}, `a deprecated field has a paragraph that starts with "Deprecated:" in its doc comment, read by bites-doc`, "", false, false},
	{[]string{"readOnly"}, `a Body member only the server sends is validate:"readonly"`, "", false, false},
	{[]string{"writeOnly"}, "a member a client only sends is left out of the answer: give the answer a type of its own without it", "", false, false},
	{[]string{"hidden"}, "the API document states every member that is read or written: drop the tag, or take the member out of the type", "", false, false},
	{[]string{"nullable"}, "a value that may be null is a Null[T]", "", false, false},
	{[]string{"additionalProperties"}, "a member the type does not name is a 400, or ignored on a route with AcceptUnknownMembers(); members with any name are a map", "an answer has the members of its type and no other: drop the tag, or write members with any name as a map", false, false},
	{[]string{"encoding"}, "a []byte is written as base64, and any other encoding is a type of your own with MarshalText and UnmarshalText", "", false, false},
	{[]string{"contentType"}, `the media types of a file are validate:"accept=image/png image/jpeg,maxsize=5MiB" on a FormFile`, "", false, false},
	{[]string{"nameHint"}, "a schema is named after its Go type, or by Info.SchemaName: give the struct a named type", "", false, false},
}

// foreignKey reports whether k is a key of foreignTags.
func foreignKey(k string) bool {
	return slices.ContainsFunc(foreignTags, func(g foreignTag) bool { return slices.Contains(g.keys, k) })
}

// foreignMistakes refuses each key of keys that is one of foreignTags, on the field at where. Keys
// that are said the same way in bites (minLength and maxLength) are one mistake, so a field moved
// from another framework says all it needs in one run. t is the field's type and reads where a rule
// tag of the field would be read, which decide what is said of a rule on a pointer.
func foreignMistakes(where string, t reflect.Type, keys []string, place tagPlace, reads wire.FieldPlace) (bad mistakes) {
	for _, g := range foreignTags {
		instead := g.instead
		if place.written() && g.noAnswer {
			continue
		}
		if place.written() && g.answer != "" {
			instead = g.answer
		} else if g.rule {
			instead += onPointerType(t, reads)
		}
		var on []string
		for _, k := range keys {
			if slices.Contains(g.keys, k) {
				on = append(on, k)
			}
		}
		switch len(on) {
		case 0:
		case 1:
			bad.add(refusalf("%s has a %s tag, which bites does not read: %s", where, on[0], instead))
		default:
			bad.add(refusalf("%s has %s tags, which bites does not read: %s", where, strings.Join(on, " and "), instead))
		}
	}
	return bad
}

// onPointerType is what the advice to write a rule tag adds on a field of type t that holds a
// pointer, on which the rule would be refused next: the type to declare with it. It is "" for any
// other field, and for a pointer to what takes no rule.
func onPointerType(t reflect.Type, reads wire.FieldPlace) string {
	bare, held := wire.Pointerless(t)
	if !held {
		return ""
	}
	switch k := bare.Kind(); {
	case k == reflect.Bool, k == reflect.Struct, k == reflect.Interface:
		return ""
	}
	return ", on a field declared " + wire.PointerAdvice(t, reads) + ", since a rule is not read on " + wire.PublicName(t)
}

// tagKeys lists the keys of a struct tag in order, by the convention reflect.StructTag.Get reads:
// space-separated key:"value" pairs. A tag that breaks the convention is an error, since Get would
// read none of it, and so is a key written twice, since Get would read only the first.
func tagKeys(tag reflect.StructTag) ([]string, error) {
	var keys []string
	s := string(tag)
	for {
		s = strings.TrimLeft(s, " ")
		if s == "" {
			return keys, nil
		}
		i := 0
		for i < len(s) && s[i] > ' ' && s[i] != ':' && s[i] != '"' && s[i] != 0x7f {
			i++
		}
		if i == 0 || i+1 >= len(s) || s[i] != ':' || s[i+1] != '"' {
			return keys, fmt.Errorf("its tag `%s` is malformed, so Go reads none of it: write key:\"value\" pairs separated by spaces, as path:\"id\" validate:\"min=1\"", tag)
		}
		name := s[:i]
		s = s[i+1:]
		i = 1
		for i < len(s) && s[i] != '"' {
			if s[i] == '\\' {
				i++
			}
			i++
		}
		if i >= len(s) {
			return keys, fmt.Errorf("its tag `%s` is malformed, so Go reads none of it: write key:\"value\" pairs separated by spaces, as path:\"id\" validate:\"min=1\"", tag)
		}
		if _, err := strconv.Unquote(s[:i+1]); err != nil {
			if strings.Contains(s[:i+1], `\`) {
				return keys, fmt.Errorf("its tag `%s` holds a backslash that Go cannot read, so Go reads none of it: in a tag's value a backslash is written twice, as pattern:\"^\\\\d+$\"", tag)
			}
			return keys, fmt.Errorf("its tag `%s` is malformed, so Go reads none of it: write key:\"value\" pairs separated by spaces, as path:\"id\" validate:\"min=1\"", tag)
		}
		if slices.Contains(keys, name) {
			return keys, fmt.Errorf("its tag `%s` has the key %s twice, and Go reads only the first: write each key once", tag, name)
		}
		keys = append(keys, name)
		s = s[i+1:]
	}
}

// nearestTagKey is the key of known one or two edits from k, or "".
func nearestTagKey(k string, known []string) string {
	best, bestD := "", 3
	for _, n := range known {
		if d := wire.EditDistance(strings.ToLower(k), n); d < bestD {
			best, bestD = n, d
		}
	}
	return best
}

// inputTag reads the tag of a field of an Input: its source, and a refusal for a key that is not
// one of inputKeys, for two sources, for a source written empty, and for a tag on a field that
// takes no tag (Body, Form, a provided value).
func inputTag(where string, f reflect.StructField) (sourceTag, error) {
	none := sourceTag{kind: secNone}
	keys, err := tagKeys(f.Tag)
	if err != nil {
		return none, refusalf("%s: %v", where, err)
	}
	reads := wire.PlaceBody
	switch {
	case slices.Contains(keys, "path"):
		reads = wire.PlacePath
	case slices.ContainsFunc(sourceKeys, func(k string) bool { return slices.Contains(keys, k) }):
		reads = wire.PlaceQuery
	}
	if bad := foreignMistakes(where, f.Type, keys, inBody, reads); len(bad) > 0 {
		return none, bad.err()
	}
	var sources, rules []string
	for _, k := range keys {
		switch {
		case slices.Contains(sourceKeys, k):
			sources = append(sources, k)
		case slices.Contains(wire.RuleTags, k):
			rules = append(rules, k)
		case k == "json":
			return none, refusalf("%s has a json tag, but json names a member of a JSON Body: a JSON body is one field named Body of a struct type, as Body struct{ Title string `json:\"title\"` }; a field of the Input that is not in the body says where it comes from with %s, as `query:\"limit\"`", where, keyList(sourceKeys))
		case k == "form":
			return none, refusalf("%s has a form tag, but form names a member of the Input's Form field: a form is one field named Form of a struct type, as Form struct{ Name string `form:\"name\"` }; a field of the Input that is not in the form says where it comes from with %s, as `query:\"limit\"`", where, keyList(sourceKeys))
		default:
			if n := nearestTagKey(k, inputKeys); n != "" {
				return none, refusalf("%s has a %s tag, which bites does not read; did you mean %s? An Input field takes %s", where, k, n, keyList(inputKeys))
			}
			return none, refusalf("%s has a %s tag, which bites does not read: an Input field takes %s", where, k, keyList(inputKeys))
		}
	}
	if f.Name == "Body" || f.Name == "Form" {
		if len(sources) > 0 {
			return none, refusalf("%s is the request body by its name, so its %s tag says nothing: drop the tag, or rename the field if it is a %s value", where, sources[0], sources[0])
		}
		if len(rules) > 0 && f.Name == "Form" {
			return none, refusalf("%s has a %s tag, but a Form is a struct of fields and has no rule of its own: write the rules on its fields", where, rules[0])
		}
		// The Body field's own rule tags are the rules of the whole body (Body []Item
		// `validate:"max=100"`), which compileInput parses.
		return none, nil
	}
	switch len(sources) {
	case 0:
		if len(rules) > 0 {
			return none, refusalf("%s has a %s tag but no source: give it a path, query, header or cookie tag, as `query:%q %s`", where, rules[0], wireGuess(f.Name), string(f.Tag))
		}
		return none, nil
	case 1:
	default:
		return none, refusalf("%s has both a %s and a %s tag, and a value comes from one place: keep one", where, sources[0], sources[1])
	}
	key := sources[0]
	v := f.Tag.Get(key)
	name, opts, _ := strings.Cut(v, ",")
	if name == "" {
		return none, refusalf("%s has %s:%q, which names nothing: write the name a client sends, as %s:%q", where, key, v, key, wireGuess(f.Name))
	}
	st := sourceTag{kind: sourceKinds[key], name: name}
	for _, o := range strings.Split(opts, ",") {
		switch {
		case opts == "":
		case o == "comma" && key == "query":
			st.comma = true
		case o == "comma" && key == "header":
			return none, refusalf("%s has %s:%q, but a header slice is always a comma list, its lines joined as RFC 9110 section 5.3 says: drop ,comma", where, key, v)
		case o == "comma":
			return none, refusalf("%s has %s:%q, but ,comma is read on a query value only: a %s holds one value", where, key, v, key)
		default:
			return none, refusalf("%s has %s:%q, whose option %q bites does not read: the one option is ,comma, on a query list (query:\"tags,comma\")", where, key, v, o)
		}
	}
	switch key {
	case "header":
		if !isToken(name) {
			return none, refusalf("%s has header:%q, which is not a header name: a header name is letters, digits and -, as X-Request-Id", where, name)
		}
	case "path":
		if strings.ContainsAny(name, "{}/ ") {
			return none, refusalf("%s has path:%q, which is not a wildcard name: write the name inside the braces of the pattern, as path:\"id\" for {id}", where, name)
		}
	default:
		if strings.ContainsAny(name, " =&;") {
			return none, refusalf("%s has %s:%q, which a client cannot send as one name: a %s name has no space, =, & or ;", where, key, name, key)
		}
	}
	return st, nil
}

// wireGuess is a wire name for a Go field name, for an example in a refusal.
func wireGuess(goName string) string { return wire.SnakeCase(goName) }

// keyList is "path, query, header or cookie".
func keyList(keys []string) string {
	if len(keys) == 1 {
		return keys[0]
	}
	return strings.Join(keys[:len(keys)-1], ", ") + " or " + keys[len(keys)-1]
}

// formMemberName reads the tags of a member of a Form: its name is the form tag's, or the naming
// policy's; its rules are read by the caller. A source tag, a key bites does not read and a form
// tag that names nothing are refused.
func (c *compiler) formMemberName(fpath string, f reflect.StructField) (string, error) {
	keys, err := tagKeys(f.Tag)
	if err != nil {
		return "", refusalf("%s: %v", fpath, err)
	}
	if bad := foreignMistakes(fpath, f.Type, keys, inBody, wire.PlaceForm); len(bad) > 0 {
		return "", bad.err()
	}
	for _, k := range keys {
		switch {
		case slices.Contains(formKeys, k), k == "db", k == "gorm":
		case slices.Contains(sourceKeys, k):
			return "", refusalf("%s has a %s tag, but a Form member takes its name from form, not %s: write form:%q, or move the field out of the Form onto the Input", fpath, k, k, f.Tag.Get(k))
		default:
			if n := nearestTagKey(k, formKeys); n != "" {
				return "", refusalf("%s has a %s tag, which bites does not read; did you mean %s? A Form member takes %s", fpath, k, n, keyList(formKeys))
			}
		}
	}
	v, ok := f.Tag.Lookup("form")
	if !ok {
		return c.a.naming(f.Name), nil
	}
	name, opts, _ := strings.Cut(v, ",")
	switch {
	case name == "-":
		return "", refusalf("%s has form:\"-\", but every member of a Form is read from the form: move a value the form does not send out of the Form struct", fpath)
	case name == "":
		return "", refusalf("%s has form:%q, which names nothing: write the name the form sends, as form:%q", fpath, v, c.a.naming(f.Name))
	case opts != "":
		return "", refusalf("%s has form:%q, whose options bites does not read: a form tag is the member's name alone", fpath, v)
	case strings.ContainsAny(name, " =&;\""):
		return "", refusalf("%s has form:%q, which a form cannot send as one name: a form name has no space, =, & or ;", fpath, name)
	}
	return name, nil
}

// refuseProviderTag refuses a tag on a field of a Provider's Header, Query or Cookie section other
// than a json tag that agrees with its name (refuseJSONRename): such a section names its fields by
// the naming policy or a WireNames method. The rule tags (validate, pattern, default, example) are
// let through, and read as an Input field's are.
func refuseProviderTag(fpath string, kind secKind, tag reflect.StructTag) error {
	keys, err := tagKeys(tag)
	if err != nil {
		return refusalf("%s: %v", fpath, err)
	}
	for _, k := range keys {
		if k == "json" || k == "db" || k == "gorm" || slices.Contains(wire.RuleTags, k) {
			continue
		}
		return refusalf("%s has a %s tag, which a Provider's %s section does not read: it names its fields by the naming policy or a WireNames method", fpath, k, secNames[kind])
	}
	return nil
}

// refuseJSONRename refuses a json tag on a text field that names it otherwise than its wire name:
// the tag is read in a JSON Body only, so the field would be read under a name its author did not
// write. A json tag that agrees with the wire name, as on a struct shared with a JSON body,
// changes nothing and is let through.
func refuseJSONRename(fpath string, kind secKind, tag reflect.StructTag, name string) error {
	v, ok := tag.Lookup("json")
	if !ok {
		return nil
	}
	jname, _, _ := strings.Cut(v, ",")
	if jname == "" || jname == name || (kind == secHeader && strings.EqualFold(jname, name)) {
		return nil
	}
	if kind == secForm || kind == secMultipart {
		return refusalf("%s has a json tag naming it %q, but its form name is %q: a json tag is read in a JSON Body only, so name a Form member with form:%q", fpath, jname, name, jname)
	}
	return refusalf("%s has a json tag naming it %q, but its wire name is %q: a json tag is read in a JSON Body only, so name it with a WireNames method", fpath, jname, name)
}

var (
	jsonUnmarshalerType = reflect.TypeFor[interface{ UnmarshalJSON([]byte) error }]()
	jsonMarshalerType   = reflect.TypeFor[interface{ MarshalJSON() ([]byte, error) }]()
)

// tagPlace is where a type whose members' tags are checked is used, which decides what a tag there
// would leave unsaid.
type tagPlace uint8

const (
	inBody        tagPlace = iota // a JSON Body
	inXMLBody                     // an XML Body
	inMessage                     // what a client sends on a WebSocket
	inAnswer                      // what the server writes as JSON: an answer, an event, a Socket's message, an ErrorStatus
	inOtherAnswer                 // what is written and not by the JSON codec's reading of its tags: an XML answer, what a RawJSON holds in an answer
	tagPlaces
)

// written reports a place whose members the server writes and never reads.
func (p tagPlace) written() bool { return p >= inAnswer }

var (
	cleanForeignTags    [tagPlaces]sync.Map // reflect.Type -> struct{}
	cleanNearRulesInput sync.Map            // reflect.Type -> struct{} (Input structs passed to refuseNearRuleNames)
	cleanNearRulesWalk  sync.Map            // reflect.Type -> struct{} (section/body/value types walked by walk)
)

// refuseForeignTagsIn walks a type used at place and refuses each member, at any depth, whose tag
// bites does not read there and that would otherwise state something in silence: a source tag (a
// Body member takes its name from json), a default (a member that may be missing is an Opt[T]), a
// key of foreignTags, or one an edit or two from a key that is read. A type that reads itself
// (writes itself, in an answer) is not walked: its fields are its own. said holds the fields whose
// refusal here is all the codec would say about their tags, so that it is not said twice.
func refuseForeignTagsIn(goPath string, t reflect.Type, place tagPlace) (bad mistakes, said map[fieldKey]bool) {
	cache := &cleanForeignTags[place]
	if _, ok := cache.Load(t); ok {
		return nil, nil
	}
	w := foreignTagWalk{seen: map[reflect.Type]bool{}, place: place, cache: cache, said: map[fieldKey]bool{}}
	if place.written() {
		w.bad.add(refuseHeaderBesideBody(goPath, t))
	}
	w.walk(goPath, t)
	if len(w.bad) > 0 {
		return w.bad, w.said
	}
	cache.Store(t, struct{}{})
	for u := range w.seen {
		cache.Store(u, struct{}{})
	}
	return nil, nil
}

// foreignTagWalk is one walk of refuseForeignTagsIn.
type foreignTagWalk struct {
	seen  map[reflect.Type]bool
	place tagPlace
	cache *sync.Map
	bad   mistakes
	said  map[fieldKey]bool
}

func (w *foreignTagWalk) walk(goPath string, t reflect.Type) {
	seen, cache := w.seen, w.cache
	if _, ok := cache.Load(t); ok {
		return
	}
	// A list or a map can be its own element (type Tree []Tree), so each is opened once.
	for !seen[t] {
		if k, elem, _, _ := wire.PresenceOf(t); k != wire.None {
			t = elem
			continue
		}
		if elem, ok := wire.RawJSONOf(t); ok { // documented as its T
			if w.place == inAnswer {
				w.verbatim(goPath, elem)
				return
			}
			t = elem
			continue
		}
		if w.ownText(t) {
			return
		}
		if k := t.Kind(); k == reflect.Pointer || k == reflect.Slice || k == reflect.Array || k == reflect.Map {
			seen[t] = true
			t = t.Elem()
			continue
		}
		break
	}
	if t.Kind() != reflect.Struct || seen[t] {
		return
	}
	if _, ok := cache.Load(t); ok {
		return
	}
	seen[t] = true
	for i := range t.NumField() {
		f := t.Field(i)
		// A blank field holds no value, and is where Huma reads the tags of the whole struct.
		if !f.IsExported() && !f.Anonymous && f.Name != "_" {
			continue
		}
		if w.place.written() && f.Name != "_" && f.Tag.Get("json") == "-" {
			continue // not written, so its tags state nothing
		}
		fpath := goPath + "." + f.Name
		if err := refuseMemberTag(fpath, f, w.place); err != nil {
			w.bad.add(keyed(err, t, f.Name))
			// In an answer the codec alone speaks of a default.
			if _, ok := f.Tag.Lookup(wire.TagDefault); !w.place.written() && (ok || slices.ContainsFunc(sourceKeys, func(k string) bool { _, ok := f.Tag.Lookup(k); return ok })) {
				w.said[fieldKey{t, f.Name}] = true
			}
		}
		w.walk(fpath, f.Type)
	}
}

// verbatim walks what a RawJSON holds in an answer: its bytes are written as they are, so what
// the JSON codec would leave out of a T says nothing of them.
func (w *foreignTagWalk) verbatim(goPath string, t reflect.Type) {
	sub := foreignTagWalk{seen: map[reflect.Type]bool{}, place: inOtherAnswer, cache: &cleanForeignTags[inOtherAnswer], said: w.said}
	sub.walk(goPath, t)
	w.bad = append(w.bad, sub.bad...)
}

// refuseHeaderBesideBody refuses an answer that is a struct with a Body field and a field tagged
// header, which Huma sends as a body and a response header and bites would write as one JSON object
// of both. A header tag on another answer is let through: an Input may be answered as it came.
func refuseHeaderBesideBody(goPath string, t reflect.Type) error {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return nil
	}
	if _, ok := t.FieldByName("Body"); !ok {
		return nil
	}
	for i := range t.NumField() {
		f := t.Field(i)
		if name, ok := f.Tag.Lookup("header"); ok && f.IsExported() {
			return keyed(refusalf("%s.%s has header:%q beside a Body, but an answer is written whole as JSON, both members in it: return bites.OK[T] with the value of Body as its Body and the header in its Header", goPath, f.Name, name), t, f.Name)
		}
	}
	return nil
}

// ownText reports whether a value of t is read (written, in an answer) by a method of its own.
func (w *foreignTagWalk) ownText(t reflect.Type) bool {
	if t.Kind() == reflect.Pointer || t.Kind() == reflect.Interface {
		return false
	}
	p := reflect.PointerTo(t)
	if w.place.written() {
		return p.Implements(jsonMarshalerType) || p.Implements(textMarshalerType)
	}
	return p.Implements(jsonUnmarshalerType) || p.Implements(textUnmarshalerType)
}

// refuseMemberTag refuses the tag of one member of a type used at place, as refuseForeignTagsIn
// says, and in a JSON answer an omitempty that would drop a value that is there.
func refuseMemberTag(fpath string, f reflect.StructField, place tagPlace) error {
	name, tag := f.Name, f.Tag // an XML Body's advice offers the Go name as its element name
	if tag == "" {
		return nil
	}
	keys, err := tagKeys(tag)
	if err != nil {
		return refusalf("%s: %v", fpath, err)
	}
	bad := foreignMistakes(fpath, f.Type, keys, place, wire.PlaceBody)
	if place == inAnswer {
		if msg := wire.OmitEmptyMistake(fpath, f, false); msg != "" {
			bad.add(refusalf("%s", msg))
		}
	}
	for _, k := range keys {
		if foreignKey(k) {
			continue
		}
		switch {
		case slices.Contains(bodyKeys, k), slices.Contains(otherReaders, k):
		case place.written() && (slices.Contains(sourceKeys, k) || k == wire.TagDefault):
			// A source says nothing of a value that is written, as on an Input echoed in its answer.
			// The codec refuses a default.
		case slices.Contains(sourceKeys, k) && place == inXMLBody:
			bad.add(refusalf("%s has a %s tag, but a member of an XML struct takes its name from xml, not %s: write xml:%q, or move the field out of the Body onto the Input", fpath, k, k, name))
		case slices.Contains(sourceKeys, k) && place == inMessage:
			bad.add(refusalf("%s has a %s tag, but a member of a message takes its name from json, not %s: write json:%q, or move the field onto the Input, which is read from the handshake", fpath, k, k, tag.Get(k)))
		case slices.Contains(sourceKeys, k):
			bad.add(refusalf("%s has a %s tag, but a Body member takes its name from json, not %s: write json:%q, or move the field out of the Body onto the Input", fpath, k, k, tag.Get(k)))
		case k == wire.TagDefault && slices.ContainsFunc(keys, func(k string) bool { return slices.Contains(sourceKeys, k) }):
			// Moved onto the Input, as its source tag's refusal says, the field may have its default.
		case k == wire.TagDefault:
			bad.add(refusalf("%s has a default tag, but a JSON Body has no defaults: a member that may be missing is an Opt[T], read with Or in the handler", fpath))
		default:
			if n := nearestTagKey(k, bodyKeys); n != "" {
				what := "A Body member"
				switch place {
				case inMessage:
					what = "A member of a message"
				case inAnswer, inOtherAnswer:
					what = "A member of an answer"
				}
				bad.add(refusalf("%s has a %s tag, which bites does not read; did you mean %s? %s takes %s", fpath, k, n, what, keyList(bodyKeys)))
			}
		}
	}
	return bad.err()
}

// A rule is a method of a fixed name that Registration reads on a type an Input reaches (ADR 0021,
// ADR 0041, ADR 0042): a misspelled one would be ignored in silence. So a method one edit from a
// rule's name (Validat, Descriptons) with the rule's shape is refused, saying which rule it is
// near.

// ruleShape is the shape of a rule method's results; every rule takes no argument.
type ruleShape uint8

const (
	shapeString ruleShape = iota // Discriminator
	shapeError                   // Validate
	shapeList                    // DeprecatedFields
	shapeMap                     // Descriptions
	shapeStruct                  // JSONSchema
)

// ruleMethods is every rule method a type an Input reaches may declare, with its shape.
var ruleMethods = map[string]ruleShape{
	"Discriminator":    shapeString,
	"Validate":         shapeError,
	"DeprecatedFields": shapeList,
	"Descriptions":     shapeMap,
	"JSONSchema":       shapeStruct,
}

// ruleNames is ruleMethods' names in order, so a method near two rules is told the first.
var ruleNames = slices.Sorted(func(yield func(string) bool) {
	for n := range ruleMethods {
		if !yield(n) {
			return
		}
	}
})

// fits reports whether a method of type mt (receiver first) has the shape s.
func (s ruleShape) fits(mt reflect.Type) bool {
	if mt.NumIn() != 1 || mt.NumOut() != 1 {
		return false
	}
	out := mt.Out(0)
	switch s {
	case shapeString:
		return out.Kind() == reflect.String
	case shapeError:
		return out == reflect.TypeFor[error]()
	case shapeList:
		return out.Kind() == reflect.Slice
	case shapeMap:
		return out.Kind() == reflect.Map
	case shapeStruct:
		return out.Kind() == reflect.Struct
	}
	return false
}

// nearRule is the rule whose name name is one edit from, a swap of two neighbours counting as
// one, when the method's type mt has that rule's shape. A rule's own name is no near name.
func nearRule(name string, mt reflect.Type) (string, bool) {
	if _, ok := ruleMethods[name]; ok {
		return "", false
	}
	for _, r := range ruleNames {
		if d := len(name) - len(r); d < -1 || d > 1 {
			continue
		}
		if wire.EditDistance(name, r) == 1 && ruleMethods[r].fits(mt) {
			return r, true
		}
	}
	return "", false
}

// refuseNearRuleNames refuses a method one edit from a rule's name, with the rule's shape, on the
// Input t or on any type its sections reach: their fields, list elements, map keys and values, and
// what an Opt, a Null or a RawJSON holds. The core's own types are not read, since their methods
// are known; what they hold is.
func refuseNearRuleNames(t reflect.Type, label string) error {
	if _, ok := cleanNearRulesInput.Load(t); ok {
		return nil
	}
	seen := map[reflect.Type]bool{}
	walked := map[reflect.Type]bool{}
	var bad mistakes
	var walk func(t reflect.Type, goPath string)
	walk = func(t reflect.Type, goPath string) {
		if seen[t] {
			return
		}
		if _, ok := cleanNearRulesWalk.Load(t); ok {
			return
		}
		seen[t] = true
		walked[t] = true
		own := t.PkgPath() == wire.PublicPath || strings.HasPrefix(t.PkgPath(), wire.PublicPath+"/internal/")
		if t.Name() != "" && !own {
			bad.add(nearRuleOf(t, goPath))
		}
		if k, elem, _, _ := wire.PresenceOf(t); k != wire.None {
			walk(elem, goPath)
			return
		}
		if elem, ok := wire.RawJSONOf(t); ok {
			walk(elem, goPath)
			return
		}
		switch t.Kind() {
		case reflect.Pointer, reflect.Slice, reflect.Array:
			walk(t.Elem(), goPath)
		case reflect.Map:
			walk(t.Key(), goPath)
			walk(t.Elem(), goPath)
		case reflect.Struct:
			for i := range t.NumField() {
				f := t.Field(i)
				if !f.IsExported() && !own {
					continue
				}
				if own && strings.HasPrefix(f.Type.PkgPath(), wire.PublicPath+"/internal/") {
					continue
				}
				path := goPath + "." + f.Name
				if f.Anonymous || own {
					path = goPath
				}
				walk(f.Type, path)
			}
		}
	}
	bad.add(nearRuleOf(t, label))
	seen[t] = true
	var fields func(t reflect.Type, goPath string)
	fields = func(t reflect.Type, goPath string) {
		for i := range t.NumField() {
			f := t.Field(i)
			path := goPath + "." + f.Name
			if f.Anonymous && f.Type.Kind() == reflect.Struct && holdsSources(f.Type) {
				bad.add(nearRuleOf(f.Type, path))
				seen[f.Type] = true
				fields(f.Type, path)
				continue
			}
			if !f.IsExported() {
				continue
			}
			read := f.Name == "Body" || f.Name == "Form"
			for _, k := range sourceKeys {
				if _, ok := f.Tag.Lookup(k); ok {
					read = true
				}
			}
			if !read {
				continue
			}
			walk(f.Type, path)
		}
	}
	fields(t, label)
	if len(bad) > 0 {
		return bad.err()
	}
	cleanNearRulesInput.Store(t, struct{}{})
	for u := range walked {
		cleanNearRulesWalk.Store(u, struct{}{})
	}
	return nil
}

// nearRuleOf refuses the first method of t, in name order, that nearRule finds.
func nearRuleOf(t reflect.Type, goPath string) error {
	pt := reflect.PointerTo(t)
	for i := range pt.NumMethod() {
		m := pt.Method(i)
		if r, ok := nearRule(m.Name, m.Type); ok {
			return refusalf("%s: %s has a method %s, one edit from the rule %s, which Registration reads and would not find; did you mean %s? Rename it %s if it states the rule, or give it a name that is not one edit from a rule's if it means something else", goPath, typeLabel(t), m.Name, r, r, r)
		}
	}
	return nil
}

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
	var opened []reflect.Type
	for {
		for {
			k, elem, _, _ := wire.PresenceOf(t)
			if k == wire.None {
				break
			}
			t = elem
		}
		if slices.Contains(opened, t) {
			return // a list or a map that is its own element (type Tree []Tree): noted once
		}
		if comparedType(t) {
			if _, ok := s.byType[t]; !ok {
				s.order = append(s.order, t)
			}
			s.byType[t] = append(s.byType[t], ruleSite{route: s.route, where: s.where, goPath: goPath, loc: loc, rules: ruleText(r)})
		}
		if k := t.Kind(); k != reflect.Slice && k != reflect.Array && k != reflect.Map || t == bytesType || implementsText(t) {
			return
		}
		if r != nil {
			r = r.Elem
		}
		opened = append(opened, t)
		t, goPath, loc = t.Elem(), goPath+"[]", loc+"[]"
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
	label := inputLabel(inT)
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
		if t != bytesType && !implementsText(t) && !s.seen[t] {
			s.seen[t] = true
			s.jsonStruct(t.Elem(), goPath+"[]", loc+"[]")
		}
		return
	case reflect.Struct:
	default:
		return
	}
	if s.seen[t] {
		return
	}
	sh, err := jsoncodec.Describe(t, jsoncodec.Options{Names: s.naming, AllowUnknown: true}, jsoncodec.Decoding)
	if err != nil {
		return
	}
	switch sh.Kind {
	case jsoncodec.KindStruct:
		s.seen[t] = true
		for _, f := range sh.Fields {
			r := f.Rules
			fieldName := f.GoPath[strings.LastIndexByte(f.GoPath, '.')+1:]
			s.json(f.Type, &r, goPath+"."+fieldName, loc+"."+f.Name)
		}
	case jsoncodec.KindUnion:
		s.seen[t] = true
		for _, f := range sh.Fields {
			r := f.Rules
			fieldName := f.GoPath[strings.LastIndexByte(f.GoPath, '.')+1:]
			s.json(f.Type, &r, goPath+"."+fieldName, loc)
		}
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
