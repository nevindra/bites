package limit_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/limit"
)

// limited serves GET /users/{id} behind register's limiter, on a clock the test moves.
func limited(t *testing.T, register func(app *bites.App), opts ...func(*bites.Options)) (*bitetest.Client, *bitetest.Clock) {
	t.Helper()
	clk := bitetest.NewClock()
	app := bites.New(optionsOf(append([]func(*bites.Options){func(o *bites.Options) { o.Clock = clk }, func(o *bites.Options) { o.Logger = slog.New(slog.NewTextHandler(io.Discard, nil)) }}, opts...)...))

	register(app)
	app.Public().Get("/users/{id}", getUser)
	return bitetest.New(t, app), clk
}

func perMinute(n int) limit.RateOptions {
	return limit.RateOptions{Name: "default", Limit: n, Period: time.Minute}
}

func TestAKeyMayMakeItsBurstAndTheNextRequestIsA429WithRetryAfter(t *testing.T) {
	srv, _ := limited(t, func(app *bites.App) { app.Use(limit.NewRate(perMinute(3))) })
	for i, want := range []string{`"default";r=2;t=20`, `"default";r=1;t=40`, `"default";r=0;t=60`} {
		r := srv.Do(req("GET", "/users/7"))
		if r.Status != 200 || r.Get("ratelimit") != want || r.Get("ratelimit-policy") != `"default";q=3;w=60` {
			t.Fatalf("request %d: %d %v", i, r.Status, r.Header)
		}
	}
	r := srv.Do(req("GET", "/users/7"))
	wantProblem(t, r, 429, `{"title":"Too Many Requests","status":429,"detail":"the rate limit is reached; retry after 20 s"}`)
	if r.Get("retry-after") != "20" || r.Get("ratelimit") != `"default";r=0;t=20` || r.Get("ratelimit-policy") != `"default";q=3;w=60` {
		t.Fatalf("%v", r.Header)
	}
}

func TestABucketEarnsARequestBackEveryPeriodOverLimit(t *testing.T) {
	srv, clk := limited(t, func(app *bites.App) { app.Use(limit.NewRate(perMinute(2))) })
	srv.Do(req("GET", "/users/7"))
	srv.Do(req("GET", "/users/7"))
	if r := srv.Do(req("GET", "/users/7")); r.Status != 429 {
		t.Fatalf("%d", r.Status)
	}
	clk.Advance(29 * time.Second)
	if r := srv.Do(req("GET", "/users/7")); r.Status != 429 || r.Get("retry-after") != "1" {
		t.Fatalf("before the interval: %d %v", r.Status, r.Header)
	}
	clk.Advance(time.Second)
	if r := srv.Do(req("GET", "/users/7")); r.Status != 200 {
		t.Fatalf("after the interval: %d", r.Status)
	}
}

func TestEachClientAddressHasItsOwnBucketAndAnIPv6ClientIsKeyedByItsSlash64(t *testing.T) {
	srv, _ := limited(t, func(app *bites.App) { app.Use(limit.NewRate(perMinute(1))) })
	at := func(remote string) int {
		return srv.Do(bitetest.Request{Method: "GET", Target: "/users/7", Remote: remote}).Status
	}
	if at("198.51.100.1:1") != 200 || at("198.51.100.2:1") != 200 || at("198.51.100.1:2") != 429 {
		t.Fatal("IPv4 clients do not have a bucket each")
	}
	if at("[2001:db8:1:2::1]:1") != 200 || at("[2001:db8:1:2:ffff::9]:1") != 429 || at("[2001:db8:1:3::1]:1") != 200 {
		t.Fatal("IPv6 clients are not keyed by their /64")
	}
}

func TestAClientCannotRotateItsBucketWithAForwardedForHeader(t *testing.T) {
	srv, _ := limited(t, func(app *bites.App) { app.Use(limit.NewRate(perMinute(1))) },
		func(o *bites.Options) {
			o.TrustedProxies = bites.TrustedProxies{Prefixes: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}}
		})
	direct := func(xff string) int {
		return srv.Do(bitetest.Request{Method: "GET", Target: "/users/7", Header: map[string][]string{"X-Forwarded-For": {xff}}}).Status
	}
	if direct("1.1.1.1") != 200 || direct("2.2.2.2") != 429 {
		t.Fatal("a direct client chose its bucket with a header")
	}
	viaBalancer := func(xff string) int {
		return srv.Do(bitetest.Request{Method: "GET", Target: "/users/7", Remote: "10.0.0.5:1", Header: map[string][]string{"X-Forwarded-For": {xff}}}).Status
	}
	if viaBalancer("1.1.1.1, 198.51.100.7") != 200 || viaBalancer("2.2.2.2, 198.51.100.7") != 429 || viaBalancer("198.51.100.8") != 200 {
		t.Fatal("behind the balancer the bucket is not the rightmost untrusted address")
	}
}

