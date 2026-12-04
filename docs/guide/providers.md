# Providers

**A Provider builds a value your Input asks for, such as the authenticated user, so a handler receives it ready and a request that cannot have it is answered before the handler runs.**

**Reference:** [Providers](../reference/providers.md) · **Design:** [Middleware and Providers](../design/middleware-and-providers.md)

A Provider is a function registered for a type. An Input field of that type, which has no source tag (`path`, `query`, `header`, `cookie`) and is not `Body` or `Form`, is filled by it. The whole graph of Providers is checked at Registration, so a missing one or a cycle is a panic at start-up and never a nil user in production ([ADR 0023](../adr/0023-provided-sections-are-checked-at-registration.md)). The examples build the typical case: a credential from a header, and the user behind it. For sessions kept in a cookie, see [Session](./security.md#keeping-a-session).

<!-- compiles: decls -->
```go
type Credential struct{ Token string }

type User struct{ Name string }

type Admin struct{ Name string }

// Directory stands in for a database pool.
type Directory interface {
	Find(ctx context.Context, token string) (name string, admin bool, ok bool)
}

// Users is the service that owns the lookup; its methods are the Providers.
type Users struct {
	dir Directory
}

type Greeting struct {
	Name string
}
```

## What a Provider needs

**A Provider is `func(ctx context.Context, d D) (T, error)`, and `D` says what it needs in the way that reads most plainly.** A named type is one dependency, so a Provider of the user from a credential is `func(ctx, c Credential) (User, error)`. Several dependencies are an unnamed struct, one exported field each, matched by type: `struct{ Req bites.Request; Credential Credential }`. A Provider that needs nothing takes `struct{}`. `bites.Request` is the read-only view of the request (its headers, its cookies, `AddLogAttrs`); ask for it as the whole `D` when it is all the Provider needs.

**The rule that keeps this unambiguous: a named type is one dependency, and an unnamed struct is a bundle.** A Provider's `T` is therefore a named type; one that is an unnamed struct is refused. If you write a named struct of dependencies and nothing provides it, the refusal says to write it as an unnamed struct in the parameter.

## Reading the authenticated user from a header

**Register a Provider with [`app.Provide`](../reference/providers.md#appprovide), then put a field of the provided type in the Input.** Any function of that shape is a Provider: a plain function for one that needs nothing, and a method on the service that owns the lookup for one that does, registered as a method value exactly as a handler is ([ADR 0014](../adr/0014-services-are-plain-go-values.md)).

<!-- compiles: decls -->
```go
func credentialFromHeader(ctx context.Context, req bites.Request) (Credential, error) {
	token := strings.TrimPrefix(req.Header("Authorization"), "Bearer ")
	if token == "" {
		return Credential{}, bites.Unauthorized("no credential")
	}
	return Credential{Token: token}, nil
}

func (u *Users) FromCredential(ctx context.Context, d struct {
	Req        bites.Request
	Credential Credential
}) (User, error) {
	name, _, ok := u.dir.Find(ctx, d.Credential.Token)
	if !ok {
		return User{}, bites.Unauthorized("unknown credential")
	}
	d.Req.AddLogAttrs(slog.String("user", name))
	return User{Name: name}, nil
}

type WhoAmI struct {
	User  User
	Shout bites.Opt[bool] `query:"shout"`
}

func whoAmI(ctx context.Context, in WhoAmI) (Greeting, error) {
	if in.Shout.Or(false) {
		return Greeting{Name: strings.ToUpper(in.User.Name)}, nil
	}
	return Greeting{Name: in.User.Name}, nil
}
```

<!-- compiles: body -->
```go
var dir Directory // the application's own lookup
users := &Users{dir: dir}
app.Provide(credentialFromHeader)
app.Provide(users.FromCredential)
app.Public().Get("/me", whoAmI)
```

The `User` field is not read from the request: the framework runs the Provider and stores the value in it, beside the tagged fields the Input also has. A caller with a credential gets its answer, and one without is refused before the handler:

```http
GET /me HTTP/1.1
Host: api.example.com
Authorization: Bearer abc123

HTTP/1.1 200 OK
Content-Type: application/json

{"name":"ada"}
```

```http
GET /me HTTP/1.1
Host: api.example.com

HTTP/1.1 401 Unauthorized
Content-Type: application/problem+json

{"title":"Unauthorized","status":401,"detail":"no credential"}
```

**A Provider can add to the request's log record.** `d.Req.AddLogAttrs(slog.String("user", name))` above puts the user on the line the [access log](./first-party-middleware.md#logging-each-request) writes: the access log is an [Observer](./observability.md) that writes when the request has ended, after every Provider has run.

**The framework reads the three common credentials for you.** A Provider that asks for a `bites.BearerCredential`, a `bites.BasicCredential`, or a field `bites.APIKeyCredential` tagged `header:"X-API-Key"` gets the token parsed, the 401 with its challenge when there is none, and the scheme in the API document; it decides whether the credential is good. See [Authentication](./security.md#authentication).

## Depending on another Provider

**A Provider's dependencies are matched by type.** `FromCredential` declares `Credential Credential` in its bundle, so the framework runs the `Credential` Provider first and copies its value into that field. The fields must be exported, and their names are free: only the types matter.

**A Provider that refines a value provides a distinct type.** A Provider of `User` cannot need a `User`, which is a cycle the constructor refuses. To ask "is this user an administrator", provide `Admin` from `User`:

<!-- compiles: decls -->
```go
func (u *Users) Admin(ctx context.Context, user User) (Admin, error) {
	_, admin, ok := u.dir.Find(ctx, user.Name)
	if !ok || !admin {
		return Admin{}, bites.Forbidden("administrators only")
	}
	return Admin{Name: user.Name}, nil
}

type Locale struct{ Tag string }

func localeFromHeader(ctx context.Context, req bites.Request) (Locale, error) {
	return Locale{Tag: req.Header("Accept-Language")}, nil
}

type Hello struct {
	Locale Locale
}

func greet(ctx context.Context, in Hello) (Greeting, error) {
	return Greeting{Name: "hello in " + in.Locale.Tag}, nil
}

type Purge struct {
	Admin Admin
}

func purge(ctx context.Context, in Purge) (Greeting, error) {
	return Greeting{Name: in.Admin.Name}, nil
}
```

A route that asks for `Admin` runs the `Credential`, `User` and `Admin` Providers in that order. A route that asks for both `User` and `Admin` runs the `Credential` Provider once.

## Reading a header the Provider needs

**A Provider reads a header, a cookie or a query value through a field of its bundle with the tag an Input field has.** The field is decoded and checked before the Provider runs with the same rules and defaults (`validate`, `pattern`, `default`), a missing or malformed value is the 400 that names it, and the [OpenAPI document](./openapi.md) states it as a parameter of every route that runs the Provider. `req.Header(...)` still works; the tagged field is for a value the Provider needs, so the client is told when it is missing.

<!-- compiles: decls -->
```go
type Tenant struct{ Slug string }

type TenantSlug string

func tenantFromHeader(ctx context.Context, d struct {
	XTenant TenantSlug `header:"X-Tenant" validate:"min=2,max=20"`
}) (Tenant, error) {
	return Tenant{Slug: string(d.XTenant)}, nil
}
```

A route whose Input asks for `Tenant`, with no `X-Tenant` sent, is answered before the Provider and the handler run:

```http
HTTP/1.1 400 Bad Request
Content-Type: application/problem+json

{"title":"Bad Request","status":400,"errors":[{"location":"header.X-Tenant","message":"required","rule":"required"}]}
```

The path and the body are the Input's: a `path` tag, or a `Body` or `Form` field, in a Provider's dependencies is refused, since a Provider runs on routes whose paths and bodies differ. Ask for the value in the Input, or send it in a header. A `query` tag is the one exception, on the routes a browser opens without a header of its own (a WebSocket route, and a route that answers `Events`, which `EventSource` opens): there a Provider may read a ticket from the query, as [WebSockets](./websockets.md#a-browser-and-its-credential) shows; on any other route a Provider's `query` field is refused, naming the route. A header the Input also has is decoded twice, once for each; the document lists the parameter once.

## Providing for a Router

**A Provider covers the scope it is registered in: the whole app, or a Router and the groups made from it.** [`Router.Provide`](../reference/providers.md#routerprovide) registers for a Router.

<!-- compiles: body -->
```go
users := &Users{}
app.Provide(credentialFromHeader)
app.Provide(users.FromCredential)

admin := app.Public().Group("/admin")
admin.Provide(users.Admin)
admin.Post("/purge", purge)

hello := app.Public().Group("/hello")
hello.Provide(localeFromHeader)
hello.Get("", greet)

app.Public().Get("/me", whoAmI)
```

`/admin/purge` is covered by `users.Admin`, `/hello` has a Provider of its own that no other route sees, and `/me` has neither: a route whose Input asks for `Admin` outside that Router is refused by `App.Check`. Providers of an outer scope are visible inside it, so the admin routes read the app's `User` Provider without registering it again.

**A type has one Provider in a scope, and a Router's replaces the app's for its routes.** A second `Provide` of a type on the same Router is refused. `Router.Provide` of a type the app or an enclosing Router provides replaces it for the Router's routes and the groups made from it, and `Check` logs the replacement at Info with both lines. The Providers that need the type, wherever they were registered, receive the replacement on the routes it covers.

<!-- compiles: body -->
```go
users := &Users{}
app.Provide(credentialFromHeader)
app.Provide(users.FromCredential)

internal := app.Public().Group("/internal")
internal.Provide(func(ctx context.Context, req bites.Request) (User, error) {
	return User{Name: "service:" + req.Header("X-Service")}, nil
})
internal.Get("/me", whoAmI)
```

Under `/internal`, `User` no longer comes from a credential, and the `Credential` Provider does not run there at all. A test uses the same call to put a fake user in place of the real one.

## A session on every route, and the user in the handlers that ask

**To authenticate every route and still hand the user to a handler, split the two jobs: one [`UseEach`](../reference/app.md#appuseeach) guard proves who is calling and passes the proof on in the context, and a Provider reads it for the Inputs that ask.** A Provider registered alone is the other way round, authentication only where an Input has a field for it, and a route whose Input has no such field is open. The guard is the shape that leaves no route out ([ADR 0048](../adr/0048-groups-and-the-order-things-run-in.md)); the Provider is what keeps the handler's signature honest ([ADR 0023](../adr/0023-provided-sections-are-checked-at-registration.md)). The context the guard gives to `next.Call` is the one the Providers and the handler receive, because the guard runs before them.

<!-- compiles: decls -->
```go
// Account is who the guard proved.
type Account struct{ ID, Name string }

type accountKey struct{}

// authenticate checks the credential; the application's own lookup goes here.
func authenticate(ctx context.Context, req bites.Request) (Account, error) {
	id := req.Header("X-Session")
	if id == "" {
		return Account{}, bites.Unauthorized("not signed in")
	}
	return Account{ID: id, Name: "ada"}, nil
}

// requireSession is the function given to UseEach. It is called for every route, so a route
// is guarded unless this function says otherwise, by name.
func requireSession(r bites.RouteInfo) (bites.Middleware, error) {
	if r.OperationID == "login" || r.Builtin == bites.BuiltinOpenAPI {
		return nil, nil // the few public routes, and the API document by its built-in name
	}
	return bites.MiddlewareFunc(func(ctx context.Context, req bites.Request, next bites.Next) (bites.Response, error) {
		acct, err := authenticate(ctx, req)
		if err != nil {
			return bites.Response{}, err // a 401 here, before any Provider or the handler
		}
		return next.Call(context.WithValue(ctx, accountKey{}, acct)), nil
	}), nil
}

// accountFromContext is the Provider: it does not authenticate, it reads what the guard proved.
func accountFromContext(ctx context.Context, _ struct{}) (Account, error) {
	acct, ok := ctx.Value(accountKey{}).(Account)
	if !ok {
		return Account{}, bites.Unauthorized("not signed in") // an exempt route that asked for a user
	}
	return acct, nil
}

type MeInput struct{ Account Account }

func me(ctx context.Context, in MeInput) (Greeting, error) { return Greeting{Name: in.Account.Name}, nil }

func login(ctx context.Context, in struct{}) (bites.NoContent, error) { return bites.NoContent{}, nil }
```

<!-- compiles: body -->
```go
app.UseEach(requireSession) // before the first route, and before OpenAPI
app.Provide(accountFromContext)
app.Public().OpenAPI("/openapi.json", bites.Info{Title: "Users", Version: "1"})
app.Public().Post("/login", login, bites.OperationID("login"))
app.Public().Get("/me", me)
```

Three things make this the whole answer. **A route nobody remembered is guarded**: `requireSession` returns a middleware for everything but the names it exempts, so a route added next year is behind the session without anyone editing the guard, and one that should be public is a line in the exempt test that a reviewer reads. **The routes the app registers for itself are in the list**: `OpenAPI` and `ServeMetrics` are passed to the function with `Builtin` set to `"openapi"` or `"metrics"`, so the example above serves the document openly on purpose, and a guard that did not mention it would answer 401 for it (and a function that refuses what it does not know would stop the program at start, naming it). The health paths of `Options.Health` are not passed: they are answered before routing and need no credential, which is what a load balancer's probe has. **The user reaches only the handlers that ask**: `/ping`, with no `Account` in its Input, never runs the Provider, and costs what a route with the guard costs. A Provider that finds no user in the context answers 401, which only an exempt route that asks for one can reach.

The guard sees a request before the Input is decoded, so it can read headers and cookies and not a path parameter or a body; a rule that depends on them (the owner of the order in the path) is checked in the Provider or the handler, with the proof already on the context. A guard's refusal (the 401 above) is a returned error, answered as problem+json like any other ([errors](./errors.md)).

## What is refused at Registration

**Every way to build the graph wrongly is a panic naming the route, the field and the line.** Each refusal is a row of the refusal table ([ADR 0007](../adr/0007-mistakes-are-refused-at-registration.md)):

```text
GET /me: WhoAmI.User is not a section (Path, Query, Header, Cookie, Form or Body), and no Provider of User covers this route; provide it with app.Provide
	registered at main.go:21
```

```text
GET /x: the Providers form a cycle: WithA.A needs PA (at main.go:12) needs PB (at main.go:13) needs PA
```

The full list:

- a field of a type no Provider covers on that route, and a Provider whose dependency no Provider covers, naming the chain;
- Providers that need each other (a cycle), and a Provider that needs its own type;
- a `D` that is a type no Provider provides (`int`), an unexported field of a bundle, and a nil function;
- a `path` tag, a `Path`, `Form` or `Body` field and a section of the earlier form (`Header struct{...}`) in a Provider's dependencies, a tag a dependency does not read, and a `query` field on a route that is not a WebSocket route or an event stream;
- an `APIKeyCredential` with no tag, tagged `query`, or asked for as the whole `D`;
- a `T` that is an unnamed struct, `Request`, a credential type or an `Opt`;
- a second Provider of a type in the same scope, naming where the first was registered;
- a route that needs more than 16 Providers and policies;
- `Provide` after `Check`, because the routes were compiled without it ([ADR 0048](../adr/0048-groups-and-the-order-things-run-in.md)).

## When a Provider runs, and what an error from it does

**A Provider runs once a request, and only when the route needs it.** A route whose Input has no field of the type does not run that type's Provider, and two Providers that need `Credential` share one run. The order is decided at Registration: after the app's and the Router's middleware, before the Input is decoded ([ADR 0048](../adr/0048-groups-and-the-order-things-run-in.md)). The Providers the route's policies need run first, then the policies; among the Input's Providers, those that read a credential run before the others, so a request with no credential is the 401 whatever the order of the Input's fields; the others run in the order of the fields that ask for them, each after the Providers it needs. A tenant read from a header and a `User` from a token, on one request with neither, answers the 401. A `User` field and a malformed body on one request therefore answers the 401 and never the 400, and a Provider that does a database lookup is not run for a request a middleware refused.

**An error from a Provider is the answer.** The handler does not run, and the error is turned into a problem+json like a handler's: [`Unauthorized`](../reference/errors.md#unauthorized) and [`Forbidden`](../reference/errors.md#forbidden) for who the caller is, [`ServiceUnavailable`](../reference/errors.md#serviceunavailable) for a directory that is down, and any other error a 500 that does not leak its text ([ADR 0049](../adr/0049-errors-are-found-with-errors-as-and-timeouts-wait.md); see [errors](./errors.md)). A panic in a Provider is a 500 too, and the connection serves its next request.

**"Not signed in" and "signed in wrongly" are different, and `Opt[T]` tells them apart.** A field `Opt[User]` in an Input is filled when the Provider of `User` answers, and left absent when its error wraps `bites.ErrNoCredential`; any other error is the answer. A Provider of the application's that finds no credential says so:

<!-- compiles: decls -->
```go
func userFromCookie(ctx context.Context, req bites.Request) (User, error) {
	if _, ok := req.Cookie("sid"); !ok {
		return User{}, fmt.Errorf("%w: %w", bites.ErrNoCredential, bites.Unauthorized("sign in first"))
	}
	return User{Name: "ada"}, nil
}

type Feed struct {
	Viewer bites.Opt[User]
}
```

A route that asks for `User` gets the 401; a route that asks for `Opt[User]` serves the signed-out page; a cookie that is present and wrong is a 401 on both.

A provided field leaves no trace in the [OpenAPI document](./openapi.md): it is neither a parameter nor a body. What a Provider reads through its tagged fields is a parameter of each route that runs it.

## Cost

**Providers add no allocation: a route with any number of them costs the 2 allocations of a plain typed request.** Each Provider's value and dependency struct live on the stack, in a frame that stays while the later Providers and the handler run below it ([ADR 0003](../adr/0003-the-trade-budget.md), the row for provided types). A Provider that reads a header or a cookie field is 2 as well: the values are decoded into the request's slab, as the Input's are. A route runs at most 16 Providers and policies.
