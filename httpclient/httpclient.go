// Package httpclient is an outbound HTTP client over net/http whose every failure says whether the
// request was sent (ADR 0097).
//
// A call that fails before its request was written, a refused connection or a name that does not
// resolve, is safe to repeat. A call that fails after, a connection lost or a response that did not
// come, is ambiguous: the server may have acted on it, and repeating a POST that charges can charge
// twice. Client.Do returns an *Error for every failure, whose Sent field says which of the two it
// was, and retries only as far as that allows:
//
//   - Retries are off until Options.Retry.MaxAttempts turns them on, and then bounded, with a
//     back-off that doubles, has jitter, honours Retry-After and never passes the context's deadline.
//   - A request that was not sent is retried. A request that was sent is retried only when it is
//     idempotent: a GET, HEAD, OPTIONS or TRACE, one that carries an Idempotency-Key header, or one
//     declared with Idempotent(ctx, true). Otherwise the call returns an *Error with Sent true and
//     the reason, which says what to change.
//   - A request with a body is retried only when the body can be replayed (Request.GetBody).
//   - A 429, 502, 503 or 504 is retried on the same terms; no other status is, a 4xx above all.
//   - Every attempt has a timeout, the body of a response is capped, and a redirect is not followed.
//   - Every retry is a log line, and a request made inside a bites request carries its trace.
//
// JSON is the typed call beside Do: it decodes a 2xx into a type and returns a *StatusError, with the
// problem+json body of a bites service, for any other status. Use Do for what is not a JSON answer.
//
// It does not keep a circuit breaker (ADR 0097 says why and when). Its only dependency is the core
// of bites, for the logger and the trace of a request. Make a Client with New and share it: it is
// safe for concurrent use and holds the connection pool of its Transport.
package httpclient

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptrace"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/observe"
)

const (
	defaultMaxIdlePerHost = 32
	defaultTimeout        = 30 * time.Second
	defaultMaxBody        = 10 << 20
	defaultBaseDelay      = 200 * time.Millisecond
	defaultMaxDelay       = 10 * time.Second
	maxAttemptsCeiling    = 10
	defaultIdemHeader     = "Idempotency-Key"
	drainLimit            = 64 << 10 // what is read from a response being retried, so its connection is reused
)

