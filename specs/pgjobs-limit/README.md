# The jobs of one limit key of pg/jobs

**KeyLimit.tla models the claims of several instances taking the jobs of one limit key, under READ COMMITTED, so that no more of them run at once than the kind's `MaxRunningPerKey` ([ADR 0095](../../docs/adr/0095-a-job-queue-in-postgres-is-a-module-whose-jobs-are-claimed-under-a-lease-and-delivered-at-least-once.md), [ADR 0096](../../docs/adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)).**

Last verified against the code: fbadf2d (2026-12-23)

Read again for the change of 2026-12-23 (issue #206, the heartbeat and the lease): `claimLimited` writes `attempted_at` and `lease_until` from `clock_timestamp()` and returns how much of the lease is left; the lock, what the claim counts and how it ranks did not change, so the model is unchanged.

Read again for the change of 2026-12-23 (issue #206, limits): `Queue.claim` takes a kind as limited in every queue it claims from, where it did only in the kind's own, so the jobs a kind left in the queue it moved from are claimed by `claimLimited` under that queue's lock too. A claim of a queue that is no limited kind's own runs the plain `claim` first, which does not take a limited kind's jobs with a key, and goes on to the lock and `claimLimited` when it took nothing. The claims of one queue that take jobs of the key are the model's as before, so the model is unchanged; `TestJobsLeftInTheOldQueueOfALimitedKindThatMovedKeepItsLimit` and `TestAQueueALimitedKindMovedFromTakesTheLocksOnlyForTheJobsLeftThere` in `modules/pg/jobs` hold the rule.

Read again for the change of 2026-12-23 (issue #202): the claim of a queue with no limited kind, the rescue and the prune changed from `id IN (SELECT ... LIMIT n ...)` to `id = ANY(ARRAY(SELECT ... LIMIT n ...))`. `claimLock` and `claimLimited`, which this model is of, did not change, so the model is unchanged. That a claim of n takes at most n jobs is not modelled here: the limit of this model is a key's, not the batch's.

Read again after `gofmt` alignment of `buildQueries` and commit `8f08497`: `claimLock` and `claimLimited` did not change, so the model is unchanged.

Read again for the change of 2026-12-15 (issue #50): `Queue.claim` reads `Options.Clock` for a limited claim after `claimLock`, in the same transaction, where it read it before. The lock, the statements, their order and what they count did not change, so the model is unchanged.

Read again for the working-tree change of 2026-12-13 (issue #40): `runner.claimAll` claims again, at once, after a claim that came short and took a job with a limit key, since one key can fill the prefix a claim ranks and hide other keys' jobs. It is one more `Queue.claim`, the same transaction, and the model's claimers claim at any step, so the model is unchanged.

Read again for the working-tree change of 2026-12-06 that adds `Queue.PauseOf` and makes `Pause` replace a reason. `buildQueries` gained `pauseOf` and `makeQueue`, and `pause`, `pauses` and `counts` changed; `claimLock`, `claimLimited` and the claim did not change, so the model is unchanged.

Verified against the working-tree change of 2026-12-06 that reads job times on the database. The claim statements take their time and lease as `coalesce($1, statement_timestamp())` and a lease in microseconds instead of two times of the instance's clock; the lock, the statements' order and what they count did not change, so the model is unchanged.

Read again for the readable API: `pg/jobs.New(db)` and `NewWith(db, Options)` take the `pg.DB` that `Options.DB` was, the Queue keeps it as `c.db`, and the Worker is a Component whose `Run` does what the Service's `Start` and `Stop` did; the statements, their order and the claim, the fence, the record and the rescue are the same, so the model is unchanged.

The word for the key is now "limit key" (`EnqueueOptions.LimitKey`, the column `limit_key`, renamed from the concurrency key) and the queue type is Queue, not Client; `Queue.claim` and its two statements are the same SQL under the new column name.

Read again after `Options.Pool` became `Options.DB`, a field renamed and typed as an interface: `claim` and `Pause` run the same statements in the same order, so the model is unchanged.

Sources: `modules/pg/jobs/jobs.go` (buildQueries), `modules/pg/jobs/service.go` (Queue.claim, Queue.limitedKinds, runner.claimAll, runner.claimOnce)

## What it models

The key's jobs (`available`, `running`, `done`, as committed, and which uncommitted claim has taken one) and two claiming transactions. A claim of a queue with a limited kind is a transaction of two statements (`Queue.claim`): `queries.claimLock` (`pg_advisory_xact_lock` on the table and queue), then `queries.claimLimited`, whose snapshot counts the key's running jobs (once, by a `GROUP BY`), leaves the key out when it is full, ranks its due jobs in a prefix of the claim's order, and whose `FOR UPDATE SKIP LOCKED` and outer `state = 'available'` pass over a job another claim has taken, committed or not. `First` and `Second` are the lock and the snapshot, in the order `SnapshotAfterLock` gives; `Take` takes up to the free places the snapshot counts; `Commit` makes them run and releases the lock; `End` ends a running job. The property is `AtMostLimitRunning`.

## What it leaves out

Other keys and kinds (their jobs pass through the same claims and do not count against this key), priorities and the order of a batch, the lease and the rescue (a rescued job is available again, as at the start), and the queue's pause. One key with jobs in two queues, as after its kind moved: `claimLock` names the queue, so two claims, one of each, do not wait for each other and may each count the key as free (the run `SerializeClaims = FALSE` shows); the lock's scope is a decision not taken. The column `limit_key` and the index of running keys are taken as made: version 3 of `Queue.Migrations`, which `pg/migrate.Run` applies before the app starts ([ADR 0098](../../docs/adr/0098-a-schema-migration-is-a-numbered-set-the-core-describes-and-a-module-runs.md)). `Take` takes any free place's worth of jobs; which ones the code takes is the ranking's, argued rather than modelled: a job's rank in a prefix of the claim's order is its rank among all the key's due jobs, since the rank follows the same order. In the code the ranking alone keeps two claims of the same rows apart (each ranks the job the other took, uncommitted, first, and `SKIP LOCKED` passes over it); the model's run without the lock happens in the code when a job of the key that ranks higher arrives, or a job is reordered, between the two snapshots, which is the run the conformance test plays.

The model counts rows, as the code does, and not handlers: a handler that goes on after its row stopped running (cancelled from another instance, completed with `Job.Complete`, taken back after its lease) frees its place early, a race ADR 0095 accepts under "The limit counts rows, not handlers".

## Configurations

| File | Expect | Tier | What it checks |
|---|---|---|---|
| `KeyLimit.cfg` | ok | quick | three jobs, two claimers, a limit of one; plants `SerializeClaims`; 1,829 distinct states |
| `LimitTwo.cfg` | ok | quick | a limit of two, so a batch takes two of the key at once; 2,059 distinct states |
| `LockInStatement.cfg` | violation `AtMostLimitRunning` | quick | the lock taken inside the claim statement, after its snapshot |

## Calibration

- `SerializeClaims = FALSE` (no lock) fails: two claims take their snapshots while neither has committed, each counts no running job of the key, and each takes one.
- `LockInStatement.cfg` fails with the lock in place: a claim that took its snapshot, then waited for the lock while another claim committed, still counts the key as free. This is why the lock is a statement of its own before the claim.

## Conformance

The steps are inside SQL statements, so the planted run is played with a transaction the test holds open: `TestAClaimThatWaitsForAnotherClaimOfTheQueueCountsTheJobsItTook` (`modules/pg/jobs/limit_internal_test.go`) takes the lock and claims alice's first job uncommitted, enqueues a second job of alice at a higher priority, then runs `Queue.claim`, and asserts that it waits and, once the first claim commits, takes no job of alice. Without the lock the second claim's snapshot sees no job of alice running and the new one ranked first, and it takes it: the count alone fails, without relying on how long the claim waited. `TestJobsOfOneKeyRunAtMostTheKindsLimitAtOnceAcrossInstances` runs two Services and records the most jobs of a key that ran at once. The mutation in `mutations.json` takes the lock out and makes the first test fail.

## How to run it

```sh
cd specs && go test -run Configuration .
cd specs && BITES_PG_URL=postgres://... go run ./cmd/mutate pgjobs-limit
```
