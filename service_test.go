package bites_test

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/internal/testuuid"
	"github.com/nevindra/bites/job"
	"github.com/nevindra/bites/migrate"
	"github.com/nevindra/bites/observe"
)

// svcEvents records what services did, in order, from any goroutine.
type svcEvents struct {
	mu sync.Mutex
	ev []string
}

func (e *svcEvents) add(s string) {
	e.mu.Lock()
	e.ev = append(e.ev, s)
	e.mu.Unlock()
}

func (e *svcEvents) list() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.ev)
}

func (e *svcEvents) has(s string) bool { return slices.Contains(e.list(), s) }

// recording is a Service that records each of its three functions as "name start" and so on.
func (e *svcEvents) recording(name string) bites.Service {
	f := func(what string) func(context.Context) error {
		return func(context.Context) error { e.add(name + " " + what); return nil }
	}
	return bites.Service{Name: name, Start: f("start"), BeforeShutdown: f("before"), Stop: f("stop")}
}

// svcLogBuf is a log destination that is safe to read while the app logs.
type svcLogBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *svcLogBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *svcLogBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func newSvcLogBuf() (*svcLogBuf, *slog.Logger) {
	lb := &svcLogBuf{}
	return lb, slog.New(slog.NewTextHandler(lb, nil))
}

func svcNoop(context.Context) error { return nil }

func svcWithin(t *testing.T, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { f(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s did not finish in 5 seconds", what)
	}
}

func svcEventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for i := 0; i < 5000; i++ {
		if cond() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("%s did not happen in 5 seconds", what)
}

func shutdownCtx(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// svcServeTCP serves app on a loopback port and returns the address and what Serve returns.
func svcServeTCP(t *testing.T, app *bites.App) (string, chan error) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	done := make(chan error, 1)
	go func() { done <- app.Serve(context.Background(), ln) }()
	t.Cleanup(func() { bites.CloseForTest(app) })
	return ln.Addr().String(), done
}

func TestServicesStartInRegistrationOrderAndStopInReverse(t *testing.T) {
	var e svcEvents
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})

	for _, n := range []string{"a", "b", "c"} {
		app.Manage(e.recording(n))
	}
	bitetest.New(t, app)
	if err := bites.ShutdownForTest(app, shutdownCtx(t)); err != nil {
		t.Fatal(err)
	}
	want := []string{"a start", "b start", "c start", "c before", "b before", "a before", "c stop", "b stop", "a stop"}
	if got := e.list(); !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestAServiceStartRunsAfterTheListenerIsBoundAndANoRouteRunsUntilItHasReturned(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	var e svcEvents
	app := bites.New()

	app.Public().Get("/ping", func(context.Context, Empty) (struct{}, error) { e.add("handled"); return struct{}{}, nil })
	app.Manage(bites.Service{Name: "probe", Start: func(context.Context) error {
		c, err := net.DialTimeout("tcp", ln.Addr().String(), time.Second)
		if err != nil {
			return fmt.Errorf("the listener was not bound: %w", err)
		}
		defer c.Close()
		fmt.Fprint(c, "GET /ping HTTP/1.1\r\nHost: x\r\n\r\n")
		c.SetReadDeadline(time.Now().Add(5 * time.Second))
		if line, _ := bufio.NewReader(c).ReadString('\n'); !strings.HasPrefix(line, "HTTP/1.1 503") {
			return fmt.Errorf("a route was not answered 503 during Start: %q", line)
		}
		e.add("probe start")
		return nil
	}})
	done := make(chan error, 1)
	go func() { done <- app.Serve(context.Background(), ln) }()
	t.Cleanup(func() { bites.CloseForTest(app) })
	svcEventually(t, "the probe's Start", func() bool { return e.has("probe start") })
	r, err := http.Get("http://" + ln.Addr().String() + "/ping")
	if err != nil || r.StatusCode != 204 && r.StatusCode != 200 {
		t.Fatalf("after Start the app serves: %v %v", r, err)
	}
	r.Body.Close()
}

func TestARouteRequestDuringStartIsA503AndRunsNoHandlerUntilEveryStartHasReturned(t *testing.T) {
	var e svcEvents
	release := make(chan struct{})
	entered := make(chan struct{})
	app := bites.New()

	app.Public().Get("/ping", func(context.Context, Empty) (struct{}, error) { e.add("handled"); return struct{}{}, nil })
	app.Manage(bites.Service{Name: "slow", Start: func(context.Context) error {
		close(entered)
		<-release
		e.add("slow start")
		return nil
	}})
	app.Manage(e.recording("fast"))
	addr, _ := svcServeTCP(t, app)
	<-entered
	get := func() string {
		c, err := net.Dial("tcp", addr)
		if err != nil {
			return err.Error()
		}
		defer c.Close()
		c.SetReadDeadline(time.Now().Add(5 * time.Second))
		fmt.Fprint(c, "GET /ping HTTP/1.1\r\nHost: x\r\n\r\n")
		line, _ := bufio.NewReader(c).ReadString('\n')
		return line
	}
	if l := get(); !strings.HasPrefix(l, "HTTP/1.1 503") {
		t.Fatalf("during Start got %q", l)
	}
	close(release)
	svcEventually(t, "the route to serve", func() bool { return strings.HasPrefix(get(), "HTTP/1.1 2") })
	if got, want := e.list(), []string{"slow start", "fast start", "handled"}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestAListenAndServeOnAnAddressInUseReturnsItsErrorAndStopsTheComponents(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	defer busy.Close()
	var e svcEvents
	app := bites.New(bites.Options{Logger: slog.New(slog.DiscardHandler)})

	app.Manage(e.recording("a"))
	if err := app.ListenAndServe(context.Background(), busy.Addr().String()); err == nil || errors.Is(err, bites.ErrServerClosed) {
		t.Fatalf("ListenAndServe = %v, want the bind error", err)
	}
	if got := e.list(); len(got) != 0 {
		t.Fatalf("a service ran: %v", got)
	}
}

func svcFailing(e *svcEvents, name string, err error) bites.Service {
	s := e.recording(name)
	s.Start = func(context.Context) error { e.add(name + " start"); return err }
	return s
}

func TestAFailedStartStopsTheEarlierServicesInReverseAndListenReturnsTheErrorNamingTheService(t *testing.T) {
	var e svcEvents
	lb, log := newSvcLogBuf()
	app := bites.New(bites.Options{Logger: log})

	app.Manage(e.recording("a"))
	app.Manage(e.recording("b"))
	app.Manage(svcFailing(&e, "c", errors.New("boom")))
	app.Manage(e.recording("d"))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	addr := ln.Addr().String()
	var got error
	svcWithin(t, "Serve", func() { got = app.Serve(context.Background(), ln) })
	if got == nil || got.Error() != `bites: service "c": Start: boom` {
		t.Fatalf("Serve = %v", got)
	}
	want := []string{"a start", "b start", "c start", "b stop", "a stop"}
	if g := e.list(); !slices.Equal(g, want) {
		t.Fatalf("got %v, want %v", g, want)
	}
	if c, err := net.DialTimeout("tcp", addr, 200*time.Millisecond); err == nil {
		c.Close()
		t.Fatal("the listener was left open")
	}
	if !strings.Contains(lb.String(), `service=c`) || !strings.Contains(lb.String(), "boom") {
		t.Fatalf("the log does not say which service failed:\n%s", lb)
	}
}

type startErr struct{ code int }

func (e *startErr) Error() string { return fmt.Sprint("start failed with ", e.code) }

func TestAFailedStartIsSeenByErrorsIsAndErrorsAs(t *testing.T) {
	sentinel := errors.New("sentinel")
	for _, tc := range []struct {
		name string
		err  error
		is   func(error) bool
	}{
		{"errors.Is", fmt.Errorf("wrapped: %w", sentinel), func(e error) bool { return errors.Is(e, sentinel) }},
		{"errors.As", &startErr{7}, func(e error) bool { var s *startErr; return errors.As(e, &s) && s.code == 7 }},
	} {
		var e svcEvents
		app := bites.New(bites.Options{Logger: slog.New(slog.DiscardHandler)})

		app.Manage(svcFailing(&e, "q", tc.err))
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Skip(err)
		}
		if got := app.Serve(context.Background(), ln); !tc.is(got) {
			t.Errorf("%s does not see the cause in %v", tc.name, got)
		}
	}
}

func TestAServiceWhoseStartFailedIsNotStopped(t *testing.T) {
	var e svcEvents
	app := bites.New(bites.Options{Logger: slog.New(slog.DiscardHandler)})

	app.Manage(svcFailing(&e, "x", errors.New("no")))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	app.Serve(context.Background(), ln)
	bites.CloseForTest(app)
	if got := e.list(); !slices.Equal(got, []string{"x start"}) {
		t.Fatalf("got %v", got)
	}
}

