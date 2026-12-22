# Migrations

**How the tables of an application and of the modules that keep tables reach the version their code needs: a numbered Set the core describes, a runner per driver, a record with a checksum, and a module that refuses to start on tables behind it.**

**Guide:** [Migrating the database](../guide/migrations.md) · **Reference:** [`migrate`](../reference/migrate.md), [`pg/migrate`](../reference/pgmigrate.md)

## Overview

An application on Postgres runs three kinds of tables through one runner: its own, read from a folder of SQL files with `migrate.FS(name, fsys, dir)`, and those of the stores and queues (`pg/jobs`, `pg/session`, `pg/ratelimit`, `pg/cache`), each a Component that brings its set from a `Migrations()` method. The core says what a migration is and holds no driver; the module `pg/migrate` applies them on Postgres, and an application never calls it: the `*pg.Pool` it gives to `app.Manage` is the app's Migrator and runs every set at start, and an app on a plain `*pgxpool.Pool` gives `pg/migrate.Migrator(pool)`, which does the same.

```text
main
  app.Manage(pool, migrate.FS("app", files, "migrations"), jobs, sessions)
app.ListenAndServe: bind, then before any route runs
  pool.Migrate(ctx, every set of every Component, in Manage order)      pg/migrate.Run on a connection of its own, no statement_timeout
    every set already applied: read bites_migrations, no lock, no write, return
    every Set checked (names, versions 1..n, SQL)            -> error, nothing applied
    for each Set, for each version not recorded, one transaction:
      pg_try_advisory_xact_lock('bites/pgmigrate')           tried again until held, so none waits in a transaction
      CREATE TABLE IF NOT EXISTS bites_migrations
      read the Set's recorded versions                       a changed checksum -> error naming the version
      the version's SQL, then its row (set_name, version, checksum)
      commit                                                 a failure rolls back this version alone
      lock_timeout 3 s after the lock; 55P03: rolled back, tried again, 5 times
    a file that starts -- bites:no-transaction: one connection, session lock, its statement, then its row
  every Check, in Manage order
    each module's Component reads its Set's version once     behind -> Set.Behind's error, naming where the set is applied
```

## Rules

1. **A migration only goes forward and never changes once applied.** A change is a new version; a runner compares the checksum of every recorded version and refuses one that differs. [ADR 0098](../adr/0098-a-schema-migration-is-a-numbered-set-the-core-describes-and-a-module-runs.md)
2. **The core describes, a module runs.** `migrate` is standard library only and has no SQL to run; `pg/migrate` is the runner for Postgres, `pg.Pool.Migrate` is `pg/migrate.Run` on itself, and a runner for another database would read the same Sets. `pg/migrate.Run` stays for a program that is not an app, such as a migration tool a deploy runs before the instances start. [ADR 0098](../adr/0098-a-schema-migration-is-a-numbered-set-the-core-describes-and-a-module-runs.md), [ADR 0006](../adr/0006-no-third-party-dependency-in-the-core.md)
3. **Instances that start together apply each version once and none fails on another's work**: one advisory lock for every migration of a database, the record read after it. Checked by the spec `specs/pgmigrate-run`. [ADR 0098](../adr/0098-a-schema-migration-is-a-numbered-set-the-core-describes-and-a-module-runs.md), [ADR 0096](../adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)
4. **A module that keeps tables is a Component that brings one Set and refuses to start behind it.** It has a `Migrations() migrate.Set` method, so `app.Manage(store)` is all an application writes, and its `Check` returns the one error of `Set.Behind`, which names where the set is applied; a `migrate.Set` given to `Manage` is a Component itself. It depends on the core for the types, never on the runner. An app that gives `Manage` a set and no pool, or two pools, is refused by `app.Check`. A store on a second database (`MigrationTarget`) has its set applied there, when that pool's `Secondary()` is given, and is refused when it is not. [ADR 0079](../adr/0079-services-start-after-the-app-binds-and-stop-in-reverse-around-shutdown.md), [ADR 0098](../adr/0098-a-schema-migration-is-a-numbered-set-the-core-describes-and-a-module-runs.md), [ADR 0095](../adr/0095-a-job-queue-in-postgres-is-a-module-whose-jobs-are-claimed-under-a-lease-and-delivered-at-least-once.md), [ADR 0082](../adr/0082-a-postgres-session-store-is-a-module.md), [ADR 0085](../adr/0085-a-postgres-rate-limit-store-is-a-module.md)
5. **A folder of migrations that cannot work is a panic naming the file** when the program starts, as a Registration mistake is. [ADR 0098](../adr/0098-a-schema-migration-is-a-numbered-set-the-core-describes-and-a-module-runs.md), [ADR 0007](../adr/0007-mistakes-are-refused-at-registration.md)
6. **A migration never queues the traffic of its table, and a run with nothing to do writes nothing.** Each version runs under a `lock_timeout` of 3 seconds after it holds the lock and is tried again up to 5 times; the run reads the record without a lock first and returns when every set is applied, so a least-privilege role starts after a deploy job; the run has a connection and a time limit of its own (the app's `ComponentTimeout`), not the request pool's 30 seconds. [ADR 0098](../adr/0098-a-schema-migration-is-a-numbered-set-the-core-describes-and-a-module-runs.md)
7. **A statement that cannot run in a transaction is a file that says so.** `-- bites:no-transaction` on the first line, one statement written to run again (`CREATE INDEX CONCURRENTLY IF NOT EXISTS`), run alone under a session lock that is tried again and never waited for in the database, so the build does not deadlock with a second instance; an invalid index a failed build left is dropped before it runs again. `CheckIndexes` advises this file. [ADR 0098](../adr/0098-a-schema-migration-is-a-numbered-set-the-core-describes-and-a-module-runs.md)

8. **A version that would not run as written is refused before it runs**: a `BEGIN`, `COMMIT` or `ROLLBACK` of its own, and a directive of goose or dbmate, whose down part would run after its up part. A version already recorded is not looked at. [ADR 0098](../adr/0098-a-schema-migration-is-a-numbered-set-the-core-describes-and-a-module-runs.md)

## Decisions

| ADR | What it decides |
|---|---|
| [0098](../adr/0098-a-schema-migration-is-a-numbered-set-the-core-describes-and-a-module-runs.md) | `migrate` in the core, `pg/migrate` the runner, `bites_migrations` with checksums, the modules' Sets, forward only |
| [0095](../adr/0095-a-job-queue-in-postgres-is-a-module-whose-jobs-are-claimed-under-a-lease-and-delivered-at-least-once.md) | the versions of `pg/jobs`' tables and its check at start |
| [0082](../adr/0082-a-postgres-session-store-is-a-module.md), [0085](../adr/0085-a-postgres-rate-limit-store-is-a-module.md) | the tables of `pg/session` and `pg/ratelimit`, version 1 of each |
| [0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md) | why the runner is a package of the pg module |

## Open questions

- **A runner for MySQL** waits for an application on one. SQLite's is built: `sqlite.Pool.Migrate` applies the same `Set`s in the module, with the record table in `bites_migrations` ([ADR 0122](../adr/0122-sqlite-is-a-module-of-its-own-with-pgs-shape-over-database-sql-and-modernc.md)). `Set.Behind`'s message still names `pg/migrate` and `pg.Pool`, which is wrong for a SQLite application.
- **A pool reached through a Provider and a query layer**, the rest of the roadmap's database layer, are not decided by this.
