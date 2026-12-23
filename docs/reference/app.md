# App, routes, options and serving

**The App that holds the routes and serves them, the Router every route is added to, the Options of New, the Components that live as long as the app, and the Limits every app has.**

**Guide:** [routing](../guide/routing.md), [deploying](../guide/deploying.md) · **Design:** [routing](../design/routing.md)

An `App` is a set of routes and the engine that serves them. Routes are added to a `Router`, which comes only from `app.Public()` or `app.Require(policy)`, so a route that states no policy does not compile ([ADR 0102](../adr/0102-every-route-states-its-policy-or-that-it-is-public-and-a-route-that-states-neither-is-refused.md)). The route methods `Get`, `Post` and the others read the handler's Input and Output types and record the route; [`App.Check`](#appcheck) compiles them all and returns every mistake before the first request, and `ListenAndServe`, `Serve` and `bitetest.New` call it first ([ADR 0007](../adr/0007-mistakes-are-refused-at-registration.md)). Everything is set on the instance, in one [`Options`](#options) given to [`New`](#new), and nothing is global ([ADR 0026](../adr/0026-no-global-state-and-one-behaviour.md)).

The generic methods are Go 1.27 syntax: the type arguments `In` and `Out` are inferred from the handler, so a call reads `api.Get("/users/{id}", users.Get)`. A handler is a plain function or a method value of the shape `func(context.Context, In) (Out, error)`. What `In` may be is in [input](./input.md), what `Out` may be is in [responses](./responses.md), and how an error becomes an answer is in [errors](./errors.md).

<!-- compiles: decls -->

```go
type GetUser struct {
	ID int64 `path:"id"`
}

type User struct {
	ID   int64
	Name string
}

func getUser(ctx context.Context, in GetUser) (User, error) {
	if in.ID == 0 {
		return User{}, bites.NotFound("no such user")
	}
	return User{ID: in.ID, Name: "Ada"}, nil
}

// isAdmin is the policy of the admin routes (ADR 0102); a real one asks for the signed-in user.
func isAdmin(_ context.Context, d struct {
	XRole string `header:"X-Role"`
}) error {
	if d.XRole != "admin" {
		return bites.Forbidden("administrators only")
	}
	return nil
}
```

<!-- compiles: body -->

```go
app = bites.New(bites.Options{Limits: bites.Limits{MaxBody: 64 << 10}})
admin := app.Require(bites.Allow(isAdmin)).Group("/admin")
admin.Get("/users/{id}", getUser, bites.MaxBody(1<<20))
app.Public().Get("/users/{id}", getUser, bites.Summary("One user"))
if err := app.Check(); err != nil {
	log.Fatal(err) // every mistake of the registration, each with its line
}
```

## What Registration refuses

