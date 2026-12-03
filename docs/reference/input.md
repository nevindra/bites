# Input types

**The types a handler's Input is made of: presence types, constraint types, body types, uploads, and the options that bound a body.**

**Guide:** [requests](../guide/requests.md) · **Design:** [request input](../design/request-input.md)

A handler takes exactly one Input value: a struct whose fields named `Path`, `Query`, `Header`, `Cookie` and `Body` are its Sections, and whose other fields are filled by Providers ([providers](./providers.md)). No tag says where a value comes from: the Section it sits in does. A route with no input takes `struct{}`. Every field is a type that says what the request may hold, and a mistake in those types is a panic at Registration, not a failure of the first request ([ADR 0010](../adr/0010-one-input-struct-with-sections-by-field-name.md), [ADR 0007](../adr/0007-mistakes-are-refused-at-registration.md)).

<!-- compiles: decls -->

```go
type ListUsers struct {
	Query struct {
		Page  bites.Opt[bites.PositiveInt]
		Q     bites.Opt[bites.NonEmpty]
		Order bites.Opt[string]
	}
	Header struct{ XRequestID bites.Opt[string] }
}

type UserList struct{ Total int }

func listUsers(ctx context.Context, in ListUsers) (UserList, error) {
	page := in.Query.Page.Or(1)
	return UserList{Total: int(page)}, nil
}
```

## The Sections