func TestAPanicInAServiceFunctionIsRecoveredLoggedAndTreatedAsItsError(t *testing.T) {
	lb, log := newSvcLogBuf()
	var e svcEvents
	app := bites.New(bites.Options{Logger: log, Clock: bitetest.NewClock()})

	app.Manage(e.recording("a"))
	app.Manage(bites.Service{Name: "bad", Stop: func(context.Context) error { panic("kaboom") }})
	bitetest.New(t, app)
	err := bites.ShutdownForTest(app, shutdownCtx(t))
	if err == nil || !strings.Contains(err.Error(), `bites: service "bad": Stop: panic: kaboom`) {
		t.Fatalf("Shutdown = %v", err)
	}
	if !e.has("a stop") {
		t.Fatal("the next Stop did not run")
	}
	if s := lb.String(); !strings.Contains(s, "kaboom") || !strings.Contains(s, "stack=") {
		t.Fatalf("the panic and its stack are not logged:\n%s", s)
	}
	// A panic in Start refuses the start.
	app2 := bites.New(bites.Options{Logger: slog.New(slog.DiscardHandler)})

	app2.Manage(bites.Service{Name: "p", Start: func(context.Context) error { panic("early") }})
	ln, err2 := net.Listen("tcp", "127.0.0.1:0")
	if err2 != nil {
		t.Skip(err2)
	}
	if got := app2.Serve(context.Background(), ln); got == nil || got.Error() != `bites: service "p": Start: panic: early` {
		t.Fatalf("Serve = %v", got)
	}
}

func TestTheContextOfStartIsTheServicesLifeAndIsCancelledJustBeforeItsStopWithCauseErrServerClosed(t *testing.T) {
	var life context.Context
	var duringBefore, duringStop error
	var cause error
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})

	app.Manage(bites.Service{
		Name:           "w",
		Start:          func(ctx context.Context) error { life = ctx; return nil },
		BeforeShutdown: func(context.Context) error { duringBefore = life.Err(); return nil },
		Stop:           func(context.Context) error { duringStop = life.Err(); cause = context.Cause(life); return nil },
	})
	bitetest.New(t, app)
	if _, ok := life.Deadline(); ok {
		t.Fatal("the life context has a deadline")
	}
	if life.Err() != nil {
		t.Fatal("the life context ended when Start returned")
	}
	bites.ShutdownForTest(app, shutdownCtx(t))
	if duringBefore != nil || duringStop == nil || !errors.Is(cause, bites.ErrServerClosed) {
		t.Fatalf("before %v, stop %v, cause %v", duringBefore, duringStop, cause)
	}
}

func TestAWorkerStartedWithTheStartContextKeepsRunningAfterStartReturns(t *testing.T) {
	var running atomic.Bool
	stopped := make(chan struct{})
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})

	app.Manage(bites.Service{Name: "worker", Start: func(ctx context.Context) error {
		running.Store(true)
		go func() { <-ctx.Done(); running.Store(false); close(stopped) }()
		return nil
	}})
	bitetest.New(t, app)
	time.Sleep(50 * time.Millisecond)
	if !running.Load() {
		t.Fatal("the worker ended after Start returned")
	}
	bites.ShutdownForTest(app, shutdownCtx(t))
	svcWithin(t, "the worker's end", func() { <-stopped })
}

func TestStopRunsAfterTheDrainSoARequestInFlightStillUsesTheService(t *testing.T) {
	var open atomic.Bool
	var stopped atomic.Bool
	entered, release := make(chan struct{}), make(chan struct{})
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})

	var usedOpen atomic.Bool
	app.Public().Get("/slow", func(context.Context, Empty) (struct{}, error) {
		close(entered)
		<-release
		usedOpen.Store(open.Load())
		return struct{}{}, nil
	})
	app.Manage(bites.Service{Name: "pool", Start: func(context.Context) error { open.Store(true); return nil },
		Stop: func(context.Context) error { open.Store(false); stopped.Store(true); return nil }})
	srv := bitetest.New(t, app)
	go srv.Do(req("GET", "/slow"))
	<-entered
	done := make(chan error, 1)
	go func() { done <- bites.ShutdownForTest(app, shutdownCtx(t)) }()
	time.Sleep(100 * time.Millisecond)
	if stopped.Load() {
		t.Fatal("Stop ran while a request was in flight")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !stopped.Load() || !usedOpen.Load() {
		t.Fatalf("stopped %v, request saw an open service %v", stopped.Load(), usedOpen.Load())
	}
}

func TestBeforeShutdownRunsAfterReadinessFailsAndBeforeTheShutdownDelayAndTheListenerClosing(t *testing.T) {
	clk := bitetest.NewClock()
	var ready, other, delayStarted int
	var srv *bitetest.Client
	probed := make(chan struct{})
	app := bites.New(bites.Options{Clock: clk, Health: bites.Health{Live: "/livez", Ready: "/readyz"}, ShutdownDelay: 5 * time.Second})

	app.Public().Get("/orders", func(context.Context, Empty) (struct{}, error) { return struct{}{}, nil })
	app.Manage(bites.Service{Name: "registry", BeforeShutdown: func(context.Context) error {
		delayStarted = clk.Pending()
		ready = srv.Do(req("GET", "/readyz")).Status
		other = srv.Do(req("GET", "/orders")).Status
		close(probed)
		return nil
	}})
	srv = bitetest.New(t, app)
	done := make(chan error, 1)
	go func() { done <- bites.ShutdownForTest(app, shutdownCtx(t)) }()
	// The two probes' connections keep read deadlines on clk until the server has closed them,
	// after Do returns. The delay's timer is then not the only one left: the engine's watchdog of
	// the default handler deadline, armed by the probes, waits up to Limits.HandlerTimeout. So the
	// clock moves 5 s at a time until Shutdown returns, whichever timer is pending first.
	svcWithin(t, "BeforeShutdown", func() { <-probed })
	srv.WaitEnded()
	var err error
	svcEventually(t, "Shutdown, the delay passed", func() bool {
		select {
		case err = <-done:
			return true
		default:
		}
		if clk.Pending() > 0 {
			clk.Advance(5 * time.Second)
		}
		return false
	})
	if err != nil {
		t.Fatal(err)
	}
	if ready != 503 || other != 200 || delayStarted != 0 {
		t.Fatalf("readiness %d, a request %d, timers pending when the hook ran %d", ready, other, delayStarted)
	}
}

