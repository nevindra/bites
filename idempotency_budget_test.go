package bites_test

import (
	"context"
	"testing"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/idempotency"
)

// forgetful is an idempotency.Store that claims every key and keeps nothing, so a request sent
// again on one connection runs the whole claim, run and keep path each time.
type forgetful struct{}

func (forgetful) Claim(context.Context, idempotency.Claim) (idempotency.Entry, error) {
	return idempotency.Entry{State: idempotency.Claimed}, nil
}
func (forgetful) Complete(context.Context, idempotency.Completion) error { return nil }
func (forgetful) Release(context.Context, string, idempotency.Token) error {
	return nil
}

// The budget of a typed POST behind bites/idempotency (ADR 0003, ADR 0090). It lives in the root
// because it measures with the root's in-memory rig; the middleware is the package's own.
func TestATypedJSONPOSTBehindIdempotencyCostsWhatTheTableOfADR0003Says(t *testing.T) {
	if bites.RaceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	const key = "Idempotency-Key: 9f1c2a3b-4d5e-4f60-8a7b-0c1d2e3f4a5b\r\n"
	for _, tc := range []struct {
		name, extra string
		mw          bites.Middleware
		want        float64
	}{
		{"no middleware, the route of ADR 0003", "", nil, 2},
		{"idempotency, a request with no key", "", idempotency.New(idempotency.Options{}), 2},
		{"idempotency, a key whose answer is kept: the request sent again, which is a replay", key, idempotency.New(idempotency.Options{}), 22},
		{"idempotency, a key claimed and kept every time (the first request of each key)", key, idempotency.New(idempotency.Options{Store: forgetful{}}), 24},
	} {
		c := bites.BudgetRoute(t, tc.mw)
		got := bites.KeepAlive(t, c, bites.PostWith("/users/42?expand=true&page=3", tc.extra, bites.TypedBody), "HTTP/1.1 200 OK")
		t.Logf("%s: %v allocations per request", tc.name, got)
		if got > tc.want || (tc.want == 2 && got != 2) {
			t.Errorf("%s: allocs/request = %v, want 2 for a request with no key and at most %v otherwise", tc.name, got, tc.want)
		}
	}
}
