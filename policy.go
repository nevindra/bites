package bites

import (
	"context"
	"log/slog"
	"reflect"
	"runtime"
	"strings"
	"unsafe"

	"github.com/nevindra/bites/internal/engine"
	"github.com/nevindra/bites/internal/router"
)

// Policies (ADR 0102). Every route states the policy that decides who may call it, or states with
// Public that anyone may; a route that states neither is refused at Registration, and nothing
// turns the check off. A policy is a function like a Provider that returns no value: its
// dependencies are resolved from the route's Providers, so the User a policy reads is the one the
// handler gets, and the policies run after the Providers they need and before the Input is
// decoded. A scope (the app, a group, a route) states Policy or Public, never both; the policies of
// every scope around a route and its own all run, outermost first, and each must allow; Public
// below a scope with a policy is refused, so a route can be closed further inside a scope and
// never opened.

// policyDef is one Policy call: the function, its dependencies, and where it was given.
type policyDef struct {
	deps  []depField
	secs  []provSecDef
	node  provNode
	where string
}

func (d *policyDef) verb() string { return "Policy (at " + d.where + ")" }

// policyEntry is a policy in force on a route, and the depth of the scope that gave it.
type policyEntry struct {
	def   *policyDef
	depth int
}

// Policy gives a route, or every route of a group when it is given to Group, the function that
// decides who may call it (ADR 0102). It is the option spelling of App.Policy and Group.Policy.
//
// fn receives the request view and its dependencies, exactly as a Provider does: D is a struct
// whose fields are provided types, filled by the route's Providers before fn runs, and Header,
// Cookie or Query sections, or struct{} when it needs none:
//
//	func(ctx context.Context, req bites.Request, deps struct{ User User }) error
//
// A nil error allows the request; an error is the answer, and nothing after it runs (the Input is
// not decoded, the handler is not called). Return bites.Forbidden for a caller who is known and
// not allowed; a caller who is not signed in is answered 401 by the Provider the policy depends
// on. Policies compose: the policies of the app, of each group around the route and of the route
// itself all run, outermost first, and every one must allow. A check that needs the resource the
// route loads (the owner of a post) is not a policy: the route states a policy such as "signed
// in", and the handler returns Forbidden once it has loaded the post.
func Policy[D any](fn func(ctx context.Context, req Request, deps D) error) RouteOption {
	def, err := newPolicy(fn, callerWhere())
	return policyOption(def, err)
}

// Public states that anyone may call a route, or every route of a group when it is given to Group
// (ADR 0102): the route runs no policy. It is the option spelling of App.Public and Group.Public.
// It is refused inside a scope that states a Policy, since a route there cannot be opened:
// register such a route outside that scope, on a group made with Public. A Policy given inside a
// Public scope closes the routes it covers.
func Public() RouteOption { return publicOption(callerWhere()) }

// Policy gives every route of the app the function that decides who may call it (see the function
// Policy). Like Provide it must come before the app's first route, group, OpenAPI and ServeMetrics.
func (a *App) Policy[D any](fn func(ctx context.Context, req Request, deps D) error) {
	where := callerWhere()
	def, err := newPolicy(fn, where)
	if err != nil {
		panic(registrationFailure("app", err, where))
	}
	a.addAppScope("Policy", policyOption(def, nil), where)
}

// Public states that anyone may call the routes of the app (see the function Public): an app
// whose every route is open, such as a public API or a test, writes it once. A group or a route
// inside it can still be closed with Policy. It must come before the app's first route, group,
// OpenAPI and ServeMetrics.
func (a *App) Public() {
	where := callerWhere()
	a.addAppScope("Public", publicOption(where), where)
}

// Policy gives every route of this group and of the groups made in it the function that decides
// who may call it (see the function Policy). Like Use it must come before the group's first route
// and first child group.
func (g *Group) Policy[D any](fn func(ctx context.Context, req Request, deps D) error) {
	where := callerWhere()
	def, err := newPolicy(fn, where)
	if err != nil {
		panic(registrationFailure(`group "`+g.prefix+`"`, err, where))
	}
	g.addInScope("Policy", policyOption(def, nil), where)
}

