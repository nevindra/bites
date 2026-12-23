package bites

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"mime"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/nevindra/bites/internal/coreapi"

	"github.com/nevindra/bites/internal/engine"
	"github.com/nevindra/bites/internal/jsoncodec"
	"github.com/nevindra/bites/internal/openapi"
	"github.com/nevindra/bites/internal/router"
	"github.com/nevindra/bites/internal/wire"
	"github.com/nevindra/bites/internal/xmlcodec"
)

// The OpenAPI 3.1 document (ADR 0020). Each typed route leaves a record at Registration: its
// operation, built from the plans and types the route was compiled from, so every mistake in
// them (a description that names a missing field, a type the document cannot describe) is a
// refusal at the line that registered the route. The whole document is put together, its
// references named, and written as bytes once, when the app starts serving; a request for it
// copies those bytes. Nothing here runs per request.

// Info is the identity of the API in its document. Title and Version are required by OpenAPI.
// Servers are where the API is served, the document's servers (ADR 0025): without them OpenAPI
// reads the document as served from "/" of the host it was fetched from, which is wrong behind a
// proxy that strips a prefix.
type Info struct {
	// Title is the name of the API; OpenAPI requires it, so an empty one is refused.
	Title string
	// Version is the version of the API, not of OpenAPI; OpenAPI requires it, so an empty one is refused.
	Version string
	// Description is optional prose for the document, and may use CommonMark.
	Description string
	// Servers are where the API is served, in the order given; see Server.
	Servers []Server

	// SchemaName, when set, names the document's component schemas. It is called once for each
	// Go type that becomes a component, with the type's package path and the name the framework
	// would give it (the Go name, a generic instance's type arguments appended, anything outside
	// A-Z a-z 0-9 . - _ written as "_"), and returns the component name, or "" to keep the
	// default rules. A name it returns is used whether or not the default would collide, and the
	// `.Request`, `.RequestOpen` and `.Response` suffixes of a type whose schemas differ by mode
	// are added after it. Two types given one name, a name with a character outside that set, and
	// a name that another type has by default are refused when the document is built.
	SchemaName func(pkgPath, name string) string
}

// Server is one entry of the API document's servers: a URL the API is served at, absolute
// ("https://api.example.com/chat") or a path on the host the document was fetched from ("/chat"),
// and an optional description. The paths of the document follow the URL, so it has no trailing
// slash. It is fixed at Registration: the document is the same bytes for every request.
type Server struct {
	// URL is an absolute http or https URL, or a path on the host the document was fetched from.
	URL string
	// Description is optional prose about the server.
	Description string
}

// Summary sets the one-line summary of the route's operation in the API document. It is for a
// route, not a group, because the same line on every operation of a group would describe none of
// them.
func Summary(s string) RouteOption {
	return func(c *routeConfig) {
		switch {
		case c.routerDefaults:
			c.refuse("Summary describes one route, not a Router: pass it to the route method")
		case strings.TrimSpace(s) == "":
			c.refuse("Summary is empty")
		default:
			c.summary = s
		}
	}
}

// Description sets the longer description of the route's operation in the API document (CommonMark
// is allowed). Like Summary it is for a route, not a group.
func Description(s string) RouteOption {
	return func(c *routeConfig) {
		switch {
		case c.routerDefaults:
			c.refuse("Description describes one route, not a Router: pass it to the route method")
		case strings.TrimSpace(s) == "":
			c.refuse("Description is empty")
		default:
			c.description = s
		}
	}
}

// Tag adds tags to the route's operation in the API document, or to the operation of every route
// of a Router when it is given to Router.Defaults. A tag a Router and its route both give is
// listed once, the Router's first.
func Tag(names ...string) RouteOption {
	return func(c *routeConfig) {
		if len(names) == 0 {
			c.refuse("Tag is given no name")
			return
		}
		for _, n := range names {
			if strings.TrimSpace(n) == "" {
				c.refuse("Tag is given an empty name")
				return
			}
			if !slices.Contains(c.tags, n) {
				c.tags = append(c.tags, n)
			}
		}
		c.gave(optTag)
	}
}

// Deprecated marks the route's operation deprecated in the API document: the operation gets
// "deprecated": true, which a client generator and a documentation page show as a warning. Given
// to Router.Defaults it deprecates every route of the Router and of the Routers made from it, as
// Tag does. Giving it to a route and to its Router as well is harmless. It is for the API document
// and for RouteInfo.Deprecated, which a UseEach function reads to add the Deprecation (RFC 9745)
// and Sunset (RFC 8594) headers itself: the framework sends no header. A route the document
// leaves out (Static, Undocumented) accepts it and still reports it in RouteInfo.
// There is no way to take it back inside a Router, and no argument: a route that is deprecated is
// not deprecated "unless".
func Deprecated() RouteOption {
	return func(c *routeConfig) {
		c.deprecated = true
		c.gave(optDeprecated)
	}
}

// Returns declares a type that a handler returning an interface may return (ADR 0013). A route
// whose output is an interface needs one Returns for each type it may hold: the answer of each is
// compiled at Registration, and the API document gets its status and schema. T is the type
// itself (OK[User], Created[User], NoContent, a plain value); a handler may return it by value or
// by pointer. T must implement the interface, may not be named twice, and Returns is refused on a
// route whose output is not an interface, on a WebSocket route and on a group.
func Returns[T any]() RouteOption {
	t := reflect.TypeFor[T]()
	return func(c *routeConfig) {
		if c.routerDefaults {
			c.refuse("Returns[%s] states one route's response type, so it cannot be a Router default: pass it to the route method", typeLabel(t))
			return
		}
		for _, r := range c.returns {
			if r.t == t {
				c.refuse("Returns[%s] is given twice", t)
				return
			}
		}
		c.returns = append(c.returns, returnType{t: t, make: makeVariant[T]})
	}
}

// Undocumented leaves the route, or every route of a group, out of the API document (ADR 0069):
// a mounted net/http handler, the documentation page itself, an internal or debugging route. The
// route is served as any other; it is not in paths, its types are not in components, and the
// check that the document can hold its path is not made. A Summary or Description on the same
// route is refused, since the document would drop it; a Tag or Deprecated on it reaches RouteInfo.
// Given to a Static route, which the document never holds, it is refused by Check.
func Undocumented() RouteOption {
	return func(c *routeConfig) {
		c.undocumented = true
		c.gave(optUndocumented)
	}
}

// ErrorStatuses states the error statuses a handler on this route may return, so the API document lists them beside its own (ADR 0069): ErrorStatuses(404, 409)
// on a route whose handler returns NotFound or Conflict. Each is documented as a problem+json
// answer, the shape every error answer has. The document already states what the framework itself
// answers (400 for the Input, 401 for a credential, 413 and 415 for a body, 429 and 403 for the
// first-party middleware), and its default answer covers any other error, so the option is for
// what the handler and its Providers decide; a 429 is documented as the rate limit's answer, with
// Retry-After and RateLimit, so a route whose Provider calls limit.Rate.Allow names 429 here. A
// status that a middleware answers on every route it is on is stated by that middleware instead,
// in MiddlewareInfo.Answers, so it is listed wherever the middleware runs. For statuses that
// the handlers of several routes share, give the option to their Router with Router.Defaults. A
// status outside 400 to 599, or named twice in one call, is refused. It does not limit what the
// handler may return: an error status not named is still sent, and documented only by the default.
func ErrorStatuses(statuses ...int) RouteOption {
	return func(c *routeConfig) {
		if len(statuses) == 0 {
			c.refuse("ErrorStatuses is given no status: name the error statuses the handler returns, as ErrorStatuses(404, 409)")
			return
		}
		for i, s := range statuses {
			switch {
			case s < 400 || s > 599:
				c.refuse("ErrorStatuses is given %d, which is not an error status: give the statuses from 400 to 599 the handler returns", s)
				return
			case slices.Contains(statuses[:i], s):
				c.refuse("ErrorStatuses is given %d twice", s)
				return
			case !slices.Contains(c.errorStatuses, s):
				c.errorStatuses = append(c.errorStatuses, s)
			}
		}
		c.gave(optErrorStatuses)
	}
}

// ErrorStatus states an error status a handler may return together with the type of the members
// its answer carries, so the API document, and the client types generated from it, say what the
// problem body holds beyond the framework's own members (ADR 0088):
//
//	bites.ErrorStatus[StaleBlocks](409)
//
// The document's response for that status is application/problem+json with the problem's members
// and the fields of T. On a route that already has a 400 (from its Input or a credential),
// ErrorStatus[T](400) describes both the validation 400 and the typed 400 as alternatives (anyOf).
// The handler sends the data with bites.Conflict("...").WithMembers(StaleBlocks{...}),
// which writes T with the response codec. T is a struct whose wire names do not clash with the
// problem's own (type, title, status, detail, instance, errors, truncated, request_id). It
// replaces ErrorStatuses for its status: do not name the status in both on one route. It is
// refused for 401 and 429, which the framework answers with headers of their own, for a status the
// framework already answers on the route (for example 413 on a route with a body), for a T that
// is not a struct, cannot be written as JSON or is not written as an object with members of its own
// (a time.Time, an Opt, a union), for 503 on a route with a limit.Concurrency, for a status named twice on a route,
// and on an Undocumented or static route. It states and does not check: an error returned with
// other members is still sent, and logged as one the document does not describe.
func ErrorStatus[T any](status int) RouteOption {
	t := reflect.TypeFor[T]()
	return func(c *routeConfig) {
		switch {
		case status < 400 || status > 599:
			c.refuse("ErrorStatus[%s] is given %d, which is not an error status: give a status from 400 to 599 the handler returns", typeLabel(t), status)
		case status == 401 || status == 429:
			c.refuse("ErrorStatus[%s] is given %d, which the framework answers in a shape of its own (401 and 429 carry headers): use a status the handler decides, such as 400, 409 or 422", typeLabel(t), status)
		case t.Kind() != reflect.Struct:
			c.refuse("ErrorStatus[%s](%d): the members of an error are the fields of a struct, so T must be a struct type, as ErrorStatus[StaleBlocks](%d)", typeLabel(t), status, status)
		default:
			if idx := slices.IndexFunc(c.typedErrors, func(o typedError) bool { return o.status == status }); idx >= 0 {
				if c.typedErrors[idx].depth == c.depth {
					c.refuse("ErrorStatus is given %d twice: state the members of a status once, on the route", status)
					return
				}
				c.typedErrors[idx] = typedError{status: status, typ: t, depth: c.depth}
				return
			}
			c.typedErrors = append(c.typedErrors, typedError{status: status, typ: t, depth: c.depth})
		}
	}
}

// ErrorBody is for a protocol that fixes the body of its error, and is not a way to restyle
// errors: an application's own error is still returned as an error, which is problem+json
// (ADR 0012). It states that this route's answer with status may be a T written as JSON, media
// type application/json, instead of a problem, so the API document says so and bitetest holds the
// answer to T:
//
//	bites.ErrorBody[OAuthError](400)
//
// The handler sends such an answer itself, as a Bytes or a Stream with that Status, writing the
// bytes under T's wire names (json tags on T, with encoding/json); ErrorBody writes and checks
// nothing at run time. A T with an XMLName is stated as application/xml, as it is for an Output.
// T is described as a response, and may be any type the framework can write.
//
// The entry is added beside what else answers the status: the framework's own problem+json (the
// 400 of an Input, the 401 of a credential, a rate limit's 429 with its headers, which stay
// documented) and an ErrorStatuses or ErrorStatus of the same status. A status that nothing else
// answers problem+json on holds T alone, so an error returned with it needs ErrorStatuses too. The
// exceptions are 500, 503 and, on a route with a body, 408, which the framework can answer on its
// own, so the problem stays beside T.
//
// Check refuses it for a status outside 400 to 599, for one status given twice by one scope, for a
// T that cannot be written as JSON (or XML), has a foreign tag or is itself an answer type such as
// Bytes, on a route that returns neither a Bytes nor a Stream (alone, in a OneOf or among Returns),
// and on an Undocumented or Static route. Given to Router.Defaults it is skipped by the routes
// that cannot use it, and a route's own for the same status replaces it.
func ErrorBody[T any](status int) RouteOption {
	t := reflect.TypeFor[T]()
	return func(c *routeConfig) {
		if status < 400 || status > 599 {
			c.refuse("ErrorBody[%s] is given %d, which is not an error status: give a status from 400 to 599 the handler answers with that body, as ErrorBody[%s](400)", typeLabel(t), status, typeLabel(t))
			return
		}
		eb := errorBody{status: status, typ: t, depth: c.depth}
		if idx := slices.IndexFunc(c.errorBodies, func(o errorBody) bool { return o.status == status }); idx >= 0 {
			if c.errorBodies[idx].depth == c.depth {
				c.refuse("ErrorBody is given %d twice: a status has one stated body, so give one ErrorBody for it", status)
				return
			}
			c.errorBodies[idx] = eb
			return
		}
		c.errorBodies = append(c.errorBodies, eb)
	}
}

