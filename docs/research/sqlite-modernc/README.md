# What modernc.org/sqlite does with the shapes modules/pg relies on

Run on 2026-12-06 on the dev machine (Intel Xeon Cascadelake, 4 vCPU, linux/amd64), Go 1.27.4, `modernc.org/sqlite` v1.63.0 (SQLite 3.54.1), at `a42491f`. `GOWORK=off go run .` in this folder prints [`result.txt`](result.txt); the program is [`main.go`](main.go). It is the evidence for the ADR of `modules/sqlite`.

| question | answer | what it means for `modules/sqlite` |
|---|---|---|
| `$2, $1` with args `(first, second)` | `second first`: `$n` binds by its number | `$n` works as in `pg`; no rewrite needed |
| more args than placeholders | **no error**, the extra is dropped | the module counts placeholders itself, as `pg` does, and refuses a mismatch |
| fewer args | `missing named argument "2"` | caught by the driver, but with a message naming no declaration |
| parameter count of a prepared statement | not exposed (`NumInput` is -1) | the count comes from the module's own lexer |
| prepare of a missing column, a missing table, a syntax error | refused at prepare, with SQLite's words | `Check` can prepare every declaration, as `pg`'s does |
| `FOR UPDATE` | `near "update": syntax error` | refused, but the words do not say why: the lexer names it |
| `ColumnTypes().Nullable()` | always `true, true` | useless; NULL is read from `PRAGMA table_info`, never from the driver |
| declared type of an expression column | empty | an expression's type is unknown until a row is read |
| `RETURNING` | works (3.35+) | `Table.Insert` and `Update` return the row as `pg`'s do |
| `STRICT` table, text into an INTEGER | refused, code 3091 | the module's tables are `STRICT`; `Check` can report a table that is not |
| non-`STRICT` table, text into an INTEGER | **stored** | a hidden trap without `STRICT` |
| `foreign_keys` default | **0** (off) | a foreign key is ignored unless the module turns it on: on by default |
| `busy_timeout` default | **0** | a second writer fails at once: the module sets one |
| `journal_mode` default | `delete` | readers block on a writer: the module sets WAL |
| a reader while a writer holds, WAL | reads | WAL gives readers beside the one writer |
| second writer, `busy_timeout(200)` | `SQLITE_BUSY` (5) after 200 ms | contention is `ErrContention`, a 503, as in `pg` |
| two deferred transactions that read, then write | the second gets `SQLITE_BUSY` | transactions begin `IMMEDIATE` (`_txlock=immediate`), so a write transaction waits at `BEGIN`, not mid-way |
| unique violation | code 2067, `UNIQUE constraint failed: users.email` | 409, with table and column read from the message |
| NOT NULL violation | code 1299 | a 500 as in `pg`: the statement is wrong, not the client |
| foreign key violation, insert of a missing parent and delete of a referenced row | both code 787, `FOREIGN KEY constraint failed`, **no table, no constraint** | told apart by the statement's verb only; the error cannot name the constraint |
| savepoint, rollback to, release | work | `Tx` inside `Tx` is a savepoint, as in `pg` |
| `= ANY($1)` | does not exist | `NewKeyed` binds the keys as a JSON array and reads `json_each($1)` |
| `time.Time` bound to a TEXT column | **stored as Go's `time.String()`** (`2026-12-06 10:11:12.123456789 +0700 WIB`): unsortable, with a zone abbreviation | the module binds a `time.Time` itself, as RFC 3339 in UTC with nanoseconds, which sorts as text |
| TEXT read back into `time.Time` | `unsupported Scan` | the module's scan reads a time from TEXT itself; `STRICT` has no DATETIME type, so every time column is TEXT |
| `datetime('now')` into `time.Time` | `unsupported Scan` | the scan also reads SQLite's own `YYYY-MM-DD HH:MM:SS` |
| allocations, prepared `QueryRow` of `(int, text)` | 23 | about `pg`'s bound of 24 for a call of `All` of one row; held by the module's own allocation test |
| allocations, `db.QueryRow` of `(int, text)` | 22 | the same: database/sql's cost, not the module's |
