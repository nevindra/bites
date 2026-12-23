# Idempotency

**The package `bites/idempotency`: `idempotency.New`, the middleware that answers a write sent again with the same `Idempotency-Key` with the first answer, and the `idempotency.Store` that keeps the claims and the answers.**

**Guide:** [idempotency](../guide/idempotency.md) · **Design:** [middleware and Providers](../design/middleware-and-providers.md)

A `POST` or `PATCH` that carries the key is claimed in a store before its handler runs, the handler runs once, and the answer is kept when the request did its work (a 2xx or a 3xx). The same request sent again gets that answer and `Idempotent-Replayed: true` and the handler does not run. A key sent again with another method, path, query or body is a 422, one sent while the first request still runs is a 409 with `Retry-After: 1`. A 4xx, a 5xx, a panic and a stream are never kept, and the claim is released, by the token it was taken with, so the retry runs ([ADR 0090](../adr/0090-a-write-sent-again-with-the-same-idempotency-key-is-answered-with-the-first-answer.md)).

`New` refuses a configuration that cannot work with a `RegistrationError` naming `idempotency.New`, the field and the line ([ADR 0032](../adr/0032-four-first-party-middleware.md)). Registration refuses the middleware given to `App.Use`, and on a route that returns a `File`, a `Stream` or `Events` or whose body is an `Upload`, a multipart form or a `BodyReader`. It also refuses it on a `POST` or `PATCH` route that may run longer than `InFlight` (its [`Timeout`](./middleware.md#timeout), or without one `Limits.HandlerTimeout`, plus the route's `BodyTimeout` when it has a body), and refuses `Required` given in the own options of a route with any other method, which needs no key.

The API document lists, on every `POST` and `PATCH` route the middleware is on, the statuses it may answer instead of the route: 400, 409, 422 and 503, each a problem+json, unless the route states that status already ([ADR 0069](../adr/0069-the-api-document-states-what-a-routes-providers-and-middleware-ask-and-answer-and-a-route-can-be-left-out.md)). A `GET`, `PUT` or `DELETE` route behind it lists none of them, since it passes those through.

Allocations: a route without the middleware is unchanged, and a request with no key through it is 2, the same as without; a request that carries a key is 7, for the first request of a key and for a replay alike (the same when a policy and a Provider run for the replay). The claim's token costs about 12 ns and no allocation ([ADR 0003](../adr/0003-the-trade-budget.md)).

### `idempotency.New`

```go
func New(o Options) bites.Middleware
```

New returns the middleware. Give it to a route, a group or `UseEach` with `bites.Use`; `App.Use` refuses it, because the answer is kept for a route and the body is read with the route's `MaxBody` and `BodyTimeout`. One middleware value is one store, shared by every route it is given to; a key belongs to the route and the [`Host`](./middleware.md#request) it was sent to, so the same key on two routes or two hosts is two keys. Any method but `POST` and `PATCH` passes through untouched. A `POST` or `PATCH` with no key passes through unprotected unless `Required` is set, which answers a 400 problem+json whose error is located `header.Idempotency-Key`. Put it inside `RequestID`, `CORS` and the rate limiter, so a replay still carries the request's id and counts against the limit. A request whose key is held or answered already (a replay, a 409 or a 422) is answered **only to a caller the route still lets in**: first the rest of the chain runs, with the middleware inside this one, the route's Providers and its policies as for any request, and the Input neither decoded nor validated and the handler not called. What they refuse (a 401, a 403, an inner limit's 429) is the answer. What they let through is dropped whole, headers and cookies included, and the kept answer is sent; no session is saved or refreshed. So a check made inside the handler does not run again, a Provider or policy must not spend a one-time value, a middleware inside this one runs on every duplicate and sees a 204 in the handler's place, and a refusal made after `next.Call` does not stop a replay. It reads the whole request body to fingerprint it, before the Providers run, so the route's `MaxBody` bounds what a client without credentials can make it read.

It panics when `Header` is not an HTTP token, `MaxKeyLength` is negative or over 1024, `TTL` or `InFlight` is under a second, `InFlight` is over `TTL`, `MaxAnswer`, `MaxKeys` or `MaxBytes` is negative, `MaxBytes` is under twice `MaxAnswer` or under `MaxAnswer` and the 304 bytes a key costs beside it, or `MaxKeys` or `MaxBytes` is given with a `Store`.

A `Store` with a lifetime (`pg/idempotency`, `redis/idempotency`) is given to [`app.Manage`](./app.md#appmanage) too, or `Check` refuses the app: `app: idempotency.New: Store: pgidempotency/bites_idempotency was never given to app.Manage: its table is not created ...`.

### `idempotency.Options`

```go
type Options struct {
	Header       string
	Required     bool
	MaxKeyLength int
	Scope        func(bites.Request) string
	TTL          time.Duration
	InFlight     time.Duration
	MaxAnswer    int
	Store        Store
	MaxKeys      int
	MaxBytes     int
}
```

Options configures `New`; the zero value is usable.

- `Header` is the request header that carries the key, `Idempotency-Key` when empty. A key is 1 to `MaxKeyLength` bytes of printable ASCII with no space, quote or comma; one pair of double quotes around it is removed, so `"k"` and `k` are one key. An empty, long or malformed key, and a key sent on two header lines, is a 400 problem+json located `header.Idempotency-Key`.
- `Required` refuses a `POST` or `PATCH` with no key with a 400. False, such a request goes on unprotected.
- `MaxKeyLength` is 255 when zero, at most 1024.
- `Scope` says who a key belongs to. Nil, it is every `Authorization` and `Cookie` header line of the request, so two clients with different credentials never share a key, and a renewed token is a new scope (the request runs again; another client's answer is never shown). What it returns replaces both, so return a value only its owner can send, such as the credential itself: among the callers the route lets in, this is what keeps one from another's answer. "" gives every request one scope, for a route whose callers are not authenticated and whose keys are unguessable.
- A `POST` or `PATCH` route that declares a credential outside those two headers ([`bites.APIKey`](./policies.md#apikey) in another header or a query parameter) **needs a `Scope`**, or `app.Check` refuses it, naming the header. A credential that a Provider reads by hand is not declared, so give such a route a `Scope` too.
- `TTL` is how long an answer is kept, 24 hours when zero, at least a second.
- `InFlight` is how long a claim holds while the handler runs, a minute when zero, from a second to `TTL`. Registration refuses a route whose deadline is longer. A handler that ignores its context can still run past it: it loses its claim and a duplicate may run it again beside it; its failure never frees the claim of that duplicate.
- `MaxAnswer` is the largest answer kept, its Content-Type, header names and values and body together, 64 KiB when zero. Over it the request is kept only as handled: a duplicate is a 409 saying so, the work is not run twice, and a line at Warn names the route and the size.
- `Store` keeps the claims and the answers across instances; nil is the in-memory store of this process, which is per instance.
- `MaxKeys` (10,000 when zero) and `MaxBytes` (16 MiB when zero, at least twice `MaxAnswer`; keys, fingerprints, headers, bodies and about 208 bytes a key counted) bound the in-memory store exactly, however the keys fall, and are refused together with `Store`. A full store drops answers oldest first and never a claim, and says so at Warn at most every ten seconds, naming the bound and what it holds; one that holds only running requests answers a new key 503 with `Retry-After`. The bounds are shared by every scope, so one client's answers can push out another's: use a shared store, or a middleware each, for clients that must not do that.

### `idempotency.Store`

```go
type Store interface {
	Claim(ctx context.Context, c Claim) (Entry, error)
	Complete(ctx context.Context, c Completion) error
	Release(ctx context.Context, key string, token Token) error
}
```

Store keeps what the middleware remembers, so instances share it (Redis, Postgres). `Claim` records that a request is about to run for `c.Key` if none has: it returns `Claimed` when the key was free, and then holds the claim with `c.Fingerprint` and `c.Token` until `bites.Now(ctx)+c.InFlight`; `Running` with the claim's own fingerprint while another claim is live; and `Done` with the first request's fingerprint and its answer until the `TTL` of `Complete` passes. It is atomic for a key. `Complete` keeps the answer until `bites.Now(ctx)+c.TTL`, replacing whatever the key holds, whether or not the caller still holds the claim, because the work was done. After an error of `Claim` other than `ErrStoreFull` the middleware calls `Release` with its token, since the store may have taken the claim. A `Complete` that fails is tried once more, then once with only `TooLarge`; if neither is kept the claim is left, so a retry is a 409 until `InFlight` passes. `Release` removes the claim of `key` only when it holds `token`, and nothing else: a claim another request took after the caller's passed its `InFlight` is kept, so that request is never run beside. Every method reads the time from `bites.Now(ctx)`, the app's clock, and is safe for concurrent use. A store that cannot take a new key returns an error matching `ErrStoreFull`; any other error is a 500 and the handler does not run. [`bitetest.TestIdempotencyStore`](./bitetest.md#bitetesttestidempotencystore) holds a store to these promises.

### `idempotency.Claim`

```go
type Claim struct {
	Key         string
	Fingerprint string
	Token       Token
	InFlight    time.Duration
}
```

Claim is what `Store.Claim` is asked to record: the key in the store (a hash of the route, the host, the scope and the client's key, 32 hexadecimal characters, never the key or a credential), the request's fingerprint (a hash of its method, path, query and body, 64 hexadecimal characters), the claim's token, and how long the claim holds (`Options.InFlight`).

### `idempotency.Completion`

```go
type Completion struct {
	Key         string
	Fingerprint string
	Answer      Answer
	TTL         time.Duration
}
```

Completion is what `Store.Complete` is asked to keep: the key and the fingerprint as in `Claim`, the answer, and how long it is kept (`Options.TTL`). It carries no token, because an answer is kept whoever holds the claim.

### `idempotency.Token`

```go
type Token [16]byte
```

Token is 16 random bytes the middleware makes for each claim, so a request releases only the claim it took. A store keeps it beside the claim and compares it in `Release`; it is never a secret, since no client sees it. The zero Token is never made.

### `idempotency.Token.String`

```go
func (t Token) String() string
```

String is the Token in hexadecimal, 32 characters, for a store that keeps it as text.

### `idempotency.State`

```go
type State uint8
```

State is what a store found for a key: `Claimed`, `Running` or `Done`. The zero value is none of them, and a store that returns it is logged and answered 500.

### `idempotency.State.String`

```go
func (s State) String() string
```

String is the State's Go name: `"Claimed"`, `"Running"` or `"Done"`, and `"State(n)"` for any other value.

### `idempotency.Claimed`

```go
const Claimed State = iota + 1
```

Claimed means the key was free and now belongs to the caller, who runs the request.

### `idempotency.Running`

```go
const Running
```

Running means another request holds the key and has not finished. The duplicate is answered 409 with `Retry-After: 1`, or 422 when it is not the same request.

### `idempotency.Done`

```go
const Done
```

Done means a request finished and its answer is kept. The same request is answered with it; another is a 422.

### `idempotency.Entry`

```go
type Entry struct {
	State       State
	Fingerprint string
	Answer      Answer
}
```

Entry is what `Store.Claim` found for a key. `Fingerprint` is that of the request that holds or held the key, empty when `State` is `Claimed`; `Answer` is set when `State` is `Done`, and neither the middleware nor a store changes the slices it holds afterwards.

### `idempotency.Answer`

```go
type Answer struct {
	Status      int
	ContentType string
	Headers     []Header
	Body        []byte
	TooLarge    bool
}
```

Answer is an answer kept to be sent again: its status (200 to 399), Content-Type, the other headers in the order they were written (a `Location`, a `Set-Cookie`; not the `Date`, `Content-Length` and `Connection` the engine adds), and the body as the handler produced it, before compression. `TooLarge` is true when the request did its work but its answer was not kept, being over `MaxAnswer` or refused by the store: the other fields are then empty. It is plain data, so a module stores it as JSON.

### `idempotency.Header`

```go
type Header struct{ Name, Value string }
```

Header is one header line of a kept answer.

### `idempotency.ErrStoreFull`

```go
var ErrStoreFull error
```

ErrStoreFull is what a store's `Claim` returns, wrapped or not, when it cannot take a new key because every key it holds belongs to a request still running. The middleware answers 503 with `Retry-After: 1` and never runs the handler; the in-memory store returns it.
