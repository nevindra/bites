# pgcache

**The module that keeps a Cache in Postgres as a `cache.Store`: one row a key in an UNLOGGED table made by a `Migrations()` Set, one statement and one round trip for each change, atomic across every instance, with a Service that deletes expired rows.**

**Guide:** [Caching and locks](../guide/caching.md) · **Design:** [Caching](../design/caching.md)

`github.com/nevindra/bites/modules/pgcache` is a module of its own ([ADR 0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md)) that depends on `github.com/jackc/pgx/v5` and on [`cache`](./cache.md). Its tests run when `BITES_PG_URL` names a Postgres (`postgres://postgres:pg@127.0.0.1:55433/postgres`) and are skipped, with a message naming it, otherwise. The decision is [ADR 0105](../adr/0105-an-application-cache-and-atomic-locks-are-a-module-over-a-store-memory-postgres-or-redis.md). It passes [`cachetest.TestStore`](./cache.md#cachetestteststore) and [`cachetest.TestLock`](./cache.md#cachetesttestlock).

```go
store := pgcache.New(pgcache.Options{Pool: pool})
if err := pgmigrate.Run(ctx, pool, store.Migrations()); err != nil { /* before the app starts */ }
app.Service(store.Service())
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
- **The end is the application's clock**, in microseconds, never Postgres's: instances whose clocks differ by `s` differ in their entries by `s`.
- **The table is `UNLOGGED`**: a crash of Postgres or a failover to a replica empties it, and with it the locks held in it, so a holder keeps working while another takes the lock.
- **The table has no size limit.** It holds what was written within one ttl and one sweep; a client that makes many keys fills it up to those, so bound the keys the application builds from input.
- **Register one Service for each table**: the sweep deletes the expired rows of every Cache in the table. Several Caches on one table keep apart by their `Prefix`.
- **Keys are not hashed**: a dump of the table shows them. Never put an email or a secret in a key.

### `pgcache.New`

```go
func New(o Options) *Store
```

New returns a Store; it connects nothing and creates nothing. It panics, `pgcache.New: <reason>` and `registered at file.go:N` on the next line, for each row of this table:

| Mistake | Message begins |
|---|---|
| `Pool` is nil | `Pool is nil: give the application's *pgxpool.Pool, such as pgxpool.New(ctx, url)` |
| `Table` is not a plain identifier of at most 50 bytes | `Table "<t>" is not a plain identifier: give letters, digits and underscores, not starting with a digit, at most 50 bytes, or leave it empty for "bites_cache"` |
| `SweepEvery` is negative | `SweepEvery is -1s, which is not a time: give a positive duration, or zero for 10m0s` |

### `pgcache.Options`

```go
type Options struct {
	Pool       *pgxpool.Pool
	Table      string
	SweepEvery time.Duration
	Log        *slog.Logger
}
```

`Pool` is the application's pool; required, never closed (stop the app before closing it). `Table` is the table the entries are kept in, `bites_cache` when empty. `SweepEvery` is how often the Service deletes expired rows, 10 minutes when zero; an expired row is never read, so the sweep only frees space. `Log` receives each failed sweep and each sweep that deleted rows; nil means `slog.Default()`.

### `pgcache.DefaultTable`

```go
const DefaultTable = "bites_cache"
```

DefaultTable is the table used when `Options.Table` is empty.

### `pgcache.DefaultSweepEvery`

```go
const DefaultSweepEvery = 10 * time.Minute
```

DefaultSweepEvery is how often expired rows are deleted when `Options.SweepEvery` is zero.

### `pgcache.Store`

```go
type Store struct { /* unexported */ }
```

Store implements `cache.Store` over Postgres. Make one with `New`; the zero value is not usable. It is safe for concurrent use, and any number of instances may share a table. A database error is returned wrapped, `pgcache: <operation>: <error>`. The methods are those of [`cache.Store`](./cache.md#cachestore): `Add` is one `INSERT ... ON CONFLICT DO UPDATE` that replaces only an expired row, `DeleteIf` a `DELETE` that names the value, and `Increment` one statement that restarts an expired counter and adds to a live one.

### `pgcache.Store.Migrations`

```go
func (s *Store) Migrations() migrate.Set
```

Migrations is the schema of the Store's table as a `migrate.Set` named `pgcache/<table>`: version 1 creates the table and its index, each statement with `IF NOT EXISTS`. Run it with `pgmigrate.Run` before the app starts; the Service refuses to start on a table behind it ([ADR 0098](../adr/0098-a-schema-migration-is-a-numbered-set-the-core-describes-and-a-module-runs.md)).

### `pgcache.Store.Sweep`

```go
func (s *Store) Sweep(ctx context.Context) (int, error)
```

Sweep deletes the rows whose entry has ended, in batches of 1000, and returns how many. It is what the Service runs every `SweepEvery`. Several instances may sweep at once: a row being deleted by one is skipped by the others. It decides with `bites.Now(ctx)`.

### `pgcache.Store.Service`

```go
func (s *Store) Service() bites.Service
```

Service returns the `bites.Service` that deletes expired rows every `SweepEvery`: register it with `app.Service`. It is a `bites.Every` named `pgcache`: `Start` reads the table's schema version once, refusing a table behind `Migrations` (the error names `pgmigrate.Run`), and the sweeping goes on until `Stop`. Stores on different tables each register their own, wrapped in a `bites.Every` of another name that calls `Sweep`. The Store serves one Service at a time: a second `Start` is an error.
