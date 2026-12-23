package bites

import (
	"context"
	"encoding"
	"fmt"
	"math"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"github.com/nevindra/bites/internal/contract"
	"github.com/nevindra/bites/internal/coreapi"
	"github.com/nevindra/bites/internal/router"
	"github.com/nevindra/bites/internal/wire"
)

// Router is where routes are added (ADR 0102, ADR 0048). The only way to get one is App.Public
// or App.Require, so a route that states no policy does not compile: there is no route method on
// App. A Router made by Require runs every policy it was given, in order, before the Input is
// decoded; one made by Public runs none. A Router made from another by Group or Require keeps its
// policies, its middleware and its Providers, and adds its own after them: a Router can be closed
// further, never opened.
//
// A route method records the route and returns at once; the app compiles every route when its
// Check runs (ListenAndServe, Serve and bitetest call it), so the order of Use, UseEach, Provide
// and the routes never matters. A mistake that depends on nothing else (a nil handler, a pattern
// that is not a pattern) panics at the call with its line; every other one is returned by Check,
// all of them together, each with its line. A route method called after Check panics. A nil
// *Router panics at the call, naming it.
type Router struct {
	app    *App
	parent *Router
	full   string        // the path prefix of this Router and of every Router it was made from
	opts   []RouteOption // its own scope: its policies or Public first, then Use, UseEach and Provide in call order
	provs  []*providerDef
	where  string // the call that made it

	required []*policyDef // the policies given to the Require that made it, nil for every other
}

// Policy is a check a route runs before its Input is decoded (ADR 0102): a nil error allows the
// request, an error is the answer. It is given to App.Require or Router.Require, which is the only
// way a route gets one. Make one with Allow; the zero Policy is refused by Require.
type Policy struct {
	def   *policyDef
	where string
}

// Public returns a Router whose routes anyone may call: they run no policy (ADR 0102). The routes
// of a public API, the sign-in route, a health page: everything that is meant to be open goes on
// a Router from Public, and nothing else does. Middleware and Providers given to the app reach it.
func (a *App) Public() *Router {
	where := callerWhere()
	a.refuseLate("Public", where)
	return &Router{app: a, opts: []RouteOption{publicOption(where)}, where: where}
}

// Require returns a Router whose routes run p and every policy in more, in order, before the
// Input is decoded; each must allow (ADR 0102). The first policy is not variadic, so Require()
// with no policy does not compile. A zero Policy panics, naming its position.
func (a *App) Require(p Policy, more ...Policy) *Router {
	where := callerWhere()
	a.refuseLate("Require", where)
	return &Router{app: a, opts: policyOptions("Require", where, a.nextSeq(), p, more), where: where, required: defsOf(p, more)}
}

// Require returns a Router whose routes run the policies of r and then p and every policy in more
// (chi's With): the routes under it are closed further. It has r's prefix, middleware and
// Providers. A zero Policy panics, naming its position.
func (r *Router) Require(p Policy, more ...Policy) *Router {
	where := callerWhere()
	a := r.mustApp("Require", where)
	a.refuseLate("Require", where)
	return &Router{app: a, parent: r, full: r.full, opts: policyOptions("Require", where, a.nextSeq(), p, more), where: where, required: defsOf(p, more)}
}

// Group returns a Router whose routes start with prefix, under r's own prefix, with r's policies,
// middleware and Providers (chi's Route, gin's and echo's Group). The prefix starts with a slash
// and does not end with one, and is neither empty nor "/". It may hold single wildcards, as "/orgs/{org}": every route under it
// has that path parameter, a Provider added to the Router with Provide may read it with a path
// tag, and an Input may declare it. A wildcard that takes the rest of the path ({rest...}) or
// {$}, a name an enclosing prefix already has, and anything else that is not a prefix panic.
func (r *Router) Group(prefix string) *Router {
	where := callerWhere()
	a := r.mustApp("Group", where)
	a.refuseLate("Group", where)
	if why := prefixMistake(prefix); why != "" {
		panic(&RegistrationError{msg: "group " + `"` + prefix + `"` + ": " + why + "\n\tregistered at " + where})
	}
	if strings.Contains(prefix, "...") || strings.Contains(prefix, "{$}") {
		panic(&RegistrationError{msg: "group " + `"` + prefix + `"` + ": a group prefix may hold {name}, one segment of the path, and not {name...} or {$}, which end a pattern: a route under the group could not follow them; put the catch-all in the route's own pattern\n\tregistered at " + where})
	}
	full := r.full + prefix
	for _, n := range patternParams(prefix) {
		if slices.Contains(patternParams(r.full), n) {
			panic(&RegistrationError{msg: "group " + `"` + full + `"` + ": the prefix repeats {" + n + "}, which an enclosing prefix already names: a name is one value of the path, so rename the inner one\n\tregistered at " + where})
		}
	}
	checkPattern("GET", full+"/x", where)
	return &Router{app: a, parent: r, full: full, where: where}
}

