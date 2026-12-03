# The readable API: how it is built

The implementation plan for [`API.md`](API.md), argued in [`decisions.md`](decisions.md). Written on 2026-12-03 at `7f6480f`. It replaces the unbuilt phases 2, 3, 6, 8 and 9 of [`../plan.md`](../plan.md) (phases 0, 1, 4, 5 and 7 landed as waves 1 to 3); where the plan and this page differ, this page holds.

## What the six programs say before anything is built

The six programs of the study, rewritten on [`API.md`](API.md) in `readable/<app>/`, with the behaviour of `target/<app>/` and `current/<app>/` and a test file each. Counted by the method of [`../measure.sh`](../measure.sh): lines of code without blank lines, comments and test files; distinct imports; distinct exported framework names spelled. `measure.sh` hard-codes `current target` and its own folder, so it was not edited: a copy with the sides `current target readable` was run, with its package list extended by the packages the redesign added (`realtime`, `limit`, `auth`, `idempotency`, `httpclient`), applied to all three sides alike. With the original list the names column reads 175, 157 and 122.

| program | current code | target code | readable code | current imports | target imports | readable imports | current names | target names | readable names |
|---|---|---|---|---|---|---|---|---|---|
| hello | 49 | 36 | 45 | 7 | 2 | 6 | 5 | 7 | 3 |
| crud | 160 | 113 | 106 | 16 | 7 | 11 | 32 | 26 | 21 |
| auth | 258 | 183 | 170 | 22 | 12 | 17 | 62 | 50 | 40 |
| upload | 155 | 96 | 90 | 12 | 5 | 9 | 24 | 26 | 22 |
| realtime | 143 | 90 | 91 | 11 | 6 | 10 | 17 | 19 | 16 |
| jobs | 238 | 190 | 195 | 19 | 14 | 17 | 41 | 35 | 31 |
| **total** | **1,003** | **708** | **697** | **87** | **46** | **70** | **181** | **163** | **133** |

Test files: 470 lines in `current/`, 275 in `readable/` (`target/` has none). Read with it: the readable programs spend 6 to 7 lines and 4 imports per `main` on `signal.NotifyContext` and `log.Fatal`, which `target/` hid in `bites.Main` (D8); without them readable is about 40 lines and 24 imports below target. The gain the table does not show is where the lines are: no rule types, no `Defaults` maps, no `string(...)` conversions, no `Path`/`Query` sections, no closures to build a link, and a sign-in of 7 lines. Whether an agent writes these programs right the first time is what the last wave measures.

## How the work is held

