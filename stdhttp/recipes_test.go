package stdhttp_test

// The recipes the guide gives for what this package serves: pprof and expvar behind a policy, a
// reverse proxy, and an existing net/http application mounted at "/" while its routes are moved.
// Each test proves what docs/guide/observability.md, docs/guide/mounting-net-http.md and
// docs/guide/coming-from-huma.md say about it, caveats included.

import (
	"context"
	"encoding/json"
	_ "expvar"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	_ "net/http/pprof"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/stdhttp"
)

type userIn struct {
	ID int64 `path:"id"`
}

type user struct {
	ID   int64
	Name string
}

func getUser(_ context.Context, in userIn) (user, error) {
	return user{ID: in.ID, Name: "Ada"}, nil
}

// operatorsOnly is the policy of the recipes: a header stands in for a signed-in operator.
func operatorsOnly(_ context.Context, d struct {
	XOps string `header:"X-Ops"`
}) error {
	if d.XOps != "on-call" {
		return bites.Forbidden("operators only")
	}
	return nil
}

var asOperator = map[string][]string{"X-Ops": {"on-call"}}

func TestPprofAndExpvarMountedBehindAPolicyServeAnOperatorAndRefuseAnyoneElse(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		ops := app.Require(bites.Allow(operatorsOnly))
		stdhttp.Handle(ops, "/debug/pprof/", http.DefaultServeMux)
		stdhttp.Handle(ops, "GET /debug/vars", http.DefaultServeMux)
	})
	for _, target := range []string{"/debug/pprof/", "/debug/pprof/goroutine?debug=1", "/debug/vars"} {
		if r := srv.Do(bitetest.Request{Method: "GET", Target: target, Header: map[string][]string{"X-Ops": {"intern"}}}); r.Status != 403 || r.Get("content-type") != "application/problem+json" {
			t.Fatalf("%s without the policy: %d %q", target, r.Status, r.Text())
		}
	}
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/debug/pprof/"}); r.Status != 400 || !strings.Contains(r.Text(), `"location":"header.X-Ops"`) {
		t.Fatalf("without the header the policy's Input is a 400 naming it: %d %q", r.Status, r.Text())
	}
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/debug/pprof/", Header: asOperator}); r.Status != 200 || !strings.Contains(r.Text(), "Types of profiles available") {
		t.Fatalf("the pprof index: %d %.200q", r.Status, r.Text())
	}
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/debug/pprof/goroutine?debug=1", Header: asOperator}); r.Status != 200 || !strings.Contains(r.Text(), "goroutine profile:") {
		t.Fatalf("a goroutine profile: %d %.200q", r.Status, r.Text())
	}
	r := srv.Do(bitetest.Request{Method: "GET", Target: "/debug/vars", Header: asOperator})
	var vars map[string]json.RawMessage
	if r.Status != 200 || json.Unmarshal(r.Body, &vars) != nil || vars["memstats"] == nil {
		t.Fatalf("expvar: %d %.200q", r.Status, r.Text())
	}
}

