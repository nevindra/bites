package bites

import (
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/nevindra/bites/internal/wire"
)

// The tags of an Input (decisions D1, D2). A field says where its value comes from with one source
// tag, path, query, header or cookie, whose value is the name a client sends; the rule tags of
// wire.RuleTags (validate, pattern, default, example) say what it must hold. A member of a Form is
// named by a form tag, a member of a JSON Body by a json tag. Every tag key on an Input field is
// read or refused: a key bites does not read would state a place or a rule that nothing keeps, so
// a request that breaks it would be accepted without a word (the silent wire: tag of the sweep's
// S4). Inside a Body, keys that change nothing a request may carry (db, gorm, xml, yaml) are left
// alone, because a shared type may carry them for another reader.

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

// otherReaders are tag keys other libraries read (and doc and description, which describe a
// field to them) that a shared type may carry in a Body, let through there and never
// taken for a misspelling of a key bites reads.
var otherReaders = []string{"bson", "yaml", "xml", "toml", "db", "gorm", "form", "mapstructure", "msgpack", "protobuf", "sql", "csv", "env", "doc", "description"}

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
}

var foreignTags = []foreignTag{
	{[]string{"binding"}, `bites reads rules from a validate tag, in the same words: validate:"min=1,max=200"`},
	{[]string{"uri", "param", "params"}, `a path value is a field tagged path:"id"`},
	{[]string{"reqHeader"}, `a header is a field tagged header:"X-Token"`},
	{[]string{"minLength", "maxLength"}, `a length is validate:"min=1,max=200"`},
	{[]string{"minimum", "maximum"}, `a bound is validate:"min=1,max=100"`},
	{[]string{"exclusiveMinimum", "exclusiveMaximum"}, `an exclusive bound of a float is validate:"gt=0,lt=1" (an integer's is min or max with the next integer)`},
	{[]string{"multipleOf"}, `a step is validate:"multipleof=0.01"`},
	{[]string{"minItems", "maxItems"}, `a list's count is validate:"min=1,max=10"`},
	{[]string{"uniqueItems"}, `a list that holds no value twice is validate:"unique"`},
	{[]string{"minProperties", "maxProperties"}, `a map's count is validate:"min=1,max=10"`},
	{[]string{"format"}, `a checked format is validate:"email" (or url, uri, uuid, hostname, ipv4, ipv6, ip)`},
	{[]string{"enum"}, `the values a field may hold are validate:"oneof=draft published"`},
	{[]string{"required"}, "a plain field is required and an Opt[T] may be absent"},
	{[]string{"doc", "description"}, "a field's description is its doc comment, read by bites-doc"},
}

// foreignKey is the sentence for a key of foreignTags, or "".
func foreignKey(k string) string {
	for _, g := range foreignTags {
		if slices.Contains(g.keys, k) {
			return g.instead
		}
	}
	return ""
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
		case foreignKey(k) != "":
			return none, refusalf("%s has a %s tag, which bites does not read: %s", where, k, foreignKey(k))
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
	for _, k := range keys {
		switch {
		case slices.Contains(formKeys, k), k == "db", k == "gorm":
		case slices.Contains(sourceKeys, k):
			return "", refusalf("%s has a %s tag, but a Form member takes its name from form, not %s: write form:%q, or move the field out of the Form onto the Input", fpath, k, k, f.Tag.Get(k))
		case foreignKey(k) != "":
			return "", refusalf("%s has a %s tag, which bites does not read: %s", fpath, k, foreignKey(k))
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

var jsonUnmarshalerType = reflect.TypeFor[interface{ UnmarshalJSON([]byte) error }]()

// refuseForeignTagsIn walks a JSON Body's type and refuses the first member, at any depth, whose
// tag a JSON Body does not read and that would otherwise state something in silence: a source tag
// (a Body member takes its name from json), a default (a member that may be missing is an
// Opt[T]), a key of foreignTags, or one an edit or two from a key the Body reads. A type that
// decodes itself is not walked: its fields are its own.
func (c *compiler) refuseForeignTagsIn(goPath string, t reflect.Type, seen map[reflect.Type]bool, xmlBody bool) error {
	for {
		if k, elem, _, _ := wire.PresenceOf(t); k != wire.None {
			t = elem
			continue
		}
		if k := t.Kind(); k == reflect.Pointer || k == reflect.Slice || k == reflect.Array || k == reflect.Map {
			t = t.Elem()
			continue
		}
		break
	}
	if t.Kind() != reflect.Struct || seen[t] || implementsText(t) || reflect.PointerTo(t).Implements(jsonUnmarshalerType) {
		return nil
	}
	seen[t] = true
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() && !f.Anonymous {
			continue
		}
		fpath := goPath + "." + f.Name
		if err := refuseBodyTag(fpath, f.Name, f.Tag, xmlBody); err != nil {
			return err
		}
		if err := c.refuseForeignTagsIn(fpath, f.Type, seen, xmlBody); err != nil {
			return err
		}
	}
	return nil
}

// refuseBodyTag refuses the tag of one member of a JSON Body, or of an XML Body when xmlBody is
// set, as refuseForeignTagsIn says. name is the Go name of the member, which an XML Body's advice
// offers as its element name.
func refuseBodyTag(fpath, name string, tag reflect.StructTag, xmlBody bool) error {
	if tag == "" {
		return nil
	}
	keys, err := tagKeys(tag)
	if err != nil {
		return refusalf("%s: %v", fpath, err)
	}
	for _, k := range keys {
		switch {
		case slices.Contains(bodyKeys, k), slices.Contains(otherReaders, k):
		case slices.Contains(sourceKeys, k) && xmlBody:
			return refusalf("%s has a %s tag, but a member of an XML struct takes its name from xml, not %s: write xml:%q, or move the field out of the Body onto the Input", fpath, k, k, name)
		case slices.Contains(sourceKeys, k):
			return refusalf("%s has a %s tag, but a Body member takes its name from json, not %s: write json:%q, or move the field out of the Body onto the Input", fpath, k, k, tag.Get(k))
		case k == wire.TagDefault:
			return refusalf("%s has a default tag, but a JSON Body has no defaults: a member that may be missing is an Opt[T], read with Or in the handler", fpath)
		case foreignKey(k) != "":
			return refusalf("%s has a %s tag, which bites does not read: %s", fpath, k, foreignKey(k))
		default:
			if n := nearestTagKey(k, bodyKeys); n != "" && !slices.Contains(otherReaders, k) {
				return refusalf("%s has a %s tag, which bites does not read; did you mean %s? A Body member takes %s", fpath, k, n, keyList(bodyKeys))
			}
		}
	}
	return nil
}
