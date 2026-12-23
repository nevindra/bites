package bites_test

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"net"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/idempotency"
	"github.com/nevindra/bites/internal/clock"
	"github.com/nevindra/bites/internal/memconn"
	"github.com/nevindra/bites/internal/ws"
	"github.com/nevindra/bites/middleware"
	"github.com/nevindra/bites/observe"
	"github.com/nevindra/bites/realtime"
)

type (
	budgetShared  struct{ Region string }
	budgetPartner struct{ Key string }
)

// needsBudgetShared is a policy that needs a budgetShared and a value made of a credential.
func needsBudgetShared[K any](_ context.Context, _ struct {
	Shared budgetShared
	K      K
}) error {
	return nil
}

func TestTheSecurityMiddlewareAndProvidersCostWhatTheirADRsSay(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	const token = "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJhZGEifQ.c2lnbmF0dXJlLXNpZ25hdHVyZQ"
	bearer := func(_ context.Context, tok bites.BearerCredential) (budgetUser, error) {
		if string(tok) != token {
			return budgetUser{}, bites.Unauthorized("the token is not valid")
		}
		return budgetUser{ID: "ada"}, nil
	}
	apiKey := func(_ context.Context, d struct {
		Key bites.APIKeyCredential `header:"X-API-Key"`
	}) (budgetUser, error) {
		if string(d.Key) != "k_live_0123456789abcdef" {
			return budgetUser{}, bites.Unauthorized("the key is not valid")
		}
		return budgetUser{ID: "svc"}, nil
	}
	csrfMW := middleware.CSRF(middleware.CSRFOptions{Origins: []string{"https://app.example.com"}})
	const csrfTok = "q1w2e3r4t5y6u7i8o9p0a1s2d3f4g5h6j7k8l9z0x1c"
	for _, tc := range []struct {
		name, extra string
		reg         func(a *bites.App)
		want        float64
	}{
		{"SecurityHeaders, plain HTTP", "", func(a *bites.App) { a.Use(middleware.SecurityHeaders()); a.Public().Post("/users/{id}", budgetHandler) }, 2},
		{"SecurityHeaders, every option set (Permissions-Policy, opener, embedder and resource policies)", "", func(a *bites.App) {
			a.Use(middleware.SecurityHeaders(middleware.SecurityHeadersOptions{CrossOriginOpenerPolicy: "same-origin-allow-popups", CrossOriginEmbedderPolicy: "credentialless", CrossOriginResourcePolicy: "cross-origin"}))
			a.Public().Post("/users/{id}", budgetHandler)
		}, 2},
		{"a Provider of a BearerCredential, a token that verifies", "Authorization: Bearer " + token + "\r\n", func(a *bites.App) { a.Provide(bearer); a.Public().Post("/users/{id}", budgetAuthedHandler) }, 2},
		{"CSRF, a POST from the same origin", "Cookie: s=1\r\nSec-Fetch-Site: same-origin\r\n", func(a *bites.App) { a.Use(csrfMW); a.Public().Post("/users/{id}", budgetHandler) }, 2},
		{"CSRF, a POST with the token and no Origin", "Cookie: s=1; __Host-csrf=" + csrfTok + "\r\nX-CSRF-Token: " + csrfTok + "\r\n", func(a *bites.App) { a.Use(csrfMW); a.Public().Post("/users/{id}", budgetHandler) }, 2},
		{"a Provider of an APIKeyCredential, a key that verifies", "X-API-Key: k_live_0123456789abcdef\r\n", func(a *bites.App) { a.Provide(apiKey); a.Public().Post("/users/{id}", budgetAuthedHandler) }, 2},
		{"Authenticated over the Bearer Provider, a token that verifies", "Authorization: Bearer " + token + "\r\n", func(a *bites.App) {
			a.Provide(bearer)
			a.Require(bites.Authenticated[budgetUser]()).Post("/users/{id}", budgetAuthedHandler)
		}, 2},
		{"APIKey, a key that matches", "X-API-Key: k_live_0123456789abcdef\r\n", func(a *bites.App) {
			a.Require(bites.APIKey("X-API-Key", bites.NewSecret("k_live_0123456789abcdef"))).Post("/users/{id}", budgetHandler)
		}, 2},
		{"BearerToken, a token that matches", "Authorization: Bearer " + token + "\r\n", func(a *bites.App) {
			a.Require(bites.BearerToken(bites.NewSecret(token))).Post("/users/{id}", budgetHandler)
		}, 2},
		{"AnyOf a Bearer token and an API key, the key, its second", "X-API-Key: k_live_0123456789abcdef\r\n", func(a *bites.App) {
			a.Require(bites.AnyOf(bites.BearerToken(bites.NewSecret(token)), bites.APIKey("X-API-Key", bites.NewSecret("k_live_0123456789abcdef")))).Post("/users/{id}", budgetHandler)
		}, 2},
		{"AnyOf of two policies that need one Provider beside their own credential, the second", "X-API-Key: k_live_0123456789abcdef\r\n", func(a *bites.App) {
			a.Provide(bearer)
			a.Provide(func(context.Context, struct{}) (budgetShared, error) { return budgetShared{"eu"}, nil })
			a.Provide(func(_ context.Context, d struct {
				Key bites.APIKeyCredential `header:"X-API-Key"`
			}) (budgetPartner, error) {
				return budgetPartner{string(d.Key)}, nil
			})
			a.Require(bites.AnyOf(bites.Allow(needsBudgetShared[budgetUser]), bites.Allow(needsBudgetShared[budgetPartner]))).Post("/users/{id}", budgetHandler)
		}, 2},
		{"an Opt field of the Bearer Provider's value, a token that verifies", "Authorization: Bearer " + token + "\r\n", func(a *bites.App) { a.Provide(bearer); a.Public().Post("/users/{id}", budgetOptHandler) }, 2},
		{"an Opt field of the Bearer Provider's value, no credential", "", func(a *bites.App) { a.Provide(bearer); a.Public().Post("/users/{id}", budgetOptHandler) }, 2},
	} {
		c := memRigWith(t, nil, tc.reg)
		got := keepAlive(t, c, postWith("/users/42?expand=true&page=3", tc.extra, typedBody), "HTTP/1.1 200 OK")
		t.Logf("%s: %v allocations per request", tc.name, got)
		if got != tc.want {
			t.Errorf("%s: allocs/request = %v, want exactly %v", tc.name, got, tc.want)
		}
	}
}

