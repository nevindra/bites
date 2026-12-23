<div align="center">
<img alt="bites" src="docs/assets/bites-logo.svg" width="400">
<p><strong>Go APIs your coding agent gets right on the first try.</strong></p>
<p>
<a href="https://github.com/nevindra/bites/actions/workflows/ci.yml"><img alt="CI" src="https://github.com/nevindra/bites/actions/workflows/ci.yml/badge.svg"></a>
<a href="https://pkg.go.dev/github.com/nevindra/bites"><img alt="Go Reference" src="https://pkg.go.dev/badge/github.com/nevindra/bites.svg"></a>
<a href="go.mod"><img alt="Go version" src="https://img.shields.io/badge/go-1.27%2B-00ADD8?logo=go"></a>
<a href="LICENSE"><img alt="License: MIT" src="https://img.shields.io/badge/license-MIT-blue.svg"></a>
<a href="docs/adr/0034-versioning-before-1-0.md"><img alt="Status: pre-1.0" src="https://img.shields.io/badge/status-pre--1.0-orange.svg"></a>
</p>
<p><a href="#quick-start">Quick start</a> · <a href="docs/guide/README.md">Guide</a> · <a href="docs/reference/README.md">Reference</a> · <a href="#features">Features</a> · <a href="docs/roadmap.md">Roadmap</a></p>
</div>

AI agents write Go fast, and get it subtly wrong: a missing auth check, a field that never validates, docs that drift from the code. bites stops those mistakes before they ship. Your types become the route, the validation, the errors and the API docs, and anything wrong is refused before the first request, telling the agent exactly what to fix.

- **No runtime surprises.** A route that can't work fails at start-up with the field, the line, and what to change. A route with no access policy doesn't compile.
- **One struct, zero glue.** Routing, validation, a 400 that names the bad field, OpenAPI 3.1 and a typed TypeScript client, all from the same types.
- **Batteries for real apps.** SQL checked against the database, jobs, cache, files, sign-in and gRPC, as modules you add when you need them.
- **Fast and lean.** 2 allocations a request, and no dependencies in the core.

> [!WARNING]
> bites is pre-1.0 (`v0.2.0`). The API may change before 1.0, and every breaking change says what to change ([ADR 0034](docs/adr/0034-versioning-before-1-0.md)).

## Quick start

Start an application with the generator:

```sh
go install github.com/nevindra/bites/cmd/bites@latest
bites new -auth example.com/notes
cd notes && go mod tidy && docker compose up -d
export APP_SESSION_KEY=$(openssl rand -hex 32) APP_SIGN_KEY=$(openssl rand -hex 32) # -auth only
APP_DATABASE_URL=postgres://postgres:postgres@localhost:5432/notes go run .
```

It writes an application that builds and passes its tests on the first run: typed settings, Postgres with declared statements and migrations, a job queue, one resource with its tests, a Dockerfile, CI, and the `AGENTS.md` and skills an agent reads first. `-auth` adds sign-up, sign-in, password reset and email verification as code the application owns ([A new application](docs/guide/new-application.md)).

Or use bites as a library (`go get github.com/nevindra/bites`, Go 1.27 or later). An app pinned to an old pseudo-version, or to `v0.0.0` with a `replace`, moves to the release with `go mod edit -dropreplace=github.com/nevindra/bites -droprequire=github.com/nevindra/bites` and then `go get github.com/nevindra/bites@latest`:

<!-- compiles -->
```go
package main

type GetUser struct {
	ID int64 `path:"id"`
}

type User struct {
	ID   int64
	Name string
}

func getUser(ctx context.Context, in GetUser) (User, error) {
	if in.ID != 1 {
		return User{}, bites.NotFound("no such user")
	}
	return User{ID: 1, Name: "Ada"}, nil
}

func main() {
	app := bites.New()
	app.Public().Get("/users/{id}", getUser)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := app.ListenAndServe(ctx, ":8080"); err != nil {
		log.Fatal(err)
	}
}
```

The first run logs a warning that `Options.Hosts` is nil. List the hosts the app serves there, or behind a proxy that checks `Host`, set `Options.TrustProxyHost`.

A bad request gets a 400 that names the field:

```http
GET /users/abc

HTTP/1.1 400 Bad Request
Content-Type: application/problem+json

{"title":"Bad Request","status":400,"detail":"path.id: expected an integer","errors":[{"location":"path.id","message":"expected an integer","rule":"type"}]}
```

