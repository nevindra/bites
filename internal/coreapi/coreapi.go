// Package coreapi is the single typed internal contract between the root bites package and the
// first-party packages beside it (bites/session, bites/seal, bites/middleware, bites/limit,
// bites/idempotency, bites/job, bites/observe, bites/bitetest). It consolidates the former
// internal/corehook, internal/limithook, internal/mwhook, internal/sessionhook, internal/clockhook
// and internal/jobhook packages into one place with typed generic hook structs instead of untyped
// any globals.
//
// It is internal so that no application outside this module can reach it: what it opens (the slab,
// the engine's pending buffers, Set-Cookie after a handler, built-in routes, shutdown drains) is
// what ADR 0008 and ADR 0022 keep from user code.
package coreapi

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"reflect"
	"sync/atomic"
	"time"

	"github.com/nevindra/bites/internal/clock"
	"github.com/nevindra/bites/internal/contract"
)

// The query parameters a signed URL carries (ADR 0101), which the core reserves on a route behind
// seal.SignedURL.
const (
	SignExpiresParam   = "expires"
	SignSignatureParam = "signature"
)

// ErrShed is limit.ErrShed. It lives here so that observe.Metrics can count a shed request
// (errors.Is on an Outcome's Err) without importing limit.
var ErrShed = errors.New("bites: the request was shed by a concurrency limit")

// Plain Go helpers (no bites types). Set once by bites.init.
var (
	// Fail panics with a *bites.RegistrationError whose text is msg (ADR 0007).
	Fail func(msg string)
	// Refuse returns a *bites.RegistrationError whose text is msg.
	Refuse func(msg string) error
	// RefuseMiddleware panics with a *bites.RegistrationError naming fn and callerWhere().
	RefuseMiddleware func(fn, message string)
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
	// RouteParts reads a bites.Route[In] (route) for the values of *In (in).
	RouteParts func(route, in any) (Link, error)

	// Unmanaged looks at v, a value that what names, used with ctx (ADR 0079). decided is false
	// while ctx belongs to no app, or to one whose Components are not fixed yet. warn is then nil,
	// and otherwise logs that v was never given to app.Manage, when that loses something.
	Unmanaged func(ctx context.Context, v any, what string) (warn func(), decided bool)

	// HoldClock marks one run of a job that a timer of clk started, and returns the function that
	// marks it ended. Nil when bitetest is not linked.
	HoldClock func(clk any) (release func())
)

// FirstUse looks once, at the first use with a context of an app, for a value that was given to
// a taker with no app at Registration (cache.New, a Topics, Rate.Allow) and never to app.Manage.
// Once it has looked, Check is one atomic load, and it never allocates for a value that was.
type FirstUse struct{ done atomic.Bool }

// Check is the look: v is what the value's maker named what was given.
func (f *FirstUse) Check(ctx context.Context, v any, what string) {
	if !f.done.Load() {
		f.look(ctx, v, what)
	}
}

func (f *FirstUse) look(ctx context.Context, v any, what string) {
	warn, decided := Unmanaged(ctx, v, what)
	if decided && f.done.CompareAndSwap(false, true) && warn != nil {
		warn()
	}
}

// RunClock is HoldClock that never returns nil: a no-op when clk is not a test clock.
func RunClock(clk any) func() {
	if HoldClock != nil {
		if r := HoldClock(clk); r != nil {
			return r
		}
	}
	return func() {}
}

// AppHooks are the operations on *bites.App.
type AppHooks[A any] struct {
	Log             func(*A) *slog.Logger
	Clock           func(*A) clock.Clock
	Context         func(*A) context.Context
	Checked         func(*A) bool
	OriginList      func(*A) (list []string, anyOrigin, set bool)
	ProviderOf      func(*A, reflect.Type) (owner, where string, ok bool)
	SessionByCookie func(*A, string) (owner, where string, ok bool)
	Uses            func(*A, any, string, string)
	AmendProvider   func(*A, reflect.Type, contract.ProviderExtras)
	OnShutdown      func(*A, func()) (drained bool)
}

var appHooks any

// SetApp registers the AppHooks implementation. Called once by bites.init.
func SetApp[A any](h *AppHooks[A]) { appHooks = h }

// GetApp returns the registered AppHooks for *bites.App.
func GetApp[A any]() *AppHooks[A] {
	h, ok := appHooks.(*AppHooks[A])
	if !ok {
		panic("coreapi: bites has not registered AppHooks")
	}
	return h
}

