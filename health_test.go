package bites_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/internal/memconn"
)

func healthApp(t *testing.T, register func(*bites.App), opts ...func(*bites.Options)) (*bites.App, *bitetest.Client, *bitetest.Clock) {
	t.Helper()
	clk := bitetest.NewClock()
	o := bites.Options{Clock: clk}
	for _, f := range opts {
		f(&o)
	}
	app := bites.New(o)

	if register != nil {
		register(app)
	}
	app.Public().Get("/users/{id}", getUser)
	srv := bitetest.New(t, app)
	if r := srv.Do(req("GET", "/livez")); r.Status != 200 { // the app is serving: Shutdown has a server to stop
		t.Fatalf("live: %d", r.Status)
	}
	// The connection's own deadlines are on the fake clock too: wait until they are gone, so the
	// only timer a test sees after Shutdown is the delay's.
	waitFor(t, "the probe's connection to end", func() bool { return clk.Pending() == 0 })
	return app, srv, clk
}

func TestLiveAndReadyAre200OkAsTextWhileTheAppServes(t *testing.T) {
	_, srv, _ := healthApp(t, nil)
	for _, p := range []string{"/livez", "/readyz"} {
		r := srv.Do(req("GET", p))
		if r.Status != 200 || r.Text() != "ok" || !strings.HasPrefix(r.Get("Content-Type"), "text/plain") {
			t.Fatalf("%s: %d %q %v", p, r.Status, r.Body, r.Header)
		}
	}
	if r := srv.Do(req("HEAD", "/readyz")); r.Status != 200 {
		t.Fatalf("HEAD: %d", r.Status)
	}
}

func TestAHealthPathAnswersAnotherMethodWith405(t *testing.T) {
	_, srv, _ := healthApp(t, nil)
	r := srv.Do(req("POST", "/livez"))
	if r.Status != 405 || r.Get("Allow") != "GET, HEAD" || r.Get("Content-Type") != "application/problem+json" {
		t.Fatalf("%d %v", r.Status, r.Header)
	}
}

// warming is a Component that is not ready until ready is set: a cache still filling.
type warming struct{ ready atomic.Bool }

func (w *warming) ComponentName() string { return "warming" }

func (w *warming) Ready() bool { return w.ready.Load() }

func TestReadyIs503ProblemJSONWhileAComponentIsNotReadyAndLiveStays200(t *testing.T) {
	w := &warming{}
	w.ready.Store(true) // bitetest.New waits until every Component is ready, as a deployment does
	_, srv, _ := healthApp(t, func(app *bites.App) { app.Manage(w) })
	w.ready.Store(false)
	r := srv.Do(req("GET", "/readyz"))
	if r.Status != 503 || r.Get("Content-Type") != "application/problem+json" || !strings.Contains(r.Text(), "the app is not ready") {
		t.Fatalf("%d %v %s", r.Status, r.Header, r.Body)
	}
	if r := srv.Do(req("GET", "/livez")); r.Status != 200 {
		t.Fatalf("live: %d", r.Status)
	}
	w.ready.Store(true)
	if r := srv.Do(req("GET", "/readyz")); r.Status != 200 {
		t.Fatalf("ready again: %d", r.Status)
	}
}

func TestHealthIsAnsweredBeforeAppMiddlewareAndIsNotObserved(t *testing.T) {
	var mu sync.Mutex
	var log []string
	rec := newRecorder("r", &mu, &log)
	_, srv, _ := healthApp(t, func(app *bites.App) {
		app.Use(bites.MiddlewareFunc(func(ctx context.Context, _ bites.Request, _ bites.Next) (bites.Response, error) {
			return bites.Response{}, bites.Unauthorized("a token is required")
		}))
	}, func(o *bites.Options) { o.Observers = []bites.Observer{rec} })
	if r := srv.Do(req("GET", "/readyz")); r.Status != 200 {
		t.Fatalf("an app middleware answered the probe: %d", r.Status)
	}
	rec.none(t)
	if r := srv.Do(req("GET", "/users/1")); r.Status != 401 {
		t.Fatalf("the middleware does not run on routes: %d", r.Status)
	}
	rec.outcome(t)
}

func TestHealthPathsAreNotInTheAPIDocument(t *testing.T) {
	clk := bitetest.NewClock()
	app := bites.New(bites.Options{Clock: clk})

	app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
	app.Public().Get("/users/{id}", getUser)
	srv := bitetest.New(t, app)
	doc := srv.Do(req("GET", "/openapi.json")).Text()
	if !strings.Contains(doc, "/users/{id}") || strings.Contains(doc, "livez") || strings.Contains(doc, "readyz") {
		t.Fatalf("%s", doc)
	}
}

