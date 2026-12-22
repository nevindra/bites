package middleware_test

import (
	"context"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/idempotency"
	"github.com/nevindra/bites/limit"
	"github.com/nevindra/bites/middleware"
)

func corsApp(o middleware.CORSOptions) func(*bites.App) {
	return func(app *bites.App) {
		app.Use(middleware.CORS(o))
		app.Public().Get("/users/{id}", getUser)
	}
}

func from(origin, method, target string, h ...string) bitetest.Request {
	r := bitetest.Request{Method: method, Target: target, Header: map[string][]string{"Origin": {origin}}}
	for i := 0; i+1 < len(h); i += 2 {
		r.Header[h[i]] = append(r.Header[h[i]], h[i+1])
	}
	return r
}

func hasVary(r *bitetest.Response, want string) bool {
	for _, v := range r.Header["vary"] {
		if v == want {
			return true
		}
	}
	return false
}

var appOrigin = middleware.CORSOptions{Origins: []string{"https://app.example.com", "http://localhost:5173"}}

func TestACORSSimpleRequestFromAListedOriginGetsItsOriginBackAndVaryOrigin(t *testing.T) {
	srv := start(t, corsApp(appOrigin))
	r := srv.Do(from("http://localhost:5173", "GET", "/users/7"))
	if r.Status != 200 || r.Get("access-control-allow-origin") != "http://localhost:5173" || !hasVary(r, "Origin") {
		t.Fatalf("%d %v", r.Status, r.Header)
	}
	if r.Get("access-control-allow-credentials") != "" || r.Get("access-control-expose-headers") != "" {
		t.Fatalf("headers that were not configured: %v", r.Header)
	}
}

func TestACORSRequestFromAnUnlistedOriginIsServedWithoutTheHeadersAndWithVaryOrigin(t *testing.T) {
	srv := start(t, corsApp(appOrigin))
	r := srv.Do(from("https://evil.example", "GET", "/users/7"))
	if r.Status != 200 || r.Get("access-control-allow-origin") != "" || !hasVary(r, "Origin") {
		t.Fatalf("%d %v", r.Status, r.Header)
	}
}

func TestACORSRequestWithNoOriginIsUntouchedExceptForVaryOrigin(t *testing.T) {
	srv := start(t, corsApp(appOrigin))
	r := srv.Do(req("GET", "/users/7"))
	if r.Status != 200 || r.Get("access-control-allow-origin") != "" || !hasVary(r, "Origin") {
		t.Fatalf("%d %v", r.Status, r.Header)
	}
}

func TestACORSOriginIsMatchedExactlyNotByPrefixOrSuffix(t *testing.T) {
	srv := start(t, corsApp(appOrigin))
	for _, o := range []string{"https://app.example.com.evil.example", "https://evil-app.example.com", "http://app.example.com", "https://app.example.com:8443", "null"} {
		if r := srv.Do(from(o, "GET", "/users/7")); r.Get("access-control-allow-origin") != "" {
			t.Errorf("%s was allowed: %v", o, r.Header)
		}
	}
}

