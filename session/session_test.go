package session_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/seal"
	"github.com/nevindra/bites/session"
)

type Cart struct {
	Items []string `json:"items"`
}

type CartIn struct {
	S    session.Session[Cart]
	Body struct{ Add string }
}

type CartView struct {
	New   bool     `json:"new"`
	Items []string `json:"items"`
}

func addToCart(_ context.Context, in CartIn) (CartView, error) {
	cart, _ := in.S.Get()
	cart.Items = append(cart.Items, in.Body.Add)
	in.S.Set(cart)
	return CartView{New: in.S.IsNew(), Items: cart.Items}, nil
}

func showCart(_ context.Context, in struct{ S session.Session[Cart] }) (CartView, error) {
	cart, _ := in.S.Get()
	return CartView{New: in.S.IsNew(), Items: cart.Items}, nil
}

func key(b byte) bites.Key { return bites.Key(bytes.Repeat([]byte{b}, 32)) }

// cartApp serves the cart over sessions made with o, on a clock the test moves.
func cartApp(t *testing.T, o session.SessionOptions, extra ...func(*bites.App, *session.Sessions[Cart])) (*bitetest.Client, *bitetest.Clock) {
	t.Helper()
	clk := bitetest.NewClock()
	app := bites.New(bites.Options{Clock: clk, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

	carts := session.NewSessions[Cart](app, o)
	app.Public().Post("/cart", addToCart)
	app.Public().Get("/cart", showCart)
	for _, f := range extra {
		f(app, carts)
	}
	return bitetest.New(t, app), clk
}

func add(item, cookie string) bitetest.Request {
	r := jsonReq("POST", "/cart", `{"add":"`+item+`"}`)
	if cookie != "" {
		r.Header["Cookie"] = []string{cookie}
	}
	return r
}

func show(cookie string) bitetest.Request {
	return bitetest.Request{Method: "GET", Target: "/cart", Header: map[string][]string{"Cookie": {cookie}}}
}

// sessionCookie is the name=value pair of the Set-Cookie an answer carries.
func sessionCookie(t *testing.T, r *bitetest.Response) string {
	t.Helper()
	sc := r.Get("set-cookie")
	if sc == "" {
		t.Fatalf("no Set-Cookie: %d %v %s", r.Status, r.Header, r.Text())
	}
	pair, _, _ := strings.Cut(sc, ";")
	return pair
}

func TestASessionSetInOneAnswerIsReadByTheNextRequest(t *testing.T) {
	srv, _ := cartApp(t, session.SessionOptions{Keys: []bites.Key{key(1)}})
	r := srv.Fresh().Do(add("tea", ""))
	if r.Text() != `{"new":true,"items":["tea"]}` {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	c := sessionCookie(t, r)
	r = srv.Fresh().Do(add("milk", "theme=dark; "+c+"; lang=en"))
	if r.Text() != `{"new":false,"items":["tea","milk"]}` {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	if got := srv.Fresh().Do(show(sessionCookie(t, r))).Text(); got != `{"new":false,"items":["tea","milk"]}` {
		t.Fatalf("%s", got)
	}
}

func TestTheSessionCookieHasTheSafeAttributesAndTheHostPrefix(t *testing.T) {
	srv, _ := cartApp(t, session.SessionOptions{Keys: []bites.Key{key(1)}})
	sc := srv.Fresh().Do(add("tea", "")).Get("set-cookie")
	if !strings.HasPrefix(sc, "__Host-session=") || !strings.HasSuffix(sc, "; Path=/; Max-Age=86400; HttpOnly; Secure; SameSite=Lax") {
		t.Fatalf("%s", sc)
	}
	if strings.Contains(sc, "tea") {
		t.Fatalf("the value is readable in the cookie: %s", sc)
	}
}

func TestACookieThatWasTamperedWithOrForgedIsANewSession(t *testing.T) {
	srv, _ := cartApp(t, session.SessionOptions{Keys: []bites.Key{key(1)}})
	c := sessionCookie(t, srv.Fresh().Do(add("tea", "")))
	name, value, _ := strings.Cut(c, "=")
	flip := []byte(value)
	flip[len(flip)/2] ^= 'A' ^ 'B'
	for what, cookie := range map[string]string{
		"a flipped byte": name + "=" + string(flip),
		"cut short":      name + "=" + value[:len(value)-4],
		"not base64":     name + "=!!!",
		"empty":          name + "=",
		"from another key": sessionCookie(t, func() *bitetest.Response {
			other, _ := cartApp(t, session.SessionOptions{Keys: []bites.Key{key(9)}})
			return other.Do(add("tea", ""))
		}()),
	} {
		if got := srv.Fresh().Do(show(cookie)).Text(); got != `{"new":true,"items":[]}` {
			t.Errorf("%s: %s", what, got)
		}
	}
}

func TestAValueSealedForAnotherCookieNameDoesNotOpenAsThisOne(t *testing.T) {
	keys := []bites.Key{key(1)}
	srv, _ := cartApp(t, session.SessionOptions{Keys: keys})
	other, _ := cartApp(t, session.SessionOptions{Keys: keys, Cookie: "__Host-other"})
	_, value, _ := strings.Cut(sessionCookie(t, other.Do(add("tea", ""))), "=")
	if got := srv.Fresh().Do(show("__Host-session=" + value)).Text(); got != `{"new":true,"items":[]}` {
		t.Fatalf("%s", got)
	}
}

func TestASessionPastItsMaxAgeIsNewEvenIfTheBrowserSendsIt(t *testing.T) {
	srv, clk := cartApp(t, session.SessionOptions{Keys: []bites.Key{key(1)}, MaxAge: time.Hour})
	c := sessionCookie(t, srv.Fresh().Do(add("tea", "")))
	clk.Advance(59 * time.Minute)
	if got := srv.Fresh().Do(show(c)).Text(); got != `{"new":false,"items":["tea"]}` {
		t.Fatalf("before MaxAge: %s", got)
	}
	clk.Advance(time.Minute)
	if got := srv.Fresh().Do(show(c)).Text(); got != `{"new":true,"items":[]}` {
		t.Fatalf("at MaxAge: %s", got)
	}
}

// slideRoutes adds a handler that clears the session and one that refuses the request.
func slideRoutes(app *bites.App, _ *session.Sessions[Cart]) {
	app.Public().Post("/logout", func(_ context.Context, in struct{ S session.Session[Cart] }) (bites.NoContent, error) {
		in.S.Clear()
		return bites.NoContent{}, nil
	})
	app.Public().Get("/forbidden", func(_ context.Context, in struct{ S session.Session[Cart] }) (bites.NoContent, error) {
		return bites.NoContent{}, bites.Forbidden("no")
	})
}

func TestASessionUsedAfterRefreshAfterIsSavedAgainSoItLivesMaxAgeFromItsLastUse(t *testing.T) {
	srv, clk := cartApp(t, session.SessionOptions{Keys: []bites.Key{key(1)}, MaxAge: 2 * time.Hour, RefreshAfter: time.Hour}, slideRoutes)
	c := sessionCookie(t, srv.Fresh().Do(add("tea", "")))
	clk.Advance(30 * time.Minute)
	if r := srv.Fresh().Do(show(c)); r.Get("set-cookie") != "" {
		t.Fatalf("a session saved half an hour ago was refreshed: %s", r.Get("set-cookie"))
	}
	clk.Advance(time.Hour)
	r := srv.Fresh().Do(show(c))
	if r.Text() != `{"new":false,"items":["tea"]}` || !strings.HasSuffix(r.Get("set-cookie"), "; Path=/; Max-Age=7200; HttpOnly; Secure; SameSite=Lax") {
		t.Fatalf("not refreshed: %s %q", r.Text(), r.Get("set-cookie"))
	}
	fresh := sessionCookie(t, r)
	clk.Advance(time.Hour) // 2h30 after the Save: the old cookie has expired, the refreshed one lives
	if got := srv.Fresh().Do(show(c)).Text(); got != `{"new":true,"items":[]}` {
		t.Fatalf("the cookie that was not refreshed still opens: %s", got)
	}
	if got := srv.Fresh().Do(show(fresh)).Text(); got != `{"new":false,"items":["tea"]}` {
		t.Fatalf("the refreshed cookie does not open: %s", got)
	}
}

func TestARefreshGivesWayToTheHandlersOwnCookieAndToAnAnswerThatFailed(t *testing.T) {
	srv, clk := cartApp(t, session.SessionOptions{Keys: []bites.Key{key(1)}, MaxAge: 2 * time.Hour, RefreshAfter: time.Hour}, slideRoutes)
	c := sessionCookie(t, srv.Fresh().Do(add("tea", "")))
	clk.Advance(90 * time.Minute)
	r := srv.Fresh().Do(bitetest.Request{Method: "POST", Target: "/logout", Header: map[string][]string{"Cookie": {c}}})
	if got := r.Header["set-cookie"]; len(got) != 1 || !strings.HasPrefix(got[0], "__Host-session=deleted;") {
		t.Fatalf("a Clear and a refresh: %q", got)
	}
	r = srv.Fresh().Do(add("milk", c))
	if got := r.Header["set-cookie"]; len(got) != 1 {
		t.Fatalf("a Save and a refresh: %q", got)
	}
	r = srv.Fresh().Do(bitetest.Request{Method: "GET", Target: "/forbidden", Header: map[string][]string{"Cookie": {c}}})
	if r.Status != 403 || r.Get("set-cookie") != "" {
		t.Fatalf("a failed answer carried a refresh: %d %q", r.Status, r.Get("set-cookie"))
	}
}

func TestARefreshOfAStoredSessionMovesItsExpiryInTheStoreAndKeepsItsId(t *testing.T) {
	st := newMemStore()
	srv, clk := cartApp(t, session.SessionOptions{Keys: []bites.Key{key(1)}, MaxAge: 2 * time.Hour, RefreshAfter: time.Hour, Store: st})
	c := sessionCookie(t, srv.Fresh().Do(add("tea", "")))
	ids := st.ids()
	before := st.expiry(ids[0])
	clk.Advance(90 * time.Minute)
	fresh := sessionCookie(t, srv.Fresh().Do(show(c)))
	if got := st.ids(); len(got) != 1 || got[0] != ids[0] || st.expiry(ids[0]).Sub(before) != 90*time.Minute {
		t.Fatalf("store %q, expiry moved by %v", got, st.expiry(ids[0]).Sub(before))
	}
	if got := srv.Fresh().Do(show(fresh)).Text(); got != `{"new":false,"items":["tea"]}` {
		t.Fatalf("%s", got)
	}
}

func TestAKeyIsRotatedByPuttingTheNewOneFirstAndDroppingTheOldOneLater(t *testing.T) {
	old, _ := cartApp(t, session.SessionOptions{Keys: []bites.Key{key(1)}})
	c := sessionCookie(t, old.Do(add("tea", "")))
	rotated, _ := cartApp(t, session.SessionOptions{Keys: []bites.Key{key(2), key(1)}})
	if got := rotated.Do(show(c)).Text(); got != `{"new":false,"items":["tea"]}` {
		t.Fatalf("an old key no longer opens: %s", got)
	}
	resealed := sessionCookie(t, rotated.Do(add("milk", c)))
	dropped, _ := cartApp(t, session.SessionOptions{Keys: []bites.Key{key(2)}})
	if got := dropped.Do(show(c)).Text(); got != `{"new":true,"items":[]}` {
		t.Fatalf("a dropped key still opens: %s", got)
	}
	if got := dropped.Do(show(resealed)).Text(); got != `{"new":false,"items":["tea","milk"]}` {
		t.Fatalf("a cookie resealed with the new key does not open: %s", got)
	}
}

func TestASessionTooLargeForACookieIsA500AndNotACookieTheBrowserDrops(t *testing.T) {
	srv, _ := cartApp(t, session.SessionOptions{Keys: []bites.Key{key(1)}})
	r := srv.Fresh().Do(add(strings.Repeat("x", 3500), ""))
	if r.Status != 500 || r.Get("set-cookie") != "" || !strings.Contains(r.Text(), "NewSessions[Cart] failed after the handler") {
		t.Fatalf("%d %v %s", r.Status, r.Header, r.Text())
	}
}

type memStore struct {
	mu      sync.Mutex
	data    map[string][]byte
	expires map[string]time.Time
	deleted []string
	touched []string          // ids Touch extended
	owners  map[string]string // id to owner
	calls   []string          // the methods called, in order
}

func newMemStore() *memStore {
	return &memStore{data: map[string][]byte{}, expires: map[string]time.Time{}}
}

func (m *memStore) Load(_ context.Context, id string) ([]byte, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, "Load")
	d, ok := m.data[id]
	return d, ok, nil
}

func (m *memStore) Touch(ctx context.Context, id string, exp time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, "Touch")
	if _, ok := m.data[id]; !ok || (!m.expires[id].IsZero() && !m.expires[id].After(bites.Now(ctx))) {
		return false, nil
	}
	m.expires[id] = exp
	m.touched = append(m.touched, id)
	return true, nil
}

func (m *memStore) Delete(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, "Delete")
	delete(m.data, id)
	delete(m.owners, id)
	m.deleted = append(m.deleted, id)
	return nil
}

func (m *memStore) Save(_ context.Context, id, owner string, data []byte, exp time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, "Save")
	m.data[id], m.expires[id] = data, exp
	if m.owners == nil {
		m.owners = map[string]string{}
	}
	m.owners[id] = owner
	return nil
}

func (m *memStore) DeleteOwner(_ context.Context, owner, keep string) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, "DeleteOwner")
	n := 0
	for id, o := range m.owners {
		if o == owner && id != keep {
			delete(m.data, id)
			delete(m.owners, id)
			n++
		}
	}
	return n, nil
}

func (m *memStore) ids() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for id := range m.data {
		out = append(out, id)
	}
	return out
}

func (m *memStore) callsSince(n int) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.calls[n:]...)
}

func (m *memStore) callCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.calls)
}

func (m *memStore) Renew(ctx context.Context, old, id, owner string, data []byte, exp time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, "Renew")
	if _, ok := m.data[old]; !ok || (!m.expires[old].IsZero() && !m.expires[old].After(bites.Now(ctx))) {
		return false, nil
	}
	m.data[id], m.expires[id] = data, exp
	if m.owners == nil {
		m.owners = map[string]string{}
	}
	m.owners[id] = owner
	return true, nil
}

