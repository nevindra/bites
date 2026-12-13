package limit

import (
	"context"
	"net/netip"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/middleware"
)

// The axes a Rate spends (ADR 0055, ADR 0003): none beyond the two allocations of a typed JSON
// request, on every path through the chain, because the RateLimit header is written in room the
// app reserved in the request's slab at Registration (slabRoom). These rows were in the core's
// budget_test.go and security_budget_test.go before the limiters moved here, with the same
// numbers.

var passThrough = bites.MiddlewareFunc(func(ctx context.Context, _ bites.Request, next bites.Next) (bites.Response, error) {
	return next.Call(ctx), nil
})

type noopObserver struct{ n int }

func (o *noopObserver) Start(ctx context.Context, _ bites.Request) context.Context { return ctx }
func (o *noopObserver) End(context.Context, bites.Request, bites.Outcome)          { o.n++ }

// unreached is a Rate no request of a loop reaches, so every answer has the same length.
func unreached(name string) *Rate {
	return NewRate(RateOptions{Name: name, Limit: 1_000_000_000, Period: time.Second})
}

func TestRequestIDAndARateKeepTheirRoomOnEveryPathThroughTheChain(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	for _, tc := range []struct {
		name string
		reg  func(a *bites.App, l *Rate)
		opts []func(*bites.Options)
	}{
		{"a Rate on the route", func(a *bites.App, l *Rate) { a.Public().Post("/users/{id}", budgetHandler, bites.Use(l)) }, nil},
		{"RequestID on the app and a Rate on the route", func(a *bites.App, l *Rate) {
			a.Use(middleware.RequestID())
			a.Public().Post("/users/{id}", budgetHandler, bites.Use(l))
		}, nil},
		{"RequestID on the app and two Rates on the route", func(a *bites.App, l *Rate) {
			a.Use(middleware.RequestID())
			a.Public().Post("/users/{id}", budgetHandler, bites.Use(l, unreached("second")))
		}, nil},
		{"a Rate on the route of an app with an Observer, behind a pass-through app middleware", func(a *bites.App, l *Rate) {
			a.Use(passThrough)
			a.Public().Post("/users/{id}", budgetHandler, bites.Use(l))
		}, []func(*bites.Options){func(o *bites.Options) { o.Observers = []bites.Observer{&noopObserver{}} }}},
		{"RequestID and a Rate on the app, each wrapped in a function with Wrap", func(a *bites.App, l *Rate) {
			id := middleware.RequestID()
			a.Use(bites.Wrap(id, func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
				return id.Serve(ctx, req, next)
			}),
				bites.Wrap(l, func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
					return l.Serve(ctx, req, next)
				}))
			a.Public().Post("/users/{id}", budgetHandler)
		}, nil},
		{"a Rate, in memory, keyed by the client address, on the app", func(a *bites.App, l *Rate) {
			a.Use(l)
			a.Public().Post("/users/{id}", budgetHandler)
		}, nil},
	} {
		c := memRigWith(t, tc.opts, func(a *bites.App) { tc.reg(a, unreached("default")) })
		got := keepAlive(t, c, post("/users/42?expand=true&page=3", typedBody), "HTTP/1.1 200 OK")
		t.Logf("%s: %v allocations per request", tc.name, got)
		if got != 2 {
			t.Errorf("%s: allocs/request = %v, want exactly 2: the generated id and each RateLimit header are written in room the slab was sized with (slabRoom)", tc.name, got)
		}
	}
}

// freeStore is a Store that allocates nothing: it answers every Take allowed, and keeps the last
// Limiter it was given.
type freeStore struct{ limiter string }

func (s *freeStore) Take(_ context.Context, t Take) (Decision, error) {
	s.limiter = t.Limiter
	return Decision{Allowed: true, Remaining: t.Burst - 1, Reset: t.Interval}, nil
}

func (s *freeStore) Reset(context.Context, string, string) error { return nil }

func TestTheRatesNameReachesAStoreInTheTakeWithNoAllocation(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	// T5 of the redesign: the Name a Store keeps a limit's buckets under is a field of the Take,
	// not a string the core builds, so naming the limiter costs nothing. A Key function that
	// returns a constant keeps the key itself from costing an allocation, which the client's
	// address given to a Store does (its text).
	st := &freeStore{}
	key := func(bites.Request) string { return "tenant-7" }
	rate := NewRate(RateOptions{Name: "login", Limit: 1_000_000_000, Period: time.Second, Key: key, Store: st, OnStoreError: FailClosed})
	c := memRig(t, func(a *bites.App) { a.Public().Post("/users/{id}", budgetHandler, bites.Use(rate)) })
	got := keepAlive(t, c, post("/users/42?expand=true&page=3", typedBody), "HTTP/1.1 200 OK")
	t.Logf("a typed JSON POST behind a Rate with a Store: %v allocations per request", got)
	if st.limiter != "login" {
		t.Fatalf("the Store was given the Limiter %q, want the Rate's Name", st.limiter)
	}
	if got != 2 {
		t.Fatalf("allocs/request = %v, want exactly 2: the Take carries the Name as it is, with nothing built", got)
	}
}

func TestTheWholeSecurityStackOnATypedPOSTStillAllocatesTwice(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	const token = "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJhZGEifQ.c2lnbmF0dXJlLXNpZ25hdHVyZQ"
	opts := []func(*bites.Options){func(o *bites.Options) {
		o.TrustedProxies = bites.TrustedProxies{Prefixes: []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}}
	}}
	c := memRigWith(t, opts, func(a *bites.App) {
		a.Use(middleware.RequestID(), middleware.SecurityHeaders(), unreached("default"), middleware.CSRF(middleware.CSRFOptions{Origins: []string{"https://app.example.com"}}))
		a.Provide(func(_ context.Context, tok bites.BearerCredential) (budgetUser, error) {
			return budgetUser{ID: "ada"}, nil
		})
		a.Public().Post("/users/{id}", budgetAuthedHandler)
	})
	extra := "X-Forwarded-For: 198.51.100.9\r\nX-Forwarded-Proto: https\r\nOrigin: https://app.example.com\r\nCookie: s=1\r\nAuthorization: Bearer " + token + "\r\n"
	got := keepAlive(t, c, postWith("/users/42?expand=true&page=3", extra, typedBody), "HTTP/1.1 200 OK")
	t.Logf("RequestID, SecurityHeaders with HSTS, Rate, CSRF and a BearerCredential Provider behind a trusted proxy: %v allocations per request", got)
	if got != 2 {
		t.Fatalf("allocs/request = %v, want exactly 2", got)
	}
}
