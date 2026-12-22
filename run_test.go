package bites_test

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/internal/memconn"
	"github.com/nevindra/bites/middleware"
)

// runOver serves app over an in-memory listener until ctx is done and returns the listener and
// what Serve returned, so a test sends requests and cancels ctx without a port (ADR 0027).
func runOver(t *testing.T, app *bites.App, ctx context.Context) (*memconn.Listener, <-chan error) {
	t.Helper()
	ln := memconn.Listen(bites.ClockForTest(app))
	ran := make(chan error, 1)
	go func() { ran <- app.Serve(ctx, ln) }()
	t.Cleanup(func() { bites.CloseForTest(app) })
	return ln, ran
}

// sendOver writes a GET for target on a new connection to ln and returns the connection's reader.
func sendOver(t *testing.T, ln *memconn.Listener, target string) *bufio.Reader {
	t.Helper()
	var c net.Conn
	var err error
	for range 200 { // the serve goroutine may not have reached Accept yet
		if c, err = ln.Dial(memconn.Addr{Name: "203.0.113.9:4000"}); err == nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	if _, err := c.Write([]byte("GET " + target + " HTTP/1.1\r\nHost: test\r\n\r\n")); err != nil {
		t.Fatal(err)
	}
	return bufio.NewReader(c)
}

// runReturns waits for what Serve returned.
func runReturns(t *testing.T, ran <-chan error) error {
	t.Helper()
	select {
	case err := <-ran:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("Serve has not returned in 5 s")
		return nil
	}
}

// runHasNotReturned checks that Serve is still serving.
func runHasNotReturned(t *testing.T, ran <-chan error) {
	t.Helper()
	select {
	case err := <-ran:
		t.Fatalf("Serve returned %v too early", err)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestServeFinishesTheRequestInFlightWhenItsContextEndsAndThenReturnsNil(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})
	app.Public().Get("/slow", func(context.Context, Empty) (struct{}, error) { close(entered); <-release; return struct{}{}, nil })
	ctx, cancel := context.WithCancel(context.Background())
	ln, ran := runOver(t, app, ctx)
	br := sendOver(t, ln, "/slow")
	<-entered
	cancel()
	runHasNotReturned(t, ran)
	close(release)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 || !resp.Close {
		t.Fatalf("status %d, Connection: close %v", resp.StatusCode, resp.Close)
	}
	if err := runReturns(t, ran); err != nil {
		t.Fatalf("Serve returned %v, want nil", err)
	}
}

func TestServeReturnsOnlyAfterTheComponentsHaveStopped(t *testing.T) {
	var stopped atomic.Bool
	started, stopping, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})
	app.Manage(bites.Service{Name: "db", Start: func(context.Context) error { close(started); return nil }, Stop: func(context.Context) error {
		close(stopping)
		<-release
		stopped.Store(true)
		return nil
	}})
	ctx, cancel := context.WithCancel(context.Background())
	_, ran := runOver(t, app, ctx)
	<-started
	cancel()
	<-stopping
	runHasNotReturned(t, ran)
	close(release)
	if err := runReturns(t, ran); err != nil || !stopped.Load() {
		t.Fatalf("Serve returned %v, the component stopped %v", err, stopped.Load())
	}
}

func TestServeReturnsTheShutdownErrorWhenTheGracePeriodRunsOut(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	app := bites.New(bites.Options{Clock: bitetest.NewClock(), ShutdownGrace: 50 * time.Millisecond})
	app.Public().Get("/stuck", func(context.Context, Empty) (struct{}, error) { close(entered); <-release; return struct{}{}, nil })
	ctx, cancel := context.WithCancel(context.Background())
	ln, ran := runOver(t, app, ctx)
	sendOver(t, ln, "/stuck")
	<-entered
	cancel()
	err := runReturns(t, ran)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "bites: shutting down within the grace period of 50ms") {
		t.Fatalf("Serve returned %v, want the grace period's DeadlineExceeded", err)
	}
}

func TestListenAndServeReturnsTheErrorOfAListenThatFailsWithoutWaitingForTheContext(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	app := bites.New()
	err = app.ListenAndServe(context.Background(), busy.Addr().String())
	var op *net.OpError
	if !errors.As(err, &op) || op.Op != "listen" {
		t.Fatalf("ListenAndServe returned %v, want the listen error", err)
	}
}

// failingListener is a listener whose Accept fails: a socket the operating system took away.
type failingListener struct{ net.Listener }

func (failingListener) Accept() (net.Conn, error) {
	return nil, errors.New("accept: the socket is gone")
}

func TestServeStopsTheOtherListenersWhenOneFailsAndEachReturnsItsError(t *testing.T) {
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})
	ln := memconn.Listen(bites.ClockForTest(app))
	served := make(chan error, 1)
	go func() { served <- app.Serve(context.Background(), ln) }()
	if _, err := http.ReadResponse(sendOver(t, ln, "/"), nil); err != nil { // the first listener serves before the second fails
		t.Fatal(err)
	}
	bad := failingListener{memconn.Listen(bites.ClockForTest(app))}
	err := app.Serve(context.Background(), bad)
	if err == nil || !strings.Contains(err.Error(), "the socket is gone") {
		t.Fatalf("the failing Serve returned %v", err)
	}
	if err := runReturns(t, served); err == nil || !strings.Contains(err.Error(), "the socket is gone") {
		t.Fatalf("the other Serve returned %v, want the failing listener's error", err)
	}
}

