package httpclient_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/httpclient"
	"github.com/nevindra/bites/observe"
)

// ---- helpers

// syncBuf is a log destination safe for the goroutines of a test.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func testLog() (*slog.Logger, *syncBuf) {
	buf := &syncBuf{}
	return slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})), buf
}

// dialer refuses its first fail dials as a closed port does, and then connects.
type dialer struct {
	fail  atomic.Int32
	calls atomic.Int32
}

func (d *dialer) transport(failures int) *http.Transport {
	d.fail.Store(int32(failures))
	return &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		d.calls.Add(1)
		if d.fail.Add(-1) >= 0 {
			return nil, &net.OpError{Op: "dial", Net: network, Err: syscall.ECONNREFUSED}
		}
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}}
}

// quick is a Retry that waits a few milliseconds, for the tests that run on the real clock.
func quick(n int) httpclient.Retry {
	return httpclient.Retry{MaxAttempts: n, BaseDelay: time.Millisecond, MaxDelay: 2 * time.Millisecond}
}

func newReq(t *testing.T, ctx context.Context, method, url string, body io.Reader) *http.Request {
	t.Helper()
	r, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// asError is the *httpclient.Error of err, which every error Do returns is.
func asError(t *testing.T, err error) *httpclient.Error {
	t.Helper()
	var e *httpclient.Error
	if !errors.As(err, &e) {
		t.Fatalf("the error is %T %v, not an *httpclient.Error", err, err)
	}
	return e
}

// loseFirst serves each request with next after hanging up on the first n requests it reads, as a
// server that dies after reading the request does.
func loseFirst(n int32, next http.HandlerFunc) (http.Handler, *atomic.Int32) {
	var seen atomic.Int32
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if seen.Add(1) <= n {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				conn.Close()
			}
			return
		}
		next(w, r)
	}), &seen
}

func ok(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }

// rawServer accepts connections and gives each to f.
func rawServer(t *testing.T, f func(net.Conn)) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go f(c)
		}
	}()
	return ln.Addr().String()
}

// closedAddr is an address nothing listens on.
func closedAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	return addr
}

// drive runs call on a goroutine and moves clk through the waits it makes, and returns what each wait
// was. A wait is a timer under an hour: the attempt timeouts of these tests are a day.
func drive(t *testing.T, clk *bitetest.Clock, call func()) (waits []time.Duration) {
	t.Helper()
	done := make(chan struct{})
	go func() { call(); close(done) }()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case <-done:
			return waits
		case <-deadline:
			t.Fatal("the call did not finish; waits so far: ", waits)
		default:
		}
		if next, ok := clk.Next(); ok {
			if d := next.Sub(clk.Now()); d < time.Hour {
				waits = append(waits, d)
				clk.Advance(d)
				continue
			}
		}
		time.Sleep(200 * time.Microsecond)
	}
}

// ---- the central promise: Sent

func TestAConnectionRefusedBeforeAnythingIsWrittenIsNotSent(t *testing.T) {
	t.Parallel()
	c := httpclient.New(httpclient.Options{})
	_, err := c.Do(newReq(t, context.Background(), "POST", "http://"+closedAddr(t)+"/pay?token=secret", strings.NewReader("x")))
	e := asError(t, err)
	if e.Sent {
		t.Errorf("Sent is true for a refused connection: %v", err)
	}
	if e.Attempts != 1 || e.Reason != httpclient.ReasonRetriesOff {
		t.Errorf("Attempts=%d Reason=%q; want 1 attempt and retries_off", e.Attempts, e.Reason)
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		t.Errorf("the transport's error is not reachable with errors.Is: %v", err)
	}
	if !strings.Contains(err.Error(), "not sent") || !strings.Contains(err.Error(), "repeating it is safe") {
		t.Errorf("the text does not say the request was not sent: %v", err)
	}
}

func TestAServerThatReadsTheRequestAndHangsUpIsSent(t *testing.T) {
	t.Parallel()
	addr := rawServer(t, func(c net.Conn) {
		buf := make([]byte, 4096)
		c.Read(buf) // the request, whole
		c.Close()
	})
	c := httpclient.New(httpclient.Options{})
	_, err := c.Do(newReq(t, context.Background(), "POST", "http://"+addr+"/pay", strings.NewReader("x")))
	e := asError(t, err)
	if !e.Sent {
		t.Errorf("Sent is false for a request the server read: %v", err)
	}
	if e.Reason != httpclient.ReasonRetriesOff {
		t.Errorf("Reason=%q", e.Reason)
	}
	if !strings.Contains(err.Error(), "outcome unknown") {
		t.Errorf("the text does not say the outcome is unknown: %v", err)
	}
}

func TestAServerThatHangsUpBeforeReadingTheRequestIsStillSent(t *testing.T) {
	t.Parallel()
	// The bytes were handed to the connection and the kernel took them: from here nobody can say
	// whether the server saw them, so the answer is "sent", never "not sent". The server hangs up
	// only once the client says it has written the head, so no timing decides the outcome.
	wrote := make(chan struct{})
	var once sync.Once
	addr := rawServer(t, func(c net.Conn) { <-wrote; c.Close() }) // accepts, never reads
	ctx := httptrace.WithClientTrace(context.Background(), &httptrace.ClientTrace{WroteHeaders: func() { once.Do(func() { close(wrote) }) }})
	c := httpclient.New(httpclient.Options{})
	_, err := c.Do(newReq(t, ctx, "POST", "http://"+addr+"/pay", strings.NewReader("x")))
	e := asError(t, err)
	if !e.Sent {
		t.Errorf("Sent is false for a request written to a connection the server closed: %v", err)
	}
}

func TestATLSHandshakeThatFailsBeforeTheRequestIsWrittenIsNotSent(t *testing.T) {
	t.Parallel()
	addr := rawServer(t, func(c net.Conn) { c.Close() })
	c := httpclient.New(httpclient.Options{})
	_, err := c.Do(newReq(t, context.Background(), "POST", "https://"+addr+"/pay", strings.NewReader("x")))
	e := asError(t, err)
	if e.Sent {
		t.Errorf("Sent is true although the handshake never finished: %v", err)
	}
}

