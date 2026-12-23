package wire

import (
	"fmt"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unsafe"

	"github.com/nevindra/bites/internal/sniff"
)

// The rule tags of one field (decisions D1, API.md section 1, ADR 0021): what a field must hold is
// written on the field, in go-playground/validator's words, and read once at Registration into a
// FieldRules. The decoders check the Constraint, Items, Members and enum it holds, so a 400 reads
// as it read when a type carried the same rule in a method.
//
//	Title  string            `json:"title" validate:"min=1,max=200"`
//	Status string            `json:"status" validate:"oneof=draft published"`
//	Tags   []string          `json:"tags" validate:"max=10,unique,dive,min=1,max=32"`
//	Slug   string            `json:"slug" pattern:"^[a-z0-9-]+$"`
//	Limit  int               `query:"limit" default:"50" validate:"min=1,max=200"`
//	Email  string            `json:"email" validate:"email" example:"ada@example.com"`
//
// The callers: the root's compile.go calls ParseFieldRules for every path, query, header and
// cookie field of an Input and every member of a Form, gives the result to CompileTextRules for
// the field's decoder and decodes Default with it; internal/jsoncodec calls it for every member of
// a JSON Body and gives a constrained member its own decoding node; internal/openapi states the
// rules in the API document; modules/config reads default and validate as an Input's query field
// does.
//
// A refusal travels as the error of ParseFieldRules or CompileTextRules. Its text names the tag
// and what to change, never the field or the route: the caller prefixes both
// ("GET /notes: ListNotes.Limit: validate:\"mx=3\": ..."), so one message format holds for every
// place a field can sit.

// The keys of the rule tags. A field's source tags (path, query, header, cookie) and a member's
// name tags (json, form) are the caller's; these four are parsed by ParseFieldRules.
const (
	TagValidate = "validate"
	TagPattern  = "pattern"
	TagDefault  = "default"
	TagExample  = "example"
)

// RuleTags lists the tag keys ParseFieldRules reads, in the order a refusal that lists them
// names them. The refusal of an unknown tag key suggests the nearest of these and the source
// tags.
var RuleTags = []string{TagValidate, TagPattern, TagDefault, TagExample}

// RuleWords lists every word a validate tag may hold, in the order a refusal lists them.
var RuleWords = []string{
	"min", "max", "len", "gt", "lt", "multipleof", "oneof", "unique", "dive", "readonly",
	"email", "url", "uri", "uuid", "hostname", "ipv4", "ipv6", "ip", "date", "datetime",
	"accept", "maxsize", "width", "height",
}

// formatWords maps a format word of a validate tag to the name of its FormatRule.
var formatWords = map[string]string{
	"email": "email", "url": "url", "uri": "uri", "uuid": "uuid", "hostname": "hostname",
	"ipv4": "ipv4", "ipv6": "ipv6", "ip": "ip", "date": "date", "datetime": "date-time",
}

// FieldPlace is where a field sits, which decides the rules it may carry: a default is refused on
// a path field and in a Body, readonly is a Body member's only, the file rules are a FormFile's
// only.
type FieldPlace uint8

const (
	// PlaceNone is the zero FieldPlace, never passed: a caller always knows where its field sits.
	PlaceNone FieldPlace = iota
	// PlacePath is an Input field with a path tag. It is always present, so a default is refused.
	PlacePath
	// PlaceQuery is an Input field with a query tag.
	PlaceQuery
	// PlaceHeader is an Input field with a header tag.
	PlaceHeader
	// PlaceCookie is an Input field with a cookie tag.
	PlaceCookie
	// PlaceBody is a member of a JSON Body, at any depth, and of a WebSocket message, which decodes
	// as a Body does. readonly is allowed; a default is refused.
	PlaceBody
	// PlaceForm is a member of a Form that is not a file.
	PlaceForm
	// PlaceFile is a FormFile member of a Form, or a list of them: only accept, maxsize, width,
	// height and, on a list, the count rules apply, and maxsize is required. The caller knows the
	// FormFile type, which this package cannot name.
	PlaceFile
	// PlaceConfig is a field of a configuration struct read by modules/config (wave 3F), which
	// reads default and validate as an Input's query field does.
	PlaceConfig
)

var placeNames = [...]string{"a field", "a path field", "a query field", "a header field", "a cookie field", "a Body member", "a Form member", "a file", "a configuration field"}

// FieldRules is what the rule tags of one field say, parsed once at Registration and never read
// per request: the decoders check the Constraint, Items, Members and enum it holds. The zero
// FieldRules is a field with no rule: nothing is checked beyond its type, it has no default and
// no example.
type FieldRules struct {
	// Con is the check of a scalar value: a string's length in characters (min, max, len), its
	// pattern (Con.Pat) and its checked format (Con.Fmt: email, url, uri, uuid, hostname, ipv4,
	// ipv6, ip, date, datetime); a number's bounds (min, max, and gt and lt on a float) and its step
	// (multipleof). Con.Kind is ConNone when the field states none of these. On a slice or a map,
	// min, max and len count the elements and are held in Items or Members, so Con is ConNone
	// there; the rules of each element are in Elem.
	Con Constraint

	// Items is the rule of a slice's number of elements (min, max, len) and of its elements being
	// distinct (unique). Nil when the field is not a slice or states neither.
	Items *Items

	// Members is the rule of a map's number of members (min, max, len). Nil when the field is not
	// a map or states none.
	Members *Members

	// Enum is the list of oneof, in the order written: the only values a string or an integer
	// field may hold. Each is the text a client sends (an integer's is decimal, checked when
	// parsed). Nil without oneof.
	Enum []string

	// Elem holds the rules written after dive, which apply to each element of a slice or each
	// value of a map; its own Elem holds those after a second dive. A pattern tag on a list or a
	// map of strings is held here too, since it can only be about the elements. Nil without dive.
	Elem *FieldRules

	// ReadOnly is the readonly rule: a Body member only the server sends, so a request that holds
	// it is a 400 naming it, and the API document marks it readOnly. In a tagged union it marks a
	// variant only the server sends (ADR 0083). False everywhere but PlaceBody.
	ReadOnly bool

	// File holds the rules of a FormFile (accept, maxsize, width, height). Nil everywhere but
	// PlaceFile, and never nil there, since maxsize is required.
	File *FileRules

	// Default is the text of the default tag, decoded by the field's own decoder at Registration
	// (the caller's job) and used when the field is absent. HasDefault tells default:"" from no
	// tag. A field with a default is not required.
	Default    string
	HasDefault bool

	// Example is the text of the example tag, for the API document: decoded by the field's own
	// decoder (a text field) or as the member's JSON (a Body member: the text itself for a member
	// written as a JSON string, JSON text for any other) at Registration, so an example its own
	// rules refuse is refused. HasExample tells example:"" from no tag.
	Example    string
	HasExample bool
}

// IsZero reports whether r states no rule that a decoder checks, no default and no example.
func (r *FieldRules) IsZero() bool {
	return r == nil || r.Con.Kind == ConNone && r.Items == nil && r.Members == nil && r.Enum == nil &&
		r.Elem == nil && !r.ReadOnly && r.File == nil && !r.HasDefault && !r.HasExample
}

// Checks reports whether r states something a decoder checks: a constraint, a count, an enum,
// readonly, or a rule of the elements.
func (r *FieldRules) Checks() bool {
	return r != nil && (r.Con.Kind != ConNone || r.Items != nil || r.Members != nil || r.Enum != nil ||
		r.ReadOnly || r.Elem.Checks())
}

