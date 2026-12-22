package bites_test

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/middleware"
	"github.com/nevindra/bites/observe"
)

// Credentials (ADR 0054): BearerCredential, BasicCredential and APIKeyCredential are types a
// Provider or a policy asks for, read and answered by the framework; the application's Provider
// decides whether the credential is good.

type Principal struct{ Name string }

type WhoAmI struct{ P Principal }

func whoami(_ context.Context, in WhoAmI) (Principal, error) { return in.P, nil }

const goodToken = "eyJhbGciOiJIUzI1NiJ9.e30.c2lnbmF0dXJl"

// userOfToken is the Provider of a Principal from a Bearer token: the application's own, which
// decides what a token is worth and answers as it likes.
func userOfToken(_ context.Context, token bites.BearerCredential) (Principal, error) {
	switch token {
	case goodToken:
		return Principal{Name: "ada"}, nil
	case "no-scope":
		return Principal{}, bites.Forbidden("the token lacks the scope orders:write")
	case "db-down":
		return Principal{}, errors.New("token store unreachable")
	case "plain-401":
		return Principal{}, bites.Unauthorized("session revoked")
	}
	return Principal{}, bites.Unauthorized("the Bearer token is not valid")
}

func authApp(provide func(app *bites.App)) func(app *bites.App) {
	return func(app *bites.App) {
		provide(app)
		app.Public().Get("/me", whoami)
	}
}

func authReq(h ...string) bitetest.Request {
	r := bitetest.Request{Method: "GET", Target: "/me", Header: map[string][]string{}}
	for i := 0; i+1 < len(h); i += 2 {
		r.Header[h[i]] = append(r.Header[h[i]], h[i+1])
	}
	return r
}

// headerValues is every value of the header called name, by any case of the name.
func headerValues(r *bitetest.Response, name string) []string {
	var out []string
	for k, vs := range r.Header {
		if strings.EqualFold(k, name) {
			out = append(out, vs...)
		}
	}
	return out
}

func TestABearerCredentialAProviderAsksForIsTheTokenOfAnyCaseOfTheScheme(t *testing.T) {
	srv := start(t, authApp(func(app *bites.App) { app.Provide(userOfToken) }))
	for _, scheme := range []string{"Bearer", "bearer", "BEARER"} {
		r := srv.Do(authReq("Authorization", scheme+" "+goodToken))
		if r.Status != 200 || r.Text() != `{"name":"ada"}` {
			t.Errorf("%s: %d %s", scheme, r.Status, r.Text())
		}
	}
}

func TestAnAnswerMadeForACredentialAProviderReadIsPrivateAndNoStoreAndOneThatReadNoneIsNot(t *testing.T) {
	srv := start(t, authApp(func(app *bites.App) {
		app.Provide(userOfToken)
		app.Public().Get("/open", func(context.Context, struct{}) (string, error) { return "hello", nil })
	}))
	if got := srv.Do(authReq("Authorization", "Bearer "+goodToken)).Get("cache-control"); got != "private, no-store" {
		t.Fatalf("an answer made for a Bearer token: %q", got)
	}
	if got := srv.Do(bitetest.Request{Method: "GET", Target: "/open"}).Get("cache-control"); got != "" {
		t.Fatalf("an answer that read no credential: %q", got)
	}
}

func TestARequestWithNoBearerTokenIsA401WithTheChallenge(t *testing.T) {
	srv := start(t, authApp(func(app *bites.App) { app.Provide(userOfToken) }))
	for name, r := range map[string]bitetest.Request{
		"no Authorization": authReq(),
		"another scheme":   authReq("Authorization", "Basic YWRhOnB3"),
		"a longer scheme":  authReq("Authorization", "Bearerish"),
	} {
		got := srv.Do(r)
		if got.Status != 401 || got.Get("www-authenticate") != `Bearer realm="api"` || got.Get("content-type") != "application/problem+json" {
			t.Errorf("%s: %d %v %s", name, got.Status, got.Header, got.Text())
		}
	}
}