// Options configure a Client. The zero value is a client with a 30 second timeout for each attempt,
// a 10 MiB cap on a response body and no retries.
type Options struct {
	// Transport makes the requests. Nil means a clone of http.DefaultTransport with
	// MaxIdleConnsPerHost raised from 2 to 32 (or Options.MaxIdleConnsPerHost when set) and
	// Options.DialTimeout applied when set, so the client has a connection pool of its own,
	// keeps idle connections to a host instead of dialling and handshaking again, and honours
	// the proxy environment variables. A Transport given is used as it is and is the caller's to
	// close; note that cloning http.DefaultTransport leaves MaxIdleConnsPerHost at Go's default
	// of 2, so set it on your Transport or leave Transport nil and use DialTimeout and
	// MaxIdleConnsPerHost here.
	//
	// Whether a request was sent is read from net/http's httptrace hooks, which an *http.Transport
	// fires and a RoundTripper that wraps one passes on through the request's context. A
	// RoundTripper that fires none (a fake, or one with a connection handling of its own) gives no
	// evidence, so for it every error is Sent true, except one it returns before ever being
	// asked to connect: there is nothing to tell "refused" from "lost", and "may have" is what
	// the error must say when it cannot tell.
	Transport http.RoundTripper
	// DialTimeout bounds opening each TCP connection on the default transport, 30 seconds when
	// zero. Lower it (for example 500 ms on a LAN) so an unreachable host fails fast without
	// cloning http.DefaultTransport by hand. Refused when negative or when Transport is set,
	// since a custom Transport uses its own DialContext.
	DialTimeout time.Duration
	// MaxIdleConnsPerHost is the most idle connections kept per host on the default transport,
	// 32 when zero. Refused when negative or when Transport is set, since a custom Transport
	// uses its own pool settings.
	MaxIdleConnsPerHost int
	// Timeout bounds each attempt, from the start of the request to the last byte of its response
	// body being read or the body being closed. It is 30 seconds when zero and never none: for a
	// longer transfer, give a larger value. The whole call, retries and waits included, is bounded
	// by the request's context. An attempt that times out has Sent true when the request's head was
	// written, since the server may be working on it.
	Timeout time.Duration
	// MaxResponseBody is the most bytes a Client reads of a response body, 10 MiB when zero. A body
	// that is larger is not cut: reading it returns an error for which
	// errors.Is(err, ErrResponseTooLarge) is true, at once when the Content-Length says so, else at
	// the byte past the limit. Raise it for a download.
	MaxResponseBody int64
	// Retry turns retries on and bounds them. The zero value is no retries.
	Retry Retry
	// IdempotencyHeader is the request header whose presence makes a request idempotent:
	// "Idempotency-Key" when empty, which is the header bites' Idempotency middleware reads. Give
	// "X-Idempotency-Key" or another when the API called uses it.
	IdempotencyHeader string
	// NoTraceparent stops the client from sending the trace of the request it is called from. By
	// default a call whose context carries a trace (observe.TraceFrom: the context of a handler)
	// sends a traceparent header, and a tracestate, that name the span of the request it is made
	// from as the parent of the service called, unless the request already has a traceparent. The
	// client records no span of its own: give Observe to have one recorded for each attempt, and
	// that span is then the one the header names. Set NoTraceparent for an API of another
	// organisation that should not see the trace id.
	NoTraceparent bool
	// Observe, when not nil, is called at the start of every attempt, the retries included, with
	// the request's context, the request of the attempt (read it, do not change it or read its
	// body) and the attempt's number, 1 for the first. It returns the context to read the trace
	// from, and a function the client calls once, when the attempt's response headers have
	// arrived (resp is that response, err nil) or the attempt failed (resp nil, err what the
	// attempt failed with, before the client has decided on a retry). It is for recording a client span:
	// otelbites.HTTPClient(otelbites.Config{...}) is that function, and a trace it puts in the
	// returned context with observe.ContextWithTrace is the one sent as the traceparent, so the
	// service called takes the span recorded here as its parent. A context derived from the one
	// given still carries the request's trace, which is then sent, as with a nil Observe. The returned context only carries the trace: the
	// attempt's timeout and cancellation stay the client's. Nil records nothing. A nil function is
	// taken as one that does nothing. It runs on the caller's goroutine, once for each attempt, so
	// keep it quick; a panic in it is a panic of the call.
	Observe func(ctx context.Context, req *http.Request, attempt int) (context.Context, func(resp *http.Response, err error))
	// Log is where retries are logged. Nil means bites.Logger(ctx) of the request's context, which
	// is the application's logger with the request's id, method and route inside a handler, and
	// slog.Default() elsewhere.
	Log *slog.Logger
	// Clock is the clock the attempt timeout and the waits between attempts run on. Nil means the
	// real clock; a test gives the bitetest.Clock it moves, so no test waits.
	Clock bites.Clock
}

// Retry bounds the retries of a Client. A zero Retry is no retries: every call is one attempt.
type Retry struct {
	// MaxAttempts is the number of attempts of a call, the first included, 2 to 10. 0 or 1 is one
	// attempt, no retries. More than 10 is refused: a call that fails ten times is not waiting for
	// luck.
	MaxAttempts int
	// BaseDelay is the wait before the second attempt, 200 ms when zero. The wait doubles for each
	// attempt after, up to MaxDelay, and is then lowered by a random part of its half, so
	// clients that failed together do not return together: it is between half of the doubled wait
	// and the whole of it.
	BaseDelay time.Duration
	// MaxDelay is the longest wait between two attempts, 10 seconds when zero, and the longest
	// Retry-After the client honours: a server that asks for more is not waited for, and the call
	// returns its response (a 429 or 503) with a log line saying so. It must not be below
	// BaseDelay.
	MaxDelay time.Duration
}

// Client makes requests whose failures say whether the request was sent. Make one with New; the
// zero value is not usable. It is safe for concurrent use.
type Client struct {
	opt      Options
	rt       http.RoundTripper
	clk      bites.Clock // nil is the real clock
	timeout  time.Duration
	maxBody  int64
	attempts int
	base     time.Duration
	maxDelay time.Duration
	header   string
	tracing  bool // the transport is one whose httptrace hooks are known to fire
}