// errorBody is one ErrorBody: an error status, the type of the body the route may answer it with
// and the scope that stated it.
type errorBody struct {
	status int
	typ    reflect.Type
	depth  int
}

// keepErrorBodies settles the ErrorBody options of a route once its answer types are read: out is
// nil for a WebSocket route. Only a handler that sets a status of its own can send such a body, so
// on any other the route's own is refused and what a Router's Defaults gave is dropped.
func (c *routeConfig) keepErrorBodies(outT reflect.Type, out *outPlan) error {
	if len(c.errorBodies) == 0 || out != nil && out.setsStatus() {
		return nil
	}
	for _, eb := range c.errorBodies {
		if eb.depth != c.depth {
			continue
		}
		if out == nil {
			return refusalf("ErrorBody[%s](%d): a WebSocket route returns no Bytes or Stream, and refuses a handshake with problem+json: give the option to the route that sends that body", typeLabel(eb.typ), eb.status)
		}
		return refusalf("ErrorBody[%s](%d): the handler returns %s, which cannot send that body, since only a Bytes or a Stream sets its own status: send it as a bites.Bytes (bites.OneOf2[User, bites.Bytes] keeps a typed success answer), or return an error and state its status with ErrorStatuses or ErrorStatus", typeLabel(eb.typ), eb.status, typeLabel(outT))
	}
	c.errorBodies = nil
	return nil
}

// docBody is an ErrorBody as the document states it: the content entry it adds to a status.
type docBody struct {
	status int
	media  string
	name   string // the Go type, for the description
	schema map[string]any
}

// errorBodySchema is the content entry of one ErrorBody, refusing a T that no handler could write
// as the body of an answer.
func (a *App) errorBodySchema(reg *openapi.Registry, eb errorBody) (docBody, error) {
	t := eb.typ
	if _, declared := a.jsonSchemas[t]; !declared && t.Kind() == reflect.Pointer {
		t = t.Elem() // the body is never the null a nil pointer would be
	}
	at := fmt.Sprintf("ErrorBody[%s](%d)", typeLabel(eb.typ), eb.status)
	fail := func(format string, args ...any) (docBody, error) {
		return docBody{}, refusalf("%s: "+format, append([]any{at}, args...)...)
	}
	if isAnswerType(t) {
		return fail("T is the type the body is written from, and %s is the answer a handler returns: give the struct you marshal into the Bytes, as ErrorBody[OAuthError](%d)", typeLabel(t), eb.status)
	}
	if t.Kind() == reflect.Interface {
		return fail("%s is an interface, which states no shape: give the concrete type the body is written from", typeLabel(t))
	}
	if o := findOneOf(t); o != nil {
		return fail("T holds a %s; a OneOf is a handler's return type, not a value written in a body", oneOfName(o))
	}
	form := "JSON"
	tags, said := refuseForeignTagsIn(typeLabel(t), t, inOtherAnswer) // the handler writes it, so omitempty is its encoder's
	var err error
	if xmlcodec.IsXML(t) {
		form = "XML"
		_, err = xmlcodec.CompileEncoder(t)
	} else {
		_, err = jsoncodec.CompileEncoder(t, jsoncodec.Options{Names: a.naming, Formats: a.formats, FormatsKey: a.formatsKey(), JSONSchemas: a.jsonSchemas, SchemasKey: a.schemasKey()})
	}
	if err = withTagMistakes(tags, said, err, func(msg string) string { return "the type cannot be written as " + form + ": " + msg }); err != nil {
		return fail("%v", err)
	}
	b := docBody{status: eb.status, media: openapi.MediaJSON, name: typeLabel(t)}
	if form == "XML" {
		b.media = openapi.MediaXML
		b.schema, err = reg.XMLSchema(t, openapi.Response)
	} else {
		b.schema, err = reg.Schema(t, openapi.Response)
	}
	if err != nil {
		return fail("the API description cannot describe the type: %v", err)
	}
	return b, nil
}

// isAnswerType reports whether t is one of the framework's answer types, a OneOf included.
func isAnswerType(t reflect.Type) bool {
	if t.Kind() != reflect.Struct || t.PkgPath() != ownPkg {
		return false
	}
	for _, w := range wrapperNames {
		if t.Name() == w.prefix || strings.HasSuffix(w.prefix, "[") && strings.HasPrefix(t.Name(), w.prefix) {
			return true
		}
	}
	return isOneOf(t)
}

// addErrorBodies puts the bodies ErrorBody states into the responses of d, beside what answers
// each status. It runs after addAnswers, which replaces the entry of a status a middleware
// answers. The framework can answer 500, 503 and, for a body, 408 without the document listing
// them, so those keep the problem beside the body.
func addErrorBodies(rs map[string]any, d *routeDoc) {
	for _, b := range d.errorBodies {
		key := strconv.Itoa(b.status)
		r, stated := rs[key].(map[string]any)
		if !stated && (b.status == 500 || b.status == 503 || b.status == 408 && d.readsBody) {
			r, stated = refRespError, true
		}
		out := map[string]any{"description": "An error answer whose body a protocol fixes: " + b.name + " (" + b.media + ")."}
		content := map[string]any{}
		if stated {
			if ref, ok := r["$ref"].(string); ok {
				r = sharedErrorResponses[strings.TrimPrefix(ref, "#/components/responses/")].(map[string]any)
			}
			out = maps.Clone(r)
			have, _ := r["content"].(map[string]any)
			maps.Copy(content, have)
			out["description"] = fmt.Sprintf("%s An %s answer is %s, a body a protocol fixes.", r["description"], b.media, b.name)
		}
		content[b.media] = map[string]any{"schema": b.schema}
		out["content"] = content
		rs[key] = out
	}
}

// typedError is one ErrorStatus: an error status and the type of the members of its answer.
type typedError struct {
	status int
	typ    reflect.Type
	depth  int
}

// statedError is a typedError as the app keeps it per route, to tell at run time whether this
// route states the members an error sends.
type statedError struct {
	method string
	route  string
	status int
	typ    reflect.Type
}

// problemMembers are the names the problem body writes itself, so a type given to ErrorStatus
// cannot use them for a field of its own.
var problemMembers = []string{"type", "title", "status", "detail", "instance", "errors", "truncated", "request_id"}

// typedErrorResponse is the response the document states for an ErrorStatus: the problem body
// and the fields of T. When withInvalidInput is true (a 400 on a route that also has framework
// 400 answers), the schema accepts either the framework's validation 400 or the typed 400. A field
// of T that is a member of the problem is refused here, at Registration, with the wire name that
// clashes.
func (a *App) typedErrorResponse(reg *openapi.Registry, method, pattern string, te typedError, withInvalidInput bool) (map[string]any, error) {
	if tags, _ := refuseForeignTagsIn(typeLabel(te.typ), te.typ, inAnswer); len(tags) > 0 {
		return nil, refusalf("ErrorStatus[%s](%d): %v", typeLabel(te.typ), te.status, tags.err())
	}
	mp, err := a.memberPlanOf(te.typ)
	if err != nil {
		return nil, refusalf("ErrorStatus[%s](%d): the type cannot be written as JSON: %v", typeLabel(te.typ), te.status, err)
	}
	names, err := a.memberNames(te.typ, mp)
	if err != nil {
		return nil, refusalf("ErrorStatus[%s](%d): %v", typeLabel(te.typ), te.status, err)
	}
	for _, n := range problemMembers {
		if _, ok := names[n]; ok {
			return nil, refusalf("ErrorStatus[%s](%d): a field of %s is written as %q, a member the problem body already has (%s): give the field another wire name with a json tag", typeLabel(te.typ), te.status, typeLabel(te.typ), n, strings.Join(problemMembers, ", "))
		}
	}
	schema, err := reg.Schema(te.typ, openapi.Response)
	if err != nil {
		return nil, err
	}
	if a.statedErrors == nil {
		a.statedErrors = map[statedError]bool{}
	}
	a.statedErrors[statedError{method, pattern, te.status, te.typ}] = true
	typed := map[string]any{"allOf": []any{problemSchema(), schema}}
	if withInvalidInput {
		invalid := map[string]any{
			"type":                 "object",
			"required":             []any{"title", "status", "errors"},
			"properties":           problemProps(),
			"additionalProperties": false,
		}
		return map[string]any{
			"description": "The request does not fit the route's input, or an error answer (problem+json) that also carries the members of " + typeLabel(te.typ) + ".",
			"content": map[string]any{problemType: map[string]any{"schema": map[string]any{
				"anyOf": []any{invalid, typed},
			}}},
		}, nil
	}
	return map[string]any{
		"description": "An error answer (problem+json) that also carries the members of " + typeLabel(te.typ) + ".",
		"content":     map[string]any{problemType: map[string]any{"schema": typed}},
	}, nil
}

// memberNames are the wire names of the members t adds to a problem body. A t that is not written
// as an object with members of its own (a time, an Opt, a Null, a RawJSON, a union, a type with a
// JSON method that writes a string) is an error, since the document's allOf could never hold and
// the body could not take it. A type whose JSONSchema states a closed object is one too: the
// problem's own members would break it.
func (a *App) memberNames(t reflect.Type, mp *memberPlan) (map[string]struct{}, error) {
	sh, err := jsoncodec.Describe(t, jsoncodec.Options{Names: a.naming, Formats: a.formats, JSONSchemas: a.jsonSchemas}, jsoncodec.Encoding)
	if err != nil {
		return nil, fmt.Errorf("the type cannot be written as JSON: %v", err)
	}
	const fix = "give a struct of exported fields, as ErrorStatus[StaleBlocks]"
	switch {
	case sh.Kind == jsoncodec.KindStruct:
		return mp.names, nil
	case sh.Kind == jsoncodec.KindDeclared && sh.Declared.Type == "object" && (sh.Declared.Open || len(sh.Declared.Properties) == 0):
		names := map[string]struct{}{}
		for _, p := range sh.Declared.Properties {
			names[p.Name] = struct{}{}
		}
		return names, nil
	case sh.Kind == jsoncodec.KindDeclared && sh.Declared.Type == "object":
		return nil, fmt.Errorf("the JSONSchema of %s states an object with no other members, which the problem's own would break: set Open, or %s", typeLabel(t), fix)
	}
	return nil, fmt.Errorf("%s is not written as an object with members of its own, so it cannot add members to a problem: %s", typeLabel(t), fix)
}

// MediaType states the media type of what a Bytes, File or Stream answer of this route sends, so
// the API document says "application/x-ndjson" where it would say any type ("*/*"): the
// handler sets the type at run time, where Registration cannot see it. It is for a route, not a
// group, and is refused on a route whose answers all have a media type the document already
// states (JSON, text, an event stream), when another answer of the same status already has the
// media type given, and on a media type that is not type/subtype or has a
// wildcard. It states and does not check: an answer of another type is still sent as it is.
func MediaType(media string) RouteOption {
	return func(c *routeConfig) {
		mt, _, err := mime.ParseMediaType(media)
		switch {
		case err != nil || !strings.Contains(mt, "/") || strings.Contains(mt, "*"):
			c.refuse("MediaType %q is not a media type: give type/subtype, with no wildcard, as \"application/x-ndjson\" or \"text/csv; charset=utf-8\"", media)
		default:
			c.mediaType = media
			c.gave(optMediaType)
		}
	}
}

