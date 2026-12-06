# bites

**A Go HTTP framework where your types are the contract.**

[![Go Reference](https://pkg.go.dev/badge/github.com/nevindra/bites.svg)](https://pkg.go.dev/github.com/nevindra/bites) [![Go version](https://img.shields.io/badge/go-1.27%2B-00ADD8?logo=go)](go.mod) [![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE) [![Status: pre-1.0](https://img.shields.io/badge/status-pre--1.0-orange.svg)](docs/adr/0034-versioning-before-1-0.md)

Write a plain Go function. Its input struct becomes routing, decoding, validation, a 400 that names the field a client got wrong, and the OpenAPI 3.1 document. A mistake in those types is refused when the route is registered, before the first request. Around that core, bites ships what an application needs to be built fast: Postgres, jobs, cache, files, sign-in, and the commands a coding agent uses to read the app.

## About bites

bites is a Go framework for APIs that are right before they run. Write a function. Its types become the route, the validation, the errors and the documentation. And everything an application needs next is already here:

- [Routing](docs/guide/handlers.md) that reads your types. And refuses the wrong ones before the first request.
- [Validation](docs/guide/validation.md) that lives on the field. Said once, in a tag.
- [Errors](docs/guide/errors.md) that point to the exact field. Every single time.
- [OpenAPI and a TypeScript client](docs/guide/openapi.md), written for you. Always in sync.
- [Policies](docs/guide/policies.md), denied by default. No route slips through.
- [SQL](docs/guide/database.md) you write by hand. Checked by Postgres before you serve a thing.
- [Migrations](docs/guide/migrations.md) that run once. However many instances start.
- [Background jobs](docs/guide/background-jobs.md) that commit with your data. Or not at all.
- [Cache and locks](docs/guide/caching.md) shared by every instance. Proven with TLA+.
- [Real-time Topics](docs/guide/websockets.md) over WebSockets and server-sent events. Everywhere at once.
- [Idempotent writes](docs/guide/idempotency.md). Sent twice. Charged once.
- [Limits](docs/guide/limits.md), on by default. Before you think to add them.
- [File storage](docs/guide/storage.md) with links that sign themselves and expire.
- [Sign-in](docs/guide/security.md) with sessions, argon2id and rotating keys. From the very first commit.
- [Testing](docs/guide/testing.md) of the whole app, in memory. Same engine. No server.
- [Performance](#benchmarks) you can hold it to. 2 allocations a request, under 1 KB a connection, kept there by tests.
- [Built for coding agents](#built-for-coding-agents). Every mistake tells it exactly what to change.

bites is small where it counts, complete where it matters, and built to be right the first time.

> [!WARNING]
> bites is pre-1.0 and not tagged yet. The API may change before 1.0, and every breaking change says what to change ([ADR 0034](docs/adr/0034-versioning-before-1-0.md)).

**Contents:** [About bites](#about-bites) · [Start an application](#start-an-application) · [Quick start](#quick-start) · [Why bites](#why-bites) · [Built for coding agents](#built-for-coding-agents) · [Features](#features) · [Compared with](#compared-with) · [When not to use bites](#when-not-to-use-bites) · [Modules](#modules) · [Benchmarks](#benchmarks) · [How it is verified](#how-it-is-verified) · [Principles](#principles) · [Documentation](#documentation) · [Contributing](#contributing)

## Start an application

```sh
go install github.com/nevindra/bites/cmd/bites@latest
bites new -auth example.com/notes
cd notes && go mod tidy && docker compose up -d
```

`bites new` writes an application that builds and passes its tests on the first run: typed settings, Postgres with declared statements and migrations, a job queue, one resource with its tests, a Dockerfile, a CI workflow, and the `AGENTS.md`, skills and `.mcp.json` an agent reads first. `-auth` adds sign-up, sign-in, sign-out here and everywhere, a password reset and email verification, as code the application owns, with the checks of a sign-in (a limit per email, an unknown email answered as slowly as a wrong password, one 401 for every failure, a stronger hash stored) in one call of [`modules/auth`](docs/reference/auth.md) ([A new application](docs/guide/new-application.md)). The README it writes has the line that runs it with its settings.

The application is one binary whose first argument names what it runs:

```sh
./notes            # serve: HTTP and the background work in one process
./notes web        # HTTP only
./notes work       # jobs and schedules only, with /livez and /readyz
./notes check      # is this configuration ready for production? one finding a line, exit 1 if any
./notes openapi    # the API document, with no database
./notes schema     # the database schema as JSON
./notes describe 'SELECT id, title FROM notes'  # a statement's columns, their Go types and a struct that reads them
```

And the API has a typed client one command away:

```sh
bites ts -o web/src/api.ts   # one TypeScript file, no dependency, fetch underneath
```

## Quick start

bites is also a library you use without the generator. `go get github.com/nevindra/bites` (Go 1.27 or later), then:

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

A bad request gets a 400 that names the field:

```http
GET /users/abc

HTTP/1.1 400 Bad Request
Content-Type: application/problem+json

{"title":"Bad Request","status":400,"errors":[{"location":"path.id","message":"expected an integer","rule":"type"}]}
```

`app.Public()` says anyone may call the routes added to it, and `app.Require(bites.Allow(fn))` says who may; the App has no route methods, so a route that says neither does not compile. A route that cannot work never starts: `app.Check()`, which `ListenAndServe` and `bitetest.New` call first, returns every such mistake at once, each naming the route, the field and the line:

```text
GET /users/{id}: the pattern has {id}, but GetUser has no field tagged path:"id": add one, as ID string `path:"id"`
	registered at main.go:21
```

More in [Getting started](docs/guide/getting-started.md), which also says how to fetch a module under `modules/` before the first tag.

## Why bites

- **One source of truth.** The handler's types are the route, the decoder, the validation, the API document and the TypeScript client. No struct tag to keep in step, no spec file beside the code.
- **Mistakes never reach production.** A route whose types cannot work panics at start-up with the route, the field and the line, and a message that says what to change. A misspelled SQL column stops the start too, since every statement is checked against Postgres first.
- **Denied by default.** Every route is added to a Router from `app.Require(policy)` or `app.Public()`, so a route that states neither does not compile.
- **Errors a client can act on.** Every error answer is `application/problem+json` listing each field the client got wrong by its wire name (`path.id`, `body.items[2].qty`).
- **Fast without tricks.** Its own HTTP/1.1 engine, 2 allocations for a typed JSON request and under 1 KB per idle connection, each held by a test.
- **No dependencies in the core.** The core imports the standard library only; anything that needs a driver or an SDK is a module with its own `go.mod`.

## Built for coding agents

bites is designed so an agent that sees only the signatures, the doc comments and the refusals uses it right on the first try ([Principles](#principles)). An application made by `bites new` carries that further:

- **`AGENTS.md` and skills** (add a resource, a migration, a job, a test) say the rules a change keeps and where the documentation of its version is.
- **`bites mcp`**, registered by the generated `.mcp.json`, gives an agent the routes, the database schema, what a SQL statement answers before it is declared, the readiness check, and a search over the bites documentation of the exact version the application requires ([ADR 0115](docs/adr/0115-bites-mcp-gives-a-coding-agent-the-routes-the-schema-the-readiness-and-the-docs-of-the-version-an-application-uses.md)). Each tool is also a plain command, so an agent with no MCP client runs `go run . openapi`.
- **Refusals are written to be acted on**: each one names what to change, and each has a test that holds its exact words.

## Features

**HTTP**
- **Typed handlers**: `func(ctx, Input) (Output, error)`, whose fields say where each value comes from (`path:"id"`, `query:"page"`, `header:"X-Token"`, `cookie:"session"`, a field named `Body` or `Form`) and what it must hold (`validate:"min=1"`)
- **Validation** as tags on the field (`validate:"min=1,max=40"`, `oneof=`, `email`) and a `Validate` method for a rule across fields, each mistake located by the field's address; uploads checked by their content, not the client's word
- **OpenAPI 3.1** from the same types, with descriptions from doc comments, and a typed TypeScript client from `bites ts`
- **Typed links**: a route method returns a `Route` whose URL is built from its own Input, signed with an expiry when it must not be forged
- **Middleware, groups and Providers** for what a route needs from the request, checked at Registration
- **Real time**: WebSockets, streaming, server-sent events and Topics shared across instances
- **Resilience**: rate limits, a concurrency limiter with a bounded backlog, timeouts, idempotency keys, conditional requests and ETags

**Data and background work**
- **Postgres or SQLite** with SQL written by hand, declared once and checked before the first request, read into structs by name, with transactions, pages, sorts, seeds and factories
- **Migrations** applied once for every instance that starts together
- **A job queue in Postgres**: enqueued in the transaction that made the change, retried, periodic; and cron schedules with a lock across instances
- **Cache and locks** over memory, Postgres or Redis; **file storage** on a directory, S3-compatible stores or memory, with temporary URLs
- **Identifiers**: UUIDv7 and ULID

**Security**
- **Policies, denied by default**, with no switch to turn the check off
- **Sign-in**: sessions in a sealed cookie, revocable by owner, CSRF, argon2id passwords, `modules/auth` for the checks of a sign-in, credential types a Provider verifies (`BearerCredential`, `BasicCredential`, `APIKeyCredential`, JWT with JWKS)
- **Secrets**: signed URLs and a `Sealer` for application values, both with key rotation
- **Transport**: CORS, security headers, TLS and mTLS, trusted proxies and the PROXY protocol

**Running and testing**
- **Observability**: access log, Prometheus metrics, OpenTelemetry spans, trace context, health and readiness
- **Graceful shutdown** that drains, then closes the Components (a pool, a worker, a broker) in the reverse of the order they were given to `Manage`
- **`bitetest`** runs the whole app in memory, WebSockets included, with a client that keeps cookies, follows redirects and acts as a signed-in user

## Compared with

| | Gin, Echo, Fiber | Huma, Fuego | bites |
|---|---|---|---|
| Handler | `func(c Context)` reading the request | typed function | typed function |
| Input | bound with struct tags inside the handler | struct tags | a flat Input type, one source tag and rule tags a field |
| API document | a separate tool (comments or a spec) | generated | generated, plus a TypeScript client |
| A mistake in the types | found by a request | some caught at start-up | refused at start-up, each with a test of its message |
| A route nobody guarded | open | open | does not start |
| Engine | net/http (Fiber: fasthttp) | net/http | its own HTTP/1.1, no net/http in the core |
| Beyond routing | middleware ecosystems | middleware | Postgres, jobs, cache, storage, sign-in, an app generator |

Coming from Gin, Echo or Fiber, most of what you write has a bites counterpart under another name (a binding is an Input, `c.JSON` is the return value, a group is a Router, `c.Set` is a Provider), and some is left out on purpose: [coming from Gin, Echo or Fiber](docs/guide/coming-from-gin-echo-fiber.md) maps one to the other, task by task.

## When not to use bites

- **You serve HTML pages.** bites is a JSON API framework: no templates, no views, no flash messages ([ADR 0078](docs/adr/0078-a-page-for-a-browser-is-a-page-and-a-form-it-shows-again-is-a-submitted-body.md)).
- **You need HTTP/2 or gRPC today.** The engine is HTTP/1.1 with TLS, and its own HTTP/2 waits on the [roadmap](docs/roadmap.md). HTTP/2 is served today by a `net/http` server in front, through `stdhttp.Handler`, as a slow path (about 64 allocations a request) on which the app sees no TLS, so it sends no HSTS of its own ([deploying](docs/guide/deploying.md#http2-today-from-a-nethttp-server)); gRPC is not, since its trailers are dropped.
- **You need a stable API now.** bites is pre-1.0 and untagged.
- **Your middleware is built on `net/http`.** It runs, mounted through `stdhttp`, but on a slower path ([ADR 0019](docs/adr/0019-plain-http-handlers-are-a-slow-path.md)).
- **You cannot move to Go 1.27.** Route methods are generic methods, which 1.27 brought.
- **bites does not send mail.** The generated sign-in hands reset and verification links to a function you replace with your provider's client.

## Modules

| package | what it is |
|---|---|
| [`bitetest`](bitetest/) | in-memory server, client and WebSocket client for tests |
| [`stdhttp`](stdhttp/) | mount a `net/http` handler inside an app, or serve the app as one |
| [`migrate`](migrate/) | what a schema migration is: numbered SQL files read into a Set, with no driver |
| [`cmd/bites`](cmd/bites/) | `bites new`, `bites ts` and `bites mcp` |
| [`modules/pg`](modules/pg/) | SQL written by hand, declared once and checked against Postgres before the first request, read into structs by name, with transactions, 404/409/422 answers, pages, seeds and factories |
| [`modules/pgmigrate`](modules/pgmigrate/) | the migrations of the application and of the modules' tables, applied once for all instances |
| [`modules/auth`](modules/auth/) | the checks of a sign-in in one call: a limit per email, a decoy hash for an unknown email, one 401 for every failure, a stronger hash stored on the way |
| [`modules/pgjobs`](modules/pgjobs/) | background jobs in Postgres: enqueued in a transaction, retried, periodic |
| [`modules/sqlite`](modules/sqlite/), [`modules/sqlitesession`](modules/sqlitesession/), [`modules/sqlitejobs`](modules/sqlitejobs/) | SQLite in one file for an application on one instance, with the names of `pg`, its sessions and its jobs |
| [`modules/cache`](modules/cache/), [`modules/pgcache`](modules/pgcache/), [`modules/rediscache`](modules/rediscache/) | typed values, `Remember` once per key, counters and locks held to a spec, over memory, Postgres or Redis |
| [`modules/storage`](modules/storage/) | files on a directory, S3-compatible stores (S3, R2, MinIO) or memory, with temporary URLs for download and direct upload |
| [`modules/pgsession`](modules/pgsession/), [`modules/redissession`](modules/redissession/) | sessions in Postgres or Redis, revocable by owner |
| [`modules/pgratelimit`](modules/pgratelimit/), [`modules/redisratelimit`](modules/redisratelimit/) | rate limits shared by every instance |
| [`modules/pgidempotency`](modules/pgidempotency/), [`modules/redisidempotency`](modules/redisidempotency/) | idempotency keys shared by every instance, so a retry on another instance gets the first answer, held to a spec |
| [`modules/pgnotify`](modules/pgnotify/), [`modules/natsbroker`](modules/natsbroker/), [`modules/redisbroker`](modules/redisbroker/) | a `realtime.Topics` across instances over Postgres `LISTEN`/`NOTIFY`, NATS or Redis publish and subscribe |
| [`modules/password`](modules/password/) | argon2id password hashes in one PHC string, checked in constant time, with their memory bounded |
| [`modules/jwt`](modules/jwt/) | JWT verification, with JWKS |
| [`modules/config`](modules/config/) | typed settings from flags, the environment and `.env`, JSON and YAML files |
| [`modules/httpclient`](modules/httpclient/) | an outbound HTTP client whose every failure says whether the request was sent, with opt-in bounded retries |
| [`modules/otel`](modules/otel/), [`modules/otelpg`](modules/otelpg/) | OpenTelemetry server spans, and spans for each statement and job attempt |
| [`modules/grpcbites`](modules/grpcbites/) | gRPC services beside the HTTP routes on grpc-go, each registered under the app's policies or stated public, with limits on by default |
| [`modules/docsui`](modules/docsui/) | an API documentation page |
| [`modules/zstd`](modules/zstd/), [`modules/brotli`](modules/brotli/) | extra response encoders |

Each module has its own `go.mod`, so the core stays dependency-free.

## Benchmarks

`GET /users/{id}` and a typed JSON `POST`, on a Ryzen 7 9700X with server and client on separate cores, mean of three interleaved rounds:

| | bites | net/http | Huma |
|---|---|---|---|
| GET req/s | 894k | 527k | 454k |
| GET p99 | 737 µs | 1,464 µs | 1,702 µs |
| allocations per POST | 2 | 35 | 46 |
| memory per idle connection | 894 B | 18.2 KB | 18.2 KB |

Idle memory is heap plus stack per connection. Full runs, spreads and method: [`bench/result/milestone1.md`](bench/result/milestone1.md) and [`docs/research/parking/`](docs/research/parking/report.md).

## How it is verified

- **Every refusal has a row.** Each way to misuse a route is a test that checks the exact message an agent or a person will read (the `refusal_*_test.go` files, one per area, [ADR 0007](docs/adr/0007-mistakes-are-refused-at-registration.md)).
- **The budgets are tests.** Allocations per request and memory per idle connection fail the build when they rise without a stated reason ([ADR 0003](docs/adr/0003-the-trade-budget.md)).
- **The parsers are fuzzed.** The HTTP/1.1 parser, the JSON codec (against `encoding/json/v2`), WebSocket frames, multipart and the PROXY protocol each have fuzz targets.
- **The rules several actors keep are model-checked.** The job queue's lease, pause and per-key limit, the migration runner, idempotency keys, the concurrency limiter, cron across instances and the cache lock each have a TLA+ spec. Each spec is calibrated on bugs planted on purpose, and the real code is held to it by conformance tests and by mutations that put each bug back ([`specs/`](specs/README.md), [ADR 0096](docs/adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)).
- **The generator is tested end to end.** The test of `bites new` writes both variants, builds them and runs their own tests against Postgres.
- **The documentation is tested.** Every exported name has a reference heading, links resolve, and Go blocks marked to compile (the quick start above included) are compiled ([ADR 0050](docs/adr/0050-the-documentation-is-three-layers-held-by-tests.md)).

## Principles

Four, in the order they win when they pull apart ([ADR 0077](docs/adr/0077-four-principles-in-the-order-they-win.md)):

1. **AI agent first, human second.** One way to do each thing, a signature that is the whole contract, a doc comment on every exported name, and refusals that say what to change. What an agent gets right on the first try, a person does too.
2. **Safe to use and to debug.** Nothing happens in silence: what the framework does that the code did not say, it says in the refusal, the problem+json, the log or the span.
3. **Covers a lot.** Breadth is a goal: what applications commonly need goes into the core or into a module under `modules/`, so an application is built fast without a second framework beside it.
4. **Fast and low memory, without chasing the last percent.** The budgets are held by tests and never rise unstated; a workload that needs the limit is nilo's, in Zig.

## Documentation

- [Guide](docs/guide/README.md): how to do each task, from [getting started](docs/guide/getting-started.md) to [deploying](docs/guide/deploying.md)
- [Reference](docs/reference/README.md): every exported name
- [Design](docs/design/README.md) and [ADRs](docs/adr/): why it works this way
- [Roadmap](docs/roadmap.md): what comes next, and what the first tag waits for
- [Glossary](GLOSSARY.md): the words the project uses

## Contributing

Issues and pull requests are welcome. For anything larger than a fix, open an issue first: most questions of "why not X?" already have an answer under "What was rejected" in an [ADR](docs/adr/), and a change that reverses one edits that ADR.

Running the tests:

```sh
go test ./...                 # the core
go test -race ./...           # and with the race detector
cd specs && npm ci && go test ./...   # the TLA+ specs (needs Node.js)
```

The Postgres tests and the specs' conformance read `BITES_PG_URL` and are skipped without it; [`specs/README.md`](specs/README.md) has the one-line container to run. Each module under `modules/` is its own Go module, tested from its folder.

A change is ready when it carries its tests (named as sentences about behaviour), its refusals, the number of any budget it moves, its spec when it touches a rule several actors keep, and its documentation: the guide or reference pages it touches and the ADR it changes, edited in place. [`CLAUDE.md`](CLAUDE.md) lists these in full and is written for human and AI contributors alike. Use the words of the [glossary](GLOSSARY.md).

## Security

Report a vulnerability privately, as [SECURITY.md](SECURITY.md) says: it also states what is in scope and which versions are supported.

## Acknowledgements

bites brings the idea of [nilo](https://github.com/nevindra/nilo) (Zig) to Go, and argues each decision again with its own evidence ([ADR 0001](docs/adr/0001-independent-of-nilo.md)). If it ever stops, an ADR says why and this note says so first.

## License

[MIT](LICENSE)