func TestASetFromALoadedSessionIsOneRenewAndTheOldIdsDelete(t *testing.T) {
	mem := newMemStore()
	srv, _ := loginApp(t, mem)
	c := loginAs(t, srv, "ana")
	n := mem.callCount()
	r := srv.Fresh().Do(bitetest.Request{Method: "POST", Target: "/login/ana", Header: map[string][]string{"Cookie": {c}}})
	fresh := sessionCookie(t, r)
	if got, want := mem.callsSince(n), "[Load Renew Delete]"; fmt.Sprint(got) != want {
		t.Fatalf("a Set from a loaded session called %q; want %s", got, want)
	}
	if whoAmI(srv, fresh) != "ana" || whoAmI(srv, c) != "anonymous" || len(mem.ids()) != 1 {
		t.Fatalf("the new cookie, the old one and the store %q after the Set", mem.ids())
	}
}

func TestASetOnANewSessionIsOneSave(t *testing.T) {
	mem := newMemStore()
	srv, _ := loginApp(t, mem)
	loginAs(t, srv, "ana")
	if got := mem.callsSince(0); fmt.Sprint(got) != "[Save]" {
		t.Fatalf("a sign-in with no session called %q; want one Save", got)
	}
}

func TestWithAStoreTheCookieHoldsOnlyASealedIdAndTheValueIsInTheStore(t *testing.T) {
	st := newMemStore()
	srv, clk := cartApp(t, session.SessionOptions{Keys: []bites.Key{key(1)}, Store: st})
	c := sessionCookie(t, srv.Fresh().Do(add(strings.Repeat("x", 5000), "")))
	ids := st.ids()
	if len(ids) != 1 || len(ids[0]) != 22 || len(c) > 200 {
		t.Fatalf("store %q, cookie of %d bytes", ids, len(c))
	}
	if !st.expires[ids[0]].Equal(clk.Now().Add(24 * time.Hour)) {
		t.Fatalf("expires %v", st.expires[ids[0]])
	}
	if got := srv.Fresh().Do(show(c)).Text(); !strings.HasPrefix(got, `{"new":false,"items":["xxx`) {
		t.Fatalf("%.60s", got)
	}
	st.Delete(context.Background(), ids[0])
	if got := srv.Fresh().Do(show(c)).Text(); got != `{"new":true,"items":[]}` {
		t.Fatalf("a session deleted from the store is still read: %s", got)
	}
}

func TestSetGivesTheSessionANewIdAndDeletesTheOldOne(t *testing.T) {
	st := newMemStore()
	srv, _ := cartApp(t, session.SessionOptions{Keys: []bites.Key{key(1)}, Store: st}, func(app *bites.App, _ *session.Sessions[Cart]) {
		app.Public().Post("/login", func(_ context.Context, in struct{ S session.Session[Cart] }) (bites.NoContent, error) {
			cart, _ := in.S.Get()
			in.S.Set(cart)
			return bites.NoContent{}, nil
		})
		app.Public().Post("/logout", func(_ context.Context, in struct{ S session.Session[Cart] }) (bites.NoContent, error) {
			in.S.Clear()
			return bites.NoContent{}, nil
		})
	})
	before := sessionCookie(t, srv.Fresh().Do(add("tea", "")))
	oldID := st.ids()[0]
	r := srv.Fresh().Do(bitetest.Request{Method: "POST", Target: "/login", Header: map[string][]string{"Cookie": {before}}})
	after := sessionCookie(t, r)
	ids := st.ids()
	if len(ids) != 1 || ids[0] == oldID || len(st.deleted) != 1 || st.deleted[0] != oldID {
		t.Fatalf("ids %q, deleted %q, old %s", ids, st.deleted, oldID)
	}
	if got := srv.Fresh().Do(show(before)).Text(); got != `{"new":true,"items":[]}` {
		t.Fatalf("the id from before the login still works: %s", got)
	}
	if got := srv.Fresh().Do(show(after)).Text(); got != `{"new":false,"items":["tea"]}` {
		t.Fatalf("%s", got)
	}
	r = srv.Fresh().Do(bitetest.Request{Method: "POST", Target: "/logout", Header: map[string][]string{"Cookie": {after}}})
	if sc := r.Get("set-cookie"); !strings.HasPrefix(sc, "__Host-session=deleted; Path=/; Max-Age=0") || len(st.ids()) != 0 {
		t.Fatalf("%s %q", sc, st.ids())
	}
}

func TestSessionsWithoutTheHostPrefixAreNamedSessionAndKeepTheirAttributes(t *testing.T) {
	srv, _ := cartApp(t, session.SessionOptions{Keys: []bites.Key{key(1)}, Domain: "example.com", SameSite: bites.Strict, MaxAge: time.Hour})
	sc := srv.WithHeader("Host", "example.com").Do(add("tea", "")).Get("set-cookie")
	if !strings.HasPrefix(sc, "session=") || !strings.HasSuffix(sc, "; Path=/; Domain=example.com; Max-Age=3600; HttpOnly; Secure; SameSite=Strict") {
		t.Fatalf("%s", sc)
	}
}

func TestAMaxAgeShortenedInADeployAppliesToTheCookiesAlreadyOut(t *testing.T) {
	keys := []bites.Key{key(1)}
	before, _ := cartApp(t, session.SessionOptions{Keys: keys, MaxAge: 30 * 24 * time.Hour})
	c := sessionCookie(t, before.Do(add("tea", "")))
	after, clk2 := cartApp(t, session.SessionOptions{Keys: keys, MaxAge: time.Hour})
	if got := after.Do(show(c)).Text(); got != `{"new":false,"items":["tea"]}` {
		t.Fatalf("within the new MaxAge: %s", got)
	}
	clk2.Advance(time.Hour)
	if got := after.Do(show(c)).Text(); got != `{"new":true,"items":[]}` {
		t.Fatalf("a cookie sealed under the old MaxAge outlived the new one: %s", got)
	}
}

type signedIn struct{ Items int }

func cartOwner(_ context.Context, cart Cart) (signedIn, error) {
	return signedIn{Items: len(cart.Items)}, nil
}

func TestAUserReadFromTheSessionIsAProviderOfAnApplicationThatAsksForTheSession(t *testing.T) {
	srv, _ := cartApp(t, session.SessionOptions{Keys: []bites.Key{key(1)}}, func(app *bites.App, _ *session.Sessions[Cart]) {
		r := app.Public()
		r.Provide(cartOwner)
		r.Get("/me", func(_ context.Context, in struct{ U signedIn }) (signedIn, error) { return in.U, nil })
	})
	if r := srv.Fresh().Do(bitetest.Request{Method: "GET", Target: "/me"}); r.Status != 401 {
		t.Fatalf("no session: %d %s", r.Status, r.Text())
	}
	cookie := sessionCookie(t, srv.Fresh().Do(add("tea", "")))
	if r := srv.Fresh().Do(bitetest.Request{Method: "GET", Target: "/me", Header: map[string][]string{"Cookie": {cookie}}}); r.Status != 200 || r.Text() != `{"items":1}` {
		t.Fatalf("a session: %d %s", r.Status, r.Text())
	}
}

// Login is a session type that states its owner.
type Login struct {
	UserID string `json:"user_id"`
}

func (l Login) SessionOwner() string { return l.UserID }

// loginApp serves POST /login/{user} (Renew under that owner) and GET /me over Sessions[Login].
func loginApp(t *testing.T, st session.SessionStore, extra ...func(*bites.App)) (*bitetest.Client, *session.Sessions[Login]) {
	t.Helper()
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

	logins := session.NewSessions[Login](app, session.SessionOptions{Keys: []bites.Key{key(1)}, Store: st})
	app.Public().Post("/login/{user}", func(_ context.Context, in struct {
		S    session.Session[Login]
		User string `path:"user"`
	}) (bites.NoContent, error) {
		in.S.Set(Login{UserID: in.User})
		return bites.NoContent{}, nil
	})
	app.Public().Post("/anon", func(_ context.Context, in struct{ S session.Session[Login] }) (bites.NoContent, error) {
		in.S.Set(Login{})
		return bites.NoContent{}, nil
	})
	app.Public().Post("/logout-others", func(ctx context.Context, in struct{ S session.Session[Login] }) (string, error) {
		n, err := in.S.RevokeOthers(ctx)
		if err != nil {
			return err.Error(), nil
		}
		return fmt.Sprint(n), nil
	})
	app.Public().Post("/set-then-revoke/{user}", func(ctx context.Context, in struct {
		S    session.Session[Login]
		User string `path:"user"`
	}) (string, error) {
		in.S.Set(Login{UserID: in.User})
		n, err := in.S.RevokeOthers(ctx)
		return fmt.Sprint(n, err), nil
	})
	app.Public().Post("/revoke-then-set/{user}", func(ctx context.Context, in struct {
		S    session.Session[Login]
		User string `path:"user"`
	}) (string, error) {
		n, err := in.S.RevokeOthers(ctx)
		in.S.Set(Login{UserID: in.User})
		return fmt.Sprint(n, err), nil
	})
	app.Public().Post("/clear-then-revoke", func(ctx context.Context, in struct{ S session.Session[Login] }) (string, error) {
		in.S.Clear()
		_, err := in.S.RevokeOthers(ctx)
		return fmt.Sprint(err), nil
	})
	app.Public().Get("/me", func(_ context.Context, in struct{ S session.Session[Login] }) (string, error) {
		l, ok := in.S.Get()
		if !ok {
			return "anonymous", nil
		}
		return l.UserID, nil
	})
	for _, f := range extra {
		f(app)
	}
	return bitetest.New(t, app), logins
}

func loginAs(t *testing.T, srv *bitetest.Client, user string) string {
	t.Helper()
	return sessionCookie(t, srv.Fresh().Do(bitetest.Request{Method: "POST", Target: "/login/" + user}))
}

func whoAmI(srv *bitetest.Client, cookie string) string {
	return strings.Trim(srv.Fresh().Do(show2("/me", cookie)).Text(), `"`)
}

func show2(target, cookie string) bitetest.Request {
	return bitetest.Request{Method: "GET", Target: target, Header: map[string][]string{"Cookie": {cookie}}}
}

func TestRevokingAnOwnerDeletesEverySessionOfThatOwnerAndNoOtherOwnersAndReturnsHowMany(t *testing.T) {
	st := newMemStore()
	srv, logins := loginApp(t, st)
	laptop, phone, tablet := loginAs(t, srv, "ana"), loginAs(t, srv, "ana"), loginAs(t, srv, "ana")
	budi := loginAs(t, srv, "budi")
	if whoAmI(srv, phone) != "ana" || whoAmI(srv, budi) != "budi" {
		t.Fatal("the sessions were not saved")
	}
	n, err := logins.RevokeOwner(context.Background(), "ana")
	if err != nil || n != 3 {
		t.Fatalf("RevokeOwner returned %d, %v; want 3", n, err)
	}
	for _, c := range []string{laptop, phone, tablet} {
		if got := whoAmI(srv, c); got != "anonymous" {
			t.Fatalf("a revoked session still reads as %q", got)
		}
	}
	if whoAmI(srv, budi) != "budi" {
		t.Fatal("another owner's session was revoked")
	}
	if n, err := logins.RevokeOwner(context.Background(), "ana"); n != 0 || err != nil {
		t.Fatalf("revoking an owner with nothing returned %d, %v", n, err)
	}
}

func TestASessionSetUnderAnotherOwnerIsFoundUnderTheNewOneAndLeavesNoOldId(t *testing.T) {
	st := newMemStore()
	srv, logins := loginApp(t, st)
	c := loginAs(t, srv, "ana")
	r := srv.Fresh().Do(bitetest.Request{Method: "POST", Target: "/login/budi", Header: map[string][]string{"Cookie": {c}}})
	c2 := sessionCookie(t, r)
	if n, _ := logins.RevokeOwner(context.Background(), "ana"); n != 0 {
		t.Fatalf("the session that changed hands was still found under ana: %d", n)
	}
	if len(st.ids()) != 1 || whoAmI(srv, c2) != "budi" {
		t.Fatalf("store %q", st.ids())
	}
	if n, _ := logins.RevokeOwner(context.Background(), "budi"); n != 1 {
		t.Fatalf("revoked %d under budi", n)
	}
}

func TestRevokingAnEmptyOwnerIsAnErrorAndDeletesNoAnonymousSession(t *testing.T) {
	st := newMemStore()
	srv, logins := loginApp(t, st)
	anon := sessionCookie(t, srv.Fresh().Do(bitetest.Request{Method: "POST", Target: "/anon"}))
	if _, err := logins.RevokeOwner(context.Background(), ""); err == nil || !strings.Contains(err.Error(), "empty owner") {
		t.Fatalf("err %v", err)
	}
	if whoAmI(srv, anon) != "" || len(st.ids()) != 1 {
		t.Fatal("an anonymous session was deleted")
	}
}

func TestRevokeOthersEndsEveryOtherSessionOfTheOwnerAndKeepsThisOne(t *testing.T) {
	st := newMemStore()
	srv, _ := loginApp(t, st)
	laptop, phone, tablet := loginAs(t, srv, "ana"), loginAs(t, srv, "ana"), loginAs(t, srv, "ana")
	budi := loginAs(t, srv, "budi")
	r := srv.Fresh().Do(bitetest.Request{Method: "POST", Target: "/logout-others", Header: map[string][]string{"Cookie": {phone}}})
	if r.Text() != `"2"` || r.Get("set-cookie") != "" {
		t.Fatalf("RevokeOthers answered %s, set-cookie %q", r.Text(), r.Get("set-cookie"))
	}
	if whoAmI(srv, phone) != "ana" || whoAmI(srv, budi) != "budi" {
		t.Fatal("the session kept, or another owner's, was ended")
	}
	if whoAmI(srv, laptop) != "anonymous" || whoAmI(srv, tablet) != "anonymous" {
		t.Fatal("another session of the owner survived")
	}
}

