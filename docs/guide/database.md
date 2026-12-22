# Using the database

**Read and write Postgres from handlers with the `pg` module: SQL declared once and checked against the database at start, rows read into structs by name, transactions, 404, 409 and 422 answers, and pages.**

**Reference:** [`pg`](../reference/pg.md) · **Design:** [Database](../design/database.md)

`github.com/nevindra/bites/modules/pg` is a module of its own on pgx v5. An application that does not use it neither downloads nor links it. Make your tables with [Migrating the database](./migrations.md) first.

```sh
go get github.com/nevindra/bites/modules/pg
```

## Opening the pool

Open the pool in `main` and give it to `app.Manage` first, before everything that uses it, with the migrations it applies. The app then migrates, checks every statement against the database, serves, and closes the pool last.

<!-- compiles-with: type Config struct{ DatabaseURL bites.Secret }; var migrations migrate.Set; type Orders struct{ db pg.DB }; type Notes struct{ db pg.DB }; type NewUser struct{ Email, Name string } -->
<!-- compiles: decls(main) -->
```go
func main() {
	cfg, err := config.Load[Config](config.Process())
	if err != nil {
		log.Fatal(err)
	}
	db := pg.Open(cfg.DatabaseURL, pg.Options{}) // cfg.DatabaseURL is a bites.Secret
	app := bites.New()
	app.Manage(db, migrations) // the pool is the Migrator; see Migrating the database
	users := &Users{db: db}
	app.Public().Get("/users/{id}", users.Get)
	stop, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := app.ListenAndServe(stop, ":8080"); err != nil {
		log.Fatal(err) // a database that is down, a migration that fails or a statement that does not fit stops here, naming it
	}
}
```

The zero `pg.Options` sets these timeouts. A setting in the URL is kept.

| Timeout | Default |
|---|---|
| Connect | **5 s** |
| Statement | **30 s** |
| Idle in transaction | **60 s** |
| Wait for a free connection | **5 s**, then a 503 (`pg.ErrBusy`) |

The pool has **10** connections. Set `MaxConns` to the share of Postgres's `max_connections` that this app and each of its replicas may use.

`pg.Open` connects to nothing and returns no error. The pool's `Check`, which the app runs after the migrations, connects. It refuses the start when:

- the database is down;
- the URL is not a Postgres connection string;
- a declared statement does not fit the schema. One error lists each, with its line.

`/readyz` is 503 until that check has passed. Once it passes, `Ready` reads an in-memory flag with no I/O until `Close`, so a brief database failover does not turn `/readyz` to 503. Two mistakes panic at `pg.Open`, naming its line: a negative `MaxConns` and a nil Observer in `Options.Observers`.

Set `Options.DisableReadiness: true` to opt the pool (and its `Secondary`) out of `/readyz` while keeping `Check`, `Migrate`, `Close` and every pool limit. Use it in HA topologies where multiple nodes share one Postgres behind a probe on `/readyz`.

### Behind a connection pooler

The pool sends `statement_timeout` and `idle_in_transaction_session_timeout` as startup parameters on every connection. PgBouncer refuses a startup parameter it does not know, so the first `Check` fails with `unsupported startup parameter`, and the error says what to change.

- List both in the pooler: `ignore_startup_parameters = statement_timeout,idle_in_transaction_session_timeout`.
- Set the timeouts on the role instead: `ALTER ROLE app SET statement_timeout = '30s'`.
- In transaction pooling mode, append `?default_query_exec_mode=cache_describe` to the URL. It keeps no prepared statement on the server.
- PgBouncer 1.21 and later with `max_prepared_statements` set keeps them, so the URL needs nothing.
- Do not use `exec` or `simple_protocol`: a struct written to `jsonb` and a load by `uuid` then fail.
- Run the migrations on the database's own address (`pg/migrate.Run` in a job), not the pooler's: a migration takes an advisory lock that belongs to one session.

These settings come from the poolers' documentation and pgx's. `cache_describe` is tested against Postgres, not through a real PgBouncer.

**Raw SQL.** `pg.DB` also has `Exec`, `Query` and `QueryRow`, which take SQL at the call. They are for modules, migration tools and test fixtures. A handler declares its statement, as below: a statement written at the call is not checked at start, is not read into a struct by name, and its 23505 is a 500 and not a 409.

## Declaring a statement

Every statement is a package-level variable. The pool's `Check` prepares it before the first request, and Postgres itself says when a table or column is misspelled.

<!-- compiles: decls -->
```go
type User struct {
	ID        int64 `db:",default"`
	Email     string
	Name      string
	Age       bites.Opt[int] // NULL is absent
	CreatedAt time.Time      `db:",default"`
}

var (
	findUser   = pg.NewQuery[User](`SELECT id, email, name, age, created_at FROM users WHERE id = $1`)
	countUsers = pg.NewQuery[int64](`SELECT count(*) FROM users`)
	deleteUser = pg.NewStatement(`DELETE FROM users WHERE id = $1`)
	users      = pg.NewTable[User]("users")
)
```

