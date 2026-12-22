package otelbites_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	otelbites "github.com/nevindra/bites/modules/otel"
	"github.com/nevindra/bites/observe"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

const (
	callerTrace = "4bf92f3577b34da6a3ce929d0e0e4736"
	callerSpan  = "00f067aa0ba902b7"
	traceparent = "00-" + callerTrace + "-" + callerSpan + "-01"
)

type seen struct {
	mu    sync.Mutex
	trace observe.Trace
	ok    bool
	span  trace.SpanContext
}

type userIn struct {
	ID int64 `path:"id"`
}
type user struct{ ID int64 }

// serve starts an app with the Tracing Observer and a recorder, and routes that note what the
// handler sees and start a child span as a database call would.
func serve(t *testing.T, tp trace.TracerProvider, opts ...func(*bites.Options)) (*bitetest.Client, *seen, *bytes.Buffer) {
	t.Helper()
	var log bytes.Buffer
	var mu sync.Mutex
	logger := slog.New(slog.NewJSONHandler(lockedWriter{&mu, &log}, nil))
	all := append([]func(*bites.Options){
		func(o *bites.Options) { o.Clock = bitetest.NewClock() },
		func(o *bites.Options) { o.Logger = slog.New(slog.NewTextHandler(io.Discard, nil)) },
		func(o *bites.Options) {
			o.Observers = append(o.Observers, otelbites.Tracing(otelbites.Config{TracerProvider: tp}), observe.AccessLog(observe.AccessLogOptions{Logger: logger}))
		},
	}, opts...)
	app := bites.New(optionsOf(all...))

	s := &seen{}
	app.Public().Get("/users/{id}", func(ctx context.Context, in userIn) (user, error) {
		s.mu.Lock()
		s.trace, s.ok = observe.TraceFrom(ctx)
		s.mu.Unlock()
		_, db := tp.Tracer("db").Start(ctx, "SELECT users")
		s.mu.Lock()
		s.span = db.SpanContext()
		s.mu.Unlock()
		db.End()
		return user{ID: in.ID}, nil
	})
	app.Public().Get("/fail", func(context.Context, struct{}) (user, error) { return user{}, errors.New("the database is down") })
	app.Public().Get("/panic", func(context.Context, struct{}) (user, error) { panic("boom") })
	app.Public().Get("/dbfail", func(context.Context, struct{}) (user, error) {
		return user{}, fmt.Errorf("pg: users.go:12 pg.NewQuery[app.User]: %w", dbError{})
	})
	app.Public().Get("/slow", func(ctx context.Context, _ struct{}) (user, error) {
		s.mu.Lock()
		s.ok = true
		s.mu.Unlock()
		<-ctx.Done()
		return user{}, ctx.Err()
	})
	app.Public().Post("/echo", func(_ context.Context, in struct{ Body user }) (user, error) { return in.Body, nil })
	return bitetest.New(t, app), s, &log
}

// dbError is a database's error as pgx's *pgconn.PgError is one: its text quotes an argument, and
// it has the SQLSTATE method.
type dbError struct{}

func (dbError) Error() string {
	return `ERROR: invalid input syntax for type integer: "secret@example.com" (SQLSTATE 22P02)`
}
func (dbError) SQLState() string { return "22P02" }

func TestA5xxFromADatabasesErrorPutsItsSQLStateOnTheSpanAndNotItsText(t *testing.T) {
	rec, tp := recorder()
	srv, _, _ := serve(t, tp)
	srv.Do(bitetest.Request{Method: "GET", Target: "/dbfail"})
	s := serverSpan(t, rec)
	a := attrs(s)
	if s.Status().Code != codes.Error || a["error.type"].AsString() != "500" || a["db.response.status_code"].AsString() != "22P02" || !strings.Contains(s.Status().Description, "SQLSTATE 22P02") {
		t.Errorf("status %v attrs %v", s.Status(), a)
	}
	all := s.Status().Description
	for _, e := range s.Events() {
		for _, kv := range e.Attributes {
			all += " " + kv.Value.Emit()
		}
	}
	if strings.Contains(all, "secret") || strings.Contains(all, "invalid input") {
		t.Errorf("the span holds the database error's text, which quotes an argument: %s", all)
	}
}

