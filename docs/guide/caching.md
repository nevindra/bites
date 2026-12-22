# Caching and locks

**Cache a computed value, compute it once across requests or instances, serve a stale one while it refreshes, count in a window and hold a lock with the `cache` package over memory, Postgres or Redis.**

**Reference:** [`cache`](../reference/cache.md), [`pg/cache`](../reference/pgcache.md), [`redis/cache`](../reference/rediscache.md) · **Design:** [Caching](../design/caching.md)

The package `github.com/nevindra/bites/cache` keeps typed values with a lifetime in a Store. Make one Cache when the app starts and give it to the handlers that need it, as any service.

## Choose where it lives

<!-- compiles-with: var c *cache.Cache; var url bites.Secret -->
<!-- compiles: body -->
```go
c := cache.New(cache.Options{Store: cache.NewMemory(cache.MemoryOptions{})}) // one process
```

A memory store is private to one process, so two instances each have their own. It is bounded unless you say otherwise:

| Limit | Default | Past it |
|---|---|---|
| Values | **10,000** (`MaxEntries`) | the least recently used value goes |
| Locks, counted apart | **10,000** (`MaxEntries`) | `Lock` and `TryLock` return an error |
| Bytes, values and locks | **64 MiB** (`MaxBytes`) | values go; an entry the locks leave no room for is an error |

A lock is never dropped to make room.

When the cache must be one for the application, use one of two stores:

- `pg/cache`: Postgres. The app makes the table at start and `Run` sweeps it.
- `redis/cache`: Redis or Valkey. Nothing to create.

<!-- compiles: body -->
```go
import pgcache "github.com/nevindra/bites/modules/pg/cache"

pool := pg.Open(url, pg.Options{})
store := pgcache.New(pool) // pgcache.NewWith(pool, pgcache.Options{...}) for the table and the sweep
app.Manage(pool, store)    // the pool makes the table at start; the Store checks it and deletes expired rows
c := cache.New(cache.Options{Store: store, Prefix: "myapp"})
```

<!-- compiles: body -->
```go
import rediscache "github.com/nevindra/bites/modules/redis/cache"

client := redis.NewClient(&redis.Options{Addr: "localhost:6379", ContextTimeoutEnabled: true})
store := rediscache.New(client)
app.Manage(store) // optional: its Check pings the server before the app serves requests
c := cache.New(cache.Options{Store: store, Prefix: "myapp"})
```

`ContextTimeoutEnabled` lets a deadline end a call to Redis. Without it, a stalled server holds a request for the client's `ReadTimeout`, and `Check` logs that at Warn.

`pg/cache.New` takes the pool or any `pg.DB`, so a test can give it the transaction of `pgtest.Begin`.

The Store is named `pgcache/<table>`:

- Two stores on different tables are each given to `Manage`.
- Stores that share a table are swept by one `Run`, so give `Manage` only one of them. A second `Run` is refused at start.

Give the `Prefix` an application name when a Redis or a table is shared. Never put an email or a secret in a key: keys are readable in the store.

**Time:** `pg/cache` and `redis/cache` judge every TTL and lock lease on Postgres's (`statement_timestamp()`) or Redis's (`TIME`) server clock by default, so instances with skewed clocks agree. Under a `bitetest.Clock`, both switch to the test clock.

## Compute a value once

<!-- compiles-with: type ProfileInput struct{ ID string }; type Profile struct{ Name string }; type Handler struct{ cache *cache.Cache }; func (h *Handler) load(context.Context, string) (Profile, error) { return Profile{}, nil } -->
<!-- compiles: decls -->
```go
func (h *Handler) Profile(ctx context.Context, in ProfileInput) (Profile, error) {
	return h.cache.Remember(ctx, "profile:"+in.ID, 5*time.Minute,
		func(ctx context.Context) (Profile, error) { return h.load(ctx, in.ID) })
}
```

When a hundred requests miss the key at once, the function runs once in this process. The others wait for it and each get a value of their own.

- The function runs on a context no client can cancel, for at most **30 seconds** (`ComputeTimeout`). A disconnecting client does not fail the ones behind it.
- Each request waits only as long as its own context lasts.
- **An error is not cached.** The next call runs the function again.
- A value that means "not there" is cached like any other. Return a `*Profile` that is nil, or a struct with a `Found` field, and it is remembered for the ttl.
- Across instances every one that misses runs the function once. Give `cache.Exclusive` when that is too many (below).

Limits:

- Every ttl is positive. There is no forever.
- A value must encode as JSON and stay under **1 MiB**.
- A key stays under **250 bytes**.
- Each limit is an error that names what to change.

Every call is a method of the Cache. To read and write by hand, use `c.Get[T]` (the one call that names its type), `c.Set` and `c.Forget`:

<!-- compiles: body -->
```go
p, ok, err := c.Get[Profile](ctx, "profile:7")
err = c.Set(ctx, "profile:7", p, time.Hour)
removed, err := c.Forget(ctx, "profile:7") // after the write commits
```

- `Set` and `Forget` win over a `Remember` already running for the key, on this instance or another. Its callers get what it computed, and the cache does not keep it.
- Call both after the write commits. Use `Forget` for a key several writers change: two `Set`s can arrive in another order than the commits.
- A struct value is stored with a tag of its shape. After a deploy that adds a field, old entries are misses (logged), not zero values.

## Serve a stale value while it refreshes

<!-- compiles-with: var fetchRates func(context.Context) (float64, error) -->
<!-- compiles: body -->
```go
c.Remember(ctx, "rates", time.Minute, fetchRates, cache.StaleFor(time.Hour))
```

For a minute the value is fresh. For the next hour a caller gets the old value at once and one background refresh runs. If the refresh fails, it is logged and the old value is served until the hour ends. The next try waits **1 s**, doubling to **30 s**.

Give every call for that key the same `StaleFor`.

## Compute it on one instance at a time

<!-- compiles-with: var buildReport func(context.Context) ([]byte, error) -->
<!-- compiles: body -->
```go
wait, cancel := context.WithTimeout(ctx, 30*time.Second)
defer cancel()
report, err := c.Remember(wait, "report:daily", time.Hour, buildReport, cache.Exclusive())
// errors.Is(err, context.DeadlineExceeded): another instance was still building it after 30s
```

Use `Exclusive` when the function must not run on two instances at once, such as a costly report or an upstream with a quota. It takes a lock on the key in the shared store before the function runs.

- An instance that finds the lock held never runs the function. It waits for the value the other instance stores, and returns it.
- The wait is the context's. When it ends first, `Remember` returns the context's error and the function has not run there. Give a context that outlasts the function's usual time.
- The run is bounded all the same, at twice `ComputeTimeout`, so a holder that never lets go does not keep it polling.
- If the holder's function fails, a waiting instance takes the lock and runs it.
- It costs one round trip for the lock on every miss. Leave it out for a function that is safe to run twice.
- With a memory store it changes nothing that the default does not already do in one process.

Give every call for that key the same options.

## Count in a window

<!-- compiles-with: var userID string -->
<!-- compiles: body -->
```go
n, err := c.Increment(ctx, "api:"+userID, 1, time.Minute)
if n > 100 {
	// over the limit
}
```

The window opens at the first increment, and the next ones do not move its end. Read the number with `c.Get[int64]`.

To limit requests, use [`limit.Rate`](./security.md#limiting-requests). A counter is for what it does not cover.

## Hold a lock

<!-- compiles: body -->
```go
l, err := c.TryLock(ctx, "nightly-report", 10*time.Minute) // c.Lock waits for the holder instead
if errors.Is(err, cache.ErrLocked) {
	return nil // another instance has it
}
if err != nil {
	return err
}
defer l.Release(context.WithoutCancel(ctx))
```

One holder at a time has a lock across every instance that shares the store.

- `TryLock` tries once.
- `Lock` waits until the lock is free or its context ends, as `sync.Mutex.Lock` does. Give it a context with a deadline: without one it waits as long as the holder works.
- When the context ends first, the error is both the context's and `cache.ErrLocked`.
- **The ttl is a lease.** Give one longer than the longest the work can take.
- A holder that works past the ttl is not stopped, and another instance takes the lock. Its `Release` then returns `cache.ErrLockLost`. Log it: the work may have overlapped.
- `Release` removes the lock only while it is still yours, so a late release never frees the next holder's lock.

Work whose length you cannot know ahead extends the lock as it goes, before the ttl ends:

<!-- compiles-with: var l *cache.Lock; var batches [][]int; func process([]int) {} -->
<!-- compiles: body -->
```go
for _, batch := range batches {
	if err := l.Extend(ctx, 10*time.Minute); err != nil {
		return err // cache.ErrLockLost: another instance may be doing this now, so stop
	}
	process(batch)
}
```

`Extend` makes the lock end the ttl from now, only while it is still yours and has not ended. A lock whose ttl already ran out is lost, even when no one else took it. `Extend` says so with `cache.ErrLockLost` instead of bringing it back.

Locks are lost in two cases:

- In Postgres, when Postgres crashes, because the table is unlogged.
- In Redis, when it restarts without persistence or evicts the key.

A lock that must survive that guards its work in the database of the data.

## Test it

Use the memory store. Move time with a `bitetest.Clock` ([Testing](./testing.md)): entries, windows and locks end on the app's clock, so a test advances it and never sleeps.

A store of your own is held to its contract by `cachetest.TestStore` and `cachetest.TestLock`.
