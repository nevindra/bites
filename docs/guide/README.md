# The bites guide

The guide teaches bites by task. Each page answers a question with an example that compiles and the exchange a client sees.

It is one of three layers. A guide page answers "how do I do this?". The [reference](../reference/README.md) answers "what exactly is this name?". The [design pages](../design/README.md) answer "why does it work this way?".

Every page opens with a line linking the same topic in the other two layers. Every Go block marked to compile is built by `go test`. The map of all three layers is [the documentation README](../README.md). The project's words are in [the glossary](../../GLOSSARY.md).

**Package names:** some modules share a package name with the core or with each other, such as `session` and `jobs`. A snippet then imports the module under its path without slashes: `pgsession`, `pgcache`, `pgmigrate`, `pgjobs`, `sqlitejobs`, `sqlitesession`, `redissession`. A page about one of `pg/jobs` or `sqlite/jobs` writes `jobs`.

Read the pages in order the first time. Afterwards each stands alone. `go doc` shows the same doc comments as the reference. For a module under `modules/`, which has its own `go.mod`, run it inside that module's directory or from an application that requires it ([reference](../reference/README.md)).

Two complete programs show the pieces together, each its own Go module with its own tests:

- [`examples/chat`](../../examples/chat/README.md) is the reference workload: typed routes over Postgres, a Provider, and a WebSocket per room fed by `LISTEN`/`NOTIFY`, with the observability, security and shutdown settings of this guide.
- [`examples/shop`](../../examples/shop/README.md) is two services that talk over HTTP: a catalog behind JWT and an orders service that asks it. It has a located 400 from a handler, a WebSocket that only sends, a stream of events, an upload, and a test for each.

## Reading order
1. [Getting started](./getting-started.md): install, a first app, good and bad requests, a Registration refusal.
2. [A new application](./new-application.md): `bites new` and the skeleton it writes; `-auth` adds sign-in.
3. [Handlers](./handlers.md): the shape of a handler, Input and output, errors, services, the context.
4. [Routing](./routing.md): patterns, methods, 404 and 405, groups, the order a request goes through.
5. [Requests](./requests.md): source tags, `Body`, optional and nullable fields, wire names, JSON bodies.
6. [Validation](./validation.md): `validate`, `pattern` and `example` tags, `Validate`, the 400 that lists every mistake.
7. [Forms and uploads](./forms-and-uploads.md): the `Form` section and `Upload`, with the limits an upload requires.
8. [Errors](./errors.md): problem+json, status errors, unknown errors, panics, the request ID.
9. [Responses](./responses.md): status wrappers, headers, cookies, text, bytes, interface returns.
10. [Files](./files.md): sending a file from an `os.Root` or an `fs.FS`.
11. [Conditional requests](./conditional-requests.md): 304 for a client that has the version, and writes that check the version they read.
12. [Streaming and SSE](./streaming.md): responses written over time, and Server-Sent Events.
13. [Middleware](./middleware.md): writing one, where it runs, what it can see.
14. [CORS, request IDs, access logs and timeouts](./first-party-middleware.md): `CORS`, `RequestID`, the `Timeout` route option, the access log.
15. [Idempotency keys](./idempotency.md): answering a repeated write with the first answer.
16. [Providers](./providers.md): filling Input fields, such as the signed-in user, and replacing them in a test.
17. [Policies](./policies.md): every route states who may call it: policies, admin groups, public routes, testing.
18. [Security](./security.md): security headers, Bearer, Basic and API keys, rate limiting, sessions, CSRF.
19. [WebSockets](./websockets.md): typed routes, sending, topics, closing.
20. [The OpenAPI document](./openapi.md): serving the API description the types carry, and enriching it.
21. [Limits and timeouts](./limits.md): the limits on by default, and how to change them.
22. [Configuration](./configuration.md): settings from flags, the environment and files, every wrong one listed at once, with the `config` module.
23. [Using the database](./database.md): declared statements checked before the first request, rows into structs, transactions, pages, with `pg`.
24. [Migrating the database](./migrations.md): numbered SQL files applied at start, once for all instances.
25. [SQLite](./sqlite.md): one file and one instance, with the `sqlite` module.
26. [Deploying](./deploying.md): listening, TLS, graceful shutdown, health, gzip, proxies.
27. [Observability](./observability.md): Observers, the access log, Prometheus metrics, following a request across services.
28. [Testing](./testing.md): `bitetest`, a clock you move, a WebSocket client.
29. [Mounting an http.Handler](./mounting-net-http.md): pprof, a file server or any `net/http` handler on a route, and moving a `net/http` application over.
30. [The API documentation UI](./api-docs-ui.md): Swagger UI or Scalar from the `docsui` module.
31. [Writing descriptions as doc comments](./doc-comments.md): doc comments become the API document's descriptions and deprecations.
32. [Building the documentation site](./documentation-site.md): rendering these pages to static HTML.
33. [Background jobs](./background-jobs.md): work a request starts but does not wait for, with `pg/jobs`.
34. [Calling other services](./http-client.md): outbound calls with the `httpclient` module.
35. [Storing files](./storage.md): a directory, S3 or memory behind one interface, ranges, temporary URLs.
36. [Caching and locks](./caching.md): `Remember`, stale values, counting in a window, locks across instances, with `cache`.
37. [Working in the repository and releasing it](./releasing.md): `go.work`, `GOWORK=off`, the surface golden files, `cmd/release`.
38. [Coming from Gin, Echo or Fiber](./coming-from-gin-echo-fiber.md): each task in the three frameworks and in bites, what bites leaves out, what waits on the roadmap.
39. [Serving gRPC](./grpc.md): gRPC beside the HTTP routes with `grpcbites`, under the app's policies.
40. [Coming from Huma](./coming-from-huma.md): moving one group of routes at a time, each Huma spelling in bites, what behaves differently.