func TestRequestIDKeepsItsRoomOnEveryPathThroughTheChain(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	// The cases with a limit.Rate beside RequestID are in limit/budget_test.go, since package
	// limit imports this one and a test of this package cannot import it.
	for _, tc := range []struct {
		name string
		reg  func(a *bites.App)
	}{
		{"RequestID on the app", func(a *bites.App) { a.Use(middleware.RequestID()); a.Public().Post("/users/{id}", budgetHandler) }},
		{"RequestID on the app, before a group's pass-through middleware", func(a *bites.App) {
			a.Use(middleware.RequestID())
			g := a.Public().Group("/users")
			g.Use(passThrough)
			g.Post("/{id}", budgetHandler)
		}},
		{"RequestID on the app of an app with an Observer", func(a *bites.App) {
			bites.WithObserver(&noopObserver{})(a)
			a.Use(middleware.RequestID())
			a.Public().Post("/users/{id}", budgetHandler)
		}},
		{"RequestID on the app, before a pass-through app middleware", func(a *bites.App) {
			a.Use(middleware.RequestID(), passThrough)
			a.Public().Post("/users/{id}", budgetHandler)
		}},
		{"RequestID on the app, wrapped in a function with Wrap", func(a *bites.App) {
			id := middleware.RequestID()
			a.Use(bites.Wrap(id, func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
				return id.Serve(ctx, req, next)
			}))
			a.Public().Post("/users/{id}", budgetHandler)
		}},
	} {
		c := memRig(t, tc.reg)
		got := keepAlive(t, c, post("/users/42?expand=true&page=3", typedBody), "HTTP/1.1 200 OK")
		t.Logf("%s: %v allocations per request", tc.name, got)
		if got != 2 {
			t.Errorf("%s: allocs/request = %v, want exactly 2: the generated id is written in room the slab was sized with (slabRoom)", tc.name, got)
		}
	}
}

