package bites_test

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/seal"
)

// The constructors of a Policy that state a credential or compose others (ADR 0054, ADR 0102):
// Authenticated, APIKey, BearerToken and AnyOf.

func tokenReq(target, tok string) bitetest.Request {
	r := bitetest.Request{Method: "GET", Target: target, Header: map[string][]string{}}
	if tok != "" {
		r.Header["Authorization"] = []string{"Bearer " + tok}
	}
	return r
}

func TestAuthenticatedAllowsARequestTheProviderAnswersAndIsTheProvidersAnswerOtherwise(t *testing.T) {
	var calls atomic.Int64
	app := newQuietApp()
	app.Provide(polBearer(&calls))
	app.Require(bites.Authenticated[polUser]()).Get("/me/{id}", polHandler)
	srv := bitetest.New(t, app)
	if r := polGet(srv, "/me/3", "bob"); r.Status != 200 || r.Text() != `"bob 3"` {
		t.Fatalf("a signed in user: %d %s", r.Status, r.Text())
	}
	if calls.Load() != 1 {
		t.Fatalf("the Provider ran %d times for a route whose policy and Input both need it, want once", calls.Load())
	}
	if r := polGet(srv, "/me/3", ""); r.Status != 401 || r.Get("WWW-Authenticate") != `Bearer realm="api"` {
		t.Fatalf("no credential: %d %v", r.Status, r.Header)
	}
	if r := polGet(srv, "/me/3", "nobody"); r.Status != 401 || !strings.Contains(r.Get("WWW-Authenticate"), "invalid_token") {
		t.Fatalf("a credential that is not good: %d %v", r.Status, r.Header)
	}
}

func TestAuthenticatedNeedsNoHandlerFieldAndStillRunsTheProviderBeforeTheInputIsDecoded(t *testing.T) {
	app := newQuietApp()
	app.Provide(polBearer(nil))
	app.Require(bites.Authenticated[polUser]()).Get("/n/{id}", func(_ context.Context, in struct {
		ID int `path:"id"`
	}) (string, error) {
		return fmt.Sprint(in.ID), nil
	})
	srv := bitetest.New(t, app)
	if r := polGet(srv, "/n/abc", ""); r.Status != 401 {
		t.Fatalf("an unauthenticated client with a bad path: %d %s", r.Status, r.Text())
	}
	if r := polGet(srv, "/n/abc", "bob"); r.Status != 400 || !strings.Contains(r.Text(), "path.id") {
		t.Fatalf("a signed in client with a bad path: %d %s", r.Status, r.Text())
	}
}

func TestAPIKeyAllowsTheKeyItIsGivenAnd401sTheRestWithTheChallenge(t *testing.T) {
	app := newQuietApp()
	app.Require(bites.APIKey("X-API-Key", bites.NewSecret("k_live_123"))).Get("/job", polPlain)
	srv := bitetest.New(t, app)
	get := func(h ...string) *bitetest.Response {
		r := bitetest.Request{Method: "GET", Target: "/job", Header: map[string][]string{}}
		for i := 0; i+1 < len(h); i += 2 {
			r.Header[h[i]] = append(r.Header[h[i]], h[i+1])
		}
		return srv.Do(r)
	}
	if r := get("x-api-key", "k_live_123"); r.Status != 200 {
		t.Fatalf("the key: %d %s", r.Status, r.Text())
	}
	for name, r := range map[string]*bitetest.Response{
		"no key":      get(),
		"another key": get("X-API-Key", "k_live_124"),
		"a prefix":    get("X-API-Key", "k_live_12"),
		"empty":       get("X-API-Key", ""),
	} {
		if r.Status != 401 || r.Get("WWW-Authenticate") != `APIKey realm="api", header="X-API-Key"` {
			t.Errorf("%s: %d %v", name, r.Status, r.Header)
		}
	}
	if r := get("X-API-Key", "k_live_123", "x-api-key", "k_live_123"); r.Status != 400 {
		t.Errorf("the header twice: %d", r.Status)
	}
	if r := get("X-API-Key", "k live"); r.Status != 401 {
		t.Errorf("a key with a space that is not the key: %d", r.Status)
	}
}

func TestAnAPIKeyGivenTwoSecretsAllowsEitherSoAKeyRotatesWithoutDowntime(t *testing.T) {
	app := newQuietApp()
	app.Require(bites.APIKey("X-API-Key", bites.NewSecret("new_key"), bites.NewSecret("old_key"))).Get("/job", polPlain)
	srv := bitetest.New(t, app)
	get := func(key string) int {
		return srv.Do(bitetest.Request{Method: "GET", Target: "/job", Header: map[string][]string{"X-API-Key": {key}}}).Status
	}
	for key, want := range map[string]int{"new_key": 200, "old_key": 200, "older_key": 401} {
		if got := get(key); got != want {
			t.Errorf("key %q: %d, want %d", key, got, want)
		}
	}
}

