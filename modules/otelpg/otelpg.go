// Package otelpg records OpenTelemetry spans for the statements of modules/pg and the job attempts
// of modules/pg/jobs, so a trace shows a request, the SQL it ran, the jobs it enqueued and the SQL
// each attempt ran (ADR 0116). It is a module of its own (ADR 0070), so modules/otel does not bring
// pgx to an application without a database, and pg and pg/jobs do not bring OpenTelemetry.
//
//	tp := sdktrace.NewTracerProvider(...)
//	cfg := otelpg.Config{TracerProvider: tp}
//	app := bites.New(bites.Options{Observers: []bites.Observer{otelbites.Tracing(otelbites.Config{TracerProvider: tp}), observe.AccessLog()}})
//	pool := pg.Open(url, pg.Options{Observers: []pg.Observer{otelpg.Statements(cfg)}})
//	queue := jobs.NewWith(pool, jobs.Options{Observers: []jobs.Observer{otelpg.Jobs(cfg)}})
//
// Statements records a client span for each statement that runs inside a span: a request's server
// span (modules/otel) or a job's span (Jobs). A statement run outside any span, such as the
// worker's poll for due jobs, Check's prepares and the migrations, records none. Jobs records a
// consumer span for each attempt of a job, the child of the span of the request that enqueued it.
// Neither ever puts a statement's arguments or an error's text on a span, since either can hold a
// password or an email: a failure is named by its SQLSTATE or a fixed word as error.type.
//
// It depends on go.opentelemetry.io/otel and go.opentelemetry.io/otel/trace, v1.47.0, as
// modules/otel does. The SDK that samples and exports is the application's, given as
// Config.TracerProvider.
package otelpg

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pg/jobs"
	"github.com/nevindra/bites/observe"
	gotel "go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// ScopeName is the instrumentation scope of the tracer: the module's import path.
const ScopeName = "github.com/nevindra/bites/modules/otelpg"

// Config configures Statements and Jobs.
type Config struct {
	// TracerProvider makes the tracer; the global one, otel.GetTracerProvider(), when nil. Give
	// the provider modules/otel's Tracing is given, so the statements' and jobs' spans join the
	// requests' traces.
	TracerProvider trace.TracerProvider
}

// The attribute keys of the OpenTelemetry semantic conventions for databases (stable since
// v1.33.0), for messaging, and the few of bites, written out as modules/otel does so the module
// does not follow the semconv package's renames.
const (
	keyDBSystem       = "db.system.name"
	keyDBOperation    = "db.operation.name"
	keyDBStatus       = "db.response.status_code"
	keyDBReturnedRows = "db.response.returned_rows"
	keyErrorType      = "error.type"
	keyPGWhere        = "bites.pg.where"
	keyPGRows         = "bites.pg.rows"

	keyMsgSystem      = "messaging.system"
	keyMsgOpType      = "messaging.operation.type"
	keyMsgOpName      = "messaging.operation.name"
	keyMsgDestination = "messaging.destination.name"
	keyMsgID          = "messaging.message.id"
	keyJobKind        = "bites.job.kind"
	keyJobAttempt     = "bites.job.attempt"
	keyJobMax         = "bites.job.max_attempts"
	keyJobState       = "bites.job.state"
	keyJobNext        = "bites.job.next"
	keyJobSnoozed     = "bites.job.snoozed"
	keyJobReleased    = "bites.job.released"
	keyJobLost        = "bites.job.lost"
)

func tracerOf(cfg Config) trace.Tracer {
	tp := cfg.TracerProvider
	if tp == nil {
		tp = gotel.GetTracerProvider()
	}
	return tp.Tracer(ScopeName)
}

// Statements returns the pg.Observer that records a client span for each statement run inside a
// span, the child of that span. Give it to pg.Options.Observers, where it is told beside the
// pool's slow-statement log, which it does not replace, or to pg.Observe for a DB of its own.
//
// The span is named for the statement's verb and declaration, "SELECT users.go:12
// pg.NewQuery[app.User]" (the verb alone for a statement not declared with pg), so the set of
// names is the set of declarations. Since the Observer is told after the statement, the span is
// written then with its start set back by the statement's Duration: it starts and ends when the
// statement did. It has db.system.name "postgresql", db.operation.name (the verb), bites.pg.where
// (the declaration), and the rows: db.response.returned_rows for a SELECT or WITH, bites.pg.rows
// (changed, or returned by RETURNING) for any other verb. A failure is status Error with
// error.type and db.response.status_code the SQLSTATE, "timeout" for a deadline, or "_OTHER" for
// a statement that did not reach an answer; a statement cancelled because its caller left has
// error.type "canceled" and no Error status, as a request abandoned by its client has none in
// modules/otel. No row found (pgx.ErrNoRows) is not a failure. Neither the arguments nor the
// error's text are on the span, since Postgres's message can quote a value ("invalid input syntax
// for type integer: ...").
//
// A statement whose context holds no span records nothing, so the worker's poll, Check and the
// migrations do not make a trace of each statement. A sampler deciding at the start sees the
// name, which holds the verb and the declaration, and not the attributes, which are set only on a
// span that records.
func Statements(cfg Config) pg.Observer {
	s := &statements{tracer: tracerOf(cfg)}
	return s.observe
}

