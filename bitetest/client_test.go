package bitetest_test

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/session"
)

// login is what the test app's session keeps.
type login struct{ UserID int64 }

type who struct{ ID int64 }

// seen is the Cookie header the request carried, so a test reads what a Client sent.
type seen struct{ Cookie string }

// memStore is a SessionStore in memory that judges expiry on bites.Now(ctx).
type memStore struct {
	mu   sync.Mutex
	rows map[string]memRow
}

type memRow struct {
	data    []byte
	expires time.Time
}

func (m *memStore) Load(ctx context.Context, id string) ([]byte, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.rows[id]
	if !ok || !r.expires.After(bites.Now(ctx)) {
		return nil, false, nil
	}
	return r.data, true, nil
}

func (m *memStore) Save(_ context.Context, id, _ string, data []byte, expires time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rows == nil {
		m.rows = map[string]memRow{}
	}
	m.rows[id] = memRow{data, expires}
	return nil
}

func (m *memStore) Touch(_ context.Context, id string, expires time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.rows[id]
	if ok {
		r.expires = expires
		m.rows[id] = r
	}
	return ok, nil
}

func (m *memStore) Delete(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.rows, id)
	return nil
}

func (m *memStore) Renew(ctx context.Context, old, id, _ string, data []byte, expires time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r, ok := m.rows[old]; !ok || !r.expires.After(bites.Now(ctx)) {
		return false, nil
	}
	m.rows[id] = memRow{data, expires}
	return true, nil
}

// DeleteOwner forgets nothing: the sessions of these tests state no owner.
func (m *memStore) DeleteOwner(context.Context, string, string) (int, error) { return 0, nil }

func (m *memStore) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.rows)
}

type signIn struct {
	Session session.Session[login]
	Body    struct{ ID int64 }
}

type signOut struct{ Session session.Session[login] }

type admin struct{ W who }

type echo struct{ Body []byte }