func TestAnAttemptThatTimesOutAfterTheRequestWasWrittenIsSent(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(func() { close(release); srv.Close() })
	c := httpclient.New(httpclient.Options{Timeout: 50 * time.Millisecond})
	start := time.Now()
	_, err := c.Do(newReq(t, context.Background(), "POST", srv.URL, strings.NewReader("x")))
	e := asError(t, err)
	if !e.Sent {
		t.Errorf("Sent is false for an attempt that timed out waiting for the server: %v", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a timed out attempt is not context.DeadlineExceeded: %v", err)
	}
	var ne net.Error
	if !errors.As(err, &ne) || !ne.Timeout() {
		t.Errorf("a timed out attempt is not a net.Error with Timeout: %v", err)
	}
	if !strings.Contains(err.Error(), "Options.Timeout") {
		t.Errorf("the text does not name Options.Timeout: %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Error("the attempt took far longer than its timeout")
	}
}

func TestAnAttemptTimeoutRunsOnTheClockItIsGiven(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	inHandler := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		inHandler <- struct{}{}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(func() { close(release); srv.Close() })
	clk := bitetest.NewClock()
	c := httpclient.New(httpclient.Options{Timeout: time.Hour, Clock: clk})
	errc := make(chan error, 1)
	go func() {
		_, err := c.Do(newReq(t, context.Background(), "GET", srv.URL, nil))
		errc <- err
	}()
	select {
	case <-inHandler: // the request is on the wire and the attempt's timer is set
	case <-time.After(5 * time.Second):
		t.Fatal("the request never reached the server")
	}
	clk.Advance(time.Hour)
	select {
	case err := <-errc:
		if e := asError(t, err); !e.Sent || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Sent=%v err=%v", e.Sent, err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("advancing the clock did not end the attempt")
	}
}

func TestTheContextEndingAfterTheRequestWasSentIsSentAndSaysTheContextEnded(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(func() { close(release); srv.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	c := httpclient.New(httpclient.Options{Retry: quick(3)})
	_, err := c.Do(newReq(t, ctx, "GET", srv.URL, nil))
	e := asError(t, err)
	if !e.Sent || e.Reason != httpclient.ReasonContextDone || e.Attempts != 1 {
		t.Errorf("Sent=%v Reason=%q Attempts=%d; want sent, context_done, 1", e.Sent, e.Reason, e.Attempts)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the context's error is not reachable: %v", err)
	}
}

func TestACertificateThatDoesNotVerifyIsNotSentAndNotRetried(t *testing.T) {
	t.Parallel()
	srv := httptest.NewTLSServer(http.HandlerFunc(ok))
	t.Cleanup(srv.Close)
	c := httpclient.New(httpclient.Options{Retry: quick(3)}) // trusts the system roots, not the test CA
	_, err := c.Do(newReq(t, context.Background(), "GET", srv.URL, nil))
	e := asError(t, err)
	if e.Sent || e.Reason != httpclient.ReasonPermanent || e.Attempts != 1 {
		t.Errorf("Sent=%v Reason=%q Attempts=%d; want not sent, permanent, 1: %v", e.Sent, e.Reason, e.Attempts, err)
	}
}

// ---- retries

func TestRetriesAreOffUntilMaxAttemptsTurnsThemOn(t *testing.T) {
	t.Parallel()
	var d dialer
	c := httpclient.New(httpclient.Options{Transport: d.transport(1)})
	_, err := c.Do(newReq(t, context.Background(), "GET", "http://127.0.0.1:1/", nil))
	e := asError(t, err)
	if e.Attempts != 1 || d.calls.Load() != 1 || e.Reason != httpclient.ReasonRetriesOff {
		t.Errorf("attempts=%d dials=%d reason=%q; want one attempt with retries off", e.Attempts, d.calls.Load(), e.Reason)
	}
}

func TestARequestThatWasNotSentIsRetriedWhateverItsMethod(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); w.WriteHeader(201) }))
	t.Cleanup(srv.Close)
	for _, method := range []string{"GET", "POST", "PUT", "PATCH", "DELETE"} {
		hits.Store(0)
		var d dialer
		lg, logs := testLog()
		c := httpclient.New(httpclient.Options{Transport: d.transport(2), Retry: quick(3), Log: lg})
		var body io.Reader
		if method != "GET" && method != "DELETE" {
			body = strings.NewReader("payload")
		}
		resp, err := c.Do(newReq(t, context.Background(), method, srv.URL, body))
		if err != nil {
			t.Fatalf("%s: %v", method, err)
		}
		resp.Body.Close()
		if resp.StatusCode != 201 || d.calls.Load() != 3 || hits.Load() != 1 {
			t.Errorf("%s: status=%d dials=%d server hits=%d; want 201, 3 dials and 1 hit", method, resp.StatusCode, d.calls.Load(), hits.Load())
		}
		if n := strings.Count(logs.String(), "httpclient: retrying"); n != 2 {
			t.Errorf("%s: %d retry lines, want 2:\n%s", method, n, logs.String())
		}
	}
}

func TestAllAttemptsSpentIsReportedWithTheLastErrorAndNotSent(t *testing.T) {
	t.Parallel()
	var d dialer
	c := httpclient.New(httpclient.Options{Transport: d.transport(100), Retry: quick(4)})
	_, err := c.Do(newReq(t, context.Background(), "POST", "http://127.0.0.1:1/", strings.NewReader("x")))
	e := asError(t, err)
	if e.Sent || e.Attempts != 4 || e.Reason != httpclient.ReasonAttemptsSpent || d.calls.Load() != 4 {
		t.Errorf("Sent=%v Attempts=%d Reason=%q dials=%d", e.Sent, e.Attempts, e.Reason, d.calls.Load())
	}
	if !strings.Contains(err.Error(), "attempt 4 of 4") || !errors.Is(err, syscall.ECONNREFUSED) {
		t.Errorf("the text or the cause is wrong: %v", err)
	}
}

