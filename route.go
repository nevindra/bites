package bites

import (
	"encoding"
	"math"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"github.com/nevindra/bites/internal/wire"
)

// Route is the handle a route method returns (ADR 0107): the one way to write the URL of a route
// the application registered, in a Location header, a link in a body or the path of a signed URL,
// so that the URL is the route's own and cannot drift from it. In is the route's Input type; the
// compiler checks that a parameter named in a fill function is a field of In and has the type the
// field has.
//
// Keep the Route the route method returned, in a variable or a field of the type that serves it.
// The zero Route is no route: URL on it returns a *LinkError saying so, so a handler that reads a
// field nothing assigned is told at its first call and not by a client. A Route is a small value,
// safe to copy and to use from many goroutines, and it is usable as soon as the route method
// returns, before the app serves.
type Route[In any] struct {
	p *routePlan
}

// URL returns the path of the route, with its query, for the values fill sets in a new Input:
//
//	href, err := show.URL(func(in *ShowUser) { in.Path.ID = u.ID; in.Query.Expand = true })
//
// fill gets a zero Input and sets the fields of its Path and Query sections; the result is the
// route's full pattern (the prefixes of its groups included) with each wildcard replaced by the
// escaped value of its Path field, then "?" and the Query fields as the route reads them. It is a
// path and not an absolute URL: bites does not know the public address of the application, so
// pass the result to Request.PublicURL in a handler, or write the origin in front of it where
// there is no request (a mail sent by a worker).
//
// fill is nil for a route with no Path field and is required for one with a Path field: a path
// parameter is not zero by default, and URL does not build /users/0 for a caller that forgot to
// say which user. An unset Opt in Query is left out; an unset field of any other type is written
// as the zero value, because a route that requires it needs it sent. The Query's lists are written
// as repeated keys, a CSV as one comma-separated value and a map as filter[key]=value, the forms
// the route reads (ADR 0042).
//
// It returns a *LinkError, naming the route and the field, and an empty string, when the Route is
// the zero value, when fill sets a field outside Path and Query (a Header, a Cookie, a Body or a
// Provider field, which no URL carries), when the route is checked by SignedBy (its URL needs a
// signature: use Signer.SignURL), when a path value is empty, or holds an empty segment where
// it is a {name...} rest, when a field's type has no MarshalText to write it with, when a CSV
// element holds a comma, when a map key holds "[" or "]", or when a required map is empty. A
// value that holds "..", a slash, a "?" or any byte is escaped and reaches the handler as it was.
func (r Route[In]) URL(fill func(*In)) (string, error) {
	path, q, err := r.parts(fill)
	if err != nil {
		return "", err
	}
	if r.p.signer != nil {
		return "", r.p.fail("", "the route is checked by SignedBy, so a URL without a signature is a 403: make its URL with Signer.SignURL")
	}
	if len(q) == 0 {
		return path, nil
	}
	return path + "?" + q.Encode(), nil
}

// parts is the path and the query of the URL fill describes.
func (r Route[In]) parts(fill func(*In)) (string, url.Values, error) {
	if r.p == nil {
		return "", nil, &LinkError{Reason: "the Route is the zero value: use the Route a route method returned (app.Get and the others), and assign it before a handler runs"}
	}
	var in In
	if fill == nil {
		if r.p.path != nil && len(r.p.path.fields) > 0 {
			return "", nil, r.p.fail("", "fill is nil, but the pattern has "+r.p.params()+": give a function that sets in.Path")
		}
	} else {
		fill(&in)
	}
	return r.p.build(unsafe.Pointer(&in))
}