// New returns a Client. It panics, `httpclient.New: <reason>` and `registered at file.go:N` on the
// next line, when Timeout or MaxResponseBody is negative, Retry.MaxAttempts is negative or over 10,
// a Retry delay is negative or given while MaxAttempts is below 2 (it would be ignored), MaxDelay is
// below BaseDelay, or IdempotencyHeader is not a valid header name.
func New(o Options) *Client {
	_, file, line, _ := runtime.Caller(1)
	where := fmt.Sprintf("%s:%d", filepath.Base(file), line)
	fail := func(format string, args ...any) {
		panic(fmt.Sprintf("httpclient.New: %s\n\tregistered at %s", fmt.Sprintf(format, args...), where))
	}
	if o.Timeout < 0 {
		fail("Timeout is %s; give a positive duration, or leave it zero for 30 seconds", o.Timeout)
	}
	if o.DialTimeout < 0 {
		fail("DialTimeout is %s; give a positive duration, or leave it zero for 30 seconds", o.DialTimeout)
	}
	if o.DialTimeout > 0 && o.Transport != nil {
		fail("DialTimeout is set together with Transport, so DialTimeout would be ignored: set DialContext on your Transport, or leave Transport nil")
	}
	if o.MaxIdleConnsPerHost < 0 {
		fail("MaxIdleConnsPerHost is %d; give a positive count, or leave it zero for 32", o.MaxIdleConnsPerHost)
	}
	if o.MaxIdleConnsPerHost > 0 && o.Transport != nil {
		fail("MaxIdleConnsPerHost is set together with Transport, so MaxIdleConnsPerHost would be ignored: set MaxIdleConnsPerHost on your Transport, or leave Transport nil")
	}
	if o.MaxResponseBody < 0 {
		fail("MaxResponseBody is %d; give a positive number of bytes, or leave it zero for 10 MiB", o.MaxResponseBody)
	}
	r := o.Retry
	if r.MaxAttempts < 0 || r.MaxAttempts > maxAttemptsCeiling {
		fail("Retry.MaxAttempts is %d; give 2 to %d attempts, or 0 for none", r.MaxAttempts, maxAttemptsCeiling)
	}
	if r.BaseDelay < 0 || r.MaxDelay < 0 {
		fail("Retry.BaseDelay and Retry.MaxDelay are %s and %s; give positive durations, or leave them zero", r.BaseDelay, r.MaxDelay)
	}
	if r.MaxAttempts < 2 && (r.BaseDelay != 0 || r.MaxDelay != 0) {
		fail("Retry.BaseDelay or Retry.MaxDelay is set while Retry.MaxAttempts is %d, so nothing is ever retried and the delay is ignored; set MaxAttempts to 2 to %d, or remove the delays", r.MaxAttempts, maxAttemptsCeiling)
	}
	c := &Client{opt: o, clk: o.Clock, timeout: o.Timeout, maxBody: o.MaxResponseBody, attempts: max(r.MaxAttempts, 1), base: r.BaseDelay, maxDelay: r.MaxDelay, header: o.IdempotencyHeader}
	if c.timeout == 0 {
		c.timeout = defaultTimeout
	}
	if c.maxBody == 0 {
		c.maxBody = defaultMaxBody
	}
	if c.base == 0 {
		c.base = defaultBaseDelay
	}
	if c.maxDelay == 0 {
		c.maxDelay = defaultMaxDelay
	}
	if c.base > c.maxDelay {
		fail("Retry.BaseDelay %s is above Retry.MaxDelay %s; raise MaxDelay or lower BaseDelay", c.base, c.maxDelay)
	}
	if c.header == "" {
		c.header = defaultIdemHeader
	}
	if !validToken(c.header) {
		fail("IdempotencyHeader %q is not a header name; give a name such as \"Idempotency-Key\"", c.header)
	}
	c.rt = o.Transport
	_, c.tracing = c.rt.(*http.Transport)
	if c.rt == nil {
		c.rt = http.DefaultTransport
		if t, ok := c.rt.(*http.Transport); ok {
			t = t.Clone()
			maxIdle := defaultMaxIdlePerHost
			if o.MaxIdleConnsPerHost > 0 {
				maxIdle = o.MaxIdleConnsPerHost
			}
			t.MaxIdleConnsPerHost = maxIdle
			if o.DialTimeout > 0 {
				d := &net.Dialer{Timeout: o.DialTimeout, KeepAlive: 30 * time.Second}
				t.DialContext = d.DialContext
			}
			c.rt = t
			c.tracing = true
		}
	}
	return c
}

