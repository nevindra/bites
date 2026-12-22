# Database

**How a handler reaches Postgres or SQLite: the pool in the handler's struct, every statement declared at package level and checked against the database before the first request, rows read into structs by name, transactions and constraint violations answered with the status they stand for.**

**Guide:** [Using the database](../guide/database.md) · **Reference:** [`pg`](../reference/pg.md), [`sqlite`](../reference/sqlite.md)

## Overview

The core holds no driver ([ADR 0006](../adr/0006-no-third-party-dependency-in-the-core.md)); a handler holds the database in the struct it is a method of ([ADR 0014](../adr/0014-services-are-plain-go-values.md)). The module `modules/pg`, on pgx v5, gives that field a type and the statements a shape: SQL written by hand, declared once at package level, held to the database by the pool's `Check` and to the Go types by name. The tables those statements read are made by `pg/migrate` ([ADR 0098](../adr/0098-a-schema-migration-is-a-numbered-set-the-core-describes-and-a-module-runs.md)).

```text
package level
  var findUser = pg.NewQuery[User](`SELECT ... WHERE id = $1`)   file:line recorded, SQL read once
  var users    = pg.NewTable[User]("users")                      INSERT and UPDATE built from User
main: app.Manage(pg.Open(url, pg.Options{}))      a test: pgtest.Check(t, pool)
  the pool's Check, at start, before any route runs
    for each declaration: BEGIN, prepare (parse + describe), rollback
      Postgres's own error                    unknown table or column, syntax, parameter types
      columns against T's fields              a column with no field, a field with no column, a type pgx cannot read
      nullable columns                        read into a field that takes no NULL, and no condition names the column
      a table's pg_attribute                  NOT NULL with no default and no field, a default or updated tag with no default
      a table's pg_trigger                    an updated tag with no BEFORE UPDATE row trigger naming its column
    one error listing every declaration that does not fit, each with its line
pgtest.Check and the check command, after that
  pg.CheckIndexes: each Feed's order traced to its table, held to a btree index holding it   a finding, never a refused start
before declaring: go run . describe 'SQL' (sql_describe in bites mcp)
  pg.Describe: prepare, rolled back; columns, Go types, NULL as no, yes or unknown, a struct
a request
  findUser.One(ctx, h.db, id)
    arguments counted against $n, a row lock refused outside a transaction    before sending
    columns matched to fields (kept on the declaration), rows scanned
    no row: ErrNotFound (404), two rows: an error, 23505: ConstraintError (409), 40001: ErrContention (503)
  linesOf.Load(ctx, h.db, ids)                                      pg.NewKeyed: the rows of every key, one statement
    $1 the keys as an array (= ANY($1)), rows grouped by the key column, every key present
```

## Rules

