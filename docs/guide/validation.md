# Validation

**Check a request with `validate` tags on the Input's fields and a `Validate` method across them, and read every mistake in one 400.**

**Reference:** [Rule tags](../reference/input.md#rule-tags) · **Design:** [Request input](../design/request-input.md)

Types refuse what is the wrong kind of value. A field's tags carry the rules for one value. A `Validate` method carries the rules across fields.

## Rules on a field

A field's rules are its `validate` tags, in go-playground/validator's words. Decoding checks them wherever the field decodes. Registration parses the tags once. See [the full list](../reference/input.md#rule-tags).

<!-- compiles: decls -->
```go
type Booking struct {
	Guests int `query:"guests" validate:"min=1,max=6"`
	Body   struct {
		Room    string            `validate:"min=3,max=40" example:"Sea view"`
		Guest   string            `validate:"min=1"`
		Contact string            `validate:"email" example:"ada@example.com"`
		Price   float64           `validate:"min=0.01,max=1000000"`
		Tags    []string          `validate:"min=1,max=8,unique,dive,max=32"`
		Kind    string            `validate:"oneof=single double suite"`
		Meta    map[string]string `validate:"max=20"`
		Ref     uuid.UUID
		Cap     int64 `validate:"min=1"`
		Start   time.Time
		End     time.Time
	}
}
```
| Tag | Meaning |
|---|---|
| `min=3,max=40` | on a string, its length in characters; on an integer or a float, its value; on a list or a map, how many items or members |
| `len=4` | an exact length or count |
| `gt=0`, `lt=1` | a float bound that excludes the value |
| `multipleof=5` | a whole multiple of a step |
| `oneof=admin member` | the only values a string or an integer may hold, separated by spaces and unquoted |
| `unique` | no item of a list repeats |
| `dive` | applies the rules after it to each item of a list or each value of a map |
| `email`, `url`, `uri`, `uuid`, `hostname`, `ipv4`, `ipv6`, `ip`, `date`, `datetime` | a string's format |
| `readonly` | a `Body` member only the server sends |
| `pattern:"^[a-z0-9-]+$"` | a regular expression a string matches |
| `example:"Ada"` | the value the API description shows |

The rule sits beside the field it bounds, so one look at the Input says what a request may hold.

- A field with rules works in a path, query, header, cookie, JSON body or `Form`, and inside `Opt`, `Null` and lists. An `Opt[T]`'s rules are about its `T`.
- The `Body` field's own tag bounds the whole body: `Body []Item` with `validate:"max=100"`.
- The API description states each rule beside the field: `minLength` and `maxLength`, `minimum` and `maximum`, `exclusiveMinimum` and `exclusiveMaximum`, `multipleOf`, `enum`, `minItems` and `maxItems`, `uniqueItems`, `minProperties` and `maxProperties`, `pattern`, `format`, `readOnly` and `examples`. See [The OpenAPI document](./openapi.md).

### Lists and maps

A bound stops a list early.

- In a JSON body, the items past a list's `max` are skipped without being stored.
- In a query or form, the values are counted before the list is allocated.
- A map's members past its `max` are skipped unstored too.

So the bound is also a limit on what one request can make the server hold. The 400 has one entry, at the list's location (`body.tags`), whatever the list held.

### Floats

A float is compared as its own type, and a step with a tolerance.

- `multipleof=0.01` on a float is checked by division with a tolerance a few units in the last place wide, so `0.3` is a multiple of `0.1`.
- Money that must be exact is whole cents in an `int64` with `multipleof`.
- An integer has no exclusive bound: write `min=1`.
- A `uint*` takes `min`, `max`, `multipleof` and `oneof`, up to 9223372036854775807.
- A side is stated once, so `gt` beside `min` is refused.

### UUIDs

A UUID is already a type. A `uuid.UUID` field (the Go 1.27 standard library package `uuid`) decodes in every place a value is read, answers `expected a UUID` with the rule `type`, and is stated as `format: uuid`.

- It accepts what the standard library parses, which includes the `urn:uuid:` form and 32 digits without hyphens.
- For only the 36-character form, use a string field with `validate:"uuid"`.
- For a uuid type from a module, see [`TextFormat`](../reference/app.md#textformat).

### Patterns

The API description states a `pattern` tag as `pattern`, which a client reads as an ECMA-262 expression. A pattern is checked in a subset both ends read the same.

- The match is unanchored in both, so write `^` and `$` when the whole value must match.
- The tag is a quoted Go string, so a backslash is written twice: `pattern:"^\\d+$"`.
- The failure is `must match the pattern` with the rule `pattern`. It holds neither the client's value nor the expression.
- Registration refuses the constructs the two engines disagree about, and names the construct: a flag such as `(?i)`, `\s`, `.`, `\A`, `\z`, a POSIX class, `\pL` and the rest listed under [pattern tag](../reference/input.md#pattern-tag).
- Write `[ \t\n\r\f]` for a space, `[^\n\r]` for any character, and `\p{L}` for a letter.

### Messages

A value that fails is a decoding error at its location. The sentence is fixed and never contains what the client sent:

- `must be between 3 and 40 characters`
- `expected an integer between 1 and 6`
- `expected a number between 0.01 and 1000000`
- `must be an email address`
- `must have between 1 and 8 items`
- `must have at least 1 item`
- `must have at most 20 members`
- `repeats an earlier item`
- `expected a number greater than 0`
- `expected a multiple of 0.01`
- `expected one of: single, double, suite`
- `must match the pattern`
- `is set by the server: leave it out`

A non-number keeps the base type's sentence, `expected an integer`. Length is counted in characters (Unicode code points), as JSON Schema counts it.

### One type, one set of rules

Every field of one named type carries the same rules. A field that leaves the tag out is refused at Registration:

<!-- compiles: decls -->
```go
type Name string

type CreateSpace struct {
	Body struct {
		Name Name `validate:"min=1,max=64"`
	}
}

type PauseSpace struct {
	ID   int64 `path:"id"`
	Body struct {
		Opt bites.Opt[struct {
			Note Name // no rule: refused
		}]
	}
}
```

```text
the fields of type main.Name carry different rules, so one accepts a value another refuses: put the same validate and pattern tags on each, or check the value in an UnmarshalText of main.Name and drop the tags; a field whose rules differ on purpose takes another type (plain string, or a type of its own)
	POST /spaces: CreateSpace.Body.Name (body.name): validate:"min=1,max=64", registered at main.go:31
	POST /spaces/{id}/pause: PauseSpace.Body.Opt.Note (body.opt.note): no rule, registered at main.go:32
```

- `validate` and `pattern` rules are compared, in any order, and the rules after `dive` for a list of the type.
- Presence (`Opt`, `Null`), `default`, `example` and `readonly` are not compared.
- Every place counts: path, query, header, cookie, `Form`, `Body` at any depth, a WebSocket message.
- `string`, `int`, an unnamed type, a type that checks itself and the framework's own types are not compared.
- A field whose rules differ on purpose takes another type: `string`, or a type of its own.

### Types that check themselves

A type that checks itself decodes itself. A rule no tag states (a checksum, a normalised form) is the type's `UnmarshalText`. Decoding calls it, and a failure is a 400 naming the field, `expected a valid value of type main.IBAN`, without the client's value.

A domain type that checks itself in `UnmarshalText` shares its rule across every field of that type, so it takes no tag and is never compared. For a type in many fields, it is the one place the rule lives. Its limits do not appear in the API description: the document calls it a plain string.

A rule across fields is the Input's `Validate`, below.

## Checking a rule across fields

An Input may have a `Validate() error` method. It runs after every field has decoded without an error. It is where "the end is after the start" lives, because that needs two fields.

- Declare it on the Input's pointer receiver, so it runs on the Input the framework holds and the pointers it takes are into that Input.
- Report each mistake with [`Invalid`](../reference/errors.md#invalid), which takes the address of the field that is wrong and a message.

<!-- compiles: decls -->
```go
func (in *Booking) Validate() error {
	var errs []error
	if !in.Body.End.After(in.Body.Start) {
		errs = append(errs, bites.Invalid(&in.Body.End, "must be after body.start"))
	}
	if in.Body.Cap < int64(in.Guests) {
		errs = append(errs, bites.Invalid(&in.Body.Cap, "must be at least query.guests"))
	}
	return errors.Join(errs...)
}

func book(ctx context.Context, in Booking) (bites.NoContent, error) {
	return bites.NoContent{}, nil
}
```
<!-- compiles: body -->
```go
app.Public().Post("/bookings", book)
```
`errors.Join` of nothing is nil, so a request that passes is not slowed down. Each located error is answered in the same 400 as a decoding mistake, in the order you returned them:

```http
POST /bookings?guests=5 HTTP/1.1
Content-Type: application/json

{"room":"suite","guest":"Ada","contact":"ada@example.com","price":120,"tags":["sea"],"kind":"suite","meta":{},"ref":"6f1c2a9e-4b7d-4c3e-9a51-0d2f8e7b6a14","cap":4,"start":"2026-05-02T10:00:00Z","end":"2026-05-01T10:00:00Z"}

HTTP/1.1 400 Bad Request
Content-Type: application/problem+json

{"title":"Bad Request","status":400,"detail":"body.end: must be after body.start (and 1 more)","errors":[{"location":"body.end","message":"must be after body.start"},{"location":"body.cap","message":"must be at least query.guests"}]}
```

A located error wrapped with `%w` is found too.

### Locations

`Invalid` finds the location from the field's address. It is the wire location the decoder itself would give, so a rename of the field or of its tag cannot leave a stale string behind.

- `path.id`, `query.guests`, `header.X-Token`
- a member of a `Form`: `form.title`
- `body.end`, a member of a nested struct, or an element of a list: `&in.Body.Lines[2].Qty` is `body.lines[2].qty`

The message is a format with arguments, as `fmt.Sprintf` takes them: `bites.Invalid(&in.Body.Cap, "must be at least %d", in.Guests)`.

A pointer that is not into the Input is a mistake of the code. It is answered **500** with the reason logged, never a 400 with a location that points nowhere. `Invalid(&local, ...)`, or a pointer into a copy, is the usual cause.

### From a handler, Provider or middleware

A handler, a Provider or a middleware holds a copy of the Input, not the Input `Validate` runs on. A field they find wrong after a lookup is named by its location, with [`InvalidAt`](../reference/errors.md#invalidat):

<!-- compiles-with: type Line struct{} -->
<!-- compiles: body returns (bites.Created[Line], error) -->
```go
return bites.Created[Line]{}, bites.InvalidAt("body.sku", "names no product") // a SKU the catalogue does not have
```

- `InvalidAt` takes the location in the names the client uses, and a message in the same format-and-arguments form.
- It is answered in the same 400 as a decoding mistake.
- The framework cannot check the location it is given, so write it as the wire location the problem+json prints.
- A [`FieldError`](../reference/errors.md#fielderror) is what both return.

### A rule for a custom check

A located error carries no `rule` unless you give one. `WithRule` adds a code, so a client branches on it instead of the English message:

<!-- compiles: body returns (bites.Created[Line], error) -->
```go
return bites.Created[Line]{}, bites.InvalidAt("body.sku", "names no product").WithRule("unknown_sku")
```

```text
{"location":"body.sku","message":"names no product","rule":"unknown_sku"}
```

- It works on `Invalid` and `InvalidAt`, and a second call replaces the first.
- A name is 1 to 64 bytes of lower-case letters, digits and underscores, starting with a letter. Any other panics at the call.
- A name the framework uses (`length`, `range`, `required` and the rest) panics too: a client reads those with bounds your check does not send.

## What runs when

Decoding runs first, `Validate` runs only on a fully decoded Input, and the handler runs last. See [Routing](./routing.md#the-order-a-request-goes-through).

1. Every field is decoded, and each value's rule tags are checked with it. A mistake of type, presence or rule is collected, and the 400 lists them all.
2. If decoding found none, `Validate` runs once, on the Input.
3. If it returned none, the handler runs.

So `Validate` never sees a half-filled Input. A request with `"room":"x"` and nine guests is answered with those two mistakes alone. The cross-field mistakes appear once they are fixed:

```http
POST /bookings?guests=9 HTTP/1.1
Content-Type: application/json

{"room":"x","guest":"Ada","contact":"ada@example.com","price":120,"tags":["sea"],"kind":"suite","meta":{},"ref":"6f1c2a9e-4b7d-4c3e-9a51-0d2f8e7b6a14","cap":4,"start":"2026-05-02T10:00:00Z","end":"2026-05-01T10:00:00Z"}

HTTP/1.1 400 Bad Request
Content-Type: application/problem+json

{"title":"Bad Request","status":400,"detail":"query.guests: expected an integer between 1 and 6 (and 1 more)","errors":[{"location":"query.guests","message":"expected an integer between 1 and 6","rule":"range","min":1,"max":6},{"location":"body.room","message":"must be between 3 and 40 characters","rule":"length","min":3,"max":40}]}
```

Each rule is named in its entry by a `rule` code, so a client can show the bounds in its own language:

| Code | Extra members |
|---|---|
| `length`, `range`, `items`, `members` | `min` and `max` |
| `range` with an excluded float bound | `exclusive_min` or `exclusive_max` |
| `multiple` | the step |
| `format` | a `format` member |

The other codes are `unique`, `pattern`, `values` and `readonly`. The errors of your own `Validate` carry no code. See [Errors](./errors.md#reading-a-400).

## Listing every error

The 400 lists up to **20 errors**, in order, and says when it cut the list. A client fixing a form wants every mistake in one round trip. Past 20 the list is cut and the answer carries `"truncated":true`.

Each entry has a `location` and a `message`. [Errors](./errors.md#reading-a-400) has the full shape.

## Returning a status instead of a located error

A `Validate` error with no located error in it is answered like a handler's error.

- `return bites.Conflict("sold out")` is a 409.
- Any other error is a 500 with no message, logged.

Use this for a rule that is not about a field. A check that needs the database is the handler's job, not `Validate`'s: `Validate` has no context and must not block.

## What is refused at Registration

A `Validate` that cannot be called is refused, naming the route, as is a rule tag that cannot work. Each of these is a row of the refusal table:

- a `Validate` whose type is not `func() error`;
- a `Validate` with a value receiver, because it would run on a copy and `Invalid(&in.Field, ...)` would point into the copy: write `func (in *Booking) Validate() error`;
- a `Validate` on a `Body` or a `Form` type, or on any type nested in one, which would never be called: only the Input's runs;
- a `validate` tag with a word that is not a rule (`mx` says `did you mean max?`), a rule that does not fit the field's type (`email` on an `int`), a malformed argument, or bounds that leave no value (`min=5,max=2`). The message names the field, the tag and what to write ([validate tag](../reference/input.md#validate-tag));
- a rule or a `pattern` on a pointer. The message names the type that takes the tag, such as `bites.Opt[string]` or `bites.Null[string]`;
- a `pattern` tag outside the subset RE2 and ECMA-262 read alike, or one that does not compile;
- an `example` tag the field's own rules refuse;
- a named type whose fields carry different rules across the app's Inputs, naming each field, its rules and its route's line ([One type, one set of rules](#one-type-one-set-of-rules));
- a field with a tag another framework reads for a rule or a place (`binding`, `minLength`, `query` and the rest, listed under [Coming from Fiber or Gin](#coming-from-fiber-or-gin)), because bites would ignore it and the rule would not hold. The same goes for a tag that describes, such as `doc`.

A rule written as a method (`Length`, `Range`, `Values`, `Check`) is not read, so write the tag. [`bites vet`](../reference/tools.md#bites-vet) reports such a method.

## What it does not do

A pattern outside the subset RE2 and ECMA-262 read alike is the type's own `UnmarshalText`. It can use anything Go's `regexp` reads, but the API description cannot state it.

Rules are not enforced on output. A response schema states only the format, the enum, `readOnly` and the example.

## Coming from Fiber or Gin

bites reads the `validate` tag of go-playground/validator, which Gin binds with and Fiber users reach for, in the same words. What bites leaves out is refused with the bites spelling, not ignored:

| Another framework | In bites |
|---|---|
| `gte`, `lte` | `min` and `max`: a bound is inclusive and has one word |
| `required` | dropped: a plain field is required, and an `Opt[T]` may be absent |
| `omitempty` | an `Opt[T]` |
| `eq` | `oneof` |
| `alpha`, `numeric`, `startswith` and their kin | a `pattern` |
| `eqfield`, `required_if` and the other rules across fields | the Input's `Validate` |

A field whose tag has another framework's key is refused too, with what to write instead:

- `binding`
- `uri`, `param`, `params` and `reqHeader`
- `minLength`, `maxLength`, `minimum`, `maximum`, `exclusiveMinimum`, `exclusiveMaximum`, `minItems`, `maxItems`, `format` and `enum`
- `required`
- `doc`, `description`, `deprecated`, `readOnly`, `nullable` and the rest of [Huma's](./coming-from-huma.md#validation-tags)

An answer and a WebSocket message are held to the same list. A type that decodes itself is not looked into. `json`, `db`, `gorm` and `yaml` are left alone.

```text
POST /users: CreateUser.Body.Name: validate:"required,min=3": required is not a rule bites reads: a plain field must be present and an Opt[T] may be absent, so drop required, and write min=1 to refuse an empty string or list
	registered at main.go:31
```

<!-- compiles: decls -->
```go
type Signup struct {
	Body struct {
		Name     string   `validate:"min=3,max=20" pattern:"^[a-z0-9_]+$"`
		Age      int      `validate:"min=18,max=130"`
		Role     string   `validate:"oneof=admin member"`
		Contact  string   `validate:"email"`
		Also     []string `validate:"max=5,dive,email"`
		Password string   `validate:"min=12,max=128"`
		Confirm  string
	}
}

func (in *Signup) Validate() error {
	if in.Body.Password != in.Body.Confirm {
		return bites.Invalid(&in.Body.Confirm, "must equal body.password")
	}
	return nil
}
```
## Where to go next

- [Errors](./errors.md): the 400 in full, and the answers you return on purpose.
- [Forms and uploads](./forms-and-uploads.md): the same rules in a `Form`.