func TestServeWithAContextAlreadyDoneStopsAtOnceAndReturnsNil(t *testing.T) {
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, ran := runOver(t, app, ctx)
	if err := runReturns(t, ran); err != nil {
		t.Fatalf("Serve returned %v, want nil", err)
	}
}

func TestServeReturnsOnlyOnceTheDrainHasReturnedSoMainCannotCutIt(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})
	app.Public().Get("/slow", func(context.Context, Empty) (struct{}, error) { close(entered); <-release; return struct{}{}, nil })
	ln, ran := runOver(t, app, context.Background())
	sendOver(t, ln, "/slow")
	<-entered
	shut := make(chan error, 1)
	go func() { shut <- bites.ShutdownForTest(app, context.Background()) }()
	runHasNotReturned(t, ran)
	close(release)
	if err := <-shut; err != nil {
		t.Fatal(err)
	}
	if err := runReturns(t, ran); err != nil {
		t.Fatalf("Serve returned %v, want nil", err)
	}
}

func TestServeOfAnAppThatHasStoppedReturnsErrServerClosed(t *testing.T) {
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, ran := runOver(t, app, ctx)
	if err := runReturns(t, ran); err != nil {
		t.Fatal(err)
	}
	if err := app.Serve(context.Background(), memconn.Listen(bites.ClockForTest(app))); !errors.Is(err, bites.ErrServerClosed) {
		t.Fatalf("Serve after the app stopped returned %v", err)
	}
}

func TestServeReturnsEveryRegistrationMistakeBeforeItStartsAnything(t *testing.T) {
	var started atomic.Bool
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})
	app.Manage(bites.Service{Name: "db", Start: func(context.Context) error { started.Store(true); return nil }})
	app.Public().Get("/a/{id}", getUser, bites.MaxBody(0))
	app.Public().Get("/b/{id}", getUser, bites.MaxBody(0))
	err := app.Serve(context.Background(), memconn.Listen(bites.ClockForTest(app)))
	var errs bites.RegistrationErrors
	if !errors.As(err, &errs) || len(errs) != 2 || !strings.HasPrefix(err.Error(), "bites: 2 mistakes in the registration:") {
		t.Fatalf("Serve returned %v", err)
	}
	if started.Load() {
		t.Fatal("a Component started for an app whose registration has mistakes")
	}
}

// failingRunner is a Component whose Run fails while the app serves.
type failingRunner struct{}

func (failingRunner) ComponentName() string { return "feed" }

func (failingRunner) Run(ctx context.Context) error { return errors.New("the feed went away") }

func TestAComponentWhoseRunFailsStopsTheAppAndServeReturnsItsErrorNamingIt(t *testing.T) {
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})
	app.Manage(failingRunner{})
	_, ran := runOver(t, app, context.Background())
	err := runReturns(t, ran)
	if err == nil || !strings.Contains(err.Error(), `bites: component "feed": Run: the feed went away`) {
		t.Fatalf("Serve returned %v", err)
	}
}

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

// doAsync sends r and returns the channel its response arrives on.
func doAsync(srv *bitetest.Client, r bitetest.Request) <-chan *bitetest.Response {
	ch := make(chan *bitetest.Response, 1)
	go func() { ch <- srv.Do(r) }()
	return ch
}

func wait(t *testing.T, ch <-chan *bitetest.Response) *bitetest.Response {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("no response")
		return nil
	}
}

func TestAHandlerThatReturnsBeforeTheDeadlineIsUntouchedEvenWhenTheClockMovesLater(t *testing.T) {
	clk := bitetest.NewClock()
	srv := startWith(t, func(app *bites.App) {
		app.Public().Get("/users/{id}", getUser, bites.Timeout(time.Second))
	}, func(o *bites.Options) { o.Clock = clk })
	for range 3 {
		if r := srv.Do(req("GET", "/users/7")); r.Status != 200 {
			t.Fatalf("%d %s", r.Status, r.Text())
		}
	}
	clk.Advance(time.Hour)
	if r := srv.Do(req("GET", "/users/7")); r.Status != 200 {
		t.Fatalf("after the clock moved: %d", r.Status)
	}
}

func TestAHandlerThatIgnoresItsContextIsWaitedForAndAnErrorItReturnsIsA503NamingTheRequest(t *testing.T) {
	clk := bitetest.NewClock()
	entered, release := make(chan struct{}), make(chan struct{})
	var cause atomic.Value
	srv, logs := startLogged(t, func(app *bites.App) {
		app.Use(middleware.RequestID())
		app.Public().Get("/slow", func(ctx context.Context, _ Empty) (User, error) {
			close(entered)
			<-release
			cause.Store(context.Cause(ctx))
			return User{}, errors.New("a handler that finished too late and failed")
		}, bites.Timeout(time.Second))
	}, func(o *bites.Options) { o.Clock = clk })
	ch := doAsync(srv, bitetestWith("/slow", "X-Request-ID", "slow-1"))
	<-entered
	clk.Advance(2500 * time.Millisecond) // 2.5 times the deadline
	select {
	case r := <-ch:
		t.Fatalf("answered while the handler still ran: %d", r.Status)
	case <-time.After(20 * time.Millisecond):
	}
	close(release)
	r := wait(t, ch)
	wantProblem(t, r, 503, `{"title":"Service Unavailable","status":503,"detail":"the request did not finish in time","request_id":"slow-1"}`)
	if strings.Contains(r.Text(), "too late") {
		t.Fatalf("the handler's own answer reached the client: %s", r.Text())
	}
	if err, _ := cause.Load().(error); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the handler saw the cause %v, want context.DeadlineExceeded", err)
	}
	if l := logs.String(); !strings.Contains(l, "returned long after its Timeout") || !strings.Contains(l, "timeout=1s") || !strings.Contains(l, "ran=2.5s") {
		t.Fatalf("a handler that ran 2.5 deadlines was not logged with how long: %s", l)
	}
}

