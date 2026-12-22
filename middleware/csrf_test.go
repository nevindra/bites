package middleware_test

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/middleware"
)

const csrfTok = "q1w2e3r4t5y6u7i8o9p0a1s2d3f4g5h6j7k8l9z0x1c"

func csrfApp(t *testing.T, o middleware.CSRFOptions) *bitetest.Client {
	t.Helper()
	return start(t, func(app *bites.App) {
		app.Use(middleware.CSRF(o))
		app.Public().Get("/users/{id}", getUser)
		app.Public().Post("/transfer", func(context.Context, Empty) (struct{}, error) { return struct{}{}, nil })
	})
}

// send is one request of a browser that is a script: no cookie from an earlier request, and none of the
// Sec-Fetch-Site a page's own fetch sends, which exempts the request from the check these tests are about.
func send(srv *bitetest.Client, r bitetest.Request) *bitetest.Response {
	return srv.Fresh().WithHeader("Sec-Fetch-Site", "").Do(r)
}

var appOnly = middleware.CSRFOptions{Origins: []string{"https://app.example.com"}}

func transfer(h ...string) bitetest.Request {
	r := bitetest.Request{Method: "POST", Target: "/transfer", Header: map[string][]string{"Cookie": {"__Host-session=abc"}}}
	for i := 0; i+1 < len(h); i += 2 {
		if h[i+1] == "" {
			delete(r.Header, h[i])
			continue
		}
		r.Header[h[i]] = append(r.Header[h[i]], h[i+1])
	}
	return r
}

func TestAStateChangingRequestFromAListedOriginOrTheSameOriginPasses(t *testing.T) {
	srv := csrfApp(t, appOnly)
	for name, r := range map[string]bitetest.Request{
		"Sec-Fetch-Site same-origin":         transfer("Sec-Fetch-Site", "same-origin", "Origin", "https://app.example.com"),
		"Sec-Fetch-Site none":                transfer("Sec-Fetch-Site", "none"),
		"same-site from a listed origin":     transfer("Sec-Fetch-Site", "same-site", "Origin", "https://app.example.com"),
		"a listed Origin and no fetch data":  transfer("Origin", "https://app.example.com"),
		"no Origin, the token sent back":     transfer("Cookie", "__Host-session=abc; __Host-csrf="+csrfTok, "X-CSRF-Token", csrfTok),
		"no cookie at all, so no credential": transfer("Cookie", "", "Origin", "https://evil.example", "Content-Type", "application/json"),
	} {
		if got := send(srv, r); got.Status != 200 {
			t.Errorf("%s: %d %s", name, got.Status, got.Text())
		}
	}
}

func TestAStateChangingRequestFromAnotherSiteIsA403(t *testing.T) {
	srv := csrfApp(t, appOnly)
	for name, r := range map[string]bitetest.Request{
		"cross-site":                        transfer("Sec-Fetch-Site", "cross-site", "Origin", "https://evil.example"),
		"same-site but not listed":          transfer("Sec-Fetch-Site", "same-site", "Origin", "https://blog.example.com"),
		"cross-site with no Origin":         transfer("Sec-Fetch-Site", "cross-site"),
		"an unlisted Origin":                transfer("Origin", "https://evil.example"),
		"Origin null":                       transfer("Origin", "null"),
		"a listed origin with another port": transfer("Origin", "https://app.example.com:8443"),
		"no Origin and no token":            transfer(),
		"no Origin and a wrong token":       transfer("Cookie", "__Host-csrf="+csrfTok, "X-CSRF-Token", strings.Repeat("x", len(csrfTok))),
		"no Origin and a token not echoed":  transfer("Cookie", "__Host-csrf="+csrfTok),
		"a header token with no cookie":     transfer("X-CSRF-Token", csrfTok),
	} {
		got := send(srv, r)
		if got.Status != 403 || got.Get("content-type") != "application/problem+json" {
			t.Errorf("%s: %d %s", name, got.Status, got.Text())
		}
	}
}

