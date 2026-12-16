// Package mwhook is the one door through which a first-party middleware that lives in a package
// of its own (bites/idempotency) reaches what only the core holds: the route a request runs for,
// its body read with the route's limits, the answer the engine holds for it, the app's logger,
// and the refusal of a Registration mistake (ADR 0022, ADR 0090). bites fills it when it is
// imported, as internal/servehook and internal/sessionhook are filled.
//
// It is internal so that no application can reach it: what it opens (the engine's buffers, the
// route's plans) is what ADR 0008 and ADR 0022 keep from user code, and a package of this module
// is the only caller. It has two halves:
//
//   - Declarer, which a middleware implements to declare what MiddlewareInfo cannot say in its
//     exported fields (why it is placed where it is, the methods its answers are for, a check of
//     each typed route it is on). Its method returns a type of this package, so a type outside the
//     module cannot implement it, and bites reads it beside Describe, through Wrap as well.
//   - Hooks, the functions that read a request and its answer. They are typed with bites.Request
//     and bites.Response by a type parameter, because this package cannot import bites; bites
//     sets them once with Set and a middleware reads them once with Get, so no value is boxed in
//     an interface on the request path.
package mwhook

import "log/slog"

// Declaration is what a first-party middleware declares beyond its MiddlewareInfo.
type Declaration struct {
	// Why is why the middleware's Place is what it is, said in the refusal of a misplaced one.
	Why string

	// Methods are the methods the middleware's Answers are for: the API document lists them only
	// on a route of one of these methods. Nil is every method.
	Methods []string

	// Room is the bytes the middleware writes in the request's slab, reserved at Registration.
	Room int

	// Fix says what to do instead, in the refusal of a misplaced one, in place of the plain one.
	Fix string

	// WritesOnly: the Answers are only for methods other than GET, HEAD, OPTIONS and TRACE.
	WritesOnly bool

	// Bind checks the middleware against the app's own settings; app is a *bites.App and the
	// error is the refusal. Nil checks nothing.
	Bind func(app any) error

	// OnRoute checks a typed route the middleware is on, at Registration; the error is the
	// route's refusal. Nil checks nothing.
	OnRoute func(Route) error

	// Headers are request header parameters the middleware reads on routes of its Methods,
	// documented in the OpenAPI document (e.g. idempotency's Idempotency-Key).
	Headers []HeaderParam
}

// HeaderParam is a request header parameter declared by a first-party middleware for OpenAPI.
type HeaderParam struct {
	Name        string
	Required    bool
	Description string
	MaxLength   int
}

// Route is what Declaration.OnRoute sees of a typed route.
type Route struct {
	// WritesLater is true when the route returns a File or a stream, whose body is written after
	// the middleware has returned.
	WritesLater bool
	// BodyInParts is true when the route's body is an Upload, a multipart form or a BodyReader,
	// which is read part by part and never whole.
	BodyInParts bool
	// Method is the route's method.
	Method string
	// KeyIn and KeyName say where the route reads a credential that is in neither Authorization
	// nor a cookie, as its policies and Providers declare it (the first such one): KeyIn is
	// "header", "query" or, for one with no name, its type, and KeyName the header or the query
	// parameter. Both are empty when the route declares none.
	KeyIn, KeyName string
}

// Declarer is a Middleware that declares a Declaration. Only a package of this module can
// implement it, since its method returns a type of an internal package.
type Declarer interface {
	FirstParty() Declaration
}

// Kind is what an answer from the chain is, as Hooks.Answer reads it.
type Kind uint8

const (
	// Other is an answer that is neither of the two below: a problem+json, the zero Response, an
	// answer whose request was already answered.
	Other Kind = iota
	// Pending is the answer the rest of the chain produced, whose body and header lines the
	// engine holds.
	Pending
	// Fresh is an answer a middleware built (NewResponse, SetBody), whose body is a string.
	Fresh
)

// Hooks are the functions bites gives a first-party middleware. Req is bites.Request and Res is
// bites.Response.
type Hooks[Req, Res any] struct {
	// Route is the pattern of the route req runs for, "" when it runs outside a route (the app's
	// own Use), and whether req is still the request running, which a Request kept past its call
	// is not.
	Route func(req Req) (pattern string, live bool)

	// ReadBody reads the body of req whole, with its route's MaxBody and BodyTimeout. The bytes are
	// the request's own slab: read them, never keep them past the request. A body the client sent
	// wrong is a status and its reason (413, 408, 400), with nil bytes.
	ReadBody func(req Req) (body []byte, status int, reason string)

	// Answer is what res is. For Pending, body and lines are the engine's (the body as the handler
	// produced it, before compression, and the header lines "Name: value\r\n" the handler wrote),
	// valid until the chain returns and copied by a caller that keeps them; for Fresh, text is
	// the body.
	Answer func(res Res) (kind Kind, body, lines []byte, text string)

	// Pair is the i-th header a middleware added to res, and whether there is one.
	Pair func(res Res, i int) (name, value string, ok bool)

	// Logger is the logger of the app req belongs to.
	Logger func(req Req) *slog.Logger

	// Refuse panics with a bites.RegistrationError for a constructor fn ("idempotency.New") that
	// was given a configuration that cannot work (ADR 0007), naming the application's line.
	Refuse func(fn, message string)
}

var hooks any

// Set is called once, by bites, when it is imported.
func Set[Req, Res any](h *Hooks[Req, Res]) { hooks = h }

// Get returns the Hooks bites set. It panics when bites has not set them, which cannot happen to a
// package that imports bites, since bites is initialised first.
func Get[Req, Res any]() *Hooks[Req, Res] {
	h, ok := hooks.(*Hooks[Req, Res])
	if !ok {
		panic("mwhook: bites has not set its hooks")
	}
	return h
}
