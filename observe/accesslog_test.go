package observe_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/middleware"
	"github.com/nevindra/bites/observe"
	"github.com/nevindra/bites/stdhttp"
)

// accessRecords are the "request" records a JSON handler wrote into lb, in order.
func accessRecords(t *testing.T, lb *logBuf) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(lb.String()), "\n") {
		if line == "" {
			continue
		}
		m := map[string]any{}
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("not a JSON record: %q", line)
		}
		if m["msg"] == "request" {
			out = append(out, m)
		}
	}
	return out
}

// waitRecords waits until the Observers' End of every request srv has received has run, and
// returns the n "request" records lb then holds. The record is written at End, after the last
// byte, so a client can read its answer before the record exists (ADR 0051); WaitEnded waits for
// it without sleeping (ADR 0027).
func waitRecords(t *testing.T, srv *bitetest.Client, lb *logBuf, n int) []map[string]any {
	t.Helper()
	srv.WaitEnded()
	recs := accessRecords(t, lb)
	if len(recs) != n {
		t.Fatalf("%d records, want %d:\n%s", len(recs), n, lb)
	}
	return recs
}

// startJSON starts the app with a JSON logger into the returned buffer as the app's logger, and
// AccessLog() as its Observer.
func startJSON(t *testing.T, clk *bitetest.Clock, register func(*bites.App), mods ...func(*bites.Options)) (*bitetest.Client, *logBuf) {
	t.Helper()
	lb := &logBuf{}
	o := bites.Options{Clock: clk, Logger: slog.New(slog.NewJSONHandler(lb, nil))}
	if len(mods) == 0 {
		o.Observers = []bites.Observer{observe.AccessLog()}
	}
	for _, m := range mods {
		m(&o)
	}
	app := bites.New(o)

	register(app)
	return bitetest.New(t, app), lb
}

// withObservers is the modifier that sets the app's Observers.
func withObservers(obs ...bites.Observer) func(*bites.Options) {
	return func(o *bites.Options) { o.Observers = obs }
}

func TestTheAccessLogWritesOneRecordPerRequestWithMethodPathStatusSizeAndDuration(t *testing.T) {
	clk := bitetest.NewClock()
	srv, lb := startJSON(t, clk, func(app *bites.App) {
		app.Use(middleware.RequestID())
		app.Public().Get("/users/{id}", func(ctx context.Context, in GetUser) (User, error) {
			clk.Advance(1500 * time.Microsecond)
			return getUser(ctx, in)
		})
	})
	r := srv.Do(bitetestWith("/users/7?expand=true", "X-Request-ID", "req-1"))
	m := waitRecords(t, srv, lb, 1)[0]
	want := map[string]any{"method": "GET", "path": "/users/7", "status": 200.0, "size": float64(len(r.Body)), "duration": float64(1500 * time.Microsecond), "request_id": "req-1"}
	for k, v := range want {
		if m[k] != v {
			t.Errorf("%s = %v, want %v", k, m[k], v)
		}
	}
	for _, k := range []string{"streaming", "panicked", "abandoned", "trace_id"} {
		if _, ok := m[k]; ok {
			t.Errorf("%s on a plain answer: %v", k, m)
		}
	}
	if strings.Contains(lb.String(), "expand") {
		t.Errorf("the query reached the log: %s", lb)
	}
}

func TestTheAccessLogRecordIsTimedAtEndOnTheAppsClockAndHasNoSourceEvenWithAddSource(t *testing.T) {
	clk := bitetest.NewClock()
	lb := &logBuf{}
	lg := slog.New(slog.NewJSONHandler(lb, &slog.HandlerOptions{AddSource: true}))
	app := bites.New(bites.Options{Clock: clk, Observers: []bites.Observer{observe.AccessLog(observe.AccessLogOptions{Logger: lg})}})

	app.Public().Get("/users/{id}", func(ctx context.Context, in GetUser) (User, error) {
		clk.Advance(2 * time.Second)
		return getUser(ctx, in)
	})
	srv := bitetest.New(t, app)
	srv.Do(req("GET", "/users/1"))
	m := waitRecords(t, srv, lb, 1)[0]
	if want := "2026-01-01T00:00:02Z"; m["time"] != want {
		t.Errorf("time = %v, want %v, the End on the app's clock", m["time"], want)
	}
	if src, ok := m["source"]; ok {
		t.Errorf("source = %v, want none: it would name accesslog.go for every request", src)
	}
}