// clientApp is an app with a session, a user the session names, a policy that needs the user, and
// routes that set cookies and redirect.
func clientApp(clk bites.Clock, key byte, store session.SessionStore) (*bites.App, *session.Sessions[login]) {
	app := bites.New(bites.Options{Clock: clk})
	sessions := session.NewSessions[login](app, session.SessionOptions{Keys: []bites.Key{bites.Key(bytes.Repeat([]byte{key}, 32))}, Store: store, MaxAge: time.Hour})
	app.Provide(func(_ context.Context, l login) (who, error) { return who{ID: l.UserID}, nil })
	app.Provide(func(_ context.Context, req bites.Request) (seen, error) {
		return seen{Cookie: req.Header("Cookie")}, nil
	})
	signedIn := bites.Allow(func(context.Context, struct{ W who }) error { return nil })
	onlyUserOne := bites.Allow(func(_ context.Context, d struct{ W who }) error {
		if d.W.ID != 1 {
			return bites.Forbidden("only user 1")
		}
		return nil
	})

	app.Public().Post("/sign-in", func(_ context.Context, in signIn) (who, error) {
		in.Session.Set(login{UserID: in.Body.ID})
		return who{ID: in.Body.ID}, nil
	})
	app.Require(signedIn).Get("/me", func(_ context.Context, in struct{ W who }) (who, error) { return in.W, nil })
	app.Require(signedIn, onlyUserOne).Get("/admin", func(_ context.Context, in struct{ W who }) (who, error) { return in.W, nil })
	app.Require(signedIn).Post("/sign-out", func(_ context.Context, in signOut) (bites.NoContent, error) {
		in.Session.Clear()
		return bites.NoContent{}, nil
	})

	app.Public().Get("/seen", func(_ context.Context, in struct{ S seen }) (bites.Text, error) {
		return bites.Text{Body: in.S.Cookie}, nil
	})
	app.Public().Get("/admin/seen", func(_ context.Context, in struct{ S seen }) (bites.Text, error) {
		return bites.Text{Body: in.S.Cookie}, nil
	})
	app.Public().Get("/set", func(context.Context, struct{}) (bites.NoContent, error) {
		return bites.NoContent{Cookies: []bites.SetCookie{
			{Name: "plain", Value: "1"},
			{Name: "scoped", Value: "2", Path: "/admin"},
			{Name: "timed", Value: "3", MaxAge: time.Minute},
			{Name: "dated", Value: "4", Expires: time.Date(2026, 1, 1, 0, 30, 0, 0, time.UTC)},
		}}, nil
	})
	app.Public().Get("/unset", func(context.Context, struct{}) (bites.NoContent, error) {
		return bites.NoContent{Cookies: []bites.SetCookie{{Name: "plain", Value: "", MaxAge: -1}}}, nil
	})

	app.Public().Get("/old", func(context.Context, struct{}) (bites.Redirect, error) {
		return bites.Redirect{Location: "/new"}, nil
	})
	app.Public().Get("/new", func(context.Context, struct{}) (bites.Text, error) { return bites.Text{Body: "new"}, nil })
	app.Public().Get("/start", func(context.Context, struct{}) (bites.Redirect, error) {
		return bites.Redirect{Location: "/seen", Cookies: []bites.SetCookie{{Name: "flash", Value: "hi"}}}, nil
	})
	app.Public().Post("/form", func(context.Context, echo) (bites.SeeOther, error) {
		return bites.SeeOther{Location: "/done?ok=1"}, nil
	})
	app.Public().Get("/done", func(context.Context, struct {
		OK int `query:"ok"`
	}) (bites.Text, error) {
		return bites.Text{Body: "done"}, nil
	})
	app.Public().Post("/keep", func(context.Context, echo) (bites.Redirect, error) {
		return bites.Redirect{Location: "/echo"}, nil
	})
	app.Public().Post("/echo", func(_ context.Context, in echo) (bites.Text, error) { return bites.Text{Body: string(in.Body)}, nil })
	app.Public().Get("/loop", func(context.Context, struct{}) (bites.Redirect, error) {
		return bites.Redirect{Location: "/loop"}, nil
	})
	app.Public().Get("/away", func(context.Context, struct{}) (bites.Redirect, error) {
		return bites.Redirect{Location: "https://other.example/x"}, nil
	})
	app.Public().Get("/sfs", func(_ context.Context, in struct {
		Site bites.Opt[string] `header:"Sec-Fetch-Site"`
	}) (bites.Text, error) {
		return bites.Text{Body: in.Site.Or("")}, nil
	})
	app.Public().Get("/hdr", func(_ context.Context, in struct {
		XTrace bites.Opt[string] `header:"X-Trace"`
	}) (bites.Text, error) {
		return bites.Text{Body: in.XTrace.Or("")}, nil
	})
	return app, sessions
}

func get(c *bitetest.Client, target string) *bitetest.Response {
	return c.Do(bitetest.Request{Method: "GET", Target: target})
}

func TestAClientSendsBackTheSessionCookieTheAppSetAtSignIn(t *testing.T) {
	t.Parallel()
	app, _ := clientApp(bitetest.NewClock(), 1, &memStore{})
	srv := bitetest.New(t, app)
	c := srv.Fresh()
	if r := get(c, "/me"); r.Status != 401 {
		t.Fatalf("before sign-in: %d %s", r.Status, r.Text())
	}
	if r := c.Do(bitetest.Request{Method: "POST", Target: "/sign-in", JSON: struct{ ID int64 }{7}}); r.Status != 200 {
		t.Fatalf("sign-in: %d %s", r.Status, r.Text())
	}
	r := get(c, "/me")
	if got := r.JSON[who](); r.Status != 200 || got.ID != 7 {
		t.Fatalf("after sign-in: %d %s", r.Status, r.Text())
	}
	ck, ok := c.Cookie("__Host-session")
	if !ok || !ck.Secure || !ck.HttpOnly || !ck.HostOnly || ck.Path != "/" || ck.Expires.IsZero() {
		t.Fatalf("the session cookie as the Client holds it: %+v %v", ck, ok)
	}
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/me"}); r.Status != 401 {
		t.Fatalf("another Client has its own cookies, so it is signed out: %d", r.Status)
	}
}

