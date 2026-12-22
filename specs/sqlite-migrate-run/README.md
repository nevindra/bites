# Processes migrating one SQLite file at once

**SqliteMigrateRun.tla models the processes of an application that start together on one SQLite file and each call `Pool.Migrate` on a `sqlite.Pool` of their own, so that each version is applied once and none fails on another's work ([ADR 0122](../../docs/adr/0122-sqlite-is-a-module-of-its-own-with-pgs-shape-over-database-sql-and-modernc.md), [ADR 0096](../../docs/adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)). It is the SQLite counterpart of [`pgmigrate-run`](../pgmigrate-run/README.md), and the protocol it keeps is SQLite's, not Postgres's.**

Last verified against the code: 8f08497 (2026-12-18)

Read again for the working-tree change of 2026-12-23 (issue #203), which runs a version on the writer connection with foreign keys off. `migrateStep` now takes the writer's turn itself and begins the version's `sqlite.WithTx` on a `*sql.Conn` of the pool in place of the pool: the DSN's `_txlock=immediate` is the connection's, a turn or a `BEGIN` not had in time is `ErrContention` as before, and `PRAGMA foreign_key_check` is a read inside the version's transaction, between the record and the commit. So the model is unchanged.

Read again for the `upToDate` checksum check across all sets: `upToDate` still reads recorded versions without taking a write lock and falls through to `migrateStep` whenever any set has `at < s.Version()`. The model is unchanged and `mutations.json` follows the updated check in `upToDate`.

Changed for the change of 2026-12-13 (issue #39), made on top of that commit, that reads before it locks: `runMigrations` asks `upToDate` for each set, and a set with every version recorded takes no `BEGIN`. The model gained the step `Check`, the plant `ChecksVersions` and its mutation, and the conformance test holds a process at its check. The new plant also calibrates `DoneMeansApplied`, which held uncalibrated before.

Read again for the working-tree change of 2026-12-15 (issue #49), which splits a `sqlite.Pool` into one writer connection, taken in turns, and `query_only` readers. `BEGIN IMMEDIATE`, the retry of `ErrContention` in `Pool.Migrate` and in `migrateStep`, and the check before the lock did not change. `upToDate` now reads on a reader, which sees what was committed, as any connection did. The turn orders the writers of one process, and the model's processes each have a pool of their own, so the model is unchanged.

Read again for the working-tree change of 2026-12-13 that renames `sqlite.Tx` to `sqlite.WithTx` and hands its function a `sqlite.Tx` interface. The `BEGIN`, the savepoint inside a transaction, the commit and the rollback did not change (a function that ended the transaction itself now gets an error, which `migrateStep` does not do), so the model is unchanged.

Verified against the working-tree change of 2026-12-06 that logs through the app's logger. Every `slog.Default()` in `modules/sqlite/migrate.go` became `bites.Logger(ctx)`, which is the app's logger on a Service's life context and `slog.Default` elsewhere. It changes where a line is written and nothing about which instance holds the lock, what it reads or what it applies, so the model is unchanged.

Verified against the working-tree change of the 2026-12-06 design review. Two changes in `modules/sqlite`: `Options.Durable` makes `dsn` set `synchronous` FULL instead of NORMAL, which changes when a commit reaches the disk and nothing about which process holds the write lock or what it reads, so the model is unchanged; and `appliedVersion` accepts a recorded checksum through `migrate.Migration.Matches` (the CRLF-normalised checksum and the old raw one) where it compared with `Checksum()`, which only widens what one process's code accepts of its own history. The checksums stay outside the model (see What it leaves out), held by `TestAPoolMigratesTheSetsItIsGivenOnceAndRefusesAChangedVersion` and the `Matches` tests of `modules/migrate`.

Sources: `modules/sqlite/open.go` (Pool.Migrate, dsn), `modules/sqlite/migrate.go` (runMigrations, migrateStep, Pool.withoutForeignKeys, applyStep, appliedVersion), `modules/sqlite/tx.go` (WithTx), `modules/sqlite/driver.go` (conn.BeginTx, conn.setForeignKeys, conn.checkForeignKeys)

## The protocol

Each fact with the function it was read at.

- **The connection's options.** Every connection of a pool is opened with `busy_timeout` of `Options.BusyTimeout` (5 s by default), `journal_mode` WAL and `_txlock=immediate` (`dsn`). modernc runs `busy_timeout` first, then `journal_mode` (`modernc.org/sqlite` v1.63.0, `applyQueryParams`), so the change to WAL waits for a lock up to the busy timeout.
- **Opening a new file.** A new file is in rollback-journal mode, and turning it to WAL takes the file's exclusive lock. A process that opens while another does it waits up to its busy timeout and then gets `SQLITE_BUSY`. `Pool.Migrate` pings the pool first, and a ping whose error translates to `ErrContention` is tried again every 50 ms until the context ends (`Pool.Migrate`). A file that is already WAL opens with no write lock.
- **A set is checked before any lock** (`upToDate`). Migrate reads whether `bites_migrations` exists and which versions of the set it records; with every version of its code recorded the set needs no transaction. Anything else, a read that fails included, goes on to `migrateStep`, which reads again under the lock. A WAL reader waits for no writer.
- **Foreign keys during a version** (`withoutForeignKeys`). SQLite ignores `PRAGMA foreign_keys` inside a transaction, so a step on a pool takes the writer's turn, turns them off on that connection before `BEGIN`, runs `PRAGMA foreign_key_check` before `COMMIT` and refuses a version that leaves a dangling row, and turns them on again however the step ends. The pragma is a setting of the one connection, which no other process reads.
- **A version is one transaction.** `runMigrations` calls `migrateStep` until the set is done; each call is one `sqlite.WithTx` (`applyStep`), whose `BEGIN` on a pool's connection is `IMMEDIATE` (`conn.BeginTx` hands a read-write transaction to modernc, which begins it as `_txlock` says): it takes the database's one write lock at `BEGIN`, waiting up to the busy timeout. A `BEGIN` not had in time is `ErrContention` (`Tx` translates it), and `runMigrations` tries the step again every 50 ms until the context ends (`runMigrations`).
- **Inside it, in order** (`applyStep`): `CREATE TABLE IF NOT EXISTS bites_migrations`; the read of the set's recorded versions with their checksums, refusing a gap and a changed checksum (`appliedVersion`); when every version of this code is recorded, a commit and the end (a higher version recorded is logged, not refused); else the next version's SQL, then its row `(set_name, version, checksum)` under the primary key `(set_name, version)` (`qRecord`); `COMMIT`.
- **What the lock gives.** SQLite has one writer and no row lock. Holding the write lock from `BEGIN`, a transaction reads `bites_migrations` as no one else can change it before it commits, so a second process waits at its `BEGIN` and then reads the version applied. Postgres's wait on another's uncommitted row (the record of `pgmigrate-run`) has no counterpart.
- **What deferred would do** (the plant `Immediate`). A transaction that began deferred takes no lock at `BEGIN`. Its `CREATE TABLE IF NOT EXISTS` is a write only while the table does not exist: it then waits for the write lock up to the busy timeout and fails with `SQLITE_BUSY`, which `migrateStep` returns as it is ("creating bites_migrations"), not translated, so no retry catches it. Once the table exists, the read takes a WAL snapshot; the version's SQL then needs the write lock, and gets `SQLITE_BUSY` while another holds it, or `SQLITE_BUSY_SNAPSHOT` when another committed since the snapshot. The first is the probe's "deferred upgrade" row ([`docs/research/sqlite-modernc`](../../docs/research/sqlite-modernc/README.md), code 5); the second is SQLite's documented rule for WAL (sqlite.org/rescode.html, `SQLITE_BUSY_SNAPSHOT`), not run here. `migrateStep` translates the version's SQL's error, so either is `ErrContention` and is tried again.

## What it models

The processes `Processes`, a set of `Versions` versions, and `Older`, processes running the release before, whose code holds one version fewer. A process is at `open` until its pool has opened the file: the first on a new file converts it (`OpenConvert`, `ConvertDone`, holding `converter`), the others find it WAL (`OpenWal`) or wait. Then comes `Check`, the read before any lock, which ends the process when there is nothing to apply. Else each version is `Begin` (BEGIN and the CREATE), `Read`, `Apply` (the version's SQL and its record, uncommitted) and `Commit`. `writer` is the process holding the write lock, `table` whether `bites_migrations` is committed, `recorded` the highest version committed, and `applied[v]` how many times version v's SQL was committed.

A wait that is tried again is no step: the process stays where it is until the lock is free. `OpenBusy` and `BeginBusy` are the failures a busy wait ends in when no retry catches it, and `GiveUp` is a context that ends while waiting.

| Property | Says | Changed from `pgmigrate-run` |
|---|---|---|
| `NoRunFails` | no process fails on what another did | the same promise |
| `EachVersionOnce` | no version's SQL is committed twice | new: the promise of the rule, stated since the model's deferred path writes from a snapshot; SQLite refuses that write (`SQLITE_BUSY_SNAPSHOT`), so no plant breaks it, and it holds uncalibrated |
| `DoneMeansApplied` | a process whose `Migrate` returned finds every version of its code recorded | new: with `Older`, a process of the release before must stop at its version, not fail and not apply; calibrated by `ChecksVersions` |

## What it leaves out

- Several sets: each is applied the same way, one after the other, in one process's `runMigrations`.
- A version whose own SQL fails: it rolls back alone (`TestAPoolMigratesTheSetsItIsGivenOnceAndRefusesAChangedVersion`).
- The checksums: every process of one release holds the same SQL, and a changed checksum is a refusal of one process's code, held by the same test.
- A process that dies: its transaction rolls back and the lock is released, as a `Commit` that never comes and leaves `recorded` as it was.
- How long a wait takes: a retry is bounded by the caller's context, which `Deadline.cfg` models as `GiveUp`.
- The savepoint path of `sqlitetest.Migrate` on a test's transaction: one actor.

## Configurations

| File | Expect | Tier | What it checks |
|---|---|---|---|
| `SqliteMigrateRun.cfg` | ok | quick | three processes on a new file, two versions, `p3` of the release before; plants `RetryOpen`, `RetryBusy`, `Immediate`, `ChecksVersions`; 317 distinct states |
| `Deadline.cfg` | violation `NoRunFails` | quick | the accepted race: a context that ends while another process holds the lock fails that process's `Migrate` |

## Calibration

- `RetryOpen = FALSE` fails `NoRunFails` in two steps: `p1` turns the new file to WAL, holding its exclusive lock, and `p2`'s open waits past its busy timeout and fails.
- `RetryBusy = FALSE` fails `NoRunFails`: `p1` begins and holds the write lock, and `p2`'s `BEGIN IMMEDIATE` waits past its busy timeout and fails, as a migration longer than the busy timeout makes it.
- `Immediate = FALSE` fails `NoRunFails` in the same run, by another path: `p1`'s deferred `CREATE TABLE IF NOT EXISTS` created the table and holds the write lock, and `p2`'s, not seeing the table, waits for the lock and fails untranslated. Once the table exists, a deferred run is caught by the snapshot rule and the retry, and does not fail: checked once by hand with `Init`'s `table` TRUE and `Immediate = FALSE` in `SqliteMigrateRun.cfg` (441 distinct states, no violation; not a configuration, since `table` is no constant). So it is the first start on a new file that `Immediate` guards.
- `ChecksVersions = FALSE` fails `DoneMeansApplied`: a check that ends `Migrate` as soon as `bites_migrations` exists returns with version 1 of 2 recorded.
- `Deadline.cfg` fails `NoRunFails` when a process's context ends while it waits; the design accepts it.

## Conformance

`conform_test.go` drives the real `Pool.Migrate` of three pools on one file in `t.TempDir()`, each pool a process, with no hook in `modules/sqlite`: each pool's `Options.Observers` holds a gate, told of each statement of `Migrate` on the goroutine that ran it, inside the transaction, that blocks until the test lets it go. A process is held after each read of its check (`Check`: it stays at the last one until its `Begin`), after its `CREATE TABLE IF NOT EXISTS` (its `BEGIN` took the write lock: `Begin`), after the read (`Read`) and after the record (`Apply`), and letting the last go is its `Commit`. Each step records what the file holds (the WAL bit of its header, `bites_migrations`, and a table `fx` the versions insert into, one row a commit) and each process's pc as its code told it (the statement its Observer holds, its `Migrate`'s return), and `tlz conform` checks the recording against `SqliteMigrateRun.cfg`.

- **The planted runs** (`TestTheCodeFollowsEveryRunTheModelGivesForAPlantedBug`): for each plant, the model's run to the failure, then every process to the end, each version recorded once and applied once. Where the planted model fails a process on a lock another holds, the test starts that process's `Migrate` and asserts that for 300 ms it neither returns nor runs a statement, with a busy timeout of 20 ms, then lets the holder go.
- **`OpenConvert` is played**: a conversion is inside the driver's open, where no Observer sees it, so the test holds the new file with `BEGIN EXCLUSIVE` on a connection of its own, the lock the conversion takes, and `ConvertDone` ends it and opens the pool, which turns the file to WAL. A process whose open was waiting may convert the file first; the file and the pcs recorded are the same either way.
- **Seeded random orders** (`TestTheCodeFollowsTheModelInSeededRandomOrders`): ten seeds of sixteen steps the code can take, then every process to the end.

Each plant's mutation in `mutations.json` takes its guard out of the code, and its planted run fails: the retry of an open, the retry of a busy step, `_txlock=immediate` made `deferred`, and the check that ends `Migrate` with a version missing. Through the pools alone, `TestPoolsThatMigrateTheSameFileAtTheSameTimeApplyEachVersionOnceAndNoneFails` (`modules/sqlite/open_test.go`) is four pools migrating one file at once, a version holding the lock past their busy timeout.

## How to run it

```sh
cd specs && go test -run Configuration . && go test ./sqlite-migrate-run
cd specs && go run ./cmd/mutate sqlite-migrate-run
```

No Postgres and no other service: the files are in `t.TempDir()`.