func TestABearerTokenGivenTwoSecretsAllowsEitherSoATokenRotatesWithoutDowntime(t *testing.T) {
	app := newQuietApp()
	app.Require(bites.BearerToken(bites.NewSecret("new.tok"), bites.NewSecret("old.tok"))).Get("/job", polPlain)
	srv := bitetest.New(t, app)
	for tok, want := range map[string]int{"new.tok": 200, "old.tok": 200, "older.tok": 401} {
		if got := srv.Do(tokenReq("/job", tok)).Status; got != want {
			t.Errorf("token %q: %d, want %d", tok, got, want)
		}
	}
}

func TestBearerTokenAllowsTheTokenItIsGivenAnd401sTheRestAndNeverWritesItAnywhere(t *testing.T) {
	const tok = "s3cr3t.t0ken"
	app := newQuietApp()
	app.Require(bites.BearerToken(bites.NewSecret(tok))).Get("/job", polPlain)
	srv := bitetest.New(t, app)
	if r := srv.Do(tokenReq("/job", tok)); r.Status != 200 {
		t.Fatalf("the token: %d %s", r.Status, r.Text())
	}
	r := srv.Do(tokenReq("/job", "other"))
	if r.Status != 401 || r.Get("WWW-Authenticate") != `Bearer realm="api", error="invalid_token"` {
		t.Fatalf("another token: %d %v", r.Status, r.Header)
	}
	if r := srv.Do(tokenReq("/job", "")); r.Status != 401 || r.Get("WWW-Authenticate") != `Bearer realm="api"` {
		t.Fatalf("no token: %d %v", r.Status, r.Header)
	}
	if r := srv.Do(tokenReq("/job", "a b")); r.Status != 400 {
		t.Fatalf("a malformed token: %d", r.Status)
	}
	for _, r := range []*bitetest.Response{srv.Do(tokenReq("/job", "other")), srv.Do(tokenReq("/job", ""))} {
		if strings.Contains(r.Text(), tok) || strings.Contains(fmt.Sprint(r.Header), tok) {
			t.Fatalf("the secret is in an answer: %v %s", r.Header, r.Text())
		}
	}
}

func TestASecretPrintsAsSecretWhateverPrintsIt(t *testing.T) {
	s := bites.NewSecret("hunter2")
	type settings struct {
		Token bites.Secret
		Key   bites.Key
	}
	st := settings{Token: s, Key: keyOf(7)}
	for name, got := range map[string]string{
		"%v":         fmt.Sprintf("%v", s),
		"%s":         fmt.Sprintf("%s", s),
		"%+v":        fmt.Sprintf("%+v", st),
		"%#v":        fmt.Sprintf("%#v", st),
		"%x":         fmt.Sprintf("%x", s),
		"%q":         fmt.Sprintf("%q", s),
		"Println":    fmt.Sprintln(s),
		"the struct": fmt.Sprint(st),
	} {
		if strings.Contains(got, "hunter2") || !strings.Contains(got, "[secret]") {
			t.Errorf("%s printed %q", name, got)
		}
	}
	if got := fmt.Sprintf("%v %x %#v", keyOf(7), keyOf(7), keyOf(7)); strings.Contains(got, "0707") || strings.Count(got, "[key]") != 3 {
		t.Errorf("a Key printed %q", got)
	}
	if s.Reveal() != "hunter2" {
		t.Errorf("Reveal = %q", s.Reveal())
	}
}