// ReqHooks are the operations on bites.Request (parameterised by bites.App and bites.Request).
type ReqHooks[A, R any] struct {
	AppOf          func(R) *A
	Headers        func(R) string
	AppOrigins     func(R) []string
	EndTime        func(R) time.Time
	Logger         func(R) *slog.Logger
	AddFaultHeader func(R, string, string)
	Reserve        func(R, int) []byte
	MarkPrivate    func(R)
	VaryCookie     func(R)
	SetTrace       func(R, string)
	Route          func(R) (pattern string, live bool)
	ReadBody       func(R) (body []byte, status int, reason string)
	// SetProbe turns a probe of the request on or off (ADR 0090). While it is on, the rest of the
	// chain runs as for any request, the inner middleware and the route's Providers and policies
	// included, but the Input is not decoded and the handler is not called: a 204 stands in its
	// place, no Provider's After step runs, and the caller drops it.
	SetProbe func(R, bool)
	// Probe reports whether a probe is on, and whether the last run of the route in it got past
	// the Providers and policies to where the handler would have run.
	Probe func(R) (on, reached bool)
}

var reqHooks any

// SetReq registers the ReqHooks implementation. Called once by bites.init.
func SetReq[A, R any](h *ReqHooks[A, R]) { reqHooks = h }

// GetReq returns the registered ReqHooks for bites.App and bites.Request.
func GetReq[A, R any]() *ReqHooks[A, R] {
	h, ok := reqHooks.(*ReqHooks[A, R])
	if !ok {
		panic("coreapi: bites has not registered ReqHooks")
	}
	return h
}

// Kind is what an answer from the middleware chain is, as RespHooks.Answer reads it.
type Kind uint8

const (
	// Other is an answer that is neither Pending nor Fresh: a problem+json, the zero Response, or
	// an answer whose request was already answered.
	Other Kind = iota
	// Pending is the answer the rest of the chain produced, whose body and header lines the
	// engine holds.
	Pending
	// Fresh is an answer a middleware built (NewResponse, SetBody), whose body is a string.
	Fresh
)

// RespHooks are the operations on bites.Response.
type RespHooks[Res any] struct {
	HeadBlock func(Res) []byte
	Answer    func(Res) (kind Kind, body, lines []byte, text string)
	Pair      func(Res, int) (name, value string, ok bool)
}

var respHooks any

// SetResp registers the RespHooks implementation. Called once by bites.init.
func SetResp[Res any](h *RespHooks[Res]) { respHooks = h }

// GetResp returns the registered RespHooks for bites.Response.
func GetResp[Res any]() *RespHooks[Res] {
	h, ok := respHooks.(*RespHooks[Res])
	if !ok {
		panic("coreapi: bites has not registered RespHooks")
	}
	return h
}

// KeyHooks are the operations on []bites.Key.
type KeyHooks[K any] struct {
	CheckKeys func([]K) string
}

var keyHooks any

// SetKeys registers the KeyHooks implementation. Called once by bites.init.
func SetKeys[K any](h *KeyHooks[K]) { keyHooks = h }

// GetKeys returns the registered KeyHooks for bites.Key.
func GetKeys[K any]() *KeyHooks[K] {
	h, ok := keyHooks.(*KeyHooks[K])
	if !ok {
		panic("coreapi: bites has not registered KeyHooks")
	}
	return h
}

// CookieHooks are the operations on bites.SetCookie.
type CookieHooks[C any] struct {
	CookieText func(C) (string, error)
}

var cookieHooks any

// SetCookies registers the CookieHooks implementation. Called once by bites.init.
func SetCookies[C any](h *CookieHooks[C]) { cookieHooks = h }

// GetCookies returns the registered CookieHooks for bites.SetCookie.
func GetCookies[C any]() *CookieHooks[C] {
	h, ok := cookieHooks.(*CookieHooks[C])
	if !ok {
		panic("coreapi: bites has not registered CookieHooks")
	}
	return h
}

// RouteHooks are the operations on *bites.Router, bites.RouteOption, bites.Policy and bites.Request.
type RouteHooks[Rtr, Opt, Pol, Req any] struct {
	URLPolicy    func(label, where string, signer any, check func(context.Context, Req) error) Pol
	ServeBuiltin func(*Rtr, Builtin, []Opt)
}

var routeHooks any

// SetRoutes registers the RouteHooks implementation. Called once by bites.init.
func SetRoutes[Rtr, Opt, Pol, Req any](h *RouteHooks[Rtr, Opt, Pol, Req]) { routeHooks = h }

// GetRoutes returns the registered RouteHooks.
func GetRoutes[Rtr, Opt, Pol, Req any]() *RouteHooks[Rtr, Opt, Pol, Req] {
	h, ok := routeHooks.(*RouteHooks[Rtr, Opt, Pol, Req])
	if !ok {
		panic("coreapi: bites has not registered RouteHooks")
	}
	return h
}