func TestASafeRequestPassesAndGetsTheTokenCookieOnlyWhenItHasNone(t *testing.T) {
	srv := csrfApp(t, appOnly)
	r := send(srv, bitetest.Request{Method: "GET", Target: "/users/7", Header: map[string][]string{"Origin": {"https://evil.example"}}})
	sc := r.Get("set-cookie")
	if r.Status != 200 || !strings.HasPrefix(sc, "__Host-csrf=") || !strings.HasSuffix(sc, "; Path=/; SameSite=Strict; Secure") || strings.Contains(sc, "HttpOnly") {
		t.Fatalf("%d %s", r.Status, sc)
	}
	if got := r.Get("cache-control"); got != "private, no-store" {
		t.Fatalf("an answer that issues the token cookie is Cache-Control %q, so a shared cache may hand the token to another browser", got)
	}
	token := strings.TrimPrefix(strings.Split(sc, ";")[0], "__Host-csrf=")
	if len(token) != 43 {
		t.Fatalf("token %q", token)
	}
	r = send(srv, bitetest.Request{Method: "GET", Target: "/users/7", Header: map[string][]string{"Cookie": {"__Host-csrf=" + token}}})
	if r.Get("set-cookie") != "" || r.Get("cache-control") != "" {
		t.Fatalf("a token was given again, or the answer was marked private for no reason: %v", r.Header)
	}
	if got := send(srv, transfer("Cookie", "__Host-session=abc; __Host-csrf="+token, "X-CSRF-Token", token)); got.Status != 200 {
		t.Fatalf("the token given does not pass: %d", got.Status)
	}
}

func TestCSRFWithNotSecureNamesItsCookieWithoutAPrefix(t *testing.T) {
	srv := csrfApp(t, middleware.CSRFOptions{Origins: []string{"http://localhost:5173"}, NotSecure: true, Header: "X-XSRF"})
	sc := send(srv, req("GET", "/users/7")).Get("set-cookie")
	if !strings.HasPrefix(sc, "csrf=") || strings.Contains(sc, "Secure") {
		t.Fatalf("%s", sc)
	}
	if got := send(srv, transfer("Cookie", "csrf="+csrfTok, "X-XSRF", csrfTok)); got.Status != 200 {
		t.Fatalf("%d", got.Status)
	}
	if got := send(srv, transfer("Origin", "http://localhost:5173")); got.Status != 200 {
		t.Fatalf("%d", got.Status)
	}
}

func TestACrossSiteRequestCarryingCachedBasicCredentialsIsRefusedEvenWithNoCookie(t *testing.T) {
	srv := csrfApp(t, appOnly)
	r := send(srv, transfer("Cookie", "", "Authorization", "Basic YWRhOnB3", "Origin", "https://evil.example"))
	if r.Status != 403 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	if r := send(srv, transfer("Cookie", "", "Authorization", "Bearer abc", "Origin", "https://evil.example")); r.Status != 200 {
		t.Fatalf("a Bearer token, which no browser adds on its own, was refused: %d", r.Status)
	}
}

func TestACSRFRequestWithADigestCredentialIsNotPassed(t *testing.T) {
	srv := csrfApp(t, appOnly)
	for _, auth := range []string{`Digest username="ada"`, "Negotiate YIIB", "NTLM TlRM"} {
		if r := send(srv, transfer("Cookie", "", "Authorization", auth, "Origin", "https://evil.example")); r.Status != 403 {
			t.Errorf("%s: %d %s, want 403: a browser sends it again by itself, as it does a cookie", auth, r.Status, r.Text())
		}
	}
}