func TestACORSPreflightIsAnsweredByTheMiddlewareAndNeverReachesTheRoute(t *testing.T) {
	srv := start(t, corsApp(middleware.CORSOptions{
		Origins: []string{"https://app.example.com"}, Methods: []string{"GET", "PUT"}, Headers: []string{"Content-Type", "Authorization"},
		Credentials: true, MaxAge: 10 * time.Minute,
	}))
	// PUT /users/7 has no route: the preflight is answered before the router would say 405.
	r := srv.Do(from("https://app.example.com", "OPTIONS", "/users/7",
		"Access-Control-Request-Method", "PUT", "Access-Control-Request-Headers", "content-type, Authorization"))
	if r.Status != 204 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	want := map[string]string{
		"access-control-allow-origin":      "https://app.example.com",
		"access-control-allow-credentials": "true",
		"access-control-allow-methods":     "GET, PUT",
		"access-control-allow-headers":     "Content-Type, Authorization",
		"access-control-max-age":           "600",
	}
	for k, v := range want {
		if got := r.Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	if !hasVary(r, "Origin, Access-Control-Request-Method, Access-Control-Request-Headers") {
		t.Errorf("vary: %v", r.Header["vary"])
	}
}

func TestACORSPreflightThatIsNotAllowedIsA204WithNoAllowHeaders(t *testing.T) {
	srv := start(t, corsApp(middleware.CORSOptions{Origins: []string{"https://app.example.com"}, Headers: []string{"Content-Type"}}))
	for name, r := range map[string]bitetest.Request{
		"an unlisted origin":    from("https://evil.example", "OPTIONS", "/users/7", "Access-Control-Request-Method", "GET"),
		"a method not allowed":  from("https://app.example.com", "OPTIONS", "/users/7", "Access-Control-Request-Method", "DELETE"),
		"a header not allowed":  from("https://app.example.com", "OPTIONS", "/users/7", "Access-Control-Request-Method", "GET", "Access-Control-Request-Headers", "content-type, x-secret"),
		"a header not safelist": from("https://app.example.com", "OPTIONS", "/users/7", "Access-Control-Request-Method", "GET", "Access-Control-Request-Headers", "authorization"),
	} {
		got := srv.Do(r)
		if got.Status != 204 || got.Get("access-control-allow-origin") != "" || got.Get("access-control-allow-methods") != "" || !hasVary(got, "Origin, Access-Control-Request-Method, Access-Control-Request-Headers") {
			t.Errorf("%s: %d %v", name, got.Status, got.Header)
		}
	}
}

func TestAnOPTIONSRequestWithNoRequestMethodIsNotAPreflightAndGoesToTheRouter(t *testing.T) {
	srv := start(t, corsApp(appOrigin))
	r := srv.Do(from("https://app.example.com", "OPTIONS", "/users/7"))
	wantProblem(t, r, 405, `{"title":"Method Not Allowed","status":405}`)
	if r.Get("access-control-allow-origin") != "https://app.example.com" {
		t.Fatalf("%v", r.Header)
	}
}

func TestCORSHeadersAreOnEveryErrorAnswerSoABrowserCanReadIt(t *testing.T) {
	srv := start(t, corsApp(appOrigin))
	o := "https://app.example.com"
	for target, status := range map[string]int{"/nope": 404, "/users/abc": 400} {
		r := srv.Do(from(o, "GET", target))
		if r.Status != status || r.Get("content-type") != "application/problem+json" || r.Get("access-control-allow-origin") != o || !hasVary(r, "Origin") {
			t.Errorf("GET %s: %d %v", target, r.Status, r.Header)
		}
	}
	r := srv.Do(from(o, "POST", "/users/7"))
	if r.Status != 405 || r.Get("allow") == "" || r.Get("access-control-allow-origin") != o {
		t.Errorf("405: %d %v", r.Status, r.Header)
	}
}

func TestACORSWithCredentialsSaysSoAndExposesTheConfiguredHeaders(t *testing.T) {
	srv := start(t, corsApp(middleware.CORSOptions{Origins: []string{"https://app.example.com"}, Credentials: true, ExposeHeaders: []string{"X-Request-ID", "ETag"}}))
	r := srv.Do(from("https://app.example.com", "GET", "/users/7"))
	if r.Get("access-control-allow-credentials") != "true" || r.Get("access-control-expose-headers") != "X-Request-ID, ETag" {
		t.Fatalf("%v", r.Header)
	}
}

func TestACORSForAnyOriginAnswersAStarWithoutVary(t *testing.T) {
	srv := start(t, corsApp(middleware.CORSOptions{Origins: []string{"*"}, Headers: []string{"*"}}))
	r := srv.Do(from("https://anywhere.example", "GET", "/users/7"))
	if r.Get("access-control-allow-origin") != "*" || len(r.Header["vary"]) != 0 {
		t.Fatalf("%v", r.Header)
	}
	p := srv.Do(from("https://anywhere.example", "OPTIONS", "/users/7", "Access-Control-Request-Method", "GET", "Access-Control-Request-Headers", "x-anything, x-else"))
	if p.Status != 204 || p.Get("access-control-allow-origin") != "*" || p.Get("access-control-allow-headers") != "*, Authorization" {
		t.Fatalf("%d %v", p.Status, p.Header)
	}
}

func TestACORSMethodsDefaultToGetHeadAndPost(t *testing.T) {
	srv := start(t, corsApp(appOrigin))
	r := srv.Do(from("https://app.example.com", "OPTIONS", "/users/7", "Access-Control-Request-Method", "POST"))
	if r.Get("access-control-allow-methods") != "GET, HEAD, POST" || strings.Contains(r.Get("access-control-allow-headers"), "x") {
		t.Fatalf("%v", r.Header)
	}
	if r.Get("access-control-max-age") != "" {
		t.Fatalf("a max age nobody configured: %v", r.Header)
	}
}

func allowed(t *testing.T, srv *bitetest.Client, origin string) bool {
	t.Helper()
	r := srv.Do(from(origin, "GET", "/users/7"))
	if r.Status != 200 || !hasVary(r, "Origin") {
		t.Fatalf("%s: %d %v", origin, r.Status, r.Header)
	}
	got := r.Get("access-control-allow-origin")
	if got != "" && got != origin {
		t.Fatalf("%s: allowed as %q, want the origin echoed", origin, got)
	}
	return got != ""
}

func TestAWildcardOriginAllowsEverySubdomainButNeverTheApexOrALookalike(t *testing.T) {
	srv := start(t, corsApp(middleware.CORSOptions{Origins: []string{"https://*.example.com", "https://*.shop.io:8443"}}))
	for _, o := range []string{"https://a.example.com", "https://a.b.example.com", "https://tenant-1.example.com", "https://a_b.example.com", "https://x.shop.io:8443"} {
		if !allowed(t, srv, o) {
			t.Errorf("%s was refused", o)
		}
	}
	for _, o := range []string{
		"https://example.com",               // the apex is listed on its own
		"https://evilexample.com",           // a suffix check without the dot
		"https://example.com.evil.com",      // the name only as a prefix
		"https://a.example.com.",            // a trailing dot
		"https://a..example.com",            // an empty label
		"https://.example.com",              // an empty leftmost label
		"https://a.example.com/",            // a path
		"https://a.example.com/x",           // a path
		"https://evil.com/.example.com",     // the suffix hidden in a path
		"https://evil.com#.example.com",     // the suffix hidden in a fragment
		"https://evil.com?.example.com",     // the suffix hidden in a query
		"https://user@a.example.com",        // userinfo
		"https://evil.com@a.example.com",    // userinfo
		"https://a.example.com@evil.com",    // userinfo
		"https://evil.com:80@a.example.com", // userinfo with a port
		"https://a b.example.com",           // a space
		"https://A.example.com",             // upper case is not what a browser sends
		"https://a.EXAMPLE.com",             // upper case
		"HTTPS://a.example.com",             // upper case scheme
		"null",                              // a sandboxed page
		"http://a.example.com",              // another scheme
		"https://a.example.com:8443",        // another port
		"https://a.example.com:443",         // another port
		"https://a.shop.io",                 // the port is part of the entry
		"https://x.shop.io:8444",            // another port
		"https://x.shop.io:8443.evil.com",   // the port as a label
		"ftp://a.example.com",               // another scheme
		"//a.example.com",                   // no scheme
		"a.example.com",                     // no scheme
		"https://a.example.com:",            // an empty port
		"https://é.example.com",             // not ASCII
	} {
		if allowed(t, srv, o) {
			t.Errorf("%q was allowed", o)
		}
	}
}

func TestAWildcardOriginIsMatchedOnTheSchemeItIsWrittenWith(t *testing.T) {
	srv := start(t, corsApp(middleware.CORSOptions{Origins: []string{"http://*.example.com"}}))
	if !allowed(t, srv, "http://a.example.com") || allowed(t, srv, "https://a.example.com") {
		t.Fatal("the scheme was not matched exactly")
	}
}

func TestAWildcardOriginAnswersAPreflightAndASimpleRequestAndSaysVaryOrigin(t *testing.T) {
	srv := start(t, corsApp(middleware.CORSOptions{Origins: []string{"https://*.example.com"}, Headers: []string{"Content-Type"}, Credentials: true, ExposeHeaders: []string{"ETag"}}))
	o := "https://acme.example.com"
	r := srv.Do(from(o, "GET", "/users/7"))
	if r.Get("access-control-allow-origin") != o || r.Get("access-control-allow-credentials") != "true" || r.Get("access-control-expose-headers") != "ETag" || !hasVary(r, "Origin") {
		t.Fatalf("simple: %v", r.Header)
	}
	p := srv.Do(from(o, "OPTIONS", "/users/7", "Access-Control-Request-Method", "GET", "Access-Control-Request-Headers", "content-type"))
	if p.Status != 204 || p.Get("access-control-allow-origin") != o || p.Get("access-control-allow-credentials") != "true" || p.Get("access-control-allow-headers") != "Content-Type" ||
		!hasVary(p, "Origin, Access-Control-Request-Method, Access-Control-Request-Headers") {
		t.Fatalf("preflight: %d %v", p.Status, p.Header)
	}
	bad := srv.Do(from("https://example.com", "OPTIONS", "/users/7", "Access-Control-Request-Method", "GET"))
	if bad.Status != 204 || bad.Get("access-control-allow-origin") != "" || !hasVary(bad, "Origin, Access-Control-Request-Method, Access-Control-Request-Headers") {
		t.Fatalf("apex preflight: %d %v", bad.Status, bad.Header)
	}
	if none := srv.Do(req("GET", "/users/7")); !hasVary(none, "Origin") || none.Get("access-control-allow-origin") != "" {
		t.Fatalf("no origin: %v", none.Header)
	}
}

func TestAWildcardOriginAndAListedOriginWorkTogether(t *testing.T) {
	srv := start(t, corsApp(middleware.CORSOptions{Origins: []string{"https://example.com", "https://*.example.com"}}))
	if !allowed(t, srv, "https://example.com") || !allowed(t, srv, "https://www.example.com") || allowed(t, srv, "https://example.org") {
		t.Fatal("apex and subdomains were not both allowed")
	}
}

func TestAllowOriginIsAskedOnlyForAnOriginNoEntryMatchedAndNeverForNullOrAMalformedOne(t *testing.T) {
	var asked []string
	var mu sync.Mutex
	srv := start(t, corsApp(middleware.CORSOptions{
		Origins: []string{"https://app.example.com", "https://*.example.org"},
		AllowOrigin: func(o string) bool {
			mu.Lock()
			asked = append(asked, o)
			mu.Unlock()
			return o == "https://tenant.example.net"
		},
	}))
	for _, o := range []string{"https://app.example.com", "https://a.example.org", "null", "https://A.example.net", "https://tenant.example.net/x", "https://u@tenant.example.net", "tenant.example.net"} {
		allowed(t, srv, o)
	}
	if len(asked) != 0 {
		t.Fatalf("asked about %q", asked)
	}
	if !allowed(t, srv, "https://tenant.example.net") || allowed(t, srv, "https://other.example.net") {
		t.Fatal("AllowOrigin's answer was not followed")
	}
	if len(asked) != 2 || asked[0] != "https://tenant.example.net" || asked[1] != "https://other.example.net" {
		t.Fatalf("asked %q", asked)
	}
}

func TestAnOriginAllowedByAllowOriginIsEchoedWithCredentialsAndOnAPreflight(t *testing.T) {
	srv := start(t, corsApp(middleware.CORSOptions{
		AllowOrigin: func(o string) bool { return o == "https://shop.customer.io" },
		Credentials: true, Headers: []string{"Authorization"},
	}))
	o := "https://shop.customer.io"
	r := srv.Do(from(o, "GET", "/users/7"))
	if r.Get("access-control-allow-origin") != o || r.Get("access-control-allow-credentials") != "true" || !hasVary(r, "Origin") {
		t.Fatalf("simple: %v", r.Header)
	}
	p := srv.Do(from(o, "OPTIONS", "/users/7", "Access-Control-Request-Method", "GET", "Access-Control-Request-Headers", "authorization"))
	if p.Status != 204 || p.Get("access-control-allow-origin") != o || p.Get("access-control-allow-credentials") != "true" || !hasVary(p, "Origin, Access-Control-Request-Method, Access-Control-Request-Headers") {
		t.Fatalf("preflight: %d %v", p.Status, p.Header)
	}
	n := srv.Do(from("https://shop.other.io", "GET", "/users/7"))
	if n.Get("access-control-allow-origin") != "" || n.Get("access-control-allow-credentials") != "" || !hasVary(n, "Origin") {
		t.Fatalf("refused: %v", n.Header)
	}
	if none := srv.Do(req("GET", "/users/7")); !hasVary(none, "Origin") {
		t.Fatalf("no origin: %v", none.Header)
	}
}

func TestAWildcardOriginWithCredentialsEchoesTheExactOriginNeverAStar(t *testing.T) {
	srv := start(t, corsApp(middleware.CORSOptions{Origins: []string{"https://*.example.com"}, Credentials: true}))
	r := srv.Do(from("https://a.example.com", "GET", "/users/7"))
	if r.Get("access-control-allow-origin") != "https://a.example.com" || r.Get("access-control-allow-credentials") != "true" {
		t.Fatalf("%v", r.Header)
	}
}

func TestCORSWithPathsCoversOnlyThoseAndTheRestOfTheAppIsUntouched(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Use(middleware.CORS(middleware.CORSOptions{Origins: []string{"https://app.example.com"}, Methods: []string{"GET", "PUT"}, Paths: []string{"/api"}}))
		app.Public().Get("/api/users/{id}", getUser)
		app.Public().Get("/api", getUserRoot)
		app.Public().Get("/apis", getUserRoot)
		app.Public().Get("/page", getUserRoot)
	})
	pre := func(target string) *bitetest.Response {
		return srv.Do(from("https://app.example.com", "OPTIONS", target, "Access-Control-Request-Method", "PUT"))
	}
	if r := pre("/api/users/7"); r.Status != 204 || r.Get("access-control-allow-methods") != "GET, PUT" {
		t.Fatalf("a preflight under /api: %d %v", r.Status, r.Header)
	}
	if r := srv.Do(from("https://app.example.com", "GET", "/api")); r.Get("access-control-allow-origin") != "https://app.example.com" {
		t.Fatalf("/api itself: %v", r.Header)
	}
	for _, p := range []string{"/apis", "/page"} {
		if r := pre(p); r.Status != 405 || r.Get("access-control-allow-origin") != "" {
			t.Errorf("a preflight to %s reaches the router: %d %v", p, r.Status, r.Header)
		}
		if r := srv.Do(from("https://app.example.com", "GET", p)); r.Status != 200 || r.Get("access-control-allow-origin") != "" || hasVary(r, "Origin") {
			t.Errorf("GET %s has no CORS header: %d %v", p, r.Status, r.Header)
		}
	}
}

