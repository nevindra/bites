# A lock held by one instance at a time in a shared Store

**CacheLock.tla models the instances of an application that take one `cache.Cache` lock in a Store they share, each with a token and a ttl on the app's clock, a holder that outlives its ttl, an Extend and a Release by token only ([ADR 0105](../../docs/adr/0105-an-application-cache-and-atomic-locks-are-a-module-over-a-store-memory-postgres-or-redis.md), [ADR 0096](../../docs/adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)).**

Last verified against the code: c68b828 (2026-12-23)

Changed for [issue 201](https://github.com/nevindra/bites/issues/201): a client sends a command again when its reply is lost, so the model has `AddLost` and `AddAgain`, `ReleaseLost` and `ReleaseAgain`, with the plants `AddKnowsItsCall` and `DeleteKnowsItsCall`, the properties `NoOrphan` and `ReleaseIsAnswered`, and the accepted race `ForgottenRelease`. `redis/cache` keeps the number of the call that changed the key (`n`, `x`), and its `DeleteIf` ends the entry where it used to delete the key.

Read again for the server-clock change: `pg/cache` now evaluates expiration with `statement_timestamp()` via `nowSQL` (falling back to a test clock when `ctx` carries one) and `redis/cache` uses `redis.call('TIME')` via `nowLuaWrite` (falling back to `ARGV[1]` for a test clock). Each operation stays a single atomic step with the same owner and liveness guards, so the model is unchanged and `mutations.json` follows the new SQL/Lua text.

Verified against the working-tree change of the 2026-12-06 design review (the commit holding it does not exist yet; move the line above to it). In `cache/cache.go` the lock's own functions (`Cache.runExclusive`, `Cache.holding`) are untouched; the change is to the value path (`Forget`, `Remember`'s `fill`, a shape tag on stored struct values), which uses the Store's `Set`, `Get`, `Delete` and `DeleteIf` on value and note keys, never on a lock's key. The model is unchanged.

Read again for the change that takes a round trip off a miss (working tree of 2026-12-06): `Cache.run` reads the value again before it computes only when a run of the same `Cache` ended after the caller's read (`Cache.ran`), and a run's `started`, which `undoIfForgotten` compares the `Forget` note with, is now taken before the caller's read, which is earlier and so removes a value in every case it did before. The change is to the value path only; `Cache.runExclusive` and `Cache.holding` take, extend and release the lock with the same steps, and `holding` still reads the Store under the lock before it computes. The model is unchanged.

Read again for the readable API: `Cache.Lock(ctx, key, ttl)` waits until it holds the lock or its context ends and `TryLock` tries once, both through the unexported `acquire` that the `Add` of `Remember`'s `Exclusive` goes through too (`Exclusive()` has no wait of its own); the steps on the Store, `Add`, `DeleteIf` and `ExtendIf`, are the same, and `pg/cache.Store`'s only change is that its statements run on the `pg.DB` the Store was made with (`s.db`, formerly `s.opt.DB`). The model is unchanged.

Read again for the redesign that made the lock extendable (I97) and added `cache.Exclusive` (I98): `Store.ExtendIf` is a new single step in each store (a mutex-held check in `Memory`, one `UPDATE` in `pg/cache`, one script in `redis/cache`), modelled as `Extend` with the plants `ExtendChecksOwner` and `ExtendChecksLive`; `Cache.Lock` now calls an unexported `lock` that a Remember with `Exclusive` calls too, with the same `Add` and `DeleteIf`, so `Exclusive` adds no step to the model. `pg/cache.Options.DB` should be a pool or a connection, never a transaction: a lock taken in a transaction is visible to other instances only at its commit, which the spec does not model.