func TestAnyOfAllowsTheFirstPolicyWhoseCredentialTheRequestCarries(t *testing.T) {
	app := newQuietApp()
	app.Require(bites.AnyOf(
		bites.BearerToken(bites.NewSecret("tok")),
		bites.APIKey("X-API-Key", bites.NewSecret("key")),
	)).Get("/job", polPlain)
	srv := bitetest.New(t, app)
	do := func(h ...string) *bitetest.Response {
		r := bitetest.Request{Method: "GET", Target: "/job", Header: map[string][]string{}}
		for i := 0; i+1 < len(h); i += 2 {
			r.Header[h[i]] = append(r.Header[h[i]], h[i+1])
		}
		return srv.Do(r)
	}
	if r := do("Authorization", "Bearer tok"); r.Status != 200 {
		t.Errorf("the token: %d", r.Status)
	}
	if r := do("X-API-Key", "key"); r.Status != 200 {
		t.Errorf("the key: %d", r.Status)
	}
	// A credential that is present and wrong is the answer: it never falls back to the other.
	if r := do("Authorization", "Bearer wrong", "X-API-Key", "key"); r.Status != 401 || !strings.Contains(r.Get("WWW-Authenticate"), "invalid_token") {
		t.Errorf("a wrong token beside a good key: %d %v", r.Status, r.Header)
	}
	// With every credential absent the answer is the first one's, with the challenges of the others.
	r := do()
	got := headerValues(r, "WWW-Authenticate")
	if r.Status != 401 || strings.Join(got, " | ") != `Bearer realm="api" | APIKey realm="api", header="X-API-Key"` {
		t.Errorf("no credential: %d %q", r.Status, got)
	}
}

func TestAnyOfOfAnAuthenticatedPolicyAndATokenPassesAnAbsentCredentialOnAndAnswersABadOne(t *testing.T) {
	var calls atomic.Int64
	app := newQuietApp()
	app.Provide(func(_ context.Context, d struct {
		Key bites.APIKeyCredential `header:"X-Session"`
	}) (polUser, error) {
		calls.Add(1)
		if d.Key == "good" {
			return polUser{ID: "browser"}, nil
		}
		return polUser{}, bites.Unauthorized("the session is not valid")
	})
	app.Require(bites.AnyOf(bites.Authenticated[polUser](), bites.BearerToken(bites.NewSecret("tok")))).Get("/job", polPlain)
	srv := bitetest.New(t, app)
	do := func(h ...string) *bitetest.Response {
		r := bitetest.Request{Method: "GET", Target: "/job", Header: map[string][]string{}}
		for i := 0; i+1 < len(h); i += 2 {
			r.Header[h[i]] = append(r.Header[h[i]], h[i+1])
		}
		return srv.Do(r)
	}
	if r := do("X-Session", "good"); r.Status != 200 {
		t.Errorf("a session: %d %s", r.Status, r.Text())
	}
	if r := do("Authorization", "Bearer tok"); r.Status != 200 {
		t.Errorf("no session, a token: the session Provider's absent credential passes to the token: %d %s", r.Status, r.Text())
	}
	if r := do("X-Session", "bad", "Authorization", "Bearer tok"); r.Status != 401 || !strings.Contains(r.Text(), "the session is not valid") {
		t.Errorf("a session that is not good is the answer, not a fallback to the token: %d %s", r.Status, r.Text())
	}
	if r := do(); r.Status != 401 {
		t.Errorf("neither: %d", r.Status)
	}
}

func TestAnyOfOfASignedURLAndATokenOnOneRouteLetsEachInAndASignedLinkWorksWithoutAToken(t *testing.T) {
	sg := seal.NewSigner(keyOf(1))
	app := newQuietApp(func(o *bites.Options) { o.Hosts = []string{"test"} })
	var show bites.Route[struct {
		ID int `path:"id"`
	}]
	show = app.Require(bites.AnyOf(seal.SignedURL(sg), bites.BearerToken(bites.NewSecret("tok")))).Get("/f/{id}", func(_ context.Context, in struct {
		ID int `path:"id"`
	}) (string, error) {
		return fmt.Sprint(in.ID), nil
	})
	srv := bitetest.New(t, app)
	if r := srv.Do(tokenReq("/f/3", "tok")); r.Status != 200 {
		t.Fatalf("the token: %d %s", r.Status, r.Text())
	}
	if r := srv.Do(tokenReq("/f/3", "")); r.Status != 401 {
		t.Fatalf("no signature, no token: %d", r.Status)
	}
	link, err := sg.SignURL(show, struct {
		ID int `path:"id"`
	}{ID: 3}, signedAt.AddDate(10, 0, 0))
	if err != nil {
		t.Fatal(err)
	}
	if r := srv.Do(bitetest.Request{Method: "GET", Target: link}); r.Status != 200 {
		t.Fatalf("the signed link: %d %s", r.Status, r.Text())
	}
	// A signature that is present and wrong never falls back to the token.
	if r := srv.Do(bitetest.Request{Method: "GET", Target: link + "0", Header: map[string][]string{"Authorization": {"Bearer tok"}}}); r.Status != 403 {
		t.Fatalf("an altered link beside a good token: %d %s", r.Status, r.Text())
	}
	if got := show.URL(struct {
		ID int `path:"id"`
	}{ID: 3}); got != "/f/3" {
		t.Fatalf("the plain URL of a route a token also opens: %q", got)
	}
}

