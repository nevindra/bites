package bites

import (
	"bytes"
	"context"
	"net"
	"net/netip"
	"strconv"
	"testing"
	"time"

	"github.com/nevindra/bites/internal/clock"
	"github.com/nevindra/bites/internal/memconn"
)

// The allocation rows of the security track (ADR 0025, ADR 0053 to ADR 0057), beside budget_test.go
// and measured the same way: the typed JSON POST of ADR 0003, kept alive on one in-memory
// connection, behind the middleware or Provider under test.

var readsClient = MiddlewareFunc(func(ctx context.Context, req Request, next Next) (Response, error) {
	if !req.ClientAddr().IsValid() || req.Scheme() == "" {
		panic("no client address")
	}
	return next.Call(ctx), nil
})

func TestClientAddrAndSchemeAllocateNothingBehindTrustedProxies(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	for _, tc := range []struct {
		name, extra string
		opts        []Option
	}{
		{"no trusted proxy", "X-Forwarded-For: 198.51.100.9\r\n", nil},
		{"a trusted peer, X-Forwarded-For of three", "X-Forwarded-For: 1.2.3.4, 198.51.100.9:5123, 203.0.113.1\r\nX-Forwarded-Proto: https\r\n",
			[]Option{WithTrustedProxies(TrustedProxies{Prefixes: []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}})}},
		{"a trusted peer, IPv6 in brackets", "X-Forwarded-For: [2001:db8::1]:443\r\n",
			[]Option{WithTrustedProxies(TrustedProxies{Prefixes: []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}})}},
		{"a trusted peer, a single-address header", "CF-Connecting-IP: 198.51.100.9\r\n",
			[]Option{WithTrustedProxies(TrustedProxies{Prefixes: []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}, Header: "CF-Connecting-IP"})}},
	} {
		c := memRigWith(t, tc.opts, func(a *App) { a.Use(readsClient); a.Public().Post("/users/{id}", budgetHandler) })
		got := keepAlive(t, c, postWith("/users/42?expand=true&page=3", tc.extra, typedBody), "HTTP/1.1 200 OK")
		t.Logf("%s: %v allocations per request", tc.name, got)
		if got != 2 {
			t.Errorf("%s: allocs/request = %v, want exactly 2 (ADR 0025: ClientAddr and Scheme allocate nothing)", tc.name, got)
		}
	}
}

var publicURLSink string

var readsPublicHostAndPrefix = MiddlewareFunc(func(ctx context.Context, req Request, next Next) (Response, error) {
	if req.PublicHost() == "" || req.PublicPrefix() == "" {
		panic("no public host or prefix")
	}
	return next.Call(ctx), nil
})

var readsPublicURL = MiddlewareFunc(func(ctx context.Context, req Request, next Next) (Response, error) {
	publicURLSink = req.PublicURL("/users/42")
	return next.Call(ctx), nil
})

func TestPublicHostAndPrefixAllocateNothingAndPublicURLAllocatesItsString(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	rewriters := []Option{WithTrustedProxies(TrustedProxies{
		Prefixes: []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}, ForwardedHost: true, ForwardedPrefix: true,
	})}
	forwarded := "X-Forwarded-Host: [2001:db8::1]:8443\r\nX-Forwarded-Prefix: /internal, /api/\r\nX-Forwarded-Proto: https\r\n"
	for _, tc := range []struct {
		name, extra string
		mw          Middleware
		want        float64
	}{
		{"PublicHost and PublicPrefix from a trusted peer", forwarded, readsPublicHostAndPrefix, 2},
		{"PublicURL from a trusted peer", forwarded, readsPublicURL, 3},
	} {
		c := memRigWith(t, rewriters, func(a *App) { a.Use(tc.mw); a.Public().Post("/users/{id}", budgetHandler) })
		got := keepAlive(t, c, postWith("/users/42?expand=true&page=3", tc.extra, typedBody), "HTTP/1.1 200 OK")
		t.Logf("%s: %v allocations per request", tc.name, got)
		if got != tc.want {
			t.Errorf("%s: allocs/request = %v, want exactly %v (ADR 0025: PublicHost and PublicPrefix allocate nothing, PublicURL its string)", tc.name, got, tc.want)
		}
	}
	if publicURLSink != "https://[2001:db8::1]:8443/api/users/42" {
		t.Errorf("PublicURL = %q", publicURLSink)
	}
}

