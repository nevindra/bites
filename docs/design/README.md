# Design

**Why bites works the way it does: one page a topic, each joining the ADRs that decided it.**

A design page is where a reader starts and an ADR is where the evidence is. Every page has the same four sections: Overview, Rules, Decisions and Open questions. Back to [the map](../README.md).

| Page | What it covers | ADRs |
|---|---|---|
| [Principles](principles.md) | the four principles and their order, independence from nilo, the reference workload, Go 1.27, the standard library only, no global state, versioning | 0077, 0001, 0002, 0004, 0006, 0026, 0034, 0070, 0080, 0124 |
| [The trade budget](trade-budget.md) | the four axes, allocation and idle-memory budgets, nothing pooled reaching the user, rules as tests | 0003, 0008, 0033 |
| [The engine](engine.md) | the HTTP/1.1 engine, parking, cancellation on disconnect, TLS, panics, shutdown and the shutdown delay, Components and tasks, parser strictness, trusted proxies | 0005, 0016, 0017, 0025, 0028, 0029, 0045, 0052 |
| [Background work](background-work.md) | Components and tasks started with the app, schedules at a clock time, a job queue in the database, a change with several reactions and no event bus | 0079, 0092, 0095, 0112 |
| [Typed handlers](typed-handlers.md) | the handler signature, the flat Input and its source tags, refusal at Registration, what a handler uses as fields of its own struct | 0007, 0009, 0010, 0014, 0125 |
| [Request input](request-input.md) | wire names, the JSON codec, presence, text decoding, body types (XML among them), validation | 0011, 0015, 0021, 0041, 0042, 0044, 0076, 0109, 0120, 0123 |
| [Responses](responses.md) | status wrappers, streaming and SSE, gzip, cookies, files | 0013, 0030, 0031, 0043 |
| [Errors](errors.md) | problem+json, 400 for input mistakes, status errors, timeouts | 0012, 0049 |
| [Routing](routing.md) | patterns, groups, the order of steps, mounting a plain `http.Handler`, the typed Route and its URL | 0018, 0019, 0048, 0107 |
| [Middleware and Providers](middleware-and-providers.md) | the request view and response value, Providers, the four first-party middleware | 0022, 0023, 0032 |
| [Observability](observability.md) | the Observer, the access log, metrics, W3C trace context, health and readiness | 0051, 0059, 0060, 0032, 0052, 0063, 0116 |
| [Security](security.md) | trusted proxies, security headers, credentials and policies, rate limiting, sessions, CSRF, signed URLs, sign-in | 0053, 0054, 0055, 0056, 0057, 0101, 0104 |
| [Limits](limits.md) | every limit on by default, with its own status, and a limit on requests running | 0024, 0091 |
| [WebSockets](websocket.md) | message handlers, typed routes, send queues, topics, heartbeats, origins, inbound limits | 0035, 0036, 0037, 0038, 0039, 0040, 0046, 0047 |
| [OpenAPI](openapi.md) | the API document, built at Registration and served as fixed bytes, its prose generated from comments, its documentation UI | 0020, 0071, 0072, 0076 |
| [Testing](testing.md) | in-memory connections, a manual clock and a WebSocket client, a snapshot of the API document, and every answer held to it | 0027, 0074, 0075, 0086, 0126 |
| [HTTP client](http-client.md) | outbound calls whose every failure says whether the request was sent, opt-in bounded retries, idempotent requests, limits and the log | 0097, 0090, 0070 |
| [Migrations](migrations.md) | numbered Sets the core describes, the `pg/migrate` runner, the record and its checksums, the modules' Sets and their check at start | 0098, 0095, 0082, 0085, 0070 |
| [File storage](storage.md) | one interface over a directory, an S3-compatible store and memory, the key rules, the limits, temporary URLs for download and direct upload | 0106, 0064, 0044, 0101, 0070 |
| [Database](database.md) | handlers' statements declared at package level and checked against the database, rows read by name, writes from the struct, transactions, constraint and contention errors, keyset and offset pages, the pool | 0099, 0014, 0098, 0049, 0088, 0070, 0109, 0115, 0122 |
| [New applications](new-application.md) | `bites new`: the skeleton an application owns, held to building and passing its own tests, `AGENTS.md` and the skills, and sign-in written by `-auth` | 0103, 0104 |
| [Caching](caching.md) | an application cache and atomic locks over a Store (memory, Postgres, Redis), typed JSON values, `Remember` and stale-while-revalidate, limits on by default, a lock held to a spec | 0105, 0093, 0086, 0096, 0024 |
| [Documentation tooling](docs-tooling.md) | the three layers, the tests that hold them, the doc-comment generator and the static site | 0050, 0072, 0073 |
| [Specs](specs.md) | TLA+ specs of the rules several actors keep, their calibration, conformance and mutations | 0096, 0095, 0090, 0091, 0105, 0118, 0122 |

Every ADR is on one of these pages, and `go test` fails when one is not.
