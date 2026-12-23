package limit

import (
	"context"
	"net/netip"
	"strconv"
	"time"
	"unsafe"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/internal/coreapi"
)

// Rate limiting (ADR 0055): a token bucket per key, kept as one number a key (GCRA, the generic
// cell rate algorithm, which is a token bucket written as the time the bucket will next be
// full), in a bounded in-memory store by default or in a shared Store the application supplies.

// RateOptions configures a Rate.
type RateOptions struct {
	// Name names the limit: in the RateLimit-Policy and RateLimit headers, in Take.Limiter, which
	// a shared Store keeps the buckets under, and in the refusal of a second limiter of that name.
	// Required: at most 16 letters, digits, '-' or '_', such as "login". Instances of one
	// application give a limit the same Name, so they share its buckets in a Store.
	Name string

	// Limit is how many requests a key may make in a Period, on average. Required.
	Limit int

	// Period is the time Limit is counted over, in whole seconds (time.Minute). Required. A key
	// earns one request back every Period/Limit.
	Period time.Duration

	// Burst is how many requests a key may make at once, the size of its bucket; Limit when zero.
	Burst int

	// Key is what the middleware limits by; the client's address when nil (Request.ClientAddr,
	// behind trusted proxies as ADR 0025 says), with an IPv6 client keyed by its /64, since one
	// host is usually given a whole /64. A Key that returns "" limits all those requests as one
	// key. Allow takes its key as an argument and does not use this.
	Key func(bites.Request) string

	// Store is a shared store, for limits that hold across several instances of the app; the
	// in-memory store of this limiter when nil. One Store may serve any number of limiters: it
	// keeps each one's buckets under its Name. A Store with a lifetime is given to app.Manage too:
	// Check refuses the app otherwise, and a Rate used only by Allow logs it at Warn once.
	Store Store

	// OnStoreError says what the limit does when Store returns an error: FailClosed answers the
	// request with the error (a 500), FailOpen lets the request through and logs the error at
	// Warn. It is required with Store, because the choice is the application's (a limit that
	// protects a sign-in may want FailClosed, one that only smooths load FailOpen), and refused
	// without one, since the in-memory store cannot fail.
	OnStoreError FailMode

	// MaxKeys is the most keys the in-memory store holds: 100,000 when zero, about 5 MB of client
	// addresses (50 B each) and at most about 8 MB of other keys (80 B each, however long the key,
	// since one over 32 bytes is kept as a hash). A new key past it drops the key closest to a full
	// bucket. It is refused together with Store.
	MaxKeys int

	// OnLimit returns the error Serve answers when a request exceeds the limit (for example
	// bites.NotFound("not found") so a token-lookup route does not act as an existence oracle).
	// When nil (the default), Serve answers 429 Too Many Requests with Retry-After,
	// RateLimit-Policy and RateLimit headers. If OnLimit returns nil, Serve falls back to that
	// default 429 rather than letting an over-limit request through. OnLimit applies to Serve
	// only; Allow has no Request and always returns the 429.
	OnLimit func(bites.Request) error
}

// FailMode is what a Rate does when its Store returns an error (RateOptions.OnStoreError). The
// zero value is no choice, which NewRate refuses together with a Store.
type FailMode int

const (
	// FailClosed answers a request whose bucket the store could not read with the store's error,
	// a 500. While the store is down, every request the limit covers fails.
	FailClosed FailMode = iota + 1
	// FailOpen lets a request whose bucket the store could not read go on, with no RateLimit
	// headers, and logs the error at Warn on every such request. While the store is down the
	// limit does not limit.
	FailOpen
)

