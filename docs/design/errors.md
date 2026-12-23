# Errors

**How a failed request is answered: one problem+json shape for every error, an input mistake that is always a 400 listing each field, and a status found in the error chain.**

**Guide:** [errors](../guide/errors.md) · **Reference:** [errors](../reference/errors.md)

## Overview

Every error answer the framework writes is `application/problem+json` with wire names. There are three sources and each has its rule: the client's input does not fit the route (a 400 that names each field), the handler returns an error (its own status, or a 500 with no message), and the framework refuses the request itself (404, 405, 413, 415, 431, 500, 503).

```text
input mistake            400, errors[] with location (path.id, body.items[2].qty) and message, at most 20
route / limit / media    404, 405 + Allow, 413, 415, 431        same problem+json shape
handler returns error    the nearest StatusError or HasStatus in the chain -> its status and its own message
                         no status in the chain -> the app's Options.ErrorMapper functions, in order, for a foreign error type
                         still none -> 500, no message, logged
client left              nothing written, logged as abandoned
Timeout(d) route option   waits for the handler, then 503 unless it returned a success
request id               "request_id" as the last member, when a middleware set one
```

The shape of the body is taken from Huma. The reason for one shape is that, for the same mistake, other frameworks answer 400, 404, 422 or 500, name a Go field or none, or put the error's text in the body.

## Rules

1. **Every input mistake is a 400 with its errors listed, each with its location in wire names a message that names what was expected and, for the mistakes of a type, a `rule` code (`pattern` among them; with `min` and `max` for `length`, `range` and `items`) so a client can translate it without parsing English.** Decoding does not stop at the first error, and only a syntax error in a JSON body ends it. The answer's `detail` is the first of them, `location: message`, and how many more there are. At most 20 errors are listed, with `"truncated": true` when there were more, and a message never echoes more than 64 bytes of the client's value. [ADR 0012](../adr/0012-client-errors-are-400-problem-json.md)

2. **Every error the framework writes is problem+json, and carries the request ID as the last member when a middleware set one.** A `Bytes` or a `Stream` with an error status is a value the handler returns, for a body a protocol fixes, and not an error the framework writes. `ErrorBody[T](status)` states it in the API document, beside the problem of the same status. There is no other exception: bites serves no HTML page [0078](../adr/0078-a-page-for-a-browser-is-a-page-and-a-form-it-shows-again-is-a-submitted-body.md). 404, 405 (with `Allow`), 413, 415, 431, 500 and 503 share the shape, including the 500 the engine writes after a panic in a middleware. A head the engine refuses before any middleware ran has no ID to carry. [ADR 0012](../adr/0012-client-errors-are-400-problem-json.md)
3. **Only the form of a request has another status than 400.** A body whose `Content-Type` the route does not accept is a 415, and a request over a limit is a 413 or 431. 422 for input that parses but fails validation was rejected, because a client would have two codes for one kind of mistake and the distinction is the server's. [ADR 0012](../adr/0012-client-errors-are-400-problem-json.md)

4. **A located error anywhere in what a handler, a Provider or a middleware returned is the 400 that lists it: `Invalid(&in.Body.End, "must be after body.start")` in `Validate` names the field by its address, so the location is the one Registration compiled, and `InvalidAt("body.sku", ...)` names a wire location from a handler or a Provider; a plain `error` from a handler is a 500 with no message in the body, and is logged with the request.** An error that carries a status is answered with that status and its message. An `Invalid` from a handler was a 500 until 2026-11-04, a trap an agent met in the usability test. A located error may carry a rule of the application's own with `WithRule`, as `StatusError` carries a code with `WithCode`. [ADR 0049](../adr/0049-errors-are-found-with-errors-as-and-timeouts-wait.md) [ADR 0012](../adr/0012-client-errors-are-400-problem-json.md)
5. **The status is found through the whole chain (a `*StatusError`, or an application error type with an `HTTPError() *StatusError` method, the nearer one winning), and the body carries that error's own message, never the wrapping text.** `fmt.Errorf("load user: %w", bites.NotFound("no user %d", id))` is a 404 saying `no user 7`. Either may carry extra members, a machine-readable `code` (`WithCode`) and headers, since the method returns the whole answer. An answer is stated with a named constructor that takes a format and its arguments, like `fmt.Errorf` (the family covers every status a handler states; `NewError(status, format, args...)` takes the rest), never a `&StatusError{...}` literal. The framework maps no driver's errors, since that would import the driver; an application's own error type says its status with a method instead, and a type it does not own is mapped by a function it gives in `Options.ErrorMapper`, asked only when the chain has no status. An empty answer is a 204, never a 200 with no body ([ADR 0013](../adr/0013-other-statuses-are-wrapper-types.md)). [ADR 0049](../adr/0049-errors-are-found-with-errors-as-and-timeouts-wait.md)

