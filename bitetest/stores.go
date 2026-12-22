package bitetest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/internal/clock"
	"github.com/nevindra/bites/limit"
	"github.com/nevindra/bites/realtime"
	"github.com/nevindra/bites/session"
)

// This file holds the conformance suites of the interfaces a module or an application implements:
// limit.Store, session.SessionStore and realtime.Broker. Each suite
// is a function that takes a *testing.T and a factory, and runs one subtest for each promise the
// doc comment of its interface makes. A store written outside the core calls the suite from its own
// test, so a promise it breaks fails with the sentence of the promise:
//
//	func TestMyStoreKeepsTheContract(t *testing.T) {
//		bitetest.TestRateLimitStore(t, func(t *testing.T) limit.Store { return newStore(t) })
//	}

// TestRateLimitStore checks a limit.Store against the contract of its doc comment, one subtest a
// promise: a bucket of Burst requests that earns one back every Interval, a refused request that
// spends nothing, Remaining, RetryAfter and Reset as the interface defines them, keys that never
// share a bucket however long they are, the Burst and Interval of each call once a bucket has
// filled again, a Reset that gives its key a full bucket and no other, limiters (Take.Limiter) that never share a bucket for one key, a Cost that
// spends that many requests (0 being 1) and one that is negative or above Burst refused with an
// error, and Take atomic for a key under concurrent callers. newStore is called once for each
// subtest and must return a store with no state of any earlier one (a new table, a new key
// prefix), so the subtests cannot hear each other; it may call t.Cleanup. Time is bites.Now(ctx):
// the suite gives every Take the context of an app on a clock it sets, a fixed base moved by the
// test, and never sleeps, so a store that reads time.Now() or the database's clock fails. A
// duration is compared to within a millisecond, which a store that keeps milliseconds meets. A nil
// newStore fails the test.
func TestRateLimitStore(t *testing.T, newStore func(t *testing.T) limit.Store) {
	t.Helper()
	if newStore == nil {
		t.Fatal("bitetest.TestRateLimitStore: newStore is nil: give a function that returns a new limit.Store for each subtest")
	}
	const sec = time.Second
	base := time.Unix(1_700_000_000, 0)
	clk := &setClock{}
	ctx := clockContextOn(t, clk)
	takeAs := func(t *testing.T, s limit.Store, limiter, key string, now time.Time, burst int, interval time.Duration, cost int) limit.Decision {
		t.Helper()
		clk.set(now)
		d, err := s.Take(ctx, limit.Take{Limiter: limiter, Key: key, Burst: burst, Interval: interval, Cost: cost})
		if err != nil {
			t.Fatalf("Take(%q, %q) returned the error %v", limiter, key, err)
		}
		return d
	}
	take := func(t *testing.T, s limit.Store, key string, now time.Time, burst int, interval time.Duration) limit.Decision {
		t.Helper()
		return takeAs(t, s, "suite", key, now, burst, interval, 1)
	}
	near := func(a, b time.Duration) bool { d := a - b; return d > -time.Millisecond && d < time.Millisecond }
	run := func(name string, f func(t *testing.T, s limit.Store)) {
		t.Run(name, func(t *testing.T) { f(t, newStore(t)) })
	}
	exhaust := func(t *testing.T, s limit.Store, key string, now time.Time, burst int, interval time.Duration) {
		t.Helper()
		for i := range burst {
			if d := take(t, s, key, now, burst, interval); !d.Allowed {
				t.Fatalf("request %d of a burst of %d was refused: %+v", i+1, burst, d)
			}
		}
	}

	run("a new key may make burst requests at once and Remaining counts down to zero", func(t *testing.T, s limit.Store) {
		for i := range 3 {
			d := take(t, s, "k", base, 3, sec)
			if !d.Allowed || d.Remaining != 2-i || d.RetryAfter != 0 || !near(d.Reset, time.Duration(i+1)*sec) {
				t.Fatalf("request %d: %+v, want Allowed, Remaining %d, RetryAfter 0, Reset %v", i+1, d, 2-i, time.Duration(i+1)*sec)
			}
		}
	})
	run("a request over the burst is refused with Remaining 0, RetryAfter of one interval and Reset of the whole bucket", func(t *testing.T, s limit.Store) {
		exhaust(t, s, "k", base, 3, sec)
		d := take(t, s, "k", base, 3, sec)
		if d.Allowed || d.Remaining != 0 || !near(d.RetryAfter, sec) || !near(d.Reset, 3*sec) {
			t.Fatalf("the fourth request: %+v, want refused, Remaining 0, RetryAfter 1s, Reset 3s", d)
		}
	})
	run("a burst of one allows one request and refuses the next for a whole interval", func(t *testing.T, s limit.Store) {
		d := take(t, s, "k", base, 1, 10*sec)
		if !d.Allowed || d.Remaining != 0 || !near(d.Reset, 10*sec) {
			t.Fatalf("the first request: %+v", d)
		}
		d = take(t, s, "k", base, 1, 10*sec)
		if d.Allowed || !near(d.RetryAfter, 10*sec) {
			t.Fatalf("the second request: %+v, want refused with RetryAfter 10s", d)
		}
	})
	run("RetryAfter is when the next request is allowed, not before", func(t *testing.T, s limit.Store) {
		exhaust(t, s, "k", base, 2, 4*sec)
		d := take(t, s, "k", base, 2, 4*sec)
		if d.Allowed || d.RetryAfter <= 0 {
			t.Fatalf("a refused request: %+v", d)
		}
		half := base.Add(d.RetryAfter / 2)
		if d := take(t, s, "k", half, 2, 4*sec); d.Allowed {
			t.Fatalf("a request half of RetryAfter later was allowed: %+v", d)
		}
		at := base.Add(d.RetryAfter + time.Millisecond)
		if d := take(t, s, "k", at, 2, 4*sec); !d.Allowed {
			t.Fatalf("a request RetryAfter later was refused: %+v", d)
		}
		if d := take(t, s, "k", at, 2, 4*sec); d.Allowed {
			t.Fatalf("a second request at the same time was allowed: %+v", d)
		}
	})
	run("a refused request spends nothing", func(t *testing.T, s limit.Store) {
		exhaust(t, s, "k", base, 2, sec)
		for range 20 {
			if d := take(t, s, "k", base, 2, sec); d.Allowed {
				t.Fatalf("a request over the burst was allowed: %+v", d)
			}
		}
		at := base.Add(sec + time.Millisecond)
		if d := take(t, s, "k", at, 2, sec); !d.Allowed {
			t.Fatalf("one interval after the burst, the request was refused: refused requests were charged: %+v", d)
		}
		if d := take(t, s, "k", at, 2, sec); d.Allowed {
			t.Fatalf("two requests were allowed after one interval: %+v", d)
		}
	})
	run("a key earns one request back every interval", func(t *testing.T, s limit.Store) {
		exhaust(t, s, "k", base, 4, sec)
		d := take(t, s, "k", base.Add(2*sec), 4, sec)
		if !d.Allowed || d.Remaining != 1 {
			t.Fatalf("after two intervals: %+v, want Allowed with Remaining 1 (two earned, one spent)", d)
		}
		if d := take(t, s, "k", base.Add(2*sec), 4, sec); !d.Allowed || d.Remaining != 0 {
			t.Fatalf("the second request after two intervals: %+v, want Allowed with Remaining 0", d)
		}
		if d := take(t, s, "k", base.Add(2*sec), 4, sec); d.Allowed {
			t.Fatalf("a third request after two intervals was allowed: %+v", d)
		}
	})
	run("a bucket idle for longer than it takes to fill is full again and never holds more than the burst", func(t *testing.T, s limit.Store) {
		exhaust(t, s, "k", base, 3, sec)
		later := base.Add(1000 * sec)
		for i := range 3 {
			d := take(t, s, "k", later, 3, sec)
			if !d.Allowed || d.Remaining != 2-i {
				t.Fatalf("request %d after a long idle: %+v, want Allowed with Remaining %d", i+1, d, 2-i)
			}
		}
		if d := take(t, s, "k", later, 3, sec); d.Allowed {
			t.Fatalf("a fourth request after a long idle was allowed: %+v", d)
		}
	})
	run("Reset is how long until the bucket is full again", func(t *testing.T, s limit.Store) {
		d := take(t, s, "k", base, 5, 2*sec)
		if !near(d.Reset, 2*sec) {
			t.Fatalf("after one request, Reset %v, want 2s", d.Reset)
		}
		d = take(t, s, "k", base.Add(sec), 5, 2*sec)
		if !near(d.Reset, 3*sec) {
			t.Fatalf("a second request a second later, Reset %v, want 3s (4s of tokens spent, 1s earned)", d.Reset)
		}
		d = take(t, s, "k", base.Add(3600*sec), 5, 2*sec)
		if !near(d.Reset, 2*sec) {
			t.Fatalf("a request an hour later, Reset %v, want 2s", d.Reset)
		}
	})
	run("a now earlier than one already seen gives nothing back", func(t *testing.T, s limit.Store) {
		if d := take(t, s, "k", base.Add(100*sec), 1, sec); !d.Allowed {
			t.Fatalf("the first request: %+v", d)
		}
		if d := take(t, s, "k", base.Add(50*sec), 1, sec); d.Allowed {
			t.Fatalf("a request at an earlier now was allowed: %+v", d)
		}
	})
	run("keys do not share a bucket", func(t *testing.T, s limit.Store) {
		exhaust(t, s, "alice@example.com", base, 2, sec)
		if d := take(t, s, "alice@example.com", base, 2, sec); d.Allowed {
			t.Fatalf("the exhausted key allowed a request: %+v", d)
		}
		for _, k := range []string{"bob@example.com", "Alice@example.com", "alice@example.com ", "", "203.0.113.7", "2001:db8::/64", "alice@example.com\x00", "\xff\xfe", "café", strings.Repeat("k", 4096)} {
			d := take(t, s, k, base, 2, sec)
			if !d.Allowed || d.Remaining != 1 {
				t.Fatalf("a key that was never used, %q: %+v, want a full bucket", k, d)
			}
		}
	})
	run("long keys that differ only at their end do not share a bucket", func(t *testing.T, s limit.Store) {
		long := strings.Repeat("k", 4096)
		exhaust(t, s, long+"a", base, 2, sec)
		if d := take(t, s, long+"b", base, 2, sec); !d.Allowed || d.Remaining != 1 {
			t.Fatalf("a key that differs from an exhausted one only after %d bytes: %+v, want a full bucket", len(long), d)
		}
	})
	run("a bucket that filled again is held to the Burst and Interval of the call", func(t *testing.T, s limit.Store) {
		exhaust(t, s, "k", base, 2, sec)
		// The limit is raised: an application that changed its RateOptions, or one Store given two
		// sizes of one limiter in a rolling deploy.
		later := base.Add(1000 * sec)
		exhaust(t, s, "k", later, 4, 10*sec)
		if d := take(t, s, "k", later, 4, 10*sec); d.Allowed || !near(d.RetryAfter, 10*sec) {
			t.Fatalf("the fifth request of a burst of 4 earned back every 10s: %+v, want refused with RetryAfter 10s", d)
		}
		// And lowered.
		later = later.Add(1000 * sec)
		exhaust(t, s, "k", later, 1, sec)
		if d := take(t, s, "k", later, 1, sec); d.Allowed || !near(d.RetryAfter, sec) {
			t.Fatalf("the second request of a burst of 1: %+v, want refused with RetryAfter 1s", d)
		}
	})
	run("the empty key is a bucket like any other", func(t *testing.T, s limit.Store) {
		exhaust(t, s, "", base, 2, sec)
		if d := take(t, s, "", base, 2, sec); d.Allowed {
			t.Fatalf("the empty key allowed a request over its burst: %+v", d)
		}
	})
	run("a bucket of a thousand requests an hour is carried with its long durations", func(t *testing.T, s limit.Store) {
		exhaust(t, s, "k", base, 1000, time.Hour)
		d := take(t, s, "k", base, 1000, time.Hour)
		if d.Allowed || !near(d.RetryAfter, time.Hour) || !near(d.Reset, 1000*time.Hour) {
			t.Fatalf("a bucket of 1000 an hour: %+v, want refused, RetryAfter 1h, Reset 1000h", d)
		}
	})
	run("two limiters never share the bucket of one key", func(t *testing.T, s limit.Store) {
		for range 2 {
			if d := takeAs(t, s, "sign-in", "ada@example.com", base, 2, sec, 1); !d.Allowed {
				t.Fatalf("a request of the first limiter was refused: %+v", d)
			}
		}
		for _, l := range []string{"invite", "sign-i", "sign-in ", "", "Sign-in"} {
			if d := takeAs(t, s, l, "ada@example.com", base, 2, sec, 1); !d.Allowed || d.Remaining != 1 {
				t.Fatalf("limiter %q found the bucket limiter \"sign-in\" spent for the same key: %+v, want a full bucket", l, d)
			}
		}
		if d := takeAs(t, s, "sign", "in\x00ada@example.com", base, 2, sec, 1); !d.Allowed || d.Remaining != 1 {
			t.Fatalf("a limiter and a key shifted into one another share a bucket: %+v", d)
		}
	})
	run("Reset gives its key a full bucket and touches no other key or limiter", func(t *testing.T, s limit.Store) {
		exhaust(t, s, "k", base, 2, sec)
		exhaust(t, s, "other", base, 2, sec)
		if d := takeAs(t, s, "second", "k", base, 2, sec, 1); !d.Allowed {
			t.Fatalf("a first request of another limiter: %+v", d)
		}
		if err := s.Reset(ctx, "suite", "k"); err != nil {
			t.Fatalf("Reset returned the error %v", err)
		}
		if d := take(t, s, "k", base, 2, sec); !d.Allowed || d.Remaining != 1 {
			t.Fatalf("the request after Reset: %+v, want a full bucket (Allowed, Remaining 1)", d)
		}
		if d := take(t, s, "other", base, 2, sec); d.Allowed {
			t.Fatalf("Reset of one key gave another key's bucket back: %+v", d)
		}
		if d := takeAs(t, s, "second", "k", base, 2, sec, 1); d.Remaining != 0 {
			t.Fatalf("Reset of one limiter's key touched another limiter's: %+v", d)
		}
	})
	run("Reset of a key with no bucket is not an error", func(t *testing.T, s limit.Store) {
		if err := s.Reset(ctx, "suite", "never taken"); err != nil {
			t.Fatalf("Reset returned the error %v", err)
		}
	})
	run("a Cost spends that many requests and a Cost of 0 spends one", func(t *testing.T, s limit.Store) {
		if d := takeAs(t, s, "suite", "k", base, 5, sec, 3); !d.Allowed || d.Remaining != 2 || !near(d.Reset, 3*sec) {
			t.Fatalf("a Cost of 3 from a bucket of 5: %+v, want Allowed, Remaining 2, Reset 3s", d)
		}
		if d := takeAs(t, s, "suite", "k", base, 5, sec, 0); !d.Allowed || d.Remaining != 1 {
			t.Fatalf("a Cost of 0 after 3 of 5: %+v, want Allowed with Remaining 1 (0 is 1)", d)
		}
		if d := takeAs(t, s, "suite", "k", base, 5, sec, 2); d.Allowed || !near(d.RetryAfter, sec) {
			t.Fatalf("a Cost of 2 with 1 left: %+v, want refused with RetryAfter 1s", d)
		}
		if d := takeAs(t, s, "suite", "k", base, 5, sec, 1); !d.Allowed || d.Remaining != 0 {
			t.Fatalf("a Cost of 1 after the refused Cost of 2: %+v, want Allowed with Remaining 0 (the refusal spent nothing)", d)
		}
	})
	run("a Cost that is negative or above Burst is an error", func(t *testing.T, s limit.Store) {
		clk.set(base)
		for _, cost := range []int{-1, 4} {
			if d, err := s.Take(ctx, limit.Take{Limiter: "suite", Key: "k", Burst: 3, Interval: sec, Cost: cost}); err == nil {
				t.Fatalf("a Cost of %d from a bucket of 3 returned %+v and no error", cost, d)
			}
		}
		if d := take(t, s, "k", base, 3, sec); !d.Allowed || d.Remaining != 2 {
			t.Fatalf("after the refused Costs, the bucket is not full: %+v", d)
		}
	})
	// The rows of the boundary table (issue #215) for RateOptions.Burst and the interval its
	// Period and Limit make: "a request may make Burst requests at once", up to a bucket that takes
	// ten years to refill, the most NewRate accepts.
	t.Run("a store option holds on every implementation of its store", func(t *testing.T) {
		const tenYears = 10 * 365 * 24 * 60 * 60 // seconds
		for _, m := range []struct {
			name     string
			burst    int
			interval time.Duration
		}{
			{"Burst 1", 1, sec},
			{"Burst 100000", 100_000, sec},
			{"a Burst of ten years of one a second", tenYears, sec},
			{"a Burst of 1 and an Interval of ten years", 1, tenYears * sec},
		} {
			t.Run(m.name+" is allowed at once and one request more is not", func(t *testing.T) {
				s := newStore(t)
				if d := takeAs(t, s, "suite", "k", base, m.burst, m.interval, m.burst); !d.Allowed || d.Remaining != 0 {
					t.Fatalf("a Cost of the whole Burst of %d: %+v, want Allowed with Remaining 0", m.burst, d)
				}
				if d := takeAs(t, s, "suite", "k", base, m.burst, m.interval, 1); d.Allowed || !near(d.RetryAfter, m.interval) {
					t.Fatalf("one request past a Burst of %d: %+v, want refused with RetryAfter %v", m.burst, d, m.interval)
				}
			})
		}
	})
	run("two callers never both get the last request of a key", func(t *testing.T, s limit.Store) {
		const rounds, callers = 60, 8
		clk.set(base)
		for r := range rounds {
			key := fmt.Sprintf("last-%d", r)
			var allowed int
			var mu sync.Mutex
			start := make(chan struct{})
			var wg sync.WaitGroup
			for range callers {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					d, err := s.Take(ctx, limit.Take{Limiter: "suite", Key: key, Burst: 1, Interval: time.Hour})
					if err != nil {
						t.Errorf("Take returned the error %v", err)
						return
					}
					if d.Allowed {
						mu.Lock()
						allowed++
						mu.Unlock()
					}
				}()
			}
			close(start)
			wg.Wait()
			if allowed != 1 {
				t.Fatalf("round %d: %d of %d concurrent callers got the single request of a burst of 1", r, allowed, callers)
			}
		}
	})
	run("concurrent callers of one key are allowed exactly burst requests in all", func(t *testing.T, s limit.Store) {
		const burst, callers = 5, 40
		clk.set(base)
		var mu sync.Mutex
		allowed, maxRemaining := 0, -1
		start := make(chan struct{})
		var wg sync.WaitGroup
		for range callers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				d, err := s.Take(ctx, limit.Take{Limiter: "suite", Key: "k", Burst: burst, Interval: time.Hour})
				if err != nil {
					t.Errorf("Take returned the error %v", err)
					return
				}
				mu.Lock()
				defer mu.Unlock()
				if d.Allowed {
					allowed++
					maxRemaining = max(maxRemaining, d.Remaining)
				}
			}()
		}
		close(start)
		wg.Wait()
		if allowed != burst || maxRemaining != burst-1 {
			t.Fatalf("%d of %d concurrent callers were allowed (the highest Remaining was %d), want exactly %d (and %d)", allowed, callers, maxRemaining, burst, burst-1)
		}
	})
	run("concurrent callers of different keys do not disturb each other", func(t *testing.T, s limit.Store) {
		const keys, callers, burst = 12, 4, 2
		clk.set(base)
		var mu sync.Mutex
		allowed := map[string]int{}
		start := make(chan struct{})
		var wg sync.WaitGroup
		for k := range keys {
			for range callers {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					key := "key-" + strconv.Itoa(k)
					d, err := s.Take(ctx, limit.Take{Limiter: "suite", Key: key, Burst: burst, Interval: time.Hour})
					if err != nil {
						t.Errorf("Take returned the error %v", err)
						return
					}
					if d.Allowed {
						mu.Lock()
						allowed[key]++
						mu.Unlock()
					}
				}()
			}
		}
		close(start)
		wg.Wait()
		for k := range keys {
			if n := allowed["key-"+strconv.Itoa(k)]; n != burst {
				t.Errorf("key-%d had %d requests allowed, want %d", k, n, burst)
			}
		}
	})
}