// Public states that anyone may call the routes of this group and of the groups made in it (see
// the function Public). It is refused when the app or an enclosing group states a Policy. Like
// Use it must come before the group's first route and first child group.
func (g *Group) Public() {
	where := callerWhere()
	g.addInScope("Public", publicOption(where), where)
}

// addAppScope adds an app-level Policy or Public, refusing it once a route, a group or a route the
// app registers for itself exists: each was checked without it.
func (a *App) addAppScope(verb string, opt RouteOption, where string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.serving {
		panic(&RegistrationError{msg: "app: " + verb + " registered at " + where + " after the app started serving: it can be added only before it does"})
	}
	if a.sealed != "" {
		panic(&RegistrationError{msg: "app: " + verb + " is called after " + a.sealed + " was registered, which was checked without it: move " + verb + " above it\n\tregistered at " + where})
	}
	if a.builtin != "" {
		panic(&RegistrationError{msg: "app: " + verb + " is called after " + a.builtin + " was registered, which was checked without it: move " + verb + " above it\n\tregistered at " + where})
	}
	var scratch routeConfig
	if err := applyOptions(&scratch, append(a.provOpts[:len(a.provOpts):len(a.provOpts)], opt)); err != nil {
		panic(registrationFailure("app", err, where))
	}
	a.provOpts = append(a.provOpts, opt)
}

// addInScope adds a group-level Policy or Public, checked against the scopes around the group.
func (g *Group) addInScope(verb string, opt RouteOption, where string) {
	label := `group "` + g.prefix + `"`
	g.app.mu.Lock()
	sealed := g.sealed
	g.app.mu.Unlock()
	if sealed != "" {
		panic(&RegistrationError{msg: label + ": " + verb + " is called after " + sealed + " was registered in this group, so it would not reach it: move " + verb + " above it\n\tregistered at " + where})
	}
	scratch := routeConfig{inGroup: true}
	if err := applyOptions(&scratch, append(g.opts[:len(g.opts):len(g.opts)], opt)); err != nil {
		panic(registrationFailure(label, err, where))
	}
	g.opts = append(g.opts[:len(g.opts):len(g.opts)], opt)
}

// newPolicy checks what can be checked about fn without a route: that it exists and that its
// dependencies are a struct of exported fields and Header, Cookie or Query sections.
func newPolicy[D any](fn func(context.Context, Request, D) error, where string) (*policyDef, error) {
	if fn == nil {
		return nil, refusalf("Policy: the policy is nil: give the function that decides who may call the route, or Public() if anyone may")
	}
	def := &policyDef{where: where}
	deps, secs, err := readDeps("Policy", "policy", reflect.TypeFor[D](), nil,
		"the path and the body are the Input's, decoded after the policy has allowed the request: a check that needs the resource the route loads (its owner) belongs in the handler, which returns Forbidden")
	if err != nil {
		return nil, err
	}
	def.deps, def.secs = deps, secs
	def.node = &policyNode[D]{fn: fn, label: funcName(fn) + " (at " + where + ")"}
	return def, nil
}

// funcName is the name of fn's code with its import path dropped, "main.signedIn" or
// "users.Routes.func1": what an agent reading a log searches the source for.
func funcName(fn any) string {
	f := runtime.FuncForPC(reflect.ValueOf(fn).Pointer())
	if f == nil {
		return "policy"
	}
	name := f.Name()
	return name[strings.LastIndexByte(name, '/')+1:]
}

// policyOption is the RouteOption of a Policy: applied in order from the outermost scope inward, it
// adds the policy to the route's list, refusing it in a scope that states Public.
func policyOption(def *policyDef, err error) RouteOption {
	return func(c *routeConfig) {
		if err != nil {
			c.refuse("%s", err.Error())
			return
		}
		if c.public != "" && c.publicDepth == c.depth {
			c.refuse("Policy: this scope also states Public (at %s); a scope states who may call its routes (Policy) or that anyone may (Public), not both: keep the one you mean", c.public)
			return
		}
		c.policies = append(c.policies[:len(c.policies):len(c.policies)], policyEntry{def: def, depth: c.depth})
	}
}

