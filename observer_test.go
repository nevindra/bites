package bites_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/middleware"
	"github.com/nevindra/bites/observe"
)

// recorder is an Observer that writes what it is told into a shared list and hands each Outcome
// to the test.
type recorder struct {
	name string
	mu   *sync.Mutex
	log  *[]string
	outs chan bites.Outcome
	reqs chan bites.Request

	panicStart, panicEnd bool
}

type obsKey string

func newRecorder(name string, mu *sync.Mutex, log *[]string) *recorder {
	return &recorder{name: name, mu: mu, log: log, outs: make(chan bites.Outcome, 16), reqs: make(chan bites.Request, 16)}
}

func (r *recorder) note(s string) {
	r.mu.Lock()
	*r.log = append(*r.log, s)
	r.mu.Unlock()
}

func (r *recorder) Start(ctx context.Context, req bites.Request) context.Context {
	r.note("start " + r.name)
	if r.panicStart {
		panic("start " + r.name)
	}
	return context.WithValue(ctx, obsKey(r.name), r.name)
}

func (r *recorder) End(ctx context.Context, req bites.Request, out bites.Outcome) {
	r.note(fmt.Sprintf("end %s ctx=%v", r.name, ctx.Value(obsKey(r.name))))
	r.reqs <- req
	r.outs <- out
	if r.panicEnd {
		panic("end " + r.name)
	}
}

func (r *recorder) outcome(t *testing.T) bites.Outcome {
	t.Helper()
	select {
	case o := <-r.outs:
		return o
	case <-time.After(5 * time.Second):
		t.Fatal("End was not called in 5 s")
		return bites.Outcome{}
	}
}

func (r *recorder) none(t *testing.T) {
	t.Helper()
	select {
	case o := <-r.outs:
		t.Fatalf("End was called: %+v", o)
	case <-time.After(20 * time.Millisecond):
	}
}

// observed starts an app with the recorder as its only Observer and a log the test can read.
func observed(t *testing.T, rec bites.Observer, register func(*bites.App), opts ...func(*bites.Options)) (*bitetest.Client, *bitetest.Clock, *logBuf) {
	t.Helper()
	lb := &logBuf{}
	clk := bitetest.NewClock()
	o := bites.Options{Clock: clk, Logger: slog.New(slog.NewTextHandler(lb, nil)), Observers: []bites.Observer{rec}}
	for _, f := range opts {
		f(&o)
	}
	app := bites.New(o)

	register(app)
	return bitetest.New(t, app), clk, lb
}

func TestObserversStartInTheOrderGivenAndEndInReverseEachWithTheContextItsStartReturned(t *testing.T) {
	var mu sync.Mutex
	var log []string
	a, b := newRecorder("a", &mu, &log), newRecorder("b", &mu, &log)
	app := bites.New(bites.Options{Clock: bitetest.NewClock(), Observers: []bites.Observer{a, b}})

	app.Use(bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
		mu.Lock()
		log = append(log, fmt.Sprintf("middleware sees a=%v b=%v", ctx.Value(obsKey("a")), ctx.Value(obsKey("b"))))
		mu.Unlock()
		return next.Call(ctx), nil
	}))
	app.Public().Get("/users/{id}", func(ctx context.Context, in GetUser) (User, error) {
		mu.Lock()
		log = append(log, fmt.Sprintf("handler sees b=%v", ctx.Value(obsKey("b"))))
		mu.Unlock()
		return getUser(ctx, in)
	})
	srv := bitetest.New(t, app)
	srv.Do(req("GET", "/users/1"))
	a.outcome(t)
	b.outcome(t)
	mu.Lock()
	got := strings.Join(log, "; ")
	mu.Unlock()
	want := "start a; start b; middleware sees a=a b=b; handler sees b=b; end b ctx=b; end a ctx=a"
	if got != want {
		t.Fatalf("\n got  %s\n want %s", got, want)
	}
}