func TestRevokeOthersRefusesASessionItCannotKeepAndEndsNothing(t *testing.T) {
	st := newMemStore()
	srv, _ := loginApp(t, st)
	laptop, phone := loginAs(t, srv, "ana"), loginAs(t, srv, "ana")
	if r := srv.Fresh().Do(bitetest.Request{Method: "POST", Target: "/logout-others"}); !strings.Contains(r.Text(), "on a new session, which is not in the store") {
		t.Fatalf("a new session: %s", r.Text())
	}
	r := srv.Fresh().Do(bitetest.Request{Method: "POST", Target: "/clear-then-revoke", Header: map[string][]string{"Cookie": {phone}}})
	if !strings.Contains(r.Text(), "call RevokeOthers before Clear") {
		t.Fatalf("after Clear: %s", r.Text())
	}
	if whoAmI(srv, laptop) != "ana" {
		t.Fatal("a refused RevokeOthers ended a session")
	}
}

func TestRevokeOthersBeforeOrAfterASetLeavesTheSessionTheSetMadeAsTheOnlyOneOfItsOwner(t *testing.T) {
	for _, target := range []string{"/set-then-revoke/ana", "/revoke-then-set/ana"} {
		st := newMemStore()
		srv, _ := loginApp(t, st)
		laptop, phone, tablet := loginAs(t, srv, "ana"), loginAs(t, srv, "ana"), loginAs(t, srv, "ana")
		r := srv.Fresh().Do(bitetest.Request{Method: "POST", Target: target, Header: map[string][]string{"Cookie": {phone}}})
		fresh := sessionCookie(t, r)
		if whoAmI(srv, fresh) != "ana" {
			t.Fatalf("%s: the session the handler set is not signed in: %s", target, r.Text())
		}
		for what, c := range map[string]string{"laptop": laptop, "tablet": tablet, "the old id of this one": phone} {
			if whoAmI(srv, c) != "anonymous" {
				t.Fatalf("%s: %s survived", target, what)
			}
		}
		if ids := st.ids(); len(ids) != 1 {
			t.Fatalf("%s: the store holds %q, want only the new session", target, ids)
		}
	}
}

func TestRevokeOthersAfterASetOnANewSessionEndsEveryOtherSessionOfTheOwner(t *testing.T) {
	st := newMemStore()
	srv, _ := loginApp(t, st)
	laptop := loginAs(t, srv, "ana")
	r := srv.Fresh().Do(bitetest.Request{Method: "POST", Target: "/set-then-revoke/ana"})
	if whoAmI(srv, sessionCookie(t, r)) != "ana" || whoAmI(srv, laptop) != "anonymous" {
		t.Fatalf("a sign-in that signs out everywhere else: %s", r.Text())
	}
}

func TestRevokeOwnerOnASessionTypeWithNoOwnerIsAnErrorThatSaysWhatToAdd(t *testing.T) {
	carts := session.NewSessions[Cart](bites.New(bites.Options{}), session.SessionOptions{Keys: []bites.Key{key(1)}, Store: newMemStore()})
	_, err := carts.RevokeOwner(context.Background(), "ana")
	if err == nil || !strings.Contains(err.Error(), "Cart, which has no SessionOwner method") {
		t.Fatalf("err %v", err)
	}
}

func TestAStoreIsToldAnEmptyOwnerForASessionTypeThatStatesNone(t *testing.T) {
	st := newMemStore()
	srv, _ := cartApp(t, session.SessionOptions{Keys: []bites.Key{key(1)}, Store: st})
	srv.Fresh().Do(add("tea", ""))
	ids := st.ids()
	if len(ids) != 1 || st.owners[ids[0]] != "" {
		t.Fatalf("ids %q owners %v", ids, st.owners)
	}
}

func TestRevokingWhileRequestsSetAtOnceIsSafeUnderRace(t *testing.T) {
	st := newMemStore()
	srv, logins := loginApp(t, st)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(2)
		go func() { defer wg.Done(); loginAs(t, srv, "ana") }()
		go func() { defer wg.Done(); logins.RevokeOwner(context.Background(), "ana"); _ = i }()
	}
	wg.Wait()
	if _, err := logins.RevokeOwner(context.Background(), "ana"); err != nil {
		t.Fatal(err)
	}
	if n, _ := st.DeleteOwner(context.Background(), "ana", ""); n != 0 {
		t.Fatalf("%d sessions of ana survived the last revocation", n)
	}
}

type ptrOwner struct{ ID string }

func (*ptrOwner) SessionOwner() string { return "x" }

type intOwner struct{ ID int }

func (intOwner) SessionOwner() int { return 1 }

func (m *memStore) expiry(id string) time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.expires[id]
}

// expiringStore is memStore that also holds what a store promises: a session past its expiry is not
// found, and no one is the owner "".
type expiringStore struct{ *memStore }

func (e expiringStore) Load(ctx context.Context, id string) ([]byte, bool, error) {
	d, ok, err := e.memStore.Load(ctx, id)
	e.mu.Lock()
	defer e.mu.Unlock()
	if ok && !e.expires[id].After(bites.Now(ctx)) {
		return nil, false, nil
	}
	return d, ok, err
}

func (e expiringStore) DeleteOwner(ctx context.Context, owner, keep string) (int, error) {
	if owner == "" {
		return 0, nil
	}
	return e.memStore.DeleteOwner(ctx, owner, keep)
}

func TestTheMemoryStoreOfTheTestsKeepsTheContractOfEverySessionStore(t *testing.T) {
	bitetest.TestSessionStore(t, func(*testing.T) session.SessionStore { return expiringStore{newMemStore()} })
}

// revokeAfterLoad is a store whose Load, once armed, ends the owner's sessions right after it
// answers: the moment a "sign out everywhere" lands between a request loading its session and
// sliding it.
type revokeAfterLoad struct {
	*memStore
	armed atomic.Bool
}

func (r *revokeAfterLoad) Load(ctx context.Context, id string) ([]byte, bool, error) {
	d, ok, err := r.memStore.Load(ctx, id)
	if ok && r.armed.Swap(false) {
		r.memStore.DeleteOwner(ctx, "ana", "")
	}
	return d, ok, err
}

func TestASlideThatRacesARevokeCreatesNothingAndLeavesTheSessionEnded(t *testing.T) {
	st := &revokeAfterLoad{memStore: newMemStore()}
	clk := bitetest.NewClock()
	var logs logBuf
	app := bites.New(bites.Options{Clock: clk, Logger: slog.New(slog.NewTextHandler(&logs, nil))})

	session.NewSessions[Login](app, session.SessionOptions{Keys: []bites.Key{key(1)}, Store: st, MaxAge: 2 * time.Hour, RefreshAfter: time.Hour})
	app.Public().Post("/login/{user}", func(_ context.Context, in struct {
		S    session.Session[Login]
		User string `path:"user"`
	}) (bites.NoContent, error) {
		in.S.Set(Login{UserID: in.User})
		return bites.NoContent{}, nil
	})
	app.Public().Get("/me", func(_ context.Context, in struct{ S session.Session[Login] }) (string, error) {
		l, _ := in.S.Get()
		return l.UserID, nil
	})
	srv := bitetest.New(t, app)
	c := sessionCookie(t, srv.Fresh().Do(bitetest.Request{Method: "POST", Target: "/login/ana"}))
	clk.Advance(90 * time.Minute) // past RefreshAfter: the next request slides the session
	st.armed.Store(true)
	r := srv.Fresh().Do(show2("/me", c))
	if r.Status != 200 || r.Get("set-cookie") != "" {
		t.Fatalf("a session that ended during the request was slid: %d, set-cookie %q", r.Status, r.Get("set-cookie"))
	}
	if ids := st.ids(); len(ids) != 0 {
		t.Fatalf("the slide put a revoked session back in the store: %q", ids)
	}
	if got := whoAmI(srv, c); got != `` && got != "anonymous" {
		// /me here answers the User of the session, empty for a new one.
		t.Fatalf("the revoked cookie still opens: %q", got)
	}
	if !strings.Contains(logs.String(), "a session ended before it could be refreshed") {
		t.Fatalf("the slide that found no session said nothing:\n%s", &logs)
	}
}

func TestASlideOfAStoredSessionChangesOnlyItsExpiryNotTheDataAnotherRequestSaved(t *testing.T) {
	st := newMemStore()
	srv, clk := cartApp(t, session.SessionOptions{Keys: []bites.Key{key(1)}, MaxAge: 2 * time.Hour, RefreshAfter: time.Hour, Store: st})
	c := sessionCookie(t, srv.Fresh().Do(add("tea", "")))
	clk.Advance(90 * time.Minute)
	srv.Fresh().Do(show(c))
	if len(st.touched) != 1 || len(st.deleted) != 0 {
		t.Fatalf("a slide touched %v and deleted %v, want one Touch", st.touched, st.deleted)
	}
}

func TestStoreIDIsTheStoresIdForALoadedSessionAndEmptyForANewOneAndForCookieSessions(t *testing.T) {
	st := newMemStore()
	var gotStore, gotCookie string
	srv, _ := cartApp(t, session.SessionOptions{Keys: []bites.Key{key(1)}, Store: st}, func(app *bites.App, _ *session.Sessions[Cart]) {
		app.Public().Get("/sid", func(_ context.Context, in struct{ S session.Session[Cart] }) (string, error) {
			gotStore = in.S.StoreID()
			return "ok", nil
		})
	})
	if srv.Fresh().Do(show2("/sid", "")); gotStore != "" {
		t.Fatalf("a new session has the id %q", gotStore)
	}
	c := sessionCookie(t, srv.Fresh().Do(add("tea", "")))
	srv.Fresh().Do(show2("/sid", c))
	if ids := st.ids(); len(ids) != 1 || gotStore != ids[0] || len(gotStore) != 22 {
		t.Fatalf("StoreID %q, the store holds %q", gotStore, ids)
	}
	plain, _ := cartApp(t, session.SessionOptions{Keys: []bites.Key{key(1)}}, func(app *bites.App, _ *session.Sessions[Cart]) {
		app.Public().Get("/sid", func(_ context.Context, in struct{ S session.Session[Cart] }) (string, error) {
			gotCookie = "x" + in.S.StoreID()
			return "ok", nil
		})
	})
	pc := sessionCookie(t, plain.Do(add("tea", "")))
	plain.Do(show2("/sid", pc))
	if gotCookie != "x" {
		t.Fatalf("a cookie session has the id %q", gotCookie)
	}
}

// failingStore is memStore whose calls can be made to fail, to see what a handler's answer is when
// the session cannot be read, saved or deleted.
type failingStore struct {
	*memStore
	load, save, del atomic.Bool
}

var errStoreDown = fmt.Errorf("connection refused by the session database")

func (f *failingStore) Load(ctx context.Context, id string) ([]byte, bool, error) {
	if f.load.Load() {
		return nil, false, errStoreDown
	}
	return f.memStore.Load(ctx, id)
}

func (f *failingStore) Save(ctx context.Context, id, owner string, d []byte, exp time.Time) error {
	if f.save.Load() {
		return errStoreDown
	}
	return f.memStore.Save(ctx, id, owner, d, exp)
}

func (f *failingStore) Renew(ctx context.Context, old, id, owner string, d []byte, exp time.Time) (bool, error) {
	if f.save.Load() {
		return false, errStoreDown
	}
	return f.memStore.Renew(ctx, old, id, owner, d, exp)
}

func (f *failingStore) Delete(ctx context.Context, id string) error {
	if f.del.Load() {
		return errStoreDown
	}
	return f.memStore.Delete(ctx, id)
}

// cartAppLogging is cartApp with the app's log in logs, and the routes /login and /logout that Set
// and Clear, and /fail that Sets then answers 403.
func cartAppLogging(t *testing.T, o session.SessionOptions, logs *logBuf) *bitetest.Client {
	t.Helper()
	app := bites.New(bites.Options{Clock: bitetest.NewClock(), Logger: slog.New(slog.NewTextHandler(logs, nil))})
	session.NewSessions[Cart](app, o)
	app.Public().Post("/cart", addToCart)
	app.Public().Get("/cart", showCart)
	app.Public().Post("/login", func(_ context.Context, in struct{ S session.Session[Cart] }) (bites.NoContent, error) {
		in.S.Set(Cart{Items: []string{"x"}})
		return bites.NoContent{}, nil
	})
	app.Public().Post("/logout", func(_ context.Context, in struct{ S session.Session[Cart] }) (bites.NoContent, error) {
		in.S.Clear()
		return bites.NoContent{}, nil
	})
	app.Public().Post("/set-then-fail", func(_ context.Context, in struct{ S session.Session[Cart] }) (bites.NoContent, error) {
		in.S.Set(Cart{Items: []string{"never"}})
		return bites.NoContent{}, bites.Forbidden("no")
	})
	app.Public().Post("/clear-then-fail", func(_ context.Context, in struct{ S session.Session[Cart] }) (bites.NoContent, error) {
		in.S.Clear()
		return bites.NoContent{}, bites.Forbidden("no")
	})
	return bitetest.New(t, app)
}

func post2(target, cookie string) bitetest.Request {
	r := bitetest.Request{Method: "POST", Target: target}
	if cookie != "" {
		r.Header = map[string][]string{"Cookie": {cookie}}
	}
	return r
}

func TestAStoreThatFailsToSaveASetIsA500ThatNamesTheSessionsAndLogsTheCause(t *testing.T) {
	st := &failingStore{memStore: newMemStore()}
	var logs logBuf
	srv := cartAppLogging(t, session.SessionOptions{Keys: []bites.Key{key(1)}, Store: st}, &logs)
	c := sessionCookie(t, srv.Fresh().Do(post2("/login", "")))
	st.save.Store(true)
	r := srv.Fresh().Do(post2("/login", c))
	if r.Status != 500 || r.Get("set-cookie") != "" || !strings.Contains(r.Text(), "NewSessions[Cart] failed after the handler") {
		t.Fatalf("%d %v %s", r.Status, r.Header, r.Text())
	}
	st.save.Store(false)
	if got := srv.Fresh().Do(show(c)).Text(); got != `{"new":false,"items":["x"]}` {
		t.Fatalf("a Set whose save failed ended the session it was renewing: %s", got)
	}
	if strings.Contains(r.Text(), "connection refused") {
		t.Fatalf("the cause of a server failure reached the client: %s", r.Text())
	}
	if !strings.Contains(logs.String(), "connection refused by the session database") || !strings.Contains(logs.String(), "NewSessions[Cart]") {
		t.Fatalf("the log does not name the sessions and the cause:\n%s", &logs)
	}
}

