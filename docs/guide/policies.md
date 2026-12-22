# Policies

**State who may call each route: add it to a Router from `app.Require(policy)` or from `app.Public()`. A route that states neither does not compile.**

**Reference:** [Policies](../reference/policies.md) · **Design:** [Security](../design/security.md)

A route nobody decided about is the hole an API ships with: an admin endpoint added beside the others, without their check. bites closes it at compile time. The App has no route methods. A route is added to a [`Router`](../reference/app.md#router), and only two calls give one:

- [`app.Public()`](../reference/policies.md#apppublic): anyone may call.
- [`app.Require(policy)`](../reference/policies.md#apprequire): only callers the policy allows.

`app.Get(...)` does not exist, so there is nothing to forget. No switch turns the rule off.

Make a policy with [`bites.Allow(fn)`](../reference/policies.md#allow) or with a constructor for the common ones:

- [`Authenticated`](../reference/policies.md#authenticated)
- [`APIKey`](../reference/policies.md#apikey)
- [`BearerToken`](../reference/policies.md#bearertoken)
- [`SignedURL`](../reference/policies.md#sealsignedurl)
- [`AnyOf`](../reference/policies.md#anyof)

A zero `bites.Policy` given to `Require` is refused at the call, naming its position and what to use instead:

```text
panic: Require: policy 1 is the zero Policy, which checks nothing: make one with bites.Allow, or use app.Public() if anyone may call the routes
	registered at routes.go:42
```

Typed routes, WebSocket routes, `Static` routes, `stdhttp.Handle`, the docs page of `docsui`, and the two routes the app registers for itself, `OpenAPI` and `observe.ServeMetrics`, are all added to a Router. Each states a policy.

The paths of `Options.Health` are not routes and are exempt, since a load balancer's probe carries no credential.

## Writing a policy

A policy is a Provider that returns no value. It asks for what it needs as its second parameter, and its error is the answer. It reads the same `User` the handler gets, from the same [Provider](./providers.md), which runs once. A named type is one dependency. Several are an unnamed struct, see [Providers](./providers.md#what-a-provider-needs).

<!-- compiles: decls -->
```go
type User struct {
	ID    int64
	Admin bool
}

// userOfToken is the application's Provider: a token store, a JWT, a session.
func userOfToken(ctx context.Context, tok bites.BearerCredential) (User, error) {
	return User{}, bites.Unauthorized("the token is not valid")
}

// isAdmin lets through administrators and answers 403 to everyone else.
func isAdmin(_ context.Context, u User) error {
	if !u.Admin {
		return bites.Forbidden("this route is for administrators")
	}
	return nil
}
```

- **"Signed in" is `bites.Authenticated[User]()`.** It allows a request when the Provider of `User` answers. When the Provider fails, it answers what the Provider answers (a 401 with the challenge). There is no function to write. The `User` the handler asks for is the one it checked. `Authenticated` panics for an `Opt`, `Request`, a credential type or `struct{}`, which would let anyone through.
- **Return `bites.Forbidden` for a caller who is known and not allowed.** A caller with no credential never reaches the policy: the Provider it asks for answers 401 first, with the challenge.
- **Any other `StatusError` is answered as it is.** `bites.NotFound` hides that a route exists from a caller who may not know.
- **A plain error is a 500, logged.** It means the policy could not decide, for example because the permission store is down. That is not the client's fault, so the client is not told it lacks a right it has.
- **A header is a field of a bundle.** `func(ctx context.Context, d struct{ Role string \`header:"X-Role"\` }) error` is decoded and checked before the policy runs. A missing one is the 400 naming `header.X-Role`, and the API document lists it.

## A shared secret is a policy

A key that one caller holds, a job runner or a partner, is a policy of its own: `bites.APIKey("X-API-Key", key)` or `bites.BearerToken(token)`. Both take a [`Secret`](../reference/security.md#secret) the application keeps outside its source. To rotate it, pass the new secret and then the old one (`bites.APIKey("X-API-Key", next, previous)`), and drop the old one when the caller has switched.

- A request without the key is a 401 with the challenge.
- A different key is a 401.
- The comparison is constant time.
- An empty key is refused when the policy is made, so an unset setting is not a key anyone can send.

<!-- compiles: decls -->
```go
func listJobs(ctx context.Context, in struct{}) ([]string, error) { return nil, nil }

func jobRoutes(app *bites.App, key bites.Secret) {
	keyed := app.Require(bites.APIKey("X-API-Key", key))
	keyed.Get("/jobs", listJobs)
}
```

### Several ways in

`bites.AnyOf(first, second, more...)` tries the policies in order. Giving fewer than two policies does not compile.

- A policy whose credential is absent passes to the next.
- A policy whose credential is present and not good is the answer. A wrong signature is a 403 and never falls back to the token.
- With every credential absent, the answer is the first one's 401, carrying the challenges of the others.
- A Provider two of the policies need runs once.
- A required `header`, `cookie` or `query` field is not a credential: without it the answer is a 400. `Check` refuses one that a later policy does not require too. Read a key as `bites.APIKeyCredential`, or make the field `bites.Opt`.

<!-- compiles: decls -->
```go
func fileRoutes(app *bites.App, signer *seal.Signer, token bites.Secret) bites.Route[struct{}] {
	either := app.Require(bites.AnyOf(seal.SignedURL(signer), bites.BearerToken(token)))
	return either.Get("/files", func(ctx context.Context, in struct{}) (string, error) { return "bytes", nil })
}
```

## A whole app

<!-- compiles: decls -->
```go
func listRooms(ctx context.Context, in struct{}) ([]string, error)                    { return nil, nil }
func createRoom(ctx context.Context, in struct{ User User }) (bites.NoContent, error) { return bites.NoContent{}, nil }
func listUsers(ctx context.Context, in struct{}) ([]User, error)                      { return nil, nil }
func signIn(ctx context.Context, in struct{}) (bites.NoContent, error)                { return bites.NoContent{}, nil }

func newApp() *bites.App {
	app := bites.New()
	app.Provide(userOfToken)

	// Reading is open, writing needs a signed-in user: stated per route.
	app.Public().Get("/rooms", listRooms)
	signedIn := app.Require(bites.Authenticated[User]())
	signedIn.Post("/rooms", createRoom)

	// Every route of the admin Router is for administrators.
	admin := signedIn.Require(bites.Allow(isAdmin)).Group("/admin")
	admin.Get("/users", listUsers)

	// The sign-in route sits under /admin and must be open: a Router of its own with the same prefix.
	open := app.Public().Group("/admin")
	open.Post("/sign-in", signIn)

	app.Public().OpenAPI("/openapi.json", bites.Info{Title: "Rooms", Version: "1"})
	return app
}
```

State the policy on the Router the route is added to: `app.Public()`, `app.Require(policy)`, or a Router made from one of them with `Group(prefix)` or `Require(...)`.

- An app whose every route is open, a test or a public read-only API, keeps `app.Public()` in one variable.
- An app with some closed routes keeps one Router per rule and adds each route to the one that says what it needs.
- The open routes go on `Public()` by name, which is the one place a reader looks for them.

## Policies inside policies

The policies of a Router, and of every Router it was made from, all run, outermost first. Every one must allow. A route on `admin.Require(bites.Allow(canDeleteUsers))`, made from the admin Router, runs `Authenticated`, `isAdmin` and then `canDeleteUsers`.

A Router can be closed further, never opened. `Require` on a Router adds a policy to the ones it has, and `Group` keeps them all. No call makes a Router `Public` from one that requires a policy.

A route that must be open under a closed prefix, such as `POST /admin/sign-in`, is added to `app.Public().Group("/admin")`. The prefix may be the same, and the two Routers are independent.

## An object in the path

A group prefix may hold a wildcard. Every route under it has that path parameter, and a Provider of the group reads it. A policy asks for the type the Provider made, so it decides about the object for every route under the prefix:

<!-- compiles: decls -->
```go
type Org struct{ Name string }

var orgMembers = map[string][]int64{"acme": {1, 2}, "globex": {3}}

func loadOrg(ctx context.Context, d struct {
	Name string `path:"org"`
}) (Org, error) {
	if _, ok := orgMembers[d.Name]; !ok {
		return Org{}, bites.NotFound("no such organisation")
	}
	return Org{Name: d.Name}, nil
}

func isMember(ctx context.Context, d struct {
	User User
	Org  Org
}) error {
	if !slices.Contains(orgMembers[d.Org.Name], d.User.ID) {
		return bites.Forbidden("you are not a member of %s", d.Org.Name)
	}
	return nil
}

type ShowProject struct {
	Org Org
	ID  int64 `path:"id"`
}

func showProject(ctx context.Context, in ShowProject) (string, error) {
	return in.Org.Name + "/" + strconv.FormatInt(in.ID, 10), nil
}
```

<!-- compiles: body -->
```go
org := app.Require(bites.Authenticated[User]()).Group("/orgs/{org}")
org.Provide(loadOrg)
member := org.Require(bites.Allow(isMember))
member.Get("/projects/{id}", showProject) // GET /orgs/{org}/projects/{id}
```

A member of `acme` gets 200 on `/orgs/acme/projects/7`. The same user gets 403 on `/orgs/globex/projects/7`, and the handler does not run. A handler under `member` cannot skip the check.

Notice:

- The Provider reads `path:"org"` in its bundle. The group's prefix must hold that name, or `Provide` panics.
- The Input does not declare `org`. It may, with `path:"org"`, and gets the same value.
- A policy never reads the path. It asks for `Org`.
- `loadOrg` runs once a request, before the policies that need `Org`. It answers 404 for an organisation that does not exist, even to a caller who is not a member. Return the same 403 for both when the organisation must stay secret.
- The API document lists `org` as a path parameter of every route under the group.

Refused at `Check`: a prefix that repeats a name (`/orgs/{org}/teams/{org}`), a route pattern that repeats one, and a wildcard that takes the rest of the path (`/files/{rest...}`) in a prefix.

## When the check needs the resource

A policy runs before the Input is decoded. It cannot read the path or the body. For an object the whole prefix names, use a Provider as above. For a resource one route loads, the handler decides.

"Only the author may delete a post" is decided in two places. The route states the policy that needs no post (signed in). The handler, once it has loaded the post, returns `Forbidden`:

<!-- compiles: decls -->
```go
type DeletePost struct {
	User User
	ID   int64 `path:"id"`
}

type Posts struct{ authors map[int64]int64 }

func (p *Posts) Delete(ctx context.Context, in DeletePost) (bites.NoContent, error) {
	author, ok := p.authors[in.ID]
	if !ok {
		return bites.NoContent{}, bites.NotFound("no such post")
	}
	if author != in.User.ID {
		return bites.NoContent{}, bites.Forbidden("only the author may delete a post")
	}
	delete(p.authors, in.ID)
	return bites.NoContent{}, nil
}
```

<!-- compiles: body -->
```go
posts := &Posts{authors: map[int64]int64{}}
app.Require(bites.Authenticated[User]()).Delete("/posts/{id}", posts.Delete)
```

A `path` tag or a `Body` in a policy's dependencies is refused, with the advice to ask for the type a Provider made. Return `NotFound` instead of `Forbidden` when a caller should not learn that the post exists.

## What runs first

For a route with a policy, a request goes through these steps in order:

1. App middleware.
2. Matching.
3. The Router's and the route's middleware (`Use`, what `UseEach` built).
4. The Providers the policies need, a Provider that reads a credential first.
5. The policies.
6. The Input's other Providers.
7. Decoding of the Input and `Validate`.
8. The handler.

So a client that is not allowed gets the 403 and never a 400 about its path, body or headers. A denied request costs no lookup the Input would make.

A `Static` route runs its policy before it looks for the file, so a denied client gets 403 for a file that exists and for one that does not. A WebSocket route runs it before the upgrade, so a denied handshake is a 403 problem+json and no socket opens.

## Testing with a policy

Swap who the policy sees, not the policy. Replace the `User` Provider with [`Router.Provide`](../reference/providers.md#routerprovide) before the Router takes the policy, and the application's own policy decides about the fake:

<!-- compiles: decls -->
```go
func adminRoutes(r *bites.Router) {
	r.Get("/users", listUsers)
}
```

<!-- compiles: body -->
```go
r := app.Public().Group("/admin")
r.Provide(func(context.Context, struct{}) (User, error) {
	return User{ID: 1, Admin: true}, nil
})
adminRoutes(r.Require(bites.Allow(isAdmin)))
```

A `Provide` called after the policy's Router was made, on that Router or on one under it, replaces nothing the policy sees and is refused at `Check`: it would change who the policy lets in. To give a policy a different `User`, call `Provide` on the Router before `Require`.

A test of something else, a handler's answers or a limit, adds its routes to `app.Public()`. There is no way to replace a policy: replacing one is a way to open a route.

## Checking policies outside HTTP

To run the app's policies on a request outside an HTTP route (such as gRPC), compile a [`Guard`](../reference/policies.md#guard) with [`App.Guard`](../reference/policies.md#appguard).

<!-- compiles: decls -->
```go
func checkCaller(ctx context.Context, guard bites.Guard, req bites.GuardRequest) (User, error) {
	return guard.Resolve[User](ctx, req) // runs the policies and returns the User their Provider resolved
}
```

- [`Guard.Check`](../reference/policies.md#guardcheck) decides allow or deny only, returning a `*bites.GuardError` on refusal.
- [`Guard.Resolve`](../reference/policies.md#guardresolve)`[T]` runs `Check` and returns the provided value `T` resolved by the Guard's Providers, so the caller does not verify the credential a second time.
- With `AnyOf`, ask for `bites.Opt[T]` when another alternative may allow without resolving `T`. Asking for a type the Guard's policies do not provide panics, naming the available types.

## Reading a 403

The access log names the policy that said no. A denial adds the attribute `policy` to the request's log attributes, with the function's name and the line it was given at, and `AccessLog` writes it:

```text
level=INFO msg=request method=GET path=/admin/users status=403 ... error="this route is for administrators" policy="main.isAdmin (at routes.go:12)"
```

The client gets the policy's error and nothing about which function it was. In the API document a route with a policy states a 403, and the credential its policy and its Providers read. A route on `Public()` states neither.
