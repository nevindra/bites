package bites_test

import (
	"context"
	"fmt"
	"log/slog"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
)

// The types a Provider fills in these tests. Session comes from a header; Caller and Org are built
// from the Session, so a route that asks for both runs the Session Provider once.
type (
	Session struct{ Token string }
	Caller  struct{ Name string }
	Org     struct{ Slug string }
)

func sessionFromHeader(n *atomic.Int32) func(context.Context, bites.Request) (Session, error) {
	return func(_ context.Context, req bites.Request) (Session, error) {
		if n != nil {
			n.Add(1)
		}
		tok := req.Header("authorization")
		if tok == "" {
			return Session{}, bites.Unauthorized("no session")
		}
		return Session{Token: tok}, nil
	}
}

func callerFromSession(_ context.Context, deps struct {
	Req     bites.Request
	Session Session
}) (Caller, error) {
	deps.Req.AddLogAttrs(slog.String("caller", "user-"+deps.Session.Token))
	return Caller{Name: "user-" + deps.Session.Token}, nil
}

func orgFromSession(_ context.Context, deps struct{ S Session }) (Org, error) {
	return Org{Slug: "org-" + deps.S.Token}, nil
}

type Me struct {
	Caller  Caller
	Verbose bites.Opt[bool] `query:"verbose"`
}

type meOut struct {
	Name    string `json:"name"`
	Verbose bool   `json:"verbose"`
}

func me(_ context.Context, in Me) (meOut, error) {
	return meOut{Name: in.Caller.Name, Verbose: in.Verbose.Or(false)}, nil
}

func withAuth(tok string) bitetest.Request {
	return bitetest.Request{Method: "GET", Target: "/me", Header: map[string][]string{"Authorization": {tok}}}
}

