// Package idempotency answers a write sent again with the same Idempotency-Key with the answer of
// the first (ADR 0090), so a client that timed out and retries does not charge a card twice. New
// returns the middleware; give it to the routes that take such writes with bites.Use:
//
//	pay := idempotency.New(idempotency.Options{Required: true})
//	app.Public().Post("/payments", createPayment, bites.Use(pay))
//
// The middleware claims the key in a Store before the handler runs, keeps the answer when the
// handler succeeded, and replays it for the same request sent again, to a caller the route still
// lets in. The default Store is in the memory of the process; a Store shared by instances behind
// one balancer is held to the contract of Store by bitetest.TestIdempotencyStore (ADR 0086).
package idempotency

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/rand/v2"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/internal/coreapi"
)

// Options configures the middleware New returns. The zero value is a usable configuration: the
// header Idempotency-Key, optional, answers kept for 24 hours in a bounded in-memory store.
type Options struct {
	// Header is the name of the request header that carries the key; "Idempotency-Key" when empty.
	// It must be an HTTP token.
	Header string

	// Required refuses a POST or PATCH that has no key with a 400 problem+json naming the header.
	// When false (the zero value) such a request goes on with no protection, which is what an
	// optional key means; a route that takes payments sets it. Requests of any other method never
	// need a key.
	Required bool

	// MaxKeyLength is the longest key accepted, in bytes; 255 when zero, at most 1024. A key is
	// printable ASCII with no space, quote or comma, one pair of double quotes around it (the
	// structured-field form of the IETF draft) being removed first; anything else is a 400
	// problem+json naming the header.
	MaxKeyLength int

	// Scope names who a key belongs to, so one client cannot replay another's key. It is called for
	// each request that has a key; two requests with the same key and different scopes are two
	// different keys. When nil the scope is what the request presents as credentials: every line of
	// its Authorization header and of its Cookie header, so two clients with different tokens or
	// sessions never share a key and the key is never visible to a client that does not hold the
	// same credentials. The route's policies run before a replay is answered, but any caller they
	// let in may send a key, so what Scope returns must be a value only the key's owner can send,
	// such as the credential itself, and never a tenant or user id the client writes freely.
	// The default does not cover a credential carried anywhere else, so a POST or PATCH route
	// whose policy or Provider reads an API key from another header or from the query
	// (bites.APIKey, bites.APIKeyCredential) is refused at Registration until Scope is set, for
	// example
	// func(req bites.Request) string { return req.Header("X-API-Key") }; what Scope returns is
	// hashed and never stored. A check that reads such a header by hand declares nothing, so give
	// it a Scope too. A middleware runs before the Providers of ADR 0048, so it cannot know the
	// user's id. A Scope that returns "" gives every request the same scope, which is for a route
	// whose callers are not authenticated (a webhook) and whose keys are unguessable.
	Scope func(bites.Request) string

	// TTL is how long an answer is kept after it was produced; 24 hours when zero, at least a
	// second. A key sent again after that is a new request.
	TTL time.Duration

	// InFlight is how long a claim holds while the handler runs; one minute when zero, at least a
	// second and at most TTL. A request with the same key that arrives meanwhile is answered 409.
	// A handler that runs longer than InFlight loses its claim, and a duplicate may then run it
	// again beside it, so Registration refuses a POST or PATCH route whose deadline is longer:
	// its bites.Timeout, or without one Limits.HandlerTimeout and the BodyTimeout of a route with a
	// body. A handler that ignores its context can still run past it.
	InFlight time.Duration

	// MaxAnswer is the largest answer kept, in bytes, its Content-Type, the names and values of its
	// headers and its body counted together; 64 KiB when zero. The answer of a request that did its
	// work and is larger is not kept: the first request gets its answer, a duplicate gets a 409 that
	// says the request was handled and its answer was too large to keep, and a line at Warn names
	// the route and the size. The work is never run twice for it.
	MaxAnswer int

	// Store keeps the claims and the answers, so instances behind one balancer share them; the
	// in-memory store of this process when nil, which is per instance (two instances behind a
	// balancer each remember only what they served) and for one tenant: MaxKeys and MaxBytes are
	// shared by every route and scope of this middleware, so one caller sending enough new keys
	// drops the answers kept for the others, whose retries then run again. Where callers must not
	// affect each other, limit each with a limit.Rate in front or give a shared Store with room.
	// A Store with a lifetime is given to app.Manage too, or Check refuses the app.
	Store Store

	// MaxKeys is the most keys the in-memory store holds, running and answered together: 10,000
	// when zero. One more drops the oldest answer. It is refused together with Store.
	MaxKeys int

	// MaxBytes is the most the in-memory store holds, each key's answer (headers and body) and
	// about 300 bytes beside it counted: 16 MiB when zero (twice MaxAnswer when that is more), at
	// least twice MaxAnswer. It is refused together with Store.
	MaxBytes int
}

