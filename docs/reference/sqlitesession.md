# sqlite/session

**The module that keeps sessions in a SQLite file as a `session.SessionStore`, the counterpart of [`pg/session`](./pgsession.md) on [`sqlite`](./sqlite.md): a session can be ended at once and every session of one User with `RevokeOwner`, with the session id stored only as its SHA-256 and expired rows swept.**

**Guide:** [Security](../guide/security.md) · **Design:** [Security](../design/security.md)

`github.com/nevindra/bites/modules/sqlite/session` is a package of the `modules/sqlite` module ([ADR 0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md)), so the core carries none of it. It depends on [`modules/sqlite`](./sqlite.md) and, through it, `modernc.org/sqlite` at v1.63.0. Its names are not checked by the documentation tests, which read the root, `bitetest`, `stdhttp` and `migrate`; its own tests are run with `cd modules/sqlite/session && go test ./...`, each on a database file of its own (`sqlitetest.Open`), with no variable to set and nothing skipped. The decisions are [ADR 0122](../adr/0122-sqlite-is-a-module-of-its-own-with-pgs-shape-over-database-sql-and-modernc.md) (SQLite, and its stores in `pg`'s shape) and [ADR 0082](../adr/0082-a-postgres-session-store-is-a-module.md) (the session store whose names and behaviour this one keeps); the interfaces it implements are [`SessionStore`](./security.md) and `OwnerSessionStore` ([ADR 0056](../adr/0056-a-session-is-sealed-in-a-cookie-and-changed-by-returning-its-cookie.md)).

<!-- compiles-with: var cfg struct{ DatabaseURL bites.Secret; DatabasePath string }; var keys []bites.Key; type Login struct{ UserID string }; func (l Login) SessionOwner() string { return l.UserID } -->
<!-- compiles: body -->
```go
import sqlitesession "github.com/nevindra/bites/modules/sqlite/session"

db := sqlite.Open(cfg.DatabasePath, sqlite.Options{})
store := sqlitesession.New(db)
app.Manage(db, store) // the pool makes the table at start; the store checks it and sweeps it
logins := session.NewSessions[Login](app, session.SessionOptions{Keys: keys, Store: store})
```

The table, as version 1 of `Migrations` makes it:

```sql
CREATE TABLE IF NOT EXISTS bites_sessions (
	id_hash BLOB NOT NULL PRIMARY KEY,
	owner   TEXT,
	data    BLOB NOT NULL,
	expires TEXT NOT NULL
) STRICT;
CREATE INDEX IF NOT EXISTS bites_sessions_owner_idx ON bites_sessions (owner) WHERE owner IS NOT NULL;
CREATE INDEX IF NOT EXISTS bites_sessions_expires_idx ON bites_sessions (expires);
```

**What differs from pg/session.** Each difference is what SQLite or `modules/sqlite` forces, and is said again on the name it touches:

| pg/session | sqlite/session | Why |
|---|---|---|
| `Options.Table`, default `bites_sessions` | no `Table`: the table is always `bites_sessions` | every statement is a `sqlite` declaration that `Pool.Check` prepares, and a declaration's SQL is fixed text |
| `pg/session.DB`, an interface of pgx's three methods | `sqlite.DB` itself | `sqlite.DB` is already what a pool, a `*sql.Tx` and a `*sql.Conn` share; a second name would be a second spelling |
| `expires timestamptz`, to the microsecond | `expires TEXT`, UTC to the millisecond (`2030-05-06T07:07:08.123Z`) | STRICT has no date type; `modules/sqlite` binds every `time.Time` in this form, so an expiry is truncated to the millisecond |
| a write is one statement; the sweep takes its rows `FOR UPDATE SKIP LOCKED` | every write, and each sweep batch, runs in a `sqlite.WithTx`, which holds the database's one write lock from its `BEGIN IMMEDIATE` (a savepoint on a `Bound`) | SQLite has no row lock; sweeps on several Stores run in turn |
| an ended transaction is `pgx.ErrTxClosed` | `sql.ErrTxDone` | `database/sql`'s error |
| an owner with a NUL byte or invalid UTF-8 is a database error | stored as given, and found by the same bytes | SQLite stores any text |

**Changing the table from the application.** A deletion inside the application's own statement is a plain `DELETE FROM bites_sessions WHERE owner = $1` for every session of an owner. For one session the key is the SHA-256 of the id, which SQLite cannot compute, so an operator who holds an id computes the hash outside and deletes `WHERE id_hash = $1`. An application may add its own columns, constraints or foreign keys to the table through its own migration, provided the columns sqlite/session uses stay as `Migrations` makes them, the table stays `STRICT` (`Pool.Check` refuses one that is not), and a column it adds either has a default or may be NULL, since sqlite/session's `INSERT` names only those four. A foreign key from `owner` to a users table makes a session of an unknown owner a refused `SaveOwned`, a `*sqlite.ConstraintError` of `KindForeignKey`.

### `sqlite/session.New`

```go
func New(db sqlite.DB) *Store
```

New returns a Store on `db`, the application's pool (the `*sqlite.Pool` of `sqlite.Open`, or that pool wrapped by `sqlite.Observe`; each write runs in a `sqlite.WithTx` on it, and a DB `sqlite.WithTx` cannot begin on is that write's error), with the default sweep and logger; it opens nothing and creates nothing. The pool may be of a second database (`sqlite.Options.Database`): the Store declares its statements on it. A transaction does not say which database it is in, so a Store on one is of the default database. [`NewWith`](#sqlitesessionnewwith) takes the settings. It panics for each row of the table below, `sqlite/session.New: <reason>` (`sqlite/session.NewWith: <reason>` from `NewWith`) and `registered at file.go:N` on the next line.

| Mistake | Message begins |
|---|---|
| `db` is nil | `db is nil: give the application's pool, the *sqlite.Pool that sqlite.Open(path, sqlite.Options{}) returns, or any sqlite.DB` |
| `SweepEvery` is negative | `SweepEvery is <d>, which is not a time: give a positive duration, or zero for 10m0s` |

A Store is a [Component](./app.md#appmanage): `app.Manage(db, store)` is all the wiring. The app's pool applies the store's [`Migrations`](#sqlitesessionstoremigrations) at start, the pool's own `Check` prepares every statement of the store against the table, the store's [`Check`](#sqlitesessionstorecheck) refuses a table behind its migrations, and its [`Run`](#sqlitesessionstorerun) sweeps expired rows for the life of the app. Give the store to `Manage` after the pool, so it stops first.

The statements are declared by the first `New` or `NewWith` of the program, not when the package is linked, so a program that imports sqlite/session and makes no Store has nothing of it checked. Once a Store is made, `Pool.Check` and `sqlitetest.Check` prepare its statements (a declaration made after a Check is checked by the next): a database that has not applied `Migrations` fails that check with `no such table: bites_sessions`, naming the declaration in `session.go`. A test applies the set beside its own: `sqlitetest.Migrate(t, pool, appSet, store.Migrations())`.

**A Store of a second database** is migrated there when the pool's `Secondary()` is given to Manage: `app.Manage(db, analytics.Secondary(), store)`. A test runs `sqlitetest.Migrate(t, analytics, store.Migrations())`.

### `sqlite/session.NewWith`

```go
func NewWith(db sqlite.DB, o Options) *Store
```

NewWith is `New` with the settings of `o`; the rows above are its refusals.

### `sqlite/session.Options`

```go
type Options struct {
	SweepEvery time.Duration
	Log        *slog.Logger
}
```

`SweepEvery` is how often `Run` deletes expired rows, 10 minutes when zero; an expired row is never loaded whether or not it was swept. `Log` receives each sweep that deleted rows (Info); `slog.Default()` when nil. A failed sweep is logged at Warn by `job.Every`, with the app's logger. There is no `Table`, unlike `pg/session.Options`: the table is always `bites_sessions`, so two `Sessions` types given one Store share it, and `Sessions.RevokeOwner` of one ends that owner's sessions of both. The database is not an option: it is the first argument of `New` and `NewWith`, and `Sweep` and the schema check always run on it, as does every other call of the Store itself; a call that must run on a transaction is made on [`Store.On(tx)`](#sqlitesessionstoreon).

### `sqlite/session.Store`

```go
type Store struct { /* unexported */ }
```

Store implements `session.SessionStore` over SQLite. Make one with `New`; the zero value is not usable. It is safe for concurrent use. An error is returned wrapped, `sqlite/session: <operation>: <sqlite error>`, with `errors.Is` and `errors.As` working through it; the framework answers a store error with a 500. A write waits for another writer up to the pool's busy timeout, then fails with `sqlite.ErrContention`.

### `sqlite/session.Store.Migrations`

```go
func (s *Store) Migrations() migrate.Set
```

Migrations is the schema of the table as the [`migrate.Set`](./migrate.md#migrateset) named `sqlitesession/bites_sessions`: version 1 is the SQL above, the `STRICT` table and its two indexes, each statement with `IF NOT EXISTS`. It makes the Store a `bites.MigrationSource`: `app.Manage(db, store)` hands the set to the `sqlite.Pool`, which applies it at start beside the application's own set ([`Pool.Migrate`](./sqlite.md)); a test applies it with `sqlitetest.Migrate(t, pool, store.Migrations())`. `Check` refuses to start on a table behind it.

### `sqlite/session.Store.MigrationTarget`

```go
func (s *Store) MigrationTarget() bites.Migrator
```

MigrationTarget returns the pool of the second database (`sqlite.Options.Database`) the Store was made on, and nil on the default database's. It makes the Store a [`bites.MigrationTarget`](./app.md#migrationtarget): `app.Manage(db, analytics.Secondary(), store)` applies `Migrations` on the second database.

### `sqlite/session.Store.ComponentName`

```go
func (s *Store) ComponentName() string
```

ComponentName is what the log and the errors of a failed start call the Store by: `sqlitesession/bites_sessions`, in `pg/session`'s form `<module>/<table>`.

### `sqlite/session.Store.Check`

```go
func (s *Store) Check(ctx context.Context) error
```

Check is the Store's check at start, run by `app.Manage` after the pool has migrated: it reads the table's version in `bites_migrations` once (version 0 when that table does not exist) and returns an error for a table behind `Migrations`, and nil otherwise. The error names the set and says `give the Store to app.Manage beside the sqlite.Pool it runs on, as app.Manage(db, store)`: the Store was not given to `Manage` beside the pool it runs on, or the pool is another one. The start stops with that error, naming the Store. That each statement fits the table is the pool's `Check`, which prepares them.

### `sqlite/session.Store.Load`

```go
func (s *Store) Load(ctx context.Context, id string) ([]byte, bool, error)
```

Load returns the data saved for `id`, and false when there is none or it has expired. A row has expired when its `expires` is not after `bites.Now(ctx)`, the application's clock (`Options.Clock`, `bitetest.Clock`), passed as a parameter and compared as text in the stored form: the clock that computed `expires` and that checks the expiry sealed in the cookie ([ADR 0056](../adr/0056-a-session-is-sealed-in-a-cookie-and-changed-by-returning-its-cookie.md)) decides, never SQLite's, so an application on a test clock does not disagree with the cookie. A ctx that carries no app reads `time.Now()`. A session saved with no data loads as empty, non-nil data.

### `sqlite/session.Store.Save`

```go
func (s *Store) Save(ctx context.Context, id, owner string, data []byte, expires time.Time) error
```

Save keeps `data` for `id` until `expires` under `owner`, replacing what `id` had, its owner included. It is an upsert on the hash of `id` (`INSERT ... ON CONFLICT (id_hash) DO UPDATE`). `expires` is stored in UTC, truncated to the millisecond; one past the year 9999 is stored as the end of it, since the column orders the text and a longer year sorts first. Nil `data` is stored as the empty BLOB. An empty owner is stored as NULL: the session is kept, and `DeleteOwner` never finds it. SQLite stores any owner text as it is given, a NUL byte and invalid UTF-8 included, and `DeleteOwner` finds it by the same bytes.

### `sqlite/session.Store.Renew`

```go
func (s *Store) Renew(ctx context.Context, old, id, owner string, data []byte, expires time.Time) (bool, error)
```

Renew keeps `data` for `id` until `expires` under `owner`, as `Save` does, only when `old` has a row that has not expired on `bites.Now(ctx)`, and says whether it did; it leaves `old` as it was. It is one `INSERT ... SELECT ... WHERE EXISTS` in one write transaction, which holds the database's write lock. A `Delete` or `DeleteOwner` of `old` that committed first is seen and nothing is written; one after it finds `id` under the owner. `expires` is stored to the millisecond, truncated. It is the `Renew` of [`session.SessionStore`](./security.md#sessionsessionstore), so the framework's `Set` from a loaded session is the `Renew` and the `Delete` of the old id, with no `Load` of it after the save.

### `sqlite/session.Store.Touch`

```go
func (s *Store) Touch(ctx context.Context, id string, expires time.Time) (bool, error)
```

Touch moves the expiry of `id` to `expires` and changes nothing else, owner and data included. It is an `UPDATE` of the live row and never an insert, so a session that was deleted, swept or has expired on the application's clock stays gone and Touch returns false: the framework calls it to slide a session ([`RefreshAfter`](./security.md#sessionsessionoptions)), so a slide that races `Sessions.RevokeOwner` cannot bring the session back.

### `sqlite/session.Store.Delete`

```go
func (s *Store) Delete(ctx context.Context, id string) error
```

Delete forgets `id`, so a copy of the cookie taken before `Session.Clear` opens nothing. Deleting an id that has nothing is not an error.

### `sqlite/session.Store.DeleteOwner`

```go
func (s *Store) DeleteOwner(ctx context.Context, owner, keep string) (int, error)
```

DeleteOwner forgets every session of `owner` but the one whose id is `keep` and returns how many rows it deleted, rows that expired and were not yet swept included. It is one `DELETE ... WHERE owner = $1`, served by the partial index on `owner`. An empty `keep` keeps none (`Sessions.RevokeOwner`), a session whose id is `""` included; a `keep` that is a session of `owner` is the one `Session.RevokeOthers` leaves. An owner with no session is `(0, nil)`. The empty owner names no one: it is `(0, nil)` with no query, and `Sessions.RevokeOwner` refuses it before it gets here.

### `sqlite/session.Store.On`

```go
func (s *Store) On(db sqlite.DB) *Bound
```

On returns the Store bound to `db`, usually the application's transaction: every call of the result runs on `db` and nowhere else, so a session change commits or rolls back with the application's own statements. A password change sets the hash and ends the other sessions of the owner in one transaction, keeping the caller's by its `Session.StoreID`:

```go
err := sqlite.WithTx(ctx, pool, sqlite.TxOptions{}, func(tx sqlite.Tx) error {
	// UPDATE users SET password_hash = ... run on tx
	_, err := store.On(tx).DeleteOwner(ctx, owner, in.S.StoreID())
	return err
})
```

Each write of the `Bound` is a savepoint of `db`, so a write that fails leaves the transaction as it was. The binding is a value, not a ctx: a call made on the Store itself runs on the pool, one made on the `Bound` runs on `db`, so nothing runs outside the transaction in silence. The Store does not begin, commit or roll back `db`. A `db` whose transaction has ended makes each call return `database/sql`'s error (`sql.ErrTxDone`), wrapped as `sqlite/session: <operation>: ...`, and does not fall back to the pool. A nil `db` panics at once, `sqlite/session.Store.On: db is nil: give the application's transaction, the tx that sqlite.WithTx gives its function`.

SQLite has one writer, which Postgres does not make a trap of: a read-write `sqlite.WithTx` holds the database's write lock from its `BEGIN`, so a write made on the Store itself while that transaction is open waits for it and, past the pool's busy timeout, fails with `sqlite.ErrContention`. Inside the transaction, make every session change on the `Bound`.

### `sqlite/session.Bound`

```go
type Bound struct { /* unexported */ }
```

Bound is a Store bound to one `sqlite.DB`, made by [`Store.On`](#sqlitesessionstoreon). It has `Load`, `Save`, `Renew`, `Touch`, `Delete` and `DeleteOwner` with the signatures and the behaviour of the Store's, on the bound DB, and implements `session.SessionStore`; it has no `Sweep`, `Run`, `Check` or `Migrations`, which are the Store's and always run on the pool. Its zero value is not usable.

### `sqlite/session.Store.Sweep`

```go
func (s *Store) Sweep(ctx context.Context) (int, error)
```

Sweep deletes the rows whose `expires` has passed on `bites.Now(ctx)` (`Run`'s ctx carries the app's clock; any other ctx reads `time.Now()`), always on the pool and never on a `Bound`, in batches of 1000, and returns how many. Each batch is one `DELETE` in a `sqlite.WithTx` of its own, which holds the database's one write lock from its `BEGIN IMMEDIATE` and commits, so a request's write waits for one batch at most, never for the whole sweep. `Run` calls it every `SweepEvery`; call it directly to sweep at another moment. SQLite has no row lock and no `SKIP LOCKED`: several Stores that sweep at once take the lock in turn, so each row is deleted once, and a batch that waits past the pool's busy timeout fails the sweep with `sqlite.ErrContention`, tried again at the next tick.

### `sqlite/session.Store.Run`

```go
func (s *Store) Run(ctx context.Context) error
```

Run deletes expired rows every `SweepEvery` until `ctx` ends and returns once a sweep in progress has ended, nil when `ctx` ended: it makes the Store a `bites.Runner`, which `app.Manage` runs on its own goroutine for the life of the app. It is built on [`job.Every`](./app.md#jobevery) named `sqlitesession/bites_sessions`, so the first sweep is after one `SweepEvery`, not at start, and it runs on the app's clock (`bitetest.Clock` in a test). A failed sweep is logged at Warn by `Every`, with the app's logger, and tried again at the next tick. A second `Run` on a Store that has run returns the error `sqlite/session: Run is already running, or has run: a Store has one sweep, so give it to app.Manage once`. Give a file one Store: a second Store given to the same app is refused by `app.Manage`, which panics with `"sqlitesession/bites_sessions" is given twice`, since both have that name, and two processes on one file sweep the same rows in turn, which is harmless and wasteful.

### `sqlite/session.Bound.Renew`

```go
func (b *Bound) Renew(ctx context.Context, old, id, owner string, data []byte, expires time.Time) (bool, error)
```

Renew is [`Store.Renew`](#sqlitesessionstorerenew) run on the DB the [`Bound`](#sqlitesessionbound) was made for by [`Store.On`](#sqlitesessionstoreon).

### `sqlite/session.Bound.Load`, `sqlite/session.Bound.Save`, `sqlite/session.Bound.Touch`, `sqlite/session.Bound.Delete`, `sqlite/session.Bound.DeleteOwner`

```go
func (b *Bound) Load(ctx context.Context, id string) ([]byte, bool, error)
func (b *Bound) Save(ctx context.Context, id, owner string, data []byte, expires time.Time) error
func (b *Bound) Touch(ctx context.Context, id string, expires time.Time) (bool, error)
func (b *Bound) Delete(ctx context.Context, id string) error
func (b *Bound) DeleteOwner(ctx context.Context, owner, keep string) (int, error)
```

Each is the Store's method of the same name ([`Store.Load`](#sqlitesessionstoreload), [`Store.Save`](#sqlitesessionstoresave) and the others) run on the DB the [`Bound`](#sqlitesessionbound) was made for by [`Store.On`](#sqlitesessionstoreon), so a session is saved in the transaction of the request that changed it.