// SignURL returns the signed URL of route for the values fill sets, valid until expires: the
// path and query Route.URL builds, signed by s for the route's method, then "expires" and
// "signature" added (ADR 0101, ADR 0107). It is the way to sign a URL of a typed route, because
// the route, and not a string written by hand, says the method, the path and the query that are
// signed, so the signature is for the route the app serves. Sign is for a path no Route names: a
// mounted handler, a Static prefix.
//
// It returns an error, as URL does, for the same mistakes in fill, and one naming the fix when the
// route is not checked by SignedBy at all (a signature nothing checks protects nothing), or is
// checked by another Signer than s (its links would be a 403). Sign's own errors are returned for
// expires and for a Signer with no key; a route registered for HEAD is refused as Sign refuses it.
func (s *Signer) SignURL[In any](route Route[In], fill func(*In), expires time.Time) (string, error) {
	path, q, err := route.parts(fill)
	if err != nil {
		return "", err
	}
	p := route.p
	switch {
	case s == nil || len(s.keys) == 0:
		return "", signError("the Signer has no key: make it with NewSigner")
	case p.signer == nil:
		return "", p.fail("", "the route is not checked by SignedBy, so a signature on its URL protects nothing: give the route SignedBy(signer), or use Route.URL")
	case p.signer != s:
		return "", p.fail("", "the route is checked by another Signer than this one, so its links would be a 403: sign with the Signer given to SignedBy")
	}
	return s.Sign(p.method, path, q, expires)
}

// LinkError is why a URL could not be built from a Route (ADR 0107). It says which route and,
// when a field is to blame, which one, and what to change; the same text is in Error. A caller
// finds it with errors.As.
type LinkError struct {
	// Route is the route's label, "GET /users/{id}"; empty for the zero Route.
	Route string
	// Field is the Go path of the field to blame, "ShowUser.Path.ID", or empty when the mistake
	// is not in one field.
	Field string
	// Reason says what is wrong and what to change.
	Reason string
}

// Error is "bites: URL of GET /users/{id}: ShowUser.Path.ID: reason".
func (e *LinkError) Error() string {
	var b strings.Builder
	b.WriteString("bites: URL")
	if e.Route != "" {
		b.WriteString(" of " + e.Route)
	}
	b.WriteString(": ")
	if e.Field != "" {
		b.WriteString(e.Field + ": ")
	}
	b.WriteString(e.Reason)
	return b.String()
}

// routePlan is what a Route needs, made at Registration: the pattern cut into literals and
// wildcards, the types of the fields of the Path and Query sections (the plan keeps offsets, and
// a value is read with its type), and the Signer that checks the route.
type routePlan struct {
	method, pattern string
	where           string
	in              *inputPlan
	path, query     *textSection
	pathTypes       []reflect.Type
	queryTypes      []reflect.Type
	parts           []patternPart
	inT             reflect.Type
	signer          *Signer
}

// patternPart is a literal stretch of a pattern, or the wildcard that follows it.
type patternPart struct {
	lit  string
	wild int  // the index of the wildcard in the pattern, -1 for none
	rest bool // {name...}
}

func newRoutePlan(method, pattern, where string, in *inputPlan, inT reflect.Type, signer *Signer) *routePlan {
	p := &routePlan{method: method, pattern: pattern, where: where, in: in, path: in.path, query: in.query, inT: inT, signer: signer}
	if in.path != nil {
		p.pathTypes = sectionFieldTypes(in.path.typ)
	}
	if in.query != nil {
		p.queryTypes = sectionFieldTypes(in.query.typ)
	}
	rest, n := pattern, 0
	for {
		i := strings.IndexByte(rest, '{')
		j := strings.IndexByte(rest, '}')
		if i < 0 || j < i {
			p.parts = append(p.parts, patternPart{lit: rest, wild: -1})
			break
		}
		name := rest[i+1 : j]
		part := patternPart{lit: rest[:i], wild: -1}
		if name != "$" {
			part.wild, part.rest = n, strings.HasSuffix(name, "...")
			n++
		}
		p.parts = append(p.parts, part)
		rest = rest[j+1:]
	}
	return p
}