func getUserRoot(context.Context, struct{}) (string, error) { return "ok", nil }

// corsHeaders is the CORS headers and Vary of an answer, for comparing two answers.
func corsHeaders(r *bitetest.Response) map[string][]string {
	out := map[string][]string{}
	for k, v := range r.Header {
		if k == "vary" || strings.HasPrefix(k, "access-control-") {
			out[k] = v
		}
	}
	return out
}

func boom(context.Context, Empty) (Empty, error) { panic("boom") }

func TestThe500AfterAPanicCarriesTheCORSHeadersSoABrowserShowsThe500AndTheObserverSeesThePanicAsBefore(t *testing.T) {
	var mu sync.Mutex
	var log []string
	rec := newRecorder("r", &mu, &log)
	srv, _, _ := observed(t, rec, func(app *bites.App) {
		app.Use(middleware.CORS(appOrigin))
		app.Public().Get("/boom", boom)
	})
	r := srv.Do(from("http://localhost:5173", "GET", "/boom"))
	wantProblem(t, r, 500, `{"title":"Internal Server Error","status":500}`)
	if r.Get("access-control-allow-origin") != "http://localhost:5173" || !hasVary(r, "Origin") || r.Get("access-control-allow-credentials") != "" {
		t.Fatalf("the 500 after a panic: %v", r.Header)
	}
	o := rec.outcome(t)
	if !o.Panicked || o.Panic != "boom" || o.Status != 500 || !strings.Contains(string(o.Stack), "middleware_test.boom") {
		t.Fatalf("outcome: panicked %v, panic %v, status %d, stack %.200s", o.Panicked, o.Panic, o.Status, o.Stack)
	}
}