func TestATypedJSONPOSTBehindTheFirstPartyMiddlewareCostsWhatTheTableOfADR0032Says(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	jsonDiscard := slog.New(slog.NewJSONHandler(io.Discard, nil))
	const origin = "Origin: https://app.example.com\r\n"
	cors := middleware.CORS(middleware.CORSOptions{Origins: []string{"https://app.example.com"}, Credentials: true, ExposeHeaders: []string{"X-Request-ID"}})
	corsFunc := middleware.CORS(middleware.CORSOptions{AllowOrigin: func(o string) bool { return o == "https://tenant.example.net" }})
	corsWild := middleware.CORS(middleware.CORSOptions{Origins: []string{"https://*.example.com"}, Credentials: true, ExposeHeaders: []string{"X-Request-ID"}})
	// The rows that give their route a Timeout, which is a route's option and not middleware.
	withTimeout := map[string]bool{"Timeout, finished in time": true, "all four, a JSON access log": true}
	for _, tc := range []struct {
		name  string
		extra string
		mw    []bites.Middleware
		want  float64
		obs   []bites.Observer
	}{
		{"RequestID, one generated", "", []bites.Middleware{middleware.RequestID()}, 2, nil},
		{"RequestID, one taken from the request", "X-Request-ID: 3f2b8a4e-9c1d-4e8a-b0a1-5d6c7e8f9a0b\r\n", []bites.Middleware{middleware.RequestID()}, 2, nil},
		{"CORS, a simple request from a listed origin", origin, []bites.Middleware{cors}, 2, nil},
		{"CORS, a request with no Origin", "", []bites.Middleware{cors}, 2, nil},
		{"CORS, a simple request matched by a wildcard subdomain", "Origin: https://a.b.example.com\r\n", []bites.Middleware{corsWild}, 2, nil},
		{"CORS, a simple request allowed by an AllowOrigin that allocates nothing", "Origin: https://tenant.example.net\r\n", []bites.Middleware{corsFunc}, 2, nil},
		{"CORS, a simple request from an origin no wildcard matches", "Origin: https://evilexample.com\r\n", []bites.Middleware{corsWild}, 2, nil},
		{"Timeout, finished in time", "", nil, 2, nil},
		{"all four, a JSON access log", origin + "X-Request-ID: abc\r\n", []bites.Middleware{middleware.RequestID(), cors}, 3, []bites.Observer{observe.AccessLog(observe.AccessLogOptions{Logger: jsonDiscard})}},
		{"AccessLog, a text handler that discards", "", nil, 2, []bites.Observer{observe.AccessLog(observe.AccessLogOptions{Logger: discard})}},
		{"AccessLog, a JSON handler that discards", "", nil, 2, []bites.Observer{observe.AccessLog(observe.AccessLogOptions{Logger: jsonDiscard})}},
		{"RequestID and AccessLog, a text handler that discards", "", []bites.Middleware{middleware.RequestID()}, 3, []bites.Observer{observe.AccessLog(observe.AccessLogOptions{Logger: discard})}},
		{"RequestID and AccessLog, a JSON handler that discards", "", []bites.Middleware{middleware.RequestID()}, 3, []bites.Observer{observe.AccessLog(observe.AccessLogOptions{Logger: jsonDiscard})}},
		{"AccessLog, a level the logger does not log", "", nil, 2, []bites.Observer{observe.AccessLog(observe.AccessLogOptions{Logger: discard, Level: slog.LevelDebug})}},
	} {
		c := memRig(t, func(a *bites.App) {
			if len(tc.obs) > 0 {
				bites.WithObserver(tc.obs...)(a)
			}
			if len(tc.mw) > 0 {
				a.Use(tc.mw...)
			}
			var opts []bites.RouteOption
			if withTimeout[tc.name] {
				opts = append(opts, bites.Timeout(time.Second))
			}
			a.Public().Post("/users/{id}", budgetHandler, opts...)
		})
		got := keepAlive(t, c, postWith("/users/42?expand=true&page=3", tc.extra, typedBody), "HTTP/1.1 200 OK")
		t.Logf("%s: %v allocations per request", tc.name, got)
		if tc.want >= 0 && got != tc.want {
			t.Errorf("%s: allocs/request = %v, want exactly %v", tc.name, got, tc.want)
		}
	}
}

func TestATypedJSONPOSTWithANoOpObserverStillAllocatesTwice(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	for _, tc := range []struct {
		name string
		mw   []bites.Middleware
		obs  []bites.Observer
	}{
		{"one Observer, no middleware", nil, []bites.Observer{&noopObserver{}}},
		{"three Observers, no middleware", nil, []bites.Observer{&noopObserver{}, &noopObserver{}, &noopObserver{}}},
		{"one Observer behind RequestID", []bites.Middleware{middleware.RequestID()}, []bites.Observer{&noopObserver{}}},
	} {
		c := memRig(t, func(a *bites.App) {
			bites.WithObserver(tc.obs...)(a)
			if len(tc.mw) > 0 {
				a.Use(tc.mw...)
			}
			a.Public().Post("/users/{id}", budgetHandler)
		})
		got := keepAlive(t, c, post("/users/42?expand=true&page=3", typedBody), "HTTP/1.1 200 OK")
		t.Logf("%s: %v allocations per request", tc.name, got)
		if got != 2 {
			t.Errorf("%s: allocs/request = %v, want exactly 2 (ADR 0051: the hook costs none)", tc.name, got)
		}
	}
}

