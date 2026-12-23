# Requests

**Declare an Input struct whose field tags say where each value comes from, and its types say how it is decoded and whether it may be missing.**

**Reference:** [Input types](../reference/input.md) · **Design:** [Request input](../design/request-input.md)

## One Input with every source

A field is read from the path, the query, a header or a cookie by its tag. A field named `Body` or `Form` is the request body.

| Tag | Reads |
|---|---|
| `path:"id"` | a path segment |
| `query:"page"` | a query parameter |
| `header:"X-Token"` | a request header |
| `cookie:"session"` | a cookie |

The tag is the name the client sends, written exactly as the client writes it. Nothing is worked out from the Go name of a tagged field. The running example of this page reads an order:

<!-- compiles: decls -->
```go
type Line struct {
	SKU string
	Qty int
}

type PlaceOrder struct {
	ShopID         int64               `path:"shop_id"`
	Express        bites.Opt[bool]     `query:"express"`
	Coupon         bites.Opt[[]string] `query:"coupon"`
	IdempotencyKey string              `header:"Idempotency-Key"`
	Session        bites.Opt[string]   `cookie:"session"`
	Body           struct {
		Customer string
		Lines    []Line
		Note     bites.Null[string]
	}
}

type Receipt struct {
	Shop    int64
	Express bool
	Lines   int
}

func placeOrder(ctx context.Context, in PlaceOrder) (bites.Created[Receipt], error) {
	r := Receipt{Shop: in.ShopID, Express: in.Express.Or(false), Lines: len(in.Body.Lines)}
	return bites.Created[Receipt]{Body: r, Location: "/orders/1"}, nil
}
```

<!-- compiles: body -->
```go
app.Public().Post("/shops/{shop_id}/orders", placeOrder)
```

Routes that share fields embed them. A struct of tagged fields, embedded in an Input, gives the Input those fields. Twenty routes of a shop declare its path once and each reads `in.ShopID`:

<!-- compiles: decls -->
```go
type shopPath struct {
	ShopID int64 `path:"shop_id"`
}

type RenameShop struct {
	shopPath
	Body struct{ Name string }
}
```

