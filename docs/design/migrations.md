# Migrations

**How the tables of an application and of the modules that keep tables reach the version their code needs: a numbered Set the core describes, a runner per driver, a record with a checksum, and a module that refuses to start on tables behind it.**

**Guide:** [Migrating the database](../guide/migrations.md) · **Reference:** [`migrate`](../reference/migrate.md), [`pgmigrate`](../reference/pgmigrate.md)

## Overview

An application on Postgres runs three kinds of tables through one runner: its own, read from a folder of SQL files with `migrate.FS`, and those of `pgjobs`, `pgsession` and `pgratelimit`, each given by a `Migrations()` method. The core says what a migration is and holds no driver; the module `pgmigrate` applies them on Postgres before the app starts.

```text
main
  pgmigrate.Run(ctx, pool, migrate.FS("app", sub), jobs.Migrations(), sessions.Migrations())
    every Set checked (names, versions 1..n, SQL)            -> error, nothing applied
    for each Set, for each version not recorded, one transaction:
      pg_advisory_xact_lock('bites/pgmigrate')               instances wait for one another
      CREATE TABLE IF NOT EXISTS bites_migrations
      read the Set's recorded versions                       a changed checksum -> error naming the version
      the version's SQL, then its row (set_name, version, checksum)
      commit                                                 a failure rolls back this version alone
  app.Start
    each module's Service reads its Set's version once       behind -> Set.Behind's error, naming pgmigrate.Run
```

## Rules

1. **A migration only goes forward and never changes once applied.** A change is a new version; a runner compares the checksum of every recorded version and refuses one that differs. [ADR 0098](../adr/0098-a-schema-migration-is-a-numbered-set-the-core-describes-and-a-module-runs.md)
2. **The core describes, a module runs.** `migrate` is standard library only and has no SQL to run; `pgmigrate` is the runner for Postgres, and a runner for another database would read the same Sets. [ADR 0098](../adr/0098-a-schema-migration-is-a-numbered-set-the-core-describes-and-a-module-runs.md), [ADR 0006](../adr/0006-no-third-party-dependency-in-the-core.md)
3. **Instances that start together apply each version once and none fails on another's work**: one advisory lock for every migration of a database, the record read after it. Checked by the spec `specs/pgmigrate-run`. [ADR 0098](../adr/0098-a-schema-migration-is-a-numbered-set-the-core-describes-and-a-module-runs.md), [ADR 0096](../adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)
4. **A module that keeps tables gives one Set and refuses to start behind it**, with the one error of `Set.Behind`; it depends on the core for the types, never on the runner. [ADR 0098](../adr/0098-a-schema-migration-is-a-numbered-set-the-core-describes-and-a-module-runs.md), [ADR 0095](../adr/0095-a-job-queue-in-postgres-is-a-module-whose-jobs-are-claimed-under-a-lease-and-delivered-at-least-once.md), [ADR 0082](../adr/0082-a-postgres-session-store-is-a-module.md), [ADR 0085](../adr/0085-a-postgres-rate-limit-store-is-a-module.md)
5. **A folder of migrations that cannot work is a panic naming the file** when the program starts, as a Registration mistake is. [ADR 0098](../adr/0098-a-schema-migration-is-a-numbered-set-the-core-describes-and-a-module-runs.md), [ADR 0007](../adr/0007-mistakes-are-refused-at-registration.md)

## Decisions

| ADR | What it decides |
|---|---|
| [0098](../adr/0098-a-schema-migration-is-a-numbered-set-the-core-describes-and-a-module-runs.md) | `migrate` in the core, `pgmigrate` the runner, `bites_migrations` with checksums, the modules' Sets, forward only |
| [0095](../adr/0095-a-job-queue-in-postgres-is-a-module-whose-jobs-are-claimed-under-a-lease-and-delivered-at-least-once.md) | the versions of `pgjobs`' tables and its check at `Start` |
| [0082](../adr/0082-a-postgres-session-store-is-a-module.md), [0085](../adr/0085-a-postgres-rate-limit-store-is-a-module.md) | the tables of `pgsession` and `pgratelimit`, version 1 of each |
| [0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md) | why the runner is a module with its own `go.mod` |

## Open questions

- **A version that runs outside a transaction**, for `CREATE INDEX CONCURRENTLY` on a large table, is not built; it waits for an application whose table is too large to lock for an index.
- **A runner for another database** (MySQL, SQLite) waits for an application on one.
- **A pool reached through a Provider and a query layer**, the rest of the roadmap's database layer, are not decided by this.
