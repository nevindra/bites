# pg/session

**The module that keeps sessions in Postgres as a `session.OwnerSessionStore`, so a session can be ended at once and every session of one User with `RevokeOwner`, with the session id stored only as its SHA-256 and expired rows swept.**

**Guide:** [Security](../guide/security.md) · **Design:** [Security](../design/security.md)

`github.com/nevindra/bites/modules/pg/session` is a package of the `modules/pg` module ([ADR 0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md)), so the core carries none of it. It depends on `github.com/jackc/pgx/v5` at v5.10.0. Its names are not checked by the documentation tests, which read the root, `bitetest`, `stdhttp` and `migrate`; its own tests are run with `cd modules/pg/session && go test ./...`, and the tests that need a database run when `BITES_PG_URL` names one and are skipped, with a message naming it, otherwise. The decision is [ADR 0082](../adr/0082-a-postgres-session-store-is-a-module.md); the interfaces it implements are [`SessionStore`](./security.md) and `OwnerSessionStore` ([ADR 0056](../adr/0056-a-session-is-sealed-in-a-cookie-and-changed-by-returning-its-cookie.md)).

```go
db := pg.Open(cfg.DatabaseURL, pg.Options{})
store := session.New(db)
app.Manage(db, store) // the pool makes the table at start; the store checks it and sweeps it
logins := session.NewSessions[Login](app, session.SessionOptions{Keys: keys, Store: store})
```

The table, as version 1 of `Migrations` makes it for the default name:

```sql
CREATE TABLE IF NOT EXISTS "bites_sessions" (
	id_hash bytea PRIMARY KEY,
	owner   text,
	data    bytea NOT NULL,
	expires timestamptz NOT NULL
);
CREATE INDEX IF NOT EXISTS "bites_sessions_owner_idx" ON "bites_sessions" (owner) WHERE owner IS NOT NULL;
CREATE INDEX IF NOT EXISTS "bites_sessions_expires_idx" ON "bites_sessions" (expires);
```

**Changing the table from the application.** A deletion inside the application's own statement is a plain `DELETE FROM "bites_sessions" WHERE owner = $1` for every session of an owner; for one session the key is the hash of the id, `WHERE id_hash = sha256($1::bytea)` (Postgres 11 and later), for an operator who holds an id, since the id itself is never stored and the application never sees it. An application may add its own columns, constraints or foreign keys to the table through its own migration, provided the columns pg/session uses stay as `Migrations` makes them (`id_hash bytea` as the primary key, `owner text` that may be NULL, `data bytea`, `expires timestamptz`) and a column it adds either has a default or may be NULL, since pg/session's `INSERT` names only those four. A foreign key from `owner` to a users table makes a session of an unknown owner a refused `SaveOwned`.

### `pg/session.New`

```go
func New(db DB) *Store
```

New returns a Store on `db`, the application's pool (the `*pg.Pool` of `pg.Open`, or any [`DB`](#pgsessiondb)), with the default table, sweep and logger; it connects nothing and creates nothing. [`NewWith`](#pgsessionnewwith) takes the settings. It panics for each row of the table below, `pg/session.New: <reason>` (`pg/session.NewWith: <reason>` from `NewWith`) and `registered at file.go:N` on the next line.

| Mistake | Message begins |
|---|---|
| `db` is nil | `db is nil: give the application's pool, the *pg.Pool that pg.Open(url, pg.Options{}) returns, or any DB` |
| `Table` has a character other than letters, digits and underscore, starts with a digit, or is over 50 bytes | `Table "<name>" is not a plain identifier: give letters, digits and underscores, not starting with a digit, at most 50 bytes, or leave it empty for "bites_sessions"` |
| `SweepEvery` is negative | `SweepEvery is <d>, which is not a time: give a positive duration, or zero for 10m0s` |