func TestReadyFailsFromTheMomentShutdownStartsAndTheDelayKeepsServingUntilItEnds(t *testing.T) {
	app, srv, clk := healthApp(t, nil, func(o *bites.Options) { o.ShutdownDelay = 5 * time.Second })
	done := make(chan error, 1)
	go func() { done <- bites.ShutdownForTest(app, context.Background()) }()
	waitFor(t, "the delay to be armed", func() bool { return clk.Pending() > 0 })
	// During the delay the listener is open: a new connection is accepted and served.
	if r := srv.Do(req("GET", "/readyz")); r.Status != 503 || !strings.Contains(r.Text(), "the app is shutting down") {
		t.Fatalf("ready during the delay: %d %s", r.Status, r.Body)
	}
	if r := srv.Do(req("GET", "/livez")); r.Status != 200 {
		t.Fatalf("live during the delay: %d", r.Status)
	}
	if r := srv.Do(req("GET", "/users/1")); r.Status != 200 {
		t.Fatalf("a route during the delay: %d", r.Status)
	}
	select {
	case err := <-done:
		t.Fatalf("Shutdown returned before the delay: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	clk.Advance(5 * time.Second)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Shutdown did not return after the delay")
	}
}

func TestEveryAnswerDuringTheShutdownDelayEndsItsConnectionSoPooledConnectionsRetire(t *testing.T) {
	app, srv, clk := healthApp(t, nil, func(o *bites.Options) { o.ShutdownDelay = 5 * time.Second })
	done := make(chan error, 1)
	go func() { done <- bites.ShutdownForTest(app, context.Background()) }()
	waitFor(t, "the delay to be armed", func() bool { return clk.Pending() > 0 })
	if r := srv.Do(req("GET", "/users/1")); r.Status != 200 || !strings.EqualFold(r.Get("connection"), "close") {
		t.Fatalf("during the delay: %d, Connection %q, want 200 and close", r.Status, r.Get("connection"))
	}
	clk.Advance(5 * time.Second)
	<-done
}

func TestTheShutdownDelayIsBoundedByHalfOfWhatIsLeftOfShutdownsContext(t *testing.T) {
	app, _, clk := healthApp(t, nil, func(o *bites.Options) { o.ShutdownDelay, o.ShutdownGrace = time.Minute, 3*time.Minute })
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	go bites.ShutdownForTest(app, ctx)
	waitFor(t, "the delay to be armed", func() bool { return clk.Pending() > 0 })
	at, _ := clk.Next()
	if d := at.Sub(clk.Now()); d > 2*time.Second || d <= time.Second {
		t.Fatalf("the delay is %v; want at most half of the 4 s left", d)
	}
}

func TestASecondShutdownDuringTheDelayWaitsForTheSameDelay(t *testing.T) {
	app, _, clk := healthApp(t, nil, func(o *bites.Options) { o.ShutdownDelay = 5 * time.Second })
	done := make(chan error, 2)
	go func() { done <- bites.ShutdownForTest(app, context.Background()) }()
	waitFor(t, "the delay to be armed", func() bool { return clk.Pending() > 0 })
	clk.Advance(3 * time.Second)
	go func() { done <- bites.ShutdownForTest(app, context.Background()) }()
	time.Sleep(10 * time.Millisecond)
	if n := clk.Pending(); n != 1 {
		t.Fatalf("%d timers pending; the second Shutdown armed its own delay", n)
	}
	clk.Advance(2 * time.Second)
	for range 2 {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("a Shutdown did not return when the delay ended")
		}
	}
}

func TestCloseDuringTheShutdownDelayEndsIt(t *testing.T) {
	app, _, clk := healthApp(t, nil, func(o *bites.Options) { o.ShutdownDelay = 5 * time.Second })
	done := make(chan error, 1)
	go func() { done <- bites.ShutdownForTest(app, context.Background()) }()
	waitFor(t, "the delay to be armed", func() bool { return clk.Pending() > 0 })
	bites.CloseForTest(app)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Shutdown kept waiting after Close")
	}
}

func TestHealthIsOnByDefaultAndOffTurnsItOff(t *testing.T) {
	on := bites.New(bites.Options{Clock: bitetest.NewClock()})
	on.Public().Get("/users/{id}", getUser)
	srv := bitetest.New(t, on)
	if r := srv.Do(req("GET", "/livez")); r.Status != 200 {
		t.Fatalf("live by default: %d", r.Status)
	}
	if r := srv.Do(req("GET", "/readyz")); r.Status != 200 {
		t.Fatalf("ready by default: %d", r.Status)
	}
	off := bites.New(bites.Options{Clock: bitetest.NewClock(), Health: bites.Health{Off: true}})
	off.Public().Get("/users/{id}", getUser)
	srv = bitetest.New(t, off)
	if r := srv.Do(req("GET", "/livez")); r.Status != 404 {
		t.Fatalf("live with Health.Off: %d", r.Status)
	}
}

