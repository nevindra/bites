package wire

import (
	"errors"
	"reflect"
)

// The rule tags of one field (decisions D1, API.md section 1): where wave 1A (rules as tags) and
// wave 1B (sources as tags) meet, and what wave 3F's config.Load reads too. Wave 0C wrote the
// types and the two signatures below; ParseFieldRules and CompileTextRules are stubs until 1A
// writes their bodies, and nothing calls them before then. See internal/contract for the map of
// which agent fills which part.
//
// The split of the work:
//
//   - 1A owns this file and writes ParseFieldRules (every refusal of API.md section 1 about a rule
//     tag: an unknown word with the nearest, gte and lte, required and omitempty, a rule unfit for
//     the type, a malformed argument, min above max, a pattern outside the subset, an accept type
//     the sniffer cannot recognise, a file with no maxsize, a default on a path field, an Opt or
//     in a Body) and CompileTextRules, and reads FieldRules for a Body member in
//     internal/jsoncodec and for the document in internal/openapi.
//   - 1B calls ParseFieldRules for every path, query, header and cookie field of an Input and every
//     member of a Form, gives the result to CompileTextRules for the field's decoder, decodes
//     Default with that decoder at Registration (so a default its own rules refuse is refused),
//     and refuses a tag key that is neither a source tag nor one of RuleTags.
//
// A refusal travels as the error of ParseFieldRules or CompileTextRules. Its text names the tag
// and what to change, never the field or the route: the caller prefixes both, as refusals read
// today ("GET /notes: ListNotes.Limit: validate:\"mx=3\": ..."), so one message format holds for
// every place a field can sit.

// The keys of the rule tags. A field's source tags (path, query, header, cookie) and a member's
// name tags (json, form) are the caller's; these four are parsed by ParseFieldRules.
const (
	TagValidate = "validate"
	TagPattern  = "pattern"
	TagDefault  = "default"
	TagExample  = "example"
)

// RuleTags lists the tag keys ParseFieldRules reads, in the order a refusal that lists them
// names them. 1B's refusal of an unknown tag key suggests the nearest of these and the source
// tags.
var RuleTags = []string{TagValidate, TagPattern, TagDefault, TagExample}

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

// FieldRules is what the rule tags of one field say, parsed once at Registration and never read
// per request: the decoders check the Constraint, Items, Members and enum it holds, exactly as
// they check the ones a type's rule methods give today (ADR 0021), so a 400 reads the same. The
// zero FieldRules is a field with no rule: nothing is checked beyond its type, it has no default
// and no example.
type FieldRules struct {
	// Con is the check of a scalar value: a string's length in characters (min, max, len), its
	// pattern (Con.Pat) and its checked format (Con.Fmt: email, url, uri, uuid, hostname, ipv4,
	// ipv6, ip); a number's bounds (min, max, and gt and lt on a float) and its step (multipleof).
	// Con.Kind is ConNone when the field states none of these. On a slice or a map, min, max and
	// len count the elements and are held in Items or Members, so Con is ConNone there; the rules
	// of each element are in Elem.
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
	// value of a map; its own Elem holds those after a second dive. Nil without dive.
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
	// decoder (a text field) or as JSON of its type (a Body member) at Registration, so an example
	// its own rules refuse is refused. HasExample tells example:"" from no tag.
	Example    string
	HasExample bool
}

// FileRules is the rules of a FormFile field. The route's MaxBody is derived from MaxSize and the
// sizes of the Form's other fields (ADR 0044).
type FileRules struct {
	// Accept is the media types the sniffed content may have, as written ("image/png"); each is
	// one the sniffer recognises, which ParseFieldRules checks. Nil accepts any content.
	Accept []string
	// MaxSize is the largest file in bytes, from maxsize ("5MiB"); always above zero.
	MaxSize int64
	// Width and Height are an image's pixel bounds (width=64-4096); the zero PixelRange states
	// none. Either one requires an Accept of image types the standard library can measure.
	Width, Height PixelRange
}

// PixelRange is an inclusive range of pixels, Min at least 1 and Max at least Min. The zero
// PixelRange is no bound.
type PixelRange struct{ Min, Max int }

// errRulesNotBuilt is the stubs' answer to a field that has a rule tag, so nothing reads a tag in
// silence before wave 1A builds the parser.
var errRulesNotBuilt = errors.New("rule tags are not read yet: wave 1A builds ParseFieldRules")

// ParseFieldRules parses the rule tags of f, a field that sits at place, into its FieldRules:
// once, at Registration. A field with none of RuleTags has the zero FieldRules and no error.
// The rules are checked against f.Type (an Opt[T]'s rules apply to T): a rule unfit for the type,
// an unknown word, a malformed argument or a default the place does not allow is the error,
// whose text names the tag and what to change (see the file comment).
//
// Wave 0 stub: 1A writes the body. Until then a field with a rule tag is the error
// errRulesNotBuilt.
func ParseFieldRules(f reflect.StructField, place FieldPlace) (FieldRules, error) {
	for _, k := range RuleTags {
		if _, ok := f.Tag.Lookup(k); ok {
			return FieldRules{}, errRulesNotBuilt
		}
	}
	return FieldRules{}, nil
}

// CompileTextRules is CompileTextWith for a text field (a path, query, header or cookie value,
// or a Form member) that carries r: the decoder it returns also checks r's Con and Enum, so a
// value outside them is the 400's TextError, as a type's own rules are today. r may be nil, and
// then it is CompileTextWith(t, formats). For a slice field, t is the element type and r is the
// element's rules (r.Elem of the field, or the field's own when the rule is not about the
// count); the count rules are the caller's, read from the field's Items.
//
// Wave 0 stub: 1A writes the body. Until then rules other than none are errRulesNotBuilt.
func CompileTextRules(t reflect.Type, formats Formats, r *FieldRules) (TextDecoder, error) {
	if r != nil && (r.Con.Kind != ConNone || r.Enum != nil) {
		return nil, errRulesNotBuilt
	}
	return CompileTextWith(t, formats)
}
