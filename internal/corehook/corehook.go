// Package corehook is the door through which the first-party packages that live beside the root
// package (bites/session, bites/seal, bites/middleware, bites/job, bites/observe) reach what only
// bites holds: the request behind a Request, an App's clock, logger and Providers, the policy a
// route states, and the refusal of a Registration mistake (ADR 0124). bites fills it when it is
// imported, as internal/limithook and internal/mwhook are filled.
//
// It is internal so that no application can reach it: what it opens (the slab, the Set-Cookie
// added after a handler, a route the app registers for itself) is what ADR 0008 and ADR 0022 keep
// from user code, and a package of this module is the only caller. The variables typed any take a
// type of package bites, which this package cannot import; each comment gives the type the caller
// asserts, and a wrong one fails that package's initialisation, not a request.
package corehook

import (
	"context"
	"net/url"
	"reflect"

	"github.com/nevindra/bites/internal/clock"
)

// The query parameters a signed URL carries (ADR 0101), which the core reserves on a route behind
// seal.SignedURL.
const (
	SignExpiresParam   = "expires"
	SignSignatureParam = "signature"
)

var (
	// Fail panics with a *bites.RegistrationError whose text is msg (ADR 0007).
	Fail func(msg string)
	// Where is "file.go:line" of the application's call into the framework.
	Where func() string
	// Absent is the 401 of a request with no credential, which wraps bites.ErrNoCredential.
	Absent func(detail string) error
	// CtxClock is the clock of the app ctx belongs to, nil when ctx belongs to none.
	CtxClock func(ctx context.Context) clock.Clock
	// TypeLabel is how a refusal names a type.
	TypeLabel func(t reflect.Type) string
	// IsToken reports whether s is an HTTP token.
	IsToken func(s string) bool
	// ValidCookieName reports whether s can name a cookie.
	ValidCookieName func(s string) bool
	// CutLine is the value of the next Cookie line of a block of header lines, the rest of the
	// block, and whether there was one.
	CutLine func(block string) (value, rest string, ok bool)
	// BadOrigin says why s is not a full origin, or "" when it is.
	BadOrigin func(s string) string
	// EditDistance is how far apart two strings are, for a "did you mean".
	EditDistance func(a, b string) int

	// CheckKeys is func([]bites.Key) string: the first mistake in the keys as a sentence, or "".
	CheckKeys any

	// Of a bites.Request.

	// Headers is func(bites.Request) string: the header lines as received.
	Headers any
	// AppOrigins is func(bites.Request) []string: the app's Options.Origins list, nil when none.
	AppOrigins any
	// EndTime is func(bites.Request) time.Time: when an observed request ended, on the app's clock.
	EndTime any
	// AppLogger is func(bites.Request) *slog.Logger: the logger of the request's app.
	AppLogger any
	// AddFaultHeader is func(bites.Request, name, value string): a header for the 500 the engine
	// writes after a panic.
	AddFaultHeader any
	// Reserve is func(bites.Request, n int) []byte: n bytes of the request's slab, nil when the
	// request is no longer being served.
	Reserve any
	// MarkPrivate is func(bites.Request): no cache keeps the answer.
	MarkPrivate any
	// SetLateCookie is func(bites.Request, name, text string): a Set-Cookie added to the answer
	// when its status is under 400 and the handler set no cookie of that name.
	SetLateCookie any
	// SetTrace is func(bites.Request, encoded string): replaces the request's encoded trace
	// context (internal/traceparent), "" removing it.
	SetTrace any

	// HeadBlock is func(bites.Response) []byte: the header lines the handler wrote into the head.
	HeadBlock any

	// Of an *bites.App.

	// AppLog is func(*bites.App) *slog.Logger.
	AppLog any
	// AppOriginList is func(*bites.App) (list []string, any, set bool): Options.Origins and
	// Options.AnyOrigin.
	AppOriginList any
	// AppClock is func(*bites.App) clock.Clock.
	AppClock any
	// Checked is func(*bites.App) bool: Check has run.
	Checked any
	// ProviderByOwner is func(app *bites.App, prefix string) (owner, where string, ok bool): the
	// Provider the framework registered whose owner begins with prefix.
	ProviderByOwner any
	// Uses is func(app *bites.App, v any, what, where string): v was handed to the app, so it
	// must be Managed when it brings migrations.
	Uses any
	// CrossSite is func(*bites.App): a session cookie is SameSite=None.
	CrossSite any
	// AmendProvider is func(*bites.App, reflect.Type, contract.ProviderExtras): the app's Provider
	// of the type carries the extras.
	AmendProvider any
	// AppContext is func(*bites.App) context.Context: a context whose clock and logger are the
	// app's, outside a request.
	AppContext any
	// CookieText is func(bites.SetCookie) (string, error): the Set-Cookie value.
	CookieText any

	// Of routes.

	// URLPolicy is func(label, where string, signer any, check func(context.Context,
	// bites.Request) error) bites.Policy: the policy of a signed URL, which the routes reserve
	// the two query parameters for and seal's SignURL finds again by signer.
	URLPolicy any
	// RouteParts reads a bites.Route[In] (route) for the values of *In (in).
	RouteParts func(route, in any) (Link, error)
	// ServeBuiltin is func(r *bites.Router, b Builtin, opts []bites.RouteOption): a GET route the
	// app registers for itself.
	ServeBuiltin any
)

// Link is what seal needs of a route to sign its URL.
type Link struct {
	Method, Path string
	Query        url.Values
	// Signer is the value the route's signed-URL policy was given, nil when it has none.
	Signer any
	// Fail is the route's *bites.LinkError saying reason.
	Fail func(reason string) error
}

// Builtin is a route the app registers for itself: GET Path, answering what Write appends.
type Builtin struct {
	// Call names the application's call in refusals, "ServeMetrics"; Name is RouteInfo.Builtin.
	Call, Name, Path, ContentType string
	// Problem refuses the route at Check when not "".
	Problem string
	// Write appends the body to b.
	Write func(b []byte) []byte
}

// RouteChecker is an Observer that checks itself against the app's routes at Check. Each string is
// one refusal.
type RouteChecker interface {
	CheckRoutes(patterns []string, health []HealthPath) []string
}

// HealthPath is a path of Options.Health and the name of its field.
type HealthPath struct{ Name, Path string }
