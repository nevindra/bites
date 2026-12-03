# Using the database

**Read and write Postgres from your handlers with the `pg` module: SQL you write by hand, declared once and checked against the database before the first request, rows read into your structs by name, transactions, the 404, 409 and 422 a client should get, and pages a client reads in turn.**

**Reference:** [`pg`](../reference/pg.md) · **Design:** [Database](../design/database.md)

`github.com/nevindra/bites/modules/pg` is a module of its own on pgx v5 ([ADR 0099](../adr/0099-sql-is-declared-at-package-level-checked-against-the-database-and-read-into-structs-by-name.md)), so an application that does not use it neither downloads nor links it. Make your tables with [Migrating the database](./migrations.md) first.

```sh
go get github.com/nevindra/bites/modules/pg
```

## Opening the pool

**Open the pool in `main`, check every statement against the database, and give the pool to the app as a Service so it closes at Shutdown:**

```go
pool, err := pg.Open(ctx, os.Getenv("DATABASE_URL"), pg.Options{})
if err != nil {
	log.Fatal(err)
}
if err := pgmigrate.Run(ctx, pool, appMigrations()); err != nil {
	log.Fatal(err)
}
if err := pg.Check(ctx, pool); err != nil {
	log.Fatal(err) // lists every statement that does not fit the database, with its line
}
app := bites.New()
app.Public() // every route here is public; see the policies guide for routes that are not
app.Service(pg.Service(pool))
users := &Users{db: pool}
app.Get("/users/{id}", users.Get)
```

The zero `pg.Options` has a connect timeout of 5 s, a statement timeout of 30 s and an idle-in-transaction timeout of 60 s; a setting in the URL is kept. `pg.Open` does not connect, so a database that is down when an instance starts fails its requests, not its start: `pg.Check` is where `main` waits for the database, by your choice.

## Declaring a statement

**Every statement is a package-level variable**, so `pg.Check` can prepare it before the first request and Postgres itself says when a table or column is misspelled:

```go
type User struct {
	ID        int64 `db:",default"`
	Email     string
	Name      string
	Age       bites.Opt[int] // NULL is absent
	CreatedAt time.Time `db:",default"`
}

var (
	findUser   = pg.NewQuery[User](`SELECT id, email, name, age, created_at FROM users WHERE id = $1`)
	countUsers = pg.NewQuery[int64](`SELECT count(*) FROM users`)
	deleteUser = pg.NewStatement(`DELETE FROM users WHERE id = $1`)
	users      = pg.NewTable[User]("users")
)
```

A column fills the field whose name in snake_case it is (`CreatedAt` is `created_at`); a `db` tag names another (`` `db:"mail"` ``) and `db:"-"` leaves a field out. A column with no field, a field with no column and a NULL in a field that is not an `Opt` are errors that name the line, the column and the field, never a silent zero. `NewQuery[int64]` reads a statement of one column.

## Reading

**A handler holds a `pg.DB` and calls the declaration:**

```go
type Users struct{ db pg.DB }

func (h *Users) Get(ctx context.Context, in struct{ Path struct{ ID int64 } }) (User, error) {
	return findUser.One(ctx, h.db, in.Path.ID)
}
```

`One` with no row returns an error that `errors.Is(err, pg.ErrNotFound)` and answers a 404 with the detail `not found`; the SQL goes to the log, not the client. For your own words, answer `bites.NotFound("no such user")` when `errors.Is(err, pg.ErrNotFound)`. `One` with two rows is an error, not the first row; `All` with no row is an empty slice.

**An optional filter is part of the declared SQL**, and a `bites.Opt` argument is NULL when absent:

```go
var ordersByStatus = pg.NewQuery[Order](`SELECT id, status, total FROM orders
	WHERE user_id = $1 AND ($2::text IS NULL OR status = $2) ORDER BY id`)

func (h *Orders) List(ctx context.Context, in struct {
	Path  struct{ UserID int64 }
	Query struct{ Status bites.Opt[string] }
}) ([]Order, error) {
	return ordersByStatus.All(ctx, h.db, in.Path.UserID, in.Query.Status)
}
```

A statement whose text you build at run time cannot be declared and is checked by nothing; keep the variation in the SQL as above.

## Writing

**Insert and update from the struct, through its declared table:**

```go
func (h *Users) Create(ctx context.Context, in struct{ Body NewUser }) (bites.Created[User], error) {
	u, err := users.Insert(ctx, h.db, User{Email: in.Body.Email, Name: in.Body.Name})
	return bites.Created[User]{Body: u}, err
}
```

`Insert` returns the row as stored, with the key and the defaults. A field tagged `` `db:",default"` `` is left out while it is zero, so `ID` comes from the `bigserial` and `CreatedAt` from `DEFAULT now()`; set it and it is written. `Update` writes every field but the key to the row the key finds (the field `ID`, or the fields tagged `` `db:",key"` ``), leaves a zero `default` field as stored, and is `ErrNotFound` when no row has the key. To change only some columns, declare the `UPDATE` with `NewQuery` or `NewStatement`.

