# pgratelimit

**The module that keeps the buckets of every `limit.Rate` of an application in Postgres as a `limit.Store`, so a limit holds across every instance of an application with one statement and one round trip for each limited request, the key stored only as its SHA-256 and idle rows swept.**

**Guide:** [Security](../guide/security.md) · **Design:** [Security](../design/security.md)

`github.com/nevindra/bites/modules/pgratelimit` is a module of its own ([ADR 0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md)), so the core carries none of it. It depends on `github.com/jackc/pgx/v5` at v5.10.0. Its names are not checked by the documentation tests, which read the root, `bitetest`, `limit`, `stdhttp` and `migrate`; its own tests are run with `cd modules/pgratelimit && go test ./...`, and the tests that need a database run when `BITES_PG_URL` names one and are skipped, with a message naming it, otherwise. The decision is [ADR 0085](../adr/0085-a-postgres-rate-limit-store-is-a-module.md); the interface it implements is [`limit.Store`](./limit.md#limitstore) ([ADR 0055](../adr/0055-rate-limiting-is-a-token-bucket-per-key-with-a-bounded-store.md)), and it passes [`bitetest.TestRateLimitStore`](./bitetest.md#bitetesttestratelimitstore).

```go
store := pgratelimit.New(pgratelimit.Options{DB: pool})
if err := pgmigrate.Run(ctx, pool, store.Migrations()); err != nil { /* before the app starts */ }
app.Service(store.Service())
perEmail := limit.NewRate(limit.RateOptions{Name: "login", Limit: 5, Period: time.Minute, Store: store})
invites := limit.NewRate(limit.RateOptions{Name: "invite", Limit: 20, Period: time.Hour, Store: store})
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

- **One round trip for each limited request** (two in the instant two instances create the same key). Measured against Postgres 17 over loopback, about 26 µs a `Take`; a network adds its round trip.
- **The time is the application's clock**, `bites.Now(ctx)` of the request a `Take` serves, not Postgres's. Instances whose clocks differ by `s` differ in their limits by at most `s` of bucket (`s/interval` requests): keep them within a second with NTP.
- **The table is `UNLOGGED`**: a crash of Postgres or a failover to a replica empties it, which resets every limit once. A bucket is not worth a write-ahead log (a logged table measured about forty times slower a `Take`); an application that wants one alters the table in a migration of its own.
- **The key is stored as a hash** of the limiter's `Name` (`Take.Limiter`) and the key, so a dump of the table shows no email or address. A key from a small space (an email) can still be tried against a list.
- **One Store serves every limiter.** Each `limit.Rate` gives its `Name` in `Take.Limiter`, hashed in front of the key, so an email limited for sign-in and for invitations is two buckets; two limiters the app is given with one `Name` are refused at Registration ([`limit`](./limit.md)). The hash is the one the Store wrote when the `Name` was an option of the Store, so a table from then keeps its buckets.
- **One Service for each table.** The sweep deletes the idle rows of every limiter in the table, and the Service is named `pgratelimit/<table>`, so two Stores on two tables register two Services and two Stores on one table would be refused as one name registered twice.

### `pgratelimit.New`

```go
func New(o Options) *Store
```

New returns a Store and connects nothing. It panics, `pgratelimit.New: <reason>` and `registered at file.go:N` on the next line, for each row of this table:

| Mistake | Message begins |
|---|---|
| `DB` is nil | `DB is nil: give the application's *pgxpool.Pool, such as pgxpool.New(ctx, url), or a pg.DB` |
| `Table` has a character other than letters, digits and underscore, starts with a digit, or is over 50 bytes | `Table "<name>" is not a plain identifier: give letters, digits and underscores, not starting with a digit, at most 50 bytes, or leave it empty for "bites_ratelimit"` |
| `SweepEvery` is negative | `SweepEvery is <d>, which is not a time: give a positive duration, or zero for 10m0s` |

Not refused here: two limiters of one `Name` the app is given are refused at Registration by the core, and a limiter used only through `Allow` cannot be seen ([`limit`](./limit.md)).

### `pgratelimit.Options`

```go
type Options struct {
	DB         DB
	Table      string
	SweepEvery time.Duration
	Log        *slog.Logger
}
```

`DB` is where the Store runs its statements: the application's `*pgxpool.Pool`, or any `pg.DB` (a `pg.Observe`-d pool); required. The Store never closes it. The Service's sweep and the schema check run on it too, so give a pool or a connection, not a transaction that ends before the app does. `Table` is the table the buckets are kept in, `bites_ratelimit` when empty: a plain identifier, at most 50 bytes so the index name fits Postgres's 63. `SweepEvery` is how often the Service deletes idle rows, 10 minutes when zero; a row that is idle is the same as no row. `Log` receives each failed sweep (Warn) and each sweep that deleted rows (Info); `slog.Default()` when nil.

### `pgratelimit.DB`

```go
type DB interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}
```

DB is the two methods of pgx the Store calls, so a `*pgxpool.Pool`, a `*pgx.Conn` and a `pg.DB` all satisfy it with nothing to wrap; the tests assert the three at compile time without importing `modules/pg`.

### `pgratelimit.DefaultTable`

```go
const DefaultTable = "bites_ratelimit"
```

DefaultTable is the table used when `Options.Table` is empty.

### `pgratelimit.DefaultSweepEvery`

```go
const DefaultSweepEvery = 10 * time.Minute
```

DefaultSweepEvery is how often idle rows are deleted when `Options.SweepEvery` is zero.

### `pgratelimit.SweepGrace`

```go
const SweepGrace = time.Minute
```

SweepGrace is how long a bucket must have been full before the sweep deletes its row. A full bucket is what a new key gets, so deleting it loses nothing; the grace keeps that true when the clock of the instance that sweeps is ahead of the clock of the one that wrote the row.

### `pgratelimit.Store`

```go
type Store struct { /* unexported */ }
```

Store implements `limit.Store` over Postgres. Make one with `New`; the zero value is not usable. It is safe for concurrent use, any number of limiters may share it, and any number of instances may share a table. A Postgres error is returned wrapped, `pgratelimit: <operation>: <pgx error>`, with `errors.Is` and `errors.As` working through it; a limiter answers a store error with a 500 and so fails closed.

### `pgratelimit.Store.Migrations`

```go
func (s *Store) Migrations() migrate.Set
```

Migrations is the schema of this Store's table as the [`migrate.Set`](./migrate.md#migrateset) named `pgratelimit/<table>`: version 1 is the SQL above, the unlogged table and its index, each statement with `IF NOT EXISTS`, so a table made before versions existed is taken up as version 1. `IF NOT EXISTS` never converts a table that exists to or from `UNLOGGED`. Run it with [`pgmigrate.Run`](./pgmigrate.md#pgmigraterun) before the app starts, beside the application's own set; the Service refuses to start on a table behind it ([ADR 0098](../adr/0098-a-schema-migration-is-a-numbered-set-the-core-describes-and-a-module-runs.md)).

### `pgratelimit.Store.Take`

```go
func (s *Store) Take(ctx context.Context, t limit.Take) (limit.Decision, error)
```

Take spends `t.Cost` requests (one when zero) of the bucket of `t.Key` for the limiter `t.Limiter` at `bites.Now(ctx)`, for a bucket of `t.Burst` requests that earns one back every `t.Interval`, and says what is left, as [`limit.Store`](./limit.md#limitstore) defines. It is one statement (`INSERT ... ON CONFLICT DO UPDATE ... WHERE ... RETURNING`), atomic for a limiter and a key across every instance that shares the table, so two callers never both get the last request. A refused request writes no new version of the row, so a client that keeps trying does not push its own `RetryAfter` away; its `RetryAfter` and `Reset` are read from the row as the statement began, so under heavy contention on one key `RetryAfter` can be a little early and is never negative. A `Burst` under one, an `Interval` that is not positive, a `Cost` that is negative or above `Burst`, or a `Burst` and `Interval` whose bucket does not fit in an int64 of nanoseconds is an error that says what to change, as is a failure of the database. You do not call it: the `limit.Rate` does.

### `pgratelimit.Store.Sweep`

```go
func (s *Store) Sweep(ctx context.Context) (int, error)
```

Sweep deletes the rows whose bucket has been full for longer than `SweepGrace`, in batches of 1000 so no sweep holds a long transaction, and returns how many. It decides with `bites.Now(ctx)`, the application's clock (the Service's ctx carries it; any other ctx reads `time.Now()`), the clock `Take` reads. The Service runs it every `SweepEvery`; call it directly to sweep at another moment. Several instances may sweep at once: each batch takes its rows with `FOR UPDATE SKIP LOCKED`, so a row one is deleting is skipped by the others and none waits.

### `pgratelimit.Store.Service`

```go
func (s *Store) Service() bites.Service
```

Service returns the [`bites.Service`](./app.md) named `pgratelimit/<table>` that sweeps every `SweepEvery`: `app.Service(store.Service())`. `Start` reads the table's version in `bites_migrations` once and returns an error naming `pgmigrate.Run` for a table behind `Migrations`; then the sweeping goes on until `Stop`, which waits for a sweep in progress, and the first sweep is after one `SweepEvery`. The Service is a [`bites.Every`](./app.md#every) and sweeps on the app's clock. A failed sweep is logged at Warn by `Every`, with the app's logger, and tried again at the next tick. `Start` called a second time without a `Stop` is an error saying to register one Service per Store. The sweep is of the whole table, every limiter in it, so one Store on a table, serving every limiter, has one Service; a Store on another table has a Service of another name.
