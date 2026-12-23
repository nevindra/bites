# Caching

**How an application keeps computed values, counters and locks: a package over a Store that is memory, Postgres or Redis, with typed JSON values, a Remember that runs its function once (across instances with Exclusive), bounded by default, and a lock a holder can extend, held to a TLA+ spec.**

**Guide:** [Caching and locks](../guide/caching.md) · **Reference:** [`cache`](../reference/cache.md), [`pg/cache`](../reference/pgcache.md), [`redis/cache`](../reference/rediscache.md)

## Overview

An application caches what is expensive to compute and shared between requests, counts in a window, and sometimes needs one instance at a time to do a thing. The module `cache` gives those over a `Store` of seven methods that knows keys, bytes and time; a `Cache` above it adds types (as generic methods), limits, single flight and locks. The core knows nothing of it.

```text
c.Remember(ctx, key, ttl, fn)                T inferred from fn
  Get                                        hit, fresh: decode and return
                                             hit, stale (StaleFor): return, refresh once in the background
  miss: one run per key in this process      the others wait, each decodes its own copy
    run on WithoutCancel(ctx), ComputeTimeout
    Store.Get again, read the key's note, then fn, then Store.Set, unless a Set or Forget came in between
    with Exclusive(): fn only under the key's lock (ttl ComputeTimeout);
      lock held elsewhere: read the Store until the value is there, or the caller's ctx ends
  Store: Memory | pg/cache (a row a key) | redis/cache (a hash a key, one script a change)

c.Lock(ctx, key, ttl)         Store.Add of a random token; polls until it holds it or ctx ends (no wait argument)
c.TryLock(ctx, key, ttl)      the same Add once; ErrLocked when held
l.Extend(ctx, ttl)            Store.ExtendIf of the token; ErrLockLost when it ended or is another's
l.Release(ctx)                Store.DeleteIf of the token; ErrLockLost when it was no longer ours
```

## Rules

1. **The interface is in the core module and the backends are not.** `bites/cache` imports the core only and needs the standard library only; `pg/cache` and `redis/cache` are packages of the modules that hold pgx and go-redis; its suite `cachetest` sits beside the interface. [ADR 0105](../adr/0105-an-application-cache-and-atomic-locks-are-a-module-over-a-store-memory-postgres-or-redis.md), [ADR 0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md), [ADR 0086](../adr/0086-a-store-is-held-to-its-interface-by-a-conformance-suite-in-bitetest.md)
2. **Every entry has a lifetime and every limit is on.** A ttl that is not positive, a key over 250 bytes, a value over 1 MiB, a function over 30 seconds and a memory store over 10,000 values, 10,000 locks or 64 MiB are errors or evictions that say so; a lock is never evicted. [ADR 0105](../adr/0105-an-application-cache-and-atomic-locks-are-a-module-over-a-store-memory-postgres-or-redis.md), [ADR 0024](../adr/0024-limits-are-on-by-default.md)
3. **One clock decides when an entry ends, and `Expires` is on the app's.** `pg/cache` and `redis/cache` judge on their server's clock, `Memory` on `bites.Now(ctx)`, and every store on a test clock; `Get` answers `bites.Now(ctx)` plus the life left. The TTL of Redis and the sweep of Postgres only free space. [ADR 0105](../adr/0105-an-application-cache-and-atomic-locks-are-a-module-over-a-store-memory-postgres-or-redis.md), [ADR 0086](../adr/0086-a-store-is-held-to-its-interface-by-a-conformance-suite-in-bitetest.md)
4. **A miss is computed once per key in a process, on a context no caller can cancel, and an error is not cached.** A caller waits for its own context only. With `Exclusive` the function runs only under the key's lock in the Store, so once at a time across instances; an instance that waits reads the Store until the value is there, takes the lock itself when the holder ended without one, and when its own context ends gets that context's error, never a run of its own beside the holder's. `Exclusive()` takes no duration: the wait is the caller's context. [ADR 0105](../adr/0105-an-application-cache-and-atomic-locks-are-a-module-over-a-store-memory-postgres-or-redis.md)
5. **A lock is taken in one atomic step, and extended and released by its token only while it is live**, across every instance; a lock that was lost is reported as `ErrLockLost`, and an extend never brings back a lock that ended. Held by `specs/cache-lock`, the suite `cachetest.TestLock` and thirteen mutations. [ADR 0105](../adr/0105-an-application-cache-and-atomic-locks-are-a-module-over-a-store-memory-postgres-or-redis.md), [ADR 0096](../adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)
6. **The Store does not grow.** A capability added after v0.1.0 is an optional interface a Store may implement, so a third-party Store keeps compiling. [ADR 0105](../adr/0105-an-application-cache-and-atomic-locks-are-a-module-over-a-store-memory-postgres-or-redis.md)
7. **A store in Postgres or Redis is a Component with one required argument.** `pg/cache.New(db)` (and `NewWith(db, Options)` for the table and the sweep) and `redis/cache.New(client)` are given to `app.Manage`: the Postgres store brings its table as a migration set, checks at start that the table is current, and sweeps expired rows on the app's clock; the Redis store pings at start. An application wires no `Migrations()`, `Service()` or sweep by hand, and one that does not Manage the store gets one Warn at its first use. [ADR 0105](../adr/0105-an-application-cache-and-atomic-locks-are-a-module-over-a-store-memory-postgres-or-redis.md), [ADR 0079](../adr/0079-services-start-after-the-app-binds-and-stop-in-reverse-around-shutdown.md)
8. **Every change in Redis is one Lua script and in Postgres one statement**, so it is one round trip and atomic for the key. [ADR 0105](../adr/0105-an-application-cache-and-atomic-locks-are-a-module-over-a-store-memory-postgres-or-redis.md), [ADR 0093](../adr/0093-redis-and-valkey-stores-are-two-modules-and-every-change-is-one-lua-script.md)
9. **A struct value is tagged with its shape, and a `Set` or a `Forget` is not undone by a fill in flight.** A shape the type no longer has is a logged miss. `Memory` counts the writes of the keys being computed and stores in one step. A shared store gets a note, a random token, that a run reads before its function and after its store, removing its value when the note changed; no clock is compared. Held by `specs/cache-fill`. When only the write fails, `Remember` returns its value and logs. [ADR 0105](../adr/0105-an-application-cache-and-atomic-locks-are-a-module-over-a-store-memory-postgres-or-redis.md)

## Decisions

| ADR | What it decides |
|---|---|
| [0105](../adr/0105-an-application-cache-and-atomic-locks-are-a-module-over-a-store-memory-postgres-or-redis.md) | the three modules, the Store, JSON values through generic methods, `Remember`, `StaleFor` and `Exclusive`, counters, locks with `Extend` and their spec, the limits |
| [0093](../adr/0093-redis-and-valkey-stores-are-two-modules-and-every-change-is-one-lua-script.md) | the pattern `redis/cache` follows: a script a change, time in microseconds |
| [0086](../adr/0086-a-store-is-held-to-its-interface-by-a-conformance-suite-in-bitetest.md) | a store held to its interface by a suite, on the app's clock |
| [0096](../adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md) | the specs the lock and the fill are held to |

## Open questions

- **A fencing token for a lock** a database checks on every write, for work that must not overlap even when a holder outlives its ttl, is not built; it waits for an application whose work cannot be made safe by a longer ttl.
- **A tagged `Forget`** (drop every key of a tag) and a **multi-level cache** (memory in front of Redis) are not built.
- **A codec of our own** to cut the allocations of `encoding/json` waits for a load that shows them.
