package bites

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"

	"github.com/nevindra/bites/internal/engine"
	"github.com/nevindra/bites/internal/jsoncodec"
	"github.com/nevindra/bites/internal/reqctx"
	"github.com/nevindra/bites/internal/wire"
)

// problemType is the content type of every error answer the framework writes (ADR 0012).
const problemType = "application/problem+json"

// maxErrors is the most errors one 400 lists (ADR 0012, ADR 0024).
const maxErrors = 20

// StatusError is an error that carries its own HTTP status (ADR 0049). A handler returns one,
// directly or wrapped with %w, and the answer has that status and this message:
//
//	return User{}, fmt.Errorf("load user: %w", bites.NotFound("no user with id %d", id))
//
// The outer text ("load user") never reaches the client; only Message does, except for a 500, whose
// Message goes to the log alone. A 5xx is logged at Error with the whole chain. Any other error is a
// 500 with no message. The framework maps no driver's errors: turning pgx.ErrNoRows into a 404
// is a line of the application's, in a handler or in Options.ErrorMapper.
type StatusError struct {
	// Status is the HTTP status of the answer, from 400 to 599; any other is a 500, logged.
	Status int
	// Message is the detail of the answer, and the only text of the error the client sees; a 500's
	// goes to the log alone, and the client reads its title.
	Message string
	code    string // WithCode: the machine-readable code, written as the problem's "code" member
	typed   any    // WithMembers: a struct whose fields are members, written by the response codec
	headers []headerPair
}

// Error is Message, or the status and its text when Message is empty.
func (e *StatusError) Error() string {
	if e.Message == "" {
		return strconv.Itoa(e.Status) + " " + engine.StatusText(e.Status)
	}
	return e.Message
}

// Code returns the machine-readable code set with WithCode, or "" when the error has none (the
// answer then carries no "code" member). It is how a test, an ErrorMapper or a middleware reads
// back what a constructor or WithCode gave, without matching the message.
func (e *StatusError) Code() string { return e.code }

// WithCode returns a copy that also carries a machine-readable code, written as the problem+json
// member "code" (ADR 0088): the string a client branches on, where Message is the text a person
// reads. Give it a stable snake_case name that says what happened, not a number:
//
//	return bites.Conflict("order %d is already paid", id).WithCode("order_paid")
//
// Every route's problem schema in the API document states the member, so a client's generator
// knows it. An empty code sends none. A second call replaces the first. The code is a plain
// string; an error that sends more data a client reads states a struct with WithMembers and
// ErrorStatus[T] (when that struct also has a field written as "code", its typed member wins
// because the API document states it, and the code of WithCode is left out and logged at WARN).
func (e *StatusError) WithCode(code string) *StatusError {
	c := *e
	c.code = code
	return &c
}

// WithMembers returns a copy that also carries the fields of members as problem+json members,
// written by the response codec (wire names, Opt left out when empty). It is how an error sends
// data a client reads, and the route states the same type to the API document with
// ErrorStatus[T] (ADR 0088):
//
//	type StaleBlocks struct{ Conflicts []Conflict }
//
//	return bites.Conflict("stale batch").WithMembers(StaleBlocks{Conflicts: cs})
//
// T is a struct, not a pointer; a field whose wire name is one of the problem's own (type, title,
// status, detail, instance, errors, truncated, request_id) is refused by ErrorStatus[T] at
// Registration. An error carries one T: a second call replaces the first. A route that returns
// members for a status without stating ErrorStatus[T](status) still sends them, and logs a warning
// that the document does not describe them.
func (e *StatusError) WithMembers[T any](members T) *StatusError {
	c := *e
	c.typed = members
	return &c
}

