package bites_test

import (
	"context"
	"crypto/x509"
	"errors"
	"log/slog"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/observe"
)

// The scenarios of ADR 0121: a Guard is a Policy compiled at Registration and checked against a
// request that did not come through an HTTP route, so a gRPC call is decided by the same policies
// and Providers as an HTTP request.

// guardApp is an app with the Provider of polUser from a Bearer token, checked, and the Guard of p.
func guardApp(t *testing.T, o bites.Options, p bites.Policy, more ...bites.Policy) bites.Guard {
	t.Helper()
	if o.Clock == nil {
		o.Clock = bitetest.NewClock()
	}
	a := bites.New(o)
	a.Provide(polBearer(nil))
	g := a.Guard(p, more...)
	if err := a.Check(); err != nil {
		t.Fatal(err)
	}
	return g
}

func bearer(tok string) bites.Header { return bites.Header{"authorization": {"Bearer " + tok}} }

func guardErr(t *testing.T, err error) *bites.GuardError {
	t.Helper()
	var ge *bites.GuardError
	if !errors.As(err, &ge) {
		t.Fatalf("Check returned %v, want a *bites.GuardError", err)
	}
	return ge
}

func TestAGuardDecidesACallWithTheAppsProvidersAndPolicies(t *testing.T) {
	g := guardApp(t, bites.Options{}, bites.Authenticated[polUser]())
	ctx := context.Background()

	t.Run("a call whose Bearer token the Provider accepts is allowed", func(t *testing.T) {
		if err := g.Check(ctx, bites.GuardRequest{Path: "/orders.Orders/Get", Header: bearer("bob")}); err != nil {
			t.Fatalf("Check = %v, want nil", err)
		}
	})
	t.Run("a call with no credential is a 401 that wraps ErrNoCredential", func(t *testing.T) {
		ge := guardErr(t, g.Check(ctx, bites.GuardRequest{Path: "/orders.Orders/Get"}))
		if ge.Status != 401 || !errors.Is(ge, bites.ErrNoCredential) {
			t.Fatalf("got status %d, ErrNoCredential %v; want 401 and true", ge.Status, errors.Is(ge, bites.ErrNoCredential))
		}
	})
	t.Run("a call with a token the Provider refuses is a 401 with the Provider's message", func(t *testing.T) {
		ge := guardErr(t, g.Check(ctx, bites.GuardRequest{Header: bearer("eve")}))
		if ge.Status != 401 || ge.Message != "the Bearer token is not valid" || errors.Is(ge, bites.ErrNoCredential) {
			t.Fatalf("got %d %q", ge.Status, ge.Message)
		}
	})
}

func TestAGuardsPolicyThatSaysNoIsA403NamingThePolicy(t *testing.T) {
	adminOnly := bites.Allow(func(_ context.Context, u polUser) error {
		if !u.Admin {
			return bites.Forbidden("only an admin may cancel an order").WithCode("not_admin")
		}
		return nil
	})
	g := guardApp(t, bites.Options{}, adminOnly)
	if err := g.Check(context.Background(), bites.GuardRequest{Header: bearer("ada")}); err != nil {
		t.Fatalf("the admin: Check = %v, want nil", err)
	}
	ge := guardErr(t, g.Check(context.Background(), bites.GuardRequest{Header: bearer("bob")}))
	if ge.Status != 403 || ge.Message != "only an admin may cancel an order" || ge.Code != "not_admin" {
		t.Fatalf("got %d %q %q", ge.Status, ge.Message, ge.Code)
	}
	if !strings.HasPrefix(ge.Policy, "bites_test.TestAGuardsPolicyThatSaysNoIsA403NamingThePolicy.func1 (at guard_test.go:") {
		t.Fatalf("Policy = %q", ge.Policy)
	}
}

