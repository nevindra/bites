package bites

import (
	"context"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nevindra/bites/internal/coreapi"
)

// How a Middleware states what Registration must know about it (ADR 0022): a MiddlewareInfo, read
// through the optional Describer interface. The first-party middleware use the same door, so a
// middleware is never recognised by its code, and one wrapped with Wrap keeps what it declared.

// MiddlewareFunc makes a function a Middleware, as http.HandlerFunc makes one a Handler:
//
//	app.Use(bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
//		res := next.Call(ctx)
//		res.AddHeader("X-Served-By", "a")
//		return res, nil
//	}))
//
// It declares nothing: to state an answer or a placement, implement Describer on a type of your
// own, or Wrap the middleware whose MiddlewareInfo should be kept. A nil MiddlewareFunc is refused
// where it is given, as a nil Middleware is.
type MiddlewareFunc func(ctx context.Context, req Request, next Next) (Response, error)

// Serve calls f.
func (f MiddlewareFunc) Serve(ctx context.Context, req Request, next Next) (Response, error) {
	return f(ctx, req, next)
}

// Describer is a Middleware that states what Registration must know about it (ADR 0022): the
// statuses it may answer instead of the route, for the API document, and where it may be given.
// Describe is called at Registration, each time the middleware is given to a scope and when the
// API document is built, and never for a request; it must return the same MiddlewareInfo each time.
type Describer interface {
	Describe() MiddlewareInfo
}

// MiddlewareInfo is what a Middleware states about itself (ADR 0022). The zero MiddlewareInfo states
// nothing, as a Middleware that is not a Describer does; any other needs a Name, or the middleware
// is refused where it is given.
type MiddlewareInfo struct {
	// Name names the middleware in a refusal ("limit.Rate", "audit"). It is required as soon as
	// anything else is declared.
	Name string

	// Answers are the statuses the middleware may answer instead of the route, each from 200 to
	// 599. The API document lists each on every route the middleware is on, as a problem+json,
	// unless the route lists that status already; a 429 is documented with the rate limit's
	// headers, as ErrorStatuses(429) is. Nil declares none.
	Answers []int

	// Place is where the middleware may be given: AnyScope, the zero value, is anywhere; AppOnly is
	// App.Use only; NotOnApp is a Router or a route only; First is App.Use only, and only as the
	// first middleware the app is given. Given elsewhere it is refused at Registration, naming
	// Name and where it belongs.
	Place Placement

	// What only a first-party middleware declares: each reaches the chain's state or the route's
	// plan, which a middleware outside this module cannot (ADR 0022, ADR 0032). The ones in a
	// package of their own reach these fields through internal/coreapi, whose Declarer infoOf
	// reads.
	room       int                         // bytes it writes in the request's slab, reserved at Registration so they cost no allocation
	writesOnly bool                        // Answers are only for methods other than GET, HEAD, OPTIONS and TRACE (CSRF)
	readsBody  bool                        // it reads the request body on its methods (idempotency)
	methods    []string                    // Answers are only for these methods; nil is every method (idempotency: POST and PATCH)
	shed       bool                        // its 503 is the ServiceUnavailable answer, with Retry-After (limit.Concurrency)
	why        string                      // why Place, said in the refusal
	fix        string                      // what to do instead, said in the refusal in place of the plain one
	bind       func(a *App) error          // a check against the app's own settings (CSRF reading the app's origins)
	onRoute    func(r coreapi.Route) error // a check against each typed route it is on (idempotency)
	headers    []coreapi.HeaderParam       // request headers the middleware reads on its Methods (idempotency)
	limit      *limitDecl                  // a limiter of package limit, whose name no other limiter the app can see may have
}

// Placement is where a Middleware may be given (MiddlewareInfo.Place).
type Placement uint8

const (
	// AnyScope is the zero Placement: the app, a group or a route.
	AnyScope Placement = iota
	// AppOnly is App.Use only, for a middleware that must see requests no route matches (CORS
	// answers a preflight, an OPTIONS request no route has).
	AppOnly
	// NotOnApp is a Router or a route only (Router.Use, Use, UseEach), for a middleware that needs
	// the route it runs for (bites/idempotency keeps an answer for each route).
	NotOnApp
	// First is App.Use only, as the first middleware the app is given (the first argument of the
	// first call), for a middleware that every other must run inside so that every answer, a 404
	// and a preflight included, carries what it adds (RequestID). A middleware given before it is
	// refused at Registration, naming both.
	First
)

