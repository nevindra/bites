# Routing

**A route is a method and a pattern in the syntax of `http.ServeMux`, and the pattern's wildcards must match `path` tagged fields of the handler's Input.**

**Reference:** [`App`, `Router`](../reference/app.md) · **Design:** [Routing](../design/routing.md)

## Writing a pattern

**Patterns are written as `http.ServeMux` writes them, with the method given by the route method you call.** `r.Get("/users/{id}", h)` on a [`Router`](../reference/app.md#router) registers `GET /users/{id}`. A Router comes from `app.Public()` (anyone may call) or `app.Require(policy)` (the [policy](./policies.md) runs first), so a route that states neither does not compile. A segment `{name}` matches one non-empty segment, `{name...}` matches the rest of the path (and may match nothing), and `{$}` anchors the end so that `/{$}` is the root alone ([ADR 0018](../adr/0018-the-router-follows-servemux-rules.md)).

<!-- compiles: decls -->
```go
type UserPath struct {
	ID int64 `path:"id"`
}

type FilePath struct {
	Rest string `path:"rest"` // {rest...}: everything after /files/
}

type Page struct{}

func user(ctx context.Context, in UserPath) (string, error)   { return "user", nil }
func me(ctx context.Context, in struct{}) (string, error)     { return "me", nil }
func file(ctx context.Context, in FilePath) (string, error)   { return in.Rest, nil }
func root(ctx context.Context, in struct{}) (string, error)   { return "root", nil }
func purge(ctx context.Context, in struct{}) (bites.NoContent, error) { return bites.NoContent{}, nil }
```

<!-- compiles: body -->
```go
r := app.Public()
r.Get("/{$}", root)            // the root only
r.Get("/users/{id}", user)     // one segment
r.Get("/users/me", me)         // more specific: wins over {id} for /users/me
r.Get("/files/{rest...}", file) // the rest of the path, possibly empty
r.Handle("PURGE", "/cache", purge) // any other method token
```

The methods are [`Router.Get`](../reference/app.md#routerget), [`Router.Post`](../reference/app.md#routerpost), [`Router.Put`](../reference/app.md#routerput), [`Router.Patch`](../reference/app.md#routerpatch), [`Router.Delete`](../reference/app.md#routerdelete), [`Router.Head`](../reference/app.md#routerhead) and [`Router.Options`](../reference/app.md#routeroptions). [`Router.Handle`](../reference/app.md#routerhandle) takes any method token as its first argument, for `PURGE`, `PROPFIND` and the like, and it registers a typed handler like the others. A typed route always has a method, so an empty one panics. A plain `http.Handler` is mounted with [`stdhttp.Handle`](./mounting-net-http.md), a [slow path](../adr/0019-plain-http-handlers-are-a-slow-path.md) that registers it once for each method it serves.

## Matching a wildcard to a field

**Each `{name}` in a pattern needs a field tagged `path:"name"`, and each `path` field needs a wildcard.** The tag is the exact wire name, so `/items/{item_id}` fits ``ItemID int64 `path:"item_id"` `` ([ADR 0011](../adr/0011-one-naming-policy-for-wire-names.md), [Source tags](../reference/input.md#source-tags)). A mismatch in either direction is refused at Registration, naming both:

```text
GET /users/{id}: the pattern has {id}, but UserPath has no field tagged path:"id"
	registered at main.go:21
```

A path value is decoded by its type, so a `path` field that is an `int64` answers a 400 naming `path.id` when the segment is not a number. Matching is on raw segments and decoding comes after, so `/files/a%2Fb` matches `/files/{name}` with `name` equal to `a/b`, and an encoded slash never splits a segment. A decoded `..` is only text: code that turns a parameter into a file path should go through an `os.Root` ([Files](./files.md)).

## What wins when two patterns match

**The more specific pattern wins, as in `ServeMux`.** `/users/me` beats `/users/{id}` for the path `/users/me`, and a literal segment beats a wildcard. Two patterns that match exactly the same requests are a conflict, and a conflict panics naming both patterns and where each was registered:

```text
pattern "GET /a/{y}" (registered at main.go:18) conflicts with pattern "GET /a/{x}" (registered at main.go:17): they match the same requests
```

A pattern ending in `/` is an anonymous rest wildcard, as in `ServeMux`, so `GET /` catches every GET path nothing else takes. Write `/{$}` when you mean the root alone.

## Slashes, redirects and normalisation

**There are no automatic redirects.** `/users` and `/users/` are two paths. A request for a path that is not registered is a 404, and a path with `//`, `/./` or `/../` is refused with a 400, because a proxy that normalises differently from the app is how routing gets bypassed ([ADR 0018](../adr/0018-the-router-follows-servemux-rules.md)).

```http
GET //users/7 HTTP/1.1

HTTP/1.1 400 Bad Request
Content-Type: application/problem+json

{"title":"Bad Request","status":400,"detail":"the path is not normalised"}
```

## 404, 405 and HEAD

**An unknown path is a 404, a known path with another method is a 405 with an `Allow` header, and a GET route also answers HEAD.** Both errors are problem+json ([ADR 0012](../adr/0012-client-errors-are-400-problem-json.md)):

```http
POST /users/7 HTTP/1.1

HTTP/1.1 405 Method Not Allowed
Allow: GET, HEAD
Content-Type: application/problem+json

{"title":"Method Not Allowed","status":405}
```

A HEAD request to a GET route gets the same status and headers, including `Content-Length`, and no body. Register [`Router.Head`](../reference/app.md#routerhead) for the same path to answer HEAD yourself; it wins over the implicit one. `OPTIONS *` lists the methods the app serves.

## Grouping routes

**A group is a path prefix, and a Router made from another keeps everything the other has.** [`Router.Group`](../reference/policies.md#routergroup) takes a prefix that starts with a slash and does not end with one, and returns a [`Router`](../reference/app.md#router) with the same route methods. Groups nest, and their prefixes add up ([ADR 0048](../adr/0048-groups-and-the-order-things-run-in.md)). A Router is only closed further: a group keeps the policies of the Router it came from and adds its own with [`Require`](../reference/policies.md#routerrequire), and its middleware and Providers are added with `Use` and `Provide` ([Middleware](./middleware.md), [Providers](./providers.md)).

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

A group has no route options. What one route needs ([`MaxBody`](../reference/input.md#maxbody), [`BodyTimeout`](../reference/input.md#bodytimeout), [`AcceptUnknownMembers`](../reference/input.md#acceptunknownmembers), [`Tag`](../reference/openapi.md#tag)) is a [`RouteOption`](../reference/app.md#routeoption) given to the route, and routes that share some keep them in a variable and pass it to each. `Group("")` and `Group("/")` are refused, since a group without a prefix is only a second spelling of the Router it came from. Versioned APIs with different naming are separate apps; a `/v1` and `/v2` with one convention are two groups ([ADR 0011](../adr/0011-one-naming-policy-for-wire-names.md)).

<!-- compiles: decls -->
```go
func pages(app *bites.App) {
	page := []bites.RouteOption{bites.Tag("pages")}
	r := app.Public()
	r.Get("/", root, page...)
	r.Post("/login", root, page...)
}
```

`Use` and `Provide` on a Router apply to its routes and to its groups', in any order relative to the routes: Registration is deferred, so a `Use` called after a route still wraps it. A route, a group, `Use` or `Provide` added after [`App.Check`](../reference/app.md#appcheck) panics.

## Listing the routes

**`app.Routes()` returns every route registered so far, in the order it was registered**, as a `[]RouteInfo`: the same value [`UseEach`](./middleware.md#default-deny-a-middleware-built-for-each-route) is given for each route, so a startup check, a route table for the logs or a test that every route has a permission reads what the guard read. It includes routes mounted with `stdhttp.Handle`, WebSocket and Static routes, and the API document and the metrics page (marked `Builtin`); the paths of `Options.Health` are answered before routing and are not listed. The slice and each `Tags` are copies, so changing them changes nothing in the app. Call it after the last route is registered: called earlier, or from a `UseEach` function, it lists only the routes so far.

<!-- compiles: decls -->
```go
func printRoutes(app *bites.App) {
	for _, r := range app.Routes() {
		fmt.Println(r.Method, r.Pattern, r.OperationID)
	}
}
```

## Linking to a route

**A route method returns the route's `Route`, and `route.URL` writes its URL from the route's own Input type, so a `Location` header, a link in a body or the path of a signed URL is never a string you wrote by hand.** ([ADR 0107](../adr/0107-a-route-method-returns-a-typed-route-whose-url-is-built-from-the-routes-own-input-type.md)) A route has no string name: the value the registration returned is its name, so a route that does not exist cannot be linked to, and a parameter that is not in the route's `Path` or `Query`, or has another type, does not compile. Keep the `Route` in a variable or in a field of the type that serves it, and assign it where you register the route; a handler that reads the field when it runs may link to a route registered after it.

<!-- compiles: decls -->
```go
type GetNote struct {
	ID int64 `path:"id"`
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

`URL` takes an Input value and reads its fields tagged `path` and `query`. The result is the route's whole pattern, the prefixes of its groups included (`/api/v1/notes/42` above), then the query as the route reads it: an unset `Opt` is left out, a list is repeated keys, a `comma` list is one value, a map is `filter[key]=value`. Each path value is escaped as one segment, so a slash, a `?` or a `..` in it reaches the handler as it was written, and a `{path...}` value keeps its slashes. It works once [`App.Check`](../reference/app.md#appcheck) has run (`ListenAndServe`, `Serve` and `bitetest.New` run it), and before the app serves, so a test or a seed can use it.

**The result is a path, not an absolute URL.** bites does not know the public address of the application, which behind a proxy is a per-request fact. In a handler, `req.PublicURL(path)` ([reference](../reference/middleware.md#requestpublicurl)) puts the scheme, the host and the proxy's prefix in front of it; where there is no request, a mail sent by a worker for instance, write the address of your site in front.

**What it tells you instead of a 404 later.** `URL` panics with a `*bites.LinkError` that names the route and the field when a path value is empty or has an empty segment in a `{rest...}`, when an element of a comma-separated list holds a comma, and for a type that is read with `UnmarshalText` and has no `MarshalText`. A `Route` nothing assigned is the zero value, and a route whose app was not checked yet is the same: both say so at the first call. The other sections of the value (a `Header`, a `Cookie`, a `Body`, a Provider's field) carry no URL and are not read. It cannot tell that a field you left unset, an `int64` id for instance, should not be 0.

**A route that checks a signature has no plain URL.** A route behind [`SignedURL`](../reference/policies.md#signedurl) answers 401 to a URL without one, so `URL` refuses it and `Signer.SignURL(route, in, expires)` writes the URL the route checks, for the route's own method, path and query; it is refused when the route is not behind `SignedURL`, or is behind another Signer. A route that a token also opens, `AnyOf(SignedURL(s), token)`, has a plain URL as well. See [signed links](./security.md#signed-links).

## The order a request goes through

**The order is fixed: app middleware, routing, group and route middleware, Providers and policies, decoding with `Validate`, then your handler.** ([ADR 0048](../adr/0048-groups-and-the-order-things-run-in.md))

1. App middleware (`app.Use`) runs before the route is matched, so it sees every request, including those that will be a 404 or 405 and a CORS preflight; only the health paths and the 421 of a host `Options.Hosts` does not list come before it.
2. The route is matched; 404 and 405 are produced here.
3. Group and route middleware run, outermost group first.
4. The authentication Providers the Input needs run ([ADR 0023](../adr/0023-provided-sections-are-checked-at-registration.md)), then the Providers the route's [policies](./policies.md) need, then the policies, outermost scope first, then the Input's other Providers ([ADR 0102](../adr/0102-every-route-states-its-policy-or-that-it-is-public-and-a-route-that-states-neither-is-refused.md)).
5. The Input's fields are decoded, then `Validate` runs ([ADR 0021](../adr/0021-validation-is-a-method-and-a-few-constraint-types.md)).
6. The handler runs.

So a request that fails decoding never reaches `Validate` or the handler, a middleware that refuses a request never costs a decode, and a request a policy denies is answered before its Input is read. Routes, groups, middleware and Providers can be added only before [`App.Check`](../reference/app.md#appcheck), which every way of serving runs first; adding one afterwards panics.

## Where to go next

- [Requests](./requests.md): what a path field can be.
- [Middleware](./middleware.md): what runs at steps 1 and 3.
- [Limits and timeouts](./limits.md): the options a route can set.