**A duplicate is a 409 and a missing referred row a 422**, each a problem+json naming the constraint and its columns but never the values:

```json
{"title":"Conflict","status":409,"detail":"a record with these values already exists","constraint":"users_email_key","columns":["email"]}
```

State the members on the routes that write, once on their group, so the API document describes them:

```go
api := app.Group("/api", bites.ErrorStatus[pg.Violation](409), bites.ErrorStatus[pg.Violation](422))
```

**To answer a field's location instead**, find the constraint you know:

```go
u, err := users.Insert(ctx, h.db, user)
var ce *pg.ConstraintError
if errors.As(err, &ce) && ce.Constraint == "users_email_key" {
	return bites.Created[User]{}, bites.Invalid("body.email", "is already registered")
}
```

A NOT NULL or CHECK violation is a 500 logged with the constraint: the code sent what the schema refuses, so validate that rule in the Input.

## Transactions

**Run statements that must happen together in `pg.Tx`, through the `tx` it gives:**

```go
var lockAccount = pg.NewQuery[Account](`SELECT id, balance FROM accounts WHERE id = $1 FOR UPDATE`)

err := pg.Tx(ctx, h.db, pg.TxOptions{}, func(tx pg.DB) error {
	acct, err := lockAccount.One(ctx, tx, in.Path.ID)
	if err != nil {
		return err
	}
	acct.Balance -= in.Body.Amount
	_, err = accounts.Update(ctx, tx, acct)
	return err
})
```

It commits when the function returns nil and rolls back when it returns an error or panics, with a context a leaving client does not cancel. Return every statement's error: a transaction whose statement failed cannot commit. Inside another transaction it is a savepoint. `pg.TxOptions{Isolation: pg.Serializable, ReadOnly: true}` sets the level and the access.

**A row lock outside a transaction is refused** (`the SQL takes a row lock (FOR UPDATE) ... run it inside pg.Tx`), since the lock would end with the statement. **A serialization failure, a deadlock and a `NOWAIT` lock that was taken** are `pg.ErrContention` and answer 503 with `Retry-After: 1`; `pg.Tx` does not run your function again, because it cannot see what else the function did. Loop on `errors.Is(err, pg.ErrContention)` yourself when the function only touches the database.

## Pages

**A list a client scrolls is a Feed**, read after a cursor in an order whose last column is unique:

```go
var ordersOf = pg.NewFeed[Order](`SELECT id, total, created_at FROM orders WHERE user_id = $1`,
	pg.Desc("created_at", "id"))

type ListQuery struct {
	After bites.Opt[pg.Cursor]
	Limit pg.Limit
}

func (ListQuery) Defaults() map[string]string { return map[string]string{"Limit": "50"} }

func (h *Orders) List(ctx context.Context, in struct {
	Path  struct{ UserID int64 }
	Query ListQuery
}) (pg.Items[Order], error) {
	return ordersOf.Fetch(ctx, h.db, in.Query.After, in.Query.Limit, in.Path.UserID)
}
```

The answer is `{"items": [...], "next": "..."}`, and the client sends `next` back as `?after=`; the last page has no `next`. Write the SQL without `ORDER BY` or `LIMIT`; give it an index that ends with the order's columns (`(user_id, created_at, id)`) and every page costs what the first does. `pg.Limit` is 1 to 200, its default the section's `Defaults`. A cursor a client changed is a 400.

**A table a person pages through by number is a Page**, with the total from the same statement:

```go
var usersByName = pg.NewPage[User](`SELECT id, email, name, age, created_at FROM users WHERE org_id = $1`,
	pg.Asc("name", "id"))

page, err := usersByName.Fetch(ctx, h.db, in.Query.Offset, in.Query.Limit, in.Path.OrgID)
// {"items": [...], "total": 47, "offset": 20}
```

`pg.Offset` stops at 10000; a list deeper than that is a Feed.

## Testing

**Give each test a transaction of its own and check every declaration in one test:**

```go
func TestEveryStatementFitsTheDatabase(t *testing.T) { pgtest.Check(t, testPool) }

func TestATakenEmailIsA409(t *testing.T) {
	t.Parallel()
	db := pgtest.Begin(t, testPool) // rolled back when the test ends
	srv := bitetest.Start(t, newApp(db))
	srv.Do(bitetest.Request{Method: "POST", Target: "/api/users", JSON: NewUser{Email: "a@example.com"}})
	r := srv.Do(bitetest.Request{Method: "POST", Target: "/api/users", JSON: NewUser{Email: "a@example.com"}})
	if r.Status != 409 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}
```

`pgtest.Check` fails with every declaration that does not fit, each with its line, so a misspelled column fails `go test` before it reaches a deploy. Tests that each `pgtest.Begin` run in parallel on one database and keep nothing; a `pg.Tx` in the code under test is a savepoint. A statement that fails outside a `pg.Tx` aborts the test's transaction, so a test that goes on after an expected failure runs it in `pg.Tx`.