// prefixMistake says what is wrong with a Group's prefix and what to write, "" for one that starts
// with a slash and does not end with one.
func prefixMistake(prefix string) string {
	const noPrefix = "register the routes on this Router itself (routes that share options and no prefix take a []bites.RouteOption with opts...)"
	trimmed := "/" + strings.Trim(prefix, "/")
	switch {
	case prefix == "":
		return `the prefix is empty, and a Group is the routes under a prefix: give one, such as "/api", or ` + noPrefix
	case trimmed == "/":
		return "the prefix adds nothing to a route's path: " + noPrefix
	case !strings.HasPrefix(prefix, "/") || strings.HasSuffix(prefix, "/"):
		return "a group prefix starts with a slash and does not end with one: write " + `"` + trimmed + `"`
	}
	return ""
}

// Use adds middleware to every route of this Router and of the Routers made from it, inside the
// app's middleware and those of the Routers it was made from, in the order given (ADR 0048). It
// reaches every route of the Router, whether added before or after the call. A nil middleware
// panics, and so do one whose MiddlewareInfo says AppOnly (CORS) and one whose MiddlewareInfo
// cannot be kept.
func (r *Router) Use(mw ...Middleware) {
	where := callerWhere()
	r.addScoped("Use", Use(mw...), where)
}

// UseEach adds a function that builds a middleware from each route's RouteInfo, for every route of
// this Router and of the Routers made from it (see the function UseEach). build is called once for
// each route, when Check compiles it; an error refuses the route. A nil function panics.
func (r *Router) UseEach(build func(r RouteInfo) (Middleware, error)) {
	where := callerWhere()
	r.addScoped("UseEach", useEachOption(r.mustApp("UseEach", where).counted(build), where), where)
}

