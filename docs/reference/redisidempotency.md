# redis/idempotency

**The module that keeps the claims and answers of `bites/idempotency` in Redis or Valkey as an `idempotency.Store`, so instances behind one balancer share them: one hash a key, and `Claim`, `Complete` and `Release` each one Lua script, atomic across every instance.**

**Guide:** [Idempotency keys](../guide/idempotency.md#two-instances) · **Design:** [Middleware and Providers](../design/middleware-and-providers.md)

`github.com/nevindra/bites/modules/redis/idempotency` is a package of the `modules/redis` module ([ADR 0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md)) that depends on `github.com/redis/go-redis/v9` and works with Valkey as it does with Redis, version 7.0 or later (Valkey 7.2 or later), since its scripts declare flags; its tests pass against Redis 7.4 and Valkey 8.1. Its tests run when `BITES_REDIS_URL` names a server (`redis://127.0.0.1:56379`) and are skipped, with a message naming it, otherwise. The decision is [ADR 0118](../adr/0118-an-idempotency-store-shared-by-instances-is-a-module-for-postgres-and-one-for-redis-held-to-the-idempotency-spec.md), on the pattern of [ADR 0093](../adr/0093-redis-and-valkey-stores-are-two-modules-and-every-change-is-one-lua-script.md). It passes [`bitetest.TestIdempotencyStore`](./bitetest.md#bitetesttestidempotencystore) and is held to `specs/idempotency` by its conformance and mutations.

<!-- compiles-with: func createPayment(context.Context, struct{}) (bites.NoContent, error) { return bites.NoContent{}, nil } -->
<!-- compiles: body -->
```go
import redisidempotency "github.com/nevindra/bites/modules/redis/idempotency"

client := redis.NewClient(&redis.Options{Addr: "localhost:6379", ContextTimeoutEnabled: true})
store := redisidempotency.New(client)
app.Manage(store) // Check pings the server and reads its eviction policy before the app serves
pay := idempotency.New(idempotency.Options{Required: true, Store: store})
app.Public().Post("/payments", createPayment, bites.Use(pay))
```

What to know before using it:

- **A key is one hash**, `<prefix>:` and the base64url of the SHA-256 of the store's key, with the fields `s` (`c` for a claim, `d` for an answer), `e` (the end in microseconds on the app's clock), `f` (the fingerprint), `t` (the claim's 16-byte token) and `a` (the answer: a version byte, flags, the status, the Content-Type, the headers in order and the body, each length-prefixed). A cluster spreads the keys over its shards.
- **Each call is one script and one round trip** (two the first time after the server forgot its scripts). `Claim` reads the key and claims it only when its entry has ended; `Complete` replaces whatever the key holds; `Release` deletes the key only when it is a claim holding the caller's token.
- **The end is the application's clock**, never the server's; the key's TTL in Redis is the entry's time and a minute, and only frees the space.
- **go-redis sends a script again when its reply is lost** (its `MaxRetries`). Each of the three answers the second run as the first: a claim holding the same token is `Claimed` again, so the request runs and is not told that it is running.
- **Set `ContextTimeoutEnabled` on the client.** Without it go-redis leaves a context's deadline out of its reads and writes, and a server that stops answering holds a request for the client's `ReadTimeout`. `Check` logs that at Warn.
- **Redis must not evict a claim.** Every key here has a TTL, so a server with a `maxmemory` and any policy but `noeviction` may drop a claim under memory pressure, and a retry then runs beside the request it repeats. `Check` logs at Warn when it reads such a policy. With `noeviction`, a server over its `maxmemory` refuses the claim script, which is `idempotency.ErrStoreFull` and a 503 with `Retry-After` for every request with a key (a duplicate of a held key too), while `Complete` and `Release` are let run (`allow-oom`), so the answer of work that was done is kept.
- **A Redis without persistence, or a failover to a replica that had not received a claim, loses it**, with the same consequence; the Postgres store does not ([`pg/idempotency`](./pgidempotency.md)).
- **The server has no limit on keys of its own.** It holds the keys written within one `TTL` (24 hours by default) and a minute; a client that sends a new key on every request writes a key each, so put a [rate limiter](../guide/security.md#limiting-requests) in front, and give the server a `maxmemory` with `noeviction`.

### `redis/idempotency.New`

```go
func New(client redis.UniversalClient) *Store
```

New returns a Store on `client` with the default prefix and logger; it connects nothing and creates nothing. `client` is the application's: any `redis.UniversalClient`, a `*redis.Client` for one server (Redis or Valkey), a Sentinel client from `redis.NewFailoverClient`, a `*redis.ClusterClient` or a `*redis.Ring`. The Store never closes it. It panics, `redis/idempotency.New: client is nil: give the application's client, such as redis.NewClient(&redis.Options{Addr: "localhost:6379", ContextTimeoutEnabled: true})` and `registered at file.go:N` on the next line, when `client` is nil or a nil pointer.

### `redis/idempotency.NewWith`

```go
func NewWith(client redis.UniversalClient, o Options) *Store
```

NewWith is `New` with the settings of `o`. It panics as `New` does, naming `redis/idempotency.NewWith`, when `client` is nil.

### `redis/idempotency.Options`

```go
type Options struct {
	Prefix string
	Log    *slog.Logger
}
```

`Prefix` is what every key of the Store starts with, before a colon, `bites:idempotency` when empty; applications that share a Redis and must not share keys use different prefixes. `Log` receives what `Check` finds about the server's eviction policy; nil means `slog.Default()`.

### `redis/idempotency.DefaultPrefix`

```go
const DefaultPrefix = "bites:idempotency"
```

DefaultPrefix is the key prefix used when `Options.Prefix` is empty.

### `redis/idempotency.Store`

```go
type Store struct { /* unexported */ }
```

Store implements [`idempotency.Store`](./idempotency.md#idempotencystore) over Redis or Valkey. Make one with `New`; the zero value is not usable. It is safe for concurrent use, and any number of instances may share a server. It is a Component with one facet, `Check`; it has no table to make and nothing to sweep, since Redis ends a key by itself. An error of the server is returned wrapped, `redis/idempotency: <operation>: <error>`.

### `redis/idempotency.Store.Claim`

```go
func (s *Store) Claim(ctx context.Context, c idempotency.Claim) (idempotency.Entry, error)
```

Claim records a claim of `c.Key` with `c.Fingerprint` and `c.Token` until `c.InFlight` from `bites.Now(ctx)`, when the key holds no live entry, and returns `Claimed`; otherwise it returns `Running` with the claim's fingerprint or `Done` with the first request's fingerprint and its answer, field for field (nil and empty slices told apart). One script. A server over its `maxmemory` with `noeviction` refuses it, and the error matches `idempotency.ErrStoreFull`. An answer the store cannot read (written by another program) is an error naming the key. An `InFlight` that is not positive is an error and writes nothing.

### `redis/idempotency.Store.Complete`

```go
func (s *Store) Complete(ctx context.Context, c idempotency.Completion) error
```

Complete keeps `c.Answer` with `c.Fingerprint` for `c.Key` until `c.TTL` from `bites.Now(ctx)`, replacing whatever the key holds, a claim of another request included, since the work was done. One script, run even when the server is over its `maxmemory`. A `TTL` that is not positive is an error and writes nothing.

### `redis/idempotency.Store.Release`

```go
func (s *Store) Release(ctx context.Context, key string, token idempotency.Token) error
```

Release removes the claim of `key` when it holds `token`, and nothing else. One script, run even when the server is over its `maxmemory`. A key held by another claim, a key that holds an answer and a key that holds nothing are left as they are, and none is an error.

### `redis/idempotency.Store.ComponentName`

```go
func (s *Store) ComponentName() string
```

ComponentName is what the log and the errors of a failed start call the Store by: `redisidempotency/<prefix>` (`redisidempotency/bites:idempotency` by default).

### `redis/idempotency.Store.Check`

```go
func (s *Store) Check(ctx context.Context) error
```

Check pings the server, the Store's check at start when it is given to `app.Manage`: an unreachable server or a wrong password stops the start with `redis/idempotency: Redis does not answer PING: <error>: check the address and the credentials of the client given to redis/idempotency.New`. It loads the three scripts, and a server that cannot read their shebang (older than Redis 7.0 or Valkey 7.2) stops the start with `redis/idempotency: the server refused to load the store's Lua scripts: <error>: they declare flags with a shebang, which needs Redis 7.0 or Valkey 7.2 or later, so upgrade the server or use pg/idempotency`. It then reads `maxmemory` and `maxmemory_policy` from `INFO memory` and logs at Warn, without stopping the start, when the server has a `maxmemory` and a policy other than `noeviction` (it may drop a claim), or when `INFO` cannot be read. It also logs at Warn when the client has `ContextTimeoutEnabled` off. On a `*redis.ClusterClient` it does this on every master, and the Warn names the one in `server`.