func TestActingAsSignsInWithNoSignInRequestAndTheAppsPolicyStillRuns(t *testing.T) {
	t.Parallel()
	store := &memStore{}
	app, sessions := clientApp(bitetest.NewClock(), 1, store)
	srv := bitetest.New(t, app)
	one := srv.ActingAs(sessions, login{UserID: 1})
	two := srv.ActingAs(sessions, login{UserID: 2})

	if r := get(one, "/me"); r.JSON[who]().ID != 1 || r.Status != 200 {
		t.Fatalf("user 1: %d %s", r.Status, r.Text())
	}
	if r := get(two, "/me"); r.JSON[who]().ID != 2 || r.Status != 200 {
		t.Fatalf("user 2: %d %s", r.Status, r.Text())
	}
	if r := get(one, "/admin"); r.Status != 200 {
		t.Fatalf("the user the policy allows: %d %s", r.Status, r.Text())
	}
	if r := get(two, "/admin"); r.Status != 403 {
		t.Fatalf("the user the policy refuses is refused, so ActingAs skips no policy: %d %s", r.Status, r.Text())
	}
	if r := get(srv.Fresh(), "/admin"); r.Status != 401 {
		t.Fatalf("a Client that is not acting as anyone: %d %s", r.Status, r.Text())
	}
	if store.count() != 2 {
		t.Fatalf("the sessions are real rows of the app's Store: %d rows", store.count())
	}
}

func TestActingAsClientSignsOutThroughTheAppAndLosesTheCookie(t *testing.T) {
	t.Parallel()
	app, sessions := clientApp(bitetest.NewClock(), 1, &memStore{})
	srv := bitetest.New(t, app)
	c := srv.ActingAs(sessions, login{UserID: 1})
	if r := c.Do(bitetest.Request{Method: "POST", Target: "/sign-out"}); r.Status != 204 {
		t.Fatalf("sign-out: %d %s", r.Status, r.Text())
	}
	if _, ok := c.Cookie("__Host-session"); ok {
		t.Fatalf("the cookie the app deleted is still held: %+v", c.Cookies())
	}
	if r := get(c, "/me"); r.Status != 401 {
		t.Fatalf("after sign-out: %d %s", r.Status, r.Text())
	}
}

func TestActingAsWithSessionsOfOtherKeysIsASignedOutBrowser(t *testing.T) {
	t.Parallel()
	app, _ := clientApp(bitetest.NewClock(), 1, &memStore{})
	_, other := clientApp(bitetest.NewClock(), 2, &memStore{})
	srv := bitetest.New(t, app)
	if r := get(srv.ActingAs(other, login{UserID: 1}), "/me"); r.Status != 401 {
		t.Fatalf("a cookie sealed with another key: %d %s", r.Status, r.Text())
	}
}

func TestActingAsExpiresWhenTheClockPassesTheSessionsMaxAge(t *testing.T) {
	t.Parallel()
	clk := bitetest.NewClock()
	app, sessions := clientApp(clk, 1, &memStore{})
	srv := bitetest.New(t, app)
	c := srv.ActingAs(sessions, login{UserID: 1})
	clk.Advance(59 * time.Minute)
	if r := get(c, "/me"); r.Status != 200 {
		t.Fatalf("inside MaxAge: %d %s", r.Status, r.Text())
	}
	clk.Advance(2 * time.Minute)
	if r := get(c, "/me"); r.Status != 401 {
		t.Fatalf("past MaxAge: %d %s", r.Status, r.Text())
	}
	if len(c.Cookies()) != 0 {
		t.Fatalf("an expired cookie is still held: %+v", c.Cookies())
	}
}

func TestActingAsWithNoSessionsFailsTheTestSayingWhatToGive(t *testing.T) {
	t.Parallel()
	app, _ := clientApp(bitetest.NewClock(), 1, &memStore{})
	tb := &exitTB{TB: t}
	srv := bitetest.New(tb, app)
	done := make(chan struct{})
	go func() {
		defer close(done)
		srv.ActingAs[login](nil, login{})
	}()
	<-done
	if !strings.Contains(tb.msg, "sessions is nil: give the *session.Sessions the app loads") {
		t.Fatalf("the failure was %q", tb.msg)
	}
}

type opLogin struct {
	OpID string `json:"op_id"`
}