// Store keeps the buckets of Rate limiters outside the process, so several instances share them
// (Redis, Postgres). Take spends Take.Cost requests of the bucket of Take.Key for the limiter
// Take.Limiter, at bites.Now(ctx), for a bucket of Take.Burst requests that earns one back every
// Take.Interval, and says what is left. A store keeps the buckets of each Limiter apart, so two
// limiters with one key never share a bucket. It must be atomic for a limiter and a key: two
// instances taking at once must not both get the last request. An error is handled as the
// limit's RateOptions.OnStoreError says: FailClosed answers the request with it (a 500), FailOpen
// logs it and lets the request through, so a store needs no wrapper to fail open.
// bitetest.TestRateLimitStore holds a Store to this contract.
type Store interface {
	Take(ctx context.Context, t Take) (Decision, error)
	// Reset forgets the bucket of key for limiter, so the key's next Take finds a full bucket.
	// A key with no bucket is not an error, and no other key or limiter is touched. A Rate calls
	// it from Rate.Reset, which a sign-in uses to forgive the tries of a user who got in.
	Reset(ctx context.Context, limiter, key string) error
}

// Take is one request to a Store: what to spend, from which bucket. A Rate fills every field.
type Take struct {
	// Limiter is the Name of the Rate taking; the store keeps each Limiter's buckets apart.
	Limiter string
	// Key is the bucket's key within the limiter: a user's id or an email, as the application gave
	// it to Allow or made it in RateOptions.Key, or a client's address. An address is written as
	// "\x01addr:" and the address (an IPv6 client's /64, such as "\x01addr:2001:db8:1:2::/64"), and a
	// given key that starts with the byte 0x01 has one more put before it, so the two never meet. A
	// store treats Key as opaque.
	Key string
	// Burst is the size of the bucket, at least 1.
	Burst int
	// Interval is the time the bucket takes to earn one request back, above zero.
	Interval time.Duration
	// Cost is how many requests this take spends; 0 means 1. A Rate spends 1. A store answers a
	// negative Cost, or one above Burst, which no bucket could ever allow, with an error.
	Cost int
}

// Decision is what a Store answers for one Take.
type Decision struct {
	// Allowed is whether the request may go on.
	Allowed bool
	// Remaining is how many more requests the key may make now.
	Remaining int
	// RetryAfter is, when the request is not allowed, how long until one is.
	RetryAfter time.Duration
	// Reset is how long until the key's bucket is full again.
	Reset time.Duration
}

// Rate limits requests by key with a token bucket (ADR 0055). It is a bites.Middleware that
// limits by the client's address or RateOptions.Key; its Allow is for a Provider or a handler
// that knows the key only once it runs, such as the user's id. Make one with NewRate.
type Rate struct {
	interval time.Duration
	burst    int
	key      func(bites.Request) string
	onLimit  func(bites.Request) error
	store    Store
	// where is the line of the NewRate that was given store, and used looks once, at the first
	// Allow or Reset with a context of an app, for a store app.Manage was not given.
	where    string
	used     coreapi.FirstUse
	failOpen bool
	mem      *memoryBuckets
	name     string
	policy   string // the RateLimit-Policy value, built once
}

const (
	defaultMaxKeys = 100_000
	maxRateName    = 16
	// rateRoom is the room the app adds to the slab of a request whose chain holds a Rate, for
	// the RateLimit header it writes, so it costs no allocation (ADR 0055).
	rateRoom      = 64
	maxBucketSpan = 10 * 365 * 24 * time.Hour
)