// String is the Placement's Go name: "AnyScope", "AppOnly", "NotOnApp" or "First".
func (p Placement) String() string {
	switch p {
	case AnyScope:
		return "AnyScope"
	case AppOnly:
		return "AppOnly"
	case NotOnApp:
		return "NotOnApp"
	case First:
		return "First"
	}
	return "Placement(" + strconv.Itoa(int(p)) + ")"
}

// Wrap returns a Middleware that runs fn in place of inner and keeps inner's MiddlewareInfo, so a
// middleware wrapped in a function of the application's (to log around it, to skip it for some
// requests) keeps its answers in the API document, its placement check and, for a first-party
// one, its room in the request's slab:
//
//	limit := limiter.Middleware()
//	logged := bites.Wrap(limit, func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
//		res, err := limit.Serve(ctx, req, next)
//		if res.Status() == 429 {
//			slog.InfoContext(ctx, "rate limited", "path", req.Path())
//		}
//		return res, err
//	})
//
// fn runs inner itself, by calling inner.Serve(ctx, req, next) where it wants it to run; Wrap
// cannot check that it does, so a fn that never runs inner states answers it never gives. A
// MiddlewareFunc of the same function would declare nothing. It panics when inner or fn is nil.
func Wrap(inner Middleware, fn func(ctx context.Context, req Request, next Next) (Response, error)) Middleware {
	switch {
	case isNilMiddleware(inner):
		refuseMiddleware("Wrap", "the inner middleware is nil: give the Middleware whose MiddlewareInfo the wrapper keeps")
	case fn == nil:
		refuseMiddleware("Wrap", "the function is nil: give the function that runs in place of inner and calls inner.Serve")
	}
	return &wrapped{inner: inner, fn: fn}
}

// wrapped is the Middleware Wrap returns.
type wrapped struct {
	inner Middleware
	fn    func(ctx context.Context, req Request, next Next) (Response, error)
}

func (w *wrapped) Serve(ctx context.Context, req Request, next Next) (Response, error) {
	return w.fn(ctx, req, next)
}

func (w *wrapped) Describe() MiddlewareInfo { return infoOf(w.inner) }

// isNilMiddleware reports whether m is nil, or holds a nil function or pointer.
func isNilMiddleware(m Middleware) bool {
	if m == nil {
		return true
	}
	switch v := reflect.ValueOf(m); v.Kind() {
	case reflect.Func, reflect.Pointer, reflect.Map, reflect.Slice, reflect.Chan, reflect.Interface:
		return v.IsNil()
	}
	return false
}

// infoOf is m's MiddlewareInfo, the zero one when m is not a Describer, with what a first-party
// middleware of another package of this module declared through internal/coreapi. Registration
// only.
func infoOf(m Middleware) MiddlewareInfo {
	var d MiddlewareInfo
	if x, ok := m.(Describer); ok {
		d = x.Describe()
	}
	if x, ok := m.(coreapi.Declarer); ok {
		fp := x.FirstParty()
		d.why, d.methods, d.onRoute, d.fix, d.headers = fp.Why, fp.Methods, fp.OnRoute, fp.Fix, fp.Headers
		d.writesOnly = d.writesOnly || fp.WritesOnly
		d.readsBody = fp.ReadsBody
		if fp.Room != 0 {
			d.room = fp.Room
		}
		if bind := fp.Bind; bind != nil {
			d.bind = func(a *App) error { return bind(a) }
		}
	}
	return d
}

// checkMiddleware is Registration's look at middleware number n given to a scope: it is not
// nil, and its MiddlewareInfo can be kept. It returns the MiddlewareInfo, or the refusal.
func checkMiddleware(m Middleware, n int) (MiddlewareInfo, error) {
	if isNilMiddleware(m) {
		return MiddlewareInfo{}, refusalf("middleware %d is nil", n)
	}
	d := infoOf(m)
	if strings.TrimSpace(d.Name) == "" {
		if len(d.Answers) > 0 || d.Place != AnyScope || d.room != 0 || d.bind != nil || d.onRoute != nil {
			return d, refusalf("middleware %d (%T) declares something but has no MiddlewareInfo.Name: give the name a refusal calls it by, such as \"audit\"", n, m)
		}
		return d, nil
	}
	if d.Place > First {
		return d, refusalf("middleware %d is %s, whose MiddlewareInfo.Place is %s: give AnyScope, AppOnly, NotOnApp or First", n, d.Name, d.Place)
	}
	for i, st := range d.Answers {
		if st < 200 || st > 599 {
			return d, refusalf("middleware %d is %s, whose MiddlewareInfo.Answers[%d] is %d, which is not a status: give statuses from 200 to 599", n, d.Name, i, st)
		}
	}
	return d, nil
}