func TestTheOutcomeHasTheRoutePatternTheStatusTheBytesAndTheDurationOnTheAppsClock(t *testing.T) {
	var mu sync.Mutex
	var log []string
	rec := newRecorder("r", &mu, &log)
	var clk *bitetest.Clock
	srv, clk, _ := observed(t, rec, func(app *bites.App) {
		g := app.Public().Group("/v1")
		g.Post("/users/{id}", func(ctx context.Context, in struct {
			ID   int64 `path:"id"`
			Body struct{ Name string }
		}) (User, error) {
			clk.Advance(250 * time.Millisecond)
			return User{ID: in.ID, Name: in.Body.Name}, nil
		})
	})
	body := `{"name":"ada"}`
	r := srv.Do(jsonReq("POST", "/v1/users/7", body))
	o := rec.outcome(t)
	want := bites.Outcome{Route: "/v1/users/{id}", Status: 200, Read: int64(len(body)), Written: int64(len(r.Body)), Duration: 250 * time.Millisecond}
	if !reflect.DeepEqual(o, want) {
		t.Fatalf("\n got  %+v\n want %+v", o, want)
	}
}

func TestA404AndA405AreObservedWithAnEmptyRoute(t *testing.T) {
	var mu sync.Mutex
	var log []string
	rec := newRecorder("r", &mu, &log)
	srv, _, _ := observed(t, rec, func(app *bites.App) { app.Public().Get("/users/{id}", getUser) })
	srv.Do(req("GET", "/nope"))
	if o := rec.outcome(t); o.Route != "" || o.Status != 404 {
		t.Fatalf("%+v", o)
	}
	srv.Do(req("DELETE", "/users/1"))
	if o := rec.outcome(t); o.Route != "" || o.Status != 405 {
		t.Fatalf("%+v", o)
	}
}

func TestAStreamIsObservedWhenItEndsWithTheBytesItSent(t *testing.T) {
	var mu sync.Mutex
	var log []string
	rec := newRecorder("r", &mu, &log)
	srv, _, _ := observed(t, rec, func(app *bites.App) {
		app.Public().Get("/s", func(context.Context, Empty) (bites.Stream, error) {
			return bites.Stream{ContentType: "application/octet-stream", Write: func(_ context.Context, w *bites.StreamWriter) error {
				w.Write([]byte("hello "))
				w.Flush()
				w.Write([]byte("world"))
				return nil
			}}, nil
		})
	})
	r := srv.Do(req("GET", "/s"))
	o := rec.outcome(t)
	if r.Text() != "hello world" || o.Status != 200 || !o.Streamed || o.Written != 11 || o.Route != "/s" {
		t.Fatalf("body %q, outcome %+v", r.Text(), o)
	}
}

func TestAPanicInTheHandlerIsObservedAsPanickedWithThe500(t *testing.T) {
	var mu sync.Mutex
	var log []string
	rec := newRecorder("r", &mu, &log)
	srv, _, _ := observed(t, rec, func(app *bites.App) {
		app.Public().Get("/boom", func(context.Context, Empty) (Empty, error) { panic("boom") })
	})
	r := srv.Do(req("GET", "/boom"))
	o := rec.outcome(t)
	if r.Status != 500 || o.Status != 500 || !o.Panicked || o.Written != int64(len(r.Body)) || o.Route != "/boom" {
		t.Fatalf("answer %d, outcome %+v", r.Status, o)
	}
}

func TestAPanicInAnObserversStartIsTheRequestsPanicAndTheObserversBeforeItStillEnd(t *testing.T) {
	var mu sync.Mutex
	var log []string
	a, b, c := newRecorder("a", &mu, &log), newRecorder("b", &mu, &log), newRecorder("c", &mu, &log)
	b.panicStart = true
	lb := &logBuf{}
	app := bites.New(bites.Options{Clock: bitetest.NewClock(), Logger: slog.New(slog.NewTextHandler(lb, nil)), Observers: []bites.Observer{a, b, c}})

	app.Public().Get("/users/{id}", getUser)
	srv := bitetest.New(t, app)
	if r := srv.Do(req("GET", "/users/1")); r.Status != 500 {
		t.Fatalf("status %d", r.Status)
	}
	if o := a.outcome(t); !o.Panicked || o.Status != 500 {
		t.Fatalf("%+v", o)
	}
	b.none(t)
	c.none(t)
	if !strings.Contains(lb.String(), "panic serving request") {
		t.Fatalf("the panic was not logged: %s", lb)
	}
}