// Defaults adds route options that apply to every route of this Router and of the Routers made
// from it (such as ErrorStatuses, ErrorStatus, ErrorBody, Tag, Deprecated, MaxBody or Timeout). An
// option passed to an inner Router or to a route itself overrides a default set here. Per-route
// options that cannot be shared across routes (Summary, Description, OperationID, Returns), a nil
// option or an empty call panic at the call.
//
// A route that cannot use a default skips it, where the same option given to that route itself
// is refused by Check, which names it and says what to do: an option that would change nothing is
// not taken in silence. The routes OpenAPI and observe.ServeMetrics add take no default but Use
// and UseEach. Elsewhere a route skips what it has nothing for: a body option where no body is
// read, MaxMessage or AllowOrigins where there is no WebSocket, a query option on a Static route,
// an answer option where the API document states no answers, ErrorBody where the handler returns no
// Bytes or Stream. Each option's comment says where it is refused. Three are not skipped: Timeout on a route that returns a Stream or Events,
// MediaType on a route whose answers all have a media type already, and Decompress on a route
// that reads its body as a stream (an Upload, a BodyReader, a multipart Form) are refused from
// Defaults too, so give those to the routes.
func (r *Router) Defaults(opts ...RouteOption) {
	where := callerWhere()
	a := r.mustApp("Defaults", where)
	if len(opts) == 0 {
		panic(registrationFailure(r.label(), refusalf("Defaults is given no option: pass one or more RouteOptions such as bites.ErrorStatuses(401, 403) or bites.Tag(\"admin\")"), where))
	}
	scratch := routeConfig{routerDefaults: true}
	if err := applyOptions(&scratch, opts); err != nil {
		panic(registrationFailure(r.label(), err, where))
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.checked.Load() {
		panic(&RegistrationError{msg: r.label() + ": Defaults is called after Check, which has compiled every route already: call it before Check, ListenAndServe, Serve or bitetest.New\n\tregistered at " + where})
	}
	r.opts = append(r.opts[:len(r.opts):len(r.opts)], opts...)
}

// Provide registers fn as the Provider of T for the routes of this Router and of the Routers made
// from it (ADR 0023). A Provider of a type the app or an enclosing Router also provides replaces
// it here, and Check logs the replacement with both lines. A replacement of a type that a policy
// reads (directly or through a Provider's dependencies) is refused when the policy was given to a
// Router made before this call, this Router's own included, since it would change who the policy
// lets in: to give a policy a different T, call Provide on a Router before Require, and the
// Routers made from it afterwards see the replacement. A second Provider of T on this Router
// is refused. A field of D with a path tag reads a wildcard of the Router's prefix (Group
// "/orgs/{org}" and `path:"org"`), decoded once per request: a name the prefix does not hold
// panics, as it does on App.Provide, which has no prefix.
func (r *Router) Provide[T, D any](fn func(ctx context.Context, d D) (T, error)) {
	where := callerWhere()
	a := r.mustApp("Provide", where)
	def, err := newProvider(fn, where, nil)
	if err != nil {
		panic(registrationFailure(r.label(), err, where))
	}
	if err := def.checkPathDeps(patternParams(r.full), r.label()); err != nil {
		panic(registrationFailure(r.label(), err, where))
	}
	def.replace = true
	def.seq = a.nextSeq()
	opt := provideOption(def, nil)
	var scratch routeConfig
	if err := applyOptions(&scratch, []RouteOption{opt}); err != nil {
		panic(registrationFailure(r.label(), err, where))
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.checked.Load() {
		panic(&RegistrationError{msg: r.label() + ": Provide is called after Check, which has compiled every route already: call it before Check, ListenAndServe, Serve or bitetest.New\n\tregistered at " + where})
	}
	for _, d := range r.provs {
		if d.t == def.t {
			panic(registrationFailure(r.label(), refusalf("%s: this scope already has a Provider of %s (at %s); a scope has one Provider for a type", def.verb(), typeLabel(def.t), d.where), where))
		}
	}
	r.opts = append(r.opts[:len(r.opts):len(r.opts)], opt)
	r.provs = append(r.provs, def)
}

// addScoped adds opt to the scope of the Router, checking it on its own first.
func (r *Router) addScoped(verb string, opt RouteOption, where string) {
	a := r.mustApp(verb, where)
	var scratch routeConfig
	if err := applyOptions(&scratch, []RouteOption{opt}); err != nil {
		panic(registrationFailure(r.label(), err, where))
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.checked.Load() {
		panic(&RegistrationError{msg: r.label() + ": " + verb + " is called after Check, which has compiled every route already: call it before Check, ListenAndServe, Serve or bitetest.New\n\tregistered at " + where})
	}
	r.opts = append(r.opts[:len(r.opts):len(r.opts)], opt)
}

// nextSeq numbers a Require or Router.Provide call: the order they were made in.
func (a *App) nextSeq() int64 { return a.seq.Add(1) }

// label names the Router in a refusal: its prefix, or where it was made.
func (r *Router) label() string {
	if r.full != "" {
		return `group "` + r.full + `"`
	}
	return "router (made at " + r.where + ")"
}

// mustApp is r's app, panicking for a nil Router with the name of the method called on it.
func (r *Router) mustApp(method, where string) *App {
	if r == nil {
		panic(&RegistrationError{msg: "Router." + method + ": the Router is nil: get one from app.Public() or app.Require(policy)\n\tregistered at " + where})
	}
	if r.app == nil {
		panic(&RegistrationError{msg: "Router." + method + ": the Router is the zero Router, which belongs to no app: get one from app.Public() or app.Require(policy)\n\tregistered at " + where})
	}
	return r.app
}

// policyOptions checks the policies given to Require and returns their options, each stamping the
// entry it adds with seq, the order of the Require call among the app's Registration calls: a
// Router.Provide made after it that replaces what the policy reads is refused (checkProvideOrder).
func policyOptions(verb, where string, seq int64, p Policy, more []Policy) []RouteOption {
	all := append([]Policy{p}, more...)
	opts := make([]RouteOption, len(all))
	for i, q := range all {
		if q.def == nil {
			panic(&RegistrationError{msg: fmt.Sprintf("%s: policy %d is the zero Policy, which checks nothing: make one with bites.Allow, or use app.Public() if anyone may call the routes\n\tregistered at %s", verb, i+1, where)})
		}
		opts[i] = policyOption(q.def, seq)
	}
	return opts
}

// defsOf is the definitions of p and of more.
func defsOf(p Policy, more []Policy) []*policyDef {
	defs := []*policyDef{p.def}
	for _, q := range more {
		defs = append(defs, q.def)
	}
	return defs
}

// requires is the policies in force on a route of r, those of r and of the Routers it was made
// from. A Router's are fixed when it is made, so it is known at the route's call.
func (r *Router) requires() []*policyDef {
	var out []*policyDef
	for p := r; p != nil; p = p.parent {
		out = append(out, p.required...)
	}
	return out
}

// scoped is the options of a route of r: the app's own scope, then each Router's from the one
// made by Public or Require inward, the mark of each scope between them, then the route's own.
func (r *Router) scoped(own []RouteOption) []RouteOption {
	var chain []*Router
	for p := r; p != nil; p = p.parent {
		chain = append(chain, p)
	}
	a := r.app
	all := append([]RouteOption(nil), a.provOpts...)
	for i := len(chain) - 1; i >= 0; i-- {
		all = append(all, enterScope)
		all = append(all, chain[i].opts...)
	}
	all = append(all, enterScope)
	return append(all, own...)
}

// pendingRoute is a route a Router recorded, which Check compiles.
type pendingRoute struct {
	r *Router
	p contract.Pending[*App, RouteOption]
}

// record keeps p for Check (decisions D5): the routes are compiled in the order they were added,
// the API document's last.
func (r *Router) record(p contract.Pending[*App, RouteOption]) {
	a := r.app
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.checked.Load() {
		label := strings.TrimSpace(p.Method + " " + r.full + p.Pattern)
		panic(&RegistrationError{msg: "route " + label + " registered at " + p.Where + " after Check, which has compiled every route already: add every route before Check, ListenAndServe, Serve or bitetest.New"})
	}
	a.pending = append(a.pending, pendingRoute{r: r, p: p})
}

// checkRoutePattern refuses, at the call, what a route's own pattern may not be on r: one that
// ends in a slash (ServeMux's rest wildcard under another spelling), or one that repeats a
// wildcard of r's prefix. subtree is Handle's, which stdhttp.Handle mounts a subtree such as
// "/debug/" with. The rest is checkPattern's.
func (r *Router) checkRoutePattern(method, pattern, where string, subtree bool) {
	if r.full != "" && pattern != "" && pattern[0] != '/' {
		panic(registrationFailure(method+" "+r.full+pattern, refusalf("the pattern %q does not start with '/': write %q (or \"\" for the group's own path)", pattern, "/"+pattern), where))
	}
	full := r.full + pattern
	if !subtree && strings.HasSuffix(pattern, "/") {
		panic(registrationFailure(method+" "+full, refusalf("the pattern %q ends in a slash, which matches every path below it, not only this one: write %q for the path itself (under a group, \"\" is the group's own path), or %q for the path and everything under it", pattern, strings.TrimSuffix(pattern, "/")+"/{$}", strings.TrimSuffix(pattern, "/")+"/{rest...}"), where))
	}
	have := patternParams(r.full)
	for _, n := range patternParams(pattern) {
		if slices.Contains(have, n) {
			panic(registrationFailure(method+" "+full, refusalf("the pattern repeats {%s}, which the prefix %q already names: every route under the group has it, so read it in the Input with a path:%q field, or rename this wildcard", n, r.full, n), where))
		}
	}
}

// checkPattern refuses, at the call, a method or a pattern the route table would refuse whatever
// else is registered.
func checkPattern(method, full, where string) {
	if err := router.CheckPattern(method, full, where); err != nil {
		panic(&RegistrationError{msg: err.Error()})
	}
}

// Get adds a typed handler for GET pattern (and HEAD, ADR 0018). The handler is a plain function
// or a method value; its Input and Output types are checked against the pattern by Check
// (ADR 0007). It returns the route's Route, the one way to write its URL (ADR 0107).
func (r *Router) Get[In, Out any](pattern string, h func(context.Context, In) (Out, error), opts ...RouteOption) Route[In] {
	return addTyped(r, "GET", pattern, h, opts, callerWhere(), false)
}

// Post adds a typed handler for POST pattern and returns its Route.
func (r *Router) Post[In, Out any](pattern string, h func(context.Context, In) (Out, error), opts ...RouteOption) Route[In] {
	return addTyped(r, "POST", pattern, h, opts, callerWhere(), false)
}

// Put adds a typed handler for PUT pattern and returns its Route.
func (r *Router) Put[In, Out any](pattern string, h func(context.Context, In) (Out, error), opts ...RouteOption) Route[In] {
	return addTyped(r, "PUT", pattern, h, opts, callerWhere(), false)
}

// Patch adds a typed handler for PATCH pattern and returns its Route.
func (r *Router) Patch[In, Out any](pattern string, h func(context.Context, In) (Out, error), opts ...RouteOption) Route[In] {
	return addTyped(r, "PATCH", pattern, h, opts, callerWhere(), false)
}

// Delete adds a typed handler for DELETE pattern and returns its Route.
func (r *Router) Delete[In, Out any](pattern string, h func(context.Context, In) (Out, error), opts ...RouteOption) Route[In] {
	return addTyped(r, "DELETE", pattern, h, opts, callerWhere(), false)
}

// Head adds a typed handler for HEAD pattern, which then wins over the GET route's implicit HEAD
// (ADR 0018). The body of its answer is not sent.
func (r *Router) Head[In, Out any](pattern string, h func(context.Context, In) (Out, error), opts ...RouteOption) Route[In] {
	return addTyped(r, "HEAD", pattern, h, opts, callerWhere(), false)
}

// Options adds a typed handler for OPTIONS pattern and returns its Route.
func (r *Router) Options[In, Out any](pattern string, h func(context.Context, In) (Out, error), opts ...RouteOption) Route[In] {
	return addTyped(r, "OPTIONS", pattern, h, opts, callerWhere(), false)
}

// Handle adds a typed handler for any method token. A typed route always has a method
// (ADR 0018), so an empty method panics, and so does a standard one that is not in upper case
// ("get"), which no client sends. A method OpenAPI 3.1 has no name for (PURGE, say; its names are
// GET, PUT, POST, DELETE, OPTIONS, HEAD, PATCH and TRACE) is served and left out of the API
// document. It is the one route method whose pattern may end in a
// slash, which matches every path below it, as stdhttp.Handle mounts a subtree such as
// "/debug/pprof/"; Get and the others refuse it and say which spelling to write.
func (r *Router) Handle[In, Out any](method, pattern string, h func(context.Context, In) (Out, error), opts ...RouteOption) Route[In] {
	return addTyped(r, method, pattern, h, opts, callerWhere(), true)
}

// addTyped records a typed route of r after the checks that need nothing else.
func addTyped[In, Out any](r *Router, method, pattern string, h func(context.Context, In) (Out, error), opts []RouteOption, where string, subtree bool) Route[In] {
	r.mustApp(routeVerb(method), where)
	full := r.full + pattern
	label := method + " " + full
	if method == "" {
		panic(registrationFailure(label, refusalf("a typed route needs a method; a method-less pattern is for mounting a plain http.Handler"), where))
	}
	if h == nil {
		panic(registrationFailure(label, refusalf("the handler is nil"), where))
	}
	r.checkRoutePattern(method, pattern, where, subtree)
	checkPattern(method, full, where)
	plan := &routePlan{method: method, pattern: full, where: where, inT: reflect.TypeFor[In](), requires: r.requires()}
	r.record(contract.Pending[*App, RouteOption]{Kind: contract.KindTyped, Method: method, Pattern: pattern, Where: where, Options: opts,
		Compile: func(a *App, prefix string, scoped []RouteOption) error {
			return register(a, prefix, method, pattern, h, scoped, where, plan)
		}})
	return Route[In]{p: plan}
}

// routeVerb is the name of the Router method that adds a route of method, for a refusal.
func routeVerb(method string) string {
	switch method {
	case "GET":
		return "Get"
	case "POST":
		return "Post"
	case "PUT":
		return "Put"
	case "PATCH":
		return "Patch"
	case "DELETE":
		return "Delete"
	case "HEAD":
		return "Head"
	case "OPTIONS":
		return "Options"
	}
	return "Handle"
}

// WebSocket adds a WebSocket route at GET pattern: the handshake's Input is decoded before the
// upgrade, and h returns the Inbox that reads what the client sends (ADR 0035). It returns the
// route's Route.
func (r *Router) WebSocket[In, Out, Msg any](pattern string, h func(context.Context, In, *Socket[Out]) (Inbox[Msg], error), opts ...RouteOption) Route[In] {
	where := callerWhere()
	r.mustApp("WebSocket", where)
	full := r.full + pattern
	if h == nil {
		panic(registrationFailure("WebSocket "+full, refusalf("the handler is nil"), where))
	}
	r.checkRoutePattern("GET", pattern, where, false)
	checkPattern("GET", full, where)
	plan := &routePlan{method: "GET", pattern: full, where: where, inT: reflect.TypeFor[In](), requires: r.requires()}
	r.record(contract.Pending[*App, RouteOption]{Kind: contract.KindWebSocket, Method: "GET", Pattern: pattern, Where: where, Options: opts,
		Compile: func(a *App, prefix string, scoped []RouteOption) error {
			return registerWS(a, prefix, pattern, h, scoped, where, plan)
		}})
	return Route[In]{p: plan}
}

// Static serves the files of s under prefix, below the Router's own prefix (ADR 0065). See the
// type Static. The route runs the Router's policies before a file is looked for, and it is left
// out of the API document.
func (r *Router) Static(prefix string, s Static, opts ...RouteOption) {
	where := callerWhere()
	r.mustApp("Static", where)
	r.record(contract.Pending[*App, RouteOption]{Kind: contract.KindStatic, Pattern: prefix, Where: where, Options: opts,
		Compile: func(a *App, outer string, scoped []RouteOption) error {
			return registerStatic(a, outer, prefix, s, scoped, where)
		}})
}

// OpenAPI serves the API document of the app's typed routes as application/json at path, below
// the Router's prefix, for GET and HEAD, with the Router's policies (see App.OpenAPIDocument). The
// document is built once, when the app starts serving. A route given Undocumented and routes on a
// method OpenAPI 3.1 has no name for are left out of it. opts takes Use and UseEach; what else a
// Router's Defaults gives is skipped. Calling it twice, with a path that is not a plain absolute
// path, with no Title or Version, or in an app that calls App.OpenAPIInfo, which gives a document
// its Info and serves none, is refused.
func (r *Router) OpenAPI(path string, info Info, opts ...RouteOption) {
	where := callerWhere()
	r.mustApp("OpenAPI", where)
	if r.full != "" && path != "" && path[0] != '/' {
		panic(registrationFailure("GET "+r.full+path, refusalf("the pattern %q does not start with '/': write %q", path, "/"+path), where))
	}
	r.record(contract.Pending[*App, RouteOption]{Kind: contract.KindDocument, Method: "GET", Pattern: path, Where: where, Options: opts,
		Compile: func(a *App, outer string, scoped []RouteOption) error {
			return registerOpenAPI(a, outer+path, info, scoped, where)
		}})
}

// RegistrationErrors is every mistake Check found, in the order of the calls that made them, each
// a *RegistrationError naming the route and the file and line of the call.
type RegistrationErrors []*RegistrationError

// Error lists the mistakes one after another, each numbered and with its line, so a log shows where
// one ends and the next begins. A single mistake is its own text, as a panic at the call has it.
func (e RegistrationErrors) Error() string {
	if len(e) == 1 {
		return e[0].Error()
	}
	var b strings.Builder
	fmt.Fprintf(&b, "bites: %d mistakes in the registration:", len(e))
	for i, r := range e {
		fmt.Fprintf(&b, "\n%d. %s", i+1, r.Error())
	}
	return b.String()
}

// Unwrap returns each mistake as an error of its own, so errors.As(err, &re) with a
// *RegistrationError reaches the first one and errors.Is finds a mistake by identity.
func (e RegistrationErrors) Unwrap() []error {
	errs := make([]error, len(e))
	for i, r := range e {
		errs[i] = r
	}
	return errs
}

// Check runs Registration for the whole app (ADR 0007): it compiles every route the Routers
// recorded, in the order they were added, with every option of its scopes, and returns every
// mistake at once as RegistrationErrors, each with the file and line of the call that made it.
// Nothing is started. ListenAndServe, Serve and bitetest call it first, so a mistake stops the
// start before a port is bound; a test or a build step calls it to see every mistake. Later calls
// return the first result, and a route, a Router method or Manage called after it panics.
func (a *App) Check() error {
	a.mustBeMade("Check", callerWhere())
	a.checkMu.Lock()
	defer a.checkMu.Unlock()
	if a.checkDone {
		return a.checkErr
	}
	a.mu.Lock()
	a.checked.Store(true)
	pending := a.pending
	a.mu.Unlock()
	var errs RegistrationErrors
	// In the order of the calls, the document's route among them: what it describes is built
	// when the app starts, after every route is compiled, so Routes lists the routes as written.
	for _, pr := range pending {
		if err := pr.p.Compile(a, pr.r.full, pr.r.scoped(pr.p.Options)); err != nil {
			switch re := err.(type) {
			case *RegistrationError:
				errs = append(errs, re)
			case RegistrationErrors:
				errs = append(errs, re...)
			default:
				errs = append(errs, &RegistrationError{msg: err.Error()})
			}
		}
	}
	errs = append(errs, a.checkSameRules()...)
	errs = append(errs, a.checkGuards()...)
	errs = append(errs, a.checkComponents()...)
	errs = append(errs, a.checkObservers(pending)...)
	if len(errs) == 0 {
		// The document is built here, so a mistake only the whole set of types shows (two types
		// given one component name) is a RegistrationError, not a panic when the app starts.
		errs = append(errs, a.checkDocument()...)
	}
	a.logReplaced(pending)
	if len(errs) > 0 {
		a.checkErr = errs
	}
	a.checkDone = true
	return a.checkErr
}

// checkObservers runs the check of each Observer that is a coreapi.RouteChecker. The patterns are those
// the Routers recorded, so a route Check refused still counts, and those of the route table,
// each as Outcome.Route has it.
func (a *App) checkObservers(pending []pendingRoute) []*RegistrationError {
	var rcs []coreapi.RouteChecker
	for _, o := range a.obs {
		if rc, ok := o.(coreapi.RouteChecker); ok {
			rcs = append(rcs, rc)
		}
	}
	if rcs == nil {
		return nil
	}
	seen := map[string]bool{}
	var patterns []string
	add := func(p string) {
		if p != "" && !seen[p] {
			seen[p] = true
			patterns = append(patterns, p)
		}
	}
	for _, pr := range pending {
		full := pr.r.full + pr.p.Pattern
		if pr.p.Kind == contract.KindStatic {
			full = strings.TrimSuffix(full, "/") + "/{path...}" // registerStatic's pattern
		}
		add(full)
	}
	a.mu.Lock()
	a.router.Each(func(_, _ string, rt *route) { add(rt.pattern) })
	var health []coreapi.HealthPath
	if h := &a.health; h.on {
		for _, p := range []coreapi.HealthPath{{Name: "Live", Path: h.live}, {Name: "Ready", Path: h.ready}} {
			if p.Path != "" {
				health = append(health, p)
			}
		}
	}
	a.mu.Unlock()
	var errs []*RegistrationError
	for _, rc := range rcs {
		for _, msg := range rc.CheckRoutes(patterns, health) {
			errs = append(errs, &RegistrationError{msg: msg})
		}
	}
	return errs
}

// mustCheck is Check for a call that cannot return its error: a route refused is a panic with
// every mistake.
func (a *App) mustCheck() {
	if err := a.Check(); err != nil {
		panic(err)
	}
}

// logReplaced logs each Provider of a Router that replaces one of the app or of an enclosing
// Router, once, with both lines: what Override used to say in the code.
func (a *App) logReplaced(pending []pendingRoute) {
	seen := map[*Router]bool{}
	for _, pr := range pending {
		for r := pr.r; r != nil; r = r.parent {
			if seen[r] || len(r.provs) == 0 {
				seen[r] = true
				continue
			}
			seen[r] = true
			for _, d := range r.provs {
				if prev := a.outerProvider(r, d.t); prev != nil {
					a.log.Info("bites: a Router's Provider replaces another for its routes", "type", typeLabel(d.t), "provider", d.where, "replaces", prev.where)
				}
			}
		}
	}
}

// outerProvider is the Provider of t of the app or of a Router r was made from, the nearest, or nil.
func (a *App) outerProvider(r *Router, t reflect.Type) *providerDef {
	for p := r.parent; p != nil; p = p.parent {
		for _, d := range p.provs {
			if d.t == t {
				return d
			}
		}
	}
	for _, d := range a.provDefs {
		if d.t == t {
			return d
		}
	}
	return nil
}

// mustBeMade panics for a nil App or one New did not make, which has no route table and no
// Options.
func (a *App) mustBeMade(verb, where string) {
	if a == nil || a.router == nil {
		panic(&RegistrationError{msg: "app: " + verb + ": the App was not made by bites.New: make the App with bites.New(bites.Options{})\n\tregistered at " + where})
	}
}

// refuseLate panics for a call that adds to Registration after Check.
func (a *App) refuseLate(verb, where string) {
	a.mustBeMade(verb, where)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.checked.Load() {
		panic(&RegistrationError{msg: "app: " + verb + " is called after Check, which has compiled every route already: call it before Check, ListenAndServe, Serve or bitetest.New\n\tregistered at " + where})
	}
}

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
// route behind seal.SignedURL alone (its URL needs a signature: use seal.Signer.SignURL), an empty path value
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
		err = r.p.fail("", "the route is behind SignedURL, so a URL without a signature is a 401: make its URL with seal.Signer.SignURL")
	}
	if err != nil {
		return "", err
	}
	if len(q) == 0 {
		return path, nil
	}
	return path + "?" + q.Encode(), nil
}

// Info is the route's method, its full pattern, the policies it Requires and, once Check has
// run, its operation id: what UseEach is told about it, without its tags.
func (r Route[In]) Info() RouteInfo {
	if r.p == nil {
		return RouteInfo{}
	}
	return RouteInfo{Method: r.p.method, Pattern: r.p.pattern, OperationID: r.p.opID, requires: r.p.requires}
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
// a value is read with its type), and the signer that checks the route.
type routePlan struct {
	method, pattern string
	where           string
	in              *inputPlan
	path, query     *textSection
	pathTypes       []reflect.Type
	queryTypes      []reflect.Type
	parts           []patternPart
	inT             reflect.Type
	signer          any          // the signer a seal.SignedURL gave, nil when none
	signerOptional  bool         // the SignedURL is one alternative of an AnyOf: a URL without a signature may be allowed by another
	opID            string       // the operation id, for Route.Info
	requires        []*policyDef // the policies in force on the route, for Route.Info
}

// patternPart is a literal stretch of a pattern, or the wildcard that follows it.
type patternPart struct {
	lit  string
	wild int  // the index of the wildcard in the pattern, -1 for none
	rest bool // {name...}
}

func newRoutePlan(method, pattern, where string, in *inputPlan, inT reflect.Type, signer any) *routePlan {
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
		if v.Len() == 0 && !f.required {
			return nil
		}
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
