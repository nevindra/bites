# Limits

**Every limit is on by default, a limit that is exceeded has its own status and is never a 400, and no limit can be switched off.**

**Guide:** [limits](../guide/limits.md) · **Reference:** [app](../reference/app.md), [input](../reference/input.md)

## Overview

A server that waits for a client on a goroutine per connection needs a bound on everything the client controls: the size of the head, the number of fields, the size of the body, and the time each takes. The framework ships a default for each ([ADR 0024](../adr/0024-limits-are-on-by-default.md) has the table with the value and the answer for every one), so a hello world is already safe against a trickling client.

```text
size     head, header fields, form fields, body (per route), JSON nesting, errors listed
time     head, body (per route), TLS handshake, idle keep-alive, write (per chunk of a stream)
count    connections (a share of the file descriptor limit), upload parts, uploads in flight (per route), requests running behind a limit.Concurrency
WebSocket  message, message timeout, reassembly budget, send queue, send budget, heartbeat

set by:  bites.New(bites.Options{Limits: Limits{...}})   zero field = default, negative field = panic in New
         MaxBody, BodyTimeout, MaxParts, MaxInFlight     as options on a route (a []RouteOption shares them)
```

The start-up record holds every limit under its own key, lists in `custom` the ones the application set, and the effective connection limit is the computed number, not the word "default".

## Rules

1. **Every limit is on by default and has the answer that says what went wrong.** A head over its limit is a 431, a body over its limit a 413, a body read too slowly a 408 with the connection closed, a connection past the limit is not accepted, and a WebSocket over a limit is closed with the code that names it. A limit is never the 400 of the input errors, because the request was not wrong in its content, it was too large or too slow. A head over its limit and a full server have no route to be seen on, so each is also a Warn, at most once a minute. [ADR 0024](../adr/0024-limits-are-on-by-default.md)

2. **A limit cannot be switched off.** A zero field of `Limits` means the default and a negative one makes `New` panic naming the field, since a `-1` read from a configuration as "unlimited" is the mistake this catches; `MaxBody(0)` on a route is refused at Registration. The check is in `New`, so a test app that never starts is told. [ADR 0024](../adr/0024-limits-are-on-by-default.md)
3. **The body limit and the body timeout are per route.** The value in `Options.Limits` is the default for every route that states none; routes that share a limit are given it by their Router with `Router.Defaults`, which a route that reads no body skips; the same option given to such a route itself is refused. [ADR 0024](../adr/0024-limits-are-on-by-default.md)

4. **An `Upload` or `BodyReader` route must state `MaxBody`, and only its time has a derived default; a multipart `Form` derives `MaxBody` from its types.** One number about the application's storage is the author's decision and a default is wrong in both directions, so a stream states it; the body timeout is derived from `MaxBody` at a rate floor and logged as `default`. A request in flight is bounded by connections generally, and only an upload route may bound them with `MaxInFlight(n)`, which has no default because a default would 503 legitimate traffic. A multipart `Form` has files whose `maxsize` their `validate` tags state (a `FormFile` without one is refused at Registration), so its `MaxBody` is a sum the framework does: the `maxsize` of every file field (times the `max` of its `validate` tag for a list), plus `Limits.MaxFormBytes` for the text, plus 1 KiB of framing for each of `MaxParts` parts, kept when a larger one is given and refused, naming the number, when a smaller one is. A guess written by hand (`6<<20`) was the rule before and was rejected because it drifts from the types, so a valid request answers 413 after a field is added; a list of files with no `max` has no sum, so the route is given `MaxBody` as an `Upload` is. [ADR 0024](../adr/0024-limits-are-on-by-default.md)
5. **A multipart `Form` also bounds the memory of its files, and what it cannot hold waits on disk.** A request keeps at most 256 KiB of files in memory and the app `Limits.UploadMemory` (32 MiB) in all, past which a file waits in an unlinked temporary file in `Limits.UploadDir`; one text field is bounded by `Limits.MaxFieldBytes` (64 KiB) and all the text of a request by `Limits.MaxFormBytes` (1 MiB), each a 413 located at the field. The 256 KiB and the 32 MiB are judgements, not measurements of a workload, and a spill directory on tmpfs is memory, which the start-up log warns about instead of refusing. [ADR 0024](../adr/0024-limits-are-on-by-default.md), [ADR 0044](../adr/0044-the-body-type-decides-how-a-body-is-read.md)
6. **A streaming response applies the write timeout to every chunk and lifts only its total.** A deadline over the whole of a large write would kill a slow but steady client, and a stream that never ends would otherwise have none. [ADR 0024](../adr/0024-limits-are-on-by-default.md)
7. **A limit on requests running is a middleware the application gives to a scope, with a bounded backlog.** It runs at most `Limit` requests, holds `Backlog` more for `MaxWait` in arrival order, and answers the rest 503 with `Retry-After` and a log line, not a 429, because the client did nothing wrong. [ADR 0091](../adr/0091-a-concurrency-limiter-bounds-the-requests-running-queues-a-few-and-answers-the-rest-503.md)

