# pg/migrate

**The module that applies the migrations of bites on Postgres: the sets of the modules that keep tables and the application's own, each version in a transaction of its own under an advisory lock, recorded with its checksum, so instances that start together apply it once and a changed migration is refused.**

**Guide:** [Migrating the database](../guide/migrations.md) · **Design:** [Migrations](../design/migrations.md)

An application does not call `Run`: it gives its sets to `app.Manage` and the [`pg.Pool`](./pg.md#pgpoolmigrate) it manages calls `Run` for it at start, before any `Check`; an app with a plain `*pgxpool.Pool` gives [`Migrator(pool)`](#pgmigratemigrator) instead. `Run` is for a program that is not an app, such as a migration tool a deploy runs before the instances start.

`github.com/nevindra/bites/modules/pg/migrate` is a package of the `modules/pg` module ([ADR 0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md)), so the core carries none of it. It depends on `github.com/jackc/pgx/v5` at v5.10.0. Its names are not checked by the documentation tests, which read the root, `bitetest`, `stdhttp` and `migrate`; its own tests are run with `cd modules/pg/migrate && go test ./...`, and the tests that need a database run when `BITES_PG_URL` names one and are skipped, with a message naming it, otherwise. The decision is [ADR 0098](../adr/0098-a-schema-migration-is-a-numbered-set-the-core-describes-and-a-module-runs.md); the types are the core's [`migrate`](./migrate.md).

<!-- compiles-with: var pool pgmigrate.DB; var files fs.FS; var sessions interface{ Migrations() migrate.Set } -->
<!-- compiles: body -->
```go
import pgmigrate "github.com/nevindra/bites/modules/pg/migrate"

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

### `pg/migrate.Run`

```go
func Run(ctx context.Context, db DB, sets ...migrate.Set) error
```

Run applies, set by set in the order given, every migration the database has not recorded, and returns once all are applied. Each version is one transaction: the advisory lock `bites/pgmigrate`, the record table made if it is missing, a read of the set's recorded versions, the next version's SQL and its record. An instance that waited for another's lock finds the version applied and goes on; a version that fails rolls back alone and the ones before it stay applied. Each applied version is logged on the app's logger (`bites.Logger` of the ctx, `slog.Default` outside a Service's life) at Info, `pg/migrate: applied` with the set and the version.

It returns an error and applies nothing for a set `migrate.Set.Check` refuses and for two sets of one name. It stops with an error naming the set and the version at a recorded migration whose checksum differs from the code's (`version 2 was changed after it was applied ... bring its SQL back and add the change as version 4`), at a version missing from the record, and at a migration that fails. A set recorded at a higher version than the code's (an older instance during a rolling deploy) is logged at Info and left as it is. A version with a statement that begins or ends a transaction, or with a directive of goose or dbmate, is not run ([`migrate.Migration.Check`](./migrate.md#migratemigrationcheck)); one the database has recorded is not looked at. A statement that cannot run in a transaction, such as `CREATE INDEX CONCURRENTLY`, fails unless its file is marked [`pg/migrate.NoTransaction`](#pgmigratenotransaction).

When every set is already applied, `Run` only reads `bites_migrations`: it takes no lock and writes nothing, so a role that may not create tables starts after a deploy job applied the migrations. Otherwise each version runs under a `lock_timeout` of 3 seconds once it holds the lock, and a version whose statement cannot take its table lock is rolled back and tried again, up to 5 times with a wait that grows, so a migration waiting behind a long read does not queue the traffic of its table; after the fifth the error says so. `Run` sets no `statement_timeout`: the DB given decides. The pool of `pg.Open` has 30 seconds, which is why [`Pool.Migrate`](./pg.md#pgpoolmigrate) runs on a connection of its own and a deploy job that applies a longer migration gives `Run` a `*pgx.Conn`.

### `pg/migrate.Migrator`

```go
func Migrator(db DB) bites.Migrator
```

Migrator returns the Component that runs the migration sets of an application on `db`, for one that holds a `*pgxpool.Pool` of its own and not a [`pg.Pool`](./pg.md#pgpoolmigrate), whose `Migrate` already does this. Give it to `app.Manage` beside the Components that bring sets, and the app applies them through [`Run`](#pgmigraterun) at start, before any `Check`. An app has one `Migrator`: `app.Check` refuses a second, and a Component that brings a set when none is given. The Migrator does not own `db`: the application closes its pool.

Given a `*pgxpool.Pool`, it runs on one connection of its own, opened for the migrations and closed after them, with `statement_timeout` set to 0 and no tracer, as `pg.Pool.Migrate` does. A statement that takes minutes is not stopped by a timeout the pool sets on every connection, a version marked `NoTransaction` has the one connection it needs, and the waits for another instance's lock hold no connection the app serves requests on. Given any other `DB` (a `*pgx.Conn`) it runs on `db` as it is, and a timeout of `db`'s own applies. What bounds a run is the context the app gives, whose limit is `Options.ComponentTimeout` (**30 seconds** unless set): a migration that outlasts it fails with an error that says to raise the option or to apply the migrations before the deploy with `Run` in a job. A nil `db` panics at the call. Allocations: none per request; it runs once, at start.

<!-- compiles-with: var cfg struct{ DatabaseURL bites.Secret }; var migrations migrate.Set -->
<!-- compiles: body -->
```go
import pgmigrate "github.com/nevindra/bites/modules/pg/migrate"

pool, err := pgxpool.New(ctx, cfg.DatabaseURL.Reveal()) // a bites.Secret
if err != nil {
	log.Fatal(err)
}
app.Manage(pgmigrate.Migrator(pool), migrations)
```

### `pg/migrate.NoTransaction`

```go
const NoTransaction = "-- bites:no-transaction"
```

NoTransaction is the first line of a migration file that runs outside a transaction. The file holds one statement, written to run again, since the statement and its record in `bites_migrations` are two steps:

```sql
-- bites:no-transaction
CREATE INDEX CONCURRENTLY IF NOT EXISTS orders_created_at_id_idx ON orders (created_at, id)
```

It runs alone on one connection under a session advisory lock, then its record is written. While another instance holds the lock it is tried again, after a pause that grows from 20 ms to half a second, with no statement open: a statement waiting for the lock would hold a snapshot, which `CREATE INDEX CONCURRENTLY` waits for, and the two instances would deadlock. Before a `CREATE INDEX CONCURRENTLY` runs, an invalid index left by a failed build of it, of the name and on the table the statement gives, is dropped (`DROP INDEX CONCURRENTLY IF EXISTS`, logged at Warn), since `IF NOT EXISTS` takes it for the index. A file with several statements runs them in the implicit transaction Postgres gives a multi-statement query, so `CONCURRENTLY` fails in it. `Run` needs one connection for it: a `*pgx.Conn`, or a DB with the `Acquire` method of a `*pgxpool.Pool`. Any other DB, a `*pg.Pool` or a transaction, is refused with `the DB given to Run is a ..., which is not one connection`; `Pool.Migrate` gives it its own.

### `pg/migrate.DB`

```go
type DB interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}
```

DB is what `Run` applies migrations through: the one method it calls, `Begin`, since each version is a transaction of its own and its advisory lock (`pg_try_advisory_xact_lock`, tried again until it is held, never waited for inside a transaction, as a `NoTransaction` version's session lock is not either, so its `CREATE INDEX CONCURRENTLY` cannot deadlock with a waiting instance) ends with it, so no pooled connection has to be held. A `*pg.Pool`, a `*pgxpool.Pool`, a `*pgx.Conn` and a `pg.DB` all satisfy it. `Run` takes it as an argument: there is no Options.
