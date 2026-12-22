package bites_test

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
)

// The tests of Options.Hosts (ADR 0119): a request whose host the app does not list is a 421,
// before any middleware, and Observers still see it.

func hostsApp(t *testing.T, hosts []string, set ...func(*bites.Options)) *bitetest.Client {
	t.Helper()
	app := newQuietApp(append([]func(*bites.Options){func(o *bites.Options) { o.Hosts = hosts }}, set...)...)
	app.Public().Get("/hello", ok[Empty])
	return bitetest.New(t, app)
}

// statusFor is the status of GET /hello sent with host as its Host header.
func statusFor(c *bitetest.Client, host string) int {
	return c.Do(bitetest.Request{Method: "GET", Target: "/hello", Header: map[string][]string{"Host": {host}}}).Status
}

// rawStatus sends the bytes of one request on a connection of its own and returns the answer.
func rawStatus(t *testing.T, c *bitetest.Client, send string) *bitetest.Response {
	t.Helper()
	conn := c.Conn("203.0.113.9:4000")
	defer conn.Close()
	if _, err := conn.Write([]byte(send)); err != nil {
		t.Fatal(err)
	}
	return c.ReadResponse(conn, false)
}

func TestARequestForAHostNotInOptionsHostsIsA421NamingTheHost(t *testing.T) {
	c := hostsApp(t, []string{"api.example.com"})
	r := c.Do(bitetest.Request{Method: "GET", Target: "/hello", Header: map[string][]string{"Host": {"attacker.example"}}}).Expect(421)
	r.ExpectHeader("Content-Type", "application/problem+json")
	if want := `"detail":"the host \"attacker.example\" is not one this app serves: Options.Hosts does not list it"`; !strings.Contains(r.Text(), want) {
		t.Fatalf("body %s, want it to hold %s", r.Text(), want)
	}
	if !strings.Contains(r.Text(), `"title":"Misdirected Request"`) {
		t.Fatalf("body %s", r.Text())
	}
}

func TestAListedHostIsServedWhateverItsCasePortOrTrailingDot(t *testing.T) {
	c := hostsApp(t, []string{"API.Example.com."})
	for _, h := range []string{"api.example.com", "API.EXAMPLE.COM", "api.example.com.", "api.example.com:8080"} {
		if s := statusFor(c, h); s != 200 {
			t.Errorf("Host %q: %d, want 200", h, s)
		}
	}
	for _, h := range []string{"example.com", "xapi.example.com", "api.example.com.evil", "api.example.com:"} {
		if s := statusFor(c, h); s != 421 {
			t.Errorf("Host %q: %d, want 421", h, s)
		}
	}
}

func TestBitetestsDefaultHostIsRefusedLikeAnyOtherAndAListedOneIsSentWithAHeader(t *testing.T) {
	c := hostsApp(t, []string{"api.example.com"})
	c.Get("/hello").Expect(421)
	c.WithHeader("Host", "api.example.com").Get("/hello").Expect(200)
}

func TestAWildcardMatchesOneOrMoreLabelsInFrontButNeverTheApex(t *testing.T) {
	c := hostsApp(t, []string{"*.example.com"})
	for _, h := range []string{"a.example.com", "a.b.example.com", "A.Example.COM:9000"} {
		if s := statusFor(c, h); s != 200 {
			t.Errorf("Host %q: %d, want 200", h, s)
		}
	}
	for _, h := range []string{"example.com", ".example.com", "aexample.com", "a.example.org",
		"..example.com", "a..example.com", "';.example.com", "a,b.example.com", "a=b.example.com"} {
		if s := statusFor(c, h); s != 421 {
			t.Errorf("Host %q: %d, want 421", h, s)
		}
	}
}

func TestAnEntryWithAPortMatchesOnlyThatPortAndOneWithoutMatchesAny(t *testing.T) {
	c := hostsApp(t, []string{"localhost:8080", "api.example.com"})
	for h, want := range map[string]int{
		"localhost:8080": 200, "localhost:08080": 200, "localhost:9090": 421, "localhost": 421,
		"api.example.com": 200, "api.example.com:1": 200,
	} {
		if s := statusFor(c, h); s != want {
			t.Errorf("Host %q: %d, want %d", h, s, want)
		}
	}
}

func TestAPrefixMatchesAnAddressInsideItAtAnyPortAndNoName(t *testing.T) {
	c := hostsApp(t, []string{"api.example.com", "10.0.0.0/8", "127.0.0.1", "localhost"})
	for h, want := range map[string]int{
		"10.1.2.3": 200, "10.1.2.3:9090": 200, "11.0.0.1": 421, "127.0.0.1:8080": 200, "127.0.0.2": 421,
		"localhost:8080": 200, "10.example.com": 421, "127.1": 421, "[::ffff:10.0.0.5]:9090": 200,
	} {
		if s := statusFor(c, h); s != want {
			t.Errorf("Host %q: %d, want %d", h, s, want)
		}
	}
}

