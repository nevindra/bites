package jwt_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/jwt"
)

func rsJWK(kid string, pub *rsa.PublicKey, extra map[string]any) map[string]any {
	m := map[string]any{"kty": "RSA", "kid": kid, "n": enc.EncodeToString(pub.N.Bytes()), "e": enc.EncodeToString([]byte{1, 0, 1})}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func ecJWK(kid string, pub *ecdsa.PublicKey, extra map[string]any) map[string]any {
	x := make([]byte, 32)
	y := make([]byte, 32)
	pub.X.FillBytes(x)
	pub.Y.FillBytes(y)
	m := map[string]any{"kty": "EC", "crv": "P-256", "kid": kid, "x": enc.EncodeToString(x), "y": enc.EncodeToString(y)}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

// keyServer serves a set the test replaces, and counts requests.
type keyServer struct {
	*httptest.Server
	mu     sync.Mutex
	keys   []map[string]any
	status int
	body   string
	hits   atomic.Int32
}

func newKeyServer(t *testing.T, keys ...map[string]any) *keyServer {
	t.Helper()
	ks := &keyServer{keys: keys, status: 200}
	ks.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ks.hits.Add(1)
		ks.mu.Lock()
		defer ks.mu.Unlock()
		if ks.status != 200 {
			http.Error(w, "no", ks.status)
			return
		}
		if ks.body != "" {
			w.Write([]byte(ks.body))
			return
		}
		keys := ks.keys
		if keys == nil {
			keys = []map[string]any{}
		}
		json.NewEncoder(w).Encode(map[string]any{"keys": keys})
	}))
	t.Cleanup(ks.Close)
	return ks
}

func (s *keyServer) set(status int, body string, keys ...map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status, s.body, s.keys = status, body, keys
}

func TestJWKSFetchesLazilyAndFindsRSAAndECKeys(t *testing.T) {
	rk := rsKey(t)
	ek, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	srv := newKeyServer(t, rsJWK("r", &rk.PublicKey, nil), ecJWK("e", &ek.PublicKey, map[string]any{"use": "sig", "alg": "ES256"}))
	src := jwt.JWKS(srv.URL, jwt.JWKSOptions{})
	if srv.hits.Load() != 0 {
		t.Fatal("fetched before the first lookup")
	}
	v := jwt.New[claims](jwt.Config{AnyAudience: true, Keys: src, Clock: clockAt(base)})
	ctx := context.Background()
	if _, err := v.Verify(ctx, rsSign(t, rk, map[string]any{"alg": "RS256", "kid": "r"}, good(nil))); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Verify(ctx, esSign(t, ek, map[string]any{"alg": "ES256", "kid": "e"}, good(nil))); err != nil {
		t.Fatal(err)
	}
	if n := srv.hits.Load(); n != 1 {
		t.Fatalf("%d fetches, want 1", n)
	}
}

func TestTheDefaultJWKSClientFollowsFiveRedirects(t *testing.T) {
	rk := rsKey(t)
	keys := newKeyServer(t, rsJWK("r", &rk.PublicKey, nil))
	// /n answers a redirect to /n-1, and /0 one to the set: n+1 redirects in all.
	hop := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(r.URL.Path[1:])
		if n == 0 {
			http.Redirect(w, r, keys.URL, http.StatusFound)
			return
		}
		http.Redirect(w, r, "/"+strconv.Itoa(n-1), http.StatusFound)
	}))
	t.Cleanup(hop.Close)
	verify := func(path string) error {
		v := jwt.New[claims](jwt.Config{AnyAudience: true, Keys: jwt.JWKS(hop.URL+path, jwt.JWKSOptions{}), Clock: clockAt(base)})
		_, err := v.Verify(context.Background(), rsSign(t, rk, map[string]any{"alg": "RS256", "kid": "r"}, good(nil)))
		return err
	}
	if err := verify("/4"); err != nil {
		t.Errorf("five redirects: %v", err)
	}
	if err := verify("/5"); err == nil || !strings.Contains(err.Error(), "redirected more than 5 times") {
		t.Errorf("six redirects: %v, want the refusal of more than 5", err)
	}
}

