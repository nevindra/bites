package stdhttp_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/stdhttp"
)

func start(t *testing.T, register func(*bites.App)) *bitetest.Client {
	t.Helper()
	app := bites.New(bites.Options{Clock: bitetest.NewClock(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

	register(app)
	return bitetest.New(t, app)
}

func TestAMountedHandlerSeesTheMethodPathQueryHeadersHostRemoteAndBody(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		fmt.Fprintf(w, "%s %s q=%s raw=%s uri=%s host=%s remote=%s x=%v len=%d body=%s ctx=%v proto=%s",
			r.Method, r.URL.Path, r.URL.Query().Get("a"), r.URL.EscapedPath(), r.RequestURI, r.Host, r.RemoteAddr,
			r.Header["X-Tag"], r.ContentLength, b, r.Context().Err(), r.Proto)
	})
	srv := start(t, func(app *bites.App) { stdhttp.Handle(app.Public(), "/mnt/", h) })
	resp := srv.Do(bitetest.Request{Method: "POST", Target: "/mnt/a%20b/c?a=1&b=2", Body: []byte("hello"),
		Header: map[string][]string{"x-tag": {"one"}}})
	want := "POST /mnt/a b/c q=1 raw=/mnt/a%20b/c uri=/mnt/a%20b/c?a=1&b=2 host=test remote=203.0.113.9:4000 x=[one] len=5 body=hello ctx=<nil> proto=HTTP/1.1"
	if resp.Status != 200 || resp.Text() != want {
		t.Fatalf("%d %q\nwant %q", resp.Status, resp.Text(), want)
	}
	if ct := resp.Get("content-type"); !strings.HasPrefix(ct, "text/plain") {
		t.Fatalf("the sniffed content type is %q", ct)
	}
	if resp.Get("content-length") == "" {
		t.Fatalf("a buffered answer carries a Content-Length: %v", resp.Header)
	}
	if got := srv.Do(bitetest.Request{Method: "GET", Target: "/mnt/x"}).Text(); !strings.HasPrefix(got, "GET /mnt/x ") {
		t.Fatalf("GET: %q", got)
	}
	if got := srv.Do(bitetest.Request{Method: "TRACE", Target: "/mnt/x"}); got.Status != 405 {
		t.Fatalf("TRACE answered %d", got.Status)
	}
}

func TestTheStatusesAHandlerChoosesAreKeptWhateverTheirBody(t *testing.T) {
	h := http.NewServeMux()
	h.HandleFunc("/s/nf", func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })
	h.HandleFunc("/s/nc", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
	h.HandleFunc("/s/nm", func(w http.ResponseWriter, r *http.Request) { w.Header().Set("ETag", `"v1"`); w.WriteHeader(304) })
	h.HandleFunc("/s/rd", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/elsewhere", http.StatusFound) })
	h.HandleFunc("/s/ck", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "a", Value: "1"})
		w.Header().Add("X-Many", "1")
		w.Header().Add("X-Many", "2")
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{}`))
	})
	h.HandleFunc("/s/none", func(w http.ResponseWriter, r *http.Request) {})
	h.HandleFunc("/s/body204", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(204)
		if _, err := w.Write([]byte("x")); err != http.ErrBodyNotAllowed {
			t.Errorf("write on a 204: %v", err)
		}
	})
	srv := start(t, func(app *bites.App) { stdhttp.Handle(app.Public(), "/s/", h) })
	for _, tc := range []struct {
		path   string
		status int
		check  func(*bitetest.Response) bool
	}{
		{"/s/nf", 404, func(r *bitetest.Response) bool { return strings.Contains(r.Text(), "404 page not found") }},
		{"/s/nc", 204, func(r *bitetest.Response) bool { return len(r.Body) == 0 }},
		{"/s/nm", 304, func(r *bitetest.Response) bool { return r.Get("etag") == `"v1"` }},
		{"/s/rd", 302, func(r *bitetest.Response) bool { return r.Get("location") == "/elsewhere" }},
		{"/s/ck", 200, func(r *bitetest.Response) bool {
			return r.Get("set-cookie") == "a=1" && len(r.Header["x-many"]) == 2 && r.Get("content-type") == "application/json" && r.Text() == "{}"
		}},
		{"/s/none", 200, func(r *bitetest.Response) bool { return len(r.Body) == 0 }},
		{"/s/body204", 204, func(r *bitetest.Response) bool { return len(r.Body) == 0 }},
	} {
		r := srv.Do(bitetest.Request{Method: "GET", Target: tc.path})
		if r.Status != tc.status || !tc.check(r) {
			t.Errorf("%s: %d %v %q", tc.path, r.Status, r.Header, r.Body)
		}
	}
}

func TestAHandlerThatFlushesStreamsChunkedAndTheClientSeesEachChunkBeforeTheNext(t *testing.T) {
	step := make(chan struct{})
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl := w.(http.Flusher)
		for i := range 3 {
			fmt.Fprintf(w, "data: %d\n\n", i)
			fl.Flush()
			<-step
		}
	})
	srv := start(t, func(app *bites.App) { stdhttp.Handle(app.Public(), "/live", h) })
	c := srv.Conn("203.0.113.9:4000")
	defer c.Close()
	c.Write([]byte("GET /live HTTP/1.1\r\nHost: t\r\n\r\n"))
	buf := make([]byte, 4096)
	read := func() string {
		c.SetReadDeadline(time.Time{})
		n, err := c.Read(buf)
		if err != nil {
			t.Fatal(err)
		}
		return string(buf[:n])
	}
	head := read()
	for !strings.Contains(head, "data: 0") {
		head += read()
	}
	if !strings.Contains(head, "Transfer-Encoding: chunked") || !strings.Contains(strings.ToLower(head), "content-type: text/event-stream") {
		t.Fatalf("the head: %q", head)
	}
	step <- struct{}{}
	if got := read(); !strings.Contains(got, "data: 1") {
		t.Fatalf("second chunk: %q", got)
	}
	step <- struct{}{}
	if got := read(); !strings.Contains(got, "data: 2") {
		t.Fatalf("third chunk: %q", got)
	}
	step <- struct{}{}
	rest := ""
	for !strings.HasSuffix(rest, "0\r\n\r\n") {
		rest += read()
	}
}

func TestABodyOver32KiBIsStreamedAndArrivesWhole(t *testing.T) {
	payload := strings.Repeat("0123456789abcdef", 16<<10) // 256 KiB
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		for i := 0; i < len(payload); i += 5000 {
			w.Write([]byte(payload[i:min(i+5000, len(payload))]))
		}
	})
	srv := start(t, func(app *bites.App) { stdhttp.Handle(app.Public(), "/big", h) })
	r := srv.Do(bitetest.Request{Method: "GET", Target: "/big"})
	if r.Status != 200 || r.Text() != payload {
		t.Fatalf("%d, %d bytes of %d", r.Status, len(r.Body), len(payload))
	}
}

func TestAHEADRequestGetsTheHeadOfTheGETAnswerWithTheLengthTheGETHas(t *testing.T) {
	for _, tc := range []struct {
		name  string
		serve func(w http.ResponseWriter)
		want  string // the Content-Length of the HEAD, "" for none
	}{
		{"a body the handler finished", func(w http.ResponseWriter) { w.Write([]byte("hello")); w.Write([]byte(" world")) }, "11"},
		{"a body it flushed has no length yet", func(w http.ResponseWriter) {
			w.Write([]byte("hello"))
			w.(http.Flusher).Flush()
			w.Write([]byte(" world"))
		}, ""},
		{"a body of exactly 32 KiB", func(w http.ResponseWriter) { w.Write(make([]byte, 32<<10)) }, "32768"},
		{"a body one byte over 32 KiB", func(w http.ResponseWriter) { w.Write(make([]byte, 32<<10+1)) }, ""},
		{"a length it set and nothing written", func(w http.ResponseWriter) { w.Header().Set("Content-Length", "5000") }, "5000"},
		{"a length of zero it set", func(w http.ResponseWriter) { w.Header().Set("Content-Length", "0") }, "0"},
		{"a length it set, then a flush", func(w http.ResponseWriter) {
			w.Header().Set("Content-Length", "5000")
			w.(http.Flusher).Flush()
		}, "5000"},
		{"a length it set on another status", func(w http.ResponseWriter) {
			w.Header().Set("Content-Length", "12")
			w.WriteHeader(404)
		}, "12"},
		{"a length that is not one", func(w http.ResponseWriter) { w.Header().Set("Content-Length", "-3") }, ""},
		{"nothing written and no length set", func(w http.ResponseWriter) {}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Seen", r.Method)
				tc.serve(w)
			})
			srv := start(t, func(app *bites.App) { stdhttp.Handle(app.Public(), "/h", h) })
			r := srv.Do(bitetest.Request{Method: "HEAD", Target: "/h"})
			if (r.Status != 200 && r.Status != 404) || r.Get("x-seen") != "HEAD" || len(r.Body) != 0 || r.Get("content-length") != tc.want {
				t.Fatalf("%d %v %q", r.Status, r.Header, r.Body)
			}
		})
	}
}

func TestHEADOnAMountedFileServerAnswersTheContentLengthOfTheFile(t *testing.T) {
	h := http.StripPrefix("/files", http.FileServer(http.Dir("testdata")))
	srv := start(t, func(app *bites.App) { stdhttp.Handle(app.Public(), "/files/", h) })
	get := srv.Do(bitetest.Request{Method: "GET", Target: "/files/hello.txt"})
	head := srv.Do(bitetest.Request{Method: "HEAD", Target: "/files/hello.txt"})
	if head.Status != 200 || len(head.Body) != 0 || head.Get("content-length") == "" || head.Get("content-length") != get.Get("content-length") ||
		head.Get("content-type") != get.Get("content-type") || head.Get("last-modified") != get.Get("last-modified") {
		t.Fatalf("HEAD %d %v\nGET %v", head.Status, head.Header, get.Header)
	}
}

func TestAHEADIsAnsweredAtTheFirstFlushAndHoldsNothingOfAnEndlessBody(t *testing.T) {
	for _, flush := range []bool{true, false} {
		ended := make(chan struct{})
		h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer close(ended)
			block := make([]byte, 1<<20)
			for { // only a failed write ends it
				if _, err := w.Write(block); err != nil {
					break
				}
				if flush {
					w.(http.Flusher).Flush()
				}
			}
			<-r.Context().Done() // the answer is over, and so is the request
		})
		srv := start(t, func(app *bites.App) { stdhttp.Handle(app.Public(), "/export", h) })
		c := srv.Conn("203.0.113.9:4000")
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		c.Write([]byte("HEAD /export HTTP/1.1\r\nHost: t\r\n\r\nHEAD /none HTTP/1.1\r\nHost: t\r\nConnection: close\r\n\r\n"))
		all, _ := io.ReadAll(c)
		runtime.ReadMemStats(&after)
		c.Close()
		if s := string(all); !strings.HasPrefix(s, "HTTP/1.1 200 ") || strings.Count(s, "HTTP/1.1 ") != 2 || !strings.Contains(s, "HTTP/1.1 404 ") {
			t.Fatalf("flush %v: the HEAD and the request behind it are answered: %q", flush, s)
		}
		<-ended
		if grew := after.TotalAlloc - before.TotalAlloc; grew > 4<<20 {
			t.Fatalf("flush %v: %d bytes were allocated for a HEAD", flush, grew)
		}
	}
}

func TestAPanicBeforeTheFirstFlushIsA500AndAfterItTheConnectionIsCut(t *testing.T) {
	h := http.NewServeMux()
	h.HandleFunc("/p/early", func(w http.ResponseWriter, r *http.Request) { panic("boom") })
	h.HandleFunc("/p/late", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("partial"))
		w.(http.Flusher).Flush()
		panic("boom")
	})
	srv := start(t, func(app *bites.App) { stdhttp.Handle(app.Public(), "/p/", h) })
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/p/early"}); r.Status != 500 {
		t.Fatalf("early: %d", r.Status)
	}
	c := srv.Conn("203.0.113.9:4000")
	defer c.Close()
	c.Write([]byte("GET /p/late HTTP/1.1\r\nHost: t\r\n\r\n"))
	all, _ := io.ReadAll(c)
	if !strings.Contains(string(all), "partial") || strings.HasSuffix(string(all), "0\r\n\r\n") {
		t.Fatalf("a cut stream must not end cleanly: %q", all)
	}
}

// logged is start with the app's log kept.
func logged(t *testing.T, pattern string, h http.HandlerFunc) (*bitetest.Client, func() string) {
	t.Helper()
	var mu sync.Mutex
	var log strings.Builder
	app := bites.New(bites.Options{Clock: bitetest.NewClock(), Logger: slog.New(slog.NewTextHandler(writerFunc(func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return log.Write(p)
	}), &slog.HandlerOptions{Level: slog.LevelError}))})
	stdhttp.Handle(app.Public(), pattern, h)
	return bitetest.New(t, app), func() string {
		mu.Lock()
		defer mu.Unlock()
		return log.String()
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func panicsInHere(v any) { panic(v) }

func TestAPanicInAMountedHandlerLogsItsStackOnce(t *testing.T) {
	flush := func(w http.ResponseWriter) { w.(http.Flusher).Flush() }
	for _, tc := range []struct {
		name, method string
		serve        http.HandlerFunc
	}{
		{"before the first flush", "GET", func(w http.ResponseWriter, r *http.Request) { panicsInHere("boom") }},
		{"after it", "GET", func(w http.ResponseWriter, r *http.Request) { flush(w); panicsInHere("boom") }},
		{"in a HEAD", "HEAD", func(w http.ResponseWriter, r *http.Request) { panicsInHere("boom") }},
		{"in a HEAD that is answered", "HEAD", func(w http.ResponseWriter, r *http.Request) {
			flush(w)
			<-r.Context().Done()
			panicsInHere("boom")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, log := logged(t, "GET /p", tc.serve)
			c := srv.Conn("203.0.113.9:4000")
			c.Write([]byte(tc.method + " /p HTTP/1.1\r\nHost: t\r\nConnection: close\r\n\r\n"))
			io.ReadAll(c)
			c.Close()
			if got := log(); strings.Count(got, "boom") == 0 || strings.Count(got, "level=ERROR") != 1 || !strings.Contains(got, "panicsInHere") {
				t.Fatalf("want one line with the panic and the function it came from, got:\n%s", got)
			}
		})
	}
	t.Run("after the client left", func(t *testing.T) {
		for _, flushed := range []bool{true, false} {
			started := make(chan struct{})
			srv, log := logged(t, "GET /p", func(w http.ResponseWriter, r *http.Request) {
				if flushed {
					flush(w)
				}
				close(started)
				<-r.Context().Done()
				panicsInHere("boom")
			})
			c := srv.Conn("203.0.113.9:4000")
			c.Write([]byte("GET /p HTTP/1.1\r\nHost: t\r\n\r\n"))
			<-started
			c.Close()
			for end := time.Now().Add(5 * time.Second); log() == "" && time.Now().Before(end); {
				time.Sleep(time.Millisecond)
			}
			if got := log(); strings.Count(got, "level=ERROR") != 1 || !strings.Contains(got, "panicsInHere") {
				t.Fatalf("flushed %v: want one line with the stack, got:\n%s", flushed, got)
			}
		}
	})
}

func TestErrAbortHandlerCutsTheAnswerAndIsNotLoggedAsAnError(t *testing.T) {
	for _, tc := range []struct {
		name, method string
		serve        http.HandlerFunc
		want         string // how the answer starts
		cut          bool
	}{
		{"before anything is written", "GET", func(w http.ResponseWriter, r *http.Request) {}, "HTTP/1.1 500 ", true},
		{"before the first flush", "GET", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(203); w.Write([]byte("part")) }, "HTTP/1.1 203 ", true},
		{"after the first flush", "GET", func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte("part"))
			w.(http.Flusher).Flush()
		}, "HTTP/1.1 200 ", true},
		{"in a HEAD that wrote nothing", "HEAD", func(w http.ResponseWriter, r *http.Request) {}, "HTTP/1.1 500 ", false},
		{"in a HEAD that wrote its head", "HEAD", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(203) }, "HTTP/1.1 203 ", false},
		{"in a HEAD that flushed", "HEAD", func(w http.ResponseWriter, r *http.Request) { w.(http.Flusher).Flush() }, "HTTP/1.1 200 ", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, log := logged(t, "GET /p", func(w http.ResponseWriter, r *http.Request) {
				tc.serve(w, r)
				panic(http.ErrAbortHandler)
			})
			c := srv.Conn("203.0.113.9:4000")
			defer c.Close()
			c.Write([]byte(tc.method + " /p HTTP/1.1\r\nHost: t\r\n" + map[bool]string{false: "Connection: close\r\n"}[tc.cut] + "\r\n"))
			c.SetReadDeadline(time.Now().Add(5 * time.Second))
			all, err := io.ReadAll(c) // a cut answer ends the connection, which the request asked to keep
			got := string(all)
			if err != nil || !strings.HasPrefix(got, tc.want) || strings.HasSuffix(got, "0\r\n\r\n") {
				t.Fatalf("%q (%v), want %q, no clean end and the connection closed", got, err, tc.want)
			}
			if tc.cut && !strings.Contains(strings.ToLower(got), "transfer-encoding: chunked") {
				t.Fatalf("%q: nothing tells the client that the answer was cut", got)
			}
			if s := log(); s != "" {
				t.Fatalf("logged: %s", s)
			}
		})
	}
}

func TestAWriteAfterTheHandlerReturnedFailsInsteadOfBlocking(t *testing.T) {
	for _, flushed := range []bool{true, false} {
		const requests = 20
		returned := make(chan struct{})
		errs := make(chan error, 2*requests)
		h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte("x"))
			if flushed {
				w.(http.Flusher).Flush()
			}
			go func() {
				<-returned
				_, err := w.Write([]byte("late"))
				errs <- err
				errs <- http.NewResponseController(w).Flush()
			}()
		})
		srv := start(t, func(app *bites.App) { stdhttp.Handle(app.Public(), "GET /late", h) })
		for range requests {
			if r := srv.Get("/late").Expect(200); r.Text() != "x" {
				t.Fatalf("%q", r.Text())
			}
		}
		close(returned)
		for i := range 2 * requests {
			select {
			case err := <-errs:
				if err == nil {
					t.Fatalf("flushed %v: a write or a flush after the handler returned said it was sent", flushed)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("flushed %v: a late write is still blocked, after %d answers", flushed, i)
			}
		}
	}
}

func TestTheRequestContextIsCancelledWhenTheClientLeavesAndNoGoroutineIsLeftBehind(t *testing.T) {
	started := make(chan struct{})
	ended := make(chan error, 1)
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("x"))
		w.(http.Flusher).Flush()
		close(started)
		<-r.Context().Done()
		ended <- r.Context().Err()
	})
	before := runtime.NumGoroutine()
	srv := start(t, func(app *bites.App) { stdhttp.Handle(app.Public(), "/wait", h) })
	c := srv.Conn("203.0.113.9:4000")
	c.Write([]byte("GET /wait HTTP/1.1\r\nHost: t\r\n\r\n"))
	<-started
	c.Close()
	select {
	case err := <-ended:
		if err == nil {
			t.Fatal("no error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the handler's context was not cancelled")
	}
	srv.Close()
	deadline := time.Now().Add(5 * time.Second)
	for runtime.NumGoroutine() > before && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if n := runtime.NumGoroutine(); n > before {
		t.Fatalf("%d goroutines before, %d after", before, n)
	}
}

func TestAMiddlewareThatAnswersInsteadOfAStreamLeavesNoHandlerBlocked(t *testing.T) {
	released := make(chan struct{})
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("x"))
		w.(http.Flusher).Flush()
		w.Write([]byte("blocks until the stream is gone"))
		close(released)
	})
	srv := start(t, func(app *bites.App) {
		stdhttp.Handle(app.Public(), "/m", h, bites.Use(bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
			resp := next.Call(ctx)
			if resp.Streaming() {
				return bites.Response{}, bites.ServiceUnavailable("no")
			}
			return resp, nil
		})))
	})
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/m"}); r.Status != 503 {
		t.Fatalf("%d", r.Status)
	}
	select {
	case <-released:
	case <-time.After(5 * time.Second):
		t.Fatal("the handler is still blocked after its stream was replaced")
	}
}

func TestStripPrefixAndAFileServerWork(t *testing.T) {
	h := http.StripPrefix("/files", http.FileServer(http.Dir("testdata")))
	srv := start(t, func(app *bites.App) { stdhttp.Handle(app.Public(), "/files/", h) })
	r := srv.Do(bitetest.Request{Method: "GET", Target: "/files/hello.txt"})
	if r.Status != 200 || strings.TrimSpace(r.Text()) != "hello from a file" {
		t.Fatalf("%d %q", r.Status, r.Body)
	}
	if r.Get("last-modified") == "" || !strings.HasPrefix(r.Get("content-type"), "text/plain") {
		t.Fatalf("%v", r.Header)
	}
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/files/hello.txt", Header: map[string][]string{"Range": {"bytes=0-4"}}}); r.Status != 206 || r.Text() != "hello" {
		t.Fatalf("range: %d %q", r.Status, r.Body)
	}
}

func TestAnUnsupportedResponseControllerCallReturnsErrNotSupported(t *testing.T) {
	var hijack, deadline error
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		_, _, hijack = rc.Hijack()
		deadline = rc.SetWriteDeadline(time.Now())
		if err := rc.Flush(); err != nil {
			t.Errorf("flush: %v", err)
		}
	})
	srv := start(t, func(app *bites.App) { stdhttp.Handle(app.Public(), "/rc", h) })
	srv.Do(bitetest.Request{Method: "GET", Target: "/rc"})
	if hijack == nil || deadline == nil {
		t.Fatalf("hijack %v, deadline %v", hijack, deadline)
	}
}

func TestAPatternWithAMethodServesThatMethodAndHEADAndNothingElse(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, r.Method) })
	srv := start(t, func(app *bites.App) { stdhttp.Handle(app.Public(), "GET /metrics", h) })
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/metrics"}); r.Status != 200 || r.Text() != "GET" {
		t.Fatalf("GET: %d %q", r.Status, r.Text())
	}
	if r := srv.Do(bitetest.Request{Method: "HEAD", Target: "/metrics"}); r.Status != 200 || len(r.Body) != 0 {
		t.Fatalf("HEAD: %d %q", r.Status, r.Body)
	}
	r := srv.Do(bitetest.Request{Method: "POST", Target: "/metrics"})
	if r.Status != 405 || !strings.Contains(r.Get("allow"), "GET") {
		t.Fatalf("POST: %d, Allow %q", r.Status, r.Get("allow"))
	}
}

func TestAPatternWithAMethodOutsideMethodsMountsThatMethod(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, r.Method) })
	srv := start(t, func(app *bites.App) { stdhttp.Handle(app.Public(), "PROPFIND /dav/", h) })
	if r := srv.Do(bitetest.Request{Method: "PROPFIND", Target: "/dav/x"}); r.Status != 200 || r.Text() != "PROPFIND" {
		t.Fatalf("PROPFIND: %d %q", r.Status, r.Text())
	}
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/dav/x"}); r.Status != 405 {
		t.Fatalf("GET: %d", r.Status)
	}
}

func TestAPatternWithNoMethodServesEveryMethodOfMethods(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, r.Method) })
	srv := start(t, func(app *bites.App) { stdhttp.Handle(app.Public(), "/any", h) })
	for _, m := range stdhttp.Methods() {
		if r := srv.Do(bitetest.Request{Method: m, Target: "/any"}); r.Status != 200 || r.Text() != m {
			t.Fatalf("%s: %d %q", m, r.Status, r.Text())
		}
	}
}

// The refusal table of stdhttp.Handle (ADR 0007): each row is a call that panics with the whole
// message, the line of the call included.
func TestHandleRefusesWhatCannotWorkNamingThePatternAndTheLine(t *testing.T) {
	ok := http.NotFoundHandler()
	rows := []struct {
		name string
		call func()
		want string
	}{
		{"a nil Router", func() { stdhttp.Handle(nil, "/x", ok) },
			"stdhttp.Handle \"/x\": the Router is nil: get one from app.Public() or app.Require(policy)\n\tregistered at stdhttp/stdhttp_test.go:LINE"},
		{"a nil handler", func() { stdhttp.Handle(bites.New().Public(), "GET /x", nil) },
			"stdhttp.Handle \"GET /x\": the handler is nil: give an http.Handler, or http.NotFoundHandler() for a path that answers nothing\n\tregistered at stdhttp/stdhttp_test.go:LINE"},
		{"a method in lower case", func() { stdhttp.Handle(bites.New().Public(), "get /x", ok) },
			"stdhttp.Handle \"get /x\": the method \"get\" is not upper case: write \"GET /x\", since a request's method matches exactly\n\tregistered at stdhttp/stdhttp_test.go:LINE"},
		{"an empty method", func() { stdhttp.Handle(bites.New().Public(), " /x", ok) },
			"stdhttp.Handle \" /x\": the pattern starts with a space, which leaves the method empty: write \"GET /path\" or just \"/path\" for every method\n\tregistered at stdhttp/stdhttp_test.go:LINE"},
		{"a host in the pattern", func() { stdhttp.Handle(bites.New().Public(), "example.com/x", ok) },
			"stdhttp.Handle \"example.com/x\": the path \"example.com/x\" must start with a slash: a host in the pattern is not supported, the engine routes by method and path; write \"/path\" or \"GET /path\"\n\tregistered at stdhttp/stdhttp_test.go:LINE"},
		{"a wildcard", func() { stdhttp.Handle(bites.New().Public(), "GET /items/{id}", ok) },
			"stdhttp.Handle \"GET /items/{id}\": stdhttp.Handle mounts a handler for a literal path or a subtree: mount \"/items/\" and use an http.ServeMux inside, or write a typed route\n\tregistered at stdhttp/stdhttp_test.go:LINE"},
		{"two wildcards, the first with a path behind it", func() { stdhttp.Handle(bites.New().Public(), "/a/b/{id}/c/{rest...}", ok) },
			"stdhttp.Handle \"/a/b/{id}/c/{rest...}\": stdhttp.Handle mounts a handler for a literal path or a subtree: mount \"/a/b/\" and use an http.ServeMux inside, or write a typed route\n\tregistered at stdhttp/stdhttp_test.go:LINE"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			var got any
			func() {
				defer func() { got = recover() }()
				row.call()
			}()
			msg, _ := got.(string)
			i := strings.LastIndex(msg, ":")
			if i < 0 {
				t.Fatalf("panicked with %#v", got)
			}
			if want := strings.Replace(row.want, "LINE", msg[i+1:], 1); msg != want {
				t.Fatalf("panic:\n%s\nwant:\n%s", msg, want)
			}
		})
	}
}

func TestAMountThatConflictsWithAnotherRouteIsRefusedByCheck(t *testing.T) {
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	app.Public().Get("/debug/x", func(context.Context, struct{}) (string, error) { return "", nil })
	stdhttp.Handle(app.Public(), "GET /debug/x", http.NotFoundHandler())
	if err := app.Check(); err == nil {
		t.Fatal("a mount on a path a typed route has was accepted")
	}
}

func TestAMountInAGroupTakesTheGroupsPrefix(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		stdhttp.Handle(app.Public().Group("/ops"), "/debug/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, r.URL.Path)
		}))
	})
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/ops/debug/vars"}); r.Text() != "/ops/debug/vars" {
		t.Fatalf("%q", r.Body)
	}
}

func TestAMountTakesTheEndOfPathWildcardWhichNamesNothing(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		stdhttp.Handle(app.Public(), "GET /docs/{$}", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, r.URL.Path) }))
	})
	if r := srv.Get("/docs/").Expect(200); r.Text() != "/docs/" {
		t.Fatalf("%q", r.Text())
	}
	srv.Get("/docs/x").Expect(404)
}

// allocs drives request over one connection and returns the mallocs per request, the way the
// root package's budget tests do (the response must have the same length every time).
func allocs(t *testing.T, h http.Handler, method, request string) float64 {
	t.Helper()
	app := bites.New(bites.Options{Clock: bitetest.NewClock(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

	stdhttp.Handle(app.Public(), method+" /a", h)
	srv := bitetest.New(t, app)
	c := srv.Conn("203.0.113.9:4000")
	defer c.Close()
	req := []byte(request)
	buf := make([]byte, 8192)
	want := 0
	do := func() {
		c.Write(req)
		if want == 0 {
			want, _ = c.Read(buf)
			return
		}
		io.ReadFull(c, buf[:want])
	}
	do()
	for range 100 {
		do()
	}
	return testing.AllocsPerRun(1000, do)
}

func TestAMountedRequestAllocationsAreMeasuredAndStated(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	small := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"ok":true}`) })
	get := allocs(t, small, "GET", "GET /a HTTP/1.1\r\nHost: x\r\nAccept: */*\r\n\r\n")
	post := allocs(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		io.WriteString(w, `{"ok":true}`)
	}), "POST", "POST /a HTTP/1.1\r\nHost: x\r\nContent-Type: text/plain\r\nContent-Length: 1024\r\n\r\n"+strings.Repeat("x", 1024))
	flushed := allocs(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for range 3 {
			io.WriteString(w, "data: x\n\n")
			w.(http.Flusher).Flush()
		}
	}), "GET", "GET /a HTTP/1.1\r\nHost: x\r\n\r\n")
	t.Logf("allocations a request: GET %.0f, POST 1 KiB %.0f, GET with three flushes %.0f", get, post, flushed)
	if get > allocsGET || post > allocsPOST || flushed > allocsFlushed {
		t.Fatalf("GET %.0f (documented %d), POST %.0f (%d), flushed %.0f (%d)", get, allocsGET, post, allocsPOST, flushed, allocsFlushed)
	}
}