func TestAGuardRunsEveryPolicyInOrderAndAnyOf(t *testing.T) {
	key := bites.NewSecret("k-123")
	g := guardApp(t, bites.Options{}, bites.AnyOf(bites.APIKey("X-API-Key", key), bites.Authenticated[polUser]()))
	ctx := context.Background()
	if err := g.Check(ctx, bites.GuardRequest{Header: bites.Header{"x-api-key": {"k-123"}}}); err != nil {
		t.Fatalf("the key: %v", err)
	}
	if err := g.Check(ctx, bites.GuardRequest{Header: bearer("bob")}); err != nil {
		t.Fatalf("the token: %v", err)
	}
	ge := guardErr(t, g.Check(ctx, bites.GuardRequest{}))
	if ge.Status != 401 || !errors.Is(ge, bites.ErrNoCredential) {
		t.Fatalf("neither: got %d", ge.Status)
	}
	ge = guardErr(t, g.Check(ctx, bites.GuardRequest{Header: bites.Header{"x-api-key": {"wrong"}}}))
	if ge.Status != 401 || ge.Message != "the API key is not valid" {
		t.Fatalf("a wrong key: got %d %q", ge.Status, ge.Message)
	}
}

func TestAGuardReadsBasicCredentials(t *testing.T) {
	a := bites.New(bites.Options{Clock: bitetest.NewClock()})
	a.Provide(func(_ context.Context, c bites.BasicCredential) (polUser, error) {
		if c.User == "ada" && c.Password == "pw" {
			return polUser{ID: "ada"}, nil
		}
		return polUser{}, bites.Unauthorized("wrong password")
	})
	g := a.Guard(bites.Authenticated[polUser]())
	if err := a.Check(); err != nil {
		t.Fatal(err)
	}
	if err := g.Check(context.Background(), bites.GuardRequest{Header: bites.Header{"Authorization": {"Basic YWRhOnB3"}}}); err != nil {
		t.Fatalf("Check = %v", err)
	}
}

func TestAGuardsPolicySeesTheRequestThroughTheRequestView(t *testing.T) {
	type seen struct {
		method, path, query, host, auth, cookie, scheme, id, publicURL string
		headers                                                        int
		remote                                                         netip.AddrPort
		client                                                         netip.Addr
		chains                                                         int
		attrs                                                          int
	}
	var got seen
	var kept bites.Request
	chain := [][]*x509.Certificate{{&x509.Certificate{}}}
	look := bites.Allow(func(_ context.Context, r bites.Request) error {
		kept = r
		c, _ := r.Cookie("sid")
		r.SetRequestID("req-7")
		observe.SetTrace(r, observe.Trace{})
		r.AddLogAttrs(slog.String("k", "v"))
		n := 0
		for range r.Headers() {
			n++
		}
		got = seen{r.Method(), r.Path(), r.RawQuery(), r.Host(), r.Header("Authorization"), c, r.Scheme(), r.RequestID(), r.PublicURL("/x"), n, r.RemoteAddr(), r.ClientAddr(), len(r.VerifiedChains()), len(r.AppendLogAttrs(nil))}
		return nil
	})
	g := guardApp(t, bites.Options{TrustedProxies: bites.TrustedProxies{Prefixes: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}}}, look)
	peer := netip.MustParseAddrPort("10.1.2.3:4567")
	err := g.Check(context.Background(), bites.GuardRequest{
		Path:           "/orders.Orders/Get",
		Header:         bites.Header{"authorization": {"Bearer bob"}, "cookie": {"sid=s1"}, "host": {"api.example"}, "x-forwarded-for": {"203.0.113.9"}},
		Peer:           peer,
		TLS:            true,
		VerifiedChains: chain,
	})
	if err != nil {
		t.Fatal(err)
	}
	want := seen{"POST", "/orders.Orders/Get", "", "api.example", "Bearer bob", "s1", "https", "req-7", "https://api.example/x", 4, peer, netip.MustParseAddr("203.0.113.9"), 1, 1}
	if got != want {
		t.Fatalf("\n got  %+v\n want %+v", got, want)
	}
	if kept.RemoteAddr().IsValid() || kept.RequestID() != "" || kept.VerifiedChains() != nil || kept.Scheme() != "" {
		t.Fatal("a Request kept past Check still reads its connection")
	}
}

