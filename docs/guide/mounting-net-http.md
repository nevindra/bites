# Mounting an http.Handler

**An existing `net/http` handler (pprof, expvar, a file server, a third-party handler) is served on a route with `stdhttp.Handle`, and the whole app is served from a `net/http` server with `stdhttp.Handler`, both as slow paths that sit outside the allocation budget.**

**Reference:** [`stdhttp`](../reference/stdhttp.md) · **Design:** [Routing](../design/routing.md)

The engine is not `net/http`, and the core never imports it ([ADR 0019](../adr/0019-plain-http-handlers-are-a-slow-path.md)). The `stdhttp` package is where the two meet: it builds an `*http.Request` and an `http.ResponseWriter` over the request and runs the handler. Reach for it for what already exists as an `http.Handler`; a route of your own belongs in a typed handler, which costs 2 allocations where a mounted GET costs 32.

## Mounting a handler

The pattern is an `http.ServeMux` pattern: a path, with or without a method before it. A path with a trailing slash covers a subtree, as in `http.ServeMux`, and the handler sees the full path.

<!-- compiles: decls -->
```go
// operators is the policy of the debugging routes. A real one asks for the signed-in user
// (see Policies); a header stands in for it here.
func operators(_ context.Context, d struct {
	XOps string `header:"X-Ops"`
}) error {
	if d.XOps != "on-call" {
		return bites.Forbidden("operators only")
	}
	return nil
}
```

<!-- compiles: body -->
```go
stdhttp.Handle(app.Require(bites.Allow(operators)), "/debug/pprof/", http.DefaultServeMux)
```

Like every route a mount states who may call it ([policies](./policies.md)): `operators` is the application's policy here, and a mount takes a [`Router`](../reference/app.md#router), which is `app.Public()` or `app.Require(...)`, so a mount that states neither does not compile. The `net/http/pprof` import registers its handlers on `http.DefaultServeMux`, so mounting that mux serves `/debug/pprof/` and the profiles under it. To hand a handler the path without its prefix, wrap it as you would in `net/http`:

<!-- compiles: body -->
```go
files := http.StripPrefix("/assets", http.FileServer(http.Dir("public")))
stdhttp.Handle(app.Public(), "/assets/", files)
```

A pattern with no method registers the handler for GET, POST, PUT, PATCH, DELETE and OPTIONS; a HEAD request is served by the GET route. Any other method is a 405 with an `Allow` header. Put the method in the pattern when you want fewer or more, as `http.ServeMux` does: `"GET /version"` is a read-only mount, and `"PROPFIND /dav/"` serves a method outside the standard set for a WebDAV handler.

<!-- compiles: body -->
```go
stdhttp.Handle(app.Public(), "GET /version", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
	w.Write([]byte("v1.2.3"))
}))
```