func TestMountedRoutesAreServedButLeftOutOfTheAPIDocument(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
		app.Public().Get("/users", func(context.Context, struct{}) ([]string, error) { return nil, nil })
		stdhttp.Handle(app.Public(), "/debug/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") }))
		stdhttp.Handle(app.Public().Group("/legacy"), "/x", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	})
	doc := srv.Do(bitetest.Request{Method: "GET", Target: "/openapi.json"}).Text()
	if !strings.Contains(doc, `"/users"`) || strings.Contains(doc, "/debug/") || strings.Contains(doc, "/legacy") {
		t.Fatalf("%s", doc)
	}
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/debug/vars"}); r.Status != 200 || r.Text() != "ok" {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

func TestAMountedHandlerIsAnOrdinaryRouteToUseEachWithMethodAndPatternAndNoOperationID(t *testing.T) {
	var seen []string
	srv := start(t, func(app *bites.App) {
		app.UseEach(func(r bites.RouteInfo) (bites.Middleware, error) {
			seen = append(seen, r.Method+" "+r.Pattern+" id="+r.OperationID)
			if r.Method != "GET" {
				return nil, fmt.Errorf("only GET is allowed")
			}
			return bites.MiddlewareFunc(func(ctx context.Context, _ bites.Request, next bites.Next) (bites.Response, error) {
				res := next.Call(ctx)
				res.SetHeader("X-Audited", "yes")
				return res, nil
			}), nil
		})
		stdhttp.Handle(app.Public(), "GET /mnt/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "hi") }))
	})
	if resp := srv.Do(bitetest.Request{Method: "GET", Target: "/mnt/x"}); resp.Status != 200 || resp.Get("x-audited") != "yes" {
		t.Fatalf("%d %v", resp.Status, resp.Header)
	}
	if len(seen) != 1 || seen[0] != "GET /mnt/ id=" {
		t.Fatalf("seen %q", seen)
	}
}

func TestAMountedHandlerBehindAPolicyNeverRunsForARequestThePolicyDenies(t *testing.T) {
	var ran int
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { ran++; fmt.Fprint(w, "pprof") })
	ops := func(_ context.Context, d struct {
		XOps string `header:"X-Ops"`
	}) error {
		if d.XOps != "yes" {
			return bites.Forbidden("operators only")
		}
		return nil
	}
	srv := start(t, func(app *bites.App) { stdhttp.Handle(app.Require(bites.Allow(ops)), "/debug/", h) })
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/debug/x", Header: map[string][]string{"X-Ops": {"no"}}}); r.Status != 403 || ran != 0 {
		t.Fatalf("a denied request: %d, the handler ran %d times", r.Status, ran)
	}
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/debug/x", Header: map[string][]string{"X-Ops": {"yes"}}}); r.Status != 200 || r.Text() != "pprof" {
		t.Fatalf("an allowed request: %d %s", r.Status, r.Text())
	}
}

