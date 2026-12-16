package bites

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nevindra/bites/internal/clock"
	"github.com/nevindra/bites/internal/engine"
)

// Health is the liveness and readiness paths of Options.Health (ADR 0052). Both are answered
// before app middleware, so an auth middleware does not refuse a probe and a rate limiter does
// not count one; they are public, listed in the start-up log, left out of the API document and not
// observed (ADR 0051). GET and HEAD are answered; another method is a 405. The zero Health serves
// "/livez" and "/readyz".
//
//   - Live: 200 text/plain "ok" for as long as the app serves, the drain included.
//   - Ready: the same 200 while the app wants traffic; 503 problem+json while the Components start
//     ("the app is starting", naming the Component, with Retry-After 1), from the moment the drain
//     starts ("the app is shutting down") or while a Component's Ready returns false ("the app is
//     not ready").
//
// Readiness checks no dependency by itself: a readiness that pings the database takes every
// replica out of the balancer at once when the database blips. A Component that wants that anyway
// has a Ready method.
//
// New panics for a path that does not begin with a slash or has a wildcard, query or fragment, the
// same path for both, and Off with a path; a route at either path is refused by Check, naming
// both.
type Health struct {
	// Live is the liveness path: answered 200 for as long as the app serves, the drain included,
	// to say the process is not wedged. Empty is "/livez".
	Live string
	// Ready is the readiness path: answered 200 while the app serves and wants traffic. Empty is
	// "/readyz".
	Ready string
	// Off serves neither path, for an app whose orchestrator probes something else. False, the
	// zero value, serves both.
	Off bool
}

// health is the app's state for Options.Health and ShutdownDelay, and the Components' readiness.
type health struct {
	on          bool
	live, ready string
	where       string // where New was called

	delay      time.Duration
	delayWhere string // where ShutdownDelay was given; "" when it was not

	readiers []Readier   // the Components that say whether the app wants traffic, fixed by Check
	draining atomic.Bool // the drain has started

	mu         sync.Mutex
	delayDone  chan struct{} // closed when the delay is over, made by the first shutdown (mu)
	delayTimer clock.Timer   // stopped when Close ends the delay early (mu)
	delayOver  bool          // delayDone is closed (mu)
	closed     bool          // close was called (mu)
}

// withHealth is the option of Options.Health.
func withHealth(h Health, where string) option {
	return func(a *App) {
		fail := func(format string, args ...any) {
			panic(&RegistrationError{msg: "Options.Health: " + fmt.Sprintf(format, args...) + "\n\tregistered at " + where})
		}
		if h.Off {
			if h.Live != "" || h.Ready != "" {
				fail("Off is true and a path is given: Off serves neither path, so a path would mean nothing; give one or the other")
			}
			a.custom["health"] = true
			return
		}
		if h.Live != "" || h.Ready != "" {
			a.custom["health"] = true
		}
		if h.Live == "" {
			h.Live = "/livez"
		}
		if h.Ready == "" {
			h.Ready = "/readyz"
		}
		for _, f := range []struct{ name, path string }{{"Live", h.Live}, {"Ready", h.Ready}} {
			if !strings.HasPrefix(f.path, "/") || strings.ContainsAny(f.path, "{}?#") {
				fail("Health.%s is %q, which is not a path: it must start with a slash and have no wildcard, query or fragment", f.name, f.path)
			}
		}
		if h.Live == h.Ready {
			fail("Health.Live and Health.Ready are both %q: a probe could not tell liveness from readiness; give each its own path", h.Live)
		}
		a.health.on, a.health.live, a.health.ready, a.health.where = true, h.Live, h.Ready, where
	}
}

// withShutdownDelay is the option of Options.ShutdownDelay: the drain fails readiness and keeps
// serving, with the listener open, for d before it stops accepting (ADR 0052, ADR 0029). A
// balancer learns of a deploy late (kube-proxy and an ingress apply an endpoint's removal some
// seconds after it happens, an AWS target group after its interval times its threshold); a
// listener closed at once refuses the connections it still sends. The delay is bounded by half of
// what is left of the grace, so the drain still has time. It is measured on the app's clock. New
// panics for a negative delay.
func withShutdownDelay(d time.Duration, where string) option {
	return func(a *App) {
		if d < 0 {
			panic(&RegistrationError{msg: fmt.Sprintf("Options.ShutdownDelay: the delay is %v, which is not a delay: give zero for none, or a positive duration such as 5*time.Second\n\tregistered at %s", d, where)})
		}
		a.health.delay, a.health.delayWhere = d, where
		a.custom["shutdown delay"] = true
	}
}

// wantsTraffic is whether every Component that says so wants traffic.
func (h *health) wantsTraffic() bool {
	for _, r := range h.readiers {
		if !r.Ready() {
			return false
		}
	}
	return true
}