**Ownership.** Each agent owns the files listed for it and edits nothing else. A file in no list is frozen for the wave. Agents run in their own worktrees (`isolation: worktree`); the lead lands each result onto `master` in the order given, with no branch pushed, and nothing is committed unless the owner asks (the owner's rule 1).

**Shared files, add-only.** These are touched by several agents, each only by adding:

- `budget_test.go`: a new case may be added; an existing case's number is changed only by the lead, with its row of ADR 0003 stating the new number and the measurement.
- `GLOSSARY.md`: new words appended under their letter (Router, Component, Credential, source tag); wave 5's docs agent removes the words that died.
- `docs/reference/README.md`: index lines appended.
- `testdata/surface/<pkg>.txt`: each package's agent regenerates its own file. `bites.txt` and `bitetest.txt` are shared by several agents in waves 1 and 2: no agent writes them; each lists in its report the lines it adds and removes, and the lead regenerates the file after landing the wave and checks the diff equals the union of the lists.
- `refusal_test.go`: wave 0 splits it into the harness (`refusal_test.go`, helpers only) and one file per area (`refusal_input_test.go`, `refusal_route_test.go`, `refusal_policy_test.go`, `refusal_output_test.go`, `refusal_socket_test.go`, `refusal_middleware_test.go`), each owned by one agent per wave.
- `docs/adr/*.md`: every ADR has exactly one owner, in the table at the end.

**The gates of every wave**, run by the lead on the landed tree, quoted in the wave's report:

1. `go vet ./...` and `go test ./...` at the root, and `go test -race ./...`.
2. Every module touched, from its folder: `go vet ./...`, `go test ./...` and `go test -race ./...`, with `BITES_PG_URL=postgres://postgres:pg@127.0.0.1:55433/postgres`, `BITES_REDIS_URL=redis://127.0.0.1:56379`, `BITES_S3_URL=http://bites:bitesbites@127.0.0.1:59000` set, so nothing is skipped.
3. Every spec a wave touches: in `specs/`, `go test ./...` and `go run ./cmd/mutate <folder>`, both outputs quoted (ADR 0096).
4. The budget tests (`budget_test.go`, the module `*_budget_test.go`), the idle-memory tests and the hot-path tests, without `-race`.
5. The surface goldens: each `testdata/surface/*.txt` differs from the last wave only by the names [`API.md`](API.md) adds and removes for that package.
6. `docs_test.go`: every new exported name has its reference heading; every link resolves.
7. The `readable/<app>/` programs the wave reaches are copied to a scratch module with the build tag removed and must build and pass their tests against the landed tree (the program, not the API, is fixed: a difference is a defect of the wave or of `API.md`, decided and written down).

## Wave 0: the ground (3 agents, parallel)

Nothing here changes the public API.

- **0A, the `synctest` probe** (sonnet). Owns `docs/research/synctest/` (its own `go.mod`). Runs the in-memory engine, a WebSocket heartbeat on the timer wheel, a `pgjobs` lease and a cache TTL inside `testing/synctest.Test`; reports which hold (D16).
- **0B, the before** (sonnet). Owns `bench/result/readable-before/` and `docs/research/readable-before/`. Builds `7f6480f` and records, by the method of CLAUDE.md (server on cores 2,3,10,11, client on 4-7,12-15, source addresses 127.0.0.2 to .5, three interleaved runs with spread): allocations per request of every budget case, memory per idle connection and per idle WebSocket (marginal 10k to 20k, RSS and heap plus stack), throughput and p99 of the reference workload.
- **0C, the contracts** (opus). Owns `refusal_test.go` and the new `refusal_*_test.go` (the split above, behaviour unchanged), `testdata/compilefail/` with a test that runs `go build` on each program there and expects its error (skipped, saying so, without a `go` binary), and `internal/contract/contract.go`: the internal types wave 1's agents meet at, with no behaviour (`wire.FieldRules`, the parsed form of one field's `validate`, `pattern`, `default` and `example` tags; the hook a Router uses to record a pending route; the hook `NewSessions` uses to register Providers). Gate: all of the above, unchanged numbers.

## Wave 1: the Registration engine (3 agents, parallel; lands 1A, then 1B, then 1C)

Everything after declares tags, uses Routers or is started by `Manage`, so this lands first.