type statements struct {
	tracer trace.Tracer
	mu     sync.Mutex
	names  atomic.Pointer[map[string]map[string]string] // Where, then Verb, to span name; copy-on-write
}

// name is the span's name: the verb and the declaration, kept for each pair so a statement pays no
// concatenation (a Feed or a Page sends more than one text under one declaration, which may begin
// with different verbs); the verb alone for a statement not declared with pg.
func (s *statements) name(e pg.Event) string {
	if e.Where == "" {
		return e.Verb
	}
	if m := s.names.Load(); m != nil {
		if n, ok := (*m)[e.Where][e.Verb]; ok {
			return n
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.names.Load()
	next := map[string]map[string]string{}
	if old != nil {
		for k, v := range *old {
			next[k] = v
		}
	}
	verbs := map[string]string{}
	for k, v := range next[e.Where] {
		verbs[k] = v
	}
	n := e.Verb + " " + e.Where
	verbs[e.Verb] = n
	next[e.Where] = verbs
	s.names.Store(&next)
	return n
}

func (s *statements) observe(ctx context.Context, e pg.Event) {
	if !trace.SpanContextFromContext(ctx).IsValid() {
		return
	}
	end := time.Now()
	_, span := s.tracer.Start(ctx, s.name(e), trace.WithSpanKind(trace.SpanKindClient), trace.WithTimestamp(end.Add(-e.Duration)))
	if !span.IsRecording() {
		span.End()
		return
	}
	var attrBuf [6]attribute.KeyValue
	attrs := attrBuf[:0]
	attrs = append(attrs, attribute.String(keyDBSystem, "postgresql"), attribute.String(keyDBOperation, e.Verb))
	if e.Where != "" {
		attrs = append(attrs, attribute.String(keyPGWhere, e.Where))
	}
	if e.Verb == "SELECT" || e.Verb == "WITH" {
		attrs = append(attrs, attribute.Int64(keyDBReturnedRows, e.Rows))
	} else {
		attrs = append(attrs, attribute.Int64(keyPGRows, e.Rows))
	}
	if e.Err != nil && !errors.Is(e.Err, pgx.ErrNoRows) {
		var pe *pgconn.PgError
		switch {
		case errors.As(e.Err, &pe):
			attrs = append(attrs, attribute.String(keyErrorType, pe.Code), attribute.String(keyDBStatus, pe.Code))
			span.SetStatus(codes.Error, "SQLSTATE "+pe.Code)
		case errors.Is(e.Err, context.Canceled):
			attrs = append(attrs, attribute.String(keyErrorType, "canceled"))
		case errors.Is(e.Err, context.DeadlineExceeded):
			attrs = append(attrs, attribute.String(keyErrorType, "timeout"))
			span.SetStatus(codes.Error, "the statement ran past its context's deadline")
		default:
			attrs = append(attrs, attribute.String(keyErrorType, "_OTHER"))
			span.SetStatus(codes.Error, "the statement did not reach an answer")
		}
	}
	span.SetAttributes(attrs...)
	span.End(trace.WithTimestamp(end))
}

// Jobs returns the pg/jobs.Observer that records a consumer span for each attempt of a job. Give it
// to pg/jobs.Options.Observers.
//
// The span of an attempt of a job enqueued inside a span (a request's, or another job's) is the
// child of that span and carries a link to it, the creation context of the OpenTelemetry messaging
// conventions, so the trace of a request shows the attempts of the jobs it enqueued, a retry
// included; a job enqueued outside any span (a periodic one, one of a main) is the root of a trace
// of its own. The context Start returns holds the span, so the handler's statements (Statements)
// are its children, and observe.TraceFrom in the handler names it, so a log line, a job enqueued by
// the handler and an outgoing call's traceparent point to the span that is recorded.
//
// The span is named "job <kind>", with messaging.system "pgjobs", messaging.operation.type and
// .name "process", messaging.destination.name the queue, messaging.message.id the job's id,
// bites.job.kind, bites.job.attempt and bites.job.max_attempts, and at the end bites.job.state,
// the state the attempt left the job in. An attempt that returned an error or panicked is status
// Error with error.type the SQLSTATE when a Postgres error is in its chain, "timeout" when it ran
// past its deadline, "panic", or "_OTHER"; the error's text is not on the span, since it can quote
// a row's values: it is the job's LastError (Queue.Get), and a panic's value and stack are pg/jobs's
// log line. A snooze (bites.job.snoozed, bites.job.next), a release at shutdown
// (bites.job.released) and a job that was no longer this worker's when the attempt ended
// (bites.job.lost, and the event "lost") are not errors; an attempt left to run again has
// bites.job.next.
func Jobs(cfg Config) jobs.Observer {
	return &jobsObserver{tracer: tracerOf(cfg)}
}

type jobsObserver struct {
	tracer trace.Tracer
	mu     sync.Mutex
	names  atomic.Pointer[map[string]string] // copy-on-write cache of "job " + kind
}

func (j *jobsObserver) spanName(kind string) string {
	if m := j.names.Load(); m != nil {
		if n, ok := (*m)[kind]; ok {
			return n
		}
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	old := j.names.Load()
	if old != nil {
		if n, ok := (*old)[kind]; ok {
			return n
		}
	}
	next := make(map[string]string, 8)
	if old != nil {
		for k, v := range *old {
			next[k] = v
		}
	}
	n := "job " + kind
	next[kind] = n
	j.names.Store(&next)
	return n
}

func (j *jobsObserver) Start(ctx context.Context, rec jobs.Record) context.Context {
	var optBuf [2]trace.SpanStartOption
	opts := append(optBuf[:0], trace.WithSpanKind(trace.SpanKindConsumer))
	parent := rec.Trace.Parent
	if rec.Trace.ID != (observe.TraceID{}) && parent != (observe.SpanID{}) {
		sc := trace.NewSpanContext(trace.SpanContextConfig{
			TraceID:    trace.TraceID(rec.Trace.ID),
			SpanID:     trace.SpanID(parent),
			TraceFlags: trace.TraceFlags(rec.Trace.Flags),
			Remote:     true,
		})
		ctx = trace.ContextWithRemoteSpanContext(ctx, sc)
		opts = append(opts, trace.WithLinks(trace.Link{SpanContext: sc}))
	} else {
		parent = observe.SpanID{}
		opts = append(opts, trace.WithNewRoot())
	}
	ctx, span := j.tracer.Start(ctx, j.spanName(rec.Kind), opts...)
	if span.IsRecording() {
		attrs := [8]attribute.KeyValue{
			attribute.String(keyMsgSystem, "pgjobs"),
			attribute.String(keyMsgOpType, "process"),
			attribute.String(keyMsgOpName, "process"),
			attribute.String(keyMsgDestination, rec.Queue),
			attribute.String(keyMsgID, rec.ID.String()),
			attribute.String(keyJobKind, rec.Kind),
			attribute.Int(keyJobAttempt, rec.Attempt),
			attribute.Int(keyJobMax, rec.MaxAttempts),
		}
		span.SetAttributes(attrs[:]...)
	}
	sc := span.SpanContext()
	// A no-op tracer hands back the parent's context as its span's: there is no span of its own to
	// name, so the attempt keeps the trace pg/jobs gave it.
	if !sc.IsValid() || sc.SpanID() == trace.SpanID(parent) {
		return ctx
	}
	return observe.ContextWithTrace(ctx, observe.Trace{ID: observe.TraceID(sc.TraceID()), Span: observe.SpanID(sc.SpanID()), Parent: parent, Flags: byte(sc.TraceFlags())})
}

func (j *jobsObserver) End(ctx context.Context, rec jobs.Record, out jobs.Outcome) {
	span := trace.SpanFromContext(ctx)
	if !span.IsRecording() {
		span.End()
		return
	}
	var attrBuf [5]attribute.KeyValue
	attrs := attrBuf[:0]
	if out.State != "" {
		attrs = append(attrs, attribute.String(keyJobState, string(out.State)))
	}
	if out.State == jobs.StateAvailable && !out.Next.IsZero() {
		attrs = append(attrs, attribute.String(keyJobNext, out.Next.UTC().Format(time.RFC3339Nano)))
	}
	switch {
	case out.Panicked:
		attrs = append(attrs, attribute.String(keyErrorType, "panic"))
		span.SetStatus(codes.Error, "the handler panicked: its value and stack are pg/jobs's log line \"pg/jobs: panic in a job's handler\"")
	case out.Lost:
		attrs = append(attrs, attribute.Bool(keyJobLost, true))
		span.AddEvent("lost")
	case out.Released:
		attrs = append(attrs, attribute.Bool(keyJobReleased, true))
	case out.Snoozed:
		attrs = append(attrs, attribute.Bool(keyJobSnoozed, true))
	case out.Err != nil:
		attrs = append(attrs, attribute.String(keyErrorType, errorType(out.Err)))
		where := "its error is the job's LastError (pg/jobs Queue.Get " + rec.ID.String() + ")"
		if out.State == jobs.StateCompleted || out.State == jobs.StateRunning {
			// Completed by the handler's own transaction, or the write failed: the row holds no error.
			where = "its error is not on the job's row: see pg/jobs's log line for job " + rec.ID.String()
		}
		span.SetStatus(codes.Error, "the attempt failed: "+where+", kept off the span since it can quote a row's values")
	}
	span.SetAttributes(attrs...)
	span.End()
}

// errorType is the low-cardinality name of a job's error: the SQLSTATE of a Postgres error in its
// chain, "timeout" for a deadline, "canceled" for a cancellation, or "_OTHER".
func errorType(err error) string {
	var pe *pgconn.PgError
	switch {
	case errors.As(err, &pe):
		return pe.Code
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	}
	return "_OTHER"
}