func TestATypedJSONPOSTWithATraceContextStillAllocatesTwice(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	const tp = "traceparent: 00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01\r\ntracestate: congo=t61rcWkgMzE,rojo=00f067aa0ba902b7\r\n"
	for _, tc := range []struct {
		name  string
		extra string
		begin bool
		mw    bool
	}{
		{"a valid traceparent and tracestate, no middleware", tp, false, false},
		{"a valid traceparent and tracestate, behind middleware", tp, false, true},
		{"no traceparent, Begin", "", true, false},
		{"no traceparent, not Begin", "", false, false},
	} {
		c := memRig(t, func(a *bites.App) {
			bites.WithTraceContext(bites.TraceContext{Begin: tc.begin})(a)
			if tc.mw {
				a.Use(middleware.RequestID())
			}
			a.Public().Post("/users/{id}", func(ctx context.Context, in budgetIn) (budgetOut, error) {
				if tr, ok := observe.TraceFrom(ctx); ok && tr.ID == (observe.TraceID{}) {
					return budgetOut{}, nil
				}
				return budgetHandler(ctx, in)
			})
		})
		got := keepAlive(t, c, postWith("/users/42?expand=true&page=3", tc.extra, typedBody), "HTTP/1.1 200 OK")
		t.Logf("%s: %v allocations per request", tc.name, got)
		if got != 2 {
			t.Errorf("%s: allocs/request = %v, want exactly 2 (ADR 0059: the trace lives in the slab)", tc.name, got)
		}
	}
}

func TestATypedJSONPOSTCountedByMetricsStillAllocatesTwice(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	m := observe.NewMetrics()
	c := memRig(t, func(a *bites.App) {
		bites.WithObserver(m)(a)
		a.Public().Post("/users/{id}", budgetHandler)
	})
	got := keepAlive(t, c, post("/users/42?expand=true&page=3", typedBody), "HTTP/1.1 200 OK")
	t.Logf("a typed POST counted by Metrics: %v allocations per request", got)
	if got != 2 {
		t.Fatalf("allocs/request = %v, want exactly 2 (ADR 0060: a series that exists costs none)", got)
	}
}

func TestAnAccessLogWithATraceCostsWhatTheTableOfADR0059Says(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	const tp = "traceparent: 00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01\r\n"
	c := memRig(t, func(a *bites.App) {
		bites.WithTraceContext(bites.TraceContext{})(a)
		bites.WithObserver(observe.AccessLog(observe.AccessLogOptions{Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))}))(a)
		a.Public().Post("/users/{id}", budgetHandler)
	})
	got := keepAlive(t, c, postWith("/users/42?expand=true&page=3", tp, typedBody), "HTTP/1.1 200 OK")
	t.Logf("AccessLog with trace_id and span_id: %v allocations per request", got)
	if got != 3 {
		t.Fatalf("allocs/request = %v, want exactly 3 (the record's attributes past five, as with a request id)", got)
	}
}

// AccessLogOptions.Headers adds its attributes into the record's buffer, sized for all eight, with
// keys made at construction, so a header costs only what an attribute past the record's inline
// five costs (one allocation, once for any number); a configured header the request does not carry
// costs nothing. A request that succeeds on a route of Skip writes no record and allocates
// nothing for it (ADR 0003's row of AccessLog).
func TestAnAccessLogWithHeadersOrSkipCostsWhatTheTableOfADR0003Says(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	jsonDiscard := slog.New(slog.NewJSONHandler(io.Discard, nil))
	eight := []string{"User-Agent", "X-Tenant", "Accept-Language", "X-Client", "X-Region", "X-Build", "X-Device", "X-App"}
	var sent8 string
	for i, h := range eight {
		sent8 += h + ": v" + strconv.Itoa(i) + "\r\n"
	}
	for _, tc := range []struct {
		name  string
		extra string
		o     observe.AccessLogOptions
		want  float64
	}{
		{"no header configured", "", observe.AccessLogOptions{}, 2},
		{"three headers configured, none sent", "", observe.AccessLogOptions{Headers: eight[:3]}, 2},
		{"three headers configured and sent", "User-Agent: curl/8.5\r\nX-Tenant: acme\r\nAccept-Language: en\r\n", observe.AccessLogOptions{Headers: eight[:3]}, 3},
		{"eight headers configured and sent", sent8, observe.AccessLogOptions{Headers: eight}, 3},
		{"a route of Skip, succeeding", "", observe.AccessLogOptions{Skip: []string{"/users/{id}"}}, 2},
		{"a route of Skip, succeeding, eight headers sent", sent8, observe.AccessLogOptions{Skip: []string{"/users/{id}"}, Headers: eight}, 2},
	} {
		tc.o.Logger = jsonDiscard
		c := memRig(t, func(a *bites.App) {
			bites.WithObserver(observe.AccessLog(tc.o))(a)
			a.Public().Post("/users/{id}", budgetHandler)
		})
		got := keepAlive(t, c, postWith("/users/42?expand=true&page=3", tc.extra, typedBody), "HTTP/1.1 200 OK")
		t.Logf("%s: %v allocations per request", tc.name, got)
		if got != tc.want {
			t.Errorf("%s: allocs/request = %v, want exactly %v", tc.name, got, tc.want)
		}
	}
}

