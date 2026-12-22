# A session revoked while it is renewed

**SessionStoreRevoke.tla models a `Renew` of a session beside a `DeleteOwner` that revokes its owner, a `Save` that moves the old id to another owner and a `Touch`, on one Postgres table shared by instances, under READ COMMITTED, so that a session renewed while its owner is revoked does not survive, a revoked session is never renewed or loaded, and nothing brings a revoked one back but a `Save`, also in a store whose index of an owner's sessions can be lost ([ADR 0056](../../docs/adr/0056-a-session-is-sealed-in-a-cookie-and-changed-by-returning-its-cookie.md), [ADR 0082](../../docs/adr/0082-a-postgres-session-store-is-a-module.md), [ADR 0096](../../docs/adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)).**

Last verified against the code: bb3efea (2026-12-23)

Read again for commit `8f08497` (issue #182), which pipelines `Renew` and `DeleteOwner` through `Store.lockedExec` (`readPoolBatch` / `readTxBatch`). The statements still execute in sequence inside a READ COMMITTED transaction (advisory lock first, mutation second), so each statement takes its snapshot after the advisory lock is held; the model is unchanged and `mutations.json` covers both the pool and `Store.On(tx)` queries.

Verified against the working-tree change of 2026-12-15 (issue #38) that puts `Renew` and `DeleteOwner` under a per-owner advisory lock in a transaction. Before it, `DeleteOwner`'s `DELETE` took its snapshot while a `Renew` was uncommitted, waited for the old row's lock and never saw the new row, so the renewed session outlived the revocation; that is the run of `RenewLocks = FALSE`.

Read again on 2026-12-23 for `redis/session` under eviction: its `DeleteOwner` found the sessions only through the owner's set, and its `Load` compared no generation, so a revoke after the set was evicted answered `(0, nil)` and ended nothing. The model gained the loss of the index, `Load` and the generation. Its first runs let the raise fall between a `Renew`'s check and its write, which one script cannot do; that was a mistake of the model.

Sources: `modules/pg/session/session.go` (Store.renew, Store.lockedExec, readPoolBatch, readTxBatch, begin, Store.deleteOwner, Store.save, Store.touch, Store.Load), `modules/redis/session/session.go` (Store.Renew, Store.DeleteOwner, Store.Save, Store.Touch, Store.Load)

## What it models

Two ids, `old` (owned by `a` at the start) and `new`, and two owners. Each row is its owner or nothing; its data and expiry are not modelled, so a session that has expired is a row that is not there. The committed table is `row`, and `by` says which call wrote a row.

| Action | Code |
|---|---|
| `RenewRead`, `RenewLock` | `Store.renew` through `Store.locked`: one statement (`queries.lockRenew`) reads the old row's owner and then takes the advisory locks of it and of the new owner, in the order of the lock keys. The read happens before the wait, so the owner can be stale |
| `RenewCheck` | the next statement (`queries.renew`): it reads `old` `FOR SHARE`, waiting for an uncommitted delete of it, and inserts `new` only when it is live |
| `RenewCommit` | the commit, which releases the locks |
| `RevokeLock` | `Store.deleteOwner` through `Store.locked` (`queries.lockOwner`) |
| `RevokeStart`, `RevokeDelete`, `RevokeCommit` | `queries.delOwner`: the `DELETE` takes its snapshot as it starts, waits for the row locks of the rows in it, re-reads each, and commits |
| `Save` | `Store.save` of `old`, one statement: it waits for a row lock, and writes the row again when it is gone |
| `Touch` | `Store.touch` of either id, an `UPDATE` that never makes a row. In `redis/session` it also puts the id back in its owner's set |
| `Evict` | `redis/session` only: Redis drops an owner's set. The ids it named are in `unnamed` until a `Save`, `Renew` or `Touch` names them again |
| `Load` | `Store.Load` of either id. `redis/session` refuses a session of an older generation than its owner's (`dead`), which its `revoke` script raises in `RevokeStart` |

## What it leaves out

- The order in which a `Renew` takes two locks: the model takes both at once. The code takes them in the order of the lock keys, so two renewals never wait for each other in a circle.
- A second `DeleteOwner` and a second `Renew`: with the lock they take turns as two of the same kind.
- `Delete` and `Sweep`, which remove one row and need no lock.
- A transaction given to `Store.On` under REPEATABLE READ or SERIALIZABLE: `Renew` and `DeleteOwner` refuse it, and `TestOnARepeatableReadTransactionRenewAndDeleteOwnerAreRefused` in `modules/pg/session` holds that.
- A `Renew` with no owner, which is one statement with no lock, since no `DeleteOwner` finds its row.
- `redis/session` runs the same model through `redisBackend` in `conform_test.go` (atomic Lua scripts, so gated middle-step subtests skip while whole-call seeded orders and `Touch` after revoke run on two instances, and its generation guards are held by `mutations.json`).

## Configurations

| File | Expect | Tier | What it checks |
|---|---|---|---|
| `SessionStoreRevoke.cfg` | ok | quick | one `Renew`, `DeleteOwner`, `Save` and `Touch` and any `Load`, with no index lost; plants `RenewLocks`, `RevokeLocks`, `RenewChecksOld` and `TouchOnlyUpdates`; 4088 distinct states |
| `EvictedSet.cfg` | ok | quick | the same with an owner's set lost at any step; plants `RevokeRaisesAlways` and `LoadChecksGeneration`; 13413 distinct states |

The properties are `NoRenewedSurvivor` (a committed `DeleteOwner` leaves no row a `Renew` wrote for that owner, but `keep`), `NoRenewFromRevoked` (a `Renew` never commits a row made from a session a committed `DeleteOwner` ended) `RevokedStaysRevoked` (what a `DeleteOwner` ended stays ended until a `Save` writes it: gone, or of an older generation) and `NoRevokedIsLoaded` (no `Load` answers what a `DeleteOwner` ended).

## Calibration

- `RenewLocks = FALSE` fails `NoRenewedSurvivor`: the `DELETE` takes its snapshot while the `Renew` is uncommitted, waits for `old`, and `new` survives.
- `RevokeLocks = FALSE` fails the same way: the lock a `Renew` holds stops nothing if the `DeleteOwner` does not ask for it.
- `RenewChecksOld = FALSE` fails `NoRenewFromRevoked`: the revocation commits while the `Renew` waits for its lock, and it writes `new` anyway.
- `TouchOnlyUpdates = FALSE` (an upsert) fails `RevokedStaysRevoked`.
- `RevokeRaisesAlways = FALSE` (no raise when the set names nothing) fails `RevokedStaysRevoked` under `EvictedSet.cfg`.
- `LoadChecksGeneration = FALSE` fails `NoRevokedIsLoaded` under `EvictedSet.cfg`: the revoked session is still there to be read.

## Conformance

`conform_test.go` drives the real `Store` on two instances sharing a table. The steps inside one call happen inside SQL, where a test cannot stop the code, so the runs are played with transactions the test holds open: an uncommitted row under the new id stops a `Renew` between its check and its commit, and `Store.On` leaves a `DeleteOwner` uncommitted. What the table holds is recorded after each run of steps and checked with `tlz conform`. 30 seeded orders of the whole calls, two `Load`s among them, are checked the same way. On the Redis backend the set is deleted by the test where the model has `Evict`, and its runs are checked against `EvictedSet.cfg`. Each plant's mutation in `mutations.json` makes its test fail.

## How to run it

```sh
cd specs && go test -run Configuration .                         # the model and its plants
cd specs && BITES_PG_URL=postgres://... BITES_REDIS_URL=redis://... go test ./session-store-revoke
cd specs && BITES_PG_URL=postgres://... BITES_REDIS_URL=redis://... go run ./cmd/mutate session-store-revoke
```
