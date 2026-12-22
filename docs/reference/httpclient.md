# httpclient

**The package that makes outbound HTTP calls over `net/http` whose every failure says whether the request was sent, with opt-in bounded retries that never repeat a sent request that is not idempotent, a timeout and a body cap on by default, and every retry in the log.**

**Guide:** [Calling other services](../guide/http-client.md) · **Design:** [HTTP client](../design/http-client.md)

`github.com/nevindra/bites/httpclient` is a package of the core module ([ADR 0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md)), so an application that does not import it does not link it. It imports the `bites` package, for its logger, its trace and its `Clock`, and on nothing else. Its tests are run with `go test ./httpclient/...` from the root. The decision is [ADR 0097](../adr/0097-an-outbound-http-client-is-a-module-whose-every-failure-says-whether-the-request-was-sent.md).

```go
c := httpclient.New(httpclient.Options{Retry: httpclient.Retry{MaxAttempts: 3}})
req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.example.com/charges", body)
req.Header.Set("Idempotency-Key", key)
resp, err := c.Do(req)
var e *httpclient.Error
if errors.As(err, &e) && !e.Sent {
	// nothing reached the server: safe to repeat
}
```

### `httpclient.New`

```go
func New(o Options) *Client
```

New returns a Client. It panics, `httpclient.New: <reason>` and `registered at file.go:N` on the next line, when `Timeout`, `DialTimeout`, `MaxIdleConnsPerHost` or `MaxResponseBody` is negative, `DialTimeout` or `MaxIdleConnsPerHost` is set together with `Transport` (it would be ignored), `Retry.MaxAttempts` is negative or over 10, a `Retry` delay is negative or is given while `MaxAttempts` is below 2 (it would be ignored), `Retry.BaseDelay` is above `Retry.MaxDelay`, or `IdempotencyHeader` is not a valid header name.

### `httpclient.Options`

```go
type Options struct {
	Transport           http.RoundTripper
	DialTimeout         time.Duration
	MaxIdleConnsPerHost int
	Timeout             time.Duration
	MaxResponseBody     int64
	Retry               Retry
	IdempotencyHeader   string
	NoTraceparent       bool
	Observe             func(ctx context.Context, req *http.Request, attempt int) (context.Context, func(resp *http.Response, err error))
	Log                 *slog.Logger
	Clock               bites.Clock
}
```

The zero value is a client with a 30 second timeout for each attempt, a 10 MiB cap on a response body and no retries. `Transport` makes the requests: nil means a clone of `http.DefaultTransport` with `MaxIdleConnsPerHost` raised from 2 to **32** (or `Options.MaxIdleConnsPerHost` when set) and `Options.DialTimeout` applied when set (a connection pool of its own, so concurrent calls to one host reuse connections, the proxy environment variables honoured); a Transport given is used as it is and is the caller's to close (cloning `http.DefaultTransport` leaves `MaxIdleConnsPerHost` at Go's default of 2, so raise it on your Transport or leave `Transport` nil and set `DialTimeout` or `MaxIdleConnsPerHost` here). `DialTimeout` bounds opening each TCP connection on the default transport, **30 seconds** when zero; refused when negative or when `Transport` is set. `MaxIdleConnsPerHost` is the most idle connections kept per host on the default transport, **32** when zero; refused when negative or when `Transport` is set. Whether a request was sent is read from `net/http`'s `httptrace` hooks, which an `*http.Transport` fires and a `RoundTripper` that wraps one passes on through the request's context; a `RoundTripper` that fires none gives no evidence, so for it every error has `Sent` true. `Timeout` bounds each attempt from its start to the end of its body being read or closed, 30 seconds when zero and never none; the whole call, retries and waits included, is bounded by the request's context. `MaxResponseBody` is the most bytes read of a response body, 10 MiB when zero; a larger body is not cut, reading it returns an error for which `errors.Is(err, ErrResponseTooLarge)` is true. `Retry` turns retries on and bounds them. `IdempotencyHeader` is the request header whose presence makes a request idempotent, `Idempotency-Key` when empty, the header bites' `idempotency` middleware reads. `NoTraceparent` stops the client from sending the trace of the request it is called from: by default a call whose context carries a trace (`observe.TraceFrom`, the context of a handler) sends a `traceparent` and a `tracestate` that name the span of that request as the parent of the service called , unless the request already has a `traceparent`. `Observe`, when not nil, is called at the start of every attempt, retries included, with the call's context, the attempt's request (read it; do not change it or read its body) and the attempt's number, 1 for the first. It returns the context to read the trace from and a function the client calls once, with the response when its headers have arrived or with the error when the attempt failed, before any retry decision. A trace the returned context carries (`observe.ContextWithTrace`) is the one sent as the `traceparent`, so the service called takes the span recorded there as its parent. A nil function is one that does nothing; a panic in `Observe` is a panic of the call. [`otelbites.HTTPClient`](./otel.md#otelbiteshttpclient) is the function to give: one client span for each attempt. `Log` is where retries are logged; nil means `bites.Logger(ctx)` of the request's context, the application's logger with the request's id inside a handler. `Clock` is the clock the attempt timeout and the waits run on, so a test gives the `bitetest.Clock` it moves; nil is the real clock.

