# Migrating the database

**Keep the schema as numbered SQL files and give them to `app.Manage` with the pool: they are applied, with the tables of the modules you use, before the app serves.**

**Reference:** [`migrate`](../reference/migrate.md), [`pg`](../reference/pg.md#pgpoolmigrate), [`pg/migrate`](../reference/pgmigrate.md) · **Design:** [Migrations](../design/migrations.md)

The core describes a migration ([`migrate`](../reference/migrate.md)). The `pg.Pool` applies migrations on Postgres at start. The module `github.com/nevindra/bites/modules/pg/migrate` is the runner behind it.

The modules that keep tables bring theirs: `pg/jobs`, `pg/session` and `pg/ratelimit` each give a set when you `Manage` them.

## Your own tables

Put one SQL file per version in a folder and embed it.

<!-- compiles: decls -->
```go
//go:embed migrations/*.sql
var files embed.FS

var migrations = migrate.FS("app", files, "migrations")
```

Files are named `0001_create_users.sql`, `0002_add_email.sql`. Numbers start at 1 with none missing, so the runner never skips an out-of-order file merged from another branch; renumber unapplied branch files to the next number before merging. The words after the number are lowercase letters, digits and underscores.

These panic at start, naming the line of the call and the file:

- a folder that is missing or has no `.sql` file
- a file named otherwise
- two files of one number
- a number missing
- an empty file

## Running them

Give the set to `app.Manage` after the pool.

<!-- compiles-with: var cfg struct{ DatabaseURL bites.Secret } -->
<!-- compiles: body -->
```go
import pgsession "github.com/nevindra/bites/modules/pg/session"

db := pg.Open(cfg.DatabaseURL, pg.Options{})
app.Manage(db, migrations, jobs.New(db), pgsession.New(db))
```

The pool applies every set the app is given, yours and the modules', before any `Check` and before the app serves its first request.

- Each version runs in a transaction of its own and is recorded in `bites_migrations`. Starting again changes nothing.
- Instances that start together wait for one another and apply each version once.
- A version holds no `BEGIN`, `COMMIT` or `ROLLBACK`. One that does is refused before it runs.
- A goose or dbmate file is refused too. Remove its `+goose` or `migrate:` lines and its down part.
- A version that fails rolls back alone and the start fails with an error naming the set and the version. The versions before it stay applied, so fix the file and start again.
- Each applied version is logged at Info.
- A run on a database that is already at your versions reads `bites_migrations` and writes nothing, so a role that may not create tables starts after a deploy job applied them.
- Migrations run on a connection of their own with no statement timeout, and each version gives up on a table lock after **3 s** and tries again, up to **5** times.
- The run is bounded by `Options.ComponentTimeout`, **30 s** by default. For a migration that takes longer, raise it, or apply the migrations before the deploy.
- An app given a set and no `pg.Pool` is refused by `app.Check`, naming the set. So is an app with two pools.

A module's Component refuses to start on tables behind its set, naming what to do. An app whose set was never given to `Manage` fails at start, not at its first job.

In a test, `pgtest.Open(t)` makes a pool on a fresh schema. `pgtest.Migrate(t, pool, migrations)` applies the same sets, so the test sees the tables the app has.

A program that is not an app, such as a migration tool a deploy runs before the instances start, calls `pgmigrate.Run(ctx, pool, migrations)` itself.

An app that runs `pg/migrate.Run` itself still gives `Manage` a `Migrator`. A store that brings a set, such as `pg/session.Store`, needs one. Without it `app.Check` refuses with `no Component is a Migrator to run them: give Manage the database pool that runs them`. The Migrator then finds the sets already applied and writes nothing.

### A plain pgxpool

An app that holds a `*pgxpool.Pool` and not a `pg.Pool` gives `Manage` [`pgmigrate.Migrator(pool)`](../reference/pgmigrate.md#pgmigratemigrator).

<!-- compiles: body -->
```go
import (
	pgmigrate "github.com/nevindra/bites/modules/pg/migrate"
	pgsession "github.com/nevindra/bites/modules/pg/session"
)

pool, err := pgxpool.New(ctx, cfg.DatabaseURL.Reveal()) // a bites.Secret
if err != nil {
	log.Fatal(err)
}
app.Manage(pgmigrate.Migrator(pool), migrations, pgsession.New(pool))
```

It behaves as the `pg.Pool` does.

- It runs on a connection of its own with no statement timeout, closed after the run.
- A version marked `-- bites:no-transaction` gets that connection to itself.
- Close the pool yourself: the Migrator does not own it.
- Given a `*pgx.Conn` it runs on that connection as it is, and a timeout of the connection's own applies.

## Changing a table

Add a file. Never edit one that ran.

The runner keeps the checksum of each applied file. It stops at one whose text changed, a space or a comment included, saying which version and what to add instead. A change of line endings alone (`\r\n` for `\n`) is not a change.

There is no down migration. To undo a change, add a version that undoes it.

During a rolling deploy the new code applies the new version and old instances keep running. A set recorded at a higher version than the code knows is left alone, and the old instances' Components start.

## Without a transaction

An index on a large table is built without blocking writes. Start the file with `-- bites:no-transaction` and give it one statement.

```sql
-- bites:no-transaction
CREATE INDEX CONCURRENTLY IF NOT EXISTS orders_created_at_id_idx ON orders (created_at, id)
```

- It runs alone, on one connection, under a lock, then it is recorded. A crash between the two runs it again, so write it to be repeated.
- An invalid index that a failed build left is dropped before the next try.
- More than one statement fails: Postgres runs them in a transaction.
- `pg/migrate.Run` needs a `*pgx.Conn` or a `*pgxpool.Pool` for it. `pgtest.Check` and the `check` command advise exactly this file for a Feed with no index.

## External migration tools

To manage module tables with goose, Atlas or sqlc instead of `bites_migrations`, set `ExternalSchema: true` on each Postgres store (`pg/jobs`, `pg/ratelimit`, `pg/session`, `pg/cache`, `pg/idempotency`).

<!-- compiles-with: var pool *pg.Pool -->
<!-- compiles: body -->
```go
import pgsession "github.com/nevindra/bites/modules/pg/session"

queue := jobs.NewWith(pool, jobs.Options{ExternalSchema: true})
sessions := pgsession.NewWith(pool, pgsession.Options{ExternalSchema: true})
app.Manage(pool, queue, queue.Worker(), sessions)
```

- `app.Manage` skips bites migrations for stores with `ExternalSchema: true` and never creates `bites_migrations`.
- At startup, `Check` verifies via Postgres catalogs that every required table and column exists, failing fast with the table and missing columns if not.
- Read the DDL for your migration files from the package-level `Migrations()` function, such as `jobs.Migrations()` or `session.Migrations()`.

## What it does not do

- **Another database than Postgres** has no runner yet.
- **External tools for your own tables** keep managing your tables alongside `bites_migrations`, or manage module tables too with `ExternalSchema: true`.