func TestAReverseProxyMountedWithHandleForwardsMethodPathQueryBodyAndTheClientAddress(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		w.Header().Set("X-Upstream", "yes")
		w.WriteHeader(201)
		fmt.Fprintf(w, "%s %s?%s body=%s xff=%s", r.Method, r.URL.Path, r.URL.RawQuery, b, r.Header.Get("X-Forwarded-For"))
	}))
	t.Cleanup(upstream.Close)
	target, _ := url.Parse(upstream.URL)
	srv := start(t, func(app *bites.App) {
		stdhttp.Handle(app.Public(), "/api/", httputil.NewSingleHostReverseProxy(target))
		stdhttp.Handle(app.Public(), "/small/", httputil.NewSingleHostReverseProxy(target), bites.MaxBody(8))
	})
	r := srv.Do(bitetest.Request{Method: "POST", Target: "/api/orders?page=2", Body: []byte(`{"n":1}`)})
	want := `POST /api/orders?page=2 body={"n":1} xff=203.0.113.9`
	if r.Status != 201 || r.Text() != want || r.Get("x-upstream") != "yes" {
		t.Fatalf("%d %q %v\nwant %q", r.Status, r.Text(), r.Header, want)
	}
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/api/x"}); r.Status != 201 || r.Text() != "GET /api/x? body= xff=203.0.113.9" {
		t.Fatalf("GET: %d %q", r.Status, r.Text())
	}
	// The body is read whole before the proxy runs, so one over the route's MaxBody is a 413.
	if r := srv.Do(bitetest.Request{Method: "POST", Target: "/small/x", Body: []byte("123456789")}); r.Status != 413 {
		t.Fatalf("a body over MaxBody: %d %q", r.Status, r.Text())
	}
	// The upstream gets the body of every method that was sent one (ADR 0019).
	for _, m := range []string{"GET", "DELETE", "PUT"} {
		want := m + " /api/x? body=kept xff=203.0.113.9"
		if r := srv.Do(bitetest.Request{Method: m, Target: "/api/x", Body: []byte("kept")}); r.Status != 201 || r.Text() != want {
			t.Fatalf("%s: %d %q\nwant %q", m, r.Status, r.Text(), want)
		}
	}
}

func TestHEADOnAMountedReverseProxyKeepsTheUpstreamLength(t *testing.T) {
	big := strings.Repeat("x", 100_000)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/up/big" {
			w.Header().Set("Content-Length", strconv.Itoa(len(big)))
			io.WriteString(w, big)
			return
		}
		io.WriteString(w, "hello world")
	}))
	t.Cleanup(upstream.Close)
	target, _ := url.Parse(upstream.URL)
	srv := start(t, func(app *bites.App) { stdhttp.Handle(app.Public(), "/up/", httputil.NewSingleHostReverseProxy(target)) })
	for path, want := range map[string]string{"/up/small": "11", "/up/big": "100000"} {
		if r := srv.Do(bitetest.Request{Method: "HEAD", Target: path}); r.Status != 200 || r.Get("content-length") != want || len(r.Body) != 0 {
			t.Errorf("HEAD %s: %d %v", path, r.Status, r.Header)
		}
	}
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/up/small"}); r.Get("content-length") != "11" || r.Text() != "hello world" {
		t.Errorf("GET: %d %v %q", r.Status, r.Header, r.Body)
	}
}

func TestAReverseProxyStreamsAnUpstreamThatFlushesChunkByChunk(t *testing.T) {
	step := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		for i := range 3 {
			fmt.Fprintf(w, "part %d\n", i)
			w.(http.Flusher).Flush()
			<-step
		}
	}))
	t.Cleanup(upstream.Close)
	target, _ := url.Parse(upstream.URL)
	srv := start(t, func(app *bites.App) {
		stdhttp.Handle(app.Public(), "GET /live", httputil.NewSingleHostReverseProxy(target))
	})
	c := srv.Conn("203.0.113.9:4000")
	defer c.Close()
	c.Write([]byte("GET /live HTTP/1.1\r\nHost: t\r\n\r\n"))
	buf := make([]byte, 4096)
	got := ""
	readUntil := func(s string) {
		t.Helper()
		c.SetReadDeadline(time.Now().Add(5 * time.Second))
		for !strings.Contains(got, s) {
			n, err := c.Read(buf)
			if err != nil {
				t.Fatalf("waiting for %q: %v after %q", s, err, got)
			}
			got += string(buf[:n])
		}
	}
	readUntil("part 0")
	if !strings.Contains(got, "Transfer-Encoding: chunked") {
		t.Fatalf("the head: %q", got)
	}
	step <- struct{}{}
	readUntil("part 1") // arrives while the upstream still waits on step, so it was streamed
	step <- struct{}{}
	readUntil("part 2")
	step <- struct{}{}
	readUntil("0\r\n\r\n")
}