// NewRate returns a Rate. It panics, naming the line it was called from, when Name is empty or
// not a short token, Limit or Period is not positive, Period is not whole seconds or is shorter
// than Limit requests can be spaced (a nanosecond each), Burst is negative or takes more than ten
// years to refill, or MaxKeys is negative or given with Store.
func NewRate(o RateOptions) *Rate {
	const fn = "limit.NewRate"
	if o.Name == "" || len(o.Name) > maxRateName || !isName(o.Name) {
		refuse(fn, "Name %q is not a name: give the limit a short name such as \"login\", at most %d letters, digits, '-' or '_', for its RateLimit headers and the Store to name it by", o.Name, maxRateName)
	}
	if o.Limit <= 0 {
		refuse(fn, "Limit is %d: give the number of requests a key may make in a Period, at least 1", o.Limit)
	}
	if o.Period < time.Second || o.Period%time.Second != 0 {
		refuse(fn, "Period is %v, which is not a whole number of seconds: the RateLimit headers count in seconds, so give time.Second or more in whole seconds", o.Period)
	}
	if o.Burst < 0 {
		refuse(fn, "Burst is %d: give zero for Limit, or the most requests a key may make at once", o.Burst)
	}
	if o.MaxKeys < 0 {
		refuse(fn, "MaxKeys is %d, which is not a bound: give zero for 100,000, or a positive number", o.MaxKeys)
	}
	if o.MaxKeys > 0 && o.Store != nil {
		refuse(fn, "MaxKeys is given with a Store: MaxKeys bounds the in-memory store, which a Store replaces, so bound the Store's own memory instead")
	}
	if o.Store != nil && o.OnStoreError != FailClosed && o.OnStoreError != FailOpen {
		refuse(fn, "Store is given with no OnStoreError: say what the limit does while the store is down, limit.FailClosed to answer every request it covers with a 500, or limit.FailOpen to let them through with a Warn in the log")
	}
	if o.Store == nil && o.OnStoreError != 0 {
		refuse(fn, "OnStoreError is given with no Store: it says what a failing Store does, and the in-memory store cannot fail, so remove it or give the Store")
	}
	l := &Rate{
		interval: o.Period / time.Duration(o.Limit),
		burst:    o.Burst,
		key:      o.Key,
		onLimit:  o.OnLimit,
		store:    o.Store,
		failOpen: o.OnStoreError == FailOpen,
		name:     o.Name,
		policy:   `"` + o.Name + `";q=` + strconv.Itoa(o.Limit) + ";w=" + strconv.FormatInt(int64(o.Period/time.Second), 10),
	}
	if l.burst == 0 {
		l.burst = o.Limit
	}
	if l.interval <= 0 {
		refuse(fn, "Limit %d in a Period of %v is more than one request a nanosecond", o.Limit, o.Period)
	}
	// The bucket's whole length in time is added to a Unix time in nanoseconds; ten years keeps
	// that sum far from overflowing an int64 (292 years).
	if int64(l.burst) > int64(maxBucketSpan/l.interval) {
		refuse(fn, "a Burst of %d at one request every %v takes more than ten years to refill: give a shorter Period or a smaller Burst", l.burst, l.interval)
	}
	if l.store != nil {
		l.where = callerWhere()
	}
	if l.store == nil {
		n := o.MaxKeys
		if n == 0 {
			n = defaultMaxKeys
		}
		l.mem = newMemoryBuckets(n)
	}
	return l
}

// Serve limits the request by the key of RateOptions.Key, the client's address when that is nil.
// An allowed request goes on, and its answer carries RateLimit-Policy and RateLimit; one over the
// limit is answered by RateOptions.OnLimit when set and non-nil, or otherwise 429 problem+json
// with Retry-After and the same two headers, and goes no further. Give the Rate to app.Use to
// count every request, 404s included, or with Use to a group or a route for a limit of their own.
// With the in-memory store and the default key it allocates nothing for a key it has seen.
func (l *Rate) Serve(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
	var d Decision
	var err error
	if l.key != nil {
		d, err = l.take(ctx, bites.Now(ctx), l.key(req))
	} else {
		d, err = l.takeAddr(ctx, req)
	}
	if err != nil {
		if !l.failOpen {
			return bites.Response{}, err
		}
		l.warnOpen(ctx, err)
		return next.Call(ctx), nil
	}
	if !d.Allowed {
		if l.onLimit != nil {
			if err := l.onLimit(req); err != nil {
				return bites.Response{}, err
			}
		}
		return bites.Response{}, l.refusal(d)
	}
	res := next.Call(ctx)
	res.AddHeader("RateLimit-Policy", l.policy)
	res.AddHeader("RateLimit", rateLimitValue(req, l.name, d.Remaining, d.Reset))
	return res, nil
}

