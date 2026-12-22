package httpclient_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/httpclient"
)

// The rows of the boundary table (issue #215) for the numbers of Options and Retry. DialTimeout
// and MaxIdleConnsPerHost are in boundary_internal_test.go.

// answering is a Transport that answers every request with status, header and a body of n bytes,
// saying its length or not, and counts the requests.
func answering(status int, header http.Header, n int64, declared bool) (rtFunc, *atomic.Int32) {
	seen := new(atomic.Int32)
	return func(r *http.Request) (*http.Response, error) {
		seen.Add(1)
		length := int64(-1)
		if declared {
			length = n
		}
		return &http.Response{StatusCode: status, Header: header.Clone(), ContentLength: length, Body: io.NopCloser(io.LimitReader(zeros{}, n)), Request: r}, nil
	}, seen
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

func get(t *testing.T, ctx context.Context) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, "GET", "http://test/x", nil)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

// read does a GET and returns how many bytes of the body arrived and the error that ended them.
func read(t *testing.T, c *httpclient.Client) (int64, error) {
	t.Helper()
	res, err := c.Do(get(t, context.Background()))
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	return io.Copy(io.Discard, res.Body)
}

// Options.MaxResponseBody: "the most bytes a Client reads of a response body, 10 MiB when zero. A
// body that is larger is not cut: reading it returns ... ErrResponseTooLarge ..., at once when
// the Content-Length says so, else at the byte past the limit."
func TestOptionsMaxResponseBodyHoldsAtItAndOnePastIt(t *testing.T) {
	for _, m := range []struct{ set, stated int64 }{{1, 1}, {0, 10 << 20}, {64 << 20, 64 << 20}, {math.MaxInt64, math.MaxInt64}} {
		for _, declared := range []bool{true, false} {
			name := "MaxResponseBody " + strconv.FormatInt(m.stated, 10) + ", a chunked answer"
			if declared {
				name = "MaxResponseBody " + strconv.FormatInt(m.stated, 10) + ", an answer with a Content-Length"
			}
			t.Run(name, func(t *testing.T) {
				open := func(n int64) *httpclient.Client {
					rt, _ := answering(200, http.Header{}, n, declared)
					return httpclient.New(httpclient.Options{Transport: rt, MaxResponseBody: m.set})
				}
				at := min(m.stated, 11<<20)
				if n, err := read(t, open(at)); n != at || err != nil {
					t.Fatalf("a body of %d bytes under MaxResponseBody %d: read %d, %v", at, m.stated, n, err)
				}
				if at < m.stated {
					return // the default and a small one are read whole; a larger body than 11 MiB is not sent
				}
				n, err := read(t, open(m.stated+1))
				if !errors.Is(err, httpclient.ErrResponseTooLarge) || n > m.stated || (declared && n != 0) {
					t.Fatalf("a body one byte past MaxResponseBody %d: read %d, %v", m.stated, n, err)
				}
			})
		}
	}
}

// Retry.MaxAttempts: "the number of attempts of a call, the first included, 2 to 10. 0 or 1 is
// one attempt, no retries. More than 10 is refused".
func TestRetryMaxAttemptsHoldsAtItAndOnePastIt(t *testing.T) {
	for _, m := range []struct{ set, stated int }{{0, 1}, {1, 1}, {2, 2}, {10, 10}} {
		t.Run("MaxAttempts "+strconv.Itoa(m.set), func(t *testing.T) {
			rt, seen := answering(503, http.Header{}, 0, true)
			r := httpclient.Retry{MaxAttempts: m.set}
			if m.set > 1 {
				r.BaseDelay, r.MaxDelay = time.Microsecond, time.Microsecond
			}
			c := httpclient.New(httpclient.Options{Transport: rt, Retry: r, Log: slog.New(slog.DiscardHandler)})
			res, err := c.Do(get(t, context.Background()))
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if int(seen.Load()) != m.stated {
				t.Fatalf("MaxAttempts %d made %d attempts, want %d", m.set, seen.Load(), m.stated)
			}
		})
	}
	for _, set := range []int{-1, 11, math.MaxInt} {
		t.Run("MaxAttempts "+strconv.Itoa(set)+" is refused", func(t *testing.T) {
			if !refused(func() { httpclient.New(httpclient.Options{Retry: httpclient.Retry{MaxAttempts: set}}) }) {
				t.Fatalf("MaxAttempts %d was accepted", set)
			}
		})
	}
}

func refused(f func()) (yes bool) {
	defer func() { yes = recover() != nil }()
	f()
	return false
}

