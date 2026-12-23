# OpenAPI

**The OpenAPI 3.1 document of an app's typed routes: how to serve it, the options that give an operation its prose, and the `Descriptions` and `DeprecatedFields` methods `bites-doc` writes from the doc comments of fields.**

**Guide:** [the OpenAPI document](../guide/openapi.md) · **Design:** [OpenAPI](../design/openapi.md)

The API document is described at Registration, from the types, and written once when the app starts serving ([ADR 0020](../adr/0020-descriptions-come-from-registration-and-later-from-doc-comments.md)). Every typed route leaves a record when it is registered: its parameters, request body, responses and tags, built from the Input and Output types and the options below. A type the document cannot describe, and a description that names a missing field, are refused at Registration: `app.Check()` returns them, naming the route and the line. The names of the component schemas can be decided only once every type is known, so the document is put together and written as JSON by `app.Check()` after every route is compiled (a mistake of the whole set of types is a `RegistrationError`), and a request for it copies those bytes into the response.

What is described: the Input's `path`, `query`, `header` and `cookie` fields as parameters (a list is an array, an `Opt` is not required, a `validate` tag states its bounds); the Body by the way its type is read; the success responses by the Output type, including each type given to [`Returns`](./responses.md#returns), a `File` with the headers and statuses it sends itself, and a `Bytes`, `File` or `Stream` as any type (`*/*`) unless [`MediaType`](#mediatype) states it; and two shared error responses, `InvalidInput` (the 400 with its `errors` list) and `Error` (every other problem+json answer), which each operation refers to. Both state the `code` a `WithCode` sends and, for an entry of `errors`, its `rule` as an enum of every rule code with the `min`, `max`, `exclusive_min`, `exclusive_max`, `multiple` and `format` members the writer sends. A field a Provider fills is not a parameter. In a response schema a member tagged `,omitempty` or `,omitzero` is not required, and is nullable only when the encoder can write `null` for it: never under `,omitempty`, and under `,omitzero` only for what is inside the nil pointer or the null `Null` it leaves out (a set `Opt[Null[T]]`, a `RawJSON[T]`, a `**T`). Prose cannot come from types, so it comes from the options below and from the doc comments of fields, which `bites-doc` turns into the `Descriptions` method.

