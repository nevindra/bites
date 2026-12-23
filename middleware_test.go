package bites_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/netip"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/observe"
)

// trail records the order middleware ran in, safe across the connections' goroutines.
type trail struct {
	mu sync.Mutex
	s  []string
}

func (t *trail) add(s string) {
	t.mu.Lock()
	t.s = append(t.s, s)
	t.mu.Unlock()
}

func (t *trail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.Join(t.s, " ")
}

// tag is a middleware that records "name>" going in and "<name" coming out.
func (t *trail) tag(name string) bites.Middleware {
	return bites.MiddlewareFunc(func(ctx context.Context, _ bites.Request, next bites.Next) (bites.Response, error) {
		t.add(name + ">")
		res := next.Call(ctx)
		t.add("<" + name)
		return res, nil
	})
}

func TestAppMiddlewareSees404And405AndAPreflightBeforeRouting(t *testing.T) {
	var tr trail
	seen := bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
		res := next.Call(ctx)
		tr.add(fmt.Sprintf("%s %s %d", req.Method(), req.Path(), res.Status()))
		return res, nil
	})
	preflight := bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
		if req.Method() == "OPTIONS" && req.Header("Access-Control-Request-Method") != "" {
			res := bites.NewResponse(204)
			res.AddHeader("Access-Control-Allow-Origin", "*")
			return res, nil
		}
		return next.Call(ctx), nil
	})
	srv := start(t, func(app *bites.App) {
		app.Public().Get("/users/{id}", getUser)
		app.Use(seen, preflight) // after the route on purpose: app-level Use is exempt (ADR 0048)
	})
	wantProblem(t, srv.Do(req("GET", "/nope")), 404, `{"title":"Not Found","status":404}`)
	wantProblem(t, srv.Do(req("POST", "/users/1")), 405, `{"title":"Method Not Allowed","status":405}`)
	r := srv.Do(bitetest.Request{Method: "OPTIONS", Target: "/users/1", Header: map[string][]string{"Access-Control-Request-Method": {"GET"}, "Origin": {"https://a.example"}}})
	if r.Status != 204 || r.Get("access-control-allow-origin") != "*" {
		t.Fatalf("preflight: %d %v", r.Status, r.Header)
	}
	if r := srv.Do(req("GET", "/users/7")); r.Status != 200 {
		t.Fatalf("a matched route still works: %d %s", r.Status, r.Text())
	}
	want := "GET /nope 404 POST /users/1 405 OPTIONS /users/1 204 GET /users/7 200"
	if got := tr.String(); got != want {
		t.Fatalf("seen:\n got  %s\n want %s", got, want)
	}
}

func TestMiddlewareRunsAppThenOuterGroupThenInnerGroupThenRouteAndBackOut(t *testing.T) {
	var tr trail
	srv := start(t, func(app *bites.App) {
		app.Use(tr.tag("app1"), tr.tag("app2"))
		outer := app.Public().Group("/api")
		outer.Use(tr.tag("outer1"), tr.tag("outer2"))
		inner := outer.Group("/v1")
		inner.Use(tr.tag("inner"))
		inner.Get("/users/{id}", getUser, bites.Use(tr.tag("route")))
		inner.Get("/plain/{id}", getUser)
	})
	if r := srv.Do(req("GET", "/api/v1/users/1")); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	want := "app1> app2> outer1> outer2> inner> route> <route <inner <outer2 <outer1 <app2 <app1"
	if got := tr.String(); got != want {
		t.Fatalf("order:\n got  %s\n want %s", got, want)
	}
	tr = trail{}
	srv.Do(req("GET", "/api/v1/plain/1"))
	want = "app1> app2> outer1> outer2> inner> <inner <outer2 <outer1 <app2 <app1"
	if got := tr.String(); got != want {
		t.Fatalf("a route with no middleware of its own:\n got  %s\n want %s", got, want)
	}
	tr = trail{}
	srv.Do(req("GET", "/api/v1/nope"))
	if got := tr.String(); got != "app1> app2> <app2 <app1" {
		t.Fatalf("group middleware does not run for a path no route matched: %s", got)
	}
}

func TestAMiddlewareThatDoesNotCallNextAnswersAndTheHandlerNeverRuns(t *testing.T) {
	ran := false
	deny := bites.MiddlewareFunc(func(context.Context, bites.Request, bites.Next) (bites.Response, error) {
		res := bites.NewResponse(401)
		res.SetBody("text/plain", "no")
		res.AddHeader("WWW-Authenticate", "Bearer")
		return res, nil
	})
	srv := start(t, func(app *bites.App) {
		app.Public().Get("/x/{id}", func(ctx context.Context, in GetUser) (User, error) { ran = true; return getUser(ctx, in) }, bites.Use(deny))
	})
	r := srv.WithoutContractCheck().Do(req("GET", "/x/1"))
	if r.Status != 401 || r.Text() != "no" || r.Get("content-type") != "text/plain" || r.Get("www-authenticate") != "Bearer" {
		t.Fatalf("%d %v %q", r.Status, r.Header, r.Text())
	}
	if ran {
		t.Fatal("the handler ran")
	}
}

func TestAMiddlewareCanChangeTheStatusAndAddHeadersToTheInnerAnswer(t *testing.T) {
	var size int
	decorate := bites.MiddlewareFunc(func(ctx context.Context, _ bites.Request, next bites.Next) (bites.Response, error) {
		res := next.Call(ctx)
		size = res.Size()
		if res.ContentType() != "application/json" || res.Status() != 200 {
			return res, errors.New("the inner answer is not what the handler wrote")
		}
		res.SetStatus(203)
		res.AddHeader("X-One", "1")
		res.SetHeader("X-Two", "a")
		res.SetHeader("x-two", "b")
		for i := range 8 { // past the six inline pairs
			res.AddHeader(fmt.Sprintf("X-Extra-%d", i), "e")
		}
		if v, ok := res.Header("X-TWO"); !ok || v != "b" {
			return res, errors.New("SetHeader did not replace")
		}
		return res, nil
	})
	srv := start(t, func(app *bites.App) { app.Use(decorate); app.Public().Get("/users/{id}", getUser) })
	r := srv.WithoutContractCheck().Do(req("GET", "/users/9"))
	if r.Status != 203 || r.Get("x-one") != "1" || r.Get("x-two") != "b" || len(r.Header["x-two"]) != 1 || r.Get("x-extra-7") != "e" || r.Get("content-type") != "application/json" {
		t.Fatalf("%d %v %s", r.Status, r.Header, r.Text())
	}
	if size != len(r.Body) || size == 0 {
		t.Fatalf("Size() = %d, the body has %d bytes", size, len(r.Body))
	}
}

func TestHeaderValuesReadsEveryValueOfAHeaderAMiddlewareAddedInOrder(t *testing.T) {
	var got, none []string
	read := bites.MiddlewareFunc(func(ctx context.Context, _ bites.Request, next bites.Next) (bites.Response, error) {
		res := next.Call(ctx)
		res.AddHeader("Set-Cookie", "a=1")
		res.AddHeader("X-Other", "x")
		res.AddHeader("set-cookie", "b=2")
		got, none = res.HeaderValues("SET-COOKIE"), res.HeaderValues("X-Absent")
		return res, nil
	})
	srv := start(t, func(app *bites.App) { app.Use(read); app.Public().Get("/users/{id}", getUser) })
	if r := srv.Do(req("GET", "/users/9")); r.Status != 200 {
		t.Fatalf("%d", r.Status)
	}
	if strings.Join(got, ",") != "a=1,b=2" || none != nil {
		t.Fatalf("HeaderValues = %q, absent = %q", got, none)
	}
}