// sectionFieldTypes lists the types of a section's fields in the order the section's plan lists
// them: the walk of compile.go's section, embedded structs inlined.
func sectionFieldTypes(t reflect.Type) []reflect.Type {
	var out []reflect.Type
	var walk func(t reflect.Type)
	walk = func(t reflect.Type) {
		for i := range t.NumField() {
			f := t.Field(i)
			if f.Anonymous && f.Type.Kind() == reflect.Struct {
				if k, _, _, _ := wire.PresenceOf(f.Type); k == wire.None {
					walk(f.Type)
					continue
				}
			}
			out = append(out, f.Type)
		}
	}
	walk(t)
	return out
}

func (p *routePlan) label() string { return p.method + " " + p.pattern }

func (p *routePlan) fail(field, format string) *LinkError {
	return &LinkError{Route: p.label(), Field: field, Reason: format}
}

// params names the wildcards of the pattern, for a message.
func (p *routePlan) params() string {
	var names []string
	for _, f := range p.path.fields {
		names = append(names, "{"+f.wire+"}")
	}
	return strings.Join(names, ", ")
}

// build writes the path and the query of the Input at in.
func (p *routePlan) build(in unsafe.Pointer) (string, url.Values, error) {
	if err := p.checkOutside(in); err != nil {
		return "", nil, err
	}
	var b strings.Builder
	for _, part := range p.parts {
		b.WriteString(part.lit)
		if part.wild < 0 {
			continue
		}
		fi := p.path.pathMap[part.wild]
		f := &p.path.fields[fi]
		v := reflect.NewAt(p.pathTypes[fi], unsafe.Add(in, p.path.off+f.off)).Elem()
		text, err := textOf(v)
		if err != nil {
			return "", nil, p.fail(f.goPath, err.Error())
		}
		if err := writeSegments(&b, text, part.rest); err != nil {
			return "", nil, p.fail(f.goPath, err.Error())
		}
	}
	var q url.Values
	if p.query != nil {
		q = url.Values{}
		for i := range p.query.fields {
			f := &p.query.fields[i]
			ptr := unsafe.Add(in, p.query.off+f.off)
			if err := appendQuery(q, f, p.queryTypes[i], ptr); err != nil {
				return "", nil, p.fail(f.goPath, err.Error())
			}
		}
	}
	return b.String(), q, nil
}

// checkOutside refuses an Input whose bytes outside the Path and Query sections are not zero: a
// field a URL does not carry was set, which would be dropped in silence.
func (p *routePlan) checkOutside(in unsafe.Pointer) error {
	size := p.inT.Size()
	type span struct{ lo, hi uintptr }
	var keep []span
	for _, s := range []*textSection{p.path, p.query} {
		if s != nil {
			keep = append(keep, span{s.off, s.off + s.typ.Size()})
		}
	}
	raw := unsafe.Slice((*byte)(in), size)
next:
	for i := range raw {
		if raw[i] == 0 {
			continue
		}
		for _, k := range keep {
			if uintptr(i) >= k.lo && uintptr(i) < k.hi {
				continue next
			}
		}
		name := ""
		for j := range p.inT.NumField() {
			f := p.inT.Field(j)
			if uintptr(i) >= f.Offset && uintptr(i) < f.Offset+f.Type.Size() {
				name = typeLabel(p.inT) + "." + f.Name
			}
		}
		return p.fail(name, "fill sets a field outside Path and Query, which no URL carries and which would be dropped: set only in.Path and in.Query fields")
	}
	return nil
}

// writeSegments writes text as the segment of a path, or as the segments of a rest wildcard.
func writeSegments(b *strings.Builder, text string, rest bool) error {
	if !rest {
		if text == "" {
			return errString("is empty, and a path parameter is never empty: the router would answer 404; give it a value")
		}
		b.WriteString(escapeSegment(text))
		return nil
	}
	if text == "" {
		return nil
	}
	segs := strings.Split(text, "/")
	for i, s := range segs {
		if s == "" && i < len(segs)-1 {
			return errString("holds an empty segment (a leading slash or \"//\"), which the router refuses as a path with \"//\": remove it")
		}
		if i > 0 {
			b.WriteByte('/')
		}
		b.WriteString(escapeSegment(s))
	}
	return nil
}