func TestAKeyAddedToTheSetLaterVerifiesAfterARefetch(t *testing.T) {
	a := rsKey(t)
	b := rsKey(t)
	srv := newKeyServer(t, rsJWK("a", &a.PublicKey, nil))
	c := clockAt(base)
	src := jwt.JWKS(srv.URL, jwt.JWKSOptions{Clock: c})
	v := jwt.New[claims](jwt.Config{AnyAudience: true, Keys: src, Clock: c})
	ctx := context.Background()
	if _, err := v.Verify(ctx, rsSign(t, a, map[string]any{"alg": "RS256", "kid": "a"}, good(nil))); err != nil {
		t.Fatal(err)
	}
	srv.set(200, "", rsJWK("a", &a.PublicKey, nil), rsJWK("b", &b.PublicKey, nil))
	tokB := rsSign(t, b, map[string]any{"alg": "RS256", "kid": "b"}, good(nil))
	_, err := v.Verify(ctx, tokB)
	mustErr(t, err, jwt.ErrUnknownKey)
	if srv.hits.Load() != 1 {
		t.Fatal("refetched inside MinRefresh")
	}
	c.t = c.t.Add(2 * time.Minute)
	if _, err := v.Verify(ctx, tokB); err != nil {
		t.Fatal(err)
	}
	if srv.hits.Load() != 2 {
		t.Fatalf("%d fetches, want 2", srv.hits.Load())
	}
}

func TestRandomKidsWithinMinRefreshCauseNoExtraFetch(t *testing.T) {
	a := rsKey(t)
	srv := newKeyServer(t, rsJWK("a", &a.PublicKey, nil))
	c := clockAt(base)
	src := jwt.JWKS(srv.URL, jwt.JWKSOptions{Clock: c})
	for i := 0; i < 50; i++ {
		_, err := src.Key(context.Background(), "kid-"+string(rune('a'+i)))
		if !errors.Is(err, jwt.ErrUnknownKey) {
			t.Fatalf("lookup %d = %v", i, err)
		}
	}
	if n := srv.hits.Load(); n != 1 {
		t.Fatalf("%d fetches, want 1", n)
	}
	c.t = c.t.Add(time.Minute)
	src.Key(context.Background(), "again")
	if n := srv.hits.Load(); n != 2 {
		t.Fatalf("%d fetches after MinRefresh, want 2", n)
	}
}

func TestAFailingServerWithNoCachedSetIsNotAnAnswerOf401(t *testing.T) {
	srv := newKeyServer(t)
	srv.set(500, "")
	c := clockAt(base)
	v := jwt.New[claims](jwt.Config{AnyAudience: true, Keys: jwt.JWKS(srv.URL, jwt.JWKSOptions{Clock: c}), Clock: c})
	tok := hsToken(secret, hs("x"), good(nil))
	for i := 0; i < 3; i++ {
		_, err := v.Verify(context.Background(), tok)
		if err == nil || answers401(err) {
			t.Fatalf("error = %v", err)
		}
	}
	if n := srv.hits.Load(); n != 1 {
		t.Fatalf("%d fetches inside MinRefresh, want 1", n)
	}
	c.t = c.t.Add(time.Minute)
	a := rsKey(t)
	srv.set(200, "", rsJWK("a", &a.PublicKey, nil))
	_, err := v.Verify(context.Background(), tok)
	mustErr(t, err, jwt.ErrUnknownKey)
}

func TestAServerFailureAfterAGoodFetchStillVerifiesCachedKids(t *testing.T) {
	a := rsKey(t)
	srv := newKeyServer(t, rsJWK("a", &a.PublicKey, nil))
	c := bitetest.NewClock() // the refresh behind reads it while the test moves it
	src := jwt.JWKS(srv.URL, jwt.JWKSOptions{Clock: c, MaxAge: time.Hour})
	v := jwt.New[claims](jwt.Config{AnyAudience: true, Keys: src, Clock: c})
	tok := rsSign(t, a, map[string]any{"alg": "RS256", "kid": "a"}, good(map[string]any{"exp": c.Now().Add(time.Hour).Unix()}))
	if _, err := v.Verify(context.Background(), tok); err != nil {
		t.Fatal(err)
	}
	srv.set(500, "")
	c.Advance(2 * time.Hour)
	if _, err := src.Key(context.Background(), "a"); err != nil {
		t.Fatalf("stale set, refetch fails: %v", err)
	}
	waitHits(t, &srv.hits, 2)
	// Waits for the refresh to end, since MinRefresh is counted from there.
	if _, err := src.Key(context.Background(), "zz"); !errors.Is(err, jwt.ErrUnknownKey) {
		t.Fatalf("unknown kid right after the failed refresh = %v, want ErrUnknownKey", err)
	}
	c.Advance(3 * time.Minute)
	_, err := src.Key(context.Background(), "zz")
	if err == nil || answers401(err) {
		t.Fatalf("unknown kid while the server fails = %v, want the fetch error", err)
	}
}

