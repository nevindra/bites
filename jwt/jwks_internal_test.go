package jwt

import (
	"net/http"
	"testing"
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