// FileRules is the rules of a FormFile field. The route's MaxBody is derived from MaxSize and the
// sizes of the Form's other fields (ADR 0044).
type FileRules struct {
	// Accept is the media types the sniffed content may have, as written ("image/png", or
	// "image/*" for every image type the sniffer knows); each is one the sniffer recognises, which
	// ParseFieldRules checks. Nil accepts any content.
	Accept []string
	// MaxSize is the largest file in bytes, from maxsize ("5MiB"); always above zero.
	MaxSize int64
	// Width and Height are an image's pixel bounds (width=64-4096); the zero PixelRange states
	// none. Either one requires an Accept of image types the standard library can measure (PNG,
	// JPEG, GIF).
	Width, Height PixelRange
}

// PixelRange is an inclusive range of pixels, Min at least 1 and Max at least Min. The zero
// PixelRange is no bound.
type PixelRange struct{ Min, Max int }

// ParseFieldRules parses the rule tags of f, a field that sits at place, into its FieldRules:
// once, at Registration. A field with none of RuleTags has the zero FieldRules and no error.
// The rules are checked against f.Type (an Opt[T]'s and a Null[T]'s rules apply to T): a rule
// unfit for the type, an unknown word, a malformed argument or a default the place does not
// allow is the error, whose text names the tag and what to change.
func ParseFieldRules(f reflect.StructField, place FieldPlace) (FieldRules, error) {
	if !slices.ContainsFunc([]string{TagValidate, TagPattern, TagDefault, TagExample}, func(k string) bool { _, ok := f.Tag.Lookup(k); return ok }) {
		return FieldRules{}, nil
	}
	t, opt := ruleTarget(f.Type)
	r, err := parseFieldRules(f, t, opt, place)
	if err != nil {
		return FieldRules{}, onPointer(f, t, opt, place, err)
	}
	return r, nil
}

// parseFieldRules reads the rule tags of f against t, the type they are about.
func parseFieldRules(f reflect.StructField, t reflect.Type, opt bool, place FieldPlace) (FieldRules, error) {
	vtag, hasV := f.Tag.Lookup(TagValidate)
	ptag, hasP := f.Tag.Lookup(TagPattern)
	dtag, hasD := f.Tag.Lookup(TagDefault)
	etag, hasE := f.Tag.Lookup(TagExample)
	var levels []*level
	if hasV {
		var err error
		if levels, err = parseValidate(vtag, t, place); err != nil {
			return FieldRules{}, err
		}
	} else {
		levels = []*level{{t: t, cls: classify(t)}}
	}
	if hasP {
		var err error
		if levels, err = attachPattern(levels, ptag, place); err != nil {
			return FieldRules{}, err
		}
	}
	if place == PlaceFile && levels[0].file == nil {
		return FieldRules{}, fmt.Errorf("a file states the largest size it may have: write validate:%q (and accept=image/png image/jpeg for the media types it may be)", "maxsize=5MiB")
	}
	r, err := build(levels, 0)
	if err != nil {
		return FieldRules{}, err
	}
	if hasD {
		if err := checkDefault(dtag, t, opt, place); err != nil {
			return FieldRules{}, err
		}
		r.Default, r.HasDefault = dtag, true
	}
	if hasE {
		if place == PlaceFile {
			return FieldRules{}, fmt.Errorf("example:%q: a file has no example in the API document: remove the tag", etag)
		}
		r.Example, r.HasExample = etag, true
	}
	return *r, nil
}

// ruleTarget is the type a field's rules are about: the T of an Opt[T], a Null[T] or an
// Opt[Null[T]], and the field's own type otherwise. opt reports an Opt.
func ruleTarget(t reflect.Type) (reflect.Type, bool) {
	opt := false
	for {
		k, elem, _, _ := PresenceOf(t)
		if k == None {
			return t, opt
		}
		if k == Optional {
			opt = true
		}
		t = elem
	}
}

// ruleClass is what kind of value a rule is checked against.
type ruleClass uint8

const (
	classOther ruleClass = iota
	classString
	classInt
	classUint
	classFloat
	classBool
	classList
	classArray
	classMap
	classStruct
	classSelf // a type that decodes itself: a TextUnmarshaler, a JSON Unmarshaler, a UUID, a time
	classEnum // a framework type whose Values method lists its values (pg.Sort)
)

var jsonUnmarshalerIface = reflect.TypeFor[interface{ UnmarshalJSON([]byte) error }]()

func decodesItself(t reflect.Type) bool {
	if t.Kind() == reflect.Pointer || t.Kind() == reflect.Interface {
		return false
	}
	p := reflect.PointerTo(t)
	return p.Implements(textUnmarshalerType) || p.Implements(jsonUnmarshalerIface)
}

func classify(t reflect.Type) ruleClass {
	switch Canonical(t) {
	case timeType, uuidType, dateType, ulidType:
		return classSelf
	}
	if decodesItself(t) {
		return classSelf
	}
	switch k := t.Kind(); {
	case k == reflect.String:
		if _, ok := frameworkValues(t); ok {
			return classEnum
		}
		return classString
	case k >= reflect.Int && k <= reflect.Int64:
		return classInt
	case k >= reflect.Uint && k <= reflect.Uintptr:
		return classUint
	case k == reflect.Float32 || k == reflect.Float64:
		return classFloat
	case k == reflect.Bool:
		return classBool
	case k == reflect.Slice:
		if t.Elem().Kind() == reflect.Uint8 {
			return classSelf // []byte is base64 text in JSON and the whole body elsewhere
		}
		return classList
	case k == reflect.Array:
		return classArray
	case k == reflect.Map:
		return classMap
	case k == reflect.Struct:
		return classStruct
	}
	return classOther
}

// describeClass is "a string", "an int64", "a list of string": what a refusal says the type is.
func describeClass(t reflect.Type, c ruleClass) string {
	name := PublicName(t)
	switch c {
	case classSelf:
		switch Canonical(t) {
		case timeType:
			return name + ", a time"
		case uuidType:
			return name + ", a UUID"
		case dateType:
			return name + ", a date"
		case ulidType:
			return name + ", a ULID"
		}
		if t.Kind() == reflect.Slice {
			return name + ", bytes"
		}
		return name + ", a type that decodes itself (UnmarshalText or UnmarshalJSON)"
	case classEnum:
		return name + ", whose own Values method lists its values"
	case classList:
		return name + ", a list"
	case classArray:
		return name + ", an array of a fixed length"
	case classMap:
		return name + ", a map"
	case classStruct:
		return name + ", a struct"
	case classBool:
		return name + ", a bool"
	case classUint:
		return name + ", an unsigned integer"
	case classInt:
		return name + ", an integer"
	case classFloat:
		return name + ", a float"
	case classString:
		return name + ", a string"
	}
	return name
}

// level is the rules of one level of a field: the field itself, or its elements after a dive.
type level struct {
	t   reflect.Type
	cls ruleClass

	hasLen       bool // a string's length, a list's or a map's count
	lenLo, lenHi int  // lenHi is math.MaxInt for no upper bound
	lenWords     string
	fr           *FormatRule
	pat          *Pattern
	enum         []string
	num          *Constraint // a number's constraint
	unique       bool
	readOnly     bool
	file         *FileRules
}

type word struct {
	name, arg string
	hasArg    bool
}

