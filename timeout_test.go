package bites_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/middleware"
)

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
			return dl.Sub(clk.Now()).Milliseconds(), nil
		})
		app.Public().Get("/route", func(ctx context.Context, _ Empty) (int64, error) {
			dl, ok := ctx.Deadline()
			if !ok {
				return -1, nil
			}
			return dl.Sub(clk.Now()).Milliseconds(), nil
		}, bites.Timeout(2*time.Second))
	}, func(o *bites.Options) { o.Clock = clk; o.Limits.HandlerTimeout = 5 * time.Second })

	r1 := srv.Do(req("GET", "/default")).Expect(200)
	if ms := r1.JSON[int64](); ms < 4999 || ms > 5001 {
		t.Fatalf("default HandlerTimeout ctx.Deadline = %dms, want ~5000ms", ms)
	}
	r2 := srv.Do(req("GET", "/route")).Expect(200)
	if ms := r2.JSON[int64](); ms < 1999 || ms > 2001 {
		t.Fatalf("route Timeout ctx.Deadline = %dms, want ~2000ms", ms)
	}
}