func TestAHandlerThatReturnsASuccessAfterTheDeadlineKeepsItsAnswerAndLogsTheOverrun(t *testing.T) {
	clk := bitetest.NewClock()
	entered, release := make(chan struct{}), make(chan struct{})
	srv, logs := startLogged(t, func(app *bites.App) {
		app.Public().Get("/slow", func(ctx context.Context, _ Empty) (User, error) {
			close(entered)
			<-release
			return User{ID: 1, Name: "the work is done"}, nil
		}, bites.Timeout(time.Second))
	}, func(o *bites.Options) { o.Clock = clk })
	ch := doAsync(srv, req("GET", "/slow"))
	<-entered
	clk.Advance(1500 * time.Millisecond) // past the deadline, under twice it
	close(release)
	r := wait(t, ch)
	if r.Status != 200 || !strings.Contains(r.Text(), "the work is done") {
		t.Fatalf("a late success was not kept: %d %s", r.Status, r.Text())
	}
	if l := logs.String(); !strings.Contains(l, "returned a success after its Timeout") || !strings.Contains(l, "timeout=1s") {
		t.Fatalf("the overrun of a kept success was not logged: %s", l)
	}
}

func TestAHandlerThatHonoursItsContextReturnsAtOnceAndAnErrorItReturnsIsA503(t *testing.T) {
	clk := bitetest.NewClock()
	entered := make(chan struct{})
	srv, logs := startLogged(t, func(app *bites.App) {
		app.Public().Get("/slow", func(ctx context.Context, _ Empty) (Empty, error) {
			close(entered)
			<-ctx.Done()
			return Empty{}, ctx.Err() // a plain error, which would be a 500
		}, bites.Timeout(time.Second))
	}, func(o *bites.Options) { o.Clock = clk })
	ch := doAsync(srv, req("GET", "/slow"))
	<-entered
	clk.Advance(time.Second)
	wantProblem(t, wait(t, ch), 503, `{"title":"Service Unavailable","status":503,"detail":"the request did not finish in time"}`)
	if strings.Contains(logs.String(), "returned long after") {
		t.Fatalf("a handler that returned at its deadline was logged as late: %s", logs)
	}
}

func TestATimeoutKeptInAnOptionListCoversTheRoutesGivenItAndNotTheOnesOutsideIt(t *testing.T) {
	clk := bitetest.NewClock()
	entered := make(chan struct{}, 2)
	slow := func(ctx context.Context, _ Empty) (Empty, error) {
		entered <- struct{}{}
		<-ctx.Done()
		return Empty{}, ctx.Err()
	}
	srv := startWith(t, func(app *bites.App) {
		limits := []bites.RouteOption{bites.Timeout(time.Second)}
		g := app.Public().Group("/g")
		g.Get("/slow", slow, limits...)
		app.Public().Get("/free", func(context.Context, Empty) (Empty, error) {
			entered <- struct{}{}
			time.Sleep(10 * time.Millisecond)
			return Empty{}, nil
		})
	}, func(o *bites.Options) { o.Clock = clk })
	chG := doAsync(srv, req("GET", "/g/slow"))
	chF := doAsync(srv, req("GET", "/free"))
	<-entered
	<-entered
	clk.Advance(time.Minute)
	if r := wait(t, chG); r.Status != 503 {
		t.Fatalf("/g/slow: %d", r.Status)
	}
	if r := wait(t, chF); r.Status != 200 {
		t.Fatalf("/free: %d", r.Status)
	}
}

func TestAStreamReturnedBeforeTheDeadlineKeepsRunningAfterIt(t *testing.T) {
	clk := bitetest.NewClock()
	running, release := make(chan struct{}), make(chan struct{})
	srv := startWith(t, func(app *bites.App) {
		app.Public().Get("/s", func(context.Context, Empty) (bites.Stream, error) {
			return bites.Stream{ContentType: "application/octet-stream", Write: func(_ context.Context, w *bites.StreamWriter) error {
				close(running)
				<-release
				w.Write([]byte("late data"))
				return nil
			}}, nil
		})
	}, func(o *bites.Options) { o.Clock = clk; o.Limits.HandlerTimeout = time.Second })
	ch := doAsync(srv, req("GET", "/s"))
	<-running
	clk.Advance(time.Hour) // far past the deadline: the chain has returned and the timer is gone
	close(release)
	r := wait(t, ch)
	if r.Status != 200 || r.Text() != "late data" {
		t.Fatalf("%d %q", r.Status, r.Text())
	}
}

