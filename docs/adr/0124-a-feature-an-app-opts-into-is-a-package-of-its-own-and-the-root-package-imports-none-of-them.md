# A feature an app opts into is a package of its own, and the root package imports none of them

**Decision.** The root package `bites` holds what every handler and every app is written with: the App, Routers, routes, Inputs, outputs, errors, Providers, policies, the middleware types (`Middleware`, `Request`, `Response`, `Next`), Observers, the lifecycle and the settings. A feature an app chooses to use is a package of the core module (decided for [issue #4](https://github.com/nevindra/bites/issues/4), 2026-12-13):

| Package | What it holds |
|---|---|
| `session` | `NewSessions`, `Session[T]`, `SessionStore` and its two extensions |
| `seal` | `Sealer[T]`, `Signer`, `SignedURL` |
| `middleware` | `CORS`, `CSRF`, `SecurityHeaders`, `RequestID` |
| `job` | `Every`, `Worker`, `Cron` and the `Task` they return |
| `observe` | `AccessLog`, `Metrics`, `ServeMetrics`, `Trace` and the trace context functions |

**The dependency points one way.** Each of these packages imports `bites`, and `bites` imports none of them, as `limit` and `idempotency` already do. What a package needs of the core that no application should reach is an internal package the root fills in when it is imported (`internal/corehook`, `internal/jobhook`, `internal/mwhook`, `internal/sessionhook`), so the split adds no exported name to the root.

**What stays in the root, though it reads like one of them.** `Options.TraceContext` is a field of `Options`, so its type `TraceContext` is the root's, and the core parses `traceparent` itself (`internal/traceparent`, shared with `observe`). `Observer`, `SocketObserver`, `Outcome` and the event types are the hook `Options.Observers` takes, so they are the root's and `observe` holds implementations. `bites.Logger`, `AddLogAttrs`, `Text`, `Cookie` and the policies `APIKey`, `BearerToken` and `Authenticated` are used with no optional feature.

**There is one spelling.** The root keeps no alias and no forwarding function for a moved name: the old name is a compile error. Two methods became functions, because a method of a root type cannot take a type the root may not import: `Router.ServeMetrics(path, m)` is `observe.ServeMetrics(router, path, m)`, and `Request.SetTrace(t)` is `observe.SetTrace(req, t)`.

**What it costs.** `modules/pg/session`, `modules/redis/session` and `modules/sqlite/session` are also named `session`, so a program with a session store imports one of them with an alias (`pgsession`), as it already does for `pgcache` and `rediscache` ([ADR 0070](0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md)). An agent that writes `bites.CORS` from memory of an older version is told only that the name is undefined. A refusal that starts with a constructor's name now names it with its package where the reader would type it.

**Axes.** Allocations and memory per idle connection do not move: the budget tests of [ADR 0003](0003-the-trade-budget.md) moved with their features and hold the numbers they held. The golden file of the root's exported surface went from 758 lines to 627. No rule kept by more than one actor changes, so no spec does.

**Refusals.** None new. Every refusal these features had is made by the same checks, and the rows of the refusal tables stay. `middleware.CSRF` and the session cookie check still find each other through what the middleware declares, not through its type.

**What was rejected.** Keeping the names in the root beside the packages as aliases: two ways to write one thing, and a root surface no smaller. The root importing the packages to keep `Router.ServeMetrics` and `Request.SetTrace`: an import cycle, or the types would have to stay in the root, which is what is being undone. One package for all five (`bites/web`): the same long list of names one import further away. Exporting the hooks the packages need as methods of `App` and `Request`: it would grow the root surface by the names that were moved out of it, and give application code a way past [ADR 0009](0009-the-response-comes-only-from-the-return-value.md). Merging the three session store interfaces in the same change: a change of meaning, which [issue #5](https://github.com/nevindra/bites/issues/5) decides on its own.