Read again for [issue 199](https://github.com/nevindra/bites/issues/199): `Memory` keeps the entries `Add` made apart from the values, never drops one and refuses a new one past `MaxEntries`, so `Add`, `DeleteIf` and `ExtendIf` are the same single steps under its mutex with the same guards. `pg/cache` and `redis/cache` changed only what `Get` answers as `Entry.Expires`. The model is unchanged.

Read again for the look at an unmanaged Store ([ADR 0079](../../docs/adr/0079-services-start-after-the-app-binds-and-stop-in-reverse-around-shutdown.md)): `Cache.acquire` first asks, once in the life of the Cache, whether `app.Manage` was given the Store. The look reads and writes nothing in the Store and comes before the first `Add`, so the model is unchanged.

Sources: `cache/lock.go` (Cache.Lock, Cache.TryLock, Cache.acquire, Lock.Extend, Lock.Release), `cache/cache.go` (Cache.runExclusive, Cache.holding), `modules/pg/cache/cache.go` (Store.Add, Store.DeleteIf, Store.ExtendIf), `modules/redis/cache/cache.go` (Store.Add, Store.DeleteIf, Store.ExtendIf), `cache/memory.go` (Memory.Add, Memory.DeleteIf, Memory.ExtendIf)

## What it models

One key and `Instances` that each take the lock once. `Add` is the Store's step that sets the key only when no live entry holds it, `DeleteIf` the step that removes it only while it holds the caller's token, `ExtendIf` the step that moves its end to ttl from now only while its live entry holds the caller's token, and a clock that a host moves one unit at a time; an entry is live while its end is after `now`. An instance's lease is the ttl it was given, moved by each `Extend` that answers "ok": it ends at its `Release`, at an `Extend` that answers "lost" (the caller is told to stop), or when the ttl ends. A holder may extend any number of times. A `Lock` that waits is the same `Add` tried again, and an attempt that finds the key held changes nothing, so a retry is not a step of the model.

The properties are `Safe` (two instances are never inside their leases at once), `LostIsReported` (a `Release` that answers "ok" removed the lock its own instance held, so one that lost its lock hears "lost", which the code returns as `ErrLockLost`) and `ExtendIsReported` (an `Extend` that answers "ok" was made while its own instance held the live lock, so a holder whose ttl ran out hears "lost" even when no one took the key in between, and a lapse is never hidden by bringing the entry back).

**`cache.Exclusive` composes this lock and adds no rule of its own.** A `Remember` with `Exclusive` takes the lock (in a namespace apart from `Cache.Lock`'s) as `TryLock` does, without waiting, with the ttl `ComputeTimeout`, runs the function only while it holds it, and gives it back with the same `Release`; an instance that finds it held never runs the function, it reads the Store until the value is there, or takes the lock itself once the holder's ended, within the run's bound of twice `ComputeTimeout` (then `ErrLocked`); the caller's own wait is its context. "The function runs on one instance at a time" is `Safe` with the function as the work, and "while the function returns when its context ends" is the accepted race `OverlapBeyondTtl`, since the function's context ends no later than the lock. The waiting is a read of the Store by one instance, not a rule several keep, so it is held by tests and not modelled: `cachetest.TestLock`'s subtest of three instances racing one `Remember` with `Exclusive`, and the `Exclusive` tests of `bites/cache`.

**A call whose reply is lost runs twice.** `AddLost` and `ReleaseLost` are the first run, which changes the key while the instance has heard nothing; `AddAgain` and `ReleaseAgain` are the second run, after any steps of the others, and give the instance its only answer. `NoOrphan` says an instance told it did not get the lock does not hold it, and `ReleaseIsAnswered` that a `Release` of the instance's own live lock is not told "lost" unless another `Release` removed the key in between, since the key holds one number (the race `ForgottenRelease`). `ExtendIf` run twice finds its token and answers the same, so it has no step of its own.

## What it leaves out

**A `Set` or a `Forget` against a `Remember` in flight** is a rule of a write and a fill on a value key, not of a lock: no lease, owner token or `ExtendIf` is in it. It has a spec of its own, [`cache-fill`](../cache-fill/README.md).

**A `Memory` full of locks.** It never drops a lock to make room, holds at most `MaxEntries` of them, and an `Add` past that, or past what they leave of `MaxBytes`, is an error that takes no lock, held by `TestAMemoryStoreHoldsAtMostMaxEntriesLocksAndRefusesTheNextOne` and `TestLocksAndValuesTogetherStayInsideMaxBytes` (`cache/memory_test.go`).

The end of the hash that holds a `DeleteIf`'s number (60 seconds at most, and never past the lock's own end): a second run after it answers "lost", and the model keeps the number for good. The random token (a collision of 128 bits), the poll interval of a waiting `Lock` (real time: the wait is the context's, and what the lock lasts is judged on the app's clock by the Store), a ttl given to `Extend` other than the one the lock was taken with (the model extends by `Ttl`; any positive ttl is the same step with another end), a `Release` or an `Add` that fails because the Store is down (an error, not a held lock, so no lock is taken or removed: `TestAStoreFailureIsReturnedWrappedAndNeverTakenForAMiss`), a crash of Postgres that empties its UNLOGGED table (ADR 0105 says what it costs), and clocks that differ between instances (a skew moves a lease's end by the skew).

## Configurations

| File | Expect | Tier | What it checks |
|---|---|---|---|
| `CacheLock.cfg` | ok | quick | three instances, a ttl of two units, a clock to three, so an `Extend` moves a live end and a holder can outlive its ttl, with a lost reply on any `Add` or `Release` (18,229 distinct states); plants `AddIsOneStep`, `ReleaseChecksOwner`, `ExtendChecksOwner`, `ExtendChecksLive`, `AddKnowsItsCall`, `DeleteKnowsItsCall` |
| `ForgottenRelease.cfg` | violation `NeverForgotten` | quick | the accepted race: another instance takes and releases the key between the two runs of a `DeleteIf`, whose holder then hears "lost" |
| `OverlapBeyondTtl.cfg` | violation `NoTwoWorking` | quick | the accepted race: a holder whose work outlasts its ttl overlaps the next one |

## Calibration

Each plant set to FALSE in `CacheLock.cfg` breaks a property, with the model's shortest run:

| Plant | The bug it brings back | Breaks | Run |
|---|---|---|---|
| `AddIsOneStep` | a read of the key, then a write that does not look again | `Safe` | two instances read a free key, both write it, and both are inside their leases (5 steps) |
| `ReleaseChecksOwner` | `Delete` instead of `DeleteIf` | `LostIsReported` (and `Safe` a step later) | a holder whose ttl ended removes the lock of the instance that took it after, and hears "ok" (6 steps) |
| `ExtendChecksOwner` | `ExtendIf` that moves whatever live entry the key holds (the code reads the key and writes it back with a new ttl) | `Safe` | instance 1's ttl ends, instance 2 takes the lock, instance 1's `Extend` answers "ok" and both are inside their leases (6 steps) |
| `AddKnowsItsCall` | an `Add` run again is taken for another caller's | `NoOrphan` | the first run takes the key and its reply is lost, and the second finds it held and answers that another has it (2 steps) |
| `DeleteKnowsItsCall` | a `DeleteIf` run again looks only at the key | `ReleaseIsAnswered` | the first run removes the lock and its reply is lost, and the second finds no lock and answers "lost" (3 steps) |
| `ExtendChecksLive` | `ExtendIf` that moves an entry holding the token after its end | `ExtendIsReported` | instance 1's ttl ends with no one taking the key, and its `Extend` brings the entry back and answers "ok" though its lease had lapsed (5 steps) |

`OverlapBeyondTtl.cfg` is the accepted race: nothing in a Store can stop a holder that keeps working after its ttl, so `Release` and `Extend` report `ErrLockLost` and the guide says to give a ttl longer than the longest the work can take, or to call `Extend` before it ends.

## Conformance

`cachetest.TestLock` plays the model's runs through `Cache.TryLock`, `Lock.Extend` and `Lock.Release` against a Store: three instances racing for a lock for 40 rounds on a moving clock, the last holder extending at random, with at most one inside its lease; a holder whose ttl ended releasing and extending after another took the lock; an `Extend` after the ttl that must not bring the lock back; `ErrLockLost` for a lock that ended; a waiting `Lock`; and three instances racing one `Remember` with `Exclusive`. It is run by `TestTheMemoryStoreHoldsTheLockSpec` (`bites/cache`), `TestTheStoreHoldsTheLockSpec` (`modules/pg/cache`, needs `BITES_PG_URL`) and `TestTheStoreHoldsTheLockSpec` (`modules/redis/cache`, needs `BITES_REDIS_URL`). The second run of a call is `redis/cache`'s alone, held by `TestAnAddWhoseReplyWasLostAndWasSentAgainStillSaysItTookTheKey`, `TestADeleteIfWhoseReplyWasLostAndWasSentAgainStillSaysItRemovedTheEntry` and `TestALockTakenAndReleasedThroughLostRepliesIsHeldOnceAndFreedOnce` (`modules/redis/cache`, needs `BITES_REDIS_URL`), over a connection that loses the reply of a script the server ran. `mutations.json` has a mutation of the code for each plant, in `lock.go` and in each store (15 in all): `Add` that does not look at the live entry, a release that does not compare the token, an extend that does not compare the token (in `lock.go` a read and a write back, in each store the comparison taken out), and an extend that does not look at the entry's end (in each store; `lock.go` cannot express it through the Store).

## How to run it

```sh
cd specs && go test -run Configuration .
cd specs && BITES_PG_URL=postgres://postgres:pg@127.0.0.1:55433/postgres BITES_REDIS_URL=redis://127.0.0.1:56379/0 go run ./cmd/mutate cache-lock
```