func TestARequestThatWasSentAndLostIsRepeatedOnlyWhenItIsIdempotent(t *testing.T) {
	t.Parallel()
	withKey := func(r *http.Request) *http.Request { r.Header.Set("Idempotency-Key", "k1"); return r }
	cases := []struct {
		name    string
		method  string
		prepare func(*testing.T, *http.Request) *http.Request
		opt     func(*httpclient.Options)
		retried bool
	}{
		{"GET by its method", "GET", nil, nil, true},
		{"HEAD by its method", "HEAD", nil, nil, true},
		{"OPTIONS by its method", "OPTIONS", nil, nil, true},
		{"POST is not", "POST", nil, nil, false},
		{"PATCH is not", "PATCH", nil, nil, false},
		{"PUT is not by default", "PUT", nil, nil, false},
		{"DELETE is not by default", "DELETE", nil, nil, false},
		{"POST with an Idempotency-Key", "POST", func(_ *testing.T, r *http.Request) *http.Request { return withKey(r) }, nil, true},
		{"POST with an X-Idempotency-Key when the client names it", "POST", func(_ *testing.T, r *http.Request) *http.Request { r.Header.Set("X-Idempotency-Key", "k"); return r }, func(o *httpclient.Options) { o.IdempotencyHeader = "X-Idempotency-Key" }, true},
		{"POST with an X-Idempotency-Key the client does not name", "POST", func(_ *testing.T, r *http.Request) *http.Request { r.Header.Set("X-Idempotency-Key", "k"); return r }, nil, false},
		{"POST declared idempotent", "POST", func(t *testing.T, r *http.Request) *http.Request {
			return r.WithContext(httpclient.Idempotent(r.Context(), true))
		}, nil, true},
		{"PUT declared idempotent", "PUT", func(t *testing.T, r *http.Request) *http.Request {
			return r.WithContext(httpclient.Idempotent(r.Context(), true))
		}, nil, true},
		{"GET declared not idempotent", "GET", func(t *testing.T, r *http.Request) *http.Request {
			return r.WithContext(httpclient.Idempotent(r.Context(), false))
		}, nil, false},
		{"POST with a key declared not idempotent", "POST", func(t *testing.T, r *http.Request) *http.Request {
			return withKey(r).WithContext(httpclient.Idempotent(r.Context(), false))
		}, nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, seen := loseFirst(1, ok)
			srv := httptest.NewServer(h)
			t.Cleanup(srv.Close)
			opt := httpclient.Options{Retry: quick(3)}
			if tc.opt != nil {
				tc.opt(&opt)
			}
			c := httpclient.New(opt)
			req := newReq(t, context.Background(), tc.method, srv.URL, strings.NewReader("body"))
			if tc.prepare != nil {
				req = tc.prepare(t, req)
			}
			resp, err := c.Do(req)
			if tc.retried {
				if err != nil {
					t.Fatalf("the sent request was not repeated: %v", err)
				}
				resp.Body.Close()
				if seen.Load() != 2 {
					t.Errorf("the server saw %d requests, want 2", seen.Load())
				}
				return
			}
			e := asError(t, err)
			if !e.Sent || e.Reason != httpclient.ReasonSentNotIdempotent || e.Attempts != 1 {
				t.Errorf("Sent=%v Reason=%q Attempts=%d; want sent, sent_not_idempotent, 1", e.Sent, e.Reason, e.Attempts)
			}
			if seen.Load() != 1 {
				t.Errorf("the server saw %d requests, want 1: a sent request that is not idempotent was repeated", seen.Load())
			}
			for _, want := range []string{"Idempotency-Key", "httpclient.Idempotent(ctx, true)"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the text does not tell what to change (%q): %v", want, err)
				}
			}
		})
	}
}

func TestABodyIsSentWholeAgainOnARepeat(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var bodies []string
	h, _ := loseFirst(1, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(b))
		mu.Unlock()
	})
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c := httpclient.New(httpclient.Options{Retry: quick(2)})
	req := newReq(t, httpclient.Idempotent(context.Background(), true), "PUT", srv.URL, strings.NewReader("the whole body"))
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if len(bodies) != 1 || bodies[0] != "the whole body" {
		t.Errorf("the repeat carried %q", bodies)
	}
}

func TestABodyThatCannotBeReplayedIsNotRetriedAndTheErrorSaysSo(t *testing.T) {
	t.Parallel()
	var d dialer
	c := httpclient.New(httpclient.Options{Transport: d.transport(1), Retry: quick(3)})
	// A reader wrapped in NopCloser has no GetBody.
	req := newReq(t, context.Background(), "POST", "http://127.0.0.1:1/", io.NopCloser(strings.NewReader("x")))
	_, err := c.Do(req)
	e := asError(t, err)
	if e.Sent || e.Reason != httpclient.ReasonBodyNotReplayable || e.Attempts != 1 || d.calls.Load() != 1 {
		t.Errorf("Sent=%v Reason=%q Attempts=%d dials=%d", e.Sent, e.Reason, e.Attempts, d.calls.Load())
	}
	if !strings.Contains(err.Error(), "GetBody") {
		t.Errorf("the text does not name GetBody: %v", err)
	}
}

func TestAResponseToRetryWithABodyThatCannotBeReplayedIsReturnedAndLogged(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); w.WriteHeader(503) }))
	t.Cleanup(srv.Close)
	lg, logs := testLog()
	c := httpclient.New(httpclient.Options{Retry: quick(3), Log: lg})
	req := newReq(t, httpclient.Idempotent(context.Background(), true), "PUT", srv.URL, io.NopCloser(strings.NewReader("x")))
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 503 || hits.Load() != 1 {
		t.Errorf("status=%d hits=%d; want the 503 returned after one attempt", resp.StatusCode, hits.Load())
	}
	if !strings.Contains(logs.String(), "not retried") || !strings.Contains(logs.String(), "reason=body_not_replayable") {
		t.Errorf("the decision is not in the log:\n%s", logs.String())
	}
}

func TestStatusesThatMeanNotNowAreRetriedForAnIdempotentRequestAndTheLastIsReturned(t *testing.T) {
	t.Parallel()
	for _, code := range []int{429, 502, 503, 504} {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); w.WriteHeader(code) }))
		lg, logs := testLog()
		c := httpclient.New(httpclient.Options{Retry: quick(3), Log: lg})
		resp, err := c.Do(newReq(t, context.Background(), "GET", srv.URL, nil))
		if err != nil {
			t.Fatalf("%d: %v", code, err)
		}
		resp.Body.Close()
		srv.Close()
		if resp.StatusCode != code || hits.Load() != 3 {
			t.Errorf("%d: status=%d attempts=%d; want the last response after 3 attempts", code, resp.StatusCode, hits.Load())
		}
		if n := strings.Count(logs.String(), "httpclient: retrying"); n != 2 || !strings.Contains(logs.String(), fmt.Sprintf("status=%d", code)) {
			t.Errorf("%d: retry lines=%d:\n%s", code, n, logs.String())
		}
		if !strings.Contains(logs.String(), "reason=attempts_spent") {
			t.Errorf("%d: the end of the retries is not logged:\n%s", code, logs.String())
		}
	}
}

func TestAStatusThatSaysNotNowIsNotRetriedForARequestThatIsNotIdempotent(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); w.WriteHeader(503) }))
	t.Cleanup(srv.Close)
	lg, logs := testLog()
	c := httpclient.New(httpclient.Options{Retry: quick(3), Log: lg})
	resp, err := c.Do(newReq(t, context.Background(), "POST", srv.URL, strings.NewReader("x")))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 503 || hits.Load() != 1 {
		t.Errorf("status=%d hits=%d", resp.StatusCode, hits.Load())
	}
	if !strings.Contains(logs.String(), "reason=sent_not_idempotent") {
		t.Errorf("the decision is not in the log:\n%s", logs.String())
	}
}

func TestOtherStatusesAreNeverRetriedA4xxAboveAll(t *testing.T) {
	t.Parallel()
	for _, code := range []int{400, 401, 403, 404, 408, 409, 422, 500, 501, 505} {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); w.WriteHeader(code) }))
		c := httpclient.New(httpclient.Options{Retry: quick(5)})
		resp, err := c.Do(newReq(t, context.Background(), "GET", srv.URL, nil))
		if err != nil {
			t.Fatalf("%d: %v", code, err)
		}
		resp.Body.Close()
		srv.Close()
		if resp.StatusCode != code || hits.Load() != 1 {
			t.Errorf("%d: status=%d attempts=%d; want one attempt", code, resp.StatusCode, hits.Load())
		}
	}
}