**List the columns** and do not write `SELECT *`. During a rolling deploy, a new column fails every old instance, whose `T` has no field for it. A changed column type can also fail the first statement of each old connection, once.

A column fills the field whose snake_case name it is: `CreatedAt` is `created_at`. A `db` tag names another column (`` `db:"mail"` ``), and `db:"-"` leaves a field out. `NewQuery[int64]` reads a statement of one column.

`bites.Date` and any struct implementing `encoding.TextUnmarshaler` and `encoding.TextMarshaler` (not natively handled by pgx) are read and written through their text methods, including as `bites.Opt` or pointer fields.

These are errors that name the line, the column and the field, never a silent zero:

- a column with no field;
- a field with no column;
- a NULL in a field that is not an `Opt`.

**A nullable column** needs a field that takes NULL. The start refuses one read into a plain field. To fix it, do one of these:

- make the field a `bites.Opt` or a pointer;
- select `coalesce(age, 0) AS age`;
- add `age IS NOT NULL` to the `WHERE`, or make the column `NOT NULL`.

A condition that names the column passes, such as `WHERE email = $1`. An optional filter does not: `($1::text IS NULL OR email = $1)` lets every NULL through.

### Asking what a statement answers

Ask the database before you declare a statement. The application `bites new` writes has a `describe` command, `go run . describe 'SELECT ...'`, which prints the answer as JSON. `bites mcp` gives it to an agent as the `sql_describe` tool.

Both prepare the statement without running it. They give its columns with their Go types, its parameters and a struct that reads its rows. For `SELECT o.id, o.total, o.created_at, u.name FROM orders o LEFT JOIN users u ON u.id = o.user_id WHERE o.id = $1` the tool answers:

```text
Columns:
  id  bigint  go bites.Opt[int64]  null unknown  from public.orders.id
  total  bigint  go bites.Opt[int64]  null unknown  from public.orders.total
  created_at  timestamp with time zone  go bites.Opt[time.Time]  null unknown  from public.orders.created_at
  name  text  go bites.Opt[string]  null unknown  from public.users.name
Parameters:
  $1  bigint
Note: the column "id" may or may not be NULL (the SQL has an outer join, after which a NOT NULL column is NULL where no row joined), so its field is a bites.Opt; make it int64 if it never is
Note: ... the same for total, created_at and name
Row type (rename Row):
type Row struct {
	ID        bites.Opt[int64]
	Total     bites.Opt[int64]
	CreatedAt bites.Opt[time.Time]
	Name      bites.Opt[string]
}
```

Paste the struct as the row type. Make plain the fields the notes allow: here the order's own columns, since the order is the left side of the join. Declare `pg.NewQuery[Order]` with the same SQL and the pool's `Check` finds nothing to refuse.

A misspelled table or column comes back in Postgres's words, with its hint:

```text
Postgres refuses the statement: column "totl" does not exist (SQLSTATE 42703); Perhaps you meant to reference the column "orders.total".
```

Postgres does not say which side of a join a column is on. So the null answer is "unknown" for:

- every column after a `LEFT JOIN`;
- a column grouped by `ROLLUP`, `CUBE` or `GROUPING SETS`;
- a column of a view or of an expression.

Without a join, a table's `NOT NULL` column is a plain field. Without the generated application, `pg.Describe(ctx, db, sql)` returns the same [`Description`](../reference/pg.md#pgdescription).

## Reading

A handler holds a `pg.DB` and calls the declaration:

<!-- compiles: decls -->
```go
type Users struct{ db pg.DB }

func (h *Users) Get(ctx context.Context, in struct {
	ID int64 `path:"id"`
}) (User, error) {
	return findUser.One(ctx, h.db, in.ID)
}
```

- `One` with no row returns an error where `errors.Is(err, pg.ErrNotFound)` holds. It answers a 404 with the detail `not found`. The SQL goes to the log, not the client.
- For your own words, answer `bites.NotFound("no such user")` when `errors.Is(err, pg.ErrNotFound)`.
- `One` with two rows is an error, not the first row.
- `All` with no row is an empty slice.

### Loading the resource a path names