func TestThe500AfterAPanicCarriesTheSameCORSHeadersAsAnAnswerWithCredentialsAndExposedHeaders(t *testing.T) {
	for _, o := range []middleware.CORSOptions{
		{Origins: []string{"https://app.example.com"}, Credentials: true, ExposeHeaders: []string{"X-Request-ID", "ETag"}},
		{Origins: []string{"https://*.example.com"}, Credentials: true},
		{AllowOrigin: func(o string) bool { return o == "https://app.example.com" }},
		{Origins: []string{"*"}, ExposeHeaders: []string{"ETag"}},
	} {
		srv := start(t, func(app *bites.App) {
			app.Use(middleware.CORS(o))
			app.Public().Get("/users/{id}", getUser)
			app.Public().Get("/boom", boom)
		})
		ok := srv.Do(from("https://app.example.com", "GET", "/users/7"))
		failed := srv.Do(from("https://app.example.com", "GET", "/boom"))
		if failed.Status != 500 || ok.Get("access-control-allow-origin") == "" || !reflect.DeepEqual(corsHeaders(ok), corsHeaders(failed)) {
			t.Errorf("%+v: the 200 has %v, the 500 after a panic %d has %v", o, corsHeaders(ok), failed.Status, corsHeaders(failed))
		}
	}
}

