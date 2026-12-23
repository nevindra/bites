// Package session keeps a value of an application's type for a browser across requests, sealed in
// a cookie or kept in a Store with only its sealed id in the cookie (ADR 0056, ADR 0124).
//
//	session.NewSessions[Login](app, session.SessionOptions{Keys: keys})
package session

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/internal/contract"
	"github.com/nevindra/bites/internal/coreapi"
	"github.com/nevindra/bites/internal/realtimehook"
	"github.com/nevindra/bites/internal/roundtrip"
)

// Sessions (ADR 0056): a value of the application's type T kept for a browser across requests,
// sealed with AES-256-GCM in a cookie, or kept in a SessionStore with only a sealed id in the
// cookie. NewSessions gives the app a Provider of Session[T] and one of T. A handler reads the
// session with Get and changes it with Set and Clear, which the framework saves after the handler
// returns and sends as the answer's Set-Cookie, so the response still comes only from the return
// value (ADR 0009) and the one change a handler makes outside it is the one it stated by calling
// Set or Clear.

// What this package needs of the core, fetched typed once (internal/coreapi).
var (
	appAPI          = coreapi.GetApp[bites.App]()
	reqAPI          = coreapi.GetReq[bites.App, bites.Request]()
	appLog          = appAPI.Log
	appClock        = appAPI.Clock
	checked         = appAPI.Checked
	providerOf      = appAPI.ProviderOf
	sessionByCookie = appAPI.SessionByCookie
	uses            = appAPI.Uses
	amendProvider   = appAPI.AmendProvider
	appContext      = appAPI.Context
	cookieText      = coreapi.GetCookies[bites.SetCookie]().CookieText
	headersOf       = reqAPI.Headers
	markPrivate     = reqAPI.MarkPrivate
	varyCookie      = reqAPI.VaryCookie
)

// refuse panics with a *bites.RegistrationError for NewSessions given a configuration that cannot
// work (ADR 0007), naming the application's line.
func refuse(fn, format string, args ...any) {
	coreapi.Fail(fn + ": " + fmt.Sprintf(format, args...) + "\n\tregistered at " + coreapi.Where())
}

// maxCookieLen is what a browser keeps of one cookie, name, value and attributes together.
const maxCookieLen = 4096

// oneSpelling is base64url that refuses a last character with unused bits set, so a cookie has one
// text.
var oneSpelling = base64.RawURLEncoding.Strict()

// SessionOptions configures NewSessions.
type SessionOptions struct {
	// Keys are the keys that seal and open session cookies (bites.Key, 32 random bytes; a Key is
	// read from settings with ParseKey). The first seals and every one opens, so a key is rotated
	// in two deploys, because an instance that has not been updated yet refuses what an updated one
	// seals with a key it does not have: add the new key after the old one and deploy, then move it
	// first and deploy. Drop the old one once the longest session sealed with it has expired. A
	// cookie no key opens is no session, logged at Debug with a count. Required: none, a zero Key,
	// or the same Key twice is refused. Keep them out of the source, as any secret.
	Keys []bites.Key

	// Cookie is the cookie's name: "__Host-session" when empty, a prefix that makes the browser
	// refuse the cookie from anywhere but this host over HTTPS, so a sibling subdomain cannot plant
	// one; "session" when Domain, a Path other than "/" or NotSecure rule the prefix out. The API
	// document states the cookie under this name on every route that asks for the session's T, so
	// the name is written here and nowhere else.
	Cookie string

	// MaxAge is how long a session lives after its last Set; 24 hours when zero. Set seals its
	// own time in the cookie and every request checks it against the MaxAge in force, besides
	// MaxAge being the cookie's Max-Age, so a browser that keeps the cookie longer does not keep
	// the session, and a MaxAge shortened in a deploy applies to the cookies already out.
	MaxAge time.Duration

	// Path and Domain are the cookie's; Path is "/" and Domain is the host alone when empty.
	Path, Domain string

	// SameSite is the cookie's; Lax when zero (ADR 0043).
	SameSite bites.SameSite

	// NotSecure drops the cookie's Secure attribute. Browsers treat localhost as secure, so
	// development over plain HTTP does not need it.
	NotSecure bool

	// Store keeps sessions on the server; the cookie then holds a sealed random id. When nil the
	// value itself is sealed in the cookie, which needs no storage and cannot be revoked before it
	// expires. A Store with a lifetime (a table, a sweep, a check at start) is given to app.Manage
	// too, or Check refuses the app.
	Store SessionStore

	// RefreshAfter makes a session slide: a request whose session was saved more than RefreshAfter
	// ago gets its expiry moved by the framework, so a session in use lives MaxAge from its last use
	// and one left alone still expires. It is done after the handler returns, and only when the
	// answer's status is under 400 and the handler did not Set or Clear the session: with a Store by
	// SessionStore.Touch, which changes the expiry and nothing else and never recreates a session
	// that ended meanwhile (no cookie is sent then), and with no Store by sealing the value as the
	// request loaded it again. A WebSocket's handshake is not refreshed. Zero means never: a
	// session lives MaxAge from the handler's last Set. It must be under MaxAge; MaxAge/2 saves a
	// session at most twice a MaxAge. A refresh that fails (the Store's error) is logged at Warn
	// and the answer goes out without a new cookie.
	RefreshAfter time.Duration

	// MaxLifetime is the longest a session lives from the Set that made it, however much it slides
	// (RefreshAfter): the sign-in time is sealed in the cookie and a slide never moves it, so a
	// cookie that is stolen and kept in use still ends. It is read only when RefreshAfter is set;
	// zero then means 30 days, or MaxAge when that is longer. It must be at least MaxAge, and is
	// refused without RefreshAfter, because a session that does not slide already ends MaxAge after
	// its Set. A Set starts the lifetime again, so Set on sign-in and not on every request. A
	// session sealed before MaxLifetime was lowered is judged by the value in force now.
	MaxLifetime time.Duration

	// Sockets is what closes the WebSockets of an owner when Sessions.RevokeOwner ends the owner's
	// sessions (ADR 0056): a *realtime.SocketOwners, the one the routes Add their sockets to, so
	// "sign out everywhere" and a disabled User end the sockets a session opened, which are
	// authenticated once, at the handshake. Nil closes none: a socket then lives until its client
	// or the server ends it. It needs a T with a SessionOwner method, as RevokeOwner does, and is
	// refused without one. The broker of the SocketOwners is given to app.Manage, or Check refuses
	// the app.
	Sockets SocketCloser
}

// SocketCloser closes the open WebSockets of one owner, on every instance of the app. A
// *realtime.SocketOwners is one: give it as SessionOptions.Sockets and Sessions.RevokeOwner closes
// the owner's sockets with CloseUnauthorized (4401) after it ends the sessions. The owner is the
// string the routes gave SocketOwners.Add, the same SessionOwner returns. It returns how many
// sockets of this instance it closed.
type SocketCloser interface {
	Close(owner string, status uint16, reason string) (int, error)
}

