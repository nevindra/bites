package otelpg_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	otelbites "github.com/nevindra/bites/modules/otel"
	"github.com/nevindra/bites/modules/otelpg"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pg/jobs"
	"github.com/nevindra/bites/modules/pg/pgtest"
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
	traceparent = "00-" + callerTrace + "-00f067aa0ba902b7-01"
	secret      = "secret-arg@example.com"
)

var (
	sleepy = pg.NewQuery[int64](`SELECT $1::bigint FROM pg_sleep(0.03)`)
	asInt  = pg.NewQuery[int64](`SELECT $1::text::int8`)
)

func recorder() (*tracetest.SpanRecorder, *sdktrace.TracerProvider) {
	rec := tracetest.NewSpanRecorder()
	return rec, sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec), sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.AlwaysSample())))
}

func attrs(s sdktrace.ReadOnlySpan) map[string]attribute.Value {
	m := map[string]attribute.Value{}
	for _, kv := range s.Attributes() {
		m[string(kv.Key)] = kv.Value
	}
	return m
}

// waitFor waits for an ended span of the kind whose name starts with prefix: the server span ends
// after the client has its answer.
func waitFor(t *testing.T, rec *tracetest.SpanRecorder, kind trace.SpanKind, prefix string) sdktrace.ReadOnlySpan {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, s := range rec.Ended() {
			if s.SpanKind() == kind && strings.HasPrefix(s.Name(), prefix) {
				return s
			}
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("no %v span named %q... ended; ended: %v", kind, prefix, names(rec))
	return nil
}

func names(rec *tracetest.SpanRecorder) []string {
	var out []string
	for _, s := range rec.Ended() {
		out = append(out, s.SpanKind().String()+" "+s.Name())
	}
	return out
}

// noSecret fails when the argument or Postgres's message quoting it is anywhere on the span.
func noSecret(t *testing.T, s sdktrace.ReadOnlySpan) {
	t.Helper()
	all := s.Name() + " " + s.Status().Description
	for _, kv := range s.Attributes() {
		all += " " + kv.Value.Emit()
	}
	for _, e := range s.Events() {
		all += " " + e.Name
		for _, kv := range e.Attributes {
			all += " " + kv.Value.Emit()
		}
	}
	if strings.Contains(all, "secret") || strings.Contains(all, "invalid input syntax") {
		t.Errorf("the span %q holds an argument or the text of an error: %s", s.Name(), all)
	}
}

func openPool(t *testing.T, o pg.Options) *pg.Pool {
	t.Helper()
	url := os.Getenv("BITES_PG_URL")
	if url == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("CI is set, so a missing service is a failure and not a skip: " + "BITES_PG_URL names no Postgres, so this test that needs one is skipped; for example BITES_PG_URL=postgres://postgres:pg@127.0.0.1:55433/postgres")
		}
		t.Skip("BITES_PG_URL names no Postgres, so this test that needs one is skipped; for example BITES_PG_URL=postgres://postgres:pg@127.0.0.1:55433/postgres")
	}
	p := pg.Open(bites.NewSecret(url), o)
	t.Cleanup(func() { p.Close() })
	return p
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// serve is an app with the server span of modules/otel and routes that run statements on db.
func serve(t *testing.T, tp trace.TracerProvider, db pg.DB) *bitetest.Client {
	t.Helper()
	app := bites.New(bites.Options{Logger: quiet(), Observers: []bites.Observer{otelbites.Tracing(otelbites.Config{TracerProvider: tp})}})
	app.Public().Get("/sleep", func(ctx context.Context, _ struct{}) (struct{ N int64 }, error) {
		n, err := sleepy.One(ctx, db, 7)
		return struct{ N int64 }{n}, err
	})
	app.Public().Get("/bad", func(ctx context.Context, _ struct{}) (struct{ N int64 }, error) {
		_, err := asInt.One(ctx, db, secret)
		return struct{ N int64 }{}, err
	})
	return bitetest.New(t, app)
}