func TestAStreamReturnedAfterTheDeadlineIsReplacedBy503AndItsFunctionNeverRuns(t *testing.T) {
	clk := bitetest.NewClock()
	entered, release := make(chan struct{}), make(chan struct{})
	var ran atomic.Bool
	srv := startWith(t, func(app *bites.App) {
		app.Public().Get("/s", func(context.Context, Empty) (bites.Stream, error) {
			close(entered)
			<-release
			return bites.Stream{ContentType: "application/octet-stream", Write: func(context.Context, *bites.StreamWriter) error { ran.Store(true); return nil }}, nil
		})
	}, func(o *bites.Options) { o.Clock = clk; o.Limits.HandlerTimeout = time.Second })
	ch := doAsync(srv, req("GET", "/s"))
	<-entered
	clk.Advance(time.Second)
	close(release)
	if r := wait(t, ch); r.Status != 503 || ran.Load() {
		t.Fatalf("%d, stream function ran: %v", r.Status, ran.Load())
	}
}

func TestATimeoutRunsOnTheAppsClockSoTheRealOneNeverMatters(t *testing.T) {
	clk := bitetest.NewClock()
	entered := make(chan struct{})
	srv := startWith(t, func(app *bites.App) {
		app.Public().Get("/slow", func(ctx context.Context, _ Empty) (Empty, error) {
			close(entered)
			<-ctx.Done()
			return Empty{}, ctx.Err()
		}, bites.Timeout(time.Hour))
	}, func(o *bites.Options) { o.Clock = clk })
	ch := doAsync(srv, req("GET", "/slow"))
	<-entered
	select {
	case <-ch:
		t.Fatal("answered before the fake clock moved")
	case <-time.After(30 * time.Millisecond):
	}
	clk.Advance(time.Hour)
	if r := wait(t, ch); r.Status != 503 {
		t.Fatal(r.Status)
	}
}

func TestARouteWithNoTimeoutIsAnswered503WhenItsHandlerOverrunsLimitsHandlerTimeout(t *testing.T) {
	clk := bitetest.NewClock()
	entered, release := make(chan struct{}), make(chan struct{})
	srv := startWith(t, func(app *bites.App) {
		app.Public().Get("/slow", func(ctx context.Context, _ Empty) (User, error) {
			close(entered)
			<-release
			return User{}, errors.New("late")
		})
	}, func(o *bites.Options) { o.Clock = clk; o.Limits.HandlerTimeout = 5 * time.Second })
	ch := doAsync(srv, req("GET", "/slow"))
	<-entered
	clk.Advance(6 * time.Second)
	close(release)
	r := wait(t, ch)
	if r.Status != 503 {
		t.Fatalf("a handler past Limits.HandlerTimeout was answered %d, want 503: %s", r.Status, r.Text())
	}
}

func TestARouteThatStatesATimeoutKeepsItInsteadOfLimitsHandlerTimeout(t *testing.T) {
	clk := bitetest.NewClock()
	entered, release := make(chan struct{}), make(chan struct{})
	srv := startWith(t, func(app *bites.App) {
		app.Public().Get("/long", func(ctx context.Context, _ Empty) (User, error) {
			close(entered)
			<-release
			return User{}, nil
		}, bites.Timeout(time.Hour))
	}, func(o *bites.Options) { o.Clock = clk; o.Limits.HandlerTimeout = 5 * time.Second })
	ch := doAsync(srv, req("GET", "/long"))
	<-entered
	clk.Advance(time.Minute)
	close(release)
	if r := wait(t, ch); r.Status != 200 {
		t.Fatalf("a route with its own Timeout was answered %d, want 200", r.Status)
	}
}

// notYet fails t when ch delivers a response within a moment.
func notYet(t *testing.T, ch <-chan *bitetest.Response, when string) {
	t.Helper()
	select {
	case r := <-ch:
		t.Fatalf("answered %s: %d %s", when, r.Status, r.Text())
	case <-time.After(20 * time.Millisecond):
	}
}

func TestTheDefaultHandlerTimeoutFiresAtItsTimeAndNotAMillisecondBefore(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts []bites.RouteOption
	}{
		{"a route with no middleware", nil},
		{"a route behind a middleware", []bites.RouteOption{bites.Use(bites.MiddlewareFunc(func(ctx context.Context, _ bites.Request, next bites.Next) (bites.Response, error) {
			return next.Call(ctx), nil
		}))}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clk := bitetest.NewClock()
			entered := make(chan struct{})
			var cause atomic.Value
			srv := startWith(t, func(app *bites.App) {
				app.Public().Get("/slow", func(ctx context.Context, _ Empty) (User, error) {
					close(entered)
					<-ctx.Done()
					cause.Store(context.Cause(ctx))
					return User{}, ctx.Err()
				}, tc.opts...)
			}, func(o *bites.Options) { o.Clock = clk; o.Limits.HandlerTimeout = 5 * time.Second })
			ch := doAsync(srv, req("GET", "/slow"))
			<-entered
			clk.Advance(5*time.Second - time.Millisecond)
			notYet(t, ch, "a millisecond before Limits.HandlerTimeout")
			clk.Advance(time.Millisecond)
			wantProblem(t, wait(t, ch), 503, `{"title":"Service Unavailable","status":503,"detail":"the request did not finish in time"}`)
			if err, _ := cause.Load().(error); err != context.DeadlineExceeded {
				t.Fatalf("the handler saw the cause %v, want context.DeadlineExceeded", err)
			}
		})
	}
}