func TestTheAccessLogRecordsA404A405AndA400ByTheirStatus(t *testing.T) {
	srv, lb := startJSON(t, bitetest.NewClock(), func(app *bites.App) {
		app.Public().Get("/users/{id}", getUser)
	})
	srv.Do(req("GET", "/nope"))
	waitRecords(t, srv, lb, 1)
	srv.Do(req("POST", "/users/1"))
	waitRecords(t, srv, lb, 2)
	srv.Do(req("GET", "/users/abc"))
	var got []string
	for _, m := range waitRecords(t, srv, lb, 3) {
		got = append(got, fmt.Sprint(m["method"], " ", m["path"], " ", m["status"]))
	}
	if want := "GET /nope 404, POST /users/1 405, GET /users/abc 400"; strings.Join(got, ", ") != want {
		t.Fatalf("got %v, want %s", got, want)
	}
}

func TestTheAccessLogAddsTheAttributesAMiddlewareOrProviderAddedAfterItsOwn(t *testing.T) {
	srv, lb := startJSON(t, bitetest.NewClock(), func(app *bites.App) {
		app.Provide(sessionFromHeader(nil))
		app.Provide(callerFromSession)
		app.Public().Get("/me", me, bites.Use(bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
			req.AddLogAttrs(slog.String("tenant", "t-9"))
			return next.Call(ctx), nil
		})))
	})
	srv.Do(withAuth("tok"))
	recs := waitRecords(t, srv, lb, 1)
	if recs[0]["caller"] != "user-tok" || recs[0]["tenant"] != "t-9" || recs[0]["status"] != 200.0 {
		t.Fatalf("%v", recs)
	}
}

func TestAHandlerAddsAttributesToTheAccessLogLineThroughItsContext(t *testing.T) {
	var kept context.Context
	srv, lb := startJSON(t, bitetest.NewClock(), func(app *bites.App) {
		app.Public().Get("/orders/{id}", func(ctx context.Context, in struct {
			ID int `path:"id"`
		}) (Empty, error) {
			bites.AddLogAttrs(ctx, slog.Int("order", in.ID), slog.String("source", "handler"))
			bites.AddLogAttrs(ctx) // no attributes: nothing happens
			kept = ctx
			return Empty{}, nil
		})
	})
	srv.Do(req("GET", "/orders/7"))
	recs := waitRecords(t, srv, lb, 1)
	if recs[0]["order"] != 7.0 || recs[0]["source"] != "handler" || recs[0]["status"] != 200.0 {
		t.Fatalf("%v", recs)
	}
	// A context kept after the request, and one that is not a request's, add to nothing and do not panic.
	bites.AddLogAttrs(kept, slog.String("late", "x"))
	bites.AddLogAttrs(context.Background(), slog.String("late", "x"))
	srv.Do(req("GET", "/orders/8"))
	recs = waitRecords(t, srv, lb, 2)
	if _, ok := recs[1]["late"]; ok || recs[1]["order"] != 8.0 {
		t.Fatalf("a later request's line carries an attribute added after another request ended: %v", recs[1])
	}
}

func TestTheAccessLogOfAStreamIsWrittenWhenItEndsWithTheBytesItSent(t *testing.T) {
	clk := bitetest.NewClock()
	srv, lb := startJSON(t, clk, func(app *bites.App) {
		app.Public().Get("/s", func(context.Context, Empty) (bites.Events[string], error) {
			return bites.Events[string]{Run: func(_ context.Context, e bites.EventSender[string]) error {
				e.Comment("hi")
				clk.Advance(2 * time.Second) // the stream's life is in the duration, not only the time to produce it
				e.Comment("bye")
				return nil
			}}, nil
		})
	})
	r := srv.Do(req("GET", "/s"))
	recs := waitRecords(t, srv, lb, 1)
	m := recs[0]
	if m["status"] != 200.0 || m["size"] != float64(len(r.Body)) || m["streaming"] != true || m["duration"] != float64(2*time.Second) {
		t.Fatalf("%v (body %d bytes)", m, len(r.Body))
	}
}