// Options returns the Options the Client was made with, as they were given: a field left zero is
// still zero, whatever default the Client then used (30 seconds for Timeout, 10 MiB for
// MaxResponseBody). A module that hands the Client a transfer of its own, such as storage.NewS3,
// reads it to refuse a limit that cannot carry the transfer.
func (c *Client) Options() Options { return c.opt }

// CloseIdleConnections closes the idle connections of the Transport, when it has that method (an
// *http.Transport does). Call it when the Client is no longer used.
func (c *Client) CloseIdleConnections() {
	if t, ok := c.rt.(interface{ CloseIdleConnections() }); ok {
		t.CloseIdleConnections()
	}
}

type idemKey struct{}

// Idempotent declares whether repeating the requests made with the returned context does the
// work once. A call that fails after its request was sent is repeated only when the request is
// idempotent, and this is the way to say so for one that is not by method or by header: a PUT or
// a DELETE (idempotent by RFC 9110, but not every API keeps to it, and a DELETE repeated after it
// worked answers 404), or a POST that the server deduplicates some other way.
//
// It is the one way to declare it, since Do and JSON take a request and nothing beside it (ADR 0097).
// Idempotent(ctx, false) says the opposite, for a GET that has an effect. A declaration wins over
// the method and over the Idempotency-Key header. Without one, a request is idempotent when its
// method is GET, HEAD, OPTIONS or TRACE, or when it has the Idempotency-Key header
// (Options.IdempotencyHeader). The declaration does not matter for a request that was not sent:
// that is repeated whatever it is.
//
// net/http repeats some requests on its own, when a connection it reused turns out to be dead
// (GET, HEAD, OPTIONS, TRACE, and any request with an Idempotency-Key or X-Idempotency-Key
// header). Client lets it for a request that is idempotent in the sense above, and logs it; for a
// request that is not (Idempotent(ctx, false), or an X-Idempotency-Key that Options.IdempotencyHeader
// does not name) it refuses that second write before a byte of it leaves, and the call fails with
// Sent true and the reason sent_not_idempotent.
func Idempotent(ctx context.Context, idempotent bool) context.Context {
	return context.WithValue(ctx, idemKey{}, idempotent)
}

// ErrResponseTooLarge is wrapped by the error reading a response body returns when the body is
// larger than Options.MaxResponseBody.
var ErrResponseTooLarge = errors.New("httpclient: the response body is larger than Options.MaxResponseBody")