func TestTheRequestIDIsInEveryProblemJSONAnswer(t *testing.T) {
	setID := bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
		req.SetRequestID("req-" + req.Header("x-n"))
		return next.Call(ctx), nil
	})
	type Body struct {
		Body struct{ Name string }
	}
	boom := func(context.Context, GetUser) (User, error) { return User{}, errors.New("secret") }
	gone := func(context.Context, GetUser) (User, error) {
		return User{}, bites.NotFound("no such user").WithCode("u1")
	}
	srv := start(t, func(app *bites.App) {
		app.Use(setID)
		app.Public().Get("/users/{id}", getUser)
		app.Public().Get("/boom/{id}", boom)
		app.Public().Get("/gone/{id}", gone)
		app.Public().Post("/body", func(context.Context, Body) (User, error) { return User{}, nil })
		app.Public().Get("/mw", getUserMw(), bites.Use(bites.MiddlewareFunc(func(context.Context, bites.Request, bites.Next) (bites.Response, error) {
			return bites.Response{}, bites.Forbidden("not you")
		})))
		app.Public().Get("/mwerr/{id}", getUser, bites.Use(bites.MiddlewareFunc(func(context.Context, bites.Request, bites.Next) (bites.Response, error) {
			return bites.Response{}, bites.Unauthorized("sign in")
		})))
	})
	for _, tc := range []struct {
		name string
		r    bitetest.Request
		want string
	}{
		{"404", req("GET", "/nope"), `{"title":"Not Found","status":404,"request_id":"req-1"}`},
		{"405", req("POST", "/users/1"), `{"title":"Method Not Allowed","status":405,"request_id":"req-1"}`},
		{"the 400 listing errors", req("GET", "/users/x"), `{"title":"Bad Request","status":400,"detail":"path.id: expected an integer","errors":[{"location":"path.id","message":"expected an integer","rule":"type"}],"request_id":"req-1"}`},
		{"a 400 for a path that is not normalised", req("GET", "//x"), `{"title":"Bad Request","status":400,"detail":"the path is not normalised","errors":[],"request_id":"req-1"}`},
		{"a handler's plain error", req("GET", "/boom/1"), `{"title":"Internal Server Error","status":500,"request_id":"req-1"}`},
		{"a StatusError with a member", req("GET", "/gone/1"), `{"title":"Not Found","status":404,"detail":"no such user","code":"u1","request_id":"req-1"}`},
		{"a Problem from a middleware", req("GET", "/mw"), `{"title":"Forbidden","status":403,"detail":"not you","request_id":"req-1"}`},
		{"an error from a middleware", req("GET", "/mwerr/1"), `{"title":"Unauthorized","status":401,"detail":"sign in","request_id":"req-1"}`},
	} {
		tc.r.Header = map[string][]string{"X-N": {"1"}}
		r := srv.Do(tc.r)
		if r.Get("content-type") != "application/problem+json" || r.Text() != tc.want {
			t.Errorf("%s: got %d %s %s\n want %s", tc.name, r.Status, r.Get("content-type"), r.Text(), tc.want)
		}
	}
	tr := srv.Do(bitetest.Request{Method: "POST", Target: "/body", Body: []byte(`{"name":`), Header: map[string][]string{"X-N": {"2"}, "Content-Type": {"application/json"}}})
	if !strings.HasSuffix(tr.Text(), `,"request_id":"req-2"}`) {
		t.Errorf("a malformed body: %s", tr.Text())
	}
}

func getUserMw() func(context.Context, struct{}) (User, error) {
	return func(context.Context, struct{}) (User, error) { return User{}, nil }
}

func TestAnAnswerWithoutARequestIDHasNoRequestIDMember(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Use(bites.MiddlewareFunc(func(ctx context.Context, _ bites.Request, next bites.Next) (bites.Response, error) {
			return next.Call(ctx), nil
		}))
	})
	wantProblem(t, srv.Do(req("GET", "/nope")), 404, `{"title":"Not Found","status":404}`)
}

func TestAMiddlewarePanicIsA500ProblemJSONWithTheRequestIDAndTheServerKeepsServing(t *testing.T) {
	srv, logs := startLogged(t, func(app *bites.App) {
		app.Public().Get("/ok/{id}", getUser)
		app.Public().Get("/panic/{id}", getUser, bites.Use(bites.MiddlewareFunc(func(_ context.Context, req bites.Request, _ bites.Next) (bites.Response, error) {
			req.SetRequestID("abc")
			panic("middleware broke")
		})))
	})
	r := srv.Do(req("GET", "/panic/1"))
	wantProblem(t, r, 500, `{"title":"Internal Server Error","status":500,"request_id":"abc"}`)
	if !strings.Contains(logs.String(), "middleware broke") {
		t.Errorf("the panic is not logged: %s", logs.String())
	}
	if r := srv.Do(req("GET", "/ok/1")); r.Status != 200 {
		t.Fatalf("after a panic: %d", r.Status)
	}
	if r := srv.Do(req("GET", "/ok/1")); r.Status != 200 {
		t.Fatalf("the pooled state of the panicked request is not reused wrongly: %d", r.Status)
	}
}

func TestAnErrorFromAnInnerMiddlewareReachesTheOuterOneAsAResponse(t *testing.T) {
	var got int
	outer := bites.MiddlewareFunc(func(ctx context.Context, _ bites.Request, next bites.Next) (bites.Response, error) {
		res := next.Call(ctx)
		got = res.Status()
		res.AddHeader("X-Seen", "yes")
		return res, nil
	})
	inner := bites.MiddlewareFunc(func(context.Context, bites.Request, bites.Next) (bites.Response, error) {
		return bites.Response{}, bites.Forbidden("closed")
	})
	srv := start(t, func(app *bites.App) { app.Public().Get("/x/{id}", getUser, bites.Use(outer, inner)) })
	r := srv.Do(req("GET", "/x/1"))
	wantProblem(t, r, 403, `{"title":"Forbidden","status":403,"detail":"closed"}`)
	if got != 403 || r.Get("x-seen") != "yes" {
		t.Fatalf("outer saw %d, headers %v", got, r.Header)
	}
}

func TestAMiddlewarePassesAValueInwardByWrappingTheContext(t *testing.T) {
	type key struct{}
	srv := start(t, func(app *bites.App) {
		app.Use(bites.MiddlewareFunc(func(ctx context.Context, _ bites.Request, next bites.Next) (bites.Response, error) {
			return next.Call(context.WithValue(ctx, key{}, "tenant-7")), nil
		}))
		app.Public().Get("/t/{id}", func(ctx context.Context, in GetUser) (User, error) {
			return User{Name: ctx.Value(key{}).(string)}, nil
		})
	})
	if r := srv.Do(req("GET", "/t/1")); !strings.Contains(r.Text(), `"name":"tenant-7"`) {
		t.Fatalf("%s", r.Text())
	}
}