// Member returns the member of the answer that WithMembers gave, found by its wire name, and
// whether there is one. The wire name is the field's json tag name, or the snake_case of the Go
// name (BlockID is "block_id"), as under the default Options.Naming; an app with another Naming
// finds a field it did not tag by the Go name. It is how a test, an ErrorMapper or a middleware
// reads back what an error sends, without a type assertion on the whole struct. The zero value
// is nil and false: an error with no members, a name that no field has, an unexported field, and
// a field the codec leaves out (json:"-") are all that. The value is a copy of the field as
// WithMembers received it, an Opt is not unwrapped, and the code of WithCode is not a member: read
// it with Code.
func (e *StatusError) Member(name string) (any, bool) {
	if e.typed == nil || name == "" {
		return nil, false
	}
	rv := reflect.ValueOf(e.typed)
	if rv.Kind() != reflect.Struct {
		return nil, false
	}
	return findMember(rv, name)
}

func findMember(rv reflect.Value, name string) (any, bool) {
	t := rv.Type()
	// Check direct non-anonymous fields first so outer fields shadow promoted embedded ones.
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() || f.Anonymous {
			continue
		}
		tag := f.Tag.Get("json")
		if tag == "-" {
			continue
		}
		wn, _, _ := strings.Cut(tag, ",")
		switch wn {
		case "":
			if wire.SnakeCase(f.Name) == name || f.Name == name {
				return rv.Field(i).Interface(), true
			}
		default:
			if wn == name {
				return rv.Field(i).Interface(), true
			}
		}
	}
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.Anonymous {
			continue
		}
		wn, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if wn == "-" {
			continue
		}
		if wn != "" {
			if f.IsExported() && wn == name {
				return rv.Field(i).Interface(), true
			}
			continue
		}
		fv := rv.Field(i)
		if fv.Kind() == reflect.Pointer {
			if fv.IsNil() {
				continue
			}
			fv = fv.Elem()
		}
		if fv.Kind() == reflect.Struct {
			if v, ok := findMember(fv, name); ok {
				return v, true
			}
		}
	}
	return nil, false
}

// WithHeader returns a copy whose answer also carries the response header name: value, after
// any it already carries. It is how a Provider, which answers only with an error, sends the
// WWW-Authenticate challenge of a 401 or the Retry-After of a 429 (ADR 0054, ADR 0055). The
// framework's own headers (Content-Type, Content-Length, Date, Connection, Transfer-Encoding) are
// the engine's: a header of that name, or a name that is not an HTTP token, is left out and
// logged. A CR, LF or NUL in the value is replaced by a space, as in every header.
func (e *StatusError) WithHeader(name, value string) *StatusError {
	c := *e
	c.headers = append(e.headers[:len(e.headers):len(e.headers)], headerPair{name, value})
	return &c
}

// Header returns the first value of the header called name that WithHeader added (matched without
// regard to case), and whether there is one. The zero value is "" and false: a nil receiver, an
// empty name, an error with no headers, or a name none of its headers has all return "", false. It
// is how a test, an ErrorMapper or a middleware reads back a header such as Retry-After or
// WWW-Authenticate without running the error through HTTP.
func (e *StatusError) Header(name string) (string, bool) {
	if e == nil || name == "" {
		return "", false
	}
	for _, h := range e.headers {
		if foldEq(h.name, name) {
			return h.value, true
		}
	}
	return "", false
}

// HasStatus is implemented by an application's own error type to say which HTTP answer it is,
// so a handler returns it, wrapped or not, without converting it (ADR 0049):
//
//	func (e *NotFoundError) HTTPError() *bites.StatusError {
//		return bites.NotFound("%s does not exist", e.What)
//	}
//
// The method returns the whole answer, so a status, a detail, a code (WithCode), members
// (WithMembers) and headers (WithHeader) are all available, and one added later is not a break for an implementer.
// It is found through the same walk of the error chain as a StatusError, and the nearer of the
// two wins. Build the value with NewError or a named constructor (NotFound, Conflict). A nil
// return means this error has no answer of its own: the walk goes on to the error it wraps. The
// status should be 400 or above (any other is answered as a 500 and logged, as for NewError),
// and the message is the whole of what the client reads: the text of the errors that wrap it, and
// the error's own Error(), never reach the client. The method is called once per answer, on the
// error path only.
type HasStatus interface {
	error
	HTTPError() *StatusError
}