// Do sends req and returns its response, trying again as Options.Retry allows. A response comes
// back with a nil error whatever its status, a 4xx or 5xx included: the status is the server's
// answer, and a 429, 502, 503 or 504 that is not retried (retries off, attempts spent, a request that
// was sent and is not idempotent) is returned as it is for the caller to read. The caller closes the
// body.
//
// A call that gets no response returns an *Error, which says whether the request was sent. Do never
// returns another error type. The request is not modified, and its context bounds the whole call. A
// redirect is not followed: the 3xx is the response, since following one turns a POST into a GET
// and sends the credentials somewhere the caller did not name. The response's Request is req.
func (c *Client) Do(req *http.Request) (*http.Response, error) {
	if req == nil {
		return nil, &Error{Err: errors.New("the request is nil"), Reason: ReasonPermanent, max: c.attempts}
	}
	if req.URL == nil {
		closeBody(req)
		return nil, &Error{Method: req.Method, Err: errors.New("the request's URL is nil"), Reason: ReasonPermanent, max: c.attempts}
	}
	e := &Error{Method: req.Method, URL: redactedURL(req.URL), Reason: ReasonPermanent, max: c.attempts}
	if e.Method == "" {
		e.Method = http.MethodGet
	}
	if err := checkRequest(req); err != nil {
		closeBody(req) // a RoundTripper closes the body of every request it is given, refused or not
		e.Err = err
		return nil, e
	}
	ctx := req.Context()
	idem := c.idempotent(req)
	replayable := req.Body == nil || req.Body == http.NoBody || req.GetBody != nil
	for {
		e.Attempts++
		resp, err, sent, replayed := c.attempt(req, e.Attempts, idem)
		e.Sent = e.Sent || sent
		if replayed && idem {
			c.log(ctx, slog.LevelInfo, "httpclient: the transport sent the request again on a new connection", req, e.Attempts, sent, idem)
		}
		var why Reason
		var wait time.Duration
		status := 0
		if err == nil {
			status = resp.StatusCode
			if !retryableStatus(status) {
				return resp, nil
			}
			if why, wait = c.afterResponse(ctx, e.Attempts, idem, replayable, resp); why != "" {
				if c.attempts > 1 {
					c.log(ctx, slog.LevelInfo, "httpclient: not retried", req, e.Attempts, sent, idem, slog.Int("status", status), slog.String("reason", string(why)))
				}
				return resp, nil
			}
			drain(resp)
		} else {
			e.Err = err
			if ctx.Err() != nil {
				e.Reason = ReasonContextDone
				return nil, e
			}
			if why, wait = c.afterError(ctx, e.Attempts, sent, idem, replayable, err); why != "" {
				e.Reason = why
				return nil, e
			}
		}
		if cerr := c.pause(ctx, wait); cerr != nil {
			e.Reason = ReasonContextDone
			switch {
			case status != 0:
				e.Err = fmt.Errorf("%w while waiting to retry a %d response", cerr, status)
			case e.Err != nil:
				e.Err = fmt.Errorf("%w (then %w while waiting to retry)", e.Err, cerr)
			default:
				e.Err = cerr
			}
			return nil, e
		}
		attrs := []slog.Attr{slog.Duration("wait", wait)}
		if status != 0 {
			attrs = append(attrs, slog.Int("status", status))
		} else {
			attrs = append(attrs, slog.String("err", err.Error()))
		}
		c.log(ctx, slog.LevelWarn, "httpclient: retrying", req, e.Attempts, sent, idem, attrs...)
	}
}

// afterResponse decides whether a retryable status is tried again: why is empty to go on, and
// wait is how long to wait first.
func (c *Client) afterResponse(ctx context.Context, attempt int, idem, replayable bool, resp *http.Response) (why Reason, wait time.Duration) {
	switch {
	case c.attempts <= 1:
		return ReasonRetriesOff, 0
	case attempt >= c.attempts:
		return ReasonAttemptsSpent, 0
	case !idem:
		return ReasonSentNotIdempotent, 0
	case !replayable:
		return ReasonBodyNotReplayable, 0
	}
	wait = c.backoff(attempt)
	if ra, ok := retryAfter(resp.Header.Get("Retry-After"), c.now()); ok {
		if ra > c.maxDelay {
			return ReasonRetryAfterTooLong, 0
		}
		wait = max(wait, ra)
	}
	if c.pastDeadline(ctx, wait) {
		return ReasonContextDone, 0
	}
	return "", wait
}

// afterError decides whether a failed attempt is tried again.
func (c *Client) afterError(ctx context.Context, attempt int, sent, idem, replayable bool, err error) (why Reason, wait time.Duration) {
	switch {
	case errors.Is(err, errReplayRefused):
		return ReasonSentNotIdempotent, 0
	case permanent(err):
		return ReasonPermanent, 0
	case c.attempts <= 1:
		return ReasonRetriesOff, 0
	case attempt >= c.attempts:
		return ReasonAttemptsSpent, 0
	case sent && !idem:
		return ReasonSentNotIdempotent, 0
	case !replayable:
		return ReasonBodyNotReplayable, 0
	}
	wait = c.backoff(attempt)
	if c.pastDeadline(ctx, wait) {
		return ReasonContextDone, 0
	}
	return "", wait
}

// backoff is the wait after the attempt-th attempt: the base doubled attempt-1 times up to the
// maximum, then between its half and the whole of it.
func (c *Client) backoff(attempt int) time.Duration {
	d := c.base
	for i := 1; i < attempt && d < c.maxDelay; i++ {
		d += min(d, c.maxDelay-d) // doubles, and stops at the maximum without wrapping past it
	}
	d = min(d, c.maxDelay)
	return d/2 + rand.N(d/2+1)
}

