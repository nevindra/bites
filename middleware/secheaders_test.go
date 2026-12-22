package middleware_test

import (
	"context"
	"net/netip"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/middleware"
)

func headersApp(o middleware.SecurityHeadersOptions, opts ...func(*bites.Options)) func(*testing.T) *bitetest.Client {
	return func(t *testing.T) *bitetest.Client {
		return startWith(t, func(app *bites.App) {
			app.Use(middleware.SecurityHeaders(o))
			app.Public().Get("/users/{id}", getUser)
		}, opts...)
	}
}

func TestSecurityHeadersWithNoOptionsAreTheSafeDefaultsOfAJSONAPI(t *testing.T) {
	srv := startWith(t, func(app *bites.App) {
		app.Use(middleware.SecurityHeaders())
		app.Public().Get("/users/{id}", getUser)
	})
	r := srv.Do(req("GET", "/users/7"))
	for k, v := range map[string]string{
		"content-security-policy": "default-src 'none'; frame-ancestors 'none'",
		"x-frame-options":         "DENY",
		"x-content-type-options":  "nosniff",
		"referrer-policy":         "no-referrer",
	} {
		if got := r.Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	if r.Get("strict-transport-security") != "" {
		t.Errorf("HSTS over plain HTTP: %v", r.Header)
	}
	if got := r.Get("permissions-policy"); got != "geolocation=(), camera=(), microphone=()" {
		t.Errorf("permissions-policy = %q", got)
	}
	if got := r.Get("cross-origin-resource-policy"); got != "same-site" {
		t.Errorf("cross-origin-resource-policy = %q", got)
	}
}

func TestTheDefaultsLeaveOutTheOpenerAndEmbedderPoliciesSoPopupsAndThirdPartyImagesKeepWorking(t *testing.T) {
	r := headersApp(middleware.SecurityHeadersOptions{})(t).Do(req("GET", "/users/7"))
	for _, k := range []string{"cross-origin-opener-policy", "cross-origin-embedder-policy"} {
		if got := r.Get(k); got != "" {
			t.Errorf("%s = %q by default; it would break an OAuth popup or a cross-origin image", k, got)
		}
	}
}

func TestTheCrossOriginPoliciesAreSentAsGiven(t *testing.T) {
	r := headersApp(middleware.SecurityHeadersOptions{
		PermissionsPolicy:         `camera=(self "https://meet.example"), fullscreen=*`,
		CrossOriginOpenerPolicy:   "same-origin-allow-popups",
		CrossOriginEmbedderPolicy: "credentialless",
		CrossOriginResourcePolicy: "cross-origin",
	})(t).Do(req("GET", "/users/7"))
	for k, v := range map[string]string{
		"permissions-policy":           `camera=(self "https://meet.example"), fullscreen=*`,
		"cross-origin-opener-policy":   "same-origin-allow-popups",
		"cross-origin-embedder-policy": "credentialless",
		"cross-origin-resource-policy": "cross-origin",
	} {
		if got := r.Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
}

func TestNoPermissionsPolicyLeavesItOut(t *testing.T) {
	r := headersApp(middleware.SecurityHeadersOptions{NoPermissionsPolicy: true})(t).Do(req("GET", "/users/7"))
	if got := r.Get("permissions-policy"); got != "" {
		t.Fatalf("permissions-policy = %q", got)
	}
}

func TestACORSFetchFromAnotherOriginIsNotTheBusinessOfTheResourcePolicy(t *testing.T) {
	// The default same-site policy is on the answer a CORS preflight and a CORS fetch get too;
	// the browser checks it only for no-cors loads (Fetch, cross-origin resource policy check),
	// so a SPA on another origin that reads this API under CORS is not stopped by it.
	srv := startWith(t, func(app *bites.App) {
		app.Use(middleware.CORS(middleware.CORSOptions{Origins: []string{"https://spa.example"}}), middleware.SecurityHeaders())
		app.Public().Get("/users/{id}", getUser)
	})
	r := srv.Do(bitetest.Request{Method: "GET", Target: "/users/7", Header: map[string][]string{"Origin": {"https://spa.example"}}})
	if r.Get("access-control-allow-origin") != "https://spa.example" || r.Get("cross-origin-resource-policy") != "same-site" {
		t.Fatalf("%v", r.Header)
	}
}

func TestSecurityHeadersAreOnErrorAnswersToo(t *testing.T) {
	srv := headersApp(middleware.SecurityHeadersOptions{})(t)
	for _, target := range []string{"/nope", "/users/abc"} {
		if r := srv.Do(req("GET", target)); r.Status < 400 || r.Get("x-content-type-options") != "nosniff" || r.Get("content-security-policy") == "" {
			t.Errorf("%s: %d %v", target, r.Status, r.Header)
		}
	}
}

func TestHSTSIsSentOnlyWhenTheSchemeIsHttpsFromATrustedProxy(t *testing.T) {
	srv := headersApp(middleware.SecurityHeadersOptions{HSTSIncludeSubdomains: true},
		func(o *bites.Options) {
			o.TrustedProxies = bites.TrustedProxies{Prefixes: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}}
		})(t)
	r := srv.Do(bitetest.Request{Method: "GET", Target: "/users/7", Remote: "10.0.0.5:4000", Header: map[string][]string{"X-Forwarded-Proto": {"https"}}})
	if got := r.Get("strict-transport-security"); got != "max-age=31536000; includeSubDomains" {
		t.Fatalf("HSTS = %q", got)
	}
	r = srv.Do(bitetest.Request{Method: "GET", Target: "/users/7", Header: map[string][]string{"X-Forwarded-Proto": {"https"}}})
	if got := r.Get("strict-transport-security"); got != "" {
		t.Fatalf("an untrusted client earned HSTS by saying https: %q", got)
	}
}

func TestTheFrameOptionsFollowTheCSPsFrameAncestors(t *testing.T) {
	for csp, want := range map[string]string{
		"default-src 'self'; frame-ancestors 'self'":                  "SAMEORIGIN",
		"default-src 'self'; frame-ancestors 'SELF'":                  "SAMEORIGIN",
		"default-src 'self'; FRAME-ANCESTORS 'NONE'":                  "DENY",
		"default-src 'self'; frame-ancestors;":                        "DENY",
		"default-src 'self'; FRAME-ANCESTORS   'none'":                "DENY",
		"default-src 'self'; frame-ancestors https://partner.example": "",
	} {
		srv := headersApp(middleware.SecurityHeadersOptions{CSP: csp, ReferrerPolicy: "strict-origin-when-cross-origin"})(t)
		r := srv.Do(req("GET", "/users/7"))
		if r.Get("x-frame-options") != want || r.Get("content-security-policy") != csp || r.Get("referrer-policy") != "strict-origin-when-cross-origin" {
			t.Errorf("%q: %v", csp, r.Header)
		}
	}
}

func TestNoHSTSLeavesItOutAndPreloadIsWrittenWhenAsked(t *testing.T) {
	trusted := func(o *bites.Options) {
		o.TrustedProxies = bites.TrustedProxies{Prefixes: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}}
	}
	https := bitetest.Request{Method: "GET", Target: "/users/7", Remote: "10.0.0.5:4000", Header: map[string][]string{"X-Forwarded-Proto": {"https"}}}
	if r := headersApp(middleware.SecurityHeadersOptions{NoHSTS: true}, trusted)(t).Do(https); r.Get("strict-transport-security") != "" {
		t.Fatalf("%v", r.Header)
	}
	r := headersApp(middleware.SecurityHeadersOptions{HSTSMaxAge: 2 * 365 * 24 * time.Hour, HSTSIncludeSubdomains: true, HSTSPreload: true}, trusted)(t).Do(https)
	if got := r.Get("strict-transport-security"); got != "max-age=63072000; includeSubDomains; preload" {
		t.Fatalf("%q", got)
	}
}