func TestAStoreThatFailsToDeleteOnClearIsA500ThatNamesTheSessions(t *testing.T) {
	st := &failingStore{memStore: newMemStore()}
	var logs logBuf
	srv := cartAppLogging(t, session.SessionOptions{Keys: []bites.Key{key(1)}, Store: st}, &logs)
	c := sessionCookie(t, srv.Fresh().Do(post2("/login", "")))
	st.del.Store(true)
	r := srv.Fresh().Do(post2("/logout", c))
	if r.Status != 500 || !strings.Contains(r.Text(), "NewSessions[Cart] failed after the handler") || !strings.HasSuffix(r.Get("content-type"), "json") {
		t.Fatalf("%d %v %s", r.Status, r.Header, r.Text())
	}
	if r.Get("set-cookie") != "" || len(st.ids()) != 1 {
		t.Fatalf("a Clear whose delete failed was sent as done: %q, store %q", r.Get("set-cookie"), st.ids())
	}
}

func TestAStoreThatFailsToLoadASessionIsA500ThatNamesTheSessionsAndNotAnAnonymousUser(t *testing.T) {
	st := &failingStore{memStore: newMemStore()}
	var logs logBuf
	srv := cartAppLogging(t, session.SessionOptions{Keys: []bites.Key{key(1)}, Store: st}, &logs)
	c := sessionCookie(t, srv.Fresh().Do(post2("/login", "")))
	st.load.Store(true)
	r := srv.Fresh().Do(show(c))
	// A 500 sends only its title: the sentence naming the sessions is in the log.
	if r.Status != 500 || r.Text() != `{"title":"Internal Server Error","status":500}` {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	if !strings.Contains(logs.String(), "NewSessions[Cart]: the session store failed to load the session") || !strings.Contains(logs.String(), "connection refused by the session database") {
		t.Fatalf("the cause is not in the log:\n%s", &logs)
	}
}

func TestASetOrClearInAHandlerThatAnswersAnErrorChangesNothing(t *testing.T) {
	st := newMemStore()
	var logs logBuf
	srv := cartAppLogging(t, session.SessionOptions{Keys: []bites.Key{key(1)}, Store: st}, &logs)
	c := sessionCookie(t, srv.Fresh().Do(post2("/login", "")))
	before := st.ids()
	for _, target := range []string{"/set-then-fail", "/clear-then-fail"} {
		r := srv.Fresh().Do(post2(target, c))
		if r.Status != 403 || r.Get("set-cookie") != "" {
			t.Fatalf("%s: %d %q", target, r.Status, r.Get("set-cookie"))
		}
	}
	if got := st.ids(); len(got) != 1 || got[0] != before[0] || len(st.deleted) != 0 {
		t.Fatalf("a refused answer changed the store: %q deleted %q", got, st.deleted)
	}
	if got := srv.Fresh().Do(show(c)).Text(); got != `{"new":false,"items":["x"]}` {
		t.Fatalf("the session changed with a refused answer: %s", got)
	}
}

func TestGetAnswersWhatASetOrClearEarlierInTheRequestLeftAndIsNewAnswersForTheRequestAsItCame(t *testing.T) {
	var got []string
	record := func(s session.Session[Cart], when string) {
		v, ok := s.Get()
		got = append(got, fmt.Sprint(when, ":", ok, ":", v.Items, ":new=", s.IsNew()))
	}
	srv, _ := cartApp(t, session.SessionOptions{Keys: []bites.Key{key(1)}}, func(app *bites.App, _ *session.Sessions[Cart]) {
		app.Public().Post("/steps", func(_ context.Context, in struct{ S session.Session[Cart] }) (bites.NoContent, error) {
			record(in.S, "start")
			in.S.Set(Cart{Items: []string{"a"}})
			record(in.S, "set")
			in.S.Clear()
			record(in.S, "clear")
			in.S.Set(Cart{Items: []string{"b"}})
			record(in.S, "set again")
			return bites.NoContent{}, nil
		})
	})
	r := srv.Fresh().Do(post2("/steps", ""))
	want := []string{"start:false:[]:new=true", "set:true:[a]:new=true", "clear:false:[]:new=true", "set again:true:[b]:new=true"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got %q, want %q", got, want)
	}
	if got := srv.Fresh().Do(show(sessionCookie(t, r))).Text(); got != `{"new":false,"items":["b"]}` {
		t.Fatalf("the last Set is not what was saved: %s", got)
	}
}

func TestASetOrClearAfterTheHandlerReturnedChangesNothingAndIsLogged(t *testing.T) {
	var kept session.Session[Cart]
	var logs logBuf
	app := bites.New(bites.Options{Clock: bitetest.NewClock(), Logger: slog.New(slog.NewTextHandler(&logs, nil))})
	session.NewSessions[Cart](app, session.SessionOptions{Keys: []bites.Key{key(1)}})
	app.Public().Post("/keep", func(_ context.Context, in struct{ S session.Session[Cart] }) (bites.NoContent, error) {
		kept = in.S
		return bites.NoContent{}, nil
	})
	srv := bitetest.New(t, app)
	if r := srv.Fresh().Do(post2("/keep", "")); r.Get("set-cookie") != "" {
		t.Fatalf("a handler that changed nothing set a cookie: %q", r.Get("set-cookie"))
	}
	kept.Set(Cart{Items: []string{"late"}})
	kept.Clear()
	if v, ok := kept.Get(); ok || len(v.Items) != 0 {
		t.Fatalf("a change after the answer reached the session: %v %v", v, ok)
	}
	if n := strings.Count(logs.String(), "was called on a Session after its handler returned, so nothing was saved"); n != 2 {
		t.Fatalf("logged %d times, want 2 (Set and Clear):\n%s", n, &logs)
	}
	if !strings.Contains(logs.String(), "NewSessions[Cart]: Set was called") {
		t.Fatalf("the log does not name the sessions:\n%s", &logs)
	}
}

func TestSetOrClearOnASessionNoProviderFilledPanicsAndSaysWhatToChange(t *testing.T) {
	for verb, call := range map[string]func(session.Session[Cart]){
		"Set":   func(s session.Session[Cart]) { s.Set(Cart{}) },
		"Clear": func(s session.Session[Cart]) { s.Clear() },
	} {
		got := recoverMessage(func() { call(session.Session[Cart]{}) })
		want := "bites: " + verb + " on a Session that NewSessions did not provide: take the Session[Cart] as a field of the Input, which the app fills, and not as a value made by hand"
		if got != want {
			t.Errorf("%s:\n got  %q\n want %q", verb, got, want)
		}
	}
	var zero session.Session[Cart]
	if v, ok := zero.Get(); ok || len(v.Items) != 0 || !zero.IsNew() || zero.StoreID() != "" {
		t.Fatal("a zero Session is not an empty new one")
	}
}

type optUser struct{ Items int }

func TestARouteThatAsksForOptOfTheSessionsTypeIsPublicAndSeesNoSessionAsAbsent(t *testing.T) {
	srv, _ := cartApp(t, session.SessionOptions{Keys: []bites.Key{key(1)}}, func(app *bites.App, _ *session.Sessions[Cart]) {
		app.Public().Get("/maybe", func(_ context.Context, in struct{ C bites.Opt[Cart] }) (string, error) {
			c, ok := in.C.Get()
			return fmt.Sprint(ok, len(c.Items)), nil
		})
		app.Public().Get("/must", func(_ context.Context, in struct{ C Cart }) (string, error) { return "in", nil })
	})
	if got := srv.Fresh().Do(bitetest.Request{Method: "GET", Target: "/maybe"}).Text(); got != `"false 0"` {
		t.Fatalf("no session: %s", got)
	}
	c := sessionCookie(t, srv.Fresh().Do(add("tea", "")))
	if got := srv.Fresh().Do(show2("/maybe", c)).Text(); got != `"true 1"` {
		t.Fatalf("a session: %s", got)
	}
	r := srv.Fresh().Do(bitetest.Request{Method: "GET", Target: "/must"})
	if r.Status != 401 || !strings.Contains(r.Text(), "the request carries no session") {
		t.Fatalf("no session: %d %s", r.Status, r.Text())
	}
}

func TestTheAPIDocumentStatesTheSessionCookieOnRoutesThatAskForTheSessionsTypeAndNotOnASignIn(t *testing.T) {
	srv, _ := cartApp(t, session.SessionOptions{Keys: []bites.Key{key(1)}, Cookie: "sid", NotSecure: true}, func(app *bites.App, _ *session.Sessions[Cart]) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Public().Post("/login", func(_ context.Context, in struct{ S session.Session[Cart] }) (bites.NoContent, error) {
			in.S.Set(Cart{})
			return bites.NoContent{}, nil
		})
		app.Public().Get("/me", func(_ context.Context, in struct{ C Cart }) (string, error) { return "me", nil })
		app.Public().Get("/maybe", func(_ context.Context, in struct{ C bites.Opt[Cart] }) (string, error) { return "maybe", nil })
	})
	var doc map[string]any
	if err := json.Unmarshal(srv.Fresh().Do(bitetest.Request{Method: "GET", Target: "/openapi.json"}).Body, &doc); err != nil {
		t.Fatal(err)
	}
	op := func(path, method string) map[string]any {
		return doc["paths"].(map[string]any)[path].(map[string]any)[method].(map[string]any)
	}
	if sec := op("/login", "post")["security"]; sec != nil {
		t.Errorf("a sign-in that only Sets the session states a credential: %v", sec)
	}
	if op("/login", "post")["responses"].(map[string]any)["401"] != nil {
		t.Errorf("a sign-in states a 401 it never answers")
	}
	me := op("/me", "get")
	if me["security"] == nil || me["responses"].(map[string]any)["401"] == nil {
		t.Errorf("a route that needs the session's T states no credential or no 401: %v", me)
	}
	schemes := doc["components"].(map[string]any)["securitySchemes"].(map[string]any)
	found := false
	for _, v := range schemes {
		m := v.(map[string]any)
		if m["type"] == "apiKey" && m["in"] == "cookie" && m["name"] == "sid" {
			found = true
		}
	}
	if !found {
		t.Errorf("the cookie scheme named sid is not in the document: %v", schemes)
	}
	maybe, _ := json.Marshal(op("/maybe", "get")["security"])
	if !strings.Contains(string(maybe), "{}") {
		t.Errorf("an Opt of the session's T is not optional in the document: %s", maybe)
	}
}

func TestASetInAStreamedAnswerSendsTheCookieWithTheStreamsHead(t *testing.T) {
	srv, _ := cartApp(t, session.SessionOptions{Keys: []bites.Key{key(1)}}, func(app *bites.App, _ *session.Sessions[Cart]) {
		app.Public().Get("/feed", func(_ context.Context, in struct{ S session.Session[Cart] }) (bites.Events[string], error) {
			in.S.Set(Cart{Items: []string{"streamed"}})
			return bites.Events[string]{Run: func(_ context.Context, e bites.EventSender[string]) error { return e.Send("one") }}, nil
		})
	})
	r := srv.Fresh().Do(bitetest.Request{Method: "GET", Target: "/feed"})
	if got := srv.Fresh().Do(show(sessionCookie(t, r))).Text(); got != `{"new":false,"items":["streamed"]}` {
		t.Fatalf("the cookie of a streamed answer does not hold the Set: %s", got)
	}
}

func TestAHandlerThatSetsTheSessionAndAnswersWithItsOwnCookieOfAnotherNameKeepsBoth(t *testing.T) {
	srv, _ := cartApp(t, session.SessionOptions{Keys: []bites.Key{key(1)}}, func(app *bites.App, _ *session.Sessions[Cart]) {
		app.Public().Post("/both", func(_ context.Context, in struct{ S session.Session[Cart] }) (bites.NoContent, error) {
			in.S.Set(Cart{Items: []string{"a"}})
			return bites.NoContent{Cookies: []bites.SetCookie{{Name: "theme", Value: "dark"}}}, nil
		})
	})
	r := srv.Fresh().Do(post2("/both", ""))
	got := r.Header["set-cookie"]
	if len(got) != 2 {
		t.Fatalf("%q", got)
	}
}

func TestASetInAWebSocketHandshakeIsLoggedBecauseItsAnswerCannotCarryTheCookie(t *testing.T) {
	var logs logBuf
	app := bites.New(bites.Options{Clock: bitetest.NewClock(), Logger: slog.New(slog.NewTextHandler(&logs, nil))})
	session.NewSessions[Cart](app, session.SessionOptions{Keys: []bites.Key{key(1)}})
	app.Public().WebSocket[struct{ S session.Session[Cart] }, string, struct{}]("/ws", func(_ context.Context, in struct{ S session.Session[Cart] }, _ *bites.Socket[string]) (bites.SendOnly, error) {
		in.S.Set(Cart{Items: []string{"x"}})
		return bites.SendOnly{}, nil
	})
	srv := bitetest.New(t, app)
	c := srv.Conn("203.0.113.9:1")
	defer c.Close()
	io.WriteString(c, "GET /ws HTTP/1.1\r\nHost: test\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n")
	buf := make([]byte, 1024)
	n, _ := c.Read(buf)
	head := string(buf[:n])
	if !strings.HasPrefix(head, "HTTP/1.1 101") || strings.Contains(strings.ToLower(head), "set-cookie") {
		t.Fatalf("the handshake answered %q", head)
	}
	if !strings.Contains(logs.String(), "NewSessions[Cart]: the session was changed in a WebSocket handshake, whose answer cannot carry a cookie, so nothing was saved") {
		t.Fatalf("the lost change was not logged:\n%s", &logs)
	}
}