func TestTheRequestViewHasTheMethodPathQueryHostHeadersAndRemoteAddress(t *testing.T) {
	var got string
	srv := start(t, func(app *bites.App) {
		app.Use(bites.MiddlewareFunc(func(ctx context.Context, r bites.Request, next bites.Next) (bites.Response, error) {
			got = fmt.Sprintf("%s|%s|%s|%s|%s|%q|%v", r.Method(), r.Path(), r.RawQuery(), r.Host(), r.Header("X-Tok"), r.Header("absent"), r.RemoteAddr())
			return next.Call(ctx), nil
		}))
		app.Public().Post("/a%20b/{id}", ok[GetUser])
	})
	srv.Do(bitetest.Request{Method: "POST", Target: "/a%20b/5?x=%41&y", Header: map[string][]string{"x-tok": {"  tok en  "}}, Remote: "198.51.100.4:5555"})
	want := `POST|/a%20b/5|x=%41&y|test|tok en|""|198.51.100.4:5555`
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestAMiddlewareThatReturnsTheZeroResponseAndNoErrorIsA500(t *testing.T) {
	srv, logs := startLogged(t, func(app *bites.App) {
		app.Public().Get("/x/{id}", getUser, bites.Use(bites.MiddlewareFunc(func(context.Context, bites.Request, bites.Next) (bites.Response, error) {
			return bites.Response{}, nil
		})))
	})
	wantProblem(t, srv.Do(req("GET", "/x/1")), 500, `{"title":"Internal Server Error","status":500}`)
	if !strings.Contains(logs.String(), "zero Response") {
		t.Errorf("not logged: %s", logs.String())
	}
}

func TestARequestAMiddlewareKeptCannotSeeAnotherRequestsBytes(t *testing.T) {
	var mu sync.Mutex
	var kept []bites.Request
	var keptNext []bites.Next
	var wantAuth []string
	keep := bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
		mu.Lock()
		kept = append(kept, req)
		keptNext = append(keptNext, next)
		wantAuth = append(wantAuth, req.Header("authorization"))
		mu.Unlock()
		return next.Call(ctx), nil
	})
	srv := start(t, func(app *bites.App) {
		app.Use(keep)
		app.Public().Get("/users/{id}", getUser, bites.AcceptUnknownQueryKeys())
	})
	c := srv.Conn("203.0.113.9:4000")
	defer c.Close()
	for i := range 300 {
		auth := fmt.Sprintf("Bearer %s", strings.Repeat(string(rune('A'+i%26)), 20+i%7))
		c.Write([]byte(fmt.Sprintf("GET /users/%d?n=%d HTTP/1.1\r\nHost: h%d\r\nAuthorization: %s\r\n\r\n", i, i, i, auth)))
		if r := srv.ReadResponse(c, false); r.Status != 200 {
			t.Fatalf("request %d: %d", i, r.Status)
		}
		runtime.GC()
	}
	mu.Lock()
	mu.Unlock()
	if len(kept) != 300 {
		t.Fatalf("kept %d", len(kept))
	}
	for i, r := range kept {
		auth := fmt.Sprintf("Bearer %s", strings.Repeat(string(rune('A'+i%26)), 20+i%7))
		if r.Header("authorization") != auth || wantAuth[i] != auth || r.Path() != fmt.Sprintf("/users/%d", i) || r.RawQuery() != fmt.Sprintf("n=%d", i) || r.Host() != fmt.Sprintf("h%d", i) {
			t.Fatalf("request %d, read later: %q %q %q %q", i, r.Header("authorization"), r.Path(), r.RawQuery(), r.Host())
		}
		// The parts that reach the live request are inert once it is answered.
		r.SetRequestID("late")
		if r.RequestID() != "" || r.RemoteAddr() != (netip.AddrPort{}) {
			t.Fatalf("request %d: a Request kept past its request reads %q %v", i, r.RequestID(), r.RemoteAddr())
		}
	}
	// A kept Next does not run another request's chain: it answers a 500 Response and nothing else.
	for _, n := range keptNext[:50] {
		if res := n.Call(context.Background()); res.Status() != 500 {
			t.Fatalf("a kept Next ran: %d", res.Status())
		}
	}
	if r := srv.Do(req("GET", "/users/1")); r.Status != 200 {
		t.Fatalf("after stale calls: %d", r.Status)
	}
	var zero bites.Next
	if res := zero.Call(context.Background()); res.Status() != 500 {
		t.Fatalf("the zero Next: %d", res.Status())
	}
}

func TestAMiddlewareThatReturnsAResponseKeptFromAnotherRequestGetsA500(t *testing.T) {
	var mu sync.Mutex
	var first bites.Response
	have := false
	srv, logs := startLogged(t, func(app *bites.App) {
		app.Use(bites.MiddlewareFunc(func(ctx context.Context, _ bites.Request, next bites.Next) (bites.Response, error) {
			res := next.Call(ctx)
			mu.Lock()
			defer mu.Unlock()
			if !have {
				first, have = res, true
				return res, nil
			}
			return first, nil
		}))
		app.Public().Get("/users/{id}", getUser)
	})
	if r := srv.Do(req("GET", "/users/1")); r.Status != 200 {
		t.Fatal(r.Status)
	}
	wantProblem(t, srv.Do(req("GET", "/users/2")), 500, `{"title":"Internal Server Error","status":500}`)
	if !strings.Contains(logs.String(), "kept from another request") {
		t.Errorf("not logged: %s", logs.String())
	}
}

func TestAMiddlewareOnOneRouteDoesNotTouchTheOthers(t *testing.T) {
	var tr trail
	srv := start(t, func(app *bites.App) {
		app.Public().Get("/a/{id}", getUser, bites.Use(tr.tag("a")))
		app.Public().Get("/b/{id}", getUser)
	})
	srv.Do(req("GET", "/b/1"))
	if tr.String() != "" {
		t.Fatalf("ran for the other route: %s", tr.String())
	}
	srv.Do(req("GET", "/a/1"))
	if tr.String() != "a> <a" {
		t.Fatalf("%s", tr.String())
	}
}

func TestMiddlewareSeesABodyRouteAndTheHandlerStillReadsItsBody(t *testing.T) {
	var tr trail
	srv := start(t, func(app *bites.App) {
		app.Use(tr.tag("m"))
		app.Public().Post("/echo", echo[struct{ Body struct{ Name string } }])
	})
	r := srv.Do(jsonReq("POST", "/echo", `{"name":"Ada"}`))
	if r.Status != 200 || !strings.Contains(r.Text(), `"Ada"`) || tr.String() != "m> <m" {
		t.Fatalf("%d %s %s", r.Status, r.Text(), tr.String())
	}
}

func TestAppUseAfterCheckPanicsNamingWhereItWasCalled(t *testing.T) {
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})

	app.Public().Get("/a/{id}", getUser)
	srv := bitetest.New(t, app)
	srv.Do(req("GET", "/a/1"))
	msg := inThisDir(recoverMessage(func() { app.Use(passthru) }))
	if !strings.HasPrefix(msg, "app: Use is called after Check, which has compiled every route already: call it before Check, ListenAndServe, Serve or bitetest.New\n\tregistered at middleware_test.go:") {
		t.Fatalf("%q", msg)
	}
}