func TestRetryAfterSetsTheWaitAndThePauseRunsOnTheClockItIsGiven(t *testing.T) {
	t.Parallel()
	dateIn := func(clk *bitetest.Clock, d time.Duration) string {
		return clk.Now().Add(d).UTC().Format(http.TimeFormat)
	}
	cases := []struct {
		name  string
		value func(*bitetest.Clock) string
		want  time.Duration
	}{
		{"seconds", func(*bitetest.Clock) string { return "3" }, 3 * time.Second},
		{"an HTTP date", func(c *bitetest.Clock) string { return dateIn(c, 5*time.Second) }, 5 * time.Second},
		{"a date in the past is no wait beyond the back-off", func(c *bitetest.Clock) string { return dateIn(c, -time.Hour) }, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clk := bitetest.NewClock()
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if hits.Add(1) == 1 {
					w.Header().Set("Retry-After", tc.value(clk))
					w.WriteHeader(429)
					return
				}
				w.WriteHeader(200)
			}))
			t.Cleanup(srv.Close)
			c := httpclient.New(httpclient.Options{Timeout: 24 * time.Hour, Clock: clk, Retry: httpclient.Retry{MaxAttempts: 2, BaseDelay: 100 * time.Millisecond, MaxDelay: 10 * time.Second}})
			var resp *http.Response
			var err error
			waits := drive(t, clk, func() { resp, err = c.Do(newReq(t, context.Background(), "GET", srv.URL, nil)) })
			if err != nil || resp.StatusCode != 200 {
				t.Fatalf("status/err: %v %v", resp, err)
			}
			resp.Body.Close()
			if len(waits) != 1 {
				t.Fatalf("waits = %v, want one", waits)
			}
			if tc.want > 0 && waits[0] != tc.want {
				t.Errorf("waited %s, want exactly %s", waits[0], tc.want)
			}
			if tc.want == 0 && (waits[0] < 50*time.Millisecond || waits[0] > 100*time.Millisecond) {
				t.Errorf("waited %s, want the back-off between 50ms and 100ms", waits[0])
			}
		})
	}
}

func TestARetryAfterLongerThanMaxDelayIsNotWaitedForAndTheResponseIsReturned(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Retry-After", "120")
		w.WriteHeader(429)
	}))
	t.Cleanup(srv.Close)
	lg, logs := testLog()
	c := httpclient.New(httpclient.Options{Retry: httpclient.Retry{MaxAttempts: 3, MaxDelay: 5 * time.Second}, Log: lg})
	resp, err := c.Do(newReq(t, context.Background(), "GET", srv.URL, nil))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 429 || resp.Header.Get("Retry-After") != "120" || hits.Load() != 1 {
		t.Errorf("status=%d retry-after=%q hits=%d", resp.StatusCode, resp.Header.Get("Retry-After"), hits.Load())
	}
	if !strings.Contains(logs.String(), "reason=retry_after_too_long") {
		t.Errorf("the decision is not in the log:\n%s", logs.String())
	}
}

func TestTheWaitBetweenAttemptsDoublesWithJitterUpToTheMaximum(t *testing.T) {
	t.Parallel()
	clk := bitetest.NewClock()
	var d dialer
	c := httpclient.New(httpclient.Options{
		Transport: d.transport(100), Timeout: 24 * time.Hour, Clock: clk,
		Retry: httpclient.Retry{MaxAttempts: 6, BaseDelay: time.Second, MaxDelay: 5 * time.Second},
	})
	var err error
	waits := drive(t, clk, func() { _, err = c.Do(newReq(t, context.Background(), "GET", "http://127.0.0.1:1/", nil)) })
	if e := asError(t, err); e.Attempts != 6 || e.Reason != httpclient.ReasonAttemptsSpent {
		t.Errorf("Attempts=%d Reason=%q", e.Attempts, e.Reason)
	}
	full := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 5 * time.Second, 5 * time.Second}
	if len(waits) != len(full) {
		t.Fatalf("waits = %v, want %d of them", waits, len(full))
	}
	for i, w := range waits {
		if w < full[i]/2 || w > full[i] {
			t.Errorf("wait %d is %s, want between %s and %s", i+1, w, full[i]/2, full[i])
		}
	}
}

func TestACancelledContextEndsTheWaitBeforeTheNextAttempt(t *testing.T) {
	t.Parallel()
	var d dialer
	clk := bitetest.NewClock()
	c := httpclient.New(httpclient.Options{Transport: d.transport(100), Timeout: 24 * time.Hour, Clock: clk, Retry: httpclient.Retry{MaxAttempts: 3, BaseDelay: time.Minute, MaxDelay: time.Minute}})
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() {
		_, err := c.Do(newReq(t, ctx, "GET", "http://127.0.0.1:1/", nil))
		errc <- err
	}()
	for clk.Pending() == 0 {
		time.Sleep(time.Millisecond)
	}
	cancel()
	select {
	case err := <-errc:
		e := asError(t, err)
		if e.Reason != httpclient.ReasonContextDone || e.Sent || e.Attempts != 1 || !errors.Is(err, context.Canceled) {
			t.Errorf("Reason=%q Sent=%v Attempts=%d err=%v", e.Reason, e.Sent, e.Attempts, err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelling did not end the wait")
	}
}

func TestAWaitThatWouldPassTheContextsDeadlineIsNotStarted(t *testing.T) {
	t.Parallel()
	var d dialer
	c := httpclient.New(httpclient.Options{Transport: d.transport(100), Retry: httpclient.Retry{MaxAttempts: 3, BaseDelay: 10 * time.Second}})
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := c.Do(newReq(t, ctx, "GET", "http://127.0.0.1:1/", nil))
	e := asError(t, err)
	if e.Reason != httpclient.ReasonContextDone || e.Attempts != 1 || time.Since(start) > 2*time.Second {
		t.Errorf("Reason=%q Attempts=%d after %s; want context_done at once", e.Reason, e.Attempts, time.Since(start))
	}
}

func TestEveryRetryIsALogLineWithoutTheQueryOfTheURL(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(ok))
	t.Cleanup(srv.Close)
	var d dialer
	lg, logs := testLog()
	c := httpclient.New(httpclient.Options{Transport: d.transport(2), Retry: quick(3), Log: lg})
	resp, err := c.Do(newReq(t, context.Background(), "POST", srv.URL+"/pay?token=hunter2", strings.NewReader("x")))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	out := logs.String()
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 2 {
		t.Fatalf("%d log lines, want one for each retry:\n%s", len(lines), out)
	}
	for i, l := range lines {
		for _, want := range []string{"level=WARN", "httpclient: retrying", "method=POST", "/pay", fmt.Sprintf("attempt=%d", i+1), "max_attempts=3", "sent=false", "idempotent=false", "wait=", "err="} {
			if !strings.Contains(l, want) {
				t.Errorf("line %d lacks %q: %s", i+1, want, l)
			}
		}
	}
	if strings.Contains(out, "hunter2") {
		t.Errorf("the query reached the log:\n%s", out)
	}
}

// ---- limits

func TestAResponseBodyOverTheCapIsAnErrorAndNeverCut(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := 2000
		fmt.Sscan(r.URL.Query().Get("n"), &n)
		if r.URL.Query().Get("chunked") != "" {
			w.(http.Flusher).Flush() // no Content-Length
		}
		w.Write(bytes.Repeat([]byte("a"), n))
	}))
	t.Cleanup(srv.Close)
	c := httpclient.New(httpclient.Options{MaxResponseBody: 1000})
	read := func(query string) ([]byte, error) {
		resp, err := c.Do(newReq(t, context.Background(), "GET", srv.URL+query, nil))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		return io.ReadAll(resp.Body)
	}
	if b, err := read("?n=1000"); err != nil || len(b) != 1000 {
		t.Errorf("a body of exactly the cap: %d bytes, %v", len(b), err)
	}
	b, err := read("?n=1001&chunked=1")
	if !errors.Is(err, httpclient.ErrResponseTooLarge) || len(b) != 1000 {
		t.Errorf("a streamed body one byte over: %d bytes, %v; want 1000 bytes and ErrResponseTooLarge", len(b), err)
	}
	if err != nil && !strings.Contains(err.Error(), "Options.MaxResponseBody") {
		t.Errorf("the error does not name the option: %v", err)
	}
	b, err = read("?n=2000")
	if !errors.Is(err, httpclient.ErrResponseTooLarge) || len(b) != 0 {
		t.Errorf("a Content-Length over the cap: %d bytes, %v; want none and ErrResponseTooLarge", len(b), err)
	}
}

