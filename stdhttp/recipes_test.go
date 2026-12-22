package stdhttp_test

// The recipes the guide gives for what a Gin, Echo or Fiber user looks for and bites serves
// through this package: pprof and expvar behind a policy, a reverse proxy, and HTTP/2 with TLS
// from a net/http server. Each test proves what docs/guide/observability.md,
// docs/guide/mounting-net-http.md and docs/guide/deploying.md say about it, caveats included.

import (
	"context"
	"encoding/json"
	_ "expvar"
	"fmt"
	"io"
	"log"
	"net"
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
	"github.com/nevindra/bites/internal/servehook"
	"github.com/nevindra/bites/middleware"
	"github.com/nevindra/bites/stdhttp"
)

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
	// A body on GET, HEAD and DELETE is not read by a mount, so the upstream gets none.
	if r := srv.Do(bitetest.Request{Method: "DELETE", Target: "/api/x", Body: []byte("gone")}); r.Status != 201 || r.Text() != "DELETE /api/x? body= xff=203.0.113.9" {
		t.Fatalf("DELETE: %d %q", r.Status, r.Text())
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

func TestAnAppServedByANetHTTPServerWithTLSAndHTTP2AnswersOverHTTP2ButSeesSchemeHTTP(t *testing.T) {
	app := quietApp()
	var scheme, link string
	app.Use(bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
		scheme, link = req.Scheme(), req.PublicURL("/users/8")
		return next.Call(ctx), nil
	}))
	app.Use(middleware.SecurityHeaders())
	app.Use(middleware.CSRF(middleware.CSRFOptions{Origins: []string{"https://app.example.com"}}))
	app.Public().Get("/users/{id}", getUser)
	type msg struct{ Text string }
	app.Public().WebSocket("/ws", func(_ context.Context, _ struct{}, s *bites.Socket[msg]) (bites.Inbox[msg], error) {
		return bites.Inbox[msg]{}, nil
	})
	srv := httptest.NewUnstartedServer(stdhttp.Handler(app))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(func() { srv.Close(); servehook.Close(app) })

	res, err := srv.Client().Get(srv.URL + "/users/7")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.Proto != "HTTP/2.0" || res.TLS == nil || res.StatusCode != 200 || string(b) != `{"id":7,"name":"Ada"}` {
		t.Fatalf("%s tls=%v %d %q", res.Proto, res.TLS != nil, res.StatusCode, b)
	}
	if scheme != "http" || link != "http://"+strings.TrimPrefix(srv.URL, "https://")+"/users/8" {
		t.Fatalf("the app saw Scheme %q and built the link %q", scheme, link)
	}
	if sc := res.Header.Get("Set-Cookie"); !strings.HasPrefix(sc, "__Host-csrf=") || !strings.Contains(sc, "; Secure") {
		t.Fatalf("a cookie's Secure does not depend on the scheme: %q", sc)
	}
	if res.Header.Get("Strict-Transport-Security") != "" || res.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("SecurityHeaders sends its headers but no HSTS, since the scheme is http: %v", res.Header)
	}

	// A request over HTTP/2 cannot carry Upgrade, and Go's server leaves extended CONNECT
	// (RFC 8441) off, so a WebSocket client opens an HTTP/1.1 connection to the same server (Go's
	// client does it by itself for a request with Connection: Upgrade), whose ResponseWriter
	// hijacks: the upgrade works there.
	req, _ := http.NewRequest("GET", srv.URL+"/ws", nil)
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	req.Header.Set("Sec-WebSocket-Version", "13")
	ws, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Body.Close()
	if ws.Proto != "HTTP/1.1" || ws.StatusCode != 101 || ws.Header.Get("Sec-WebSocket-Accept") != "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=" {
		t.Fatalf("a WebSocket upgrade to the same TLS server: %s %d %v", ws.Proto, ws.StatusCode, ws.Header)
	}
}

func TestHSTSSetByTheNetHTTPWrapperReachesTheClientBesideTheAppsHeaders(t *testing.T) {
	app := quietApp()
	app.Use(middleware.SecurityHeaders())
	app.Public().Get("/users/{id}", getUser)
	h := stdhttp.Handler(app)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS != nil {
			w.Header().Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		h.ServeHTTP(w, r)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(func() { srv.Close(); servehook.Close(app) })

	res, err := srv.Client().Get(srv.URL + "/users/7")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 200 || res.Header.Get("Strict-Transport-Security") != "max-age=31536000; includeSubDomains" || res.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("%d %v", res.StatusCode, res.Header)
	}
}

func TestAnAppServedThroughHandlerStopsWhenTheContextOfItsOwnListenerEnds(t *testing.T) {
	app := quietApp()
	app.Public().Get("/users/{id}", getUser)
	h := stdhttp.Handler(app)
	ctx, cancel := context.WithCancel(context.Background())
	ln, err := net.Listen("tcp", "127.0.0.1:0") // the internal port: probes, metrics
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- app.Serve(ctx, ln) }()
	for i := 0; ; i++ { // the app's own listener is serving before its context ends
		if res, err := http.Get("http://" + ln.Addr().String() + "/livez"); err == nil {
			res.Body.Close()
			break
		}
		if i == 100 {
			t.Fatal("the app's listener never answered /livez")
		}
		time.Sleep(10 * time.Millisecond)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/users/7", nil))
	if rec.Code != 200 {
		t.Fatalf("before: %d %q", rec.Code, rec.Body.String())
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("ListenAndServe did not return")
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/users/7", nil))
	if rec.Code != 503 || rec.Header().Get("Content-Type") != "application/problem+json" {
		t.Fatalf("after the drain, the Handler: %d %q", rec.Code, rec.Body.String())
	}
}
