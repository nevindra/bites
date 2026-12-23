package bitetest_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
)

// recordingTB records what Listen and New report: a Fatalf ends the calling goroutine, as
// testing's does, and the log is kept.
type recordingTB struct {
	testing.TB
	mu    sync.Mutex
	fatal string
	logs  strings.Builder
}

func (r *recordingTB) Helper() {}

func (r *recordingTB) Fatalf(format string, args ...any) {
	r.fatal = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

func (r *recordingTB) Log(args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	fmt.Fprintln(&r.logs, args...)
}

// fails runs f, which is meant to end in a Fatalf, and returns its message.
func (r *recordingTB) fails(f func(testing.TB)) string {
	done := make(chan struct{})
	go func() {
		defer close(done)
		f(r)
	}()
	<-done
	return r.fatal
}

func fetch(t *testing.T, c *http.Client, url string) (int, string) {
	t.Helper()
	r, err := c.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	b, err := io.ReadAll(r.Body)
	if err != nil {
		t.Fatal(err)
	}
	return r.StatusCode, string(b)
}

type visit struct {
	Seen bites.Opt[string] `cookie:"seen"`
}

func visitApp(o ...bites.Options) *bites.App {
	app := bites.New(o...)
	app.Public().Get("/visit", func(_ context.Context, in visit) (bites.Text, error) {
		return bites.Text{Body: in.Seen.Or("first"), Cookies: []bites.SetCookie{{Name: "seen", Value: "again"}}}, nil
	})
	return app
}

func TestListenServesTheAppAtALoopbackURLThatAnHTTPClientAndItsCookieJarUse(t *testing.T) {
	url := bitetest.Listen(t, visitApp())
	if !strings.HasPrefix(url, "http://127.0.0.1:") || strings.HasSuffix(url, "/") {
		t.Fatalf("URL %q", url)
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	hc := &http.Client{Jar: jar}
	for _, want := range []string{"first", "again"} {
		if status, body := fetch(t, hc, url+"/visit"); status != 200 || body != want {
			t.Errorf("%d %q, want 200 %q", status, body, want)
		}
	}
}

func TestListenServesAnAppWhoseHostsNameTheLoopbackAddress(t *testing.T) {
	url := bitetest.Listen(t, visitApp(bites.Options{Hosts: []string{"127.0.0.1"}}))
	if status, body := fetch(t, http.DefaultClient, url+"/visit"); status != 200 {
		t.Errorf("%d %q", status, body)
	}
}

// slowStart is a Component whose start-up check takes a while.
type slowStart struct{ started chan struct{} }

func (slowStart) ComponentName() string { return "slow" }

func (s slowStart) Check(context.Context) error {
	time.Sleep(50 * time.Millisecond)
	close(s.started)
	return nil
}

func TestListenReturnsOnceTheComponentsHaveStarted(t *testing.T) {
	app := visitApp()
	s := slowStart{make(chan struct{})}
	app.Manage(s)
	url := bitetest.Listen(t, app)
	select {
	case <-s.started:
	default:
		t.Fatal("Listen returned before the Component had started")
	}
	if status, body := fetch(t, http.DefaultClient, url+"/visit"); status != 200 {
		t.Errorf("%d %q", status, body)
	}
}

func TestListenFailsWithEveryMistakeOfTheApp(t *testing.T) {
	app := bites.New()
	h := func(context.Context, struct{ Nowhere int }) (bites.NoContent, error) { return bites.NoContent{}, nil }
	app.Public().Get("/a", h)
	app.Public().Get("/b", h)
	got := (&recordingTB{TB: t}).fails(func(tb testing.TB) { bitetest.Listen(tb, app) })
	for _, want := range []string{"bitetest.Listen: the app did not start", "GET /a", "GET /b"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q does not hold %q", got, want)
		}
	}
}

func TestListenSendsTheAppsLogToTheTest(t *testing.T) {
	app := bites.New()
	app.Public().Get("/boom", func(context.Context, struct{}) (bites.NoContent, error) {
		return bites.NoContent{}, errors.New("the disk is full")
	})
	rec := &recordingTB{TB: t}
	t.Run("served", func(t *testing.T) {
		rec.TB = t
		url := bitetest.Listen(rec, app)
		fetch(t, http.DefaultClient, url+"/boom")
	})
	if !strings.Contains(rec.logs.String(), "the disk is full") {
		t.Errorf("log: %q", rec.logs.String())
	}
}

func TestListenRefusesAnAppOnAClockARealSocketCannotUse(t *testing.T) {
	got := (&recordingTB{TB: t}).fails(func(tb testing.TB) {
		bitetest.Listen(tb, visitApp(bites.Options{Clock: bitetest.NewClock()}))
	})
	for _, want := range []string{"bitetest.Listen", "Options.Clock", "bitetest.New"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q does not name %q", got, want)
		}
	}
}

