# The redesign plan: phases, gates and the decisions taken

Decided on 2026-12-03, from [`redesign.md`](redesign.md) (the issues), [`target/API.md`](target/API.md) (the target changes T1 to T22) and [`report.md`](report.md) (what they buy). Every proposal in those documents is taken; this page orders the work and says what each phase must hold before the next starts. The ADRs are edited in place by the phase that changes their rule, never ahead of the code, since an ADR's Decision says the rule as it holds now.

## The four decisions

1. **Scope is stated by options only (T6, I1).** `bites.New(opts...)` and `app.Group(prefix, opts...)` take `Public`, `Policy`, `Use`, `Provide`, `Override`; the `App` and `Group` methods of the same names and the sealed rule go. `Option` and `RouteOption` become one type; an app-only option on a route is refused, naming where it belongs. Default-deny is unchanged: a route whose scope states neither a Policy nor `Public` is refused (ADR 0102), and the app's construction options count as its scope.
2. **A session sends its own cookie (T9).** `Session.Renew` and `Session.Clear` return an error only, and the answer carries the cookie of a session the handler changed, whatever its output type. ADR 0009 is revised to say why: the Session is an Input section, and the cookie is the wire form of a change the handler made to its own input, stated in the code by the `Renew` call, never added by the framework on its own. Nothing else may add to an answer.
3. **The root package is split where a cluster stands alone, not everywhere.** Moved: rate and concurrency limits with their stores to `bites/limit`, idempotency with its store to `bites/idempotency`, and the realtime fan-out (`Topics`, `Broker`, `SocketOwners`) to `bites/realtime`, each in the phase that reshapes it. Kept in the root: the App, routing, Input sections (`Session`, `Opt`, the form and file types, because the Registration compiler must know them), responses, errors, Providers and Policies, auth Providers, `Socket` and `Inbox` (the `WebSocket` route method returns them), the security middleware that are app options (I3), `Sealer` and `Signer`. Why not more: a section or a type a route method returns cannot leave the root without an alias, and an alias hides its methods from `go doc` (I67), which costs an agent more than a shorter autocomplete gains.
4. **Sign-in becomes a module, `modules/auth` (reverses ADR 0104).** Sign-up, log-in with the decoy check and rehash, log-out, the current user, email verification and password reset over `pg`, `pgsession`, `pgratelimit` and `password`, with hooks for what an application decides (what a user row holds, how mail is sent, who is an admin). `bites new -auth` writes only the wiring and the application's user table. Why: the generated flow is the largest program of the study and the one most repeated, and a security fix to generated code never reaches an application that already has it (I77); a module reaches it with an upgrade. ADR 0104 is revised in place, its position moved under "What was rejected" with this evidence.

## ADRs this plan overrides

The owner allowed it on 2026-12-03: an ADR that blocks a refactor whose benefit is larger is annulled. Annulled or revised means edited in place by the phase that changes its rule: the Decision says the new rule, the old position moves under "What was rejected" with the evidence of this folder (the friction logs, `report.md`, the measured cost). Benefit is judged by the four principles in their order; an ADR is never overridden for brevity alone when it holds safety (principle 2 ranks above breadth and brevity).

**Annulled (the rule is reversed):**

| ADR | The rule that goes | Phase | Evidence |
|---|---|---|---|
| 0104 | sign-in is generated code the application owns | 6 | decision 4; a security fix never reaches generated code (I77); the largest program of the study |
| 0113, its "no migrate command" | migrations only at the start of each role | 3 | I78: N instances wait on one lock, a probe can kill one mid-migration, the app role needs DDL rights |
| 0092, its job lock | `JobLock`, `CronOptions.Lock`, `MemoryJobLock` | 1 | I46: one in-memory implementation that does nothing in one process; durable cron is `pgjobs` |
| 0097, its "no JSON helpers" | the client stays at `Do` | 7 | I106: about 14 lines per call, a bites-to-bites problem+json unreadable |
| 0030, its two spellings | `SSE` beside `Events[T]` | 5 | I41: principle 1, one way |

**Revised (the rule stays, its shape changes):**

