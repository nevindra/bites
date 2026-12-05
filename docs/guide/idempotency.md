# Idempotency keys

**Answer a write that a client sends again, after a timeout or a redelivery, with the answer of the first one, so a payment is made once.**

**Reference:** [Idempotency](../reference/idempotency.md), [`pgidempotency`](../reference/pgidempotency.md), [`redisidempotency`](../reference/redisidempotency.md) · **Design:** [Middleware and Providers](../design/middleware-and-providers.md)

A client that times out on a `POST` does not know whether the server did the work. It sends the request again with the same `Idempotency-Key`, a value it made up (a UUID) and keeps for every attempt at that one request. The middleware of the package `bites/idempotency` claims the key before the handler runs, keeps the answer of a request that did its work, and answers the retry with it ([ADR 0090](../adr/0090-a-write-sent-again-with-the-same-idempotency-key-is-answered-with-the-first-answer.md)).

The examples use one handler.

<!-- compiles: decls -->
```go
type Charge struct {
	Account int `path:"account"`
	Body struct{ Cents int }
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

**Make the middleware with `idempotency.New` and give it to the routes that take payments with `Use`.** A route that must never run without a key sets `Required`, which answers a request with no key 400 problem+json located `header.Idempotency-Key`. Without it, a request with no key runs unprotected, which is what an optional key means.

<!-- compiles: body -->
```go
pay := idempotency.New(idempotency.Options{Required: true})
app.Use(bites.RequestID())
app.Public().Post("/accounts/{account}/charges", charge, bites.Use(pay))
```

Give it to the route or its group, never `app.Use`: Registration refuses that, and refuses it on a route that returns a `File` or a stream or reads an `Upload`, a multipart form or a `BodyReader`, whose answer or body cannot be kept or compared whole. Only `POST` and `PATCH` are claimed; a `PUT` or a `DELETE` is idempotent by definition and passes through. Put it inside `RequestID`, `CORS` and the rate limiter, so a replay still carries the request's id and counts against the limit. One middleware value is one store: give the same value to every route that should share it.

The API document lists the 400, 409, 422 and 503 the middleware may answer on every `POST` and `PATCH` route it is on, so a generated client knows them without the route saying so.

## What the client sees

**The same request sent again gets the first answer, whole, with `Idempotent-Replayed: true`.** Its status, `Location`, `Set-Cookie` and body are the first one's, and the handler does not run. The access log of the retry has `idempotency=replayed`.

| The retry | The answer |
|---|---|
| the same method, path, query and body, the first one finished with a 2xx or 3xx | the first answer, `Idempotent-Replayed: true` |
| the first one is still running | 409 problem+json with `Retry-After: 1`; send it again after |
| another method, path, query or body | 422 problem+json: a key stands for one request, so send a new key for a different one |
| the first one answered a 4xx, a 5xx or panicked | it runs again, the key was released |
| the first one's answer was over `MaxAnswer` | 409 saying the request was handled and its answer was too large to keep: read the resource it changed |
| the key is empty, too long, has a space, quote or comma, or is sent twice | 400 problem+json located `header.Idempotency-Key` |

A kept 4xx would turn away the corrected request that has the same key, so only a request that did its work is kept. A handler that does part of its work and then answers a 4xx or a 5xx runs again on the retry, and making that safe is the handler's own job.

## Whose key it is

**A key belongs to the credentials that sent it and to one route**, so one client cannot read another's answer by guessing a key. By default that is the request's `Authorization` and `Cookie` headers. A middleware runs before the Providers, so it cannot know the user's id; if your tokens are renewed between a request and its retry, the retry is a new key and runs again, so give `Scope` a value that stays the same for a client:

<!-- compiles: body -->
```go
pay := idempotency.New(idempotency.Options{
	Scope: func(req bites.Request) string { return req.Header("X-Tenant") },
})
app.Public().Post("/accounts/{account}/charges", charge, bites.Use(pay))
```

A webhook has no credentials of its own, signed or not. Give its route `Scope` returning `""`, `Required`, and the provider's event id as the key, and a second delivery gets the first answer. Such a key must be unguessable, since it is all a client needs to read the answer.

## How long, and how much

`TTL` is how long an answer is kept (24 hours), `InFlight` how long a claim holds while the handler runs (a minute), and `MaxAnswer` the largest body kept (64 KiB). Set `InFlight` above the longest the route can take, and put a `Timeout` on the route: a handler that runs past it loses its claim and a duplicate may run it again while the first still runs. The first one's failure never frees the duplicate's claim (each claim is released by its own token), so a third request is a 409 while the duplicate runs.

The in-memory store holds `MaxKeys` keys (10,000) and `MaxBytes` bytes (16 MiB) and never more, at about 575 B for a 200 B answer. When it is full it drops the oldest answers, never a request that is running, and says so in the log at Warn; a retry of a dropped key runs again. A client that sends a new key on every request is also a handler that runs on every request, so put a [rate limiter](./security.md#limiting-requests) in front. A store that holds only running requests answers a new key 503 with `Retry-After`.

## Two instances

**The in-memory store is per instance.** Behind a balancer, a retry that lands on another instance runs the handler again. Give `Store` a store all instances share: [`pgidempotency`](../reference/pgidempotency.md) keeps the keys in the Postgres you have, [`redisidempotency`](../reference/redisidempotency.md) in Redis or Valkey ([ADR 0118](../adr/0118-an-idempotency-store-shared-by-instances-is-a-module-for-postgres-and-one-for-redis-held-to-the-idempotency-spec.md)). Each claims a key in one atomic step across instances, so the handler runs once for the application, and a retry on the other instance gets the 409 or the replay.

```go
pool := pg.Open(url, pg.Options{})
store := pgidempotency.New(pool)
app.Manage(pool, store) // the pool makes the table at start; the Store checks it and deletes ended rows
pay := idempotency.New(idempotency.Options{Required: true, Store: store})
app.Public().Post("/accounts/{account}/charges", charge, bites.Use(pay))
```

```go
client := redis.NewClient(&redis.Options{Addr: "localhost:6379"})
store := redisidempotency.New(client)
app.Manage(store) // Check pings the server, and warns when it may evict a key
pay := idempotency.New(idempotency.Options{Required: true, Store: store})
```

`MaxKeys` and `MaxBytes` bound the in-memory store only and are refused beside a `Store`. A shared store drops nothing to make room and has no bound on keys of its own, so a client that sends a new key on every request writes a row or a key each: put a [rate limiter](./security.md#limiting-requests) in front. The Postgres table is logged, so a crash or a failover keeps every claim. A Redis must not evict a claim: give it `maxmemory-policy noeviction` (with a `maxmemory`, a full server then answers every request with a key 503 and `Retry-After`), and know that a Redis without persistence loses its claims when it restarts.

A store of your own is three methods that `Claim` a key atomically with a token, `Complete` it with the answer and `Release` the claim that holds the token, each reading the time from `bites.Now(ctx)`, held to its promises by [`bitetest.TestIdempotencyStore`](../reference/bitetest.md#bitetesttestidempotencystore) ([testing a store you wrote](./testing.md#testing-a-store-you-wrote)).

## Testing a handler behind it

Send the same request twice with the same key and read `Idempotent-Replayed` on the second, on a clock the test moves to pass the `TTL`.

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