// SendsHeader states one response header this route's handler sets on a success answer, or every
// route of a group, so the API document lists it on every success status beside the ones the
// framework states itself (a Created's Location, a File's ETag): T is the Go type of the value
// and gives the header's schema, as it does for a Query field (a string, a number, a bool, a
// named type of one of those), and description says
// what the header means. The header is optional: a handler that always sets it says so in the
// description. It is stated, not checked: a header not named is still sent, and a handler sends
// one only through the Header of the value it returns, as before (ADR 0009).
//
//	bites.SendsHeader[string]("Link", "The next page, as a link with rel=\"next\".")
//	bites.SendsHeader[int]("X-Total-Count", "How many records match, before paging.")
//
// A group's and a route's headers add up. A name that is not a header name, an empty description,
// Content-Type (MediaType states it), Location (a Created, an Accepted and a redirect state it), a name given twice
// (case aside, also by a group and its route) and a T that is not a text value (a struct, a
// slice, a map) are refused. When the framework already states the header on an answer (a File's
// ETag), this one replaces it, so its description is the one the document shows.
func SendsHeader[T any](name, description string) RouteOption {
	t := reflect.TypeFor[T]()
	return func(c *routeConfig) {
		switch {
		case !isToken(name):
			c.refuse("SendsHeader is given %q, which is not a header name", name)
		case strings.EqualFold(name, "Content-Type"):
			c.refuse("SendsHeader is given Content-Type, which the media type of the answer states: use MediaType")
		case strings.EqualFold(name, "Location"):
			c.refuse("SendsHeader is given Location, which the answer's type states: return a Created with Location: route.URL(in), an Accepted with its Location, or a redirect")
		case strings.TrimSpace(description) == "":
			c.refuse("SendsHeader %s has no description: say what the header means to a client, as SendsHeader[%s](%q, \"...\")", name, t, name)
		case slices.ContainsFunc(c.sendsHeaders, func(o sentHeader) bool { return strings.EqualFold(o.name, name) }):
			c.refuse("SendsHeader is given %s twice: state a header once, on the route", name)
		default:
			c.sendsHeaders = append(c.sendsHeaders, sentHeader{name: name, desc: description, typ: t})
			c.gave(optSendsHeader)
		}
	}
}

// sentHeader is one SendsHeader: the header's name, what it means and the type of its value.
type sentHeader struct {
	name, desc string
	typ        reflect.Type
}

// statedAnswers applies MediaType and SendsHeader to the success responses of a route.
func (a *App) statedAnswers(reg *openapi.Registry, responses map[string]any, cfg *routeConfig) error {
	anyType := false
	headers := map[string]map[string]any{}
	for _, h := range cfg.sendsHeaders {
		if _, err := wire.CompileTextWith(h.typ, a.formats); err != nil {
			return refusalf("SendsHeader[%s] is given for %s, but a header value is text and %s cannot be read as text (%v): use a string, a number, a bool or a named type of one", typeLabel(h.typ), h.name, typeLabel(h.typ), err)
		}
		schema, err := a.textSchema(reg, h.typ)
		if err != nil {
			return err
		}
		headers[h.name] = map[string]any{"description": h.desc, "schema": schema}
	}
	for status, r := range responses {
		rm, ok := r.(map[string]any)
		if !ok || status == "default" || status >= "400" {
			continue
		}
		if content, ok := rm["content"].(map[string]any); ok && cfg.mediaType != "" {
			if v, ok := content["*/*"]; ok {
				if _, taken := content[cfg.mediaType]; taken {
					return refusalf("MediaType(%q) is given, but an answer of status %s already has the media type %q with a schema of its own, which this would replace: give the Bytes, File or Stream answer another media type", cfg.mediaType, status, cfg.mediaType)
				}
				delete(content, "*/*")
				content[cfg.mediaType] = v
				anyType = true
			}
		}
		if len(cfg.sendsHeaders) == 0 {
			continue
		}
		hs, _ := rm["headers"].(map[string]any)
		if hs == nil {
			hs = map[string]any{}
			rm["headers"] = hs
		}
		for _, h := range cfg.sendsHeaders {
			for k := range hs {
				if strings.EqualFold(k, h.name) {
					delete(hs, k)
				}
			}
			hs[h.name] = maps.Clone(headers[h.name])
		}
	}
	if cfg.mediaType != "" && !anyType {
		return refusalf("MediaType is given, but every answer of the handler has a media type the API document already states (JSON, text or an event stream): MediaType is for a Bytes, File or Stream answer")
	}
	return nil
}

// routeDoc is the record of one typed route: where it sits in the document and its operation,
// with references to schemas not yet named.
type routeDoc struct {
	method  string
	path    string // the OpenAPI path template
	op      map[string]any
	tags    []string
	answers []docAnswer // what the route's middleware declared they may answer (ADR 0022, ADR 0069)
	// shedConflict is the type ErrorStatus gave this route's 503, nil when none: a
	// limit.Concurrency given to App.Use, which may come after the route, would replace it.
	shedConflict reflect.Type
	errorBodies  []docBody // ErrorBody: added to the responses once the middleware's answers are
	readsBody    bool      // the route has a body, so the framework may answer it 408

	resolveOnce sync.Once
	resolved    map[string]any // op with middleware answers and $refs resolved, built lazily for bitetest
	resolveErr  error
}

// sheds reports whether one of answers is a concurrency limit's 503 on an operation of method.
func sheds(answers []docAnswer, method string) bool {
	return slices.ContainsFunc(answers, func(an docAnswer) bool {
		return an.shed && !(an.writesOnly && safeMethod(method)) && (an.methods == nil || slices.Contains(an.methods, method))
	})
}

func shedError(t reflect.Type) error {
	return refusalf("ErrorStatus[%s](503): a limit.Concurrency of the route answers 503 itself, so the document cannot state members for it: use a status the handler decides, such as 409 or 422", typeLabel(t))
}

// OperationID sets the operationId of the route's operation in the API document, which a client
// generator turns into the name of the method that calls it (ADR 0020). Without it the id is
// made from the method and the path: GET /users/{id} is getUsersById. It is for a route, not a
// group, and must start with a letter and hold only letters, digits, '_', '.' and '-'. Two
// operations whose ids differ only in case or in those three marks are refused, since a generator
// makes the same method name of both.
func OperationID(id string) RouteOption {
	return func(c *routeConfig) {
		switch {
		case c.routerDefaults:
			c.refuse("OperationID must be unique per route, so it cannot be a Router default: pass it to the route method")
		case !validOperationID(id):
			c.refuse("OperationID %q is not an operationId a client generator can name a method by: start with a letter and use letters, digits, '_', '.' and '-'", id)
		default:
			c.operationID = id
		}
	}
}

func validOperationID(id string) bool {
	if id == "" || !('a' <= id[0] && id[0] <= 'z' || 'A' <= id[0] && id[0] <= 'Z') {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '_' || c == '.' || c == '-') {
			return false
		}
	}
	return true
}

// operationID is the operationId made from a method and an OpenAPI path template: the method in
// lower case, then each literal segment as words with a capital each, and each wildcard as By and
// its name, so GET /users/{id}/orders is getUsersByIdOrders and GET / is getRoot.
func operationID(method, template string) string {
	var b strings.Builder
	b.WriteString(strings.ToLower(method))
	n := b.Len()
	words := func(s string) {
		up := true
		for i := 0; i < len(s); i++ {
			c := s[i]
			switch {
			case 'a' <= c && c <= 'z':
				if up {
					c -= 'a' - 'A'
				}
			case 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
			default:
				up = true
				continue
			}
			b.WriteByte(c)
			up = false
		}
	}
	for _, seg := range strings.Split(template, "/") {
		if name, ok := strings.CutPrefix(seg, "{"); ok {
			b.WriteString("By")
			words(strings.TrimSuffix(name, "}"))
			continue
		}
		words(seg)
	}
	if b.Len() == n {
		b.WriteString("Root")
	}
	return b.String()
}

// operationKey is what a client generator keeps of an operationId when it makes a method name:
// the letters in one case and the digits.
func operationKey(id string) string {
	return strings.Map(func(r rune) rune {
		if r == '_' || r == '.' || r == '-' {
			return -1
		}
		if 'A' <= r && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, id)
}

// checkOperationID refuses an operationId a client generator could not tell from one an earlier
// route has. The Registration lock is held.
func (a *App) checkOperationID(id string, given bool, where string) error {
	key := operationKey(id)
	if a.docOps == nil {
		a.docOps = map[string]docOp{}
	}
	if prev, ok := a.docOps[key]; ok {
		how := "given with OperationID"
		if !prev.given {
			how = "made from its method and path"
		}
		if given {
			return refusalf("OperationID %q names the same method of a generated client as the operationId %q of the route registered at %s (%s): give each operation its own", id, prev.id, prev.where, how)
		}
		return refusalf("the operationId made from the method and path, %q, names the same method of a generated client as the operationId %q of the route registered at %s (%s): give this route its own with OperationID", id, prev.id, prev.where, how)
	}
	a.docOps[key] = docOp{id: id, given: given, where: where}
	return nil
}

// docOp is an operationId of the document and the route that has it.
type docOp struct {
	id, where string
	given     bool
}

// docScheme is one security scheme of the document: its name under components.securitySchemes
// and its entry there.
type docScheme struct {
	name string
	obj  map[string]any
}

// schemeName is the name of the security scheme of c in the document, added the first time a
// route uses it. Two Providers of one scheme share it (the realm is not in OpenAPI); an API key is
// a scheme per header or cookie. The Registration lock is held.
func (a *App) schemeName(c *credential) string {
	obj := c.object()
	for _, s := range a.docAuth {
		if reflect.DeepEqual(s.obj, obj) {
			return s.name
		}
	}
	clean := func(s string) string {
		return strings.Map(func(r rune) rune {
			if 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' || r == '-' || r == '_' || r == '.' {
				return r
			}
			return '_'
		}, s)
	}
	var name string
	switch c.typ {
	case "http":
		name = clean(c.scheme) + "Auth"
	case "apiKey":
		switch {
		case c.in == "cookie":
			name = "cookieAuth." + clean(c.name)
		case strings.EqualFold(c.name, defaultAPIKeyHeader):
			name = "apiKeyAuth"
		default:
			name = "apiKeyAuth." + clean(c.name)
		}
	default:
		name = c.typ
	}
	base := name
	for i := 2; slices.ContainsFunc(a.docAuth, func(s docScheme) bool { return s.name == name }); i++ {
		name = base + "." + strconv.Itoa(i)
	}
	a.docAuth = append(a.docAuth, docScheme{name: name, obj: obj})
	return name
}

// security is the operation's security: one Security Requirement for each way through the
// credentials the route asks for (ADR 0069). provs carries the route's requirement as one entry
// whose alternatives each name every credential that must be sent together; an alternative that
// names none is a request with no credential, the empty requirement. It is nil for a route that
// asks for no credential.
func (a *App) security(provs []*providerDef) []any {
	reqs := [][]string{{}}
	secured := false
	for _, d := range provs {
		if d.auth == nil {
			continue
		}
		secured = true
		var next [][]string
		for _, r := range reqs {
			for _, alt := range d.auth.alts {
				n := slices.Clone(r)
				for _, cr := range alt.creds {
					if name := a.schemeName(cr); !slices.Contains(n, name) {
						n = append(n, name)
					}
				}
				slices.Sort(n)
				if !slices.ContainsFunc(next, func(o []string) bool { return slices.Equal(o, n) }) {
					next = append(next, n)
				}
			}
		}
		reqs = next
	}
	if !secured {
		return nil
	}
	out := make([]any, len(reqs))
	for i, r := range reqs {
		m := map[string]any{}
		for _, name := range r {
			m[name] = []any{}
		}
		out[i] = m
	}
	return out
}

// addAnswers puts what middleware declared they may answer into the responses of an operation
// of method (ADR 0069): a 429 is the rate limit's answer with its headers, and a 503 a
// limit.Concurrency declared is the ServiceUnavailable answer with Retry-After, each replacing
// what the route said for that status; any other status is the plain problem+json answer, added
// when the route does not state that status already. An answer declared for some methods only
// (CSRF's, idempotency's) is added only to an operation of one of them.
func addAnswers(rs map[string]any, method string, answers []docAnswer) {
	for _, an := range answers {
		if an.writesOnly && safeMethod(method) || an.methods != nil && !slices.Contains(an.methods, method) {
			continue
		}
		key := strconv.Itoa(an.status)
		switch {
		case an.status == 429:
			rs[key] = map[string]any{"$ref": "#/components/responses/TooManyRequests"}
		case an.shed:
			rs[key] = map[string]any{"$ref": "#/components/responses/ServiceUnavailable"}
		default:
			if _, ok := rs[key]; !ok {
				rs[key] = map[string]any{"$ref": "#/components/responses/Error"}
			}
		}
	}
}

