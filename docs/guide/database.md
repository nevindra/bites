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

## Sorting and filtering a list

**Let the client choose the order from a list you write**, with `NewSortedFeed` or `NewSortedPage`. The type of the `Sort` field is a named string with the `Values` method of an enum, and its body is the declaration's:

```go
type UserSort string

func (UserSort) Values() []UserSort { return usersList.Values() }

var usersList = pg.NewSortedFeed[User, UserSort](`SELECT id, name, created_at FROM users WHERE org_id = $1`,
	"id", "name", "created_at") // "id" breaks ties; "name" and "created_at" may be sorted by

type ListQuery struct {
	Sort  UserSort // ?sort=name, ?sort=-created_at
	After bites.Opt[pg.Cursor]
	Limit pg.Limit
}

func (ListQuery) Defaults() map[string]string {
	return map[string]string{"Sort": "-created_at", "Limit": "50"}
}

func (h *Users) List(ctx context.Context, in struct {
	Path  struct{ OrgID int64 }
	Query ListQuery
}) (pg.Items[User], error) {
	return usersList.Fetch(ctx, h.db, in.Query.Sort, in.Query.After, in.Query.Limit, in.Path.OrgID)
}
```

`?sort=name` is ascending and `?sort=-name` descending; anything else (`?sort=password_hash`) is a 400 at `query.sort` that lists the values, and the API document lists them too. The text of the request never reaches the SQL: each allowed sort is a Feed declared at package level, which `pgtest.Check` prepares like any other. The first argument after the SQL is a column unique among the rows (an id), which ends every order so rows that tie are neither skipped nor repeated. Four things to know:

- Give each sort an index that ends in the unique column (`(org_id, name, id)`), or each page of that sort sorts the matches. Nothing checks this.
- A column that may be NULL cannot be sorted by, as in any Feed: select `coalesce(...)` in the SQL.
- A cursor belongs to the sort that made it: a client that changes `sort` starts again from the first page, and a cursor sent with another sort is a 400.
- One column and the unique one: `?sort=status,-created_at` is not built. List a computed column in the SQL when you need a combination.

A Page is the same, with `NewSortedPage` and `Fetch(ctx, db, sort, offset, limit, args...)`.

**A filter needs nothing more than the declared SQL.** Write each optional condition so it is true when its argument is NULL, and pass the Query section's `bites.Opt` as it is (an absent `Opt` is NULL):

```go
var usersFiltered = pg.NewQuery[User](`SELECT id, email, name, age, created_at FROM users
	WHERE org_id = $1
	  AND ($2::text IS NULL OR status = $2)          -- equal
	  AND ($3::int IS NULL OR age >= $3)             -- a bound
	  AND ($4::text[] IS NULL OR role = ANY($4))     -- one of a list
	ORDER BY id`)

users, err := usersFiltered.All(ctx, h.db, in.Path.OrgID, in.Query.Status, in.Query.MinAge, in.Query.Roles)
```

A `?filter[status]=x` map is read by the handler into those arguments, and its allowed keys are the map key type's `Values`. Put the same conditions in a `NewFeed` or `NewPage` and the list pages. There is no filter language.

## Seeding and factories

**Load the data a development database starts from with `pg.Seed`**, from a main of its own, after the migrations:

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
	pool, _ := pg.Open(ctx, os.Getenv("DATABASE_URL"), pg.Options{})
	if err := pg.Seed(ctx, pool, seedPlans, seedAdmin); err != nil {
		log.Fatal(err)
	}
}
```

The seeds run in order in one transaction, so a seed that fails leaves none applied and the error names the function. **Every seed must be safe to run again** (`ON CONFLICT DO NOTHING`, or look first), because it will be: the next developer, the next deploy. bites has no environment, so it cannot refuse a seed in production; keep the call in a main the production image does not build, and let a test hold the seeds to running twice:

```go
func TestTheSeedsAreSafeToRunAgain(t *testing.T) { pgtest.CheckSeed(t, testPool, seedPlans, seedAdmin) }
```

Reference data every environment needs (the plans themselves, the roles) belongs in a migration, which runs once. A seed is for the rest, and it is Go so it can hash a password with `password.Hash`.

**Build rows for a test or a seed with a factory**, which is a function from a number to a valid row:

```go
var userFactory = pg.NewFactory(users, func(n int) User {
	return User{Email: fmt.Sprintf("user%d@example.test", n), Name: "User " + strconv.Itoa(n)}
})

u := pgtest.Insert(t, db, userFactory)                                   // a row of defaults, as stored
admin := pgtest.Insert(t, db, userFactory, func(u *User) { u.Role = "admin" })
order := pgtest.Insert(t, db, orderFactory, func(o *Order) { o.UserID = u.ID }) // the parent first
```

`n` is 1 for the first row the factory makes, then 2, so unique columns do not clash, from any goroutine. Leave a field tagged `default` unset and the column's default applies. A factory makes rows of one table: the user an order refers to is inserted on the line before and given by an override. `userFactory.Make(...)` builds the row without the database, and `userFactory.Insert(ctx, db, ...)` returns the error for a seed, where there is no test to fail.

## Seeing the statements

**A statement that takes longer than 500 ms is a Warn line** with no code of yours: `pg.Open` reports it on the request's logger, so it carries the `request_id` and the route:

```text
level=WARN msg="pg: slow statement" request_id=7f3a route="GET /orders" where="orders.go:41 pg.NewQuery[app.Order]" verb=SELECT duration=3.2s rows=18204 args=2 threshold=500ms
```

The line has the declaration, never an argument (they may be a password or an email), and for a failure its SQLSTATE and not its text. A statement not declared with `pg` says that `Check` cannot see it. Change the threshold with `Options.SlowQuery` (negative for none). To see every statement while debugging, give `Options.Log` a logger at Debug level: each statement is a line with the same fields. For metrics or a log of your own give `Options.Observer`, which replaces both; `pg.Observe(db, fn)` wraps any `DB` with the same event, and a test counts with it:

```go
func TestTheOrdersListAsksTheDatabaseTwice(t *testing.T) {
	db := pgtest.Begin(t, testPool)
	pgtest.Statements(t, db, 2, func(db pg.DB) {
		srv := bitetest.Start(t, newApp(&Orders{db: db}))
		srv.Do(bitetest.Request{Method: "GET", Target: "/orders"})
	})
}
```

A list that asks once for each row fails with `11 statements ran, want 2` and `10 x users.go:12 pg.NewQuery[app.User]`, which is the N+1 and the line to change.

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

**Assert with the declared statements.** Declare the query the assertion needs in the test file, where `pgtest.Check` holds it to the database like the rest:

```go
var userByEmail = pg.NewQuery[User](`SELECT id, email, name, age, created_at FROM users WHERE email = $1`)

pgtest.Exists(t, db, userByEmail, "ana@example.test")  // fails unless it finds a row
pgtest.Missing(t, db, userByEmail, "gone@example.test") // fails if it finds one
pgtest.Rows(t, db, userByEmail, 3, "team@example.test") // fails unless it finds exactly 3
```

The failures say how many rows there were and how many arguments, and never the values. A count of a table is a `NewQuery[int64]` read with `One`. Rows for a test come from [a factory](#seeding-and-factories), and the number of statements a request ran from `pgtest.Statements` (see [seeing the statements](#seeing-the-statements)).