func TestARequestWithABearerTokenPassesEvenWithCookiesAndNoOriginAndOneWithoutItIsStillRefused(t *testing.T) {
	srv := csrfApp(t, appOnly)
	// A script whose cookie jar kept the token cookie (and a session's) from an earlier GET, with
	// no Origin and no X-CSRF-Token: the Bearer header is what says no browser forged it.
	if r := send(srv, transfer("Authorization", "Bearer t0k")); r.Status != 200 {
		t.Fatalf("a Bearer request with cookies was refused: %d %s", r.Status, r.Text())
	}
	if r := send(srv, transfer("Authorization", "Bearer t0k", "Origin", "https://evil.example")); r.Status != 200 {
		t.Fatalf("a Bearer request was refused for its Origin, which a browser could send only after a preflight: %d", r.Status)
	}
	for _, auth := range []string{"", "Basic YWRhOnB3", "Bearer"} {
		if r := send(srv, transfer("Authorization", auth)); r.Status != 403 {
			t.Fatalf("a cookie request with Authorization %q and no token passed: %d", auth, r.Status)
		}
	}
}

func TestACrossSiteFormWithNoCookieIsRefusedAsLoginCSRFAndAJSONOrSameSiteOneIsNot(t *testing.T) {
	srv := csrfApp(t, appOnly)
	form := "application/x-www-form-urlencoded"
	for name, r := range map[string]bitetest.Request{
		"a cross-site form":                 transfer("Cookie", "", "Content-Type", form, "Sec-Fetch-Site", "cross-site", "Origin", "https://evil.example"),
		"a multipart form from an Origin":   transfer("Cookie", "", "Content-Type", "multipart/form-data; boundary=x", "Origin", "https://evil.example"),
		"text/plain, as a no-cors fetch":    transfer("Cookie", "", "Content-Type", "Text/Plain;charset=utf-8", "Origin", "https://evil.example"),
		"a form from an unlisted same site": transfer("Cookie", "", "Content-Type", form, "Sec-Fetch-Site", "same-site", "Origin", "https://blog.example.com"),
	} {
		got := send(srv, r)
		if got.Status != 403 || !strings.Contains(got.Text(), "login CSRF") {
			t.Errorf("%s: %d %s", name, got.Status, got.Text())
		}
	}
	for name, r := range map[string]bitetest.Request{
		"a form from the app's own page":    transfer("Cookie", "", "Content-Type", form, "Sec-Fetch-Site", "same-origin", "Origin", "https://app.example.com"),
		"a form from a listed Origin":       transfer("Cookie", "", "Content-Type", form, "Origin", "https://app.example.com"),
		"a form with no browser signals":    transfer("Cookie", "", "Content-Type", form),
		"JSON from another site, no cookie": transfer("Cookie", "", "Content-Type", "application/json", "Origin", "https://evil.example"),
		"a form with a Bearer token":        transfer("Cookie", "", "Content-Type", form, "Authorization", "Bearer abc", "Origin", "https://evil.example"),
	} {
		if got := send(srv, r); got.Status == 403 {
			t.Errorf("%s was refused: %s", name, got.Text())
		}
	}
}

// ---- one list of origins for CSRF and WebSockets (ADR 0057, ADR 0046) ----

func originsApp(t *testing.T, o bites.Options, register func(*bites.App)) *bitetest.Client {
	t.Helper()
	o.Clock, o.Logger = bitetest.NewClock(), quietLog()
	app := bites.New(o)

	register(app)
	return bitetest.New(t, app)
}

func wsAny(context.Context, Empty, *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
	return bites.Inbox[wsMsg]{}, nil
}