- **1A, rules as tags** (opus). Owns `internal/wire/`, `internal/jsoncodec/`, `internal/openapi/`. Parses `validate`, `pattern`, `default`, `example` into `wire.FieldRules` with every refusal of [`API.md`](API.md) section 1 (unknown word with the nearest, a rule unfit for the type, malformed arguments, `gte`, `lte`, `required`, `omitempty`); gives a constrained field its own `dnode` outside the type memo (D1's cost note); `oneof` as a per-field enum; `readonly`; `dive`; the document's `minLength`, `enum`, `pattern`... from field rules. Removes the type-level rule methods' readers (`Length`, `Range`, `Items`, `Members`, `MultipleOf`, `ExclusiveMin`, `ExclusiveMax`, `Unique`, `Pattern`, `Format`, `Values`, `Check`, `Example`, `ServerOnly`) and keeps `Discriminator`, `JSONSchema`, `UnmarshalText`. ADRs: 0021, 0083, 0076. Reference: `input.md` (rules part). Budget: the typed-JSON cases stay at 2 (`budget_test.go:186`, `:286`), including a new case with tag rules on every field.
- **1B, sources as tags** (opus). Owns `compile.go`, `tags.go`, `rulename.go`, `constraint.go`, `validate.go`, `presence.go`, `form.go`, `multipart.go`, `upload.go`, `querymap.go`, `decode.go`, `wire.go`, `naming.go`, `refusal_input_test.go`, and their `_test.go` files. Flat tagged Inputs grouped into the same `textSection` plans with offsets from the Input base (D2's cost note); `Body` and `Form` by name with `form` tags; `,comma`; the unknown-tag-key refusal; `Validate` on the pointer receiver; `Invalid[F]` by pointer and `InvalidAt`; `FormFile` fields renamed, `Ext`; `Upload.NextPart`; `NonEmpty`, `PositiveInt`, `PositiveInt64`, `Dimensions`, `CommaSeparated` removed. ADRs: 0010, 0011, 0041, 0042, 0044, 0012. Reference: `input.md` (sources part), `errors.md` (Invalid). Guides: `requests.md`, `validation.md`, `forms-and-uploads.md`. Budget: every existing case unchanged; a new case for a flat Input with path, query and header fields.
- **1C, Routers, `Check`, `Options`, `Manage`** (opus). Owns `app.go`, `register.go`, `route.go`, `run.go`, `service.go`, `health.go`, `static.go`, `refusal.go`, `cron.go`, `cronspec.go`, `proxies.go`, `tls.go`, `rlimit_*.go`, `tmpfs_*.go`, `uploaddir.go`, `refusal_route_test.go`, the route-registration half of `openapi.go` (`App.OpenAPI` moving to `Router.OpenAPI`; 1A owns `internal/openapi/`), `testdata/compilefail/`, and their tests. `Router` with `Public`, `Require(p, more...)`, `Group`, `Use`, `UseEach`, `Provide` hook (body in 2A); Registration deferred to `Check` with `RegistrationErrors`; the `sealed` rule deleted; `bites.Options` with every field and the 22 `With*` removed; `ListenAndServe`, `Serve`, `TLS`, `ListenUnix`; `Manage` with the five facets, `Task`, `Every`, `Cron`, `Worker`; `Health.Off`; `Route.URL(in)` and `Route.Info`. Compile-fail programs: a route on `App`, `Require()` with no policy. ADRs: 0007, 0048, 0102, 0029, 0068, 0079, 0052, 0024, 0026. Reference: `app.md`, `policies.md` (Routers). Guides: `routing.md`, `getting-started.md`, `deploying.md`. Budget: unchanged (Registration only).

**Order inside the wave.** 1A and 1B meet at `wire.FieldRules` from 0C; 1B and 1C meet at `compileInput(t reflect.Type) (*inputPlan, error)`, whose signature stays. The lead lands 1A, runs gates 1 and 4; lands 1B; lands 1C; then runs every gate. The non-test files of `readable/hello` must build after wave 1.

## Wave 2: the rest of the core (5 agents, parallel)

- **2A, policies, Providers, credentials, secrets** (opus). Owns `policy.go`, `provide.go`, `auth.go`, `signed.go`, `seal.go`, a new `secret.go`, `refusal_policy_test.go`. `Policy`, `Allow`, `Authenticated`, `APIKey`, `BearerToken`, `SignedURL`, `AnyOf`, `ErrNoCredential`; `Provide[T, D]` with `(ctx, D)`; `BearerCredential`, `BasicCredential`, `APIKeyCredential`; `Secret`, `Key`, `ParseKey`; `SignURL(route, in, exp)`; the auth providers, `SecurityScheme` and `Signer.Sign` removed. ADRs: 0054, 0101, 0107, 0023, 0108. Reference: `policies.md`, `providers.md`, `security.md`. Guides: `policies.md`, `providers.md`, `security.md`.
- **2B, sessions** (opus). Owns `session.go`, `internal/sessionhook/`. `NewSessions(app, o)` providing `Session[T]` and `T`; `Get`, `Set`, `Clear` saved after the handler; the store failure answered as a named 500. ADRs: 0009, 0056. Budget: a new case for a route with a session that is read and one that is `Set`, each at the number of today's session route, measured before and after (D10's gate). Starts from 0C's hook; lands after 2A.
- **2C, answers and errors** (sonnet). Owns `output.go`, `outplan.go`, `problem.go`, `stream.go`, `etag.go`, `conditional.go`, `file.go`, `oneof.go`, `refusal_output_test.go`. Printf constructors, `WithCode`, `RegistrationErrors` printing, `Stream.ContentType`, `Events.Run`, `CreatedAt` and `StatusError.With` removed. ADRs: 0013, 0030, 0049, 0088. Reference: `responses.md`, `errors.md` (constructors). Guides: `responses.md`, `errors.md`, `streaming.md`, `files.md`, `conditional-requests.md`.
- **2D, WebSockets and realtime** (opus). Owns `websocket.go`, `internal/ws/`, `internal/wheel/`, `internal/realtimehook/`, `realtime/`, `refusal_socket_test.go`. `Inbox[Msg]`, `SendOnly`; brokers as Components (`Ready`, `Run`). Gate before landing: memory per idle WebSocket against 0B's number, by its method; if it rises, the fallback of D12 (callbacks keep the socket parameter) and say so. ADRs: 0035, 0036, 0047, 0081. Reference: `websocket.md`, `realtime.md`. Guide: `websockets.md`.
- **2E, middleware and observing** (sonnet). Owns `middleware.go`, `middlewareinfo.go`, `mwhook.go`, `firstparty.go`, `requestid.go`, `timeout.go`, `cors.go`, `csrf.go`, `secheaders.go`, `compress.go`, `decompress.go`, `accesslog.go`, `metrics.go`, `observer.go`, `trace.go`, `logger.go`, `refusal_middleware_test.go`. Placement `First` for `RequestID`; `Timeout` as a route option; `Problem` removed; `AddLogAttrs(ctx, ...)`. ADRs: 0022, 0032, 0031, 0053, 0057, 0059, 0060. Reference: `middleware.md`, `observability.md`. Guides: `middleware.md`, `first-party-middleware.md`, `observability.md`.

The lead lands 2A, 2B, 2C, 2E, then 2D (its memory gate is the slowest). After wave 2 the non-test files of `readable/hello` and `readable/realtime` build; their tests wait for wave 3's `bitetest`.

## Wave 3: bitetest and the modules (7 agents, parallel; each module is its own `go.mod`)

- **3A, bitetest** (sonnet). Owns `bitetest/`. `New`, `Client` and its methods, `Expect`, `ExpectInvalid`, `ExpectHeader`, `JSON[T](r)`, `PostForm`, `Form`, `File`, `Dial`, `Read[T]`, `ExpectNothing`, `Frame`, `FrameKind`, `Events`, `Shutdown`, `Key`, `ActingAs(c, ...)`; `Start`, `Server`, `WSRequest`, `Quiet`, `Pending`, `ReadJSON`, `Message`, `Kind` removed. ADRs: 0027, 0074, 0086. Reference: `bitetest.md`. Guide: `testing.md`. Every `_test.go` in the root that used `bitetest.Start` is ported by the lead with a mechanical rewrite listed in 3A's report.
- **3B, pg and migrations** (sonnet). Owns `modules/pg/` (with `pgtest/`), `modules/pgmigrate/`, `migrate/`. `Open(url, o) *Pool` as a Component, `FeedQuery`, `PageQuery`, `Fetch` taking them, `ExecOne`, `pgtest.Open`, `pgtest.Migrate`, `migrate.FS(name, fsys, dir)`, `Set.Migrations`. Spec: `pgmigrate-run` (migrations now run through the Pool). ADRs: 0098, 0099. Reference: `pg.md`, `pgmigrate.md`, `migrate.md`. Guides: `database.md`, `migrations.md`.
- **3C, jobs and cache** (sonnet). Owns `modules/pgjobs/`, `modules/cache/`, `modules/pgcache/`, `modules/rediscache/`. `pgjobs.New(db)`, `NewWith`, `Worker()` as a Component; `Lock(ctx, key, ttl)`, `TryLock`, `Exclusive()`; stores take one DB. Specs: `pgjobs-lease`, `pgjobs-limit`, `pgjobs-pause`, `cache-lock`. ADRs: 0092, 0095, 0105, 0093 (the cache half). Reference: `pgjobs.md`, `cache.md`, `pgcache.md`, `rediscache.md`. Guides: `background-jobs.md`, `caching.md`.
- **3D, storage, password, httpclient, jwt** (sonnet). Owns `modules/storage/`, `modules/password/`, `modules/httpclient/`, `modules/jwt/`. `NewLocal(dir)` as a Component, `NewLocalWith`, `PutFile` on every store. ADRs: 0106, 0100, 0097, 0062. Reference and guides of each.
- **3E, the stores, limits and brokers** (sonnet). Owns `modules/pgsession/`, `modules/redissession/`, `modules/pgratelimit/`, `modules/redisratelimit/`, `modules/pgnotify/`, `modules/natsbroker/`, `limit/`, `idempotency/`. One required DB or client, `NewWith` for knobs, Components with their migrations and sweeps. Specs: `idempotency`, `concurrency-limiter`. ADRs: 0055, 0082, 0085, 0090, 0091, 0094, and 0093 (the session and limit half, after 3C lands; 3E appends its paragraph). Reference and guides of each (`limits.md`, `idempotency.md`).
- **3F, config** (sonnet). Owns `modules/config/`. `Load[T](Sources)`, `Process()`, `env`, `default`, `validate`, `flag` tags read with 1A's `wire.FieldRules`, `File`, `Secret` alias. ADR: 0080. Reference: `config.md`. Guide: `configuration.md`.
- **3G, stdhttp and the small modules** (sonnet). Owns `stdhttp/`, `modules/otel/`, `modules/docsui/`, `modules/brotli/`, `modules/zstd/`. `stdhttp.Handle(router, pattern, h)`; the others ported to `Options` and Routers. ADRs: 0019, 0018, 0063, 0071. Reference and guides of each (`mounting-net-http.md`, `api-docs-ui.md`).

After wave 3 every `readable/` program except `auth` builds and passes, with Postgres for `crud`, `jobs` and the database half of the others.

## Wave 4: sign-in and descriptions (2 agents, parallel)

- **4A, modules/auth** (opus). Owns `modules/auth/` (new `go.mod`). `Email`, `Options[A]`, `New`, `Accounts.Attempt`, `Accounts.Hash`, `ErrInvalidCredentials`; a test per choice in `Attempt`'s doc comment (decoy timing within the spread of a known-email check, one 401, the limit, the logged rehash failure). ADR: 0104 revised. Reference: `auth.md` (new). Guide: a section of `security.md` handed back to 2A's page by adding only.
- **4B, descriptions from comments** (sonnet). Owns `cmd/bites-doc/`, `internal/docgen/`. Reads anonymous structs and embedded fields, refuses a stale generated file in a test the skeleton runs. ADRs: 0020, 0072. Guide: `doc-comments.md`.

After wave 4 all six `readable/` programs build and pass.

## Wave 5: what a model reads (6 agents, parallel)

- **5A, the skeleton** (opus). Owns `cmd/bites/` (templates, `main.go`, `mcp.go`, `ts*.go` and their tests, `testdata/`). `bites new` and `bites new -auth` written on the new API: `main.go` as D8, no `appOptions` ladder, `notes.go` as `readable/crud`, `auth.go` on `modules/auth`, tests on `bitetest.New`; `cli.go` and `check.go` shrink to the roles switch and a `check` command that calls `app.Check` (S40's module is not made: D8 leaves roles to `main`), measured in lines before and after. Skills and `AGENTS.md.tmpl` rewritten. ADRs: 0103, 0113. Guide: `new-application.md`.
- **5B, examples** (sonnet). Owns `examples/`. `chat`, `described`, `shop`, `users` rewritten; each builds and passes with Postgres.
- **5C, the guides a newcomer reads first** (sonnet). Owns `docs/guide/README.md`, `getting-started.md`, `handlers.md`, `deploying.md`, `releasing.md`, `documentation-site.md`, and the root `README.md`. Every code block compiled by extracting it to a scratch module.
- **5D, a sweep of every other guide** (sonnet). Owns nothing; reads every page under `docs/guide/` written by waves 1 to 4 and reports a defect to the lead, who sends it to the page's owner. Checks that every code block compiles against the landed tree.
- **5E, design pages and glossary** (sonnet). Owns `docs/design/`, `GLOSSARY.md` (the removals). Each design page joins the revised ADRs of its topic.
- **5F, the agent files** (sonnet). Owns `AGENTS.md`, `CLAUDE.md`'s "rules a change is held to" list (by adding the compile-time default-deny), `.claude/skills/` of the repository if present. Proposes, the owner decides, because these files are the owner's.

## Wave 6: the proof (1 lead agent, then 3 study agents)

- **6A, the axes** (sonnet, run by the lead). On the final tree and against 0B's before, same machine, same session, by the CLAUDE.md method: every budget case (2 for a typed JSON request, 3 with its done channel), memory per idle connection and per idle WebSocket (marginal 10k to 20k), throughput and p99 of the reference workload, three interleaved runs with spread. A margin inside the spread is "unchanged". Any number that moved has its ADR 0003 row edited with the measurement under `bench/result/readable/`. The six `readable/` programs lose `//go:build ignore` in a scratch copy and pass with and without `-race`.
- **6B, the six-program study again** (one Opus agent, one Sonnet agent, fresh, as [`../blind/`](../blind/) was run). Each is given only the six tasks of the original study, the module path, and the tools `go doc` and the compiler; it never reads `docs/`, `examples/`, `cmd/bites/templates/` or this folder. It writes the six programs with their tests, runs them, and logs every compile error, every Registration refusal and every failed test in `FRICTION.md` with the message it read and what it changed. Owns `docs/research/readable-study/<model>/`.
- **6C, the measure** (sonnet). Owns `docs/research/readable-study/report.md`. Counts by `measure.sh`'s method and reports, per program and model: first-try compile (errors before the first build passes), first-try Registration (refusals before `Check` passes), first-try tests, the number of rounds to green, lines, imports and names, against `current/` (1,003 lines and about 45 unwritten rules in the original friction logs) and `readable/` (697 lines). The target for v0.1.0: no compile error from a guessed name, and every refusal fixed in one round from its message alone. A guessed name that recurs in both models is a defect of `API.md`, reported to the owner with the shape both wrote.

## ADR owners

| ADR | Owner | | ADR | Owner |
|---|---|---|---|---|
| 0003 rows | lead | | 0062 | 3D |
| 0007, 0024, 0026, 0029, 0048, 0052, 0068, 0079, 0102 | 1C | | 0063, 0071, 0018, 0019 | 3G |
| 0009, 0056 | 2B | | 0072, 0020 | 4B |
| 0010, 0011, 0012, 0041, 0042, 0044 | 1B | | 0080 | 3F |
| 0013, 0030, 0049, 0088 | 2C | | 0081, 0035, 0036, 0047 | 2D |
| 0021, 0076, 0083 | 1A | | 0082, 0085, 0090, 0091, 0094, 0055 | 3E |
| 0022, 0031, 0032, 0053, 0057, 0059, 0060 | 2E | | 0092, 0095, 0105, 0093 | 3C (0093 shared with 3E, appended) |
| 0023, 0054, 0101, 0107, 0108 | 2A | | 0097, 0100, 0106 | 3D |
| 0027, 0074, 0086 | 3A | | 0098, 0099 | 3B |
| 0103, 0113 | 5A | | 0104 | 4A |

Each owner edits its ADRs in place as CLAUDE.md says: the Decision states the rule as it now holds, the replaced position moves under "What was rejected" with the evidence of [`decisions.md`](decisions.md), and the design page of the topic is told (5E joins them).

## Agents per wave

| wave | agents | models | lands when |
|---|---|---|---|
| 0 | 3 | sonnet, sonnet, opus | the probe, the before and the contracts are in |
| 1 | 3 | opus | 1A, 1B, 1C landed in order and every gate passes; `readable/hello` builds |
| 2 | 5 | opus (2A, 2B, 2D), sonnet (2C, 2E) | the session budget and the idle-socket number are measured and stated |
| 3 | 7 | sonnet | every module's gates pass with Postgres, Redis and MinIO; five programs build |
| 4 | 2 | opus (4A), sonnet (4B) | all six programs build and pass |
| 5 | 6 | opus (5A), sonnet | every guide's code compiles; the skeleton's own tests pass |
| 6 | 1 + 3 | sonnet lead; opus and sonnet writers; sonnet measure | the axes are quoted and the study is reported |

27 agents in all, 30 with the study. Opus is used where the work is the Registration engine, the policy and session rules, the socket memory or the skeleton every agent copies; everything else is Sonnet.