func TestAGuardRefusesAHeaderThatWouldForgeALine(t *testing.T) {
	g := guardApp(t, bites.Options{}, bites.Authenticated[polUser]())
	for name, h := range map[string]bites.Header{
		"a value with a line break":  {"x-note": {"a\r\nAuthorization: Bearer ada"}},
		"a value with a NUL":         {"x-note": {"a\x00"}},
		"a value with a control":     {"x-note": {"a\x01b"}},
		"a value with a DEL":         {"x-note": {"a\x7fb"}},
		"a name that is not a token": {"bad name": {"v"}},
	} {
		t.Run(name, func(t *testing.T) {
			ge := guardErr(t, g.Check(context.Background(), bites.GuardRequest{Header: h}))
			if ge.Status != 400 {
				t.Fatalf("status %d, want 400", ge.Status)
			}
		})
	}
}

func TestAGuardReadsAHeaderValueWithATab(t *testing.T) {
	g := guardApp(t, bites.Options{}, bites.Authenticated[polUser]())
	h := bearer("bob")
	h["x-note"] = []string{"a\tb"}
	if err := g.Check(context.Background(), bites.GuardRequest{Header: h}); err != nil {
		t.Fatal(err)
	}
}

func TestAGuardResolvesAnErrorAsAnHTTPRouteWould(t *testing.T) {
	errDown := errors.New("the token store is down")
	errMapped := errors.New("rate limited by the partner")
	fail := func(err error) bites.Policy {
		return bites.Allow(func(context.Context, struct{}) error { return err })
	}
	o := bites.Options{ErrorMapper: func(err error) *bites.StatusError {
		if errors.Is(err, errMapped) {
			return bites.TooManyRequests("slow down")
		}
		return nil
	}}
	t.Run("an error with no status is a 500 with no message, the cause kept in Err", func(t *testing.T) {
		ge := guardErr(t, guardApp(t, o, fail(errDown)).Check(context.Background(), bites.GuardRequest{}))
		if ge.Status != 500 || ge.Message != "" || !errors.Is(ge, errDown) {
			t.Fatalf("got %d %q", ge.Status, ge.Message)
		}
	})
	t.Run("an InternalServerError's text is for the log and is not the Message", func(t *testing.T) {
		ge := guardErr(t, guardApp(t, o, fail(bites.InternalServerError("table users_secret is gone"))).Check(context.Background(), bites.GuardRequest{}))
		if ge.Status != 500 || ge.Message != "" || !strings.Contains(ge.Error(), "users_secret") {
			t.Fatalf("got %d %q, Error %q", ge.Status, ge.Message, ge.Error())
		}
	})
	t.Run("an error the app's ErrorMapper maps has the mapped status", func(t *testing.T) {
		ge := guardErr(t, guardApp(t, o, fail(errMapped)).Check(context.Background(), bites.GuardRequest{}))
		if ge.Status != 429 || ge.Message != "slow down" {
			t.Fatalf("got %d %q", ge.Status, ge.Message)
		}
	})
	t.Run("a located input error is a 400 listing the field", func(t *testing.T) {
		ge := guardErr(t, guardApp(t, o, fail(bites.InvalidAt("header.x-tenant", "must name a tenant"))).Check(context.Background(), bites.GuardRequest{}))
		if ge.Status != 400 || len(ge.Fields) != 1 || ge.Fields[0] != (bites.FieldError{Location: "header.x-tenant", Message: "must name a tenant"}) {
			t.Fatalf("got %d %+v", ge.Status, ge.Fields)
		}
	})
}