func TestAFieldOfAProvidedTypeIsFilledByItsProviderAlongsideTheSections(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Provide(sessionFromHeader(nil))
		app.Provide(callerFromSession)
		app.Public().Get("/me", me)
	})
	r := srv.Do(bitetest.Request{Method: "GET", Target: "/me?verbose=true", Header: map[string][]string{"Authorization": {"ada"}}})
	if r.Status != 200 || r.Text() != `{"name":"user-ada","verbose":true}` {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

func TestAProviderThatReturnsAnErrorAnswersWithItAndTheHandlerNeverRuns(t *testing.T) {
	var ran atomic.Bool
	srv := start(t, func(app *bites.App) {
		app.Provide(sessionFromHeader(nil))
		app.Provide(callerFromSession)
		app.Public().Get("/me", func(ctx context.Context, in Me) (meOut, error) { ran.Store(true); return me(ctx, in) })
	})
	wantProblem(t, srv.Do(req("GET", "/me")), 401, `{"title":"Unauthorized","status":401,"detail":"no session"}`)
	if ran.Load() {
		t.Fatal("the handler ran after its Provider refused the request")
	}
}

func TestAProviderRunsBeforeTheInputIsDecodedSoARejectedCallerIsNotToldTheBodyIsWrong(t *testing.T) {
	type Rename struct {
		Caller Caller
		Body   struct{ Name string }
	}
	srv := start(t, func(app *bites.App) {
		app.Provide(sessionFromHeader(nil))
		app.Provide(callerFromSession)
		app.Public().Post("/me", echo[Rename])
	})
	r := srv.Do(jsonReq("POST", "/me", `{"name":`))
	if r.Status != 401 {
		t.Fatalf("a malformed body from a caller with no session: %d %s, want the Provider's 401", r.Status, r.Text())
	}
}

func TestEachProviderRunsOnceARequestEvenWhenTwoProvidersNeedItsType(t *testing.T) {
	type Both struct {
		Caller Caller
		Org    Org
	}
	var sessions atomic.Int32
	srv := start(t, func(app *bites.App) {
		app.Provide(sessionFromHeader(&sessions))
		app.Provide(callerFromSession)
		app.Provide(orgFromSession)
		app.Public().Get("/me", echo[Both])
	})
	r := srv.Do(withAuth("ada"))
	if r.Status != 200 || r.Text() != `{"caller":{"name":"user-ada"},"org":{"slug":"org-ada"}}` {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	if n := sessions.Load(); n != 1 {
		t.Fatalf("the Session Provider ran %d times for one request, want once", n)
	}
}

func TestAProviderNoFieldOfTheRouteNeedsDoesNotRun(t *testing.T) {
	var sessions atomic.Int32
	srv := start(t, func(app *bites.App) {
		app.Provide(sessionFromHeader(&sessions))
		app.Public().Get("/open", ok[Empty])
	})
	if r := srv.Do(req("GET", "/open")); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	if n := sessions.Load(); n != 0 {
		t.Fatalf("the Session Provider ran %d times for a route that does not ask for it", n)
	}
}

func TestProvidersRunAfterTheGroupAndRouteMiddlewareAndBeforeTheHandler(t *testing.T) {
	var tr trail
	srv := start(t, func(app *bites.App) {
		app.Use(tr.tag("app"))
		g := app.Public().Group("/api")
		g.Use(tr.tag("group"))
		g.Provide(func(_ context.Context, _ struct{}) (Session, error) {
			tr.add("session")
			return Session{Token: "t"}, nil
		})
		g.Get("/me", func(_ context.Context, in struct{ S Session }) (struct{}, error) {
			tr.add("handler")
			return struct{}{}, nil
		}, bites.Use(tr.tag("route")))
	})
	if r := srv.Do(req("GET", "/api/me")); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	want := "app> group> route> session handler <route <group <app"
	if got := tr.String(); got != want {
		t.Fatalf("order:\n got  %s\n want %s", got, want)
	}
}

func TestAProviderOfAGroupCoversItsRoutesAndNotTheRoutesOutsideIt(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		g := app.Public().Group("/in")
		g.Provide(func(context.Context, struct{}) (Session, error) { return Session{Token: "g"}, nil })
		g.Get("/s", echo[struct{ Session Session }])
	})
	if r := srv.Do(req("GET", "/in/s")); r.Status != 200 || r.Text() != `{"session":{"token":"g"}}` {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	got := recoverMessage(func() {
		a := bites.New(bites.Options{Clock: bitetest.NewClock()})

		a.Public().Group("/in").Provide(sessionFromHeader(nil))
		a.Public().Get("/out", echo[struct{ Session Session }])
		checked(a)
	})
	if !strings.Contains(got, "GET /out: Input.Session has no source: give it a path, query, header or cookie tag, name it Body or Form, or provide its type Session with app.Provide") {
		t.Fatalf("a route outside the group: %q", got)
	}
}

func TestARouterProviderReplacesTheAppsThereAndTheProvidersThatNeedItSeeTheReplacement(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Provide(sessionFromHeader(nil))
		app.Provide(callerFromSession)
		app.Public().Get("/me", me)
		test := app.Public().Group("/test")
		test.Provide(func(context.Context, struct{}) (Session, error) { return Session{Token: "fake"}, nil })
		test.Get("/me", me)
	})
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/test/me"}); r.Status != 200 || r.Text() != `{"name":"user-fake","verbose":false}` {
		t.Fatalf("under the override: %d %s", r.Status, r.Text())
	}
	wantProblem(t, srv.Do(req("GET", "/me")), 401, `{"title":"Unauthorized","status":401,"detail":"no session"}`)
}

func TestAProviderOfARouterCoversTheRoutesOfThatRouterAndOfTheRoutersMadeFromIt(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		r := app.Public()
		r.Provide(func(context.Context, struct{}) (Session, error) { return Session{Token: "r"}, nil })
		r.Get("/s", echo[struct{ Session Session }])
		r.Group("/inner").Get("/s", echo[struct{ Session Session }])
	})
	for _, target := range []string{"/s", "/inner/s"} {
		if r := srv.Do(req("GET", target)); r.Status != 200 || r.Text() != `{"session":{"token":"r"}}` {
			t.Fatalf("%s: %d %s", target, r.Status, r.Text())
		}
	}
}

func TestACheckLogsEachRouterProviderThatReplacesAnotherWithBothLines(t *testing.T) {
	srv, lb := startLogged(t, func(app *bites.App) {
		app.Provide(sessionFromHeader(nil))
		g := app.Public().Group("/test")
		g.Provide(func(context.Context, struct{}) (Session, error) { return Session{Token: "fake"}, nil })
		g.Get("/s", echo[struct{ Session Session }])
	})
	_ = srv
	if got := lb.String(); !strings.Contains(got, "replaces another") || !strings.Contains(got, "provide_test.go:") || !strings.Contains(got, "type=Session") {
		t.Fatalf("the log does not say which Provider replaced which:\n%s", got)
	}
}