9. **A handler's running time is a limit too, 30 s by default.** `Limits.HandlerTimeout` bounds every typed route that states no `Timeout`, with the rules of `Timeout`, so a handler blocked on a database does not hold its goroutine and pool connection until the client leaves; a route that needs longer gives its own `Timeout`. The engine holds it rather than a middleware: a request stores its due time in its context and one watchdog timer cancels the requests past theirs, so a route with no middleware keeps the path of one. It never fires early, fires on time, and when several pass close together at most an eighth of `HandlerTimeout` late. [ADR 0024](../adr/0024-limits-are-on-by-default.md), [ADR 0032](../adr/0032-four-first-party-middleware.md)
8. **A timeout is armed only where something can wait on it.** The head's timeout is armed only for a head that did not arrive whole with the read that woke the connection, and the write deadline stays armed between the answers of a busy connection, moved forward only when less than half of it is left, so a write has between half and all of `WriteTimeout`; it is cleared when the connection goes quiet. Arming and clearing both on every request was four of a keep-alive request's five timer changes. [ADR 0024](../adr/0024-limits-are-on-by-default.md)

## Decisions

| ADR | What it decides |
|---|---|
| [0024](../adr/0024-limits-are-on-by-default.md) | the table of limits and their defaults, the status each limit is answered with, negative values refused, `MaxInFlight` for uploads |
| [0091](../adr/0091-a-concurrency-limiter-bounds-the-requests-running-queues-a-few-and-answers-the-rest-503.md) | `limit.Concurrency`: at most `Limit` requests running, a bounded backlog in arrival order, the rest 503 with `Retry-After`, said in the log, `Outcome.Err` and `Metrics` |

## Open questions

- **What a `limit.Concurrency` fails at:** it counts requests, not their cost, and not per client; a `Stream`'s life is not counted; the default backlog (`Limit`) and wait (1 s) are judgements, unmeasured against a workload ([ADR 0091](../adr/0091-a-concurrency-limiter-bounds-the-requests-running-queues-a-few-and-answers-the-rest-503.md)).
- **The rate floor of an upload's derived timeout is a judgement, unmeasured**, and one deadline covers the whole body ([ADR 0024](../adr/0024-limits-are-on-by-default.md), [ADR 0044](../adr/0044-the-body-type-decides-how-a-body-is-read.md)).
- **`MaxFields` is app-wide**, so a form with a long list raises it for every route ([ADR 0044](../adr/0044-the-body-type-decides-how-a-body-is-read.md)).
- **The cost of the `MaxInFlight` counter** is a claim, not benchmarked ([ADR 0024](../adr/0024-limits-are-on-by-default.md)).
- **The default handler timeout's soft-axis cost over TCP is not measured yet** since the engine holds it ([ADR 0032](../adr/0032-four-first-party-middleware.md)); its allocations are measured, and the figures of the middleware it replaced are in [ADR 0003](../adr/0003-the-trade-budget.md).
- **Which defaults a real workload would move** is not known; each value is a judgement stated in the ADR's table with its reason.
