# pg

**The module that reads and writes Postgres with SQL written by hand: every statement declared at package level and checked against the database before the first request, rows read into structs by name, transactions, constraint violations answered with their status, keyset and offset pages (in an order the client chooses from a list), seeds and factories, a log of slow statements, and a pool that is a Component of the app, with limits on.**

**Guide:** [Using the database](../guide/database.md) · **Design:** [Database](../design/database.md)

`github.com/nevindra/bites/modules/pg` is a module of its own ([ADR 0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md)), so the core carries none of it. It depends on `github.com/jackc/pgx/v5` at v5.10.0. Its names are not checked by the documentation tests, which read the root, `bitetest`, `stdhttp` and `migrate`; its own tests are run with `cd modules/pg && go test ./...`, and the tests that need a database run when `BITES_PG_URL` names one and are skipped, with a message naming it, otherwise. The decision is [ADR 0099](../adr/0099-sql-is-declared-at-package-level-checked-against-the-database-and-read-into-structs-by-name.md).

```go
type User struct {
	ID        int64 `db:",default"`
	Email     string
	Age       bites.Opt[int]
	CreatedAt time.Time `db:",default"`
}

var (
	users    = pg.NewTable[User]("users")
	findUser = pg.NewQuery[User](`SELECT id, email, age, created_at FROM users WHERE id = $1`)
)

type Users struct{ db pg.DB }

func (h *Users) Get(ctx context.Context, in struct {
	ID int64 `path:"id"`
}) (User, error) {
	return findUser.One(ctx, h.db, in.ID) // no row: a 404
}
```