// safeMethod is a method CSRF lets through.
func safeMethod(m string) bool { return m == "GET" || m == "HEAD" || m == "OPTIONS" || m == "TRACE" }

// registerOpenAPI is the Registration of Router.OpenAPI, run by Check after every other route: the
// API document at path, for GET and HEAD, with the scoped options opts (ADR 0020, ADR 0102).
func registerOpenAPI(a *App, path string, info Info, opts []RouteOption, where string) error {
	label := "OpenAPI " + path
	fail := func(format string, args ...any) *RegistrationError {
		return &RegistrationError{msg: label + ": " + fmt.Sprintf(format, args...) + "\n\tregistered at " + where}
	}
	if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "{}?#") {
		return fail("the path must start with a slash and have no wildcard, query or fragment")
	}
	if msg := checkInfo(info); msg != "" {
		return fail("%s", msg)
	}
	info.Servers = slices.Clone(info.Servers)
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case a.docInfo != nil && a.docPath == "":
		return fail("the document has its Info from app.OpenAPIInfo (at %s) already, and r.OpenAPI gives it one too: keep one. Delete the OpenAPIInfo call to serve the document here, or delete this call if no route should serve it", a.docWhere)
	case a.docInfo != nil:
		return fail("the document is already served at %s (registered at %s)", a.docPath, a.docWhere)
	}
	rt, rerr := a.addRoute("GET", path, label, where)
	if rerr != nil {
		return rerr
	}
	a.methods["GET"] = true
	a.docInfo, a.docPath, a.docWhere = &info, path, where
	rt.serve = func(a *App, ex *engine.Exchange, _ *router.Params, _ context.Context, _ *Request) {
		doc, err := a.renderedDocument()
		if err != nil {
			a.internalError(ex, fmt.Errorf("the API document cannot be built: %w", err))
			return
		}
		r := ex.Respond(200)
		r.Header("Content-Type", "application/json")
		b := r.Body()
		*b = append(*b, doc...)
	}
	if err := a.eachBuiltin(rt, BuiltinOpenAPI, path, label, where, opts); err != nil {
		return err
	}
	return nil
}

// checkInfo says why info cannot head the API document, or "" (ADR 0020, ADR 0025). The path of
// r.OpenAPI and app.OpenAPIInfo both go through it.
func checkInfo(info Info) string {
	switch {
	case strings.TrimSpace(info.Title) == "":
		return "Info.Title is empty: OpenAPI requires a title"
	case strings.TrimSpace(info.Version) == "":
		return "Info.Version is empty: OpenAPI requires the version of the API (not of OpenAPI)"
	}
	for i, sv := range info.Servers {
		if msg := checkServerURL(sv.URL); msg != "" {
			return fmt.Sprintf("Info.Servers[%d].URL %q %s", i, sv.URL, msg)
		}
		for j := range i {
			if info.Servers[j].URL == sv.URL {
				return fmt.Sprintf("Info.Servers[%d].URL %q is given twice (also Servers[%d])", i, sv.URL, j)
			}
		}
	}
	return ""
}

// OpenAPIInfo gives the API document its Info and serves nothing: for a program that writes the
// document (OpenAPIDocument, bitetest.Document, `bites ts`) and has no route that should answer
// it. To serve the document, call Router.OpenAPI instead, which takes the Info itself; giving
// both is refused by Check. The Title is also the realm of a 401's challenge when
// Options.AuthRealm is empty. Info is checked at this call: an empty Title or Version, a Server
// URL that Info does not take, a second call and a call after Check panic.
func (a *App) OpenAPIInfo(info Info) {
	where := callerWhere()
	a.mustBeMade("OpenAPIInfo", where)
	fail := func(msg string) *RegistrationError {
		return &RegistrationError{msg: "app: OpenAPIInfo: " + msg + "\n\tregistered at " + where}
	}
	if msg := checkInfo(info); msg != "" {
		panic(fail(msg))
	}
	info.Servers = slices.Clone(info.Servers)
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case a.checked.Load():
		panic(&RegistrationError{msg: "app: OpenAPIInfo is called after Check, which has compiled every route already: call it before Check, ListenAndServe, Serve or bitetest.New\n\tregistered at " + where})
	case a.docInfo != nil:
		panic(fail("the document has its Info already (given at " + a.docWhere + "): call app.OpenAPIInfo once"))
	}
	a.docInfo, a.docWhere = &info, where
}

// documentLabel names, in a refusal about the whole document, the call that gave its Info.
func (a *App) documentLabel() string {
	if a.docPath == "" {
		return "app: OpenAPIInfo"
	}
	return "OpenAPI " + a.docPath
}

// OpenAPIDocument returns the bytes of the API document, the JSON that OpenAPI serves, without
// serving it: a test that compares the document with a file checked into the repository, or a
// program that writes it, calls this once the routes are added. The document takes its Info from
// Router.OpenAPI, or from OpenAPIInfo for an app that serves no document; with neither it is an
// error. It runs Check first and returns its RegistrationErrors, so no route is added after it.
// The returned slice is the caller's. A mistake that only the whole set of types shows (two types
// given one component name) is returned as an error here, where serving panics. It allocates, and
// is for a build step and a test, never a request.
func (a *App) OpenAPIDocument() ([]byte, error) {
	if err := a.Check(); err != nil {
		return nil, err
	}
	a.mu.Lock()
	hasInfo, label, where := a.docInfo != nil, a.documentLabel(), a.docWhere
	a.mu.Unlock()
	if !hasInfo {
		return nil, fmt.Errorf("bites: OpenAPIDocument is called, but the document has no Info: give it one with app.OpenAPIInfo(bites.Info{Title, Version}), which serves nothing, or serve the document with r.OpenAPI(path, info) on a Router")
	}
	doc, err := a.renderedDocument()
	if err != nil {
		return nil, fmt.Errorf("%s: the API document cannot be built: %w\n\tregistered at %s", label, err, where)
	}
	return slices.Clone(doc), nil
}

// checkServerURL says why u cannot be the URL of a Server in the document, or "" (ADR 0025).
func checkServerURL(u string) string {
	switch {
	case u == "":
		return "is empty: give the URL the API is served at, such as https://api.example.com or /api"
	case u == "/":
		return `is "/", which OpenAPI reads when servers is absent: leave Servers out`
	case strings.HasSuffix(u, "/"):
		return "ends with a slash, and every path of the document begins with one, so a client would ask for //...: drop the trailing slash"
	case strings.ContainsAny(u, "{}"):
		return "has a server variable, which is not supported: write the URL in full"
	case strings.ContainsAny(u, "?#"):
		return "has a query or a fragment: a server URL is scheme://host[:port][/path] or /path"
	}
	path := u
	if !strings.HasPrefix(u, "/") {
		scheme, rest, ok := strings.Cut(u, "://")
		if !ok || (!strings.EqualFold(scheme, "http") && !strings.EqualFold(scheme, "https")) {
			return "is neither an http or https URL nor a path that starts with a slash"
		}
		host := rest
		if i := strings.IndexByte(rest, '/'); i >= 0 {
			host, path = rest[:i], rest[i:]
		} else {
			path = ""
		}
		if !validHost(host) {
			return "has a host that is not a host name, an IPv4 address or a bracketed IPv6 address with an optional port (a userinfo or a space is refused)"
		}
	}
	if _, ok := cleanPrefix(path); !ok {
		return "has a path that is not an absolute path of RFC 3986 path characters with no empty, \".\" or \"..\" segment"
	}
	return ""
}

// registry is the schema generator of this app, made on first use. The Registration lock is held.
func (a *App) registry() *openapi.Registry {
	if a.api == nil {
		a.api = openapi.New(openapi.Options{
			Names:       a.naming,
			Formats:     a.formats,
			JSONSchemas: a.jsonSchemas,
			Files:       isFormFileType,
			FilesKey:    "bites.FormFile",
			Body: func(t reflect.Type) (reflect.Type, bool) {
				if isOwn(t, "Raw[") {
					return t.Field(0).Type, true
				}
				return nil, false
			},
			Descriptions: structDescriptions,
			DeprecatedFields: func(t reflect.Type) []string {
				return slices.Sorted(maps.Keys(structFieldMap(t, fieldDeprecated)))
			},
			CacheDescriptions: true,
			Namer: func(pkgPath, name string) string {
				if a.docInfo == nil || a.docInfo.SchemaName == nil {
					return ""
				}
				return a.docInfo.SchemaName(pkgPath, name)
			},
		})
	}
	return a.api
}

type (
	describerTypeIface  interface{ Descriptions() map[string]string }
	deprecatorTypeIface interface{ DeprecatedFields() []string }
)

var (
	describerType  = reflect.TypeFor[describerTypeIface]()
	deprecatorType = reflect.TypeFor[deprecatorTypeIface]()
)

// fieldDescriptions is the Descriptions method of a struct type, if it has one (ADR 0020): the
// descriptions of its fields by Go field name.
func fieldDescriptions(t reflect.Type) map[string]string {
	if t.Kind() != reflect.Struct || !reflect.PointerTo(t).Implements(describerType) {
		return nil
	}
	return reflect.New(t).Interface().(describerTypeIface).Descriptions()
}

// structDescriptions is the field descriptions of a struct the API document describes as an object:
// a JSON body, a response, or a struct inside one (ADR 0020). Each struct the codec inlines
// describes its own fields, found through nested embedding, and the outer struct's own method
// wins for a field both describe, as in a text section. Without this, two embedded structs that
// both had the method described nothing, because Go promotes neither.
func structDescriptions(t reflect.Type) map[string]string {
	return structFieldMap(t, fieldDescriptions)
}

// fieldDeprecated is the DeprecatedFields method of a struct type, if it has one (ADR 0020): the
// Go names of its deprecated fields, as a map so it is found through embedding as Descriptions is.
func fieldDeprecated(t reflect.Type) map[string]string {
	if t.Kind() != reflect.Struct || !reflect.PointerTo(t).Implements(deprecatorType) {
		return nil
	}
	d := reflect.New(t).Interface().(deprecatorTypeIface)
	out := map[string]string{}
	for _, n := range d.DeprecatedFields() {
		out[n] = ""
	}
	return out
}

// structFieldMap is structDescriptions for any per-field method: get reads the method of one type.
func structFieldMap(t reflect.Type, get func(reflect.Type) map[string]string) map[string]string {
	if t.Kind() != reflect.Struct {
		return nil
	}
	var merged map[string]string
	for i := range t.NumField() {
		f := t.Field(i)
		if !jsoncodec.Inlined(f) {
			continue
		}
		if sub := structFieldMap(f.Type, get); len(sub) > 0 {
			if merged == nil {
				merged = map[string]string{}
			}
			// Filed behind the embedded struct's name, so two structs with a field of one Go name
			// each describe their own.
			for k, v := range sub {
				merged[f.Name+"."+k] = v
			}
		}
	}
	own := declaredMap(t, get)
	if merged == nil {
		return own
	}
	maps.Copy(merged, own)
	return merged
}

// sectionDescriptions is sectionFieldMap for Descriptions.
func sectionDescriptions(s *textSection) (map[string]string, error) {
	return sectionFieldMap(s, fieldDescriptions, "Descriptions")
}