func TestASuccessReturnedAfterTheDefaultHandlerTimeoutIsKeptAndLogged(t *testing.T) {
	clk := bitetest.NewClock()
	entered, release := make(chan struct{}), make(chan struct{})
	srv, logs := startLogged(t, func(app *bites.App) {
		app.Public().Get("/slow", func(ctx context.Context, _ Empty) (User, error) {
			close(entered)
			<-release
			return User{ID: 1, Name: "the work is done"}, nil
		})
	}, func(o *bites.Options) { o.Clock = clk; o.Limits.HandlerTimeout = 2 * time.Second })
	ch := doAsync(srv, req("GET", "/slow"))
	<-entered
	clk.Advance(3 * time.Second)
	close(release)
	r := wait(t, ch)
	if r.Status != 200 || !strings.Contains(r.Text(), "the work is done") {
		t.Fatalf("a late success was not kept: %d %s", r.Status, r.Text())
	}
	if l := logs.String(); !strings.Contains(l, "returned a success after its Timeout") || !strings.Contains(l, "timeout=2s") || !strings.Contains(l, "ran=3s") || !strings.Contains(l, "path=/slow") {
		t.Fatalf("the overrun of a kept success was not logged with its route and how long it ran: %s", l)
	}
}

func TestDefaultHandlerTimeoutsThatPassCloseTogetherFireAtMostADueTickLate(t *testing.T) {
	// Limits.HandlerTimeout of 8 s: the watchdog wakes at most once every 8/8 = 1 s, so the second
	// deadline, due 0.5 s after the first, fires at the next wake, 1 s after the first.
	clk := bitetest.NewClock()
	entered := make(chan struct{}, 2)
	srv := startWith(t, func(app *bites.App) {
		app.Public().Get("/slow", func(ctx context.Context, _ Empty) (Empty, error) {
			entered <- struct{}{}
			<-ctx.Done()
			return Empty{}, ctx.Err()
		})
	}, func(o *bites.Options) { o.Clock = clk; o.Limits.HandlerTimeout = 8 * time.Second })
	first := doAsync(srv, req("GET", "/slow"))
	<-entered
	clk.Advance(500 * time.Millisecond)
	second := doAsync(srv, req("GET", "/slow"))
	<-entered
	clk.Advance(7500 * time.Millisecond) // the first is due
	if r := wait(t, first); r.Status != 503 {
		t.Fatalf("the first: %d", r.Status)
	}
	clk.Advance(500 * time.Millisecond) // the second is due, within a tick of the first's wake
	notYet(t, second, "before the watchdog's next wake")
	clk.Advance(500 * time.Millisecond)
	if r := wait(t, second); r.Status != 503 {
		t.Fatalf("the second: %d", r.Status)
	}
}

func TestTheDefaultHandlerTimeoutReachesEveryRequestInFlightHoweverManyConnectionsThereAre(t *testing.T) {
	// More connections than the watchdog looks at under one hold of the server's lock (256).
	const n = 300
	clk := bitetest.NewClock()
	var in sync.WaitGroup
	in.Add(n)
	srv := startWith(t, func(app *bites.App) {
		app.Public().Get("/slow", func(ctx context.Context, _ Empty) (Empty, error) {
			in.Done()
			<-ctx.Done()
			return Empty{}, ctx.Err()
		})
	}, func(o *bites.Options) { o.Clock = clk; o.Limits.HandlerTimeout = time.Second })
	chs := make([]<-chan *bitetest.Response, n)
	for i := range chs {
		chs[i] = doAsync(srv, req("GET", "/slow"))
	}
	in.Wait()
	clk.Advance(time.Second)
	for i, ch := range chs {
		if r := wait(t, ch); r.Status != 503 {
			t.Fatalf("request %d: %d", i, r.Status)
		}
	}
}

func TestRequestContextDeadlineReportsBothHandlerTimeoutAndRouteTimeout(t *testing.T) {
	clk := bitetest.NewClock()
	srv := startWith(t, func(app *bites.App) {
		app.Public().Get("/default", func(ctx context.Context, _ Empty) (int64, error) {
			dl, ok := ctx.Deadline()
			if !ok {
				return -1, nil
			}
			return time.Until(dl).Milliseconds(), nil
		})
		app.Public().Get("/route", func(ctx context.Context, _ Empty) (int64, error) {
			dl, ok := ctx.Deadline()
			if !ok {
				return -1, nil
			}
			return time.Until(dl).Milliseconds(), nil
		}, bites.Timeout(2*time.Second))
	}, func(o *bites.Options) { o.Clock = clk; o.Limits.HandlerTimeout = 5 * time.Second })

	r1 := srv.Do(req("GET", "/default")).Expect(200)
	if ms := r1.JSON[int64](); ms < 4950 || ms > 5050 {
		t.Fatalf("default HandlerTimeout ctx.Deadline = %dms, want ~5000ms", ms)
	}
	r2 := srv.Do(req("GET", "/route")).Expect(200)
	if ms := r2.JSON[int64](); ms < 1950 || ms > 2050 {
		t.Fatalf("route Timeout ctx.Deadline = %dms, want ~2000ms", ms)
	}
}