func TestAProviderOnlyAnAnyOfNeedsIsNotRunWhenAnEarlierPolicyAlreadyKnowsTheAnswerItsCredentialIsAbsent(t *testing.T) {
	app := newQuietApp()
	app.Provide(func(_ context.Context, tok bites.BearerCredential) (polUser, error) { return polUser{ID: "u"}, nil })
	app.Require(bites.AnyOf(bites.Authenticated[polUser](), bites.APIKey("X-API-Key", bites.NewSecret("k")))).Get("/job", polPlain)
	srv := bitetest.New(t, app)
	// The Bearer credential is absent: the first policy passes, and the key decides.
	r := bitetest.Request{Method: "GET", Target: "/job", Header: map[string][]string{"X-API-Key": {"k"}}}
	if got := srv.Do(r); got.Status != 200 {
		t.Fatalf("%d %s", got.Status, got.Text())
	}
	// A malformed bearer is not absent: it is the answer.
	r = bitetest.Request{Method: "GET", Target: "/job", Header: map[string][]string{"Authorization": {"Bearer a b"}, "X-API-Key": {"k"}}}
	if got := srv.Do(r); got.Status != 400 {
		t.Fatalf("a malformed Bearer token beside a good key: %d %s", got.Status, got.Text())
	}
}

func TestTheDocumentOfARouteBehindAnyOfStatesEachPoliciesCredentialAsAnAlternative(t *testing.T) {
	app := newQuietApp()
	app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
	app.Require(bites.AnyOf(bites.BearerToken(bites.NewSecret("t")), bites.APIKey("X-API-Key", bites.NewSecret("k")))).Get("/job", polPlain)
	app.Require(bites.APIKey("X-API-Key", bites.NewSecret("k"))).Get("/keyed", polPlain)
	doc, err := app.OpenAPIDocument()
	if err != nil {
		t.Fatal(err)
	}
	got := strings.ReplaceAll(string(doc), " ", "")
	for _, want := range []string{`"security":[{"bearerAuth":[]},{"apiKeyAuth":[]}]`, `"security":[{"apiKeyAuth":[]}]`, `"401"`} {
		if !strings.Contains(got, want) {
			t.Errorf("the document lacks %s:\n%s", want, got)
		}
	}
}

// keyOf is a fixed Key whose bytes are all b.
func keyOf(b byte) bites.Key {
	var k bites.Key
	for i := range k {
		k[i] = b
	}
	return k
}

var signedAt = time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)

func TestAllowPolicyWithBearerCredentialCarriesWWWAuthenticateOn401(t *testing.T) {
	app := newQuietApp()
	app.Require(bites.Allow(func(_ context.Context, tok bites.BearerCredential) error {
		if tok == "ok" {
			return nil
		}
		return bites.Unauthorized("bad token")
	})).Get("/secret", polPlain)
	srv := bitetest.New(t, app)
	r := srv.Do(bitetest.Request{Method: "GET", Target: "/secret"})
	if r.Status != 401 || !strings.Contains(r.Get("WWW-Authenticate"), "Bearer") {
		t.Fatalf("missing bearer: status %d header %v body %s", r.Status, r.Header, r.Text())
	}
	r2 := srv.Do(bitetest.Request{Method: "GET", Target: "/secret", Header: map[string][]string{"Authorization": {"Bearer wrong"}}})
	if r2.Status != 401 || !strings.Contains(r2.Get("WWW-Authenticate"), "invalid_token") {
		t.Fatalf("wrong bearer: status %d header %v body %s", r2.Status, r2.Header, r2.Text())
	}
	r3 := srv.Do(bitetest.Request{Method: "GET", Target: "/secret", Header: map[string][]string{"Authorization": {"Bearer ok"}}})
	if r3.Status != 200 {
		t.Fatalf("good bearer: status %d body %s", r3.Status, r3.Text())
	}
}

func TestSignedURLRefusesProviderQueryNamedExpiresOrSig(t *testing.T) {
	sg := seal.NewSigner(keyOf(2))
	app := newQuietApp(func(o *bites.Options) { o.Hosts = []string{"test"} })
	type expVal struct{ V string }
	app.Provide(func(_ context.Context, q struct {
		Expires string `query:"expires"`
	}) (expVal, error) {
		return expVal{V: q.Expires}, nil
	})
	app.Require(seal.SignedURL(sg)).Get("/dl", func(_ context.Context, _ struct {
		E expVal
	}) (bites.Events[string], error) {
		return bites.Events[string]{}, nil
	})
	err := app.Check()
	if err == nil || !strings.Contains(err.Error(), "expires") {
		t.Fatalf("expected SignedURL + Provider query conflict, got %v", err)
	}
}

