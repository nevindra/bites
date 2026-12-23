package observe_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/observe"
)

// metricsApp serves an app observed by m, with the metrics at /metrics.
func metricsApp(t *testing.T, m *observe.Metrics, register func(*bites.App, *bitetest.Clock)) (*bitetest.Client, *bitetest.Clock) {
	t.Helper()
	clk := bitetest.NewClock()
	app := bites.New(bites.Options{Clock: clk, Observers: []bites.Observer{m}})

	observe.ServeMetrics(app.Public(), "/metrics", m)
	register(app, clk)
	return bitetest.New(t, app), clk
}

// scrape reads the metrics once the requests before it have ended.
func scrape(t *testing.T, srv *bitetest.Client, want string) string {
	t.Helper()
	var text string
	waitFor(t, "the metrics to show "+want, func() bool {
		r := srv.Do(req("GET", "/metrics"))
		if r.Status != 200 || r.Get("Content-Type") != observe.MetricsContentType {
			t.Fatalf("%d %v", r.Status, r.Header)
		}
		text = r.Text()
		return strings.Contains(text, want)
	})
	return text
}

func TestMetricsWriteAHistogramAndByteCountersPerMethodRouteAndCode(t *testing.T) {
	m := observe.NewMetrics(observe.MetricsOptions{Buckets: []time.Duration{100 * time.Millisecond, time.Second}})
	srv, _ := metricsApp(t, m, func(app *bites.App, clk *bitetest.Clock) {
		app.Public().Post("/users/{id}", func(ctx context.Context, in struct {
			ID   int64 `path:"id"`
			Body struct{ Name string }
		}) (User, error) {
			clk.Advance(250 * time.Millisecond)
			return User{ID: in.ID, Name: in.Body.Name}, nil
		})
	})
	body := `{"name":"ada"}`
	r := srv.Do(jsonReq("POST", "/users/7", body))
	text := scrape(t, srv, `http_server_request_duration_seconds_count{method="POST"`)
	lines := []string{
		`http_server_request_duration_seconds_bucket{method="POST",route="/users/{id}",code="200",le="0.1"} 0`,
		`http_server_request_duration_seconds_bucket{method="POST",route="/users/{id}",code="200",le="1"} 1`,
		`http_server_request_duration_seconds_bucket{method="POST",route="/users/{id}",code="200",le="+Inf"} 1`,
		`http_server_request_duration_seconds_sum{method="POST",route="/users/{id}",code="200"} 0.25`,
		`http_server_request_duration_seconds_count{method="POST",route="/users/{id}",code="200"} 1`,
		fmt.Sprintf(`http_server_request_body_bytes_total{method="POST",route="/users/{id}",code="200"} %d`, len(body)),
		fmt.Sprintf(`http_server_response_body_bytes_total{method="POST",route="/users/{id}",code="200"} %d`, len(r.Body)),
		`http_server_abandoned_requests_total{method="POST",route="/users/{id}"} 0`,
		"# TYPE http_server_request_duration_seconds histogram",
		"# TYPE http_server_requests_active gauge",
		"bites_metrics_dropped_total 0",
	}
	for _, l := range lines {
		if !strings.Contains(text, l+"\n") {
			t.Errorf("missing %s\n%s", l, text)
		}
	}
}

func TestA404AnyPathAndAnUnknownMethodLandInOneSeriesWhateverAHostileClientSends(t *testing.T) {
	m := observe.NewMetrics()
	srv, _ := metricsApp(t, m, func(app *bites.App, _ *bitetest.Clock) { app.Public().Get("/users/{id}", getUser) })
	for i := range 200 {
		srv.Do(req("GET", fmt.Sprintf("/probe/%d/wp-login.php", i)))
		srv.Do(req(fmt.Sprintf("X%d", i), "/users/1"))
	}
	// A request is counted after its client has the answer, so each kind is waited for: the last 404
	// may be counted after the last 405.
	scrape(t, srv, `http_server_request_duration_seconds_count{method="GET",route="",code="404"} 200`)
	text := scrape(t, srv, `http_server_request_duration_seconds_count{method="OTHER",route="",code="405"} 200`)
	if !strings.Contains(text, `http_server_request_duration_seconds_count{method="GET",route="",code="404"} 200`) {
		t.Fatalf("%s", text)
	}
	if n := strings.Count(text, "_count{"); n > 4 {
		t.Fatalf("%d series for two kinds of hostile request:\n%s", n, text)
	}
	if strings.Contains(text, "wp-login") || strings.Contains(text, "X1") {
		t.Fatalf("client bytes reached a label:\n%s", text)
	}
}

func TestMaxSeriesBoundsTheSeriesAndCountsWhatItDropped(t *testing.T) {
	m := observe.NewMetrics(observe.MetricsOptions{MaxSeries: 2})
	srv, _ := metricsApp(t, m, func(app *bites.App, _ *bitetest.Clock) {
		app.Public().Get("/a", ok[Empty])
		app.Public().Get("/b", ok[Empty])
		app.Public().Get("/c", ok[Empty])
	})
	// A series is added at the request's End, which runs after its answer is read, so each
	// request is let end before the next: otherwise /c could end before /a and take its place.
	for _, p := range []string{"/a", "/b", "/c", "/c"} {
		srv.Do(req("GET", p))
		srv.WaitEnded()
	}
	// /c twice is dropped; the scrape, a third label set too, is dropped only at its own End.
	text := srv.Do(req("GET", "/metrics")).Text()
	var dropped int
	fmt.Sscanf(text[strings.LastIndex(text, "bites_metrics_dropped_total "):], "bites_metrics_dropped_total %d", &dropped)
	if dropped != 2 || strings.Count(text, "_count{") != 2 || !strings.Contains(text, `route="/a"`) || !strings.Contains(text, `route="/b"`) || strings.Contains(text, `route="/c"`) {
		t.Fatalf("dropped %d, want 2, with the series of /a and /b only:\n%s", dropped, text)
	}
}