// Store keeps what the middleware remembers: for each key, a claim while a request runs, and the
// answer once it has finished. An implementation outside this package (Redis, Postgres) is held to
// this comment by bitetest.TestIdempotencyStore (ADR 0086). Every method must be safe to call from
// many goroutines, and read the time from bites.Now(ctx), not from a clock of its own, so a test
// that moves the app's clock moves the store's. A store error is the answer to the request (a
// 500): the middleware fails closed, because running the handler without the claim is the double
// charge it exists to prevent. After an error of Claim other than ErrStoreFull it calls Release
// with the claim's token, since the claim may have been taken before the error. An error of
// Complete does not change the answer, the work being done: the middleware calls Complete once
// more, then once with only Answer.TooLarge, and then leaves the claim.
type Store interface {
	// Claim records that a request is about to run for c.Key, if no request has. It returns State
	// Claimed when the key had no live entry, and then holds the claim, with c.Fingerprint and
	// c.Token, until bites.Now(ctx)+c.InFlight; State Running with the claim's own Fingerprint
	// (not the caller's) while another claim is live; and State Done with the first request's
	// Fingerprint and Answer once Complete has stored one and until its TTL passes. A claim past
	// its InFlight, and an answer past its TTL, no longer exist. It must be atomic for a key: of
	// several callers at once, exactly one gets Claimed. A store that cannot take a new key
	// returns an error that matches ErrStoreFull.
	Claim(ctx context.Context, c Claim) (Entry, error)

	// Complete keeps c.Answer for c.Key, replacing a claim (whoever holds it) or an older answer,
	// until bites.Now(ctx)+c.TTL. It does so whether or not the caller still holds the claim (it
	// may have passed its InFlight, or been dropped to make room), because the work was done and
	// its answer must not be lost. The Answer a later Claim returns is equal to the one stored,
	// field for field, headers in their order.
	Complete(ctx context.Context, c Completion) error

	// Release removes the claim of key when it holds token, the Token of the Claim that took it,
	// so the next Claim gets Claimed; it does nothing else. A key held by another claim (the
	// caller's passed its InFlight and another request took the key), a key that holds an answer,
	// and a key that holds nothing are left as they are, and none is an error.
	Release(ctx context.Context, key string, token Token) error
}

// Claim is what Store.Claim is asked to record.
type Claim struct {
	// Key is the key in the store: a hash of the route, the host, the scope and the client's key, 32
	// hexadecimal characters, never the key or a credential itself.
	Key string
	// Fingerprint is a hash of the request (method, path, query and body), 64 hexadecimal
	// characters: the same for a request sent again, different for another one.
	Fingerprint string
	// Token is what this claim is told apart by, from the claim of another request with the same
	// key and fingerprint: Release removes the claim only when it holds the same Token.
	Token Token
	// InFlight is how long the claim holds: Options.InFlight.
	InFlight time.Duration
}

// Completion is what Store.Complete is asked to keep.
type Completion struct {
	// Key is the key, as Claim.Key.
	Key string
	// Fingerprint is the fingerprint of the request that produced Answer, as Claim.Fingerprint.
	Fingerprint string
	// Answer is the answer to keep.
	Answer Answer
	// TTL is how long it is kept: Options.TTL.
	TTL time.Duration
}

// Token is 16 random bytes the middleware makes for each claim, so a request releases only the
// claim it took and never the one a later request took after its own passed its InFlight (ADR
// 0090). The zero Token is never made.
type Token [16]byte

// String is the Token in hexadecimal, 32 characters, for a store that keeps it as text.
func (t Token) String() string { return hex.EncodeToString(t[:]) }

// State is what a store found for a key.
type State uint8

const (
	// Claimed means the key was free and now belongs to the caller, who runs the request.
	Claimed State = iota + 1
	// Running means another request holds the key and has not finished.
	Running
	// Done means a request finished and its answer is kept.
	Done
)

// String is the State's Go name: "Claimed", "Running" or "Done".
func (s State) String() string {
	switch s {
	case Claimed:
		return "Claimed"
	case Running:
		return "Running"
	case Done:
		return "Done"
	}
	return "State(" + strconv.Itoa(int(s)) + ")"
}

// Entry is what Store.Claim found for a key. The zero value is not a result: a store always sets
// State.
type Entry struct {
	// State says whether the caller owns the key, another request is running, or one has finished.
	State State
	// Fingerprint is that of the request that holds or held the key; empty when State is Claimed.
	Fingerprint string
	// Answer is the kept answer when State is Done. The middleware never changes it; a store that
	// returns the slices it holds must not change them afterwards either.
	Answer Answer
}

