# A lock held by one instance at a time in a shared Store

**CacheLock.tla models the instances of an application that take one `cache.Cache` lock in a Store they share, each with a token and a ttl on the app's clock, a holder that outlives its ttl and a Release by token only ([ADR 0105](../../docs/adr/0105-an-application-cache-and-atomic-locks-are-a-module-over-a-store-memory-postgres-or-redis.md), [ADR 0096](../../docs/adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)).**

Last verified against the code: e0aa12a (2026-12-03)

Read again for the redesign that renamed `pgcache.Options.Pool` to `DB` (a local interface of `Exec` and `QueryRow`): `Store.Add` and `Store.DeleteIf` run the same single statements as before, so the steps the spec models are unchanged. A `DB` that is a transaction would make a taken lock visible to other instances only at its commit, which the spec does not model; the `Options.DB` doc says to give a pool or a connection, never a transaction.

Sources: `modules/cache/lock.go` (Cache.Lock, Lock.Release), `modules/pgcache/pgcache.go` (Store.Add, Store.DeleteIf), `modules/rediscache/rediscache.go` (Store.Add, Store.DeleteIf), `modules/cache/memory.go` (Memory.Add, Memory.DeleteIf)

## What it models

One key and `Instances` that each take the lock once. `Add` is the Store's step that sets the key only when no live entry holds it, `DeleteIf` the step that removes it only while it holds the caller's token, and a clock that a host moves one unit at a time; an entry is live while its end is after `now`. An instance's lease is the ttl it was given: it ends at its `Release` or when the ttl ends. A `Lock` that waits is the same `Add` tried again, and an attempt that finds the key held changes nothing, so a retry is not a step of the model.

The properties are `Safe` (two instances are never inside their leases at once) and `LostIsReported` (a `Release` that answers "ok" removed the lock its own instance held, so one that lost its lock hears "lost", which the code returns as `ErrLockLost`).

## What it leaves out

The random token (a collision of 128 bits), the poll interval of a waiting `Lock`, a `Release` or an `Add` that fails because the Store is down (an error, not a held lock, so no lock is taken or removed: `TestAStoreFailureIsReturnedWrappedAndNeverTakenForAMiss`), a crash of Postgres that empties its UNLOGGED table (ADR 0105 says what it costs), and clocks that differ between instances (a skew moves a lease's end by the skew).

## Configurations

| File | Expect | Tier | What it checks |
|---|---|---|---|
| `CacheLock.cfg` | ok | quick | three instances, a ttl of one unit, a clock to two; plants `AddIsOneStep`, `ReleaseChecksOwner` |
| `OverlapBeyondTtl.cfg` | violation `NoTwoWorking` | quick | the accepted race: a holder whose work outlasts its ttl overlaps the next one |

## Calibration

- `AddIsOneStep = FALSE` (a read of the key, then a write that does not look again) fails `Safe`: two instances read a free key, both write it, and both are inside their leases.
- `ReleaseChecksOwner = FALSE` (`Delete` instead of `DeleteIf`) fails `Safe` and `LostIsReported`: a holder whose ttl ended removes the lock of the instance that took it after, and a third instance takes it while the second still holds its lease.
- `OverlapBeyondTtl.cfg` is the accepted race: nothing in a Store can stop a holder that keeps working after its ttl, so `Release` reports `ErrLockLost` and the guide says to give a ttl longer than the longest the work can take.

## Conformance

`cachetest.TestLock` plays the model's runs through `Cache.Lock` and `Lock.Release` against a Store: three instances racing for a lock for 40 rounds on a moving clock with at most one inside its lease, a holder whose ttl ended releasing after another took the lock, `ErrLockLost` for a lock that ended, and a waiting `Lock`. It is run by `TestTheMemoryStoreHoldsTheLockSpec` (`modules/cache`), `TestTheStoreHoldsTheLockSpec` (`modules/pgcache`, needs `BITES_PG_URL`) and `TestTheStoreHoldsTheLockSpec` (`modules/rediscache`, needs `BITES_REDIS_URL`). `mutations.json` has a mutation of the code for each plant, in `lock.go` and in each store: `Add` that does not look at the live entry, and a release that does not compare the token.

## How to run it

```sh
cd specs && go test -run Configuration .
cd specs && BITES_PG_URL=postgres://postgres:pg@127.0.0.1:55433/postgres BITES_REDIS_URL=redis://127.0.0.1:56379/0 go run ./cmd/mutate cache-lock
```
