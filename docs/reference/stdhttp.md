# stdhttp

**The package that mounts a plain `net/http` handler on a route and serves an app as an `http.Handler`, both as slow paths outside the allocation budget, and the only package of the module that imports `net/http`.**

**Guide:** [mounting an http.Handler](../guide/mounting-net-http.md) · **Design:** [Routing](../design/routing.md)

`github.com/nevindra/bites/stdhttp` serves an `http.Handler` (pprof, expvar, `http.FileServer`, a third-party handler) on a bites route ([ADR 0019](../adr/0019-plain-http-handlers-are-a-slow-path.md)). It is separate so the core never imports `net/http` and an application that mounts nothing links none of it. Each request builds an `*http.Request` and a `ResponseWriter` and runs the handler on a goroutine of its own; a mounted GET allocates 32 times, a POST with a 1 KiB body 35 and a GET whose handler flushes three times 31 to 39, against 2 for a typed JSON request. The names here carry the `stdhttp.` prefix in their headings because they live in another package.

## What a mounted handler sees and can do

The handler sees the method, the decoded path (`RawPath` when it differs), the query, `RequestURI`, every header, `Host`, `RemoteAddr`, `ContentLength`, the engine's context (cancelled when the client leaves) and, for POST, PUT, PATCH and OPTIONS, the body, read whole up to the route's `MaxBody`. `Request.TLS` is nil, and a body on GET, HEAD and DELETE is not read.

It can `WriteHeader`, set `Header`, `Write` and `Flush` (also through `http.NewResponseController(w).Flush()`). The response is buffered and sent with a `Content-Length` when the handler returns before it flushes and before it has written 32 KiB; otherwise it is streamed, chunked. A 204 and a 304 carry no body and a `Write` on them returns `http.ErrBodyNotAllowed`. A write or a flush after the handler returned is an error, as when a goroutine the handler left behind still holds the writer.

A panic is a 500 before the first flush and a cut connection after it, and the error on the log line holds the panic and the stack of the handler that raised it. A panic that no answer can carry (the client left, or the HEAD was answered) is a line of its own, `panic in a mounted handler`, with `panic` and `stack`. A panic with `http.ErrAbortHandler`, with which `httputil.ReverseProxy` gives up when its upstream dies half way, cuts the answer and logs nothing, as in `net/http`: before the first flush the client gets the status the handler wrote (500 when it wrote none) and a body cut before its first byte. A HEAD has no body to cut, so it is answered with that status.

A HEAD request is served by the GET mount, and what the handler writes is dropped. It is answered when the handler returns, flushes or has written 32 KiB. Its `Content-Length` is that of a body the handler finished within 32 KiB, or the one the handler set, as `http.FileServer` and `httputil.ReverseProxy` do; with neither there is none. A handler still running once the head is sent has its context cancelled and its writes return an error, so an endless body ends.

Not supported: a wildcard in the pattern (`Request.PathValue` and `Request.Pattern` are empty until an `http.ServeMux` inside the handler sets them), `Hijack` and the deadline setters (the `ResponseController` returns an error), trailers and 1xx responses (dropped), HTTP/2 push, and a `Content-Length` set by the handler on any answer but a HEAD's (the engine's replaces it). The request is built by a Provider that `Handle` registers on the Router ([ADR 0023](../adr/0023-provided-sections-are-checked-at-registration.md)). A mounted route shows in the OpenAPI document as operations answering `Bytes`, `Stream`, `NoContent` and `NotModified`.

### `stdhttp.Handle`

```go
func Handle(r *bites.Router, pattern string, h http.Handler, opts ...bites.RouteOption)
```