// sectionFieldMap is the field descriptions (or, with fieldDeprecated, the deprecated fields) of a
// Path, Query, Header or Cookie section, keyed by the field's Go path, read from the per-field
// method named method (ADR 0020). Each embedded struct's own Descriptions describes its own fields, and the section
// struct's own Descriptions is its view of the whole and wins over an embedded entry for the same
// field. A name that is not a field of the struct whose method names it is refused.
func sectionFieldMap(s *textSection, get func(reflect.Type) map[string]string, method string) (map[string]string, error) {
	var collect func(t reflect.Type, prefix string, label string) (map[string]string, error)
	collect = func(t reflect.Type, prefix, label string) (map[string]string, error) {
		fields := map[string][]string{} // the Go paths of the fields of each name under prefix
		var names []string
		for _, f := range s.fields {
			if rest, ok := strings.CutPrefix(f.goPath, prefix+"."); ok {
				n := lastName(rest)
				fields[n] = append(fields[n], f.goPath)
				names = append(names, n)
			}
		}
		merged := map[string]string{}
		for i := range t.NumField() {
			f := t.Field(i)
			if !f.Anonymous || f.Type.Kind() != reflect.Struct {
				continue
			}
			if k, _, _, _ := wire.PresenceOf(f.Type); k != wire.None {
				continue
			}
			if s.goPath == typeLabel(s.typ) && !holdsSources(f.Type) {
				continue // an Input's embedded provided type: its fields are not parameters
			}
			sub, err := collect(f.Type, prefix+"."+f.Name, typeLabel(f.Type))
			if err != nil {
				return nil, err
			}
			maps.Copy(merged, sub) // keyed by Go path, so two siblings never describe one field
		}
		var own map[string]string
		if t.Kind() == reflect.Struct {
			own = declaredMap(t, get)
		}
		for _, k := range sortedKeys(own) {
			if len(fields[k]) == 0 {
				if _, other := t.FieldByName(k); other {
					continue // a field of the Input read from another source, or its Body
				}
				if head, _, dotted := strings.Cut(k, "."); dotted && t == s.typ && (head == "Body" || head == "Form") {
					continue // a field of an anonymous Body or Form, which inputSectionDocs reads and checks
				}
				hint := ""
				if strings.Contains(k, ".") {
					hint = "; a name with a dot is Body.<field> or Form.<field>, a field of an anonymous Body or Form struct"
				}
				return nil, refusalf("%s.%s names %s, which is not a field of %s (its fields: %s)%s", label, method, k, typeLabel(t), strings.Join(names, ", "), hint)
			}
			for _, p := range fields[k] {
				merged[p] = own[k]
			}
		}
		return merged, nil
	}
	label := sectionLabel(s)
	return collect(s.typ, label, label)
}

// docPath turns a route pattern into an OpenAPI path template and its shape, the template with
// the wildcard names taken out: OpenAPI treats two templates of one shape as the same path.
func docPath(p string) (template, shape string) {
	var t, s strings.Builder
	for {
		i := strings.IndexByte(p, '{')
		if i < 0 {
			t.WriteString(p)
			s.WriteString(p)
			break
		}
		j := strings.IndexByte(p[i:], '}')
		if j < 0 {
			t.WriteString(p)
			s.WriteString(p)
			break
		}
		t.WriteString(p[:i])
		s.WriteString(p[:i])
		if name := p[i+1 : i+j]; name != "$" {
			t.WriteString("{" + strings.TrimSuffix(name, "...") + "}")
			s.WriteString("{}")
		}
		p = p[i+j+1:]
	}
	if t.Len() == 0 {
		return "/", "/"
	}
	return t.String(), s.String()
}

var docMethods = map[string]bool{"GET": true, "PUT": true, "POST": true, "DELETE": true, "OPTIONS": true, "HEAD": true, "PATCH": true, "TRACE": true}

type docShape struct {
	template string
	where    string
}

type docRouteKey struct {
	method   string
	template string
}

var (
	refRespError        = map[string]any{"$ref": "#/components/responses/Error"}
	refRespInvalidInput = map[string]any{"$ref": "#/components/responses/InvalidInput"}
	refRespUnauthorized = map[string]any{"$ref": "#/components/responses/Unauthorized"}
	refRespTooMany      = map[string]any{"$ref": "#/components/responses/TooManyRequests"}

	schemaString  = map[string]any{"type": "string"}
	schemaBool    = map[string]any{"type": "boolean"}
	schemaInt32   = map[string]any{"type": "integer", "format": "int32"}
	schemaInt64   = map[string]any{"type": "integer", "format": "int64"}
	schemaFloat32 = map[string]any{"type": "number", "format": "float"}
	schemaFloat64 = map[string]any{"type": "number", "format": "double"}
)

// builtinTextSchema returns a shared read-only schema for unruled Go builtin scalar types.
func builtinTextSchema(t reflect.Type) map[string]any {
	if t.PkgPath() != "" {
		return nil
	}
	switch t.Kind() {
	case reflect.String:
		return schemaString
	case reflect.Bool:
		return schemaBool
	case reflect.Int32:
		return schemaInt32
	case reflect.Int, reflect.Int64:
		return schemaInt64
	case reflect.Float32:
		return schemaFloat32
	case reflect.Float64:
		return schemaFloat64
	}
	return nil
}

// checkShape refuses a route the document cannot hold: one path template that differs from an
// earlier one only in its wildcard names, or one operation twice.
func (a *App) checkShape(method, full, where string) error {
	if !docMethods[method] {
		return nil
	}
	template, shape := docPath(full)
	if a.docTemplates == nil {
		a.docTemplates = map[string]docShape{}
		a.docRoutes = map[docRouteKey]string{}
	}
	if prev, ok := a.docTemplates[shape]; ok {
		if prev.template != template {
			return refusalf("the API document would hold %s and %s as two paths, but OpenAPI treats paths that differ only in the names of their wildcards as one: use the same wildcard names in both (the other is registered at %s)", template, prev.template, prev.where)
		}
	} else {
		a.docTemplates[shape] = docShape{template: template, where: where}
	}
	rk := docRouteKey{method: method, template: template}
	if prev, ok := a.docRoutes[rk]; ok {
		return refusalf("the API document would hold %s %s twice: the route registered at %s already describes it", method, template, prev)
	}
	a.docRoutes[rk] = where
	return nil
}

// describeRoute builds the record of a route from the types and plans it was compiled from. It
// returns nil for a method the document has no name for.
func (a *App) describeRoute(method, full, where string, inT reflect.Type, in *inputPlan, outT reflect.Type, out *outPlan, cfg *routeConfig, provs []*providerDef, provSecs []*textSection) (*routeDoc, error) {
	if !docMethods[method] {
		return nil, nil
	}
	reg := a.registry()
	template, _ := docPath(full)
	id := cfg.operationID
	if id == "" {
		id = operationID(method, template)
	}
	if err := a.checkOperationID(id, cfg.operationID != "", where); err != nil {
		return nil, err
	}
	op := map[string]any{"operationId": id}
	if cfg.summary != "" {
		op["summary"] = cfg.summary
	}
	if cfg.description != "" {
		op["description"] = cfg.description
	}
	if len(cfg.tags) > 0 {
		op["tags"] = toAny(cfg.tags)
	}
	if cfg.deprecated {
		op["deprecated"] = true
	}
	var params []any
	for _, sec := range []struct {
		s  *textSection
		in string
	}{{in.path, "path"}, {in.query, "query"}, {in.header, "header"}, {in.cookie, "cookie"}} {
		ps, err := a.parameters(reg, sec.s, sec.in)
		if err != nil {
			return nil, err
		}
		params = append(params, ps...)
	}
	// The headers and cookies the route's Providers read are its parameters too; one the Input
	// also reads is stated once.
	for _, s := range provSecs {
		in := secNames[s.kind]
		ps, err := a.parameters(reg, s, in)
		if err != nil {
			return nil, err
		}
		for _, p := range ps {
			if q := sameParameter(params, p); q != nil {
				if p.(map[string]any)["required"] == true {
					q["required"] = true // the Provider needs it, whatever the Input says
				}
				continue
			}
			params = append(params, p)
		}
	}
	// A wildcard of the route's group prefix that neither the Input nor a Provider reads is still a
	// parameter of the operation (ADR 0023): the path says it, so the document does.
	if in.path == nil || slices.Contains(in.path.pathMap, -1) {
		for _, name := range patternParams(full) {
			p := map[string]any{"name": name, "in": "path", "required": true, "schema": schemaString}
			if sameParameter(params, p) == nil {
				params = append(params, p)
			}
		}
	}
	if cfg.signer != nil {
		// SignedURL (ADR 0101): the two parameters seal.Signer.SignURL adds, which the route needs whatever
		// its Input reads, unless another policy of an AnyOf may let the request through without them.
		for _, name := range []string{coreapi.SignExpiresParam, coreapi.SignSignatureParam} {
			desc := "The moment the URL stops working, in Unix seconds, added by seal.Signer.SignURL."
			if name == coreapi.SignSignatureParam {
				desc = "The signature of the method, path, query and expiry, added by seal.Signer.SignURL."
			}
			params = append(params, map[string]any{"name": name, "in": "query", "required": !cfg.signerOptional, "description": desc, "schema": map[string]any{"type": "string"}})
		}
	}
	for _, dh := range declaredHeaders(cfg.mw) {
		if dh.writesOnly && safeMethod(method) || dh.methods != nil && !slices.Contains(dh.methods, method) {
			continue
		}
		schema := map[string]any{"type": "string", "minLength": 1}
		if dh.param.MaxLength > 0 {
			schema["maxLength"] = dh.param.MaxLength
		}
		p := map[string]any{"name": dh.param.Name, "in": "header", "required": dh.param.Required, "schema": schema}
		if dh.param.Description != "" {
			p["description"] = dh.param.Description
		}
		if q := sameParameter(params, p); q != nil {
			if dh.param.Required {
				q["required"] = true
			}
			continue
		}
		params = append(params, p)
	}
	if len(params) > 0 {
		op["parameters"] = params
	}
	bodyDocs, formDocs, err := inputSectionDocs(inT)
	if err != nil {
		return nil, err
	}
	if in.body != nil {
		section, docs := "Body", bodyDocs
		if in.body.kind == bodyForm || in.body.kind == bodyMultipart {
			section, docs = "Form", formDocs
		}
		bt, _ := inT.FieldByName(section)
		rb, err := a.requestBody(reg, in.body, bodyValueType(bt.Type), inT, cfg.unknown, docs)
		if err != nil {
			return nil, err
		}
		// The comment of the Body or Form field itself, which bites-doc writes under its name.
		if text := declaredMap(inT, fieldDescriptions)[section]; text != "" {
			rb["description"] = text
		}
		op["requestBody"] = rb
	}
	var responses map[string]any
	if out == nil {
		// A WebSocket route (ADR 0020): the upgrade, and the refusals of a handshake (ADR 0046).
		responses = map[string]any{
			"101": map[string]any{"description": "Switching Protocols: the connection is now a WebSocket, whose messages x-websocket describes."},
			"400": map[string]any{"$ref": "#/components/responses/Error"},
			"403": map[string]any{"$ref": "#/components/responses/Error"},
			"426": map[string]any{"$ref": "#/components/responses/Error"},
		}
	} else {
		var err error
		if responses, err = a.responses(reg, outT, out); err != nil {
			return nil, err
		}
	}
	statedValidators(responses, method, in, out)
	hasInput := in.path != nil || in.query != nil || in.header != nil || in.cookie != nil || in.body != nil || in.validates || len(provSecs) > 0
	if hasInput {
		responses["400"] = refRespInvalidInput
	}
	if in.body != nil {
		responses["413"] = refRespError
		if in.body.kind != bodyReader && in.body.kind != bodyBytes {
			responses["415"] = refRespError
		}
	}
	// The credentials the route's Providers read (ADR 0069).
	if sec := a.security(provs); sec != nil {
		op["security"] = sec
		responses["401"] = refRespUnauthorized
		if _, ok := responses["400"]; !ok {
			responses["400"] = refRespError
		}
	}
	if cfg.signer != nil {
		responses["401"] = refRespUnauthorized
		responses["403"] = refRespError
	}
	if err := a.statedAnswers(reg, responses, cfg); err != nil {
		return nil, err
	}
	// The error statuses with members (ErrorStatus[T]) come first, so a status the framework
	// already answers on the route is refused rather than quietly replaced. Status 400 is the
	// exception on an HTTP route: the handler may declare typed 400 members alongside the
	// framework's validation 400, described together as anyOf.
	for _, te := range cfg.typedErrors {
		key := strconv.Itoa(te.status)
		_, exists := responses[key]
		if exists && (te.status != 400 || out == nil) {
			return nil, refusalf("ErrorStatus[%s](%d): the framework already answers %d on this route with a shape of its own, so the document cannot state members for it: use a status the handler decides, such as 409 or 422", typeLabel(te.typ), te.status, te.status)
		}
		if te.status == 503 && sheds(declaredAnswers(cfg.mw), method) {
			return nil, shedError(te.typ)
		}
		r, err := a.typedErrorResponse(reg, method, full, te, exists && te.status == 400)
		if err != nil {
			return nil, err
		}
		responses[key] = r
	}
	// A route with a policy answers 403 when one says no (ADR 0102). It comes after ErrorStatus,
	// since the policy's error is the application's own and ErrorStatus may state its members.
	if len(cfg.policies) > 0 {
		if _, ok := responses["403"]; !ok {
			responses["403"] = refRespError
		}
	}
	// The error statuses the route says its handler returns (ErrorStatuses). A 429 is the
	// rate limit's answer, with its headers, since limit.Rate.Allow in a Provider sends it.
	for _, st := range cfg.errorStatuses {
		if _, ok := responses[strconv.Itoa(st)]; !ok {
			if st == 429 {
				responses[strconv.Itoa(st)] = refRespTooMany
			} else {
				responses[strconv.Itoa(st)] = refRespError
			}
		}
	}
	responses["default"] = refRespError
	op["responses"] = responses
	rd := &routeDoc{method: method, path: template, op: op, tags: cfg.tags, readsBody: in.body != nil}
	for _, eb := range cfg.errorBodies {
		b, err := a.errorBodySchema(reg, eb)
		if err != nil {
			return nil, err
		}
		rd.errorBodies = append(rd.errorBodies, b)
	}
	for _, te := range cfg.typedErrors {
		if te.status == 503 {
			rd.shedConflict = te.typ
		}
	}
	rd.answers = declaredAnswers(cfg.mw)
	return rd, nil
}