// Retry.MaxDelay: "the longest wait between two attempts, 10 seconds when zero, and the longest
// Retry-After the client honours".
func TestRetryMaxDelayHoldsAtItAndOnePastIt(t *testing.T) {
	for _, m := range []struct {
		set    time.Duration
		stated time.Duration
	}{{0, 10 * time.Second}, {time.Second, time.Second}, {time.Hour, time.Hour}, {math.MaxInt64, math.MaxInt64}} {
		t.Run("MaxDelay "+m.stated.String(), func(t *testing.T) {
			// The longest Retry-After the client can read is 2^31 seconds.
			asked := int64(min(m.stated/time.Second, 1<<31))
			for _, over := range []int64{0, 1} {
				if over == 1 && int64(m.stated/time.Second) >= 1<<31 {
					continue
				}
				clk := bitetest.NewClock()
				rt, seen := answering(429, http.Header{"Retry-After": {strconv.FormatInt(asked+over, 10)}}, 0, true)
				c := httpclient.New(httpclient.Options{Transport: rt, Clock: clk, Log: slog.New(slog.DiscardHandler),
					Retry: httpclient.Retry{MaxAttempts: 2, BaseDelay: time.Millisecond, MaxDelay: m.set}})
				done := make(chan error, 1)
				go func() {
					res, err := c.Do(get(t, context.Background()))
					if err == nil {
						res.Body.Close()
					}
					done <- err
				}()
				if over == 1 {
					select {
					case err := <-done:
						if err != nil || seen.Load() != 1 {
							t.Fatalf("Retry-After one second past MaxDelay %v: %d attempts, %v", m.stated, seen.Load(), err)
						}
					case <-time.After(5 * time.Second):
						t.Fatalf("Retry-After one second past MaxDelay %v was waited for", m.stated)
					}
					continue
				}
				// The client is waiting: move the clock by what it was asked to wait.
				deadline := time.After(5 * time.Second)
				for {
					select {
					case err := <-done:
						if err != nil || seen.Load() != 2 {
							t.Fatalf("Retry-After of MaxDelay %v: %d attempts, %v, want 2", m.stated, seen.Load(), err)
						}
					case <-deadline:
						t.Fatalf("Retry-After of MaxDelay %v: %d attempts after its wait", m.stated, seen.Load())
					default:
						time.Sleep(time.Millisecond)
						clk.Advance(time.Duration(asked) * time.Second)
						continue
					}
					break
				}
			}
		})
	}
}

// Retry.BaseDelay: "the wait before the second attempt ... The wait doubles for each attempt
// after, up to MaxDelay". Doubling a long wait must not wrap.
func TestRetryBaseDelayHoldsAtItsLongest(t *testing.T) {
	clk := bitetest.NewClock()
	rt, seen := answering(503, http.Header{}, 0, true)
	c := httpclient.New(httpclient.Options{Transport: rt, Clock: clk, Log: slog.New(slog.DiscardHandler),
		Retry: httpclient.Retry{MaxAttempts: 3, BaseDelay: math.MaxInt64/2 + 1, MaxDelay: math.MaxInt64}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				done <- errors.New("the call panicked")
				panic(r)
			}
		}()
		_, err := c.Do(get(t, ctx))
		done <- err
	}()
	// The second attempt follows the first wait; the second wait is twice as long, stopped at
	// MaxDelay, so no third attempt is made however the clock moves here.
	for deadline := time.Now().Add(5 * time.Second); seen.Load() < 2; {
		if time.Now().After(deadline) {
			t.Fatalf("%d attempts after waiting BaseDelay", seen.Load())
		}
		time.Sleep(time.Millisecond)
		clk.Advance(math.MaxInt64/2 + 1)
	}
	time.Sleep(10 * time.Millisecond)
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("the call ended with %v, want the context's end during the second wait", err)
	}
}

// Options.Timeout: "bounds each attempt ... It is 30 seconds when zero and never none".
func TestOptionsTimeoutHoldsAtItAndOnePastIt(t *testing.T) {
	for _, m := range []struct{ set, stated time.Duration }{{0, 30 * time.Second}, {time.Millisecond, time.Millisecond}, {time.Hour, time.Hour}, {math.MaxInt64, math.MaxInt64}} {
		t.Run("Timeout "+m.stated.String(), func(t *testing.T) {
			clk := bitetest.NewClock()
			started := make(chan struct{})
			answer := make(chan struct{})
			rt := rtFunc(func(r *http.Request) (*http.Response, error) {
				close(started)
				select {
				case <-r.Context().Done():
					return nil, context.Cause(r.Context())
				case <-answer:
					return &http.Response{StatusCode: 200, Header: http.Header{}, Body: http.NoBody, Request: r}, nil
				}
			})
			c := httpclient.New(httpclient.Options{Transport: rt, Clock: clk, Timeout: m.set, Log: slog.New(slog.DiscardHandler)})
			done := make(chan error, 1)
			go func() {
				res, err := c.Do(get(t, context.Background()))
				if err == nil {
					res.Body.Close()
				}
				done <- err
			}()
			<-started
			clk.Advance(min(m.stated-time.Microsecond, 1000*time.Hour))
			select {
			case err := <-done:
				t.Fatalf("the attempt ended before Timeout %v: %v", m.stated, err)
			case <-time.After(5 * time.Millisecond):
			}
			if m.stated > 1000*time.Hour {
				close(answer)
				if err := <-done; err != nil {
					t.Fatalf("Timeout %v: the answer was %v", m.stated, err)
				}
				return
			}
			clk.Advance(time.Microsecond)
			select {
			case err := <-done:
				if err == nil {
					t.Fatalf("the attempt succeeded after Timeout %v", m.stated)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("the attempt outlived Timeout %v", m.stated)
			}
		})
	}
}