func TestThe500AfterAPanicGivesADisallowedOriginNoCORSHeadersOnlyVaryOrigin(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Use(middleware.CORS(appOrigin))
		app.Public().Get("/boom", boom)
	})
	r := srv.Do(from("https://evil.example", "GET", "/boom"))
	if r.Status != 500 || r.Get("access-control-allow-origin") != "" || r.Get("access-control-allow-credentials") != "" || !hasVary(r, "Origin") {
		t.Fatalf("%d %v", r.Status, r.Header)
	}
}

func TestThe500AfterAPanicOnAKeptConnectionCarriesNoCORSHeaderOfTheRequestBefore(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Use(middleware.CORS(middleware.CORSOptions{Origins: []string{"https://app.example.com"}, Credentials: true, Paths: []string{"/api"}}))
		app.Public().Get("/api/users/{id}", getUser)
		app.Public().Get("/page", boom)
	})
	c := srv.Conn("203.0.113.9:4000")
	defer c.Close()
	send := func(target string) *bitetest.Response {
		if _, err := c.Write([]byte("GET " + target + " HTTP/1.1\r\nHost: test\r\nOrigin: https://app.example.com\r\n\r\n")); err != nil {
			t.Fatal(err)
		}
		return srv.ReadResponse(c, false)
	}
	if r := send("/api/users/7"); r.Get("access-control-allow-origin") != "https://app.example.com" {
		t.Fatalf("the first answer: %d %v", r.Status, r.Header)
	}
	if r := send("/page"); r.Status != 500 || len(corsHeaders(r)) != 0 {
		t.Fatalf("the 500 of a path CORS does not cover, after an allowed request on the same connection: %d %v", r.Status, r.Header)
	}
}