func TestTheFrameworksOwn401ForAMissingOrABadCredentialCarriesTheCodeUnauthorized(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Provide(userOfToken)
		app.Provide(func(_ context.Context, d struct {
			Key bites.APIKeyCredential `header:"X-API-Key"`
		}) (apiClient, error) {
			return apiClient{}, bites.Unauthorized("no such key").WithCode("key_revoked")
		})
		app.Public().Get("/me", whoami)
		app.Public().Get("/client", func(context.Context, struct{ C apiClient }) (string, error) { return "", nil })
	})
	for name, r := range map[string]bitetest.Request{
		"no token":         authReq(),
		"a token not good": authReq("Authorization", "Bearer expired.token"),
		"a Provider's 401": authReq("Authorization", "Bearer plain-401"),
		"no API key":       {Method: "GET", Target: "/client"},
	} {
		got := srv.Do(r)
		if got.Status != 401 || !strings.Contains(got.Text(), `"code":"unauthorized"`) {
			t.Errorf("%s: %d %s", name, got.Status, got.Text())
		}
	}
	got := srv.Do(bitetest.Request{Method: "GET", Target: "/client", Header: map[string][]string{"X-Api-Key": {"k"}}})
	if got.Status != 401 || !strings.Contains(got.Text(), `"code":"key_revoked"`) {
		t.Errorf("a code the Provider gave is kept: %d %s", got.Status, got.Text())
	}
}

func TestAProviderThatAsksForACredentialAnswers401WithTheUnauthorizedCode(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Provide(func(context.Context, bites.BearerCredential) (Principal, error) {
			return Principal{}, bites.Unauthorized("the Bearer token is not valid")
		})
		app.Provide(func(context.Context, struct{}) (apiClient, error) {
			return apiClient{}, bites.Unauthorized("not signed in")
		})
		app.Public().Get("/me", whoami)
		app.Public().Get("/client", func(context.Context, struct{ C apiClient }) (string, error) { return "", nil })
	})
	got := srv.Do(authReq("Authorization", "Bearer "+goodToken))
	wantProblem(t, got, 401, `{"title":"Unauthorized","status":401,"detail":"the Bearer token is not valid","code":"unauthorized"}`)
	got = srv.Do(bitetest.Request{Method: "GET", Target: "/client"})
	wantProblem(t, got, 401, `{"title":"Unauthorized","status":401,"detail":"not signed in"}`)
}

type apiClient struct{}

func TestAMalformedBearerTokenIsA400WithInvalidRequest(t *testing.T) {
	srv := start(t, authApp(func(app *bites.App) { app.Provide(userOfToken) }))
	for _, v := range []string{"Bearer", "bearer ", "Bearer a b", "Bearer ab=cd", "Bearer =", "Bearer tok\"en"} {
		r := srv.Do(authReq("Authorization", v))
		if r.Status != 400 || r.Get("www-authenticate") != `Bearer realm="api", error="invalid_request"` {
			t.Errorf("%q: %d %v", v, r.Status, r.Header)
		}
	}
	c := srv.Conn("203.0.113.9:4000")
	defer c.Close()
	c.Write([]byte("GET /me HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer " + goodToken + "\r\nAuthorization: Bearer other\r\n\r\n"))
	if r := srv.ReadResponse(c, false); r.Status != 400 {
		t.Fatalf("two Authorization headers: %d %s", r.Status, r.Text())
	}
}

func TestAProvidersA401ForATokenThatIsNotGoodGetsTheInvalidTokenChallengeAndTheRealmOfTheOptions(t *testing.T) {
	srv := startWith(t, authApp(func(app *bites.App) { app.Provide(userOfToken) }), func(o *bites.Options) { o.AuthRealm = "orders" })
	r := srv.Do(authReq("Authorization", "Bearer expired.token"))
	wantProblem(t, r, 401, `{"title":"Unauthorized","status":401,"detail":"the Bearer token is not valid","code":"unauthorized"}`)
	if r.Get("www-authenticate") != `Bearer realm="orders", error="invalid_token"` {
		t.Fatalf("%v", r.Header)
	}
	r = srv.Do(authReq())
	if r.Get("www-authenticate") != `Bearer realm="orders"` {
		t.Fatalf("the challenge of an absent token: %v", r.Header)
	}
}

func TestAStatusErrorFromAProviderIsTheAnswerAndA401OneGetsTheChallenge(t *testing.T) {
	srv := start(t, authApp(func(app *bites.App) { app.Provide(userOfToken) }))
	r := srv.Do(authReq("Authorization", "Bearer no-scope"))
	wantProblem(t, r, 403, `{"title":"Forbidden","status":403,"detail":"the token lacks the scope orders:write"}`)
	if r.Get("www-authenticate") != "" {
		t.Fatalf("a 403 with a challenge: %v", r.Header)
	}
	r = srv.Do(authReq("Authorization", "Bearer plain-401"))
	if r.Status != 401 || r.Get("www-authenticate") != `Bearer realm="api", error="invalid_token"` {
		t.Fatalf("%d %v", r.Status, r.Header)
	}
}