func TestActingAsWorksWithMultipleSessionsIndependentlyAndChained(t *testing.T) {
	t.Parallel()
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})
	users := session.NewSessions[login](app, session.SessionOptions{
		Keys:  []bites.Key{bites.Key(bytes.Repeat([]byte{1}, 32))},
		Store: &memStore{},
	})
	ops := session.NewSessions[opLogin](app, session.SessionOptions{
		Keys:   []bites.Key{bites.Key(bytes.Repeat([]byte{2}, 32))},
		Cookie: "__Host-operator",
		Store:  &memStore{},
	})

	app.Require(bites.Authenticated[login]()).Get("/user", func(_ context.Context, in struct{ L login }) (who, error) {
		return who{ID: in.L.UserID}, nil
	})
	app.Require(bites.Authenticated[opLogin]()).Get("/op", func(_ context.Context, in struct{ O opLogin }) (bites.Text, error) {
		return bites.Text{Body: in.O.OpID}, nil
	})
	app.Require(bites.Authenticated[login](), bites.Authenticated[opLogin]()).Get("/both", func(_ context.Context, in struct {
		L login
		O opLogin
	}) (bites.Text, error) {
		return bites.Text{Body: fmt.Sprintf("%d:%s", in.L.UserID, in.O.OpID)}, nil
	})

	srv := bitetest.New(t, app)
	uClient := srv.ActingAs(users, login{UserID: 7})
	oClient := srv.ActingAs(ops, opLogin{OpID: "op-9"})
	both := uClient.ActingAs(ops, opLogin{OpID: "op-9"})

	if got := uClient.Get("/user").Expect(200).JSON[who](); got.ID != 7 {
		t.Fatalf("uClient /user = %+v", got)
	}
	uClient.Get("/op").Expect(401)
	uClient.Get("/both").Expect(401)

	if got := oClient.Get("/op").Expect(200).Text(); got != "op-9" {
		t.Fatalf("oClient /op = %q", got)
	}
	oClient.Get("/user").Expect(401)
	oClient.Get("/both").Expect(401)

	if got := both.Get("/both").Expect(200).Text(); got != "7:op-9" {
		t.Fatalf("both /both = %q", got)
	}
	// Chaining did not mutate uClient or srv.
	uClient.Get("/op").Expect(401)
	srv.Get("/user").Expect(401)
	srv.Get("/op").Expect(401)
}

func TestACookieIsSentOnlyToTheHostAndPathItIsFor(t *testing.T) {
	t.Parallel()
	app, _ := clientApp(bitetest.NewClock(), 1, &memStore{})
	srv := bitetest.New(t, app)
	c := srv.Fresh()
	get(c, "/set")
	if got := get(c, "/seen").Text(); got != "plain=1; timed=3; dated=4" {
		t.Fatalf("at /seen: %q", got)
	}
	if got := get(c, "/admin/seen").Text(); got != "scoped=2; plain=1; timed=3; dated=4" {
		t.Fatalf("at /admin/seen, the longest path first: %q", got)
	}
	other := c.Do(bitetest.Request{Method: "GET", Target: "/seen", Header: map[string][]string{"Host": {"other.test"}}})
	if other.Text() != "" {
		t.Fatalf("another host got %q: a host-only cookie belongs to the host that set it", other.Text())
	}
}

func TestAMaxAgeAndAnExpiresDropTheCookieOnTheAppsClockAndAnotherCookieDeletesIt(t *testing.T) {
	t.Parallel()
	clk := bitetest.NewClock() // 2026-01-01 00:00 UTC
	app, _ := clientApp(clk, 1, &memStore{})
	srv := bitetest.New(t, app)
	c := srv.Fresh()
	get(c, "/set")
	clk.Advance(30 * time.Second)
	if got := get(c, "/seen").Text(); got != "plain=1; timed=3; dated=4" {
		t.Fatalf("after 30 seconds: %q", got)
	}
	clk.Advance(31 * time.Second) // timed had a Max-Age of a minute
	if got := get(c, "/seen").Text(); got != "plain=1; dated=4" {
		t.Fatalf("after a minute: %q", got)
	}
	clk.Advance(30 * time.Minute) // dated expires at 00:30
	if got := get(c, "/seen").Text(); got != "plain=1" {
		t.Fatalf("after its Expires: %q", got)
	}
	get(c, "/unset")
	if got := get(c, "/seen").Text(); got != "" {
		t.Fatalf("after the app deleted it: %q", got)
	}
}