// findStatus looks for the status an error stands for: the nearest *StatusError or HasStatus in
// its chain, through Unwrap and through the branches of a joined error, in the order errors.As
// would visit them. It returns nil when the chain has none. A success pays nothing.
func findStatus(err error) *StatusError {
	for err != nil {
		switch e := err.(type) {
		case *StatusError:
			return e
		case HasStatus:
			if se := e.HTTPError(); se != nil {
				return se
			}
		}
		switch u := err.(type) {
		case interface{ Unwrap() error }:
			err = u.Unwrap()
		case interface{ Unwrap() []error }:
			for _, c := range u.Unwrap() {
				if se := findStatus(c); se != nil {
					return se
				}
			}
			return nil
		default:
			return nil
		}
	}
	return nil
}

// mapError asks the app's error mapper for the answer an error stands for. A mapper that panics
// is logged and counts as having no answer.
func (a *App) mapError(err error) (se *StatusError) {
	if a.errMapper == nil {
		return nil
	}
	defer func() {
		if p := recover(); p != nil {
			a.log.Error("bites: an error mapper panicked; the error is answered as unmapped", "panic", p, "err", err)
			se = nil
		}
	}()
	return a.errMapper(err)
}

// MapError runs the app's Options.ErrorMapper on err, recovering and logging any panic as an HTTP
// route does, and returns the mapped *StatusError or nil when no mapper is set or it returns nil.
// It lets a transport module such as modules/grpcbites apply the app's ErrorMapper to handler
// errors (ADR 0121).
func (a *App) MapError(err error) *StatusError {
	if a == nil || err == nil {
		return nil
	}
	return a.mapError(err)
}

// NewError returns a StatusError for status, which should be 400 or above; any other status is
// answered as a 500 and logged, because it can only be a mistake. The message is format formatted
// with args as fmt.Sprintf does, and the client reads it as the problem's detail; with no args it
// is format as written, so a message that holds a percent sign needs no doubling. go vet checks
// the call as it does fmt.Errorf:
//
//	return bites.NewError(418, "the pot %q is a teapot", name)
func NewError(status int, format string, args ...any) *StatusError {
	return &StatusError{Status: status, Message: sprintf(format, args...)}
}

// sprintf is the message of a constructor: format as written when there are no arguments, else
// fmt.Sprintf. Each constructor forwards its own format and args to NewError, so go vet treats
// every one as a printf wrapper.
func sprintf(format string, args ...any) string {
	if len(args) == 0 {
		return format
	}
	return fmt.Sprintf(format, args...)
}

// BadRequest is a 400 for a mistake the Input's types could not catch and that names no field. The
// message is format formatted with args as fmt.Sprintf does, as in every constructor below. Its
// answer has the message in detail and an empty errors list, so it fits the document's 400; a
// mistake of one field is InvalidAt, which locates it.
func BadRequest(format string, args ...any) *StatusError { return NewError(400, format, args...) }

// Unauthorized is a 401. A route's Provider that refuses with it sends the challenge its Policy
// names; the message is the detail.
func Unauthorized(format string, args ...any) *StatusError { return NewError(401, format, args...) }

// Forbidden is a 403.
func Forbidden(format string, args ...any) *StatusError { return NewError(403, format, args...) }

// NotFound is a 404: the message is the detail the client reads, formatted as fmt.Sprintf does,
// so the line that finds nothing says which one:
//
//	return Note{}, bites.NotFound("no note with id %d", in.ID)
func NotFound(format string, args ...any) *StatusError { return NewError(404, format, args...) }

// Gone is a 410: the resource was here and is not any more, and will not come back at this
// address. Use it for a one-time or expiring link that was used up or ran out (an invitation, a
// password reset, a magic link, a download link), so a client stops retrying and asks for a new
// one. Use NotFound when the address may simply be wrong, or the resource may never have existed.
func Gone(format string, args ...any) *StatusError { return NewError(410, format, args...) }

// Conflict is a 409.
func Conflict(format string, args ...any) *StatusError { return NewError(409, format, args...) }

// PreconditionFailed is a 412: a condition the request sent, such as If-Match with the version
// the client last read, does not hold for the resource now (RFC 9110 section 15.5.13). A handler
// that compares the version itself returns it, so the client reads the resource again instead of
// overwriting a change it has not seen.
func PreconditionFailed(format string, args ...any) *StatusError {
	return NewError(412, format, args...)
}

