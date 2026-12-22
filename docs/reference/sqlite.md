# sqlite

**The module that reads and writes SQLite with SQL written by hand, in the names and shapes of [`pg`](./pg.md): every statement declared at package level and checked against the database file before the first request, rows read into structs by name, transactions that take the write lock at their BEGIN, constraint violations answered with their status, keyset and offset pages, seeds and factories, a log of slow statements, migrations, and a pool that is a Component of the app, with limits on.**

**Guide:** [Using the database](../guide/database.md) · **Design:** [Database](../design/database.md)

`github.com/nevindra/bites/modules/sqlite` is a module of its own ([ADR 0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md)), so the core carries none of it. It depends on `modernc.org/sqlite` at v1.63.0 (SQLite 3.54.1 compiled to Go, no cgo) through `database/sql`. Its names are not checked by the documentation tests, which read the root, `bitetest`, `stdhttp` and `migrate`; its own tests are run with `cd modules/sqlite && go test ./...`, and need no server and no variable: each test has a database file in `t.TempDir()`. The decision is [ADR 0122](../adr/0122-sqlite-is-a-module-of-its-own-with-pgs-shape-over-database-sql-and-modernc.md).

```go
type User struct {
	ID        int64 `db:",default"`
	Email     string
	Age       bites.Opt[int]
	CreatedAt time.Time `db:",default"`
}

var (
	users    = sqlite.NewTable[User]("users")
	findUser = sqlite.NewQuery[User](`SELECT id, email, age, created_at FROM users WHERE id = $1`)
)

type Users struct{ db sqlite.DB }

func (h *Users) Get(ctx context.Context, in struct {
	ID int64 `path:"id"`
}) (User, error) {
	return findUser.One(ctx, h.db, in.ID) // no row: a 404
}
```

```sql
CREATE TABLE users (
	id         INTEGER PRIMARY KEY,
	email      TEXT NOT NULL UNIQUE,
	age        INTEGER,
	created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
) STRICT;
```

**What differs from `pg`.** The names, the placeholders (`$1`, `$2`) and the rules of rows and fields are `pg`'s. Where SQLite differs, the difference is a refusal or is said on the name it touches:

