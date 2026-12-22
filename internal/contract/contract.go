// Package contract holds the internal types the agents of the readable-API overhaul build
// against in parallel (docs/research/api-redesign/readable/waves.md): the shapes are fixed here
// in wave 0, so an agent of wave 1 or 2 writes its half without waiting for the other's. It holds
// types and no behaviour, and it imports the standard library only, so every package of this
// module, the root included, can import it. Its types that carry the root's values (an *App, a
// RouteOption) take them as type parameters, because this package cannot import bites, as
// internal/coreapi does.
//
// Who fills which part:
//
//   - The rule tags of a field (wire.FieldRules, wire.FileRules, wire.FieldPlace,
//     wire.ParseFieldRules, wire.CompileTextRules) live in internal/wire/fieldrules.go, beside the
//     Constraint, Items and Members they hold, because internal/wire is where both of their users
//     already meet: 1B's compile.go and 1A's internal/jsoncodec import it, and modules/config
//     (3F) may, while internal/contract would add an import to every one of them for one type.
//     1A writes the two functions' bodies and reads FieldRules for a Body member and for the
//     document; 1B calls them for every text field and Form member and decodes Default.
//   - Pending and RouteKind (a route a Router records, compiled by Check): 1C writes Router, the
//     record method and App.Check, and records through it every route Router adds itself (Get to
//     Options, Handle, Static, OpenAPI, ServeMetrics); 2D records its WebSocket routes through
//     the same method in wave 2. stdhttp.Handle (3G) uses the public Router.Handle and needs none
//     of it.
//   - ProviderExtras, Scheme and AfterHandler (a Provider the framework registers for the
//     application): 2A writes provideWith in provide.go, runs After in the provider frames, and
//     states Scheme in the document as its credential types do; 2B calls provideWith from
//     NewSessions for Session[T] and for T. 2B starts from these types and lands after 2A.
//
// The functions of the root named here (record, provideWith) are unexported methods and
// functions of package bites, whose exact signatures are in the doc comments of the types they
// take; each owner writes its own and the other calls it as written here.
package contract

import (
	"context"
	"unsafe"
)

// RouteKind is what a Pending route serves, which decides when Check compiles it.
type RouteKind uint8

const (
	// KindNone is the zero RouteKind, never recorded.
	KindNone RouteKind = iota
	// KindTyped is a route of a typed handler: Get, Post, Put, Patch, Delete, Head, Options and
	// Handle, and stdhttp.Handle through Handle.
	KindTyped
	// KindWebSocket is a WebSocket route (Router.WebSocket, wave 2D).
	KindWebSocket
	// KindStatic is the routes of Router.Static, which serve GET and HEAD under a prefix.
	KindStatic
	// KindDocument is the route of Router.OpenAPI. Check compiles it in its place among the
	// others: the document it serves is built when the app starts, after every route.
	KindDocument
	// KindMetrics is the route of Router.ServeMetrics.
	KindMetrics
)

// Pending is one route a Router recorded at the application's call, and that Check compiles
// later (decisions D5): Registration is deferred, so the order of Use, UseEach, Provide and the
// routes never matters. App is *bites.App and Option is bites.RouteOption.
//
// A Router method that adds a route checks at once what depends on nothing else (a nil handler,
// an empty method, a malformed pattern, an option with a value that cannot work) and panics there
// with the caller's line, as today. Everything else waits for Compile. 1C writes, in package
// bites:
//
//	func (r *Router) record(p contract.Pending[*App, RouteOption])
//
// which keeps p with the Router it was added to, in the order of the calls. At Check, for each
// recorded route in that order, Check calls p.Compile with the
// Router's full prefix and its scoped options, and gathers what each refuses into
// RegistrationErrors, every route's refusal with its own Where; one refused route does not stop
// the others from being compiled.
type Pending[App, Option any] struct {
	// Kind is what the route serves.
	Kind RouteKind

	// Method is the method as given ("GET", or Handle's own); "" for KindStatic.
	Method string

	// Pattern is the pattern as given to the Router method, without the Router's prefix.
	Pattern string

	// Where is the file and line of the application's call, from callerWhere, in the form every
	// refusal names ("main.go:42").
	Where string

	// Options are the RouteOptions given to this call, applied after every scope's.
	Options []Option

	// Compile registers the route on app at Check, once. prefix is the Router's prefix joined to
	// every enclosing Router's; scoped is every option that applies, outermost scope first, the
	// scope marks between them, and Options last. It returns a *RegistrationError when the route
	// is refused, naming the route and Where.
	Compile func(app App, prefix string, scoped []Option) error
}