### `httpclient.Retry`

```go
type Retry struct {
	MaxAttempts int
	BaseDelay   time.Duration
	MaxDelay    time.Duration
}
```

The zero value is no retries. `MaxAttempts` is the number of attempts of a call, the first included, 2 to 10; 0 or 1 is one attempt. `BaseDelay` is the wait before the second attempt, 200 ms when zero; the wait doubles for each attempt after, up to `MaxDelay`, and is then lowered by a random part of its half, so it is between half the doubled wait and the whole of it. `MaxDelay` is the longest wait between two attempts, 10 seconds when zero, and the longest `Retry-After` honoured: a server that asks for more is not waited for and the call returns its response, with a log line saying `retry_after_too_long`. A `Retry-After` shorter than the back-off does not shorten it.

What is retried: a call that failed with `Sent` false, whatever its method; a call that failed with `Sent` true or got a 429, 502, 503 or 504 when the request is idempotent (`Idempotent`), and its body can be replayed (`Request.GetBody`). No other status is retried: a 4xx never, a 500 neither. A wait that would pass the context's deadline is not started.

### `httpclient.Client`

```go
type Client struct { /* unexported */ }
```

Client makes requests whose failures say whether the request was sent. Make one with `New` and share it: the zero value is not usable, it is safe for concurrent use and it holds the connection pool of its Transport.

### `httpclient.Client.Do`

```go
func (c *Client) Do(req *http.Request) (*http.Response, error)
```

Do sends req and returns its response, trying again as `Options.Retry` allows. A response comes back with a nil error whatever its status, a 4xx or 5xx included; its body is not capped when it has none by definition (a HEAD answer, a 1xx, 204 or 304); a 429, 502, 503 or 504 that is not retried (retries off, attempts spent, a sent request that is not idempotent, a body that cannot be replayed, a `Retry-After` over `MaxDelay`) is returned as it is, and when retries are on a log line at Info gives the `reason`. The caller closes the body. A call that gets no response returns an `*Error`, and Do never returns another error type. A URL with a user and password (`https://user:pass@host/`) is sent with them as a Basic `Authorization`, as `http.Client` does, unless the request has an `Authorization` of its own; errors and log lines leave them out. A `RoundTripper` that returns a nil `Body` is read as an empty one. The request is not modified, its context bounds the whole call, and a redirect is not followed: the 3xx is the response. The response's `Request` is req.

### `httpclient.Client.Options`

```go
func (c *Client) Options() Options
```

Options returns the `Options` the Client was made with, as they were given: a field left zero is still zero, whatever default the Client then used (30 seconds for `Timeout`, 10 MiB for `MaxResponseBody`). A module that hands the Client a transfer of its own reads it to refuse a limit that cannot carry it: `storage.NewS3` does.

### `httpclient.Client.CloseIdleConnections`

```go
func (c *Client) CloseIdleConnections()
```

CloseIdleConnections closes the idle connections of the Transport, when it has that method (an `*http.Transport` does). Call it when the Client is no longer used.

### `httpclient.Idempotent`

```go
func Idempotent(ctx context.Context, idempotent bool) context.Context
```