func TestBeforeShutdownIsSkippedByCloseAndStopStillRuns(t *testing.T) {
	var e svcEvents
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})

	app.Manage(e.recording("a"))
	bitetest.New(t, app)
	if err := bites.CloseForTest(app); err != nil {
		t.Fatal(err)
	}
	if got, want := e.list(), []string{"a start", "a stop"}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestEveryDrainRunsAtOnceAfterEveryBeforeShutdownAndBeforeTheFirstStop(t *testing.T) {
	var e svcEvents
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})

	// Each Drain waits for the other to have begun, so two that ran one after the other would not
	// end before the grace did.
	aIn, bIn := make(chan struct{}), make(chan struct{})
	drain := func(name string, mine, other chan struct{}) func(context.Context) error {
		return func(ctx context.Context) error {
			close(mine)
			select {
			case <-other:
				e.add(name + " drain")
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	a, b := e.recording("a"), e.recording("b")
	a.Drain, b.Drain = drain("a", aIn, bIn), drain("b", bIn, aIn)
	app.Manage(a, b)
	bitetest.New(t, app)
	if err := bites.ShutdownForTest(app, shutdownCtx(t)); err != nil {
		t.Fatal(err)
	}
	got := e.list()
	if want := []string{"a start", "b start", "b before", "a before"}; !slices.Equal(got[:4], want) {
		t.Fatalf("got %v", got)
	}
	drains := slices.Sorted(slices.Values(got[4:6]))
	if want := []string{"a drain", "b drain"}; !slices.Equal(drains, want) || !slices.Equal(got[6:], []string{"b stop", "a stop"}) {
		t.Fatalf("got %v", got)
	}
}

func TestDrainRunsOnceTheShutdownDelayIsOverBesideTheDrainOfTheRequestsInFlight(t *testing.T) {
	var e svcEvents
	clk := bitetest.NewClock()
	app := bites.New(bites.Options{Clock: clk, ShutdownDelay: 5 * time.Second})
	entered, release, draining := make(chan struct{}), make(chan struct{}), make(chan struct{})
	app.Public().Get("/slow", func(context.Context, Empty) (struct{}, error) {
		close(entered)
		<-release
		e.add("request done")
		return struct{}{}, nil
	})
	app.Manage(bites.Service{
		Name:  "listener",
		Drain: func(context.Context) error { close(draining); return nil },
		Stop:  func(context.Context) error { e.add("stop"); return nil },
	})
	c := bitetest.New(t, app)
	answered := make(chan struct{})
	go func() { defer close(answered); c.Do(req("GET", "/slow")) }()
	svcWithin(t, "the request", func() { <-entered })

	armed := clk.Pending() // the request's own deadline is among them
	done := make(chan error, 1)
	go func() { done <- bites.ShutdownForTest(app, shutdownCtx(t)) }()
	svcEventually(t, "the delay's timer", func() bool { return clk.Pending() > armed })
	select {
	case <-draining:
		t.Fatal("Drain ran during the shutdown delay")
	default:
	}
	clk.Advance(5 * time.Second)
	svcWithin(t, "Drain while a request is still in flight", func() { <-draining })
	if e.has("stop") {
		t.Fatalf("a Stop ran before the requests were drained: %v", e.list())
	}
	close(release)
	svcWithin(t, "the request's answer", func() { <-answered })
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got, want := e.list(), []string{"request done", "stop"}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestDrainIsNotCalledByCloseNorByAStartThatFailed(t *testing.T) {
	t.Run("close", func(t *testing.T) {
		var e svcEvents
		app := bites.New(bites.Options{Clock: bitetest.NewClock()})
		s := e.recording("a")
		s.Drain = func(context.Context) error { e.add("a drain"); return nil }
		app.Manage(s)
		bitetest.New(t, app)
		if err := bites.CloseForTest(app); err != nil {
			t.Fatal(err)
		}
		if got, want := e.list(), []string{"a start", "a stop"}; !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})
	t.Run("a failed start", func(t *testing.T) {
		var e svcEvents
		app := bites.New(bites.Options{Clock: bitetest.NewClock()})
		s := e.recording("a")
		s.Drain = func(context.Context) error { e.add("a drain"); return nil }
		app.Manage(s, bites.Service{Name: "broken", Start: func(context.Context) error { return errors.New("no") }})
		_, served := svcServeTCP(t, app)
		if err := <-served; err == nil {
			t.Fatal("Serve returned nil for a start that failed")
		}
		if got, want := e.list(), []string{"a start", "a stop"}; !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})
}

func TestADrainThatIgnoresItsContextIsAbandonedLoggedAndTheStopsStillRun(t *testing.T) {
	var e svcEvents
	log, logger := newSvcLogBuf()
	app := bites.New(bites.Options{Clock: bitetest.NewClock(), Logger: logger})
	block := make(chan struct{})
	t.Cleanup(func() { close(block) })
	app.Manage(bites.Service{
		Name:  "stuck",
		Drain: func(context.Context) error { <-block; return nil },
		Stop:  func(context.Context) error { e.add("stop"); return nil },
	})
	bitetest.New(t, app)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	var err error
	svcWithin(t, "Shutdown", func() { err = bites.ShutdownForTest(app, ctx) })
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), `service "stuck": Drain`) {
		t.Fatalf("Shutdown returned %v", err)
	}
	if !e.has("stop") {
		t.Fatal("Stop did not run after an abandoned Drain")
	}
	if want := "Drain did not return before the shutdown context ended; it is abandoned"; !strings.Contains(log.String(), want) {
		t.Fatalf("the log does not say %q:\n%s", want, log.String())
	}
}

func TestTheErrorsAndPanicsOfTheDrainsAreReturnedByTheShutdown(t *testing.T) {
	var e svcEvents
	log, logger := newSvcLogBuf()
	app := bites.New(bites.Options{Clock: bitetest.NewClock(), Logger: logger})
	failed := errors.New("flush failed")
	app.Manage(
		bites.Service{Name: "fails", Drain: func(context.Context) error { return failed }, Stop: func(context.Context) error { e.add("fails stop"); return nil }},
		bites.Service{Name: "panics", Drain: func(context.Context) error { panic("boom") }, Stop: func(context.Context) error { e.add("panics stop"); return nil }},
	)
	bitetest.New(t, app)
	err := bites.ShutdownForTest(app, shutdownCtx(t))
	if !errors.Is(err, failed) || !strings.Contains(err.Error(), `service "panics": Drain: panic: boom`) {
		t.Fatalf("Shutdown returned %v", err)
	}
	if got, want := e.list(), []string{"panics stop", "fails stop"}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for _, want := range []string{"bites: service drain failed", "bites: panic in a service function"} {
		if !strings.Contains(log.String(), want) {
			t.Fatalf("the log does not say %q:\n%s", want, log.String())
		}
	}
}

func TestCloseDuringADrainCancelsItsContextAndStopsOnlyOnceItHasReturned(t *testing.T) {
	var e svcEvents
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})
	running, cancelled, finish := make(chan struct{}), make(chan error, 1), make(chan struct{})
	app.Manage(bites.Service{
		Name: "listener",
		Drain: func(ctx context.Context) error {
			close(running)
			<-ctx.Done()
			cancelled <- context.Cause(ctx)
			<-finish
			e.add("drain returned")
			return nil
		},
		Stop: func(context.Context) error { e.add("stop"); return nil },
	})
	bitetest.New(t, app)
	shut, closed := make(chan error, 1), make(chan error, 1)
	go func() { shut <- bites.ShutdownForTest(app, shutdownCtx(t)) }()
	svcWithin(t, "Drain", func() { <-running })
	go func() { closed <- bites.CloseForTest(app) }()
	var cause error
	svcWithin(t, "the cancel of the Drain's context", func() { cause = <-cancelled })
	if !errors.Is(cause, bites.ErrServerClosed) {
		t.Fatalf("the cause is %v, want ErrServerClosed", cause)
	}
	time.Sleep(20 * time.Millisecond) // long enough for a Stop that did not wait to have run
	if e.has("stop") {
		t.Fatalf("Stop ran beside the Drain: %v", e.list())
	}
	close(finish)
	if err := <-closed; err != nil {
		t.Fatal(err)
	}
	if err := <-shut; err != nil {
		t.Fatal(err)
	}
	if got, want := e.list(), []string{"drain returned", "stop"}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestEveryStopRunsEvenWhenAnEarlierOneReturnedAnError(t *testing.T) {
	var e svcEvents
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})

	app.Manage(e.recording("a"))
	bad := e.recording("b")
	bad.Stop = func(context.Context) error { e.add("b stop"); return errors.New("flush failed") }
	app.Manage(bad)
	app.Manage(e.recording("c"))
	bitetest.New(t, app)
	bites.ShutdownForTest(app, shutdownCtx(t))
	if got := e.list(); !slices.Equal(got[len(got)-3:], []string{"c stop", "b stop", "a stop"}) {
		t.Fatalf("got %v", got)
	}
}

func TestShutdownReturnsTheErrorsOfTheServicesJoinedWithTheEngines(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})

	app.Public().Get("/slow", func(context.Context, Empty) (struct{}, error) { close(entered); <-release; return struct{}{}, nil })
	cause := errors.New("flush failed")
	app.Manage(bites.Service{Name: "a", BeforeShutdown: func(context.Context) error { return errors.New("leave failed") }, Stop: func(context.Context) error { return cause }})
	srv := bitetest.New(t, app)
	c := srv.Conn("203.0.113.9:4000")
	c.Write([]byte("GET /slow HTTP/1.1\r\nHost: x\r\n\r\n"))
	<-entered
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	err := bites.ShutdownForTest(app, ctx)
	close(release)
	if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, cause) || !strings.Contains(err.Error(), "leave failed") {
		t.Fatalf("Shutdown = %v", err)
	}
}

func TestAStopThatIgnoresItsContextIsAbandonedLoggedAndTheNextStopStillRuns(t *testing.T) {
	lb, log := newSvcLogBuf()
	var e svcEvents
	block := make(chan struct{})
	defer close(block)
	app := bites.New(bites.Options{Logger: log, Clock: bitetest.NewClock()})

	app.Manage(e.recording("first"))
	app.Manage(bites.Service{Name: "worker", Stop: func(context.Context) error { <-block; return nil }})
	bitetest.New(t, app)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	err := bites.ShutdownForTest(app, ctx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Shutdown = %v", err)
	}
	if !e.has("first stop") {
		t.Fatal("the next Stop did not run")
	}
	if !strings.Contains(lb.String(), `bites: service \"worker\": Stop did not return before the shutdown context ended; it is abandoned`) {
		t.Fatalf("the log does not name the abandoned function:\n%s", lb)
	}
}

