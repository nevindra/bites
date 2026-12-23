package bites

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"reflect"
	"strings"
	"time"

	"github.com/nevindra/bites/internal/clock"
	"github.com/nevindra/bites/internal/contract"
	"github.com/nevindra/bites/internal/coreapi"
	"github.com/nevindra/bites/internal/engine"
	"github.com/nevindra/bites/internal/h1"
	"github.com/nevindra/bites/internal/router"
	"github.com/nevindra/bites/internal/wire"
)

// The packages beside this one (bites/session, bites/seal, bites/middleware, bites/limit,
// bites/idempotency, bites/job, bites/observe, bites/bitetest) import it and it imports none of
// them (ADR 0124). What they need that only this package can give goes through internal/coreapi,
// registered once here before any of them is initialised. Nothing of it is exported.

func init() {
	coreapi.Fail = func(msg string) { panic(&RegistrationError{msg: msg}) }
	coreapi.Refuse = func(msg string) error { return &RegistrationError{msg: msg} }
	coreapi.RefuseMiddleware = func(fn, message string) { refuseMiddleware(fn, "%s", message) }
	coreapi.Where = callerWhere
	coreapi.Absent = func(detail string) error { return absent(detail, "") }
	coreapi.CtxClock = func(ctx context.Context) clock.Clock {
		if c := ctxClock(ctx); c != nil {
			return c
		}
		return nil
	}
	coreapi.TypeLabel = typeLabel
	coreapi.IsToken = isToken
	coreapi.ValidCookieName = validCookieName
	coreapi.CutLine = cutLine
	coreapi.EditDistance = wire.EditDistance
	coreapi.BadOrigin = badOrigin
	coreapi.RouteParts = func(route, in any) (coreapi.Link, error) {
		return route.(interface {
			link(in any) (coreapi.Link, error)
		}).link(in)
	}

	coreapi.Unmanaged = unmanaged

	coreapi.SetApp(&coreapi.AppHooks[App]{
		Log:     func(a *App) *slog.Logger { return a.log },
		Clock:   func(a *App) clock.Clock { return a.clk },
		Checked: func(a *App) bool { return a.checked.Load() },
		OriginList: func(a *App) (list []string, anyOrigin, set bool) {
			if a.origin == nil {
				return nil, false, false
			}
			return a.origin.list, a.origin.any, true
		},
		ProviderOf: func(a *App, t reflect.Type) (string, string, bool) {
			a.mu.Lock()
			defer a.mu.Unlock()
			for _, d := range a.provDefs {
				if d.t == t {
					owner := ""
					if d.extras != nil {
						owner = d.extras.Owner
					}
					return owner, d.where, true
				}
			}
			return "", "", false
		},
		SessionByCookie: func(a *App, cookie string) (string, string, bool) {
			a.mu.Lock()
			defer a.mu.Unlock()
			for _, d := range a.provDefs {
				if d.extras != nil && strings.HasPrefix(d.extras.Owner, "NewSessions[") &&
					d.extras.PolicyScheme != nil && d.extras.PolicyScheme.Name == cookie {
					return d.extras.Owner, d.where, true
				}
			}
			return "", "", false
		},
		Uses:          (*App).uses,
		AmendProvider: (*App).amendProvider,
		Context: func(a *App) context.Context {
			return context.WithValue(context.Background(), serviceAppKey{}, &a.info)
		},
		OnShutdown: func(a *App, drain func()) bool { return a.drains.add(drain) },
	})

	coreapi.SetReq(&coreapi.ReqHooks[App, Request]{
		AppOf: func(req Request) *App {
			if !req.live() {
				return nil
			}
			return req.run.a
		},
		Headers: func(req Request) string { return req.headers },
		AppOrigins: func(req Request) []string {
			if req.run == nil || req.run.a.origin == nil {
				return nil
			}
			return req.run.a.origin.list
		},
		EndTime: func(req Request) time.Time {
			if req.run == nil {
				return time.Time{}
			}
			return req.run.ended
		},
		Logger:         func(req Request) *slog.Logger { return req.run.a.log },
		AddFaultHeader: Request.addFaultHeader,
		Reserve: func(req Request, n int) []byte {
			run := req.lock()
			if run == nil {
				return nil
			}
			if run.guard != nil {
				run.mu.Unlock()
				return make([]byte, n)
			}
			b := run.ex.Slab().Reserve(n)
			run.mu.Unlock()
			return b
		},
		MarkPrivate: func(req Request) {
			if run := req.lock(); run != nil {
				if run.ex != nil {
					run.ex.MarkPrivate()
				}
				run.mu.Unlock()
			}
		},
		VaryCookie: func(req Request) {
			if run := req.lock(); run != nil {
				if run.ex != nil {
					run.ex.VaryCookie()
				}
				run.mu.Unlock()
			}
		},
		SetTrace: func(req Request, encoded string) {
			run := req.lock()
			if run == nil {
				return
			}
			if run.guard == nil && run.ex != nil {
				if c := run.ex.Context(); c != nil {
					c.SetTrace(encoded)
				}
			}
			run.mu.Unlock()
		},
		Route: func(req Request) (string, bool) {
			if !req.live() {
				return "", false
			}
			if req.run.rt == nil {
				return "", true
			}
			return req.run.rt.pattern, true
		},
		SetProbe: func(req Request, on bool) {
			if !req.live() {
				return
			}
			req.run.probe = probeOff
			if on {
				req.run.probe = probeOn
			}
		},
		Probe: func(req Request) (on, reached bool) {
			if !req.live() {
				return false, false
			}
			return req.run.probe != probeOff, req.run.probe == probeReached
		},
		ReadBody: func(req Request) ([]byte, int, string) {
			run := req.run
			body, err := run.ex.ReadBody(run.rt.maxBody, run.rt.bodyTimeout)
			if err != nil {
				var he *h1.Error
				if errors.As(err, &he) {
					return nil, he.Status, he.Reason
				}
				return nil, 400, ""
			}
			return body, 0, ""
		},
	})

	coreapi.SetResp(&coreapi.RespHooks[Response]{
		HeadBlock: func(res Response) []byte {
			if run := res.live(); run != nil {
				return run.ex.Pending().HeaderBlock()
			}
			return nil
		},
		Answer: func(res Response) (coreapi.Kind, []byte, []byte, string) {
			switch res.kind {
			case kindInner:
				if run := res.live(); run != nil {
					p := run.ex.Pending()
					return coreapi.Pending, *p.Body(), p.HeaderBlock(), ""
				}
			case kindFresh:
				return coreapi.Fresh, nil, nil, res.text
			}
			return coreapi.Other, nil, nil, ""
		},
		Pair: func(res Response, i int) (string, string, bool) {
			ps := res.pairs()
			if i >= len(ps) {
				return "", "", false
			}
			return ps[i].name, ps[i].value, true
		},
	})

	coreapi.SetKeys(&coreapi.KeyHooks[Key]{
		CheckKeys: checkKeys,
	})

	coreapi.SetCookies(&coreapi.CookieHooks[SetCookie]{
		CookieText: func(c SetCookie) (string, error) {
			var buf [384]byte
			b, err := appendSetCookie(buf[:0], &c)
			if err != nil {
				return "", err
			}
			return string(b), nil
		},
	})

	coreapi.SetRoutes(&coreapi.RouteHooks[Router, RouteOption, Policy, Request]{
		URLPolicy: func(label, where string, signer any, check func(context.Context, Request) error) Policy {
			return newRequestPolicy(label, where, nil, signer, func(f *provFrame, req Request) error { return check(f.ctx, req) })
		},
		ServeBuiltin: func(r *Router, b coreapi.Builtin, opts []RouteOption) {
			where := callerWhere()
			r.mustApp(b.Call, where)
			if r.full != "" && b.Path != "" && b.Path[0] != '/' {
				panic(registrationFailure("GET "+r.full+b.Path, refusalf("the pattern %q does not start with '/': write %q", b.Path, "/"+b.Path), where))
			}
			r.record(contract.Pending[*App, RouteOption]{Kind: contract.KindMetrics, Method: "GET", Pattern: b.Path, Where: where, Options: opts,
				Compile: func(a *App, outer string, scoped []RouteOption) error {
					return registerBuiltin(a, outer+b.Path, b, scoped, where)
				}})
		},
	})

	coreapi.SetLimit(&coreapi.LimitHooks[MiddlewareInfo]{
		Describe: func(d coreapi.LimitDecl) MiddlewareInfo {
			info := MiddlewareInfo{Name: d.Name, Answers: d.Answers, room: d.Room, shed: d.Shed}
			if d.Limiter != "" {
				info.limit = &limitDecl{kind: d.Kind, name: d.Limiter, same: d.Same, why: d.Why}
			}
			if d.Store != nil {
				info.bind = func(a *App) error {
					a.uses(d.Store, d.StoreWhat, d.StoreWhere)
					return nil
				}
			}
			return info
		},
	})
}

// link is what Signer.SignURL reads of a route for the values of in (an *In).
func (r Route[In]) link(in any) (coreapi.Link, error) {
	path, q, err := r.parts(in.(*In))
	if err != nil {
		return coreapi.Link{}, err
	}
	p := r.p
	return coreapi.Link{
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
func registerBuiltin(a *App, path string, b coreapi.Builtin, opts []RouteOption, where string) error {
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
