# HTTP client

**How an application calls another service: a package over `net/http` whose every failure says whether the request was sent, with retries that are opt-in, bounded and never a blind repeat of a write.**

**Guide:** [Calling other services](../guide/http-client.md) · **Reference:** [`httpclient`](../reference/httpclient.md)

## Overview

bites' server side is built so that a mistake is refused before the first request and a failure says what failed. The client side has the same problem in the other direction: a call that fails leaves the application not knowing whether the other service did the work. `bites/httpclient` answers that one question first, and builds the rest (retries, back-off, limits) on the answer.

```text
Do(req)
  attempt: clone the request, a timeout on the Options.Clock, a ClientTrace, Options.Observe (a client span), its span or the request's own as traceparent
    WroteHeaders fires?  no  -> Sent false: nothing reached the server
                         yes -> Sent true: it may have, and the outcome is unknown
  a response?   not 429/502/503/504 -> returned, whatever its status
  an error or a retryable status:
    stop?  retries off / attempts spent / sent and not idempotent / body not replayable / permanent / context done
           -> *Error with Sent, Attempts, Reason and the cause   (a response is returned and logged)
    wait   doubled from BaseDelay to MaxDelay, minus a random part of its half, at least Retry-After
    log    "httpclient: retrying" at Warn
  WroteHeaders twice in one attempt: net/http is writing the request again on a new connection
    idempotent -> let it, and log it      not idempotent -> cancel and close before the flush, Sent true
```

It is a package of its own because it needs `net/http` and the `bites` package never imports it, and it imports the core only for the logger, the trace and the clock.

## Rules

1. **Every failure of a call is an `*httpclient.Error` whose `Sent` says whether the request may have reached the server.** False only when the head was never handed to the connection; true when in doubt, which includes a transport that fires no trace hook. The doc comment and the text say what to do in each case. [ADR 0097](../adr/0097-an-outbound-http-client-is-a-module-whose-every-failure-says-whether-the-request-was-sent.md)
2. **Retries are opt-in and bounded.** `Retry.MaxAttempts` 2 to 10, a wait that doubles to `MaxDelay` with jitter, `Retry-After` honoured up to `MaxDelay`, never past the context's deadline. [ADR 0097](../adr/0097-an-outbound-http-client-is-a-module-whose-every-failure-says-whether-the-request-was-sent.md)
3. **A request that was sent is repeated only when it is idempotent**: declared with `Idempotent`, carrying an `Idempotency-Key`, or a `GET`, `HEAD`, `OPTIONS` or `TRACE`. `PUT` and `DELETE` need the declaration. A body is repeated only when it has `GetBody`. The transport's own second write on a dead reused connection is refused for a request that is not idempotent and logged for one that is. [ADR 0097](../adr/0097-an-outbound-http-client-is-a-module-whose-every-failure-says-whether-the-request-was-sent.md), [ADR 0090](../adr/0090-a-write-sent-again-with-the-same-idempotency-key-is-answered-with-the-first-answer.md)
4. **Only 429, 502, 503 and 504 are retried, never a 4xx and never a 500.** A response is a response: it comes back with a nil error and its status. [ADR 0097](../adr/0097-an-outbound-http-client-is-a-module-whose-every-failure-says-whether-the-request-was-sent.md)
5. **Limits are on by default**: 30 seconds for an attempt, 10 MiB for a response body, no redirect followed. [ADR 0097](../adr/0097-an-outbound-http-client-is-a-module-whose-every-failure-says-whether-the-request-was-sent.md), [ADR 0077](../adr/0077-four-principles-in-the-order-they-win.md)
6. **Nothing is skipped in silence.** Every retry is a log line, a decision not to retry a response is a log line, the error says why there was no other attempt, and a trace is sent and an option turns it off. [ADR 0097](../adr/0097-an-outbound-http-client-is-a-module-whose-every-failure-says-whether-the-request-was-sent.md), [ADR 0059](../adr/0059-the-core-carries-w3c-trace-context-and-records-no-span.md)
7. **A mistake in the options is a panic naming the line**, and a setting that would be ignored is refused. [ADR 0097](../adr/0097-an-outbound-http-client-is-a-module-whose-every-failure-says-whether-the-request-was-sent.md), [ADR 0007](../adr/0007-mistakes-are-refused-at-registration.md)
8. **A test of code that calls another service puts `httpclienttest.Fake` where the network is, and the real `Client` runs over it.** It fails the test for a call no route matches, for a call past a route's last reply and, at the end, for a reply never used; it never passes a call through and has no switch to. [ADR 0097](../adr/0097-an-outbound-http-client-is-a-module-whose-every-failure-says-whether-the-request-was-sent.md)
9. **A call to a JSON service is `httpclient.JSON[Out](c, req)`, and a status that is not 2xx is a `*StatusError` that carries the problem+json.** `Do` stays for what is not a JSON answer. The typed call is only the decoding over `Do`: the retries, `Sent`, the cap and the trace are `Do`'s. `Idempotent(ctx, bool)` stays a declaration on the request's context, the one place that fits the stdlib's `Do` signature. `httpclient.Doer` (the one method of `*Client`, so a fake fits) is the one interface of the modules: `jwt.JWKSOptions.Client` and `storage.S3Options.HTTPClient` take it, so a `Client` with its retries, its caps and its trace fetches a key set or talks to S3 and a test puts `httpclienttest.Fake` there. [ADR 0097](../adr/0097-an-outbound-http-client-is-a-module-whose-every-failure-says-whether-the-request-was-sent.md)

## Decisions

| ADR | What it decides |
|---|---|
| [0097](../adr/0097-an-outbound-http-client-is-a-module-whose-every-failure-says-whether-the-request-was-sent.md) | `bites/httpclient`: `Sent` on every error, opt-in bounded retries, the idempotent set, the statuses, the limits, the log, the trace, the `httpclienttest` double, and what was left out |
| [0090](../adr/0090-a-write-sent-again-with-the-same-idempotency-key-is-answered-with-the-first-answer.md) | the `Idempotency-Key` header the client treats as making a write repeatable, as the server side answers a repeat with the first answer |
| [0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md) | why it is a package of the core module |

## Open questions

- **A circuit breaker** is not built. Its trigger is an application whose calls to a failing dependency pile up work after the timeout times the attempts has been spent, shown by a measurement; the key (a host, a route or a name the caller gives) is decided then, by that use ([ADR 0097](../adr/0097-an-outbound-http-client-is-a-module-whose-every-failure-says-whether-the-request-was-sent.md)).
- **A metric for an outbound call** is not recorded. A span is, through `Options.Observe`: `otelbites.HTTPClient` records one client span for each attempt and its ids are the `traceparent` sent. A client counter by host and status waits for an application that asks.
- **Following redirects of `GET` and `HEAD` to the same host** is the first thing to add when an application downloads from a CDN that redirects.
- **`PUT` and `DELETE` as idempotent by default** is revisited if declaring them is noise in the applications that use the client.
- **The cost of a call** is 20 allocations and 1.6 KB beyond `http.Transport`'s own, with a time inside the spread; it has no budget row, since an outbound call is a network round trip ([ADR 0003](../adr/0003-the-trade-budget.md)).
