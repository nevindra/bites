# The lease of a sqlite/jobs job

**SqliteLease.tla models one job of `modules/sqlite/jobs` taken by successive runs under a lease, in one process or in two sharing the file, the handler's own transaction fenced with `Job.Fence` or completed with `Job.Complete`, and the writes that end an attempt guarded by the claim ([ADR 0095](../../docs/adr/0095-a-job-queue-in-postgres-is-a-module-whose-jobs-are-claimed-under-a-lease-and-delivered-at-least-once.md), [ADR 0122](../../docs/adr/0122-sqlite-is-a-module-of-its-own-with-pgs-shape-over-database-sql-and-modernc.md), [ADR 0096](../../docs/adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)).**

Last verified against the code: fbadf2d (2026-12-23)

Read again for the change of 2026-12-23 (issue #206). `Queue.rescue` leaves out the jobs the process's own running Worker holds, read under the write lock, so a machine's clock set forward (a step that is an early `Expire` here) no longer takes a job back from beside its own handler; a job held by no Worker, or by another process, is taken back as before. That removes behaviours of `Rescue` and adds none, and the lease the process counts on keeps the clock's monotonic reading, which the model does not read. So the model is unchanged; `TestAJobIsNotTakenBackFromItsOwnProcessWhenTheClockIsSetForwardWhileItRuns` and `TestARescueBesideTheWorkerLeavesTheJobsItsProcessRuns` in `modules/sqlite/jobs/lease_test.go` hold the rule. In the same issue `Queue.claim` counts a kind as limited per key in every queue, which only takes jobs out of `Claim`, and the Worker's claim runs under its life's context, so a stop cuts it off: `Claim` is a transaction that commits or takes nothing, as it was. `Queue.Work` puts back, with `qRelease`, a job it attempted before in the same call and a claim handed it again: a `Claim` followed by a `RecordSnooze`.

Read again for the change of 2026-12-23 (issue #204): `Queue.attempt` replaces an error of the handler that panics when it is read with one that can be read, which still holds its `Fail` or `Snooze`, before `Queue.record` sees it, `record` asks for the back-off through a call that recovers a panic, and `Job.Fail` reads its cause the same way. A run that ended the process before (a `Crash(r)`) is now a `RecordError(r)`; the statements, their order and their guards are the same, so the model is unchanged.

Read again after `gofmt` alignment of `modules/sqlite/jobs/jobs.go` and commit `8f08497` (indexed `List` queries): the lease, claim, fence, complete, retry, fail and cancel statements did not change, so the model is unchanged.

Read again for the change of 2026-12-15 (issue #50). `Queue.record` runs its statement in a `sqlite.WithTx` and reads the clock once it holds the write lock, so `finished_at` and the back-off's `run_at` count from after the wait, where they counted from before it; neither is a lease, and the model has no run time. The write is still one statement under the lock, so `RecordDone`, `RecordError` and `RecordSnooze` are still one step each. It also replaces `Outcome.Err` for a `Snooze` after a committed `Job.Complete` and for a snooze whose write failed, which the model does not read. So the model is unchanged; `TestAnAttemptRecordedAfterAWaitForTheWriteLockIsTimedFromWhenItGotIt` in `modules/sqlite/jobs/service_internal_test.go` holds the times.

Read again for the working-tree change of 2026-12-15 (issue #46). `sqlite/jobs` declares its statements once per `sqlite.Database`, on the database its Queue was made on, so each is named `c.st.qName` where it was `st.qName`. No statement's SQL and no transaction changed, so the model is unchanged. In the same change (issue #49) the pool's writes take turns on one writer connection: that orders the writers of one process, which SQLite's write lock did already, and the model's statements stay atomic. The mutations of `jobs.go` were moved with the code and each still fails its test.

Read again for the working-tree change of 2026-12-13 (issue #40). `Queue.claim` reads the clock for the lease inside its transaction, and `runner.beat` runs `qHeartbeat` in a `sqlite.WithTx` and reads it there, where both read it before they waited for the write lock, which shortened the lease by the wait (up to the busy timeout, so a claim could commit a lease already run out). `runner.beat`, when it fails, judges each lease on the clock read after the failure. The model gained the plants `ClaimReadsClockUnderLock`, `BeatReadsClockUnderLock` and `BeatReadsClockAfter`, the actions `BeatSend` and `BeatFail`, and the properties `AWrittenLeaseHolds` and `AFailedBeatCancelsALapsedRun`. In the same change `Queue.record` clears `Outcome.Snoozed`, `Released` and `Next` and empties `State` when it recorded nothing, which the model does not read.

Read again for the working-tree change of 2026-12-13 that types the handler's transaction: `Job.Fence` and `Job.Complete` take a `sqlite.Tx` where they took a `*sql.Tx`, and every `*sql.Tx` is one. The statements they run and the claim they check did not change, so the model is unchanged.

Read again for the working-tree change of 2026-12-06 that adds `Queue.PauseOf` and makes `Pause` replace a reason. `jobs.go` gained `qPauseOf`, `qPause` became an upsert run after it, and `qCounts` reads `OldestDue`; the claim, the heartbeat, the rescue, the writes that end an attempt and `Cancel` did not change, so the model is unchanged.

Verified against the working-tree change of 2026-12-06: in `jobs.go` only `qPause` (it returns whether it paused) and `qCounts` (the due jobs) changed, neither of which the model reads, so the model is unchanged. The times stay on the Queue's clock: sqlite/jobs runs on one file of one machine, whose processes share its clock.

Read again for `Queue.Run` ([ADR 0079](../../docs/adr/0079-services-start-after-the-app-binds-and-stop-in-reverse-around-shutdown.md)): it logs once that a Queue was given to `app.Manage` without its Worker and then waits for its context. It reads and writes no row and claims nothing, so the model is unchanged.

Sources: `modules/sqlite/jobs/jobs.go`, `modules/sqlite/jobs/service.go` (Queue.claim, Queue.record, Queue.rescue, runner.beat), `modules/sqlite/jobs/kind.go` (Job.Fence, Job.Complete), `modules/sqlite/jobs/admin.go` (Queue.Cancel)

`jobs.go` is named whole: its statements (`qClaim`, `qComplete`, `qRetry`, `qFail`, `qRelease`, `qFence`, `qCompleteIn`, `qHeartbeat`, `qRescue`, `qCancel`) are package-level declarations, not a function.

## The protocol, read from the code

- **One write lock.** SQLite has no row lock. Every read-write transaction of the pool begins `IMMEDIATE` and holds the database's one write lock from `BEGIN` to its end (`modules/sqlite` `Pool.BeginTx`, `sqlite.Tx`; the DSN's `_txlock=immediate` in `Open`). A write of another connection waits for it, up to the pool's busy timeout, and then reads the newest committed row. A read never waits (WAL).
- **Claim** (`Queue.claim`): `qDue` reads, outside the lock, whether a job is due; `sqlite.WithTx` then reads the clock and runs `qClaim`, which counts the attempt and writes a new claim token and a lease counted from that reading, and commits. Nothing writes between its `BEGIN` and `COMMIT`.
- **Heartbeat** (`runner.beat`): `qHeartbeat`, in a `sqlite.WithTx` that reads the clock once it holds the write lock, extends the lease of each running row that still carries its claim, so it waits for any open transaction, the run's own included. One that fails (the lock held past a third of the lease) cancels the runs whose lease has run out by then.
- **Rescue** (`Queue.rescue`): `qExpired` reads whether a lease ran out, then `qRescue` makes each such running job available, or failed on its last attempt. It leaves out the jobs the process's own running Worker holds (`Queue.holding`). It waits for the lock; it does not pass over a held row as pg/jobs' `SKIP LOCKED` does.
- **Fence** (`Job.Fence`): `qFence`, a write that changes nothing, `WHERE id AND claim AND state = 'running'`, in the handler's transaction; no row is `ErrLost`, and the transaction stays open, holding the lock, until the handler rolls it back.
- **Complete** (`Job.Complete`): `qCompleteIn` sets `completed` under the same condition and keeps the claim, so `qComplete` of the record still matches it.
- **Record** (`Queue.record`): `qComplete` (`WHERE id AND claim`), `qRetry`, `qFail`, `qRelease` (`WHERE id AND claim AND state = 'running'`), each in a `sqlite.WithTx` that reads the clock once it holds the write lock, retried while it waits for it.
- **Cancel** (`Queue.Cancel`): `qCancel`, `WHERE id AND state IN ('available', 'running')`, a write, so it waits for a handler's transaction.

## What it models

One job's row (`state`, `attempt`, `claim`, whether its lease has run out), the write lock (`writer`: the run whose transaction holds it) and up to `MaxRuns` runs, each one claim, from either process. Each action names the function it stands for:

| Action | Code |
|---|---|
| `Claim` | `Queue.claim`: `qClaim` in its `IMMEDIATE` transaction, one step, while the lock is free |
| `Heartbeat(r)` | `runner.beat`: `qHeartbeat`, while the lock is free |
| `Expire` | time passing with no heartbeat: a slow handler, a transaction held past the heartbeat's wait, a dead process |
| `BeatSend(r)`, `BeatFail` | `runner.beat` whose statement fails: sent, then judged after any other steps, cancelling the runs whose lease ran out |
| `Rescue` | `Queue.rescue` of either process: `qRescue`, while the lock is free |
| `BeginTx(r)` | the handler's `pool.BeginTx(ctx, nil)`, `IMMEDIATE`, and its write: takes the lock |
| `Fence(r)` | `Job.Fence`: `qFence` under the claim |
| `Complete(r)` | `Job.Complete`: `qCompleteIn` under the claim |
| `Commit(r)` | the handler's commit: its write lands, the lock is free |
| `Cancel` | `Queue.Cancel`: `qCancel`, while the lock is free |
| `RecordDone(r)`, `RecordError(r)`, `RecordSnooze(r)` | `Queue.record` with `qComplete`, `qRetry` or `qFail`, `qRelease`; a lost run rolls its transaction back first |
| `Crash(r)` | the process dies: its transaction rolls back, freeing the lock, and nothing is recorded |

The properties are pg/jobs' (`specs/pgjobs-lease`), `NoStaleWrite`, `EndedOnlyByItsRun`, `EffectOnce` (with `Job.Complete`), `AttemptsBounded`, `CompletedStaysCompleted` and `AFailedBeatCancelsALapsedRun`, and one of its own, `AWrittenLeaseHolds`: a claim or a heartbeat never commits a lease already run out. `TypeOK` also holds that the lock is held by exactly the run whose transaction is open.

## What changes against pgjobs-lease, and why

- **`FenceLocks` is not a plant here.** In pg/jobs the fence's `FOR KEY SHARE` is what keeps the rescue off a fenced row. Here the handler's transaction holds the database's write lock from its `BEGIN IMMEDIATE`, before the fence runs, so turning `qFence` into a plain `SELECT` takes nothing out: the rescue still waits for the transaction. Checked by hand on 2026-12-06, not kept as a test: with `qFence` edited to `SELECT 1 FROM bites_jobs WHERE id = $1 AND claim = $2 AND state = 'running'`, a test in this folder played pg/jobs' `FenceLocks` run with the rig's steps (`Claim`, `BeginTx`, `Fence`, `Expire`, then the rescue's `Work` on a goroutine, then `Commit`): the rescue had not returned a second after it started, the row still running under the run's claim, and once the fenced write had committed it took the job back. To repeat it, make that edit and play those steps. In a transaction begun deferred (not the pool's), a `SELECT` fence followed by the handler's write would still be safe by SQLite's documented rule that a transaction whose snapshot is older than the last commit cannot write (`SQLITE_BUSY_SNAPSHOT`); that rule is SQLite's and was not probed here. The guard is the fence's check, which is the plant `FenceChecksClaim`.
- **`CancelWaits` is not a plant here.** `qCancel` is a write and waits for the handler's transaction by SQLite's one lock; no statement of sqlite/jobs can be changed to stop it waiting. What `qCancel` itself guards is its state check, the plant `CancelOnlyUnfinished`.
- **The lock is the database's.** While a handler's transaction is open no claim, rescue, heartbeat, Cancel, record or other transaction runs, of either process; the model's writes are enabled only while `writer = None`.

- **A lease is written after a wait.** Every write waits for the database's one lock, so a claim or a heartbeat that counted its lease from a reading of before the wait would commit it shortened by the wait, or run out. The model's `Claim` and `Heartbeat` write a lease that holds when the clock is read under the lock, and either when it is not. pg/jobs waits less often (its claim, for a transaction that holds the queue's row or for the limit's lock) and takes the database's time when it writes the row, its plant `ClaimLeasesAfterWait`; its heartbeat waits for no row.

## What it leaves out

Several jobs, queues, priorities and the claim's batch (the claim of one job does not depend on another's); `Retry` and the prune; the run's ctx, which `Cancel` and a heartbeat that finds the job gone cancel with `ErrLost` (the run's next `Fence` or `Complete` finds the job gone either way) and a failed heartbeat cancels for a run it judges lapsed (only whether that judgement was right is modelled); a transaction that rolls back after `Complete` (the row is as before, the same as a `Crash` without the run's end); the release at shutdown (a `RecordSnooze` with the attempt given back is the same write); the wait for the lock running past the busy timeout (a write that gives up changes nothing: a `Cancel` returns `sqlite.ErrContention`, a record or heartbeat is tried again or left to the lease, as a `Crash`); unique keys and periodic jobs; the back-off and the run time (since 2026-12-06 a rescued job waits 2^(attempt-1) - 1 seconds, at most an hour, so the first rescue is still due at once and the configurations of at most 2 attempts are unchanged; the spec run is not repeated for it). Time is two values, a lease that holds and one that ran out. A statement is atomic in SQLite, so a crash inside one is not modelled.

## Configurations

| File | Expect | Tier | What it checks |
|---|---|---|---|
| `SqliteLease.cfg` | ok | quick | a handler that completes with `Job.Complete`: every property; plants `GuardClaim`, `FenceChecksClaim`, `CancelOnlyUnfinished`, `ClaimReadsClockUnderLock`, `BeatReadsClockUnderLock`, `BeatReadsClockAfter`; 2,178 distinct states |
| `Fenced.cfg` | ok | quick | a handler that fences with `Job.Fence`; plants `GuardClaim`, `FenceChecksClaim`; 6,504 distinct states |
| `AtLeastOnce.cfg` | violation `EffectOnce` | quick | the race ADR 0095 accepts: a fenced handler whose write committed is run again when its attempt was not recorded in time |

Each is checked in under a second.

## Calibration

- `AtLeastOnce.cfg` fails on the known race: claim, begin, fence, commit, the lease runs out, the rescue takes the job back before the attempt is recorded, a second run writes again.
- `GuardClaim = FALSE` (the writes that end an attempt check the state but not the claim) fails `EndedOnlyByItsRun`: the lease runs out, the rescue takes the job back, a second run claims it, and the first run's error ends the second run's attempt.
- `FenceChecksClaim = FALSE` (`Fence` and `Complete` find the row whatever it carries) fails `NoStaleWrite`: the job is cancelled, the handler begins, completes or fences, and its write commits.
- `CancelOnlyUnfinished = FALSE` (`Cancel` with no state check) fails `CompletedStaysCompleted`: the handler completes the job in its transaction and commits, and a Cancel then makes it cancelled.
- `ClaimReadsClockUnderLock = FALSE` (the lease counted from the clock read before the wait for the lock) fails `AWrittenLeaseHolds` at the claim.
- `BeatReadsClockUnderLock = FALSE` (the same for the heartbeat) fails `AWrittenLeaseHolds`: a claim, the lease runs out, the heartbeat waits and writes a lease that has run out already.
- `BeatReadsClockAfter = FALSE` (a failed heartbeat judges each lease on the clock of before the statement) fails `AFailedBeatCancelsALapsedRun`.

Each plant has a mutation of the code in `mutations.json`. The conformance test fails on each but the two of the heartbeat, whose tests are `TestAHeartbeatThatWaitedForTheWriteLockLeasesFromTheTimeItGotIt` and `TestAFailedHeartbeatCancelsAJobWhoseLeaseRanOutWhileTheStatementWaited` in `modules/sqlite/jobs/service_internal_test.go`.

## Conformance

`conform_test.go` drives the real queue on a SQLite file in `t.TempDir()` (no server, no variable) through each planted run above and through 24 seeded random orders, records the row after each step (`state`, `attempt`, `claim` as the run's number, `effects`, and `expired` while the job runs, read with `Queue.Get` and the table), and checks the recording with `tlz conform` against the configuration with its plants TRUE. It uses only what sqlite/jobs exports: `Queue.Work` on a goroutine per run, a handler held on a channel whose transaction is `pool.BeginTx(ctx, nil)`, `Options.Clock` advanced past the lease, and a second `Queue` with no kinds on a second pool opened on the same file, as the other process, whose `Work` takes back expired leases and claims nothing. `Work` sends no heartbeat, so `Heartbeat`, `BeatSend` and `BeatFail` are not driven here: the planted runs that need them are skipped, and the module's tests hold them. In the planted run of `ClaimReadsClockUnderLock` each claim waits for the write lock, held by the other pool, while the clock passes two leases. The seeded orders take a write of another connection only while no handler's transaction is open, as the model does. Where the model's run for a planted bug goes on and the code refuses (a `Fence` or `Complete` that returns `ErrLost`, a `Cancel` that returns `ErrFinished`), the test records what the code did, as an application's handler would: the run rolls back and returns its error, and the Cancel changed nothing.

## How to run it

```sh
curl -fsSL https://raw.githubusercontent.com/nevindra/tlz/main/install.sh | sh  # once: tlz
cd specs && go test -run Configuration .                  # the model, its plants and calibration
cd specs && go test ./sqlitejobs-lease                    # conformance against a SQLite file
cd specs && go run ./cmd/mutate sqlitejobs-lease          # each mutation must fail the test
```
