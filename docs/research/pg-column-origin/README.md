# Where Postgres says a described column comes from

What `pg.Describe` and the index check of `pgtest.Check` rest on: when a statement is prepared (Parse and Describe, what `pg.Pool.Check` sends), the RowDescription gives each column a table OID and an attribute number. This probe prints them for the shapes a declaration takes.

Run on 2026-12-05 against the `bites-pg` container (postgres:18) on the dev machine (Ryzen 7 9700X), pgx v5.10.0, at commit 9d05d46 plus the working tree: `BITES_PG_URL=postgres://postgres:pg@127.0.0.1:55433/postgres GOWORK=off go run .`. The output is `result.txt`; it does not vary between runs (the OIDs do).

What it shows:

- A plain column keeps its table and attribute, **through a subquery** (the wrapper `NewFeed` and `NewPage` put around the declared SQL) and **through a CTE**. So the order columns of a Feed can be traced to the table whose index would serve them.
- **A view** reports the view's OID, not the base table's: a view has no index, so an order through a view cannot be checked and is skipped.
- **An expression** (`id + 0`, `count(*)`, `coalesce(...)`) and the Page's `bites_total` report 0: no origin.
- **A `LEFT JOIN` keeps the origin and its `NOT NULL`** (`l.sku NOT NULL` in the left-joined row, which is NULL when there is no `l`). So "NOT NULL in its table" does not mean "never NULL in this result": `Describe` calls such a column nullable when the SQL has an outer join.
- **`GROUP BY ROLLUP` and `GROUPING SETS` keep the origin and its `NOT NULL` too** (`o.user_id NOT NULL`), though their subtotal rows hold NULL in it. `Describe` calls such a column nullable, as after an outer join (added to the probe the same day, after a review asked).
- `= ANY($1)` on a `bigint` column describes `$1` as `_int8`, the array of the column's type, which is what a `NewKeyed` declaration's keys are held to.
