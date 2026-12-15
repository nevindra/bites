package jwt

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
)

func TestTheDefaultClientNeverFollowsARedirectFromHTTPSToHTTP(t *testing.T) {
	req := func(u string) *http.Request {
		r, err := http.NewRequest("GET", u, nil)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	for _, tc := range []struct {
		from, to string
		follows  bool
	}{
		{"https://id.example.com/jwks", "https://cdn.example.com/jwks", true},
		{"http://localhost:8080/jwks", "http://127.0.0.1:8081/jwks", true},
		{"http://localhost:8080/jwks", "https://id.example.com/jwks", true},
		{"https://id.example.com/jwks", "http://127.0.0.1/jwks", false},
		{"https://id.example.com/jwks", "http://localhost:8080/jwks", false},
		{"https://id.example.com/jwks", "http://[::1]/jwks", false},
		{"https://id.example.com/jwks", "http://example.com/jwks", false},
		{"http://localhost:8080/jwks", "http://example.com/jwks", false},
	} {
		check := JWKS(tc.from, JWKSOptions{}).(*jwks).client.(*http.Client).CheckRedirect
		if err := check(req(tc.to), []*http.Request{req(tc.from)}); (err == nil) != tc.follows {
			t.Errorf("%s to %s: %v, want followed = %t", tc.from, tc.to, err, tc.follows)
		}
	}
	// A chain that reached https from the loopback does not go back to http either.
	check := JWKS("http://localhost:8080/jwks", JWKSOptions{}).(*jwks).client.(*http.Client).CheckRedirect
	via := []*http.Request{req("http://localhost:8080/jwks"), req("https://id.example.com/jwks")}
	if err := check(req("http://127.0.0.1/jwks"), via); err == nil {
		t.Error("followed a redirect from https back to http")
	}
}

type counting struct{ fetches atomic.Int32 }

func (c *counting) Do(*http.Request) (*http.Response, error) {
	c.fetches.Add(1)
	return &http.Response{StatusCode: http.StatusInternalServerError, Body: io.NopCloser(strings.NewReader(""))}, nil
}

type fixedAt struct {
	bites.Clock
	t time.Time
}

func (c *fixedAt) Now() time.Time { return c.t }

// A lookup reads the set and the last attempt, then takes the lock. A fetch that ended between the
// two makes its refresh one inside MinRefresh, so the refresh reads again once it has the lock
// (specs/jwks-fetch, the plant RefreshRechecks).
func TestARefreshThatGetsTheLockAfterAnotherFetchEndedDoesNotFetchInsideMinRefresh(t *testing.T) {
	d := &counting{}
	c := &fixedAt{t: time.Unix(1_700_000_000, 0)}
	j := JWKS("https://id.example.com/jwks", JWKSOptions{Client: d, Clock: c}).(*jwks)
	j.haveSet, j.fetchedAt = true, c.t.Add(-2*time.Hour) // a stale set
	for range 2 {                                        // two lookups that both read before either had the lock
		j.refreshInBackground(context.Background())
		j.fetching <- struct{}{} // the refresh it started, if any, has ended
		<-j.fetching
	}
	if n := d.fetches.Load(); n != 1 {
		t.Fatalf("%d fetches within MinRefresh, want 1", n)
	}
}