func TestAStatementOfARequestIsAClientSpanChildOfTheServerSpanStartingWhenTheStatementDid(t *testing.T) {
	rec, tp := recorder()
	var took atomic.Int64
	pool := openPool(t, pg.Options{SlowQuery: -1, Observers: []pg.Observer{otelpg.Statements(otelpg.Config{TracerProvider: tp}), func(_ context.Context, e pg.Event) { took.Store(int64(e.Duration)) }}})
	srv := serve(t, tp, pool)
	srv.Do(bitetest.Request{Method: "GET", Target: "/sleep", Header: map[string][]string{"traceparent": {traceparent}}}).Expect(200)
	server := waitFor(t, rec, trace.SpanKindServer, "GET")
	db := waitFor(t, rec, trace.SpanKindClient, "SELECT")
	if db.Parent().SpanID() != server.SpanContext().SpanID() || db.SpanContext().TraceID().String() != callerTrace {
		t.Errorf("the statement's span is not the server span's child in the caller's trace: parent %v, server %v", db.Parent(), server.SpanContext())
	}
	if want := "SELECT otelpg_test.go:42 pg.NewQuery[int64]"; db.Name() != want {
		t.Errorf("name %q, want %q", db.Name(), want)
	}
	if got := db.EndTime().Sub(db.StartTime()); got != time.Duration(took.Load()) || got < 30*time.Millisecond {
		t.Errorf("the span lasts %v, want the statement's Duration %v (at least the 30ms it slept): its start is set back by the Duration", got, time.Duration(took.Load()))
	}
	if db.StartTime().Before(server.StartTime()) || db.EndTime().After(server.EndTime()) {
		t.Errorf("the statement's span [%v, %v] is not inside the request's [%v, %v]", db.StartTime(), db.EndTime(), server.StartTime(), server.EndTime())
	}
	a := attrs(db)
	if a["db.system.name"].AsString() != "postgresql" || a["db.operation.name"].AsString() != "SELECT" || a["db.response.returned_rows"].AsInt64() != 1 || a["bites.pg.where"].AsString() != "otelpg_test.go:42 pg.NewQuery[int64]" {
		t.Errorf("attributes %v", a)
	}
	if db.Status().Code == codes.Error {
		t.Errorf("status %v", db.Status())
	}
}

func TestAFailedStatementIsAnErrorNamedByItsSQLStateWithNoArgumentAndNoErrorText(t *testing.T) {
	rec, tp := recorder()
	pool := openPool(t, pg.Options{SlowQuery: -1, Observers: []pg.Observer{otelpg.Statements(otelpg.Config{TracerProvider: tp})}})
	srv := serve(t, tp, pool)
	srv.Do(bitetest.Request{Method: "GET", Target: "/bad"}).Expect(500)
	db := waitFor(t, rec, trace.SpanKindClient, "SELECT")
	a := attrs(db)
	if a["error.type"].AsString() != "22P02" || a["db.response.status_code"].AsString() != "22P02" || db.Status().Code != codes.Error || db.Status().Description != "SQLSTATE 22P02" {
		t.Errorf("attributes %v status %v", a, db.Status())
	}
	noSecret(t, db)
	noSecret(t, waitFor(t, rec, trace.SpanKindServer, "GET"))
}

func TestAStatementOutsideAnySpanRecordsNoSpan(t *testing.T) {
	rec, tp := recorder()
	pool := openPool(t, pg.Options{SlowQuery: -1, Observers: []pg.Observer{otelpg.Statements(otelpg.Config{TracerProvider: tp})}})
	if _, err := sleepy.One(context.Background(), pool, 1); err != nil {
		t.Fatal(err)
	}
	if got := rec.Ended(); len(got) != 0 {
		t.Errorf("a statement with no span in its context made %v: a poll loop would make a trace of each statement", names(rec))
	}
}

