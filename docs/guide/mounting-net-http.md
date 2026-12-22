# Mounting an http.Handler

**Serve an existing `net/http` handler (pprof, expvar, a file server) on a route with `stdhttp.Handle`, or serve the whole app from a `net/http` server with `stdhttp.Handler`; both are slow paths outside the allocation budget.**

**Reference:** [`stdhttp`](../reference/stdhttp.md) · **Design:** [Routing](../design/routing.md)

The engine is not `net/http`, and the core never imports it. The `stdhttp` package is where the two meet. It builds an `*http.Request` and an `http.ResponseWriter` over the request and runs the handler.

Use it for what already exists as an `http.Handler`. A route of your own belongs in a typed handler, which costs **2 allocations** where a mounted GET costs **32**.

## Mounting a handler

The pattern is a path, with or without a method before it, as `http.ServeMux` writes it. A path with a trailing slash covers a subtree, and the handler sees the full path.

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
Like every route, a mount states who may call it. `operators` is the application's policy here. See [policies](./policies.md). A mount takes a [`Router`](../reference/app.md#router), which is `app.Public()` or `app.Require(...)`, so a mount that states neither does not compile.

The `net/http/pprof` import registers its handlers on `http.DefaultServeMux`. Mounting that mux serves `/debug/pprof/` and the profiles under it.

To hand a handler the path without its prefix, wrap it as you would in `net/http`:

<!-- compiles: body -->
```go
files := http.StripPrefix("/assets", http.FileServer(http.Dir("public")))
stdhttp.Handle(app.Public(), "/assets/", files)
```
### Methods

A pattern with no method registers the handler for GET, POST, PUT, PATCH, DELETE and OPTIONS. A HEAD request is served by the GET route, with the `Content-Length` the handler set. Any other method is a 405 with an `Allow` header.

Put the method in the pattern when you want fewer or more, as `http.ServeMux` does. `"GET /version"` is a read-only mount, and `"PROPFIND /dav/"` serves a method outside the standard set for a WebDAV handler.

<!-- compiles: body -->
```go
stdhttp.Handle(app.Public(), "GET /version", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
	w.Write([]byte("v1.2.3"))
}))
```
### Paths with a value in them

A mount takes a literal path or a subtree, not a wildcard. Mount the subtree and give it an `http.ServeMux`, which matches `{id}` and sets `Request.PathValue`:

<!-- compiles: body -->
```go
items := http.NewServeMux()
items.HandleFunc("GET /items/{id}", func(w http.ResponseWriter, r *http.Request) {
	w.Write([]byte("item " + r.PathValue("id")))
})
stdhttp.Handle(app.Public(), "GET /items/", items)
```
A path of your own with a value in it is better as a [typed route](./routing.md).

### Under a prefix