func TestEncryptionKeysSymmetricKeysAndWeakKeysAreSkipped(t *testing.T) {
	good1 := rsKey(t)
	weak, _ := rsa.GenerateKey(rand.Reader, 1024)
	ek, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	srv := newKeyServer(t,
		rsJWK("enc", &good1.PublicKey, map[string]any{"use": "enc"}),
		map[string]any{"kty": "oct", "kid": "sym", "k": enc.EncodeToString(secret)},
		rsJWK("weak", &weak.PublicKey, nil),
		rsJWK("wrongalg", &good1.PublicKey, map[string]any{"alg": "RS512"}),
		ecJWK("ecwrongalg", &ek.PublicKey, map[string]any{"alg": "ES384"}),
		ecJWK("ok", &ek.PublicKey, nil),
	)
	src := jwt.JWKS(srv.URL, jwt.JWKSOptions{Clock: clockAt(base)})
	for _, kid := range []string{"enc", "sym", "weak", "wrongalg", "ecwrongalg"} {
		if _, err := src.Key(context.Background(), kid); !errors.Is(err, jwt.ErrUnknownKey) {
			t.Errorf("%s: error = %v, want ErrUnknownKey", kid, err)
		}
	}
	k, err := src.Key(context.Background(), "ok")
	if err != nil || k.Algorithm() != "ES256" {
		t.Fatalf("ok = %v, %v", k, err)
	}
}