func TestHeadersYieldsEveryFieldAsReceivedAndAFieldSentTwiceTwice(t *testing.T) {
	var got []string
	app := bites.New()

	app.Use(bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
		for k, v := range req.Headers() {
			got = append(got, k+"="+v)
		}
		return next.Call(ctx), nil
	}))
	app.Public().Get("/x", func(context.Context, Empty) (bites.NoContent, error) { return bites.NoContent{}, nil })
	srv := bitetest.New(t, app)
	c := srv.Conn("203.0.113.9:4000")
	defer c.Close()
	c.Write([]byte("GET /x HTTP/1.1\r\nHost: test\r\nX-Tag: a\r\nx-tag:   b \r\n\r\n"))
	srv.ReadResponse(c, false)
	want := "Host=test X-Tag=a x-tag=b"
	if s := strings.Join(got, " "); s != want {
		t.Fatalf("got %q, want %q", s, want)
	}
}

// permissions is the permission-table case of ADR 0048: default-deny from the route's identity.
func permissions(table map[string]string, exempt map[string]bool, audit *trail) func(bites.RouteInfo) (bites.Middleware, error) {
	return func(r bites.RouteInfo) (bites.Middleware, error) {
		if exempt[r.OperationID] {
			return nil, nil
		}
		perm, ok := table[r.OperationID]
		if !ok {
			return nil, fmt.Errorf("operation %q has no permission in the table", r.OperationID)
		}
		id := r.OperationID
		return bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
			if req.Header("X-Perm") != perm {
				audit.add(id + " denied")
				return bites.Response{}, bites.Forbidden("missing %s", perm)
			}
			res := next.Call(ctx)
			audit.add(fmt.Sprintf("%s %d", id, res.Status()))
			return res, nil
		}), nil
	}
}

func TestUseEachBuildsADefaultDenyMiddlewareFromTheOperationIDAndAuditsTheStatus(t *testing.T) {
	var audit trail
	srv := start(t, func(app *bites.App) {
		app.UseEach(permissions(
			map[string]string{"deals.list": "deals:read", "getUsersById": "users:read"},
			map[string]bool{"health.check": true}, &audit))
		app.Public().Get("/deals", getUserMw(), bites.OperationID("deals.list"))
		app.Public().Get("/users/{id}", getUser)
		app.Public().Get("/healthz", getUserMw(), bites.OperationID("health.check"))
	})
	if r := srv.Do(req("GET", "/deals")); r.Status != 403 {
		t.Fatalf("no permission header: %d %s", r.Status, r.Text())
	}
	r := srv.Do(bitetest.Request{Method: "GET", Target: "/deals", Header: map[string][]string{"X-Perm": {"deals:read"}}})
	if r.Status != 200 {
		t.Fatalf("with the permission: %d %s", r.Status, r.Text())
	}
	srv.Do(bitetest.Request{Method: "GET", Target: "/users/7", Header: map[string][]string{"X-Perm": {"users:read"}}})
	if r := srv.Do(req("GET", "/healthz")); r.Status != 200 {
		t.Fatalf("an exempt operation is served with no header: %d", r.Status)
	}
	if got, want := audit.String(), "deals.list denied deals.list 200 getUsersById 200"; got != want {
		t.Fatalf("audit:\n got  %s\n want %s", got, want)
	}
}

func TestUseEachRefusesARouteTheFunctionRefusesAndNamesTheRouteAndBothLines(t *testing.T) {
	var audit trail
	got := recoverMessage(func() {
		app := bites.New(bites.Options{Clock: bitetest.NewClock()})

		app.UseEach(permissions(map[string]string{}, nil, &audit))
		app.Public().Get("/orphan", getUserMw())
		checked(app)
	})
	got = inThisDir(got)
	for _, w := range []string{`GET /orphan: the function given to UseEach (at middleware_test.go:`, `refused the route: operation "getOrphan" has no permission in the table`, "registered at middleware_test.go:"} {
		if !strings.Contains(got, w) {
			t.Errorf("message lacks %q:\n%s", w, got)
		}
	}
}

func TestUseEachIsToldTheEffectiveIdentityOfEveryKindOfRoute(t *testing.T) {
	var seen []bites.RouteInfo
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})

	app.UseEach(func(r bites.RouteInfo) (bites.Middleware, error) { seen = append(seen, r); return nil, nil })
	g := app.Public().Group("/api")
	shop := []bites.RouteOption{bites.Tag("shop")}
	g.Get("/users/{id}", getUser, append(shop, bites.Tag("people"))...)
	g.Post("/orders", getUserMw(), append(shop, bites.OperationID("orders.create"))...)
	g.Get("/hidden", getUserMw(), append(shop, bites.Undocumented())...)
	g.Static("/assets", bites.Static{FS: staticEmbed}, shop...)
	g.WebSocket("/rooms", wsHandler[Empty, wsOut, wsMsg], shop...)
	checked(app)
	want := []bites.RouteInfo{
		{Method: "GET", Pattern: "/api/users/{id}", OperationID: "getApiUsersById", Tags: []string{"shop", "people"}},
		{Method: "POST", Pattern: "/api/orders", OperationID: "orders.create", Tags: []string{"shop"}},
		{Method: "GET", Pattern: "/api/hidden", Tags: []string{"shop"}},
		{Method: "GET", Pattern: "/api/assets/{path...}", Tags: []string{"shop"}, Static: true},
		{Method: "GET", Pattern: "/api/rooms", OperationID: "getApiRooms", Tags: []string{"shop"}, WebSocket: true},
	}
	if fmt.Sprint(seen) != fmt.Sprint(want) {
		t.Fatalf("RouteInfo:\n got  %+v\n want %+v", seen, want)
	}
}

func TestUseEachMiddlewareRunsInsideEveryUseAndAppThenGroupThenRouteInOrder(t *testing.T) {
	var tr trail
	each := func(name string) func(bites.RouteInfo) (bites.Middleware, error) {
		return func(bites.RouteInfo) (bites.Middleware, error) { return tr.tag(name), nil }
	}
	srv := start(t, func(app *bites.App) {
		app.Use(tr.tag("app"))
		app.UseEach(each("eachApp"))
		g := app.Public().Group("/g")
		g.Use(tr.tag("use"))
		g.UseEach(each("eachGroup"))
		g.Get("/x", getUserMw(), bites.Use(tr.tag("route")), bites.UseEach(each("eachRoute")))
	})
	if r := srv.Do(req("GET", "/g/x")); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	want := "app> use> route> eachApp> eachGroup> eachRoute> <eachRoute <eachGroup <eachApp <route <use <app"
	if got := tr.String(); got != want {
		t.Fatalf("order:\n got  %s\n want %s", got, want)
	}
}

func TestUseEachReturningNilLeavesARouteWithNoMiddlewareAndServedDirectly(t *testing.T) {
	var tr trail
	srv := start(t, func(app *bites.App) {
		app.UseEach(func(r bites.RouteInfo) (bites.Middleware, error) {
			if r.Pattern == "/open" {
				return nil, nil
			}
			return tr.tag(r.Pattern), nil
		})
		app.Public().Get("/open", getUserMw())
		app.Public().Get("/closed", getUserMw())
	})
	srv.Do(req("GET", "/open"))
	if tr.String() != "" {
		t.Fatalf("a nil Middleware ran something: %s", tr.String())
	}
	srv.Do(req("GET", "/closed"))
	if tr.String() != "/closed> </closed" {
		t.Fatalf("got %q", tr.String())
	}
}