func TestAProviderThatFailsToVerifyIsA500AndNotA401(t *testing.T) {
	srv := start(t, authApp(func(app *bites.App) { app.Provide(userOfToken) }))
	r := srv.Do(authReq("Authorization", "Bearer db-down"))
	wantProblem(t, r, 500, `{"title":"Internal Server Error","status":500}`)
}

func TestNoCredentialIsWrittenInTheLogOrInAnyAnswer(t *testing.T) {
	const secret = "s3cr3tT0ken"
	srv, lb := startLogged(t, func(app *bites.App) {
		app.Use(middleware.RequestID())
		app.Provide(func(_ context.Context, token bites.BearerCredential) (Principal, error) {
			if string(token) == secret+"db" {
				return Principal{}, errors.New("lookup failed")
			}
			return Principal{}, bites.Unauthorized("the Bearer token is not valid")
		})
		app.Public().Get("/me", whoami)
	}, func(o *bites.Options) { o.Observers = append(o.Observers, observe.AccessLog()) })
	var bodies strings.Builder
	for _, v := range []string{"Bearer " + secret, "Bearer " + secret + "db", "Bearer " + secret + " x", "Basic " + secret} {
		r := srv.Do(authReq("Authorization", v))
		fmt.Fprintf(&bodies, "%d %v %s\n", r.Status, r.Header, r.Text())
	}
	if strings.Contains(lb.String(), secret) || strings.Contains(bodies.String(), secret) {
		t.Fatalf("a credential was written:\nlog:\n%s\nanswers:\n%s", lb.String(), bodies.String())
	}
}

func TestABasicCredentialIsDecodedAndGivenToTheProvider(t *testing.T) {
	var got bites.BasicCredential
	srv := start(t, authApp(func(app *bites.App) {
		app.Provide(func(_ context.Context, c bites.BasicCredential) (Principal, error) {
			got = c
			if c.User == "ada" && c.Password == "pa:ss wörd" {
				return Principal{Name: c.User}, nil
			}
			return Principal{}, bites.Unauthorized("the credentials are not valid")
		})
	}))
	basic := func(s string) string { return "basic " + base64.StdEncoding.EncodeToString([]byte(s)) }
	if r := srv.Do(authReq("Authorization", basic("ada:pa:ss wörd"))); r.Status != 200 || r.Text() != `{"name":"ada"}` {
		t.Fatalf("%d %s (credentials %+v)", r.Status, r.Text(), got)
	}
	r := srv.Do(authReq("Authorization", basic("ada:wrong")))
	if r.Status != 401 || r.Get("www-authenticate") != `Basic realm="api", charset="UTF-8"` {
		t.Fatalf("%d %v", r.Status, r.Header)
	}
	if r := srv.Do(authReq()); r.Status != 401 || r.Get("www-authenticate") != `Basic realm="api", charset="UTF-8"` {
		t.Fatalf("no credentials: %d %v", r.Status, r.Header)
	}
	for name, v := range map[string]string{
		"not base64": "Basic !!!!",
		"no colon":   basic("ada"),
		"not UTF-8":  "Basic " + base64.StdEncoding.EncodeToString([]byte("ada:\xff\xfe")),
		"empty":      "Basic =",
	} {
		if r := srv.Do(authReq("Authorization", v)); r.Status != 400 || r.Get("www-authenticate") != "" {
			t.Errorf("%s: %d %v", name, r.Status, r.Header)
		}
	}
}

func TestAnAPIKeyWithASpaceATabOrABytePastASCIIInsideItIsMatched(t *testing.T) {
	app := bites.New()
	const key = "a long\tkey of the caf\u00e9"
	app.Require(bites.APIKey("X-API-Key", bites.NewSecret(key))).Get("/x", func(context.Context, struct{}) (string, error) { return "in", nil })
	srv := bitetest.New(t, app)
	srv.WithHeader("X-API-Key", key).Get("/x").Expect(200)
}

