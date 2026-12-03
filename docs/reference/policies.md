# Policies

**The function that decides who may call a route, or the statement that anyone may, given to a route, a group or the app; a route that has neither is refused at Registration.**

**Guide:** [policies](../guide/policies.md) · **Design:** [security](../design/security.md)

Every route states its policy ([ADR 0102](../adr/0102-every-route-states-its-policy-or-that-it-is-public-and-a-route-that-states-neither-is-refused.md)): a typed route, a `WebSocket` route, a `Static` route, a route of `stdhttp.Mount` or `docsui.Mount`, and the routes of [`App.OpenAPI`](./openapi.md#appopenapi) and [`App.ServeMetrics`](./observability.md#appservemetrics). The paths of `WithHealth` are not routes and are exempt. There is no option that turns the check off.

A policy has the shape `func(ctx context.Context, req Request, deps D) error`, a [Provider](./providers.md) that returns no value:

- `D` is a struct whose exported fields are provided types, filled by the route's Providers before the policy runs, or `struct{}`. They resolve from the route's one map of Providers, so the `User` a policy reads is the one the handler gets, made once. A field named `Header` or `Cookie` is a section, decoded and checked as a Provider's is (a missing value is the 400 naming it) and stated as a parameter in the API document; `Query` only on a `WebSocket` route or one that answers `SSE` or `Events`. `Path` and `Body` are refused: a check that needs the resource the route loads belongs in the handler, which returns `Forbidden`.
- A nil error allows the request. An error is the answer, as a Provider's is: a [`StatusError`](./errors.md#statuserror) as it is (`Forbidden` for a caller who is not allowed, `NotFound` to hide the route), any other error a 500, logged. A caller who is not signed in gets the 401 of the auth Provider the policy asks for, which runs first.
- It runs after the authentication Providers and the Providers it needs, before the Input's other Providers and before the Input is decoded, so a denied request is answered before anything about its path or body is read. The policies of the app, each enclosing group and the route all run, outermost first, and every one must allow.
- A denial adds the log attribute `policy`, the function's name and the line it was given at (`policy="users.isAdmin (at routes.go:18)"`), which the access log writes. The answer does not carry it.
- A route with a policy states a 403 in the API document (`components.responses.Error`), unless `ErrorStatus[T](403)` states its members. A `Public()` route states nothing more.
- A route runs at most 16 Providers and policies together.

Allocations: none per request, a route with policies costs the 2 of a typed JSON request, and a `Public()` route has no step at all ([ADR 0003](../adr/0003-the-trade-budget.md)).

<!-- compiles: decls -->

```go
type User struct {
	ID    int64
	Admin bool
}

func isAdmin(_ context.Context, _ bites.Request, d struct{ User User }) error {
	if !d.User.Admin {
		return bites.Forbidden("this route is for administrators")
	}
	return nil
}

func lookupToken(ctx context.Context, token string) (User, error) {
	return User{}, bites.ErrInvalidCredentials
}

func listUsers(ctx context.Context, in struct{}) ([]User, error) { return nil, nil }

func signIn(ctx context.Context, in struct{}) (bites.NoContent, error) { return bites.NoContent{}, nil }
```

<!-- compiles: body -->

```go
app := bites.New()
app.Provide(bites.BearerAuth(lookupToken))
admin := app.Group("/admin", bites.Policy(isAdmin))
admin.Get("/users", listUsers)
open := app.Group("/admin", bites.Public()) // the sign-in page beside the admin routes
open.Post("/sign-in", signIn)
app.OpenAPI("/openapi.json", bites.Info{Title: "Admin", Version: "1"}, bites.Public())
```

What Registration refuses, as rows of the refusal table (the label is `app`, `group "/g"` or the route, and the line `registered at file.go:N` follows):

| Mistake | Message |
|---|---|
| a route with neither | `GET /users/{id}: the route states no policy: add bites.Policy(fn) to say who may call it, or bites.Public() if anyone may; a group or the app can state it for all its routes (g.Policy(fn), app.Public())` |
| `OpenAPI` or `ServeMetrics` with neither | `OpenAPI /openapi.json: the route states no policy: give it bites.Policy(fn) to say who may read it, or bites.Public() if anyone may, after its other arguments, or state one for the whole app with app.Policy(fn) or app.Public() above it` |
| an option those two routes have no use for | `OpenAPI /openapi.json: an option that describes an operation (Summary, Description, OperationID, Tag, Deprecated, Undocumented) is not an option of a route the app registers for itself, which is not in the API document and has no Input: it takes Policy, Public, Provide, Override, Use and UseEach` |
| a nil policy | `GET /x: Policy: the policy is nil: give the function that decides who may call the route, or Public() if anyone may` |
| `Public` and `Policy` in one scope | `GET /x: Policy: this scope also states Public (at file.go:N); a scope states who may call its routes (Policy) or that anyone may (Public), not both: keep the one you mean` |
| `Public` inside a scope with a policy | `POST /admin/sign-in: Public: an enclosing scope states Policy (at file.go:N), and a route inside it cannot be opened: register this route outside that scope, on the app or on a group made with Public() (a group may have the same prefix: app.Group(prefix, bites.Public()))` |
| a dependency no Provider covers | `GET /x: Policy (at file.go:N) needs User, and no Provider of User covers this route` |
| a `Path` or `Body` section | `GET /x/{id}: Policy: the dependency Path is a section a policy cannot read; a policy reads a Header, a Cookie or (on a route a browser opens without headers) a Query section, and the path and the body are the Input's, decoded after the policy has allowed the request: a check that needs the resource the route loads (its owner) belongs in the handler, which returns Forbidden` |
| a `Query` section where a browser sends headers | `GET /x: Empty: Policy (at file.go:N) reads a Query section, which a policy may read only on a route a browser opens without headers of its own, a WebSocket route or one that answers SSE or Events: elsewhere send the value in a header, or ask for it in the Input` |
| dependencies that are not a struct, or unexported | `GET /x: Policy: the policy's dependencies are int; they must be a struct whose fields are the provided types it needs, or struct{} when it needs none`; `GET /x: Policy: the dependency user is unexported, so nothing can fill it` |
| more than 16 steps | `GET /x: Empty needs 0 Providers and has 17 policies, 17 steps in all; a route runs at most 16 Providers and policies together: join policies that always go together into one function` |
| a late `Policy` or `Public` | `app: Policy is called after GET /x (at file.go:N) was registered, which was checked without it: move Policy above it`; `group "/g": Policy is called after GET /g/x (at file.go:N) was registered in this group, so it would not reach it: move Policy above it` |

Guide: [policies](../guide/policies.md). Decisions: [ADR 0102](../adr/0102-every-route-states-its-policy-or-that-it-is-public-and-a-route-that-states-neither-is-refused.md), [ADR 0048](../adr/0048-groups-and-the-order-things-run-in.md), [ADR 0023](../adr/0023-provided-sections-are-checked-at-registration.md).

## The options

### `Policy`

```go
func Policy[D any](fn func(ctx context.Context, req Request, deps D) error) RouteOption
```

Policy gives a route, or every route of a group when it is given to `Group`, the function that decides who may call it. It is the option spelling of [`App.Policy`](#apppolicy) and [`Group.Policy`](#grouppolicy). `D` is inferred from `fn`. The policies of every enclosing scope run before it, and each must allow.

### `Public`

```go
func Public() RouteOption
```

Public states that anyone may call a route, or every route of a group: the route runs no policy. It is refused in a scope that also states a `Policy` and inside one that does; a `Policy` given inside a `Public` scope closes the routes it covers. It is the option spelling of [`App.Public`](#apppublic) and [`Group.Public`](#grouppublic).

## On the app and on a group

### `App.Policy`

```go
func (a *App) Policy[D any](fn func(ctx context.Context, req Request, deps D) error)
```

Policy gives every route of the app, `OpenAPI` and `ServeMetrics` included, the function that decides who may call it. It must come before the app's first route, group, `OpenAPI` and `ServeMetrics`, each of which was checked without it.

### `App.Public`

```go
func (a *App) Public()
```

Public states that anyone may call the routes of the app, for an app whose every route is open (a test, a public read-only API). A group or a route inside it can still be closed with `Policy`, and a route added later is open unless it states one, so an app with some closed routes states `Public` on groups and routes instead. It must come before the app's first route, group, `OpenAPI` and `ServeMetrics`.

### `Group.Policy`

```go
func (g *Group) Policy[D any](fn func(ctx context.Context, req Request, deps D) error)
```

Policy gives every route of this group and of the groups made in it the function that decides who may call it. Like `Use` it must come before the group's first route and first child group.

### `Group.Public`

```go
func (g *Group) Public()
```

Public states that anyone may call the routes of this group and of the groups made in it. It is refused when the app or an enclosing group states a `Policy`. Like `Use` it must come before the group's first route and first child group.
