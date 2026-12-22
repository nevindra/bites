# SQLite

**Keep an application's data in one SQLite file with the `sqlite` module: the declarations, transactions, pages and tests of `pg`, for an application on one instance.**

**Reference:** [`sqlite`](../reference/sqlite.md) · **Design:** [Database](../design/database.md)

`github.com/nevindra/bites/modules/sqlite` runs on modernc.org/sqlite, SQLite compiled to Go, so the build needs no C compiler. Every name is the one [Using the database](./database.md) teaches for `pg`. This page shows what differs.

```sh
go get github.com/nevindra/bites/modules/sqlite
```

Use it for an application on **one instance**. SQLite is a file on one machine with one writer at a time. An application that grows to several instances moves to [`pg`](./database.md).

## Opening the pool

<!-- compiles-with: var migrations migrate.Set -->
<!-- compiles: body -->
```go
db := sqlite.Open("data/app.db", sqlite.Options{}) // the file is made if missing; its folder must exist
app := bites.New()
app.Manage(db, migrations) // the pool is the Migrator, as pg's is
```

`Open` takes a path, never a DSN. It sets what SQLite leaves off:

| setting | value | why |
|---|---|---|
| foreign keys | on | SQLite ignores a foreign key by default |
| journal | WAL | readers go on while one connection writes |
| synchronous | `NORMAL`; `FULL` with `Options.Durable` | NORMAL can lose acknowledged commits on power loss or an OS crash; a process crash loses nothing |
| busy timeout | **5 seconds** (`Options.BusyTimeout`) | a second writer waits, then is a 503 |
| writing connections | **1** | SQLite has one writer, so writes take turns |
| reading connections | **twice the CPUs, at least 4** (`Options.MaxConns`) | reads run in parallel and never wait for a write's turn |
| transactions | `BEGIN IMMEDIATE` | a write transaction waits at its start, never halfway |
| double-quoted strings | off | a misspelled `"column"` is an error, not a string |

A statement that only reads runs on a reading connection. Every other statement and every read-write transaction take turns on the writer, up to the busy timeout.

A write on the pool from inside `sqlite.WithTx` waits for its own transaction. It fails as `sqlite.ErrContention`, so run it on the `tx`.

`":memory:"` is refused: each connection would get a database of its own. A test uses `sqlitetest.Open`.

## Tables

```sql
CREATE TABLE notes (
	id         INTEGER PRIMARY KEY,
	title      TEXT NOT NULL,
	created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
) STRICT;
CREATE INDEX notes_created ON notes (created_at, id);
```

- Every table is `STRICT`. `Check` refuses one that is not, since SQLite would store `'abc'` in an INTEGER column.
- A time is `TEXT` in UTC to the millisecond: `2026-12-06T03:11:12.123Z`. Default it with the `strftime` above, so the database's times and the app's sort together. `Check` refuses `CURRENT_TIMESTAMP` and any other default of another form, since it writes `2026-12-06 03:11:12`, which sorts before every `T` time of the day.
- A `uuid.UUID` from `bites.NewID`, a `bites.Date` and any type with a text form are stored as text.
- JSON is a `json.RawMessage` field on a `TEXT` column.

## Changing a table

SQLite cannot make a table `STRICT` or change a column in place. A new migration rebuilds it:

```sql
CREATE TABLE notes_new (
	id         INTEGER PRIMARY KEY,
	title      TEXT NOT NULL,
	created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
) STRICT;
INSERT INTO notes_new SELECT * FROM notes;
DROP TABLE notes;
ALTER TABLE notes_new RENAME TO notes;
CREATE INDEX notes_created ON notes (created_at, id);
```

Rows of other tables that refer to `notes` stay, since a migration runs with foreign keys off. So `ON DELETE` and `ON UPDATE` do not fire while it runs. A version that leaves a row referring to nothing is refused. Create the indexes and triggers again, and remove any `PRAGMA foreign_keys` line.