type lockedWriter struct {
	mu *sync.Mutex
	b  *bytes.Buffer
}

func (w lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

func recorder() (*tracetest.SpanRecorder, *sdktrace.TracerProvider) {
	rec := tracetest.NewSpanRecorder()
	return rec, sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec), sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.AlwaysSample())))
}

// serverSpan waits for the server span to end: End runs after the client has its answer.
func serverSpan(t *testing.T, rec *tracetest.SpanRecorder) sdktrace.ReadOnlySpan {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, s := range rec.Ended() {
			if s.SpanKind() == trace.SpanKindServer {
				return s
			}
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("no server span ended")
	return nil
}

func attrs(s sdktrace.ReadOnlySpan) map[string]attribute.Value {
	m := map[string]attribute.Value{}
	for _, kv := range s.Attributes() {
		m[string(kv.Key)] = kv.Value
	}
	return m
}

func TestARequestWithATraceparentIsAServerSpanChildOfTheCallersSpanWithTheHTTPAttributes(t *testing.T) {
	rec, tp := recorder()
	srv, _, _ := serve(t, tp)
	r := srv.Do(bitetest.Request{Method: "GET", Target: "/users/7", Header: map[string][]string{"traceparent": {traceparent}, "tracestate": {"congo=t61rcWkgMzE"}, "User-Agent": {"probe/1"}}})
	if r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	s := serverSpan(t, rec)
	if s.SpanContext().TraceID().String() != callerTrace || s.Parent().SpanID().String() != callerSpan || !s.Parent().IsRemote() {
		t.Errorf("trace %s parent %s", s.SpanContext().TraceID(), s.Parent().SpanID())
	}
	if s.Name() != "GET /users/{id}" || s.SpanKind() != trace.SpanKindServer {
		t.Errorf("name %q kind %v", s.Name(), s.SpanKind())
	}
	if s.SpanContext().TraceState().String() != "congo=t61rcWkgMzE" {
		t.Errorf("tracestate %q", s.SpanContext().TraceState())
	}
	a := attrs(s)
	for k, want := range map[string]string{"http.request.method": "GET", "http.route": "/users/{id}", "url.path": "/users/7", "url.scheme": "http", "user_agent.original": "probe/1"} {
		if a[k].AsString() != want {
			t.Errorf("%s = %q, want %q", k, a[k].AsString(), want)
		}
	}
	if a["http.response.status_code"].AsInt64() != 200 || a["http.response.body.size"].AsInt64() != int64(len(r.Body)) {
		t.Errorf("status %v size %v (body %d)", a["http.response.status_code"], a["http.response.body.size"], len(r.Body))
	}
	if s.Status().Code != codes.Unset {
		t.Errorf("status %v", s.Status())
	}
}

func TestTheHandlersSpansAreChildrenOfTheServerSpanAndTraceFromNamesIt(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts []func(*bites.Options)
	}{
		{"without WithTraceContext", nil},
		{"with WithTraceContext", []func(*bites.Options){func(o *bites.Options) { o.TraceContext = bites.TraceContext{On: true} }}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec, tp := recorder()
			srv, seen, _ := serve(t, tp, tc.opts...)
			srv.Do(bitetest.Request{Method: "GET", Target: "/users/7", Header: map[string][]string{"traceparent": {traceparent}}})
			s := serverSpan(t, rec)
			seen.mu.Lock()
			defer seen.mu.Unlock()
			if !seen.ok || seen.trace.ID != observe.TraceID(s.SpanContext().TraceID()) || seen.trace.Span != observe.SpanID(s.SpanContext().SpanID()) || seen.trace.Parent.String() != callerSpan || !seen.trace.Sampled() {
				t.Errorf("TraceFrom %+v, server span %s/%s", seen.trace, s.SpanContext().TraceID(), s.SpanContext().SpanID())
			}
			for _, e := range rec.Ended() {
				if e.Name() == "SELECT users" && e.Parent().SpanID() != s.SpanContext().SpanID() {
					t.Errorf("the database span's parent is %s, not the server span %s", e.Parent().SpanID(), s.SpanContext().SpanID())
				}
			}
			if seen.span.TraceID() != s.SpanContext().TraceID() {
				t.Errorf("the database span is in trace %s", seen.span.TraceID())
			}
		})
	}
}