// ProviderExtras is what a Provider the framework registers for the application carries beyond
// the function App.Provide takes. 2A writes, in provide.go of package bites, the one way to
// register such a Provider:
//
//	func provideWith[T, D any](a *App, fn func(ctx context.Context, d D) (T, error), x contract.ProviderExtras)
//
// which records it as App.Provide does (resolved at Check, refused there with x.Where), for every
// route of the app. NewSessions (2B) calls it twice: for Session[T], whose D is bites.Request (it
// reads the cookie), with Scheme and After set; and for T, whose D is Session[T] and whose error,
// for a session that holds no T, is a 401 wrapping ErrNoCredential.
type ProviderExtras struct {
	// Owner names the call that registered the Provider in a refusal, in Check's log and in the
	// 500 an After failure turns into: "NewSessions[Login]".
	Owner string

	// Where is the file and line of the application's call that made the Provider (the call to
	// NewSessions), in the form every refusal names.
	Where string

	// Scheme is the security scheme the API document states on every route that asks for the
	// provided type, directly or through another Provider or a policy; nil states none.
	Scheme *Scheme

	// PolicyScheme is a security scheme stated only when a Policy (in Require) depends on the
	// provided type, directly or through another Provider (such as a custom User Provider that
	// reads Session[Login] to return its own 401); a public route whose Input asks for the type
	// alone (such as sign-in taking Session[Login]) remains public. Nil states none.
	PolicyScheme *Scheme

	// After runs once the handler has returned and before its answer is written, on the requests
	// of a route that asked for the provided type, and on no other. Nil runs nothing.
	After AfterHandler

	// CrossSite reports whether the session's cookie is SameSite=None, so a state-changing route
	// that reads it needs CSRF protection (ADR 0057).
	CrossSite bool
}

// AfterHandler is a step the engine runs after a route's handler returns and before the first
// byte of its answer is written, for a provided value whose change reaches the answer from
// outside the return value: the cookie of a Session[T] that the handler Set or Cleared, the one
// bend of ADR 0009 that decisions D10 states.
//
// slot points to the provided value in its provider frame (a *Session[T]), alive until the
// answer is written and never kept past the call. setCookie is a Set-Cookie header value to add
// to the answer, "" when the value did not change, which is the case to keep free: it is a flag
// read and nothing more. sent, when not nil, is told as the answer's head is completed whether the
// cookie went into it (a middleware may have turned the answer into an error after the handler,
// or set the cookie itself), so a change the cookie stands for is kept or undone. A non-nil err (the
// session store failed) turns the answer into a 500 problem+json naming ProviderExtras.Owner,
// logged with err, before anything is written.
type AfterHandler func(ctx context.Context, slot unsafe.Pointer) (setCookie string, sent func(bool), err error)

// cookieLostKey marks the context an AfterHandler is given when the answer cannot carry a cookie.
type cookieLostKey struct{}

// WithCookieLost returns ctx marked as the context of an AfterHandler whose answer cannot carry a
// Set-Cookie: a WebSocket's 101, written by the engine's own upgrade. The engine marks it for that
// answer only, so the step that saves a change can skip the change instead of saving it with no
// cookie to tell the browser.
func WithCookieLost(ctx context.Context) context.Context {
	return context.WithValue(ctx, cookieLostKey{}, true)
}

// CookieLost reports whether ctx is marked by WithCookieLost.
func CookieLost(ctx context.Context) bool {
	_, ok := ctx.Value(cookieLostKey{}).(bool)
	return ok
}

// Scheme is a security scheme of the API document, stated by a Provider or a credential type
// rather than by a type the application builds (SecurityScheme leaves the public API, D4). The
// zero Scheme is never stated.
type Scheme struct {
	// Type is "apiKey" or "http".
	Type string
	// In is where an apiKey is sent: "header", "cookie" or "query". Empty for "http".
	In string
	// Name is the header, cookie or query parameter an apiKey is read from: a session's cookie
	// name, written once, in SessionOptions.Cookie. Empty for "http".
	Name string
	// HTTPScheme is the scheme of an "http" Type: "bearer" or "basic". Empty for "apiKey".
	HTTPScheme string
	// Description is the sentence the document gives the scheme; empty gives none.
	Description string
}