// Answer is an answer kept to be sent again: what a request that did its work produced.
type Answer struct {
	// Status is the status code, 200 to 399.
	Status int
	// ContentType is the Content-Type of the answer; empty when it had none.
	ContentType string
	// Headers are the answer's other headers in the order they were written (Location, Set-Cookie,
	// those of the handler and of the middleware inside this one). The ones the engine adds when
	// it writes (Date, Content-Length, Connection) are not kept.
	Headers []Header
	// Body is the answer body as the handler produced it, before any compression.
	Body []byte
	// TooLarge is true when the request did its work but its answer was not kept, being over
	// MaxAnswer or refused by the store: Status, ContentType, Headers and Body are then empty.
	TooLarge bool
}

// Header is one header line of a kept answer.
type Header struct{ Name, Value string }

// ErrStoreFull is what a store's Claim returns, wrapped or not, when it cannot take a new key
// because every key it holds belongs to a request still running. The middleware answers 503 with
// Retry-After and never runs the handler.
var ErrStoreFull = errors.New("idempotency: the store holds only requests still running and has no room for another key")

const (
	defaultHeader   = "Idempotency-Key"
	defaultTTL      = 24 * time.Hour
	defaultInFlight = time.Minute
	defaultAnswer   = 64 << 10
	defaultKeys     = 10_000
	defaultBytes    = 16 << 20
	maxKeyLength    = 1024
	replayedHeader  = "Idempotent-Replayed"
)

// reqAPI and respAPI are what the core gives this package of a request and its answer (internal/coreapi).
var (
	reqAPI  = coreapi.GetReq[bites.App, bites.Request]()
	respAPI = coreapi.GetResp[bites.Response]()
)

// middleware is the Middleware New returns.
type middleware struct {
	header    string
	required  bool
	maxKey    int
	scope     func(bites.Request) string
	ttl       time.Duration
	inFlight  time.Duration
	maxAnswer int
	store     Store
	where     string // the line of the New that was given Options.Store, "" for the in-memory store
	mem       *memory
	lastWarn  atomic.Int64 // unix nanoseconds of the last eviction warning
}

