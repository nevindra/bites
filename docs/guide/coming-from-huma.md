# Coming from Huma

**Move a Huma API to bites one group of routes at a time, and map each Huma spelling to its bites one.**

**Reference:** [the reference](../reference/README.md) · **Design:** [Principles](../design/principles.md)

Both take a typed Input, return a typed value and write the OpenAPI document from those types. Huma sits on a router of your choice. bites is the server, and refuses a mistake in your types before the first request.

The Huma spellings are those of v2.40.0, and are not compiled here. Every bites block marked to compile is compiled by `go test`.

## Moving one group of routes at a time

bites owns the listener, and the mux your Huma API is built on is mounted inside it.

<!-- compiles: decls -->
```go
type GetInvoice struct {
	ID int64 `path:"id"`
}

type Invoice struct{ ID int64 }

func getInvoice(_ context.Context, in GetInvoice) (Invoice, error) {
	return Invoice{ID: in.ID}, nil
}
```
<!-- compiles: body -->
```go
mux := http.NewServeMux()                 // the mux you give humago.New
stdhttp.Handle(app.Public(), "/", mux)    // everything not moved yet
billing := app.Public().Group("/billing") // moved: give it its policy here
billing.Get("/invoices/{id}", getInvoice)
```
- A typed route wins over the mount. Everything else falls through to Huma.
- Move one group a step: register its routes on a Router, delete them from Huma, deploy.
- A moved route no longer passes a Huma middleware. Give it a policy and app middleware first.
- Delete the mount when the last group has moved.