func TestARequestWithNoTraceparentBeginsATraceOfItsOwn(t *testing.T) {
	for _, opts := range [][]func(*bites.Options){nil, {func(o *bites.Options) { o.TraceContext = bites.TraceContext{Begin: true} }}} {
		rec, tp := recorder()
		srv, seen, _ := serve(t, tp, opts...)
		srv.Do(bitetest.Request{Method: "GET", Target: "/users/7"})
		s := serverSpan(t, rec)
		seen.mu.Lock()
		if s.Parent().IsValid() || !seen.ok || seen.trace.ID != observe.TraceID(s.SpanContext().TraceID()) || seen.trace.Parent != (observe.SpanID{}) || !seen.trace.Sampled() {
			t.Errorf("parent %v, TraceFrom %+v", s.Parent(), seen.trace)
		}
		seen.mu.Unlock()
	}
}

func TestTheAccessLogNamesTheSpanTheModuleRecorded(t *testing.T) {
	rec, tp := recorder()
	srv, _, log := serve(t, tp)
	srv.Do(bitetest.Request{Method: "GET", Target: "/users/7", Header: map[string][]string{"traceparent": {traceparent}}})
	s := serverSpan(t, rec)
	deadline := time.Now().Add(5 * time.Second)
	var line map[string]any
	for time.Now().Before(deadline) {
		if l, _, _ := strings.Cut(log.String(), "\n"); l != "" {
			json.Unmarshal([]byte(l), &line)
			break
		}
		time.Sleep(time.Millisecond)
	}
	if line["trace_id"] != s.SpanContext().TraceID().String() || line["span_id"] != s.SpanContext().SpanID().String() {
		t.Errorf("the record %v, the span %s/%s", line, s.SpanContext().TraceID(), s.SpanContext().SpanID())
	}
}

func TestA5xxAndAPanicAreRecordedAsErrorsAndA404HasNoRoute(t *testing.T) {
	for _, tc := range []struct {
		target, name, errType string
		status                int64
	}{
		{"/fail", "GET /fail", "500", 500},
		{"/panic", "GET /panic", "panic", 500},
		{"/nowhere", "GET", "", 404},
	} {
		rec, tp := recorder()
		srv, _, _ := serve(t, tp)
		srv.Do(bitetest.Request{Method: "GET", Target: tc.target})
		s := serverSpan(t, rec)
		a := attrs(s)
		if s.Name() != tc.name || a["http.response.status_code"].AsInt64() != tc.status || a["error.type"].AsString() != tc.errType {
			t.Errorf("%s: name %q attrs %v", tc.target, s.Name(), a)
		}
		if wantErr := tc.errType != ""; wantErr != (s.Status().Code == codes.Error) {
			t.Errorf("%s: status %v", tc.target, s.Status())
		}
		if _, ok := a["http.route"]; ok == (tc.status == 404) {
			t.Errorf("%s: route %v", tc.target, a["http.route"])
		}
	}
}

func TestTheBytesReadAndAnUnknownMethodAreRecordedWithoutGrowingTheMethodSet(t *testing.T) {
	rec, tp := recorder()
	srv, _, _ := serve(t, tp)
	srv.Do(bitetest.Request{Method: "POST", Target: "/echo", Body: []byte(`{"id":3}`), Header: map[string][]string{"Content-Type": {"application/json"}}})
	if a := attrs(serverSpan(t, rec)); a["http.request.body.size"].AsInt64() != 8 {
		t.Errorf("%v", a)
	}
	rec2, tp2 := recorder()
	srv2, _, _ := serve(t, tp2)
	srv2.Do(bitetest.Request{Method: "PURGE", Target: "/users/7"})
	s := serverSpan(t, rec2)
	if a := attrs(s); a["http.request.method"].AsString() != "_OTHER" || a["http.request.method_original"].AsString() != "PURGE" || s.Name() != "HTTP" {
		t.Errorf("%q %v", s.Name(), a)
	}
}