See [`Pool.Migrate`](../reference/sqlite.md#sqlitepoolmigrate).

## Declaring and running

<!-- compiles-with: type Notes struct{ db sqlite.DB }; type GetNote struct{ ID int64 `path:"id"` } -->
<!-- compiles: decls -->
```go
type Note struct {
	ID        int64     `json:"id" db:",default"`
	Title     string    `json:"title"`
	CreatedAt time.Time `json:"created_at" db:",default"`
}

var notes = sqlite.NewTable[Note]("notes")
var findNote = sqlite.NewQuery[Note](`SELECT id, title, created_at FROM notes WHERE id = $1`)
var listNotes = sqlite.NewFeed[Note](`SELECT id, title, created_at FROM notes`, sqlite.Desc("created_at", "id"))

func (n *Notes) Get(ctx context.Context, in GetNote) (Note, error) {
	return findNote.One(ctx, n.db, in.ID) // no row: a 404
}

func (n *Notes) List(ctx context.Context, in sqlite.FeedQuery) (sqlite.FeedPage[Note], error) {
	return listNotes.Fetch(ctx, n.db, in)
}
```

Placeholders are `$1`, `$2`, as in `pg`. SQLite's other spellings (`?`, `:name`, `@name`) are refused when declared. A call with more or fewer arguments than the SQL's placeholders is an error.

Nullable columns scan into `bites.Opt[T]` or pointer fields (`*T`, including `*time.Time` and `*bites.Date`). The start refuses one read into a plain field, unless a condition names the column. For a non-`id` generated primary key, tag the field `` `db:",key,default"` ``.

## What differs from pg

| | `pg` | `sqlite` |
|---|---|---|
| row lock | `FOR UPDATE` inside `pg.WithTx` | refused: `sqlite.WithTx` holds the database's write lock from its start |
| isolation | `TxOptions.Isolation` | none: every transaction is serializable |
| keys of a `NewKeyed` | `WHERE order_id = ANY($1)` | `WHERE order_id IN (SELECT value FROM json_each($1))` |
| time | `timestamptz`, microseconds | `TEXT`, UTC, milliseconds |
| foreign key error | names the constraint | names nothing: SQLite does not say which |
| a busy database | serialization failure, deadlock: 503 | another writer past the busy timeout: 503 |
| `Describe`, `ReadSchema` | built | not yet |

A foreign key violation on a `DELETE` is a 409. On an insert or update it is a 422.

## Transactions

<!-- compiles-with: var h *Notes; var id int64 -->
<!-- compiles: body -->
```go
err := sqlite.WithTx(ctx, h.db, sqlite.TxOptions{}, func(tx sqlite.Tx) error {
	n, err := findNote.One(ctx, tx, id)
	if err != nil {
		return err
	}
	_, err = notes.Update(ctx, tx, n)
	return err
})
```

A `Tx` inside a `Tx` is a savepoint. `TxOptions{ReadOnly: true}` never waits for the writer and refuses a write.

A write cut short by its context ends the whole transaction, as a full disk does. Every later statement in it is an error, so return the error.

See [`WithTx`](../reference/sqlite.md#sqlitewithtx).

## Sessions and jobs

<!-- compiles-with: type Login struct{ UserID int64 }; var keys []bites.Key -->
<!-- compiles: body -->
```go
import (
	sqlitejobs "github.com/nevindra/bites/modules/sqlite/jobs"
	sqlitesession "github.com/nevindra/bites/modules/sqlite/session"
)

db := sqlite.Open("data/app.db", sqlite.Options{})
store := sqlitesession.New(db) // a session a sign-out revokes
queue := sqlitejobs.New(db)    // a queue that survives a restart
app.Manage(db, migrations, store, queue, queue.Worker())
session.NewSessions[Login](app, session.SessionOptions{Keys: keys, Store: store})
```

They have the names of [`pg/session`](../reference/pgsession.md) and [`pg/jobs`](./background-jobs.md). `sqlite/jobs` shares the `pg/jobs` API, including `Options.OnFailed`, `Job.Fail`, transactional `Cancel(ctx, db, id)` and `Retry(ctx, db, id)`, `Queue.Rescue`, and package-level `Migrations()`. The differences:

- Their tables are fixed: `bites_sessions` and `bites_jobs`.
- A `New` of either package adds its statements to every `Check`, so give the pool its migrations through `app.Manage`.
- A job enqueued in a transaction runs at the Worker's next poll, within **1 second**. One enqueued on the pool wakes the Worker at once.
- `Job.Complete`, `Job.Fail` and `Job.Fence` take a [`sqlite.Tx`](../reference/sqlite.md#sqlitetx): the `tx` of `sqlite.WithTx`, or of `pool.BeginTx(ctx, nil)`. A pool does not compile.

A rate limit, a cache and an idempotency key on one instance need no table: use the core's in-memory stores.

## Testing

<!-- compiles: decls -->
```go
func TestEveryDeclarationFitsTheDatabase(t *testing.T) {
	db := sqlitetest.Open(t) // a new file in t.TempDir(): no service, never skipped
	sqlitetest.Migrate(t, db, migrations)
	sqlitetest.Check(t, db) // every declaration, every table STRICT, every Feed served by an index
}
```

`sqlitetest` has the names of `pgtest`: `Begin`, `Exists`, `Missing`, `Rows`, `Insert`, `Statements`, `CheckSeed`. Its pool waits **1 second** for a lock, not five, so a test that blocks on itself fails fast.

See [Using the database](./database.md) for declarations, pages, sorts, seeds and factories, which work the same.