func TestAPanicInAnObserversEndIsLoggedTheOthersStillEndAndTheConnectionCloses(t *testing.T) {
	var mu sync.Mutex
	var log []string
	a, b := newRecorder("a", &mu, &log), newRecorder("b", &mu, &log)
	b.panicEnd = true
	lb := &logBuf{}
	app := bites.New(bites.Options{Clock: bitetest.NewClock(), Logger: slog.New(slog.NewTextHandler(lb, nil)), Observers: []bites.Observer{a, b}})

	app.Public().Get("/users/{id}", getUser)
	srv := bitetest.New(t, app)
	c := srv.Conn("203.0.113.9:1")
	defer c.Close()
	fmt.Fprint(c, "GET /users/1 HTTP/1.1\r\nHost: x\r\n\r\n")
	if r := srv.ReadResponse(c, false); r.Status != 200 {
		t.Fatalf("status %d", r.Status)
	}
	b.outcome(t)
	a.outcome(t)
	fmt.Fprint(c, "GET /users/2 HTTP/1.1\r\nHost: x\r\n\r\n")
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	var one [1]byte
	if n, err := c.Read(one[:]); n != 0 || err == nil {
		t.Fatalf("the connection carried on after a panic in End: %d %v", n, err)
	}
	if !strings.Contains(lb.String(), "panic in an Observer's End") {
		t.Fatalf("the panic was not logged: %s", lb)
	}
}

func TestAClientThatLeavesMidHandlerIsObservedAsAbandonedWithNothingWritten(t *testing.T) {
	var mu sync.Mutex
	var log []string
	rec := newRecorder("r", &mu, &log)
	started := make(chan struct{})
	srv, _, _ := observed(t, rec, func(app *bites.App) {
		app.Public().Get("/slow", func(ctx context.Context, _ Empty) (Empty, error) {
			close(started)
			<-ctx.Done()
			return Empty{}, ctx.Err()
		})
	})
	c := srv.Conn("203.0.113.9:1")
	fmt.Fprint(c, "GET /slow HTTP/1.1\r\nHost: x\r\n\r\n")
	<-started
	c.Close()
	if o := rec.outcome(t); !o.Abandoned || o.Written != 0 || o.Status != 0 || o.Route != "/slow" {
		t.Fatalf("%+v", o)
	}
}

func TestTimeoutIsObservedWithThe503ItAnswered(t *testing.T) {
	var mu sync.Mutex
	var log []string
	rec := newRecorder("r", &mu, &log)
	var clk *bitetest.Clock
	srv, clk, _ := observed(t, rec, func(app *bites.App) {
		app.Public().Get("/slow", func(ctx context.Context, _ Empty) (Empty, error) {
			clk.Advance(2 * time.Second)
			<-ctx.Done()
			return Empty{}, ctx.Err()
		}, bites.Timeout(time.Second))
	})
	r := srv.Do(req("GET", "/slow"))
	if o := rec.outcome(t); r.Status != 503 || o.Status != 503 || o.Written != int64(len(r.Body)) {
		t.Fatalf("answer %d, outcome %+v", r.Status, o)
	}
}

func TestAWebSocketUpgradeIsObservedAtThe101(t *testing.T) {
	var mu sync.Mutex
	var log []string
	rec := newRecorder("r", &mu, &log)
	e := newRoom()
	srv, _, _ := observed(t, rec, func(app *bites.App) { app.Public().WebSocket("/rooms/{id}", e.join) })
	w := memWS(t, srv, "/rooms/1")
	o := rec.outcome(t)
	if o.Status != 101 || !o.Upgraded || o.Route != "/rooms/{id}" {
		t.Fatalf("%+v", o)
	}
	w.text(`{"text":"hi"}`)
	w.expectText(`{"text":"hi"}`)
	rec.none(t) // a socket's messages are not requests
}