func TestListenAndNewShareOneAppInEitherOrderAndOnlyTheFirstOfThemStopsIt(t *testing.T) {
	for _, listenFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("listen first %v", listenFirst), func(t *testing.T) {
			app := visitApp()
			var url string
			var c *bitetest.Client
			if listenFirst {
				url = bitetest.Listen(t, app)
				c = bitetest.New(t, app)
			} else {
				c = bitetest.New(t, app)
				url = bitetest.Listen(t, app)
			}
			for range 2 {
				t.Run("a second server of the same app", func(t *testing.T) {
					bitetest.New(t, app).Get("/visit").Expect(200)
					fetch(t, http.DefaultClient, bitetest.Listen(t, app)+"/visit")
				})
			}
			c.Get("/visit").Expect(200)
			if status, body := fetch(t, http.DefaultClient, url+"/visit"); status != 200 {
				t.Errorf("%d %q", status, body)
			}
		})
	}
}

func TestAnAppThatHasStoppedIsNotServedAgainAndTheFailureSaysToBuildANewOne(t *testing.T) {
	app := visitApp()
	t.Run("served", func(t *testing.T) { bitetest.Listen(t, app) })
	for name, f := range map[string]func(testing.TB){
		"bitetest.Listen": func(tb testing.TB) { bitetest.Listen(tb, app) },
		"bitetest.New":    func(tb testing.TB) { bitetest.New(tb, app) },
	} {
		got := (&recordingTB{TB: t}).fails(f)
		if !strings.Contains(got, name+": the app has already stopped") || !strings.Contains(got, "build a new App") {
			t.Errorf("%s: %q", name, got)
		}
	}
}

func TestListenServesEachParallelTestOnAPortOfItsOwn(t *testing.T) {
	for i := range 8 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			url := bitetest.Listen(t, visitApp())
			if status, body := fetch(t, http.DefaultClient, url+"/visit"); status != 200 {
				t.Errorf("%d %q", status, body)
			}
		})
	}
}

// endsPromptly runs test as a subtest, whose end runs the cleanup of its Listen, and fails when
// that took anywhere near the grace of a shutdown or left a goroutine running.
func endsPromptly(t *testing.T, test func(t *testing.T)) {
	t.Helper()
	before := runtime.NumGoroutine()
	began := time.Now()
	t.Run("served", test)
	if d := time.Since(began); d > 5*time.Second {
		t.Errorf("the test took %v to end", d)
	}
	for deadline := time.Now().Add(5 * time.Second); runtime.NumGoroutine() > before; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			buf := make([]byte, 1<<20)
			t.Fatalf("%d goroutines, %d before:\n%s", runtime.NumGoroutine(), before, buf[:runtime.Stack(buf, true)])
		}
	}
}

func TestTheEndOfTheTestDoesNotWaitForAKeepAliveConnectionAnEventStreamOrAWebSocket(t *testing.T) {
	t.Run("keep-alive", func(t *testing.T) {
		endsPromptly(t, func(t *testing.T) {
			url := bitetest.Listen(t, visitApp())
			fetch(t, &http.Client{Transport: &http.Transport{}}, url+"/visit")
		})
	})
	t.Run("event stream", func(t *testing.T) {
		app := bites.New()
		app.Public().Get("/events", func(context.Context, struct{}) (bites.Events[string], error) {
			return bites.Events[string]{Run: func(ctx context.Context, e bites.EventSender[string]) error {
				if err := e.Send("ready"); err != nil {
					return err
				}
				<-ctx.Done()
				return nil
			}}, nil
		})
		endsPromptly(t, func(t *testing.T) {
			url := bitetest.Listen(t, app)
			r, err := (&http.Client{Transport: &http.Transport{}}).Get(url + "/events")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { r.Body.Close() })
			if line, err := bufio.NewReader(r.Body).ReadString('\n'); err != nil || !strings.Contains(line, "ready") {
				t.Fatalf("%q %v", line, err)
			}
		})
	})
	t.Run("WebSocket", func(t *testing.T) {
		app := bites.New()
		app.Public().WebSocket("/ws", func(context.Context, struct{}, *bites.Socket[out]) (bites.Inbox[msg], error) {
			return bites.Inbox[msg]{OnMessage: func(context.Context, msg) error { return nil }}, nil
		})
		endsPromptly(t, func(t *testing.T) {
			addr := strings.TrimPrefix(bitetest.Listen(t, app), "http://")
			conn, err := net.Dial("tcp", addr)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { conn.Close() })
			fmt.Fprintf(conn, "GET /ws HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n", addr)
			if line, err := bufio.NewReader(conn).ReadString('\n'); err != nil || !strings.Contains(line, "101") {
				t.Fatalf("%q %v", line, err)
			}
		})
	})
}