// setClock is a bites.Clock whose time the rate limit suite sets before each Take. It has no
// timers to fire: the stores under test read only Now.
type setClock struct{ now atomic.Int64 }

func (c *setClock) set(t time.Time)                                 { c.now.Store(t.UnixNano()) }
func (c *setClock) Now() time.Time                                  { return time.Unix(0, c.now.Load()) }
func (c *setClock) AfterFunc(d time.Duration, f func()) clock.Timer { return time.AfterFunc(d, f) }

// clockContextOn returns a context that bites.Now reads as clk: the context of the Start of a
// Service of an App on clk, which the test's cleanup stops.
func clockContextOn(t *testing.T, clk bites.Clock) context.Context {
	t.Helper()
	got := make(chan context.Context, 1)
	app := bites.New(bites.Options{Clock: clk})

	app.Manage(bites.Service{Name: "bitetest-clock", Start: func(ctx context.Context) error {
		got <- ctx
		return nil
	}})
	New(t, app)
	select {
	case ctx := <-got:
		return ctx
	case <-time.After(wait(t)):
		t.Fatal("bitetest: the app that carries the suite's clock did not start in " + waitText(wait(t)))
		return nil
	}
}

// SessionSuite is what TestSessionStore needs beyond the store when the store cannot take the
// owners the suite would choose. The zero value is the default: the suite saves sessions for
// owners it names itself, empty included.
type SessionSuite struct {
	// Owner returns the owner string the suite saves sessions under for name, one of the eight
	// names the suite uses ("alice", "bob", "nobody", "Alice", "alice ", "ali", "alice@example.com"
	// and "café"). It is called in each subtest after newStore, with that subtest's store, at most
	// once for a name, so it can create a real row for the owner (a users row that the sessions'
	// owner column refers to) and register its removal with t.Cleanup. It must return a non-empty
	// string, and a different one for each name: the suite fails the test with a message that says
	// which name broke the rule. Returning name itself is right for a column of text. Where the
	// owner is an id that cannot be spelled like the names (a UUID), return one for each name; the
	// subtest about owners that differ in case, space or prefix then holds the ids apart and no
	// more. Nil means the suite uses the names as they are, which a store that accepts any owner
	// needs nothing else for.
	Owner func(t *testing.T, s session.SessionStore, name string) string
	// NoEmptyOwner is true for a store that refuses an empty owner, as a foreign key to a users
	// table does. The subtest about a session saved with an empty owner is then skipped, and the
	// skip says why in the test output; the other subtests save under the owner of "nobody" where
	// they would have saved none. The store then cannot keep an anonymous session: the
	// application's session type must never return "" from SessionOwner, because bites cannot
	// tell before the first request (the owner is read from each session value when a handler's
	// Set is saved, and NewSessions sees only the type), so such a session surfaces as the store's
	// error at the request that saves it. False means the store keeps a session with an empty owner
	// that DeleteOwner never finds, as the interface says.
	NoEmptyOwner bool
}