func TestKubectlPortForwardSendsLocalhostWhichNoLoopbackPrefixMatches(t *testing.T) {
	c := hostsApp(t, []string{"127.0.0.0/8"})
	if s := statusFor(c, "localhost:8080"); s != 421 {
		t.Errorf("localhost:8080 against 127.0.0.0/8: %d, want 421", s)
	}
	if s := statusFor(c, "127.0.0.1:8080"); s != 200 {
		t.Errorf("127.0.0.1:8080 against 127.0.0.0/8: %d, want 200", s)
	}
}

func TestAnIPv6EntryMatchesTheBracketedAddressInAnySpelling(t *testing.T) {
	c := hostsApp(t, []string{"[::1]", "fd00::/8", "[2001:db8::1]:8443"})
	for h, want := range map[string]int{
		"[::1]": 200, "[0:0:0:0:0:0:0:1]:8080": 200, "[fd12::7]": 200, "[2001:db8::1]:8443": 200,
		"[2001:db8::1]": 421, "[2001:db8::2]:8443": 421, "[::2]": 421,
	} {
		if s := statusFor(c, h); s != want {
			t.Errorf("Host %q: %d, want %d", h, s, want)
		}
	}
}

func TestAnAbsoluteFormTargetAndItsHostHeaderMustBothBeListed(t *testing.T) {
	c := hostsApp(t, []string{"api.example.com"})
	for send, want := range map[string]int{
		"GET http://api.example.com/hello HTTP/1.1\r\nHost: api.example.com\r\n\r\n":  200,
		"GET http://attacker.example/hello HTTP/1.1\r\nHost: api.example.com\r\n\r\n": 421,
		"GET http://api.example.com/hello HTTP/1.1\r\nHost: attacker.example\r\n\r\n": 421,
		"GET http://api.example.com/hello HTTP/1.0\r\n\r\n":                           200,
	} {
		if r := rawStatus(t, c, send); r.Status != want {
			t.Errorf("%q: %d, want %d", send, r.Status, want)
		}
	}
}

func TestARequestWithNoHostIsRefusedWhenHostsIsSet(t *testing.T) {
	c := hostsApp(t, []string{"api.example.com"})
	r := rawStatus(t, c, "GET /hello HTTP/1.0\r\n\r\n")
	if r.Status != 421 || !strings.Contains(r.Text(), "the request names no host") {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	if r := rawStatus(t, c, "GET /hello HTTP/1.0\r\nHost:\r\n\r\n"); r.Status != 421 {
		t.Fatalf("an empty Host: %d", r.Status)
	}
	unset := hostsApp(t, nil)
	if r := rawStatus(t, unset, "GET /hello HTTP/1.0\r\n\r\n"); r.Status != 200 {
		t.Fatalf("no Hosts, no Host: %d, want 200", r.Status)
	}
}

func TestTheHealthPathsAnswerWhateverTheHost(t *testing.T) {
	c := hostsApp(t, []string{"api.example.com"})
	for _, p := range []string{"/livez", "/readyz"} {
		c.Do(bitetest.Request{Method: "GET", Target: p, Header: map[string][]string{"Host": {"10.4.0.17:8080"}}}).Expect(200)
	}
}

func TestOptionsAsteriskForAnotherHostIsA421(t *testing.T) {
	for _, observed := range []bool{false, true} {
		set := func(*bites.Options) {}
		if observed {
			set = func(o *bites.Options) { o.Observers = []bites.Observer{&statusLog{}} }
		}
		c := hostsApp(t, []string{"api.example.com"}, set)
		if r := rawStatus(t, c, "OPTIONS * HTTP/1.1\r\nHost: attacker.example\r\n\r\n"); r.Status != 421 {
			t.Errorf("observed %v: %d, want 421", observed, r.Status)
		}
		if r := rawStatus(t, c, "OPTIONS * HTTP/1.1\r\nHost: api.example.com\r\n\r\n"); r.Status != 204 {
			t.Errorf("observed %v, a listed host: %d, want 204", observed, r.Status)
		}
	}
}

// statusLog is an Observer that keeps the status of every request it saw end.
type statusLog struct {
	mu       sync.Mutex
	statuses []int
}

func (l *statusLog) Start(ctx context.Context, _ bites.Request) context.Context { return ctx }
func (l *statusLog) End(_ context.Context, _ bites.Request, out bites.Outcome) {
	l.mu.Lock()
	l.statuses = append(l.statuses, out.Status)
	l.mu.Unlock()
}

func TestA421IsSeenByTheObserversAndRunsNoMiddleware(t *testing.T) {
	obs := &statusLog{}
	var ran atomic.Int32
	app := newQuietApp(func(o *bites.Options) {
		o.Hosts = []string{"api.example.com"}
		o.Observers = []bites.Observer{obs}
	})
	app.Use(bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
		ran.Add(1)
		return next.Call(ctx), nil
	}))
	app.Public().Get("/hello", ok[Empty])
	c := bitetest.New(t, app)
	c.Get("/hello").Expect(421)
	c.WaitEnded()
	c.WithHeader("Host", "api.example.com").Get("/hello").Expect(200)
	c.WaitEnded()
	obs.mu.Lock()
	defer obs.mu.Unlock()
	if len(obs.statuses) != 2 || obs.statuses[0] != 421 || obs.statuses[1] != 200 {
		t.Fatalf("observed %v, want [421 200]", obs.statuses)
	}
	if n := ran.Load(); n != 1 {
		t.Fatalf("the middleware ran %d times, want 1: never for the 421", n)
	}
}