func TestAnyOfEvaluatesLaterAlternativesLazilyWithoutRunningTheirProvidersOrHeaderDecoders(t *testing.T) {
	var alt2Calls atomic.Int64
	type alt2User struct{ ID string }
	app := newQuietApp()
	app.Provide(func(_ context.Context, d struct {
		Key   bites.APIKeyCredential `header:"X-Alt2-Key"`
		Count int                    `header:"X-Alt2-Count"`
	}) (alt2User, error) {
		alt2Calls.Add(1)
		if d.Key == "k2" {
			return alt2User{ID: "alt2"}, nil
		}
		return alt2User{}, bites.Unauthorized("bad alt2")
	})
	app.Require(bites.AnyOf(
		bites.BearerToken(bites.NewSecret("tok1")),
		bites.Authenticated[alt2User](),
	)).Get("/lazy", polPlain)
	srv := bitetest.New(t, app)
	// Alternative 1 matches: Alternative 2's Provider and its X-Alt2-Count int header decoder
	// must never run (even though X-Alt2-Count is missing/invalid).
	r := srv.Do(bitetest.Request{
		Method: "GET",
		Target: "/lazy",
		Header: map[string][]string{"Authorization": {"Bearer tok1"}, "X-Alt2-Count": {"not-an-int"}},
	})
	if r.Status != 200 {
		t.Fatalf("alt1 should succeed without decoding alt2 headers: %d %s", r.Status, r.Text())
	}
	if n := alt2Calls.Load(); n != 0 {
		t.Fatalf("alt2 Provider ran %d times when alt1 already succeeded", n)
	}
	// When Alternative 1's credential is absent, Alternative 2 runs normally.
	r2 := srv.Do(bitetest.Request{
		Method: "GET",
		Target: "/lazy",
		Header: map[string][]string{"X-Alt2-Key": {"k2"}, "X-Alt2-Count": {"3"}},
	})
	if r2.Status != 200 || alt2Calls.Load() != 1 {
		t.Fatalf("alt2 fallback: status=%d calls=%d body=%s", r2.Status, alt2Calls.Load(), r2.Text())
	}
}

func TestAnyOfRefusesTwoProviderPoliciesReadingTheSameRequiredCredential(t *testing.T) {
	type userA struct{ ID string }
	type userB struct{ ID string }
	app := newQuietApp()
	app.Provide(func(_ context.Context, _ bites.BearerCredential) (userA, error) { return userA{ID: "a"}, nil })
	app.Provide(func(_ context.Context, _ bites.BearerCredential) (userB, error) { return userB{ID: "b"}, nil })
	app.Require(bites.AnyOf(bites.Authenticated[userA](), bites.Authenticated[userB]())).Get("/dup", polPlain)
	err := app.Check()
	if err == nil || !strings.Contains(err.Error(), "bearer scheme") {
		t.Fatalf("expected duplicate provider credential refusal in AnyOf, got %v", err)
	}
}

func TestAnyOfStillMaterializesOptInputProviderWhenEarlierAlternativeWins(t *testing.T) {
	type optUser struct{ ID string }
	app := newQuietApp()
	app.Provide(func(_ context.Context, d struct {
		Key bites.APIKeyCredential `header:"X-User-Key"`
	}) (optUser, error) {
		if d.Key == "u1" {
			return optUser{ID: "alice"}, nil
		}
		return optUser{}, bites.Unauthorized("bad")
	})
	app.Require(bites.AnyOf(
		bites.BearerToken(bites.NewSecret("tok")),
		bites.Authenticated[optUser](),
	)).Get("/me", func(_ context.Context, in struct {
		User bites.Opt[optUser]
	}) (string, error) {
		if u, ok := in.User.Get(); ok {
			return u.ID, nil
		}
		return "none", nil
	})
	srv := bitetest.New(t, app)
	// Bearer only -> Opt[optUser] is unset.
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/me", Header: map[string][]string{"Authorization": {"Bearer tok"}}}); r.Status != 200 || r.Text() != `"none"` {
		t.Fatalf("bearer only: %d %s", r.Status, r.Text())
	}
	// Bearer + X-User-Key -> Alt 1 wins, Opt[optUser] still materialized for handler.
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/me", Header: map[string][]string{"Authorization": {"Bearer tok"}, "X-User-Key": {"u1"}}}); r.Status != 200 || r.Text() != `"alice"` {
		t.Fatalf("bearer + user key: %d %s", r.Status, r.Text())
	}
}
