# Idempotency keys

**Answer a write that a client sends again, after a timeout or a redelivery, with the answer of the first one, so a payment is made once.**

**Reference:** [Idempotency](../reference/idempotency.md), [`pg/idempotency`](../reference/pgidempotency.md), [`redis/idempotency`](../reference/redisidempotency.md) · **Design:** [Middleware and Providers](../design/middleware-and-providers.md)

A client that times out on a `POST` does not know whether the server did the work. It sends the request again with the same `Idempotency-Key`. The key is a value it made up (a UUID) and keeps for every attempt at that one request.

The middleware of the package `bites/idempotency` claims the key before the handler runs. It keeps the answer of a request that did its work and answers the retry with it.

The examples use one handler.

<!-- compiles: decls -->
```go
type Charge struct {
	Account int `path:"account"`
	Body    struct{ Cents int }
}

type Receipt struct {
	ID    string `json:"id"`
	Cents int    `json:"cents"`
}

func charge(ctx context.Context, in Charge) (bites.Created[Receipt], error) {
	id := "ch_" + strconv.Itoa(in.Account)
	return bites.Created[Receipt]{Body: Receipt{ID: id, Cents: in.Body.Cents}, Location: "/charges/" + id}, nil
}
```

## Protecting a route

Make the middleware with `idempotency.New` and give it to the routes that take payments with `Use`.

<!-- compiles-with: var token bites.Secret -->
<!-- compiles: body -->
```go
pay := idempotency.New(idempotency.Options{Required: true})
app.Use(middleware.RequestID())
payments := app.Require(bites.BearerToken(token))
payments.Post("/accounts/{account}/charges", charge, bites.Use(pay))
```

- `Required` answers a request with no key 400 problem+json located `header.Idempotency-Key`. Without it, a request with no key runs unprotected, which is what an optional key means.
- Give it to the route or its group, never `app.Use`. Registration refuses `app.Use`.
- Registration also refuses it on a route that returns a `File` or a stream, or reads an `Upload`, a multipart form or a `BodyReader`. Their answer or body cannot be kept or compared whole.
- Registration refuses `Required` given to a `GET`, `PUT` or `DELETE` route itself. Those need no key.
- Only `POST` and `PATCH` are claimed. A `PUT` or a `DELETE` is idempotent by definition and passes through.
- Put it inside `RequestID`, `CORS` and the rate limiter, so a replay still carries the request's id and counts against the limit.
- One middleware value is one store. Give the same value to every route that should share it.

The API document lists the 400, 409, 422 and 503 the middleware may answer on every `POST` and `PATCH` route it is on, so a generated client knows them without the route saying so.

## What the client sees

The same request sent again gets the first answer, whole, with `Idempotent-Replayed: true`. Its status, `Location`, `Set-Cookie` and body are the first one's. The handler does not run. The access log of the retry has `idempotency=replayed`.

| The retry | The answer |
|---|---|
| the same method, path, query and body, the first one finished with a 2xx or 3xx | the first answer, `Idempotent-Replayed: true` |
| the first one is still running | 409 problem+json with `Retry-After: 1`; send it again after |
| another method, path, query or body | 422 problem+json: a key stands for one request, so send a new key for a different one |
| the first one answered a 4xx, a 5xx or panicked | it runs again, the key was released |
| the first one's answer was over `MaxAnswer`, or the store failed to keep it | 409 saying the request was handled and its answer cannot be sent again: read the resource it changed |
| the key is empty, too long, has a space, quote or comma, or is sent twice | 400 problem+json located `header.Idempotency-Key` |

A kept 4xx would turn away the corrected request that has the same key, so only a request that did its work is kept. A handler that does part of its work and then answers a 4xx or a 5xx runs again on the retry. Making that safe is the handler's own job.

## A retry is checked again

A retry is answered only to a caller the route still lets in. A token revoked since the first request gets a 401, not the first answer.