func TestAKeyFunctionChoosesTheBucket(t *testing.T) {
	srv, _ := limited(t, func(app *bites.App) {
		o := perMinute(1)
		o.Key = func(req bites.Request) string { return req.Header("X-Tenant") }
		app.Use(limit.NewRate(o))
	})
	tenant := func(name string) int {
		return srv.Do(bitetest.Request{Method: "GET", Target: "/users/7", Header: map[string][]string{"X-Tenant": {name}}}).Status
	}
	if tenant("a") != 200 || tenant("b") != 200 || tenant("a") != 429 {
		t.Fatal("the key function did not choose the bucket")
	}
	if srv.Do(req("GET", "/users/7")).Status != 200 || srv.Do(req("GET", "/users/7")).Status != 429 {
		t.Fatal("requests with an empty key do not share one bucket")
	}
}

type Account struct{ ID string }

func TestALimitPerUserIsAllowCalledByTheProviderThatKnowsTheUser(t *testing.T) {
	perUser := limit.NewRate(perMinute(1))
	srv, _ := limited(t, func(app *bites.App) {
		app.Provide(func(ctx context.Context, req bites.Request) (Account, error) {
			id := req.Header("X-User")
			if id == "" {
				return Account{}, bites.Unauthorized("who are you")
			}
			return Account{ID: id}, perUser.Allow(ctx, id)
		})
		app.Public().Get("/account", func(_ context.Context, in struct{ A Account }) (Account, error) { return in.A, nil })
	})
	as := func(user string) *bitetest.Response {
		return srv.Do(bitetest.Request{Method: "GET", Target: "/account", Header: map[string][]string{"X-User": {user}}})
	}
	if r := as("ada"); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	if r := as("bob"); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	r := as("ada")
	if r.Status != 429 || r.Get("retry-after") != "60" || r.Get("ratelimit-policy") != `"default";q=1;w=60` {
		t.Fatalf("%d %v %s", r.Status, r.Header, r.Text())
	}
}

type signIn struct{ Email string }

func TestAHandlerLimitsByAKeyFromTheBodyWithAllowOnTheAppsClock(t *testing.T) {
	perEmail := limit.NewRate(perMinute(1))
	srv, clk := limited(t, func(app *bites.App) {
		app.Public().Post("/sign-in", func(ctx context.Context, in struct{ Body signIn }) (bites.NoContent, error) {
			return bites.NoContent{}, perEmail.Allow(ctx, in.Body.Email)
		})
	})
	as := func(email string) *bitetest.Response {
		return srv.Do(bitetest.Request{Method: "POST", Target: "/sign-in", Header: map[string][]string{"Content-Type": {"application/json"}}, Body: []byte(`{"email":"` + email + `"}`)})
	}
	if r := as("ada@example.com"); r.Status != 204 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	if r := as("bob@example.com"); r.Status != 204 {
		t.Fatalf("another email shares the first one's bucket: %d %s", r.Status, r.Text())
	}
	if r := as("ada@example.com"); r.Status != 429 || r.Get("retry-after") != "60" {
		t.Fatalf("the second sign-in of one email in a minute: %d %v %s", r.Status, r.Header, r.Text())
	}
	clk.Advance(time.Minute)
	if r := as("ada@example.com"); r.Status != 204 {
		t.Fatalf("a minute later on the app's clock the bucket has refilled, but: %d %s", r.Status, r.Text())
	}
}

type fakeStore struct {
	mu   sync.Mutex
	keys []string
	err  error
}

func (f *fakeStore) Take(_ context.Context, t limit.Take) (limit.Decision, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.keys = append(f.keys, t.Limiter+"|"+t.Key)
	if f.err != nil {
		return limit.Decision{}, f.err
	}
	return limit.Decision{Allowed: true, Remaining: t.Burst - 1, Reset: t.Interval}, nil
}