func TestHealthPathsMayBeMovedOneAtATime(t *testing.T) {
	app := bites.New(bites.Options{Clock: bitetest.NewClock(), Health: bites.Health{Ready: "/ready"}})
	app.Public().Get("/users/{id}", getUser)
	srv := bitetest.New(t, app)
	if r := srv.Do(req("GET", "/ready")); r.Status != 200 {
		t.Fatalf("ready: %d", r.Status)
	}
	if r := srv.Do(req("GET", "/livez")); r.Status != 200 {
		t.Fatalf("live keeps its default: %d", r.Status)
	}
}

func TestReadyIsTheAndOfEveryReadierComponent(t *testing.T) {
	a, b := &warming{}, &warming{}
	a.ready.Store(true)
	_, srv, _ := healthApp(t, func(app *bites.App) { app.Manage(a, b) })
	if r := srv.Do(req("GET", "/readyz")); r.Status != 503 {
		t.Fatalf("one of two ready: %d", r.Status)
	}
	b.ready.Store(true)
	if r := srv.Do(req("GET", "/readyz")); r.Status != 200 {
		t.Fatalf("both ready: %d", r.Status)
	}
}

// getOver sends one GET to a listener from runOver and reads the whole answer.
func getOver(t *testing.T, ln *memconn.Listener, target string) *http.Response {
	t.Helper()
	resp, err := http.ReadResponse(sendOver(t, ln, target), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func bodyOf(t *testing.T, resp *http.Response) string {
	t.Helper()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestWhileAComponentStartsLiveIs200ReadyNamesItAndARouteIs503WithRetryAfterThenRoutesServe(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var routeRan atomic.Bool
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})
	app.Manage(bites.Service{Name: "migrator", Start: func(context.Context) error {
		close(entered)
		<-release
		return nil
	}})
	app.Public().Get("/users/{id}", func(ctx context.Context, in GetUser) (User, error) {
		routeRan.Store(true)
		return getUser(ctx, in)
	})
	ln, _ := runOver(t, app, context.Background())
	<-entered

	if r := getOver(t, ln, "/livez"); r.StatusCode != 200 {
		t.Fatalf("live: %d", r.StatusCode)
	}
	r := getOver(t, ln, "/readyz")
	if body := bodyOf(t, r); r.StatusCode != 503 || r.Header.Get("Retry-After") != "1" || !strings.Contains(body, "migrator") {
		t.Fatalf("ready: %d %v %s", r.StatusCode, r.Header, body)
	}
	r = getOver(t, ln, "/users/1")
	if body := bodyOf(t, r); r.StatusCode != 503 || r.Header.Get("Retry-After") != "1" ||
		r.Header.Get("Content-Type") != "application/problem+json" || !strings.Contains(body, "the app is starting") {
		t.Fatalf("route: %d %v %s", r.StatusCode, r.Header, body)
	}
	if routeRan.Load() {
		t.Fatal("a route ran before every Component had started")
	}

	close(release)
	waitFor(t, "the route to serve", func() bool { return getOver(t, ln, "/readyz").StatusCode == 200 })
	if r := getOver(t, ln, "/users/1"); r.StatusCode != 200 || !routeRan.Load() {
		t.Fatalf("route after the start: %d", r.StatusCode)
	}
}

func TestAComponentThatFailsToStartStopsTheAppAndServeReturnsItsErrorAfterAnsweringWhileStarting(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})
	app.Manage(bites.Service{Name: "migrator", Start: func(context.Context) error {
		close(entered)
		<-release
		return errors.New("migration 7 failed")
	}})
	app.Public().Get("/users/{id}", getUser)
	ln, ran := runOver(t, app, context.Background())
	<-entered
	if r := getOver(t, ln, "/users/1"); r.StatusCode != 503 {
		t.Fatalf("route while starting: %d", r.StatusCode)
	}
	close(release)
	if err := runReturns(t, ran); err == nil || !strings.Contains(err.Error(), "migration 7 failed") {
		t.Fatalf("Serve returned %v", err)
	}
}

func TestWithHealthOffEveryRequestIsA503WhileAComponentStarts(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	app := bites.New(bites.Options{Clock: bitetest.NewClock(), Health: bites.Health{Off: true}})
	app.Manage(bites.Service{Name: "migrator", Start: func(context.Context) error {
		close(entered)
		<-release
		return nil
	}})
	app.Public().Get("/users/{id}", getUser)
	ln, _ := runOver(t, app, context.Background())
	<-entered
	if r := getOver(t, ln, "/livez"); r.StatusCode != 503 || r.Header.Get("Retry-After") != "1" {
		t.Fatalf("live with Health off: %d", r.StatusCode)
	}
	close(release)
	waitFor(t, "the route to serve", func() bool { return getOver(t, ln, "/users/1").StatusCode == 200 })
}
