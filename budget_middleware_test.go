package bites_test

import (
	"context"
	"io"
	"log/slog"
	"strconv"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/middleware"
	"github.com/nevindra/bites/observe"
)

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