// guardBuiltins is the default-deny shape of ADR 0048 for the routes the app registers for
// itself: a route the application wrote needs the X-Perm header, and a built-in one is named.
func guardBuiltins(exempt ...string) func(bites.RouteInfo) (bites.Middleware, error) {
	return func(r bites.RouteInfo) (bites.Middleware, error) {
		if r.Builtin != "" {
			if !slices.Contains(exempt, r.Builtin) {
				return nil, fmt.Errorf("built-in route %q is not exempted", r.Builtin)
			}
			return nil, nil
		}
		return bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
			if req.Header("X-Perm") == "" {
				return bites.Response{}, bites.Unauthorized("sign in")
			}
			return next.Call(ctx), nil
		}), nil
	}
}

func TestUseEachIsToldAboutTheDocumentAndTheMetricsPageWithTheirBuiltinName(t *testing.T) {
	var seen []bites.RouteInfo
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})

	app.UseEach(func(r bites.RouteInfo) (bites.Middleware, error) { seen = append(seen, r); return nil, nil })
	app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
	observe.ServeMetrics(app.Public(), "/metrics", observe.NewMetrics())
	app.Public().Get("/users/{id}", getUser)
	checked(app)
	want := []bites.RouteInfo{
		{Method: "GET", Pattern: "/openapi.json", Builtin: "openapi"},
		{Method: "GET", Pattern: "/metrics", Builtin: "metrics"},
		{Method: "GET", Pattern: "/users/{id}", OperationID: "getUsersById"},
	}
	if fmt.Sprint(seen) != fmt.Sprint(want) {
		t.Fatalf("RouteInfo:\n got  %+v\n want %+v", seen, want)
	}
}

func TestADefaultDenyUseEachGuardsTheDocumentUntilTheGuardExemptsItByName(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.UseEach(guardBuiltins("metrics"))
		app.Public().Get("/users/{id}", getUser)
		observe.ServeMetrics(app.Public(), "/metrics", observe.NewMetrics())
	})
	if r := srv.Do(req("GET", "/metrics")); r.Status != 200 {
		t.Fatalf("an exempted built-in route: %d", r.Status)
	}
	if r := srv.Do(req("GET", "/users/7")); r.Status != 401 {
		t.Fatalf("a route of the application with no credential: %d", r.Status)
	}

	srv = start(t, func(app *bites.App) {
		app.UseEach(guardBuiltins("openapi"))
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Public().Get("/users/{id}", getUser)
	})
	if r := srv.Do(req("GET", "/openapi.json")); r.Status != 200 {
		t.Fatalf("the document, exempted by name: %d", r.Status)
	}
}

func TestAGuardThatDoesNotExemptTheDocumentIsAnsweredWith401BeforeTheDocumentIsSent(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.UseEach(func(r bites.RouteInfo) (bites.Middleware, error) {
			return bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
				if req.Header("X-Perm") == "" {
					return bites.Response{}, bites.Unauthorized("sign in")
				}
				return next.Call(ctx), nil
			}), nil
		})
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
	})
	if r := srv.Do(req("GET", "/openapi.json")); r.Status != 401 {
		t.Fatalf("no credential: %d %s", r.Status, r.Text())
	}
	r := srv.Do(bitetest.Request{Method: "GET", Target: "/openapi.json", Header: map[string][]string{"X-Perm": {"x"}}})
	if r.Status != 200 || !strings.Contains(r.Text(), `"openapi"`) {
		t.Fatalf("with a credential: %d %s", r.Status, r.Text())
	}
}

func TestAnAppWithNoUseEachServesTheDocumentAndTheMetricsPageAsBefore(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		observe.ServeMetrics(app.Public(), "/metrics", observe.NewMetrics())
	})
	for _, p := range []string{"/openapi.json", "/metrics"} {
		if r := srv.Do(req("GET", p)); r.Status != 200 {
			t.Fatalf("%s: %d", p, r.Status)
		}
	}
}

func TestTheHealthPathsAreNotGuardedByUseEachSoALoadBalancerNeedsNoCredentials(t *testing.T) {
	var seen []string
	srv := startWith(t, func(app *bites.App) {
		app.UseEach(func(r bites.RouteInfo) (bites.Middleware, error) {
			seen = append(seen, r.Pattern)
			return bites.MiddlewareFunc(func(context.Context, bites.Request, bites.Next) (bites.Response, error) {
				return bites.Response{}, bites.Unauthorized("sign in")
			}), nil
		})
		app.Public().Get("/users/{id}", getUser)
	}, func(o *bites.Options) { o.Health = bites.Health{Live: "/livez", Ready: "/readyz"} })
	for _, p := range []string{"/livez", "/readyz"} {
		if r := srv.Do(req("GET", p)); r.Status != 200 {
			t.Fatalf("%s: %d", p, r.Status)
		}
	}
	if fmt.Sprint(seen) != "[/users/{id}]" {
		t.Fatalf("UseEach was told about %v", seen)
	}
}

type ctxAccount struct{ Name string }
type ctxAccountKey struct{}

type MeInput struct{ Account ctxAccount }

func TestAGuardOnEveryRouteHandsTheUserItProvedToAProviderThroughTheContextItPassesOn(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.UseEach(func(r bites.RouteInfo) (bites.Middleware, error) {
			if r.OperationID == "login" || r.Builtin == bites.BuiltinOpenAPI {
				return nil, nil
			}
			return bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
				name := req.Header("X-User")
				if name == "" {
					return bites.Response{}, bites.Unauthorized("not signed in")
				}
				return next.Call(context.WithValue(ctx, ctxAccountKey{}, ctxAccount{Name: name})), nil
			}), nil
		})
		app.Provide(func(ctx context.Context, _ struct{}) (ctxAccount, error) {
			a, ok := ctx.Value(ctxAccountKey{}).(ctxAccount)
			if !ok {
				return ctxAccount{}, bites.Unauthorized("not signed in")
			}
			return a, nil
		})
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Public().Post("/login", func(context.Context, Empty) (bites.NoContent, error) { return bites.NoContent{}, nil }, bites.OperationID("login"))
		app.Public().Get("/me", func(_ context.Context, in MeInput) (ctxAccount, error) { return in.Account, nil })
		app.Public().Get("/ping", func(context.Context, Empty) (bites.NoContent, error) { return bites.NoContent{}, nil })
	})
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/me", Header: map[string][]string{"X-User": {"ada"}}}); r.Status != 200 || r.Text() != `{"name":"ada"}` {
		t.Fatalf("the Provider did not see the user the guard proved: %d %s", r.Status, r.Text())
	}
	for _, p := range []string{"/me", "/ping"} {
		if r := srv.Do(req("GET", p)); r.Status != 401 {
			t.Fatalf("%s with no session: %d", p, r.Status)
		}
	}
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/ping", Header: map[string][]string{"X-User": {"ada"}}}); r.Status != 204 {
		t.Fatalf("a route that asks for no user: %d", r.Status)
	}
	for _, c := range []struct{ method, path string }{{"POST", "/login"}, {"GET", "/openapi.json"}} {
		if r := srv.Do(req(c.method, c.path)); r.Status >= 300 {
			t.Fatalf("public %s %s: %d", c.method, c.path, r.Status)
		}
	}
}