func TestAHeadTheEngineRefusesBeforeParsingIsNotObserved(t *testing.T) {
	var mu sync.Mutex
	var log []string
	rec := newRecorder("r", &mu, &log)
	srv, _, _ := observed(t, rec, func(app *bites.App) { app.Public().Get("/users/{id}", getUser) })
	c := srv.Conn("203.0.113.9:1")
	defer c.Close()
	fmt.Fprint(c, "NOT HTTP AT ALL\r\n\r\n")
	if r := srv.ReadResponse(c, false); r.Status != 400 {
		t.Fatalf("status %d", r.Status)
	}
	rec.none(t)
}

func TestTheRequestAnObserverKeptAnswersZeroValuesOnceEndHasReturned(t *testing.T) {
	var mu sync.Mutex
	var log []string
	rec := newRecorder("r", &mu, &log)
	srv, _, _ := observed(t, rec, func(app *bites.App) {
		app.Use(middleware.RequestID())
		app.Public().Get("/users/{id}", getUser)
	})
	srv.Do(bitetestWith("/users/1", "X-Request-ID", "req-1"))
	rec.outcome(t)
	kept := <-rec.reqs
	waitFor(t, "the run to be released", func() bool { return kept.RequestID() == "" })
	if kept.Method() != "GET" || kept.Path() != "/users/1" {
		t.Fatalf("the request's own copies are gone: %q %q", kept.Method(), kept.Path())
	}
}

func TestAnObserverReadsTheRequestIDAMiddlewareSetAtEnd(t *testing.T) {
	var got = make(chan string, 1)
	obs := endFunc(func(_ context.Context, req bites.Request, _ bites.Outcome) { got <- req.RequestID() })
	srv, _, _ := observed(t, obs, func(app *bites.App) {
		app.Use(middleware.RequestID())
		app.Public().Get("/users/{id}", getUser)
	})
	srv.Do(bitetestWith("/users/1", "X-Request-ID", "req-7"))
	select {
	case id := <-got:
		if id != "req-7" {
			t.Fatalf("End read %q", id)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("End was not called")
	}
}

// endFunc is an Observer whose Start adds nothing.
type endFunc func(context.Context, bites.Request, bites.Outcome)

func (endFunc) Start(ctx context.Context, _ bites.Request) context.Context { return ctx }
func (f endFunc) End(ctx context.Context, req bites.Request, out bites.Outcome) {
	f(ctx, req, out)
}

// ---- the error and the panic a tracker needs (ADR 0051) ----

type ledgerError struct{ Account string }

func (e *ledgerError) Error() string { return "ledger " + e.Account + " is closed" }

type notFoundError struct{}

func (notFoundError) Error() string                 { return "no such invoice" }
func (notFoundError) HTTPError() *bites.StatusError { return bites.NotFound("no such invoice") }

func TestAReturnedErrorReachesEndAsErrWithErrorsAsIntact(t *testing.T) {
	var mu sync.Mutex
	var log []string
	rec := newRecorder("r", &mu, &log)
	srv, _, _ := observed(t, rec, func(app *bites.App) {
		app.Public().Get("/x", func(context.Context, Empty) (Empty, error) {
			return Empty{}, fmt.Errorf("closing: %w", &ledgerError{Account: "42"})
		})
	})
	r := srv.Do(req("GET", "/x"))
	o := rec.outcome(t)
	var le *ledgerError
	if r.Status != 500 || o.Status != 500 || !errors.As(o.Err, &le) || le.Account != "42" || o.Panicked || o.Panic != nil || o.Stack != nil {
		t.Fatalf("answer %d, outcome %+v", r.Status, o)
	}
}

func TestAHasStatus4xxErrorReachesEndAsErr(t *testing.T) {
	var mu sync.Mutex
	var log []string
	rec := newRecorder("r", &mu, &log)
	srv, _, _ := observed(t, rec, func(app *bites.App) {
		app.Public().Get("/x", func(context.Context, Empty) (Empty, error) { return Empty{}, notFoundError{} })
	})
	r := srv.Do(req("GET", "/x"))
	o := rec.outcome(t)
	if r.Status != 404 || o.Status != 404 || !errors.As(o.Err, new(notFoundError)) {
		t.Fatalf("answer %d, outcome %+v", r.Status, o)
	}
}

func TestAMiddlewaresErrorReachesEndAsErr(t *testing.T) {
	var mu sync.Mutex
	var log []string
	rec := newRecorder("r", &mu, &log)
	srv, _, _ := observed(t, rec, func(app *bites.App) {
		app.Use(bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
			return bites.Response{}, &ledgerError{Account: "m"}
		}))
		app.Public().Get("/x", func(context.Context, Empty) (Empty, error) { return Empty{}, nil })
	})
	srv.Do(req("GET", "/x"))
	o := rec.outcome(t)
	if !errors.As(o.Err, new(*ledgerError)) {
		t.Fatalf("outcome %+v", o)
	}
}