| ADR | What changes | Phase |
|---|---|---|
| 0009 | a session's cookie, after `Renew` or `Clear`, joins the answer; nothing else may | 6 |
| 0022 | `Middleware` is an interface with a `MiddlewareFunc` adapter and an optional declaration | 1 |
| 0029 | `bites.Main` installs SIGINT and SIGTERM handling and says so | 3 |
| 0048 | scope by options at construction; no sealed rule | 2 |
| 0049 | `HTTPError() *StatusError` in place of the tuple | 1 |
| 0035 | `Inbox` callbacks are given the socket | 5 |
| 0079, 0081 | Components with `app.Add`; brokers are Components | 3 |
| 0080 | no required prefix; `Secret` and `Key` in the core | 3 |
| 0090 | a claim token on `Release` | 1 |
| 0098 | migrations run through the app's Migrator | 3 |
| 0105 | cache reads are generic methods; a lock can be extended | 7 |
| 0072 | one canonical spelling of field prose | 8 |

**Kept on purpose, though the permission would allow it:** 0077 (the four principles: they are what "benefit" is judged by), 0003 (the guards: a number may rise, stated and measured, never by accident), 0102 (default-deny), 0006 and 0019 (the standard library only, no `net/http` in the core), 0008 (nothing pooled reaches user code), 0096 (a rule kept by several actors has a spec), 0021 (constraints are methods, not tags), 0013 (a status is a wrapper type: an interface answer costs an allocation on every request), 0041 (presence is a type), and 0042's default of ignoring unknown query keys (proxies and trackers add parameters; `RejectUnknownQueryKeys` stays the opt-in). Each of these either holds safety or the allocation guard, or was measured against its alternative and the alternative lost; none blocks a change of this plan.

## How every phase is held

A phase is done when all of these hold, and the next does not start before.

- **Agentic DX.** The `target/` programs the phase reaches lose `//go:build ignore`, build, and pass the tests of their `current/` twin ported to the new API, with and without `-race`. Every new exported name has its doc comment (what it holds, what its zero value does) and its reference heading (`docs_test.go`). Every new misuse is a Registration refusal with a row in the refusal table, or a stated reason it cannot be one. A golden list of the exported names of each package (added in phase 0) changes only by the names the phase meant to add or remove.
- **Performance.** `budget_test.go`, the idle-memory tests and the hot-path tests pass unchanged, or the ADR 0003 row states the new number, measured by the method of CLAUDE.md (server and client pinned to separate cores, interleaved runs, the before built from the same commit in the same session), and why. Known before starting: RequestID and the access log on together cost **3** allocations a request, against 2 for either alone (`budget_test.go:937`, the ADR 0032 table), so T22's defaults under `Main` state 3 in ADR 0003 and an option turns the log off for 2. T5 (the limiter name mixed into the key) and T9 (the session cookie read after the handler) must cost no allocation; each gets a budget test before it is merged.
- **Safety.** Default-deny holds (a test registers a route with no Policy under every new scope shape and expects the refusal). Every rule kept by several actors that a phase touches keeps its spec true, calibrated and held by conformance and mutations, with `go test ./...` and `go run ./cmd/mutate <folder>` in `specs/` quoted (ADR 0096). No new default is silent: it is in the doc comment and in the start-up log.

## Phases

**Phase 0: the ground.** A committed `go.work` and module `require` lines at the lowest core each needs, and a release script tagging in dependency order (I112). The exported-name golden lists. `docs/research/api-redesign` stays the record; nothing in the core changes.

**Phase 1: interfaces others implement** (they are the costliest to change after the tag). Store interfaces as request and result structs with the clock from `Now(ctx)`, and a claim token on `Release` (I12, I13; spec `idempotency` gains the plant `ReleaseWithoutToken` and `Lapse.cfg` holds `NoRunBesideARun`); the limiter name mixed by the core and `Options.Name` gone from the stores (T5, I14); `bites/limit` and `bites/idempotency` split out (decision 3). `HTTPError() *StatusError` (I26). Middleware that declares its statuses and placement, the first-party ones built on the same declaration, and `sameCode` deleted (I2). `Broker` capabilities as optional interfaces and a way for `Subscribe` to report a fatal failure (I38). `JobLock`, `CronOptions.Lock` and `MemoryJobLock` removed, with spec `cron-joblock` retired or narrowed (I46). `storage.Store.Put` with `PutOptions` and `Object.ContentType` (I102). One `pg.DB` field across the pg stores and `pgjobs.Options.Notify` as an interface (I90, I47).

