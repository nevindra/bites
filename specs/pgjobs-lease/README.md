# The lease of a pg/jobs job

**JobLease.tla models one job of `modules/pg/jobs` taken by successive runs under a lease, the handler's own transaction fenced with `Job.Fence` or ended atomically with `Job.Complete` or `Job.Fail`, and the writes that end an attempt guarded by the claim ([ADR 0095](../../docs/adr/0095-a-job-queue-in-postgres-is-a-module-whose-jobs-are-claimed-under-a-lease-and-delivered-at-least-once.md), [ADR 0096](../../docs/adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)).**

Last verified against the code: fbadf2d (2026-12-23)

Read again for the change of 2026-12-23 (issue #206, the heartbeat and the lease). `runner.beat` locks the rows it extends `FOR NO KEY UPDATE SKIP LOCKED` where its `UPDATE` waited for them, so a row held by a completion, a failure or a Cancel not yet committed is passed over with its lease as it was; the model's `Heartbeat` gained that condition, where it extended a row whoever held it. The claim counts the lease from when it writes the row (`clock_timestamp()`) and not from when its statement began, since its select may wait for a transaction that holds the queue's row (`Pause`, `PauseOf`, `Resume`) for longer than the lease; the model gained the plant `ClaimLeasesAfterWait` and the property `AWrittenLeaseHolds`. In the same issue the claim of a queue that is no limited kind's own passes over a limited kind's jobs with a key, which only takes jobs out of `Claim`; and the Worker's rescue runs its batch to the end when the Worker stops, so the `OnFailed` of the jobs it failed is called, where the statement was cut off after Postgres may have run it: `Rescue` is the same step. `Queue.Work` puts back, with `queries.release`, a job it attempted before in the same call and a claim handed it again: a `Claim` followed by a `RecordSnooze`.

Read again for the change of 2026-12-23 (issue #204): `Queue.attempt` replaces an error of the handler that panics when it is read with one that can be read, which still holds its `Fail` or `Snooze`, before `Queue.record` sees it, `record` asks for the back-off through a call that recovers a panic, and `Job.Fail` reads its cause the same way. A run that ended the process before (a `Crash(r)`) is now a `RecordError(r)`; the statements, their order and their guards are the same, so the model is unchanged.

Read again for the change of 2026-12-23 (issue #202): the claim, the rescue and the prune take their rows as `id = ANY(ARRAY(SELECT ... LIMIT n FOR UPDATE SKIP LOCKED))` where they took them as `id IN (SELECT ...)`, and the claim's outer `state = 'available'` is gone. The select still locks each row and reads its state under the lock, and the `UPDATE` changes only the rows it locked, so for one job `Claim` and `Rescue` are the same steps and the model is unchanged. That a claim of n takes at most n jobs is not modelled (see What it leaves out): the old form broke it, and this model of one job could not show it.

Read again after `gofmt` alignment of `buildQueries` and commit `8f08497` (rescue index v4 and per-queue wake-up): the claim, fence, complete, retry, fail, snooze and cancel SQL statements are unchanged, so the model is unchanged and `mutations.json` follows the aligned `cancel:` line.

Read again for the working-tree change of 2026-12-16 (issue #54): added `Job.Fail(ctx, tx, err)` as the transactional counterpart to `Job.Complete(ctx, tx)`, and `Queue.Retry(ctx, q, id)` / `Queue.Cancel(ctx, q, id)` taking a `Querier`. `JobLease.tla` gained `FailInTx(r)`, the property `FailedStaysFailed`, and the plant `CompleteGuardsState` (`queries.complete` guards `AND state IN ('running', 'completed')` so a handler returning `nil` after a committed `Job.Fail` never overwrites `failed` with `completed`). `mutations.json` and `conform_test.go` hold `CompleteGuardsState` and the updated `GuardClaim` queries.

Read again for the change of 2026-12-15 (issue #50). `Queue.claim` reads `Options.Clock` for a limited claim after it holds the advisory lock, where it read it before the wait, which shortened the lease by the wait; with no `Options.Clock` the time was already the statement's. The model's `Claim` writes a lease that holds, which is now what the code does, and `Expire` may follow at any step, so no plant is added: `TestAClaimThatWaitedForTheLimitsLockLeasesFromTheTimeItGotIt` in `modules/pg/jobs/service_internal_test.go` holds it. `Queue.record` replaces `Outcome.Err` for a `Snooze` after a committed `Job.Complete` and for a snooze whose write failed; the statements and their guards are the same, and the model's `RecordSnooze` after a committed `Complete` already changes nothing, so the model is unchanged.

Read again for the working-tree change of 2026-12-13 (issue #40): `runner.beat`, when its statement fails, judges each lease on the clock read after the statement, where it used the one read before it, so a lease that ran out while the statement waited cancels the job at once. The model gained `BeatSend`, `BeatFail`, the plant `BeatReadsClockAfter` and the property `AFailedBeatCancelsALapsedRun`. In the same change `Queue.record` clears `Outcome.Snoozed`, `Released` and `Next` and empties `State` when it recorded nothing, which the model does not read (the statements and their guards are the same), and `runner.claimAll` claims again after a short claim of a limited kind, one more `Queue.claim`, which this model of one job takes at any step already.

Read again for the working-tree change of 2026-12-13 that types the handler's transaction: `Job.Fence` and `Job.Complete` take a `pg.Tx` where they took a `pgx.Tx`, and every `pgx.Tx` is one. The statements they run, the row lock and the claim they check did not change, so the model is unchanged.

Read again for the working-tree change of 2026-12-06 that adds `Queue.PauseOf` and makes `Pause` replace a reason. `buildQueries` gained `pauseOf` and `makeQueue`, and `pause`, `pauses` and `counts` changed (`counts` reads `OldestDue`); the claim, the heartbeat, the rescue, the writes that end an attempt, `Cancel` and `Job.Complete` did not change, so the model is unchanged.

Verified against the working-tree change of 2026-12-06 that reads job times on the database. Every statement that stamps or compares a job's time (the claim's lease and run time, the heartbeat, the rescue, the writes that end an attempt, `Cancel`, `Job.Complete`) takes it as `coalesce($n, statement_timestamp())`, NULL unless `Options.Clock` is given, so instances whose clocks differ agree on when a lease has run out; `retry`, `snooze` and `release` return the run time they wrote; the instance counts its own lease from its clock before the claim or heartbeat was sent, which ends no later than the one written. The model is unchanged: time is two values, a lease that holds and one that ran out, and `Expire` may happen at any step, so a rescue on a skewed clock (an early `Expire`) was already a behaviour of the model and breaks no property. Skew costs a duplicate run, which `AtLeastOnce.cfg` already shows, not a stale write. There is therefore no plant for it; the guard is held by `TestTimesAreReadOnTheDatabasesClockAndNotTheInstancesWhenNoClockIsGiven` in `modules/pg/jobs/service_test.go`, which puts the database's clock an hour ahead of the instance's and fails when `Queue.at` returns the instance's time. The conformance test drives `Options.Clock`, which the statements are still given.

Read again for the readable API: `pg/jobs.New(db)` and `NewWith(db, Options)` take the `pg.DB` that `Options.DB` was, the Queue keeps it as `c.db`, and the Worker is a Component whose `Run` does what the Service's `Start` and `Stop` did; the statements, their order and the claim, the fence, the record and the rescue are the same, so the model is unchanged.

The queue type was renamed from Client to Queue and a job id is the standard library uuid.UUID (the conformance test uses both); the statements, the claim, the fence and the record did not change.

Sources: `modules/pg/jobs/jobs.go` (buildQueries), `modules/pg/jobs/service.go` (Queue.claim, Queue.record, Queue.rescue, runner.beat), `modules/pg/jobs/kind.go` (Job.Fence, Job.Complete, Job.Fail), `modules/pg/jobs/admin.go` (Queue.Cancel)

## What it models

One job's row (`state`, `attempt`, `claim`, whether its lease has run out, which open transaction holds it) and up to `MaxRuns` runs, each one claim. Each action names the function it stands for:

| Action | Code |
|---|---|
| `Claim` | `Queue.claim`: the claim statement counts the attempt and writes a new token and lease |
| `Heartbeat(r)` | `runner.beat`: extends the lease of a row that still carries the run's claim; its `FOR NO KEY UPDATE SKIP LOCKED` goes on beside a fence's `FOR KEY SHARE` and passes over a row a completion or a failure not yet committed holds |
| `Expire` | time passing with no heartbeat: a slow handler, a lost connection, a dead instance |
| `BeatSend(r)`, `BeatFail` | `runner.beat` whose statement fails: sent, then judged after any other steps, cancelling the runs whose lease ran out |
| `Rescue` | `Queue.rescue`: an expired running job is available again, or failed on its last attempt; `FOR UPDATE SKIP LOCKED` passes over a held row |
| `BeginTx(r)`, `Commit(r)` | the handler's transaction and its write to the application's table |
| `Fence(r)` | `Job.Fence`: `SELECT ... FOR KEY SHARE` under the claim |
| `Complete(r)` | `Job.Complete`: the `completeIn` UPDATE in the handler's transaction |
| `FailInTx(r)` | `Job.Fail`: the `failIn` UPDATE in the handler's transaction |
| `Cancel` | `Queue.Cancel`: `queries.cancel`, whose sub-select locks the row `FOR UPDATE` and so waits for a fence, completion or failure not yet committed |
| `RecordDone(r)`, `RecordError(r)`, `RecordSnooze(r)` | `Queue.record` with `queries.complete`, `retry` or `fail`, `snooze`; an error or a snooze also after the handler's transaction committed |
| `Crash(r)` | the instance dies: its transaction rolls back and nothing is recorded |

The properties are the promises of ADR 0095: `NoStaleWrite` (a fenced write never lands from a run that no longer holds the job), `EndedOnlyByItsRun` (only the run whose claim the row carries ends an attempt), `EffectOnce` (with `Job.Complete` or `Job.Fail` the write lands once), `AttemptsBounded`, `CompletedStaysCompleted`, `FailedStaysFailed`, `AWrittenLeaseHolds` (a claim never commits a lease that has already run out) and `AFailedBeatCancelsALapsedRun`.

## What it leaves out

Several jobs, queues, priorities and the claim's batch (the claim of one job does not depend on another's), and so the claim's `LIMIT`: that a claim of n takes at most n jobs is held by `TestAClaimOfNTakesAtMostNJobsWhateverTheTablesStatisticsSay` and `TestAWorkerRunsNoMoreJobsAtOnceThanItsQueueHasWorkers` in `modules/pg/jobs`, on tables whose statistics say no job is available; that a heartbeat which passes over one held row extends the lease of the instance's other jobs, held by `TestATransactionThatHoldsOneRunningJobsRowDoesNotCostTheInstanceItsOtherJobs`; a claim on an `Options.Clock` that waits for a transaction holding the queue's row, whose lease counts from the clock read before the wait (a test's clock stands still unless the test moves it); `Retry` and the prune of the operator; the run's ctx, which `Cancel` cancels on its own instance and a failed heartbeat cancels for a run it judges lapsed (only whether that judgement was right is modelled) (the run's next `Fence` or `Complete` finds the job gone either way); a transaction that rolls back after `Complete` (the row is as before `Complete`, the same as a `Crash` of the transaction without the run's end); the release at shutdown (a `RecordSnooze` with the attempt given back is the same write); unique keys and periodic jobs; the back-off and the run time (a job is due as soon as it is available); since 2026-12-06 a rescued job waits a back-off of 2^(attempt-1) - 1 seconds, at most an hour, so the first rescue is still due at once and the configurations (at most 2 attempts) are unchanged, but the conformance test has no run past the second attempt and does not exercise the wait; the spec run is not repeated for it. Time is two values, a lease that holds and one that ran out. A crash that kills the database's session in the middle of a statement is not modelled: Postgres makes each statement atomic.

## Configurations

| File | Expect | Tier | What it checks |
|---|---|---|---|
| `JobLease.cfg` | ok | quick | a handler that ends with `Job.Complete` or `Job.Fail`: every property, `EffectOnce` and `FailedStaysFailed` included; plants `GuardClaim`, `CompleteGuardsState`, `BeatReadsClockAfter`, `ClaimLeasesAfterWait` |
| `Fenced.cfg` | ok | quick | a handler that fences with `Job.Fence`; plants `FenceLocks`, `GuardClaim` and `CancelWaits` |
| `AtLeastOnce.cfg` | violation `EffectOnce` | quick | the race ADR 0095 accepts: a fenced handler whose write committed is run again when its attempt was not recorded in time |

At `MaxRuns = 3`, `MaxAttempts = 2` the model has 3,230 distinct states with `Job.Complete` and 7,164 with `Job.Fence`, checked in under a second.

## Calibration

- `AtLeastOnce.cfg` fails on the known race: claim, the lease runs out, the handler fences, writes and commits, the rescue takes the job back before the attempt is recorded, a second run writes again.
- `FenceLocks = FALSE` (the fence only checks, as a `SELECT` without a lock would) fails `NoStaleWrite`: the handler fences, the lease runs out, the rescue takes the job back, the first run's write commits after.
- `CancelWaits = FALSE` (Cancel is one `UPDATE`, whose lock the fence's `FOR KEY SHARE` does not block) fails `NoStaleWrite`: the handler fences, Cancel cancels the job, the fenced write commits after Cancel returned. The risk review of 2026-12-03 found it in the code; it was the code's behaviour until then.
- `GuardClaim = FALSE` (the writes that end an attempt check the state but not the claim) fails `EndedOnlyByItsRun`: the lease runs out, a second run takes the job, and the first run's error ends the second run's attempt.
- `CompleteGuardsState = FALSE` (`queries.complete` drops `AND state IN ('running', 'completed')`) fails `FailedStaysFailed`: a handler commits `Job.Fail` in its transaction and returns `nil`, and `RecordDone` overwrites `failed` with `completed`.
- `BeatReadsClockAfter = FALSE` (a failed heartbeat judges each lease on the clock of before the statement) fails `AFailedBeatCancelsALapsedRun`: a claim, a heartbeat sent, the lease runs out while it waits, the statement fails and the run is not cancelled.
- `ClaimLeasesAfterWait = FALSE` (the claim counts the lease from the start of its statement) fails `AWrittenLeaseHolds` at the first claim: the statement waited longer than the lease.

Each plant has a mutation of the code in `mutations.json`, and the conformance test fails on each but two, whose tests are in `modules/pg/jobs/service_internal_test.go`: `BeatReadsClockAfter` (`TestAFailedHeartbeatCancelsAJobWhoseLeaseRanOutWhileTheStatementWaited`) and `ClaimLeasesAfterWait` (`TestAClaimThatWaitedLongerThanTheLeaseRunsItsJobUnderAWholeLease`).

## Conformance

`conform_test.go` drives the real queue on Postgres through each planted run above and through seeded random orders, records the row after each step (`state`, `attempt`, `claim` as the run's number, `effects`, and `expired` while the job runs), and checks the recording with `tlz conform` against the configuration with its plants TRUE. It uses only what pg/jobs exports: `Queue.Work` on a goroutine per run, a handler held on a channel, `Options.Clock` advanced past the lease, and a second `Queue` with no kinds registered, whose `Work` takes back expired leases and claims nothing. `Work` sends no heartbeat, so `Heartbeat` is checked by the model only, and a failed one (`BeatSend`, `BeatFail`) by the model and the module's test, which fails the statement and moves the clock inside it. A `Cancel` that waits for a transaction holding the row is left pending; the `Commit` or `Crash` that ends that transaction is recorded with only what the Cancel does not change (`attempt`, `effects`), since the Cancel runs before the row can be read, and the Cancel is recorded after it, as the model takes it. Where the model's run for a planted bug goes on and the code refuses (a `Fence` that returns `ErrLost`, a rescue that passes over a held row), the test records what the code did, as an application's handler would: the run returns its error.

## How to run it

```sh
curl -fsSL https://raw.githubusercontent.com/nevindra/tlz/main/install.sh | sh  # once: tlz
cd specs && go test -run Configuration .                  # the model, its plants and calibration
BITES_PG_URL=postgres://... go test ./pgjobs-lease        # conformance against Postgres
BITES_PG_URL=postgres://... go run ./cmd/mutate pgjobs-lease   # each mutation must fail the test
```
