package bitetest_test

import (
	"context"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/job"
)

// endCounter is an Observer that counts the requests whose End has run, after holding each one
// on gate when gate is set.
type endCounter struct {
	ended atomic.Int64
	gate  chan struct{}
	last  atomic.Value // bites.Outcome
}

func (e *endCounter) Start(ctx context.Context, _ bites.Request) context.Context { return ctx }
func (e *endCounter) End(_ context.Context, _ bites.Request, o bites.Outcome) {
	if e.gate != nil {
		<-e.gate
	}
	e.last.Store(o)
	e.ended.Add(1)
}

func (e *endCounter) outcome() bites.Outcome {
	o, _ := e.last.Load().(bites.Outcome)
	return o
}

type none struct{}

func startCounting(t *testing.T, e *endCounter, register func(*bites.App)) *bitetest.Client {
	t.Helper()
	app := bites.New(bites.Options{Clock: bitetest.NewClock(), Observers: []bites.Observer{e}})

	register(app)
	return bitetest.New(t, app)
}

func getX(app *bites.App) {
	app.Public().Get("/x", func(context.Context, none) (none, error) { return none{}, nil })
}

func TestWaitEndedReturnsOnlyAfterTheEndOfEveryRequestAnswered(t *testing.T) {
	e := &endCounter{}
	srv := startCounting(t, e, getX)
	for i := 1; i <= 200; i++ {
		srv.Do(bitetest.Request{Method: "GET", Target: "/x"})
		srv.WaitEnded()
		if got := e.ended.Load(); got != int64(i) {
			t.Fatalf("after request %d, %d Ends have run", i, got)
		}
	}
}

func TestWaitEndedWaitsForRequestsOnSeveralConnectionsAtOnce(t *testing.T) {
	e := &endCounter{}
	srv := startCounting(t, e, getX)
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() { defer wg.Done(); srv.Do(bitetest.Request{Method: "GET", Target: "/x"}) }()
	}
	wg.Wait()
	srv.WaitEnded()
	if got := e.ended.Load(); got != 20 {
		t.Fatalf("%d Ends have run, want 20", got)
	}
}

func TestWaitEndedDoesNotReturnWhileAnObserversEndIsStillRunning(t *testing.T) {
	e := &endCounter{gate: make(chan struct{})}
	srv := startCounting(t, e, getX)
	srv.Do(bitetest.Request{Method: "GET", Target: "/x"})
	returned := make(chan struct{})
	go func() { srv.WaitEnded(); close(returned) }()
	select {
	case <-returned:
		t.Fatal("WaitEnded returned with an End still held")
	case <-time.After(50 * time.Millisecond):
	}
	close(e.gate)
	select {
	case <-returned:
	case <-time.After(5 * time.Second):
		t.Fatal("WaitEnded did not return after the End finished")
	}
	if e.ended.Load() != 1 {
		t.Fatal("End had not run")
	}
}

func TestWaitEndedWaitsForAStreamsLastByteAndSeesItsSize(t *testing.T) {
	e := &endCounter{}
	srv := startCounting(t, e, func(app *bites.App) {
		app.Public().Get("/s", func(context.Context, none) (bites.Stream, error) {
			return bites.Stream{ContentType: "application/octet-stream", Write: func(_ context.Context, w *bites.StreamWriter) error {
				w.Write([]byte("hello"))
				return nil
			}}, nil
		})
	})
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/s"}); r.Text() != "hello" {
		t.Fatalf("body %q", r.Text())
	}
	srv.WaitEnded()
	if o := e.outcome(); !o.Streamed || o.Written != 5 {
		t.Fatalf("outcome %+v", o)
	}
}

func TestWaitEndedSeesTheEndOfAWebSocketUpgradeWithoutClosingTheSocket(t *testing.T) {
	e := &endCounter{}
	srv := startCounting(t, e, func(app *bites.App) {
		app.Public().WebSocket("/ws", func(_ context.Context, _ none, s *bites.Socket[out]) (bites.Inbox[msg], error) {
			return bites.Inbox[msg]{OnMessage: func(_ context.Context, m msg) error { return s.Send(out{Text: m.Text}) }}, nil
		})
	})
	w := srv.Dial("/ws")
	srv.WaitEnded()
	if o := e.outcome(); e.ended.Load() != 1 || !o.Upgraded {
		t.Fatalf("%d Ends, outcome %+v", e.ended.Load(), o)
	}
	w.SendText(`{"text":"still open"}`)
	if got := w.ReadText(); got != `{"text":"still open"}` {
		t.Fatalf("got %q", got)
	}
}