func TestTheStatusAndHeadersOfAResponseWithATooLargeBodyAreStillReadable(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Thing", "yes")
		w.WriteHeader(202)
		w.Write(bytes.Repeat([]byte("a"), 100))
	}))
	t.Cleanup(srv.Close)
	c := httpclient.New(httpclient.Options{MaxResponseBody: 10})
	resp, err := c.Do(newReq(t, context.Background(), "GET", srv.URL, nil))
	if err != nil || resp.StatusCode != 202 || resp.Header.Get("X-Thing") != "yes" {
		t.Fatalf("resp=%v err=%v", resp, err)
	}
	resp.Body.Close()
}

func TestARedirectIsTheResponseAndIsNotFollowed(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path == "/old" {
			http.Redirect(w, r, "/new", http.StatusTemporaryRedirect)
			return
		}
		w.WriteHeader(200)
	}))
	t.Cleanup(srv.Close)
	c := httpclient.New(httpclient.Options{Retry: quick(3)})
	resp, err := c.Do(newReq(t, context.Background(), "POST", srv.URL+"/old", strings.NewReader("x")))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 307 || resp.Header.Get("Location") != "/new" || hits.Load() != 1 {
		t.Errorf("status=%d location=%q hits=%d", resp.StatusCode, resp.Header.Get("Location"), hits.Load())
	}
}

func TestTheResponseKnowsTheRequestTheCallerMade(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(ok))
	t.Cleanup(srv.Close)
	c := httpclient.New(httpclient.Options{})
	req := newReq(t, context.Background(), "GET", srv.URL, nil)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.Request != req {
		t.Error("resp.Request is not the request given to Do")
	}
}

// ---- what Do refuses, the text of an error, the trace

func TestADoThatIsRefusedBeforeAnyAttemptIsAnErrorThatWasNotSent(t *testing.T) {
	t.Parallel()
	c := httpclient.New(httpclient.Options{Retry: quick(3)})
	bad := newReq(t, context.Background(), "GET", "http://example.com/", nil)
	bad.Header["Bad Name"] = []string{"x"}
	crlf := newReq(t, context.Background(), "GET", "http://example.com/", nil)
	crlf.Header.Set("X-A", "b\r\nInjected: 1")
	badMethod := newReq(t, context.Background(), "GET", "http://example.com/", nil)
	badMethod.Method = "GE T"
	cases := map[string]*http.Request{
		"a scheme that is not http or https": newReq(t, context.Background(), "GET", "ftp://example.com/", nil),
		"no host":                            newReq(t, context.Background(), "GET", "/relative", nil),
		"a method that is not a token":       badMethod,
		"a header name that is not a token":  bad,
		"a header value with a line break":   crlf,
		"a nil request":                      nil,
	}
	for name, req := range cases {
		_, err := c.Do(req)
		e := asError(t, err)
		if e.Sent || e.Attempts != 0 && req != nil || e.Reason != httpclient.ReasonPermanent {
			t.Errorf("%s: Sent=%v Attempts=%d Reason=%q", name, e.Sent, e.Attempts, e.Reason)
		}
	}
}

func TestTheErrorNamesTheURLWithoutItsQueryOrItsCredentials(t *testing.T) {
	t.Parallel()
	c := httpclient.New(httpclient.Options{})
	_, err := c.Do(newReq(t, context.Background(), "GET", "http://user:hunter2@"+closedAddr(t)+"/v1/items?api_key=sekret", nil))
	e := asError(t, err)
	if strings.Contains(e.URL, "hunter2") || strings.Contains(e.URL, "sekret") || !strings.HasSuffix(e.URL, "/v1/items") || e.Method != "GET" {
		t.Errorf("Method=%q URL=%q", e.Method, e.URL)
	}
	if strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "sekret") {
		t.Errorf("the text carries a secret: %v", err)
	}
}

func TestACallInsideATraceSendsTheSpanOfTheRequestItIsMadeFromAsTheParentOnEveryAttempt(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var got []string
	var state []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, r.Header.Get("Traceparent"))
		state = append(state, r.Header.Get("Tracestate"))
		n := len(got)
		mu.Unlock()
		if n == 1 {
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(200)
	}))
	t.Cleanup(srv.Close)
	tr, _ := observe.ParseTraceparent("00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	tr.Span = observe.SpanID{1, 2, 3, 4, 5, 6, 7, 8}
	tr.State = "vendor=1"
	ctx := observe.ContextWithTrace(context.Background(), tr)
	c := httpclient.New(httpclient.Options{Retry: quick(2)})
	resp, err := c.Do(newReq(t, ctx, "GET", srv.URL, nil))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if len(got) != 2 {
		t.Fatalf("%d requests", len(got))
	}
	for _, g := range got {
		if g != "00-4bf92f3577b34da6a3ce929d0e0e4736-0102030405060708-01" {
			t.Fatalf("traceparent %q is not the caller's trace, its span and its flags", g)
		}
	}
	if state[0] != "vendor=1" {
		t.Errorf("tracestate = %q", state[0])
	}
}