| On a retry whose key is held or answered | What happens |
|---|---|
| the middleware inside this one, the Providers and the policies | run, as for any request |
| one of them refuses (a 401, a 403, an inner limit's 429, a 500) | that is the answer |
| the Input, `Validate` and the handler | do not run |
| headers and cookies this run added | are dropped: the kept answer is sent |
| a [session](./security.md#keeping-a-session) that is due for a refresh | is not refreshed |

The 409 and the 422 of the table above are also given only to a caller the route lets in.

- **Checks in the handler** do not run again. Put who may call the route in a policy.
- **A one-time value,** such as an invite, is spent in the handler, never in a Provider or a policy.
- **A middleware inside** runs on every retry and sees a 204 where the handler's answer would be.
- **A middleware that refuses** does it before `next.Call`. A refusal after it does not stop a replay.

## Whose key it is

A key belongs to the credentials that sent it, to one route and to one host, so one client cannot read another's answer by guessing a key. By default that is the request's `Authorization` and `Cookie` headers.

A route that reads a credential anywhere else, such as [`bites.APIKey`](../reference/policies.md#apikey) in `X-API-Key`, needs a `Scope`. `app.Check` refuses its `POST` and `PATCH` without one. A header a Provider reads by hand is not seen, so give that route a `Scope` too.

Among the callers the route lets in, `Scope` alone decides who reads a kept answer. Return a value only its owner can send: the credential itself. It is hashed and never stored.

<!-- compiles-with: var key bites.Secret -->
<!-- compiles: body -->
```go
pay := idempotency.New(idempotency.Options{
	Scope: func(req bites.Request) string { return req.Header("X-API-Key") },
})
partners := app.Require(bites.APIKey("X-API-Key", key))
partners.Post("/accounts/{account}/charges", charge, bites.Use(pay))
```

A header the client may write freely, such as a tenant or a user id, is not enough alone. To keep one client's tenants apart, join it to the credential: `req.Header("Authorization") + "\n" + req.Header("X-Tenant")`.

A middleware runs before the Providers, so it cannot know the user's id. A token renewed between a request and its retry makes the retry a new key, and it runs again.

A webhook has no credentials of its own, signed or not. Give its route `Scope` returning `""`, `Required`, and the provider's event id as the key. A second delivery gets the first answer. Such a key must be unguessable, since it is all a client needs to read the answer.

## How long, and how much

| Option | Holds | Default |
|---|---|---|
| `TTL` | how long an answer is kept | 24 hours |
| `InFlight` | how long a claim holds while the handler runs | a minute |
| `MaxAnswer` | the largest answer kept: Content-Type, headers and body | 64 KiB |

`InFlight` must cover the longest the route can take. Registration refuses a `POST` or `PATCH` route whose [`Timeout`](../reference/middleware.md#timeout) is longer. Without one, the limit is `Limits.HandlerTimeout`, plus `BodyTimeout` when the route has a body: **60 seconds** by default.

A handler that ignores its context can still run past `InFlight`. It loses its claim, and a duplicate may run it again while the first still runs. The first one's failure never frees the duplicate's claim, since each claim is released by its own token. So a third request is a 409 while the duplicate runs.

The in-memory store holds `MaxKeys` keys (**10,000**) and `MaxBytes` bytes (**16 MiB**) and never more, at about 550 B for a 200 B answer. When it is full it drops the oldest answers, never a request that is running. It says so in the log at Warn, naming the bound. A retry of a dropped key runs again. The bounds are shared by all clients, so one can push out another's answers.

A client that sends a new key on every request is also a handler that runs on every request. Put a [rate limiter](./security.md#limiting-requests) in front. A store that holds only running requests answers a new key 503 with `Retry-After`.

## Two instances

The in-memory store is per instance. Behind a balancer, a retry that lands on another instance runs the handler again.

Give `Store` a store all instances share:

- [`pg/idempotency`](../reference/pgidempotency.md) keeps the keys in the Postgres you have.
- [`redis/idempotency`](../reference/redisidempotency.md) keeps them in Redis or Valkey.

Each claims a key in one atomic step across instances, so the handler runs once for the application. A retry on the other instance gets the 409 or the replay.

<!-- compiles-with: var url bites.Secret -->
<!-- compiles: body -->
```go
import pgidempotency "github.com/nevindra/bites/modules/pg/idempotency"

pool := pg.Open(url, pg.Options{})
store := pgidempotency.New(pool)
app.Manage(pool, store) // the pool makes the table at start; the Store checks it and deletes ended rows
pay := idempotency.New(idempotency.Options{Required: true, Store: store})
app.Public().Post("/accounts/{account}/charges", charge, bites.Use(pay))
```

<!-- compiles: body -->
```go
import redisidempotency "github.com/nevindra/bites/modules/redis/idempotency"

client := redis.NewClient(&redis.Options{Addr: "localhost:6379", ContextTimeoutEnabled: true})
store := redisidempotency.New(client)
app.Manage(store) // Check pings the server, and warns when it may evict a key
pay := idempotency.New(idempotency.Options{Required: true, Store: store})
```

`MaxKeys` and `MaxBytes` bound the in-memory store only and are refused beside a `Store`. A shared store drops nothing to make room and has no bound on keys of its own. A client that sends a new key on every request writes a row or a key each, so put a [rate limiter](./security.md#limiting-requests) in front.

- **Postgres:** the table is logged, so a crash or a failover keeps every claim.
- **Redis:** it must not evict a claim. Give it `maxmemory-policy noeviction`. With a `maxmemory`, a full server then answers every request with a key 503 and `Retry-After`. A Redis without persistence loses its claims when it restarts.
- **Deadlines:** set `ContextTimeoutEnabled: true` on the Redis client. Without it, a deadline does not end a call, and `Check` logs that at Warn.

A store of your own is three methods. `Claim` a key atomically with a token, `Complete` it with the answer, and `Release` the claim that holds the token. Each reads the time from `bites.Now(ctx)`. [`bitetest.TestIdempotencyStore`](../reference/bitetest.md#bitetesttestidempotencystore) holds it to its promises. See [testing a store you wrote](./testing.md#testing-a-store-you-wrote).

## Testing a handler behind it

Send the same request twice with the same key and read `Idempotent-Replayed` on the second. Use a clock the test moves to pass the `TTL`.

<!-- compiles: decls -->
```go
func TestAChargeSentAgainIsAnsweredOnce(t *testing.T) {
	clk := bitetest.NewClock()
	app := bites.New(bites.Options{Clock: clk})
	app.Public() // a test of the key, not of who may call
	app.Public().Post("/accounts/{account}/charges", charge, bites.Use(idempotency.New(idempotency.Options{})))
	c := bitetest.New(t, app).WithHeader("Idempotency-Key", "order-42")
	send := func() *bitetest.Response {
		return c.Do(bitetest.Request{
			Method: "POST", Target: "/accounts/7/charges", Body: []byte(`{"cents":500}`),
			Header: map[string][]string{"Content-Type": {"application/json"}},
		})
	}
	first, again := send(), send()
	if first.Get("idempotent-replayed") != "" || again.Get("idempotent-replayed") != "true" {
		t.Fatalf("the retry was not answered with the first answer: %v", again.Header)
	}
	clk.Advance(25 * time.Hour) // after the TTL the key is a new request
	if send().Get("idempotent-replayed") != "" {
		t.Fatal("an answer past its TTL was sent again")
	}
}
```