// New returns the middleware that answers a write sent again with the same key with the answer of
// the first (ADR 0090). Give it to a route, a group or UseEach with bites.Use; the app's own Use
// is refused at Registration, because the answer is kept by route and the body is read with the
// route's limits, and so is a route that returns a File or a stream or reads its body part by
// part. It is also refused on a POST or PATCH route that may run longer than InFlight or that
// reads a credential the default Scope does not cover, and, with Required, when a route of another
// method is given it in its own options. A POST or PATCH with the key header is claimed in the
// store, run, and its answer kept when it is a 2xx or 3xx; every other request passes through
// untouched. Put it inside RequestID, CORS and the rate limiter, so a replay still carries the
// request's id and counts against the limit. It states in the API document of every POST and
// PATCH route it is on the statuses it may answer instead of the route: 400 (a missing or
// malformed key), 409 (a request with the key still running, or an answer too large to keep), 422
// (the key sent with another request) and 503 (the store is full).
//
// A request whose key is held or was answered already is answered only to a caller the route still
// lets in: first the rest of the chain runs, the middleware inside this one, the Providers and the
// policies included, with the Input not decoded and the handler not called. What they refuse is the
// answer; what they let through is dropped, and the replay, the 409 or the 422 is sent. A check
// inside the handler therefore does not run again, and a Provider or a policy, which does, must
// not spend a one-time value.
//
// It panics when Header is not an HTTP token, MaxKeyLength is negative or over 1024, TTL or
// InFlight is under a second, InFlight is over TTL, MaxAnswer, MaxKeys or MaxBytes is negative,
// MaxBytes is under twice MaxAnswer or too small to hold one answer of MaxAnswer beside its key,
// or MaxKeys or MaxBytes is given with a Store.
func New(o Options) bites.Middleware {
	const fn = "idempotency.New"
	refuse := func(format string, args ...any) { coreapi.RefuseMiddleware(fn, fmt.Sprintf(format, args...)) }
	if o.Header == "" {
		o.Header = defaultHeader
	}
	if !isToken(o.Header) {
		refuse("Header %q is not an HTTP header name: give a token such as %q", o.Header, defaultHeader)
	}
	if o.MaxKeyLength < 0 || o.MaxKeyLength > maxKeyLength {
		refuse("MaxKeyLength is %d: give zero for 255, or a length from 1 to %d", o.MaxKeyLength, maxKeyLength)
	}
	if o.MaxKeyLength == 0 {
		o.MaxKeyLength = 255
	}
	if o.TTL == 0 {
		o.TTL = defaultTTL
	}
	if o.TTL < time.Second {
		refuse("TTL is %v: give zero for 24 hours, or how long an answer is kept, at least a second", o.TTL)
	}
	if o.InFlight == 0 {
		o.InFlight = min(defaultInFlight, o.TTL)
	}
	if o.InFlight < time.Second || o.InFlight > o.TTL {
		refuse("InFlight is %v: give zero for a minute, or how long a claim holds while the handler runs, from a second to the TTL of %v", o.InFlight, o.TTL)
	}
	if o.MaxAnswer < 0 {
		refuse("MaxAnswer is %d, which is not a size: give zero for 64 KiB, or the largest answer kept in bytes, headers and body", o.MaxAnswer)
	}
	if o.MaxAnswer == 0 {
		o.MaxAnswer = defaultAnswer
	}
	if o.MaxKeys < 0 {
		refuse("MaxKeys is %d, which is not a bound: give zero for 10,000, or a positive number", o.MaxKeys)
	}
	if o.MaxBytes < 0 {
		refuse("MaxBytes is %d, which is not a bound: give zero for 16 MiB, or a positive number of bytes", o.MaxBytes)
	}
	if (o.MaxKeys > 0 || o.MaxBytes > 0) && o.Store != nil {
		refuse("MaxKeys or MaxBytes is given with a Store: they bound the in-memory store, which a Store replaces, so bound the Store's own memory instead")
	}
	m := &middleware{
		header: o.Header, required: o.Required, maxKey: o.MaxKeyLength, scope: o.Scope,
		ttl: o.TTL, inFlight: o.InFlight, maxAnswer: o.MaxAnswer, store: o.Store,
	}
	if m.store == nil {
		keys, size := o.MaxKeys, o.MaxBytes
		if keys == 0 {
			keys = defaultKeys
		}
		if size == 0 {
			size = max(defaultBytes, 2*min(o.MaxAnswer, math.MaxInt/2))
		}
		if size/2 < o.MaxAnswer { // not size < 2*MaxAnswer, which wraps for a MaxAnswer near MaxInt
			refuse("MaxBytes is %d, under twice MaxAnswer of %d: the store must hold at least two of the largest answers, so give a larger MaxBytes or a smaller MaxAnswer", size, o.MaxAnswer)
		}
		if size < o.MaxAnswer+entryRoom {
			refuse("MaxBytes is %d, too small to keep one answer of MaxAnswer (%d) beside its key: give at least %d", size, o.MaxAnswer, o.MaxAnswer+entryRoom)
		}
		m.mem = newMemory(keys, size)
		m.store = m.mem
	} else {
		m.where = coreapi.Where()
	}
	return m
}

// Describe declares the statuses the middleware may answer instead of the route, and that it is
// for a group or a route only (ADR 0022, ADR 0069).
func (m *middleware) Describe() bites.MiddlewareInfo {
	return bites.MiddlewareInfo{Name: "idempotency", Answers: []int{400, 409, 422, 503}, Place: bites.NotOnApp}
}

// FirstParty declares, through internal/coreapi, what MiddlewareInfo has no exported field for: why
// it is not for the app, that its answers are for POST and PATCH only, and the check of each typed
// route it is on.
func (m *middleware) FirstParty() coreapi.Declaration {
	desc := "A client-generated key that makes retries of this request safe: sending the same key again returns the original answer."
	if m.required {
		desc = "Required client-generated key that makes retries of this request safe: sending the same key again returns the original answer."
	}
	return coreapi.Declaration{
		Why:       "it keeps an answer for each route and reads the body with the route's limits, so on the app it has no route to do either",
		Methods:   []string{"POST", "PATCH"},
		ReadsBody: true,
		OnRoute:   m.checkRoute,
		Bind: func(app any) error { // the app holds a Store to app.Manage (ADR 0079)
			if m.where != "" {
				coreapi.GetApp[bites.App]().Uses(app.(*bites.App), m.store, "idempotency.New: Store", m.where)
			}
			return nil
		},
		Headers: []coreapi.HeaderParam{{
			Name:        m.header,
			Required:    m.required,
			Description: desc,
			MaxLength:   m.maxKey,
		}},
	}
}