func TestATraceIsNotSentWhenTheCallerAlreadySetOneOrAskedForNone(t *testing.T) {
	t.Parallel()
	var last atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { last.Store(r.Header.Get("Traceparent")) }))
	t.Cleanup(srv.Close)
	tr, _ := observe.ParseTraceparent("00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	ctx := observe.ContextWithTrace(context.Background(), tr)
	do := func(o httpclient.Options, prepare func(*http.Request)) string {
		c := httpclient.New(o)
		req := newReq(t, ctx, "GET", srv.URL, nil)
		if prepare != nil {
			prepare(req)
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return last.Load().(string)
	}
	own := "00-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-bbbbbbbbbbbbbbbb-00"
	if got := do(httpclient.Options{}, func(r *http.Request) { r.Header.Set("Traceparent", own) }); got != own {
		t.Errorf("the caller's traceparent was replaced: %q", got)
	}
	if got := do(httpclient.Options{NoTraceparent: true}, nil); got != "" {
		t.Errorf("NoTraceparent still sent %q", got)
	}
	last.Store("")
	c := httpclient.New(httpclient.Options{})
	resp, err := c.Do(newReq(t, context.Background(), "GET", srv.URL, nil))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got := last.Load().(string); got != "" {
		t.Errorf("a call outside any trace sent %q", got)
	}
}

// ---- Registration

func TestNewRefusesAnOptionThatCannotWorkNamingTheLine(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		opt  httpclient.Options
		want string
	}{
		{"a negative timeout", httpclient.Options{Timeout: -1}, "Timeout is -1ns"},
		{"a negative dial timeout", httpclient.Options{DialTimeout: -1}, "DialTimeout is -1ns"},
		{"dial timeout with custom transport", httpclient.Options{DialTimeout: time.Second, Transport: http.DefaultTransport}, "DialTimeout is set together with Transport"},
		{"a negative max idle conns", httpclient.Options{MaxIdleConnsPerHost: -1}, "MaxIdleConnsPerHost is -1"},
		{"max idle conns with custom transport", httpclient.Options{MaxIdleConnsPerHost: 8, Transport: http.DefaultTransport}, "MaxIdleConnsPerHost is set together with Transport"},
		{"a negative cap", httpclient.Options{MaxResponseBody: -1}, "MaxResponseBody is -1"},
		{"a negative number of attempts", httpclient.Options{Retry: httpclient.Retry{MaxAttempts: -1}}, "Retry.MaxAttempts is -1"},
		{"eleven attempts", httpclient.Options{Retry: httpclient.Retry{MaxAttempts: 11}}, "Retry.MaxAttempts is 11"},
		{"a negative delay", httpclient.Options{Retry: httpclient.Retry{MaxAttempts: 3, BaseDelay: -1}}, "positive durations"},
		{"a delay with retries off", httpclient.Options{Retry: httpclient.Retry{BaseDelay: time.Second}}, "nothing is ever retried"},
		{"a delay with a single attempt", httpclient.Options{Retry: httpclient.Retry{MaxAttempts: 1, MaxDelay: time.Second}}, "nothing is ever retried"},
		{"a base above the maximum", httpclient.Options{Retry: httpclient.Retry{MaxAttempts: 3, BaseDelay: time.Minute}}, "above Retry.MaxDelay"},
		{"an idempotency header that is not a name", httpclient.Options{IdempotencyHeader: "Idempotency Key"}, "not a header name"},
	}
	for _, tc := range cases {
		func() {
			defer func() {
				r := recover()
				s, _ := r.(string)
				if !strings.Contains(s, "httpclient.New: ") || !strings.Contains(s, tc.want) {
					t.Errorf("%s: panic %q does not say %q", tc.name, r, tc.want)
				}
				if !regexp.MustCompile(`\n\tregistered at httpclient_test\.go:\d+$`).MatchString(s) {
					t.Errorf("%s: panic %q does not name the line", tc.name, s)
				}
			}()
			httpclient.New(tc.opt)
			t.Errorf("%s: no panic", tc.name)
		}()
	}
}

func TestAModuleImportsOnlyTheExportedCore(t *testing.T) {
	t.Parallel()
	for _, f := range []string{"httpclient.go", "error.go"} {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(src), "bites/internal") {
			t.Errorf("%s imports the core's internal packages (ADR 0070)", f)
		}
	}
}

// ---- the review's findings

// rtFunc is a RoundTripper that is a function.
type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// hangUpOnTheSecondRequest answers the first request it gets with a 200 and hangs up after reading the
// second, as a server whose idle timeout raced the request does on a connection the client reused. The
// third and the later ones are answered 200.
func hangUpOnTheSecondRequest() (http.Handler, *atomic.Int32) {
	var seen atomic.Int32
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		if seen.Add(1) == 2 {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				conn.Close()
			}
			return
		}
		w.WriteHeader(200)
	}), &seen
}

func TestARequestThatIsNotIdempotentIsNeverWrittenASecondTimeByTheTransport(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		method string
		body   string
		ctx    func(context.Context) context.Context
		header [2]string
	}{
		{"a GET declared not idempotent", "GET", "", func(c context.Context) context.Context { return httpclient.Idempotent(c, false) }, [2]string{}},
		{"a POST with an X-Idempotency-Key the client does not name", "POST", "x", nil, [2]string{"X-Idempotency-Key", "k1"}},
		{"a POST with an Idempotency-Key declared not idempotent", "POST", "x", func(c context.Context) context.Context { return httpclient.Idempotent(c, false) }, [2]string{"Idempotency-Key", "k1"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, seen := hangUpOnTheSecondRequest()
			srv := httptest.NewServer(h)
			t.Cleanup(srv.Close)
			c := httpclient.New(httpclient.Options{}) // one connection, reused, retries off
			ctx := context.Background()
			if tc.ctx != nil {
				ctx = tc.ctx(ctx)
			}
			do := func() (*http.Response, error) {
				var body io.Reader
				if tc.body != "" {
					body = strings.NewReader(tc.body)
				}
				req := newReq(t, ctx, tc.method, srv.URL, body)
				if tc.header[0] != "" {
					req.Header.Set(tc.header[0], tc.header[1])
				}
				return c.Do(req)
			}
			resp, err := do() // warms the connection
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			_, err = do()
			e := asError(t, err)
			if !e.Sent || e.Reason != httpclient.ReasonSentNotIdempotent || e.Attempts != 1 {
				t.Errorf("Sent=%v Reason=%q Attempts=%d: %v", e.Sent, e.Reason, e.Attempts, err)
			}
			time.Sleep(50 * time.Millisecond) // a second write, if one was let through, has arrived by now
			if n := seen.Load(); n != 2 {
				t.Errorf("the server was sent %d requests, want 2 (the warm-up and the one that was lost): the transport wrote a request that is not idempotent again", n)
			}
		})
	}
}