// refusedWords answers a word of go-playground/validator that bites leaves out on purpose.
var refusedWords = map[string]string{
	"gte":        "bites bounds are inclusive and have one word each: write min=%[1]s",
	"lte":        "bites bounds are inclusive and have one word each: write max=%[1]s",
	"required":   "a plain field must be present and an Opt[T] may be absent, so drop required, and write min=1 to refuse an empty string or list",
	"omitempty":  "a plain field is required, an Opt[T] may be absent: drop omitempty and make the field an Opt[T] if it may be left out",
	"eq":         "a value that must be one of a list is oneof: write oneof=%[1]s",
	"ne":         "a value that must not be one of a list is checked in the Input's Validate",
	"alpha":      "a string of a given alphabet is a pattern: write pattern:\"^[a-zA-Z]+$\"",
	"alphanum":   "a string of a given alphabet is a pattern: write pattern:\"^[a-zA-Z0-9]+$\"",
	"numeric":    "a string of digits is a pattern (pattern:\"^[0-9]+$\"), or make the field an int",
	"lowercase":  "a string of a given case is a pattern: write pattern:\"^[^A-Z]*$\"",
	"uppercase":  "a string of a given case is a pattern: write pattern:\"^[^a-z]*$\"",
	"contains":   "a string that holds a text is a pattern: write pattern with the text escaped",
	"startswith": "a string that starts with a text is a pattern: write pattern:\"^text\"",
	"endswith":   "a string that ends with a text is a pattern: write pattern:\"text$\"",
	"http_url":   "an absolute URL is url",
	"uuid4":      "a UUID of any version is uuid; make the field a uuid.UUID to have it parsed",
	"keys":       "the keys of a map are its key type's to check: give the map a key type that decodes itself, or check the keys in the Input's Validate",
	"isdefault":  "a field that must be absent is not a field: remove it",
	"length":     "a string's length and a list's count are min and max, or len for an exact one",
	"minlength":  "a string's least length is min",
	"maxlength":  "a string's greatest length is max",
	"minimum":    "a number's least value is min",
	"maximum":    "a number's greatest value is max",
	"enum":       "the values a field may hold are oneof: write oneof=%[1]s",
	"format":     "a checked format is its own word: email, url, uri, uuid, hostname, ipv4, ipv6, ip, date or datetime",
	"pattern":    "a pattern is its own tag: write pattern:\"^...$\" beside validate",
	"regexp":     "a pattern is its own tag: write pattern:\"^...$\" beside validate",
}

// parseValidate splits a validate tag at its dives and parses each level against the type it
// is about.
func parseValidate(tag string, t reflect.Type, place FieldPlace) ([]*level, error) {
	fail := func(format string, args ...any) ([]*level, error) {
		return nil, fmt.Errorf("validate:%q: "+format, append([]any{tag}, args...)...)
	}
	if strings.TrimSpace(tag) == "" {
		return fail("an empty tag states no rule: remove it")
	}
	var groups [][]word
	cur := []word{}
	for raw := range strings.SplitSeq(tag, ",") {
		tok := strings.TrimSpace(raw)
		if tok == "" {
			return fail("an empty rule between two commas: remove the extra comma")
		}
		name, arg, hasArg := strings.Cut(tok, "=")
		name = strings.TrimSpace(name)
		if name == "dive" {
			if hasArg {
				return fail("dive takes no argument: write dive, and the rules of each element after it")
			}
			groups = append(groups, cur)
			cur = []word{}
			continue
		}
		cur = append(cur, word{name: name, arg: strings.TrimSpace(arg), hasArg: hasArg})
	}
	groups = append(groups, cur)
	levels := make([]*level, len(groups))
	lt := t
	for i, g := range groups {
		if i > 0 {
			prev := levels[i-1]
			switch prev.cls {
			case classList, classArray:
				lt = prev.t.Elem()
			case classMap:
				lt = prev.t.Elem()
			default:
				_, err := fail("dive applies the rules after it to each element of a list or each value of a map, and %s is neither", describeClass(prev.t, prev.cls))
				return nil, unfitError{err}
			}
			if len(g) == 0 {
				return fail("dive is followed by no rule: write the rules of each element after it, or drop dive")
			}
			if place == PlaceFile {
				return fail("a list of files takes no dive: its file rules (accept, maxsize, width, height) already apply to each file")
			}
		}
		lv := &level{t: lt, cls: classify(lt)}
		if err := parseLevel(tag, lv, g, place, i); err != nil {
			return nil, err
		}
		levels[i] = lv
	}
	return levels, nil
}