| `pg` | `sqlite` | Why |
|---|---|---|
| `SELECT ... FOR UPDATE` in `pg.WithTx` | refused when declared; read and write inside `sqlite.WithTx` | SQLite has no row lock; its transaction holds the database's one write lock from `BEGIN IMMEDIATE` |
| `= ANY($1)` in `NewKeyed` | `IN (SELECT value FROM json_each($1))`, refused when missing | SQLite has no array; the keys are bound as one JSON array |
| `timestamptz` | `TEXT` holding `2026-12-06T03:11:12.123Z` | `STRICT` has no date type; UTC text to the millisecond sorts as time |
| `uuid` | `TEXT` holding the uuid's text | SQLite has no uuid type |
| `pg.DB` of pgx's types | `sqlite.DB` of `database/sql`'s types | the module is a layer over the driver the application runs |
| `TxOptions.Isolation` | none | every SQLite transaction is serializable |
| `KindExclusion` | none | SQLite has no exclusion constraint |
| a foreign key error names its constraint | names nothing | SQLite's message is `FOREIGN KEY constraint failed` |
| `Describe`, `ReadSchema` | not in this module | left until an application on SQLite asks |
| `pg/migrate` | [`Pool.Migrate`](#sqlitepoolmigrate), in this module | no program runs migrations without the pool yet |
| `pgtest.Open` needs `BITES_PG_URL` | [`sqlitetest.Open`](#sqlitetestopen) makes a file, never skips | SQLite is a file |

**Rows and fields.** A result's columns fill the exported fields of `T` by name: a field's column is its name in snake_case (`bites.SnakeCase`: `CreatedAt` is `created_at`, `UserID` is `user_id`), or the name its `db` tag gives (`` `db:"mail"` ``). `db:"-"` leaves a field out; unexported fields are not columns; an embedded struct's fields are the row's, with field shadowing following Go's promotion rules (a shallower field shadows deeper embedded fields of the same Go name). The tag's options are `key`, `default` and `updated` (see [`sqlite.NewTable`](#sqlitenewtable)). A field that may be NULL is a `bites.Opt` (absent for NULL) or a pointer (`*string`, `*int64`, `*time.Time`, `*uuid.UUID`, `*bites.Date`, etc., supported in both `Check` and scanning). `T` may instead be one scalar (`int64`, `string`, `bool`, `time.Time`, `uuid.UUID`, a `sql.Scanner`) for a statement of one column. A field is read by `database/sql`, but for:

| Field | Read from |
|---|---|
| `time.Time` | text in the stored form, any RFC 3339 time, SQLite's own `YYYY-MM-DD HH:MM:SS[.SSS]` and `YYYY-MM-DD` (what `datetime('now')` and `date('now')` give, read as UTC); always UTC. A column's default, and what orders a Feed, are held to the stored form (below) |
| a type whose pointer is an `encoding.TextUnmarshaler` and not a `sql.Scanner` (`uuid.UUID`, `bites.Date`) | its text form |
| `json.RawMessage` (and `jsontext.Value`, the same type) | the column's text or bytes, copied; NULL as nil |
| `bites.Opt[E]` | NULL as absent, else as `E` is read |
| `*E` (a single pointer, such as `*string`, `*int64`, `*time.Time`, `*uuid.UUID`, `*bites.Date`) | NULL as nil, else as `E` is read |

Errors that a result does not fit begin with the declaration:

| What does not fit | Error contains |
|---|---|
| a column `T` has no field for | `answers the column "age", which app.User has no field for` |
| a field no column fills | `answers no column "nickname" for User.Nickname` |
| a column named twice | `answers the column "id" twice` |
| a nullable column into a field that takes no NULL ([`Pool.Check`](#sqlitepoolcheck)) | `the column "age" is users.age, which may be NULL, and it is read into User.Age (int)` |
| a value that cannot be read into the field | `the column "age" cannot be read into User.Age (int) ... cast the column in the SQL` |
| a number into a `time.Time` | `the column holds int64, and a time is stored as text` |
| a scalar `T` with several columns | `answers 2 columns (id, email) and reads them into int64, which holds one` |

**Arguments.** Placeholders are `$1`, `$2` ..., which SQLite binds by number, and a call gives one argument for each, or is an error before sending (`the SQL takes 2 arguments ($1 to $2) and was given 3`): SQLite itself drops an argument it has no placeholder for without a word. A `$n` inside a literal, a quoted name (`"..."`, `` `...` ``, `[...]`) or a comment is not a placeholder. The pool binds:

| Argument | Bound as |
|---|---|
| `time.Time`, and a `bites.Opt` of one | text, UTC, truncated to the millisecond: `2026-12-06T03:11:12.123Z`. A year outside **0000 to 9999** is an error, since its text would not sort or read back |
| `json.RawMessage` (and `jsontext.Value`) | its text, which SQLite's JSON functions read and a `TEXT` column takes; nil as NULL |
| a `driver.Valuer` (`bites.ULID`) | what its `Value` gives (a `ULID` is a uuid's text) |
| a type with an `encoding.TextMarshaler` (`uuid.UUID`, `bites.Date`) | its text |
| `bites.Opt[E]` | NULL when absent, else as `E` is bound |
| anything else | as `database/sql` binds it (`bool` as 0 or 1) |

The binding is the pool's, so it holds for a raw `pool.QueryContext` and a `*sql.Tx` of the pool too. A `*sql.DB` you opened yourself has none of it, so every declaration refuses one (`a *sql.DB is not a DB of this module`).

**Errors a handler returns as they are**, through the core's status walk ([ADR 0049](../adr/0049-errors-are-found-with-errors-as-and-timeouts-wait.md)):

| Error | Answer |
|---|---|
| [`sqlite.ErrNotFound`](#sqliteerrnotfound) | 404, detail `not found` |
| [`sqlite.ConstraintError`](#sqliteconstrainterror) of `KindUnique`, `KindReferenced` | 409 with the members `constraint` and `columns` |
| `sqlite.ConstraintError` of `KindForeignKey` | 422 with the members `constraint` and `columns` |
| `sqlite.ConstraintError` of `KindNotNull`, `KindCheck` | 500, logged with the constraint |
| [`sqlite.ErrContention`](#sqliteerrcontention) | 503 with `Retry-After: 1` |
| any other error of a statement | 500, logged with the declaration and SQLite's error |

### `sqlite.DB`

```go
type DB interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}
```

DB is where a statement runs: a [`*sqlite.Pool`](#sqlitepool) or a [`sqlite.Tx`](#sqlitetx), with `database/sql`'s own signatures. A handler's struct holds one, so a test gives it the transaction of [`sqlitetest.Begin`](#sqlitetestbegin). A DB that is a `sqlite.Tx` is a transaction to `sqlite`: [`sqlite.WithTx`](#sqlitewithtx) makes a savepoint in it.

### `sqlite.NewQuery`

```go
func NewQuery[T any](sql string, opts ...DeclOption) *Query[T]
```

NewQuery declares a statement whose rows fill `T`. It is called at package level (`var findUser = sqlite.NewQuery[User](...)`), so [`Pool.Check`](#sqlitepoolcheck) prepares it before the first request; a declaration inside a function works and is checked by the next `Check`. It records the file and line it was called from, which every error of the statement begins with (`users.go:12 sqlite.NewQuery[app.User] (SELECT id, email ...)`).

It panics, naming the file and line, for:

| Mistake | Panic contains |
|---|---|
| empty SQL | `the SQL is empty` |
| an unterminated literal, quoted name or comment | `a string literal ' is never closed in the SQL` |
| a placeholder SQLite reads that is not `$n`: `?`, `?1`, `:name`, `@name`, `$name` | `the placeholder ? (write $1, $2 ..., as in modules/pg ...)` |
| a Postgres cast | `a Postgres cast ::text, which SQLite does not have (write CAST(x AS TEXT) ...)` |
| a second statement after a `;` | `a second statement after the ; (one declaration is one statement ...)` |
| a row lock (`FOR UPDATE`, `FOR SHARE`, `FOR NO KEY UPDATE`, `FOR KEY SHARE`) | `the SQL takes a row lock (FOR UPDATE), which SQLite does not have: a transaction of sqlite.WithTx holds the database's write lock from its BEGIN, so read the row and write it inside sqlite.WithTx` |
| a `T` that is a pointer, an interface, a func or a channel | `is a pointer: give the type itself` |
| a `T` that is one `bites.Opt` | `is one optional value: ... reads it into a struct with one bites.Opt field, or selects coalesce(...)` |
| a struct with no exported field | `has no exported field` |
| two fields of one column | `User.UserID and User.User are both the column "user_id"` |
| a `db` tag whose name is not a lower-case SQL name, or whose option is not `key`, `default` or `updated` | `option "auto" is not one sqlite knows` |
| a field tagged `updated` with `key` or `default` | `tagged updated with key or default` |

### `sqlite.Query`

```go
type Query[T any] struct { /* unexported */ }
```

Query is a declared statement whose rows are read into `T`, made by [`sqlite.NewQuery`](#sqlitenewquery). Its zero value is not usable.

### `sqlite.Query.All`

```go
func (q *Query[T]) All(ctx context.Context, db DB, args ...any) ([]T, error)
```

All runs the statement and returns every row; no row is an empty slice, never nil and not an error. Before sending, it returns an error for a nil DB and for a number of arguments other than the placeholders. The match of the result's columns to `T`'s fields is built on the first call and kept on the declaration.

### `sqlite.Query.One`

```go
func (q *Query[T]) One(ctx context.Context, db DB, args ...any) (T, error)
```

One runs the statement and returns its one row. No row is an error that `errors.Is(err, sqlite.ErrNotFound)`, a 404 when returned from a handler. More than one row is an error (`found more than one row where One reads one: add the condition that makes the row unique, or read the rows with All`), never the first row. The checks before sending are those of `All`.

### `sqlite.NewStatement`

```go
func NewStatement(sql string, opts ...DeclOption) *Statement
```

NewStatement declares a statement that answers no rows (`DELETE`, `UPDATE` or `INSERT` without `RETURNING`), at package level as `NewQuery` is. A statement that answers rows is a `NewQuery`, and the pool's `Check` says so. It panics, naming the line, for what `NewQuery` panics for in the SQL.

### `sqlite.Statement`

```go
type Statement struct { /* unexported */ }
```

Statement is a declared statement that answers no rows, made by [`sqlite.NewStatement`](#sqlitenewstatement). Its zero value is not usable.

### `sqlite.Statement.Exec`

```go
func (s *Statement) Exec(ctx context.Context, db DB, args ...any) (int64, error)
```

Exec runs the statement and returns the number of rows it changed. No row changed is 0 and no error; a handler for which that matters uses [`ExecOne`](#sqlitestatementexecone). The checks before sending are those of `Query.All`.

### `sqlite.Statement.ExecOne`

```go
func (s *Statement) ExecOne(ctx context.Context, db DB, args ...any) error
```

ExecOne runs a statement that must change exactly one row, a `DELETE` or an `UPDATE` by its key. No row changed is `ErrNotFound` wrapped with the declaration (a 404 from a handler). More than one row changed is an error naming the declaration and the count (`changed 2 rows, and ExecOne is for a statement that changes one: narrow its WHERE to a key ...`), and the rows stay changed: inside [`sqlite.WithTx`](#sqlitewithtx) the error rolls the change back, outside one it cannot.

### `sqlite.NewTable`

```go
func NewTable[T any](name string, opts ...DeclOption) *Table[T]
```

NewTable declares the table `name` (a lower-case name), which rows of `T` are written to, at package level so the pool's `Check` prepares its insert, update and delete and reads its columns. Every exported field of `T` is a column, named as in a query.

A table writes what it reads, so `Check` also refuses a field whose value the `STRICT` column does not take:

| Field | Column refused | Make |
|---|---|---|
| `[]byte` | `TEXT` | the field a `string` or a `json.RawMessage`, or the column `BLOB` |
| `float64`, `float32` | `INTEGER` | the field an integer, or the column `REAL` |
| `json.RawMessage` | `BLOB` | the column `TEXT`, or the field `[]byte` |

A query only reads, so it may read a `TEXT` column into `[]byte`, an `INTEGER` one into a float and a `BLOB` into a `json.RawMessage`.

- **The key** is the fields tagged `` `db:",key"` ``, or else the field whose column is `id`. `Update` finds the row by it. A non-`id` identity or default primary key may be tagged `` `db:",key,default"` `` so `Insert` leaves it out while zero (letting the column's default apply) while `Update` still uses it to find the row.
- **A field tagged `` `db:",default"` `` is left out of `Insert` and `Update` while it holds its zero value**, so the column's default applies on an insert (an `INTEGER PRIMARY KEY`'s is the next rowid, a time's `strftime('%Y-%m-%dT%H:%M:%fZ', 'now')`) and the stored value stays on an update. `Check` refuses the tag on a column that has no default.
- **A field tagged `` `db:",updated"` `` is never written from the field.** `Insert` leaves it to the column's default. `Update` sets it to SQLite's clock, `strftime('%Y-%m-%dT%H:%M:%fZ', 'now')`, in its `SET`, so the row it returns holds the new time: SQLite's `RETURNING` does not see what a trigger changed, which is why `Update` sets it where `pg` leaves it to the trigger. A declared `Statement` that updates the row is covered by an `AFTER UPDATE` trigger.
- **`Check` refuses an `updated` tag** on a column with no default, and on a table with no `UPDATE` trigger on every column (not `UPDATE OF`) whose body names the column, giving the trigger to add:

```sql
CREATE TRIGGER users_updated_at AFTER UPDATE ON users FOR EACH ROW WHEN NEW.updated_at IS OLD.updated_at
BEGIN UPDATE users SET updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now') WHERE id = NEW.id; END;
```

The `WHEN` keeps the trigger from setting the column again after `Update` set it, so the row `Update` returns is the row stored. The body is not run, so a trigger that names the column and does not set it passes.

It panics, naming the line, for a name that is not a lower-case SQL name (`the table name "Users" is not a lower-case SQL name`), a `T` that cannot be a row (as `NewQuery`), a scalar `T`, and a `T` with no key (`has no key, so Update cannot find its row: name the key field ID, or tag the key fields db:",key"`).

### `sqlite.Table`

```go
type Table[T any] struct { /* unexported */ }
```

Table is a declared table, made by [`sqlite.NewTable`](#sqlitenewtable). Its zero value is not usable.

### `sqlite.Table.Insert`

```go
func (t *Table[T]) Insert(ctx context.Context, db DB, v T) (T, error)
```

Insert writes `v` as a new row, `INSERT INTO "users" ("email", ...) VALUES ($1, ...) RETURNING ...`, and returns the row as the database stored it, so a key and a default come back. A `default` field that is zero is left out; an absent `bites.Opt` is NULL. **A `time.Time` is stored truncated to the millisecond and in UTC**, so the row returned can differ from `v` by less than a millisecond and in its location. A duplicate is a `ConstraintError` of `KindUnique` (409), a missing referred row one of `KindForeignKey` (422).

### `sqlite.Table.Update`

```go
func (t *Table[T]) Update(ctx context.Context, db DB, v T) (T, error)
```

Update writes every field of `v` but the key to the row `v`'s key finds, `UPDATE "users" SET "email" = $1, ... WHERE "id" = $n RETURNING ...`, sets each `updated` field to SQLite's clock, and returns the row as stored. A `default` field that is zero is left out. No row of that key is an error that `errors.Is(err, sqlite.ErrNotFound)`. A key that finds more than one row is an error too (`the key of users found more than one row, and Update changes one`): outside a transaction those rows stay changed, and inside `sqlite.WithTx` the error rolls them back. A `T` whose fields are all key, `updated`, or `default` and zero has nothing to write and is an error. **Update writes every column but the key: the last write wins on all of them.** A change that depends on what the row holds reads it and writes it in one [`sqlite.WithTx`](#sqlitewithtx), whose `BEGIN IMMEDIATE` keeps every other writer out until it ends:

```go
err := sqlite.WithTx(ctx, db, sqlite.TxOptions{}, func(tx sqlite.Tx) error {
	acct, err := findAccount.One(ctx, tx, id)
	if err != nil {
		return err
	}
	acct.Balance -= amount
	_, err = accounts.Update(ctx, tx, acct)
	return err
})
```

A partial update (only the fields a request sent) is a declared statement.

### `sqlite.Table.Delete`

```go
func (t *Table[T]) Delete(ctx context.Context, db DB, key ...any) error
```

Delete removes the row whose key is `key`, `DELETE FROM "users" WHERE "id" = $1`. A key of several fields (each tagged `db:",key"`) is one value for each, in the order the fields are declared, and a wrong number is an error naming the key columns. No row of that key is an error that `errors.Is(err, sqlite.ErrNotFound)`. A row that other rows still refer to is a `ConstraintError` of `KindReferenced` (409). A delete by anything but the key, and an upsert (`INSERT ... ON CONFLICT (email) DO UPDATE SET ...`), are declared statements.

### `sqlite.Tx`

```go
type Tx interface {
	DB
	Commit() error
	Rollback() error
}
```

Tx is a transaction in progress: what [`WithTx`](#sqlitewithtx) gives its function, and what `Pool.BeginTx` returns, since a `*sql.Tx` is one, as is one wrapped by [`Observe`](#sqliteobserve). In an app with a [second database](#sqlitenewdatabase), the Tx of `WithTx` is not a `*sql.Tx`: it also holds its pool's database, so do not type-assert it to one. It is a [`DB`](#sqlitedb), so every declaration runs on it. [`jobs.Job.Complete` and `Job.Fence`](./sqlitejobs.md) take it. A `*sqlite.Pool` and a `*sql.Conn` have no `Commit`, so they are not one and do not compile there. Its zero value is nil, which every function that takes a Tx refuses.

Inside `WithTx` do not call `Commit` or `Rollback`: `WithTx` does, and returns an error for a function that did. Call them only on a Tx you began with `Pool.BeginTx`.

### `sqlite.WithTx`

```go
func WithTx(ctx context.Context, db DB, opts TxOptions, fn func(tx Tx) error) error
```

WithTx runs fn in a transaction, committed when fn returns nil. When fn returns an error, WithTx rolls back and returns that error as it is; when fn panics, WithTx rolls back and the panic goes on; when fn ends its goroutine with `runtime.Goexit` (a `t.FailNow` in a test), WithTx rolls back. A `ctx` that ends rolls the transaction back too, and the error then `errors.Is` `ctx.Err()`. A commit that fails returns its error, translated as a statement's (a deferred foreign key is a `ConstraintError`). A fn that called `Commit` or `Rollback` is an error saying to remove the call.

- **A read-write transaction begins `IMMEDIATE`**: it takes the database's one write lock at `BEGIN`, waiting up to `Options.BusyTimeout` (**5 seconds** by default) for another writer. What fn reads is then not changed by another connection before fn writes, which is what a row lock is for in `pg`, and the transaction never fails halfway for a lock: two deferred transactions that read and then write make the second fail with `SQLITE_BUSY`, measured in the probe.
- **A lock not had in time** is [`ErrContention`](#sqliteerrcontention), a 503 with `Retry-After: 1`, before fn runs. WithTx never runs fn again.
- **When db is already a `sqlite.Tx`** (the tx of an outer `WithTx`, the transaction of `sqlitetest.Begin`), WithTx makes a savepoint and gives fn the same transaction, so a failure rolls back fn's work alone. Options other than `TxOptions{}` there are an error.
- **A transaction SQLite has rolled back takes no more statements.** SQLite ends the whole transaction, not one statement, for a write cut short by its context, a full disk, an I/O error, no memory, `ON CONFLICT ROLLBACK` and `RAISE(ROLLBACK)`. Every later statement of it, a savepoint's too, and the commit are an error (`the transaction was rolled back by SQLite when a statement in it failed (context deadline exceeded), so nothing of it is kept`), so return it and run the whole transaction again. A read cut short does not end the transaction.
- **A declaration of another database is refused** in the transaction as on the pool. This holds for the Tx of `WithTx`, not for a `*sql.Tx` of `Pool.BeginTx` or `sqlitetest.Begin`, which carries no pool.

`db` is a `*sqlite.Pool`, a `sqlite.Tx`, or one of them wrapped by [`Observe`](#sqliteobserve); another DB is an error saying which to give. A nil DB or fn is an error.

### `sqlite.TxOptions`

```go
type TxOptions struct {
	ReadOnly bool
}
```

TxOptions says what the transaction is. `ReadOnly` begins a deferred transaction under `PRAGMA query_only`: it never waits for a writer, reads one snapshot of the database, and a write in it is refused (`attempt to write a readonly database ...; a transaction begun with sqlite.TxOptions{ReadOnly: true} refuses every write`). It runs on a reading connection, which has the pragma on for good. modernc begins a `ReadOnly` transaction deferred but lets it write, which the module's tests measure, so the pragma is the pool's. The zero TxOptions is a read-write transaction, begun `IMMEDIATE`. There is no isolation level: every SQLite transaction is serializable.

### `sqlite.ErrNotFound`

```go
var ErrNotFound error
```

ErrNotFound is what `One`, `Table.Update` and `Table.Delete` answer when no row was found, wrapped with the declaration: `errors.Is(err, sqlite.ErrNotFound)`. Returned from a handler it is a 404 problem+json with the detail `not found`; the SQL is in the log, never the answer. A handler that wants its own words wraps it in `bites.NotFound("no such user")`, whose status, nearer, wins.

### `sqlite.ErrContention`

```go
var ErrContention error
```

ErrContention is what a statement, a `BEGIN` or a commit answers when another connection held the lock it needed for longer than `Options.BusyTimeout`: `SQLITE_BUSY` (5) or `SQLITE_LOCKED` (6), with any of their extended codes (517, 261 ...). It is also what a write answers when this pool's own writer was not free within the busy timeout, with no SQLite code under it. With every read-write transaction begun `IMMEDIATE` it is a write that waited at `BEGIN` or for its turn, so nothing of it was done, and running it again may succeed. Returned from a handler it is a 503 with `Retry-After: 1`; `errors.Is(err, sqlite.ErrContention)` finds it.

### `sqlite.ConstraintError`

```go
type ConstraintError struct {
	Kind       ConstraintKind
	Table      string
	Constraint string
	Columns    []string
}
```

ConstraintError is a statement that broke a constraint, found with `errors.As`. SQLite's messages say less than Postgres's, so what is filled depends on the kind:

| Kind | SQLite's code and message | `Table` | `Constraint` | `Columns` |
|---|---|---|---|---|
| `KindUnique` | 2067 or 1555, `UNIQUE constraint failed: users.email` | `users` | empty | `email` |
| `KindForeignKey`, `KindReferenced` | 787, `FOREIGN KEY constraint failed` | empty | empty | empty |
| `KindNotNull` | 1299, `NOT NULL constraint failed: users.email` | `users` | the column, `email` | `email` |
| `KindCheck` | 275, `CHECK constraint failed: total_not_negative` | empty | the name, or the expression when unnamed | empty |

A foreign key violation names nothing, so its kind is told by the statement's verb: on a `DELETE` (a `Table.Delete` or a declared `DELETE`) it is `KindReferenced`, otherwise `KindForeignKey`, a commit's deferred foreign key included. Its `Error` text names the declaration, the kind and what SQLite said; `Unwrap` gives modernc's `*sqlite.Error` and, for a kind the client caused, the `*bites.StatusError` the answer is made from. A handler that wants a field's location matches the columns it knows:

```go
var ce *sqlite.ConstraintError
if errors.As(err, &ce) && ce.Kind == sqlite.KindUnique && slices.Equal(ce.Columns, []string{"email"}) {
	return User{}, bites.InvalidAt("body.email", "is already registered")
}
```

### `sqlite.ConstraintKind`

```go
type ConstraintKind string

const (
	KindUnique     ConstraintKind = "unique"      // 2067, 1555, 2579: 409
	KindForeignKey ConstraintKind = "foreign_key" // 787 on a statement that is not a DELETE: 422
	KindReferenced ConstraintKind = "referenced"  // 787 on a DELETE: 409
	KindNotNull    ConstraintKind = "not_null"    // 1299: 500
	KindCheck      ConstraintKind = "check"       // 275: 500
)
```

ConstraintKind is the kind of a constraint a statement broke, with the status a handler that returns the error answers. A NOT NULL or CHECK violation is a 500, logged with the constraint, since the code sent what its own schema refuses. `pg`'s `KindExclusion` has no counterpart: SQLite has no exclusion constraint.

### `sqlite.Violation`

```go
type Violation struct {
	Constraint string
	Columns    []string
}
```

Violation is the members a 409 or 422 for a broken constraint carries, `{"constraint": "", "columns": ["email"]}`, attached with `bites.WithMembers`. A route that writes states it with `bites.ErrorStatus[sqlite.Violation](409)` and `bites.ErrorStatus[sqlite.Violation](422)`, so the API document describes the members ([ADR 0088](../adr/0088-an-error-that-carries-data-states-its-type-with-error-status-and-sends-it-with-members.md)). The values of the columns are never sent.

### `sqlite.Order`

```go
type Order struct { /* unexported */ }
```

Order is the order of a Feed or a Page: columns of `T`, all ascending or all descending, made by [`sqlite.Asc`](#sqliteasc) or [`sqlite.Desc`](#sqlitedesc). The zero Order has no column and is refused by `NewFeed` and `NewPage`, as is a column `T` has no field for and one whose field may be NULL. [`Pool.Check`](#sqlitepoolcheck) refuses an order column that the table allows to be NULL.

### `sqlite.Asc`

```go
func Asc(columns ...string) Order
```

Asc orders by the columns, ascending, the first deciding. The last column must be unique among the rows (an id), or rows that tie on every column can be skipped or repeated between pages; that is not checked.

### `sqlite.Desc`

```go
func Desc(columns ...string) Order
```

Desc orders by the columns, descending: `sqlite.Desc("created_at", "id")` is newest first, the id deciding a tie. The last column must be unique among the rows, as for `Asc`.

### `sqlite.NewFeed`

```go
func NewFeed[T any](sql string, order Order, opts ...DeclOption) *Feed[T]
```

NewFeed declares a query read a page at a time after a cursor, at package level so the pool's `Check` prepares it. The SQL is the query without `ORDER BY` or `LIMIT`; `sqlite` wraps it as `SELECT * FROM (sql) AS q WHERE (q."created_at", q."id") < ($2, $3) ORDER BY q."created_at" DESC, q."id" DESC LIMIT $4` (`>` for `Asc`), which SQLite flattens, so an index on `(user_id, created_at, id)` serves each page without a sort (the module's test reads the plan). It panics as `NewQuery` does, and for an order with no column, an order column `T` has no field for, and one whose field may be NULL.

Two mistakes of the SQL are refused as well:

- **An `ORDER BY` or a `LIMIT` of its own panics**, outside parentheses: the wrapping would drop the order in silence and the limit would cut the list short. Put such a part in a subquery. `pg.NewFeed` refuses it too.
- **A NULL in the order is never paged past.** [`Pool.Check`](#sqlitepoolcheck) refuses an order column of a table that allows NULL, unless the SQL holds `column IS NOT NULL` for that table's column.

### `sqlite.Feed`

```go
type Feed[T any] struct { /* unexported */ }
```

Feed is a declared query read in keyset pages, made by [`sqlite.NewFeed`](#sqlitenewfeed). Its zero value is not usable.

### `sqlite.Feed.Fetch`

```go
func (f *Feed[T]) Fetch(ctx context.Context, db DB, q FeedQuery, args ...any) (FeedPage[T], error)
```

Fetch reads the page `q` asks for: the rows after `q.After` (absent: the first page), at most `q.Limit` of them; `args` fill the declaration's own placeholders. It reads one row more than the limit to know whether a next page exists. A cursor that is not one this Feed gave is a 400 naming `query.after`. A `Limit` outside 1 to 100 is an error that says to give the [`FeedQuery`](#sqlitefeedquery) the request decoded.

A time column of the order must hold the stored form, `2026-12-06T03:11:12.123Z`. The cursor writes the time that way, so a row stored as `2026-12-06 03:11:12` (by a trigger or by hand) cannot be started after. When such a row ends a page that has a next, Fetch returns an error naming the column and the text, where it would otherwise answer the same page again. A last page is answered.

### `sqlite.FeedPage`

```go
type FeedPage[T any] struct {
	Items []T
	Next  bites.Opt[Cursor]
}
```

FeedPage is a page of a Feed, written as `{"items": [...], "next": "..."}`: the rows in the Feed's order (empty, never nil, when none), and the cursor of the next page, absent on the last.

### `sqlite.Cursor`

```go
type Cursor string
```

Cursor is where the next page of a Feed starts, opaque text a client sends back in a query parameter ([`FeedQuery.After`](#sqlitefeedquery)). It holds the last row's order values as base64url of JSON, readable by anyone who decodes it and not signed: a changed cursor can only start the list somewhere else the declared query allows. A cursor is 1 to 1024 characters of the base64url alphabet, which the tags of `FeedQuery.After` state. A cursor holding a `null`, or a value of another type than its column's field, is a 400 naming `query.after`. A NULL in the last row of a page is an error, not a cursor.

### `sqlite.FeedQuery`

```go
type FeedQuery struct {
	After bites.Opt[Cursor] `query:"after" validate:"min=1,max=1024" pattern:"^[A-Za-z0-9_-]+$"`
	Limit int               `query:"limit" default:"50" validate:"min=1,max=100"`
}
```

FeedQuery is the paging of a list read after a cursor, as the query parameters a client sends. Embed it in the Input of the route (or use it as the Input) and give it to [`Feed.Fetch`](#sqlitefeedfetch) whole. A `limit` outside 1 to 100 and text that is not a cursor are a 400 naming `query.limit` or `query.after`; `Limit` is **50** by default. Its zero value is not a request: `Fetch` refuses it.

### `sqlite.PageQuery`

```go
type PageQuery struct {
	Offset int `query:"offset" default:"0" validate:"min=0,max=10000"`
	Limit  int `query:"limit" default:"50" validate:"min=1,max=100"`
}
```

PageQuery is the paging of a list read by offset, embedded in an Input or used as one and given to [`Page.Fetch`](#sqlitepagefetch) whole. `Offset` is 0 to **10000**: a deeper offset makes SQLite read and drop every row before it, and a list read to its end is a Feed. `Limit` is as for `FeedQuery`. Its zero value is not a request: `Fetch` refuses it.

### `sqlite.NewPage`

```go
func NewPage[T any](sql string, order Order, opts ...DeclOption) *Page[T]
```

NewPage declares a query read in pages by offset with its total, at package level. The SQL is the query without `ORDER BY`, `LIMIT` or `OFFSET`; `sqlite` wraps it as `SELECT q.*, count(*) OVER () AS bites_total FROM (sql) AS q ORDER BY ... LIMIT $n OFFSET $m`, so the total and the page come from one statement. It panics as `NewFeed` does, for SQL with an `ORDER BY` or a `LIMIT` of its own too.

### `sqlite.Page`

```go
type Page[T any] struct { /* unexported */ }
```

Page is a declared query read in offset pages, made by [`sqlite.NewPage`](#sqlitenewpage). Its zero value is not usable.

### `sqlite.Page.Fetch`

```go
func (p *Page[T]) Fetch(ctx context.Context, db DB, q PageQuery, args ...any) (OffsetPage[T], error)
```

Fetch reads at most `q.Limit` rows after `q.Offset` rows, and the total; `args` fill the declaration's own placeholders. An offset past the last row is an empty page with the total, read by a second statement. A `Limit` or an `Offset` outside its range is an error that says to give the [`PageQuery`](#sqlitepagequery) the request decoded.

### `sqlite.OffsetPage`

```go
type OffsetPage[T any] struct {
	Items  []T
	Total  int64
	Offset int
}
```

OffsetPage is a page of a Page, written as `{"items": [...], "total": 47, "offset": 20}`.

### `sqlite.SortBy`

```go
type SortBy struct {
	Unique  string
	Columns []string
}
```

SortBy says what a client may sort a list by: `Unique` is a column unique among the rows (an id) that ends every order, `Columns` the columns of `T` a client may order by, each as its name (ascending) and its name with a minus sign (descending). It is what a [`SortSpec`](#sqlitesortspec) returns, as in [`pg.SortBy`](./pg.md#pgsortby).

### `sqlite.SortSpec`

```go
type SortSpec interface {
	SortBy() SortBy
}
```

SortSpec is a `struct{}` type with the one method `SortBy`, called on its zero value: the spec of [`NewSortedFeed`](#sqlitenewsortedfeed) and [`NewSortedPage`](#sqlitenewsortedpage), and the one source of the SQL and of the values the API document lists.

### `sqlite.Sort`

```go
type Sort[P SortSpec] string

func (Sort[P]) Values() []Sort[P]
```

Sort is the sort a client chose for a list of the spec `P`, `name` for ascending and `-name` for descending: the type of a `query:"sort"` field. It is an enum whose `Values` are the spec's, so a value the spec does not list is a 400 located at `query.sort`. Its zero value is the empty sort, which `Fetch` refuses: give the field a `default` tag.

### `sqlite.NewSortedFeed`

```go
func NewSortedFeed[T any, P SortSpec](sql string, opts ...DeclOption) *SortedFeed[T, P]
```

NewSortedFeed declares a [Feed](#sqlitefeed) whose order the client chooses among the columns the spec `P` lists, a Feed of its own for each value, each prepared by `Check` and held to an index by `CheckIndexes`. A cursor belongs to the sort that made it. It panics as [`pg.NewSortedFeed`](./pg.md#pgnewsortedfeed) does: for no column, an empty `Unique`, a column `T` has no field for, a column listed twice, a column with a minus sign, a column whose field may be NULL and a scalar `T`.

### `sqlite.SortedFeed`

```go
type SortedFeed[T any, P SortSpec] struct { /* unexported */ }
```

SortedFeed is a Feed with a sort chosen by the client, made by [`sqlite.NewSortedFeed`](#sqlitenewsortedfeed). Its zero value is not usable.

### `sqlite.SortedFeed.Fetch`

```go
func (f *SortedFeed[T, P]) Fetch(ctx context.Context, db DB, sort Sort[P], q FeedQuery, args ...any) (FeedPage[T], error)
```

Fetch is [`Feed.Fetch`](#sqlitefeedfetch) in the order `sort` names. An empty sort is an error that says to give the `Sort` field a `default` tag, and a sort the spec does not list a 400; neither reaches the SQL.

### `sqlite.NewSortedPage`

```go
func NewSortedPage[T any, P SortSpec](sql string, opts ...DeclOption) *SortedPage[T, P]
```

NewSortedPage declares a [Page](#sqlitepage) whose order the client chooses among the columns the spec lists, as [`NewSortedFeed`](#sqlitenewsortedfeed) does for a Feed.

### `sqlite.SortedPage`

```go
type SortedPage[T any, P SortSpec] struct { /* unexported */ }
```

SortedPage is a Page with a sort chosen by the client, made by [`sqlite.NewSortedPage`](#sqlitenewsortedpage). Its zero value is not usable.

### `sqlite.SortedPage.Fetch`

```go
func (p *SortedPage[T, P]) Fetch(ctx context.Context, db DB, sort Sort[P], q PageQuery, args ...any) (OffsetPage[T], error)
```

Fetch is [`Page.Fetch`](#sqlitepagefetch) in the order `sort` names; an empty or unlisted sort is refused as for `SortedFeed.Fetch`.

### `sqlite.NewKeyed`

```go
func NewKeyed[K comparable, T any](sql string, key string, opts ...DeclOption) *Keyed[K, T]
```

NewKeyed declares a statement that reads the rows of many keys at once, at package level so the pool's `Check` prepares it: the lines of every order of a page, the author of every post. A list and the rows each item holds are then two statements, never one for the list and one more for each item (the N+1, which [`sqlitetest.Statements`](#sqliteteststatements) shows in a test):

```go
var linesOf = sqlite.NewKeyed[int64, Line](`SELECT id, order_id, sku, qty FROM lines
	WHERE order_id IN (SELECT value FROM json_each($1)) ORDER BY id`, "order_id")
var authorsOf = sqlite.NewKeyed[int64, User](`SELECT id, name FROM users WHERE id IN (SELECT value FROM json_each($1))`, "id")
```

`$1` is the keys, bound as one JSON array, since SQLite has no array: the SQL reads every key's rows from `json_each($1)` (a join with `json_each($1)` works too). A key is written to the array as it is stored: a number for an integer, a string for a string, and the text a `time.Time`, a `uuid.UUID` or a `bites.ULID` is bound as. `$2` and on are the arguments `Load` is given after the keys. `key` is the column of `T` that says which key a row belongs to. It panics, naming the line, as `NewQuery` does, and for SQL that does not read `json_each($1)` (`the SQL does not read json_each($1): Load binds the keys as one JSON array, so read the rows of every key with WHERE order_id IN (SELECT value FROM json_each($1))`), a `T` that is one value, a key column `T` has no field for, and a key field that may be NULL or is not of type `K`.

### `sqlite.Keyed`

```go
type Keyed[K comparable, T any] struct { /* unexported */ }
```

Keyed is a declared statement that reads the rows of many keys at once, made by [`sqlite.NewKeyed`](#sqlitenewkeyed). Its zero value is not usable.

### `sqlite.Keyed.Load`

```go
func (q *Keyed[K, T]) Load(ctx context.Context, db DB, keys []K, args ...any) (map[K][]T, error)
```

Load runs the statement once for all of `keys` and returns the rows of each key in the order the SQL gives them. Every key asked is in the map, with an empty slice (never nil) when it has no row. No key sends nothing and returns an empty map; a key given twice is sent once. A `time.Time` key is matched as a time is stored, in UTC to the millisecond, and the map is keyed by the values given, so two keys that are one stored instant each get its rows. `args` fill `$2`, `$3` ..., and a wrong number is an error before anything is sent. More keys than [`MaxKeys`](#sqlitemaxkeys) is an error before anything is sent. A row whose key was not asked is an error naming the declaration, never a row put under a key it does not belong to. It costs **61 allocations** for one key and **11.1** for each further key with its row (ADR 0122).

### `sqlite.MaxKeys`

```go
const MaxKeys = 10000
```

MaxKeys is the most keys one [`Keyed.Load`](#sqlitekeyedload) takes. The keys of a load are the rows of a page, which `FeedQuery` and `PageQuery` bound at 100, so a load past it is a list read whole, which `Load` refuses.

### `sqlite.Open`

```go
func Open(path string, o Options) *Pool
```

Open makes the [`Pool`](#sqlitepool) for the SQLite file at `path` (`"data/app.db"`; made when it does not exist, in a folder that must) with the limits of `o`. It opens no connection and returns no error, so a file that cannot be opened is not a crash of `main`: the app's start reports it, from the pool's [`Check`](#sqlitepoolcheck) (`sqlite: cannot open the database data/app.db: unable to open database file`), and every statement run on such a pool answers the same error. `path` is a path, not a DSN: one that holds `?` or begins with `file:` is refused the same way, by `Check` (`holds a query or is a URI, and the pool sets the connection's options itself: give the path of the file alone`). A `#` or `%` in the path is read as written.

Every connection is opened with what SQLite leaves off, each measured in [`docs/research/sqlite-modernc`](../research/sqlite-modernc/README.md):

| Setting | Value | SQLite's default |
|---|---|---|
| `foreign_keys` | on; off while [`Migrate`](#sqlitepoolmigrate) runs a version, which it then checks | off: a foreign key is ignored |
| `journal_mode` | `WAL`: readers go on beside the one writer | `delete`: readers wait for a writer |
| `busy_timeout` | `Options.BusyTimeout`, **5 s** | 0: a second writer fails at once |
| `query_only` | on, for the reading connections only | off |
| `synchronous` | `NORMAL`; `FULL` with `Options.Durable`. In WAL mode NORMAL can lose acknowledged commits on power loss or an operating-system crash (the file stays consistent; a process crash loses nothing) | `FULL` |
| read-write transactions | begun `IMMEDIATE` | deferred |
| double-quoted string literals | off: a misspelled `"column"` is an error | on: it is read as the string `'column'` |

It panics, naming the line, for:

| Mistake | Panic contains |
|---|---|
| an in-memory database (`":memory:"`, `"file::memory:"`, `mode=memory`) or an empty path, each of which gives every connection of the pool a database of its own | `is an in-memory database, and each connection of the pool would open a database of its own: give the path of a file ...; a test uses sqlitetest.Open(t)` |
| a negative `MaxConns` | `Options.MaxConns is -1, which is not a number of connections` |
| a nil Observer in `Observers` | `Options.Observers[1] is nil` |

A Pool that is not given to `app.Manage` is closed with `Close`.

### `sqlite.NewDatabase`

```go
func NewDatabase(name string) *Database
```

NewDatabase declares a database an app reaches besides its default, at package level (`var Analytics = sqlite.NewDatabase("analytics")`). The name is for messages and does not reach the server: the path given to [`sqlite.Open`](#sqliteopen) says where the database is. It panics, naming the line, for an empty name, a name with a space, quote or control character (`the name is empty or holds a space, quote or control character`) and a name another call took (`the name is taken, first at analytics.go:9`). See [A second database](../guide/database.md#a-second-database).

### `sqlite.Database`

```go
type Database struct { /* unexported */ }
```

Database is the handle of a database, compared by identity: give the one value to every [`sqlite.On`](#sqliteon) and to [`Options.Database`](#sqliteoptions). A declaration with no `sqlite.On` and a pool opened with a nil `Options.Database` are the default database, the app's one. Each pool's `Check` prepares only the declarations of its database; a declaration whose database has no pool is refused, and so are two pools of one database. The zero Database is not usable.

### `sqlite.Database.Name`

```go
func (d *Database) Name() string
```

Name is the name `NewDatabase` was given, and `"default"` for a nil Database.

### `sqlite.On`

```go
func On(db *Database) DeclOption
```

On binds a declaration to a database other than the default. It is the one option of `NewQuery`, `NewStatement`, `NewTable`, `NewFeed`, `NewPage`, `NewKeyed`, `NewSortedFeed` and `NewSortedPage` (`sqlite.NewQuery[Visit](sql, sqlite.On(Analytics))`). It panics, naming the line, for a nil Database (leave the option out for the default) and a constructor panics for two `On`. A declaration run on a pool of another database is an error naming the declaration and both databases (`users.go:12 sqlite.NewQuery[app.Visit] (SELECT ...) is declared for the database "analytics" and was run on a pool of the default database`); a call in a transaction is not held to its pool, since a `*sql.Tx` does not say which pool began it. The check is a type switch and a pointer compare: it allocates nothing.

### `sqlite.DeclOption`

```go
type DeclOption struct { /* unexported */ }
```

DeclOption is what a declaration constructor takes after its arguments. Make one with [`sqlite.On`](#sqliteon); the zero DeclOption is a panic.

### `sqlite.Pool`

```go
type Pool struct { /* unexported */ }
```

Pool is the database of an application: a [`DB`](#sqlitedb) and a Component. Give it to `app.Manage` before everything that uses it: it is the app's `Migrator` ([`Migrate`](#sqlitepoolmigrate) applies the migration sets the app brings, before any `Check`), checks the file and every declaration in its `Check`, feeds `/readyz` with `Ready`, and is closed after the drain. It has `ExecContext`, `QueryContext` and `QueryRowContext` as `DB` states, `BeginTx`, and the Component methods below.

**The pool writes on one connection and reads on others** (`Options.MaxConns`). A statement that only reads, and a read-only transaction, run on a reader, which has `PRAGMA query_only` on. A statement only reads when it is a `SELECT`, a `VALUES`, an `EXPLAIN`, or a `WITH` with no `INSERT`, `UPDATE`, `DELETE` or `REPLACE`. Every other statement and every read-write transaction take turns on the writer, each waiting up to `Options.BusyTimeout`. So:

- Writers waiting for their turn never make reads wait.
- A write on the pool from inside `sqlite.WithTx` waits for its own transaction and is [`ErrContention`](#sqliteerrcontention). Run it on the `tx`.
- The rows of a write (`... RETURNING`) hold the writer until they are closed. A `*Pool` is safe for use from many goroutines; its zero value is not usable. Make one with [`sqlite.Open`](#sqliteopen), or in a test with [`sqlitetest.Open`](#sqlitetestopen).

SQLite is a file on one machine: one instance of the application serves it, and a second instance on a network file system corrupts it. An application that grows to several instances moves to [`pg`](./pg.md).

### `sqlite.Pool.ComponentName`

```go
func (p *Pool) ComponentName() string
```

ComponentName is `"sqlite"`, or `"sqlite "` and the name of its [Database](#sqlitedatabase) for a second pool; it makes the Pool a [`Component`](./app.md#component).

### `sqlite.Pool.BeginTx`

```go
func (p *Pool) BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error)
```

BeginTx begins a transaction on a connection of the pool: `IMMEDIATE` on the writer, waiting up to `Options.BusyTimeout` for its turn, or with `opts.ReadOnly` a deferred one on a reader, under `PRAGMA query_only` (see [`TxOptions`](#sqlitetxoptions)). `opts.Isolation` is ignored, since SQLite's transactions are serializable. [`sqlite.WithTx`](#sqlitewithtx) calls it, and is what an application calls.

### `sqlite.Pool.Check`

```go
func (p *Pool) Check(ctx context.Context) error
```

Check is the start-up check the app runs once the migrations are applied. It returns the error of a file it cannot open (naming the folder when that does not exist, since SQLite makes the file and not its folder), or one error that lists each declaration that does not fit, every line beginning with where it was declared, and each table that is not `STRICT`:

```text
sqlite: 2 of 31 declarations do not fit the database, and 1 table is not STRICT:
	users.go:12 sqlite.NewQuery[app.User]: no such column: emial
	users.go:20 sqlite.NewQuery[app.Stats]: the column "total" is TEXT and cannot be read into Stats.Total (int64): change the field's type, or cast the column in the SQL
	the table "notes" is not STRICT, so SQLite stores a value of any type in any of its columns ('abc' in an INTEGER column) ...: make it STRICT in a new migration that rebuilds it (CREATE TABLE "notes_new" (...) STRICT; ...)
```

It prepares every declaration (query, statement, table, feed, page, keyed) linked into the program with SQLite's own prepare, which runs nothing, and reads the result's columns with their table and declared type. Reported:

- what SQLite refuses (an unknown table or column, a syntax error), in its words;
- a column `T` has no field for, a field no column fills, and a field of a type no column reads into (a map, a struct);
- a column of a table whose declared type stores another class than its field reads: an `INTEGER` column into a `string`, a `TEXT` one into an `int`, a `time.Time` or a `uuid.UUID` from anything but `TEXT`. An expression's type is known only when a row is read;
- a `NewStatement` that answers rows and a `NewQuery` that answers none;
- for a table, a field written in a form its `STRICT` column refuses (see [`NewTable`](#sqlitenewtable));
- a Feed's order column that its table allows to be NULL (a primary key column never is);
- a nullable column read into a field that takes no NULL (not a `bites.Opt`, a pointer, a `[]byte`, a `json.RawMessage` or a `sql.Scanner` that takes nil), when nothing in the SQL may keep the NULLs out. A `WHERE`, a `HAVING` or an inner join's `ON` or `USING` that names the column may, unless it is true of a NULL (`IS NULL`); so does a statement that writes the column, and a condition on another column that a `CHECK` names together with it. An expression, a generated column, a view, a virtual table and SQLite's own tables are left alone;
- a column read into a `time.Time` whose default gives another form than `2026-12-06T03:11:12.123Z`: `CURRENT_TIMESTAMP`, `CURRENT_DATE`, `CURRENT_TIME`, `datetime(...)`, `date(...)`, a `strftime` of another format or a literal. `Check` runs the default with a `SELECT` and reads what it gives. Such a time sorts elsewhere than its value, so a Feed repeats rows and `created_at >= $1` answers wrongly. The default to write is `DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))`;
- for a table, from `PRAGMA table_xinfo`: a `NOT NULL` column with no default that `T` has no field for, a `default` tag on a column with no default (an `INTEGER PRIMARY KEY` has one, the next rowid), and an `updated` tag on a column with no default or a table with no trigger that sets it (see [`NewTable`](#sqlitenewtable));
- every ordinary table of the database that is not `STRICT`, SQLite's own, virtual and shadow tables left out. Without `STRICT`, SQLite stores the text `'abc'` in an `INTEGER` column (the probe), a value a field then reads wrong or fails on at run time.

A declaration made after `Check` ran is usable and is checked by the next `Check`. A test runs the same check with [`sqlitetest.Check`](#sqlitetestcheck). `Check` does not hold a Feed to an index; [`CheckIndexes`](#sqlitecheckindexes) does, in `sqlitetest.Check`, so a missing index never stops the start.

### `sqlite.CheckIndexes`

```go
func CheckIndexes(ctx context.Context, db DB) error
```

CheckIndexes holds every declared Feed, and every sort of a `SortedFeed`, to an index that serves its order, and returns one error listing each that has none, with the line that declared it and the index to create, or nil:

```text
sqlite: 1 Feed has no index that serves its order:
	orders.go:14 sqlite.NewFeed[app.Order]: orders the rows of orders by (created_at, id) descending, and SQLite's plan sorts them in a temporary b-tree (USE TEMP B-TREE FOR ORDER BY), so every page reads and sorts every row its WHERE matches: add CREATE INDEX orders_created_at_id ON orders (created_at, id) in a migration, with first any column the WHERE compares with = to a parameter (CREATE INDEX ... ON orders (user_id, created_at, id) for WHERE user_id = $1)
```

It asks SQLite itself: `EXPLAIN QUERY PLAN` of the Feed's first page and of a page after a cursor, each placeholder bound NULL, and a plan that sorts in a temporary b-tree has no index that serves the order. An index on `(user_id, created_at)` serves `Desc("created_at", "id")` for `WHERE user_id = $1` when `id` is the rowid, since an index's rows end with it and SQLite reads an index backwards. A `SortedFeed`'s `name` and `-name` are reported once. A `Page` is not checked, since its total counts every matching row whatever the index. A Feed that does not prepare is left to `Check`. [`sqlitetest.Check`](#sqlitetestcheck) runs it; [`Pool.Check`](#sqlitepoolcheck) does not. `db` is the pool, a transaction of it, or either wrapped by `Observe`; another is an error.

**Databases.** It prepares only the declarations of its own database (`Options.Database`; nil is the default). It refuses, naming the line of each, a declaration whose database has no pool opened (`database "analytics" ... no pool is open for it`), and a second checked pool of one database (`two pools are open for the database "analytics"`); pools of [`sqlitetest`](#sqlitetestopendatabase) are not counted for the second. See [A second database](../guide/database.md#a-second-database).

### `sqlite.Pool.Ready`

```go
func (p *Pool) Ready() bool
```

Ready is true once `Check` has passed and until `Close`: what `/readyz` reads. It reads a flag and does no I/O.

### `sqlite.Pool.Migrate`

```go
func (p *Pool) Migrate(ctx context.Context, sets ...migrate.Set) error
```

Migrate applies the migration sets in order, each version in one `IMMEDIATE` transaction with its row in `bites_migrations` (`set_name`, `version`, `checksum`, `applied_at`; a `STRICT` table), so a second process that starts on the same file waits for the first and finds the version applied. The app calls it once at start with every set its Components brought, before any `Check`; `app.Check` refuses an app with a set and no Migrator, and one with two. A set with every version recorded is found so by a read: it takes no write lock and writes nothing, so it does not wait for a writer.

- **The wait for another process is not bounded by `BusyTimeout`**: a `BEGIN` that gets `SQLITE_BUSY`, and an open of a new file another process is making a WAL database, are tried again every **50 ms** until `ctx` ends.
- **A version that fails** is rolled back alone, and the versions before it stay applied (`sqlite: migrate: set "app" version 2 failed and was rolled back, and the versions before it stay applied: ...`).
- **A version recorded with another checksum** is refused (`version 1 was changed after it was applied ...: add the change as version 3`), as are a `Set` that `migrate.Set.Check` refuses and two sets of one name.
- **A migration's SQL runs inside the transaction**, several statements allowed.
- **A version that holds a statement beginning with `BEGIN`, `COMMIT` or `ROLLBACK` is refused** before it runs ([`migrate.Migration.Check`](./migrate.md#migratemigrationcheck)). A `COMMIT` would keep the half before it. So is a version with a directive of goose or dbmate, whose down part would run too. A version the database already records is not looked at.

A version runs with foreign keys off, so that it can rebuild a table without the `DROP` firing the `ON DELETE` of the rows that refer to it:

- **No `ON DELETE` or `ON UPDATE` action fires while a version runs**, a `DELETE` of a parent row included. Delete or update the children in the version too.
- **`PRAGMA foreign_key_check` reads the whole database before the commit.** A version that leaves a row referring to nothing is rolled back, naming up to **10** rows and counting the rest (`table "posts" rowid 2 refers to no row of "users"`). A row that was dangling before the version counts too, so repair it in that version.
- **Foreign keys are on again afterwards**, after a failed version, a `ctx` that ended and a panic too.
- **A version that holds `PRAGMA foreign_keys` or a `-- bites:no-transaction` line is refused** before it runs, saying to remove it. Both would be ignored. A version the database already records is not looked at.

SQLite cannot change a table's strictness or a column in place, so a version makes a new table, copies the rows, drops the old one and renames:

```sql
-- migrations/0002_users_strict.sql
CREATE TABLE users_new (
	id   INTEGER PRIMARY KEY,
	name TEXT NOT NULL
) STRICT;
INSERT INTO users_new SELECT * FROM users;
DROP TABLE users;
ALTER TABLE users_new RENAME TO users;
-- DROP TABLE removed the indexes and triggers of users: create them again here.
```

The rows of other tables that refer to `users` stay. A view that reads the table makes the `RENAME` fail, so drop the view before and create it after. A value a `STRICT` column does not take fails the copy, and the version is rolled back.

Each applied version is logged on the app's logger (`bites.Logger` of the ctx, `slog.Default` outside a Service's life) at Info.

### `sqlite.Pool.Secondary`

```go
func (p *Pool) Secondary() *Secondary
```

Secondary returns what `app.Manage` is given for the pool of a database other than the default (`app.Manage(db, analytics.Secondary())`): the pool is the app's [`Migrator`](./app.md#migrator) only for the default database, and `app.Check` refuses a second Migrator. The Secondary has `Check` (the pool's), `Ready`, `Close` and `ComponentName` (`"sqlite analytics"`), and no `Migrate`. It is a [`bites.SecondaryDatabase`](./app.md#secondarydatabase): the app applies on it the sets of the stores made on the pool. An app's own `migrate.Set` for the second database is run with `Pool.Migrate` before the app starts. It panics, naming the line, on the pool of the default database, which is given to `app.Manage` itself.

### `sqlite.Secondary`

```go
type Secondary struct { /* unexported */ }
```

Secondary is the Component of a second database's pool, made by [`Pool.Secondary`](#sqlitepoolsecondary).

### `sqlite.Secondary.SecondaryMigrator`

```go
func (s *Secondary) SecondaryMigrator() bites.Migrator
```

SecondaryMigrator returns the pool. It makes the Secondary a [`bites.SecondaryDatabase`](./app.md#secondarydatabase), so `app.Manage` applies on it the sets of the stores made on the pool, at start and before their `Check`.

### `sqlite.Secondary.Check`

```go
func (s *Secondary) Check(ctx context.Context) error
```

Check is [`Pool.Check`](#sqlitepoolcheck) of the pool, which the app runs in `Manage` order after the migrations.

### `sqlite.Secondary.Ready`

```go
func (s *Secondary) Ready() bool
```

Ready is [`Pool.Ready`](#sqlitepoolready) of the pool: a flag, true once its `Check` passed and until it is closed.

### `sqlite.Secondary.Close`

```go
func (s *Secondary) Close() error
```

Close is [`Pool.Close`](#sqlitepoolclose) of the pool, called after the drain.

### `sqlite.Secondary.ComponentName`

```go
func (s *Secondary) ComponentName() string
```

ComponentName is how the log and the errors of the app call the Component: `"sqlite analytics"` for the database named `analytics`.

### `sqlite.Pool.Close`

```go
func (p *Pool) Close() error
```

Close closes the connections once the statements running on them have finished, after which `Ready` is false. The app calls it last, after the drain; calling it again is harmless.

### `sqlite.Pool.ExecContext`

```go
func (p *Pool) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
```

ExecContext runs a statement that answers no rows on the pool's writer, with the pool's binding of arguments. A statement declared with this package is run through its declaration instead, so `Check` sees it and its errors name it.

### `sqlite.Pool.QueryContext`

```go
func (p *Pool) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
```

QueryContext runs a statement and answers its rows: on a reader for a statement that only reads, and on the writer for every other (see [`Pool`](#sqlitepool)).

### `sqlite.Pool.QueryRowContext`

```go
func (p *Pool) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
```

QueryRowContext runs a statement and answers its first row, on the connection `QueryContext` would use.

### `sqlite.Options`

```go
type Options struct {
	MaxConns    int
	BusyTimeout time.Duration
	Durable     bool
	SlowQuery   time.Duration
	Log         *slog.Logger
	Observers   []Observer
	Database    *Database
}
```

Options are the limits of the [`Pool`](#sqlitepool) `Open` makes and what it reports of its statements. The zero Options is the safe default.

| Option | Default | What it is |
|---|---|---|
| `MaxConns` | twice the CPUs, at least **4**; all kept open when idle | the most reading connections, beside the one the pool writes on. SQLite serves readers beside its one writer, each on a connection of its own, and a read waits in part on the file system, so reads gain past the CPUs: on 4 CPUs, 1, 2, 4, 8 and 16 connections read about 23k, 37k, 71k, 94k and 99k rows a second, the last within the spread of 8 (`TestThePoolSizeIsTwiceTheCPUs`). Negative is refused by `Open`. Writers wait for the one writer without holding a reader. A read on the pool from inside a read-only `sqlite.WithTx` needs a second reader, which `MaxConns: 1` never has: run it on the `tx`. |
| `Durable` | `false` (`synchronous=NORMAL`) | `true` sets `synchronous=FULL`: a commit is on the disk before it is acknowledged, at the cost of an fsync on each commit. With `false`, a power loss or an operating-system crash can lose the last acknowledged commits, such as an enqueued `sqlite/jobs` job or a session just written, against its at-least-once promise |
| `BusyTimeout` | **5 s** | how long a write waits for this pool's writer, and then how long a statement or a `BEGIN` waits for a lock another process holds, before it is `ErrContention`; negative is none, so a second writer fails at once |
| `SlowQuery` | **500 ms** | how long a statement may take before the pool logs it at Warn; negative is none |
| `Log` | nil | the logger of the pool's lines (see below) |
| `Observers` | none | told of every statement, in the order given, after the log |
| `Database` | nil, the default database | the [`Database`](#sqlitedatabase) a declaration's `sqlite.On` names; see [A second database](../guide/database.md#a-second-database) |

- **`SlowQuery`'s line** is written on the logger of the request (`bites.Logger` of the statement's context) with `where` (the declaration), `verb`, `duration`, `rows`, `args` (how many), `threshold`, the `code` of an error (SQLite's extended result code) and never its text, and never an argument. A statement not declared with `sqlite` says so in the line.
- **`Log`** nil writes the slow statements on the request's logger and nothing else. A logger given here receives the slow statements and also every statement as a Debug line.
- **`Observers`** are for metrics, spans or a log of the application's own. `Open` panics for a nil one.

Reporting costs **1 allocation** a query (the rows it wraps to count them), the same with the log alone, with `Observers` alone or with both. With `SlowQuery` negative, no `Log` and no `Observers`, nothing is paid.

### `sqlite.Event`

```go
type Event struct {
	Where    string
	Verb     string
	Duration time.Duration
	Rows     int64
	Args     int
	Err      error
}
```

Event is one statement that ran, as an Observer sees it. `Where` is the declaration (`users.go:12 sqlite.NewQuery[app.User]`, `users.go:20 sqlite.NewTable[app.User]("users").Insert`), empty for a statement not declared with this package. `Verb` is the first word of the SQL in upper case. For the pool's `Observers`, `Duration` is from sending the statement to its last row read and `Rows` the rows read or changed, 0 when it failed. Through [`Observe`](#sqliteobserve), a query's `Duration` ends when `database/sql` returns its rows and its `Rows` is **-1**, since `*sql.Rows` is a struct that cannot be wrapped. `Args` is how many arguments the call gave, never the arguments. `Err` is the error as the driver gave it, before `sqlite` translates it.

### `sqlite.Observer`

```go
type Observer func(ctx context.Context, e Event)
```

Observer is told of each statement after it ran, on the goroutine that ran it, with the context the statement was given. It must be quick, safe for concurrent use, and must not run statements through the DB it observes. `BEGIN`, `COMMIT`, `ROLLBACK` and the savepoints of `sqlite.WithTx` are not told of, so the count of statements is the count the code wrote.

### `sqlite.Observe`

```go
func Observe(db DB, fn Observer) DB
```

Observe returns a DB that runs every statement on `db` and tells `fn` of each after it ran, for a test (`sqlitetest.Statements` is built on it) and for an application that observes one handler's statements:

```go
db := sqlite.Observe(pool, func(ctx context.Context, e sqlite.Event) { metrics.Observe(e.Where, e.Duration) })
```

A transaction `sqlite.WithTx` begins on the result, and the savepoints in it, are observed too, and the result is a transaction to `sqlite.WithTx` exactly when `db` is one. A query is reported when its rows are returned, with `Rows` -1; the pool's `Options.Observers` count them. Observe adds no allocation to a statement (measured 0). The pool `Open` makes already reports to its `Options.Observers` and its log, so wrapping that pool for the same purpose reports each statement twice. It panics, naming the line, for a nil `db` or `fn`.

### `sqlite.Seed`

```go
func Seed(ctx context.Context, db DB, seeds ...SeedFunc) error
```

Seed runs the seeds in the order given, all in one transaction (a savepoint when `db` is one), so a seed that fails leaves none of them applied and the error names the seed by its function: `seed 2 of 2 (main.seedAdmin) failed, and none of them was applied`. It is the one way to load the data a development database or a test starts from, called by the application from a main of its own or behind a flag, after the migrations; a seed is safe to run again, which `sqlitetest.CheckSeed` holds. It returns an error, without running anything, for a nil `db`, no seed and a nil seed.

### `sqlite.SeedFunc`

```go
type SeedFunc func(ctx context.Context, tx DB) error
```

SeedFunc is one seed: a function that writes rows through declared statements, tables and factories, in the transaction `Seed` gives it. It must be safe to run again: `INSERT ... ON CONFLICT DO NOTHING`, or a lookup before the insert.

### `sqlite.NewFactory`

```go
func NewFactory[T any](table *Table[T], build func(n int) T) *Factory[T]
```

NewFactory declares the rows of `table` that `build` makes, at package level in the test or seed file that uses it:

```go
var userFactory = sqlite.NewFactory(users, func(n int) User {
	return User{Email: fmt.Sprintf("user%d@example.test", n)}
})

u, err := userFactory.Insert(ctx, db)                                              // the defaults
grown, err := userFactory.Insert(ctx, db, func(u *User) { u.Age = bites.Some(30) }) // one field changed
```

`build` is given `n`, 1 for the first row the factory makes and one more for each next (safe from many goroutines). It leaves a field tagged `default` at its zero value, so the column's default applies. A row of another table is made first and given by an override (`func(o *Order) { o.UserID = u.ID }`). It panics, naming the line, for a nil table or `build`.

### `sqlite.Factory`

```go
type Factory[T any] struct { /* unexported */ }
```

Factory makes valid rows of `T` for a test or a seed, made by [`sqlite.NewFactory`](#sqlitenewfactory). Its zero value is not usable. It is safe for concurrent use.

### `sqlite.Factory.Make`

```go
func (f *Factory[T]) Make(overrides ...func(*T)) T
```

Make returns a new row of the factory's defaults with each override applied in order, without touching the database. It panics, naming the factory and the position, for a nil override.

### `sqlite.Factory.Insert`

```go
func (f *Factory[T]) Insert(ctx context.Context, db DB, overrides ...func(*T)) (T, error)
```

Insert is `Make` followed by the table's [`Insert`](#sqlitetableinsert), and returns the row as stored. A broken constraint is the table's `*ConstraintError`.

### `sqlitetest.Open`

```go
func Open(t testing.TB) *sqlite.Pool
```

Open, in `github.com/nevindra/bites/modules/sqlite/sqlitetest`, makes a pool on a new database file in `t.TempDir()`, so tests that each `Open` run side by side and never meet one another's tables, and closes it when the test ends (the testing package removes the folder). No variable names a database and nothing is skipped. Its Options are `sqlite.Options{}` with a `BusyTimeout` of **1 second**, so a test that waits on a lock it holds itself fails in a second, not five. It has no tables: give it the app's with [`sqlitetest.Migrate`](#sqlitetestmigrate). A file that cannot be made fails the test.

### `sqlitetest.OpenDatabase`

```go
func OpenDatabase(t testing.TB, db *sqlite.Database) *sqlite.Pool
```

OpenDatabase is [`sqlitetest.Open`](#sqlitetestopen) for the pool of a database other than the default: the pool has `Options.Database` set to `db`, so `sqlitetest.Check` on it prepares the declarations bound to `db` with [`sqlite.On`](#sqliteon) and a declaration of another database run on it is an error. Each call makes a file of its own, which stands in for the second database. A nil `db` is the default database, which is what `Open` makes. A pool of sqlitetest is not counted when `Pool.Check` refuses two pools for one database. Give `Check` the pool, not a transaction of it: a transaction does not say which database it is of, so it is checked as the default's.

### `sqlitetest.Migrate`

```go
func Migrate(t testing.TB, db sqlite.DB, sets ...migrate.Set)
```

Migrate runs the migration sets on db and fails the test with the error of the one that does not apply, naming its set and version (`sqlite: migrate: set "app" version 2 failed and was rolled back ...`). It is what the app does at start for the sets given to `app.Manage`: `sqlitetest.Migrate(t, pool, migrate.FS("app", migrations, "migrations"))`. `db` is the pool of `Open`, or the transaction of `Begin`, in which each version is a savepoint. Give it the pool for a version that rebuilds a table. Inside a transaction SQLite cannot turn foreign keys off, so they stay on, a `DROP TABLE` fires the `ON DELETE` of the rows that refer to it, and no `PRAGMA foreign_key_check` is made.

### `sqlitetest.Begin`

```go
func Begin(t testing.TB, db sqlite.DB) sqlite.DB
```

Begin begins a transaction on the pool db and rolls it back when the test ends, so what the test writes is never kept. The code under test gets it as its `sqlite.DB`; its `sqlite.WithTx` makes a savepoint. **The transaction is `IMMEDIATE` and holds the database's one write lock until the test ends**: a write through the pool beside it, or a second `Begin`, waits for the lock and fails after the busy timeout (1 second for the pool of `Open`) with `sqlite.ErrContention`. So code under test is given the transaction, never the pool beside it; a test that needs several writers opens a database of its own. Unlike Postgres, a statement that fails does not abort the transaction. A db that cannot begin fails the test.

### `sqlitetest.Check`

```go
func Check(t testing.TB, db sqlite.DB)
```

Check prepares every declaration linked into the test binary against the database db reaches (the pool of `sqlitetest.Open` after `Migrate`, or the transaction of `Begin`, whose own tables it sees) and fails the test with the list of those that do not fit and the tables that are not `STRICT`: the check [`Pool.Check`](#sqlitepoolcheck) makes at the start of the app, in a test. Then it runs [`sqlite.CheckIndexes`](#sqlitecheckindexes) and fails the test with each Feed whose plan sorts, and the `CREATE INDEX` to add. One test per package that declares statements, or one for the app, is enough.

### `sqlitetest.Exists`

```go
func Exists[T any](t testing.TB, db sqlite.DB, q *sqlite.Query[T], args ...any)
```

Exists fails the test unless the declared query finds at least one row for `args`: `sqlitetest.Exists(t, db, userByEmail, "ana@example.test")`. The failure says how many arguments there were and never their values.

### `sqlitetest.Missing`

```go
func Missing[T any](t testing.TB, db sqlite.DB, q *sqlite.Query[T], args ...any)
```

Missing fails the test if the declared query finds a row for `args`, saying how many it found.

### `sqlitetest.Rows`

```go
func Rows[T any](t testing.TB, db sqlite.DB, q *sqlite.Query[T], want int, args ...any)
```

Rows fails the test unless the declared query finds exactly `want` rows for `args`, saying how many it found.

### `sqlitetest.Insert`

```go
func Insert[T any](t testing.TB, db sqlite.DB, f *sqlite.Factory[T], overrides ...func(*T)) T
```

Insert inserts a row of the factory with the overrides applied and returns it as stored; an error fails the test with it. It is [`Factory.Insert`](#sqlitefactoryinsert) for a test.

### `sqlitetest.Statements`

```go
func Statements(t testing.TB, db sqlite.DB, want int, fn func(db sqlite.DB))
```

Statements runs `fn` with a DB that counts the statements run through it, and fails the test unless they are `want`, listing each declaration that ran, how many times and the time it took:

```text
sqlitetest.Statements: 11 statements ran, want 2
	1 x orders.go:14 sqlite.NewQuery[app.Order] (1.2ms in all)
	10 x users.go:12 sqlite.NewQuery[app.User] (4.8ms in all)
```

It is the guard against a list that asks the database once for each row it shows. The count is of statements through the DB `fn` was given, including those of a transaction begun on it; the savepoints `sqlite.WithTx` makes are not counted, and a statement run through another DB is not. `fn` may run requests concurrently.

### `sqlitetest.CheckSeed`

```go
func CheckSeed(t testing.TB, db sqlite.DB, seeds ...sqlite.SeedFunc)
```

CheckSeed holds seeds to the rule that makes them safe to run on a database that already has their rows: it runs them twice in a transaction it rolls back before it returns (not when the test ends, since the transaction holds the write lock), and fails when the second run fails or any table of the database has more rows after it, naming the table and both counts, with the advice to write each insert `ON CONFLICT DO NOTHING` or to look first. It counts rows, not their values. Give it the pool of `Open` after `Migrate`.

### `sqlite.KindUnique`, `sqlite.KindForeignKey`, `sqlite.KindReferenced`, `sqlite.KindNotNull`, `sqlite.KindCheck`

```go
const (
	KindUnique ConstraintKind = "unique"
	KindForeignKey ConstraintKind = "foreign_key"
	KindReferenced ConstraintKind = "referenced"
	KindNotNull ConstraintKind = "not_null"
	KindCheck ConstraintKind = "check"
)
```

The kinds of a [`ConstraintError`](#sqliteconstrainterror), by SQLite's extended result code.

| Kind | Code | Answer |
|---|---|---|
| `KindUnique` | 2067 and 1555 | 409 |
| `KindForeignKey` | 787 on a statement that is not a DELETE: a row that refers to a row that does not exist | 422 |
| `KindReferenced` | 787 on a DELETE: other rows still refer to it | 409 |
| `KindNotNull` | 1299 | 500, since the code sent it |
| `KindCheck` | 275 | 500, since the code sent it; a rule a client can break is validated in the Input first |

### `sqlite.ConstraintError.Error`, `sqlite.ConstraintError.Unwrap`

```go
func (e *ConstraintError) Error() string
func (e *ConstraintError) Unwrap() []error
```

`Error` names the declaration, the kind and what SQLite said. `Unwrap` gives the error of SQLite and, for a kind a client caused, the status error the answer is made from, so `errors.As` finds a `*bites.StatusError` through it.

### `sqlite.Sort.Values`

```go
func (Sort[P]) Values() []Sort[P]
```

Values are the sorts `P` allows, each column ascending then descending, in the order the columns are listed: what the core reads as the enum of a `Sort` field. The slice is new on each call.