func TestANoOpProviderRecordsNothingAndLeavesTheCoresTrace(t *testing.T) {
	srv, seen, _ := serve(t, noop.NewTracerProvider(), func(o *bites.Options) { o.TraceContext = bites.TraceContext{On: true} })
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/users/7", Header: map[string][]string{"traceparent": {traceparent}}}); r.Status != 200 {
		t.Fatal(r.Status)
	}
	seen.mu.Lock()
	defer seen.mu.Unlock()
	if !seen.ok || seen.trace.ID.String() != callerTrace || seen.trace.Parent.String() != callerSpan || seen.trace.Span.String() == callerSpan {
		t.Errorf("%+v", seen.trace)
	}
}

func TestASamplerThatDropsTheSpanStillGivesTheRequestASpanIDThatIsNotSampled(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec), sdktrace.WithSampler(sdktrace.NeverSample()))
	srv, seen, _ := serve(t, tp)
	srv.Do(bitetest.Request{Method: "GET", Target: "/users/7", Header: map[string][]string{"traceparent": {traceparent}}})
	time.Sleep(10 * time.Millisecond)
	seen.mu.Lock()
	defer seen.mu.Unlock()
	if !seen.ok || seen.trace.Sampled() || seen.trace.ID.String() != callerTrace || seen.trace.Span.String() == callerSpan {
		t.Errorf("%+v", seen.trace)
	}
	if n := len(rec.Ended()); n != 0 {
		t.Errorf("%d spans recorded", n)
	}
}

func TestTheModuleImportsOnlyTheCoresExportedAPI(t *testing.T) {
	out, err := exec.Command("go", "list", "-f", `{{join .Imports "\n"}}`, ".").Output()
	if err != nil {
		t.Skip(err)
	}
	for _, p := range strings.Fields(string(out)) {
		if strings.Contains(p, "bites/internal") {
			t.Errorf("the module imports %s", p)
		}
	}
}

func TestAClientThatLeavesMidHandlerIsRecordedAsAbandonedAndNotAsAServerError(t *testing.T) {
	rec, tp := recorder()
	srv, seen, _ := serve(t, tp)
	c := srv.Conn("203.0.113.9:1")
	fmt.Fprint(c, "GET /slow HTTP/1.1\r\nHost: x\r\n\r\n")
	for {
		seen.mu.Lock()
		ok := seen.ok
		seen.mu.Unlock()
		if ok {
			break
		}
		time.Sleep(time.Millisecond)
	}
	c.Close()
	s := serverSpan(t, rec)
	a := attrs(s)
	if !a["bites.abandoned"].AsBool() || s.Status().Code == codes.Error || len(s.Events()) != 1 || s.Events()[0].Name != "abandoned" {
		t.Errorf("attrs %v status %v events %v", a, s.Status(), s.Events())
	}
	if _, ok := a["http.response.body.size"]; ok {
		t.Errorf("an abandoned answer wrote nothing: %v", a)
	}
}

// allocsPerRequest is the allocations of one request through the in-memory server, client side
// included; the difference between two apps is what the Observer adds.
func allocsPerRequest(t *testing.T, opts ...func(*bites.Options)) float64 {
	t.Helper()
	app := bites.New(optionsOf(append([]func(*bites.Options){func(o *bites.Options) { o.Clock = bitetest.NewClock() }, func(o *bites.Options) { o.Logger = slog.New(slog.NewTextHandler(io.Discard, nil)) }}, opts...)...))

	app.Public().Get("/users/{id}", func(_ context.Context, in userIn) (user, error) { return user{ID: in.ID}, nil })
	srv := bitetest.New(t, app)
	r := bitetest.Request{Method: "GET", Target: "/users/7", Header: map[string][]string{"traceparent": {traceparent}}}
	srv.Do(r)
	return testing.AllocsPerRun(500, func() { srv.Do(r) })
}

