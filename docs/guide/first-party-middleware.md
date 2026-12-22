# CORS, request IDs, access logs and timeouts

**Register `CORS` and `RequestID` like your own middleware, give `AccessLog` to `New` as an Observer, and give a route `Timeout` as an option.**

**Reference:** [Middleware](../reference/middleware.md) · **Design:** [Middleware and Providers](../design/middleware-and-providers.md)

The four live in the root package because each reaches the app's logger, its clock and the request's memory through the `Request` it is given. Each constructor refuses a configuration that cannot work at Registration. A typo in an origin is a panic at start-up, not a missing header in production.

Read [Middleware](./middleware.md) first for what a `Middleware` is and where it is registered. The examples use one handler.

<!-- compiles: decls -->
```go
type Ping struct{}

type Pong struct {
	OK bool
}

func ping(ctx context.Context, in Ping) (Pong, error) {
	return Pong{OK: true}, nil
}

// slow waits for its context, as a handler that calls a database would.
func slow(ctx context.Context, in Ping) (Pong, error) {
	select {
	case <-time.After(10 * time.Second):
		return Pong{OK: true}, nil
	case <-ctx.Done():
		return Pong{}, bites.Cause(ctx)
	}
}
```

## Letting a browser page call the API

[`CORS`](../reference/middleware.md#middlewarecors) answers a preflight itself and adds the allow headers to every answer for a listed origin. It is app middleware: a preflight is an `OPTIONS` request that no route has, and app middleware runs before routing.

<!-- compiles: body -->
```go
app.Use(middleware.CORS(middleware.CORSOptions{
	Origins:       []string{"https://app.example.com", "http://localhost:5173"},
	Methods:       []string{"GET", "POST", "PUT", "DELETE"},
	Headers:       []string{"Content-Type", "Authorization"},
	ExposeHeaders: []string{"X-Request-ID"},
	Credentials:   true,
	MaxAge:        time.Hour,
}))
```

The fields of [`CORSOptions`](../reference/middleware.md#middlewarecorsoptions):

| Field | Meaning | Default |
|---|---|---|
| `Origins` | Allowed origins in full (`scheme://host[:port]`), matched exactly or as a wildcard subdomain (`https://*.example.com`). The single entry `"*"` allows any origin. | none |
| `AllowOrigin` | Decides, at run time, an origin that `Origins` does not list. | none |
| `Methods` | Methods a preflight may ask for, in upper case. The single entry `"*"` allows any, without `Credentials`. | GET, HEAD and POST |
| `Headers` | Request headers beyond the safelisted ones that a preflight may ask for. A JSON API names `Content-Type`, and a token needs `Authorization`. The single entry `"*"` allows any, `Authorization` included, without `Credentials`. | none |
| `ExposeHeaders` | Response headers a script may read. | none |
| `Credentials` | Allows cookies and authorization headers on cross-origin requests. | off |
| `MaxAge` | How long a browser may cache a preflight answer, in whole seconds. | the browser's default |
| `Paths` | Path prefixes CORS covers. | every path |

`Origins` or `AllowOrigin` is required.

To give CORS to an API under `/api` and not to the pages beside it, set `Paths`. Do not give it to the `/api` group. A group's middleware runs after routing, and a preflight is an `OPTIONS` request no route has, so the router would answer it 405 before CORS saw it. `bites.Use(middleware.CORS(...))` on a group or a route is refused at Registration for that reason, naming the route.

<!-- compiles: body -->
```go
app.Use(middleware.CORS(middleware.CORSOptions{
	Origins: []string{"https://app.example.com"},
	Methods: []string{"GET", "POST", "PUT"},
	Headers: []string{"Content-Type", "X-API-Key"},
	Paths:   []string{"/api"}, // /api and below; /login and /files get no CORS header
}))
```

A preflight from a listed origin is a 204 that never reaches the router:

```http
OPTIONS /ping HTTP/1.1
Host: api.example.com
Origin: https://app.example.com
Access-Control-Request-Method: GET
Access-Control-Request-Headers: authorization

HTTP/1.1 204 No Content
Vary: Origin, Access-Control-Request-Method, Access-Control-Request-Headers
Access-Control-Allow-Origin: https://app.example.com
Access-Control-Allow-Credentials: true
Access-Control-Allow-Methods: GET, POST, PUT, DELETE
Access-Control-Allow-Headers: Content-Type, Authorization
Access-Control-Max-Age: 3600
```

A preflight that is not allowed gets the same 204 with none of the allow headers, which makes the browser refuse the real request. CORS is the browser's rule, not an access control, so the server has no other answer. A request from an unlisted origin is served normally, without the headers.

- The headers of an allowed origin are added to every answer, a 404, a 405 and every problem+json included, so the page can read the error.
- The answer echoes the one origin, never a list, and carries `Vary: Origin` so a shared cache does not hand one origin's answer to another. With `"*"` there is no `Vary`.

The constructor refuses what a browser would ignore. It panics with a [`RegistrationError`](../reference/app.md#registrationerror) for:

- no origin.
- an origin that is not a full origin: a path, a trailing slash, no scheme, `"null"`, a character no host name carries, a port outside 1 to 65535, or the default port of its scheme (`https://app.example.com:443`), which a browser leaves out.
- a `*` that is not the whole leftmost label, or a wildcard over fewer than two labels (`https://*.com`).
- `"*"` beside other origins, a wildcard subdomain or `AllowOrigin`, or together with `Credentials`.
- a method or header that is not an HTTP token.
- a negative or sub-second `MaxAge`.

## Letting every tenant's subdomain call the API

A SaaS that gives each tenant a subdomain lists one wildcard instead of a hundred origins. `https://*.example.com` allows `https://acme.example.com` and `https://a.b.example.com`, and never the apex. List the apex beside it when the marketing site calls the API too.

- The scheme and the port are matched as written. `http://*.example.com` does not allow `https://acme.example.com`, and `https://*.example.com:8443` allows only that port.
- The part after `*.` needs at least two labels. `https://*.com` and `*.localhost` are refused when `CORS` is made, because one would allow every site under a top-level domain.

<!-- compiles: body -->
```go
app.Use(middleware.CORS(middleware.CORSOptions{
	Origins:     []string{"https://example.com", "https://*.example.com"},
	Headers:     []string{"Content-Type", "Authorization"},
	Credentials: true,
}))
```

A wildcard is matched label by label, not as a suffix. These are unlisted and get no `Access-Control-Allow-Origin`:

- `https://evilexample.com`, `https://example.com.evil.com`, `https://a.example.com.` and `https://a..example.com`.
- an origin with a path or a user.
- a different port or a different scheme.

With `Credentials` the answer still echoes the one exact origin, never `*`.

A tenant's own domain is decided by `AllowOrigin`, which sees the origin and nothing else.

- It is asked only for an origin that `Origins` did not match, and never for `null` or an origin that is not a lower-case `scheme://host[:port]`.
- It runs on the request's goroutine, concurrently with itself, so read a cache or a database that is safe for that.
- Keep it fast: every preflight from an unlisted origin reaches it.

<!-- compiles: body -->
```go
domains := map[string]bool{"https://shop.customer.io": true} // loaded from your tenant table
var mu sync.RWMutex

app.Use(middleware.CORS(middleware.CORSOptions{
	Origins: []string{"https://*.example.com"},
	AllowOrigin: func(origin string) bool {
		mu.RLock()
		defer mu.RUnlock()
		return domains[origin]
	},
	Credentials: true,
}))
```

Compare the whole origin against what you hold. A suffix check written by hand is how `evilexample.com` gets in: `strings.HasSuffix(origin, "example.com")` allows `https://evilexample.com`, and `strings.Contains` allows `https://example.com.evil.com`. A lookup of the exact origin, as above, cannot be fooled. For a subdomain family use the wildcard entry, which has the dot and the label rules built in. `"*"` cannot be combined with a wildcard entry or with `AllowOrigin`, since it already allows every origin.

## Giving every request an ID

[`RequestID`](../reference/middleware.md#middlewarerequestid) gives each request an ID, sets it as a response header and makes every problem+json answer carry it as `request_id`.

<!-- compiles: body -->
```go
app.Use(middleware.RequestID(middleware.RequestIDOptions{Header: "X-Correlation-ID"}))
```

[`RequestIDOptions`](../reference/middleware.md#middlewarerequestidoptions) has one field, `Header`, the name of the request and response header. It is `X-Request-ID` when empty, and it must be an HTTP token.

- **The client's ID is kept** when it is well formed: 1 to 64 bytes, each a letter, a digit or one of `-_.:`. That covers a UUID, a ULID, a hex trace ID and the IDs gateways add.
- **Anything else is replaced, not rejected.** A client's formatting mistake is no reason to fail its request. The ID is echoed in a header, in every error body and in the log, so what could split a header or break a log line is kept out.
- **With no usable ID**, it generates 16 lower-case hex digits from a random 64-bit value. That finds one request in a log. It is not a secret or a token.

```http
GET /nope HTTP/1.1
Host: api.example.com

HTTP/1.1 404 Not Found
Content-Type: application/problem+json
X-Request-ID: 0f65dfe672f324af

{"title":"Not Found","status":404,"request_id":"0f65dfe672f324af"}
```

## Logging each request

[`AccessLog`](../reference/observability.md#observeaccesslog) is an [Observer](./observability.md). It writes one `slog` record, with the message `request`, when each request has really ended, after the last byte of its answer was written. Give it to the app with `Options.Observers`, not with `app.Use`.

<!-- compiles: body -->
```go
logged := bites.New(bites.Options{Observers: []bites.Observer{observe.AccessLog(observe.AccessLogOptions{
	Logger: slog.Default(),
	Level:  slog.LevelInfo,
})}})
logged.Public().Get("/ping", ping)
```

[`AccessLogOptions`](../reference/observability.md#observeaccesslogoptions) has five fields:

| Field | Meaning | Default |
|---|---|---|
| `Logger` | The logger to write to. | the app's [`Options.Logger`](../reference/app.md#options) |
| `Level` | The level of each record. | `slog.LevelInfo` |
| `Path` | Replaces the path of each record, for a route whose path holds a secret. | the path |
| `Skip` | Routes whose successes are not logged, below. | none |
| `Headers` | Request headers to log, below. | none |

A `Path` function looks like `func(p string) string { if strings.HasPrefix(p, "/feed/") { return "/feed/[secret]" }; return p }`. A panic in it logs `[path function panicked]`, never the raw path. A logger that is not enabled at the level costs one `Enabled` call and nothing else.

The record has these attributes:

- `method`, `path` (without the query, because a query is where secrets and personal data go), `status` (what was sent), `size` (the body bytes written, after gzip) and `duration` (from the parsed head to the last byte, on the app's [clock](../reference/app.md#clock)).
- `request_id`, when a middleware set one, and `trace_id` and `span_id` when the request has a [trace](./observability.md#following-a-request-across-services).
- `streaming=true` for a [stream](./streaming.md), `abandoned=true` when the client left, which tells a vanished client from a server failure, and `panicked=true` after a panic.
- `error`, the text of the error the handler or a middleware returned, so the line of a failure says why on its own.
- Every attribute a Provider or middleware added with [`Request.AddLogAttrs`](../reference/middleware.md#requestaddlogattrs), or a handler with [`bites.AddLogAttrs(ctx, ...)`](../reference/observability.md#addlogattrs), such as the authenticated user.

```text
level=INFO msg=request method=GET path=/ping status=200 size=11 duration=0s request_id=13f054ce1fa30bca
```

Because the record is written at the real end, it tells the truth about answers a middleware cannot see.

- A stream's record has its real status, the bytes it sent and its whole life as the duration.
- A panic leaves a record with the 500 and `panicked=true`.
- A gzipped answer logs its compressed size.
- A `Problem` a middleware returned, such as an auth middleware's 401 or the 503 of `Timeout`, logs the size of the body that was sent.

Every request that reaches the app is logged, a 404, a 405 and a CORS preflight included, except a success on a route of `Skip`. The probes of [`Options.Health`](./deploying.md#health-readiness-and-the-shutdown-delay) are not logged. The record is written after the client has its answer, so a [test](./testing.md) that reads it waits for it.

**`Skip` and `Headers`.** `Skip` keeps the successes of a noisy route out of the log. A scraper that reads `/metrics` every 15 seconds writes 5,760 lines a day that say nothing.

With the route in `Skip` those lines are gone, and the request is still logged when it fails: a status of 500 or more, a panic, a stream that broke after its status, a client that gave up waiting. A 4xx is the client's mistake and stays skipped. The [observability guide](./observability.md#logging-each-request) shows it with `observe.ServeMetrics`.

An entry is the route's pattern as `Outcome.Route` has it, with its Router's prefix:

- `"/metrics"`, `"/v1/users/{id}"`.
- `"/debug/pprof/"` for a subtree mounted with `stdhttp.Handle`.
- `"/assets/{path...}"` for a `Static` at `/assets`.

`app.Check()` refuses an entry that is not the pattern of a route, naming the nearest: `Skip "/metric" is not the pattern of any route, so it would skip nothing: did you mean "/metrics"?`. It also refuses an entry that is a health path, which is never logged anyway.

`Headers` adds the request headers that say how a request came. Each name adds `header.` and its lower-case name, such as `header.user-agent=curl/8.5`, when the request carries it.

- At most **eight** names.
- A header that carries a credential is refused when `AccessLog` is called: `Authorization`, `Cookie`, and any name holding `token`, `secret`, `session`, `auth` and the like.
- To log who is calling, use `Request.AddLogAttrs` in the Provider that knows it, never the credential.

**Cost.** **2 allocations** with up to five attributes. **3** with a request ID, a trace, a header of `Headers` or any attribute beyond five, because a `slog.Record` holds five attributes inline. Eight headers cost the same 3. A request skipped by `Skip` costs nothing. It panics if more than one options value is given, and for a `Skip` or `Headers` entry it refuses.

A handler's own log lines. [`Logger(ctx)`](../reference/observability.md#logger) is the app's logger with `request_id`, `method` and `route` added, so `request_id` joins them to the access line. [`RequestIDFrom(ctx)`](../reference/middleware.md#middlewarerequestidfrom) is the ID alone, for a header you send on to another service or a field of your own. Both work on a context you derived and on one kept after the request ended.

<!-- compiles: body -->
```go
ping := func(ctx context.Context, _ struct{}) (string, error) {
	lg := bites.Logger(ctx) // request_id, method and route are on every line
	lg.Info("answering a ping")
	return "pong", nil
}
_ = ping
```

`Logger` allocates when called (the `With`), so call it once, not for each line. A request that does not call it pays nothing. `Request.RequestID` stays for a middleware or an Observer, which hold a `Request` and not a context.

## Cutting off a slow handler

[`Timeout`](../reference/middleware.md#timeout) is a route option. It cancels the request's context after a duration, waits for the handler to return, and then answers 503 unless the handler returned a success. The route states the 503 in its API document.

To give one to several routes, keep it in a `[]bites.RouteOption` and pass it to each with `opts...`. It is not middleware, so there is no order to get right, and a request no route matched has no timeout.

<!-- compiles: body -->
```go
app.Public().Get("/slow", slow, bites.Timeout(2*time.Second))
```

After the duration the context is cancelled with `context.DeadlineExceeded` as its cause. The duration is measured on the app's clock, so a [test](./testing.md) moves a `bitetest.Clock` instead of waiting.

The middleware keeps waiting. The handler is never abandoned and never answered over: Go cannot stop a goroutine, and a second writer would break the rule that the response comes only from the return value. 

When the handler returns, a success (a 2xx or 3xx value) is kept and the overrun is logged at Warn, because a 503 would make the client retry finished work. An error, a 4xx or a stream is replaced by a 503 and dropped.

```http
GET /slow HTTP/1.1
Host: api.example.com

HTTP/1.1 503 Service Unavailable
Content-Type: application/problem+json
X-Request-ID: 73d00cb857a7ebf4

{"title":"Service Unavailable","status":503,"detail":"the request did not finish in time","request_id":"73d00cb857a7ebf4"}
```

- A handler that ignores its context is late, visibly. One that ran more than twice the deadline is logged at Warn with how long it ran.
- The same context reaches a Provider's work and the middleware inside.
- If the client left first, that cancellation wins and the 503 is written to nobody.

`Timeout` on a route that returns a Stream or Events is refused. The stream's function runs after every middleware has returned, so the deadline could bound only the time to produce it, and `Limits.HandlerTimeout` does that. A stream that must end by a time ends itself on its context or its own timer.

A duration of zero or less, or a second `Timeout` on one route, is refused at Registration naming the route. For a request that finishes in time it allocates nothing, after the first.

The time limits the engine applies to every connection are on [the limits page](./limits.md).

## Combining them, and in which order

Give `AccessLog` to `New`, put `RequestID` first, then `CORS`, and give `Timeout` to the routes that need it. The first `app.Use` argument is outermost, so each middleware sees the answers of everything after it. `AccessLog`, an Observer, sees every answer whatever the order.

<!-- compiles: decls -->
```go
func newApp(logger *slog.Logger) *bites.App {
	app := bites.New(bites.Options{Logger: logger, Observers: []bites.Observer{observe.AccessLog()}})
	app.Use(
		middleware.RequestID(),
		middleware.CORS(middleware.CORSOptions{
			Origins: []string{"https://app.example.com"},
			Headers: []string{"Content-Type", "Authorization"},
		}),
	)
	app.Public().Get("/ping", ping)
	app.Public().Get("/slow", slow, bites.Timeout(2*time.Second))
	return app
}
```

Why each goes where it does:

- **`RequestID` first**, so every answer written inside it, a preflight and a 404 included, carries the ID. It is the one order the framework enforces: given after another middleware, or to a Router or a route, it is refused at Registration with the line to change. A panic recovered by the engine after the ID was set carries it in the 500's body and in the same header, although the chain never returned.
- **`AccessLog` is not in the chain.** It reads the ID that `RequestID` set and the answer that was sent, such as the CORS 204 and the timeout's 503, when the request has ended.
- **`CORS` outside every route's `Timeout`**, as it always is, so the 503 of a timeout still carries the CORS headers and the page can read it.
- **A route's `Timeout`** runs after routing, inside all of these.

A panic recovered by the engine is a 500 written after these middleware were left. It still carries what the client needs to read it: the request ID's header, and the CORS headers for the origin CORS decided before it called the route, so a browser shows the page the 500 and not a CORS error.

- A panic before CORS has decided, in a middleware registered outside it or in `AllowOrigin`, gets no CORS headers. That is another reason to register CORS first.
- Security headers and rate-limit headers are not on that 500.
- Its access record says `status=500` and `panicked=true`.
