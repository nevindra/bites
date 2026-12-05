# Coming from Gin, Echo or Fiber

**What a Gin, Echo or Fiber user writes for each common task, and what a bites user writes instead, with what bites leaves out on purpose and what it has not built yet.**

**Reference:** [the reference](../reference/README.md) · **Design:** [Principles](../design/principles.md)

The three frameworks were read from their source on 2026-12-05: Gin after v1.12.0 with gin-contrib, Echo v5.4.7 with echo-contrib, and Fiber v3 after v3.7.0 with gofiber/contrib ([`docs/research/framework-source-compare/`](../research/framework-source-compare/report.md), whose inventories give each name its file and line). Their snippets below are written for those versions and are not compiled here; every bites block marked to compile is compiled by `go test`.

**One difference explains most of the others.** In the three, a handler receives a context object and writes the answer through it (`c.JSON(200, x)`), and reads the request through it too (`c.Param`, `c.ShouldBindJSON`). In bites a handler is a typed function: it takes one Input struct whose tags say where each field comes from, and returns a value and an error, and that pair is the answer ([handlers](./handlers.md)). The types are also what routing, decoding, the 400 that names the field and the [OpenAPI document](./openapi.md) are made from, so a mistake in them is refused by `app.Check()` before the first request ([getting started](./getting-started.md#what-a-registration-refusal-looks-like)).

## A route and a path param

| Gin | Echo v5 | Fiber v3 | bites |
|---|---|---|---|
| `r.GET("/orders/:id", h)` | `e.GET("/orders/:id", h)` | `app.Get("/orders/:id", h)` | `app.Public().Get("/orders/{id}", h)` |
| `c.Param("id")`, a string | `c.Param("id")`, or `echo.PathParam[int64](c, "id")` | `c.Params("id")`, or `fiber.Params[int64](c, "id")` | a field `ID int64` of the Input, tagged `path:"id"` |
| `func(c *gin.Context)` | `func(c *echo.Context) error` | `func(c fiber.Ctx) error` | `func(ctx context.Context, in GetOrder) (Order, error)` |

```go
// Gin
r.GET("/orders/:id", func(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.AbortWithStatusJSON(400, gin.H{"error": "bad id"})
		return
	}
	c.JSON(200, Order{ID: id})
})
```

<!-- compiles: decls -->
```go
type Order struct {
	ID     int64
	Status string
}

type GetOrder struct {
	ID int64 `path:"id"`
}

func getOrder(ctx context.Context, in GetOrder) (Order, error) {
	return Order{ID: in.ID, Status: "open"}, nil
}
```

<!-- compiles: body -->
```go
app.Public().Get("/orders/{id}", getOrder)
```

A path segment that is not a number is a 400 problem+json naming `path.id`, written by the framework before the handler runs. The pattern is `net/http`'s: `{id}` for a segment and `{path...}` for the rest of the path ([routing](./routing.md)). `app.Public()` is not decoration: there is no `app.Get`, and why is under [groups and auth](#groups-and-who-may-call-a-route).

## Binding the query, headers, cookies and the body

| Gin | Echo v5 | Fiber v3 | bites |
|---|---|---|---|
| `c.ShouldBindJSON(&in)`, `c.ShouldBindQuery(&in)`, `c.ShouldBindHeader(&in)`, `c.ShouldBindUri(&in)` | `c.Bind(&in)` (the path, the query for GET, DELETE and HEAD only, then the body), `BindHeaders` for headers | `c.Bind().Body(&in)` (v2: `c.BodyParser(&in)`), `c.Bind().URI(&in)`, `c.Bind().Query(&in)`, `c.Bind().Header(&in)` | the Input is decoded before the handler runs: no call |
| tags `uri:"id"`, `form:"page"`, `header:"X-Tenant"`, `json:"email"` | tags `param`, `query`, `header`, `form`, `json` | tags `uri`, `query`, `header`, `cookie`, `json` | source tags `path:"id"`, `query:"page"`, `header:"X-Tenant"`, `cookie:"theme"`, and a field named `Body` |
| `binding:"required,email"` (go-playground/validator, tag renamed) | `c.Validate(&in)` after setting `e.Validator` yourself | `Config.StructValidator`, skipped in silence when unset | `validate:"email"`, always run; a field is required unless it is `bites.Opt[T]` |
| an unknown JSON member is accepted | accepted | accepted | a 400 naming it |
| the error names the Go field | the field is in the wrapped error, hidden from the client by default | the validator's error | a 400 listing every mistake by its wire location, `body.email` |

<!-- compiles: decls -->
```go
type PlaceOrder struct {
	ShopID int64              `path:"shop_id"`
	Coupon bites.Opt[string]  `query:"coupon"`
	Tenant string             `header:"X-Tenant"`
	Theme  bites.Opt[string]  `cookie:"theme"`
	Body   struct {
		Email string `validate:"email"`
		Qty   int    `validate:"min=1,max=10"`
	}
}

func placeOrder(ctx context.Context, in PlaceOrder) (bites.Created[Order], error) {
	o := Order{ID: 1, Status: "placed"}
	return bites.Created[Order]{Body: o, Location: "/orders/1"}, nil
}
```

A request that breaks three rules gets one 400 that lists the three, each at its wire location (`header.X-Tenant`, `body.email`, `body.qty`), and the handler never runs ([requests](./requests.md), [validation](./validation.md)). A rule across fields is a `Validate` method on the Input; a mistake only the handler can find, such as an email already taken, is `bites.Invalid(&in.Body.Email, "is taken")`, which locates it the same way ([errors](./errors.md#reading-a-400)). A form is a field named `Form` instead of `Body`, and an upload is an `Upload` read part by part ([forms and uploads](./forms-and-uploads.md)).

## Returning JSON and a status

| Gin | Echo v5 | Fiber v3 | bites |
|---|---|---|---|
| `c.JSON(200, order)` | `return c.JSON(http.StatusOK, order)` | `return c.JSON(order)` | `return order, nil` |
| `c.JSON(201, order)` and `c.Header("Location", ...)` | `c.Response().Header().Set(...)`, `c.JSON(201, ...)` | `c.Location(url)`, then `c.Status(201).JSON(order)` | `return bites.Created[Order]{Body: order, Location: url}, nil` |
| `c.Status(204)` | `return c.NoContent(204)` | `return c.SendStatus(204)` | `return bites.NoContent{}, nil` |
| `c.String(200, "pong")` | `c.String(200, "pong")` | `c.SendString("pong")` | `return bites.Text{Body: "pong"}, nil` |
| `c.Redirect(302, url)` | `c.Redirect(302, url)` | `c.Redirect().To(url)` | `bites.Redirect{...}`, `bites.SeeOther{...}` |
| `c.File(path)` | `c.File(path)` | `c.SendFile(path)` | `bites.FileRoot(root, name)` returned as a `File` |

The response comes only from the return value: a handler never holds a writer, so it cannot write twice, write after a panic, or forget to `return` after `c.AbortWithStatusJSON` ([responses](./responses.md), [ADR 0009](../adr/0009-the-response-comes-only-from-the-return-value.md)). A status is a type: `OK[T]`, `Created[T]`, `Accepted[T]`, `NoContent`, a redirect, and the API document reads each route's statuses from them. Headers and cookies are fields of those types (`Header`, `Cookies`).

## Errors

| Gin | Echo v5 | Fiber v3 | bites |
|---|---|---|---|
| `c.AbortWithStatusJSON(404, gin.H{"error": "not found"})` | `return echo.NewHTTPError(http.StatusNotFound, "order not found")` | `return fiber.NewError(fiber.StatusNotFound, "order not found")` | `return Order{}, bites.NotFound("no order %d", in.ID)` |
| the body is whatever the handler wrote | `{"message": ...}`, or problem+json with `ProblemDetailsHTTPErrorHandler` | `text/plain`, the error's own text for any error | problem+json, always |
| an unknown error: `c.Error(err)` writes nothing by default | a 500 `{"message":"Internal Server Error"}` | a 500 whose body is `err.Error()` | a 500 with no detail, the error logged with the request id |
| a middleware that reads `c.Errors` | `e.HTTPErrorHandler` | `Config.ErrorHandler` | [`Options.ErrorMapper`](../reference/errors.md#optionserrormapper) maps errors you do not own to a status |

<!-- compiles: decls -->
```go
func cancelOrder(ctx context.Context, in GetOrder) (bites.NoContent, error) {
	if in.ID == 7 {
		return bites.NoContent{}, bites.Conflict("order %d is already shipped", in.ID)
	}
	return bites.NoContent{}, nil
}
```

Every error answer is `application/problem+json` (`{"title":"Conflict","status":409,"detail":"order 7 is already shipped"}`); the constructors cover 400 to 504, `NewError` any status from 400 to 599, and an error that is none of them is a 500 that never shows its text to the client ([errors](./errors.md)).

## Groups and who may call a route

| Gin | Echo v5 | Fiber v3 | bites |
|---|---|---|---|
| `admin := r.Group("/admin", auth)` | `admin := e.Group("/admin", auth)` | `admin := app.Group("/admin", auth)` | `admin := app.Require(staff).Group("/admin")` |
| a route with no auth middleware is open | open | open | does not compile: a route is added to a `Router`, which comes only from `app.Public()` or `app.Require(policy)` |
| `r.Use(auth)` on the engine | `e.Use(auth)` | `app.Use(auth)` | `app.Require(policy)`; a Router made from it can be closed further, never opened |

<!-- compiles: decls -->
```go
type Staff struct{ Name string }

// staffFromHeader stands in for a real sign-in: a Provider that reads the credential.
func staffFromHeader(_ context.Context, req bites.Request) (Staff, error) {
	name := req.Header("X-Staff")
	if name == "" {
		return Staff{}, bites.Unauthorized("sign in first")
	}
	return Staff{Name: name}, nil
}

// isStaff is the policy: it asks for a Staff, so it runs the Provider, and its error is the answer.
func isStaff(_ context.Context, s Staff) error { return nil }
```

<!-- compiles: body -->
```go
app.Provide(staffFromHeader)
admin := app.Require(bites.Allow(isStaff)).Group("/admin")
admin.Delete("/orders/{id}", cancelOrder)
app.Public().Post("/shops/{shop_id}/orders", placeOrder)
```

**A route that states neither a policy nor that it is public does not compile** ([ADR 0102](../adr/0102-every-route-states-its-policy-or-that-it-is-public-and-a-route-that-states-neither-is-refused.md)). The App has no `Get`, and `app.Require()` with no policy is a compile error, so the forgotten `auth` middleware on one route of a Gin group cannot happen. `Router.Group(prefix)` keeps the Router's policies, middleware and Providers and adds its prefix, whatever the order of the calls; a Router's middleware does not depend on being `Use`d before its routes are added, as a group's does in Gin ([policies](./policies.md), [routing](./routing.md)).

## Middleware, and c.Set and c.Get

| Gin | Echo v5 | Fiber v3 | bites |
|---|---|---|---|
| `func(c *gin.Context) { ...; c.Next(); ... }` | `func(next echo.HandlerFunc) echo.HandlerFunc` | `func(c fiber.Ctx) error { ...; return c.Next() }` | `bites.MiddlewareFunc(func(ctx, req bites.Request, next bites.Next) (bites.Response, error))` |
| `c.Abort()` | return without calling `next` | return without `c.Next()` | return a `Response` without calling `next.Call(ctx)`, or an error |
| `c.Set("user", u)` then `c.MustGet("user").(User)` | `c.Set` / `c.Get`, `echo.ContextGet[T]` | `c.Locals("user", u)`, `fiber.Locals[T]` | a Provider for `User`, and a field `User User` in the Input |

<!-- compiles: decls -->
```go
// stamp adds a header to every answer, after the handler.
var stamp = bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
	res := next.Call(ctx)
	res.SetHeader("X-Served-By", "orders")
	return res, nil
})
```

A middleware sees a read-only view of the request and the response value the chain returned; it can answer instead of calling `next`, or add a header ([middleware](./middleware.md)). What Gin passes with `c.Set` is a [Provider](./providers.md) here: a function that makes a value of a type from the request, run only on the routes whose Input asks for that type, checked at Registration (a route that asks for a type no Provider makes is refused, where `c.MustGet` panics at the request), and replaced in a test. There is no `c.Set`/`c.Get` map, on purpose ([ADR 0023](../adr/0023-provided-sections-are-checked-at-registration.md)): a map of `any` is a type assertion that fails at run time, where a Provider's type is checked before the first request.

## What comes in the box

What the three add as middleware, often from a contrib module, and where it is in bites. A row says "on by default" only when it needs no line of code.

| Task | Gin | Echo v5 | Fiber v3 | bites |
|---|---|---|---|---|
| Recover from a panic | `gin.Default()` has `Recovery` (a 500, no body); `gin.New()` has none | `middleware.Recover()` | `recover.New()` | on by default: a 500 problem+json, the stack logged ([errors](./errors.md#panics)) |
| CORS | gin-contrib `cors.New(cors.Config{...})` | `middleware.CORS(origins...)` | `cors.New(cors.Config{...})` | [`bites.CORS(bites.CORSOptions{Origins: ...})`](./first-party-middleware.md#letting-a-browser-page-call-the-api) |
| CSRF | gin-contrib `csrf` (not read from source) | `middleware.CSRF()` | `csrf.New()` | [`bites.CSRF(...)`](./security.md#refusing-cross-site-forgeries) |
| Security headers | gin-contrib `secure.New(secure.DefaultConfig())` | `middleware.Secure()` | `helmet.New()` | [`bites.SecurityHeaders()`](./security.md#security-headers-on-every-answer) |
| Request id | gin-contrib `requestid.New()` | `middleware.RequestID()` | `requestid.New()` | [`bites.RequestID()`](./first-party-middleware.md#giving-every-request-an-id) |
| Access log | `gin.Logger()`, `LoggerConfig{SkipPaths}` | `middleware.RequestLoggerWithConfig(...)` | `logger.New()` | [`bites.AccessLog(bites.AccessLogOptions{Skip: ..., Headers: ...})`](./first-party-middleware.md#logging-each-request), an Observer, in `Options.Observers` |
| Rate limit | none | `middleware.RateLimiter(store)` | `limiter.New()` | [`limit.NewRate(limit.RateOptions{...})`](./security.md#limiting-requests), in memory, Postgres or Redis |
| Timeout | gin-contrib `timeout.New(timeout.WithTimeout(d))` | `middleware.ContextTimeout(d)` | `timeout.New(h, ...)` | the route option [`bites.Timeout(d)`](./first-party-middleware.md#cutting-off-a-slow-handler), a 503 |
| Body limit | none | `middleware.BodyLimit(n)` | `Config.BodyLimit`, 4 MiB | on by default, 1 MiB a route; [`bites.MaxBody(n)`](./limits.md#raising-the-body-limit-for-one-route) changes it |
| Server timeouts | `ReadHeaderTimeout` only, on `Run` | `ReadTimeout` only | none | on by default: head 10 s, body 30 s, write 30 s, idle 60 s ([limits](./limits.md)) |
| gzip | gin-contrib `gzip.Gzip(level)` | `middleware.Gzip()` | `compress.New()` | [`Options.Compression`](./deploying.md#compressing-responses), gzip in the core, zstd and brotli as modules |
| Static files | `r.Static("/assets", "./public")` | `e.Static("/assets", "public")` | `static.New("./public")` | [`app.Public().Static("/assets", bites.Static{Root: root})`](./files.md) |
| Sessions | gin-contrib `sessions.Sessions(name, store)` | echo-contrib `session` | `session.New()` | [`bites.NewSessions[T]`](./security.md#keeping-a-session), a typed `Session[T]` in the Input |
| WebSocket | none (gorilla/websocket) | none (gorilla/websocket) | contrib `websocket.New(...)` | [`Router.WebSocket`](./websockets.md), typed messages |
| Server-sent events | `c.SSEvent(name, msg)` | none (flush by hand) | `sse.New()` | [`bites.Events[T]`](./streaming.md#sending-typed-events) returned by the handler |
| Hosts allowed | gin-contrib `secure` `AllowedHosts` | none | `hostauthorization.New(...)`, a 403 | [`Options.Hosts`](./deploying.md#serving-only-your-own-hosts), a 421 before any middleware |
| Health and readiness | none | none | `healthcheck.New()` | on by default: `/livez` and `/readyz` ([deploying](./deploying.md#health-readiness-and-the-shutdown-delay)) |

<!-- compiles: body -->
```go
m := bites.NewMetrics()
logged := bites.New(bites.Options{
	Hosts: []string{"api.example.com"},
	Observers: []bites.Observer{m, bites.AccessLog(bites.AccessLogOptions{
		Skip:    []string{"/metrics"},
		Headers: []string{"User-Agent"},
	})},
})
logged.Use(bites.RequestID(), bites.SecurityHeaders(), stamp)
logged.Use(limit.NewRate(limit.RateOptions{Name: "api", Limit: 600, Period: time.Minute, Burst: 100}))
logged.Public().ServeMetrics("/metrics", m)
logged.Public().Get("/orders/{id}", getOrder, bites.Timeout(2*time.Second))
logged.Public().Post("/shops/{shop_id}/orders", placeOrder, bites.MaxBody(64<<10))
```

## pprof, expvar and a reverse proxy

| Task | Gin | Echo v5 | Fiber v3 | bites |
|---|---|---|---|---|
| pprof | gin-contrib `pprof.Register(r)` | echo-contrib `pprof.Register(e)` | `pprof.New()` | `stdhttp.Handle(app.Require(policy), "/debug/pprof/", http.DefaultServeMux)` |
| expvar | by hand | by hand | `expvar.New()` | `stdhttp.Handle(app.Require(policy), "GET /debug/vars", http.DefaultServeMux)` |
| Reverse proxy | `httputil.ReverseProxy` by hand | `middleware.Proxy(balancer)` | `proxy.Forward(addr)`, `proxy.Balancer(...)` | `stdhttp.Handle(r, "/legacy/", httputil.NewSingleHostReverseProxy(u))` |

**The three pprof packages register their routes with no check of who asks**, so a goroutine dump, the command line and a CPU profile are public unless a middleware in front says otherwise. In bites, pprof and expvar are the standard library's, mounted with [`stdhttp.Handle`](../reference/stdhttp.md#stdhttphandle) on a Router, which states a policy or `Public()` like every route ([observability](./observability.md#profiling-with-pprof-and-expvar)). The same mount serves any `http.Handler`, a reverse proxy among them, with its limits: the body read whole up to `MaxBody`, no WebSocket through it, trailers dropped, and about 32 allocations a request ([mounting an http.Handler](./mounting-net-http.md#a-reverse-proxy)).

## Testing

| Gin | Echo v5 | Fiber v3 | bites |
|---|---|---|---|
| `w := httptest.NewRecorder(); r.ServeHTTP(w, req)` | the same, or `echotest.ContextConfig{...}.ToContext(t)` | `resp, err := app.Test(req)` | `c := bitetest.New(t, app)`, then `c.Get(target).Expect(200)` |

<!-- compiles: decls -->
```go
func TestOrders(t *testing.T) {
	app := bites.New()
	app.Public().Get("/orders/{id}", getOrder)
	c := bitetest.New(t, app) // runs app.Check, serves the app in memory, stops it with the test
	c.Get("/orders/7").Expect(200)
	c.Get("/orders/seven").ExpectInvalid("path.id")
}
```

[`bitetest.New`](../reference/bitetest.md#bitetestnew) runs the whole engine over a connection in memory, so a test sees what a client sees, middleware, limits and problem+json included, with a clock you move and a WebSocket client ([testing](./testing.md)). A test written with `httptest` keeps working through [`stdhttp.Handler(app)`](./mounting-net-http.md#serving-the-app-from-a-nethttp-server).

## The API document

| Gin | Echo v5 | Fiber v3 | bites |
|---|---|---|---|
| swaggo: `// @Summary`, `// @Param`, `// @Success` comments and `swag init`, Swagger 2.0 | none | contrib `swaggerui` serves a file you made | derived from the types: `app.Public().OpenAPI("/openapi.json", bites.Info{...})`, OpenAPI 3.1 |

<!-- compiles: body -->
```go
app.Public().OpenAPI("/openapi.json", bites.Info{Title: "Orders", Version: "1.0.0"})
```

The Input, the output, the statuses, the rules, the policies' credentials and the middleware's answers (a 429 for a rate limit, a 403 for CSRF) are in the document because they are the route's types, so it cannot drift from the code; descriptions come from your doc comments ([the OpenAPI document](./openapi.md), [doc comments](./doc-comments.md)).

## Running and shutting down

| Gin | Echo v5 | Fiber v3 | bites |
|---|---|---|---|
| `r.Run(":8080")`, or an `http.Server` and `srv.Shutdown(ctx)` | `echo.StartConfig{Address: ":8080", GracefulTimeout: d}.Start(ctx, e)` | `app.Listen(":8080", fiber.ListenConfig{GracefulContext: ctx})` | `app.ListenAndServe(ctx, ":8080")` |
| `r.RunTLS(addr, cert, key)` | `StartConfig.StartTLS(ctx, e, cert, key)` | `ListenConfig{CertFile, CertKeyFile}` | `app.ListenAndServe(ctx, ":8443", bites.TLS(cfg))` |

<!-- compiles: decls -->
```go
func serveOrders(app *bites.App) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return app.ListenAndServe(ctx, ":8080") // drains when ctx ends, then stops the Components
}
```

When the context ends, the app fails readiness, stops accepting, lets requests in flight finish within `Options.ShutdownGrace` (25 seconds), sends every WebSocket a 1001, and stops the [Components](./deploying.md#services-that-live-as-long-as-the-app) given to `app.Manage` in reverse order ([deploying](./deploying.md#shutting-down-without-dropping-requests)). The engine is bites' own HTTP/1.1, with TLS; HTTP/2 is served today only from a `net/http` server in front, through `stdhttp.Handler`, with [its costs and caveats](./deploying.md#http2-today-from-a-nethttp-server).

## What bites does not have, on purpose

Each was weighed and refused, and the ADR says why and what to do instead.

- **HTML templates, flash messages and method override** (`c.HTML`, `c.Render`, `_method`). bites answers JSON and problem+json and serves no HTML page; a browser's page is built by a front end, served as [static files](./files.md) ([ADR 0078](../adr/0078-a-page-for-a-browser-is-a-page-and-a-form-it-shows-again-is-a-submitted-body.md)).
- **A redirect that adds or removes a trailing slash, a path repaired, and routing that ignores case** (Gin's `RedirectTrailingSlash` and `RedirectFixedPath`, Echo's `AddTrailingSlash` and `RemoveTrailingSlash`). A path is matched as sent, so `/orders/` and `/orders` are two routes, and a path that is not in its normal form is a 400, because a proxy that normalises differently from the app is how a policy on a route is bypassed ([ADR 0018](../adr/0018-the-router-follows-servemux-rules.md)). A value's shape, which a regular expression in a Gin or Fiber route checks, is a rule tag on its field here, and a mistake is a 400 that names it rather than a 404.
- **A JSON codec you swap** (Gin's `go_json`, `jsoniter` and `sonic` build tags, Echo's `JSONSerializer`, Fiber's `JSONEncoder`). bites' codec is its own, because the 400 that names the field, the unknown member refused and the schema in the document all come from it ([ADR 0015](../adr/0015-json-is-our-own-codec-on-jsontext.md)).
- **`c.Set` and `c.Get`**: a [Provider](./providers.md) gives a value of a type to the routes that ask for it, checked at Registration ([ADR 0023](../adr/0023-provided-sections-are-checked-at-registration.md)).
- **A handler that writes the response.** The response is the return value; the one bend is a session's `Set` or `Clear` ([ADR 0009](../adr/0009-the-response-comes-only-from-the-return-value.md)).

## Not yet

On the [roadmap](../roadmap.md), each with the trigger that brings it forward:

- **XML, YAML, MessagePack, Protocol Buffers and an answer chosen by `Accept`** (Gin's `Negotiate`, Fiber's `AutoFormat`): item 29.
- **HTTP/2 in the engine**, h2 and h2c: item 15. Until then a `net/http` server in front [serves it](./deploying.md#http2-today-from-a-nethttp-server).
- **Routing by host** (Echo's `NewVirtualHostHandler`, Fiber's `Domain`): item 13. [`Options.Hosts`](./deploying.md#serving-only-your-own-hosts) refuses a host the app does not serve, which is a different job.
- **A response cache and request coalescing** (Fiber's `cache`, gin-contrib's `cache`): item 9. A computed value is cached today with the `cache` module's `Remember` ([caching](./caching.md)).
- **A database other than Postgres** (MySQL, SQLite): item 2. None of the three has a database layer; bites' is `modules/pg` ([using the database](./database.md)).
- **A segment matched by a regular expression or a type, an optional parameter, one handler for every method, a sub-app mounted inside another** (Gin's `Any`, Fiber's `:id<int>` and `Mount`): item 18.
