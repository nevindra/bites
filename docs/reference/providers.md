# Providers

**The functions that fill the untagged fields of an Input (those with no `path`, `query`, `header`, `cookie`, `form` tag and not named `Body` or `Form`), registered on the app, a group or a route, and checked at Registration.**

**Guide:** [providers](../guide/providers.md) · **Design:** [middleware and Providers](../design/middleware-and-providers.md)

Besides its tagged fields and its `Body` and `Form`, an Input may have fields of a type that a Provider fills: a function from the request view to that type or an error. The usual case is the authenticated user: `Auth User` in an Input is filled by the Provider registered for `User`. A Provider is a function the application registers; it reaches Postgres or a token key through whatever it closes over, as a handler does through its struct ([ADR 0014](../adr/0014-services-are-plain-go-values.md)). The framework injects nothing else.

A Provider has the shape `func(ctx context.Context, req Request, deps D) (T, error)`:

- `T` is the type it provides. It must be a distinct type for each Provider; a Provider that refines a value provides a new type, such as `Admin` from `User`.
- `D` is a struct whose exported fields are the other provided types it needs, filled before the Provider runs, or `struct{}` when it needs none. `T` and `D` are inferred from the function. A field of `D` named `Header` or `Cookie` is a section instead, a struct decoded and checked as the Input's is before the Provider runs (a missing or malformed value is the 400 naming it), and stated in the API document as a parameter of every route that runs the Provider. A `Query` field is a section too, on a WebSocket route or a route that answers `Events` only, since a browser opens those without a header of its own; on any other route it is refused (`GET /x: WithA: Provide[PA] reads a Query section, which a Provider may read only on a route a browser opens without headers of its own, a WebSocket route or one that answers Events: elsewhere send the value in a header, or ask for it in the Input`), and a strict query lets its keys through. A `Path` or `Body` field of `D` is refused (`app: Provide[PA]: the dependency Path is a section a Provider cannot read; a Provider reads a Header, a Cookie or (on a route a browser opens without headers) a Query section, and the path and the body are the Input's: ask for the value in the Input, or give the Provider a Header`), and so is a section that is not a struct (`app: Provide[PA]: the dependency Header is a section and must be a struct, not string`).
- `req` is the read-only request view of [middleware](./middleware.md#request). `Request.AddLogAttrs` records what the Provider found for the access log.
- An error it returns is the answer, like a handler's (a `Unauthorized` is a 401, a `Forbidden` a 403), and the handler does not run. A panic in one is the engine's 500.

A Provider runs only when the route's Input, or a Provider it needs, names its type, so a costly one is paid only by the routes that ask for it, and at most once a request. It runs after the group and route middleware and before the Input is decoded. A route runs at most 16 Providers. A route with Providers is served through the middleware chain even when it has no middleware.

Scopes: a Provider registered on the app covers every route; on a group, every route in it and in the groups made in it; as an option on a route, that route. Each route resolves one list, nearest scope first, at Registration, and a Provider's own dependencies resolve from that same list, so one request never holds two different `User` values. A second Provider of a type where one already covers the scope is refused; `Override` replaces one, for a scope and everything inside it, and is refused when there is nothing to replace.

An optional credential: a field or a dependency of type `Opt[T]` that no Provider of `Opt[T]` covers resolves to the optional form of the route's Provider of `T` when that one is an auth Provider ([`AnyAuth`](./security.md#anyauth) has the rule), which runs only when the request carries its credential and leaves the `Opt` absent otherwise ([ADR 0023](../adr/0023-provided-sections-are-checked-at-registration.md), [ADR 0069](../adr/0069-the-api-document-states-what-a-routes-providers-and-middleware-ask-and-answer-and-a-route-can-be-left-out.md)).

Allocations: a typed POST whose Input asks for provided types is 2, at any depth of the graph, with a Provider that reads its own `Header` section, and with or without middleware ([ADR 0003](../adr/0003-the-trade-budget.md)).

<!-- compiles: decls -->

```go
type Session struct{ Token string }

type User struct{ ID int64 }

type Admin struct{ User User }

func session(ctx context.Context, req bites.Request, _ struct{}) (Session, error) {
	tok := req.Header("Authorization")
	if tok == "" {
		return Session{}, bites.Unauthorized("sign in first")
	}
	return Session{Token: tok}, nil
}

func user(ctx context.Context, req bites.Request, deps struct{ Session Session }) (User, error) {
	req.AddLogAttrs(slog.String("token_len", strconv.Itoa(len(deps.Session.Token))))
	return User{ID: 1}, nil
}

func admin(ctx context.Context, req bites.Request, deps struct{ User User }) (Admin, error) {
	if deps.User.ID != 1 {
		return Admin{}, bites.Forbidden("admins only")
	}
	return Admin{User: deps.User}, nil
}

type DeleteAccount struct {
	ID    int64 `path:"id"`
	Admin Admin
}

func deleteAccount(ctx context.Context, in DeleteAccount) (bites.NoContent, error) {
	return bites.NoContent{}, nil
}