func TestAnAPIKeyCredentialIsReadFromTheHeaderOrTheCookieItsFieldNames(t *testing.T) {
	verify := func(key bites.APIKeyCredential) (Principal, error) {
		if key == "k_live_123" {
			return Principal{Name: "svc"}, nil
		}
		return Principal{}, bites.Unauthorized("the key is not valid")
	}
	srv := start(t, authApp(func(app *bites.App) {
		app.Provide(func(_ context.Context, d struct {
			Key bites.APIKeyCredential `header:"X-API-Key"`
		}) (Principal, error) {
			return verify(d.Key)
		})
	}))
	if r := srv.Do(authReq("x-api-key", "k_live_123")); r.Status != 200 || r.Text() != `{"name":"svc"}` {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	r := srv.Do(authReq())
	if r.Status != 401 || r.Get("www-authenticate") != `APIKey realm="api", header="X-API-Key"` {
		t.Fatalf("%d %v", r.Status, r.Header)
	}
	if r := srv.Do(authReq("X-API-Key", "nope")); r.Status != 401 || r.Get("www-authenticate") != `APIKey realm="api", header="X-API-Key"` {
		t.Fatalf("a key that is not good: %d %v", r.Status, r.Header)
	}
	if r := srv.Do(authReq("X-API-Key", "a\x01b")); r.Status != 400 {
		t.Fatalf("a key with a control character: %d", r.Status)
	}

	cookie := start(t, authApp(func(app *bites.App) {
		app.Provide(func(_ context.Context, d struct {
			Key bites.APIKeyCredential `cookie:"sid"`
		}) (Principal, error) {
			return verify(d.Key)
		})
	}))
	if r := cookie.Do(authReq("Cookie", "theme=dark; sid=k_live_123")); r.Status != 200 || r.Text() != `{"name":"svc"}` {
		t.Fatalf("a key in a cookie: %d %s", r.Status, r.Text())
	}
	if r := cookie.Do(authReq("Cookie", "theme=dark")); r.Status != 401 {
		t.Fatalf("no cookie: %d", r.Status)
	}
}

// An optional credential, a bundle that asks for several things, and the credential of a Provider
// that is optional in an AnyOf (ADR 0069).

type MaybeWho struct{ P bites.Opt[Principal] }

func maybeWho(_ context.Context, in MaybeWho) (Principal, error) {
	return in.P.Or(Principal{Name: "anonymous"}), nil
}

func TestAnOptFieldOfAProvidedTypeIsAbsentWithNoCredentialAndFilledWithAGoodOne(t *testing.T) {
	calls := 0
	srv := start(t, func(app *bites.App) {
		app.Provide(func(ctx context.Context, tok bites.BearerCredential) (Principal, error) {
			calls++
			return userOfToken(ctx, tok)
		})
		app.Public().Get("/feed", maybeWho)
	})
	feed := func(h ...string) *bitetest.Response {
		r := authReq(h...)
		r.Target = "/feed"
		return srv.Do(r)
	}
	if r := feed(); r.Status != 200 || r.Text() != `{"name":"anonymous"}` || calls != 0 {
		t.Fatalf("no credential: %d %s, the Provider ran %d times", r.Status, r.Text(), calls)
	}
	if r := feed("Authorization", "Basic YWRhOnB3"); r.Status != 200 || r.Text() != `{"name":"anonymous"}` {
		t.Fatalf("another scheme is no Bearer credential: %d %s", r.Status, r.Text())
	}
	if r := feed("Authorization", "Bearer "+goodToken); r.Status != 200 || r.Text() != `{"name":"ada"}` {
		t.Fatalf("a good token: %d %s", r.Status, r.Text())
	}
}

func TestAnOptFieldStillAnswersACredentialThatIsNotGoodWith401AndAMalformedOneWith400(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Provide(userOfToken)
		app.Public().Get("/feed", maybeWho)
	})
	r := authReq("Authorization", "Bearer expired")
	r.Target = "/feed"
	if got := srv.Do(r); got.Status != 401 || got.Get("www-authenticate") != `Bearer realm="api", error="invalid_token"` {
		t.Fatalf("an expired token is not anonymous: %d %v", got.Status, got.Header)
	}
	r = authReq("Authorization", "Bearer a b")
	r.Target = "/feed"
	if got := srv.Do(r); got.Status != 400 {
		t.Fatalf("a malformed token: %d", got.Status)
	}
}

type Viewer struct{ Name string }