// idempotent is whether a request that was sent may be sent again.
func (c *Client) idempotent(req *http.Request) bool {
	if v, ok := req.Context().Value(idemKey{}).(bool); ok {
		return v
	}
	for _, v := range req.Header.Values(c.header) {
		if v != "" {
			return true
		}
	}
	switch req.Method {
	case "", http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
		return true
	}
	return false
}

// errReplayRefused is the error of an attempt in which net/http was about to write a request that is
// not idempotent a second time, on another connection, after the first was lost.
var errReplayRefused = errors.New("the connection was lost after the request was written, and net/http was about to write the request again on another connection; that was refused because the request is not idempotent")

// attempt makes one request on its own timeout. It says whether the request's head was written
// (sent) and whether the transport wrote it more than once (replayed).
func (c *Client) attempt(req *http.Request, n int, idem bool) (resp *http.Response, err error, sent, replayed bool) {
	parent := req.Context()
	actx, cancel := context.WithCancelCause(parent)
	timeout := attemptTimeout{c.timeout}
	stop := c.afterFunc(c.timeout, func() { cancel(timeout) })
	var once sync.Once
	finish := func() {
		once.Do(func() {
			stop()
			cancel(context.Canceled)
		})
	}
	var wrote, traced atomic.Bool
	var writes atomic.Int32
	var conn atomic.Pointer[net.Conn]
	trace := &httptrace.ClientTrace{
		GetConn: func(string) { traced.Store(true) },
		GotConn: func(i httptrace.GotConnInfo) {
			traced.Store(true)
			conn.Store(&i.Conn)
		},
		WroteHeaders: func() {
			traced.Store(true)
			wrote.Store(true)
			if writes.Add(1) < 2 || idem {
				return
			}
			// net/http is writing a request that is not idempotent a second time: it judged it
			// replayable (a GET, or an idempotency key header the client does not honour) and its
			// first connection died. The head is in the connection's buffer and not yet flushed, so
			// cancelling the attempt and closing the connection stops the second write before a
			// complete head leaves. A shared HTTP/2 connection is left alone: it repeats only what it
			// knows the server refused.
			cancel(errReplayRefused)
			if cp := conn.Load(); cp != nil && !isHTTP2(*cp) {
				(*cp).Close()
			}
		},
	}
	r := req.Clone(httptrace.WithClientTrace(actx, trace))
	if r.Header == nil {
		r.Header = http.Header{} // a request built by hand, which a RoundTripper refuses without one
	}
	if u := req.URL.User; u != nil && r.Header.Get("Authorization") == "" {
		// As http.Client does: a transport does not read the credentials of a URL.
		password, _ := u.Password()
		r.SetBasicAuth(u.Username(), password)
	}
	if n > 1 && req.GetBody != nil {
		body, gerr := req.GetBody()
		if gerr != nil {
			finish()
			return nil, fmt.Errorf("the request body could not be replayed: %w", gerr), false, false
		}
		r.Body = body
	}
	tctx := parent
	done := func(*http.Response, error) {}
	if c.opt.Observe != nil {
		if tc, d := c.opt.Observe(parent, r, n); d != nil {
			tctx, done = tc, d
		}
	}
	if !c.opt.NoTraceparent && r.Header.Get("Traceparent") == "" {
		if tr, ok := observe.TraceFrom(tctx); ok {
			// The span of the request that makes the call, or the span Observe recorded for this
			// attempt: never a made-up child, since a span id no one recorded is a parent no backend has.
			r.Header.Set("Traceparent", tr.Traceparent())
			if tr.State != "" {
				r.Header.Set("Tracestate", tr.State)
			}
		}
	}
	resp, err = c.rt.RoundTrip(r)
	replayed = writes.Load() > 1
	if err != nil {
		finish()
		sent = wrote.Load()
		if !sent && !traced.Load() && !c.tracing {
			// A transport that fired no hook gives no evidence that nothing was written.
			sent = true
		}
		if parent.Err() == nil && errors.Is(context.Cause(actx), errReplayRefused) {
			done(nil, errReplayRefused)
			return nil, errReplayRefused, true, replayed
		}
		err = timedOut(actx, parent, err)
		done(nil, err)
		return nil, err, sent, replayed
	}
	done(resp, nil)
	resp.Request = req
	if resp.Body == nil { // a RoundTripper written by hand: http.Client reads it as an empty body too
		resp.Body = http.NoBody
	}
	b := &body{rc: resp.Body, left: c.maxBody, limit: c.maxBody, finish: finish, ctx: actx, parent: parent}
	if resp.ContentLength > c.maxBody && hasBody(req.Method, resp.StatusCode) {
		b.err = b.tooLarge()
	}
	resp.Body = b
	return resp, nil, true, replayed
}