func TestAMountedHandlerIsNotCutByLimitsHandlerTimeoutButAnExplicitTimeoutStillBoundsIt(t *testing.T) {
	clk := bitetest.NewClock()
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		entered <- struct{}{}
		<-release
		fmt.Fprint(w, "done")
	})
	app := bites.New(bites.Options{Clock: clk, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Limits: bites.Limits{HandlerTimeout: 5 * time.Second}})
	stdhttp.Handle(app.Public(), "GET /free", h)
	stdhttp.Handle(app.Public(), "GET /bound", h, bites.Timeout(time.Second))
	srv := bitetest.New(t, app)
	got := make(chan int, 2)
	for _, p := range []string{"/free", "/bound"} {
		go func() { got <- srv.Do(bitetest.Request{Method: "GET", Target: p}).Status }()
	}
	<-entered
	<-entered
	clk.Advance(10 * time.Second)
	time.Sleep(20 * time.Millisecond)
	close(release)
	a, b := <-got, <-got
	if a+b != 200+503 {
		t.Fatalf("statuses %d and %d: want 200 for the mount with no Timeout and 503 for the one with a Timeout of 1 s", a, b)
	}
}

// sawBody answers, in a header so that a HEAD carries it too, with what a mounted handler sees of
// the request's body.
var sawBody = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	noBody := r.Body == http.NoBody
	b, err := io.ReadAll(r.Body)
	w.Header().Set("X-Saw", fmt.Sprintf("len=%d nobody=%v body=%q err=%v", r.ContentLength, noBody, b, err))
})