The text Sections (`Path`, `Query`, `Header`, `Cookie`, and the urlencoded `Form`) decode each field by its type ([ADR 0042](../adr/0042-text-values-are-decoded-by-type.md)). A field may be a string, a bool (`true`, `false`, `1`, `0`), a signed or unsigned integer, a float, a `time.Time` (RFC 3339 with an offset, kept as sent), a `uuid.UUID` (the Go 1.27 standard library package `uuid`), a [`Date`](#date), any `encoding.TextUnmarshaler` (a type from another module is registered with [`WithTextFormat`](./app.md#withtextformat)), an enum, or a slice of one of these. A slice is filled from repeated keys (`?tag=a&tag=b`); a comma is not a separator, unless the field is a [`CommaSeparated`](#commaseparated-method) method. An enum is a named string type with a `Values() []T` method that Registration calls once; decoding refuses a value not listed.

- A plain field is required: a request without it is a 400 that says `required` at its location, unless its Section's [`Defaults`](#defaults-method) names it.
- A repeated key for a field that is not a slice is a 400 `sent more than once`; a key the type does not have is ignored in `Query` unless the route asks for it to be refused ([`RejectUnknownQueryKeys`](#rejectunknownquerykeys)).
- An empty value for a number (`?page=`) is a 400, not zero. A date with no time or offset is a 400 for a `time.Time`; a calendar date is a [`Date`](#date).
- In a `Query` a field may also be a map, `map[K]V` or `Opt[map[K]V]`, read as `?filter[name]=x&filter[age]=3` (the OpenAPI `deepObject` style, `explode: true`). `K` is a string type, decoded by its own rules, so a `Values` method lists the keys allowed (`query.filter[nmae]`, `expected one of: name, age`); `V` is any text type but an `Opt`, a `Null`, a list or a struct, and a bad value is located at `query.filter[age]`. `%5B` and `%5D` are the brackets. A member sent twice is a 400 `sent more than once`; `?filter=x`, `filter[`, `filter]`, `filter[]` and `filter[a]b` are a 400 `expected the form filter[key]` and `filter[a][b]` is `nested keys are not supported`, each at the key as sent. A map nobody sent is a 400 `required` unless it is an `Opt`, and it has no `Defaults` entry. It is bounded by its [`Members`](#members-method) method or, without one, by `Limits.MaxFields` (100), counted before the map is made, and a section has at most 4 of them. It costs 4 allocations, 6 from the ninth member. The API document says `style: deepObject`, `explode: true`, an object whose `additionalProperties` is `V`'s schema, `maxProperties`, and `propertyNames` when `K` lists its values. A map is refused in `Path`, `Header`, `Cookie` and a `Form` ([ADR 0042](../adr/0042-text-values-are-decoded-by-type.md)).
- A section has at most 64 fields and 8 lists. A list whose request fills it costs one allocation ([ADR 0003](../adr/0003-the-trade-budget.md)).
- A `TextUnmarshaler` error never reaches the client as written: the client gets `expected a valid value of type uuid.UUID` (the type, as Go spells it, worked out when the route is registered), or the sentence of the format when the type is registered with [`WithTextFormat`](./app.md#withtextformat).
- The built-in types cost no allocation; a `TextUnmarshaler` costs two ([ADR 0042](../adr/0042-text-values-are-decoded-by-type.md)).

A Section's struct may embed other structs by value, `Query struct{ Filter; Paging }`, and their fields are the Section's own, read under their own names; each embedded struct's `WireNames` names its own fields and its `Descriptions` describes them, and the Section's own method wins for a field both name or describe ([WireNames](#wirenames-method), [embedded sections](./openapi.md#descriptions-method)) ([embedded sections](./openapi.md#descriptions-method)). The optional methods of a Section's struct are `WireNames() map[string]string` (names no naming policy produces, checked against the fields), `Descriptions() map[string]string` ([openapi](./openapi.md#descriptions-method)), `Defaults() map[string]string` ([Defaults method](#defaults-method)), and, on the Input itself, `Validate() error` ([errors](./errors.md#invalid)).

An Input may embed a struct that holds only sections, so routes that share a section declare it once: with `type spacePath struct{ Path struct{ ID uuid.UUID } }`, the Input `struct{ spacePath; Body Rename }` reads `in.Path.ID` as if `Path` were its own field, and a mistake is still located at `path.id`. The embedded type may be unexported and may itself embed such structs. An embedded struct that holds no section is a field like any other, the value a Provider gives (`struct{ User; Query Page }` is filled by the Provider of `User`). One that holds sections and anything else, and a section given twice (by two embedded structs, or by one and the Input), are refused, since Go would read one and hide the other. Decision: [ADR 0010](../adr/0010-one-input-struct-with-sections-by-field-name.md).

What Registration refuses in an Input, each a row of the refusal table with the route label first and `registered at file.go:N` last:

| Mistake | Reason in the message |
|---|---|
| a `{id}` in the pattern and no `Path` section | `the pattern has {id}, but Empty has no Path section` |
| a `{id}` and no field for it | `the pattern has {id}, but PathNoField.Path has no field for it` |
| a `Path` field and no wildcard | `ExtraPath.Path.Org has no {org} in the pattern` |
| a `Body` on a GET, HEAD or DELETE route | `BodyOnGet.Body is a Body section, but a GET route has no request body` |
| a field that is not a Section and no Provider covers it | `WithAuth.Auth is not a section (Path, Query, Header, Cookie, Form or Body), and no Provider of string covers this route` |
| an Input that is not a struct | `the handler's input must be a struct whose fields are the sections Path, Query, Header, Cookie, Form and Body, not int` |
| an Input taken by pointer | `the handler takes *bites_test.GetUser, a pointer; an Input is taken by value, because a pointer cannot say whether nil meant absent or null (use Opt[T] or Null[T] for a field)` |
| a pointer field anywhere | `a pointer cannot say whether nil meant absent or null, use Opt[T] or Null[T]` |
| a `Null` in a text Section | `is a Null; text has no null, so the type would promise a state no request can produce: use Opt[T] for a value that may be missing` |
| a struct in a text Section | `is a struct; text holds one scalar, give it an UnmarshalText method or use a type of its own` |
| a map in `Path`, `Header`, `Cookie` or a `Form` | `MapPath.Path.ID is a map, which only a Query section reads, as ?id[key]=value; a Path holds one value for each name, so give each key its own field` |
| a map in a `Query` whose key is not a string | `the key of a map in a Query is a string, because it is the text a client writes in the brackets, and int is not: use map[string]string` |
| a map in a `Query` whose value is an `Opt`, a `Null`, a list or a struct | `a map value cannot be Opt[int], absence means nothing there`, `a map in a Query holds one value for each key, and []string is a slice; a key sent twice is a 400, so there is no list under a key` |
| a map in a `Query` with a `Defaults` entry, an `Items` method, or more than 4 in one Query | `is a map and has a default: a default would be one map shared by every request or a copy made for each, so a map has none`, `has an Items method, but Items bounds a list and ... is a map: a map's size is its Members method`, `a Query can hold at most 4 maps` |
| an `Opt` or a list in `Path` | `is an Opt, but a path parameter is always present` and `is a list, but a path parameter holds one value` |
| two fields with one wire name | `both have the wire name "page_size"` |
| an unexported field, in a text Section or anywhere in a JSON `Body` (not one tagged `json:"-"`) | `is unexported, so nothing can fill it` |
| an embedded struct that holds sections and another field | `MixedEmbedIn embeds mixedSections, which holds sections and also Me, which is not one: an embedded struct of an Input holds only sections (Path, Query, Header, Cookie, Body); give Me to MixedEmbedIn itself` |
| a section given by an embedded struct and by the Input, or by two embedded structs | `TwiceEmbedIn gets a Path section from both idPathSection and TwiceEmbedIn, and Go would read one and hide the other: keep one` |
| a `Validate` of the wrong type, with a pointer receiver, or on a Section | see [`Invalid`](./errors.md#invalid) |
| a tag another framework reads for a rule or a place (`validate` and `binding` unless the Input has a `Validate`, `path`, `query`, `header`, `cookie`, `form`, `uri`, `param`, `params`, `reqHeader`, `minLength`, `maxLength`, `minimum`, `maximum`, `exclusiveMinimum`, `exclusiveMaximum`, `multipleOf`, `minItems`, `maxItems`, `uniqueItems`, `minProperties`, `maxProperties`, `pattern`, `format`, `enum`, `required`, `default`), in a Section or anywhere in a JSON `Body` | `tagMinLength.Query.Q has a minLength tag, which bites does not read, so the bound would never be checked: a length is a Length method on the field's type` |
| a `json` tag that renames a field of a Path, Query, Header, Cookie or Form section | `tagJSONQuery.Query.PageSize has a json tag naming it "pageSize", but its wire name is "page_size": a json tag is read in a JSON Body only, so name it with a WireNames method` |
| a `Defaults` entry that names no field, is for a path parameter, an `Opt`, a list or a comma-separated list, is a value its type refuses, or sits on a JSON `Body`, and a `Defaults` or `WireNames` method on the Input instead of a section's own type | see [Defaults method](#defaults-method) |
| a `CommaSeparated` method that is not `func() bool`, returns false, or is on a type that is not a slice; a comma-separated list in `Path`, `Cookie`, a `Form` or a JSON `Body`, or of `Opt` or of a slice | see [CommaSeparated method](#commaseparated-method) |
| an enum whose `Values` returns nothing | `Values returned nothing, so no request could ever be valid` |
| a `Length` that is not a length, a `Range` whose max is below its min or on an integer type other than `int` and `int64` | see [Length method](#length-method) and [Range method](#range-method) |
| a `Range` of the whole of its type, a `Length` of `(0, math.MaxInt)` | `POST /x: WholeRangeBody.Body.N: bites_test.wholeRange.Range returns the whole of int64 and bounds nothing: drop the method`; `POST /x: WholeLengthBody.Body.S: bites_test.wholeLength.Length returns (0, math.MaxInt), which is the whole of a string and bounds nothing: drop the method` |
| a `Check` with a pointer receiver | see [Check method](#check-method) |
| an `Items` that is not a count, or on a type that is not a slice | see [Items method](#items-method) |
| a `Pattern` that is empty, does not compile, uses a construct outside the common subset of RE2 and ECMA-262, is on an enum or on a type that decodes itself, or is on a type that is not a string | see [Pattern method](#pattern-method) |
| a `Format` that returns an empty string, or on an integer or float type, or one that names a checked format on a type that is not a string, an enum or a type that decodes itself | see [Format method](#format-method) |
| a float `Range` with a NaN or infinite bound, whose `max` is below its `min`, that is the whole of its type, that is outside a `float32`'s range, or with the integer signature (and an integer `Range` with the float one) | see [Range method](#range-method) |
| an `ExclusiveMin` or `ExclusiveMax` on an integer type, on a type that is not a float, with another signature, that is NaN, infinite or at the type's limit, that states a side a `Range` already states, or that leaves no value | see [ExclusiveMin and ExclusiveMax methods](#exclusivemin-and-exclusivemax-methods) |
| a `MultipleOf` of zero or below, of 1 on an integer type, on a string or any type that is not an `int`, `int64`, `float32` or `float64`, with another signature, or with a `Range` that holds no multiple of it | see [MultipleOf method](#multipleof-method) |
| a `Unique` that returns false, on a type that is not a slice or on a slice that decodes itself, or on a list whose items are not strings, booleans, numbers or UUIDs | see [Unique method](#unique-method) |
| a `Members` that is not a count, on a type that is not a map, or with another signature (and an `Items` on a map) | see [Members method](#members-method) |
| a `multipleOf`, `uniqueItems`, `minProperties` or `maxProperties` tag | `TagMultipleOf.Body.N has a multipleOf tag, which bites does not read, so the step would never be checked: a step is a MultipleOf method on the field's type` |
| a method named `Length`, `Range`, `Items`, `Pattern`, `Format`, `Check`, `ExclusiveMin`, `ExclusiveMax`, `MultipleOf`, `Unique` or `Members` that is not that rule | see [A method of a rule's name with another meaning](#a-method-of-a-rules-name-with-another-meaning) |
| a method one edit from a rule's name, with the rule's shape (`Lenght`, `Item`, `Default`) | see [A method one edit from a rule's name](#a-method-one-edit-from-a-rules-name) |

Guide: [requests](../guide/requests.md) and [validation](../guide/validation.md). Decisions: [ADR 0010](../adr/0010-one-input-struct-with-sections-by-field-name.md), [ADR 0011](../adr/0011-one-naming-policy-for-wire-names.md), [ADR 0042](../adr/0042-text-values-are-decoded-by-type.md).

### CommaSeparated method

A named slice type with the method `CommaSeparated() bool` that returns `true` is a list a client sends as one comma-separated value, `?stage=won,lost`, in a `Query` or a `Header` ([ADR 0042](../adr/0042-text-values-are-decoded-by-type.md)). It is a rule method like [`Items`](#items-method) and [`Unique`](#unique-method), read once at Registration, so the application's own type states it and nothing is inherited from a type of bites: `type Stages []Stage` with `func (Stages) CommaSeparated() bool { return true }`. It is a slice to the handler: range, `len`, index, and `[]Stage(in.Query.Stage)` all work. Each element is decoded by its type's own text decoding and rules, and a bad element is located as `query.stage[1]` with that rule. `?stage=` is an empty list; an absent key is a 400 `required` unless the field is an `Opt` of the type; an empty element is decoded as the empty string, not dropped; `?stage=a&stage=b` is a 400 `sent more than once`. A comma cannot be escaped, so an element cannot contain one. In a header the elements are trimmed of spaces around the commas. The API document states `type: array` with the element's schema (a `$ref` for an enum), `minItems` and `maxItems` from an `Items` method on the same type, and, for a query, `style: form`, `explode: false`; for a header, `style: simple`. A slice type without the method is filled from repeated keys. It allocates what the same list of repeated keys allocates: one backing array.

Each mistake is a Registration panic, a row of the refusal table:

| Mistake | Message (after the route label) |
|---|---|
| another signature | `CSVSigIn.Query.Ids: bites_test.csvNoResult has a CommaSeparated method, so it says it is read as one comma-separated value, but CommaSeparated must be func() bool: rename the method if it means something else` |
| it returns false | `CSVFalseIn.Query.Ids: bites_test.csvFalse.CommaSeparated returns false, which states nothing: drop the method, since a list is read from repeated keys unless CommaSeparated returns true` |
| on a type that is not a slice | `CSVScalar.Query.ID: bites_test.csvScalar has a CommaSeparated method, but CommaSeparated says a list is sent as one value: it is read on a named slice type, and bites_test.csvScalar is a int64` |
| in `Path`, `Cookie` or a `Form` | `CSVPath.Path.ID is a comma-separated list, which only a Query or a Header section reads; a Path holds one value, and a repeated field is a plain []int64` |
| in a JSON `Body` | `CSVBody.Body.Ids: bites_test.commaList[int64] is a comma-separated list, which only a Query or a Header section reads; in JSON a list is an array, so use []int64` |
| of `Opt`, or of a slice | `CSVOfOpt.Query.Ids: a list element cannot be Opt[int64], absence means nothing there` |

<!-- compiles: decls -->

```go
type Stage string

func (Stage) Values() []Stage { return []Stage{"won", "lost", "open"} }

// Stages is sent as ?stage=won,lost, with one to three stages.
type Stages []Stage

func (Stages) CommaSeparated() bool  { return true }
func (Stages) Items() (min, max int) { return 1, 3 }

type ListDeals struct {
	Query struct {
		Stage Stages
	}
}
```

## How a value is made

The value types are made by one rule of names, so the name says whether a call can fail. `Some` and `NonNull` wrap a value in a presence type and cannot fail. `XOf` converts from another Go value and cannot fail: [`OptOf`](#optof) from a `*T`, [`DateOf`](#dateof) from a `time.Time`, [`ULIDOf`](#ulidof) from a `uuid.UUID`. `ParseX` reads text and returns an error naming what was expected: [`ParseDate`](#parsedate), [`ParseULID`](#parseulid). `NewX` builds from parts and returns an error when they make no value, [`NewDate`](#newdate), or makes a new one on the app's clock, [`NewULID`](./app.md#newulid) and [`NewID`](./app.md#newid). The zero value of each type is its empty state (absent, null, 0001-01-01, the unset ULID), so there is no constructor for it.

## Presence

Whether a field may be absent or null is said by its type, in every Section ([ADR 0041](../adr/0041-presence-is-a-type.md)). `Opt[Null[T]]` is the PATCH field: absent leaves the stored value, null clears it, a value sets it. In an Output an empty `Opt` is left out of the JSON and a `Null` is written as `null`.

### `Opt`

```go
type Opt[T any] struct {
	// Has unexported fields.
}
```

Opt is a value that may be absent. The zero Opt is absent, so a request that leaves a field out needs no work from the decoder. It is a field type only: an `Opt` as a list element or a map value is refused (`a list element cannot be Opt[string], absence means nothing there`). The one place it is not a field is the Body: an `Opt[T]` Body is a JSON body that may be absent (see [Body types](#body-types)). A `json:",omitempty"` tag does not make a field optional in a request; only `Opt` does. It is comparable when `T` is.

Its methods are [`Get`](#optget), [`IsSet`](#optisset), [`Or`](#optor), [`Ptr`](#optptr), [`Set`](#optset) (for reflection only), [`String`](#optstring) and [`GoString`](#optgostring). In the API document an `Opt` field is not required.

`Ptr` and `OptOf` exist for the boundary with a service that speaks `*T`. A pointer in an Input is still refused at Registration, because it cannot say whether `nil` meant absent or null; the Input's field stays an `Opt`, and the handler converts when it calls the service. `Ptr` copies, so writing through the pointer changes nothing in the Input.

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

### `Null`

```go
type Null[T any] struct {
	// Has unexported fields.
}
```

Null is a value that may be sent as `null`. The zero Null is null, which is also what the decoder leaves for a JSON `null`. A required field sent as `null` is a 400 unless its type is `Null`. A `Null` in `Path`, `Query`, `Header` or `Cookie` is refused, because text has no null. It is comparable when `T` is.

Its methods are [`Get`](#nullget), [`IsNull`](#nullisnull), [`String`](#nullstring) and [`GoString`](#nullgostring).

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
	Path struct{ ID int64 }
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
	Query struct {
		From bites.Opt[bites.Date]
	}
}

func listDue(ctx context.Context, in ListDue) (bites.NoContent, error) {
	if from, ok := in.Query.From.Get(); ok {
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

ErrInvalidDate is the error `NewDate`, `ParseDate`, `Date.AddDays` and `Date.UnmarshalText` return. Its text, `expected a date as YYYY-MM-DD`, is fixed, so a [`Check`](#check-method) may return it and it reaches the client without the client's value.

## Identifiers

An identifier an application shows to its clients is a UUID version 7 or a ULID, made on the app's clock ([`NewID`](./app.md#newid), [`NewULID`](./app.md#newulid)) and read by its type ([ADR 0109](../adr/0109-a-public-id-is-a-uuid-version-7-or-a-ulid-made-on-the-apps-clock-and-ordered-by-when-it-was-made.md)). A UUID is the standard library's `uuid.UUID`, read in every Section and a JSON body, written lower case and hyphenated, and described as `format: uuid`; its 400 is `expected a UUID`. A ULID is the type below.

### `ULID`

```go
type ULID [16]byte
```

ULID is a 128-bit identifier written as 26 characters of Crockford base32, the first 48 bits of which are the time in milliseconds it was made, so ULIDs made by one app sort in the order they were made as bytes, as text and as a Postgres `uuid`. It is read from a Path, Query, Header, Cookie, `Form` or JSON body in either case and written in upper case. The API document says `type: string, format: ulid` with `pattern: ^[0-7][0-9A-HJKMNP-TV-Za-hjkmnp-tv-z]{25}$` and `minLength` and `maxLength` of 26, in requests and in responses. A text that is not a ULID (another length, a character outside the alphabet, `I`, `L`, `O` and `U` included, a first character above `7`, or a UUID) is a 400 with the sentence `expected a ULID: 26 characters of Crockford base32` and the rule `type`, which never contains the client's value. A ULID is a `[16]byte`: comparable with `==`, usable as a map key and in a list that states `Unique`; the zero ULID is `00000000000000000000000000`, an unset field, and [`NewULID`](./app.md#newulid) never returns it. It is decoded where it lies and costs no allocation, and it may sit in an `Opt` or a list.

It is stored as a Postgres `uuid` column: `Value` gives the hyphenated uuid text and `Scan` reads 16 bytes, uuid text or ULID text and refuses NULL, with a message saying to read a nullable column into `Opt[ULID]` or `Null[ULID]`. Use a `uuid` column: a `text` column passes `pg.Check` and reads back, but a write stores 36 characters of uuid text.

Its methods are listed below, from [`ULID.String`](#ulidstring) to [`ULID.Scan`](#ulidscan). `WithTextFormat[ULID]` is refused: the core already reads and describes it. A ULID type of another package, such as `github.com/oklog/ulid`'s, is a registered text type like another uuid package's, and the app names it once at start with `use bites.ULID` as the way out.

<!-- compiles: decls -->

```go
type ListDocs struct {
	Path struct {
		ID bites.ULID
	}
	Query struct {
		After bites.Opt[bites.ULID]
	}
}

func listDocs(ctx context.Context, in ListDocs) (bites.NoContent, error) {
	if after, ok := in.Query.After.Get(); ok && after.Compare(in.Path.ID) < 0 {
		return bites.NoContent{}, bites.Invalid("query.after", "must be after the document")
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

ErrInvalidULID is the error `ParseULID` and `ULID.UnmarshalText` return. Its text is fixed, so a [`Check`](#check-method) may return it and it reaches the client without the client's value.

## Constraint types

The constraint types, and the application's own named types that carry a `Length`, `Range`, `Items`, `Pattern` or `Check` method, are ordinary string, integer and slice types that decoding checks in every place their base type decodes (path, query, header, cookie, JSON body, inside `Opt`, `Null` and lists), and that the API document states as `minLength`, `maxLength`, `minimum`, `maximum`, `minItems`, `maxItems` and `pattern` for a request (and `format` for a `Format` method). A handler converts them (`string(in.Body.Name)`) and nothing is allocated for them. A value that fails is a 400 at its wire location with a fixed sentence that never holds the client's value. They are not enforced on output. A constraint type as a JSON map key is refused (`a map key cannot be bites.NonEmpty: a key is not checked against a constraint, so the type would promise what nothing enforces`).

Guide: [validation](../guide/validation.md). Decision: [ADR 0021](../adr/0021-validation-is-a-method-and-a-few-constraint-types.md). A typed JSON request with constraint types, `Length`, `Range` and `Check` types and a passing `Validate` is still 2 allocations, and `Items`, `Pattern`, `Format` and a `uuid.UUID` add none to what a plain list, string and `uuid.UUID` cost ([ADR 0003](../adr/0003-the-trade-budget.md)).

### `NonEmpty`

```go
type NonEmpty string
```

NonEmpty is a string with at least one character. A failure answers `must not be empty`.

### `PositiveInt`

```go
type PositiveInt int
```

PositiveInt is an `int` greater than zero. A failure answers `expected a positive integer`; a non-number keeps the base type's sentence (`expected an integer`).

### `PositiveInt64`

```go
type PositiveInt64 int64
```

PositiveInt64 is an `int64` greater than zero, answered like `PositiveInt`.

### Length method

A named string type with the method `Length() (min, max int)` is a string whose length in characters (Unicode code points, as JSON Schema counts) lies within `min` and `max`. Registration calls it once on a zero receiver, as it calls [`Values`](#values-method); the API document states `minLength` and `maxLength`. A failure answers `must be between 3 and 40 characters` (`must be at most 9 characters` when `min` is 0, `must be exactly 4 characters` when they are equal, `must be at least 12 characters` with no `max` member and no `maxLength` when `max` is `math.MaxInt`, which is "no upper bound"; a `Length` of `(0, math.MaxInt)` bounds nothing and is refused). A string longer in bytes than the most characters the bound allows is refused without being counted. `min` must be at least 0 and `max` at least `min` and 1:

```text
GET /x: BadLengthQuery.Query.Name: bites_test.badLength.Length returns (5, 2), which is not a length: it must be 0 <= min <= max with max at least 1
```

<!-- compiles: decls -->

```go
type TagName string

func (TagName) Length() (min, max int) { return 1, 64 }

type CreateTag struct {
	Body struct{ Name TagName }
}
```

### Range method

A named `int` or `int64` type with the method `Range() (min, max int64)` is an integer between `min` and `max`, both included. It is read once at Registration; the API document states `minimum` and `maximum`. A failure answers `expected an integer between 1 and 6`, and a non-number keeps the base type's sentence (`expected an integer`). **A bound equal to the type's own limit is not a bound** ([ADR 0021](../adr/0021-validation-is-a-method-and-a-few-constraint-types.md)): `Range() (0, math.MaxInt64)` on an `int64` type, or `(0, math.MaxInt)` on an `int` type, is "at least 0", so the document states `minimum` only and the failure answers `expected an integer of at least 0` with no `max` member (a `min` of `math.MinInt64` or `math.MinInt` is dropped the same way: `expected an integer of at most 10`). The limit is the declaring type's, so `math.MaxInt32` on an `int` type is a real bound on a 64-bit platform and is stated as one. A `Range` of the whole type bounds nothing and is refused. A `Range` whose `max` is below `min`, or on another integer type, is refused.

A named `float32` or `float64` type with `Range() (min, max float64)` is a number between `min` and `max`, both included (for a bound that excludes its value, see [ExclusiveMin and ExclusiveMax methods](#exclusivemin-and-exclusivemax-methods), and for a step, [MultipleOf method](#multipleof-method)), checked on every value decoded into it in every Section, in a JSON body, inside `Opt` and lists; the document states `minimum` and `maximum` for a request. A failure is the rule `range` with `min` and `max` as JSON numbers and the sentence `expected a number between 0.01 and 1000000` (`expected a number of at least 0` or `expected a number of at most 9.5` for a side that is not a bound). `-math.MaxFloat64` and `math.MaxFloat64` (`math.MaxFloat32` on a `float32` type) are "not a bound", as the integer limits are. A `float32` is compared as a `float32`, so `0.1` includes the `float32` nearest to it. A NaN or infinite bound, a `max` below the `min`, a `Range` of the whole type, a bound outside a `float32`, a float `Range` with integer bounds and an integer `Range` with float bounds are refused at Registration. A decimal type from another module (registered with [`WithTextFormat`](./app.md#withtextformat)) bounds its value with a [`Check`](#check-method), not a `Range`. Examples of the refusals:

```text
POST /x: NaNRangeBody.Body.F: bites_test.nanRange.Range returns (NaN, 1), and a bound must be a finite number: use -math.MaxFloat64 or math.MaxFloat64 for no bound on a side
POST /x: IntRangeOnFloatBody.Body.F: bites_test.intRangeOnFloat has a Range method that returns int64 bounds, but a float type's bound is float64: name it Range, func() (min, max float64), or make bites_test.intRangeOnFloat an int64 type
```

An integer `Range` that is refused:

```text
POST /x: NarrowRangeBody.Body.N: bites_test.narrowRange has a Range, which is read on an int or int64 type, and bites_test.narrowRange is a int32
```

<!-- compiles: decls -->

```go
type Guests int

func (Guests) Range() (min, max int64) { return 1, 6 }

type Amount float64

func (Amount) Range() (min, max float64) { return 0.01, 1000000 }

type Book struct {
	Query struct{ Guests Guests }
	Body  struct{ Price Amount }
}
```

### Check method

A named type with the method `Check() error` checks its own value: decoding runs it on every value of the type it stores, in every Section, inside `Opt` and lists, and an error is a 400 at the value's wire location whose message is the error's text, listed with the other decoding errors. The message is the application's: it is sent as written, so a `Check` that wants to keep the rule that a 400 never holds the client's value does not put the value in it. This includes the standard library's errors: `time.Parse` and `strconv` quote the input in their text, so `return err` from one of them sends the client its own value back. Return a fixed error of your own (or `ErrInvalidDate` for a date). A request pays one call per value and no allocation while `Check` returns nil (measured on a typed JSON request: 2 allocations, as without it). `Check` runs before `Validate`, which still checks rules across fields. It must have a value receiver, because the value is checked where it was decoded and must not be kept:

```text
POST /x: PtrCheckBody.Body.Mail: bites_test.ptrCheck.Check has a pointer receiver, but a value is checked as it was decoded and must not be kept: declare it on ptrCheck
```

The API document cannot state what `Check` checks; a [`Descriptions`](./openapi.md#descriptions-method) entry can say it in words.

<!-- compiles: decls -->

```go
type Email string

var errNotEmail = errors.New("must be an email address")

func (e Email) Check() error {
	if i := strings.IndexByte(string(e), '@'); i < 1 || i == len(e)-1 {
		return errNotEmail
	}
	return nil
}

type Invite struct {
	Body struct {
		To []Email
		Cc bites.Opt[Email]
	}
}
```

### Items method

A named slice type with the method `Items() (min, max int)` is a list of between `min` and `max` items, both included. It is read once at Registration on a zero receiver, as [`Length`](#length-method) is; the API document states `minItems` and `maxItems`. It is checked while the list is decoded: in a JSON body an item past `max` is skipped without being stored, and in a text Section (a list of repeated keys, in `Query`, `Header`, `Cookie` or a `Form`) the values are counted before the list is allocated. A failure is one entry at the list's location, whatever it held, with the rule `items` and `min` and `max`: `must have between 1 and 8 items` (`must have at most 8 items` when `min` is 0, `must have exactly 2 items` when they are equal). `min` must be at least 0 and `max` at least `min` and 1. A method of the signature `func() (min, max int)` on a type that is not a slice, or on a slice that decodes itself (`[]byte`, a `TextUnmarshaler`), is refused, because nothing would count the items:

```text
GET /x: ItemsOnStringQuery.Query.S: bites_test.itemsOnString has an Items method, but Items bounds a list: it is read on a named slice type, and bites_test.itemsOnString is a string
```

<!-- compiles: decls -->

```go
type Labels []string

func (Labels) Items() (min, max int) { return 1, 8 }

type Label struct {
	Body struct{ Names Labels }
}
```

### Pattern method

A named string type with the method `Pattern() string` is a string that matches a regular expression. It is read once at Registration on a zero receiver, compiled once with Go's `regexp`, and checked on each value decoded into the type, in every Section, inside `Opt` and lists, after the type's `Length` when it has one; the API document states `pattern`. The match is unanchored, as Go's `MatchString` and JSON Schema's `pattern` both are, so write `^` and `$` when the whole value must match. A value that fails is one entry at its location, `must match the pattern`, with the rule `pattern` and no `min`, `max` or pattern member: the sentence holds neither the client's value nor the expression, which the document already gives the client.

The document's reader runs the expression as ECMA-262, so Registration refuses what the two read differently ([`docs/research/pattern-dialect/`](../research/pattern-dialect/report.md)). Allowed: literals; classes of literals, ranges and `\d \D \w \W`; the escapes `\d \D \w \W \b \B \t \n \r \f \v \xHH`, `\p{X}` and `\P{X}` of a Unicode general category (`L`, `Lu`, `Nd`, `P`, ...), and a backslash before one of `^$\.*+?()[]{}|/` (and `-` in a class); the groups `(...)`, `(?:...)` and `(?<name>...)`; the quantifiers `* + ? {n} {n,} {n,m}`, each with an optional lazy `?`; `|`, `^` and `$`. Refused, each naming the construct: the flag groups `(?i)`, `(?s)`, `(?m)`, `(?U)` and `(?i:...)`; `(?P<name>...)`; lookaround; `\A`, `\z`, `\Q...\E`, `\x{...}`, `\a`, `\C` and escapes of other characters (`\_`, `\-` outside a class); a backreference; a POSIX class `[[:alpha:]]`; `\pL` and `\p{Greek}`; `\s` and `\S` (write `[ \t\n\r\f]`) and `.` (write `[^\n\r]`), which the two engines read as different sets; a lone `{`, `}` or `]`, and a `]` first in a class (write `\]`); a quantified `^`, `$` or `\b`; a class escape as the end of a range; `\b` in a class. An empty pattern, one that does not compile (the `regexp` error is quoted), a `Pattern` on an enum or on a type that decodes itself, and a `Pattern` of the signature `func() string` on a type that is not a string are refused too, and a `Pattern` with another signature on a string type, as for the other rules (below). Rows of the refusal table:

```text
POST /x: DotPatternBody.Body.S: bites_test.dotPattern.Pattern "^.+$" uses ., which RE2 reads as any character but \n and ECMA-262 as any but \n, \r, U+2028 and U+2029: write the class, as [^\n\r]
POST /x: EmptyPatternBody.Body.S: bites_test.emptyPattern.Pattern returns an empty string, which every value matches: remove the method or write a pattern
POST /x: IntPatternBody.Body.S: bites_test.intPattern has a Pattern method, but Pattern is read on a string type, and bites_test.intPattern is a int32
```

<!-- compiles: decls -->

```go
type Slug string

func (Slug) Length() (min, max int) { return 3, 40 }
func (Slug) Pattern() string        { return `^[a-z0-9]+(-[a-z0-9]+)*$` }
```

### Format method

A named string type with the method `Format() string` names the JSON Schema `format` of its field in the API document, in a request schema and in a response schema, and is read once at Registration on a zero receiver. **A name from this list is also checked** on every value decoded into the type, in every Section, inside `Opt` and lists, after the `Length` and the `Pattern` when it has them ([ADR 0021](../adr/0021-validation-is-a-method-and-a-few-constraint-types.md)): `email`, `uri`, `hostname`, `ipv4`, `ipv6`, `date`, `date-time` and `uuid`. A value that is not of the format is a 400 at its location with the rule `format`, a `"format"` member naming it, and the sentence `must be an email address`, `must be an absolute URI`, `must be a host name`, `must be an IPv4 address`, `must be an IPv6 address`, `must be a date (YYYY-MM-DD)`, `must be a date and time (RFC 3339)` or `must be a UUID`; the client's value is never echoed. The definitions are in the ADR: `email` is one `@`, a local part of atext and dots up to 64 bytes and a host name of at least two labels, 254 bytes in all, with no quoted local part, display name or IP literal; `uri` is an absolute RFC 3986 URI of ASCII with only `%HH` escapes; `hostname` is RFC 1123 labels with no trailing dot; `ipv6` takes no zone; `date-time` takes a capital `T` and `Z` and an offset up to 23:59. A checked format is enforced on a request only; a response states it and does not check it. Any other name (a name of your own) stays an annotation that changes nothing a request does. An empty name is refused, wherever the type is described: a type that a handler returns is refused at its route as one that it accepts is. It is refused too, rather than allowed to override, on an integer or float type, where the document already states `int32`, `int64`, `float` or `double`; a name from the list on a type that is not a string, on an enum, or on a type that decodes itself is refused because a value of it could not be checked; a `Format` of another name on any other kind of type (`time.Time`'s takes a layout) is left alone. `uuid.UUID` is already `format: uuid`.

```text
POST /x: EmptyFormatBody.Body.S: bites_test.emptyFormat.Format returns an empty string, which names no format: remove the method or name one
```

<!-- compiles: decls -->

```go
type Address string

func (Address) Format() string { return "email" }
```

### ExclusiveMin and ExclusiveMax methods

A named `float32` or `float64` type with `ExclusiveMin() float64` is a number strictly above the value, and with `ExclusiveMax() float64` strictly below it; the value itself is refused ([ADR 0021](../adr/0021-validation-is-a-method-and-a-few-constraint-types.md)). Each is optional and read once at Registration on a zero receiver, and checked on every value decoded into the type, in every Section, in a JSON body, inside `Opt` and lists. A price that must be above 0 is `ExclusiveMin` and nothing else. **A side is stated once:** [`Range`](#range-method) bounds a side inclusively and these bound it exclusively, so a type with a `Range` that bounds the minimum and an `ExclusiveMin` is refused, and to bound one side each way the `Range` leaves the exclusive side at the type's limit (`-math.MaxFloat64` for the minimum, `math.MaxFloat64` for the maximum). There is no exclusive bound on an integer type, which is refused with the message that says to write `Range(n+1, ...)`.

A failure is the rule `range`, with the sentence `expected a number greater than 0`, `expected a number less than 1`, `expected a number greater than 0 and at most 1000`, `expected a number at least 1 and less than 10` or `expected a number greater than 0 and less than 1`, and the members `min` and `max` for an inclusive side and `exclusive_min` and `exclusive_max` for an exclusive one, as JSON numbers. The API document states `exclusiveMinimum` and `exclusiveMaximum` as numbers, as OpenAPI 3.1 does. A `float32` is compared as the nearest `float32`. Refused at Registration: either method on an integer type, a string type or any type that is not a float, with another signature, returning NaN, an infinity or the type's own limit (not a bound), stating a side a `Range` states, or leaving no value between the minimum and the maximum:

```text
POST /x: ExBothMinBody.Body.N: bites_test.exBothMin has ExclusiveMin and a Range that already bounds the minimum (1): a side is stated once, so leave Range's min at -math.MaxFloat64 and keep the exclusive bound, or drop ExclusiveMin
```

<!-- compiles: decls -->

```go
type Price float64

func (Price) ExclusiveMin() float64 { return 0 }

// Capped is above 0 and at most 1000.
type Capped float64

func (Capped) Range() (min, max float64) { return -math.MaxFloat64, 1000 }
func (Capped) ExclusiveMin() float64     { return 0 }

type Quote struct {
	Body struct {
		Price Price
		Fee   Capped
	}
}
```

### MultipleOf method

A named `int` or `int64` type with `MultipleOf() int64`, or a named `float32` or `float64` type with `MultipleOf() float64`, is a number that is a whole multiple of the step ([ADR 0021](../adr/0021-validation-is-a-method-and-a-few-constraint-types.md)). It is read once at Registration, checked in every Section, in a JSON body, inside `Opt` and lists, and stated in the API document as `multipleOf`. It composes with `Range` (the bounds are asked first: a value out of range is told it is out of range). An integer is checked with `v % step == 0`. **A float is checked by division with a tolerance:** `v / step` may differ from the nearest whole number by a few units in the last place, so `0.3` is a multiple of `0.1` although `0.3 / 0.1` is `2.9999999999999996`; zero is a multiple of every step and only zero is within reach of the whole number 0. Above 2^50 steps every float passes. For money that must be exact, store whole cents in an `int64` with `MultipleOf` and `Range`.

A failure is the rule `multiple` with the member `multiple`, the step as a JSON number, and the sentence `expected a multiple of 5` or `expected a multiple of 0.01`; the sentence never holds the client's value. Refused at Registration: a step of zero or below, a step of 1 on an integer type (every integer is a multiple, so it bounds nothing), `MultipleOf` on a string type, on an integer type other than `int` and `int64` or on any type that is not a number, with another signature, and with a `Range` that holds no multiple of the step:

```text
POST /x: MulNoneInRangeBody.Body.N: bites_test.mulNoneInRange.Range returns (6, 9) and MultipleOf returns 5, and no integer between the two is a multiple of 5, so no value could be valid
```

<!-- compiles: decls -->

```go
type Cents float64

func (Cents) MultipleOf() float64 { return 0.01 }

type PageSize int

func (PageSize) Range() (min, max int64) { return 10, 100 }
func (PageSize) MultipleOf() int64       { return 10 }

type Charge struct {
	Query struct{ Size PageSize }
	Body  struct{ Amount Cents }
}
```

### Unique method

A named slice type with `Unique() bool` that returns `true` is a list whose items are all different ([ADR 0021](../adr/0021-validation-is-a-method-and-a-few-constraint-types.md)). It is read once at Registration, and checked after the list is decoded wherever a list is: a JSON array, repeated keys of a `Query`, `Header`, `Cookie` or `Form`, and a [comma-separated list](#commaseparated-method). It composes with [`Items`](#items-method) on the same type. The items must be of a kind whose equality is plain: a string (compared byte for byte, so `a` and `A` differ), an integer, a boolean, a float (compared by value, so `1` and `1.0` are one number) or a `uuid.UUID`. A list of structs, lists, maps or `Opt` is refused, and the rule that two such items are the same is the Input's [`Validate`](./errors.md#invalid).

A failure is one entry at the first item that repeats an earlier one (`body.tags[3]`), with the rule `unique` and the sentence `repeats an earlier item`, which never holds the client's value. The check is made once every item has decoded and the length is within `Items`. A list of up to 16 items is compared pairwise and allocates nothing; a longer one goes through a set sized to it. The document states `uniqueItems: true`. Refused at Registration: a `Unique` that returns `false` (it states nothing), on a type that is not a slice (a map, a string, an integer), on a slice that decodes itself (`[]byte`, a `TextUnmarshaler`), with another signature on a slice, and on a slice whose items are not a kind above:

```text
POST /x: UniqueOnMapBody.Body.M: bites_test.uniqueOnMap has a Unique method, but Unique says a list holds no item twice: it is read on a named slice type, and bites_test.uniqueOnMap is a map
```

<!-- compiles: decls -->

```go
type Handles []string

func (Handles) Items() (min, max int) { return 1, 20 }
func (Handles) Unique() bool          { return true }

type Invite2 struct {
	Body struct{ Handles Handles }
}
```

### Members method

A named map type with `Members() (min, max int)` is an object of between `min` and `max` members, both included ([ADR 0021](../adr/0021-validation-is-a-method-and-a-few-constraint-types.md)); in a `Query` it bounds a `deepObject` map the same way, counted before the map is made, with the rule `members` at the field (`query.filter`) and a default of `Limits.MaxFields` when the type has none ([ADR 0042](../adr/0042-text-values-are-decoded-by-type.md)). It mirrors [`Items`](#items-method): read once at Registration on a zero receiver, and counted while the object is decoded, so a member past `max` has its value skipped without being stored and a hostile object is never held larger than its bound. A failure is one entry at the map's location, with the rule `members`, `min` and `max`, and the sentence `must have between 1 and 20 members` (`at most 20` when `min` is 0, `exactly 2` when they are equal). The API document states `minProperties` and `maxProperties`. `min` must be at least 0 and `max` at least `min` and 1. Refused at Registration: a `Members` that is not a count, on a type that is not a map (a list's length is `Items`), with another signature on a map, and an `Items` on a map:

```text
POST /x: MembersOnListBody.Body.L: bites_test.membersOnList has a Members method, but Members bounds a map and bites_test.membersOnList is a list: a list's length is its Items method, func() (min, max int)
```

<!-- compiles: decls -->

```go
type Labels2 map[string]string

func (Labels2) Members() (min, max int) { return 1, 20 }

type Tagging struct {
	Body struct{ Labels Labels2 }
}
```

### A method of a rule's name with another meaning

On a string or integer type, the names `Length` and `Range`, on an integer or float type `MultipleOf`, on a float type `ExclusiveMin` and `ExclusiveMax`, on a slice type `Items` and `Unique`, on a map type `Members`, on a string type `Format` and `Pattern`, and on any decoded type the name `Check`, mean the rules above. A method of one of those names with another signature, a `Range` on a string type and a `Length` on an integer type are refused at Registration rather than ignored, so a domain type whose `Length` counts something else is renamed rather than leave the reader to guess which one decoding obeys:

```text
POST /x: CountLengthBody.Body.Name: bites_test.lengthIsACount has a Length method, so it carries a bound, but Length must be func() (min, max int): rename the method if it means something else
```

### A method one edit from a rule's name

A rule is read by its name, so a misspelled one would be ignored and the bound, the default or the wire name its author meant would be missing in silence. A method on the Input, or on a type its sections reach (a section's own type, a field's type, a list element, a map key or value, what an `Opt`, a `Null` or a `RawJSON` holds), whose name is one edit from a rule's (a letter added, dropped or changed, or two neighbours swapped: `Lenght`, `Item`, `Default`, `Rnage`) and whose shape is the rule's (no argument, and results of the rule's kinds) is refused at Registration, naming the rule it is near. The rules are `Length`, `Range`, `Items`, `Members`, `MultipleOf`, `ExclusiveMin`, `ExclusiveMax`, `Unique`, `CommaSeparated`, `Pattern`, `Format`, `Values`, `Check`, `Validate`, `WireNames`, `Defaults`, `Descriptions`, `DeprecatedFields`, `Example`, `Discriminator`, `ServerOnly`, `JSONSchema`, `Accept`, `MaxSize` and `Dimensions`. A method of another shape is the domain's own and is left alone: `Item(i int) string` takes an argument, and `Value() (driver.Value, error)` is `database/sql`'s, not `Values`. The types of bites are not read, since their methods are known.

```text
GET /x: TypoLength.Query.Slug: typoSlug has a method Lenght, one edit from the rule Length, which Registration reads and would not find; did you mean Length? Rename it Length if it states the rule, or give it a name that is not one edit from a rule's if it means something else
```

## Body types

The type of the `Body` Section decides how a JSON, raw or streamed request body is read, and a form is its own Section, [`Form`](#form), beside it ([ADR 0044](../adr/0044-the-body-type-decides-how-a-body-is-read.md)). An Input with both a `Body` and a `Form` is refused: a request has one body.

| `Body` is | Accepts | Read as |
|---|---|---|
| a struct, slice or map | `application/json` or any `*/*+json` | JSON |
| `Opt[T]` of a struct, slice or map | the same | JSON, or nothing: a request with no body leaves the `Opt` unset |
| `Raw[T]` | the same | JSON, with the exact bytes kept |
| `[]byte` | any | the bytes as sent |
| `Upload` | `multipart/form-data` | a stream of parts, read by the handler |
| `BodyReader` | any | the bytes as sent, as an `io.Reader` the handler reads while it arrives |

A body whose `Content-Type` the route does not accept is a 415, a JSON body sent with none included. An empty `[]byte` body is allowed; an empty JSON or `Raw[T]` body is a 400 `required` at `body`, unless the Body is an `Opt[T]`. A body over `MaxBody` is a 413 and one that arrives too slowly is a 408. A JSON body with a member the type does not have is a 400 naming it (`unknown field`), unless the route has `AcceptUnknownMembers`. The decoder reports every error, not the first, up to 20, and nesting over `Limits.MaxDepth` is a 400 ([ADR 0015](../adr/0015-json-is-our-own-codec-on-jsontext.md)). A body that is a string, a pointer, or holds an interface is refused at Registration (`BodyString.Body is string; a Body is a struct, slice or map (read as JSON), []byte, Raw[T], Upload or BodyReader, and a form is a Form section beside it`).

**An optional Body.** `Body bites.Opt[T]`, with `T` a struct, slice or map, is a JSON body that may be absent. A request with no body (no `Content-Length` above 0 and not chunked) leaves the `Opt` unset, and the handler reads `b, ok := in.Body.Get()`. A request with a body has it read exactly as a plain JSON body: the same 415 for a type that is not JSON, and a required field inside is still required (`{}` is a 400 naming `body.note` when `Note` is required). A body of `{}` is a sent body, not an absent one. In the API document the route's `requestBody.required` is false; it stays true for every other body. It costs nothing on the guarded axes ([ADR 0003](../adr/0003-the-trade-budget.md)). Refused at Registration:

| Mistake | Reason in the message |
|---|---|
| an `Opt` Body of a scalar | `POST /x: BodyOpt.Body is Opt[string]; an Opt Body is a JSON body that may be absent, so it holds a struct, slice or map` |
| an `Opt` Body of a `Raw`, `Upload`, `BodyReader` or `[]byte` | `POST /x: BodyOptRaw.Body is Opt[Raw[struct { N int }]]; an Opt Body is a JSON body that may be absent, and a Raw[struct { N int }] is a Body of its own: give it without Opt` |

Allocations: a typed JSON POST is 2; a body that did not all arrive with its head, or a chunked one, is 3; a urlencoded `Form` POST is 2; a multipart `Form` POST is 3, plus 2 for each file kept in memory ([ADR 0003](../adr/0003-the-trade-budget.md)).

Guide: [requests](../guide/requests.md) and [forms and uploads](../guide/forms-and-uploads.md).

### `Form`

A form is the Input's `Form` section, a struct taken by value beside `Path`, `Query`, `Header`, `Cookie` and `Body`:

```go
type CreateNote struct {
	Form struct {
		Title string
		Tags  []string
	}
}
```

The handler reads `in.Form.Title`. Its fields are decoded exactly like a Query section: the same field types, repeated keys for a list, `Opt` for a field that may be missing, the constraint types, and wire names from the naming policy or `WireNames`. A mistake is located as `body.title` and a list element as `body.tags[1]`. A field the type does not have is a 400 `unknown field` at `body.<name>` (unlike Query), unless the route has `AcceptUnknownMembers`. A form with more fields than `Limits.MaxFields` is a 413.

**A Form with no file field is read as `application/x-www-form-urlencoded` only.** A `multipart/form-data` body sent to it is a 415 with the detail `the body must be sent as application/x-www-form-urlencoded: this form has no file field, so it is not read as multipart/form-data`, and any other media type is a 415 saying `the body must be sent as application/x-www-form-urlencoded`. It is a body read whole, like JSON, so [`Decompress`](#decompress), `Idempotency` and the allocation budget apply to it, and the API document states one media type for it. **A Form that holds a file field is read as `multipart/form-data`**: see [a multipart `Form`](#a-multipart-form).

In the API document a urlencoded Form is `application/x-www-form-urlencoded` and a multipart one `multipart/form-data`; an anonymous `Form` struct becomes a component named after the Input with `Form` appended (`UploadFileForm`), where a JSON body's is `...Body`.

Refused at Registration (each a row of the refusal table, after the route label):

| Mistake | Message |
|---|---|
| a `Form` and a `Body` in one Input | `UploadFile has both UploadFile.Body and UploadFile.Form, and a request has one body: keep Form for a form (urlencoded, or multipart when it holds a file), or Body for JSON, Raw[T], []byte, Upload or BodyReader` |
| a `Form` on a GET, HEAD or DELETE route | `GET /x: X.Form is a Form section, but a GET route has no request body` |
| a `Form` that is not a struct | `X.Form is int; a Form is a struct whose fields are the form fields, and a field that may be missing is an Opt inside it` |
| a `Form` that is a pointer | `X.Form is a pointer; a section is a struct taken by value, and a pointer cannot say whether nil meant absent or null` |
| a `Form` and an `Upload` in one Input | `X holds a Form and an Upload; a request body is read one way` |
| a `Null` or a nested struct field | the text a Query field gets |
| a Policy or a Provider that asks for a `Form` section | the text it gets for `Body`, with `the dependency Form` |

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

IfMatch is the `If-Match` header of a write: the version of the record the client read and means to change ([ADR 0089](../adr/0089-an-answer-carries-a-validator-and-a-write-checks-the-version-it-read.md)). It is a field of an Input's Header section, named `IfMatch`, and the handler checks it against the record's current version with [`Check`](#ifmatchcheck) before it writes; the zero value is a request that sent none, which [`Present`](#ifmatchpresent) reports. Registration refuses an `IfMatch` outside the Header section, one with another wire name, an `Opt[IfMatch]` and a list of `IfMatch`. A header that is not `*` or a list of quoted entity-tags is a 400 located at `header.If-Match` and never ignored, since ignoring it would make the write unconditional; a value over 1024 bytes or naming more than 16 tags, and a second `If-Match` line, are 400s too. A handler that declares the field and returns without calling `Present` or `Check` is logged on every success, as a write that was not conditional. The API document states an optional `If-Match` header parameter and the 412 and 428 answers.

<!-- compiles: decls -->

```go
type Room struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Version int64  `json:"version"`
}

type UpdateRoom struct {
	Path   struct{ ID int64 }
	Header struct{ IfMatch bites.IfMatch }
	Body   struct{ Name string }
}

func updateRoom(ctx context.Context, in UpdateRoom) (bites.OK[Room], error) {
	cur := Room{ID: in.Path.ID, Name: "lobby", Version: 7} // loaded with the row locked
	if err := in.Header.IfMatch.Check(strconv.FormatInt(cur.Version, 10)); err != nil {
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

Bytes is the request body exactly as it arrived. It is not modified afterwards and not reused for another request, so it may be kept ([ADR 0008](../adr/0008-no-pooled-object-reaches-the-user.md)).

<!-- compiles: decls -->

```go
type Webhook struct {
	Header struct{ XSignature bites.Opt[string] } // Opt, so a request without it is the handler's 401, not a 400
	Body   bites.Raw[struct{ Event string }]
}

type Hooks struct{ Secret []byte }

func (h Hooks) Receive(ctx context.Context, in Webhook) (bites.NoContent, error) {
	sig, _ := in.Header.XSignature.Get()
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

Upload is a Body whose handler reads a `multipart/form-data` request part by part while it arrives. Nothing is buffered whole: the handler asks for the next part, reads it as far as it wants, and asks again, so a 2 GiB upload costs the handler's own choices and a 32 KiB window. The other Sections are decoded and `Validate` has run before the handler is called; the body has not been read, so a request the Input refuses never gets a `100 Continue`.

An Upload and every Part from it are valid only while the handler runs; after that `Next` and `Read` fail with [`ErrUploadClosed`](#erruploadclosed). A handler that returns before the last part leaves a body unread, and the connection is closed after the answer.

Limits: an Upload route must be given [`MaxBody`](#maxbody) on the route or a group above it; `MaxBody` set only through `WithLimits` does not count. `BodyTimeout` defaults to `max(30 s, MaxBody / 128 KiB/s)`. [`MaxInFlight`](#maxinflight) bounds the uploads in flight and [`MaxParts`](#maxparts) the parts of one (128 by default). A part header over 8 KiB or with more than 16 fields is a 431, and a boundary over 70 bytes is a 400.

Refused at Registration:

| Mistake | Reason in the message |
|---|---|
| no `MaxBody` on the route or a group above | `UploadIn.Body is an Upload, but the route has no MaxBody: how much a route may receive is the application's decision (an avatar wants 2 MiB, a video 2 GiB), so there is no default; give MaxBody(n) to the route or to a group above it` |
| an Upload on a GET, HEAD or DELETE route | `UploadIn.Body is a Body section, but a GET route has no request body` |
| an Upload as a field of a JSON body, or a list of them | `UploadInJSON.Body holds an Upload; an Upload is the whole Body, read part by part, not a field of a JSON body` |
| an Upload in a text Section | `UploadInQuery.Query.File: bites.Upload is a struct; text holds one scalar, ...` |

Allocations: 3 a request, plus 1 a part ([ADR 0003](../adr/0003-the-trade-budget.md)).

Guide: [forms and uploads](../guide/forms-and-uploads.md). Decision: [ADR 0044](../adr/0044-the-body-type-decides-how-a-body-is-read.md).

### `Upload.Next`

```go
func (u Upload) Next() (Part, error)
```

Next moves to the next part, skipping what is left of the current one, and returns it. It returns `io.EOF` after the last part. For a body that is refused (too large, too slow, cut short, malformed) it returns a `*StatusError` with the status the client should see (400, 408, 413 or 431), so returning it answers correctly; the connection is closed after the answer. After the handler returned it returns `ErrUploadClosed`.

<!-- compiles: decls -->

```go
type Avatar struct {
	Path struct{ ID int64 }
	Body bites.Upload
}

func setAvatar(ctx context.Context, in Avatar) (bites.NoContent, error) {
	for {
		part, err := in.Body.Next()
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

### `Upload.Each`

```go
func (u Upload) Each(fn func(Part) error) error
```

Each calls `fn` with each part in turn and returns nil after the last: it is the loop over `Next` written once. What `fn` leaves unread of a part is skipped, so `fn` returns nil to pass a part by. The first error stops it and is returned as it is, whether `fn` returned it or reading the upload did (the `*StatusError` `Next` returns), so a handler returns it directly; the parts after it are not read, and the connection is closed after the answer. The `Part` given to `fn` is valid until `fn` returns, and after the handler returned Each returns `ErrUploadClosed` without calling `fn`.

<!-- compiles: decls -->

```go
func setAvatarWithEach(ctx context.Context, in Avatar) (bites.NoContent, error) {
	return bites.NoContent{}, in.Body.Each(func(part bites.Part) error {
		if part.Name != "avatar" {
			return nil
		}
		_, err := io.Copy(io.Discard, part)
		return err
	})
}
```

Allocations: none beyond the loop over `Next` it replaces, a closure that captures the handler's variables included.

### `Part`

```go
type Part struct {
	Name        string
	FileName    string
	ContentType string

	// Has unexported fields.
}
```

Part is one part of an Upload. `Name`, `FileName` and `ContentType` are what the client sent, as data. `FileName` in particular is never a path: it may be `../../etc/passwd` or a Windows path, and the framework never opens it. A handler that stores a file under a name of its own choosing is safe; one that joins `FileName` to a directory has chosen to trust the client (`os.Root` refuses it anyway). `FileName` is empty for a plain form field. A Part is an `io.Reader`; it is valid until `Next` is called again.

### `Part.Read`

```go
func (p Part) Read(b []byte) (int, error)
```

Read reads the part's body and returns `io.EOF` at its end. A Read after `Next` moved on fails with `ErrPartClosed`; after the handler returned, with `ErrUploadClosed`. A refused body returns a `*StatusError` as `Next` does.

### `BodyReader`

```go
type BodyReader struct {
	// Has unexported fields.
}
```

BodyReader is a Body whose handler reads the request body as it arrives, as an `io.Reader`, whatever its media type: Upload for a body that is not multipart (a resumable upload's chunk sent as the raw body of a PUT or PATCH, or `PUT /files/{name}` with `Content-Type: application/pdf`). Nothing is buffered whole; `io.Copy(store, in.Body)` is a handler. The other Sections are decoded and `Validate` has run before the handler is called; the body has not been read.

A BodyReader is valid only while the handler runs; after that `Read` fails with [`ErrUploadClosed`](#erruploadclosed), as does the zero value. A handler that returns before the end of the body leaves bytes unread, and the connection is closed after the answer. A request with no body reads as an empty one.

Limits: the rules of an Upload. A BodyReader route must be given [`MaxBody`](#maxbody) on the route or a group above it; `BodyTimeout` defaults to `max(30 s, MaxBody / 128 KiB/s)` and covers the whole body from the first `Read`; [`MaxInFlight`](#maxinflight) bounds the bodies in flight. The media type is not checked (a handler that wants one reads the Header section); in the API document the body is `*/*` with the schema `{"type": "string", "format": "binary"}`.

Refused at Registration:

| Mistake | Reason in the message |
|---|---|
| no `MaxBody` on the route or a group above | `BodyReaderIn.Body is a BodyReader, but the route has no MaxBody: how much a route may receive is the application's decision (a part wants 8 MiB, a video 2 GiB), so there is no default; give MaxBody(n) to the route or to a group above it` |
| a BodyReader on a GET, HEAD or DELETE route | `BodyReaderIn.Body is a Body section, but a GET route has no request body` |
| a BodyReader as a field of a JSON body, or a list of them | `BodyReaderInJSON.Body holds a BodyReader; a BodyReader is the whole Body, read as it arrives, not a field of a JSON body` |

Allocations: 3 a request, as an Upload with no part; no window ([ADR 0003](../adr/0003-the-trade-budget.md)).

Guide: [receiving a body as it arrives](../guide/forms-and-uploads.md#receiving-a-raw-body-as-it-arrives). Decision: [ADR 0044](../adr/0044-the-body-type-decides-how-a-body-is-read.md).

### `BodyReader.Read`

```go
func (r BodyReader) Read(b []byte) (int, error)
```

Read reads the next bytes of the body into `b` and returns `io.EOF` at its end. It waits for the client on the connection's goroutine, up to the route's `BodyTimeout` for the whole body. A refused body (too large, too slow, cut short, a malformed chunked body) returns a `*StatusError` with the status the client should see, so returning it answers correctly. After the handler returned, it fails with `ErrUploadClosed`.

### `ErrUploadClosed`

```go
var ErrUploadClosed = engine.ErrUploadClosed
```

ErrUploadClosed is returned by an Upload, a BodyReader or a Part used after its handler returned, so a goroutine that kept one cannot read another request's bytes ([ADR 0008](../adr/0008-no-pooled-object-reaches-the-user.md)). Test with `errors.Is(err, bites.ErrUploadClosed)`.

### `ErrPartClosed`

```go
var ErrPartClosed = engine.ErrPartGone
```

ErrPartClosed is returned by a Part read after `Next` moved the upload on. Test with `errors.Is(err, bites.ErrPartClosed)`.

## Multipart forms

### A multipart `Form`

A [`Form`](#form) section that holds a file field is read as `multipart/form-data` and decoded into the section's struct before the handler runs. Choose [`Upload`](#upload) when the handler must see the bytes while they arrive (a file larger than it can keep, a signature checked on the way); choose a multipart `Form` when it wants the fields and the files together as values. The section's fields are the form's fields: a text field is decoded exactly like a urlencoded [`Form`](#form) field (the same types, `Opt`, repeated names for a list, the constraint types, `WireNames`, `Defaults`, at most 64 fields and 8 lists), and a file field is a [`FormFile`](#formfile), a named struct embedding one, an `Opt` of either for at most one file, or a slice of either for any number under one name. The handler reads `in.Form.Title`. A mistake is located as `body.title`, a list element as `body.tags[1]`, a file as `body.cover`; a field the type does not have is a 400 `unknown field` unless the route has `AcceptUnknownMembers`.

The other Sections are decoded first, and a mistake in one is a 400 answered before a byte of the body is read (so a client that sent `Expect: 100-continue` never sends it). The body is then read whole, before `Validate` and the handler, and every mistake in its fields and files is one 400, up to 20. `Validate` may call `Size` and `ContentType` of a file and not read it.

<!-- compiles: decls -->

```go
type Photo struct{ bites.FormFile }

func (Photo) Accept() []string { return []string{"image/png", "image/jpeg"} }
func (Photo) MaxSize() int64   { return 5 << 20 }
func (Photo) Dimensions() bites.Dimensions {
	return bites.Dimensions{MaxWidth: 4096, MaxHeight: 4096, MinWidth: 64, MinHeight: 64}
}

type NewListing struct {
	Form struct {
		Title   bites.NonEmpty
		Price   int64
		Cover   Photo            // exactly one file, required
		Gallery Photos           // zero to 8 files under one name
		Floor   bites.Opt[Photo] // at most one file
	}
}

// Photos is a list of files: its Items method says how many.
type Photos []Photo

func (Photos) Items() (min, max int) { return 0, 8 }
```

Where a file lives: in memory while the request's files stay at or under 256 KiB (fixed in code) and the app's share (`Limits.UploadMemory`, 32 MiB) has room, and otherwise in an unlinked temporary file in `Limits.UploadDir` (`os.TempDir()` by default). Both figures are judgements, not measurements of a workload. The file is unlinked the moment it is made and the framework closes it when the request ends, so a handler that panics or a crash leaves nothing in the directory. A file part is read, and a file made, only for a field the type has.

Limits, all on by default and none a way out of `MaxBody`: the body (`MaxBody`, derived at Registration when the route and its groups give none, see below; 413); one file (the `MaxSize()` of its type, else `MaxBody`; 413 at `body.cover`, `the file is over 5242880 bytes`); the parts (`MaxParts`, 128, 413); one text field (`Limits.MaxFieldBytes`, 64 KiB) and all the text of a request (`Limits.MaxFormBytes`, 1 MiB), 413 at the field; the routes in flight (`MaxInFlight`). A file that would pass the memory bounds goes to disk and the client is told nothing. A part with no name, a truncated body and malformed framing are the 400 an `Upload` gives, and close the connection.

The located answers: `required` for a missing field or file; `the file must be image/png or image/jpeg, and its content is application/pdf` (400, from `Accept`, which checks the first bytes of the file and never the name or the type the client declared); `the image is 5000 pixels wide, at most 4096 are allowed` (400, from `Dimensions`); `expected one file, got 2` for a repeated name given to a single file; `a file part needs a filename` for a plain text part sent under a file field's name; `a text field was sent as a file` for the reverse.


**The route's `MaxBody` is derived** when the route, or a group above it, gives none: the `MaxSize` of every file field (a list of files is `MaxSize` times the maximum of its `Items` method, so it is a named slice type such as `Photos`), plus `Limits.MaxFormBytes` (1 MiB by default) when the form has any text field, plus 1 KiB of framing for each of the route's `MaxParts` parts (128 by default, so 128 KiB). The 1 KiB bounds a part's boundary line (at most 74 bytes), its `Content-Disposition` with a 255-byte file name, its `Content-Type` and the CRLFs; a browser writes about 200 bytes. A `MaxBody` that is given and at least the derived number is kept; a smaller one is refused naming the number. A file type with no `MaxSize` (or a bare `FormFile`) and a list of files with no `Items` cannot be derived from, so the route must be given `MaxBody`. The start-up log line is `upload POST /x: max body bytes, derived from the Form's MaxSize, MaxFormBytes and MaxParts` with `source=default`, and `upload POST /x: max body bytes` with `source=custom` when given; the body timeout is derived from it as for any upload. A list over the maximum of its `Items` is a 400 at the field, and the files past it are not received. A multipart `Form` is a stream, so `Decompress` on its route is refused.

In the API document the body is `multipart/form-data` with the object schema of the Form: a text field as in a `Form`, a file `{"type": "string", "format": "binary"}`, a list of files an array of those and not required, and an `encoding` entry for each file field whose type has `Accept` (`{"contentType": "image/png, image/jpeg"}`); `MaxSize` is stated in the field's description.

Refused at Registration (each a row of the refusal table, after the route label):

| Mistake | Message |
|---|---|
| a bare `FormFile` | `X.Form.Cover is a bare FormFile, which has no MaxSize, so the most the route may receive cannot be derived from X.Form: make it a type that embeds FormFile with a method MaxSize() int64, or give the route or its group MaxBody` |
| a file type with no `MaxSize` | `X.Form.Cover is a Photo, which has no MaxSize, so the most the route may receive cannot be derived from X.Form: give Photo a method MaxSize() int64, or give the route or its group MaxBody` |
| a list of files with no `Items` | `X.Form.Pics is a list of files with no Items method, so how many files it holds, and the most the route may receive, cannot be derived from X.Form: make it a named slice type with a method Items() (min, max int), or give the route or its group MaxBody` |
| a `MaxBody` below the derived number | `X.Form: the route is given MaxBody(1048576), but a valid request to this form can be 1703936 bytes (the MaxSize of its files, 1048576 bytes of text by Limits.MaxFormBytes when it has a text field, and 1024 bytes of framing for each of 128 parts by MaxParts): leave MaxBody off the route so it is derived, or give at least MaxBody(1703936)` |
| a `FormFile` in a Query, Header, Path or Cookie Section | `NewListing.Query.Cover is a FormFile in a Query; a file is a part of a multipart body, so move the field to the Input's Form section` |
| a `FormFile` in a JSON Body | `X.Body.Cover is a FormFile in a JSON body; a file is a part of a multipart body, so move the fields to a Form section of the Input, which is read as multipart/form-data when it holds a file` |
| a pointer, map, array, `[]Opt[F]`, `Opt[[]F]`, `[]byte`, `*multipart.FileHeader` or `io.Reader` as a file field | `NewListing.Form.Cover is a *bites.FormFile; a file field is a FormFile, an Opt of one, or a slice of one` (with `(bites has no multipart.FileHeader; FormFile.Open returns the reader)` for the last three) |
| an `Accept` entry that bites cannot tell by content (`text/csv`, `font/*`) | `NewListing.Form.Cover: Photo.Accept returns "text/csv"; the content of a file is checked, and bites can tell only image/png, image/jpeg, image/gif, image/webp, image/bmp, image/x-icon, image/avif, image/heic, application/pdf, application/zip, application/gzip, audio/mpeg, audio/wav, application/ogg, video/mp4, video/webm, text/plain, application/octet-stream: list one of those (text/plain is any text, such as CSV, JSON or HTML, so check the rest in Validate)` |
| a `Dimensions` with no `MaxWidth` or `MaxHeight`, a minimum over its maximum, another signature, or an `Accept` that is not only `image/png`, `image/jpeg` and `image/gif` | `NewListing.Form.Cover: Photo.Dimensions returns MaxWidth 0 and MaxHeight 0; both are the most pixels an image may have, and both are needed because a small file can declare a huge image (a decompression bomb)` |
| an `Accept` entry that is not `type/subtype` or `type/*`, an empty list, or `*/*` | `NewListing.Form.Cover: Photo.Accept returns "image"; an entry is a media type such as image/png or image/*` |
| a `MaxSize` under 1 or over the route's given `MaxBody` | `NewListing.Form.Cover: Photo.MaxSize returns 0; it is the most bytes of the file, and at most MaxBody` |
| `Accept` or `MaxSize` with another signature | `NewListing.Form.Cover: Photo.MaxSize is func() int; it must be func() int64, the most bytes of the file` |
| a file type with fields besides the embedded `FormFile` | `NewListing.Form.Cover is a Photo with fields besides the embedded FormFile; a file type is a FormFile or a struct whose only field is an embedded FormFile` |
| more than 8 lists, files included | `NewListing.Form.Gallery has more than 8 lists` |
| a multipart `Form` on a GET, HEAD or DELETE route, beside a `Body`, or beside an `Upload` | the rows of [`Form`](#form) |

`Limits.UploadMemory`, `MaxFieldBytes` and `MaxFormBytes` below zero, and a `Limits.UploadDir` that does not exist or cannot be written, are refused by `New` (see [`Limits`](./app.md#limits)). A spill directory on tmpfs is not refused: the start-up log warns that a file written there is memory.

Allocations: 3 a request, as for an Upload, plus 2 for each file kept in memory (its record and its bytes) and 1 more for the second and later files of a list; a file spilled to disk costs about 10 more (the temporary file's name and descriptor). The text fields cost nothing when the body arrived with its head and one allocation each when it did not. A typed JSON request still allocates 2 ([ADR 0003](../adr/0003-the-trade-budget.md)).

Guide: [forms and uploads](../guide/forms-and-uploads.md). Decision: [ADR 0044](../adr/0044-the-body-type-decides-how-a-body-is-read.md).

### `FormFile`

```go
type FormFile struct {
	Name        string
	FileName    string
	ContentType string
	Sniffed     string
	Size        int64

	// Has unexported fields.
}
```

FormFile is one file received in a multipart [`Form`](#a-multipart-form), and the type a named struct embeds when the field must say what it accepts. Three methods on that type state what a file must be, each checked on the file's content and never on the name or the type the client sent: `Accept() []string` lists the media types the content may be (`image/png`, `image/*`; the first bytes are sniffed, and an entry bites cannot tell apart is refused at Registration, see [`SniffedTypes`](#sniffedtypes)); `MaxSize() int64` is the most bytes of the file; `Dimensions() Dimensions` bounds the pixels of a PNG, JPEG or GIF ([`Dimensions`](#dimensions)). A bare `FormFile` accepts any type and has no `MaxSize`, so the route must be given `MaxBody`. `Name` is the form field the file was sent under, `FileName` and `ContentType` are what the client sent, as data (`FileName` is never a path, the framework never opens it, and `ContentType` is never checked), `Sniffed` is the media type of the first bytes of the file (one of `SniffedTypes`: `image/png` for a PNG whatever the client declared, `text/plain` for bytes with no binary byte such as a CSV, JSON, HTML or SVG file, `application/octet-stream` for the rest and for an empty file; empty only on the zero `FormFile`), and `Size` is the bytes actually received, not declared.

A file that breaks a rule is a 400 at its field (`body.cover`) saying what was found; one over `MaxSize` is a 413. A file whose content `Accept` does not list is never kept, in memory or on disk: it is refused on its first 32 KiB and the rest is discarded as it arrives. A `Dimensions` is checked once the file is received. [ADR 0044](../adr/0044-the-body-type-decides-how-a-body-is-read.md) decides it.

A FormFile is valid only while the handler runs. After it returns, `Open` and every reader from it fail with [`ErrUploadClosed`](#erruploadclosed), in memory or on disk, so a goroutine that kept one fails the same way for a small file and a large one and never reads another request's bytes ([ADR 0008](../adr/0008-no-pooled-object-reaches-the-user.md)); a handler that wants the file after it returns copies it first. The zero FormFile (an `Opt` that was not sent) holds no file and its `Open` fails.

### `FormFile.Open`

```go
func (f FormFile) Open() (io.ReadSeekCloser, error)
```

Open returns an independent reader over the file each time it is called. Copy the file out in the handler (to a store, to a decoder): the reader fails with `ErrUploadClosed` once the handler has returned. A file never opened costs only the descriptor's close.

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

### `Dimensions`

```go
type Dimensions struct {
	MaxWidth  int
	MaxHeight int
	MinWidth  int
	MinHeight int
}
```

Dimensions bounds the pixels of an image in a file field: it is what the method `Dimensions() Dimensions` of a file type returns (see [`FormFile`](#formfile)). Only the image's header is read for its size, never a pixel, so a small file that declares a huge image (a decompression bomb: 60000 by 60000 pixels in a few dozen bytes) is refused before anything is allocated for it. `MaxWidth` and `MaxHeight` are required and at least 1: a bound left out is a bomb let in, so zero is a refusal at Registration and not "no limit". `MinWidth` and `MinHeight` are zero or more, zero being no minimum, and at most their maximum. It applies to PNG, JPEG and GIF, the formats whose size the standard library reads (WebP is not among them), so `Accept` must list only `image/png`, `image/jpeg` and `image/gif`.

<!-- compiles: decls -->

```go
type Portrait struct{ bites.FormFile }

func (Portrait) Accept() []string { return []string{"image/png", "image/jpeg"} }
func (Portrait) MaxSize() int64   { return 2 << 20 }
func (Portrait) Dimensions() bites.Dimensions {
	return bites.Dimensions{MaxWidth: 2048, MaxHeight: 2048, MinWidth: 64, MinHeight: 64}
}
```

A mistake is a 400 at the field: `the image is 5000 pixels wide, at most 2048 are allowed` (also `high`, and `at least 64 are required`; the first bound broken is the one named), or `the image header cannot be read: the file is not a valid image/png`. A file with `Dimensions` costs 5 allocations more than one without ([ADR 0003](../adr/0003-the-trade-budget.md)). Decision: [ADR 0044](../adr/0044-the-body-type-decides-how-a-body-is-read.md).

### `SniffedTypes`

```go
func SniffedTypes() []string
```

SniffedTypes returns, in a slice of the caller's own, every media type [`FormFile.Sniffed`](#formfile) and [`SniffMediaType`](#sniffmediatype) can name, and so every type an `Accept` may list (and every major type of one followed by `/*`): image/png, image/jpeg, image/gif, image/webp, image/bmp, image/x-icon, image/avif, image/heic, application/pdf, application/zip, application/gzip, audio/mpeg, audio/wav, application/ogg, video/mp4, video/webm, text/plain, application/octet-stream. It is the list a refusal of an `Accept` prints. SVG, HTML, CSV and JSON are not on it: they are text and sniff as `text/plain`, so a file a browser would run is never taken for an image.

### `SniffMediaType`

```go
func SniffMediaType(r io.Reader) (string, io.Reader, error)
```

SniffMediaType names the media type of the first bytes of `r` (at most 512 are read) and returns a reader that yields all of `r` again: the bytes read, then the rest. It is what an [`Upload`](#upload) handler uses to check a part before it stores it, with the sniffer a `FormFile`'s `Accept` uses; the type is one of [`SniffedTypes`](#sniffedtypes). Only the first 512 bytes are buffered, never the file. A read error is returned with `application/octet-stream` and a reader that yields what was read before it.

<!-- compiles: decls -->

```go
// store stands for storage.Store.Put.
func portraitUpload(store func(r io.Reader) error) func(context.Context, struct{ Body bites.Upload }) (bites.NoContent, error) {
	return func(ctx context.Context, in struct{ Body bites.Upload }) (bites.NoContent, error) {
		return bites.NoContent{}, in.Body.Each(func(part bites.Part) error {
			typ, whole, err := bites.SniffMediaType(part)
			if err != nil {
				return err
			}
			if typ != "image/png" {
				return bites.BadRequest("the avatar must be a PNG")
			}
			return store(whole)
		})
	}
}
```

Decision: [ADR 0044](../adr/0044-the-body-type-decides-how-a-body-is-read.md).

## Methods a type can declare

Two optional methods change how a type is read. Neither is an exported name of the package: they are conventions Registration looks for by reflection, once, when the route is added.

### WireNames method

A struct used as a `Path`, `Query`, `Header` or `Cookie` section, or a `Form` section, may have the method `WireNames() map[string]string`, which renames fields on the wire by Go field name, replacing what the naming policy would give them ([ADR 0011](../adr/0011-one-naming-policy-for-wire-names.md)). It is how a query parameter called `p` or `per-page` is read into a field with a Go name. A JSON body does not use it: the codec names JSON members by the naming policy alone. In a section made of embedded structs each struct's `WireNames` names its own fields, the section's own wins for a field both name, and a method only promoted from the one embedded struct that has it is that struct's, not the section's. Each key must name a field of the struct whose method gives it; one that does not is a Registration panic, a row of the refusal table:

```text
GET /x: StaleNamesIn.Query.WireNames names Gone, which is not a field
```

<!-- compiles: decls -->

```go
type ListQuery struct {
	Page    int
	PerPage bites.Opt[int]
}

func (ListQuery) WireNames() map[string]string {
	return map[string]string{"Page": "p", "PerPage": "per-page"}
}

type ListPage struct {
	Query ListQuery
}
```

### Defaults method

A struct used as a `Query`, `Header` or `Cookie` section, or as a `Form` section, may have the method `Defaults() map[string]string` (so the section is a named type: an inline `Query struct{...}` has no methods), which says by Go field name what an omitted field means, written as a client would send it ([ADR 0041](../adr/0041-presence-is-a-type.md)). The field stays a plain `T`: the handler reads `in.Query.Limit` and never sees an absence, the field is no longer required, and the API document gives the parameter `required: false` and `default` in its schema, from the same entry. Each entry is decoded at Registration by the field's own text decoder, so a default is held to the field type's `Range`, `Length`, `Values`, `Pattern` and `Check`, and the same decoder fills the field on each request that omits it. A field sent with a bad value (`?limit=x`, `?limit=`) is a 400 and does not fall back to its default, and `Validate` runs after the defaults are in. In a section made of embedded structs each struct's `Defaults` states its own fields' defaults and the section's own wins for a field both name, so two routes may share one `Paging` and differ in `Limit`. A field the method does not name is as required as ever. A default for a path parameter, an `Opt`, a list or a comma-separated list is refused, so is a `Defaults` method on the Input itself (the section's type must be named to carry one), and so is a `Defaults` method on a type read as a JSON `Body`. Each is a Registration panic, a row of the refusal table:

| Mistake | Message (after the route label) |
|---|---|
| an entry naming no field | `DefTypoIn.Query.Defaults names Lmit, which is not a field of defTypoQuery (its fields: Limit)` |
| a path parameter | `DefPathIn.Path.ID has a default, but a path parameter is always present` |
| an `Opt` | `DefOptIn.Query.Limit is an Opt and has a default: a default removes the absence an Opt exists to report, so make it a plain int` |
| a list or a comma-separated list | `DefListIn.Query.Tags is a list and has a default: a list default would be one slice shared by every request or a copy made for each, so a list has none` |
| a value its type refuses | `DefRangeIn.Query.Limit has the default "500", which its own type refuses: expected an integer between 1 and 100` |
| on the Input, not a section's type (and `WireNames` likewise) | `InputDefaults has a Defaults method, but Defaults is read on a section's own type, and the Input is not one: declare the section as a named type (type listQuery struct{ ... }, then Query listQuery) and give that type the method, since an inline Query struct{ ... } cannot carry a method` |
| a JSON `Body` | `DefBodyIn.Body: defBodyType has a Defaults method, but a JSON Body does not read it: use Opt[T] and Or in the handler, or a Form section, whose fields are read like a Query` |

A default costs no allocation for a built-in type and what a sent value costs for a `TextUnmarshaler`. Nothing here is dynamic: a default that depends on the clock or on another field is an `Opt` the handler resolves.

<!-- compiles: decls -->

```go
type PageLimit int

func (PageLimit) Range() (min, max int64) { return 1, 100 }

type SortKey string

func (SortKey) Values() []SortKey { return []SortKey{"risk", "due"} }

type PagedQuery struct {
	Limit PageLimit
	Sort  SortKey
	Q     bites.Opt[string]
}

func (PagedQuery) Defaults() map[string]string {
	return map[string]string{"Limit": "50", "Sort": "risk"}
}
```

### Values method

A named string type with the method `Values() []T` (or `Values() []string`) is an enum: a text value or a JSON string is accepted only when it is one of the listed values, and anything else is a 400 whose message lists them (`expected one of: active, banned`); the API document gives the schema an `enum` ([ADR 0042](../adr/0042-text-values-are-decoded-by-type.md)). `Values` is called once at Registration on a zero receiver, so it must not depend on the receiver's value. A `Values` with another signature, or one that returns no value, is a Registration panic:

```text
GET /x: BadEnum.Query.Kind: bites_test.emptyKind: Values returned nothing, so no request could ever be valid
```

On output the list is advisory: a handler may return a value outside it, and it is written as it is.

<!-- compiles: decls -->

```go
type Status string

func (Status) Values() []Status { return []Status{"active", "banned"} }

type SetStatus struct {
	Path struct{ ID int64 }
	Body struct{ Status Status }
}
```

## Body and upload options

These are `RouteOption` values: given to a route they apply to it, given to a `Group` they apply to every route in it, and the innermost wins. A value that cannot work panics where it is written: `POST /x: MaxBody(0) is not a limit: it must be a positive number of bytes`, `group "/g": BodyTimeout(0s) is not a limit: it must be a positive duration`.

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

### ServerOnly method

A tagged union may have the optional method `ServerOnly() []string`, on the value receiver, which returns the Go names of the variants that only the server carries:

```go
func (ServerFrame) ServerOnly() []string { return []string{"Ref"} }
```

The case is a family's reference: a message too large for its broker is published as a variant (`Ref`) that the `Resolve` of [`realtime.TopicsOptions`](./realtime.md#realtimetopicsoptions) turns back into the message on each instance. A server-only variant is left out of the API document (the `oneOf` of every direction), a client that sends its tag is told `expected one of:` the others, `Socket.Send` of a value that holds it returns an error naming the union, the tag and the field and sends nothing (`the union ServerFrame has its server-only variant ref (field Ref) set, which is never sent to a client`), a [`realtime.Topics`](./realtime.md#realtimetopics) does not send it to its Sockets or readers (it logs a Warn naming the topic and the variant, and its `Listen` functions still get it), and an HTTP answer that holds it is a 500 with the reason logged. A Topics' payload codec writes and reads it as any variant, so it crosses the broker. The zero value is no method: every variant is the clients'. Allocations: none per request, and no step for a type with no union or a union with no method. Refused at Registration, each naming the union:

| Mistake | Message |
|---|---|
| `ServerOnly` on `*T` | `T declares ServerOnly on *T, but the codec holds a T: declare it on the value receiver, func (T) ServerOnly() []string` |
| a name that is not a variant | `strayServerOnlyFrame.ServerOnly names Rfe, which is not a variant of strayServerOnlyFrame (its variants: Join, Ref): name a field that is an Opt of a variant` |
| a name twice | `T.ServerOnly names Ref twice: name each variant once` |
| every variant named | `T.ServerOnly names every variant (Join, Ref), so no client could be sent or send any: leave at least one out` |

Decision: [ADR 0083](../adr/0083-a-json-value-of-several-kinds-is-a-tagged-union-of-opt-variants.md).

### `AcceptUnknownMembers`

```go
func AcceptUnknownMembers() RouteOption
```

AcceptUnknownMembers lets a JSON body (or a `Form` body) carry members the Body type does not have; by default each is a 400 naming it. The unknown member is ignored. On a group it applies to every route of the group.

Decision: [ADR 0015](../adr/0015-json-is-our-own-codec-on-jsontext.md).

### `RejectUnknownQueryKeys`

```go
func RejectUnknownQueryKeys() RouteOption
```

RejectUnknownQueryKeys makes a request to this route a 400 when its query holds a key the `Query` section does not name. By default such a key is ignored, so a misspelled filter (`?knid=government`) returns every row and looks like one that worked. The error is located `query.<key>` with the sentence `unknown query parameter` followed by what the route accepts, is listed with the other errors, and appears once however many times the key is repeated; only the key, cut to 64 bytes, is echoed, never the value. The rest of the message names the nearest declared key when one is near (`; did you mean "user_access_id"?` for `userAccessId`, `user-access-id` or a one-letter slip; `knid` names `kind`) and then lists the declared keys, the first eight and `, and N more` (`; this route takes user_access_id, limit`), or says `; this route takes no query parameters` for a route with no `Query` section; the whole entry is `{"location":"query.account_id","message":"unknown query parameter; this route takes user_access_id, limit"}`. The names are the route's own, and its `Use` middleware has already run, so a client that sign-in refuses never reads them. The hint is built on the error path only. A broken percent-encoding in a key is a 400 at `query`. A route with no `Query` section takes no query at all. Header and cookie names are not checked. On a group it applies to every route of the group, and the innermost option wins. The check costs no allocation on a request that passes.

Decision: [ADR 0042](../adr/0042-text-values-are-decoded-by-type.md).

### `AcceptUnknownQueryKeys`

```go
func AcceptUnknownQueryKeys() RouteOption
```

AcceptUnknownQueryKeys lets this route ignore query keys its `Query` section does not name, which is what a route does by default. It is the way out of [`WithRejectUnknownQueryKeys`](./app.md#withrejectunknownquerykeys) or of a group's `RejectUnknownQueryKeys` for the route that must tolerate tracking parameters it did not ask for.

### `MaxBody`

```go
func MaxBody(n int64) RouteOption
```

MaxBody sets the most bytes of request body this route (or every route of this group) reads; over it is a 413, before `100 Continue` when the `Content-Length` says so, and when the `n+1`th byte arrives for a chunked body. It must be positive. The default is `Limits.MaxBody`, 1 MiB. It is required for an Upload or a BodyReader route, and for a multipart Form whose most cannot be derived from its types ([`Form`](#a-multipart-form)); a multipart Form that can be derived from is given the sum of its files' `MaxSize`, its text and its parts' framing when no `MaxBody` is given, and a smaller one is refused.

Decision: [ADR 0024](../adr/0024-limits-are-on-by-default.md).

### `BodyTimeout`

```go
func BodyTimeout(d time.Duration) RouteOption
```

BodyTimeout sets how long this route (or every route of this group) waits for its whole body; over it is a 408 and the connection is closed. It must be positive. The default is `Limits.BodyTimeout`, 30 s, unless `MaxBody` makes `max(30 s, MaxBody / 128 KiB/s)` longer: that is the default of every route with a request body, an Upload and a BodyReader included, so a route with `MaxBody(8 MiB)` waits 64 s. The start-up log names a route whose timeout was derived.

### `Decompress`

```go
func Decompress(decoders ...Decoder) RouteOption
```

Decompress makes this route (or every route of this group) decode a request body that arrives with `Content-Encoding`, with the [`Decoder`](./app.md#decoder)s it lists, or gzip alone when it lists none. The decoded body is what the handler's `Body` section reads, and its size is counted against [`MaxBody`](#maxbody), never the compressed size: a body that expands past the limit is a 413 at the limit (`the body is over the 1024 bytes this route reads once decoded from gzip`), whatever its ratio. Several codings (`Content-Encoding: gzip, br`) are undone last first; `identity` is skipped; a coding is matched without regard to case.

A body sent in a coding the route does not list is a 415 that names the codings it accepts, with them in `Accept-Encoding` (`this route does not decode Content-Encoding: br; it accepts gzip, or an uncompressed body`), and a body that is not valid in its coding is a 400 (`the body is not valid gzip`). Without `Decompress`, [`WithDecompression`](./app.md#withdecompression) or a group's, a request with a `Content-Encoding` other than `identity` is a 415 that says so (`this route does not decode a body sent with Content-Encoding: gzip; send it uncompressed`): compressed bytes are never handed to a JSON decoder. The innermost option wins.

It covers a JSON, `Raw` and `[]byte` Body and a urlencoded `Form`. A multipart `Form`, `Upload` or `BodyReader` is a stream the framework does not decode, and `Decompress` on its route is a Registration panic (`a compressed multipart Form, Upload or BodyReader body is not supported`) (an app-wide `WithDecompression` leaves such a route alone). A nil Decoder, a `Coding` that is not a lowercase token (or is `identity` or `*`) and a coding listed twice are refused naming the option. It costs nothing for a request without `Content-Encoding`: one scan of the head's headers for the name; a compressed request allocates its decoded body, which is the heap's and not pooled.

Decision: [ADR 0044](../adr/0044-the-body-type-decides-how-a-body-is-read.md).

### `MaxParts`

```go
func MaxParts(n int) RouteOption
```

MaxParts sets the most parts one upload on this route (or on each Upload route of this group) may have; more is a 413. The default is 128. `n` must be positive. It has no effect on a route whose Body is not an Upload.

### `MaxInFlight`

```go
func MaxInFlight(n int) RouteOption
```

MaxInFlight bounds the uploads of this route (or of each Upload route of this group, counted per route, not across the group) running at once. The counter is checked after the head and before `100 Continue`, and a request over it is answered 503 with `Retry-After` and the connection closed, so the client never sends the body. `n` must be positive. There is no default, because one would turn away legitimate traffic; the start-up log says `unlimited` for an Upload or BodyReader route without it. It has no effect on a route whose Body is not an Upload or a BodyReader.