func TestAKeyWithoutKidServesATokenWithoutKidOnlyWhenItIsTheOnlyKey(t *testing.T) {
	a := rsKey(t)
	b := rsKey(t)
	srv := newKeyServer(t, rsJWK("", &a.PublicKey, nil))
	src := jwt.JWKS(srv.URL, jwt.JWKSOptions{Clock: clockAt(base)})
	if _, err := src.Key(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	srv2 := newKeyServer(t, rsJWK("", &a.PublicKey, nil), rsJWK("x", &b.PublicKey, nil))
	src2 := jwt.JWKS(srv2.URL, jwt.JWKSOptions{Clock: clockAt(base)})
	if _, err := src2.Key(context.Background(), ""); !errors.Is(err, jwt.ErrUnknownKey) {
		t.Fatalf("error = %v", err)
	}
}

func TestADuplicateKidKeepsTheFirstKey(t *testing.T) {
	a := rsKey(t)
	b := rsKey(t)
	srv := newKeyServer(t, rsJWK("d", &a.PublicKey, nil), rsJWK("d", &b.PublicKey, nil))
	v := jwt.New[claims](jwt.Config{AnyAudience: true, Keys: jwt.JWKS(srv.URL, jwt.JWKSOptions{Clock: clockAt(base)}), Clock: clockAt(base)})
	h := map[string]any{"alg": "RS256", "kid": "d"}
	if _, err := v.Verify(context.Background(), rsSign(t, a, h, good(nil))); err != nil {
		t.Fatal(err)
	}
	_, err := v.Verify(context.Background(), rsSign(t, b, h, good(nil)))
	mustErr(t, err, jwt.ErrSignature)
}

func TestADocumentOverMaxSizeOrNotAKeySetFails(t *testing.T) {
	a := rsKey(t)
	srv := newKeyServer(t, rsJWK("a", &a.PublicKey, nil))
	src := jwt.JWKS(srv.URL, jwt.JWKSOptions{MaxSize: 100, Clock: clockAt(base)})
	_, err := src.Key(context.Background(), "a")
	if err == nil || errors.Is(err, jwt.ErrUnknownKey) || answers401(err) {
		t.Fatalf("error = %v", err)
	}
	for _, body := range []string{"not json", `{"nokeys":1}`, `[]`} {
		srv.set(200, body)
		src := jwt.JWKS(srv.URL, jwt.JWKSOptions{Clock: clockAt(base)})
		if _, err := src.Key(context.Background(), "a"); err == nil || answers401(err) {
			t.Errorf("%q: error = %v", body, err)
		}
	}
}

func TestAHundredConcurrentLookupsOnAColdSetMakeOneFetch(t *testing.T) {
	a := rsKey(t)
	srv := newKeyServer(t, rsJWK("a", &a.PublicKey, nil))
	v := jwt.New[claims](jwt.Config{AnyAudience: true, Keys: jwt.JWKS(srv.URL, jwt.JWKSOptions{}), Clock: clockAt(base)})
	tok := rsSign(t, a, map[string]any{"alg": "RS256", "kid": "a"}, good(nil))
	var wg sync.WaitGroup
	errs := make(chan error, 100)
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := v.Verify(context.Background(), tok)
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if n := srv.hits.Load(); n != 1 {
		t.Fatalf("%d fetches, want 1", n)
	}
}

func TestJWKSRefusesAMistakeAtRegistration(t *testing.T) {
	for name, f := range map[string]func(){
		"http to a remote host": func() { jwt.JWKS("http://example.com/jwks", jwt.JWKSOptions{}) },
		"not a url":             func() { jwt.JWKS("", jwt.JWKSOptions{}) },
		"ftp":                   func() { jwt.JWKS("ftp://example.com/jwks", jwt.JWKSOptions{}) },
		"negative min refresh":  func() { jwt.JWKS("https://example.com/jwks", jwt.JWKSOptions{MinRefresh: -1}) },
		"negative max age":      func() { jwt.JWKS("https://example.com/jwks", jwt.JWKSOptions{MaxAge: -1}) },
		"negative max size":     func() { jwt.JWKS("https://example.com/jwks", jwt.JWKSOptions{MaxSize: -1}) },
	} {
		msg := recovered(f)
		if !strings.HasPrefix(msg, "jwt.JWKS: ") || !strings.Contains(msg, "jwks_test.go:") {
			t.Errorf("%s: panic = %q", name, msg)
		}
	}
	jwt.JWKS("https://example.com/jwks", jwt.JWKSOptions{})
	jwt.JWKS("http://localhost:8080/jwks", jwt.JWKSOptions{})
	jwt.JWKS("http://[::1]:8080/jwks", jwt.JWKSOptions{})
}

func TestAClientThatLeavesDoesNotCancelTheFetchEveryOtherLookupWaitsFor(t *testing.T) {
	rk := rsKey(t)
	srv := newKeyServer(t, rsJWK("r", &rk.PublicKey, nil))
	v := jwt.New[claims](jwt.Config{AnyAudience: true, Keys: jwt.JWKS(srv.URL, jwt.JWKSOptions{}), Clock: clockAt(base)})
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := v.Verify(gone, rsSign(t, rk, map[string]any{"alg": "RS256", "kid": "r"}, good(nil))); err != nil {
		t.Fatalf("the lookup of a request whose client left: %v", err)
	}
	if _, err := v.Verify(context.Background(), rsSign(t, rk, map[string]any{"alg": "RS256", "kid": "r"}, good(nil))); err != nil || srv.hits.Load() != 1 {
		t.Fatalf("%v after %d fetches", err, srv.hits.Load())
	}
}

// answers401 reports whether err is one a Provider answers 401 for: a bites.HasStatus.
func answers401(err error) bool {
	var hs bites.HasStatus
	return errors.As(err, &hs)
}

// doer is a key set endpoint inside the test: do answers each fetch.
type doer struct {
	hits atomic.Int32
	do   func(n int32, r *http.Request) (*http.Response, error)
}

func (d *doer) Do(r *http.Request) (*http.Response, error) { return d.do(d.hits.Add(1), r) }

func setOf(keys ...map[string]any) *http.Response {
	if keys == nil {
		keys = []map[string]any{}
	}
	b, _ := json.Marshal(map[string]any{"keys": keys})
	return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(b))}
}

func TestALookupWaitingForAnotherLookupsFetchGivesUpWhenItsContextEnds(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	other := rsKey(t)
	d := &doer{do: func(int32, *http.Request) (*http.Response, error) {
		close(started)
		<-release
		return setOf(rsJWK("other", &other.PublicKey, nil)), nil
	}}
	src := jwt.JWKS("https://id.example.com/jwks", jwt.JWKSOptions{Client: d})
	first := make(chan error, 1)
	go func() { _, err := src.Key(context.Background(), "a"); first <- err }()
	<-started

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	second := make(chan error, 1)
	go func() { _, err := src.Key(ctx, "b"); second <- err }()
	select {
	case err := <-second:
		if !errors.Is(err, context.DeadlineExceeded) || answers401(err) {
			t.Errorf("the waiting lookup = %v, want a wrapped DeadlineExceeded that is not a 401", err)
		}
	case <-time.After(2 * time.Second):
		t.Error("the lookup is still waiting 2s after its context ended")
	}
	close(release)
	if err := <-first; !errors.Is(err, jwt.ErrUnknownKey) {
		t.Fatalf("the fetching lookup = %v", err)
	}
}

