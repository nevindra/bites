package middleware_test

import (
	"math"
	"net/netip"
	"strconv"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/middleware"
)

// The rows of the boundary table (issue #215) for CORSOptions.MaxAge and
// SecurityHeadersOptions.HSTSMaxAge, each "in whole seconds".

// wholeSeconds is the longest duration that is a whole number of seconds.
const wholeSeconds = time.Duration(math.MaxInt64) / time.Second * time.Second

func refusedOption(f func()) (yes bool) {
	defer func() { yes = recover() != nil }()
	f()
	return false
}

func TestCORSOptionsMaxAgeHoldsAtItAndOnePastIt(t *testing.T) {
	for _, age := range []time.Duration{0, time.Second, 2 * time.Hour, wholeSeconds} {
		t.Run(age.String(), func(t *testing.T) {
			srv := start(t, corsApp(middleware.CORSOptions{Origins: []string{"https://spa.example"}, MaxAge: age}))
			r := srv.Do(from("https://spa.example", "OPTIONS", "/users/7", "Access-Control-Request-Method", "GET"))
			want := ""
			if age > 0 {
				want = strconv.FormatInt(int64(age/time.Second), 10)
			}
			if got := r.Get("access-control-max-age"); got != want {
				t.Fatalf("MaxAge %v: Access-Control-Max-Age is %q, want %q (status %d)", age, got, want, r.Status)
			}
		})
	}
	for _, age := range []time.Duration{-time.Second, time.Second - 1, time.Second + 1, math.MaxInt64} {
		t.Run(age.String()+" is refused", func(t *testing.T) {
			if !refusedOption(func() {
				middleware.CORS(middleware.CORSOptions{Origins: []string{"https://spa.example"}, MaxAge: age})
			}) {
				t.Fatalf("MaxAge %v was accepted", age)
			}
		})
	}
}

func TestSecurityHeadersOptionsHSTSMaxAgeHoldsAtItAndOnePastIt(t *testing.T) {
	const year = 365 * 24 * time.Hour
	behindProxy := func(o *bites.Options) {
		o.TrustedProxies = bites.TrustedProxies{Prefixes: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}}
	}
	for _, m := range []struct{ set, stated time.Duration }{{0, year}, {time.Second, time.Second}, {wholeSeconds, wholeSeconds}} {
		t.Run(m.stated.String(), func(t *testing.T) {
			srv := headersApp(middleware.SecurityHeadersOptions{HSTSMaxAge: m.set}, behindProxy)(t)
			r := srv.Do(bitetest.Request{Method: "GET", Target: "/users/7", Remote: "10.0.0.5:4000", Header: map[string][]string{"X-Forwarded-Proto": {"https"}}})
			if got, want := r.Get("strict-transport-security"), "max-age="+strconv.FormatInt(int64(m.stated/time.Second), 10); got != want {
				t.Fatalf("HSTSMaxAge %v: Strict-Transport-Security is %q, want %q", m.stated, got, want)
			}
		})
	}
	// "HSTSPreload needs ... an HSTSMaxAge of at least a year".
	for _, m := range []struct {
		name    string
		o       middleware.SecurityHeadersOptions
		refused bool
	}{
		{"a second and a nanosecond", middleware.SecurityHeadersOptions{HSTSMaxAge: time.Second + 1}, true},
		{"MaxInt64", middleware.SecurityHeadersOptions{HSTSMaxAge: math.MaxInt64}, true},
		{"preload with a year", middleware.SecurityHeadersOptions{HSTSPreload: true, HSTSIncludeSubdomains: true, HSTSMaxAge: year}, false},
		{"preload with a second under a year", middleware.SecurityHeadersOptions{HSTSPreload: true, HSTSIncludeSubdomains: true, HSTSMaxAge: year - time.Second}, true},
	} {
		t.Run(m.name, func(t *testing.T) {
			if got := refusedOption(func() { middleware.SecurityHeaders(m.o) }); got != m.refused {
				t.Fatalf("refused %v, want %v", got, m.refused)
			}
		})
	}
}