1. **Every statement is a package-level declaration, and the pool's `Check` prepares each one against the live database** at start, and `pgtest.Check` does in a test, so a misspelled table or column fails `go test` before a deploy. No declaration takes SQL at the call. `pg.DB` has `Exec`, `Query` and `QueryRow`, which do, for the modules, migration tools and fixtures that have no declaration to make; a handler does not call them, since what they run is not checked, not read by name and not translated (a 23505 is a 500). [ADR 0099](../adr/0099-sql-is-declared-at-package-level-checked-against-the-database-and-read-into-structs-by-name.md)
2. **A column fills the exported field whose name in snake_case it is, or the field whose `db` tag names it**; a column with no field, a field with no column and a value that cannot be read into its field are errors naming the declaration, the column and the field. A field that may be NULL is a `bites.Opt`, and `Check` refuses a nullable column read into a plain field when nothing in the SQL may keep the NULLs out. [ADR 0099](../adr/0099-sql-is-declared-at-package-level-checked-against-the-database-and-read-into-structs-by-name.md), [ADR 0011](../adr/0011-one-naming-policy-for-wire-names.md)
3. **An error of Postgres the client caused answers with its status through the core's mechanism**: a missing row 404 (`HasStatus`), a duplicate or a still-referenced row 409 and a missing referred row 422 (a `StatusError` with the members of `pg.Violation`), a contention 503 with `Retry-After`. The values of a violated key never reach the answer. [ADR 0099](../adr/0099-sql-is-declared-at-package-level-checked-against-the-database-and-read-into-structs-by-name.md), [ADR 0049](../adr/0049-errors-are-found-with-errors-as-and-timeouts-wait.md), [ADR 0088](../adr/0088-an-error-that-carries-data-states-its-type-with-error-status-and-sends-it-with-members.md)
4. **A row lock outside a transaction is refused at the call**, and `pg.WithTx` rolls back with a context that is not cancelled, makes a savepoint inside a transaction, and never runs fn again. [ADR 0099](../adr/0099-sql-is-declared-at-package-level-checked-against-the-database-and-read-into-structs-by-name.md)
5. **A page's size and depth are bounded by rules the Input states.** `pg.FeedQuery{After, Limit}` and `pg.PageQuery{Offset, Limit}` are structs of tagged fields a route embeds (a limit of 1 to 100 that defaults to 50, an offset of 0 to 10000), so the core answers a bound broken as a 400 naming `query.limit` and the document states the bounds; `Fetch` takes the struct the Input decoded and refuses one built by hand with no limit, and a cursor a client changed is at worst a 400. [ADR 0099](../adr/0099-sql-is-declared-at-package-level-checked-against-the-database-and-read-into-structs-by-name.md), [ADR 0024](../adr/0024-limits-are-on-by-default.md)
6. **The pool is a Component, and its limits are on by default.** `pg.Open(url bites.Secret, o pg.Options) *pg.Pool` connects to nothing and returns no error; given to `app.Manage`, the pool is the app's one Migrator (it runs the migration sets other Components bring), its `Check` pings the database and prepares every declaration, so a database that is down or a statement that does not fit refuses the start naming the pool, and it closes after the drain. `Ready` is a flag, so a database that goes down later does not take every replica out of the balancer. It has a connect timeout, a statement timeout and an idle-in-transaction timeout, 10 connections unless told otherwise (a fixed number, not the node's CPUs), and a wait for a free connection that ends after 5 seconds as `pg.ErrBusy`, a 503. The pool of a second database (`pg.NewDatabase`, `pg.On` on its declarations, `pg.Options{Database: ...}`) is given as `pool.Secondary()`, a Component with no `Migrate`, and each pool checks only the declarations of its own database. A store made on that pool is migrated there when `Secondary()` is given too, and `app.Check` refuses the store when it is not. [ADR 0099](../adr/0099-sql-is-declared-at-package-level-checked-against-the-database-and-read-into-structs-by-name.md), [ADR 0024](../adr/0024-limits-are-on-by-default.md)
7. **A sort the client chooses is a list the declaration holds, and each allowed sort is a Feed or a Page of its own**: the type of the `Sort` field is `pg.Sort` of a spec that states the columns (`pg.SortBy`), an enum of the list, so the core answers 400 `query.sort` for any other value, the text of a request never becomes SQL, and `Check` prepares every sort. A filter is the declared SQL's own optional condition. [ADR 0099](../adr/0099-sql-is-declared-at-package-level-checked-against-the-database-and-read-into-structs-by-name.md), [ADR 0042](../adr/0042-text-values-are-decoded-by-type.md)
8. **A seed is a Go function over declarations, run in one transaction by `pg.Seed`, and safe to run again**: bites has no environment to refuse it in, so the application calls it from a main of its own and `pgtest.CheckSeed` holds the seeds to running twice. A factory is a function from a number to a valid row, with overrides, and no random value. [ADR 0099](../adr/0099-sql-is-declared-at-package-level-checked-against-the-database-and-read-into-structs-by-name.md)
9. **A statement is reported, never its arguments**: the pool writes a Warn line for a statement slower than 500 ms on the request's logger, with its declaration and no value, at the cost of one allocation a statement; `pg.Observe` and `pgtest.Statements` give a test the count and the list of what ran. [ADR 0099](../adr/0099-sql-is-declared-at-package-level-checked-against-the-database-and-read-into-structs-by-name.md)
10. **The rows of many keys are one declared statement, never one per key**: `pg.NewKeyed[K, T](sql, key)` reads them with `$1` the keys as an array and returns every key's rows, so a list and what each item holds are two statements; the relation is the declared `WHERE`, not a model, and nothing loads behind the code's back. [ADR 0099](../adr/0099-sql-is-declared-at-package-level-checked-against-the-database-and-read-into-structs-by-name.md)
11. **What a statement answers is asked of Postgres before it is declared, and a Feed is held to its index after**: `pg.Describe` (the generated `describe` command, `sql_describe` in `bites mcp`) gives the columns, their Go types and a struct, calling NULL unknown where a join or an expression hides it, and `pg.CheckIndexes` (in `pgtest.Check` and the `check` command, not at start) names each Feed no index serves with the `CREATE INDEX` to add. [ADR 0099](../adr/0099-sql-is-declared-at-package-level-checked-against-the-database-and-read-into-structs-by-name.md), [ADR 0115](../adr/0115-bites-mcp-gives-a-coding-agent-the-routes-the-schema-the-readiness-and-the-docs-of-the-version-an-application-uses.md)
12. **SQLite is a module of its own with `pg`'s names, over database/sql**: `modules/sqlite` on modernc (no cgo) has the same declarations, `Tx`, errors, pages and test package, for an application on one instance. `sqlite.Open` turns on what SQLite leaves off (foreign keys, WAL, a 5 s busy timeout), every transaction begins `IMMEDIATE`, a transaction SQLite rolled back by itself takes no more statements, placeholders are `$n` and no other spelling, a table must be `STRICT`, time is UTC text to the millisecond, and keys of a `Keyed` are a JSON array read with `json_each($1)`. It writes on one connection, taken in turns for up to the busy timeout, and reads on `query_only` connections beside it, so waiting writers never make reads wait. A migration's version runs with foreign keys off and is refused if `PRAGMA foreign_key_check` then finds a dangling row, so a table can be rebuilt without deleting the rows that refer to it. [ADR 0122](../adr/0122-sqlite-is-a-module-of-its-own-with-pgs-shape-over-database-sql-and-modernc.md)