func TestAStoreThatFailsToDeleteTheOldIdOfASetLogsItAndTheNewCookieIsSent(t *testing.T) {
	st := &failingStore{memStore: newMemStore()}
	var logs logBuf
	srv := cartAppLogging(t, session.SessionOptions{Keys: []bites.Key{key(1)}, Store: st}, &logs)
	c := sessionCookie(t, srv.Fresh().Do(post2("/login", "")))
	st.del.Store(true)
	r := srv.Fresh().Do(post2("/login", c))
	// The answer was decided when the old id is deleted (as its head is completed), so the failure
	// is logged and the new cookie is sent; the old id opens until it expires.
	if r.Status != 204 || r.Get("set-cookie") == "" {
		t.Fatalf("%d %v %s", r.Status, r.Header, r.Text())
	}
	if !strings.Contains(logs.String(), "the old id of a renewed session could not be deleted") {
		t.Fatalf("the failed delete was not logged: %s", logs.String())
	}
	st.del.Store(false)
	if got := srv.Fresh().Do(show(sessionCookie(t, r))).Text(); got != `{"new":false,"items":["x"]}` {
		t.Fatalf("the new cookie does not open the session: %s", got)
	}
}

func TestAStoreThatFailsToSaveASetInAStreamedAnswerSendsOnlyTheProblemAndEndsTheStreamOnce(t *testing.T) {
	st := &failingStore{memStore: newMemStore()}
	var done, ran atomic.Int32
	app := bites.New(bites.Options{Clock: bitetest.NewClock(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	session.NewSessions[Cart](app, session.SessionOptions{Keys: []bites.Key{key(1)}, Store: st})
	app.Public().Get("/feed", func(_ context.Context, in struct{ S session.Session[Cart] }) (bites.Events[string], error) {
		in.S.Set(Cart{Items: []string{"streamed"}})
		return bites.Events[string]{
			Run:  func(_ context.Context, e bites.EventSender[string]) error { ran.Add(1); return e.Send("one") },
			Done: func() { done.Add(1) },
		}, nil
	})
	srv := bitetest.New(t, app)
	st.save.Store(true)
	r := srv.Fresh().Do(bitetest.Request{Method: "GET", Target: "/feed"})
	if r.Status != 500 || strings.Contains(r.Text(), "one") || !strings.HasSuffix(r.Get("content-type"), "json") || !strings.Contains(r.Text(), "NewSessions[Cart] failed after the handler") {
		t.Fatalf("%d %v %s", r.Status, r.Header, r.Text())
	}
	if ran.Load() != 0 || done.Load() != 1 {
		t.Fatalf("the stream ran %d times and ended %d times, want a stream that never ran and ended once", ran.Load(), done.Load())
	}
}

func TestASetInAWebSocketHandshakeWithAStoreSavesNothingSoTheOldSessionStillOpens(t *testing.T) {
	st := newMemStore()
	var logs logBuf
	app := bites.New(bites.Options{Clock: bitetest.NewClock(), Logger: slog.New(slog.NewTextHandler(&logs, nil))})
	session.NewSessions[Cart](app, session.SessionOptions{Keys: []bites.Key{key(1)}, Store: st})
	app.Public().Post("/cart", addToCart)
	app.Public().Get("/cart", showCart)
	app.Public().WebSocket[struct{ S session.Session[Cart] }, string, struct{}]("/ws", func(_ context.Context, in struct{ S session.Session[Cart] }, _ *bites.Socket[string]) (bites.SendOnly, error) {
		in.S.Set(Cart{Items: []string{"from the handshake"}})
		return bites.SendOnly{}, nil
	})
	srv := bitetest.New(t, app)
	c := sessionCookie(t, srv.Fresh().Do(add("tea", "")))
	before := st.ids()
	conn := srv.Conn("203.0.113.9:1")
	defer conn.Close()
	io.WriteString(conn, "GET /ws HTTP/1.1\r\nHost: test\r\nCookie: "+c+"\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n")
	buf := make([]byte, 1024)
	if n, _ := conn.Read(buf); !strings.HasPrefix(string(buf[:n]), "HTTP/1.1 101") {
		t.Fatalf("the handshake answered %q", buf[:n])
	}
	if got := st.ids(); len(got) != 1 || got[0] != before[0] || len(st.deleted) != 0 {
		t.Fatalf("a Set in a handshake changed the store: %q, deleted %q", got, st.deleted)
	}
	if got := srv.Fresh().Do(show(c)).Text(); got != `{"new":false,"items":["tea"]}` {
		t.Fatalf("the session the handshake could not renew no longer opens: %s", got)
	}
	if !strings.Contains(logs.String(), "the session was changed in a WebSocket handshake, whose answer cannot carry a cookie, so nothing was saved") {
		t.Fatalf("the dropped change was not logged:\n%s", &logs)
	}
}

// vetoAfter is a middleware that lets the handler run and then answers 403 in its place, as an
// audit or a policy checked on the answer would.
var vetoAfter = bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
	next.Call(ctx)
	return bites.Response{}, bites.Forbidden("vetoed after the handler")
})

func TestASetWhoseAnswerAMiddlewareTurnsInto403KeepsTheOldCookieWorkingAndLeavesNoNewRow(t *testing.T) {
	st := newMemStore()
	srv, _ := cartApp(t, session.SessionOptions{Keys: []bites.Key{key(1)}, Store: st}, func(app *bites.App, _ *session.Sessions[Cart]) {
		app.Public().Post("/vetoed", func(_ context.Context, in struct{ S session.Session[Cart] }) (bites.NoContent, error) {
			cart, _ := in.S.Get()
			cart.Items = append(cart.Items, "lost")
			in.S.Set(cart)
			return bites.NoContent{}, nil
		}, bites.Use(vetoAfter))
	})
	before := sessionCookie(t, srv.Fresh().Do(add("tea", "")))
	oldID := st.ids()[0]
	r := srv.Fresh().Do(bitetest.Request{Method: "POST", Target: "/vetoed", Header: map[string][]string{"Cookie": {before}}})
	if r.Status != 403 || r.Get("set-cookie") != "" {
		t.Fatalf("the veto answered %d with Set-Cookie %q", r.Status, r.Get("set-cookie"))
	}
	if ids := st.ids(); len(ids) != 1 || ids[0] != oldID {
		t.Fatalf("after the veto the store holds %q; want only the old id %s", ids, oldID)
	}
	if got := srv.Fresh().Do(show(before)).Text(); got != `{"new":false,"items":["tea"]}` {
		t.Fatalf("the browser's cookie stopped working after a vetoed Set: %s", got)
	}
}

// recordingSockets is a SocketCloser that records what RevokeOwner asked it to close.
type recordingSockets struct {
	owner  string
	status uint16
	reason string
	calls  int
	err    error
}

func (r *recordingSockets) Close(owner string, status uint16, reason string) (int, error) {
	r.owner, r.status, r.reason = owner, status, reason
	r.calls++
	return 2, r.err
}

func TestRevokingAnOwnerClosesTheOwnersSocketsWith4401AfterTheSessionsEnd(t *testing.T) {
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	socks := &recordingSockets{}
	logins := session.NewSessions[Login](app, session.SessionOptions{Keys: []bites.Key{key(1)}, Store: newMemStore(), Sockets: socks})
	n, err := logins.RevokeOwner(context.Background(), "ana")
	if err != nil || n != 0 {
		t.Fatalf("RevokeOwner returned %d, %v", n, err)
	}
	if socks.calls != 1 || socks.owner != "ana" || socks.status != bites.CloseUnauthorized || socks.reason != "signed out" {
		t.Fatalf("the sockets were asked %+v", socks)
	}
}

func TestAFailureToCloseTheSocketsIsReturnedWithTheCountOfSessionsEnded(t *testing.T) {
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	socks := &recordingSockets{err: errors.New("the broker is down")}
	logins := session.NewSessions[Login](app, session.SessionOptions{Keys: []bites.Key{key(1)}, Store: newMemStore(), Sockets: socks})
	_, err := logins.RevokeOwner(context.Background(), "ana")
	if err == nil || !strings.Contains(err.Error(), "some may still be open") || !strings.Contains(err.Error(), "the broker is down") {
		t.Fatalf("RevokeOwner returned %v", err)
	}
}

func TestASlidingSessionEndsAtMaxLifetimeFromItsSetHoweverOftenItIsUsed(t *testing.T) {
	srv, clk := cartApp(t, session.SessionOptions{Keys: []bites.Key{key(1)}, MaxAge: 2 * time.Hour, RefreshAfter: time.Hour, MaxLifetime: 5 * time.Hour}, slideRoutes)
	c := sessionCookie(t, srv.Fresh().Do(add("tea", "")))
	for range 3 { // each visit is past RefreshAfter, so each slides the cookie, 4h30 in all
		clk.Advance(90 * time.Minute)
		r := srv.Fresh().Do(show(c))
		if r.Text() != `{"new":false,"items":["tea"]}` {
			t.Fatalf("a session in use ended early: %s", r.Text())
		}
		c = sessionCookie(t, r)
	}
	clk.Advance(29 * time.Minute) // 4h59 after the Set
	if got := srv.Fresh().Do(show(c)).Text(); got != `{"new":false,"items":["tea"]}` {
		t.Fatalf("a minute before MaxLifetime: %s", got)
	}
	clk.Advance(2 * time.Minute) // 5h01: the cookie was slid half an hour ago and MaxAge has not passed
	if got := srv.Fresh().Do(show(c)).Text(); got != `{"new":true,"items":[]}` {
		t.Fatalf("a slid cookie lived past MaxLifetime: %s", got)
	}
}

func TestASetStartsTheLifetimeAgainAndASlideOfAStoredSessionNeverMovesTheRowPastIt(t *testing.T) {
	st := newMemStore()
	srv, clk := cartApp(t, session.SessionOptions{Keys: []bites.Key{key(1)}, MaxAge: 2 * time.Hour, RefreshAfter: time.Hour, MaxLifetime: 3 * time.Hour, Store: st})
	c := sessionCookie(t, srv.Fresh().Do(add("tea", "")))
	start := clk.Now()
	clk.Advance(90 * time.Minute)
	c = sessionCookie(t, srv.Fresh().Do(show(c)))
	if got := st.expiry(st.ids()[0]); !got.Equal(start.Add(3 * time.Hour)) {
		t.Fatalf("the row expires at %v, want the end of the lifetime, %v", got, start.Add(3*time.Hour))
	}
	c = sessionCookie(t, srv.Fresh().Do(add("milk", c))) // a Set: a new session, a new lifetime
	clk.Advance(time.Hour)
	c = sessionCookie(t, srv.Fresh().Do(show(c)))
	clk.Advance(90 * time.Minute) // 4h after the first Set, an hour past its lifetime
	if got := srv.Fresh().Do(show(c)).Text(); got != `{"new":false,"items":["tea","milk"]}` {
		t.Fatalf("a Set did not start the lifetime again: %s", got)
	}
}

func TestACookieOpensOnlyInTheHoursItCanHaveBeenSealedIn(t *testing.T) {
	srv, clk := cartApp(t, session.SessionOptions{Keys: []bites.Key{key(1)}, MaxAge: 3 * time.Hour})
	c := sessionCookie(t, srv.Fresh().Do(add("tea", "")))
	clk.Advance(2 * time.Hour)
	if got := srv.Fresh().Do(show(c)).Text(); got != `{"new":false,"items":["tea"]}` {
		t.Fatalf("a cookie from two hours ago: %s", got)
	}
	name, value, _ := strings.Cut(c, "=")
	raw, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		t.Fatal(err)
	}
	for what, epoch := range map[string]uint32{"an hour of the far past": 1, "an hour of the far future": 1 << 30} {
		forged := append([]byte{byte(epoch >> 24), byte(epoch >> 16), byte(epoch >> 8), byte(epoch)}, raw[4:]...)
		if got := srv.Fresh().Do(show(name + "=" + base64.RawURLEncoding.EncodeToString(forged))).Text(); got != `{"new":true,"items":[]}` {
			t.Errorf("%s: %s", what, got)
		}
	}
}

func TestTwoCookiesSealedInTheSameHourShareAnEpochAndOneOfTheNextHourHasAnother(t *testing.T) {
	srv, clk := cartApp(t, session.SessionOptions{Keys: []bites.Key{key(1)}})
	epoch := func(cookie string) string {
		_, v, _ := strings.Cut(cookie, "=")
		raw, err := base64.RawURLEncoding.DecodeString(v)
		if err != nil || len(raw) < 4 {
			t.Fatalf("%q: %v", cookie, err)
		}
		return string(raw[:4])
	}
	a := sessionCookie(t, srv.Fresh().Do(add("tea", "")))
	b := sessionCookie(t, srv.Fresh().Do(add("tea", "")))
	clk.Advance(time.Hour)
	c := sessionCookie(t, srv.Fresh().Do(add("tea", "")))
	if a == b {
		t.Fatal("two seals of one value are the same text: the nonce is not fresh")
	}
	if epoch(a) != epoch(b) || epoch(a) == epoch(c) {
		t.Fatalf("the epochs of the three cookies: %x %x %x", epoch(a), epoch(b), epoch(c))
	}
}

func TestASetFromASessionThatWasRevokedWhileTheRequestRanIsA401AndSavesNothing(t *testing.T) {
	mem := newMemStore()
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	logins := session.NewSessions[Login](app, session.SessionOptions{Keys: []bites.Key{key(1)}, Store: mem})
	app.Public().Post("/login/{user}", func(_ context.Context, in struct {
		S    session.Session[Login]
		User string `path:"user"`
	}) (bites.NoContent, error) {
		in.S.Set(Login{UserID: in.User})
		return bites.NoContent{}, nil
	})
	app.Public().Post("/renew", func(ctx context.Context, in struct{ S session.Session[Login] }) (bites.NoContent, error) {
		l, _ := in.S.Get()
		in.S.Set(l)
		// "Sign out everywhere" arrives while this request is between its load and its save.
		_, err := logins.RevokeOwner(ctx, l.UserID)
		return bites.NoContent{}, err
	})
	srv := bitetest.New(t, app)
	c := loginAs(t, srv, "ana")
	n := mem.callCount()
	r := srv.Fresh().Do(bitetest.Request{Method: "POST", Target: "/renew", Header: map[string][]string{"Cookie": {c}}})
	if r.Status != 401 || r.Get("set-cookie") != "" || !strings.Contains(r.Text(), "the session ended while this request ran; sign in again") {
		t.Fatalf("%d %q %s", r.Status, r.Get("set-cookie"), r.Text())
	}
	if strings.Contains(r.Text(), "NewSessions[") {
		t.Fatalf("the client is told a Go name: %s", r.Text())
	}
	if ids := mem.ids(); len(ids) != 0 {
		t.Fatalf("the Set brought a revoked session back: %q", ids)
	}
	// The renew saw the old id gone and wrote nothing, so there is no new row to delete.
	if got := fmt.Sprint(mem.callsSince(n)); got != "[Load DeleteOwner Renew]" {
		t.Fatalf("the request called %s; want the load, the revoke and a Renew that wrote nothing", got)
	}
}

