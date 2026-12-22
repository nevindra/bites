package bites_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"
	"uuid"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/observe"
	"github.com/nevindra/bites/seal"
	"github.com/nevindra/bites/stdhttp"
)

func TestAnUnknownPathIsA404AsProblemJSON(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Get("/users/{id}", getUser) })
	wantProblem(t, srv.Do(req("GET", "/nope")), 404, `{"title":"Not Found","status":404}`)
}

func TestAPathThatExistsForOtherMethodsIsA405WithAllow(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Get("/users/{id}", getUser)
		app.Public().Delete("/users/{id}", func(context.Context, GetUser) (bites.NoContent, error) { return bites.NoContent{}, nil })
	})
	r := srv.Do(req("POST", "/users/1"))
	wantProblem(t, r, 405, `{"title":"Method Not Allowed","status":405}`)
	if got := r.Get("allow"); got != "DELETE, GET, HEAD" {
		t.Fatalf("Allow: %q", got)
	}
}

func TestAPathThatIsNotNormalisedIsA400AndIsNeverRedirected(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Get("/users/{id}", getUser) })
	wantProblem(t, srv.Do(req("GET", "/users//1")), 400, `{"title":"Bad Request","status":400,"detail":"the path is not normalised","errors":[]}`)
	wantProblem(t, srv.Do(req("GET", "/users/1/")), 404, `{"title":"Not Found","status":404}`)
}

func TestAGETRouteAnswersHEADWithTheHeadersAndNoBody(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Get("/users/{id}", getUser) })
	r := srv.Do(req("HEAD", "/users/1"))
	if r.Status != 200 || len(r.Body) != 0 || r.Get("content-length") == "" || r.Get("content-length") == "0" {
		t.Fatalf("%d %v %q", r.Status, r.Header, r.Body)
	}
}

func TestOPTIONSStarListsTheMethodsTheAppServes(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Get("/a/{id}", getUser)
		app.Public().Post("/b", ok[none])
	})
	c := srv.Conn("203.0.113.9:1")
	c.Write([]byte("OPTIONS * HTTP/1.1\r\nHost: x\r\n\r\n"))
	r := srv.ReadResponse(c, false)
	if r.Status != 204 || r.Get("allow") != "GET, HEAD, OPTIONS, POST" {
		t.Fatalf("%d %v", r.Status, r.Header)
	}
}

func TestAGroupPrefixesItsRoutesAndNests(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		admin := app.Public().Group("/admin")
		admin.Get("/users/{id}", getUser)
		admin.Group("/v2").Get("/users/{id}", getUser)
	})
	for _, p := range []string{"/admin/users/1", "/admin/v2/users/1"} {
		if r := srv.Do(req("GET", p)); r.Status != 200 {
			t.Errorf("%s: %d %s", p, r.Status, r.Text())
		}
	}
	if r := srv.Do(req("GET", "/users/1")); r.Status != 404 {
		t.Errorf("the unprefixed path: %d", r.Status)
	}
}

func TestAMethodValueIsARoute(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Get("/users/{id}", (&usersService{prefix: "svc-"}).Get) })
	if r := srv.Do(req("GET", "/users/9")); r.Text() != `"svc-9"` {
		t.Fatalf("%s", r.Text())
	}
}

type usersService struct{ prefix string }

func (u *usersService) Get(_ context.Context, in GetUser) (string, error) {
	return u.prefix + strings.TrimSpace(itoa(in.ID)), nil
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}

func TestAddingARouteAfterCheckPanicsNamingWhereItWasCalled(t *testing.T) {
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})

	pub := app.Public()
	pub.Get("/a/{id}", getUser)
	srv := bitetest.New(t, app)
	srv.Do(req("GET", "/a/1"))
	msg := inThisDir(recoverMessage(func() { pub.Get("/b", ok[none]) }))
	if !strings.HasPrefix(msg, "route GET /b registered at routing_test.go:") || !strings.HasSuffix(msg, "after Check, which has compiled every route already: add every route before Check, ListenAndServe, Serve or bitetest.New") {
		t.Fatalf("%q", msg)
	}
	msg = recoverMessage(func() { app.Public() })
	if !strings.HasPrefix(msg, "app: Public is called after Check, which has compiled every route already") {
		t.Fatalf("%q", msg)
	}
}

func TestNewReadsNoGlobalStateTwoAppsAreIndependent(t *testing.T) {
	a := start(t, func(app *bites.App) { app.Public().Get("/only-a", ok[none]) })
	b := start(t, func(app *bites.App) { app.Public().Get("/only-b", ok[none]) })
	if a.Do(req("GET", "/only-b")).Status != 404 || b.Do(req("GET", "/only-a")).Status != 404 {
		t.Fatal("routes leaked between apps")
	}
}