func TestAPanicInAMiddlewareOutsideCORSIsA500WithNoCORSHeadersBecauseNothingWasDecided(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Use(bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
			panic("outer")
		}), middleware.CORS(appOrigin))
		app.Public().Get("/users/{id}", getUser)
	})
	r := srv.Do(from("http://localhost:5173", "GET", "/users/7"))
	if r.Status != 500 || len(corsHeaders(r)) != 0 {
		t.Fatalf("%d %v", r.Status, r.Header)
	}
}

func TestAPanicOnARouteBehindALimiterAndIdempotencyCarriesTheCORSHeadersAndGivesBackTheSlotAndTheKey(t *testing.T) {
	lim := limit.NewConcurrency(limit.ConcurrencyOptions{Name: "writes", Limit: 1, NoBacklog: true})
	idem := idempotency.New(idempotency.Options{})
	var calls atomic.Int64
	srv := start(t, func(app *bites.App) {
		app.Use(middleware.CORS(appOrigin))
		app.Public().Post("/p", func(context.Context, struct{}) (string, error) {
			if calls.Add(1) == 1 {
				panic("boom")
			}
			return "ok", nil
		}, bites.Use(lim, idem))
	})
	r := from("http://localhost:5173", "POST", "/p", "Idempotency-Key", "k")
	got := srv.Do(r)
	wantProblem(t, got, 500, `{"title":"Internal Server Error","status":500}`)
	if got.Get("access-control-allow-origin") != "http://localhost:5173" || !hasVary(got, "Origin") {
		t.Fatalf("the 500 after a panic behind a limiter and Idempotency: %v", got.Header)
	}
	if s := lim.Stats(); s.Running != 0 || s.ShedFull != 0 {
		t.Fatalf("the slot of the panicked request was kept: %+v", s)
	}
	got = srv.Do(r)
	if got.Status != 200 || got.Get("access-control-allow-origin") != "http://localhost:5173" {
		t.Fatalf("the retry after the panic: %d %v %s", got.Status, got.Header, got.Text())
	}
}