// parseLevel reads the words of one level into lv, refusing a word that is unknown, repeated,
// malformed or unfit for lv.t.
func parseLevel(tag string, lv *level, ws []word, place FieldPlace, depth int) error {
	fail := func(format string, args ...any) error {
		return fmt.Errorf("validate:%q: "+format, append([]any{tag}, args...)...)
	}
	seen := map[string]word{}
	// list is the last word whose argument is a space-separated list, to say so when a comma cut it.
	var list word
	for _, w := range ws {
		if why, ok := refusedWords[w.name]; ok {
			arg := w.arg
			if arg == "" {
				arg = "N"
			}
			if strings.Contains(why, "%[1]s") {
				why = fmt.Sprintf(why, arg)
			}
			return fail("%s is not a rule bites reads: %s", w.name, why)
		}
		if !slices.Contains(RuleWords, w.name) {
			if strings.HasPrefix(w.name, "required_") || strings.HasPrefix(w.name, "excluded_") || strings.HasSuffix(w.name, "field") {
				return fail("%s is a rule across fields, which a tag does not state: check it in the Input's Validate", w.name)
			}
			if list.name != "" && !w.hasArg {
				return fail("%s is not a rule: the values of %s are separated by spaces, not commas: write %s=%s %s", w.name, list.name, list.name, list.arg, w.name)
			}
			if near := nearestWord(w.name, RuleWords); near != "" {
				return fail("%s is not a rule: did you mean %s? (the rules: %s)", w.name, near, strings.Join(RuleWords, ", "))
			}
			return fail("%s is not a rule (the rules: %s)", w.name, strings.Join(RuleWords, ", "))
		}
		if _, dup := seen[w.name]; dup {
			return fail("%s is written twice: state each rule once", w.name)
		}
		seen[w.name] = w
		list = word{}
		if w.name == "oneof" || w.name == "accept" {
			list = w
		}
		switch w.name {
		case "min", "max", "len", "gt", "lt", "multipleof", "oneof", "accept", "maxsize", "width", "height":
			if !w.hasArg || w.arg == "" {
				return fail("%s takes an argument: write %s=%s", w.name, w.name, exampleArg(w.name))
			}
		default:
			if w.hasArg {
				return fail("%s takes no argument: write %s alone", w.name, w.name)
			}
		}
	}
	has := func(n string) bool { _, ok := seen[n]; return ok }
	what := describeClass(lv.t, lv.cls)

	if _, ok := seen["readonly"]; ok {
		if place != PlaceBody {
			return fail("readonly marks a Body member only the server sends, and %s is always read from the request: drop readonly", placeNames[place])
		}
		if depth > 0 {
			return fail("readonly is about the member, not each of its elements: write it before dive")
		}
		lv.readOnly = true
	}
	fileWords := []string{"accept", "maxsize", "width", "height"}
	if place == PlaceFile {
		return parseFileLevel(fail, lv, seen)
	}
	for _, n := range fileWords {
		if has(n) {
			return fail("%s is a rule of a file, and %s is %s: a file is a FormFile in a Form", n, placeNames[place], what)
		}
	}
	var formatWord string
	for _, w := range ws {
		if _, ok := formatWords[w.name]; ok {
			if formatWord != "" {
				return fail("%s and %s are two formats, and a value has one: keep one", formatWord, w.name)
			}
			formatWord = w.name
		}
	}
	// What each class accepts.
	unfit := func(n string) error {
		switch lv.cls {
		case classList, classMap:
			return fail("%s is about one value, and %s: write it after dive to apply it to each element (validate:\"dive,%s\")", n, what, wordText(seen[n]))
		case classSelf:
			if lv.cls == classSelf && Canonical(lv.t) == uuidType && n == "uuid" {
				return unfitError{fail("%s is already a UUID: drop uuid", what)}
			}
			return unfitError{fail("%s does not fit %s: its text is its own to check, in its UnmarshalText or UnmarshalJSON", n, what)}
		}
		return unfitError{fail("%s does not fit %s: %s", n, what, wordFits(n))}
	}
	switch lv.cls {
	case classString:
		for _, n := range []string{"gt", "lt", "multipleof", "unique"} {
			if has(n) {
				if n == "gt" || n == "lt" {
					return fail("%s is an exclusive bound of a float, and %s: its length is min, max or len, in characters", n, what)
				}
				return unfit(n)
			}
		}
		if err := parseCount(fail, lv, seen, "characters"); err != nil {
			return err
		}
		if formatWord != "" {
			lv.fr = FormatRuleNamed(formatWords[formatWord])
		}
		if has("oneof") {
			if lv.hasLen || formatWord != "" {
				return fail("oneof lists every value %s accepts, so a length or a format beside it says nothing more: drop them", placeNames[place])
			}
			vals, err := parseEnum(fail, seen["oneof"].arg, lv.t)
			if err != nil {
				return err
			}
			lv.enum = vals
		}
	case classInt, classUint, classFloat:
		if lv.cls == classUint && lv.t.Kind() == reflect.Uintptr {
			for _, w := range ws {
				if w.name != "readonly" {
					return unfit(w.name)
				}
			}
			return nil
		}
		for _, n := range []string{"len", "unique"} {
			if has(n) {
				if n == "len" {
					return fail("len is the length of a string or the count of a list, and %s: its bounds are min and max", what)
				}
				return unfit(n)
			}
		}
		if formatWord != "" {
			return unfit(formatWord)
		}
		if lv.cls != classFloat {
			for _, n := range []string{"gt", "lt"} {
				if w, ok := seen[n]; ok {
					v, err := strconv.ParseInt(w.arg, 10, 64)
					instead := "min=N+1"
					if n == "lt" {
						instead = "max=N-1"
					}
					if err == nil {
						if n == "gt" && v < math.MaxInt64 {
							instead = "min=" + strconv.FormatInt(v+1, 10)
						} else if n == "lt" && v > math.MinInt64 {
							instead = "max=" + strconv.FormatInt(v-1, 10)
						}
					}
					return fail("%s is an exclusive bound, and an integer's bound is stated once, both included: write %s", n, instead)
				}
			}
			rule := intRule
			if lv.cls == classUint {
				rule = uintRule
			}
			c, err := rule(fail, lv.t, seen)
			if err != nil {
				return err
			}
			lv.num = c
			if has("oneof") {
				if c != nil {
					return fail("oneof lists every value %s accepts, so a bound beside it says nothing more: drop it", placeNames[place])
				}
				vals, err := parseEnum(fail, seen["oneof"].arg, lv.t)
				if err != nil {
					return err
				}
				lv.enum = vals
			}
		} else {
			if has("oneof") {
				return fail("oneof lists the values of a string or an integer, and %s: bound it with min and max", what)
			}
			c, err := floatRule(fail, lv.t, seen)
			if err != nil {
				return err
			}
			lv.num = c
		}
	case classList:
		for _, n := range []string{"gt", "lt", "multipleof", "oneof"} {
			if has(n) {
				return unfit(n)
			}
		}
		if formatWord != "" {
			return unfit(formatWord)
		}
		if err := parseCount(fail, lv, seen, "items"); err != nil {
			return err
		}
		if has("unique") {
			if _, err := dupFinder(lv.t.Elem()); err != nil {
				return fail("unique cannot be checked on %s: %v", what, err)
			}
			lv.unique = true
		}
	case classMap:
		for _, n := range []string{"gt", "lt", "multipleof", "oneof", "unique"} {
			if has(n) {
				if n == "unique" {
					return unfitError{fail("unique says a list holds no item twice, and %s, whose keys are distinct already", what)}
				}
				return unfit(n)
			}
		}
		if formatWord != "" {
			return unfit(formatWord)
		}
		if err := parseCount(fail, lv, seen, "members"); err != nil {
			return err
		}
	default:
		for _, w := range ws {
			if w.name == "readonly" {
				continue
			}
			if lv.cls == classArray && (w.name == "min" || w.name == "max" || w.name == "len") {
				return unfitError{fail("%s counts a list, and %s: its length is its type's", w.name, what)}
			}
			return unfit(w.name)
		}
	}
	return nil
}

// wordText writes a word back as it was written.
func wordText(w word) string {
	if w.hasArg {
		return w.name + "=" + w.arg
	}
	return w.name
}

func exampleArg(name string) string {
	switch name {
	case "oneof":
		return "a b c"
	case "accept":
		return "image/png image/jpeg"
	case "maxsize":
		return "5MiB"
	case "width", "height":
		return "64-4096"
	case "multipleof":
		return "5"
	}
	return "10"
}

// parseCount reads min, max and len of a string (in characters), a list (items) or a map
// (members) into lv.
func parseCount(fail func(string, ...any) error, lv *level, seen map[string]word, unit string) error {
	get := func(n string) (int, bool, error) {
		w, ok := seen[n]
		if !ok {
			return 0, false, nil
		}
		v, err := strconv.Atoi(w.arg)
		if err != nil || v < 0 {
			return 0, true, fail("%s=%s is not a count of %s: write a whole number of 0 or more, as %s=10", n, w.arg, unit, n)
		}
		return v, true, nil
	}
	lo, hasMin, err := get("min")
	if err != nil {
		return err
	}
	hi, hasMax, err := get("max")
	if err != nil {
		return err
	}
	n, hasLen, err := get("len")
	if err != nil {
		return err
	}
	switch {
	case hasLen && (hasMin || hasMax):
		return fail("len states the exact count of %s, so min and max beside it say nothing more: drop them", unit)
	case hasLen:
		if n == 0 {
			return fail("len=0 allows only an empty value: a field that must be empty is not a field")
		}
		lv.hasLen, lv.lenLo, lv.lenHi = true, n, n
		return nil
	case !hasMin && !hasMax:
		return nil
	}
	if !hasMax {
		hi = math.MaxInt
	}
	if hasMax && hi == 0 {
		return fail("max=0 allows only an empty value: the most must be at least 1")
	}
	if hasMin && !hasMax && lo == 0 {
		return fail("min=0 is the least any value has, so it bounds nothing: drop it")
	}
	if hi < lo {
		return fail("min=%d is above max=%d, so no value could be valid", lo, hi)
	}
	lv.hasLen, lv.lenLo, lv.lenHi = true, lo, hi
	return nil
}