// SessionStore keeps sessions on the server (Redis, Postgres), for sessions too large for a
// cookie or that must be revoked at once. An id is 22 characters of base64url over 16 random
// bytes, made by the framework.
//
// An owner is the User a session belongs to (ADR 0056): the string the session type's
// SessionOwner method returns, "" for a type that has none. The store keeps its own index from an
// owner to its ids; how it does that (a column, a Redis set) is its own. The store is told no
// tenant or other column: what it needs beyond the owner it reads from its own rows of that owner.
// bitetest.TestSessionStore checks a store against every method here.
type SessionStore interface {
	// Load returns the data saved for id, and false when there is none or it has expired. Whether
	// it has expired is judged on bites.Now(ctx), the clock that computed expires, and not on the
	// store's own or a database's.
	Load(ctx context.Context, id string) (data []byte, found bool, err error)
	// Save keeps data for id until expires under owner, replacing what id had, owner included. An
	// empty owner is a session no owner can reach: it is kept, and DeleteOwner never finds it.
	Save(ctx context.Context, id, owner string, data []byte, expires time.Time) error
	// Renew is Save of the new id, made only when old holds a session that has not expired on
	// bites.Now(ctx), and says whether it did. It is how a Set from a session the request loaded
	// is kept: when old has nothing it writes nothing and returns false, since the session ended
	// (Sessions.RevokeOwner, a Clear or a Set elsewhere) since the request loaded it. The look at
	// old and the write of id are one atomic step for every instance: a delete of old is either
	// seen, or comes after the write and, for an owned session, finds id under the owner too. It
	// leaves old as it was: the framework deletes it once the answer carries the new cookie. An
	// error is the store failing.
	Renew(ctx context.Context, old, id, owner string, data []byte, expires time.Time) (kept bool, err error)
	// Touch moves the expiry of id to expires and changes nothing else: neither the data nor the
	// owner. It is how a session slides (SessionOptions.RefreshAfter), and it must never create a
	// row: when id has nothing, or has expired on bites.Now(ctx), it returns found false and
	// writes nothing, so a session that was deleted (Sessions.RevokeOwner, Clear, Set) stays
	// deleted when a request that loaded it earlier slides it afterwards. It returns an error
	// only when the store failed; a missing id is (false, nil).
	Touch(ctx context.Context, id string, expires time.Time) (found bool, err error)
	// Delete forgets id. Deleting an id that has nothing is not an error.
	Delete(ctx context.Context, id string) error
	// DeleteOwner forgets every session of owner but the one whose id is keep, and returns how
	// many it forgot. An empty keep keeps none (Sessions.RevokeOwner); a keep that is not a
	// session of owner keeps nothing of owner's either (Session.RevokeOthers). An owner with no
	// session is (0, nil), not an error.
	DeleteOwner(ctx context.Context, owner, keep string) (int, error)
}

// Sessions is the sessions of type T an app keeps (ADR 0056). Make one with NewSessions, which
// registers the Providers a handler reads the session through, and keep it for what a handler is
// not in: Sessions.RevokeOwner, and bitetest's Client.ActingAs.
//
//	carts := session.NewSessions[Cart](app, session.SessionOptions{Keys: keys})
type Sessions[T any] struct {
	a      *bites.App
	keys   []*sessionKey // SessionOptions.Keys, the first seals
	name   string
	maxAge time.Duration
	cookie bites.SetCookie // the attributes every cookie it sets has
	aad    []byte          // the cookie's name, the additional data of every seal
	attrs  int             // the length of the Set-Cookie value of an empty session cookie
	store  SessionStore
	socks  SocketCloser   // SessionOptions.Sockets, closed by RevokeOwner; nil for none
	owner  func(T) string // T's SessionOwner, nil when T states none
	slide  time.Duration  // SessionOptions.RefreshAfter; zero for none
	life   time.Duration  // SessionOptions.MaxLifetime in force; zero when the session does not slide
	label  string         // "NewSessions[Login]", the verb of every refusal, log line and 500 of these sessions
	noSess error          // the 401 of a request whose session holds no T, made once

	unread      perMinute    // the Warn of a session that does not decode into T
	noKey       perMinute    // the Debug of a cookie that no key opens
	noKeyCookie atomic.Int64 // how many such cookies came since the app started
}

// perMinute lets one log line through a minute, on the app's clock. The zero value lets the first
// through.
type perMinute struct{ next atomic.Int64 }

func (p *perMinute) due(now time.Time) bool {
	n, next := now.UnixNano(), p.next.Load()
	return n >= next && p.next.CompareAndSwap(next, n+int64(time.Minute))
}

// Session is the session of the request (ADR 0056): the value T the application keeps for a
// browser, and the way to change it. An Input asks for it as an untagged field of the type
// Session[T], which the Provider NewSessions registered fills with the session the request's
// cookie holds, or with an empty one when it holds none. Get reads it; Set and Clear change it,
// and the framework saves the change and sends the cookie after the handler returns, so a handler
// has no cookie to put in its answer and cannot forget to. Nothing is saved when the answer is
// an error (a status of 400 or more): a session changes only with an answer that succeeded.
//
// A Session is a handle on its request's session: copy it freely within the handler, but do not
// keep it past the answer. A Set or Clear on it after the handler returned changes nothing, and,
// when the answer succeeded, is logged (an answer of 400 or more saved nothing anyway). It is not safe for use from several goroutines at once.
type Session[T any] struct {
	st *sessionState[T]
}

// sessionState is the session of one request, made by the Provider of Session[T] and never
// pooled: it is what a handler's copy of the Session and the framework's step after the handler
// both point to.
type sessionState[T any] struct {
	s     *Sessions[T]
	val   T         // the value Get answers: the loaded one, or the one Set or Clear left
	id    string    // the store's id, when the session came from a store
	since time.Time // when the session was made by a Set, as its cookie says; zero for a new one
	found bool      // the request came with a session
	has   bool      // the session holds a value now (found, or Set since)
	// due is what the cookie sealed (the JSON of T, or the store id) when the session is due for a
	// refresh, and nil otherwise. It is kept so a refresh seals the value as the request loaded it,
	// not one the handler changed in place and never Set.
	due []byte

	mu   sync.Mutex
	op   sessionOp
	done bool // the framework's step after the handler has run
}

// sessionOp is the change a handler asked for.
type sessionOp uint8

const (
	opNone sessionOp = iota
	opSet
	opSetFresh // Set after Clear: create a fresh session via Store.Save, deleting any old id on settle
	opClear
)

// boxBuf is the room a session's state carries for the decoded cookie, so a request whose cookie
// is no longer than that decodes it without an allocation of its own (ADR 0003).
const boxBuf = 256

// sessionBox is the one allocation a request with a session makes for it: the state and the
// buffer the cookie is opened in.
type sessionBox[T any] struct {
	sessionState[T]
	buf [boxBuf]byte
}