var everyMethod = []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"}

// send writes request on c and reads its answer; head says it is answered with a head alone.
func send(t *testing.T, srv *bitetest.Client, c net.Conn, request string, head bool) *bitetest.Response {
	t.Helper()
	if _, err := c.Write([]byte(request)); err != nil {
		t.Fatal(err)
	}
	return srv.ReadResponse(c, head)
}

func TestAMountedHandlerGetsTheBodyTheClientSentWhateverTheMethod(t *testing.T) {
	srv := start(t, func(app *bites.App) { stdhttp.Handle(app.Public(), "/x", sawBody) })
	for _, m := range everyMethod {
		sized := srv.Do(bitetest.Request{Method: m, Target: "/x", Body: []byte("hello world")})
		if want := `len=11 nobody=false body="hello world" err=<nil>`; sized.Status != 200 || sized.Get("x-saw") != want {
			t.Errorf("%s with a body: %d %q, want %q", m, sized.Status, sized.Get("x-saw"), want)
		}
		// A chunked body, and the next request on the connection is read from where it ends.
		c := srv.Conn("203.0.113.9:4000")
		got := []*bitetest.Response{
			send(t, srv, c, m+" /x HTTP/1.1\r\nHost: t\r\nTransfer-Encoding: chunked\r\n\r\n5\r\nhello\r\n6\r\n world\r\n0\r\n\r\n", m == "HEAD"),
			send(t, srv, c, "GET /x HTTP/1.1\r\nHost: t\r\n\r\n", false),
		}
		c.Close()
		if want := `len=-1 nobody=false body="hello world" err=<nil>`; got[0].Status != 200 || got[0].Get("x-saw") != want {
			t.Errorf("%s chunked: %d %q, want %q", m, got[0].Status, got[0].Get("x-saw"), want)
		}
		if want := `len=0 nobody=true body="" err=<nil>`; got[1].Status != 200 || got[1].Get("x-saw") != want {
			t.Errorf("the request after a chunked %s: %d %q, want %q", m, got[1].Status, got[1].Get("x-saw"), want)
		}
		bare := srv.Do(bitetest.Request{Method: m, Target: "/x"})
		if want := `len=0 nobody=true body="" err=<nil>`; bare.Status != 200 || bare.Get("x-saw") != want {
			t.Errorf("%s with no body: %d %q, want %q", m, bare.Status, bare.Get("x-saw"), want)
		}
	}
}

