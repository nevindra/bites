# Policies

**Every route says who may call it: it is added to a Router from `app.Require(policy)`, where the policy is the function that decides, or from `app.Public()`, which says anyone may. A route that says neither does not compile.**

**Reference:** [Policies](../reference/policies.md) · **Design:** [Security](../design/security.md)

A route that nobody decided about is the hole an API ships with: an admin endpoint added beside the others, without the check the others have. bites closes it when the program is compiled, not when it runs: the App has no route methods, and a route is added to a [`Router`](../reference/app.md#router) that only [`app.Public()`](../reference/policies.md#apppublic) (anyone may call) or [`app.Require(policy)`](../reference/policies.md#apprequire) gives ([ADR 0102](../adr/0102-every-route-states-its-policy-or-that-it-is-public-and-a-route-that-states-neither-is-refused.md)). `app.Get(...)` does not exist, so there is nothing to forget, and no switch turns the rule off. A policy is made with [`bites.Allow(fn)`](../reference/policies.md#allow), or with one of the constructors for the common ones: [`Authenticated`](../reference/policies.md#authenticated), [`APIKey`](../reference/policies.md#apikey), [`BearerToken`](../reference/policies.md#bearertoken), [`SignedURL`](../reference/policies.md#signedurl) and [`AnyOf`](../reference/policies.md#anyof). A zero `bites.Policy` given to `Require` is refused at the call, naming its position and what to use instead:

```text
panic: Require: policy 1 is the zero Policy, which checks nothing: make one with bites.Allow, or use app.Public() if anyone may call the routes
	registered at routes.go:42
```

Typed routes, WebSocket routes, `Static` routes, `stdhttp.Handle`, the docs page of `docsui`, and the two routes the app registers for itself, `OpenAPI` and `ServeMetrics`, are all added to a Router, so each states one. The paths of `Options.Health` are not routes (a load balancer's probe carries no credential) and are exempt.

## Writing a policy

**A policy is a Provider that returns no value: it asks for what it needs as its second parameter, and its error is the answer.** It reads the same `User` the handler gets, from the same [Provider](./providers.md), which runs once. A named type is one dependency; several are an unnamed struct (see [Providers](./providers.md#what-a-provider-needs)).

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

- **"Signed in" is `bites.Authenticated[User]()`.** It allows a request when the Provider of `User` answers, and answers what the Provider answers when it does not (a 401 with the challenge), so there is no function to write for it. The `User` the handler asks for is the one it checked.
- **Return `bites.Forbidden` for a caller who is known and not allowed.** A caller with no credential never reaches the policy: the Provider it asks for answers 401 first, with the challenge.
- **Any other `StatusError` is answered as it is**, so `bites.NotFound` hides that a route exists from a caller who may not know.
- **A plain error is a 500, logged.** It means the policy could not decide (the permission store is down), which is not the client's fault, so the client is not told it lacks a right it has.
- **A header is a field of a bundle**: `func(ctx context.Context, d struct{ Role string \`header:"X-Role"\` }) error` is decoded and checked before the policy runs, a missing one is the 400 naming `header.X-Role`, and the API document lists it.

## A shared secret is a policy

**A key that one caller holds, a job runner or a partner, is a policy of its own: `bites.APIKey("X-API-Key", key)` and `bites.BearerToken(token)`**, both taking a [`Secret`](../reference/security.md#secret) the application keeps outside its source. A request without it is a 401 with the challenge, a different one is a 401, and the comparison is constant time. An empty key is refused when the policy is made, so an unset setting is not a key anyone can send.

<!-- compiles: decls -->
```go
func listJobs(ctx context.Context, in struct{}) ([]string, error) { return nil, nil }

func jobRoutes(app *bites.App, key bites.Secret) {
	keyed := app.Require(bites.APIKey("X-API-Key", key))
	keyed.Get("/jobs", listJobs)
}
```

**Several ways in to one route are `bites.AnyOf(p, more...)`**, tried in order. A policy whose credential is *absent* passes to the next; one whose credential is present and not good is the answer, so a wrong signature is a 403 and never falls back to the token. With every credential absent the answer is the first one's 401, carrying the challenges of the others.

<!-- compiles: decls -->
```go
func fileRoutes(app *bites.App, signer *bites.Signer, token bites.Secret) bites.Route[struct{}] {
	either := app.Require(bites.AnyOf(bites.SignedURL(signer), bites.BearerToken(token)))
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

**Where to state it.** On the Router the route is added to: `app.Public()`, `app.Require(policy)`, or a Router made from one of them with `Group(prefix)` or `Require(...)`. An app whose every route is open, a test or a public read-only API, keeps `app.Public()` in one variable. An app with some closed routes keeps one Router per rule and adds each route to the one that says what it needs: the open ones go on `Public()` by name, which is the one place a reader looks for them.

## Policies inside policies

**The policies of a Router, and of every Router it was made from, all run, outermost first, and every one must allow.** A route on `admin.Require(bites.Allow(canDeleteUsers))`, made from the admin Router, runs `Authenticated`, `isAdmin` and then `canDeleteUsers`.

**A Router can be closed further, never opened.** `Require` on a Router adds a policy to the ones it has, and `Group` keeps them all. There is no call that makes a Router `Public` from one that requires a policy, so a route that must be open under a closed prefix, such as `POST /admin/sign-in`, is added to `app.Public().Group("/admin")`: the prefix may be the same, and the two Routers are independent.

## When the check needs the resource

**A policy runs before the Input is decoded, so it cannot read the path or the body, and it cannot load the post a route is about.** "Only the author may delete a post" is decided in two places: the route states the policy that needs no post (signed in), and the handler, once it has loaded the post, returns `Forbidden`:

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

A `path` tag or a `Body` in a policy's dependencies is refused with the same advice. Return `NotFound` instead of `Forbidden` when a caller should not learn that the post exists.

## What runs first

For a route with a policy a request goes through: app middleware, matching, the Router's and the route's middleware (`Use`, what `UseEach` built), the Providers the policies need (a Provider that reads a credential first), the policies, the Input's other Providers, the decoding of the Input and `Validate`, and the handler ([ADR 0048](../adr/0048-groups-and-the-order-things-run-in.md)). So a client that is not allowed gets the 403 and never a 400 about its path, body or headers, and a denied request costs no lookup the Input would make.

A `Static` route runs its policy before it looks for the file, so a denied client gets 403 for a file that exists and for one that does not. A WebSocket route runs it before the upgrade, so a denied handshake is a 403 problem+json and no socket opens.

## Testing with a policy

**Swap who the policy sees, not the policy.** Replace the `User` Provider for the Router of the test with [`Router.Provide`](../reference/providers.md#routerprovide), and the application's own policy decides about the fake:

<!-- compiles: decls -->
```go
func adminRoutes(r *bites.Router) {
	r.Get("/users", listUsers)
}
```

<!-- compiles: body -->
```go
asAdmin := app.Require(bites.Allow(isAdmin)).Group("/admin")
asAdmin.Provide(func(context.Context, struct{}) (User, error) {
	return User{ID: 1, Admin: true}, nil
})
adminRoutes(asAdmin)
```

A test of something else (a handler's answers, a limit) adds its routes to `app.Public()`. There is no way to replace a policy: replacing one is a way to open a route.

## Reading a 403

**The access log names the policy that said no.** A denial adds the attribute `policy` to the request's log attributes, with the function's name and the line it was given at, and `AccessLog` writes it:

```text
level=INFO msg=request method=GET path=/admin/users status=403 ... error="this route is for administrators" policy="main.isAdmin (at routes.go:12)"
```

The client gets the policy's error and nothing about which function it was. In the API document a route with a policy states a 403, and the credential its policy and its Providers read; a route on `Public()` states neither.