6. **A module error that blames the client carries a status; one that blames the application's code does not.** `pg.ErrNotFound` is a 404, `storage.ErrTooLarge` a 413, `pg/jobs.ErrNotFound` a 404 and `ErrRunning` a 409, so a handler returns them as they are, with a detail that names no key, value or SQL. `password.ErrEmpty` and `password.ErrTooLong` carry none on purpose: reaching `Hash` with such a value means the Input did not bound the field, which is the application's bug and a loud 500, and the module imports no bites package. [ADR 0049](../adr/0049-errors-are-found-with-errors-as-and-timeouts-wait.md)
7. **When the context was cancelled because the client left, nothing is written and nothing is logged as an error.** The access log records the request as abandoned. The engine keeps it too: no 500 of its own when the handler set no answer or panicked, and the connection closes. [ADR 0049](../adr/0049-errors-are-found-with-errors-as-and-timeouts-wait.md)
8. **A timed-out handler is waited for, never abandoned.** The timeout cancels the request's own context with `context.DeadlineExceeded` as its cause, waits for the handler to return and answers 503 unless the handler returned a success, which is kept and logged; a handler that ran more than twice its deadline is logged at Warn. Answering while the handler still runs would mean a second goroutine touching the request and a response written while the handler might still act. [ADR 0049](../adr/0049-errors-are-found-with-errors-as-and-timeouts-wait.md)

9. **A 5xx is logged with the whole chain, and a 500 sends only its title.** A `StatusError` of 5xx, found in the chain or mapped, is logged at Error with the wrapping text, the status, the method and the path; a 4xx is not logged. `InternalServerError("save failed: %v", err)` goes to the log alone, since a message built from an error can name a table or a host. [0049](../adr/0049-errors-are-found-with-errors-as-and-timeouts-wait.md)
10. **A mistake in what the code returned is a logged 500 or a logged mistake, and `bitetest` fails on it.** An `Invalid` that points into a copy, an `InvalidAt` location the route lacks, and a nil pointer returned with a nil error carry `mistake=true`; a status the document does not list, whether the error carries it or `Options.ErrorMapper` gives it, is warned of once for each route and status. [0012](../adr/0012-client-errors-are-400-problem-json.md), [0009](../adr/0009-the-response-comes-only-from-the-return-value.md)

## Decisions

| ADR | What it decides |
|---|---|
| [0012](../adr/0012-client-errors-are-400-problem-json.md) | input mistakes are a 400 listing each field, and every error answer is problem+json |
| [0078](../adr/0078-a-page-for-a-browser-is-a-page-and-a-form-it-shows-again-is-a-submitted-body.md) | bites serves no HTML page: a form is read by the `Form` field, and a bad one is the 400 problem+json |
| [0088](../adr/0088-an-error-that-carries-data-states-its-type-with-error-status-and-sends-it-with-members.md) | an error that carries data sends a struct with `WithMembers` and states its type with `ErrorStatus[T]`, so the document and the wire agree, `WithCode` is the one untyped member, and the response codec writes both |
| [0049](../adr/0049-errors-are-found-with-errors-as-and-timeouts-wait.md) | a status is found with `errors.As`, a left client is not an error and a timed-out handler is waited for |

## Open questions

- **A handler that ignores its context is late, visibly, rather than leaked**, and holds its connection until it returns ([ADR 0049](../adr/0049-errors-are-found-with-errors-as-and-timeouts-wait.md)).
- **A `Stream` returned in time is not under the timeout's deadline** ([ADR 0049](../adr/0049-errors-are-found-with-errors-as-and-timeouts-wait.md), [responses](responses.md)).
- **The location `InvalidAt` takes is a string the compiler does not check.** `bites vet` reports a constant one the Input does not have; one built at run time is only logged, and `Invalid(&field, ...)` is the form that cannot drift ([ADR 0125](../adr/0125-bites-vet-reads-the-source-for-the-mistakes-the-compiler-and-app-check-cannot-see.md), [ADR 0012](../adr/0012-client-errors-are-400-problem-json.md), [ADR 0021](../adr/0021-validation-is-a-method-and-a-few-constraint-types.md), [request input](request-input.md)).
- **A client generated from the description that treats 400 as the only input code** is the price of refusing 422 ([ADR 0012](../adr/0012-client-errors-are-400-problem-json.md)).