func TestAGuardThatIsNotCompiledNeverAllows(t *testing.T) {
	mustPanic := func(t *testing.T, want string, f func()) {
		t.Helper()
		defer func() {
			v := recover()
			if v == nil || !strings.Contains(v.(string), want) {
				t.Fatalf("panic %v, want one containing %q", v, want)
			}
		}()
		f()
	}
	t.Run("the zero Guard panics", func(t *testing.T) {
		mustPanic(t, "the zero Guard", func() { _ = bites.Guard{}.Check(context.Background(), bites.GuardRequest{}) })
	})
	t.Run("a Guard checked before app.Check panics", func(t *testing.T) {
		a := bites.New()
		g := a.Guard(bites.BearerToken(bites.NewSecret("t")))
		mustPanic(t, "before app.Check", func() { _ = g.Check(context.Background(), bites.GuardRequest{}) })
	})
	t.Run("a Guard app.Check refused panics", func(t *testing.T) {
		a := bites.New()
		g := a.Guard(bites.Authenticated[polUser]())
		if a.Check() == nil {
			t.Fatal("Check accepted a policy whose type nothing provides")
		}
		mustPanic(t, "a Guard that app.Check refused", func() { _ = g.Check(context.Background(), bites.GuardRequest{}) })
	})
}

func TestAGuardLeavesTheAPIDocumentAndTheHTTPRoutesAsTheyWere(t *testing.T) {
	a := bites.New(bites.Options{Clock: bitetest.NewClock()})
	a.Provide(polBearer(nil))
	a.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
	before, err := func() ([]byte, error) {
		b := bites.New(bites.Options{Clock: bitetest.NewClock()})
		b.Provide(polBearer(nil))
		b.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		return b.OpenAPIDocument()
	}()
	if err != nil {
		t.Fatal(err)
	}
	a.Guard(bites.Authenticated[polUser]())
	after, err := a.OpenAPIDocument()
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatalf("the Guard changed the API document:\n%s\n%s", before, after)
	}
}

func TestGuardResolveReturnsTheProvidedValueOnceAndSupportsOptUnderAnyOf(t *testing.T) {
	var calls atomic.Int64
	a := bites.New(bites.Options{Clock: bitetest.NewClock()})
	a.Provide(polBearer(&calls))
	g := a.Guard(bites.Allow(func(_ context.Context, u polUser) error {
		if !u.Admin {
			return bites.Forbidden("admins only")
		}
		return nil
	}))
	anyG := a.Guard(bites.AnyOf(bites.Authenticated[polUser](), bites.APIKey("X-API-Key", bites.NewSecret("k"))))
	if err := a.Check(); err != nil {
		t.Fatal(err)
	}

	u, err := g.Resolve[polUser](context.Background(), bites.GuardRequest{
		Header: bites.Header{"Authorization": {"Bearer ada"}},
	})
	if err != nil {
		t.Fatalf("Resolve failed: %v", err)
	}
	if u.ID != "ada" || !u.Admin || calls.Load() != 1 {
		t.Fatalf("got %+v calls=%d, want ada/admin calls=1", u, calls.Load())
	}

	// Denied request returns zero value and GuardError.
	if _, err := g.Resolve[polUser](context.Background(), bites.GuardRequest{
		Header: bites.Header{"Authorization": {"Bearer bob"}},
	}); err == nil {
		t.Fatal("expected 403 error for bob")
	}

	// Opt[polUser] under AnyOf: present when Bearer succeeded, absent when APIKey succeeded.
	ou, err := anyG.Resolve[bites.Opt[polUser]](context.Background(), bites.GuardRequest{
		Header: bites.Header{"Authorization": {"Bearer bob"}},
	})
	if v, ok := ou.Get(); err != nil || !ok || v.ID != "bob" {
		t.Fatalf("AnyOf Bearer branch: got %+v err=%v", ou, err)
	}
	ou2, err := anyG.Resolve[bites.Opt[polUser]](context.Background(), bites.GuardRequest{
		Header: bites.Header{"X-API-Key": {"k"}},
	})
	if _, ok := ou2.Get(); err != nil || ok {
		t.Fatalf("AnyOf APIKey branch: got %+v err=%v, want unset Opt", ou2, err)
	}

	// Asking for a type the Guard's policies do not provide panics clearly.
	defer func() {
		v := recover()
		if v == nil || !strings.Contains(v.(string), "the Guard's policies do not provide") {
			t.Fatalf("panic = %v, want clear missing-type message", v)
		}
	}()
	_, _ = g.Resolve[Empty](context.Background(), bites.GuardRequest{})
}
