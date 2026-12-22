# A decision on a pg/jobs queue's pause

**PauseOf.tla models a transaction of the caller's that reads a queue's pause with `Queue.PauseOf` and then resumes or pauses the queue on what it read, beside an operator's `Queue.Pause` through the pool, so that the caller's write never lands on a pause that is no longer the one it read, and an operator's Pause is never undone or relabelled by a decision taken before it ([ADR 0095](../../docs/adr/0095-a-job-queue-in-postgres-is-a-module-whose-jobs-are-claimed-under-a-lease-and-delivered-at-least-once.md), [ADR 0096](../../docs/adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)).**

Last verified against the code: fbadf2d (2026-12-23)

Read again for the change of 2026-12-23 (issue #206, the heartbeat and the lease): the claim and the heartbeat changed; `pauseOf`, `makeQueue`, `pause` and `resume` did not, so the model is unchanged. Nor did they when, in the same issue, the claim learned to pass over the keyed jobs of a limited kind.

Read again for the change of 2026-12-23 (issue #202): the claim, the rescue and the prune changed the form of their limited select; `pauseOf`, `makeQueue`, `pause` and `resume` did not change, so the model is unchanged.

Read again after `gofmt` alignment of `buildQueries` and commit `8f08497`: `pauseOf`, `pause` and `resume` did not change, so the model is unchanged.

Written against the working-tree change of 2026-12-06 that adds `Queue.PauseOf` and makes `Queue.Pause` replace the reason of a queue paused already (8b62d2a).

Sources: `modules/pg/jobs/jobs.go` (buildQueries), `modules/pg/jobs/admin.go` (Queue.PauseOf, Queue.pauseOf, Queue.Pause, Queue.Resume)

## The protocol, read from the code

- **`PauseOf`** (`Queue.pauseOf`) runs `queries.pauseOf`, `SELECT paused_at, reason ... FOR UPDATE`, which waits for the transaction that holds the queue's row and holds it until the caller's transaction ends. When the queue has no row (no instance has claimed it and none paused it), `queries.makeQueue` inserts it, `ON CONFLICT DO NOTHING`; the new row, not committed, makes every other insert of it and every lock on it wait. An insert that met a row committed after the statement's snapshot reads it again, `FOR UPDATE`.
- **`Pause`** is `pauseOf` and the upsert `queries.pause` in one transaction begun on its `Querier` (a savepoint in the caller's): it holds the row from its first statement, replaces the reason and keeps `paused_at` of a pause already there. **`Resume`** is one `UPDATE`, which holds the row too.
- **The app's rule** that the model plays (KNI-Gateway's): a probe resumes the queue only when the pause is its own, pauses it only when it is not paused, and leaves an operator's pause alone.

## What it models

The queue's row (whether it exists, `paused_at`, the reason: none, the probe's `auto`, the operator's `op`), who holds it, one probe transaction and one operator's Pause. The probe is `ProbeRead` (`PauseOf`), `ProbeWrite` (its Pause or Resume, which holds the row) and `ProbeCommit`; the operator's Pause is `OpBegin` (its first statement holds the row, or inserts it) and `OpCommit`. Every start of the row is checked: none, not paused, paused by the probe, paused by the operator.

- `NoDecisionOnAStaleRead`: the probe's write commits only while the row is what its `PauseOf` read.
- `OperatorPauseHolds`: once both have committed, the queue is paused with the operator's reason.

## What it leaves out

The claims (their `FOR SHARE` waits for `PauseOf`'s lock as for a Pause's, which `pgjobs-pause` models), a second probe (two probes that both read "not paused" serialize on the row, and two Pauses with one reason are one), and a probe through the pool (its lock ends with the statement, and the reference says so). A rollback leaves the row as it was and lets it go, as a commit of a write of nothing does. Under REPEATABLE READ the second transaction to hold the row fails with a serialization error instead of reading the new row; that is Postgres's, not modelled.

## Configurations

| File | Expect | Tier | What it checks |
|---|---|---|---|
| `PauseOf.cfg` | ok | quick | one probe and one operator's Pause from each start of the row; plants `PauseOfLocks` and `PauseOfMakesRow`; 28 distinct states |

## Calibration

- `PauseOfLocks = FALSE` (`PauseOf` reads the row without `FOR UPDATE`) fails `NoDecisionOnAStaleRead`: the probe reads its own pause, the operator's Pause commits, and the probe's Resume takes the operator's pause away.
- `PauseOfMakesRow = FALSE` (a queue with no row gets none from `PauseOf`) fails `NoDecisionOnAStaleRead`: the probe reads "not paused" and holds nothing, the operator's Pause inserts the row and commits, and the probe's Pause replaces the operator's reason with its own.

## Conformance

As in `pgjobs-pause`, the steps are inside SQL statements, so each planted run is played with a transaction the test holds open: the probe's `PauseOf` in it, the operator's `Pause` through the pool on a goroutine, which must not return before the probe's write and commit, and must leave the queue paused with its reason. `TestAPauseOfInATransactionHoldsOffAConcurrentPauseUntilCommit` plays the run of `PauseOfLocks` (the probe resumes its own pause) and `TestAPauseOfAQueueWithNoRowYetHoldsOffAConcurrentPauseUntilCommit` that of `PauseOfMakesRow` (the probe pauses a queue with no row), in `modules/pg/jobs/pause_test.go`. Each plant's mutation in `mutations.json` makes its test fail.

## How to run it

```sh
cd specs && go test -run Configuration .                         # the model and its plants
cd specs && BITES_PG_URL=postgres://... go run ./cmd/mutate pgjobs-pause-of
```
