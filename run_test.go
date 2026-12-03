package bites_test

import (
	"bufio"
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/internal/memconn"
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

func (failingRunner) Name() string                  { return "feed" }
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
