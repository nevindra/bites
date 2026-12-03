package limit

import (
	"context"
	"net/netip"
	"strconv"
	"time"
	"unsafe"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/internal/limithook"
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
	// keeps each one's buckets under its Name.
	Store Store

	// MaxKeys bounds the in-memory store: 100,000 keys when zero, about 5 MB (50 B a key). It is
	// refused together with Store.
	MaxKeys int
}

// Store keeps the buckets of Rate limiters outside the process, so several instances share them
// (Redis, Postgres). Take spends Take.Cost requests of the bucket of Take.Key for the limiter
// Take.Limiter, at bites.Now(ctx), for a bucket of Take.Burst requests that earns one back every
// Take.Interval, and says what is left. A store keeps the buckets of each Limiter apart, so two
// limiters with one key never share a bucket. It must be atomic for a limiter and a key: two
// instances taking at once must not both get the last request. An error is the answer to the
// request (a 500): a store that should fail open returns Allowed with its error swallowed, a
// choice ADR 0055 leaves to the application. bitetest.TestRateLimitStore holds a Store to this
// contract.
type Store interface {
	Take(ctx context.Context, t Take) (Decision, error)
}

// Take is one request to a Store: what to spend, from which bucket. A Rate fills every field.
type Take struct {
	// Limiter is the Name of the Rate taking; the store keeps each Limiter's buckets apart.
	Limiter string
	// Key is the bucket's key within the limiter: a client's address, a user's id, an email.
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
	store    Store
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
	l := &Rate{
		interval: o.Period / time.Duration(o.Limit),
		burst:    o.Burst,
		key:      o.Key,
		store:    o.Store,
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
// limit is answered 429 problem+json with Retry-After and the same two headers, and goes no
// further. Give the Rate to app.Use to count every request, 404s included, or with Use to a group
// or a route for a limit of their own. With the in-memory store and the default key it allocates
// nothing for a key it has seen.
func (l *Rate) Serve(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
	var d Decision
	var err error
	if l.key != nil {
		d, err = l.take(ctx, bites.Now(ctx), l.key(req))
	} else {
		d, err = l.takeAddr(ctx, req)
	}
	if err != nil {
		return bites.Response{}, err
	}
	if !d.Allowed {
		return bites.Response{}, l.refusal(d)
	}
	res := next.Call(ctx)
	res.AddHeader("RateLimit-Policy", l.policy)
	res.AddHeader("RateLimit", rateLimitValue(req, l.name, d.Remaining, d.Reset))
	return res, nil
}

// Describe declares the 429 for the API document (ADR 0069), the room of the RateLimit header in
// the request's slab (ADR 0055) and the Name no other Rate the app is given may have. It is read
// at Registration, through bites.Describer.
func (l *Rate) Describe() bites.MiddlewareInfo {
	return describe(limithook.Decl{
		Name: "limit.Rate", Answers: []int{429}, Room: rateRoom,
		Kind: "limit.Rate", Limiter: l.name, Same: l,
		Why: "a Store keeps a limit's buckets under its Name and the RateLimit headers name it, so the two would share buckets and headers",
	})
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
	d, err := l.take(ctx, bites.Now(ctx), key)
	if err != nil {
		return err
	}
	if !d.Allowed {
		return l.refusal(d)
	}
	return nil
}

func (l *Rate) refusal(d Decision) error {
	retry := ceilSeconds(d.RetryAfter)
	return bites.TooManyRequests("the rate limit is reached; retry after "+strconv.FormatInt(retry, 10)+" s").
		WithHeader("Retry-After", strconv.FormatInt(retry, 10)).
		WithHeader("RateLimit-Policy", l.policy).
		WithHeader("RateLimit", `"`+l.name+`";r=0;t=`+strconv.FormatInt(retry, 10))
}

// take spends one request of a key given as a string, at now.
func (l *Rate) take(ctx context.Context, now time.Time, key string) (Decision, error) {
	if l.mem != nil {
		return l.mem.take(unsafe.Slice(unsafe.StringData(key), len(key)), now, l.burst, l.interval, 1), nil
	}
	return l.store.Take(ctx, Take{Limiter: l.name, Key: key, Burst: l.burst, Interval: l.interval, Cost: 1})
}

// takeAddr spends one request of the client address's bucket, the key built on the stack: a tag
// byte, then 4 bytes for IPv4 or the 8 bytes of the /64 for IPv6.
func (l *Rate) takeAddr(ctx context.Context, req bites.Request) (Decision, error) {
	a := req.ClientAddr()
	now := bites.Now(ctx)
	if l.mem != nil {
		// A tag byte no UTF-8 text starts with (0xfe, 0xff) keeps an address from sharing a
		// bucket with a key Allow or a Key function gave the same limiter.
		var buf [9]byte
		var k []byte
		if a.Is4() {
			b := a.As4()
			k = append(append(buf[:0], 0xfe), b[:]...)
		} else {
			b := a.As16()
			k = append(append(buf[:0], 0xff), b[:8]...)
		}
		return l.mem.take(k, now, l.burst, l.interval, 1), nil
	}
	key := a.String()
	if a.Is6() {
		key = netip.PrefixFrom(a, 64).Masked().String()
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

func ceilSeconds(d time.Duration) int64 {
	if d <= 0 {
		return 0
	}
	return int64((d + time.Second - 1) / time.Second)
}