// cookieProbe sends a request whose head carries the given raw Cookie header lines (several
// fields when several lines) and returns the Request a middleware saw, kept past the call.
func cookieProbe(t *testing.T, lines ...string) bites.Request {
	t.Helper()
	var kept bites.Request
	srv := start(t, func(app *bites.App) {
		app.Use(bites.MiddlewareFunc(func(ctx context.Context, r bites.Request, next bites.Next) (bites.Response, error) {
			kept = r
			return next.Call(ctx), nil
		}))
		app.Public().Get("/c", ok[Empty])
	})
	head := "GET /c HTTP/1.1\r\nHost: test\r\n"
	for _, l := range lines {
		head += "Cookie: " + l + "\r\n"
	}
	c := srv.Conn("203.0.113.9:1")
	defer c.Close()
	if _, err := c.Write([]byte(head + "\r\n")); err != nil {
		t.Fatal(err)
	}
	if r := srv.ReadResponse(c, false); r.Status != 200 {
		t.Fatalf("status %d: %s", r.Status, r.Body)
	}
	return kept
}

func TestRequestCookieReturnsTheFirstCookieOfThatNameWithItsQuotesRemoved(t *testing.T) {
	tests := []struct {
		name   string
		lines  []string
		cookie string
		want   string
		wantOK bool
	}{
		{"one cookie", []string{"id=7"}, "id", "7", true},
		{"several in one field", []string{"a=1; id=7; b=2"}, "id", "7", true},
		{"several fields, the second holds it", []string{"a=1", "id=7"}, "id", "7", true},
		{"a duplicate in one field, the first wins", []string{"id=1; id=2"}, "id", "1", true},
		{"a duplicate across fields, the first field wins", []string{"id=1", "id=2"}, "id", "1", true},
		{"a quoted value loses its quotes", []string{`id="a b"`}, "id", "a b", true},
		{"an empty quoted value", []string{`id=""`}, "id", "", true},
		{"a lone quote stays", []string{`id="`}, "id", `"`, true},
		{"an empty value is present", []string{"id=; b=1"}, "id", "", true},
		{"a value is not percent-decoded", []string{"id=a%20b"}, "id", "a%20b", true},
		{"a value may hold an equals sign", []string{"id=a=b"}, "id", "a=b", true},
		{"an absent name", []string{"a=1; b=2"}, "id", "", false},
		{"an absent name with no Cookie field at all", nil, "id", "", false},
		{"an empty name", []string{"a=1; =2"}, "", "", false},
		{"a name that is a prefix of another", []string{"idx=9; id=7"}, "id", "7", true},
		{"a name that is longer than the one sent", []string{"id=7"}, "idx", "", false},
		{"a name is case-sensitive", []string{"ID=1; Id=2; id=3"}, "id", "3", true},
		{"a malformed pair is skipped", []string{"junk; =x; id=7"}, "id", "7", true},
		{"a pair with an empty name is not a cookie", []string{"=x"}, "", "", false},
		{"white space around a pair is trimmed", []string{"  a=1 ;\tid=7  ;b=2"}, "id", "7", true},
		{"the field name is matched without regard to case", []string{"id=7"}, "id", "7", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := cookieProbe(t, tc.lines...)
			if got, ok := r.Cookie(tc.cookie); got != tc.want || ok != tc.wantOK {
				t.Fatalf("Cookie(%q) = %q, %v; want %q, %v", tc.cookie, got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

func TestRequestCookieAllocatesNothingAndWorksOnAKeptRequest(t *testing.T) {
	r := cookieProbe(t, `a=1; b="two"`, "session=abc123; c=3")
	var v string
	var found bool
	if n := testing.AllocsPerRun(1000, func() {
		v, found = r.Cookie("session")
		_, _ = r.Cookie("absent")
		_, _ = r.Cookie("b")
	}); n != 0 {
		t.Fatalf("Cookie allocated %v times", n)
	}
	if !found || v != "abc123" {
		t.Fatalf("a kept Request read %q, %v", v, found)
	}
	if b, _ := r.Cookie("b"); b != "two" {
		t.Fatalf("b = %q", b)
	}
}

func TestRequestCookieAgreesWithTheCookieFieldsOnTheSameHeader(t *testing.T) {
	type in struct {
		Id    bites.Opt[string] `cookie:"id"`
		Theme bites.Opt[string] `cookie:"theme"`
		Q     bites.Opt[string] `cookie:"q"`
		Empty bites.Opt[string] `cookie:"empty"`
	}
	headers := []string{
		`theme="dark"; id=s1; other=1`,
		`junk; =x; id=7 ;  theme=light;q="a b"`,
		"id=; theme=\"\"; empty=",
		`q="; id=a=b`,
	}
	for _, h := range headers {
		var viaView = map[string]string{}
		srv := start(t, func(app *bites.App) {
			app.Use(bites.MiddlewareFunc(func(ctx context.Context, r bites.Request, next bites.Next) (bites.Response, error) {
				for _, n := range []string{"id", "theme", "q", "empty"} {
					if v, ok := r.Cookie(n); ok {
						viaView[n] = v
					}
				}
				return next.Call(ctx), nil
			}))
			app.Public().Get("/c", echo[in])
		})
		resp := srv.Do(bitetest.Request{Method: "GET", Target: "/c", Header: map[string][]string{"Cookie": {h}}})
		got := resp.JSON[map[string]string]()
		if !maps.Equal(got, viaView) {
			t.Errorf("%q: cookie fields %v, view %v", h, got, viaView)
		}
	}
}

func TestAMiddlewareCannotAddFramingHeadersOrANameThatIsNotAToken(t *testing.T) {
	app := bites.New(bites.Options{})
	app.Use(bites.MiddlewareFunc(func(ctx context.Context, _ bites.Request, next bites.Next) (bites.Response, error) {
		res := next.Call(ctx)
		res.SetHeader("Transfer-Encoding", "chunked")
		res.SetHeader("Content-Length", "999")
		res.SetHeader("Connection", "close")
		res.AddHeader("Date", "yesterday")
		res.AddHeader("X Bad", "1")
		res.AddHeader("X-Bad:", "1")
		res.AddHeader("X-Good", "1")
		return res, nil
	}))
	app.Public().Get("/x", func(context.Context, struct{}) (bites.Text, error) {
		return bites.Text{Body: "ok"}, nil
	})
	r := bitetest.New(t, app).Get("/x").Expect(200)
	for name, want := range map[string]string{"Transfer-Encoding": "", "Content-Length": "2", "Connection": "", "X Bad": "", "X-Bad:": "", "X-Good": "1"} {
		if got := r.Get(name); got != want {
			t.Errorf("%s: %q, want %q (%v)", name, got, want, r.Header)
		}
	}
	for name, values := range r.Header {
		if strings.EqualFold(name, "date") && (len(values) != 1 || values[0] == "yesterday") {
			t.Errorf("Date: %q", values)
		}
	}
}

func TestRequestHostIsTheAuthorityOfAnAbsoluteFormTargetAsTheEngineReadsIt(t *testing.T) {
	app := bites.New(bites.Options{})
	var seen []string
	app.Use(bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
		seen = append(seen, req.Host(), req.PublicHost(), req.Header("host"))
		return next.Call(ctx), nil
	}))
	app.Public().Get("/x", func(context.Context, struct{}) (bites.Text, error) { return bites.Text{}, nil })
	c := bitetest.New(t, app)
	c.Do(bitetest.Request{Method: "GET", Target: "http://target.example/x", Header: map[string][]string{"Host": {"header.example"}}}).Expect(200)
	c.Do(bitetest.Request{Method: "GET", Target: "/x", Header: map[string][]string{"Host": {"header.example"}}}).Expect(200)
	want := []string{"target.example", "target.example", "header.example", "header.example", "header.example", "header.example"}
	if !slices.Equal(seen, want) {
		t.Fatalf("%q, want %q", seen, want)
	}
}

func TestResponseSetHeaderReplacesAllDuplicatesWithoutAliasingCopies(t *testing.T) {
	app := bites.New(bites.Options{})
	var copySaw []string
	var finalSaw []string
	app.Use(bites.MiddlewareFunc(func(ctx context.Context, _ bites.Request, next bites.Next) (bites.Response, error) {
		res := next.Call(ctx)
		res.AddHeader("X-Tag", "a")
		res.AddHeader("x-tag", "b")
		snap := res
		res.SetHeader("X-Tag", "c")
		copySaw = snap.HeaderValues("X-Tag")
		finalSaw = res.HeaderValues("X-Tag")
		return res, nil
	}))
	app.Public().Get("/x", func(context.Context, struct{}) (bites.Text, error) {
		return bites.Text{Body: "ok"}, nil
	})
	r := bitetest.New(t, app).Get("/x").Expect(200)
	if got := r.Header["x-tag"]; len(got) != 1 || got[0] != "c" {
		t.Fatalf("wire x-tag = %v, want [c]", got)
	}
	if len(copySaw) != 2 || copySaw[0] != "a" || copySaw[1] != "b" {
		t.Fatalf("copied Response aliased SetHeader: got %v, want [a b]", copySaw)
	}
	if len(finalSaw) != 1 || finalSaw[0] != "c" {
		t.Fatalf("final HeaderValues = %v, want [c]", finalSaw)
	}
}

func TestKeptRequestReadConcurrentlyWithReleaseAndReuseHasNoRace(t *testing.T) {
	ch := make(chan bites.Request, 64)
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		var kept []bites.Request
		for {
			select {
			case r := <-ch:
				kept = append(kept, r)
				if len(kept) > 8 {
					kept = kept[1:]
				}
			case <-done:
				return
			default:
				for _, r := range kept {
					_ = r.RemoteAddr()
					_ = r.ClientAddr()
					_ = r.RequestID()
					_ = r.Scheme()
					_ = r.PublicHost()
					r.AddLogAttrs(slog.String("k", "v"))
					_ = r.AppendLogAttrs(nil)
				}
			}
		}
	}()
	srv := start(t, func(app *bites.App) {
		app.Use(bites.MiddlewareFunc(func(ctx context.Context, r bites.Request, next bites.Next) (bites.Response, error) {
			r.SetRequestID("req-race")
			select {
			case ch <- r:
			default:
			}
			return next.Call(ctx), nil
		}))
		app.Public().Get("/r", ok[Empty])
	})
	for range 50 {
		srv.Do(req("GET", "/r")).Expect(200)
	}
	close(done)
	wg.Wait()
}

// The shape of http.TimeoutHandler written by hand: next.Call on a goroutine, a 503 from a timer.
// The handler still uses the request, so the answer waits for it, and the next request on the
// connection gets its own answer and nothing of the one before.
func TestAMiddlewareThatReturnsBeforeItsNextCallWaitsForItAndTheNextRequestGetsItsOwnAnswer(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	aliceDone, bobInside := make(chan struct{}), make(chan struct{})
	srv, logs := startLogged(t, func(app *bites.App) {
		app.Use(bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
			res := next.Call(ctx)
			if req.Path() == "/who/bob" { // works after the answer is made, while alice's handler may still run
				close(bobInside)
				<-aliceDone
			}
			return res, nil
		}))
		app.Public().Get("/who/{name}", func(_ context.Context, in struct {
			Name string `path:"name"`
		}) (bites.Text, error) {
			if in.Name == "alice" {
				close(entered)
				<-release
			}
			return bites.Text{Body: in.Name}, nil
		}, bites.Use(bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
			if req.Path() != "/who/alice" {
				return next.Call(ctx), nil
			}
			go func() {
				defer close(aliceDone)
				defer func() { // of a request whose state was reused; it would end the process and name no test
					if v := recover(); v != nil {
						t.Errorf("alice's next.Call panicked after her request ended: %v", v)
					}
				}()
				next.Call(ctx)
			}()
			<-entered
			return bites.Response{}, bites.ServiceUnavailable("too slow")
		})))
	})
	go func() {
		select {
		case <-bobInside: // alice was answered while her handler ran
		case <-time.After(100 * time.Millisecond):
		}
		close(release)
	}()
	c := srv.Conn("203.0.113.9:4000")
	defer c.Close()
	fmt.Fprint(c, "GET /who/alice HTTP/1.1\r\nHost: a\r\n\r\n")
	if r := srv.ReadResponse(c, false); r.Status != 503 || !strings.Contains(r.Text(), "too slow") {
		t.Fatalf("alice: %d %s", r.Status, r.Text())
	}
	fmt.Fprint(c, "GET /who/bob HTTP/1.1\r\nHost: a\r\n\r\n")
	if r := srv.ReadResponse(c, false); r.Status != 200 || r.Text() != "bob" {
		t.Fatalf("bob: %d %s", r.Status, r.Text())
	}
	if l := logs.String(); strings.Count(l, "a middleware returned while its next.Call was still running") != 1 || !strings.Contains(l, "bites.Timeout") || !strings.Contains(l, "path=/who/alice") || !strings.Contains(l, "middleware=bites_test.TestAMiddleware") {
		t.Errorf("not logged, or not with what to change: %s", l)
	}
}