// PreconditionRequired is a 428: the route changes a resource only when the request says which
// version it read, and this one sent no If-Match (RFC 6585 section 3). Return it when the header
// is missing and PreconditionFailed when it names an old version; the message says what to send.
func PreconditionRequired(format string, args ...any) *StatusError {
	return NewError(428, format, args...)
}

// UnprocessableEntity is a 422, for an application that wants it; the framework itself answers
// every input mistake with 400 (ADR 0012).
func UnprocessableEntity(format string, args ...any) *StatusError {
	return NewError(422, format, args...)
}

// TooManyRequests is a 429.
func TooManyRequests(format string, args ...any) *StatusError { return NewError(429, format, args...) }

// ServiceUnavailable is a 503.
func ServiceUnavailable(format string, args ...any) *StatusError {
	return NewError(503, format, args...)
}

// MethodNotAllowed is a 405, for a handler that decides by the resource's state that the method
// does not apply to it. A path with no route for the method is answered by the framework, with
// the Allow header.
func MethodNotAllowed(format string, args ...any) *StatusError {
	return NewError(405, format, args...)
}

// RequestTimeout is a 408: the client took too long to send what the handler waited for.
func RequestTimeout(format string, args ...any) *StatusError { return NewError(408, format, args...) }

// PayloadTooLarge is a 413, for a size the handler checks after decoding (a decoded image, a
// count). The framework answers a body over its limit itself.
func PayloadTooLarge(format string, args ...any) *StatusError { return NewError(413, format, args...) }

// UnsupportedMediaType is a 415, for a content the handler checks after decoding. The framework
// answers a Content-Type the route does not take itself.
func UnsupportedMediaType(format string, args ...any) *StatusError {
	return NewError(415, format, args...)
}

// InternalServerError is a 500 that carries a message for the log: the client reads only the
// title, "Internal Server Error", and the message goes to the error log with the whole chain, so
// a message built from an error (a table, a host) never reaches the client. An error that is not
// a StatusError is the same 500, so use this when a 500 needs its own words in the log.
func InternalServerError(format string, args ...any) *StatusError {
	return NewError(500, format, args...)
}

// NotImplemented is a 501: the route is declared and the application does not do this yet.
func NotImplemented(format string, args ...any) *StatusError { return NewError(501, format, args...) }

// BadGateway is a 502: a service this one called answered with something unusable.
func BadGateway(format string, args ...any) *StatusError { return NewError(502, format, args...) }

// GatewayTimeout is a 504: a service this one called did not answer in time.
func GatewayTimeout(format string, args ...any) *StatusError { return NewError(504, format, args...) }

// problem writes the answer of status as problem+json: title and status always, a detail when
// there is one (ADR 0012). It is the one place an error answer is built, so 404, 405, 413, 415,
// 500 and a status error all have one shape.
func problem(ex *engine.Exchange, status int, detail string) *engine.Response {
	r := ex.Respond(status)
	r.Header("Content-Type", problemType)
	b := r.Body()
	*b = appendProblemHead(*b, status, detail)
	if status == 400 {
		// The document's 400 requires errors (InvalidInput): a 400 with nothing to locate lists none.
		*b = append(*b, `,"errors":[]`...)
	}
	*b = appendRequestID(*b, ex.RequestID())
	*b = append(*b, '}')
	return r
}

// appendRequestID adds the request id a middleware gave the request, as the last member of an
// error answer (ADR 0012). Nothing is added when the request has none.
func appendRequestID(b []byte, id string) []byte {
	if id == "" {
		return b
	}
	b = append(b, `,"request_id":`...)
	return appendQuoted(b, id)
}

func appendProblemHead(b []byte, status int, detail string) []byte {
	b = append(b, `{"title":`...)
	b = appendQuoted(b, engine.StatusText(status))
	b = append(b, `,"status":`...)
	b = strconv.AppendInt(b, int64(status), 10)
	if detail != "" {
		b = append(b, `,"detail":`...)
		b = appendQuoted(b, detail)
	}
	return b
}

