# Observability

**The Observer and its Outcome, the AccessLog Observer, Metrics in the Prometheus text format, W3C trace context, and the health and readiness answers with the shutdown delay.**

**Guide:** [observability](../guide/observability.md) · **Design:** [observability](../design/observability.md)

An Observer is told when a request starts, before app middleware, and when it has really ended, after the last byte was written or the connection was given up ([ADR 0051](../adr/0051-a-request-is-observed-when-it-starts-and-when-it-has-really-ended.md)). It watches and never answers. `AccessLog` and `Metrics` are Observers; `Options.TraceContext` reads the trace before any Observer runs; `Options.Health` answers its probes before all of it, and they are not observed.

Allocations: an Observer that allocates nothing costs none, so the typed JSON POST stays at 2 with any number of them; `Metrics` costs none once a label set has its series; `Options.TraceContext` costs none; `AccessLog` costs what its slog record costs (2 up to five attributes, 3 beyond); a health probe is 1, the request's context ([ADR 0003](../adr/0003-the-trade-budget.md)).

What Registration refuses: a nil Observer; a health path that does not start with a slash or has a wildcard, query or fragment, the same path twice, or neither; a route at a health path; a negative delay; `NewMetrics` with two options values, empty or unordered or non-positive buckets, or a negative `MaxSeries`; `observe.ServeMetrics` with a nil `Metrics` or a bad path. Each panics with a `RegistrationError` naming where it was given.

<!-- compiles: decls -->

```go
func observedApp(scrape bites.Secret) *bites.App {
	m := observe.NewMetrics()
	app := bites.New(bites.Options{TraceContext: bites.TraceContext{On: true}, Health: bites.Health{Live: "/livez", Ready: "/readyz"}, ShutdownDelay: 5 * time.Second, Observers: []bites.Observer{observe.AccessLog(), m}})
	observe.ServeMetrics(app.Require(bites.BearerToken(scrape)), "/metrics", m)
	return app
}
```

## Observers

### `Observer`

```go
type Observer interface {
	Start(ctx context.Context, req Request) context.Context
	End(ctx context.Context, req Request, out Outcome)
}
```

