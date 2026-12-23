# The jobs of one limit key of sqlite/jobs

**SqliteKeyLimit.tla models the claims of the Workers of every process on a SQLite file taking the jobs of one limit key, so that no more of them run at once than the kind's `MaxRunningPerKey` ([ADR 0095](../../docs/adr/0095-a-job-queue-in-postgres-is-a-module-whose-jobs-are-claimed-under-a-lease-and-delivered-at-least-once.md), [ADR 0122](../../docs/adr/0122-sqlite-is-a-module-of-its-own-with-pgs-shape-over-database-sql-and-modernc.md), [ADR 0096](../../docs/adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)).**

Last verified against the code: fbadf2d (2026-12-23)

Read again for the change of 2026-12-23 (issue #206, the heartbeat and the lease): `Queue.claim` returns the end of its lease with the clock's monotonic reading, and the rescue leaves out the jobs its own process holds, so a running row is freed later or as before, never earlier. `qClaim` did not change, so the model is unchanged.

Read again for the change of 2026-12-23 (issue #206, limits): `Queue.claim` gives `qClaim` every kind limited per key, where it gave only those whose queue it claims, so the jobs a kind left in the queue it moved from are counted and ranked too. The statement and its transaction did not change, so the model is unchanged; `TestJobsLeftInTheOldQueueOfALimitedKindThatMovedKeepItsLimit` in `modules/sqlite/jobs/limit_test.go` holds the rule. A stop of the Worker now cuts off `runner.claimOnce`'s claim, which then committed or took nothing. A wake-up names its queue, so `runner.claimAll` claims from the queues woken and from every queue at a poll: fewer of the model's claims, which start at any step.

Read again after `gofmt` alignment of `modules/sqlite/jobs/jobs.go` and commit `8f08497`: the limited-claim statements did not change, so the model is unchanged.

Read again for the working-tree change of 2026-12-15 (issue #46). `sqlite/jobs` declares its statements once per `sqlite.Database`, on the database its Queue was made on, so each is named `c.st.qName` where it was `st.qName`. No statement's SQL and no transaction changed, so the model is unchanged. In the same change (issue #49) the pool's writes take turns on one writer connection: that orders the writers of one process, which SQLite's write lock did already, and the model's statements stay atomic.

Read again for the working-tree change of 2026-12-13 (issue #40). `runner.claimAll` claims again, at once, after a claim (`runner.claimOnce`) that came short and took a job with a limit key, since one key can fill the prefix a claim ranks and hide other keys' jobs, and `Queue.claim` reads the clock for the lease inside its transaction. A further claim is one more of the model's `Claims`, which start at any step, and `qClaim` is the same, so the model is unchanged. In the conformance test a Worker's second claim is held after its read and takes nothing.

Read again for the working-tree change of 2026-12-06 that adds `Queue.PauseOf` and makes `Pause` replace a reason. `jobs.go` gained `qPauseOf`, `qPause` became an upsert run after it, and `qCounts` reads `OldestDue`; `qClaim` and the claims of `runner.claimAll` did not change, so the model is unchanged.

Verified against the working-tree change of 2026-12-06: in `jobs.go` only `qPause` and `qCounts` changed, neither of which the claim reads, so the model is unchanged.

Read again for `Queue.Run` ([ADR 0079](../../docs/adr/0079-services-start-after-the-app-binds-and-stop-in-reverse-around-shutdown.md)): it logs once that a Queue was given to `app.Manage` without its Worker and then waits for its context. It reads and writes no row and claims nothing, so the model is unchanged.

Sources: `modules/sqlite/jobs/jobs.go`, `modules/sqlite/jobs/service.go` (Queue.claim, runner.claimAll, runner.claimOnce)

`jobs.go` is named whole: its statements (`qDue`, `qClaim`) are package-level declarations, not a function.

## The protocol, read from the code

- **A claim asks for a batch** (`runner.claimAll`, `runner.claimOnce`): as many jobs as the queue has free workers, at most 100, and again after a short batch that took a job with a limit key; `Queue.Work` asks for one.
- **It reads first** (`Queue.claim`): `qDue`, outside the write lock, says whether any job of the queue is due. It does not count the key.
- **Then one statement in one transaction**: `sqlite.WithTx` begins `IMMEDIATE`, which holds the database's one write lock, and `qClaim` counts the running jobs of each limited key (its CTE `running`), leaves a key at its limit out (`coalesce(r.n, 0) < l.most`), ranks each key's due jobs (`row_number() OVER (PARTITION BY kind, limit_key ...)`) within the first four times the batch, takes those whose rank fits the key's free places (`n + place <= most`) up to the batch, and commits. No other claim, of this process or another on the file, writes between its count and its update: what pg/jobs' advisory lock (`queries.claimLock`) is for.

## What it models

The key's jobs (`available`, `running`, `done`, as committed), the handlers still at work, and claims, each one claim of a Worker in any process on the file, asking for `Batch`. A claim is `Read` (`qDue`: it ends when nothing is due) then `Claim` (the transaction, one step: count, take, commit). `End(j)` ends a running job's row, with its handler returned or still at work (Cancel from another process, `Job.Complete` committed, the lease taken back); `Return(j)` is that handler returning later. The property is `AtMostLimitRunning`, pg/jobs' property unchanged.

## What changes against pgjobs-limit, and why

- **`SerializeClaims` is not a plant here, and `LockInStatement.cfg` has no counterpart.** pg/jobs takes an advisory lock as a statement of its own so a claim's snapshot is taken after the claim before it committed. SQLite's claim is one statement inside a transaction that holds the database's write lock from `BEGIN`, so its count is always taken after every earlier claim committed; no statement of sqlite/jobs can be taken out to change that. The read before it, `qDue`, counts nothing.
- **The guards of sqlite/jobs are in `qClaim`**, and are the plants: the count of the key's running jobs (`CountsRunning`) and the rank that keeps a batch within the key's free places (`RanksBatch`). pg/jobs' model has no batch size: its `Take` takes up to the free places the snapshot counts. Here a claim asks for `Batch`, two, as a Worker with two free workers does, so the rank that bounds a batch by the free places is a guard of its own.
- **The filter `coalesce(r.n, 0) < l.most` is not a plant.** Without it the rank still takes nothing of a full key (`n + place <= most` with `n >= most`); it keeps a full key's jobs out of the window of four times the batch, which decides which jobs are taken, not how many.
- **The accepted race is a configuration** (`RowsNotHandlers.cfg`): the limit counts rows, not handlers, which `KindOptions.MaxRunningPerKey` says and pgjobs-limit names only in its README.

## What it leaves out

Other keys and kinds (their jobs pass through the same claims and do not count against this key), priorities and the order of a batch (which jobs a claim takes is the rank's; the model takes any of the right number), the lease and the rescue (a job taken back is available again, as at the start), and the queue's pause. One key with jobs in two queues, as after its kind moved, needs no more: the write lock is the database's, so claims of different queues take turns as claims of one do. The serialization of the claim's transaction is SQLite's (`BEGIN IMMEDIATE`), taken from SQLite, not modelled.

## Configurations

| File | Expect | Tier | What it checks |
|---|---|---|---|
| `SqliteKeyLimit.cfg` | ok | quick | three jobs, three claims asking for two each, a limit of one; plants `CountsRunning`, `RanksBatch`; 367 distinct states |
| `LimitTwo.cfg` | ok | quick | a limit of two: a claim takes two of the key at once, and one when one runs; plants `CountsRunning`; 703 distinct states |
| `RowsNotHandlers.cfg` | violation `AtMostLimitHandling` | quick | the race the documents accept: a row that ends while its handler works frees its place, and one more handler than the limit runs |

## Calibration

- `CountsRunning = FALSE` (the claim counts no running job of the key) fails: a claim takes one job, and the next claim takes another while it runs.
- `RanksBatch = FALSE` (a claim takes up to its batch of a key that is not full) fails: one claim asking for two takes two jobs of a key whose limit is one.
- `RowsNotHandlers.cfg` fails on the accepted race: a claim takes a job, its row ends (cancelled) while its handler works, and the next claim takes another, so two handlers run under a limit of one.

Each plant has a mutation of the code in `mutations.json`: the `running` CTE counting no row, and the rank's `n + place <= most` made `n < most`. Each fails the conformance test.

## Conformance

`conform_test.go` drives the real claims on a SQLite file in `t.TempDir()` (no server, no variable) through each planted run and 16 seeded random orders, records each job's state after each step (cancelled read as `done`), and checks the recording with `tlz conform` against the configuration with its plants TRUE. Each of the model's claims is the first claim of a `Worker` started on a pool of its own on the file, as a process of its own, with the queue's workers set to the configuration's `Batch`: `Worker.Run` claims at once, and claims again only on a tick of `Options.Clock`, which the test never advances, when one of its jobs ends, which none does, since each handler holds its job until the test ends, or after a short claim that took a job with a limit key, which the test never lets past its read. The claim's two statements cannot be stopped between from outside, so the pool is opened with an `Options.Observers` function, which modules/sqlite exports and calls on the claim's goroutine once a statement has run: it holds the claim after `qDue` (the model's `Read`) until the test lets its transaction run (the model's `Claim`), and signals when `qClaim` has run, after which the test waits for the write lock, so it reads the rows once the claim has committed. A job's row ends (`End`) by `Queue.Cancel` from an operator's `Queue` on another pool, which frees the job's place while its handler still runs; `Return` is not driven.

## How to run it

```sh
cd specs && go test -run Configuration .                  # the model, its plants and the accepted race
cd specs && go test ./sqlitejobs-limit                    # conformance against a SQLite file
cd specs && go run ./cmd/mutate sqlitejobs-limit
```
