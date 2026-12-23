# Policies and Routers

**The function that decides who may call a route, made with `Allow` (or `Authenticated`, `APIKey`, `BearerToken`, `SignedURL`, `AnyOf`) and given to `Require`, or the statement that anyone may, `Public`: the two ways to get a Router, and so the only ways to add a route; and `App.Guard`, the same policies checked for a request that is not an HTTP route.**

**Guide:** [policies](../guide/policies.md) · **Design:** [security](../design/security.md)

Every route states its policy by the Router it is added to ([ADR 0102](../adr/0102-every-route-states-its-policy-or-that-it-is-public-and-a-route-that-states-neither-is-refused.md)): a typed route, a `WebSocket` route, a `Static` route, a route of `stdhttp.Handle` or `docsui.Mount`, and the routes of [`Router.OpenAPI`](./openapi.md#routeropenapi) and [`observe.ServeMetrics`](./observability.md#observeservemetrics). A Router comes only from `app.Public()` or `app.Require(policy)`, and the app has no route method of its own, so a route that states neither does not compile, and there is no switch that turns the check off. The health paths of `Options.Health` are not routes and are exempt.

A policy has the shape `func(ctx context.Context, d D) error`, a [Provider](./providers.md) that returns no value:

- `D` is what it needs, in the forms a [Provider's](./providers.md) is: a named type is one dependency (`func isAdmin(ctx context.Context, u User) error`), an unnamed struct is a bundle of several, `Request` is the request view, a credential type is read from the request, and `struct{}` needs nothing. The dependencies are filled by the route's Providers before the policy runs, from the route's one map of Providers, so the `User` a policy reads is the one the handler gets, made once. A bundle field with a `header` or `cookie` tag is decoded and checked as a Provider's is (a missing value is the 400 naming it) and stated as a parameter in the API document; `query` only on a `WebSocket` route or one that answers `Events`. A `path` tag, `Path`, `Form` and `Body` are refused: a check that needs the resource the route loads belongs in the handler, which returns `Forbidden`.
- A nil error allows the request. An error is the answer, as a Provider's is: a [`StatusError`](./errors.md#statuserror) as it is (`Forbidden` for a caller who is not allowed, `NotFound` to hide the route), any other error a 500, logged. A caller who is not signed in gets the 401 of the Provider the policy asks for, which runs first.
- It runs after the Providers it needs, before the Input's other Providers and before the Input is decoded, so a denied request is answered before anything about its path or body is read. The policies of the Router the route is on and of every Router it was made from all run, outermost first, and every one must allow.
- A denial adds the log attribute `policy`, the function's name and the line it was given at (`policy="users.isAdmin (at routes.go:18)"`), which the access log writes. The answer does not carry it.
- A route with a policy states a 403 in the API document (`components.responses.Error`), unless `ErrorStatus[T](403)` states its members. A route on a `Public()` Router states nothing more. A policy that states a credential (`APIKey`, `BearerToken`, a Provider that asks for one) states its scheme and its 401.
- A route runs at most 16 Providers and policies together.

Allocations: none per request, a route with policies costs the 2 of a typed JSON request, and a route on a `Public()` Router has no step at all ([ADR 0003](../adr/0003-the-trade-budget.md)).

<!-- compiles: decls -->

```go
type User struct {
	ID    int64
	Admin bool
}

func isAdmin(_ context.Context, u User) error {
	if !u.Admin {
		return bites.Forbidden("this route is for administrators")
	}
	return nil
}

func userOfToken(ctx context.Context, tok bites.BearerCredential) (User, error) {
	return User{}, bites.Unauthorized("the token is not valid")
}

func listUsers(ctx context.Context, in struct{}) ([]User, error) { return nil, nil }

func signIn(ctx context.Context, in struct{}) (bites.NoContent, error) { return bites.NoContent{}, nil }
```

<!-- compiles: body -->

```go
app := bites.New()
app.Provide(userOfToken)
signedIn := app.Require(bites.Authenticated[User]())
admin := signedIn.Require(bites.Allow(isAdmin)).Group("/admin")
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
| an option `OpenAPI` or `observe.ServeMetrics` have no use for, given to the route itself (one from [`Router.Defaults`](./app.md#routerdefaults) is skipped) | `OpenAPI /openapi.json: an option that describes an operation (Summary, Description, OperationID, Tag, Deprecated, Undocumented) is not an option of a route the app registers for itself, which is not in the API document and has no Input: it takes Use and UseEach` |
| a dependency no Provider covers | `GET /x: Policy (at file.go:N) needs User, and no Provider of User covers this route; provide it with app.Provide, or, if it is a bundle of dependencies, write it as an unnamed struct in the parameter of the function (an unnamed struct is a bundle, a named type is one dependency)` |
| a `path` tag, or a `Body` or `Form` section | `Allow: the dependency ID has a path tag, which a policy cannot read: it decides from a type a Provider made (an Org read with path:"org" on a Router whose prefix has {org}), so ask for that type; the body is the Input's, decoded after the policy has run` |
| a `query` field where a browser sends headers | `GET /x: Empty: Policy (at file.go:N) reads T from the query, which a policy may do only on a route a browser opens without headers of its own, a WebSocket route or one that answers Events: elsewhere send the value in a header, or ask for it in the Input` |
| dependencies that are a type no Provider provides, or unexported | `Allow: the policy's dependencies are int, which no Provider provides: ask for a provided type (a named type), Request, a credential type, or an unnamed struct of them, or struct{} when it needs none`; `Allow: the dependency user is unexported, so nothing can fill it` |
| an `APIKey` with an empty key, a header that is not a token, or `Authorization` | `APIKey: the key is empty, which would be a key anyone can send (an unset setting): give the Secret the application keeps outside its source` |
| a `BearerToken` with an empty token | `BearerToken: the token is empty, which would be a token anyone can send (an unset setting): give the Secret the application keeps outside its source` |
| a `BearerToken` with a character no header can carry | `BearerToken: the token has a character a Bearer token cannot carry, so no request could match it: a token is letters, digits and -._~+/ with = at the end; look for a space, a quote or a trailing newline in the setting, or encode the secret with base64` |
| `Authenticated` of an `Opt` | `Authenticated: T is Opt[User], which is absent, not refused, without a credential, so every request would pass: write bites.Authenticated[User]()` |
| `Authenticated` of `Request`, `struct{}`, a credential type or a bundle | `Authenticated: T is struct {}, which needs nothing, so every request would pass: name the type a Provider makes of the caller, as bites.Authenticated[User](), or use app.Public() if anyone may call the routes` (each says why its own `T` lets every request through and what to write) |
| a `SignedURL` with a nil Signer or one with no key | `SignedURL: the Signer has no key: make one with seal.NewSigner(key) and give it here` |
| two `SignedURL` of different Signers on one route | `GET /x: SignedURL: a route is checked by one Signer, and another SignedURL (a Router above may have given one) names a different one: keep one, and give its Signer the old key as a second key to rotate` |
| an `AnyOf` with the zero Policy | `AnyOf: policy 2 is the zero Policy, which checks nothing: make one with bites.Allow, bites.Authenticated, bites.APIKey, bites.BearerToken or seal.SignedURL` |
| an `AnyOf` of two policies that read one credential | `AnyOf: policy 2 reads the bearer scheme of Authorization, as an earlier one does, so it would never run: keep one of the two` |
| an `AnyOf` of two Signers | `AnyOf: policy 2 is a SignedURL of another Signer than an earlier one: a route is checked by one Signer, so give it the old key as a second key to rotate` |
| an `AnyOf` whose alternative reads a required header, cookie or query field that a later one does not | `GET /x: AnyOf (at file.go:N): alternative 1 reads header X-Key (in Provide[Partner]), which is required, so a request without it is a 400 and alternative 2 is never tried: use bites.APIKeyCredential or make the field Opt` |
| more than 16 steps | `GET /x: Empty needs 0 Providers and has 17 policies, 17 steps in all; a route runs at most 16 Providers and policies together: join policies that always go together into one function` |

Guide: [policies](../guide/policies.md). Decisions: [ADR 0102](../adr/0102-every-route-states-its-policy-or-that-it-is-public-and-a-route-that-states-neither-is-refused.md), [ADR 0048](../adr/0048-groups-and-the-order-things-run-in.md), [ADR 0023](../adr/0023-provided-sections-are-checked-at-registration.md), [ADR 0054](../adr/0054-auth-providers-parse-the-credential-and-the-application-verifies-it.md), [ADR 0101](../adr/0101-a-signed-url-carries-an-expiry-and-a-signature-and-is-checked-before-the-input-is-decoded.md).

## The policy

### `Policy`

```go
type Policy struct {
	// Has unexported fields.
}
```

A Policy is a check a route runs before its Input is decoded: a nil error allows the request, an error is the answer. It is given to [`App.Require`](#apprequire) or [`Router.Require`](#routerrequire), which is the only way a route gets one. Make one with [`Allow`](#allow), [`Authenticated`](#authenticated), [`APIKey`](#apikey), [`BearerToken`](#bearertoken), [`SignedURL`](#sealsignedurl) or [`AnyOf`](#anyof); the zero Policy is refused by `Require`, naming its position.

### `Allow`

```go
func Allow[D any](fn func(ctx context.Context, d D) error) Policy
```

Allow makes the Policy of `fn`, the function that decides who may call a route. `D` is inferred from `fn`: a provided type, `Request`, a credential type, an unnamed struct of several (a bundle, with the tags of a [Provider's](./providers.md)), or `struct{}` when it needs none, and is filled by the route's Providers before `fn` runs. A nil error allows the request; an error is the answer, and nothing after it runs (the Input is not decoded, the handler is not called). Return `bites.Forbidden` for a caller who is known and not allowed; a caller who is not signed in is answered 401 by the Provider the policy depends on. A check that needs the resource the route loads (the owner of a post) is not a policy: the route's Router requires "signed in", and the handler returns `Forbidden` once it has loaded the post. The policies of every Router a route's Router was made from run before it, and each must allow. A nil `fn`, and a `D` that is not one of the forms a dependency takes, panic at the call.

### `Authenticated`

```go
func Authenticated[T any]() Policy
```

Authenticated makes the Policy that allows a request when the Provider of `T` answers, and answers what the Provider answers when it does not: the 401 of a credential that is absent or not good. It states "signed in" without a function of its own, and the Provider of `T` runs before it, so the `T` the route's handler asks for is the one that was checked. `T` is one provided type, and a type nothing provides is refused when the app is checked. It panics for a `T` that would let a request through with no good credential: an `Opt`, `Request`, a credential type, `struct{}` or a bundle of several (give `Require` one `Authenticated` for each).

<!-- compiles: body -->

```go
app := bites.New()
app.Provide(userOfToken)
signedIn := app.Require(bites.Authenticated[User]())
signedIn.Get("/users", listUsers)
```

### `APIKey`

```go
func APIKey(header string, key Secret, more ...Secret) Policy
```

APIKey makes the Policy that allows a request whose header called `header` holds `key`, and answers 401 otherwise. It is for a shared secret between the app and one caller, a job runner or a partner; keys that belong to many callers are looked up by a Provider that asks for an [`APIKeyCredential`](./providers.md#apikeycredential). The key is compared in constant time, over SHA-256 of both, so the comparison reveals nothing of the key's length or content. A request without the header is a 401 that wraps [`ErrNoCredential`](./security.md#errnocredential) with `WWW-Authenticate: APIKey realm="api", header="X-API-Key"`; one with a different key is a 401 with the same challenge; the header twice is a 400. A key in the query is not read. The API document states an `apiKey` scheme on the route. To rotate a key without downtime, give the new key and the old one, `APIKey(h, next, previous)`: a request is allowed when its key equals any of them, and every one is compared, so the time does not say which. It panics when a `key` is empty (an unset setting, which would be a key anyone can send), when a `key` has a byte no header value carries (a control character such as a trailing newline, or a space or tab at its start or end), since no request could match it, or when `header` is not a header name or is `Authorization` or `Cookie`. A space or tab inside a key is accepted.

<!-- compiles: body -->

```go
app := bites.New()
keyed := app.Require(bites.APIKey("X-API-Key", bites.NewSecret("k_live_123")))
keyed.Get("/users", listUsers)
```

### `BearerToken`

```go
func BearerToken(token Secret, more ...Secret) Policy
```

BearerToken makes the Policy that allows a request whose `Authorization` header is `Bearer token`, and answers 401 otherwise. It is for a shared secret between the app and one caller; a token that belongs to a user is a [`BearerCredential`](./providers.md#bearercredential) a Provider verifies. The token is compared in constant time, over hashes. A request with no Bearer token is a 401 that wraps `ErrNoCredential` with `WWW-Authenticate: Bearer realm="api"`; a different token is a 401 with `error="invalid_token"`; a malformed header is a 400. The API document states an http `bearer` scheme on the route. To rotate a token without downtime, give the new token and the old one, `BearerToken(next, previous)`. It panics when a token is empty or has a character no Bearer token carries (a space, a quote, a trailing newline), since no request could match it.

### `seal.SignedURL`

```go
func SignedURL(s *Signer) Policy
```

SignedURL makes the Policy that allows a request whose `expires` and `signature` query parameters `s` signed for its method, path and query and whose expiry has not passed ([ADR 0101](../adr/0101-a-signed-url-carries-an-expiry-and-a-signature-and-is-checked-before-the-input-is-decoded.md)). It is checked before the Input is decoded. A request with neither parameter is a 401 that wraps `ErrNoCredential`, which is what lets `AnyOf` offer a signed link or a token on one route; a signature that is present and not good, malformed or repeated, and one whose expiry has passed, are a 403 whose message says which. The expiry is read on the app's clock (`Options.Clock`). A route behind it whose Input reads a query field called `expires` or `signature` is refused, and so is any route behind it on an app whose [`Options.Hosts`](./app.md#options) is nil, since its links reach people as absolute URLs built from the host. The API document states the two parameters as required (optional beside an `AnyOf`) with a 401 and a 403. Make the links with [`Signer.SignURL`](./security.md#sealsignersignurl). It panics when `s` is nil or has no key.

### `AnyOf`

```go
func AnyOf(first, second Policy, more ...Policy) Policy
```

AnyOf makes the Policy that allows a request when one of its policies does, trying them in the order given. A policy whose credential is absent, an error that wraps `ErrNoCredential`, passes to the next. Any other refusal is the answer at once: a signature that is present and wrong is a 403 and never falls back to the token, and a token that is present and wrong is a 401. When every policy finds its credential absent, the answer is the first one's 401, which carries the challenges of the others. A Provider that only an `AnyOf` needs runs when the first policy that needs it is tried, once however many of them do, and a failure of it that wraps `ErrNoCredential` passes to the next policy. A required header, cookie or query field of such a Provider, or of a policy's own bundle, is not a credential: a request without it is the 400 that names it, whatever the next policy, so `Check` refuses it unless every later policy requires it too. Ask for an `APIKeyCredential`, which passes on when it is absent, or make the field `Opt`. The API document lists each policy's credential as an alternative of the route's security. Giving fewer than two policies does not compile. It panics when a policy is the zero Policy, two policies read the same credential (the second would never run), or two name different Signers.

<!-- compiles: body -->

```go
app := bites.New()
signer := seal.NewSigner(bites.Key{1})
token := bites.BearerToken(bites.NewSecret("tok"))
app.Require(bites.AnyOf(seal.SignedURL(signer), token)).Get("/files", listUsers)
```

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

Group returns a Router whose routes start with `prefix`, under `r`'s own prefix, with `r`'s policies, middleware and Providers. The prefix starts with a slash and does not end with one (`group "admin": a group prefix starts with a slash and does not end with one: write "/admin"`), and is neither empty nor `/`. It may hold single wildcards, as `Group("/orgs/{org}")`: every route under it has that path parameter, an Input may declare it with a `path` tag, a Provider added with [`Router.Provide`](./providers.md#routerprovide) may read it, and the API document lists it on every route. A wildcard that takes the rest of the path (`{rest...}`), `{$}`, a name an enclosing prefix already has, and any other mistake in the prefix panic. A Group takes no options: a setting that several routes share is a middleware (`Use`) or a Provider (`Provide`) of the Router, or a `[]RouteOption` given to each route with `opts...`. Policies are added with `Require`.

Guide: [routing](../guide/routing.md#grouping-routes), [an object in the path](../guide/policies.md#an-object-in-the-path). Decision: [ADR 0048](../adr/0048-groups-and-the-order-things-run-in.md).

## A Guard: the policies of a request that is not an HTTP route

A module that serves another protocol on its own listener runs the app's policies through a Guard, so auth has one spelling ([ADR 0121](../adr/0121-a-grpc-service-is-served-by-a-module-on-its-own-listener-and-its-policies-are-the-apps-through-a-guard.md)): [`grpcbites`](./grpcbites.md) checks each gRPC call with one. An application that serves only HTTP never calls it.

### `App.Guard`

```go
func (a *App) Guard(p Policy, more ...Policy) Guard
```

Guard returns a Guard that checks `p` and every policy in `more`, in order, each of which must allow, against a request that did not come through an HTTP route. The policies are the same values a Router is given, with the Providers given to the app (`App.Provide`); a Router's own Providers and middleware do not reach it, and nothing of it is in the API document. It is compiled when `App.Check` runs, which refuses, naming the line the policy was made on (`Guard: seal.SignedURL (at main.go:12) is a SignedURL, which reads the query a Guard's request does not have, so it could never allow one: ...`): a `SignedURL`; a policy or a Provider whose bundle reads a `header`, `cookie` or `query` field (read the value with `req.Header` from a `Request` dependency, or ask for a credential type); a Provider with a step after the handler (a `Session`); and a provided type no app Provider covers. A zero Policy panics, naming its position (`Guard: policy 1 is the zero Policy, which checks nothing: ...`), and so does a call after `Check`.

### `Guard`

```go
type Guard struct{ /* unexported */ }
```

Guard is a Policy, or several, compiled at Registration to check a request that did not come through an HTTP route. Make one with `App.Guard`. The zero Guard checks nothing, and its `Check` and `Resolve` panic. Use `Check` to decide allow or deny only, or `Resolve[T]` to also receive the provided value its policies resolved.

### `Guard.Check`

```go
func (g Guard) Check(ctx context.Context, r GuardRequest) error
```

Check runs the Guard's policies, and the app's Providers they need, against `r`, and returns nil when every policy allows, or a `*GuardError` with the answer an HTTP route with the same policies would have given. `ctx` is what the policies and Providers receive; when it holds no app, the app's logger and clock are added, so `Logger(ctx)` and `Now(ctx)` work in them. The policies read `r` through the [`Request`](./middleware.md#request) view, as on a route: `Method`, `Path`, `Header`, `Cookie`, `Headers` and `Host` read its fields; `RemoteAddr` reads `Peer` and `ClientAddr` starts from it, reading `X-Forwarded-For` only when `Peer` is one of `Options.TrustedProxies`; `Scheme` is `https` with `TLS`; `VerifiedChains` is `r.VerifiedChains`; `RawQuery` is empty; `AddLogAttrs` and `SetRequestID` keep their values for the call and `observe.SetTrace` does nothing. A `BearerCredential`, `BasicCredential` or `APIKeyCredential` is read from `Header` as from a request's headers. A `Request` kept past the call reads nothing of the connection, as one kept past its request. A header name that is not an HTTP token and a value with a control character other than a tab are a 400 `GuardError` naming it: a CR or LF written into the view would forge a line of its own, and an HTTP request carries none of the others either. It panics for the zero Guard, before `App.Check` has run, and for a Guard `App.Check` refused: each is a program that would otherwise let every request through or none, and the message says what to change. Each call allocates the view's headers and its connection; the run it uses is the pooled one of the HTTP path, released before `Check` returns.

### `Guard.Resolve`

```go
func (g Guard) Resolve[T any](ctx context.Context, r GuardRequest) (T, error)
```

Resolve runs `Check` against `r` and returns the value of type `T` that the Guard's Providers resolved, so a caller (such as a gRPC handler) does not verify the credential a second time. `T` must be a type provided to one of the Guard's policies, or `Opt[T]` when the Guard uses `AnyOf` and another alternative may allow without resolving `T`. Asking for a type the Guard's policies do not provide panics naming the available types.

### `GuardRequest`

```go
type GuardRequest struct {
	Method         string
	Path           string
	Header         Header
	Peer           netip.AddrPort
	TLS            bool
	VerifiedChains [][]*x509.Certificate
}
```

GuardRequest is what a Guard's policies and their Providers see of a request that did not come through an HTTP route. `Method` is what `Request.Method` answers, `POST` when empty (every gRPC call is a `POST`). `Path` is what `Request.Path` answers; `grpcbites` gives the full method name, `/orders.v1.Orders/Get`. `Header` holds the headers, a name to its values, matched without regard to case; nil is none, and an entry that cannot be a header line is refused (above), so drop gRPC's binary `-bin` metadata and its pseudo-headers first, as `grpcbites` does, giving `:authority` as `host`. `Peer` is the connection's address, the zero `AddrPort` when the transport reported none. `TLS` says the connection was TLS the app terminated. `VerifiedChains` is the client certificate of an mTLS connection as `crypto/tls` verified it, nil without one; give only verified chains, never the certificates a client merely sent.

### `GuardError`

```go
type GuardError struct {
	Status  int
	Message string
	Code    string
	Fields  []FieldError
	Policy  string
	Err     error
}
```

GuardError is what `Guard.Check` returns when the request is not allowed: the answer an HTTP route with the same policies would have given, resolved as a handler's error is (located field errors, then a `StatusError` or `HasStatus` in the chain, then `Options.ErrorMapper`, else a 500 with `Err` kept for the caller's server log). `Status` is the HTTP status: 401 for a credential absent or not good, 403 for a caller who is known and not allowed, 400 for a malformed credential or a header that cannot be read, 429 from a policy that limits, 500 for an error with no status. `Message` is the detail a client may read, empty for a 500, whatever the `StatusError` said (its text is in `Err` and the log). `Code` is the code the `StatusError` carries (`WithCode`). `Fields` are the located input errors the error held, which make the status 400. `Policy` names the policy that said no and the line it was made on, as the access log's `policy` attribute does on a route, and is empty when a Provider the policies need failed first. `Err` is the error the policy or the Provider returned, for the server log and never for a client.

### `GuardError.Error`

```go
func (e *GuardError) Error() string
```

Error is `bites: guard: ` followed by the status and the message (or, for a 500, the text of `Err`): for a log line, not for a client.

### `GuardError.Unwrap`

```go
func (e *GuardError) Unwrap() error
```

Unwrap is `Err`, so `errors.Is(err, bites.ErrNoCredential)` tells a request that carried no credential from one whose credential was refused.