// notReady is the names of the Components whose Ready answers false, in Manage order. It is
// read after Check, which fixes the Readiers, and reads each one's flag as /readyz does.
func (a *App) notReady() []string {
	a.mu.Lock()
	rs := a.health.readiers
	a.mu.Unlock()
	var names []string
	for _, r := range rs {
		if !r.Ready() {
			names = append(names, componentName(r))
		}
	}
	return names
}

// answerHealth answers a request for one of the paths of Options.Health, and reports whether it did.
// It runs before app middleware, and writes fixed bytes into the engine's buffer.
func (a *App) answerHealth(ex *engine.Exchange, method, path []byte) bool {
	h := &a.health
	var ready bool
	switch {
	case h.live != "" && len(path) == len(h.live) && string(path) == h.live:
	case h.ready != "" && len(path) == len(h.ready) && string(path) == h.ready:
		ready = true
	default:
		return false
	}
	if m := string(method); m != "GET" && m != "HEAD" {
		problem(ex, 405, "").Header("Allow", "GET, HEAD")
		return true
	}
	if ready {
		switch {
		case a.starting.Load():
			starting(problem(ex, 503, a.startingDetail()))
			return true
		case h.draining.Load():
			problem(ex, 503, "the app is shutting down")
			return true
		case !h.wantsTraffic():
			problem(ex, 503, "the app is not ready")
			return true
		}
	}
	r := ex.Respond(200)
	r.Header("Content-Type", "text/plain; charset=utf-8")
	b := r.Body()
	*b = append(*b, "ok"...)
	return true
}

// healthConflict returns a RegistrationError when a route is registered at a path Options.Health
// answers: the probe is answered before routing, so the route would never run (ADR 0052). Only the
// exact path is refused; a wildcard route that would also match it simply never sees it.
func (a *App) healthConflict(label, path, where string) *RegistrationError {
	h := &a.health
	if !h.on {
		return nil
	}
	for _, f := range []struct{ name, path string }{{"Live", h.live}, {"Ready", h.ready}} {
		if f.path != "" && f.path == path {
			return &RegistrationError{msg: fmt.Sprintf("%s: %s is the %s path of Options.Health (given at %s), which is answered before any route, so this route would never run: give the route or Health.%s another path, or set Health.Off\n\tregistered at %s", label, path, f.name, h.where, f.name, where)}
		}
	}
	return nil
}

// waitDelay is the shutdown delay (ADR 0052): the first Shutdown fixes its length, bounded by
// half of what is left of its context, and arms it on the app's clock; every Shutdown waits for
// it or for its own context. After Close there is nothing to wait for.
func (a *App) waitDelay(ctx context.Context) {
	h := &a.health
	h.mu.Lock()
	if h.delayDone == nil {
		h.delayDone = make(chan struct{})
		d := h.delay
		if dl, ok := ctx.Deadline(); ok {
			d = max(min(d, time.Until(dl)/2), 0)
		}
		if d == 0 || h.closed {
			h.endDelayLocked()
		} else {
			h.delayTimer = a.clk.AfterFunc(d, h.endDelay)
		}
	}
	done := h.delayDone
	h.mu.Unlock()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// endDelay ends the shutdown delay, once: when it has run its length, or when Close is called
// during it.
func (h *health) endDelay() {
	h.mu.Lock()
	h.endDelayLocked()
	h.mu.Unlock()
}

func (h *health) endDelayLocked() {
	if h.delayTimer != nil {
		h.delayTimer.Stop()
		h.delayTimer = nil
	}
	if h.delayDone != nil && !h.delayOver {
		h.delayOver = true
		close(h.delayDone)
	}
}

// closeDelay is Close's part: a delay in progress ends, and a later Shutdown does not wait.
func (h *health) closeDelay() {
	h.mu.Lock()
	h.closed = true
	h.endDelayLocked()
	h.mu.Unlock()
}

// answerStarting answers every request while the Components start (ADR 0079): the health paths as
// they are answered later, with /readyz naming the Component still starting, and a 503 problem+json
// with Retry-After for anything else. No route, middleware or Observer runs.
func (a *App) answerStarting(ex *engine.Exchange, method, path []byte) {
	if a.health.on && a.answerHealth(ex, method, path) {
		return
	}
	starting(problem(ex, 503, a.startingDetail()))
}

// starting adds the Retry-After of an answer sent while the Components start.
func starting(r *engine.Response) { r.Header("Retry-After", "1") }

// startingDetail is the detail of the 503 sent while the Components start.
func (a *App) startingDetail() string {
	if name := a.startingNow(); name != "" {
		return "the app is starting: " + name + " is still starting"
	}
	return "the app is starting"
}
