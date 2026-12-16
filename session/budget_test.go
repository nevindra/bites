package session_test

import (
	"context"
	"testing"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/internal/coreapi"
	"github.com/nevindra/bites/session"
)

type budgetCart struct {
	Items []string `json:"items"`
}

type budgetCartIn struct {
	S  session.Session[budgetCart]
	ID int64 `path:"id"`
}

// TestASessionCostsTheAllocationsADR0056Names measures a route that reads a session from its
// cookie, and one that also changes it with Set. The numbers ADR 0056 named before Set and Clear
// were saved after the handler (6 and 18, exactly) are held here as ceilings: the route now costs 5
// and 13, which TestARouteThatReadsOrSetsItsSessionAllocatesWhatTheSessionRouteOfADR0056Names holds
// exactly.
func TestASessionCostsTheAllocationsADR0056Names(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	var k bites.Key
	for i := range k {
		k[i] = byte(i + 1)
	}
	// A cookie made by the same keys: the save a handler's Set causes, on a session made from nothing.
	seedApp := bites.New(bites.Options{})
	made, err := coreapi.TryGetSession[bites.App, bites.SetCookie]().Issue(seedApp, session.NewSessions[budgetCart](seedApp, session.SessionOptions{Keys: []bites.Key{k}}), budgetCart{Items: []string{"tea", "milk"}})
	if err != nil {
		t.Fatal(err)
	}
	c := made
	cookie := "Cookie: " + c.Name + "=" + c.Value + "\r\n"
	get := func(target string) []byte {
		return []byte("GET " + target + " HTTP/1.1\r\nHost: x\r\n" + cookie + "\r\n")
	}
	read := memRigWith(t, nil, func(a *bites.App) {
		session.NewSessions[budgetCart](a, session.SessionOptions{Keys: []bites.Key{k}})
		a.Public().Get("/c/{id}", func(_ context.Context, in budgetCartIn) (budgetCart, error) { v, _ := in.S.Get(); return v, nil })
	})
	gotRead := keepAlive(t, read, get("/c/1"), "HTTP/1.1 200 OK")
	saved := memRigWith(t, nil, func(a *bites.App) {
		session.NewSessions[budgetCart](a, session.SessionOptions{Keys: []bites.Key{k}})
		a.Public().Get("/c/{id}", func(_ context.Context, in budgetCartIn) (budgetCart, error) {
			v, _ := in.S.Get()
			in.S.Set(v)
			return v, nil
		})
	})
	gotSave := keepAlive(t, saved, get("/c/1"), "HTTP/1.1 200 OK")
	t.Logf("a session read from its cookie: %v allocations per request; read and changed with Set: %v", gotRead, gotSave)
	// ADR 0056 names 6 for a read and 18 for a read and a save, for a budgetCart of two items; they
	// are held as the most the route may cost. Read: the slab and the context, the session's state
	// with the cookie opened in it, and what decoding a budgetCart of two items allocates (the slice
	// and its two strings). Set: the encoding, the sealing and the base64 text, and the Set-Cookie
	// value the framework adds to the head after the handler.
	if gotRead > 6 {
		t.Errorf("a session read: allocs/request = %v, want at most 6", gotRead)
	}
	if gotSave > 18 {
		t.Errorf("a session read and changed with Set: allocs/request = %v, want at most 18", gotSave)
	}
}

// The session rows of ADR 0003 (D10's gate): a route whose Input asks for the Session[T] that
// NewSessions provides, and only reads it with Get or also changes it with Set. Before Get, Set and
// Clear were saved after the handler, the session route cost 6 for a request with its cookie that
// read the session, 18 for one that also saved it, 2 for a request with no cookie that read it and
// 13 for one that saved a new session (a T of two strings in a slice, measured with these four
// requests on the tree before NewSessions took the app, 2026-12-04). It costs 5, 13, 3 and 10 now:
// the three that are at or under their number are what D10 asked for, and the request with no
// cookie that only reads costs one more, because its session has a state for a Set to write to.
func TestARouteThatReadsOrSetsItsSessionAllocatesWhatTheSessionRouteOfADR0056Names(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	var k bites.Key
	for i := range k {
		k[i] = byte(i + 1)
	}
	seedApp := bites.New(bites.Options{})
	made, err := coreapi.TryGetSession[bites.App, bites.SetCookie]().Issue(seedApp, session.NewSessions[budgetCart](seedApp, session.SessionOptions{Keys: []bites.Key{k}}), budgetCart{Items: []string{"tea", "milk"}})
	if err != nil {
		t.Fatal(err)
	}
	seed := made
	get := func(cookie bool) []byte {
		line := ""
		if cookie {
			line = "Cookie: " + seed.Name + "=" + seed.Value + "\r\n"
		}
		return []byte("GET /c/1 HTTP/1.1\r\nHost: x\r\n" + line + "\r\n")
	}
	for _, tc := range []struct {
		name         string
		cookie, set  bool
		before, want float64
	}{
		{"a session read with Get", true, false, 6, 5},
		{"a session read with Get and changed with Set", true, true, 18, 13},
		{"a new session read with Get", false, false, 2, 3},
		{"a new session made with Set", false, true, 13, 10},
	} {
		c := memRigWith(t, nil, func(a *bites.App) {
			session.NewSessions[budgetCart](a, session.SessionOptions{Keys: []bites.Key{k}})
			a.Public().Get("/c/{id}", func(_ context.Context, in budgetCartIn) (budgetCart, error) {
				v, _ := in.S.Get()
				if tc.set {
					in.S.Set(v)
				}
				return v, nil
			})
		})
		got := keepAlive(t, c, get(tc.cookie), "HTTP/1.1 200 OK")
		t.Logf("%s: %v allocations per request (%v before)", tc.name, got, tc.before)
		if got != tc.want {
			t.Errorf("%s: allocs/request = %v, want exactly %v (ADR 0003)", tc.name, got, tc.want)
		}
	}
}
