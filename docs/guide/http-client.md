# Calling other services

**Call another service over HTTP with the `httpclient` module, which says on every failure whether the request was sent, retries only what is safe to repeat, and logs each retry.**

**Reference:** [`httpclient`](../reference/httpclient.md) · **Design:** [HTTP client](../design/http-client.md)

A call that fails before its request was written (the name did not resolve, the connection was refused) is safe to repeat. A call that fails after (the connection was lost, the response did not come) is not: the server may have done the work, and sending a `POST` that charges a card again can charge it twice. `net/http` reports both as an error and leaves the difference to you. This module reports it, and retries only as far as it allows. It is a module because it needs `net/http`, which the core never imports.

```sh
go get github.com/nevindra/bites/modules/httpclient
```

## Making a call

**Make one `Client`, share it, and call `Do` with an `*http.Request` made by `http.NewRequestWithContext`.** The signature is the standard library's. A response comes back with a nil error whatever its status, so a 404 or a 503 is read from `resp.StatusCode`; an error means no response came. Each attempt has a 30 second timeout and the body is capped at 10 MiB, both on without being asked, and the request's context bounds the whole call.

```go
var charges = httpclient.New(httpclient.Options{})

func lookup(ctx context.Context, id string) (*Charge, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.example.com/charges/"+id, nil)
	if err != nil {
		return nil, err
	}
	resp, err := charges.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("charges: %s", resp.Status)
	}
	var c Charge
	return &c, json.NewDecoder(resp.Body).Decode(&c)
}
```

A body larger than `MaxResponseBody` is not cut: reading it returns an error for which `errors.Is(err, httpclient.ErrResponseTooLarge)` is true, and its message names the option. A redirect is not followed, so the 3xx is the response; the reasons are in the design page.

## Reading a failure

**Every error is an `*httpclient.Error`; read `Sent`.** False means nothing reached the server, so repeating the call is safe. True means the request may have been acted on: ask the server before you repeat anything that is not idempotent.

```go
resp, err := charges.Do(req)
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

The text of the error says the same, with what to change: `httpclient: POST https://api.example.com/pay: sent, outcome unknown (the server may have acted on it): EOF; attempt 1, not retried: the request was sent and is not idempotent; send an Idempotency-Key header, or declare it with httpclient.Idempotent(ctx, true) if repeating it is harmless`. The URL in it is the scheme, host and path: the query and the credentials never reach an error or a log line. `e.Reason` says why there was no further attempt, `e.Attempts` how many were made, and `errors.Is(err, context.DeadlineExceeded)` tells an attempt that ran out of its timeout, which has `Sent` true when the request had been written.

## Retrying

**Retries are off until `Retry.MaxAttempts` says how many attempts a call may make, 2 to 10.** The wait before each doubles from 200 ms to 10 s with a random part taken off, so clients that failed together do not come back together, and it never passes the context's deadline.

```go
var payments = httpclient.New(httpclient.Options{
	Retry: httpclient.Retry{MaxAttempts: 4},
})
```

What this repeats:

- **A request that was not sent, whatever its method.** A refused connection on a `POST` is tried again.
- **A request that was sent, only when it is idempotent**, which is: it has an `Idempotency-Key` header, or its method is `GET`, `HEAD`, `OPTIONS` or `TRACE`, or you declared it with `httpclient.Idempotent`. This is the header [bites' own servers honour](./idempotency.md), so a `POST` that carries one is answered the second time with the first answer.
- **A 429, 502, 503 or 504**, on the same terms, honouring `Retry-After` up to `Retry.MaxDelay`. A server that asks for more is not waited for: its response is returned. No other status is repeated, a 4xx above all, since repeating a refused request repeats the refusal.
- **A body only if it can be replayed.** `http.NewRequestWithContext` with a `*bytes.Reader`, `*bytes.Buffer` or `*strings.Reader` sets `GetBody`; a body wrapped in `io.NopCloser` has none, and the call says `body_not_replayable` instead of retrying without it.

`PUT` and `DELETE` are not repeated after they were sent unless you say so: an API's `PUT` may append, and a `DELETE` repeated after it worked answers 404. Declare what you know about the API you call, on the request's context:

```go
req, _ := http.NewRequestWithContext(httpclient.Idempotent(ctx, true), http.MethodPut, url, body)
```

`Idempotent(ctx, false)` says the opposite, for a `GET` that has an effect; `net/http` then does not write it a second time on its own either, when a connection it reused turns out dead. For an idempotent request that second write is allowed and is a log line. Without the declaration the refusal is the error above, which names it. The second line of defence for a `POST` is the key:

```go
req.Header.Set("Idempotency-Key", id) // made once for the operation, and kept for every attempt
```

## Seeing the retries

**Every retry is a log line.** `httpclient: retrying` at Warn carries the method, the URL without its query, the attempt, `sent`, `idempotent`, the wait and the status or error. A retryable answer that was not retried, when retries are on, is an Info line with its `reason`. Inside a handler the line goes through `bites.Logger(ctx)`, so it has the request's id and joins the access log; elsewhere give `Options.Log`.

A call made inside a handler also sends the request's trace, a `traceparent` with a span of its own for each attempt, so the service called appears in the same trace. `NoTraceparent` turns that off for an API that should not see your trace id.

## Testing

**Give the client the clock your test moves, and a retry waits no time.** `Options.Clock` takes the `bitetest.Clock` the app uses, and the attempt timeout and the waits run on it. To make a call fail, point it at a closed port, or give `Options.Transport` one whose `DialContext` returns an error; the tests of the module do both.

```go
clk := bitetest.NewClock()
client := httpclient.New(httpclient.Options{Clock: clk, Retry: httpclient.Retry{MaxAttempts: 3}})
// start the call on a goroutine, then clk.Advance(d) for each wait it makes
```

## A different policy

**Make a second client.** The policy is the client's, and a client costs a connection pool: one for payments with retries off and keys required, another for lookups that retries. There is no per-call override.

## What is not here

There is no circuit breaker: a call to a dependency that is down costs one timeout times the attempts, and no more. It is on the [roadmap](../roadmap.md) with the use that would build it. There is no cookie jar and no JSON helper; the request and the response are the standard library's.
