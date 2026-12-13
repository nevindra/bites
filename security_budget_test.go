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