func TestTheAllocationsTheObserverAddsToARequestAreMeasured(t *testing.T) {
	if testing.Short() {
		t.Skip("measures")
	}
	base := allocsPerRequest(t)
	_, sampled := recorder()
	dropped := sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.NeverSample()))
	for _, tc := range []struct {
		name string
		tp   trace.TracerProvider
		max  float64
	}{
		{"no-op provider", noop.NewTracerProvider(), 10},
		{"SDK, never sampled", dropped, 20},
		{"SDK, sampled, recorded", sampled, 60},
	} {
		got := allocsPerRequest(t, func(o *bites.Options) {
			o.Observers = append(o.Observers, otelbites.Tracing(otelbites.Config{TracerProvider: tc.tp}))
		})
		t.Logf("%s: %.0f allocations a request more than without the Observer (%.0f against %.0f)", tc.name, got-base, got, base)
		if got-base > tc.max {
			t.Errorf("%s: %.0f more allocations than without the Observer, over %.0f", tc.name, got-base, tc.max)
		}
	}
}

func TestA5xxSpanRecordsTheApplicationsErrorAndAPanicItsValueAndStack(t *testing.T) {
	event := func(s sdktrace.ReadOnlySpan, name string) map[string]string {
		for _, e := range s.Events() {
			if e.Name == name {
				m := map[string]string{}
				for _, kv := range e.Attributes {
					m[string(kv.Key)] = kv.Value.Emit()
				}
				return m
			}
		}
		return nil
	}
	rec, tp := recorder()
	srv, _, _ := serve(t, tp)
	srv.Do(bitetest.Request{Method: "GET", Target: "/fail"})
	s := serverSpan(t, rec)
	if e := event(s, "exception"); e == nil || e["exception.message"] != "the database is down" || s.Status().Description != "the database is down" {
		t.Errorf("a handler's error: events %v status %v", s.Events(), s.Status())
	}

	rec, tp = recorder()
	srv, _, _ = serve(t, tp)
	srv.Do(bitetest.Request{Method: "GET", Target: "/panic"})
	e := event(serverSpan(t, rec), "exception")
	if e == nil || e["exception.message"] != "boom" || e["exception.type"] != "string" || !strings.Contains(e["exception.stacktrace"], "otel_test") {
		t.Errorf("a panic: %v", e)
	}
}

func TestARequestConfigSkipPassesOverGetsNoSpanAndTheNextRequestStillDoes(t *testing.T) {
	rec, tp := recorder()
	app := bites.New(bites.Options{Clock: bitetest.NewClock(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Observers: []bites.Observer{otelbites.Tracing(otelbites.Config{
		TracerProvider: tp,
		Skip:           func(r bites.Request) bool { return r.Path() == "/ping" },
	})}})

	app.Public().Get("/ping", func(context.Context, struct{}) (user, error) { return user{}, nil })
	app.Public().Get("/users/{id}", func(_ context.Context, in userIn) (user, error) { return user{ID: in.ID}, nil })
	srv := bitetest.New(t, app)
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/ping"}); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/users/7"}); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	s := serverSpan(t, rec)
	if s.Name() != "GET /users/{id}" {
		t.Errorf("the first server span is %q, want the one of /users/{id}", s.Name())
	}
	for _, e := range rec.Ended() {
		if e.Name() == "GET /ping" || attrs(e)["url.path"].AsString() == "/ping" {
			t.Errorf("a span was recorded for /ping: %q", e.Name())
		}
	}
}

// optionsOf is the Options the functions fs set, in order.
func optionsOf(fs ...func(*bites.Options)) bites.Options {
	var o bites.Options
	for _, f := range fs {
		f(&o)
	}
	return o
}

func clientSpans(rec *tracetest.SpanRecorder) []sdktrace.ReadOnlySpan {
	var out []sdktrace.ReadOnlySpan
	for _, s := range rec.Ended() {
		if s.SpanKind() == trace.SpanKindClient {
			out = append(out, s)
		}
	}
	return out
}