func TestABodyThatIsSentTooSlowlyIsA408WhenTheFakeClockPassesTheRoutesDeadline(t *testing.T) {
	clk := bitetest.NewClock()
	app := bites.New(bites.Options{Clock: clk, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

	app.Public().Post("/c", echo[Create], bites.BodyTimeout(2*time.Second))
	srv := bitetest.New(t, app)
	c := srv.Conn("203.0.113.9:1")
	fmt.Fprint(c, "POST /c HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nContent-Length: 40\r\n\r\n{")
	deadline := clk.Now().Add(2 * time.Second)
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		if n, ok := clk.Next(); ok && n.Equal(deadline) {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the route never armed its body deadline")
		}
	}
	clk.Advance(3 * time.Second)
	r := srv.ReadResponse(c, false)
	wantProblem(t, r, 408, `{"title":"Request Timeout","status":408,"detail":"request body too slow"}`)
}

func TestAShutdownEndsServeWhichReturnsNilAfterACleanDrain(t *testing.T) {
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

	app.Public().Get("/a/{id}", getUser)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	done := make(chan error, 1)
	go func() { done <- app.Serve(context.Background(), ln) }()
	var conn net.Conn
	for range 100 {
		if conn, err = net.Dial("tcp", ln.Addr().String()); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	fmt.Fprint(conn, "GET /a/5 HTTP/1.1\r\nHost: x\r\n\r\n")
	buf := make([]byte, 512)
	n, _ := conn.Read(buf)
	if !strings.HasPrefix(string(buf[:n]), "HTTP/1.1 200 OK") {
		t.Fatalf("%s", buf[:n])
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := bites.ShutdownForTest(app, ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("Serve returned %v, want nil after a clean drain", err)
	}
}

const smallBody = `{"name":"Ada","bio":null,"items":[]}`

func postStatus(srv *bitetest.Client, path, body string) int {
	return srv.Do(jsonReq("POST", path, body)).Status
}

func TestARouteOptionAppliesToTheRoutesItIsGivenToAndNotToTheOthers(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		opts := []bites.RouteOption{bites.MaxBody(10), bites.AcceptUnknownMembers()}
		g := app.Public().Group("/g")
		g.Post("/a", echo[Create], opts...)
		g.Group("/n").Post("/b", echo[Create], opts...)
		app.Public().Post("/outside", echo[Create])
	})
	for _, p := range []string{"/g/a", "/g/n/b"} {
		wantProblem(t, srv.Do(jsonReq("POST", p, smallBody)), 413, `{"title":"Content Too Large","status":413,"detail":"request body too large: this route reads at most 10 bytes"}`)
	}
	if got := postStatus(srv, "/outside", smallBody); got != 200 {
		t.Errorf("a route without the option: %d", got)
	}
}

func TestABodyOverARoutesMaxBodyIsA413AndAnAcceptUnknownMembersOptionReachesIt(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Group("/g").Post("/a", echo[Create], bites.MaxBody(100), bites.AcceptUnknownMembers())
		app.Public().Post("/strict", echo[Create])
	})
	extra := `{"name":"Ada","bio":null,"items":[],"zzz":1}`
	if got := postStatus(srv, "/g/a", extra); got != 200 {
		t.Errorf("an unknown member on the route that accepts them: %d", got)
	}
	if got := postStatus(srv, "/strict", extra); got != 400 {
		t.Errorf("an unknown member on a route that does not: %d", got)
	}
	if got := postStatus(srv, "/g/a", strings.Repeat(" ", 200)+smallBody); got != 413 {
		t.Errorf("a body over the route's MaxBody: %d", got)
	}
}

func TestALaterOptionOfARouteBeatsAnEarlierOneOfTheSameKind(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		tight := []bites.RouteOption{bites.MaxBody(10)}
		g := app.Public().Group("/g")
		g.Post("/tight", echo[Create], tight...)
		g.Post("/wide", echo[Create], append(tight, bites.MaxBody(1000))...)
	})
	if got := postStatus(srv, "/g/tight", smallBody); got != 413 {
		t.Errorf("the first limit: %d", got)
	}
	if got := postStatus(srv, "/g/wide", smallBody); got != 200 {
		t.Errorf("the later limit: %d", got)
	}
}

func TestTheStartUpLogNamesEveryLimitAndMarksTheOnesTheUserSet(t *testing.T) {
	srv, lb := startLogged(t, func(app *bites.App) { app.Public().Get("/a/{id}", getUser) },
		func(o *bites.Options) {
			o.Limits = bites.Limits{MaxBody: 2048, IdleTimeout: 5 * time.Second, MaxConns: 77, HandshakeTimeout: 3 * time.Second}
		})
	srv.Do(req("GET", "/a/1")) // Serve runs in a goroutine; an answered request means it has started
	log := lb.String()
	for _, want := range []string{
		`setting="max head bytes" value=8192 source=default`,
		`setting="max header fields" value=100 source=default`,
		`setting="max body bytes" value=2048 source=custom`,
		`setting="head timeout" value=10s source=default`,
		`setting="body timeout" value=30s source=default`,
		`setting="idle timeout" value=5s source=custom`,
		`setting="write timeout" value=30s source=default`,
		`setting="tls handshake timeout" value=3s source=custom`,
		`setting="max connections" value=77 source=custom`,
		`setting="json depth" value=64 source=default`,
		`setting="errors listed in a 400" value=20 source=default`,
	} {
		if !strings.Contains(log, want) {
			t.Errorf("the log lacks %s:\n%s", want, log)
		}
	}
}

func TestTheStartUpLogShowsTheConnectionLimitComputedFromTheFileDescriptorLimit(t *testing.T) {
	srv, lb := startLogged(t, func(app *bites.App) { app.Public().Get("/a/{id}", getUser) })
	srv.Do(req("GET", "/a/1"))
	if log := lb.String(); !strings.Contains(log, `setting="max connections" value=`) || !strings.Contains(log, "source=default") ||
		strings.Contains(log, `setting="max connections" value=0 `) {
		t.Errorf("no effective connection limit in the log:\n%s", log)
	}
}

func TestTheStartUpLogShowsTheTLSHandshakeTimeoutAsADefaultOf10s(t *testing.T) {
	srv, lb := startLogged(t, func(app *bites.App) { app.Public().Get("/a/{id}", getUser) })
	srv.Do(req("GET", "/a/1"))
	if log := lb.String(); !strings.Contains(log, `setting="tls handshake timeout" value=10s source=default`) {
		t.Errorf("no handshake timeout in the log:\n%s", log)
	}
}