func TestWhatAProviderAddsToTheLogRecordIsReadByAMiddlewareThatRanBeforeIt(t *testing.T) {
	var seen atomic.Value
	srv := start(t, func(app *bites.App) {
		app.Use(bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
			res := next.Call(ctx)
			var buf [4]slog.Attr
			attrs := req.AppendLogAttrs(buf[:0])
			var b strings.Builder
			for _, a := range attrs {
				b.WriteString(a.String() + ";")
			}
			seen.Store(b.String())
			return res, nil
		}))
		app.Provide(sessionFromHeader(nil))
		app.Provide(callerFromSession)
		app.Public().Get("/me", me)
	})
	if r := srv.Do(withAuth("ada")); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	if got := seen.Load(); got != "caller=user-ada;" {
		t.Fatalf("attributes seen by the access-log position: %q", got)
	}
	srv.Do(withAuth("bob"))
	if got := seen.Load(); got != "caller=user-bob;" {
		t.Fatalf("the next request starts with no attributes of the last one: %q", got)
	}
}

func TestAPanicInAProviderIsA500AndTheConnectionServesTheNextRequest(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Provide(func(context.Context, struct{}) (Session, error) { panic("boom") })
		app.Public().Get("/s", echo[struct{ Session Session }])
		app.Public().Get("/ok", ok[Empty])
	})
	if r := srv.Do(req("GET", "/s")); r.Status != 500 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	if r := srv.Do(req("GET", "/ok")); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

// Grow is provided by a Provider that grows the goroutine's stack and runs a collection, between
// the Provider of Session and the one of Caller that reads it.
type Grow struct{ Depth int }

//go:noinline
func deep(n int) int {
	var pad [256]byte
	pad[n%256] = byte(n)
	if n == 0 {
		runtime.GC()
		return int(pad[0])
	}
	return deep(n-1) + int(pad[n%256]&0)
}

func TestAProviderValueSurvivesTheStackGrowingAndACollectionWhileLaterProvidersRun(t *testing.T) {
	type Deep struct {
		S      Session
		G      Grow
		Caller Caller
	}
	srv := start(t, func(app *bites.App) {
		app.Provide(func(_ context.Context, req bites.Request) (Session, error) {
			return Session{Token: strings.Repeat(req.Header("authorization"), 2)}, nil
		})
		app.Provide(func(context.Context, struct{}) (Grow, error) { return Grow{Depth: deep(2000)}, nil })
		app.Provide(callerFromSession)
		app.Public().Get("/me", echo[Deep])
	})
	for range 3 {
		r := srv.Do(withAuth("ada"))
		if r.Status != 200 || r.Text() != `{"s":{"token":"adaada"},"g":{"depth":0},"caller":{"name":"user-adaada"}}` {
			t.Fatalf("%d %s", r.Status, r.Text())
		}
	}
}

func TestAStreamOfARouteWithProvidersSeesTheProvidedValuesAfterTheProvidersHaveReturned(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Provide(sessionFromHeader(nil))
		app.Provide(callerFromSession)
		app.Public().Get("/me", func(_ context.Context, in Me) (bites.Events[string], error) {
			return bites.Events[string]{Run: func(_ context.Context, e bites.EventSender[string]) error {
				deep(500) // the stack of the Providers' steps is gone; grow it over where they were
				return e.Send(in.Caller.Name)
			}}, nil
		})
	})
	r := srv.Do(withAuth("ada"))
	if r.Status != 200 || r.Text() != "data: user-ada\n\n" {
		t.Fatalf("%d %q", r.Status, r.Text())
	}
	wantProblem(t, srv.Do(bitetest.Request{Method: "GET", Target: "/me"}), 401, `{"title":"Unauthorized","status":401,"detail":"no session"}`)
}

// sessionService is a service struct whose methods are Providers, the way a handler reaches a
// service through a method value (ADR 0014).
type sessionService struct{ prefix string }

func (s *sessionService) FromHeader(_ context.Context, req bites.Request) (Session, error) {
	tok := req.Header("authorization")
	if tok == "" {
		return Session{}, bites.Unauthorized("no session")
	}
	return Session{Token: s.prefix + tok}, nil
}

func (s sessionService) Fake(context.Context, struct{}) (Session, error) {
	return Session{Token: s.prefix + "fake"}, nil
}

func (s *sessionService) Caller(_ context.Context, deps struct{ Session Session }) (Caller, error) {
	return Caller{Name: "user-" + deps.Session.Token}, nil
}