func TestANextCalledAfterItsMiddlewareReturnedRunsNoHandlerEvenWhileTheRequestIsStillServed(t *testing.T) {
	returned, called := make(chan struct{}), make(chan struct{})
	ran := false
	status := 0
	srv, logs := startLogged(t, func(app *bites.App) {
		app.Use(bites.MiddlewareFunc(func(ctx context.Context, _ bites.Request, next bites.Next) (bites.Response, error) {
			res := next.Call(ctx)
			close(returned) // the inner one has returned, and this one has not
			<-called
			return res, nil
		}))
		app.Public().Get("/x", func(context.Context, struct{}) (bites.NoContent, error) {
			ran = true
			return bites.NoContent{}, nil
		}, bites.Use(bites.MiddlewareFunc(func(ctx context.Context, _ bites.Request, next bites.Next) (bites.Response, error) {
			go func() {
				defer close(called)
				<-returned
				res := next.Call(ctx)
				status = res.Status()
			}()
			return bites.Response{}, bites.ServiceUnavailable("too slow")
		})))
	})
	if r := srv.Do(req("GET", "/x")); r.Status != 503 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	if ran || status != 500 {
		t.Fatalf("the handler ran: %v; the late Call answered %d, want 500", ran, status)
	}
	if !strings.Contains(logs.String(), "after the middleware it was given to had returned") {
		t.Errorf("not logged: %s", logs.String())
	}
}

func TestAMiddlewareThatPanicsWhileItsNextCallRunsElsewhereIsA500OnceThatCallReturned(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var left atomic.Bool
	srv := start(t, func(app *bites.App) {
		app.Public().Get("/x", func(context.Context, struct{}) (bites.Text, error) {
			close(entered)
			<-release
			left.Store(true)
			return bites.Text{Body: "late"}, nil
		}, bites.Use(bites.MiddlewareFunc(func(ctx context.Context, _ bites.Request, next bites.Next) (bites.Response, error) {
			go next.Call(ctx)
			<-entered
			time.AfterFunc(20*time.Millisecond, func() { close(release) })
			panic("boom")
		})))
	})
	r := srv.Do(req("GET", "/x"))
	if !left.Load() {
		t.Fatal("the request was answered while its handler ran")
	}
	wantProblem(t, r, 500, `{"title":"Internal Server Error","status":500}`)
}