func TestACookieOfTheRequestsOwnHeaderIsSentAsGivenAndTheJarFillsTheOtherNames(t *testing.T) {
	t.Parallel()
	app, _ := clientApp(bitetest.NewClock(), 1, &memStore{})
	srv := bitetest.New(t, app)
	c := srv.Fresh()
	get(c, "/set")
	r := c.Do(bitetest.Request{Method: "GET", Target: "/seen", Header: map[string][]string{"Cookie": {"plain=mine; extra=1"}}})
	if r.Text() != "plain=mine; extra=1; timed=3; dated=4" {
		t.Fatalf("the cookie the request gave won its name, the others came from the jar: %q", r.Text())
	}
}

func TestAClientsHeaderIsSentWithEveryRequestAndARequestsOwnFieldWins(t *testing.T) {
	t.Parallel()
	app, _ := clientApp(bitetest.NewClock(), 1, &memStore{})
	srv := bitetest.New(t, app)
	c := srv.Fresh().WithHeader("X-Trace", "client")
	if got := get(c, "/hdr").Text(); got != "client" {
		t.Fatalf("the Client's field: %q", got)
	}
	r := c.Do(bitetest.Request{Method: "GET", Target: "/hdr", Header: map[string][]string{"x-trace": {"request"}}})
	if r.Text() != "request" {
		t.Fatalf("the Request's field: %q", r.Text())
	}
}

func TestARedirectIsAnsweredAsItIsUnlessFollowIsSet(t *testing.T) {
	t.Parallel()
	app, _ := clientApp(bitetest.NewClock(), 1, &memStore{})
	srv := bitetest.New(t, app)
	c := srv.Fresh()
	if r := get(c, "/old"); r.Status != 307 || r.Get("Location") != "/new" || r.Redirects != nil {
		t.Fatalf("without Follow: %d %q", r.Status, r.Get("Location"))
	}
	r := c.Do(bitetest.Request{Method: "GET", Target: "/old", Follow: true})
	if r.Status != 200 || r.Text() != "new" || len(r.Redirects) != 1 || r.Redirects[0].Status != 307 || r.Redirects[0].Get("Location") != "/new" {
		t.Fatalf("with Follow: %d %q %+v", r.Status, r.Text(), r.Redirects)
	}
}

func TestAFollowedRedirectCarriesTheCookieTheRedirectSet(t *testing.T) {
	t.Parallel()
	app, _ := clientApp(bitetest.NewClock(), 1, &memStore{})
	srv := bitetest.New(t, app)
	c := srv.Fresh()
	r := c.Do(bitetest.Request{Method: "GET", Target: "/start", Follow: true})
	if r.Text() != "flash=hi" {
		t.Fatalf("the page after the redirect saw %q", r.Text())
	}
}

func TestA303BecomesAGetWithNoBodyAndA307KeepsTheMethodAndBody(t *testing.T) {
	t.Parallel()
	app, _ := clientApp(bitetest.NewClock(), 1, &memStore{})
	srv := bitetest.New(t, app)
	c := srv.Fresh()
	r := c.Do(bitetest.Request{Method: "POST", Target: "/form", Body: []byte("x"), Header: map[string][]string{"Content-Type": {"text/plain"}}, Follow: true})
	if r.Status != 200 || r.Text() != "done" {
		t.Fatalf("303: %d %q", r.Status, r.Text())
	}
	r = c.Do(bitetest.Request{Method: "POST", Target: "/keep", Body: []byte("payload"), Header: map[string][]string{"Content-Type": {"text/plain"}}, Follow: true})
	if r.Status != 200 || r.Text() != "payload" || len(r.Redirects) != 1 {
		t.Fatalf("307: %d %q", r.Status, r.Text())
	}
}

func TestARedirectLoopFailsTheTestAfterTenNamingTheChain(t *testing.T) {
	t.Parallel()
	app, _ := clientApp(bitetest.NewClock(), 1, &memStore{})
	msg := clientFails(t, app, bitetest.Request{Method: "GET", Target: "/loop", Follow: true})
	if !strings.HasPrefix(msg, "bitetest: more than 10 redirects: 307 /loop, 307 /loop") || !strings.Contains(msg, "send the Request without Follow to read each Location") {
		t.Fatalf("the failure was %q", msg)
	}
}