func (s *sessionService) Org(_ context.Context, deps struct{ Session Session }) (Org, error) {
	return Org{Slug: "org-" + deps.Session.Token}, nil
}

func TestAMethodValueIsAProviderOnTheAppAndOnARouterAndARouterOneReplacesTheApps(t *testing.T) {
	svc := &sessionService{prefix: "s:"}
	srv := start(t, func(app *bites.App) {
		app.Provide(svc.FromHeader)
		app.Provide(svc.Caller)
		app.Public().Get("/me", me)
		route := app.Public().Group("/route")
		route.Provide(sessionService{prefix: "r:"}.Fake)
		route.Get("/me", me)
		test := app.Public().Group("/test")
		test.Provide(sessionService{prefix: "g:"}.Fake)
		test.Get("/me", me)
		org := app.Public().Group("/org")
		org.Provide(svc.Org)
		org.Get("/s", echo[struct{ Org Org }])
		one := app.Public().Group("/one")
		one.Provide(svc.Org)
		one.Get("/o", echo[struct{ Org Org }])
	})
	if r := srv.Do(withAuth("ada")); r.Status != 200 || r.Text() != `{"name":"user-s:ada","verbose":false}` {
		t.Fatalf("the app's Providers: %d %s", r.Status, r.Text())
	}
	wantProblem(t, srv.Do(req("GET", "/me")), 401, `{"title":"Unauthorized","status":401,"detail":"no session"}`)
	if r := srv.Do(req("GET", "/route/me")); r.Status != 200 || r.Text() != `{"name":"user-r:fake","verbose":false}` {
		t.Fatalf("a Router of its own: %d %s", r.Status, r.Text())
	}
	if r := srv.Do(req("GET", "/test/me")); r.Status != 200 || r.Text() != `{"name":"user-g:fake","verbose":false}` {
		t.Fatalf("a group's replacement: %d %s", r.Status, r.Text())
	}
	for _, target := range []string{"/org/s", "/one/o"} {
		if r := srv.Do(bitetest.Request{Method: "GET", Target: target, Header: map[string][]string{"Authorization": {"ada"}}}); r.Status != 200 || r.Text() != `{"org":{"slug":"org-s:ada"}}` {
			t.Fatalf("%s, a Provider of a Router: %d %s", target, r.Status, r.Text())
		}
	}
}

// ---- a Provider's own header, cookie and query fields (ADR 0023) ----

type Tenant struct{ ID string }

type tenantSlug string

func tenantFromHeader(_ context.Context, deps struct {
	XTenant tenantSlug `header:"X-Tenant" validate:"min=2,max=20"`
}) (Tenant, error) {
	return Tenant{ID: string(deps.XTenant)}, nil
}

type InTenant struct{ T Tenant }