func TestTwoSecurityHeadersInOneChainSendEachHeaderOnceAndTheNearerOneWins(t *testing.T) {
	srv := startWith(t, func(app *bites.App) {
		app.Use(middleware.SecurityHeaders())
		page := app.Public().Group("/page")
		page.Use(middleware.SecurityHeaders(middleware.SecurityHeadersOptions{CSP: "default-src 'self'; frame-ancestors 'self'"}))
		page.Get("/x", getUserRoot)
		app.Public().Get("/api", getUserRoot)
	})
	r := srv.Do(req("GET", "/page/x"))
	for _, name := range []string{"content-security-policy", "cross-origin-resource-policy", "x-content-type-options", "referrer-policy", "permissions-policy", "x-frame-options"} {
		if n := len(r.Header[name]); n != 1 {
			t.Errorf("%s was sent %d times: %v", name, n, r.Header[name])
		}
	}
	if got := r.Get("content-security-policy"); got != "default-src 'self'; frame-ancestors 'self'" {
		t.Errorf("the nearer policy did not win: %q", got)
	}
	if got := r.Get("x-frame-options"); got != "SAMEORIGIN" {
		t.Errorf("x-frame-options = %q", got)
	}
	if got := srv.Do(req("GET", "/api")).Get("content-security-policy"); got != middleware.DefaultCSP {
		t.Errorf("the app's own routes lost the default policy: %q", got)
	}
}