// publicOption is the RouteOption of a Public, refusing it in or under a scope that states a
// policy.
func publicOption(where string) RouteOption {
	return func(c *routeConfig) {
		if len(c.policies) > 0 {
			p := c.policies[len(c.policies)-1]
			if p.depth == c.depth {
				c.refuse("Public: this scope also states Policy (at %s); a scope states who may call its routes (Policy) or that anyone may (Public), not both: keep the one you mean", p.def.where)
				return
			}
			c.refuse("Public: an enclosing scope states Policy (at %s), and a route inside it cannot be opened: register this route outside that scope, on the app or on a group made with Public() (a group may have the same prefix: app.Group(prefix, bites.Public()))", p.def.where)
			return
		}
		c.public, c.publicDepth = where, c.depth
	}
}

// statesPolicy is the refusal of a route that states neither a Policy nor Public (ADR 0102). how
// says where the declaration goes for this kind of route.
func (c *routeConfig) statesPolicy(how string) error {
	if len(c.policies) > 0 || c.public != "" {
		return nil
	}
	return refusalf("the route states no policy: %s", how)
}

// The text of the refusal for each kind of route.
const (
	howRoute   = "add bites.Policy(fn) to say who may call it, or bites.Public() if anyone may; a group or the app can state it for all its routes (g.Policy(fn), app.Public())"
	howBuiltin = "give it bites.Policy(fn) to say who may read it, or bites.Public() if anyone may, after its other arguments, or state one for the whole app with app.Policy(fn) or app.Public() above it"
)

// policyNode runs one policy as a step of the route's Providers (provide.go): its dependencies
// come from the steps before it, and its error is the answer.
type policyNode[D any] struct {
	fn    func(context.Context, Request, D) error
	label string // the function's name and where it was given: the "policy" attribute of a denial
}

func (p *policyNode[D]) run(f *provFrame, k int) {
	st := &f.steps[k]
	var d D
	dp := noescapeP(unsafe.Pointer(&d))
	if (st.header != nil || st.cookie != nil || st.query != nil) && !decodeProviderSections(f, st, dp) {
		return
	}
	for _, dc := range st.deps {
		dc.copy(unsafe.Add(dp, dc.off), f.slots[dc.slot])
	}
	if err := p.fn(f.ctx, *f.req, d); err != nil {
		// Which policy said no is told to the access log, not to the client (ADR 0102).
		f.req.AddLogAttrs(slog.String("policy", p.label))
		f.a.answerError(f.ex, err)
		return
	}
	if k+1 < len(f.steps) {
		f.steps[k+1].node.run(f, k+1)
	} else {
		f.tail.afterProviders(f)
	}
}

// guardTail is the rest of a route that has no Input (Static, OpenAPI, ServeMetrics) once its
// policies have allowed the request.
type guardTail struct {
	serve func(a *App, ex *engine.Exchange, ps *router.Params, ctx context.Context, req *Request)
}

func (t *guardTail) afterProviders(f *provFrame) { t.serve(f.a, f.ex, f.ps, f.ctx, f.req) }

// guard makes rt run the policies of cfg, and the Providers they need, before its serve, for a
// route with no Input. It is called with the Registration lock held, after rt.serve is set; a
// public route is left as it is and costs nothing more.
func (a *App) guard(rt *route, cfg *routeConfig, label string, browserOpened bool) error {
	c := &compiler{a: a, method: "GET", inName: label, cfg: *cfg, browserOpened: browserOpened}
	steps, err := c.planProviders(nil)
	if err != nil || steps == nil {
		return err
	}
	tail := &guardTail{serve: rt.serve}
	rt.serve = func(a *App, ex *engine.Exchange, ps *router.Params, ctx context.Context, req *Request) {
		f := provFrame{a: a, ex: ex, ps: ps, ctx: ctx, req: req, steps: steps, tail: tail}
		steps[0].node.run(noescape(&f), 0)
	}
	rt.chain = true
	return nil
}