// parseEnum reads the values of oneof: space-separated, each once; for an integer type each is
// a decimal integer the type can hold, written as a client sends it.
func parseEnum(fail func(string, ...any) error, arg string, t reflect.Type) ([]string, error) {
	// go-playground's quoting of a value with a space is not read, and splitting at its spaces
	// would register values no client sends.
	if strings.ContainsAny(arg, `'"`) {
		return nil, fail(`oneof values are separated by spaces and take no quotes, so a value with a space or a quote cannot be listed: name the values in a pattern instead, as pattern:"^(New York|Paris)$"`)
	}
	vals := strings.Fields(arg)
	if len(vals) == 0 {
		return nil, fail("oneof lists no value: write oneof=a b c")
	}
	for i, v := range vals {
		if slices.Contains(vals[:i], v) {
			return nil, fail("oneof lists %s twice: list each value once", v)
		}
		if k := t.Kind(); k >= reflect.Uint && k <= reflect.Uint64 {
			n, err := strconv.ParseUint(v, 10, int(t.Size())*8)
			if err != nil {
				return nil, fail("oneof lists %s, which is not an integer %s can hold", v, PublicName(t))
			}
			if strconv.FormatUint(n, 10) != v {
				return nil, fail("oneof lists %s, which a client writes %d: list it as %[2]d", v, n)
			}
		}
		if k := t.Kind(); k >= reflect.Int && k <= reflect.Int64 {
			n, err := strconv.ParseInt(v, 10, int(t.Size())*8)
			if err != nil {
				return nil, fail("oneof lists %s, which is not an integer %s can hold", v, PublicName(t))
			}
			if strconv.FormatInt(n, 10) != v {
				return nil, fail("oneof lists %s, which a client writes %d: list it as %[2]d", v, n)
			}
		}
	}
	return vals, nil
}

// intRule reads min, max and multipleof of a signed integer into its Constraint, nil when it has
// none. A bound beyond the type's own limit is refused; a bound at it is no bound.
func intRule(fail func(string, ...any) error, t reflect.Type, seen map[string]word) (*Constraint, error) {
	bits := int(t.Size()) * 8
	tmin, tmax := int64(math.MinInt64)>>(64-bits), int64(math.MaxInt64)>>(64-bits)
	get := func(n string) (int64, bool, error) {
		w, ok := seen[n]
		if !ok {
			return 0, false, nil
		}
		v, err := strconv.ParseInt(w.arg, 10, 64)
		if err != nil {
			return 0, true, fail("%s=%s is not an integer: write a whole number, as %s=10", n, w.arg, n)
		}
		if v < tmin || v > tmax {
			return 0, true, fail("%s=%s is beyond what %s can hold (%d to %d)", n, w.arg, PublicName(t), tmin, tmax)
		}
		return v, true, nil
	}
	lo, hasMin, err := get("min")
	if err != nil {
		return nil, err
	}
	hi, hasMax, err := get("max")
	if err != nil {
		return nil, err
	}
	mul, hasMul, err := get("multipleof")
	if err != nil {
		return nil, err
	}
	if !hasMin && !hasMax && !hasMul {
		return nil, nil
	}
	if hasMul && mul < 1 {
		return nil, fail("multipleof=%d is not a step: a step is at least 2", mul)
	}
	if hasMul && mul == 1 {
		return nil, fail("multipleof=1 bounds nothing, since every integer is a multiple of 1: drop it")
	}
	baseCon, _ := ConstraintOf(t)
	if baseCon.Kind == ConMin && (!hasMin || lo < baseCon.MinInt) {
		lo = baseCon.MinInt
		if hasMax && hi < lo {
			return nil, fail("max=%d is below %s's minimum of %d, so no value could be valid", hi, PublicName(t), lo)
		}
		hasMin = true
	}
	if !hasMin {
		lo = tmin
	}
	if !hasMax {
		hi = tmax
	}
	if hi < lo {
		return nil, fail("min=%d is above max=%d, so no value could be valid", lo, hi)
	}
	noMin, hasUpper := lo <= tmin, hi < tmax
	if (hasMin || hasMax) && noMin && !hasUpper {
		return nil, fail("the bounds are the whole of %s and bound nothing: drop them", PublicName(t))
	}
	if hasMul && !noMin && hasUpper && !hasMultipleIn(lo, hi, mul) {
		return nil, fail("no integer between %d and %d is a multiple of %d, so no value could be valid", lo, hi, mul)
	}
	var msg string
	switch {
	case !hasMin && !hasMax:
	case noMin:
		msg = "expected an integer of at most " + strconv.FormatInt(hi, 10)
	case !hasUpper:
		msg = "expected an integer of at least " + strconv.FormatInt(lo, 10)
	default:
		msg = "expected an integer between " + strconv.FormatInt(lo, 10) + " and " + strconv.FormatInt(hi, 10)
	}
	c := &Constraint{Kind: ConMin, MinInt: lo, MaxInt: hi, HasMax: hasUpper, NoMin: noMin, Message: msg, Rule: RuleRange}
	if noMin {
		c.MinInt = math.MinInt64
	}
	if !hasUpper {
		c.MaxInt = math.MaxInt64
	}
	if hasMul {
		c.MulInt, c.MulMessage = mul, "expected a multiple of "+strconv.FormatInt(mul, 10)
	}
	return c, nil
}

// uintRule is intRule for an unsigned integer. Its bounds are held in the Constraint's int64
// fields, so a bound or a step above math.MaxInt64, which only a uint or a uint64 could hold, is
// refused.
func uintRule(fail func(string, ...any) error, t reflect.Type, seen map[string]word) (*Constraint, error) {
	tmax := uint64(math.MaxUint64) >> (64 - int(t.Size())*8)
	get := func(n string) (uint64, bool, error) {
		w, ok := seen[n]
		if !ok {
			return 0, false, nil
		}
		v, err := strconv.ParseUint(w.arg, 10, 64)
		if err != nil {
			return 0, true, fail("%s=%s is not a non-negative integer: write a whole number of 0 or more, as %s=10", n, w.arg, n)
		}
		if v > tmax {
			return 0, true, fail("%s=%s is beyond what %s can hold (0 to %d)", n, w.arg, PublicName(t), tmax)
		}
		if v > math.MaxInt64 {
			return 0, true, fail("%s=%s is above %d, the greatest number a rule can state: write one up to that, or check it in the Input's Validate", n, w.arg, int64(math.MaxInt64))
		}
		return v, true, nil
	}
	lo, hasMin, err := get("min")
	if err != nil {
		return nil, err
	}
	hi, hasMax, err := get("max")
	if err != nil {
		return nil, err
	}
	mul, hasMul, err := get("multipleof")
	if err != nil {
		return nil, err
	}
	if !hasMin && !hasMax && !hasMul {
		return nil, nil
	}
	if hasMul && mul < 1 {
		return nil, fail("multipleof=%d is not a step: a step is at least 2", mul)
	}
	if hasMul && mul == 1 {
		return nil, fail("multipleof=1 bounds nothing, since every integer is a multiple of 1: drop it")
	}
	if hasMin && !hasMax && !hasMul && lo == 0 {
		return nil, fail("min=0 is the least any value has, so it bounds nothing: drop it")
	}
	hasUpper := hasMax && hi < tmax
	if hasMax && hi < lo {
		return nil, fail("min=%d is above max=%d, so no value could be valid", lo, hi)
	}
	if hasMax && !hasUpper && lo == 0 {
		return nil, fail("the bounds are the whole of %s and bound nothing: drop them", PublicName(t))
	}
	if hasMul && hasUpper && !hasMultipleIn(int64(lo), int64(hi), int64(mul)) {
		return nil, fail("no integer between %d and %d is a multiple of %d, so no value could be valid", lo, hi, mul)
	}
	var msg string
	switch {
	case lo == 0 && !hasUpper:
	case lo == 0:
		msg = "expected an integer of at most " + strconv.FormatUint(hi, 10)
	case !hasUpper:
		msg = "expected an integer of at least " + strconv.FormatUint(lo, 10)
	default:
		msg = "expected an integer between " + strconv.FormatUint(lo, 10) + " and " + strconv.FormatUint(hi, 10)
	}
	c := &Constraint{Kind: ConMin, Unsigned: true, MinInt: int64(lo), MaxInt: int64(hi), HasMax: hasUpper, Message: msg, Rule: RuleRange}
	if !hasUpper {
		c.MaxInt = math.MaxInt64
	}
	if hasMul {
		c.MulInt, c.MulMessage = int64(mul), "expected a multiple of "+strconv.FormatUint(mul, 10)
	}
	return c, nil
}