func TestAProvidersHeaderFieldIsDecodedAndCheckedAsTheInputsWouldBe(t *testing.T) {
	ran := false
	srv := start(t, func(app *bites.App) {
		app.Provide(tenantFromHeader)
		app.Public().Get("/t", func(_ context.Context, in InTenant) (Tenant, error) { ran = true; return in.T, nil })
	})
	wantProblem(t, srv.Do(req("GET", "/t")), 400,
		`{"title":"Bad Request","status":400,"detail":"header.X-Tenant: required","errors":[{"location":"header.X-Tenant","message":"required","rule":"required"}]}`)
	wantProblem(t, srv.Do(bitetest.Request{Method: "GET", Target: "/t", Header: map[string][]string{"X-Tenant": {"a"}}}), 400,
		`{"title":"Bad Request","status":400,"detail":"header.X-Tenant: must be between 2 and 20 characters","errors":[{"location":"header.X-Tenant","message":"must be between 2 and 20 characters","rule":"length","min":2,"max":20}]}`)
	if ran {
		t.Fatal("the handler ran after its Provider's header failed")
	}
	r := srv.Do(bitetest.Request{Method: "GET", Target: "/t", Header: map[string][]string{"X-Tenant": {"acme"}}})
	if r.Status != 200 || r.Text() != `{"id":"acme"}` {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

func TestTheAPIDocumentStatesTheHeaderAProviderReadsOnceBesideTheInputs(t *testing.T) {
	doc := docOf(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Provide(tenantFromHeader)
		app.Public().Get("/t", func(_ context.Context, in struct {
			T       Tenant
			XTenant bites.Opt[string] `header:"X-Tenant"`
		}) (Tenant, error) {
			return in.T, nil
		})
	})
	op := doc["paths"].(map[string]any)["/t"].(map[string]any)["get"].(map[string]any)
	params := op["parameters"].([]any)
	if len(params) != 1 {
		t.Fatalf("parameters: %v", params)
	}
	p := params[0].(map[string]any)
	if p["in"] != "header" || p["name"] != "X-Tenant" || p["required"] != true {
		t.Fatalf("%v", p)
	}
	if _, ok := op["responses"].(map[string]any)["400"]; !ok {
		t.Fatalf("no 400: %v", op["responses"])
	}
}

type viewer struct{ Name string }

// viewerFromTicket reads a ticket from the query, as a browser's EventSource or WebSocket sends it.
func viewerFromTicket(_ context.Context, deps struct {
	Ticket bites.Opt[string] `query:"ticket"`
}) (viewer, error) {
	t, ok := deps.Ticket.Get()
	if !ok || t != "good" {
		return viewer{}, bites.Unauthorized("open the stream with ?ticket=")
	}
	return viewer{Name: "ada"}, nil
}

func TestAProviderReadsATicketFromTheQueryOfAWebSocketAndAnEventStreamRoute(t *testing.T) {
	var doc string
	srv := start(t, func(app *bites.App) {
		app.Provide(viewerFromTicket)
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Public().Get("/feed", func(_ context.Context, in struct {
			V     viewer
			Since bites.Opt[int64] `query:"since"`
		}) (bites.Events[string], error) {
			return bites.Events[string]{Run: func(ctx context.Context, e bites.EventSender[string]) error {
				return e.Send(in.V.Name)
			}}, nil
		}, bites.RejectUnknownQueryKeys())
		app.Public().WebSocket("/ws", func(_ context.Context, in struct{ V viewer }, _ *bites.Socket[string]) (bites.SendOnly, error) {
			return bites.SendOnly{}, nil
		})
	})
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/feed?since=3"}); r.Status != 401 {
		t.Fatalf("no ticket: %d %s", r.Status, r.Text())
	}
	ev := srv.Events("/feed?ticket=good&since=3").Next()
	if ev.Data != "ada" {
		t.Fatalf("a ticket, and a strict query that lets the Provider's key through: %+v", ev)
	}
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/feed?ticket=good&other=1"}); r.Status != 400 || !strings.Contains(r.Text(), "query.other") {
		t.Fatalf("a key neither reads is still refused: %d %s", r.Status, r.Text())
	}
	if _, r := srv.TryDial("/ws"); r.Status != 401 {
		t.Fatalf("a WebSocket with no ticket: %d %s", r.Status, r.Text())
	}
	srv.Dial("/ws?ticket=good").Leave()
	doc = srv.Do(bitetest.Request{Method: "GET", Target: "/openapi.json"}).Text()
	if strings.Count(doc, `"in":"query","name":"ticket"`) != 2 {
		t.Fatalf("the document states the ticket on the stream and the WebSocket: %s", doc)
	}
}

// growStack forces Go's copystack to relocate the goroutine's stack and runs GC so any dangling
// heap-to-stack pointer inside a heap-escaped provFrame trips the runtime immediately.
func forceStackGrowth(depth int) int {
	var buf [512]byte
	buf[0] = byte(depth)
	if depth <= 0 {
		runtime.GC()
		return int(buf[0])
	}
	return int(buf[0]) + forceStackGrowth(depth-1)
}