func TestBeforeShutdownHooksCannotSpendMoreThanHalfOfWhatIsLeftOfShutdownsContext(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	var e svcEvents
	app := bites.New(bites.Options{Logger: slog.New(slog.DiscardHandler), Clock: bitetest.NewClock()})

	app.Manage(bites.Service{Name: "hung", BeforeShutdown: func(context.Context) error { <-block; return nil }})
	app.Manage(bites.Service{Name: "after", Start: func(context.Context) error { return nil }, Stop: func(ctx context.Context) error {
		dl, _ := ctx.Deadline()
		e.add(fmt.Sprint("left ", time.Until(dl) > 300*time.Millisecond))
		return nil
	}})
	bitetest.New(t, app)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	begin := time.Now()
	err := bites.ShutdownForTest(app, ctx)
	if took := time.Since(begin); took > 700*time.Millisecond {
		t.Fatalf("a hung hook spent %v of a 1s context", took)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Shutdown = %v", err)
	}
	if got := e.list(); !slices.Equal(got, []string{"left true"}) {
		t.Fatalf("the drain was left too little: %v", got)
	}
}

func TestServeReturnsOnlyAfterTheStopsHaveReturned(t *testing.T) {
	var stopped atomic.Bool
	started := make(chan struct{})
	release := make(chan struct{})
	app := bites.New()

	app.Manage(bites.Service{Name: "slow", Stop: func(context.Context) error { <-release; stopped.Store(true); return nil }, Start: func(context.Context) error { close(started); return nil }})
	_, done := svcServeTCP(t, app)
	<-started
	go bites.ShutdownForTest(app, shutdownCtx(t))
	select {
	case err := <-done:
		t.Fatalf("Serve returned %v before the Stop", err)
	case <-time.After(150 * time.Millisecond):
	}
	close(release)
	select {
	case err := <-done:
		if err != nil || !stopped.Load() {
			t.Fatalf("Serve = %v, stopped %v", err, stopped.Load())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve never returned")
	}
}

func TestTwoServesOnOneAppStartTheServicesOnceAndStopThemOnce(t *testing.T) {
	var starts, stops atomic.Int32
	app := bites.New()

	app.Manage(bites.Service{Name: "s", Start: func(context.Context) error { starts.Add(1); return nil }, Stop: func(context.Context) error { stops.Add(1); return nil }})
	_, d1 := svcServeTCP(t, app)
	_, d2 := svcServeTCP(t, app)
	svcEventually(t, "the start", func() bool { return starts.Load() == 1 })
	time.Sleep(50 * time.Millisecond)
	if err := bites.ShutdownForTest(app, shutdownCtx(t)); err != nil {
		t.Fatal(err)
	}
	for _, d := range []chan error{d1, d2} {
		if err := <-d; err != nil {
			t.Fatalf("Serve = %v, want nil after a clean drain", err)
		}
	}
	if starts.Load() != 1 || stops.Load() != 1 {
		t.Fatalf("starts %d, stops %d", starts.Load(), stops.Load())
	}
}

func TestAShutdownWhileStartIsRunningStopsWhatStartedAndEveryServeReturnsWithoutAnError(t *testing.T) {
	var e svcEvents
	entered := make(chan struct{})
	var sawCancel atomic.Bool
	app := bites.New(bites.Options{Logger: slog.New(slog.DiscardHandler)})

	app.Manage(e.recording("a"))
	app.Manage(bites.Service{Name: "slow", Start: func(ctx context.Context) error {
		close(entered)
		<-ctx.Done()
		sawCancel.Store(true)
		return nil
	}, Stop: func(context.Context) error { e.add("slow stop"); return nil }})
	app.Manage(e.recording("never"))
	_, d1 := svcServeTCP(t, app)
	_, d2 := svcServeTCP(t, app)
	<-entered
	if err := bites.ShutdownForTest(app, shutdownCtx(t)); err != nil {
		t.Fatal(err)
	}
	for _, d := range []chan error{d1, d2} {
		// A Serve that reached the app before it stopped returns nil, the stop's result; one that
		// reached it after returns ErrServerClosed, as for any app that has stopped.
		if err := <-d; err != nil && !errors.Is(err, bites.ErrServerClosed) {
			t.Fatalf("Serve = %v, want nil or ErrServerClosed", err)
		}
	}
	if !sawCancel.Load() || e.has("never start") {
		t.Fatalf("cancelled %v, svcEvents %v", sawCancel.Load(), e.list())
	}
	got := e.list()
	if i, j := slices.Index(got, "a stop"), slices.Index(got, "slow stop"); i < 0 || j < 0 || j > i {
		t.Fatalf("svcEvents %v", got)
	}
}

func TestEachServiceFunctionLogsWhenItEndsAndAFailureLogsTheError(t *testing.T) {
	lb, log := newSvcLogBuf()
	var e svcEvents
	app := bites.New(bites.Options{Logger: log, Clock: bitetest.NewClock()})

	app.Manage(e.recording("ok"))
	bad := e.recording("bad")
	bad.Stop = func(context.Context) error { return errors.New("not flushed") }
	app.Manage(bad)
	bitetest.New(t, app)
	bites.ShutdownForTest(app, shutdownCtx(t))
	s := lb.String()
	for _, want := range []string{
		"level=INFO msg=\"bites: service started\" service=ok took=",
		"level=INFO msg=\"bites: service left\" service=bad took=",
		"level=INFO msg=\"bites: service stopped\" service=ok took=",
		"level=ERROR msg=\"bites: service stop failed\" service=bad took=",
		"err=\"not flushed\"",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("the log lacks %s:\n%s", want, s)
		}
	}
}

func TestTheStartUpSettingsListTheComponentsAndTheComponentTimeoutAsDefaultOrCustom(t *testing.T) {
	for _, tc := range []struct {
		timeout time.Duration
		source  string
		value   string
	}{
		{0, "default", "30s"},
		{time.Minute, "custom", "1m0s"},
	} {
		lb, log := newSvcLogBuf()
		app := bites.New(bites.Options{Logger: log, ComponentTimeout: tc.timeout})

		app.Manage(bites.Service{Name: "db", Stop: func(context.Context) error { return nil }})
		app.Manage(bites.Service{Name: "queue", Stop: func(context.Context) error { return nil }})
		bites.StartForTest(app)
		s := lb.String()
		for _, want := range []string{
			`setting=components value="db, queue" source=custom`,
			"setting=\"component timeout\" value=" + tc.value + " source=" + tc.source,
		} {
			if !strings.Contains(s, want) {
				t.Errorf("the settings lack %s:\n%s", want, s)
			}
		}
	}
}

// fakeTB is a testing.TB whose Fatalf records the message and ends the goroutine, and whose
// Cleanup functions are dropped, so a test can watch another test fail.
type fakeTB struct {
	testing.TB
	fatal atomic.Pointer[string]
}

func (f *fakeTB) Fatalf(format string, args ...any) {
	m := fmt.Sprintf(format, args...)
	f.fatal.Store(&m)
	runtime.Goexit()
}
func (f *fakeTB) Cleanup(func()) {}

func TestBitetestStartRunsTheStartFunctionsBeforeItReturnsAndFailsTheTestWhenOneFails(t *testing.T) {
	var started atomic.Bool
	app := bites.New()

	app.Manage(bites.Service{Name: "s", Start: func(context.Context) error { started.Store(true); return nil }})
	bitetest.New(t, app)
	if !started.Load() {
		t.Fatal("Start returned before the Start function")
	}
	// A svcFailing Start fails the test; run it in a goroutine so Fatalf's Goexit ends only it.
	ft := &fakeTB{TB: t}
	failed := make(chan struct{})
	go func() {
		defer close(failed)
		bad := bites.New()

		bad.Manage(bites.Service{Name: "bad", Start: func(context.Context) error { return errors.New("no database") }})
		bitetest.New(ft, bad)
		t.Error("Start returned for a failed Start function")
	}()
	svcWithin(t, "the svcFailing Start", func() { <-failed })
	if msg := ft.fatal.Load(); msg == nil || !strings.Contains(*msg, "no database") {
		t.Fatalf("the test did not fail with the error: %v", msg)
	}
}

func TestBitetestShutdownAndCleanupStopTheServicesSoATestLeaksNoWorker(t *testing.T) {
	var e svcEvents
	t.Run("cleanup", func(t *testing.T) {
		app := bites.New()

		app.Manage(e.recording("a"))
		bitetest.New(t, app)
	})
	if got, want := e.list(), []string{"a start", "a stop"}; !slices.Equal(got, want) {
		t.Fatalf("after the cleanup: %v", got)
	}
	var f svcEvents
	app := bites.New()

	app.Manage(f.recording("b"))
	bitetest.New(t, app)
	bites.ShutdownForTest(app, shutdownCtx(t))
	if got := f.list(); !slices.Equal(got, []string{"b start", "b before", "b stop"}) {
		t.Fatalf("after Shutdown: %v", got)
	}
}