func TestACORSWithEveryMethodAllowsAPreflightForAnyMethodAndAnswersAStar(t *testing.T) {
	srv := start(t, corsApp(middleware.CORSOptions{Origins: []string{"https://app.example.com"}, Methods: []string{"*"}}))
	for _, m := range []string{"PUT", "DELETE", "PATCH", "PURGE"} {
		r := srv.Do(from("https://app.example.com", "OPTIONS", "/users/7", "Access-Control-Request-Method", m))
		if r.Status != 204 || r.Get("access-control-allow-origin") != "https://app.example.com" || r.Get("access-control-allow-methods") != "*" {
			t.Errorf("%s: %d %v", m, r.Status, r.Header)
		}
	}
}

func TestACORSAllowedHeaderLongerThan64BytesIsAllowed(t *testing.T) {
	long := "X-" + strings.Repeat("Long-", 20) + "Header"
	srv := start(t, corsApp(middleware.CORSOptions{Origins: []string{"https://app.example.com"}, Headers: []string{long}}))
	ask := func(h string) *bitetest.Response {
		return srv.Do(from("https://app.example.com", "OPTIONS", "/users/7", "Access-Control-Request-Method", "GET", "Access-Control-Request-Headers", h))
	}
	if r := ask(strings.ToLower(long)); r.Get("access-control-allow-origin") == "" {
		t.Fatalf("a listed header of %d bytes was refused: %v", len(long), r.Header)
	}
	if r := ask(strings.ToLower(long) + "-not"); r.Get("access-control-allow-origin") != "" {
		t.Fatalf("an unlisted long header was allowed: %v", r.Header)
	}
}

func TestCORSPreflightChecksEveryAccessControlRequestHeadersLineAndRefusesDuplicateOrigin(t *testing.T) {
	srv := start(t, corsApp(middleware.CORSOptions{Origins: []string{"https://app.example.com"}, Headers: []string{"Content-Type"}}))
	// Second Access-Control-Request-Headers line asks for an unlisted header: must be refused.
	r := srv.Do(bitetest.Request{
		Method: "OPTIONS", Target: "/users/7",
		Header: bites.Header{
			"Origin":                         {"https://app.example.com"},
			"Access-Control-Request-Method":  {"GET"},
			"Access-Control-Request-Headers": {"content-type", "x-evil"},
		},
	})
	if r.Status != 204 || r.Get("access-control-allow-origin") != "" {
		t.Fatalf("second ACRH line bypassed check: %d %v", r.Status, r.Header)
	}
	// Duplicate Origin header must not be allowed.
	r2 := srv.Do(bitetest.Request{
		Method: "GET", Target: "/users/7",
		Header: bites.Header{"Origin": {"https://app.example.com", "https://evil.example"}},
	})
	if r2.Get("access-control-allow-origin") != "" {
		t.Fatalf("duplicate Origin allowed: %v", r2.Header)
	}
	// ExposeHeaders "*" with Credentials must be refused.
	if got := recoverMessage(func() {
		middleware.CORS(middleware.CORSOptions{Origins: []string{"https://app.example.com"}, ExposeHeaders: []string{"*"}, Credentials: true})
	}); !strings.Contains(got, "ExposeHeaders") {
		t.Fatalf("ExposeHeaders * with Credentials not refused: %q", got)
	}
}

// The Fetch standard leaves Authorization out of the "*" of Access-Control-Allow-Headers: a
// browser sends it only when it is named.
func TestACORSPreflightThatAsksForAuthorizationUnderHeadersStarIsAnsweredWithStarAndAuthorization(t *testing.T) {
	srv := start(t, corsApp(middleware.CORSOptions{Origins: []string{"*"}, Headers: []string{"*"}}))
	r := srv.Do(from("https://app.example.com", "OPTIONS", "/users/7",
		"Access-Control-Request-Method", "GET", "Access-Control-Request-Headers", "authorization,x-any"))
	if got := r.Header["access-control-allow-headers"]; r.Status != 204 || len(got) != 1 || got[0] != "*, Authorization" {
		t.Fatalf("%d, Access-Control-Allow-Headers %q, want one line of *, Authorization", r.Status, got)
	}
}
