# A pause of a sqlitejobs queue

**SqlitePause.tla models `Queue.Pause` and `Queue.Resume` of a queue racing the claims of every process on the SQLite file, so that once Pause has returned no claim of the queue commits a job until Resume ([ADR 0095](../../docs/adr/0095-a-job-queue-in-postgres-is-a-module-whose-jobs-are-claimed-under-a-lease-and-delivered-at-least-once.md), [ADR 0122](../../docs/adr/0122-sqlite-is-a-module-of-its-own-with-pgs-shape-over-database-sql-and-modernc.md), [ADR 0096](../../docs/adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)).**

Last verified against the code: 485e7ec (2026-12-06)

Verified against the working-tree change of the 2026-12-06 design review (the commit holding it does not exist yet; move the line above to it). The change: `qRescue` sets `run_at` to the rescue time plus 2^(attempt-1) - 1 seconds, at most an hour, so a rescued job is available again but not due at once. The model is unchanged: it leaves out the lease and the rescue, and a later `run_at` only delays when a claim may take the job, never whether more than the limit run or whether a claim commits after `Pause`.

Sources: `modules/sqlitejobs/sqlitejobs.go`, `modules/sqlitejobs/service.go` (Queue.claim), `modules/sqlitejobs/admin.go` (Queue.Pause, Queue.Resume)

`sqlitejobs.go` is named whole: its statements (`qDue`, `qClaim`, `qPause`, `qResume`) are package-level declarations, not a function.

## The protocol, read from the code

- **A claim is two statements** (`Queue.claim`): `qDue` reads, outside the write lock, whether a job of the queue is due and its row in `bites_jobs_queues` has no `paused_at`; a read never waits (WAL). When it finds one, `sqlite.Tx` begins `IMMEDIATE`, which waits for the database's one write lock, and `qClaim` reads `paused_at` again, inside the lock, takes the due jobs, and commits.
- **Pause** (`Queue.Pause`) is one write, `qPause` (`INSERT ... ON CONFLICT (queue) DO UPDATE`), and **Resume** (`Queue.Resume`) one write, `qResume`. Each waits for a claim's transaction, and a claim's transaction waits for each, so the three are serialized: a claim's transaction is one step against them.
- No row of the queue is made before a claim: a missing row reads as NULL, not paused, and the Pause that inserts it is serialized with the claims like any write.

## What it models

The queue's due and taken jobs (`available`, `running`), whether its row is paused, and claimers in one process or several on the file. A claim is `Read` (`qDue`, outside the lock: it ends there when nothing is due or the queue is paused) then `Claim` (the transaction: `qClaim` takes a due job when the queue is not paused, read inside the lock). `Pause` and `Resume` are one step each. The property is `NoClaimWhilePaused`: a claim that commits a job while the queue is paused (after Pause has returned and before Resume) breaks it.

## What changes against pgjobs-pause, and why

- **The property also covers Resume**: `pgjobs-pause` leaves `Resume` out; here the queue is paused and resumed up to twice, and "after Pause" is "while paused".
- **`ClaimLocksQueue` and `EnsureRows` are not plants here.** In pgjobs the claim's `FOR SHARE` on the queue's row waits for a Pause in flight and reads its newest version, and the rows made before a claim give it a row to lock. SQLite has no row lock: the claim's transaction holds the database's write lock, which a Pause waits for and which waits for a Pause, so no statement of sqlitejobs makes the claim wait and none can be taken out. The guard of sqlitejobs is where the pause is read: inside the claim's transaction (`qClaim`), not only by the read before it (`qDue`). That is the plant `ClaimChecksPause`.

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

`conform_test.go` drives the real claims on a SQLite file in `t.TempDir()` (no server, no variable) through the planted run and 16 seeded random orders, records `available`, `running` and `paused` from the tables after each step, and checks the recording with `everystate conform` against the configuration with its plant TRUE. Each claimer is a `Queue` on a pool of its own on the file, as a process of its own, whose `Work` on a goroutine claims one job; the job's handler keeps it running until the test ends. The two statements of a claim cannot be stopped between from outside, so each claimer's pool is opened with an `Options.Observers` function, which modules/sqlite exports and calls on the claim's goroutine once a statement has run: it holds the claim after `qDue` (the model's `Read`) until the test lets its transaction run (the model's `Claim`). A read that found nothing due or the queue paused is let go at once, and ends without a transaction, as in the model. `Pause` and `Resume` are an operator's `Queue` on a third pool. The planted run is: read, Pause, claim; the code's claim takes nothing.

## How to run it

```sh
cd specs && go test -run Configuration .                  # the model and its plant
cd specs && go test ./sqlitejobs-pause                    # conformance against a SQLite file
cd specs && go run ./cmd/mutate sqlitejobs-pause
```