// TestSessionStore checks a session.SessionStore against the contract of its doc comment, one
// subtest a promise. Load of an id that was never saved, was deleted or has expired is not found;
// Save keeps data for an id until its expiry, records its owner and replaces what the id had (the
// expiry and the owner too); Renew writes the new id only while the old one holds a live session,
// in one step against a concurrent Delete; Touch moves an expiry and nothing else and never creates
// a session; Delete of an id with nothing is not an error; an empty owner is a session that is kept
// and that DeleteOwner never finds; and DeleteOwner forgets every session of an owner but keep and
// returns how many. newStore is called once for each subtest and must return a store with no state
// of any earlier one; it may call t.Cleanup. A store whose owners must be real rows, or that
// refuses an empty owner, passes one SessionSuite; more than one fails the test.
//
// Expiry is judged on bites.Now(ctx), the clock of the app whose request made the call, and not on
// the store's own clock or the database's: the suite gives every call a context of an app on a
// bitetest.Clock, gives expiries relative to it, and moves it with Advance instead of sleeping, so a
// store that reads time.Now() finds the sessions of a clock set in 2026 expired at once and fails. A
// store that hands the expiry to a server (a Redis TTL) computes it as expires minus
// bites.Now(ctx). A nil newStore fails the test.
func TestSessionStore(t *testing.T, newStore func(t *testing.T) session.SessionStore, suite ...SessionSuite) {
	t.Helper()
	if newStore == nil {
		t.Fatal("bitetest.TestSessionStore: newStore is nil: give a function that returns a new session.SessionStore for each subtest")
	}
	if len(suite) > 1 {
		t.Fatalf("bitetest.TestSessionStore: %d SessionSuite values given: give one, with the Owner and NoEmptyOwner the store needs", len(suite))
	}
	var cfg SessionSuite
	if len(suite) == 1 {
		cfg = suite[0]
	}
	var ctx context.Context // the app's, on clk: set by run for each subtest
	var clk *Clock
	var own func(t *testing.T, name string) string // the owner for name, set by run for each subtest
	hour := func() time.Time { return clk.Now().Add(time.Hour) }
	run := func(name string, f func(t *testing.T, s session.SessionStore)) {
		t.Run(name, func(t *testing.T) {
			ctx, clk = clockContext(t)
			s := newStore(t)
			given, names := map[string]string{}, map[string]string{} // name -> owner, owner -> name
			own = func(t *testing.T, name string) string {
				t.Helper()
				if name == "" {
					return ""
				}
				if cfg.Owner == nil {
					return name
				}
				if o, ok := given[name]; ok {
					return o
				}
				o := cfg.Owner(t, s, name)
				if o == "" {
					t.Fatalf("bitetest.TestSessionStore: SessionSuite.Owner returned an empty owner for %q: return the id of a real owner, and set NoEmptyOwner if the store refuses an empty one", name)
				}
				if prev, dup := names[o]; dup {
					t.Fatalf("bitetest.TestSessionStore: SessionSuite.Owner returned %q for both %q and %q: return a different owner for each name", o, prev, name)
				}
				given[name], names[o] = o, name
				return o
			}
			f(t, s)
		})
	}
	// anon is the owner of a session the subtest does not care about: none, or a real one for a
	// store that refuses none.
	anon := func(t *testing.T) string {
		t.Helper()
		if cfg.NoEmptyOwner {
			return own(t, "nobody")
		}
		return ""
	}
	load := func(t *testing.T, s session.SessionStore, id string) ([]byte, bool) {
		t.Helper()
		d, ok, err := s.Load(ctx, id)
		if err != nil {
			t.Fatalf("Load(%q) returned the error %v", id, err)
		}
		return d, ok
	}
	save := func(t *testing.T, s session.SessionStore, id string, data []byte, exp time.Time) {
		t.Helper()
		if err := s.Save(ctx, id, anon(t), data, exp); err != nil {
			t.Fatalf("Save(%q) returned the error %v", id, err)
		}
	}
	saveAs := func(t *testing.T, s session.SessionStore, id, owner string) {
		t.Helper()
		if err := s.Save(ctx, id, own(t, owner), []byte("data-"+id), hour()); err != nil {
			t.Fatalf("Save(%q, %q) returned the error %v", id, owner, err)
		}
	}
	found := func(t *testing.T, s session.SessionStore, id string) bool {
		t.Helper()
		_, ok := load(t, s, id)
		return ok
	}
	deleteOwner := func(t *testing.T, s session.SessionStore, owner, keep string) int {
		t.Helper()
		n, err := s.DeleteOwner(ctx, own(t, owner), keep)
		if err != nil {
			t.Fatalf("DeleteOwner(%q, %q) returned the error %v", owner, keep, err)
		}
		return n
	}
	renew := func(t *testing.T, s session.SessionStore, old, id string, data []byte) bool {
		t.Helper()
		kept, err := s.Renew(ctx, old, id, anon(t), data, hour())
		if err != nil {
			t.Fatalf("Renew(%q, %q) returned the error %v", old, id, err)
		}
		return kept
	}

	run("Load of an id that was never saved is not found and not an error", func(t *testing.T, s session.SessionStore) {
		if d, ok := load(t, s, "never-saved-id-0123456"); ok || d != nil {
			t.Fatalf("Load of an unknown id = %q, %v", d, ok)
		}
	})
	run("a saved session is loaded with its data", func(t *testing.T, s session.SessionStore) {
		save(t, s, "id-1", []byte(`{"a":1}`), hour())
		if d, ok := load(t, s, "id-1"); !ok || string(d) != `{"a":1}` {
			t.Fatalf("Load = %q, %v", d, ok)
		}
		if _, ok := load(t, s, "id-2"); ok {
			t.Fatal("an id that was never saved was found")
		}
	})
	run("data is kept byte for byte, binary, empty and large", func(t *testing.T, s session.SessionStore) {
		binary := []byte{0, 1, 2, 0xff, 0xfe, 0, '\n', '"'}
		large := bytes.Repeat([]byte("0123456789abcdef"), 64*1024)
		save(t, s, "binary", binary, hour())
		save(t, s, "large", large, hour())
		save(t, s, "empty", []byte{}, hour())
		if d, ok := load(t, s, "binary"); !ok || !bytes.Equal(d, binary) {
			t.Fatalf("binary data came back as %q, %v", d, ok)
		}
		if d, ok := load(t, s, "large"); !ok || !bytes.Equal(d, large) {
			t.Fatalf("1 MiB of data came back as %d bytes, %v", len(d), ok)
		}
		if d, ok := load(t, s, "empty"); !ok || len(d) != 0 {
			t.Fatalf("empty data came back as %q, found %v: a session with no bytes is still a session", d, ok)
		}
	})
	run("Save replaces what the id had, data and expiry", func(t *testing.T, s session.SessionStore) {
		save(t, s, "id-1", []byte("first"), clk.Now().Add(-time.Hour))
		if _, ok := load(t, s, "id-1"); ok {
			t.Fatal("a session saved already expired was found")
		}
		save(t, s, "id-1", []byte("second"), hour())
		if d, ok := load(t, s, "id-1"); !ok || string(d) != "second" {
			t.Fatalf("a Save over an expired session: Load = %q, %v", d, ok)
		}
		save(t, s, "id-1", []byte("third"), hour())
		if d, ok := load(t, s, "id-1"); !ok || string(d) != "third" {
			t.Fatalf("a Save over a live session: Load = %q, %v", d, ok)
		}
		save(t, s, "id-1", []byte("fourth"), clk.Now().Add(-time.Hour))
		if _, ok := load(t, s, "id-1"); ok {
			t.Fatal("a Save with an expiry in the past did not replace the earlier expiry")
		}
	})
	// The rows of the boundary table (issue #215) for SessionOptions.MaxAge, which reaches a Store
	// as the expiry of a Save and of a Touch. No most is stated; the longest row is a century,
	// because modules/redis refuses a time past the year 2255.
	for _, m := range []struct {
		name string
		age  time.Duration
	}{{"a second", time.Second}, {"24 hours", 24 * time.Hour}, {"100 years", 100 * 365 * 24 * time.Hour}} {
		run("a store option holds on every implementation of its store: a MaxAge of "+m.name, func(t *testing.T, s session.SessionStore) {
			save(t, s, "id-1", []byte("x"), clk.Now().Add(m.age))
			clk.Advance(min(m.age-100*time.Millisecond, 1000*time.Hour))
			if d, ok := load(t, s, "id-1"); !ok || string(d) != "x" {
				t.Fatalf("a MaxAge of %v: the session was gone before its expiry (%q, %v)", m.age, d, ok)
			}
			if m.age <= 1000*time.Hour {
				clk.Advance(300 * time.Millisecond)
				if d, ok := load(t, s, "id-1"); ok {
					t.Fatalf("a MaxAge of %v: the session was found after its expiry: %q", m.age, d)
				}
			}
		})
	}
	run("a session whose expiry is in the past is not found", func(t *testing.T, s session.SessionStore) {
		save(t, s, "past", []byte("x"), clk.Now().Add(-time.Second))
		if d, ok := load(t, s, "past"); ok {
			t.Fatalf("an expired session was found: %q", d)
		}
	})
	run("a session is found until its expiry and not after", func(t *testing.T, s session.SessionStore) {
		save(t, s, "soon", []byte("x"), clk.Now().Add(1500*time.Millisecond))
		save(t, s, "later", []byte("y"), hour())
		if _, ok := load(t, s, "soon"); !ok {
			t.Fatal("a session was not found before its expiry")
		}
		clk.Advance(1700 * time.Millisecond)
		if d, ok := load(t, s, "soon"); ok {
			t.Fatalf("a session was found after its expiry: %q", d)
		}
		if _, ok := load(t, s, "later"); !ok {
			t.Fatal("a session with a later expiry was lost")
		}
	})
	touch := func(t *testing.T, s session.SessionStore, id string, exp time.Time) bool {
		t.Helper()
		ok, err := s.Touch(ctx, id, exp)
		if err != nil {
			t.Fatalf("Touch(%q) returned the error %v", id, err)
		}
		return ok
	}
	run("Touch moves the expiry of a live session and keeps its data", func(t *testing.T, s session.SessionStore) {
		save(t, s, "id-1", []byte("data"), clk.Now().Add(time.Minute))
		if !touch(t, s, "id-1", clk.Now().Add(2*time.Hour)) {
			t.Fatal("Touch of a live session returned found false")
		}
		clk.Advance(time.Hour)
		if d, ok := load(t, s, "id-1"); !ok || string(d) != "data" {
			t.Fatalf("a touched session was not found an hour on, or lost its data: %q, %v", d, ok)
		}
		clk.Advance(2 * time.Hour)
		if _, ok := load(t, s, "id-1"); ok {
			t.Fatal("a touched session outlived the expiry Touch gave it")
		}
	})
	run("Touch of an id with nothing creates nothing and says not found", func(t *testing.T, s session.SessionStore) {
		if touch(t, s, "never-saved-id-0123456", hour()) {
			t.Fatal("Touch of an unknown id returned found true")
		}
		if _, ok := load(t, s, "never-saved-id-0123456"); ok {
			t.Fatal("Touch created a session: a slide that races a revoke would bring the session back")
		}
	})
	run("Touch of a deleted session leaves it deleted", func(t *testing.T, s session.SessionStore) {
		save(t, s, "id-1", []byte("data"), hour())
		if err := s.Delete(ctx, "id-1"); err != nil {
			t.Fatal(err)
		}
		if touch(t, s, "id-1", hour()) {
			t.Fatal("Touch of a deleted session returned found true")
		}
		if _, ok := load(t, s, "id-1"); ok {
			t.Fatal("Touch recreated a deleted session")
		}
	})
	run("Touch of an expired session does not revive it", func(t *testing.T, s session.SessionStore) {
		save(t, s, "id-1", []byte("data"), clk.Now().Add(time.Second))
		clk.Advance(time.Minute)
		if touch(t, s, "id-1", hour()) {
			t.Fatal("Touch of an expired session returned found true")
		}
		if _, ok := load(t, s, "id-1"); ok {
			t.Fatal("Touch revived an expired session: an expired session has ended, as a deleted one has")
		}
	})
	run("Delete forgets an id and leaves the others", func(t *testing.T, s session.SessionStore) {
		save(t, s, "id-1", []byte("one"), hour())
		save(t, s, "id-2", []byte("two"), hour())
		if err := s.Delete(ctx, "id-1"); err != nil {
			t.Fatalf("Delete returned %v", err)
		}
		if _, ok := load(t, s, "id-1"); ok {
			t.Fatal("a deleted session was found")
		}
		if d, ok := load(t, s, "id-2"); !ok || string(d) != "two" {
			t.Fatalf("Delete of one id changed another: %q, %v", d, ok)
		}
		save(t, s, "id-1", []byte("again"), hour())
		if d, ok := load(t, s, "id-1"); !ok || string(d) != "again" {
			t.Fatalf("an id saved again after Delete: %q, %v", d, ok)
		}
	})
	run("Delete of an id that has nothing, or that was already deleted, is not an error", func(t *testing.T, s session.SessionStore) {
		if err := s.Delete(ctx, "never-saved-id-0123456"); err != nil {
			t.Fatalf("Delete of an unknown id returned %v", err)
		}
		save(t, s, "id-1", []byte("x"), hour())
		for range 2 {
			if err := s.Delete(ctx, "id-1"); err != nil {
				t.Fatalf("Delete returned %v", err)
			}
		}
	})
	run("ids that differ in one character do not share a session", func(t *testing.T, s session.SessionStore) {
		ids := []string{"AAAAAAAAAAAAAAAAAAAAAA", "AAAAAAAAAAAAAAAAAAAAAB", "aAAAAAAAAAAAAAAAAAAAAA", "AAAAAAAAAAAAAAAAAAAAA", "AAAAAAAAAAAAAAAAAAAAAAA"}
		for _, id := range ids {
			save(t, s, id, []byte(id), hour())
		}
		for _, id := range ids {
			if d, ok := load(t, s, id); !ok || string(d) != id {
				t.Fatalf("Load(%q) = %q, %v", id, d, ok)
			}
		}
	})
	run("concurrent saves, loads and deletes of many ids are safe and keep each id's own data", func(t *testing.T, s session.SessionStore) {
		const n = 16
		who := anon(t)
		var wg sync.WaitGroup
		for i := range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				id := "conc-" + strconv.Itoa(i)
				for round := range 10 {
					want := []byte(id + "/" + strconv.Itoa(round))
					if err := s.Save(ctx, id, who, want, hour()); err != nil {
						t.Errorf("Save returned %v", err)
						return
					}
					d, ok, err := s.Load(ctx, id)
					if err != nil || !ok || !bytes.Equal(d, want) {
						t.Errorf("Load(%q) = %q, %v, %v, want %q", id, d, ok, err, want)
						return
					}
				}
				if err := s.Delete(ctx, id); err != nil {
					t.Errorf("Delete returned %v", err)
				}
			}()
		}
		wg.Wait()
		for i := range n {
			if _, ok := load(t, s, "conc-"+strconv.Itoa(i)); ok {
				t.Errorf("conc-%d was found after its Delete", i)
			}
		}
	})
	run("Renew from a live id keeps the new id with its data and leaves the old one", func(t *testing.T, s session.SessionStore) {
		save(t, s, "old-id", []byte("before"), hour())
		if !renew(t, s, "old-id", "new-id", []byte("after")) {
			t.Fatal("Renew from a live id said it kept nothing")
		}
		if d, ok := load(t, s, "new-id"); !ok || string(d) != "after" {
			t.Fatalf("the renewed id: Load = %q, %v", d, ok)
		}
		if d, ok := load(t, s, "old-id"); !ok || string(d) != "before" {
			t.Fatalf("the old id after a Renew: Load = %q, %v; the framework deletes it, not Renew", d, ok)
		}
	})
	run("Renew from an id that has nothing, was deleted or has expired writes nothing", func(t *testing.T, s session.SessionStore) {
		save(t, s, "deleted", []byte("x"), hour())
		if err := s.Delete(ctx, "deleted"); err != nil {
			t.Fatal(err)
		}
		save(t, s, "expiring", []byte("x"), clk.Now().Add(time.Second))
		clk.Advance(2 * time.Second)
		for _, old := range []string{"never-saved", "deleted", "expiring"} {
			if renew(t, s, old, "new-from-"+old, []byte("y")) {
				t.Fatalf("Renew from %s said it kept the new id", old)
			}
			if d, ok := load(t, s, "new-from-"+old); ok {
				t.Fatalf("Renew from %s wrote the new id: %q", old, d)
			}
		}
	})
	run("concurrent Renews from one live id and a Delete of it never keep a new id after the Delete", func(t *testing.T, s session.SessionStore) {
		who := anon(t)
		for round := range 20 {
			old := "old-" + strconv.Itoa(round)
			save(t, s, old, []byte("x"), hour())
			var wg sync.WaitGroup
			kept := make([]bool, 4)
			for i := range kept {
				wg.Add(1)
				go func() {
					defer wg.Done()
					k, err := s.Renew(ctx, old, old+"-new-"+strconv.Itoa(i), who, []byte("y"), hour())
					if err != nil {
						t.Errorf("Renew returned %v", err)
					}
					kept[i] = k
				}()
			}
			if err := s.Delete(ctx, old); err != nil {
				t.Fatal(err)
			}
			wg.Wait()
			// Each Renew ran before the Delete (kept) or after it (wrote nothing), never half.
			for i, k := range kept {
				if _, ok := load(t, s, old+"-new-"+strconv.Itoa(i)); ok != k {
					t.Fatalf("round %d: Renew %d said kept %v, and the new id found is %v", round, i, k, ok)
				}
			}
			for i := range kept {
				if renew(t, s, old, old+"-late-"+strconv.Itoa(i), []byte("z")) {
					t.Fatalf("round %d: a Renew after the Delete of its old id kept the new id", round)
				}
			}
		}
	})
	run("Save keeps the data for the id until its expiry", func(t *testing.T, s session.SessionStore) {
		saveAs(t, s, "id-1", "alice")
		if d, ok, err := s.Load(ctx, "id-1"); err != nil || !ok || string(d) != "data-id-1" {
			t.Fatalf("Load = %q, %v, %v", d, ok, err)
		}
		if err := s.Save(ctx, "id-2", own(t, "alice"), []byte("x"), clk.Now().Add(-time.Hour)); err != nil {
			t.Fatal(err)
		}
		if found(t, s, "id-2") {
			t.Fatal("a session saved already expired was found")
		}
	})
	run("Save replaces the data, the expiry and the owner the id had", func(t *testing.T, s session.SessionStore) {
		saveAs(t, s, "id-1", "alice")
		if err := s.Save(ctx, "id-1", own(t, "bob"), []byte("new"), hour()); err != nil {
			t.Fatal(err)
		}
		if d, ok, _ := s.Load(ctx, "id-1"); !ok || string(d) != "new" {
			t.Fatalf("Load after a second Save = %q, %v", d, ok)
		}
		if n := deleteOwner(t, s, "alice", ""); n != 0 {
			t.Fatalf("DeleteOwner of the owner the id left forgot %d sessions, want 0", n)
		}
		if !found(t, s, "id-1") {
			t.Fatal("DeleteOwner of the owner the id left forgot the id")
		}
		if n := deleteOwner(t, s, "bob", ""); n != 1 || found(t, s, "id-1") {
			t.Fatalf("DeleteOwner of the new owner forgot %d sessions, want 1 and the id gone", n)
		}
	})
	run("a session saved with an empty owner is kept and DeleteOwner never finds it", func(t *testing.T, s session.SessionStore) {
		if cfg.NoEmptyOwner {
			t.Skip("SessionSuite.NoEmptyOwner is set: the store refuses an empty owner, so it cannot keep an anonymous session, and the application's SessionOwner must never return \"\"")
		}
		saveAs(t, s, "anon-1", "")
		saveAs(t, s, "anon-2", "")
		if !found(t, s, "anon-1") || !found(t, s, "anon-2") {
			t.Fatal("a session with an empty owner was not kept")
		}
		for _, keep := range []string{"", "anon-1", "other"} {
			if n := deleteOwner(t, s, "", keep); n != 0 {
				t.Fatalf("DeleteOwner(\"\", %q) forgot %d sessions, want 0: an empty owner is no one", keep, n)
			}
		}
		if !found(t, s, "anon-1") || !found(t, s, "anon-2") {
			t.Fatal("DeleteOwner of the empty owner forgot a session of no owner")
		}
		saveAs(t, s, "alice-1", "alice")
		if n := deleteOwner(t, s, "alice", ""); n != 1 || !found(t, s, "anon-1") {
			t.Fatalf("DeleteOwner(alice) forgot %d sessions or touched a session of no owner", n)
		}
	})
	run("Touch keeps the owner of the session and creates nothing once DeleteOwner forgot it", func(t *testing.T, s session.SessionStore) {
		saveAs(t, s, "id-1", "alice")
		if ok, err := s.Touch(ctx, "id-1", clk.Now().Add(2*time.Hour)); err != nil || !ok {
			t.Fatalf("Touch of an owned session = %v, %v", ok, err)
		}
		if d, ok, _ := s.Load(ctx, "id-1"); !ok || string(d) != "data-id-1" {
			t.Fatalf("Touch changed the data: %q, %v", d, ok)
		}
		if n := deleteOwner(t, s, "alice", ""); n != 1 {
			t.Fatalf("DeleteOwner after a Touch forgot %d sessions, want 1: Touch lost the owner", n)
		}
		if ok, err := s.Touch(ctx, "id-1", clk.Now().Add(2*time.Hour)); err != nil || ok {
			t.Fatalf("Touch of a session DeleteOwner forgot = %v, %v, want not found", ok, err)
		}
		if found(t, s, "id-1") {
			t.Fatal("Touch brought back a session DeleteOwner forgot, the race of a slide against \"sign out everywhere\"")
		}
	})
	run("DeleteOwner with keep empty forgets every session of the owner and returns how many", func(t *testing.T, s session.SessionStore) {
		for i := range 5 {
			saveAs(t, s, "alice-"+strconv.Itoa(i), "alice")
		}
		saveAs(t, s, "bob-1", "bob")
		if n := deleteOwner(t, s, "alice", ""); n != 5 {
			t.Fatalf("DeleteOwner forgot %d sessions, want 5", n)
		}
		for i := range 5 {
			if found(t, s, "alice-"+strconv.Itoa(i)) {
				t.Fatalf("alice-%d survived DeleteOwner", i)
			}
		}
		if !found(t, s, "bob-1") {
			t.Fatal("DeleteOwner(alice) forgot a session of bob")
		}
		if n := deleteOwner(t, s, "alice", ""); n != 0 {
			t.Fatalf("a second DeleteOwner forgot %d sessions, want 0", n)
		}
	})
	run("DeleteOwner keeps the session whose id is keep and forgets the owner's others", func(t *testing.T, s session.SessionStore) {
		for i := range 4 {
			saveAs(t, s, "alice-"+strconv.Itoa(i), "alice")
		}
		if n := deleteOwner(t, s, "alice", "alice-2"); n != 3 {
			t.Fatalf("DeleteOwner forgot %d sessions, want 3", n)
		}
		for i := range 4 {
			if got := found(t, s, "alice-"+strconv.Itoa(i)); got != (i == 2) {
				t.Fatalf("alice-%d found = %v after DeleteOwner keeping alice-2", i, got)
			}
		}
		if n := deleteOwner(t, s, "alice", "alice-2"); n != 0 {
			t.Fatalf("DeleteOwner with only the kept session left forgot %d, want 0", n)
		}
	})
	run("a keep that is not a session of the owner keeps nothing of the owner's", func(t *testing.T, s session.SessionStore) {
		saveAs(t, s, "alice-1", "alice")
		saveAs(t, s, "alice-2", "alice")
		saveAs(t, s, "bob-1", "bob")
		if n := deleteOwner(t, s, "alice", "bob-1"); n != 2 {
			t.Fatalf("DeleteOwner(alice, a session of bob) forgot %d sessions, want 2", n)
		}
		if found(t, s, "alice-1") || found(t, s, "alice-2") {
			t.Fatal("a session of alice survived a keep that names a session of bob")
		}
		if !found(t, s, "bob-1") {
			t.Fatal("DeleteOwner(alice, a session of bob) forgot the session of bob")
		}
		saveAs(t, s, "alice-3", "alice")
		if n := deleteOwner(t, s, "alice", "no-such-id"); n != 1 || found(t, s, "alice-3") {
			t.Fatalf("DeleteOwner(alice, an unknown id) forgot %d sessions, want 1", n)
		}
	})
	run("an owner with no session is zero and not an error", func(t *testing.T, s session.SessionStore) {
		if n := deleteOwner(t, s, "nobody", ""); n != 0 {
			t.Fatalf("DeleteOwner of an unknown owner returned %d", n)
		}
		if n := deleteOwner(t, s, "nobody", "an-id"); n != 0 {
			t.Fatalf("DeleteOwner of an unknown owner with a keep returned %d", n)
		}
	})
	run("owners that differ only in case, space or a prefix are different owners", func(t *testing.T, s session.SessionStore) {
		owners := []string{"alice", "Alice", "alice ", "ali", "alice@example.com", "café"}
		for _, o := range owners {
			own(t, o) // every owner exists before the first save, and a bad Owner fails here
		}
		for i, o := range owners {
			saveAs(t, s, "id-"+strconv.Itoa(i), o)
		}
		if n := deleteOwner(t, s, "alice", ""); n != 1 {
			t.Fatalf("DeleteOwner(alice) forgot %d sessions, want 1", n)
		}
		for i, o := range owners {
			if got := found(t, s, "id-"+strconv.Itoa(i)); got != (o != "alice") {
				t.Fatalf("session of %q found = %v after DeleteOwner(alice)", o, got)
			}
		}
	})
	run("Delete ends the id's link to its owner, so DeleteOwner does not count it", func(t *testing.T, s session.SessionStore) {
		saveAs(t, s, "alice-1", "alice")
		saveAs(t, s, "alice-2", "alice")
		if err := s.Delete(ctx, "alice-1"); err != nil {
			t.Fatal(err)
		}
		if n := deleteOwner(t, s, "alice", ""); n != 1 {
			t.Fatalf("DeleteOwner forgot %d sessions after one was deleted, want 1", n)
		}
	})
	run("a session saved again with an owner after DeleteOwner belongs to that owner", func(t *testing.T, s session.SessionStore) {
		saveAs(t, s, "alice-1", "alice")
		deleteOwner(t, s, "alice", "")
		saveAs(t, s, "alice-1", "alice")
		if !found(t, s, "alice-1") {
			t.Fatal("a session saved after DeleteOwner was not found")
		}
		if n := deleteOwner(t, s, "alice", ""); n != 1 {
			t.Fatalf("DeleteOwner forgot %d sessions, want 1", n)
		}
	})
	run("concurrent Save and DeleteOwner of one owner are safe and end with none", func(t *testing.T, s session.SessionStore) {
		alice := own(t, "alice")
		var wg sync.WaitGroup
		for i := range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for r := range 10 {
					id := fmt.Sprintf("alice-%d-%d", i, r)
					if err := s.Save(ctx, id, alice, []byte(id), hour()); err != nil {
						t.Errorf("Save returned %v", err)
						return
					}
					if _, err := s.DeleteOwner(ctx, alice, ""); err != nil {
						t.Errorf("DeleteOwner returned %v", err)
						return
					}
				}
			}()
		}
		wg.Wait()
		deleteOwner(t, s, "alice", "")
		if n := deleteOwner(t, s, "alice", ""); n != 0 {
			t.Fatalf("a session of alice survived the last DeleteOwner: %d left", n)
		}
	})
	run("Renew records the owner, so a DeleteOwner after it ends the new id, and one before it keeps the Renew from writing", func(t *testing.T, s session.SessionStore) {
		saveAs(t, s, "old", "alice")
		if kept, err := s.Renew(ctx, "old", "new", own(t, "alice"), []byte("renewed"), hour()); err != nil || !kept {
			t.Fatalf("Renew from a live id = (%v, %v); want kept", kept, err)
		}
		if n := deleteOwner(t, s, "alice", ""); n != 2 || found(t, s, "new") || found(t, s, "old") {
			t.Fatalf("DeleteOwner after a Renew ended %d sessions; want the old id and the new one", n)
		}
		saveAs(t, s, "old2", "alice")
		deleteOwner(t, s, "alice", "")
		if kept, err := s.Renew(ctx, "old2", "new2", own(t, "alice"), []byte("late"), hour()); err != nil || kept || found(t, s, "new2") {
			t.Fatalf("Renew after a DeleteOwner of its old id = (%v, %v), new id found %v; want nothing written", kept, err, found(t, s, "new2"))
		}
	})
}