func TestARouteWithAJSONBodyGetsTheBodyTimeoutOnTopOfTheHandlerTimeout(t *testing.T) {
	deadline := func(ctx context.Context) int64 {
		dl, ok := ctx.Deadline()
		if !ok {
			return -1
		}
		return time.Until(dl).Milliseconds()
	}
	srv := startWith(t, func(app *bites.App) {
		app.Public().Get("/none", func(ctx context.Context, _ Empty) (int64, error) { return deadline(ctx), nil })
		app.Public().Post("/json", func(ctx context.Context, _ struct{ Body map[string]int }) (int64, error) { return deadline(ctx), nil })
	}, func(o *bites.Options) {
		o.Clock = bitetest.NewClock()
		o.Limits.HandlerTimeout = 5 * time.Second
		o.Limits.BodyTimeout = 20 * time.Second
	})
	for path, want := range map[string]int64{"/none": 5000, "/json": 25000} {
		method, body := "GET", ""
		if path == "/json" {
			method, body = "POST", `{}`
		}
		r := bitetest.Request{Method: method, Target: path, Body: []byte(body)}
		if body != "" {
			r.Header = map[string][]string{"Content-Type": {"application/json"}}
		}
		if ms := srv.Do(r).Expect(200).JSON[int64](); ms < want-50 || ms > want+50 {
			t.Errorf("%s: ctx.Deadline is %d ms away, want about %d", path, ms, want)
		}
	}
}

// mTLS (ADR 0066) and certificate reload (ADR 0067), over loopback TCP with certificates made
// here.

type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

var serial atomic.Int64

func newCA(t *testing.T, name string) *testCA {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(serial.Add(1)), Subject: pkix.Name{CommonName: name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature, BasicConstraintsValid: true, IsCA: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	return &testCA{cert: cert, key: key}
}

func (ca *testCA) pool() *x509.CertPool {
	p := x509.NewCertPool()
	p.AddCert(ca.cert)
	return p
}

// issue makes a leaf for cn, a server's (with bites.test as its name) or a client's, valid until
// notAfter, and returns it with its PEM files' contents.
func (ca *testCA) issue(t *testing.T, cn string, server bool, notAfter time.Time) (tls.Certificate, []byte, []byte) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(serial.Add(1)), Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now().Add(-2 * time.Hour), NotAfter: notAfter, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	if server {
		tmpl.ExtKeyUsage, tmpl.DNSNames = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, []string{"bites.test"}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	kb, _ := x509.MarshalECPrivateKey(key)
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb})
	c, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	return c, certPEM, keyPEM
}

// serveTLSApp serves app over loopback TLS and stops it when the test ends.
func serveTLSApp(t *testing.T, app *bites.App, cfg *tls.Config) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	go app.Serve(context.Background(), ln, bites.TLS(cfg))
	t.Cleanup(func() { bites.CloseForTest(app) })
	return ln.Addr().String()
}

// tlsGet sends one GET over a new TLS connection and returns the status line and body.
func tlsGet(addr string, cfg *tls.Config, path string) (string, string, error) {
	c, err := tls.Dial("tcp", addr, cfg)
	if err != nil {
		return "", "", err
	}
	defer c.Close()
	fmt.Fprintf(c, "GET %s HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n", path)
	b, err := io.ReadAll(bufio.NewReader(c))
	if err != nil && len(b) == 0 {
		return "", "", err
	}
	head, body, _ := strings.Cut(string(b), "\r\n\r\n")
	status, _, _ := strings.Cut(head, "\r\n")
	return status, body, nil
}

type Peer struct{ CN string }

type WhoIn struct{ Peer Peer }

func peerProvider(_ context.Context, req bites.Request) (Peer, error) {
	chains := req.VerifiedChains()
	if len(chains) == 0 {
		return Peer{}, bites.Unauthorized("a client certificate is required")
	}
	return Peer{CN: chains[0][0].Subject.CommonName}, nil
}

func mtlsApp(t *testing.T) *bites.App {
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

	app.Provide(peerProvider)
	app.Public().Get("/who", func(_ context.Context, in WhoIn) (bites.Text, error) { return bites.Text{Body: in.Peer.CN}, nil })
	return app
}

func TestAProviderReadsTheVerifiedClientCertificateOfAnMTLSConnection(t *testing.T) {
	serverCA, clientCA, otherCA := newCA(t, "server CA"), newCA(t, "client CA"), newCA(t, "other CA")
	srvCert, _, _ := serverCA.issue(t, "server", true, time.Now().Add(time.Hour))
	alice, _, _ := clientCA.issue(t, "alice", false, time.Now().Add(time.Hour))
	mallory, _, _ := otherCA.issue(t, "mallory", false, time.Now().Add(time.Hour))
	addr := serveTLSApp(t, mtlsApp(t), &tls.Config{
		Certificates: []tls.Certificate{srvCert}, ClientCAs: clientCA.pool(), ClientAuth: tls.VerifyClientCertIfGiven,
	})
	client := func(certs ...tls.Certificate) *tls.Config {
		return &tls.Config{RootCAs: serverCA.pool(), ServerName: "bites.test", Certificates: certs}
	}
	if status, body, err := tlsGet(addr, client(alice), "/who"); err != nil || !strings.Contains(status, " 200 ") || body != "alice" {
		t.Fatalf("alice: %q %q %v", status, body, err)
	}
	if status, _, err := tlsGet(addr, client(), "/who"); err != nil || !strings.Contains(status, " 401 ") {
		t.Fatalf("no certificate: %q %v", status, err)
	}
	// A client sends only a certificate from a CA the server names, so mallory's is forced on it.
	forced := client()
	forced.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return &mallory, nil }
	if status, _, err := tlsGet(addr, forced, "/who"); err == nil && strings.Contains(status, " 200 ") {
		t.Fatalf("a certificate from a CA not in ClientCAs was accepted: %q", status)
	}
}