func TestAZeroLimitTakesItsDefault(t *testing.T) {
	srv, lb := startLogged(t, func(app *bites.App) { app.Public().Get("/a/{id}", getUser) },
		func(o *bites.Options) {
			o.Limits = bites.Limits{MaxBody: 0, IdleTimeout: 0, MaxConns: 0, HandshakeTimeout: 0}
		})
	srv.Do(req("GET", "/a/1"))
	log := lb.String()
	for _, want := range []string{
		`setting="max body bytes" value=1048576 source=default`,
		`setting="idle timeout" value=1m0s source=default`,
		`setting="tls handshake timeout" value=10s source=default`,
	} {
		if !strings.Contains(log, want) {
			t.Errorf("the log lacks %s:\n%s", want, log)
		}
	}
	if strings.Contains(log, `setting="max connections" value=0 `) {
		t.Errorf("a zero MaxConns stayed zero:\n%s", log)
	}
}

func TestMiddlewareOfARouterRunsBeforeTheRoutesOwnInTheOrderItWasListed(t *testing.T) {
	seen := ""
	mark := func(s string) bites.Middleware {
		return bites.MiddlewareFunc(func(ctx context.Context, r bites.Request, next bites.Next) (bites.Response, error) {
			seen += s
			return next.Call(ctx), nil
		})
	}
	srv := start(t, func(app *bites.App) {
		g := app.Public().Group("/g")
		g.Use(mark("1"), mark("2"), mark("3"))
		g.Get("/x", ok[Empty], bites.Use(mark("4")))
		g.Get("/y", ok[Empty])
	})
	srv.Do(bitetest.Request{Method: "GET", Target: "/g/x"})
	if seen != "1234" {
		t.Fatalf("middleware ran %q, want 1234", seen)
	}
	seen = ""
	srv.Do(bitetest.Request{Method: "GET", Target: "/g/y"})
	if seen != "123" {
		t.Fatalf("middleware ran %q, want 123", seen)
	}
}

func TestRoutesListsEveryRouteInTheOrderItWasRegisteredAsUseEachSeesIt(t *testing.T) {
	var seen []bites.RouteInfo
	var app *bites.App
	room := newRoom()
	start(t, func(a *bites.App) {
		app = a
		a.UseEach(func(r bites.RouteInfo) (bites.Middleware, error) { seen = append(seen, r); return nil, nil })
		a.Public().OpenAPI("/openapi.json", bites.Info{Title: "T", Version: "1"})
		observe.ServeMetrics(a.Public(), "/metrics", observe.NewMetrics())
		a.Public().Get("/ping", ok[Empty], bites.OperationID("ping"))
		api := a.Public().Group("/api")
		api.Get("/users", ok[Empty], bites.Tag("api"), bites.Tag("users"))
		a.Public().WebSocket("/rooms/{id}", room.join)
		a.Public().Static("/assets", bites.Static{FS: staticFS(t)})
		stdhttp.Handle(a.Public(), "/debug/", http.NotFoundHandler())
	})
	got := app.Routes()
	if len(got) != 6+len(stdhttp.Methods()) || !reflect.DeepEqual(got, seen) {
		t.Fatalf("Routes() = %+v\nUseEach saw %+v", got, seen)
	}
	want := []string{"GET /openapi.json", "GET /metrics", "GET /ping", "GET /api/users", "GET /rooms/{id}", "GET /assets/{path...}"}
	for i, w := range want {
		if g := got[i].Method + " " + got[i].Pattern; g != w {
			t.Errorf("route %d is %q, want %q", i, g, w)
		}
	}
	if got[0].Builtin != bites.BuiltinOpenAPI || got[1].Builtin != observe.BuiltinMetrics || got[2].Builtin != "" {
		t.Errorf("Builtin of the first three: %q %q %q", got[0].Builtin, got[1].Builtin, got[2].Builtin)
	}
	if got[2].OperationID != "ping" || !slices.Equal(got[3].Tags, []string{"api", "users"}) || !got[4].WebSocket || got[4].OperationID != "getRoomsById" || !got[5].Static {
		t.Errorf("identity not carried: %+v %+v %+v %+v", got[2], got[3], got[4], got[5])
	}
	for _, r := range got[6:] {
		if r.Pattern != "/debug/" || r.OperationID != "" || r.Builtin != "" {
			t.Errorf("a stdhttp route is %+v", r)
		}
	}
}

func TestRoutesDoesNotListTheHealthPathsAndIsEmptyForAnAppWithNoRoute(t *testing.T) {
	if got := bites.New().Routes(); got == nil || len(got) != 0 {
		t.Errorf("an app with no route: %#v, want an empty slice", got)
	}
	app := bites.New(bites.Options{Health: bites.Health{Live: "/livez", Ready: "/readyz"}})

	app.Public().Get("/x", ok[Empty])
	if got := app.Routes(); len(got) != 1 || got[0].Pattern != "/x" {
		t.Errorf("Routes() = %+v, want only /x", got)
	}
}

func TestChangingWhatRoutesReturnsChangesNothingInTheAppOrASecondCall(t *testing.T) {
	app := bites.New()

	app.Public().Get("/x", ok[Empty], bites.Tag("a", "b"))
	first := app.Routes()
	first[0].Tags[0] = "changed"
	first[0].Pattern = "/changed"
	first = append(first[:0], bites.RouteInfo{})
	second := app.Routes()
	if len(second) != 1 || second[0].Pattern != "/x" || !slices.Equal(second[0].Tags, []string{"a", "b"}) {
		t.Errorf("a second call returned %+v", second)
	}
	_ = first
}