func TestACSRFWithNoOriginsTakesTheAppsListAndTheAppsWebSocketsUseTheSameOne(t *testing.T) {
	srv := originsApp(t, bites.Options{Origins: []string{"https://app.example.com", "https://admin.example.com"}}, func(app *bites.App) {
		app.Use(middleware.CSRF(middleware.CSRFOptions{}))
		app.Public().Post("/transfer", func(context.Context, Empty) (struct{}, error) { return struct{}{}, nil })
		app.Public().WebSocket("/live", wsAny)
	})
	for _, org := range []string{"https://app.example.com", "https://admin.example.com"} {
		if got := send(srv, transfer("Origin", org)); got.Status != 200 {
			t.Errorf("CSRF, Origin %s: %d %s", org, got.Status, got.Text())
		}
		if w := memWS(t, srv, "/live", "Origin: "+org); w.status != 101 {
			t.Errorf("WebSocket, Origin %s: %d", org, w.status)
		}
	}
	if got := send(srv, transfer("Origin", "https://evil.example")); got.Status != 403 {
		t.Errorf("CSRF, an origin outside the list: %d", got.Status)
	}
	if w := handshake(t, srv.Conn("203.0.113.9:4000"), "/live", "Origin: https://evil.example"); w.status != 403 {
		t.Errorf("WebSocket, an origin outside the list: %d", w.status)
	}
}

func TestACSRFWithNoOriginsOnAGroupOrARouteTakesTheAppsListToo(t *testing.T) {
	srv := originsApp(t, bites.Options{Origins: []string{"https://app.example.com"}}, func(app *bites.App) {
		noop := func(context.Context, Empty) (struct{}, error) { return struct{}{}, nil }
		g := app.Public().Group("/g")
		g.Use(middleware.CSRF(middleware.CSRFOptions{}))
		g.Post("/t", noop)
		app.Public().Post("/r", noop, bites.Use(middleware.CSRF(middleware.CSRFOptions{})))
	})
	for _, target := range []string{"/g/t", "/r"} {
		r := transfer("Origin", "https://app.example.com")
		r.Target = target
		if got := send(srv, r); got.Status != 200 {
			t.Errorf("%s from the listed origin: %d", target, got.Status)
		}
		r = transfer("Origin", "https://evil.example")
		r.Target = target
		if got := send(srv, r); got.Status != 403 {
			t.Errorf("%s from another origin: %d", target, got.Status)
		}
	}
}

func TestACSRFThatListsOriginsOfItsOwnKeepsThemAndTheSocketsKeepTheAppsList(t *testing.T) {
	srv := originsApp(t, bites.Options{Origins: []string{"https://app.example.com", "https://chat.example.com"}}, func(app *bites.App) {
		app.Use(middleware.CSRF(middleware.CSRFOptions{Origins: []string{"https://app.example.com"}}))
		app.Public().Post("/transfer", func(context.Context, Empty) (struct{}, error) { return struct{}{}, nil })
		app.Public().WebSocket("/live", wsAny)
		app.Public().Group("/c").WebSocket("/live", wsAny, bites.AllowOrigins("https://chat.example.com"))
	})
	if got := send(srv, transfer("Origin", "https://chat.example.com")); got.Status != 403 {
		t.Errorf("CSRF with its own list: %d", got.Status)
	}
	if w := memWS(t, srv, "/live", "Origin: https://chat.example.com"); w.status != 101 {
		t.Errorf("the socket keeps the whole list: %d", w.status)
	}
	if w := handshake(t, srv.Conn("203.0.113.9:4000"), "/c/live", "Origin: https://app.example.com"); w.status != 403 {
		t.Errorf("a group narrowed to the chat page: %d", w.status)
	}
}

func TestAnAppThatListsOriginsForCSRFAndForSocketsApartKeepsBothAsLongAsTheCSRFListIsWithinTheSocketOne(t *testing.T) {
	// What an app written before the app's list was shared does: the same two calls, the same answers.
	srv := originsApp(t, bites.Options{Origins: []string{"https://app.example.com", "https://chat.example.com"}}, func(app *bites.App) {
		app.Use(middleware.CSRF(appOnly))
		app.Public().Post("/transfer", func(context.Context, Empty) (struct{}, error) { return struct{}{}, nil })
		app.Public().WebSocket("/live", wsAny)
	})
	if got := send(srv, transfer("Origin", "https://app.example.com")); got.Status != 200 {
		t.Errorf("CSRF: %d", got.Status)
	}
	if w := memWS(t, srv, "/live", "Origin: https://chat.example.com"); w.status != 101 {
		t.Errorf("WebSocket: %d", w.status)
	}
}