func TestACertificateAskedForButNotVerifiedIsNeverReturned(t *testing.T) {
	serverCA, clientCA := newCA(t, "server CA"), newCA(t, "client CA")
	srvCert, _, _ := serverCA.issue(t, "server", true, time.Now().Add(time.Hour))
	alice, _, _ := clientCA.issue(t, "alice", false, time.Now().Add(time.Hour))
	addr := serveTLSApp(t, mtlsApp(t), &tls.Config{Certificates: []tls.Certificate{srvCert}, ClientAuth: tls.RequireAnyClientCert})
	status, _, err := tlsGet(addr, &tls.Config{RootCAs: serverCA.pool(), ServerName: "bites.test", Certificates: []tls.Certificate{alice}}, "/who")
	if err != nil || !strings.Contains(status, " 401 ") {
		t.Fatalf("an unverified certificate: %q %v", status, err)
	}
}

func TestVerifiedChainsIsNilOnAPlainConnectionAndAfterTheRequestWasAnswered(t *testing.T) {
	var kept bites.Request
	srv := start(t, func(a *bites.App) {
		a.Use(bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
			if req.VerifiedChains() != nil {
				t.Error("chains on a plain connection")
			}
			kept = req
			return next.Call(ctx), nil
		}))
		a.Public().Get("/x", ok[Empty])
	})
	get(t, srv, "/x")
	if kept.VerifiedChains() != nil {
		t.Fatal("chains after the request was answered")
	}
}

func writeCertFiles(t *testing.T, dir string, certPEM, keyPEM []byte) (string, string) {
	t.Helper()
	cf, kf := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	os.WriteFile(cf, certPEM, 0o600)
	os.WriteFile(kf, keyPEM, 0o600)
	return cf, kf
}

func servedSerial(t *testing.T, addr string, roots *x509.CertPool) *big.Int {
	t.Helper()
	c, err := tls.Dial("tcp", addr, &tls.Config{RootCAs: roots, ServerName: "bites.test"})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	return c.ConnectionState().PeerCertificates[0].SerialNumber
}

func TestCertsReloadPutsTheNewCertificateInForceForTheNextHandshake(t *testing.T) {
	ca := newCA(t, "CA")
	first, c1, k1 := ca.issue(t, "server", true, time.Now().Add(time.Hour))
	second, c2, k2 := ca.issue(t, "server", true, time.Now().Add(2*time.Hour))
	cf, kf := writeCertFiles(t, t.TempDir(), c1, k1)
	certs, err := bites.LoadCerts(cf, kf)
	if err != nil {
		t.Fatal(err)
	}
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

	app.Public().Get("/x", ok[Empty])
	addr := serveTLSApp(t, app, &tls.Config{GetCertificate: certs.GetCertificate})
	if got := servedSerial(t, addr, ca.pool()); got.Cmp(first.Leaf.SerialNumber) != 0 {
		t.Fatalf("serial %v", got)
	}
	os.WriteFile(cf, c2, 0o600)
	os.WriteFile(kf, k2, 0o600)
	if err := certs.Reload(); err != nil {
		t.Fatal(err)
	}
	if got := servedSerial(t, addr, ca.pool()); got.Cmp(second.Leaf.SerialNumber) != 0 {
		t.Fatalf("after Reload, serial %v", got)
	}
}

func TestAReloadThatFailsReturnsItsErrorAndTheCertificateInForceGoesOnServing(t *testing.T) {
	ca := newCA(t, "CA")
	first, c1, k1 := ca.issue(t, "server", true, time.Now().Add(time.Hour))
	_, c2, _ := ca.issue(t, "server", true, time.Now().Add(time.Hour))
	_, cOld, kOld := ca.issue(t, "server", true, time.Now().Add(-time.Hour))
	dir := t.TempDir()
	cf, kf := writeCertFiles(t, dir, c1, k1)
	certs, err := bites.LoadCerts(cf, kf)
	if err != nil {
		t.Fatal(err)
	}
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

	app.Public().Get("/x", ok[Empty])
	addr := serveTLSApp(t, app, &tls.Config{GetCertificate: certs.GetCertificate})
	for _, tc := range []struct {
		name       string
		cert, key  []byte
		wantInText string
	}{
		{"a half-written certificate", c1[:len(c1)/2], k1, "the certificate in force is unchanged"},
		{"a key that is not the certificate's", c2, k1, "the certificate in force is unchanged"},
		{"an expired certificate", cOld, kOld, "expired"},
	} {
		writeCertFiles(t, dir, tc.cert, tc.key)
		err := certs.Reload()
		if err == nil || !strings.Contains(err.Error(), tc.wantInText) {
			t.Errorf("%s: %v", tc.name, err)
		}
		if got := servedSerial(t, addr, ca.pool()); got.Cmp(first.Leaf.SerialNumber) != 0 {
			t.Fatalf("%s: the certificate in force changed", tc.name)
		}
	}
	os.Remove(cf)
	if err := certs.Reload(); err == nil {
		t.Fatal("a missing file reloaded")
	}
}