func TestRoutesIsTheSameBeforeAndWhileServing(t *testing.T) {
	var app *bites.App
	var before []bites.RouteInfo
	start(t, func(a *bites.App) {
		app = a
		a.Public().Get("/x", ok[Empty])
		before = a.Routes()
	})
	if after := app.Routes(); !reflect.DeepEqual(before, after) || len(after) != 1 {
		t.Errorf("before %+v, while serving %+v", before, after)
	}
}

func TestRoutesCalledFromAUseEachFunctionListsTheRoutesSoFarInsteadOfDeadlocking(t *testing.T) {
	app := bites.New()

	var seen [][]string
	app.UseEach(func(r bites.RouteInfo) (bites.Middleware, error) {
		var patterns []string
		for _, x := range app.Routes() {
			patterns = append(patterns, x.Pattern)
		}
		seen = append(seen, patterns)
		return nil, nil
	})
	app.Public().Get("/a", ok[Empty])
	app.Public().Get("/b", ok[Empty])
	if err := app.Check(); err != nil {
		t.Fatal(err)
	}
	want := [][]string{{"/a"}, {"/a", "/b"}}
	if !reflect.DeepEqual(seen, want) {
		t.Errorf("UseEach saw %q, want %q", seen, want)
	}
}

func TestRoutesMayBeCalledFromManyGoroutinesAtOnceAndTheFirstCallChecksTheAppOnce(t *testing.T) {
	app := bites.New()

	pub := app.Public()
	for i := range 200 {
		pub.Get("/r"+strconv.Itoa(i), ok[Empty])
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if n := len(app.Routes()); n != 200 {
				t.Errorf("%d routes, want 200", n)
			}
		})
	}
	wg.Wait()
}

func TestAGroupsOwnPathIsTheEmptyPatternAndNothingBelowItAnswers(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Group("/users").Get("", func(context.Context, struct{}) (string, error) { return "list", nil })
	})
	if got := srv.Get("/users").Expect(200).Text(); got != `"list"` {
		t.Fatalf("%q", got)
	}
	srv.Get("/users/7/anything").Expect(404)
}

func TestConcurrentRoutesCallerWaitsWhileAnotherGoroutineRunsUseEach(t *testing.T) {
	app := bites.New()
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	app.UseEach(func(r bites.RouteInfo) (bites.Middleware, error) {
		once.Do(func() {
			// Re-entrant call on the UseEach goroutine must still succeed without deadlocking.
			_ = app.Routes()
			close(entered)
			<-release
		})
		return nil, nil
	})
	app.Public().Get("/a", ok[Empty])
	app.Public().Get("/b", ok[Empty])

	checkDone := make(chan error, 1)
	go func() { checkDone <- app.Check() }()
	<-entered

	otherDone := make(chan []bites.RouteInfo, 1)
	go func() { otherDone <- app.Routes() }()

	select {
	case got := <-otherDone:
		close(release)
		t.Fatalf("concurrent Routes() returned early during UseEach with %d routes: %+v", len(got), got)
	case <-time.After(30 * time.Millisecond):
	}
	close(release)
	if err := <-checkDone; err != nil {
		t.Fatal(err)
	}
	if got := <-otherDone; len(got) != 2 {
		t.Fatalf("concurrent Routes() = %d routes, want 2: %+v", len(got), got)
	}
}

// Named routes and the typed URL builder (ADR 0107).

type linkShow struct {
	ID     int64                 `path:"id"`
	Expand bites.Opt[bool]       `query:"expand"`
	Tags   []string              `query:"tags"`
	Stages []string              `query:"stages,comma"`
	Since  bites.Opt[bites.Date] `query:"since"`
	Page   int                   `query:"page"`
}

type linkPaged struct {
	Q      string            `query:"q"`
	Limit  int               `query:"limit" default:"20"`
	Sort   string            `query:"sort" default:"asc"`
	Active bool              `query:"active" default:"true"`
	Quiet  bool              `query:"quiet" default:"false"`
	Since  bites.Opt[string] `query:"since"`
}

type linkFile struct {
	Name string `path:"name"`
	Rest string `path:"rest"`
}

type linkFilter struct {
	Filter map[string]string `query:"filter"`
}

type linkMixed struct {
	ID     int64             `path:"id"`
	XTrace bites.Opt[string] `header:"X-Trace"`
	Body   struct{ Name string }
}