func TestAReverseProxyDropsTheUpstreamsTrailersAndCannotCarryAWebSocket(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") != "" {
			w.Header().Set("Upgrade", "websocket")
			w.Header().Set("Connection", "Upgrade")
			w.WriteHeader(101)
			return
		}
		w.Header().Set("Trailer", "X-Checksum")
		io.WriteString(w, "body")
		w.Header().Set("X-Checksum", "abc")
	}))
	t.Cleanup(upstream.Close)
	target, _ := url.Parse(upstream.URL)
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.ErrorLog = log.New(io.Discard, "", 0)
	srv := start(t, func(app *bites.App) { stdhttp.Handle(app.Public(), "GET /up/", proxy) })
	c := srv.Conn("203.0.113.9:4000")
	defer c.Close()
	c.Write([]byte("GET /up/t HTTP/1.1\r\nHost: t\r\nConnection: close\r\n\r\n"))
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	raw, _ := io.ReadAll(c)
	if !strings.HasPrefix(string(raw), "HTTP/1.1 200 ") || !strings.Contains(string(raw), "body") || strings.Contains(strings.ToLower(string(raw)), "x-checksum") {
		t.Fatalf("the upstream's trailer, and its Trailer field, are dropped: %q", raw)
	}
	ws := srv.Do(bitetest.Request{Method: "GET", Target: "/up/ws", Header: map[string][]string{
		"Upgrade": {"websocket"}, "Connection": {"Upgrade"}, "Sec-WebSocket-Key": {"dGhlIHNhbXBsZSBub25jZQ=="}, "Sec-WebSocket-Version": {"13"}}})
	if ws.Status != 502 {
		t.Fatalf("a WebSocket upgrade through the mounted proxy: %d %v", ws.Status, ws.Header)
	}
}

// oldMux is a net/http application that has not been moved: it is mounted at "/" behind the typed
// routes that have.
func oldMux() *http.ServeMux {
	mux := http.NewServeMux()
	say := func(who string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			fmt.Fprintf(w, "old %s id=%s body=%q", who, r.PathValue("id"), b)
		}
	}
	mux.Handle("GET /users/{id}", say("get user"))
	mux.Handle("DELETE /users/{id}", say("delete user"))
	mux.Handle("GET /users/me", say("me"))
	mux.Handle("GET /orders/{id}", say("order"))
	mux.Handle("POST /upload", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, _ := io.Copy(io.Discard, r.Body)
		fmt.Fprint(w, n)
	}))
	mux.HandleFunc("GET /export", func(w http.ResponseWriter, _ *http.Request) { w.Write(make([]byte, 40<<10)) })
	mux.HandleFunc("GET /ws", func(w http.ResponseWriter, _ *http.Request) {
		_, ok := w.(http.Hijacker)
		fmt.Fprint(w, "hijacker=", ok)
	})
	mux.HandleFunc("GET /livez", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "old livez") })
	return mux
}

func moving(t *testing.T, opts ...bites.RouteOption) *bitetest.Client {
	t.Helper()
	return start(t, func(app *bites.App) {
		app.Public().Get("/users/{id}", getUser)
		stdhttp.Handle(app.Public(), "/", oldMux(), opts...)
	})
}

func TestTypedRoutesWinOverAnOldMuxMountedAtTheRootAndTheRestFallsThroughToIt(t *testing.T) {
	c := moving(t)
	for _, tc := range []struct {
		method, target, body string
		status               int
		want                 string
	}{
		{"GET", "/users/7", "", 200, `{"id":7,"name":"Ada"}`},
		{"GET", "/orders/3", "", 200, `old order id=3 body=""`},
		// Another method on the path of a typed route is the old mux's, and it gets the body sent with it.
		{"DELETE", "/users/7", "gone", 200, `old delete user id=7 body="gone"`},
		{"GET", "/nothing", "", 404, "404 page not found\n"},
	} {
		r := c.Do(bitetest.Request{Method: tc.method, Target: tc.target, Body: []byte(tc.body)})
		if r.Status != tc.status || r.Text() != tc.want {
			t.Errorf("%s %s: %d %q, want %d %q", tc.method, tc.target, r.Status, r.Text(), tc.status, tc.want)
		}
	}
}

