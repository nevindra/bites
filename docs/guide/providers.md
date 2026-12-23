# Providers

**Build a value an Input asks for, such as the authenticated user, with `app.Provide`.**

**Reference:** [Providers](../reference/providers.md) · **Design:** [Middleware and Providers](../design/middleware-and-providers.md)

A Provider is a function registered for a type. It fills an Input field of that type that has no source tag (`path`, `query`, `header`, `cookie`) and is not `Body` or `Form`.

The whole graph of Providers is checked at Registration. A missing Provider or a cycle is a panic at start-up, never a nil user in production.

The examples build the typical case: a credential from a header, and the user behind it. For sessions kept in a cookie, see [Session](./security.md#keeping-a-session).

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

A Provider is `func(ctx context.Context, d D) (T, error)`. `D` says what it needs:

| `D` | Meaning |
|---|---|
| a named type | one dependency: `func(ctx, c Credential) (User, error)` |
| an unnamed struct | a bundle, one exported field per dependency, matched by type: `struct{ Req bites.Request; Credential Credential }` |
| `struct{}` | needs nothing |
| `bites.Request` | the read-only view of the request (headers, cookies, `AddLogAttrs`); use it as the whole `D` when it is all the Provider needs |

A named type is one dependency and an unnamed struct is a bundle. So a Provider's `T` is a named type, and an unnamed struct is refused. If you write a named struct of dependencies and nothing provides it, the refusal says to write it as an unnamed struct in the parameter.

## Reading the authenticated user from a header

Register a Provider with [`app.Provide`](../reference/providers.md#appprovide), then put a field of the provided type in the Input. A plain function works for a Provider that needs nothing. A method on the service that owns the lookup works for one that does, registered as a method value like a handler.

<!-- compiles: decls -->
```go
func credentialFromHeader(ctx context.Context, token bites.BearerCredential) (Credential, error) {
	return Credential{Token: string(token)}, nil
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

The framework runs the Provider and stores the value in the `User` field, beside the tagged fields. A caller with a credential gets its answer. One without is refused before the handler:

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
WWW-Authenticate: Bearer realm="api"

{"title":"Unauthorized","status":401,"detail":"a Bearer token is required","code":"unauthorized"}
```

**Log attributes:** `d.Req.AddLogAttrs(slog.String("user", name))` puts the user on the line the [access log](./first-party-middleware.md#logging-each-request) writes. The access log is an [Observer](./observability.md) that writes when the request has ended, after every Provider has run.

**Common credentials:** `credentialFromHeader` asks for a [`bites.BearerCredential`](../reference/providers.md#bearercredential). The framework reads the header, answers the 401 with its challenge when there is none, and adds the scheme to the API document. A `bites.BasicCredential`, or a field `bites.APIKeyCredential` tagged `header:"X-API-Key"`, works the same way. The Provider decides whether the credential is good. See [Authentication](./security.md#authentication).

## Depending on another Provider

Dependencies are matched by type. `FromCredential` declares `Credential Credential` in its bundle, so the framework runs the `Credential` Provider first and copies its value into that field. The fields must be exported. Their names are free.

A Provider that refines a value provides a distinct type. A Provider of `User` cannot need a `User`; that is a cycle the constructor refuses. To ask whether a user is an administrator, provide `Admin` from `User`:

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

A Provider reads a header, a cookie or a query value through a field of its bundle, with the tag an Input field has.

- The field is decoded and checked before the Provider runs, with the same rules and defaults (`validate`, `pattern`, `default`).
- A missing or malformed value is the 400 that names it.
- The [OpenAPI document](./openapi.md) states it as a parameter of every route that runs the Provider.

`req.Header(...)` still works. Use a tagged field for a value the Provider needs, so the client is told when it is missing.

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

{"title":"Bad Request","status":400,"detail":"header.X-Tenant: required","errors":[{"location":"header.X-Tenant","message":"required","rule":"required"}]}
```

The body belongs to the Input. A `Body` or `Form` field in a Provider's dependencies is refused, since a Provider runs on routes whose bodies differ. A `path` tag is allowed only on a Router's Provider, for a wildcard of the Router's prefix: see [An object in the path](./policies.md#an-object-in-the-path). Elsewhere, ask for the value in the Input, or send it in a header.

A `query` tag is the one exception, on routes a browser opens without a header of its own: a WebSocket route, and a route that answers `Events`, which `EventSource` opens. There a Provider may read a ticket from the query, as [WebSockets](./websockets.md#a-browser-and-its-credential) shows. On any other route a Provider's `query` field is refused, naming the route.

A header the Input also has is decoded twice, once for each. The document lists the parameter once.

## The client's address

A handler that only needs the address takes `Request bites.Request` in its Input, with no Provider. [`Request.ClientAddr`](../reference/middleware.md#requestclientaddr) is the caller's address. It honours [`Options.TrustedProxies`](../reference/app.md#options): behind a trusted proxy it is the address the proxy forwarded, else the peer's.

<!-- compiles: decls -->
```go
type ClientIP struct{ Addr netip.Addr }

func clientIP(ctx context.Context, req bites.Request) (ClientIP, error) {
	return ClientIP{Addr: req.ClientAddr()}, nil
}
```

Write a Provider when another Provider or a policy needs a type of your own. Register it with `app.Provide(clientIP)`. A request with no usable address gets the zero `netip.Addr`.

## Providing for a Router

A Provider covers the scope it is registered in: the whole app, or a Router and the groups made from it. [`Router.Provide`](../reference/providers.md#routerprovide) registers for a Router.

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

`/admin/purge` is covered by `users.Admin`. `/hello` has a Provider of its own that no other route sees. `/me` has neither, so a route whose Input asks for `Admin` outside that Router is refused by `App.Check`.

Providers of an outer scope are visible inside it, so the admin routes read the app's `User` Provider without registering it again.

A type has one Provider in a scope:

- A second `Provide` of a type on the same Router is refused.
- `Router.Provide` of a type the app or an enclosing Router provides replaces it for the Router's routes and the groups made from it. `Check` logs the replacement at Info with both lines.
- Providers that need the type, wherever registered, receive the replacement on the routes it covers.

<!-- compiles-with: var internalKey bites.Secret -->
<!-- compiles: body -->
```go
users := &Users{}
app.Provide(credentialFromHeader)
app.Provide(users.FromCredential)

internal := app.Require(bites.APIKey("X-Internal-Key", internalKey)).Group("/internal")
internal.Provide(func(ctx context.Context, d struct{}) (User, error) {
	return User{Name: "internal"}, nil
})
internal.Get("/me", whoAmI)
```

Under `/internal`, `User` no longer comes from a credential, and the `Credential` Provider does not run there at all. A test uses the same call to put a fake user in place of the real one.

## Requiring the user on every route

A Provider runs only where an Input or a policy asks for its type. To require the user on every route of a Router, ask with a policy. A handler that wants the user still asks in its Input, and the Provider runs once a request.

<!-- compiles: body -->
```go
users := &Users{}
app.Provide(credentialFromHeader)
app.Provide(users.FromCredential)

signedIn := app.Require(bites.Authenticated[User]())
signedIn.Get("/me", whoAmI)
```

See [Policies](./policies.md).

## What is refused at Registration

Every way to build the graph wrongly is a panic naming the route, the field and the line:

```text
GET /me: WhoAmI.User has no source: give it a path, query, header or cookie tag, name it Body or Form, or provide its type User with app.Provide
	registered at main.go:21
```

```text
GET /x: the Providers form a cycle: WithA.A needs PA (at main.go:12) needs PB (at main.go:13) needs PA
```

Everything refused:

- a field of a type no Provider covers on that route, and a Provider whose dependency no Provider covers, naming the chain;
- Providers that need each other (a cycle), and a Provider that needs its own type;
- a `D` that is a type no Provider provides (`int`), an unexported field of a bundle, and a nil function;
- a `path` tag the Router's prefix does not hold (or on `app.Provide`), a `Path`, `Form` or `Body` field and a section of the earlier form (`Header struct{...}`) in a Provider's dependencies, a tag a dependency does not read, and a `query` field on a route that is not a WebSocket route or an event stream;
- an `APIKeyCredential` with no tag, tagged `query`, or asked for as the whole `D`;
- a `T` that is an unnamed struct, `Request`, a credential type or an `Opt`;
- a second Provider of a type in the same scope, naming where the first was registered;
- a route that needs more than 16 Providers and policies;
- `Provide` after `Check`, because the routes were compiled without it.

## When a Provider runs, and what an error from it does

A Provider runs once a request, and only when the route needs it. A route whose Input has no field of the type does not run that type's Provider. Two Providers that need `Credential` share one run, and so do two alternatives of an [`AnyOf`](../reference/policies.md#anyof).

The order is decided at Registration: after the app's and the Router's middleware, before the Input is decoded.

1. The Providers the route's policies need run first, then the policies.
2. Among the Input's Providers, those that read a credential run before the others.
3. The others run in the order of the fields that ask for them, each after the Providers it needs.

So a request with no credential is the 401 whatever the order of the Input's fields. A tenant read from a header and a `User` from a token, on one request with neither, answers the 401. A `User` field and a malformed body on one request answer the 401 and never the 400. A Provider that does a database lookup is not run for a request a middleware refused.

**Errors:** an error from a Provider is the answer. The handler does not run, and the error becomes a problem+json like a handler's:

- [`Unauthorized`](../reference/errors.md#unauthorized) and [`Forbidden`](../reference/errors.md#forbidden) for who the caller is.
- [`ServiceUnavailable`](../reference/errors.md#serviceunavailable) for a directory that is down.
- Any other error is a 500 that does not leak its text. See [errors](./errors.md).

A panic in a Provider is a 500 too, and the connection serves its next request.

**Not signed in:** "not signed in" and "signed in wrongly" are different, and `Opt[T]` tells them apart. A field `Opt[User]` is filled when the Provider of `User` answers. It is left absent when the Provider's error wraps `bites.ErrNoCredential`. Any other error is the answer. A Provider that finds no credential says so:

<!-- compiles: decls -->
```go
func userFromCookie(ctx context.Context, req bites.Request) (User, error) {
	if _, ok := req.Cookie("sid"); !ok {
		return User{}, fmt.Errorf("%w: %w", bites.ErrNoCredential, bites.Unauthorized("sign in first"))
	}
	return User{Name: "ada"}, nil // look the session id up here
}

type Feed struct {
	Viewer bites.Opt[User]
}
```

A route that asks for `User` gets the 401. A route that asks for `Opt[User]` serves the signed-out page. A cookie that is present and wrong is a 401 on both.

A provided field leaves no trace in the [OpenAPI document](./openapi.md): it is neither a parameter nor a body. What a Provider reads through its tagged fields is a parameter of each route that runs it.

## Cost

Providers add no allocation. A route with any number of them costs the **2** allocations of a plain typed request.

Each Provider's value and dependency struct live on the stack, in a frame that stays while the later Providers and the handler run below it. A Provider that reads a header or a cookie field is 2 as well: the values are decoded into the request's slab, as the Input's are.

A route runs at most **16** Providers and policies.
