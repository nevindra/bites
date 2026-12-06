package bites

import (
	"net/url"
	"testing"
	"time"
)

// The allocation cost of a signed URL (ADR 0101, a row of ADR 0003): the check allocates nothing
// of its own, so a route behind SignedURL costs what the same route behind any middleware costs.

func TestATypedJSONPOSTBehindSignedURLStillAllocatesTwice(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	sg := NewSigner(make32(1), make32(2))
	target, err := sg.sign("POST", "/users/42", url.Values{"expand": {"true"}, "page": {"3"}}, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	c := memRigWith(t, []Option{WithHosts("x")}, func(a *App) { a.Require(SignedURL(sg)).Post("/users/{id}", budgetHandler) })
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
	got := testing.AllocsPerRun(1000, func() { sg.sign("GET", "/users/42", q, exp) })
	t.Logf("sign: %v allocations", got)
	if got > 10 {
		t.Errorf("sign allocs = %v, want at most 10", got)
	}
}

func make32(b byte) Key {
	var k Key
	for i := range k {
		k[i] = b
	}
	return k
}

func BenchmarkSignURL(b *testing.B) {
	sg := NewSigner(make32(1))
	q := url.Values{"expand": {"true"}, "page": {"3"}}
	exp := time.Now().Add(time.Hour)
	b.ReportAllocs()
	for b.Loop() {
		sg.sign("GET", "/users/42", q, exp)
	}
}