**Phase 2: one way to configure.** Scope by options (T6, decision 1), `Requires[T]` (T7), `KeyAuth` and typed security schemes (T8, I74), RequestID, CORS and CSRF as app options (I3), `WithGzip` gone (I70), one options rule and one naming rule across the core and the modules (I54, I55, I56, I60), the route-only no-ops refused (I7), `bites.Options` renamed (I6).

**Phase 3: the lifecycle.** `bites.Main` and `Process` (T1), Components and `app.Add` with migrations, checks, readiness and ordered start and stop (T2), `pg.Open` as a Component (T3), stores as Components (T4), `migrate.Dir` (T16), `config.Load(p)` with no prefix, `bites.Secret` and `bites.Key` in the core (T17, I103, I107), health on by default and nil options as no-ops (T20), the defaults of T22 with their stated number, brokers as Components (T12, I36), a built-in `migrate` command (I78). Specs touched: `pgmigrate-run` (migrations now run through the app).

**Phase 4: inputs and responses.** The `Form` section with a derived `MaxBody` (T13, I20), `CreatedAt` and Location inferred (T15, I30), constructors that make a bad answer unrepresentable (I27), `ETag` on `OK`, `Created`, `Accepted` (I28), a `Header` that never panics (I29), the error constructors completed and the module error-status rule (I31, I32), refusal of a misspelled rule method (I21), `CSV` by rule method (I22), real types in place of the aliases (I67), `bitetest.Clock` methods (I68), no exported mutable global (I69).

**Phase 5: realtime and jobs.** `bites/realtime` with one `Topics` type and a documented local broker (I39, decision 3), `Events` from a topic (T11, I40), `SSE` folded into `Events` (I41), `Resolve` and the gap notice as options (I37, T12), `Inbox` callbacks given the socket (I43), `Send(v)` and `SendEvent` (I42), named close statuses (I45), jobs as generic methods with schedules named by their kind and the zone in the spec (T18, I48, I49, I51), `pgjobs.ID` as the core UUID (I50), checked queue names (I52). Specs touched: `pgjobs-lease`, `pgjobs-limit`, `pgjobs-pause` stay true; `concurrency-limiter` moves with `bites/limit` in phase 1.

**Phase 6: sessions and sign-in.** T9 with the ADR 0009 revision and its budget test, `sessions.Auth` (T9, I73, I76), `password.Check` with `NewHash` (T10, I110), `Seal(ctx, ...)` (I71), `Signer.Sign` unexported (I72), `SignedBy` opening a route in place of its Policy, where a present but bad signature is a 403 and never falls back to the Policy (T14), and `modules/auth` (decision 4) with ADR 0104 revised.

**Phase 7: the data and other modules.** Cache methods and `ExtendIf` (T19, I97, I98, I99), `Table.Delete` and the page names (T21, I93, I100), `SortBy` (I92), a store bound to a transaction as a value (I91), store names by table (I94), the swap table and wiring facets (I95, I96), the HTTP client interface for S3 and JWKS, S3 credential providers, typed JSON in `httpclient`, the `otel` rename, JWT audiences and issuers, password legacy hashes (I104 to I111). Spec touched: `cache-lock` (a lock that can be extended).

**Phase 8: tooling and the skeleton.** The skeleton's dispatcher and checks in a module with a version marker on generated files (I77), the TypeScript client's stable result and call options (I79), `docsui` pinned and reading the document's path from the app (I80), OpenAPI info fields and one prose spelling (I81, I82), one CLI shape (I83, I84), `bitetest` naming, status assertions and a multipart helper (I85), one `stdhttp.Mount` (I86), MCP tool names (I87), migration collisions caught by the skeleton's test (I88), the examples rewritten.

**Phase 9: the rest and the check.** The NITs left in `redesign.md`; the guide, reference, design pages, glossary and refusal table brought to the new API; then the study run again: fresh agents write the six programs on the new API with friction logs, measured by `measure.sh`, against the 1,003 lines and about 45 unwritten rules of today. The target is the 708 lines and about 18 rules the hand-written target reached, with no compile error from a guessed name.