// sameParameter returns the parameter of params with p's name in p's place, or nil.
func sameParameter(params []any, p any) map[string]any {
	pm, _ := p.(map[string]any)
	for _, q := range params {
		qm, _ := q.(map[string]any)
		if qm == nil || pm == nil || qm["in"] != pm["in"] {
			continue
		}
		// Only a header's name ignores case; {id} and {ID}, sid and SID are two parameters.
		have, want := fmt.Sprint(qm["name"]), fmt.Sprint(pm["name"])
		if have == want || pm["in"] == "header" && strings.EqualFold(have, want) {
			return qm
		}
	}
	return nil
}

func toAny(ss []string) []any {
	out := make([]any, len(ss))
	for i, s := range ss {
		out[i] = s
	}
	return out
}

// parameters lists the fields of a text section as OpenAPI parameters. A field a Provider fills is
// not in a section, so it is not a parameter.
func (a *App) parameters(reg *openapi.Registry, s *textSection, in string) ([]any, error) {
	if s == nil || len(s.fields) == 0 { // the empty query section of a route that takes no query is no parameter
		return nil, nil
	}
	descs, err := sectionDescriptions(s)
	if err != nil {
		return nil, err
	}
	deprecated, err := sectionFieldMap(s, fieldDeprecated, "DeprecatedFields")
	if err != nil {
		return nil, err
	}
	out := make([]any, 0, len(s.fields))
	for _, f := range s.fields {
		var schema any
		if f.mapT != nil {
			ms, err := a.mapSchema(reg, &f)
			if err != nil {
				return nil, err
			}
			schema = ms
		} else if f.ifMatch {
			// The whole header is one string of entity-tags (ADR 0089).
			schema = map[string]any{"type": "string"}
		} else if f.list >= 0 || f.csv {
			// A CSV is an array in the document whatever its wire form: the style says how it is sent.
			items, err := a.textSchema(reg, f.typ.Elem())
			if err != nil {
				return nil, err
			}
			ls, err := a.withRules(reg, map[string]any{"type": "array", "items": items}, &f, f.typ)
			if err != nil {
				return nil, err
			}
			schema = ls
		} else if !f.rules.Checks() && !f.rules.HasExample && !f.hasDef {
			if bs := builtinTextSchema(f.typ); bs != nil {
				schema = bs
			} else {
				ts, err := a.textSchema(reg, f.typ)
				if err != nil {
					return nil, err
				}
				schema = ts
			}
		} else {
			ts, err := a.textSchema(reg, f.typ)
			if err != nil {
				return nil, err
			}
			if ts, err = a.withRules(reg, ts, &f, f.typ); err != nil {
				return nil, err
			}
			schema = ts
		}
		if f.hasDef {
			schema = withDefault(schema, f)
		}
		p := map[string]any{"name": f.wire, "in": in, "required": f.required || in == "path", "schema": schema}
		if f.mapT != nil {
			// The members are sent as filter[name]=x, one pair each (OpenAPI deepObject).
			p["style"], p["explode"] = "deepObject", true
		}
		if f.csv {
			// A header's array is always simple and comma-separated; the style names it for a query only.
			if in == "query" {
				p["style"], p["explode"] = "form", false
			} else {
				p["style"] = "simple"
			}
		}
		if f.ifMatch {
			p["description"] = "The ETag of the version the change is made to: * or entity-tags separated by commas. The change is refused with a 428 when it is missing and a 412 when the record is no longer that version."
		}
		if d, ok := descs[f.goPath]; ok {
			p["description"] = d
		}
		if _, ok := deprecated[f.goPath]; ok {
			p["deprecated"] = true
		}
		out = append(out, p)
	}
	return out, nil
}

// withRules states a text field's rule tags beside its schema (ADR 0021); an example its own
// rules refuse is a refusal naming the field.
func (a *App) withRules(reg *openapi.Registry, s map[string]any, f *textField, t reflect.Type) (map[string]any, error) {
	out, err := reg.WithRules(s, f.goPath, t, &f.rules, openapi.Request, true)
	if err != nil {
		return nil, refusalf("the API description cannot describe %v", err)
	}
	return out, nil
}

// mapSchema is the schema of a map in a Query: an object whose members are V, with the key's own
// schema as propertyNames when the key type says more than "a string", and the bound on the
// number of members (ADR 0042).
func (a *App) mapSchema(reg *openapi.Registry, f *textField) (map[string]any, error) {
	vs, err := a.textSchema(reg, f.valT)
	if err != nil {
		return nil, err
	}
	if f.rules.Elem != nil {
		if vs, err = reg.WithRules(vs, f.goPath, f.valT, f.rules.Elem, openapi.Request, true); err != nil {
			return nil, refusalf("the API description cannot describe %v", err)
		}
	}
	s := map[string]any{"type": "object", "additionalProperties": vs}
	if f.keyT != reflect.TypeFor[string]() {
		ks, err := a.textSchema(reg, f.keyT)
		if err != nil {
			return nil, err
		}
		s["propertyNames"] = ks
	}
	if f.members.Min > 0 {
		s["minProperties"] = f.members.Min
	}
	if f.members.Max != math.MaxInt {
		s["maxProperties"] = f.members.Max
	}
	return s, nil
}

// withDefault is schema with the field's default beside its type (ADR 0041), in the JSON type the
// schema declares: 50 for an integer, "risk" for a string. The schema may be shared, so it is copied.
func withDefault(schema any, f textField) any {
	m, ok := schema.(map[string]any)
	if !ok {
		return schema
	}
	m = maps.Clone(m)
	v := f.defVal
	var val any = f.def
	switch m["type"] {
	case "integer":
		switch v.Kind() {
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			val = v.Int()
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			val = v.Uint()
		}
	case "number":
		if v.CanFloat() {
			val = v.Float()
		}
	case "boolean":
		if v.Kind() == reflect.Bool {
			val = v.Bool()
		}
	}
	m["default"] = val
	return m
}

// sectionLabel is "GetUser.Query", the section's name as a message gives it.
func sectionLabel(s *textSection) string {
	if s.goPath != "" {
		return s.goPath
	}
	return typeLabel(s.typ)
}