func TestADecodingErrorThe400IsNotAnErr(t *testing.T) {
	var mu sync.Mutex
	var log []string
	rec := newRecorder("r", &mu, &log)
	srv, _, _ := observed(t, rec, func(app *bites.App) {
		app.Public().Get("/n/{id}", func(context.Context, struct {
			ID int64 `path:"id"`
		}) (Empty, error) {
			return Empty{}, nil
		})
	})
	r := srv.Do(req("GET", "/n/abc"))
	o := rec.outcome(t)
	if r.Status != 400 || o.Err != nil {
		t.Fatalf("answer %d, outcome %+v", r.Status, o)
	}
}

func TestAMiddlewareThatReplacesAnErrorsAnswerWithASuccessLeavesErrNil(t *testing.T) {
	var mu sync.Mutex
	var log []string
	rec := newRecorder("r", &mu, &log)
	srv, _, _ := observed(t, rec, func(app *bites.App) {
		app.Use(bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
			res := next.Call(ctx)
			if res.Status() >= 400 {
				res.SetBody("text/plain", "fallback")
				res.SetStatus(200)
			}
			return res, nil
		}))
		app.Public().Get("/x", func(context.Context, Empty) (Empty, error) { return Empty{}, &ledgerError{Account: "s"} })
	})
	r := srv.WithoutContractCheck().Do(req("GET", "/x"))
	o := rec.outcome(t)
	if r.Status != 200 || o.Status != 200 || o.Err != nil {
		t.Fatalf("answer %d, outcome %+v", r.Status, o)
	}
}

func TestASuccessfulRequestLeavesErrPanicAndStackZero(t *testing.T) {
	var mu sync.Mutex
	var log []string
	rec := newRecorder("r", &mu, &log)
	srv, _, _ := observed(t, rec, func(app *bites.App) {
		app.Public().Get("/ok", func(context.Context, Empty) (Empty, error) { return Empty{}, nil })
	})
	srv.Do(req("GET", "/ok"))
	o := rec.outcome(t)
	if o.Err != nil || o.Panic != nil || o.Stack != nil || o.Panicked {
		t.Fatalf("outcome %+v", o)
	}
}

func panickingHandler(context.Context, Empty) (Empty, error) { panic("boom") }

func TestAPanicInAHandlerGivesPanicAndAStackNamingTheFunction(t *testing.T) {
	var mu sync.Mutex
	var log []string
	rec := newRecorder("r", &mu, &log)
	srv, _, _ := observed(t, rec, func(app *bites.App) { app.Public().Get("/boom", panickingHandler) })
	srv.Do(req("GET", "/boom"))
	o := rec.outcome(t)
	if !o.Panicked || o.Panic != "boom" || o.Err != nil || !strings.Contains(string(o.Stack), "panickingHandler") {
		t.Fatalf("outcome %+v\n%s", o, o.Stack)
	}
}

