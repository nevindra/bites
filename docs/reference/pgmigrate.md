# pgmigrate

**The module that applies the migrations of bites on Postgres: the sets of the modules that keep tables and the application's own, each version in a transaction of its own under an advisory lock, recorded with its checksum, so instances that start together apply it once and a changed migration is refused.**

**Guide:** [Migrating the database](../guide/migrations.md) · **Design:** [Migrations](../design/migrations.md)

An application does not call this module: it gives its sets to `app.Manage` and the [`pg.Pool`](./pg.md#pgpoolmigrate) it manages calls `Run` for it at start, before any `Check`. `Run` is for a program that is not an app, such as a migration tool a deploy runs before the instances start.

`github.com/nevindra/bites/modules/pgmigrate` is a module of its own ([ADR 0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md)), so the core carries none of it. It depends on `github.com/jackc/pgx/v5` at v5.10.0. Its names are not checked by the documentation tests, which read the root, `bitetest`, `stdhttp` and `migrate`; its own tests are run with `cd modules/pgmigrate && go test ./...`, and the tests that need a database run when `BITES_PG_URL` names one and are skipped, with a message naming it, otherwise. The decision is [ADR 0098](../adr/0098-a-schema-migration-is-a-numbered-set-the-core-describes-and-a-module-runs.md); the types are the core's [`migrate`](./migrate.md).

```go
err := pgmigrate.Run(ctx, pool, migrate.FS("app", files, "migrations"), jobs.Migrations(), sessions.Migrations())
if err != nil {
	log.Fatal(err) // in a migration tool: a failed migration stops the deploy
}
```

The record, made by the first `Run`:

```sql
CREATE TABLE IF NOT EXISTS bites_migrations (
	set_name   text NOT NULL,
	version    integer NOT NULL,
	checksum   text NOT NULL,
	applied_at timestamptz NOT NULL DEFAULT now(),
	PRIMARY KEY (set_name, version)
);
```

### `pgmigrate.Run`

```go
func Run(ctx context.Context, db DB, sets ...migrate.Set) error
```

Run applies, set by set in the order given, every migration the database has not recorded, and returns once all are applied. Each version is one transaction: the advisory lock `bites/pgmigrate`, the record table made if it is missing, a read of the set's recorded versions, the next version's SQL and its record. An instance that waited for another's lock finds the version applied and goes on; a version that fails rolls back alone and the ones before it stay applied. Each applied version is logged on the app's logger (`bites.Logger` of the ctx, `slog.Default` outside a Service's life) at Info, `pgmigrate: applied` with the set and the version.

It returns an error and applies nothing for a set `migrate.Set.Check` refuses and for two sets of one name. It stops with an error naming the set and the version at a recorded migration whose checksum differs from the code's (`version 2 was changed after it was applied ... bring its SQL back and add the change as version 4`), at a version missing from the record, and at a migration that fails. A set recorded at a higher version than the code's (an older instance during a rolling deploy) is logged at Info and left as it is. A statement that cannot run in a transaction, such as `CREATE INDEX CONCURRENTLY`, fails unless its file is marked [`pgmigrate.NoTransaction`](#pgmigratenotransaction).

When every set is already applied, `Run` only reads `bites_migrations`: it takes no lock and writes nothing, so a role that may not create tables starts after a deploy job applied the migrations. Otherwise each version runs under a `lock_timeout` of 3 seconds once it holds the lock, and a version whose statement cannot take its table lock is rolled back and tried again, up to 5 times with a wait that grows, so a migration waiting behind a long read does not queue the traffic of its table; after the fifth the error says so. `Run` sets no `statement_timeout`: the DB given decides. The pool of `pg.Open` has 30 seconds, which is why [`Pool.Migrate`](./pg.md#pgpoolmigrate) runs on a connection of its own and a deploy job that applies a longer migration gives `Run` a `*pgx.Conn`.

### `pgmigrate.NoTransaction`

```go
const NoTransaction = "-- bites:no-transaction"
```

NoTransaction is the first line of a migration file that runs outside a transaction. The file holds one statement, written to run again, since the statement and its record in `bites_migrations` are two steps:

```sql
-- bites:no-transaction
CREATE INDEX CONCURRENTLY IF NOT EXISTS orders_created_at_id_idx ON orders (created_at, id)
```

It runs alone on one connection under a session advisory lock, then its record is written. Before it runs, an invalid index a failed build left, whose name the file's SQL holds, is dropped (`DROP INDEX CONCURRENTLY IF EXISTS`, logged at Warn), since `IF NOT EXISTS` takes it for the index. A file with several statements runs them in the implicit transaction Postgres gives a multi-statement query, so `CONCURRENTLY` fails in it. `Run` needs one connection for it: a `*pgx.Conn`, or a DB with the `Acquire` method of a `*pgxpool.Pool`. Any other DB, a `*pg.Pool` or a transaction, is refused with `the DB given to Run is a ..., which is not one connection`; `Pool.Migrate` gives it its own.

### `pgmigrate.DB`

```go
type DB interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}
```

DB is what `Run` applies migrations through: the one method it calls, `Begin`, since each version is a transaction of its own and its advisory lock (`pg_try_advisory_xact_lock`, tried again until it is held, never waited for inside a transaction, so a `NoTransaction` version cannot deadlock with it) ends with it, so no pooled connection has to be held. A `*pg.Pool`, a `*pgxpool.Pool`, a `*pgx.Conn` and a `pg.DB` all satisfy it. `Run` takes it as an argument: there is no Options.
