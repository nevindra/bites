# Policies

**Every route says who may call it: a policy, the function that decides, or `Public()`, which says anyone may. A route that says neither does not start.**

**Reference:** [Policies](../reference/policies.md) · **Design:** [Security](../design/security.md)

A route that nobody decided about is the hole an API ships with: an admin endpoint added beside the others, without the check the others have. bites refuses it at Registration, before the first request, with a message that says what to add ([ADR 0102](../adr/0102-every-route-states-its-policy-or-that-it-is-public-and-a-route-that-states-neither-is-refused.md)):

```text
panic: GET /admin/users: the route states no policy: add bites.Policy(fn) to say who may call it, or bites.Public() if anyone may; a group or the app can state it for all its routes (g.Policy(fn), app.Public())
	registered at routes.go:42
```

There is no switch that turns the check off. Typed routes, WebSocket routes, `Static` routes, `stdhttp.Mount`, the docs page of `docsui`, and the two routes the app registers for itself, `OpenAPI` and `ServeMetrics`, all state one. The paths of `WithHealth` are not routes (a load balancer's probe carries no credential) and are exempt.

## Writing a policy

**A policy is a Provider that returns no value: it asks for what it needs in its third parameter, and its error is the answer.** It reads the same `User` the handler gets, from the same [Provider](./providers.md), which runs once.

<!-- compiles: decls -->
```go
type User struct {
	ID    int64
	Admin bool
}

// lookupToken is the application's verifier: a token store, a JWT, a session.
func lookupToken(ctx context.Context, token string) (User, error) {
	return User{}, bites.ErrInvalidCredentials
}

// signedIn lets through anyone the User Provider lets through: asking for the User is the check,
// since BearerAuth answers 401 to a request without a good token before the policy runs.
func signedIn(context.Context, bites.Request, struct{ User User }) error { return nil }

// isAdmin lets through administrators and answers 403 to everyone else.
func isAdmin(_ context.Context, _ bites.Request, d struct{ User User }) error {
	if !d.User.Admin {
		return bites.Forbidden("this route is for administrators")
	}
	return nil
}
```

- **Return `bites.Forbidden` for a caller who is known and not allowed.** A caller with no credential never reaches the policy: the auth Provider it asks for answers 401 first, with the challenge.
- **Any other `StatusError` is answered as it is**, so `bites.NotFound` hides that a route exists from a caller who may not know.
- **A plain error is a 500, logged.** It means the policy could not decide (the permission store is down), which is not the client's fault, so the client is not told it lacks a right it has.
- **A header is a section of the dependencies**, as for a Provider: `struct{ Header struct{ XRole string } }` is decoded and checked before the policy runs, a missing one is the 400 naming `header.X-Role`, and the API document lists it.

## A whole app

<!-- compiles: decls -->
```go
func listRooms(ctx context.Context, in struct{}) ([]string, error)        { return nil, nil }
func createRoom(ctx context.Context, in struct{ User User }) (bites.NoContent, error) { return bites.NoContent{}, nil }
func listUsers(ctx context.Context, in struct{}) ([]User, error)          { return nil, nil }
func signIn(ctx context.Context, in struct{}) (bites.NoContent, error)    { return bites.NoContent{}, nil }

func newApp() *bites.App {
	app := bites.New()
	app.Provide(bites.BearerAuth(lookupToken))

	// Reading is open, writing needs a signed-in user: stated per route.
	app.Get("/rooms", listRooms, bites.Public())
	app.Post("/rooms", createRoom, bites.Policy(signedIn))

	// Every route of the admin group is for administrators.
	admin := app.Group("/admin", bites.Policy(isAdmin))
	admin.Get("/users", listUsers)

	// The sign-in page sits under /admin and must be open: a group of its own with the same prefix.
	open := app.Group("/admin", bites.Public())
	open.Post("/sign-in", signIn)

	app.OpenAPI("/openapi.json", bites.Info{Title: "Rooms", Version: "1"}, bites.Public())
	return app
}
```

**Where to state it.** On a route (`bites.Policy(fn)` or `bites.Public()` among its options), on a group (`app.Group("/admin", bites.Policy(isAdmin))`, or `g.Policy(isAdmin)` before the group's first route), or on the app (`app.Policy(fn)`, `app.Public()`, before the first route). An app whose every route is open, a test or a public read-only API, writes `app.Public()` once. An app with some closed routes states `Public()` on the routes and groups that are open instead: on a public app a route added later is open unless it says otherwise, which is the mistake this check exists to catch.

## Policies inside policies

**The policies of the app, every group around a route and the route itself all run, outermost first, and every one must allow.** A route inside the admin group that also states `bites.Policy(canDeleteUsers)` runs `isAdmin` and then `canDeleteUsers`.

**A route can be closed further inside a scope, never opened.** A `Policy` inside a `Public` group closes the routes it covers. A `Public()` inside a group with a policy is refused, naming the group's policy and saying where to register the route instead:

```text
panic: POST /admin/sign-in: Public: an enclosing scope states Policy (at routes.go:12), and a route inside it cannot be opened: register this route outside that scope, on the app or on a group made with Public() (a group may have the same prefix: app.Group(prefix, bites.Public()))
	registered at routes.go:20
```

A scope states one of the two: `Policy` and `Public` on the same route, group or app are refused.

## When the check needs the resource

**A policy runs before the Input is decoded, so it cannot read the path or the body, and it cannot load the post a route is about.** "Only the author may delete a post" is decided in two places: the route states the policy that needs no post (signed in), and the handler, once it has loaded the post, returns `Forbidden`:

<!-- compiles: decls -->
```go
type DeletePost struct {
	User User
	Path struct{ ID int64 }
}

type Posts struct{ authors map[int64]int64 }

func (p *Posts) Delete(ctx context.Context, in DeletePost) (bites.NoContent, error) {
	author, ok := p.authors[in.Path.ID]
	if !ok {
		return bites.NoContent{}, bites.NotFound("no such post")
	}
	if author != in.User.ID {
		return bites.NoContent{}, bites.Forbidden("only the author may delete a post")
	}
	delete(p.authors, in.Path.ID)
	return bites.NoContent{}, nil
}
```

<!-- compiles: body -->
```go
posts := &Posts{authors: map[int64]int64{}}
app.Delete("/posts/{id}", posts.Delete, bites.Policy(signedIn))
```

A `Path` or `Body` in a policy's dependencies is refused with the same advice. Return `NotFound` instead of `Forbidden` when a caller should not learn that the post exists.

## What runs first

For a route with a policy a request goes through: app middleware, matching, the group's and the route's middleware (`Use`, `SignedBy`, what `UseEach` built), the authentication Providers the Input asks for, the Providers the policies need, the policies, the Input's other Providers, the decoding of the Input and `Validate`, and the handler ([ADR 0048](../adr/0048-groups-and-the-order-things-run-in.md)). So a client that is not allowed gets the 403 and never a 400 about its path, body or headers, and a denied request costs no lookup the Input would make.

A `Static` route runs its policy before it looks for the file, so a denied client gets 403 for a file that exists and for one that does not. A WebSocket route runs it before the upgrade, so a denied handshake is a 403 problem+json and no socket opens.

## Testing with a policy

**Swap who the policy sees, not the policy.** Override the `User` Provider for the routes of the test, and the application's own policy decides about the fake:

<!-- compiles: decls -->
```go
func adminRoutes(g *bites.Group) {
	g.Policy(isAdmin)
	g.Get("/users", listUsers)
}
```

<!-- compiles: body -->
```go
asAdmin := app.Group("/admin", bites.Override(func(context.Context, bites.Request, struct{}) (User, error) {
	return User{ID: 1, Admin: true}, nil
}))
adminRoutes(asAdmin)
```

A test of something else (a handler's answers, a limit) states `app.Public()` on the app it builds. There is no `Override` of a policy: replacing one is a way to open a route.

## Reading a 403

**The access log names the policy that said no.** A denial adds the attribute `policy` to the request's log attributes, with the function's name and the line it was given at, and `AccessLog` writes it:

```text
level=INFO msg=request method=GET path=/admin/users status=403 ... error="this route is for administrators" policy="main.isAdmin (at routes.go:12)"
```

The client gets the policy's error and nothing about which function it was. In the API document a route with a policy states a 403, and the credential its policy's Providers read; a `Public()` route states neither.
