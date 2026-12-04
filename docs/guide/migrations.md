# Migrating the database

**Keep the schema of your tables as numbered SQL files and give them to `app.Manage` with the pool: they are applied, with the tables of the modules you use, before the app serves: once for all instances, in order, and refused when an applied file was changed.**

**Reference:** [`migrate`](../reference/migrate.md), [`pg`](../reference/pg.md#pgpoolmigrate), [`pgmigrate`](../reference/pgmigrate.md) · **Design:** [Migrations](../design/migrations.md)

The core describes a migration ([`migrate`](../reference/migrate.md)), the `pg.Pool` applies migrations on Postgres when the app starts, and the module `github.com/nevindra/bites/modules/pgmigrate` is the runner behind it ([ADR 0098](../adr/0098-a-schema-migration-is-a-numbered-set-the-core-describes-and-a-module-runs.md)). The modules that keep tables bring theirs: `pgjobs`, `pgsession` and `pgratelimit` each give a set when you `Manage` them.

## Your own tables

**Put one SQL file per version in a folder and embed it**: `0001_create_users.sql`, `0002_add_email.sql`, numbered from 1 with none missing, the words after the number in lowercase letters, digits and underscores. A folder that is missing or has no `.sql` file, a file named otherwise, two files of one number, a number missing or an empty file is a panic naming the line of the call and the file when the program starts.

```go
//go:embed migrations/*.sql
var files embed.FS

var migrations = migrate.FS("app", files, "migrations")
```

## Running them

**Give the set to `app.Manage` after the pool:** the pool applies every set the app is given, yours and the modules', before any `Check` and before the first connection is accepted.

```go
db := pg.Open(cfg.DatabaseURL, pg.Options{})
app.Manage(db, migrations, pgjobs.New(db), pgsession.New(db))
```

Each version runs in a transaction of its own and is recorded in `bites_migrations`, so starting again changes nothing, and instances that start together wait for one another and apply each version once. A version that fails rolls back alone and the start fails with an error naming the set and the version; the versions before it stay applied, so fix the file and start again. Each applied version is logged at Info. An app that is given a set and no `pg.Pool` is refused by `app.Check`, naming the set, and so is an app with two pools.

A module's Component refuses to start on tables behind its set, naming what to do, so an app whose set was never given to `Manage` fails at start rather than at its first job.

In a test, `pgtest.Open(t)` makes a pool on a fresh schema and `pgtest.Migrate(t, pool, migrations)` applies the same sets, so the test sees the tables the app has.

A program that is not an app, such as a migration tool a deploy runs before the instances start, calls `pgmigrate.Run(ctx, pool, migrations)` itself.

## Changing a table

**Add a file; never edit one that ran.** The runner keeps the checksum of each applied file and stops at one whose text changed, a space or a comment included, saying which version and what to add instead. There is no down migration: to undo a change, add a version that undoes it.

During a rolling deploy the new code applies the new version and old instances keep running: a set recorded at a higher version than the code knows is left alone, and the old instances' Components start.

## What it does not do

- **`CREATE INDEX CONCURRENTLY`** cannot run in a transaction, so it fails; create such an index by hand.
- **Another database than Postgres** has no runner yet.
- **A migration tool you already use** (goose, Atlas) keeps your own tables; give the modules' sets to `app.Manage` beside it, since their record is the runner's.