func panickingMiddleware(context.Context, bites.Request, bites.Next) (bites.Response, error) {
	panic(&ledgerError{Account: "mw"})
}

func TestAPanicInAMiddlewareGivesPanicAndAStackNamingTheFunction(t *testing.T) {
	var mu sync.Mutex
	var log []string
	rec := newRecorder("r", &mu, &log)
	srv, _, _ := observed(t, rec, func(app *bites.App) {
		app.Use(bites.MiddlewareFunc(panickingMiddleware))
		app.Public().Get("/x", func(context.Context, Empty) (Empty, error) { return Empty{}, nil })
	})
	srv.Do(req("GET", "/x"))
	o := rec.outcome(t)
	if le, ok := o.Panic.(*ledgerError); !o.Panicked || !ok || le.Account != "mw" || !strings.Contains(string(o.Stack), "panickingMiddleware") {
		t.Fatalf("outcome %+v\n%s", o, o.Stack)
	}
}

func panickingStream(_ context.Context, w *bites.StreamWriter) error {
	w.Write([]byte("partial"))
	w.Flush()
	panic("stream boom")
}

func TestAPanicInAStreamFunctionGivesPanicAndAStackNamingTheFunction(t *testing.T) {
	var mu sync.Mutex
	var log []string
	rec := newRecorder("r", &mu, &log)
	srv, _, _ := observed(t, rec, func(app *bites.App) {
		app.Public().Get("/s", func(context.Context, Empty) (bites.Stream, error) {
			return bites.Stream{ContentType: "application/octet-stream", Write: panickingStream}, nil
		})
	})
	cutGet(t, srv, "/s")
	o := rec.outcome(t)
	if !o.Panicked || !o.Streamed || o.Panic != "stream boom" || !strings.Contains(string(o.Stack), "panickingStream") {
		t.Fatalf("outcome %+v\n%s", o, o.Stack)
	}
}

func TestAPanicNilArrivesAsARuntimePanicNilError(t *testing.T) {
	var mu sync.Mutex
	var log []string
	rec := newRecorder("r", &mu, &log)
	srv, _, _ := observed(t, rec, func(app *bites.App) {
		app.Public().Get("/x", func(context.Context, Empty) (Empty, error) { panic(nil) })
	})
	srv.Do(req("GET", "/x"))
	o := rec.outcome(t)
	if _, ok := o.Panic.(*runtime.PanicNilError); !ok || !o.Panicked {
		t.Fatalf("outcome %+v", o)
	}
}

func TestAStreamFunctionsErrorAfterTheFirstByteReachesEndAsErr(t *testing.T) {
	var mu sync.Mutex
	var log []string
	rec := newRecorder("r", &mu, &log)
	srv, _, _ := observed(t, rec, func(app *bites.App) {
		app.Public().Get("/s", func(context.Context, Empty) (bites.Stream, error) {
			return bites.Stream{ContentType: "application/octet-stream", Write: func(_ context.Context, w *bites.StreamWriter) error {
				w.Write([]byte("partial"))
				w.Flush()
				return &ledgerError{Account: "cut"}
			}}, nil
		})
	})
	cutGet(t, srv, "/s")
	o := rec.outcome(t)
	if !o.Streamed || !errors.As(o.Err, new(*ledgerError)) || o.Panicked {
		t.Fatalf("outcome %+v", o)
	}
}

// cutGet sends a GET whose stream is cut, and so has no complete response to read.
func cutGet(t *testing.T, srv *bitetest.Client, target string) {
	t.Helper()
	c := srv.Conn("203.0.113.9:4000")
	t.Cleanup(func() { c.Close() })
	if _, err := c.Write([]byte("GET " + target + " HTTP/1.1\r\nHost: test\r\n\r\n")); err != nil {
		t.Fatal(err)
	}
}

type nilCtxObserver struct {
	got chan bites.Outcome
}