func (f *fakeStore) Reset(_ context.Context, limiter, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.keys = append(f.keys, "reset "+limiter+"|"+key)
	return f.err
}

func TestASharedStoreIsGivenTheLimitersNameAndTheKeyAndItsErrorIsA500(t *testing.T) {
	st := &fakeStore{}
	srv, _ := limited(t, func(app *bites.App) {
		o := perMinute(10)
		o.Store, o.OnStoreError = st, limit.FailClosed
		app.Use(limit.NewRate(o))
	})
	srv.Do(req("GET", "/users/7"))
	srv.Do(bitetest.Request{Method: "GET", Target: "/users/7", Remote: "[2001:db8:1:2::5]:1"})
	if len(st.keys) != 2 || st.keys[0] != "default|\x01addr:203.0.113.9" || st.keys[1] != "default|\x01addr:2001:db8:1:2::/64" {
		t.Fatalf("keys %q", st.keys)
	}
	st.err = errors.New("redis: connection refused")
	wantProblem(t, srv.Do(req("GET", "/users/7")), 500, `{"title":"Internal Server Error","status":500}`)
}

func TestARateThatFailsOpenLetsTheRequestThroughWithNoRateLimitHeadersAndLogsAWarn(t *testing.T) {
	st := &fakeStore{err: errors.New("redis: connection refused")}
	var logs strings.Builder
	srv, _ := limited(t, func(app *bites.App) {
		o := perMinute(10)
		o.Store, o.OnStoreError = st, limit.FailOpen
		app.Use(limit.NewRate(o))
	}, func(o *bites.Options) { o.Logger = slog.New(slog.NewTextHandler(&logs, nil)) })
	r := srv.Do(req("GET", "/users/7"))
	if r.Status != 200 || r.Get("ratelimit") != "" {
		t.Fatalf("with the store down and FailOpen: %d, RateLimit %q, want 200 and none", r.Status, r.Get("ratelimit"))
	}
	if l := logs.String(); !strings.Contains(l, "level=WARN") || !strings.Contains(l, "limiter=default") || !strings.Contains(l, "connection refused") {
		t.Fatalf("the failure was not logged at Warn naming the limiter and the error: %s", l)
	}
}

func TestTheMemoryStoreKeepsTheContractOfEveryStore(t *testing.T) {
	bitetest.TestRateLimitStore(t, func(*testing.T) limit.Store { return limit.MemoryStore() })
}

func TestOneRateGivenToTheAppAGroupAndARouteIsOneSharedLimitAndNotTwoOfOneName(t *testing.T) {
	shared := limit.NewRate(perMinute(2))
	wrapped := bites.Wrap(shared, func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
		return shared.Serve(ctx, req, next)
	})
	srv, _ := limited(t, func(app *bites.App) {
		g := app.Public().Group("/g")
		g.Use(shared)
		g.Get("/a/{id}", getUser)
		app.Public().Get("/b/{id}", getUser, bites.Use(wrapped))
	})
	if a, b := srv.Do(req("GET", "/g/a/1")).Status, srv.Do(req("GET", "/b/1")).Status; a != 200 || b != 200 {
		t.Fatalf("%d %d", a, b)
	}
	if r := srv.Do(req("GET", "/g/a/1")); r.Status != 429 {
		t.Fatalf("the third request across the two scopes of one limit was %d, want 429", r.Status)
	}
}

func TestARateUsedOnlyThroughAllowIsNotSeenByRegistrationSoItsNameIsNotChecked(t *testing.T) {
	// Allow runs inside a Provider or a handler, which Registration does not run: a Rate that is
	// never given with Use cannot be compared with the ones that are (ADR 0055).
	quiet := limit.NewRate(perMinute(1))
	limited(t, func(app *bites.App) {
		app.Use(limit.NewRate(perMinute(5)))
		app.Public().Post("/sign-in", func(ctx context.Context, in struct{ Body signIn }) (bites.NoContent, error) {
			return bites.NoContent{}, quiet.Allow(ctx, in.Body.Email)
		})
	})
}