func TestThePoolsSlowStatementLogIsStillWrittenBesideTheSpans(t *testing.T) {
	rec, tp := recorder()
	var buf bytes.Buffer
	var mu sync.Mutex
	log := slog.New(slog.NewTextHandler(lockedWriter{&mu, &buf}, nil))
	pool := openPool(t, pg.Options{SlowQuery: time.Millisecond, Log: log, Observers: []pg.Observer{otelpg.Statements(otelpg.Config{TracerProvider: tp})}})
	srv := serve(t, tp, pool)
	srv.Do(bitetest.Request{Method: "GET", Target: "/sleep"}).Expect(200)
	waitFor(t, rec, trace.SpanKindClient, "SELECT")
	mu.Lock()
	out := buf.String()
	mu.Unlock()
	if !strings.Contains(out, "pg: slow statement") || !strings.Contains(out, "otelpg_test.go:42") {
		t.Errorf("the slow statement was not logged with the span Observer installed:\n%s", out)
	}
}

func TestAStatementThatFindsNoRowOrIsCancelledByItsCallerIsNotAnErrorAndEachVerbOfADeclarationHasItsName(t *testing.T) {
	rec, tp := recorder()
	obs := otelpg.Statements(otelpg.Config{TracerProvider: tp})
	ctx, span := tp.Tracer("test").Start(context.Background(), "parent")
	obs(ctx, pg.Event{Verb: "SELECT", Duration: time.Millisecond, Err: fmt.Errorf("pg: x: %w", pgx.ErrNoRows)})
	obs(ctx, pg.Event{Verb: "UPDATE", Duration: time.Millisecond, Err: context.Canceled})
	obs(ctx, pg.Event{Verb: "UPDATE", Duration: time.Millisecond, Rows: 3})
	obs(ctx, pg.Event{Where: "a.go:1 pg.NewFeed[app.Row]", Verb: "SELECT", Duration: time.Millisecond})
	obs(ctx, pg.Event{Where: "a.go:1 pg.NewFeed[app.Row]", Verb: "WITH", Duration: time.Millisecond})
	span.End()
	var got []string
	for _, s := range rec.Ended() {
		if s.SpanKind() != trace.SpanKindClient {
			continue
		}
		a := attrs(s)
		got = append(got, fmt.Sprintf("%s %v %s %d", s.Name(), s.Status().Code, a["error.type"].AsString(), a["bites.pg.rows"].AsInt64()))
	}
	want := []string{"SELECT Unset  0", "UPDATE Unset canceled 0", "UPDATE Unset  3", "SELECT a.go:1 pg.NewFeed[app.Row] Unset  0", "WITH a.go:1 pg.NewFeed[app.Row] Unset  0"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("spans %q, want %q", got, want)
	}
}

// jobWorld is a Queue on a schema of the test's own whose statements, the jobs' and the routes',
// go through Statements, with the server span and the job spans recorded to rec.
type jobWorld struct {
	rec  *tracetest.SpanRecorder
	srv  *bitetest.Client
	q    *jobs.Queue
	db   pg.DB
	kind *jobs.Kind[mail]
	seen chan observe.Trace
}

type mail struct {
	To string `json:"to"`
}

func newJobWorld(t *testing.T, handle func(ctx context.Context, db pg.DB) error) *jobWorld {
	t.Helper()
	rec, tp := recorder()
	cfg := otelpg.Config{TracerProvider: tp}
	pool := pgtest.Open(t)
	db := pg.Observe(pool, otelpg.Statements(cfg))
	w := &jobWorld{rec: rec, db: db, seen: make(chan observe.Trace, 4)}
	w.q = jobs.NewWith(db, jobs.Options{Table: "t_otelpg_jobs", Log: quiet(), Observers: []jobs.Observer{otelpg.Jobs(cfg)}})
	pgtest.Migrate(t, pool, w.q.Migrations())
	w.kind = w.q.Kind("send-mail", func(ctx context.Context, job jobs.Job[mail]) error {
		tr, _ := observe.TraceFrom(ctx)
		w.seen <- tr
		return handle(ctx, db)
	})
	app := bites.New(bites.Options{Logger: quiet(), Observers: []bites.Observer{otelbites.Tracing(otelbites.Config{TracerProvider: tp})}})
	app.Public().Post("/mail", func(ctx context.Context, _ struct{}) (struct{}, error) {
		_, err := w.kind.Enqueue(ctx, db, mail{To: secret})
		return struct{}{}, err
	})
	w.srv = bitetest.New(t, app)
	t.Cleanup(func() { w.q.Work(context.Background()) }) // nothing is left running
	return w
}

