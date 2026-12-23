# Responses

**Return a plain value for a 200 with JSON, or a wrapper type to choose another status and carry headers and cookies.**

**Reference:** [Responses](../reference/responses.md) · **Design:** [Responses](../design/responses.md)

## Answering with a plain value

A handler that returns a value `T` answers 200, with `T` as JSON and `Content-Type: application/json`. A plain `T` is the same as [`OK[T]`](../reference/responses.md#ok) with no headers or cookies.

There is no content negotiation: a typed value is always JSON. The running example of this page is a document:

<!-- compiles: decls -->
```go
type Doc struct {
	ID    int64
	Title string
}

type GetDoc struct {
	ID int64 `path:"id"`
}

type CreateDoc struct {
	Body struct {
		Title string `validate:"min=1"`
	}
}

// Docs holds what the handlers need; show is the Route of GET /docs/{id}, kept from
// app.Public().Get("/docs/{id}", docs.Get) where the routes are registered.
type Docs struct {
	show bites.Route[GetDoc]
}

func (d *Docs) Create(ctx context.Context, in CreateDoc) (bites.Created[Doc], error) {
	doc := Doc{ID: 42, Title: in.Body.Title}
	return bites.Created[Doc]{Body: doc, Location: d.show.URL(GetDoc{ID: doc.ID})}, nil
}
```

A handler may return `*Doc`. `return nil, nil` is a logged **500**, not a 200 `null`: return a value, or an error such as `bites.NotFound(...)`. A `bitetest` test fails on it unless it calls `ExpectMistake`.

## How a value becomes JSON

The returned struct is written field by field:

| In the Go type | In the JSON |
|---|---|
| `PageSize int` | `"page_size"`, by the app's [naming policy](../reference/app.md#namingpolicy) |
| a field tagged `json:"displayName"` | `"displayName"`: the tag wins over the policy |
| a field tagged `json:"-"` | not written, so a password hash stays in the app |
| an unexported field | not written |
| a string, list or map tagged `json:",omitempty"` | left out when it would be `""`, `[]` or `{}`; `0` and `false` are written |
| a field tagged `json:",omitzero"` | left out when it is the zero value, or its `IsZero` method says so |
| an absent [`Opt[T]`](../reference/input.md#opt) | left out |
| a null [`Null[T]`](../reference/input.md#null), a nil pointer | `null` |
| a nil slice, a nil map | `[]`, `{}`, never `null` |
| `[]byte` | base64, `"aGk="`; a nil one is `""` |
| `time.Time` | RFC 3339 with its offset, to the nanosecond: `"2026-01-02T03:04:05.123456789Z"` |
| [`Date`](../reference/input.md#date), `uuid.UUID`, [`ULID`](../reference/input.md#ulid) | their text form |
| `int64` | every digit. A JavaScript client reads only **53 bits** exactly |
| `json.RawMessage` | the JSON it holds, compacted |
| `time.Duration` | refused at Registration: use an `int` named for its unit |

A pointer, an interface, an `Opt` and a `Null` take no `omitempty`: Registration refuses it. It would also leave out a value that is there, such as `""`. To leave out a nil pointer, write `omitzero`. An unset `Opt` needs no tag.

The API document follows the same rules. A member one of the two tags may leave out is not required. It allows `null` only if a `null` can be written:

| Field | In the answer's schema |
|---|---|
| `*string` or `Null[string]` | required, `string` or `null` |
| the same, tagged `,omitzero` | optional, `string` |
| `string` tagged `,omitempty` | optional, `string` |
| `Opt[Null[string]]` | optional, `string` or `null`: a set null is written |

A struct embedded in the returned type is flattened into the parent object. Two fields that end with one wire name after flattening are refused at Registration.

A type that writes its own JSON states its shape first: see [a type that writes its own JSON](./requests.md#a-type-that-writes-its-own-json).

## Answering 201 with a Location

[`Created`](../reference/responses.md#created) is a 201 with a JSON body and, when there is one, the `Location` of what was made. [`NewCreated`](../reference/responses.md#newcreated) takes both and infers the type. Build the `Location` with [`Route.URL`](../reference/app.md#routeurl) from the typed Route of the record. The URL comes from the route that serves the record, never from a string put together by hand, so it cannot drift from the pattern.

```http
POST /docs HTTP/1.1
Content-Type: application/json

{"title":"Plan"}

HTTP/1.1 201 Created
Location: /docs/42
Content-Type: application/json

{"id":42,"title":"Plan"}
```

`Location` is optional. The API document states it as such, with no option to give.

<!-- compiles: decls -->
```go
func createKey(ctx context.Context, in struct{}) (bites.Created[string], error) {
	return bites.NewCreated("k-1", ""), nil // a 201 with no Location: no route shows one key
}
```

- Return the error before you build the `Location`. A failed write leaves an empty record.
- A `URL` that cannot be built (the zero `Route`, an empty path value) panics with a `*LinkError` naming the route and the field. That is a logged **500**.

## The other status wrappers

Each wrapper is a type with the fields its status needs, plus `Header` and `Cookies`. The status is declared in the type, so the API description can state it.

| Wrapper | Status | Fields beyond `Header` and `Cookies` |
|---|---|---|
| [`OK[T]`](../reference/responses.md#ok) | 200, or 304 on a GET whose `If-None-Match` names its `ETag` | `Body`, `ETag` ([conditional requests](./conditional-requests.md)) |
| [`Created[T]`](../reference/responses.md#created) | 201 | `Body`, `Location`, `ETag` |
| [`Accepted[T]`](../reference/responses.md#accepted) | 202 | `Body`, `Location`, `ETag` |
| [`NoContent`](../reference/responses.md#nocontent) | 204 | none, no body |
| [`NotModified`](../reference/responses.md#notmodified) | 304 | none, no body; put the `ETag` in `Header` |
| [`Redirect`](../reference/responses.md#redirect) | 307 | `Location` |
| [`RedirectPermanent`](../reference/responses.md#redirectpermanent) | 308 | `Location` |
| [`SeeOther`](../reference/responses.md#seeother) | 303 | `Location` |

- A redirect with an empty `Location` is a logged 500, because it can only be a mistake.
- 301 and 302 are not offered. A client may turn the POST they answer into a GET, which 303, 307 and 308 each say plainly.
- The zero `ETag` sends no tag.
- [`NewOK`](../reference/responses.md#newok), [`NewCreated`](../reference/responses.md#newcreated) and [`NewAccepted`](../reference/responses.md#newaccepted) infer the type from the body. Write the literal to set `Location` on an `Accepted`, or `ETag`.
- A wrapper never answers an error status. Error statuses come from the returned error ([Errors](./errors.md)).

<!-- compiles: decls -->
```go
func startExport(ctx context.Context, in struct{}) (bites.Accepted[string], error) {
	return bites.Accepted[string]{Body: "queued", Location: "/exports/9"}, nil
}

func startImport(ctx context.Context, in struct{}) (bites.Accepted[string], error) {
	return bites.NewAccepted("queued"), nil
}

func afterLogin(ctx context.Context, in struct{}) (bites.SeeOther, error) {
	return bites.SeeOther{Location: "/home"}, nil
}

func movedPermanently(ctx context.Context, in struct{}) (bites.RedirectPermanent, error) {
	return bites.RedirectPermanent{Location: "/docs"}, nil
}
```

## Setting headers

`Header` on any wrapper is a map of response headers. [`Header.Set`](../reference/responses.md#headerset) replaces a name and [`Header.Add`](../reference/responses.md#headeradd) appends. Both make the map on first use, so the zero `Header` of a fresh wrapper takes them and nothing panics. A literal works as well.

<!-- compiles: decls -->
```go
func getDoc(ctx context.Context, in GetDoc) (bites.OK[Doc], error) {
	out := bites.OK[Doc]{Body: Doc{ID: in.ID, Title: "Plan"}, ETag: bites.ETagOf("v1")}
	out.Header.Set("Cache-Control", "max-age=60")
	return out, nil
}
```

```http
GET /docs/42 HTTP/1.1

HTTP/1.1 200 OK
Cache-Control: max-age=60
ETag: "v1"
Content-Type: application/json

{"id":42,"title":"Plan"}
```

- The framework owns `Date`, `Content-Length`, `Connection` and `Transfer-Encoding`. One you set is left out and logged, because two would make the response unparseable.
- A `Content-Type` here replaces the default ([`Header`](../reference/responses.md#header)).
- A header whose name is chosen at run time cannot appear in the API description. A route that sends one declares it as a registration option.

The `ETag` has its own field, made by [`ETagOf`](../reference/responses.md#etagof), and is not a line of `Header`. An `ETag` in `Header` is a logged 500. The framework compares the whole `If-None-Match` list (weak tags, `*`), answers the 304 before encoding the body, and states the `ETag` and the 304 in the API document. See [conditional requests](./conditional-requests.md).

## Setting a cookie

A [`SetCookie`](../reference/responses.md#setcookie) defaults to `HttpOnly`, `Secure`, `SameSite=Lax` and `Path=/`. Loosening any of them is written out in the code that sets it:

- `NotHttpOnly` lets scripts in the page read the cookie.
- `NotSecure` drops `Secure`.
- A different [`SameSite`](../reference/responses.md#samesite): [`Lax`](../reference/responses.md#lax), [`Strict`](../reference/responses.md#strict) or [`NoSameSite`](../reference/responses.md#nosamesite).

Browsers treat `localhost` as a secure context, so `Secure` does not get in the way of development.

<!-- compiles: decls -->
```go
func login(ctx context.Context, in struct{}) (bites.SeeOther, error) {
	return bites.SeeOther{
		Location: "/home",
		Cookies: []bites.SetCookie{
			{Name: "sid", Value: "abc123", MaxAge: 24 * time.Hour},
			{Name: "flash", Value: "welcome", MaxAge: 5 * time.Second, NotHttpOnly: true},
		},
	}, nil
}
```

```http
HTTP/1.1 303 See Other
Location: /home
Set-Cookie: sid=abc123; Path=/; Max-Age=86400; HttpOnly; Secure; SameSite=Lax
Set-Cookie: flash=welcome; Path=/; Max-Age=5; Secure; SameSite=Lax
```

`MaxAge` zero makes a session cookie, and a negative value deletes the cookie now. Reading a cookie is a `cookie:"name"` field of the Input ([Requests](./requests.md#reading-a-header-or-a-cookie)).

## Answering with text or bytes

[`Text`](../reference/responses.md#text) is a 200 with a plain text body. [`Bytes`](../reference/responses.md#bytes) is any content type, a 200 unless it says otherwise. The body is copied as it is, never encoded as JSON.

<!-- compiles: decls -->
```go
func health(ctx context.Context, in struct{}) (bites.Text, error) {
	return bites.Text{Body: "ok"}, nil // text/plain; charset=utf-8
}

func exportCSV(ctx context.Context, in struct{}) (bites.Bytes, error) {
	return bites.Bytes{ContentType: "text/csv", Body: []byte("id,title\n42,Plan\n"), Attachment: "docs.csv"}, nil
}
```

A `Bytes` content type is the handler's value, so Registration cannot see it. An empty one, one that is not `type/subtype`, or one with a control character is a logged 500, per response.

`Attachment` makes the answer a download saved under that name, quoted and encoded for a name outside ASCII ([Files](./files.md#sending-a-file-as-a-download)).

### An error body a protocol fixes

For a protocol such as OAuth, which fixes its error body, return a `Bytes` with its `Status` and state the body with [`ErrorBody`](../reference/openapi.md#errorbody).

<!-- compiles: decls -->
```go
type OAuthError struct {
	Error string `json:"error"`
}

type Token struct {
	AccessToken string `json:"access_token"`
}

type TokenAnswer = bites.OneOf2[Token, bites.Bytes]

func issueToken(ctx context.Context, in struct {
	Form struct {
		GrantType string `form:"grant_type"`
	}
}) (TokenAnswer, error) {
	if in.Form.GrantType != "client_credentials" {
		body, err := json.Marshal(OAuthError{Error: "unsupported_grant_type"})
		return TokenAnswer{}.B(bites.Bytes{Status: 400, ContentType: "application/json", Body: body}), err
	}
	return TokenAnswer{}.A(Token{AccessToken: "t"}), nil
}

func registerToken(app *bites.App) {
	app.Public().Post("/oauth/token", issueToken, bites.ErrorBody[OAuthError](400))
}
```

- The API document lists `application/json` beside the framework's own problem at 400, and `bitetest` holds the answer to `OAuthError`.
- `Status` is **200** when zero. 1xx, 204, 304 and anything outside 200 to 599 are a logged 500.
- For your own errors, return an error, which is problem+json ([Errors](./errors.md)).

A body written over time is a [`Stream`](../reference/responses.md#stream) ([Streaming and SSE](./streaming.md)). A file on disk is a [`File`](../reference/responses.md#file) ([Files](./files.md)).

## Answering with one of several types

A handler that can answer with more than one type returns a [`OneOf2`](../reference/responses.md#oneof2), [`OneOf3`](../reference/responses.md#oneof3) or [`OneOf4`](../reference/responses.md#oneof4) of them. It chooses its answer with the method of the variant's letter.

`putDoc` below returns `PutAnswer`, an alias of `OneOf2[OK[Doc], Created[Doc]]`. `PutAnswer{}.A(...)` answers with the first type and `PutAnswer{}.B(...)` with the second.

<!-- compiles: decls -->
```go
type PutDoc struct {
	ID   int64 `path:"id"`
	Body struct {
		Title string `validate:"min=1"`
	}
}

type PutAnswer = bites.OneOf2[bites.OK[Doc], bites.Created[Doc]]

// putDoc replaces a document, or makes it at its own URL when there was none.
func (d *Docs) putDoc(ctx context.Context, in PutDoc) (PutAnswer, error) {
	doc := Doc{ID: in.ID, Title: in.Body.Title}
	if existed := in.ID < 100; existed {
		return PutAnswer{}.A(bites.OK[Doc]{Body: doc}), nil
	}
	return PutAnswer{}.B(bites.Created[Doc]{Body: doc, Location: d.show.URL(GetDoc{ID: doc.ID})}), nil
}
```

<!-- compiles: body -->
```go
docs := &Docs{}
docs.show = app.Public().Get("/docs/{id}", getDoc)
app.Public().Post("/docs", docs.Create)
app.Public().Put("/docs/{id}", docs.putDoc)
```

- The compiler refuses a handler that returns anything else.
- Registration compiles each variant as if the handler returned it alone.
- The API description gets each status and schema, with no option to write.
- The variant is held in the OneOf, not boxed, so it costs what a plain value costs.

These are refused at Registration ([`OneOf2`](../reference/responses.md#oneof2) lists the messages):

- a variant that could not be returned alone (a type JSON cannot write, a pointer, an interface, a stream on a HEAD route);
- the same type named twice;
- a OneOf inside a OneOf;
- a OneOf anywhere but as the whole return type.

The one mistake neither the compiler nor Registration can see is a OneOf returned with no variant chosen, its zero value, with a nil error. That is a logged 500, so a test that runs the handler should catch it ([Testing](./testing.md)). A test that calls the handler directly reads the answer with `Value()`.

### Interface returns

A handler with more than four answers, or one that already returns an interface of its own, returns the interface. It declares each type it may hold with [`Returns`](../reference/responses.md#returns). Registration needs a `Returns[T]()` for each type, compiles each answer then, and describes them as it describes a OneOf's variants.

<!-- compiles: decls -->
```go
type DocResult interface{}

func findDoc(ctx context.Context, in GetDoc) (DocResult, error) {
	if in.ID == 0 {
		return bites.NoContent{}, nil
	}
	return bites.OK[Doc]{Body: Doc{ID: in.ID, Title: "Plan"}}, nil
}
```

<!-- compiles: body -->
```go
app.Public().Get("/find/{id}", findDoc,
	bites.Returns[bites.OK[Doc]](),
	bites.Returns[bites.NoContent](),
)
```

Refused at Registration:

- a route whose output is an interface with no `Returns`;
- a `Returns[T]` whose `T` does not implement the interface;
- a repeated `Returns`;
- `Returns` on a route whose output is not an interface.

A handler that returns a type it did not declare is a logged 500 that names the `Returns` to add. The compiler cannot catch that, so a test that runs the handler should.

An interface return costs **one** allocation more than a plain value or a OneOf: the one the handler makes boxing its value.

## Compressing responses

Compression is off by default. [`Options.Compression`](../reference/app.md#options) turns it on for finished bodies of at least `MinSize` bytes, with the encoders you list. `&bites.Compression{}` is gzip alone.

<!-- compiles: body -->
```go
bites.New(bites.Options{Compression: &bites.Compression{}})
```

- `MinSize` defaults to **1 KiB**, which is also the floor ([`MinCompressSize`](../reference/app.md#mincompresssize)).
- gzip is in the core. brotli and zstd are the modules [`modules/brotli`](../reference/brotli.md) and [`modules/zstd`](../reference/zstd.md).
- The client's `Accept-Encoding` weights choose among what you list, and your order breaks a tie.
- Your handler returns the plain value either way.

The details, the order to list the encoders in, and when to compress at the proxy instead, are in [Deploying](./deploying.md#compressing-responses).

## Where to go next

- [Files](./files.md): sending a file.
- [Streaming and SSE](./streaming.md): bodies written over time.
- [Errors](./errors.md): the failure statuses.