// hasBody is whether a response to method with this status has a body, whatever its Content-Length
// says: a HEAD answer and a 1xx, 204 or 304 describe a body that is not sent.
func hasBody(method string, status int) bool {
	return method != http.MethodHead && status >= 200 && status != http.StatusNoContent && status != http.StatusNotModified
}

// isHTTP2 is whether conn is a TLS connection that negotiated HTTP/2, which many requests share.
func isHTTP2(conn net.Conn) bool {
	tc, ok := conn.(*tls.Conn)
	return ok && tc.ConnectionState().NegotiatedProtocol == "h2"
}

// closeBody closes a request's body, as a RoundTripper does for every request it is given.
func closeBody(req *http.Request) {
	if req.Body != nil {
		req.Body.Close()
	}
}

// timedOut is the error of an attempt that ran out of Options.Timeout, in place of the transport's
// "context canceled", and err otherwise.
func timedOut(actx, parent context.Context, err error) error {
	if parent.Err() == nil {
		var at attemptTimeout
		if errors.As(context.Cause(actx), &at) {
			return at
		}
	}
	return err
}

// attemptTimeout is the error of an attempt that did not finish in Options.Timeout.
type attemptTimeout struct{ d time.Duration }

func (e attemptTimeout) Error() string {
	return fmt.Sprintf("the attempt did not finish within Options.Timeout (%s)", e.d)
}

// Timeout makes it a net.Error timeout, as the transport's own are.
func (attemptTimeout) Timeout() bool { return true }

// Temporary is part of net.Error, which a timeout of the transport is too.
func (attemptTimeout) Temporary() bool { return true }

// Is makes errors.Is(err, context.DeadlineExceeded) true, as for any timeout of a context.
func (attemptTimeout) Is(target error) bool { return target == context.DeadlineExceeded }

// now is the client's clock's time.
func (c *Client) now() time.Time {
	if c.clk != nil {
		return c.clk.Now()
	}
	return time.Now()
}

// log writes one line about a call, with what every line carries and then attrs.
func (c *Client) log(ctx context.Context, lvl slog.Level, msg string, req *http.Request, attempt int, sent, idem bool, attrs ...slog.Attr) {
	lg := c.opt.Log
	if lg == nil {
		lg = bites.Logger(ctx)
	}
	if !lg.Enabled(ctx, lvl) {
		return
	}
	method := req.Method
	if method == "" {
		method = http.MethodGet
	}
	all := append([]slog.Attr{
		slog.String("method", method),
		slog.String("url", redactedURL(req.URL)),
		slog.Int("attempt", attempt),
		slog.Int("max_attempts", c.attempts),
		slog.Bool("sent", sent),
		slog.Bool("idempotent", idem),
	}, attrs...)
	lg.LogAttrs(ctx, lvl, msg, all...)
}

// afterFunc runs f after d on the client's clock and returns what stops it.
func (c *Client) afterFunc(d time.Duration, f func()) (stop func()) {
	if c.clk != nil {
		t := c.clk.AfterFunc(d, f)
		return func() { t.Stop() }
	}
	t := time.AfterFunc(d, f)
	return func() { t.Stop() }
}

// pause waits d on the client's clock, or until ctx ends, and returns ctx's error then.
func (c *Client) pause(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	fired := make(chan struct{})
	stop := c.afterFunc(d, func() { close(fired) })
	select {
	case <-fired:
		return nil
	case <-ctx.Done():
		stop()
		return ctx.Err()
	}
}

// pastDeadline is whether waiting d would end after ctx's deadline.
func (c *Client) pastDeadline(ctx context.Context, d time.Duration) bool {
	dl, ok := ctx.Deadline() // a deadline is a time of the machine's clock, not of the client's
	return ok && time.Until(dl) < d
}

