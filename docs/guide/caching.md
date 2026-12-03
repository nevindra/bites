# Caching and locks

**Keep a value you computed for a while, compute it once when many requests miss it, serve a stale one while it refreshes, count in a window and let one instance at a time hold a lock, with the `cache` module over memory, Postgres or Redis.**

**Reference:** [`cache`](../reference/cache.md), [`pgcache`](../reference/pgcache.md), [`rediscache`](../reference/rediscache.md) · **Design:** [Caching](../design/caching.md)

The module `github.com/nevindra/bites/modules/cache` keeps typed values with a lifetime in a Store ([ADR 0105](../adr/0105-an-application-cache-and-atomic-locks-are-a-module-over-a-store-memory-postgres-or-redis.md)). Make one Cache when the app starts and give it to the handlers that need it, as any service ([ADR 0014](../adr/0014-services-are-plain-go-values.md)).

## Choose where it lives

```go
c := cache.New(cache.Options{Store: cache.NewMemory(cache.MemoryOptions{})}) // one process
```

A memory store is private to one process and bounded (10,000 entries and 64 MiB unless you say), so two instances each have their own. When the cache must be one for the application, use `pgcache` (Postgres, with the table from `Migrations()` and its Service) or `rediscache` (Redis or Valkey, nothing to create):

```go
store := pgcache.New(pgcache.Options{DB: pool})
err := pgmigrate.Run(ctx, pool, store.Migrations()) // before the app starts
app.Service(store.Service())                        // deletes expired rows
c := cache.New(cache.Options{Store: store, Prefix: "myapp"})
```

```go
client := redis.NewClient(&redis.Options{Addr: "localhost:6379"})
c := cache.New(cache.Options{Store: rediscache.New(rediscache.Options{Client: client}), Prefix: "myapp"})
```

`pgcache.Options.DB` takes the pool or any `pg.DB`, so a test can give it the transaction of `pgtest.Begin`. Its Service is named `pgcache/<table>`: two stores on different tables each register one, and stores that share a table are swept by one Service, so register one only (a second is refused at Registration as a name registered twice).

Give the `Prefix` an application name when a Redis or a table is shared. Never put an email or a secret in a key: keys are readable in the store.

## Compute a value once

```go
func (h *Handler) Profile(ctx context.Context, in ProfileInput) (Profile, error) {
	return cache.Remember(ctx, h.cache, "profile:"+in.Path.ID, 5*time.Minute,
		func(ctx context.Context) (Profile, error) { return h.load(ctx, in.Path.ID) })
}
```

When a hundred requests miss the key at once, the function runs once in this process and the others wait for it and each get a value of their own. The function runs on a context no client can cancel, for at most 30 seconds (`ComputeTimeout`), so a disconnecting client does not fail the ones behind it; each request waits only as long as its own context lasts. **An error is not cached**: the next call runs the function again. A value that means "not there" is cached like any other: return a `*Profile` that is nil, or a struct with a `Found` field, and it is remembered for the ttl. Across instances every one that misses runs the function once; see the lock below when that is too many.

Every ttl is positive: there is no forever. A value must encode as JSON and stay under 1 MiB, a key under 250 bytes; each limit is an error that names what to change.

Read and write by hand with `cache.Get[T]`, `cache.Set` and `c.Forget`:

```go
p, ok, err := cache.Get[Profile](ctx, c, "profile:7")
err = cache.Set(ctx, c, "profile:7", p, time.Hour)
removed, err := c.Forget(ctx, "profile:7") // after a write
```

## Serve a stale value while it refreshes

```go
cache.Remember(ctx, c, "rates", time.Minute, fetchRates, cache.StaleFor(time.Hour))
```

For a minute the value is fresh. For the next hour a caller gets the old value at once and one background refresh runs; if it fails it is logged and the old value is served until the hour ends. Give every call for that key the same `StaleFor`.

## Count in a window

```go
n, err := c.Increment(ctx, "api:"+userID, 1, time.Minute)
if n > 100 { /* over the limit */ }
```

The window opens at the first increment and the next ones do not move its end. Read the number with `cache.Get[int64]`. For limiting requests, a [`limit.Rate`](./security.md#limiting-requests) is the tool; a counter is for what it does not cover.

## Hold a lock

```go
l, err := c.Lock(ctx, "nightly-report", 10*time.Minute, 0) // 0: try once
if errors.Is(err, cache.ErrLocked) {
	return nil // another instance has it
}
if err != nil {
	return err
}
defer l.Release(context.WithoutCancel(ctx))
```

One holder at a time has a lock across every instance that shares the store, and the third argument is how long to keep trying: zero tries once, a positive wait polls until the lock is free or the wait is over. There is no wait without a bound. **The ttl is a lease**: give one longer than the longest the work can take. A holder that works past it is not stopped, and another instance takes the lock; its `Release` then returns `cache.ErrLockLost`, which it should log, since the work may have overlapped. `Release` removes the lock only while it is still yours, so a late release never frees the next holder's lock.

Locks in Postgres are lost when Postgres crashes (the table is unlogged) and in Redis when it restarts without persistence or evicts the key. A lock that must survive that guards its work in the database of the data.

## Test it

Use the memory store, and move time with a `bitetest.Clock` ([Testing](./testing.md)): entries, windows and locks end on the app's clock, so a test advances it and never sleeps. A store of your own is held to its contract by `cachetest.TestStore` and `cachetest.TestLock`.