// escapeSegment percent-encodes one path segment. A segment that is only dots is written with
// %2E, which the router decodes after matching (ADR 0018) and reads as the text it is, where a
// raw ".." would be a refused path.
func escapeSegment(s string) string {
	switch s {
	case ".":
		return "%2E"
	case "..":
		return "%2E%2E"
	}
	return url.PathEscape(s)
}

type errString string

func (e errString) Error() string { return string(e) }

// appendQuery writes the field f, of type t at ptr, into q as the route reads it.
func appendQuery(q url.Values, f *textField, t reflect.Type, ptr unsafe.Pointer) error {
	pk, elem, vOff, fOff := wire.PresenceOf(t)
	if pk == wire.Optional {
		if !*(*bool)(unsafe.Add(ptr, fOff)) {
			return nil
		}
		t, ptr = elem, unsafe.Add(ptr, vOff)
	}
	v := reflect.NewAt(t, ptr).Elem()
	switch {
	case f.mapT != nil:
		if v.Len() == 0 && f.required {
			return errString("is a map with no member, and the route requires it; a deepObject with no members is not on the wire: give it at least one")
		}
		for it := v.MapRange(); it.Next(); {
			k, err := textOf(it.Key())
			if err != nil {
				return err
			}
			if strings.ContainsAny(k, "[]") {
				return errString("has a map key with \"[\" or \"]\", which the form " + f.wire + "[key] cannot carry: use another key")
			}
			val, err := textOf(it.Value())
			if err != nil {
				return err
			}
			q.Add(f.wire+"["+k+"]", val)
		}
	case f.csv:
		parts := make([]string, v.Len())
		for i := range parts {
			s, err := textOf(v.Index(i))
			if err != nil {
				return err
			}
			if strings.Contains(s, ",") {
				return errString("is a CSV with an element holding a comma, which cannot be escaped: use a list ([]T, repeated keys) for values that can hold one")
			}
			parts[i] = s
		}
		q.Add(f.wire, strings.Join(parts, ","))
	case f.list >= 0:
		for i := range v.Len() {
			s, err := textOf(v.Index(i))
			if err != nil {
				return err
			}
			q.Add(f.wire, s)
		}
	default:
		s, err := textOf(v)
		if err != nil {
			return err
		}
		q.Add(f.wire, s)
	}
	return nil
}

var (
	timeType = reflect.TypeFor[time.Time]()
)

// textOf writes v as the text the route's decoder reads back (ADR 0042): the value's MarshalText
// when its type is read with an UnmarshalText, else its kind's form.
func textOf(v reflect.Value) (string, error) {
	t := v.Type()
	pt := reflect.PointerTo(t)
	if t == timeType || pt.Implements(textUnmarshalerType) {
		if pt.Implements(textMarshalerType) {
			if !v.CanAddr() {
				nv := reflect.New(t).Elem()
				nv.Set(v)
				v = nv
			}
			b, err := v.Addr().Interface().(encoding.TextMarshaler).MarshalText()
			if err != nil {
				return "", errString("cannot be written as text: " + err.Error())
			}
			return string(b), nil
		}
		return "", errString("is read with " + t.String() + ".UnmarshalText, but has no MarshalText to write it with: add one that returns the form UnmarshalText reads")
	}
	switch v.Kind() {
	case reflect.String:
		return v.String(), nil
	case reflect.Bool:
		return strconv.FormatBool(v.Bool()), nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return strconv.FormatInt(v.Int(), 10), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return strconv.FormatUint(v.Uint(), 10), nil
	case reflect.Float32, reflect.Float64:
		f := v.Float()
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return "", errString("is NaN or infinite, which no request can carry as a number")
		}
		format := byte('f')
		if a := math.Abs(f); a != 0 && (a < 1e-6 || a >= 1e21) {
			format = 'e'
		}
		bits := 64
		if v.Kind() == reflect.Float32 {
			bits = 32
		}
		return strconv.FormatFloat(f, format, -1, bits), nil
	}
	return "", errString("has type " + t.String() + ", which has no text form to write a URL with")
}
