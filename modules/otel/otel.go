// Package otelbites records a server span of OpenTelemetry for each request of a bites app, as an
// Observer (ADR 0051) in a module apart from the core (ADR 0063, ADR 0070), which keeps the
// OpenTelemetry API out of every application that does not import it.
//
//	app := bites.New(bites.Options{Observers: []bites.Observer{otelbites.Tracing(otelbites.Config{TracerProvider: tp}), observe.AccessLog()}})
//
// Start reads the caller's W3C trace context (ADR 0059): the trace the core read when the app has
// Options.TraceContext, or else the request's traceparent and tracestate headers. It starts a server
// span whose remote parent is the caller's span, or a new trace, and returns a context holding
// it, so a span the handler starts (a database query's) is its child. It then gives the request
// the span's ids with Request.SetTrace, so observe.TraceFrom, an outgoing call's traceparent and
// the access log name the span this module records. End names the span "METHOD /route", sets the
// HTTP attributes of the OpenTelemetry semantic conventions (method, route, status, sizes),
// records a 5xx and a panic as an error and an abandoned request as an event, and ends the span.
//
// HTTPClient is the other half: the function to give httpclient.Options.Observe, which records a
// client span for each attempt of an outgoing call and sends its ids as the traceparent.
//
// The package is named otelbites and lives in modules/otel, so an application that sets up the SDK
// imports go.opentelemetry.io/otel under its own name and this one under its own, with no alias
// (ADR 0063).
//
// It depends on go.opentelemetry.io/otel and go.opentelemetry.io/otel/trace, v1.47.0. The SDK
// that exports spans is the application's choice, given as Config.TracerProvider.
package otelbites

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/observe"
	gotel "go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// ScopeName is the instrumentation scope of the tracer: the module's import path.
const ScopeName = "github.com/nevindra/bites/modules/otel"

// Config configures Tracing.
type Config struct {
	// TracerProvider makes the tracer; the global one, otel.GetTracerProvider(), when nil. With
	// the global provider left as OpenTelemetry's no-op, no span is recorded and the request's
	// trace is left as the core read it.
	TracerProvider trace.TracerProvider
	// Skip, when not nil, is asked at the start of every request and a request it returns true
	// for gets no span: no work is done for it and its trace is left as the core read it. It sees
	// what is known before the router has run, the method, the path and the headers, not the
	// route, so match a probe or a metrics scrape by path:
	//
	//	Skip: func(r bites.Request) bool { return r.Path() == "/metrics" || r.Path() == "/healthz" }
	//
	// Nil records a span for every request the app observes. The health and readiness answers
	// of Options.Health are never observed, so they need no Skip. It runs on every request: keep it a
	// comparison, not a lookup.
	Skip func(bites.Request) bool
	// Path replaces the span's url.path with what it returns, for a route whose path holds a
	// secret, such as a capability URL (a calendar feed, a download link, a password-reset link):
	// it is given the raw path, without the query, and returns what is exported in its place,
	// usually that path with the secret segment swapped for a placeholder. Give it the function
	// observe.AccessLogOptions.Path has, which changes the log alone. Nil exports the raw path.
	// It is called once for each request whose span records, at Start, so it must be quick and
	// must not block. A panic in it is recovered and logged, and the span carries the path
	// "[path function panicked]", never the raw one.
	Path func(path string) string
}

// Tracing returns the Observer that records a server span for each request. Give it to
// bites.Options.Observers before AccessLog, so it wraps the access log: the record AccessLog writes
// at End then names the span this Observer recorded (it does in either order, since the span is
// set at Start, but the first Observer given is the outermost).
func Tracing(cfg Config) bites.Observer {
	tp := cfg.TracerProvider
	if tp == nil {
		tp = gotel.GetTracerProvider()
	}
	return &tracing{tracer: tp.Tracer(ScopeName), skip: cfg.Skip, path: cfg.Path}
}

type spanNameKey struct {
	method string
	route  string
}

type tracing struct {
	tracer trace.Tracer
	skip   func(bites.Request) bool
	path   func(string) string
	mu     sync.Mutex
	names  atomic.Pointer[map[spanNameKey]string] // copy-on-write cache of "METHOD /route"
}