To mount under a prefix, make the Router with [`Group`](../reference/policies.md#routergroup): the group's prefix goes in front of the pattern, and its policies, middleware and Providers apply.

<!-- compiles: body -->
```go
ops := app.Require(bites.Allow(operators)).Group("/ops")
stdhttp.Handle(ops, "/debug/pprof/", http.DefaultServeMux) // served at /ops/debug/pprof/
```

A mount is not in the [OpenAPI document](./openapi.md): its routes carry [`bites.Undocumented()`](../reference/openapi.md#undocumented), since a handler's types say nothing about what it serves. `Handle` panics, naming the pattern and the line, for a nil Router or handler and for a method that is empty or in lower case (`"get /x"` would never match a request).

## Protecting it

A mount is a set of ordinary typed routes, so the route options of [the other pages](./middleware.md) apply. A profile endpoint should not be public, so it states a [policy](./policies.md), which runs before the handler for every method:

<!-- compiles: body -->
```go
stdhttp.Handle(app.Require(bites.Allow(operators)), "/debug/pprof/", http.DefaultServeMux,
	bites.Timeout(2*time.Minute),
	bites.MaxBody(1<<20))
```

A request the policy denies never reaches the handler. The `MaxBody` bounds the request body a handler may read, which is read whole before the handler runs, so a mount is the wrong place for an upload that should stream (use an [`Upload`](./forms-and-uploads.md) route).

## What the handler gets and what it cannot do

The handler sees the method, the decoded path, the query, every header, `Host`, `RemoteAddr`, the body for POST, PUT, PATCH and OPTIONS, and a context that is cancelled when the client leaves ([ADR 0016](../adr/0016-the-handler-context-is-cancelled-on-disconnect.md)). It can write, set headers, and flush; a handler that flushes streams, so a `pprof` profile of 30 seconds or an event stream reaches the client as it is written. A response the handler finishes before it flushes and before 32 KiB is sent with a `Content-Length`.

It cannot hijack the connection (the engine owns it), set per-request deadlines through `http.ResponseController` (the route's [limits](./limits.md) apply), send trailers or 1xx responses (dropped), or see `Request.TLS`. [The reference](../reference/stdhttp.md) lists them all with the measured cost.

## A reverse proxy

**`httputil.ReverseProxy` is an `http.Handler`, so a route that forwards to another service is a mount of it.** Gin has no proxy of its own and Echo's `middleware.Proxy` builds this same `httputil.ReverseProxy` for each request, while Fiber's `proxy` is a client of fasthttp's; here the proxy states who may call it like every route, and the Router's middleware runs before it.

<!-- compiles -->
```go
package main

import (
	"net/http/httputil"
	"net/url"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/stdhttp"
)

func main() {
	app := bites.New()
	legacy, _ := url.Parse("http://legacy.internal:8080")
	stdhttp.Handle(app.Public(), "/legacy/", httputil.NewSingleHostReverseProxy(legacy))
	_ = app
}
```

The upstream gets the method, the full path (`/legacy/orders`, the prefix included: wrap the proxy in `http.StripPrefix` to drop it), the query, the headers, the body, and an `X-Forwarded-For` naming the peer's address (`RemoteAddr`, the address of the proxy in front when there is one); the client gets the upstream's status, headers and body, and an upstream that flushes is streamed to the client chunk by chunk (`TestAReverseProxyMountedWithHandleForwardsMethodPathQueryBodyAndTheClientAddress` and `TestAReverseProxyStreamsAnUpstreamThatFlushesChunkByChunk` in `stdhttp/recipes_test.go`). What a mount cannot do limits the proxy, each limit held by a test:

- **The request body is read whole before the proxy runs**, up to the route's [`MaxBody`](../reference/input.md#maxbody) (1 MiB by default), so a large upload is refused with a 413 rather than streamed; raise `MaxBody` on the mount for the largest body you forward.
- **A body on GET, HEAD and DELETE is not read**, so the upstream gets none.
- **No WebSocket goes through it**: the proxy cannot hijack the connection, so an upgrade is its 502 (`can't switch protocols using non-Hijacker ResponseWriter`). Serve the socket from the upstream's own address, or move the route into the app as a [WebSocket route](./websockets.md).
- **The upstream's trailers are dropped**, and its `Trailer` header with them, so gRPC, which ends every answer with trailers, cannot be proxied this way.
- **It is the slow path**: about 32 allocations a GET and 35 a POST of 1 KiB, before the proxy's own.

A proxy with several upstreams, retries or health checks is a `Director`/`Rewrite` and a `Transport` of your own around `httputil.ReverseProxy`, mounted the same way; one built into bites waits on the [roadmap](../roadmap.md) (item 13).

## Serving the app from a net/http server

**[`stdhttp.Handler(app)`](../reference/stdhttp.md#stdhttphandler) is the other way round: it returns the whole app as an `http.Handler`.** Use it to move an existing `net/http` service to bites one route at a time, and to keep tests written with `httptest`. Call it after the last route, since it starts serving the app. The app has no `Shutdown` method: it stops when the context given to its `ListenAndServe` ends, so an app served only through `Handler` is drained by giving it a listener of its own as well ([deploying](./deploying.md#http2-today-from-a-nethttp-server)).

<!-- compiles: body -->
```go
mux := http.NewServeMux()
mux.Handle("/v2/", http.StripPrefix("/v2", stdhttp.Handler(app))) // the routes moved so far
mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
	// everything not moved yet, as before
})
```

A test drives it as it would any handler, through a `ResponseRecorder` or an `httptest.Server`; a WebSocket route needs the server, since a recorder cannot hand the connection over.

<!-- compiles: body -->
```go
h := stdhttp.Handler(app)
rec := httptest.NewRecorder()
h.ServeHTTP(rec, httptest.NewRequest("GET", "/users/7", nil))
```

Every request is written to the app as HTTP/1.1 over a connection in memory and the answer read back, so the app behaves exactly as on its own listener, and a request costs about 64 allocations instead of 2. Serve the app with `app.Listen` when it carries the traffic; the app sees no TLS through `Handler`, so `Request.Scheme` is `"http"` even when the `net/http` server terminated TLS. Tests that need no `net/http` are faster with [`bitetest`](./testing.md).
