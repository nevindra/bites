# pg/ratelimit

**The module that keeps the buckets of every `limit.Rate` of an application in Postgres as a `limit.Store`, so a limit holds across every instance of an application with one statement and one round trip for each request it allows, the key stored only as its SHA-256 and idle rows swept.**

**Guide:** [Security](../guide/security.md) · **Design:** [Security](../design/security.md)

`github.com/nevindra/bites/modules/pg/ratelimit` is a package of the `modules/pg` module ([ADR 0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md)), so the core carries none of it. It depends on `github.com/jackc/pgx/v5` at v5.10.0. Its names are not checked by the documentation tests, which read the root, `bitetest`, `limit`, `stdhttp` and `migrate`; its own tests are run with `cd modules/pg/ratelimit && go test ./...`, and the tests that need a database run when `BITES_PG_URL` names one and are skipped, with a message naming it, otherwise. The decision is [ADR 0085](../adr/0085-a-postgres-rate-limit-store-is-a-module.md); the interface it implements is [`limit.Store`](./limit.md#limitstore) ([ADR 0055](../adr/0055-rate-limiting-is-a-token-bucket-per-key-with-a-bounded-store.md)), and it passes [`bitetest.TestRateLimitStore`](./bitetest.md#bitetesttestratelimitstore).

```go
db := pg.Open(cfg.DatabaseURL, pg.Options{})
store := ratelimit.New(db)
app.Manage(db, store) // the pool makes the table at start; the store checks it and sweeps it
perEmail := limit.NewRate(limit.RateOptions{Name: "login", Limit: 5, Period: time.Minute, Store: store, OnStoreError: limit.FailClosed})
invites := limit.NewRate(limit.RateOptions{Name: "invite", Limit: 20, Period: time.Hour, Store: store, OnStoreError: limit.FailClosed})
```

A bucket is one row, the time it is next full (GCRA, as the in-memory store keeps it). The table, as version 1 of `Migrations` makes it for the default name:

```sql
CREATE UNLOGGED TABLE IF NOT EXISTS "bites_ratelimit" (
	key_hash bytea PRIMARY KEY,
	tat      bigint NOT NULL
);
CREATE INDEX IF NOT EXISTS "bites_ratelimit_tat_idx" ON "bites_ratelimit" (tat);
```

What to know before using it:

- **One round trip for each request it allows, two for one it refuses:** the refusal reads the row again to say how long to wait. Measured against Postgres 17 over loopback, about 26 µs an allowed `Take`; a network adds its round trips.
- **The time is the application's clock**, `bites.Now(ctx)` of the request a `Take` serves, not Postgres's. Instances whose clocks differ by `s` differ in their limits by at most `s` of bucket (`s/interval` requests): keep them within a second with NTP.
- **The table is `UNLOGGED`**: a crash of Postgres or a failover to a replica empties it, which resets every limit once. A bucket is not worth a write-ahead log (a logged table measured about forty times slower a `Take`); an application that wants one alters the table in a migration of its own.
- **The key is stored as a hash** of the limiter's `Name` (`Take.Limiter`) and the key, so a dump of the table shows no email or address. A key from a small space (an email) can still be tried against a list.
- **One Store serves every limiter.** Each `limit.Rate` gives its `Name` in `Take.Limiter`, hashed in front of the key, so an email limited for sign-in and for invitations is two buckets; two limiters the app is given with one `Name` are refused at Registration ([`limit`](./limit.md)). The hash is the one the Store wrote when the `Name` was an option of the Store, so a table from then keeps its buckets.
- **One Component for each table.** The sweep deletes the idle rows of every limiter in the table, and the Store is named `pgratelimit/<table>`, so two Stores on two tables are two Components, and a table is given to one Store: two Stores on one table sweep the same rows, which is harmless and wasteful.

### `pg/ratelimit.New`

```go
func New(db DB) *Store
```

New returns a Store on `db`, the application's pool (the `*pg.Pool` of `pg.Open`, or any [`DB`](#pgratelimitdb)), with the default table, sweep and logger; it connects nothing and creates nothing. [`NewWith`](#pgratelimitnewwith) takes the settings. It panics for each row of the table below, `pg/ratelimit.New: <reason>` (`pg/ratelimit.NewWith: <reason>` from `NewWith`) and `registered at file.go:N` on the next line.

| Mistake | Message begins |
|---|---|
| `db` is nil, or a nil pointer inside the interface | `db is nil: give the application's pool, the *pg.Pool that pg.Open(url, pg.Options{}) returns, or any DB` |
| `Table` has a character other than letters, digits and underscore, starts with a digit, or is over 50 bytes | `Table "<name>" is not a plain identifier: give letters, digits and underscores, not starting with a digit, at most 50 bytes, or leave it empty for "bites_ratelimit"` |
| `SweepEvery` is negative | `SweepEvery is <d>, which is not a time: give a positive duration, or zero for 10m0s` |

Not refused here: two limiters of one `Name` the app is given are refused at Registration by the core, and a limiter used only through `Allow` cannot be seen ([`limit`](./limit.md)).

A Store is a [Component](./app.md#appmanage): `app.Manage(db, store)` is all the wiring. The app's pool applies the store's [`Migrations`](#pgratelimitstoremigrations) at start, the store's [`Check`](#pgratelimitstorecheck) refuses a table behind them, and its [`Run`](#pgratelimitstorerun) sweeps idle rows for the life of the app. Give the store to `Manage` after the pool, so it stops first.

### `pg/ratelimit.NewWith`

```go
func NewWith(db DB, o Options) *Store
```

NewWith is `New` with the settings of `o`; the rows above are its refusals.

### `pg/ratelimit.Options`

```go
type Options struct {
	Table          string
	SweepEvery     time.Duration
	Log            *slog.Logger
	ExternalSchema bool
}
```

`Table` is the table the buckets are kept in, `bites_ratelimit` when empty: a plain identifier, at most 50 bytes so the index name fits Postgres's 63. `SweepEvery` is how often `Run` deletes idle rows, 10 minutes when zero; a row that is idle is the same as no row. `Log` receives each sweep that deleted rows, at Info; `slog.Default()` when nil. A failed sweep is not logged here: [`job.Every`](./app.md#jobevery) logs it at Warn on the app's logger. `ExternalSchema`, when true, tells the Store that its table is created and migrated outside bites (for example by goose, Atlas or sqlc): `Store.Migrations` returns the zero `migrate.Set{}` so `app.Manage` does not run bites migrations or create `bites_migrations`, and `Check` verifies via Postgres catalogs that the table and every required column exist instead of reading `bites_migrations`; zero (`false`) lets `app.Manage` apply `Migrations` and checks `bites_migrations`. The database is not an option: it is the first argument, the Store never closes it, and the sweep and the schema check run on it too, so give a pool or a connection, not a transaction that ends before the app does.

### `pg/ratelimit.DB`

```go
type DB interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}
```

DB is the two methods of pgx the Store calls, so the `*pg.Pool` of `pg.Open`, a `*pgxpool.Pool`, a `*pgx.Conn` and a `pg.DB` all satisfy it with nothing to wrap; the module does not import `modules/pg`, and its tests assert the four at compile time.

### `pg/ratelimit.Store`

```go
type Store struct { /* unexported */ }
```

Store implements `limit.Store` over Postgres. Make one with `New`; the zero value is not usable. It is safe for concurrent use, any number of limiters may share it, and any number of instances may share a table. A Postgres error is returned wrapped, `pg/ratelimit: <operation>: <pgx error>`, with `errors.Is` and `errors.As` working through it. The limiter's [`OnStoreError`](./limit.md#limitfailmode) decides what a store error does: `limit.FailClosed` answers the request with a 500, `limit.FailOpen` lets it through and logs a Warn.

### `pg/ratelimit.Migrations`

```go
func Migrations(table ...string) migrate.Set
```

Migrations returns the schema of the rate limit table as the [`migrate.Set`](./migrate.md#migrateset) named `pgratelimit/<table>`, without instantiating a `Store`, for startup paths and tools that run `pg/migrate.Run` before constructing Components. Omit `table` (or pass `""`) for `"bites_ratelimit"`, or pass one plain identifier matching `Options.Table`. It panics, naming the line, when more than one table is given or the name is not a plain identifier of at most 50 bytes.

### `pg/ratelimit.Store.Migrations`

```go
func (s *Store) Migrations() migrate.Set
```

Migrations is the schema of this Store's table as the [`migrate.Set`](./migrate.md#migrateset) named `pgratelimit/<table>`: version 1 is the SQL above, the unlogged table and its index, each statement with `IF NOT EXISTS`, so a table made before versions existed is taken up as version 1. `IF NOT EXISTS` never converts a table that exists to or from `UNLOGGED`. It makes the Store a `bites.MigrationSource`: `app.Manage(db, store)` hands the set to the `pg.Pool`, which applies it at start beside the application's own set; a tool that is not an app runs it with [`pg/migrate.Run`](./pgmigrate.md#pgmigraterun) ([ADR 0098](../adr/0098-a-schema-migration-is-a-numbered-set-the-core-describes-and-a-module-runs.md)). When `Options.ExternalSchema` is true, it returns the zero `migrate.Set{}` so `app.Manage` skips bites migrations; use [`pg/ratelimit.Migrations`](#pgratelimitmigrations) to obtain the DDL. `Check` refuses to start on a table behind it.

### `pg/ratelimit.Store.MigrationTarget`

```go
func (s *Store) MigrationTarget() bites.Migrator
```

MigrationTarget returns the pool of the second database (`pg.Options.Database`) the Store was made on, and nil on the default database's. It makes the Store a [`bites.MigrationTarget`](./app.md#migrationtarget): `app.Manage(db, analytics.Secondary(), store)` applies `Migrations` on the second database. A `DB` of your own, or a transaction, is taken as the default database.

### `pg/ratelimit.Store.ComponentName`

```go
func (s *Store) ComponentName() string
```

ComponentName is what the log and the errors of a failed start call the Store by: `pgratelimit/<table>`, `pgratelimit/bites_ratelimit` by default.

### `pg/ratelimit.Store.Check`

```go
func (s *Store) Check(ctx context.Context) error
```

Check is the Store's check at start, run by `app.Manage` after the pool has migrated. It looks for `bites_migrations` and for the Store's table in the current schema (`current_schema()`), then reads the set's version. The start stops with an error naming the Store, and Check returns nil otherwise:

| What is wrong | What the error says |
|---|---|
| the table is behind `Migrations` | names the set and says `give the set to app.Manage beside the database pool` |
| the version is recorded but the table is not in the current schema: it was dropped, or the `search_path` changed | `pg/ratelimit: the table bites_ratelimit is not in the schema "<schema>", though ...`, and says how to fix it |

A table of the same name in a schema further down the `search_path` does not count. When `Options.ExternalSchema` is true, `Check` skips `bites_migrations` and instead verifies via Postgres catalogs (`to_regclass` and `pg_attribute`) that the table and every required column (`key_hash`, `tat`) exist on the current `search_path`, failing with the table and any missing columns if not.

### `pg/ratelimit.Store.Take`

```go
func (s *Store) Take(ctx context.Context, t limit.Take) (limit.Decision, error)
```

Take spends `t.Cost` requests (one when zero) of the bucket of `t.Key` for the limiter `t.Limiter` at `bites.Now(ctx)`, for a bucket of `t.Burst` requests that earns one back every `t.Interval`, and says what is left, as [`limit.Store`](./limit.md#limitstore) defines. It is one statement (`INSERT ... ON CONFLICT DO UPDATE ... WHERE ... RETURNING`), atomic for a limiter and a key across every instance that shares the table, so two callers never both get the last request.

- **A refused request writes no new version of the row**, so a client that keeps trying does not push its own `RetryAfter` away.
- **A refusal reads the row in a second statement**, so `RetryAfter` and `Reset` count every request that was allowed before it, the ones it waited for included.
- **A row deleted between the two statements** (a `Reset` or a sweep) makes `Take` try again, **3 times** at most. Then it returns `pg/ratelimit: take: the bucket of the key was deleted 3 times while it was being read: is its key being Reset in a loop?`.

 A `Burst` under one, an `Interval` that is not positive, a `Cost` that is negative or above `Burst`, or a `Burst` and `Interval` whose bucket does not fit in an int64 of nanoseconds is an error that says what to change, as is a failure of the database. You do not call it: the `limit.Rate` does.

### `pg/ratelimit.Store.Reset`

```go
func (s *Store) Reset(ctx context.Context, limiter, key string) error
```

Reset deletes the row of the bucket of `key` for `limiter`, so the key's next `Take` finds a full bucket, as [`limit.Store`](./limit.md#limitstore) defines. A key with no row is not an error. You do not call it: [`limit.Rate.Reset`](./limit.md#limitratereset) does.

### `pg/ratelimit.Store.Sweep`

```go
func (s *Store) Sweep(ctx context.Context) (int, error)
```

Sweep deletes the rows whose bucket has been full for longer than its grace of one minute, in batches of 1000 so no sweep holds a long transaction, and returns how many. It decides with `bites.Now(ctx)`, the application's clock (`Run`'s ctx carries it; any other ctx reads `time.Now()`), the clock `Take` reads. `Run` calls it every `SweepEvery`; call it directly to sweep at another moment. Several instances may sweep at once: each batch takes its rows with `FOR UPDATE SKIP LOCKED`, so a row one is deleting is skipped by the others and none waits.

### `pg/ratelimit.Store.Run`

```go
func (s *Store) Run(ctx context.Context) error
```

Run deletes idle rows every `SweepEvery` until `ctx` ends and returns once a sweep in progress has ended, nil when `ctx` ended: it makes the Store a `bites.Runner`, which `app.Manage` runs on its own goroutine for the life of the app. It is built on [`job.Every`](./app.md#jobevery) named `pgratelimit/<table>`, so the first sweep is after one `SweepEvery`, not at start, and it runs on the app's clock. A failed sweep is logged at Warn by `Every`, with the app's logger, and tried again at the next tick. A second `Run` on a Store that has run returns the error `pg/ratelimit: Run is already running, or has run: a Store has one sweep, so give it to app.Manage once`. The sweep is of the whole table, every limiter in it, so one Store on a table, serving every limiter, is given to `Manage` once; a Store on another table sweeps that one.