func (w *jobWorld) work(t *testing.T) {
	t.Helper()
	if n, err := w.q.Work(t.Context()); err != nil || n != 1 {
		t.Fatalf("Work ran %d attempts: %v", n, err)
	}
}

func TestAJobEnqueuedInARequestRunsAsTheChildOfTheRequestsSpanLinkedToItAndItsStatementsAreItsChildren(t *testing.T) {
	w := newJobWorld(t, func(ctx context.Context, db pg.DB) error { _, err := sleepy.One(ctx, db, 1); return err })
	w.srv.Do(bitetest.Request{Method: "POST", Target: "/mail", Header: map[string][]string{"traceparent": {traceparent}}}).Expect(200)
	server := waitFor(t, w.rec, trace.SpanKindServer, "POST")
	insert := waitFor(t, w.rec, trace.SpanKindClient, "INSERT")
	if insert.Parent().SpanID() != server.SpanContext().SpanID() {
		t.Errorf("the enqueue's INSERT is not the server span's child: %v", insert.Parent())
	}
	noSecret(t, insert)
	w.work(t)
	job := waitFor(t, w.rec, trace.SpanKindConsumer, "job send-mail")
	if job.Parent().SpanID() != server.SpanContext().SpanID() || job.SpanContext().TraceID() != server.SpanContext().TraceID() {
		t.Errorf("the job's span is not the request span's child: parent %v, server %v", job.Parent(), server.SpanContext())
	}
	if l := job.Links(); len(l) != 1 || l[0].SpanContext.SpanID() != server.SpanContext().SpanID() {
		t.Errorf("the job's span does not link to the request's span, its creation context: %v", l)
	}
	a := attrs(job)
	if a["messaging.system"].AsString() != "pgjobs" || a["messaging.operation.type"].AsString() != "process" || a["messaging.destination.name"].AsString() != "default" || a["bites.job.kind"].AsString() != "send-mail" || a["bites.job.attempt"].AsInt64() != 1 || a["bites.job.state"].AsString() != "completed" || a["messaging.message.id"].AsString() == "" {
		t.Errorf("attributes %v", a)
	}
	if job.Status().Code == codes.Error {
		t.Errorf("status %v", job.Status())
	}
	noSecret(t, job)
	tr := <-w.seen
	if tr.Span != observe.SpanID(job.SpanContext().SpanID()) || tr.Parent != observe.SpanID(server.SpanContext().SpanID()) {
		t.Errorf("observe.TraceFrom in the handler is %+v, want the job's span %v with the request's as Parent", tr, job.SpanContext().SpanID())
	}
	stmt := waitFor(t, w.rec, trace.SpanKindClient, "SELECT otelpg_test.go:42")
	if stmt.Parent().SpanID() != job.SpanContext().SpanID() {
		t.Errorf("the handler's statement is not the job span's child: %v", stmt.Parent())
	}
}

func TestAJobEnqueuedOutsideAnySpanIsTheRootOfATraceOfItsOwn(t *testing.T) {
	w := newJobWorld(t, func(context.Context, pg.DB) error { return nil })
	if _, err := w.kind.Enqueue(context.Background(), w.db, mail{To: "x"}); err != nil {
		t.Fatal(err)
	}
	w.work(t)
	job := waitFor(t, w.rec, trace.SpanKindConsumer, "job send-mail")
	if job.Parent().IsValid() || len(job.Links()) != 0 {
		t.Errorf("parent %v links %v, want a root with no link", job.Parent(), job.Links())
	}
	if tr := <-w.seen; tr.Span != observe.SpanID(job.SpanContext().SpanID()) || tr.Parent != (observe.SpanID{}) {
		t.Errorf("observe.TraceFrom in the handler is %+v, want the job's span with no Parent", tr)
	}
}