func TestWhatChangesForARouteStillInTheOldMuxOnceBitesOwnsTheListener(t *testing.T) {
	c := moving(t)
	// A typed pattern with a wildcard takes the literal paths the old mux has beside it.
	c.Get("/users/me").ExpectInvalid("path.id")
	// A path that is not in its normal form never reaches the old mux, which would have redirected it.
	if r := c.Do(bitetest.Request{Method: "GET", Target: "//orders/3"}); r.Status != 400 {
		t.Errorf("//orders/3: %d %q", r.Status, r.Text())
	}
	// The health paths are bites' own, whatever the old mux registered.
	if r := c.Do(bitetest.Request{Method: "GET", Target: "/livez"}); r.Status != 200 || strings.Contains(r.Text(), "old") {
		t.Errorf("/livez: %d %q", r.Status, r.Text())
	}
	// A handler cannot take the connection over, so a WebSocket in the old mux stops working.
	if r := c.Get("/ws").Expect(200); r.Text() != "hijacker=false" {
		t.Errorf("/ws: %q", r.Text())
	}
	// An answer over 32 KiB has no Content-Length.
	if r := c.Get("/export").Expect(200); r.Get("content-length") != "" || r.Get("transfer-encoding") != "chunked" || len(r.Body) != 40<<10 {
		t.Errorf("/export: %d bytes, %v", len(r.Body), r.Header)
	}
	// A method outside Methods is a 405 from bites.
	if r := c.Do(bitetest.Request{Method: "PROPFIND", Target: "/orders/3"}); r.Status != 405 {
		t.Errorf("PROPFIND: %d %q", r.Status, r.Text())
	}
}

func TestTheBodyLimitAppliesToAnOldMuxMountedAtTheRootAndMaxBodyRaisesIt(t *testing.T) {
	big := make([]byte, 1<<20+1)
	if r := moving(t).Do(bitetest.Request{Method: "POST", Target: "/upload", Body: big}); r.Status != 413 {
		t.Errorf("over the default 1 MiB: %d %q", r.Status, r.Text())
	}
	if r := moving(t, bites.MaxBody(2<<20)).Do(bitetest.Request{Method: "POST", Target: "/upload", Body: big}); r.Status != 200 || r.Text() != "1048577" {
		t.Errorf("under MaxBody: %d %q", r.Status, r.Text())
	}
}

func TestTheAppsMiddlewareRunsForAnOldMuxMountedAtTheRootToo(t *testing.T) {
	c := start(t, func(app *bites.App) {
		app.Use(bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
			if req.Header("Authorization") == "" {
				return bites.Response{}, bites.Unauthorized("sign in first")
			}
			return next.Call(ctx), nil
		}))
		app.UseEach(func(bites.RouteInfo) (bites.Middleware, error) {
			return bites.MiddlewareFunc(func(ctx context.Context, _ bites.Request, next bites.Next) (bites.Response, error) {
				res := next.Call(ctx)
				res.SetHeader("X-Each", "yes")
				return res, nil
			}), nil
		})
		stdhttp.Handle(app.Public(), "/", oldMux())
	})
	c.Get("/orders/3").Expect(401)
	r := c.Do(bitetest.Request{Method: "GET", Target: "/orders/3", Header: map[string][]string{"Authorization": {"x"}}})
	if r.Status != 200 || r.Get("x-each") != "yes" {
		t.Fatalf("%d %v %q", r.Status, r.Header, r.Text())
	}
}
