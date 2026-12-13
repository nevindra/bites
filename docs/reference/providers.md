# Providers

**The functions that fill the untagged fields of an Input (those with no `path`, `query`, `header`, `cookie`, `form` tag and not named `Body` or `Form`), registered on the app or on a Router, and checked at Registration; and the credential types a Provider or a policy asks for.**

**Guide:** [providers](../guide/providers.md) · **Design:** [middleware and Providers](../design/middleware-and-providers.md)

Besides its tagged fields and its `Body` and `Form`, an Input may have fields of a type that a Provider fills: a function from what it needs to that type or an error. The usual case is the authenticated user: `Auth User` in an Input is filled by the Provider registered for `User`. A Provider is a function the application registers; it reaches Postgres or a token key through whatever it closes over, as a handler does through its struct ([ADR 0014](../adr/0014-services-are-plain-go-values.md)). The framework injects nothing else.

A Provider has the shape `func(ctx context.Context, d D) (T, error)`:

- `T` is the type it provides. It is a named type, distinct for each Provider; a Provider that refines a value provides a new type, such as `Admin` from `User`. An unnamed struct, `Request`, a credential type and an `Opt[T]` are refused as a `T`.
- `D` is what it needs, in one of three forms, and `T` and `D` are inferred from the function. **A named type is one dependency**: a provided type, `Request`, `BearerCredential` or `BasicCredential`. **An unnamed struct is a bundle**, one dependency per exported field, each of which is a provided type, `Request`, a credential, or a value read from the request by a tag: `header:"X-Tenant"`, `cookie:"theme"` or `query:"ticket"`, with the rule tags `validate`, `pattern`, `default` and `example` of an [Input field](./input.md), decoded and checked before the Provider runs (a missing or malformed value is the 400 naming `header.X-Tenant`) and stated in the API document as a parameter of every route that runs the Provider. A `query` field is allowed on a WebSocket route or a route that answers `Events` only, since a browser opens those without a header of its own; a strict query lets its keys through. A field `APIKeyCredential` is tagged `header` or `cookie`. A field `Opt[T]` is absent, and not an error, when the Provider of `T` answers an error that wraps [`ErrNoCredential`](./security.md#errnocredential). **`struct{}`** needs nothing.
- `Request` is the read-only request view of [middleware](./middleware.md#request): ask for it as the whole `D` (`func(ctx, req bites.Request) (T, error)`) or as a field of a bundle. `Request.AddLogAttrs` records what the Provider found for the access log.
- An error it returns is the answer, like a handler's (a `Unauthorized` is a 401, a `Forbidden` a 403), and the handler does not run. A panic in one is the engine's 500.

A Provider runs only when the route's Input, a policy or a Provider it needs names its type, so a costly one is paid only by the routes that ask for it, and at most once a request. It runs after the app's and the Router's middleware and before the Input is decoded; the Providers a policy needs come first, then the policies, and a Provider that reads a credential runs before the Input's other Providers whatever the order of the fields. A route runs at most 16 Providers and policies together. A route with Providers is served through the middleware chain even when it has no middleware.

Scopes: a Provider registered on the app covers every route; on a Router, every route of it and of the Routers made from it. Each route resolves one list, nearest scope first, at Registration, and a Provider's own dependencies resolve from that same list, so one request never holds two different `User` values. A second Provider of a type in one scope is refused; a Router's Provider of a type an enclosing scope provides replaces it for that Router's routes, and `Check` logs the replacement with both lines.

An optional credential: a field or a dependency of type `Opt[T]` is filled when the Provider of `T` answers, and left absent when its error wraps `ErrNoCredential` (a credential type that is absent does; a Provider of the application's that finds none says so the same way). Any other error is the answer, so a token that is not good is still a 401 and a malformed one a 400 ([ADR 0023](../adr/0023-provided-sections-are-checked-at-registration.md), [ADR 0054](../adr/0054-auth-providers-parse-the-credential-and-the-application-verifies-it.md)).

Allocations: a typed POST whose Input asks for provided types is 2, at any depth of the graph, with a Provider that reads its own header field, and with or without middleware ([ADR 0003](../adr/0003-the-trade-budget.md)).

<!-- compiles: decls -->

```go
type Session struct{ Token string }

type User struct{ ID int64 }

type Admin struct{ User User }

func session(ctx context.Context, req bites.Request) (Session, error) {
	tok := req.Header("Authorization")
	if tok == "" {
		return Session{}, bites.Unauthorized("sign in first")
	}
	return Session{Token: tok}, nil
}

func user(ctx context.Context, d struct {
	Req     bites.Request
	Session Session
}) (User, error) {
	d.Req.AddLogAttrs(slog.String("token_len", strconv.Itoa(len(d.Session.Token))))
	return User{ID: 1}, nil
}

func admin(ctx context.Context, u User) (Admin, error) {
	if u.ID != 1 {
		return Admin{}, bites.Forbidden("admins only")
	}
	return Admin{User: u}, nil
}

type DeleteAccount struct {
	ID    int64 `path:"id"`
	Admin Admin
}

func deleteAccount(ctx context.Context, in DeleteAccount) (bites.NoContent, error) {
	return bites.NoContent{}, nil
}
```

<!-- compiles: body -->

```go
app = bites.New()
app.Provide(session)
app.Provide(user)
app.Provide(admin)
// asking for the Admin is the check: its Provider answers 403 to a user who is not one.
app.Require(bites.Authenticated[Admin]()).Delete("/accounts/{id}", deleteAccount)
```

What Registration refuses, as rows of the refusal table (the label is `app`, `group "/g"` or the route, and the line `registered at file.go:N` follows):

| Mistake | Message |
|---|---|
| an untagged field that no Provider covers | `GET /x: WithAuth.Auth has no source: give it a path, query, header or cookie tag, name it Body or Form, or provide its type string with app.Provide` |
| a Provider needs a type no Provider covers | `GET /x: WithA.A needs PA (at file.go:N) needs PB, and no Provider of PB covers this route; provide it with app.Provide, or, if it is a bundle of dependencies, write it as an unnamed struct in the parameter of the function (an unnamed struct is a bundle, a named type is one dependency)` |
| Providers that need each other | `GET /x: the Providers form a cycle: WithA.A needs PA (at file.go:N) needs PB (at file.go:N) needs PA` |
| a Provider that needs its own type | `app: Provide[PA]: the Provider of PA needs PA, which is a cycle; a Provider that refines a value provides a distinct type, such as Admin from User` |
| dependencies that are a type no Provider provides | `app: Provide[PA]: the Provider's dependencies are int, which no Provider provides: ask for a provided type (a named type), Request, a credential type, or an unnamed struct of them, or struct{} when it needs none` |
| an unexported dependency | `app: Provide[PA]: the dependency b is unexported, so nothing can fill it` |
| a `path` tag on `App.Provide` | `app: Provide[PA]: the dependency ID reads path:"id", but the app has no wildcard in its prefix: add it to the Router's prefix, as Group("/orgs/{id}"), and provide with that Router's Provide` |
| a `path` tag on a Router whose prefix has no wildcard | `group "/g": Provide[PA]: the dependency ID reads path:"id", but group "/g" has no wildcard in its prefix: add it to the Router's prefix, as Group("/orgs/{id}"), and provide with that Router's Provide` |
| a `path` tag naming a wildcard the Router's prefix does not hold | `group "/orgs/{org}": Provide[PA]: the dependency ID reads path:"id", which the prefix of group "/orgs/{org}" does not hold (it has {org}): a Provider reads only the wildcards of its Router's prefix, because every route under the Router has them and no other does` |
| a `Path`, `Form` or `Body` field | `app: Provide[PA]: the dependency Body is a section a Provider cannot read: ...` |
| a section of the earlier form | `app: Provide[PA]: the dependency Header is a section, which a Provider no longer takes: give each value its own field with a header tag, as `header:"X-Token"`` |
| a tag a bundle does not read, or a rule tag with no source | `app: Provide[PA]: the dependency T has a json tag, which a Provider does not read: a dependency takes header, cookie or query (where the value is sent) and the rule tags validate, pattern, default and example` |
| a `query` field on a route a browser sends headers to | `GET /x: WithA: Provide[PA] reads Tenant from the query, which a Provider may do only on a route a browser opens without headers of its own, a WebSocket route or one that answers Events: elsewhere send the value in a header, or ask for it in the Input` |
| an `APIKeyCredential` with no tag, from the query, in `Authorization`, or as the whole `D` | `app: Provide[PA]: the dependency Key is an APIKeyCredential with no tag to say where the key is sent: write `header:"X-API-Key"` or `cookie:"sid"` on it` |
| an `Opt[Request]` | `app: Provide[PA]: the dependency R is Opt[Request], but the request view is always there` |
| a `T` that is an unnamed struct, `Request`, a credential or an `Opt` | `app: Provide[Request]: Request is the request view, which the framework gives to an Input field, a Provider or a policy that asks for it; provide a type of your own` |
| a nil Provider | `app: Provide[PA]: the Provider is nil` |
| a second Provider of a type in one scope | `app: Provide[PA]: this scope already has a Provider of PA (at file.go:N); a scope has one Provider for a type` (`group "/g": Provide[PA]: ...` on a Router) |
| a route that needs more than 16 Providers | `GET /x: Many needs 17 Providers; a route runs at most 16` |
| `Provide` after `Check` | `app: Provide is called after Check, which has compiled every route already: call it before Check, ListenAndServe, Serve or bitetest.New` |

Guide: [providers](../guide/providers.md). Decisions: [ADR 0023](../adr/0023-provided-sections-are-checked-at-registration.md), [ADR 0054](../adr/0054-auth-providers-parse-the-credential-and-the-application-verifies-it.md), [ADR 0048](../adr/0048-groups-and-the-order-things-run-in.md).

## On the app and on a Router

### `App.Provide`

```go
func (a *App) Provide[T, D any](fn func(ctx context.Context, d D) (T, error))
```

Provide registers `fn` as the Provider of `T` for every route of the app. It may be called before or after the routes, because routes are compiled by `Check`; a call after `Check` panics. A second Provider of `T` in the app is refused, and so is a `T` that is an unnamed struct, `Request`, a credential type or an `Opt`.

### `Router.Provide`

```go
func (r *Router) Provide[T, D any](fn func(ctx context.Context, d D) (T, error))
```

Provide registers `fn` as the Provider of `T` for the routes of this Router and of the Routers made from it. A Provider of a type the app or an enclosing Router also provides replaces it here, which is how a test gives the routes a fake `User`, and `Check` logs the replacement at Info with both lines (`bites: a Router's Provider replaces another for its routes`). A second Provider of `T` on this Router is refused. It may be called before or after the routes of the Router. A replacement of a type that a policy reads, directly or through the dependencies of the Providers it needs, is refused at `Check` when the policy was given to a Router made before the call (this Router's own policies included): `Policy (at routes.go:12) reads User, and a Provide at routes.go:20 replaces it for this route after the policy's Router was made: ... to give a policy a different User, call Provide on the Router before Require`. Call `Provide` first and `Require` on the Router after it, and the policy sees the replacement.

A field of `D` with a `path` tag reads a wildcard of the Router's prefix: on `app.Public().Group("/orgs/{org}")`, `Name string \`path:"org"\`` is the `{org}` of every route under the Router, decoded once a request, and a value that does not decode is the 400 that names `path.org`. A name the prefix does not hold panics at the call, as does any `path` tag on `App.Provide`, which has no prefix. A policy of the Router asks for the type this Provider made ([guide](../guide/policies.md#an-object-in-the-path)).

## The credential types

A credential is a type a Provider or a policy asks for in its dependencies. The framework reads it out of the request, answers a missing one with a 401 that wraps [`ErrNoCredential`](./security.md#errnocredential) and carries the challenge, answers a malformed one with a 400, and states its scheme in the API document on every route that asks; the application's Provider decides whether the credential is good ([ADR 0054](../adr/0054-auth-providers-parse-the-credential-and-the-application-verifies-it.md)). The realm of the challenge is [`Options.AuthRealm`](./app.md#options), or the title of the app's API document, or `api`. A credential is an untagged field of no Input: ask for it in the Provider of the value it stands for.

<!-- compiles: decls -->

```go
type Client struct{ Name string }

func userOfToken(ctx context.Context, tok bites.BearerCredential) (User, error) {
	if tok != "s3cret" {
		return User{}, bites.Unauthorized("the token is not valid")
	}
	return User{ID: 1}, nil
}

func clientOfKey(ctx context.Context, d struct {
	Key bites.APIKeyCredential `header:"X-API-Key"`
}) (Client, error) {
	return Client{Name: string(d.Key)}, nil
}
```

<!-- compiles: body -->

```go
app = bites.New(bites.Options{AuthRealm: "orders"})
app.Provide(userOfToken)
app.Provide(clientOfKey)
```

### `BearerCredential`

```go
type BearerCredential string
```

BearerCredential is the token of an `Authorization: Bearer` header (RFC 6750). The scheme is matched without regard to case and the token must be a b64token. A request with no Authorization header, or one of another scheme, is a 401 that wraps `ErrNoCredential` with `WWW-Authenticate: Bearer realm="api"`; a malformed one (no token, the scheme alone included, a character a token cannot have, the header twice) is a 400 with `error="invalid_request"`. A 401 the Provider returns that carries no challenge gets `error="invalid_token"`, or the plain challenge when the error wraps `ErrNoCredential`, which it keeps doing; any other error it returns is a 500. The token is a substring of the request's own copy of the head; never log it.

### `BasicCredential`

```go
type BasicCredential struct {
	User     string
	Password string
}
```

BasicCredential is the user-id and password of an `Authorization: Basic` header (RFC 7617), decoded into the request's slab. A request with none is a 401 that wraps `ErrNoCredential` with `WWW-Authenticate: Basic realm="api", charset="UTF-8"`; credentials that are not base64, have no colon or are not UTF-8 are a 400. The Provider compares the password: compare a hash with `crypto/subtle.ConstantTimeCompare`, never with `==`. Serve Basic only over TLS.

### `APIKeyCredential`

```go
type APIKeyCredential string
```

APIKeyCredential is the value of the header or the cookie the tag of its field names, in a bundle: `Key bites.APIKeyCredential `header:"X-API-Key"``. A request without it, or with it empty, is a 401 that wraps `ErrNoCredential` (with `WWW-Authenticate: APIKey realm="api", header="X-API-Key"` for a header); the header twice, or a key with a space or a control character, is a 400. A key in the query or the path is not read. Look the key up by a hash of it, so the stored keys are not secrets. The tag is required: a field of this type with none is refused.