func (nilCtxObserver) Start(context.Context, bites.Request) context.Context { return nil }
func (o *nilCtxObserver) End(_ context.Context, _ bites.Request, out bites.Outcome) {
	o.got <- out
}

func TestATypedNilObserverIsRefusedAtNew(t *testing.T) {
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("expected typed-nil observer to panic at New")
		}
		if !strings.Contains(fmt.Sprint(r), "Observers[0] is nil") {
			t.Fatalf("unexpected panic: %v", r)
		}
	}()
	var typedNil *nilCtxObserver
	_ = bites.New(bites.Options{Observers: []bites.Observer{typedNil}})
}

func TestAnObserverWhoseStartReturnsNilContextStillServesWithoutPanicking(t *testing.T) {
	obs := &nilCtxObserver{got: make(chan bites.Outcome, 1)}
	app := bites.New(bites.Options{Logger: slog.New(slog.DiscardHandler), Observers: []bites.Observer{obs}})
	app.Public().Get("/ok", func(ctx context.Context, _ Empty) (Empty, error) {
		if ctx == nil {
			t.Error("handler received nil ctx")
		}
		return Empty{}, nil
	})
	srv := bitetest.New(t, app)
	if r := srv.Do(req("GET", "/ok")); r.Status != 200 {
		t.Fatalf("status %d", r.Status)
	}
	if out := <-obs.got; out.Status != 200 || out.Panicked {
		t.Fatalf("outcome %+v", out)
	}
}

func TestLoggerLinesCarryTheRequestIDAndMethodOfTheAccessRecordAndTheRoute(t *testing.T) {
	srv, lb := startJSON(t, bitetest.NewClock(), func(app *bites.App) {
		app.Use(middleware.RequestID())
		app.Public().Get("/users/{id}", func(ctx context.Context, in GetUser) (User, error) {
			bites.Logger(ctx).Info("looked up")
			return User{}, nil
		})
	})
	srv.Do(bitetestWith("/users/9", "X-Request-ID", "log-1"))
	access := waitRecords(t, srv, lb, 1)[0]
	var line map[string]any
	for _, m := range jsonLines(t, lb) {
		if m["msg"] == "looked up" {
			line = m
		}
	}
	if line == nil {
		t.Fatalf("no handler line in\n%s", lb)
	}
	for _, k := range []string{"request_id", "method"} {
		if line[k] == nil || line[k] != access[k] {
			t.Errorf("%s: handler line %v, access record %v", k, line[k], access[k])
		}
	}
	if line["route"] != "/users/{id}" || access["request_id"] != "log-1" {
		t.Errorf("handler line %v, access record %v", line, access)
	}
}

func TestLoggerLeavesOutTheRequestIDWhenThereIsNone(t *testing.T) {
	srv, lb := startJSON(t, bitetest.NewClock(), func(app *bites.App) {
		app.Public().Get("/users/{id}", func(ctx context.Context, in GetUser) (User, error) {
			bites.Logger(ctx).Info("looked up")
			return User{}, nil
		})
	})
	srv.Do(req("GET", "/users/1"))
	waitRecords(t, srv, lb, 1)
	for _, m := range jsonLines(t, lb) {
		if m["msg"] == "looked up" && (m["request_id"] != nil || m["method"] != "GET" || m["route"] != "/users/{id}") {
			t.Errorf("%v", m)
		}
	}
}

func TestLoggerOnAContextThatIsNotARequestsIsTheDefaultLogger(t *testing.T) {
	if bites.Logger(context.Background()) != slog.Default() {
		t.Fatal("not slog.Default()")
	}
}