func TestAnAbandonedRequestIsCountedAsAbandonedAndNotInTheHistogram(t *testing.T) {
	m := observe.NewMetrics()
	started := make(chan struct{})
	srv, _ := metricsApp(t, m, func(app *bites.App, _ *bitetest.Clock) {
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
	text := scrape(t, srv, `http_server_abandoned_requests_total{method="GET",route="/slow"} 1`)
	if strings.Contains(text, `_count{method="GET",route="/slow"`) {
		t.Fatalf("%s", text)
	}
}

func TestTheActiveGaugeCountsARequestWhileItRuns(t *testing.T) {
	m := observe.NewMetrics()
	release := make(chan struct{})
	srv, _ := metricsApp(t, m, func(app *bites.App, _ *bitetest.Clock) {
		app.Public().Get("/wait", func(context.Context, Empty) (Empty, error) { <-release; return Empty{}, nil })
	})
	done := make(chan struct{})
	go func() { srv.Do(req("GET", "/wait")); close(done) }()
	scrape(t, srv, "http_server_requests_active 2\n") // the waiting request and the scrape itself
	close(release)
	<-done
	scrape(t, srv, "http_server_requests_active 1\n")
}

func TestALabelValueIsEscapedAsTheTextFormatRequires(t *testing.T) {
	m := observe.NewMetrics()
	srv, _ := metricsApp(t, m, func(app *bites.App, _ *bitetest.Clock) {
		app.Public().Get(`/a"b\c`, ok[Empty])
	})
	srv.Do(req("GET", `/a"b\c`))
	scrape(t, srv, `route="/a\"b\\c"`)
}

func TestWriteToWritesTheSameTextTheRouteServes(t *testing.T) {
	m := observe.NewMetrics()
	var b strings.Builder
	n, err := m.WriteTo(&b)
	if err != nil || int(n) != b.Len() || !strings.Contains(b.String(), "http_server_requests_active 0\n") {
		t.Fatalf("%d %v %q", n, err, b.String())
	}
}

func TestAnAbandonedRequestIsNotInTheDurationHistogram(t *testing.T) {
	m := observe.NewMetrics()
	started := make(chan struct{})
	srv, _ := metricsApp(t, m, func(app *bites.App, _ *bitetest.Clock) {
		app.Public().Get("/slow", func(ctx context.Context, _ Empty) (Empty, error) {
			close(started)
			<-ctx.Done()
			return Empty{}, nil // an answer, after the client has left
		})
	})
	c := srv.Conn("203.0.113.9:1")
	fmt.Fprint(c, "GET /slow HTTP/1.1\r\nHost: x\r\n\r\n")
	<-started
	c.Close()
	text := scrape(t, srv, `http_server_abandoned_requests_total{method="GET",route="/slow"} 1`)
	if strings.Contains(text, `_count{method="GET",route="/slow"`) {
		t.Fatalf("an abandoned request is in the histogram:\n%s", text)
	}
}

func TestMaxSeriesCountsRequestSeriesAndSocketsTogether(t *testing.T) {
	m := observe.NewMetrics(observe.MetricsOptions{MaxSeries: 2})
	srv, _ := metricsApp(t, m, func(app *bites.App, _ *bitetest.Clock) {
		app.Public().Get("/a", ok[Empty])
		app.Public().Get("/b", ok[Empty])
	})
	srv.Do(req("GET", "/a"))
	srv.WaitEnded()
	m.SocketOpened("/one") // the second of two
	m.SocketOpened("/two") // past it
	srv.Do(req("GET", "/b"))
	srv.WaitEnded()
	var b strings.Builder
	m.WriteTo(&b)
	text := b.String()
	if !strings.Contains(text, `route="/a"`) || !strings.Contains(text, `route="/one"`) || strings.Contains(text, `route="/two"`) || strings.Contains(text, `route="/b"`) || !strings.Contains(text, "bites_metrics_dropped_total 2\n") {
		t.Fatalf("want /a and the socket /one kept, /two and /b dropped:\n%s", text)
	}

	// The other way round: the sockets take the room first.
	m = observe.NewMetrics(observe.MetricsOptions{MaxSeries: 1})
	m.SocketOpened("/one")
	srv, _ = metricsApp(t, m, func(app *bites.App, _ *bitetest.Clock) { app.Public().Get("/a", ok[Empty]) })
	srv.Do(req("GET", "/a"))
	srv.WaitEnded()
	b.Reset()
	m.WriteTo(&b)
	if text := b.String(); strings.Contains(text, `route="/a"`) || !strings.Contains(text, "bites_metrics_dropped_total 1\n") {
		t.Fatalf("want /a dropped:\n%s", text)
	}
}
