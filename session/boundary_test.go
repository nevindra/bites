package session_test

import (
	"math"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/session"
)

// The rows of the boundary table (issue #215) for MaxAge, RefreshAfter and MaxLifetime of
// SessionOptions: each holds at the number and one second past it, without a Store (the cookie
// carries the session) and with one.

// longest is the longest MaxAge and MaxLifetime New takes: the most whole seconds a Duration
// holds, which an application writes to say a session does not end.
const longest = math.MaxInt64 / time.Second * time.Second

// live reports whether the session of cookie is still there, without saving it.
func live(t *testing.T, o session.SessionOptions, waits ...time.Duration) (held []bool) {
	t.Helper()
	srv, clk := cartApp(t, o)
	cookie := sessionCookie(t, srv.Fresh().Do(add("tea", "")).Expect(200))
	for _, wait := range waits {
		clk.Advance(wait)
		r := srv.Fresh().Do(show(cookie)).Expect(200)
		held = append(held, r.Text() == `{"new":false,"items":["tea"]}`)
		if next := r.Get("set-cookie"); next != "" {
			cookie = sessionCookie(t, r)
		}
	}
	return held
}

// SessionOptions.MaxAge: "how long a session lives after its last Set; 24 hours when zero."
// The longest rows move the clock 1000 hours, not to the end.
func TestSessionOptionsMaxAgeHoldsAtItAndOnePastIt(t *testing.T) {
	for _, m := range []struct{ set, stated time.Duration }{
		{2 * time.Second, 2 * time.Second}, {0, 24 * time.Hour}, {longest, longest},
	} {
		for name, store := range map[string]session.SessionStore{"cookie": nil, "Store": newMemStore()} {
			t.Run("MaxAge "+m.stated.String()+", "+name, func(t *testing.T) {
				o := session.SessionOptions{Keys: []bites.Key{key(1)}, MaxAge: m.set, Store: store}
				before := min(m.stated-time.Second, 1000*time.Hour)
				if got := live(t, o, before); !got[0] {
					t.Fatalf("MaxAge %v: the session was gone after %v", m.stated, before)
				}
				if m.stated-time.Second == before {
					if got := live(t, o, m.stated+time.Second); got[0] {
						t.Fatalf("MaxAge %v: the session was still there a second past it", m.stated)
					}
				}
			})
		}
	}
}

// SessionOptions.RefreshAfter: "moves the expiry of a session saved more than RefreshAfter ago
// ... It must be under MaxAge". MaxLifetime: "the longest a session lives from the Set that made
// it, however much it slides ... zero then means 30 days, or MaxAge when that is longer. It must
// be at least MaxAge".
func TestSessionOptionsRefreshAfterAndMaxLifetimeHoldAtThemAndOnePastThem(t *testing.T) {
	const day = 24 * time.Hour
	t.Run("RefreshAfter of MaxAge less a second slides a session used after it", func(t *testing.T) {
		o := session.SessionOptions{Keys: []bites.Key{key(1)}, MaxAge: time.Hour, RefreshAfter: time.Hour - time.Second}
		if got := live(t, o, time.Hour-time.Second, time.Hour-time.Second); !got[0] || !got[1] {
			t.Fatalf("a session used every RefreshAfter lived %v", got)
		}
		if got := live(t, o, time.Hour-2*time.Second, time.Hour-2*time.Second); !got[0] || got[1] {
			t.Fatalf("a session used a second before RefreshAfter lived %v, want it not to have slid", got)
		}
	})
	for _, m := range []struct {
		name   string
		life   time.Duration
		stated time.Duration
	}{{"the default of 30 days", 0, 30 * day}, {"of MaxAge", day, day}, {"of 40 days", 40 * day, 40 * day}, {"of the longest", longest, longest}} {
		t.Run("MaxLifetime "+m.name, func(t *testing.T) {
			o := session.SessionOptions{Keys: []bites.Key{key(1)}, MaxAge: day, RefreshAfter: day / 2, MaxLifetime: m.life}
			used := int(min(m.stated, 50*day) / (day / 2))
			waits := make([]time.Duration, used+1)
			for i := range waits {
				waits[i] = day/2 + time.Millisecond
			}
			waits[used-1] = day/2 - time.Duration(used)*time.Millisecond - time.Second // a second before the end
			for i, held := range live(t, o, waits[:used]...) {
				if !held {
					t.Fatalf("MaxLifetime %v: the session was gone at use %d of %d, before its end", m.stated, i+1, used)
				}
			}
			if m.stated > 50*day {
				return
			}
			waits[used] = 2 * time.Second
			if got := live(t, o, waits...); got[used] {
				t.Fatalf("MaxLifetime %v: the session was still there past it", m.stated)
			}
		})
	}
	t.Run("RefreshAfter of the longest MaxAge less a second keeps the session", func(t *testing.T) {
		for _, store := range []session.SessionStore{nil, newMemStore()} {
			o := session.SessionOptions{Keys: []bites.Key{key(1)}, MaxAge: longest, RefreshAfter: longest - time.Second, Store: store}
			if got := live(t, o, 1000*time.Hour, 1000*time.Hour); !got[0] || !got[1] {
				t.Fatalf("a session of the longest MaxAge lived %v", got)
			}
		}
	})
	for _, m := range []struct {
		name    string
		o       session.SessionOptions
		refused bool
	}{
		{"RefreshAfter of MaxAge", session.SessionOptions{MaxAge: time.Hour, RefreshAfter: time.Hour}, true},
		{"RefreshAfter past MaxAge", session.SessionOptions{MaxAge: time.Hour, RefreshAfter: time.Hour + time.Second}, true},
		{"MaxLifetime a second under MaxAge", session.SessionOptions{MaxAge: time.Hour, RefreshAfter: time.Minute, MaxLifetime: time.Hour - time.Second}, true},
		{"MaxAge of a second and a nanosecond", session.SessionOptions{MaxAge: time.Second + 1}, true},
		{"MaxAge of MaxInt64", session.SessionOptions{MaxAge: math.MaxInt64}, true},
	} {
		t.Run(m.name+" is refused", func(t *testing.T) {
			defer func() {
				if r := recover(); (r != nil) != m.refused {
					t.Fatalf("refused %v, want %v (%v)", r != nil, m.refused, r)
				}
			}()
			m.o.Keys = []bites.Key{key(1)}
			session.NewSessions[Cart](bites.New(bites.Options{}), m.o)
		})
	}
}
