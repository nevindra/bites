# Middleware

**Wrap a route in a `Middleware` that sees the request head, calls the rest of the chain, and returns the answer to send.**

**Reference:** [Middleware](../reference/middleware.md) · **Design:** [Middleware and Providers](../design/middleware-and-providers.md)

This page writes two middleware, then covers where each kind is registered, the order a request meets them and what a middleware cannot see. The four the framework ships (CORS, request IDs, access logs, timeouts) are on [the next page](./first-party-middleware.md).

The examples share one handler.

<!-- compiles: decls -->
```go
type Ping struct{}

type Pong struct {
	OK bool
}

func ping(ctx context.Context, in Ping) (Pong, error) {
	return Pong{OK: true}, nil
}
```

## Answering before the handler runs

A [`Middleware`](../reference/middleware.md#middleware) has a `Serve` method. It takes the context, a read-only [`Request`](../reference/middleware.md#request) and a [`Next`](../reference/middleware.md#next), and returns a [`Response`](../reference/middleware.md#response) and an error. [`bites.MiddlewareFunc`](../reference/middleware.md#middlewarefunc) makes one from a function.

To short-circuit, return without calling `next`. To pass the request on, call [`next.Call`](../reference/middleware.md#nextcall).

<!-- compiles: decls -->
```go
// killSwitch answers 503 while off reports that the routes are switched off.
func killSwitch(off func() bool) bites.Middleware {
	return bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
		if off() {
			return bites.Response{}, bites.ServiceUnavailable("switched off for now")
		}
		return next.Call(ctx), nil
	})
}
```

To refuse a request, return an error. `return bites.Response{}, bites.ServiceUnavailable("switched off for now")` is answered as a handler's error is: a problem+json carrying the request ID. The middleware outside this one sees that answer as a `Response`.

- Any [`StatusError`](../reference/errors.md#statuserror) works: `Forbidden`, `TooManyRequests`, `ServiceUnavailable`.
- So does an error of your own that states its answer with `HTTPError`.
- There is no other way to refuse, so a middleware and a handler refuse the same way.

[`Next.Call`](../reference/middleware.md#nextcall) never returns an error. An error from the handler, a Provider or an inner middleware is already a problem+json `Response` when `Call` returns, so the middleware outside always sees the final status.

**Same goroutine:** call `next` on the goroutine `Serve` runs on, before `Serve` returns.

| What the middleware does | What happens |
|---|---|
| Returns while a `Call` runs on another goroutine | The answer waits for that `Call`, and an Error is logged |
| Calls `next` after it has returned | No handler runs, `Call` returns a 500 `Response` and logs |
| Calls `next` twice at once | The second `Call` returns a 500 `Response` and logs |
| Calls `next` again after the first `Call` returned | The handler runs again: return the last `Response` |
| Returns the `Response` of an earlier `Call` | The answer is a 500, and an Error is logged |

To bound a handler's time, use the route option [`Timeout`](./first-party-middleware.md), not a timer in a middleware.

```http
GET /ping HTTP/1.1
Host: example.com

HTTP/1.1 503 Service Unavailable
Content-Type: application/problem+json

{"title":"Service Unavailable","status":503,"detail":"switched off for now"}
```

[`req.Cookie(name)`](../reference/middleware.md#requestcookie) returns the value of the first cookie of that name and whether there was one, with no allocation:

<!-- compiles-with: var req bites.Request; var next bites.Next -->
<!-- compiles: body returns (bites.Response, error) -->
```go
if theme, ok := req.Cookie("theme"); ok {
	req.AddLogAttrs(slog.String("theme", theme))
}
return next.Call(ctx), nil
```

It reads the `Cookie` header as the `Cookie` section does: quotes removed, malformed pairs skipped. A handler does not use it. It names the cookie in the `Cookie` section of its Input and receives it decoded and checked.

## Adding a header on the way out

A middleware that calls `next.Call` gets the answer back. It may add headers and change the status before returning it. The methods that change a `Response` take a pointer, so the value is a variable.

<!-- compiles: decls -->
```go
func servedBy(name string) bites.Middleware {
	return bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
		res := next.Call(ctx)
		res.AddHeader("X-Served-By", name)
		return res, nil
	})
}
```

| Method | Does |
|---|---|
| [`Response.AddHeader`](../reference/middleware.md#responseaddheader) | adds a line after any with the same name |
| [`Response.SetHeader`](../reference/middleware.md#responsesetheader) | replaces a value a middleware already set |
| [`Response.SetStatus`](../reference/middleware.md#responsesetstatus) | changes the status and keeps the body |
| [`Response.Status`](../reference/middleware.md#responsestatus), [`ContentType`](../reference/middleware.md#responsecontenttype), [`Size`](../reference/middleware.md#responsesize), [`Streaming`](../reference/middleware.md#responsestreaming) | say what the answer is |

To replace the answer, return a fresh one. [`NewResponse`](../reference/middleware.md#newresponse) makes one with a status, and [`Response.SetBody`](../reference/middleware.md#responsesetbody) gives it a short body.

<!-- compiles: decls -->
```go
var maintenance = bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
	res := bites.NewResponse(503)
	res.SetBody("text/plain; charset=utf-8", "back soon\n")
	res.AddHeader("Retry-After", "120")
	return res, nil
})
```

## Registering middleware on the app, a Router or a route

Where a middleware is registered decides which requests it sees.

[`app.Use`](../reference/app.md#appuse) adds app middleware, which runs before the route is matched.

- It sees every request, including those that will be a 404 or a 405, and a CORS preflight, which no route has.
- Only the health paths and the 421 of a host [`Options.Hosts`](../reference/app.md#options) does not list are answered before it.
- The first one given is outermost.
- It may be called before or after the routes, because `App.Check` compiles the routes.

[`Router.Use`](../reference/app.md#routeruse) adds middleware to every route of a Router and of the groups made from it, in any order relative to the routes. The option [`bites.Use`](../reference/middleware.md#use) does the same on one route.

<!-- compiles-with: var reportsOff, ordersOff func() bool -->
<!-- compiles: body -->
```go
app.Use(servedBy("a"))

reports := app.Public().Group("/reports")
reports.Use(killSwitch(reportsOff))
reports.Get("/ping", ping)

app.Public().Get("/ping", ping, bites.Use(servedBy("route")))
orders := app.Public().Group("/orders")
orders.Use(killSwitch(ordersOff))
orders.Get("/ping", ping)
```

Group and route middleware run after the match. A request for `/reports/nothing` never reaches `killSwitch`: the 404 is answered inside `servedBy("a")` and nowhere else.

Use the app level for what every answer needs (an ID, a log line, CORS). Use a group or a route for what only some routes need (a timeout, a kill switch). Who may call a route is not a middleware: it is a [policy](./policies.md), and [`bites.BearerToken`](../reference/policies.md#bearertoken) checks a shared token.

## The order a request goes through

Within one list the first middleware given is outermost, and the answer comes back through them in reverse.

1. App middleware, in the order of the `app.Use` calls.
2. The route is matched. A 404 or a 405 is produced here.
3. Group middleware from the outermost group inward, then the route's own.
4. The [Providers](./providers.md) the Input needs, with the route's [policies](./policies.md) after the Providers they need and before the Input's other Providers.
5. The Input is decoded and its `Validate` method runs.
6. The handler.

Providers and decoding come after middleware. A middleware that refuses a request spares the cost of both, and a request with a malformed body to a switched-off route is told about the switch, not the body.

## Default-deny: a middleware built for each route

Every route already states who may call it, or it does not start. That is a [policy](./policies.md), and it is where a check of the caller belongs. `UseEach` is for what a policy is not: a middleware that needs the route's identity, such as an audit row keyed on the operation ID.

A middleware from `app.Use` runs before the route is matched, so it cannot know which route it serves. [`UseEach`](../reference/middleware.md#useeach) builds a middleware for each route at Registration, from the route's identity, and can refuse the route.

An audit table needs this: every route needs an entry, a route without one must not be served, and a short exempt list skips the record. A `Use(audit("deals.list"))` on each route cannot do it, because a route registered without it goes unrecorded and nothing says so.

The function is called once for each route with a [`RouteInfo`](../reference/middleware.md#routeinfo):

- the method, and the pattern with its groups' prefixes.
- the operation ID the API document gives the route, and the tags.
- whether it is a WebSocket or a Static route.
- `Mounted`: true for a [mounted `net/http` handler](./mounting-net-http.md), which has no operation ID.
- `Builtin`: `"openapi"` or `"metrics"` for the two routes the app registers for itself, empty for every route you wrote.

It returns a middleware for that route, `nil` for none (the exempt list), or an error, which refuses the route.

<!-- compiles: decls -->
```go
var actions = map[string]string{
	"deals.list":   "view the deals",
	"deals.create": "open a deal",
}

var exempt = map[string]bool{"health.check": true}

// auditFor is the function given to UseEach.
func auditFor(record func(action string, status int)) func(bites.RouteInfo) (bites.Middleware, error) {
	return func(r bites.RouteInfo) (bites.Middleware, error) {
		if r.Mounted || exempt[r.OperationID] {
			return nil, nil // a net/http mount, or an exempt route: no record
		}
		action, ok := actions[r.OperationID]
		if !ok {
			return nil, errors.New("operation " + strconv.Quote(r.OperationID) + " has no audit action in the table")
		}
		// The middleware closes over action: no lookup at request time.
		return bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
			res := next.Call(ctx)
			record(action, res.Status()) // the final status, a policy's 401 or 403 included
			return res, nil
		}), nil
	}
}
```

<!-- compiles: body -->
```go
app.UseEach(auditFor(func(action string, status int) {
	slog.Info("audit", "action", action, "status", status)
}))

app.Public().Get("/deals", ping, bites.OperationID("deals.list"))
app.Public().Post("/deals", ping, bites.OperationID("deals.create"))
app.Public().Get("/healthz", ping, bites.OperationID("health.check"))
```

A route registered with an operation ID that is not in the table, or with none, stops the program at start. The generated `getDealsById` is looked up like any other.

```text
GET /deals/{id}: the function given to UseEach (at main.go:21) refused the route: operation "getDealsById" has no audit action in the table
	registered at main.go:27
```

### A row that needs a policy

Some rows say the route's own policy must be a superadmin's. [`r.Requires`](../reference/middleware.md#routeinforequires) asks.

<!-- compiles-with: type Admin struct{ Super bool } -->
<!-- compiles: decls -->
```go
func isSuperadmin(ctx context.Context, u Admin) error {
	if !u.Super {
		return bites.Forbidden("superadmins only")
	}
	return nil
}

// One variable: Require and the guard are given the same Policy.
var superadmin = bites.Allow(isSuperadmin)

var superadminOnly = map[string]bool{"users.delete": true}

func guardSuperadmin(r bites.RouteInfo) (bites.Middleware, error) {
	if superadminOnly[r.OperationID] && !r.Requires(superadmin) {
		return nil, errors.New("operation " + strconv.Quote(r.OperationID) + " is a superadmin's: add it to app.Require(superadmin)")
	}
	return nil, nil
}
```

<!-- compiles: body -->
```go
app.UseEach(guardSuperadmin)

app.Require(superadmin).Delete("/users", ping, bites.OperationID("users.delete"))
```

On a Router that only asks for sign-in, the same route stops the program at start.

```text
DELETE /users: the function given to UseEach (at main.go:21) refused the route: operation "users.delete" is a superadmin's: add it to app.Require(superadmin)
	registered at main.go:23
```

- `Requires` compares the `Policy` value. A second `bites.Allow(isSuperadmin)` is another Policy, so no route requires it.
- An `AnyOf(superadmin, token)` does not require `superadmin`: the token gets in too.
- A public route requires no Policy.

**Order.** The built middleware runs inside every `Use` middleware of the route, next to the handler. It runs before the route's Providers and policies, so `next.Call` answers their 401 or 403 too. It does not see what an outer middleware refused, so an audit of every refusal belongs to an [Observer](./observability.md). Several `UseEach` calls apply outermost scope first: the app's, a group's, then the route's own.

**Scope.** `UseEach` reaches every route of its scope, added before or after the call, like `Use`. `App.Check` calls the function once for each route, so no route is skipped, which is what default-deny must not do. It exists on the app (`app.UseEach`), on a Router (`g.UseEach`) and as a route option (`bites.UseEach`).

Every route is passed to the function:

- A typed route. A [mounted `net/http` handler](./mounting-net-http.md) is one for each method it serves, with `Mounted` set and no operation ID. Exempt or guard it by `Mounted`.
- A WebSocket route and a Static route.
- The two routes the app registers for itself: the API document from `OpenAPI` and the page from `observe.ServeMetrics`, with `Builtin` set.

A built-in route is passed like any other. The function above refuses `/openapi.json` unless it returns nil for `r.Builtin == "openapi"`. A function that refuses what it does not know stops the program at start with `OpenAPI /openapi.json: the function given to UseEach ... refused the route`, which is the loud answer you want. The docs UI of the `docsui` module is an ordinary typed route.

Not passed:

- The paths of `Options.Health`, which are answered before routing so that a load balancer's probe needs no credential.
- A 404 or a preflight, which have no route.

Protect those with app middleware. The function runs at Registration and must not register routes. To require a signed-in user on every route, use [`app.Require`](./policies.md).

## What a middleware cannot see

A middleware sees the request head and the status, content type and size of the answer. It sees nothing of either body.

A [`Request`](../reference/middleware.md#request) has [`Method`](../reference/middleware.md#requestmethod), [`Path`](../reference/middleware.md#requestpath) (still percent-encoded), [`RawQuery`](../reference/middleware.md#requestrawquery), [`Host`](../reference/middleware.md#requesthost), [`Header`](../reference/middleware.md#requestheader), [`RemoteAddr`](../reference/middleware.md#requestremoteaddr) and [`RequestID`](../reference/middleware.md#requestrequestid). The body is not part of the view: the Input decodes it once, and no pooled buffer reaches a middleware.

On the way out:

- A `Response` holds the headers middleware added. A header the handler set (the `Header` of a wrapper, a `Location`, a `Set-Cookie`) is not visible and cannot be replaced.
- A middleware can add headers and change the status. To replace more, return a fresh `Response`, and the inner answer is dropped.
- A stream is seen as `Streaming()` true with `Size()` 0. A middleware that replaces it means its function never runs.
- Compression and ETags are engine features for the same reason.

A `Request`, a `Next` or a `Response` kept past the call is harmless. The strings in a `Request` are copies, and the state behind them is checked on every use. A kept `Next.Call` runs no handler, answers a 500 `Response` and logs. `SetRequestID` does nothing. A kept `Response` has no headers and ignores `AddHeader`.

## Giving a request an ID and adding log attributes

[`Request.SetRequestID`](../reference/middleware.md#requestsetrequestid) gives the request an ID that every problem+json answer then carries as `request_id`. The [`RequestID`](./first-party-middleware.md#giving-every-request-an-id) middleware calls it for you. Write your own only to take the ID from somewhere else.

[`Request.AddLogAttrs`](../reference/middleware.md#requestaddlogattrs) adds attributes to the request's log record. The access log is an [Observer](./observability.md) that writes when the request has ended, so what a Provider or any middleware adds shows up on its line.

A handler, which holds only its context, adds to the same line with [`bites.AddLogAttrs(ctx, slog.Int64("order", id))`](../reference/observability.md#addlogattrs). [`Request.AppendLogAttrs`](../reference/middleware.md#requestappendlogattrs) reads them back, as `append` does.

<!-- compiles: decls -->
```go
var tenantAttr = bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
	if t := req.Header("X-Tenant"); t != "" {
		req.AddLogAttrs(slog.String("tenant", t))
	}
	return next.Call(ctx), nil
})
```

## Saying what a middleware answers and where it belongs

A middleware may answer a status of its own, or make sense only on the app, or only on a group or a route. It says so with a [`MiddlewareInfo`](../reference/middleware.md#middlewareinfo). Give the type a `Describe` method (the [`Describer`](../reference/middleware.md#describer) interface).

- The API document lists each of `Answers` on every route the middleware is on.
- A `Place` of `AppOnly`, `NotOnApp` or `First` is refused anywhere else, naming the middleware by its `Name`.

The first-party middleware state theirs the same way. A `limit.Rate` answers 429. CORS is `AppOnly`. `RequestID` is `First`, the first middleware the app is given. Idempotency is `NotOnApp`.

<!-- compiles: decls -->
```go
// maintenanceWindow answers 503 while the database is being migrated.
type maintenanceWindow struct{ on func() bool }

func (m maintenanceWindow) Serve(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
	if m.on() {
		return bites.Response{}, bites.ServiceUnavailable("back soon")
	}
	return next.Call(ctx), nil
}

func (maintenanceWindow) Describe() bites.MiddlewareInfo {
	return bites.MiddlewareInfo{Name: "maintenanceWindow", Answers: []int{503}}
}
```

A first-party middleware keeps what it states when you wrap it with [`bites.Wrap`](../reference/middleware.md#wrap). A `MiddlewareFunc` around a [`limit.Rate`](../reference/limit.md#limitrate) states nothing, so its 429 would leave the document. `Wrap(rate, fn)` keeps the 429 and the placement check. For `RequestID` and a `limit.Rate` it also keeps the room they write in the request's slab, so the wrapped one still costs no allocation.

<!-- compiles: decls -->
```go
func countLimited(rate *limit.Rate, limited *atomic.Int64) bites.Middleware {
	return bites.Wrap(rate, func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
		res, err := rate.Serve(ctx, req, next)
		if res.Status() == 429 {
			limited.Add(1)
		}
		return res, err
	})
}
```

## What is refused at Registration

A middleware that could not work is refused before the first request, naming where it was registered.

- A `nil` middleware or a nil `MiddlewareFunc`, in `app.Use`, `Router.Use` or the `Use` option, panics naming the position of the nil in the call.
- A middleware given where its `MiddlewareInfo` says it does not belong panics naming it and where it belongs: `GET /x: Use: middleware 1 is CORS, declared AppOnly (...): give it to App.Use, ...`.
- A `MiddlewareInfo` it cannot keep panics too: one that states something with no `Name`, a status outside 200 to 599, or a `Place` that is not one of the four.
- `RequestID` is declared `First`. Given after another middleware, or to a Router or a route, it is refused with the line to change: `app: Use: middleware 2 is RequestID, declared First (...): it was given after ...: give RequestID as the first argument of the app's first Use call, before every other middleware`.
- A `nil` `UseEach` function panics at the call. An error returned by one is returned by `App.Check` naming the route.
- A `Use`, `UseEach` or `Provide` after `Check` panics, since the routes are already compiled. Before it, the order of these calls and of the routes never matters.

What cannot be caught is what a middleware does at run time, because a middleware is opaque beyond what its `MiddlewareInfo` states. A [`Timeout`](./first-party-middleware.md#cutting-off-a-slow-handler) on a route that returns a stream is refused, since the stream runs after the handler returns.

## Cost

A typed request behind middleware costs **2 allocations**, the same as without, at any number of layers. A middleware built by `UseEach` costs what the same `Use` costs. `Next` is a small struct and the chain's state is pooled, so no layer allocates.

A fresh `Response` built by a middleware (`NewResponse`) or an error it returns is the short-circuit path and is not budgeted.