// wordFits says which fields take the rule word n, for a refusal of n on a field it does not fit.
func wordFits(n string) string {
	switch n {
	case "min", "max", "len":
		return n + " bounds a string's length, a number, or a list's or a map's count: drop it"
	case "gt", "lt":
		return n + " is an exclusive bound of a float: drop it"
	case "multipleof":
		return n + " is the step of a number: drop it"
	case "unique":
		return n + " says a list holds no item twice: drop it"
	case "oneof":
		return n + " lists the values of a string or an integer: drop it"
	}
	if _, ok := formatWords[n]; ok {
		return n + " is the format of a string: drop it, or make the field a string"
	}
	return "drop it"
}

// floatRule reads min, max, gt, lt and multipleof of a float32 or float64 into its Constraint, nil
// when it has none. min and gt bound the same side, as do max and lt, so a side is stated once.
func floatRule(fail func(string, ...any) error, t reflect.Type, seen map[string]word) (*Constraint, error) {
	limit := math.MaxFloat64
	if t.Kind() == reflect.Float32 {
		limit = math.MaxFloat32
	}
	get := func(n string) (float64, bool, error) {
		w, ok := seen[n]
		if !ok {
			return 0, false, nil
		}
		if strings.ContainsAny(w.arg, "xX_") {
			return 0, true, fail("%s=%s is not a number: write it in decimal, as %s=0.5", n, w.arg, n)
		}
		v, err := strconv.ParseFloat(w.arg, 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, true, fail("%s=%s is not a finite number: write it in decimal, as %s=0.5", n, w.arg, n)
		}
		if n != "multipleof" && math.Abs(v) > limit {
			return 0, true, fail("%s=%s is beyond what %s can hold: give a number inside the type's range, or drop it", n, w.arg, t.Kind())
		}
		if n != "multipleof" && math.Abs(v) == limit {
			return 0, true, fail("%s=%s is the limit of %s and not a bound: drop it, or give a number inside the type's range", n, w.arg, t.Kind())
		}
		return v, true, nil
	}
	lo, hasMin, err := get("min")
	if err != nil {
		return nil, err
	}
	hi, hasMax, err := get("max")
	if err != nil {
		return nil, err
	}
	gt, hasGT, err := get("gt")
	if err != nil {
		return nil, err
	}
	lt, hasLT, err := get("lt")
	if err != nil {
		return nil, err
	}
	mul, hasMul, err := get("multipleof")
	if err != nil {
		return nil, err
	}
	if hasMin && hasGT {
		return nil, fail("min and gt both bound the least value, and a side is stated once: keep min for an inclusive bound or gt for an exclusive one")
	}
	if hasMax && hasLT {
		return nil, fail("max and lt both bound the greatest value, and a side is stated once: keep max for an inclusive bound or lt for an exclusive one")
	}
	if !hasMin && !hasMax && !hasGT && !hasLT && !hasMul {
		return nil, nil
	}
	exMin, exMax := hasGT, hasLT
	noMin, hasUpper := true, false
	low, high := -limit, limit
	if hasMin || hasGT {
		noMin = false
		low = lo
		if hasGT {
			low = gt
		}
	}
	if hasMax || hasLT {
		hasUpper = true
		high = hi
		if hasLT {
			high = lt
		}
	}
	if !noMin && hasUpper && (high < low || (exMin || exMax) && high <= low) {
		return nil, fail("the least value %s is not below the greatest %s, so no value could be valid", fmtFloat(low), fmtFloat(high))
	}
	if hasMul && mul <= 0 {
		return nil, fail("multipleof=%s is not a step: a step is greater than 0", fmtFloat(mul))
	}
	eps := 4 * 0x1p-52
	if t.Kind() == reflect.Float32 {
		eps = 4 * 0x1p-23
		if hasMul && (mul > limit || float64(float32(mul)) == 0) {
			return nil, fail("multipleof=%s is a step a float32 cannot hold: use a step within %s to %s, or make the field a float64", fmtFloat(mul), fmtFloat(math.SmallestNonzeroFloat32), fmtFloat(limit))
		}
	}
	var msg string
	switch {
	case noMin && !hasUpper:
	case noMin:
		msg = "expected a number " + upperPart(high, exMax, true)
	case !hasUpper:
		msg = "expected a number " + lowerPart(low, exMin, true)
	case !exMin && !exMax:
		msg = "expected a number between " + fmtFloat(low) + " and " + fmtFloat(high)
	default:
		msg = "expected a number " + lowerPart(low, exMin, false) + " and " + upperPart(high, exMax, false)
	}
	c := &Constraint{Kind: ConFloat, MinF: low, MaxF: high, HasMax: hasUpper, NoMin: noMin, ExMin: exMin, ExMax: exMax, Message: msg, Rule: RuleRange, loF: low, hiF: high}
	if t.Kind() == reflect.Float32 {
		c.loF, c.hiF = float64(float32(low)), float64(float32(high))
	}
	if hasMul {
		c.MulF, c.mulF, c.mulEps = mul, mul, eps
		if t.Kind() == reflect.Float32 {
			c.mulF = float64(float32(mul))
		}
		c.MulMessage = "expected a multiple of " + fmtFloat(mul)
		if !noMin && hasUpper && !c.hasMultipleIn() {
			return nil, fail("no number between %s and %s is a multiple of %s, so no value could be valid", fmtFloat(low), fmtFloat(high), fmtFloat(mul))
		}
	}
	return c, nil
}

// parseFileLevel reads the rules of a FormFile field: accept, maxsize, width and height, and on a
// list of files the count rules.
func parseFileLevel(fail func(string, ...any) error, lv *level, seen map[string]word) error {
	isList := lv.t.Kind() == reflect.Slice
	for n := range seen {
		switch n {
		case "accept", "maxsize", "width", "height", "readonly":
		case "min", "max", "len":
			if !isList {
				return fail("%s counts a list of files, and this is one file: its size is maxsize", n)
			}
		default:
			return fail("%s does not fit a file: a file takes accept, maxsize, width and height", n)
		}
	}
	if isList {
		if err := parseCount(fail, lv, seen, "files"); err != nil {
			return err
		}
	}
	fr := &FileRules{}
	w, ok := seen["maxsize"]
	if !ok {
		return fail("a file states the largest size it may have: add maxsize=5MiB (in B, KiB, MiB or GiB)")
	}
	n, err := ParseSize(w.arg)
	if err != nil {
		return fail("maxsize=%s %v", w.arg, err)
	}
	fr.MaxSize = n
	if w, ok := seen["accept"]; ok {
		for _, a := range strings.Fields(w.arg) {
			typ, sub, okSlash := strings.Cut(a, "/")
			if !okSlash || typ == "" || sub == "" || strings.ContainsAny(a, ";, ") {
				return fail("accept lists %q, which is not a media type: write one as image/png, or image/* for every image", a)
			}
			if (sub == "*" && !sniff.KnownMajor(typ)) || (sub != "*" && !sniff.Known(a)) {
				return fail("accept lists %s, which the sniffer never answers, so no file could be accepted: list types of %s", a, strings.Join(sniff.Types, ", "))
			}
			if slices.Contains(fr.Accept, a) {
				return fail("accept lists %s twice: list each type once", a)
			}
			fr.Accept = append(fr.Accept, a)
		}
		if len(fr.Accept) == 0 {
			return fail("accept lists no media type: write accept=image/png image/jpeg, or drop it to accept any content")
		}
	}
	for _, n := range []string{"width", "height"} {
		w, ok := seen[n]
		if !ok {
			continue
		}
		a, b, okDash := strings.Cut(w.arg, "-")
		lo, err1 := strconv.Atoi(a)
		hi, err2 := strconv.Atoi(b)
		if !okDash || err1 != nil || err2 != nil || lo < 1 || hi < lo {
			return fail("%s=%s is not a range of pixels: write %s=64-4096, the least and the most, each at least 1", n, w.arg, n)
		}
		if n == "width" {
			fr.Width = PixelRange{lo, hi}
		} else {
			fr.Height = PixelRange{lo, hi}
		}
	}
	if fr.Width != (PixelRange{}) || fr.Height != (PixelRange{}) {
		measurable := len(fr.Accept) > 0
		for _, a := range fr.Accept {
			if a != "image/png" && a != "image/jpeg" && a != "image/gif" {
				measurable = false
			}
		}
		if !measurable {
			return fail("width and height are read from a PNG, a JPEG or a GIF: accept only those (accept=image/png image/jpeg image/gif), since another file's pixels cannot be counted")
		}
	}
	lv.file = fr
	return nil
}

