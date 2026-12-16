package bites

import (
	"sync"
)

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