// Get returns the session's value and whether the session holds one: false for a request that
// came with no session (no cookie, one that did not open with any key, one past its MaxAge), and
// after Clear. A Set or Clear made earlier in the same request shows: Get answers what the session
// will hold when the answer is sent.
func (s Session[T]) Get() (T, bool) {
	st := s.st
	if st == nil {
		var zero T
		return zero, false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.val, st.has
}

// Set makes v the session's value, under a new session id, and saves it after the handler returns:
// the sealed cookie, or with a Store the row and a cookie of the sealed id. The old id is deleted
// once the answer carries the new cookie, so an id that someone planted or saw before cannot follow
// the session up (session fixation): a sign-in has one call to make, and it is the safe one. The
// session lives for MaxAge from the save. It saves nothing when the answer is an error (a status
// of 400 or more); when a middleware turns the answer into one after the handler, the new row is
// deleted and the old cookie keeps opening the session as it was, with a Warn. When the cookie
// would be over 4096 bytes or the Store fails to save, the answer is a 500 that names the session
// and says the cause is in the log (keep less in the session, or give SessionOptions a Store); a
// failure to delete the old id, which comes after the answer is decided, is logged at Error.
// Calling it twice keeps the last value; a Clear after a Set wins, and a Set after a Clear
// starts a fresh session again: with a Store, a plain Set on a loaded session renews the existing
// row (Store.Renew) and answers 401 if that row ended while the request ran, whereas Clear before
// Set saves a new session (Store.Save) regardless of whether the incoming cookie's row still
// exists (for sign-in or password reset after RevokeOwner) and deletes any remaining old id once
// the new cookie is sent. Set on a Session that no NewSessions Provider filled panics, naming what
// to change.
func (s Session[T]) Set(v T) {
	st := s.must("Set")
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.late("Set") {
		return
	}
	if st.op == opClear || st.op == opSetFresh {
		st.op = opSetFresh
	} else {
		st.op = opSet
	}
	st.val, st.has = v, true
}

// Clear ends the session after the handler returns: it deletes it from the Store and sends the
// cookie that deletes it from the browser. Without a Store a copy of the old cookie taken before
// Clear still opens until it expires; a session that must be revocable needs a Store. It clears
// nothing when the answer is an error (a status of 400 or more), so a handler that signs a User
// out and then fails leaves them signed in. Clear on a Session that no NewSessions Provider
// filled panics, naming what to change.
func (s Session[T]) Clear() {
	st := s.must("Clear")
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.late("Clear") {
		return
	}
	var zero T
	st.val, st.has, st.op = zero, false, opClear
}

// must is the state of a Session a Provider filled, or a panic that says what to change: a
// Session made by hand has nowhere to keep a change, and ignoring it would sign no one in.
func (s Session[T]) must(verb string) *sessionState[T] {
	if s.st == nil {
		panic(fmt.Sprintf("bites: %s on a Session that NewSessions did not provide: take the Session[%s] as a field of the Input, which the app fills, and not as a value made by hand", verb, coreapi.TypeLabel(reflect.TypeFor[T]())))
	}
	return s.st
}

// late reports whether the answer has been sent, and logs that a change made after it is lost.
// The lock is held.
func (st *sessionState[T]) late(verb string) bool {
	if !st.done {
		return false
	}
	appLog(st.s.a).Warn("bites: "+st.s.label+": "+verb+" was called on a Session after its handler returned, so nothing was saved: call it inside the handler, before it returns", "cookie", st.s.name)
	return true
}

// StoreID is the id the session has in its Store, the 22 characters the Store was given by Load,
// Save, Renew, Touch and Delete: what an application keys a row on when something should live
// and die with a browser's session (a push subscription, a list of "your sessions" with this one
// marked, a lock or a draft per session). It is empty for a session with no Store (a cookie holds
// the whole value), for a new session, and for one that no NewSessions Provider filled. It is the
// id the request came with: a Set gives the session a new id after the handler returns, which the
// handler does not learn, and the old id goes with it, so a row that hangs off the old id goes
// with it. The id is a secret of the same kind as the cookie that names it, so it is not logged or
// sent to the browser.
func (s Session[T]) StoreID() string {
	if s.st == nil {
		return ""
	}
	return s.st.id
}

// IsNew reports whether the request came with no session: no cookie, one that did not open, or
// one that had expired. It answers for the request as it came, so it stays true after a Set; Get
// answers for the session as the handler has left it.
func (s Session[T]) IsNew() bool { return s.st == nil || !s.st.found }

// sealed plaintext: a mode byte, the issue time in Unix seconds (moved by every slide), the time
// of the Set that made the session (never moved by a slide), then the JSON of T or the store id.
// The cookie value is the epoch of its key, the nonce and the AES-GCM output (sessionKey).
const (
	modeCookie byte = 'c'
	modeStore  byte = 's'
	sealHead        = 1 + 8 + 8
	nonceLen        = 12
	epochLen        = 4
	storeIDLen      = 16
)

// keyEpoch is how long one derived key seals: an hour. A key is derived for each cookie name and
// hour from a Key with HKDF-SHA256, so a seal never shares its AES key with one made in another
// hour, and the 2^32 random-nonce seals NIST allows a key (SP 800-38D) are a million a second, not
// a thousand (ADR 0056). Opening reads the epoch from the cookie, derives the key once and keeps
// it, for the epochs a cookie that has not expired can have.
const keyEpoch = time.Hour

// cachedAEAD holds the two most recent hour epochs for lock-free hot-path lookups.
type cachedAEAD struct {
	curEpoch  uint32
	cur       cipher.AEAD
	prevEpoch uint32
	prev      cipher.AEAD
}

// sessionKey is one SessionOptions key and the AEADs derived from it, one for each hour.
type sessionKey struct {
	raw  bites.Key
	fast atomic.Pointer[cachedAEAD]
	mu   sync.RWMutex
	by   map[uint32]cipher.AEAD
}

// aead is the AES-256-GCM for epoch under this key and cookie name, derived on first use. lo is
// the oldest epoch still wanted: older ones are dropped, which bounds the map by the MaxAge.
func (k *sessionKey) aead(name string, epoch, lo uint32) cipher.AEAD {
	if c := k.fast.Load(); c != nil {
		if c.cur != nil && c.curEpoch == epoch {
			return c.cur
		}
		if c.prev != nil && c.prevEpoch == epoch {
			return c.prev
		}
	}
	k.mu.RLock()
	g := k.by[epoch]
	k.mu.RUnlock()
	if g != nil {
		return g
	}
	var info [epochLen]byte
	binary.BigEndian.PutUint32(info[:], epoch)
	okm, err := hkdf.Key(sha256.New, k.raw[:], nil, "bites/session/v1\x00"+name+"\x00"+string(info[:]), 32)
	if err != nil {
		panic(err) // unreachable: 32 bytes are far under what HKDF-SHA256 gives
	}
	b, _ := aes.NewCipher(okm)
	g, _ = cipher.NewGCM(b)
	k.mu.Lock()
	if k.by == nil {
		k.by = map[uint32]cipher.AEAD{}
	}
	for e := range k.by {
		if e < lo {
			delete(k.by, e)
		}
	}
	if prev := k.by[epoch]; prev != nil {
		g = prev
	} else {
		k.by[epoch] = g
	}
	k.updateFastLocked(epoch, g)
	k.mu.Unlock()
	return g
}

func (k *sessionKey) updateFastLocked(epoch uint32, g cipher.AEAD) {
	c := k.fast.Load()
	switch {
	case c == nil || c.cur == nil:
		k.fast.Store(&cachedAEAD{curEpoch: epoch, cur: g})
	case epoch > c.curEpoch:
		k.fast.Store(&cachedAEAD{curEpoch: epoch, cur: g, prevEpoch: c.curEpoch, prev: c.cur})
	case epoch < c.curEpoch && (c.prev == nil || epoch > c.prevEpoch):
		k.fast.Store(&cachedAEAD{curEpoch: c.curEpoch, cur: c.cur, prevEpoch: epoch, prev: g})
	}
}

// NewSessions makes the sessions of type T for app, and registers the two Providers a handler
// reads them through: one of Session[T], which a handler asks for to Get, Set or Clear the
// session, and one of T itself, which a handler or another Provider asks for when it needs the
// signed-in value and answers a 401 (wrapping ErrNoCredential, so Opt[T] and AnyOf treat it as
// absent) for a request whose session holds none. A User Provider is then
//
//	app.Provide(func(ctx context.Context, l Login) (User, error) { ... })
//
// with no Get and no branch. The API document states the session cookie, by the name in
// SessionOptions.Cookie, as the credential of every route that asks for T, directly or through
// another Provider or a policy; a route that asks for Session[T] alone, a sign-in, is documented
// as needing none.
//
// It panics, naming where it was called, when app is nil or has been checked, when T is not a
// named type (every untagged Input field of that type would ask for the Provider, so a string or a
// struct{...} would be taken for it), when app already has sessions of T or another Provider of T
// or Session[T], when another NewSessions on app already uses the same resolved cookie name (set a
// distinct SessionOptions.Cookie on each), when there is no key, a Key is all zeros or is given
// twice, the cookie name is not a token or its prefix cannot hold with the other options, MaxAge
// is negative or not whole seconds, RefreshAfter is not under MaxAge, SameSite is None without
// Secure, T cannot be encoded as JSON, or T states an owner (a SessionOwner method) and Store is
// missing, or the method is not func() string on T.
func NewSessions[T any](app *bites.App, o SessionOptions) *Sessions[T] {
	t := reflect.TypeFor[T]()
	fn := "NewSessions[" + coreapi.TypeLabel(t) + "]"
	where := coreapi.Where()
	if app == nil {
		refuse(fn, "the app is nil: give the *App the sessions are for, as session.NewSessions[%s](app, session.SessionOptions{...})", coreapi.TypeLabel(t))
	}
	if checked(app) {
		refuse(fn, "called after Check, which has compiled every route already, so the routes that ask for Session[%[1]s] would not have it: call NewSessions before Check, ListenAndServe, Serve or bitetest.New", coreapi.TypeLabel(t))
	}
	switch {
	case t.Name() == "" || t.PkgPath() == "":
		refuse(fn, "the session's type %s is not a type of your own, and every untagged field of that type in an Input would ask for the session: give it a name, as type Login struct{ UserID string }", t)
	case t.Kind() == reflect.Interface:
		refuse(fn, "the session's type %s is an interface, which cannot be decoded from a cookie: give a struct of plain fields", coreapi.TypeLabel(t))
	}
	if owner, at, ok := providerOf(app, t); ok {
		if strings.HasPrefix(owner, "NewSessions[") {
			refuse(fn, "the app already has sessions of %s, registered at %s: use a distinct session type and SessionOptions.Cookie for each NewSessions", coreapi.TypeLabel(t), at)
		}
		refuse(fn, "the app already has a Provider of %s (at %s); NewSessions provides both Session[%[1]s] and %[1]s, so remove that Provide or use a distinct session type", coreapi.TypeLabel(t), at)
	}
	if _, at, ok := providerOf(app, reflect.TypeFor[Session[T]]()); ok {
		refuse(fn, "the app already has a Provider of Session[%s] (at %s); NewSessions provides Session[%[1]s] itself, so remove that Provide", coreapi.TypeLabel(t), at)
	}
	if len(o.Keys) == 0 {
		refuse(fn, "Keys is empty: give at least one Key of 32 random bytes (crypto/rand), kept outside the source")
	}
	s := &Sessions[T]{a: app, store: o.Store, label: fn}
	for i, k := range o.Keys {
		if k == (bites.Key{}) {
			refuse(fn, "Keys[%d] is all zeros, a placeholder and not a key: generate 32 random bytes with crypto/rand, or read one from your settings with bites.ParseKey", i)
		}
		for j := range i {
			if subtle.ConstantTimeCompare(k[:], o.Keys[j][:]) == 1 {
				refuse(fn, "Keys[%d] is the same key as Keys[%d]", i, j)
			}
		}
		s.keys = append(s.keys, &sessionKey{raw: k})
	}
	path := o.Path
	if path == "" {
		path = "/"
	}
	name := o.Cookie
	if name == "" {
		name = "__Host-session"
		if o.Domain != "" || path != "/" || o.NotSecure {
			name = "session"
		}
	}
	if !coreapi.ValidCookieName(name) {
		refuse(fn, "Cookie %q is not a cookie name: use an HTTP token", name)
	}
	if strings.HasPrefix(name, "__Host-") && (o.Domain != "" || path != "/" || o.NotSecure) {
		refuse(fn, "Cookie %q has the __Host- prefix, which browsers accept only with Secure, Path=/ and no Domain: drop the prefix or those options", name)
	}
	if strings.HasPrefix(name, "__Secure-") && o.NotSecure {
		refuse(fn, "Cookie %q has the __Secure- prefix, which browsers accept only with Secure: drop the prefix or NotSecure", name)
	}
	if owner, at, ok := sessionByCookie(app, name); ok {
		refuse(fn, "Cookie %q is already used by %s (at %s), so the two sessions would overwrite each other's cookie: set a distinct SessionOptions.Cookie on each NewSessions", name, owner, at)
	}
	if o.SameSite == bites.NoSameSite && o.NotSecure {
		refuse(fn, "SameSite is None without Secure, which browsers reject: drop NotSecure")
	}
	if strings.ContainsAny(path, ";\r\n") || strings.ContainsAny(o.Domain, ";\r\n") {
		refuse(fn, "Path or Domain has a character a cookie attribute cannot carry")
	}
	if o.MaxAge < 0 || o.MaxAge%time.Second != 0 {
		refuse(fn, "MaxAge is %v, which is not a whole number of seconds: give zero for 24 hours, or whole seconds", o.MaxAge)
	}
	s.maxAge = o.MaxAge
	if s.maxAge == 0 {
		s.maxAge = 24 * time.Hour
	}
	if o.RefreshAfter < 0 || o.RefreshAfter >= s.maxAge {
		refuse(fn, "RefreshAfter is %v, but it must be under MaxAge (%v) and not negative, or a session would expire before it is refreshed: give MaxAge/2, or zero for a session that does not slide", o.RefreshAfter, s.maxAge)
	}
	s.slide = o.RefreshAfter
	switch {
	case o.MaxLifetime < 0 || o.MaxLifetime%time.Second != 0:
		refuse(fn, "MaxLifetime is %v, which is not a whole number of seconds: give zero for the default, or whole seconds", o.MaxLifetime)
	case o.MaxLifetime > 0 && o.RefreshAfter == 0:
		refuse(fn, "MaxLifetime is set but RefreshAfter is not, and a session that does not slide already ends MaxAge (%v) after its Set: give RefreshAfter, or drop MaxLifetime", s.maxAge)
	case o.MaxLifetime > 0 && o.MaxLifetime < s.maxAge:
		refuse(fn, "MaxLifetime is %v, under MaxAge (%v), so the absolute end would come before the sliding one: give at least MaxAge, or zero for the default", o.MaxLifetime, s.maxAge)
	case o.RefreshAfter > 0:
		s.life = max(o.MaxLifetime, 0)
		if s.life == 0 {
			s.life = max(30*24*time.Hour, s.maxAge)
		}
	}
	if m := roundtrip.Mistake(t, coreapi.TypeLabel(t)); m != "" {
		refuse(fn, "the session's type does not read back what it writes: %s", m)
	}
	var zero T
	if _, err := jsonv2.Marshal(zero); err != nil {
		refuse(fn, "the session's type %s cannot be encoded as JSON, so it cannot be kept in a cookie or a store: give a type of plain fields: %v", coreapi.TypeLabel(t), err)
	}
	if owner, ok := ownerMethod[T](fn); ok {
		if o.Store == nil {
			refuse(fn, "%s states an owner (a SessionOwner method) but SessionOptions has no Store, and a session sealed in a cookie cannot be revoked: give a Store, or drop the SessionOwner method", coreapi.TypeLabel(t))
		}
		s.owner = owner
	}
	if o.Sockets != nil {
		if s.owner == nil {
			refuse(fn, "SessionOptions.Sockets is set but %s states no owner (a SessionOwner method), so RevokeOwner, the only call that closes them, cannot be used: add func (%[1]s) SessionOwner() string and give a Store, or drop Sockets", coreapi.TypeLabel(t))
		}
		s.socks = o.Sockets
	}
	if o.Store != nil {
		uses(app, o.Store, fn+": Store", where)
	}
	if o.Sockets != nil {
		uses(app, o.Sockets, fn+": Sockets", where)
		if of := realtimehook.BrokerOf; of != nil { // nil when bites/realtime is not linked
			uses(app, of(o.Sockets), fn+": Sockets: Broker", where)
		}
	}
	isCrossSite := o.SameSite == bites.NoSameSite
	s.name = name
	s.cookie = bites.SetCookie{Name: name, Path: path, Domain: o.Domain, SameSite: o.SameSite, NotSecure: o.NotSecure}
	s.aad = []byte(name)
	empty := s.cookie
	empty.MaxAge = s.maxAge
	b, _ := cookieText(empty)
	s.attrs = len(b)
	s.noSess = coreapi.Absent("the request carries no session: sign in first, or the session has expired")

	scheme := &contract.Scheme{
		Type: "apiKey", In: "cookie", Name: name,
		Description: "The session cookie, set by the route that signs in.",
	}
	app.Provide(s.load)
	amendProvider(app, reflect.TypeFor[Session[T]](), contract.ProviderExtras{Owner: fn, Where: where, After: s.after, PolicyScheme: scheme, CrossSite: isCrossSite})
	app.Provide(s.value)
	amendProvider(app, t, contract.ProviderExtras{Owner: fn, Where: where, Scheme: scheme, CrossSite: isCrossSite})
	return s
}

// sessionOwnerName is the method a session type states its owner with.
const sessionOwnerName = "SessionOwner"

// ownerMethod returns T's SessionOwner as a function, and whether T has one. It refuses a method
// that is on *T only or whose signature is not func() string, because either would be found by
// nobody and the revocation would silently reach no session (ADR 0056).
func ownerMethod[T any](fn string) (func(T) string, bool) {
	t := reflect.TypeFor[T]()
	if t.Kind() == reflect.Interface {
		return nil, false
	}
	m, ok := t.MethodByName(sessionOwnerName)
	if !ok {
		if _, onPtr := reflect.PointerTo(t).MethodByName(sessionOwnerName); onPtr {
			refuse(fn, "SessionOwner is declared on *%[1]s but a Session holds a %[1]s, so it would never be found: declare it on the value receiver, func (%[1]s) SessionOwner() string", coreapi.TypeLabel(t))
		}
		return nil, false
	}
	f, ok := m.Func.Interface().(func(T) string)
	if !ok {
		refuse(fn, "%s has a SessionOwner method of type %s; it must be func() string, returning the owner of the session", coreapi.TypeLabel(t), m.Type.String())
	}
	return f, true
}

// RevokeOwner ends every session of owner at once and returns how many it ended: "sign out
// everywhere", and a User who has been disabled. When SessionOptions.Sockets is set it then closes
// the owner's WebSockets with CloseUnauthorized (4401), on every instance; if that fails the
// sessions are ended already and the error says the sockets may still be open. It needs a T with a SessionOwner method, which
// NewSessions checked has a Store; it returns an error for a T
// without SessionOwner, and for an empty owner, which names no one. A browser that still holds
// the cookie of an ended session is a new session on its next request. A request that
// loaded the session before this call and slides it (RefreshAfter) after it does not put it back,
// because Store.Touch creates nothing, and one whose handler calls Set on it is a 401, because
// Store.Renew finds it gone. A sign-in that runs beside this call still makes a session, so the
// Provider of the User must refuse a disabled User on every request. One that checked the old
// password of a password change is such a sign-in: put a counter of the account in the session,
// add one to it with the new password, and have the Provider refuse another count (ADR 0056).
func (s *Sessions[T]) RevokeOwner(ctx context.Context, owner string) (int, error) {
	if s.owner == nil {
		return 0, fmt.Errorf("bites: RevokeOwner on the Sessions of %s, which has no SessionOwner method: add func (%[1]s) SessionOwner() string and give a Store", coreapi.TypeLabel(reflect.TypeFor[T]()))
	}
	if owner == "" {
		return 0, errors.New("bites: RevokeOwner was given an empty owner, which names no one: pass the id of the User whose sessions end")
	}
	n, err := s.store.DeleteOwner(ctx, owner, "")
	if err != nil || s.socks == nil {
		return n, err
	}
	if _, err := s.socks.Close(owner, bites.CloseUnauthorized, "signed out"); err != nil {
		return n, fmt.Errorf("bites: RevokeOwner ended %d sessions of %q, but closing the owner's sockets failed, so some may still be open: %w", n, owner, err)
	}
	return n, nil
}

// load is the Provider of Session[T]. The answer of every route that runs it lists Cookie in
// Vary, whether or not a cookie came. It opens the request's session cookie and answers its
// value; a request with no cookie, one that does not open with any key (forged, sealed with a
// key since dropped, cut short) or one past its MaxAge is a new session, IsNew true and Get
// false, not an error. Requiring a session is the Provider of T, answering 401. A store's error
// is logged and answers a 500 that names these sessions.
func (s *Sessions[T]) load(ctx context.Context, req bites.Request) (Session[T], error) {
	box := new(sessionBox[T])
	st := &box.sessionState
	st.s = s
	out := Session[T]{st: st}
	varyCookie(req)
	now := appClock(s.a).Now()
	cookies := headersOf(req)
	for cookies != "" {
		var line string
		var ok bool
		if line, cookies, ok = coreapi.CutLine(cookies); !ok {
			break
		}
		for line != "" {
			var pair string
			pair, line, _ = strings.Cut(line, ";")
			name, value, ok := strings.Cut(strings.TrimSpace(pair), "=")
			if !ok || name != s.name {
				continue
			}
			plain, ok := s.open(value, now, box.buf[:])
			if !ok {
				continue
			}
			found, err := s.fill(ctx, st, plain, now)
			if err != nil {
				appLog(s.a).Error("bites: "+s.label+": the session store failed to load a session", "err", err, "cookie", s.name)
				return Session[T]{}, &bites.StatusError{Status: 500, Message: s.label + ": the session store failed to load the session; the cause is in the server log"}
			}
			if found {
				markPrivate(req) // the answer is made for a session: no cache keeps it
				if s.slide > 0 && now.Sub(sealedAt(plain)) >= s.slide {
					st.due = plain[sealHead:]
				}
				return out, nil
			}
		}
	}
	return out, nil
}

// value is the Provider of T: the session's value, or the 401 of a request whose session holds
// none.
func (s *Sessions[T]) value(_ context.Context, sess Session[T]) (T, error) {
	v, ok := sess.Get()
	if !ok {
		return v, s.noSess
	}
	return v, nil
}

// sealedAt is the time a session's cookie was sealed, by its last Set.
func sealedAt(plain []byte) time.Time {
	return time.Unix(int64(binary.BigEndian.Uint64(plain[1:sealHead])), 0)
}

// refresh moves the expiry of st's session to a MaxAge from now and returns the Set-Cookie value
// to add to the answer, "" when there is none (SessionOptions.RefreshAfter). It runs after the
// handler, and only for a session it did not Set or Clear. With a Store it is Store.Touch, which
// writes no row, so a session ended since this request loaded it (a Set elsewhere rotated its id,
// RevokeOwner) is not brought back and gets no cookie, and no data another request saved is
// overwritten. A failure is logged and the answer goes out as it is. The lock is held.
func (s *Sessions[T]) refresh(ctx context.Context, st *sessionState[T]) string {
	log := appLog(s.a)
	var c bites.SetCookie
	var err error
	now := appClock(s.a).Now()
	if s.store == nil {
		c, err = s.cookieFor(sealPlain(modeCookie, now, st.since, st.due), now)
	} else {
		var found bool
		expires := now.Add(s.maxAge)
		if end := st.since.Add(s.life); s.life > 0 && expires.After(end) {
			expires = end // the row does not outlive the session's MaxLifetime
		}
		if found, err = s.store.Touch(ctx, st.id, expires); err == nil && !found {
			log.Info("bites: a session ended before it could be refreshed, so its cookie is not extended", "cookie", s.name)
			return ""
		}
		if err == nil {
			c, err = s.cookieFor(sealPlain(modeStore, now, st.since, st.due), now)
		}
	}
	if err == nil {
		var text string
		if text, err = cookieText(c); err == nil {
			return text
		}
	}
	log.Warn("bites: a session was not refreshed; it keeps the expiry of its last Set", "cookie", s.name, "err", err)
	return ""
}

// fill sets st from an opened cookie, and says whether it holds a session.
func (s *Sessions[T]) fill(ctx context.Context, st *sessionState[T], plain []byte, now time.Time) (bool, error) {
	mode, body := plain[0], plain[sealHead:]
	st.since = time.Unix(int64(binary.BigEndian.Uint64(plain[9:sealHead])), 0)
	switch {
	case mode == modeCookie && s.store == nil:
		if err := jsonv2.Unmarshal(body, &st.val); err != nil {
			var zero T
			st.val = zero
			s.warnUnread(now, err)
			return false, nil // T changed since it was sealed: a new session
		}
		st.found, st.has = true, true
		return true, nil
	case mode == modeStore && s.store != nil && len(body) == storeIDLen:
		id := base64.RawURLEncoding.EncodeToString(body)
		data, found, err := s.store.Load(ctx, id)
		if err != nil || !found {
			return false, err
		}
		if err := jsonv2.Unmarshal(data, &st.val); err != nil {
			var zero T
			st.val = zero
			s.warnUnread(now, err)
			return false, nil
		}
		st.id, st.found, st.has = id, true, true
		return true, nil
	}
	return false, nil
}

// warnUnread says, once a minute at most, that an authentic session does not decode into T. It
// names where and not what: the error of json/v2 can quote the session's own values.
func (s *Sessions[T]) warnUnread(now time.Time, err error) {
	if !s.unread.due(now) {
		return
	}
	var at jsontext.Pointer
	if se, ok := errors.AsType[*jsonv2.SemanticError](err); ok {
		at = se.JSONPointer
	}
	appLog(s.a).Warn("bites: "+s.label+": a session does not decode into its type, so the request has no session: the type changed since it was saved, or it does not read back what it writes", "cookie", s.name, "at", string(at))
}

// after is the step that runs once the handler has returned with a status under 400, before its
// answer is written (the AfterHandler of the Provider of Session[T]): it saves what the handler Set
// or deletes what it Cleared, and returns the Set-Cookie to add to the answer. A session the
// handler left alone is refreshed when it is due, and otherwise costs two flag reads. An error is
// the Store's, and turns the answer into a 500 that names these sessions.
func (s *Sessions[T]) after(ctx context.Context, slot unsafe.Pointer) (string, func(bool), error) {
	st := (*Session[T])(slot).st
	st.mu.Lock()
	defer st.mu.Unlock()
	st.done = true
	if st.op != opNone && contract.CookieLost(ctx) {
		// The answer is a WebSocket's 101, which cannot carry the cookie. Saving would end the old
		// id of a store session with no new cookie to replace it, so nothing is saved.
		appLog(s.a).Warn("bites: "+s.label+": the session was changed in a WebSocket handshake, whose answer cannot carry a cookie, so nothing was saved: change the session in a route that answers with a body", "cookie", s.name)
		return "", nil, nil
	}
	switch st.op {
	case opNone:
		if st.due != nil && !contract.CookieLost(ctx) {
			return s.refresh(ctx, st), nil, nil
		}
	case opSet, opSetFresh:
		old := st.id
		if st.op == opSetFresh {
			old = ""
		}
		c, id, err := s.save(ctx, appClock(s.a).Now(), old, st.val)
		if errors.Is(err, errSessionEnded) {
			return "", nil, s.ended()
		}
		if err != nil {
			return "", nil, err
		}
		text, err := cookieText(c)
		if err != nil || s.store == nil {
			return text, nil, err
		}
		return text, s.settle(ctx, id, st.id), nil
	case opClear:
		if s.store != nil && st.id != "" {
			if err := s.store.Delete(ctx, st.id); err != nil {
				return "", nil, err
			}
		}
		c := s.cookie
		c.Value = "deleted"
		c.MaxAge = -1
		text, err := cookieText(c)
		return text, nil, err
	}
	return "", nil, nil
}

// ended is the 401 of a Set from a session that ended while the request ran. The client is told
// no Go name; the log line has the label.
func (s *Sessions[T]) ended() error {
	appLog(s.a).Info("bites: "+s.label+": the session ended while the request ran (it was signed out or revoked), so the Set was not kept", "cookie", s.name)
	return &bites.StatusError{Status: 401, Message: "the session ended while this request ran; sign in again"}
}

// settle is told, as the answer's head is completed, whether the new cookie of a Set went into it.
// It did: the old id is deleted, so a copy of the old cookie opens nothing. It did not (a
// middleware turned the answer into an error after the handler, or the answer set the cookie
// itself): the new row is deleted and the old one kept, so the browser, which still holds the old
// cookie, stays signed in as it was, and the Set is dropped as a change with a failed answer is.
// The head is not yet written but the answer is decided, so a failure here is logged, not
// answered: an old id left behind opens until it expires.
func (s *Sessions[T]) settle(ctx context.Context, id, old string) func(bool) {
	return func(sent bool) {
		ctx := context.WithoutCancel(ctx)
		if !sent {
			appLog(s.a).Warn("bites: "+s.label+": the answer did not carry the session's new cookie (a middleware changed it after the handler, or it set the cookie itself), so the Set was not kept and the session is as it was", "cookie", s.name)
			if err := s.store.Delete(ctx, id); err != nil {
				appLog(s.a).Error("bites: "+s.label+": the session row of a Set that was not sent could not be deleted; it is never opened and expires", "cookie", s.name, "err", err)
			}
			return
		}
		if old == "" {
			return
		}
		if err := s.store.Delete(ctx, old); err != nil {
			appLog(s.a).Error("bites: "+s.label+": the old id of a renewed session could not be deleted, so a copy of the old cookie opens until it expires", "cookie", s.name, "err", err)
		}
	}
}

// RevokeOthers ends every other session of this session's owner and keeps this one, and returns
// how many it ended: "sign out everywhere else", and a password change. The browser that sent the
// request stays signed in with no new cookie. It needs what Sessions.RevokeOwner needs (a T with a
// SessionOwner method, and so a Store), and a session that is in the store or one the
// handler has Set: it returns an error for a new session that was not Set (Set it first), for an
// owner that is empty, and for a session the handler has Cleared, which leaves nothing to keep. It
// ends the sessions now, and the Set saves its own after the handler returns; calling it before
// or after Set keeps the session the request came with until that save, so a RevokeOwner in between
// still makes the Set a 401. The owner is that of the value Get answers when it is called. After a
// Set the count leaves out the session the request came with, which the save then replaces.
//
// It also returns an error once the handler has returned: call it inside the handler.
func (s Session[T]) RevokeOthers(ctx context.Context) (int, error) {
	st := s.st
	if st == nil {
		return 0, errors.New("bites: RevokeOthers on a Session that NewSessions did not provide: take the Session[T] as a field of the Input, which the app fills")
	}
	ss := st.s
	if ss.owner == nil {
		return 0, fmt.Errorf("bites: RevokeOthers on a Session of %s, which has no SessionOwner method: add func (%[1]s) SessionOwner() string and give a Store", coreapi.TypeLabel(reflect.TypeFor[T]()))
	}
	st.mu.Lock()
	op, val, keep, done := st.op, st.val, st.id, st.done
	st.mu.Unlock()
	if op == opSetFresh {
		keep = ""
	}
	switch {
	case done:
		return 0, errors.New("bites: RevokeOthers was called on a Session after its handler returned, when the session is saved already: call it inside the handler, before it returns")
	case op == opClear:
		return 0, errors.New("bites: RevokeOthers on a session this request has Cleared, which leaves nothing to keep: call RevokeOthers before Clear, or end every session of the owner with Sessions.RevokeOwner")
	case op != opSet && op != opSetFresh && keep == "":
		return 0, errors.New("bites: RevokeOthers on a new session, which is not in the store, so it has nothing to keep: Set the session first, or end every session of the owner with Sessions.RevokeOwner")
	}
	owner := ss.owner(val)
	if owner == "" {
		return 0, errors.New("bites: RevokeOthers on a session whose SessionOwner is empty, which names no one: it ends the other sessions of the User the session belongs to")
	}
	if keep != "" {
		if _, found, err := ss.store.Load(ctx, keep); err != nil {
			return 0, err
		} else if !found {
			return 0, errors.New("bites: RevokeOthers on a session that is no longer in the store: it ended elsewhere since the request loaded it, so it has nothing to keep")
		}
	}
	return ss.store.DeleteOwner(ctx, owner, keep)
}

// save seals v into the session's cookie at now, as a new session's start, and with a Store keeps
// it there under a new id, which it returns. With old, the id the request came with, the save is
// Store.Renew: the new id is written only while old still holds a live session, in one step, and
// otherwise save returns errSessionEnded having written nothing. old is left as it is: the caller
// deletes it once the answer carries the new cookie (Sessions.settle), so an answer that loses the
// cookie leaves the browser's old one opening its session.
func (ss *Sessions[T]) save(ctx context.Context, now time.Time, old string, v T) (c bites.SetCookie, id string, err error) {
	data, err := jsonv2.Marshal(v)
	if err != nil {
		return bites.SetCookie{}, "", fmt.Errorf("bites: the session value cannot be encoded: %w", err)
	}
	if ss.store == nil {
		c, err = ss.cookieFor(sealPlain(modeCookie, now, now, data), now)
		return c, "", err
	}
	raw := make([]byte, storeIDLen)
	rand.Read(raw)
	id = base64.RawURLEncoding.EncodeToString(raw)
	owner := ""
	if ss.owner != nil {
		owner = ss.owner(v)
	}
	expires := now.Add(ss.maxAge)
	if old != "" {
		var kept bool
		if kept, err = ss.store.Renew(ctx, old, id, owner, data, expires); err == nil && !kept {
			return bites.SetCookie{}, "", errSessionEnded
		}
	} else {
		err = ss.store.Save(ctx, id, owner, data, expires)
	}
	if err != nil {
		return bites.SetCookie{}, "", err
	}
	c, err = ss.cookieFor(sealPlain(modeStore, now, now, raw), now)
	return c, id, err
}

// errSessionEnded is save's answer when Store.Renew found the id the request loaded gone.
var errSessionEnded = errors.New("bites: the session ended while the request ran")

// cookieFor seals plain into the session cookie, refusing one over what a browser keeps.
func (ss *Sessions[T]) cookieFor(plain []byte, now time.Time) (bites.SetCookie, error) {
	c := ss.cookie
	c.Value = ss.seal(plain, now)
	c.MaxAge = ss.maxAge
	if n := ss.attrs + len(c.Value); n > maxCookieLen {
		return bites.SetCookie{}, fmt.Errorf("bites: the session cookie %s would be %d bytes, over the %d a browser keeps: keep less in the session, or give SessionOptions a Store", ss.name, n, maxCookieLen)
	}
	return c, nil
}

func sealPlain(mode byte, issued, since time.Time, body []byte) []byte {
	p := make([]byte, sealHead, sealHead+len(body))
	p[0] = mode
	binary.BigEndian.PutUint64(p[1:], uint64(issued.Unix()))
	binary.BigEndian.PutUint64(p[9:], uint64(since.Unix()))
	return append(p, body...)
}

// epochOf is the hour of t that names the key a cookie sealed then uses.
func epochOf(t time.Time) uint32 {
	return uint32(max(t.Unix(), 0) / int64(keyEpoch/time.Second))
}

// oldestEpoch is the first epoch a cookie that has not expired at now can have, an hour earlier
// to allow for clocks of instances that differ.
func (s *Sessions[T]) oldestEpoch(now time.Time) uint32 {
	// Two steps: the negated sum of a maxAge near the longest duration wraps into the future.
	return epochOf(now.Add(-s.maxAge).Add(-keyEpoch))
}

// seal encrypts plain with the first key derived for now's hour, a random nonce and the cookie's
// name as the additional data, so a value sealed for another cookie never opens as this one. The
// value is the epoch, the nonce and the ciphertext; the epoch is not authenticated on its own,
// because a changed one derives another key and nothing opens.
func (s *Sessions[T]) seal(plain []byte, now time.Time) string {
	epoch := epochOf(now)
	g := s.keys[0].aead(s.name, epoch, s.oldestEpoch(now))
	out := make([]byte, epochLen+nonceLen, epochLen+nonceLen+len(plain)+g.Overhead())
	binary.BigEndian.PutUint32(out, epoch)
	rand.Read(out[epochLen:])
	out = g.Seal(out, out[epochLen:epochLen+nonceLen], plain, s.aad)
	return base64.RawURLEncoding.EncodeToString(out)
}

// open decodes and opens a cookie value with each key in turn and checks its expiry and its
// lifetime. The value is decoded into buf when it fits there, and the plaintext it returns is a
// slice of it: it is valid until buf is used again. A value longer than a cookie can be is not
// looked at, and neither is one whose epoch no unexpired cookie can have, so a client cannot make
// the app derive a key for an hour it picks.
func (s *Sessions[T]) open(value string, now time.Time, buf []byte) ([]byte, bool) {
	if len(value) > maxCookieLen {
		return nil, false
	}
	n := base64.RawURLEncoding.DecodedLen(len(value))
	raw := buf
	if n > len(buf) {
		raw = make([]byte, n)
	}
	n, err := oneSpelling.Decode(raw, unsafe.Slice(unsafe.StringData(value), len(value)))
	raw = raw[:n]
	// The decoder skips line endings, so the length is checked too.
	if err != nil || len(value) != oneSpelling.EncodedLen(n) || len(raw) < epochLen+nonceLen+sealHead {
		return nil, false
	}
	epoch := binary.BigEndian.Uint32(raw)
	lo := s.oldestEpoch(now)
	if epoch < lo || epoch > epochOf(now)+1 {
		return nil, false
	}
	body := raw[epochLen:]
	for i, k := range s.keys {
		g := k.aead(s.name, epoch, lo)
		// The last key opens in place; an earlier one into a buffer of its own, because a failed
		// Open may overwrite its destination and the next key needs the ciphertext whole.
		var dst []byte
		if i == len(s.keys)-1 {
			dst = body[nonceLen:nonceLen]
		}
		plain, err := g.Open(dst, body[:nonceLen], body[nonceLen:], s.aad)
		if err != nil {
			continue
		}
		// The issue time is sealed, and the MaxAge in force now is added to it, so a MaxAge
		// shortened in a deploy applies to the cookies already out. The start of the session
		// bounds a session that slides in the same way.
		if len(plain) < sealHead || int64(binary.BigEndian.Uint64(plain[1:]))+int64(s.maxAge/time.Second) <= now.Unix() {
			return nil, false
		}
		if s.life > 0 && int64(binary.BigEndian.Uint64(plain[9:]))+int64(s.life/time.Second) <= now.Unix() {
			return nil, false
		}
		return plain, true
	}
	if n := s.noKeyCookie.Add(1); s.noKey.due(now) {
		appLog(s.a).Debug("bites: "+s.label+": a session cookie opens with none of the keys, so the request has no session: a key was dropped, this instance does not have the new key yet, or the cookie is not this app's", "cookie", s.name, "count", n)
	}
	return nil, false
}

// issuer is what a *Sessions[T] is to bitetest's Client.ActingAs, through internal/sessionhook: it makes
// the cookie of a session holding v with the save a handler's Set causes, on a's clock, and is
// reachable from no package but bitetest.
type issuer interface {
	issue(a *bites.App, v any) (bites.SetCookie, error)
}

func init() {
	coreapi.SetSession(&coreapi.SessionHooks[bites.App, bites.SetCookie]{
		Issue: func(app *bites.App, sessions, value any) (bites.SetCookie, error) {
			is, ok := sessions.(issuer)
			if !ok {
				return bites.SetCookie{}, fmt.Errorf("bites: %T is not a *session.Sessions", sessions)
			}
			return is.issue(app, value)
		},
	})
}

// issue is the save of a new session, with a context whose bites.Now is a's clock, so a Store that
// judges expiry on it agrees with the requests of the app.
func (s *Sessions[T]) issue(a *bites.App, v any) (bites.SetCookie, error) {
	t, ok := v.(T)
	if !ok {
		var zero T
		return bites.SetCookie{}, fmt.Errorf("bites: the session value is a %T, and these Sessions keep a %T", v, zero)
	}
	ctx := appContext(a)
	c, _, err := s.save(ctx, appClock(a).Now(), "", t)
	return c, err
}