// BrokerSuite is what TestBroker needs to check a realtime.Broker. The zero value is not usable: New
// is required.
type BrokerSuite struct {
	// New returns two Brokers that reach each other, the instances of one application: a Publish
	// on either is heard by the subscriptions of both, as on one bus, channel or database. It is
	// called once for each subtest, which must hear nothing of an earlier one, and it starts what
	// the Brokers need to deliver and ends it with t.Cleanup. Required.
	New func(t *testing.T) (a, b realtime.Broker)
	// Name is the Topic name every subtest publishes to. It must be a name the Brokers accept.
	// Empty means "conformance.topic".
	Name string
	// Refused lists names whose Accepts must be an error, so the suite checks a Broker does
	// refuse what it cannot carry. Empty skips that subtest.
	Refused []string
	// MaxPayload is the largest payload, in bytes, a Publish to Name carries; the suite publishes
	// one of that size and one a byte larger, which must be a *realtime.PayloadError (found with
	// errors.As) with this Name, the larger size and a Limit of exactly MaxPayload, and delivers
	// nothing. A limit that counts the Topic name, as Postgres's notification does,
	// gives the payload room that is left. Zero means the Broker has no limit the suite can
	// reach, and skips that subtest.
	MaxPayload int
	// Wait is how long the suite waits for a delivery before it fails. That something is not
	// delivered is shown by the order of one publisher: the suite publishes another payload
	// afterwards and waits for it, so a slow Broker hides nothing. Where no order can show it (a
	// second call of Fail, a subscription that stopped) it also listens for a fiftieth of Wait.
	// Zero means five seconds (or the wait WaitEnv sets) to wait and 100 milliseconds to listen.
	Wait time.Duration
	// Unstarted returns a Broker of the kind New returns whose Run has not been called, for the
	// subtests of Run and Close: the suite calls both itself, and closes it with t.Cleanup. Set it
	// for a Broker with a Run (a bites.Runner with a Close); nil skips those subtests, saying so
	// for a Broker that has a Run.
	Unstarted func(t *testing.T) realtime.Broker
	// Deny returns a running Broker on a server that takes its subscription, with deny, which
	// makes the server refuse it from then on (a permission taken away), and allow, which gives it
	// back. The suite holds the Broker to what a refusal is: each subscription's Fail runs once
	// with an error that wraps realtime.ErrBrokerDown, a bites.Readier answers false, a later
	// Subscribe fails at once, and after allow the Broker recovers by itself and a new
	// subscription hears. Set it for a Broker whose server can refuse a subscription; nil skips
	// the subtest, saying so.
	Deny func(t *testing.T) (b realtime.Broker, deny, allow func())
}

