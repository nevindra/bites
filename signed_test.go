package bites_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
)

type signedFileIn struct {
	ID   int64             `path:"id"`
	Name bites.Opt[string] `query:"name"`
}

func signedHandler(_ context.Context, in signedFileIn) (string, error) {
	return fmt.Sprintf("file %d %s", in.ID, in.Name.Or("")), nil
}

// signedApp serves GET /files/{id} behind SignedBy(signer) on the clock the test moves; the Clock
// starts at 2026-01-01 00:00:00 UTC.
func signedApp(t *testing.T, s *bites.Signer, extra ...func(*bites.App)) (*bitetest.Server, *bitetest.Clock) {
	t.Helper()
	clk := bitetest.NewClock()
	app := bites.New(bites.Options{Clock: clk, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

	app.Public().Get("/files/{id}", signedHandler, bites.SignedBy(s))
	app.Public().Post("/files/{id}", signedHandler, bites.SignedBy(s))
	app.Public().Get("/open/{id}", signedHandler)
	for _, f := range extra {
		f(app)
	}
	return bitetest.Start(t, app), clk
}

func signKey(b byte) []byte { return key(b) }

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func mustSign(t *testing.T, s *bites.Signer, method, path string, q url.Values, exp time.Time) string {
	t.Helper()
	u, err := s.Sign(method, path, q, exp)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

var signedAt = time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)

func doSigned(s *bitetest.Server, method, target string) bitetest.Response {
	return s.Do(bitetest.Request{Method: method, Target: target})
}

func TestASignedURLIsAnsweredByTheHandlerBeforeItExpires(t *testing.T) {
	sg := bites.NewSigner(signKey(1))
	srv, clk := signedApp(t, sg)
	u := mustSign(t, sg, "GET", "/files/7", url.Values{"name": {"a b.pdf"}}, signedAt)
	if r := doSigned(srv, "GET", u); r.Status != 200 || !strings.Contains(r.Text(), "file 7 a b.pdf") {
		t.Fatalf("the signed URL %s: %d %s", u, r.Status, r.Text())
	}
	clk.Advance(59 * time.Minute)
	if r := doSigned(srv, "GET", u); r.Status != 200 {
		t.Fatalf("a URL one minute before its expiry: %d %s", r.Status, r.Text())
	}
}

func TestASignedURLPastItsExpiryIsA410AndTheMomentOfExpiryIsPast(t *testing.T) {
	sg := bites.NewSigner(signKey(1))
	srv, clk := signedApp(t, sg)
	u := mustSign(t, sg, "GET", "/files/7", nil, signedAt)
	clk.Advance(time.Hour)
	r := doSigned(srv, "GET", u)
	if r.Status != 410 || !strings.Contains(r.Text(), "expired at 2026-01-01T01:00:00Z") {
		t.Fatalf("a URL at its expiry: %d %s", r.Status, r.Text())
	}
	if ct := r.Header["content-type"]; len(ct) != 1 || !strings.HasPrefix(ct[0], "application/problem+json") {
		t.Fatalf("the 410 is not problem+json: %v", ct)
	}
}

func TestAnExpiredURLWithAForgedSignatureIsA403AndNeverSaysItExpired(t *testing.T) {
	sg := bites.NewSigner(signKey(1))
	srv, clk := signedApp(t, sg)
	clk.Advance(2 * time.Hour)
	r := doSigned(srv, "GET", "/files/7?expires=1767229200&signature="+strings.Repeat("A", 43))
	if r.Status != 403 || strings.Contains(r.Text(), "expired") {
		t.Fatalf("a forged signature on an old expiry: %d %s", r.Status, r.Text())
	}
}

func TestAChangedPartOfASignedURLIsA403(t *testing.T) {
	sg := bites.NewSigner(signKey(1))
	srv, _ := signedApp(t, sg)
	u := mustSign(t, sg, "GET", "/files/7", url.Values{"name": {"a"}}, signedAt)
	path, query, _ := strings.Cut(u, "?")
	exp := queryValue(query, "expires")
	sig := queryValue(query, "signature")
	flip := sig[:len(sig)-1] + map[bool]string{true: "B", false: "A"}[sig[len(sig)-1] == 'A']
	later := fmt.Sprint(signedAt.Unix() + 3600)
	for _, c := range []struct{ name, method, target string }{
		{"another id in the path", "GET", strings.Replace(path, "/7", "/8", 1) + "?" + query},
		{"the same id written another way", "GET", strings.Replace(path, "/7", "/07", 1) + "?" + query},
		{"a changed value", "GET", path + "?" + strings.Replace(query, "name=a", "name=b", 1)},
		{"an added parameter", "GET", u + "&extra=1"},
		{"a removed parameter", "GET", path + "?expires=" + exp + "&signature=" + sig},
		{"a later expiry", "GET", strings.Replace(u, "expires="+exp, "expires="+later, 1)},
		{"a changed signature", "GET", strings.Replace(u, sig, flip, 1)},
		{"a truncated signature", "GET", u[:len(u)-4]},
		{"another method", "POST", u},
		{"a repeated signature", "GET", u + "&signature=" + sig},
		{"a repeated expiry", "GET", u + "&expires=" + exp},
		{"a signature that is not base64url", "GET", strings.Replace(u, sig, strings.Repeat("!", 43), 1)},
		{"an expiry with a sign", "GET", strings.Replace(u, "expires="+exp, "expires=%2B"+exp, 1)},
		{"no signature", "GET", path + "?name=a&expires=" + exp},
		{"no expiry", "GET", path + "?name=a&signature=" + sig},
		{"no query", "GET", path},
	} {
		if r := doSigned(srv, c.method, c.target); r.Status != 403 {
			t.Errorf("%s: %d %s, want 403", c.name, r.Status, r.Text())
		}
	}
}

func queryValue(q, name string) string {
	for _, p := range strings.Split(q, "&") {
		if k, v, _ := strings.Cut(p, "="); k == name {
			return v
		}
	}
	return ""
}

func TestTheOrderOfQueryParametersDoesNotMatterAndTheOrderOfOneKeysValuesDoes(t *testing.T) {
	sg := bites.NewSigner(signKey(1))
	srv, _ := signedApp(t, sg, func(a *bites.App) {
		a.Public().Get("/tags", func(_ context.Context, in struct {
			Tag []string `query:"tag"`
		}) (string, error) {
			return strings.Join(in.Tag, ","), nil
		}, bites.SignedBy(sg))
	})
	u := mustSign(t, sg, "GET", "/tags", url.Values{"tag": {"a", "b"}, "x": {"1"}}, signedAt)
	path, query, _ := strings.Cut(u, "?")
	exp, sig := queryValue(query, "expires"), queryValue(query, "signature")
	reordered := "x=1&signature=" + sig + "&tag=a&tag=b&expires=" + exp
	if r := doSigned(srv, "GET", path+"?"+reordered+"&&"); r.Status != 200 || r.Text() != `"a,b"` {
		t.Fatalf("the pairs in another order: %d %s", r.Status, r.Text())
	}
	swapped := strings.Replace(strings.Replace(query, "tag=a", "tag=@", 1), "tag=b", "tag=a", 1)
	swapped = strings.Replace(swapped, "tag=@", "tag=b", 1)
	if r := doSigned(srv, "GET", path+"?"+swapped); r.Status != 403 {
		t.Fatalf("one key's values swapped: %d %s", r.Status, r.Text())
	}
}

func TestAURLSignedForGETOpensAHEADRequestAndAPOSTSignedURLOpensOnlyAPOST(t *testing.T) {
	sg := bites.NewSigner(signKey(1))
	srv, _ := signedApp(t, sg)
	get := mustSign(t, sg, "GET", "/files/7", nil, signedAt)
	if r := doSigned(srv, "HEAD", get); r.Status != 200 {
		t.Errorf("HEAD with a URL signed for GET: %d", r.Status)
	}
	post := mustSign(t, sg, "POST", "/files/7", nil, signedAt)
	if r := doSigned(srv, "POST", post); r.Status != 200 {
		t.Errorf("POST with a URL signed for POST: %d %s", r.Status, r.Text())
	}
	if r := doSigned(srv, "GET", post); r.Status != 403 {
		t.Errorf("GET with a URL signed for POST: %d", r.Status)
	}
}

func TestAKeyAddedBeforeTheOldOneSignsNewURLsAndKeepsTheOldOnesGoodUntilItIsDropped(t *testing.T) {
	old := bites.NewSigner(signKey(1))
	oldURL := mustSign(t, old, "GET", "/files/7", nil, signedAt)
	rotated := bites.NewSigner(signKey(2), signKey(1))
	srv, _ := signedApp(t, rotated)
	if r := doSigned(srv, "GET", oldURL); r.Status != 200 {
		t.Errorf("a URL signed by the old key, after rotation: %d %s", r.Status, r.Text())
	}
	if r := doSigned(srv, "GET", mustSign(t, rotated, "GET", "/files/7", nil, signedAt)); r.Status != 200 {
		t.Errorf("a URL signed by the new key: %d", r.Status)
	}
	dropped := bites.NewSigner(signKey(2))
	srv2, _ := signedApp(t, dropped)
	if r := doSigned(srv2, "GET", oldURL); r.Status != 403 {
		t.Errorf("a URL of a key that was dropped: %d", r.Status)
	}
}

func TestARouteNotGivenSignedByTakesNoSignatureAndASignedRouteWithRejectUnknownQueryKeysStillTakesTheTwoParameters(t *testing.T) {
	sg := bites.NewSigner(signKey(1))
	srv, _ := signedApp(t, sg, func(a *bites.App) {
		a.Public().Get("/strict/{id}", signedHandler, bites.SignedBy(sg), bites.RejectUnknownQueryKeys())
		a.Public().Get("/bare", func(context.Context, Empty) (string, error) { return "bare", nil }, bites.SignedBy(sg), bites.RejectUnknownQueryKeys())
	})
	if r := doSigned(srv, "GET", "/open/7"); r.Status != 200 {
		t.Errorf("an unsigned route: %d", r.Status)
	}
	u := mustSign(t, sg, "GET", "/strict/7", url.Values{"name": {"x"}}, signedAt)
	if r := doSigned(srv, "GET", u); r.Status != 200 {
		t.Errorf("a signed URL on a route that rejects unknown keys: %d %s", r.Status, r.Text())
	}
	b := mustSign(t, sg, "GET", "/bare", nil, signedAt)
	if r := doSigned(srv, "GET", b); r.Status != 200 {
		t.Errorf("a signed URL on a route with no Query section that rejects unknown keys: %d %s", r.Status, r.Text())
	}
	extra := mustSign(t, sg, "GET", "/strict/7", url.Values{"other": {"x"}}, signedAt)
	if r := doSigned(srv, "GET", extra); r.Status != 400 || !strings.Contains(r.Text(), "query.other") {
		t.Errorf("a signed key the route does not name: %d %s", r.Status, r.Text())
	}
}

func TestSignedByChecksBeforeTheInputIsDecodedSoABadInputOfAnUnsignedURLIsA403(t *testing.T) {
	sg := bites.NewSigner(signKey(1))
	srv, _ := signedApp(t, sg)
	if r := doSigned(srv, "GET", "/files/not-a-number"); r.Status != 403 {
		t.Fatalf("an unsigned URL with a bad path parameter: %d %s", r.Status, r.Text())
	}
	if r := doSigned(srv, "GET", mustSign(t, sg, "GET", "/files/not-a-number", nil, signedAt)); r.Status != 400 {
		t.Fatalf("a signed URL with a bad path parameter: %d %s", r.Status, r.Text())
	}
}

func TestSignedByOnEveryRouteOfAGroupChecksEachOfThem(t *testing.T) {
	sg := bites.NewSigner(signKey(1))
	srv, _ := signedApp(t, sg, func(a *bites.App) {
		g := a.Public().Group("/dl")
		g.Get("/one", func(context.Context, Empty) (string, error) { return "1", nil }, bites.SignedBy(sg))
		g.Get("/two", func(context.Context, Empty) (string, error) { return "2", nil }, bites.SignedBy(sg))
	})
	for _, p := range []string{"/dl/one", "/dl/two"} {
		if r := doSigned(srv, "GET", p); r.Status != 403 {
			t.Errorf("%s unsigned: %d", p, r.Status)
		}
		if r := doSigned(srv, "GET", mustSign(t, sg, "GET", p, nil, signedAt)); r.Status != 200 {
			t.Errorf("%s signed: %d", p, r.Status)
		}
	}
}

func TestSignedByOnAWebSocketHandshakeChecksTheURLToo(t *testing.T) {
	sg := bites.NewSigner(signKey(1))
	srv, _ := signedApp(t, sg, func(a *bites.App) {
		a.Public().WebSocket("/ws", wsOK, bites.SignedBy(sg))
	})
	if r := doSigned(srv, "GET", "/ws"); r.Status != 403 {
		t.Fatalf("an unsigned handshake: %d %s", r.Status, r.Text())
	}
}

func TestSignRefusesWhatCannotBeSignedNamingWhatToChange(t *testing.T) {
	sg := bites.NewSigner(signKey(1))
	ok := signedAt
	for _, c := range []struct {
		name, method, path string
		q                  url.Values
		exp                time.Time
		want               string
	}{
		{"a zero expiry", "GET", "/a", nil, time.Time{}, "a signed URL never lasts for ever"},
		{"an expiry before 1970", "GET", "/a", nil, time.Unix(-5, 0), "a signed URL never lasts for ever"},
		{"HEAD", "HEAD", "/a", nil, ok, `sign "GET"`},
		{"a method in lower case", "get", "/a", nil, ok, "upper case"},
		{"a path with no slash", "GET", "a", nil, ok, "must start with a slash"},
		{"a path with a query", "GET", "/a?b=1", nil, ok, "must start with a slash"},
		{"a path with a space", "GET", "/a b", nil, ok, "percent-encode"},
		{"a path with a bad escape", "GET", "/a%2", nil, ok, "percent-encode"},
		{"a query with expires", "GET", "/a", url.Values{"expires": {"1"}}, ok, `"expires"`},
		{"a query with signature", "GET", "/a", url.Values{"signature": {"x"}}, ok, `"signature"`},
	} {
		if u, err := sg.Sign(c.method, c.path, c.q, c.exp); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: Sign = %q, %v; want an error holding %q", c.name, u, err, c.want)
		}
	}
	var zero bites.Signer
	if _, err := zero.Sign("GET", "/a", nil, ok); err == nil || !strings.Contains(err.Error(), "NewSigner") {
		t.Errorf("the zero Signer: %v", err)
	}
}

func TestTheSignatureIsHMACSHA256OfTheMethodPathAndCanonicalQueryWithAKeyDerivedFromTheKey(t *testing.T) {
	k := signKey(9)
	sg := bites.NewSigner(k)
	u := mustSign(t, sg, "GET", "/files/7", url.Values{"b": {"2"}, "a": {"1"}}, signedAt)
	h := hmac.New(sha256.New, k)
	h.Write([]byte("bites/signed-url/v1"))
	m := hmac.New(sha256.New, h.Sum(nil))
	fmt.Fprintf(m, "GET\n/files/7\na=1&b=2&expires=%d", signedAt.Unix())
	want := fmt.Sprintf("/files/7?a=1&b=2&expires=%d&signature=%s", signedAt.Unix(), b64(m.Sum(nil)))
	if u != want {
		t.Fatalf("Sign = %s\nwant   %s", u, want)
	}
}

func TestNewSignerRefusesWhatCannotSign(t *testing.T) {
	for _, c := range []struct {
		name string
		keys [][]byte
		want string
	}{
		{"no key", nil, "NewSigner: no key is given"},
		{"a short key", [][]byte{signKey(1)[:16]}, "NewSigner: key 1 is 16 bytes"},
		{"zeros", [][]byte{make([]byte, 32)}, "NewSigner: key 1 is all zeros"},
		{"a repeated key", [][]byte{signKey(1), signKey(2), signKey(1)}, "NewSigner: key 3 is the same key as key 1"},
	} {
		func() {
			defer func() {
				if got := fmt.Sprint(recover()); !strings.Contains(got, c.want) {
					t.Errorf("%s: recovered %q, want %q", c.name, got, c.want)
				}
			}()
			bites.NewSigner(c.keys...)
		}()
	}
}

func TestTheDocumentStatesTheTwoParametersAsRequiredAnd403And410OnASignedRoute(t *testing.T) {
	sg := bites.NewSigner(signKey(1))
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

	app.Public().Get("/files/{id}", signedHandler, bites.SignedBy(sg))
	app.Public().Get("/open/{id}", signedHandler)
	app.Public().OpenAPI("/openapi.json", bites.Info{Title: "Files", Version: "1"})
	srv := bitetest.Start(t, app)
	body := srv.Do(bitetest.Request{Method: "GET", Target: "/openapi.json"}).Text()
	signed, open, _ := strings.Cut(body, `"/open/{id}"`)
	for _, want := range []string{`"name":"expires"`, `"name":"signature"`, `"403"`, `"410"`} {
		if !strings.Contains(strings.ReplaceAll(signed, " ", ""), want) {
			t.Errorf("the signed route's operation lacks %s", want)
		}
		if strings.Contains(strings.ReplaceAll(open, " ", ""), want) && want != `"403"` {
			t.Errorf("the plain route states %s", want)
		}
	}
}

func TestAnErrorStatusForAStatusTheSignedCheckAnswersIsRefused(t *testing.T) {
	type blocked struct{ Why string }
	defer func() {
		if got := fmt.Sprint(recover()); !strings.Contains(got, "ErrorStatus[blocked](403): the framework already answers 403 on this route") {
			t.Errorf("recovered %q", got)
		}
	}()
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

	app.Public().Get("/files/{id}", signedHandler, bites.SignedBy(bites.NewSigner(signKey(1))), bites.ErrorStatus[blocked](403))
	app.Public().OpenAPI("/openapi.json", bites.Info{Title: "Files", Version: "1"})
	checked(app)
}
