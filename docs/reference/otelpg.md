# otelpg

**The module whose Observers record an OpenTelemetry span for each statement of `modules/pg` run inside a span and for each attempt of a job of `modules/pg/jobs`, the child of the span that enqueued it, with no argument and no error's text on either.**

**Guide:** [observability](../guide/observability.md#opentelemetry) · **Design:** [observability](../design/observability.md)

`github.com/nevindra/bites/modules/otelpg` is a module of its own ([ADR 0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md)), so `modules/otel` carries no pgx and `modules/pg` carries no OpenTelemetry. It depends on the core, `modules/pg`, `modules/pg/jobs`, pgx and `go.opentelemetry.io/otel` and `go.opentelemetry.io/otel/trace` at v1.47.0, the version `modules/otel` pins; the SDK that samples and exports is the application's. Its names are not checked by the documentation tests, which read the root, `bitetest`, `stdhttp` and `migrate`; its own tests are run with `cd modules/otelpg && go test ./...`, with `BITES_PG_URL` set. The decision is [ADR 0116](../adr/0116-statements-and-job-attempts-are-spans-of-a-module-of-their-own-and-the-pools-log-stays.md).

```go
cfg := otelpg.Config{TracerProvider: tp}
app := bites.New(bites.Options{Observers: []bites.Observer{otelbites.Tracing(otelbites.Config{TracerProvider: tp}), observe.AccessLog()}})
pool := pg.Open(url, pg.Options{Observers: []pg.Observer{otelpg.Statements(cfg)}})
queue := jobs.NewWith(pool, jobs.Options{Observers: []jobs.Observer{otelpg.Jobs(cfg)}})
```

### `otelpg.Statements`

```go
func Statements(cfg Config) pg.Observer
```

Statements returns the [`pg.Observer`](./pg.md#pgobserver) that records a span of kind client for each statement whose context holds a span: a request's server span ([`otelbites.Tracing`](./otel.md#otelbitestracing)) or a job's span ([`Jobs`](#otelpgjobs)), which is its parent. Give it to [`pg.Options.Observers`](./pg.md#pgoptions), where it is told beside the pool's slow-statement log, which it does not replace, or to [`pg.Observe`](./pg.md#pgobserve). A statement whose context holds no span records nothing, so the worker's poll, `Check` and the migrations make no trace.

The span is named `<Verb> <Where>` (`SELECT users.go:12 pg.NewQuery[app.User]`), the verb alone for a statement not declared with `pg`. It starts at the end minus the statement's `Duration` and ends at the end, so it covers the statement. Its attributes: `db.system.name` `postgresql`, `db.operation.name` the verb, `bites.pg.where` the declaration, and `db.response.returned_rows` for a `SELECT` or `WITH`, `bites.pg.rows` (changed, or returned by `RETURNING`) for any other verb. A failure is status Error with `error.type` and `db.response.status_code` the SQLSTATE and the description `SQLSTATE 22P02`; a deadline is `error.type` `timeout`, another failure `_OTHER`, both status Error; a statement cancelled because its caller left is `error.type` `canceled` without an Error status; no row found is not a failure. **No argument and no error's text** is on the span, since Postgres's message can quote a value. A sampler deciding at the start sees the name, and not the attributes, which are set only on a span that records.

Allocations a statement inside a span: 5 with the no-op provider, 5 with the SDK sampling nothing, 10 with the SDK sampling and recording; 0 outside any span ([ADR 0116](../adr/0116-statements-and-job-attempts-are-spans-of-a-module-of-their-own-and-the-pools-log-stays.md) has the run). It refuses nothing.

### `otelpg.Jobs`

```go
func Jobs(cfg Config) jobs.Observer
```

Jobs returns the [`pg/jobs.Observer`](./pgjobs.md#pgjobsobserver) that records a span of kind consumer for each attempt of a job. Give it to `pg/jobs.Options.Observers`. A job enqueued inside a span (`Record.Trace`, read from `observe.TraceFrom` at `Enqueue`) has its attempts' spans as children of that span, each with a link to it, the creation context of the OpenTelemetry messaging conventions; a job enqueued outside any span is the root of a trace of its own. The context `Start` returns holds the span, so the handler's statements are its children, and [`observe.TraceFrom`](./observability.md#observetracefrom) in the handler names it. With a no-op provider no span is made and the attempt keeps the trace `pg/jobs` gave it.

The span is named `job <kind>`, with `messaging.system` `pg/jobs`, `messaging.operation.type` and `messaging.operation.name` `process`, `messaging.destination.name` the queue, `messaging.message.id` the job's id, `bites.job.kind`, `bites.job.attempt`, `bites.job.max_attempts`, and at the end `bites.job.state` and, for an attempt that left the job available, `bites.job.next`. A panic is status Error with `error.type` `panic`; a returned error is status Error with `error.type` the SQLSTATE of a Postgres error in its chain, `timeout`, `canceled` or `_OTHER`, and a description that names `Queue.Get` and the job's id, where its text is kept: the text is not on the span. When the row does not hold the error (the handler completed the job with `Job.Complete`, or the attempt's write failed), the description names `pg/jobs`'s log line for the job instead. A snooze (`bites.job.snoozed`), a release at shutdown (`bites.job.released`) and a job no longer this worker's when the attempt ended (`bites.job.lost` and an event `lost`) are not errors.

Allocations an attempt, Start and End: 11 with the no-op provider, 17 with the SDK sampling nothing, 26 with the SDK sampling and recording. It refuses nothing.

### `otelpg.Config`

```go
type Config struct {
	TracerProvider trace.TracerProvider
}
```

`TracerProvider` makes the tracer; `otel.GetTracerProvider()`, the global one, when nil. Give the provider `otelbites.Tracing` is given, so the statements and the jobs join the requests' traces.

### `otelpg.ScopeName`

```go
const ScopeName = "github.com/nevindra/bites/modules/otelpg"
```

ScopeName is the instrumentation scope of the tracer the module asks the provider for.
