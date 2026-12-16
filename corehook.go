package bites

import (
	"context"
	"log/slog"
	"net/url"
	"reflect"
	"strings"
	"time"

	"github.com/nevindra/bites/internal/clock"
	"github.com/nevindra/bites/internal/contract"
	"github.com/nevindra/bites/internal/corehook"
	"github.com/nevindra/bites/internal/engine"
	"github.com/nevindra/bites/internal/router"
	"github.com/nevindra/bites/internal/wire"
)

// The packages beside this one (bites/session, bites/seal, bites/middleware, bites/job,
// bites/observe) import it and it imports none of them (ADR 0124). What they need that only this
// package can give goes through internal/corehook, filled here before any of them is initialised.
// Nothing of it is exported.

func init() {
	corehook.Fail = func(msg string) { panic(&RegistrationError{msg: msg}) }
	corehook.Where = callerWhere
	corehook.Absent = func(detail string) error { return absent(detail, "") }
	corehook.CtxClock = func(ctx context.Context) clock.Clock {
		if c := ctxClock(ctx); c != nil {
			return c
		}
		return nil
	}
	corehook.TypeLabel = typeLabel
	corehook.IsToken = isToken
	corehook.ValidCookieName = validCookieName
	corehook.CutLine = cutLine
	corehook.EditDistance = wire.EditDistance
	corehook.CheckKeys = checkKeys
	corehook.BadOrigin = badOrigin

	corehook.Headers = func(req Request) string { return req.headers }
	corehook.AppOrigins = func(req Request) []string {
		if req.run == nil || req.run.a.origin == nil {
			return nil
		}
		return req.run.a.origin.list
	}
	corehook.EndTime = func(req Request) time.Time {
		if req.run == nil {
			return time.Time{}
		}
		return req.run.ended
	}
	corehook.AppLogger = func(req Request) *slog.Logger { return req.run.a.log }
	corehook.AddFaultHeader = Request.addFaultHeader
	corehook.Reserve = func(req Request, n int) []byte {
		if !req.live() {
			return nil
		}
		if req.run.guard != nil {
			return make([]byte, n)
		}
		return req.run.ex.Slab().Reserve(n)
	}
	corehook.MarkPrivate = func(req Request) {
		if req.live() && req.run.ex != nil {
			req.run.ex.MarkPrivate()
		}
	}
	corehook.VaryCookie = func(req Request) {
		if req.run != nil && req.run.ex != nil {
			req.run.ex.VaryCookie()
		}
	}
	corehook.SetTrace = func(req Request, encoded string) {
		if !req.live() || req.run.guard != nil {
			return
		}
		if c := req.run.ex.Context(); c != nil {
			c.SetTrace(encoded)
		}
	}
	corehook.HeadBlock = func(res Response) []byte {
		if run := res.live(); run != nil {
			return run.ex.Pending().HeaderBlock()
		}
		return nil
	}

	corehook.AppOriginList = func(a *App) (list []string, anyOrigin, set bool) {
		if a.origin == nil {
			return nil, false, false
		}
		return a.origin.list, a.origin.any, true
	}
	corehook.AppLog = func(a *App) *slog.Logger { return a.log }
	corehook.AppClock = func(a *App) clock.Clock { return a.clk }
	corehook.Checked = func(a *App) bool { return a.checked.Load() }
	corehook.ProviderByOwner = func(a *App, prefix string) (string, string, bool) {
		a.mu.Lock()
		defer a.mu.Unlock()
		for _, d := range a.provDefs {
			if d.extras != nil && strings.HasPrefix(d.extras.Owner, prefix) {
				return d.extras.Owner, d.where, true
			}
		}
		return "", "", false
	}
	corehook.Uses = (*App).uses
	corehook.CrossSite = func(a *App) {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.crossSite = true
	}
	corehook.AmendProvider = (*App).amendProvider
	corehook.AppContext = func(a *App) context.Context {
		return context.WithValue(context.Background(), serviceAppKey{}, &a.info)
	}
	corehook.CookieText = func(c SetCookie) (string, error) {
		var buf [384]byte
		b, err := appendSetCookie(buf[:0], &c)
		if err != nil {
			return "", err
		}
		return string(b), nil
	}

	corehook.URLPolicy = func(label, where string, signer any, check func(context.Context, Request) error) Policy {
		return newRequestPolicy(label, where, nil, signer, func(f *provFrame, req Request) error { return check(f.ctx, req) })
	}
	corehook.RouteParts = func(route, in any) (corehook.Link, error) {
		return route.(interface {
			link(in any) (corehook.Link, error)
		}).link(in)
	}
	corehook.ServeBuiltin = func(r *Router, b corehook.Builtin, opts []RouteOption) {
		where := callerWhere()
		r.mustApp(b.Call, where)
		if r.full != "" && b.Path != "" && b.Path[0] != '/' {
			panic(registrationFailure("GET "+r.full+b.Path, refusalf("the pattern %q does not start with '/': write %q", b.Path, "/"+b.Path), where))
		}
		r.record(contract.Pending[*App, RouteOption]{Kind: contract.KindMetrics, Method: "GET", Pattern: b.Path, Where: where, Options: opts,
			Compile: func(a *App, outer string, scoped []RouteOption) error {
				return registerBuiltin(a, outer+b.Path, b, scoped, where)
			}})
	}
}