Every operation has an `operationId`, made from its method and path (`GET /users/{id}` is `getUsersById`) unless [`OperationID`](#operationid) gives one; a client generator names the method that calls the operation by it ([ADR 0020](../adr/0020-descriptions-come-from-registration-and-later-from-doc-comments.md)).

Security ([ADR 0069](../adr/0069-the-api-document-states-what-a-routes-providers-and-middleware-ask-and-answer-and-a-route-can-be-left-out.md)): a route that asks, directly or through a Provider or a policy, for a [`BearerCredential`, `BasicCredential` or `APIKeyCredential`](./providers.md#the-credential-types), or runs [`APIKey`](./policies.md#apikey) or [`BearerToken`](./policies.md#bearertoken), has the scheme under `components.securitySchemes` (`bearerAuth`, `basicAuth`, `apiKeyAuth` for `X-API-Key`, `apiKeyAuth.<header>` for another header, `cookieAuth.<name>` for a cookie) and in the operation's `security`, with a 401 that refers to `components.responses.Unauthorized` and a 400 that refers to `Error` when the route has none. The credentials a route asks for are required together, in one requirement; an [`AnyOf`](./policies.md#anyof) offers each policy's credentials as an alternative requirement, and an `Opt` field of a provided type that asks for one offers also the empty requirement `{}`, since the credential may be left out. A route behind a [`limit.Rate`](./limit.md#limitrate), its own, a group's or the app's, gets a 429 that refers to `TooManyRequests` (`Retry-After`, `RateLimit-Policy`, `RateLimit`); a route behind [`CSRF`](./security.md#middlewarecsrf) gets a 403 that refers to `Error` for every method but GET, HEAD, OPTIONS and TRACE. A Provider that reads a credential with `Request.Header` states nothing: ask for the credential type, and the document knows. No Provider or middleware is called at Registration.

A request `Body` or `Form` that is an anonymous struct (`Body struct{ Name string }`) is a component named after its Input with `Body` or `Form` appended: `CreateUser` has `CreateUserBody`, and a name given by [`Info.SchemaName`](#info) replaces it as it replaces any other. Two named Inputs that write the same anonymous struct shape each keep their own distinct component named after their own Input (`CreateThingBody` and `UpdateThingBody`), and a type declared with a name (`type RoomFields struct{...}`) is the way to share one component; an anonymous Input, an anonymous response and an anonymous struct nested in another type stay inline. A `Created` and an `Accepted` state their `Location` header as optional on every route that may answer one, since each sends it only when it has one ([`Created`](./responses.md#created)); an `OK`, a `Created` and an `Accepted` state an optional `ETag`, with a 304 on a GET or HEAD route that may answer an `OK`.

What is left out: a route given [`Undocumented`](#undocumented) and routes on a method OpenAPI 3.1 has no name for. A WebSocket route is the `get` of its handshake: its parameters and `security`, a `101`, the handshake's `400`, `403` and `426`, and its messages under `x-websocket` as `clientMessage` (the Inbox's type) and `serverMessage` (the Socket's), since OpenAPI 3.1 has no keyword for them.

Allocations: none per request. The document is built once and served as the same bytes every time; the plain typed JSON request still costs 2 ([ADR 0003](../adr/0003-the-trade-budget.md)). Serving the document runs through the same engine as any GET and HEAD route.

<!-- compiles: body -->

```go
app.Public().OpenAPI("/openapi.json", bites.Info{Title: "Users API", Version: "1.0.0", Description: "The users of the reference workload."})
app.Public().Get("/users", func(ctx context.Context, in struct{}) (bites.Text, error) {
	return bites.Text{Body: "ada"}, nil
}, bites.Summary("List the users"), bites.Description("Every user, **newest first**."), bites.Tag("users"))
```

Guide: [the OpenAPI document](../guide/openapi.md). Decision: [ADR 0020](../adr/0020-descriptions-come-from-registration-and-later-from-doc-comments.md).

What Registration refuses, as rows of the refusal table (after the route label, then `registered at file.go:N`):

| Mistake | Message |
|---|---|
| `OpenAPI` called twice | `OpenAPI /e: the document is already served at /d (registered at file.go:N)` |
| a path that is not a plain absolute path | `OpenAPI d: the path must start with a slash and have no wildcard, query or fragment` |
| no `Title` | `OpenAPI /d: Info.Title is empty: OpenAPI requires a title` |
| no `Version` | `OpenAPI /d: Info.Version is empty: OpenAPI requires the version of the API (not of OpenAPI)` |
| a `Server` with no URL | `OpenAPI /d: Info.Servers[0].URL "" is empty: give the URL the API is served at, such as https://api.example.com or /api` |
| a `Server` URL of `/` | `OpenAPI /d: Info.Servers[0].URL "/" is "/", which OpenAPI reads when servers is absent: leave Servers out` |
| a `Server` URL with a trailing slash | `OpenAPI /d: Info.Servers[0].URL "https://api.example.com/" ends with a slash, and every path of the document begins with one, so a client would ask for //...: drop the trailing slash` |
| a `Server` URL with a variable | `OpenAPI /d: Info.Servers[0].URL "https://{region}.example.com" has a server variable, which is not supported: write the URL in full` |
| a `Server` URL with a query or fragment | `OpenAPI /d: Info.Servers[0].URL "https://api.example.com?v=1" has a query or a fragment: a server URL is scheme://host[:port][/path] or /path` |
| a `Server` URL that is neither `http(s)` nor a path | `OpenAPI /d: Info.Servers[0].URL "api.example.com/v1" is neither an http or https URL nor a path that starts with a slash` |
| a `Server` URL whose host is not one (a userinfo, a space) | `OpenAPI /d: Info.Servers[0].URL "https://ada:pw@api.example.com" has a host that is not a host name, an IPv4 address or a bracketed IPv6 address with an optional port (a userinfo or a space is refused)` |
| a `Server` URL whose path has an empty, `.` or `..` segment | `OpenAPI /d: Info.Servers[0].URL "/api/../admin" has a path that is not an absolute path of RFC 3986 path characters with no empty, "." or ".." segment` |
| a `Server` URL given twice | `OpenAPI /d: Info.Servers[1].URL "/api" is given twice (also Servers[0])` |
| two paths that differ only in wildcard names | `POST /u/{uid}: the API document would hold /u/{uid} and /u/{id} as two paths, but OpenAPI treats paths that differ only in the names of their wildcards as one: use the same wildcard names in both (the other is registered at file.go:N)` |
| two routes held as one operation | `GET /x/{$}: the API document would hold GET /x/ twice: the route registered at file.go:N already describes it` |
| two different types with one name and package path | `OpenAPI /d: the API document cannot be built: openapi: two different types are both named ... so they cannot get distinct component names; give one of them another name` |
| `ErrorStatus[T](503)` on a route with a `limit.Concurrency` | `ErrorStatus[StaleBlocks](503): a limit.Concurrency of the route answers 503 itself, so the document cannot state members for it: use a status the handler decides, such as 409 or 422` |
| `ErrorStatus[T]` of a `T` not written as an object | `ErrorStatus[Time](409): Time is not written as an object with members of its own, so it cannot add members to a problem: give a struct of exported fields, as ErrorStatus[StaleBlocks]` |
| `ErrorStatus[T]` of a `T` with `json:",omitempty"` on a pointer, an interface, an `Opt` or a `Null` | `ErrorStatus[StaleBlocks](409): StaleBlocks.Note is tagged ,omitempty on a *string, so a value written as "", [], {} or null is left out, not only a nil: write json:",omitzero", which leaves out only a nil` |
| `MediaType` that another answer of the route has | `MediaType("text/plain") is given, but an answer of status 200 already has the media type "text/plain" with a schema of its own, which this would replace: give the Bytes, File or Stream answer another media type` |
| `Info.SchemaName` gives two types one name | `OpenAPI /d: the API document cannot be built: openapi: the schema namer gave pkg/a.User and pkg/b.User the same name "Same", but each component needs its own` |
| `Info.SchemaName` gives a name with a character a component name cannot have | `OpenAPI /d: the API document cannot be built: openapi: the schema namer named pkg/a.User "Commitment List", but a component name may use only A-Z a-z 0-9 . - and _` |
| `Info.SchemaName` gives a name another type has by default | `OpenAPI /d: the API document cannot be built: openapi: the schema namer named pkg/a.User "User", which is the name pkg/b.User has without it: name both or neither` |
| a description naming no field | see [Descriptions method](#descriptions-method) |
| `Summary` or `Description` empty | `GET /x: Summary is empty`, `GET /x: Description is empty` |
| `Tag` with no name or an empty one | `GET /x: Tag is given no name`, `GET /x: Tag is given an empty name` |
| `Summary`, `Description` or `OperationID` on an `Undocumented` route | `GET /x: Summary, Description and OperationID describe an operation of the API document, which Undocumented leaves this route out of: give one or the other` |
| `ErrorStatuses` with no status | `GET /x: ErrorStatuses is given no status: name the error statuses the handler returns, as ErrorStatuses(404, 409)` |
| `ErrorStatuses` given a status outside 400 to 599 | `GET /x: ErrorStatuses is given 302, which is not an error status: give the statuses from 400 to 599 the handler returns` |
| `ErrorStatuses` given one status twice | `GET /x: ErrorStatuses is given 404 twice` |
| `ErrorStatuses` on an `Undocumented` route | `GET /x: ErrorStatuses states answers in the API document, which Undocumented leaves this route out of: give one or the other` |
| `ErrorStatuses` on a static route | `Static /s: ErrorStatuses states answers in the API document, which leaves static files out: give it to the typed routes instead` |
| `ErrorStatus` given a status outside 400 to 599 | `GET /x: ErrorStatus[StaleBlocks] is given 302, which is not an error status: give a status from 400 to 599 the handler returns` |
| `ErrorStatus` given 401 or 429 | `GET /x: ErrorStatus[StaleBlocks] is given 429, which the framework answers in a shape of its own (401 and 429 carry headers): use a status the handler decides, such as 400, 409 or 422` |
| `ErrorStatus` for a status the framework already answers on the route | `POST /x: ErrorStatus[StaleBlocks](413): the framework already answers 413 on this route with a shape of its own, so the document cannot state members for it: use a status the handler decides, such as 409 or 422` |
| `ErrorStatus` given a type that is not a struct | `GET /x: ErrorStatus[string](409): the members of an error are the fields of a struct, so T must be a struct type, as ErrorStatus[StaleBlocks](409)` |
| `ErrorStatus` given one status twice | `GET /x: ErrorStatus is given 409 twice: state the members of a status once, on the route` |
| `ErrorStatus` with a field written as a member of the problem | `GET /x: ErrorStatus[Clashing](409): a field of Clashing is written as "title", a member the problem body already has (type, title, status, detail, instance, errors, truncated, request_id): give the field another wire name with a json tag` |
| `ErrorStatus` on an `Undocumented` route | `GET /x: ErrorStatus states answers in the API document, which Undocumented leaves this route out of: give one or the other` |
| `ErrorBody` given a status outside 400 to 599 | `GET /x: ErrorBody[OAuthError] is given 302, which is not an error status: give a status from 400 to 599 the handler answers with that body, as ErrorBody[OAuthError](400)` |
| `ErrorBody` given one status twice | `GET /x: ErrorBody is given 400 twice: a status has one stated body, so give one ErrorBody for it` |
| `ErrorBody` given a type that cannot be written as JSON, or as XML for one with an `XMLName` | `GET /x: ErrorBody[chan int](400): the type cannot be written as JSON: chan int: a field of kind chan cannot be encoded` |
| `ErrorBody` given a type with a tag bites does not read in an answer | `GET /x: ErrorBody[OAuthError](400): OAuthError.Error has a binding tag, which bites does not read: ...` |
| `ErrorBody` given an answer type (`Bytes`, `OK[T]`, a `OneOf`) | `GET /x: ErrorBody[Bytes](400): T is the type the body is written from, and Bytes is the answer a handler returns: give the struct you marshal into the Bytes, as ErrorBody[OAuthError](400)` |
| `ErrorBody` given an interface, or a type that holds a `OneOf` | `GET /x: ErrorBody[interface {}](400): interface {} is an interface, which states no shape: give the concrete type the body is written from`, `GET /x: ErrorBody[[]Answer](400): T holds a OneOf2; a OneOf is a handler's return type, not a value written in a body` |
| `ErrorBody` on a route that returns no `Bytes` or `Stream` | `GET /x: ErrorBody[OAuthError](400): the handler returns User, which cannot send that body, since only a Bytes or a Stream sets its own status: send it as a bites.Bytes (bites.OneOf2[User, bites.Bytes] keeps a typed success answer), or return an error and state its status with ErrorStatuses or ErrorStatus` |
| `ErrorBody` on a WebSocket route | `WebSocket /ws: ErrorBody[OAuthError](400): a WebSocket route returns no Bytes or Stream, and refuses a handshake with problem+json: give the option to the route that sends that body` |
| `ErrorBody` on an `Undocumented` or static route | `GET /x: ErrorBody states answers in the API document, which Undocumented leaves this route out of: give one or the other`, `Static /s: ErrorBody states answers in the API document, which leaves static files out: give it to the typed routes instead` |
| a `MediaType` that is not a media type, or has a wildcard | `GET /x: MediaType "ndjson" is not a media type: give type/subtype, with no wildcard, as "application/x-ndjson" or "text/csv; charset=utf-8"` |
| `MediaType` on a route with no `Bytes`, `File` or `Stream` answer | `GET /x: MediaType is given, but every answer of the handler has a media type the API document already states (JSON, text or an event stream): MediaType is for a Bytes, File or Stream answer` |
| `SendsHeader` with a name that is not a header name | `GET /x: SendsHeader is given "E Tag", which is not a header name` |
| `SendsHeader` with `Content-Type` or `Location` | `GET /x: SendsHeader is given Content-Type, which the media type of the answer states: use MediaType`, `GET /x: SendsHeader is given Location, which the answer's type states: return a Created with Location: route.URL(in), an Accepted with its Location, or a redirect` |
| `SendsHeader` with no description | `GET /x: SendsHeader X-Total-Count has no description: say what the header means to a client, as SendsHeader[int]("X-Total-Count", "...")` |
| `SendsHeader` given one header twice | `GET /x: SendsHeader is given etag twice: state a header once, on the route` |
| `SendsHeader` of a type that is not text | `GET /x: SendsHeader[[]string] is given for X-List, but a header value is text and []string cannot be read as text (...): use a string, a number, a bool or a named type of one` |
| an `example` tag its own field refuses | `POST /x: the API description cannot describe the Body: TagExampleBody.Body.H: example:"ab" is refused by the field's own type or rules: must be between 3 and 12 characters: change the example so the field accepts it` |
| an `example` on a number `Body` member that is not JSON | `... TagExampleNotJSON.Body.N: example:"seven" is not JSON, and a Body member that is not a string has its example written as JSON (a number, true, an object or a list)` |
| a `DeprecatedFields` name that is not a field | see [`DeprecatedFields` method](#deprecatedfields-method) |
| `MediaType` or `SendsHeader` on an `Undocumented` or static route | as `ErrorStatuses` above, with the option's name: `GET /x: MediaType states answers in the API document, which Undocumented leaves this route out of: give one or the other` |
| `MediaType` or `SendsHeader` on a WebSocket route | `WebSocket /x: SendsHeader states what a handler's answer sends, but a WebSocket route answers 101 with no body, and its messages are the Socket's type` |
| an `OperationID` that is not a method name | `GET /x: OperationID "list users" is not an operationId a client generator can name a method by: start with a letter and use letters, digits, '_', '.' and '-'` |
| two `OperationID`s one method name | `GET /b: OperationID "list_users" names the same method of a generated client as the operationId "listUsers" of the route registered at file.go:N (given with OperationID): give each operation its own` |
| two routes whose method and path make one id | `GET /x/: the operationId made from the method and path, "getX", names the same method of a generated client as the operationId "getX" of the route registered at file.go:N (made from its method and path): give this route its own with OperationID` |

## Serving the document

### `Router.OpenAPI`

```go
func (r *Router) OpenAPI(path string, info Info, opts ...RouteOption)
```

OpenAPI serves the API document of the app's typed routes as `application/json` at `path`, below the Router's prefix, for GET and HEAD, with the Router's policies. It is opt-in: nothing is served at a default path, because an API description is a decision about what to publish. The document is built once, when the app starts serving, and served as the same bytes every time. Like every route it states who may read it by the Router it is on ([ADR 0102](../adr/0102-every-route-states-its-policy-or-that-it-is-public-and-a-route-that-states-neither-is-refused.md)): `app.Public().OpenAPI(...)` for anyone, or a Router from `app.Require(...)`. `opts` takes `Use` and `UseEach`; an option that describes an operation, states an answer or bounds a body is refused, since the route is not in the document and has no Input (`OpenAPI /openapi.json: an option that describes an operation (Summary, Description, OperationID, Tag, Deprecated, Undocumented) is not an option of a route the app registers for itself, ...`). The same option from [`Router.Defaults`](./app.md#routerdefaults) of the Router, or of one it was made from, is skipped.

It is refused when called twice, when `path` does not start with a slash or has a wildcard, a query or a fragment, when `Info.Title` or `Info.Version` is empty, or when a [`Server`](#server) URL is refused (the table above), and a conflict with a route of the application is raised in order, at the line that registered the second. A mistake only the whole set of types shows is returned by `Check`, naming the line that asked for the document.

The route is passed to the function of an app-level [`UseEach`](./middleware.md#useeach) with `RouteInfo.Builtin` set to `"openapi"`, so a default-deny guard sees it and must exempt it by that name or guard it (`GET /openapi.json` answers 401 behind a session guard).

Guide: [the OpenAPI document](../guide/openapi.md).

### `App.OpenAPIInfo`

```go
func (a *App) OpenAPIInfo(info Info)
```

OpenAPIInfo gives the API document its [`Info`](#info) and serves nothing, for a program that writes the document and has no route that should answer it. After it, [`App.OpenAPIDocument`](#appopenapidocument), [`bitetest.Document`](./bitetest.md#bitetestdocument), the `openapi` command of a generated application and [`bites ts`](./tools.md#bites-ts) work as they do after [`Router.OpenAPI`](#routeropenapi), and the document is the same bytes. To serve the document, call `Router.OpenAPI` instead. The `Title` is also the realm of a 401's challenge when [`Options.AuthRealm`](./app.md#options) is empty. It may be called before or after the routes are added.

| Mistake | Refusal |
|---|---|
| an empty `Title` or `Version`, or a [`Server`](#server) URL that is refused | panics: `app: OpenAPIInfo: Info.Title is empty: OpenAPI requires a title`, and the other sentences of the table above under the same prefix |
| a second call | panics: `app: OpenAPIInfo: the document has its Info already (given at file.go:N): call app.OpenAPIInfo once` |
| a call after `Check` | panics: `app: OpenAPIInfo is called after Check, which has compiled every route already: ...` |
| `OpenAPIInfo` and `Router.OpenAPI` in one app, in either order | `Check`: `OpenAPI /openapi.json: the document has its Info from app.OpenAPIInfo (at file.go:N) already, and r.OpenAPI gives it one too: keep one. Delete the OpenAPIInfo call to serve the document here, or delete this call if no route should serve it` |

Decision: [ADR 0020](../adr/0020-descriptions-come-from-registration-and-later-from-doc-comments.md).

### `App.OpenAPIDocument`

```go
func (a *App) OpenAPIDocument() ([]byte, error)
```

OpenAPIDocument returns the bytes of the API document, the JSON that [`OpenAPI`](#routeropenapi) serves, without serving it: a test that compares the document with a file checked into the repository, or a `go generate` program that writes it, calls it once the routes are registered. It builds the document of the routes registered so far, so call it after the last one; it does not start the app or freeze the routes, and a route registered afterwards is not in bytes already returned. The slice is the caller's copy and equals what the document route answers. The document takes its [`Info`](#info) from [`Router.OpenAPI`](#routeropenapi), or from [`App.OpenAPIInfo`](#appopenapiinfo) for an app that serves no document. It returns an error when neither was called (`bites: OpenAPIDocument is called, but the document has no Info: give it one with app.OpenAPIInfo(bites.Info{Title, Version}), which serves nothing, or serve the document with r.OpenAPI(path, info) on a Router`), and when the document cannot be built (two types given one component name), where serving the same app would panic. It allocates and is for a build step or a test, never for a request. The document is JSON only: the core has no YAML encoder ([ADR 0006](../adr/0006-no-third-party-dependency-in-the-core.md)), so a project that keeps `openapi.yaml` converts these bytes.

Guide: [the OpenAPI document](../guide/openapi.md#getting-the-document-without-serving-it).

### `Info`

```go
type Info struct {
	Title       string
	Version     string
	Description string
	Servers     []Server
	SchemaName  func(pkgPath, name string) string
}
```

Info is the identity of the API in its document. `Title` and `Version` are required by OpenAPI, and `Version` is the version of the API, not of OpenAPI. `Description` is optional and may use CommonMark. `Servers` are where the API is served, written as the document's top-level `servers` in the order given; without them the document has none, which OpenAPI reads as `/` on the host the document was fetched from, wrong behind a proxy that strips a prefix. They are fixed at Registration and never read from a forwarding header, since the document is the same bytes for every request ([ADR 0025](../adr/0025-no-proxy-is-trusted-by-default.md)).

`SchemaName` names the component schemas. It is called once for each Go type that becomes a component, in a fixed order, with the type's package path and the name the framework would give it (the Go name, a generic instance's type arguments appended, anything outside `A-Z a-z 0-9 . - _` written `_`), and returns the component name, or `""` to keep the default rules for that type. A name it returns is used for that type whether or not the default would collide; the `.Request`, `.RequestOpen` and `.Response` suffixes of a type whose schemas differ by mode are added after it; the types it leaves alone are named by the default rules among themselves. It is refused by `app.Check()`, which builds the document, with the line that called `OpenAPI` (the table above). Allocations: none per request, since the namer runs once, when the app starts serving ([ADR 0020](../adr/0020-descriptions-come-from-registration-and-later-from-doc-comments.md)).

### `Server`

```go
type Server struct {
	URL         string
	Description string
}
```

Server is one entry of the document's `servers`: `URL` is an absolute `http` or `https` URL (`https://api.example.com/api`) or a path on the host the document was fetched from (`/api`), with no trailing slash, query, fragment, userinfo, server variable or `.`, `..` or empty segment, since the document's paths are appended to it; `Description` is optional. Each refusal is a row of the table above.

Guide: [the OpenAPI document](../guide/openapi.md#serving-the-document). Decision: [ADR 0025](../adr/0025-no-proxy-is-trusted-by-default.md).

## Describing an operation

These are `RouteOption` values for a route. Routes that share some are given them once, on their Router, with [`Router.Defaults`](./app.md#routerdefaults); `Summary`, `Description`, `OperationID` and `Returns` go on each route. On a method the document has no name for, such as `PURGE`, an option that describes an operation or states an answer is [refused](./app.md#routerdefaults). On a WebSocket route `Summary`, `Description`, `OperationID`, `Tag`, `Deprecated`, `ErrorStatuses` and `Undocumented` apply as on any route, and `MediaType`, `SendsHeader` and `Returns` are refused, as the table above says (a `MediaType` or `SendsHeader` from `Router.Defaults` is skipped).

### `Summary`

```go
func Summary(s string) RouteOption
```

Summary sets the one-line summary of the route's operation in the API document. An empty or blank summary is refused.

### `Description`

```go
func Description(s string) RouteOption
```

Description sets the longer description of the route's operation in the API document (CommonMark is allowed).

### `Tag`

```go
func Tag(names ...string) RouteOption
```

Tag adds tags to the route's operation in the API document. A tag every route of an area shares is given to their Router with [`Router.Defaults`](./app.md#routerdefaults). A tag given twice is listed once, in the order given.

### `Deprecated`

```go
func Deprecated() RouteOption
```

Deprecated marks the route's operation deprecated in the API document: the operation gets `"deprecated": true`, which a client generator and a documentation page show as a warning. Routes that are deprecated together are on a Router that is given it with [`Router.Defaults`](./app.md#routerdefaults). A route that is not deprecated has no `deprecated` member. It also sets [`RouteInfo.Deprecated`](./middleware.md#routeinfo), which a `UseEach` function reads to add the `Deprecation` and `Sunset` headers itself; the framework sends no header. On a Static or `Undocumented` route, which the document has no operation for, it is accepted and still reaches `RouteInfo`. Only the operation is marked: a deprecated field or parameter is not part of it.

### `OperationID`

```go
func OperationID(id string) RouteOption
```

OperationID sets the `operationId` of the route's operation, which a client generator (openapi-generator, oapi-codegen) turns into the name of the method that calls it ([ADR 0020](../adr/0020-descriptions-come-from-registration-and-later-from-doc-comments.md)). Without it the id is made from the method and the path: the method in lower case, each literal segment as words with a capital each, and each wildcard as `By` and its name, so `GET /users/{id}/orders` is `getUsersByIdOrders`, `POST /api.v1/user-groups` is `postApiV1UserGroups` and `GET /` is `getRoot`. The id must start with a letter and hold only letters, digits, `_`, `.` and `-`. Two operations whose ids differ only in case or in those three marks are refused at the second route's Registration, given or made, since a generator makes one method name of both; renaming a handler never changes an id, and changing a path changes the made one. It is refused on an `Undocumented` route and on `Static`.

<!-- compiles: body -->

```go
app.Public().Get("/users/{id}", func(ctx context.Context, in struct {
	ID int64 `path:"id"`
}) (bites.Text, error) {
	return bites.Text{Body: "ada"}, nil
}, bites.OperationID("getUser"))
```

### `ErrorStatuses`

```go
func ErrorStatuses(statuses ...int) RouteOption
```

ErrorStatuses states the error statuses the route's handler, or its Providers, may return, so the document lists each as a problem+json response (a reference to `components.responses.Error`) beside the ones the framework states itself: the 400 of the Input, the 401 of a credential, the 413 and 415 of a body, the 429 and 403 of the first-party middleware. A status the framework already states keeps its own response: `ErrorStatuses(400)` on a route with an Input leaves its 400 as `InvalidInput`. A 429 is a reference to `components.responses.TooManyRequests`, the rate limit's answer with `Retry-After`, `RateLimit-Policy` and `RateLimit`: that is how a Provider that calls [`limit.Rate.Allow`](./limit.md#limitrateallow) states its limit, since the document cannot see a call inside a Provider. It does not limit what the handler may return: an error status not named is still sent, and the operation's `default` response covers it. For statuses the handlers of several routes share, give it to their Router with [`Router.Defaults`](./app.md#routerdefaults). Refused, as the table above says: no status, a status outside 400 to 599, a status named twice in one call, and the option given to an `Undocumented` or static route. Allocations: none per request; it is read once, when the document is built. Decision: [ADR 0069](../adr/0069-the-api-document-states-what-a-routes-providers-and-middleware-ask-and-answer-and-a-route-can-be-left-out.md). A handler whose error is answered with a status the document does not list, carried by the error or given by [`Options.ErrorMapper`](./errors.md#optionserrormapper), is answered as before, and a Warn is logged once for each route and status saying to state it here. [`bites vet`](./tools.md#bites-vet) reports one before the app runs.

<!-- compiles: body -->

```go
app.Public().Delete("/rooms/{id}", func(ctx context.Context, in struct {
	ID int64 `path:"id"`
}) (bites.NoContent, error) {
	return bites.NoContent{}, bites.NotFound("no room with this id")
}, bites.ErrorStatuses(404, 409))
```

### `ErrorStatus`

```go
func ErrorStatus[T any](status int) RouteOption
```

ErrorStatus states an error status the route's handler may return together with the type of the members its answer carries, so the document, and the client types generated from it, say what the problem body holds beyond the framework's own members. The response for that status is `application/problem+json` whose schema is `allOf` the problem's members (`title`, `status`, `detail`, `request_id`, `code`, `errors`, `truncated`) and the schema of `T`, a named component with the wire names of its fields. On a route that already has a 400 (from its Input or a credential), `ErrorStatus[T](400)` writes an `anyOf` schema covering both the framework's validation 400 and the typed 400. The handler sends the data with [`WithMembers`](./errors.md#statuserrorwithmembers), which writes `T` with the response codec. `T` must be a struct written as an object with members of its own (not a `time.Time`, an `Opt` or a union). It is the typed form of [`ErrorStatuses`](#errorstatuses) for one status, and replaces it for that status when both name it. It states and does not check: an error that carries members of a type the route does not state is still sent, and logged at `WARN` with the option to add. Refused, as the table above says: a status outside 400 to 599; 401 and 429, which the framework answers with headers of their own; a status the framework already answers on the route (413 and 415 on a route with a body); a `T` that is not a struct or cannot be written as JSON; a field of `T` written as `type`, `title`, `status`, `detail`, `instance`, `errors`, `truncated` or `request_id`; a status named twice on a route; and the option on an `Undocumented` or static route. Allocations: none per request; it is read once, when the document is built. Decision: [ADR 0088](../adr/0088-an-error-that-carries-data-states-its-type-with-error-status-and-sends-it-with-members.md).

<!-- compiles: decls -->

```go
type StaleBlocks struct {
	Conflicts []string
}

func registerOps(app *bites.App) {
	app.Public().Post("/docs/{id}/ops", func(ctx context.Context, in struct {
		ID int64 `path:"id"`
	}) (bites.NoContent, error) {
		return bites.NoContent{}, bites.Conflict("stale batch").WithMembers(StaleBlocks{Conflicts: []string{"b1"}})
	}, bites.ErrorStatus[StaleBlocks](409))
}
```

### `ErrorBody`

```go
func ErrorBody[T any](status int) RouteOption
```

ErrorBody is for a protocol that fixes the body of its error, such as OAuth's `{"error": "invalid_grant"}`. It is not a way to restyle errors: an application's own error is returned as an [error](./errors.md), which is problem+json. It states that the route's answer with `status` may be a `T` written as JSON, `application/json`, instead of a problem. A `T` with an `XMLName` is stated as `application/xml`.

The handler sends the answer itself, as a [`Bytes`](./responses.md#bytes) or a [`Stream`](./responses.md#stream) with that `Status`. ErrorBody writes nothing and checks nothing at run time. [`bitetest`](./bitetest.md) holds the body to `T`, so write it under `T`'s wire names (`json` tags, with `encoding/json`).

| At `status` | The document holds |
|---|---|
| the framework answers a problem (an Input's 400, a credential's 401, a rate limit's 429) | both media types; the headers of the problem stay |
| `ErrorStatuses` or `ErrorStatus[U]` names it too | both media types |
| 500, 503, and 408 on a route with a body | both media types, since the framework answers these on its own |
| anything else | `T` alone; an error returned with that status needs `ErrorStatuses` |

`T` is described as a response. It is refused, as the table above says: a status outside 400 to 599 or given twice by one scope; a `T` that cannot be written, has a foreign tag, is an interface or is an answer type; a route that returns neither a `Bytes` nor a `Stream` (alone, in a `OneOf` or among `Returns`); and an `Undocumented` or static route. A route skips one from [`Router.Defaults`](./app.md#routerdefaults) that it cannot use, and a route's own for the same status replaces it. Allocations: none per request; it is read once, at Registration. Decision: [ADR 0012](../adr/0012-client-errors-are-400-problem-json.md).

<!-- compiles: decls -->

```go
type OAuthError struct {
	Error string `json:"error"`
}

func registerRevoke(app *bites.App) {
	app.Public().Post("/oauth/revoke", func(ctx context.Context, in struct {
		Form struct {
			Token string `form:"token"`
		}
	}) (bites.Bytes, error) {
		return bites.Bytes{Status: 400, ContentType: "application/json", Body: []byte(`{"error":"unsupported_token_type"}`)}, nil
	}, bites.ErrorBody[OAuthError](400))
}
```

### `MediaType`

```go
func MediaType(media string) RouteOption
```

MediaType states the media type of what a `Bytes`, `File` or `Stream` answer of the route sends, so the document says `application/x-ndjson` where it would say any type (`*/*`). The handler sets the type at run time, where Registration cannot see it. It is refused on a route whose answers all have a media type the document already states (JSON, text, an event stream), and on a media type that is not `type/subtype` or has a wildcard. It states and does not check: an answer of another type is still sent as it is. Allocations: none per request. Decision: [ADR 0069](../adr/0069-the-api-document-states-what-a-routes-providers-and-middleware-ask-and-answer-and-a-route-can-be-left-out.md).

<!-- compiles: body -->

```go
app.Public().Get("/report.csv", func(ctx context.Context, in struct{}) (bites.Bytes, error) {
	return bites.Bytes{ContentType: "text/csv; charset=utf-8", Body: []byte("id,name\n1,ada\n")}, nil
}, bites.MediaType("text/csv; charset=utf-8"))
```

### `SendsHeader`

```go
func SendsHeader[T any](name, description string) RouteOption
```

SendsHeader states one response header the route's handler sets on a success answer, so the document lists it on every success status beside the ones the framework states itself (a `Created`'s `Location`, a `File`'s `ETag`). `T` is the Go type of the value and gives the header's schema as it does for a `Query` field (a number is an `integer`; a header has no field, so it states no rule tag or example); `description` says what the header means and may not be empty. The header is optional; a handler sends it only through the `Header` of the value it returns. Where the framework already states the header, the route's description replaces it. Refused: a name that is not a header name, an empty description, a name given twice, `Content-Type` (use `MediaType`) and `Location` (the answer's type states it: a `Created`, an `Accepted` or a redirect), a `T` that is not text (a struct, a slice, a map), and the option on an `Undocumented`, WebSocket or static route. It states and does not check: a header not named is still sent. Allocations: none per request. Decision: [ADR 0020](../adr/0020-descriptions-come-from-registration-and-later-from-doc-comments.md), [ADR 0069](../adr/0069-the-api-document-states-what-a-routes-providers-and-middleware-ask-and-answer-and-a-route-can-be-left-out.md).

<!-- compiles: body -->

```go
app.Public().Get("/notes/{id}", func(ctx context.Context, in struct {
	ID int64 `path:"id"`
}) (bites.OK[string], error) {
	return bites.OK[string]{Body: "a note", ETag: bites.ETagOf("4"), Header: bites.Header{"X-Total-Count": {"12"}}}, nil
}, bites.SendsHeader[string]("ETag", "The version of the note."), bites.SendsHeader[int]("X-Total-Count", "How many notes match, before paging."))
```

### `Undocumented`

```go
func Undocumented() RouteOption
```

Undocumented leaves the route out of the API document ([ADR 0069](../adr/0069-the-api-document-states-what-a-routes-providers-and-middleware-ask-and-answer-and-a-route-can-be-left-out.md)): a mounted `http.Handler`, the documentation page, an internal or debugging route. The route is served as any other; it is not in `paths`, its types are not described (so a type the document could not describe is not refused there), and the check that the document can hold its path is not made. A `Tag` or `Deprecated` on it reaches [`RouteInfo`](./middleware.md#routeinfo) only; a `Summary` or `Description` on the same route is refused, and so is `Undocumented` on a Static route, which the document never holds. [`stdhttp.Handle`](./stdhttp.md#stdhttphandle) and [`docsui.Mount`](./docsui.md#docsuimount) give it to their routes. It hides the route from the document, not from a client.

<!-- compiles: body -->

```go
app.Public().Get("/internal/state", func(ctx context.Context, in struct{}) (bites.Text, error) {
	return bites.Text{Body: "ok"}, nil
}, bites.Undocumented())
```

### Descriptions method

A field's description is the doc comment above it (or the comment after it on its line), and `bites-doc` writes it into `bites_descriptions_gen.go` as an optional method of the struct type, which returns the descriptions by Go field name ([doc comments](../guide/doc-comments.md), [ADR 0072](../adr/0072-descriptions-are-generated-from-doc-comments-by-bites-doc.md)):

```go
func (UserBody) Descriptions() map[string]string
```

The method is the form the core reads and the generator is the only thing that writes it: `bites-doc` refuses a type that declares `Descriptions` by hand, so a field has one spelling of its prose, the comment. The description lands on the property (or the parameter); a property that is a `$ref` carries it beside the reference. The method may be on a Body type, on a type in a response, on a type nested in either, and on an Input (or a struct of tagged fields embedded in one), where it describes the `path`, `query`, `header` and `cookie` parameters by Go field name. Each name is checked at Registration against the fields the codec reads and writes for the type (so a field left out with `json:"-"`, or a field renamed since the last `go generate`, is a panic listing the fields that exist), and a nested type's method is checked only where the document reaches it. The checks are rows of the refusal table:

| Where | Message (after the route label) |
|---|---|
| a Body | `the API description cannot describe the Body: typoBody.Descriptions names Nmae, which is not a field of typoBody on the wire (its fields: Name)` |
| a response | `the API description cannot describe the response typoOut: typoOut.Descriptions names Totl, which is not a field of typoOut on the wire (its fields: Total)` |
| an Input | `TypoQueryIn.Descriptions names Pag, which is not a field of typoQuery (its fields: Page)` |

<!-- compiles: decls -->

```go
// NewUser is what a client sends to make a user.
type NewUser struct {
	// Name is the name shown to other users.
	Name string
	// Email is where the confirmation is sent.
	Email string
}

type CreateUser struct{ Body NewUser }

func createUser(ctx context.Context, in CreateUser) (bites.Created[NewUser], error) {
	return bites.Created[NewUser]{Body: in.Body, Location: "/users/1"}, nil
}
```

**An anonymous `Body` or `Form`.** An unnamed struct has no type to carry a method, so the Input that holds it describes its fields by dotted names in its own `Descriptions` and `DeprecatedFields`: `Body.Title`, `Body.Inner.N` for a struct inside it, `Body.Tags.Name` for the fields of the elements of a list, and `Form.Name` for a `Form`. `bites-doc` writes them from the comments of those fields. Each name is checked against the wire fields of the unnamed structs of that section, and a struct with its own name inside the body describes its own fields (a dotted name that reaches into it is refused). A key of the Input that is not the name of one of its fields and not a dotted name of its `Body` or `Form` is refused too, whether or not the Input has a `path`, `query`, `header` or `cookie` field. These are rows of the refusal table:

| Where | Message (after the route label) |
|---|---|
| a dotted name that names no field | `AnonKeyTypoIn.Descriptions names Body.Titel, which is not a field of the anonymous Body struct on the wire (its fields: Body.Title)` |
| a dotted name in `DeprecatedFields` | `AnonDeprecatedTypoIn.DeprecatedFields names Body.Titel, which is not a field of the anonymous Body struct on the wire (its fields: Body.Title)` |
| a dotted name for a `Body` of a named type | `AnonNamedBodyIn.Descriptions names Body.Title, but the Body of AnonNamedBodyIn is typoNamedBody, which is not an anonymous struct: a named type describes its own fields (write the comment on the field of typoNamedBody), and Body has no fields of its own` |
| a dotted name that does not start with `Body` or `Form` | `AnonOtherHeadIn.Descriptions names Query.Page, which is not a field of AnonOtherHeadIn (its fields: Page); a name with a dot is Body.<field> or Form.<field>, a field of an anonymous Body or Form struct` |
| a name of an Input with no text section that is no field | `AnonNoSectionIn.Descriptions names Title, which is not a field of AnonNoSectionIn (its fields: Body)` |

A key that is the name of a field which is no parameter is accepted. `Body` or `Form` is the description of the `requestBody`. A provided field's states nothing.

**Embedded fields.** An Input built from embedded structs of tagged fields, `struct{ FilterQuery; Paging }`, is described by each embedded struct's own method, which describes that struct's own fields; Go promotes neither method when both exist, so the framework reads each type's own, and an embedded type in another package describes itself if that package runs `bites-doc`. The Input's own method, when the generator wrote one, may describe any field, embedded ones included, and wins over an embedded type's entry for the same field. A method that exists only because one embedded type has it, promoted, is not the Input's own. Each method's names are checked against the fields of the type that declares it, so an embedded type that names a field it lacks is a panic naming that type:

| Where | Message (after the route label) |
|---|---|
| an embedded struct of tagged fields | `typoQuery.Descriptions names Pag, which is not a field of typoQuery (its fields: Page)` |

Two embedded types cannot describe one field: a field of one name in both is two parameters with one wire name, which is already refused. An embedded struct in a JSON `Body` is not covered by this; its fields are read by the codec. The fields of an anonymous struct, `Body struct{ Title string }`, have no method to hang a description on: `bites-doc` says so and the fix is a named body type.

### example tag

A field may have the tag `example:"..."`, the value the document states beside the field's schema as `examples: [value]`, in a parameter, a body member, a `Form` field and a response member:

```go
Handle string `validate:"min=3,max=12" example:"ayu_k"`
```

It is checked once at Registration as a request's value would be, so every rule of the field applies to it: a path, query, header, cookie or `Form` field's example is decoded as a client would send it, and a `Body` member's is JSON; a list written as text takes its elements separated by commas (`example:"1,2"`); a value the server only writes is not checked (`example:"20"`, `example:"true"`, `example:"{\"city\":\"Bandung\"}"`), or the text itself for a member written as a JSON string. A number or boolean parameter's example is stated as the JSON value, `20` and not `"20"`. Refused at Registration, naming the field: an example the field's type or rules refuse, a `Body` member's example that is not JSON, and an example on a file. A type does not carry its example: an `Example() T` method is not read ([input](./input.md#rule-methods-are-not-read)). The zero value is no tag: the document states no example. Allocations: none per request. Decision: [ADR 0020](../adr/0020-descriptions-come-from-registration-and-later-from-doc-comments.md).

### DeprecatedFields method

A field is deprecated by a paragraph of its doc comment that starts with `Deprecated:`, the convention of `go doc`. `bites-doc` writes the Go names of those fields into an optional method of the struct type, in the same generated file as `Descriptions`, and refuses a type that declares it by hand:

```go
func (SearchQuery) DeprecatedFields() []string
```

A `path`, `query`, `header` or `cookie` field is a deprecated parameter (`deprecated: true`); a field of a Body, a response and the types nested in them is a deprecated property. It is found where `Descriptions` is, through embedded structs, with the outer struct's own method winning, and the paragraph stays in the description so the document says why and what to use. A name that is not a field of the struct is refused at Registration, listing the fields there are, as for `Descriptions`: `exStaleDeprecation.DeprecatedFields names Nmae, which is not a field of exStaleDeprecation on the wire (its fields: Name)`, and for an Input `TypoQueryIn.DeprecatedFields names Nmae, which is not a field of typoQuery (its fields: Name)`. A deprecated field is still accepted and still sent; the document states it. `Deprecated()` on a route deprecates the whole operation. The zero value is no paragraph: nothing is deprecated. Allocations: none per request. Decision: [ADR 0020](../adr/0020-descriptions-come-from-registration-and-later-from-doc-comments.md).

The doc comment is the only place a field's prose comes from, and a route option the only place an operation's does. The response types, `Returns` and the statuses of the wrappers are in [responses](./responses.md).