**Rows and fields.** A result's columns fill the exported fields of `T` by name: a field's column is its name in snake_case (`bites.SnakeCase`: `CreatedAt` is `created_at`, `UserID` is `user_id`), or the name its `db` tag gives (`` `db:"mail"` ``). `db:"-"` leaves a field out; unexported fields are not columns; an embedded struct's fields are the row's, with field shadowing following Go's promotion rules (a shallower field shadows deeper embedded fields of the same Go name). The tag's options are `key`, `default` and `updated` (see [`pg.NewTable`](#pgnewtable)). A field that may be NULL is a `bites.Opt` (absent for NULL) or a pointer. Struct value types that are not handled natively by pgx or `sql.Scanner`/`driver.Valuer` and implement `encoding.TextUnmarshaler`/`encoding.TextMarshaler` (including `bites.Date`, directly, in `bites.Opt`, behind a pointer, or as scalar `T`) are scanned and written as text. `T` may instead be one scalar (`int64`, `string`, `bool`, `time.Time`, a type pgx reads, or an `encoding.TextUnmarshaler`) for a statement of one column. Errors that a result does not fit begin with the declaration:

| What does not fit | Error contains |
|---|---|
| a column `T` has no field for | `answers the column "age", which app.User has no field for` |
| a field no column fills | `answers no column "nickname" for User.Nickname` |
| a column named twice | `answers the column "id" twice` |
| a nullable column into a field that takes no NULL ([`Pool.Check`](#pgpoolcheck)) | `the column "age" is users.age, which may be NULL, and it is read into User.Age (int)` |
| a type that cannot be read into the field | `the column "age" cannot be read into User.Age (int) ... cast the column in the SQL` |
| a scalar `T` with several columns | `answers 2 columns (id, email) and reads them into int64, which holds one` |

**Arguments.** Placeholders are `$1`, `$2` ..., and a call gives one argument for each, or is an error before sending (`the SQL takes 2 arguments ($1 to $2) and was given 1`). A `$n` inside a literal, a quoted name, a comment or a dollar-quoted string is not a placeholder. A `bites.Opt` argument is NULL when absent and its value when present. A slice of a named string type (`[]Mood` for an enum array) is sent as `[]string`, unless the type says how it is sent (a `driver.Valuer`, an `encoding.TextMarshaler`, a `json.Marshaler`).

**Errors a handler returns as they are**, through the core's status walk ([ADR 0049](../adr/0049-errors-are-found-with-errors-as-and-timeouts-wait.md)):

| Error | Answer |
|---|---|
| [`pg.ErrNotFound`](#pgerrnotfound) | 404, detail `not found` |
| [`pg.ConstraintError`](#pgconstrainterror) of `KindUnique`, `KindExclusion`, `KindReferenced` | 409 with the members `constraint` and `columns` |
| `pg.ConstraintError` of `KindForeignKey` | 422 with the members `constraint` and `columns` |
| `pg.ConstraintError` of `KindNotNull`, `KindCheck` | 500, logged with the constraint |
| a value a column cannot take: a NUL character in `text` or `jsonb`, a text longer than its column (SQLSTATE `22021`, `22P05`, `22001`) | 400, with no field named |
| [`pg.ErrContention`](#pgerrcontention) | 503 with `Retry-After: 1` |
| [`pg.ErrStatementTimeout`](#pgerrstatementtimeout) | 503, logged with the declaration |
| any other error of a statement | 500, logged with the declaration and Postgres's error |

### `pg.DB`

```go
type DB interface {
	Begin(ctx context.Context) (pgx.Tx, error)
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}
```

DB is where a statement runs: a [`*pg.Pool`](#pgpool), a [`pg.Tx`](#pgtx) (every `pgx.Tx` is one) or a `*pgx.Conn`. A handler's struct holds one, so a test gives it the transaction of [`pgtest.Begin`](#pgtestbegin). A DB that is a `pg.Tx` is a transaction to `pg`: a row lock is allowed through it and [`pg.WithTx`](#pgwithtx) makes a savepoint in it.

### `pg.NewQuery`

```go
func NewQuery[T any](sql string, opts ...DeclOption) *Query[T]
```

NewQuery declares a statement whose rows fill `T`. It is called at package level (`var findUser = pg.NewQuery[User](...)`), so [`Pool.Check`](#pgpoolcheck) prepares it before the first request; a declaration inside a function works and is checked by the next `Check`. It records the file and line it was called from, which every error of the statement begins with (`users.go:12 pg.NewQuery[app.User] (SELECT id, email ...)`).

It panics, naming the file and line, for: empty SQL (`the SQL is empty`); an unterminated literal, quoted name, comment or dollar-quoted string (`a string literal ' is never closed in the SQL`); a `T` that is a pointer (`is a pointer: give the type itself`), an interface, a func or a channel; a `T` that is one `bites.Opt` (read a column that may be NULL into a struct with one `Opt` field, or select `coalesce(...)`); a struct with no exported field; two fields of one column (`User.UserID and User.User are both the column "user_id"`); a `db` tag whose name is not a lower-case SQL name or whose option is not `key`, `default` or `updated`; a field tagged `updated` with `key` or `default`.

### `pg.Query`

```go
type Query[T any] struct { /* unexported */ }
```

Query is a declared statement whose rows are read into `T`, made by [`pg.NewQuery`](#pgnewquery). Its zero value is not usable.

### `pg.Query.All`

```go
func (q *Query[T]) All(ctx context.Context, db DB, args ...any) ([]T, error)
```

All runs the statement and returns every row; no row is an empty slice, never nil and not an error. Before sending, it returns an error for a nil DB, a number of arguments other than the placeholders, and SQL that takes a row lock (`FOR UPDATE`, `FOR NO KEY UPDATE`, `FOR SHARE`, `FOR KEY SHARE`) on a DB that is not a transaction (`the SQL takes a row lock (FOR UPDATE) ... run it inside pg.WithTx`). The match of the result's columns to `T`'s fields is built on the first call and kept on the declaration.

### `pg.Query.One`

```go
func (q *Query[T]) One(ctx context.Context, db DB, args ...any) (T, error)
```

One runs the statement and returns its one row. No row is an error that `errors.Is(err, pg.ErrNotFound)`, a 404 when returned from a handler. More than one row is an error (`found more than one row where One reads one: add the condition that makes the row unique, or read the rows with All`), never the first row. The checks before sending are those of `All`.

### `pg.NewStatement`

```go
func NewStatement(sql string, opts ...DeclOption) *Statement
```

NewStatement declares a statement that answers no rows (`DELETE`, `UPDATE` or `INSERT` without `RETURNING`, a `CALL`), at package level as `NewQuery` is. A statement that answers rows is a `NewQuery`, and the pool's `Check` says so. It panics, naming the line, for empty SQL and an unterminated literal, quoted name, comment or dollar-quoted string.

### `pg.Statement`

```go
type Statement struct { /* unexported */ }
```

Statement is a declared statement that answers no rows, made by [`pg.NewStatement`](#pgnewstatement). Its zero value is not usable.

### `pg.Statement.Exec`

```go
func (s *Statement) Exec(ctx context.Context, db DB, args ...any) (int64, error)
```

Exec runs the statement and returns the number of rows it changed. No row changed is 0 and no error; a handler for which that matters uses [`ExecOne`](#pgstatementexecone). The checks before sending are those of `Query.All`.

### `pg.Statement.ExecOne`

```go
func (s *Statement) ExecOne(ctx context.Context, db DB, args ...any) error
```

ExecOne runs a statement that must change exactly one row, a `DELETE` or an `UPDATE` by its key. No row changed is `ErrNotFound` wrapped with the declaration (`errors.Is(err, pg.ErrNotFound)`, a 404 from a handler). More than one row changed is an error naming the declaration and the count (`changed 2 rows, and ExecOne is for a statement that changes one: narrow its WHERE to a key ...`), and the rows stay changed: inside [`pg.WithTx`](#pgwithtx) the error rolls the change back, outside one it cannot, so run a statement whose `WHERE` may match many rows in `pg.WithTx`. The checks before sending are those of `Query.All`.

### `pg.NewTable`

```go
func NewTable[T any](name string, opts ...DeclOption) *Table[T]
```

NewTable declares the table `name` (a lower-case name, or `schema.name`), which rows of `T` are written to, at package level so the pool's `Check` prepares its insert and update and reads its columns. Every exported field of `T` is a column, named as in a query.

- **The key** is the fields tagged `` `db:",key"` ``, or else the field whose column is `id`. `Update` finds the row by it. A non-`id` identity or default primary key may be tagged `` `db:",key,default"` `` so `Insert` leaves it out while zero (letting the database generate it) while `Update` still uses it to find the row.
- **A field tagged `` `db:",default"` `` is left out of `Insert` and `Update` while it holds its zero value**, so the column's default applies on an insert (a `bigserial` key, `DEFAULT now()`) and the stored value stays on an update; a field that is set is written. `Check` refuses the tag on a column that has no default.
- **A field tagged `` `db:",updated"` `` is never written by `Insert` or `Update`, whatever it holds**: the database sets it, the column's default on an insert and a `BEFORE UPDATE` row trigger on every update, so a declared `Statement` that updates the row sets it too, and both writes read it back. `Check` refuses the tag on a column with no default (`Note.UpdatedAt is tagged updated, and the column "updated_at" of notes has no default ... give the column DEFAULT now() in a migration`) and on a table with no enabled `BEFORE UPDATE` row trigger whose function body or trigger arguments (`TG_ARGV`, such as `moddatetime(updated_at)`) name the column (`Note.UpdatedAt is tagged updated, and notes has no BEFORE UPDATE row trigger that sets the column "updated_at" ... CREATE FUNCTION set_updated_at() ... CREATE TRIGGER notes_updated_at BEFORE UPDATE ON notes FOR EACH ROW EXECUTE FUNCTION set_updated_at();`). A trigger limited to some columns (`BEFORE UPDATE OF title`) or by a `WHEN` is refused too, since it does not fire on every update. The function is not run, so a trigger that names the column and does not set it passes.

It panics, naming the line, for a name that is not a lower-case SQL name or `schema.name` (`the table name "Users" is not a lower-case SQL name`), a `T` that cannot be a row (as `NewQuery`), a scalar `T`, a field tagged `updated` beside `key` or `default` (`Note.UpdatedAt is tagged updated with key or default ... tag it updated only`), and a `T` with no key (`has no key, so Update cannot find its row: name the key field ID, or tag the key fields db:",key"`).

### `pg.Table`

```go
type Table[T any] struct { /* unexported */ }
```

Table is a declared table, made by [`pg.NewTable`](#pgnewtable). Its zero value is not usable.

### `pg.Table.Insert`

```go
func (t *Table[T]) Insert(ctx context.Context, db DB, v T) (T, error)
```

Insert writes `v` as a new row, `INSERT INTO "users" ("email", ...) VALUES ($1, ...) RETURNING ...`, and returns the row as the database stored it, so a key, a default and what a trigger set come back. A `default` field that is zero is left out; an absent `bites.Opt` is NULL. A duplicate is a `ConstraintError` of `KindUnique` (409), a missing referred row one of `KindForeignKey` (422).

### `pg.Table.Update`

```go
func (t *Table[T]) Update(ctx context.Context, db DB, v T) (T, error)
```

Update writes every field of `v` but the key to the row `v`'s key finds, `UPDATE "users" SET "email" = $1, ... WHERE "id" = $n RETURNING ...`, and returns the row as stored. A `default` field that is zero is left out, so the stored value stays. No row of that key is an error that `errors.Is(err, pg.ErrNotFound)`. A key that finds more than one row (a `db:",key"` column with no unique constraint) is an error too: the rows stay changed outside a transaction, and `pg.WithTx` rolls them back. A `T` whose fields are all key, or `default` and zero, has nothing to write and is an error. **Update writes every column but the key, the ones the caller did not change included: the last write wins on all of them**, so a `v` read earlier and written now undoes what another request changed in between, with no error. A change that depends on what the row holds reads it with `SELECT ... FOR UPDATE` inside [`pg.WithTx`](#pgtx) and updates through that transaction:

```go
err := pg.WithTx(ctx, db, pg.TxOptions{}, func(tx pg.Tx) error {
	acct, err := lockAccount.One(ctx, tx, id) // SELECT ... FOR UPDATE
	if err != nil {
		return err
	}
	acct.Balance -= amount
	_, err = accounts.Update(ctx, tx, acct)
	return err
})
```

A partial update (only the fields a request sent) is a declared statement.

### `pg.Table.Delete`

```go
func (t *Table[T]) Delete(ctx context.Context, db DB, key ...any) error
```

Delete removes the row whose key is `key`, `DELETE FROM "users" WHERE "id" = $1`. A single key is one value; a key of several fields (each tagged `db:",key"`) is one value for each, in the order the fields are declared, and a wrong number is an error naming the key columns. No row of that key is an error that `errors.Is(err, pg.ErrNotFound)`, so a handler that returns it answers a second `DELETE` of the same row with a 404. A row that other rows still refer to is a `ConstraintError` of `KindForeignKey` (409). A delete by anything but the key is a declared `Statement`.

There is no `Upsert`: whether a conflict does nothing, replaces every column or only some, and on which constraint, is not one shape, so it is a declared `Statement` (`INSERT ... ON CONFLICT (email) DO UPDATE SET ...`) that `Check` prepares, the one way to say it.

### `pg.Tx`

```go
type Tx interface {
	DB
	Commit(ctx context.Context) error
	Rollback(ctx context.Context) error
}
```

Tx is a transaction in progress: what [`WithTx`](#pgwithtx) gives its function, and what `Pool.Begin` returns, since every `pgx.Tx` is one. It is a [`DB`](#pgdb), so every declaration runs on it. [`jobs.Job.Complete` and `Job.Fence`](./pgjobs.md) take it. A `*pg.Pool` and a `*pgx.Conn` have no `Commit`, so they are not one and do not compile there. Its zero value is nil, which every function that takes a Tx refuses.

Inside `WithTx` do not call `Commit` or `Rollback`: `WithTx` does, and returns an error for a function that did. Call them only on a Tx you began with `Pool.Begin`.

### `pg.WithTx`

```go
func WithTx(ctx context.Context, db DB, opts TxOptions, fn func(tx Tx) error) error
```

WithTx runs fn in a transaction, committed when fn returns nil. When fn returns an error, WithTx rolls back and returns that error as it is; when fn panics, WithTx rolls back and the panic goes on; when fn ends its goroutine with `runtime.Goexit` (a `t.FailNow` in a test), WithTx rolls back. The rollback uses a context that is not cancelled, so a client that left does not leave the transaction open. A commit that fails returns its error, translated as a statement's (a deferred constraint is a `ConstraintError`); a transaction one of whose statements failed while fn returned nil is an error saying to return the statement's error. A fn that called `Commit` or `Rollback` is an error saying to remove the call.

When db is already a transaction (the tx of an outer `WithTx`, the transaction of `pgtest.Begin`), WithTx makes a savepoint and gives fn the same transaction, so a failure rolls back fn's work alone and the outer transaction goes on. Options other than `TxOptions{}` there are an error, since a savepoint keeps the outer transaction's. WithTx never runs fn again: a contention is `ErrContention`. A nil DB or fn is an error. **A transaction is for one goroutine**: it is one connection, and a statement run on `tx` while another runs on it fails (`conn busy`).

### `pg.TxOptions`

```go
type TxOptions struct {
	Isolation Isolation
	ReadOnly  bool
}
```

TxOptions says what the transaction is. `Isolation` is its level; the zero value is the database's default (read committed unless the server says otherwise). Any value but the three constants and empty is an error before anything is sent, since pgx writes it into the `BEGIN`. `ReadOnly` makes it refuse every write. The zero TxOptions is a read-write transaction at the default level. A pool or a `*pgx.Conn` begins a transaction with options; another DB is an error.

### `pg.Isolation`

```go
type Isolation string

const (
	ReadCommitted  Isolation = "read committed"
	RepeatableRead Isolation = "repeatable read"
	Serializable   Isolation = "serializable"
)
```

Isolation is the isolation level of a transaction `pg.WithTx` begins. A serializable transaction can fail with `ErrContention`, which the client or the caller runs again.

### `pg.ReadSchema`

```go
func ReadSchema(ctx context.Context, db DB) (Schema, error)
```

ReadSchema reads the shape of the database db reaches from Postgres's catalogs and returns it as a [`Schema`](#pgschema): in four read-only queries inside a read-only `REPEATABLE READ` transaction (or directly on `db` when `db` is already a transaction) so all four queries see one consistent snapshot with no write and no lock, it reads the ordinary and partitioned tables of the schemas on the connection's `search_path` (`current_schemas(false)`), the ones the application's statements see, so a schema another service or test makes or drops at the same time neither shows nor fails it. The generated application's `schema` command prints it as JSON ([ADR 0113](../adr/0113-a-generated-application-is-one-binary-whose-first-argument-names-what-it-runs-and-its-built-in-commands-are-what-tools-read.md)). It returns the error of the first query that fails, and for a nil `db` an error saying to give the pool.

### `pg.Describe`

```go
func Describe(ctx context.Context, db DB, sql string) (Description, error)
```

Describe asks Postgres what a statement answers without running it: it prepares `sql` as [`Pool.Check`](#pgpoolcheck) does (Postgres's parse and describe of an unnamed statement, in a transaction rolled back after it, so no row is read or written) and returns a [`Description`](#pgdescription): the columns with their Postgres types, the Go type of the field that reads each and whether it may be NULL, the types of `$1`, `$2` ..., and the source of a struct named `Row` that reads the rows. It is for writing a declaration: the generated application's `describe` command prints it as JSON and `bites mcp`'s `sql_describe` tool reads that ([ADR 0115](../adr/0115-bites-mcp-gives-a-coding-agent-the-routes-the-schema-the-readiness-and-the-docs-of-the-version-an-application-uses.md)), so an agent writes the row type once and right, then declares `pg.NewQuery[Row]` with the same SQL, which `Check` holds. A statement Postgres refuses is an error in its words and with its hint (`pg: Describe: Postgres refuses the statement: relation "ordrs" does not exist (SQLSTATE 42P01)`), which `sql_describe` returns alone; empty SQL, an unterminated literal or comment, and a nil `db` are errors saying what to give. Describe declares nothing and runs nothing.

The Go type of a column is chosen from its Postgres type (`bigint` is `int64`, `text` is `string`, `uuid` is `uuid.UUID` (what `bites.NewID` makes, and a `bites.ULID` field reads it too), `timestamptz` and `date` are `time.Time`, `numeric` is `pgtype.Numeric`, `jsonb` is `json.RawMessage`, an array a slice of its element), each held to pgx's scan planner before it is suggested; a type with none (an enum) is `string` when pgx reads it as text. A column that may be NULL is a `bites.Opt` of the type: "may be" is `yes` for a column of a table that allows NULL, and `unknown` for an expression, a column of a view, and any column of a statement with a `LEFT`, `RIGHT` or `FULL` join, after which a `NOT NULL` column is NULL where no row joined, or grouped by `ROLLUP`, `CUBE` or `GROUPING SETS`, whose subtotal rows hold NULL ([probe](../research/pg-column-origin/README.md)). Each `unknown` has a note saying why and that the field can be the plain type if it never is NULL.

### `pg.Description`

```go
type Description struct {
	Columns []DescribedColumn `json:"columns"`
	Params  []string          `json:"params"`
	Struct  string            `json:"struct"`
	Notes   []string          `json:"notes"`
}
```

Description is what [`Describe`](#pgdescribe) returns. `Columns` are the result's columns in order, empty for a statement that answers no rows (declared with `NewStatement`). `Params` are the Postgres types of the placeholders as Postgres prints them (`bigint`, `text[]`). `Struct` is the Go source of `type Row struct { ... }`, a field per column named in CamelCase (`user_id` is `UserID`) with a `db` tag where the field's snake_case is not the column; it is empty for no rows, and when a column cannot be a field: a column with no name (`?column?`, an expression without `AS`) or two columns of one name, each a note saying to name it with `AS`. `Notes` are what to change before declaring, or what the struct guessed. Every list is present when empty.

### `pg.DescribedColumn`

```go
type DescribedColumn struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	GoType   string `json:"go_type"`
	Nullable string `json:"nullable"`
	Table    string `json:"table"`
	Column   string `json:"column"`
}
```

DescribedColumn is one column of a [`Description`](#pgdescription): its `Name` in the result (the field's column), its Postgres `Type`, the `GoType` of the field that reads it as Go source (`bites.Opt[string]` when it may be NULL), `Nullable` (`no`, `yes` or `unknown`, as `Describe` says), and the `Table` (`schema.name`) and `Column` it is read from, which differs from `Name` under an `AS`; both empty for an expression.

### `pg.Schema`

```go
type Schema struct{ Tables []SchemaTable }
```

Schema is the shape of a database: its tables, ordered by schema then name. Every list in it is present when empty (`[]`, never `null`) and in a fixed order, so the same database encodes to the same JSON bytes. The member names are the tags of the fields: `tables`, and in a table `schema`, `name`, `columns`, `primary_key`, `unique`, `foreign_keys`, `indexes` and `checks`. The tables of the modules (migrations, sessions, jobs) are among them.

### `pg.SchemaTable`

```go
type SchemaTable struct {
	Schema, Name string
	Columns      []SchemaColumn
	PrimaryKey   []string
	Unique       []SchemaUnique
	ForeignKeys  []SchemaForeignKey
	Indexes      []SchemaIndex
	Checks       []SchemaCheck
}
```

SchemaTable is one table of a Schema. `Columns` are in the order they were made, `PrimaryKey` is the key's columns in key order (empty for a table with none), and the constraints and indexes are ordered by name.

### `pg.SchemaColumn`

```go
type SchemaColumn struct {
	Name, Type string
	Nullable   bool
	Default    string
}
```

SchemaColumn is one column: its name, its type as Postgres prints it (`bigint`, `character varying(40)`), whether it may hold NULL and its default expression as Postgres prints it (`now()`), empty for none.

### `pg.SchemaUnique`

```go
type SchemaUnique struct {
	Name    string
	Columns []string
}
```

SchemaUnique is a unique constraint other than the primary key, with its columns in constraint order.

### `pg.SchemaForeignKey`

```go
type SchemaForeignKey struct {
	Name                 string
	Columns              []string
	RefSchema, RefTable  string
	RefColumns           []string
	OnDelete, OnUpdate   string
}
```

SchemaForeignKey is a foreign key: the referencing columns, the table and columns they refer to, and the actions, each of `no action`, `restrict`, `cascade`, `set null` or `set default`.

### `pg.SchemaIndex`

```go
type SchemaIndex struct {
	Name       string
	Unique     bool
	Primary    bool
	Columns    []string
	Definition string
}
```

SchemaIndex is an index of a table, those behind its keys included. `Columns` are the plain columns it covers, in index order (an expression is not listed, and is in `Definition`, the `CREATE INDEX` statement as Postgres prints it).

### `pg.SchemaCheck`

```go
type SchemaCheck struct{ Name, Definition string }
```

SchemaCheck is a check constraint: its name and its definition as Postgres prints it (`CHECK ((age >= 0))`).

### `pg.ErrNotFound`

```go
var ErrNotFound error
```

ErrNotFound is what `One`, `Table.Update` and `Table.Delete` answer when no row was found, wrapped with the declaration: `errors.Is(err, pg.ErrNotFound)`. Returned from a handler it is a 404 problem+json with the detail `not found` (it implements `bites.HasStatus`); the SQL is in the log, never the answer. A handler that wants its own words wraps it in `bites.NotFound("no such user")`, whose status, nearer, wins.

### `pg.ErrContention`

```go
var ErrContention error
```

ErrContention is what a statement or a commit answers when Postgres gave up on it because of other transactions: a serialization failure (40001), a deadlock (40P01) or a lock `NOWAIT` could not take (55P03). The transaction was rolled back and running it again may succeed. Returned from a handler it is a 503 with `Retry-After: 1`; `errors.Is(err, pg.ErrContention)` finds it for a caller that runs `pg.WithTx` again itself.

### `pg.ErrStatementTimeout`

```go
var ErrStatementTimeout error
```

ErrStatementTimeout is what a statement answers when the server cancelled it for running longer than `statement_timeout` (SQLSTATE 57014; `Options.StatementTimeout`, **30 seconds** by default). Returned from a handler it is a 503 problem+json: an answer the database did not give in time, not a bug of the code. Its text names the declaration that ran and the setting that ended it, and `Unwrap` gives the `*pgconn.PgError`. `errors.Is(err, pg.ErrStatementTimeout)` finds it. A statement cancelled because the caller's context ended is the context's error, not this one. Look for a missing index or a condition that reads too much before raising the limit.

### `pg.ErrBusy`

```go
var ErrBusy error
```

ErrBusy is what a statement or a transaction answers when every connection of the pool stayed in use for `Options.AcquireTimeout` (5 seconds when zero): the statement was not sent. Returned from a handler it is a 503 with `Retry-After: 1`; `errors.Is(err, pg.ErrBusy)` finds it. A connection that is free at once costs no timer.

### `pg.ConstraintError`

```go
type ConstraintError struct {
	Kind       ConstraintKind
	Table      string
	Constraint string
	Columns    []string
}
```

ConstraintError is a statement that broke a constraint, found with `errors.As`. `Kind` is which kind; `Table` the table the constraint is on; `Constraint` its name (for `KindNotNull`, the column's); `Columns` its columns, read from the parentheses of Postgres's detail without the values (whatever the language of the server's messages), and empty when the detail names none (an expression index writes the expression). Its `Error` text names the declaration, the kind, the constraint, the table and the columns; `Unwrap` gives the `*pgconn.PgError` and, for a kind the client caused, the `*bites.StatusError` the answer is made from. A handler that wants a field's location maps the constraint it knows:

```go
var ce *pg.ConstraintError
if errors.As(err, &ce) && ce.Constraint == "users_email_key" {
	return User{}, bites.InvalidAt("body.email", "is already registered")
}
```

### `pg.ConstraintKind`

```go
type ConstraintKind string

const (
	KindUnique     ConstraintKind = "unique"      // 23505: 409
	KindExclusion  ConstraintKind = "exclusion"   // 23P01: 409
	KindForeignKey ConstraintKind = "foreign_key" // 23503, the referred row is missing: 422
	KindReferenced ConstraintKind = "referenced"  // 23503, other rows still refer to it: 409
	KindNotNull    ConstraintKind = "not_null"    // 23502: 500
	KindCheck      ConstraintKind = "check"       // 23514: 500
)
```

ConstraintKind is the kind of a constraint a statement broke, with the status a handler that returns the error answers. A NOT NULL or CHECK violation is a 500, logged with the constraint, since the code sent what its own schema refuses; a rule a client can break is validated in the Input first.

### `pg.Violation`

```go
type Violation struct {
	Constraint string
	Columns    []string
}
```

Violation is the members a 409 or 422 for a broken constraint carries, `{"constraint": "users_email_key", "columns": ["email"]}`, attached with `bites.WithMembers`. A route that writes states it with `bites.ErrorStatus[pg.Violation](409)` and `bites.ErrorStatus[pg.Violation](422)`, once on a group, so the API document describes the members; a route that does not still sends them, and the app logs a warning naming the option to add ([ADR 0088](../adr/0088-an-error-that-carries-data-states-its-type-with-error-status-and-sends-it-with-members.md)).

### `pg.Order`

```go
type Order struct { /* unexported */ }
```

Order is the order of a Feed or a Page: columns of `T`, all ascending or all descending, made by [`pg.Asc`](#pgasc) or [`pg.Desc`](#pgdesc). The zero Order has no column and is refused by `NewFeed` and `NewPage`, as is a column `T` has no field for and one whose field may be NULL (an `Opt` or a pointer). [`Pool.Check`](#pgpoolcheck) refuses an order column that the table allows to be NULL.

### `pg.Asc`

```go
func Asc(columns ...string) Order
```

Asc orders by the columns, ascending, the first deciding. The last column must be unique among the rows (an id), or rows that tie on every column can be skipped or repeated between pages; that is not checked.

### `pg.Desc`

```go
func Desc(columns ...string) Order
```

Desc orders by the columns, descending: `pg.Desc("created_at", "id")` is newest first, the id deciding a tie. The last column must be unique among the rows, as for `Asc`.

### `pg.NewFeed`

```go
func NewFeed[T any](sql string, order Order, opts ...DeclOption) *Feed[T]
```

NewFeed declares a query read a page at a time after a cursor, at package level so the pool's `Check` prepares it. The SQL is the query without `ORDER BY` or `LIMIT`, and one with its own `ORDER BY`, `LIMIT`, `OFFSET` or `FETCH` outside parentheses panics (put that part in a subquery); `pg` wraps it as `SELECT * FROM (sql) AS q WHERE (q."created_at", q."id") < ($2, $3) ORDER BY q."created_at" DESC, q."id" DESC LIMIT $4` (`>` for `Asc`), which Postgres flattens, so an index whose columns end with the order's serves each page in what the first costs. It panics as `NewQuery` does, and for an order with no column, an order column `T` has no field for, and one whose field may be NULL.

[`Pool.Check`](#pgpoolcheck) also refuses:

| The order's column | Error contains | To fix |
|---|---|---|
| an expression that may be NULL (`max(at)`, `lower(name)`) | `is an expression, which may be NULL` | `coalesce(...)`, or `name IS NOT NULL` in the outer `WHERE` |
| `float8` read into a `float32` | `which cannot hold every value of it` | a `float64` field |
| `numeric` read into a float, without a precision that fits (**15** digits for `float64`, **6** for `float32`) | `which cannot hold every value of it` | `::float8` in the `SELECT`, a `pgtype.Numeric` field, or `numeric(p, s)` |

An expression with `coalesce(`, `count(` or `exists(`, and a literal, pass.

**A NULL in the order is never paged past**, so it is refused. [`Pool.Check`](#pgpoolcheck) refuses an order column of a table that allows NULL, unless the SQL holds `column IS NOT NULL` for that table's column. A view says nothing of its columns: there a NULL in the last row of a page is an error from `Fetch`, not a cursor.

### `pg.Feed`

```go
type Feed[T any] struct { /* unexported */ }
```

Feed is a declared query read in keyset pages, made by [`pg.NewFeed`](#pgnewfeed). Its zero value is not usable.

### `pg.Feed.Fetch`

```go
func (f *Feed[T]) Fetch(ctx context.Context, db DB, q FeedQuery, args ...any) (FeedPage[T], error)
```

Fetch reads the page `q` asks for: the rows after `q.After` (absent: the first page), at most `q.Limit` of them; `args` fill the declaration's own placeholders. It reads one row more than the limit to know whether a next page exists. A cursor that is not one this Feed gave (another list's, a wrong number of values, a value not of its field's type) is a 400 naming `query.after` (`bites.InvalidAt`), the same answer as for text outside the base64url alphabet, which the `FeedQuery` tag refuses first. A `Limit` outside 1 to 100 is an error that says to give the [`FeedQuery`](#pgfeedquery) the request decoded: a `FeedQuery{}` built by hand has no limit and is never defaulted in silence.

### `pg.FeedPage`

```go
type FeedPage[T any] struct {
	Items []T
	Next  bites.Opt[Cursor]
}
```

FeedPage is a page of a Feed, written as `{"items": [...], "next": "..."}`: the rows in the Feed's order (empty, never nil, when none), and the cursor of the next page, absent on the last.

### `pg.Cursor`

```go
type Cursor string
```

Cursor is where the next page of a Feed starts, opaque text a client sends back in a query parameter ([`FeedQuery.After`](#pgfeedquery)). It holds the last row's order values as base64url of JSON, readable by anyone who decodes it and not signed: a changed cursor can only start the list somewhere else the declared query allows. A cursor is 1 to 1024 characters of the base64url alphabet, which the tags of `FeedQuery.After` state, so other text is a 400 naming `query.after` ([ADR 0021](../adr/0021-validation-is-a-method-and-a-few-constraint-types.md)). A cursor holding a value its column does not take (a `null`, a number too big for it, a string Postgres refuses) is the same 400.

### `pg.FeedQuery`

```go
type FeedQuery struct {
	After bites.Opt[Cursor] `query:"after" validate:"min=1,max=1024" pattern:"^[A-Za-z0-9_-]+$"`
	Limit int               `query:"limit" default:"50" validate:"min=1,max=100"`
}
```

FeedQuery is the paging of a list read after a cursor, as the query parameters a client sends. Embed it in the Input of the route (or use it as the Input) and give it to [`Feed.Fetch`](#pgfeedfetch) whole: `in.FeedQuery`. Its rules are its tags, so a `limit` outside 1 to 100 and text that is not a cursor are a 400 naming `query.limit` or `query.after`, and the API document states the bounds and the default of 50. `After` is the `Next` of the page before, absent for the first page; `Limit` is how many rows the page holds, 100 at most. Its zero value is not a request: `Fetch` refuses it.

### `pg.PageQuery`

```go
type PageQuery struct {
	Offset int `query:"offset" default:"0" validate:"min=0,max=10000"`
	Limit  int `query:"limit" default:"50" validate:"min=1,max=100"`
}
```

PageQuery is the paging of a list read by offset, as the query parameters a client sends, embedded in an Input or used as one and given to [`Page.Fetch`](#pgpagefetch) whole. `Offset` is how many rows come before the page, 0 to 10000: a deeper offset makes Postgres read and drop every row before it, a cost the client would choose, and a list read to its end is a Feed. `Limit` is as for `FeedQuery`. A value outside a bound is a 400 naming `query.offset` or `query.limit`; its zero value is not a request: `Fetch` refuses it.

### `pg.NewPage`

```go
func NewPage[T any](sql string, order Order, opts ...DeclOption) *Page[T]
```

NewPage declares a query read in pages by offset with its total, at package level. The SQL is the query without `ORDER BY`, `LIMIT` or `OFFSET`; `pg` wraps it as `SELECT q.*, count(*) OVER () AS bites_total FROM (sql) AS q ORDER BY ... LIMIT $n OFFSET $m`, so the total and the page come from one statement and cannot disagree. Counting reads every row the query matches. It panics as `NewFeed` does.

### `pg.Page`

```go
type Page[T any] struct { /* unexported */ }
```

Page is a declared query read in offset pages, made by [`pg.NewPage`](#pgnewpage). Its zero value is not usable.

### `pg.Page.Fetch`

```go
func (p *Page[T]) Fetch(ctx context.Context, db DB, q PageQuery, args ...any) (OffsetPage[T], error)
```

Fetch reads at most `q.Limit` rows after `q.Offset` rows, and the total; `args` fill the declaration's own placeholders. An offset past the last row is an empty page with the total, read by a second statement. A `Limit` outside 1 to 100 or an `Offset` outside 0 to 10000 is an error that says to give the [`PageQuery`](#pgpagequery) the request decoded.

### `pg.OffsetPage`

```go
type OffsetPage[T any] struct {
	Items  []T
	Total  int64
	Offset int
}
```

OffsetPage is a page of a Page, written as `{"items": [...], "total": 47, "offset": 20}`: the rows (empty, never nil, when none), how many rows the query answers in all, and how many come before the page.

### `pg.SortBy`

```go
type SortBy struct {
	Unique  string
	Columns []string
}
```

SortBy says what a client may sort a list by. `Unique` is a column unique among the rows (an id): every order ends with it, so rows that tie on the sorted column are neither skipped nor repeated between pages, as for [`Asc`](#pgasc); it is not checked, and it is required. `Columns` are the columns of `T` a client may order by, each as its own name (ascending) and its name with a minus sign (descending), in the order given; the wire name is the column's name. The two are named so that the first string is never mistaken for a sortable column. It is what a [`SortSpec`](#pgsortspec) returns.

### `pg.SortSpec`

```go
type SortSpec interface {
	SortBy() SortBy
}
```

SortSpec is a type that states what a list may be sorted by: a `struct{}` with the one method `SortBy`, which is called on its zero value and answers the same every time. It is the spec of [`NewSortedFeed`](#pgnewsortedfeed) and [`NewSortedPage`](#pgnewsortedpage), and the one source of the SQL and of the values the document lists.

### `pg.Sort`

```go
type Sort[P SortSpec] string

func (Sort[P]) Values() []Sort[P]
```

Sort is the sort a client chose for a list of the spec `P`, `name` for ascending and `-name` for descending: the type of a `query:"sort"` field. It is an enum whose `Values` (each column ascending and then descending, in the order the columns are listed; a new slice on each call) are the spec's, so a value the spec does not list is a 400 from the core, located at `query.sort` and listing the values (`expected one of: name, -name, created_at, -created_at`), and the API document lists them. Its zero value is the empty sort, which `Fetch` refuses: give the field a `default` tag.

### `pg.NewSortedFeed`

```go
func NewSortedFeed[T any, P SortSpec](sql string, opts ...DeclOption) *SortedFeed[T, P]
```

NewSortedFeed declares a [Feed](#pgfeed) whose order the client chooses among the columns the spec `P` lists, at package level so the pool's `Check` prepares every sort before the first request:

```go
type UserSort struct{}

func (UserSort) SortBy() pg.SortBy {
	return pg.SortBy{Unique: "id", Columns: []string{"name", "created_at"}}
}

var usersList = pg.NewSortedFeed[User, UserSort](`SELECT id, name, created_at FROM users WHERE org_id = $1`)

type ListQuery struct {
	Sort pg.Sort[UserSort] `query:"sort" default:"-created_at"` // ?sort=name ascending, ?sort=-created_at descending
	pg.FeedQuery           // ?after=<cursor>&limit=50
}
```

The spec is the one place the allowed sorts are written: there is no `Values` method to write and no package variable to refer back to. A cursor belongs to the sort that made it: one sent with another sort is a 400 from `Fetch`. Each sort is a Feed declared with `NewFeed`'s own checks, so give each its index (`(org_id, name, id)`).

It panics, naming the line, for what `NewFeed` panics for and for no column (`no column may be sorted by`), an empty `Unique`, a column `T` has no field for, a column listed twice (`the column "name" is listed twice`), a column that begins with a minus sign, a column whose field may be NULL and a scalar `T`. For a field that may be NULL (a `bites.Opt` or a pointer) the message says to declare it as its plain type, and to make the column `NOT NULL` in a migration, add `column IS NOT NULL` to the `WHERE`, or select `coalesce(column, <value>) AS column`.

### `pg.SortedFeed`

```go
type SortedFeed[T any, P SortSpec] struct { /* unexported */ }
```

SortedFeed is a Feed with a sort chosen by the client, made by [`pg.NewSortedFeed`](#pgnewsortedfeed). Its zero value is not usable.

### `pg.SortedFeed.Fetch`

```go
func (f *SortedFeed[T, P]) Fetch(ctx context.Context, db DB, sort Sort[P], q FeedQuery, args ...any) (FeedPage[T], error)
```

Fetch is [`Feed.Fetch`](#pgfeedfetch) in the order `sort` names. An empty sort is an error that says to give the `Sort` field a `default` tag, and a sort the spec does not list (one converted by hand) a 400 whose log line says the field must be a `pg.Sort` of the declaration's spec; neither reaches the SQL.

### `pg.NewSortedPage`

```go
func NewSortedPage[T any, P SortSpec](sql string, opts ...DeclOption) *SortedPage[T, P]
```

NewSortedPage declares a [Page](#pgpage) whose order the client chooses among the columns the spec lists. The spec, the values (`name`, `-name`), the `pg.Sort` field with its `default` tag, an index for each sort and the panics are those of [`NewSortedFeed`](#pgnewsortedfeed).

### `pg.SortedPage`

```go
type SortedPage[T any, P SortSpec] struct { /* unexported */ }
```

SortedPage is a Page with a sort chosen by the client, made by [`pg.NewSortedPage`](#pgnewsortedpage). Its zero value is not usable.

### `pg.SortedPage.Fetch`

```go
func (p *SortedPage[T, P]) Fetch(ctx context.Context, db DB, sort Sort[P], q PageQuery, args ...any) (OffsetPage[T], error)
```

Fetch is [`Page.Fetch`](#pgpagefetch) in the order `sort` names; an empty or unlisted sort is refused as for `SortedFeed.Fetch`.

### `pg.NewKeyed`

```go
func NewKeyed[K comparable, T any](sql string, key string, opts ...DeclOption) *Keyed[K, T]
```

NewKeyed declares a statement that reads the rows of many keys at once, at package level so the pool's `Check` prepares it: the lines of every order of a page, the author of every post. A list and the rows each item holds are then two statements, never one for the list and one more for each item (the N+1, which [`pgtest.Statements`](#pgteststatements) shows in a test):

```go
var linesOf = pg.NewKeyed[int64, Line](`SELECT id, order_id, sku, qty FROM lines WHERE order_id = ANY($1) ORDER BY id`, "order_id")
var authorsOf = pg.NewKeyed[int64, User](`SELECT id, name FROM users WHERE id = ANY($1)`, "id")
```

`$1` is the keys, an array, so the SQL reads every key's rows with `= ANY($1)`; `$2` and on are the arguments `Load` is given after the keys. `key` is the column of `T` that says which key a row belongs to. `Check` holds `$1` to an array of the key column's type (`$1 is int8, one value, and Load sends the keys as an array: write the condition as key_column = ANY($1)`, `$1 is an array of text, and the keys are int64, which cannot be written to it: make K the Go type of the key column, or cast $1 in the SQL`), including custom Postgres ENUM arrays (accepting a string type, `encoding.TextMarshaler`, or `driver.Valuer` as `K`) and domain element types, besides what it holds any query to. It panics, naming the line, as `NewQuery` does, and for SQL with no `$1`, a `T` that is one value, a key column `T` has no field for, and a key field that may be NULL or is not of type `K` (`the key column "user_id" is Order.UserID (string), and the keys are int64: make the field int64, or declare pg.NewKeyed[string, app.Order]`). It is SQL written by hand like every declaration, not a relation of a model: which rows belong to a key is the `WHERE`, and a join, a filter or an order is in it ([ADR 0099](../adr/0099-sql-is-declared-at-package-level-checked-against-the-database-and-read-into-structs-by-name.md)).

### `pg.Keyed`

```go
type Keyed[K comparable, T any] struct { /* unexported */ }
```

Keyed is a declared statement that reads the rows of many keys at once, made by [`pg.NewKeyed`](#pgnewkeyed). Its zero value is not usable.

### `pg.Keyed.Load`

```go
func (q *Keyed[K, T]) Load(ctx context.Context, db DB, keys []K, args ...any) (map[K][]T, error)
```

Load runs the statement once for all of `keys` and returns the rows of each key in the order the SQL gives them. Every key asked is in the map, with an empty slice (never nil) when it has no row, so `out[k]` is read without a check. No key sends nothing and returns an empty map; a key given twice is sent once. A `time.Time` key is matched as Postgres stores it in the key column, to the microsecond (the instant in a `timestamptz`, the wall clock of the key's own zone in a `timestamp`, the day of it in a `date`). A string key of a `uuid` or a `char(n)` column is matched in the form the column stores, so a uuid in upper case or without hyphens finds its rows. The map is keyed by the values given, so keys that are one stored value each get its rows. `args` fill `$2`, `$3` ... as for `Query.All`, and a wrong number is an error before anything is sent. More keys than [`MaxKeys`](#pgmaxkeys) is an error before anything is sent, saying to load a page at a time. A row whose key was not asked is an error naming the declaration (`read a row whose user_id is 7, which was not among the keys: hold the key column to the keys in the WHERE`), never a row put under a key it does not belong to. It costs 30 allocations for one key and 5.2 for each further key with its row, against 4.1 a row of `Query.All` ([ADR 0099](../adr/0099-sql-is-declared-at-package-level-checked-against-the-database-and-read-into-structs-by-name.md)).

### `pg.MaxKeys`

```go
const MaxKeys = 10000
```

MaxKeys is the most keys one [`Keyed.Load`](#pgkeyedload) takes. The keys of a load are the rows of a page, which `FeedQuery` and `PageQuery` bound at 100, so a load past it is a list read whole, which `Load` refuses rather than send an array the size of a table.

### `pg.Open`

```go
func Open(url bites.Secret, o Options) *Pool
```

Open makes the [`Pool`](#pgpool) for `url` with the limits of `o`. It opens no connection and returns no error, so a database that is down when the program starts is not a crash of `main`: the app's start reports it, from the pool's [`Check`](#pgpoolcheck). `url` is a `bites.Secret` (a `config.Load` field of that type, or `bites.NewSecret(s)`), so the password never prints; a URL pgx cannot read is kept by the pool and returned by `Check` and by every statement run on it, naming the line of `Open` and never the password (`pg.Open: the database URL (main.go:14) is not a Postgres connection string: ...: give postgres://user:password@host:5432/database`).

It panics, naming the line, for what cannot be a setting: a negative `MaxConns` (`Options.MaxConns is -1, which is not a number of connections: leave it 0 for the default ...`), and a nil Observer in `Observers` (`Options.Observers[1] is nil: give the function that is told of each statement, or leave it out`). A Pool that is not given to `app.Manage` is closed with `Close`.

### `pg.NewDatabase`

```go
func NewDatabase(name string) *Database
```

NewDatabase declares a database an app reaches besides its default, at package level (`var Analytics = pg.NewDatabase("analytics")`). The name is for messages and does not reach the server: the URL given to [`pg.Open`](#pgopen) says where the database is. It panics, naming the line, for an empty name, a name with a space, quote or control character (`the name is empty or holds a space, quote or control character`) and a name another call took (`the name is taken, first at analytics.go:9`). See [A second database](../guide/database.md#a-second-database).

### `pg.Database`

```go
type Database struct { /* unexported */ }
```

Database is the handle of a database, compared by identity: give the one value to every [`pg.On`](#pgon) and to [`Options.Database`](#pgoptions). A declaration with no `pg.On` and a pool opened with a nil `Options.Database` are the default database, the app's one. Each pool's `Check` prepares only the declarations of its database; a declaration whose database has no pool is refused, and so are two pools of one database. The zero Database is not usable.

### `pg.Database.Name`

```go
func (d *Database) Name() string
```

Name is the name `NewDatabase` was given, and `"default"` for a nil Database.

### `pg.On`

```go
func On(db *Database) DeclOption
```

On binds a declaration to a database other than the default. It is the one option of `NewQuery`, `NewStatement`, `NewTable`, `NewFeed`, `NewPage`, `NewKeyed`, `NewSortedFeed` and `NewSortedPage` (`pg.NewQuery[Visit](sql, pg.On(Analytics))`). It panics, naming the line, for a nil Database (leave the option out for the default) and a constructor panics for two `On`. A declaration run on a pool of another database is an error naming the declaration and both databases (`users.go:12 pg.NewQuery[app.Visit] (SELECT ...) is declared for the database "analytics" and was run on a pool of the default database`). The check is a type switch and a pointer compare: it allocates nothing.

### `pg.DeclOption`

```go
type DeclOption struct { /* unexported */ }
```

DeclOption is what a declaration constructor takes after its arguments. Make one with [`pg.On`](#pgon); the zero DeclOption is a panic.

### `pg.Pool`

```go
type Pool struct { /* unexported */ }
```

Pool is the database of an application: a [`DB`](#pgdb) and a Component. Give it to `app.Manage` before everything that uses it: it is the app's `Migrator` (it applies the migration sets the app brings, before any `Check`), checks the database and every declaration in its `Check` (a database that is down or a statement that does not fit stops the start), feeds `/readyz` with `Ready`, and is closed after the drain. It has `Begin`, `Exec`, `Query` and `QueryRow` as `DB` states, `BeginTx` (which `pg.WithTx` uses to begin a transaction with an isolation level), `ConnConfig`, and the Component methods below. A `*Pool` is safe for use from many goroutines; its zero value is not usable. Make one with [`pg.Open`](#pgopen), or in a test with [`pgtest.Open`](#pgtestopen).

### `pg.Pool.ComponentName`

```go
func (p *Pool) ComponentName() string
```

ComponentName is `"pg"`, or `"pg "` and the name of its [Database](#pgdatabase) for a second pool; it makes the Pool a [`Component`](./app.md#component).

### `pg.Pool.Check`

```go
func (p *Pool) Check(ctx context.Context) error
```

Check is the start-up check the app runs once the migrations are applied. It returns the error of a URL `Open` could not read, the error of a database it cannot reach (`pg: cannot reach the database: ...`), or one error that lists each declaration that does not fit, every line beginning with where it was declared:

```text
pg: 2 of 31 declarations do not fit the database:
	users.go:12 pg.NewQuery[app.User]: column "emial" does not exist (SQLSTATE 42703)
	users.go:20 pg.NewQuery[app.Stats]: the column "total" is text and cannot be read into Stats.Total (int64): change the field's type, or cast the column in the SQL
```

It prepares every declaration (query, statement, table, feed, page, keyed) linked into the program: Postgres's parse and describe of an unnamed statement in a transaction rolled back after it, so no row is read or written. Reported: what Postgres refuses (an unknown table or column, a syntax error, a parameter whose type it cannot work out), in its words and with its hint; a column `T` has no field for, a field no column fills, a column whose type pgx cannot read into its field (an enum into a field that is not read from text among them); a nullable column read into a field that takes no NULL, when nothing in the SQL may keep the NULLs out (below); a `NewStatement` that answers rows and a `NewQuery` that answers none; for a table, a field whose type cannot be written to its column, a `NOT NULL` column with no default that `T` has no field for, a `default` tag on a column with no default, and a Feed's order column that its table allows to be NULL (make it `NOT NULL`, or add `column IS NOT NULL` to the SQL). A declaration made after `Check` ran is usable and is checked by the next `Check`. A test runs the same check with [`pgtest.Check`](#pgtestcheck). `Check` does not hold a Feed to an index; [`CheckIndexes`](#pgcheckindexes) does, in `pgtest.Check` and the `check` command, so a missing index never stops the start.

**A nullable column** is one its table allows to be NULL. A field takes NULL when it is a `bites.Opt`, a pointer, a slice, a map, a `json.RawMessage` or a `sql.Scanner` that takes nil. The SQL may keep NULLs out, and then `Check` says nothing, when:

- a `WHERE`, a `HAVING`, or an inner join's `ON` or `USING` names the column, or a `NATURAL` join is there;
- the statement writes the column, with `SET` or `INSERT` (a `Table`'s insert excepted);
- the column is an expression or generated, or comes from a view or a foreign table;
- a `CHECK` constraint names the column with another, and a condition names that other one.

A condition true of a NULL does not count: `IS NULL` and `IS [NOT] DISTINCT FROM`. Every branch of an `OR` must count.

### `pg.CheckIndexes`

```go
func CheckIndexes(ctx context.Context, db DB) error
```

CheckIndexes holds every declared Feed, and every sort of a `SortedFeed`, to an index that serves its order, and returns one error listing each that has none, with the line that declared it and the index to create, or nil:

```text
pg: 1 Feed has no index that serves its order:
	orders.go:14 pg.NewFeed[app.Order]: orders the rows of orders by (created_at, id) descending, and no index of orders holds those columns in that order, so every page reads and sorts every row its WHERE matches: add a migration whose first line is -- bites:no-transaction and whose one statement is CREATE INDEX CONCURRENTLY IF NOT EXISTS orders_created_at_id_idx ON orders (created_at, id) (a plain CREATE INDEX blocks writes to the table while it builds), with first any column the WHERE compares with = to a parameter (ON orders (user_id, created_at, id) for WHERE user_id = $1)
```

An order is served by a valid btree index of its table whose key columns hold the order's columns next to each other, in that order and in one direction, since an index is read backwards as well: `(created_at, id)` is served by an index on `(created_at, id)`, on `(user_id, created_at, id)` and on `(created_at DESC, id DESC)`, and not by one on `(created_at DESC, id ASC)`, on `(created_at, user_id, id)` or on an expression. The index also orders its columns as the query does: the default NULLS placement of each direction, the default operator class of the type and the column's own collation. A partial index does not count, since it covers only rows matching its predicate. What cannot be checked is skipped, not reported: an order column that is an expression, comes from a view, or comes from another table than the rest of the order. A `SortedFeed`'s `name` and `-name` want one index and are reported once. A `Page` is not checked, since its total counts every matching row whatever the index. Each Feed is prepared in a transaction rolled back after it; one that does not prepare is left to `Check`, which reports it.

It is a finding, not a refusal at start: [`pgtest.Check`](#pgtestcheck) runs it, so `go test` fails on a feed with no index, and the generated application's `check` command lists it before a deploy, while [`Pool.Check`](#pgpoolcheck) does not, so an app that lacks an index still starts. A nil `db` is an error saying to give the pool.

**Databases.** It prepares only the declarations of its own database (`Options.Database`; nil is the default). It refuses, naming the line of each, a declaration whose database has no pool opened (`database "analytics" ... no pool is open for it`), and a second checked pool of one database (`two pools are open for the database "analytics"`); pools of [`pgtest`](#pgtestopendatabase) are not counted for the second. See [A second database](../guide/database.md#a-second-database).

### `pg.Pool.Ready`

```go
func (p *Pool) Ready() bool
```

Ready is true once `Check` has passed and until `Close`: what `/readyz` reads. When [`Options.DisableReadiness`](#pgoptions) is true, `Ready` always returns true for a non-nil pool so `/readyz` does not depend on it. It reads a flag and does no I/O, so a database that goes down later does not take every replica out of the balancer at once ([ADR 0052](../adr/0052-health-and-readiness-follow-shutdown.md)).

### `pg.Pool.Migrate`

```go
func (p *Pool) Migrate(ctx context.Context, sets ...migrate.Set) error
```

Migrate applies the migration sets in order, each version in a transaction of its own under an advisory lock, recorded with its checksum in `bites_migrations`, so instances that start together apply it once: it is [`pg/migrate.Run`](./pgmigrate.md) on the pool. The app calls it once at start with every set its Components brought (the sets given to `app.Manage`, and each `Migrations()` of a store), before any `Check`; `app.Check` refuses an app with a set and no Migrator, and one with two. The errors are `Run`'s, naming the set and the version.

It runs on a connection of its own, opened for the run and closed after it, with no `statement_timeout` (the pool's 30 seconds would stop a statement that needs longer). What bounds the run is the context the app gives, whose limit is `Options.ComponentTimeout` (30 seconds unless set); an error that ended on it says to raise it, or to apply the migrations before the deploy with `pg/migrate.Run` in a job, after which the app finds them applied and writes nothing. A version whose file starts with [`pg/migrate.NoTransaction`](./pgmigrate.md#pgmigratenotransaction) runs on that connection.

### `pg.Pool.Close`

```go
func (p *Pool) Close() error
```

Close closes the connections once the statements running on them have finished, after which `Ready` is false. The app calls it last, after the drain, so a statement still running at shutdown finishes; calling it again is harmless. It returns nil.

### `pg.Pool.Secondary`

```go
func (p *Pool) Secondary() *Secondary
```

Secondary returns what `app.Manage` is given for the pool of a database other than the default (`app.Manage(db, analytics.Secondary())`): the pool is the app's [`Migrator`](./app.md#migrator) only for the default database, and `app.Check` refuses a second Migrator. The Secondary has `Check` (the pool's), `Ready`, `Close` and `ComponentName` (`"pg analytics"`), and no `Migrate`. It is a [`bites.SecondaryDatabase`](./app.md#secondarydatabase): the app applies on it the sets of the stores made on the pool. An app's own `migrate.Set` for the second database is run with `Pool.Migrate` before the app starts. It panics, naming the line, on the pool of the default database, which is given to `app.Manage` itself.

### `pg.Secondary`

```go
type Secondary struct { /* unexported */ }
```

Secondary is the Component of a second database's pool, made by [`Pool.Secondary`](#pgpoolsecondary).

### `pg.Secondary.SecondaryMigrator`

```go
func (s *Secondary) SecondaryMigrator() bites.Migrator
```

SecondaryMigrator returns the pool. It makes the Secondary a [`bites.SecondaryDatabase`](./app.md#secondarydatabase), so `app.Manage` applies on it the sets of the stores made on the pool, at start and before their `Check`.

### `pg.Secondary.Check`

```go
func (s *Secondary) Check(ctx context.Context) error
```

Check is [`Pool.Check`](#pgpoolcheck) of the pool, which the app runs in `Manage` order after the migrations.

### `pg.Secondary.Ready`

```go
func (s *Secondary) Ready() bool
```

Ready is [`Pool.Ready`](#pgpoolready) of the pool: a flag, true once its `Check` passed and until it is closed.

### `pg.Secondary.Close`

```go
func (s *Secondary) Close() error
```

Close is [`Pool.Close`](#pgpoolclose) of the pool, called after the drain.

### `pg.Secondary.ComponentName`

```go
func (s *Secondary) ComponentName() string
```

ComponentName is how the log and the errors of the app call the Component: `"pg analytics"` for the database named `analytics`.

### `pg.Pool.ConnConfig`

```go
func (p *Pool) ConnConfig() *pgx.ConnConfig
```

ConnConfig is a copy of the configuration the pool connects with (host, user, the settings of `Options`), for a connection made apart from the pool, such as the one that `LISTEN`s (`pgx.ConnectConfig(ctx, pool.ConnConfig())`). It carries the password: do not log it. It is nil for a Pool whose URL could not be read.

### `pg.Options`

```go
type Options struct {
	MaxConns                 int32
	AcquireTimeout           time.Duration
	ConnectTimeout           time.Duration
	StatementTimeout         time.Duration
	IdleInTransactionTimeout time.Duration
	SlowQuery                time.Duration
	Log                      *slog.Logger
	Observers                []Observer
	Database                 *Database
	DisableReadiness         bool
}
```

Options are the limits of the [`Pool`](#pgpool) `Open` makes and what it reports of its statements. `MaxConns` is the most connections; 0 is **10**, or the URL's `pool_max_conns` when it gives one: a fixed number, since the number of CPUs is the node's in a container and many replicas of it ask the database for more connections than it has, so give the share of `max_connections` this app and each replica may use (`Check` logs at Warn when `MaxConns` alone is over it). `AcquireTimeout` bounds the wait for a free connection when all are in use; 0 is 5 seconds, negative none; a wait that ends is [`ErrBusy`](#pgerrbusy), a 503. `ConnectTimeout` bounds opening one connection; 0 is 5 seconds. `StatementTimeout` is the server's `statement_timeout`; 0 is 30 seconds, negative is none. `IdleInTransactionTimeout` is the server's `idle_in_transaction_session_timeout`; 0 is 60 seconds, negative is none. A setting the URL gives (`?statement_timeout=1000&connect_timeout=2&pool_max_conns=20`) is kept where its Option is zero; an Option that is set wins. The two timeouts are sent as startup parameters on every connection (negative sends `0`), which a connection pooler such as PgBouncer refuses unless told to ignore them. Behind a pooler in transaction mode the URL also needs `default_query_exec_mode=cache_describe` (or PgBouncer 1.21 and later with `max_prepared_statements`), never `exec`, in which a struct written to `jsonb` and a load by `uuid` fail; not run through a real PgBouncer. See [Behind a connection pooler](../guide/database.md#behind-a-connection-pooler).

- **`SlowQuery`** is how long a statement may take before the pool logs it at Warn; 0 is 500 milliseconds, negative none. The line is written on the logger of the request (`bites.Logger` of the statement's context, so it carries `request_id` and the route) with `where` (the declaration), `verb`, `duration`, `rows`, `args` (how many), `threshold`, the `sqlstate` of an error and never its text, and never an argument. A statement not declared with `pg` says so in the line.
- **`Log`** is the logger the lines go to. Nil writes the slow statements on the request's logger and nothing else. A logger given here receives the slow statements and also every statement as a Debug line, which its handler shows or drops; Debug lines are written only to a logger given here, because asking the request's logger whether Debug is on would cost an allocation for each statement.
- **`Database`** is the database the pool reaches, the [`Database`](#pgdatabase) a declaration's `pg.On` names; nil is the default. See [A second database](../guide/database.md#a-second-database).
- **`DisableReadiness`** opts the pool (and its [`Secondary`](#pgpoolsecondary)) out of gating `/readyz`: when true, `Ready` always returns true for a non-nil pool instead of waiting for `Check` or flipping false on `Close`, while `Check`, `Migrate`, `Close` and every pool limit and timeout still run as usual. The zero value (false) keeps `/readyz` gated on the pool. Use it in HA topologies where multiple nodes share one Postgres behind a floating IP or keepalived health probe on `/readyz`.
- **`Observers`** are told of every statement (see [`pg.Observer`](#pgobserver)), in the order given, after the logging above, which they do not replace: for metrics, OpenTelemetry spans ([`otelpg.Statements`](./otelpg.md#otelpgstatements)) or a log of the application's own. `Open` panics for a nil one, naming its index ([ADR 0116](../adr/0116-statements-and-job-attempts-are-spans-of-a-module-of-their-own-and-the-pools-log-stays.md)).

With `SlowQuery` negative, no `Log` and no `Observers`, no tracer is installed and nothing is paid. Reporting costs one allocation for each statement, the same with the log alone, with `Observers` alone or with both, since they are joined into one function at `Open` ([ADR 0099](../adr/0099-sql-is-declared-at-package-level-checked-against-the-database-and-read-into-structs-by-name.md)).

### `pg.Event`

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

Event is one statement that ran, as an Observer sees it. `Where` is the declaration, as every error of it begins (`users.go:12 pg.NewQuery[app.User]`, `users.go:20 pg.NewTable[app.User]("users").Insert`), and is empty for a statement not declared with this package (a raw `db.Query`). `Verb` is the first word of the SQL in upper case. `Duration` is from sending the statement to its last row read or its answer. `Rows` is the rows read or changed, 0 when it failed. `Args` is how many arguments the call gave: the arguments themselves are never in an Event, since they may be a password or an email. `Err` is the error as the driver gave it, before pg translates it, and can quote a value of the row (Postgres's detail of a unique violation does), so an Observer that writes it to a log writes what it has chosen to.

### `pg.Observer`

```go
type Observer func(ctx context.Context, e Event)
```

Observer is told of each statement after it ran, on the goroutine that ran it, with the context the statement was given (so `bites.Logger(ctx)` names the request). It must be quick, safe for concurrent use, and must not run statements through the DB it observes. BEGIN, COMMIT, ROLLBACK and the savepoints of `pg.WithTx` are not told of, so the count of statements is the count the code wrote.

### `pg.Observe`

```go
func Observe(db DB, fn Observer) DB
```

Observe returns a DB that runs every statement on `db` and tells `fn` of each after it ran, for a test (`pgtest.Statements` is built on it) and for an application that observes one handler's statements:

```go
db := pg.Observe(pool, func(ctx context.Context, e pg.Event) { metrics.Observe(e.Where, e.Duration) })
```

A transaction begun on the result, a `pg.WithTx` on it and the savepoints in it are observed too, and the result is a `pgx.Tx` exactly when `db` is one, so `pg.WithTx` and the refusal of a row lock outside a transaction treat it as `db`. A copy, a batch or a prepared statement made with the `pgx.Tx` it gives is not observed: declare the statement. It costs a call of `fn` and one allocation for a query. The pool `Open` makes already reports to its `Options.Observers` and its log, so wrapping that pool for the same purpose reports each statement twice. It panics, naming the line, for a nil `db` or `fn`.

### `pg.Seed`

```go
func Seed(ctx context.Context, db DB, seeds ...SeedFunc) error
```

Seed runs the seeds in the order given, all in one transaction (a savepoint when `db` is one), so a seed that fails leaves none of them applied and the error names the seed by its function: `seed 2 of 2 (main.seedAdmin) failed, and none of them was applied`. It is the one way to load the data a development database or a test starts from, and it is a function the application calls, from a main of its own (`cmd/seed`) that a production image does not build, or behind a flag of its main: bites has no notion of an environment, so nothing here knows it is run against production, and what protects a call by mistake is that a seed is safe to run again, which `pgtest.CheckSeed` holds. Run it after the migrations. It returns an error, without running anything, for a nil `db`, no seed and a nil seed.

### `pg.SeedFunc`

```go
type SeedFunc func(ctx context.Context, tx DB) error
```

SeedFunc is one seed: a function that writes rows through declared statements, tables and factories, in the transaction `Seed` gives it. It must be safe to run again, which its statements make so: `INSERT ... ON CONFLICT DO NOTHING`, or a lookup before the insert.

### `pg.NewFactory`

```go
func NewFactory[T any](table *Table[T], build func(n int) T) *Factory[T]
```

NewFactory declares the rows of `table` that `build` makes, at package level in the test or seed file that uses it:

```go
var userFactory = pg.NewFactory(users, func(n int) User {
	return User{Email: fmt.Sprintf("user%d@example.test", n)}
})

u, err := userFactory.Insert(ctx, db)                                              // the defaults
grown, err := userFactory.Insert(ctx, db, func(u *User) { u.Age = bites.Some(30) }) // one field changed
```

`build` is given `n`, which is 1 for the first row the factory makes and one more for each next (an atomic counter, so safe from many goroutines), and writes each unique column from it. It leaves a field tagged `default` at its zero value, so the column's default applies. A row of another table that this row refers to is made first and given by an override (`func(o *Order) { o.UserID = u.ID }`), which keeps each factory about one table and inserts nothing that was not asked for. It panics, naming the line, for a nil table or `build`.

### `pg.Factory`

```go
type Factory[T any] struct { /* unexported */ }
```

Factory makes valid rows of `T` for a test or a seed, made by [`pg.NewFactory`](#pgnewfactory). Its zero value is not usable. It is safe for concurrent use.

### `pg.Factory.Make`

```go
func (f *Factory[T]) Make(overrides ...func(*T)) T
```

Make returns a new row of the factory's defaults with each override applied in order, without touching the database. It panics, naming the factory and the position, for a nil override.

### `pg.Factory.Insert`

```go
func (f *Factory[T]) Insert(ctx context.Context, db DB, overrides ...func(*T)) (T, error)
```

Insert is `Make` followed by the table's [`Insert`](#pgtableinsert), so a field tagged `default` is left to the database, and returns the row as stored. A broken constraint is the table's `*ConstraintError`: a unique column the build wrote the same twice is a `KindUnique`.

### `pgtest.Open`

```go
func Open(t testing.TB) *pg.Pool
```

Open, in `github.com/nevindra/bites/modules/pg/pgtest`, makes a pool on a schema of its own in the database `BITES_PG_URL` names, and drops the schema with everything in it when the test ends, so tests that each `Open` run side by side and never meet one another's tables. The pool reaches the schema through its `search_path`, so statements name their tables unqualified as the application's do. The path holds the test's schema alone, so a table the test did not make is an error and never a table of the same name that another run left in `public`; `public` is added only when an extension is installed there, for its types and functions. It has no tables: give it the app's with [`pgtest.Migrate`](#pgtestmigrate). The test is skipped, saying how to run it (`BITES_PG_URL names no Postgres, so this test that needs one is skipped; for example BITES_PG_URL=postgres://...`), when the variable is not set (a failure when `CI` is set), and fails when the database cannot be reached. It holds no connection of its own while the test runs, and connects again to drop the schema. It does not run the declaration check, since a fresh schema has no tables yet: `pgtest.Check` does, after `Migrate`.

### `pgtest.OpenDatabase`

```go
func OpenDatabase(t testing.TB, db *pg.Database) *pg.Pool
```

OpenDatabase is [`pgtest.Open`](#pgtestopen) for the pool of a database other than the default: the pool has `Options.Database` set to `db`, so `pgtest.Check` on it prepares the declarations bound to `db` with [`pg.On`](#pgon) and a declaration of another database run on it is an error. Each call makes a schema of its own, which stands in for the second database. A nil `db` is the default database, which is what `Open` makes. A pool of pgtest is not counted when `Pool.Check` refuses two pools for one database.

### `pgtest.Migrate`

```go
func Migrate(t testing.TB, db pg.DB, sets ...migrate.Set) 
```

Migrate runs the migration sets on db and fails the test with the error of the one that does not apply, naming its set and version (`pg/migrate: set "app" version 2 failed and was rolled back ...`). It is what the app does at start for the sets given to `app.Manage`, so a test sees the tables the app has: `pgtest.Migrate(t, pool, migrate.FS("app", migrations, "migrations"))`, where `migrate` is the core's package `github.com/nevindra/bites/migrate`.

### `pgtest.Begin`

```go
func Begin(t testing.TB, db pg.DB) pg.DB
```

Begin, in `github.com/nevindra/bites/modules/pg/pgtest`, begins a transaction on db and rolls it back when the test ends, so what the test writes is seen by the test alone and never kept; tests that each `Begin` run with `t.Parallel` on one database. The code under test gets it as its `pg.DB`: its `pg.WithTx` makes a savepoint and its row locks are allowed. A statement that fails outside a `pg.WithTx` aborts the whole transaction, as in Postgres, so a test that goes on after an expected failure runs that statement inside `pg.WithTx`. A db that cannot begin fails the test.

### `pgtest.Check`

```go
func Check(t testing.TB, db pg.DB)
```

Check prepares every declaration linked into the test binary against the database db reaches (the pool of `pgtest.Open` after `Migrate`, or the transaction of `Begin`) and fails the test with the list of those that do not fit, each with the line that declared it: the check [`Pool.Check`](#pgpoolcheck) makes at the start of the app, in a test. A table whose id is `GENERATED ALWAYS AS IDENTITY` passes with the field tagged `db:",default"`, which `Insert` leaves out while it is zero: the check prepares the insert with `OVERRIDING SYSTEM VALUE`, since it prepares it with every field. A `GENERATED ALWAYS AS IDENTITY` column whose field is not tagged `db:",default"` is refused, since `Insert` would write it and Postgres would refuse the row: `the column "id" of ledger is GENERATED ALWAYS AS IDENTITY, which refuses a value, and LedgerRow.ID is not tagged default, so Insert would write it and Postgres would refuse the row: tag the field db:",default"`. Then it runs [`pg.CheckIndexes`](#pgcheckindexes) and fails the test with each Feed whose order no index serves, and the `CREATE INDEX` to add. One test per package that declares statements, or one for the app whose test binary imports them all, is enough.

### `pgtest.Exists`

```go
func Exists[T any](t testing.TB, db pg.DB, q *pg.Query[T], args ...any)
```

Exists fails the test unless the declared query finds at least one row for `args`. The query is declared in the test file at package level, so `pgtest.Check` holds it to the database like any other: `pgtest.Exists(t, db, userByEmail, "ana@example.test")`. The failure says how many arguments there were and never their values.

### `pgtest.Missing`

```go
func Missing[T any](t testing.TB, db pg.DB, q *pg.Query[T], args ...any)
```

Missing fails the test if the declared query finds a row for `args`, saying how many it found.

### `pgtest.Rows`

```go
func Rows[T any](t testing.TB, db pg.DB, q *pg.Query[T], want int, args ...any)
```

Rows fails the test unless the declared query finds exactly `want` rows for `args`, saying how many it found. A query of one `count(*)` column is read with `One` as usual; Rows counts the rows a query returns.

### `pgtest.Insert`

```go
func Insert[T any](t testing.TB, db pg.DB, f *pg.Factory[T], overrides ...func(*T)) T
```

Insert inserts a row of the factory with the overrides applied and returns it as stored; an error fails the test with it. It is [`Factory.Insert`](#pgfactoryinsert) for a test, which would otherwise write the check of the error each time.

### `pgtest.Statements`

```go
func Statements(t testing.TB, db pg.DB, want int, fn func(db pg.DB))
```

Statements runs `fn` with a DB that counts the statements run through it, and fails the test unless they are `want`, listing each declaration that ran, how many times and the time it took:

```text
pgtest.Statements: 11 statements ran, want 2
	1 x orders.go:14 pg.NewQuery[app.Order] (1.2ms in all)
	10 x users.go:12 pg.NewQuery[app.User] (4.8ms in all)
```

It is the guard against a list that asks the database once for each row it shows. A test gives the DB to the handler it builds, so the count is the request's: `pgtest.Statements(t, db, 2, func(db pg.DB) { bitetest.New(t, newApp(&Orders{db: db})).Get("/orders").Expect(200) })`. The count is of statements through the DB `fn` was given, including those of a transaction begun on it; the savepoints `pg.WithTx` makes are not counted, and a statement run through another DB is not. `fn` may run requests concurrently.

### `pgtest.CheckSeed`

```go
func CheckSeed(t testing.TB, db pg.DB, seeds ...pg.SeedFunc)
```

CheckSeed holds seeds to the rule that makes them safe to run on a database that already has their rows: it runs them twice in a transaction rolled back when the test ends, and fails when the second run fails or any table of the current schema has more rows after it, naming the table and both counts, with the advice to write each insert `ON CONFLICT DO NOTHING` or to look first. It counts the rows of every table of the schema and not their values, so a seed that rewrites a row differently each run is not seen. Run it on a database the migrations made: `func TestTheSeedsAreSafeToRunAgain(t *testing.T) { pgtest.CheckSeed(t, pool, seedPlans, seedAdmin) }`.

### `pg.KindUnique`, `pg.KindExclusion`, `pg.KindForeignKey`, `pg.KindReferenced`, `pg.KindNotNull`, `pg.KindCheck`

```go
const (
	KindUnique     ConstraintKind = "unique"
	KindExclusion  ConstraintKind = "exclusion"
	KindForeignKey ConstraintKind = "foreign_key"
	KindReferenced ConstraintKind = "referenced"
	KindNotNull    ConstraintKind = "not_null"
	KindCheck      ConstraintKind = "check"
)
```

The kinds of a [`ConstraintError`](#pgconstrainterror), by SQLSTATE and by what the constraint is on (never by the text of Postgres's message, which `lc_messages` changes).

| Kind | SQLSTATE | Answer |
|---|---|---|
| `KindUnique` | 23505 | 409 |
| `KindExclusion` | 23P01 | 409 |
| `KindForeignKey` | 23503 on an insert or update of the referring row: it refers to a row that does not exist | 422 |
| `KindReferenced` | 23503 on a delete or update of the referred row: other rows still refer to it | 409 |
| `KindNotNull` | 23502 | 500, since the code sent it |
| `KindCheck` | 23514 | 500, since the code sent it; a rule a client can break is validated in the Input first |

### `pg.ConstraintError.Error`, `pg.ConstraintError.Unwrap`

```go
func (e *ConstraintError) Error() string
func (e *ConstraintError) Unwrap() []error
```

`Error` names the declaration, the kind, the constraint, the table and the columns, then Postgres's message: `pg: <where>: <kind> violation of <constraint> on <table> (<columns>): <message>`. `Unwrap` gives the error of Postgres and, for a kind a client caused, the status error the answer is made from, so `errors.As` finds a `*pgconn.PgError` and a `*bites.StatusError` through it.

### `pg.ReadCommitted`, `pg.RepeatableRead`, `pg.Serializable`

```go
const (
	ReadCommitted  Isolation = "read committed"
	RepeatableRead Isolation = "repeatable read"
	Serializable   Isolation = "serializable"
)
```

The isolation levels of Postgres, the values of [`Isolation`](#pgisolation) a `TxOptions` can name. The zero `Isolation` is the database's default, read committed unless the server is set otherwise.

### `pg.Pool.Exec`, `pg.Pool.Query`, `pg.Pool.QueryRow`, `pg.Pool.Begin`, `pg.Pool.BeginTx`

```go
func (p *Pool) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
func (p *Pool) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
func (p *Pool) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
func (p *Pool) Begin(ctx context.Context) (pgx.Tx, error)
func (p *Pool) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error)
```

The methods that make a [`Pool`](#pgpool) a [`DB`](#pgdb). `Exec`, `Query` and `QueryRow` take the SQL as a string, so they skip `Check` and the translation of errors that the declarations give: they are for the modules of the core, a migration and a program that has no declaration to make, never for a handler. `Begin` starts a transaction on a connection of the pool, and `BeginTx` one with the isolation level and access mode of `opts`; [`pg.WithTx`](#pgwithtx) calls it.

### `pg.Sort.Values`

```go
func (Sort[P]) Values() []Sort[P]
```

Values are the sorts `P` allows, each column ascending then descending, in the order the columns are listed: what the core reads as the enum of a `Sort` field. The slice is new on each call.
