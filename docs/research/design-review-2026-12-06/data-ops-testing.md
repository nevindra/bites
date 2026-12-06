# Database, migrations, caching, storage, HTTP client, observability, testing, specs, docs tooling

Agent report, at `485e7ec`. These are claims to verify before fixing, not decisions. A tag says where each finding came from: `[code]` read in the code, `[doc]` read in the docs.

1. **[MUST-FIX] [high] Migrations at start use request-sized timeouts and no `lock_timeout`.** [code]
   - **Same pool:** `Pool.Migrate` runs `pgmigrate.Run` on the request pool (`modules/pg/open.go:201-207`). Every migration statement gets the 30 s `statement_timeout` (`open.go:115`).
   - **Same limit on the lock:** that timeout also covers the wait for another instance's lock (`pgmigrate.go:93`). The whole run also has the 30 s `ComponentTimeout` (`app.go:297`, `service.go:480-500`).
   - **No `lock_timeout`:** an `ALTER TABLE` waiting behind a long read queues all traffic on that table for up to 30 s.
   - **Consequences:**
     - A migration over 30 s can never apply.
     - An instance waiting on another's migration fails its start, against migrations.md rule 3.
   - **Fix:**
     - Run migrations on a connection of their own with `statement_timeout=0` and a short `lock_timeout` of 2 to 5 s, retried a few times.
     - Give migrations a time limit of their own.
     - Make the timeout message (`service.go:649`) name `Options.ComponentTimeout`. It says "service timeout", a word the glossary lists under Avoid.

2. **[MUST-FIX] [high] `storage.Serve` shows uploaded HTML or SVG inline on the app's own origin (stored XSS).** [code]
   - **What is stored:** `PutFile` stores the sniffed type, following the WHATWG table in `internal/sniff`, so HTML is stored as `text/html`.
   - **What is served:** `Serve` (`modules/storage/storage.go:603-616`) answers with that type and no `Content-Disposition`, unless the handler sets `Attachment` itself.
   - **Why it matters:** Local's `GetLink` route serves from the app's origin, where its session cookies live. ADR 0106 and the storage guide never mention scripts or XSS.
   - **Fix:** `Serve` defaults to `Content-Disposition: attachment` plus `Content-Security-Policy: sandbox` for any type outside a short inline list. The list is images other than SVG, PDF, video and audio. Showing other types inline is an explicit opt-in.

3. **[MUST-FIX] [high] Database rule 1 ("no function takes SQL at the call") is false.** [code]
   - **The exception:** `pg.DB` (`pg.go:51-56`) and `*pg.Pool` (`open.go:249-270`) export `Exec`, `Query` and `QueryRow`, each taking a SQL string. An agent holding `h.db` will call `h.db.Exec(ctx, ...)`.
   - **What that statement skips:**
     - `Check`.
     - The `ErrNotFound`, 409 and 503 translation; a 23505 becomes a 500.
     - Nothing stops `fmt.Sprintf` SQL.
   - **Not documented:** ADR 0099 states the rule without this exception, and the reference has no heading for `Pool.Exec`, `Query` or `QueryRow`.
   - **Fix:** the modules need raw SQL, applications do not. Give handlers a sealed interface, move raw access behind `pg.Raw(db)` for modules, and state the escape hatch in ADR 0099. At least, have `check` name raw calls in application packages.

4. **[MUST-FIX] [high] `CheckIndexes` tells users to do what the runner makes unsafe.** [code]
   - **What it advises:** its finding says "add CREATE INDEX ON ... in a migration" (`modules/pg/indexes.go:135`).
   - **Why that is unsafe:** a plain `CREATE INDEX` blocks writes to the table for the whole build. Under item 1's 30 s timeout it fails on a large table anyway.
   - **No safe path:** `pgmigrate` cannot run `CONCURRENTLY`, and the guide says to create such an index "by hand" (`guide/migrations.md:67`). ADR 0098 defers a no-transaction version "until an application's table is too large", but bites' own tool sends every application to the blocking form.
   - **Fix before the tag:**
     - A per-file marker such as `-- bites:no-transaction`, run alone under a session-level advisory lock.
     - On retry, detect and drop an `INVALID` index left by a failed build.
     - Make `CheckIndexes` print `CREATE INDEX CONCURRENTLY IF NOT EXISTS`.

