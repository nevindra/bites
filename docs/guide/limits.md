# Limits and timeouts

**Set the limits of an app, a group or a route with `Limits` and route options. All are on by default.**

**Reference:** [`Limits`, route options](../reference/app.md#limits) · **Design:** [Limits](../design/limits.md)

A server with no limit has one anyway: its memory. bites sets every limit, and none can be switched off. The start-up log states each one and lists those you set.

A zero field of [`Limits`](../reference/app.md#limits) takes its default. A negative one makes `New` panic: a `-1` read from a config as "unlimited" is a mistake to stop at boot, not to replace silently.

<!-- compiles: decls -->
```go
func newApp() *bites.App {
	return bites.New(bites.Options{Limits: bites.Limits{
		MaxBody:      4 << 20,
		IdleTimeout:  2 * time.Minute,
		WriteTimeout: 10 * time.Second,
	}})
}
```

## The limits and their defaults

Give [`Limits`](../reference/app.md#limits) to [`Options.Limits`](../reference/app.md#options). Fields left at zero keep these defaults.

| Field | Default | When it is passed |
|---|---|---|
| `MaxHead` | 8 KiB | the request head is answered 431 |
| `MaxFields` | 100 | more header fields are a 431; more fields of a `Form` body are a 413; more members of a map in a `Query` (without a `validate:"max=N"` tag) are a 400 |
| `MaxBody` | 1 MiB, per route | a 413 |
| `HeadTimeout` | 10 s | the connection is closed |
| `BodyTimeout` | 30 s, per route (longer for a `MaxBody` over 3.75 MiB) | a 408 |
| `IdleTimeout` | 60 s | the idle keep-alive connection is closed |
| `WriteTimeout` | 30 s | the connection is closed |
| `MaxConns` | 90% of the file descriptor limit | the connection is not accepted |
| `MaxDepth` | 64 levels of JSON nesting | a 400 |
| `MaxRefusedDrain` | 256 KiB of unread body drained after an early response or refusal (time-bounded) | draining stops and the connection closes |
| `HandshakeTimeout` | 10 s | the TLS handshake fails and the connection is closed |
| `HandlerTimeout` | 30 s, per route, for a route that states no `Timeout` | the handler's context is cancelled; a 503 unless the handler returned a success |
| `MaxMessage` | 64 KiB | the WebSocket is closed with 1009 |
| `MessageTimeout` | 30 s | the WebSocket is closed with 1008 |
| `ReassemblyBudget` | 64 MiB | the WebSocket that would pass it is closed with 1013 |
| `SendQueue` | 1 MiB | the WebSocket is closed with 1008 |
| `SendBudget` | 64 MiB | the WebSocket or event reader holding the most is closed, a socket with 1013 |
| `MaxSocketsPerAddr` | 64 open WebSockets per client address | a 429 before the upgrade |
| `HeartbeatInterval` | 30 s | (how often the server pings) |
| `MissedPongs` | 2 | the WebSocket is closed with 1008 |
| `MaxFieldBytes` | 64 KiB, one text field of a multipart `Form` | a 413 located at the field |
| `MaxFormBytes` | 1 MiB, all the text of a multipart `Form` | a 413 located at the field that passed it |
| `UploadMemory` | 32 MiB of multipart `Form` file bytes in memory, all requests together | the file goes to a temporary file, and the client is told nothing |
| `UploadDir` | `os.TempDir()` | (where those temporary files go; `New` panics when it does not exist or is not writable) |
| `UploadRetryAfter` | 5 s | `Retry-After` (rounded up to whole seconds) on a `MaxInFlight` 503 (`code: "upload_busy"`) |

The values are in `Limits.withDefaults`. The errors listed in one 400 are capped at **20**, not configurable.

The start-up record lists in `custom` what you set, so a limit left at its default is not there:

```text
level=INFO msg="bites: settings" naming=snake_case max_head_bytes=8192 max_header_fields=100 max_body_bytes=4194304 head_timeout=10s body_timeout=30s idle_timeout=2m0s write_timeout=10s tls_handshake_timeout=10s handler_timeout=30s max_connections=471852 json_depth=64 max_refused_drain_bytes=262144 errors_listed_in_a_400=20 shutdown_grace=25s health_paths="/livez, /readyz (public)" hosts="api.example.com (any other is a 421)" idle_connections_park=on unknown_query_keys=rejected trusted_proxies=none custom="[max_body_bytes idle_timeout write_timeout hosts]"
```

## Raising the body limit for one route

`MaxBody` and `BodyTimeout` are route options. Set them on one route, or for every route on a Router with [`Router.Defaults`](./routing.md#grouping-routes).

<!-- compiles: decls -->
```go
type Import struct {
	Body []struct{ Name string }
}

func importUsers(ctx context.Context, in Import) (bites.NoContent, error) {
	return bites.NoContent{}, nil
}
```

<!-- compiles: body -->
```go
bulk := app.Public().Group("/bulk")
big := []bites.RouteOption{bites.MaxBody(16 << 20), bites.BodyTimeout(time.Minute)}
bulk.Post("/users", importUsers, big...)
bulk.Post("/small", importUsers, bites.MaxBody(1<<10), bites.BodyTimeout(time.Minute))
```

- [`MaxBody(n)`](../reference/input.md#maxbody) is the most bytes of request body the route reads.
- [`BodyTimeout(d)`](../reference/input.md#bodytimeout) is how long it waits for the body.

Both must be positive. `MaxBody(0)` or a nil option is refused, naming where it was given: at the call for a `nil` option, from `App.Check` for the others.

**Large bodies:** when neither the route nor `Options.Limits` gave a `BodyTimeout`, the route's is `max(30 s, MaxBody / 128 KiB/s)`.

A route with `MaxBody(8<<20)` waits **64 s**, because 30 s would need 2.2 Mbit/s and a slower link would get a 408 on every request. At or below 3.75 MiB it stays 30 s. The start-up log lists each route it moved (`route PUT /parts: body timeout, derived from max body bytes`). A `BodyTimeout` you give is used as it is.

**Upload routes:** a route whose Body is an `Upload` or a `BodyReader` has no default `MaxBody`. How much it may receive is the application's decision, so a route without one is refused at Registration. Its body timeout is derived from the size, `max(30 s, MaxBody / 128 KiB/s)`, and logged as `default`. Two more options bound it, explained in [forms and uploads](./forms-and-uploads.md):

- [`MaxParts(n)`](../reference/input.md#maxparts) is the most parts of one upload, **128** by default. More is a 413.
- [`MaxInFlight(n)`](../reference/input.md#maxinflight) bounds the uploads of the route running at once. It has no default, because one would turn away real traffic, and the start-up log says `unlimited` for a route without it.

**Multipart `Form` routes:** when the route gives no `MaxBody`, its types give one. It is the sum of:

- the `maxsize` of every file field's `validate` tag (a list of files counts `maxsize` times its `max`);
- `Limits.MaxFormBytes`, when the form has a text field;
- 1 KiB of framing for each of `MaxParts` parts (128 KiB by default).

The start-up log shows it as the route's `max_body_bytes`, with `max_body_bytes_derived_from`, and not in `custom`.

A `MaxBody` you give is kept when it is at least that sum, and refused, naming the number, when it is smaller. A file field with no `maxsize`, or a list with no `max`, cannot be summed, so the route needs a `MaxBody` as an `Upload` does.

A form route adds bounds of its own:

- One file is bounded by its `maxsize`, a 413 at the file's field.
- A request keeps at most **256 KiB** of files in memory (fixed in code), and the app keeps `UploadMemory` in all. Past either, a file waits on disk.
- So the disk a route may use is `MaxBody` a request and `MaxInFlight` requests.

The 256 KiB and the 32 MiB are judgements, not measurements of a workload. The start-up log states the worst case of each such route and warns when `UploadDir` is on `tmpfs`, where a file written is memory. See [forms and uploads](./forms-and-uploads.md#receiving-a-form-with-its-files).

[`MaxMessage(n)`](../reference/websocket.md#maxmessage) is the same kind of option for a [WebSocket](./websockets.md) route or group.

## What a client sees when a limit is passed

Most limits are answered in problem+json. The ones that protect the connection close it. The exact body is the `detail` shown.

```http
POST /bulk/small HTTP/1.1
Host: api.example.com
Content-Type: application/json
Content-Length: 4000

HTTP/1.1 413 Content Too Large
Content-Type: application/problem+json
Connection: close

{"title":"Content Too Large","status":413,"detail":"request body too large: this route reads at most 1024 bytes"}
```

- **413, `request body too large: this route reads at most N bytes`.** The body is over the route's `MaxBody`, which the detail names. A declared `Content-Length` over it is answered before `100 Continue`, so a client that waits for it never sends the body; a chunked body over it is answered as it arrives. The connection closes.
  - A urlencoded `Form` with more fields than `MaxFields`, or an upload with more parts than `MaxParts`, is also a 413 with its own detail (`request body has too many fields`, `the upload has more parts than this route allows`).
- **408, `request body too slow`.** The body did not arrive within the route's `BodyTimeout`; a client that sends a byte a second is caught here. The connection closes.
- **431, `request head too large` or `too many header fields`.** The head is over `MaxHead`, or has more than `MaxFields` fields. The `detail` names the limit and its number. The connection closes.
  - Every refused head is also a Warn with the reason, at most one a minute for the 431s and one for the rest.
- **503 with `code: "upload_busy"` and `Retry-After`.** The upload route already has `MaxInFlight` uploads running, answered after the head and before `100 Continue`, so the client never sends the body. `Retry-After` defaults to **5 s** and is configured with `Limits.UploadRetryAfter`. The connection closes.
- **503 with `Retry-After: 1`, from a `limit.Concurrency`.** The route's limit on requests running is reached and its backlog is full, or the request waited `MaxWait`, or the server is shutting down. See [Capping the requests a route runs at once](#capping-the-requests-a-route-runs-at-once). The connection stays open.
- **400.** JSON nested deeper than `MaxDepth`.
- **Nothing.** A head that does not arrive within `HeadTimeout`, a TLS handshake over `HandshakeTimeout`, an idle connection over `IdleTimeout`, and a write that takes longer than `WriteTimeout` close the connection with no answer, because there is nobody to answer or nothing the client would read. A connection over `MaxConns` is not accepted: the engine stops calling `accept` and the kernel's backlog holds the rest. A Warn says the server is full, at most once a minute.

## Capping the requests a route runs at once

A [`limit.Concurrency`](../reference/limit.md#limitconcurrency) lets at most `Limit` requests run behind it, holds a few more for a moment, and answers the rest 503 with `Retry-After`.

Use it for a handler too costly to run unbounded, such as a report over a year of data. Connections bound how many requests there are. Nothing else bounds how many reach that handler at once.

<!-- compiles: body -->
```go
reports := limit.NewConcurrency(limit.ConcurrencyOptions{Name: "reports", Limit: 4})
app.Public().Get("/reports/year", func(ctx context.Context, in struct{}) (bites.Text, error) {
	return bites.Text{}, nil
}, bites.Use(reports))
```

`Name` and `Limit` are required. The rest has a bounded default:

- `Backlog` is how many requests may wait for a slot when `Limit` are running. Zero means `Limit`.
- `MaxWait` is how long one may wait. Zero means **one second**.
- A request that finds the backlog full is refused at once. One that has waited `MaxWait` is refused then.
- Waiting is first come first served: a slot that frees goes to the longest waiter.
- `NoBacklog: true` refuses as soon as `Limit` are running. Zero is not "none", it is the default. Give `NoBacklog` with neither `Backlog` nor `MaxWait`.

**Scope:** the limiter is a middleware, and where you give it decides what is counted.

- `app.Use(l)` bounds every request the app serves, a 404 included.
- `Use(l)` on a group bounds the group. On a route, the route.
- One limiter given to several places is one limit for all of them, so a group's routes share its slots.
- To give each route its own limit, make one limiter for each, each with its own `Name`. Two limiters of one `Name` are refused at Registration, naming both places.

Put a [`limit.Rate`](./security.md#limiting-requests) outside it (give it first). The limiter shares the handler's capacity in arrival order and does not tell clients apart, so without a limit for each client one client's burst fills the backlog.

**What a client sees:** a refused request is a 503 problem+json whose detail names the limiter and says why. `Retry-After` is in whole seconds: `MaxWait` rounded up, at least 1.

```http
HTTP/1.1 503 Service Unavailable
Content-Type: application/problem+json
Retry-After: 1

{"title":"Service Unavailable","status":503,"detail":"the \"reports\" limit of 4 running requests is reached and its backlog of 4 is full; retry in 1 s"}
```

It is a 503 and not a 429, because the client did nothing wrong. The server cannot take the request now, whoever sent it, and a proxy may retry a 503 on another instance. A client that retries should add jitter to the `Retry-After`, or the requests refused together come back together.

**What you see:**

- The first refused request writes a Warn line, `bites: load shed: a concurrency limit is refusing requests with 503`. It carries the limiter, the reason, the running and waiting counts, and the number refused since the last line. While the overload goes on there is at most one line a second.
- In an Observer, `errors.Is(out.Err, limit.ErrShed)` tells a request the limiter refused from a 503 the handler chose.
- [`Metrics`](./observability.md) counts them in `bites_requests_shed_total{method,route}`.
- A request that waited and then ran has `limiter` and `limiter_wait` in its access record, so a slow request is not read as a slow handler.

For a gauge of your own, `Stats()` returns `Running` and `Waiting` and the counts of what became of every request that queued:

<!-- compiles: body -->
```go
reports := limit.NewConcurrency(limit.ConcurrencyOptions{Name: "reports", Limit: 4})
s := reports.Stats()
slog.Info("reports", "running", s.Running, "waiting", s.Waiting, "shed", s.ShedFull+s.ShedWait)
```

**Leaving:** a request that leaves gives its place back.

- When the client disconnects while its request waits, or a [`bites.Timeout`](./first-party-middleware.md#cutting-off-a-slow-handler) given before the limiter in the route's options passes, the request leaves the backlog and takes no slot. It is not counted as shed.
- A handler that panics or returns an error releases its slot.
- When [Shutdown](./deploying.md) begins (after `Options.ShutdownDelay` has served for its length), the requests waiting are refused at once with a 503 and `Retry-After` so their clients retry elsewhere. The ones running finish.

**What it does not count:**

- A `Stream` or `Events` that a handler returns runs after the middleware has returned, so the limit bounds the time to produce it, not its life.
- The limit is by request, not by cost, and not by client.
- A limiter belongs to one app.
- An `Upload` route may carry both this and [`MaxInFlight`](../reference/input.md#maxinflight). `MaxInFlight` refuses at once, before `100 Continue`, so the client never sends the body. This one bounds the handler's work.

## Timeouts

Four timeouts bound a connection, and a fifth bounds the handler.

- `HeadTimeout` is the time to read a request head. It bounds a client that opens a connection and trickles bytes.
- `BodyTimeout` is the time to read a body, per route.
- `IdleTimeout` is how long a keep-alive connection waits for its next request. It is **60 seconds**, above common load balancer idle timeouts, so the balancer closes first. Idle connections are [parked](./deploying.md#idle-connections-and-memory) and cost little.
- `HandlerTimeout` is how long a typed route's handler may run: **30 seconds** by default, for every route that states no [`bites.Timeout(d)`](./first-party-middleware.md#cutting-off-a-slow-handler). A route that needs longer gives its own `Timeout`. A route with a `Body` or a `Form` gets its `BodyTimeout` on top. The 503 is not listed on every route of the API document.
- `WriteTimeout` is the time one write may take. A [stream](./streaming.md#slow-clients-and-write-deadlines) applies it to every chunk of at most 64 KiB and lifts only the total duration, so a long download is not cut and a client that never reads is.

The handler deadline never fires early and fires on time, so `clk.Advance(d)` reaches it in a test. When several pass close together, one fires at most an eighth of `HandlerTimeout` late: **1 second** at the default.

Both `HandlerTimeout` and `bites.Timeout` set a real `ctx.Deadline()` on the handler's context, so downstream database queries and HTTP calls inherit the remaining budget automatically.

A test moves these on a `bitetest.Clock` and never waits: see [testing](./testing.md#moving-time).

## WebSocket limits

Each WebSocket limit closes the socket with the status RFC 6455 gives:

| Limit | Close status |
|---|---|
| `MaxMessage` | 1009 |
| a message not finished in `MessageTimeout` | 1008 |
| `ReassemblyBudget`, for the socket that would pass it | 1013 |
| `SendBudget`, for the socket holding the most | 1013 |
| `SendQueue` | 1008 |
| a ping unanswered `MissedPongs` times in a row, one every `HeartbeatInterval` | 1008 |

A route whose `MaxMessage` is above the app's `ReassemblyBudget` is refused at Registration, because its message could never be assembled.