func TestAProviderMayNeedTheCallerAsOptionalAsAFieldOfItsBundle(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Provide(userOfToken)
		app.Provide(func(_ context.Context, d struct{ P bites.Opt[Principal] }) (Viewer, error) {
			p, ok := d.P.Get()
			if !ok {
				return Viewer{Name: "guest"}, nil
			}
			return Viewer{Name: p.Name}, nil
		})
		app.Public().Get("/v", func(_ context.Context, in struct{ V Viewer }) (Viewer, error) { return in.V, nil })
	})
	r := authReq()
	r.Target = "/v"
	if got := srv.Do(r); got.Status != 200 || got.Text() != `{"name":"guest"}` {
		t.Fatalf("%d %s", got.Status, got.Text())
	}
	r = authReq("Authorization", "Bearer "+goodToken)
	r.Target = "/v"
	if got := srv.Do(r); got.Status != 200 || got.Text() != `{"name":"ada"}` {
		t.Fatalf("%d %s", got.Status, got.Text())
	}
}

func TestAProviderOfTheApplicationsThatWrapsErrNoCredentialIsAbsentForAnOptField(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Provide(func(_ context.Context, req bites.Request) (Principal, error) {
			if !strings.Contains(req.Header("Cookie"), "sid=good") {
				return Principal{}, fmt.Errorf("%w: %w", bites.ErrNoCredential, bites.Unauthorized("sign in first"))
			}
			return Principal{Name: "browser"}, nil
		})
		app.Public().Get("/feed", maybeWho)
		app.Public().Get("/me", whoami)
	})
	feed := authReq()
	feed.Target = "/feed"
	if r := srv.Do(feed); r.Status != 200 || r.Text() != `{"name":"anonymous"}` {
		t.Fatalf("an Opt of a Provider that finds no credential: %d %s", r.Status, r.Text())
	}
	if r := srv.Do(authReq()); r.Status != 401 || !strings.Contains(r.Text(), "sign in first") {
		t.Fatalf("a required one answers the 401: %d %s", r.Status, r.Text())
	}
	if r := srv.Do(authReq("Cookie", "sid=good")); r.Status != 200 || r.Text() != `{"name":"browser"}` {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

type revokedError struct{}

func (revokedError) Error() string                 { return "session store: row 7 revoked" }
func (revokedError) HTTPError() *bites.StatusError { return bites.Unauthorized("session revoked") }

func TestAProviderErrorTypeThatSaysItsStatusIsTheAnswerAndA401OneGetsTheChallenge(t *testing.T) {
	srv := start(t, authApp(func(app *bites.App) {
		app.Provide(func(context.Context, bites.BearerCredential) (Principal, error) {
			return Principal{}, fmt.Errorf("verify: %w", revokedError{})
		})
	}))
	r := srv.Do(authReq("Authorization", "Bearer x.y.z"))
	wantProblem(t, r, 401, `{"title":"Unauthorized","status":401,"detail":"session revoked","code":"unauthorized"}`)
	if r.Get("www-authenticate") != `Bearer realm="api", error="invalid_token"` {
		t.Fatalf("%v", r.Header)
	}
}

type tenantID struct{ ID string }

// TenantFirst asks for the tenant before the credential, so field order alone would check the
// tenant first.
type TenantFirst struct {
	T tenantID
	P Principal
}

func TestTheCredentialIsCheckedBeforeAnyOtherProviderWhateverTheFieldOrder(t *testing.T) {
	tenantRan := false
	srv := start(t, func(app *bites.App) {
		app.Provide(func(_ context.Context, d struct {
			Tenant string `header:"X-Tenant"`
		}) (tenantID, error) {
			tenantRan = true
			return tenantID{ID: d.Tenant}, nil
		})
		app.Provide(userOfToken)
		app.Public().Get("/me", func(_ context.Context, in TenantFirst) (Principal, error) { return in.P, nil })
	})
	if r := srv.Do(authReq()); r.Status != 401 || tenantRan {
		t.Fatalf("no credential and no tenant: %d %s (the tenant Provider ran: %v)", r.Status, r.Text(), tenantRan)
	}
	if r := srv.Do(authReq("Authorization", "Bearer "+goodToken)); r.Status != 400 || !strings.Contains(r.Text(), "header.X-Tenant") {
		t.Fatalf("a credential and no tenant: %d %s", r.Status, r.Text())
	}
}

// The credentials a route asks for are in the API document, with their 401 (ADR 0069).

func TestTheDocumentNamesTheSchemeOfEachCredentialARouteAsksFor(t *testing.T) {
	doc := docOf(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Provide(userOfToken)
		app.Provide(func(_ context.Context, d struct {
			Key bites.APIKeyCredential `cookie:"sid"`
		}) (Viewer, error) {
			return Viewer{}, nil
		})
		app.Public().Get("/me", whoami)
		app.Public().Get("/feed", maybeWho)
		app.Public().Get("/v", func(_ context.Context, in struct{ V Viewer }) (Viewer, error) { return in.V, nil })
	})
	for path, want := range map[string]string{
		"/me":   `[{"bearerAuth":[]}]`,
		"/feed": `[{"bearerAuth":[]},{}]`,
		"/v":    `[{"cookieAuth.sid":[]}]`,
	} {
		if got := jsonOf(dig(doc, "paths", path, "get", "security")); got != want {
			t.Errorf("%s: security %s, want %s", path, got, want)
		}
		if jsonOf(dig(doc, "paths", path, "get", "responses", "401")) != `{"$ref":"#/components/responses/Unauthorized"}` {
			t.Errorf("%s states no 401", path)
		}
	}
	if got := jsonOf(dig(doc, "components", "securitySchemes", "bearerAuth")); got != `{"scheme":"bearer","type":"http"}` {
		t.Errorf("the bearer scheme: %s", got)
	}
}