func TestEachAttemptOfAnOutgoingCallIsAClientSpanChildOfTheCallsSpanAndItsIDIsWhatIsSent(t *testing.T) {
	rec, tp := recorder()
	hook := otelbites.HTTPClient(otelbites.Config{TracerProvider: tp})
	ctx, server := tp.Tracer("test").Start(context.Background(), "GET /orders", trace.WithSpanKind(trace.SpanKindServer))
	defer server.End()

	req, _ := http.NewRequest("POST", "https://user:hunter2@payments.example.com:8443/v1/charges/ch_secret?api_key=sekret", nil)
	var sent []string
	for attempt, status := range []int{503, 200} {
		actx, done := hook(ctx, req, attempt+1)
		tr, ok := observe.TraceFrom(actx)
		if !ok || tr.ID.String() != server.SpanContext().TraceID().String() {
			t.Fatalf("attempt %d: trace %+v ok %v", attempt+1, tr, ok)
		}
		sent = append(sent, tr.Span.String())
		done(&http.Response{StatusCode: status}, nil)
	}
	spans := clientSpans(rec)
	if len(spans) != 2 {
		t.Fatalf("%d client spans, want one for each attempt", len(spans))
	}
	for i, s := range spans {
		if s.SpanContext().SpanID().String() != sent[i] {
			t.Errorf("attempt %d: the span id sent is %s, the one recorded %s", i+1, sent[i], s.SpanContext().SpanID())
		}
		if s.Parent().SpanID() != server.SpanContext().SpanID() {
			t.Errorf("attempt %d: parent %s, want the call's span", i+1, s.Parent().SpanID())
		}
		if s.Name() != "POST" {
			t.Errorf("name %q", s.Name())
		}
		a := attrs(s)
		for k, want := range map[string]string{"http.request.method": "POST", "server.address": "payments.example.com", "url.scheme": "https"} {
			if a[k].AsString() != want {
				t.Errorf("%s = %q, want %q", k, a[k].AsString(), want)
			}
		}
		if a["server.port"].AsInt64() != 8443 {
			t.Errorf("server.port = %v", a["server.port"])
		}
		for k, v := range a {
			if strings.Contains(v.Emit(), "hunter2") || strings.Contains(v.Emit(), "sekret") || strings.Contains(v.Emit(), "ch_secret") {
				t.Errorf("%s carries part of the URL: %q", k, v.Emit())
			}
		}
	}
	if a := attrs(spans[0]); a["http.response.status_code"].AsInt64() != 503 || spans[0].Status().Code != codes.Error || a["http.request.resend_count"].Type() != attribute.INVALID {
		t.Errorf("first attempt: %v %v", a, spans[0].Status())
	}
	if a := attrs(spans[1]); a["http.response.status_code"].AsInt64() != 200 || spans[1].Status().Code != codes.Unset || a["http.request.resend_count"].AsInt64() != 1 {
		t.Errorf("second attempt: %v %v", a, spans[1].Status())
	}
}

func TestAnAttemptThatFailedIsRecordedWithTheTypeOfItsErrorAndNotItsText(t *testing.T) {
	rec, tp := recorder()
	hook := otelbites.HTTPClient(otelbites.Config{TracerProvider: tp})
	req, _ := http.NewRequest("GET", "http://payments.example.com/v1", nil)
	_, done := hook(context.Background(), req, 1)
	done(nil, errors.New("dial tcp 10.0.0.7: refused, token=sekret"))
	spans := clientSpans(rec)
	if len(spans) != 1 || spans[0].Status().Code != codes.Error || strings.Contains(spans[0].Status().Description, "sekret") {
		t.Fatalf("%v", spans)
	}
	if got := attrs(spans[0])["error.type"].AsString(); got != "*errors.errorString" {
		t.Errorf("error.type = %q", got)
	}
}

func TestANoOpProviderRecordsNoClientSpanAndLeavesTheTraceOfTheCall(t *testing.T) {
	hook := otelbites.HTTPClient(otelbites.Config{TracerProvider: noop.NewTracerProvider()})
	tr, _ := observe.ParseTraceparent(traceparent)
	ctx := observe.ContextWithTrace(context.Background(), tr)
	req, _ := http.NewRequest("GET", "http://payments.example.com/", nil)
	actx, done := hook(ctx, req, 1)
	done(&http.Response{StatusCode: 200}, nil)
	if got, _ := observe.TraceFrom(actx); got != tr {
		t.Errorf("trace %+v, want the call's own %+v", got, tr)
	}
}

