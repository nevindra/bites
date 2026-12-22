# redis/cache

**The module that keeps a Cache in Redis or Valkey as a `cache.Store`: one hash a key, every change one Lua script and one round trip, atomic across every instance, with the end of each entry judged on the Redis server's clock by default (or the test clock in tests).**

**Guide:** [Caching and locks](../guide/caching.md) · **Design:** [Caching](../design/caching.md)

`github.com/nevindra/bites/modules/redis/cache` is a package of the `modules/redis` module ([ADR 0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md)) that depends on `github.com/redis/go-redis/v9` and on [`cache`](./cache.md), and works with Redis 4.0 or later and with Valkey. Its tests run when `BITES_REDIS_URL` names a server (`redis://127.0.0.1:56379/0`) and are skipped, with a message naming it, otherwise; `BITES_REDIS_CLUSTER_ADDR` names a Redis Cluster node for the test that runs the suite on a cluster. The decision is [ADR 0105](../adr/0105-an-application-cache-and-atomic-locks-are-a-module-over-a-store-memory-postgres-or-redis.md) and [ADR 0093](../adr/0093-redis-and-valkey-stores-are-two-modules-and-every-change-is-one-lua-script.md). It passes [`cachetest.TestStore`](./cache.md#cachetestteststore) and [`cachetest.TestLock`](./cache.md#cachetesttestlock).

<!-- compiles: body -->
```go
import rediscache "github.com/nevindra/bites/modules/redis/cache"

client := redis.NewClient(&redis.Options{Addr: "localhost:6379", ContextTimeoutEnabled: true}) // Valkey too
store := rediscache.New(client)
app.Manage(store) // optional: Check pings the server before the app serves its first request
c := cache.New(cache.Options{Store: store})
```

There is no table to create and no sweep to run: Redis deletes a key when its TTL ends, so the Store is a Component with one facet, `Check`.

What to know before using it:

- **An entry is a hash of `e`, its end in microseconds, and `d`, its bytes.** By default `e` is judged against Redis's server clock (`redis.call('TIME')`), so instances whose local clocks differ agree on every lock and TTL; when `ctx` carries a test clock (`bitetest.Clock`), `bites.Now(ctx)` is passed instead so advancing the test clock moves the store. `Get` answers [`Entry.Expires`](./cache.md#cacheentry) on the app's clock: `bites.Now(ctx)` plus the life the entry has left. Redis's own TTL frees the space.
- **Keys are written as the `Cache` gives them**, its `Prefix` first, so they can be read and deleted with `redis-cli`. They are not hashed: never put an email or a secret in a key.
- **One key a script**, so a cluster spreads the cache over its shards.
- **A lock is one script at each step**: `DeleteIf` removes and `ExtendIf` moves `e` and the TTL of a hash only when `e` is after now and `d` is the token, so a holder whose ttl ended neither removes nor extends the next holder's lock, nor brings its own back (`specs/cache-lock`).
- **go-redis sends a script again when its reply is lost** (its `MaxRetries`, 3 by default). `Add`, `DeleteIf` and `ExtendIf` answer the second run as the first, so a lock taken or released that way is told as taken or released. `Increment` is sent **once**: a delta is added once or not at all, and a lost reply is its error. `Delete` may answer `false` for the entry it removed itself.
- **A `DeleteIf` leaves a hash that has ended**, holding the call's number, for at most **60 seconds** and never past the end the entry had. `Get` finds nothing there and `Add` takes the key.
- **Set `ContextTimeoutEnabled` on the client.** Without it go-redis leaves a context's deadline out of its reads and writes, and a server that stops answering holds a request for the client's `ReadTimeout`. `Check` logs that at Warn.
- **Redis must not evict** keys that hold locks or counters: a server with `maxmemory-policy allkeys-lru` deletes them early, and a restart without persistence or a failover to a replica that was behind loses them, so a holder keeps working while another takes the lock.
- Measured against Redis 7 over loopback, a `Get` is about 15 µs and 15 allocations (go-redis); a network adds its round trip.

### `redis/cache.New`

```go
func New(client redis.UniversalClient) *Store
```

New returns a Store over `client`, the application's: any `redis.UniversalClient`, a `*redis.Client` for one server (Redis or Valkey), a Sentinel client from `redis.NewFailoverClient`, a `*redis.ClusterClient` or a `*redis.Ring`. It connects nothing and the Store never closes the client. It panics, `redis/cache.New: <reason>` and `registered at file.go:N` on the next line, when `client` is nil or a nil pointer: `client is nil: give the application's client, such as redis.NewClient(&redis.Options{Addr: "localhost:6379", ContextTimeoutEnabled: true})`. There are no knobs, so there is no `NewWith`.

### `redis/cache.Store`

```go
type Store struct { /* unexported */ }
```

Store implements `cache.Store` over Redis or Valkey. Make one with `New`; the zero value is not usable. It is safe for concurrent use, and any number of instances may share a Redis. A Redis error is returned wrapped, `redis/cache: <operation>: <error>`, with `errors.Is` and `errors.As` working through it. An `Increment` of an entry that is not an integer, or that would overflow, says so and changes nothing. The methods are those of [`cache.Store`](./cache.md#cachestore); times are kept in whole microseconds, so a time after the year 2255 is an error.

### `redis/cache.Store.ComponentName`

```go
func (s *Store) ComponentName() string
```

ComponentName is how the app's log and errors call the Store: `rediscache/<address>`.

| Client | Name |
| --- | --- |
| `*redis.Client` | `rediscache/localhost:6379`, with `/<db>` after it for a database other than 0 |
| `*redis.ClusterClient` | `rediscache/` and the first of `Addrs` |
| `*redis.Ring` | `rediscache/` and the address of the first shard by name, with `/<db>` |
| a type of the application's own | `rediscache` |

Two Stores on clients that point apart so have names of their own.

### `redis/cache.Store.Check`

```go
func (s *Store) Check(ctx context.Context) error
```

Check pings the server. The app calls it at start when the Store is given to `Manage`, so a wrong address or credential stops the app before it serves, with `redis/cache: the server does not answer a PING, so the cache cannot work: check the client's address and credentials: <error>`, instead of failing the first request that caches. It logs at Warn when the client has `ContextTimeoutEnabled` off; that does not stop the start.

### `redis/cache.Store.Get`, `redis/cache.Store.Set`, `redis/cache.Store.Add`, `redis/cache.Store.Delete`, `redis/cache.Store.DeleteIf`, `redis/cache.Store.ExtendIf`, `redis/cache.Store.Increment`

```go
func (s *Store) Get(ctx context.Context, key string) (cache.Entry, bool, error)
func (s *Store) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error
func (s *Store) Add(ctx context.Context, key string, value []byte, ttl time.Duration) (bool, error)
func (s *Store) Delete(ctx context.Context, key string) (bool, error)
func (s *Store) DeleteIf(ctx context.Context, key string, value []byte) (bool, error)
func (s *Store) ExtendIf(ctx context.Context, key string, value []byte, ttl time.Duration) (bool, error)
func (s *Store) Increment(ctx context.Context, key string, delta int64, ttl time.Duration) (int64, error)
```

The seven methods of [`cache.Store`](./cache.md#cachestore) on Redis and Valkey, each one Lua script on one key, so each is atomic across every instance and a cluster spreads the cache over its shards. Time is Redis's `TIME` by default (so instances agree on TTLs and locks), or `bites.Now(ctx)` when `ctx` carries a test clock (`bitetest.Clock`): the end of an entry is a field of its hash, and Redis's own TTL frees space. A ttl that is not positive is an error; a positive ttl under 1 microsecond is clamped to 1 microsecond.