func TestAnAuthRealmOfTheOptionsIsTheRealmOfEveryChallengeAndTheDocumentsTitleIsTheFallback(t *testing.T) {
	titled := start(t, func(app *bites.App) {
		app.Provide(userOfToken)
		app.Public().Get("/me", whoami)
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "Orders", Version: "1"})
	})
	if r := titled.Do(authReq()); r.Get("www-authenticate") != `Bearer realm="Orders"` {
		t.Fatalf("the title of the API document is the realm: %v", r.Header)
	}
	given := startWith(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "Orders", Version: "1"})
		app.Provide(userOfToken)
		app.Public().Get("/me", whoami)
	}, func(o *bites.Options) { o.AuthRealm = "shop" })
	if r := given.Do(authReq()); r.Get("www-authenticate") != `Bearer realm="shop"` {
		t.Fatalf("AuthRealm wins over the title: %v", r.Header)
	}
}

func TestAnAuthRealmAQuotedStringCannotCarryIsRefusedInNewNamingTheField(t *testing.T) {
	got := inThisDir(recoverMessage(func() { bites.New(bites.Options{AuthRealm: `my "api"`}) }))
	want := `Options.AuthRealm: the realm "my "api"" has a character a quoted realm cannot carry: use printable ASCII without a double quote or a backslash`
	if !strings.HasPrefix(got, want) || !strings.Contains(got, "registered at auth_test.go:") {
		t.Fatalf("recovered %q, want %q and the line", got, want)
	}
}

func TestAProvidersErrNoCredentialOverAnOptionalCredentialStaysAbsentAndGetsTheChallengeOfNoCredential(t *testing.T) {
	provide := func(_ context.Context, d struct {
		T bites.Opt[bites.BearerCredential]
	}) (Principal, error) {
		return Principal{}, fmt.Errorf("%w: %w", bites.ErrNoCredential, bites.Unauthorized("sign in first"))
	}
	var guard bites.Guard
	srv := start(t, func(app *bites.App) {
		app.Provide(provide)
		app.Public().Get("/me", whoami)
		app.Public().Get("/maybe", maybeWho)
		app.Require(bites.AnyOf(bites.Authenticated[Principal](), bites.APIKey("X-API-Key", bites.NewSecret("k")))).Get("/either", func(context.Context, struct{}) (string, error) { return "in", nil })
		guard = app.Guard(bites.Authenticated[Principal]())
	})
	r := srv.Do(authReq()).Expect(401)
	if got := r.Get("www-authenticate"); got != `Bearer realm="api"` {
		t.Errorf("an absent credential has no error parameter (RFC 6750 3.1): %q", got)
	}
	srv.Get("/maybe").Expect(200)
	srv.Do(bitetest.Request{Method: "GET", Target: "/either", Header: map[string][]string{"X-API-Key": {"k"}}}).Expect(200)
	if err := guard.Check(context.Background(), bites.GuardRequest{}); !errors.Is(err, bites.ErrNoCredential) {
		t.Errorf("the error no longer wraps ErrNoCredential: %v", err)
	}
}

func TestABasicSchemeWithNothingAfterItIsA400AndNotAnAbsentCredential(t *testing.T) {
	srv := start(t, authApp(func(app *bites.App) {
		app.Provide(func(context.Context, bites.BasicCredential) (Principal, error) { return Principal{}, nil })
	}))
	srv.Do(authReq("Authorization", "Basic")).Expect(400)
}