func TestAZeroCertsFailsEveryHandshakeUntilSetAndCannotReload(t *testing.T) {
	var certs bites.Certs
	if _, err := certs.GetCertificate(nil); err == nil {
		t.Fatal("a certificate from the zero Certs")
	}
	if err := certs.Reload(); !errors.Is(err, bites.ErrNoCertFiles) {
		t.Fatalf("Reload: %v", err)
	}
	ca := newCA(t, "CA")
	c, _, _ := ca.issue(t, "server", true, time.Now().Add(time.Hour))
	if err := certs.Set(c); err != nil {
		t.Fatal(err)
	}
	if got, err := certs.GetCertificate(nil); err != nil || got.Leaf.SerialNumber.Cmp(c.Leaf.SerialNumber) != 0 {
		t.Fatalf("%v %v", got, err)
	}
	if err := certs.Set(tls.Certificate{}); err == nil {
		t.Fatal("an empty certificate was put in force")
	}
}

func TestHandshakesDuringReloadsEachGetAWholeCertificate(t *testing.T) {
	ca := newCA(t, "CA")
	pairs := make([][2][]byte, 4)
	for i := range pairs {
		_, c, k := ca.issue(t, "server", true, time.Now().Add(time.Hour))
		pairs[i] = [2][]byte{c, k}
	}
	dir := t.TempDir()
	cf, kf := writeCertFiles(t, dir, pairs[0][0], pairs[0][1])
	certs, err := bites.LoadCerts(cf, kf)
	if err != nil {
		t.Fatal(err)
	}
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

	app.Public().Get("/x", ok[Empty])
	addr := serveTLSApp(t, app, &tls.Config{GetCertificate: certs.GetCertificate})
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			p := pairs[i%len(pairs)]
			// Written to new files and renamed, as a certificate manager does, so a reload never
			// reads a half-written pair.
			os.WriteFile(cf+".new", p[0], 0o600)
			os.WriteFile(kf+".new", p[1], 0o600)
			os.Rename(cf+".new", cf)
			os.Rename(kf+".new", kf)
			certs.Reload()
		}
	}()
	var failed atomic.Int64
	var hs sync.WaitGroup
	for range 8 {
		hs.Add(1)
		go func() {
			defer hs.Done()
			for range 10 {
				if status, _, err := tlsGet(addr, &tls.Config{RootCAs: ca.pool(), ServerName: "bites.test"}, "/x"); err != nil || !strings.Contains(status, " 200 ") {
					failed.Add(1)
				}
			}
		}()
	}
	hs.Wait()
	close(stop)
	wg.Wait()
	if n := failed.Load(); n != 0 {
		t.Fatalf("%d of 80 requests failed while the certificate was reloaded", n)
	}
}

func TestAnAppWithAcmeTLSAndGetCertificateAnswersTheChallengeAndServesHTTP11(t *testing.T) {
	ca := newCA(t, "CA")
	certs := &bites.Certs{}
	c, _, _ := ca.issue(t, "server", true, time.Now().Add(time.Hour))
	certs.Set(c)
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

	app.Public().Get("/x", ok[Empty])
	addr := serveTLSApp(t, app, &tls.Config{GetCertificate: certs.GetCertificate, NextProtos: []string{"http/1.1", "acme-tls/1"}})
	conn, err := tls.Dial("tcp", addr, &tls.Config{RootCAs: ca.pool(), ServerName: "bites.test", NextProtos: []string{"acme-tls/1"}})
	if err != nil {
		t.Fatal(err)
	}
	if p := conn.ConnectionState().NegotiatedProtocol; p != "acme-tls/1" {
		t.Fatalf("negotiated %q", p)
	}
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if n, err := conn.Read(make([]byte, 1)); n != 0 || err == nil {
		t.Fatalf("the challenge connection was not closed: %d %v", n, err)
	}
	conn.Close()
	if st, _, err := tlsGet(addr, &tls.Config{RootCAs: ca.pool(), ServerName: "bites.test", NextProtos: []string{"h2", "http/1.1"}}, "/x"); err != nil || !strings.Contains(st, " 200 ") {
		t.Fatalf("%q %v", st, err)
	}
}

func TestLoadCertsWithAnEmptyPathSaysWhichAndWhereItComesFrom(t *testing.T) {
	for _, tc := range []struct{ cert, key, want string }{
		{"", "", "the certificate path and the key path are both empty"},
		{"", "k.pem", "the certificate path is empty"},
		{"c.pem", "", "the key path is empty"},
	} {
		c, err := bites.LoadCerts(tc.cert, tc.key)
		if c != nil || err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "environment variable") {
			t.Errorf("LoadCerts(%q, %q) = %v, %v, want an error saying %s and where the path is read from", tc.cert, tc.key, c, err, tc.want)
		}
	}
}