func TestARedirectToAnotherHostFailsTheTestSayingItCannotBeFollowed(t *testing.T) {
	t.Parallel()
	app, _ := clientApp(bitetest.NewClock(), 1, &memStore{})
	msg := clientFails(t, app, bitetest.Request{Method: "GET", Target: "/away", Follow: true})
	if !strings.Contains(msg, "redirects to other.example, which is not the host test this app answers for") {
		t.Fatalf("the failure was %q", msg)
	}
}

func TestWithHeaderSharesTheCookiesAndFreshStartsAgainWithNoneOfThemAndForBindsASubtest(t *testing.T) {
	t.Parallel()
	app, _ := clientApp(bitetest.NewClock(), 1, &memStore{})
	srv := bitetest.New(t, app)
	if r := srv.Do(bitetest.Request{Method: "POST", Target: "/sign-in", JSON: struct{ ID int64 }{7}}); r.Status != 200 {
		t.Fatalf("sign-in: %d %s", r.Status, r.Text())
	}
	traced := srv.WithHeader("X-Trace", "a")
	if r := get(traced, "/me"); r.Status != 200 {
		t.Fatalf("WithHeader shares the cookies: %d %s", r.Status, r.Text())
	}
	if got := get(traced, "/hdr").Text(); got != "a" {
		t.Fatalf("the field of WithHeader: %q", got)
	}
	if got := get(srv, "/hdr").Text(); got != "" {
		t.Fatalf("the Client WithHeader was called on sends nothing of it: %q", got)
	}
	if got := get(traced.WithHeader("X-Trace", ""), "/hdr").Text(); got != "" {
		t.Fatalf("an empty value removes the field: %q", got)
	}
	if r := get(traced.Fresh(), "/me"); r.Status != 401 || get(traced.Fresh(), "/hdr").Text() != "" {
		t.Fatalf("Fresh has no cookies and no fields: %d", r.Status)
	}
	t.Run("a subtest uses the cookies of its parent", func(t *testing.T) {
		if r := get(srv.For(t), "/me"); r.Status != 200 {
			t.Fatalf("For shares the cookies: %d %s", r.Status, r.Text())
		}
	})
}

func TestAClientSendsSecFetchSiteSameOriginUnlessWithHeaderRemovesIt(t *testing.T) {
	t.Parallel()
	app, _ := clientApp(bitetest.NewClock(), 1, &memStore{})
	srv := bitetest.New(t, app)
	if got := get(srv, "/sfs").Text(); got != "same-origin" {
		t.Fatalf("the default: %q", got)
	}
	if got := get(srv.WithHeader("Sec-Fetch-Site", ""), "/sfs").Text(); got != "" {
		t.Fatalf("removed: %q", got)
	}
	if got := get(srv.WithHeader("Sec-Fetch-Site", "cross-site"), "/sfs").Text(); got != "cross-site" {
		t.Fatalf("replaced: %q", got)
	}
}

func TestACookieABrowserWouldRefuseFailsTheTestSayingWhy(t *testing.T) {
	t.Parallel()
	app := bites.New()

	app.Public().Get("/wide", func(context.Context, struct{}) (bites.NoContent, error) {
		return bites.NoContent{Cookies: []bites.SetCookie{{Name: "a", Value: "1", Domain: "other.example"}}}, nil
	})
	app.Public().Get("/host", func(context.Context, struct{}) (bites.NoContent, error) {
		return bites.NoContent{Cookies: []bites.SetCookie{{Name: "__Host-a", Value: "1", Path: "/x"}}}, nil
	})
	for target, want := range map[string]string{
		"/wide": "Domain=other.example does not cover the host test that was asked",
		"/host": "a __Host- cookie needs Secure, Path=/ and no Domain",
	} {
		msg := clientFails(t, app, bitetest.Request{Method: "GET", Target: target})
		if !strings.Contains(msg, "sets a cookie a browser would not keep") || !strings.Contains(msg, want) {
			t.Errorf("%s: the failure was %q", target, msg)
		}
	}
}

// clientFails sends r through a Client of app and returns the failure.
func clientFails(t *testing.T, app *bites.App, r bitetest.Request) string {
	t.Helper()
	tb := &exitTB{TB: t}
	srv := bitetest.New(tb, app)
	done := make(chan struct{})
	go func() {
		defer close(done)
		srv.Fresh().Do(r)
	}()
	<-done
	return tb.msg
}