func TestARevokeAfterARenewEndsTheNewSessionToo(t *testing.T) {
	st := newMemStore()
	srv, logins := loginApp(t, st)
	c := loginAs(t, srv, "ana")
	fresh := sessionCookie(t, srv.Fresh().Do(bitetest.Request{Method: "POST", Target: "/login/ana", Header: map[string][]string{"Cookie": {c}}}))
	if n, err := logins.RevokeOwner(context.Background(), "ana"); n != 1 || err != nil {
		t.Fatalf("RevokeOwner = (%d, %v); want the renewed session ended", n, err)
	}
	if whoAmI(srv, fresh) != "anonymous" || whoAmI(srv, c) != "anonymous" {
		t.Fatal("a session of the owner survived the revoke that came after its renew")
	}
}

func TestAnAnswerMadeForASessionIsPrivateAndNoStoreUnlessTheHandlerSetsItsOwnCacheControl(t *testing.T) {
	srv, _ := cartApp(t, session.SessionOptions{Keys: []bites.Key{key(1)}}, func(app *bites.App, _ *session.Sessions[Cart]) {
		app.Public().Get("/cached", func(_ context.Context, in struct{ S session.Session[Cart] }) (bites.OK[CartView], error) {
			out := bites.OK[CartView]{}
			out.Header.Set("Cache-Control", "max-age=60")
			return out, nil
		})
	})
	r := srv.Fresh().Do(add("tea", ""))
	if got := r.Get("cache-control"); got != "private, no-store" {
		t.Fatalf("an answer that sets the session cookie: %q", got)
	}
	c := sessionCookie(t, r)
	if got := srv.Fresh().Do(show(c)).Get("cache-control"); got != "private, no-store" {
		t.Fatalf("an answer made for an open session: %q", got)
	}
	if got := srv.Fresh().Do(bitetest.Request{Method: "GET", Target: "/cart"}).Get("cache-control"); got != "" {
		t.Fatalf("an answer for a request with no session: %q", got)
	}
	if got := srv.Fresh().Do(show2("/cached", c)).Get("cache-control"); got != "max-age=60" {
		t.Fatalf("the handler's own Cache-Control: %q", got)
	}
}

func TestARefreshOfASessionThatASetRotatedWhileItsRequestRanSendsNoCookie(t *testing.T) {
	st := newMemStore()
	entered, release := make(chan struct{}), make(chan struct{})
	srv, clk := cartApp(t, session.SessionOptions{Keys: []bites.Key{key(1)}, MaxAge: 2 * time.Hour, RefreshAfter: time.Hour, Store: st},
		func(app *bites.App, _ *session.Sessions[Cart]) {
			app.Public().Get("/slow", func(_ context.Context, in struct{ S session.Session[Cart] }) (bites.NoContent, error) {
				close(entered)
				<-release
				return bites.NoContent{}, nil
			})
		})
	c := sessionCookie(t, srv.Fresh().Do(add("tea", "")))
	clk.Advance(90 * time.Minute)
	slow := make(chan *bitetest.Response)
	go func() { slow <- srv.Fresh().Do(show2("/slow", c)) }()
	<-entered
	rotated := sessionCookie(t, srv.Fresh().Do(add("milk", c)))
	close(release)
	if r := <-slow; r.Status != 204 || r.Get("set-cookie") != "" {
		t.Fatalf("a refresh of a rotated session: %d, set-cookie %q", r.Status, r.Get("set-cookie"))
	}
	if got := srv.Fresh().Do(show(rotated)).Text(); got != `{"new":false,"items":["tea","milk"]}` {
		t.Fatalf("the session the Set made: %s", got)
	}
}

func TestASetOrAClearOnASessionDueForARefreshDoesNotTouchTheStore(t *testing.T) {
	st := newMemStore()
	srv, clk := cartApp(t, session.SessionOptions{Keys: []bites.Key{key(1)}, MaxAge: 2 * time.Hour, RefreshAfter: time.Hour, Store: st}, slideRoutes)
	c := sessionCookie(t, srv.Fresh().Do(add("tea", "")))
	clk.Advance(90 * time.Minute)
	n := st.callCount()
	c = sessionCookie(t, srv.Fresh().Do(add("milk", c)))
	clk.Advance(90 * time.Minute)
	srv.Fresh().Do(bitetest.Request{Method: "POST", Target: "/logout", Header: map[string][]string{"Cookie": {c}}})
	for _, call := range st.callsSince(n) {
		if call == "Touch" {
			t.Fatalf("a request that changed its session touched it too: %q", st.callsSince(n))
		}
	}
}

func TestARefreshKeepsTheValueAsLoadedAndNotAChangeTheHandlerNeverSet(t *testing.T) {
	srv, clk := cartApp(t, session.SessionOptions{Keys: []bites.Key{key(1)}, MaxAge: 2 * time.Hour, RefreshAfter: time.Hour},
		func(app *bites.App, _ *session.Sessions[Cart]) {
			app.Public().Get("/mutate", func(_ context.Context, in struct{ S session.Session[Cart] }) (bites.NoContent, error) {
				cart, _ := in.S.Get()
				cart.Items[0] = "changed in place"
				return bites.NoContent{}, nil
			})
		})
	c := sessionCookie(t, srv.Fresh().Do(add("tea", "")))
	clk.Advance(90 * time.Minute)
	fresh := sessionCookie(t, srv.Fresh().Do(show2("/mutate", c)))
	if got := srv.Fresh().Do(show(fresh)).Text(); got != `{"new":false,"items":["tea"]}` {
		t.Fatalf("a refresh saved a value the handler never Set: %s", got)
	}
}

func TestASetAfterRevokeOthersIsA401WhenTheOwnerWasRevokedInBetween(t *testing.T) {
	st := newMemStore()
	var logins *session.Sessions[Login]
	srv, made := loginApp(t, st, func(app *bites.App) {
		app.Public().Post("/revoked-between", func(ctx context.Context, in struct{ S session.Session[Login] }) (bites.NoContent, error) {
			in.S.Set(Login{UserID: "ana"})
			if _, err := in.S.RevokeOthers(ctx); err != nil {
				return bites.NoContent{}, err
			}
			_, err := logins.RevokeOwner(ctx, "ana") // an administrator, between the handler's two steps and its save
			return bites.NoContent{}, err
		})
	})
	logins = made
	phone := loginAs(t, srv, "ana")
	r := srv.Fresh().Do(bitetest.Request{Method: "POST", Target: "/revoked-between", Header: map[string][]string{"Cookie": {phone}}})
	if r.Status != 401 || r.Get("set-cookie") != "" || len(st.ids()) != 0 {
		t.Fatalf("%d %s set-cookie %q store %q", r.Status, r.Text(), r.Get("set-cookie"), st.ids())
	}
}

func TestRevokeOthersAfterASetOfAnotherOwnerEndsTheNewOwnersSessionsAndLeavesTheOldOwnersOthers(t *testing.T) {
	st := newMemStore()
	srv, logins := loginApp(t, st)
	laptop, phone, budi := loginAs(t, srv, "ana"), loginAs(t, srv, "ana"), loginAs(t, srv, "budi")
	r := srv.Fresh().Do(bitetest.Request{Method: "POST", Target: "/set-then-revoke/budi", Header: map[string][]string{"Cookie": {phone}}})
	if r.Text() != `"1 <nil>"` || whoAmI(srv, sessionCookie(t, r)) != "budi" {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	if whoAmI(srv, budi) != "anonymous" || whoAmI(srv, phone) != "anonymous" || whoAmI(srv, laptop) != "ana" {
		t.Fatalf("budi %q, the old id %q, ana's laptop %q", whoAmI(srv, budi), whoAmI(srv, phone), whoAmI(srv, laptop))
	}
	if n, _ := logins.RevokeOwner(context.Background(), "ana"); n != 1 {
		t.Fatalf("ana has %d sessions, want her laptop's alone", n)
	}
}

func TestASetAndRevokeOthersWithAnAnswerThatFailsLeavesTheBrowsersSessionAsItWas(t *testing.T) {
	st := newMemStore()
	srv, _ := loginApp(t, st, func(app *bites.App) {
		app.Public().Post("/fails", func(ctx context.Context, in struct{ S session.Session[Login] }) (bites.NoContent, error) {
			in.S.Set(Login{UserID: "ana"})
			if _, err := in.S.RevokeOthers(ctx); err != nil {
				return bites.NoContent{}, err
			}
			return bites.NoContent{}, bites.Forbidden("no")
		})
	})
	phone := loginAs(t, srv, "ana")
	r := srv.Fresh().Do(bitetest.Request{Method: "POST", Target: "/fails", Header: map[string][]string{"Cookie": {phone}}})
	if r.Status != 403 || whoAmI(srv, phone) != "ana" {
		t.Fatalf("%d, the browser's session reads as %q", r.Status, whoAmI(srv, phone))
	}
}

func TestRevokeOthersAfterTheHandlerReturnedIsAnErrorAndEndsNothing(t *testing.T) {
	st := newMemStore()
	var kept session.Session[Login]
	srv, _ := loginApp(t, st, func(app *bites.App) {
		app.Public().Get("/keep", func(_ context.Context, in struct{ S session.Session[Login] }) (bites.NoContent, error) {
			kept = in.S
			return bites.NoContent{}, nil
		})
	})
	laptop, phone := loginAs(t, srv, "ana"), loginAs(t, srv, "ana")
	srv.Fresh().Do(show2("/keep", phone))
	srv.WaitEnded()
	if _, err := kept.RevokeOthers(context.Background()); err == nil || !strings.Contains(err.Error(), "after its handler returned") {
		t.Fatalf("err %v", err)
	}
	if whoAmI(srv, laptop) != "ana" {
		t.Fatal("a late RevokeOthers ended a session")
	}
}

func TestAnAnswerOfARouteThatAsksForASessionVariesOnCookie(t *testing.T) {
	srv, _ := cartApp(t, session.SessionOptions{Keys: []bites.Key{key(1)}}, slideRoutes, func(app *bites.App, _ *session.Sessions[Cart]) {
		app.Public().Get("/plain", func(context.Context, struct{}) (bites.NoContent, error) { return bites.NoContent{}, nil })
		for target, vary := range map[string]string{"/cached": "Accept-Language", "/already": "accept-language, cookie", "/star": "*"} {
			app.Public().Get(target, func(context.Context, struct{ S session.Session[Cart] }) (bites.OK[string], error) {
				return bites.OK[string]{Header: bites.Header{"Cache-Control": {"max-age=60"}, "Vary": {vary}}}, nil
			})
		}
	})
	c := sessionCookie(t, srv.Fresh().Do(add("tea", "")))
	for name, tc := range map[string]struct {
		req  bitetest.Request
		want []string
	}{
		"a request with no cookie":   {bitetest.Request{Method: "GET", Target: "/cart"}, []string{"Cookie"}},
		"a request with its session": {show(c), []string{"Cookie"}},
		"a Set":                      {add("milk", c), []string{"Cookie"}},
		"a refused answer":           {show2("/forbidden", c), []string{"Cookie"}},
		"a handler's own Vary":       {show2("/cached", c), []string{"Accept-Language", "Cookie"}},
		"a Vary that lists Cookie":   {show2("/already", c), []string{"accept-language, cookie"}},
		"a Vary of everything":       {show2("/star", c), []string{"*"}},
		"a route with no session":    {show2("/plain", c), nil},
	} {
		if got := srv.Fresh().Do(tc.req).Header["vary"]; !slices.Equal(got, tc.want) {
			t.Errorf("%s: vary %q, want %q", name, got, tc.want)
		}
	}
}

type customSessionUser struct {
	Name string
}

func TestCustomUserProviderReadingSessionDirectlyDocumentsCookieSecuritySchemeUnderRequire(t *testing.T) {
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})
	session.NewSessions[Cart](app, session.SessionOptions{
		Keys:   []bites.Key{key(1)},
		Cookie: "app_sid",
	})
	app.Provide(func(_ context.Context, s session.Session[Cart]) (customSessionUser, error) {
		c, ok := s.Get()
		if !ok {
			return customSessionUser{}, bites.Unauthorized("custom login required").WithCode("LOGIN_REQUIRED")
		}
		return customSessionUser{Name: strings.Join(c.Items, ",")}, nil
	})
	app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
	app.Public().Post("/login", func(_ context.Context, in struct{ S session.Session[Cart] }) (bites.NoContent, error) {
		in.S.Set(Cart{Items: []string{"ada"}})
		return bites.NoContent{}, nil
	})
	app.Require(bites.Authenticated[customSessionUser]()).Get("/profile", func(_ context.Context, in struct{ U customSessionUser }) (string, error) {
		return in.U.Name, nil
	})
	app.Require(bites.Allow(func(_ context.Context, s session.Session[Cart]) error {
		if _, ok := s.Get(); !ok {
			return bites.Unauthorized("sign in")
		}
		return nil
	})).Get("/direct", func(_ context.Context, _ struct{}) (bites.NoContent, error) {
		return bites.NoContent{}, nil
	})

	c := bitetest.New(t, app)
	// Custom 401 still runs as written.
	r := c.Get("/profile").Expect(401)
	if !strings.Contains(r.Text(), "LOGIN_REQUIRED") {
		t.Fatalf("custom 401 body = %s", r.Text())
	}

	var doc map[string]any
	if err := json.Unmarshal(c.Get("/openapi.json").Expect(200).Body, &doc); err != nil {
		t.Fatal(err)
	}
	paths := doc["paths"].(map[string]any)
	if _, hasSec := paths["/login"].(map[string]any)["post"].(map[string]any)["security"]; hasSec {
		t.Fatalf("/login on Public() should remain public without security requirement")
	}
	for _, p := range []string{"/profile", "/direct"} {
		op := paths[p].(map[string]any)["get"].(map[string]any)
		sec, ok := op["security"].([]any)
		if !ok || len(sec) != 1 {
			t.Fatalf("%s: security = %#v, want cookieAuth.app_sid", p, op["security"])
		}
		reqObj, _ := sec[0].(map[string]any)
		if _, ok := reqObj["cookieAuth.app_sid"]; !ok {
			t.Fatalf("%s: security = %#v, want cookieAuth.app_sid", p, sec)
		}
		resps := op["responses"].(map[string]any)
		if _, ok := resps["401"]; !ok {
			t.Fatalf("%s: missing 401 response in OpenAPI", p)
		}
	}
	schemes := doc["components"].(map[string]any)["securitySchemes"].(map[string]any)
	if _, ok := schemes["cookieAuth.app_sid"]; !ok {
		t.Fatalf("components.securitySchemes = %#v, want cookieAuth.app_sid", schemes)
	}
}

