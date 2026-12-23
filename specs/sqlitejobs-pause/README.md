# A pause of a sqlite/jobs queue

**SqlitePause.tla models `Queue.Pause` and `Queue.Resume` of a queue racing the claims of every process on the SQLite file, so that once Pause has returned no claim of the queue commits a job until Resume ([ADR 0095](../../docs/adr/0095-a-job-queue-in-postgres-is-a-module-whose-jobs-are-claimed-under-a-lease-and-delivered-at-least-once.md), [ADR 0122](../../docs/adr/0122-sqlite-is-a-module-of-its-own-with-pgs-shape-over-database-sql-and-modernc.md), [ADR 0096](../../docs/adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)).**

Last verified against the code: fbadf2d (2026-12-23)

Read again for the change of 2026-12-23 (issue #206, the heartbeat and the lease): `Queue.claim` returns the end of its lease with the clock's monotonic reading, and `qRescue` leaves out the jobs its own process holds. `qDue`, `qClaim`'s reading of `paused_at`, `qPause` and `qResume` did not change, so the model is unchanged. In the same issue `Queue.claim` gives `qClaim` every kind limited per key and not only the queue's own, which the pause does not read, and a stop of the Worker cuts off a claim that waits for the write lock, which then took nothing. A wake-up now names its queue and `runner.claimAll` claims from the queues woken; which queue a claim is of is a choice the model already leaves free.

Read again after `gofmt` alignment of `modules/sqlite/jobs/jobs.go` and commit `8f08497`: the pause, resume and claim statements did not change, so the model is unchanged.

Read again for the working-tree change of 2026-12-15 (issue #46). `sqlite/jobs` declares its statements once per `sqlite.Database`, on the database its Queue was made on, so each is named `c.st.qName` where it was `st.qName`. No statement's SQL and no transaction changed, so the model is unchanged. In the same change (issue #49) the pool's writes take turns on one writer connection: that orders the writers of one process, which SQLite's write lock did already, and the model's statements stay atomic.

Read again for the working-tree change of 2026-12-13 (issue #40): `Queue.claim` reads the clock for the lease inside its transaction. `qDue`, the transaction and `qClaim`'s reading of `paused_at` are the same, so the model is unchanged.

Verified against the working-tree change of 2026-12-06 that adds `Queue.PauseOf` and makes `Pause` replace the reason of a queue paused already, keeping its time. `Pause` is now `qPauseOf`, a read, and the upsert `qPause` in one `sqlite.WithTx` on its `DB` (a savepoint in the caller's transaction); a transaction holds the write lock from its `BEGIN IMMEDIATE`, so `Pause` is still one step against the claims, and the model is unchanged. `PauseOf` takes no lock of its own: in the caller's read-write transaction the write lock it already holds keeps what it read until the commit, against every Pause, Resume and claim of every process. That is why `pgjobs-pause-of` has no counterpart here: no statement of sqlite/jobs does the holding, so there is no guard to plant, and `TestAPauseOfInATransactionHoldsOffAConcurrentPauseUntilCommit` in `modules/sqlite/jobs/admin_test.go` shows the wait.

Verified against the working-tree change of 2026-12-06. `Queue.Pause` and `Queue.Resume` take a `sqlite.DB`, the pool or the caller's transaction, and `Pause` reports whether the queue was paused already, keeping that pause's time and reason (`qPause` gained `WHERE paused_at IS NULL RETURNING 1`); `qCounts` counts the due jobs. The model's `Pause` and `Resume` are each one step, which is the commit of the statement's transaction: a transaction of the caller's holds the write lock from the statement to its end, so the claims are serialized with its commit as with the pool's. The conformance test now pauses and resumes in a transaction of the operator's and commits it. The model is unchanged.

Read again for `Queue.Run` ([ADR 0079](../../docs/adr/0079-services-start-after-the-app-binds-and-stop-in-reverse-around-shutdown.md)): it logs once that a Queue was given to `app.Manage` without its Worker and then waits for its context. It reads and writes no row and claims nothing, so the model is unchanged.

Sources: `modules/sqlite/jobs/jobs.go`, `modules/sqlite/jobs/service.go` (Queue.claim), `modules/sqlite/jobs/admin.go` (Queue.Pause, Queue.PauseOf, Queue.Resume)

`jobs.go` is named whole: its statements (`qDue`, `qClaim`, `qPause`, `qResume`) are package-level declarations, not a function.

## The protocol, read from the code

- **A claim is two statements** (`Queue.claim`): `qDue` reads, outside the write lock, whether a job of the queue is due and its row in `bites_jobs_queues` has no `paused_at`; a read never waits (WAL). When it finds one, `sqlite.WithTx` begins `IMMEDIATE`, which waits for the database's one write lock, and `qClaim` reads `paused_at` again, inside the lock, takes the due jobs, and commits.
- **Pause** (`Queue.Pause`) is a read, `qPauseOf`, and one write, `qPause` (`INSERT ... ON CONFLICT (queue) DO UPDATE`), in one `sqlite.WithTx`, and **Resume** (`Queue.Resume`) one write, `qResume`. Each waits for a claim's transaction, and a claim's transaction waits for each, so the three are serialized: a claim's transaction is one step against them.
- No row of the queue is made before a claim: a missing row reads as NULL, not paused, and the Pause that inserts it is serialized with the claims like any write.

## What it models

The queue's due and taken jobs (`available`, `running`), whether its row is paused, and claimers in one process or several on the file. A claim is `Read` (`qDue`, outside the lock: it ends there when nothing is due or the queue is paused) then `Claim` (the transaction: `qClaim` takes a due job when the queue is not paused, read inside the lock). `Pause` and `Resume` are one step each. The property is `NoClaimWhilePaused`: a claim that commits a job while the queue is paused (after Pause has returned and before Resume) breaks it.

## What changes against pgjobs-pause, and why

- **The property also covers Resume**: `pgjobs-pause` leaves `Resume` out; here the queue is paused and resumed up to twice, and "after Pause" is "while paused".
- **`ClaimLocksQueue` and `EnsureRows` are not plants here.** In pg/jobs the claim's `FOR SHARE` on the queue's row waits for a Pause in flight and reads its newest version, and the rows made before a claim give it a row to lock. SQLite has no row lock: the claim's transaction holds the database's write lock, which a Pause waits for and which waits for a Pause, so no statement of sqlite/jobs makes the claim wait and none can be taken out. The guard of sqlite/jobs is where the pause is read: inside the claim's transaction (`qClaim`), not only by the read before it (`qDue`). That is the plant `ClaimChecksPause`.

## What it leaves out

The jobs' own runs (a job taken stays running), the queue's other kinds and other queues (their rows are not this queue's), and the Worker's wake by `Resume` (it only makes a claim sooner). The serialization of writes is SQLite's (`BEGIN IMMEDIATE`, the busy timeout), taken from SQLite, not modelled.

## Configurations

| File | Expect | Tier | What it checks |
|---|---|---|---|
| `SqlitePause.cfg` | ok | quick | two claimers, two due jobs, up to three claims each, the queue paused and resumed up to twice; plants `ClaimChecksPause`; 483 distinct states |

## Calibration

- `ClaimChecksPause = FALSE` (the claim takes the job `qDue` found, with no check of the pause inside its transaction) fails `NoClaimWhilePaused`: a claim reads the queue unpaused, Pause commits and returns, and the claim's transaction takes the job.

Its mutation in `mutations.json` takes the `paused_at` sub-select out of `qClaim`, leaving `qDue`'s, and makes the conformance test fail.

## Conformance

`conform_test.go` drives the real claims on a SQLite file in `t.TempDir()` (no server, no variable) through the planted run and 16 seeded random orders, records `available`, `running` and `paused` from the tables after each step, and checks the recording with `tlz conform` against the configuration with its plant TRUE. Each claimer is a `Queue` on a pool of its own on the file, as a process of its own, whose `Work` on a goroutine claims one job; the job's handler keeps it running until the test ends. The two statements of a claim cannot be stopped between from outside, so each claimer's pool is opened with an `Options.Observers` function, which modules/sqlite exports and calls on the claim's goroutine once a statement has run: it holds the claim after `qDue` (the model's `Read`) until the test lets its transaction run (the model's `Claim`). A read that found nothing due or the queue paused is let go at once, and ends without a transaction, as in the model. `Pause` and `Resume` are an operator's `Queue` on a third pool. The planted run is: read, Pause, claim; the code's claim takes nothing.

## How to run it

```sh
cd specs && go test -run Configuration .                  # the model and its plant
cd specs && go test ./sqlitejobs-pause                    # conformance against a SQLite file
cd specs && go run ./cmd/mutate sqlitejobs-pause
```
