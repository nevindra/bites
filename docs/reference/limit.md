# limit

**The core's package of request limits: `Rate`, a token bucket per key with its `Store` for a limit shared by several instances, and `Concurrency`, a bound on the requests running at once with a bounded backlog and a 503 for the rest. Each is a `bites.Middleware` itself.**

**Guide:** [limits](../guide/limits.md), [security](../guide/security.md) · **Design:** [limits](../design/limits.md), [security](../design/security.md)

`github.com/nevindra/bites/limit` is part of the core and imports only the standard library and `bites`. A limiter is given with `Use` to the app, a group or a route, as any middleware is; a `Rate` is also called from a Provider or a handler with `Allow`. One limiter given to several scopes is one limit they share; a limiter made for each scope is a limit for each. The decisions are [ADR 0055](../adr/0055-rate-limiting-is-a-token-bucket-per-key-with-a-bounded-store.md) for `Rate` and [ADR 0091](../adr/0091-a-concurrency-limiter-bounds-the-requests-running-queues-a-few-and-answers-the-rest-503.md) for `Concurrency`.

<!-- compiles: body -->
```go
perIP := limit.NewRate(limit.RateOptions{Name: "api", Limit: 600, Period: time.Minute, Burst: 100})
reports := limit.NewConcurrency(limit.ConcurrencyOptions{Name: "reports", Limit: 4})
app.Use(perIP)
app.Public().Get("/reports/year", func(ctx context.Context, in struct{}) (bites.Text, error) {
	return bites.Text{}, nil
}, bites.Use(reports))
```

**Two limiters of one kind with one `Name` are refused at Registration** when the app is given both (with `App.Use`, `Router.Use`, `Use` on a route, or a `UseEach` function), naming where each was given: a shared `Store` keeps a `Rate`'s buckets under its `Name`, and the 503, the log and `Stats` name a `Concurrency` by its own. The same limiter given twice is one limit, not a clash, and so is one wrapped with `bites.Wrap`. A `Rate` used only through `Allow` is called inside a Provider or a handler, which Registration does not run, so its `Name` cannot be compared: give it a `Name` no other limiter has.

Each constructor refuses a configuration that cannot work with a `*bites.RegistrationError` naming the constructor (`limit.NewRate`, `limit.NewConcurrency`), the field and the line it was called from.

## Rate limiting

### `limit.NewRate`

```go
func NewRate(o RateOptions) *Rate
```

NewRate returns a token-bucket limiter. It panics when `Name` is empty or not up to 16 letters, digits, `-` or `_`; when `Limit` or `Period` is not positive, `Period` is not whole seconds, or the limit is more than one request a nanosecond; when `Burst` or `MaxKeys` is negative or the bucket takes more than ten years to refill; when `MaxKeys` is given with a `Store`; when a `Store` is given without `OnStoreError`; and when `OnStoreError` is given without a `Store`.