Handle serves `h` on `pattern`, written as an `http.ServeMux` pattern without wildcards: an optional method, a space and a path. `"GET /metrics"` serves GET (and HEAD, which a GET route answers) and nothing else, so another method is a 405 with an `Allow` header; a method outside `Methods` is allowed, in upper case (`"PROPFIND /dav/"`); a pattern with no method (`"/debug/pprof/"`) serves every method of `Methods`. A path that ends in a slash covers a subtree, and one that ends in `/{$}` only itself. A path with a wildcard (`"GET /items/{id}"`, `"/files/{rest...}"`) is refused: `stdhttp.Handle mounts a handler for a literal path or a subtree: mount "/items/" and use an http.ServeMux inside, or write a typed route`. The handler sees the full path, the Router's prefix included; wrap it in `http.StripPrefix` to hand it the rest. A mounted handler takes any query key: `Handle` puts [`AcceptUnknownQueryKeys`](./input.md#acceptunknownquerykeys) before `opts`, so a `RejectUnknownQueryKeys` in `opts` wins. It is not bounded by `Limits.HandlerTimeout`, the 30 s a typed route gets, which would cut pprof's default 30 s CPU profile and a long reverse-proxy call; a `Timeout` in `opts` bounds it. `opts` are the route options of the typed routes (`MaxBody`, `Timeout`, `Use`), and like every route a mount states who may call it by the Router it is given, `app.Public()` or `app.Require(policy)` ([ADR 0102](../adr/0102-every-route-states-its-policy-or-that-it-is-public-and-a-route-that-states-neither-is-refused.md)); a Router made by `Group` puts its prefix in front of the pattern, and its policies, middleware and Providers apply. The routes are left out of the app's API document: each carries [`bites.Undocumented`](./openapi.md#undocumented), so a `Summary` or `Description` in `opts` is refused. It panics at the line that called it, naming the pattern, for a nil Router, a nil handler, a pattern that starts with a space (an empty method), a method that is not upper case and a path that does not start with a slash (a host in the pattern is not supported); a conflict with another route is refused by `Check` like any other. It replaces `Mount`, `MountGroup` and `MountMethods`.

### `stdhttp.Methods`

```go
func Methods() []string
```

Methods returns the set `Handle` registers for a pattern with no method, GET, POST, PUT, PATCH, DELETE and OPTIONS, in a slice of the caller's own. A HEAD request is served by the GET route, with the handler's body dropped and the `Content-Length` it set kept.

### `stdhttp.Handler`

```go
func Handler(app *bites.App) http.Handler
```

Handler returns `app` as an `http.Handler`, for a `net/http` server that serves it beside other handlers (routes moved to bites one at a time behind an existing mux, with `http.StripPrefix` in front when it sits under a prefix) and for a test that drives it with `httptest` ([ADR 0019](../adr/0019-plain-http-handlers-are-a-slow-path.md)). The app is served on an in-memory listener as `bitetest` serves it, and each request is written to it as HTTP/1.1 and its answer read back, so every behaviour of the app is the one it has on its own listener: limits, middleware, refusals, gzip, problem+json, streams and SSE, which are flushed as they arrive.

- It starts serving the app, as `Listen` does: a route registered after it panics, so call it after the last route. It stops with the app's other listeners when the context given to `ListenAndServe` or `Serve` ends, and the app has no other way to stop, so an app served only through `Handler` is never drained: give it a listener as well (`TestAnAppServedThroughHandlerStopsWhenTheContextOfItsOwnListenerEnds`). A request after that is a 503 problem+json. It panics for a nil app, and with the error of a Service whose Start failed (ADR 0079).
- The app sees the method, the path and query of the request's URL, its `Host`, every header but the hop-by-hop ones, the body (streamed, chunked when its length is unknown) and `RemoteAddr` as the peer, so `TrustedProxies` decide on the real client. When the client leaves, the app's context is cancelled with `ErrClientGone`.
- The answer's status, headers and body reach the `ResponseWriter` as the app wrote them. A body the app cut (a stream that failed) aborts the response with `http.ErrAbortHandler`, so the client sees a cut answer.
- A WebSocket handshake (a GET over HTTP/1.1 with `Upgrade: websocket`) that the app answers with a 101 takes the connection over with `Hijack` and joins it to the app's, so a WebSocket route works under an HTTP/1.1 server (`httptest.NewServer` among them), and under a server that also speaks HTTP/2, since a request over HTTP/2 cannot carry `Upgrade` and a client opens its WebSocket on an HTTP/1.1 connection to the same port; a `ResponseWriter` that cannot hijack (`httptest.ResponseRecorder`) gets a 501 problem+json, and the app is not asked. The app's refusal of a handshake (a 400, a 403 for its Origin) is relayed like any answer and the connection stays the `net/http` server's, so the client's next request passes the mux and middleware in front. An `Upgrade` to any other protocol is ignored.
- A header whose name or value would split the head (a test can build one) is a 400 problem+json, and the app never sees it.
- The app sees no TLS: `Request.Scheme` is `"http"` unless a trusted proxy says otherwise, even when the `net/http` server terminated TLS itself, so `SecurityHeaders` sends no HSTS and `Request.PublicURL` builds `http://` links, and `Request.VerifiedChains` is empty. Trailers are dropped.
- A typed JSON GET through it allocates 64 times (with the `ResponseRecorder`'s own) and takes about 5 µs on a Ryzen 7 9700X, against 2 allocations for the same request on the app's own listener.
