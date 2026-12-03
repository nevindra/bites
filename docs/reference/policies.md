# Policies and Routers

**The function that decides who may call a route, made with `Allow` and given to `Require`, or the statement that anyone may, `Public`: the two ways to get a Router, and so the only ways to add a route.**

**Guide:** [policies](../guide/policies.md) · **Design:** [security](../design/security.md)

Every route states its policy by the Router it is added to ([ADR 0102](../adr/0102-every-route-states-its-policy-or-that-it-is-public-and-a-route-that-states-neither-is-refused.md)): a typed route, a `WebSocket` route, a `Static` route, a route of `stdhttp.Mount` or `docsui.Mount`, and the routes of [`Router.OpenAPI`](./openapi.md#routeropenapi) and [`Router.ServeMetrics`](./observability.md#routerservemetrics). A Router comes only from `app.Public()` or `app.Require(policy)`, and the app has no route method of its own, so a route that states neither does not compile, and there is no switch that turns the check off. The health paths of `Options.Health` are not routes and are exempt.

A policy has the shape `func(ctx context.Context, req Request, deps D) error`, a [Provider](./providers.md) that returns no value:

- `D` is a struct whose exported fields are provided types, filled by the route's Providers before the policy runs, or `struct{}`. They resolve from the route's one map of Providers, so the `User` a policy reads is the one the handler gets, made once. A field named `Header` or `Cookie` is a section, decoded and checked as a Provider's is (a missing value is the 400 naming it) and stated as a parameter in the API document; `Query` only on a `WebSocket` route or one that answers `Events`. `Path` and `Body` are refused: a check that needs the resource the route loads belongs in the handler, which returns `Forbidden`.
- A nil error allows the request. An error is the answer, as a Provider's is: a [`StatusError`](./errors.md#statuserror) as it is (`Forbidden` for a caller who is not allowed, `NotFound` to hide the route), any other error a 500, logged. A caller who is not signed in gets the 401 of the auth Provider the policy asks for, which runs first.
- It runs after the authentication Providers and the Providers it needs, before the Input's other Providers and before the Input is decoded, so a denied request is answered before anything about its path or body is read. The policies of the Router the route is on and of every Router it was made from all run, outermost first, and every one must allow.
- A denial adds the log attribute `policy`, the function's name and the line it was given at (`policy="users.isAdmin (at routes.go:18)"`), which the access log writes. The answer does not carry it.
- A route with a policy states a 403 in the API document (`components.responses.Error`), unless `ErrorStatus[T](403)` states its members. A route on a `Public()` Router states nothing more.
- A route runs at most 16 Providers and policies together.

Allocations: none per request, a route with policies costs the 2 of a typed JSON request, and a route on a `Public()` Router has no step at all ([ADR 0003](../adr/0003-the-trade-budget.md)).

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
admin := app.Require(bites.Allow(isAdmin)).Group("/admin")
admin.Get("/users", listUsers)
open := app.Public().Group("/admin") // the sign-in page beside the admin routes
open.Post("/sign-in", signIn)
app.Public().OpenAPI("/openapi.json", bites.Info{Title: "Admin", Version: "1"})
```

What Registration refuses, as rows of the refusal table (the label is the route, `app` or `group "/g"`, and the line `registered at file.go:N` follows). A route that states no policy and a `Public` Router made under one that requires a policy are not rows: they do not compile (`testdata/compilefail`).

| Mistake | Message |
|---|---|
| a zero `Policy` given to `Require` | `Require: policy 1 is the zero Policy, which checks nothing: make one with bites.Allow, or use app.Public() if anyone may call the routes` (`policy 2` for the second) |
| a nil policy function | `Allow: the policy is nil: give the function that decides who may call the route, or use app.Public() if anyone may` |
| a route on a nil `*Router` | `Router.Get: the Router is nil: get one from app.Public() or app.Require(policy)` |
| an option `OpenAPI` or `ServeMetrics` have no use for | `OpenAPI /openapi.json: an option that describes an operation (Summary, Description, OperationID, Tag, Deprecated, Undocumented) is not an option of a route the app registers for itself, which is not in the API document and has no Input: it takes Use and UseEach` |
| a dependency no Provider covers | `GET /x: Policy (at file.go:N) needs User, and no Provider of User covers this route` |
| a `Path`, `Body` or `Form` section | `Allow: Policy: the dependency Path is a section a policy cannot read; a policy reads a Header, a Cookie or (on a route a browser opens without headers) a Query section, and the path and the body are the Input's, decoded after the policy has allowed the request: a check that needs the resource the route loads (its owner) belongs in the handler, which returns Forbidden` |
| a `Query` section where a browser sends headers | `GET /x: Empty: Policy (at file.go:N) reads a Query section, which a policy may read only on a route a browser opens without headers of its own, a WebSocket route or one that answers Events: elsewhere send the value in a header, or ask for it in the Input` |
| dependencies that are not a struct, or unexported | `Allow: Policy: the policy's dependencies are int; they must be a struct whose fields are the provided types it needs, or struct{} when it needs none`; `Allow: Policy: the dependency user is unexported, so nothing can fill it` |
| more than 16 steps | `GET /x: Empty needs 0 Providers and has 17 policies, 17 steps in all; a route runs at most 16 Providers and policies together: join policies that always go together into one function` |

Guide: [policies](../guide/policies.md). Decisions: [ADR 0102](../adr/0102-every-route-states-its-policy-or-that-it-is-public-and-a-route-that-states-neither-is-refused.md), [ADR 0048](../adr/0048-groups-and-the-order-things-run-in.md), [ADR 0023](../adr/0023-provided-sections-are-checked-at-registration.md).

## The policy

### `Policy`

```go
type Policy struct {
	// Has unexported fields.
}
```

A Policy is a check a route runs before its Input is decoded: a nil error allows the request, an error is the answer. It is given to [`App.Require`](#apprequire) or [`Router.Require`](#routerrequire), which is the only way a route gets one. Make one with [`Allow`](#allow); the zero Policy is refused by `Require`, naming its position.

### `Allow`

```go
func Allow[D any](fn func(ctx context.Context, req Request, deps D) error) Policy
```

Allow makes the Policy of `fn`, the function that decides who may call a route. `D` is inferred from `fn`: a struct whose fields are provided types, filled by the route's Providers before `fn` runs, and Header, Cookie or Query sections, or `struct{}` when it needs none. A nil error allows the request; an error is the answer, and nothing after it runs (the Input is not decoded, the handler is not called). Return `bites.Forbidden` for a caller who is known and not allowed; a caller who is not signed in is answered 401 by the Provider the policy depends on. A check that needs the resource the route loads (the owner of a post) is not a policy: the route's Router requires "signed in", and the handler returns `Forbidden` once it has loaded the post. The policies of every Router a route's Router was made from run before it, and each must allow. A nil `fn`, and a `D` that is not a struct of provided types and sections, panic at the call.

## Getting a Router

### `App.Public`

```go
func (a *App) Public() *Router
```

Public returns a Router whose routes anyone may call: they run no policy. The routes of a public API, the sign-in route, a health page: everything that is meant to be open goes on a Router from `Public`, and nothing else does. Middleware and Providers given to the app reach it. It may be called any number of times, and the Routers it returns are independent; a route added to one is not in the way of another. It panics after `Check`.

### `App.Require`

```go
func (a *App) Require(p Policy, more ...Policy) *Router
```

Require returns a Router whose routes run `p` and every policy in `more`, in order, before the Input is decoded; each must allow. The first policy is not variadic, so `Require()` with no policy does not compile. A zero Policy panics, naming its position. Middleware and Providers given to the app reach the Router. It panics after `Check`.

### `Router.Require`

```go
func (r *Router) Require(p Policy, more ...Policy) *Router
```

Require returns a Router whose routes run the policies of `r` and then `p` and every policy in `more`: the routes under it are closed further, never opened. It has `r`'s prefix, middleware and Providers. There is no way to make a Router that is `Public` from one that requires a policy: register the open routes on `app.Public()`, which may have the same prefix.

### `Router.Group`

```go
func (r *Router) Group(prefix string) *Router
```

Group returns a Router whose routes start with `prefix`, under `r`'s own prefix, with `r`'s policies, middleware and Providers. The prefix starts with a slash, does not end with one and has no wildcard; anything else panics (`group "admin": a group prefix starts with a slash, does not end with one, and has no wildcard; ...`). A Group takes no options: a setting that several routes share is a middleware (`Use`) or a Provider (`Provide`) of the Router, or a `[]RouteOption` given to each route with `opts...`. Policies are added with `Require`.

Guide: [routing](../guide/routing.md#grouping-routes). Decision: [ADR 0048](../adr/0048-groups-and-the-order-things-run-in.md).