func TestAHostsListCostsTheTypedRequestNothing(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	// Three dozen entries with the match last, the worst a name walks, and an address matched by a
	// prefix, which goes through netip.ParseAddr.
	var many []string
	for i := range 36 {
		many = append(many, "svc"+strconv.Itoa(i)+".example.com", "*.svc"+strconv.Itoa(i)+".example.org")
	}
	for _, tc := range []struct {
		name, host string
		hosts      []string
	}{
		{"a name, matched by the last of 73 entries", "x", append(many[:len(many):len(many)], "x")},
		{"an address with a port, matched by a prefix", "10.1.2.3:8080", append(many[:len(many):len(many)], "10.0.0.0/8")},
		{"a wildcard, matched in front of its name", "a.b.svc35.example.org", many},
	} {
		c := memRigWith(t, []Option{WithHosts(tc.hosts...)}, func(a *App) { a.Public().Post("/users/{id}", budgetHandler) })
		req := bytes.Replace(postWith("/users/42?expand=true&page=3", "", typedBody), []byte("Host: x\r\n"), []byte("Host: "+tc.host+"\r\n"), 1)
		got := keepAlive(t, c, req, "HTTP/1.1 200 OK")
		t.Logf("%s: %v allocations per request", tc.name, got)
		if got != 2 {
			t.Errorf("%s: allocs/request = %v, want exactly 2 (ADR 0119: matching the Host allocates nothing)", tc.name, got)
		}
	}
}