func TestAComponentGivenToManageFromInsideAStartFailsTheStartWithTheRefusalNamingWhereItWasCalled(t *testing.T) {
	app := bites.New(bites.Options{Logger: slog.New(slog.DiscardHandler)})

	app.Manage(bites.Service{Name: "outer", Start: func(context.Context) error {
		app.Manage(bites.Service{Name: "inner", Stop: svcNoop})
		return nil
	}})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	got := app.Serve(context.Background(), ln)
	if got == nil || !strings.Contains(got.Error(), `bites: service "outer": Start: panic: app: Manage is called after Check, which has compiled every route already`) ||
		!strings.Contains(inThisDir(got.Error()), "registered at service_test.go:") {
		t.Fatalf("Serve = %v", got)
	}
}

// everyApp serves one Every job on a fake clock and calls fn's start on each run.
func everyApp(t *testing.T, interval time.Duration, fn func(context.Context) error, opts ...func(*bites.Options)) (*bitetest.Clock, *bites.App) {
	t.Helper()
	clk := bitetest.NewClock()
	o := bites.Options{Clock: clk}
	for _, f := range opts {
		f(&o)
	}
	app := bites.New(o)

	app.Manage(job.Every("job", interval, fn))
	bitetest.New(t, app)
	return clk, app
}

// tick moves the clock by d once the job has armed its next timer, which it does after a run.
func tick(t *testing.T, clk *bitetest.Clock, d time.Duration) {
	t.Helper()
	svcEventually(t, "the job to arm its timer", func() bool { _, ok := clk.Next(); return ok })
	clk.Advance(d)
}

func TestEveryRunsFnOncePerIntervalOnTheAppsClockAndNotAtStart(t *testing.T) {
	var runs atomic.Int32
	clk, _ := everyApp(t, time.Minute, func(context.Context) error { runs.Add(1); return nil })
	time.Sleep(20 * time.Millisecond)
	if n := runs.Load(); n != 0 {
		t.Fatalf("fn ran %d times at start; want 0, the first run is one interval later", n)
	}
	for i := int32(1); i <= 3; i++ {
		tick(t, clk, time.Minute)
		svcEventually(t, "the run", func() bool { return runs.Load() == i })
	}
	tick(t, clk, 30*time.Second)
	time.Sleep(20 * time.Millisecond)
	if n := runs.Load(); n != 3 {
		t.Fatalf("fn ran %d times after half an interval more; want 3", n)
	}
}

func TestAnEveryThatWorksOnAServiceContextSeesTheAppsClockAndLogger(t *testing.T) {
	lb, log := newSvcLogBuf()
	var seen atomic.Value
	clk, _ := everyApp(t, time.Hour, func(ctx context.Context) error {
		seen.Store(bites.Now(ctx))
		bites.Logger(ctx).Info("from the job")
		return nil
	}, func(o *bites.Options) { o.Logger = log })
	clk.Advance(time.Hour)
	svcEventually(t, "the run", func() bool { return seen.Load() != nil })
	if got, want := seen.Load().(time.Time), clk.Now(); !got.Equal(want) {
		t.Fatalf("bites.Now(ctx) in the job is %v; want the app's clock %v", got, want)
	}
	if !strings.Contains(lb.String(), "from the job") {
		t.Fatalf("bites.Logger(ctx) in the job is not the app's logger; log:\n%s", lb.String())
	}
}

func TestARunLongerThanTheIntervalDelaysTheNextAndNeverOverlaps(t *testing.T) {
	var running, maxRunning, runs atomic.Int32
	entered, release := make(chan struct{}, 8), make(chan struct{})
	lb, log := newSvcLogBuf()
	clk, _ := everyApp(t, time.Minute, func(context.Context) error {
		n := running.Add(1)
		if n > maxRunning.Load() {
			maxRunning.Store(n)
		}
		runs.Add(1)
		entered <- struct{}{}
		<-release
		running.Add(-1)
		return nil
	}, func(o *bites.Options) { o.Logger = log })
	clk.Advance(time.Minute)
	<-entered
	clk.Advance(2*time.Minute + 10*time.Second) // two more ticks fall due while the run is in progress
	time.Sleep(20 * time.Millisecond)
	if n := runs.Load(); n != 1 {
		t.Fatalf("a second run started while the first was in progress (%d runs)", n)
	}
	release <- struct{}{}
	svcEventually(t, "the skipped ticks to be logged", func() bool { return strings.Contains(lb.String(), "skipped=2") })
	tick(t, clk, time.Minute)
	svcWithin(t, "the next run", func() { <-entered })
	close(release)
	if m := maxRunning.Load(); m != 1 {
		t.Fatalf("%d runs overlapped", m)
	}
	if !strings.Contains(lb.String(), "the missed ticks are dropped") {
		t.Fatalf("the dropped ticks were not logged:\n%s", lb.String())
	}
}

func TestAnErrorFromEveryIsLoggedAtWarnWithTheNameAndTheLoopContinues(t *testing.T) {
	var runs atomic.Int32
	lb, log := newSvcLogBuf()
	clk, _ := everyApp(t, time.Minute, func(context.Context) error { runs.Add(1); return errors.New("db down") }, func(o *bites.Options) { o.Logger = log })
	for i := int32(1); i <= 2; i++ {
		tick(t, clk, time.Minute)
		svcEventually(t, "the run", func() bool { return runs.Load() == i })
	}
	svcEventually(t, "the second warning", func() bool { return strings.Count(lb.String(), "level=WARN") >= 2 })
	out := lb.String()
	if !strings.Contains(out, `job=job`) || !strings.Contains(out, `err="db down"`) {
		t.Fatalf("the Warn does not name the job and the error:\n%s", out)
	}
}

func TestAPanicInEveryIsRecoveredLoggedAtErrorAndTheLoopContinues(t *testing.T) {
	var runs atomic.Int32
	lb, log := newSvcLogBuf()
	clk, _ := everyApp(t, time.Minute, func(context.Context) error {
		if runs.Add(1) == 1 {
			panic("boom")
		}
		return nil
	}, func(o *bites.Options) { o.Logger = log })
	clk.Advance(time.Minute)
	svcEventually(t, "the first run", func() bool { return runs.Load() == 1 })
	svcEventually(t, "the panic log", func() bool { return strings.Contains(lb.String(), "level=ERROR") })
	tick(t, clk, time.Minute)
	svcEventually(t, "the run after the panic", func() bool { return runs.Load() == 2 })
	if !strings.Contains(lb.String(), "boom") {
		t.Fatalf("the panic value is not in the log:\n%s", lb.String())
	}
}

func TestStopWaitsForARunInProgressAndEveryDoesNotRunAgain(t *testing.T) {
	var runs atomic.Int32
	entered, release := make(chan struct{}), make(chan struct{})
	clk, app := everyApp(t, time.Minute, func(ctx context.Context) error {
		runs.Add(1)
		entered <- struct{}{}
		<-release
		return nil
	})
	clk.Advance(time.Minute)
	<-entered
	stopped := make(chan struct{})
	go func() { bites.ShutdownForTest(app, shutdownCtx(t)); close(stopped) }()
	select {
	case <-stopped:
		t.Fatal("Shutdown returned while a run was in progress")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	svcWithin(t, "Shutdown", func() { <-stopped })
	clk.Advance(time.Hour)
	time.Sleep(20 * time.Millisecond)
	if n := runs.Load(); n != 1 {
		t.Fatalf("fn ran %d times; want 1, none after Stop", n)
	}
}

func TestAWorkerRunsWithTheServicesContextAndStopCancelsItAndWaits(t *testing.T) {
	var cause atomic.Value
	returned := make(chan struct{})
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})

	app.Manage(job.Worker("w", func(ctx context.Context) error {
		<-ctx.Done()
		cause.Store(context.Cause(ctx))
		time.Sleep(30 * time.Millisecond)
		close(returned)
		return ctx.Err()
	}))
	bitetest.New(t, app)
	svcWithin(t, "Shutdown", func() { bites.ShutdownForTest(app, shutdownCtx(t)) })
	select {
	case <-returned:
	default:
		t.Fatal("Shutdown returned before the worker's run did")
	}
	if c, _ := cause.Load().(error); !errors.Is(c, bites.ErrServerClosed) {
		t.Fatalf("the worker's context cause is %v; want ErrServerClosed", c)
	}
}