// link is what Signer.SignURL reads of a route for the values of in (an *In).
func (r Route[In]) link(in any) (corehook.Link, error) {
	path, q, err := r.parts(in.(*In))
	if err != nil {
		return corehook.Link{}, err
	}
	p := r.p
	return corehook.Link{
		Method: p.method, Path: path, Query: url.Values(q), Signer: p.signer,
		Fail: func(reason string) error { return p.fail("", reason) },
	}, nil
}

// amendProvider gives the app's Provider of t what a Provider the framework registers carries
// beyond App.Provide (ADR 0056): an owner, a line, a scheme of the API document and a step after
// the handler. It is called right after App.Provide, before Check.
func (a *App) amendProvider(t reflect.Type, x contract.ProviderExtras) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for i := len(a.provDefs) - 1; i >= 0; i-- {
		if d := a.provDefs[i]; d.t == t {
			d.extras, d.where = &x, x.Where
			if x.Scheme != nil {
				d.scheme = schemeCredential(x.Scheme)
			}
			if x.PolicyScheme != nil {
				d.policyScheme = schemeCredential(x.PolicyScheme)
			}
			return
		}
	}
}

// builtinServe answers 200 with what write appends, as contentType.
func builtinServe(contentType string, write func([]byte) []byte) func(*App, *engine.Exchange, *router.Params, context.Context, *Request) {
	return func(_ *App, ex *engine.Exchange, _ *router.Params, _ context.Context, _ *Request) {
		r := ex.Respond(200)
		r.Header("Content-Type", contentType)
		b := r.Body()
		*b = write(*b)
	}
}

// registerBuiltin is the Registration of a route the app registers for itself that writes text,
// run by Check (ADR 0060).
func registerBuiltin(a *App, path string, b corehook.Builtin, opts []RouteOption, where string) error {
	label := b.Call + " " + path
	fail := func(reason string) *RegistrationError {
		return &RegistrationError{msg: label + ": " + reason + "\n\tregistered at " + where}
	}
	switch {
	case b.Problem != "":
		return fail(b.Problem)
	case !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "{}?#"):
		return fail("the path must start with a slash and have no wildcard, query or fragment")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	rt, rerr := a.addRoute("GET", path, label, where)
	if rerr != nil {
		return rerr
	}
	a.methods["GET"] = true
	rt.serve = builtinServe(b.ContentType, b.Write)
	if err := a.eachBuiltin(rt, b.Name, path, label, where, opts); err != nil {
		return err
	}
	return nil
}