// A request that never calls AddLogAttrs(ctx, ...) pays nothing for it, and the context stays in
// its 144-byte size class (reqctx_test.go). The attributes live in the lazily made part of the
// context (ADR 0032), so a handler that adds one pays three allocations on a line that is written:
// that part (1), the room its slice grows to for one attribute (1), and the record's sixth
// attribute (1, past the five it holds inline: method, path, status, size and duration), which the
// base of 2 does not include. With no Observer there is no line to carry the attribute, and
// nothing is kept or allocated.
func TestAHandlerThatAddsALogAttributeThroughItsContextPaysThreeAllocationsOnALineAndNothingWithoutOne(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	jsonDiscard := slog.New(slog.NewJSONHandler(io.Discard, nil))
	adds := func(ctx context.Context, in budgetIn) (budgetOut, error) {
		bites.AddLogAttrs(ctx, slog.Int64("order", in.ID))
		return budgetHandler(ctx, in)
	}
	for _, tc := range []struct {
		name string
		obs  []bites.Observer
		want float64
	}{
		// With no Observer there is no line to carry the attribute: nothing is kept, nothing allocated.
		{"no Observer", nil, 2},
		// 2 for the request, 1 for the part of the context that holds the attributes, 1 for their
		// slice and 1 for the record's sixth attribute.
		{"an access log, a JSON handler that discards", []bites.Observer{observe.AccessLog(observe.AccessLogOptions{Logger: jsonDiscard})}, 5},
	} {
		c := memRig(t, func(a *bites.App) {
			if len(tc.obs) > 0 {
				bites.WithObserver(tc.obs...)(a)
			}
			a.Public().Post("/users/{id}", adds)
		})
		got := keepAlive(t, c, post("/users/42?expand=true&page=3", typedBody), "HTTP/1.1 200 OK")
		t.Logf("%s: %v allocations per request", tc.name, got)
		if got != tc.want {
			t.Errorf("%s: allocs/request = %v, want exactly %v", tc.name, got, tc.want)
		}
	}
}

func TestReadingTheRequestIDFromTheContextCostsNothingAndLoggerCostsItsWith(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	for _, tc := range []struct {
		name string
		h    func(context.Context, budgetIn) (budgetOut, error)
		want float64
	}{
		{"RequestIDFrom in the handler", func(ctx context.Context, in budgetIn) (budgetOut, error) {
			_ = middleware.RequestIDFrom(ctx)
			return budgetHandler(ctx, in)
		}, 2},
		{"Logger in the handler, with the request id", func(ctx context.Context, in budgetIn) (budgetOut, error) {
			_ = bites.Logger(ctx)
			return budgetHandler(ctx, in)
		}, -1},
	} {
		c := memRig(t, func(a *bites.App) {
			bites.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))(a)
			a.Use(middleware.RequestID())
			a.Public().Post("/users/{id}", tc.h)
		})
		got := keepAlive(t, c, postWith("/users/42?expand=true&page=3", "", typedBody), "HTTP/1.1 200 OK")
		t.Logf("%s: %v allocations per request", tc.name, got)
		if tc.want >= 0 && got != tc.want {
			t.Errorf("%s: allocs/request = %v, want exactly %v", tc.name, got, tc.want)
		}
	}
}

// The names budget_test.go has, as the rows that moved here call them.

type (
	budgetIn         = bites.BudgetIn
	budgetOut        = bites.BudgetOut
	budgetAuthedIn   = bites.BudgetAuthedIn
	budgetProvidedIn = bites.BudgetProvidedIn
	budgetUser       = bites.BudgetUser
	noopObserver     = bites.NoopObserver
)

const typedBody = bites.TypedBody

