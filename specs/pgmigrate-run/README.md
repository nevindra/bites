# Instances running the migrations at once

**MigrateRun.tla models the instances of an application that start together and each call `pg/migrate.Run` on one database (an app calls it through `Pool.Migrate` of its `pg.Pool`, which opens a connection of its own with no statement_timeout and runs `Run` on it), under READ COMMITTED, so that none fails on another's work ([ADR 0098](../../docs/adr/0098-a-schema-migration-is-a-numbered-set-the-core-describes-and-a-module-runs.md), [ADR 0096](../../docs/adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)).**

Last verified against the code: 91bd6db (2026-12-23)

Changed 2026-12-23 (issue #207, pg-1): the model now has the path of a version marked `-- bites:no-transaction`, which it did not, and `outsideTransaction` takes its session lock by trying and trying again, where it waited in `pg_advisory_lock`. That wait holds a snapshot, and the `CREATE INDEX CONCURRENTLY` of the instance that holds the lock waits for every older one, so two instances that start together deadlocked. The checker was run on both configurations and both mutations.

Read again for the change of 2026-12-13 (issue #37), made on top of that commit. A no-transaction version's record is now written with a context of its own, so it is written though the caller's context ended after the statement ran, and the invalid index dropped before a `CREATE INDEX CONCURRENTLY` is the one of the name and table the statement gives, where it was any whose name the SQL held. Neither changes which instance holds the lock, what it reads or what it applies, and the model has no index and no context that ends between a statement and its record, so the model is unchanged.

Verified against the working-tree change of 2026-12-06 that logs through the app's logger. Every `slog.Default()` in `modules/pg/migrate/migrate.go` became `bites.Logger(ctx)`, which is the app's logger on a Service's life context and `slog.Default` elsewhere. It changes where a line is written and nothing about which instance holds the lock, what it reads or what it applies, so the model is unchanged.

Read again for the change of 2026-12-23 (issue #208, pg-7 of issue #207), which makes `step` refuse a pending version that holds `BEGIN`, `COMMIT` or `ROLLBACK` (`Migration.Check`) before it runs any of it. The step holds the lock and its transaction rolls back, as for a version whose SQL fails, which the model leaves out, so the model is unchanged.

Sources: `modules/pg/migrate/migrate.go` (Run, step, applied, upToDate, stepRetrying, outsideTransaction, sessionLock, Migrator), `modules/pg/open.go` (Pool.Migrate)

## What it models

One set of `Versions` versions and the instances calling `Run`. Each version is one transaction of `step`: `Begin` takes the advisory lock (`qLock`, which waits for the transaction that holds it), `Read` reads the highest version committed in `bites_migrations` (`qApplied`; all applied, the transaction commits and the run ends), `Apply` runs the next version's SQL and records it (`qRecord`), and `Commit` makes the record visible and releases the lock. The record is a row under the primary key `(set_name, version)`: an insert of a version another transaction has recorded uncommitted waits for it, and fails once that one commits, as the second `CREATE TABLE` of one name does.

**A version marked `-- bites:no-transaction`** (`NoTx`, `outsideTransaction`): the step that finds it next commits, which releases the lock, then takes the same advisory lock for its session (`SessionLock`), reads the versions again (`Check`), runs its one statement (`Build`) and records it in a statement of its own (`Record`) before it unlocks. `CREATE INDEX CONCURRENTLY` waits for every older snapshot, and a statement waiting for a lock holds one (`"waiting"`), so a waited lock is a deadlock that Postgres ends by failing one of the two (`Deadlock`).

`Run` first reads `bites_migrations` in a transaction that takes no lock and returns when every set is applied (`upToDate`), and a step sets `lock_timeout` after it holds the lock and is tried again up to 5 times when its statement cannot take a table lock (`stepRetrying`). The first returns only when every version is already committed, so it applies nothing and cannot fail on another's work, and the second keeps the lock first, as `step` does, so neither is a step of the model.

The property is `NoRunFails`: an instance whose `Run` fails on what another instance did breaks it.

## What it leaves out

Several sets (each is applied the same way, one after the other, under the same lock), a version that is refused before it runs (`Migration.Check`), a version whose own SQL fails (it rolls back alone, which `TestAFailingVersionRollsBackAloneAndTheOnesBeforeItStay` checks), the checksums, the creation of `bites_migrations` (`CREATE TABLE IF NOT EXISTS`, which `step` runs under the lock, so two first runs do not race on it), an instance that dies (its transaction rolls back and releases the lock, and a session lock ends with its connection), a `-- bites:no-transaction` statement that fails and leaves an invalid index (`dropInvalidIndexes` drops it before the next run builds it), and a snapshot held by anything but a waiting instance, such as a long query of the application, which makes the build wait and deadlocks with nothing.

## Configurations

| File | Expect | Tier | What it checks |
|---|---|---|---|
| `MigrateRun.cfg` | ok | quick | three instances, two versions, each in a transaction; plants `LockFirst`; 44 distinct states |
| `MigrateRunNoTx.cfg` | ok | quick | the same with the second version marked `-- bites:no-transaction`; plants `LockFirst` and `PollSession`; 242 distinct states |

## Calibration

- `LockFirst = FALSE` (no advisory lock) fails `NoRunFails`: an instance applies version 1 and records it, uncommitted; a second reads no version recorded and applies version 1 too; the first commits, and the second fails on its record (in the code on the `CREATE TABLE` already, with a unique violation in `pg_type`).
- `PollSession = FALSE` (`pg_advisory_lock`, which waits in one statement) fails `NoRunFails`: two instances find version 2 next and commit; one takes the session lock, the other waits for it in a statement that holds a snapshot; the build waits for that snapshot, and Postgres fails one of the two.

## Conformance

The steps are statements inside one transaction, so the planted run is played with a transaction the test holds open: `TestARunThatMeetsAnotherInstancesVersionInFlightWaitsAndSucceeds` (`modules/pg/migrate/run_internal_test.go`) is the other instance, with the lock taken and version 1 applied and recorded, uncommitted; it starts `Run` beside it, commits, and asserts that `Run` succeeds with both versions recorded. The mutation in `mutations.json` takes the lock out of `step` and makes the test fail.

For `PollSession`, `TestTwoInstancesAtANoTransactionVersionWaitForItsLockWithNoStatementOpen` (same file) holds the session lock, starts `outsideTransaction` twice, and releases it once both are waiting; the mutation waits for the lock in one statement again. `TestInstancesThatStartApartAcrossANetworkAllBuildAnIndexWithoutADeadlock` (`migrate_test.go`) is the same through `Run` and a proxy that adds half a millisecond each way, 60 rounds (8 of 60 failed before the fix). `conform_test.go` runs three instances on each configuration's set and checks the run against it. Through the Pool: `TestPoolsThatMigrateTheSameDatabaseAtTheSameTimeApplyEachVersionOnceAndNoneFails` (`modules/pg/open_test.go`) is four instances, each a `pg.Pool` that calls `Migrate` on one database at once, and asserts that none fails and each version is recorded once.

## How to run it

```sh
cd specs && go test -run Configuration .
cd specs && BITES_PG_URL=postgres://... go run ./cmd/mutate pgmigrate-run
```