A `Store` with a lifetime (`pg/ratelimit`, `redis/ratelimit`) is given to [`app.Manage`](./app.md#appmanage) too. For a `Rate` on the app, a Router or a route, `Check` refuses the app otherwise: `app: limit.NewRate "login": Store: redisratelimit/bites:rl was never given to app.Manage: its Check is not made at start, ...`. A `Rate` used only by `Allow` or `Reset` has no route to check, so its first call with a context of the app logs that at Warn.

### `limit.Rate`

```go
type Rate struct {
	// unexported fields
}
```

Rate limits requests by key: a key may make `Burst` requests at once and earns one back every `Period/Limit`. One `Rate` is one set of buckets, shared by every place it is used. It is a `bites.Middleware`, so it is given to `Use` as it is.

### `limit.Rate.Serve`

```go
func (l *Rate) Serve(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error)
```

Serve limits the request by `RateOptions.Key`, or by `Request.ClientAddr` when that is nil, an IPv6 client keyed by its /64, and a request with no valid address has a bucket of its own. An allowed answer carries `RateLimit-Policy: "api";q=600;w=60` and `RateLimit: "api";r=57;t=3`; a request over the limit is answered by `RateOptions.OnLimit(req)` when set and non-nil, or otherwise a 429 problem+json with `Retry-After` (at least 1 second) and the same two headers, and goes no further. On the app it also counts 404s. With the in-memory store and the default key it allocates nothing for a key it holds: the `RateLimit` header is written in room the app reserved in the request's slab at Registration. Every operation behind a limiter whose `OnLimit` is nil, on the route, a group or the app, has a 429 in the API document ([ADR 0069](../adr/0069-the-api-document-states-what-a-routes-providers-and-middleware-ask-and-answer-and-a-route-can-be-left-out.md)).

### `limit.Rate.Describe`

```go
func (l *Rate) Describe() bites.MiddlewareInfo
```

Describe is what Registration reads through [`bites.Describer`](./middleware.md#describer): the name `limit.Rate`, the 429 it answers when `RateOptions.OnLimit` is nil (omitted when `OnLimit` is set, so routes document their own status with `ErrorStatuses`), the room of its header in the request's slab, and its `Name` for the check that no other `Rate` the app is given has it. The last two are fields only the core can set; the limiter reaches them through an internal package, as the design page says.

### `limit.Rate.Allow`

```go
func (l *Rate) Allow(ctx context.Context, key string) error
```

Allow spends one request of `key`'s bucket: nil when the request may go on, a 429 `*bites.StatusError` with `Retry-After`, `RateLimit-Policy` and `RateLimit` when it may not, and the store's error when the store failed. `ctx` is the request's, or one derived from it, and the bucket is measured on the app's clock ([`bites.Now`](./app.md#now)); on another context it is the real clock. A limit per user is a policy that calls it with the user's id, since middleware runs before any Provider and a policy runs after the user's Provider; it limits the routes of its Router only, and the routes list the 429 with `ErrorStatuses(429)`. A limit by a key in the body (the email of a sign-in) is the handler calling it with `in.Body.Email` and returning its error:

<!-- compiles: body -->
```go
type User struct{ ID int64 }
perUser := limit.NewRate(limit.RateOptions{Name: "per-user", Limit: 60, Period: time.Minute})
app.Provide(func(context.Context, struct{}) (User, error) { return User{ID: 1}, nil }) // authenticate here
perUserPolicy := bites.Allow(func(ctx context.Context, u User) error {
	return perUser.Allow(ctx, strconv.FormatInt(u.ID, 10))
})
app.Require(bites.Authenticated[User](), perUserPolicy).Get("/me", func(context.Context, struct{}) (User, error) {
	return User{ID: 1}, nil
}, bites.ErrorStatuses(429))
```

The API document cannot see a call inside a policy or a handler, so give the routes [`ErrorStatuses(429)`](./openapi.md#errorstatuses): their 429 is then documented as the rate limit's answer, with its headers. A call inside the user's Provider limits every route that asks for the user and leaves the 429 out of all their documents, so a policy is the spelling.

### `limit.Rate.Reset`

```go
func (l *Rate) Reset(ctx context.Context, key string) error
```

Reset forgets `key`'s bucket, so the key's next request finds the bucket full. It is for a key given to `Allow` or made by `RateOptions.Key`: a sign-in calls it once the password was right, so the tries a user spent mistyping it do not count against them later ([`auth.Accounts.Attempt`](./auth.md#authaccountsattempt) does that for `PerClient`). It does not lift another limit: reset the `Rate` whose tries should be forgiven, never the looser one that bounds guesses from many addresses. The address a `Rate` limits by itself has no string key to reset. A store that fails is handled as `Allow` handles it: its error is returned under `FailClosed`, logged at Warn and dropped under `FailOpen`.

### `limit.RateOptions`

```go
type RateOptions struct {
	Name         string
	Limit        int
	Period       time.Duration
	Burst        int
	Key          func(bites.Request) string
	Store        Store
	OnStoreError FailMode
	MaxKeys      int
	OnLimit      func(bites.Request) error
}
```

RateOptions configures `NewRate`. `Name` is required: it is the policy's name in the headers, the `Take.Limiter` a `Store` keeps the buckets under, and what the refusal of a second limiter of that name says. `Limit` requests a `Period` (whole seconds) are required. `Burst` is `Limit` when zero. `Key` replaces the client address for `Serve`; a key of `""` is one bucket shared by every request that has it. `Store` is a shared store; `OnStoreError` is required with it and refused without it, and says what the limit does when the store fails ([`FailMode`](#limitfailmode)). Without a `Store` the limiter's own in-memory store holds at most `MaxKeys` keys (100,000 when zero; about 50 B for a client address and at most 80 B for any other key, since one over 32 bytes is kept as a 128-bit hash), dropping first the keys whose bucket is full again. `OnLimit` customises the error `Serve` returns when a request exceeds the limit (for example `bites.NotFound("not found")` on an anti-oracle lookup route); when nil (the default), `Serve` answers the standard 429 with `Retry-After`, `RateLimit-Policy` and `RateLimit`, and if `OnLimit` returns nil it falls back to that default 429 rather than letting the request through. `OnLimit` applies to `Serve` only; `Allow` always returns the 429.

### `limit.FailMode`

```go
type FailMode int
```

FailMode says what a `Rate` does when its `Store` returns an error, as `RateOptions.OnStoreError`. The zero value is no choice, which `NewRate` refuses together with a `Store`.

### `limit.FailClosed`

```go
const FailClosed FailMode = iota + 1
```

FailClosed answers a request whose bucket the store could not read with the store's error, a 500. While the store is down, every request the limit covers fails.

### `limit.FailOpen`

```go
const FailOpen FailMode
```

FailOpen lets a request whose bucket the store could not read go on, with no `RateLimit` headers, and logs the error at Warn on every such request. While the store is down the limit does not limit.

### `limit.Store`

```go
type Store interface {
	Take(ctx context.Context, t Take) (Decision, error)
	Reset(ctx context.Context, limiter, key string) error
}
```

`Reset` forgets the bucket of `key` for `limiter`, so the key's next `Take` finds a full one; a key with no bucket is not an error and no other key or limiter is touched. Store keeps buckets outside the process, so several instances share them; one store serves every limiter, each under its `Take.Limiter`. `Take` spends `t.Cost` requests of the bucket of `t.Key` at `bites.Now(ctx)`, atomically for a limiter and a key. Its error is the answer (a 500): the limiter fails closed, and a store that should fail open returns `Allowed` and swallows its error. The key `Serve` gives for the client's address is the byte `0x01`, `addr:` and the address as text, or its `/64` prefix for IPv6 (`addr:none` with no address). A key of `Allow`, `Key` or `Reset` is given as it is, except that a leading `0x01` is doubled, so it is never the key of an address. [`bitetest.TestRateLimitStore`](./bitetest.md#bitetesttestratelimitstore) holds a store to this contract; [`pg/ratelimit`](./pgratelimit.md) and [`redis/ratelimit`](./redisratelimit.md) are the first-party ones.

### `limit.Take`

```go
type Take struct {
	Limiter  string
	Key      string
	Burst    int
	Interval time.Duration
	Cost     int
}
```

Take is one request to a `Store`. `Limiter` is the `Name` of the `Rate` taking, which the store mixes into the key's hash so two limiters never share a bucket; `Key` is the bucket within it, any bytes, the client's address starting with the byte `0x01` (see [`limit.Store`](#limitstore)); `Burst` is the bucket's size and `Interval` the time it takes to earn one request back. `Cost` is how many requests the take spends, 1 when zero; a `Rate` spends 1, and a store answers a negative cost or one above `Burst` with an error. The fields are a struct so a store gains a field without a new signature, and the time is not one of them: a store reads `bites.Now(ctx)`, the clock of the app whose request it serves.

### `limit.Decision`

```go
type Decision struct {
	Allowed    bool
	Remaining  int
	RetryAfter time.Duration
	Reset      time.Duration
}
```

Decision is what a store answers: whether the request may go on, how many more the key may make now, how long until one is allowed when it is not, and how long until the bucket is full.

## Concurrency limit

### `limit.NewConcurrency`

```go
func NewConcurrency(o ConcurrencyOptions) *Concurrency
```

NewConcurrency returns a limiter that lets at most `Limit` requests run at once behind it, queues up to `Backlog` more for at most `MaxWait`, and answers the rest 503 with `Retry-After`. It panics when `Name` is empty, longer than 32 or not letters, digits, `-` and `_`; when `Limit` is below 1; when `Backlog` or `MaxWait` is given with no `Limit`; when `Limit` or `Backlog` is above 1,073,741,824; when `Backlog` or `MaxWait` is negative; and when `NoBacklog` is given with a `Backlog` or a `MaxWait`. Allocations: none for a request that finds a free slot, so a typed POST stays at 2 ([ADR 0003](../adr/0003-the-trade-budget.md)).

### `limit.Concurrency`

```go
type Concurrency struct {
	// unexported fields
}
```

Concurrency bounds how many requests run at once behind it. A request that finds a free slot takes it and runs. When `Limit` are running a request joins the backlog if it has room, behind those already there, and is handed the next slot that frees, in arrival order. A request leaves the backlog with a 503 when it has waited `MaxWait` or when Shutdown starts, and silently, giving its place back, when its context is done (the client disconnected, or a `Timeout` outside the limiter passed). The slot is released when the chain inside the limiter returns, a panic included. A `Stream` or `Events` that a handler returns runs after the chain has returned, so it is not counted. Give a limiter to one app. The rules several actors keep here are held by the TLA+ spec `specs/concurrency-limiter` ([ADR 0096](../adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)).

The 503 is problem+json whose detail names the limiter and the reason, with `Retry-After`; `errors.Is(err, limit.ErrShed)` finds it in an `Outcome`, and `observe.Metrics` counts it as `bites_requests_shed_total`. The first refusal is logged at Warn, and then at most one line a second with the number refused since the last. A request that waited and ran adds `limiter` and `limiter_wait` to its access record. The API document gives the route a `503` that refers to `ServiceUnavailable`.

### `limit.Concurrency.Serve`

```go
func (l *Concurrency) Serve(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error)
```

Serve runs the request when a slot is free, waits for one in the backlog when it has room, and answers 503 otherwise. A `Request` that no app is serving (the zero value, in a test that calls it by hand) is an error that says so. Give the limiter to `app.Use` to bound every request, a 404 included, or with `Use` to a group or a route. Put a `Rate` outside it, since the limit shares capacity first come first served and so one client's burst fills the backlog unless something per client is outside.

### `limit.Concurrency.Describe`

```go
func (l *Concurrency) Describe() bites.MiddlewareInfo
```

Describe is what Registration reads through [`bites.Describer`](./middleware.md#describer): the name `limit.Concurrency`, the 503 it answers, which the API document states as the `ServiceUnavailable` answer with `Retry-After`, and its `Name` for the check that no other `Concurrency` the app is given has it.

### `limit.Concurrency.Stats`

```go
func (l *Concurrency) Stats() ConcurrencyStats
```

Stats returns the limiter's counts now. It takes the limiter's lock briefly and is for a gauge scraped every few seconds, not for every request.

### `limit.ConcurrencyOptions`

```go
type ConcurrencyOptions struct {
	Name      string
	Limit     int
	Backlog   int
	MaxWait   time.Duration
	NoBacklog bool
}
```

ConcurrencyOptions configures `NewConcurrency`. `Name` is required: it names the limiter in the 503, the log line and `Stats`. `Limit`, required and at least 1, is the most requests that run at once. `Backlog` is how many may wait in arrival order when `Limit` are running, `Limit` when zero; a request that finds it full is refused at once. `MaxWait` is how long a request may wait for a slot, one second when zero, and it is what `Retry-After` says rounded up to whole seconds, at least 1. `NoBacklog` refuses at once when `Limit` are running, with no waiting: it is a field of its own because a zero `Backlog` is the default; it is refused with a `Backlog` or a `MaxWait`.

### `limit.ConcurrencyStats`

```go
type ConcurrencyStats struct {
	Running, Waiting                       int
	Queued, Waited                         uint64
	WaitTotal                              time.Duration
	ShedFull, ShedWait, ShedShutdown, Left uint64
}
```

ConcurrencyStats is a limiter's counts at one moment. `Running` and `Waiting` are gauges; the rest only rise. `Queued` counts the requests that entered the backlog, whatever came of them; `Waited` those that ran after waiting, with `WaitTotal` the time they spent there; `ShedFull` the requests refused because `Limit` were running and `Backlog` waiting; `ShedWait` those that waited `MaxWait` without a slot; `ShedShutdown` those refused because Shutdown had started; `Left` those that left the backlog because their context was done, which are not shed.

### `limit.ErrShed`

```go
var ErrShed = errors.New("bites: the request was shed by a concurrency limit")
```

ErrShed is what `errors.Is` finds in the `Err` of an `Outcome` for a request a `Concurrency` refused, so an Observer can tell a shed 503 from a 503 the handler chose.
