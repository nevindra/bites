// Package limithook is the one door package limit uses to reach what only bites can (ADR 0055,
// ADR 0091): the room a middleware reserves in a request's slab, the app a request is served by,
// its logger, Shutdown's call to send waiting requests away, a RegistrationError, and the
// MiddlewareInfo fields that no middleware outside the core may set. bites sets every variable
// when it is imported, and limit reads them once when it is initialised, after bites, since it
// imports bites.
//
// It is internal so that no application can reach it: what it opens is what a first-party
// middleware needs and an application's must not have (a slab reservation that the app sized at
// Registration, a 503 documented as the load shed answer), the way the standard library lets one
// of its packages reach another's internals through an internal package. The functions are held
// as any because this package cannot import bites, whose types they take; each comment gives the
// type limit asserts, and a wrong one fails limit's initialisation, not a request.
package limithook

import "errors"

// ErrShed is limit.ErrShed. It lives here so that the core's Metrics can count a shed request
// (errors.Is on an Outcome's Err) without importing limit, which imports bites.
var ErrShed = errors.New("bites: the request was shed by a concurrency limit")

// Decl is what a limiter's Middleware declares through Describe: the public part of its
// bites.MiddlewareInfo, and the parts only the core reads.
type Decl struct {
	Name    string // MiddlewareInfo.Name: "limit.Rate", "limit.Concurrency"
	Answers []int  // MiddlewareInfo.Answers
	Room    int    // bytes it writes in the request's slab, reserved at Registration
	Shed    bool   // its 503 is the ServiceUnavailable answer, with Retry-After

	// Kind and Limiter name the limiter for the check that two limiters the app can see do not
	// share one name ("rate limiter", "login"); Same is the limiter itself, so the same limiter
	// given to several scopes is one limit and not a clash.
	Kind, Limiter string
	Same          any

	// Why ends the refusal of a second limiter of Kind named Limiter: what sharing a name would
	// do ("a Store keeps a limiter's buckets under its Name, so the two would share them").
	Why string
}

var (
	// Describe is func(Decl) bites.MiddlewareInfo.
	Describe any

	// Reserve is func(req bites.Request, n int) []byte: n bytes of req's slab, which the
	// middleware declared as Room, or nil when req is no longer being served.
	Reserve any

	// AppOf is func(req bites.Request) *bites.App: the app serving req, nil when req is no longer
	// being served.
	AppOf any

	// Logger is func(app *bites.App) *slog.Logger: the app's logger.
	Logger any

	// OnShutdown is func(app *bites.App, drain func()) (drained bool): drain runs when app's
	// Shutdown starts sending waiting requests away, and drained reports that it has already.
	OnShutdown any

	// Refuse is func(msg string) error: the *bites.RegistrationError whose text is msg.
	Refuse any
)