func lastName(goPath string) string {
	if i := strings.LastIndexByte(goPath, '.'); i >= 0 {
		return goPath[i+1:]
	}
	return goPath
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// textSchema is the schema of one text value. A type text decodes but the JSON schema generator
// cannot describe is documented as a string, which is what it is on the wire.
// An example tag its field's own rules refuse is the one error returned: it is a mistake of the
// application, and the document would state a value no client could send.
func (a *App) textSchema(reg *openapi.Registry, t reflect.Type) (map[string]any, error) {
	s, err := reg.Schema(t, openapi.Request)
	if err != nil {
		var ee *openapi.ExampleError
		if errors.As(err, &ee) {
			return nil, refusalf("the API description cannot describe %s: %v", typeLabel(t), err)
		}
		return map[string]any{"type": "string"}, nil
	}
	return s, nil
}

// requestBody describes the Body or Form section by the way its type is read (ADR 0044).
func (a *App) requestBody(reg *openapi.Registry, b *bodyPlan, t, input reflect.Type, unknown bool, docs *openapi.SectionDocs) (map[string]any, error) {
	mode := openapi.Request
	if unknown {
		mode = openapi.RequestOpen
	}
	var content map[string]any
	switch {
	case b.xdec != nil:
		xt := t
		if isOwn(xt, "Raw[") {
			xt = xt.Field(0).Type
		}
		s, err := reg.XMLBodySchema(xt, mode, docs)
		if err != nil {
			return nil, sectionRefusal("Body", input, err)
		}
		content = map[string]any{openapi.MediaXML: map[string]any{"schema": s}}
		return map[string]any{"required": !b.opt, "content": content}, nil
	}
	switch b.kind {
	case bodyBytes:
		content = map[string]any{"*/*": map[string]any{}}
	case bodyReader:
		content = map[string]any{"*/*": map[string]any{"schema": map[string]any{"type": "string", "format": "binary"}}}
	case bodyUpload:
		content = map[string]any{"multipart/form-data": map[string]any{"schema": map[string]any{"type": "object"}}}
	case bodyMultipart:
		// A file is a string with format binary (OpenAPI 3.1), which the registry knows through
		// Options.Files; an Opt of one and a list of them are described as they are for text.
		s, err := reg.FormSchema(t, mode, input, docs)
		if err != nil {
			return nil, sectionRefusal("Form", input, err)
		}
		entry := map[string]any{"schema": s}
		enc := map[string]any{}
		for i := range b.form.fields {
			if f := &b.form.fields[i]; f.file != nil && f.file.accept != nil {
				enc[f.wire] = map[string]any{"contentType": strings.Join(f.file.accept, ", ")}
			}
		}
		if len(enc) > 0 {
			entry["encoding"] = enc
		}
		content = map[string]any{openapi.MediaMultipart: entry}
	case bodyForm:
		s, err := reg.FormSchema(t, mode, input, docs)
		if err != nil {
			var dk *openapi.DocKeyError
			if errors.As(err, &dk) {
				return nil, sectionRefusal("Form", input, err)
			}
			var de *openapi.DescriptionError
			var ee *openapi.ExampleError
			if asDescription(err, &de) || errors.As(err, &ee) {
				return nil, refusalf("the API description cannot describe the Form: %v", err)
			}
			s = map[string]any{"type": "object"}
		}
		content = map[string]any{openapi.MediaForm: map[string]any{"schema": s}}
	default:
		s, err := reg.BodySchema(t, mode, input, docs)
		if err != nil {
			return nil, sectionRefusal("Body", input, err)
		}
		if b.rules.Checks() {
			// The Body field's own rules (a count of a list Body) are stated beside its schema.
			if s, err = reg.WithRules(s, "Body", t, &b.rules, mode, false); err != nil {
				return nil, refusalf("the API description cannot describe the Body: %v", err)
			}
		}
		content = map[string]any{openapi.MediaJSON: map[string]any{"schema": s}}
	}
	return map[string]any{"required": !b.opt, "content": content}, nil
}

// sectionRefusal is the refusal of a Body or a Form the document cannot describe: the key of the
// Input's Descriptions or DeprecatedFields that names no field of an anonymous struct, else what
// the registry said.
func sectionRefusal(section string, input reflect.Type, err error) error {
	var dk *openapi.DocKeyError
	if errors.As(err, &dk) {
		fields := make([]string, len(dk.Fields))
		for i, f := range dk.Fields {
			fields[i] = section + "." + f
		}
		return refusalf("%s.%s names %s.%s, which is not a field of the anonymous %s struct on the wire (its fields: %s)", typeLabel(input), dk.Method, section, dk.Key, section, strings.Join(fields, ", "))
	}
	return refusalf("the API description cannot describe the %s: %v", section, err)
}

// inputSectionDocs reads the keys of the Input's own Descriptions and DeprecatedFields that no text
// section reads (ADR 0020): a field of the Input, which a text section or the Body already reads or
// which is the Body itself, and Body.Title or Form.Inner.N, the dotted name of a field of an
// anonymous Body or Form struct, which has no type to carry a method of its own. It returns the
// docs of the two sections, and refuses a key that is neither, so none is dropped in silence.
func inputSectionDocs(inT reflect.Type) (body, form *openapi.SectionDocs, err error) {
	if inT.Kind() != reflect.Struct {
		return nil, nil, nil
	}
	descs := declaredMap(inT, fieldDescriptions)
	deps := declaredMap(inT, fieldDeprecated)
	if len(descs) == 0 && len(deps) == 0 {
		return nil, nil, nil
	}
	docs := map[string]*openapi.SectionDocs{}
	for _, m := range []struct {
		name string
		vals map[string]string
		add  func(d *openapi.SectionDocs, k, v string)
	}{
		{"Descriptions", descs, func(d *openapi.SectionDocs, k, v string) {
			if d.Descriptions == nil {
				d.Descriptions = map[string]string{}
			}
			d.Descriptions[k] = v
		}},
		{"DeprecatedFields", deps, func(d *openapi.SectionDocs, k, v string) {
			if d.Deprecated == nil {
				d.Deprecated = map[string]bool{}
			}
			d.Deprecated[k] = true
		}},
	} {
		if len(m.vals) == 0 {
			continue
		}
		for _, k := range keysOf(m.vals) {
			head, rest, dotted := strings.Cut(k, ".")
			if !dotted {
				if _, ok := inT.FieldByName(k); !ok {
					return nil, nil, refusalf("%s.%s names %s, which is not a field of %s (its fields: %s)", typeLabel(inT), m.name, k, typeLabel(inT), strings.Join(fieldNamesOf(inT), ", "))
				}
				continue
			}
			sf, ok := inT.FieldByName(head)
			if !ok || (head != "Body" && head != "Form") {
				return nil, nil, refusalf("%s.%s names %s, which is not a field of %s: a name with a dot is Body.<field> or Form.<field>, a field of an anonymous Body or Form struct", typeLabel(inT), m.name, k, typeLabel(inT))
			}
			if bt := bodyValueType(sf.Type); bt.Kind() != reflect.Struct || bt.Name() != "" {
				return nil, nil, refusalf("%s.%s names %s, but the %s of %s is %s, which is not an anonymous struct: a named type describes its own fields (write the comment on the field of %s), and %s has no fields of its own", typeLabel(inT), m.name, k, head, typeLabel(inT), typeLabel(sf.Type), typeLabel(bodyValueType(sf.Type)), head)
			}
			d := docs[head]
			if d == nil {
				d = &openapi.SectionDocs{}
				docs[head] = d
			}
			m.add(d, rest, m.vals[k])
		}
	}
	return docs["Body"], docs["Form"], nil
}

func keysOf(m map[string]string) []string { return slices.Sorted(maps.Keys(m)) }

// fieldNamesOf is the Go names of the fields of a struct, for a refusal that lists them.
func fieldNamesOf(t reflect.Type) []string {
	var out []string
	for i := range t.NumField() {
		out = append(out, t.Field(i).Name)
	}
	return out
}

// bodyValueType is the type a Body section's value is read as: T for an Opt[T] Body, which may be
// absent, and the field's type otherwise.
func bodyValueType(t reflect.Type) reflect.Type {
	if k, elem, _, _ := wire.PresenceOf(t); k == wire.Optional {
		return elem
	}
	return t
}

func asDescription(err error, target **openapi.DescriptionError) bool {
	for err != nil {
		if de, ok := err.(*openapi.DescriptionError); ok {
			*target = de
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

// answer is one success response of a route.
type answer struct {
	status  int
	media   string // empty when the response has no body
	schema  map[string]any
	headers []string
	item    map[string]any // Events[T]: one event, as the x-itemSchema of its media type
}

// responses describes what the route answers on success: one status for a plain value or a
// wrapper, one for each type a route that returns an interface declared, one for each variant of
// a OneOf.
func (a *App) responses(reg *openapi.Registry, t reflect.Type, p *outPlan) (map[string]any, error) {
	var answers []answer
	if p.dynamic {
		for _, v := range p.variants {
			as, err := a.answersOf(reg, v.t, v.plan)
			if err != nil {
				return nil, err
			}
			answers = append(answers, as...)
		}
	} else if p.alts != nil {
		for _, al := range p.alts {
			as, err := a.answersOf(reg, al.t, al.plan)
			if err != nil {
				return nil, err
			}
			answers = append(answers, as...)
		}
	} else {
		as, err := a.answersOf(reg, t, p)
		if err != nil {
			return nil, err
		}
		answers = as
	}
	if len(answers) == 1 && len(answers[0].headers) == 0 {
		an := answers[0]
		r := map[string]any{"description": engine.StatusText(an.status)}
		if an.media != "" {
			var mt map[string]any
			if an.schema == nil {
				mt = map[string]any{}
			} else {
				mt = map[string]any{"schema": an.schema}
			}
			if an.item != nil {
				mt["x-itemSchema"] = an.item
			}
			r["content"] = map[string]any{an.media: mt}
		}
		return map[string]any{strconv.Itoa(an.status): r}, nil
	}
	type bucket struct {
		media   []string
		schemas map[string][]any
		headers []string
		items   map[string][]any // the x-itemSchema of each media type, from Events[T]
		bare    map[string]bool  // a media type an answer gave no item for: then none is stated
	}
	byStatus := map[int]*bucket{}
	for _, an := range answers {
		b := byStatus[an.status]
		if b == nil {
			b = &bucket{schemas: map[string][]any{}, items: map[string][]any{}, bare: map[string]bool{}}
			byStatus[an.status] = b
		}
		for _, h := range an.headers {
			if !slices.Contains(b.headers, h) {
				b.headers = append(b.headers, h)
			}
		}
		if an.media == "" {
			continue
		}
		if _, seen := b.schemas[an.media]; !seen {
			b.media = append(b.media, an.media)
		}
		var sv any
		if an.schema != nil {
			sv = an.schema
		}
		dup := false
		for _, s := range b.schemas[an.media] {
			dup = dup || reflect.DeepEqual(s, sv)
		}
		if !dup {
			b.schemas[an.media] = append(b.schemas[an.media], sv)
		}
		if an.item == nil {
			b.bare[an.media] = true
		} else if !slices.ContainsFunc(b.items[an.media], func(it any) bool { return reflect.DeepEqual(it, an.item) }) {
			b.items[an.media] = append(b.items[an.media], an.item)
		}
	}
	out := map[string]any{}
	for status, b := range byStatus {
		r := map[string]any{"description": engine.StatusText(status)}
		key := strconv.Itoa(status)
		if len(b.media) > 0 {
			content := map[string]any{}
			for _, m := range b.media {
				ss := b.schemas[m]
				hasNil := false
				for _, s := range ss {
					if s == nil {
						hasNil = true
						break
					}
				}
				var mt map[string]any
				switch {
				case hasNil:
					mt = map[string]any{}
				case len(ss) == 1:
					mt = map[string]any{"schema": ss[0]}
				default:
					mt = map[string]any{"schema": map[string]any{"oneOf": ss}}
				}
				switch its := b.items[m]; {
				case b.bare[m] || len(its) == 0:
				case len(its) == 1:
					mt["x-itemSchema"] = its[0]
				default:
					mt["x-itemSchema"] = map[string]any{"oneOf": its}
				}
				content[m] = mt
			}
			r["content"] = content
		}
		if len(b.headers) > 0 {
			sort.Strings(b.headers)
			hs := map[string]any{}
			for _, h := range b.headers {
				hd := map[string]any{"schema": map[string]any{"type": "string"}}
				switch {
				case status == 201 && h == "Location":
					// A Created sends Location when the handler gives one (ADR 0013).
					hd["description"] = "The URL of the created resource, when the answer says."
				case (status == 303 || status == 307 || status == 308) && h == "Location":
					// A redirect with no Location is a logged 500.
					hd["required"] = true
				case status == 202 && h == "Location":
					// An Accepted sends Location when the handler gives one.
					hd["description"] = "Where to ask how the accepted work is going, when the answer says."
				}
				hs[h] = hd
			}
			r["headers"] = hs
		}
		out[key] = r
	}
	if _, ok := byStatus[206]; ok {
		// Only a File answers 206; it also refuses a failed precondition and a range it cannot serve.
		out["412"] = map[string]any{"$ref": "#/components/responses/Error"}
		out["416"] = map[string]any{"$ref": "#/components/responses/Error"}
	}
	return out, nil
}

// answersOf is the success responses of one output type with its plan (ADR 0013, ADR 0043,
// ADR 0030). A header or cookie a handler sets at run time is not in the document: the types do
// not say which.
func (a *App) answersOf(reg *openapi.Registry, t reflect.Type, p *outPlan) ([]answer, error) {
	body := func(bt reflect.Type) (map[string]any, error) {
		s, err := reg.Schema(bt, openapi.Response)
		if err != nil {
			return nil, refusalf("the API description cannot describe the response %s: %v", typeLabel(bt), err)
		}
		return s, nil
	}
	xmlBody := func(bt reflect.Type) (map[string]any, error) {
		s, err := reg.XMLSchema(bt, openapi.Response)
		if err != nil {
			return nil, refusalf("the API description cannot describe the response %s: %v", typeLabel(bt), err)
		}
		return s, nil
	}
	if p.wk == wrapNone && t.Kind() == reflect.Pointer {
		// A handler's nil pointer is a 500, so the answer is never null (outplan.write).
		if _, ok := a.jsonSchemas[t]; !ok {
			t = t.Elem()
		}
	}
	wrapped := func(status int, headers ...string) ([]answer, error) {
		f, _ := t.FieldByName("Body")
		if p.xenc != nil {
			s, err := xmlBody(f.Type)
			if err != nil {
				return nil, err
			}
			return []answer{{status: status, media: openapi.MediaXML, schema: s, headers: headers}}, nil
		}
		s, err := body(f.Type)
		if err != nil {
			return nil, err
		}
		return []answer{{status: status, media: openapi.MediaJSON, schema: s, headers: headers}}, nil
	}
	switch p.wk {
	case wrapNone:
		if p.xenc != nil {
			s, err := xmlBody(t)
			if err != nil {
				return nil, err
			}
			return []answer{{status: 200, media: openapi.MediaXML, schema: s}}, nil
		}
		s, err := body(t)
		if err != nil {
			return nil, err
		}
		return []answer{{status: 200, media: openapi.MediaJSON, schema: s}}, nil
	case wrapOK:
		return wrapped(200)
	case wrapCreated:
		return wrapped(201, "Location")
	case wrapAccepted:
		return wrapped(202, "Location")
	case wrapNoContent:
		return []answer{{status: 204}}, nil
	case wrapNotModified:
		return []answer{{status: 304}}, nil
	case wrapSeeOther:
		return []answer{{status: 303, headers: []string{"Location"}}}, nil
	case wrapRedirect:
		return []answer{{status: 307, headers: []string{"Location"}}}, nil
	case wrapRedirectPermanent:
		return []answer{{status: 308, headers: []string{"Location"}}}, nil
	case wrapText:
		return []answer{{status: 200, media: "text/plain", schema: map[string]any{"type": "string"}}}, nil
	case wrapEvents:
		// OpenAPI 3.1 has no keyword for the items of a stream; 3.2's itemSchema is stated under
		// the extension x-itemSchema, in the shape 3.2 gives an event, with T's JSON as its data.
		// An Events[string] sends each string as the text it is, so its data is no JSON document.
		data := map[string]any{"type": "string"}
		if et := p.events.eventType(); et != reflect.TypeFor[string]() {
			s, err := body(et)
			if err != nil {
				return nil, err
			}
			data["contentMediaType"], data["contentSchema"] = openapi.MediaJSON, s
		}
		item := map[string]any{
			"type": "object",
			"properties": map[string]any{
				"id":    map[string]any{"type": "string"},
				"event": map[string]any{"type": "string"},
				"retry": map[string]any{"type": "integer", "minimum": 0},
				"data":  data,
			},
			"required": []any{"data"},
		}
		return []answer{{status: 200, media: "text/event-stream", schema: map[string]any{"type": "string"}, item: item}}, nil
	case wrapFile:
		// What File itself sends (ADR 0043): its validators, ranges, and the name of a download.
		// The content type is inferred from the file's name at run time, so any is allowed unless
		// the route states it with MediaType.
		hs := []string{"Accept-Ranges", "Content-Disposition", "ETag", "Last-Modified"}
		return []answer{
			{status: 200, media: "*/*", headers: hs},
			{status: 206, media: "*/*", headers: append(slices.Clone(hs), "Content-Range")},
			{status: 304, headers: []string{"ETag", "Last-Modified"}},
		}, nil
	}
	// Bytes and Stream: the content type is the handler's, so any is allowed unless the route
	// states it with MediaType.
	return []answer{{status: 200, media: "*/*"}}, nil
}

// validateDocument checks the document-wide rules that only the whole set of routes and types can
// show (component naming collisions, shedding middleware conflicts), without marshaling the JSON.
// The Registration lock is held.
func (a *App) validateDocument() error {
	appAnswers := declaredAnswers(a.mw)
	for _, d := range a.docs {
		if d.shedConflict != nil && sheds(appAnswers, d.method) {
			return fmt.Errorf("%s %s: %w", d.method, d.path, shedError(d.shedConflict))
		}
	}
	return a.registry().Check()
}

// buildDocument validates the document-wide rules once when the app starts serving if Check did not
// run first. The Registration lock is held. Rendering the JSON bytes waits for the first request
// that needs them (renderedDocument).
func (a *App) buildDocument() {
	if a.docInfo == nil || a.docChecked {
		return
	}
	if err := a.validateDocument(); err != nil {
		panic(&RegistrationError{msg: a.documentLabel() + ": the API document cannot be built: " + err.Error() + "\n\tregistered at " + a.docWhere})
	}
	a.docChecked = true
}

// checkDocument validates the document-wide rules once Check has compiled every route, so a mistake
// of the whole set of types is a RegistrationError naming the line of the OpenAPI call (ADR 0007),
// without paying to marshal the JSON until the document is requested.
func (a *App) checkDocument() []*RegistrationError {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.docInfo == nil || a.docChecked {
		return nil
	}
	if err := a.validateDocument(); err != nil {
		return []*RegistrationError{{msg: a.documentLabel() + ": the API document cannot be built: " + err.Error() + "\n\tregistered at " + a.docWhere}}
	}
	a.docChecked = true
	return nil
}

// renderedDocument marshals the document once and returns the cached bytes. Safe for concurrent use
// after Check or start has frozen the routes and middleware.
func (a *App) renderedDocument() ([]byte, error) {
	a.docOnce.Do(func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.doc, a.docErr = a.marshalDocument()
	})
	return a.doc, a.docErr
}

// contractDocument is the bytes of the document bitetest holds answers to (ADR 0126), for an app
// that serves one and for one that does not. It runs after Check, never on a request.
func (a *App) contractDocument() ([]byte, error) {
	return a.renderedDocument()
}

// operation is the path template of the route that answers method and path, for bitetest.
func (a *App) operation(method, path string) (string, bool) {
	var ps router.Params
	rt, res, _ := a.router.Lookup([]byte(method), []byte(path), &ps)
	if res != router.Found {
		return "", false
	}
	template, _ := docPath(rt.pattern)
	return template, true
}

// contractOp returns the in-memory components root and resolved OpenAPI operation for the single
// route matching method and path, avoiding whole-document JSON marshaling and parsing in bitetest.
func (a *App) contractOp(method, path string) (map[string]any, map[string]any, bool, error) {
	var ps router.Params
	rt, res, _ := a.router.Lookup([]byte(method), []byte(path), &ps)
	if res != router.Found || rt.doc == nil {
		return nil, nil, false, nil
	}
	a.contractOnce.Do(func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		reg := a.registry()
		schemas, err := reg.SharedComponents()
		if err != nil {
			a.contractErr = err
			return
		}
		comps := map[string]any{"responses": sharedErrorResponses}
		if len(schemas) > 0 {
			comps["schemas"] = schemas
		}
		a.contractRoot = map[string]any{"components": comps}
		a.contractApp = declaredAnswers(a.mw)
	})
	if a.contractErr != nil {
		return nil, nil, true, a.contractErr
	}
	d := rt.doc
	d.resolveOnce.Do(func() {
		if d.shedConflict != nil && sheds(a.contractApp, d.method) {
			d.resolveErr = fmt.Errorf("%s %s: %w", d.method, d.path, shedError(d.shedConflict))
			return
		}
		op := maps.Clone(d.op)
		rs := maps.Clone(d.op["responses"].(map[string]any))
		op["responses"] = rs
		addAnswers(rs, d.method, d.answers)
		addAnswers(rs, d.method, a.contractApp)
		addErrorBodies(rs, d)
		d.resolved, d.resolveErr = a.registry().Resolve(op)
	})
	if d.resolveErr != nil {
		return nil, nil, true, d.resolveErr
	}
	return a.contractRoot, d.resolved, true, nil
}

func (a *App) marshalDocument() ([]byte, error) {
	reg := a.registry()
	about := a.docInfo
	if about == nil {
		about = &Info{Title: "bites", Version: "0"} // an app that serves none still has one to be held to
	}
	paths := map[string]any{}
	var tags []string
	// App middleware runs for every request, so what the middleware given to App.Use declared,
	// which may come after the routes, is read here rather than at each route's Registration.
	appAnswers := declaredAnswers(a.mw)
	used := map[string]bool{}
	for _, d := range a.docs {
		if d.shedConflict != nil && sheds(appAnswers, d.method) {
			return nil, fmt.Errorf("%s %s: %w", d.method, d.path, shedError(d.shedConflict))
		}
		op := maps.Clone(d.op)
		rs := maps.Clone(d.op["responses"].(map[string]any))
		op["responses"] = rs
		addAnswers(rs, d.method, d.answers)
		addAnswers(rs, d.method, appAnswers)
		addErrorBodies(rs, d)
		for _, r := range rs {
			if ref, ok := r.(map[string]any)["$ref"].(string); ok {
				used[strings.TrimPrefix(ref, "#/components/responses/")] = true
			}
		}

		item, _ := paths[d.path].(map[string]any)
		if item == nil {
			item = map[string]any{}
			paths[d.path] = item
		}
		item[strings.ToLower(d.method)] = op
		for _, t := range d.tags {
			if !slices.Contains(tags, t) {
				tags = append(tags, t)
			}
		}
	}
	info := map[string]any{"title": about.Title, "version": about.Version}
	if about.Description != "" {
		info["description"] = about.Description
	}
	doc := map[string]any{"openapi": "3.1.0", "info": info, "paths": paths}
	if len(about.Servers) > 0 {
		ss := make([]any, len(about.Servers))
		for i, sv := range about.Servers {
			m := map[string]any{"url": sv.URL}
			if sv.Description != "" {
				m["description"] = sv.Description
			}
			ss[i] = m
		}
		doc["servers"] = ss
	}
	if len(tags) > 0 {
		sort.Strings(tags)
		ts := make([]any, len(tags))
		for i, t := range tags {
			ts[i] = map[string]any{"name": t}
		}
		doc["tags"] = ts
	}
	resolved, err := reg.Resolve(doc)
	if err != nil {
		return nil, err
	}
	schemas, err := reg.SharedComponents()
	if err != nil {
		return nil, err
	}
	responses := errorResponses()
	for _, name := range []string{"Unauthorized", "TooManyRequests", "ServiceUnavailable"} {
		if !used[name] {
			delete(responses, name)
		}
	}
	comps := map[string]any{"responses": responses}
	if len(schemas) > 0 {
		comps["schemas"] = schemas
	}
	if len(a.docAuth) > 0 {
		ss := map[string]any{}
		for _, s := range a.docAuth {
			ss[s.name] = s.obj
		}
		comps["securitySchemes"] = ss
	}
	resolved["components"] = comps
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(resolved); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// ruleCodes are the framework's own values of the "rule" member of an entry of a 400's errors
// list, in the order of internal/wire's constants: the schema's description lists them, so a new
// code is in the document the day it is written (design review 2026-12-06 item 16), and
// FieldError.WithRule refuses them as a custom name. The schema is not an enum because an
// application's own rule codes (FieldError.WithRule) are values of the member too.
var ruleCodes = []any{
	wire.RuleType, wire.RuleRequired, wire.RuleLength, wire.RuleRange, wire.RuleItems,
	wire.RuleNonEmpty, wire.RulePositive, wire.RuleValues, wire.RuleReadOnly, wire.RulePattern,
	wire.RuleMultiple, wire.RuleMembers, wire.RuleUnique, wire.RuleFormat,
}

// ruleCodeList writes ruleCodes as the sentence of the rule member's description.
func ruleCodeList() string {
	names := make([]string, len(ruleCodes))
	for i, c := range ruleCodes {
		names[i] = c.(string)
	}
	return strings.Join(names, ", ")
}

// fieldErrorSchema is one entry of the errors list: what invalidInputAs writes.
func fieldErrorSchema() map[string]any {
	str := map[string]any{"type": "string"}
	num := func(d string) map[string]any { return map[string]any{"type": "number", "description": d} }
	return map[string]any{
		"type": "object", "required": []any{"location", "message"},
		"properties": map[string]any{
			"location": str, "message": str,
			"rule":          map[string]any{"type": "string", "description": "The machine-readable code of the message: " + ruleCodeList() + ", or a code the application gave a located error of its own. Absent when the message has none."},
			"min":           num("The inclusive lower bound of a length, range, items or members rule. Absent when the rule has no lower bound."),
			"max":           num("The inclusive upper bound of a length, range, items or members rule. Absent when the rule has no upper bound."),
			"exclusive_min": num("The exclusive lower bound of a float range rule, in place of min."),
			"exclusive_max": num("The exclusive upper bound of a float range rule, in place of max."),
			"multiple":      num("The step of a multiple rule."),
			"format":        map[string]any{"type": "string", "description": "The checked format of a format rule: email, uri, hostname, ipv4, ipv6, ip, date, date-time or uuid."},
		},
	}
}

// problemProps are the members every problem body can have. errors and truncated are on every
// problem, not only the 400 of an Input: a 413 of a multipart body lists located errors too, and a
// 400 a handler wrote has an empty list.
func problemProps() map[string]any {
	str := map[string]any{"type": "string"}
	return map[string]any{
		"title":      str,
		"status":     map[string]any{"type": "integer"},
		"detail":     str,
		"request_id": str,
		"code":       map[string]any{"type": "string", "description": "The stable code the application gave the answer with WithCode. Absent when it gave none."},
		"errors":     map[string]any{"type": "array", "items": fieldErrorSchema(), "description": "The located errors of an input, empty for a 400 a handler wrote."},
		"truncated":  map[string]any{"type": "boolean", "description": "True when errors lists fewer errors than were found."},
	}
}

// problemSchema is the schema of the answer of ADR 0012.
func problemSchema() map[string]any {
	return map[string]any{"type": "object", "required": []any{"title", "status"}, "properties": problemProps()}
}

// sharedErrorResponses is the immutable full set of error responses reused by per-route bitetest
// contract checks without reallocating the schema maps per App.
var sharedErrorResponses = errorResponses()

// errorResponses are the problem+json answers of ADR 0012, shared by every operation. They are
// components of their own kind, so a type of the application named Error or InvalidInput cannot
// collide with them.
func errorResponses() map[string]any {
	str := map[string]any{"type": "string"}
	problem := problemSchema()
	invalid := map[string]any{"type": "object", "required": []any{"title", "status", "errors"}, "properties": problemProps()}
	content := func(s map[string]any) map[string]any {
		return map[string]any{problemType: map[string]any{"schema": s}}
	}
	header := func(s map[string]any, description string) map[string]any {
		return map[string]any{"description": description, "schema": s}
	}
	return map[string]any{
		"Error":        map[string]any{"description": "An error answer (problem+json).", "content": content(problem)},
		"InvalidInput": map[string]any{"description": "The request does not fit the route's input: every error found is listed with its location.", "content": content(invalid)},
		"Unauthorized": map[string]any{
			"description": "The request has no credential of the route's scheme, or one that is not valid.",
			"headers":     map[string]any{"WWW-Authenticate": header(str, "The challenge: the scheme and realm to authenticate with, and error=\"invalid_token\" for a Bearer token that is not valid.")},
			"content":     content(problem),
		},
		"ServiceUnavailable": map[string]any{
			"description": "A concurrency limit of the route is reached and the request was not taken: its backlog is full, it waited too long for a slot, or the server is shutting down.",
			"headers":     map[string]any{"Retry-After": header(map[string]any{"type": "integer"}, "Seconds to wait before the request is sent again.")},
			"content":     content(problem),
		},
		"TooManyRequests": map[string]any{
			"description": "The client has made more requests than its rate limit allows.",
			"headers": map[string]any{
				"Retry-After":      header(map[string]any{"type": "integer"}, "Seconds until a request will be allowed."),
				"RateLimit-Policy": header(str, "The limit's policy: its name, quota and window."),
				"RateLimit":        header(str, "What is left of the limit, and when it resets."),
			},
			"content": content(problem),
		},
	}
}