Observer is told when a request starts and when it has really ended. Start runs once the head is parsed, before app middleware; the context it returns is the one the middleware, the Providers and the handler get, so a tracer puts its span there, and an Observer with nothing to add returns `ctx`. End runs once, after the last byte of the answer was written (a stream's last chunk, the compressed body, the 500 after a panic, the problem+json a middleware returned), at the 101 of a WebSocket upgrade, or once the connection was given up; it gets the context its own Start returned and the same `Request`, whose live methods answer zero values once End has returned.

- Observers run in the order given for Start and in reverse for End.
- A panic in Start is the request's panic: answered 500 and logged, and End still runs for every Observer whose Start had returned. A panic in End is logged, the other Observers' End still run, and the connection is closed.
- End runs on the connection's goroutine after the client has its answer: an End that blocks holds the connection, and a test that reads what an Observer recorded calls [`bitetest.Client.WaitEnded`](./bitetest.md#bitetestclientwaitended) first.
- Not observed: a head the engine refuses before parsing it, an `OPTIONS *`, and the probes of `Options.Health`.

### `SocketObserver`

```go
type SocketObserver interface {
	SocketOpened(route string)
	SocketClosed(route string, info CloseInfo)
	SocketPongMissed(route string)
}
```

SocketObserver is implemented, besides `Observer`, by an Observer that wants to know of the app's WebSockets; `Options.Observers` finds it, so there is nothing more to register ([ADR 0063](../adr/0063-opentelemetry-is-a-module-whose-observer-records-the-server-span-and-names-it-to-the-core.md)). `route` is the pattern of the WebSocket route with its group's prefix, bounded by the app, safe as a metric label.

- `SocketOpened` is called once the 101 is written. A refused handshake never opens a socket and is seen only by `End`.
- `SocketClosed` is called once for every socket `SocketOpened` was called for, after `OnClose` has returned; `info.Cause` says why ([`CloseCause`](./websocket.md#closecause)).
- `SocketPongMissed` is called each time a heartbeat tick finds the last ping unanswered; a socket that misses `Limits.MissedPongs` in a row is then closed with `CausePongTimeout`.
- The callbacks run on the connection's goroutine (opened, closed) or the heartbeat's (pong), so they must not block. A panic in one is recovered and logged and the socket is unaffected. An app with no SocketObserver pays nothing per socket.

### `Outcome`

```go
type Outcome struct {
	Route     string        // the pattern that matched, with its group's prefix; "" for a 404, a 405 and an answer before the match
	Status    int           // what was sent: 500 after a panic, the 503 of Timeout, 101 for an upgrade; for an abandoned request the status the chain left, 0 for none
	Read      int64         // body bytes read from the client
	Written   int64         // body bytes written, after gzip; 0 for a HEAD and when abandoned
	Duration  time.Duration // from Start to End, on the app's clock
	Streamed  bool          // the answer was a Stream or an Events
	Upgraded  bool          // the answer was the 101 of a WebSocket upgrade
	Panicked  bool          // the handler, a middleware, a Provider, a Start or a stream's function panicked
	Abandoned bool          // the client left, or stopped reading, before the answer reached it whole
	Panic     any           // the value recovered when Panicked; nil otherwise
	Stack     []byte        // the stack of the panicking goroutine, naming the panicking function; nil otherwise
	Err       error         // the error the application returned that the framework answered; nil for none
}
```

Outcome is what End is told. It is a value and holds no pointer to pooled memory. It holds a slice, so it cannot be compared with `==`.

`Err` is the error a handler, a middleware, a Provider or a stream's function returned that the framework answered, at any status, and a stream function's error after its first byte. It is the value returned, so `errors.As` finds the application's types in it. The framework's own answers (a 400 for a body that does not decode, a 404, a 405) and a panic are not in it, a client that left is not an error, and an error whose answer a middleware replaced with a status below 400 is not reported. The last error answered stands. Nil when none was returned.

`Panic` is the value `recover` returned, with a `panic(nil)` arriving as a `*runtime.PanicNilError`; `Stack` is `runtime/debug.Stack()` taken in the recovery. Both are nil when `Panicked` is false. `Stack` is a fresh slice shared by the Observers of the request: copy it before changing it. All three are the application's own values and not pooled ([ADR 0008](../adr/0008-no-pooled-object-reaches-the-user.md)).

### `Options.Observers`

```go
Observers []Observer
```

Observers is the field of [`Options`](./app.md#options) that gives the app its Observers, in order. With Observers every request takes the chain's path, as a route with middleware does, which copies the head into the request's slab without an allocation. A nil Observer makes `New` panic (`Options.Observers: Observers[1] is nil`, counted from 0).

### `observe.AccessLog`

```go
func AccessLog(opts ...AccessLogOptions) Observer
```

AccessLog is the access log, an Observer: one `slog` record, `request`, for each observed request, written at End with the attributes `method`, `path` (without the query), `status` (what was sent), `size` (body bytes written, after gzip), `duration` (from the parsed head to the last byte), `request_id` (when a middleware set one), `trace_id` and `span_id` (when the request has a `Trace`), `streaming=true`, `abandoned=true`, `panicked=true`, `error` (the text of `Outcome.Err`, when the application returned an error the framework answered; `error text unavailable: *T panicked in Error` when its `Error` panics, as that of a nil `*T` returned as an error does), `header.<name>` for each of `AccessLogOptions.Headers` the request carries, then every attribute a Provider or middleware added with `Request.AddLogAttrs`.

- A stream's record has its real status, the bytes it sent and its whole life as the duration.
- A panic leaves a record with the 500 and `panicked=true`.
- An answer a middleware made (a 401 it returned as an error, the 503 of `Timeout`) has the size of the body sent.
- When the client left, `size` is 0, `status` is what the chain left, and the record has `abandoned=true`.
- The record's time is End on the app's clock (`Options.Clock`), and it has no source even when the handler has `AddSource`, since the source would be the same line of bites for every request.

- A request that succeeded on a route of `AccessLogOptions.Skip` writes no record.

Allocations: 2 with up to five attributes, 3 with a request id, a trace, a header of `Headers` or any attribute beyond five, because a `slog.Record` holds five inline; a request skipped by `Skip` costs none ([ADR 0032](../adr/0032-four-first-party-middleware.md)). It panics when more than one options value is given (`AccessLog: 2 options values were given; give one AccessLogOptions`) and for a `Skip` or `Headers` entry refused at the call (see `AccessLogOptions`); `App.Check` refuses a `Skip` entry that names no route.

### `observe.AccessLogOptions`

```go
type AccessLogOptions struct {
	// Logger receives the records; the app's own logger (`Options.Logger`) when nil.
	Logger *slog.Logger

	// Level is the level of every record; slog.LevelInfo, the zero value, by default. When the
	// logger is not enabled at this level the Observer does nothing at End, and allocates nothing.
	Level slog.Level

	// Path replaces the path of each record with what it returns.
	Path func(path string) string

	// Skip is the routes whose requests are not logged when they succeed, each a pattern as
	// Outcome.Route has it. Nil logs every request.
	Skip []string

	// Headers is the request headers whose first value is added to each record as
	// "header.<lower-case name>". Nil adds no header.
	Headers []string
}
```

AccessLogOptions configures `AccessLog`. `Path` is for a route whose path holds a secret, such as a capability URL (a calendar feed, a download link, a password-reset link): it is given the raw path, without the query, and returns what is logged in its place, usually that path with the secret segment swapped for a placeholder. Nil logs the raw path. It is called once for each logged request, on the goroutine that ends it, so it must be quick and must not block; it is not called when the logger is not enabled at `Level`. A panic in it is recovered and logged at Error with the app's logger, and the record carries the path `[path function panicked]`, never the raw one, since a function that fails must not let a secret through. It changes only the record: the API document, a Trace's span and the Observer of another module still see the path (a span's is replaced by [`otelbites.Config.Path`](./otel.md#otelbitesconfig)).

`Skip` is for a route whose every success would bury the lines that matter, such as the `/metrics` a scraper reads every 15 seconds. Each entry is the route's pattern as `Outcome.Route` has it: with its Router's prefix and no method, `"/v1/users/{id}"`, `"/metrics"` for `observe.ServeMetrics`, `"/debug/pprof/"` for a subtree mounted with `stdhttp.Handle`, `"/assets/{path...}"` for a `Static` at `/assets`. A request on such a route is still logged when something went wrong: a status of 500 or more, a panic, a `Stream` or `Events` that failed after its status was sent, or a client that left before its answer (`Outcome.Abandoned`); a 4xx, a 404 the handler or `Static` answered included, is the client's mistake and stays skipped. A request no route matched (a 404 or a 405 of the router, a preflight) has no pattern and is never skipped. The lookup is a map built by `AccessLog`, and a skipped request allocates nothing. `AccessLog` panics for an empty entry (`AccessLog: Skip[1] is empty: give the pattern of a route, such as "/metrics"`), an entry without a leading slash and one given twice; `App.Check` refuses an entry that is not the pattern of a registered route, naming the nearest (`AccessLog: Skip "/metric" is not the pattern of any route, so it would skip nothing: did you mean "/metrics"? ...`), and an entry that is a path of `Options.Health`, whose probes are never observed or logged, each with the line of the `AccessLog` call.

`Headers` is for what says how a request came, such as `User-Agent` or a tenant header. The attribute is keyed `header.` and the name in lower case (`header.user-agent`), the key made once by `AccessLog`; a header the request does not carry adds nothing. The value is the first one sent, as sent: its length is bounded by the head limit of `Options.Limits`, so it is not cut. `AccessLog` panics for a name that is not an RFC 9110 token, a name given twice (names are case-insensitive), more than eight names, and a header that carries a credential: `Authorization`, `Proxy-Authorization`, `Cookie`, and any name whose lower-case form holds `token`, `secret`, `password`, `passwd`, `session`, `api-key`, `apikey`, `csrf`, `xsrf`, `signature` or `auth`. Log who is calling with `Request.AddLogAttrs` in the Provider that knows it (a user's or a key's id), never the credential. A header present on the request costs what an attribute past the record's five costs, one allocation for any number of them ([ADR 0003](../adr/0003-the-trade-budget.md)).

## Metrics

### `observe.Metrics`

```go
type Metrics struct{ /* unexported fields */ }
```

Metrics is an Observer that counts requests by method, route pattern and status code and writes them in the Prometheus text exposition format, version 0.0.4 ([ADR 0060](../adr/0060-metrics-are-an-observer-in-the-prometheus-text-format-labelled-by-what-the-app-bounds.md)). Its families:

| family | type | labels |
|---|---|---|
| `http_server_request_duration_seconds` | histogram, from the parsed head to the last byte | method, route, code |
| `http_server_request_body_bytes_total` | counter | method, route, code |
| `http_server_response_body_bytes_total` | counter, after gzip | method, route, code |
| `http_server_abandoned_requests_total` | counter | method, route |
| `bites_requests_shed_total` | counter, the requests a [`limit.Concurrency`](./limit.md#limitconcurrency) refused | method, route |
| `http_server_requests_active` | gauge | none |
| `bites_websocket_connections_open` | gauge, sockets open | route |
| `bites_websocket_connections_opened_total` | counter | route |
| `bites_websocket_connections_closed_total` | counter | route, reason |
| `bites_websocket_pongs_missed_total` | counter | route |
| `bites_metrics_dropped_total` | counter, requests and socket routes past `MaxSeries` | none |

`method` is one of the nine standard methods or `OTHER`; `route` is a registered pattern or `""` (a 404, a 405, an answer before the match); `code` is the status sent. An abandoned request whose answer was not streamed is counted only as abandoned, whatever status the app had chosen. The WebSocket families come from Metrics being a [`SocketObserver`](#socketobserver): `reason` is a [`CloseCause`](./websocket.md#closecause) label, always one of eight, and `route` a registered WebSocket pattern; they cost nothing on the HTTP request path. One Metrics may observe several apps; their counts add up.

### `observe.NewMetrics`

```go
func NewMetrics(opts ...MetricsOptions) *Metrics
```

NewMetrics returns a Metrics with no series. It panics when more than one options value is given (`NewMetrics: 2 options values were given; give one MetricsOptions`), `Buckets` is empty but not nil, a bucket is not positive (`NewMetrics: Buckets[0] is 0s, which is not an upper bound: give positive durations in increasing order`) or not above the one before, or `MaxSeries` is negative.

### `observe.MetricsOptions`

```go
type MetricsOptions struct {
	Buckets   []time.Duration // the histogram's upper bounds, increasing; nil is 5 ms to 10 s
	MaxSeries int             // the most series kept, requests and socket routes together; 0 is 10,000
}
```

MetricsOptions configures `NewMetrics`. A series is a label set (method, route, code) of a request or the route of a WebSocket, and `MaxSeries` counts them together. Past it, a request or a socket's event that would add one is counted in `bites_metrics_dropped_total` instead.

### `observe.MetricsContentType`

```go
const MetricsContentType = "text/plain; version=0.0.4; charset=utf-8"
```

MetricsContentType is the Content-Type `observe.ServeMetrics` answers with.

### `observe.Metrics.Start`

```go
func (m *Metrics) Start(ctx context.Context, _ Request) context.Context
```

Start counts the request as active and returns `ctx`.

### `observe.Metrics.End`

```go
func (m *Metrics) End(_ context.Context, req Request, out Outcome)
```

End counts the request in its series. It allocates nothing once the series exists; the first request of a label set copies the map of series once.

### `observe.Metrics.SocketOpened`

```go
func (m *Metrics) SocketOpened(route string)
```

SocketOpened counts the socket in `bites_websocket_connections_open` and `..._opened_total`. It allocates nothing once the route has its series.

### `observe.Metrics.SocketClosed`

```go
func (m *Metrics) SocketClosed(route string, info CloseInfo)
```

SocketClosed takes the socket out of the open gauge and counts it in `bites_websocket_connections_closed_total` under `info.Cause`.

### `observe.Metrics.SocketPongMissed`

```go
func (m *Metrics) SocketPongMissed(route string)
```

SocketPongMissed counts a ping the client did not answer in `bites_websocket_pongs_missed_total`.

### `observe.Metrics.WriteTo`

```go
func (m *Metrics) WriteTo(w io.Writer) (int64, error)
```

WriteTo writes the text format to `w`, the series sorted by method, route and code.

### `observe.ServeMetrics`

```go
func ServeMetrics(r *bites.Router, path string, m *Metrics, opts ...bites.RouteOption)
```

ServeMetrics answers `GET path`, below the prefix of `r`, with what `m` counted. Like the API document of `OpenAPI` it is a route: app middleware runs before it, it is observed, it is not in the API document, and it runs the policies of its Router, so it is on `app.Public()` or on a Router from `app.Require(...)` ([ADR 0102](../adr/0102-every-route-states-its-policy-or-that-it-is-public-and-a-route-that-states-neither-is-refused.md)); `opts` takes `Use` and `UseEach`; another option given here is refused, and one from [`Router.Defaults`](./app.md#routerdefaults) is skipped. To serve it on an internal listener, give `m` to the public app in `Options.Observers` and call `observe.ServeMetrics` on a second `App`. It is refused when `m` is nil (`ServeMetrics /metrics: the Metrics is nil: make one with NewMetrics and give the same one to Options.Observers`), the path does not start with a slash or has a wildcard, query or fragment, a route is already at the path, or `Options.Health` answers it.

The route is passed to the function of an app-level [`UseEach`](./middleware.md#useeach) with `RouteInfo.Builtin` set to `"metrics"`, so a default-deny guard sees it and must exempt it by that name or guard it. The paths of `Options.Health` are not passed, because they are answered before routing.

## Trace context

### `Options.TraceContext`

```go
TraceContext TraceContext
```

TraceContext is the field of [`Options`](./app.md#options) that makes the app take part in W3C Trace Context ([ADR 0059](../adr/0059-the-core-carries-w3c-trace-context-and-records-no-span.md)). With `On`, each request's `traceparent` and `tracestate` are read before any Observer's Start and any middleware; a request with one valid `traceparent` gets a `Trace` with the caller's trace and a span id of its own. Nothing is added to the answer. It costs no allocation. The zero value reads none.

### `TraceContext`

```go
type TraceContext struct {
	On    bool
	Begin bool
}
```

TraceContext is what `Options.TraceContext` takes. `On` reads the headers as above. With `Begin`, a request with no valid `traceparent` begins a trace here: a new trace id, a span id, no parent and the flags 0 (not sampled); `Begin` implies `On`. Without `Begin` such a request has no `Trace`.

### `observe.Trace`

```go
type Trace struct {
	ID     TraceID // the trace, as the caller sent it, or new when it began here
	Span   SpanID  // this request's span, generated for each request
	Parent SpanID  // the caller's span; zero when the trace began here
	Flags  byte    // trace-flags as received; bit 0 is sampled
	State  string  // tracestate as received, several lines joined with ","
}
```

Trace is a request's W3C trace context.

### `observe.TraceID`

```go
type TraceID [16]byte
```

TraceID is the 16-byte id of a trace. The zero value is not valid.

### `observe.TraceID.String`

```go
func (id TraceID) String() string
```

String is the id as 32 lower-case hex digits. It allocates.

### `observe.SpanID`

```go
type SpanID [8]byte
```

SpanID is the 8-byte id of a span. The zero value is not valid.

### `observe.SpanID.String`

```go
func (id SpanID) String() string
```

String is the id as 16 lower-case hex digits. It allocates.

### `observe.Trace.Sampled`

```go
func (t Trace) Sampled() bool
```

Sampled reports whether the sampled flag (0x01) is set.

### `observe.Trace.Child`

```go
func (t Trace) Child() Trace
```

Child returns the trace context of an outgoing call made from this request: the same trace, flags and state, a new span id, and this request's span as its parent.

### `observe.Trace.Traceparent`

```go
func (t Trace) Traceparent() string
```

Traceparent is the header that names this span as the parent of the next one, `00-<ID>-<Span>-<Flags>`, 55 bytes. Send `t.Child().Traceparent()` with an outgoing call only when the application records the span `Child` names; an outgoing call that records none sends `t.Traceparent()`, the request's own span, as the parent, so the service called has a parent a backend holds. [`httpclient`](./httpclient.md) does this, and records a client span for each attempt with `otelbites.HTTPClient` ([otel](./otel.md#otelbiteshttpclient)). Send `t.State` as its `tracestate`.

### `observe.Trace.AppendTraceparent`

```go
func (t Trace) AppendTraceparent(dst []byte) []byte
```

AppendTraceparent appends what `Traceparent` returns to `dst`, without allocating.

### `observe.ParseTraceparent`

```go
func ParseTraceparent(value string) (Trace, bool)
```

ParseTraceparent reads a `traceparent` value: the trace id, the caller's span as `Parent`, and the flags, with `Span` zero. It reports false for a value W3C Trace Context does not allow: a version of `ff`, upper-case hex, a zero trace or parent id, a version 00 value that is not 55 bytes.

### `observe.TraceFrom`

```go
func TraceFrom(ctx context.Context) (Trace, bool)
```

TraceFrom returns the trace of `ctx`: the one `ContextWithTrace` put there, or that of the request `ctx` belongs to, through any context derived from it and after the request has ended. It reports false when there is none.

### `Logger`

```go
func Logger(ctx context.Context) *slog.Logger
```

Logger returns the app's logger (the one `Options.Logger` gave, else `slog.Default()` as it was when the app was made) with the attributes of the request `ctx` belongs to: `request_id` when a middleware gave the request an id, `method`, and `route`, the pattern that matched, when one did. `request_id` and `method` are the names of the access log, so a line a handler writes and the access line of the same request are joined on `request_id`. On a Service's life (the `ctx` its `Start` receives, and what derives from it) it returns the app's logger without request attributes. On any other context that is not a request's it returns `slog.Default()`. It works on a context the handler derived and on one kept after the request ended, which still names its own request.

Allocations: it allocates when it is called, the `With` of the attributes (12 on a text handler, measured with a request id, a method and a route), and a request that does not call it pays nothing. Call it once in the handler and keep the logger for its lines.

### `AddLogAttrs`

```go
func AddLogAttrs(ctx context.Context, attrs ...slog.Attr)
```

AddLogAttrs adds attributes to the access log line of the request `ctx` belongs to, as [`Request.AddLogAttrs`](./middleware.md#requestaddlogattrs) does for a Provider or a middleware. A handler has only its context, so this is how it says what the line should carry, such as the id of what it changed: `bites.AddLogAttrs(ctx, slog.Int64("order", o.ID))`. The attributes follow the line's own (`method`, `path`, `status`, ...) in the order they were added, after those a Provider or a middleware added. It is safe from any goroutine, but a call after the line was written adds to nothing, as does one on a context that is not a request's and one on an app with no Observer, which has no line to carry them. The attributes are copied.

Allocations: a request that does not call it pays nothing, and the request's context stays 144 bytes; one that does allocates the lazily made part of its context that holds the attributes (a request behind `Timeout` has it already) and the room their slice grows to, and with an access log the record's sixth attribute is one allocation more ([ADR 0032](../adr/0032-four-first-party-middleware.md), [ADR 0003](../adr/0003-the-trade-budget.md)).

<!-- compiles: body -->

```go
app.Public().Post("/orders", func(ctx context.Context, in struct{}) (bites.Text, error) {
	bites.AddLogAttrs(ctx, slog.Int64("order", 42))
	return bites.Text{Body: "created"}, nil
})
```

### `observe.ContextWithTrace`

```go
func ContextWithTrace(ctx context.Context, t Trace) context.Context
```

ContextWithTrace returns a copy of `ctx` that `TraceFrom` answers with `t`, for work that is not a request. It allocates.

### `observe.SetTrace`

```go
func (r Request) SetTrace(t Trace)
```

SetTrace replaces the request's trace, from an Observer's Start or a middleware before it calls `next`: a tracer sets the span it began, so `TraceFrom` and the access log name it. A `Trace` whose `ID` or `Span` is zero removes the request's trace. It allocates the encoding, and does nothing once the handler has returned.

## Health, readiness and the shutdown delay

### `Health`

```go
type Health struct {
	Live  string
	Ready string
	Off   bool
}
```

Health is the liveness and readiness paths of `Options.Health`, answered with no setting: the zero `Health` serves `/livez` and `/readyz`, and `Health{Off: true}` serves neither, for an app whose orchestrator probes something else ([ADR 0052](../adr/0052-health-and-readiness-follow-shutdown.md)). Both are answered before app middleware, so an auth middleware does not refuse a probe and a rate limiter does not count one; they are public, listed in the start-up log, left out of the API document, not observed and not logged. GET and HEAD are answered and another method is a 405.

- `Live` is the liveness path, `/livez` when empty: 200 `ok` as text/plain for as long as the app serves, the drain and the start of the Components included.
- `Ready` is the readiness path, `/readyz` when empty: the same 200 while the app wants traffic, and a 503 problem+json (`the app is shutting down`, `the app is not ready`) from the moment the drain starts while a Component is starting (`the app is starting: migrator is still starting`, with `Retry-After: 1`), or while a Component's `Ready` returns false ([`Readier`](./app.md#readier)). Readiness checks no dependency by itself: a readiness that pings the database takes every replica out of the balancer at once when the database blips. A Component that wants that anyway has a `Ready` method.
- `Off` serves neither path. It is refused beside a path (`Options.Health: Off is true and a path is given: ...`).

`New` panics for a path that does not start with a slash or has a wildcard, query or fragment, and for the same path for both; a route registered at either path is refused by `Check`, naming both (`GET /livez: /livez is the Live path of Options.Health (given at main.go:12), which is answered before any route, so this route would never run: give the route or Health.Live another path`). Guide: [deploying](../guide/deploying.md#health-readiness-and-the-shutdown-delay).

### `Options.ShutdownDelay`

```go
ShutdownDelay time.Duration
```

ShutdownDelay is the field of [`Options`](./app.md#options) that makes the drain fail readiness and keep serving, with the listener open, for the delay before it stops accepting, so a balancer that learns of a deploy late stops sending first, and every answer in that time carries `Connection: close`. The delay is bounded by half of what is left of `Options.ShutdownGrace`, runs on the app's clock, and is not restarted by a second drain. `New` panics for a grace under twice the delay, which would cut it short (`Options.ShutdownGrace: ... is less than twice ShutdownDelay ...`), and for a negative delay (`Options.ShutdownDelay: the delay is -1s, which is not a delay: give zero for none, or a positive duration such as 5*time.Second`). The default is 0.

There is no `SetReady`: readiness that follows something else (a broker that cannot be heard, a cache that is warming) is a Component's `Ready` method, and the app's readiness is the AND of them all.