func TestASamplerThatDropsAClientSpanStillSendsItsIDUnsampled(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec), sdktrace.WithSampler(sdktrace.NeverSample()))
	hook := otelbites.HTTPClient(otelbites.Config{TracerProvider: tp})
	req, _ := http.NewRequest("GET", "http://payments.example.com/", nil)
	actx, done := hook(context.Background(), req, 1)
	done(&http.Response{StatusCode: 200}, nil)
	tr, ok := observe.TraceFrom(actx)
	if !ok || tr.Sampled() || len(rec.Ended()) != 0 {
		t.Errorf("trace %+v ok %v, %d spans recorded", tr, ok, len(rec.Ended()))
	}
}

func BenchmarkHTTPClientUnsampled(b *testing.B) {
	tp := sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.NeverSample()))
	hook := otelbites.HTTPClient(otelbites.Config{TracerProvider: tp})
	req, _ := http.NewRequest("GET", "http://payments.example.com:8080/v1/charges", nil)
	resp := &http.Response{StatusCode: 200}
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		_, done := hook(ctx, req, 1)
		done(resp, nil)
	}
}

// typedNil is an error whose Error needs its receiver: a nil *typedNil returned as an error is not
// a nil error, and its Error panics.
type typedNil struct{ text string }

func (e *typedNil) Error() string { return e.text }

func TestAHandlersTypedNilErrorStillWritesTheAccessLineAndEndsTheSpan(t *testing.T) {
	rec, tp := recorder()
	var log bytes.Buffer
	var mu sync.Mutex
	app := bites.New(bites.Options{Clock: bitetest.NewClock(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Observers: []bites.Observer{
		otelbites.Tracing(otelbites.Config{TracerProvider: tp}),
		observe.AccessLog(observe.AccessLogOptions{Logger: slog.New(slog.NewJSONHandler(lockedWriter{&mu, &log}, nil))}),
	}})
	app.Public().Get("/nil", func(context.Context, struct{}) (user, error) {
		var e *typedNil
		return user{}, e
	})
	srv := bitetest.New(t, app)
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/nil"}); r.Status != 500 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	srv.WaitEnded()
	s := serverSpan(t, rec)
	const want = "error text unavailable: *otelbites_test.typedNil panicked in Error"
	if s.Status().Code != codes.Error || s.Status().Description != want {
		t.Errorf("status %v", s.Status())
	}
	if ev := s.Events(); len(ev) != 1 || ev[0].Name != "exception" {
		t.Errorf("events %v", ev)
	}
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(log.String(), `"msg":"request"`) {
		t.Errorf("no access line:\n%s", log.String())
	}
}

func TestServerAddressIsTheHostAndServerPortThePort(t *testing.T) {
	for _, tc := range []struct {
		host, address string
		port          int64
	}{
		{"example.com:8443", "example.com", 8443},
		{"example.com", "example.com", 0},
		{"[2001:db8::1]:8080", "2001:db8::1", 8080},
		{"[2001:db8::1]", "2001:db8::1", 0},
		{"127.0.0.1:80", "127.0.0.1", 80},
	} {
		rec, tp := recorder()
		srv, _, _ := serve(t, tp)
		srv.Do(bitetest.Request{Method: "GET", Target: "/users/7", Header: map[string][]string{"Host": {tc.host}}})
		a := attrs(serverSpan(t, rec))
		port, has := a["server.port"]
		if a["server.address"].AsString() != tc.address || has != (tc.port != 0) || port.AsInt64() != tc.port {
			t.Errorf("Host %q: server.address %q, server.port %v", tc.host, a["server.address"].AsString(), port.AsInt64())
		}
	}
}

func TestTwoTraceparentHeadersStartANewTraceAsTheCoreDoes(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts []func(*bites.Options)
	}{
		{"without TraceContext", nil},
		{"with TraceContext", []func(*bites.Options){func(o *bites.Options) { o.TraceContext = bites.TraceContext{On: true} }}},
	} {
		rec, tp := recorder()
		srv, _, _ := serve(t, tp, tc.opts...)
		second := "00-11111111111111111111111111111111-2222222222222222-01"
		srv.Do(bitetest.Request{Method: "GET", Target: "/users/7", Header: map[string][]string{"traceparent": {traceparent, second}}})
		s := serverSpan(t, rec)
		if s.Parent().IsValid() || s.SpanContext().TraceID().String() == callerTrace {
			t.Errorf("%s: the span has the parent %s of trace %s, want a trace of its own", tc.name, s.Parent().SpanID(), s.SpanContext().TraceID())
		}
	}
}