func TestSecurityHeadersKeepTheContentSecurityPolicyAHandlerWroteForItsPage(t *testing.T) {
	const page = "default-src 'none'; script-src 'self' https://cdn.example; frame-ancestors 'none'"
	srv := startWith(t, func(app *bites.App) {
		app.Use(middleware.SecurityHeaders())
		app.Public().Get("/docs", func(context.Context, struct{}) (bites.Bytes, error) {
			return bites.Bytes{ContentType: "text/html", Body: []byte("<p>"), Header: bites.Header{"Content-Security-Policy": {page}}}, nil
		})
	})
	r := srv.Do(req("GET", "/docs"))
	if got := r.Header["content-security-policy"]; len(got) != 1 || got[0] != page {
		t.Fatalf("the page's policy was not the only one: %v", got)
	}
	if r.Get("x-content-type-options") != "nosniff" {
		t.Errorf("the other defaults are still added: %v", r.Header)
	}
}

func TestSecurityHeadersAreSentOnRecoveredPanic500Too(t *testing.T) {
	srv := startWith(t, func(app *bites.App) {
		app.Use(middleware.SecurityHeaders())
		app.Public().Get("/boom", func(context.Context, struct{}) (struct{}, error) {
			panic("boom")
		})
	})
	r := srv.Do(req("GET", "/boom"))
	if r.Status != 500 || r.Get("x-content-type-options") != "nosniff" || r.Get("content-security-policy") == "" {
		t.Fatalf("panic 500 missing security headers: %d %v", r.Status, r.Header)
	}
}

func TestTwoSecurityHeadersGiveOneCSPOnTheAnswerAfterAPanicAndTheNearerOneWins(t *testing.T) {
	const page = "default-src 'self'; frame-ancestors 'self'"
	srv := startWith(t, func(app *bites.App) {
		app.Use(middleware.SecurityHeaders())
		r := app.Public()
		r.Use(middleware.SecurityHeaders(middleware.SecurityHeadersOptions{CSP: page, CrossOriginResourcePolicy: "cross-origin"}))
		r.Get("/boom", boom)
	})
	r := srv.Do(req("GET", "/boom"))
	if r.Status != 500 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	for name, want := range map[string]string{"content-security-policy": page, "cross-origin-resource-policy": "cross-origin", "x-frame-options": "SAMEORIGIN", "x-content-type-options": "nosniff"} {
		if got := r.Header[name]; len(got) != 1 || got[0] != want {
			t.Errorf("%s = %q, want one line of %q", name, got, want)
		}
	}
}