var (
	memRig              = bites.MemRig
	memRigWith          = bites.MemRigWith
	keepAlive           = bites.KeepAlive
	post                = bites.Post
	postWith            = bites.PostWith
	postAuth            = bites.PostAuth
	formPost            = bites.FormPost
	budgetHandler       = bites.BudgetHandler
	budgetAuthedHandler = bites.BudgetAuthedHandler
	budgetValidHandler  = bites.BudgetValidHandler
	budgetFormHandler   = bites.BudgetFormHandler
	budgetOptHandler    = bites.BudgetOptHandler
	budgetSessionOf     = bites.BudgetSessionOf
	budgetCallerOf      = bites.BudgetCallerOf
	budgetStatic        = bites.BudgetStatic
	readsHeader         = bites.ReadsHeader
	readsClient         = bites.ReadsClient
	passThrough         = bites.PassThrough
)

const raceEnabled = bites.RaceEnabled

var newWith = bites.NewWith

// forgetful is an idempotency.Store that claims every key and keeps nothing, so a request sent
// again on one connection runs the whole claim, run and keep path each time.
type forgetful struct{}

func (forgetful) Claim(context.Context, idempotency.Claim) (idempotency.Entry, error) {
	return idempotency.Entry{State: idempotency.Claimed}, nil
}
func (forgetful) Complete(context.Context, idempotency.Completion) error { return nil }
func (forgetful) Release(context.Context, string, idempotency.Token) error {
	return nil
}

type replayCaller struct{ token string }

// The budget of a typed POST behind bites/idempotency (ADR 0003, ADR 0090). It lives in the root
// because it measures with the root's in-memory rig; the middleware is the package's own.
func TestATypedJSONPOSTBehindIdempotencyCostsWhatTheTableOfADR0003Says(t *testing.T) {
	if bites.RaceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	const key = "Idempotency-Key: 9f1c2a3b-4d5e-4f60-8a7b-0c1d2e3f4a5b\r\n"
	// A replay runs the route's Providers and policies before it is answered (ADR 0090).
	guarded := func(mw bites.Middleware) net.Conn {
		return memRigWith(t, nil, func(a *bites.App) {
			a.Provide(func(_ context.Context, b bites.BearerCredential) (replayCaller, error) {
				return replayCaller{string(b)}, nil
			})
			a.Require(bites.Authenticated[replayCaller]()).Post("/users/{id}", budgetHandler, bites.Use(mw))
		})
	}
	for _, tc := range []struct {
		name, extra string
		mw          bites.Middleware
		want        float64
		route       func(bites.Middleware) net.Conn // nil for the public route
	}{
		{"no middleware, the route of ADR 0003", "", nil, 2, nil},
		{"idempotency, a request with no key", "", idempotency.New(idempotency.Options{}), 2, nil},
		{"idempotency, a key whose answer is kept: the request sent again, which is a replay", key, idempotency.New(idempotency.Options{}), 6, nil},
		{"idempotency, a replay on a route behind a policy and a Provider that reads a Bearer token", key + "Authorization: Bearer t\r\n", idempotency.New(idempotency.Options{}), 6, guarded},
		{"idempotency, a key claimed and kept every time (the first request of each key)", key, idempotency.New(idempotency.Options{Store: forgetful{}}), 7, nil},
	} {
		route := tc.route
		if route == nil {
			route = func(mw bites.Middleware) net.Conn { return bites.BudgetRoute(t, mw) }
		}
		c := route(tc.mw)
		got := bites.KeepAlive(t, c, bites.PostWith("/users/42?expand=true&page=3", tc.extra, bites.TypedBody), "HTTP/1.1 200 OK")
		t.Logf("%s: %v allocations per request", tc.name, got)
		if got > tc.want || (tc.want == 2 && got != 2) {
			t.Errorf("%s: allocs/request = %v, want 2 for a request with no key and at most %v otherwise", tc.name, got, tc.want)
		}
	}
}

// The allocation rows of a WebSocket (ADR 0003, ADR 0047): a message read costs the one buffer it
// is copied into, a Send costs the frame it builds, a Publish costs one frame whatever the number
// of subscribers. Each is measured on a connection that has finished its handshake, over loopback
// TCP (the engine writes inline there) and through memory (the flusher writes there).

type budgetWSOut struct {
	Text string `json:"text"`
}

type budgetWSMsg struct{ Text string }

type budgetWSRig struct {
	c       net.Conn
	br      *bufio.Reader
	sock    *bites.Socket[budgetWSOut]
	got     atomic.Int64
	closeCh chan bites.CloseInfo
	look    atomic.Pointer[func(context.Context)] // what OnMessage does with its context, when set
}

