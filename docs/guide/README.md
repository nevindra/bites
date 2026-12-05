# The bites guide

The guide teaches bites by tasks: each page is a question a person asks while building an API, answered with an example that compiles and the exchange a client sees.

It is one of three layers ([ADR 0050](../adr/0050-the-documentation-is-three-layers-held-by-tests.md)). A guide page answers "how do I do this?". The [reference](../reference/README.md) answers "what exactly is this name, and what does it take?", and the [design pages](../design/README.md) answer "why does it work this way?". Every page opens with a line that links the same topic in the other two layers, and every Go block marked to compile is compiled by `go test`, so an example here is an example that builds. The map of all three layers is [the documentation README](../README.md), and the words the project uses are in [the glossary](../../GLOSSARY.md).

Read the pages in order the first time; afterwards each stands alone. `go doc` shows the same doc comments as the reference; for a module under `modules/`, which has its own `go.mod`, run it inside that module's directory or from an application that requires it ([reference](../reference/README.md)).

For the pieces together in one program, [`examples/chat`](../../examples/chat/README.md) is the reference workload: typed routes over Postgres, a Provider, and a WebSocket per room fed by `LISTEN`/`NOTIFY`, with the observability, security and shutdown settings of this guide wired as an application would wire them. It is its own Go module with its own tests. [`examples/shop`](../../examples/shop/README.md) is two services that talk over HTTP: a catalog behind JWT and an orders service that asks it, with a located 400 from a handler, a WebSocket that only sends, a stream of events, an upload, and a test for each.

## Reading order

1. [Getting started](./getting-started.md): install the module, write a first app, see what a client gets for a good and a bad request, and see a Registration refusal.
2. [A new application](./new-application.md): `bites new` writes the skeleton (settings, the database, migrations, a resource with its tests, a Dockerfile, CI and the `AGENTS.md` an agent reads), and `-auth` adds sign-in and a password reset.
3. [Handlers](./handlers.md): the shape of a handler, its Input and output, errors, services as plain Go values, and the context.
4. [Routing](./routing.md): patterns, methods, 404 and 405, groups, and the order a request goes through.
5. [Requests](./requests.md): the `path`, `query`, `header` and `cookie` tags and the `Body`, optional and nullable fields, wire names and JSON bodies.
6. [Validation](./validation.md): the rules a field carries in its `validate`, `pattern` and `example` tags, the `Validate` method for a rule across fields, and how the 400 lists every mistake.
7. [Forms and uploads](./forms-and-uploads.md): the `Form` section and the `Upload` read part by part, with the limits an upload requires.
8. [Errors](./errors.md): problem+json for every error, status errors, unknown errors, panics and the request ID.
9. [Responses](./responses.md): status wrappers, headers, cookies, text and bytes, and handlers that return an interface.
10. [Files](./files.md): sending a file from an `os.Root` or an `fs.FS`, and what it answers for a missing one.
11. [Conditional requests](./conditional-requests.md): a version on an answer so a client that has it gets a 304, and a write that checks the version it read so two editors cannot overwrite each other.
12. [Streaming and SSE](./streaming.md): responses written over time, and Server-Sent Events.
13. [Middleware](./middleware.md): writing a middleware, where it runs and what it can see.
14. [CORS, request IDs, access logs and timeouts](./first-party-middleware.md): the two middleware the framework ships (`CORS` and `RequestID`), the `Timeout` route option, and the access log, an Observer.
15. [Idempotency keys](./idempotency.md): answering a write sent again with the same key with the first answer, so a payment is made once.
16. [Providers](./providers.md): filling Input fields from the request, such as the signed-in user, and replacing them in a test.
17. [Policies](./policies.md): every route states who may call it, or that anyone may: a policy over the signed-in user, admin groups, a public page beside them, the check that needs the resource, and testing with a policy.
18. [Security](./security.md): security headers, authenticating with Bearer tokens, Basic auth and API keys, rate limiting, sessions and CSRF.
19. [WebSockets](./websockets.md): typed WebSocket routes, sending, topics and closing.
20. [The OpenAPI document](./openapi.md): serving the API description the types already carry, and enriching it.
21. [Limits and timeouts](./limits.md): the limits that are on by default, and how to change them for the app or a route.
22. [Deploying](./deploying.md): listening, TLS, graceful shutdown, health and readiness, gzip and running behind a proxy.
23. [Observability](./observability.md): Observers, the access log, Prometheus metrics and following a request across services.
24. [Testing](./testing.md): testing an app over memory with `bitetest`, with a clock you move yourself and a WebSocket client.
25. [Mounting an http.Handler](./mounting-net-http.md): serving pprof, a file server or any `net/http` handler on a route, as a slow path.
26. [The API documentation UI](./api-docs-ui.md): Swagger UI or Scalar for your OpenAPI document, from the `docsui` module.
27. [Writing descriptions as doc comments](./doc-comments.md): the API document's descriptions and deprecations are the doc comments of your fields, written into the file `bites-doc` generates.
28. [Building the documentation site](./documentation-site.md): rendering these pages to static HTML.
29. [Background jobs](./background-jobs.md): work a request starts but does not wait for, kept in Postgres with the `pgjobs` module: enqueued in the request's transaction, retried, periodic, and run in a test with `pgjobstest.RunDue`.
30. [Calling other services](./http-client.md): outbound calls with the `httpclient` module, which says on every failure whether the request was sent, retries only what is safe to repeat and logs each retry.
31. [Migrating the database](./migrations.md): your tables as numbered SQL files, given to `app.Manage` beside the pool and applied with the modules' tables when the app starts, once for all instances.
32. [Using the database](./database.md): statements declared once and checked against Postgres before the first request, rows read into structs by name, transactions, the 404, 409 and 422 a client gets, and pages, with the `pg` module.
33. [Storing files](./storage.md): uploaded files kept in a directory, S3 or memory behind one interface with the `storage` module, keys that cannot leave the store, served with ranges, and temporary URLs for downloading and uploading directly.
34. [Caching and locks](./caching.md): keeping a computed value with `Remember` so a burst of misses computes it once, serving a stale value while it refreshes, counting in a window and holding a lock across instances, with the `cache` module over memory, Postgres or Redis.
35. [Working in the repository and releasing it](./releasing.md): one change across the core and a module with the root `go.work`, `GOWORK=off` to see what an application builds, the exported-surface golden files, and `cmd/release` tagging in dependency order.
36. [Coming from Gin, Echo or Fiber](./coming-from-gin-echo-fiber.md): what a Gin, Echo or Fiber user writes for each task and what a bites user writes instead, what bites leaves out on purpose and what waits on the roadmap.
37. [Serving gRPC](./grpc.md): gRPC services beside the HTTP routes with the `grpcbites` module, each registered under the app's own policies or stated public, with limits on by default.