## Decisions

| ADR | What it decides |
|---|---|
| [0099](../adr/0099-sql-is-declared-at-package-level-checked-against-the-database-and-read-into-structs-by-name.md) | `modules/pg`: declared statements, the pool and its `Check`, rows by name, `Insert`, `Update` and `Delete` from the struct, `pg.Tx`, constraint and contention errors, Feed and Page with their `FeedQuery` and `PageQuery`, sorted lists, `NewKeyed`, `Describe` and `CheckIndexes`, seeds and factories, observing statements, `Open`, `pgtest` |
| [0014](../adr/0014-services-are-plain-go-values.md) | a handler reaches the database through the struct it is a method of, with no container |
| [0098](../adr/0098-a-schema-migration-is-a-numbered-set-the-core-describes-and-a-module-runs.md) | how the tables the statements read are made and changed |
| [0049](../adr/0049-errors-are-found-with-errors-as-and-timeouts-wait.md), [0088](../adr/0088-an-error-that-carries-data-states-its-type-with-error-status-and-sends-it-with-members.md) | how an error states its status and its members, which `pg`'s errors use |
| [0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md) | why `pg` and its packages are one module |
| [0122](../adr/0122-sqlite-is-a-module-of-its-own-with-pgs-shape-over-database-sql-and-modernc.md) | `modules/sqlite`: `pg`'s shape on SQLite, what `Open` turns on, `$n` only, `STRICT` tables, time as text, and why a module per database and not a layer shared by all |
| [0109](../adr/0109-a-public-id-is-a-uuid-version-7-or-a-ulid-made-on-the-apps-clock-and-ordered-by-when-it-was-made.md) | a key made by `bites.NewID` or `bites.NewULID` is a `uuid` column that is appended to and ordered by creation |
| [0115](../adr/0115-bites-mcp-gives-a-coding-agent-the-routes-the-schema-the-readiness-and-the-docs-of-the-version-an-application-uses.md) | `bites mcp`'s `sql_describe` and the `describe` command read what a statement answers from the database |

## Open questions

- **A statement built at run time** (a search over many optional columns that is not one `LIKE`) cannot be declared and so cannot be checked; the declared SQL covers optional filters (equal, a bound, one of a list), and a sort the client chooses is a declared list of sorts. A sort by two columns the client chooses, `?sort=status,-created_at`, is not built: each combination would be another declaration.
- **A Feed ordered in two directions** (newest first, then a name ascending) is not built: the row comparison needs one direction.
- **A partial update** (only the fields a PATCH sent) is a declared statement today; an `Update` of the fields an `Opt[Null[T]]` body holds waits for an application with many of them.
- **MySQL** is a module of its own, as SQLite is, when an application needs one; the parts of `pg` and `sqlite` that are the same are extracted into a module both require then, when three show what is shared.
- **A `NewKeyed` of a composite key** (`(tenant_id, order_id)`) is not built: pgx cannot send an array of a struct, and no application has asked.
- **`CheckIndexes` reads the catalog, not a plan**: an index that holds the order after a column the `WHERE` does not compare with `=` passes without serving it; reading `EXPLAIN` would need rows and parameters the check does not have.