See [moving an existing net/http application](./mounting-net-http.md#moving-an-existing-nethttp-application) for what changes for the routes still in Huma.

## Operations

| Huma | bites |
|---|---|
| `huma.Register(api, huma.Operation{Method: "GET", Path: p}, h)`, `huma.Get(api, p, h)` | `r.Get(p, h)`, on a `Router` from `app.Public()` or `app.Require(policy)` |
| `func(ctx, *In) (*Out, error)` | `func(ctx, In) (Out, error)`: a pointer Input is refused |
| an output struct with `Body` | return the value itself |
| `DefaultStatus: 201` | return [`bites.Created[T]`](../reference/responses.md#created) |
| a `header:"..."` field of the output | `Header` on a [status wrapper](./responses.md#setting-headers) |
| `huma.NewGroup(api, "/v1")` | `r.Group("/v1")` |
| `OperationID`, `Summary`, `Description`, `Tags`, `Deprecated` | the route options `bites.OperationID`, `Summary`, `Description`, `Tag`, `Deprecated()` |
| `Hidden: true` | `bites.Undocumented()` |
| `Errors: []int{404}` | `bites.ErrorStatuses(404)` |
| `MaxBodyBytes`, 1 MiB | [`bites.MaxBody(n)`](./limits.md#raising-the-body-limit-for-one-route), 1 MiB |

An operation with no id is named from its method and path. Huma writes `get-users-by-id`, bites `getUsersById`. Pass [`bites.OperationID`](../reference/openapi.md#operationid) to keep a generated client's method names.

## Middleware and auth

| Huma | bites |
|---|---|
| `api.UseMiddleware(mw)` | [`app.Use(mw)`](./middleware.md#registering-middleware-on-the-app-a-router-or-a-route), which sees every request, a 404 included |
| `ctx.Operation()` in a middleware | [`app.UseEach(fn)`](../reference/middleware.md#useeach) builds one for each route |
| `Operation.Middlewares` | `bites.Use(mw)` on the route |
| a middleware that checks the caller, and `Security` | `app.Require(policy)`; the document states it ([policies](./policies.md)) |
| `huma.WithValue(ctx, key, user)` | a [Provider](./providers.md) of `User`, and a field `User User` in the Input |
| `huma.WriteErr(api, ctx, 401, "...")` | return an error |
| a `Resolve` method on the Input | a `Validate` method, or a Provider for what it loads. `Resolve` is not called |

## Errors

| Huma | bites |
|---|---|
| `huma.Error404NotFound("no item")` | `bites.NotFound("no item")` |
| `huma.Error422UnprocessableEntity("...")` | `bites.UnprocessableEntity("...")`, or `bites.InvalidAt("body.name", "is taken")` for one field |
| `huma.NewError(423, "...")` | `bites.NewError(423, "...")` |
| `huma.Error500InternalServerError("...", err)` | return `err`: a 500 with no detail, the error logged |
| `errors[].location`, `message`, `value` | `location` and `message`, often a `rule`; the value is never echoed |

The constructors format like `fmt.Errorf`: `bites.NotFound("no item %d", id)`. An error of your own is mapped once, by [`Options.ErrorMapper`](../reference/errors.md#optionserrormapper).

A 400 that lists `errors` also has a `detail` line made from the first one, such as `body.age: expected an integer of at least 1 (and 1 more)` ([reading a 400](./errors.md#reading-a-400)).

## Validation tags

A rule is a `validate` tag, and a description is a doc comment.

| Huma | bites |
|---|---|
| `minLength:"1" maxLength:"200"` | `validate:"min=1,max=200"` |
| `minimum:"1" maximum:"100"` | `validate:"min=1,max=100"` |
| `exclusiveMinimum:"0"` | `validate:"gt=0"` on a float, `min=1` on an integer |
| `multipleOf:"5"` | `validate:"multipleof=5"` |
| `minItems`, `maxItems`, `uniqueItems:"true"` | `validate:"min=1,max=8,unique"` |
| `enum:"a,b"` | `validate:"oneof=a b"` |
| `pattern`, `example` | the same tags |
| `format:"email"` | `validate:"email"` |
| `format:"uuid"`, `"date"`, `"date-time"` | the types `uuid.UUID`, `bites.Date`, `time.Time` |
| `readOnly:"true"` | `validate:"readonly"` |
| `doc:"..."` | the field's doc comment, read by [`bites-doc`](./doc-comments.md) |
| `deprecated:"true"` | a `Deprecated:` paragraph in the doc comment |
| `nullable:"true"` | the type `bites.Null[T]` |
| `writeOnly:"true"` | a type of its own for the answer, without the member |
| `const:"a"` | `validate:"oneof=a"` |
| `timeFormat:"..."` | a type of your own with `MarshalText` and `UnmarshalText` |
| `additionalProperties:"true"` | [`AcceptUnknownMembers()`](../reference/input.md#acceptunknownmembers) on the route, or a map |

A Huma tag bites does not read is refused at Registration with the bites spelling, in an Input, a `Body` and an answer. `app.Check()` lists all of them in one run.

- An answer's bounds (`minLength`, `maximum`) are not checked or documented. Drop those tags.
- An output struct with a `header` field beside its `Body` is refused. Return [`bites.OK[T]`](../reference/responses.md#ok).
- A type used by a Huma route and a bites route cannot keep its Huma tags. Give the moved route a type of its own.

See [validation](./validation.md).

## Optional fields

Huma makes a query, header or cookie field optional unless it says `required:"true"`. In bites every plain field is required, wherever it comes from.

| Huma | bites |
|---|---|
| an optional query, header or cookie field | [`bites.Opt[T]`](../reference/input.md#opt), or a `default` tag |
| `json:",omitempty"` or `required:"false"` in a Body | `bites.Opt[T]`; `omitempty` does not make a request member optional |
| `json:",omitempty"` on a `*T` of an output | `json:",omitzero"`, which leaves out only nil; `omitempty` is [refused](./responses.md#how-a-value-becomes-json) |
| `json:",omitempty"` on a number or a `bool` of an output | `json:",omitzero"`; under `omitempty` bites writes `0` and `false` |
| `default:"20"` on a body member | `bites.Opt[T]`, read with `in.Body.Size.Or(20)` |
| a pointer a client may send as `null` | `bites.Null[T]`, or `Opt[Null[T]]` for a PATCH |
| `Body *T` | `Body bites.Opt[T]` |
| `RawBody []byte` | `Body []byte` |
| `query:"tags"`, one comma-separated value | `query:"tags,comma"` |
| `query:"tags,explode"`, a repeated key | `query:"tags"` |

The comma row is the one that fails without an error: `?tags=a,b` read by `query:"tags"` is one value, `a,b`.

## What behaves differently

| Case | bites | What to do |
|---|---|---|
| A query key the Input does not name | 400 naming it | [`AcceptUnknownQueryKeys()`](../reference/input.md#acceptunknownquerykeys) where others add keys, such as an OAuth callback |
| A list or a cookie that was not sent | 400 `required` | Make it an `Opt`; "who is signed in" with no cookie then answers your 401 |
| The same key twice for one value | 400 `sent more than once` | Send it once |
| `null` for an optional member | 400 `must not be null` | `Opt[Null[T]]` |
| An empty value for a number, an id or an enum, `?dealId=` | 400 | Leave the key out |
| A body with no `Content-Type` | 415 | Send `Content-Type: application/json` |
| A request line and headers over **8 KiB** | 431, where `net/http` allows **1 MiB**. A long list of ids in the URL, cookies and CDN headers add up | Raise [`MaxHead`](./limits.md) in `Options.Limits` |
| A GET, HEAD or DELETE with a body | `Check` refuses a `Body` there. The mount passes it on until the route moves | Put the ids in the query, or make it a POST |
| Invalid input | 400, never 422 | Change a client that switches on 422 |
| `Use` and `UseEach` | They cover every route, registered before or after | A route that was open because of its order in Huma is now covered |
| A 302 answering a GET | There is no 301 or 302 | Return [`bites.SeeOther`](../reference/responses.md#seeother) |
| `$schema` and `Link`, added by Huma's default config | Neither is sent, and a body that sends `$schema` back is a 400 | Stop clients sending it, or take [`AcceptUnknownMembers()`](../reference/input.md#acceptunknownmembers) |

## The document

| Huma | bites |
|---|---|
| `/openapi.json`, served by default | nothing until you ask: [`app.Public().OpenAPI("/openapi.json", bites.Info{...})`](./openapi.md#serving-the-document) |
| `/openapi.yaml` | JSON only; convert it |
| `/docs` | [`docsui.Mount`](./api-docs-ui.md) |
| `api.OpenAPI()` | [`app.OpenAPIDocument()`](./openapi.md#getting-the-document-without-serving-it) |
| `api.OpenAPI()` with no route that serves it | [`app.OpenAPIInfo(info)`](../reference/openapi.md#appopenapiinfo), then `app.OpenAPIDocument()` |

While routes are being moved there are two documents. The mount keeps serving Huma's, so give bites' another path until the end.

- A `*T` member with `omitempty` in an answer is refused, because it would also leave out `""`. Write `omitzero`.
- A doc comment paragraph that starts with `Internal:` is not published.

## Running and testing

| Huma | bites |
|---|---|
| `http.ListenAndServe(":8080", mux)` | `app.ListenAndServe(ctx, ":8080")`, which drains when `ctx` ends |
| `humatest.New(t)` | [`bitetest.New(t, app)`](./testing.md) |
