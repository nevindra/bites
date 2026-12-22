package limit_test

import (
	"context"
	"errors"
	"math"
	"strconv"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/limit"
)

// The rows of the boundary table (issue #215) for the numbers of RateOptions and
// ConcurrencyOptions: each holds at the number and one past it, and New refuses what it says it
// does not take. RateOptions.MaxKeys is in boundary_internal_test.go.

// panics reports whether f refused its options.
func panics(f func()) (refused bool) {
	defer func() { refused = recover() != nil }()
	f()
	return false
}

// RateOptions.Limit: "how many requests a key may make in a Period, on average", and Burst, "how
// many requests a key may make at once, the size of its bucket; Limit when zero".
func TestRateOptionsBurstHoldsAtItAndOnePastIt(t *testing.T) {
	for _, m := range []struct {
		name         string
		limit, burst int
		stated       int
	}{
		{"Limit 1, the default Burst", 1, 0, 1},
		{"Limit 100, the default Burst", 100, 0, 100},
		{"Burst 1 under Limit 100", 100, 1, 1},
		{"Burst 100 over Limit 1", 1, 100, 100},
		{"Limit 100000, the default Burst", 100_000, 0, 100_000},
	} {
		t.Run(m.name, func(t *testing.T) {
			l := limit.NewRate(limit.RateOptions{Name: "row", Limit: m.limit, Burst: m.burst, Period: 24 * time.Hour})
			for i := range m.stated {
				if err := l.Allow(context.Background(), "k"); err != nil {
					t.Fatalf("request %d of a Burst of %d was refused: %v", i+1, m.stated, err)
				}
			}
			var status *bites.StatusError
			if err := l.Allow(context.Background(), "k"); !errors.As(err, &status) || status.Status != 429 {
				t.Fatalf("request %d, one past a Burst of %d, answered %v, want a 429", m.stated+1, m.stated, err)
			}
		})
	}
}

// NewRate: a Period in "whole seconds", at most one request a nanosecond, and a bucket that takes
// no more than ten years to refill, however large Limit, Burst and Period are.
func TestRateOptionsNumbersAreRefusedPastWhatNewRateTakes(t *testing.T) {
	const year = 365 * 24 * time.Hour
	const tenYears = int(10 * year / time.Second)
	for _, m := range []struct {
		name    string
		o       limit.RateOptions
		refused bool
	}{
		{"Limit 0", limit.RateOptions{Limit: 0, Period: time.Second}, true},
		{"Period of a second", limit.RateOptions{Limit: 1, Period: time.Second}, false},
		{"Period of 999ms", limit.RateOptions{Limit: 1, Period: 999 * time.Millisecond}, true},
		{"Period of a second and a nanosecond", limit.RateOptions{Limit: 1, Period: time.Second + 1}, true},
		{"one request a nanosecond", limit.RateOptions{Limit: 1_000_000_000, Period: time.Second}, false},
		{"more than one a nanosecond", limit.RateOptions{Limit: 1_000_000_001, Period: time.Second}, true},
		{"Limit MaxInt64", limit.RateOptions{Limit: math.MaxInt, Period: time.Second}, true},
		{"a bucket of ten years", limit.RateOptions{Limit: 1, Period: time.Second, Burst: tenYears}, false},
		{"a bucket of ten years and a second", limit.RateOptions{Limit: 1, Period: time.Second, Burst: tenYears + 1}, true},
		{"Burst MaxInt64", limit.RateOptions{Limit: 1, Period: time.Second, Burst: math.MaxInt}, true},
		{"Period of ten years", limit.RateOptions{Limit: 1, Period: 10 * year}, false},
		{"Period of ten years and a second", limit.RateOptions{Limit: 1, Period: 10*year + time.Second}, true},
		{"Period of MaxInt64 whole seconds", limit.RateOptions{Limit: 1, Period: math.MaxInt64 / time.Second * time.Second}, true},
		{"MaxKeys -1", limit.RateOptions{Limit: 1, Period: time.Second, MaxKeys: -1}, true},
	} {
		t.Run(m.name, func(t *testing.T) {
			m.o.Name = "row"
			if got := panics(func() { limit.NewRate(m.o) }); got != m.refused {
				t.Fatalf("Limit %d, Period %v, Burst %d: refused %v, want %v", m.o.Limit, m.o.Period, m.o.Burst, got, m.refused)
			}
		})
	}
}

// ConcurrencyOptions.Limit and Backlog: "the limiter counts requests in 32 bits, so give each at
// most" 1<<30.
func TestConcurrencyOptionsNumbersAreRefusedPastWhatNewConcurrencyTakes(t *testing.T) {
	const most = 1 << 30
	for _, m := range []struct {
		name    string
		o       limit.ConcurrencyOptions
		refused bool
	}{
		{"Limit 0", limit.ConcurrencyOptions{}, true},
		{"Limit at most", limit.ConcurrencyOptions{Limit: most}, false},
		{"Limit past it", limit.ConcurrencyOptions{Limit: most + 1}, true},
		{"Limit MaxInt64", limit.ConcurrencyOptions{Limit: math.MaxInt}, true},
		{"Backlog at most", limit.ConcurrencyOptions{Limit: 1, Backlog: most}, false},
		{"Backlog past it", limit.ConcurrencyOptions{Limit: 1, Backlog: most + 1}, true},
		{"Backlog -1", limit.ConcurrencyOptions{Limit: 1, Backlog: -1}, true},
		{"MaxWait MaxInt64", limit.ConcurrencyOptions{Limit: 1, MaxWait: math.MaxInt64}, false},
		{"MaxWait -1", limit.ConcurrencyOptions{Limit: 1, MaxWait: -1}, true},
	} {
		t.Run(m.name, func(t *testing.T) {
			m.o.Name = "row"
			if got := panics(func() { limit.NewConcurrency(m.o) }); got != m.refused {
				t.Fatalf("Limit %d, Backlog %d, MaxWait %v: refused %v, want %v", m.o.Limit, m.o.Backlog, m.o.MaxWait, got, m.refused)
			}
		})
	}
}