// Describe declares the 429 for the API document when RateOptions.OnLimit is nil (ADR 0069), the
// room of the RateLimit header in the request's slab (ADR 0055) and the Name no other Rate the app
// is given may have. It is read at Registration, through bites.Describer.
func (l *Rate) Describe() bites.MiddlewareInfo {
	var answers []int
	if l.onLimit == nil {
		answers = []int{429}
	}
	return describe(coreapi.LimitDecl{
		Name: "limit.Rate", Answers: answers, Room: rateRoom,
		Kind: "limit.Rate", Limiter: l.name, Same: l,
		Store: l.store, StoreWhat: l.storeWhat(), StoreWhere: l.where,
		Why: "a Store keeps a limit's buckets under its Name and the RateLimit headers name it, so the two would share buckets and headers",
	})
}

// storeWhat is how a message names the call that was given the store.
func (l *Rate) storeWhat() string { return `limit.NewRate "` + l.name + `": Store` }

// looked holds the store to app.Manage for a Rate that no route or app holds (ADR 0079).
func (l *Rate) looked(ctx context.Context) {
	if l.store != nil {
		l.used.Check(ctx, l.store, l.storeWhat())
	}
}

// Allow spends one request of key's bucket. It returns nil when the request may go on; a 429
// *bites.StatusError carrying Retry-After, RateLimit-Policy and RateLimit when it may not; and the
// store's error when the store failed. ctx is the request's, or one derived from it, so the bucket
// is measured on the app's clock (bites.Now). It is for code that learns the key as it runs: the
// Provider of the authenticated user calls it with the user's id and returns its error, which is
// how a limit per user is written, since middleware runs before any Provider (ADR 0048), and a
// handler calls it with a key it read from the body (the email of a sign-in) and returns its
// error. The API document cannot see a call inside a Provider or a handler: give the routes
// bites.ErrorStatuses(429) to list the 429. Registration cannot see it either, so a Rate used only
// here is not checked against the Names of the others.
func (l *Rate) Allow(ctx context.Context, key string) error {
	l.looked(ctx)
	d, err := l.take(ctx, bites.Now(ctx), key)
	if err != nil {
		if l.failOpen {
			l.warnOpen(ctx, err)
			return nil
		}
		return err
	}
	if !d.Allowed {
		return l.refusal(d)
	}
	return nil
}

// Reset forgets key's bucket, so its next request finds the bucket full: what a sign-in calls
// once the password was right, so the tries a user spent typing it wrongly do not count against
// them later. It is for a key given to Allow or made by RateOptions.Key; the address a Rate
// limits by itself has no string key to reset. It does not lift a limit another Rate keeps: reset
// each Rate whose tries should be forgiven, and not the loose one that bounds an attacker who
// spreads guesses over many addresses. A Store that fails is handled as Allow handles it: its error
// is returned under FailClosed, and logged and dropped under FailOpen.
func (l *Rate) Reset(ctx context.Context, key string) error {
	if l.mem != nil {
		l.mem.reset(unsafe.Slice(unsafe.StringData(key), len(key)))
		return nil
	}
	l.looked(ctx)
	if err := l.store.Reset(ctx, l.name, storeKey(key)); err != nil {
		if l.failOpen {
			l.warnOpen(ctx, err)
			return nil
		}
		return err
	}
	return nil
}

// warnOpen logs a store error the limit let the request through on (FailOpen).
func (l *Rate) warnOpen(ctx context.Context, err error) {
	bites.Logger(ctx).Warn("bites: a limit's store failed and the request was let through (OnStoreError is FailOpen); the limit does not limit while the store is down",
		"limiter", l.name, "error", err)
}

