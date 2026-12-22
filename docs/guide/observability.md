# Observability

**Watch a running app with Observers (the access log, Prometheus metrics, or your own), and follow a request across services with W3C trace context.**

**Reference:** [Observability](../reference/observability.md) · **Design:** [Observability](../design/observability.md)

Everything here is given to the app when it is made. Health and readiness probes, which an orchestrator needs, are on [the deploying page](./deploying.md#health-readiness-and-the-shutdown-delay).

## Watching every request with an Observer

An [`Observer`](../reference/observability.md#observer) has two methods:

- **Start** runs once the head is parsed and before app middleware.
- **End** runs once after the last byte of the answer was written.

An Observer watches and never answers.

<!-- compiles: decls -->
```go
// slowLog warns about every request that took longer than a limit.
type slowLog struct {
	limit time.Duration
	log   *slog.Logger
}

func (s slowLog) Start(ctx context.Context, req bites.Request) context.Context { return ctx }

func (s slowLog) End(ctx context.Context, req bites.Request, out bites.Outcome) {
	if out.Duration > s.limit {
		s.log.Warn("slow request", "method", req.Method(), "route", out.Route, "status", out.Status, "duration", out.Duration)
	}
}

func newWatched() *bites.App {
	return bites.New(bites.Options{Observers: []bites.Observer{observe.AccessLog(), slowLog{limit: time.Second, log: slog.Default()}}})
}
```

End is given an [`Outcome`](../reference/observability.md#outcome):

- the route pattern that matched (`/users/{id}`, or `""` for a 404 and a 405)
- the status that was sent
- the body bytes read and written, after gzip
- the duration on the app's clock
- whether the request streamed, upgraded to a WebSocket, panicked or was abandoned by its client

### Observer or middleware

Use an Observer to watch and a middleware to act. A middleware can refuse a request or add a header. An Observer cannot.

A middleware sees the chain return. The chain returns before four things an Observer sees:

- a stream's body, which is written after every middleware has returned
- a panic, after which the chain does not return
- the bytes gzip wrote
- the body of an error answer a middleware made, rendered only when it is written

### Rules

- `Options.Observers` takes every Observer at once. Start runs in the order given and End in reverse, so the first one wraps the others. Each End gets the context its own Start returned, which is where a tracer keeps its span.
- A panic in Start is the request's panic: a 500, logged with its stack. A panic in End is logged and closes the connection. The other Observers' End still run.
- End runs on the connection's goroutine after the client has its answer. Keep it short. In a [test](./testing.md), call [`c.WaitEnded()`](../reference/bitetest.md#bitetestclientwaitended) before reading what it recorded, not as soon as the request returns.
- A request the engine refuses before it could parse its head, and the health probes, are not observed.
- A request [`Options.Hosts`](./deploying.md#serving-only-your-own-hosts) refuses with a 421 is observed, Start and End with the status 421, though no middleware runs for it. The access log and the metrics show the requests for a host the list forgot.

An Observer that allocates nothing costs nothing. The typed JSON request stays at **2 allocations** with any number of them.

### Adding to the access log line

[`bites.AddLogAttrs(ctx, slog.Int64("order", id))`](../reference/observability.md#addlogattrs) adds what a handler knows to the access log line. The attributes follow the line's own, after those a Provider or a middleware added. The line that says a request failed also says which order it was about.

- Call it before the handler returns.
- It does nothing on an app with no Observer.
- A request that does not call it pays nothing. One that does pays one allocation for what holds its attributes and one for their slice.

## Reporting failures to a tracker

An Observer is where a failure is sent to Sentry or a tracker like it. It sees three things a middleware does not: the error the handler returned after the middleware, a panic, and a stream cut after its first byte. [`Outcome`](../reference/observability.md#outcome) carries them as `Err`, `Panic` and `Stack`.

<!-- compiles: decls -->
```go
// tracker is what the app needs of Sentry, Bugsnag or the like; the adapter is one method.
type tracker interface {
	report(err error, stack []byte)
}

// toTracker reports the errors worth waking someone for.
type toTracker struct{ t tracker }

func (toTracker) Start(ctx context.Context, req bites.Request) context.Context { return ctx }

func (o toTracker) End(ctx context.Context, req bites.Request, out bites.Outcome) {
	switch {
	case out.Panicked:
		err, ok := out.Panic.(error)
		if !ok {
			err = fmt.Errorf("panic: %v", out.Panic)
		}
		o.t.report(err, out.Stack)
	case out.Err != nil && out.Status >= 500:
		o.t.report(out.Err, nil)
	}
}

func newReported(t tracker) *bites.App {
	return bites.New(bites.Options{Observers: []bites.Observer{observe.AccessLog(), toTracker{t: t}}})
}
```

- `Err` is the value your code returned, so `errors.As(out.Err, &target)` finds your own types in it. A `HasStatus` 404 is in it too. Filter on `out.Status` as above to leave client mistakes out.
- The framework's own answers are not in `Err`. A 400 for a body that does not decode, a 404 and a 405 carry nothing a tracker needs. A client that left is not an error either.
- A middleware that answers an error with a status below 400 has handled it, and `Err` is nil.
- A stream that fails after its first byte has a status that was already sent. `Streamed` is true and `Err` is the function's error.
- `Stack` is the panicking goroutine's stack, a fresh slice that the Observers of the request share. Copy it before changing it. A `panic(nil)` arrives as a `*runtime.PanicNilError`.
- A panic in a WebSocket's `OnMessage` or `OnClose` happens after the upgrade was observed and is not in any Outcome.

## Logging each request

[`AccessLog()`](../reference/observability.md#observeaccesslog) is the Observer that writes one `slog` record per request. It has the real status and size, after a stream has ended and after a panic too.

Its attributes and options are on [the first-party page](./first-party-middleware.md#logging-each-request). That page also shows how a handler's own lines carry `request_id`, `method` and `route`. [`Logger(ctx)`](../reference/observability.md#logger) joins them to the access line by `request_id`.

[`AccessLogOptions`](../reference/observability.md#observeaccesslogoptions) shapes the log:

- **`Skip`** keeps the successes of a noisy route out of it.
- **`Headers`** adds the request headers that say how a request came.

<!-- compiles: decls -->
```go
func newShapedLog(scrape bites.Secret) *bites.App {
	m := observe.NewMetrics()
	app := bites.New(bites.Options{Observers: []bites.Observer{m, observe.AccessLog(observe.AccessLogOptions{
		Skip:    []string{"/metrics"},   // a scrape that succeeds writes no line; one that fails does
		Headers: []string{"User-Agent"}, // header.user-agent on each line of a request that sent it
	})}})
	observe.ServeMetrics(app.Require(bites.BearerToken(scrape)), "/metrics", m) // the token Prometheus sends
	return app
}
```

A scraper that reads `/metrics` every 15 seconds writes **5,760** lines a day that say nothing. With the route in `Skip` they are gone.

A request on a skipped route that fails is still logged: a status of 500 or more, a panic, a stream cut after its status, a client that gave up waiting.

An entry in `Skip` is the route's pattern with its Router's prefix, as `Outcome.Route` has it. `app.Check()` refuses one that is no route's pattern, naming the nearest.

**A secret in a path**, such as the token of a download link, is kept out of the log by `Path`, which returns what is logged instead. A span has its own, [`otelbites.Config.Path`](../reference/otel.md#otelbitesconfig): give both the same function.

`Headers: []string{"User-Agent"}` adds `header.user-agent=curl/8.5` to each line of a request that sent it. A header that carries a credential, such as `Authorization` or `Cookie`, is refused.

## Counting requests for Prometheus

[`NewMetrics()`](../reference/observability.md#observenewmetrics) is an Observer that counts requests by method, route pattern and status code. [`observe.ServeMetrics`](../reference/observability.md#observeservemetrics) writes the counts in the Prometheus text format. Nothing outside the standard library is involved.

<!-- compiles: decls -->
```go
func newCounted(scrape bites.Secret) *bites.App {
	m := observe.NewMetrics()
	app := bites.New(bites.Options{Observers: []bites.Observer{observe.AccessLog(), m}})
	observe.ServeMetrics(app.Require(bites.BearerToken(scrape)), "/metrics", m) // the policy chooses who reads it
	app.Public().Get("/ping", func(ctx context.Context, in struct{}) (bites.Text, error) { return bites.Text{Body: "pong"}, nil })
	return app
}
```

```text
# TYPE http_server_request_duration_seconds histogram
http_server_request_duration_seconds_bucket{method="GET",route="/ping",code="200",le="0.005"} 41
...
http_server_request_duration_seconds_count{method="GET",route="/ping",code="200"} 41
http_server_request_duration_seconds_count{method="GET",route="",code="404"} 7
http_server_response_body_bytes_total{method="GET",route="/ping",code="200"} 164
http_server_abandoned_requests_total{method="GET",route="/ping"} 0
bites_requests_shed_total{method="GET",route="/ping"} 0
http_server_requests_active 1
```

The labels cannot be chosen by a client:

| Label | Values |
|---|---|
| `route` | the pattern you registered, so `/users/1` and `/users/2` are one series; every 404 a scanner sends is in `route=""` |
| `method` | one of the nine standard methods, or `OTHER` |
| `code` | a status your app answered |

The number of series is your routes times the statuses each answers. [`MetricsOptions.MaxSeries`](../reference/observability.md#observemetricsoptions) (**10,000** by default) is the ceiling behind that. `Buckets` changes the histogram's bounds, which are Prometheus' defaults, 5 ms to 10 s.

The metrics route is a route of the app. App middleware runs before it, so put your auth check there. Or serve it from a second `App` on an internal port, since one `Metrics` given to the public app can be served by another.

It is observed like any route and is not in the [API document](./openapi.md). A request counts no allocation once its label set has a series.

## Profiling with pprof and expvar

There is no pprof route of bites' own. Mount the standard library's `net/http/pprof` and `expvar` with [`stdhttp.Handle`](../reference/stdhttp.md#stdhttphandle) on a Router that states who may read them.

Their imports register their handlers on `http.DefaultServeMux`. Mounting that mux on `/debug/pprof/` and `/debug/vars` serves them. See [mounting an http.Handler](./mounting-net-http.md).

<!-- compiles -->
```go
package main

import (
	"context"
	_ "expvar"
	"net/http"
	_ "net/http/pprof"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/stdhttp"
)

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

func main() {
	app := bites.New()
	ops := app.Require(bites.Allow(operators))
	stdhttp.Handle(ops, "/debug/pprof/", http.DefaultServeMux)   // the index, heap, goroutine, profile, trace...
	stdhttp.Handle(ops, "GET /debug/vars", http.DefaultServeMux) // expvar's JSON, memstats included
	_ = app
}
```

Fiber's `pprof` and `expvar` middleware, gin-contrib's `pprof.Register` and echo-contrib's `pprof.Register` serve the same pages with no check of who asks. A profile, the command line and every goroutine's stack are public unless a middleware in front says otherwise. Here a mount on `app.Public()` is a choice written in the code, and a mount that states nothing does not compile.

An operator gets the index, the profiles under it and the variables. The index, a goroutine profile and `/debug/vars` are what the test reads. Anyone else gets the policy's 403, or the 400 naming `header.X-Ops` when the header is missing, since the policy's Input requires it. The handler never runs. The test is `TestPprofAndExpvarMountedBehindAPolicyServeAnOperatorAndRefuseAnyoneElse` in `stdhttp/recipes_test.go`.

A CPU profile (`/debug/pprof/profile?seconds=30`) holds its request for the seconds asked. A `bites.Timeout` given to the mount must be longer than the longest profile you will ask for.

[fgprof](https://github.com/felixge/fgprof) is an `http.Handler` too, mounted the same way, with its module added to your application, never to bites:

```go
stdhttp.Handle(ops, "GET /debug/fgprof", fgprof.Handler())
```

A mounted request is a slow path: about **32 allocations** for a GET where a typed route costs 2 ([the reference](../reference/stdhttp.md)). A profile read by an operator never notices. The mounts are left out of the [API document](./openapi.md). Keep the profiles off the public internet as well when you can, by serving them from a second `App` on an internal port.

## Watching WebSockets

A WebSocket is not a request after its 101, so the Observer's `End` ends there. An Observer that also implements [`SocketObserver`](../reference/observability.md#socketobserver) is told of the socket's life, with no second registration. `Metrics` is one. The first numbers a chat watches are in the same scrape as the request counts:

```text
bites_websocket_connections_open{route="/rooms/{id}"} 1840
bites_websocket_connections_opened_total{route="/rooms/{id}"} 25311
bites_websocket_connections_closed_total{route="/rooms/{id}",reason="client"} 23102
bites_websocket_connections_closed_total{route="/rooms/{id}",reason="queue_full"} 9
bites_websocket_connections_closed_total{route="/rooms/{id}",reason="pong_timeout"} 360
bites_websocket_pongs_missed_total{route="/rooms/{id}"} 1112
```

`reason` says why the socket ended. It is one of eight values:

| `reason` | The socket ended because |
|---|---|
| `client` | the client closed it |
| `server` | you called `Socket.Close` or returned a `CloseError` |
| `handler_error` | `OnMessage` returned an error or panicked |
| `queue_full` | a send overflowed the socket's queue or the app's budget, `ErrSendQueueFull`: a reader too slow |
| `pong_timeout` | the client did not answer a ping |
| `shutdown` | the app was shutting down |
| `client_fault` | the client broke the protocol or a limit on what it may send |
| `lost` | the connection ended with no close handshake |

`queue_full` rising while the open gauge falls says your readers are slow, not that clients left. The same value is `CloseInfo.Cause` in `OnClose`, for a log line without an Observer.

To record sockets elsewhere, implement the three methods next to `Start` and `End`:

<!-- compiles: decls -->
```go
type socketLog struct{ bites.Observer }

func (socketLog) SocketOpened(route string)                       {}
func (socketLog) SocketClosed(route string, info bites.CloseInfo) { _ = info.Cause }
func (socketLog) SocketPongMissed(route string)                   {}
```

- They run on the connection's or the heartbeat's goroutine and must not block.
- A panic in one is logged and the socket is unaffected.
- An app with no such Observer pays nothing per socket.

`modules/otel` records the request span only. It does not record sockets.

## Following a request across services

[`Options.TraceContext`](../reference/observability.md#optionstracecontext) reads the W3C `traceparent` and `tracestate` a caller sent and gives the request a span id of its own. [`TraceFrom(ctx)`](../reference/observability.md#observetracefrom) returns it to every Provider, middleware, handler and Observer.

The access log then carries `trace_id` and `span_id`, so one search finds this service's lines among those of the ingress, the database and the services it calls.

<!-- compiles: decls -->
```go
type Order struct {
	ID string
}

// placeOrder calls another service, passing the trace on.
func placeOrder(ctx context.Context, in struct{ Body Order }) (bites.Text, error) {
	header := map[string]string{}
	if t, ok := observe.TraceFrom(ctx); ok {
		call := t.Child() // the outgoing call is a span of its own, under this request's
		header["traceparent"] = call.Traceparent()
		if t.State != "" {
			header["tracestate"] = t.State
		}
	}
	_ = header // set these on the request to the next service
	return bites.Text{Body: "ok"}, nil
}

func newTraced() *bites.App {
	app := bites.New(bites.Options{TraceContext: bites.TraceContext{Begin: true}, Observers: []bites.Observer{observe.AccessLog()}})
	app.Public().Post("/orders", placeOrder)
	return app
}
```

- A request with one valid `traceparent` gets the caller's trace id, the caller's span as `Parent`, its flags and its `tracestate`. One with none, or an invalid one, has no trace, unless `TraceContext.Begin` is set. Then it begins a trace with a new id and the sampled flag clear.
- The trace is the request's own memory. A goroutine that keeps the context after the request still finds it, and so does a context derived from it.
- Nothing is added to the answer.
- The core records no span. Recording is the job of a tracer, which the [OpenTelemetry module](#opentelemetry) does as an Observer. It sets its own span with [`observe.SetTrace`](../reference/observability.md#observesettrace), so the log lines name the span it records.
- For work that is not a request, such as a job taken from a queue with a traceparent beside it, [`ParseTraceparent`](../reference/observability.md#observeparsetraceparent) reads the header and [`ContextWithTrace`](../reference/observability.md#observecontextwithtrace) puts the trace in a context.

Reading the trace costs no allocation.

## OpenTelemetry

The [`otelbites` package of `modules/otel`](../reference/otel.md) records one OpenTelemetry server span a request. Give your SDK's tracer provider to `otelbites.Tracing`, and give the Observer before `AccessLog`:

<!-- compiles-with: var exporter sdktrace.SpanExporter -->
<!-- compiles: body -->
```go
import "github.com/nevindra/bites/modules/otel" // the package is named otelbites

tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(exporter))
app := bites.New(bites.Options{TraceContext: bites.TraceContext{On: true}, Observers: []bites.Observer{otelbites.Tracing(otelbites.Config{TracerProvider: tp}), observe.AccessLog()}})
```

- **The span is the caller's child.** The `traceparent` the caller sent is its remote parent. Without one the span begins a trace and your sampler decides. `Options.TraceContext` is optional: without it the module reads the header itself.
- **A noisy route can be left out.** `Config.Skip` takes the request and returns true for the ones that get no span, by path: `Skip: func(r bites.Request) bool { return r.Path() == "/metrics" }`.
- **A secret in a path stays out.** `Config.Path` returns the `url.path` to export, as `AccessLogOptions.Path` does for the log.
- **A sampler sees no attribute.** A head sampler decides on the span's name (the method) and kind. To drop a route by its path, use `Config.Skip`.
- **Your spans are its children.** The context the handler gets holds the span, so the statements and jobs below, and any span you start with `ctx`, are its children.
- **One id everywhere.** The module gives the request the span's ids. [`TraceFrom`](../reference/observability.md#observetracefrom), an outgoing call's `TraceFrom(ctx).Child().Traceparent()` and the access log's `trace_id` and `span_id` name the span it records.
- **What is recorded.** The span is named `GET /users/{id}` from the route pattern, with the method, route, status and body sizes of the HTTP semantic conventions. A 5xx and a panic are errors, a 4xx is not, and a client that left is an `abandoned` event.

It costs **7 allocations** a request with a no-op provider and **16** when sampled, the module's own. The core's two are unchanged.

### Statements and jobs

[`modules/otelpg`](../reference/otelpg.md) records a span for each statement of `modules/pg` and each attempt of a `modules/pg/jobs` job. The trace of a request then shows the SQL it ran, the jobs it enqueued, and the SQL each attempt ran. Give the same provider to all three:

<!-- compiles-with: var tp trace.TracerProvider; var settings struct{ DatabaseURL bites.Secret } -->
<!-- compiles: body -->
```go
spans := otelpg.Config{TracerProvider: tp}
pool := pg.Open(settings.DatabaseURL, pg.Options{Observers: []pg.Observer{otelpg.Statements(spans)}})
queue := jobs.NewWith(pool, jobs.Options{Observers: []jobs.Observer{otelpg.Jobs(spans)}})
```

- **The slow-statement log stays.** `pg.Options.Observers` are told beside the pool's log, so `SlowQuery` and `Log` work as before. Turn the log off with `SlowQuery: -1`.
- **A statement is a span only inside a span.** Inside a request or a job it is the child of that span, named `SELECT users.go:12 pg.NewQuery[app.User]` after its declaration, and it starts and ends when the statement did. The worker's poll, `Check` and the migrations run outside any span and record none.
- **A job's attempt is the child of the request that enqueued it**, with a link to it, named `job <kind>`. A job enqueued outside a request, such as a periodic one, begins a trace. In the handler, `observe.TraceFrom(ctx)` names the job's span.
- **No argument and no error's text reach a span.** A failed statement carries its SQLSTATE as `error.type`, a failed job its SQLSTATE or `_OTHER`, a panic `panic`. The text of a job's error is its `LastError`, read with `Queue.Get`. The server span keeps a database error's text off too, since Postgres's message can quote the value it refused.

A statement span costs **5 allocations** with a no-op provider and **10** when sampled. A job attempt costs **11** and **26**.
