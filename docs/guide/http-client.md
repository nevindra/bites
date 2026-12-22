# Calling other services

**Call another service over HTTP with the `httpclient` package, which says on every failure whether the request was sent, retries only what is safe to repeat, and logs each retry.**

**Reference:** [`httpclient`](../reference/httpclient.md) · **Design:** [HTTP client](../design/http-client.md)

```sh
go get github.com/nevindra/bites/httpclient
```

It is a package of its own because it needs `net/http`, which the `bites` package never imports.

A call that fails before its request was written (the name did not resolve, the connection was refused) is safe to repeat. A call that fails after (the connection was lost, the response did not come) is not. The server may have done the work, and sending a `POST` that charges a card again can charge it twice.

`net/http` reports both as an error and leaves the difference to you. This module reports it, and retries only as far as it allows.

## Making a call

Make one `Client` at start, keep it in the struct that calls the service, and call `httpclient.JSON` with an `*http.Request` made by `http.NewRequestWithContext`.

<!-- compiles-with: type Charge struct{ ID string } -->
<!-- compiles: decls -->
```go
type Charges struct{ client *httpclient.Client }

func NewCharges(c *httpclient.Client) *Charges { return &Charges{client: c} }

func (s *Charges) Lookup(ctx context.Context, id string) (Charge, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.example.com/charges/"+id, nil)
	if err != nil {
		return Charge{}, err
	}
	return httpclient.JSON[Charge](s.client, req)
}

// in main, once: charges := NewCharges(httpclient.New(httpclient.Options{}))
```

There is no package-level client. `New` is called where the application is wired, and the `Client` is handed to what uses it, which is also what a test replaces.

`JSON` makes the call and reads the answer:

- A 2xx is decoded into the type you name.
- Any other status is a `*httpclient.StatusError` that carries the problem+json a bites service sends.

For a call with a body, use `httpclient.NewJSONRequest(ctx, http.MethodPost, url, payload)`. It encodes `payload`, sets `Content-Type` and keeps the body replayable, so a retry can send it again.

For a call whose answer is empty (a `204`, or a body of nothing), use `httpclient.JSON[struct{}]`.

### Defaults

| Setting | Default |
|---|---|
| Timeout of each attempt (`Timeout`) | **30 seconds** |
| Dial timeout (`DialTimeout`) | **30 seconds** |
| Idle connections per host (`MaxIdleConnsPerHost`) | **32** |
| Response body cap (`MaxResponseBody`) | **10 MiB** |
| Redirects | not followed: a 3xx is a `*StatusError` |

- Limits are on without being asked.
- `Timeout` is never none, so a call whose context forgot a deadline cannot hang forever. For long-lived streams or downloads, make a separate `Client` with a larger `Timeout` (for example `24 * time.Hour`) and bound each call through its context.
- Set `DialTimeout` or `MaxIdleConnsPerHost` on `Options` instead of cloning `http.DefaultTransport` by hand, which leaves `MaxIdleConnsPerHost` at Go's default of **2**.
- The request's context bounds the whole call. `JSON` has no context of its own, since two could disagree.
- A body larger than `MaxResponseBody` is not cut. The call returns an error for which `errors.Is(err, httpclient.ErrResponseTooLarge)` is true, and its message names the option.
- The reasons for not following redirects are in the design page.

### A status that is not 2xx

`errors.As` finds the `*StatusError`. Its `Problem` has:

- the `Detail`;
- the `Errors` that name the fields of a 400;
- the `RequestID` to quote to whoever runs the service;
- `Problem.Raw`, the whole body, for the members a service adds.

