# stdhttp

**The package that mounts a plain `net/http` handler on a route, as a slow path outside the allocation budget, and the only package of the module that imports `net/http`.**

**Guide:** [mounting an http.Handler](../guide/mounting-net-http.md) · **Design:** [Routing](../design/routing.md)

`github.com/nevindra/bites/stdhttp` serves an `http.Handler` (pprof, expvar, `http.FileServer`, a third-party handler) on a bites route ([ADR 0019](../adr/0019-plain-http-handlers-are-a-slow-path.md)). It is separate so the core never imports `net/http` and an application that mounts nothing links none of it. Each request builds an `*http.Request` and a `ResponseWriter` and runs the handler on a goroutine of its own; a mounted GET allocates 32 times, a POST with a 1 KiB body 35 and a GET whose handler flushes three times 31 to 39, against 2 for a typed JSON request. The names here carry the `stdhttp.` prefix in their headings because they live in another package.

There is no way to hand an App to a `net/http` server: the App owns the listener. To move a `net/http` application over, [mount its mux in the app](../guide/mounting-net-http.md#moving-an-existing-nethttp-application) with `Handle(app.Public(), "/", oldMux)`.

## What a mounted handler sees and can do

The handler sees the method, the decoded path (`RawPath` when it differs), the query, `RequestURI`, every header, `Host`, `RemoteAddr`, `ContentLength`, the engine's context (cancelled when the client leaves) and the body. `Request.TLS` is nil.

The body the client sent is passed on for every method, a GET, HEAD or DELETE with one included. It is read whole before the handler runs, chunked or not, so `Request.ContentLength` is its length (-1 when chunked) and a request with none has `http.NoBody`. Over the route's [`MaxBody`](./input.md#maxbody) (1 MiB by default) it is a 413, and past [`BodyTimeout`](./input.md#bodytimeout) a 408. A typed route on GET, HEAD or DELETE may have no `Body`: moved there, the values go in the query, or the route becomes a POST.

A body sent with a `Content-Encoding` is a 415 unless the app decodes it, with [`Options.Decompression`](./app.md#options) or [`Decompress`](./input.md#decompress) on the mount. Decoded, it reaches the handler with no `Content-Encoding` and with the `Content-Length` of the decoded body, so a handler or a proxy that goes by the header does not decode it a second time.

It can `WriteHeader`, set `Header`, `Write` and `Flush` (also through `http.NewResponseController(w).Flush()`). The response is buffered and sent with a `Content-Length` when the handler returns before it flushes and before it has written 32 KiB; otherwise it is streamed, chunked. A 204 and a 304 carry no body and a `Write` on them returns `http.ErrBodyNotAllowed`. A write or a flush after the handler returned is an error, as when a goroutine the handler left behind still holds the writer.

A panic is a 500 before the first flush and a cut connection after it, and the error on the log line holds the panic and the stack of the handler that raised it. A panic that no answer can carry (the client left, or the HEAD was answered) is a line of its own, `panic in a mounted handler`, with `panic` and `stack`. A panic with `http.ErrAbortHandler`, with which `httputil.ReverseProxy` gives up when its upstream dies half way, cuts the answer and logs nothing, as in `net/http`: before the first flush the client gets the status the handler wrote (500 when it wrote none) and a body cut before its first byte. A HEAD has no body to cut, so it is answered with that status.

A HEAD request is served by the GET mount, and what the handler writes is dropped. It is answered when the handler returns, flushes or has written 32 KiB. Its `Content-Length` is that of a body the handler finished within 32 KiB, or the one the handler set, as `http.FileServer` and `httputil.ReverseProxy` do; with neither there is none. A handler still running once the head is sent has its context cancelled and its writes return an error, so an endless body ends.

Not supported: a wildcard in the pattern (`Request.PathValue` and `Request.Pattern` are empty until an `http.ServeMux` inside the handler sets them), `Hijack` and the deadline setters (the `ResponseController` returns an error), trailers and 1xx responses (dropped), HTTP/2 push, and a `Content-Length` set by the handler on any answer but a HEAD's (the engine's replaces it). The request is built by a Provider that `Handle` registers on the Router ([ADR 0023](../adr/0023-provided-sections-are-checked-at-registration.md)). A mounted route is left out of the OpenAPI document ([`Handle`](#stdhttphandle)).

### `stdhttp.Handle`

```go
func Handle(r *bites.Router, pattern string, h http.Handler, opts ...bites.RouteOption)
```

Handle serves `h` on `pattern`, written as an `http.ServeMux` pattern without wildcards: an optional method, a space and a path. `"GET /metrics"` serves GET (and HEAD, which a GET route answers) and nothing else, so another method is a 405 with an `Allow` header; a method outside `Methods` is allowed, in upper case (`"PROPFIND /dav/"`); a pattern with no method (`"/debug/pprof/"`) serves every method of `Methods`. A path that ends in a slash covers a subtree, and one that ends in `/{$}` only itself. A path with a wildcard (`"GET /items/{id}"`, `"/files/{rest...}"`) is refused: `stdhttp.Handle mounts a handler for a literal path or a subtree: mount "/items/" and use an http.ServeMux inside, or write a typed route`. The handler sees the full path, the Router's prefix included; wrap it in `http.StripPrefix` to hand it the rest. A mounted handler takes any query key: `Handle` puts [`AcceptUnknownQueryKeys`](./input.md#acceptunknownquerykeys) before `opts`, so a `RejectUnknownQueryKeys` in `opts` wins. It is not bounded by `Limits.HandlerTimeout`, the 30 s a typed route gets, which would cut pprof's default 30 s CPU profile and a long reverse-proxy call; a `Timeout` in `opts` bounds it. `opts` are the route options of the typed routes (`MaxBody`, `Timeout`, `Use`), and like every route a mount states who may call it by the Router it is given, `app.Public()` or `app.Require(policy)` ([ADR 0102](../adr/0102-every-route-states-its-policy-or-that-it-is-public-and-a-route-that-states-neither-is-refused.md)); a Router made by `Group` puts its prefix in front of the pattern, and its policies, middleware and Providers apply. A mounted handler gets the body sent with any method, and each route it makes has [`RouteInfo.Mounted`](./middleware.md#routeinfo) set. The routes are left out of the app's API document: each carries [`bites.Undocumented`](./openapi.md#undocumented), so a `Summary` or `Description` in `opts` is refused. It panics at the line that called it, naming the pattern, for a nil Router, a nil handler, a pattern that starts with a space (an empty method), a method that is not upper case and a path that does not start with a slash (a host in the pattern is not supported); a conflict with another route is refused by `Check` like any other. It replaces `Mount`, `MountGroup` and `MountMethods`.

### `stdhttp.Methods`

```go
func Methods() []string
```

Methods returns the set `Handle` registers for a pattern with no method, GET, POST, PUT, PATCH, DELETE and OPTIONS, in a slice of the caller's own. A HEAD request is served by the GET route, with the handler's body dropped and the `Content-Length` it set kept.
