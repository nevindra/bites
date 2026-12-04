# Caching and locks

**Keep a value you computed for a while, compute it once when many requests miss it (once across instances when it must be), serve a stale one while it refreshes, count in a window and let one instance at a time hold a lock and extend it, with the `cache` module over memory, Postgres or Redis.**

**Reference:** [`cache`](../reference/cache.md), [`pgcache`](../reference/pgcache.md), [`rediscache`](../reference/rediscache.md) · **Design:** [Caching](../design/caching.md)

The module `github.com/nevindra/bites/modules/cache` keeps typed values with a lifetime in a Store ([ADR 0105](../adr/0105-an-application-cache-and-atomic-locks-are-a-module-over-a-store-memory-postgres-or-redis.md)). Make one Cache when the app starts and give it to the handlers that need it, as any service ([ADR 0014](../adr/0014-services-are-plain-go-values.md)).

## Choose where it lives

```go
c := cache.New(cache.Options{Store: cache.NewMemory(cache.MemoryOptions{})}) // one process
```

A memory store is private to one process and bounded (10,000 entries and 64 MiB unless you say), so two instances each have their own. When the cache must be one for the application, use `pgcache` (Postgres, whose table the app makes at start and whose `Run` sweeps it) or `rediscache` (Redis or Valkey, nothing to create):

```go
pool := pg.Open(url, pg.Options{})
store := pgcache.New(pool) // pgcache.NewWith(pool, pgcache.Options{...}) for the table and the sweep
app.Manage(pool, store)    // the pool makes the table at start; the Store checks it and deletes expired rows
c := cache.New(cache.Options{Store: store, Prefix: "myapp"})
```

```go
client := redis.NewClient(&redis.Options{Addr: "localhost:6379"})
store := rediscache.New(client)
app.Manage(store) // optional: its Check pings the server before the app accepts connections
c := cache.New(cache.Options{Store: store, Prefix: "myapp"})
```

`pgcache.New` takes the pool or any `pg.DB`, so a test can give it the transaction of `pgtest.Begin`. The Store is named `pgcache/<table>`: two stores on different tables are given to `Manage` each, and stores that share a table are swept by one `Run`, so give `Manage` one only (a second `Run` is refused at start).

Give the `Prefix` an application name when a Redis or a table is shared. Never put an email or a secret in a key: keys are readable in the store.

## Compute a value once

```go
func (h *Handler) Profile(ctx context.Context, in ProfileInput) (Profile, error) {
	return h.cache.Remember(ctx, "profile:"+in.ID, 5*time.Minute,
		func(ctx context.Context) (Profile, error) { return h.load(ctx, in.ID) })
}
```

When a hundred requests miss the key at once, the function runs once in this process and the others wait for it and each get a value of their own. The function runs on a context no client can cancel, for at most 30 seconds (`ComputeTimeout`), so a disconnecting client does not fail the ones behind it; each request waits only as long as its own context lasts. **An error is not cached**: the next call runs the function again. A value that means "not there" is cached like any other: return a `*Profile` that is nil, or a struct with a `Found` field, and it is remembered for the ttl. Across instances every one that misses runs the function once; give `cache.Exclusive` when that is too many (below).

Every ttl is positive: there is no forever. A value must encode as JSON and stay under 1 MiB, a key under 250 bytes; each limit is an error that names what to change.

Every call is a method of the Cache. Read and write by hand with `c.Get[T]` (the one call that names its type), `c.Set` and `c.Forget`:

```go
p, ok, err := c.Get[Profile](ctx, "profile:7")
err = c.Set(ctx, "profile:7", p, time.Hour)
removed, err := c.Forget(ctx, "profile:7") // after a write
```

## Serve a stale value while it refreshes

```go
c.Remember(ctx, "rates", time.Minute, fetchRates, cache.StaleFor(time.Hour))
```

For a minute the value is fresh. For the next hour a caller gets the old value at once and one background refresh runs; if it fails it is logged and the old value is served until the hour ends. Give every call for that key the same `StaleFor`.

## Compute it on one instance at a time

```go
wait, cancel := context.WithTimeout(ctx, 30*time.Second)
defer cancel()
report, err := c.Remember(wait, "report:daily", time.Hour, buildReport, cache.Exclusive())
// errors.Is(err, context.DeadlineExceeded): another instance was still building it after 30s
```

When the function must not run on two instances at once (a costly report, an upstream with a quota), `Exclusive` takes a lock on the key in the shared store before it runs. An instance that finds the lock held never runs the function: it waits for the value the other instance stores, and returns it. The wait is the context's: when it ends first, `Remember` returns the context's error, and the function has not run there; give a context that outlasts the function's usual time. The run is bounded all the same, at twice `ComputeTimeout`, so a holder that never lets go does not keep it polling. If the holder's function fails, a waiting instance takes the lock and runs it. It costs one round trip for the lock on every miss, so leave it out for a function that is safe to run twice. With a memory store it changes nothing that the default does not already do in one process. Give every call for that key the same options.

## Count in a window

```go
n, err := c.Increment(ctx, "api:"+userID, 1, time.Minute)
if n > 100 { /* over the limit */ }
```

The window opens at the first increment and the next ones do not move its end. Read the number with `c.Get[int64]`. For limiting requests, a [`limit.Rate`](./security.md#limiting-requests) is the tool; a counter is for what it does not cover.

## Hold a lock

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

One holder at a time has a lock across every instance that shares the store, and `TryLock` tries once while `Lock` waits until the lock is free or its context ends, as `sync.Mutex.TryLock` and `Lock` do: give `Lock` a context with a deadline, since without one it waits for as long as the holder works. When the context ends first the error is both the context's and `cache.ErrLocked`. **The ttl is a lease**: give one longer than the longest the work can take. A holder that works past it is not stopped, and another instance takes the lock; its `Release` then returns `cache.ErrLockLost`, which it should log, since the work may have overlapped. `Release` removes the lock only while it is still yours, so a late release never frees the next holder's lock.

Work whose length you cannot know ahead extends the lock as it goes, before the ttl ends:

```go
for _, batch := range batches {
	if err := l.Extend(ctx, 10*time.Minute); err != nil {
		return err // cache.ErrLockLost: another instance may be doing this now, so stop
	}
	process(batch)
}
```

`Extend` makes the lock end the ttl from now, only while it is still yours and has not ended: a lock whose ttl already ran out is lost, even when no one else took it, and `Extend` says so with `cache.ErrLockLost` instead of bringing it back.

Locks in Postgres are lost when Postgres crashes (the table is unlogged) and in Redis when it restarts without persistence or evicts the key. A lock that must survive that guards its work in the database of the data.

## Test it

Use the memory store, and move time with a `bitetest.Clock` ([Testing](./testing.md)): entries, windows and locks end on the app's clock, so a test advances it and never sleeps. A store of your own is held to its contract by `cachetest.TestStore` and `cachetest.TestLock`.