Idempotent is the one way to declare it, since `Do` and `JSON` take a request and nothing beside it, so the declaration rides its context. It declares whether repeating the requests made with the returned context does the work once. A request that was sent is repeated only when it is idempotent. Without a declaration it is when it has the `Idempotency-Key` header (`Options.IdempotencyHeader`), or its method is `GET`, `HEAD`, `OPTIONS` or `TRACE`, which is the set `net/http` repeats itself; `PUT` and `DELETE` are not, though RFC 9110 calls them idempotent: an API whose `PUT` appends is not, and a `DELETE` repeated after it worked answers 404, so the caller who knows its API declares them. `Idempotent(ctx, true)` makes a request repeatable, `Idempotent(ctx, false)` makes a `GET` that has an effect not, and a declaration wins over the method and over the header. It does not matter for a request that was not sent: that is repeated whatever it is. `net/http` also writes some requests again on its own when a reused connection turns out dead (a `GET`, `HEAD`, `OPTIONS` or `TRACE`, or any request with an `Idempotency-Key` or `X-Idempotency-Key` header): for an idempotent request that is let be and logged (`httpclient: the transport sent the request again on a new connection`); for one that is not, the second write is refused before a complete head leaves, and the call fails with `Sent` true and the reason `sent_not_idempotent`.

### `httpclient.JSON`

```go
func JSON[Out any](c Doer, req *http.Request) (Out, error)
```

JSON makes the call with `c` and decodes the body of a 2xx response into `Out`: the typed call beside `Client.Do` ([ADR 0097](../adr/0097-an-outbound-http-client-is-a-module-whose-every-failure-says-whether-the-request-was-sent.md)). It sets `Accept: application/json` on a copy of the request when it has none, closes the response, and returns the decoded `Out` for a 2xx (a 204, a 205 or an empty body is the zero `Out`, so a call that answers nothing is `JSON[struct{}]`); a `*StatusError` for any other status, a 3xx included; the `*Error` of `Do`, unchanged, when no response came; and an error naming the method, the URL and `Out` when the body is not JSON of `Out`, or an error wrapping `ErrResponseTooLarge` when it is over `Options.MaxResponseBody`. The request's own context bounds the whole call. A nil `Doer` panics, `httpclient.JSON: the Doer is nil`, naming `httpclient.New`.

### `httpclient.NewJSONRequest`

```go
func NewJSONRequest(ctx context.Context, method, url string, v any) (*http.Request, error)
```

NewJSONRequest returns a request whose body is `v` as JSON, with `Content-Type: application/json` and a `GetBody`, so the client can send it again after a failure that allows it. A nil `v` is no body. A `v` that cannot be marshalled is an error naming its type.