type operatorLogin struct {
	OpID string `json:"op_id"`
}

func (o operatorLogin) SessionOwner() string { return o.OpID }

func TestMultipleNewSessionsWithDistinctTypesAndCookiesWorkIndependently(t *testing.T) {
	t.Parallel()
	clk := bitetest.NewClock()
	userStore := newMemStore()
	opStore := newMemStore()
	app := bites.New(bites.Options{Clock: clk, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

	users := session.NewSessions[Login](app, session.SessionOptions{
		Keys:   []bites.Key{key(1)},
		Store:  userStore,
		MaxAge: time.Hour,
	})
	ops := session.NewSessions[operatorLogin](app, session.SessionOptions{
		Keys:   []bites.Key{key(2)},
		Cookie: "__Host-operator",
		Store:  opStore,
		MaxAge: 10 * time.Minute,
	})

	app.Public().Post("/user/login", func(_ context.Context, in struct {
		S    session.Session[Login]
		Body struct{ User string }
	}) (bites.NoContent, error) {
		in.S.Set(Login{UserID: in.Body.User})
		return bites.NoContent{}, nil
	})
	app.Public().Post("/op/login", func(_ context.Context, in struct {
		S    session.Session[operatorLogin]
		Body struct{ OpID string }
	}) (bites.NoContent, error) {
		in.S.Set(operatorLogin{OpID: in.Body.OpID})
		return bites.NoContent{}, nil
	})
	app.Require(bites.Authenticated[Login]()).Get("/user/me", func(_ context.Context, in struct{ L Login }) (string, error) {
		return in.L.UserID, nil
	})
	app.Require(bites.Authenticated[operatorLogin]()).Get("/op/me", func(_ context.Context, in struct{ O operatorLogin }) (string, error) {
		return in.O.OpID, nil
	})

	srv := bitetest.New(t, app)
	browser := srv.Fresh()

	browser.Post("/user/login", map[string]string{"user": "ada"}).Expect(204)
	browser.Post("/op/login", map[string]string{"op_id": "op-7"}).Expect(204)

	if got := browser.Get("/user/me").Expect(200).Text(); got != `"ada"` {
		t.Fatalf("/user/me = %s", got)
	}
	if got := browser.Get("/op/me").Expect(200).Text(); got != `"op-7"` {
		t.Fatalf("/op/me = %s", got)
	}

	// Cross-cookie isolation: sending the user cookie under the operator cookie name does not open.
	userCK, ok := browser.Cookie("__Host-session")
	if !ok {
		t.Fatalf("missing __Host-session cookie")
	}
	opCK, ok := browser.Cookie("__Host-operator")
	if !ok {
		t.Fatalf("missing __Host-operator cookie")
	}
	srv.Fresh().Do(bitetest.Request{
		Method: "GET",
		Target: "/op/me",
		Header: map[string][]string{"Cookie": {"__Host-operator=" + userCK.Value}},
	}).Expect(401)
	srv.Fresh().Do(bitetest.Request{
		Method: "GET",
		Target: "/user/me",
		Header: map[string][]string{"Cookie": {"__Host-session=" + opCK.Value}},
	}).Expect(401)

	// Separate TTLs: after 11 minutes, operator session expires while user session stays valid.
	clk.Advance(11 * time.Minute)
	browser.Get("/op/me").Expect(401)
	if got := browser.Get("/user/me").Expect(200).Text(); got != `"ada"` {
		t.Fatalf("/user/me after 11m = %s", got)
	}

	// Separate stores and revocation: revoking operator does not affect user, and revoking user ends user.
	browser.Post("/op/login", map[string]string{"op_id": "op-8"}).Expect(204)
	if n, err := ops.RevokeOwner(context.Background(), "op-8"); err != nil || n != 1 {
		t.Fatalf("ops.RevokeOwner = (%d, %v)", n, err)
	}
	browser.Get("/op/me").Expect(401)
	browser.Get("/user/me").Expect(200)
	if n, err := users.RevokeOwner(context.Background(), "ada"); err != nil || n != 1 {
		t.Fatalf("users.RevokeOwner = (%d, %v)", n, err)
	}
	browser.Get("/user/me").Expect(401)
}

func TestARouteUsingTwoSessionsEmitsBothCookiesAndRollsBackOnAfterFailure(t *testing.T) {
	t.Parallel()
	clk := bitetest.NewClock()
	userStore := &failingStore{memStore: newMemStore()}
	opStore := newMemStore()
	app := bites.New(bites.Options{Clock: clk, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

	session.NewSessions[Login](app, session.SessionOptions{
		Keys:         []bites.Key{key(1)},
		Store:        userStore,
		MaxAge:       2 * time.Hour,
		RefreshAfter: time.Hour,
	})
	session.NewSessions[operatorLogin](app, session.SessionOptions{
		Keys:         []bites.Key{key(1)}, // same key, distinct cookie name: HKDF/AAD keep them isolated
		Cookie:       "__Host-operator",
		Store:        opStore,
		MaxAge:       2 * time.Hour,
		RefreshAfter: time.Hour,
	})

	app.Public().Post("/both/set", func(_ context.Context, in struct {
		U session.Session[Login]
		O session.Session[operatorLogin]
	}) (bites.NoContent, error) {
		in.U.Set(Login{UserID: "ada"})
		in.O.Set(operatorLogin{OpID: "op-1"})
		return bites.NoContent{}, nil
	})
	app.Public().Post("/both/swap", func(_ context.Context, in struct {
		U session.Session[Login]
		O session.Session[operatorLogin]
	}) (bites.NoContent, error) {
		in.U.Set(Login{UserID: "grace"})
		in.O.Clear()
		return bites.NoContent{}, nil
	})
	app.Public().Get("/both/read", func(_ context.Context, in struct {
		U session.Session[Login]
		O session.Session[operatorLogin]
	}) (struct {
		User string `json:"user"`
		Op   string `json:"op"`
	}, error) {
		u, _ := in.U.Get()
		o, _ := in.O.Get()
		return struct {
			User string `json:"user"`
			Op   string `json:"op"`
		}{User: u.UserID, Op: o.OpID}, nil
	})

	srv := bitetest.New(t, app)
	browser := srv.Fresh()

	// Both Set in one handler emit two Set-Cookie headers and one Cache-Control/Vary.
	r := browser.Post("/both/set", nil).Expect(204)
	cookies := r.Header["set-cookie"]
	if len(cookies) != 2 {
		t.Fatalf("Set-Cookie count = %d, want 2: %q", len(cookies), cookies)
	}
	if len(r.Header["cache-control"]) != 1 || r.Header["cache-control"][0] != "private, no-store" {
		t.Fatalf("Cache-Control = %q", r.Header["cache-control"])
	}
	if len(r.Header["vary"]) != 1 || r.Header["vary"][0] != "Cookie" {
		t.Fatalf("Vary = %q", r.Header["vary"])
	}
	if got := browser.Get("/both/read").Expect(200).Text(); got != `{"user":"ada","op":"op-1"}` {
		t.Fatalf("after both set: %s", got)
	}

	// Both due for RefreshAfter slide together and emit two Set-Cookie headers.
	clk.Advance(61 * time.Minute)
	refreshed := browser.Get("/both/read").Expect(200)
	if len(refreshed.Header["set-cookie"]) != 2 {
		t.Fatalf("refreshed Set-Cookie count = %d, want 2: %q", len(refreshed.Header["set-cookie"]), refreshed.Header["set-cookie"])
	}

	// Even with the same Keys, swapping cookie values between cookie names fails to open (HKDF/AAD).
	uCK, _ := browser.Cookie("__Host-session")
	srv.Fresh().Do(bitetest.Request{
		Method: "GET",
		Target: "/both/read",
		Header: map[string][]string{"Cookie": {"__Host-operator=" + uCK.Value}},
	}).Expect(200)
	if got := srv.Fresh().Do(bitetest.Request{
		Method: "GET",
		Target: "/both/read",
		Header: map[string][]string{"Cookie": {"__Host-operator=" + uCK.Value}},
	}).Text(); got != `{"user":"","op":""}` {
		t.Fatalf("swapped cookie opened: %s", got)
	}

	// If one session's after fails (store error), the other session's store save is rolled back via settle(false).
	userStore.save.Store(true)
	browser.Post("/both/set", nil).Expect(500)
	userStore.save.Store(false)
	if got := browser.Get("/both/read").Expect(200).Text(); got != `{"user":"ada","op":"op-1"}` {
		t.Fatalf("after failed second after, sessions changed: %s", got)
	}
	if len(opStore.data) != 1 {
		t.Fatalf("opStore leaked row after rollback: %d rows", len(opStore.data))
	}

	// Set one and Clear the other in one handler.
	swap := browser.Post("/both/swap", nil).Expect(204)
	if len(swap.Header["set-cookie"]) != 2 {
		t.Fatalf("swap Set-Cookie count = %d, want 2: %q", len(swap.Header["set-cookie"]), swap.Header["set-cookie"])
	}
	if got := browser.Get("/both/read").Expect(200).Text(); got != `{"user":"grace","op":""}` {
		t.Fatalf("after swap: %s", got)
	}
}

func TestMultipleNewSessionsDocumentDistinctCookieSchemesInOpenAPI(t *testing.T) {
	t.Parallel()
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})
	session.NewSessions[Login](app, session.SessionOptions{
		Keys:  []bites.Key{key(1)},
		Store: newMemStore(),
	})
	session.NewSessions[operatorLogin](app, session.SessionOptions{
		Keys:   []bites.Key{key(2)},
		Cookie: "__Host-operator",
		Store:  newMemStore(),
	})

	app.Public().OpenAPI("/openapi.json", bites.Info{Title: "multi", Version: "1"})
	app.Public().Post("/user/login", func(_ context.Context, in struct{ S session.Session[Login] }) (bites.NoContent, error) {
		return bites.NoContent{}, nil
	})
	app.Require(bites.Authenticated[Login]()).Get("/user/me", func(_ context.Context, in struct{ L Login }) (string, error) {
		return in.L.UserID, nil
	})
	app.Require(bites.Authenticated[operatorLogin]()).Get("/op/me", func(_ context.Context, in struct{ O operatorLogin }) (string, error) {
		return in.O.OpID, nil
	})
	app.Require(bites.Authenticated[Login](), bites.Authenticated[operatorLogin]()).Get("/both", func(_ context.Context, in struct {
		L Login
		O operatorLogin
	}) (string, error) {
		return in.L.UserID + ":" + in.O.OpID, nil
	})
	app.Require(bites.AnyOf(bites.Authenticated[Login](), bites.Authenticated[operatorLogin]())).Get("/either", func(_ context.Context, _ struct{}) (string, error) {
		return "ok", nil
	})

	c := bitetest.New(t, app)
	var doc map[string]any
	if err := json.Unmarshal(c.Get("/openapi.json").Expect(200).Body, &doc); err != nil {
		t.Fatal(err)
	}
	schemes := doc["components"].(map[string]any)["securitySchemes"].(map[string]any)
	for _, want := range []struct{ key, name string }{
		{"cookieAuth.__Host-session", "__Host-session"},
		{"cookieAuth.__Host-operator", "__Host-operator"},
	} {
		m, ok := schemes[want.key].(map[string]any)
		if !ok || m["type"] != "apiKey" || m["in"] != "cookie" || m["name"] != want.name {
			t.Fatalf("securitySchemes[%q] = %#v", want.key, schemes[want.key])
		}
	}

	paths := doc["paths"].(map[string]any)
	opSec := func(path, method string) string {
		b, _ := json.Marshal(paths[path].(map[string]any)[method].(map[string]any)["security"])
		return string(b)
	}
	if got := opSec("/user/login", "post"); got != "null" {
		t.Fatalf("/user/login security = %s, want null", got)
	}
	if got := opSec("/user/me", "get"); got != `[{"cookieAuth.__Host-session":[]}]` {
		t.Fatalf("/user/me security = %s", got)
	}
	if got := opSec("/op/me", "get"); got != `[{"cookieAuth.__Host-operator":[]}]` {
		t.Fatalf("/op/me security = %s", got)
	}
	if got := opSec("/both", "get"); got != `[{"cookieAuth.__Host-operator":[],"cookieAuth.__Host-session":[]}]` {
		t.Fatalf("/both security = %s", got)
	}
	if got := opSec("/either", "get"); got != `[{"cookieAuth.__Host-session":[]},{"cookieAuth.__Host-operator":[]}]` {
		t.Fatalf("/either security = %s", got)
	}
}

func TestCrossSiteSessionRequiresCSRFOnlyOnRoutesThatReadTheCrossSiteSession(t *testing.T) {
	t.Parallel()
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})
	session.NewSessions[Cart](app, session.SessionOptions{
		Keys:     []bites.Key{key(1)},
		SameSite: bites.NoSameSite,
	})
	session.NewSessions[operatorLogin](app, session.SessionOptions{
		Keys:   []bites.Key{key(2)},
		Cookie: "__Host-operator",
		Store:  newMemStore(),
	})
	app.Public().Post("/op/action", func(_ context.Context, in struct {
		O session.Session[operatorLogin]
	}) (bites.NoContent, error) {
		in.O.Set(operatorLogin{OpID: "op-1"})
		return bites.NoContent{}, nil
	})
	if err := app.Check(); err != nil {
		t.Fatalf("route reading only the Lax session was refused: %v", err)
	}
}

