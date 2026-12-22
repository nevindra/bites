package jwt_test

import (
	"context"
	"errors"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/jwt"
	"github.com/nevindra/bites/jwt/jwttest"
)

// The rows of the boundary table (issue #215) for the numbers of Config and JWKSOptions: each
// holds at the number and one past it.

var rowSecret = []byte("0123456789abcdef0123456789abcdef")

type rowClaims struct {
	Pad string `json:"pad"`
}

func rowToken(t *testing.T, exp time.Time, pad int) string {
	t.Helper()
	return jwttest.Token(t, rowSecret, "k", map[string]any{"exp": exp.Unix(), "pad": strings.Repeat("p", pad)})
}

func rowVerifier(cfg jwt.Config) *jwt.Verifier[rowClaims] {
	if cfg.Keys == nil {
		cfg.Keys = jwt.Keys(jwt.HS256("k", rowSecret))
	}
	cfg.AnyAudience = true
	return jwt.New[rowClaims](cfg)
}

// Config.Leeway: "the clock skew allowed for exp, nbf and iat. 30 seconds when zero; New refuses
// a negative one and one over 5 minutes."
func TestConfigLeewayHoldsAtItAndOnePastIt(t *testing.T) {
	for _, m := range []struct{ set, stated time.Duration }{{time.Second, time.Second}, {0, 30 * time.Second}, {5 * time.Minute, 5 * time.Minute}} {
		t.Run("Leeway "+m.stated.String(), func(t *testing.T) {
			clk := bitetest.NewClock()
			v := rowVerifier(jwt.Config{Leeway: m.set, Clock: clk})
			token := rowToken(t, clk.Now(), 0)
			clk.Advance(m.stated - time.Second)
			if _, err := v.Verify(context.Background(), token); err != nil {
				t.Fatalf("a token a second inside Leeway %v returned %v", m.stated, err)
			}
			clk.Advance(time.Second)
			if _, err := v.Verify(context.Background(), token); !errors.Is(err, jwt.ErrExpired) {
				t.Fatalf("a token Leeway %v past its exp returned %v, want ErrExpired", m.stated, err)
			}
		})
	}
	for _, set := range []time.Duration{-1, 5*time.Minute + 1, math.MaxInt64} {
		t.Run("Leeway "+strconv.FormatInt(int64(set), 10)+"ns is refused", func(t *testing.T) {
			if !rowRefused(func() { rowVerifier(jwt.Config{Leeway: set}) }) {
				t.Fatalf("Leeway %v was accepted", set)
			}
		})
	}
}

func rowRefused(f func()) (yes bool) {
	defer func() { yes = recover() != nil }()
	f()
	return false
}

// Config.MaxSize: "the longest token accepted, in bytes. 8192 when zero; New refuses a negative
// one."
func TestConfigMaxSizeHoldsAtItAndOnePastIt(t *testing.T) {
	exp := time.Now().Add(time.Hour)
	verify := func(max int, token string) error {
		_, err := rowVerifier(jwt.Config{MaxSize: max}).Verify(context.Background(), token)
		return err
	}
	small := rowToken(t, exp, 10)
	// The default: the longest pad whose token is within 8192 bytes, and one byte of pad more.
	pad := 5900
	for len(rowToken(t, exp, pad+1)) <= 8192 {
		pad++
	}
	under, over := rowToken(t, exp, pad), rowToken(t, exp, pad+1)
	for _, m := range []struct {
		name  string
		max   int
		token string
		ok    bool
	}{
		{"at a MaxSize of the token's length", len(small), small, true},
		{"one byte past MaxSize", len(small) - 1, small, false},
		{"the longest within the default", 0, under, true},
		{"just past the default", 0, over, false},
		{"under MaxInt64", math.MaxInt, over, true},
	} {
		t.Run(m.name, func(t *testing.T) {
			err := verify(m.max, m.token)
			if (err == nil) != m.ok || (!m.ok && !errors.Is(err, jwt.ErrMalformed)) {
				t.Fatalf("a token of %d bytes with MaxSize %d returned %v", len(m.token), m.max, err)
			}
		})
	}
	if !rowRefused(func() { rowVerifier(jwt.Config{MaxSize: -1}) }) {
		t.Fatal("MaxSize -1 was accepted")
	}
}

// keySet answers every fetch with a key set of exactly size bytes and counts the fetches.
type keySet struct {
	size    int
	fetches int
}