5. **[MUST-FIX] [high] No CI, and database tests skip silently, so a green run can test no store at all.** [code/doc]
   - **No CI:** specs.md says "there is none in this repository yet". There is no `.github` folder and no CI item on the roadmap.
   - **Silent skips:** `pgtest.Open` calls `t.Skip` when `BITES_PG_URL` is missing (`pgtest.go:48`).
   - **Run by hand today:** every Postgres and Redis module, the conformance tests, the mutations and the `GOWORK=off` pin check.
   - **Fix:** CI before v0.1.0, with Postgres, Redis and NATS services. A variable such as `BITES_REQUIRE_SERVICES=1`, set in CI, turns each skip into a failure.

6. **[MUST-FIX] [med] An app always writes DDL at start, even when migrations were applied by a deploy job.** [code]
   - **What happens:** every `Run` step takes the lock and runs `CREATE TABLE IF NOT EXISTS bites_migrations` before reading versions (`pgmigrate.go:93-98`).
   - **Why it matters:** ADR 0098 recommends a separate pre-deploy run, but the app's least-privilege role still needs CREATE on the schema. Postgres checks that privilege even when the table exists (from memory, not run here). There is no mode that only checks.
   - **Fix:** read `bites_migrations` without the lock first, and take the lock and run DDL only when a set is behind. Or offer a `pg.Options` setting that turns `Migrate` into a `Set.Behind` check.

7. **[MUST-FIX] [med] The pool's default size grows with the node, and nothing bounds the wait for a connection.** [code]
   - **Size:** `MaxConns` 0 means pgxpool's `max(4, NumCPU)` (`open.go:27-29`). On Kubernetes with CPU limits, `NumCPU` is often the node's core count. 20 replicas on 64-core nodes ask for 1,280 connections, against Postgres' default `max_connections` of 100.
   - **Wait:** there is no acquire timeout, so with the pool exhausted a handler waits as long as its context.
   - **Fix:**
     - A fixed default (for example 10) or one based on `GOMAXPROCS`.
     - `Check` reads `max_connections` and warns when `MaxConns` times an expected replica count could exceed it.
     - A default acquire timeout answered as 503.

8. **[MUST-FIX] [med] Outbound trace context points downstream spans at a parent nobody recorded.** [code]
   - **What happens:** `httpclient` sends a `Child()` of the current trace for each attempt (`httpclient.go:456-459`), and nothing in `modules/otel` records that span. The downstream server span's parent is missing from every backend, so trees break even with `otelbites` installed.
   - **Why it cannot wait:** the open question defers client spans "until an application asks", but propagation is already on by default, so the damage exists now.
   - **Fix:** with no recorder attached, send the current span (`TraceFrom(ctx).Span`) as the parent. Add an `otelbites` hook that records a real client span per attempt.

9. **[MUST-FIX] [med] `storage.S3` and `httpclient.Client` do not fit together, though the docs recommend the pair.** [code]
   - **Limits:** `S3Options.HTTPClient` suggests `httpclient.Client` (`s3.go:81-88`), whose defaults are a 10 MiB response cap and 30 s per attempt (`httpclient.go:60-84`). Both break `Open` and `Put` of objects up to the 1 GiB `MaxSize`.
   - **Retries:** storage never declares its PUT, GET or DELETE idempotent, and a streamed body has no `GetBody`. The retries the docs advertise never apply to writes.
   - **Fix:** storage marks its calls idempotent and sets `GetBody` for seekable bodies of known size. `NewS3` refuses an `*httpclient.Client` whose cap or timeout cannot carry `MaxSize`, with a message saying what to raise.

10. **[WEAK] [high] `Forget` can lose to a `Remember` already running, and the `Store` interface freezes at v0.1.0.** [code]
    - **The race:** `fill` stores whatever `fn` returned without a condition (`cache.go:462-480`). Request A misses and reads the old row. B writes and calls `Forget`. A then stores the old value for its whole ttl.
    - **The gap:** the guide says "Forget after a write" (`guide/caching.md:74`). No test runs `Forget` during a fill, and ADR 0105 does not discuss the race.
    - **Why before the tag:** any fix needs a write only if no tombstone or newer generation exists. That primitive has to go into `Store` before the tag, since ADR 0105 rule 6 forbids growing it after.
    - **Fix:** `Forget` leaves a short-lived tombstone, or bumps a per-key generation, that a running fill checks before storing. At least, document the race and "Forget after commit".

11. **[WEAK] [med] A value already computed is thrown away when only the cache write fails.** [code]
    - **Thrown away:** when `Store.Set` fails after `fn` succeeded, the caller gets an error (`cache.go:476-478`). The upstream call was paid for, and a cache blip becomes a 500.
    - **Computed anyway:** `run()` ignores an error from its re-read and calls `fn` (`cache.go:451-453`), against ADR 0105's "runs no function on a store that is down".
    - **Why the ADR's answer falls short:** it says "wrap the store", but every application would write the same wrapper.
    - **Fix:** when `Get` worked but `Set` failed, return `fn`'s value and log at Warn. Return the re-read's error instead of computing.

