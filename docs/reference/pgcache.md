# pg/cache

**The module that keeps a Cache in Postgres as a `cache.Store`: one row a key in an UNLOGGED table made by a `Migrations()` Set, one statement and one round trip for each change, atomic across every instance, with a `Run` that deletes expired rows.**

**Guide:** [Caching and locks](../guide/caching.md) · **Design:** [Caching](../design/caching.md)

`github.com/nevindra/bites/modules/pg/cache` is a package of the `modules/pg` module ([ADR 0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md)) that depends on `github.com/jackc/pgx/v5`, on [`modules/pg`](./pg.md) (the `pg.DB` the Store runs on) and on [`cache`](./cache.md). Its tests run when `BITES_PG_URL` names a Postgres (`postgres://postgres:pg@127.0.0.1:55433/postgres`) and are skipped, with a message naming it, otherwise. The decision is [ADR 0105](../adr/0105-an-application-cache-and-atomic-locks-are-a-module-over-a-store-memory-postgres-or-redis.md). It passes [`cachetest.TestStore`](./cache.md#cachetestteststore) and [`cachetest.TestLock`](./cache.md#cachetesttestlock).

<!-- compiles-with: var url bites.Secret -->
<!-- compiles: body -->
```go
import pgcache "github.com/nevindra/bites/modules/pg/cache"

pool := pg.Open(url, pg.Options{})
store := pgcache.New(pool) // pgcache.NewWith(pool, pgcache.Options{SweepEvery: time.Hour}) for the knobs
app.Manage(pool, store)    // the pool makes the table at start, the Store checks it and sweeps
c := cache.New(cache.Options{Store: store})
```

The table, as version 1 of `Migrations` makes it for the default name:

```sql
CREATE UNLOGGED TABLE IF NOT EXISTS "bites_cache" (
	key     text PRIMARY KEY,
	value   bytea NOT NULL,
	expires bigint NOT NULL
);
CREATE INDEX IF NOT EXISTS "bites_cache_expires_idx" ON "bites_cache" (expires);
```

What to know before using it:

- **One round trip for each call.** Measured against Postgres 18 over loopback, a `Get` is about 17 µs and 11 allocations; a network adds its round trip.
- **The end uses Postgres's clock by default**, in microseconds (`statement_timestamp()`), so instances whose local clocks differ agree on every lock and TTL; when `ctx` carries a test clock (`bitetest.Clock`), `bites.Now(ctx)` is passed instead so advancing the test clock moves the store. `Get` answers [`Entry.Expires`](./cache.md#cacheentry) on the app's clock: `bites.Now(ctx)` plus the life the row has left.
- **A lock is one statement at each step**: `Add` an `INSERT ... ON CONFLICT DO UPDATE ... WHERE expires <= now`, `DeleteIf` a `DELETE` and `ExtendIf` an `UPDATE` that each name the token and `expires > now`, so a holder whose ttl ended neither removes nor extends the next holder's lock, nor brings its own back (`specs/cache-lock`).
- **The table is `UNLOGGED`**: a crash of Postgres or a failover to a replica empties it, and with it the locks held in it, so a holder keeps working while another takes the lock.
- **The table has no size limit.** It holds what was written within one ttl and one sweep; a client that makes many keys fills it up to those, so bound the keys the application builds from input.
- **Give `Manage` one Store for each table**: the sweep deletes the expired rows of every Cache in the table. Several Caches on one table keep apart by their `Prefix`.
- **Keys are not hashed**: a dump of the table shows them. Never put an email or a secret in a key.

### `pg/cache.New`

```go
func New(db pg.DB) *Store
func NewWith(db pg.DB, o Options) *Store
```

New returns a Store on `db` with the defaults of [`pg/cache.Options`](#pgcacheoptions); NewWith takes the knobs. Neither connects anything nor creates anything: the table is made and checked at start, when the Store is given to `app.Manage` beside the pool. `db` is the application's `*pg.Pool`, or any [`pg.DB`](./pg.md#pgdb) (the transaction of `pgtest.Begin`, an observed pool); never closed by the Store (the app closes the pool after the Store's `Run` has returned). Both panic, `pg/cache.New: <reason>` and `registered at file.go:N` on the next line, for each row of this table:

| Mistake | Message begins |
|---|---|
| `db` is nil, or a nil pointer such as `(*pg.Pool)(nil)` | `db is nil: give the application's pool, such as the *pg.Pool of pg.Open(url, pg.Options{}), or any pg.DB` |
| `Table` is not a plain identifier of at most 50 bytes | `Table "<t>" is not a plain identifier: give letters, digits and underscores, not starting with a digit, at most 50 bytes, or leave it empty for "bites_cache"` |
| `SweepEvery` is negative | `SweepEvery is -1s, which is not a time: give a positive duration, or zero for 10m0s` |

### `pg/cache.Options`

```go
type Options struct {
	Table          string
	SweepEvery     time.Duration
	Log            *slog.Logger
	ExternalSchema bool
}
```

`Table` is the table the entries are kept in, `bites_cache` when empty. `SweepEvery` is how often `Run` deletes expired rows, 10 minutes when zero; an expired row is never read, so the sweep only frees space. `Log` receives each sweep that deleted rows, at Info; nil means `slog.Default()`. A failed sweep is not logged here: [`job.Every`](./app.md#jobevery) logs it at Warn on the app's logger. `ExternalSchema`, when true, tells the Store that its table is created and migrated outside bites (for example by goose, Atlas or sqlc): `Store.Migrations` returns the zero `migrate.Set{}` so `app.Manage` does not run bites migrations or create `bites_migrations`, and `Check` verifies via Postgres catalogs that the table and every required column exist instead of reading `bites_migrations`; zero (`false`) lets `app.Manage` apply `Migrations` and checks `bites_migrations`.

### `pg/cache.DefaultTable`

```go
const DefaultTable = "bites_cache"
```

DefaultTable is the table used when `Options.Table` is empty.

### `pg/cache.DefaultSweepEvery`

```go
const DefaultSweepEvery = 10 * time.Minute
```

DefaultSweepEvery is how often expired rows are deleted when `Options.SweepEvery` is zero.

### `pg/cache.Store`

```go
type Store struct { /* unexported */ }
```

Store implements `cache.Store` over Postgres. Make one with `New`; the zero value is not usable. It is safe for concurrent use, and any number of instances may share a table. A database error is returned wrapped, `pg/cache: <operation>: <error>`. The methods are those of [`cache.Store`](./cache.md#cachestore): `Add` is one `INSERT ... ON CONFLICT DO UPDATE` that replaces only an expired row, `DeleteIf` a `DELETE` that names the value, and `Increment` one statement that restarts an expired counter and adds to a live one.

**`Increment` errors:** a value that is not an integer, or a sum past an int64, returns `pg/cache: increment: the entry is not an integer, or the sum overflows an int64, so nothing changed: ...`. Any other failure returns `pg/cache: increment: <error>`, as the other methods do.

### `pg/cache.Migrations`

```go
func Migrations(table ...string) migrate.Set
```

Migrations returns the schema of the cache table as the [`migrate.Set`](./migrate.md#migrateset) named `pgcache/<table>`, without instantiating a `Store`, for startup paths and tools that run `pg/migrate.Run` before constructing Components. Omit `table` (or pass `""`) for `"bites_cache"`, or pass one plain identifier matching `Options.Table`. It panics, naming the line, when more than one table is given or the name is not a plain identifier of at most 50 bytes.

### `pg/cache.Store.Migrations`

```go
func (s *Store) Migrations() migrate.Set
```

Migrations is the schema of the Store's table as a `migrate.Set` named `pgcache/<table>`: version 1 creates the table and its index, each statement with `IF NOT EXISTS`. The app applies it at start when the Store is given to `Manage` beside the pool ([ADR 0098](../adr/0098-a-schema-migration-is-a-numbered-set-the-core-describes-and-a-module-runs.md)). When `Options.ExternalSchema` is true, it returns the zero `migrate.Set{}` so `app.Manage` skips bites migrations; use [`pg/cache.Migrations`](#pgcachemigrations) to obtain the DDL.

### `pg/cache.Store.MigrationTarget`

```go
func (s *Store) MigrationTarget() bites.Migrator
```

MigrationTarget returns the pool of the second database (`pg.Options.Database`) the Store was made on, and nil on the default database's. It makes the Store a [`bites.MigrationTarget`](./app.md#migrationtarget): `app.Manage(db, analytics.Secondary(), store)` applies `Migrations` on the second database. A `DB` of your own, or a transaction, is taken as the default database.

### `pg/cache.Store.ComponentName`

```go
func (s *Store) ComponentName() string
```

ComponentName is how the app's log and errors call the Store: `pgcache/<table>` (`pgcache/bites_cache` by default), so Stores on different tables are different Components.

### `pg/cache.Store.Check`

```go
func (s *Store) Check(ctx context.Context) error
```

Check is the Store's start-up check, which the app runs after it has run the migrations. It looks for `bites_migrations` and for the Store's table in the current schema (`current_schema()`), then reads the set's version:

| What is wrong | What the error says |
|---|---|
| the table is behind `Migrations` | `pg/cache: the tables of set "pgcache/bites_cache" are at version 0 and this code needs version 1: give the set to app.Manage beside the database pool (the pg.Pool or the sqlite.Pool), which applies versions 1 to 1 when the app starts (on Postgres, a tool runs pg/migrate.Run with it)` |
| the version is recorded but the table is not in the current schema: it was dropped, or the `search_path` changed | `pg/cache: the table bites_cache is not in the schema "<schema>", though ...`, and says how to fix it |

A table of the same name in a schema further down the `search_path` does not count. When `Options.ExternalSchema` is true, `Check` skips `bites_migrations` and instead verifies via Postgres catalogs (`to_regclass` and `pg_attribute`) that the table and every required column (`key`, `value`, `expires`) exist on the current `search_path`, failing with the table and any missing columns if not.

### `pg/cache.Store.Sweep`

```go
func (s *Store) Sweep(ctx context.Context) (int, error)
```

Sweep deletes the rows whose entry has ended, in batches of 1000, and returns how many. It is what `Run` does every `SweepEvery`. Several instances may sweep at once: a row being deleted by one is skipped by the others. It decides with Postgres's `statement_timestamp()` by default, or `bites.Now(ctx)` when `ctx` carries a test clock.

### `pg/cache.Store.Run`

```go
func (s *Store) Run(ctx context.Context) error
```

Run deletes the expired rows every `SweepEvery` until `ctx` ends and returns nil once a sweep in progress has returned; the app calls it, on its own goroutine, when the Store is given to `Manage`. It sweeps first after one `SweepEvery`, on the app's clock (a `bitetest.Clock` moves it); a failed sweep is logged and tried again at the next tick. A sweep deletes the expired rows of every Cache in the table, so give `Manage` one Store for a table; a second `Run` while one goes on returns `pg/cache: the Store is already running: give Manage one Store for a table, not two, and not the same Store twice`.

### `pg/cache.Store.Get`, `pg/cache.Store.Set`, `pg/cache.Store.Add`, `pg/cache.Store.Delete`, `pg/cache.Store.DeleteIf`, `pg/cache.Store.ExtendIf`, `pg/cache.Store.Increment`

```go
func (s *Store) Get(ctx context.Context, key string) (cache.Entry, bool, error)
func (s *Store) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error
func (s *Store) Add(ctx context.Context, key string, value []byte, ttl time.Duration) (bool, error)
func (s *Store) Delete(ctx context.Context, key string) (bool, error)
func (s *Store) DeleteIf(ctx context.Context, key string, value []byte) (bool, error)
func (s *Store) ExtendIf(ctx context.Context, key string, value []byte, ttl time.Duration) (bool, error)
func (s *Store) Increment(ctx context.Context, key string, delta int64, ttl time.Duration) (int64, error)
```

The seven methods of [`cache.Store`](./cache.md#cachestore) on a table, with the behaviour the Store documents, each one statement: `Add` is an `INSERT ... ON CONFLICT` whose conflicting row's lock decides who wins, `Increment` one `INSERT ... ON CONFLICT` that restarts an expired counter and adds to a live one, and `DeleteIf` and `ExtendIf` name the value and `expires > now`. Time is Postgres's `statement_timestamp()` by default (so instances agree on TTLs and locks), or `bites.Now(ctx)` when `ctx` carries a test clock (`bitetest.Clock`). A ttl that is not positive is an error; a positive ttl under 1 microsecond is clamped to 1 microsecond.

### `pg/cache.NewWith`

```go
func NewWith(db pg.DB, o Options) *Store
```

NewWith is [`New`](#pgcachenew) with the knobs of [`Options`](#pgcacheoptions). It panics, naming the line that called it, when `db` is nil, `Table` is not a plain identifier of at most 50 bytes, or `SweepEvery` is negative.