func TestAnIdempotentRequestTheTransportWritesAgainIsLoggedNotHidden(t *testing.T) {
	t.Parallel()
	h, seen := hangUpOnTheSecondRequest()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	lg, logs := testLog()
	c := httpclient.New(httpclient.Options{Log: lg})
	for i := 0; i < 2; i++ {
		resp, err := c.Do(newReq(t, context.Background(), "GET", srv.URL, nil))
		if err != nil {
			t.Fatalf("call %d: %v", i+1, err)
		}
		resp.Body.Close()
	}
	if seen.Load() != 3 {
		t.Fatalf("the server saw %d requests, want 3: net/http should have repeated the GET itself", seen.Load())
	}
	if !strings.Contains(logs.String(), "the transport sent the request again on a new connection") {
		t.Errorf("the repeat net/http made is not in the log:\n%s", logs.String())
	}
}

func TestATransportThatFiresNoTraceHookGivesNoEvidenceSoAnErrorIsSent(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	rt := rtFunc(func(*http.Request) (*http.Response, error) { calls.Add(1); return nil, io.ErrUnexpectedEOF })
	c := httpclient.New(httpclient.Options{Transport: rt, Retry: quick(3)})
	_, err := c.Do(newReq(t, context.Background(), "POST", "http://example.invalid/pay", strings.NewReader("x")))
	e := asError(t, err)
	if !e.Sent || e.Reason != httpclient.ReasonSentNotIdempotent || e.Attempts != 1 || calls.Load() != 1 {
		t.Errorf("Sent=%v Reason=%q Attempts=%d calls=%d; want sent, sent_not_idempotent, 1, 1", e.Sent, e.Reason, e.Attempts, calls.Load())
	}
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("the transport's error is lost: %v", err)
	}
}

func TestATransportThatWrapsAnHTTPTransportStillShowsWhatWasNotSent(t *testing.T) {
	t.Parallel()
	var d dialer
	inner := d.transport(2)
	wrapper := rtFunc(func(r *http.Request) (*http.Response, error) {
		r.Header.Set("X-Wrapped", "1")
		return inner.RoundTrip(r)
	})
	srv := httptest.NewServer(http.HandlerFunc(ok))
	t.Cleanup(srv.Close)
	c := httpclient.New(httpclient.Options{Transport: wrapper, Retry: quick(3)})
	resp, err := c.Do(newReq(t, context.Background(), "POST", srv.URL, strings.NewReader("x")))
	if err != nil {
		t.Fatalf("a refused dial through a wrapping transport was not seen as not sent: %v", err)
	}
	resp.Body.Close()
	if d.calls.Load() != 3 {
		t.Errorf("dials=%d, want 3", d.calls.Load())
	}
}

func TestAHeadResponseWithALargeContentLengthIsNotOverTheCap(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "5000")
		w.WriteHeader(200)
	}))
	t.Cleanup(srv.Close)
	c := httpclient.New(httpclient.Options{MaxResponseBody: 1000})
	resp, err := c.Do(newReq(t, context.Background(), "HEAD", srv.URL, nil))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if b, err := io.ReadAll(resp.Body); err != nil || len(b) != 0 {
		t.Errorf("a HEAD answer's body: %d bytes, %v; want none and no error", len(b), err)
	}
	if resp.ContentLength != 5000 {
		t.Errorf("ContentLength = %d, the header's 5000 is what a HEAD is for", resp.ContentLength)
	}
}

func TestA304WithAContentLengthIsNotOverTheCap(t *testing.T) {
	t.Parallel()
	addr := rawServer(t, func(c net.Conn) {
		buf := make([]byte, 4096)
		c.Read(buf)
		io.WriteString(c, "HTTP/1.1 304 Not Modified\r\nContent-Length: 5000\r\n\r\n")
		c.Close()
	})
	c := httpclient.New(httpclient.Options{MaxResponseBody: 1000})
	resp, err := c.Do(newReq(t, context.Background(), "GET", "http://"+addr, nil))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if b, err := io.ReadAll(resp.Body); err != nil || len(b) != 0 {
		t.Errorf("a 304's body: %d bytes, %v; want none and no error", len(b), err)
	}
}

func TestARequestBuiltByHandWithNoHeaderIsSentWithAndWithoutATrace(t *testing.T) {
	t.Parallel()
	var got atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got.Store(r.Header.Get("Traceparent")) }))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	c := httpclient.New(httpclient.Options{})
	tr, _ := observe.ParseTraceparent("00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	for name, ctx := range map[string]context.Context{"no trace": context.Background(), "a trace": observe.ContextWithTrace(context.Background(), tr)} {
		req := (&http.Request{Method: "GET", URL: u}).WithContext(ctx) // Header is nil
		resp, err := c.Do(req)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		resp.Body.Close()
		if has := got.Load().(string) != ""; has != (name == "a trace") {
			t.Errorf("%s: traceparent sent = %v", name, has)
		}
	}
}

// closeSpy is a request body that says whether it was closed.
type closeSpy struct {
	io.Reader
	closed atomic.Bool
}

func (c *closeSpy) Close() error { c.closed.Store(true); return nil }

func TestARequestRefusedBeforeAnyAttemptHasItsBodyClosed(t *testing.T) {
	t.Parallel()
	c := httpclient.New(httpclient.Options{})
	for name, mk := range map[string]func(b io.ReadCloser) *http.Request{
		"a scheme that is not http": func(b io.ReadCloser) *http.Request {
			return newReq(t, context.Background(), "POST", "ftp://example.com/", b)
		},
		"a header the transport refuses": func(b io.ReadCloser) *http.Request {
			r := newReq(t, context.Background(), "POST", "http://example.com/", b)
			r.Header.Set("X-A", "a\x01b")
			return r
		},
		"no URL": func(b io.ReadCloser) *http.Request { return &http.Request{Method: "POST", Body: b} },
	} {
		spy := &closeSpy{Reader: strings.NewReader("x")}
		_, err := c.Do(mk(spy))
		e := asError(t, err)
		if e.Reason != httpclient.ReasonPermanent || e.Sent {
			t.Errorf("%s: Reason=%q Sent=%v", name, e.Reason, e.Sent)
		}
		if !spy.closed.Load() {
			t.Errorf("%s: the body was not closed", name)
		}
	}
}