// budgetWS serves one WebSocket route on a connection of the kind rig makes and returns the
// client end once the socket is open in the engine. The handler counts each message it reads in
// got.
func budgetWS(t *testing.T, rig func(*testing.T, func(*bites.App)) net.Conn) *budgetWSRig {
	t.Helper()
	r := &budgetWSRig{closeCh: make(chan bites.CloseInfo, 1)}
	ready := make(chan struct{})
	c := rig(t, func(a *bites.App) {
		a.Public().WebSocket("/ws", func(_ context.Context, _ struct{}, s *bites.Socket[budgetWSOut]) (bites.Inbox[budgetWSMsg], error) {
			r.sock = s
			close(ready)
			return bites.Inbox[budgetWSMsg]{
				OnMessage: func(ctx context.Context, _ budgetWSMsg) error {
					if f := r.look.Load(); f != nil {
						(*f)(ctx)
					}
					r.got.Add(1)
					return nil
				},
				OnClose: func(info bites.CloseInfo) { r.closeCh <- info },
			}, nil
		})
	})
	r.c = c
	req := "GET /ws HTTP/1.1\r\nHost: test\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n"
	if _, err := c.Write([]byte(req)); err != nil {
		t.Fatal(err)
	}
	r.br = bufio.NewReader(c)
	for {
		line, err := r.br.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(line, "HTTP/1.1 ") && !strings.HasPrefix(line, "HTTP/1.1 101") {
			t.Fatalf("handshake answered %q", line)
		}
		if line == "\r\n" {
			break
		}
	}
	<-ready
	// The client reads the 101 before the engine has marked the socket open, and a Send until
	// then is queued for the flusher rather than written inline. A message is read only once the
	// socket is open, so its OnMessage shows the engine is done with the handshake.
	if _, err := c.Write(ws.AppendClientFrame(nil, true, ws.OpText, []byte(`{"text":"open"}`), [4]byte{1, 2, 3, 4})); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); r.got.Load() == 0; runtime.Gosched() {
		if time.Now().After(deadline) {
			t.Fatal("the socket did not read a message in 5 s")
		}
	}
	return r
}

var budgetWSFrame = ws.AppendClientFrame(nil, true, ws.OpText, []byte(`{"text":"hello"}`), [4]byte{1, 2, 3, 4})

// perOne sends one message and returns once the handler has it.
func (r *budgetWSRig) perOne() {
	want := r.got.Load() + 1
	r.c.Write(budgetWSFrame)
	for r.got.Load() < want {
		runtime.Gosched()
	}
}

// perMessage returns the mallocs per message the client sends on r.
func (r *budgetWSRig) perMessage() float64 {
	for range 30 {
		r.perOne()
	}
	return testing.AllocsPerRun(300, r.perOne)
}

// drain reads, without allocating, every byte the server writes to the client, so a Send never
// waits on a full socket buffer.
func (r *budgetWSRig) drain() {
	buf := make([]byte, 64<<10)
	go func() {
		for {
			if _, err := r.br.Read(buf); err != nil {
				return
			}
		}
	}()
}

func TestAMessageReadOnAWebSocketCostsOneAllocationOverTCPAndThroughMemory(t *testing.T) {
	if bites.RaceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	for name, rig := range map[string]func(*testing.T, func(*bites.App)) net.Conn{"tcp": wsTCP, "memory": wsMem} {
		t.Run(name, func(t *testing.T) {
			r := budgetWS(t, rig)
			got := r.perMessage()
			t.Logf("allocations per message read, %s: %v (the buffer the message is copied into)", name, got)
			if got != 1 {
				t.Fatalf("allocs/message = %v, want exactly 1 (ADR 0003: the message's own buffer)", got)
			}
		})
	}
}

func TestAnOnMessageThatWaitsOnItsContextCostsNoMoreThanOneThatDoesNotOnABusySocket(t *testing.T) {
	if bites.RaceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	if runtime.GOOS != "linux" {
		t.Skip("the watch for a client that left is epoll's, which is Linux's (internal/engine/wswatch.go)")
	}
	r := budgetWS(t, wsTCP)
	look := func(ctx context.Context) {
		if ctx.Done() == nil || ctx.Err() != nil {
			t.Error("the context has ended, or has no Done channel")
		}
	}
	afterParking := func() float64 {
		return testing.AllocsPerRun(5, func() {
			time.Sleep(300 * time.Millisecond) // the socket parks and gives the watch back
			r.perOne()
		})
	}
	plain := afterParking()
	r.look.Store(&look)
	busy := r.perMessage()
	parked := afterParking()
	t.Logf("allocations per message whose handler waits on its context: %v on a busy socket, %v on one that had parked (%v when the handler ignores its context)", busy, parked, plain)
	if busy != 1 {
		t.Fatalf("allocs/message = %v, want 1: the watch and the Done channel are made once (ADR 0003)", busy)
	}
}