// Serve is the middleware.
func (m *middleware) Serve(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
	if method := req.Method(); method != "POST" && method != "PATCH" {
		return next.Call(ctx), nil
	}
	n := countHeader(req, m.header)
	if n == 0 {
		if m.required {
			return bites.Response{}, m.badKey("the " + m.header + " header is required: send a key that is the same for every retry of this request and new for a different one")
		}
		return next.Call(ctx), nil
	}
	key, why := m.readKey(req, n)
	if why != "" {
		return bites.Response{}, m.badKey(why)
	}
	route, live := reqAPI.Route(req)
	if !live {
		return next.Call(ctx), nil // a Request kept past its request: nothing to claim
	}
	if on, _ := reqAPI.Probe(req); on {
		// Inside another idempotency middleware's look at a duplicate, where no handler runs:
		// a claim here would keep what stands in the handler's place.
		return next.Call(ctx), nil
	}
	log := reqAPI.Logger(req)
	if route == "" {
		log.Error("bites: idempotency ran outside a route; give it to a route with Use")
		return bites.Response{}, errors.New("idempotency: no route")
	}
	body, status, reason := reqAPI.ReadBody(req)
	if status != 0 {
		return bites.Response{}, &bites.StatusError{Status: status, Message: reason}
	}
	fp := fingerprint(req, body)
	sk := m.storeKey(req, route, key)
	token := newToken()
	e, err := m.store.Claim(ctx, Claim{Key: sk, Fingerprint: fp, Token: token, InFlight: m.inFlight})
	if err != nil {
		if errors.Is(err, ErrStoreFull) {
			log.Error("bites: the idempotency store is full of requests still running", "route", route, "error", err)
			return bites.Response{}, bites.ServiceUnavailable("too many requests with an %s are running; retry shortly", m.header).WithHeader("Retry-After", "1")
		}
		// The store may have taken the claim before the error reached here (a commit whose
		// acknowledgement was lost), and a claim nobody runs answers every retry 409.
		release, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseWait)
		defer cancel()
		if rerr := m.store.Release(release, sk, token); rerr != nil {
			log.Error("bites: idempotency could not release the claim of a Claim that failed; a retry may get 409 until InFlight passes", "route", route, "error", rerr)
		}
		return bites.Response{}, err
	}
	switch e.State {
	case Claimed:
	case Running, Done:
		return m.again(ctx, req, next, e, fp)
	default:
		log.Error("bites: an idempotency.Store returned no State from Claim; it must return Claimed, Running or Done", "store", fmt.Sprintf("%T", m.store))
		return bites.Response{}, errors.New("idempotency: the store returned no state")
	}

	// The claim is ours. Whatever happens next, including a panic that unwinds through here, the
	// claim is completed or released, so a retry never waits for InFlight to pass, except when the
	// work was done and the store kept nothing of it (keep). Release names the claim by its token,
	// so a claim another request took after ours lapsed is kept.
	settled := false
	store := context.WithoutCancel(ctx) // the client may be gone; the work is done and its answer is kept all the same
	defer func() {
		if !settled {
			if err := m.store.Release(store, sk, token); err != nil {
				log.Error("bites: idempotency could not release a claim; a retry gets 409 until InFlight passes", "route", route, "error", err)
			}
		}
	}()
	res := next.Call(ctx)
	ans, keep, why := m.answerOf(res)
	switch {
	case !keep:
		log.Debug("bites: idempotency did not keep an answer", "route", route, "status", res.Status(), "reason", why)
		return res, nil
	case why != "":
		log.Warn("bites: idempotency did not keep an answer: "+why+"; a request sent again with this key is answered 409, and the work is not run twice", "route", route, "status", res.Status(), "limit", m.maxAnswer)
	}
	settled = true // the work is done: from here the claim is never released
	m.keep(store, log, route, Completion{Key: sk, Fingerprint: fp, Answer: ans, TTL: m.ttl})
	m.noteEvictions(ctx, log)
	return res, nil
}

// releaseWait is how long the release of a claim whose Claim failed may take, so a store that is
// gone does not hold the request.
const releaseWait = 5 * time.Second

// keep gives the store the answer of a request that did its work. A Complete that fails is tried
// once more, and then once with only that the request was handled (Answer.TooLarge), so a retry is
// a 409 and not a second run. When the store takes neither, the claim is left as it is: a retry is
// answered 409 until InFlight passes, and only then runs again.
func (m *middleware) keep(ctx context.Context, log *slog.Logger, route string, c Completion) {
	err := m.store.Complete(ctx, c)
	if err == nil {
		return
	}
	if err = m.store.Complete(ctx, c); err == nil {
		return
	}
	if !c.Answer.TooLarge {
		c.Answer = Answer{TooLarge: true}
		if m.store.Complete(ctx, c) == nil {
			log.Error("bites: idempotency could not keep an answer, only that the request was handled; a request sent again with this key is answered 409", "route", route, "error", err)
			return
		}
	}
	log.Error("bites: idempotency could not keep an answer or that the request was handled; a request sent again with this key is answered 409 until InFlight passes and then runs again", "route", route, "error", err, "in_flight", m.inFlight)
}