func TestCORSOriginsAreNeverTakenFromTheAppsListAndCORSWithNoneIsStillRefused(t *testing.T) {
	got := recoverMessage(func() {
		bites.New(bites.Options{Origins: []string{"https://app.example.com"}}).Use(middleware.CORS(middleware.CORSOptions{}))
	})
	if !strings.Contains(got, "CORS:") || !strings.Contains(got, "Origins") {
		t.Errorf("CORS with no origins on an app with a list: %q", got)
	}
}

func TestACrossSiteRequestWithNoCookieAndNoContentTypeIsRefusedAsLoginCSRF(t *testing.T) {
	srv := csrfApp(t, appOnly)
	for name, r := range map[string]bitetest.Request{
		"a no-cors fetch":    transfer("Cookie", "", "Sec-Fetch-Site", "cross-site", "Origin", "https://evil.example"),
		"an unlisted Origin": transfer("Cookie", "", "Origin", "https://evil.example"),
	} {
		if got := send(srv, r); got.Status != 403 {
			t.Errorf("%s: %d %s", name, got.Status, got.Text())
		}
	}
	for name, r := range map[string]bitetest.Request{
		"a client that says nothing of where it came from": transfer("Cookie", ""),
		"a listed origin":                    transfer("Cookie", "", "Sec-Fetch-Site", "cross-site", "Origin", "https://app.example.com"),
		"the same origin":                    transfer("Cookie", "", "Sec-Fetch-Site", "same-origin"),
		"a JSON content type":                transfer("Cookie", "", "Origin", "https://evil.example", "Content-Type", "application/json"),
		"an Authorization a form cannot set": transfer("Cookie", "", "Origin", "https://evil.example", "Authorization", "Bearer abc"),
	} {
		if got := send(srv, r); got.Status != 200 {
			t.Errorf("%s: %d %s", name, got.Status, got.Text())
		}
	}
}

func TestAnOriginIsComparedWithTheListedOnesWithoutRegardToTheCaseOfASCIILetters(t *testing.T) {
	for name, srv := range map[string]*bitetest.Client{
		"CSRF's own list": csrfApp(t, appOnly),
		"the app's list": startWith(t, func(app *bites.App) {
			app.Use(middleware.CSRF(middleware.CSRFOptions{}))
			app.Public().Post("/transfer", func(context.Context, Empty) (struct{}, error) { return struct{}{}, nil })
		}, func(o *bites.Options) { o.Origins = []string{"https://app.example.com"} }),
	} {
		for what, r := range map[string]bitetest.Request{
			"no fetch data": transfer("Origin", "HTTPS://App.Example.COM"),
			"cross-site":    transfer("Sec-Fetch-Site", "cross-site", "Origin", "https://APP.example.com"),
		} {
			if got := send(srv, r); got.Status != 200 {
				t.Errorf("%s, %s: %d %s", name, what, got.Status, got.Text())
			}
		}
		if got := send(srv, transfer("Origin", "HTTPS://EVIL.EXAMPLE")); got.Status != 403 {
			t.Errorf("%s: an unlisted origin in upper case: %d", name, got.Status)
		}
	}
}

func TestAnEmptyBearerCredentialDoesNotPassARequestThatCarriesCookies(t *testing.T) {
	srv := csrfApp(t, appOnly)
	for _, auth := range []string{"Bearer ", "Bearer    ", "Bearer"} {
		if got := send(srv, transfer("Authorization", auth, "Origin", "https://evil.example")); got.Status != 403 {
			t.Errorf("%q: %d %s", auth, got.Status, got.Text())
		}
	}
}

