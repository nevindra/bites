# The turn on a sqlite pool's one writer

**SqliteWriterTurn.tla models the writes of one process taking turns on the writer connection of a `sqlite.Pool`, so that the turn always comes back, no write is left queuing for the connection behind it, a wait only its context bounds, and no statement of a transaction SQLite ended runs by itself ([ADR 0122](../../docs/adr/0122-sqlite-is-a-module-of-its-own-with-pgs-shape-over-database-sql-and-modernc.md), [ADR 0096](../../docs/adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)).**

Last verified against the code: dbfc352 (2026-12-15)

Verified against the working-tree change of issue #49 that adds the turn (the commit holding it does not exist yet; move the line above to it).

Read again for the change of 2026-12-23 (issue #203), which makes `Pool.Migrate` a fourth taker of the turn: `withoutForeignKeys` takes it, holds a `*sql.Conn` for one version, and gives it back by closing that (`HandBack`, or `CloseBad` for a connection it discards) and by `done`, the steps the model already has for a transaction. The model is unchanged.

Read again for the change of 2026-12-23 (issue #208), which adds to the model the transaction SQLite ends by itself: `Begin`, `Cut` and `Stmt`, the plant `RefusesAfterCut` and the invariant `NothingRunsAlone`.

Sources: `modules/sqlite/migrate.go` (Pool.withoutForeignKeys), `modules/sqlite/gate.go` (writeGate.take, writeGate.release, writeGate.done), `modules/sqlite/driver.go` (conn.IsValid, conn.Close, conn.rolledBack, conn.exec, conn.query), `modules/sqlite/open.go` (Pool.BeginTx, Pool.ExecContext, Pool.QueryContext, Pool.QueryRowContext)

## What it models

Three writes on one pool, each able to run again. Each action names the code it stands for:

| Action | Code |
|---|---|
| `Take(c)` | `writeGate.take`: the turn is free and c has it |
| `Refuse(c)` | `writeGate.await`: the busy timeout ran out, `ErrContention` |
| `Get(c)` | database/sql lends the one connection: a statement, rows or a transaction is under way |
| `NoConn(c)` | the context ended, or the connection could not be made, before one was lent |
| `HandBack(c)`, `Returned(c)` | `conn.IsValid`, which database/sql calls before it puts the connection back |
| `Invalid(c)`, `CloseInvalid(c)` | `conn.IsValid` answers false, then `conn.Close` |
| `CloseBad(c)` | `conn.Close` alone, for a connection that answered `driver.ErrBadConn` |
| `Done(c)` | `writeGate.done` on the path of the call that took the turn |
| `Begin(c)` | `conn.BeginTx` |
| `Cut(c)` | SQLite rolls the transaction back by itself: a write interrupted by its context, a full disk, an I/O error, `ON CONFLICT ROLLBACK` |
| `Stmt(c)` | a statement sent after that: `conn.rolledBack` refuses it |

Each property is an invariant:

- `TurnHasAUser`: the turn is held only by a write that will still give it back. Without it every later write is refused for good.
- `WaitsOnlyForAHandBack`: a write that asks for the connection finds it free or on its way back, so the busy timeout bounds every wait for the writer.
- `NothingRunsAlone`: no statement of a transaction SQLite ended is committed by itself. The connection is in autocommit then, and database/sql does not know.

## What it leaves out

- **The busy timeout's length**, and the order waiting writes are served in. A write either has the turn or is refused.
- **`ResetSession` answering `driver.ErrBadConn`.** database/sql would close the connection it was about to lend, and the close would give back the turn of the write asking for it. A connection that is bad answers false to `IsValid` first, so it is not put back to be reset.
- **`Pool.Close`.** It closes free connections, and every call after it fails.
- **The writers of other processes**, which SQLite's lock and busy timeout order.

## Configurations

| File | Expect | Tier | What it checks |
|---|---|---|---|
| `SqliteWriterTurn.cfg` | ok | quick | three writes; plants `ReturnGives`, `CloseGives`, `CallGives`, `DoneChecksTake`, `DiscardGivesOnce`, `RefusesAfterCut`; 495 distinct states |

## Calibration

- `ReturnGives = FALSE` (`IsValid` keeps the turn) fails `TurnHasAUser`.
- `CloseGives = FALSE` (a connection discarded without `IsValid` keeps it) fails `TurnHasAUser`.
- `CallGives = FALSE` (a call that never got the connection keeps it) fails `TurnHasAUser`.
- `DoneChecksTake = FALSE` (a late give-back frees whoever holds the turn) fails `WaitsOnlyForAHandBack`.
- `DiscardGivesOnce = FALSE` (the close after a false `IsValid` gives back again) fails `WaitsOnlyForAHandBack`.
- `RefusesAfterCut = FALSE` (a statement after SQLite ended the transaction is sent to the connection) fails `NothingRunsAlone`.

The fifth plant is a bug the model found in the first version of the turn: `conn.Close` gave the turn back after `conn.IsValid` had, which could free the turn of the next write.

## Conformance

`conform_test.go` runs writes of every kind on a real pool through the exported API, with no busy timeout, so that a probe answers whether the turn is held. It records the runs of `ReturnGives`, `CallGives` and `RefusesAfterCut` (a write cut by its context, then a statement, and the database read to see whether it was committed), and twelve seeded random orders. The other three plants need the pool's own connection or gate, so their tests are in `modules/sqlite/pool_test.go`, which the mutations name.

## How to run it

```sh
cd specs && go test ./sqlite-writer-turn/... && go test -run Configuration .
cd specs && go run ./cmd/mutate sqlite-writer-turn
```