- The embedded struct may be unexported. A mistake in its fields is located as if they were the Input's own (`path.shop_id`).
- A struct of tagged fields may be a filter or a page: `struct{ Filter; Paging }` reads the fields of both under their own tags.
- An embedded struct that has no tagged field is a value a Provider gives (`struct{ User }`).
- Embed by value. An embedded pointer is refused.
- Two fields with one wire name in one place are refused at Registration, embedded or not ([Source tags](../reference/input.md#source-tags)).

An Input that still has a `Path`, `Query`, `Header` or `Cookie` section is refused at Registration. The message gives the tags to write.

## Reading an Input

Three things say what a field is: its tag, its Go type and its wrapper.

| To know | Said by | Example |
|---|---|---|
| where it comes from and the name the client uses | the field's source tag, exactly as written; a field named `Body` or `Form` is the body; an untagged field of any other name is a provided type | `query:"shop_id"` is `?shop_id=`, `header:"Idempotency-Key"` is that header |
| the name of a member of a body | a `json` tag in a JSON `Body`, a `form` tag in a `Form`; else the app's [naming policy](#wire-names), snake_case by default | `CreatedAt` in a Body is `created_at` |
| the type of the value | the field's Go type, or the type under a named type | `type RoomName string` is a string, `[]Line` is a list of objects |
| whether it may be missing | the wrapper, or a `default` tag | a plain field is required, `Opt[T]` may be absent, `Null[T]` may be `null` but must be sent, `Opt[Null[T]]` may be either |
| a rule beyond the type | a tag of the field | `validate:"min=1,max=200"`, `validate:"oneof=a b"`, `pattern:"..."` ([Validation](./validation.md)) |

Every tag key on an Input field is read or refused, so a habit from another framework stops at Registration instead of being ignored.

- A field takes `path`, `query`, `header`, `cookie` and the rule tags `validate`, `pattern`, `default` and `example`.
- These panic, naming the field and what to write instead: `binding:"required"`, `minLength:"3"`, `required:"true"`, a misspelt `querry` (which names `query` as the nearest), the rest of the list in [Validation](./validation.md#coming-from-fiber-or-gin), a `json` tag on a field of the Input (it names a member of a Body) and two source tags on one field.
- Tags for other readers (`json` in a Body, `db`, `gorm`) are left alone inside a Body.

Read that way, the running example accepts:

| Field | The client sends | Required |
|---|---|---|
| `ShopID int64` with `path:"shop_id"` | the `{shop_id}` segment, an integer: `/shops/7/orders` | yes, as every path parameter |
| `Express Opt[bool]` with `query:"express"` | `?express=true` | no |
| `Coupon Opt[[]string]` with `query:"coupon"` | `?coupon=a&coupon=b` | no |
| `IdempotencyKey string` with `header:"Idempotency-Key"` | `Idempotency-Key: k1` | yes |
| `Session Opt[string]` with `cookie:"session"` | `Cookie: session=abc` | no |
| `Body.Customer string` | `"customer": "Ada"` | yes |
| `Body.Lines []Line` | `"lines": [{"sku": "A1", "qty": 2}]` | yes; `[]` counts as sent |
| `Body.Note Null[string]` | `"note": "leave it at the door"` or `"note": null` | yes; leaving it out is a 400 `required` at `body.note` |

So the smallest body `placeOrder` accepts is:

```json
{"customer": "Ada", "lines": [{"sku": "A1", "qty": 2}], "note": null}
```

A value converts back to a plain Go value where you need one: `string(in.Body.Name)` for a named string type, `in.Express.Or(false)` for an `Opt`. A type of your own, such as `type CustomerName string` with its own `UnmarshalText`, can be taken by your service as it is, and nothing converts.

A field's description is its doc comment, which the API document reads ([descriptions](./openapi.md)). The [API document](./openapi.md) lists every field with its wire name, type, whether it is required and its bounds. It is the quickest way to see an Input whole.

## Reading a path parameter

A field tagged `path:"name"` is filled from the `{name}` of the pattern. The pattern above says `{shop_id}`, so the field is `ShopID int64` with `path:"shop_id"`.

- The pattern needs a field for every wildcard and a wildcard for every field. A mismatch is refused at Registration.
- A segment that does not decode is a 400 at `path.shop_id`.

See [Routing](./routing.md#matching-a-wildcard-to-a-field).

## Reading a query parameter

A field tagged `query:"name"` is read from the query string by that name. A key the Input does not name is a 400, unless you ask for it to be ignored.

- A repeated key fills a list: `?coupon=a&coupon=b` gives `Coupon` two values.
- A comma is not a separator, because values contain commas.
- An API that already sends `?stage=won,lost` tags the field `query:"stage,comma"` ([a list sent as one value](#a-list-sent-as-one-comma-separated-value)).
- `?filter[name]=x&filter[age]=3` is a [map](#a-map-in-the-query).

An ignored key hides a misspelled filter. `?knid=government` against a `Kind` field would return every row, and the answer would look exactly like a filter that worked. So an unknown key is a 400 by default.

Each such key is a 400 located `query.knid`, with the sentence `unknown query parameter` and what the route takes: `; did you mean "kind"?; this route takes kind, page, tags`. The nearest declared key comes first when one is close, then the declared keys. A route with no query field takes no query at all.

| To ignore unknown keys | Use |
|---|---|
| one route | [`AcceptUnknownQueryKeys()`](../reference/input.md#acceptunknownquerykeys) |
| the whole app | [`Options.AcceptUnknownQueryKeys`](../reference/app.md#options) |
| refuse again on one route | [`RejectUnknownQueryKeys()`](../reference/input.md#rejectunknownquerykeys) |

An API that clients reach through a link shortener or an analytics tag may need `AcceptUnknownQueryKeys`, because those add parameters to URLs the API did not ask for. The start-up log shows `unknown_query_keys` as `ignored` when the app accepts them.

## Reading a header or a cookie

A field tagged `header:"X-Token"` or `cookie:"session"` is read like a query value, by the name in the tag.

- A header's name is written as the client writes it, `header:"Idempotency-Key"` or `header:"If-None-Match"`. It is matched without regard to case, so `header:"X-API-Key"` reads the `X-Api-Key` a client sends.
- A name that is not a header name (letters, digits and `-`) is refused.
- An error in a header is located by the name as the tag writes it, `header.X-Api-Key`.
- A cookie is named by its tag. A name with a space, `=`, `&` or `;` is refused.
- A repeated header for a field that is not a list is a 400.
- A header list is its lines joined with commas, so `X-Tags: a, b` and two `X-Tags` lines both give `a`, `b`. Empty elements are ignored. Do not tag it `,comma`.
- A cookie name sent twice takes the first value, as a browser sends it when one cookie is set on `/` and another on `/app`.

## Reading the request itself

A field of type `bites.Request` is the read-only request view. It needs no tag and no Provider.

<!-- compiles: decls -->
```go
func whoAmI(ctx context.Context, in struct{ Request bites.Request }) (bites.Text, error) {
	return bites.Text{Body: in.Request.ClientAddr().String()}, nil
}
```

Use it for what has no field of its own, such as the client's address. Read a header or a cookie through a tagged field, which is checked and documented. See [`Request`](../reference/middleware.md#request).

## Text values are decoded by type

A path, query, header or cookie field, and a member of a `Form`, may be a string, a bool, an integer, a float, a `time.Time`, a `uuid.UUID`, a `bites.ULID`, a `Date`, a `TextUnmarshaler`, or a slice of one of these. Anything else, such as a nested struct, a map or a `time.Duration`, is refused at Registration. A query field may also be [a map](#a-map-in-the-query).

For a duration, take an `int` named for its unit (`TimeoutSeconds int`) and convert it in the handler.

| Type | Accepts |
|---|---|
| `bool` | `true`, `false`, `1`, `0` |
| integers, floats | a number; an empty value is a 400, not zero |
| `time.Time` | RFC 3339 with an offset (`2026-01-01T10:00:00+07:00`); a date alone is a 400 |
| `uuid.UUID` | the standard library's `uuid` package, Go 1.27, imported as `"uuid"`; it accepts what that package parses and is always written hyphenated |
| `bites.ULID` | 26 characters of Crockford base32 in either case, stated as `format: ulid` with its pattern; a UUID, an `I`, `L`, `O` or `U`, or a first character above `7` is a 400 saying `expected a ULID` |
| `bites.Date` | a calendar date, `YYYY-MM-DD`, stated as `format: date`; a timestamp or a day that does not exist is a 400 |
| an enum | a string or an integer with the rule tag `validate:"oneof=won lost open"`; anything not listed is a 400 |
| `encoding.TextUnmarshaler` | what its `UnmarshalText` accepts; the client never sees its error text |
| a slice | the repeated key, one element each |
| a slice tagged `,comma` | one value split at commas, in a query field: `query:"stage,comma"` reads `?stage=won,lost` |

A repeated key for a field that is not a slice is a 400, never first-wins or last-wins. That closes parameter pollution. The rule tags of [Validation](./validation.md) are checked in any of these places.

### `uuid.UUID`

`uuid.UUID` means the standard library's. Go 1.27 has a `uuid` package of its own, and the framework knows that type and no other: `import "uuid"`, then `ID uuid.UUID` tagged `path:"id"`, a query field or a Body member.

A uuid type from a module, such as `github.com/google/uuid`'s, is a `TextUnmarshaler` like any other. It decodes, but it answers `expected a valid value of type uuid.UUID`, naming the Go type but not a format, and the API document calls it a plain string.

Tell the app what it is once, with [`TextFormat`](../reference/app.md#textformat). It then gets the sentence `expected a UUID` and `format: uuid` everywhere, in requests and in responses:

<!-- compiles: decls(uuid) -->
```go
import guuid "github.com/google/uuid"

func newApp() *bites.App {
	return bites.New(bites.Options{Types: []bites.TypeInfo{bites.TextFormat[guuid.UUID]("uuid")}})
}
```

`*T` needs `UnmarshalText` and `T` needs `MarshalText`, or `New` panics naming the line. A registered type costs the two allocations any `TextUnmarshaler` costs in a text field.

Until you register it, the app names each such type once in its start-up log, at Info. The line gives the first field that has it and the option written out: `bites: a uuid type is read as text with no format: ... give the app bites.TextFormat[uuid.UUID]("uuid") ...`. It applies to a type named `UUID` in a package whose path holds `uuid`, read by a path, query, header, cookie or Form field.

### `bites.Date`

A due date, a birthday or a billing day has no time of day and no zone, so it is not a `time.Time`. `Date` reads and writes `YYYY-MM-DD`, is stated as `format: date`, and costs no allocation. It refuses a timestamp or `2026-02-30` with the fixed sentence `expected a date as YYYY-MM-DD`.

`Date` has no `Time` method, because a date has no instant and midnight UTC is a different day from midnight in Jakarta. Write the zone where you need it, `d.In(loc)`, or build a date from a time with `bites.DateOf(t)`. See [`Date`](../reference/input.md#date).

## A list sent as one comma-separated value

A slice field whose tag ends in `,comma` reads `?stage=won,lost` as a list of two. Use it for an API whose clients already send lists that way.

The option is on a query field, as `query:"stage,comma"`. A query slice without it is filled from repeated keys. A header slice needs no option: it is always a comma list. The handler uses it as a slice:

<!-- compiles: decls -->
```go
type Stage string

type ListDeals struct {
	Stage []Stage            `query:"stage,comma" validate:"min=1,max=3,dive,oneof=won lost open"`
	Ids   bites.Opt[[]int64] `query:"ids,comma"`
}
```

Each element is decoded by its type with the rules after `dive`.

- `?stage=won,bogus` is a 400 at `query.stage[1]` with `expected one of: won, lost, open`.
- `?stage=` is an empty list.
- An empty element (`won,,lost`) is decoded as the empty string and refused by a type that does not accept it.
- `?stage=won&stage=lost` is a 400 `sent more than once`: one wire form per field.
- The API document says `type: array`, `style: form`, `explode: false`.

An element cannot contain a comma, because nothing escapes it. If a value can, keep the repeated-key slice.

- `,comma` is refused in `header`, `path` and `cookie` fields, a `Form` and a JSON body (where a list is an array), on a field that is not a slice, and as an option other than the one it is.
- A header slice reads `X-Ids: 1, 2, 3` as three values with no option, trimming the spaces.
- To bound the count, put `min` and `max` in the field's `validate` tag.
- A `CommaSeparated` method, as earlier versions wrote it, does nothing on a query or header field. Write the tag.

## A map in the query

A `map[string]V` in a query field reads the `deepObject` style, for an API that filters by fields the client chooses. The key goes in brackets after the field's query name, and the handler ranges over the map:

<!-- compiles: decls -->
```go
// FilterKey allows the keys name, status and owner, and decodes itself to say so.
type FilterKey string

func (k *FilterKey) UnmarshalText(b []byte) error {
	switch s := string(b); s {
	case "name", "status", "owner":
		*k = FilterKey(s)
		return nil
	}
	return errors.New("not a filter")
}

type ListAccounts struct {
	Filter bites.Opt[map[FilterKey]string] `query:"filter"`
	Facet  map[string]int                  `query:"facet"`
}
```

`?filter[name]=acme&filter[status]=open&facet[size]=3` fills both.

- A key type that decodes itself decides the keys that are allowed. `filter[nmae]=x` is a 400 at `query.filter[nmae]` saying `expected a valid value of type main.FilterKey`. A plain `string` key accepts any key.
- A map's keys have no rule tag.
- The value is decoded by its own type with its own rules. A bad one is located at its member, `query.facet[size]`.
- `%5B` and `%5D` are the same brackets, as a browser form and `axios` send them.
- The API document says `style: deepObject`, `explode: true` and an object whose `additionalProperties` is the value's schema.

The map is held to a bound. Without one it takes at most `Limits.MaxFields` members (**100**), counted before the map is made. Over it is one 400 at `query.filter`. To set your own number, put `min` and `max` in the field's `validate` tag, `validate:"max=10"`, which counts the members. A map nobody sent is a 400 `required` unless it is an `Opt`, and it has no default.

A mistake in the brackets is a 400 that says what to send, never an ignored key:

- `filter=x`, `filter[`, `filter[]` and `filter[a]b` answer `expected the form filter[key]`.
- `filter[a][b]` answers `nested keys are not supported`.
- A member sent twice is a 400 `sent more than once`.
- A key cannot contain `[` or `]`, because nothing escapes them.

A map is refused in `path`, `header` and `cookie` fields and a `Form`. Its value cannot be a list, an `Opt` or a struct. For keys you know in advance, each with its own type, write fields and tag them `query:"filter[name]"`.

A map costs **4** allocations a request, **6** from the ninth member. A route without one costs what it did.

## Marking a field optional, nullable or both

A plain field is required. `Opt[T]` may be absent. `Null[T]` may be `null`. A pointer in an Input is refused at Registration, because it cannot say whether `nil` meant absent or null.

- [`Opt[T]`](../reference/input.md#opt): `in.Express.Or(false)` reads it with a default, `Get()` says whether it was sent, and the zero value is absent. [`Some`](../reference/input.md#some) makes a present one.
- [`Null[T]`](../reference/input.md#null): a body field sent as `null`. The zero value is null. [`NonNull`](../reference/input.md#nonnull) makes one with a value. In a text field `Null` is refused, because text has no null.
- `Opt[Null[T]]` is the PATCH field: absent leaves the stored value, `null` clears it, a value sets it.

**A service that speaks `*T`:** the Input field stays an `Opt` or a `Null`. Convert at the call.

| Type | To `*T` | From `*T` |
|---|---|---|
| `Opt[T]` | `in.Express.Ptr()`, nil when absent | [`bites.OptOf(p)`](../reference/input.md#optof) |
| `Null[T]` | `in.Nickname.Ptr()`, nil when null | [`bites.NullOf(p)`](../reference/input.md#nullof) |

Both directions copy. For an `Opt[Null[T]]`, `bites.Some(bites.NullOf(p))` makes a nil `p` clear the value. Leave the `Opt` zero when a nil means leave it alone.

A list is required too, so a request without `?coupon=` is a 400 unless the field is `Opt[[]string]`. A `json:",omitempty"` tag does not make a request field optional. Only `Opt` does.

### Defaults

A field with a default is optional for the client and present for the handler. Say the default in a `default` tag, in the text a client would send, and keep the field a plain type.

With `Limit int` tagged `query:"limit" default:"50" validate:"min=1,max=100"`:

- `in.Limit` is 50 when the request omits it. There is no `Or(50)` to disagree with the document.
- The API document gives the parameter `default: 50`.
- Registration holds the default to the field's own rules, so `default:"500"` is refused before the first request.

A default works on a query, header or cookie field and a member of a `Form`. A path parameter, an `Opt`, a list, a map, a file and a JSON body member have none (see [Rule tags](../reference/input.md#rule-tags)). A `Defaults` method is not read: write the tag. [`bites vet`](../reference/tools.md#bites-vet) reports one. Use `Opt` instead when the handler acts on the absence itself.

## Wire names

One naming policy turns the Go names of body members into the names a client sends. The default is snake_case: `PageSize` is `page_size`, `ItemID` is `item_id`, `HTTPStatus` is `http_status`.

- It names the members of a JSON `Body` and of a `Form` that carry no `json` or `form` tag. Error locations use the same names.
- A field tagged `path`, `query`, `header` or `cookie` is not renamed by it. Its tag is the wire name.

Choose another policy once, for the whole app, with [`Options.Naming`](../reference/app.md#options):

<!-- compiles: body -->
```go
camel := bites.New(bites.Options{Naming: bites.CamelCase}) // ItemID is itemId, PageSize is pageSize
camel.Public().Post("/shops/{shopId}/orders", placeOrder)
```

[`SnakeCase`](../reference/app.md#snakecase) is the default and [`CamelCase`](../reference/app.md#camelcase) the other built in.

- A body type that already has `json` tags keeps them. A tag wins over the policy. A member of a `Form` is named by `form:"name"` in the same way.
- Two fields that produce one wire name in one place are refused at Registration.
- A name no rule produces (`$top`, `page[size]`) is written in the tag, `query:"$top"`, since a tag is exact.
- One app has one policy. An API whose v1 is camelCase and v2 snake_case is two apps.

## Seeing the names a client sends

Print the table with [`app.WriteWireTable`](../reference/app.md#appwritewiretable) when a name that matters appears nowhere in the source. With a policy such as `CamelCase`, nobody writes `orgUnitId` in Go, so a review cannot grep for it.

The method writes one block a route. Each block has a row for:

- each path, query, header and cookie field, named by its tag;
- each body field, with nested ones as `shipTo.city` and lists as `lines[].sku`;
- each success response.

<!-- compiles: body -->
```go
if err := app.WriteWireTable(os.Stdout); err != nil {
	log.Fatal(err)
}
```

Call it from a test or a small `main` that builds the app, and keep the output in a golden file. A rename of a field then shows in a diff as a changed wire name, which is what a client breaks on.

The table is read from the plans Registration built, with the app's own policy. It is right for a policy only the application defines, and never out of step with the decoder. The [API document](./openapi.md) says the same names too, but only for a route that is documented and in the shape of a schema.

## Reading a JSON body

A struct, slice or map `Body` is read as JSON when the request is `application/json` or any `*+json` type. A mistake is a 400 that names the body location, and all of them are listed together ([Errors](./errors.md)).

```http
POST /shops/x/orders?express=maybe HTTP/1.1
Content-Type: application/json

{"customer":"Ada","lines":[{"sku":"a","qty":1},{"sku":"b","qty":"two"}],"note":5}

HTTP/1.1 400 Bad Request
Content-Type: application/problem+json

{"title":"Bad Request","status":400,"detail":"path.shop_id: expected an integer (and 4 more)","errors":[{"location":"path.shop_id","message":"expected an integer","rule":"type"},{"location":"query.express","message":"expected true or false","rule":"type"},{"location":"header.Idempotency-Key","message":"required","rule":"required"},{"location":"body.lines[1].qty","message":"expected an integer","rule":"type"},{"location":"body.note","message":"expected a string","rule":"type"}]}
```

Three more answers:

- A JSON body whose `charset` is not UTF-8 is a 415.
- **A body whose `Content-Type` the route does not accept is a 415**, including a JSON body sent with none. It is the one input mistake that is not a 400, because the media type is wrong and not the content.
- **An empty JSON body is a 400 `required` at `body`.** A `[]byte` body may be empty, and so may a body typed `bites.Opt[T]` (below).
- **A member the Body type does not have is a 400 `unknown field` at `body.<name>`.** A misspelt field is a lost write if it is dropped silently. Opt out per route or group with [`AcceptUnknownMembers`](../reference/input.md#acceptunknownmembers). Query keys have a rule of their own ([Reading a query parameter](#reading-a-query-parameter)).

<!-- compiles: body -->
```go
app.Public().Post("/shops/{shop_id}/orders", placeOrder, bites.AcceptUnknownMembers())
```

### A type that writes its own JSON

A field whose type has its own `MarshalJSON` or `UnmarshalJSON`, such as pgx's `pgtype.Timestamptz` or a decimal, is read and written by those methods. The API document cannot look inside a method and would call the field `{}`, which a generated client turns into `unknown`.

So Registration refuses it, naming the route and the field, until the app declares the shape once with [`JSONSchemaOf`](../reference/app.md#jsonschemaof):

<!-- compiles-with(schema): type Settings struct{}; func (Settings) MarshalJSON() ([]byte, error) { return nil, nil } -->
<!-- compiles: decls(schema) -->
```go
import "github.com/jackc/pgx/v5/pgtype"

func newApp() *bites.App {
	return bites.New(bites.Options{Types: []bites.TypeInfo{
		// Valid=false writes null, so a response says so; a request that may send null is a Null[T].
		bites.JSONSchemaOf[pgtype.Timestamptz](bites.JSONSchema{Type: "string", Format: "date-time", Nullable: true}),
		// Settings is a type of another package whose MarshalJSON writes any JSON.
		bites.JSONSchemaOf[Settings](bites.JSONSchema{Type: "any"}),
	}})
}
```

A type of your own states its schema where it is declared, and can name its members. A type that keeps every member a client sent (a document editor's node, a form builder's field) writes itself through `MarshalJSON`, and a registration far from it could say only `any`.

Give the type a method `func (T) JSONSchema() bites.JSONSchema`, read once at Registration on a zero value. Name the members the clients read. `Open` leaves the rest open, which the document says as `additionalProperties: true`:

<!-- compiles: decls -->
```go
type Node struct{ raw []byte } // keeps every member an editor sent

func (n Node) MarshalJSON() ([]byte, error) { return n.raw, nil }

func (n *Node) UnmarshalJSON(b []byte) error { n.raw = append(n.raw[:0], b...); return nil }

func (Node) JSONSchema() bites.JSONSchema {
	return bites.JSONSchema{
		Type: "object",
		Open: true,
		Properties: []bites.JSONProperty{
			{Name: "id", Schema: bites.JSONSchema{Type: "string"}, Required: true},
			{Name: "x", Schema: bites.JSONSchema{Type: "number"}},
		},
	}
}
```

A type is described one way. These are refused: a type with the method that is also given to `JSONSchemaOf`, one with a method that is not `func() bites.JSONSchema`, and one whose JSON is written from its fields.

- A `json.RawMessage` field is free-form by name and needs nothing. Write free-form JSON this way: a field of type `any` or another interface, `Opt[map[string]any]` among them, is refused at Registration.
- A type with only a text form is a string already. It takes [`TextFormat`](../reference/app.md#textformat) when it needs a format.
- A member that is "any JSON" accepts `null` as the bytes `null`.
- A member whose shape the document should state, though the app does not decode it, is a [`RawJSON[T]`](../reference/input.md#rawjson).

## A compressed request body

A body sent with `Content-Encoding: gzip` is refused with a 415 until the route says it decodes it. Large JSON (a pasted sheet, a bulk import) compresses about 14 to 1, which saves time on a slow uplink and room under `MaxBody`.

Give the route, a group or the app the codings it takes. The handler then reads the decoded body as if it had been sent plain:

<!-- compiles: decls -->
```go
func newPasteApp() *bites.App {
	app := bites.New()
	app.Public().Post("/sheets/{id}/paste", paste, bites.Decompress(), bites.MaxBody(8<<20)) // gzip alone
	return app
}

func paste(ctx context.Context, in struct{ Body struct{ Cells []string } }) (int, error) {
	return len(in.Body.Cells), nil
}
```

- [`MaxBody`](../reference/input.md#maxbody) counts the decoded size, never the compressed one. A small body that expands a thousandfold is a 413 at the limit.
- Give each list a `validate:"max=…"`. Under the limit, a few kilobytes on the wire can still hold hundreds of thousands of items. See [lists and maps](./validation.md#lists-and-maps).
- A coding the route does not list is a 415 that says which it accepts.
- A body that is not valid in its coding is a 400.
- `zstd.Decoder()` and `brotli.Decoder()` from the modules add `zstd` and `br`: `bites.Decompress(zstd.Decoder(), bites.GzipDecoder())`.
- [`Options.Decompression`](../reference/app.md#options) gives every route the same codings.
- A multipart `Form`, `Upload` or `BodyReader` body is a stream and is not decoded.

See [`Decompress`](../reference/input.md#decompress).

## A body that may be absent

`Body bites.Opt[T]` is a JSON body the client may leave out. `T` is a struct, slice or map.

- A request with no body leaves the `Opt` unset, and the handler asks `Get`.
- A request with a body is read as any JSON body. A required field inside is still required, and `{}` is a sent body, not an absent one.
- In the API document the body is not required.

<!-- compiles: decls -->
```go
type RestoreSpace struct {
	ID   int64 `path:"id"`
	Body bites.Opt[struct{ Name string }]
}

func restoreSpace(ctx context.Context, in RestoreSpace) (bites.NoContent, error) {
	if b, ok := in.Body.Get(); ok {
		_ = b.Name // the new name the client chose
	}
	return bites.NoContent{}, nil
}
```

An `Opt` of a scalar, of a `Raw`, a `Form` or an `Upload` is refused at Registration. An empty body is not read as `{}` for every route, because that would turn a client mistake into a write with defaults.

## Reading the raw bytes of a body

The type of `Body` decides how it is read.

| `Body` is | Accepts | Read as |
|---|---|---|
| a struct, slice or map | `application/json` or `*+json` | JSON |
| [`Raw[T]`](../reference/input.md#raw) | the same | JSON, and the exact bytes kept: `in.Body.Bytes()` |
| a struct with an `XMLName xml.Name` field | `application/xml`, `text/xml` or `*+xml`, in UTF-8 | XML: see [Reading an XML body](#reading-an-xml-body) |
| `[]byte` | any | the bytes as sent |
| [`Form`](../reference/input.md#form) (a field named `Form`, in place of `Body`) | `application/x-www-form-urlencoded`, or `multipart/form-data` when it holds a file | form fields and files |
| [`Upload`](../reference/input.md#upload) | `multipart/form-data` | parts, read by the handler |

`Raw[T]` is for webhooks. Stripe and GitHub sign the exact bytes, and re-encoding the decoded value does not reproduce them. Check [`Raw.Bytes`](../reference/input.md#rawbytes) against the signature.

The body is decoded before the handler runs, as every field is. An unsigned body that is not the type's JSON is a 400 before the handler can check the signature. A caller without the secret learns the body's shape from it, never more. A webhook that must check the signature before anything is decoded takes `Body []byte` and decodes it itself after the check.

The signature header is an `Opt`. A plain `string` header is required, so a request without it is a 400 naming the header before the handler runs, and the 401 a missing credential should get is never reached. With `Opt[string]` the absent header reaches the handler, which answers 401 for it and for a wrong one alike.

A credential the framework can read without the body (a Bearer token, an API key) belongs in an auth Provider instead, which answers 401 on its own ([security](./security.md)).

<!-- compiles: decls -->
```go
type Webhook struct {
	Signature bites.Opt[string] `header:"X-Signature"` // Opt: a request without it reaches the check below
	Body      bites.Raw[struct{ Event string }]
}

type Blob struct {
	Body []byte
}

type Hooks struct{ Secret []byte }

func (h Hooks) Receive(ctx context.Context, in Webhook) (bites.NoContent, error) {
	sig, _ := in.Signature.Get() // "" when the header is absent, which matches no MAC
	mac := hmac.New(sha256.New, h.Secret)
	mac.Write(in.Body.Bytes()) // exactly what the sender signed
	if !hmac.Equal([]byte(sig), []byte(hex.EncodeToString(mac.Sum(nil)))) {
		return bites.NoContent{}, bites.Unauthorized("bad signature")
	}
	return bites.NoContent{}, nil
}

func store(ctx context.Context, in Blob) (bites.Created[int], error) {
	return bites.Created[int]{Body: len(in.Body)}, nil
}
```

A form is read by the `Form` field (multipart when it holds a file) and a multipart body streamed by `Upload`. See [Forms and uploads](./forms-and-uploads.md).

## Reading an XML body

A Body struct with an `XMLName xml.Name` field is read as XML, and an answer whose body is one is written as XML. Use it for an integration that speaks XML (a carrier's webhook, a bank's API, a SOAP-like envelope). Everything else is JSON.

Every member has an `xml` tag naming the element as the integration's schema does:

| Tag | Reads |
|---|---|
| `xml:"Qty"` | the element `Qty` |
| `xml:"urn:shop Qty"` | the element with a namespace |
| `xml:"id,attr"` | an attribute with no prefix |
| `xml:",chardata"` | the element's text |
| `xml:"Tags>Tag"` | elements inside an element with no field of its own |

`Opt[T]` is a member that may be absent, and a slice is repeated elements. The `validate`, `pattern` and `example` tags and `Validate` work as for JSON.

<!-- compiles: decls -->
```go
type OrderLine struct {
	SKU string `xml:"SKU" validate:"min=1"`
	Qty int    `xml:"Qty" validate:"min=1"`
}

type PurchaseOrder struct {
	XMLName xml.Name          `xml:"urn:shop Order"`
	ID      string            `xml:"id,attr" validate:"min=1"`
	Note    bites.Opt[string] `xml:"Note"`
	Lines   []OrderLine       `xml:"Line" validate:"min=1"`
}

type CreatePurchase struct{ Body PurchaseOrder }

func createPurchase(ctx context.Context, in CreatePurchase) (bites.Created[PurchaseOrder], error) {
	return bites.Created[PurchaseOrder]{Location: "/orders/" + url.PathEscape(in.Body.ID), Body: in.Body}, nil
}
```

The answer is `application/xml; charset=utf-8`. A mistake is a 400 problem+json located with the XML names:

- `body.@id` for the attribute.
- `body.Line[1].SKU` for an element of the second line.
- `body.Qtty` with `unknown field` for an element the type does not have, unless the route has [`AcceptUnknownMembers`](../reference/input.md#acceptunknownmembers).
- `sent more than once` for a second `<Note>`.

Other refusals:

- A body in another media type, or in a charset other than UTF-8, is a 415.
- A `<!DOCTYPE`, nesting past **64** elements, or anything after the root element is a 400 at `body`.
- A namespace prefix that nothing declares is a 400 at `body`.
- A member with no `xml` tag, a name XML does not allow, `,omitempty` (use `Opt`), `,innerxml`, `,any`, a pointer, a map or `Null[T]` is refused at Registration with what to write.

`Raw[PurchaseOrder]` keeps the exact bytes for a signed webhook, as for JSON. Errors stay problem+json. There is no `Accept` negotiation: a route answers in one format. bites is not a SOAP server, so an envelope is a struct you write.

## Limits on the request

A request is bounded before your code sees it. All limits are on by default.

| Limit | Default | Answer |
|---|---|---|
| head | 8 KiB | 431 |
| body | 1 MiB | 413 |
| a slow body | | 408 |
| JSON nesting | 64 levels | 400 |

Change them for the app or a route. [`MaxBody`](../reference/input.md#maxbody) and [`BodyTimeout`](../reference/input.md#bodytimeout) are route options, and [`Options.Limits`](../reference/app.md#options) sets the app's. See [Limits and timeouts](./limits.md).

## Where to go next

- [Validation](./validation.md): rules a type cannot say.
- [Forms and uploads](./forms-and-uploads.md): the other two kinds of body.
- [Errors](./errors.md): the shape of the 400.
