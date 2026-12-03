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

// Policies (ADR 0102). Every route states the policies that decide who may call it, or that
// anyone may: a route is added to a Router, and a Router comes only from App.Public or
// App.Require, so a route that states neither does not compile. A policy is a function like a
// Provider that returns no value: its dependencies are resolved from the route's Providers, so the
// User a policy reads is the one the handler gets, and the policies run after the Providers they
// need and before the Input is decoded. The policies of every Router a route's Router was made
// from and its own all run, outermost first, and each must allow; a Router can be closed further
// with Require, never opened.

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

// Allow makes the Policy of fn, given to App.Require or Router.Require (ADR 0102).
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
// on. A check that needs the resource the route loads (the owner of a post) is not a policy: the
// route's Router requires "signed in", and the handler returns Forbidden once it has loaded the
// post. A nil fn, and a D that is not a struct of provided types and sections, panic here.
func Allow[D any](fn func(ctx context.Context, req Request, deps D) error) Policy {
	where := callerWhere()
	def, err := newPolicy(fn, where)
	if err != nil {
		panic(registrationFailure("Allow", err, where))
	}
	return Policy{opt: policyOption(def, nil), where: where}
}

// newPolicy checks what can be checked about fn without a route: that it exists and that its
// dependencies are a struct of exported fields and Header, Cookie or Query sections.
func newPolicy[D any](fn func(context.Context, Request, D) error, where string) (*policyDef, error) {
	if fn == nil {
		return nil, refusalf("the policy is nil: give the function that decides who may call the route, or use app.Public() if anyone may")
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

// publicOption is the RouteOption of App.Public. Nothing can put a policy around it, since only
// App.Public makes one and a Router has no Public, so it cannot be refused.
func publicOption(where string) RouteOption {
	return func(c *routeConfig) {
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
	howRoute   = "add it to a Router from app.Require(policy) to say who may call it, or from app.Public() if anyone may"
	howBuiltin = howRoute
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