func (k *keySet) Do(*http.Request) (*http.Response, error) {
	k.fetches++
	// The P-256 key of RFC 7515, appendix A.3: a public key, whatever signs with it.
	body := `{"keys":[{"kty":"EC","crv":"P-256","kid":"k","x":"f83OJ3D2xF1Bg8vub9tLe1gHMzV76e8Tus9uPHvRVEU","y":"x_FEzRu9m36HLN_tue659LNpXW6pCyStikYjKIWI5a0"}]}`
	if k.size > len(body) {
		body += strings.Repeat(" ", k.size-len(body))
	}
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func lookup(source jwt.KeySource, kid string) error {
	_, err := source.Key(context.Background(), kid)
	return err
}

// JWKSOptions.MaxSize: "the largest document read, in bytes. 1 MiB when zero." The longest row is
// 1<<62: the read asks for one byte more than MaxSize, which wraps at MaxInt64.
func TestJWKSOptionsMaxSizeHoldsAtItAndOnePastIt(t *testing.T) {
	for _, m := range []struct{ set, stated int64 }{{200, 200}, {0, 1 << 20}, {1 << 62, 1 << 62}} {
		t.Run("MaxSize "+strconv.FormatInt(m.stated, 10), func(t *testing.T) {
			at := int(min(m.stated, 2<<20))
			err := lookup(jwt.JWKS("https://keys.test/jwks", jwt.JWKSOptions{Client: &keySet{size: at}, MaxSize: m.set}), "k")
			if err != nil {
				t.Fatalf("a key set of %d bytes with MaxSize %d returned %v", at, m.stated, err)
			}
			if int64(at) < m.stated {
				return
			}
			err = lookup(jwt.JWKS("https://keys.test/jwks", jwt.JWKSOptions{Client: &keySet{size: at + 1}, MaxSize: m.set}), "k")
			if err == nil || !strings.Contains(err.Error(), "larger than") {
				t.Fatalf("a key set one byte past MaxSize %d returned %v", m.stated, err)
			}
		})
	}
}

// JWKSOptions.MaxAge, "how long a fetched set is used before the next lookup fetches it again. 1
// hour when zero", and MinRefresh, "the shortest time between two fetches. 1 minute when zero. A
// kid the set does not hold causes a fetch only when the last fetch is older than this."
func TestJWKSOptionsMinRefreshAndMaxAgeHoldAtThemAndOnePastThem(t *testing.T) {
	for _, m := range []struct{ set, stated time.Duration }{{time.Second, time.Second}, {0, time.Minute}, {math.MaxInt64, math.MaxInt64}} {
		t.Run("MinRefresh "+m.stated.String(), func(t *testing.T) {
			clk, set := bitetest.NewClock(), &keySet{}
			source := jwt.JWKS("https://keys.test/jwks", jwt.JWKSOptions{Client: set, Clock: clk, MinRefresh: m.set})
			if err := lookup(source, "k"); err != nil {
				t.Fatal(err)
			}
			clk.Advance(min(m.stated-time.Millisecond, 1000*time.Hour))
			if err := lookup(source, "other"); !errors.Is(err, jwt.ErrUnknownKey) || set.fetches != 1 {
				t.Fatalf("an unknown kid inside MinRefresh %v: %d fetches, %v", m.stated, set.fetches, err)
			}
			if m.stated > 1000*time.Hour {
				return
			}
			clk.Advance(time.Millisecond)
			if err := lookup(source, "other"); !errors.Is(err, jwt.ErrUnknownKey) || set.fetches != 2 {
				t.Fatalf("an unknown kid MinRefresh %v after the last fetch: %d fetches, %v", m.stated, set.fetches, err)
			}
		})
	}
	for _, m := range []struct{ set, stated time.Duration }{{time.Minute, time.Minute}, {0, time.Hour}, {math.MaxInt64, math.MaxInt64}} {
		t.Run("MaxAge "+m.stated.String(), func(t *testing.T) {
			clk, set := bitetest.NewClock(), &keySet{}
			source := jwt.JWKS("https://keys.test/jwks", jwt.JWKSOptions{Client: set, Clock: clk, MaxAge: m.set, MinRefresh: time.Millisecond})
			if err := lookup(source, "k"); err != nil {
				t.Fatal(err)
			}
			clk.Advance(min(m.stated-time.Millisecond, 1000*time.Hour))
			if err := lookup(source, "k"); err != nil || set.fetches != 1 {
				t.Fatalf("a set younger than MaxAge %v: %d fetches, %v", m.stated, set.fetches, err)
			}
			if m.stated > 1000*time.Hour {
				return
			}
			clk.Advance(time.Millisecond)
			// The stale set answers and one fetch runs behind it.
			if err := lookup(source, "k"); err != nil {
				t.Fatal(err)
			}
			for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
				// An unknown kid waits for the fetch that runs, so this reads its count after it.
				lookup(source, "other")
				if set.fetches >= 2 {
					return
				}
				if time.Now().After(deadline) {
					t.Fatalf("a set MaxAge %v old was not fetched again", m.stated)
				}
			}
		})
	}
}