func TestAKeyGivenToAllowIsNeverTheKeyOfAClientsAddressInASharedStore(t *testing.T) {
	st := &fakeStore{}
	o := perMinute(10)
	o.Store, o.OnStoreError = st, limit.FailClosed
	rate := limit.NewRate(o)
	srv, _ := limited(t, func(app *bites.App) { app.Use(rate) })
	srv.Do(req("GET", "/users/7"))
	ctx := context.Background()
	for _, key := range []string{"203.0.113.9", "\x01addr:203.0.113.9"} {
		if err := rate.Allow(ctx, key); err != nil {
			t.Fatal(err)
		}
		if err := rate.Reset(ctx, key); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{
		"default|\x01addr:203.0.113.9",
		"default|203.0.113.9", "reset default|203.0.113.9",
		"default|\x01\x01addr:203.0.113.9", "reset default|\x01\x01addr:203.0.113.9",
	}
	if !slices.Equal(st.keys, want) {
		t.Fatalf("keys %q\nwant %q", st.keys, want)
	}
}

// waitStore refuses every take with one RetryAfter.
type waitStore struct {
	fakeStore
	retry time.Duration
}

func (s *waitStore) Take(context.Context, limit.Take) (limit.Decision, error) {
	return limit.Decision{RetryAfter: s.retry, Reset: s.retry}, nil
}

func TestARefusalSaysAtLeastOneSecondAndTheLongestWaitDoesNotWrapAround(t *testing.T) {
	for retry, want := range map[time.Duration]string{
		0:                                   "1",
		-time.Hour:                          "1",
		time.Second + 1:                     "2",
		math.MaxInt64:                       "9223372037",
		math.MaxInt64 - time.Second + 1 + 1: "9223372036",
	} {
		o := perMinute(10)
		o.Store, o.OnStoreError = &waitStore{retry: retry}, limit.FailClosed
		srv, _ := limited(t, func(app *bites.App) { app.Use(limit.NewRate(o)) })
		if r := srv.Do(req("GET", "/users/7")); r.Status != 429 || r.Get("retry-after") != want {
			t.Errorf("a RetryAfter of %v: %d with Retry-After %q, want 429 with %s", retry, r.Status, r.Get("retry-after"), want)
		}
	}
}

func TestOnLimitReturnsCustomErrorWithoutRateLimitHeadersAndOmits429FromOpenAPI(t *testing.T) {
	t.Parallel()
	var seenPath atomic.Value
	var handlerHits atomic.Int32
	clk := bitetest.NewClock()
	app := bites.New(bites.Options{Clock: clk, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	app.Public().OpenAPI("/openapi.json", bites.Info{Title: "tokens", Version: "1"})

	tokenLimit := limit.NewRate(limit.RateOptions{
		Name:   "tokens",
		Limit:  2,
		Period: time.Minute,
		OnLimit: func(r bites.Request) error {
			seenPath.Store(r.Path())
			return bites.NotFound("not found")
		},
	})
	defaultLimit := limit.NewRate(limit.RateOptions{
		Name:   "default-api",
		Limit:  2,
		Period: time.Minute,
	})

	app.Public().Get("/tokens/{tok}", func(_ context.Context, in struct {
		Tok string `path:"tok"`
	}) (bites.Text, error) {
		handlerHits.Add(1)
		return bites.Text{Body: in.Tok}, nil
	}, bites.Use(tokenLimit), bites.ErrorStatuses(404))

	app.Public().Get("/items", func(_ context.Context, _ struct{}) (bites.Text, error) {
		return bites.Text{Body: "ok"}, nil
	}, bites.Use(defaultLimit))

	srv := bitetest.New(t, app)
	srv.Get("/tokens/abc").Expect(200)
	srv.Get("/tokens/def").Expect(200)
	if handlerHits.Load() != 2 {
		t.Fatalf("handlerHits = %d, want 2", handlerHits.Load())
	}

	r := srv.Get("/tokens/secret")
	wantProblem(t, r, 404, `{"title":"Not Found","status":404,"detail":"not found"}`)
	if r.Get("retry-after") != "" || r.Get("ratelimit") != "" || r.Get("ratelimit-policy") != "" {
		t.Fatalf("anti-oracle 404 leaked rate-limit headers: %v", r.Header)
	}
	if got, _ := seenPath.Load().(string); got != "/tokens/secret" {
		t.Fatalf("OnLimit received path %q, want /tokens/secret", got)
	}
	if handlerHits.Load() != 2 {
		t.Fatalf("over-limit request reached handler: hits=%d", handlerHits.Load())
	}

	// OpenAPI omits 429 on routes behind a limiter with OnLimit, and keeps 429 on the default limiter.
	var doc map[string]any
	if err := json.Unmarshal(srv.Get("/openapi.json").Expect(200).Body, &doc); err != nil {
		t.Fatal(err)
	}
	paths := doc["paths"].(map[string]any)
	tokenResps := paths["/tokens/{tok}"].(map[string]any)["get"].(map[string]any)["responses"].(map[string]any)
	if _, has429 := tokenResps["429"]; has429 {
		t.Fatalf("/tokens/{tok} should not declare 429 when OnLimit is set: %#v", tokenResps)
	}
	if _, has404 := tokenResps["404"]; !has404 {
		t.Fatalf("/tokens/{tok} missing declared 404: %#v", tokenResps)
	}
	itemResps := paths["/items"].(map[string]any)["get"].(map[string]any)["responses"].(map[string]any)
	if _, has429 := itemResps["429"]; !has429 {
		t.Fatalf("/items should declare 429 when OnLimit is nil: %#v", itemResps)
	}
}

func TestOnLimitReturningNilFallsBackToDefault429AndNeverAllowsOverLimitRequest(t *testing.T) {
	t.Parallel()
	var handlerHits atomic.Int32
	clk := bitetest.NewClock()
	app := bites.New(bites.Options{Clock: clk, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

	rl := limit.NewRate(limit.RateOptions{
		Name:   "fallback",
		Limit:  1,
		Period: time.Minute,
		OnLimit: func(r bites.Request) error {
			if r.Header("X-Hide") == "1" {
				return bites.NotFound("not found")
			}
			return nil
		},
	})
	app.Public().Get("/check", func(_ context.Context, _ struct{}) (bites.Text, error) {
		handlerHits.Add(1)
		return bites.Text{Body: "ok"}, nil
	}, bites.Use(rl))

	srv := bitetest.New(t, app)
	srv.Get("/check").Expect(200)

	// Returning nil falls back to standard 429 with Retry-After and RateLimit headers.
	r := srv.Get("/check")
	wantProblem(t, r, 429, `{"title":"Too Many Requests","status":429,"detail":"the rate limit is reached; retry after 60 s"}`)
	if r.Get("retry-after") != "60" || r.Get("ratelimit") != `"fallback";r=0;t=60` || r.Get("ratelimit-policy") != `"fallback";q=1;w=60` {
		t.Fatalf("fallback 429 headers = %v", r.Header)
	}

	// Returning non-nil on the same limiter uses the custom error.
	r2 := srv.WithHeader("X-Hide", "1").Get("/check")
	wantProblem(t, r2, 404, `{"title":"Not Found","status":404,"detail":"not found"}`)
	if r2.Get("retry-after") != "" {
		t.Fatalf("custom 404 carried Retry-After: %v", r2.Header)
	}

	if handlerHits.Load() != 1 {
		t.Fatalf("over-limit requests reached handler: hits=%d", handlerHits.Load())
	}
}

func TestOnLimitIsSafeUnderConcurrentRequests(t *testing.T) {
	t.Parallel()
	var onLimitCalls atomic.Int32
	clk := bitetest.NewClock()
	app := bites.New(bites.Options{Clock: clk, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	rl := limit.NewRate(limit.RateOptions{
		Name:   "conc",
		Limit:  2,
		Period: time.Minute,
		OnLimit: func(bites.Request) error {
			onLimitCalls.Add(1)
			return bites.NotFound("not found")
		},
	})
	app.Public().Get("/ping", func(_ context.Context, _ struct{}) (bites.Text, error) {
		return bites.Text{Body: "pong"}, nil
	}, bites.Use(rl))

	srv := bitetest.New(t, app)
	var wg sync.WaitGroup
	var ok200, nf404 atomic.Int32
	for range 12 {
		wg.Go(func() {
			r := srv.Fresh().Get("/ping")
			switch r.Status {
			case 200:
				ok200.Add(1)
			case 404:
				nf404.Add(1)
			default:
				t.Errorf("unexpected status %d: %s", r.Status, r.Text())
			}
		})
	}
	wg.Wait()
	if ok200.Load() != 2 || nf404.Load() != 10 || onLimitCalls.Load() != 10 {
		t.Fatalf("200=%d 404=%d onLimit=%d, want 2/10/10", ok200.Load(), nf404.Load(), onLimitCalls.Load())
	}
}