func TestTheTokenCookieDoesNotAddASecondCacheControlToOneTheHandlerSet(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Use(middleware.CSRF(appOnly))
		app.Public().Get("/page", func(context.Context, Empty) (bites.OK[User], error) {
			return bites.OK[User]{Header: bites.Header{"Cache-Control": {"private, max-age=60"}}}, nil
		})
	})
	r := send(srv, req("GET", "/page"))
	if got := r.Header["cache-control"]; len(got) != 1 || got[0] != "private, max-age=60" || r.Get("set-cookie") == "" {
		t.Fatalf("cache-control %q, set-cookie %q", got, r.Get("set-cookie"))
	}
}

func TestCSRFSkipsSetCookieOnPublicCacheControlAndRejectsDuplicateOrigin(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Use(middleware.CSRF(appOnly))
		app.Public().Get("/pub", func(context.Context, Empty) (bites.OK[User], error) {
			return bites.OK[User]{Header: bites.Header{"Cache-Control": {"public, max-age=3600"}}}, nil
		})
		app.Public().Post("/transfer", func(context.Context, Empty) (struct{}, error) { return struct{}{}, nil })
	})
	r := send(srv, req("GET", "/pub"))
	if r.Get("set-cookie") != "" {
		t.Fatalf("CSRF emitted Set-Cookie on Cache-Control: public response: %q", r.Get("set-cookie"))
	}
	r2 := send(srv, bitetest.Request{
		Method: "POST", Target: "/transfer",
		Header: bites.Header{
			"Cookie": {"sid=1"},
			"Origin": {"https://app.example.com", "https://evil.example"},
		},
	})
	if r2.Status != 403 {
		t.Fatalf("duplicate Origin passed CSRF: %d", r2.Status)
	}
}

func TestAnAnswerACacheMayKeepNeverCarriesTheTokenCookie(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Use(middleware.CSRF(appOnly))
		app.Public().Get("/page", func(_ context.Context, in struct {
			CC string `query:"cc"`
		}) (bites.OK[User], error) {
			return bites.OK[User]{Header: bites.Header{"Cache-Control": {in.CC}}}, nil
		})
	})
	for cc, cookie := range map[string]bool{
		"max-age=60":                        false,
		"Max-Age=60":                        false,
		"max-age=0, s-maxage=60":            false,
		"max-age=31536000, immutable":       false,
		"immutable":                         false,
		"public":                            false,
		"max-age=60, private=\"X-Account\"": false,
		"private, max-age=60":               true,
		"no-store, max-age=60":              true,
		"max-age=0, must-revalidate":        true,
		"no-store":                          true,
	} {
		r := send(srv, req("GET", "/page?cc="+url.QueryEscape(cc)))
		if got := r.Get("set-cookie") != ""; got != cookie || r.Get("cache-control") != cc {
			t.Errorf("%s: token cookie given: %v, want %v; cache-control %q", cc, got, cookie, r.Get("cache-control"))
		}
	}
}

func TestAStaticFileWithACacheLifetimeUnderCSRFCarriesNoTokenCookieAndKeepsItsCacheControl(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"app.0123456789abcdef.js", "logo.png"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	srv := start(t, func(app *bites.App) {
		app.Use(middleware.CSRF(appOnly))
		app.Public().Static("/assets", bites.Static{FS: os.DirFS(dir), MaxAge: time.Hour})
		app.Public().Get("/users/{id}", getUser)
	})
	for target, cc := range map[string]string{"/assets/app.0123456789abcdef.js": "max-age=31536000, immutable", "/assets/logo.png": "max-age=3600"} {
		r := send(srv, req("GET", target))
		if got := r.Header["cache-control"]; r.Status != 200 || len(got) != 1 || got[0] != cc || r.Get("set-cookie") != "" {
			t.Errorf("%s: %d, cache-control %q, set-cookie %q", target, r.Status, got, r.Get("set-cookie"))
		}
	}
	if r := send(srv, req("GET", "/users/1")); r.Get("set-cookie") == "" || r.Get("cache-control") != "private, no-store" {
		t.Errorf("a page with no Cache-Control: %v", r.Header)
	}
}
