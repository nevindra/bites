package seal_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/seal"
)

type signedFileIn struct {
	ID   int64             `path:"id"`
	Name bites.Opt[string] `query:"name"`
}

func signedHandler(_ context.Context, in signedFileIn) (string, error) {
	return fmt.Sprintf("file %d %s", in.ID, in.Name.Or("")), nil
}

// signedRoutes are the Routes of signedApp, to sign links with.
type signedRoutes struct {
	get  bites.Route[signedFileIn]
	post bites.Route[signedFileIn]
}

// signedApp serves GET and POST /files/{id} behind SignedURL(signer) on the clock the test moves,
// and /open/{id} behind nothing; the Clock starts at 2026-01-01 00:00:00 UTC.
func signedApp(t *testing.T, s *seal.Signer, extra ...func(*bites.App)) (*bitetest.Client, *bitetest.Clock, *signedRoutes) {
	t.Helper()
	clk := bitetest.NewClock()
	app := bites.New(bites.Options{Clock: clk, Hosts: []string{"test"}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	rs := &signedRoutes{}
	signed := app.Require(seal.SignedURL(s))
	rs.get = signed.Get("/files/{id}", signedHandler)
	rs.post = signed.Post("/files/{id}", signedHandler)
	app.Public().Get("/open/{id}", signedHandler)
	for _, f := range extra {
		f(app)
	}
	return bitetest.New(t, app), clk, rs
}

// keyOf is a fixed Key whose bytes are all b.
func keyOf(b byte) bites.Key {
	var k bites.Key
	for i := range k {
		k[i] = b
	}
	return k
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func mustSignURL[In any](t *testing.T, s *seal.Signer, r bites.Route[In], in In, exp time.Time) string {
	t.Helper()
	u, err := s.SignURL(r, in, exp)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

var signedAt = time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)

func doSigned(s *bitetest.Client, method, target string) *bitetest.Response {
	return s.Do(bitetest.Request{Method: method, Target: target})
}

func TestASignedURLIsAnsweredByTheHandlerBeforeItExpires(t *testing.T) {
	sg := seal.NewSigner(keyOf(1))
	srv, clk, rs := signedApp(t, sg)
	u := mustSignURL(t, sg, rs.get, signedFileIn{ID: 7, Name: bites.Some("a b.pdf")}, signedAt)
	if r := doSigned(srv, "GET", u); r.Status != 200 || !strings.Contains(r.Text(), "file 7 a b.pdf") {
		t.Fatalf("the signed URL %s: %d %s", u, r.Status, r.Text())
	}
	clk.Advance(59 * time.Minute)
	if r := doSigned(srv, "GET", u); r.Status != 200 {
		t.Fatalf("a URL one minute before its expiry: %d %s", r.Status, r.Text())
	}
}

func TestASignedURLPastItsExpiryIsA403ThatSaysWhenItExpired(t *testing.T) {
	sg := seal.NewSigner(keyOf(1))
	srv, clk, rs := signedApp(t, sg)
	u := mustSignURL(t, sg, rs.get, signedFileIn{ID: 7}, signedAt)
	clk.Advance(time.Hour)
	r := doSigned(srv, "GET", u)
	if r.Status != 403 || !strings.Contains(r.Text(), "expired at 2026-01-01T01:00:00Z") {
		t.Fatalf("a URL at its expiry: %d %s", r.Status, r.Text())
	}
	if ct := r.Header["content-type"]; len(ct) != 1 || !strings.HasPrefix(ct[0], "application/problem+json") {
		t.Fatalf("the 403 is not problem+json: %v", ct)
	}
}

func TestAnExpiredURLWithAForgedSignatureIsA403AndNeverSaysItExpired(t *testing.T) {
	sg := seal.NewSigner(keyOf(1))
	srv, clk, _ := signedApp(t, sg)
	clk.Advance(2 * time.Hour)
	r := doSigned(srv, "GET", "/files/7?expires=1767229200&signature="+strings.Repeat("A", 43))
	if r.Status != 403 || strings.Contains(r.Text(), "expired") {
		t.Fatalf("a forged signature on an old expiry: %d %s", r.Status, r.Text())
	}
}

func TestAChangedPartOfASignedURLIsA403AndAURLWithNoSignatureAtAllIsA401(t *testing.T) {
	sg := seal.NewSigner(keyOf(1))
	srv, _, rs := signedApp(t, sg)
	u := mustSignURL(t, sg, rs.get, signedFileIn{ID: 7, Name: bites.Some("a")}, signedAt)
	path, query, _ := strings.Cut(u, "?")
	exp := queryValue(query, "expires")
	sig := queryValue(query, "signature")
	flip := sig[:len(sig)-1] + map[bool]string{true: "B", false: "A"}[sig[len(sig)-1] == 'A']
	later := fmt.Sprint(signedAt.Unix() + 3600)
	for _, c := range []struct {
		name, method, target string
		status               int
	}{
		{"another id in the path", "GET", strings.Replace(path, "/7", "/8", 1) + "?" + query, 403},
		{"the same id written another way", "GET", strings.Replace(path, "/7", "/07", 1) + "?" + query, 403},
		{"a changed value", "GET", path + "?" + strings.Replace(query, "name=a", "name=b", 1), 403},
		{"an added parameter", "GET", u + "&extra=1", 403},
		{"a removed parameter", "GET", path + "?expires=" + exp + "&signature=" + sig, 403},
		{"a later expiry", "GET", strings.Replace(u, "expires="+exp, "expires="+later, 1), 403},
		{"a changed signature", "GET", strings.Replace(u, sig, flip, 1), 403},
		{"a truncated signature", "GET", u[:len(u)-4], 403},
		{"another method", "POST", u, 403},
		{"a repeated signature", "GET", u + "&signature=" + sig, 403},
		{"a repeated expiry", "GET", u + "&expires=" + exp, 403},
		{"a signature that is not base64url", "GET", strings.Replace(u, sig, strings.Repeat("!", 43), 1), 403},
		{"an expiry with a sign", "GET", strings.Replace(u, "expires="+exp, "expires=%2B"+exp, 1), 403},
		{"a signature and no expiry", "GET", path + "?name=a&signature=" + sig, 403},
		{"an expiry and no signature", "GET", path + "?name=a&expires=" + exp, 403},
		{"no query", "GET", path, 401},
	} {
		if r := doSigned(srv, c.method, c.target); r.Status != c.status {
			t.Errorf("%s: %d %s, want %d", c.name, r.Status, r.Text(), c.status)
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
	sg := seal.NewSigner(keyOf(1))
	type tagsIn struct {
		Tag []string          `query:"tag"`
		X   bites.Opt[string] `query:"x"`
	}
	var tags bites.Route[tagsIn]
	srv, _, _ := signedApp(t, sg, func(a *bites.App) {
		tags = a.Require(seal.SignedURL(sg)).Get("/tags", func(_ context.Context, in tagsIn) (string, error) {
			return strings.Join(in.Tag, ","), nil
		})
	})
	u := mustSignURL(t, sg, tags, tagsIn{Tag: []string{"a", "b"}, X: bites.Some("1")}, signedAt)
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
	sg := seal.NewSigner(keyOf(1))
	srv, _, rs := signedApp(t, sg)
	get := mustSignURL(t, sg, rs.get, signedFileIn{ID: 7}, signedAt)
	if r := doSigned(srv, "HEAD", get); r.Status != 200 {
		t.Errorf("HEAD with a URL signed for GET: %d", r.Status)
	}
	post := mustSignURL(t, sg, rs.post, signedFileIn{ID: 7}, signedAt)
	if r := doSigned(srv, "POST", post); r.Status != 200 {
		t.Errorf("POST with a URL signed for POST: %d %s", r.Status, r.Text())
	}
	if r := doSigned(srv, "GET", post); r.Status != 403 {
		t.Errorf("GET with a URL signed for POST: %d", r.Status)
	}
}

func TestAKeyAddedBeforeTheOldOneSignsNewURLsAndKeepsTheOldOnesGoodUntilItIsDropped(t *testing.T) {
	old := seal.NewSigner(keyOf(1))
	_, _, oldRoutes := signedApp(t, old)
	oldURL := mustSignURL(t, old, oldRoutes.get, signedFileIn{ID: 7}, signedAt)
	rotated := seal.NewSigner(keyOf(2), keyOf(1))
	srv, _, rs := signedApp(t, rotated)
	if r := doSigned(srv, "GET", oldURL); r.Status != 200 {
		t.Errorf("a URL signed by the old key, after rotation: %d %s", r.Status, r.Text())
	}
	if r := doSigned(srv, "GET", mustSignURL(t, rotated, rs.get, signedFileIn{ID: 7}, signedAt)); r.Status != 200 {
		t.Errorf("a URL signed by the new key: %d", r.Status)
	}
	dropped := seal.NewSigner(keyOf(2))
	srv2, _, _ := signedApp(t, dropped)
	if r := doSigned(srv2, "GET", oldURL); r.Status != 403 {
		t.Errorf("a URL of a key that was dropped: %d", r.Status)
	}
}

func TestARouteBehindNoSignedURLTakesNoSignatureAndASignedRouteWithRejectUnknownQueryKeysStillTakesTheTwoParameters(t *testing.T) {
	sg := seal.NewSigner(keyOf(1))
	var strict bites.Route[signedFileIn]
	var bare bites.Route[Empty]
	srv, _, _ := signedApp(t, sg, func(a *bites.App) {
		signed := a.Require(seal.SignedURL(sg))
		strict = signed.Get("/strict/{id}", signedHandler, bites.RejectUnknownQueryKeys())
		bare = signed.Get("/bare", func(context.Context, Empty) (string, error) { return "bare", nil }, bites.RejectUnknownQueryKeys())
	})
	if r := doSigned(srv, "GET", "/open/7"); r.Status != 200 {
		t.Errorf("an unsigned route: %d", r.Status)
	}
	u := mustSignURL(t, sg, strict, signedFileIn{ID: 7, Name: bites.Some("x")}, signedAt)
	if r := doSigned(srv, "GET", u); r.Status != 200 {
		t.Errorf("a signed URL on a route that rejects unknown keys: %d %s", r.Status, r.Text())
	}
	b := mustSignURL(t, sg, bare, Empty{}, signedAt)
	if r := doSigned(srv, "GET", b); r.Status != 200 {
		t.Errorf("a signed URL on a route with no query field that rejects unknown keys: %d %s", r.Status, r.Text())
	}
	extra := mustSignURL(t, sg, strict, signedFileIn{ID: 7}, signedAt)
	path, query, _ := strings.Cut(extra, "?")
	u = path + "?other=x&" + query
	// The extra key is not signed: the signature no longer matches.
	if r := doSigned(srv, "GET", u); r.Status != 403 {
		t.Errorf("a key added to a signed URL: %d %s", r.Status, r.Text())
	}
}

func TestSignedURLChecksBeforeTheInputIsDecodedSoABadInputOfAnUnsignedURLIsA401(t *testing.T) {
	sg := seal.NewSigner(keyOf(1))
	srv, _, rs := signedApp(t, sg)
	if r := doSigned(srv, "GET", "/files/not-a-number"); r.Status != 401 {
		t.Fatalf("an unsigned URL with a bad path parameter: %d %s", r.Status, r.Text())
	}
	u := mustSignURL(t, sg, rs.get, signedFileIn{ID: 7}, signedAt)
	bad := strings.Replace(u, "/7", "/not-a-number", 1)
	if r := doSigned(srv, "GET", bad); r.Status != 403 {
		t.Fatalf("a URL with a bad path parameter and a signature for another: %d %s", r.Status, r.Text())
	}
}

func TestSignedURLOnARouterChecksEveryRouteOfIt(t *testing.T) {
	sg := seal.NewSigner(keyOf(1))
	var one, two bites.Route[Empty]
	srv, _, _ := signedApp(t, sg, func(a *bites.App) {
		g := a.Require(seal.SignedURL(sg)).Group("/dl")
		one = g.Get("/one", func(context.Context, Empty) (string, error) { return "1", nil })
		two = g.Get("/two", func(context.Context, Empty) (string, error) { return "2", nil })
	})
	for p, r := range map[string]bites.Route[Empty]{"/dl/one": one, "/dl/two": two} {
		if got := doSigned(srv, "GET", p); got.Status != 401 {
			t.Errorf("%s unsigned: %d", p, got.Status)
		}
		if got := doSigned(srv, "GET", mustSignURL(t, sg, r, Empty{}, signedAt)); got.Status != 200 {
			t.Errorf("%s signed: %d", p, got.Status)
		}
	}
}

func TestSignedURLOnAWebSocketHandshakeChecksTheURLToo(t *testing.T) {
	sg := seal.NewSigner(keyOf(1))
	srv, _, _ := signedApp(t, sg, func(a *bites.App) {
		a.Require(seal.SignedURL(sg)).WebSocket("/ws", wsOK)
	})
	if w, r := srv.TryDial("/ws"); w != nil || r.Status != 401 {
		t.Fatalf("an unsigned handshake: %v %d %s", w != nil, r.Status, r.Text())
	}
}

func TestSignURLRefusesWhatCannotBeSignedNamingWhatToChange(t *testing.T) {
	sg := seal.NewSigner(keyOf(1))
	_, _, rs := signedApp(t, sg)
	other := seal.NewSigner(keyOf(2))
	for _, c := range []struct {
		name string
		s    *seal.Signer
		exp  time.Time
		want string
	}{
		{"a zero expiry", sg, time.Time{}, "a signed URL never lasts for ever"},
		{"an expiry before 1970", sg, time.Unix(-5, 0), "a signed URL never lasts for ever"},
		{"another Signer than the route's", other, signedAt, "another Signer"},
	} {
		if u, err := c.s.SignURL(rs.get, signedFileIn{ID: 7}, c.exp); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: SignURL = %q, %v; want an error holding %q", c.name, u, err, c.want)
		}
	}
	var zero seal.Signer
	if _, err := zero.SignURL(rs.get, signedFileIn{ID: 7}, signedAt); err == nil || !strings.Contains(err.Error(), "NewSigner") {
		t.Errorf("the zero Signer: %v", err)
	}
}

func TestSignURLOfARouteNotBehindSignedURLIsRefusedBecauseASignatureNothingChecksProtectsNothing(t *testing.T) {
	sg := seal.NewSigner(keyOf(1))
	var open bites.Route[signedFileIn]
	signedApp(t, sg, func(a *bites.App) { open = a.Public().Get("/plain/{id}", signedHandler) })
	if u, err := sg.SignURL(open, signedFileIn{ID: 7}, signedAt); err == nil || !strings.Contains(err.Error(), "not behind SignedURL") {
		t.Fatalf("SignURL = %q, %v", u, err)
	}
}

func TestTheSignatureIsHMACSHA256OfTheMethodPathAndCanonicalQueryWithAKeyDerivedFromTheKey(t *testing.T) {
	k := keyOf(9)
	sg := seal.NewSigner(k)
	type abIn struct {
		ID int64 `path:"id"`
		B  int   `query:"b"`
		A  int   `query:"a"`
	}
	var route bites.Route[abIn]
	signedApp(t, sg, func(a *bites.App) {
		route = a.Require(seal.SignedURL(sg)).Get("/ab/{id}", func(context.Context, abIn) (string, error) { return "", nil })
	})
	u := mustSignURL(t, sg, route, abIn{ID: 7, B: 2, A: 1}, signedAt)
	h := hmac.New(sha256.New, k[:])
	h.Write([]byte("bites/signed-url/v1"))
	m := hmac.New(sha256.New, h.Sum(nil))
	fmt.Fprintf(m, "GET\n/ab/7\na=1&b=2&expires=%d", signedAt.Unix())
	want := fmt.Sprintf("/ab/7?a=1&b=2&expires=%d&signature=%s", signedAt.Unix(), b64(m.Sum(nil)))
	if u != want {
		t.Fatalf("SignURL = %s\nwant      %s", u, want)
	}
}

func TestNewSignerRefusesWhatCannotSign(t *testing.T) {
	for _, c := range []struct {
		name string
		keys []bites.Key
		want string
	}{
		{"no key", nil, "NewSigner: no key is given"},
		{"zeros", []bites.Key{{}}, "NewSigner: key 1 is all zeros"},
		{"a repeated key", []bites.Key{keyOf(1), keyOf(2), keyOf(1)}, "NewSigner: key 3 is the same key as key 1"},
	} {
		func() {
			defer func() {
				if got := fmt.Sprint(recover()); !strings.Contains(got, c.want) {
					t.Errorf("%s: recovered %q, want %q", c.name, got, c.want)
				}
			}()
			seal.NewSigner(c.keys...)
		}()
	}
}

func TestTheDocumentStatesTheTwoParametersAsRequiredAnd401And403OnASignedRouteAndAsOptionalBesideAToken(t *testing.T) {
	sg := seal.NewSigner(keyOf(1))
	app := bites.New(bites.Options{Hosts: []string{"test"}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	app.Require(seal.SignedURL(sg)).Get("/files/{id}", signedHandler)
	app.Require(bites.AnyOf(seal.SignedURL(sg), bites.BearerToken(bites.NewSecret("tok")))).Get("/either/{id}", signedHandler)
	app.Public().Get("/open/{id}", signedHandler)
	app.Public().OpenAPI("/openapi.json", bites.Info{Title: "Files", Version: "1"})
	srv := bitetest.New(t, app)
	body := strings.ReplaceAll(srv.Do(bitetest.Request{Method: "GET", Target: "/openapi.json"}).Text(), " ", "")
	i, j := strings.Index(body, `"/either/{id}"`), strings.Index(body, `"/files/{id}"`)
	k := strings.Index(body, `"/open/{id}"`)
	if i < 0 || j < 0 || k < 0 {
		t.Fatalf("the document lacks a path: %s", body)
	}
	either, files, open := section(body, i, j, k), section(body, j, i, k), body[k:]
	for _, want := range []string{`"name":"expires"`, `"name":"signature"`, `"401"`, `"403"`} {
		if !strings.Contains(files, want) {
			t.Errorf("the signed route's operation lacks %s", want)
		}
		if !strings.Contains(either, want) {
			t.Errorf("the route of an AnyOf lacks %s", want)
		}
	}
	if !strings.Contains(files, `"name":"expires","in":"query","required":true`) && !strings.Contains(files, `"required":true`) {
		t.Errorf("the signed route does not require the signature: %s", files)
	}
	if strings.Contains(either, `"required":true,"description":"Themomentthe`) {
		t.Errorf("the route of an AnyOf requires the signature: %s", either)
	}
	for _, want := range []string{`"name":"expires"`, `"401"`} {
		if strings.Contains(open, want) {
			t.Errorf("the plain route states %s", want)
		}
	}
}

// section is body from start to the nearest of the other offsets after it, or the end.
func section(body string, start int, others ...int) string {
	end := len(body)
	for _, o := range others {
		if o > start && o < end {
			end = o
		}
	}
	return body[start:end]
}

func TestAnErrorStatusForAStatusTheSignedCheckAnswersIsRefused(t *testing.T) {
	type blocked struct{ Why string }
	app := bites.New(bites.Options{Hosts: []string{"test"}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	app.Require(seal.SignedURL(seal.NewSigner(keyOf(1)))).Get("/files/{id}", signedHandler, bites.ErrorStatus[blocked](403))
	app.Public().OpenAPI("/openapi.json", bites.Info{Title: "Files", Version: "1"})
	err := app.Check()
	if err == nil || !strings.Contains(err.Error(), "ErrorStatus[blocked](403): the framework already answers 403 on this route") {
		t.Errorf("Check = %v", err)
	}
}

func TestASignatureSpelledAnotherWayIsA403(t *testing.T) {
	sg := seal.NewSigner(keyOf(1))
	srv, _, rs := signedApp(t, sg)
	u := mustSignURL(t, sg, rs.get, signedFileIn{ID: 7}, signedAt)
	sig := queryValue(u[strings.IndexByte(u, '?')+1:], "signature")
	if r := doSigned(srv, "GET", strings.Replace(u, sig, respelled(t, sig), 1)); r.Status != 403 {
		t.Fatalf("a respelled signature: %d %s, want 403", r.Status, r.Text())
	}
}