func TestEveryFetchOfTheKeySetHasADeadlineTheRequestsCancellationDoesNotReach(t *testing.T) {
	rk := rsKey(t)
	type seen struct {
		bounded bool
		err     error
	}
	got := make(chan seen, 2)
	d := &doer{do: func(_ int32, r *http.Request) (*http.Response, error) {
		at, ok := r.Context().Deadline()
		got <- seen{ok && time.Until(at) <= 10*time.Second, r.Context().Err()}
		return setOf(rsJWK("r", &rk.PublicKey, nil)), nil
	}}
	c := bitetest.NewClock() // the refresh behind reads it while the test moves it
	src := jwt.JWKS("https://id.example.com/jwks", jwt.JWKSOptions{Client: d, Clock: c})
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	for _, which := range []string{"the foreground fetch", "the background refresh"} {
		if _, err := src.Key(gone, "r"); err != nil {
			t.Fatal(err)
		}
		if s := <-got; !s.bounded || s.err != nil {
			t.Errorf("%s: deadline within 10s = %t, context error = %v", which, s.bounded, s.err)
		}
		c.Advance(2 * time.Hour) // stale: the next lookup refreshes behind
	}
}

func TestMinRefreshIsCountedFromTheEndOfTheLastFetch(t *testing.T) {
	c := clockAt(base)
	other := rsKey(t)
	d := &doer{do: func(int32, *http.Request) (*http.Response, error) {
		c.t = c.t.Add(2 * time.Minute) // the fetch takes longer than MinRefresh
		return setOf(rsJWK("other", &other.PublicKey, nil)), nil
	}}
	src := jwt.JWKS("https://id.example.com/jwks", jwt.JWKSOptions{Client: d, Clock: c, MinRefresh: time.Minute})
	for _, kid := range []string{"a", "b", "c"} {
		if _, err := src.Key(context.Background(), kid); !errors.Is(err, jwt.ErrUnknownKey) {
			t.Fatal(err)
		}
	}
	if n := d.hits.Load(); n != 1 {
		t.Fatalf("%d fetches for three lookups right after a slow one, want 1", n)
	}
}

// loggedApp is meApp with the app's log in logs.
func loggedApp(t *testing.T, ks jwt.KeySource, c *clk, logs *bytes.Buffer) *bitetest.Client {
	t.Helper()
	app := bites.New(bites.Options{Clock: c, Logger: slog.New(slog.NewTextHandler(logs, nil))})
	v := jwt.New[claims](jwt.Config{AnyAudience: true, Keys: ks, Clock: c})
	app.Provide(func(ctx context.Context, tok bites.BearerCredential) (claims, error) {
		return v.Verify(ctx, string(tok))
	})
	app.Public().Get("/me", func(_ context.Context, in meInput) (claims, error) { return in.Claims, nil })
	return bitetest.New(t, app)
}

func meAs(srv *bitetest.Client, tok string) *bitetest.Response {
	return srv.WithHeader("Authorization", "Bearer "+tok).Do(bitetest.Request{Method: "GET", Target: "/me"})
}

var okpKey = map[string]any{"kty": "OKP", "crv": "Ed25519", "alg": "EdDSA", "kid": "k1", "x": "AAAA"}

func TestAKeySetWithNoUsableKeyIsALogged500ThatNamesWhatWasSkipped(t *testing.T) {
	a := rsKey(t)
	for name, c := range map[string]struct {
		keys []map[string]any
		want []string
	}{
		"empty": {nil, []string{"0 keys, none usable"}},
		"unsupported": {[]map[string]any{
			okpKey,
			rsJWK("k2", &a.PublicKey, map[string]any{"alg": "PS256"}),
			{"kty": "EC", "crv": "P-384", "kid": "k3"},
			rsJWK("k4", &a.PublicKey, map[string]any{"use": "enc"}),
		}, []string{"4 keys, none usable", `k1`, "OKP/EdDSA", `k2`, "RSA/PS256", `k3`, "EC/P-384", `k4`, "enc", "RS256 and ES256"}},
	} {
		t.Run(name, func(t *testing.T) {
			ks := newKeyServer(t, c.keys...)
			var logs bytes.Buffer
			clock := clockAt(base)
			srv := loggedApp(t, jwt.JWKS(ks.URL, jwt.JWKSOptions{Clock: clock}), clock, &logs)
			r := meAs(srv, hsToken(secret, hs("k1"), good(nil)))
			if r.Status != 500 || strings.Contains(r.Text(), "OKP") {
				t.Fatalf("%d %s", r.Status, r.Text())
			}
			for _, want := range c.want {
				if !strings.Contains(logs.String(), want) {
					t.Errorf("the log does not say %q:\n%s", want, &logs)
				}
			}
		})
	}
}