To mount under a prefix, make the Router with [`Group`](../reference/policies.md#routergroup). The group's prefix goes in front of the pattern, and its policies, middleware and Providers apply.

<!-- compiles: body -->
```go
ops := app.Require(bites.Allow(operators)).Group("/ops")
stdhttp.Handle(ops, "/debug/pprof/", http.DefaultServeMux) // served at /ops/debug/pprof/
```
### What a mount is not

- A mount is not in the [OpenAPI document](./openapi.md). Its routes carry [`bites.Undocumented()`](../reference/openapi.md#undocumented), since a handler's types say nothing about what it serves.
- `Handle` panics, naming the pattern and the line, for a nil Router or handler.
- `Handle` panics for a method that is empty or in lower case: `"get /x"` would never match a request.
- `Handle` panics for a path with a wildcard, `"/items/{id}"`, and says which subtree to mount.

## Protecting it

A mount is a set of ordinary typed routes, so the route options of [the other pages](./middleware.md) apply. A profile endpoint should not be public, so it states a [policy](./policies.md), which runs before the handler for every method:

<!-- compiles: body -->
```go
stdhttp.Handle(app.Require(bites.Allow(operators)), "/debug/pprof/", http.DefaultServeMux,
	bites.Timeout(2*time.Minute),
	bites.MaxBody(1<<20))
```
A request the policy denies never reaches the handler.

`MaxBody` bounds the request body a handler may read. The body is read whole before the handler runs, so a mount is the wrong place for an upload that should stream. Use an [`Upload`](./forms-and-uploads.md) route.

## What the handler gets and what it cannot do

The handler sees:

- the method, the decoded path, the query, every header, `Host` and `RemoteAddr`;
- the body for POST, PUT, PATCH and OPTIONS;
- a context that is cancelled when the client leaves.

It can write, set headers and flush. A handler that flushes streams, so a `pprof` profile of 30 seconds or an event stream reaches the client as it is written. A response the handler finishes before it flushes and before **32 KiB** is sent with a `Content-Length`.

A HEAD is answered at the handler's first flush, or after **32 KiB**. The handler's context is then cancelled and its writes fail, since nothing more can be sent.

**Panics:** a panic is a 500 before the first flush and a cut connection after it. The log line holds the stack of the handler. A panic with `http.ErrAbortHandler` cuts the answer and logs nothing, as in `net/http`.

It cannot:

- write after it returned: a goroutine it left behind gets an error from `Write`;
- hijack the connection, since the engine owns it;
- set per-request deadlines through `http.ResponseController`, since the route's [limits](./limits.md) apply;
- send trailers or 1xx responses, which are dropped;
- see `Request.TLS`.

[The reference](../reference/stdhttp.md) lists them all with the measured cost.

## A reverse proxy

`httputil.ReverseProxy` is an `http.Handler`, so a route that forwards to another service is a mount of it.

Gin has no proxy of its own. Echo's `middleware.Proxy` builds this same `httputil.ReverseProxy` for each request, and Fiber's `proxy` is a client of fasthttp's. Here the proxy states who may call it like every route, and the Router's middleware runs before it.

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
The upstream gets:

- the method, the query, the headers and the body;
- the full path (`/legacy/orders`, the prefix included). Wrap the proxy in `http.StripPrefix` to drop it;
- an `X-Forwarded-For` naming the peer's address. That is `RemoteAddr`, the address of the proxy in front when there is one.

The client gets the upstream's status, headers and body. An upstream that flushes is streamed to the client chunk by chunk (`TestAReverseProxyMountedWithHandleForwardsMethodPathQueryBodyAndTheClientAddress` and `TestAReverseProxyStreamsAnUpstreamThatFlushesChunkByChunk` in `stdhttp/recipes_test.go`).

What a mount cannot do limits the proxy. Each limit is held by a test:

- **The request body is read whole before the proxy runs**, up to the route's [`MaxBody`](../reference/input.md#maxbody) (**1 MiB** by default). A large upload is refused with a 413 rather than streamed. Raise `MaxBody` on the mount for the largest body you forward.
- **A body on GET, HEAD and DELETE is not read**, so the upstream gets none.
- **No WebSocket goes through it.** The proxy cannot hijack the connection, so an upgrade is its 502 (`can't switch protocols using non-Hijacker ResponseWriter`). Serve the socket from the upstream's own address, or move the route into the app as a [WebSocket route](./websockets.md).
- **The upstream's trailers are dropped**, and its `Trailer` header with them. gRPC, which ends every answer with trailers, cannot be proxied this way.
- **It is the slow path:** about **32 allocations** a GET and **35** a POST of 1 KiB, before the proxy's own.

A proxy with several upstreams, retries or health checks is a `Director`/`Rewrite` and a `Transport` of your own around `httputil.ReverseProxy`, mounted the same way. One built into bites waits on the [roadmap](../roadmap.md) (item 13).

## Serving the app from a net/http server

[`stdhttp.Handler(app)`](../reference/stdhttp.md#stdhttphandler) is the other way round: it returns the whole app as an `http.Handler`. Use it to move an existing `net/http` service to bites one route at a time, and to keep tests written with `httptest`.

Call it after the last route, since it starts serving the app.

The app has no `Shutdown` method. It stops when the context given to its `ListenAndServe` ends, so an app served only through `Handler` is drained by giving it a listener of its own as well. See [deploying](./deploying.md#http2-today-from-a-nethttp-server).

<!-- compiles: body -->
```go
mux := http.NewServeMux()
mux.Handle("/v2/", http.StripPrefix("/v2", stdhttp.Handler(app))) // the routes moved so far
mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
	// everything not moved yet, as before
})
```
A test drives it as it would any handler, through a `ResponseRecorder` or an `httptest.Server`. A WebSocket route needs the server, since a recorder cannot hand the connection over.

<!-- compiles: body -->
```go
h := stdhttp.Handler(app)
rec := httptest.NewRecorder()
h.ServeHTTP(rec, httptest.NewRequest("GET", "/users/7", nil))
```
- Every request is written to the app as HTTP/1.1 over a connection in memory, and the answer is read back. The app behaves exactly as on its own listener.
- A request costs about **64 allocations** instead of 2. Serve the app with `app.ListenAndServe` when it carries the traffic.
- The app sees no TLS through `Handler`, so `Request.Scheme` is `"http"` even when the `net/http` server terminated TLS.
- A client's connection is handed to the app only for a WebSocket the app opened. Every other request passes the mux and middleware in front of `Handler`, whatever its `Upgrade` header says.
- Tests that need no `net/http` are faster with [`bitetest`](./testing.md).