func linkQuiet() bites.Options {
	return bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

// linkPanic runs f and returns what it panicked with as text, "" when it did not panic.
func linkPanic(f func()) (msg string) {
	defer func() {
		if r := recover(); r != nil {
			if err, ok := r.(error); ok {
				msg = err.Error()
				return
			}
			msg = fmt.Sprint(r)
		}
	}()
	f()
	return ""
}

func echoShow(_ context.Context, in linkShow) (string, error) {
	return fmt.Sprintf("%d|%v|%v|%v|%d", in.ID, in.Expand.Or(false), in.Tags, []string(in.Stages), in.Page), nil
}

func echoFile(_ context.Context, in linkFile) (string, error) {
	return in.Name + "|" + in.Rest, nil
}

func echoFilter(_ context.Context, in linkFilter) (string, error) {
	return fmt.Sprint(len(in.Filter), " ", in.Filter["a b"]), nil
}

func nothing(context.Context, struct{}) (string, error) { return "", nil }

func TestARouteBuildsTheURLOfItsPatternWithTheGroupPrefixAndTheQueryTheRouteReads(t *testing.T) {
	app := bites.New(linkQuiet())

	v1 := app.Public().Group("/api").Group("/v1")
	show := v1.Get("/users/{id}", echoShow)
	if err := app.Check(); err != nil {
		t.Fatal(err)
	}
	var in linkShow
	in.ID = 42
	in.Expand = bites.Some(true)
	in.Tags = []string{"a b", "c&d"}
	in.Stages = []string{"won", "lost"}
	in.Since = bites.Some(bites.Date{})
	in.Page = 3
	got := show.URL(in)
	want := "/api/v1/users/42?expand=true&page=3&since=0001-01-01&stages=won%2Clost&tags=a+b&tags=c%26d"
	if got != want {
		t.Fatalf("URL = %s, want %s", got, want)
	}
	srv := bitetest.New(t, app)
	if r := srv.Do(bitetest.Request{Method: "GET", Target: got}); r.Status != 200 || !strings.Contains(r.Text(), "42|true|[a b c&d]|[won lost]|3") {
		t.Fatalf("following the URL: %d %s", r.Status, r.Text())
	}
}

func TestARouteURLWorksOnceTheAppIsCheckedBeforeItServesAndAnUnsetOptIsLeftOut(t *testing.T) {
	app := bites.New(linkQuiet())

	show := app.Public().Get("/users/{id}", echoShow)
	if err := app.Check(); err != nil {
		t.Fatal(err)
	}
	var in linkShow
	in.ID = 7
	if got := show.URL(in); got != "/users/7?page=0&stages=" {
		t.Fatalf("URL = %q; an Opt that is unset is left out, and a required field is written as its zero value", got)
	}
}

func TestAQueryFieldWithADefaultIsLeftOutWhenItIsTheDefaultOrLeftAtItsZeroAndAFalseBoolIsWritten(t *testing.T) {
	app := bites.New(linkQuiet())
	list := app.Public().Get("/notes", func(context.Context, linkPaged) (string, error) { return "", nil })
	if err := app.Check(); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		in   linkPaged
		want string
	}{
		{"an Input with only the required field set", linkPaged{Q: "go"}, "/notes?active=false&q=go"},
		{"every field at the default", linkPaged{Q: "go", Limit: 20, Sort: "asc", Active: true}, "/notes?q=go"},
		{"a value other than the default", linkPaged{Q: "go", Limit: 5, Sort: "desc", Active: true, Quiet: true}, "/notes?limit=5&q=go&quiet=true&sort=desc"},
		{"a required field at its zero is still written", linkPaged{Active: true}, "/notes?q="},
		{"a set Opt is written", linkPaged{Active: true, Since: bites.Some("x")}, "/notes?q=&since=x"},
	} {
		if got := list.URL(c.in); got != c.want {
			t.Errorf("%s: URL = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestARouteURLOfAnAppThatIsNotCheckedYetPanicsWithALinkErrorSayingToCheck(t *testing.T) {
	app := bites.New(linkQuiet())

	show := app.Public().Get("/users/{id}", echoShow)
	var msg string
	var le *bites.LinkError
	func() {
		defer func() {
			r := recover()
			le, _ = r.(*bites.LinkError)
			if le != nil {
				msg = le.Error()
			}
		}()
		show.URL(linkShow{})
	}()
	if le == nil || !strings.Contains(msg, "Check") {
		t.Fatalf("URL before Check: %v, want a *LinkError naming Check", msg)
	}
}

func TestAPathValueIsEscapedPerSegmentAndAWildcardKeepsItsSlashes(t *testing.T) {
	app := bites.New(linkQuiet())

	file := app.Public().Get("/files/{name}/{rest...}", echoFile)
	srv := bitetest.New(t, app)
	for _, tc := range []struct{ name, rest, want string }{
		{"a b", "x/y z/é", "/files/a%20b/x/y%20z/%C3%A9"},
		{"a/b", "p?q#r", "/files/a%2Fb/p%3Fq%23r"},
		{"..", "a/../b", "/files/%2E%2E/a/%2E%2E/b"},
		{"n", "", "/files/n/"},
		{"n", "dir/", "/files/n/dir/"},
	} {
		var in linkFile
		in.Name, in.Rest = tc.name, tc.rest
		got := file.URL(in)
		if got != tc.want {
			t.Errorf("URL(%q, %q) = %q; want %q", tc.name, tc.rest, got, tc.want)
			continue
		}
		if r := srv.Do(bitetest.Request{Method: "GET", Target: got}); r.Status != 200 || r.Text() != `"`+tc.name+"|"+tc.rest+`"` {
			t.Errorf("following %s: %d %q, want the values back unchanged", got, r.Status, r.Text())
		}
	}
}

func TestAPathValueTheRouterCannotMatchIsALinkErrorNamingTheField(t *testing.T) {
	app := bites.New(linkQuiet())

	file := app.Public().Get("/files/{name}/{rest...}", echoFile)
	if err := app.Check(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, rest, want string }{
		{"", "x", "linkFile.Name: is empty"},
		{"n", "/x", "linkFile.Rest: holds an empty segment"},
		{"n", "a//b", "linkFile.Rest: holds an empty segment"},
	} {
		var in linkFile
		in.Name, in.Rest = tc.name, tc.rest
		var err error
		func() {
			defer func() {
				if r := recover(); r != nil {
					err, _ = r.(error)
				}
			}()
			file.URL(in)
		}()
		var le *bites.LinkError
		if !errors.As(err, &le) || !strings.Contains(err.Error(), tc.want) || le.Route != "GET /files/{name}/{rest...}" {
			t.Errorf("(%q, %q): %v, want a *LinkError containing %q", tc.name, tc.rest, err, tc.want)
		}
	}
}

func TestARouteWithNoParameterBuildsItsURLFromTheZeroInputAndTheZeroRouteIsNoRoute(t *testing.T) {
	app := bites.New(linkQuiet())

	home := app.Public().Get("/{$}", nothing)
	if err := app.Check(); err != nil {
		t.Fatal(err)
	}
	if got := home.URL(struct{}{}); got != "/" {
		t.Fatalf("a route with no parameter takes the zero Input: %q", got)
	}
	var zero bites.Route[linkShow]
	if msg := linkPanic(func() { zero.URL(linkShow{}) }); !strings.Contains(msg, "the Route is the zero value") {
		t.Fatalf("the zero Route: %q", msg)
	}
}

func TestAnInputFieldNoURLCarriesIsNotReadSoAHandlerMayPassItsOwnInput(t *testing.T) {
	app := bites.New(linkQuiet())

	mixed := app.Public().Post("/m/{id}", func(context.Context, linkMixed) (string, error) { return "", nil })
	if err := app.Check(); err != nil {
		t.Fatal(err)
	}
	var in linkMixed
	in.ID = 1
	in.Body.Name = "x"
	in.XTrace = bites.Some("t")
	if got := mixed.URL(in); got != "/m/1" {
		t.Fatalf("an Input that sets the Body and a Header: %q, want /m/1", got)
	}
}

func TestAMapInTheQueryIsWrittenAsItsMembersAndARequiredEmptyMapIsRefused(t *testing.T) {
	app := bites.New(linkQuiet())
	filter := app.Public().Get("/f", echoFilter)
	srv := bitetest.New(t, app)
	var in linkFilter
	in.Filter = map[string]string{"a b": "x&y"}
	got := filter.URL(in)
	if got != "/f?filter%5Ba+b%5D=x%26y" {
		t.Fatalf("URL = %q", got)
	}
	if r := srv.Do(bitetest.Request{Method: "GET", Target: got}); r.Status != 200 || r.Text() != `"1 x&y"` {
		t.Fatalf("following the URL: %d %q", r.Status, r.Text())
	}
	if msg := linkPanic(func() { filter.URL(linkFilter{}) }); !strings.Contains(msg, "a map with no member") {
		t.Fatalf("a required map with no member: %q", msg)
	}
	var bad linkFilter
	bad.Filter = map[string]string{"a[b]": "x"}
	if msg := linkPanic(func() { filter.URL(bad) }); !strings.Contains(msg, `"[" or "]"`) {
		t.Fatalf("a map key with a bracket: %q", msg)
	}
}

type linkCSV struct {
	Stages []string `query:"stages,comma"`
}

type linkOnlyUnmarshal struct{ v string }

func (l *linkOnlyUnmarshal) UnmarshalText(b []byte) error { l.v = string(b); return nil }

type linkNoMarshal struct {
	V linkOnlyUnmarshal `query:"v"`
}

func TestAnElementTheRouteCannotReadBackIsALinkErrorSayingWhatToAdd(t *testing.T) {
	app := bites.New(linkQuiet())

	c := app.Public().Get("/c", func(context.Context, linkCSV) (string, error) { return "", nil })
	n := app.Public().Get("/n", func(context.Context, linkNoMarshal) (string, error) { return "", nil })
	if err := app.Check(); err != nil {
		t.Fatal(err)
	}
	var in linkCSV
	in.Stages = []string{"a,b"}
	if msg := linkPanic(func() { c.URL(in) }); !strings.Contains(msg, "CSV with an element holding a comma") {
		t.Fatalf("a CSV element with a comma: %q", msg)
	}
	if msg := linkPanic(func() { n.URL(linkNoMarshal{}) }); !strings.Contains(msg, "has no MarshalText") {
		t.Fatalf("an UnmarshalText type with no MarshalText: %q", msg)
	}
}

func TestASignedRouteHasNoPlainURLAndSignURLMakesTheURLTheRouteChecks(t *testing.T) {
	sg := seal.NewSigner(keyOf(1))
	other := seal.NewSigner(keyOf(2))
	clk := bitetest.NewClock()
	app := bites.New(bites.Options{Clock: clk, Hosts: []string{"test"}, Logger: linkQuiet().Logger})

	file := app.Require(seal.SignedURL(sg)).Get("/files/{id}", signedHandler)
	open := app.Public().Get("/open/{id}", signedHandler)
	srv := bitetest.New(t, app)

	var seven signedFileIn
	seven.ID = 7
	if msg := linkPanic(func() { file.URL(seven) }); !strings.Contains(msg, "Signer.SignURL") {
		t.Fatalf("a plain URL to a route behind SignedURL: %q", msg)
	}
	named := seven
	named.Name = bites.Some("a b.pdf")
	u, err := sg.SignURL(file, named, signedAt)
	if err != nil {
		t.Fatal(err)
	}
	if r := srv.Do(bitetest.Request{Method: "GET", Target: u}); r.Status != 200 || !strings.Contains(r.Text(), "file 7 a b.pdf") {
		t.Fatalf("following %s: %d %s", u, r.Status, r.Text())
	}
	if _, err := other.SignURL(file, seven, signedAt); err == nil || !strings.Contains(err.Error(), "another Signer") {
		t.Fatalf("a Signer that does not check the route: %v", err)
	}
	if _, err := sg.SignURL(open, seven, signedAt); err == nil || !strings.Contains(err.Error(), "not behind SignedURL") {
		t.Fatalf("a route nothing checks: %v", err)
	}
	if _, err := sg.SignURL(file, seven, time.Time{}); err == nil || !strings.Contains(err.Error(), "expires") {
		t.Fatalf("Sign's own refusal of a missing expiry comes through: %v", err)
	}
	var zero *seal.Signer
	if _, err := zero.SignURL(file, seven, signedAt); err == nil {
		t.Fatal("a nil Signer must be refused")
	}
}

type linkCreate struct{ Body struct{ Name string } }

type linkShown struct {
	ID int64 `path:"id"`
}

func TestACreatedLocationIsTheURLOfTheRouteThatShowsTheNewThing(t *testing.T) {
	app := bites.New(linkQuiet())

	show := app.Public().Get("/things/{id}", func(context.Context, linkShown) (string, error) { return "", nil })
	app.Public().Post("/things", func(_ context.Context, in linkCreate) (bites.Created[string], error) {
		var s linkShown
		s.ID = 9
		return bites.Created[string]{Body: in.Body.Name, Location: show.URL(s)}, nil
	})
	srv := bitetest.New(t, app)
	r := srv.Do(bitetest.Request{Method: "POST", Target: "/things", Header: map[string][]string{"Content-Type": {"application/json"}}, Body: []byte(`{"name":"x"}`)})
	if r.Status != 201 || r.Get("Location") != "/things/9" {
		t.Fatalf("%d %v", r.Status, r.Header)
	}
}

type linkKinds struct {
	ID    uuid.UUID `path:"id"`
	At    time.Time `query:"at"`
	Ratio float64   `query:"ratio"`
	Mode  linkMode  `query:"mode" validate:"oneof=fast slow"`
	Big   uint8     `query:"big"`
	Flag  bool      `query:"flag"`
}

type linkMode string

type linkSpace struct {
	Space string `path:"space"`
}

type linkEmbedded struct {
	linkSpace
	Page int `query:"page"`
}

func TestEveryTextTypeAFieldMayHaveIsWrittenInTheFormTheRouteReadsBack(t *testing.T) {
	app := bites.New(linkQuiet())

	var got linkKinds
	k := app.Public().Get("/k/{id}", func(_ context.Context, in linkKinds) (string, error) { got = in; return "", nil })
	id := uuid.MustParse("0b9ac1a2-7a43-4a35-9f3f-0a3b6f1d9c11")
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.FixedZone("", 7*3600))
	srv := bitetest.New(t, app)
	var kin linkKinds
	kin.ID, kin.At, kin.Ratio, kin.Mode, kin.Big, kin.Flag = id, at, 0.25, "fast", 200, true
	u := k.URL(kin)
	if r := srv.Do(bitetest.Request{Method: "GET", Target: u}); r.Status != 200 {
		t.Fatalf("following %s: %d %s", u, r.Status, r.Text())
	}
	if got.ID != id || !got.At.Equal(at) || got.Ratio != 0.25 || got.Mode != "fast" || got.Big != 200 || !got.Flag {
		t.Fatalf("the route read %+v back from %s", got, u)
	}
}

func TestAnInputThatEmbedsASectionStructGivesItsPathParametersToTheRoute(t *testing.T) {
	app := bites.New(linkQuiet())

	e := app.Public().Get("/s/{space}", func(_ context.Context, in linkEmbedded) (string, error) { return in.Space, nil })
	if err := app.Check(); err != nil {
		t.Fatal(err)
	}
	var in linkEmbedded
	in.Space = "a b"
	in.Page = 2
	if u := e.URL(in); u != "/s/a%20b?page=2" {
		t.Fatalf("%q", u)
	}
}
func signedHandler(_ context.Context, in signedFileIn) (string, error) {
	return fmt.Sprintf("file %d %s", in.ID, in.Name.Or("")), nil
}

type signedFileIn struct {
	ID   int64             `path:"id"`
	Name bites.Opt[string] `query:"name"`
}

// registrationMessage is what the registration of reg is refused with, at its call or at Check.
func registrationMessage(t *testing.T, reg func(app *bites.App)) string {
	t.Helper()
	app := bites.New(bites.Options{})
	return recoverMessage(func() {
		reg(app)
		if err := app.Check(); err != nil {
			panic(err)
		}
	})
}

func TestAPatternWithAColonSegmentAStarSegmentAQueryASpaceOrANonASCIIByteIsRefusedWithTheSpellingToWrite(t *testing.T) {
	for _, tc := range []struct{ pattern, segment, write string }{
		{"/u/:id", ":id", `write "{id}"`},
		{"/u/:", ":", `write "{name}"`},
		{"/u/:user-id", ":user-id", `write "{name}"`},
		{"/u/*", "*", `write "{rest...}"`},
		{"/u/*path", "*path", `write "{path...}"`},
		{"/search?q=1", "search?q=1", `write "search"`},
		{"/x#y", "x#y", `write "x"`},
		{"/a b", "a b", `write "a%20b"`},
		{"/a\tb", "a\tb", `write "a%09b"`},
		{"/a\x7fb", "a\x7fb", `write "a%7Fb"`},
		{"/café", "café", `write "caf%C3%A9"`},
		{"/a%zz", "a%zz", `write "%25"`},
		{"/100%", "100%", `write "%25"`},
	} {
		got := registrationMessage(t, func(app *bites.App) { app.Public().Get(tc.pattern, ok[Empty]) })
		for _, want := range []string{fmt.Sprintf("%q", tc.pattern), fmt.Sprintf("segment %q", tc.segment), tc.write, "routing_test.go:"} {
			if !strings.Contains(got, want) {
				t.Errorf("%q is refused with %q, want it to say %s", tc.pattern, got, want)
			}
		}
	}
	// A group's prefix and a plain handler's mount are patterns too.
	for name, reg := range map[string]func(app *bites.App){
		"a group prefix": func(app *bites.App) { app.Public().Group("/orgs/:org") },
		"a mount":        func(app *bites.App) { stdhttp.Handle(app.Public(), "/debug/*", http.NotFoundHandler()) },
		"a static":       func(app *bites.App) { app.Public().Static("/my files", bites.Static{FS: fstest.MapFS{}}) },
	} {
		if got := registrationMessage(t, reg); !strings.Contains(got, "segment ") {
			t.Errorf("%s: %q, want the segment refused", name, got)
		}
	}
}

func TestAPatternThatAClientCanSendIsStillAccepted(t *testing.T) {
	for _, pattern := range []string{
		"/a%20b", "/caf%C3%A9", "/a%2Fb", "/things:batchGet", "/a*b", "/.well-known/x", "/~me", "/a;v=1", "/@me",
		"/a,b", "/a=b&c", "/{$}",
	} {
		if got := registrationMessage(t, func(app *bites.App) { app.Public().Get(pattern, ok[Empty]) }); got != "" {
			t.Errorf("%q is refused: %q", pattern, got)
		}
	}
}

func TestAMethodInLowerCaseIsRefused(t *testing.T) {
	for _, m := range []string{"get", "Get", "post", "Delete", "options", "connect", "trace", "head", "patch", "put"} {
		got := registrationMessage(t, func(app *bites.App) { app.Public().Handle(m, "/low", ok[Empty]) })
		if want := fmt.Sprintf("write %q", strings.ToUpper(m)); !strings.Contains(got, want) || !strings.Contains(got, fmt.Sprintf("%q", m)) {
			t.Errorf("Handle(%q) is refused with %q, want it to say %s", m, got, want)
		}
	}
	// A method of an application's own is its own spelling.
	if got := registrationMessage(t, func(app *bites.App) { app.Public().Handle("Purge", "/x", ok[Empty]) }); got != "" {
		t.Errorf("a method that is not a standard one is refused: %q", got)
	}
}

func TestARefusalNamesTheDirectoryAndFileOfTheCall(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	place := filepath.Base(wd) + "/routing_test.go:"
	got := registrationMessage(t, func(app *bites.App) {
		app.Public().Get("/items", ok[Empty])
		app.Public().Get("/items", ok[Empty])
	})
	if n := strings.Count(got, "(registered at "+place); n != 2 {
		t.Errorf("%q names the directory and file %q %d times, want both calls", got, place, n)
	}
	if got := recoverMessage(func() { bites.Allow[struct{}](nil) }); !strings.Contains(got, "registered at "+place) {
		t.Errorf("%q, want it to name %q", got, place)
	}
}

func TestAGroupPrefixThatIsNotOneIsToldWhatToWrite(t *testing.T) {
	for _, tc := range []struct{ prefix, want string }{
		{"", "the prefix is empty"},
		{"/", "adds nothing"},
		{"api", `write "/api"`},
		{"api/", `write "/api"`},
		{"/api/", `write "/api"`},
		{"/api//", `write "/api"`},
	} {
		got := registrationMessage(t, func(app *bites.App) { app.Public().Group(tc.prefix) })
		if !strings.Contains(got, fmt.Sprintf("group %q", tc.prefix)) || !strings.Contains(got, tc.want) {
			t.Errorf("Group(%q) is refused with %q, want it to say %s", tc.prefix, got, tc.want)
		}
	}
}

func TestAnAppOrARouterNotMadeByNewIsToldToMakeItWithNew(t *testing.T) {
	ctx := context.Background()
	for name, f := range map[string]func(){
		"Public":  func() { new(bites.App).Public() },
		"Require": func() { new(bites.App).Require(bites.Allow(allowAll)) },
		"Check":   func() { _ = new(bites.App).Check() },
		"Use":     func() { new(bites.App).Use() },
		"UseEach": func() {
			new(bites.App).UseEach(func(bites.RouteInfo) (bites.Middleware, error) { return nil, nil })
		},
		"Provide":        func() { new(bites.App).Provide(provA) },
		"Manage":         func() { new(bites.App).Manage() },
		"ListenAndServe": func() { _ = new(bites.App).ListenAndServe(ctx, "127.0.0.1:0") },
		"Serve":          func() { _ = new(bites.App).Serve(ctx, nil) },
		"nil App":        func() { var a *bites.App; a.Public() },
	} {
		if got := recoverMessage(f); !strings.Contains(got, "bites.New") {
			t.Errorf("%s on an App that New did not make panics with %q, want it to say to make the App with bites.New", name, got)
		}
	}
	if got := recoverMessage(func() { new(bites.Router).Get("/x", ok[Empty]) }); !strings.Contains(got, "app.Public()") {
		t.Errorf("a route on a zero Router panics with %q, want it to say where a Router comes from", got)
	}
}

func TestServeWithNoListenerSaysSoAndReportsTheRegistrationMistakesFirst(t *testing.T) {
	app := bites.New(bites.Options{})
	if got := recoverMessage(func() { _ = app.Serve(context.Background(), nil) }); !strings.Contains(got, "the listener is nil") || !strings.Contains(got, "routing_test.go:") {
		t.Errorf("Serve with a nil listener: %q", got)
	}
	app = bites.New(bites.Options{})
	app.Public().Get("/dup", ok[Empty])
	app.Public().Get("/dup", ok[Empty])
	var err error
	if got := recoverMessage(func() { err = app.Serve(context.Background(), nil) }); got != "" {
		t.Fatalf("panicked with %q, want the registration mistakes returned", got)
	}
	if err == nil || !strings.Contains(err.Error(), "conflicts with") {
		t.Errorf("Serve returned %v, want the registration mistakes", err)
	}
}