func TestAWaitEndedByTheContextKeepsTheLastAttemptsErrorAndTheContextsBoth(t *testing.T) {
	t.Parallel()
	var d dialer
	clk := bitetest.NewClock()
	attemptDone := make(chan struct{})
	c := httpclient.New(httpclient.Options{
		Transport: d.transport(100),
		Timeout:   24 * time.Hour,
		Clock:     clk,
		Retry:     httpclient.Retry{MaxAttempts: 3, BaseDelay: time.Minute, MaxDelay: time.Minute},
		Observe: func(ctx context.Context, _ *http.Request, n int) (context.Context, func(*http.Response, error)) {
			return ctx, func(*http.Response, error) {
				if n == 1 {
					close(attemptDone)
				}
			}
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() {
		_, err := c.Do(newReq(t, ctx, "GET", "http://127.0.0.1:1/", nil))
		errc <- err
	}()
	// Wait until attempt 1 has finished (stopping its attempt timeout timer) and the retry wait
	// timer is pending on clk, so cancel cannot fire before attempt 1 fails with ECONNREFUSED.
	<-attemptDone
	for clk.Pending() == 0 {
		time.Sleep(time.Millisecond)
	}
	cancel()
	err := <-errc
	e := asError(t, err)
	if e.Reason != httpclient.ReasonContextDone {
		t.Fatalf("Reason=%q", e.Reason)
	}
	if !errors.Is(err, syscall.ECONNREFUSED) || !errors.Is(err, context.Canceled) {
		t.Errorf("the error lost the last attempt's cause or the context's: %v", err)
	}
	if e.Sent {
		t.Error("Sent is true although every attempt was refused")
	}
}

func TestAnErrorNoRetryCanFixIsNotRetried(t *testing.T) {
	t.Parallel()
	c := httpclient.New(httpclient.Options{Retry: quick(4)})
	_, err := c.Do(newReq(t, context.Background(), "GET", "http://127.0.0.1:99999/", nil))
	e := asError(t, err)
	if e.Reason != httpclient.ReasonPermanent || e.Attempts != 1 || e.Sent {
		t.Errorf("an invalid port: Reason=%q Attempts=%d Sent=%v; want permanent after 1 attempt, not sent", e.Reason, e.Attempts, e.Sent)
	}
	for _, v := range []string{"a\x01b", "a\x7fb", "a\x00b"} {
		req := newReq(t, context.Background(), "GET", "http://127.0.0.1:1/", nil)
		req.Header.Set("X-A", v)
		_, err := c.Do(req)
		e := asError(t, err)
		if e.Reason != httpclient.ReasonPermanent || e.Attempts != 0 || e.Sent {
			t.Errorf("header value %q: Reason=%q Attempts=%d Sent=%v; want permanent before any attempt", v, e.Reason, e.Attempts, e.Sent)
		}
	}
}

func TestObserveIsCalledForEachAttemptAndTheTraceItReturnsIsTheOneSent(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, r.Header.Get("Traceparent"))
		n := len(got)
		mu.Unlock()
		if n == 1 {
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(200)
	}))
	t.Cleanup(srv.Close)
	tr, _ := observe.ParseTraceparent("00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	ctx := observe.ContextWithTrace(context.Background(), tr)
	var attempts []int
	var statuses []int
	c := httpclient.New(httpclient.Options{
		Retry: quick(2),
		Observe: func(ctx context.Context, req *http.Request, attempt int) (context.Context, func(*http.Response, error)) {
			attempts = append(attempts, attempt)
			own := tr
			own.Span = observe.SpanID{byte(attempt), 2, 3, 4, 5, 6, 7, 8}
			return observe.ContextWithTrace(ctx, own), func(resp *http.Response, err error) {
				if err != nil {
					t.Errorf("attempt %d failed: %v", attempt, err)
					return
				}
				statuses = append(statuses, resp.StatusCode)
			}
		},
	})
	resp, err := c.Do(newReq(t, ctx, "GET", srv.URL, nil))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if !slices.Equal(attempts, []int{1, 2}) || !slices.Equal(statuses, []int{503, 200}) {
		t.Errorf("attempts %v statuses %v", attempts, statuses)
	}
	want := []string{"00-4bf92f3577b34da6a3ce929d0e0e4736-0102030405060708-01", "00-4bf92f3577b34da6a3ce929d0e0e4736-0202030405060708-01"}
	if !slices.Equal(got, want) {
		t.Errorf("traceparents %q, want %q", got, want)
	}
}

func TestObserveIsToldOfAnAttemptThatFailedAndNoTraceparentStillSendsNone(t *testing.T) {
	t.Parallel()
	var failed error
	var asked atomic.Int32
	c := httpclient.New(httpclient.Options{
		NoTraceparent: true,
		Observe: func(ctx context.Context, req *http.Request, attempt int) (context.Context, func(*http.Response, error)) {
			asked.Add(1)
			return ctx, func(_ *http.Response, err error) { failed = err }
		},
	})
	_, err := c.Do(newReq(t, context.Background(), "GET", "http://"+closedAddr(t)+"/", nil))
	if err == nil || failed == nil || asked.Load() != 1 {
		t.Errorf("err %v, observed failure %v, asked %d times", err, failed, asked.Load())
	}
}

func TestAURLWithUserAndPasswordIsSentAsBasicAuthOnEveryAttempt(t *testing.T) {
	for _, tc := range []struct{ name, userinfo, own, want string }{
		{"both", "ada:p%40ss@", "", "Basic " + base64.StdEncoding.EncodeToString([]byte("ada:p@ss"))},
		{"no password", "ada@", "", "Basic " + base64.StdEncoding.EncodeToString([]byte("ada:"))},
		{"an Authorization of the caller's own wins", "ada:pass@", "Bearer t", "Bearer t"},
		{"none", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var seen []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if seen = append(seen, r.Header.Get("Authorization")); len(seen) == 1 {
					w.WriteHeader(503)
				}
			}))
			defer srv.Close()
			lg, log := testLog()
			c := httpclient.New(httpclient.Options{Retry: quick(2), Log: lg})
			req := newReq(t, t.Context(), "GET", strings.Replace(srv.URL, "http://", "http://"+tc.userinfo, 1), nil)
			if tc.own != "" {
				req.Header.Set("Authorization", tc.own)
			}
			resp, err := c.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if len(seen) != 2 || seen[0] != tc.want || seen[1] != tc.want {
				t.Fatalf("the server saw %q, want %q twice", seen, tc.want)
			}
			if req.Header.Get("Authorization") != tc.own {
				t.Fatal("the caller's request was changed")
			}
			if s := log.String(); strings.Contains(s, "ada") || strings.Contains(s, "pass") {
				t.Fatalf("the log names the credentials: %s", s)
			}
		})
	}
}

func TestARoundTripperThatReturnsANilBodyIsAnEmptyBody(t *testing.T) {
	c := httpclient.New(httpclient.Options{Transport: rtFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{}}, nil
	})})
	resp, err := c.Do(newReq(t, t.Context(), "GET", "http://fake.test/", nil))
	if err != nil {
		t.Fatal(err)
	}
	if b, err := io.ReadAll(resp.Body); err != nil || len(b) != 0 {
		t.Fatalf("%q %v", b, err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}
}