// newToken is 16 random bytes from the runtime's per-goroutine ChaCha8 generator, which is seeded
// from the system's and allocates nothing. A token is never a secret (no client sees it): it only
// tells one claim from another, so two of the same are a 2^-128 chance. The zero Token is skipped.
func newToken() Token {
	var t Token
	for t == (Token{}) {
		binary.LittleEndian.PutUint64(t[:8], rand.Uint64())
		binary.LittleEndian.PutUint64(t[8:], rand.Uint64())
	}
	return t
}

// badKey is the 400 of a missing, repeated or malformed key, naming the header in the location of
// its error as every client error does (ADR 0012).
func (m *middleware) badKey(message string) error {
	return bites.InvalidAt("header."+m.header, "%s", message)
}

// readKey reads the key from the header, which n lines carry.
func (m *middleware) readKey(req bites.Request, n int) (key, why string) {
	if n > 1 {
		return "", "the " + m.header + " header is sent " + strconv.Itoa(n) + " times: send it once"
	}
	v := req.Header(m.header)
	if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
		v = v[1 : len(v)-1]
	}
	if v == "" || len(v) > m.maxKey {
		return "", "the " + m.header + " header must be 1 to " + strconv.Itoa(m.maxKey) + " characters, printable ASCII with no space, quote or comma"
	}
	for i := 0; i < len(v); i++ {
		if c := v[i]; c <= ' ' || c > '~' || c == '"' || c == ',' {
			return "", "the " + m.header + " header must be 1 to " + strconv.Itoa(m.maxKey) + " characters, printable ASCII with no space, quote or comma"
		}
	}
	return v, ""
}

// again answers a request whose key is held or was answered already, once the route has let this
// caller in (ADR 0090): it runs the rest of the chain as for any request, the inner middleware,
// the Providers and the policies, with the Input and the handler left out. What they refused is
// the answer. What they let through is dropped whole, and duplicate answers.
func (m *middleware) again(ctx context.Context, req bites.Request, next bites.Next, e Entry, fp string) (bites.Response, error) {
	reqAPI.SetProbe(req, true)
	defer reqAPI.SetProbe(req, false) // also when the chain panics and an outer middleware recovers
	res := next.Call(ctx)
	if _, reached := reqAPI.Probe(req); !reached {
		return res, nil
	}
	return m.duplicate(req, e, fp)
}

// duplicate answers a request whose key is held or was answered already: 422 when it is not the
// same request, 409 while the first still runs, and the first answer when it has finished.
func (m *middleware) duplicate(req bites.Request, e Entry, fp string) (bites.Response, error) {
	if e.Fingerprint != fp {
		req.AddLogAttrs(slog.String("idempotency", "mismatch"))
		return bites.Response{}, bites.UnprocessableEntity("this %s was already used with a different request (another method, path, query or body): send a new key for a different request, and the same key only to repeat this one", m.header)
	}
	if e.State == Running {
		req.AddLogAttrs(slog.String("idempotency", "in_flight"))
		return bites.Response{}, bites.Conflict("a request with this %s is still running: retry after it has finished", m.header).WithHeader("Retry-After", "1")
	}
	a := e.Answer
	if a.TooLarge {
		req.AddLogAttrs(slog.String("idempotency", "too_large"))
		return bites.Response{}, bites.Conflict("a request with this %s was handled, but its answer was too large to keep, or the store could not keep it, and cannot be sent again: read the resource it changed instead of repeating the request", m.header)
	}
	req.AddLogAttrs(slog.String("idempotency", "replayed"))
	res := bites.NewResponse(a.Status)
	if a.ContentType != "" || len(a.Body) > 0 {
		res.SetBody(a.ContentType, string(a.Body))
	}
	for _, h := range a.Headers {
		res.AddHeader(h.Name, h.Value)
	}
	res.AddHeader(replayedHeader, "true")
	return res, nil
}

// hashRoom is the stack buffer the hashes are made in: the fields of a usual request fit in it, so
// the hash is one call on bytes that are already there. A request whose fields do not fit grows
// the buffer on the heap, as append does, and gives the same hash.
const hashRoom = 1024