The body is written by `encoding/json`, so a [`bites.Opt`](./input.md#opt) that is absent is `null`. A bites service answers 400 to a `null` for an `Opt[T]`, so tag such a field `json:",omitzero"`. An `Opt[Null[T]]` needs the tag to keep absent apart from null.

### `httpclient.Doer`

```go
type Doer interface {
	Do(*http.Request) (*http.Response, error)
}
```

Doer is the one interface of the packages that make an HTTP request: what `JSON` calls, what [`jwt.JWKSOptions.Client`](./jwt.md#jwtjwksoptions) fetches a key set with and what [`storage.S3Options.HTTPClient`](./storage.md#storages3options) talks to the store with. It is the one method of `*Client` and of `*http.Client`, so both fit, and so does a fake in a test. It is defined here, where `*Client` is, so that `jwt` and `storage` name no interface of their own (they require this module for it, and it requires the core only). Its `Do` has the contract of `Client.Do`.

### `httpclient.StatusError`

```go
type StatusError struct {
	Method, URL string
	Status      int
	Problem     Problem
	Header      http.Header
}
```

StatusError is what `JSON` returns for a response whose status is not 2xx; find it with `errors.As`. `Method` and `URL` are the request's (the scheme, host and path, with no query or credentials, as in `Error`), `Status` is the response's status, `Header` its header (for `Retry-After`). `Problem` is the problem+json body of the answer, the zero value for a response that is not `application/problem+json`, whose `Raw` is then nil: the status is the answer. Its text is `httpclient: GET https://host/path: 404 Not Found: <detail> (request_id r-9)`.

### `httpclient.Problem`

```go
type Problem struct {
	Type, Title string
	Status      int
	Detail      string
	Instance    string
	RequestID   string
	Errors      []ProblemField
	Raw         json.RawMessage
}
```

Problem is the problem+json body of an error answer as a bites service writes it ([ADR 0012](../adr/0012-client-errors-are-400-problem-json.md)); a member the answer lacks is the zero value. `Detail` says what went wrong, `RequestID` is the server's `request_id` to quote to whoever runs the service, `Errors` lists the fields of a 400 with their wire-name locations, and `Raw` holds the whole body for the members the type does not name (a code, or the fields of `bites.WithMembers`).

### `httpclient.ProblemField`

```go
type ProblemField struct{ Location, Message string }
```

ProblemField is one entry of `Problem.Errors`: `Location` is a wire-name path such as `body.amount` or `query.limit`, `Message` says what was expected there.

### `httpclient.Error`

```go
type Error struct {
	Method, URL string
	Sent        bool
	Attempts    int
	Reason      Reason
	Err         error
}
```

Error is what Do returns when a call gets no response, in any attempt. Find it with `errors.As`. `Method` and `URL` are the request's, the URL as scheme, host and path only: its query and credentials are left out, since an error is what an application logs. `Sent` is the field to read. False: nothing reached the server, since the failure came before the request's head was written (the name did not resolve, the connection was refused, the TLS handshake failed, the context ended while waiting for a connection); repeating the request is safe for any method, and Client does it when retries are on. True: the request may have reached the server and been acted on (the connection was lost, the response did not come in `Timeout`); the outcome is unknown, repeating a request that is not idempotent can do its work twice, and the right thing is to ask the server what happened or to send an `Idempotency-Key`. When in doubt `Sent` is true, and it is true when any attempt of the call may have reached the server. `Attempts` is the number of attempts made, 0 when the request was refused before the first. `Reason` is why there was no further attempt and is never empty. `Err` is the error of the last attempt, reachable with `errors.Is` and `errors.As`; when the context ended while the call waited to retry, it holds that attempt's error and the context's, so either is found; an attempt that ran out of `Timeout` is an error for which `errors.Is(err, context.DeadlineExceeded)` is true and whose `Timeout` method returns true.

The text names the method, the URL, whether it was sent, the cause, the attempt, why there was no other and what to change: `httpclient: POST https://api.example.com/pay: sent, outcome unknown (the server may have acted on it): EOF; attempt 1, not retried: the request was sent and is not idempotent; send an Idempotency-Key header, or declare it with httpclient.Idempotent(ctx, true) if repeating it is harmless`.

### `httpclient.Error.Unwrap`

```go
func (e *Error) Unwrap() error
```

Unwrap returns `Err`, so `errors.Is` and `errors.As` reach the transport's error and the context's.

### `httpclient.Error.Error`

```go
func (e *Error) Error() string
```

Error is the text above.

### `httpclient.Reason`

```go
type Reason string
```

Reason says why a call was not tried again, in an `*Error` and in the `reason` attribute of the Info line for a response that was not retried.

### `httpclient.ReasonRetriesOff`

```go
const ReasonRetriesOff Reason = "retries_off"
```

`Options.Retry.MaxAttempts` is 0 or 1, so a call is one attempt. Turn retries on if a failed call should be tried again.

### `httpclient.ReasonAttemptsSpent`

```go
const ReasonAttemptsSpent Reason = "attempts_spent"
```

Every attempt `Retry.MaxAttempts` allows was made.

### `httpclient.ReasonSentNotIdempotent`

```go
const ReasonSentNotIdempotent Reason = "sent_not_idempotent"
```

The request was sent and is not idempotent, so the server may have acted on it and repeating it may act twice. Send an `Idempotency-Key` header, or declare the request with `Idempotent(ctx, true)` when repeating it is harmless.

### `httpclient.ReasonBodyNotReplayable`

```go
const ReasonBodyNotReplayable Reason = "body_not_replayable"
```

The request has a body and no `Request.GetBody`, so a second attempt has no body to send. Make the request with `http.NewRequestWithContext` and a `*bytes.Reader`, `*bytes.Buffer` or `*strings.Reader`, which set `GetBody`, or set it yourself. Nothing is buffered to make a body replayable.

### `httpclient.ReasonPermanent`

```go
const ReasonPermanent Reason = "permanent"
```

An error that repeating the request cannot change: a request refused before any attempt (a scheme that is not http or https, no host, a method or header name that is not a token, a header value with a control character other than a tab, an address with an invalid port; `Sent` is false and `Attempts` 0), a certificate that does not verify, a host name that does not exist.

### `httpclient.ReasonContextDone`

```go
const ReasonContextDone Reason = "context_done"
```

The request's context was cancelled or reached its deadline, or the wait before the next attempt would have passed that deadline.

### `httpclient.ReasonRetryAfterTooLong`

```go
const ReasonRetryAfterTooLong Reason = "retry_after_too_long"
```

The server asked, with a `Retry-After` header, for a wait longer than `Retry.MaxDelay`. Only a response that was not retried carries it, in the log: the caller has the response and its `Retry-After`.

### `httpclient.ErrResponseTooLarge`

```go
var ErrResponseTooLarge = errors.New("httpclient: the response body is larger than Options.MaxResponseBody")
```

Wrapped by the error that reading a response body returns when the body is larger than `Options.MaxResponseBody`. The status and headers of the response are readable; the body is cut at the cap with this error, never silently, and at once when `Content-Length` is over it.

## The test double

`github.com/nevindra/bites/httpclient/httpclienttest` is a package beside it, so it adds no dependency. It is the one way to test code that calls another service: a `http.RoundTripper` that answers from routes the test declared, so the real `Client` runs over it, with its retries and its `Sent`. It fails the test, with `t.Errorf`, for a call no route matches, for a call after a route's last reply, and, when the test ends, for a reply never used. It never passes a call to the network. The decision is in [ADR 0097](../adr/0097-an-outbound-http-client-is-a-module-whose-every-failure-says-whether-the-request-was-sent.md), and the way to use it in the [guide](../guide/http-client.md#testing-code-that-calls-another-service).

```go
fake := httpclienttest.New(t)
fake.Handle("POST api.example.com/charges", httpclienttest.Status(503), httpclienttest.JSON(201, charge))
client := httpclient.New(httpclient.Options{Transport: fake, Retry: httpclient.Retry{MaxAttempts: 2}})
```

### `httpclienttest.New`

```go
func New(t testing.TB) *Fake
```

New returns a Fake for the test t. When t ends it fails the test for every declared reply that was never used, so a test that declares a call its code did not make is told.

### `httpclienttest.Fake`

```go
type Fake struct { /* unexported */ }
```

Fake is a `http.RoundTripper` that answers from declared routes. Make one with `New` and give it to `httpclient.Options.Transport`; the zero value is not usable. It is safe for concurrent use.

### `httpclienttest.Fake.Handle`

```go
func (f *Fake) Handle(pattern string, replies ...Reply)
```

Handle declares a route: the calls whose method and URL match pattern, answered by replies in order, each reply once. A call after the last reply fails the test as a stray call, and a reply never used fails it when the test ends, so the replies are exactly the calls the code under test makes; `Reply.Times` says one reply answers more than one. The pattern is a `net/http` `ServeMux` pattern with a method and a host, `POST api.example.com/charges`, and its wildcards work as there (`GET api.example.com/users/{id}`, `{path...}`). The scheme and the query are not matched: `http` and `https` calls are the same route. The method is required; a route with no host answers that path on every host. It panics, `httpclienttest.Handle: <reason>` and `registered at file.go:N` on the next line, for a pattern with a scheme or without a method or a path, a pattern the `ServeMux` refuses or that conflicts with a route declared (the same pattern twice included: one `Handle` holds all the replies of a route), no reply, or the zero `Reply`.

### `httpclienttest.Fake.RoundTrip`

```go
func (f *Fake) RoundTrip(req *http.Request) (*http.Response, error)
```

RoundTrip answers req from the routes. It fires the `httptrace` hooks as a transport does, so `httpclient.Error.Sent` is false for `Refused` and for a stray call, which reach no server, and true for every other reply. A stray call fails the test with the method, the URL without its credentials and the values of its query, every declared route with how many of its replies were used, and the `Handle` line that would declare it, and returns a not-sent, permanent error (a host that does not exist), so a client with retries does not repeat it.

### `httpclienttest.Fake.Calls`

```go
func (f *Fake) Calls() []Call
```

Calls returns every call made so far, in the order they came, the stray ones included (their `Pattern` is empty). The slice is a copy.

### `httpclienttest.Fake.CallsTo`

```go
func (f *Fake) CallsTo(pattern string) []Call
```

CallsTo returns the calls the route declared with pattern got, in order, the pattern as given to `Handle`. It is empty for a pattern never declared.

### `httpclienttest.Call`

```go
type Call struct {
	Method        string
	URL           *url.URL
	Header        http.Header
	Body          []byte
	BodyTruncated bool
	Pattern       string
}
```

Call is one request the fake saw; every field is a copy. `Method` is `GET` when the request had none. `URL` is the whole URL with its query: a test reads its own data there, and the fake's failure messages leave the values and the credentials out. `Header` is as the client sent it, a `traceparent` included. `Body` is the request body read to its end, up to 1 MiB, nil when there was none, and `BodyTruncated` says it was cut. `Pattern` is the route that got the call, empty for a stray one.

### `httpclienttest.Call.PathValue`

```go
func (c Call) PathValue(name string) string
```

PathValue returns what the route's wildcard name matched in the path, as `http.Request.PathValue` does, and "" for a stray call or a name the pattern does not have.

### `httpclienttest.Reply`

```go
type Reply struct { /* unexported */ }
```

Reply is what a route does with one call, built with `Status`, `Text`, `JSON`, `Refused`, `Lost`, `Hang` or `Func`. The zero Reply is refused by `Handle`. A Reply is a value: `With` and `Times` return a changed copy.

### `httpclienttest.Status`

```go
func Status(code int) Reply
```

Status is a response with this status and no body. It panics, naming the line, for a status outside 100 to 599.

### `httpclienttest.Text`

```go
func Text(code int, body string) Reply
```

Text is a response with this status and body, as `text/plain`.

### `httpclienttest.JSON`

```go
func JSON(code int, v any) Reply
```

JSON is a response with this status and v as its body, as `application/json`. It panics, naming the line, when v cannot be marshalled.

### `httpclienttest.Refused`

```go
func Refused() Reply
```

Refused is a call that fails before anything is written, as a connection refused does: the client's `Error` has `Sent` false, and with retries on the call is repeated, for any method.

### `httpclienttest.Lost`

```go
func Lost() Reply
```

Lost is a call whose connection is lost after the request was written: the client's `Error` has `Sent` true, and the call is repeated only when the request is idempotent.

### `httpclienttest.Hang`

```go
func Hang() Reply
```

Hang is a call the server never answers after the request was written. It returns when the request's context ends, which is the client's `Options.Timeout` (move the `Clock` the client was given to reach it) or the caller's context. The client's `Error` has `Sent` true.

### `httpclienttest.Func`

```go
func Func(f func(Call) Reply) Reply
```

Func is a reply the test works out from the call, for an answer that depends on its body, its headers or its path values. f returns the reply to use, built with the other constructors or another `Func`; it runs without the fake's lock held, so it may call `Calls` and `CallsTo`. It panics, naming the line, for a nil f, and a `Func` that returns the zero Reply fails the test.

### `httpclienttest.Reply.With`

```go
func (r Reply) With(key, value string) Reply
```

With returns the reply with the response header key set to value, as `http.Header.Set` does, for a `Retry-After` or a `Location`. It panics, naming the line, for a reply that is not a response (`Status`, `Text`, `JSON`).

### `httpclienttest.Reply.Times`

```go
func (r Reply) Times(n int) Reply
```

Times returns the reply made to answer n calls in a row: `Status(503).Times(2)` is two replies. It panics, naming the line, for n below 1.

## The log

A retry is a Warn line, `httpclient: retrying`, with `method`, `url` (scheme, host and path), `attempt` (the one that failed), `max_attempts`, `sent`, `idempotent`, `wait` and `status` or `err`. A retryable response that was not retried, when `MaxAttempts` is above 1, is an Info line, `httpclient: not retried`, with the same attributes and the `reason`. A request that `net/http` wrote again on a new connection, when it is idempotent, is an Info line, `httpclient: the transport sent the request again on a new connection`. Nothing is logged for a call that succeeds on its first attempt or for a status that is never retried.

### `httpclient.StatusError.Error`

```go
func (e *StatusError) Error() string
```

Error names the call and the answer: `httpclient: <method> <url>: <status> <text>`, then the problem's detail or its title when the answer carried a problem+json body.