func TestAnAttemptThatFailsOrPanicsIsAnErrorByTypeAndASnoozeIsNot(t *testing.T) {
	for _, c := range []struct {
		name   string
		handle func(ctx context.Context, db pg.DB) error
		status codes.Code
		typ    string
		extra  string
	}{
		{"a Postgres error", func(ctx context.Context, db pg.DB) error { _, err := asInt.One(ctx, db, secret); return err }, codes.Error, "22P02", ""},
		{"an error of the application", func(context.Context, pg.DB) error { return errors.New("the mail server said no to " + secret) }, codes.Error, "_OTHER", ""},
		{"a panic", func(context.Context, pg.DB) error { panic("boom " + secret) }, codes.Error, "panic", ""},
		{"a snooze", func(context.Context, pg.DB) error { return jobs.Snooze(time.Hour) }, codes.Unset, "", "bites.job.snoozed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newJobWorld(t, c.handle)
			w.srv.Do(bitetest.Request{Method: "POST", Target: "/mail"}).Expect(200)
			w.work(t)
			<-w.seen
			job := waitFor(t, w.rec, trace.SpanKindConsumer, "job send-mail")
			a := attrs(job)
			if job.Status().Code != c.status || a["error.type"].AsString() != c.typ || a["bites.job.state"].AsString() != "available" || a["bites.job.next"].AsString() == "" {
				t.Errorf("status %v attributes %v", job.Status(), a)
			}
			if c.extra != "" && !a[c.extra].AsBool() {
				t.Errorf("%s is not set: %v", c.extra, a)
			}
			noSecret(t, job)
		})
	}
}

// ADR 0095: the row of a job that completed, or of one whose write failed, holds no error, so the
// span's description points at the log line instead of the job's LastError. The Outcome is built
// here; pg/jobs' own tests hold that a Snooze after Job.Complete is recorded this way.
func TestAnErrorTheJobsRowDoesNotHoldIsAnErrorSpanThatPointsAtTheLog(t *testing.T) {
	for _, state := range []jobs.State{jobs.StateCompleted, jobs.StateRunning} {
		t.Run(string(state), func(t *testing.T) {
			rec, tp := recorder()
			ob := otelpg.Jobs(otelpg.Config{TracerProvider: tp})
			r := jobs.Record{Kind: "k", Queue: "default", Attempt: 1, MaxAttempts: 5}
			ctx := ob.Start(context.Background(), r)
			ob.End(ctx, r, jobs.Outcome{State: state, Err: errors.New("no " + secret)})
			job := waitFor(t, rec, trace.SpanKindConsumer, "job k")
			a := attrs(job)
			if job.Status().Code != codes.Error || !strings.Contains(job.Status().Description, "log line") {
				t.Errorf("status %v, want an error that points at the log", job.Status())
			}
			if a["error.type"].AsString() != "_OTHER" || a["bites.job.state"].AsString() != string(state) || a["bites.job.snoozed"].AsBool() || a["bites.job.lost"].AsBool() {
				t.Errorf("attributes %v", job.Attributes())
			}
			noSecret(t, job)
		})
	}
}

func TestALostJobIsAnEventAndNotAnError(t *testing.T) {
	rec, tp := recorder()
	ob := otelpg.Jobs(otelpg.Config{TracerProvider: tp})
	r := jobs.Record{Kind: "k", Queue: "default", Attempt: 2, MaxAttempts: 5}
	ctx := ob.Start(context.Background(), r)
	ob.End(ctx, r, jobs.Outcome{Lost: true, Err: context.Canceled})
	s := rec.Ended()[0]
	if s.Status().Code == codes.Error || !attrs(s)["bites.job.lost"].AsBool() || len(s.Events()) != 1 || s.Events()[0].Name != "lost" {
		t.Errorf("status %v attributes %v events %v", s.Status(), attrs(s), s.Events())
	}
}