// heldRoute serves GET /hold behind a limiter of o: each run waits until release is closed. get
// sends a request and returns the channel its status arrives on.
func heldRoute(t *testing.T, o limit.ConcurrencyOptions) (l *limit.Concurrency, clk *bitetest.Clock, get func() <-chan *bitetest.Response, release func()) {
	t.Helper()
	o.Name = "row"
	l = limit.NewConcurrency(o)
	clk = bitetest.NewClock()
	app := bites.New(bites.Options{Clock: clk})
	done := make(chan struct{})
	app.Public().Get("/hold", func(context.Context, Empty) (Empty, error) {
		<-done
		return Empty{}, nil
	}, bites.Use(l), bites.Timeout(forever))
	c := bitetest.New(t, app)
	released := false
	release = func() {
		if !released {
			released = true
			close(done)
		}
	}
	t.Cleanup(release)
	get = func() <-chan *bitetest.Response {
		got := make(chan *bitetest.Response, 1)
		go func() { got <- c.Do(req("GET", "/hold")) }()
		return got
	}
	return l, clk, get, release
}

const forever = 10_000 * time.Hour

// held waits until l runs running requests and holds waiting more.
func held(t *testing.T, l *limit.Concurrency, running, waiting int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for s := l.Stats(); s.Running != running || s.Waiting != waiting; s = l.Stats() {
		if time.Now().After(deadline) {
			t.Fatalf("the limiter runs %d and holds %d waiting, want %d and %d", s.Running, s.Waiting, running, waiting)
		}
		time.Sleep(100 * time.Microsecond)
	}
}

// ConcurrencyOptions.Limit, "the most requests that run at once behind the limiter", and Backlog,
// "how many requests may wait ... Zero is Limit".
func TestConcurrencyOptionsLimitAndBacklogHoldAtThemAndOnePastThem(t *testing.T) {
	for _, m := range []struct {
		name             string
		o                limit.ConcurrencyOptions
		running, waiting int
	}{
		{"Limit 1, NoBacklog", limit.ConcurrencyOptions{Limit: 1, NoBacklog: true}, 1, 0},
		{"Limit 3, NoBacklog", limit.ConcurrencyOptions{Limit: 3, NoBacklog: true}, 3, 0},
		{"Limit 2, the default Backlog", limit.ConcurrencyOptions{Limit: 2, MaxWait: forever}, 2, 2},
		{"Backlog 1", limit.ConcurrencyOptions{Limit: 1, Backlog: 1, MaxWait: forever}, 1, 1},
		{"Backlog 3", limit.ConcurrencyOptions{Limit: 1, Backlog: 3, MaxWait: forever}, 1, 3},
	} {
		t.Run(m.name, func(t *testing.T) {
			l, _, get, release := heldRoute(t, m.o)
			var admitted []<-chan *bitetest.Response
			for i := range m.running + m.waiting {
				admitted = append(admitted, get())
				held(t, l, min(i+1, m.running), max(0, i+1-m.running))
			}
			if r := <-get(); r.Status != 503 {
				t.Fatalf("request %d, one past Limit %d and Backlog %d, answered %d, want 503", m.running+m.waiting+1, m.running, m.waiting, r.Status)
			}
			release()
			for i, got := range admitted {
				if r := <-got; r.Status != 200 {
					t.Fatalf("request %d of %d within Limit and Backlog answered %d, want 200", i+1, len(admitted), r.Status)
				}
			}
		})
	}
}

// ConcurrencyOptions.MaxWait: "how long a request may wait for a slot before it is refused. Zero
// is one second. It is also what Retry-After says, rounded up to whole seconds."
func TestConcurrencyOptionsMaxWaitHoldsAtItAndOnePastIt(t *testing.T) {
	for _, m := range []struct {
		set, stated time.Duration
	}{{0, time.Second}, {time.Millisecond, time.Millisecond}, {90 * time.Second, 90 * time.Second}, {math.MaxInt64, math.MaxInt64}} {
		t.Run("MaxWait "+m.stated.String(), func(t *testing.T) {
			l, clk, get, release := heldRoute(t, limit.ConcurrencyOptions{Limit: 1, MaxWait: m.set})
			first := get()
			held(t, l, 1, 0)
			second := get()
			held(t, l, 1, 1)
			before := min(m.stated-time.Microsecond, 1000*time.Hour)
			clk.Advance(before)
			time.Sleep(5 * time.Millisecond)
			held(t, l, 1, 1)
			if m.stated < 1000*time.Hour {
				clk.Advance(time.Microsecond)
				r := <-second
				want := strconv.FormatInt(int64((m.stated+time.Second-1)/time.Second), 10)
				if r.Status != 503 || r.Get("retry-after") != want {
					t.Fatalf("after MaxWait %v the request answered %d with Retry-After %q, want 503 with %q", m.stated, r.Status, r.Get("retry-after"), want)
				}
				held(t, l, 1, 0)
				release()
			} else {
				// Still waiting: it gets the slot the first leaves, and its answer is taken before
				// the test ends and closes the server under it.
				release()
				if r := <-second; r.Status != 200 {
					t.Fatalf("within a MaxWait of %v the request answered %d, want 200", m.stated, r.Status)
				}
			}
			<-first
		})
	}
}