// LimitDecl is what a limiter's Middleware declares through Describe: the public part of its
// bites.MiddlewareInfo, and the parts only the core reads.
type LimitDecl struct {
	Name    string // MiddlewareInfo.Name: "limit.Rate", "limit.Concurrency"
	Answers []int  // MiddlewareInfo.Answers
	Room    int    // bytes it writes in the request's slab, reserved at Registration
	Shed    bool   // its 503 is the ServiceUnavailable answer, with Retry-After

	// Store is the store the limiter was given, nil for none, which the app it is bound to holds
	// to Manage (ADR 0079); StoreWhat and StoreWhere name the call that took it.
	Store                 any
	StoreWhat, StoreWhere string

	// Kind and Limiter name the limiter for the check that two limiters the app can see do not
	// share one name ("rate limiter", "login"); Same is the limiter itself, so the same limiter
	// given to several scopes is one limit and not a clash.
	Kind, Limiter string
	Same          any

	// Why ends the refusal of a second limiter of Kind named Limiter.
	Why string
}

// LimitHooks describes a limiter's MiddlewareInfo.
type LimitHooks[MWInfo any] struct {
	Describe func(LimitDecl) MWInfo
}

var limitHooks any

// SetLimit registers the LimitHooks implementation. Called once by bites.init.
func SetLimit[MWInfo any](h *LimitHooks[MWInfo]) { limitHooks = h }

// GetLimit returns the registered LimitHooks for bites.MiddlewareInfo.
func GetLimit[MWInfo any]() *LimitHooks[MWInfo] {
	h, ok := limitHooks.(*LimitHooks[MWInfo])
	if !ok {
		panic("coreapi: bites has not registered LimitHooks")
	}
	return h
}

// SessionHooks is set by bites/session and read by bites/bitetest for Client.ActingAs.
type SessionHooks[A, C any] struct {
	Issue func(app *A, sessions, value any) (C, error)
}

var sessionHooks any

// SetSession registers the SessionHooks implementation. Called once by session.init.
func SetSession[A, C any](h *SessionHooks[A, C]) { sessionHooks = h }

// TryGetSession returns the registered SessionHooks, or nil when bites/session is not linked.
func TryGetSession[A, C any]() *SessionHooks[A, C] {
	h, _ := sessionHooks.(*SessionHooks[A, C])
	return h
}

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

// Declaration is what a first-party middleware declares beyond its MiddlewareInfo.
type Declaration struct {
	// Why is why the middleware's Place is what it is, said in the refusal of a misplaced one.
	Why string
	// Methods are the methods the middleware's Answers are for. Nil is every method.
	Methods []string
	// Room is the bytes the middleware writes in the request's slab, reserved at Registration.
	Room int
	// Fix says what to do instead, in the refusal of a misplaced one.
	Fix string
	// WritesOnly: the Answers are only for methods other than GET, HEAD, OPTIONS and TRACE.
	WritesOnly bool
	// ReadsBody: it reads the request body on routes of its Methods, so MaxBody and BodyTimeout
	// bound it on a route whose Input has no Body.
	ReadsBody bool
	// Bind checks the middleware against the app's own settings; app is a *bites.App.
	Bind func(app any) error
	// OnRoute checks a typed route the middleware is on, at Registration.
	OnRoute func(Route) error
	// Headers are request header parameters the middleware reads on routes of its Methods.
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
	WritesLater    bool
	BodyInParts    bool
	Method         string
	KeyIn, KeyName string
	// Own reports that the middleware was given in the route's own options, not to a Router or by
	// UseEach.
	Own bool
	// Deadline is the longest the route's handler may run: its Timeout, or else
	// Limits.HandlerTimeout and the BodyTimeout of a route with a body; 0 for a route with none.
	Deadline time.Duration
}

// Declarer is a Middleware that declares a Declaration. Only a package of this module can
// implement it, since its method returns a type of an internal package.
type Declarer interface {
	FirstParty() Declaration
}

// JobSpec is the Service a job.Task is: its name and its two functions. The zero JobSpec is the
// zero Task.
type JobSpec struct {
	Name        string
	Start, Stop func(ctx context.Context) error
}

// JobBase is embedded by job.Task so App.Manage recognises it without root bites importing job.
type JobBase struct{ spec JobSpec }

// NewJob returns the JobBase of a task that is s.
func NewJob(s JobSpec) JobBase { return JobBase{s} }

// JobSpecOf is the JobSpec of b.
func JobSpecOf(b JobBase) JobSpec { return b.spec }

func (b JobBase) carried() JobSpec { return b.spec }

type jobCarrier interface{ carried() JobSpec }

// JobOf returns the JobSpec of a value that embeds JobBase.
func JobOf(v any) (JobSpec, bool) {
	c, ok := v.(jobCarrier)
	if !ok {
		return JobSpec{}, false
	}
	return c.carried(), true
}