12. **[WEAK] [med] A field added to a cached type reads as zero from old entries, silently.** [code]
    - **What happens:** values are decoded leniently with `encoding/json` (`cache.go:186`, `:335`), so only an incompatible change is "logged and replaced". A new field, such as a permission flag, reads zero on every old entry until its ttl ends.
    - **Why the ADR does not settle it:** ADR 0105 rejected an envelope because counters must stay plain text.
    - **Fix:** fold a fingerprint of `T`'s JSON shape into the key of value entries only. That needs no envelope and leaves counters alone.

13. **[MUST-FIX] [med] One job that crashes its process can crash instance after instance, up to 20 times.** [code/doc]
    - **What happens:** a job taken back after its lease is due at once (ADR 0095, "What it fails at"), and `DefaultMaxAttempts` is 20 (`pgjobs.go:74`, `sqlitejobs.go:105`). A job that OOMs is claimed by the next instance and kills it, up to 20 times in quick succession.
    - **Where it stands:** roadmap item 14 lists it, with reading time from Postgres, under Fairly important.
    - **Fix:** it is a safety default and a small change to the rescue statement, so move it before the tag.

14. **[WEAK] [med] SQLite's `synchronous=NORMAL` can lose acknowledged commits, and nothing says so.** [code/doc]
    - **Evidence:** `sqlite.Open` sets it (`modules/sqlite/open.go:155`), and ADR 0122 lists it with no consequence.
    - **What can happen:** in WAL mode with NORMAL, an acknowledged commit can be lost on power loss or an OS crash (from SQLite's documentation, not run here). That can drop an enqueued `sqlitejobs` job, against its at-least-once promise, or a session. Principle 2 says nothing is defaulted in silence.
    - **Fix:** default to FULL for `sqlitejobs`, or for every pool. Or state the trade under "What it fails at", with an option to change it.

15. **[WEAK] [med] The migration checksum hashes raw bytes, so a line-ending change refuses the start with a misleading message.** [code]
    - **What happens:** `Checksum` is `sha256(m.SQL)` (`migrate/migrate.go:43-46`), and `migrate.FS` does not normalise. Git `autocrlf`, or an editor turning `\n` into `\r\n`, refuses the start with "was changed after it was applied".
    - **Why now:** changing the checksum function is free now, but after the tag every applied record must be migrated.
    - **Fix:** normalise `\r\n` to `\n` and trim trailing whitespace before hashing.

16. **[WEAK] [med] Nothing is said about PgBouncer or managed proxies.** [code; ecosystem knowledge, not run here]
    - **What happens:** timeouts are sent as startup parameters (`open.go:115-116`). PgBouncer refuses unknown startup parameters unless `ignore_startup_parameters` lists them. pgx's default statement cache breaks under transaction pooling on older PgBouncer.
    - **Why it matters:** the guide, the reference and ADR 0099 mention neither, so the first deploy behind a pooler fails at `Check`.
    - **Fix:** apply the settings with `SET` in pgx's `AfterConnect`, document `default_query_exec_mode`, and add a refusal or a hint when the pooler's error appears.

17. **[WEAK] [med] A second database cannot use declarations at all.** [doc/code]
    - **What happens:** `Check` prepares every declaration in the binary against the one pool (ADR 0099, line 59). A declaration for an analytics database or another schema fails the start.
    - **Why before the tag:** ADR 0099 waits "until a case shows", but a read replica or second database is common in the ADR 0002 workload, and the fix changes the declaration's shape.
    - **Fix:** an optional binding such as `pg.NewQuery[T](sql, pg.On(analytics))`, with each pool's `Check` preparing only its own declarations.

18. **[WEAK] [med] Constraint errors are told apart by English message text.** [code]
    - **What happens:**
      - 409 against 422 for a foreign key depends on `strings.Contains(pe.Detail, "still referenced")` (`pg.go:201`).
      - `Columns` depend on the prefix `Key (` (`detailColumns`).
      - With a non-English `lc_messages`, a still-referenced delete becomes a 422 with no columns.
    - **Fix:**
      - Decide by the statement's kind (DELETE or UPDATE against INSERT), or by comparing `pe.TableName` with the declaration's table.
      - Read columns from `pg_constraint` by `ConstraintName`, cached at `Check`.

19. **[WEAK] [low] A statement timeout is an anonymous 500.** [code]
    - **What happens:** SQLSTATE 57014 falls to the default branch (`pg.go:189-190`), as does a context deadline. An agent debugging from the output cannot tell a runaway query from a bug.
    - **Fix:** translate 57014 to a 503 or 504 problem, and log that `StatementTimeout` ended it and its value.

20. **[DEEPEN] [high] Metrics cover only HTTP.** [code/doc]
    - **The gap:** observability's open questions list no application metrics, no runtime metrics, and fixed names. `pg.Pool` exposes no pool statistics, `pgjobs` no queue-depth or lag gauge, and `cache` no hit or miss counter (only `Memory.Stats`).
    - **Why it matters:** an agent will add `prometheus/client_golang`, which means a second registry and a second endpoint.
    - **Fix:**
      - Export `runtime/metrics`: standard library only, and cheap.
      - Counters, gauges and histograms declared at Registration, with label sets checked against `MaxSeries`.
      - Built-in series for pool acquire wait, jobs and cache.

21. **[DEEPEN] [med] The HTTP client has no retry budget.** [doc]
    - **The gap:** with 2 to 10 attempts on every layer, a failing dependency multiplies load. A call with no deadline can last 10 × 30 s, plus waits.
    - **Why not wait for the breaker:** the circuit breaker waits for "the key (a host, a route or a name)" (http-client.md). A retry budget caps retries at a ratio of recent calls, as gRPC and SRE practice do, and needs no key per host. It answers the same pile-up more cheaply.

22. **[DEEPEN] [med] The migration tooling is thin next to Flyway, Atlas and strong_migrations.**
    - **What is missing:**
      - A baseline for adopting an existing database.
      - A dry run listing pending versions.
      - A lint for dangerous DDL:
        - `ADD COLUMN` with a volatile default;
        - `SET NOT NULL` without a validated CHECK;
        - `ALTER TYPE`;
        - a rename that running code still uses.
    - **Fix:** principle 2 ("refused before deploy") fits a lint run by the existing `check` command and by `pgtest`.

23. **[WEAK] [low] The SQLite runner is described as missing, and a refusal gives SQLite users Postgres advice.** [code/doc]
    - **Stale docs:** migrations.md's open questions say "a runner for another database (MySQL, SQLite) waits", and ADR 0098 says "Postgres only". `modules/sqlite/migrate.go` and `specs/sqlite-migrate-run` exist.
    - **Wrong advice:** `Set.Behind`'s message (`migrate/migrate.go:87`) tells every user to give the set "beside the pg.Pool" and use `pgmigrate.Run`.
    - **Fix:** make the runner part of the message a parameter.

24. **[WEAK] [low] `pgtest`'s search path falls through to `public`.** [code]
    - **What happens:** `search_path = <schema>, public` (`pgtest.go:73-85`). A table missing from the test's schema resolves to a same-named table in `public`, which another run may have left there. `pgmigrate`'s own tests leave `bites_migrations` in `public` (CLAUDE.md).
    - **Fix:** put only the test schema in the path, with extensions in a dedicated schema, or document the leak.

25. **[WEAK] [low] Module reference pages are not held by any test.** [code]
    - **The gap:** `TestEveryExportedNameHasItsReferenceHeading` (`docs_test.go:437-447`) checks only the core packages. `pg.Pool.Exec`, `Query`, `QueryRow`, `Begin` and `BeginTx` have no heading, although CLAUDE.md says every new exported name fails `go test` until it has one.
    - **Also wrong:** docs-tooling rule 5 lists only `bites`, `bitetest` and `stdhttp`, while the test also covers `migrate`, `idempotency`, `limit` and `realtime`.
    - **Fix:** extend the test to `modules/*` from their own test runs, and correct rule 5.

26. **[WEAK] [low] The design README's ADR column is out of step with the pages.**
    - **What is missing:**
      - Database: 0122 and 0115. The page's Decisions table also lacks 0115, though rule 11 cites it.
      - Observability: 0063 and 0116.
      - Testing: 0086.
      - Specs: 0090, 0091, 0105, 0118 and 0122.
    - **Fix:** hold the column to each page's Decisions table with a test.

27. **[WEAK] [low] Observability contradicts itself on WebSockets.**
    - **The contradiction:** rule 8 describes a built `SocketObserver` recorded by `Metrics`, while the open question "An observer of WebSockets ... is a later decision" says it is not built.
    - **Fix:** reword the question to what is actually left: the socket's context carrying the handshake's trace, and the OpenTelemetry side.
