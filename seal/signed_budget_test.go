package seal_test

import (
	"net/url"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/seal"
)

// The allocation cost of a signed URL (ADR 0101, a row of ADR 0003): the check allocates nothing
// of its own, so a route behind SignedURL costs what the same route behind any middleware costs.

func TestATypedJSONPOSTBehindSignedURLStillAllocatesTwice(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	sg := seal.NewSigner(sealKey(1), sealKey(2))
	target, err := seal.SignForTest(sg, "POST", "/users/42", url.Values{"expand": {"true"}, "page": {"3"}}, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	hosts := func(o *bites.Options) { o.Hosts = []string{"x"} }
	c := memRigWith(t, []func(*bites.Options){hosts}, func(a *bites.App) { a.Require(seal.SignedURL(sg)).Post("/users/{id}", budgetHandler) })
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
	sg := seal.NewSigner(sealKey(1))
	q := url.Values{"expand": {"true"}, "page": {"3"}}
	exp := time.Now().Add(time.Hour)
	got := testing.AllocsPerRun(1000, func() { seal.SignForTest(sg, "GET", "/users/42", q, exp) })
	t.Logf("sign: %v allocations", got)
	if got > 10 {
		t.Errorf("sign allocs = %v, want at most 10", got)
	}
}

func BenchmarkSignURL(b *testing.B) {
	sg := seal.NewSigner(sealKey(1))
	q := url.Values{"expand": {"true"}, "page": {"3"}}
	exp := time.Now().Add(time.Hour)
	b.ReportAllocs()
	for b.Loop() {
		seal.SignForTest(sg, "GET", "/users/42", q, exp)
	}
}