// TestBroker checks a realtime.Broker against the contract of its doc comment, one subtest a promise:
// Accepts is nil for a name the Broker carries and an error for one it cannot; Publish reaches
// the subscriptions of a peer and of the publishing Broker, once each, in the order of the calls
// of one publisher; names are separate streams; each payload given to deliver is its own bytes,
// kept when the publisher's slice is reused and when another subscriber changes its copy; a
// payload over the limit is a *PayloadError and sends nothing; stop ends
// delivery to one subscription and no other, and may be called twice; a Subscriber with only
// Deliver set works; and a Broker with the BrokerReadiness capability says it is listening once
// it carries a payload. The payloads the suite publishes are JSON, as a
// Topic's are, so a Broker that carries only text is checked fairly. A Broker with a Close is
// also held to what follows it: Publish wraps realtime.ErrBrokerClosed, whatever the payload,
// each subscription's Fail runs once with it, a later Subscribe fails at once, and no Deliver
// runs during or after a Fail. With Unstarted, Run is held too: it returns nil when its context
// ends or Close is called, the Broker is closed when it has returned, and a Run after Close
// returns an error that wraps realtime.ErrBrokerClosed. With Deny, a subscription the server refuses
// ends with realtime.ErrBrokerDown and the Broker recovers once the server takes it again. See
// BrokerSuite for what the suite needs.
func TestBroker(t *testing.T, s BrokerSuite) {
	t.Helper()
	if s.New == nil {
		t.Fatal("bitetest.TestBroker: BrokerSuite.New is nil: give a function that returns two Brokers that reach each other for each subtest")
	}
	name := s.Name
	if name == "" {
		name = "conformance.topic"
	}
	limit, quiet := s.Wait, s.Wait/50
	if limit == 0 {
		limit, quiet = wait(t), 100*time.Millisecond
	}
	ctx := context.Background()
	run := func(label string, f func(t *testing.T, a, b realtime.Broker)) {
		t.Run(label, func(t *testing.T) {
			a, b := s.New(t)
			f(t, a, b)
		})
	}
	// sink collects what a subscription is delivered, safe for any goroutine.
	type sink struct {
		mu  sync.Mutex
		got [][]byte
		ch  chan struct{}
	}
	newSink := func() *sink { return &sink{ch: make(chan struct{}, 4096)} }
	deliver := func(k *sink) func([]byte) {
		return func(p []byte) {
			k.mu.Lock()
			k.got = append(k.got, p)
			k.mu.Unlock()
			select {
			case k.ch <- struct{}{}:
			default:
			}
		}
	}
	gap := func() {}
	sub := func(k *sink) realtime.Subscriber { return realtime.Subscriber{Deliver: deliver(k), Gap: gap} }
	snapshot := func(k *sink) []string {
		k.mu.Lock()
		defer k.mu.Unlock()
		out := make([]string, len(k.got))
		for i, p := range k.got {
			out[i] = string(p)
		}
		return out
	}
	awaitCount := func(t *testing.T, k *sink, n int) {
		t.Helper()
		deadline := time.After(limit)
		for {
			k.mu.Lock()
			have := len(k.got)
			k.mu.Unlock()
			if have >= n {
				return
			}
			select {
			case <-k.ch:
			case <-deadline:
				t.Fatalf("waited %v for %d deliveries and got %d: %q", limit, n, have, snapshot(k))
			}
		}
	}
	// awaitPayload waits until k was delivered payload, which is published after what a test says
	// does not arrive: a Broker keeps a publisher's order, so that would have arrived first.
	awaitPayload := func(t *testing.T, k *sink, payload string) {
		t.Helper()
		deadline := time.After(limit)
		for !slices.Contains(snapshot(k), payload) {
			select {
			case <-k.ch:
			case <-deadline:
				t.Fatalf("waited %v for %s and got %q", limit, payload, snapshot(k))
			}
		}
	}
	publish := func(t *testing.T, b realtime.Broker, name string, payload string) {
		t.Helper()
		if err := b.Publish(ctx, name, []byte(payload)); err != nil {
			t.Fatalf("Publish(%q, %s) returned the error %v", name, payload, err)
		}
	}
	json := func(s string) string { return strconv.Quote(s) }

	t.Run("Accepts is nil for a name the Broker carries", func(t *testing.T) {
		a, b := s.New(t)
		for _, br := range []realtime.Broker{a, b} {
			if err := br.Accepts(name); err != nil {
				t.Fatalf("Accepts(%q) = %v, want nil for the name the suite publishes to", name, err)
			}
		}
	})
	if len(s.Refused) > 0 {
		run("Accepts refuses a name the Broker cannot carry, with an error", func(t *testing.T, a, b realtime.Broker) {
			for _, n := range s.Refused {
				for _, br := range []realtime.Broker{a, b} {
					if err := br.Accepts(n); err == nil {
						t.Errorf("Accepts(%q) = nil, want an error: NewTopic would accept a name the Broker cannot route", n)
					}
				}
			}
		})
	}
	run("a Publish reaches a subscription on a peer Broker", func(t *testing.T, a, b realtime.Broker) {
		k := newSink()
		stop := b.Subscribe(name, sub(k))
		defer stop()
		publish(t, a, name, json("to the peer"))
		awaitCount(t, k, 1)
		if got := snapshot(k); len(got) != 1 || got[0] != json("to the peer") {
			t.Fatalf("the peer was delivered %q", got)
		}
	})
	run("a Publish reaches a subscription on the publishing Broker itself", func(t *testing.T, a, b realtime.Broker) {
		k := newSink()
		stop := a.Subscribe(name, sub(k))
		defer stop()
		publish(t, a, name, json("to myself"))
		awaitCount(t, k, 1)
		if got := snapshot(k); len(got) != 1 || got[0] != json("to myself") {
			t.Fatalf("the publisher was delivered %q", got)
		}
	})
	run("a Publish reaches every subscription of every Broker exactly once", func(t *testing.T, a, b realtime.Broker) {
		sinks := []*sink{newSink(), newSink(), newSink(), newSink()}
		for i, br := range []realtime.Broker{a, a, b, b} {
			defer br.Subscribe(name, sub(sinks[i]))()
		}
		publish(t, b, name, json("one"))
		publish(t, b, name, json("end"))
		for _, k := range sinks {
			awaitPayload(t, k, json("end"))
		}
		for i, k := range sinks {
			if got := snapshot(k); !slices.Equal(got, []string{json("one"), json("end")}) {
				t.Errorf("subscription %d was delivered %q, want the one payload once and then the next", i, got)
			}
		}
	})
	run("payloads of one publisher arrive in the order of its Publish calls, on the publisher and on a peer", func(t *testing.T, a, b realtime.Broker) {
		const n = 200 // the last shows that nothing before it was delivered twice
		ka, kb := newSink(), newSink()
		defer a.Subscribe(name, sub(ka))()
		defer b.Subscribe(name, sub(kb))()
		for i := range n {
			publish(t, a, name, strconv.Itoa(i))
		}
		awaitPayload(t, ka, strconv.Itoa(n-1))
		awaitPayload(t, kb, strconv.Itoa(n-1))
		for label, k := range map[string]*sink{"publisher": ka, "peer": kb} {
			got := snapshot(k)
			if len(got) != n {
				t.Fatalf("the %s was delivered %d payloads, want %d", label, len(got), n)
			}
			for i, p := range got {
				if p != strconv.Itoa(i) {
					t.Fatalf("the %s was delivered %q at position %d: out of order or doubled", label, p, i)
				}
			}
		}
	})
	run("two publishers at once lose nothing and each one's payloads stay in order", func(t *testing.T, a, b realtime.Broker) {
		const n = 100
		ka, kb := newSink(), newSink()
		defer a.Subscribe(name, sub(ka))()
		defer b.Subscribe(name, sub(kb))()
		var wg sync.WaitGroup
		for label, br := range map[string]realtime.Broker{"a": a, "b": b} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := range n {
					if err := br.Publish(ctx, name, []byte(json(label+strconv.Itoa(i)))); err != nil {
						t.Errorf("Publish returned %v", err)
						return
					}
				}
			}()
		}
		wg.Wait()
		for label, br := range map[string]realtime.Broker{"a": a, "b": b} {
			publish(t, br, name, json(label+strconv.Itoa(n))) // the last of each publisher
		}
		for _, k := range []*sink{ka, kb} {
			awaitPayload(t, k, json("a"+strconv.Itoa(n)))
			awaitPayload(t, k, json("b"+strconv.Itoa(n)))
		}
		for which, k := range map[string]*sink{"a's subscription": ka, "b's subscription": kb} {
			got := snapshot(k)
			next := map[string]int{"a": 0, "b": 0}
			for _, p := range got {
				who := string(p[1])
				if p != json(who+strconv.Itoa(next[who])) {
					t.Fatalf("%s was delivered %s where %s%d was next: a publisher's payloads are out of order or lost", which, p, who, next[who])
				}
				next[who]++
			}
			if len(got) != 2*(n+1) {
				t.Fatalf("%s was delivered %d payloads, want %d", which, len(got), 2*(n+1))
			}
		}
	})
	run("a payload goes only to subscriptions of its name", func(t *testing.T, a, b realtime.Broker) {
		other := newSink()
		k := newSink()
		defer b.Subscribe(name+".other", sub(other))()
		defer b.Subscribe(name, sub(k))()
		publish(t, a, name, json("mine"))
		publish(t, a, name+".other", json("theirs"))
		awaitPayload(t, other, json("theirs"))
		if got := snapshot(other); !slices.Equal(got, []string{json("theirs")}) {
			t.Fatalf("a subscription to another name was delivered %q", got)
		}
		publish(t, a, name, json("mine again"))
		awaitPayload(t, k, json("mine again"))
		if got := snapshot(k); !slices.Equal(got, []string{json("mine"), json("mine again")}) {
			t.Fatalf("a subscription was delivered a payload of another name: %q", got)
		}
	})
	run("each payload given to deliver is its own bytes, unchanged by the publisher reusing its slice or a subscriber changing its copy", func(t *testing.T, a, b realtime.Broker) {
		k1, k2 := newSink(), newSink()
		defer b.Subscribe(name, sub(k1))()
		defer b.Subscribe(name, sub(k2))()
		buf := []byte(json("first payload"))
		if err := a.Publish(ctx, name, buf); err != nil {
			t.Fatal(err)
		}
		for i := range buf { // the publisher reuses its slice once Publish has returned
			buf[i] = 'X'
		}
		awaitCount(t, k1, 1)
		awaitCount(t, k2, 1)
		k1.mu.Lock()
		for i := range k1.got[0] { // a subscriber scribbles on what it was given
			k1.got[0][i] = 'Y'
		}
		k1.mu.Unlock()
		publish(t, a, name, json("second payload"))
		awaitCount(t, k1, 2)
		awaitCount(t, k2, 2)
		if got := snapshot(k2); got[0] != json("first payload") || got[1] != json("second payload") {
			t.Fatalf("the second subscriber was delivered %q: bytes were shared with the publisher's slice or another subscriber's", got)
		}
		if got := snapshot(k1); got[1] != json("second payload") {
			t.Fatalf("the first subscriber's second payload is %q", got[1])
		}
	})
	run("a payload kept by a subscriber is not changed by later payloads", func(t *testing.T, a, b realtime.Broker) {
		const n = 50
		k := newSink()
		defer b.Subscribe(name, sub(k))()
		for i := range n + 1 { // one more, which would reuse the buffer of the one before
			publish(t, a, name, json("payload number "+strconv.Itoa(i)))
		}
		awaitCount(t, k, n+1)
		for i, p := range snapshot(k) {
			if p != json("payload number "+strconv.Itoa(i)) {
				t.Fatalf("payload %d reads %q after the later ones arrived: the Broker reused a buffer", i, p)
			}
		}
	})
	run("a subscriber that writes on its payload while it is delivered changes no other's", func(t *testing.T, a, b realtime.Broker) {
		var mu sync.Mutex
		var got []string
		done := make(chan struct{}, 16)
		scribble := func(p []byte) {
			mu.Lock()
			got = append(got, string(p))
			mu.Unlock()
			for i := range p {
				p[i] = 'Z'
			}
			done <- struct{}{}
		}
		for range 3 {
			defer b.Subscribe(name, realtime.Subscriber{Deliver: scribble})()
		}
		publish(t, a, name, json("shared by none"))
		deadline := time.After(limit)
		for range 3 {
			select {
			case <-done:
			case <-deadline:
				t.Fatalf("waited %v for three deliveries", limit)
			}
		}
		mu.Lock()
		defer mu.Unlock()
		for _, p := range got {
			if p != json("shared by none") {
				t.Fatalf("a subscription was delivered %q after another wrote on its own payload: each Deliver must be given bytes of its own", p)
			}
		}
	})
	run("stop ends delivery to its subscription and to no other", func(t *testing.T, a, b realtime.Broker) {
		stopped, kept := newSink(), newSink()
		stop := b.Subscribe(name, sub(stopped))
		defer b.Subscribe(name, sub(kept))()
		publish(t, a, name, json("before"))
		awaitCount(t, stopped, 1)
		awaitCount(t, kept, 1)
		stop()
		publish(t, a, name, json("after"))
		publish(t, a, name, json("last"))
		awaitPayload(t, kept, json("last"))
		time.Sleep(quiet) // no order holds between two subscriptions
		if got := snapshot(stopped); len(got) != 1 {
			t.Fatalf("a stopped subscription was delivered %q", got)
		}
		if got := snapshot(kept); !slices.Equal(got, []string{json("before"), json("after"), json("last")}) {
			t.Fatalf("the other subscription was delivered %q", got)
		}
	})
	run("a subscription made with only Deliver set delivers, and its stop may be called twice", func(t *testing.T, a, b realtime.Broker) {
		k := newSink()
		stop := b.Subscribe(name, realtime.Subscriber{Deliver: deliver(k)})
		publish(t, a, name, json("with no Gap and no Fail"))
		awaitCount(t, k, 1)
		stop()
		stop()
		other := newSink()
		defer b.Subscribe(name, sub(other))()
		publish(t, a, name, json("after a double stop"))
		awaitCount(t, other, 1)
	})
	run("a Broker that implements BrokerReadiness reports it is listening once it carries a subscription", func(t *testing.T, a, b realtime.Broker) {
		k := newSink()
		defer b.Subscribe(name, sub(k))()
		publish(t, a, name, json("to learn the Broker is live"))
		awaitCount(t, k, 1)
		for _, br := range []realtime.Broker{a, b} {
			if r, ok := br.(realtime.BrokerReadiness); ok && !r.Listening() {
				t.Errorf("%T implements BrokerReadiness and delivered a payload, but Listening() is false", br)
			}
		}
	})
	run("a subscription stopped at once is delivered nothing", func(t *testing.T, a, b realtime.Broker) {
		first := newSink()
		b.Subscribe(name, sub(first))()
		k := newSink()
		defer b.Subscribe(name, sub(k))()
		publish(t, a, name, json("again"))
		publish(t, a, name, json("last"))
		awaitPayload(t, k, json("last"))
		time.Sleep(quiet) // no order holds between two subscriptions
		if got := snapshot(first); len(got) != 0 {
			t.Fatalf("a subscription stopped at once was delivered %q", got)
		}
	})
	// fails records the calls of one subscription's Fail.
	type fails struct {
		mu   sync.Mutex
		errs []error
		ch   chan struct{}
	}
	newFails := func() *fails { return &fails{ch: make(chan struct{}, 16)} }
	fail := func(f *fails) func(error) {
		return func(err error) {
			f.mu.Lock()
			f.errs = append(f.errs, err)
			f.mu.Unlock()
			select {
			case f.ch <- struct{}{}:
			default:
			}
		}
	}
	// failedOnce waits for the Fail, listens for a second one, and checks what it was given.
	failedOnce := func(t *testing.T, f *fails, what string) {
		t.Helper()
		select {
		case <-f.ch:
		case <-time.After(limit):
			t.Fatalf("%s: Fail was not called within %v: a subscription of a closed Broker must not be left waiting", what, limit)
		}
		time.Sleep(quiet)
		f.mu.Lock()
		defer f.mu.Unlock()
		if len(f.errs) != 1 {
			t.Fatalf("%s: Fail was called %d times (%v), want once", what, len(f.errs), f.errs)
		}
		if !errors.Is(f.errs[0], realtime.ErrBrokerClosed) {
			t.Errorf("%s: Fail was given %v, which does not wrap realtime.ErrBrokerClosed", what, f.errs[0])
		}
	}
	// refused checks what a closed Broker answers.
	refused := func(t *testing.T, br realtime.Broker) {
		t.Helper()
		if err := br.Publish(ctx, name, []byte(json("after"))); !errors.Is(err, realtime.ErrBrokerClosed) {
			t.Errorf("Publish on a closed Broker returned %v, want an error that wraps realtime.ErrBrokerClosed", err)
		}
		if s.MaxPayload > 0 {
			if err := br.Publish(ctx, name, []byte(`"`+strings.Repeat("p", s.MaxPayload)+`"`)); !errors.Is(err, realtime.ErrBrokerClosed) {
				t.Errorf("Publish of a payload over the limit on a closed Broker returned %v, want an error that wraps realtime.ErrBrokerClosed: that the Broker is closed comes first", err)
			}
		}
		late := newFails()
		br.Subscribe(name, realtime.Subscriber{Deliver: func([]byte) {}, Fail: fail(late)})()
		failedOnce(t, late, "a Subscribe on a closed Broker")
	}

	run("after Close every subscription has had one Fail, and Publish and Subscribe are refused", func(t *testing.T, a, b realtime.Broker) {
		c, ok := a.(io.Closer)
		if !ok {
			t.Skipf("%T has no Close", a)
		}
		f, k := newFails(), newSink()
		defer a.Subscribe(name, realtime.Subscriber{Deliver: deliver(k), Fail: fail(f)})()
		publish(t, b, name, json("before"))
		awaitCount(t, k, 1)
		for range 2 {
			if err := c.Close(); err != nil {
				t.Fatalf("Close returned %v", err)
			}
		}
		failedOnce(t, f, "a subscription open at Close")
		refused(t, a)
		peer := newSink()
		defer b.Subscribe(name, sub(peer))()
		publish(t, b, name, json("from the peer, after"))
		awaitPayload(t, peer, json("from the peer, after"))
		time.Sleep(quiet) // no order holds between two subscriptions
		if got := snapshot(k); len(got) != 1 {
			t.Fatalf("a closed Broker delivered %q", got)
		}
	})
	run("no Deliver runs during or after Fail", func(t *testing.T, a, b realtime.Broker) {
		c, ok := a.(io.Closer)
		if !ok {
			t.Skipf("%T has no Close", a)
		}
		var failed atomic.Bool
		var during, after atomic.Int32
		entered := make(chan struct{}, 16)
		closed := make(chan struct{}, 1)
		defer a.Subscribe(name, realtime.Subscriber{
			Deliver: func([]byte) {
				if failed.Load() {
					after.Add(1)
				}
				entered <- struct{}{}
				time.Sleep(quiet)
				if failed.Load() {
					during.Add(1)
				}
			},
			Fail: func(error) {
				failed.Store(true)
				closed <- struct{}{}
			},
		})()
		for range 3 {
			publish(t, b, name, json("while closing"))
		}
		select {
		case <-entered:
		case <-time.After(limit):
			t.Fatalf("nothing was delivered within %v", limit)
		}
		if err := c.Close(); err != nil {
			t.Fatalf("Close returned %v", err)
		}
		select {
		case <-closed:
		case <-time.After(limit):
			t.Fatalf("Fail was not called within %v of Close", limit)
		}
		time.Sleep(3 * quiet)
		if during.Load() > 0 || after.Load() > 0 {
			t.Fatalf("Fail ran while a Deliver was running %d times, and %d Deliver calls began after it: after Fail the subscription delivers nothing more", during.Load(), after.Load())
		}
	})

	run("a Deliver may stop its subscription and subscribe again", func(t *testing.T, a, b realtime.Broker) {
		next := newSink()
		stops := make(chan func(), 1)
		done := make(chan struct{})
		var once sync.Once
		stops <- b.Subscribe(name, realtime.Subscriber{Deliver: func([]byte) {
			once.Do(func() {
				(<-stops)()
				b.Subscribe(name, sub(next))
				close(done)
			})
		}})
		publish(t, a, name, json("first"))
		select {
		case <-done:
		case <-time.After(limit):
			t.Fatalf("a Deliver that calls stop and Subscribe did not return within %v", limit)
		}
		publish(t, a, name, json("second"))
		deadline := time.After(limit)
		for !slices.Contains(snapshot(next), json("second")) {
			select {
			case <-next.ch:
			case <-deadline:
				t.Fatalf("a subscription made inside a Deliver was not delivered the next payload within %v: %q", limit, snapshot(next))
			}
		}
	})
	run("a Fail may stop its subscription and subscribe again", func(t *testing.T, a, b realtime.Broker) {
		c, ok := a.(io.Closer)
		if !ok {
			t.Skipf("%T has no Close", a)
		}
		late := newFails()
		stops := make(chan func(), 1)
		stops <- a.Subscribe(name, realtime.Subscriber{Fail: func(error) {
			(<-stops)()
			a.Subscribe(name, realtime.Subscriber{Fail: fail(late)})
		}})
		closed := make(chan error, 1)
		go func() { closed <- c.Close() }()
		select {
		case err := <-closed:
			if err != nil {
				t.Fatalf("Close returned %v", err)
			}
		case <-time.After(limit):
			t.Fatalf("Close did not return within %v: a Fail that calls stop and Subscribe must not deadlock it", limit)
		}
		failedOnce(t, late, "a Subscribe made by a Fail")
	})

	// The subtests of Run start the Broker themselves.
	lifecycle := func(label string, f func(t *testing.T, br realtime.Broker, run func(context.Context) <-chan error)) {
		t.Run(label, func(t *testing.T) {
			if s.Unstarted == nil {
				a, _ := s.New(t)
				if _, ok := a.(bites.Runner); ok {
					t.Skipf("%T has a Run and BrokerSuite.Unstarted is nil: give a function that returns a Broker whose Run has not been called", a)
				}
				return
			}
			br := s.Unstarted(t)
			r, ok := br.(bites.Runner)
			c, closes := br.(io.Closer)
			if !ok || !closes {
				t.Fatalf("BrokerSuite.Unstarted returned a %T, which needs a Run(ctx) error and a Close() error: leave Unstarted nil for a Broker with neither", br)
			}
			t.Cleanup(func() { c.Close() })
			f(t, br, func(ctx context.Context) <-chan error {
				done := make(chan error, 1)
				go func() { done <- r.Run(ctx) }()
				return done
			})
		})
	}
	returned := func(t *testing.T, done <-chan error) error {
		t.Helper()
		select {
		case err := <-done:
			return err
		case <-time.After(limit):
			t.Fatalf("Run did not return within %v", limit)
			return nil
		}
	}
	// live starts br and returns once it delivers what it publishes.
	live := func(t *testing.T, br realtime.Broker, done <-chan error, f *fails) {
		t.Helper()
		k := newSink()
		br.Subscribe(name, realtime.Subscriber{Deliver: deliver(k), Fail: fail(f)})
		deadline := time.Now().Add(limit)
		for {
			if r, ok := br.(bites.Readier); !ok || r.Ready() {
				if err := br.Publish(ctx, name, []byte(json("live"))); err == nil {
					break
				}
			}
			select {
			case err := <-done:
				t.Fatalf("Run returned %v before the Broker was ready", err)
			default:
			}
			if time.Now().After(deadline) {
				t.Fatalf("the Broker was not ready within %v of Run", limit)
			}
			time.Sleep(time.Millisecond)
		}
		awaitCount(t, k, 1)
	}
	lifecycle("when the context of Run ends, Run returns nil and the Broker is closed", func(t *testing.T, br realtime.Broker, run func(context.Context) <-chan error) {
		rctx, cancel := context.WithCancel(ctx)
		defer cancel()
		done := run(rctx)
		f := newFails()
		live(t, br, done, f)
		cancel()
		if err := returned(t, done); err != nil {
			t.Errorf("Run returned %v when its context ended, want nil", err)
		}
		failedOnce(t, f, "a subscription open when Run ended")
		refused(t, br)
	})
	lifecycle("a Close ends Run, which returns nil", func(t *testing.T, br realtime.Broker, run func(context.Context) <-chan error) {
		done := run(ctx)
		f := newFails()
		live(t, br, done, f)
		if err := br.(io.Closer).Close(); err != nil {
			t.Fatalf("Close returned %v", err)
		}
		if err := returned(t, done); err != nil {
			t.Errorf("Run returned %v after Close, want nil", err)
		}
		failedOnce(t, f, "a subscription open at Close")
	})
	lifecycle("a Run after Close returns ErrBrokerClosed", func(t *testing.T, br realtime.Broker, run func(context.Context) <-chan error) {
		if err := br.(io.Closer).Close(); err != nil {
			t.Fatalf("Close returned %v", err)
		}
		if err := returned(t, run(ctx)); !errors.Is(err, realtime.ErrBrokerClosed) {
			t.Fatalf("Run after Close returned %v, want an error that wraps realtime.ErrBrokerClosed", err)
		}
	})
	t.Run("a subscription the server refuses fails with ErrBrokerDown, and the Broker recovers once the server takes it again", func(t *testing.T) {
		if s.Deny == nil {
			t.Skip("BrokerSuite.Deny is nil, so what the Broker does when its server refuses its subscription is not checked")
		}
		br, deny, allow := s.Deny(t)
		ready := func() bool {
			r, ok := br.(bites.Readier)
			return !ok || r.Ready()
		}
		// hears waits until a new subscription is delivered what br publishes: publishing again is
		// right, since a Broker that just recovered may not hear yet.
		hears := func(k *sink, when string) {
			t.Helper()
			deadline := time.Now().Add(limit)
			for len(snapshot(k)) == 0 {
				if ready() {
					_ = br.Publish(ctx, name, []byte(json(when)))
				}
				if time.Now().After(deadline) {
					t.Fatalf("a subscription %s was delivered nothing within %v", when, limit)
				}
				time.Sleep(5 * time.Millisecond)
			}
		}
		await := func(f chan error, what string) error {
			t.Helper()
			select {
			case err := <-f:
				if !errors.Is(err, realtime.ErrBrokerDown) || errors.Is(err, realtime.ErrBrokerClosed) {
					t.Fatalf("Fail of %s was given %v, want an error that wraps realtime.ErrBrokerDown and not ErrBrokerClosed", what, err)
				}
				return err
			case <-time.After(limit):
				t.Fatalf("Fail of %s was not called within %v of the refusal", what, limit)
				return nil
			}
		}
		k, held := newSink(), make(chan error, 8)
		defer br.Subscribe(name, realtime.Subscriber{Deliver: deliver(k), Fail: func(err error) { held <- err }})()
		hears(k, "made before the refusal")
		deny()
		await(held, "a subscription open when the server refused")
		if ready() {
			t.Error("Ready is true while the server refuses the subscription, so /readyz would send this instance traffic it cannot hear")
		}
		late := make(chan error, 8)
		defer br.Subscribe(name, realtime.Subscriber{Fail: func(err error) { late <- err }})()
		await(late, "a Subscribe made while the server refuses")
		allow()
		deadline := time.Now().Add(limit)
		for !ready() {
			if time.Now().After(deadline) {
				t.Fatalf("the Broker was not ready within %v of the server taking the subscription again: it must keep trying", limit)
			}
			time.Sleep(5 * time.Millisecond)
		}
		again := newSink()
		defer br.Subscribe(name, realtime.Subscriber{Deliver: deliver(again), Fail: func(err error) { t.Errorf("Fail of a subscription made after the Broker recovered: %v", err) }})()
		hears(again, "made after the recovery")
		if n := len(held) + len(late); n > 0 {
			t.Errorf("Fail was called %d more times than once a subscription", n)
		}
	})
	if s.MaxPayload > 0 {
		padded := func(n int) string { return `"` + strings.Repeat("p", n-2) + `"` }
		run("a payload of exactly the limit is carried whole", func(t *testing.T, a, b realtime.Broker) {
			k := newSink()
			defer b.Subscribe(name, sub(k))()
			want := padded(s.MaxPayload)
			publish(t, a, name, want)
			awaitCount(t, k, 1)
			if got := snapshot(k)[0]; got != want {
				t.Fatalf("a payload of %d bytes, the limit, was delivered as %d bytes: a Broker must not truncate", len(want), len(got))
			}
		})
		run("a payload over the limit is a *PayloadError naming the name, the size and the limit left to the payload, and nothing is sent", func(t *testing.T, a, b realtime.Broker) {
			k, own := newSink(), newSink()
			defer b.Subscribe(name, sub(k))()
			defer a.Subscribe(name, sub(own))()
			over := padded(s.MaxPayload + 1)
			err := a.Publish(ctx, name, []byte(over))
			if err == nil {
				t.Fatalf("a payload of %d bytes, one over the limit, was accepted: a Broker must not truncate", len(over))
			}
			var pe *realtime.PayloadError
			if !errors.As(err, &pe) {
				t.Fatalf("the error of a payload over the limit is %T (%v), not a *realtime.PayloadError: a program cannot tell it from a Broker that is down", err, err)
			}
			if pe.Name != name || pe.Size != len(over) || pe.Limit != s.MaxPayload {
				t.Errorf("the *PayloadError is {Name: %q, Size: %d, Limit: %d}, want {Name: %q, Size: %d, Limit: %d}: Limit is what is left to the payload of this name, with what the Broker counts besides taken off", pe.Name, pe.Size, pe.Limit, name, len(over), s.MaxPayload)
			}
			publish(t, a, name, json("still works"))
			awaitPayload(t, k, json("still works"))
			awaitPayload(t, own, json("still works"))
			if len(snapshot(k)) != 1 || len(snapshot(own)) != 1 {
				t.Fatalf("a refused payload was delivered: peer %d deliveries, publisher %d, want the one payload sent after it", len(snapshot(k)), len(snapshot(own)))
			}
		})
	}
}

// clockContext returns a context that bites.Now reads as clk, a new Clock, which is what the
// context of a request or of a Service's Start is. It starts an App on clk with one Service that
// keeps the context of its Start, and the test's cleanup stops the App and so ends the context.
// A conformance suite hands it to a store, so the store's judgment of an expiry moves only when
// the suite advances clk.
func clockContext(t *testing.T) (context.Context, *Clock) {
	t.Helper()
	clk := NewClock()
	got := make(chan context.Context, 1)
	app := bites.New(bites.Options{Clock: clk})

	app.Manage(bites.Service{Name: "bitetest-clock", Start: func(ctx context.Context) error {
		got <- ctx
		return nil
	}})
	New(t, app)
	select {
	case ctx := <-got:
		return ctx, clk
	case <-time.After(wait(t)):
		t.Fatal("bitetest: the app that carries the suite's clock did not start in " + waitText(wait(t)))
		return nil, nil
	}
}