func TestTheAccessLogOfAStreamThatFailsBeforeItsFirstByteSaysTheStatusSent(t *testing.T) {
	srv, lb := startJSON(t, bitetest.NewClock(), func(app *bites.App) {
		app.Public().Get("/s", func(context.Context, Empty) (bites.Stream, error) {
			return bites.Stream{ContentType: "application/octet-stream", Write: func(context.Context, *bites.StreamWriter) error {
				return &bites.StatusError{Status: 409, Message: "taken"}
			}}, nil
		})
	})
	r := srv.Do(req("GET", "/s"))
	m := waitRecords(t, srv, lb, 1)[0]
	if r.Status != 409 || m["status"] != 409.0 || m["size"] != float64(len(r.Body)) || m["streaming"] != true {
		t.Fatalf("answer %d, record %v", r.Status, m)
	}
}

func TestTheAccessLogWritesARecordAfterAPanicWithPanickedAndThe500(t *testing.T) {
	srv, lb := startJSON(t, bitetest.NewClock(), func(app *bites.App) {
		app.Use(middleware.RequestID())
		app.Public().Get("/boom", func(context.Context, Empty) (Empty, error) { panic("boom") })
	})
	r := srv.Do(bitetestWith("/boom", "X-Request-ID", "req-9"))
	m := waitRecords(t, srv, lb, 1)[0]
	if r.Status != 500 || m["status"] != 500.0 || m["panicked"] != true || m["request_id"] != "req-9" || m["size"] != float64(len(r.Body)) {
		t.Fatalf("answer %d, record %v", r.Status, m)
	}
}

func TestTheAccessLogSizeIsTheCompressedSizeWhenGzipCompressedTheAnswer(t *testing.T) {
	big := strings.Repeat("abcdefgh", 1024)
	srv, lb := startJSON(t, bitetest.NewClock(), func(app *bites.App) {
		app.Public().Get("/big", func(context.Context, Empty) (bites.Text, error) { return bites.Text{Body: big}, nil })
	}, func(o *bites.Options) {
		o.Compression = &bites.Compression{}
		o.Observers = []bites.Observer{observe.AccessLog()}
	})
	r := srv.Do(bitetestWith("/big", "Accept-Encoding", "gzip"))
	if r.Get("Content-Encoding") != "gzip" {
		t.Fatalf("not compressed: %v", r.Header)
	}
	zr, err := gzip.NewReader(bytes.NewReader(r.Body))
	if err != nil {
		t.Fatal(err)
	}
	if plain, _ := io.ReadAll(zr); string(plain) != big {
		t.Fatal("the compressed body is not the answer")
	}
	m := waitRecords(t, srv, lb, 1)[0]
	if m["size"] != float64(len(r.Body)) || len(r.Body) >= len(big) {
		t.Fatalf("size %v, compressed %d, plain %d", m["size"], len(r.Body), len(big))
	}
}

func TestTheAccessLogSizeOfAProblemAMiddlewareReturnedIsTheBodySent(t *testing.T) {
	srv, lb := startJSON(t, bitetest.NewClock(), func(app *bites.App) {
		app.Use(bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
			return bites.Response{}, bites.Unauthorized("a token is required")
		}))
		app.Public().Get("/users/{id}", getUser)
	})
	r := srv.Do(req("GET", "/users/1"))
	m := waitRecords(t, srv, lb, 1)[0]
	if r.Status != 401 || m["status"] != 401.0 || m["size"] != float64(len(r.Body)) || len(r.Body) == 0 {
		t.Fatalf("answer %d %q, record %v", r.Status, r.Body, m)
	}
}

