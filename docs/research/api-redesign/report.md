# How much simpler can an application be: six programs, current API against a target

Taken on 2026-12-03 at commit `e0aa12a`, Go 1.27.4 on linux/amd64. The question was whether the public API can make an application ten times simpler with the same function and the same performance. [`redesign.md`](redesign.md) lists the 112 issues found by reading the surface; this report measures what fixing them buys in real programs.

## Method

Six programs were specified, each a common shape of service: `hello` (two routes), `crud` (notes on Postgres with an API key, cursor paging, PATCH), `auth` (cookie sessions, password hashing, a per-email rate limit, CSRF, an admin policy), `upload` (multipart images to a local disk, ranged download, signed links), `realtime` (chat rooms over WebSocket, an HTTP post and SSE, fanned out by pgnotify) and `jobs` (orders, a durable job enqueued in the order's transaction, a cached read, a durable cron, an in-process sweep, web and worker roles).

`current/<app>/` holds each program written against the API at `e0aa12a` by a separate agent (Claude Sonnet) that knew the API only from the guides, the reference, `go doc` and the skeleton, and was told to write the shortest idiomatic correct program. Every one builds, passes `go vet`, and passes its tests with and without `-race`; `crud`, `auth` and `jobs` were also run against Postgres 18 (`BITES_PG_URL`). Each agent kept a log of every lookup, error, refusal and unwritten rule in `current/<app>/FRICTION.md` [probe].

`target/<app>/` holds the same programs rewritten by hand against the target API of [`target/API.md`](target/API.md), keeping every behaviour of the current version. They carry `//go:build ignore`: the API does not exist, so they are read, not built, and a mistake in them is possible. `measure.sh` counts, per program, the lines of code without blanks, comments and tests, the distinct imports, and the distinct exported framework names spelled.

## Results

| Program | Code, current | Code, target | Imports, current | Imports, target | Framework names, current | Framework names, target |
|---|---|---|---|---|---|---|
| hello | 49 | 36 | 7 | 2 | 5 | 7 |
| crud | 160 | 113 | 16 | 7 | 32 | 26 |
| auth | 258 | 183 | 22 | 12 | 56 | 44 |
| upload | 155 | 96 | 12 | 5 | 24 | 26 |
| realtime | 143 | 90 | 11 | 6 | 17 | 19 |
| jobs | 238 | 190 | 19 | 14 | 41 | 35 |
| **all six** | **1,003** | **708** | **87** | **46** | **175** | **157** |

Split by where the lines are, the five programs other than `hello` hold 436 lines of wiring (`main.go`, `app.go`, `config.go`) and 536 of domain code (handlers, types, statements) today; the target holds 247 and 425. Their `main.go` alone goes from 60, 70, 81, 40 lines (crud, auth, jobs, realtime) to 27, 39, 46, 23.

The friction logs name about 45 distinct rules an agent had to know that the types and refusals did not tell it. The target removes about 27 of them (the scope-order rule, `SetsLocation`, `fs.Sub`, `pg.Check` by hand, the open-does-not-connect surprise, the config prefix, a principal type for a shared key, the session Provider order, the cookie name kept equal, the rate-limiter name kept equal, the Service order, the migration sets by hand, hex keys, the two download routes, `LocalOptions.URL` matching a route, the `MaxBody` margin, the key extension as content type, the storage close closure, the SSE glue, the SSE opening comment, the broker-to-readiness loop, `SetReady` needing `WithHealth`, slicing the role off before the flags, the Kind and Querier fit, the empty group prefix, `Public` inside a Policy scope for the signed route, and `Cron` reading as if the web role ran it). The ones left: a statement must be a package-level var for `pg.Check`, the migration file name form, narrowing `pg.Limit`, `ErrorStatus[pg.Violation](409)` for a unique violation, `db:",default"` on generated columns, a test key that is not all zeros, `PresignGet` for a missing key, `Dimensions` beside WebP, `Topic` against `Topics` (the target programs still use `Topics`; I39 would remove it), a socket message over its bound closing with 1007, a room key the broker refuses, the clock given twice in tests, `time/tzdata` for a zone, two JSON naming systems inside a jsonb column, a persistent jobs table in tests, and at-least-once jobs keyed by `job.ID` [probe, read from the logs].

The lifecycle alone is where the target is far simpler: a program today learns `signal.NotifyContext`, `App.Run` with a grace and a closure, `Listen`, `Service`, `pg.Service`, the Service order, `pgmigrate.Run`, `migrate.FS`, `fs.Sub`, `pg.Check`, `SetReady`, `WithHealth` and `OnState`, thirteen things; the target asks for `bites.Main`, `app.Add`, `bites.Listen` and `migrate.Dir`, four.

## What the numbers say

**Ten times fewer lines is not reachable with the same function, and this study says why.** The six programs shrink by 1.4 times in code, 1.9 times in imports and 1.8 times in wiring, and lose about 60% of the unwritten rules. What is left is mostly domain code: an Input struct per route, a named type per bounded string, the SQL, the handler's own decisions (the login's decoy check, the order's transaction, the summary's loop). That is the contract the framework is built on (an Input that is routing, decoding, the 400 and the document), and it is already short: the handler bodies changed little between the two versions. Going further would mean removing what makes a mistake a refusal, which principle 2 ranks above breadth and brevity.

**Where a large factor is real:**

- **The lifecycle and wiring**, 3 to 4 times fewer concepts and about half the lines of every `main`. This is also where the logs found the silent failures (a forgotten migration set, a forgotten `pg.Check`, the wrong Service order, a readiness loop), so it is the change worth most to an agent.
- **The rules not in the types**, about 45 down to about 18.
- **The surface an agent searches.** About 975 exported names today; the target removes the duplicate spellings (scope methods, `WithGzip`, `Multipart[T]`, `SetsLocation`, `CheckNone`, `OnState` on the common path, five listener methods, `JobLock`), and splitting the root package (I66) would cut what autocomplete shows after `bites.` from 284 top-level names to the half an ordinary service uses. That is not measured here.

**What would need a decision rather than an API change to go further:**

- **Generated code instead of written code.** A `bites new resource notes` would write most of `crud`; that makes an application faster to start, not simpler to read, and the generated code still has the size above.
- **An auth module instead of generated login code.** `auth` is the largest program and most of its domain code is a login flow every application repeats. It was decided to generate it (`bites new -auth`); a module would cut `auth` to its routes, at the cost of an owned flow becoming a framework one.
- **Bounds without a named type.** Go has no constant type parameters, so `String[1, 200]` cannot be written; every bounded string stays a named type with a `Length` method (three lines each, about 25 lines over the six programs).

## Costs and risks of the target

Most changes are at Registration or start-up and cost nothing per request. Three need a measurement before they are built: T5 (mixing the limiter name into the key must not allocate), T9 (a session's cookie read after the handler, on routes with a `Session` section), and T22 (a default RequestID must stay inside the allocation guard of ADR 0003, or its row states the new number). T9 also bends ADR 0009 and needs that ADR revised with its reason. The target programs were not compiled; until the API exists, a line count in them can be off by the few lines a compiler would add.

## Files

- [`redesign.md`](redesign.md): the 112 issues, ranked.
- [`target/API.md`](target/API.md): the 22 changes the target programs use, with the issues they answer and their cost.
- `current/<app>/`: the six programs on the current API, their tests and `FRICTION.md`; `current/deps/` pins every module so they build with no `go mod tidy`.
- `target/<app>/`: the same programs on the target API.
- `measure.sh`: the counts of the table.