// invalidInput writes the 400 of ADR 0012: every error found, locations in wire names, the list
// cut at maxErrors with "truncated": true.
func invalidInput(ex *engine.Exchange, errs *jsoncodec.Errors) { invalidInputAs(ex, 400, errs) }

// invalidInputAs is invalidInput with another status: the 413 of a field or a file over its bound
// is located like a 400.
func invalidInputAs(ex *engine.Exchange, status int, errs *jsoncodec.Errors) {
	r := ex.Respond(status)
	r.Header("Content-Type", problemType)
	b := r.Body()
	*b = appendProblemHead(*b, status, "")
	*b = appendLocatedDetail(*b, errs)
	*b = append(*b, `,"errors":[`...)
	for i, e := range errs.List {
		if i > 0 {
			*b = append(*b, ',')
		}
		*b = append(*b, `{"location":`...)
		*b = appendQuoted(*b, e.Location)
		*b = append(*b, `,"message":`...)
		*b = appendQuoted(*b, e.Message)
		if e.Rule != "" {
			*b = append(*b, `,"rule":`...)
			*b = appendQuoted(*b, e.Rule)
			if e.Rule == wire.RuleMultiple {
				// The step of a MultipleOf, a JSON number for a float type (ADR 0021).
				*b = append(*b, `,"multiple":`...)
				if e.Float {
					*b = wire.AppendFloat(*b, e.MinF)
				} else {
					*b = strconv.AppendInt(*b, e.Min, 10)
				}
			} else if e.Float {
				// A float range: the same members, as JSON numbers; a bound that is exclusive is
				// named exclusive_min or exclusive_max instead of min or max (ADR 0021).
				minKey, maxKey := `,"min":`, `,"max":`
				if e.ExMin {
					minKey = `,"exclusive_min":`
				}
				if e.ExMax {
					maxKey = `,"exclusive_max":`
				}
				if !math.IsInf(e.MinF, 0) {
					*b = append(*b, minKey...)
					*b = wire.AppendFloat(*b, e.MinF)
				}
				if !math.IsInf(e.MaxF, 0) {
					*b = append(*b, maxKey...)
					*b = wire.AppendFloat(*b, e.MaxF)
				}
			} else if e.Rule == wire.RuleFormat {
				*b = append(*b, `,"format":`...)
				*b = appendQuoted(*b, e.Format)
			} else if e.Rule == wire.RuleLength || e.Rule == wire.RuleRange || e.Rule == wire.RuleItems || e.Rule == wire.RuleMembers {
				// A side the type does not bound is left out (ADR 0021).
				if e.Min != math.MinInt64 {
					*b = append(*b, `,"min":`...)
					*b = strconv.AppendInt(*b, e.Min, 10)
				}
				if e.Max != math.MaxInt64 {
					*b = append(*b, `,"max":`...)
					*b = strconv.AppendInt(*b, e.Max, 10)
				}
			}
		}
		*b = append(*b, '}')
	}
	*b = append(*b, ']')
	if errs.Truncated {
		*b = append(*b, `,"truncated":true`...)
	}
	*b = appendRequestID(*b, ex.RequestID())
	*b = append(*b, '}')
}

// appendLocatedDetail adds the detail of an answer that lists located errors, made from the first
// of them as listed, so a client that shows detail or else title does not show a person "Bad
// Request" (ADR 0012): "body.n: expected ...", with " (and 1 more)" for the others, and "(and
// more)" when the list was cut and their number is not known. It quotes into b in place, so it
// allocates no string of its own.
func appendLocatedDetail(b []byte, errs *jsoncodec.Errors) []byte {
	if len(errs.List) == 0 {
		return b
	}
	first := errs.List[0]
	b = append(b, `,"detail":"`...)
	if first.Location != "" {
		b = appendEscaped(b, first.Location)
		b = append(b, ": "...)
	}
	b = appendEscaped(b, first.Message)
	switch {
	case errs.Truncated:
		b = append(b, " (and more)"...)
	case len(errs.List) > 1:
		b = append(b, " (and "...)
		b = strconv.AppendInt(b, int64(len(errs.List)-1), 10)
		b = append(b, " more)"...)
	}
	return append(b, '"')
}

