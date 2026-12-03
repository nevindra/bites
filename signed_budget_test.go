package bites

import (
	"net/url"
	"testing"
	"time"
)

// The allocation cost of a signed URL (ADR 0101, a row of ADR 0003): the check allocates nothing
// of its own, so a route behind SignedBy costs what the same route behind any middleware costs.

func TestATypedJSONPOSTBehindSignedByStillAllocatesTwice(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	sg := NewSigner(make32(1), make32(2))
	target, err := sg.Sign("POST", "/users/42", url.Values{"expand": {"true"}, "page": {"3"}}, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	c := memRig(t, func(a *App) { a.Public().Post("/users/{id}", budgetHandler, SignedBy(sg)) })
	got := keepAlive(t, c, post(target, typedBody), "HTTP/1.1 200 OK")
	t.Logf("signed route: %v allocations per request", got)
	if got != 2 {
		t.Errorf("allocs/request = %v, want exactly 2 (ADR 0101: the check allocates nothing)", got)
	}
}

func TestSigningAURLAllocatesTheStringsItReturnsAndNothingElse(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	sg := NewSigner(make32(1))
	q := url.Values{"expand": {"true"}, "page": {"3"}}
	exp := time.Now().Add(time.Hour)
	got := testing.AllocsPerRun(1000, func() { sg.Sign("GET", "/users/42", q, exp) })
	t.Logf("Sign: %v allocations", got)
	if got > 10 {
		t.Errorf("Sign allocs = %v, want at most 10", got)
	}
}

func make32(b byte) []byte {
	k := make([]byte, SignKeyLen)
	for i := range k {
		k[i] = b
	}
	return k
}

func BenchmarkSign(b *testing.B) {
	sg := NewSigner(make32(1))
	q := url.Values{"expand": {"true"}, "page": {"3"}}
	exp := time.Now().Add(time.Hour)
	b.ReportAllocs()
	for b.Loop() {
		sg.Sign("GET", "/users/42", q, exp)
	}
}