// memRigWith is memRig with extra options for New. The client is 203.0.113.9:4000.
func memRigWith(t *testing.T, opts []Option, register func(*App)) net.Conn {
	t.Helper()
	app := newWith(append([]Option{WithClock(clock.NewFake(time.Now())), WithLogger(quiet())}, opts...)...)

	register(app)
	ln := memconn.Listen(app.clk)
	go app.Serve(context.Background(), ln)
	t.Cleanup(func() { app.close() })
	c, err := ln.Dial(memconn.Addr{Name: "203.0.113.9:4000"})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

type budgetUser struct{ ID string }

type budgetAuthedIn struct {
	User   budgetUser
	ID     int64     `path:"id"`
	Expand Opt[bool] `query:"expand"`
	Page   int       `query:"page"`
	Body   struct {
		Name  string
		Email string
		Age   int
	}
}

func budgetAuthedHandler(_ context.Context, in budgetAuthedIn) (budgetOut, error) {
	return budgetOut{ID: in.ID, Name: in.Body.Name, Email: in.Body.Email, Age: in.Body.Age, Page: in.Page}, nil
}

// budgetOptIn is budgetAuthedIn with the user optional (ADR 0069).
type budgetOptIn struct {
	User   Opt[budgetUser]
	ID     int64     `path:"id"`
	Expand Opt[bool] `query:"expand"`
	Page   int       `query:"page"`
	Body   struct {
		Name  string
		Email string
		Age   int
	}
}

func budgetOptHandler(_ context.Context, in budgetOptIn) (budgetOut, error) {
	return budgetOut{ID: in.ID, Name: in.Body.Name, Email: in.Body.Email, Age: in.Body.Age, Page: in.Page}, nil
}

func TestTheSecurityMiddlewareAndProvidersCostWhatTheirADRsSay(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	const token = "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJhZGEifQ.c2lnbmF0dXJlLXNpZ25hdHVyZQ"
	bearer := func(_ context.Context, tok BearerCredential) (budgetUser, error) {
		if string(tok) != token {
			return budgetUser{}, Unauthorized("the token is not valid")
		}
		return budgetUser{ID: "ada"}, nil
	}
	apiKey := func(_ context.Context, d struct {
		Key APIKeyCredential `header:"X-API-Key"`
	}) (budgetUser, error) {
		if string(d.Key) != "k_live_0123456789abcdef" {
			return budgetUser{}, Unauthorized("the key is not valid")
		}
		return budgetUser{ID: "svc"}, nil
	}
	csrfMW := CSRF(CSRFOptions{Origins: []string{"https://app.example.com"}})
	const csrfTok = "q1w2e3r4t5y6u7i8o9p0a1s2d3f4g5h6j7k8l9z0x1c"
	for _, tc := range []struct {
		name, extra string
		reg         func(a *App)
		want        float64
	}{
		{"SecurityHeaders, plain HTTP", "", func(a *App) { a.Use(SecurityHeaders()); a.Public().Post("/users/{id}", budgetHandler) }, 2},
		{"SecurityHeaders, every option set (Permissions-Policy, opener, embedder and resource policies)", "", func(a *App) {
			a.Use(SecurityHeaders(SecurityHeadersOptions{CrossOriginOpenerPolicy: "same-origin-allow-popups", CrossOriginEmbedderPolicy: "credentialless", CrossOriginResourcePolicy: "cross-origin"}))
			a.Public().Post("/users/{id}", budgetHandler)
		}, 2},
		{"a Provider of a BearerCredential, a token that verifies", "Authorization: Bearer " + token + "\r\n", func(a *App) { a.Provide(bearer); a.Public().Post("/users/{id}", budgetAuthedHandler) }, 2},
		{"CSRF, a POST from the same origin", "Cookie: s=1\r\nSec-Fetch-Site: same-origin\r\n", func(a *App) { a.Use(csrfMW); a.Public().Post("/users/{id}", budgetHandler) }, 2},
		{"CSRF, a POST with the token and no Origin", "Cookie: s=1; __Host-csrf=" + csrfTok + "\r\nX-CSRF-Token: " + csrfTok + "\r\n", func(a *App) { a.Use(csrfMW); a.Public().Post("/users/{id}", budgetHandler) }, 2},
		{"a Provider of an APIKeyCredential, a key that verifies", "X-API-Key: k_live_0123456789abcdef\r\n", func(a *App) { a.Provide(apiKey); a.Public().Post("/users/{id}", budgetAuthedHandler) }, 2},
		{"Authenticated over the Bearer Provider, a token that verifies", "Authorization: Bearer " + token + "\r\n", func(a *App) {
			a.Provide(bearer)
			a.Require(Authenticated[budgetUser]()).Post("/users/{id}", budgetAuthedHandler)
		}, 2},
		{"APIKey, a key that matches", "X-API-Key: k_live_0123456789abcdef\r\n", func(a *App) {
			a.Require(APIKey("X-API-Key", NewSecret("k_live_0123456789abcdef"))).Post("/users/{id}", budgetHandler)
		}, 2},
		{"BearerToken, a token that matches", "Authorization: Bearer " + token + "\r\n", func(a *App) {
			a.Require(BearerToken(NewSecret(token))).Post("/users/{id}", budgetHandler)
		}, 2},
		{"AnyOf a Bearer token and an API key, the key, its second", "X-API-Key: k_live_0123456789abcdef\r\n", func(a *App) {
			a.Require(AnyOf(BearerToken(NewSecret(token)), APIKey("X-API-Key", NewSecret("k_live_0123456789abcdef")))).Post("/users/{id}", budgetHandler)
		}, 2},
		{"an Opt field of the Bearer Provider's value, a token that verifies", "Authorization: Bearer " + token + "\r\n", func(a *App) { a.Provide(bearer); a.Public().Post("/users/{id}", budgetOptHandler) }, 2},
		{"an Opt field of the Bearer Provider's value, no credential", "", func(a *App) { a.Provide(bearer); a.Public().Post("/users/{id}", budgetOptHandler) }, 2},
	} {
		c := memRigWith(t, nil, tc.reg)
		got := keepAlive(t, c, postWith("/users/42?expand=true&page=3", tc.extra, typedBody), "HTTP/1.1 200 OK")
		t.Logf("%s: %v allocations per request", tc.name, got)
		if got != tc.want {
			t.Errorf("%s: allocs/request = %v, want exactly %v", tc.name, got, tc.want)
		}
	}
}

type budgetCart struct {
	Items []string `json:"items"`
}

type budgetCartIn struct {
	S  Session[budgetCart]
	ID int64 `path:"id"`
}

// TestASessionCostsTheAllocationsADR0056Names measures a route that reads a session from its
// cookie, and one that also changes it with Set. The numbers ADR 0056 named before Set and Clear
// were saved after the handler (6 and 18, exactly) are held here as ceilings: the route now costs 5
// and 13, which TestARouteThatReadsOrSetsItsSessionAllocatesWhatTheSessionRouteOfADR0056Names holds
// exactly.
func TestASessionCostsTheAllocationsADR0056Names(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	var k Key
	for i := range k {
		k[i] = byte(i + 1)
	}
	// A cookie made by the same keys: the save a handler's Set causes, on a session made from nothing.
	seedApp := New(Options{})
	c, err := NewSessions[budgetCart](seedApp, SessionOptions{Keys: []Key{k}}).issue(seedApp, budgetCart{Items: []string{"tea", "milk"}})
	if err != nil {
		t.Fatal(err)
	}
	cookie := "Cookie: " + c.Name + "=" + c.Value + "\r\n"
	get := func(target string) []byte {
		return []byte("GET " + target + " HTTP/1.1\r\nHost: x\r\n" + cookie + "\r\n")
	}
	read := memRigWith(t, nil, func(a *App) {
		NewSessions[budgetCart](a, SessionOptions{Keys: []Key{k}})
		a.Public().Get("/c/{id}", func(_ context.Context, in budgetCartIn) (budgetCart, error) { v, _ := in.S.Get(); return v, nil })
	})
	gotRead := keepAlive(t, read, get("/c/1"), "HTTP/1.1 200 OK")
	saved := memRigWith(t, nil, func(a *App) {
		NewSessions[budgetCart](a, SessionOptions{Keys: []Key{k}})
		a.Public().Get("/c/{id}", func(_ context.Context, in budgetCartIn) (budgetCart, error) {
			v, _ := in.S.Get()
			in.S.Set(v)
			return v, nil
		})
	})
	gotSave := keepAlive(t, saved, get("/c/1"), "HTTP/1.1 200 OK")
	t.Logf("a session read from its cookie: %v allocations per request; read and changed with Set: %v", gotRead, gotSave)
	// ADR 0056 names 6 for a read and 18 for a read and a save, for a budgetCart of two items; they
	// are held as the most the route may cost. Read: the slab and the context, the session's state
	// with the cookie opened in it, and what decoding a budgetCart of two items allocates (the slice
	// and its two strings). Set: the encoding, the sealing and the base64 text, and the Set-Cookie
	// value the framework adds to the head after the handler.
	if gotRead > 6 {
		t.Errorf("a session read: allocs/request = %v, want at most 6", gotRead)
	}
	if gotSave > 18 {
		t.Errorf("a session read and changed with Set: allocs/request = %v, want at most 18", gotSave)
	}
}

// TestTheWholeSecurityStackOnATypedPOSTStillAllocatesTwice, with a limit.Rate in the stack, is in
// limit/budget_test.go: package limit imports this one, so a test of this package cannot use it.

func TestATypedRequestOverAPROXYProtocolConnectionStillAllocatesTwice(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	app := New(Options{Clock: clock.NewFake(time.Now()), Logger: quiet(), TrustedProxies: TrustedProxies{Prefixes: []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}}})

	app.Use(readsClient)
	app.Public().Post("/users/{id}", budgetHandler)
	ln := memconn.Listen(app.clk)
	go app.Serve(context.Background(), ln, ProxyProtocol())
	t.Cleanup(func() { app.close() })
	c, err := ln.Dial(memconn.Addr{Name: "203.0.113.9:4000"})
	if err != nil {
		t.Fatal(err)
	}
	// The header is read once, with the connection's first bytes; every request after it reads
	// the client it named through RemoteAddrPort (ADR 0058).
	c.Write([]byte("PROXY TCP4 198.51.100.9 203.0.113.1 5123 443\r\n"))
	got := keepAlive(t, c, postWith("/users/42?expand=true&page=3", "X-Forwarded-For: 1.2.3.4\r\n", typedBody), "HTTP/1.1 200 OK")
	t.Logf("a typed POST over a PROXY protocol connection: %v allocations per request", got)
	if got != 2 {
		t.Errorf("allocs/request = %v, want exactly 2 (ADR 0058: the client the header named costs nothing per request)", got)
	}
}