func (o *tracing) routeSpanName(method, route string) string {
	k := spanNameKey{method: method, route: route}
	if m := o.names.Load(); m != nil {
		if s, ok := (*m)[k]; ok {
			return s
		}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	old := o.names.Load()
	if old != nil {
		if s, ok := (*old)[k]; ok {
			return s
		}
	}
	next := make(map[spanNameKey]string, 16)
	if old != nil {
		for ek, ev := range *old {
			next[ek] = ev
		}
	}
	s := method + " " + route
	next[k] = s
	o.names.Store(&next)
	return s
}

// skipped marks the context of a request Config.Skip passed over, so End leaves alone any span the
// context may carry from elsewhere.
type skipped struct{}

// The attribute keys of the OpenTelemetry semantic conventions for HTTP servers (stable since
// v1.23.0), written out so the module does not follow the semconv package's renames.
const (
	keyMethod         = "http.request.method"
	keyMethodOriginal = "http.request.method_original"
	keyRoute          = "http.route"
	keyStatus         = "http.response.status_code"
	keyRequestSize    = "http.request.body.size"
	keyResponseSize   = "http.response.body.size"
	keyPath           = "url.path"
	keyScheme         = "url.scheme"
	keyClient         = "client.address"
	keyServer         = "server.address"
	keyServerPort     = "server.port"
	keyResend         = "http.request.resend_count"
	keyUserAgent      = "user_agent.original"
	keyErrorType      = "error.type"
	keyDBStatus       = "db.response.status_code"
)

// knownMethod reports whether m is one of the methods the conventions name; any other is
// recorded as "_OTHER", with the method itself as http.request.method_original, so a client
// cannot grow the set of values.
func knownMethod(m string) bool {
	switch m {
	case "GET", "HEAD", "POST", "PUT", "DELETE", "CONNECT", "OPTIONS", "TRACE", "PATCH":
		return true
	}
	return false
}

func (o *tracing) Start(ctx context.Context, req bites.Request) context.Context {
	if o.skip != nil && o.skip(req) {
		return context.WithValue(ctx, skipped{}, true)
	}
	parent, ok := observe.TraceFrom(ctx)
	if tp, one := oneTraceparent(req); !ok && one {
		// Two traceparent headers are no trace, to the core and so here.
		parent, ok = observe.ParseTraceparent(tp)
		if ok {
			parent.State = req.Header("tracestate")
		}
	}
	// A trace the core began with TraceContext.Begin has no parent: the span is a root.
	remote := ok && parent.Parent != (observe.SpanID{})
	if remote {
		ts, _ := trace.ParseTraceState(parent.State)
		ctx = trace.ContextWithRemoteSpanContext(ctx, trace.NewSpanContext(trace.SpanContextConfig{
			TraceID:    trace.TraceID(parent.ID),
			SpanID:     trace.SpanID(parent.Parent),
			TraceFlags: trace.TraceFlags(parent.Flags),
			TraceState: ts,
			Remote:     true,
		}))
	}
	method := req.Method()
	spanMethod := method
	known := knownMethod(method)
	if !known {
		spanMethod = "HTTP"
	}
	ctx, span := o.tracer.Start(ctx, spanMethod, trace.WithSpanKind(trace.SpanKindServer))
	if span.IsRecording() {
		var attrBuf [8]attribute.KeyValue
		attrs := attrBuf[:0]
		if known {
			attrs = append(attrs, attribute.String(keyMethod, method))
		} else {
			attrs = append(attrs, attribute.String(keyMethod, "_OTHER"), attribute.String(keyMethodOriginal, method))
		}
		attrs = append(attrs, attribute.String(keyPath, o.spanPath(ctx, req.Path())), attribute.String(keyScheme, req.Scheme()))
		if a := req.ClientAddr(); a.IsValid() {
			attrs = append(attrs, attribute.String(keyClient, a.String()))
		}
		attrs = serverAddress(attrs, req.Host())
		if ua := req.Header("user-agent"); ua != "" {
			attrs = append(attrs, attribute.String(keyUserAgent, ua))
		}
		span.SetAttributes(attrs...)
	}
	sc := span.SpanContext()
	// A no-op tracer hands back the parent's context as its span's: there is no span of its own
	// to name, so the request keeps the trace the core read.
	if !sc.IsValid() || (remote && sc.SpanID() == trace.SpanID(parent.Parent)) {
		return ctx
	}
	t := observe.Trace{ID: observe.TraceID(sc.TraceID()), Span: observe.SpanID(sc.SpanID()), Flags: byte(sc.TraceFlags())}
	if remote {
		t.Parent = parent.Parent
		t.State = parent.State
		if ts := sc.TraceState(); ts.Len() > 0 && ts.String() != parent.State {
			t.State = ts.String() // the sampler changed it
		}
	}
	observe.SetTrace(req, t)
	return ctx
}

// spanPath is the path to export: the raw one, or what Config.Path makes of it.
func (o *tracing) spanPath(ctx context.Context, raw string) (out string) {
	if o.path == nil {
		return raw
	}
	defer func() {
		if r := recover(); r != nil {
			out = "[path function panicked]"
			bites.Logger(ctx).ErrorContext(ctx, "bites: otelbites.Config.Path panicked, so the span carries no path", "panic", r)
		}
	}()
	return o.path(raw)
}

// oneTraceparent is the request's traceparent header, and false unless it has exactly one.
func oneTraceparent(req bites.Request) (value string, ok bool) {
	n := 0
	for k, v := range req.Headers() {
		if strings.EqualFold(k, "traceparent") {
			value = v
			n++
		}
	}
	return value, n == 1
}

// serverAddress appends server.address and server.port of the request's Host, which may hold both.
// An IPv6 host is written without its brackets.
func serverAddress(attrs []attribute.KeyValue, hostport string) []attribute.KeyValue {
	host, port := hostport, ""
	// Split only where there is a port, since SplitHostPort allocates the error of one without.
	if strings.LastIndexByte(hostport, ':') > strings.LastIndexByte(hostport, ']') {
		if h, p, err := net.SplitHostPort(hostport); err == nil {
			host, port = h, p
		}
	}
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if host == "" {
		return attrs
	}
	attrs = append(attrs, attribute.String(keyServer, host))
	if port == "" {
		return attrs // Atoi allocates the error of an empty one
	}
	if n, err := strconv.Atoi(port); err == nil {
		attrs = append(attrs, attribute.Int(keyServerPort, n))
	}
	return attrs
}

func (o *tracing) End(ctx context.Context, req bites.Request, out bites.Outcome) {
	if ctx.Value(skipped{}) != nil {
		return
	}
	span := trace.SpanFromContext(ctx)
	if !span.IsRecording() {
		span.End()
		return
	}
	method := req.Method()
	if !knownMethod(method) {
		method = "HTTP"
	}
	var attrBuf [8]attribute.KeyValue
	attrs := attrBuf[:0]
	if out.Route != "" {
		span.SetName(o.routeSpanName(method, out.Route))
		attrs = append(attrs, attribute.String(keyRoute, out.Route))
	}
	if out.Status != 0 {
		attrs = append(attrs, attribute.Int(keyStatus, out.Status))
	}
	if out.Read > 0 {
		attrs = append(attrs, attribute.Int64(keyRequestSize, out.Read))
	}
	if out.Written > 0 {
		attrs = append(attrs, attribute.Int64(keyResponseSize, out.Written))
	}
	switch {
	case out.Panicked:
		attrs = append(attrs, attribute.String(keyErrorType, "panic"))
		span.SetStatus(codes.Error, "panic")
		// The exception event of the semantic conventions, with the stack of the goroutine that
		// panicked, which RecordError cannot give: it would take the stack of this End.
		var message string
		if code, ok := panicSQLState(out.Panic); ok {
			message = databaseText(code)
			attrs = append(attrs, attribute.String(keyDBStatus, code))
		} else {
			message = fmt.Sprint(out.Panic)
		}
		span.AddEvent("exception", trace.WithAttributes(
			attribute.String("exception.type", fmt.Sprintf("%T", out.Panic)),
			attribute.String("exception.message", message),
			attribute.String("exception.stacktrace", string(out.Stack)),
		))
	case out.Status >= 500:
		attrs = append(attrs, attribute.String(keyErrorType, strconv.Itoa(out.Status)))
		if out.Err != nil {
			attrs = recordError(span, out.Err, attrs)
		} else {
			span.SetStatus(codes.Error, "")
		}
	case out.Err != nil && out.Streamed:
		// A stream cut by its function's error after a 2xx head: the status says nothing of it.
		attrs = append(attrs, attribute.String(keyErrorType, "stream"))
		attrs = recordError(span, out.Err, attrs)
	}
	if out.Upgraded {
		attrs = append(attrs, attribute.Bool("bites.upgraded", true))
	}
	if out.Streamed {
		attrs = append(attrs, attribute.Bool("bites.streamed", true))
	}
	if out.Abandoned {
		// The client left, or stopped reading, before the answer reached it (ADR 0049). It is not
		// the server's error, so the status is left to the answer the chain chose.
		attrs = append(attrs, attribute.Bool("bites.abandoned", true))
		span.AddEvent("abandoned")
	}
	span.SetAttributes(attrs...)
	span.End()
}

// sqlStater is a database's error, found by the SQLSTATE it answers with: *pgconn.PgError of pgx
// has the method, and so does any error that wraps one with %w, as modules/pg's errors of a
// statement Postgres refused do. An error pgx makes before sending (an argument it cannot encode,
// whose text quotes the argument) has no SQLSTATE and is not found: its text reaches the span. The
// module names no driver, so it imports none.
type sqlStater interface{ SQLState() string }

// sqlState is the SQLSTATE of the database's error in err's chain, and whether there is one.
func sqlState(err error) (code string, ok bool) {
	defer func() {
		if recover() != nil { // a nil pointer of a database's error type
			code, ok = "", false
		}
	}()
	var db sqlStater
	if errors.As(err, &db) {
		return db.SQLState(), true
	}
	return "", false
}

// panicSQLState is sqlState of a panic's value that is an error.
func panicSQLState(v any) (string, bool) {
	err, ok := v.(error)
	if !ok {
		return "", false
	}
	return sqlState(err)
}

// databaseText is what the span says instead of a database error's text.
func databaseText(code string) string {
	return "the database answered SQLSTATE " + code + "; the error's text is in the log and not on the span, since it can quote a value"
}

// recordError puts the application's error on the span: its text as the status and the exception
// event, unless a database's error is in its chain, whose text can quote a value of the row or an
// argument ("invalid input syntax for type integer: \"...\""): then only its SQLSTATE is on the
// span, as db.response.status_code, and the text stays in the log of the 500.
func recordError(span trace.Span, err error, attrs []attribute.KeyValue) []attribute.KeyValue {
	text, ok := errorText(err)
	if !ok {
		// RecordError calls Error too, so the event is written here.
		span.AddEvent("exception", trace.WithAttributes(
			attribute.String("exception.type", fmt.Sprintf("%T", err)),
			attribute.String("exception.message", text),
		))
		span.SetStatus(codes.Error, text)
		return attrs
	}
	if code, ok := sqlState(err); ok {
		span.SetStatus(codes.Error, databaseText(code))
		return append(attrs, attribute.String(keyDBStatus, code))
	}
	span.RecordError(err)
	span.SetStatus(codes.Error, text)
	return attrs
}

// errorText is err.Error(), or, when that panics, a text naming the type and false: a nil pointer
// returned as an error is not a nil error, and its Error may need the receiver.
func errorText(err error) (text string, ok bool) {
	defer func() {
		if recover() != nil {
			text, ok = fmt.Sprintf("error text unavailable: %T panicked in Error", err), false
		}
	}()
	return err.Error(), true
}

// HTTPClient returns the function to give httpclient.Options.Observe: it records a client span for
// each attempt of an outgoing call, a child of the span in the context of the call (the request's
// server span inside a handler, a new trace outside one), and puts that span in the context it
// returns, so the httpclient sends it as the traceparent and the service called takes it as its
// parent. A call that is retried is one span for each attempt, each with its number.
//
//	client := httpclient.New(httpclient.Options{Observe: otelbites.HTTPClient(otelbites.Config{TracerProvider: tp})})
//
// The span is named after the method ("GET"), since the client knows no route template, and its
// kind is client. It has http.request.method (an unknown method as "_OTHER" with
// http.request.method_original), server.address, server.port, url.scheme, and
// http.request.resend_count (the attempt's number less one) from the second attempt. It never
// records the path, the query or a credential of the URL, which may hold an identifier or a
// secret. Once the response headers arrive it records http.response.status_code and sets the span's
// status to an error for a 4xx or 5xx; an attempt that failed records the error's type
// (error.type) and the status "the attempt failed", never the error's text or the URL. The span
// ends at that point, not when the body has been read. Config.Skip is not used here; Config.TracerProvider is, and with the no-op provider
// no span is recorded and the trace of the call is left as it was.
func HTTPClient(cfg Config) func(ctx context.Context, req *http.Request, attempt int) (context.Context, func(resp *http.Response, err error)) {
	tp := cfg.TracerProvider
	if tp == nil {
		tp = gotel.GetTracerProvider()
	}
	tracer := tp.Tracer(ScopeName)
	return func(ctx context.Context, req *http.Request, attempt int) (context.Context, func(*http.Response, error)) {
		method := req.Method
		if method == "" {
			method = "GET"
		}
		spanMethod := method
		known := knownMethod(method)
		if !known {
			spanMethod = "HTTP"
		}
		parent := trace.SpanContextFromContext(ctx)
		ctx, span := tracer.Start(ctx, spanMethod, trace.WithSpanKind(trace.SpanKindClient))
		if span.IsRecording() {
			var attrBuf [7]attribute.KeyValue
			attrs := attrBuf[:0]
			if known {
				attrs = append(attrs, attribute.String(keyMethod, method))
			} else {
				attrs = append(attrs, attribute.String(keyMethod, "_OTHER"), attribute.String(keyMethodOriginal, method))
			}
			if u := req.URL; u != nil {
				attrs = append(attrs, attribute.String(keyScheme, u.Scheme), attribute.String(keyServer, u.Hostname()))
				if p := u.Port(); p != "" {
					if n, err := strconv.Atoi(p); err == nil {
						attrs = append(attrs, attribute.Int(keyServerPort, n))
					}
				}
			}
			if attempt > 1 {
				attrs = append(attrs, attribute.Int(keyResend, attempt-1))
			}
			span.SetAttributes(attrs...)
		}
		sc := span.SpanContext()
		if !sc.IsValid() || sc.SpanID() == parent.SpanID() {
			// A no-op provider gives back the parent's context as the span's: there is no span of
			// its own to name, so the call keeps the trace it had.
			span.End()
			return ctx, func(*http.Response, error) {}
		}
		// A span a sampler dropped has ids and no recording: the trace goes on, unsampled.
		var state string
		if ts := sc.TraceState(); ts.Len() > 0 {
			state = ts.String()
		}
		ctx = observe.ContextWithTrace(ctx, observe.Trace{ID: observe.TraceID(sc.TraceID()), Span: observe.SpanID(sc.SpanID()), Flags: byte(sc.TraceFlags()), State: state})
		return ctx, func(resp *http.Response, err error) {
			if !span.IsRecording() {
				span.End()
				return
			}
			switch {
			case err != nil:
				span.SetAttributes(attribute.String(keyErrorType, fmt.Sprintf("%T", err)))
				span.SetStatus(codes.Error, "the attempt failed")
			case resp != nil:
				span.SetAttributes(attribute.Int(keyStatus, resp.StatusCode))
				if resp.StatusCode >= 400 {
					span.SetAttributes(attribute.String(keyErrorType, strconv.Itoa(resp.StatusCode)))
					span.SetStatus(codes.Error, "")
				}
			}
			span.End()
		}
	}
}