An answer that is not problem+json (a proxy's page) leaves `Problem` zero, and the `Status` is the answer.

<!-- compiles-with: var err error -->
<!-- compiles: body returns (Charge, error) -->
```go
var se *httpclient.StatusError
if errors.As(err, &se) && se.Status == http.StatusConflict {
	return Charge{}, fmt.Errorf("already charged: %s", se.Problem.Detail)
}
```

### Not a JSON answer

Use `Client.Do` for a download, a stream, or a body you read yourself. It returns the `*http.Response` whatever its status, so a 404 or a 503 is read from `resp.StatusCode`. An error means no response came. `JSON` and `Do` fail in the same way when no response comes.

### The Doer interface

`JSON` takes an `httpclient.Doer`, and so do the other modules that make a request. A `Doer` is the one method `Do(*http.Request) (*http.Response, error)`. `*httpclient.Client` and `*http.Client` both have it.

The [`jwt`](../reference/jwt.md#jwtjwksoptions) module's `JWKSOptions.Client` and the [`storage`](../reference/storage.md#storages3options) module's `S3Options.HTTPClient` are `httpclient.Doer` too. One client, with its timeouts, retries and trace, serves the key set and a payment API. Give the object store a client of its own: it needs a longer `Timeout` and a larger `MaxResponseBody` than the 30 seconds and 10 MiB that suit an API, and `storage.NewS3` refuses a client that cannot carry its `MaxSize`. Each of those two modules requires this one for the type.

## Reading a failure

Every error `Do` returns is an `*httpclient.Error`. So is every `JSON` error that is not a `*StatusError` or a decoding failure. Read `Sent`:

- **False:** nothing reached the server, so repeating the call is safe.
- **True:** the request may have been acted on. Ask the server before you repeat anything that is not idempotent.

<!-- compiles-with: var client *httpclient.Client; var req *http.Request -->
<!-- compiles: body -->
```go
resp, err := client.Do(req)
var e *httpclient.Error
switch {
case err == nil:
	// a response, whatever its status
case errors.As(err, &e) && !e.Sent:
	// the server never saw it: safe to repeat, for any method
case errors.As(err, &e):
	// sent, outcome unknown: look the charge up, or have sent an Idempotency-Key
}
```

The text of the error says the same, with what to change:

```text
httpclient: POST https://api.example.com/pay: sent, outcome unknown (the server may have acted on it): EOF; attempt 1, not retried: the request was sent and is not idempotent; send an Idempotency-Key header, or declare it with httpclient.Idempotent(ctx, true) if repeating it is harmless
```

- The URL in it is the scheme, host and path. The query and the credentials never reach an error or a log line. A `user:password@` in the URL is still sent to the server, as Basic auth.
- `e.Reason` says why there was no further attempt.
- `e.Attempts` says how many were made.
- `errors.Is(err, context.DeadlineExceeded)` tells an attempt that ran out of its timeout. It has `Sent` true when the request had been written.

## Retrying

Retries are off until `Retry.MaxAttempts` says how many attempts a call may make, **2 to 10**. The wait before each doubles from **200 ms to 10 s** with a random part taken off, so clients that failed together do not come back together. It never passes the context's deadline.

<!-- compiles: body -->
```go
payments := httpclient.New(httpclient.Options{
	Retry: httpclient.Retry{MaxAttempts: 4},
})
```

What this repeats:

- **A request that was not sent, whatever its method.** A refused connection on a `POST` is tried again.
- **A request that was sent, only when it is idempotent.** It is idempotent when it has an `Idempotency-Key` header, its method is `GET`, `HEAD`, `OPTIONS` or `TRACE`, or you declared it with `httpclient.Idempotent`. The header is the one [bites' own servers honour](./idempotency.md), so a `POST` that carries one is answered the second time with the first answer.
- **A 429, 502, 503 or 504**, on the same terms, honouring `Retry-After` up to `Retry.MaxDelay`. A server that asks for more is not waited for: its response is returned. No other status is repeated, a 4xx above all, since repeating a refused request repeats the refusal.
- **A body only if it can be replayed.** `http.NewRequestWithContext` with a `*bytes.Reader`, `*bytes.Buffer` or `*strings.Reader` sets `GetBody`. A body wrapped in `io.NopCloser` has none, and the call says `body_not_replayable` instead of retrying without it.

### Declaring idempotence

`PUT` and `DELETE` are not repeated after they were sent unless you say so. An API's `PUT` may append, and a `DELETE` repeated after it worked answers 404.

Declare what you know about the API you call on the request's context. It is the one place a declaration can ride, since `Do` and `JSON` take the request and nothing beside it:

<!-- compiles-with: var url string; var body io.Reader -->
<!-- compiles: body -->
```go
req, _ := http.NewRequestWithContext(httpclient.Idempotent(ctx, true), http.MethodPut, url, body)
```

- `Idempotent(ctx, false)` says the opposite, for a `GET` that has an effect. `net/http` then does not write it a second time on its own either, when a connection it reused turns out dead.
- For an idempotent request that second write is allowed and is a log line.
- Without the declaration the refusal is the error above, which names it.

The second line of defence for a `POST` is the key:

<!-- compiles-with: var id string -->
<!-- compiles: body -->
```go
req.Header.Set("Idempotency-Key", id) // made once for the operation, and kept for every attempt
```

### Seeing the retries

Every retry is a log line.

- `httpclient: retrying` at Warn carries the method, the URL without its query, the attempt, `sent`, `idempotent`, the wait and the status or error.
- A retryable answer that was not retried, when retries are on, is an Info line with its `reason`.
- Inside a handler the line goes through `bites.Logger(ctx)`, so it has the request's id and joins the access log. Elsewhere, give `Options.Log`.

A call made inside a handler also sends the request's trace: a `traceparent` that names the request's span as the parent of the service called, so it appears in the same trace under your request. `NoTraceparent` turns that off for an API that should not see your trace id.

To record a client span for each attempt, give `Options.Observe` the function of the `otel` module. Its span is then the parent sent.

<!-- compiles-with: var tp trace.TracerProvider -->
<!-- compiles: body -->
```go
client := httpclient.New(httpclient.Options{Observe: otelbites.HTTPClient(otelbites.Config{TracerProvider: tp})})
```

The span has the method, the host, the status and the attempt number, and never the path or the query.

## Testing code that calls another service

Give the client a `httpclienttest.Fake` as its transport, and a test never reaches the network by accident.

The fake is a `http.RoundTripper`, so the real `Client` runs over it with its retries, its `Sent` and its limits. The test declares the calls it expects. The fake fails the test for a call it did not declare and for a declared call the code did not make. The code under test takes the `*httpclient.Client`, as in production: there is no interface to write.

<!-- compiles-with: var ctx context.Context; func charge(context.Context, *httpclient.Client, int, string) (string, error) { return "", nil } -->
<!-- compiles: decls -->
```go
func TestAChargeIsRetriedOnceAndSentWithItsKey(t *testing.T) {
	fake := httpclienttest.New(t)
	fake.Handle("POST api.example.com/charges",
		httpclienttest.Status(503),
		httpclienttest.JSON(201, map[string]string{"id": "ch_1"}))
	client := httpclient.New(httpclient.Options{
		Transport: fake,
		Retry:     httpclient.Retry{MaxAttempts: 2, BaseDelay: time.Millisecond, MaxDelay: time.Millisecond},
	})

	id, err := charge(ctx, client, 500, "key-1") // the function under test

	if err != nil || id != "ch_1" {
		t.Fatalf("id=%q err=%v", id, err)
	}
	calls := fake.CallsTo("POST api.example.com/charges")
	if len(calls) != 2 || calls[1].Header.Get("Idempotency-Key") != "key-1" {
		t.Fatalf("calls = %+v", calls)
	}
}
```

### Routes and replies

- **A route is a method, a host and a path.** It is a `ServeMux` pattern such as `GET api.example.com/users/{id}`, with the wildcards of `net/http`. The method is required. The scheme and the query are not part of it.
- **Replies are used in order, each once.** Two replies are two calls.
- **`Times(n)`** makes one answer n: `Status(503).Times(2)`.
- **`With`** sets a header: `Status(429).With("Retry-After", "3")`.
- **`Func`** works the answer out from the call, for a reply that depends on its body or its `PathValue`.
- Declare each route once, with all its replies.

### Failing the way production does

| Reply | Meaning | `Sent` | Client repeats it |
|---|---|---|---|
| `Refused()` | a connection refused | false | whatever the method |
| `Lost()` | a connection lost after the request was written | true | only when the request is idempotent |
| `Hang()` | a server that never answers | true | the call fails; give the client a short `Timeout`, or the `bitetest.Clock` it runs on and move it |

### Reading what was called

`fake.Calls()` and `fake.CallsTo(pattern)` return the calls in order. Each has the method, the URL, the headers (the `traceparent` too), the body and the path values. There is no `AssertSent`: compare them with the test's own checks.

### What fails the test

Three things fail the test, each saying what to change:

- **A call no route matches.** The message names the method, the URL without the values of its query, every route declared with how many of its replies were used, and the `Handle` line that would declare it. The call returns a not-sent, permanent error, so a client with retries does not repeat it.
- **A call after a route's last reply.** The message says to add a reply or use `Times`.
- **A reply never used.** The test fails when it ends, naming the route and the line that declared it. A handler that stopped calling its dependency is found by the test that declared the call.

Nothing is passed to the network, and there is no switch to let a call through.

### The clock

Give the client the clock your test moves, and a retry waits no time. `Options.Clock` takes the `bitetest.Clock` the app uses. The attempt timeout and the waits run on it, and the fake answers at once.

<!-- compiles-with: var fake *httpclienttest.Fake -->
<!-- compiles: body -->
```go
clk := bitetest.NewClock()
client := httpclient.New(httpclient.Options{Transport: fake, Clock: clk, Retry: httpclient.Retry{MaxAttempts: 3}})
// start the call on a goroutine, then clk.Advance(d) for each wait it makes
```

### A real server

Use a real server when a real connection is the point: a TLS handshake that fails, a connection that a server closes while the client reuses it. Any of three setups works, and the tests of the module do all three:

- Start an `httptest` server.
- Point the client at a closed port.
- Give `Options.Transport` an `*http.Transport` whose `DialContext` returns an error.

## A different policy

Make a second client. The policy is the client's, and a client costs a connection pool. Use one for payments with retries off and keys required, another for lookups that retries. There is no per-call override.

## What is not here

- **No circuit breaker.** A call to a dependency that is down costs one timeout times the attempts, and no more. It is on the [roadmap](../roadmap.md) with the use that would build it.
- **No cookie jar and no JSON helper.** The request and the response are the standard library's.