// fingerprint is a hash of what makes two requests the same one: the method, the path and the
// query as sent, and the body as received. Each part is length-prefixed so that a boundary cannot
// be moved between them.
func fingerprint(req bites.Request, body []byte) string {
	var room [hashRoom]byte
	b := appendField(room[:0], req.Method())
	b = appendField(b, req.Path())
	b = appendField(b, req.RawQuery())
	b = binary.AppendUvarint(b, uint64(len(body)))
	if len(b)+len(body) > cap(b) {
		// A body that does not fit: hashed where it lies, not copied.
		h := sha256.New()
		h.Write(b)
		h.Write(body)
		var sum [sha256.Size]byte
		return hexOf(h.Sum(sum[:0]))
	}
	sum := sha256.Sum256(append(b, body...))
	return hexOf(sum[:])
}

// storeKey is the key the store sees: a hash of the route, the host, the scope and the client's key,
// so a key is never shared by two routes, two hosts or two clients, the store never holds a credential or the key
// itself, and a key has a fixed length whatever the client sent.
func (m *middleware) storeKey(req bites.Request, route, key string) string {
	var room [hashRoom]byte
	b := appendField(room[:0], route)
	b = appendField(b, strings.ToLower(req.Host())) // an app may tell its tenants apart by it
	if m.scope != nil {
		b = appendField(b, m.scope(req))
	} else {
		b = appendAuthorization(b, req)
		b = appendJoinedHeader(b, req, "cookie")
	}
	b = appendField(b, key)
	sum := sha256.Sum256(b)
	return hexOf(sum[:16])
}

// hexOf is sum in lower-case hex, the one allocation of a key or a fingerprint.
func hexOf(sum []byte) string {
	var out [2 * sha256.Size]byte
	hex.Encode(out[:], sum)
	return string(out[:2*len(sum)])
}

// appendField appends s, preceded by its length.
func appendField(dst []byte, s string) []byte {
	return append(binary.AppendUvarint(dst, uint64(len(s))), s...)
}

// appendAuthorization appends every Authorization line of the request. One line, or none, is
// appended as the value itself, which is what the key of a kept answer was made of before the other
// lines counted; two or more are appended joined, each followed by a newline, which no one line
// holds, so the two forms never meet.
func appendAuthorization(dst []byte, req bites.Request) []byte {
	if countHeader(req, "authorization") > 1 {
		return appendJoinedHeader(dst, req, "authorization")
	}
	return appendField(dst, req.Header("authorization"))
}

// appendJoinedHeader appends, as one field, every line of a header, each followed by a newline,
// since a Cookie header may be sent as several lines and Request.Header returns the first.
func appendJoinedHeader(dst []byte, req bites.Request, name string) []byte {
	n := 0
	for k, v := range req.Headers() {
		if strings.EqualFold(k, name) {
			n += len(v) + 1
		}
	}
	dst = binary.AppendUvarint(dst, uint64(n))
	for k, v := range req.Headers() {
		if strings.EqualFold(k, name) {
			dst = append(append(dst, v...), '\n')
		}
	}
	return dst
}

// countHeader is how many lines of the head carry the header called name.
func countHeader(req bites.Request, name string) int {
	n := 0
	for k := range req.Headers() {
		if strings.EqualFold(k, name) {
			n++
		}
	}
	return n
}

// answerOf turns what the chain produced into an answer to keep. keep is false when the request
// did not do its work (an error, a refusal, a stream) and the claim is released; keep with a
// non-empty why is an answer too large, kept as the marker.
func (m *middleware) answerOf(res bites.Response) (ans Answer, keep bool, why string) {
	st := res.Status()
	if st < 200 || st >= 400 {
		return ans, false, "the status " + strconv.Itoa(st) + " is not a 2xx or a 3xx, so the request did not do its work"
	}
	if res.Streaming() {
		return ans, false, "the answer is a stream"
	}
	kind, pending, lines, text := respAPI.Answer(res)
	var size int
	switch kind {
	case coreapi.Pending:
		size = len(pending)
		ans.Headers = appendLines(ans.Headers, lines)
	case coreapi.Fresh:
		size = len(text)
	default:
		return ans, false, "the answer is not one the chain produced"
	}
	for i := 0; ; i++ {
		name, value, ok := respAPI.Pair(res, i)
		if !ok {
			break
		}
		ans.Headers = append(ans.Headers, Header{name, value})
	}
	ct := res.ContentType()
	size += len(ct)
	for _, h := range ans.Headers {
		size += len(h.Name) + len(h.Value)
	}
	if size > m.maxAnswer {
		return Answer{TooLarge: true}, true, "the answer is " + strconv.Itoa(size) + " bytes of Content-Type, headers and body, over MaxAnswer"
	}
	if kind == coreapi.Pending {
		ans.Body = bytes.Clone(pending)
	} else {
		ans.Body = []byte(text)
	}
	ans.Status, ans.ContentType = st, ct
	return ans, true, ""
}