A mistake that depends on nothing but its own call (a nil handler, a pattern that is not a pattern, a zero `Policy`) panics at the call with a `*RegistrationError` whose text is the route, the reason and where it was registered ([`RegistrationError`](#registrationerror)). Every other mistake is returned by [`App.Check`](#appcheck), all of them together, as [`RegistrationErrors`](#registrationerrors). Every row is asserted whole in the refusal table of the tests, one file for each area, named `TestEveryMistakeIsRefusedAtRegistrationWithTheMessageWrittenForIt`. The rows that concern the route methods and Routers are below. In every refusal `file.go` stands for the last directory and the file, such as `users/routes.go`.

| Mistake | Message (after the route label, then the line `registered at file.go:N`) |
|---|---|
| a nil handler | `the handler is nil` |
| a typed route with no method (`Handle("", ...)`) | `a typed route needs a method; a method-less pattern is for mounting a plain http.Handler` |
| a method that is not a token | `invalid method "GE T" registered at file.go:N: a method is a token` |
| a standard method that is not in upper case (`Handle("get", ...)`) | `invalid method "get" registered at file.go:N: a method is case-sensitive and clients send this one as "GET", so the route answers nobody: write "GET"` |
| a pattern without a leading slash | `invalid pattern "x" registered at file.go:N: must start with '/'` |
| a segment that begins with `:` | `invalid pattern "/u/:id" registered at file.go:N: segment ":id" is not a path parameter, it matches only that text: write "{id}", one segment of the path` |
| a segment that begins with `*` | `...: segment "*" is not a catch-all, it matches only that text: write "{rest...}" for the rest of the path, or {name} for one segment` |
| a segment with a `?` or a `#` | `...: segment "search?q=1" holds a "?", so it never matches: a pattern is a path and has no query: write "search", and read the query in the Input with a query tag` |
| a segment with a space, a control byte or a byte above 0x7F | `...: segment "café" holds a byte a client sends percent-encoded, so it never matches: write "caf%C3%A9"` |
| a `%` not followed by two hex digits | `...: segment "100%" holds a "%" that does not begin a percent-encoding, so no client sends it: write "%25" for a percent sign` |
| two patterns that match the same requests | `pattern "GET /dup" (registered at file.go:N) conflicts with pattern "GET /dup" (registered at file.go:M): they match the same requests` |
| a Router prefix without a slash, or with a trailing one | `group "admin": a group prefix starts with a slash and does not end with one: write "/admin"` |
| a Router prefix that is empty or `/` | `group "": the prefix is empty, and a Group is the routes under a prefix: give one, such as "/api", or register the routes on this Router itself (routes that share options and no prefix take a []bites.RouteOption with opts...)` |
| a Router prefix that takes the rest of the path (`{rest...}`) or holds `{$}` | `group "/files/{path...}": a group prefix may hold {name}, one segment of the path, and not {name...} or {$}, which end a pattern: a route under the group could not follow them; put the catch-all in the route's own pattern` |
| a Router prefix that repeats a wildcard of the prefix it is made from | `group "/orgs/{org}/teams/{org}": the prefix repeats {org}, which an enclosing prefix already names: a name is one value of the path, so rename the inner one` |
| a route pattern that repeats a wildcard of its Router's prefix | `GET /orgs/{org}/members/{org}: the pattern repeats {org}, which the prefix "/orgs/{org}" already names: every route under the group has it, so read it in the Input with a path:"org" field, or rename this wildcard` |
| a `Get`, `Post`, `Put`, `Patch`, `Delete`, `Head`, `Options` or `WebSocket` pattern that ends in a slash | `GET /users/: the pattern "/" ends in a slash, which matches every path below it, not only this one: write "/{$}" for the path itself (under a group, "" is the group's own path), or "/{rest...}" for the path and everything under it` |
| a limit option that cannot work | `MaxBody(0) is not a limit: it must be a positive number of bytes` (and the same for `BodyTimeout`, `MaxInFlight`, `MaxParts`, `MaxMessage`) |
| an option that changes nothing on its route | names the option and what to do, one for each; see [`Router.Defaults`](#routerdefaults) |
| a nil option | `an option is nil` |
| a setting of `Options` that cannot work | the message starts with `Options.<Field>:` and says what to give instead; see [`Options`](#options) |
| a Component with no method of a lifetime or no name, a nil one, a zero `Task`, a name given twice, or `Manage` after `Check` | see [`App.Manage`](#appmanage) |
| a route added after `Check` | `route GET /late registered at file.go:N after Check, which has compiled every route already: add every route before Check, ListenAndServe, Serve or bitetest.New` |
| `Use`, `UseEach`, `Provide` or `Manage` after `Check` | `app: Use is called after Check, which has compiled every route already: call it before Check, ListenAndServe, Serve or bitetest.New` (`group "/g": Use ...` on a Router) |
| a zero `Policy`, a nil `Allow` function, a route on a nil `*Router` | see [`Allow`](./policies.md#allow), [`App.Require`](./policies.md#apprequire) and [`Router`](#router) |
| an `App` or a `Router` that `New` did not make (`&bites.App{}`, `&bites.Router{}`) | `app: Public: the App was not made by bites.New: make the App with bites.New(bites.Options{})`, `Router.Get: the Router is the zero Router, which belongs to no app: get one from app.Public() or app.Require(policy)` |
| `Serve` with a nil listener, after the mistakes `Check` finds | `Serve: the listener is nil: give the net.Listener that net.Listen or bites.ListenUnix returned, or use ListenAndServe with an address` |
| `ListenAndServe` or `Serve` with a nil context, `TLS` given twice | see [`App.ListenAndServe`](#applistenandserve); each message starts with the call and says what to give instead |

The mistakes in the Input and Output types are in [input](./input.md) and [responses](./responses.md), those of Providers in [providers](./providers.md), those of middleware in [middleware](./middleware.md), those of WebSocket routes in [websocket](./websocket.md) and those of the API document in [openapi](./openapi.md).

## Creating an app

### `New`

```go
func New(opts ...Options) *App
```

New returns an App with no routes. It takes at most one `Options`, and a second panics: everything an app is set to is in one struct, so there is one place to read it. A setting that cannot work (a negative field of `Limits`, a `MinSize` below 1 KiB in `Compression`, a bad `Origins` entry) panics here, naming the field as `Options.<Field>:` and the line of the call. The defaults are the logger `slog.Default()`, the real clock, the naming policy `SnakeCase`, no compression, health at `/livez` and `/readyz`, parking on, and the limits of [`Limits`](#limits).

Guide: [getting started](../guide/getting-started.md). Decision: [ADR 0026](../adr/0026-no-global-state-and-one-behaviour.md).

### `App`

```go
type App struct {
	// Has unexported fields.
}
```

An App is a set of routes and the server that serves them. The zero value is not usable; call `New`. Routes, Router methods, middleware, Providers and Components can be added only before [`Check`](#appcheck) runs (it runs at the first `ListenAndServe`, `Serve` or `bitetest.New`); adding one afterwards panics, so the order of the calls before it never matters ([ADR 0048](../adr/0048-groups-and-the-order-things-run-in.md)). An App is safe to serve from more than one listener at once. Its methods are `Public`, `Require`, `Use`, `UseEach`, `Provide`, `Manage`, `Check`, `Routes`, `OpenAPIDocument`, `WriteWireTable`, `ListenAndServe` and `Serve`; it has no route methods of its own.

### `App.Check`

```go
func (a *App) Check() error
```

Check runs Registration for the whole app: it compiles every route the Routers recorded, in the order they were added, with every option of their scopes, and returns every mistake at once as [`RegistrationErrors`](#registrationerrors), each with the file and line of the call that made it. It returns nil when there is none. Nothing is started and no port is bound. `ListenAndServe`, `Serve`, `bitetest.New`, [`Routes`](#approutes) and [`OpenAPIDocument`](./openapi.md#appopenapidocument) call it, so a mistake stops the start before a connection is accepted; a test calls it to see every mistake at once. A later call returns the first result, and a route, a Router method, `Use`, `Provide` or `Manage` called after it panics.

<!-- compiles: decls -->

```go
func TestTheAppRegisters(t *testing.T) {
	app := bites.New()
	app.Public().Get("/users/{id}", getUser)
	if err := app.Check(); err != nil {
		t.Fatal(err)
	}
}
```

Guide: [getting started](../guide/getting-started.md#registration-errors). Decision: [ADR 0007](../adr/0007-mistakes-are-refused-at-registration.md).

### `RegistrationErrors`

```go
type RegistrationErrors []*RegistrationError
```

RegistrationErrors is every mistake `Check` found, in the order of the calls that made them, each a [`*RegistrationError`](#registrationerror) naming the route and the file and line of the call. `Check` returns it as an `error`, so `errors.As(err, &errs)` reaches the list.

### `RegistrationErrors.Error`

```go
func (e RegistrationErrors) Error() string
```

Error lists the mistakes one after another, each with its line. One mistake is its own message; several are `bites: N mistakes in the registration:` and then each numbered on a line of its own (`1. GET /a: ...`). `RegistrationErrors` has `Unwrap() []error`, so `errors.As` reaches a `*RegistrationError` of the list.

## Options

### `Options`

```go
type Options struct {
	Logger                 *slog.Logger
	Clock                  Clock
	Limits                 Limits
	TrustedProxies         TrustedProxies
	Hosts                  []string
	TrustProxyHost         bool
	Health                 Health
	Naming                 NamingPolicy
	Compression            *Compression
	Decompression          []Decoder
	Observers              []Observer
	ErrorMapper            func(error) *StatusError
	TraceContext           TraceContext
	Origins       []string
	AnyOrigin     bool
	WebSocketCompression   *WebSocketCompression
	AcceptUnknownQueryKeys bool
	Types                  []TypeInfo
	ShutdownGrace          time.Duration
	ShutdownDelay          time.Duration
	ComponentTimeout       time.Duration
	AuthRealm              string
	WebSocketCloseSpread           time.Duration
	NoParking              bool
}
```

Options are the settings of an App, given to [`New`](#new). A zero field is the safe default its entry below names, and the start-up log states every setting in one `bites: settings` record, whose `custom` attribute lists the ones that were given. A value that cannot work panics in `New` with a message that starts `Options.<Field>:` and the line of the call, so an Options value is written once and read in one place. Decision: [ADR 0026](../adr/0026-no-global-state-and-one-behaviour.md).

- **`Logger`** is where the start-up settings (one record, with every limit and the list of the ones given), handler errors that are logged and recovered panics go. So does a handler or a stream function that ends its goroutine with `runtime.Goexit` (`t.Fatal` called in one): an Error, at most one a minute, after which the connection closes with no answer. Nil is `slog.Default()`. `AccessLog` uses it when its own `Logger` is nil.
- **`Clock`** is what the app measures its timeouts and its [`Task`](#jobtask)s on, and what [`Now`](#now) reads, so a test moves time instead of waiting for it. Nil is the real clock. `bitetest.NewClock` returns one that moves only when told to ([bitetest](./bitetest.md#bitetestnewclock)). Guide: [testing](../guide/testing.md). Decision: [ADR 0027](../adr/0027-an-in-memory-entry-point-runs-the-engine-path.md).
- **`Limits`** are the limits of [`Limits`](#limits). A zero field keeps its default. A negative field panics, because no limit can be switched off: `Options.Limits: Limits.MaxHead is -1, which is not a limit: a limit cannot be switched off, so give a positive number of bytes, or zero for the default of 8 KiB`. Every field has such a row in the refusal table. Guide: [limits and timeouts](../guide/limits.md). Decision: [ADR 0024](../adr/0024-limits-are-on-by-default.md).
- **`TrustedProxies`** names the proxies in front of the app: see [`TrustedProxies`](#trustedproxies). The zero value trusts none.
- **`Hosts`** are the hosts the app serves. Nil or empty serves every host: [`Request.PublicHost`](./middleware.md#requestpublichost) then answers the `Host` the client sent, start-up logs a warning (unless **`TrustProxyHost`** is true to acknowledge that a reverse proxy validates `Host` before forwarding; refused beside a non-empty `Hosts` list), and `Check` refuses a route behind [`SignedURL`](./policies.md#sealsignedurl) (`the route is behind SignedURL, whose links are given to people as absolute URLs, and Options.Hosts is nil, ...: set Options.Hosts to the hosts the app answers on`). With a list, a request whose host is not matched is answered `421 Misdirected Request` as problem+json, with the detail `the host "attacker.example" is not one this app serves: Options.Hosts does not list it`, before any middleware runs; a request that names no host is refused too. The Observers see the 421, and the health paths answer whatever the host. An entry is a host name (matched without regard to case or a trailing dot), `*.example.com` (one or more labels in front of `example.com`, never `example.com` itself; each label is letters, digits, `-` and `_`, so `..example.com` is a 421), an IPv4 address or an IPv6 address in brackets, each with an optional `:port` that must then match (an entry without one matches any port), or an address prefix such as `10.0.0.0/8`, which matches an IP-literal host inside it at any port and never a name. When the target is absolute-form (`GET http://host/path`), its host and the `Host` header must both be listed. An `X-Forwarded-Host` that `Request.PublicHost` would read from a trusted proxy is read only when the list holds it, and a WebSocket's Origin check compares it only then; `PublicHost` answers the `Host` header otherwise. Matching allocates nothing. The start-up log has a `hosts` line. It panics for an entry that could never match or would match every host, starting `Options.Hosts: Hosts[i] "entry"`: an empty one (`... is empty: list host names such as "api.example.com"; leave Hosts nil to serve every host`), a URL, a path, a userinfo, a `%`, a name that is not ASCII, a character a host name never carries, an empty label, `*` alone, a `*` that is not the whole first label, a wildcard over an address, a last label of digits that is not an IPv4 address, an IPv6 address without brackets (`... is an IPv6 address without brackets: write it as "[::1]", as a client sends it in Host`), brackets around anything else, a port that is not 1 to 65535, the port 80 or 443 (a browser leaves it out), a prefix with a port, a prefix of length 0, and an entry listed twice once normalised. Guide: [deploying](../guide/deploying.md#serving-only-your-own-hosts). Decision: [ADR 0119](../adr/0119-an-app-that-lists-its-hosts-answers-421-to-any-other-before-its-middleware.md).
- **`Health`** is the liveness and readiness paths: the zero value serves `/livez` and `/readyz`, and `Health{Off: true}` serves neither ([observability](./observability.md#health-readiness-and-the-shutdown-delay)).
- **`Naming`** is the one naming policy of the app: the function that turns a Go field name into the name a client sends, in paths, queries, cookies, bodies, error locations and the API document. Nil is `SnakeCase`. Headers are not under the policy: a header field's name becomes its canonical kebab form (`RequestID` is `Request-Id`). Decision: [ADR 0011](../adr/0011-one-naming-policy-for-wire-names.md).
- **`Compression`** turns response compression on with the encoders `Compression.Encoders` lists, in the server's order of preference: a body of at least `MinSize` is compressed with the registered coding the request's `Accept-Encoding` weighs highest, and on a tie with the one listed first. `&Compression{}` is gzip alone for a body of 1 KiB or more. Nil is off, because the reference workload usually sits behind a load balancer that compresses. The engine compresses the finished body, so a middleware sees the uncompressed answer, and adds `Vary: Accept-Encoding` to every answer. A compressed typed answer is 2 allocations with gzip, zstd or brotli ([ADR 0003](../adr/0003-the-trade-budget.md)). The start-up log has a `compression` line listing the codings in order. It panics when `MinSize` is from 1 to 1,023 or negative (`Options.Compression: Compression.MinSize is 512, which is below the floor of 1024 bytes: ...`), for a nil `Encoder` (`Options.Compression: Encoders[1] is nil`), for a `Coding` that is not a lowercase token or is `identity` or `*` (`Options.Compression: Encoders[0] has the coding "Br", which is not a lowercase content coding token such as "br", "zstd" or "gzip"`), and for a coding listed twice (`Options.Compression: Encoders[2] has the coding "gzip", as Encoders[1] has: list each coding once, in the order the server prefers`). Guide: [deploying](../guide/deploying.md#compressing-responses). Decisions: [ADR 0031](../adr/0031-gzip-only-and-off-by-default.md), [ADR 0061](../adr/0061-compression-chooses-among-the-apps-encoders-by-the-clients-weights-then-the-apps-order.md).
- **`Decompression`** is the codings every route that reads a JSON, raw or `[]byte` body or a urlencoded `Form` decodes a request body from; a route's own `Decompress` replaces it. Nil decodes none: a coded body is a 415 ([`Decoder`](#decoder)).
- **`Observers`** are called at the start and the end of every request, `Start` in the order given and `End` in reverse ([observability](./observability.md#observer)). A nil one panics.
- **`ErrorMapper`** turns an error of a type the application does not own into the answer it stands for ([errors](./errors.md#optionserrormapper)). Nil maps nothing.
- **`TraceContext`** is how W3C trace context is read ([`TraceContext`](./observability.md#tracecontext)). The zero value reads none.
- **`Origins`** are the origins every WebSocket route accepts besides its own host, and `AnyOrigin` accepts every origin and is refused beside a list; a route's `AllowOrigins` replaces them for it. Both zero accept the route's own host only. The same list is the origins `CSRF` accepts ([websocket](./websocket.md#alloworigins)).
- **`WebSocketCompression`** offers permessage-deflate to every client that asks for it. Nil is off. **`WebSocketCloseSpread`** is the longest window over which the drain spreads the Close 1001 it sends every open WebSocket; zero is 3 seconds ([websocket](./websocket.md)).
- **`AcceptUnknownQueryKeys`** makes every route ignore a query key its `Query` section does not name. False, the default, answers a 400 located `query.<key>` for it, and a route without a `Query` section takes no query at all. [`AcceptUnknownQueryKeys`](./input.md#acceptunknownquerykeys) does the same for one route, and [`RejectUnknownQueryKeys`](./input.md#rejectunknownquerykeys) undoes it for one. The start-up log says `unknown query keys` is `rejected`, or `ignored` and marked `custom` when this is set. Decision: [ADR 0042](../adr/0042-text-values-are-decoded-by-type.md).
- **`Types`** say how a type of another package is read and described: [`TextFormat`](#textformat) and [`JSONSchemaOf`](#jsonschemaof).
- **`ShutdownGrace`** is how long the drain may take once the context given to `ListenAndServe` or `Serve` is done, the delay and the Components' stops included. Zero is 25 seconds, under the 30 Kubernetes waits before it kills; it must be at least twice `ShutdownDelay`. **`ShutdownDelay`** is how long readiness fails and serving goes on, the listener open, before it closes: a balancer learns of a deploy late. Zero is no delay ([observability](./observability.md#health-readiness-and-the-shutdown-delay)). Decision: [ADR 0029](../adr/0029-shutdown-drains-and-then-closes.md).
- **`ComponentTimeout`** is how long the app waits for one [Component](#appmanage)'s `Migrate`, `Check` or start to return, and for one stop called with a context already done (every one when the drain ran out of grace). Zero is 30 seconds. A function that has not returned by then is abandoned: logged, and the next one goes on. A `Migrate` or a `Check` is given 1 second past it to return its own error, which `ListenAndServe` returns after `did not return within Options.ComponentTimeout (30s)`. The start-up log says `component timeout` is `default` or `custom` when the app has Components. It panics for a negative value (`Options.ComponentTimeout: -1s is not a time to wait: give a positive duration, or zero for 30s`). Guide: [deploying](../guide/deploying.md#services-that-live-as-long-as-the-app). Decision: [ADR 0079](../adr/0079-services-start-after-the-app-binds-and-stop-in-reverse-around-shutdown.md).
- **`AuthRealm`** is the realm of the `WWW-Authenticate` challenge a 401 carries for a [`BearerCredential`](./providers.md#bearercredential), a `BasicCredential`, an `APIKeyCredential`, [`APIKey`](./policies.md#apikey) or [`BearerToken`](./policies.md#bearertoken). Empty is the title of the app's API document ([`Router.OpenAPI`](./openapi.md#routeropenapi) or [`App.OpenAPIInfo`](./openapi.md#appopenapiinfo)), and `api` for an app with none. It is a quoted string, so it panics in `New` when it holds a double quote, a backslash or a character outside printable ASCII (`Options.AuthRealm: the realm "my "api"" has a character a quoted realm cannot carry: use printable ASCII without a double quote or a backslash`). Decision: [ADR 0054](../adr/0054-auth-providers-parse-the-credential-and-the-application-verifies-it.md).
- **`NoParking`** keeps every idle connection on a goroutine of its own. By default a connection idle for 100 ms is parked on the engine's epoll and its goroutine ends, which takes about 2 KB off every idle connection ([ADR 0005](../adr/0005-our-own-http1-engine-with-a-goroutine-per-connection.md)); one that is woken pays a goroutine start and an epoll registration. Parking is used only where it can be (Linux, TCP). This setting is the way to compare against it, or to go back should it misbehave.

<!-- compiles: body -->

```go
app = bites.New(bites.Options{
	Logger:         slog.Default(),
	Limits:         bites.Limits{MaxBody: 64 << 10},
	Compression:    &bites.Compression{},
	TrustedProxies: bites.TrustedProxies{Prefixes: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/16")}},
	ShutdownDelay:  5 * time.Second,
})
```

### `TypeInfo`

```go
type TypeInfo struct {
	// Has unexported fields.
}
```

TypeInfo is one entry of `Options.Types`: how a type of another package is read, written and described. Make one with [`TextFormat`](#textformat) or [`JSONSchemaOf`](#jsonschemaof). The zero `TypeInfo` panics in `New`.

### `TextFormat`

```go
func TextFormat[T any](format string) TypeInfo
```

TextFormat registers a type from another module as text with an OpenAPI format, for the type the core cannot import, such as `github.com/google/uuid`'s `UUID`; it is given in `Options.Types`. `*T` must implement `encoding.TextUnmarshaler` and `T` or `*T` must implement `encoding.TextMarshaler`. The type is then read from a Path, Query, Header or Cookie, from a `Form` and from a JSON body with its own `UnmarshalText`, written with its own `MarshalText`, and described as `type: string` with the format given, as a parameter, a request field and a response field. A value that does not decode is a 400 with the sentence of the format and the rule `type`: `expected a UUID` for `"uuid"`, `expected a date as YYYY-MM-DD` for `"date"`, `expected a valid <format>` for any other. The type's own error text never reaches the client. Without the registration the same type decodes but says `expected a valid value of type uuid.UUID` (its Go type) and is described without a format.

A type registered here costs what a `TextUnmarshaler` costs: two allocations per value in a path, query, header or cookie field. A type named `UUID` in a package whose path holds `uuid` (other than the standard library's), read by a text field with no registration, is named once in the start-up log at Info, with its first field and this registration written out, since it would otherwise answer `expected a valid value of type <package>.UUID` with nothing saying why.

It is refused when `New` runs, naming the line of the `TextFormat` call, for an empty format, an interface or pointer type, a type the core already knows (`time.Time`, the standard library's `uuid.UUID`, `Date`, `ULID`), a type whose pointer has no `UnmarshalText`, a type with no `MarshalText`, a type registered twice with two formats, and a type also registered with `JSONSchemaOf`.

<!-- compiles: decls -->

```go
type exampleID [16]byte // stands for another module's uuid type

func (id exampleID) MarshalText() ([]byte, error) { return []byte(hex.EncodeToString(id[:])), nil }

func (id *exampleID) UnmarshalText(b []byte) error {
	_, err := hex.Decode(id[:], b)
	return err
}

func newApp() *bites.App {
	return bites.New(bites.Options{Types: []bites.TypeInfo{bites.TextFormat[exampleID]("uuid")}})
}
```

Decision: [ADR 0042](../adr/0042-text-values-are-decoded-by-type.md).

### `JSONSchemaOf`

```go
func JSONSchemaOf[T any](s JSONSchema) TypeInfo
```

JSONSchemaOf registers the schema of a type that encodes or decodes itself through its own JSON methods, such as pgx's `pgtype.Timestamptz`, which the codec delegates to and the API document cannot look inside; it is given in `Options.Types`. `T` or `*T` must have `MarshalJSON`, `UnmarshalJSON` or the `encoding/json/v2` equivalents; a type with text methods alone is [`TextFormat`](#textformat)'s. The schema is then stated wherever `T` appears: a `Body` field, an Output field, a slice or array element, a map value, inside `Opt` and `Null`, and in an `Events` or `Socket` message. The type's own methods still read and write the value; the registration only states it.

Without a registration such a field is refused at Check, because the document would describe it as `{}` and a client generated from it would say `unknown`. The refusal names the route, the field, the type, the direction and this registration: `POST /x: Body.At: pgtype.Timestamptz decodes itself through its own UnmarshalJSON, so the API document cannot see its shape and would describe it as {}: register it with JSONSchemaOf[pgtype.Timestamptz](JSONSchema{Type: ..., Format: ...}), or with JSONSchema{Type: "any"} if it really is free-form JSON`. In an Output the words are `encodes itself through its own MarshalJSON`. `json.RawMessage` and `jsontext.Value` are free-form by name and need no registration; an `any` field is explicit and unchanged.

It is refused when `New` runs, naming the line of the call, for an interface or pointer type, a type the core already knows (`time.Time`, the standard library's `uuid.UUID`, `Date`, `json.RawMessage`, `jsontext.Value`), a type with no JSON method, a `Type` that is not a JSON type (including an empty one), a `Format` on an object, array, boolean or free-form type, `Nullable` on a free-form type, a type registered twice with two schemas, and a type also registered with `TextFormat`.

A type of the app's own states its schema where it is declared instead, with a method `func (T) JSONSchema() JSONSchema`, read once at Registration on a zero value (so it must not depend on the value), on the value or the pointer receiver. It is for what a registration could not say before and still says only awkwardly from far away: a type that keeps every member a client sent, with a few it names. A type is described one way: the method on a type that is also registered is refused, as is a method of another signature (`bites_test.stamp has a JSONSchema method that is not func() bites.JSONSchema, so it would never be read`), a method on a type with no JSON method of its own (the codec writes its fields, which the method would hide), and a schema the method states that is not valid (the refusals of [`JSONSchema`](#jsonschema)). A registration remains for a type the app does not own, such as pgx's.

It costs nothing per request: the check is made at Registration and the schema is read when the document is built.

<!-- compiles: decls -->

```go
type stamp struct{ at time.Time } // stands for another module's timestamp, which writes null when unset

func (s stamp) MarshalJSON() ([]byte, error) { return s.at.MarshalJSON() }

func (s *stamp) UnmarshalJSON(b []byte) error { return s.at.UnmarshalJSON(b) }

func newJSONApp() *bites.App {
	return bites.New(bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[stamp](bites.JSONSchema{Type: "string", Format: "date-time", Nullable: true})}})
}
```

Decision: [ADR 0076](../adr/0076-a-type-that-writes-its-own-json-is-described-by-a-registration-or-refused.md).

### `App.WriteWireTable`

```go
func (a *App) WriteWireTable(w io.Writer) error
```

WriteWireTable writes, route by route in registration order, every name a client sees. Each row is the source (`path`, `query`, `header`, `cookie`, `body`, or `response 201` for a success answer), the Go field path, the wire name and the Go type. A body or response is walked through nested structs, lists and maps, so a row reads `lines[].skuCode` for `Body.Lines[].SKUCode`, and a type that contains itself is listed once and then named `(recursive: T)`. An `Opt` in a path, query, header or cookie field is marked `(optional)`. Undocumented routes are included, since they are decoded the same way.

The names are read from the plans Registration compiled, with the app's own naming policy, source tags, `json` tags and text formats, so the table cannot disagree with the decoder, the encoder or the API document, and it works for a policy that only the application knows. The error is the writer's. It allocates freely and is for a test, a small `main` or a review, never a request. It lists typed routes only; a WebSocket route's fields and a response wrapper's headers are not in it.

```text
POST /units/{orgUnitId}/orders  (registered at orders.go:31)
  SOURCE        GO FIELD                       WIRE NAME        TYPE
  path          PlaceOrder.OrgUnitID           orgUnitId        string
  query         PlaceOrder.PageSize            pageSize         int (optional)
  header        PlaceOrder.RequestID           Request-Id       string (optional)
  body          PlaceOrder.Body.ShipTo.City    shipTo.city      string
  body          PlaceOrder.Body.Lines[].SKU    lines[].sku      string
  response 201  Created.Body.OrderID           orderId          string
```

Guide: [seeing the names a client sends](../guide/requests.md#seeing-the-names-a-client-sends). Decision: [ADR 0011](../adr/0011-one-naming-policy-for-wire-names.md).

### `JSONSchema`

```go
type JSONSchema struct {
	Type       string
	Types      []string
	OneOf      []JSONSchema
	Enum       []any
	Format     string
	Nullable   bool
	Properties []JSONProperty
	Open       bool
	Items      *JSONSchema
}
```

JSONSchema is the shape [`JSONSchemaOf`](#jsonschemaof), or a `JSONSchema` method on the type, declares for a type that writes its own JSON. `Type` is `string`, `number`, `integer`, `boolean`, `object` or `array`, or `any` for a value that is free-form JSON, described as `{}`; leaving `Type`, `Types` and `OneOf` all empty is refused rather than read as free-form. `Types` lists two or more distinct JSON Schema types (`string`, `number`, `integer`, `boolean`, `object`, `array`, `null`), written as an OpenAPI 3.1 type array such as `["number", "string"]`; setting both `Type` and `Types`, repeating or misspelling a type, or setting `Nullable` beside `"null"` in `Types` is refused. `OneOf` lists two or more alternative schemas written as `oneOf`, each checked recursively; it cannot be combined with `Type`, `Types`, `Enum`, `Format`, `Properties`, `Open` or `Items`. `Enum` lists the fixed JSON scalar values the schema allows (named Go scalar constants are normalized to their underlying JSON scalar); a named type whose declared schema sets `Enum` is emitted once as a named component under `components.schemas` so every property, parameter and response references it, and a named `string` type with `UnmarshalText` alone uses its string-typed `JSONSchema` in responses too. `Format` is the OpenAPI format of a string, number or integer. `Nullable` says the type's own method can write `null`, so a response is described with `"null"` added to its type array (or `anyOf` for `OneOf`); a request is not, because the decoder refuses `null` for a field that is not a [`Null`](./input.md#null) before the type is asked.

`Properties` are the named members of an `object` (or a `Types` slice that includes `object`), each a [`JSONProperty`](#jsonproperty) with its own schema, in the order the document lists them; with none, the object is described bare, as before. When `Properties` is set, `Open` says whether members beyond them may appear: true states `additionalProperties: true`, for a type that keeps every member a client sent, and false states `additionalProperties: false`, that the listed members are all there are. `Items` is the schema of the elements of an `array` (or a `Types` slice that includes `array`); nil leaves them unstated. `Check` returns what is wrong with a schema or nil, the same refusals `New` makes: both `Type` and `Types` set, `OneOf` combined with `Type`, `Types` or `Enum`, fewer than two entries in `Types` or `OneOf`, an unknown or duplicate name in `Types`, an empty `Enum`, `Enum` on `any`, `object` or `array` or beside `Properties`, `Open` or `Items`, a non-scalar, non-finite, duplicate or type-mismatched value in `Enum`, `nil` in `Enum` when `Nullable` already adds it or `"null"` is not allowed, `Properties` or `Open` on a type that is not an object, `Open` with no `Properties`, `Items` on a type that is not an array, a property with no name or a name twice, and, inside a property or a `OneOf` element, any rule above, named by its path (`property "meta.n"`, `property "oneOf[1]"`). The schema states and does not enforce: the type's own methods still decide what is valid.

### `JSONSchema.Check`

```go
func (s JSONSchema) Check() error
```

Check returns what is wrong with the schema, or nil: the refusals `New` makes for `JSONSchemaOf` and a `JSONSchema` method, for a program that builds a schema. A message names a property by its path from the schema, such as properties `"meta.tags"`.

### `JSONProperty`

```go
type JSONProperty struct {
	Name     string
	Schema   JSONSchema
	Required bool
}
```

JSONProperty is one named member of a [`JSONSchema`](#jsonschema) of `Type` `object`. `Name` is its name on the wire, as the type's own methods write it, `Schema` is the shape of its value, and `Required` says a value of the type always has it, which the document lists under `required`.

### `TrustedProxies`

```go
type TrustedProxies struct {
	Prefixes        []netip.Prefix
	UnixSockets     bool
	Header          string
	ForwardedHost   bool
	ForwardedPrefix bool
}
```

TrustedProxies is what `Options.TrustedProxies` takes: the proxies in front of the app. [`Request.ClientAddr`](./middleware.md#requestclientaddr) then reads the client's address from `Header` when, and only when, the connection comes from one of `Prefixes` (or from a Unix socket's peer, with `UnixSockets`), and [`Request.Scheme`](./middleware.md#requestscheme) reads `X-Forwarded-Proto` on the same condition; with `ForwardedHost` and `ForwardedPrefix`, [`Request.PublicHost`](./middleware.md#requestpublichost) and [`Request.PublicPrefix`](./middleware.md#requestpublicprefix) read `X-Forwarded-Host` and `X-Forwarded-Prefix` on it too. The same peers may send a PROXY protocol header to a listener given [`ProxyProtocol`](#proxyprotocol). Without it no proxy is trusted: the client address is the peer's and no forwarding header is read. The start-up log has a `trusted proxies` line.

`Prefixes` are the networks the load balancers and proxies connect from; a prefix with host bits set is masked, and one in the IPv4-mapped form (`::ffff:10.0.0.0/104`) is turned into its IPv4 one. The zone of a link-local peer (`fe80::1%eth0`) is left out of the comparison. `UnixSockets` trusts the peer of every Unix socket the app listens on: a Unix peer has no address to list, so the socket file's permission bits are the list; it is false by default, and with it `Prefixes` may be empty. `Header` is the header they write the client's address in: `X-Forwarded-For` when empty, a list each proxy appends to and that is read from the right; any other name (`CF-Connecting-IP`, `X-Real-IP`, `Fly-Client-IP`) is read as one address, from its last line. `ForwardedHost` says the proxies write `X-Forwarded-Host`, replacing any the client sent, so [`Request.PublicHost`](./middleware.md#requestpublichost) reads it from a trusted peer and a WebSocket's Origin check accepts it as the request's own host ([`AllowOrigins`](./websocket.md#alloworigins)); `ForwardedPrefix` says the same of `X-Forwarded-Prefix`, the path prefix they strip, for [`Request.PublicPrefix`](./middleware.md#requestpublicprefix). Both are false by default, because a balancer trusted for `X-Forwarded-For` may pass a client's `X-Forwarded-Host` through untouched.

It panics in `New` with an empty `Prefixes` and `UnixSockets` false, with a zero `netip.Prefix`, with a prefix of length 0 (`0.0.0.0/0`, `::/0`: `... trusts every peer, so any client could name any address in X-Forwarded-For: ...`), with a `Header` that is not a token, and with a `Header` that does not carry one address: `Forwarded` (`Options.TrustedProxies: Header "Forwarded" is not read: its elements are "for=...;proto=...;host=..." pairs, not one address, ...`), `X-Forwarded-Host`, `X-Forwarded-Proto` or `X-Forwarded-Prefix` (`... does not carry the client's address: ...`).

Guide: [deploying](../guide/deploying.md#behind-a-load-balancer). Decisions: [ADR 0025](../adr/0025-no-proxy-is-trusted-by-default.md), [ADR 0058](../adr/0058-the-proxy-protocol-is-turned-on-per-listener-and-accepted-only-from-a-trusted-proxy.md).

## Registering routes

### `Router`

```go
type Router struct {
	// Has unexported fields.
}
```

A Router is where routes are added. The only way to get one is [`App.Public`](./policies.md#apppublic) or [`App.Require`](./policies.md#apprequire), so a route that states no policy does not compile: there is no route method on `App` ([ADR 0102](../adr/0102-every-route-states-its-policy-or-that-it-is-public-and-a-route-that-states-neither-is-refused.md)). A Router made by `Require` runs every policy it was given, in order, before the Input is decoded; one made by `Public` runs none. A Router made from another by [`Group`](./policies.md#routergroup) or [`Router.Require`](./policies.md#routerrequire) keeps its policies, its middleware and its Providers and adds its own after them: a Router can be closed further, never opened. Keep a Router in a variable to add several routes to it.

A route method records the route and returns at once; the app compiles every route when [`Check`](#appcheck) runs, so the order of `Use`, `UseEach`, `Provide` and the routes never matters, and a route method called after `Check` panics. A mistake that depends on nothing else (a nil handler, a pattern that is not a pattern) panics at the call with its line; every other one is returned by `Check`, all together. A nil `*Router` panics at the call, naming it. A Router is not safe to share between goroutines that add routes at once; register from one.

<!-- compiles: body -->

```go
api := app.Public()
api.Get("/users/{id}", getUser)
admin := app.Require(bites.Allow(isAdmin)).Group("/admin")
admin.Get("/users/{id}", getUser)
```

Guide: [routing](../guide/routing.md). Decision: [ADR 0048](../adr/0048-groups-and-the-order-things-run-in.md).

All the route methods of `Router` take the same arguments: the pattern, the handler and the route options (`opts ...RouteOption`). A pattern follows `net/http.ServeMux` rules ([ADR 0018](../adr/0018-the-router-follows-servemux-rules.md)): `{name}` is a wildcard, `{name...}` matches the rest, `{$}` anchors the end of a subtree, and the Router's prefix is put in front. Every wildcard must have a field tagged `path:"name"` in the Input and every `path` field a wildcard. A route registered at a line that conflicts with an earlier one is refused naming both lines.

Every one returns the route's [`Route`](#route), the one way to write its URL; a caller with no use for it ignores the value.

Allocations: a typed JSON request through any of these routes is 2 allocations, 3 when the handler uses the done channel of its context ([ADR 0003](../adr/0003-the-trade-budget.md)).

Guide: [routing](../guide/routing.md) and [handlers](../guide/handlers.md). Decision: [ADR 0010](../adr/0010-one-input-struct-with-sections-by-field-name.md).

### `Router.Get`

```go
func (r *Router) Get[In, Out any](pattern string, h func(context.Context, In) (Out, error), opts ...RouteOption) Route[In]
```

Get registers a typed handler for GET and, unless a `Head` route says otherwise, for HEAD ([ADR 0018](../adr/0018-the-router-follows-servemux-rules.md)). A HEAD request to a GET route gets the head of the answer, with the same `Content-Length`, and no body. The Input of a GET route may not have a `Body` field: `GET /x: BodyOnGet.Body is the request body, but a GET route has no request body: put the values in the query (a field tagged query:"name"), or make the route a POST`.

### `Router.Head`

```go
func (r *Router) Head[In, Out any](pattern string, h func(context.Context, In) (Out, error), opts ...RouteOption) Route[In]
```

Head registers a typed handler for HEAD, which then wins over the GET route's implicit HEAD. The body of its answer is not sent. A HEAD route may not have a `Body` section and may not return a `Stream` or `Events`: `HEAD /x: a HEAD route cannot return a stream: its answer has no body to stream`.

### `Router.Post`

```go
func (r *Router) Post[In, Out any](pattern string, h func(context.Context, In) (Out, error), opts ...RouteOption) Route[In]
```

Post registers a typed handler for POST. A POST route may have a `Body` section, read as the type decides ([input](./input.md#body-types)).

### `Router.Put`

```go
func (r *Router) Put[In, Out any](pattern string, h func(context.Context, In) (Out, error), opts ...RouteOption) Route[In]
```

Put registers a typed handler for PUT.

### `Router.Patch`

```go
func (r *Router) Patch[In, Out any](pattern string, h func(context.Context, In) (Out, error), opts ...RouteOption) Route[In]
```

Patch registers a typed handler for PATCH. The field that a PATCH body may leave alone, set or clear is an `Opt[Null[T]]` ([`Null`](./input.md#null)).

### `Router.Delete`

```go
func (r *Router) Delete[In, Out any](pattern string, h func(context.Context, In) (Out, error), opts ...RouteOption) Route[In]
```

Delete registers a typed handler for DELETE. Like GET and HEAD, a DELETE route may not have a `Body` section.

### `Router.Options`

```go
func (r *Router) Options[In, Out any](pattern string, h func(context.Context, In) (Out, error), opts ...RouteOption) Route[In]
```

Options registers a typed handler for OPTIONS. A CORS preflight is answered by the `CORS` middleware before routing and never reaches a route ([middleware](./middleware.md#middlewarecors)); an OPTIONS request to a path with no OPTIONS route is answered by the engine with the `Allow` header.

### `Router.Handle`

```go
func (r *Router) Handle[In, Out any](method, pattern string, h func(context.Context, In) (Out, error), opts ...RouteOption) Route[In]
```

Handle registers a typed handler for any method token. A typed route always has a method, so an empty method panics, and so does one that is not an HTTP token (`invalid method "GE T" registered at file.go:N: a method is a token`). A method is case-sensitive, so a standard one written otherwise (`get`) is refused and told its upper-case spelling; a method of your own (`PURGE`) is taken as written. A method OpenAPI 3.1 has no name for (`PURGE`) is served but left out of the API document.

### `Route`

```go
type Route[In any] struct{ /* unexported */ }
```

Route is the handle a route method returns: the one way to write the URL of a route the application registered, in a `Location` header, a link in a body or the path of a signed URL. `In` is the route's Input type, so the compiler checks that the value given to `URL` is an Input of that route. A route has no string name: the Route the registration returned is its name, so a route that does not exist cannot be linked to.

Keep the Route in a variable or in a field of the type that serves the route, and assign it where the route is registered; a handler reads the field when it runs, so it may link to a route registered after it. A Route is filled when [`App.Check`](#appcheck) compiles the route, so it works from a handler, a worker or a test once `Check` has run (`ListenAndServe` and `bitetest.New` run it first), and `URL` panics before. The zero Route is no route: `URL` on it panics with a `*LinkError` saying so. A Route is a small value, safe to copy and to use from many goroutines. A request does not touch it, so allocations per request and memory per idle connection are unchanged.

Guide: [linking to a route](../guide/routing.md#linking-to-a-route). Decision: [ADR 0107](../adr/0107-a-route-method-returns-a-typed-route-whose-url-is-built-from-the-routes-own-input-type.md).

### `Route.URL`

```go
func (r Route[In]) URL(in In) string
```

URL returns the path of the route with its query, for the values of `in`:

```go
href := show.URL(ShowUser{ID: u.ID, Expand: bites.Some(true)})
```

The result is the route's full pattern, the prefixes of its Routers included, with each wildcard replaced by the escaped value of its `path` field, then `?` and the `query` fields as the route reads them ([ADR 0042](../adr/0042-text-values-are-decoded-by-type.md)): a scalar as `name=value`, an unset `Opt` left out, a list as repeated keys, a `query:"name,comma"` list as one comma-separated value, a map as `name[key]=value`; a field with a `default` tag is left out when its value is the default or is left at its zero (a number, a string or a time; a `false` bool is written, since false is an answer and not an absence), because the route fills the default for a key that is absent, so a link built from a partly filled Input reads as the route's own default and not as `?limit=0`; a field with no default tag that is not an `Opt` is written even when it is zero, because the route requires it. An explicit zero that differs from a non-zero default therefore cannot be written by `URL`: such a field has no `default` tag, or is an `Opt` (which takes none). The keys are sorted, so the same values give the same URL. The other fields of `in` (a `header`, a `cookie`, a `Body`, a Provider's field) carry no URL and are not read, so a handler may pass its own Input.

A path value is escaped as one segment, so `/`, `?`, `#`, a space and a non-ASCII byte reach the handler as written; a segment of only dots is written `%2E` and `%2E%2E`. A `{name...}` value is escaped by segment with its slashes kept; an empty one gives `/files/` and a trailing slash is kept.

The URL is a path, not an absolute URL: bites does not know the public address of the application. In a handler give it to [`Request.PublicURL`](./middleware.md#requestpublicurl); where there is no request, write the origin in front.

It panics with a `*LinkError` naming the route and the field, because a link that cannot be built is a mistake in the program, which a handler answers as a logged 500, when:

- the Route is the zero value, or its app's `Check` has not run;
- a path value is empty, or a `{name...}` value has an empty segment (a leading slash or `//`), which the router would not match;
- a `comma` list element holds a comma, a map key holds `[` or `]`, a required map has no member, or a float is NaN or infinite;
- a field is of a type read with `UnmarshalText` that has no `MarshalText` to write it with;
- the route is behind [`SignedURL`](./policies.md#sealsignedurl) alone, whose URL needs a signature: use [`Signer.SignURL`](./security.md#sealsignersignurl).

It does not run `Validate` or any constraint on the values, so a value the route would answer 400 is written as given. A URL for a route with one path parameter and no query is 3 allocations (`TestBuildingTheURLOfARouteWithOnePathParameterAndNoQueryCostsThreeAllocations`). The route methods that return a Route are those of `Router` for a typed route and `WebSocket`; `Static`, `OpenAPI` and `observe.ServeMetrics` return none.

### `Route.Info`

```go
func (r Route[In]) Info() RouteInfo
```

Info is the route's method, its full pattern, the policies it [`Requires`](./middleware.md#routeinforequires) and, once `Check` has run, its operation id: what [`UseEach`](./middleware.md#useeach) is told about it, without its tags. It is for code that holds a Route and needs its identity (a log line, a test that names the route it calls); a [`RouteInfo`](./middleware.md#routeinfo) of every route is [`App.Routes`](#approutes).

### `LinkError`

```go
type LinkError struct {
	Route  string
	Field  string
	Reason string
}
```

LinkError is why a URL could not be built from a Route; it is the value `URL` panics with, so a test or a handler's recover reads it with `errors.As`. `Route` is the label of the route, `GET /users/{id}`, and is empty for the zero Route. `Field` is the Go path of the field to blame, `ShowUser.ID`, or empty when no one field is. `Reason` says what is wrong and what to change. `Error` is `bites: URL of GET /users/{id}: ShowUser.Path.ID: reason`.

### `LinkError.Error`

```go
func (e *LinkError) Error() string
```

Error is `bites: URL of GET /users/{id}: ShowUser.ID: reason`, without the route when `Route` is empty and without the field when `Field` is.

### `Router.Use`

```go
func (r *Router) Use(mw ...Middleware)
```

Use adds middleware to every route of this Router and of the Routers made from it, inside the app's middleware and those of the Routers it was made from, in the order given. It reaches every route of the Router, whether added before or after the call. A nil middleware panics, and so does one whose `MiddlewareInfo` says it is for the app alone (`CORS`) and one whose `MiddlewareInfo` cannot be kept. See [`Use`](./middleware.md#use).

### `Router.UseEach`

```go
func (r *Router) UseEach(build func(r RouteInfo) (Middleware, error))
```

UseEach builds a middleware from the identity of each route of this Router and of the Routers made from it (see [`UseEach`](./middleware.md#useeach)). `build` is called once for each route, when `Check` compiles it; an error refuses the route. A nil function panics.

### `Router.Defaults`

```go
func (r *Router) Defaults(opts ...RouteOption)
```

Defaults adds [`RouteOption`](#routeoption)s that apply to every route of this Router and of the Routers made from it, whether added before or after the call (such as `ErrorStatuses`, `ErrorStatus`, `ErrorBody`, `Tag`, `Deprecated`, `MaxBody`, or `Timeout`). An option given to an inner Router or to a route itself overrides a default set here. Per-route options that cannot be shared (`Summary`, `Description`, `OperationID`, `Returns`), a nil option, an empty call, or a call after `Check` panic.

A route that cannot use a default skips it. The same option given to that route itself is refused by `Check`, since it would change nothing. Every such option of a route is listed at once.

| Route | Options it cannot use |
|---|---|
| [`Router.OpenAPI`](./openapi.md#routeropenapi) and [`observe.ServeMetrics`](./observability.md#observeservemetrics) | every option but `Use` and `UseEach`; a skipped `Timeout` sets no deadline there |
| [`Router.Static`](./responses.md#routerstatic) | the body, query, WebSocket and answer options, and `Undocumented` |
| [`Router.WebSocket`](./websocket.md#routerwebsocket) | `MaxBody`, `BodyTimeout`, `Decompress`, `MaxParts`, `MaxInFlight`, `MediaType`, `SendsHeader`, `ErrorBody`; `AcceptUnknownMembers` when its messages are `[]byte` |
| a typed route | `MaxMessage`, `AllowOrigins`, `AllowAnyOrigin`, and the body options below that it has nothing for |
| a route that returns no `Bytes` or `Stream` | [`ErrorBody`](./openapi.md#errorbody) |
| [`Undocumented`](./openapi.md#undocumented), a [`stdhttp.Handle`](./stdhttp.md) route among them | `ErrorStatuses`, `ErrorStatus`, `ErrorBody`, `MediaType`, `SendsHeader` |
| a method the API document has no name for (`PURGE`) | `Summary`, `Description`, `OperationID`, `ErrorStatuses`, `ErrorStatus`, `ErrorBody`, `MediaType`, `SendsHeader` |

The body options need something to bound:

| Option | A route can use it when |
|---|---|
| `MaxBody`, `BodyTimeout` | the Input has a `Body` or a `Form`, or [`idempotency`](./idempotency.md) reads the body of its `POST` or `PATCH` |
| `Decompress` | the Input has a `Body` or a `Form` |
| `MaxParts` | the Body is an `Upload`, or a `Form` with a file |
| `MaxInFlight` | those two, or a `BodyReader` |
| `AcceptUnknownMembers` | it decodes members: a JSON or XML Body, a `Raw[T]`, a `Form`, or a WebSocket message that is not `[]byte` |

A `stdhttp.Handle` route has a `[]byte` Body on every method, so `MaxBody`, `BodyTimeout` and `Decompress` apply to it. `Tag` and `Deprecated` reach [`RouteInfo`](./middleware.md#routeinfo) on every route, so none refuses them.

Three defaults are refused where they cannot work:

- `Timeout` on a route that returns a `Stream` or `Events`.
- `MediaType` on a route whose answers all have a media type already.
- `Decompress` on a route that reads its body as a stream: an `Upload`, a `BodyReader` or a multipart `Form`.

Give those to the routes. A policy is not a default: `SignedURL` on the Router of an API document or metrics route is refused.

### `App.UseEach`

```go
func (a *App) UseEach(build func(r RouteInfo) (Middleware, error))
```

UseEach gives every route of the app (the API document and the metrics page included, marked `RouteInfo.Builtin`) a middleware built from the route's identity, so an app can refuse a route that has no permission, or audit by operation ID (see [`UseEach`](./middleware.md#useeach) for what `build` returns and the order it runs in). It reaches every route, whether added before or after the call, because routes are compiled by `Check`. A nil function panics (`app: UseEach: the function is nil`), and so does a call after `Check`.

Guide: [middleware](../guide/middleware.md#default-deny-a-middleware-built-for-each-route). Decision: [ADR 0048](../adr/0048-groups-and-the-order-things-run-in.md).

### `App.Routes`

```go
func (a *App) Routes() []RouteInfo
```

Routes returns every route of the app, in the order it was registered, each as the function given to [`UseEach`](#appuseeach) is told about it: one [`RouteInfo`](./middleware.md#routeinfo) per typed route (a [`stdhttp.Handle`](./stdhttp.md) route among them, one per method), WebSocket route and Static route, and one for the API document and the metrics page when [`OpenAPI`](./openapi.md) and [`observe.ServeMetrics`](./observability.md) registered them, with `Builtin` set. It runs `Check` first when nothing has, and panics with its `RegistrationErrors` when the routes have mistakes, so a route added after the call panics. Called from a function given to `UseEach`, which `Check` runs, it returns the routes compiled so far, the one being compiled last. The health paths are answered before routing and are not routes, so they are not listed. An app with no route returns an empty slice. The slice is new on every call and each `Tags` is a copy, so a caller that changes what it got changes nothing in the app. It may be called from any goroutine and costs nothing a request pays. Nothing can be misused, so it has no refusal.

Guide: [routing](../guide/routing.md#listing-the-routes). Decision: [ADR 0048](../adr/0048-groups-and-the-order-things-run-in.md).

### `App.Use`

```go
func (a *App) Use(mw ...Middleware)
```

Use adds app middleware: it runs before the route is matched, so it sees every request including a 404, a 405 and a CORS preflight, but not a health path or the 421 of a host [`Options.Hosts`](#options) does not list. Calls add to the end of the chain, so the first one given is outermost. A nil middleware panics (`app: Use: middleware 2 is nil`), and so does a call after `Check`.

Allocations: a typed POST behind any number of middleware layers is still 2 ([ADR 0003](../adr/0003-the-trade-budget.md)). See also [`Middleware`](./middleware.md#middleware).

Guide: [middleware](../guide/middleware.md). Decision: [ADR 0022](../adr/0022-middleware-sees-a-request-view-and-returns-a-response-value.md).

## Serving

The engine speaks HTTP/1.1 only; TLS is served with the [`TLS`](#tls) listen option and negotiates only `http/1.1` ([ADR 0017](../adr/0017-tls-now-http2-later.md)). A `main` serves with [`App.ListenAndServe`](#applistenandserve), which serves until a context the application gives it ends and then drains the app; the framework installs no signal handler, so that context comes from `signal.NotifyContext` ([ADR 0029](../adr/0029-shutdown-drains-and-then-closes.md)). A handler that panics is recovered by the engine, logged with its stack, and answered with a 500 ([ADR 0028](../adr/0028-panics-are-recovered-by-the-engine.md)).

Guide: [deploying](../guide/deploying.md).

### `App.ListenAndServe`

```go
func (a *App) ListenAndServe(ctx context.Context, addr string, opts ...ListenOption) error
```

ListenAndServe runs the app on the TCP address `addr` until `ctx` is done. It runs [`Check`](#appcheck), binds `addr`, migrates, checks and runs the [Components](#appmanage) given to `Manage` in the order given, and only then accepts a connection. Once `ctx` is done it fails readiness, waits `Options.ShutdownDelay`, stops accepting, drains the requests in flight within `Options.ShutdownGrace` and stops the Components in reverse. Draining cancels the context of every live stream (`Events`, and a `Stream` with `Live` set) with the cause [`ErrServerClosed`](#errserverclosed), sends every WebSocket a close with [`CloseGoingAway`](./websocket.md#closegoingaway) (1001), and lets the requests in flight finish with `Connection: close`; when the grace runs out the rest are closed and their contexts cancelled. It installs no signal handler: `main` passes the context of `signal.NotifyContext`.

It returns nil after a clean drain. It returns the [`RegistrationErrors`](#registrationerrors) of `Check` before anything is started; the error of listening (an address in use) before any Component starts; the error of a Component that failed to start or whose `Run` failed, naming it; and an error wrapping `context.DeadlineExceeded` (`bites: shutting down within the grace period of 25s: ...`, found with `errors.Is`) when the drain ran out of grace or a Component failed to stop. `opts` are the settings of this listener: [`TLS`](#tls) and [`ProxyProtocol`](#proxyprotocol). A nil `ctx` panics with a [`RegistrationError`](#registrationerror) (`ListenAndServe: the context is nil: give the context whose end stops the app, the one signal.NotifyContext returns for os.Interrupt and syscall.SIGTERM`), and so does a nil option or `TLS` given twice. A context that is already done stops the app at once.

<!-- compiles: body -->

```go
stop, cancel := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
defer cancel()
if err := app.ListenAndServe(stop, ":8080"); err != nil {
	log.Fatal(err)
}
```

Guide: [deploying](../guide/deploying.md). Decisions: [ADR 0029](../adr/0029-shutdown-drains-and-then-closes.md), [ADR 0079](../adr/0079-services-start-after-the-app-binds-and-stop-in-reverse-around-shutdown.md).

### `App.Serve`

```go
func (a *App) Serve(ctx context.Context, ln net.Listener, opts ...ListenOption) error
```

Serve is `ListenAndServe` on a listener the caller made: a Unix socket from [`ListenUnix`](#listenunix), a socket systemd passed, an in-memory listener a test serves over ([ADR 0027](../adr/0027-an-in-memory-entry-point-runs-the-engine-path.md)). `ln` is closed when it returns. It may be called for several listeners with one `ctx`, each on its own goroutine, TCP and Unix and plain and TLS together: the Components start before the first serves, the end of `ctx` drains them all, and the Components stop after the last has drained. The listeners share the route table and `MaxConns`, and each logs `bites: listening` with its network, address, whether it is TLS and whether it reads the PROXY protocol. It returns what `ListenAndServe` returns, and `ErrServerClosed` for an app that has already stopped. A listener that fails while the app serves stops the app: its error is returned and the other listeners drain within `ShutdownGrace`. Decision: [ADR 0068](../adr/0068-one-app-serves-several-listeners-and-a-unix-socket-is-a-socket-like-tcp.md).

<!-- compiles: body -->

```go
sock, err := bites.ListenUnix("/run/app/app.sock", 0o660)
if err != nil {
	log.Fatal(err)
}
errs := make(chan error, 2)
go func() { errs <- app.ListenAndServe(ctx, ":8080") }() // the orchestrator's probes
go func() { errs <- app.Serve(ctx, sock) }()             // nginx on the same host
for range 2 {
	if err := <-errs; err != nil {
		log.Fatal(err)
	}
}
```

### `ListenOption`

```go
type ListenOption func(*listenConfig)
```

A ListenOption is a setting of one listener, given to `ListenAndServe` or `Serve` after their other arguments: [`TLS`](#tls) and [`ProxyProtocol`](#proxyprotocol). A nil one panics at the serving call (`ListenAndServe: ListenOption 2 is nil`).

### `TLS`

```go
func TLS(cfg *tls.Config) ListenOption
```

TLS serves the listener over TLS with `cfg`: each connection handshakes on its own goroutine within `Limits.HandshakeTimeout` before its first request, and only HTTP/1.1 is negotiated. Loading certificate files is the caller's: `tls.LoadX509KeyPair` returns its error there, and a certificate reloaded without a restart is a [`Certs`](#certs). For TLS on a Unix socket, give `Serve` a `ListenUnix` listener and `TLS(cfg)`.

The config is refused with a panic, before anything is served, when:

- it is nil: `TLS: the TLS config is nil; give a *tls.Config with a certificate`;
- it has no certificate source: `TLS: the TLS config has no certificate: set Certificates, GetCertificate or GetConfigForClient`;
- `NextProtos` offers `h2` (the engine would speak HTTP/1 to a client that agreed to h2) or any protocol other than `http/1.1` and `acme-tls/1`: ``TLS: the TLS config offers "h2" in NextProtos, but bites speaks HTTP/1.1 only until its HTTP/2 engine exists (ADR 0017); ...``;
- `NextProtos` offers `acme-tls/1` and the config has only static `Certificates`, which cannot answer a tls-alpn-01 challenge: ``TLS: the TLS config offers "acme-tls/1" in NextProtos but has only static Certificates, ...``;
- `ClientAuth` verifies client certificates and there are no `ClientCAs` (nor a `GetConfigForClient`), so any public CA's certificate would pass: `TLS: the TLS config verifies client certificates (ClientAuth RequireAndVerifyClientCert) but has no ClientCAs, ...`.

A config that lists `acme-tls/1` is served with it: a CA's tls-alpn-01 validation is answered by the certificate `GetCertificate` returns and its connection closed after the handshake, and every other client gets HTTP/1.1 ([ADR 0017](../adr/0017-tls-now-http2-later.md)). Client certificates are verified by `ClientAuth` and `ClientCAs` and read with [`Request.VerifiedChains`](./middleware.md#requestverifiedchains) ([ADR 0066](../adr/0066-client-certificates-are-verified-by-the-tls-config-and-read-as-verified-chains.md)).

<!-- compiles: body -->

```go
cert, err := tls.LoadX509KeyPair("tls.crt", "tls.key")
if err != nil {
	log.Fatal(err)
}
cfg := &tls.Config{Certificates: []tls.Certificate{cert}}
if err := app.ListenAndServe(ctx, ":8443", bites.TLS(cfg)); err != nil {
	log.Fatal(err)
}
```

### `ListenUnix`

```go
func ListenUnix(path string, perm fs.FileMode) (net.Listener, error)
```

ListenUnix returns a Unix socket listening at `path`, for [`Serve`](#appserve): a proxy on the same machine (nginx, a sidecar) reaches the app without a TCP port. The socket file is made with the permission bits `perm` (`0o660` lets the process's group connect, since connecting needs write permission) and removed when the listener closes. A socket left at `path` by a process that is gone (nothing answers on it) is removed first; a socket another process listens on is an error (`bites: ListenUnix: another process is listening on ...`), and a file that is not a socket is left alone and is an error from `net.Listen`. A Unix connection is parked when idle and watched for a hangup like a TCP one, and has no peer address: [`Request.RemoteAddr`](./middleware.md#requestremoteaddr) is the zero `netip.AddrPort`, and its peer is a trusted proxy only with `TrustedProxies.UnixSockets`.

It panics, before anything is made, for a `perm` of zero or with bits beyond `0o777`: `ListenUnix: the permission Srw-rw---- is not a set of permission bits: give the bits of the socket file, such as 0o660 for the owner and its group, which is who may connect`.

Guide: [deploying](../guide/deploying.md#several-listeners-and-a-unix-socket). Decision: [ADR 0068](../adr/0068-one-app-serves-several-listeners-and-a-unix-socket-is-a-socket-like-tcp.md).

### `ProxyProtocol`

```go
func ProxyProtocol() ListenOption
```

ProxyProtocol makes a listener read the PROXY protocol, version 1 or 2, at the start of every connection: the header a TCP balancer (AWS NLB, HAProxy, nginx's `proxy_protocol`) sends to say who its client is. The client it names becomes the connection's peer, so `Request.RemoteAddr`, `Request.ClientAddr` and the forwarding walk start from it. A version 2 `LOCAL` header (the balancer's health check) and a version 1 `UNKNOWN` keep the balancer as the peer.

Only a trusted proxy may send it: a connection from a peer outside `TrustedProxies.Prefixes` (on a Unix socket, any peer when `UnixSockets` is false) is closed as it is accepted, before a byte is read. A trusted peer must send it: a connection that starts with anything else, or with a header that does not parse, is closed with nothing written, and a peer with no header at all is logged at Warn once a minute. The wait for the header's first byte is the connection's idle wait, parked like any other; once begun, the whole header must arrive within `Limits.HeadTimeout`, or on a TLS listener, where it comes before the handshake, within `Limits.HandshakeTimeout` from accept. It costs no allocation a request, and a connection of such a listener 80 bytes more while idle.

The serving call panics when the app has no `Options.TrustedProxies` (`ListenAndServe: ProxyProtocol is given but the app trusts no proxy, so no peer could send the header: name the balancers in Options.TrustedProxies (ADR 0058)`), when the listener is a Unix socket and `UnixSockets` is false, and when it is a TCP listener and `Prefixes` is empty.

<!-- compiles: body -->

```go
app = bites.New(bites.Options{TrustedProxies: bites.TrustedProxies{
	Prefixes: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/16")},
}})
errs := make(chan error, 2)
go func() { errs <- app.ListenAndServe(ctx, ":8443", bites.ProxyProtocol()) }() // the balancer's port
go func() { errs <- app.ListenAndServe(ctx, ":8080") }()                        // probes, no header
```

Guide: [deploying](../guide/deploying.md#the-proxy-protocol). Decision: [ADR 0058](../adr/0058-the-proxy-protocol-is-turned-on-per-listener-and-accepted-only-from-a-trusted-proxy.md).

## Components

A Component is anything with a life of the app's: a database pool, a queue consumer, a scheduler, a registration in a service registry. It is a [`Component`](#component): a value with a `ComponentName` and one or more of the methods of [`Runner`](#runner), [`Checker`](#checker), [`Readier`](#readier), [`Migrator`](#migrator), [`MigrationSource`](#migrationsource) and `io.Closer`, found by assertion as `io.WriterTo` is. Nothing is registered and nothing is wrapped. At start the app runs, in `Manage` order, the `Migrate` of the Migrator with every set of every MigrationSource, then every `Check`, then every `Run` in a goroutine of its own, and only then accepts a connection. `/readyz` is the AND of every `Ready`. At stop the app drains, cancels the contexts of the `Run`s in reverse, waits for them, then calls every `Close` in reverse ([ADR 0079](../adr/0079-services-start-after-the-app-binds-and-stop-in-reverse-around-shutdown.md)).

Guide: [deploying](../guide/deploying.md#services-that-live-as-long-as-the-app), [testing](../guide/testing.md#testing-a-component).

### `Component`

```go
type Component interface {
	ComponentName() string
}
```

Component is what [`Manage`](#appmanage) takes. `ComponentName` is the word the log and the errors call it by, and must not be empty. A [`Service`](#service), a [`job.Task`](#jobtask), a [`migrate.Set`](./migrate.md), a database pool, a store and a broker are Components. A type of your own is one by adding `ComponentName` and a method of a lifetime. A value that is not a Component does not compile as an argument of `Manage`.

### `App.Manage`

```go
func (a *App) Manage(components ...Component)
```

Manage gives the app what has a lifetime: each [Component](#component) is migrated, checked and run before the app serves requests, in the order given across every call, and stopped after the drain in the reverse order, so register the pool before the worker that uses it. When a start ends early (a failed `Migrate`, `Check` or start, or a context that ends), every `io.Closer` and every `Service` of a `Stop` alone that it never reached is closed or stopped too. A value that is not a Component does not compile. It panics, naming the argument and the line, for a nil value or nil pointer, a Component with none of the methods of a lifetime, an empty `ComponentName`, a zero `Task`, a `Service` with no name or no function (`Start`, `BeforeShutdown`, `Drain` or `Stop`), two Services or Tasks with one name (`app: Manage: "queue" is given twice, first at file.go:N: a name is one Component; give the second its own name`), and a call after `Check`. A second [`Migrator`](#migrator), and a [`MigrationSource`](#migrationsource) with no Migrator, are refused by `Check`.

**A Component the app uses is given to `Manage`.** A value with a method of a lifetime (`Run`, `Check`, `Ready`, `Close`, or a set of migrations) that is handed to the app and not to `Manage` loses what that method does, so the app says so:

| Handed to | Said |
|---|---|
| [`session.NewSessions`](./security.md#sessionnewsessions) (`Store`, `Sockets` and the Broker of a [`realtime.SocketOwners`](./realtime.md#realtimesocketowners)) | `Check` refuses the app |
| [`limit.NewRate`](./limit.md#limitnewrate) (`Store`), on the app, a Router or a route | `Check` refuses the app |
| [`idempotency.New`](./idempotency.md#idempotencynew) (`Store`) | `Check` refuses the app |
| [`cache.New`](./cache.md#cachenew) (`Store`), a `Rate` used only by [`Allow`](./limit.md#limitrateallow) or `Reset` | one Warn at the first call with a context of the app |
| [`realtime.NewTopics`](./realtime.md#realtimenewtopics) and `NewSocketOwners` (the Broker) | one Warn at the first Socket or event reader, none for a [`LocalBroker`](./realtime.md#realtimelocalbroker) |

- The refusal is one for each value, names what is lost and the line that took it: `app: idempotency.New: Store: redisidempotency/bites:idem was never given to app.Manage: its Check is not made at start, and a wrong address or a missing table shows at the first request. Give it to Manage as app.Manage(store)`.
- [`bitetest.New`](./bitetest.md#bitetestnew) says neither: a test makes its tables and stores by hand.
- A value that another app of the same process manages is handed over in a type of your own that embeds the interface, `struct{ limit.Store }{store}`. It has no method of a lifetime, so this app is not asked to manage it.
- Not looked at: a value a handler uses directly (a [`storage`](./storage.md) disk) and a value a module takes with no app, such as `jobs.Options.Notify`. Give them to `Manage` too.

A `Run` that returns before its context ends, with an error or nil, stops the app, and `ListenAndServe` returns the error naming the Component. A function that has not returned within `Options.ComponentTimeout` (or when its context is already done) is abandoned, logged by name, and the next one goes on (a `Migrate` or `Check` has 1 second more to return its own error); Go cannot kill its goroutine, so it leaks until the process ends. A panic in one is recovered, logged with its stack and treated as an error. `bites.Now(ctx)` and `bites.Logger(ctx)` work on the `ctx` of `Run`: the app's clock and logger.

Allocations: none on the request path; a typed POST beside a Component is still 2 ([ADR 0003](../adr/0003-the-trade-budget.md)).

<!-- compiles: decls -->

```go
// Pool is a Component: it checks its database at start and closes at stop.
type Pool struct{ db *sql.DB }

func (p *Pool) ComponentName() string { return "pool" }

func (p *Pool) Check(ctx context.Context) error { return p.db.PingContext(ctx) }

func (p *Pool) Close() error { return p.db.Close() }

func register(app *bites.App, pool *Pool) {
	app.Manage(pool)
}
```

Guide: [deploying](../guide/deploying.md#services-that-live-as-long-as-the-app). Decision: [ADR 0079](../adr/0079-services-start-after-the-app-binds-and-stop-in-reverse-around-shutdown.md).

### `Runner`

```go
type Runner interface {
	Component
	Run(ctx context.Context) error
}
```

A Runner is a Component that runs until its `ctx` ends: a queue consumer, a broker's receive loop. The app calls `Run` in a goroutine of its own after every `Migrate` and `Check` has succeeded and before the app serves its first request; `ctx` is cancelled, with the cause `ErrServerClosed`, when the drain is over. `Run` returns nil or `context.Canceled` once `ctx` ends. An error, or a return of any kind before `ctx` ends, stops the app, and `ListenAndServe` returns it with the Component's name.

### `Checker`

```go
type Checker interface {
	Component
	Check(ctx context.Context) error
}
```

A Checker is a Component with a start-up check: a database reachable, every declared statement fits the schema, a storage directory writable. The app calls `Check` after the migrations, before any `Run`; an error stops the start, naming the Component, and the Components already started are stopped in reverse.

### `Readier`

```go
type Readier interface {
	Component
	Ready() bool
}
```

A Readier is a Component that says whether the app wants traffic: `/readyz` answers 503 while one returns false (a cache warming, a broker disconnected). It is called on every probe, so it reads a flag and does no I/O. Readiness is the AND of every Readier and fails from the moment the drain starts.

### `Migrator`

```go
type Migrator interface {
	Component
	Migrate(ctx context.Context, sets ...migrate.Set) error
}
```

A Migrator is the Component that runs the migration sets of the app, a database pool. An app has one: `Check` refuses a second. The app calls `Migrate` once at start with every [`migrate.Set`](./migrate.md) the [MigrationSources](#migrationsource) and the sets given to `Manage` brought, in order, before any `Check`. The set of a [`MigrationTarget`](#migrationtarget) on a second database runs on that database instead.

### `MigrationSource`

```go
type MigrationSource interface {
	Component
	Migrations() migrate.Set
}
```

A MigrationSource is a Component that brings a set of migrations: a store's tables, the app's own set. A `migrate.Set` given to `Manage` is one itself. Returning the zero `migrate.Set{}` (empty `Name` and no `Migrations`) brings no migrations to run, so the app skips it and requires no Migrator for it (used by stores configured with `ExternalSchema`). An app with a non-empty MigrationSource and no Migrator is refused by `Check`, naming the source.

### `MigrationTarget`

```go
type MigrationTarget interface {
	MigrationSource
	MigrationTarget() Migrator
}
```

A MigrationTarget is a MigrationSource whose tables are in a second database: a store made on that database's pool. `MigrationTarget` returns the pool, and the app applies the source's set there and not on its own Migrator. Nil is the app's own database, which the stores of `modules/pg` and `modules/sqlite` return on the default database's pool.

The database must be given to `Manage` as a [`SecondaryDatabase`](#secondarydatabase), as `app.Manage(db, pool.Secondary(), store)`. Otherwise `Check` refuses the app: `app: Manage: sqlitesession/bites_sessions keeps its tables in the database of sqlite analytics, which was not given to app.Manage, so its migrations would not run there and the first request that uses it fails on a missing table: give Manage that database too, as app.Manage(db, pool.Secondary(), store) with pool the one the store was made on`. An app whose only sets are for second databases needs no Migrator of its own.

### `SecondaryDatabase`

```go
type SecondaryDatabase interface {
	Component
	SecondaryMigrator() Migrator
}
```

A SecondaryDatabase is a database other than the app's own, given to [`Manage`](#appmanage): `pool.Secondary()` of `modules/pg` and `modules/sqlite`. It is not a [`Migrator`](#migrator), so it is never the app's. `SecondaryMigrator` returns what runs the sets of the [MigrationTargets](#migrationtarget) that name it. The app's own `migrate.Set`s never run there.

### `Service`

```go
type Service struct {
	Name           string
	Start          func(ctx context.Context) error
	BeforeShutdown func(ctx context.Context) error
	Drain          func(ctx context.Context) error
	Stop           func(ctx context.Context) error
}
```

Service is the [Component](#component) made of functions, for what has no type of its own: a name and up to four functions, given to `Manage`. A nil function means there is nothing to do at that moment, and at least one must be set. `Name` is required, unique in the app, and has no space, quote or control character. A type of your own has a `ComponentName` and the methods above, and is not wrapped in a `Service`.

- `Start` runs before the app serves its first request, one at a time in `Manage` order. The listener is already bound, and answers only the health paths and a 503 until the last has started. It returns when the service is running and does not block. Its `ctx` is the service's life, not the start's: it has no deadline and is cancelled just before `Stop` is called with the cause `ErrServerClosed`, so `go run(ctx)` is the correct body of a worker. An error or panic refuses the start: the Components already started are stopped in reverse and `ListenAndServe` returns `bites: service "queue": Start: <error>`, which wraps the cause for `errors.Is` and `errors.As`.
- `BeforeShutdown` runs when the drain starts, in reverse order, after readiness has failed and before the shutdown delay and the listener closing, while the app still serves.
- `Drain` runs once the shutdown delay is over, at the moment the app stops accepting, with the drain's context. It is for a listener the Component serves itself. Every `Drain` and the drain of the app's requests run at once, each on its own goroutine, and the app waits for all of them before the first `Stop`. It is called for a service whose `Start` had returned nil by then, or that has none. It is not called after a failed start, nor by a close that does not drain (the end of a test), as `BeforeShutdown` is not. A close during a `Drain` cancels its `ctx` with the cause `ErrServerClosed` and waits for it. A `Drain` still running when `ctx` ends is abandoned and logged.
- `Stop` runs once the drain and every `Drain` are over, in reverse order, with the drain's context. It is called for a service whose `Start` returned nil or that has none, never for one whose `Start` failed, and every `Stop` runs even when an earlier one failed. It must work when `BeforeShutdown` and `Drain` never ran.

Each function logs one line when it ends: `bites: service started`, `bites: service left`, `bites: service drained` or `bites: service stopped`, with `service` and `took`. A failure is at Error with `err`, as `bites: service start failed`, `bites: service leave failed`, `bites: service drain failed` or `bites: service stop failed`. A function that did not return in time is a Warn instead, `bites: service "queue": Stop did not return before the shutdown context ended; it is abandoned` (or `... did not return within Options.ComponentTimeout (30s); it is abandoned`), and its error wraps `context.DeadlineExceeded`.

### `Service.ComponentName`

```go
func (s Service) ComponentName() string
```

ComponentName is `Name`, which makes a Service a Component.

### `job.Task`

```go
type Task struct {
	// Has unexported fields.
}
```

A Task is a Component made by [`Every`](#jobevery), [`Cron`](#jobcron) and [`Worker`](#jobworker): in-process work that lives as long as the app, run by `Manage`. The zero Task is refused by `Manage`.

### `job.Task.ComponentName`

```go
func (t Task) ComponentName() string
```

ComponentName is the name `Every`, `Cron` or `Worker` was given, and empty for the zero Task.

### `job.Task.Run`

```go
func (t Task) Run(ctx context.Context) error
```

Run runs the task until `ctx` ends and returns once its work in progress has returned. A module that runs a Task inside its own Component calls it from that Component's `Run`; a Task given to `Manage` directly is run by the app, so an application does not call it. Every Task (`Worker`, `Every`, and `Cron`) can be restarted cleanly after a previous `Run` has returned. On the zero Task it returns an error saying to make one with `Every`, `Cron` or `Worker`.

### `job.Worker`

```go
func Worker(name string, run func(ctx context.Context) error) Task
```

Worker returns a [`Task`](#jobtask) that runs `run` on its own goroutine for the life of the app. It runs `run` on its own goroutine with the Task's life as `ctx` and starts at once, so a slow `run` never delays the app's start. At stop it waits for `run` to return: the app cancels `ctx` (cause `ErrServerClosed`) first, so `run` must watch `ctx.Done()` and return, and one that does not within the drain's grace is abandoned and logged. [`Logger(ctx)`](observability.md#logger) is the app's logger and [`Now(ctx)`](#now) its clock.

A `run` that returns before `Stop`, with an error or nil, or that panics, is logged at Error as `bites: worker returned before Stop and is not restarted` with `worker` and `err`, and is not restarted: a worker that must survive its own failure loops inside `run`. A `run` that ends its goroutine with `runtime.Goexit` (a `t.FailNow` in a test) is logged at Error too. An error returned after `ctx` was cancelled is logged at Warn, except `context.Canceled`, which is the expected way to stop.

It panics at the call, naming the line, for a name that is empty or has a space, a quote or a control character (`job.Worker: the name is empty or has a space, a quote or a control character: give the word the log and the errors call this worker by, such as "mail-sender"`) and for a nil `run` (`job.Worker("mail"): run is nil: give the function the worker runs until its ctx is cancelled`).

Allocations: none on the request path ([ADR 0003](../adr/0003-the-trade-budget.md)).

<!-- compiles: decls -->

```go
func registerMailer(app *bites.App, outbox *Outbox) {
	app.Manage(job.Worker("mailer", func(ctx context.Context) error {
		for {
			select {
			case <-ctx.Done():
				return nil
			case m := <-outbox.C:
				if err := m.Send(ctx); err != nil {
					bites.Logger(ctx).Warn("mail not sent", "err", err)
				}
			}
		}
	}))
}

type Outbox struct{ C chan Mail }

type Mail struct{}

func (Mail) Send(context.Context) error { return nil }
```

Guide: [deploying](../guide/deploying.md#periodic-work-and-a-background-worker). Decision: [ADR 0079](../adr/0079-services-start-after-the-app-binds-and-stop-in-reverse-around-shutdown.md).

### `job.Every`

```go
func Every(name string, interval time.Duration, fn func(ctx context.Context) error, opts ...EveryOptions) Task
```

Every returns a [`Task`](#jobtask) that calls `fn` once every `interval` for the life of the app, on the app's clock (`Options.Clock`, `bitetest.NewClock`), so a test moves time instead of waiting. By default the first call is one interval after the app started serving, not at start: a start never waits for the work. For a first call right after the start, give [`EveryOptions{AtStart: true}`](#jobeveryoptions).

Calls are serial: `fn` never runs twice at once. A call that takes longer than `interval` delays the next until it returns, and the ticks it missed are dropped, not run in a burst: the next call is at the next multiple of `interval` after the first due time that is still ahead, and the log says at Warn (`bites: job took longer than its interval, the missed ticks are dropped`, with `job`, `interval` and `skipped`) how many were skipped. `fn`'s `ctx` is the Task's life, cancelled at stop, which waits for a call in progress to return.

An error from `fn` is logged at Warn (`bites: job failed, trying again at the next tick`, with `job` and `err`) and the loop goes on. A panic in `fn` is recovered, logged at Error with its stack, and the loop goes on; so it does after an `fn` that ends its goroutine with `runtime.Goexit` (a `t.FailNow` in a test), logged at Error. There is no jitter option; a schedule at a clock time is [`Cron`](#jobcron).

It panics at the call, naming the line, for a name that is empty or has a space, a quote or a control character, for a nil `fn` (`job.Every("purge"): fn is nil: give the function called once every interval`), for an interval of zero or less (`job.Every("purge"): the interval 0 is not a time between calls: give a positive duration, such as time.Minute`), and when more than one options value is given (`job.Every("purge"): 2 options values were given; give one EveryOptions`).

Allocations: none on the request path ([ADR 0003](../adr/0003-the-trade-budget.md)).

<!-- compiles: decls -->

```go
func registerSweeps(app *bites.App, db *Store) {
	app.Manage(job.Every("purge-deleted", time.Hour, func(ctx context.Context) error {
		return db.PurgeDeletedBefore(ctx, bites.Now(ctx).AddDate(0, 0, -30))
	}))
}

type Store struct{}

func (*Store) PurgeDeletedBefore(context.Context, time.Time) error { return nil }
```

### `job.EveryOptions`

```go
type EveryOptions struct {
	AtStart bool
}
```

EveryOptions configures [`Every`](#jobevery). The zero value is valid: the first call is one interval after the app started serving.

`AtStart`, when true, makes the first call of `fn` right after the Task started, on a goroutine of the Task's and before the first interval has passed: warm a cache, or reconcile what a crash left behind. The call does not delay the start, because the Task starts first and the app accepts connections while `fn` runs. It is the same call as every other one: the app's clock, logger and `ctx`, serial with the interval calls, an error logged at Warn and a panic recovered, and stopping cancels its `ctx` and waits for it. The intervals count from the start, so when the call at start takes longer than `interval` the ticks it missed are dropped and logged as for any call. False is no call at start.

<!-- compiles: decls -->

```go
func registerWarmup(app *bites.App, cache *Cache) {
	app.Manage(job.Every("warm-cache", 10*time.Minute, cache.Refresh, job.EveryOptions{AtStart: true}))
}

type Cache struct{}

func (*Cache) Refresh(context.Context) error { return nil }
```

Guide: [deploying](../guide/deploying.md#periodic-work-and-a-background-worker), [testing](../guide/testing.md#testing-a-component). Decision: [ADR 0079](../adr/0079-services-start-after-the-app-binds-and-stop-in-reverse-around-shutdown.md).

### `job.Cron`

```go
func Cron(name, spec string, fn func(ctx context.Context) error) Task
```

Cron returns a [`Task`](#jobtask) that calls `fn` at the times a cron expression names, read in the time zone the spec starts with, for the life of the app, on the app's clock (`Options.Clock`, `bitetest.NewClock`), so a test moves time instead of waiting. Give the result to [`App.Manage`](#appmanage).

`spec` starts with its time zone, `"CRON_TZ=Asia/Jakarta 30 2 * * *"` (`TZ=` is read too): an IANA name or `UTC`, read with `time.LoadLocation`, so a binary on an image with no zoneinfo imports `time/tzdata` (a blank import in the main package) or is built with `-tags timetzdata`. The zone is required, because a schedule read in the machine's zone is a different schedule on another machine: a spec with no zone, an empty one, `CRON_TZ=Local` and a name that does not load are refused, and each message shows the spec to write. After the zone come the five fields of cron, minute hour day-of-month month day-of-week, or one of the shortcuts `@yearly`, `@annually`, `@monthly`, `@weekly`, `@daily`, `@midnight` and `@hourly`. A field is `*`, a number, a range `a-b`, a list `a,b,c` of those, or `*` or a range with a step (`*/15`, `10-40/10`) that is a number at most the size of the field (`*/90` in the minute field is refused: it would be minute 0, not every 90 minutes; `*/feb` is refused: a step is a count, not a name); months and days of the week may be three-letter names (`jan`, `mon`) as a value or in a range and `0` and `7` are both Sunday. When both the day of month and the day of week name days (neither starts with `*`), a day matches either, as in Vixie cron; when one starts with `*` (`*/2` too) the day must match both, so `0 0 */2 * mon` is the Mondays with an odd date. There are no seconds and no `?`, `L`, `W` or `#`, and no `@every`: an interval is [`Every`](#jobevery).

A spec that names hours is a time of day and runs once on each calendar day, through the nights the zone's offset changes: a time that does not exist when the clocks go forward runs once, at the first instant after the gap (`30 2 * * *` on the day 02:00 becomes 03:00 runs at 03:00), and a time that occurs twice when they go back runs once, at its first occurrence. A spec that has every hour set (`@hourly`, `*/15 * * * *`) follows the clock instead: a time that does not exist is not run, and one that occurs twice runs twice.

There is no run at start: the first occurrence is the first time after the app started serving, and `bites: job scheduled` at Info says when, in the zone, with `job`, `spec`, `zone` and `next`. Runs are serial. An occurrence that comes due while the last run is still going is skipped and logged at Warn when it comes due (`bites: job skipped: its last run is still going`, with `job`, `due` and `dropped`), never queued. A run starts at its due time or within a minute after it; an occurrence whose timer fired later than that (a suspended machine, a stopped container, a clock stepped forward) is skipped and logged at Warn (`bites: job skipped: its time passed while the clock jumped or the process was paused`, with `late`, `grace` and `dropped`), and the times after a pause are never made up in a burst. A clock set back never repeats an occurrence that was run: the job logs `bites: the clock went back before a job's time, it waits for the clock to reach it` and waits.

The job runs on every instance of the application that registers it: there is no lock. A schedule that must run once across instances is a [`pg/jobs.Kind.Cron`](./pgjobs.md#pgjobskindcron), and any other job is made safe to run twice, keyed on [`ScheduledAt`](#jobscheduledat).

An error from `fn` is logged at Warn (`bites: job failed, trying again at its next time`, with `job`, `due` and `err`) and a panic is recovered and logged at Error with its stack, as is an `fn` that ends its goroutine with `runtime.Goexit`, and the schedule goes on. `fn`'s `ctx` is the Task's life with [`ScheduledAt`](#jobscheduledat); stopping cancels it and waits for a run in progress, bounded as every Component function is.

It panics at the call, naming the line, for a name that is empty or has a space, a quote or a control character, for a nil `fn`, for a spec with no time zone, an empty zone, `Local` or a zone that does not load, for a `spec` that is not a schedule (the message quotes the spec, names the field and says what to write: `job.Cron("report"): spec "CRON_TZ=UTC 0 25 * * *" is not a schedule: hour "25": 25 is outside 0-23`) or never matches a date (the 31st of February).

Allocations: none on the request path ([ADR 0003](../adr/0003-the-trade-budget.md)).

<!-- compiles: decls -->

```go
func registerReport(app *bites.App) {
	app.Manage(job.Cron("daily-report", "CRON_TZ=Asia/Jakarta 30 2 * * *", func(ctx context.Context) error {
		bites.Logger(ctx).Info("building the report", "for", job.ScheduledAt(ctx))
		return nil
	}))
}
```

Guide: [deploying](../guide/deploying.md#a-schedule-at-a-time-of-day). Decision: [ADR 0092](../adr/0092-a-cron-schedule-is-a-service-read-in-a-given-zone-and-one-that-must-run-once-across-instances-is-a-pgjobs-kind-cron.md).

### `job.CheckArgs`

```go
func CheckArgs[T any]() error
```

CheckArgs says why a job queue cannot keep arguments of type `T` as JSON, and is nil when it can. It is for a module that stores jobs: [`pg/jobs`](./pgjobs.md) and [`sqlite/jobs`](./sqlitejobs.md) call it for each `Kind`, so an application does not. A field tagged `json:"-"` is left out on purpose and is not looked at. It is the rule a [session](./security.md) and a sealed value are held to.

| Refused | What the error says to write |
|---|---|
| an unexported field | export it, or tag it `json:"-"` |
| an interface, in a map or a list too | a concrete type, or `json.RawMessage` |
| `bites.Secret`, `bites.Key` | a string |
| `time.Duration` | an `int64` of seconds |
| `omitempty` on a pointer, an `Opt` or a `Null` | `omitzero` |
| a type `encoding/json/v2` cannot write | a type of JSON values |

### `job.ScheduledAt`

```go
func ScheduledAt(ctx context.Context) time.Time
```

ScheduledAt is the time a [`Cron`](#jobcron) run was due, the occurrence the run belongs to, or the zero time when `ctx` is not the `ctx` of a Cron job. It is the schedule's time and not the clock's: a run that starts a few milliseconds late, or a minute late at most, has the `ScheduledAt` its due time says. It is in UTC; call `In` for the job's zone. It is the value to key an idempotent write on, which is how a job is made safe to run twice.

Guide: [deploying](../guide/deploying.md#a-schedule-at-a-time-of-day). Decision: [ADR 0092](../adr/0092-a-cron-schedule-is-a-service-read-in-a-given-zone-and-one-that-must-run-once-across-instances-is-a-pgjobs-kind-cron.md).

### `Now`

```go
func Now(ctx context.Context) time.Time
```

Now is the time on the clock of the app that `ctx`'s request belongs to, so a Provider, a middleware or a handler that checks a time against the request (a session's absolute lifetime, a token's expiry) moves with the clock a test moves with `Options.Clock`. It works on a context derived from the request's and on one kept after the request ended; on a Component's life (the `ctx` its `Run` receives) it is the app's clock too; on any other context, or a nil one, it is `time.Now()`. It costs no allocation.

### `NewID`

```go
func NewID(ctx context.Context) uuid.UUID
```

NewID returns a new identifier for a row or a resource an application shows to its clients: a version 7 UUID (RFC 9562), a standard library `uuid.UUID` that every path, query, header, cookie and form field reads, a JSON body writes as lower case hyphenated text, the API document describes as `format: uuid` and a Postgres `uuid` column stores. Its first 48 bits are the time in milliseconds on the clock of the app `ctx` belongs to ([`Now`](#now): the one `Options.Clock` gave, so a test moves it), so an identifier made later sorts after one made earlier, in a b-tree index and in a list ordered by id; its other bits are a 12-bit counter and 62 random bits from `crypto/rand`, so one cannot be guessed from another.

Identifiers made by one app, of this type and of [`NewULID`](#newulid), are strictly increasing, also inside one millisecond and on a clock a test never advances, and an app never makes the same one twice. A clock that reads up to a second before the last identifier keeps the order; one set back further is trusted, and what it makes sorts before. On a `ctx` that belongs to no app (`context.Background`, a nil one) it is `uuid.NewV7()` on the machine's clock. It is never the zero UUID, and it costs no allocation, about 50 ns. It states when the row was made to the millisecond: an application that must not show that uses `uuid.NewV4` and gives up the order. Do not use `uuid.New()` for a key: it is version 4, random, and scatters an index. Choose between this and a ULID by how the identifier is shown, by [ADR 0109](../adr/0109-a-public-id-is-a-uuid-version-7-or-a-ulid-made-on-the-apps-clock-and-ordered-by-when-it-was-made.md).

<!-- compiles: decls -->

```go
func createNote(ctx context.Context, in struct{ Body struct{ Text string } }) (bites.Created[struct{ ID uuid.UUID }], error) {
	return bites.Created[struct{ ID uuid.UUID }]{Body: struct{ ID uuid.UUID }{bites.NewID(ctx)}}, nil
}
```

### `NewULID`

```go
func NewULID(ctx context.Context) ULID
```

NewULID returns a new [`ULID`](./input.md#ulid): 48 bits of the time in milliseconds on the clock of the app `ctx` belongs to, a 16-bit counter and 64 random bits, written as 26 upper case characters. It is ordered, strictly increasing, never zero, allocation-free and set back by the clock exactly as [`NewID`](#newid) is, and the two share one generator, so a test that moves the clock moves both. On a `ctx` that belongs to no app it is the bits of `uuid.NewV7()`, a ULID that sorts by time. It is stored as a Postgres `uuid` column.

### `ErrServerClosed`

```go
var ErrServerClosed = engine.ErrServerClosed
```

ErrServerClosed is what `Serve` and `ListenAndServe` return for an app that has already stopped (one clean drain returns nil), and the cancel cause of the context of a live stream or a request cut by the drain, and of the `ctx` of a Component's `Run`. Test for it with `errors.Is(err, bites.ErrServerClosed)`; a handler reads the cause with [`Cause`](./errors.md#cause), not `context.Cause` ([ADR 0016](../adr/0016-the-handler-context-is-cancelled-on-disconnect.md)). Its text is `bites: server closed`.

## TLS certificates

A certificate that is renewed while the app runs (cert-manager, certbot) is put in force without a restart through a `Certs`, whose `GetCertificate` the `*tls.Config` given to [`TLS`](#tls) is given ([ADR 0067](../adr/0067-a-certificate-is-reloaded-through-get-certificate-and-a-failed-reload-changes-nothing.md)). bites installs no signal handler and watches no file: the application calls `Reload`.

<!-- compiles: body -->

```go
certs, err := bites.LoadCerts("tls.crt", "tls.key")
if err != nil {
	log.Fatal(err)
}
go app.ListenAndServe(ctx, ":8443", bites.TLS(&tls.Config{GetCertificate: certs.GetCertificate}))
hup := make(chan os.Signal, 1)
signal.Notify(hup, syscall.SIGHUP)
go func() {
	for range hup {
		if err := certs.Reload(); err != nil {
			log.Printf("certificate not reloaded: %v", err)
		}
	}
}()
```

### `Certs`

```go
type Certs struct {
	// unexported fields
}
```

Certs is a server certificate that can be replaced while the app serves. Every handshake reads the certificate in force with one atomic load, so handshakes during a reload finish with the old one, the next ones get the new one, and open connections keep theirs. A reload or a set that fails returns its error and changes nothing. The zero `Certs` holds no certificate: `Set` gives it one, and `GetCertificate` fails every handshake until then. It is safe for concurrent use. Leave `Certificates` of the config empty: `crypto/tls` uses `Certificates[0]` for a client that sends no server name.

### `LoadCerts`

```go
func LoadCerts(certFile, keyFile string) (*Certs, error)
```

LoadCerts reads a PEM certificate chain and its key, as `tls.LoadX509KeyPair` does, and returns a `Certs` holding it, or the error that stopped it (the same checks as `Reload`). An empty path (an unset environment variable) is an error that says which path is empty.

### `Certs.Reload`

```go
func (c *Certs) Reload() error
```

Reload reads the two files `LoadCerts` was given again and puts the certificate in force. It returns an error, and the certificate in force is unchanged, when a file is missing or half written, the PEM does not parse, the key is not the certificate's, or the certificate has expired; the error's text ends with `(the certificate in force is unchanged)`. Reloads and sets are serialised, so an older read is never put in force after a newer one. On a `Certs` not made by `LoadCerts` it returns `ErrNoCertFiles`.

### `Certs.Set`

```go
func (c *Certs) Set(cert tls.Certificate) error
```

Set puts `cert` in force, for a certificate from somewhere other than two files (a secret store). It is refused, with the certificate in force unchanged, when `cert` has no certificate or no private key, when the key is not the certificate's, or when the certificate has expired.

### `Certs.GetCertificate`

```go
func (c *Certs) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error)
```

GetCertificate is the function a `*tls.Config` calls for each handshake: it returns the certificate in force, or an error while there is none.

### `ErrNoCertFiles`

```go
var ErrNoCertFiles = errors.New("bites: Certs has no files to reload; it was not made by LoadCerts")
```

ErrNoCertFiles is what `Reload` returns on a `Certs` that was not made by `LoadCerts`.

## Route options

### `RouteOption`

```go
type RouteOption func(*routeConfig)
```

A RouteOption changes one route: it is given after the handler in a route method. So is middleware (`Use`). A Provider is not an option: it is given to the app or to a Router, with [`App.Provide`](./providers.md#appprovide) or [`Router.Provide`](./providers.md#routerprovide). A setting several routes share is one of the Router they are on ([`Router.Use`](#routeruse), [`Router.Provide`](./providers.md#routerprovide), [`Router.Require`](./policies.md#routerrequire), and [`Router.Defaults`](#routerdefaults) for a `RouteOption`); the limits of the app are [`Options.Limits`](#options). Options apply in order, the route's own last, so the last one wins. A nil option panics (`an option is nil`).

The options by page:

| Option | What it does | Page |
|---|---|---|
| `MaxBody`, `BodyTimeout`, `MaxInFlight`, `MaxParts`, `AcceptUnknownMembers`, `RejectUnknownQueryKeys`, `AcceptUnknownQueryKeys` | the limits and mode of the body, and whether an unknown query key is refused or ignored | [input](./input.md#body-and-upload-options) |
| `Use`, `UseEach` | middleware, and middleware built from the route's identity | [middleware](./middleware.md#use) |
| `Returns` | the types an interface return may hold | [responses](./responses.md#returns) |
| `Summary`, `Description`, `Tag` | prose for the API document | [openapi](./openapi.md) |
| `MaxMessage`, `AllowOrigins`, `AllowAnyOrigin` | WebSocket limits and origins | [websocket](./websocket.md) |
| `OperationID`, `Undocumented`, `Deprecated` | the operation's id, whether it is documented, and whether it is deprecated | [openapi](./openapi.md#describing-an-operation) |


## Limits and compression

### `Limits`

```go
type Limits struct {
	MaxHead      int           // request head, 8 KiB; over it is a 431
	MaxFields    int           // header or Form fields, or members of a Query map, 100; over it is a 431 (413 for a Form, 400 for a map)
	MaxBody      int64         // request body per route, 1 MiB; over it is a 413
	HeadTimeout  time.Duration // time to read a head, 10 s
	BodyTimeout  time.Duration // time to read a body per route, 30 s; over it is a 408
	IdleTimeout  time.Duration // idle keep-alive, 60 s
	WriteTimeout time.Duration // write, 30 s
	MaxConns        int           // connections, 90% of the file descriptor limit
	MaxDepth        int           // JSON nesting, 64; over it is a 400
	MaxRefusedDrain int64         // unread body bytes drained after an early response or refusal, 256 KiB

	HandshakeTimeout time.Duration
	HandlerTimeout   time.Duration

	MaxMessage        int
	MessageTimeout    time.Duration
	ReassemblyBudget  int64
	SendQueue         int64
	SendBudget        int64
	MaxSocketsPerAddr int
	HeartbeatInterval time.Duration
	MissedPongs       int

	MaxFieldBytes    int
	MaxFormBytes     int
	UploadMemory     int64
	UploadDir        string
	UploadRetryAfter time.Duration
}
```

Limits are the limits of ADR 0024 that the app has. A zero field takes its default, a negative field makes `New` panic, and no limit can be switched off. The start-up log's `bites: settings` record has every limit, and lists in `custom` the ones that were given. The per-route ones (`MaxBody`, `BodyTimeout`) are also options of a route.

| Field | Default | When exceeded |
|---|---|---|
| `MaxHead` | 8 KiB | 431 |
| `MaxFields` | 100 | 431 for header fields, 413 for the fields of a a urlencoded `Form`, 400 for the members of a map in a `Query` with no `validate:"max=N"` tag |
| `MaxBody` | 1 MiB | 413 |
| `HeadTimeout` | 10 s | connection closed |
| `BodyTimeout` | 30 s | 408, connection closed |
| `IdleTimeout` | 60 s | connection closed |
| `WriteTimeout` | 30 s | connection closed (applies to every chunk of at most 64 KiB of a stream) |
| `MaxConns` | 90% of the process's file descriptor limit | not accepted: the engine stops calling accept, and says it is full in a Warn at most once a minute, with `connections` and `max_conns` |
| `MaxDepth` | 64 levels of JSON nesting | 400 |
| `MaxRefusedDrain` | 256 KiB of unread request body drained after an early response or refusal (time-bounded) | draining stops and the connection closes |
| `HandshakeTimeout` | 10 s, from accept to the end of a TLS handshake | connection closed |
| `HandlerTimeout` | 30 s, how long a typed route's handler may run when the route states no `Timeout`; a route with a `Body` or a `Form` gets its `BodyTimeout` on top | context cancelled with `context.DeadlineExceeded`, never early and on time, or at most an eighth of it late when several pass close together; an error or nothing returned after it is a 503, a success is kept and logged |
| `MaxMessage` | 64 KiB, one WebSocket message reassembled | socket closed with `CloseMessageTooBig` (1009) |
| `MessageTimeout` | 30 s, to finish a message that did not arrive whole | socket closed with `ClosePolicyViolation` (1008) |
| `ReassemblyBudget` | 64 MiB, all WebSockets together | the socket that would pass it is closed with `CloseTryAgainLater` (1013) |
| `SendQueue` | 1 MiB queued on one WebSocket | socket closed with `ClosePolicyViolation` (1008) |
| `SendBudget` | 64 MiB queued on all WebSockets and event readers | the socket holding the most is closed with `CloseTryAgainLater` (1013), or the event reader holding it is ended, and the frame is tried again once; the sender is closed when it holds the most itself |
| `MaxSocketsPerAddr` | 64 open WebSockets of one client address (`Request.ClientAddr`, an IPv6 address as its /64), on this instance | 429 before the upgrade, naming the limit |
| `HeartbeatInterval` | 30 s between pings | |
| `MissedPongs` | 2 pings in a row unanswered | socket closed with `ClosePolicyViolation` (1008) |
| `MaxFieldBytes` | 64 KiB, one text field of a multipart `Form` | 413 at the field |
| `MaxFormBytes` | 1 MiB, all the text of one multipart `Form` request | 413 at the field that passed it |
| `UploadMemory` | 32 MiB of multipart `Form` file bytes in memory, all requests together (one request keeps at most 256 KiB, fixed in code) | the file goes to a temporary file, with no answer |
| `UploadDir` | `os.TempDir()`, where those files go, unlinked | `New` panics when it does not exist or is not writable |
| `UploadRetryAfter` | 5 s, sent as `Retry-After` (rounded up to whole seconds, at least 1) on a 503 with `code: "upload_busy"` when `MaxInFlight` is reached | 503 with `code: "upload_busy"`, `Retry-After`, and connection closed |

A request head over `MaxHead` or `MaxFields`, and one the parser refuses, is answered problem+json whose `detail` is the reason, naming the limit and its number for a 431, and the connection closes. Each is a Warn with `status`, `reason`, `remote` and `suppressed`, at most one a minute for the 431s and one a minute for the others; the line holds nothing the client sent.

At most 20 errors are listed in a 400 and a message echoes at most 64 bytes of the client's value; these are fixed ([ADR 0012](../adr/0012-client-errors-are-400-problem-json.md)). An `Upload` route has no default `MaxBody` ([input](./input.md#upload)), and a multipart `Form` route has one derived from its types ([input](./input.md#a-multipart-form)); the 256 KiB and 32 MiB of `UploadMemory` are judgements, not measurements of a workload, and a spill directory on tmpfs is memory, which the start-up log warns about. The `MaxMessage` option sets the WebSocket limit for a route, and may not exceed `ReassemblyBudget`.

Guide: [limits and timeouts](../guide/limits.md). Decisions: [ADR 0024](../adr/0024-limits-are-on-by-default.md), [ADR 0037](../adr/0037-a-slow-reader-is-closed-not-buffered-forever.md), [ADR 0039](../adr/0039-heartbeats-run-on-one-timer-wheel.md), [ADR 0046](../adr/0046-websocket-origins-and-inbound-limits.md).

### `Compression`

```go
type Compression struct {
	MinSize  int
	Encoders []Encoder
}
```

Compression is what `Options.Compression` points to: nil is off, and `&Compression{}` is gzip alone. `MinSize` is the smallest body that is compressed, in bytes, 1 KiB when zero and never less. `Encoders` are the codings offered, in the server's order of preference, which decides between codings a client weighs alike (a browser sends `gzip, deflate, br, zstd`, all of weight 1): list the one that makes the smallest answer first, `brotli.Encoder(), zstd.Encoder(), bites.GzipEncoder()`. Empty is gzip alone.

### `Encoder`

```go
type Encoder interface {
	Coding() string
	Encode(dst, src []byte) []byte
}
```

An Encoder is one content coding the engine can compress an answer with: [`GzipEncoder`](#gzipencoder) from the core, `zstd.Encoder` and `brotli.Encoder` from the modules ([zstd](./zstd.md), [brotli](./brotli.md)). `Coding` is the token `Accept-Encoding` and `Content-Encoding` name it by, a lowercase token read once when `New` runs. `Encode` appends the compressed form of `src` to `dst` and returns it; it is called from many connections at once, and must keep neither slice past its return, because both are the engine's pooled buffers: the contract `io.Writer` states for its argument. An output that is not smaller than `src` is not sent; the body goes as it is. A panic in `Encode` is recovered, logged at Error with its stack, and the answer sent uncompressed. Decision: [ADR 0061](../adr/0061-compression-chooses-among-the-apps-encoders-by-the-clients-weights-then-the-apps-order.md).

### `GzipEncoder`

```go
func GzipEncoder() Encoder
```

GzipEncoder is the core's gzip: `compress/gzip` at `BestSpeed`, its writers pooled and never reaching user code. Its coding is `gzip`, and a client's `x-gzip` is read as gzip.

### `Decoder`

```go
type Decoder interface {
	Coding() string
	Decode(dst, src []byte, max int64) ([]byte, error)
}
```

A Decoder is one content coding the framework can decode a request body from, the counterpart of [`Encoder`](#encoder): [`GzipDecoder`](#gzipdecoder) from the core, `zstd.Decoder` and `brotli.Decoder` from the modules ([zstd](./zstd.md), [brotli](./brotli.md)). A route opts in with [`Decompress`](./input.md#decompress) and the app with `Options.Decompression`. `Coding` is the token `Content-Encoding` names it by, a lowercase token read once at Registration. `Decode` appends the decoded form of `src` to `dst` and returns it, and must stop as soon as the decoded body would be over `max` bytes, returning [`ErrDecodedTooLarge`](#errdecodedtoolarge): the framework counts the decoded size against `MaxBody`, never the compressed one, so a small body that expands a thousandfold is a 413 at the limit and not an allocation of its own size. Any other error means `src` is not valid in the coding, and is a 400. It is called from many connections at once and must keep neither slice past its return, because `src` is the request's own buffer. A panic in `Decode` is recovered and answered as a 400. Decision: [ADR 0044](../adr/0044-the-body-type-decides-how-a-body-is-read.md).

### `GzipDecoder`

```go
func GzipDecoder() Decoder
```

GzipDecoder is the core's gzip Decoder: `compress/gzip`, its readers pooled and never reaching user code. A body of several gzip members is decoded as one, as RFC 1952 says. Its coding is `gzip`.

### `ErrDecodedTooLarge`

```go
var ErrDecodedTooLarge error
```

ErrDecodedTooLarge is what a [`Decoder`](#decoder) returns when the decoded body would be over the `max` it was given. The framework answers it with a 413 naming the route's `MaxBody`.

### `MinCompressSize`

```go
const MinCompressSize = engine.CompressFloor
```

MinCompressSize is the floor of `Compression.MinSize` and its default: 1024 bytes.

## Clocks and naming

### `Clock`

```go
type Clock interface {
	// Now returns the current time.
	Now() time.Time
	// AfterFunc runs f once d has passed, on a goroutine of the clock's choosing; Stop on the
	// Timer it returns cancels a call that has not run.
	AfterFunc(d time.Duration, f func()) Timer
}
```

Clock reads the time and schedules a function (`Now` and `AfterFunc`); the app takes one in `Options.Clock` so a timeout is tested by moving time forward instead of waiting for it. The real clock is the default. `bitetest.Clock` is one that moves only when told to ([bitetest](./bitetest.md#bitetestclock)).

### `Timer`

```go
type Timer = interface{ Stop() bool }
```

Timer is a pending `Clock.AfterFunc`: `Stop` prevents the function from running and reports whether it stopped a call that had not run. `*time.Timer` is one. It names the interface literal, so a `Clock` an application writes declares `AfterFunc(d time.Duration, f func()) bites.Timer`, and its value is the engine's timer with no adapter.

### `NamingPolicy`

```go
type NamingPolicy func(goName string) string
```

NamingPolicy turns a Go field name into a wire name. One is chosen per app with `Options.Naming`. A name that no rule produces is the tag of its field: `query:"X-Total"`, `path:"id"`, `header:"X-Token"`, `cookie:"session"`, the tag being the exact wire name ([source tags](./input.md#source-tags)). Two fields of one struct with the same wire name are refused. A body type that carries `json` tags keeps them, and a tag wins over the policy.

### `CamelCase`

```go
func CamelCase(goName string) string
```

CamelCase is the lowerCamel naming policy: `ItemID` is `itemId`, `HTTPStatus` is `httpStatus`.

### `SnakeCase`

```go
func SnakeCase(goName string) string
```

SnakeCase is the default naming policy: `ItemID` is `item_id`, `HTTPStatus` is `http_status`, `UserIDs` is `user_ids`.

## Registration errors

### `RegistrationError`

```go
type RegistrationError struct {
	// Has unexported fields.
}
```

RegistrationError is one mistake of the registration: the panic value of a call that cannot work, and an element of [`RegistrationErrors`](#registrationerrors), which `Check` returns. Its text is the label, the reason, and where it was registered:

```text
GET /users/{id}: the pattern has {id}, but GetUser has no field tagged path:"id": add one, as ID string `path:"id"`
	registered at main.go:14
```

It is an error so that a test can recover it and read the text with `errors.As`; it is not recovered by the framework, because a program with a refused route is meant to stop. Every message is a row of the refusal table.

<!-- compiles: decls -->

```go
func refusedWith(register func(*bites.App)) (msg string) {
	defer func() {
		if r := recover(); r != nil {
			var re *bites.RegistrationError
			if err, ok := r.(error); ok && errors.As(err, &re) {
				msg = re.Error()
			}
		}
	}()
	register(bites.New())
	return ""
}
```

Decision: [ADR 0007](../adr/0007-mistakes-are-refused-at-registration.md).

### `RegistrationError.Error`

```go
func (e *RegistrationError) Error() string
```

Error returns the text: the label, the reason, a newline, a tab, and `registered at file.go:N`.

### `NewRegistrationError`

```go
func NewRegistrationError(msg string) *RegistrationError
```

NewRegistrationError returns a `*RegistrationError` carrying `msg`, so modules outside the core package report registration mistakes with the same `*RegistrationError` type that `errors.As` finds.

### `App.MapError`

```go
func (a *App) MapError(err error) *StatusError
```

MapError runs the app's `Options.ErrorMapper` on `err`, recovering and logging any panic as an HTTP route does, and returns the mapped `*StatusError` or nil when no mapper is set or it returns nil. Transport modules such as `modules/grpcbites` call it to apply the app's error mapper to handler errors.

### `App.TraceContext`

```go
func (a *App) TraceContext() TraceContext
```

TraceContext returns the W3C Trace Context setting configured in `Options.TraceContext`, so transport modules such as `modules/grpcbites` read incoming `traceparent` metadata or begin a root trace under the same rule as HTTP routes.

### `App.CallContext`

```go
func (a *App) CallContext(ctx context.Context, method, requestID string) (context.Context, func([]slog.Attr) []slog.Attr)
```

CallContext returns a child of `ctx` carrying the app's logger, clock, `method` and `requestID` so `Logger`, `Now`, `AddLogAttrs` and `middleware.RequestIDFrom` work in a transport module such as `modules/grpcbites` the way they do in an HTTP handler. Call the returned finish function when the call ends to append any attributes added with `AddLogAttrs` to `dst` and release the context's link to its parent.
