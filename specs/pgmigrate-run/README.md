# Instances running the migrations at once

**MigrateRun.tla models the instances of an application that start together and each call `pg/migrate.Run` on one database (an app calls it through `Pool.Migrate` of its `pg.Pool`, which opens a connection of its own with no statement_timeout and runs `Run` on it), under READ COMMITTED, so that none fails on another's work ([ADR 0098](../../docs/adr/0098-a-schema-migration-is-a-numbered-set-the-core-describes-and-a-module-runs.md), [ADR 0096](../../docs/adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)).**

Last verified against the code: f9737d4 (2026-12-13)

Read again for the change of 2026-12-13 (issue #37), made on top of that commit. A no-transaction version's record is now written with a context of its own, so it is written though the caller's context ended after the statement ran, and the invalid index dropped before a `CREATE INDEX CONCURRENTLY` is the one of the name and table the statement gives, where it was any whose name the SQL held. Neither changes which instance holds the lock, what it reads or what it applies, and the model has no index and no context that ends between a statement and its record, so the model is unchanged.

Verified against the working-tree change of 2026-12-06 that logs through the app's logger. Every `slog.Default()` in `modules/pg/migrate/migrate.go` became `bites.Logger(ctx)`, which is the app's logger on a Service's life context and `slog.Default` elsewhere. It changes where a line is written and nothing about which instance holds the lock, what it reads or what it applies, so the model is unchanged.

Read again for the change of 2026-12-23 (issue #208, pg-7 of issue #207), which makes `step` refuse a pending version that holds `BEGIN`, `COMMIT` or `ROLLBACK` (`Migration.Check`) before it runs any of it. The step holds the lock and its transaction rolls back, as for a version whose SQL fails, which the model leaves out, so the model is unchanged.

Sources: `modules/pg/migrate/migrate.go` (Run, step, applied, upToDate, stepRetrying, outsideTransaction, Migrator), `modules/pg/open.go` (Pool.Migrate)

## What it models

One set of `Versions` versions and the instances calling `Run`. Each version is one transaction of `step`: `Begin` takes the advisory lock (`qLock`, which waits for the transaction that holds it), `Read` reads the highest version committed in `bites_migrations` (`qApplied`; all applied, the transaction commits and the run ends), `Apply` runs the next version's SQL and records it (`qRecord`), and `Commit` makes the record visible and releases the lock. The record is a row under the primary key `(set_name, version)`: an insert of a version another transaction has recorded uncommitted waits for it, and fails once that one commits, as the second `CREATE TABLE` of one name does.

Changed 2026-12-06 (design review items A23, A24 and A26), not yet re-run: `Run` first reads `bites_migrations` in a transaction that takes no lock and returns when every set is applied (`upToDate`), a step sets `lock_timeout` after it holds the lock and is tried again up to 5 times when its statement cannot take a lock (`stepRetrying`), and a file marked `-- bites:no-transaction` runs on one connection under a session lock (`outsideTransaction`). The first returns only when every version is already committed, so it applies nothing and cannot fail on another's work; the other two keep the lock first, as `step` does. The model is read as unchanged until the checker is run; run it, then the mutation, and move the date above.

The property is `NoRunFails`: an instance whose `Run` fails on what another instance did breaks it.

## What it leaves out

Several sets (each is applied the same way, one after the other, under the same lock), a version that is refused before it runs (`Migration.Check`), a version whose own SQL fails (it rolls back alone, which `TestAFailingVersionRollsBackAloneAndTheOnesBeforeItStay` checks), the checksums, the creation of `bites_migrations` (`CREATE TABLE IF NOT EXISTS`, which `step` runs under the lock, so two first runs do not race on it), and an instance that dies (its transaction rolls back and releases the lock).

## Configurations

| File | Expect | Tier | What it checks |
|---|---|---|---|
| `MigrateRun.cfg` | ok | quick | three instances, two versions; plants `LockFirst`; 44 distinct states |

## Calibration

- `LockFirst = FALSE` (no advisory lock) fails `NoRunFails`: an instance applies version 1 and records it, uncommitted; a second reads no version recorded and applies version 1 too; the first commits, and the second fails on its record (in the code on the `CREATE TABLE` already, with a unique violation in `pg_type`).

## Conformance

The steps are statements inside one transaction, so the planted run is played with a transaction the test holds open: `TestARunThatMeetsAnotherInstancesVersionInFlightWaitsAndSucceeds` (`modules/pg/migrate/run_internal_test.go`) is the other instance, with the lock taken and version 1 applied and recorded, uncommitted; it starts `Run` beside it, commits, and asserts that `Run` succeeds with both versions recorded. The mutation in `mutations.json` takes the lock out of `step` and makes the test fail. Through the Pool: `TestPoolsThatMigrateTheSameDatabaseAtTheSameTimeApplyEachVersionOnceAndNoneFails` (`modules/pg/open_test.go`) is four instances, each a `pg.Pool` that calls `Migrate` on one database at once, and asserts that none fails and each version is recorded once.

## How to run it

```sh
cd specs && go test -run Configuration .
cd specs && BITES_PG_URL=postgres://... go run ./cmd/mutate pgmigrate-run
```