// adminOnly is the route's policy (ADR 0102): asking for the Admin is the check, since its
// Provider answers 403 to a user who is not one.
func adminOnly(context.Context, bites.Request, struct{ Admin Admin }) error { return nil }
```

<!-- compiles: body -->

```go
app = bites.New()
app.Provide(session)
app.Provide(user)
app.Provide(admin)
app.Require(bites.Allow(adminOnly)).Delete("/accounts/{id}", deleteAccount)
```

What Registration refuses, as rows of the refusal table (the label is `app`, `router (made at file.go:N)` or the route, and the line `registered at file.go:N` follows):

| Mistake | Message |
|---|---|
| an untagged field that no Provider covers | `GET /x: WithAuth.Auth is not a section (Path, Query, Header, Cookie, Form or Body), and no Provider of string covers this route` |
| a Provider needs a type no Provider covers | `GET /x: WithA.A needs PA (at file.go:N) needs PB, and no Provider of PB covers this route` |
| Providers that need each other | `GET /x: the Providers form a cycle: WithA.A needs PA (at file.go:N) needs PB (at file.go:N) needs PA` |
| a Provider that needs its own type | `app: Provide[PA]: the Provider of PA needs PA, which is a cycle; a Provider that refines a value provides a distinct type, such as Admin from User` |
| dependencies that are not a struct | `app: Provide[PA]: the Provider's dependencies are int; they must be a struct whose fields are the provided types it needs, or struct{} when it needs none` |
| an unexported dependency | `app: Provide[PA]: the dependency b is unexported, so nothing can fill it` |
| a nil Provider | `app: Provide[PA]: the Provider is nil` |
| a second Provider of a type in one scope | `app: Provide[PA]: this scope already has a Provider of PA (at file.go:N); a scope has one Provider for a type` (`router (made at file.go:N): Provide[PA]: ...` on a Router) |
| a `Provide` option of a type an enclosing scope provides | `GET /g/x: Provide[PA]: an enclosing scope already has a Provider of PA (at file.go:N); use Override[PA] to replace it for this scope and those inside it` (a Router's `Provide` replaces it instead, and `Check` logs the replacement) |
| an `Override` option with nothing to replace | `GET /x: Override[PA]: no enclosing scope has a Provider of PA to replace; use Provide[PA]` |
| a route that needs more than 16 Providers | `GET /x: Many needs 17 Providers; a route runs at most 16` |
| an `Opt[T]` whose `T` has a Provider that reads no credential the framework knows | `GET /x: MaybeWho.P is not a section (Path, Query, Header, Cookie, Form or Body), and no Provider of Opt[Principal] covers this route; the Provider of Principal (at file.go:N) does not read a credential the framework knows, so it has no optional form: make it with BearerAuth, BasicAuth, APIKeyAuth, CustomAuth or AnyAuth, or provide Opt[Principal] itself` |
| a route that needs `T` and `Opt[T]` | `GET /x: BothWho needs both Principal and Opt[Principal], so the credential is required on this route: ask for Principal` |
| `Provide` after `Check` | `app: Provide is called after Check, which has compiled every route already: call it before Check, ListenAndServe, Serve or bitetest.Start` |

Guide: [providers](../guide/providers.md). Decisions: [ADR 0023](../adr/0023-provided-sections-are-checked-at-registration.md), [ADR 0048](../adr/0048-groups-and-the-order-things-run-in.md).

## The option and the function

### `Provide`

```go
func Provide[T, D any](fn func(context.Context, Request, D) (T, error)) RouteOption
```

Provide registers `fn` as the Provider of `T` for one route, given after the handler. It is the option spelling of [`App.Provide`](#appprovide) and [`Router.Provide`](#routerprovide). A second Provider of `T` where one already covers the route is refused, and [`Override`](#override) replaces one. A nil `fn` is refused (`GET /x: Provide[PA]: the Provider is nil`).

### `Override`

```go
func Override[T, D any](fn func(context.Context, Request, D) (T, error)) RouteOption
```

Override replaces the Provider of `T` that the app or a Router registered, for this route: a fake `User` in a test, or one route that authenticates differently. With nothing to replace it is refused. The Providers that need `T`, wherever they were registered, receive the replacement on the route. For every route of a Router use [`Router.Provide`](#routerprovide).

<!-- compiles: body -->

```go
app = bites.New()
app.Provide(session)
app.Provide(user)
api := app.Require(bites.Allow(adminOnly))
api.Provide(func(ctx context.Context, req bites.Request, _ struct{ Session Session }) (User, error) {
	return User{ID: 99}, nil
})
api.Delete("/accounts/{id}", deleteAccount, bites.Provide(admin))
```

## On the app and on a Router

### `App.Provide`

```go
func (a *App) Provide[T, D any](fn func(context.Context, Request, D) (T, error))
```

Provide registers `fn` as the Provider of `T` for every route of the app. It may be called before or after the routes, because routes are compiled by `Check`; a call after `Check` panics. An app has no `Override`, since nothing encloses it.

### `Router.Provide`

```go
func (r *Router) Provide[T, D any](fn func(context.Context, Request, D) (T, error))
```

Provide registers `fn` as the Provider of `T` for the routes of this Router and of the Routers made from it. A Provider of a type the app or an enclosing Router also provides replaces it here, which is what `Override` was for a group, and `Check` logs the replacement at Info with both lines (`bites: a Router's Provider replaces another for its routes`). A second Provider of `T` on this Router is refused. It may be called before or after the routes of the Router.