// misplaced says why d may not be given to the scope, onApp being whether it is the app, and
// what to do instead; "" when it may.
func (d *MiddlewareInfo) misplaced(onApp bool) string {
	var fix string
	switch {
	case d.Place == AppOnly && !onApp:
		fix = "give it to App.Use"
	case d.Place == First && !onApp:
		fix = "give it to App.Use, as the first middleware the app is given"
	case d.Place == NotOnApp && onApp:
		fix = "give it to a group or a route with Use"
	default:
		return ""
	}
	if d.fix != "" {
		fix = d.fix
	}
	why := ""
	if d.why != "" {
		why = " (" + d.why + ")"
	}
	return d.Name + ", declared " + d.Place.String() + why + ": " + fix
}

// docAnswer is a status a middleware on a route declared, as the API document states it.
type docAnswer struct {
	status     int
	writesOnly bool     // only on a method other than GET, HEAD, OPTIONS and TRACE
	methods    []string // only on these methods; nil is every method
	shed       bool     // the ServiceUnavailable answer, with Retry-After
}

// docHeader is a request header parameter a middleware declared for the API document.
type docHeader struct {
	param      coreapi.HeaderParam
	writesOnly bool
	methods    []string
}

// declaredHeaders is the request header parameters the middleware among mw declared.
func declaredHeaders(mw []Middleware) []docHeader {
	var out []docHeader
	for _, m := range mw {
		d := infoOf(m)
		for _, h := range d.headers {
			out = append(out, docHeader{param: h, writesOnly: d.writesOnly, methods: d.methods})
		}
	}
	return out
}

// declaredAnswers is what the middleware among mw declared they may answer (ADR 0069).
func declaredAnswers(mw []Middleware) []docAnswer {
	var out []docAnswer
	for _, m := range mw {
		d := infoOf(m)
		for _, st := range d.Answers {
			out = append(out, docAnswer{status: st, writesOnly: d.writesOnly, methods: d.methods, shed: d.shed && st == 503})
		}
	}
	return out
}

// checkOnRoute runs the checks the middleware of a typed route declared against its plans and the
// longest its handler may run (deadlineOf).
func checkOnRoute(cfg *routeConfig, deadline time.Duration, method string, in *inputPlan, out *outPlan, provs []*providerDef) error {
	r := coreapi.Route{WritesLater: out.wk >= wrapFile, Method: method, Deadline: deadline}
	r.KeyIn, r.KeyName = keyOutsideAuthorization(provs)
	if in.body != nil {
		switch in.body.kind {
		case bodyUpload, bodyMultipart, bodyReader:
			r.BodyInParts = true
		}
	}
	for i, m := range cfg.mw {
		if d := infoOf(m); d.onRoute != nil {
			r.Own = i >= cfg.ownFrom && i < cfg.ownTo
			if err := d.onRoute(r); err != nil {
				return err
			}
		}
	}
	return nil
}

// bindMiddleware is Registration's look at the middleware a scope is given against the app's own
// settings: a CSRF with no origins of its own reads the app's list (ADR 0057), and a limiter's
// name is one no other limiter the app was given has (ADR 0055). where is the line of the
// registration that gives mw. It returns the refusal, or nil.
func (a *App) bindMiddleware(mw []Middleware, where string) error {
	if err := a.checkLimitNames(mw, where); err != nil {
		return err
	}
	for i, m := range mw {
		d := infoOf(m)
		// Only App.Use reaches here with a First middleware, the others having been refused by
		// misplaced, so a.mw is what the app has been given before mw.
		if d.Place == First && len(a.mw)+i > 0 {
			why := ""
			if d.why != "" {
				why = " (" + d.why + ")"
			}
			return refusalf("middleware %d is %s, declared First%s: it was given after %s: give %s as the first argument of the app's first Use call, before every other middleware", i+1, d.Name, why, a.firstGiven(mw, i), d.Name)
		}
		if d.bind != nil {
			if err := d.bind(a); err != nil {
				return err
			}
		}
	}
	return nil
}