func (l *Rate) refusal(d Decision) error {
	retry := max(1, ceilSeconds(d.RetryAfter)) // "retry after 0 s" would invite the request straight back
	return bites.TooManyRequests("the rate limit is reached; retry after %d s", retry).
		WithHeader("Retry-After", strconv.FormatInt(retry, 10)).
		WithHeader("RateLimit-Policy", l.policy).
		WithHeader("RateLimit", `"`+l.name+`";r=0;t=`+strconv.FormatInt(retry, 10))
}

// take spends one request of a key given as a string, at now.
func (l *Rate) take(ctx context.Context, now time.Time, key string) (Decision, error) {
	if l.mem != nil {
		return l.mem.take(unsafe.Slice(unsafe.StringData(key), len(key)), now, l.burst, l.interval, 1), nil
	}
	return l.store.Take(ctx, Take{Limiter: l.name, Key: storeKey(key), Burst: l.burst, Interval: l.interval, Cost: 1})
}

// addrMark starts the Take.Key of a client's address. storeKey doubles the first byte of a key
// given as a string that starts the same way, so no key of Allow or of a Key function is ever the
// key of an address. It is a byte a text column keeps.
const addrMark = "\x01addr:"

// storeKey is what a Store is given for a key that is a string: the key itself, or the key behind
// one more 0x01 when it starts with that byte, which is where the addresses are.
func storeKey(key string) string {
	if key != "" && key[0] == addrMark[0] {
		return addrMark[:1] + key
	}
	return key
}

// takeAddr spends one request of the client address's bucket, the key built on the stack: a tag
// byte, then 4 bytes for IPv4 or the 8 bytes of the /64 for IPv6. A request with no valid address
// has a bucket of its own, not the one of ::/64, where the loopback address ::1 is.
func (l *Rate) takeAddr(ctx context.Context, req bites.Request) (Decision, error) {
	a := req.ClientAddr()
	now := bites.Now(ctx)
	if l.mem != nil {
		// A tag byte no UTF-8 text starts with (0xfe, 0xff) keeps an address from sharing a
		// bucket with a key Allow or a Key function gave the same limiter.
		var buf [9]byte
		var k []byte
		if !a.IsValid() {
			k = append(buf[:0], 0xfd)
		} else if a.Is4() {
			b := a.As4()
			k = append(append(buf[:0], 0xfe), b[:]...)
		} else {
			b := a.As16()
			k = append(append(buf[:0], 0xff), b[:8]...)
		}
		return l.mem.take(k, now, l.burst, l.interval, 1), nil
	}
	key := addrMark + "none"
	switch {
	case a.Is6():
		key = addrMark + netip.PrefixFrom(a, 64).Masked().String()
	case a.IsValid():
		key = addrMark + a.String()
	}
	return l.store.Take(ctx, Take{Limiter: l.name, Key: key, Burst: l.burst, Interval: l.interval, Cost: 1})
}

// rateLimitValue writes `"name";r=remaining;t=reset` in the request's slab, which the app made
// room for (rateRoom), so the header costs no allocation of its own.
func rateLimitValue(req bites.Request, name string, remaining int, reset time.Duration) string {
	var tmp [rateRoom + 16]byte
	b := append(tmp[:0], '"')
	b = append(b, name...)
	b = append(b, `";r=`...)
	b = strconv.AppendInt(b, int64(remaining), 10)
	b = append(b, ";t="...)
	b = strconv.AppendInt(b, ceilSeconds(reset), 10)
	dst := reserve(req, len(b))
	if dst == nil {
		return string(b)
	}
	copy(dst, b)
	return unsafe.String(&dst[0], len(dst))
}

// ceilSeconds is d in whole seconds, rounded up, and 0 when d is not positive. It does not add to
// d before dividing, so the longest Duration a Store can answer does not wrap around.
func ceilSeconds(d time.Duration) int64 {
	if d <= 0 {
		return 0
	}
	s := int64(d / time.Second)
	if d%time.Second != 0 {
		s++
	}
	return s
}
