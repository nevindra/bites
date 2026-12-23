# A Set or a Forget against a Remember that is computing the same key

**CacheFill.tla models writers that commit and then `Set` or `Forget` a key, and runs of `Remember` on other instances computing that key through a Store they all share ([ADR 0105](../../docs/adr/0105-an-application-cache-and-atomic-locks-are-a-module-over-a-store-memory-postgres-or-redis.md), [ADR 0096](../../docs/adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)).**

Last verified against the code: fe014b4 (2026-12-23)

Written for [issue 199](https://github.com/nevindra/bites/issues/199), which replaced a note holding the writer's time, compared with the run's start, by a note holding a random token, and gave `Set` the note too. The commit that holds the code is the one that adds this folder.

Read again for the look at an unmanaged Store ([ADR 0079](../../docs/adr/0079-services-start-after-the-app-binds-and-stop-in-reverse-around-shutdown.md)): `Cache.Set` and `Cache.Forget` first ask, once in the life of the Cache, whether `app.Manage` was given the Store. The look reads and writes nothing in the Store and comes before `Cache.write`, so the model is unchanged.

Sources: `cache/cache.go` (Cache.Set, Cache.Forget, Cache.write, Cache.fill, Cache.keptAfterStore)

## What it models

A source of truth with a version, the value and the note the Store holds under the key, `Writers` that each commit once and then `Set` the new version or `Forget` the key, and `Fills` whose `Remember` computes the key once. A writer's steps are the commit, the note and the value's change; a run's are the read of the note, the read of the source, the store of the value, and the read of the note again with the `DeleteIf` it leads to. Each is one operation of the Store.

The property is `NoStaleFill`: once every writer and every run has finished, a value that a run put in the cache and that is still there is the current one. A value a `Set` put there is not judged: two writers that `Set` in another order than they committed leave the older one, which no note can tell, and the guide says to `Forget` for a key several writers change.

## What it leaves out

**The Memory store**, which takes no note: it counts the writes of the keys a run computes and stores the value in one step under its mutex, held by `TestASetMadeWhileARememberIsRunningIsNotOverwrittenByIt`, `TestAForgetOnAnInstanceWhoseClockIsBehindStillKeepsAFillInFlightOut` and the Forget tests of `cache/cache_test.go`.

**The writes of the same process**, which a `Cache` counts itself, so a run of its own stores nothing over its own `Set`: a shortcut that only removes values the note would remove, or keeps them out sooner.

**The note's life** (twice `ComputeTimeout`, plus a second, longer than a run that returns when its context ends), a function that ignores its context and runs past it, a Redis that evicts a note, a writer that fails or crashes between its commit and its note, and a Store call that fails (the run logs and keeps the value). The stale read between a run's store and its check is accepted: a reader can see the old value in that window.

## Configurations

| File | Expect | Tier | What it checks |
|---|---|---|---|
| `CacheFill.cfg` | ok | quick | two writers, each choosing `Set` or `Forget`, against two runs (69,397 distinct states); plants `NoteBeforeValue`, `SetLeavesNote`, `NoteReadFirst`, `CheckAfterStore`, `TokenIsNew` |

## Calibration

Each plant set to FALSE breaks `NoStaleFill`, with the model's shortest run:

| Plant | The bug it brings back | Run |
|---|---|---|
| `NoteBeforeValue` | the value is removed, then the note is written | a run reads no note and the old version, the writer commits and removes, the run stores and finds no note |
| `SetLeavesNote` | `Set` leaves no note | a run computes the old version, a writer commits and Sets, the run stores over it and finds nothing |
| `NoteReadFirst` | the run reads the note after it computed | it computes, the writer commits, notes and removes, the run reads the new note as the one it started with |
| `CheckAfterStore` | the run checks the note, then stores | the writer's note and removal come between the check and the store |
| `TokenIsNew` | a note that can repeat, such as an instant on a clock that does not move | a second writer's note equals the one the run read |

## Conformance

`conform_test.go` runs writers and `Remember`s on Caches of their own over one Store, a `Memory` behind a type the Cache does not know, and stops each before every operation on the note and the value, so it plays the model's planted runs and twenty seeded orders and holds what the Store then holds (the source's version, the value, whose note) to the model. `mutations.json` brings each plant back in `cache/cache.go`.

## How to run it

```sh
cd specs && go test -run Configuration . && go test ./cache-fill/
cd specs && go run ./cmd/mutate cache-fill
```