func TestABodyOverAMountsMaxBodyIsA413WhateverTheMethod(t *testing.T) {
	srv := start(t, func(app *bites.App) { stdhttp.Handle(app.Public(), "/x", sawBody, bites.MaxBody(8)) })
	for _, m := range everyMethod {
		if r := srv.Do(bitetest.Request{Method: m, Target: "/x", Body: []byte("12345678")}); r.Status != 200 {
			t.Errorf("%s at MaxBody: %d", m, r.Status)
		}
		head := m == "HEAD"
		c := srv.Conn("203.0.113.9:4000")
		if r := send(t, srv, c, m+" /x HTTP/1.1\r\nHost: t\r\nContent-Length: 9\r\n\r\n123456789", head); r.Status != 413 {
			t.Errorf("%s one past MaxBody: %d %q", m, r.Status, r.Text())
		}
		c.Close()
		c = srv.Conn("203.0.113.9:4000")
		if r := send(t, srv, c, m+" /x HTTP/1.1\r\nHost: t\r\nTransfer-Encoding: chunked\r\n\r\n9\r\n123456789\r\n0\r\n\r\n", head); r.Status != 413 {
			t.Errorf("%s chunked, one past MaxBody: %d %q", m, r.Status, r.Text())
		}
		c.Close()
	}
}

