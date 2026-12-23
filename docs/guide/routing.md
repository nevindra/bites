# Routing

**Register a route with a method and an `http.ServeMux` pattern, and give each wildcard a `path` tagged field in the Input.**

**Reference:** [`App`, `Router`](../reference/app.md) · **Design:** [Routing](../design/routing.md)

## Writing a pattern

`r.Get("/users/{id}", h)` on a [`Router`](../reference/app.md#router) registers `GET /users/{id}`. The method comes from the route method you call.

A Router comes from one of two methods. A route that states neither does not compile.

- `app.Public()`: anyone may call.
- `app.Require(policy)`: the [policy](./policies.md) runs first.

The pattern follows `http.ServeMux`:

| Pattern | Matches |
|---|---|
| `{name}` | one non-empty segment |
| `{name...}` | the rest of the path, possibly nothing |
| `{$}` | the end of the path, so `/{$}` is the root alone |

<!-- compiles: decls -->
```go
type UserPath struct {
	ID int64 `path:"id"`
}

type FilePath struct {
	Rest string `path:"rest"` // {rest...}: everything after /files/
}

type Page struct{}

func user(ctx context.Context, in UserPath) (string, error)           { return "user", nil }
func me(ctx context.Context, in struct{}) (string, error)             { return "me", nil }
func file(ctx context.Context, in FilePath) (string, error)           { return in.Rest, nil }
func root(ctx context.Context, in struct{}) (string, error)           { return "root", nil }
func purge(ctx context.Context, in struct{}) (bites.NoContent, error) { return bites.NoContent{}, nil }
```

<!-- compiles: body -->
```go
r := app.Public()
r.Get("/{$}", root)                // the root only
r.Get("/users/{id}", user)         // one segment
r.Get("/users/me", me)             // more specific: wins over {id} for /users/me
r.Get("/files/{rest...}", file)    // the rest of the path, possibly empty
r.Handle("PURGE", "/cache", purge) // any other method token
```

The route methods are [`Router.Get`](../reference/app.md#routerget), [`Post`](../reference/app.md#routerpost), [`Put`](../reference/app.md#routerput), [`Patch`](../reference/app.md#routerpatch), [`Delete`](../reference/app.md#routerdelete), [`Head`](../reference/app.md#routerhead) and [`Options`](../reference/app.md#routeroptions).

A pattern is matched against the path as the client sends it. `app.Check` or the route call refuses one that no client can send:

| Written | Write instead |
|---|---|
| `/u/:id` | `/u/{id}` |
| `/files/*` | `/files/{rest...}` |
| `/search?q=1` | `/search`, and a `query` tag in the Input |
| `/café`, `/a b` | `/caf%C3%A9`, `/a%20b` |
| `Handle("get", ...)` | `Handle("GET", ...)` |

[`Router.Handle`](../reference/app.md#routerhandle) takes any method token as its first argument, such as `PURGE` or `PROPFIND`. It registers a typed handler like the others. An empty method panics, because a typed route always has a method.

A plain `http.Handler` is mounted with [`stdhttp.Handle`](./mounting-net-http.md). It is a slow path that registers the handler once for each method it serves.

## Matching a wildcard to a field

Each `{name}` in a pattern needs a field tagged `path:"name"`. Each `path` field needs a wildcard. The tag is the exact wire name, so `/items/{item_id}` fits ``ItemID int64 `path:"item_id"` ``. See [Source tags](../reference/input.md#source-tags).

A mismatch in either direction is refused at Registration, naming both:

```text
GET /users/{id}: the pattern has {id}, but UserPath has no field tagged path:"id"
	registered at shop/main.go:21
```

A path value is decoded by its type. A `path` field that is an `int64` answers a 400 naming `path.id` when the segment is not a number.

Matching is on raw segments, and decoding comes after. `/files/a%2Fb` matches `/files/{name}` with `name` equal to `a/b`, and an encoded slash never splits a segment.

A decoded `..` is only text. Code that turns a parameter into a file path should go through an `os.Root`. See [Files](./files.md).

## What wins when two patterns match

The more specific pattern wins, as in `ServeMux`. A literal segment beats a wildcard, so `/users/me` beats `/users/{id}` for the path `/users/me`.

Two patterns that match exactly the same requests are a conflict. `app.Check` refuses a conflict, naming both patterns and where each was registered, by directory, file and line:

```text
pattern "GET /a/{y}" (registered at shop/main.go:18) conflicts with pattern "GET /a/{x}" (registered at shop/main.go:17): they match the same requests
```

Two patterns that overlap without one being strictly more specific are a conflict too. `/a/{x}/b` and `/a/c/{y}` both match `/a/c/b`, and neither wins at every segment:

```text
pattern "GET /a/c/{y}" (registered at shop/main.go:18) conflicts with pattern "GET /a/{x}/b" (registered at shop/main.go:17): both match "GET /a/c/b", and neither is more specific
```

Give one route a distinct literal prefix so the two patterns do not overlap.

`r.Get("/", h)` panics, because a pattern ending in `/` matches every path below it. Write `/{$}` when you mean the root alone. See [Grouping routes](#grouping-routes).

## Slashes, redirects and normalisation

There are no automatic redirects. `/users` and `/users/` are two paths. A request for a path that is not registered is a 404.

A path with `//`, `/./` or `/../` is refused with a 400. A proxy that normalises differently from the app is how routing gets bypassed.

```http
GET //users/7 HTTP/1.1

HTTP/1.1 400 Bad Request
Content-Type: application/problem+json

{"title":"Bad Request","status":400,"detail":"the path is not normalised","errors":[]}
```

## 404, 405 and HEAD

| Request | Answer |
|---|---|
| An unknown path | 404 |
| A known path, another method | 405 with an `Allow` header |
| HEAD to a GET route | the GET route answers it |

Both errors are problem+json:

```http
POST /users/7 HTTP/1.1

HTTP/1.1 405 Method Not Allowed
Allow: GET, HEAD
Content-Type: application/problem+json

{"title":"Method Not Allowed","status":405}
```

A HEAD request to a GET route gets the same status and headers, including `Content-Length`, and no body.

To answer HEAD yourself, register [`Router.Head`](../reference/app.md#routerhead) for the same path. It wins over the implicit one.

`OPTIONS *` lists the methods the app serves.

## Grouping routes

[`Router.Group`](../reference/policies.md#routergroup) takes a path prefix and returns a [`Router`](../reference/app.md#router) with the same route methods.

- The prefix starts with a slash and does not end with one.
- The prefix may hold `{name}` wildcards, as `/orgs/{org}`. See [An object in the path](./policies.md#an-object-in-the-path).
- Groups nest, and their prefixes add up.
- A Router is only closed further. A group keeps the policies of the Router it came from and adds its own with [`Require`](../reference/policies.md#routerrequire).
- Its middleware and Providers are added with `Use` and `Provide`. See [Middleware](./middleware.md) and [Providers](./providers.md).

<!-- compiles: decls -->
```go
func listUsers(ctx context.Context, in struct{}) ([]string, error) { return nil, nil }

func routes(app *bites.App, audit bites.Middleware) {
	api := app.Public().Group("/api")
	api.Get("/ping", root) // GET /api/ping

	admin := api.Group("/admin")
	admin.Use(audit)
	admin.Get("/users", listUsers) // GET /api/admin/users, with audit
}
```

[`Router.Defaults`](../reference/app.md#routerdefaults) sets [`RouteOption`](../reference/app.md#routeoption)s for every route on the Router and its sub-groups, such as [`MaxBody`](../reference/input.md#maxbody), [`BodyTimeout`](../reference/input.md#bodytimeout), [`AcceptUnknownMembers`](../reference/input.md#acceptunknownmembers), [`Tag`](../reference/openapi.md#tag) or [`ErrorStatuses`](../reference/openapi.md#errorstatuses):

<!-- compiles: decls -->
```go
func pages(app *bites.App) {
	r := app.Public()
	r.Defaults(bites.Tag("pages"), bites.MaxBody(4<<20))
	r.Get("/{$}", root)
	r.Post("/login", root, bites.MaxBody(64<<10)) // overrides the Router's MaxBody
}
```

An option on an inner Router or on the route itself overrides the default. Per-route options that cannot be shared (`Summary`, `Description`, `OperationID`, `Returns`), an empty call or a nil option panic at the call.

A route skips a default it cannot use. The same option given to that route is refused at start:

- `MaxBody` or `BodyTimeout` where no body is read.
- `MaxMessage` or `AllowOrigins` on a route that is not a WebSocket.
- Any option but `Use` and `UseEach` on the API document or metrics route.

See [`Router.Defaults`](../reference/app.md#routerdefaults).

A route pattern that ends in `/` is refused, since it matches every path below it. Write `""` for the group's own path, `/{$}` for the path with its slash, and `/{rest...}` with a `path` field for a path and everything under it:

<!-- compiles: decls -->
```go
func collection(app *bites.App) {
	users := app.Public().Group("/users")
	users.Get("", listUsers)     // GET /users, and nothing below it
	users.Get("/{$}", listUsers) // GET /users/ and nothing below it
}
```

`Group("")` and `Group("/")` are refused, since a group without a prefix is only a second spelling of the Router it came from.

Versioned APIs with different naming are separate apps. A `/v1` and `/v2` with one convention are two groups.

`Use`, `Provide` and `Defaults` on a Router apply to its routes and to its groups', in any order relative to the routes. Registration is deferred, so a `Use` or `Defaults` called after a route still applies to it.

A route, a group, `Use`, `Provide` or `Defaults` added after [`App.Check`](../reference/app.md#appcheck) panics.

## Listing the routes

`app.Routes()` returns every route registered so far, in the order it was registered, as a `[]RouteInfo`.

<!-- compiles: decls -->
```go
func printRoutes(app *bites.App) {
	for _, r := range app.Routes() {
		fmt.Println(r.Method, r.Pattern, r.OperationID)
	}
}
```

It is the same value [`UseEach`](./middleware.md#default-deny-a-middleware-built-for-each-route) is given for each route. A startup check, a route table for the logs or a test that every route has a permission reads what the guard read.

- It includes routes mounted with `stdhttp.Handle` (marked `Mounted`), WebSocket and Static routes, and the API document and the metrics page (marked `Builtin`).
- The paths of `Options.Health` are answered before routing and are not listed.
- The slice and each `Tags` are copies, so changing them changes nothing in the app.
- Call it after the last route is registered. It runs `Check` when nothing has, so a route added after it panics.
- Called from a `UseEach` function, it lists only the routes compiled so far.

## Linking to a route

A route method returns the route's `Route`. `route.URL` writes its URL from the route's own Input type, so a `Location` header, a link in a body or the path of a signed URL is never a string you wrote by hand.

A route has no string name. The value the registration returned is its name. A route that does not exist cannot be linked to, and a parameter that is not in the route's `Path` or `Query`, or has another type, does not compile.

Keep the `Route` in a variable or in a field of the type that serves it. Assign it where you register the route. A handler that reads the field when it runs may link to a route registered after it.

<!-- compiles: decls -->
```go
type GetNote struct {
	ID     int64           `path:"id"`
	Expand bites.Opt[bool] `query:"expand"`
}

type NewNote struct {
	Body struct{ Title string }
}

type Notes struct {
	show bites.Route[GetNote]
}

func (n *Notes) Get(ctx context.Context, in GetNote) (string, error) { return "a note", nil }

func (n *Notes) Create(ctx context.Context, in NewNote) (bites.Created[string], error) {
	id := int64(42) // the id the store gave the note
	loc := n.show.URL(GetNote{ID: id})
	return bites.Created[string]{Body: in.Body.Title, Location: loc}, nil
}

func routeNotes(app *bites.App) {
	n := &Notes{}
	api := app.Public().Group("/api/v1")
	n.show = api.Get("/notes/{id}", n.Get)
	api.Post("/notes", n.Create)
}
```

`URL` takes an Input value and reads its fields tagged `path` and `query`. The result is the route's whole pattern, the prefixes of its groups included (`/api/v1/notes/42` above), then the query as the route reads it:

- An unset `Opt` is left out.
- A list is repeated keys.
- A `comma` list is one value.
- A map is `filter[key]=value`.

Each path value is escaped as one segment. A slash, a `?` or a `..` in it reaches the handler as it was written, and a `{path...}` value keeps its slashes.

`URL` works once [`App.Check`](../reference/app.md#appcheck) has run (`ListenAndServe`, `Serve` and `bitetest.New` run it) and before the app serves, so a test or a seed can use it.

The result is a path, not an absolute URL. bites does not know the public address of the application, which behind a proxy is a per-request fact. In a handler, `req.PublicURL(path)` ([reference](../reference/middleware.md#requestpublicurl)) puts the scheme, the host and the proxy's prefix in front of it. Where there is no request, a mail sent by a worker for instance, write the address of your site in front.

What it tells you instead of a 404 later. `URL` panics with a `*bites.LinkError` that names the route and the field when:

- a path value is empty, or has an empty segment in a `{rest...}`;
- an element of a comma-separated list holds a comma;
- a type is read with `UnmarshalText` and has no `MarshalText`.

A `Route` nothing assigned is the zero value, and a route whose app was not checked yet is the same. Both say so at the first call.

The other sections of the value (a `Header`, a `Cookie`, a `Body`, a Provider's field) carry no URL and are not read. `URL` cannot tell that a field you left unset, an `int64` id for instance, should not be 0.

A route that checks a signature has no plain URL. A route behind [`SignedURL`](../reference/policies.md#sealsignedurl) answers 401 to a URL without a signature, so `URL` refuses it. `Signer.SignURL(route, in, expires)` writes the URL the route checks, for the route's own method, path and query. It is refused when the route is not behind `SignedURL`, or is behind another Signer.

A route that a token also opens, `AnyOf(SignedURL(s), token)`, has a plain URL as well. See [signed links](./security.md#signed-links).

## The order a request goes through

The order is fixed:

1. App middleware (`app.Use`) runs before the route is matched. It sees every request, including those that will be a 404 or 405, and a CORS preflight. Only the health paths and the 421 of a host `Options.Hosts` does not list come before it.
2. The route is matched. 404 and 405 are produced here.
3. Group and route middleware run, outermost group first.
4. Providers and policies run in this order:
   1. the authentication Providers the Input needs;
   2. the Providers the route's [policies](./policies.md) need;
   3. the policies, outermost scope first;
   4. the Input's other Providers.
5. The Input's fields are decoded, then `Validate` runs.
6. The handler runs.

A request that fails decoding never reaches `Validate` or the handler. A middleware that refuses a request never costs a decode. A request a policy denies is answered before its Input is read.

Routes, groups, middleware and Providers can be added only before [`App.Check`](../reference/app.md#appcheck), which every way of serving runs first. Adding one afterwards panics.

## Where to go next

- [Requests](./requests.md): what a path field can be.
- [Middleware](./middleware.md): what runs at steps 1 and 3.
- [Limits and timeouts](./limits.md): the options a route can set.