// appendLines parses the header lines the engine holds ("Name: value\r\n") into pairs, leaving
// out Content-Type, which the answer keeps beside them.
func appendLines(dst []Header, block []byte) []Header {
	for len(block) > 0 {
		i := bytes.Index(block, []byte("\r\n"))
		if i < 0 {
			i = len(block)
		}
		line := block[:i]
		block = block[min(len(block), i+2):]
		c := bytes.IndexByte(line, ':')
		if c <= 0 {
			continue
		}
		name := string(line[:c])
		if strings.EqualFold(name, "content-type") {
			continue
		}
		dst = append(dst, Header{name, strings.TrimLeft(string(line[c+1:]), " ")})
	}
	return dst
}

// noteEvictions says, at most every ten seconds, that the in-memory store dropped answers before
// their time to live to make room, since a retry of one of them runs again.
func (m *middleware) noteEvictions(ctx context.Context, log *slog.Logger) {
	if m.mem == nil || !m.mem.evicted() {
		return
	}
	now := bites.Now(ctx).UnixNano()
	last := m.lastWarn.Load()
	if now-last < int64(10*time.Second) || !m.lastWarn.CompareAndSwap(last, now) {
		return
	}
	// Only here, so a line held back keeps the count for the next one.
	forKeys, forBytes := m.mem.takeEvicted()
	bound := "MaxBytes"
	switch {
	case forBytes == 0:
		bound = "MaxKeys"
	case forKeys != 0:
		bound = "MaxKeys and MaxBytes"
	}
	log.Warn("bites: the in-memory idempotency store dropped answers before their TTL to stay within "+bound+"; a request sent again with one of those keys runs again: raise the bound, put a rate limit in front, or use a shared Store",
		slog.Int64("dropped", forKeys+forBytes), slog.String("bound", bound),
		slog.Int("keys", m.mem.len()), slog.Int64("max_keys", m.mem.maxKeys),
		slog.Int("bytes", m.mem.totalBytes()), slog.Int64("max_bytes", m.mem.maxBytes))
}

// checkRoute refuses a route that cannot keep an answer or compare a body: one that returns a
// File or a stream, whose answer is written after the chain has returned, and one whose body is an
// Upload, a multipart form or a BodyReader, which is read part by part and never whole. With no
// Scope it also refuses a POST or PATCH route that reads a credential the default scope does not
// cover, since its callers would share their keys (ADR 0090).
func (m *middleware) checkRoute(r coreapi.Route) error {
	writes := r.Method == "POST" || r.Method == "PATCH"
	if m.required && r.Own && !writes {
		return errors.New("idempotency.Options.Required is set on a " + r.Method + " route, which needs no key: only POST and PATCH are claimed and every other method passes through, so Required does nothing here: take idempotency off this route, or put it on the POST or PATCH route that needs the key")
	}
	if r.WritesLater {
		return errors.New("idempotency is on a route that returns a File or a stream, whose body is written after the middleware has returned, so there is no answer to keep: take idempotency off this route, or return the answer whole")
	}
	if r.BodyInParts {
		return errors.New("idempotency is on a route whose body is an Upload, a multipart form or a BodyReader, which is read part by part and cannot be compared whole: take idempotency off this route, or have the client create the resource with a JSON request and send the file to it")
	}
	if writes && r.Deadline > m.inFlight {
		return fmt.Errorf("idempotency is on a route that may run for %v, longer than its InFlight of %v: the claim lapses while the handler still runs, so a request sent again runs the work a second time beside it: raise idempotency.Options.InFlight (and TTL, which bounds it) to at least %v, or lower the route's bites.Timeout (without one, Limits.HandlerTimeout and, for a route with a body, its BodyTimeout)", r.Deadline, m.inFlight, r.Deadline)
	}
	if m.scope == nil && r.KeyIn != "" && writes {
		from, such := "a credential of type "+r.KeyIn, ""
		switch r.KeyIn {
		case "header":
			from, such = "a credential from the header "+r.KeyName, ", such as func(req bites.Request) string { return req.Header("+strconv.Quote(r.KeyName)+") }, which is hashed and never stored"
		case "query":
			from = "a credential from the query parameter " + r.KeyName
		}
		return errors.New("idempotency is on a route that reads " + from + ", which the default scope (the Authorization and Cookie headers) does not cover, so callers with different credentials would share their " + m.header + " keys and one could be answered with another's answer: give this route an idempotency.New whose Options.Scope returns what names the caller" + such)
	}
	return nil
}

// isToken reports whether s is an HTTP token (RFC 9110 5.6.2): a header name.
func isToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
		case strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0:
		default:
			return false
		}
	}
	return true
}