func TestClearBeforeSetStartsAFreshSessionAfterRevokeOwnerEvenWhenARequestCarriedACookie(t *testing.T) {
	t.Parallel()
	mem := newMemStore()
	app := bites.New(bites.Options{Clock: bitetest.NewClock(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	logins := session.NewSessions[Login](app, session.SessionOptions{Keys: []bites.Key{key(1)}, Store: mem})
	app.Public().Post("/login/{user}", func(_ context.Context, in struct {
		S    session.Session[Login]
		User string `path:"user"`
	}) (bites.NoContent, error) {
		in.S.Set(Login{UserID: in.User})
		return bites.NoContent{}, nil
	})
	app.Public().Get("/me", func(_ context.Context, in struct{ S session.Session[Login] }) (string, error) {
		l, ok := in.S.Get()
		if !ok {
			return "anonymous", nil
		}
		return l.UserID, nil
	})
	app.Public().Post("/password-reset/{user}", func(ctx context.Context, in struct {
		S    session.Session[Login]
		User string `path:"user"`
	}) (bites.NoContent, error) {
		if _, err := logins.RevokeOwner(ctx, in.User); err != nil {
			return bites.NoContent{}, err
		}
		in.S.Clear()
		in.S.Set(Login{UserID: "intermediate"})
		in.S.Set(Login{UserID: in.User})
		return bites.NoContent{}, nil
	})
	srv := bitetest.New(t, app)
	c1 := loginAs(t, srv, "ana")
	c2 := loginAs(t, srv, "ana")
	n := mem.callCount()
	r := srv.Fresh().Do(bitetest.Request{Method: "POST", Target: "/password-reset/ana", Header: map[string][]string{"Cookie": {c1}}})
	if r.Status != 204 {
		t.Fatalf("password reset after RevokeOwner with existing cookie: %d %s", r.Status, r.Text())
	}
	fresh := sessionCookie(t, r)
	if got := fmt.Sprint(mem.callsSince(n)); got != "[Load DeleteOwner Save Delete]" {
		t.Fatalf("calls = %s; want [Load DeleteOwner Save Delete]", got)
	}
	if whoAmI(srv, c1) != "anonymous" || whoAmI(srv, c2) != "anonymous" {
		t.Fatalf("revoked cookies still open: c1=%s c2=%s", whoAmI(srv, c1), whoAmI(srv, c2))
	}
	if got := whoAmI(srv, fresh); got != "ana" {
		t.Fatalf("fresh cookie = %q; want ana", got)
	}
	if ids := mem.ids(); len(ids) != 1 {
		t.Fatalf("store rows = %q; want 1", ids)
	}
}

func TestClearBeforeSetReplacesAnExistingSessionDeletingTheOldIdAndRestoringItOnVeto(t *testing.T) {
	t.Parallel()
	mem := newMemStore()
	var veto bool
	app := bites.New(bites.Options{Clock: bitetest.NewClock(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	session.NewSessions[Login](app, session.SessionOptions{Keys: []bites.Key{key(1)}, Store: mem})
	app.Public().Post("/login/{user}", func(_ context.Context, in struct {
		S    session.Session[Login]
		User string `path:"user"`
	}) (bites.NoContent, error) {
		in.S.Set(Login{UserID: in.User})
		return bites.NoContent{}, nil
	})
	app.Public().Get("/me", func(_ context.Context, in struct{ S session.Session[Login] }) (string, error) {
		l, ok := in.S.Get()
		if !ok {
			return "anonymous", nil
		}
		return l.UserID, nil
	})
	vetoWhen := bites.MiddlewareFunc(func(ctx context.Context, _ bites.Request, next bites.Next) (bites.Response, error) {
		res := next.Call(ctx)
		if veto {
			return bites.Response{}, bites.Forbidden("vetoed")
		}
		return res, nil
	})
	app.Public().Post("/switch/{user}", func(_ context.Context, in struct {
		S    session.Session[Login]
		User string `path:"user"`
	}) (bites.NoContent, error) {
		in.S.Clear()
		in.S.Set(Login{UserID: in.User})
		return bites.NoContent{}, nil
	}, bites.Use(vetoWhen))
	srv := bitetest.New(t, app)
	cBudi := loginAs(t, srv, "budi")
	r := srv.Fresh().Do(bitetest.Request{Method: "POST", Target: "/switch/ana", Header: map[string][]string{"Cookie": {cBudi}}})
	if r.Status != 204 {
		t.Fatalf("switch = %d %s", r.Status, r.Text())
	}
	cAna := sessionCookie(t, r)
	if whoAmI(srv, cBudi) != "anonymous" || whoAmI(srv, cAna) != "ana" || len(mem.ids()) != 1 {
		t.Fatalf("after switch: budi=%s ana=%s rows=%d", whoAmI(srv, cBudi), whoAmI(srv, cAna), len(mem.ids()))
	}
	// On middleware veto, the newly saved row is deleted and the previous session stays intact.
	veto = true
	r = srv.Fresh().Do(bitetest.Request{Method: "POST", Target: "/switch/cipta", Header: map[string][]string{"Cookie": {cAna}}})
	if r.Status != 403 || r.Get("set-cookie") != "" {
		t.Fatalf("vetoed switch = %d %q", r.Status, r.Get("set-cookie"))
	}
	veto = false
	if whoAmI(srv, cAna) != "ana" || len(mem.ids()) != 1 {
		t.Fatalf("after veto: ana=%s rows=%d", whoAmI(srv, cAna), len(mem.ids()))
	}
}

func TestRevokeOthersAfterClearAndSetEndsExistingSessionsOfTheNewOwner(t *testing.T) {
	t.Parallel()
	mem := newMemStore()
	app := bites.New(bites.Options{Clock: bitetest.NewClock(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	session.NewSessions[Login](app, session.SessionOptions{Keys: []bites.Key{key(1)}, Store: mem})
	app.Public().Post("/login/{user}", func(_ context.Context, in struct {
		S    session.Session[Login]
		User string `path:"user"`
	}) (bites.NoContent, error) {
		in.S.Set(Login{UserID: in.User})
		return bites.NoContent{}, nil
	})
	app.Public().Get("/me", func(_ context.Context, in struct{ S session.Session[Login] }) (string, error) {
		l, ok := in.S.Get()
		if !ok {
			return "anonymous", nil
		}
		return l.UserID, nil
	})
	app.Public().Post("/takeover/{user}", func(ctx context.Context, in struct {
		S    session.Session[Login]
		User string `path:"user"`
	}) (string, error) {
		in.S.Clear()
		in.S.Set(Login{UserID: in.User})
		n, err := in.S.RevokeOthers(ctx)
		return fmt.Sprint(n), err
	})
	srv := bitetest.New(t, app)
	c1 := loginAs(t, srv, "ana")
	c2 := loginAs(t, srv, "ana")
	cBudi := loginAs(t, srv, "budi")
	r := srv.Fresh().Do(bitetest.Request{Method: "POST", Target: "/takeover/ana", Header: map[string][]string{"Cookie": {cBudi}}})
	if r.Status != 200 || r.Text() != `"2"` {
		t.Fatalf("takeover = %d %q", r.Status, r.Text())
	}
	fresh := sessionCookie(t, r)
	if whoAmI(srv, c1) != "anonymous" || whoAmI(srv, c2) != "anonymous" || whoAmI(srv, cBudi) != "anonymous" {
		t.Fatalf("old cookies still open: c1=%s c2=%s budi=%s", whoAmI(srv, c1), whoAmI(srv, c2), whoAmI(srv, cBudi))
	}
	if whoAmI(srv, fresh) != "ana" || len(mem.ids()) != 1 {
		t.Fatalf("fresh=%s rows=%d", whoAmI(srv, fresh), len(mem.ids()))
	}
}

// visitV1 and visitV2 stand for one session type before and after a deploy that changed it.
type visitV1 struct {
	Count string `json:"count"`
}

type visitV2 struct {
	Count int `json:"count"`
}

// visitApp sets and reads a session of T on a clock the test holds, with the log in logs.
func visitApp[T any](t *testing.T, o session.SessionOptions, clk *bitetest.Clock, logs *logBuf, set T) *bitetest.Client {
	t.Helper()
	app := bites.New(bites.Options{Clock: clk, Logger: slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))})
	session.NewSessions[T](app, o)
	app.Public().Post("/set", func(_ context.Context, in struct{ S session.Session[T] }) (bites.NoContent, error) {
		in.S.Set(set)
		return bites.NoContent{}, nil
	})
	app.Public().Get("/has", func(_ context.Context, in struct{ S session.Session[T] }) (bool, error) {
		_, ok := in.S.Get()
		return ok, nil
	})
	return bitetest.New(t, app)
}

func has(c *bitetest.Client, cookie string) string {
	return c.Fresh().Do(bitetest.Request{Method: "GET", Target: "/has", Header: map[string][]string{"Cookie": {cookie}}}).Text()
}

func TestASessionThatDoesNotDecodeIntoItsTypeIsNoSessionAndWarnsOnceAMinute(t *testing.T) {
	for name, store := range map[string]session.SessionStore{"in the cookie": nil, "in a store": newMemStore()} {
		t.Run(name, func(t *testing.T) {
			clk := bitetest.NewClock()
			o := session.SessionOptions{Keys: []bites.Key{key(1)}, Store: store}
			var before, logs logBuf
			old := visitApp(t, o, clk, &before, visitV1{Count: "three"})
			cookie := sessionCookie(t, old.Fresh().Do(post2("/set", "")))
			now := visitApp(t, o, clk, &logs, visitV2{Count: 3})
			warns := func() int { return strings.Count(logs.String(), "does not decode into") }
			for range 3 {
				if got := has(now, cookie); got != "false" {
					t.Fatalf("has = %s, want false", got)
				}
			}
			if warns() != 1 {
				t.Fatalf("%d warnings for three requests in one minute:\n%s", warns(), &logs)
			}
			for _, want := range []string{"NewSessions[visitV2]", "__Host-session", "/count"} {
				if !strings.Contains(logs.String(), want) {
					t.Errorf("the warning does not say %q:\n%s", want, &logs)
				}
			}
			if strings.Contains(logs.String(), "three") {
				t.Errorf("the warning holds the session's value:\n%s", &logs)
			}
			clk.Advance(59 * time.Second)
			has(now, cookie)
			if warns() != 1 {
				t.Fatalf("a second warning within the minute:\n%s", &logs)
			}
			clk.Advance(time.Second)
			has(now, cookie)
			if warns() != 2 {
				t.Fatalf("no warning after the minute:\n%s", &logs)
			}
		})
	}
}

func TestACookieSealedWithAKeyAnInstanceDoesNotHaveIsNoSessionAndACountedDebugLine(t *testing.T) {
	clk := bitetest.NewClock()
	var newLogs, oldLogs logBuf
	// The two-deploy rotation: an instance that only has the old key refuses what the new key seals.
	updated := visitApp(t, session.SessionOptions{Keys: []bites.Key{key(2), key(1)}}, clk, &newLogs, visitV2{Count: 1})
	behind := visitApp(t, session.SessionOptions{Keys: []bites.Key{key(1)}}, clk, &oldLogs, visitV2{Count: 1})
	cookie := sessionCookie(t, updated.Fresh().Do(post2("/set", "")))
	lines := func() int { return strings.Count(oldLogs.String(), "opens with none of the keys") }
	for range 3 {
		if got := has(behind, cookie); got != "false" {
			t.Fatalf("has = %s, want false", got)
		}
	}
	if lines() != 1 || !strings.Contains(oldLogs.String(), "level=DEBUG") || !strings.Contains(oldLogs.String(), "count=1") {
		t.Fatalf("want one Debug line with count=1 in the first minute:\n%s", &oldLogs)
	}
	clk.Advance(time.Minute)
	has(behind, cookie)
	if lines() != 2 || !strings.Contains(oldLogs.String(), "count=4") {
		t.Fatalf("want a second line with count=4:\n%s", &oldLogs)
	}
	// Deployed after the first step, with the new key second, the same instance reads it.
	var thenLogs logBuf
	ready := visitApp(t, session.SessionOptions{Keys: []bites.Key{key(1), key(2)}}, clk, &thenLogs, visitV2{Count: 1})
	if got := has(ready, cookie); got != "true" {
		t.Fatalf("has = %s with both keys", got)
	}
}

// noZero cannot be written as JSON at all, for a reason only its own error says.
type noZero struct{ ID string }

func (noZero) MarshalJSON() ([]byte, error) { return nil, errors.New("no zero value") }
func (*noZero) UnmarshalJSON([]byte) error  { return nil }

func TestARefusalOfATypeThatCannotBeEncodedSaysWhy(t *testing.T) {
	app := bites.New(bites.Options{})
	for name, construct := range map[string]func(){
		"NewSessions": func() { session.NewSessions[noZero](app, session.SessionOptions{Keys: []bites.Key{key(1)}}) },
		"NewSealer":   func() { seal.NewSealer[noZero]("token", key(1)) },
	} {
		if msg := recoverMessage(construct); !strings.Contains(msg, "cannot be encoded as JSON") || !strings.Contains(msg, "no zero value") {
			t.Errorf("%s refused with %q, which does not say why", name, msg)
		}
	}
}

func TestACookieSpelledAnotherWayIsNoSession(t *testing.T) {
	var logs logBuf
	c := visitApp(t, session.SessionOptions{Keys: []bites.Key{key(1)}}, bitetest.NewClock(), &logs, visitV2{Count: 33})
	cookie := sessionCookie(t, c.Fresh().Do(post2("/set", "")))
	if got := has(c, cookie); got != "true" {
		t.Fatalf("has = %s for the cookie as it was sent", got)
	}
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	_, value, _ := strings.Cut(cookie, "=")
	if len(value)%4 == 0 {
		t.Fatalf("%q has no unused bit: make the session's value one byte longer or shorter", value)
	}
	last := strings.IndexByte(alphabet, cookie[len(cookie)-1])
	if got := has(c, cookie[:len(cookie)-1]+string(alphabet[last^1])); got != "false" {
		t.Fatalf("has = %s for the cookie with an unused bit set, want false", got)
	}
}