func TestAWebSocketHandshakeForAnotherHostIsRefusedWithA421(t *testing.T) {
	app := newQuietApp(func(o *bites.Options) { o.Hosts = []string{"chat.example.com"} })
	app.Public().WebSocket("/ws", wsHandler[struct{}, wsOut, wsMsg])
	c := bitetest.New(t, app)
	if w, r := c.WithHeader("Host", "attacker.example").TryDial("/ws"); w != nil || r.Status != 421 {
		t.Fatalf("another host: %v %d", w != nil, r.Status)
	}
	w := c.WithHeader("Host", "chat.example.com").Dial("/ws")
	w.Close(1000, "")
}

func TestAHostOverLongIsCutInTheDetail(t *testing.T) {
	c := hostsApp(t, []string{"api.example.com"})
	long := strings.Repeat("a", 2000) + ".example"
	r := c.Do(bitetest.Request{Method: "GET", Target: "/hello", Header: map[string][]string{"Host": {long}}}).Expect(421)
	if len(r.Text()) > 600 || strings.Contains(r.Text(), ".example\\\"") {
		t.Fatalf("a %d-byte answer for a %d-byte host: %s", len(r.Text()), len(long), r.Text())
	}
}

func TestTheStartUpLogListsTheHostsAsNormalised(t *testing.T) {
	var b lockedBuilder
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(&b, nil)), Hosts: []string{"API.example.com.", "*.Example.org", "10.0.0.0/8", "[::1]:8080"}})
	app.Public().Get("/hello", ok[Empty])
	bitetest.New(t, app)
	if want := `setting=hosts value="api.example.com, *.example.org, 10.0.0.0/8, [::1]:8080 (any other is a 421)" source=custom`; !strings.Contains(b.String(), want) {
		t.Fatalf("the start-up log has no %s:\n%s", want, b.String())
	}
}

func TestAnAppWithNoHostsWarnsAtStartThatPublicHostAnswersTheClientsHostAndOneWithHostsDoesNot(t *testing.T) {
	for _, tc := range []struct {
		hosts          []string
		trustProxyHost bool
		warns          bool
	}{
		{nil, false, true},
		{[]string{"api.example.com"}, false, false},
		{nil, true, false},
	} {
		var b lockedBuilder
		app := bites.New(bites.Options{
			Logger:         slog.New(slog.NewTextHandler(&b, nil)),
			Hosts:          tc.hosts,
			TrustProxyHost: tc.trustProxyHost,
		})
		app.Public().Get("/hello", ok[Empty])
		bitetest.New(t, app)
		got := strings.Contains(b.String(), "level=WARN") && strings.Contains(b.String(), "Request.PublicHost answers the Host the client sent")
		if got != tc.warns {
			t.Fatalf("Hosts %v TrustProxyHost %v: warning is %v, want %v:\n%s", tc.hosts, tc.trustProxyHost, got, tc.warns, b.String())
		}
		if tc.trustProxyHost {
			if want := `setting=hosts value="any (checked by reverse proxy)" source=custom`; !strings.Contains(b.String(), want) {
				t.Fatalf("TrustProxyHost start-up log missing %s:\n%s", want, b.String())
			}
		}
	}
}

// A first run behind a proxy that checks Host has one line to silence, so the warning names it.
func TestTheFirstRunWarningNamesTrustProxyHost(t *testing.T) {
	var b lockedBuilder
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(&b, nil))})
	app.Public().Get("/hello", ok[Empty])
	bitetest.New(t, app)
	for _, want := range []string{"Options.Hosts", "set Options.TrustProxyHost"} {
		if !strings.Contains(b.String(), want) {
			t.Fatalf("the start-up warning does not name %q:\n%s", want, b.String())
		}
	}
}

func TestTrustProxyHostBesideHostsListPanicsInNew(t *testing.T) {
	defer func() {
		v := recover()
		if v == nil {
			t.Fatal("expected panic when both TrustProxyHost and Hosts are set")
		}
		if got := fmt.Sprint(v); !strings.Contains(got, "Options.TrustProxyHost") {
			t.Fatalf("panic = %q, want Options.TrustProxyHost", got)
		}
	}()
	bites.New(bites.Options{
		Hosts:          []string{"api.example.com"},
		TrustProxyHost: true,
	})
}

// lockedBuilder is a strings.Builder a logger writes to and a test reads, under one lock.
type lockedBuilder struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuilder) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuilder) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}