func TestAKeySetThatLosesEveryKeyKeepsTheCachedOne(t *testing.T) {
	a := rsKey(t)
	ks := newKeyServer(t, rsJWK("a", &a.PublicKey, nil))
	clock := clockAt(base)
	var logs bytes.Buffer
	srv := loggedApp(t, jwt.JWKS(ks.URL, jwt.JWKSOptions{Clock: clock}), clock, &logs)
	tok := rsSign(t, a, map[string]any{"alg": "RS256", "kid": "a"}, good(nil))
	meAs(srv, tok).Expect(200)
	for _, body := range []string{`{"keys":[]}`, `{"keys":[{"kty":"oct","kid":"a"}]}`} {
		ks.set(200, body)
		clock.t = clock.t.Add(2 * time.Minute)
		// A kid the set does not hold makes the source fetch, and what it fetches has no key.
		if r := meAs(srv, rsSign(t, a, map[string]any{"alg": "RS256", "kid": "new"}, good(nil))); r.Status != 500 {
			t.Fatalf("%s: a fetch with no usable key answered %d %s", body, r.Status, r.Text())
		}
		meAs(srv, tok).Expect(200)
	}
}

func TestSkippedKeysOfAUsableSetAreWarnedOncePerSet(t *testing.T) {
	a := rsKey(t)
	ks := newKeyServer(t, rsJWK("a", &a.PublicKey, nil), okpKey)
	clock := clockAt(base)
	var logs bytes.Buffer
	srv := loggedApp(t, jwt.JWKS(ks.URL, jwt.JWKSOptions{Clock: clock}), clock, &logs)
	warns := func() int { return strings.Count(logs.String(), "some keys of the key set are skipped") }
	unknown := rsSign(t, a, map[string]any{"alg": "RS256", "kid": "nope"}, good(nil))
	refetch := func() {
		clock.t = clock.t.Add(2 * time.Minute)
		meAs(srv, unknown).Expect(401)
	}
	meAs(srv, rsSign(t, a, map[string]any{"alg": "RS256", "kid": "a"}, good(nil))).Expect(200)
	refetch()
	refetch()
	if warns() != 1 || !strings.Contains(logs.String(), "OKP/EdDSA") {
		t.Fatalf("%d warnings for one set fetched three times:\n%s", warns(), &logs)
	}
	ks.set(200, "", rsJWK("a", &a.PublicKey, nil), okpKey, map[string]any{"kty": "oct", "kid": "sym"})
	refetch()
	if warns() != 2 {
		t.Fatalf("%d warnings after the skipped keys changed:\n%s", warns(), &logs)
	}
	ks.set(200, "", rsJWK("a", &a.PublicKey, nil))
	refetch()
	ks.set(200, "", rsJWK("a", &a.PublicKey, nil), okpKey)
	refetch()
	if warns() != 3 {
		t.Fatalf("%d warnings when skipped keys came back:\n%s", warns(), &logs)
	}
}

func TestAVerifierWithNoClockJudgesExpiryOnTheRequestsClock(t *testing.T) {
	clock := bitetest.NewClock()
	app := bites.New(bites.Options{Clock: clock, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	v := jwt.New[claims](jwt.Config{AnyAudience: true, Keys: jwt.Keys(jwt.HS256("", secret))})
	app.Provide(func(ctx context.Context, tok bites.BearerCredential) (claims, error) {
		return v.Verify(ctx, string(tok))
	})
	app.Public().Get("/me", func(_ context.Context, in meInput) (claims, error) { return in.Claims, nil })
	srv := bitetest.New(t, app)
	tok := hsToken(secret, hs(""), map[string]any{"sub": "ann", "iat": clock.Now().Unix(), "exp": clock.Now().Add(time.Hour).Unix()})
	meAs(srv, tok).Expect(200)
	clock.Advance(2 * time.Hour)
	meAs(srv, tok).Expect(401)
}