// appendEscaped appends s as appendQuoted writes it, without the quotes, to build one JSON string
// of several parts.
func appendEscaped(b []byte, s string) []byte {
	n := len(b)
	b = appendQuoted(b, s)
	copy(b[n:], b[n+1:])
	return b[:len(b)-2]
}

// statusAnswer writes a StatusError, with its extra members in name order so the answer is the
// same bytes every time.
func (a *App) statusAnswer(ex *engine.Exchange, se *StatusError) {
	status := se.Status
	if status < 400 || status > 599 {
		a.log.Error("bites: a status error was returned whose status is not an error status",
			"status", se.Status, "method", string(ex.Head().Method), "path", string(ex.Head().Path))
		problem(ex, 500, "")
		return
	}
	r := ex.Respond(status)
	r.Header("Content-Type", problemType)
	for _, h := range se.headers {
		if !isToken(h.name) || engineHeader(h.name) {
			a.log.Error("bites: a status error header was left out: its name is not a token or is the engine's", "header", h.name)
			continue
		}
		r.Header(h.name, h.value)
	}
	b := r.Body()
	*b = appendProblemHead(*b, status, se.Message)
	var taken map[string]struct{}
	if se.typed != nil {
		taken = a.appendTyped(b, ex, se)
	}
	if se.code != "" {
		if _, ok := taken["code"]; ok {
			a.log.Warn("bites: a status error code from WithCode was left out: the type given to WithMembers has a field written as \"code\", which the API document states", "code", se.code, "status", status)
		} else {
			*b = append(*b, `,"code":`...)
			*b = appendQuoted(*b, se.code)
		}
	}
	if status == 400 {
		// The document's 400 requires errors (InvalidInput), so a 400 a handler wrote has an empty
		// list and its message is in detail (design review 2026-12-06 item 17).
		if _, ok := taken["errors"]; !ok {
			*b = append(*b, `,"errors":[]`...)
		}
	}
	*b = appendRequestID(*b, ex.RequestID())
	*b = append(*b, '}')
}

// memberPlan is how the members of one Go type are written: the response codec's plan, and the
// wire names of its fields when the type is a struct.
type memberPlan struct {
	enc   *jsoncodec.Encoder
	names map[string]struct{}
	err   error // why the codec refused the type; enc is nil then
}

// memberPlanOf returns the plan for t, compiled once and kept; a type the codec refuses has a nil
// plan and the same reason in err on every call.
func (a *App) memberPlanOf(t reflect.Type) (*memberPlan, error) {
	if c, ok := a.memberPlans.Load(t); ok {
		if mp := c.(*memberPlan); mp.err == nil {
			return mp, nil
		} else {
			return nil, mp.err
		}
	}
	opts := jsoncodec.Options{Names: a.naming, Formats: a.formats, JSONSchemas: a.jsonSchemas}
	enc, err := jsoncodec.CompileEncoder(t, opts)
	if err != nil {
		a.memberPlans.Store(t, &memberPlan{err: err})
		return nil, err
	}
	mp := &memberPlan{enc: enc}
	if t.Kind() == reflect.Struct {
		sh, err := jsoncodec.Describe(t, opts, jsoncodec.Encoding)
		if err == nil {
			mp.names = make(map[string]struct{}, len(sh.Fields))
			for _, f := range sh.Fields {
				mp.names[f.Name] = struct{}{}
			}
		}
	}
	a.memberPlans.Store(t, mp)
	return mp, nil
}