func TestTwoCallsOfOneNextAtOnceRunTheHandlerOnce(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var runs atomic.Int32
	srv, logs := startLogged(t, func(app *bites.App) {
		app.Public().Get("/x", func(context.Context, struct{}) (bites.Text, error) {
			// A second run, which must not happen, returns at once: it fails the test below and
			// neither panics on entered nor waits for release.
			if runs.Add(1) == 1 {
				close(entered)
				<-release
			}
			return bites.Text{Body: "one"}, nil
		}, bites.Use(bites.MiddlewareFunc(func(ctx context.Context, _ bites.Request, next bites.Next) (bites.Response, error) {
			go func() {
				defer close(release)
				<-entered
				if res := next.Call(ctx); res.Status() != 500 {
					t.Errorf("the second Call answered %d, want 500", res.Status())
				}
			}()
			return next.Call(ctx), nil
		})))
	})
	if r := srv.Do(req("GET", "/x")); r.Status != 200 || r.Text() != "one" || runs.Load() != 1 {
		t.Fatalf("%d %s, the handler ran %d times", r.Status, r.Text(), runs.Load())
	}
	if !strings.Contains(logs.String(), "while another Call of the same Next is running") {
		t.Errorf("not logged: %s", logs.String())
	}
}

func TestAMiddlewareThatCallsNextTwiceAnswersWithTheLastResponseAndNeverMixesTwo(t *testing.T) {
	n, seen := 0, 0
	keepFirst := false
	srv, logs := startLogged(t, func(app *bites.App) {
		app.Use(bites.MiddlewareFunc(func(ctx context.Context, _ bites.Request, next bites.Next) (bites.Response, error) {
			res := next.Call(ctx)
			seen = res.Status()
			return res, nil
		}))
		app.Public().Get("/x", func(context.Context, struct{}) (bites.Created[string], error) {
			n++
			if n == 1 {
				return bites.Created[string]{}, bites.Conflict("first")
			}
			return bites.Created[string]{Body: "second"}, nil
		}, bites.Use(bites.MiddlewareFunc(func(ctx context.Context, _ bites.Request, next bites.Next) (bites.Response, error) {
			first := next.Call(ctx)
			if last := next.Call(ctx); !keepFirst {
				return last, nil
			}
			return first, nil
		})))
	})
	if r := srv.Do(req("GET", "/x")); r.Status != 201 || r.Text() != `"second"` {
		t.Fatalf("the last Response: %d %s", r.Status, r.Text())
	}
	n, keepFirst = 0, true
	wantProblem(t, srv.Do(req("GET", "/x")), 500, `{"title":"Internal Server Error","status":500}`)
	if seen != 500 {
		t.Errorf("the middleware outside saw %d, want the status that was sent", seen)
	}
	if !strings.Contains(logs.String(), "return the Response of the last Call") {
		t.Errorf("not logged: %s", logs.String())
	}
}

// The window is between a look at the layer and entering it, so the goroutine and the middleware
// share one thread and give it up at each step.
func TestAMiddlewareThatReturnsWhileAGoroutineEntersItsNextNeverLetsItInAfterwards(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	var over, late atomic.Bool
	var wg sync.WaitGroup
	srv := start(t, func(app *bites.App) {
		app.Use(bites.MiddlewareFunc(func(ctx context.Context, _ bites.Request, next bites.Next) (bites.Response, error) {
			over.Store(false)
			res := next.Call(ctx)
			over.Store(true)
			return res, nil
		}))
		app.Public().Get("/x", func(context.Context, struct{}) (bites.NoContent, error) {
			for range 3 {
				if over.Load() {
					late.Store(true)
				}
				runtime.Gosched()
			}
			return bites.NoContent{}, nil
		}, bites.Use(bites.MiddlewareFunc(func(ctx context.Context, _ bites.Request, next bites.Next) (bites.Response, error) {
			wg.Go(func() {
				// A Call let in after the request ended finds its state gone and panics here,
				// which would kill the test binary with no word of what it checks.
				defer func() {
					if p := recover(); p != nil {
						t.Errorf("a Call entered after its middleware had returned and panicked: %v", p)
					}
				}()
				next.Call(ctx)
			})
			runtime.Gosched()
			return bites.Response{}, bites.ServiceUnavailable("too slow")
		})))
	})
	for range 200 {
		if r := srv.Do(req("GET", "/x")); r.Status != 503 {
			t.Fatalf("%d %s", r.Status, r.Text())
		}
		wg.Wait()
		if late.Load() {
			t.Fatal("the handler ran, or still ran, after its middleware had returned")
		}
	}
}

func TestANextKeptFromAnEarlierRequestRunsNothingInsideTheLayerOfALaterOne(t *testing.T) {
	var kept []bites.Next
	runs := 0
	srv := start(t, func(app *bites.App) {
		app.Public().Get("/x", func(context.Context, struct{}) (bites.NoContent, error) {
			runs++
			return bites.NoContent{}, nil
		}, bites.Use(bites.MiddlewareFunc(func(ctx context.Context, _ bites.Request, next bites.Next) (bites.Response, error) {
			for _, n := range kept { // this request's layer is open, and is the one an earlier Next points at
				if res := n.Call(ctx); res.Status() != 500 {
					t.Errorf("a kept Next answered %d, want 500", res.Status())
				}
			}
			kept = append(kept, next)
			return next.Call(ctx), nil
		})))
	})
	c := srv.Conn("203.0.113.9:4000")
	defer c.Close()
	for range 5 {
		fmt.Fprint(c, "GET /x HTTP/1.1\r\nHost: a\r\n\r\n")
		if r := srv.ReadResponse(c, false); r.Status != 204 {
			t.Fatalf("%d %s", r.Status, r.Text())
		}
	}
	if runs != 5 {
		t.Fatalf("the handler ran %d times for 5 requests", runs)
	}
}

// A 1xx announces an answer and is none: the client reads the next one on the connection as this
// request's.
func TestAMiddlewareThatAnswers103IsALogged500(t *testing.T) {
	for _, status := range []int{100, 101, 103, 199} {
		srv, logs := startLogged(t, func(app *bites.App) {
			app.Use(bites.MiddlewareFunc(func(ctx context.Context, r bites.Request, next bites.Next) (bites.Response, error) {
				if r.Path() == "/fresh" {
					return bites.NewResponse(status), nil
				}
				res := next.Call(ctx)
				res.SetStatus(status)
				return res, nil
			}))
			app.Public().Get("/x", ok[Empty])
		})
		for _, path := range []string{"/fresh", "/x"} {
			c := srv.Conn("203.0.113.9:4000")
			fmt.Fprintf(c, "GET %s HTTP/1.1\r\nHost: a\r\n\r\n", path)
			if r := srv.ReadResponse(c, false); r.Status != 500 {
				t.Errorf("%d from %s: the answer is a %d, want 500", status, path, r.Status)
			}
			c.Close()
		}
		if n := strings.Count(logs.String(), "that is not a status"); n != 2 {
			t.Errorf("%d: logged %d times, want 2: %s", status, n, logs.String())
		}
	}
}