A route that cannot work never starts. `app.Check()`, which `ListenAndServe` and `bitetest.New` call first, returns every such mistake at once, each naming the route, the field, the line, and what to change:

```text
GET /users/{id}: the pattern has {id}, but GetUser has no field tagged path:"id": add one, as ID string `path:"id"`
	registered at main.go:21
```

`app.Public()` says anyone may call its routes; `app.Require(policy)` says who may. The App has no route methods of its own, so a route that says neither does not compile. More in [Getting started](docs/guide/getting-started.md).

## Features

| What you need | Guide | Package |
|---|---|---|
| Typed routes, and errors that name the field | [handlers](docs/guide/handlers.md), [errors](docs/guide/errors.md) | core |
| Validation as tags on the field | [validation](docs/guide/validation.md) | core |
| OpenAPI 3.1, a TypeScript client, a docs page | [openapi](docs/guide/openapi.md), [docs page](docs/guide/api-docs-ui.md) | core, `cmd/bites`, `docsui` |
| Who may call a route, denied by default | [policies](docs/guide/policies.md) | core |
| Middleware, and Providers checked at Registration | [middleware](docs/guide/middleware.md), [providers](docs/guide/providers.md) | core |
| JSON and XML bodies, forms, uploads | [requests](docs/guide/requests.md), [forms and uploads](docs/guide/forms-and-uploads.md) | core |
| Files, static serving, ETags and Range | [files](docs/guide/files.md), [conditional requests](docs/guide/conditional-requests.md) | core |
| Compressed answers | [responses](docs/guide/responses.md#compressing-responses) | core (gzip), `modules/zstd`, `modules/brotli` |
| WebSockets, streams, server-sent events, Topics across instances | [websockets](docs/guide/websockets.md), [streaming](docs/guide/streaming.md) | core, `modules/pg/notify`, `modules/redis/broker`, `modules/natsbroker` |
| Limits on by default, rate limits, a concurrency limiter, timeouts | [limits](docs/guide/limits.md) | core, `modules/pg/ratelimit`, `modules/redis/ratelimit` |
| Idempotent writes: sent twice, done once | [idempotency](docs/guide/idempotency.md) | core, `modules/pg/idempotency`, `modules/redis/idempotency` |
| SQL written by hand, checked before the first request | [database](docs/guide/database.md), [SQLite](docs/guide/sqlite.md) | `modules/pg`, `modules/sqlite` |
| Migrations applied once for every instance | [migrations](docs/guide/migrations.md) | `migrate`, `modules/pg/migrate` |
| Background jobs that commit with your data, cron schedules | [background jobs](docs/guide/background-jobs.md) | core, `modules/pg/jobs`, `modules/sqlite/jobs` |
| Cache and locks shared by every instance | [caching](docs/guide/caching.md) | `cache`, `modules/pg/cache`, `modules/redis/cache` |
| File storage with links that sign themselves and expire | [storage](docs/guide/storage.md) | `storage` |
| Sign-in, sessions, argon2id, JWT, signed URLs | [security](docs/guide/security.md) | core, `modules/auth`, `modules/auth/password`, `jwt`, `modules/pg/session`, `modules/redis/session`, `modules/sqlite/session` |
| Typed settings from flags, environment and files | [configuration](docs/guide/configuration.md) | `modules/config` |
| Outbound HTTP that says whether a request was sent | [HTTP client](docs/guide/http-client.md) | `httpclient` |
| gRPC services beside the routes, under the same policies | [gRPC](docs/guide/grpc.md) | `modules/grpcbites` |
| Access log, metrics, traces, health and readiness | [observability](docs/guide/observability.md) | core, `modules/otel`, `modules/otelpg` |
| A `net/http` handler mounted, or an application moved over | [mounting net/http](docs/guide/mounting-net-http.md) | `stdhttp` |
| The whole app tested in memory, on the same engine | [testing](docs/guide/testing.md) | `bitetest` |

Coming from Gin, Echo or Fiber? [This guide](docs/guide/coming-from-gin-echo-fiber.md) maps what you write there to bites, task by task. Coming from Huma? [This one](docs/guide/coming-from-huma.md) does the same.

## Built for coding agents

bites is designed so an agent that sees only the signatures, the doc comments and the refusals uses it right on the first try ([Principles](#principles)). An application made by `bites new` carries that further:

- **`AGENTS.md` and skills** (add a resource, a migration, a job, a test) say the rules a change keeps.
- **`bites mcp`** gives an agent the routes, the database schema, what a SQL statement answers before it is declared, the readiness check, the findings of `bites vet` (mistakes in the source that the compiler and `app.Check` miss), and the bites documentation of the exact version the application uses. Each tool is also a plain command, such as `go run . openapi`.
- **Refusals are written to be acted on**: each names what to change, and a test holds its exact words.

## When not to use bites

- **You serve HTML pages.** bites answers APIs: no templates, no views, no flash messages ([ADR 0078](docs/adr/0078-a-page-for-a-browser-is-a-page-and-a-form-it-shows-again-is-a-submitted-body.md)).
- **You need HTTP/2 from the app itself.** The engine is HTTP/1.1 with TLS; HTTP/2 comes from a proxy in front ([deploying](docs/guide/deploying.md#http2-from-a-proxy-in-front)). gRPC is served by `modules/grpcbites` on a listener of its own.
- **Your middleware is built on `net/http`.** It wraps only a handler mounted with `stdhttp`, on a slower path; a typed route needs a bites middleware ([ADR 0019](docs/adr/0019-plain-http-handlers-are-a-slow-path.md)).
- **You can only give your platform an `http.Handler`** (some serverless adapters). The app owns its listener.
- **You cannot move to Go 1.27.** Route methods are generic methods, which 1.27 brought.

## Performance

A typed JSON request costs 2 allocations, and a typed GET whose input holds no text costs 1. An idle connection holds no goroutine and about 1.2 KB of heap and stack. Both numbers are held by tests and never rise unstated ([ADR 0003](docs/adr/0003-the-trade-budget.md)). On a Ryzen 7 9700X, a typed GET serves about 925k requests a second ([run](bench/result/perf-pass-2026-12-06.md)); at milestone 1 that was 1.7 times net/http and 2 times Huma on the same harness ([run](bench/result/milestone1.md)).

## How it is verified

- **Every refusal has a test** that checks the exact message an agent or a person will read ([ADR 0007](docs/adr/0007-mistakes-are-refused-at-registration.md)).
- **The budgets are tests.** Allocations per request and memory per idle connection fail the build when they rise.
- **The parsers are fuzzed:** HTTP/1.1, the JSON codec against `encoding/json/v2`, WebSocket frames, multipart and the PROXY protocol.
- **Rules kept by several actors are model-checked in TLA+:** the job queues' lease, pause and per-key limit on Postgres and SQLite, the migration runners, idempotency keys, the concurrency limiter, the cache lock, and a socket's send budget. Each spec is calibrated on planted bugs, and the code is held to it by conformance tests and mutations ([`specs/`](specs/README.md)).
- **The generator is tested end to end**, and so is the documentation: every exported name has a reference heading, links resolve, and Go blocks marked to compile are compiled.

## Principles

Four, in the order they win when they pull apart ([ADR 0077](docs/adr/0077-four-principles-in-the-order-they-win.md)):

1. **AI agent first, human second.** One way to do each thing, a signature that is the whole contract, a doc comment on every exported name, and refusals that say what to change. What an agent gets right on the first try, a person does too.
2. **Safe to use and to debug.** Nothing happens in silence: what the framework does that the code did not say, it says in the refusal, the problem+json, the log or the span.
3. **Covers a lot.** What applications commonly need goes into the core module or, when it has a third-party dependency, into a module under `modules/`, so an application is built fast without a second framework beside it.
4. **Fast and low memory, without chasing the last percent.** The budgets are held by tests and never rise unstated; a workload that needs the limit is nilo's, in Zig.

## Documentation

- [Guide](docs/guide/README.md): how to do each task, from [getting started](docs/guide/getting-started.md) to [deploying](docs/guide/deploying.md)
- [Reference](docs/reference/README.md): every exported name
- [Design](docs/design/README.md) and [ADRs](docs/adr/): why it works this way
- [Roadmap](docs/roadmap.md): what comes next
- [Glossary](GLOSSARY.md): the words the project uses

## Contributing

Issues and pull requests are welcome. For anything larger than a fix, open an issue first: most "why not X?" questions are answered under "What was rejected" in an [ADR](docs/adr/). [CONTRIBUTING.md](CONTRIBUTING.md) says how to run the tests and what a change carries.

## Security

Report a vulnerability privately, as [SECURITY.md](SECURITY.md) says.

## Acknowledgements

bites brings the idea of [nilo](https://github.com/nevindra/nilo) (Zig) to Go, and argues each decision again with its own evidence ([ADR 0001](docs/adr/0001-independent-of-nilo.md)).

## License

[MIT](LICENSE)