func TestConfigPathReplacesTheSpansPathAndAPanicInItLeavesNone(t *testing.T) {
	for _, tc := range []struct {
		name string
		path func(string) string
		want string
	}{
		{"replaced", func(p string) string { return "/feed/[token]" }, "/feed/[token]"},
		{"panics", func(string) string { panic("no") }, "[path function panicked]"},
	} {
		rec, tp := recorder()
		var log bytes.Buffer
		var mu sync.Mutex
		app := bites.New(bites.Options{Clock: bitetest.NewClock(), Logger: slog.New(slog.NewTextHandler(lockedWriter{&mu, &log}, nil)), Observers: []bites.Observer{
			otelbites.Tracing(otelbites.Config{TracerProvider: tp, Path: tc.path}),
		}})
		app.Public().Get("/feed/{token}", func(context.Context, struct {
			Token string `path:"token"`
		}) (user, error) {
			return user{}, nil
		})
		srv := bitetest.New(t, app)
		if r := srv.Do(bitetest.Request{Method: "GET", Target: "/feed/SECRETTOKEN"}); r.Status != 200 {
			t.Fatalf("%d %s", r.Status, r.Text())
		}
		s := serverSpan(t, rec)
		a := attrs(s)
		if a["url.path"].AsString() != tc.want {
			t.Errorf("%s: url.path %q, want %q", tc.name, a["url.path"].AsString(), tc.want)
		}
		for k, v := range a {
			if strings.Contains(v.Emit(), "SECRET") {
				t.Errorf("%s: %s holds the path: %s", tc.name, k, v.Emit())
			}
		}
		mu.Lock()
		if logged := strings.Contains(log.String(), "otelbites.Config.Path panicked"); logged != (tc.name == "panics") {
			t.Errorf("%s: logged %v", tc.name, logged)
		}
		mu.Unlock()
	}
}

func TestAPanicWithADatabasesErrorPutsItsSQLStateOnTheSpanAndNotItsText(t *testing.T) {
	for name, v := range map[string]any{"the error": dbError{}, "wrapped": fmt.Errorf("must: %w", dbError{})} {
		rec, tp := recorder()
		app := bites.New(bites.Options{Clock: bitetest.NewClock(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Observers: []bites.Observer{
			otelbites.Tracing(otelbites.Config{TracerProvider: tp}),
		}})
		app.Public().Get("/must", func(context.Context, struct{}) (user, error) { panic(v) })
		srv := bitetest.New(t, app)
		srv.Do(bitetest.Request{Method: "GET", Target: "/must"})
		s := serverSpan(t, rec)
		a := attrs(s)
		if s.Status().Code != codes.Error || a["error.type"].AsString() != "panic" || a["db.response.status_code"].AsString() != "22P02" {
			t.Errorf("%s: status %v attrs %v", name, s.Status(), a)
		}
		all := s.Status().Description
		var stack bool
		for _, e := range s.Events() {
			for _, kv := range e.Attributes {
				all += " " + kv.Value.Emit()
				stack = stack || kv.Key == "exception.stacktrace"
			}
		}
		if strings.Contains(all, "secret") || strings.Contains(all, "invalid input") {
			t.Errorf("%s: the span holds the database error's text: %s", name, all)
		}
		if !strings.Contains(all, "22P02") || !stack {
			t.Errorf("%s: the event has no SQLSTATE or no stack: %s", name, all)
		}
	}
}