// appendTyped writes the fields of the struct WithMembers gave as members of the body, and
// returns their wire names. A value that is not a struct, or that the codec cannot write, is left
// out and logged; a pair of status and type that no route states with ErrorStatus is written and
// logged, because the API document does not describe it.
func (a *App) appendTyped(b *[]byte, ex *engine.Exchange, se *StatusError) map[string]struct{} {
	rv := reflect.ValueOf(se.typed)
	t := rv.Type()
	if t.Kind() != reflect.Struct {
		a.log.Error("bites: WithMembers was given a value that is not a struct, so its members are left out: give a struct, as err.WithMembers(Details{...})", "type", t.String(), "status", se.Status)
		return nil
	}
	mp, err := a.memberPlanOf(t)
	if mp == nil {
		a.log.Error("bites: the type given to WithMembers cannot be written as JSON, so its members are left out", "type", t.String(), "status", se.Status, "err", err)
		return nil
	}
	for _, reserved := range problemMembers {
		if _, clash := mp.names[reserved]; clash {
			a.log.Error("bites: WithMembers was given a type with a reserved problem+json member, so its members are left out", "type", t.String(), "member", reserved, "status", se.Status)
			return nil
		}
	}
	_, method, route := ex.Context().Request()
	if method == "" {
		method = string(ex.Head().Method)
	}
	if !a.statedErrors[statedError{method, route, se.Status, t}] {
		a.log.Warn("bites: members were sent that this route does not state, so the API document does not describe them: give the route ErrorStatus["+t.String()+"]("+strconv.Itoa(se.Status)+")", "type", t.String(), "status", se.Status, "method", method, "route", route)
	}
	p := reflect.New(t)
	p.Elem().Set(rv)
	start := len(*b)
	out, err := mp.enc.Append(*b, p.UnsafePointer())
	if err != nil {
		a.log.Error("bites: the members given to WithMembers could not be written, so they are left out", "type", t.String(), "status", se.Status, "err", err)
		return nil
	}
	if out[start] != '{' {
		a.log.Error("bites: the type given to WithMembers is not written as a JSON object, so its members are left out: give a struct of fields", "type", t.String(), "status", se.Status)
		*b = out[:start]
		return nil
	}
	if len(out)-start <= 2 { // {}: no member to write
		*b = out[:start]
		return mp.names
	}
	out[start] = ','
	*b = out[:len(out)-1]
	return mp.names
}

// engineHeader reports whether name is a header the framework or the engine writes itself.
func engineHeader(name string) bool {
	for _, h := range [...]string{"Content-Type", "Content-Length", "Date", "Connection", "Transfer-Encoding"} {
		if foldEq(name, h) {
			return true
		}
	}
	return false
}

// appendQuoted appends s as a JSON string. A string that is not valid UTF-8 (a client's bytes in
// a location) is made valid first, so the answer is always parseable.
func appendQuoted(b []byte, s string) []byte {
	if q, err := jsontext.AppendQuote(b, s); err == nil {
		return q
	}
	q, _ := jsontext.AppendQuote(b, strings.ToValidUTF8(s, "�"))
	return q
}

// ErrClientGone is the cause of a request's context when the client disconnected while the
// handler ran (ADR 0016). Read it with bites.Cause, never with context.Cause, which cannot see it
// and returns context.Canceled with no error to say so:
//
//	if bites.Cause(ctx) == bites.ErrClientGone { ... }
//
// The context package finds a cause only through a key it does not export. A generated
// application's source_rules_test.go fails for a call to context.Cause.
var ErrClientGone = reqctx.ErrClientGone

// Cause reports why ctx was cancelled, or nil while it is live. For a request's context, and for
// any context derived from one with WithValue, WithCancel or WithTimeout, it is the request's own
// cause where context.Cause would only say context.Canceled: ErrClientGone when the client left,
// ErrServerClosed when Shutdown cut a live stream, context.DeadlineExceeded after Timeout. A cause
// of the derived context's own (its deadline, the cause given to its cancel) is reported as it
// is. For any other context it is context.Cause.
func Cause(ctx context.Context) error {
	c := context.Cause(ctx)
	if c != context.Canceled {
		return c
	}
	if rc := reqctx.Of(ctx); rc != nil && rc.Err() != nil {
		if rcause := rc.Cause(); rcause != nil {
			return rcause
		}
	}
	if wc := engine.WSContextOf(ctx); wc != nil && wc.Err() != nil {
		if wcause := wc.Cause(); wcause != nil {
			return wcause
		}
	}
	if causer, ok := ctx.(interface{ Cause() error }); ok {
		if cc := causer.Cause(); cc != nil {
			return cc
		}
	}
	return c
}
