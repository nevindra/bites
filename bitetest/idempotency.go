package bitetest

import (
	"context"
	"reflect"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/nevindra/bites/idempotency"
)

// TestIdempotencyStore checks an idempotency.Store against the contract of its doc comment, one
// subtest a promise: Claim of a free key is Claimed, and of a key another request holds is Running
// with that request's fingerprint and claims nothing; a claim lapses after InFlight; Complete keeps
// an answer that a later Claim returns as Done, equal field for field and with the first
// request's fingerprint, until its TTL passes; Complete keeps the answer of a request whose claim
// lapsed or was released; Release with the claim's token frees it, and Release with another token
// (that of a claim that lapsed and was taken again) leaves it; Release leaves an answer alone; keys
// never share an entry; and Claim is atomic for a key under concurrent callers. newStore is called
// once for each subtest and must return a store with no state of any earlier one (a new table, a
// new key prefix); it may call t.Cleanup. The suite reads and moves time only through the context
// it gives every call, whose bites.Now is a Clock the suite advances, and never sleeps, so a store
// must decide with bites.Now(ctx) and not with a clock of its own. A nil newStore fails the test.
func TestIdempotencyStore(t *testing.T, newStore func(t *testing.T) idempotency.Store) {
	t.Helper()
	if newStore == nil {
		t.Fatal("bitetest.TestIdempotencyStore: newStore is nil: give a function that returns a new idempotency.Store for each subtest")
	}
	const sec = time.Second
	type suite struct {
		s   idempotency.Store
		ctx context.Context
		clk *Clock
	}
	tok := func(n byte) idempotency.Token { return idempotency.Token{15: n, 0: 0xb1} }
	claim := func(t *testing.T, x suite, key, fp string, token idempotency.Token, inFlight time.Duration) idempotency.Entry {
		t.Helper()
		e, err := x.s.Claim(x.ctx, idempotency.Claim{Key: key, Fingerprint: fp, Token: token, InFlight: inFlight})
		if err != nil {
			t.Fatalf("Claim(%q) returned the error %v", key, err)
		}
		return e
	}
	complete := func(t *testing.T, x suite, key, fp string, a idempotency.Answer, ttl time.Duration) {
		t.Helper()
		if err := x.s.Complete(x.ctx, idempotency.Completion{Key: key, Fingerprint: fp, Answer: a, TTL: ttl}); err != nil {
			t.Fatalf("Complete(%q) returned the error %v", key, err)
		}
	}
	release := func(t *testing.T, x suite, key string, token idempotency.Token) {
		t.Helper()
		if err := x.s.Release(x.ctx, key, token); err != nil {
			t.Fatalf("Release(%q) returned the error %v", key, err)
		}
	}
	want := func(t *testing.T, e idempotency.Entry, state idempotency.State, fp string) {
		t.Helper()
		if e.State != state || e.Fingerprint != fp {
			t.Fatalf("got State %v and Fingerprint %q, want State %v and Fingerprint %q", e.State, e.Fingerprint, state, fp)
		}
	}
	answer := idempotency.Answer{
		Status:      201,
		ContentType: "application/json",
		Headers:     []idempotency.Header{{Name: "Location", Value: "/payments/1"}, {Name: "Set-Cookie", Value: "a=1"}, {Name: "Set-Cookie", Value: "b=2"}, {Name: "X-Empty", Value: ""}},
		Body:        []byte(`{"id":1}`),
	}
	run := func(name string, f func(t *testing.T, x suite)) {
		t.Run(name, func(t *testing.T) {
			ctx, clk := clockContext(t)
			f(t, suite{s: newStore(t), ctx: ctx, clk: clk})
		})
	}

	run("a key nobody holds is claimed and its fingerprint is empty", func(t *testing.T, x suite) {
		want(t, claim(t, x, "k", "fp1", tok(1), 10*sec), idempotency.Claimed, "")
	})
	run("a key another request holds is running with that request's fingerprint, whatever the caller's", func(t *testing.T, x suite) {
		claim(t, x, "k", "fp1", tok(1), 10*sec)
		x.clk.Advance(sec)
		want(t, claim(t, x, "k", "fp2", tok(2), 10*sec), idempotency.Running, "fp1")
		x.clk.Advance(sec)
		want(t, claim(t, x, "k", "fp1", tok(3), 10*sec), idempotency.Running, "fp1")
	})
	run("a claim that was refused takes nothing, so the first claim still lapses on its own time", func(t *testing.T, x suite) {
		claim(t, x, "k", "fp1", tok(1), 10*sec)
		x.clk.Advance(9 * sec)
		claim(t, x, "k", "fp2", tok(2), time.Hour)
		x.clk.Advance(2 * sec)
		want(t, claim(t, x, "k", "fp3", tok(3), 10*sec), idempotency.Claimed, "")
	})
	run("a claim lapses after InFlight and the key is claimed again", func(t *testing.T, x suite) {
		claim(t, x, "k", "fp1", tok(1), 10*sec)
		x.clk.Advance(10*sec - time.Millisecond)
		want(t, claim(t, x, "k", "fp2", tok(2), 10*sec), idempotency.Running, "fp1")
		x.clk.Advance(2 * time.Millisecond)
		want(t, claim(t, x, "k", "fp2", tok(2), 10*sec), idempotency.Claimed, "")
	})
	run("a completed answer is returned as done with the first request's fingerprint, equal field for field", func(t *testing.T, x suite) {
		claim(t, x, "k", "fp1", tok(1), 10*sec)
		x.clk.Advance(sec)
		complete(t, x, "k", "fp1", answer, time.Hour)
		x.clk.Advance(sec)
		e := claim(t, x, "k", "fp2", tok(2), 10*sec)
		want(t, e, idempotency.Done, "fp1")
		if !reflect.DeepEqual(e.Answer, answer) {
			t.Fatalf("got the answer %+v, want %+v", e.Answer, answer)
		}
	})
	run("an answer is returned again by every later claim until it expires", func(t *testing.T, x suite) {
		claim(t, x, "k", "fp1", tok(1), 10*sec)
		complete(t, x, "k", "fp1", answer, time.Hour)
		for i := range 3 {
			x.clk.Advance(sec)
			want(t, claim(t, x, "k", "fp1", tok(byte(i+2)), 10*sec), idempotency.Done, "fp1")
		}
	})
	run("an answer expires TTL after Complete and the key is claimed again", func(t *testing.T, x suite) {
		claim(t, x, "k", "fp1", tok(1), 10*sec)
		x.clk.Advance(5 * sec)
		complete(t, x, "k", "fp1", answer, time.Hour)
		x.clk.Advance(time.Hour - time.Millisecond)
		want(t, claim(t, x, "k", "fp1", tok(2), 10*sec), idempotency.Done, "fp1")
		x.clk.Advance(2 * time.Millisecond)
		want(t, claim(t, x, "k", "fp2", tok(3), 10*sec), idempotency.Claimed, "")
	})
	run("an answer that was too large to keep is kept as that fact and nothing more", func(t *testing.T, x suite) {
		claim(t, x, "k", "fp1", tok(1), 10*sec)
		complete(t, x, "k", "fp1", idempotency.Answer{TooLarge: true}, time.Hour)
		x.clk.Advance(sec)
		e := claim(t, x, "k", "fp1", tok(2), 10*sec)
		want(t, e, idempotency.Done, "fp1")
		if !e.Answer.TooLarge || e.Answer.Status != 0 || len(e.Answer.Body) != 0 {
			t.Fatalf("got the answer %+v, want one with TooLarge set and nothing else", e.Answer)
		}
	})
	run("Complete keeps an answer whose claim lapsed, so the work that was done is not lost", func(t *testing.T, x suite) {
		claim(t, x, "k", "fp1", tok(1), 10*sec)
		x.clk.Advance(time.Minute)
		complete(t, x, "k", "fp1", answer, time.Hour)
		x.clk.Advance(sec)
		want(t, claim(t, x, "k", "fp1", tok(2), 10*sec), idempotency.Done, "fp1")
	})
	run("Complete keeps an answer for a key that was never claimed", func(t *testing.T, x suite) {
		complete(t, x, "k", "fp1", answer, time.Hour)
		x.clk.Advance(sec)
		want(t, claim(t, x, "k", "fp1", tok(1), 10*sec), idempotency.Done, "fp1")
	})
	run("Complete replaces the claim another request holds, since the work it keeps was done", func(t *testing.T, x suite) {
		claim(t, x, "k", "fp1", tok(1), 10*sec)
		x.clk.Advance(11 * sec)
		want(t, claim(t, x, "k", "fp1", tok(2), 10*sec), idempotency.Claimed, "")
		complete(t, x, "k", "fp1", answer, time.Hour)
		x.clk.Advance(sec)
		want(t, claim(t, x, "k", "fp1", tok(3), 10*sec), idempotency.Done, "fp1")
	})
	run("Release with the claim's token frees it so the next claim of the key is claimed", func(t *testing.T, x suite) {
		claim(t, x, "k", "fp1", tok(1), time.Hour)
		release(t, x, "k", tok(1))
		x.clk.Advance(sec)
		want(t, claim(t, x, "k", "fp2", tok(2), 10*sec), idempotency.Claimed, "")
	})
	run("Release with the token of a claim that lapsed leaves the claim a later request took", func(t *testing.T, x suite) {
		claim(t, x, "k", "fp1", tok(1), 10*sec)
		x.clk.Advance(11 * sec)
		want(t, claim(t, x, "k", "fp1", tok(2), 10*sec), idempotency.Claimed, "")
		release(t, x, "k", tok(1))
		x.clk.Advance(sec)
		want(t, claim(t, x, "k", "fp1", tok(3), 10*sec), idempotency.Running, "fp1")
		release(t, x, "k", tok(2))
		want(t, claim(t, x, "k", "fp1", tok(3), 10*sec), idempotency.Claimed, "")
	})
	run("Release with the token of a claim that never was leaves the claim alone", func(t *testing.T, x suite) {
		claim(t, x, "k", "fp1", tok(1), time.Hour)
		release(t, x, "k", tok(9))
		release(t, x, "k", idempotency.Token{})
		want(t, claim(t, x, "k", "fp2", tok(2), 10*sec), idempotency.Running, "fp1")
	})
	run("Release leaves a kept answer alone", func(t *testing.T, x suite) {
		claim(t, x, "k", "fp1", tok(1), 10*sec)
		complete(t, x, "k", "fp1", answer, time.Hour)
		release(t, x, "k", tok(1))
		x.clk.Advance(sec)
		want(t, claim(t, x, "k", "fp1", tok(2), 10*sec), idempotency.Done, "fp1")
	})
	run("Release of a key nobody holds is not an error", func(t *testing.T, x suite) {
		release(t, x, "never", tok(1))
	})
	run("keys never share a claim or an answer", func(t *testing.T, x suite) {
		claim(t, x, "a", "fa", tok(1), 10*sec)
		want(t, claim(t, x, "b", "fb", tok(2), 10*sec), idempotency.Claimed, "")
		complete(t, x, "a", "fa", answer, time.Hour)
		x.clk.Advance(sec)
		want(t, claim(t, x, "b", "fb", tok(3), 10*sec), idempotency.Running, "fb")
		release(t, x, "a", tok(2))
		want(t, claim(t, x, "b", "fb", tok(3), 10*sec), idempotency.Running, "fb")
		release(t, x, "b", tok(2))
		x.clk.Advance(sec)
		want(t, claim(t, x, "a", "fa", tok(4), 10*sec), idempotency.Done, "fa")
	})
	t.Run("a store option holds on every implementation of its store", func(t *testing.T) {
		idempotencyBoundaries(t, newStore)
	})
	run("of several callers claiming one key at once exactly one is claimed, in every round", func(t *testing.T, x suite) {
		const rounds, callers = 60, 8
		for r := range rounds {
			key := "round-" + strconv.Itoa(r)
			var mu sync.Mutex
			claimed, running := 0, 0
			start := make(chan struct{})
			var wg sync.WaitGroup
			for c := range callers {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					e, err := x.s.Claim(x.ctx, idempotency.Claim{Key: key, Fingerprint: "fp" + strconv.Itoa(c), Token: tok(byte(c + 1)), InFlight: time.Hour})
					if err != nil {
						t.Errorf("Claim returned the error %v", err)
						return
					}
					mu.Lock()
					defer mu.Unlock()
					switch e.State {
					case idempotency.Claimed:
						claimed++
					case idempotency.Running:
						running++
					}
				}()
			}
			close(start)
			wg.Wait()
			if claimed != 1 || running != callers-1 {
				t.Fatalf("round %d: %d callers were claimed and %d running, want 1 and %d", r, claimed, running, callers-1)
			}
		}
	})
}