A Store is a [Component](./app.md#appmanage): `app.Manage(db, store)` is all the wiring. The app's pool applies the store's [`Migrations`](#pgsessionstoremigrations) at start, the store's [`Check`](#pgsessionstorecheck) refuses a table behind them, and its [`Run`](#pgsessionstorerun) sweeps expired rows for the life of the app. Give the store to `Manage` after the pool, so it stops first.

### `pg/session.NewWith`

```go
func NewWith(db DB, o Options) *Store
```

NewWith is `New` with the settings of `o`; the rows above are its refusals.

### `pg/session.Options`

```go
type Options struct {
	Table      string
	SweepEvery time.Duration
	Log        *slog.Logger
}
```

`Table` is the table the sessions are kept in, `bites_sessions` when empty: a plain identifier, at most 50 bytes so the index names fit Postgres's 63; applications that share a database and want separate sessions use different tables. `SweepEvery` is how often `Run` deletes expired rows, 10 minutes when zero; an expired row is never loaded whether or not it was swept. `Log` receives each failed sweep (Warn) and each sweep that deleted rows (Info); `slog.Default()` when nil. The database is not an option: it is the first argument of `New` and `NewWith`, and `Sweep` and the schema check always run on it, as does every other call of the Store itself; a call that must run on a transaction is made on [`Store.On(tx)`](#pgsessionstoreon).

### `pg/session.Store`

```go
type Store struct { /* unexported */ }
```

Store implements `session.OwnerSessionStore` over Postgres. Make one with `New`; the zero value is not usable. It is safe for concurrent use, and any number of instances may share a table. A Postgres error is returned wrapped, `pg/session: <operation>: <pgx error>`, with `errors.Is` and `errors.As` working through it; the framework answers a store error with a 500.

### `pg/session.Store.Migrations`

```go
func (s *Store) Migrations() migrate.Set
```

Migrations is the schema of this Store's table as the [`migrate.Set`](./migrate.md#migrateset) named `pgsession/<table>`: version 1 is the SQL above, the table and its two indexes, each statement with `IF NOT EXISTS`, so a table made before versions existed is taken up as version 1. It makes the Store a `bites.MigrationSource`: `app.Manage(db, store)` hands the set to the `pg.Pool`, which applies it at start beside the application's own set; a tool that is not an app runs it with [`pg/migrate.Run`](./pgmigrate.md#pgmigraterun) ([ADR 0098](../adr/0098-a-schema-migration-is-a-numbered-set-the-core-describes-and-a-module-runs.md)). `Check` refuses to start on a table behind it.

### `pg/session.Store.Name`

```go
func (s *Store) Name() string
```

Name is what the log and the errors of a failed start call the Store by: `pgsession/<table>`, `pgsession/bites_sessions` by default. Two Stores on two tables are two Components with two names.

### `pg/session.Store.Check`

```go
func (s *Store) Check(ctx context.Context) error
```

Check is the Store's check at start, run by `app.Manage` after the pool has migrated: it reads the table's version in `bites_migrations` once and returns an error that names the set and says `give the set to app.Manage beside the database pool` for a table behind `Migrations` (the Store was not given to `Manage` beside the pool it runs on, or the pool is another one), and nil otherwise. The start stops with that error, naming the Store.

### `pg/session.Store.Load`

```go
func (s *Store) Load(ctx context.Context, id string) ([]byte, bool, error)
```

Load returns the data saved for `id`, and false when there is none or it has expired. A row has expired when its `expires` is not after `bites.Now(ctx)`, the application's clock (`Options.Clock`, `bitetest.Clock`), passed as a parameter: the clock that computed `expires` and that checks the expiry sealed in the cookie ([ADR 0056](../adr/0056-a-session-is-sealed-in-a-cookie-and-changed-by-returning-its-cookie.md)) decides, never Postgres's `now()`, so an application on a test clock and a database whose clock drifts do not disagree with the cookie. A ctx that carries no app reads `time.Now()`.

### `pg/session.Store.Save`

```go
func (s *Store) Save(ctx context.Context, id string, data []byte, expires time.Time) error
```

Save keeps `data` for `id` until `expires`, replacing what `id` had, its owner included, which becomes none. It is an upsert on the hash of `id`. The framework calls `SaveOwned` instead for a session type with a `SessionOwner` method.

### `pg/session.Store.SaveOwned`

```go
func (s *Store) SaveOwned(ctx context.Context, id, owner string, data []byte, expires time.Time) error
```

SaveOwned is `Save` that also records `owner` for `id`, replacing the owner `id` had. An empty owner is stored as NULL: the session is kept, and `DeleteOwner` never finds it. An owner is text Postgres can store: one with a NUL byte or invalid UTF-8 is an error from the database, a 500; a User's id is neither.

### `pg/session.Store.Renew`

```go
func (s *Store) Renew(ctx context.Context, old, id, owner string, data []byte, expires time.Time) (bool, error)
```

Renew keeps `data` for `id` until `expires` under `owner`, as `SaveOwned` does (an empty owner is `Save`'s NULL), only when `old` has a row that has not expired on `bites.Now(ctx)`, and says whether it did; it leaves `old` as it was. It is one `INSERT ... SELECT ... WHERE EXISTS` that reads the old row `FOR SHARE`, one round trip. A `Delete` or `DeleteOwner` of `old` that committed first, or that held its lock, is seen and nothing is written; one that starts after it commits finds `id` under the owner. It makes the Store a [`session.RenewSessionStore`](./security.md#sessionrenewsessionstore), so the framework's `Set` from a loaded session is the `Renew` and the `Delete` of the old id, with no `Load` of it after the save.

### `pg/session.Store.Touch`

```go
func (s *Store) Touch(ctx context.Context, id string, expires time.Time) (bool, error)
```

Touch moves the expiry of `id` to `expires` and changes nothing else, owner and data included. It is an `UPDATE` of the live row and never an insert, so a session that was deleted, swept or has expired on the application's clock stays gone and Touch returns false: the framework calls it to slide a session ([`RefreshAfter`](./security.md#sessionsessionoptions)), so a slide that races `Sessions.RevokeOwner` cannot bring the session back.

### `pg/session.Store.Delete`

```go
func (s *Store) Delete(ctx context.Context, id string) error
```

Delete forgets `id`. Deleting an id that has nothing is not an error.

### `pg/session.Store.DeleteOwner`

```go
func (s *Store) DeleteOwner(ctx context.Context, owner, keep string) (int, error)
```

DeleteOwner forgets every session of `owner` but the one whose id is `keep` and returns how many rows it deleted, rows that expired and were not yet swept included. An empty `keep` keeps none (`Sessions.RevokeOwner`); a `keep` that is a session of `owner` is the one `Session.RevokeOthers` leaves. An owner with no session is `(0, nil)`. The empty owner names no one: it is `(0, nil)` with no query, and `Sessions.RevokeOwner` refuses it before it gets here.

### `pg/session.DB`

```go
type DB interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}
```

DB is what `New`, `NewWith` and `Store.On` accept: the two methods a Store runs its statements with. The `*pg.Pool` of `pg.Open`, a `*pgxpool.Pool`, a `pgx.Tx`, a `*pgxpool.Conn`, a `*pgx.Conn` and a `pg.DB` all satisfy it, so nothing needs wrapping.

### `pg/session.Store.On`

```go
func (s *Store) On(db DB) *Bound
```

On returns the Store bound to `db`, usually the application's transaction: every call of the result runs on `db` and nowhere else, so a session change commits or rolls back with the application's own statements. A password change sets the hash and ends the other sessions of the owner in one transaction, keeping the caller's by its `Session.StoreID`:

```go
err := pg.Tx(ctx, pool, pg.TxOptions{}, func(tx pg.DB) error {
	// UPDATE users SET password_hash = ... run on tx
	_, err := store.On(tx).DeleteOwner(ctx, owner, in.S.StoreID())
	return err
})
```

The binding is a value, not a ctx: a call made on the Store itself runs on the pool, one made on the `Bound` runs on `db`, so nothing runs outside the transaction in silence. The Store does not begin, commit or roll back `db`. A `db` whose transaction has ended makes each call return the pgx error (`pgx.ErrTxClosed`), wrapped as `pg/session: <operation>: ...`, and does not fall back to the pool. A nil `db` panics at once, `pg/session.Store.On: db is nil: give the application's transaction, such as the tx of pg.Tx or the pgx.Tx that pool.Begin(ctx) returned`.

### `pg/session.Bound`

```go
type Bound struct { /* unexported */ }
```

Bound is a Store bound to one DB, made by [`Store.On`](#pgsessionstoreon). It has `Load`, `Save`, `SaveOwned`, `Renew`, `Touch`, `Delete` and `DeleteOwner` with the signatures and the behaviour of the Store's, on the bound DB, and implements `session.OwnerSessionStore`; it has no `Sweep`, `Run`, `Check` or `Migrations`, which are the Store's and always run on the pool. Its zero value is not usable.

### `pg/session.Store.Sweep`

```go
func (s *Store) Sweep(ctx context.Context) (int, error)
```

Sweep deletes the rows whose `expires` has passed on `bites.Now(ctx)` (`Run`'s ctx carries the app's clock; any other ctx reads `time.Now()`), always on the pool and never on a `Bound`, in batches of 1000 so no sweep holds a long transaction, and returns how many. `Run` calls it every `SweepEvery`; call it directly to sweep at another moment. Several instances may sweep at once: each batch takes its rows with `FOR UPDATE SKIP LOCKED`, so a row one is deleting is skipped by the others and none waits.

### `pg/session.Store.Run`

```go
func (s *Store) Run(ctx context.Context) error
```

Run deletes expired rows every `SweepEvery` until `ctx` ends and returns once a sweep in progress has ended, nil when `ctx` ended: it makes the Store a `bites.Runner`, which `app.Manage` runs on its own goroutine for the life of the app. It is built on [`job.Every`](./app.md#jobevery) named `pgsession/<table>`, so the first sweep is after one `SweepEvery`, not at start, and it runs on the app's clock (`bitetest.Clock` in a test). A failed sweep is logged at Warn by `Every`, with the app's logger, and tried again at the next tick. A second `Run` on a Store that has run returns the error `pg/session: Run is already running, or has run: a Store has one sweep, so give it to app.Manage once`. Stores on one table sweep the same rows, which is harmless and wasteful: give a table to one Store; Stores on different tables each sweep their own.

### `pg/session.Bound.Renew`

```go
func (b *Bound) Renew(ctx context.Context, old, id, owner string, data []byte, expires time.Time) (bool, error)
```

Renew is [`Store.Renew`](#pgsessionstorerenew) run on the DB the [`Bound`](#pgsessionbound) was made for by [`Store.On`](#pgsessionstoreon).

### `pg/session.Bound.Load`, `pg/session.Bound.Save`, `pg/session.Bound.SaveOwned`, `pg/session.Bound.Touch`, `pg/session.Bound.Delete`, `pg/session.Bound.DeleteOwner`

```go
func (b *Bound) Load(ctx context.Context, id string) ([]byte, bool, error)
func (b *Bound) Save(ctx context.Context, id string, data []byte, expires time.Time) error
func (b *Bound) SaveOwned(ctx context.Context, id, owner string, data []byte, expires time.Time) error
func (b *Bound) Touch(ctx context.Context, id string, expires time.Time) (bool, error)
func (b *Bound) Delete(ctx context.Context, id string) error
func (b *Bound) DeleteOwner(ctx context.Context, owner, keep string) (int, error)
```

Each is the Store's method of the same name ([`Store.Load`](#pgsessionstoreload), [`Store.Save`](#pgsessionstoresave) and the others) run on the DB the [`Bound`](#pgsessionbound) was made for by [`Store.On`](#pgsessionstoreon), so a session is saved in the transaction of the request that changed it.
