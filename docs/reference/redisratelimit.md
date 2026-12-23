# redis/ratelimit

**The module that keeps the buckets of every `limit.Rate` of an application in Redis or Valkey as a `limit.Store`, so a limit holds across every instance of an application with one Lua script and one round trip for each limited request, the key stored only as its SHA-256 and idle buckets deleted by Redis.**

**Guide:** [Security](../guide/security.md) · **Design:** [Security](../design/security.md)

`github.com/nevindra/bites/modules/redis/ratelimit` is a package of the `modules/redis` module ([ADR 0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md)), so the core carries none of it. It depends on `github.com/redis/go-redis/v9` at v9.23.0 and works with Redis 4.0 or later and with Valkey. Its names are not checked by the documentation tests, which read the root, `bitetest`, `limit`, `stdhttp` and `migrate`; its own tests are run with `cd modules/redis/ratelimit && go test ./...`, and the tests that need a server run when `BITES_REDIS_URL` names one (`redis://127.0.0.1:56379/0`) and are skipped, with a message naming it, otherwise; `BITES_REDIS_CLUSTER_ADDR` names a Redis Cluster node for the test that runs the suite against a cluster. The decision is [ADR 0093](../adr/0093-redis-and-valkey-stores-are-two-modules-and-every-change-is-one-lua-script.md); the interface it implements is [`limit.Store`](./limit.md#limitstore) ([ADR 0055](../adr/0055-rate-limiting-is-a-token-bucket-per-key-with-a-bounded-store.md)), and it passes [`bitetest.TestRateLimitStore`](./bitetest.md#bitetesttestratelimitstore).

```go
client := redis.NewClient(&redis.Options{Addr: "localhost:6379", ContextTimeoutEnabled: true}) // Valkey too
store := ratelimit.New(client)
app.Manage(store) // an unreachable Redis stops the start, naming the Store
perEmail := limit.NewRate(limit.RateOptions{Name: "login", Limit: 5, Period: time.Minute, Store: store, OnStoreError: limit.FailClosed})
```

There is no table to create and nothing to sweep: a bucket is one key, and Redis deletes it when its TTL ends. A Store is a [Component](./app.md#appmanage) with one facet, [`Check`](#redisratelimitstorecheck), and it is given to `app.Manage`: a Redis that does not answer is then a refusal of the start instead of a 500 on the first limited request. `Check` refuses an app with a `Rate` on a route whose Store `Manage` was not given; a `Rate` used only by `Allow` logs it at Warn once.

What to know before using it:

- **One round trip for each limited request** (two the first time after Redis restarted or flushed its scripts). Measured against Redis 7 over loopback, about 21 to 31 µs a `Take` for a new key; a network adds its round trip.
- **Set `ContextTimeoutEnabled` on the client.** Without it go-redis leaves a context's deadline out of its reads and writes, and a server that stops answering holds a request for the client's `ReadTimeout`. `Check` logs that at Warn.
- **The time is the application's clock**, `bites.Now(ctx)` of the request a `Take` serves, not Redis's. Instances whose clocks differ by `s` differ in their limits by at most `s` of bucket (`s/interval` requests): keep them within a second with NTP.
- **Time is kept in microseconds**, because a Lua number holds an integer exactly up to 2^53. An interval under 1µs, a bucket longer than about 71 years and a `now` after 2112 are errors that say so; an interval that is not a whole number of microseconds is rounded up to one, so a limit is never looser than the one written.
- **A key lives until its bucket is full again plus one minute.** A bucket that has been full for a minute is what a new key gets, so Redis deleting it loses nothing.
- **Redis must not evict the buckets.** A server with `maxmemory-policy allkeys-lru` (or any eviction under memory pressure) deletes buckets early and resets limits; a restart without persistence, or a failover to a replica that was behind, resets them once. A limit whose loss is not acceptable (a quota that is billed) is not a rate limit.
- **The key is stored as a hash** of the limiter's `Name` (`Take.Limiter`) and the key, so a dump of the keyspace shows no email or address. A key from a small space (an email) can still be tried against a list.
- **One Store serves every limiter.** Each `limit.Rate` gives its `Name` in `Take.Limiter`, hashed in front of the key, so an email limited for sign-in and for invitations is two buckets; two limiters the app is given with one `Name` are refused at Registration ([`limit`](./limit.md)). The hash is the one the Store wrote when the `Name` was an option of the Store, so the buckets from then are kept.
- **A cluster spreads the buckets**, one key each. A client that reads from replicas is no problem for this store: it writes every take.

### `redis/ratelimit.New`

```go
func New(client redis.UniversalClient) *Store
```

New returns a Store on `client`, the application's: any `redis.UniversalClient`, a `*redis.Client` for one server (Redis or Valkey), a Sentinel client from `redis.NewFailoverClient`, a `*redis.ClusterClient` or a `*redis.Ring`; a bucket is one key, so a cluster spreads buckets over its shards. It uses the default prefix and connects nothing. The Store never closes the client. [`NewWith`](#redisratelimitnewwith) takes the settings. It panics, `redis/ratelimit.New: <reason>` (`redis/ratelimit.NewWith: <reason>` from `NewWith`) and `registered at file.go:N` on the next line, for each row of this table:

| Mistake | Message begins |
|---|---|
| `client` is nil | `client is nil: give the application's client, such as redis.NewClient(&redis.Options{Addr: "localhost:6379", ContextTimeoutEnabled: true})` |

Not refused here: two limiters of one `Name` the app is given are refused at Registration by the core, and a limiter used only through `Allow` cannot be seen ([`limit`](./limit.md)); nor can a Redis that evicts keys, before a request.

### `redis/ratelimit.NewWith`

```go
func NewWith(client redis.UniversalClient, o Options) *Store
```

NewWith is `New` with the settings of `o`; the row above is its refusal.

### `redis/ratelimit.Options`

```go
type Options struct {
	Prefix string
}
```

`Prefix` is what every key starts with, before a colon, `bites:ratelimit` when empty; applications that share a Redis and want separate buckets use different prefixes. The client is not an option: it is the first argument of `New` and `NewWith`.

### `redis/ratelimit.Store.ComponentName`

```go
func (s *Store) ComponentName() string
```

ComponentName is what the log and the errors of a failed start call the Store by: `redisratelimit/<prefix>`, `redisratelimit/bites:ratelimit` by default.

### `redis/ratelimit.Store.Check`

```go
func (s *Store) Check(ctx context.Context) error
```

Check pings Redis and logs at Warn when the client has `ContextTimeoutEnabled` off, which does not stop the start. It is the Store's check at start, run by `app.Manage` before the app serves its first request: an unreachable server, or credentials it refuses, stops the start with `redis/ratelimit: Redis does not answer PING: <error>: check the address and the credentials of the client given to redis/ratelimit.New`, naming the Store.

### `redis/ratelimit.DefaultPrefix`

```go
const DefaultPrefix = "bites:ratelimit"
```

DefaultPrefix is the key prefix used when `Options.Prefix` is empty. A bucket's key is the prefix, a colon and the base64url of a SHA-256.

### `redis/ratelimit.Store`

```go
type Store struct { /* unexported */ }
```

Store implements `limit.Store` over Redis or Valkey. Make one with `New`; the zero value is not usable. It is safe for concurrent use, any number of limiters may share it, and any number of instances may share a Redis. A Redis error is returned wrapped, `redis/ratelimit: <operation>: <error>`, with `errors.Is` and `errors.As` working through it. The limiter's [`OnStoreError`](./limit.md#limitfailmode) decides what a store error does: `limit.FailClosed` answers the request with a 500, `limit.FailOpen` lets it through and logs a Warn.

### `redis/ratelimit.Store.Reset`

```go
func (s *Store) Reset(ctx context.Context, limiter, key string) error
```

Reset deletes the key of the bucket of `key` for `limiter`, so the key's next `Take` finds a full bucket, as [`limit.Store`](./limit.md#limitstore) defines. A key with no bucket is not an error. You do not call it: [`limit.Rate.Reset`](./limit.md#limitratereset) does.

### `redis/ratelimit.Store.Take`

```go
func (s *Store) Take(ctx context.Context, t limit.Take) (limit.Decision, error)
```

Take spends `t.Cost` requests (one when zero) of the bucket of `t.Key` for the limiter `t.Limiter` at `bites.Now(ctx)`, for a bucket of `t.Burst` requests that earns one back every `t.Interval`, and says what is left, as [`limit.Store`](./limit.md#limitstore) defines. The script is sent **once**, whatever the client's `MaxRetries` says: when the reply is lost, `Take` is an error (answered as the Rate's `OnStoreError` says) and the request may or may not have been spent. It is one Lua script, atomic for a limiter and a key across every instance that shares the Redis, so two callers never both get the last request. A refused request writes nothing, so a client that keeps trying does not push its own `RetryAfter` away. A `Burst` under one, an `Interval` that is not positive or is under one microsecond, a `Cost` that is negative or above `Burst`, a bucket whose length does not fit in 2^53 microseconds, a time outside the years 1970 to 2112, and a failure of Redis are each an error that says what to change. You do not call it: the `limit.Rate` does.