func TestANoOpProviderLeavesTheAttemptsTraceAsPgjobsGaveIt(t *testing.T) {
	ob := otelpg.Jobs(otelpg.Config{TracerProvider: noop.NewTracerProvider()})
	given := observe.Trace{ID: observe.TraceID{1}, Span: observe.SpanID{2}, Parent: observe.SpanID{3}, Flags: 1}
	ctx := observe.ContextWithTrace(context.Background(), given)
	r := jobs.Record{Kind: "k", Trace: observe.Trace{ID: given.ID, Parent: given.Parent, Flags: 1}}
	got, _ := observe.TraceFrom(ob.Start(ctx, r))
	if got != given {
		t.Errorf("TraceFrom is %+v, want %+v", got, given)
	}
}

func TestTheModuleImportsOnlyTheCoresExportedAPI(t *testing.T) {
	out, err := exec.Command("go", "list", "-f", `{{join .Imports "\n"}}`, ".").Output()
	if err != nil {
		t.Skip(err)
	}
	for _, p := range strings.Fields(string(out)) {
		if strings.Contains(p, "bites/internal") || strings.Contains(p, "/internal/") && strings.Contains(p, "nevindra") {
			t.Errorf("the module imports %s", p)
		}
	}
}

// ADR 0116, What it costs: what Statements adds to a statement and Jobs to an attempt, measured
// on the Observers themselves, since the statement's and the attempt's own costs are pg's and
// pg/jobs's, stated in ADR 0099 and ADR 0095.
func TestTheAllocationsOfAStatementSpanAndAJobSpanAreMeasured(t *testing.T) {
	if testing.Short() || raceEnabled {
		t.Skip("measures allocations, which the race detector adds to")
	}
	_, sampled := recorder()
	dropped := sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.NeverSample()))
	e := pg.Event{Where: "users.go:12 pg.NewQuery[app.User]", Verb: "SELECT", Duration: time.Millisecond, Rows: 1}
	r := jobs.Record{Kind: "send-mail", Queue: "default", Attempt: 1, MaxAttempts: 20, Trace: observe.Trace{ID: observe.TraceID{1}, Parent: observe.SpanID{2}, Flags: 1}}
	for _, c := range []struct {
		name      string
		tp        trace.TracerProvider
		stmt, job float64
	}{
		{"no-op provider", noop.NewTracerProvider(), 5, 11},
		{"SDK, never sampled", dropped, 5, 17},
		{"SDK, sampled, recorded", sampled, 10, 26},
	} {
		stmts := otelpg.Statements(otelpg.Config{TracerProvider: c.tp})
		obs := otelpg.Jobs(otelpg.Config{TracerProvider: c.tp})
		ctx, span := sampled.Tracer("parent").Start(context.Background(), "request")
		stmts(ctx, e)
		st := testing.AllocsPerRun(1000, func() { stmts(ctx, e) })
		span.End()
		jb := testing.AllocsPerRun(1000, func() {
			jctx := obs.Start(context.Background(), r)
			obs.End(jctx, r, jobs.Outcome{State: jobs.StateCompleted})
		})
		none := testing.AllocsPerRun(1000, func() { stmts(context.Background(), e) })
		t.Logf("%s: %.0f allocations a statement inside a span, %.0f outside any, %.0f a job attempt", c.name, st, none, jb)
		if st > c.stmt || jb > c.job || none > 0 {
			t.Errorf("%s: %.0f a statement (bound %.0f), %.0f outside a span (bound 0), %.0f an attempt (bound %.0f): say the new number and why in ADR 0116, then raise the bound", c.name, st, c.stmt, none, jb, c.job)
		}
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