func TestLoggerOfAContextKeptPastTheRequestStillNamesItsOwnRequest(t *testing.T) {
	var mu sync.Mutex
	kept := map[string]context.Context{}
	srv, lb := startJSON(t, bitetest.NewClock(), func(app *bites.App) {
		app.Use(middleware.RequestID())
		app.Public().Get("/users/{id}", func(ctx context.Context, in GetUser) (User, error) {
			mu.Lock()
			kept[middleware.RequestIDFrom(ctx)] = ctx
			mu.Unlock()
			return User{}, nil
		})
	})
	srv.Do(bitetestWith("/users/1", "X-Request-ID", "first"))
	srv.Do(bitetestWith("/users/2", "X-Request-ID", "second"))
	waitRecords(t, srv, lb, 2)
	mu.Lock()
	ctx := kept["first"]
	mu.Unlock()
	bites.Logger(ctx).Info("later")
	for _, m := range jsonLines(t, lb) {
		if m["msg"] == "later" && (m["request_id"] != "first" || m["route"] != "/users/{id}") {
			t.Errorf("%v", m)
		}
	}
}

// jsonLines are all the records a JSON handler wrote into lb.
func jsonLines(t *testing.T, lb *logBuf) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(lb.String()), "\n") {
		if line == "" {
			continue
		}
		m := map[string]any{}
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("not a JSON record: %q", line)
		}
		out = append(out, m)
	}
	return out
}

func TestLoggerNamesANonStandardMethodOnARouteWithNoMiddleware(t *testing.T) {
	srv, lb := startJSON(t, bitetest.NewClock(), func(app *bites.App) {
		app.Public().Handle("PROPFIND", "/dav/{id}", func(ctx context.Context, in GetUser) (User, error) {
			bites.Logger(ctx).Info("looked up")
			return User{}, nil
		})
	}, func(o *bites.Options) { o.Observers = nil })
	r := srv.Do(bitetest.Request{Method: "PROPFIND", Target: "/dav/1"})
	if r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	found := false
	for _, m := range jsonLines(t, lb) {
		if m["msg"] == "looked up" {
			found = true
			if m["method"] != "PROPFIND" || m["route"] != "/dav/{id}" {
				t.Errorf("%v", m)
			}
		}
	}
	if !found {
		t.Fatalf("no handler line in\n%s", lb)
	}
}

// accessRecords are the "request" records a JSON handler wrote into lb, in order.
func accessRecords(t *testing.T, lb *logBuf) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(lb.String()), "\n") {
		if line == "" {
			continue
		}
		m := map[string]any{}
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("not a JSON record: %q", line)
		}
		if m["msg"] == "request" {
			out = append(out, m)
		}
	}
	return out
}

// waitRecords waits until the Observers' End of every request srv has received has run, and
// returns the n "request" records lb then holds. The record is written at End, after the last
// byte, so a client can read its answer before the record exists (ADR 0051); WaitEnded waits for
// it without sleeping (ADR 0027).
func waitRecords(t *testing.T, srv *bitetest.Client, lb *logBuf, n int) []map[string]any {
	t.Helper()
	srv.WaitEnded()
	recs := accessRecords(t, lb)
	if len(recs) != n {
		t.Fatalf("%d records, want %d:\n%s", len(recs), n, lb)
	}
	return recs
}

// startJSON starts the app with a JSON logger into the returned buffer as the app's logger, and
// AccessLog() as its Observer.
func startJSON(t *testing.T, clk *bitetest.Clock, register func(*bites.App), mods ...func(*bites.Options)) (*bitetest.Client, *logBuf) {
	t.Helper()
	lb := &logBuf{}
	o := bites.Options{Clock: clk, Logger: slog.New(slog.NewJSONHandler(lb, nil))}
	if len(mods) == 0 {
		o.Observers = []bites.Observer{observe.AccessLog()}
	}
	for _, m := range mods {
		m(&o)
	}
	app := bites.New(o)

	register(app)
	return bitetest.New(t, app), lb
}

// bitetestWith is a GET to target with the headers given as name, value pairs.
func bitetestWith(target string, h ...string) bitetest.Request {
	r := bitetest.Request{Method: "GET", Target: target, Header: map[string][]string{}}
	for i := 0; i+1 < len(h); i += 2 {
		r.Header[h[i]] = append(r.Header[h[i]], h[i+1])
	}
	return r
}