func TestTheAccessLogMarksARequestWhoseClientLeftAsAbandoned(t *testing.T) {
	started := make(chan struct{})
	srv, lb := startJSON(t, bitetest.NewClock(), func(app *bites.App) {
		app.Public().Get("/slow", func(ctx context.Context, _ Empty) (Empty, error) {
			close(started)
			<-ctx.Done()
			return Empty{}, ctx.Err()
		})
	})
	c := srv.Conn("203.0.113.9:1")
	fmt.Fprint(c, "GET /slow HTTP/1.1\r\nHost: x\r\n\r\n")
	<-started
	c.Close()
	recs := waitRecords(t, srv, lb, 1)
	if recs[0]["abandoned"] != true || recs[0]["size"] != 0.0 {
		t.Fatalf("%v\n%s", recs, lb)
	}
	if strings.Contains(lb.String(), `"level":"ERROR"`) {
		t.Fatalf("an abandoned request was logged as an error: %s", lb)
	}
}

func TestTheAccessLogUsesTheLoggerAndLevelItWasGivenInsteadOfTheApps(t *testing.T) {
	own := &logBuf{}
	srv, appLog := startJSON(t, bitetest.NewClock(), func(app *bites.App) {
		app.Public().Get("/users/{id}", getUser)
	}, withObservers(observe.AccessLog(observe.AccessLogOptions{
		Logger: slog.New(slog.NewJSONHandler(own, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Level:  slog.LevelDebug,
	})))
	srv.Do(req("GET", "/users/1"))
	waitRecords(t, srv, own, 1)
	if !strings.Contains(own.String(), `"level":"DEBUG"`) {
		t.Fatalf("own logger: %s", own)
	}
	if n := len(accessRecords(t, appLog)); n != 0 {
		t.Fatalf("the app's logger got %d records", n)
	}
}

func TestTheAccessLogWritesNothingWhenItsLevelIsNotEnabled(t *testing.T) {
	srv, lb := startJSON(t, bitetest.NewClock(), func(app *bites.App) {
		app.Public().Get("/users/{id}", getUser)
	}, withObservers(observe.AccessLog(observe.AccessLogOptions{Level: slog.LevelDebug}))) // the app's handler is at Info
	if r := srv.Do(req("GET", "/users/1")); r.Status != 200 {
		t.Fatal(r.Status)
	}
	srv.Do(req("GET", "/users/2")) // the first request's End has run once the second is answered on a fresh connection
	time.Sleep(10 * time.Millisecond)
	if n := len(accessRecords(t, lb)); n != 0 {
		t.Fatalf("%d records", n)
	}
}

func TestTheAccessLogWritesTheTraceIdAndSpanIdOfARequestThatHasATrace(t *testing.T) {
	srv, lb := startJSON(t, bitetest.NewClock(), func(app *bites.App) {
		app.Public().Get("/users/{id}", getUser)
	}, func(o *bites.Options) {
		o.TraceContext = bites.TraceContext{On: true}
		o.Observers = []bites.Observer{observe.AccessLog()}
	})
	srv.Do(bitetestWith("/users/1", "traceparent", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"))
	m := waitRecords(t, srv, lb, 1)[0]
	span, _ := m["span_id"].(string)
	if m["trace_id"] != "4bf92f3577b34da6a3ce929d0e0e4736" || len(span) != 16 || span == "00f067aa0ba902b7" {
		t.Fatalf("%v", m)
	}
}

func TestTheAccessLogOfAFailedRequestCarriesTheApplicationsErrorAndADecodingErrorDoesNot(t *testing.T) {
	srv, lb := startJSON(t, bitetest.NewClock(), func(app *bites.App) {
		app.Public().Get("/fail", func(context.Context, Empty) (Empty, error) { return Empty{}, errors.New("the database is down") })
		app.Public().Get("/users/{id}", func(context.Context, struct {
			ID int64 `path:"id"`
		}) (Empty, error) {
			return Empty{}, nil
		})
	})
	srv.Do(bitetestWith("/fail", "X-Any", "1"))
	srv.Do(bitetestWith("/users/x", "X-Any", "1"))
	// A record is written when its request has really ended (ADR 0051), which is after the client
	// has its answer, so the two records may arrive in either order: each is found by its path.
	byPath := map[any]map[string]any{}
	for _, r := range waitRecords(t, srv, lb, 2) {
		byPath[r["path"]] = r
	}
	if r := byPath["/fail"]; r["status"] != 500.0 || r["error"] != "the database is down" {
		t.Errorf("a handler's error: %v", r)
	}
	if r := byPath["/users/x"]; r["status"] != 400.0 || r["error"] != nil {
		t.Errorf("a 400 the framework wrote has no error: %v", r)
	}
}

func TestTheAccessLogPathOptionReplacesThePathOfEveryRecordAndALogThatNeverSawTheSecretHasIt(t *testing.T) {
	hide := func(p string) string {
		if rest, ok := strings.CutPrefix(p, "/feed/"); ok && rest != "" {
			return "/feed/[secret]"
		}
		return p
	}
	srv, lb := startJSON(t, bitetest.NewClock(), func(app *bites.App) {
		app.Public().Get("/feed/{token}", func(_ context.Context, in struct {
			Token string `path:"token"`
		}) (string, error) {
			return "ics", nil
		})
		app.Public().Get("/users/{id}", getUser)
	}, withObservers(observe.AccessLog(observe.AccessLogOptions{Path: hide})))
	srv.Do(req("GET", "/feed/s3cr3t-token"))
	srv.Do(req("GET", "/users/7"))
	srv.Do(req("GET", "/feed/another-s3cr3t/missing")) // a 404 under the same prefix is logged hidden too
	// A record is written when its request has really ended, after the client has its answer, so
	// the records may arrive in any order: the paths are compared as a set.
	var got []string
	for _, r := range waitRecords(t, srv, lb, 3) {
		got = append(got, fmt.Sprint(r["path"]))
	}
	slices.Sort(got)
	if fmt.Sprint(got) != "[/feed/[secret] /feed/[secret] /users/7]" {
		t.Fatalf("paths logged: %v", got)
	}
	if strings.Contains(lb.String(), "s3cr3t") {
		t.Fatalf("a secret reached the log:\n%s", lb)
	}
}

func TestTheAccessLogPathOptionThatPanicsLogsAPlaceholderNeverTheRawPath(t *testing.T) {
	srv, lb := startJSON(t, bitetest.NewClock(), func(app *bites.App) {
		app.Public().Get("/feed/{token}", func(_ context.Context, in struct {
			Token string `path:"token"`
		}) (string, error) {
			return "ics", nil
		})
	}, withObservers(observe.AccessLog(observe.AccessLogOptions{Path: func(string) string { panic("redaction broke") }})))
	srv.Do(req("GET", "/feed/s3cr3t-token"))
	m := waitRecords(t, srv, lb, 1)[0]
	if m["path"] != "[path function panicked]" {
		t.Fatalf("path = %v", m["path"])
	}
	if strings.Contains(lb.String(), "s3cr3t") || !strings.Contains(lb.String(), "AccessLogOptions.Path panicked") {
		t.Fatalf("the secret leaked or the failure was not logged:\n%s", lb)
	}
}

func TestASkippedRouteIsNotLoggedWhenItSucceedsOrTheClientErredAndIsLoggedWhenItFails(t *testing.T) {
	srv, lb := startJSON(t, bitetest.NewClock(), func(app *bites.App) {
		app.Public().Get("/ping", ok[Empty])
		app.Public().Get("/users/{id}", getUser)
		app.Public().Get("/fail", func(context.Context, Empty) (Empty, error) { return Empty{}, errors.New("the database is down") })
		app.Public().Get("/boom", func(context.Context, Empty) (Empty, error) { panic("boom") })
		app.Public().Get("/s", func(context.Context, Empty) (bites.Stream, error) {
			return bites.Stream{ContentType: "text/plain", Write: func(_ context.Context, w *bites.StreamWriter) error {
				w.WriteString("part")
				w.Flush()
				return errors.New("the feed broke")
			}}, nil
		})
		app.Public().Get("/kept", ok[Empty])
	}, withObservers(observe.AccessLog(observe.AccessLogOptions{Skip: []string{"/ping", "/users/{id}", "/fail", "/boom", "/s"}})))
	for _, target := range []string{"/ping", "/users/1", "/users/abc", "/fail", "/boom", "/kept", "/nope"} {
		srv.Do(req("GET", target))
	}
	conn := srv.Conn("203.0.113.9:4000") // the cut stream is no response to read
	conn.Write([]byte("GET /s HTTP/1.1\r\nHost: x\r\n\r\n"))
	io.ReadAll(conn)
	// The records may arrive in any order (a record is written after the client has its answer), so
	// they are compared as a set.
	var got []string
	for _, m := range waitRecords(t, srv, lb, 5) {
		got = append(got, fmt.Sprint(m["path"], " ", m["status"]))
	}
	slices.Sort(got)
	if want := "/boom 500, /fail 500, /kept 200, /nope 404, /s 200"; strings.Join(got, ", ") != want {
		t.Fatalf("logged %v, want %s", got, want)
	}
}

func TestSkipMatchesTheRoutePatternOfAStaticAMetricsAndAMountedSubtreeAsOutcomeRouteHasIt(t *testing.T) {
	m := observe.NewMetrics()
	srv, lb := startJSON(t, bitetest.NewClock(), func(app *bites.App) {
		app.Public().Group("/v1").Static("/assets", bites.Static{FS: fstest.MapFS{"a.txt": {Data: []byte("x")}}})
		observe.ServeMetrics(app.Public(), "/metrics", m)
		stdhttp.Handle(app.Public().Group("/debug"), "/pprof/", http.NotFoundHandler())
		app.Public().Get("/kept", ok[Empty])
	}, withObservers(m, observe.AccessLog(observe.AccessLogOptions{Skip: []string{"/v1/assets/{path...}", "/metrics", "/debug/pprof/"}})))
	// A file Static does not have is its 404 on a matched route: the client's mistake, skipped too.
	for _, target := range []string{"/v1/assets/a.txt", "/v1/assets/missing.txt", "/metrics", "/debug/pprof/heap", "/kept"} {
		if r := srv.Do(req("GET", target)); r.Status >= 500 {
			t.Fatalf("%s: %d", target, r.Status)
		}
	}
	if recs := waitRecords(t, srv, lb, 1); recs[0]["path"] != "/kept" {
		t.Fatalf("%v", recs)
	}
}

func TestTheAccessLogAddsEachHeaderItWasGivenAsHeaderDotItsLowerCaseNameAndNothingForOneAbsent(t *testing.T) {
	srv, lb := startJSON(t, bitetest.NewClock(), func(app *bites.App) {
		app.Public().Get("/users/{id}", getUser)
	}, withObservers(observe.AccessLog(observe.AccessLogOptions{Headers: []string{"User-Agent", "X-Tenant", "Accept-Language"}})))
	srv.Do(bitetestWith("/users/1", "user-agent", "curl/8.5", "X-Tenant", "acme"))
	m := waitRecords(t, srv, lb, 1)[0]
	if m["header.user-agent"] != "curl/8.5" || m["header.x-tenant"] != "acme" || m["status"] != 200.0 {
		t.Fatalf("%v", m)
	}
	if v, ok := m["header.accept-language"]; ok {
		t.Fatalf("an absent header was logged as %v", v)
	}
}

// typedNil is an error whose Error needs its receiver: a nil *typedNil returned as an error is not
// a nil error, and its Error panics.
type typedNil struct{ text string }

func (e *typedNil) Error() string { return e.text }

func TestAHandlersTypedNilErrorStillWritesTheAccessLine(t *testing.T) {
	srv, lb := startLogged(t, func(app *bites.App) {
		app.Public().Get("/nil", func(context.Context, Empty) (Empty, error) {
			var e *typedNil
			return Empty{}, e
		})
	}, func(o *bites.Options) { o.Observers = []bites.Observer{observe.AccessLog()} })
	if r := srv.Do(req("GET", "/nil")); r.Status != 500 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	srv.WaitEnded()
	if got := lb.String(); !strings.Contains(got, `msg=request`) || !strings.Contains(got, `error="error text unavailable: *observe_test.typedNil panicked in Error"`) {
		t.Fatalf("no access line naming the error's type:\n%s", got)
	}
}