Load it in one call, with the owner in the `WHERE`. There is no route model binding. A Provider of a route cannot read the path, though [a Router's Provider](./policies.md#an-object-in-the-path) reads the wildcards of its prefix. The line a binding would save is the one that says whose row it is.

A row of another user is the same 404 as a row that does not exist, so the answer does not say that it exists.

<!-- compiles: decls -->
```go
var findNote = pg.NewQuery[Note](`SELECT id, title, created_at, updated_at FROM notes WHERE id = $1 AND user_id = $2`)

func (h *Notes) Get(ctx context.Context, in struct {
	ID   int64 `path:"id"`
	User User
}) (Note, error) {
	return findNote.One(ctx, h.db, in.ID, in.User.ID) // none, or another user's: a 404
}
```

A handler that loads the row and then changes it does both in [`pg.WithTx`](#transactions), reading it `FOR UPDATE`. A `DELETE` or an `UPDATE` by the key and the owner is one `ExecOne`, whose no row is the same 404.

### Optional filters

An optional filter is part of the declared SQL. A `bites.Opt` argument is NULL when absent.

<!-- compiles: decls -->
```go
type Order struct {
	ID        int64
	UserID    int64
	Status    string
	Total     int64
	CreatedAt time.Time
}

var ordersByStatus = pg.NewQuery[Order](`SELECT id, user_id, status, total, created_at FROM orders
	WHERE user_id = $1 AND ($2::text IS NULL OR status = $2) ORDER BY id`)

func (h *Orders) ListByStatus(ctx context.Context, in struct {
	UserID int64             `path:"user_id"`
	Status bites.Opt[string] `query:"status"`
}) ([]Order, error) {
	return ordersByStatus.All(ctx, h.db, in.UserID, in.Status)
}
```

A statement whose text you build at run time cannot be declared and is checked by nothing. Keep the variation in the SQL as above.

## Writing

Insert and update from the struct, through its declared table:

<!-- compiles: decls -->
```go
func (h *Users) Create(ctx context.Context, in struct{ Body NewUser }) (bites.Created[User], error) {
	u, err := users.Insert(ctx, h.db, User{Email: in.Body.Email, Name: in.Body.Name})
	return bites.Created[User]{Body: u}, err
}
```

`Insert` returns the row as stored, with the key and the defaults. A field tagged `` `db:",default"` `` is left out while it is zero, so `ID` comes from the `bigserial` and `CreatedAt` from `DEFAULT now()`. Set it and it is written.

`Update` writes every field but the key to the row the key finds. The key is the field `ID`, or the fields tagged `` `db:",key"` ``. For a non-`id` primary key generated by the database (an identity or default column), combine both options as `` `db:",key,default"` ``. It leaves a zero `default` field as stored and is `ErrNotFound` when no row has the key. To change only some columns, declare the `UPDATE` with `NewQuery` or `NewStatement`.

### `updated_at`

The database sets `updated_at`, and the field says so with `` `db:",updated"` ``. `Insert` and `Update` never write it, whatever it holds, and read it back. The column's `DEFAULT now()` sets it on an insert, and a trigger sets it on every update, so a declared `UPDATE` sets it too.

The pool's `Check` refuses the tag until the migration has both. Its message gives this SQL:

```sql
CREATE TABLE notes (
	id         bigserial   PRIMARY KEY,
	title      text        NOT NULL,
	created_at timestamptz NOT NULL DEFAULT now(),
	updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE FUNCTION set_updated_at() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN NEW.updated_at := now(); RETURN NEW; END $$;
CREATE TRIGGER notes_updated_at BEFORE UPDATE ON notes FOR EACH ROW EXECUTE FUNCTION set_updated_at();
```

<!-- compiles: decls -->
```go
type Note struct {
	ID        int64 `db:",default"`
	Title     string
	CreatedAt time.Time `db:",default"`
	UpdatedAt time.Time `db:",updated"`
}
```

Make the function once, in the first migration that needs it. Every table with an `updated_at` gets its own `CREATE TRIGGER`. `now()` is the time the transaction began, so two writes in one `pg.WithTx` share it.

### The last write wins

`Update` writes every column but the key. A row read, changed and written back undoes what another request wrote to it in between, and nothing fails.

When the new value depends on the old one (a balance, a counter, a status that may only move forward), read the row with `SELECT ... FOR UPDATE` inside `pg.WithTx` and update through that transaction, as the example under [Transactions](#transactions) does. A row that only one request writes at a time needs nothing more.

### Deleting

`Delete` removes the row of a key and is `ErrNotFound` when none was there. A handler that returns its error answers a second `DELETE` of the same row with a 404.

<!-- compiles: decls -->
```go
func (h *Users) Remove(ctx context.Context, in struct {
	ID int64 `path:"id"`
}) (bites.NoContent, error) {
	return bites.NoContent{}, users.Delete(ctx, h.db, in.ID)
}
```

- A row that others still refer to is a `ConstraintError`, answered 409.
- A delete by anything but the key is a `NewStatement`.
- There is no `Upsert`. Whether a conflict does nothing, replaces every column or some, and on which constraint, is not one shape. Write the `INSERT ... ON CONFLICT` as a declared statement and `Check` prepares it.

### Duplicates and missing references

A duplicate is a 409 and a missing referred row is a 422. Each is a problem+json that names the constraint and its columns, never the values:

```json
{"title":"Conflict","status":409,"detail":"a record with these values already exists","constraint":"users_email_key","columns":["email"]}
```

A NUL character in a value, or a text longer than its column, is a 400 too. Validate the length in the Input, so the 400 names the field.

State both on the routes that write, so the API document describes them. Keep the options in a variable for a group of routes:

<!-- compiles-with: var createUser func(context.Context, struct{ Body NewUser }) (bites.Created[User], error) -->
<!-- compiles: body -->
```go
writes := []bites.RouteOption{bites.ErrorStatus[pg.Violation](409), bites.ErrorStatus[pg.Violation](422)}
app.Public().Post("/api/users", createUser, writes...)
```

To answer a field's location instead, find the constraint you know:

<!-- compiles-with: var h *Users; var user User -->
<!-- compiles: body returns (bites.Created[User], error) -->
```go
u, err := users.Insert(ctx, h.db, user)
var ce *pg.ConstraintError
if errors.As(err, &ce) && ce.Constraint == "users_email_key" {
	return bites.Created[User]{}, bites.InvalidAt("body.email", "is already registered")
}
```

A NOT NULL or CHECK violation is a 500 logged with the constraint. The code sent what the schema refuses, so validate that rule in the Input.

## Transactions

Run statements that must happen together in `pg.WithTx`, through the `tx` it gives:

<!-- compiles-with(lock): type Account struct{ ID, Balance int64 }; var accounts *pg.Table[Account]; var in struct { ID int64; Body struct{ Amount int64 } } -->
<!-- compiles: body(lock) -->
```go
var lockAccount = pg.NewQuery[Account](`SELECT id, balance FROM accounts WHERE id = $1 FOR UPDATE`)

err := pg.WithTx(ctx, h.db, pg.TxOptions{}, func(tx pg.Tx) error {
	acct, err := lockAccount.One(ctx, tx, in.ID)
	if err != nil {
		return err
	}
	acct.Balance -= in.Body.Amount
	_, err = accounts.Update(ctx, tx, acct)
	return err
})
```

- It commits when the function returns nil.
- It rolls back when the function returns an error or panics, with a context a leaving client does not cancel.
- Return every statement's error: a transaction whose statement failed cannot commit.
- Inside another transaction it is a savepoint.
- `pg.TxOptions{Isolation: pg.Serializable, ReadOnly: true}` sets the level and the access.

A row lock outside a transaction is refused, since the lock would end with the statement:

```text
the SQL takes a row lock (FOR UPDATE) ... run it inside pg.WithTx
```

A serialization failure, a deadlock and a `NOWAIT` lock that was taken are `pg.ErrContention`. They answer 503 with `Retry-After: 1`. `pg.WithTx` does not run your function again, because it cannot see what else the function did. Loop on `errors.Is(err, pg.ErrContention)` yourself when the function only touches the database.

## Pages

### A Feed

A list a client scrolls is a Feed, read after a cursor in an order whose last column is unique:

<!-- compiles: decls -->
```go
var ordersOf = pg.NewFeed[Order](`SELECT id, user_id, status, total, created_at FROM orders WHERE user_id = $1`,
	pg.Desc("created_at", "id"))

func (h *Orders) List(ctx context.Context, in struct {
	UserID       int64 `path:"user_id"`
	pg.FeedQuery       // ?after=<cursor>&limit=50
}) (pg.FeedPage[Order], error) {
	return ordersOf.Fetch(ctx, h.db, in.FeedQuery, in.UserID)
}
```

The answer is `{"items": [...], "next": "..."}`. The client sends `next` back as `?after=`. The last page has no `next`.

- Write the SQL without `ORDER BY` or `LIMIT`. `NewFeed` and `NewPage` panic on either, outside parentheses.
- Order by `NOT NULL` columns. The start refuses a column the table allows to be `NULL`, unless the SQL holds `column IS NOT NULL`.
- The start refuses an expression that may be `NULL`, such as `max(at)`. Wrap it in `coalesce(...)`.
- Select an average as `coalesce(avg(x), 0)::float8 AS x`. A cursor cannot hold a `numeric` read into a `float64`.
- Give it an index that ends with the order's columns, `(user_id, created_at, id)`, and every page costs what the first does.
- `pg.FeedQuery` holds the paging parameters and their rules as tags: `limit` is 1 to 100 and **50** when absent, and `after` is a cursor. Anything else is a 400 naming `query.limit` or `query.after`, with the bounds in the API document.
- Pass the struct the request decoded. A `pg.FeedQuery{}` built by hand has no limit, and `Fetch` refuses it.
- A cursor a client changed is a 400.

`pgtest.Check` fails a Feed no index serves, with the line and the `CREATE INDEX CONCURRENTLY IF NOT EXISTS` to add in a [file that runs outside a transaction](./migrations.md#without-a-transaction). The generated `check` command lists it before a deploy. The app still starts without it.

```text
orders the rows of orders by (created_at, id) descending, and no index of orders holds those columns in that order ...
```

An index serves the order when it holds the order's columns next to each other in one direction, after any columns the `WHERE` compares with `=`. Each sort of a `NewSortedFeed` needs its own. See [`pg.CheckIndexes`](../reference/pg.md#pgcheckindexes).

### A Page

A table a person pages through by number is a Page, with the total from the same statement:

<!-- compiles-with(page): var in struct { pg.PageQuery; OrgID int64 } -->
<!-- compiles: body(page) -->
```go
var usersByName = pg.NewPage[User](`SELECT id, email, name, age, created_at FROM users WHERE org_id = $1`,
	pg.Asc("name", "id"))

page, err := usersByName.Fetch(ctx, h.db, in.PageQuery, in.OrgID) // pg.PageQuery embedded in the Input: ?offset=20&limit=50
// {"items": [...], "total": 47, "offset": 20}
```

`pg.PageQuery.Offset` stops at **10000** (`validate:"min=0,max=10000"` on its field), and a `limit` at **100**. A list deeper than that is a Feed.

## The rows each item of a list holds

Read the rows of every item of a page in one statement with `pg.NewKeyed`, never one statement per item. A loop that calls `One` or `All` for each item is the N+1: 51 statements for a page of 50, fast on a laptop and slow under load.

<!-- compiles: decls -->
```go
type Line struct {
	ID      int64
	OrderID int64
	SKU     string `db:"sku"`
	Qty     int32
}

var linesOf = pg.NewKeyed[int64, Line](`SELECT id, order_id, sku, qty FROM lines WHERE order_id = ANY($1) ORDER BY id`, "order_id")

type OrderWithLines struct {
	Order
	Lines []Line
}

func (h *Orders) ListWithLines(ctx context.Context, in struct {
	UserID int64 `path:"user_id"`
	pg.FeedQuery
}) (pg.FeedPage[OrderWithLines], error) {
	page, err := ordersOf.Fetch(ctx, h.db, in.FeedQuery, in.UserID)
	if err != nil {
		return pg.FeedPage[OrderWithLines]{}, err
	}
	ids := make([]int64, len(page.Items))
	for i, o := range page.Items {
		ids[i] = o.ID
	}
	lines, err := linesOf.Load(ctx, h.db, ids)
	if err != nil {
		return pg.FeedPage[OrderWithLines]{}, err
	}
	out := pg.FeedPage[OrderWithLines]{Items: make([]OrderWithLines, len(page.Items)), Next: page.Next}
	for i, o := range page.Items {
		out.Items[i] = OrderWithLines{Order: o, Lines: lines[o.ID]}
	}
	return out, nil
}
```

- `$1` is the keys as an array, so the `WHERE` holds the key column to them with `= ANY($1)`. The second argument of `NewKeyed` names that column.
- Every key you give is in the map, with an empty slice when it has no row. The rows of a key keep the SQL's order.
- The same declaration reads one row for each key: the author of every post is `FROM users WHERE id = ANY($1)` with key `"id"`.
- Placeholders after `$1` take the arguments after the keys: `linesOf.Load(ctx, db, ids, tenant)`.
- The pool's `Check` holds `$1` to an array of the key column's type.
- `Load` refuses more than **10000** keys. Load a page at a time.
- A row of a key you did not ask for is an error, never a row put under the wrong item.
- `pgtest.Statements(t, db, 2, ...)` holds the handler to two statements.

## Sorting and filtering a list

### Sorting

Let the client choose the order from a list you write, with `NewSortedFeed` or `NewSortedPage`. Say what may be sorted by in a type with one method, and make the `Sort` field a `pg.Sort` of it:

<!-- compiles: decls -->
```go
type UserSort struct{}

func (UserSort) SortBy() pg.SortBy {
	// "id" breaks ties; "name" and "created_at" may be sorted by
	return pg.SortBy{Unique: "id", Columns: []string{"name", "created_at"}}
}

var usersList = pg.NewSortedFeed[User, UserSort](`SELECT id, email, name, age, created_at FROM users WHERE org_id = $1`)

func (h *Users) List(ctx context.Context, in struct {
	OrgID int64             `path:"org_id"`
	Sort  pg.Sort[UserSort] `query:"sort" default:"-created_at"` // ?sort=name, ?sort=-created_at
	pg.FeedQuery
}) (pg.FeedPage[User], error) {
	return usersList.Fetch(ctx, h.db, in.Sort, in.FeedQuery, in.OrgID)
}
```

`?sort=name` is ascending and `?sort=-name` descending. Anything else, such as `?sort=password_hash`, is a 400 at `query.sort` that lists the values. The API document lists them too.

The text of the request never reaches the SQL. Each allowed sort is a Feed declared at package level, which the pool's `Check` prepares like any other. `Unique` is a column unique among the rows, such as an id. It ends every order, so rows that tie are neither skipped nor repeated.

- Give each sort an index that ends in the unique column, `(org_id, name, id)`, or each page of that sort sorts the matches. `pgtest.Check` fails a sort no index serves, with its line and the `CREATE INDEX CONCURRENTLY IF NOT EXISTS` to add.
- A column that may be NULL cannot be sorted by, as in any Feed. Select `coalesce(...)` in the SQL, and declare the field as the plain type.
- A cursor belongs to the sort that made it. A client that changes `sort` starts again from the first page, and a cursor sent with another sort is a 400.
- One column and the unique one only: `?sort=status,-created_at` is not built. List a computed column in the SQL when you need a combination.

A Page is the same, with `NewSortedPage` and `Fetch(ctx, db, sort, pageQuery, args...)`.

### Filtering

A filter needs nothing more than the declared SQL. Write each optional condition so it is true when its argument is NULL, and pass the query field's `bites.Opt` as it is. An absent `Opt` is NULL.

<!-- compiles-with(search): var in struct { OrgID int64; Status bites.Opt[string]; MinAge bites.Opt[int]; Roles bites.Opt[[]string] } -->
<!-- compiles: body(search) -->
```go
var usersFiltered = pg.NewQuery[User](`SELECT id, email, name, age, created_at FROM users
	WHERE org_id = $1
	  AND ($2::text IS NULL OR status = $2)          -- equal
	  AND ($3::int IS NULL OR age >= $3)             -- a bound
	  AND ($4::text[] IS NULL OR role = ANY($4))     -- one of a list
	ORDER BY id`)

users, err := usersFiltered.All(ctx, h.db, in.OrgID, in.Status, in.MinAge, in.Roles)
```

A `?filter[status]=x` map is read by the handler into those arguments. The map key type's `UnmarshalText` decides its allowed keys. Put the same conditions in a `NewFeed` or `NewPage` and the list pages. There is no filter language.

## Identifiers that are not a sequence

Give a row an identifier a client cannot guess and an index can append to. Make it with `bites.NewID(ctx)` or `bites.NewULID(ctx)` and keep it in a `uuid` column.

A `bigserial` in a URL (`/orders/1043`) tells a client how many orders there are and where the next one is. A random version 4 UUID hides that and scatters every insert over the primary key index.

Both generators write the time in milliseconds on the app's clock in the first 48 bits, so a row made later sorts after a row made earlier. The rest is random.

Choose by how the identifier is shown.

| | `bites.NewID(ctx)`, a `uuid.UUID` | `bites.NewULID(ctx)`, a `bites.ULID` |
|---|---|---|
| Text | `0194f5a2-7c3e-7b1d-9a4e-5c6d7e8f9a0b`, 36 characters, lower case | `01ARZ3NDEKTSV4RRFFQ69G5FAV`, 26 characters, written upper case, read in either |
| The API document | `format: uuid` | `format: ulid` with its pattern |
| Pick it when | the identifier lives in Postgres and in other systems: a partner, a gateway or a generated client that expects a UUID | a person or a URL carries it: an order number read over the phone, a short link, a file name, a QR code |
| A 400 says | `expected a UUID` | `expected a ULID: 26 characters of Crockford base32` |
| Column | `uuid` | `uuid`, the same 16 bytes, so the index is as small and as ordered |

An application whose identifiers are ULIDs still has a `uuid` column. Only what the client sees differs. The two are never accepted for each other.

```sql
CREATE TABLE comments (
	id   uuid PRIMARY KEY, -- or DEFAULT uuidv7() on Postgres 18, for a row a script inserts
	body text NOT NULL
);
```

<!-- compiles-with: type Comments struct{ db pg.DB } -->
<!-- compiles: decls -->
```go
import "uuid"

type Comment struct {
	ID   uuid.UUID // bites.ULID in the same place for a ULID
	Body string
}

var comments = pg.NewTable[Comment]("comments")

func (h *Comments) Create(ctx context.Context, in struct{ Body struct{ Body string } }) (bites.Created[Comment], error) {
	c, err := comments.Insert(ctx, h.db, Comment{ID: bites.NewID(ctx), Body: in.Body.Body})
	return bites.Created[Comment]{Body: c}, err
}
```

`pg` stores and reads both with no tag: pgx does a `uuid.UUID`, and `ULID` carries `Value` and `Scan`. A ULID over a `text` column passes the pool's `Check` and reads back, but a write stores the 36 characters of uuid text. Use a `uuid` column.

What to know:

- **`ctx` is how a test fixes the time.** `bites.NewID(ctx)` reads `bites.Now(ctx)`. Under `bitetest.NewClock()` the identifiers carry the fixed time. Three rows created in one test sort in creation order, because the counter in the identifier keeps them strictly increasing, with no sleep. Advance the clock and the next one carries the later time. A `ctx` of no app (`context.Background()`) uses the machine's clock.
- **Do not use `uuid.New()` for a key.** It is version 4, random, and scatters the index. The identifier states when the row was made to the millisecond. If that must not show, use `uuid.NewV4()` and give up the order.
- **Do not mix the app's identifiers and the database's `uuidv7()` in a list that must be ordered within one millisecond.** Each orders its own. Across them the order inside a millisecond is not creation order.
- **Order across instances is by time only.** Two instances in one millisecond interleave by the random bits. A total order across instances is a sequence the database owns.
- **A zero identifier is an unset field.** `uuid.UUID{}` and `bites.ULID{}` are never made by the generators. A client that sends one gets a 404, as for any identifier no row has.
- **One identifier per resource is a type of your own.** `bites` makes no `ID[User]`. `type UserID struct{ uuid.UUID }` registered with `bites.TextFormat[UserID]("uuid")` is read with `expected a UUID` and keeps a note's identifier out of a user's place.

## Seeding and factories

Load the data a development database starts from with `pg.Seed`, from a main of its own, after the migrations:

<!-- compiles-with(seed): var seedAdmin pg.SeedFunc; var ctx context.Context -->
<!-- compiles: decls(seed) -->
```go
// cmd/seed/main.go: the production image builds ./cmd/server and not this
var insertPlan = pg.NewStatement(`INSERT INTO plans (code, price) VALUES ($1, $2) ON CONFLICT (code) DO NOTHING`)

func seedPlans(ctx context.Context, tx pg.DB) error {
	for _, p := range []struct {
		code  string
		price int64
	}{{"free", 0}, {"pro", 900}} {
		if _, err := insertPlan.Exec(ctx, tx, p.code, p.price); err != nil {
			return err
		}
	}
	return nil
}

func main() {
	db := pg.Open(bites.NewSecret(os.Getenv("DATABASE_URL")), pg.Options{})
	defer db.Close()
	if err := pg.Seed(ctx, db, seedPlans, seedAdmin); err != nil {
		log.Fatal(err)
	}
}
```

The seeds run in order in one transaction. A seed that fails leaves none applied, and the error names the function.

Every seed must be safe to run again (`ON CONFLICT DO NOTHING`, or look first), because it will be: the next developer, the next deploy. bites has no environment, so it cannot refuse a seed in production. Keep the call in a main the production image does not build, and let a test hold the seeds to running twice:

<!-- compiles-with(seed): var pool *pg.Pool -->
<!-- compiles: decls(seed) -->
```go
func TestTheSeedsAreSafeToRunAgain(t *testing.T) { pgtest.CheckSeed(t, pool, seedPlans, seedAdmin) }
```

Reference data every environment needs, the plans themselves or the roles, belongs in a migration, which runs once. A seed is for the rest. It is Go so it can hash a password with a [`password.Hasher`](../reference/password.md).

### Factories

Build rows for a test or a seed with a factory, a function from a number to a valid row:

<!-- compiles-with(factory): var t *testing.T; var db pg.DB; var orderFactory *pg.Factory[Order] -->
<!-- compiles: body(factory) -->
```go
var userFactory = pg.NewFactory(users, func(n int) User {
	return User{Email: fmt.Sprintf("user%d@example.test", n), Name: "User " + strconv.Itoa(n)}
})

u := pgtest.Insert(t, db, userFactory) // a row of defaults, as stored
ada := pgtest.Insert(t, db, userFactory, func(u *User) { u.Name = "Ada" })
order := pgtest.Insert(t, db, orderFactory, func(o *Order) { o.UserID = u.ID }) // the parent first
```

- `n` is 1 for the first row the factory makes, then 2, so unique columns do not clash, from any goroutine.
- Leave a field tagged `default` unset and the column's default applies.
- A factory makes rows of one table. The user an order refers to is inserted on the line before and given by an override.
- `userFactory.Make(...)` builds the row without the database.
- `userFactory.Insert(ctx, db, ...)` returns the error, for a seed, where there is no test to fail.

## A second database

An app that reads a second database (an analytics replica, another server) declares a handle and binds each declaration to it.

<!-- compiles-with(analytics): type Visit struct{ ID int64; Path string }; var cfg struct{ DatabaseURL, AnalyticsURL bites.Secret } -->
<!-- compiles: decls(analytics) -->
```go
var Analytics = pg.NewDatabase("analytics")

var visits = pg.NewQuery[Visit](`SELECT id, path FROM visits`, pg.On(Analytics))

func main() {
	db := pg.Open(cfg.DatabaseURL, pg.Options{})
	analytics := pg.Open(cfg.AnalyticsURL, pg.Options{Database: Analytics})
	app := bites.New()
	app.Manage(db, analytics.Secondary(), migrations)
}
```

The pool of the default database is the app's Migrator. The second pool is given as `Secondary()`, which checks, reports ready and closes it.

A store made on the second pool keeps its tables there. Give it to `Manage` beside `Secondary()`, and the app migrates it at start:

<!-- compiles-with(second): var db, analytics *pg.Pool -->
<!-- compiles: body(second) -->
```go
import pgsession "github.com/nevindra/bites/modules/pg/session"

app.Manage(db, analytics.Secondary(), migrations, pgsession.New(analytics))
```

Your own migration set for the second database is not applied by `Manage`. Run it with `analytics.Migrate(ctx, sets...)` before the app starts.

- Each pool's `Check` prepares only the declarations of its own database.
- A declaration with no `pg.On` belongs to the default database.
- Every constructor takes `pg.On` last: `NewQuery`, `NewStatement`, `NewTable`, `NewFeed`, `NewPage`, `NewKeyed`, `NewSortedFeed` and `NewSortedPage`.

Mistakes are refused with the line that made them:

| Mistake | When |
|---|---|
| a declaration whose database has no pool | `Check`, naming the declaration and the database |
| two pools opened for one database | `Check`, naming the database |
| a declaration run on the pool of another database | the call, naming both databases |
| a store on a second pool whose `Secondary()` is not given to `Manage` | `app.Check`, naming the store |
| two `NewDatabase` of one name, `pg.On(nil)`, two `pg.On` in one call | a panic at the call |

In a test, `pgtest.OpenDatabase(t, Analytics)` makes a pool for it on a schema of its own, and `pgtest.Check` on it prepares the declarations bound to it. The `sqlite` module has the same names (`sqlite.NewDatabase`, `sqlite.On`, `Options.Database`, `Secondary`, `sqlitetest.OpenDatabase`), with one difference: a SQLite transaction does not say which pool began it, so a call in one is not held to its pool.

## Seeing the statements

A statement that takes longer than **500 ms** is a Warn line with no code of yours. The pool reports it on the request's logger, so it carries the `request_id` and the route:

```text
level=WARN msg="pg: slow statement" request_id=7f3a route="GET /orders" where="orders.go:41 pg.NewQuery[app.Order]" verb=SELECT duration=3.2s rows=18204 args=2 threshold=500ms
```

The line has the declaration, never an argument, since they may be a password or an email. For a failure it has the SQLSTATE and not its text. A statement not declared with `pg` says that the pool's `Check` cannot see it.

- Change the threshold with `Options.SlowQuery`. A negative value means none.
- To see every statement while debugging, give `Options.Log` a logger at Debug level. Each statement is a line with the same fields.
- For metrics, OpenTelemetry spans ([`modules/otelpg`](./observability.md#statements-and-jobs)) or a log of your own, give `Options.Observers`. They are told beside the log and do not replace it.
- `pg.Observe(db, fn)` wraps any `DB` with the same event, and a test counts with it:

<!-- compiles-with(counts): func newPool(*testing.T) *pg.Pool { return nil }; func newApp(*Orders) *bites.App { return nil } -->
<!-- compiles: decls(counts) -->
```go
func TestTheOrdersListAsksTheDatabaseTwice(t *testing.T) {
	db := pgtest.Begin(t, newPool(t))
	pgtest.Statements(t, db, 2, func(db pg.DB) {
		bitetest.New(t, newApp(&Orders{db: db})).Get("/orders").Expect(200)
	})
}
```

A list that asks once for each row fails with `11 statements ran, want 2` and `10 x users.go:12 pg.NewQuery[app.User]`. That is the N+1 and the line to change.

## Testing

Give each test a pool on a schema of its own and a transaction of its own, and check every declaration in one test:

<!-- compiles-with(tests): func newApp(pg.DB) *bites.App { return nil } -->
<!-- compiles: decls(tests) -->
```go
func newPool(t *testing.T) *pg.Pool {
	pool := pgtest.Open(t) // a fresh schema of BITES_PG_URL, dropped when the test ends; skipped, saying so, without it (a failure when `CI` is set)
	pgtest.Migrate(t, pool, migrations)
	return pool
}

func TestEveryStatementFitsTheDatabase(t *testing.T) { pgtest.Check(t, newPool(t)) }

func TestATakenEmailIsA409(t *testing.T) {
	t.Parallel()
	db := pgtest.Begin(t, newPool(t)) // rolled back when the test ends
	srv := bitetest.New(t, newApp(db))
	srv.Post("/api/users", NewUser{Email: "a@example.com"}).Expect(201)
	srv.Post("/api/users", NewUser{Email: "a@example.com"}).Expect(409)
}
```

- `pgtest.Check` fails with every declaration that does not fit, each with its line, so a misspelled column fails `go test` before it reaches a deploy. It is the check the pool runs at the start of the app.
- `pgtest.Open` has no tables until `pgtest.Migrate` applies the sets your app gives `Manage`. Its `search_path` is its schema alone, so a table you forgot to migrate is an error and not a table another run left in `public`.
- Tests that each `pgtest.Begin` run in parallel on one database and keep nothing. A `pg.Tx` in the code under test is a savepoint.
- A statement that fails outside a `pg.WithTx` aborts the test's transaction. A test that goes on after an expected failure runs it in `pg.WithTx`.

### Asserting with declared statements

Declare the query the assertion needs in the test file, where `pgtest.Check` holds it to the database like the rest:

<!-- compiles: body(factory) -->
```go
var userByEmail = pg.NewQuery[User](`SELECT id, email, name, age, created_at FROM users WHERE email = $1`)

pgtest.Exists(t, db, userByEmail, "ana@example.test")   // fails unless it finds a row
pgtest.Missing(t, db, userByEmail, "gone@example.test") // fails if it finds one
pgtest.Rows(t, db, userByEmail, 3, "team@example.test") // fails unless it finds exactly 3
```

The failures say how many rows there were and how many arguments, and never the values. A count of a table is a `NewQuery[int64]` read with `One`. Rows for a test come from [a factory](#seeding-and-factories), and the number of statements a request ran from `pgtest.Statements` (see [seeing the statements](#seeing-the-statements)).
