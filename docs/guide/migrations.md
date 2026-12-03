# Migrating the database

**Keep the schema of your tables as numbered SQL files and apply them, with the tables of the modules you use, before the app starts: once for all instances, in order, and refused when an applied file was changed.**

**Reference:** [`migrate`](../reference/migrate.md), [`pgmigrate`](../reference/pgmigrate.md) · **Design:** [Migrations](../design/migrations.md)

The core describes a migration ([`migrate`](../reference/migrate.md)) and the module `github.com/nevindra/bites/modules/pgmigrate` applies migrations on Postgres ([ADR 0098](../adr/0098-a-schema-migration-is-a-numbered-set-the-core-describes-and-a-module-runs.md)). The modules that keep tables give theirs: `pgjobs.Client.Migrations`, `pgsession.Store.Migrations` and `pgratelimit.Store.Migrations`.

## Your own tables

**Put one SQL file per version in a folder and embed it**: `0001_create_users.sql`, `0002_add_email.sql`, numbered from 1 with none missing, the words after the number in lowercase letters, digits and underscores. A file named otherwise, two files of one number, a number missing or an empty file is a panic naming the file when the program starts.

```go
//go:embed migrations/*.sql
var migrations embed.FS

func appMigrations() migrate.Set {
	sub, _ := fs.Sub(migrations, "migrations")
	return migrate.FS("app", sub)
}
```

## Running them

**Call `pgmigrate.Run` in `main`, after the pool and before the app starts, with your set and every module's:**

```go
pool, err := pgxpool.New(ctx, os.Getenv("DATABASE_URL"))
jobs := pgjobs.New(pgjobs.Options{Pool: pool})
sessions := pgsession.New(pgsession.Options{Pool: pool})
if err := pgmigrate.Run(ctx, pool, appMigrations(), jobs.Migrations(), sessions.Migrations()); err != nil {
	log.Fatal(err)
}
```

Each version runs in a transaction of its own and is recorded in `bites_migrations`, so running `Run` again changes nothing, and instances that start together wait for one another and apply each version once. A version that fails rolls back alone and `Run` returns an error naming the set and the version; the versions before it stay applied, so fix the file and start again. Each applied version is logged at Info.

A module's Service refuses to start on tables behind its set, naming what to run, so an app that forgot `Run` fails at start rather than at its first job.

## Changing a table

**Add a file; never edit one that ran.** `Run` keeps the checksum of each applied file and stops at one whose text changed, a space or a comment included, saying which version and what to add instead. There is no down migration: to undo a change, add a version that undoes it.

During a rolling deploy the new code applies the new version and old instances keep running: a set recorded at a higher version than the code knows is left alone, and the old instances' Services start.

## What it does not do

- **`CREATE INDEX CONCURRENTLY`** cannot run in a transaction, so it fails; create such an index by hand.
- **Another database than Postgres** has no runner yet.
- **A migration tool you already use** (goose, Atlas) keeps your own tables; run the modules' sets with `pgmigrate.Run` beside it, since their record is `pgmigrate`'s.