func TestWaitEndedSeesTheEndOfARequestWhoseClientLeftMidHandler(t *testing.T) {
	e := &endCounter{}
	entered := make(chan struct{})
	srv := startCounting(t, e, func(app *bites.App) {
		app.Public().Get("/slow", func(ctx context.Context, _ none) (none, error) {
			close(entered)
			<-ctx.Done()
			return none{}, nil
		})
	})
	c := srv.Conn("203.0.113.9:4000")
	if _, err := c.Write([]byte("GET /slow HTTP/1.1\r\nHost: test\r\n\r\n")); err != nil {
		t.Fatal(err)
	}
	<-entered
	c.Close()
	srv.WaitEnded()
	if o := e.outcome(); e.ended.Load() != 1 || !o.Abandoned {
		t.Fatalf("%d Ends, outcome %+v", e.ended.Load(), o)
	}
}

func TestWaitEndedReturnsAtOnceWithNothingServedAndWithAnIdleConnection(t *testing.T) {
	srv := startCounting(t, &endCounter{}, getX)
	srv.WaitEnded()
	idle := srv.Conn("203.0.113.9:4000") // no request sent: idle, not in flight
	defer idle.Close()
	srv.WaitEnded()
}

// warmingComponent is a Component whose Ready turns true on its own goroutine after a real pause:
// a broker that has not yet connected, a cache still filling.
type warmingComponent struct {
	ready atomic.Bool
	after time.Duration
}

func (w *warmingComponent) ComponentName() string { return "warming" }

func (w *warmingComponent) Ready() bool { return w.ready.Load() }
func (w *warmingComponent) Run(ctx context.Context) error {
	if w.after >= 0 {
		time.Sleep(w.after)
		w.ready.Store(true)
	}
	<-ctx.Done()
	return nil
}

func TestNewReturnsOnlyOnceEveryComponentIsReadyAsADeploymentSendsNoTrafficBefore(t *testing.T) {
	w := &warmingComponent{after: 60 * time.Millisecond}
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})
	app.Manage(w)
	bitetest.New(t, app)
	if !w.Ready() {
		t.Fatal("New returned while a Component was not ready: a request would meet it before /readyz says 200")
	}
}

// TestChildNeverReady starts an app whose Component is never ready, and asks /readyz.
func TestChildNeverReady(t *testing.T) {
	if os.Getenv("BITETEST_WAIT_CHILD") == "" {
		t.Skip("run by its parent")
	}
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})
	app.Manage(&warmingComponent{after: -1})
	srv := bitetest.New(t, app)
	srv.Get("/readyz").Expect(503)
}

func TestNewGoesOnWithAComponentThatIsNeverReadyAfterTheWaitAndNamesItInTheLog(t *testing.T) {
	out, took := runWithWait(t, "TestChildNeverReady", "50ms")
	for _, want := range []string{"--- PASS: TestChildNeverReady", "bitetest.New: warming not ready after 50ms: the test goes on, as the app serves while its Ready returns false and /readyz answers 503"} {
		if !strings.Contains(out, want) {
			t.Fatalf("no %q in\n%s", want, out)
		}
	}
	if took > 4*time.Second {
		t.Fatalf("the child took %v: the wait was not the one set", took)
	}
}

func TestSettleReturnsOnlyAfterTheEveryAndCronRunsAnAdvanceStartedHaveReturned(t *testing.T) {
	clk := bitetest.NewClock()
	app := bites.New(bites.Options{Clock: clk})
	var every, cron atomic.Int64
	slow := func(n *atomic.Int64) func(context.Context) error {
		return func(context.Context) error {
			time.Sleep(30 * time.Millisecond) // real time: the run is still going when Advance returns
			n.Add(1)
			return nil
		}
	}
	app.Manage(job.Every("sweep", time.Hour, slow(&every)), job.Cron("report", "CRON_TZ=UTC 0 * * * *", slow(&cron)))
	bitetest.New(t, app)
	clk.Advance(time.Hour)
	clk.Settle()
	if every.Load() != 1 || cron.Load() != 1 {
		t.Fatalf("after Settle: every ran %d times, cron %d; want 1 and 1", every.Load(), cron.Load())
	}
	clk.Settle() // nothing going: returns at once
}

func TestSettlePanicsNamingTheRunsStillGoingWhenAJobWaitsOnTheTest(t *testing.T) {
	clk := bitetest.NewClock()
	app := bites.New(bites.Options{Clock: clk})
	gate := make(chan struct{})
	app.Manage(job.Every("blocked", time.Hour, func(ctx context.Context) error {
		select {
		case <-gate:
		case <-ctx.Done():
		}
		return nil
	}))
	bitetest.New(t, app)
	clk.Advance(time.Hour)
	defer close(gate)
	defer func() {
		p, _ := recover().(string)
		if !strings.Contains(p, "1 job run(s)") || !strings.Contains(p, "still going") {
			t.Fatalf("Settle panicked with %q", p)
		}
	}()
	clk.Settle()
	t.Fatal("Settle returned while a run was blocked")
}
