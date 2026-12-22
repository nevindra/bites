# pg/idempotency

**The module that keeps the claims and answers of `bites/idempotency` in Postgres as an `idempotency.Store`, so instances behind one balancer share them: one row a key in a logged table made by a `Migrations()` Set, a claim that is one statement atomic across every instance, a release that names the claim's token, and a `Run` that deletes ended rows.**

**Guide:** [Idempotency keys](../guide/idempotency.md#two-instances) · **Design:** [Middleware and Providers](../design/middleware-and-providers.md)

`github.com/nevindra/bites/modules/pg/idempotency` is a package of the `modules/pg` module ([ADR 0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md)) that depends on `github.com/jackc/pgx/v5` and on [`modules/pg`](./pg.md) (the `pg.DB` the Store runs on). Its tests run when `BITES_PG_URL` names a Postgres (`postgres://postgres:pg@127.0.0.1:55433/postgres`) and are skipped, with a message naming it, otherwise. The decision is [ADR 0118](../adr/0118-an-idempotency-store-shared-by-instances-is-a-module-for-postgres-and-one-for-redis-held-to-the-idempotency-spec.md). It passes [`bitetest.TestIdempotencyStore`](./bitetest.md#bitetesttestidempotencystore) and is held to `specs/idempotency` by its conformance and mutations.

<!-- compiles-with: var url bites.Secret; func createPayment(context.Context, struct{}) (bites.NoContent, error) { return bites.NoContent{}, nil } -->
<!-- compiles: body -->
```go
import pgidempotency "github.com/nevindra/bites/modules/pg/idempotency"

pool := pg.Open(url, pg.Options{})
store := pgidempotency.New(pool) // pgidempotency.NewWith(pool, pgidempotency.Options{Table: "pay_keys"}) for the knobs
app.Manage(pool, store)          // the pool makes the table at start, the Store checks it and sweeps
pay := idempotency.New(idempotency.Options{Required: true, Store: store})
app.Public().Post("/payments", createPayment, bites.Use(pay))
```

The table, as versions 1 and 2 of `Migrations` leave it for the default name:

```sql
CREATE TABLE IF NOT EXISTS "bites_idempotency" (
	key          bytea PRIMARY KEY,
	fingerprint  text NOT NULL,
	token        bytea NULL,
	expires      bigint NOT NULL,
	status       integer NOT NULL DEFAULT 0,
	content_type bytea NOT NULL DEFAULT ''::bytea,
	headers      bytea NULL,
	body         bytea NULL,
	too_large    boolean NOT NULL DEFAULT false
);
CREATE INDEX IF NOT EXISTS "bites_idempotency_expires_idx" ON "bites_idempotency" (expires);
```

What to know before using it:

- **A claim is one statement, atomic across instances.** `Claim` is an `INSERT ... ON CONFLICT (key) DO UPDATE ... WHERE expires <= now` that takes the row's lock: of several instances claiming one key at once exactly one is told `Claimed`. When the key is held it reads the live row with a second statement. `Complete` is one upsert that replaces whatever the key holds, and `Release` a `DELETE ... WHERE key = $1 AND token = $2`, which never removes an answer (it has no token) or a claim another request took after the caller's lapsed.
- **The table is logged**, unlike `pg/cache`'s and `pg/ratelimit`'s: a crash or a failover to a replica keeps every claim, because a claim lost while its request runs lets a retry run beside it. Each `Claim` of a new key and each `Complete` pays a commit, and a `Claim` of a held key too, since it locks the row (see [ADR 0118](../adr/0118-an-idempotency-store-shared-by-instances-is-a-module-for-postgres-and-one-for-redis-held-to-the-idempotency-spec.md) for the measured cost).
- **The `Content-Type` and the headers are bytes.** Any that a handler wrote is kept and replayed as it was, a NUL byte or bytes that are not UTF-8 included.
- **The end is the application's clock**, in microseconds, never Postgres's: instances whose clocks differ by `s` differ in when a claim or an answer ends by `s`.
- **The key is stored as its SHA-256**: the middleware's key is already a hash of the route, the host, the scope and the client's key, and the row has a fixed width whatever a caller passes.
- **The table has no limit on its rows.** It holds the keys written within one `TTL` (24 hours by default) and one sweep, about a row a key; a client that sends a new key on every request writes a row each, so put a [rate limiter](../guide/security.md#limiting-requests) in front.
- **A database out of disk space** (SQLSTATE 53100) is an error that matches `idempotency.ErrStoreFull`, which the middleware answers 503 with `Retry-After`; any other error is a 500 and the handler does not run.
- **`db` is a pool or a connection, never a transaction**: a claim taken in a transaction is seen by the other instances only when it commits.

### `pg/idempotency.New`

```go
func New(db pg.DB) *Store
```

New returns a Store on `db` with the defaults of [`pg/idempotency.Options`](#pgidempotencyoptions): the table `bites_idempotency`, a sweep every ten minutes. It connects nothing and creates nothing: the table is made and checked at start, when the Store is given to `app.Manage` beside the pool. `db` is the application's `*pg.Pool`, or any [`pg.DB`](./pg.md#pgdb); the Store never closes it. It panics, `pg/idempotency.New: <reason>` and `registered at file.go:N` on the next line, when `db` is nil or a nil pointer such as `(*pg.Pool)(nil)`: `db is nil: give the application's pool, such as the *pg.Pool of pg.Open(url, pg.Options{}), or any pg.DB`.

### `pg/idempotency.NewWith`

```go
func NewWith(db pg.DB, o Options) *Store
```

NewWith is `New` with the knobs of `Options`. It panics, `pg/idempotency.NewWith: <reason>` and `registered at file.go:N` on the next line, for each row of this table:

| Mistake | Message begins |
|---|---|
| `db` is nil, or a nil pointer | `db is nil: give the application's pool, such as the *pg.Pool of pg.Open(url, pg.Options{}), or any pg.DB` |
| `Table` is not a plain identifier of at most 50 bytes | `Table "<t>" is not a plain identifier: give letters, digits and underscores, not starting with a digit, at most 50 bytes, or leave it empty for "bites_idempotency"` |
| `SweepEvery` is negative | `SweepEvery is -1s, which is not a time: give a positive duration, or zero for 10m0s` |

### `pg/idempotency.Options`

```go
type Options struct {
	Table          string
	SweepEvery     time.Duration
	Log            *slog.Logger
	ExternalSchema bool
}
```

`Table` is the table the claims and answers are kept in, `bites_idempotency` when empty; two Stores on one table share their keys, which the middleware already keeps apart by route and scope. `SweepEvery` is how often `Run` deletes the rows whose entry has ended, 10 minutes when zero; an ended row is never returned, so the sweep only frees space. `Log` receives each sweep that deleted rows, at Info; nil means `slog.Default()`. A failed sweep is not logged here: [`job.Every`](./app.md#jobevery) logs it at Warn on the app's logger. `ExternalSchema`, when true, tells the Store that its table is created and migrated outside bites (for example by goose, Atlas or sqlc): `Store.Migrations` returns the zero `migrate.Set{}` so `app.Manage` does not run bites migrations or create `bites_migrations`, and `Check` verifies via Postgres catalogs that the table and every required column exist instead of reading `bites_migrations`; zero (`false`) lets `app.Manage` apply `Migrations` and checks `bites_migrations`.

### `pg/idempotency.DefaultTable`

```go
const DefaultTable = "bites_idempotency"
```

DefaultTable is the table used when `Options.Table` is empty.

### `pg/idempotency.DefaultSweepEvery`

```go
const DefaultSweepEvery = 10 * time.Minute
```

DefaultSweepEvery is how often ended rows are deleted when `Options.SweepEvery` is zero.

### `pg/idempotency.Store`

```go
type Store struct { /* unexported */ }
```

Store implements [`idempotency.Store`](./idempotency.md#idempotencystore) over Postgres. Make one with `New`; the zero value is not usable. It is safe for concurrent use, and any number of instances may share a table. A database error is returned wrapped, `pg/idempotency: <operation>: <error>`, and a table that does not exist adds that the Store must be given to `app.Manage` beside the pool.

### `pg/idempotency.Store.Claim`

```go
func (s *Store) Claim(ctx context.Context, c idempotency.Claim) (idempotency.Entry, error)
```

Claim records a claim of `c.Key` with `c.Fingerprint` and `c.Token` until `c.InFlight` from `bites.Now(ctx)`, when the key holds no live entry, and returns `Claimed`; otherwise it returns `Running` with the claim's fingerprint or `Done` with the first request's fingerprint and its answer, field for field. It is one statement for a free key and two for a held one; if the claim it lost to was released between the two, it tries again, up to three times, reading the clock each time. An `InFlight` that is not positive is an error and writes nothing; one under a microsecond is one microsecond.

### `pg/idempotency.Store.Complete`

```go
func (s *Store) Complete(ctx context.Context, c idempotency.Completion) error
```

Complete keeps `c.Answer` with `c.Fingerprint` for `c.Key` until `c.TTL` from `bites.Now(ctx)`, replacing whatever the key holds, a claim of another request included, since the work was done: one upsert. A `TTL` that is not positive is an error and writes nothing; one under a microsecond is one microsecond.

### `pg/idempotency.Store.Release`

```go
func (s *Store) Release(ctx context.Context, key string, token idempotency.Token) error
```

Release removes the claim of `key` when it holds `token`, and nothing else: one `DELETE`. A key held by another claim, a key that holds an answer and a key that holds nothing are left as they are, and none is an error.

### `pg/idempotency.Migrations`

```go
func Migrations(table ...string) migrate.Set
```

Migrations returns the schema of the idempotency table as the [`migrate.Set`](./migrate.md#migrateset) named `pgidempotency/<table>`, without instantiating a `Store`, for startup paths and tools that run `pg/migrate.Run` before constructing Components. Omit `table` (or pass `""`) for `"bites_idempotency"`, or pass one plain identifier matching `Options.Table`. It panics, naming the line, when more than one table is given or the name is not a plain identifier of at most 50 bytes.

### `pg/idempotency.Store.Migrations`

```go
func (s *Store) Migrations() migrate.Set
```

Migrations is the schema of the Store's table as a `migrate.Set` named `pgidempotency/<table>`: version 1 creates the table and its index on `expires`, each statement with `IF NOT EXISTS`, and version 2 makes `content_type` and `headers` `bytea`, rewriting the rows that are there, so no claim and no answer is lost. An instance of code that knows only version 1 cannot keep an answer in a table at version 2: upgrade every instance together. The app applies the set at start when the Store is given to `Manage` beside the pool ([ADR 0098](../adr/0098-a-schema-migration-is-a-numbered-set-the-core-describes-and-a-module-runs.md)). When `Options.ExternalSchema` is true, it returns the zero `migrate.Set{}` so `app.Manage` skips bites migrations; use [`pg/idempotency.Migrations`](#pgidempotencymigrations) to obtain the DDL.

### `pg/idempotency.Store.MigrationTarget`

```go
func (s *Store) MigrationTarget() bites.Migrator
```

MigrationTarget returns the pool of the second database (`pg.Options.Database`) the Store was made on, and nil on the default database's. It makes the Store a [`bites.MigrationTarget`](./app.md#migrationtarget): `app.Manage(db, analytics.Secondary(), store)` applies `Migrations` on the second database. A `DB` of your own, or a transaction, is taken as the default database.

### `pg/idempotency.Store.ComponentName`

```go
func (s *Store) ComponentName() string
```

ComponentName is how the app's log and errors call the Store: `pgidempotency/<table>` (`pgidempotency/bites_idempotency` by default), so Stores on different tables are different Components.

### `pg/idempotency.Store.Check`

```go
func (s *Store) Check(ctx context.Context) error
```

Check is the Store's start-up check, which the app runs after it has run the migrations. It looks for `bites_migrations` and for the Store's table in the current schema (`current_schema()`), then reads the set's version:

| What is wrong | What the error says |
|---|---|
| the table is behind `Migrations` | `pg/idempotency: the tables of set "pgidempotency/bites_idempotency" are at version 0 and this code needs version 2: give the set to app.Manage beside the database pool, ...` |
| the version is recorded but the table is not in the current schema: it was dropped, or the `search_path` changed | `pg/idempotency: the table bites_idempotency is not in the schema "<schema>", though ...`, and says how to fix it |

A table of the same name in a schema further down the `search_path` does not count. When `Options.ExternalSchema` is true, `Check` skips `bites_migrations` and instead verifies via Postgres catalogs (`to_regclass` and `pg_attribute`) that the table and every required column (`key`, `fingerprint`, `token`, `expires`, `status`, `content_type`, `headers`, `body`, `too_large`) exist on the current `search_path`, failing with the table and any missing columns if not.

### `pg/idempotency.Store.Sweep`

```go
func (s *Store) Sweep(ctx context.Context) (int, error)
```

Sweep deletes the rows whose entry has ended, claims and answers alike, in batches of 1000, and returns how many. It is what `Run` does every `SweepEvery`. Several instances may sweep at once: a row being deleted by one is skipped by the others. It decides with `bites.Now(ctx)`.

### `pg/idempotency.Store.Run`

```go
func (s *Store) Run(ctx context.Context) error
```

Run deletes the ended rows every `SweepEvery` until `ctx` ends and returns nil once a sweep in progress has returned; the app calls it, on its own goroutine, when the Store is given to `Manage`. It sweeps first after one `SweepEvery`, on the app's clock; a failed sweep is logged and tried again at the next tick. A second `Run` while one goes on returns `pg/idempotency: the Store is already running: give Manage one Store for a table, not two, and not the same Store twice`.