func TestAClientThatTricklesADeleteBodyToAMountIsA408WhenTheBodyTimeoutPasses(t *testing.T) {
	clk := bitetest.NewClock()
	app := bites.New(bites.Options{Clock: clk, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	stdhttp.Handle(app.Public(), "/x", sawBody, bites.BodyTimeout(10*time.Second))
	srv := bitetest.New(t, app)
	c := srv.Conn("203.0.113.9:4000")
	defer c.Close()
	c.Write([]byte("DELETE /x HTTP/1.1\r\nHost: t\r\nContent-Length: 100\r\n\r\nonly a little"))
	deadline := clk.Now().Add(10 * time.Second)
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		if n, ok := clk.Next(); ok && n.Equal(deadline) {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the request never armed its body deadline")
		}
	}
	clk.Advance(11 * time.Second)
	if r := srv.ReadResponse(c, false); r.Status != 408 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
}

func TestAMountedRequestWithNoBodyIsNotHeldToItsContentEncoding(t *testing.T) {
	srv := start(t, func(app *bites.App) { stdhttp.Handle(app.Public(), "/x", sawBody) })
	for _, m := range everyMethod {
		r := srv.Do(bitetest.Request{Method: m, Target: "/x", Header: map[string][]string{"Content-Encoding": {"gzip"}}})
		if r.Status != 200 {
			t.Errorf("%s with no body and a Content-Encoding: %d %q", m, r.Status, r.Text())
		}
	}
}

func TestAMountsRoutesAreMarkedMountedInRouteInfoAndNoOtherRouteIs(t *testing.T) {
	var option []bites.RouteInfo
	app := bites.New(bites.Options{Clock: bitetest.NewClock()})
	app.Public().Get("/typed", func(context.Context, struct{}) ([]string, error) { return nil, nil }, bites.Undocumented())
	stdhttp.Handle(app.Public(), "/old/", sawBody, bites.UseEach(func(r bites.RouteInfo) (bites.Middleware, error) {
		option = append(option, r)
		return nil, nil
	}))
	got := app.Routes()
	want := []bites.RouteInfo{{Method: "GET", Pattern: "/typed"}}
	for _, m := range stdhttp.Methods() {
		want = append(want, bites.RouteInfo{Method: m, Pattern: "/old/", Mounted: true})
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("Routes:\n got  %+v\n want %+v", got, want)
	}
	if fmt.Sprint(option) != fmt.Sprint(want[1:]) {
		t.Fatalf("a UseEach given to Handle:\n got  %+v\n want %+v", option, want[1:])
	}
}

func TestAGuardThatRefusesWhatItDoesNotKnowExemptsAMountByMountedAndStillRefusesAnUndocumentedRoute(t *testing.T) {
	guard := func(r bites.RouteInfo) (bites.Middleware, error) {
		if r.Mounted || r.OperationID == "getTyped" {
			return nil, nil
		}
		return nil, fmt.Errorf("%s %s has no permission in the table", r.Method, r.Pattern)
	}
	typed := func(context.Context, struct{}) ([]string, error) { return nil, nil }

	srv := start(t, func(app *bites.App) {
		app.UseEach(guard)
		app.Public().Get("/typed", typed)
		stdhttp.Handle(app.Public(), "/", sawBody)
	})
	if r := srv.Do(bitetest.Request{Method: "DELETE", Target: "/anything", Body: []byte("x")}); r.Status != 200 {
		t.Fatalf("the mounted mux: %d %q", r.Status, r.Text())
	}

	app := bites.New(bites.Options{Clock: bitetest.NewClock()})
	app.UseEach(guard)
	app.Public().Get("/typed", typed)
	app.Public().Get("/hidden", typed, bites.Undocumented())
	stdhttp.Handle(app.Public(), "/", sawBody)
	err := app.Check()
	if err == nil {
		t.Fatal("an Undocumented typed route passed the guard")
	}
	if s := err.Error(); !strings.Contains(s, "GET /hidden has no permission in the table") || strings.Contains(s, "GET / has") {
		t.Fatalf("Check:\n%s", s)
	}
}

// A body the app decoded is handed over as a plain one: with its Content-Encoding still on it, a
// handler that decodes by that header would decode it twice, and a proxy would send its upstream
// plain bytes called gzip.
func TestABodyTheAppDecodedReachesTheMountedHandlerWithNoContentEncodingAndItsOwnLength(t *testing.T) {
	gz := func(s string) []byte {
		var b bytes.Buffer
		w := gzip.NewWriter(&b)
		io.WriteString(w, s)
		w.Close()
		return b.Bytes()
	}
	for _, tc := range []struct {
		name    string
		options bites.Options
		opts    []bites.RouteOption
	}{
		{"Options.Decompression", bites.Options{Decompression: []bites.Decoder{bites.GzipDecoder()}}, nil},
		{"Decompress on the mount", bites.Options{}, []bites.RouteOption{bites.Decompress()}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := bites.New(tc.options)
			stdhttp.Handle(app.Public(), "/x", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, err := io.ReadAll(r.Body)
				fmt.Fprintf(w, "%q err=%v len=%d Content-Length=%q Content-Encoding=%q", b, err, r.ContentLength, r.Header["Content-Length"], r.Header["Content-Encoding"])
			}), tc.opts...)
			srv := bitetest.New(t, app)
			encoded := map[string][]string{"Content-Encoding": {"gzip"}}
			for _, m := range []string{"POST", "DELETE"} {
				for _, c := range []struct {
					name   string
					body   []byte
					header map[string][]string
					want   string
				}{
					{"gzip", gz("hello world"), encoded, `"hello world" err=<nil> len=11 Content-Length=["11"] Content-Encoding=[]`},
					{"gzip of nothing", gz(""), encoded, `"" err=<nil> len=0 Content-Length=["0"] Content-Encoding=[]`},
					{"plain", []byte("hello"), nil, `"hello" err=<nil> len=5 Content-Length=["5"] Content-Encoding=[]`},
				} {
					if got := srv.Do(bitetest.Request{Method: m, Target: "/x", Body: c.body, Header: c.header}).Expect(200).Text(); got != c.want {
						t.Errorf("%s %s:\n got %s\nwant %s", m, c.name, got, c.want)
					}
				}
			}
			chunked := send(t, srv, srv.Conn("203.0.113.9:4000"), fmt.Sprintf("POST /x HTTP/1.1\r\nHost: t\r\nContent-Encoding: gzip\r\nTransfer-Encoding: chunked\r\n\r\n%x\r\n%s\r\n0\r\n\r\n", len(gz("hello world")), gz("hello world")), false)
			if got, want := chunked.Text(), `"hello world" err=<nil> len=-1 Content-Length=[] Content-Encoding=[]`; got != want {
				t.Errorf("chunked:\n got %s\nwant %s", got, want)
			}
		})
	}
}

func TestAShortAnswerOfAnyStatusHasAContentLength(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		stdhttp.Handle(app.Public(), "/x", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			status, _ := strconv.Atoi(r.URL.RawQuery)
			w.WriteHeader(status)
			if r.Header.Get("Empty") == "" {
				io.WriteString(w, "<p>hello")
			}
		}))
	})
	for _, status := range []int{200, 201, 206, 302, 400, 404, 500, 503} {
		r := srv.Get(fmt.Sprintf("/x?%d", status))
		if r.Status != status || r.Get("content-length") != "8" || r.Get("transfer-encoding") != "" || r.Text() != "<p>hello" || r.Get("content-type") != "text/html; charset=utf-8" {
			t.Errorf("%d: %d %v %q", status, r.Status, r.Header, r.Text())
		}
		if r := srv.WithHeader("Empty", "1").Get(fmt.Sprintf("/x?%d", status)); r.Status != status || r.Get("content-length") != "0" || r.Get("transfer-encoding") != "" {
			t.Errorf("%d with no body: %d %v", status, r.Status, r.Header)
		}
	}
}