func TestASendOnAWebSocketWrittenInlineAllocatesNothing(t *testing.T) {
	if bites.RaceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	r := budgetWS(t, wsTCP)
	r.drain()
	v := budgetWSOut{Text: "hello"}
	for range 100 {
		r.sock.Send(v)
	}
	got := testing.AllocsPerRun(2000, func() { r.sock.Send(v) })
	t.Logf("allocations per Send over TCP, inline write: %v", got)
	if got != 0 {
		t.Fatalf("allocs/Send = %v, want 0: a frame written inline is built in a pooled buffer that is on the wire before Send returns (ADR 0003)", got)
	}
}

func TestAPublishToManySubscribersBuildsTheFrameOnceAndCostsTheSameForOneAsForAHundred(t *testing.T) {
	if bites.RaceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	if runtime.GOOS != "linux" {
		t.Skip("the constant fan-out cost is the inline write's, which is Linux's (ws_linux.go)")
	}
	measure := func(n int) float64 {
		topic := realtime.NewTopics[budgetWSOut]("t.", realtime.NewLocalBroker(), realtime.TopicsOptions[budgetWSOut]{})
		rigs := make([]*budgetWSRig, n)
		for i := range rigs {
			rigs[i] = budgetWS(t, wsTCP)
			rigs[i].drain()
			topic.Subscribe("1", rigs[i].sock)
		}
		v := budgetWSOut{Text: "hello"}
		for range 20 {
			topic.Publish("1", v)
		}
		// Every socket is idle past the engine's 100 ms and has parked (ADR 0005), with each test
		// server's poller made, before the count: a Publish reaches idle subscribers, and what
		// parking costs once per connection is not a Publish's.
		time.Sleep(300 * time.Millisecond)
		return testing.AllocsPerRun(500, func() { topic.Publish("1", v) })
	}
	one, ten, many, more := measure(1), measure(10), measure(100), measure(300)
	t.Logf("allocations per Publish over TCP: 1 subscriber %v, 10 %v, 100 %v, 300 %v", one, ten, many, more)
	if one != 1 || ten != 1 {
		t.Fatalf("allocs/Publish is %v for 1 subscriber and %v for 10, want exactly 1 (ADR 0047: the frame)", one, ten)
	}
	if many > 5 || more > 5 {
		t.Fatalf("allocs/Publish is %v for 100 subscribers and %v for 300, want at most 5 (the frame, and the closure of each of at most four fan-out workers): the frame is built once and the fan-out costs a constant, not a count per subscriber (ADR 0047)", many, more)
	}
}

func wsQuiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func wsMem(t *testing.T, register func(*bites.App)) net.Conn {
	t.Helper()
	app := bites.New(bites.Options{Clock: clock.NewFake(time.Now()), Logger: wsQuiet()})

	register(app)
	ln := memconn.Listen(bites.ClockForTest(app))
	go app.Serve(context.Background(), ln)
	t.Cleanup(func() { bites.CloseForTest(app) })
	c, err := ln.Dial(memconn.Addr{Name: "203.0.113.9:4000"})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func wsTCP(t *testing.T, register func(*bites.App)) net.Conn {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	app := bites.New(bites.Options{Logger: wsQuiet()})

	register(app)
	go app.Serve(context.Background(), ln)
	t.Cleanup(func() { bites.CloseForTest(app) })
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// ADR 0081: a Topics with a Broker pays for the broker's encoding on top of the frame, and one on
// a LocalBroker pays nothing more than the frame (the test above holds it at exactly 1).
func TestABrokeredPublishCostsTheEncodingTheDeliveryAndTheFrameAndNothingPerSubscriber(t *testing.T) {
	if bites.RaceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	if runtime.GOOS != "linux" {
		t.Skip("the constant fan-out cost is the inline write's, which is Linux's (ws_linux.go)")
	}
	measure := func(n int) float64 {
		topic := realtime.NewTopics[budgetWSOut]("room.", bitetest.NewBroker(), realtime.TopicsOptions[budgetWSOut]{})
		for range n {
			r := budgetWS(t, wsTCP)
			r.drain()
			topic.Subscribe("1", r.sock)
		}
		v := budgetWSOut{Text: "hello"}
		for range 20 {
			topic.Publish("1", v)
		}
		time.Sleep(300 * time.Millisecond)
		return testing.AllocsPerRun(500, func() { topic.Publish("1", v) })
	}
	one, ten := measure(1), measure(10)
	t.Logf("allocations per brokered Publish over TCP: 1 subscriber %v, 10 %v", one, ten)
	if one > 8 || ten != one {
		t.Fatalf("allocs/brokered Publish is %v for 1 subscriber and %v for 10, want at most 8 and the same for both (ADR 0081)", one, ten)
	}
}
