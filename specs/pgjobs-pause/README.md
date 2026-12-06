# A pause of a pgjobs queue

**QueuePause.tla models a `Queue.Pause` of a queue racing the claim statements of every instance, under READ COMMITTED, so that once Pause has returned no claim of the queue commits a job ([ADR 0095](../../docs/adr/0095-a-job-queue-in-postgres-is-a-module-whose-jobs-are-claimed-under-a-lease-and-delivered-at-least-once.md), [ADR 0096](../../docs/adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)).**

Last verified against the code: 485e7ec (2026-12-06)

Verified against the working-tree change of the 2026-12-06 design review (the commit holding it does not exist yet; move the line above to it). The change: the rescue statement (`buildQueries`, `rescue`) sets `run_at` to the rescue time plus 2^(attempt-1) - 1 seconds, at most an hour, so a rescued job is available again but not due at once. The model is unchanged: it leaves out the rescue and the lease (a rescued job is available again, as at the start), and a later `run_at` only delays when a claim may take the job, never whether more than the limit run or whether a claim commits after `Pause`.

Read again for the readable API: `pgjobs.New(db)` and `NewWith(db, Options)` take the `pg.DB` that `Options.DB` was, the Queue keeps it as `c.db`, and the Worker is a Component whose `Run` does what the Service's `Start` and `Stop` did; the statements, their order and the claim, the fence, the record and the rescue are the same, so the model is unchanged.

The queue type was renamed from Client to Queue (and its Service to Worker); `Pause`, `queries.pause`, `Queue.claim` and version 2 of the migrations did not change.

Read again after `Options.Pool` became `Options.DB`, a field renamed and typed as an interface: `claim` and `Pause` run the same statements in the same order, so the model is unchanged.

Sources: `modules/pgjobs/pgjobs.go` (buildQueries), `modules/pgjobs/service.go` (Queue.claim), `modules/pgjobs/admin.go` (Queue.Pause)

## What it models

The queue's row in `<table>_queues` (whether it exists, whether `paused_at` is set) and two claim statements against one Pause. A claim statement is three steps, since Postgres runs it so: it takes its snapshot when it starts (`Start`), its sub-select reads the queue's row (`Decide`: `FOR SHARE` waits for a transaction that holds the row and then reads the row's newest committed version; a plain read sees the snapshot; no row reads as NULL, not paused), and it commits (`Finish`). Before its first claim a claimer makes the rows of its queues (`Ensure`: `INSERT ... ON CONFLICT DO NOTHING`, which waits for an uncommitted insert of the same row). `Queue.Pause` is `PauseBegin` (its upsert takes the row's lock, after every `FOR SHARE` held, or inserts the row) and `PauseCommit`.

The property is `NoClaimAfterPause`: a claim that commits a job after Pause has returned breaks it.

## What it leaves out

The jobs themselves (a claim that may take a job is the worst case), `Resume`, several Pauses at once, and the claims of other queues. The table of queues is taken as made: version 2 of `Queue.Migrations`, which the app applies at start, given the Queue and the pool, and the Queue's `Check` verifies ([ADR 0098](../../docs/adr/0098-a-schema-migration-is-a-numbered-set-the-core-describes-and-a-module-runs.md)). The claim's own snapshot rules are the ones Postgres documents for a locking clause under READ COMMITTED (the newest version of a row it waited for is re-read, "EvalPlanQual"); they are taken from Postgres, not modelled.

## Configurations

| File | Expect | Tier | What it checks |
|---|---|---|---|
| `QueuePause.cfg` | ok | quick | two claimers and one Pause; plants `ClaimLocksQueue` and `EnsureRows`; 122 distinct states |

## Calibration

- `ClaimLocksQueue = FALSE` (the claim reads the row without `FOR SHARE`) fails: a claimer takes its snapshot while the Pause holds the row, the Pause commits and returns, and the claim, which read the row as not paused, commits a job.
- `EnsureRows = FALSE` (no row is made before a claim) fails: the Pause inserts the queue's row while a claim's snapshot has none, and the claim reads NULL, not paused, after Pause has returned.

## Conformance

The steps happen inside SQL statements, where a test cannot stop the code, so each planted run is played with a transaction the test holds open: the Pause's own statement (`queries.pause`) uncommitted while `Queue.Work` claims beside it. `TestAClaimThatMeetsAPauseInFlightWaitsForItAndClaimsNothing` plays the run of `ClaimLocksQueue` and `TestAClaimOfAQueueWhoseRowAPauseIsMakingWaitsForThePause` that of `EnsureRows`, in `modules/pgjobs/pause_internal_test.go`; each asserts that the claim waits for the Pause and claims nothing once it commits. Each plant's mutation in `mutations.json` makes its test fail.

## How to run it

```sh
cd specs && go test -run Configuration .                         # the model and its plants
cd specs && BITES_PG_URL=postgres://... go run ./cmd/mutate pgjobs-pause
```