// retryableStatus are the answers that mean "not now" and not "not this".
func retryableStatus(code int) bool {
	switch code {
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return false
}

// retryAfter reads a Retry-After value: a number of seconds, or an HTTP date.
func retryAfter(v string, now time.Time) (time.Duration, bool) {
	if v == "" {
		return 0, false
	}
	if n, err := strconv.ParseUint(v, 10, 64); err == nil {
		return time.Duration(min(n, 1<<31)) * time.Second, true
	}
	if t, err := http.ParseTime(v); err == nil {
		return max(t.Sub(now), 0), true
	}
	return 0, false
}

// drain reads what is left of a response that will be replaced by a retry, to a limit, and closes
// it, so the connection can be used again.
func drain(resp *http.Response) {
	io.Copy(io.Discard, io.LimitReader(resp.Body, drainLimit))
	resp.Body.Close()
}

// permanent is whether repeating a request cannot change the error: a certificate that does not
// verify, a host name that does not exist.
func permanent(err error) bool {
	var cv *tls.CertificateVerificationError
	var ua x509.UnknownAuthorityError
	var he x509.HostnameError
	var ci x509.CertificateInvalidError
	var dns *net.DNSError
	var addr *net.AddrError
	switch {
	case errors.As(err, &addr): // an invalid or missing port: the address itself is wrong
		return true
	case errors.As(err, &cv), errors.As(err, &ua), errors.As(err, &he), errors.As(err, &ci):
		return true
	case errors.As(err, &dns):
		return dns.IsNotFound
	}
	return false
}

// checkRequest refuses what the transport would refuse after a dial, or in the middle of the write,
// so it is an error of a request and not an attempt to repeat.
func checkRequest(req *http.Request) error {
	if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
		return fmt.Errorf("the URL scheme is %q; only http and https are sent", req.URL.Scheme)
	}
	if req.URL.Host == "" {
		return errors.New("the URL has no host")
	}
	if req.Method != "" && !validToken(req.Method) {
		return fmt.Errorf("the method %q is not a valid HTTP method", req.Method)
	}
	for k, vs := range req.Header {
		if !validToken(k) {
			return fmt.Errorf("the header name %q is not valid", k)
		}
		for _, v := range vs {
			for i := 0; i < len(v); i++ {
				if b := v[i]; b < ' ' && b != '\t' || b == 0x7f {
					return fmt.Errorf("the value of header %s has a control character (%#x), which net/http refuses", k, b)
				}
			}
		}
	}
	return nil
}

// validToken is whether s is an HTTP token (RFC 9110 section 5.6.2): a method or a header name.
func validToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case ch >= 'a' && ch <= 'z', ch >= 'A' && ch <= 'Z', ch >= '0' && ch <= '9':
		case ch < 0x80 && containsByte("!#$%&'*+-.^_`|~", ch):
		default:
			return false
		}
	}
	return true
}

func containsByte(s string, b byte) bool {
	for i := 0; i < len(s); i++ {
		if s[i] == b {
			return true
		}
	}
	return false
}

// body is a response body that stops at the cap, ends the attempt's timeout when it is closed or
// read to its end, and says "attempt timeout" when that is what cut it.
type body struct {
	rc     io.ReadCloser
	left   int64
	limit  int64
	err    error // sticky: the Content-Length is over the limit
	finish func()
	ctx    context.Context // the attempt's
	parent context.Context
}

func (b *body) tooLarge() error {
	return fmt.Errorf("%w: it is over %d bytes; raise Options.MaxResponseBody to read it", ErrResponseTooLarge, b.limit)
}

func (b *body) Read(p []byte) (int, error) {
	if b.err != nil {
		return 0, b.err
	}
	if len(p) == 0 {
		return 0, nil
	}
	if int64(len(p))-1 > b.left {
		p = p[:b.left+1]
	}
	n, err := b.rc.Read(p)
	if int64(n) <= b.left {
		b.left -= int64(n)
		if err != nil {
			b.finish()
			if err != io.EOF {
				err = timedOut(b.ctx, b.parent, err)
			}
		}
		return n, err
	}
	n = int(b.left)
	b.left = 0
	b.err = b.tooLarge()
	b.finish()
	return n, b.err
}

func (b *body) Close() error {
	err := b.rc.Close()
	b.finish()
	return err
}
