# A pause of a pg/jobs queue

**QueuePause.tla models a `Queue.Pause` of a queue racing the claim statements of every instance, under READ COMMITTED, so that once the Pause has committed (through the pool when it returns, through the caller's transaction when that commits) no claim of the queue commits a job ([ADR 0095](../../docs/adr/0095-a-job-queue-in-postgres-is-a-module-whose-jobs-are-claimed-under-a-lease-and-delivered-at-least-once.md), [ADR 0096](../../docs/adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)).**

Last verified against the code: fbadf2d (2026-12-23)

Read again for the change of 2026-12-23 (issue #206, the heartbeat and the lease): the claim writes its lease from `clock_timestamp()`, after any wait for the queue's row, where it counted it from before the wait. The sub-select that reads the pause `FOR SHARE` and the order of the statements did not change, so the model, which has no lease, is unchanged. In the same issue `Queue.claim` may run both claim statements for a queue, one after the other in transactions of their own; each reads the pause for itself.

Read again for the change of 2026-12-23 (issue #202): the claim takes its rows as `id = ANY(ARRAY(SELECT ... LIMIT n FOR UPDATE SKIP LOCKED))` where it took them as `id IN (SELECT ...)`. The select that reads the pause `FOR SHARE` is inside it as before and is run once, before any job is locked, so a claim still waits for a Pause under way and then takes nothing, and the model is unchanged.

Read again after `gofmt` alignment of `buildQueries` and commit `8f08497`: the pause, resume and claim statements did not change, so the model is unchanged.

Read again for the change of 2026-12-15 (issue #50): `Queue.claim` reads `Options.Clock` for a limited claim after `claimLock`, in the same transaction, where it read it before. The queue rows it makes, the sub-select that reads the pause `FOR SHARE` and the order of the statements did not change, so the model is unchanged.

Verified against the working-tree change of 2026-12-06 that adds `Queue.PauseOf` and makes `Pause` replace the reason of a queue paused already, keeping its time. `Pause` is now `PauseOf`'s statement, `SELECT ... FOR UPDATE` on the queue's row or, when there is none, `queries.makeQueue`'s insert, then the upsert `queries.pause`, in one transaction begun on its `Querier`; the first statement holds the row as the upsert did, before the claims' `FOR SHARE` and after those held, or inserts it, so `PauseBegin` is the same step and the model is unchanged (its comment names the new statements). A `PauseOf` in the caller's transaction holds the row as a Pause does; what it promises against another Pause is `pgjobs-pause-of`'s.

Verified against the working-tree change of 2026-12-06 that reads job times on the database. `Queue.Pause` and `Queue.Resume` now take a `Querier`, the pool or the caller's transaction, and `Pause` reports whether the queue was paused already, keeping that pause's time and reason (`queries.pause` is `ON CONFLICT ... DO UPDATE ... WHERE paused_at IS NULL RETURNING true`, which still locks the conflicting row). The model gained `PauseRollback`, and its promise is read from the Pause's commit rather than its return: through a transaction, Pause returns while its statement holds the row, the claims wait from then until the transaction ends, and none commits a job once it has committed. The configuration has 147 distinct states (122 before).

Read again for the readable API: `pg/jobs.New(db)` and `NewWith(db, Options)` take the `pg.DB` that `Options.DB` was, the Queue keeps it as `c.db`, and the Worker is a Component whose `Run` does what the Service's `Start` and `Stop` did; the statements, their order and the claim, the fence, the record and the rescue are the same, so the model is unchanged.

The queue type was renamed from Client to Queue (and its Service to Worker); `Pause`, `queries.pause`, `Queue.claim` and version 2 of the migrations did not change.

Read again after `Options.Pool` became `Options.DB`, a field renamed and typed as an interface: `claim` and `Pause` run the same statements in the same order, so the model is unchanged.

Sources: `modules/pg/jobs/jobs.go` (buildQueries), `modules/pg/jobs/service.go` (Queue.claim), `modules/pg/jobs/admin.go` (Queue.Pause, Queue.pauseOf)

## What it models

The queue's row in `<table>_queues` (whether it exists, whether `paused_at` is set) and two claim statements against one Pause. A claim statement is three steps, since Postgres runs it so: it takes its snapshot when it starts (`Start`), its sub-select reads the queue's row (`Decide`: `FOR SHARE` waits for a transaction that holds the row and then reads the row's newest committed version; a plain read sees the snapshot; no row reads as NULL, not paused), and it commits (`Finish`). Before its first claim a claimer makes the rows of its queues (`Ensure`: `INSERT ... ON CONFLICT DO NOTHING`, which waits for an uncommitted insert of the same row). `Queue.Pause` is `PauseBegin` (its first statement, `queries.pauseOf`, takes the row's lock `FOR UPDATE`, after every `FOR SHARE` held, or `queries.makeQueue` inserts the row) and `PauseCommit`.

`PauseRollback` is the caller's transaction rolling back: the row is as before, and a row the Pause was inserting is not made. The property is `NoClaimAfterPause`: a claim that commits a job after the Pause has committed breaks it.

## What it leaves out

The jobs themselves (a claim that may take a job is the worst case), `Resume`, several Pauses at once, and the claims of other queues. `Resume` in a transaction is the mirror of `PauseBegin`: its `UPDATE` holds the row, which a claim's `FOR SHARE` waits for, so no claim reads the queue as resumed before the Resume commits, and its wake-up goes through the same transaction (`Notifier.PublishTx`), which Postgres delivers at the commit. The table of queues is taken as made: version 2 of `Queue.Migrations`, which the app applies at start, given the Queue and the pool, and the Queue's `Check` verifies ([ADR 0098](../../docs/adr/0098-a-schema-migration-is-a-numbered-set-the-core-describes-and-a-module-runs.md)). The claim's own snapshot rules are the ones Postgres documents for a locking clause under READ COMMITTED (the newest version of a row it waited for is re-read, "EvalPlanQual"); they are taken from Postgres, not modelled.

## Configurations

| File | Expect | Tier | What it checks |
|---|---|---|---|
| `QueuePause.cfg` | ok | quick | two claimers and one Pause; plants `ClaimLocksQueue` and `EnsureRows`; 147 distinct states |

## Calibration

- `ClaimLocksQueue = FALSE` (the claim reads the row without `FOR SHARE`) fails: a claimer takes its snapshot while the Pause holds the row, the Pause commits and returns, and the claim, which read the row as not paused, commits a job.
- `EnsureRows = FALSE` (no row is made before a claim) fails: the Pause inserts the queue's row while a claim's snapshot has none, and the claim reads NULL, not paused, after the Pause has committed.

## Conformance

The steps happen inside SQL statements, where a test cannot stop the code, so each planted run is played with a transaction the test holds open: the Pause's own statements (`queries.pauseOf`, `queries.pause`) uncommitted while `Queue.Work` claims beside it. `TestAClaimThatMeetsAPauseInFlightWaitsForItAndClaimsNothing` plays the run of `ClaimLocksQueue` and `TestAClaimOfAQueueWhoseRowAPauseIsMakingWaitsForThePause` that of `EnsureRows`, in `modules/pg/jobs/pause_internal_test.go`; each asserts that the claim waits for the Pause and claims nothing once it commits. Each plant's mutation in `mutations.json` makes its test fail.

## How to run it

```sh
cd specs && go test -run Configuration .                         # the model and its plants
cd specs && BITES_PG_URL=postgres://... go run ./cmd/mutate pgjobs-pause
```