func TestWebSocketAndGuardProvidersSurviveStackGrowthAndGC(t *testing.T) {
	type wsTok struct{ Value string }
	type wsActor struct {
		Name string
		Tags []string
	}
	var guard bites.Guard
	srv := start(t, func(app *bites.App) {
		app.Provide(func(_ context.Context, req bites.Request) (wsTok, error) {
			_ = forceStackGrowth(64)
			return wsTok{Value: req.Header("X-Tok")}, nil
		})
		app.Provide(func(_ context.Context, in struct {
			Tok wsTok
		}) (wsActor, error) {
			_ = forceStackGrowth(96)
			return wsActor{Name: "user-" + in.Tok.Value, Tags: []string{in.Tok.Value}}, nil
		})
		pol := bites.Allow(func(_ context.Context, in struct {
			Actor wsActor
		}) error {
			_ = forceStackGrowth(96)
			if in.Actor.Name != "user-ok" || len(in.Actor.Tags) != 1 || in.Actor.Tags[0] != "ok" {
				return bites.Forbidden("bad actor")
			}
			return nil
		})
		guard = app.Guard(pol)
		app.Require(pol).WebSocket("/ws", func(_ context.Context, in struct {
			Actor wsActor
		}, s *bites.Socket[string]) (bites.SendOnly, error) {
			_ = forceStackGrowth(64)
			if err := s.Send(in.Actor.Name); err != nil {
				return bites.SendOnly{}, err
			}
			return bites.SendOnly{}, nil
		})
	})

	authed := srv.WithHeader("X-Tok", "ok")
	for range 20 {
		w := authed.Dial("/ws")
		if got := w.Read[string](); got != "user-ok" {
			t.Fatalf("ws actor = %q, want user-ok", got)
		}
		w.Leave()
		if err := guard.Check(context.Background(), bites.GuardRequest{
			Method: "GET",
			Path:   "/ws",
			Header: bites.Header{"X-Tok": {"ok"}},
		}); err != nil {
			t.Fatalf("guard.Check: %v", err)
		}
		runtime.GC()
	}
}

func TestAPostPolicyProviderWithOptDependenciesOnLazyAnyOfProvidersMaterializesThem(t *testing.T) {
	type sessAuth struct{ User string }
	type tokAuth struct{ User string }
	type actor struct{ Who string }

	srv := start(t, func(app *bites.App) {
		app.Provide(func(_ context.Context, req bites.Request) (sessAuth, error) {
			v := req.Header("X-Sess")
			if v == "" {
				return sessAuth{}, fmt.Errorf("%w: %w", bites.ErrNoCredential, bites.Unauthorized("no session"))
			}
			if v != "good-sess" {
				return sessAuth{}, bites.Unauthorized("bad session")
			}
			return sessAuth{User: "sess-alice"}, nil
		})
		app.Provide(func(_ context.Context, req bites.Request) (tokAuth, error) {
			v := req.Header("X-Tok")
			if v == "" {
				return tokAuth{}, fmt.Errorf("%w: %w", bites.ErrNoCredential, bites.Unauthorized("no token"))
			}
			if v != "good-tok" {
				return tokAuth{}, bites.Unauthorized("bad token")
			}
			return tokAuth{User: "tok-bob"}, nil
		})
		app.Provide(func(_ context.Context, in struct {
			Sess bites.Opt[sessAuth]
			Tok  bites.Opt[tokAuth]
		}) (actor, error) {
			if tok, ok := in.Tok.Get(); ok {
				return actor{Who: tok.User}, nil
			}
			if sess, ok := in.Sess.Get(); ok {
				return actor{Who: sess.User}, nil
			}
			return actor{}, fmt.Errorf("%w: %w", bites.ErrNoCredential, bites.Unauthorized("no auth"))
		})
		bySess := bites.Authenticated[sessAuth]()
		byTok := bites.Authenticated[tokAuth]()
		app.Require(bites.AnyOf(bySess, byTok)).Get("/me", func(_ context.Context, in struct {
			Actor actor
		}) (string, error) {
			return in.Actor.Who, nil
		})
	})

	t.Run("first alternative wins while second is absent", func(t *testing.T) {
		got := srv.WithHeader("X-Sess", "good-sess").Get("/me").Expect(200).JSON[string]()
		if got != "sess-alice" {
			t.Fatalf("got %q, want sess-alice", got)
		}
	})
	t.Run("second alternative wins while first is absent", func(t *testing.T) {
		got := srv.WithHeader("X-Tok", "good-tok").Get("/me").Expect(200).JSON[string]()
		if got != "tok-bob" {
			t.Fatalf("got %q, want tok-bob", got)
		}
	})
	t.Run("a bad second credential beside a good first is still a 401", func(t *testing.T) {
		srv.WithHeader("X-Sess", "good-sess").WithHeader("X-Tok", "bad-tok").Get("/me").Expect(401)
	})
	t.Run("both valid credentials are visible to the post-policy provider", func(t *testing.T) {
		got := srv.WithHeader("X-Sess", "good-sess").WithHeader("X-Tok", "good-tok").Get("/me").Expect(200).JSON[string]()
		if got != "tok-bob" {
			t.Fatalf("got %q, want tok-bob", got)
		}
	})
}
