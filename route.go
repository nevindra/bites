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
// so that the URL is the route's own and cannot drift from it. In is the route's Input type.
//
// Keep the Route the route method returned, in a variable or a field of the type that serves it.
// It is filled when the app's Check compiles the route, so URL works from a handler, a worker or a
// test once Check has run, and panics before. The zero Route is no route: URL on it panics saying
// so. A Route is a small value, safe to copy and to use from many goroutines.
type Route[In any] struct {
	p *routePlan
}

// URL returns the path of the route, with its query, for the values of in:
//
//	return bites.Created[Note]{Body: n, Location: notes.show.URL(NoteID{ID: n.ID})}, nil
//
// The result is the route's full pattern (the prefixes of its Routers included) with each
// wildcard replaced by the escaped value of in's path field, then "?" and in's query fields as the
// route reads them. Fields of in that no URL carries (a header, a cookie, the body, a provided
// value) are not read, so a handler may pass its own Input. An unset Opt query field is left out,
// and so is a field with a default tag whose value is that default or is left at its zero (a
// number, a string, a time; a false bool is written), since the route fills the default for a key
// that is absent; a query field of any other type is written as its value, zero included, because
// a route that requires it needs it sent. A list is written as repeated keys, a comma-separated field as one
// value and a map as filter[key]=value, the forms the route reads (ADR 0042). It is a path and not
// an absolute URL: pass it to Request.PublicURL for the public address.
//
// It panics with a *LinkError, naming the route and the field, for a mistake in the program, which
// a handler answers as a logged 500: the zero Route, a Route of an app whose Check has not run, a
// route behind SignedURL alone (its URL needs a signature: use Signer.SignURL), an empty path value
// or an empty segment in a {name...} rest, a field's type with no MarshalText, a comma-separated
// element that holds a comma, a map key that holds "[" or "]", and an empty required map. A value
// that holds "..", a slash, a "?" or any byte is escaped and reaches the handler as it was.
func (r Route[In]) URL(in In) string {
	u, err := r.tryURL(in)
	if err != nil {
		panic(err)
	}
	return u
}

// tryURL is URL returning its *LinkError.
func (r Route[In]) tryURL(in In) (string, error) {
	path, q, err := r.parts(&in)
	if err == nil && r.p.signer != nil && !r.p.signerOptional {
		err = r.p.fail("", "the route is behind SignedURL, so a URL without a signature is a 401: make its URL with Signer.SignURL")
	}
	if err != nil {
		return "", err
	}
	if len(q) == 0 {
		return path, nil
	}
	return path + "?" + q.Encode(), nil
}

// Info is the route's method, its full pattern and, once Check has run, its operation id: what
// UseEach is told about it, without its tags.
func (r Route[In]) Info() RouteInfo {
	if r.p == nil {
		return RouteInfo{}
	}
	return RouteInfo{Method: r.p.method, Pattern: r.p.pattern, OperationID: r.p.opID}
}

// parts is the path and the query of the URL of in.
func (r Route[In]) parts(in *In) (string, url.Values, error) {
	if r.p == nil {
		return "", nil, &LinkError{Reason: "the Route is the zero value: use the Route a route method returned (router.Get and the others), and assign it before a handler runs"}
	}
	if r.p.in == nil {
		return "", nil, r.p.fail("", "the route is not compiled yet: the app's Check compiles every route (ListenAndServe, Serve and bitetest.New call it), so build a URL from a handler, or after app.Check()")
	}
	return r.p.build(unsafe.Pointer(in))
}

// SignURL returns the signed URL of route for the values of in, valid until expires: the path and
// query Route.URL builds, signed by s for the route's method, then "expires" and "signature" added
// (ADR 0101, ADR 0107). It is the way to sign a URL of a typed route, because the route, and not a
// string written by hand, says the method, the path and the query that are signed, so the
// signature is for the route the app serves. Sign is for a path no Route names: a mounted
// handler, a Static prefix.
//
// It returns the *LinkError URL panics with, and one naming the fix when the route is not checked
// by SignedURL at all (a signature nothing checks protects nothing), or is checked by another
// Signer than s (its links would be a 403). Its own errors are returned for expires and for a
// Signer with no key; a route registered for HEAD is refused.
func (s *Signer) SignURL[In any](route Route[In], in In, expires time.Time) (string, error) {
	path, q, err := route.parts(&in)
	if err != nil {
		return "", err
	}
	p := route.p
	switch {
	case s == nil || len(s.keys) == 0:
		return "", signError("the Signer has no key: make it with NewSigner")
	case p.signer == nil:
		return "", p.fail("", "the route is not behind SignedURL, so a signature on its URL protects nothing: put bites.SignedURL(signer) among the policies of the route's Router, or use Route.URL")
	case p.signer != s:
		return "", p.fail("", "the route is checked by another Signer than this one, so its links would be a 403: sign with the Signer given to SignedURL")
	}
	return s.sign(p.method, path, q, expires)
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
	signerOptional  bool   // the SignedURL is one alternative of an AnyOf: a URL without a signature may be allowed by another
	opID            string // the operation id, for Route.Info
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
		p.pathTypes = sectionFieldTypes(in.path)
	}
	if in.query != nil {
		p.queryTypes = sectionFieldTypes(in.query)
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

// sectionFieldTypes lists the Go types of a section's fields, in the order of its plan.
func sectionFieldTypes(s *textSection) []reflect.Type {
	out := make([]reflect.Type, len(s.fields))
	for i := range s.fields {
		out[i] = s.fields[i].ft
	}
	return out
}

func (p *routePlan) label() string { return p.method + " " + p.pattern }

func (p *routePlan) fail(field, format string) *LinkError {
	return &LinkError{Route: p.label(), Field: field, Reason: format}
}

// build writes the path and the query of the Input at in.
func (p *routePlan) build(in unsafe.Pointer) (string, url.Values, error) {
	var b strings.Builder
	for _, part := range p.parts {
		b.WriteString(part.lit)
		if part.wild < 0 {
			continue
		}
		fi := -1
		if p.path != nil {
			fi = p.path.pathMap[part.wild]
		}
		if fi < 0 {
			return "", nil, p.fail("", "a wildcard of the group's prefix has no field in the Input, so its value is not known here: declare it with a path tag, as `Org string `path:\"org\"``, to build this route's URL")
		}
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
	if p.query != nil && len(p.query.fields) > 0 {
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
		if f.hasDef && (s == f.def || v.IsZero() && v.Kind() != reflect.Bool) {
			// The route fills its default for a key that is absent, so a value equal to it, and a
			// number, string or time left at its zero (what a partly filled Input holds), are left
			// out: the link reads as the route's own default, not as a value nobody asked for. A
			// bool at false is written, since false is an answer and not an absence.
			return nil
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