// ParseSize reads a size written as a number of bytes with a unit: B, KiB, MiB or GiB ("5MiB").
// The error says how to write one.
func ParseSize(s string) (int64, error) {
	units := []struct {
		suffix string
		mul    int64
	}{{"GiB", 1 << 30}, {"MiB", 1 << 20}, {"KiB", 1 << 10}, {"B", 1}}
	for _, u := range units {
		num, ok := strings.CutSuffix(s, u.suffix)
		if !ok {
			continue
		}
		n, err := strconv.ParseInt(num, 10, 64)
		if err != nil || n < 1 || n > math.MaxInt64/u.mul {
			break
		}
		return n * u.mul, nil
	}
	return 0, fmt.Errorf("is not a size: write a whole number with B, KiB, MiB or GiB, as 5MiB (MB and Mb are not read, since they mean 10^6 to some and 2^20 to others)")
}

// attachPattern sets the pattern tag on the level it is about: the field when it is a string,
// each element when it is a list or a map of strings.
func attachPattern(levels []*level, src string, place FieldPlace) ([]*level, error) {
	fail := func(format string, args ...any) ([]*level, error) {
		return nil, fmt.Errorf("pattern:%q: "+format, append([]any{src}, args...)...)
	}
	if place == PlaceFile {
		return fail("a file's content is checked by accept, not by a pattern: remove the tag")
	}
	for i := 0; ; i++ {
		if i == len(levels) {
			prev := levels[i-1]
			if prev.cls != classList && prev.cls != classArray && prev.cls != classMap {
				break
			}
			et := prev.t.Elem()
			levels = append(levels, &level{t: et, cls: classify(et)})
		}
		lv := levels[i]
		switch lv.cls {
		case classString:
			if lv.enum != nil {
				return fail("the field is a oneof, which lists every value it accepts: drop the pattern")
			}
			p, err := CompilePattern(src)
			if err != nil {
				return fail("%v", err)
			}
			lv.pat = p
			return levels, nil
		case classList, classArray, classMap:
			continue
		}
		_, err := fail("a pattern is checked on a string, and the field is %s", describeClass(lv.t, lv.cls))
		return nil, unfitError{err}
	}
	_, err := fail("a pattern is checked on a string, and the field holds no string")
	return nil, unfitError{err}
}

// build turns the parsed levels, from index i, into FieldRules.
func build(levels []*level, i int) (*FieldRules, error) {
	lv := levels[i]
	r := &FieldRules{ReadOnly: lv.readOnly, Enum: lv.enum, File: lv.file}
	switch lv.cls {
	case classString:
		baseCon, _ := ConstraintOf(lv.t)
		var c Constraint
		switch {
		case lv.hasLen:
			lo := lv.lenLo
			if baseCon.Kind == ConLength && lo < baseCon.MinLen {
				lo = baseCon.MinLen
			}
			c = lengthConstraint(lo, lv.lenHi)
			c.Pat, c.Fmt = lv.pat, lv.fr
		case lv.pat != nil:
			if baseCon.Kind == ConLength {
				c = baseCon
				c.Pat, c.Fmt = lv.pat, lv.fr
			} else {
				c = Constraint{Kind: ConPattern, MaxLen: -1, Message: PatternMessage, Rule: RulePattern, Pat: lv.pat, Fmt: lv.fr}
			}
		case lv.fr != nil:
			if baseCon.Kind == ConLength {
				c = baseCon
				c.Fmt = lv.fr
			} else {
				c = Constraint{Kind: ConFormat, MaxLen: -1, Message: lv.fr.Message, Rule: RuleFormat, Fmt: lv.fr}
			}
		}
		r.Con = c
	case classInt, classUint, classFloat:
		if lv.num != nil {
			r.Con = *lv.num
		}
	case classList, classArray:
		if lv.hasLen || lv.unique {
			it := &Items{Max: math.MaxInt}
			if lv.hasLen {
				it.Min, it.Max, it.Bounded = lv.lenLo, lv.lenHi, true
				it.Message = CountMessage(lv.lenLo, lv.lenHi, "item")
			}
			if lv.unique {
				dup, err := dupFinder(lv.t.Elem())
				if err != nil {
					return nil, err
				}
				it.Dup = dup
			}
			r.Items = it
		}
		if lv.file != nil && lv.hasLen && !lv.unique {
			r.Items = &Items{Min: lv.lenLo, Max: lv.lenHi, Bounded: true, Message: CountMessage(lv.lenLo, lv.lenHi, "file")}
		}
	case classMap:
		if lv.hasLen {
			r.Members = &Members{Min: lv.lenLo, Max: lv.lenHi, Message: CountMessage(lv.lenLo, lv.lenHi, "member")}
		}
	}
	if i+1 < len(levels) {
		el, err := build(levels, i+1)
		if err != nil {
			return nil, err
		}
		if !el.IsZero() {
			r.Elem = el
		}
	}
	return r, nil
}

// CountMessage is the sentence of a count of items, files or members out of its bounds; unit is
// the singular ("item"), which is made plural for any count but 1.
func CountMessage(lo, hi int, unit string) string {
	switch {
	case hi == math.MaxInt:
		return "must have at least " + plural(lo, unit)
	case lo == hi:
		return "must have exactly " + plural(hi, unit)
	case lo == 0:
		return "must have at most " + plural(hi, unit)
	}
	return "must have between " + strconv.Itoa(lo) + " and " + plural(hi, unit)
}

// checkDefault refuses a default where nothing could read it.
func checkDefault(text string, t reflect.Type, opt bool, place FieldPlace) error {
	fail := func(format string, args ...any) error {
		return fmt.Errorf("default:%q: "+format, append([]any{text}, args...)...)
	}
	switch place {
	case PlacePath:
		return fail("a path parameter is always present, so it has no default: remove the tag")
	case PlaceBody:
		return fail("a JSON Body member has no default: make it an Opt[T] and use Or in the handler")
	case PlaceFile:
		return fail("a file has no default: remove the tag")
	}
	if opt {
		return fail("a default removes the absence an Opt exists to report: make the field a plain %s", PublicName(t))
	}
	switch t.Kind() {
	case reflect.Slice, reflect.Array:
		if !decodesItself(t) {
			return fail("a list has no default: a list default would be one slice shared by every request or a copy made for each")
		}
	case reflect.Map:
		if !decodesItself(t) {
			return fail("a map has no default: a map default would be one map shared by every request or a copy made for each")
		}
	}
	return nil
}