// firstGiven names the middleware that was given to the app before middleware number i of mw: the
// one before it in mw, or the first the app already had.
func (a *App) firstGiven(mw []Middleware, i int) string {
	var m Middleware
	switch {
	case len(a.mw) > 0:
		m = a.mw[0]
	default:
		m = mw[0]
	}
	if n := infoOf(m).Name; n != "" {
		return n
	}
	return fmt.Sprintf("a middleware of type %T", m)
}

// keyOutsideAuthorization is where the first credential the route's Providers and policies declare
// that is in neither Authorization nor a cookie is read from, or two empty strings. provs is what
// the route compiled, the entry addAuthDoc appends among them.
func keyOutsideAuthorization(provs []*providerDef) (in, name string) {
	for _, p := range provs {
		if p.auth == nil {
			continue
		}
		for _, alt := range p.auth.alts {
			for _, c := range alt.creds {
				switch {
				case c.typ == "http": // bearer and basic are read from Authorization
				case c.typ != "apiKey":
					return c.typ, ""
				case c.in == "cookie":
				case c.in == "header" && (foldEq(c.name, "Authorization") || foldEq(c.name, "Cookie")):
				default:
					return c.in, c.name
				}
			}
		}
	}
	return "", ""
}

// The first-party middleware of ADR 0032 are in packages of their own (CORS and RequestID in
// bites/middleware, AccessLog in bites/observe, ADR 0124); Timeout is a route option of this one.
// A package of this module reaches the app's logger, clock and the request's slab through
// internal/coreapi, without widening the public API (ADR 0022).

// refuseMiddleware panics with a RegistrationError for a first-party middleware that was given a
// configuration that cannot work (ADR 0007). fn is the constructor ("CORS"), and the message
// ends with the line the application called the constructor from.
func refuseMiddleware(fn, format string, args ...any) {
	panic(&RegistrationError{msg: fn + ": " + fmt.Sprintf(format, args...) + "\n\tregistered at " + callerWhere()})
}

// isToken reports whether s is an HTTP token (RFC 9110 5.6.2): a header name or a method.
func isToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
		case strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0:
		default:
			return false
		}
	}
	return true
}

// limitDecl is what a limiter of package limit declares beyond its MiddlewareInfo: its kind,
// its name and the limiter itself, for the check that two limiters the app can see do not share a
// name (ADR 0055).
type limitDecl struct {
	kind, name string
	same       any
	why        string
}

// limitSeen is the first limiter of a kind and name the app was given, and where.
type limitSeen struct {
	same  any
	where string
}

// checkLimitNames refuses a limiter among mw whose kind and name another limiter the app was
// given already has; the same limiter given again is one limit shared, not a clash. where is the
// line of the registration that gives mw. The Registration lock is held.
func (a *App) checkLimitNames(mw []Middleware, where string) error {
	for _, m := range mw {
		d := infoOf(m).limit
		if d == nil {
			continue
		}
		k := d.kind + "\x00" + d.name
		seen, ok := a.limitNames[k]
		if !ok {
			if a.limitNames == nil {
				a.limitNames = map[string]limitSeen{}
			}
			a.limitNames[k] = limitSeen{same: d.same, where: where}
			continue
		}
		if seen.same != d.same {
			return refusalf("%s %q is given here and another %s named %q at %s: %s; give each its own Name, or give the one limiter to both scopes to share one limit", d.kind, d.name, d.kind, d.name, seen.where, d.why)
		}
	}
	return nil
}

// drainSet is the drain functions of the concurrency limiters an app has served a request
// through, so Shutdown can tell their waiting requests to go (ADR 0091).
type drainSet struct {
	mu      sync.Mutex
	list    []func()
	drained bool
}

// add records drain and reports whether the app has already drained its limiters.
func (s *drainSet) add(drain func()) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.list = append(s.list, drain)
	return s.drained
}

// drain sends away the requests waiting behind every limiter the app has seen.
func (s *drainSet) drain() {
	s.mu.Lock()
	s.drained = true
	list := append([]func(){}, s.list...)
	s.mu.Unlock()
	for _, f := range list {
		f()
	}
}
