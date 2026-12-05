package bites

import (
	"log/slog"
	"sync"

	"github.com/nevindra/bites/internal/limithook"
)

// The limiters live in package limit (ADR 0055, ADR 0091), which imports this one. What a
// limiter needs that only this package can give (the room it writes in the request's slab, the
// app a request is served by, Shutdown's call to send its waiting requests away, the 503
// documented as the load shed answer, a RegistrationError) goes through internal/limithook,
// whose variables are set here, before limit is initialised. Nothing of it is exported: an
// application's middleware cannot reserve slab room or declare the shed answer, as before the
// limiters moved (ADR 0022).

func init() {
	limithook.Describe = func(d limithook.Decl) MiddlewareInfo {
		info := MiddlewareInfo{Name: d.Name, Answers: d.Answers, room: d.Room, shed: d.Shed}
		if d.Limiter != "" {
			info.limit = &limitDecl{kind: d.Kind, name: d.Limiter, same: d.Same, why: d.Why}
		}
		return info
	}
	limithook.Reserve = func(req Request, n int) []byte {
		if !req.live() {
			return nil
		}
		if req.run.guard != nil {
			return make([]byte, n)
		}
		return req.run.ex.Slab().Reserve(n)
	}
	limithook.AppOf = func(req Request) *App {
		if !req.live() {
			return nil
		}
		return req.run.a
	}
	limithook.Logger = func(a *App) *slog.Logger { return a.log }
	limithook.OnShutdown = func(a *App, drain func()) bool { return a.drains.add(drain) }
	limithook.Refuse = func(msg string) error { return &RegistrationError{msg: msg} }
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