// nearestWord is the word of words one or two edits from w, nearest first, or "" when none is.
// A word of two letters or fewer is matched at one edit only.
func nearestWord(w string, words []string) string {
	best, bestD := "", 3
	limit := 2
	if len(w) <= 3 {
		limit = 1
	}
	for _, c := range words {
		d := EditDistance(strings.ToLower(w), c)
		if d == 2 && (len(w) == 0 || w[0] != c[0]) {
			continue // two edits and another first letter is another word
		}
		if d <= limit && d < bestD {
			best, bestD = c, d
		}
	}
	return best
}

// EditDistance is the optimal string alignment distance of a and b: insertions, deletions,
// substitutions and the swap of two neighbours each count one. Uses O(len(b)) space.
func EditDistance(a, b string) int {
	prev2 := make([]int, len(b)+1)
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
			if i > 1 && j > 1 && a[i-1] == b[j-2] && a[i-2] == b[j-1] {
				cur[j] = min(cur[j], prev2[j-2]+1)
			}
		}
		prev2, prev, cur = prev, cur, prev2
	}
	return prev[len(b)]
}

// CompileTextRules is CompileTextWith for a text field (a path, query, header or cookie value,
// or a Form member) that carries r: the decoder it returns also checks r's Con and Enum, so a
// value outside them is the 400's TextError, as a type's own rules were. r may be nil, and
// then it is CompileTextWith(t, formats). For a slice field, t is the element type and r is the
// element's rules (r.Elem of the field); the count rules are the caller's, read from the field's
// Items. t may be an Opt[T], whose rules apply to T.
func CompileTextRules(t reflect.Type, formats Formats, r *FieldRules) (TextDecoder, error) {
	if r == nil || (r.Con.Kind == ConNone && r.Enum == nil) {
		return CompileTextWith(t, formats)
	}
	if kind, elem, vOff, fOff := PresenceOf(t); kind == Optional {
		inner, err := CompileTextRules(elem, formats, r)
		if err != nil {
			return nil, err
		}
		return func(dst unsafe.Pointer, s string) error {
			if err := inner(unsafe.Add(dst, vOff), s); err != nil {
				return err
			}
			*(*bool)(unsafe.Add(dst, fOff)) = true
			return nil
		}, nil
	}
	base, err := CompileTextWith(t, formats)
	if err != nil {
		return nil, err
	}
	switch k := t.Kind(); {
	case k == reflect.String && classify(t) == classString:
		if r.Enum != nil {
			return enumDecoder(r.Enum), nil
		}
		return constrainedDecoder(t, r.Con), nil
	case k >= reflect.Int && k <= reflect.Int64 && classify(t) == classInt:
		return intRuleDecoder(t, base, r), nil
	case k >= reflect.Uint && k <= reflect.Uint64 && classify(t) == classUint:
		return uintRuleDecoder(t, base, r), nil
	case (k == reflect.Float32 || k == reflect.Float64) && classify(t) == classFloat && r.Con.Kind == ConFloat:
		return constrainedDecoder(t, r.Con), nil
	}
	return nil, fmt.Errorf("%s cannot carry these rules: they check a string or a number", PublicName(t))
}

// intRuleDecoder is base, the decoder of a signed integer type t, then r's bounds, step and enum.
// A value that fails is not stored, so the destination stays as it was.
func intRuleDecoder(t reflect.Type, base TextDecoder, r *FieldRules) TextDecoder {
	c := r.Con
	lo, hi, _ := c.Bounds()
	err := &TextError{msg: c.Message, Rule: c.Rule, Min: lo, Max: hi}
	merr := &TextError{msg: c.MulMessage, Rule: RuleMultiple, Min: c.MulInt}
	var vals []int64
	var eerr *TextError
	if r.Enum != nil {
		for _, v := range r.Enum {
			n, _ := strconv.ParseInt(v, 10, 64)
			vals = append(vals, n)
		}
		eerr = &TextError{msg: "expected one of: " + strings.Join(r.Enum, ", "), Rule: RuleValues}
	}
	size := t.Size()
	read := func(p unsafe.Pointer) int64 {
		switch size {
		case 1:
			return int64(*(*int8)(p))
		case 2:
			return int64(*(*int16)(p))
		case 4:
			return int64(*(*int32)(p))
		}
		return *(*int64)(p)
	}
	write := func(p unsafe.Pointer, v int64) {
		switch size {
		case 1:
			*(*int8)(p) = int8(v)
		case 2:
			*(*int16)(p) = int16(v)
		case 4:
			*(*int32)(p) = int32(v)
		default:
			*(*int64)(p) = v
		}
	}
	return func(dst unsafe.Pointer, s string) error {
		old := read(dst)
		if e := base(dst, s); e != nil {
			return e
		}
		v := read(dst)
		if vals != nil {
			if !slices.Contains(vals, v) {
				write(dst, old)
				return eerr
			}
			return nil
		}
		if !c.OKInt(v) {
			write(dst, old)
			if !c.InRangeInt(v) {
				return err
			}
			return merr
		}
		return nil
	}
}

// uintRuleDecoder is intRuleDecoder for an unsigned integer type.
func uintRuleDecoder(t reflect.Type, base TextDecoder, r *FieldRules) TextDecoder {
	c := r.Con
	lo, hi, _ := c.Bounds()
	err := &TextError{msg: c.Message, Rule: c.Rule, Min: lo, Max: hi}
	merr := &TextError{msg: c.MulMessage, Rule: RuleMultiple, Min: c.MulInt}
	vals := UintEnum(r)
	var eerr *TextError
	if vals != nil {
		eerr = &TextError{msg: "expected one of: " + strings.Join(r.Enum, ", "), Rule: RuleValues}
	}
	size := t.Size()
	read := func(p unsafe.Pointer) uint64 {
		switch size {
		case 1:
			return uint64(*(*uint8)(p))
		case 2:
			return uint64(*(*uint16)(p))
		case 4:
			return uint64(*(*uint32)(p))
		}
		return *(*uint64)(p)
	}
	write := func(p unsafe.Pointer, v uint64) {
		switch size {
		case 1:
			*(*uint8)(p) = uint8(v)
		case 2:
			*(*uint16)(p) = uint16(v)
		case 4:
			*(*uint32)(p) = uint32(v)
		default:
			*(*uint64)(p) = v
		}
	}
	return func(dst unsafe.Pointer, s string) error {
		old := read(dst)
		if e := base(dst, s); e != nil {
			return e
		}
		v := read(dst)
		if vals != nil {
			if !slices.Contains(vals, v) {
				write(dst, old)
				return eerr
			}
			return nil
		}
		if !c.OKUint(v) {
			write(dst, old)
			if !c.InRangeUint(v) {
				return err
			}
			return merr
		}
		return nil
	}
}

// UintEnum is IntEnum for an unsigned integer field.
func UintEnum(r *FieldRules) []uint64 {
	if r == nil || r.Enum == nil {
		return nil
	}
	out := make([]uint64, 0, len(r.Enum))
	for _, v := range r.Enum {
		n, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			return nil
		}
		out = append(out, n)
	}
	return out
}

// IntEnum is the values of an integer field's oneof, parsed: nil when r has none.
func IntEnum(r *FieldRules) []int64 {
	if r == nil || r.Enum == nil {
		return nil
	}
	out := make([]int64, 0, len(r.Enum))
	for _, v := range r.Enum {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return nil
		}
		out = append(out, n)
	}
	return out
}