func TestAWorkerThatReturnsAnErrorIsLoggedAndNotRestarted(t *testing.T) {
	var runs atomic.Int32
	lb, log := newSvcLogBuf()
	app := bites.New(bites.Options{Clock: bitetest.NewClock(), Logger: log})

	app.Manage(job.Worker("mailer", func(context.Context) error { runs.Add(1); return errors.New("smtp refused") }))
	bitetest.New(t, app)
	svcEventually(t, "the log line", func() bool { return strings.Contains(lb.String(), "not restarted") })
	out := lb.String()
	for _, want := range []string{"level=ERROR", "worker=mailer", `err="smtp refused"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("the log lacks %q:\n%s", want, out)
		}
	}
	time.Sleep(30 * time.Millisecond)
	if n := runs.Load(); n != 1 {
		t.Fatalf("the worker ran %d times; want 1", n)
	}
	svcWithin(t, "Shutdown", func() { bites.ShutdownForTest(app, shutdownCtx(t)) })
}

func TestAWorkerThatReturnsNilBeforeStopIsLoggedAtErrorToo(t *testing.T) {
	lb, log := newSvcLogBuf()
	app := bites.New(bites.Options{Clock: bitetest.NewClock(), Logger: log})

	app.Manage(job.Worker("w", func(context.Context) error { return nil }))
	bitetest.New(t, app)
	svcEventually(t, "the log line", func() bool { return strings.Contains(lb.String(), "it returned nil") })
	if !strings.Contains(lb.String(), "level=ERROR") {
		t.Fatalf("not at Error:\n%s", lb.String())
	}
}

func TestAPanicInAWorkerIsRecoveredLoggedNamingItAndNotRestarted(t *testing.T) {
	lb, log := newSvcLogBuf()
	app := bites.New(bites.Options{Clock: bitetest.NewClock(), Logger: log})

	app.Manage(job.Worker("w", func(context.Context) error { panic("kaput") }))
	bitetest.New(t, app)
	svcEventually(t, "the log lines", func() bool { return strings.Contains(lb.String(), "not restarted") })
	out := lb.String()
	if !strings.Contains(out, "kaput") || !strings.Contains(out, "worker=w") {
		t.Fatalf("the panic is not logged with the worker's name:\n%s", out)
	}
	svcWithin(t, "Shutdown", func() { bites.ShutdownForTest(app, shutdownCtx(t)) })
}

// everyAtStartApp is everyApp with EveryOptions{AtStart: true}.
func everyAtStartApp(t *testing.T, interval time.Duration, fn func(context.Context) error, opts ...func(*bites.Options)) (*bitetest.Clock, *bites.App) {
	t.Helper()
	clk := bitetest.NewClock()
	o := bites.Options{Clock: clk}
	for _, f := range opts {
		f(&o)
	}
	app := bites.New(o)

	app.Manage(job.Every("job", interval, fn, job.EveryOptions{AtStart: true}))
	bitetest.New(t, app)
	return clk, app
}

func TestAnEveryWithAtStartCallsFnRightAfterStartAndThenOncePerInterval(t *testing.T) {
	var runs atomic.Int32
	clk, _ := everyAtStartApp(t, time.Minute, func(context.Context) error { runs.Add(1); return nil })
	svcEventually(t, "the call at start", func() bool { return runs.Load() == 1 })
	time.Sleep(20 * time.Millisecond)
	if n := runs.Load(); n != 1 {
		t.Fatalf("fn ran %d times before any interval passed; want 1", n)
	}
	for i := int32(2); i <= 4; i++ {
		tick(t, clk, time.Minute)
		svcEventually(t, "the interval call", func() bool { return runs.Load() == i })
	}
	tick(t, clk, 30*time.Second)
	time.Sleep(20 * time.Millisecond)
	if n := runs.Load(); n != 4 {
		t.Fatalf("fn ran %d times after half an interval more; want 4", n)
	}
}

func TestAnEveryWithAtStartSeesTheAppsClockAndLoggerAndLogsItsErrorLikeAnIntervalCall(t *testing.T) {
	lb, log := newSvcLogBuf()
	var runs atomic.Int32
	var seen atomic.Value
	_, _ = everyAtStartApp(t, time.Hour, func(ctx context.Context) error {
		seen.Store(bites.Now(ctx))
		runs.Add(1)
		return errors.New("cache cold")
	}, func(o *bites.Options) { o.Logger = log })
	svcEventually(t, "the warning", func() bool { return strings.Contains(lb.String(), `err="cache cold"`) })
	out := lb.String()
	if !strings.Contains(out, `job=job`) || !strings.Contains(out, `err="cache cold"`) {
		t.Fatalf("the Warn of the call at start does not name the job and the error:\n%s", out)
	}
	if seen.Load() == nil {
		t.Fatal("bites.Now(ctx) was not read in the call at start")
	}
}

func TestAPanicInTheCallAtStartOfAnEveryIsRecoveredAndTheLoopContinues(t *testing.T) {
	var runs atomic.Int32
	lb, log := newSvcLogBuf()
	clk, _ := everyAtStartApp(t, time.Minute, func(context.Context) error {
		if runs.Add(1) == 1 {
			panic("boom")
		}
		return nil
	}, func(o *bites.Options) { o.Logger = log })
	svcEventually(t, "the Error", func() bool { return strings.Contains(lb.String(), "level=ERROR") })
	// The Error is logged inside the call's recovery, before the call has returned: a minute given
	// then can land while the call at start is still returning, and the loop counts that tick as
	// missed and arms the next one. So the clock moves a minute at a time until the interval call
	// comes, which is what this test holds: the loop goes on after the panic.
	svcEventually(t, "the interval call", func() bool {
		if runs.Load() < 2 {
			if _, ok := clk.Next(); ok {
				clk.Advance(time.Minute)
			}
		}
		return runs.Load() >= 2
	})
}

func TestStopDuringTheCallAtStartCancelsItsContextAndWaitsForIt(t *testing.T) {
	entered, returned := make(chan struct{}), make(chan struct{})
	var runs atomic.Int32
	_, app := everyAtStartApp(t, time.Minute, func(ctx context.Context) error {
		runs.Add(1)
		close(entered)
		<-ctx.Done()
		time.Sleep(30 * time.Millisecond)
		close(returned)
		return ctx.Err()
	})
	<-entered
	svcWithin(t, "Shutdown", func() { bites.ShutdownForTest(app, shutdownCtx(t)) })
	select {
	case <-returned:
	default:
		t.Fatal("Shutdown returned before the call at start did")
	}
	if n := runs.Load(); n != 1 {
		t.Fatalf("fn ran %d times; want 1, none after Stop", n)
	}
}

func TestACallAtStartThatOverrunsTheIntervalDropsTheMissedTicksAndLogsHowManyWereSkipped(t *testing.T) {
	var runs atomic.Int32
	entered, release := make(chan struct{}, 4), make(chan struct{})
	lb, log := newSvcLogBuf()
	clk, _ := everyAtStartApp(t, time.Minute, func(context.Context) error {
		if runs.Add(1) == 1 {
			entered <- struct{}{}
			<-release
		}
		return nil
	}, func(o *bites.Options) { o.Logger = log })
	<-entered
	clk.Advance(3*time.Minute + 30*time.Second)
	time.Sleep(20 * time.Millisecond)
	if n := runs.Load(); n != 1 {
		t.Fatalf("fn ran %d times while the call at start was in progress; want 1, never overlapped", n)
	}
	close(release)
	svcEventually(t, "the warning", func() bool { return strings.Contains(lb.String(), "skipped=3") })
	time.Sleep(20 * time.Millisecond)
	if n := runs.Load(); n != 1 {
		t.Fatalf("fn ran %d times right after the overrun; want 1, no burst", n)
	}
	tick(t, clk, 30*time.Second)
	svcEventually(t, "the next call", func() bool { return runs.Load() == 2 })
}

// orderedComponent records Migrate, Check and Run in one shared list; it brings its own
// migrations, so the app runs its Migrate.
type orderedComponent struct {
	name     string
	log      *svcEvents
	checkErr error
}

func (c orderedComponent) ComponentName() string { return c.name }
func (c orderedComponent) Migrate(context.Context, ...migrate.Set) error {
	c.log.add(c.name + " migrate")
	return nil
}
func (c orderedComponent) Migrations() migrate.Set { return migrate.Set{Name: c.name} }
func (c orderedComponent) Check(context.Context) error {
	c.log.add(c.name + " check")
	return c.checkErr
}
func (c orderedComponent) Run(ctx context.Context) error {
	c.log.add(c.name + " run")
	<-ctx.Done()
	return nil
}

// checkedOnly is a Component with only a Check.
type checkedOnly struct {
	log *svcEvents
	err error
}

func (c checkedOnly) ComponentName() string       { return "cache" }
func (c checkedOnly) Check(context.Context) error { c.log.add("cache check"); return c.err }

func TestComponentsAreMigratedThenCheckedThenRunInTheOrderManageGaveThem(t *testing.T) {
	var e svcEvents
	app := bites.New(bites.Options{Logger: slog.New(slog.DiscardHandler)})
	app.Manage(orderedComponent{name: "db", log: &e}, checkedOnly{log: &e})
	ctx, cancel := context.WithCancel(context.Background())
	_, ran := runOver(t, app, ctx)
	svcEventually(t, "the run", func() bool { return e.has("db run") })
	cancel()
	if err := runReturns(t, ran); err != nil {
		t.Fatal(err)
	}
	if got := e.list(); len(got) < 4 || !slices.Equal(got[:4], []string{"db migrate", "db check", "cache check", "db run"}) {
		t.Fatalf("events %v", got)
	}
}

// setsDB is a database that records the names of the sets it was asked to run.
type setsDB struct {
	name string
	got  *[]string
}

func (d *setsDB) ComponentName() string { return d.name }
func (d *setsDB) Migrate(_ context.Context, sets ...migrate.Set) error {
	for _, s := range sets {
		*d.got = append(*d.got, d.name+" "+s.Name)
	}
	return nil
}

// secondDB is what app.Manage is given for a second database: no Migrate of its own.
type secondDB struct{ db *setsDB }

func (s secondDB) ComponentName() string             { return s.db.name }
func (s secondDB) SecondaryMigrator() bites.Migrator { return s.db }

// storeOn is a store whose table is in the database of to; nil is the app's own.
type storeOn struct {
	name string
	to   bites.Migrator
}

func (s storeOn) ComponentName() string           { return s.name }
func (s storeOn) Migrations() migrate.Set         { return migrate.Set{Name: s.name} }
func (s storeOn) MigrationTarget() bites.Migrator { return s.to }

func TestTheSetOfAStoreOnASecondDatabaseIsMigratedThereAndEveryOtherByTheAppsMigrator(t *testing.T) {
	var got []string
	main, other := &setsDB{"main", &got}, &setsDB{"other", &got}
	app := bites.New(bites.Options{Logger: slog.New(slog.DiscardHandler)})
	app.Manage(main, secondDB{other}, storeOn{"a", other}, storeOn{"b", nil}, storeOn{"c", main}, migrate.Set{Name: "own"})
	bitetest.New(t, app)
	if want := []string{"main b", "main c", "main own", "other a"}; !slices.Equal(got, want) {
		t.Fatalf("sets run %q, want %q", got, want)
	}
}

func TestAnAppWhoseOnlySetsAreOnASecondDatabaseNeedsNoMigratorOfItsOwn(t *testing.T) {
	var got []string
	other := &setsDB{"other", &got}
	app := bites.New(bites.Options{Logger: slog.New(slog.DiscardHandler)})
	app.Manage(secondDB{other}, storeOn{"a", other})
	bitetest.New(t, app)
	if want := []string{"other a"}; !slices.Equal(got, want) {
		t.Fatalf("sets run %q, want %q", got, want)
	}
}

type emptySource struct {
	checked *bool
}

func (e emptySource) ComponentName() string       { return "ext" }
func (e emptySource) Migrations() migrate.Set     { return migrate.Set{} }
func (e emptySource) Check(context.Context) error { *e.checked = true; return nil }

func TestAMigrationSourceReturningZeroSetSkipsMigrateAndNeedsNoMigrator(t *testing.T) {
	var got []string
	main := &setsDB{"main", &got}
	checked := false
	app := bites.New(bites.Options{Logger: slog.New(slog.DiscardHandler)})
	app.Manage(main, emptySource{checked: &checked})
	bitetest.New(t, app)
	if len(got) != 0 {
		t.Fatalf("Migrate was called with %q, want no calls", got)
	}
	if !checked {
		t.Fatal("Check was not called")
	}

	checked2 := false
	noMig := bites.New(bites.Options{Logger: slog.New(slog.DiscardHandler)})
	noMig.Manage(emptySource{checked: &checked2})
	bitetest.New(t, noMig)
	if !checked2 {
		t.Fatal("Check was not called without a Migrator")
	}
}

func TestAFailingCheckStopsTheStartBeforeAnyRunAndServeReturnsItNamingTheComponent(t *testing.T) {
	var e svcEvents
	app := bites.New(bites.Options{Logger: slog.New(slog.DiscardHandler)})
	app.Manage(orderedComponent{name: "db", log: &e}, checkedOnly{log: &e, err: errors.New("redis is not reachable")})
	_, ran := runOver(t, app, context.Background())
	err := runReturns(t, ran)
	if err == nil || !strings.Contains(err.Error(), "cache") || !strings.Contains(err.Error(), "redis is not reachable") {
		t.Fatalf("Serve = %v", err)
	}
	if e.has("db run") {
		t.Fatalf("a Run started after a failed Check: %v", e.list())
	}
}

type blockingCheck struct {
	entered   chan struct{}
	cancelled chan error
}

func (b blockingCheck) ComponentName() string { return "slow-check" }
func (b blockingCheck) Check(ctx context.Context) error {
	close(b.entered)
	<-ctx.Done()
	b.cancelled <- context.Cause(ctx)
	return ctx.Err()
}

func TestACheckThatExceedsComponentTimeoutReceivesDeadlineAndCancellation(t *testing.T) {
	bc := blockingCheck{entered: make(chan struct{}), cancelled: make(chan error, 1)}
	app := bites.New(bites.Options{
		Logger:           slog.New(slog.DiscardHandler),
		ComponentTimeout: 50 * time.Millisecond,
	})
	app.Manage(bc)
	_, ran := runOver(t, app, context.Background())
	svcWithin(t, "Check entered", func() { <-bc.entered })
	err := runReturns(t, ran)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Serve = %v, want DeadlineExceeded", err)
	}
	var cause error
	svcWithin(t, "Check context cancelled", func() { cause = <-bc.cancelled })
	if !errors.Is(cause, context.DeadlineExceeded) {
		t.Fatalf("Check context cause = %v, want DeadlineExceeded", cause)
	}
}

func TestShutdownCancelsAnInFlightCheckHookImmediately(t *testing.T) {
	bc := blockingCheck{entered: make(chan struct{}), cancelled: make(chan error, 1)}
	app := bites.New(bites.Options{
		Logger:           slog.New(slog.DiscardHandler),
		ComponentTimeout: 10 * time.Second,
	})
	app.Manage(bc)
	ctx, cancel := context.WithCancel(context.Background())
	_, ran := runOver(t, app, ctx)
	svcWithin(t, "Check entered", func() { <-bc.entered })
	cancel()
	var cause error
	svcWithin(t, "Check context cancelled by shutdown", func() { cause = <-bc.cancelled })
	if !errors.Is(cause, bites.ErrServerClosed) {
		t.Fatalf("Check context cause = %v, want ErrServerClosed", cause)
	}
	if err := runReturns(t, ran); err != nil {
		t.Fatalf("Serve = %v, want nil on clean shutdown during Check", err)
	}
}

// slowDB is a Migrator and a Checker whose calls run until their context ends and then take a
// moment to say what happened, as a driver that cancels a statement does.
type slowDB struct {
	migrate, check error
}

func (d slowDB) ComponentName() string { return "db" }

func (d slowDB) Migrate(ctx context.Context, _ ...migrate.Set) error {
	if d.migrate == nil {
		return nil
	}
	<-ctx.Done()
	time.Sleep(20 * time.Millisecond)
	return d.migrate
}

func (d slowDB) Check(ctx context.Context) error {
	if d.check == nil {
		return nil
	}
	<-ctx.Done()
	time.Sleep(20 * time.Millisecond)
	return d.check
}

func TestAMigrateOrACheckThatOutlivesComponentTimeoutKeepsItsOwnErrorAndNamesTheOptionToRaise(t *testing.T) {
	for _, tc := range []struct {
		phase string
		db    slowDB
	}{
		{"Migrate", slowDB{migrate: errors.New("the index did not finish building")}},
		{"Check", slowDB{check: errors.New("dial tcp 10.0.0.9:5432: context deadline exceeded")}},
	} {
		lb, log := newSvcLogBuf()
		app := bites.New(bites.Options{Logger: log, ComponentTimeout: 30 * time.Millisecond})
		app.Manage(tc.db, migrate.FS("app", fstest.MapFS{"0001_a.sql": {Data: []byte("SELECT 1")}}, "."))
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Skip(err)
		}
		got := app.Serve(context.Background(), ln)
		own := cmp.Or(tc.db.migrate, tc.db.check)
		if got == nil || !errors.Is(got, own) || !strings.Contains(got.Error(), tc.phase+" did not return within Options.ComponentTimeout (30ms)") {
			t.Errorf("%s: Serve = %v, want its own error and the option to raise", tc.phase, got)
		}
		if s := lb.String(); strings.Contains(s, "shutdown context") || !strings.Contains(s, own.Error()) {
			t.Errorf("%s: the log:\n%s", tc.phase, s)
		}
	}
}

// deafDB is a Checker that ignores its context.
type deafDB struct{ release chan struct{} }

func (deafDB) ComponentName() string { return "deaf" }

func (d deafDB) Check(context.Context) error { <-d.release; return nil }

func TestACheckThatIgnoresItsContextIsAbandonedNamingComponentTimeout(t *testing.T) {
	db := deafDB{make(chan struct{})}
	defer close(db.release)
	lb, log := newSvcLogBuf()
	app := bites.New(bites.Options{Logger: log, ComponentTimeout: 30 * time.Millisecond})
	app.Manage(db)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	got := app.Serve(context.Background(), ln)
	const want = "Check did not return within Options.ComponentTimeout (30ms)"
	if !errors.Is(got, context.DeadlineExceeded) || !strings.Contains(got.Error(), want) || !strings.Contains(lb.String(), "it is abandoned") {
		t.Fatalf("Serve = %v, log:\n%s", got, lb.String())
	}
}

// closeOnce is a Component that only holds something to close.
type closeOnce struct {
	name   string
	closed *svcEvents
}

func (c closeOnce) ComponentName() string { return c.name }

func (c closeOnce) Close() error { c.closed.add(c.name + " close"); return nil }

func TestWhatIsNeverReachedIsClosedOnEveryEarlyEndOfAStart(t *testing.T) {
	for name, tc := range map[string]struct {
		first func(cancel context.CancelFunc) bites.Component
		want  []string
	}{
		"the context ends during a Check": {
			func(cancel context.CancelFunc) bites.Component { return checkFunc(cancel) },
			[]string{"late stop", "pool close"},
		},
		"the context ends during a Start": {
			func(cancel context.CancelFunc) bites.Component {
				return bites.Service{Name: "first", Start: func(ctx context.Context) error { cancel(); <-ctx.Done(); return nil }}
			},
			[]string{"late stop", "pool close"},
		},
		"a Start fails": {
			func(context.CancelFunc) bites.Component {
				return bites.Service{Name: "first", Start: func(context.Context) error { return errors.New("no") }}
			},
			[]string{"late stop", "pool close"},
		},
	} {
		var got svcEvents
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		app := bites.New(bites.Options{Logger: slog.New(slog.DiscardHandler)})
		app.Manage(closeOnce{"pool", &got}, tc.first(cancel),
			bites.Service{Name: "never", Start: func(context.Context) error { got.add("never start"); return nil },
				Stop: func(context.Context) error { got.add("never stop"); return nil }},
			bites.Service{Name: "late", Stop: func(context.Context) error { got.add("late stop"); return nil }})
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Skip(err)
		}
		_ = app.Serve(ctx, ln)
		if l := got.list(); !slices.Equal(l, tc.want) {
			t.Errorf("%s: %v, want %v", name, l, tc.want)
		}
	}
}

// checkFunc is a Checker that ends the app's context and returns once the start is told to stop.
type checkFunc context.CancelFunc

func (checkFunc) ComponentName() string { return "first" }

func (f checkFunc) Check(ctx context.Context) error { f(); <-ctx.Done(); return ctx.Err() }

func TestAFailedPhaseLogsThatItFailedAndNotThatItRan(t *testing.T) {
	boom := errors.New("boom")
	for phase, tc := range map[string]struct {
		c         []bites.Component
		want, not string
	}{
		"Start":          {[]bites.Component{bites.Service{Name: "s", Start: func(context.Context) error { return boom }}}, "bites: service start failed", "bites: service started"},
		"Migrate":        {[]bites.Component{failingDB{migrate: boom}, migrate.FS("app", fstest.MapFS{"0001_a.sql": {Data: []byte("SELECT 1")}}, ".")}, "bites: migrations failed", "bites: migrations ran"},
		"Check":          {[]bites.Component{failingDB{check: boom}}, "bites: component check failed", "bites: component checked"},
		"Stop":           {[]bites.Component{bites.Service{Name: "s", Stop: func(context.Context) error { return boom }}}, "bites: service stop failed", "bites: service stopped"},
		"BeforeShutdown": {[]bites.Component{bites.Service{Name: "s", BeforeShutdown: func(context.Context) error { return boom }}}, "bites: service leave failed", "bites: service left"},
	} {
		lb, log := newSvcLogBuf()
		app := bites.New(bites.Options{Logger: log})
		app.Manage(tc.c...)
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Skip(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(50*time.Millisecond, cancel)
		_ = app.Serve(ctx, ln)
		if s := lb.String(); !strings.Contains(s, `level=ERROR msg="`+tc.want+`"`) || strings.Contains(s, `msg="`+tc.not+`"`) {
			t.Errorf("%s: want %q at Error and no %q:\n%s", phase, tc.want, tc.not, s)
		}
	}
}

type failingDB struct{ migrate, check error }

func (failingDB) ComponentName() string                           { return "db" }
func (d failingDB) Migrate(context.Context, ...migrate.Set) error { return d.migrate }
func (d failingDB) Check(context.Context) error                   { return d.check }

// stuckLog is a log whose reader stops when stuck is set: every write then waits for release.
type stuckLog struct {
	stuck   atomic.Bool
	release chan struct{}
}

func (s *stuckLog) Write(p []byte) (int, error) {
	if s.stuck.Load() {
		<-s.release
	}
	return len(p), nil
}

func TestServeStopsAcceptingWhileTheLogWriterIsBlocked(t *testing.T) {
	w := &stuckLog{release: make(chan struct{})}
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(w, nil))})
	app.Manage(bites.Service{Name: "a", BeforeShutdown: svcNoop}, bites.Service{Name: "b", BeforeShutdown: svcNoop})
	app.Public().Get("/x", ok[Empty])
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- app.Serve(ctx, ln) }()
	svcEventually(t, "the app to serve", func() bool {
		res, err := http.Get("http://" + ln.Addr().String() + "/x")
		if err != nil {
			return false
		}
		res.Body.Close()
		return res.StatusCode == 200
	})
	w.stuck.Store(true)
	cancel()
	svcEventually(t, "the listener to close while the log is stuck", func() bool {
		c, err := net.Dial("tcp", ln.Addr().String())
		if err == nil {
			c.Close()
		}
		return err != nil
	})
	close(w.release)
	select {
	case err := <-served:
		if err != nil {
			t.Fatalf("Serve = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return")
	}
}

func TestTheStartUpSettingsStateEverySettingThatWasGiven(t *testing.T) {
	lb, log := newSvcLogBuf()
	app := bites.New(bites.Options{
		Logger: log, Clock: bitetest.NewClock(), ShutdownDelay: 5 * time.Second, AnyOrigin: true,
		Decompression: []bites.Decoder{bites.GzipDecoder()}, WebSocketCompression: &bites.WebSocketCompression{},
		TraceContext: bites.TraceContext{On: true}, Observers: []bites.Observer{observe.AccessLog()},
		ErrorMapper: func(error) *bites.StatusError { return nil }, AuthRealm: "shop",
		Types: []bites.TypeInfo{bites.TextFormat[testuuid.UUID]("uuid")},
	})
	bites.StartForTest(app)
	s := lb.String()
	for _, want := range []string{
		`setting="shutdown delay" value=5s source=custom`, `setting=origins value=any source=custom`,
		`setting=decompression value=gzip source=custom`, `setting="websocket compression min size bytes" value=256 source=custom`,
		`setting="trace context" value=on source=custom`, `setting=observers value=*observe.`,
		`setting="error mapper" value=given source=custom`, `setting="auth realm" value=shop source=custom`,
		`setting=clock value=*bitetest.Clock source=custom`, `setting=types`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("the settings lack %s:\n%s", want, s)
		}
	}
	lb, log = newSvcLogBuf()
	app = bites.New(bites.Options{Logger: log, Origins: []string{"https://shop.example"}})
	bites.StartForTest(app)
	if s := lb.String(); !strings.Contains(s, `setting=origins value=https://shop.example source=custom`) || strings.Contains(s, `setting="shutdown delay"`) || strings.Contains(s, "setting=observers") {
		t.Errorf("the settings:\n%s", s)
	}
}
