# otel

**The module whose Observer records an OpenTelemetry server span for each request, child of the caller's span, and names it to the core so `TraceFrom` and the access log see the same ids.**

**Guide:** [observability](../guide/observability.md#opentelemetry) · **Design:** [observability](../design/observability.md)

`github.com/nevindra/bites/modules/otel` is a module of its own, and its package is named `otelbites`, so an application that sets up the SDK imports `go.opentelemetry.io/otel` as `otel` and this one as `otelbites`, with no alias; it is a module of its own ([ADR 0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md)), so the core carries none of OpenTelemetry. It depends on `go.opentelemetry.io/otel` and `go.opentelemetry.io/otel/trace` at v1.47.0; the SDK that samples and exports is the application's. Its names are not checked by the documentation tests, which read the root, `bitetest`, `stdhttp` and `migrate`; its own tests are run with `cd modules/otel && go test ./...`. The decision is [ADR 0063](../adr/0063-opentelemetry-is-a-module-whose-observer-records-the-server-span-and-names-it-to-the-core.md).

```go
app := bites.New(bites.Options{Observers: []bites.Observer{otelbites.Tracing(otelbites.Config{TracerProvider: tp}), observe.AccessLog()}})
```

### `otelbites.Tracing`

```go
func Tracing(cfg Config) bites.Observer
```

Tracing returns the [Observer](./observability.md#observer) that records one server span a request. Start takes the caller's trace from [`observe.TraceFrom`](./observability.md#observetracefrom) when the app has `Options.TraceContext`, and from the `traceparent` and `tracestate` headers otherwise (a request with two `traceparent` headers has no parent, as for the core); it starts a span of kind server whose remote parent is the caller's span, or the root of a new trace, with `http.request.method` (`_OTHER` and `http.request.method_original` for a method outside the nine the conventions name), `url.path`, `url.scheme`, `client.address`, `server.address` with `server.port` (the host and the port of the request's Host, an IPv6 host without brackets) and `user_agent.original`; those attributes are set once the span is started and recording, so a head sampler sees the span's name (the method) and kind and none of them, and `Config.Skip` is the way to leave a route out before a span starts; it returns the context holding the span, so the handler's spans are its children; and it calls [`observe.SetTrace`](./observability.md#observesettrace) with the span's ids, so `TraceFrom`, an outgoing call's `traceparent` and `AccessLog`'s `trace_id` and `span_id` name it. With a no-op provider no span is recorded and the request keeps the trace the core read. End names the span `METHOD /route` (the bare method for a 404 or 405), sets `http.route`, `http.response.status_code`, `http.request.body.size` and `http.response.body.size`, sets the status to Error with `error.type` for a 5xx (the code) and a panic (`panic`), records the application's error of a 5xx with `RecordError` (its text as the status description; `error text unavailable: *T panicked in Error` when its `Error` panics), except a database's error (one with a `SQLState() string` method in its chain, as the error of a statement Postgres refused has through `modules/pg`; an argument pgx cannot encode has none, and its text, which quotes the argument, is still recorded), whose text can quote a value: that one puts `db.response.status_code` and a description with the SQLSTATE on the span and no text, adds an `exception` event with the panic's value (the SQLSTATE and no text for a value that is a database's error, as above) and the stack of the goroutine that panicked, records a stream cut by its function's error with `error.type` `stream`, adds `bites.abandoned` and an event `abandoned` for a client that left, without an error status, and `bites.streamed` or `bites.upgraded`, then ends the span. Give it before `AccessLog`. It refuses nothing.

Allocations, the module's and not the core's: 7 a request more than without it with the no-op provider, 11 with the SDK sampling nothing, 16 with the SDK sampling and recording ([ADR 0063](../adr/0063-opentelemetry-is-a-module-whose-observer-records-the-server-span-and-names-it-to-the-core.md) has the run).

### `otelbites.Config`

```go
type Config struct {
	TracerProvider trace.TracerProvider
	Skip           func(bites.Request) bool
	Path           func(path string) string
}
```

`TracerProvider` makes the tracer; `otel.GetTracerProvider()` of OpenTelemetry, the global one, when nil. `Skip`, when not nil, is asked at the start of every request, and a request it returns true for gets no span: no work is done for it and its trace is left as the core read it. It sees what is known before the router has run, the method, the path and the headers, not the route, so match a probe or a scrape by path (`func(r bites.Request) bool { return r.Path() == "/metrics" }`); keep it a comparison, since it runs on every request. Nil records a span for every request the app observes. The answers of `Options.Health` are never observed, so they need no `Skip`.

`Path` is for a route whose path holds a secret, such as a capability URL (a calendar feed, a download link, a password-reset link): it is given the raw path, without the query, and what it returns is the span's `url.path`. Give it the function [`AccessLogOptions.Path`](./observability.md#observeaccesslogoptions) has, which changes the log alone. Nil exports the raw path. It is called once for each request whose span records, at Start, so it must be quick and must not block. A panic in it is recovered and logged at Error, and the span carries `[path function panicked]`, never the raw path.

### `otelbites.HTTPClient`

```go
func HTTPClient(cfg Config) func(ctx context.Context, req *http.Request, attempt int) (context.Context, func(resp *http.Response, err error))
```

HTTPClient returns the function to give `httpclient.Options.Observe`: it records a client span for each attempt of an outgoing call, a child of the span in the call's context (the request's server span inside a handler, a new trace outside one), and puts that span in the context it returns, so `httpclient` sends it as the `traceparent` and the service called takes it as its parent.

```go
client := httpclient.New(httpclient.Options{Observe: otelbites.HTTPClient(otelbites.Config{TracerProvider: tp})})
```

- **Name and kind:** the method (`GET`), kind client. The client knows no route template.
- **Attributes:** `http.request.method` (an unknown method is `_OTHER` with `http.request.method_original`), `server.address`, `server.port`, `url.scheme`, `http.request.resend_count` from the second attempt, `http.response.status_code` and, for a 4xx or 5xx or a failed attempt, `error.type`.
- **Never recorded:** the path, the query and the credentials of the URL, and the text of an error.
- **Status:** error for a 4xx, a 5xx and a failed attempt.
- **End:** when the response headers arrive, not when the body is read.
- **No-op provider:** no span is recorded and the call keeps the trace it had. A sampler that drops the span still sends its ids, not sampled.

`TracerProvider` of `Config` is used; `Skip` is not. The function takes only standard-library and core types, so this module does not import `httpclient`.

### `otelbites.ScopeName`

```go
const ScopeName = "github.com/nevindra/bites/modules/otel"
```

ScopeName is the instrumentation scope of the tracer the module asks the provider for.
