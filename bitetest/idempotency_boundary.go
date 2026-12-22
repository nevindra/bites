package bitetest

import (
	"context"
	"encoding/binary"
	"log/slog"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/idempotency"
)

// The rows of the boundary table (issue #215) that read idempotency.Options and reach the Store:
// each holds at the number and one past it on every implementation TestIdempotencyStore runs.
func idempotencyBoundaries(t *testing.T, newStore func(t *testing.T) idempotency.Store) {
	// Options.MaxAnswer: "the largest answer kept, in bytes, its Content-Type, the names and
	// values of its headers and its body counted together; 64 KiB when zero. ... a duplicate gets
	// a 409".
	for _, m := range []struct {
		name   string
		set    int
		stated int
	}{{"1 KiB", 1 << 10, 1 << 10}, {"the default", 0, 64 << 10}, {"300 KiB", 300 << 10, 300 << 10}} {
		for _, past := range []int{0, 1} {
			name := "MaxAnswer " + m.name + ", an answer at it is replayed"
			if past == 1 {
				name = "MaxAnswer " + m.name + ", an answer one byte past it is not kept"
			}
			t.Run(name, func(t *testing.T) {
				const contentType = "application/json"
				length := m.stated - len(contentType) + past
				app, runs := idempotencyApp(idempotency.Options{Store: newStore(t), MaxAnswer: m.set}, length)
				c := New(t, app)
				first := pay(c, "a")
				first.Expect(200)
				if got := len(first.Header["content-type"][0]) + len(first.Body); got != m.stated+past {
					t.Fatalf("the answer is %d bytes of Content-Type and body, want %d: the row does not test its number", got, m.stated+past)
				}
				second := pay(c, "a")
				if past == 0 {
					second.Expect(200)
					if string(second.Body) != string(first.Body) {
						t.Fatalf("the replay holds %d bytes, not the %d of the first answer", len(second.Body), len(first.Body))
					}
				} else {
					second.Expect(409)
				}
				if n := runs.Load(); n != 1 {
					t.Fatalf("the handler ran %d times, want 1", n)
				}
			})
		}
	}
	// Options.MaxKeyLength: "the longest key accepted, in bytes; 255 when zero, at most 1024".
	for _, m := range []struct{ set, stated int }{{1, 1}, {0, 255}, {1024, 1024}} {
		t.Run("MaxKeyLength "+strconv.Itoa(m.stated)+", a key of that length is kept whole and one byte more is a 400", func(t *testing.T) {
			app, runs := idempotencyApp(idempotency.Options{Store: newStore(t), MaxKeyLength: m.set}, 16)
			c := New(t, app)
			key := strings.Repeat("k", m.stated)
			pay(c, key).Expect(200)
			pay(c, key).Expect(200)
			if n := runs.Load(); n != 1 {
				t.Fatalf("the handler ran %d times for one key sent twice, want 1", n)
			}
			// The last byte of the key is part of it.
			pay(c, key[:len(key)-1]+"j").Expect(200)
			if n := runs.Load(); n != 2 {
				t.Fatalf("the handler ran %d times for two keys that differ in their last byte, want 2", n)
			}
			pay(c, key+"k").Expect(400)
			if n := runs.Load(); n != 2 {
				t.Fatalf("a key past MaxKeyLength ran the handler")
			}
		})
	}
	// Options.TTL and Options.InFlight are what Completion.TTL and Claim.InFlight carry to the
	// Store: "how long an answer is kept" and "how long a claim holds". Neither states a most; the
	// longest row is a century, because modules/redis refuses a time past the year 2255.
	const century = 100 * 365 * 24 * time.Hour
	for _, m := range []struct {
		name string
		d    time.Duration
	}{{"a second", time.Second}, {"24 hours", 24 * time.Hour}, {"100 years", century}} {
		// before is a time inside d, and past whether a move beyond d can be made.
		before, past := m.d-time.Second, true
		if m.d == century {
			before, past = 1000*time.Hour, false
		}
		t.Run("TTL of "+m.name+", an answer is kept that long and no longer", func(t *testing.T) {
			ctx, clk := clockContext(t)
			s := newStore(t)
			claim := func() idempotency.State { return claimState(t, ctx, s, time.Second) }
			if err := s.Complete(ctx, idempotency.Completion{Key: "a", Fingerprint: "f", Answer: idempotency.Answer{Status: 200}, TTL: m.d}); err != nil {
				t.Fatalf("Complete returned the error %v", err)
			}
			clk.Advance(before)
			if got := claim(); got != idempotency.Done {
				t.Fatalf("%v after Complete the State is %v, want Done", before, got)
			}
			if past {
				clk.Advance(2 * time.Second)
				if got := claim(); got != idempotency.Claimed {
					t.Fatalf("a second past the TTL the State is %v, want Claimed", got)
				}
			}
		})
		t.Run("InFlight of "+m.name+", a claim holds that long and no longer", func(t *testing.T) {
			ctx, clk := clockContext(t)
			s := newStore(t)
			if got := claimState(t, ctx, s, m.d); got != idempotency.Claimed {
				t.Fatalf("the first claim is %v, want Claimed", got)
			}
			clk.Advance(before)
			if got := claimState(t, ctx, s, m.d); got != idempotency.Running {
				t.Fatalf("%v after the claim the State is %v, want Running", before, got)
			}
			if past {
				clk.Advance(2 * time.Second)
				if got := claimState(t, ctx, s, m.d); got != idempotency.Claimed {
					t.Fatalf("a second past InFlight the State is %v, want Claimed", got)
				}
			}
		})
	}
}

// claimTokens numbers the claims of claimState.
var claimTokens atomic.Uint64

// claimState claims "a" as a request of its own: a token no claim before it had, since a Store may
// answer the token that holds a claim as it did the first time.
func claimState(t *testing.T, ctx context.Context, s idempotency.Store, inFlight time.Duration) idempotency.State {
	t.Helper()
	var token idempotency.Token
	binary.BigEndian.PutUint64(token[:], claimTokens.Add(1))
	e, err := s.Claim(ctx, idempotency.Claim{Key: "a", Fingerprint: "f", Token: token, InFlight: inFlight})
	if err != nil {
		t.Fatalf("Claim returned the error %v", err)
	}
	return e.State
}

// idempotencyApp serves POST /pay behind idempotency.New(o): each run answers 200 with a JSON
// body of length bytes (at least 8) and is counted.
func idempotencyApp(o idempotency.Options, length int) (*bites.App, *atomic.Int32) {
	app := bites.New(bites.Options{Clock: NewClock(), Logger: slog.New(slog.DiscardHandler)})
	runs := new(atomic.Int32)
	type out struct {
		S string `json:"s"`
	}
	app.Public().Post("/pay", func(context.Context, struct{}) (out, error) {
		runs.Add(1)
		return out{strings.Repeat("x", length-len(`{"s":""}`))}, nil
	}, bites.Use(idempotency.New(o)))
	return app, runs
}

func pay(c *Client, key string) *Response {
	return c.Do(Request{Method: "POST", Target: "/pay", Header: map[string][]string{"Idempotency-Key": {key}}})
}
