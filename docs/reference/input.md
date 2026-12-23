# Input types

**The types a handler's Input is made of: presence types, rule tags, body types, uploads, and the options that bound a body.**

**Guide:** [requests](../guide/requests.md) · **Design:** [request input](../design/request-input.md)

A handler takes exactly one Input value: a flat struct whose fields each say where their value comes from. A field tagged `path`, `query`, `header` or `cookie` is read from that place by the name in the tag; a field named `Body` is the request body, and a field named `Form` is a urlencoded or multipart form; a field of type [`bites.Request`](./middleware.md#request) is the request view, with no Provider; any other field is a value a Provider gives ([providers](./providers.md)). A route with no input takes `struct{}`. Every field is a type that says what the request may hold, and a mistake in those types and tags is refused at Registration, not a failure of the first request ([ADR 0010](../adr/0010-one-input-struct-with-sections-by-field-name.md), [ADR 0007](../adr/0007-mistakes-are-refused-at-registration.md)).

<!-- compiles: decls -->

```go
type ListUsers struct {
	Page      bites.Opt[int]    `query:"page" validate:"min=1"`
	Q         bites.Opt[string] `query:"q" validate:"min=1"`
	Order     bites.Opt[string] `query:"order"`
	RequestID bites.Opt[string] `header:"X-Request-Id"`
}

type UserList struct{ Total int }

func listUsers(ctx context.Context, in ListUsers) (UserList, error) {
	page := in.Page.Or(1)
	return UserList{Total: page}, nil
}
```

## Source tags

A field of an Input says where its value comes from with one source tag, whose value is the name a client sends. The tag is the exact wire name: no naming policy applies to a tagged field, so `query:"pageSize"` is `?pageSize=` whatever the app's policy is. The naming policy still names the members of a JSON `Body` that carry no `json` tag, and the members of a `Form` that carry no `form` tag.

| Field | Comes from | Location in a 400 |
|---|---|---|
| ``ID int64 `path:"id"` `` | the `{id}` wildcard of the pattern | `path.id` |
| ``Limit int `query:"limit"` `` | one query parameter; `query:"tags,comma"` reads one comma-separated value into a slice | `query.limit` |
| ``Token string `header:"X-Token"` `` | one header, matched without regard to case | `header.X-Token` |
| ``Theme string `cookie:"theme"` `` | one cookie | `cookie.theme` |
| a field named `Body` | the request body: JSON for a struct, slice or map (members named by their `json` tag, else the naming policy), or read as its type says (`Raw[T]`, `[]byte`, `Upload`, `BodyReader`) | `body.title`, `body.lines[2].qty` |
| a field named `Form` | a urlencoded body, or multipart when it holds a `FormFile`; members named by a `form:"name"` tag, else the naming policy | `form.title`, `form.cover` |
| an untagged field of any other name | the Provider of its type | none |
| an embedded struct | its fields join the Input with their own tags | as its fields |

An untagged field has no source, so it is refused. A struct named `Path`, `Query`, `Header` or `Cookie` is no exception: ``GetUser.Path has no source: give it a path, query, header or cookie tag, name it Body or Form, or provide its type struct { ID int64 } with app.Provide``. A Provider's dependency struct names each value with its own `header`, `cookie`, `query` or `path` tag too ([providers](./providers.md)).

The text sources (`path`, `query`, `header`, `cookie` and a `Form`) decode each field by its type ([ADR 0042](../adr/0042-text-values-are-decoded-by-type.md)). A field may be a string, a bool (`true`, `false`, `1`, `0`), a signed or unsigned integer, a float, a `time.Time` (RFC 3339 with an offset, kept as sent), a `uuid.UUID` (the Go 1.27 standard library package `uuid`), a [`Date`](#date), any `encoding.TextUnmarshaler` (a type from another module is registered with [`TextFormat`](./app.md#textformat)), an enum, or a slice of one of these. A slice is filled from repeated keys (`?tag=a&tag=b`); a comma is not a separator, unless the field is tagged `,comma` (an element that holds a comma and is refused says so: `a list is read from a repeated key (?status=a&status=b); to read one comma-separated value, tag the field query:"status,comma"`). A number too large for its type is told the type's range, in a text source and in JSON alike: `expected an integer between -128 and 127`, or `expected a number between -3.4028235e+38 and 3.4028235e+38`. An enum is a string or an integer field tagged `validate:"oneof=won lost open"` ([rule tags](#rule-tags)); decoding refuses a value not listed.

- A plain field is required: a request without it is a 400 that says `required` at its location, unless it has a `default` tag ([Rule tags](#rule-tags)).
- A header slice is its lines joined with commas (RFC 9110 section 5.3): `X-Tags: a, b` and two `X-Tags` lines are the same two elements, empty elements are ignored, and `,comma` is refused on a header. A cookie name sent twice takes the first value (RFC 6265 section 5.4).
- A repeated key for a field that is not a slice is a 400 `sent more than once`; a key the Input does not name is a 400 in the query unless the route or the app accepts it ([`AcceptUnknownQueryKeys`](#acceptunknownquerykeys)).
- A value of a `path`, a `query` or a `Form` (a multipart text part too), and a key or value of a query map, is UTF-8: one that is not is a 400 `expected valid UTF-8 text` at the field. A header value, a cookie value and a file name keep their bytes, since Latin-1 is legal there, so clean one before you echo it. Send binary as base64.
- A query parameter with no name (`?=x`) is a 400 `a query parameter with no name is not accepted` at `query`, unless the route accepts unknown keys.
- An empty value for a number (`?page=`) is a 400, not zero. A date with no time or offset is a 400 for a `time.Time`; a calendar date is a [`Date`](#date).
- A field may also be a map, `map[K]V` or `Opt[map[K]V]`, with a `query` tag, read as `?filter[name]=x&filter[age]=3` (the OpenAPI `deepObject` style, `explode: true`). `K` is a string type, decoded by its own `UnmarshalText`, so a key type that allows only some keys decides them (`query.filter[nmae]`, `expected a valid value of type main.FilterKey`); `V` is any text type but an `Opt`, a `Null`, a list or a struct, and a bad value is located at `query.filter[age]`. `%5B` and `%5D` are the brackets. A member sent twice is a 400 `sent more than once`; `?filter=x`, `filter[`, `filter]`, `filter[]` and `filter[a]b` are a 400 `expected the form filter[key]` and `filter[a][b]` is `nested keys are not supported`, each at the key as sent. A map nobody sent is a 400 `required` unless it is an `Opt`, and it has no `default`. It is bounded by `validate:"max=n"` or, without one, by `Limits.MaxFields` (100), counted before the map is made, and an Input has at most 4 of them. It costs 4 allocations, 6 from the ninth member. The API document says `style: deepObject`, `explode: true`, an object whose `additionalProperties` is `V`'s schema, `maxProperties`, and `propertyNames` when `K` lists its values. A map is refused in a `path`, `header` or `cookie` field and a `Form` ([ADR 0042](../adr/0042-text-values-are-decoded-by-type.md)).
- A section (path, query, header, cookie, or a `Form`) has at most **64** fields and **8** lists, and the query at most **4** maps. A list whose request fills it costs one allocation ([ADR 0003](../adr/0003-the-trade-budget.md)).
- A `TextUnmarshaler` error never reaches the client as written: the client gets `expected a valid value of type uuid.UUID` (the type, as Go spells it, worked out when the route is registered), or the sentence of the format when the type is registered with [`TextFormat`](./app.md#textformat).
- The built-in types cost no allocation; a `TextUnmarshaler` costs two ([ADR 0042](../adr/0042-text-values-are-decoded-by-type.md)).

**Embedding.** An Input may embed a struct of tagged fields by value, so routes that share fields declare them once: with ``type spaceID struct{ ID uuid.UUID `path:"id"` }``, the Input `struct{ spaceID; Body Rename }` reads `in.ID` as if the field were its own, and a mistake is still located at `path.id`. The embedded type may be unexported and may itself embed such structs, and a struct like `Paging` of `query` fields is embedded the same way. An embedded struct that has no tagged field is a field like any other, the value a Provider gives (`struct{ User; Page Paging }` is filled by the Provider of `User`). An embedded pointer, and a tag on the embedded field itself (it would be read by nothing), are refused. Two fields with one source and one name are refused wherever they sit. Decision: [ADR 0010](../adr/0010-one-input-struct-with-sections-by-field-name.md).

The optional methods of an Input are `Validate() error` on the pointer receiver ([errors](./errors.md#invalid)) and, on a Body or a Form type, the methods that describe it ([openapi](./openapi.md#descriptions-method)). `WireNames` and `Defaults` methods are not read: a name is written in the tag, and a default is `default:"50"`. `CommaSeparated` does nothing on a query or header list (tag a query field `,comma`), and the rule methods of earlier versions state nothing ([Rule methods are not read](#rule-methods-are-not-read)).

What Registration refuses in an Input, each a row of the refusal table with the route label first and `registered at file.go:N` last. An Input with several mistaken fields lists them all at once. An Input written in the handler's signature is called `Input`.

| Mistake | Reason in the message |
|---|---|
| a `{id}` in the pattern and no field for it | ``the pattern has {id}, but Empty has no field tagged path:"id": add one, as ID string `path:"id"` `` |
| a `path` field and no wildcard | `ExtraPath.Org is tagged path:"org", but the pattern has no {org}: add the wildcard to the pattern, or read the value from the query` |
| a `Body` on a GET, HEAD or DELETE route | `BodyOnGet.Body is the request body, but a GET route has no request body: put the values in the query (a field tagged query:"name"), or make the route a POST` |
| a field with no source that no Provider covers | `WithAuth.Auth has no source: give it a path, query, header or cookie tag, name it Body or Form, or provide its type string with app.Provide` |
| an Input that is not a struct | `the handler's input must be a struct whose fields say where each value comes from (a path, query, header or cookie tag, a field named Body or Form, or a provided type), not int` |
| an Input taken by pointer | `the handler takes *bites_test.GetUser, a pointer; an Input is taken by value, because a pointer cannot say whether nil meant absent or null (use Opt[T] or Null[T] for a field)` |
| a pointer field anywhere | `a pointer cannot say whether nil meant absent or null, use Opt[T] or Null[T]` |
| a `time.Duration` field in an Input or an output | `time.Duration is read as an integer of nanoseconds from every source, so ?timeout=30 would be 30ns and 5s would be refused: take an int field named for its unit (TimeoutSeconds int) and convert it in the handler, or a type of your own with UnmarshalText` |
| a type that reads the body in a field not named `Body` | `X.Doc has type bites.Upload, which reads the request body, but only the field named Body is the body: rename it Body` |
| `[]byte` in a text field | `is []byte, which a query value cannot fill: text is a string, so write string (and decode it in the handler), or a type of your own with UnmarshalText` |
| a fixed array in a text field | `is [3]int, an array, which no text value fills: write []int (a repeated key, or a header's comma list) with validate:"len=3"` |
| a named field of a struct of tagged fields | `is Paging, a struct of tagged fields, but a named field reads none of them: embed it, writing Paging with no field name, so that its fields join the Input` |
| a tag whose value holds a single backslash | ``its tag ... holds a backslash that Go cannot read, so Go reads none of it: in a tag's value a backslash is written twice, as pattern:"^\\d+$"`` |
| a `Null` in a text field | `is a Null; text has no null, so the type would promise a state no request can produce: use Opt[T] for a value that may be missing` |
| a struct in a text field | `is a struct; text holds one scalar, give it an UnmarshalText method or use a type of its own` |
| a map in a `path`, `header` or `cookie` field or a `Form` | `MapPath.ID is a map, which only a query value reads, as ?id[key]=value; a path holds one value for each name, so give each key its own field` |
| a map in a `query` field whose key is not a string | `the key of a map in a query is a string, because it is the text a client writes in the brackets, and int is not: use map[string]string` |
| a map whose value is an `Opt`, a `Null`, a list or a struct | `a map value cannot be Opt[int], absence means nothing there`, `a map in a query holds one value for each key, and []string is a slice; a key sent twice is a 400, so there is no list under a key` |
| a map with a `default` tag, or more than 4 maps in one Input | `MapDefault.Filter: default:"a": a map has no default: a map default would be one map shared by every request or a copy made for each`, `an Input can hold at most 4 query maps` |
| an `Opt` or a list in a `path` field | `is an Opt, but a path parameter is always present` and `is a list, but a path parameter holds one value` |
| two fields with one source and one name | `ListUsers.Page and ListUsers.PageSize both have the wire name "page_size"` |
| an unexported field, or any in a JSON `Body` not tagged `json:"-"` | `is unexported, so nothing can fill it` |
| a tag key bites does not read on an Input field | `Q has a querry tag, which bites does not read; did you mean query? An Input field takes path, query, header, cookie, validate, pattern, default or example` |
| two source tags on one field, a source tag with no name, a source tag on `Body` or `Form` | `Q has both a query and a header tag, and a value comes from one place: keep one`, `Q has query:"", which names nothing: write the name a client sends, as query:"q"` |
| a tag on a `Request` field | `Request is bites.Request, the request view the framework fills, so its tag ... is read by nothing: drop it, ...` |
| a `*Request` or `Opt[Request]` field | `Request is *bites.Request, but the request view is always there and is taken by value: write Request bites.Request` |
| a `Request` field named `Body` or `Form` | `Body is bites.Request, but a field named Body is the request body: name the field Request` |
| a `Request` inside a `Body` or a `Form` | `Body holds a bites.Request, which is the request view and is no part of a body: put Request bites.Request on the Input itself, beside Body` |
| `bites.Request` as the whole Input | `the handler takes bites.Request as its Input, which is a field of an Input, not the Input: take struct{ Request bites.Request }, or a named struct with that field` |
| a rule tag with no source tag | ``Q has a validate tag but no source: give it a path, query, header or cookie tag, as `query:"q" validate:"min=1"` `` |
| a `json` tag or a `form` tag on a field of the Input | ``Q has a json tag, but json names a member of a JSON Body: a JSON body is one field named Body of a struct type, as Body struct{ Title string `json:"title"` }; a field of the Input that is not in the body says where it comes from with path, query, header or cookie, as `query:"limit"` `` |
| a `,comma` option other than on a `query` slice, or any other option | `Q has path:"id,comma", but ,comma is read on a query value only`, `X has header:"X-Ids,comma", but a header slice is always a comma list, its lines joined as RFC 9110 section 5.3 says: drop ,comma`, `is tagged ,comma, which reads one comma-separated value into a slice, but it is a int: make it a slice, or drop ,comma` |
| a header name that is not a token, a path name with `{`, `}`, `/` or a space | `has header:"X Token", which is not a header name: a header name is letters, digits and -, as X-Request-Id` |
| a `Validate` of the wrong type, with a value receiver, or on a Body or a Form type | see [`Invalid`](./errors.md#invalid) |
| a `SignedURL` route whose query parameter is also read by a field | `X: the route is behind SignedURL, whose URL carries a query parameter "signature" of its own, and a query field or a Provider also reads "signature": rename that parameter, since the two would be one` |
| a tag another framework reads for a rule (`binding`, `minLength`, `maxLength`, `minimum`, `maximum`, `exclusiveMinimum`, `exclusiveMaximum`, `multipleOf`, `minItems`, `maxItems`, `uniqueItems`, `minProperties`, `maxProperties`, `format`, `enum`, `const`, `required`) or a description (`doc`, `description`, `deprecated`, `readOnly`, `writeOnly`, `hidden`, `nullable`, `timeFormat`, `additionalProperties` and the rest of Huma's), on an Input field, in a `Body` or a `Form`, or in a WebSocket message; an answer is held to the same list ([responses](./responses.md)) | `tagMinLength.Q has a minLength tag, which bites does not read: a length is validate:"min=1,max=200"` |
| a `validate` tag with an unknown word, a word bites leaves out (`gte`, `required`, `omitempty`), a rule across fields, a rule unfit for the field's type, a malformed argument, bounds that leave no value, or a `dive` or `readonly` where it cannot apply | see [validate tag](#validate-tag) |
| a `pattern` tag that is empty, does not compile, uses a construct outside the common subset of RE2 and ECMA-262, or sits on a field that is not a string, on a `oneof` or on a type that decodes itself | see [pattern tag](#pattern-tag) |
| a `default` tag on a path field, an `Opt`, a list, a map, a file, an `IfMatch` or a Body member, or one its own type or rules refuse | see [default tag](#default-tag) |
| an `example` tag its own field refuses | see [example tag](#example-tag) |
| a rule tag on the `Form` field itself, and `readonly` or `example` on the `Body` field | `X.Form has a validate tag, but a Form is a struct of fields and has no rule of its own: write the rules on its fields` |

Guide: [requests](../guide/requests.md) and [validation](../guide/validation.md). Decisions: [ADR 0010](../adr/0010-one-input-struct-with-sections-by-field-name.md), [ADR 0011](../adr/0011-one-naming-policy-for-wire-names.md), [ADR 0042](../adr/0042-text-values-are-decoded-by-type.md).

## How a value is made

The value types are made by one rule of names, so the name says whether a call can fail. `Some` and `NonNull` wrap a value in a presence type and cannot fail. `XOf` converts from another Go value and cannot fail: [`OptOf`](#optof) and [`NullOf`](#nullof) from a `*T`, [`DateOf`](#dateof) from a `time.Time`, [`ULIDOf`](#ulidof) from a `uuid.UUID`. `ParseX` reads text and returns an error naming what was expected: [`ParseDate`](#parsedate), [`ParseULID`](#parseulid). `NewX` builds from parts and returns an error when they make no value, [`NewDate`](#newdate), or makes a new one on the app's clock, [`NewULID`](./app.md#newulid) and [`NewID`](./app.md#newid). The zero value of each type is its empty state (absent, null, 0001-01-01, the unset ULID), so there is no constructor for it.

## Presence

Whether a field may be absent or null is said by its type, in every place a value is read ([ADR 0041](../adr/0041-presence-is-a-type.md)). `Opt[Null[T]]` is the PATCH field: absent leaves the stored value, null clears it, a value sets it. In an Output an empty `Opt` is left out of the JSON and a `Null` is written as `null`.

### `Opt`

```go
type Opt[T any] struct {
	// Has unexported fields.
}
```

Opt is a value that may be absent. The zero Opt is absent, so a request that leaves a field out needs no work from the decoder. It is a field type only: an `Opt` as a list element or a map value is refused (`a list element cannot be Opt[string], absence means nothing there`). The one place it is not a field is the Body: an `Opt[T]` Body is a JSON body that may be absent (see [Body types](#body-types)). A `json:",omitempty"` tag does not make a field optional in a request; only `Opt` does. It is comparable when `T` is.

Its methods are [`Get`](#optget), [`IsSet`](#optisset), [`Or`](#optor), [`Ptr`](#optptr), [`Set`](#optset) (for reflection only), [`MarshalJSON`](#optmarshaljson), [`UnmarshalJSON`](#optunmarshaljson), [`IsZero`](#optiszero), [`String`](#optstring) and [`GoString`](#optgostring). In the API document an `Opt` field is not required.

`encoding/json` and `encoding/json/v2` read and write an `Opt` through its methods. A [cache](./cache.md), a sealed value, a session and [`httpclient.NewJSONRequest`](./httpclient.md#httpclientnewjsonrequest) use them. The app's own codec does not: it leaves an absent `Opt` out.

| Field | Absent | Present null | Set |
|---|---|---|---|
| `Opt[T]` | `null` | (none) | the value |
| `Opt[T]` tagged `json:",omitzero"` | left out | (none) | the value |
| `Opt[Null[T]]` | `null`, read back as a present null | `null` | the value |
| `Opt[Null[T]]` tagged `json:",omitzero"` | left out | `null` | the value |

Tag every `Opt[Null[T]]` with `json:",omitzero"`, or absent and null are one. Do not embed an `Opt` or a `Null` in a struct: its JSON methods would become the struct's.

`Opt.Ptr`, [`OptOf`](#optof), [`Null.Ptr`](#nullptr) and [`NullOf`](#nullof) exist for the boundary with a service that speaks `*T`. A pointer in an Input is still refused at Registration, because it cannot say whether `nil` meant absent or null; the Input's field stays an `Opt` or a `Null`, and the handler converts when it calls the service. `Ptr` copies, so writing through the pointer changes nothing in the Input.

Decision: [ADR 0041](../adr/0041-presence-is-a-type.md).

### `Some`

```go
func Some[T any](v T) Opt[T]
```

Some returns an Opt that is present and holds `v`.

### `OptOf`

```go
func OptOf[T any](p *T) Opt[T]
```

OptOf returns an Opt that is absent when `p` is nil and present, holding a copy of `*p`, otherwise. A pointer to the zero value is present: `OptOf(&"")` was sent, empty. It is the way back from `Opt.Ptr`, for a handler that receives a `*T` from a service and builds an Output or a call with an `Opt`.

### `Opt.Get`

```go
func (o Opt[T]) Get() (T, bool)
```

Get returns the value and whether it was sent. When it was not, the value is `T`'s zero.

### `Opt.IsSet`

```go
func (o Opt[T]) IsSet() bool
```

IsSet reports whether the value was sent.

### `Opt.Or`

```go
func (o Opt[T]) Or(def T) T
```

Or returns the value, or `def` when it was not sent.

### `Opt.Ptr`

```go
func (o Opt[T]) Ptr() *T
```

Ptr returns nil when the value was not sent, and a pointer to a copy of it otherwise. The copy is the caller's: writing through it changes nothing in the Opt. `OptOf` is the way back.

### `Opt.String`

```go
func (o Opt[T]) String() string
```

String prints the value, or `<absent>`.

### `Opt.GoString`

```go
func (o Opt[T]) GoString() string
```

GoString prints a form that reads back as the Go that made it, `bites.Some(3)`, or `bites.Opt[int]{}` for an absent Opt, so `%#v` in a test failure says what the field held.

### `Opt.Set`

```go
func (o *Opt[T]) Set(v T)
```

Set makes the Opt present and holding `v`, even when `v` is the zero value. It has a pointer receiver and exists for code that fills an `Opt` through reflection, such as [`modules/config`](./config.md) and [`modules/pg`](./pg.md), which cannot call the generic `Some` for a type known only at run time (`reflect.Value.Addr().MethodByName("Set")`) and, as modules, use the exported API only ([ADR 0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md)). Application code builds an `Opt` with `Some` or `OptOf`; the second spelling is allowed for that one reason ([ADR 0041](../adr/0041-presence-is-a-type.md), [ADR 0080](../adr/0080-configuration-is-a-module-that-fills-a-typed-struct-from-flags-environment-and-files.md)).

### `Opt.MarshalJSON`

```go
func (o Opt[T]) MarshalJSON() ([]byte, error)
```

MarshalJSON writes the value's JSON, or `null` when the `Opt` is absent. The value is written by `encoding/json`'s rules, also under `encoding/json/v2`. A nil slice is `[]`, a nil `[]byte` is `""` and a nil map is `{}`, as the app's codec writes them. A value whose JSON is `null` anyway (a nil pointer, a nil `any`, an empty `RawJSON`) reads back as absent.

### `Opt.UnmarshalJSON`

```go
func (o *Opt[T]) UnmarshalJSON(b []byte) error
```

UnmarshalJSON reads a value into a present `Opt`, by `encoding/json`'s rules: names match without regard to case. `null` leaves the `Opt` absent, except in an `Opt[Null[T]]`, where it is a present null. On an error the `Opt` is left as it was.

### `Opt.IsZero`

```go
func (o Opt[T]) IsZero() bool
```

IsZero reports whether the `Opt` is absent, which is what `json:",omitzero"` leaves out. A present zero value is not zero.

### `Null`

```go
type Null[T any] struct {
	// Has unexported fields.
}
```

Null is a value that may be sent as `null`. The zero Null is null, which is also what the decoder leaves for a JSON `null`. A required field sent as `null` is a 400 unless its type is `Null`. A `Null` in a `path`, `query`, `header` or `cookie` field is refused, because text has no null. It is comparable when `T` is.

Its methods are [`Get`](#nullget), [`IsNull`](#nullisnull), [`Ptr`](#nullptr), [`MarshalJSON`](#nullmarshaljson), [`UnmarshalJSON`](#nullunmarshaljson), [`IsZero`](#nulliszero), [`String`](#nullstring) and [`GoString`](#nullgostring).

### `Null.Get`

```go
func (n Null[T]) Get() (T, bool)
```

Get returns the value, and false when it is null. When null, the value is `T`'s zero.

### `Null.IsNull`

```go
func (n Null[T]) IsNull() bool
```

IsNull reports whether the value is null.

### `Null.Ptr`

```go
func (n Null[T]) Ptr() *T
```

Ptr returns nil when the value is null, and a pointer to a copy of it otherwise. The copy is the caller's: writing through it changes nothing in the Null. [`NullOf`](#nullof) is the way back.

In an `Opt[Null[T]]`, `Opt.Ptr` gives a `*Null[T]` that is nil when the field was not sent. A nil from `Null.Ptr` is a null that was sent, so ask the `Opt` first where the two differ.

### `Null.MarshalJSON`

```go
func (n Null[T]) MarshalJSON() ([]byte, error)
```

MarshalJSON writes the value's JSON, or `null` when the Null is null. A nil slice or map in a valid `Null` is written empty, as for [`Opt.MarshalJSON`](#optmarshaljson).

### `Null.UnmarshalJSON`

```go
func (n *Null[T]) UnmarshalJSON(b []byte) error
```

UnmarshalJSON reads `null` into the zero `Null` and anything else into a valid one, by `encoding/json`'s rules. On an error the `Null` is left as it was.

### `Null.IsZero`

```go
func (n Null[T]) IsZero() bool
```

IsZero reports whether the value is null, which is what `json:",omitzero"` leaves out.

### `Null.String`

```go
func (n Null[T]) String() string
```

String prints the value, or `null`.

### `Null.GoString`

```go
func (n Null[T]) GoString() string
```

GoString prints a form that reads back as the Go that made it, `bites.NonNull("x")`, or `bites.Null[string]{}` for the null.

### `NonNull`

```go
func NonNull[T any](v T) Null[T]
```

NonNull returns a Null that holds `v`. There is no constructor for the null: the zero value is it.

<!-- compiles: decls -->

```go
type PatchUser struct {
	ID   int64 `path:"id"`
	Body struct {
		Name  bites.Opt[string]
		Phone bites.Opt[bites.Null[string]]
	}
}

func patchUser(ctx context.Context, in PatchUser) (bites.NoContent, error) {
	if phone, set := in.Body.Phone.Get(); set {
		if v, ok := phone.Get(); ok {
			_ = v // set the phone to v
		} else {
			// clear the phone
		}
	}
	return bites.NoContent{}, nil
}
```

### `NullOf`

```go
func NullOf[T any](p *T) Null[T]
```

NullOf returns the null when `p` is nil and a Null holding a copy of `*p` otherwise. A pointer to the zero value is not null: `NullOf(&"")` is the empty string. It is the way back from [`Null.Ptr`](#nullptr).

It makes a null or a value, never an absent `Opt`. For an `Opt[Null[T]]`, `Some(NullOf(p))` says a nil `p` clears the value. Where a nil `p` means leave it alone, leave the `Opt` zero.

## Dates

A calendar date has no time of day and no zone, so it is not a `time.Time` ([ADR 0042](../adr/0042-text-values-are-decoded-by-type.md)).

### `Date`

```go
type Date struct {
	// Has unexported fields.
}
```

Date is a calendar date, read from `YYYY-MM-DD` in a Path, Query, Header, Cookie, `Form` or JSON body and written the same way. The API document says `type: string, format: date`, in requests and in responses. Anything that is not a calendar day (a timestamp, `2026-02-30`, a year outside 1 to 9999, `2026-1-3`) is a 400 with the sentence `expected a date as YYYY-MM-DD` and the rule `type`, which never contains the client's value. A `Date` is a comparable integer value; the zero `Date` is `0001-01-01`. It is decoded where it lies and costs no allocation. It may sit in an `Opt` or a list.

There is no `Time` method on purpose: a date has no instant, and choosing UTC or local midnight changes the day across zones, so the zone is written at the call with `In`. There is no `AddMonths` either: the 31st of January plus a month has no single answer, so that arithmetic goes through `In` and `time.Time.AddDate`, where the choice is visible.

Its methods are listed below, from [`Date.Year`](#dateyear) to [`Date.UnmarshalText`](#dateunmarshaltext).

<!-- compiles: decls -->

```go
type ListDue struct {
	From bites.Opt[bites.Date] `query:"from"`
}

func listDue(ctx context.Context, in ListDue) (bites.NoContent, error) {
	if from, ok := in.From.Get(); ok {
		_ = from.In(time.UTC) // midnight UTC of that day
	}
	return bites.NoContent{}, nil
}
```

### `Date.Year`

```go
func (d Date) Year() int
```

Year returns the year, 1 to 9999.

### `Date.Month`

```go
func (d Date) Month() time.Month
```

Month returns the month.

### `Date.Day`

```go
func (d Date) Day() int
```

Day returns the day of the month, 1 to 31.

### `Date.In`

```go
func (d Date) In(loc *time.Location) time.Time
```

In returns midnight at the start of the date in `loc`, or in UTC when `loc` is nil. It is the one way from a `Date` to an instant, so the zone is written at the call.

### `Date.IsZero`

```go
func (d Date) IsZero() bool
```

IsZero reports whether the date is the zero `Date`, 0001-01-01.

### `Date.Before`

```go
func (d Date) Before(u Date) bool
```

Before reports whether the date is earlier than `u`.

### `Date.After`

```go
func (d Date) After(u Date) bool
```

After reports whether the date is later than `u`.

### `Date.Equal`

```go
func (d Date) Equal(u Date) bool
```

Equal reports whether the two are the same day, as `==` does.

### `Date.Compare`

```go
func (d Date) Compare(u Date) int
```

Compare returns -1, 0 or +1 as the date is before, the same as, or after `u`.

### `Date.AddDays`

```go
func (d Date) AddDays(n int) (Date, error)
```

AddDays returns the date `n` days later, earlier when `n` is negative, and `ErrInvalidDate` for a result outside 0001-01-01 to 9999-12-31, not a panic, since `n` may come from a client.

### `Date.Sub`

```go
func (d Date) Sub(u Date) int
```

Sub returns the number of days from `u` to the date, positive when the date is later, so lateness is `today.Sub(due)`.

### `Date.String`

```go
func (d Date) String() string
```

String returns `YYYY-MM-DD`.

### `Date.AppendText`

```go
func (d Date) AppendText(b []byte) []byte
```

AppendText appends `YYYY-MM-DD` to `b`, as `MarshalText` writes it.

### `Date.MarshalText`

```go
func (d Date) MarshalText() ([]byte, error)
```

MarshalText returns `YYYY-MM-DD`.

### `Date.UnmarshalText`

```go
func (d *Date) UnmarshalText(b []byte) error
```

UnmarshalText reads `YYYY-MM-DD`, or returns `ErrInvalidDate` and leaves the date as it was.

### `NewDate`

```go
func NewDate(year int, month time.Month, day int) (Date, error)
```

NewDate returns the Date of a year (1 to 9999), a month and a day, or `ErrInvalidDate` for a day that does not exist. Nothing is normalised: `NewDate(2026, 2, 30)` is an error, where `time.Date` would answer 2 March.

### `DateOf`

```go
func DateOf(t time.Time) Date
```

DateOf returns the calendar day `t` falls on in `t`'s own location. A time in Jakarta at 01:00 on the 3rd is the 3rd, though it is the 2nd in UTC. A year outside 1 to 9999 gives the zero Date.

### `ParseDate`

```go
func ParseDate(s string) (Date, error)
```

ParseDate reads `YYYY-MM-DD`, or returns `ErrInvalidDate`.

### `ErrInvalidDate`

```go
var ErrInvalidDate error
```

ErrInvalidDate is the error `NewDate`, `ParseDate`, `Date.AddDays` and `Date.UnmarshalText` return. Its text, `expected a date as YYYY-MM-DD`, is fixed and never holds the value it was given.

## Identifiers

An identifier an application shows to its clients is a UUID version 7 or a ULID, made on the app's clock ([`NewID`](./app.md#newid), [`NewULID`](./app.md#newulid)) and read by its type ([ADR 0109](../adr/0109-a-public-id-is-a-uuid-version-7-or-a-ulid-made-on-the-apps-clock-and-ordered-by-when-it-was-made.md)). A UUID is the standard library's `uuid.UUID`, read in every place a value is read and a JSON body, written lower case and hyphenated, and described as `format: uuid`; its 400 is `expected a UUID`. A ULID is the type below.

### `ULID`

```go
type ULID [16]byte
```

ULID is a 128-bit identifier written as 26 characters of Crockford base32, the first 48 bits of which are the time in milliseconds it was made, so ULIDs made by one app sort in the order they were made as bytes, as text and as a Postgres `uuid`. It is read from a Path, Query, Header, Cookie, `Form` or JSON body in either case and written in upper case. The API document says `type: string, format: ulid` with `pattern: ^[0-7][0-9A-HJKMNP-TV-Za-hjkmnp-tv-z]{25}$` and `minLength` and `maxLength` of 26, in requests and in responses. A text that is not a ULID (another length, a character outside the alphabet, `I`, `L`, `O` and `U` included, a first character above `7`, or a UUID) is a 400 with the sentence `expected a ULID: 26 characters of Crockford base32` and the rule `type`, which never contains the client's value. A ULID is a `[16]byte`: comparable with `==`, usable as a map key and in a list that states `Unique`; the zero ULID is `00000000000000000000000000`, an unset field, and [`NewULID`](./app.md#newulid) never returns it. It is decoded where it lies and costs no allocation, and it may sit in an `Opt` or a list.

It is stored as a Postgres `uuid` column: `Value` gives the hyphenated uuid text and `Scan` reads 16 bytes, uuid text or ULID text and refuses NULL, with a message saying to read a nullable column into `Opt[ULID]` or `Null[ULID]`. Use a `uuid` column: a `text` column passes `pgtest.Check` and reads back, but a write stores 36 characters of uuid text.

Its methods are listed below, from [`ULID.String`](#ulidstring) to [`ULID.Scan`](#ulidscan). `TextFormat[ULID]` is refused: the core already reads and describes it. A ULID type of another package, such as `github.com/oklog/ulid`'s, is a registered text type like another uuid package's, and the app names it once at start with `use bites.ULID` as the way out.

<!-- compiles: decls -->

```go
type ListDocs struct {
	ID    bites.ULID            `path:"id"`
	After bites.Opt[bites.ULID] `query:"after"`
}

func listDocs(ctx context.Context, in ListDocs) (bites.NoContent, error) {
	if after, ok := in.After.Get(); ok && after.Compare(in.ID) < 0 {
		return bites.NoContent{}, bites.InvalidAt("query.after", "must be after the document")
	}
	return bites.NoContent{}, nil
}
```

### `ULID.String`

```go
func (u ULID) String() string
```

String returns the 26 characters, in upper case.

### `ULID.AppendText`

```go
func (u ULID) AppendText(b []byte) []byte
```

AppendText appends the 26 characters, in upper case, to `b`.

### `ULID.MarshalText`

```go
func (u ULID) MarshalText() ([]byte, error)
```

MarshalText returns the 26 characters, in upper case.

### `ULID.UnmarshalText`

```go
func (u *ULID) UnmarshalText(b []byte) error
```

UnmarshalText reads what `ParseULID` reads, in either case, or returns `ErrInvalidULID` and leaves the ULID as it was.

### `ULID.Compare`

```go
func (u ULID) Compare(v ULID) int
```

Compare returns -1, 0 or +1: the order the two were made in.

### `ULID.IsZero`

```go
func (u ULID) IsZero() bool
```

IsZero reports whether the ULID is the zero ULID, an unset field.

### `ULID.UUID`

```go
func (u ULID) UUID() uuid.UUID
```

UUID returns the same 128 bits as a `uuid.UUID`. It is not a version 7 UUID: a ULID has no version bits.

### `ULID.Value`

```go
func (u ULID) Value() (driver.Value, error)
```

Value is `database/sql/driver.Valuer`: the hyphenated uuid text a driver stores, which a Postgres `uuid` column holds as 16 bytes that sort as the ULID does.

### `ULID.Scan`

```go
func (u *ULID) Scan(src any) error
```

Scan is `database/sql.Scanner`: it reads 16 bytes, uuid text or ULID text. NULL is an error saying to read a nullable column into `Opt[ULID]` or `Null[ULID]`.

### `ParseULID`

```go
func ParseULID(s string) (ULID, error)
```

ParseULID reads 26 characters of Crockford base32 in either case, or returns `ErrInvalidULID`.

### `ULIDOf`

```go
func ULIDOf(u uuid.UUID) ULID
```

ULIDOf is the ULID of the same 128 bits as a `uuid.UUID`, as `ULID.UUID` is the reverse. It does not change the bits: a version 7 UUID becomes a ULID whose time is the same 48 bits, written in 26 characters.

### `ErrInvalidULID`

```go
var ErrInvalidULID error
```

ErrInvalidULID is the error `ParseULID` and `ULID.UnmarshalText` return. Its text is fixed and never holds the value it was given.

## Rule tags

A field's rules are its tags, in go-playground/validator's words, because that is the tag an agent and most Go programmers write first ([ADR 0021](../adr/0021-validation-is-a-method-and-a-few-constraint-types.md)). Four tags are read: `validate` (the rules, comma-separated), `pattern` (a regular expression), `default` (the value of an absent field) and `example` (the value the API document shows). They are parsed once at Registration, on every field of the Input that carries a source tag, on every member of a `Form` and of a JSON `Body` at any depth, and on the `Body` field itself, whose rules are the whole body's (`Body []Item` with `validate:"max=100"`). A rule is checked in every place the field decodes, inside `Opt` and `Null` (an `Opt[T]`'s rules are about its `T`), and stated in the API document beside the field (`minLength`, `maxLength`, `minimum`, `maximum`, `exclusiveMinimum`, `exclusiveMaximum`, `multipleOf`, `minItems`, `maxItems`, `uniqueItems`, `minProperties`, `maxProperties`, `enum`, `pattern`, `format`, `readOnly`, `examples`) for a request. A response states the format, the enum, `readOnly` and the example, and checks nothing. A value that fails is a 400 at its wire location, with a rule code and a fixed sentence that never holds the client's value.

<!-- compiles: decls -->

```go
type Signup struct {
	Ref  bites.Opt[string] `query:"ref" validate:"max=64" pattern:"^[a-z0-9-]+$"`
	Body struct {
		Name  string   `validate:"min=1,max=200" example:"Ada Lovelace"`
		Email string   `validate:"email" example:"ada@example.com"`
		Age   int      `validate:"min=13,max=130"`
		Role  string   `validate:"oneof=admin member"`
		Tags  []string `validate:"max=10,unique,dive,min=1,max=32"`
		ID    string   `validate:"readonly"`
	}
}
```

The words, all others refused:

| Word | Fits | Means | A failure |
|---|---|---|---|
| `min=N`, `max=N`, `len=N` | a string, a list, a map | length in characters (Unicode code points) or count of items or members, both ends included; `len` is exact and stands alone | `must be between 3 and 40 characters`, rule `length`; `must have between 1 and 8 items`, rule `items`; `must have between 1 and 20 members`, rule `members`; each with `min` and `max` |
| `min=N`, `max=N` | an integer (signed or unsigned), a float | the value, both ends included | `expected an integer between 1 and 6` or `expected a number between 0.01 and 1000000`, rule `range` |
| `gt=N`, `lt=N` | a float | an exclusive bound: the value itself is refused | `expected a number greater than 0`, rule `range`, with `exclusive_min` or `exclusive_max` |
| `multipleof=N` | an integer, a float | a whole multiple of the step | `expected a multiple of 5`, rule `multiple`, with `multiple` |
| `oneof=a b c` | a string, an integer | the only values accepted, space-separated and unquoted (a value with a space goes in a `pattern`), in the order the document lists them | `expected one of: a, b, c`, rule `values` |
| `unique` | a list of strings, numbers, booleans, UUIDs or ULIDs | no item twice | `repeats an earlier item` at the first repeat, rule `unique` |
| `dive` | a list, a map | the rules after it apply to each item or each value | the item's own failure at its index (`body.tags[3]`) |
| `readonly` | a `Body` member | only the server sends it: a request that holds it is a 400, and the member is not required | `is set by the server: leave it out`, rule `readonly` |
| `email`, `url`, `uri`, `uuid`, `hostname`, `ipv4`, `ipv6`, `ip`, `date`, `datetime` | a string | the value is of that format, checked after the length and the pattern | `must be an email address`, rule `format`, with `format` |
| `accept`, `maxsize`, `width`, `height` | a `FormFile` | the media types, the largest size (`maxsize=5MiB`) and the pixel bounds of a file ([Multipart forms](#multipart-forms)) | as for a file |

Lengths count characters, so a string longer in bytes than the most characters the bound allows is refused without being counted. A list or map is counted while it decodes: in a JSON body an item past `max` is skipped without being stored, and in a text field the values are counted before the list is made. A float is compared as its own type (a `float32` as the nearest `float32`), and `multipleof` on a float is checked by division with a tolerance, so `0.3` is a multiple of `0.1`; money that must be exact is whole cents in an `int64`. A bound at the type's own limit is not a bound and is refused, so `min=0` on an `int` states no `max`. On a `uint*` a bound or a step is 0 or more and at most 9223372036854775807; 0 is the type's own minimum, so a lone `min=0` is refused and a 400 states no `min` for it. `email` is one `@`, a local part of atext and dots up to 64 bytes and a host name of at least two labels, 254 bytes in all; `uri` is an absolute RFC 3986 URI of ASCII; `url` is a `uri` with `//` and a host after the scheme; `hostname` is RFC 1123 labels; `ipv6` takes no zone; `datetime` is RFC 3339 with a capital `T`, stated as `date-time`. `uuid.UUID`, `bites.ULID`, `bites.Date` and `time.Time` already check themselves and take no format.

`unique` on up to 16 items compares them pairwise and allocates nothing. A typed JSON request with a rule tag on every field is 2 allocations, as without them ([ADR 0003](../adr/0003-the-trade-budget.md)): a field with rules gets a decoding step of its own at Registration, and the type of the field keeps its shared one.

### validate tag

The words are separated by commas; a word with an argument is `word=argument`. Registration refuses, naming the field, the tag and what to write: a word that is not a rule, with the nearest one when it is close (`mx is not a rule: did you mean max?`); a word bites leaves out on purpose, with its bites spelling (`gte=1` is `min=1`, `lte` is `max`, `required` is dropped because a plain field is required and an `Opt[T]` may be absent, `omitempty` is an `Opt[T]`, `eq` is `oneof`, `alpha` and its kin are a `pattern`, `keys` is the map's key type deciding itself); a rule across fields (`eqfield`, `required_if`), which is the Input's [`Validate`](./errors.md#invalid); a rule that does not fit the field's type, saying what it fits; a rule or a `pattern` on a pointer, saying which type takes the tag (`bites.Opt[string]` or `bites.Null[string]`, only the `Opt` outside a JSON value); a word twice; a `oneof` or `accept` list written with commas, or a `oneof` value in quotes; a missing or malformed argument; bounds that leave no value (`min=5,max=2`, `gt=1,lt=1`, a `multipleof` with no multiple between the bounds); `len` beside `min` or `max`; `gt` beside `min` or `lt` beside `max` (a side is stated once); a length or format beside `oneof`, which already lists every value; two formats; a rule about one value on a list without `dive`; `dive` on what is not a list or a map, or followed by nothing; `readonly` outside a `Body` or after `dive`; `unique` on a map, whose keys are distinct already, or on a list of structs, whose equality is the Input's `Validate`; an empty tag. Rows of the refusal table:

```text
GET /x: TagTypo.Slug: validate:"mx=40": mx is not a rule: did you mean max? (the rules: min, max, len, gt, lt, multipleof, oneof, unique, dive, readonly, email, url, uri, uuid, hostname, ipv4, ipv6, ip, date, datetime, accept, maxsize, width, height)
GET /x: TagGte.Page: validate:"gte=1": gte is not a rule bites reads: bites bounds are inclusive and have one word each: write min=1
POST /x: TagMinAboveMax.Body.Name: validate:"min=5,max=2": min=5 is above max=2, so no value could be valid
POST /x: TagFormatOnList.Body.L: validate:"email": email is about one value, and []string, a list: write it after dive to apply it to each element (validate:"dive,email")
GET /x: TagReadOnlyQuery.ID: validate:"readonly": readonly marks a Body member only the server sends, and a query field is always read from the request: drop readonly
```

A `readonly` member of a tagged union marks a variant only the server carries ([Discriminator method](#discriminator-method)); a variant field takes no other tag.

### pattern tag

`pattern:"^[a-z0-9-]+$"` is a regular expression a string matches, compiled once with Go's `regexp` and checked after the length; on a list it is about each item. The tag is a quoted Go string, so a backslash is written twice (`pattern:"^\\d+$"`). The match is unanchored, as Go's `MatchString` and JSON Schema's `pattern` both are, so write `^` and `$` when the whole value must match. A value that fails is `must match the pattern`, rule `pattern`; the sentence holds neither the client's value nor the expression, which the document already gives.

The document's reader runs the expression as ECMA-262, so Registration refuses what the two read differently ([`docs/research/pattern-dialect/` at 4d6702c](https://github.com/nevindra/bites/blob/4d6702cc13c9a65b88cdf6e4248bd63f68cbb756/docs/research/pattern-dialect/report.md)). Allowed: literals; classes of literals, ranges and `\d \D \w \W`; the escapes `\d \D \w \W \b \B \t \n \r \f \v \xHH`, `\p{X}` and `\P{X}` of a Unicode general category, and a backslash before one of `^$\.*+?()[]{}|/` (and `-` in a class); the groups `(...)`, `(?:...)` and `(?<name>...)`; the quantifiers `* + ? {n} {n,} {n,m}`, each with an optional lazy `?`; `|`, `^` and `$`. Refused, each naming the construct: flag groups (`(?i)`), `(?P<name>...)`, lookaround, `\A`, `\z`, `\Q...\E`, `\x{...}`, a backreference, a POSIX class, `\pL` and `\p{Greek}`, `\s` and `\S` (write `[ \t\n\r\f]`) and `.` (write `[^\n\r]`), a lone `{`, `}` or `]`, a quantified anchor, a class escape as a range end, `\b` in a class. An empty pattern, one that does not compile, and a pattern on a field that is not a string, on a `oneof` or on a type that decodes itself are refused:

```text
POST /x: TagPatternDot.Body.S: pattern:"^.+$": uses ., which RE2 reads as any character but \n and ECMA-262 as any but \n, \r, U+2028 and U+2029: write the class, as [^\n\r]
```

### default tag

`default:"50"` is what an absent query, header, cookie or Form field means, written as a client would send it and decoded by the field's own decoder, once, at Registration ([ADR 0041](../adr/0041-presence-is-a-type.md)). A field with a default is optional for the client and present for the handler, and the API document gives the parameter `default`. A value that is sent keeps the client's value, and a bad one is a 400, never the default. A default costs no allocation for a built-in type and what a sent value costs for a `TextUnmarshaler`; one that depends on the clock or on another field is an `Opt` the handler resolves. Refused at Registration:

| Mistake | Message (after the route label) |
|---|---|
| a path parameter | `DefPathIn.ID has a default, but a path parameter is always present` |
| an `Opt` | `DefOptIn.Limit: default:"5": a default removes the absence an Opt exists to report: make the field a plain int` |
| a list or a comma-separated list | `DefListIn.Tags: default:"a": a list has no default: a list default would be one slice shared by every request or a copy made for each` |
| a map, a file or an `IfMatch` | `MapDefault.Filter: default:"a": a map has no default: a map default would be one map shared by every request or a copy made for each` |
| a value its type or rules refuse | `DefRangeIn.Limit has default:"500", which its own type or rules refuse: expected an integer between 1 and 100` |
| a member of a JSON `Body` | a refusal naming the field: use `Opt[T]` and `Or` in the handler, or a `Form`, whose fields are read like a query |

<!-- compiles: decls -->

```go
type PagedQuery struct {
	Limit int               `query:"limit" validate:"min=1,max=100" default:"50"`
	Sort  string            `query:"sort" validate:"oneof=risk due" default:"risk"`
	Q     bites.Opt[string] `query:"q"`
}
```

### example tag

`example:"ada@example.com"` is the value the API document shows beside the field, as `examples: [...]`. It is checked at Registration as a request's value would be, so an example its own rules refuse is refused: a text field's example is decoded as a client would send it, and a `Body` member's is JSON (a number, `true`, an object), or the text itself for a member written as a JSON string. A file has no example. A list written as text (a `path`, `query`, `header`, `cookie` or `Form` value, an XML element) takes its elements separated by commas, `example:"1,2"`.

```text
GET /x: the API description cannot describe TagExampleQuery.H: example:"ab" is refused by the field's own type or rules: must be between 3 and 12 characters: change the example so the field accepts it
```

### Rule methods are not read

Rules were once methods of a named type (`Length`, `Range`, `Items`, `Members`, `MultipleOf`, `ExclusiveMin`, `ExclusiveMax`, `Unique`, `Pattern`, `Format`, `Values`, `Check`, `Example`, `ServerOnly`). A method of one of those names is now the type's own. Registration does not read it, so the rule it states is not checked: write it as a tag of the field. [`bites vet`](./tools.md#bites-vet) reports such a method (`retired-method`) with the tag to write. `pg.Sort` keeps its `Values`, the one list of a type that the SQL reads too.

### One set of rules for a named type

The fields of one named type of the application carry the same value rules wherever they sit ([ADR 0123](../adr/0123-the-fields-of-one-named-type-carry-one-set-of-rules.md)). `Check` compares the `validate` and `pattern` rules of every field of such a type across every Input (path, query, header and cookie fields, `Form` members, the `Body` and its members at any depth, inside `Opt`, `Null` and lists, and the messages of a WebSocket route), as parsed, so their order does not matter. A type whose fields disagree is one `RegistrationError` naming each field with its rules, or `no rule`, and the line of its route. Presence (`Opt`, `Null`), `default`, `example` and `readonly` are not compared. A list or a map of the type is compared by the rules after `dive`. Not compared: a predeclared or unnamed type (`string`, `[]string`), a type that decodes itself (it takes no rule tag), and the framework's own types. A field whose rules differ on purpose takes another type: the base type or a type of its own.

```text
the fields of type bites_test.SameName carry different rules, so one accepts a value another refuses: put the same validate and pattern tags on each, or check the value in an UnmarshalText of bites_test.SameName and drop the tags; a field whose rules differ on purpose takes another type (plain string, or a type of its own)
	POST /names: SameRulesBody.Body.Name (body.name): validate:"min=1,max=64", registered at main.go:21
	GET /names: SameRulesQuery.Name (query.name): no rule, registered at main.go:22
```

### A key a map allows

A map's keys have no rule tag: a key type that allows only some keys decodes itself with `UnmarshalText`, and a key it refuses is a 400 at `query.filter[key]` (`expected a valid value of type main.FilterKey`, rule `type`). The API document states the key type's schema as `propertyNames`.

## Body types

The type of the `Body` field decides how a JSON, raw or streamed request body is read, and a form is its own field, [`Form`](#form), in place of it ([ADR 0044](../adr/0044-the-body-type-decides-how-a-body-is-read.md)). An Input with both a `Body` and a `Form` is refused: a request has one body.

| `Body` is | Accepts | Read as |
|---|---|---|
| a struct, slice or map | `application/json` or any `*/*+json` | JSON |
| `Opt[T]` of a struct, slice or map | the same | JSON, or nothing: a request with no body leaves the `Opt` unset |
| `Raw[T]` | the same | JSON, with the exact bytes kept |
| a struct with an `XMLName xml.Name` field, or an `Opt[T]` or `Raw[T]` of one | `application/xml`, `text/xml` or any `*/*+xml`, in UTF-8 | XML (below) |
| `[]byte` | any | the bytes as sent |
| `Upload` | `multipart/form-data` | a stream of parts, read by the handler |
| `BodyReader` | any | the bytes as sent, as an `io.Reader` the handler reads while it arrives |

A body whose `Content-Type` the route does not accept is a 415, a JSON body sent with none included. A JSON body is `application/json` or `application/*+json` of any length; a `charset` parameter other than UTF-8 is a 415 `the body must be encoded as UTF-8, not "utf-16"`, and other parameters are ignored. An empty `[]byte` body is allowed; an empty JSON or `Raw[T]` body is a 400 `required` at `body`, unless the Body is an `Opt[T]`. A body over `MaxBody` is a 413 and one that arrives too slowly is a 408. A JSON body with a member the type does not have is a 400 naming it (`unknown field`), unless the route has `AcceptUnknownMembers`. The decoder reports every error, not the first, up to 20, and nesting over `Limits.MaxDepth` is a 400 ([ADR 0015](../adr/0015-json-is-our-own-codec-on-jsontext.md)). A body that is a string, a pointer, or holds an interface is refused at Registration (`BodyString.Body is string; a Body is a struct, slice or map (read as JSON), a struct with an XMLName field (read as XML), []byte, Raw[T], Upload or BodyReader, and a form is a Form section beside it`).

**An optional Body.** `Body bites.Opt[T]`, with `T` a struct, slice or map, is a JSON body that may be absent. A request with no body (no `Content-Length` above 0 and not chunked) leaves the `Opt` unset, and the handler reads `b, ok := in.Body.Get()`. A request with a body has it read exactly as a plain JSON body: the same 415 for a type that is not JSON, and a required field inside is still required (`{}` is a 400 naming `body.note` when `Note` is required). A body of `{}` is a sent body, not an absent one. In the API document the route's `requestBody.required` is false; it stays true for every other body. It costs nothing on the guarded axes ([ADR 0003](../adr/0003-the-trade-budget.md)). Refused at Registration:

| Mistake | Reason in the message |
|---|---|
| an `Opt` Body of a scalar | `POST /x: BodyOpt.Body is Opt[string]; an Opt Body is a JSON body that may be absent, so it holds a struct, slice or map` |
| an `Opt` Body of a `Raw`, `Upload`, `BodyReader` or `[]byte` | `POST /x: BodyOptRaw.Body is Opt[Raw[struct { N int }]]; an Opt Body is a JSON body that may be absent, and a Raw[struct { N int }] is a Body of its own: give it without Opt` |

**An XML Body.** A struct with a field `XMLName xml.Name` is read as XML ([ADR 0120](../adr/0120-a-struct-with-an-xmlname-is-an-xml-body-read-by-a-plan-of-our-own-over-rawtoken.md)), by a plan compiled at Registration over `encoding/xml`'s tokenizer. The `XMLName` tag names the root element and its namespace (`xml:"urn:shop Order"`); every other member has an `xml` tag: `name`, `namespace name`, `name,attr`, `,chardata`, `a>b`, or `-`. A member is a scalar a text value can be (and its `Opt`), a struct, or a slice of either (repeated elements; an empty list is no element, so a list that must have one says `validate:"min=1"`). The `validate`, `pattern` and `example` tags, `Validate` and `Invalid` work as for JSON. A mistake is located `body.Qty`, `body.@id` for an attribute, `body.Line[1].SKU`; an element or attribute the type lacks is `unknown field` (unless `AcceptUnknownMembers`; `xmlns` and `xsi:*` attributes are not counted), a second element for one value `sent more than once`, a child element in a scalar `expected text, not an element`, text among elements `expected elements, not text`. A 400 at `body` ends decoding for a body that is not well-formed, a `<!DOCTYPE` (`a DTD is refused`), nesting past `Limits.MaxDepth` (skipped elements counted), the wrong root element or namespace, and anything after the root but whitespace and comments. A `Content-Type` that is not XML is a 415 `the body must be sent as application/xml`, and a charset other than UTF-8, in the header or the XML declaration, a 415 naming it. A tag with no namespace matches an element of that name in any namespace, and only an attribute with no prefix; an attribute or element with a prefix no `xmlns:` declares ends the body. The `xml:` attributes are tagged with their namespace (`xml:"http://www.w3.org/XML/1998/namespace lang,attr"`). An answer whose body type is an XML struct is written as `application/xml; charset=utf-8` ([responses](./responses.md)). In the API document it is `application/xml` with the OpenAPI `xml` object. Errors are problem+json; there is no `Accept` negotiation.

| Mistake | Reason in the message |
|---|---|
| a member with no `xml` tag | `POST /x: CreateOrder.Body.Qty has no xml tag; an XML element is named by its integration, not by a naming policy, so write xml:"Qty" (or xml:"qty,attr" for an attribute)` |
| `,omitempty` | `... is tagged ,omitempty, which bites does not read: a member that may be absent is an Opt[T], left out when it is unset, so drop ,omitempty and make the field Opt[int]` |
| `,innerxml`, `,any`, `,comment`, `,cdata`, an unknown option | `... is tagged ,innerxml, which bites does not read: the raw markup of an element is mixed content no type can check; type its children as members, or take the whole body as Raw[T] or []byte`, and a sentence of its own for each |
| a pointer, an interface, a map, an array, a func | `... is a pointer, which cannot say whether nil meant absent: use Opt[int] for an element that may be absent`, and a sentence of its own for each |
| `Null[T]` | `... is a Null, but xsi:nil is not read yet: use Opt[int] for an element that may be absent` |
| an `Opt` of a list, a list of `Opt` | `... is an Opt of a list; an XML list is its repeated elements and none is an empty list, so drop the Opt (and write validate:"min=1" when one is required)` |
| a `json` tag inside an XML struct | `... has a json tag inside an XML struct, which reads xml tags only: drop the json tag, or give the JSON shape a type of its own` |
| an `XMLName` with no tag, or not an `xml.Name` | `... .XMLName has no xml tag; the root element is named by its integration, so write xml:"Order", or xml:"urn:example Order" with its namespace` |
| two members for one element, an attribute and an element or an `a>b` group with one name, a value and an `a>b` group with one name, a recursive type | a sentence of its own naming both fields |
| a name that is not an XML name, or one with a prefix | `... has the name "a<b", which is not an XML name: ...`, `... has the name "xml:lang": a tag takes no prefix, so give the namespace itself, as xml:"http://www.w3.org/XML/1998/namespace lang,attr"` |
| the attribute `xmlns`, the namespace `http://www.w3.org/2000/xmlns/`, an element in the `xml` namespace | a sentence of its own for each, saying what to write instead |
| a `time.Duration` | the sentence a query or JSON value of the type gets |
| an XML struct inside JSON (a JSON member, a list Body, an `Events[T]`, a message) | `... xmlEvent is an XML struct (it has XMLName), which is read and written as XML only as a whole Body or the Body of an answer, never inside JSON: make it the Body itself, or give the JSON shape a type of its own without XMLName` |

Allocations: an XML POST with an XML answer is 31 ([ADR 0003](../adr/0003-the-trade-budget.md)).

Allocations: a typed JSON POST is 2; a body that did not all arrive with its head, or a chunked one, is 3; a urlencoded `Form` POST is 2; a multipart `Form` POST is 3, plus 2 for each file kept in memory ([ADR 0003](../adr/0003-the-trade-budget.md)).

Guide: [requests](../guide/requests.md) and [forms and uploads](../guide/forms-and-uploads.md).

### `Form`

A form is the Input's `Form` field, a struct taken by value, named `Form`, in place of `Body`:

```go
type CreateNote struct {
	Form struct {
		Title string   `form:"title" validate:"min=1"`
		Tags  []string `form:"tags"`
	}
}
```

The handler reads `in.Form.Title`. Its members are decoded exactly like query fields: the same field types, repeated keys for a list, `Opt` for a member that may be missing, the rule tags, and a name from a `form:"name"` tag (exact) or, with no tag, from the naming policy. A mistake is located as `form.title` and a list element as `form.tags[1]`. A member the type does not have is a 400 `unknown field` at `form.<name>` (unlike the query), unless the route has `AcceptUnknownMembers`. A form with more fields than `Limits.MaxFields` is a 413.

**A Form with no file member is read as `application/x-www-form-urlencoded` only.** A `multipart/form-data` body sent to it is a 415 with the detail `the body must be sent as application/x-www-form-urlencoded: this form has no file member, so it is not read as multipart/form-data`, and any other media type is a 415 saying `the body must be sent as application/x-www-form-urlencoded`. It is a body read whole, like JSON, so [`Decompress`](#decompress), `Idempotency` and the allocation budget apply to it, and the API document states one media type for it. **A Form that holds a file member is read as `multipart/form-data`**: see [a multipart `Form`](#a-multipart-form).

In the API document a urlencoded Form is `application/x-www-form-urlencoded` and a multipart one `multipart/form-data`; an anonymous `Form` struct becomes a component named after the Input with `Form` appended (`UploadFileForm`), where a JSON body's is `...Body`.

Refused at Registration (each a row of the refusal table, after the route label):

| Mistake | Message |
|---|---|
| a `Form` and a `Body` in one Input | `UploadFile has both UploadFile.Body and UploadFile.Form, and a request has one body: keep Form for a form (urlencoded, or multipart when it holds a file), or Body for JSON, Raw[T], []byte, Upload or BodyReader` |
| a `Form` on a GET, HEAD or DELETE route | `GET /x: X.Form is the request body, but a GET route has no request body: put the values in the query (a field tagged query:"name"), or make the route a POST` |
| a `Form` that is not a struct | `X.Form is int; a Form is a struct whose fields are the form fields, and a field that may be missing is an Opt inside it` |
| a `Form` that is a pointer | `X.Form is a pointer; a section is a struct taken by value, and a pointer cannot say whether nil meant absent or null` |
| a `Form` and an `Upload` in one Input | `X holds a Form and an Upload; a request body is read one way` |
| a `Null` or a nested struct member | the text a query field gets |
| a `form` tag that names nothing, is `-`, or a source tag on a member | `X.Form.Title has a query tag, but a Form member takes its name from form, not query: write form:"q", or move the field out of the Form onto the Input` |
| a Policy or a Provider that asks for a `Form` field | the text it gets for `Body`, with `the dependency Form` |

### `Raw`

```go
type Raw[T any] struct {
	Value T
	// Has unexported fields.
}
```

Raw is a Body that keeps the exact bytes beside the decoded value, for a webhook whose signature covers the bytes as sent: re-encoding `Value` does not reproduce them. It requires a JSON content type, like a struct body. The handler checks `Bytes()` against the signature with the secret its struct holds. As the message type of a WebSocket route it keeps the message's bytes ([websocket](./websocket.md#inbox)).

### `RawJSON`

```go
type RawJSON[T any] struct {
	// JSON is the value exactly as it arrived, or the bytes to write. Nil is null on the wire.
	JSON json.RawMessage
	// Has unexported fields.
}
```

RawJSON is a JSON value the application owns and does not decode, read and written as bytes and described in the API document as `T` ([ADR 0087](../adr/0087-a-json-value-the-app-owns-is-raw-json-bytes-documented-as-a-type.md)): a patch of style fields an editor defines, a batch of operations. It is a member of a Body, an Output, a list, a map, an `Opt` or a `Null`, never a whole body (that is [`Raw`](#raw) or `[]byte`).

Its one field, `JSON`, is the value exactly as it arrived, `null` included (the four bytes), or the bytes to send; an empty `JSON` is written as `null`. `MarshalJSON` and `UnmarshalJSON` (pointer receiver) are the methods that do this; `UnmarshalJSON` keeps a copy, so nothing pooled reaches the handler. `T` is not checked against the bytes: it only decides the schema, which is `T`'s own (a component for a struct) and allows `null` in a request and in a response. A handler that wants the bytes checked decodes `JSON` into `T` itself.

`json.RawMessage` and `jsontext.Value` stay "any JSON", described as `{}`, and now accept `null` as the bytes `null` too; use `RawJSON` when the shape is known.

Registration refuses a `T` that cannot be a shape, each a row of the refusal table: an interface (`bites.RawJSON[interface {}] names no shape: an interface has none, so use json.RawMessage for any JSON`), a pointer (`null is already accepted, so name the type itself, RawJSON[int]`), `json.RawMessage`, `jsontext.Value` or another `RawJSON` (`T is itself free-form JSON; use json.RawMessage, or name the shape the value has`), and any `T` the codec refuses as a field.

<!-- compiles: decls -->

```go
type SuggestedCell struct {
	Value string
	// Style is a patch of Style fields: an object, or null when the Cell proposes none.
	Style bites.RawJSON[StylePatch]
}

type StylePatch struct {
	Bold  bool   `json:"bold"`
	Color string `json:"color"`
}
```

### `RawJSON.MarshalJSON`

```go
func (r RawJSON[T]) MarshalJSON() ([]byte, error)
```

MarshalJSON writes `JSON` as it is, or `null` when it is empty.

### `RawJSON.UnmarshalJSON`

```go
func (r *RawJSON[T]) UnmarshalJSON(b []byte) error
```

UnmarshalJSON keeps a copy of `b`, `null` included, so nothing pooled reaches the handler.

### `IfMatch`

```go
type IfMatch struct {
	// Has unexported fields.
}
```

IfMatch is the `If-Match` header of a write: the version of the record the client read and means to change ([ADR 0089](../adr/0089-an-answer-carries-a-validator-and-a-write-checks-the-version-it-read.md)). It is a field of an Input tagged `header:"If-Match"`, and the handler checks it against the record's current version with [`Check`](#ifmatchcheck) before it writes; the zero value is a request that sent none, which [`Present`](#ifmatchpresent) reports. Registration refuses an `IfMatch` that is not a `header` field, one with another header name, an `Opt[IfMatch]` and a list of `IfMatch`. A header that is not `*` or a list of quoted entity-tags is a 400 located at `header.If-Match` and never ignored, since ignoring it would make the write unconditional; a value over 1024 bytes or naming more than 16 tags, and a second `If-Match` line, are 400s too. A handler that declares the field and returns without calling `Present` or `Check` is logged on every success, as a write that was not conditional. The API document states an optional `If-Match` header parameter and the 412 and 428 answers.

<!-- compiles: decls -->

```go
type Room struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Version int64  `json:"version"`
}

type UpdateRoom struct {
	ID      int64         `path:"id"`
	IfMatch bites.IfMatch `header:"If-Match"`
	Body    struct{ Name string }
}

func updateRoom(ctx context.Context, in UpdateRoom) (bites.OK[Room], error) {
	cur := Room{ID: in.ID, Name: "lobby", Version: 7} // loaded with the row locked
	if err := in.IfMatch.Check(strconv.FormatInt(cur.Version, 10)); err != nil {
		return bites.OK[Room]{}, err // a 428 with no If-Match, a 412 with a stale one
	}
	cur.Name, cur.Version = in.Body.Name, cur.Version+1
	return bites.OK[Room]{Body: cur, ETag: bites.ETagOf(strconv.FormatInt(cur.Version, 10))}, nil
}
```

### `IfMatch.Present`

```go
func (m IfMatch) Present() bool
```

Present reports whether the request sent an `If-Match`. A handler that accepts writes with no precondition asks this and skips `Check` when it is false; asking counts as looking at the header, so the write is not logged as unchecked.

### `IfMatch.Check`

```go
func (m IfMatch) Check(version string) error
```

Check compares the version the client sent with `version`, the current one of the record the handler loaded, and returns nil when they are the same. It returns a 428 problem when the request sent no `If-Match`, and a 412 when the header names other versions only; `*` matches, so call `Check` after the 404, not before. The comparison ignores `W/`, because the framework's own gzip and many proxies weaken a strong tag and the client sends back what it got, which departs from RFC 9110's strong comparison on purpose ([ADR 0089](../adr/0089-an-answer-carries-a-validator-and-a-write-checks-the-version-it-read.md)). `version` is the text of `ETag.Version` for the same record; one that cannot be in a tag is an error the handler returns and the client sees as a 500. The check and the write must be one atomic step in the store (a row lock, or an `UPDATE` whose `WHERE` names the version just checked): the framework cannot make them one.

### `IfMatch.UnmarshalText`

```go
func (m *IfMatch) UnmarshalText(b []byte) error
```

UnmarshalText reads an `If-Match` value: `*`, or one or more entity-tags separated by commas. It is what the framework runs on the header, so a test of a handler that builds an `IfMatch` by hand reads it the same way. The text is kept, not copied.

### `Raw.Bytes`

```go
func (r Raw[T]) Bytes() []byte
```

Bytes is the request body exactly as it arrived. It is not modified afterwards and not reused for another request, so it may be kept ([ADR 0008](../adr/0008-no-pooled-object-reaches-the-user.md)). Do not write to it: the strings of `Value` are views of these bytes, so a write changes `Value` too. Copy it first (`bytes.Clone`) to change it.

<!-- compiles: decls -->

```go
type Webhook struct {
	Signature bites.Opt[string] `header:"X-Signature"` // Opt, so a request without it is the handler's 401, not a 400
	Body      bites.Raw[struct{ Event string }]
}

type Hooks struct{ Secret []byte }

func (h Hooks) Receive(ctx context.Context, in Webhook) (bites.NoContent, error) {
	sig, _ := in.Signature.Get()
	mac := hmac.New(sha256.New, h.Secret)
	mac.Write(in.Body.Bytes())
	if !hmac.Equal([]byte(sig), []byte(hex.EncodeToString(mac.Sum(nil)))) {
		return bites.NoContent{}, bites.Unauthorized("bad signature")
	}
	return bites.NoContent{}, nil
}
```

## Uploads

### `Upload`

```go
type Upload struct {
	// Has unexported fields.
}
```

Upload is a Body whose handler reads a `multipart/form-data` request part by part while it arrives. Nothing is buffered whole: the handler asks for the next part, reads it as far as it wants, and asks again, so a 2 GiB upload costs the handler's own choices and a 32 KiB window. The other fields are decoded and `Validate` has run before the handler is called; the body has not been read, so a request the Input refuses never gets a `100 Continue`.

An Upload and every Part from it are valid only while the handler runs; after that `NextPart` and `Read` fail with [`ErrUploadClosed`](#erruploadclosed). A handler that returns before the last part leaves a body unread, and the connection is closed after the answer.

Limits: an Upload route must be given [`MaxBody`](#maxbody) on the route; `MaxBody` set only through `Options.Limits` does not count. `BodyTimeout` defaults to `max(30 s, MaxBody / 128 KiB/s)`. [`MaxInFlight`](#maxinflight) bounds the uploads in flight and [`MaxParts`](#maxparts) the parts of one (128 by default). A part header over 8 KiB or with more than 16 fields is a 431, and a boundary over 70 bytes is a 400.

Refused at Registration:

| Mistake | Reason in the message |
|---|---|
| no `MaxBody` on the route | `UploadIn.Body is an Upload, but the route has no MaxBody: how much a route may receive is the application's decision (an avatar wants 2 MiB, a video 2 GiB), so there is no default; give the route MaxBody(n)` |
| an Upload on a GET, HEAD or DELETE route | `UploadIn.Body is the request body, but a GET route has no request body: put the values in the query (a field tagged query:"name"), or make the route a POST` |
| an Upload as a field of a JSON body, or a list of them | `UploadInJSON.Body holds an Upload; an Upload is the whole Body, read part by part, not a field of a JSON body` |
| an Upload in a text field | `UploadInQuery.File: bites.Upload is a struct; text holds one scalar, ...` |

Allocations: 3 a request, plus 1 a part ([ADR 0003](../adr/0003-the-trade-budget.md)).

Guide: [forms and uploads](../guide/forms-and-uploads.md). Decision: [ADR 0044](../adr/0044-the-body-type-decides-how-a-body-is-read.md).

### `Upload.NextPart`

```go
func (u Upload) NextPart() (Part, error)
```

NextPart moves to the next part, skipping what is left of the current one, and returns it, in the shape of `multipart.Reader.NextPart`. It returns `io.EOF` after the last part, so a handler loops until it sees it. For a body that is refused (too large, too slow, cut short, malformed) it returns a `*StatusError` with the status the client should see (400, 408, 413 or 431), so returning it answers correctly; the connection is closed after the answer. After the handler returned it returns `ErrUploadClosed`. What the handler leaves unread of a part is skipped, so a part is passed by with `continue`.

<!-- compiles: decls -->

```go
type Avatar struct {
	ID   int64 `path:"id"`
	Body bites.Upload
}

func setAvatar(ctx context.Context, in Avatar) (bites.NoContent, error) {
	for {
		part, err := in.Body.NextPart()
		if err == io.EOF {
			return bites.NoContent{}, nil
		}
		if err != nil {
			return bites.NoContent{}, err
		}
		if part.Name != "avatar" {
			continue
		}
		if _, err := io.Copy(io.Discard, part); err != nil {
			return bites.NoContent{}, err
		}
	}
}
```

Allocations: one for the three strings of each part ([ADR 0003](../adr/0003-the-trade-budget.md)).

### `Part`

```go
type Part struct {
	Name         string
	FileName     string
	DeclaredType string

	// Has unexported fields.
}
```

Part is one part of an Upload. `Name`, `FileName` and `DeclaredType` are what the client sent, as data. `FileName` in particular is never a path: it may be `../../etc/passwd` or a Windows path, and the framework never opens it. A handler that stores a file under a name of its own choosing is safe; one that joins `FileName` to a directory has chosen to trust the client (`os.Root` refuses it anyway). `FileName` is empty for a plain form field. A Part is an `io.Reader`; it is valid until `NextPart` is called again.

### `Part.Read`

```go
func (p Part) Read(b []byte) (int, error)
```

Read reads the part's body and returns `io.EOF` at its end. A Read after `NextPart` moved on fails with `ErrPartClosed`; after the handler returned, with `ErrUploadClosed`. A refused body returns a `*StatusError` as `Next` does.

### `BodyReader`

```go
type BodyReader struct {
	// Has unexported fields.
}
```

BodyReader is a Body whose handler reads the request body as it arrives, as an `io.Reader`, whatever its media type: Upload for a body that is not multipart (a resumable upload's chunk sent as the raw body of a PUT or PATCH, or `PUT /files/{name}` with `Content-Type: application/pdf`). Nothing is buffered whole; `io.Copy(store, in.Body)` is a handler. The other fields are decoded and `Validate` has run before the handler is called; the body has not been read.

A BodyReader is valid only while the handler runs; after that `Read` fails with [`ErrUploadClosed`](#erruploadclosed), as does the zero value. A handler that returns before the end of the body leaves bytes unread, and the connection is closed after the answer. A request with no body reads as an empty one.

Limits: the rules of an Upload. A BodyReader route must be given [`MaxBody`](#maxbody) on the route; `BodyTimeout` defaults to `max(30 s, MaxBody / 128 KiB/s)` and covers the whole body from the first `Read`; [`MaxInFlight`](#maxinflight) bounds the bodies in flight. The media type is not checked (a handler that wants one reads a `header:"Content-Type"` field); in the API document the body is `*/*` with the schema `{"type": "string", "format": "binary"}`.

Refused at Registration:

| Mistake | Reason in the message |
|---|---|
| no `MaxBody` on the route | `BodyReaderIn.Body is a BodyReader, but the route has no MaxBody: how much a route may receive is the application's decision (a part wants 8 MiB, a video 2 GiB), so there is no default; give the route MaxBody(n)` |
| a BodyReader on a GET, HEAD or DELETE route | `BodyReaderIn.Body is the request body, but a GET route has no request body: put the values in the query (a field tagged query:"name"), or make the route a POST` |
| a BodyReader as a field of a JSON body, or a list of them | `BodyReaderInJSON.Body holds a BodyReader; a BodyReader is the whole Body, read as it arrives, not a field of a JSON body` |

Allocations: 3 a request, as an Upload with no part; no window ([ADR 0003](../adr/0003-the-trade-budget.md)).

Guide: [receiving a body as it arrives](../guide/forms-and-uploads.md#receiving-a-raw-body-as-it-arrives). Decision: [ADR 0044](../adr/0044-the-body-type-decides-how-a-body-is-read.md).

### `BodyReader.Read`

```go
func (r BodyReader) Read(b []byte) (int, error)
```

Read reads the next bytes of the body into `b` and returns `io.EOF` at its end. It waits for the client on the connection's goroutine, up to the route's `BodyTimeout` for the whole body. A refused body (too large, too slow, cut short, a malformed chunked body) returns a `*StatusError` with the status the client should see, so returning it answers correctly. After the handler returned, it fails with `ErrUploadClosed`; a read in progress on another goroutine then is cut short with the same error, and the connection is closed after the answer.

### `ErrUploadClosed`

```go
var ErrUploadClosed = engine.ErrUploadClosed
```

ErrUploadClosed is returned by an Upload, a BodyReader or a Part used after its handler returned, so a goroutine that kept one cannot read another request's bytes ([ADR 0008](../adr/0008-no-pooled-object-reaches-the-user.md)). Test with `errors.Is(err, bites.ErrUploadClosed)`.

### `ErrPartClosed`

```go
var ErrPartClosed = engine.ErrPartGone
```

ErrPartClosed is returned by a Part read after `NextPart` moved the upload on. Test with `errors.Is(err, bites.ErrPartClosed)`.

## Multipart forms

### A multipart `Form`

A [`Form`](#form) field that holds a file member is read as `multipart/form-data` and decoded into the Form's struct before the handler runs. Choose [`Upload`](#upload) when the handler must see the bytes while they arrive (a file larger than it can keep, a signature checked on the way); choose a multipart `Form` when it wants the fields and the files together as values. The Form's members are the form's fields: a text member is decoded exactly like a urlencoded [`Form`](#form) member (the same types, `Opt`, repeated names for a list, the rule tags, `form` names and defaults, at most 64 fields and 8 lists), and a file member is a [`FormFile`](#formfile) whose rules are its `validate` tag, an `Opt` of one for at most one file, or a slice of them for any number under one name. The handler reads `in.Form.Title`. A mistake is located as `form.title`, a list element as `form.tags[1]`, a file as `form.cover`; a field the type does not have is a 400 `unknown field` unless the route has `AcceptUnknownMembers`.

The other fields are decoded first, and a mistake in one is a 400 answered before a byte of the body is read (so a client that sent `Expect: 100-continue` never sends it). The body is then read whole, before `Validate` and the handler, and every mistake in its fields and files is one 400, up to 20. `Validate` may read `Size`, `ContentType` and `Ext()` of a file, and not its bytes.

<!-- compiles: decls -->

```go
type NewListing struct {
	Form struct {
		Title   string `validate:"min=1"`
		Price   int64
		Cover   bites.FormFile            `validate:"accept=image/png image/jpeg,maxsize=5MiB,width=64-4096,height=64-4096"` // exactly one file, required
		Gallery []bites.FormFile          `validate:"max=8,accept=image/png image/jpeg,maxsize=5MiB"`                        // zero to 8 files under one name
		Floor   bites.Opt[bites.FormFile] `validate:"accept=image/png image/jpeg,maxsize=5MiB"`                              // at most one file
	}
}
```

Where a file lives: in memory while the request's files stay at or under 256 KiB (fixed in code) and the app's share (`Limits.UploadMemory`, 32 MiB) has room, and otherwise in an unlinked temporary file in `Limits.UploadDir` (`os.TempDir()` by default). Both figures are judgements, not measurements of a workload. The file is unlinked the moment it is made and the framework closes it when the request ends, so a handler that panics or a crash leaves nothing in the directory. A file part is read, and a file made, only for a field the type has.

Limits, all on by default and none a way out of `MaxBody`: the body (`MaxBody`, derived at Registration when the route gives none, see below; 413); one file (its `maxsize`; 413 at `form.cover`, `the file is over 5242880 bytes`); the parts (`MaxParts`, 128, 413); one text field (`Limits.MaxFieldBytes`, 64 KiB) and all the text of a request (`Limits.MaxFormBytes`, 1 MiB), 413 at the field; the routes in flight (`MaxInFlight`). A file that would pass the memory bounds goes to disk and the client is told nothing. A part with no name, a truncated body and malformed framing are the 400 an `Upload` gives, and close the connection.

The located answers: `required` for a missing field or file; `the file must be image/png or image/jpeg, and its content is application/pdf` (400, from `accept`, which checks the first bytes of the file and never the name or the type the client declared); `the image is 5000 pixels wide, at most 4096 are allowed` (400, from `width` and `height`); `expected one file, got 2` for a repeated name given to a single file; `a file part needs a filename` for a plain text part sent under a file field's name; `a text field was sent as a file` for the reverse.


**The route's `MaxBody` is derived** when the route gives none: the `maxsize` of every file member (a list of files is `maxsize` times its `max`), plus `Limits.MaxFormBytes` (1 MiB by default) when the form has any text field, plus 1 KiB of framing for each of the route's `MaxParts` parts (128 by default, so 128 KiB). The 1 KiB bounds a part's boundary line (at most 74 bytes), its `Content-Disposition` with a 255-byte file name, its `Content-Type` and the CRLFs; a browser writes about 200 bytes. A `MaxBody` that is given and at least the derived number is kept; a smaller one is refused naming the number. A list of files with no `max` (a `min` alone states none) cannot be derived from, so the route must be given `MaxBody` (a file with no `maxsize` is refused as a rule mistake, since `maxsize` is required). The start-up log line is `upload POST /x: max body bytes, derived from the Form's MaxSize, MaxFormBytes and MaxParts` with `source=default`, and `upload POST /x: max body bytes` with `source=custom` when given; the body timeout is derived from it as for any upload. A list over its `max` is a 400 at the field, and the files past it are not received. A multipart `Form` is a stream, so `Decompress` on its route is refused.

In the API document the body is `multipart/form-data` with the object schema of the Form: a text field as in a `Form`, a file `{"type": "string", "format": "binary"}`, a list of files an array of those and not required, and an `encoding` entry for each file member that has `accept` (`{"contentType": "image/png, image/jpeg"}`); `maxsize` is stated in the member's description.

Refused at Registration (each a row of the refusal table, after the route label):

| Mistake | Message |
|---|---|
| a `FormFile` with no `maxsize` | `X.Form.Cover is a FormFile with no maxsize, so the most the route may receive cannot be derived from X.Form: give it validate:"maxsize=5MiB" (with accept for the types it takes), or give the route MaxBody`; beside a `validate` tag that lacks it, `X.Form.Cover: validate:"accept=image/png": a file states the largest size it may have: add maxsize=5MiB (in B, KiB, MiB or GiB)` |
| a list of files with no `max` | `X.Form.Pics is a list of files with no max, so how many files it holds, and the most the route may receive, cannot be derived from X.Form: state the most it holds with validate:"max=4" on the field, or give the route MaxBody` |
| a `MaxBody` below the derived number | `X.Form: the route is given MaxBody(1048576), but a valid request to this form can be 1703936 bytes (the maxsize of its files, 1048576 bytes of text by Limits.MaxFormBytes when it has a text field, and 1024 bytes of framing for each of 128 parts by MaxParts): leave MaxBody off the route so it is derived, or give at least MaxBody(1703936)` |
| a `FormFile` in a `path`, `query`, `header` or `cookie` field | `NewListing.Cover is a FormFile outside a Form; a file is a part of a multipart body, so make it a member of the Input's Form field` |
| a `FormFile` in a JSON Body | `X.Body.Cover is a FormFile in a JSON body; a file is a part of a multipart body, so move the fields to the Form field of the Input, which is read as multipart/form-data when it holds a file` |
| a pointer, map, array, `[]Opt[F]`, `Opt[[]F]`, `[]byte`, `*multipart.FileHeader` or `io.Reader` as a file member | `NewListing.Form.Cover is a *bites.FormFile; a file field is a FormFile, an Opt of one, or a slice of one` (with ` (bites has no multipart.FileHeader; FormFile.Open returns the reader)` after it for a `[]byte`, a `*multipart.FileHeader` or an `io.Reader`) |
| a struct that embeds `FormFile` (the wrapper type with `Accept`, `MaxSize` and `Dimensions` methods) | ``X.Form.Cover is a Photo, a struct that embeds FormFile, which bites no longer reads: a file member is a bites.FormFile (or an Opt or a slice of one) whose rules are its validate tag, as validate:"accept=image/png image/jpeg,maxsize=5MiB", in place of the Accept, MaxSize and Dimensions methods`` |
| an `accept` entry that bites cannot tell by content (`text/csv`, `font/*`) | `NewListing.Form.Cover: validate:"accept=text/csv,maxsize=1MiB": accept lists text/csv, which the sniffer never answers, so no file could be accepted: list types of image/png, image/jpeg, image/gif, image/webp, image/bmp, image/x-icon, image/avif, image/heic, application/pdf, application/zip, application/gzip, audio/mpeg, audio/wav, application/ogg, video/mp4, video/webm, text/plain, application/octet-stream` |
| a `width` or `height` that is not a range, whose minimum is over its maximum, or beside an `accept` that is not only `image/png`, `image/jpeg` and `image/gif` | a refusal naming the field and the tag; both bounds are needed because a small file can declare a huge image (a decompression bomb) |
| an `accept` entry that is not `type/subtype` or `type/*`, an empty list, or `*/*` | a refusal naming the field and the tag |
| a `maxsize` under 1 or over the route's given `MaxBody` | a refusal naming the field and the tag |
| more than 8 lists, files included | `NewListing.Form.Gallery: a Form can hold at most 8 lists` |
| a multipart `Form` on a GET, HEAD or DELETE route, beside a `Body`, or beside an `Upload` | the rows of [`Form`](#form) |

`Limits.UploadMemory`, `MaxFieldBytes` and `MaxFormBytes` below zero, and a `Limits.UploadDir` that does not exist or cannot be written, are refused by `New` (see [`Limits`](./app.md#limits)). A spill directory on tmpfs is not refused: the start-up log warns that a file written there is memory.

Allocations: 3 a request, as for an Upload, plus 2 for each file kept in memory (its record and its bytes) and 1 more for the second and later files of a list; a file spilled to disk costs about 10 more (the temporary file's name and descriptor). The text fields cost nothing when the body arrived with its head and one allocation each when it did not. A typed JSON request still allocates 2 ([ADR 0003](../adr/0003-the-trade-budget.md)).

Guide: [forms and uploads](../guide/forms-and-uploads.md). Decision: [ADR 0044](../adr/0044-the-body-type-decides-how-a-body-is-read.md).

### `FormFile`

```go
type FormFile struct {
	FileName     string
	ContentType  string
	DeclaredType string
	Size         int64

	// Has unexported fields.
}
```

FormFile is one file received in a multipart [`Form`](#a-multipart-form). The rules of the file are a `validate` tag on the member, each checked on the file's content and never on the name or the type the client sent: `accept` lists the media types the content may be, separated by spaces (`image/png image/jpeg`, `image/*`; the first bytes are sniffed, and an entry bites cannot tell apart is refused at Registration, see [`SniffedTypes`](#sniffedtypes)); `maxsize` is the most bytes of the file (`5MiB`) and is required; `width` and `height` bound the pixels of a PNG, JPEG or GIF, each as a range (`width=64-4096`). On a list of files, `max` and `min` count the files. A bare `FormFile` with no tag has no `maxsize` and is refused.

`FileName` is the file name the client sent and `DeclaredType` the media type the client declared for the part, both data: `FileName` is never a path, the framework never opens it, and `DeclaredType` is never checked. `ContentType` is the media type of the first bytes of the file, the one to trust (one of `SniffedTypes`: `image/png` for a PNG whatever the client declared, `text/plain` for bytes with no binary byte such as a CSV, JSON, HTML or SVG file, `application/octet-stream` for the rest and for an empty file; empty only on the zero `FormFile`), and `Size` is the bytes actually received, not declared.

A file that breaks a rule is a 400 at its member (`form.cover`) saying what was found; one over `maxsize` is a 413. A file whose content `accept` does not list is never kept, in memory or on disk: it is refused on its first 32 KiB and the rest is discarded as it arrives. The pixel bounds are checked once the file is received, from the image's header only, so a small file that declares a huge image (a decompression bomb: 60000 by 60000 pixels in a few dozen bytes) is refused before anything is allocated for it; they apply to PNG, JPEG and GIF, the formats whose size the standard library reads (WebP is not among them), so `accept` must list only those. A mistake is a 400 such as `the image is 5000 pixels wide, at most 2048 are allowed` (also `high`, and `at least 64 are required`; the first bound broken is the one named), or `the image header cannot be read: the file is not a valid image/png`. A file with pixel bounds costs 5 allocations more than one without ([ADR 0003](../adr/0003-the-trade-budget.md)). [ADR 0044](../adr/0044-the-body-type-decides-how-a-body-is-read.md) decides it.

A FormFile is valid only while the handler runs. After it returns, `Open` and every reader from it fail with [`ErrUploadClosed`](#erruploadclosed), in memory or on disk, so a goroutine that kept one fails the same way for a small file and a large one and never reads another request's bytes ([ADR 0008](../adr/0008-no-pooled-object-reaches-the-user.md)); a handler that wants the file after it returns copies it first. The zero FormFile (an `Opt` that was not sent) holds no file and its `Open` fails.

### `FormFile.Ext`

```go
func (f FormFile) Ext() string
```

Ext is the file name extension of the sniffed `ContentType`, with its dot: `.png` for `image/png`, `.jpg` for `image/jpeg`, `.txt` for `text/plain`, `.bin` for `application/octet-stream`, and the empty string on the zero `FormFile`. It is the extension to give a file stored under a name of the application's choosing, so the key says what the bytes are and never what the client typed in `FileName`.

<!-- compiles: decls -->

```go
func storedKey(id string, f bites.FormFile) string { return id + f.Ext() }
```

### `FormFile.Open`

```go
func (f FormFile) Open() (FormFileReader, error)
```

Open returns an independent [`FormFileReader`](#formfilereader) over the file each time it is called. Because the reader implements `io.ReaderAt` as well as `io.ReadSeekCloser`, packages such as `archive/zip.NewReader` can read uploaded archives directly from memory or the spilled temporary file without copying them into a `[]byte`. Copy the file out in the handler (to a store, to a decoder): the reader fails with `ErrUploadClosed` once the handler has returned. A file never opened costs only the descriptor's close.

<!-- compiles: decls -->

```go
func create(ctx context.Context, in NewListing) (bites.Created[string], error) {
	r, err := in.Form.Cover.Open()
	if err != nil {
		return bites.Created[string]{}, err
	}
	defer r.Close()
	if _, err := io.Copy(io.Discard, r); err != nil { // stands for the store
		return bites.Created[string]{}, err
	}
	return bites.Created[string]{Location: "/listings/1"}, nil
}
```

### `FormFileReader`

```go
type FormFileReader interface {
	io.ReadSeekCloser
	io.ReaderAt
}
```

FormFileReader is the reader [`FormFile.Open`](#formfileopen) returns. It supports sequential reading (`Read`), seeking (`Seek`), closing (`Close`), and concurrent random-access reading (`ReadAt`) without changing the seek offset, for both in-memory files and files spilled to disk. After the reader is closed, `Read`, `ReadAt` and `Seek` return `os.ErrClosed`; after the handler returns, they return [`ErrUploadClosed`](#erruploadclosed).

### `SniffedTypes`

```go
func SniffedTypes() []string
```

SniffedTypes returns, in a slice of the caller's own, every media type [`FormFile.ContentType`](#formfile) and [`SniffMediaType`](#sniffmediatype) can name, and so every type an `accept` rule may list (and every major type of one followed by `/*`): image/png, image/jpeg, image/gif, image/webp, image/bmp, image/x-icon, image/avif, image/heic, application/pdf, application/zip, application/gzip, audio/mpeg, audio/wav, application/ogg, video/mp4, video/webm, text/plain, application/octet-stream. It is the list a refusal of an `accept` prints. SVG, HTML, CSV and JSON are not on it: they are text and sniff as `text/plain`, so a file a browser would run is never taken for an image.

### `SniffMediaType`

```go
func SniffMediaType(r io.Reader) (string, io.Reader, error)
```

SniffMediaType names the media type of the first bytes of `r` (at most 512 are read) and returns a reader that yields all of `r` again: the bytes read, then the rest. It is what an [`Upload`](#upload) handler uses to check a part before it stores it, with the sniffer a `FormFile`'s `accept` rule uses; the type is one of [`SniffedTypes`](#sniffedtypes). Only the first 512 bytes are buffered, never the file. A read error is returned with `application/octet-stream` and a reader that yields what was read before it.

<!-- compiles: decls -->

```go
// store stands for storage.Store.Put.
func portraitUpload(store func(r io.Reader) error) func(context.Context, struct{ Body bites.Upload }) (bites.NoContent, error) {
	return func(ctx context.Context, in struct{ Body bites.Upload }) (bites.NoContent, error) {
		for {
			part, err := in.Body.NextPart()
			if err == io.EOF {
				return bites.NoContent{}, nil
			}
			if err != nil {
				return bites.NoContent{}, err
			}
			typ, whole, err := bites.SniffMediaType(part)
			if err != nil {
				return bites.NoContent{}, err
			}
			if typ != "image/png" {
				return bites.NoContent{}, bites.BadRequest("the avatar must be a PNG")
			}
			if err := store(whole); err != nil {
				return bites.NoContent{}, err
			}
		}
	}
}
```

Decision: [ADR 0044](../adr/0044-the-body-type-decides-how-a-body-is-read.md).

## Body and upload options

These are `RouteOption` values, given to a route, or to a Router with [`Router.Defaults`](./app.md#routerdefaults) for all its routes. A value that cannot work panics where it is written: `POST /x: MaxBody(0) is not a limit: it must be a positive number of bytes`, `GET /y: BodyTimeout(0s) is not a limit: it must be a positive duration`.

### Discriminator method

A struct with the method `Discriminator() string`, on the value receiver, is a **tagged union**: a JSON value of several kinds, as a WebSocket protocol's frames are ([ADR 0083](../adr/0083-a-json-value-of-several-kinds-is-a-tagged-union-of-opt-variants.md)). Each field is an `Opt` of a struct, one variant, whose tag is the field's wire name, and the method returns the member that carries the tag. A value has exactly one variant set; on the wire it is that variant's object with the tag as a member, `{"type":"join","room":7}`, written first and read wherever it sits. It may be an Inbox's or a Socket's message, a Topics' payload, a JSON `Body`, a response or a field of any of them.

<!-- compiles: decls -->
```go
type Join struct{ Room int64 }
type Say struct{ Text string }

type ClientFrame struct {
	Join bites.Opt[Join]
	Say  bites.Opt[Say]
}

func (ClientFrame) Discriminator() string { return "type" }

func handle(f ClientFrame) string {
	if j, ok := f.Join.Get(); ok {
		return fmt.Sprint("join ", j.Room)
	}
	s, _ := f.Say.Get()
	return "say " + s.Text
}
```

A tag that names no variant is a mistake at the discriminator (`type: expected one of: join, say`, rule `values`), a missing one is `type: required`, and a variant's fields are located as in any object. Encoding a value with no variant set, or two, is an error (`Socket.Send` returns it) and writes nothing. The API document makes the type `oneOf` its variants with `discriminator: {propertyName: "type"}`, each variant inline with the tag as a required `const` member and its tag as `title`. Refused at Registration, each naming the field:

| Mistake | Message |
|---|---|
| `Discriminator` on `*T` | `T declares Discriminator on *T, but the codec holds a T: declare it on the value receiver, func (T) Discriminator() string` |
| it returns `""` | `T.Discriminator returns "": return the name of the member that says which variant a value is, such as "type"` |
| fewer than two variants | `T is a union of 1 variants: a union has at least two, each an Opt field of a struct` |
| a field that is not an `Opt` of a struct | `plainVariantFrame.Say: a field of the union plainVariantFrame is string, but each is an Opt of a struct, the variant whose tag is "say"` |
| a variant with a member named as the discriminator | `typedVariant.Type: the variant typedVariant has a member "type", which is the discriminator of clashingFrame: rename the member, or return another name from Discriminator` |
| a variant that writes or reads its own JSON, is a union, or has `omitempty` or `omitzero` | `the variant V writes or reads itself, but a variant is an object the union writes with its discriminator: ...` and the like |

A union decode costs no allocation of its own. Decision: [ADR 0083](../adr/0083-a-json-value-of-several-kinds-is-a-tagged-union-of-opt-variants.md).

### A variant only the server sends

A variant field of a tagged union with `validate:"readonly"` is a variant only the server carries:

```go
type ServerFrame struct {
	Said bites.Opt[Said]
	Ref  bites.Opt[Ref] `validate:"readonly"`
}
```

The case is a family's reference: a message too large for its broker is published as a variant (`Ref`) that the `Resolve` of [`realtime.TopicsOptions`](./realtime.md#realtimetopicsoptions) turns back into the message on each instance. A server-only variant is left out of the API document (the `oneOf` of every direction), a client that sends its tag is told `expected one of:` the others, `Socket.Send` of a value that holds it returns an error naming the union, the tag and the field and sends nothing (`the union ServerFrame has its server-only variant ref (field Ref) set, which is never sent to a client`), a [`realtime.Topics`](./realtime.md#realtimetopics) does not send it to its Sockets or readers (it logs a Warn naming the topic and the variant, and its `Listen` functions still get it), and an HTTP answer that holds it is a 500 with the reason logged. A Topics' payload codec writes and reads it as any variant, so it crosses the broker. With no `readonly` variant every variant is the clients'. Allocations: none per request. Refused at Registration, each naming the union: every variant `readonly` (`allServerOnlyFrame marks every variant readonly (Join, Ref), so no client could be sent or send any: leave at least one without it`), a variant field with another tag, and a union that still has the old `ServerOnly` method, with the fields to mark.

Decision: [ADR 0083](../adr/0083-a-json-value-of-several-kinds-is-a-tagged-union-of-opt-variants.md).

### `AcceptUnknownMembers`

```go
func AcceptUnknownMembers() RouteOption
```

AcceptUnknownMembers lets a JSON or XML body, a `Form` body or a WebSocket message carry members its type does not have. By default each is a 400 naming it, or a malformed message. The unknown member is ignored. It is [refused](./app.md#routerdefaults) on a route that decodes no members.

Decision: [ADR 0015](../adr/0015-json-is-our-own-codec-on-jsontext.md).

### `RejectUnknownQueryKeys`

```go
func RejectUnknownQueryKeys() RouteOption
```

RejectUnknownQueryKeys makes a request to this route a 400 when its query holds a key no query field names. That is what every route does unless [`Options.AcceptUnknownQueryKeys`](./app.md#options) is set, so this option is for a route or a group inside an app that accepts them; a key ignored would let a misspelled filter (`?knid=government`) return every row and look like one that worked. The error is located `query.<key>` with the sentence `unknown query parameter` followed by what the route accepts, is listed with the other errors, and appears once however many times the key is repeated; only the key, cut to 64 bytes, is echoed, never the value. The rest of the message names the nearest declared key when one is near (`; did you mean "user_access_id"?` for `userAccessId`, `user-access-id` or a one-letter slip; `knid` names `kind`) and then lists the declared keys, the first eight and `, and N more` (`; this route takes user_access_id, limit`), or says `; this route takes no query parameters` for a route with no query field; the whole entry is `{"location":"query.account_id","message":"unknown query parameter; this route takes user_access_id, limit"}`. The names are the route's own, and its `Use` middleware has already run, so a client that sign-in refuses never reads them. The hint is built on the error path only. A broken percent-encoding in a key is a 400 at `query`. A route with no query field takes no query at all. Header and cookie names are not checked. The check costs no allocation on a request that passes.

Decision: [ADR 0042](../adr/0042-text-values-are-decoded-by-type.md).

### `AcceptUnknownQueryKeys`

```go
func AcceptUnknownQueryKeys() RouteOption
```

AcceptUnknownQueryKeys lets this route ignore query keys no query field names, where every route otherwise answers a 400 for one. It is for the route that must tolerate tracking or cache-busting parameters it did not ask for; [`Options.AcceptUnknownQueryKeys`](./app.md#options) does the same for every route. Either of the two given to a Static route is [refused](./app.md#routerdefaults), since it reads no query.

### `MaxBody`

```go
func MaxBody(n int64) RouteOption
```

MaxBody sets the most bytes of request body this route reads; over it is a 413, before `100 Continue` when the `Content-Length` says so, and when the `n+1`th byte arrives for a chunked body. It must be positive. The default is `Limits.MaxBody`, 1 MiB. It is required for an Upload or a BodyReader route, and for a multipart Form whose most cannot be derived from its types ([`Form`](#a-multipart-form)); a multipart Form that can be derived from is given the sum of its files' `maxsize`, its text and its parts' framing when no `MaxBody` is given, and a smaller one is refused. It is [refused](./app.md#routerdefaults) on a route that reads no body.

Decision: [ADR 0024](../adr/0024-limits-are-on-by-default.md).

### `BodyTimeout`

```go
func BodyTimeout(d time.Duration) RouteOption
```

BodyTimeout sets how long this route waits for its whole body; over it is a 408 and the connection is closed. It must be positive. The default is `Limits.BodyTimeout`, 30 s, unless `MaxBody` makes `max(30 s, MaxBody / 128 KiB/s)` longer: that is the default of every route with a request body, an Upload and a BodyReader included, so a route with `MaxBody(8 MiB)` waits 64 s. The start-up log names a route whose timeout was derived. It is [refused](./app.md#routerdefaults) on a route that reads no body.

### `Decompress`

```go
func Decompress(decoders ...Decoder) RouteOption
```

Decompress makes this route decode a request body that arrives with `Content-Encoding`, with the [`Decoder`](./app.md#decoder)s it lists, or gzip alone when it lists none. The decoded body is what the handler's `Body` field reads, and its size is counted against [`MaxBody`](#maxbody), never the compressed size: a body that expands past the limit is a 413 at the limit (`the body is over the 1024 bytes this route reads once decoded from gzip`), whatever its ratio. Several codings (`Content-Encoding: gzip, br`) are undone last first; `identity` is skipped; a coding is matched without regard to case.

A body sent in a coding the route does not list is a 415 that names the codings it accepts, with them in `Accept-Encoding` (`this route does not decode Content-Encoding: br; it accepts gzip, or an uncompressed body`), and a body that is not valid in its coding is a 400 (`the body is not valid gzip`). Without `Decompress`, [`Options.Decompression`](./app.md#options), a request with a `Content-Encoding` other than `identity` is a 415 that says so (`this route does not decode a body sent with Content-Encoding: gzip; send it uncompressed`): compressed bytes are never handed to a JSON decoder. The innermost option wins.

It covers a JSON, `Raw` and `[]byte` Body and a urlencoded `Form`, and is [refused](./app.md#routerdefaults) on a route with no `Body` or `Form`. A multipart `Form`, `Upload` or `BodyReader` is a stream the framework does not decode, and `Decompress` on its route is refused at Registration (`a compressed multipart Form, Upload or BodyReader body is not supported`) (an app-wide `Options.Decompression` leaves such a route alone). A nil Decoder, a `Coding` that is not a lowercase token (or is `identity` or `*`) and a coding listed twice are refused naming the option. It costs nothing for a request without `Content-Encoding`: one scan of the head's headers for the name; a compressed request allocates its decoded body, which is the heap's and not pooled.

Decision: [ADR 0044](../adr/0044-the-body-type-decides-how-a-body-is-read.md).

### `MaxParts`

```go
func MaxParts(n int) RouteOption
```

MaxParts sets the most parts one upload on this route may have; more is a 413. The default is 128. `n` must be positive. It is [refused](./app.md#routerdefaults) on a route with no `Upload` and no multipart `Form`.

### `MaxInFlight`

```go
func MaxInFlight(n int) RouteOption
```

MaxInFlight bounds the uploads of this route running at once. The counter is checked after the head and before `100 Continue`, and a request over it is answered 503 with `code: "upload_busy"`, `Retry-After` from `Limits.UploadRetryAfter` (5 s by default, rounded up to whole seconds), and the connection closed, so the client never sends the body. `n` must be positive. There is no default, because one would turn away legitimate traffic; the start-up log says `unlimited` for an Upload or BodyReader route without it. It is [refused](./app.md#routerdefaults) on a route whose Body is not an `Upload`, a `BodyReader` or a multipart `Form`.
