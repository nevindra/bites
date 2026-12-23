# `bites vet` reads the source for the mistakes the compiler and `app.Check` cannot see

[ADR 0007](0007-mistakes-are-refused-at-registration.md) refuses a mistake at Registration when the types show it. A few mistakes live in the body of a function, which Registration never reads: a location written as a string for `InvalidAt`, a `OneOf` returned with no variant, a status a handler returns that its route does not state. Each was a run-time 500, a stale location in a 400 or a document that says less than the server does, found by whoever sent the request that reached it. Principle 2 asks that a misuse that can be caught is caught with a message that says what to change. Decided 2026-12-13 ([issue 7](https://github.com/nevindra/bites/issues/7)), built the same day in `internal/vet`, with a program of planted mistakes under `internal/vet/testdata` and one with none.

**Decision.**

- **`bites vet [-json] [-dir path] [packages...]`** checks the packages, `./...` by default, and prints `file:line:col: check: message`, one a line, or a JSON array. It exits 0 with no finding, 1 with findings and 2 when the packages cannot be read. `bites mcp` gives it to an agent as the `vet` tool ([ADR 0115](0115-bites-mcp-gives-a-coding-agent-the-routes-the-schema-the-readiness-and-the-docs-of-the-version-an-application-uses.md)).
- **It is standard library only** ([ADR 0006](0006-no-third-party-dependency-in-the-core.md)). `go list -export` names the files and the export data of every dependency, `go/parser` reads the application's files and `go/types` checks them against that data.
- **Nine checks.**

| Check | Reports |
| --- | --- |
| `path-params` | a `{name}` of a route's pattern, its Router's prefix included, with no `path:"name"` field, and a field with no `{name}` |
| `invalid-at` | a constant `InvalidAt` location the route's Input does not have, in the handler or in `Validate`; an untagged member is compared as the app's naming policy names it |
| `invalid-outside-validate` | `bites.Invalid` called in a function no `Validate` method reaches, where the Input is a copy and the pointer turns into a 500 |
| `context-cause` | `context.Cause` called instead of `bites.Cause` in an HTTP handler, middleware, provider, policy, or a callee reachable from them in a package importing `bites` (ignoring non-HTTP packages, background job handlers, and comparisons against `pg/jobs.ErrStopping` or `sqlite/jobs.ErrStopping`), which hides `bites.ErrClientGone` |
| `oneof-zero` | a `OneOf` returned with a nil error as a zero literal or a variable never written |
| `error-status` | an error status a handler returns, by constructor, `WithCode` chain, `%w` wrap, package variable or a single-status helper in the checked packages, that its route does not state (once per route and status) |
| `content-type` | a `bites.File` literal, which names no file, and a `bites.Bytes` literal with no `ContentType` |
| `retired-method` | a retired pre-v0.1.0 constraint or config method (`Length`, `Range`, `Items`, `Members`, `MultipleOf`, `ExclusiveMin`, `ExclusiveMax`, `Unique`, `Pattern`, `Format`, `Values`, `Check`, `Example`, `ServerOnly`, `Defaults`, `WireNames`) with its retired signature on a type reachable from a route Input or Output, WebSocket `Inbox`/`Socket`, `realtime.Topics`, or `config.Load`, naming the struct tag to write instead |
| `dropped-task` | a `job.Every`, `job.Cron` or `job.Worker` that is a statement of its own or assigned to `_`, a Task no `app.Manage` is given, which never runs ([ADR 0079](0079-services-start-after-the-app-binds-and-stop-in-reverse-around-shutdown.md)) |

- **A finding must be certain, so what cannot be read is skipped.** A Router from a function parameter with several callers, a prefix that is not a constant, options built at run time, a middleware that may answer a status, a custom `Naming` and a type that decodes itself each turn the affected check off for that route, without a finding. A false finding teaches an agent to ignore the tool.
- **An untagged member is compared with the name the app's policy gives it, exactly.** The packages are read for what they give `bites.Options.Naming`, with `bites.SnakeCase` for an app given none. When exactly one of `SnakeCase` and `CamelCase` is in use, `body.firstName` is reported for a `first_name` member ([ADR 0011](0011-one-naming-policy-for-wire-names.md)). The comparison ignores case, `_` and `-` when both are in use, when no `bites.New` is in the packages, or when the Options of one are not a literal there; a policy of the app's own, or a `Naming` that cannot be read, accepts any name. A tagged member is compared by its tag.
- **`bites.Invalid` is allowed in `Validate` and in what it reaches**: a function or method given the Input, or a pointer into it, directly or through others. What the source does not show counts as reached: a call through an interface reaches every method of that name, and a call of a func value reaches every function the packages use as a value. A function given nothing of the Input stays reported. An application's own `source_rules_test.go`, which has no types, follows the names `Validate` leads to instead and lets more through.
- **The statuses the framework states itself are never reported**: 400, 401, 500 and 503 on every route, 413 and 415 with a body, 403 with a policy, 412 and 416 with a `File`, each known first-party middleware's own statuses (`limit.Rate` 429, `limit.Concurrency` 503, `middleware.CSRF` 403, `idempotency.New` 400, 409, 422 and 503), and 403, 409, 422 and 429 where an unrecognized middleware may declare answers ([ADR 0069](0069-the-api-document-states-what-a-routes-providers-and-middleware-ask-and-answer-and-a-route-can-be-left-out.md)).
- **An application `bites new` writes has no finding**, with and without `-auth`, held by `cmd/bites`'s test of the generated application.

**What it costs** ([ADR 0003](0003-the-trade-budget.md)): none of the four axes. It is a program apart from the engine and adds nothing to a request.

**Refusals**: none. It reports; it changes no rule of Registration.

**Spec: none.** One process reads files; no rule is kept by several actors.

**What it fails at.**

- **It is not a `go vet` analyzer.** `go vet -vettool` needs `golang.org/x/tools`, which the core does not take, so it is run by name.
- **The application must compile**, and test files are not read.
- **It does not follow values far.** An error held in a local variable, a status from a helper that branches across several statuses or whose status depends on an argument that is not a constant, or from an error a repository returns, an `InvalidAt` location built from strings or by a helper the handler calls, and a `File` made empty inside a helper are not seen. `bites vet`'s usage and the reference say so, so a clean run is not read as a proof. When a test reaches them through `bitetest`, an `InvalidAt` location the route lacks fails the test ([ADR 0021](0021-validation-is-a-method-and-a-few-constraint-types.md)), while an unlisted error status is logged at Warn once per route and status ([ADR 0069](0069-the-api-document-states-what-a-routes-providers-and-middleware-ask-and-answer-and-a-route-can-be-left-out.md)) and passes the contract check under the document's `default` response ([ADR 0126](0126-bitetest-holds-every-answer-to-the-api-document.md)).
- **A `Stream`'s empty `ContentType` is not checked**, only `Bytes` and `File`.

**What was rejected.**

- **`golang.org/x/tools/go/analysis`** in the root module, which would have given `go vet` integration and editor support: a third-party dependency in the core. A module of its own would leave `bites mcp`, which is in the core, without the tool.
- **Refusing these at Registration.** Registration sees types and values, not function bodies.
- **Reporting what might be wrong**, such as any status from an error it cannot trace: an agent cannot fix a finding that is not true.
- _Allowing `bites.Invalid` only lexically inside `Validate`_ ([issue 212](https://github.com/nevindra/bites/issues/212)). `Validate` calling `in.check()` answers a correct 400, since the pointer is still into the Input, and both `bites vet` and every scaffolded application's test reported it.
- _Comparing every untagged member with case and `_` ignored_ ([issue 212](https://github.com/nevindra/bites/issues/212)). It passed `body.firstName` for `first_name`, the mistake the check exists for.
