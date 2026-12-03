# A readability sweep of the whole public API

Taken on 2026-12-03 against the working tree at `7f6480f` (the third wave of the redesign), from the exported surface in `testdata/surface/*.txt`, the reference and guide pages, `examples/` and the generated skeleton in `cmd/bites/templates/`. Nothing here is built or measured; each item is a proposal for the owner to accept, change or refuse before v0.1.0 locks the API. It extends [`../readability.md`](../readability.md) (proposals R1 to R9), [`../redesign.md`](../redesign.md) (issues I1 to I112) and [`../target/API.md`](../target/API.md) (changes T1 to T22) rather than repeating them: where an item here is one of theirs, it says so and adds only what the sweep found. New items are numbered S1 onward.

**The test for every item.** A shape passes when a coding model that has read ordinary Go (the standard library, chi, echo, gin, Huma, sqlc, pgx, river, ozzo-validation, testify, scs) writes it right the first time, when it reads in one pass, when every mistake it can carry is still refused at Registration (or at start for the modules), and when the request path costs what it does now: 2 allocations for a typed JSON request ([ADR 0003](../../../adr/0003-the-trade-budget.md)). Familiarity is argued as principle 1 of [ADR 0077](../../../adr/0077-four-principles-in-the-order-they-win.md) argues it: a shape rare in the Go a model was trained on is a shape an agent gets wrong. Safety (principle 2) is never traded for it; where the familiar shape would lose a check, the item says so and proposes the nearest shape that keeps it.

**Labels.** "Today" quotes code that builds at this commit (skeleton, guide or example, with its file). "Proposed" is code that does not exist. A cost is "none" when nothing changes on the request path, "start-up" when it is paid at Registration or at start only, and "to measure" when a probe must give the number before the item is built.

**Where the reading cost sits, in one paragraph.** The handler shape, the sections and the refusals are already what typed Go HTTP code looks like (Huma, Connect). The cost is in five places: about 25 magic method names that turn one form into a type per field plus maps keyed by Go field names; the scope and app configuration, which has three spellings and 22 `With*` functions; the plumbing a framework usually owns (a session cookie carried by hand, a Location built by a closure, a Delete that counts rows, a `main` that wires signals, a grace period and listeners); provider and policy signatures with two unused parameters and a struct to carry one value; and tests written as `if r.Status != 201 { t.Fatalf(...) }`. The proposals below remove each, ranked by how much reading they save.

## 1. Inputs, sections and rules

### S1. One `Rules` method per struct replaces the 25 magic method names (R1, extended)

**Today** (built, `cmd/bites/templates/notes.go.tmpl`, `docs/guide/validation.md`, `docs/guide/forms-and-uploads.md`):

```go
type Title string

func (Title) Length() (min, max int) { return 1, 200 }

type Text string

func (Text) Length() (min, max int) { return 0, 10000 }

type NoteBody struct {
	Title Title
	Body  Text
}

type ListQuery struct {
	After bites.Opt[pg.Cursor]
	Limit pg.Limit
}

func (ListQuery) Defaults() map[string]string { return map[string]string{"Limit": "50"} }

type CoverPhoto struct{ bites.FormFile }

func (CoverPhoto) Accept() []string { return []string{"image/png", "image/jpeg"} }
func (CoverPhoto) MaxSize() int64   { return 5 << 20 }

// and in the handler: string(in.Body.Title), string(in.Body.Body)
```

**Why a model does not write it first.** The rule is read by method name, and the names are a private protocol of 25 words (`Length`, `Range`, `Items`, `Members`, `MultipleOf`, `ExclusiveMin`, `ExclusiveMax`, `Unique`, `CommaSeparated`, `Pattern`, `Format`, `Values`, `Check`, `Validate`, `WireNames`, `Defaults`, `Descriptions`, `DeprecatedFields`, `Example`, `Discriminator`, `ServerOnly`, `JSONSchema`, `Accept`, `MaxSize`, `Dimensions`, listed in `docs/reference/input.md`). No Go library a model has read uses method names on value types as validation; the shapes it knows are struct tags (go-playground/validator, Huma) and a rules function naming fields by pointer (ozzo-validation: `validation.ValidateStruct(&a, validation.Field(&a.Street, validation.Required, validation.Length(5, 50)))`). The second cost is conversions: every constrained field is a named type, so every handler writes `string(in.Body.Title)`. The third is the maps keyed by Go field names (`Defaults`, `WireNames`, `Descriptions`), which a rename leaves stale until Registration refuses them.

**Proposed.** Every struct that can decode (a section, a Body type, a Form, a WebSocket message, a union, a config struct of `modules/config`) may have one method, `Rules(r *bites.Rules)`, on the pointer receiver. Each line names a field by pointer and lists its rules. The vocabulary is ozzo-validation's where ozzo has the word, so the names a model already knows mean what it expects:

```go
type NoteBody struct {
	Title string
	Body  string
}

func (b *NoteBody) Rules(r *bites.Rules) {
	r.Field(&b.Title, bites.Length(1, 200))
	r.Field(&b.Body, bites.Length(0, 10_000))
}

type ListQuery struct {
	After bites.Opt[pg.Cursor]
	Limit int
}

func (q *ListQuery) Rules(r *bites.Rules) {
	r.Field(&q.Limit, bites.Min(1), bites.Max(200), bites.Default(50))
}

type NewListing struct {
	Title string
	Cover bites.FormFile
	Floor bites.Opt[bites.FormFile]
}

func (f *NewListing) Rules(r *bites.Rules) {
	r.Field(&f.Title, bites.Length(1, 120))
	r.Field(&f.Cover, bites.Accept("image/png", "image/jpeg"), bites.MaxSize(5<<20), bites.Dimensions(64, 64, 4096, 4096))
	r.Field(&f.Floor, bites.Accept("image/png", "image/jpeg"), bites.MaxSize(5<<20))
}
```

The mapping of the 25 names:

| Today | Proposed | Note |
|---|---|---|
| `Length` on a string type | `bites.Length(min, max)` | characters, as now |
| `Items` on a slice type, `Members` on a map type | `bites.Length(min, max)` | ozzo's `Length` counts a slice's or map's elements too: one word, three meanings by field type, each refused where it does not fit |
| `Range` (int or float) | `bites.Min(v)`, `bites.Max(v)` | ozzo's words; one bound can be stated alone, which `Range` could not |
| `ExclusiveMin`, `ExclusiveMax` | `bites.Min(0.0).Exclusive()` | ozzo's shape; an integer field refuses `Exclusive()` as now |
| `MultipleOf` | `bites.MultipleOf(0.01)` | |
| `Unique` | `bites.Unique()` | |
| `Pattern` | ``bites.Match(`^[a-z0-9-]+$`)`` | ozzo's word; a string, not a `*regexp.Regexp`, because the document needs the source and Registration checks the RE2 and ECMA-262 subset as now |
| `Format` | `bites.Format("email")` | the eight checked formats as now; any other name stays an annotation |
| `Check` | `bites.Check(fn)` with `fn func(T) error` | generic function, `T` inferred from `fn`; refused when `T` is not the field's type |
| `CommaSeparated` | `bites.CommaSeparated()` | on the field, which closes I22 (a redefined marker type lost the wire form in silence) |
| `Defaults` | `bites.Default(v)` | `v` is a Go value, checked against the field's type and its own rules at Registration; a `time.Duration` default is `bites.Default(5*time.Second)`, no longer the text `"5s"` |
| `WireNames` | `bites.Name("per_page")` | only in `Path`, `Query`, `Header`, `Cookie` and `Form`; a JSON Body is named by its `json` tag (S4) |
| `ServerOnly` on a union | `bites.ServerOnly()` on the variant's line | a pointer instead of a Go name in a string |
| `Example` | `bites.Example(v)` | |
| `Accept`, `MaxSize`, `Dimensions` on a `FormFile` wrapper | rule lines on a plain `bites.FormFile` field | no wrapper type per file kind; `MaxBody` of the route is still derived from them |
| `Descriptions`, `DeprecatedFields` | the field's doc comment and a `// Deprecated:` line, read by `bites-doc` (S5) | Go's own convention |
| `Values` (enum) | stays on the type | a named string type with its values is what a Go enum is; the type is the enum in every place it appears |
| `Discriminator` | stays on the type | the tag member is a property of the union type, not of one field |
| `JSONSchema` | stays on the type | it describes a type that writes its own JSON |
| `Validate` (on the Input) | stays, on the pointer receiver (S6) | cross-field rules |

**How the checks survive.** Registration makes a zero value with `reflect.New`, calls `Rules` once, and maps each pointer to a field by its offset from the struct's base address (a nested struct's field and an embedded struct's field have offsets too). It refuses, naming the `Rules` line (from `runtime.Caller` inside `r.Field`): a pointer that is not a field of the receiver (a local variable, a field of another struct, an element of a slice); a second line for one field; a rule that does not fit the field's type (`Length` on an `int`, `Min` on a string, `Accept` on a string, `Exclusive` on an integer); a default its own rules refuse or of the wrong type; `bites.Name` in a JSON Body; a rule on a field of a type that decodes itself. Everything the 25 methods were refused for today has a row in the new table. A struct with a method named `Rule` or `rules` or `Rules` of another shape is refused by the near-miss rule that exists now. Because `Rules` is never called per request, the decoder runs the compiled checks it runs today: **no allocation is added**, and the plain `string` field removes a conversion in every handler.

**What it costs.** A rule a named type carried everywhere (`Email` in six Inputs) is now written where the struct is declared. Two answers keep it written once: a struct shared by those Inputs (`Credentials` with its own `Rules`), or a domain type that checks itself in `UnmarshalText`, which is Go's own way and already decodes in every section. A helper function `func emailRules(r *bites.Rules, p *string)` is legal too. The cost is one Registration pass per struct; start-up only.

**ADRs.** [0021](../../../adr/0021-validation-is-a-method-and-a-few-constraint-types.md) revised (its Decision becomes "rules are lines of one method naming fields by pointer"; the method-per-rule position moves under "What was rejected", with this sweep and the Laravel comparison as the evidence), [0041](../../../adr/0041-presence-is-a-type.md) (defaults), [0011](../../../adr/0011-one-naming-policy-for-wire-names.md) (`WireNames`), [0083](../../../adr/0083-a-json-value-of-several-kinds-is-a-tagged-union-of-opt-variants.md) (`ServerOnly`), [0080](../../../adr/0080-configuration-is-a-module-that-fills-a-typed-struct-from-flags-environment-and-files.md) (config's `Defaults`), the refusal table of [0007](../../../adr/0007-mistakes-are-refused-at-registration.md).

**Considered and refused: rules as struct tags** (``Limit int `default:"50" minimum:"1" maximum:"200"` ``, Huma's shape, and `validate:"min=1,max=200"`, go-playground's). Tags are the most common shape in Go, but there are four dialects and a model mixes them; a tag is a string, so `minimum:"1O"` is found only by parsing; a tag cannot name a Go value (a `time.Duration` default, a `Check` function); and a tag survives a rename only because it sits on the field, which `Rules` gets from the pointer. The tags keep their refusal, with the message pointing at the `Rules` line to write.

### S2. Paging is an embedded section the database module ships

**Today** (built, `notes.go.tmpl` and `docs/guide/database.md`): every list route declares `After bites.Opt[pg.Cursor]`, `Limit pg.Limit`, a `Defaults` map for the limit, and passes both to `Fetch` by position:

```go
type ListQuery struct {
	After bites.Opt[pg.Cursor]
	Limit pg.Limit
}

func (ListQuery) Defaults() map[string]string { return map[string]string{"Limit": "50"} }

return allNotes.Fetch(ctx, h.db, in.Query.After, in.Query.Limit)
```

**Why a model does not write it first.** Two fields, a map and two positional arguments are what every list route repeats; a model writing its third list route copies them and gets the default's key or the argument order wrong.

**Proposed.** `pg.FeedQuery` and `pg.PageQuery` are structs with their own `Rules` (S1: `after`, and `limit` from 1 to 200, default 50), embedded in a Query section, and `Fetch` takes the struct:

```go
type ListNotes struct {
	Query struct{ pg.FeedQuery }
}

func (h *Notes) List(ctx context.Context, in ListNotes) (pg.FeedPage[Note], error) {
	return allNotes.Fetch(ctx, h.db, in.Query.FeedQuery)
}
```

An app that wants another default or maximum writes its own `Rules` line for `Limit` on the outer struct, which wins as embedded sections' methods win today. **Safety:** the same compiled checks; the embedded struct's wire names are `after` and `limit` as now. **Cost:** none. **ADRs:** [0099](../../../adr/0099-sql-is-declared-at-package-level-checked-against-the-database-and-read-into-structs-by-name.md), a paragraph.

### S3. A client-chosen sort is a rule line, not a type with a method and a type parameter

**Today** (built, `docs/guide/database.md`):

```go
type UserSort struct{}

func (UserSort) SortBy() pg.SortBy {
	return pg.SortBy{Unique: "id", Columns: []string{"name", "created_at"}}
}

var usersList = pg.NewSortedFeed[User, UserSort](`SELECT id, name, created_at FROM users WHERE org_id = $1`)

type ListQuery struct {
	Sort  pg.Sort[UserSort]
	After bites.Opt[pg.Cursor]
	Limit pg.Limit
}

func (ListQuery) Defaults() map[string]string { return map[string]string{"Sort": "-created_at", "Limit": "50"} }
```

**Why a model does not write it first.** An empty struct exists only to carry a method that returns a value, and its name is spelled three times. No Go library expresses a list of allowed values this way.

**Proposed.** The sort list is a value given to the feed, and the Query field is tied to it by a rule:

```go
var usersList = pg.NewSortedFeed[User](`SELECT id, name, created_at FROM users WHERE org_id = $1`,
	pg.SortBy{Unique: "id", Columns: []string{"name", "created_at"}})

type ListQuery struct {
	pg.FeedQuery
	Sort pg.Sort
}

func (q *ListQuery) Rules(r *bites.Rules) {
	r.Field(&q.Sort, usersList.Sorts(), bites.Default("-created_at"))
}
```

`Sorts()` returns a rule that lists the values for the decoder and the document, as `Values` does. **Safety:** a `pg.Sort` field with no rule naming its feed is refused at Registration (the type implements a small core interface, "a rule is required", that Registration checks for every field), and `Fetch` refuses a sort its feed did not list, as now. **Cost:** none. **ADRs:** 0099.

### S4. Wire names: the `json` tag in a Body, `bites.Name` elsewhere, and no unknown tag passes in silence (R7, corrected)

**Today.** readability.md's R7 says `json:"title"` is refused in a Body. It is not: `tags.go` refuses a `json` rename only on the text sections, and `docs/guide/requests.md` says a Body's `json` tag wins over the policy. What remains is that a text section's renamed field needs a `WireNames() map[string]string` keyed by Go name. The sweep also found a tag that is ignored in silence, taught by a guide (`docs/guide/forms-and-uploads.md:92`):

```go
Header struct {
	ContentType string `wire:"Content-Type"`
}
```

No code reads `wire`; the example works only because the canonical name is `Content-Type` anyway. An agent that copies it to name `X-Hub-Signature-256` gets a field that is never filled, and Registration says nothing.

**Proposed.** A Body's name is its `json` tag or the naming policy (as now, and what every Go developer writes). A text section's name is the policy or `bites.Name(...)` on its `Rules` line (S1). On the five text sections, **any tag key other than `json` (agreeing with the wire name), `doc` and `example` is refused**, naming the field and the `Rules` line to write; that closes `wire:` and every future invented key. A Body keeps leaving `db` and `gorm` alone, since a shared type carries them. The guide line is fixed with the change. **Cost:** none. **ADRs:** 0011, the tag rows of 0007's table.

### S5. Descriptions and deprecation come from doc comments only

**Today.** A field's prose comes from `Descriptions() map[string]string` or from `bites-doc`'s generated file; deprecation from `DeprecatedFields() []string` (I81, I82). Two spellings, one of them a map keyed by Go name.

**Proposed.** The field's doc comment is its description and `// Deprecated: use X` deprecates it, the convention of every Go package and of `go doc`. `bites-doc` (ADR 0072) is the one reader; it learns anonymous section structs (`Path struct{ ID int64 }`, whose fields carry comments in the source) and keeps lists, and the skeleton runs it from `go generate`, with a test that fails when the generated file is stale. `Descriptions` and `DeprecatedFields` are removed. **Safety:** the stale-file test replaces the map's key check. **Cost:** none on requests. **ADRs:** [0020](../../../adr/0020-descriptions-come-from-registration-and-later-from-doc-comments.md), [0072](../../../adr/0072-descriptions-are-generated-from-doc-comments-by-bites-doc.md).

### S6. A cross-field mistake names its field by pointer

**Today** (built, `docs/guide/validation.md`, `docs/guide/errors.md`):

```go
func (b Booking) Validate() error {
	var errs []error
	if !b.Body.End.After(b.Body.Start) {
		errs = append(errs, bites.Invalid("body.end", "must be after body.start"))
	}
	return errors.Join(errs...)
}
```

**Why a model does not write it first, and the hole.** The location is a hand-typed wire path that the guide admits nothing checks (I25); a rename or a naming-policy change leaves a stale location in a 400, which is the one thing a 400 is built never to do.

**Proposed.** `Validate` is declared on the pointer receiver, so the framework calls it on the Input it holds, and `bites.Invalid` takes a pointer into that Input:

```go
func (b *Booking) Validate() error {
	if !b.Body.End.After(b.Body.Start) {
		return bites.Invalid(&b.Body.End, "must be after body.start")
	}
	return nil
}
```

The framework maps the address to the field by its offset from the Input's base (the table Registration built for S1), so the location is the field's real wire name. A pointer that is not into the Input is a 500 naming the `Validate` method in the log (a programming mistake found by the first test that reaches it, as today's wrong string is not found at all). A handler that finds a mistake after decoding (the product id that names nothing) keeps the string form under its own name, `bites.InvalidAt("body.product_id", msg)`, and a location the route's Input does not have is logged as a warning and fails a `bitetest` test. **Cost:** on the failure path only; the address-to-location lookup is a search of the route's table, no allocation beyond the error itself. **ADRs:** 0021, [0012](../../../adr/0012-client-errors-are-400-problem-json.md).

### S7. An upload reads like `mime/multipart`

**Today.** `bites.Upload` has both `Each(func(Part) error) error` and `Next() (Part, error)`: two ways to read the parts.

**Proposed.** Keep one, named as the standard library names it: `NextPart() (Part, error)` returning `io.EOF` after the last part, as `multipart.Reader.NextPart` does, so the loop a model writes first is right. `Each` is removed. **Cost:** none. **ADRs:** [0044](../../../adr/0044-the-body-type-decides-how-a-body-is-read.md).

### S8. `NonEmpty`, `PositiveInt`, `PositiveInt64` go with S1

They are rule types that S1 turns into `bites.Length(1, ...)` and `bites.Min(1)`; keeping them is a second way to state one rule. **Cost:** none. **ADRs:** 0021.

## 2. Handlers and answers

### S9. A 201 is stated on the route, and the handler returns the plain value (R2, kept)

**Today** (built, `notes.go.tmpl`):

```go
func (h *Notes) Create(ctx context.Context, in CreateNote) (bites.Created[Note], error) {
	n, err := notesTable.Insert(ctx, h.db, Note{Title: string(in.Body.Title), Body: string(in.Body.Body)})
	if err != nil {
		return bites.Created[Note]{}, err
	}
	return bites.CreatedAt(h.show, n, func(in *GetNote) { in.Path.ID = n.ID }), nil
}
```

**Why a model does not write it first.** A generic wrapper repeated on every return, and a closure that fills an Input to build a URL. Huma, echo and gin all let a handler return the value and say the status elsewhere.

**Proposed** (R2 as written, with S1):

```go
func (h *Notes) Create(ctx context.Context, in CreateNote) (Note, error) {
	return notesTable.Insert(ctx, h.db, Note{Title: in.Body.Title, Body: in.Body.Body})
}

show := n.Get("/{id}", notes.Get)
n.Post("", notes.Create, bites.Creates(show))
```

`Creates(show)` answers 201 with a `Location` built from the show route's pattern and the answer's field named like each path parameter (`Note.ID` for `{id}`). Registration refuses a route whose answer has no such field, or whose field's type differs from the parameter's. `Created[T]` keeps `Header`, `Cookies` and `ETag` and loses `Location`, so a 201 has one spelling; `CreatedAt` is removed. The `show` field on the handler struct, and the order rule that it be set before the first request, disappear with it. **Cost:** the same URL building as `CreatedAt`, on the 201 path only. **ADRs:** [0013](../../../adr/0013-other-statuses-are-wrapper-types.md), [0107](../../../adr/0107-a-route-method-returns-a-typed-route-whose-url-is-built-from-the-routes-own-input-type.md).

### S10. A delete is one line

**Today** (built, `notes.go.tmpl`): the skeleton's Delete runs `deleteNote.Exec`, compares the row count to zero and returns `bites.NotFound("no such note")`, four `bites.NoContent{}` in nine lines, although `pg.Table[T].Delete` (built in wave 3) already returns `pg.ErrNotFound`.

**Proposed.** `pg.Statement.ExecOne(ctx, db, args...) error`, which returns `pg.ErrNotFound` (a 404) when no row changed and an error when more than one did, for the statements that are not a table's primary-key delete (the author check of the `-auth` skeleton), and the skeleton uses it:

```go
func (h *Notes) Delete(ctx context.Context, in DeleteNote) (bites.NoContent, error) {
	return bites.NoContent{}, deleteNote.ExecOne(ctx, h.db, in.Path.ID, in.User.ID)
}
```

**Cost:** none. **ADRs:** 0099.

### S11. Middleware refuses with an error, never with `Problem`

**Today** (built, `docs/guide/middleware.md`): `return bites.Problem(401, "missing or wrong token"), nil` beside `return bites.Response{}, bites.Forbidden("missing permission " + perm)` in the same guide (I10).

**Proposed.** `Problem` is removed; a middleware that refuses returns `bites.Response{}, bites.Unauthorized(...)`, the shape of a handler. One way, and the one with a status a reader recognises from the handler. **Cost:** none (an error path). **ADRs:** [0022](../../../adr/0022-middleware-sees-a-request-view-and-returns-a-response-value.md).

### S12. An error's `code` is a field, and untyped members go

**Today:** `bites.Conflict("...").With("code", "order_paid").With("retryable", false)` writes members the API document cannot see, beside `bites.WithMembers(err, T)` with `ErrorStatus[T](409)`, which it can (I31, ADR 0088).

**Proposed.** `StatusError` gains `Code string`, stated in the problem+json schema of every route, set by `bites.Conflict("this order is already paid").WithCode("order_paid")`; the extra members stay `WithMembers` with a declared type; `.With(name, any)` is removed. The common case (a machine-readable code, which every API style guide asks for) becomes typed and documented. **Cost:** none on the success path. **ADRs:** [0088](../../../adr/0088-an-error-that-carries-data-states-its-type-with-error-status-and-sends-it-with-members.md), 0012.

### S13. A streamed answer names its content type as `Bytes` does

**Today:** `bites.Bytes{ContentType: "text/csv", ...}` but `bites.Stream{Header: bites.Header{"Content-Type": {"text/csv; charset=utf-8"}}, ...}`. **Proposed:** `Stream.ContentType`, refused empty at the first answer as `Bytes` is. **Cost:** none. **ADRs:** [0030](../../../adr/0030-streaming-is-a-return-type.md).

## 3. Policies, Providers and sign-in

### S14. A Policy and a Provider take the context and what they need (R8, made exact)

**Today** (built, `auth.go.tmpl`, `docs/guide/providers.md`):

```go
func signedIn(context.Context, bites.Request, struct{ User User }) error { return nil }

func verified(_ context.Context, _ bites.Request, in struct{ User User }) error { ... }

func (a *Auth) User(ctx context.Context, _ bites.Request, deps struct{ Session bites.Session[Login] }) (User, error)

func credentialFromHeader(ctx context.Context, req bites.Request, _ struct{}) (Credential, error)
```

and the exported type `AuthProvider[T, D any] func(ctx context.Context, req Request, deps authDeps[D]) (T, error)`, whose signature names an unexported type an agent reading `go doc` cannot write.

**Why a model does not write it first.** Three parameters where two are unused, and an anonymous struct to carry one value. The dependency-injection shape models know (uber/fx, google/wire) is a constructor whose parameters are its dependencies: `func(s Session) (User, error)`.

**Proposed.** A Policy is `func(ctx context.Context, d D) error` and a Provider `func(ctx context.Context, d D) (T, error)`, where `D` is one provided type, or an unnamed struct of several, or `bites.Request` (a provided value like any other):

```go
func isAdmin(ctx context.Context, u User) error {
	if !u.Admin {
		return bites.Forbidden("this route is for administrators")
	}
	return nil
}

func (a *Auth) User(ctx context.Context, s bites.Session[Login]) (User, error)

func credentialFromHeader(ctx context.Context, req bites.Request) (Credential, error)

func audit(ctx context.Context, d struct {
	User User
	Req  bites.Request
}) error
```

The rule that removes the ambiguity: **a named type is one dependency, an unnamed struct is a bundle**, and a Provider whose `T` is an unnamed struct is refused. Registration resolves `D` as it resolves the struct today and refuses a dependency nothing provides, a cycle, and a `D` that is neither. `AuthProvider` becomes `type AuthProvider[T any]` with no unexported type in its signature. **Cost:** none: `D` is a value built on the stack as the struct is today, and the call stays a static generic call (the positional-parameter shape of fx would need `reflect.Value.Call`, which allocates, and is why the arity stays one). **ADRs:** [0102](../../../adr/0102-every-route-states-its-policy-or-that-it-is-public-and-a-route-that-states-neither-is-refused.md), [0023](../../../adr/0023-provided-sections-are-checked-at-registration.md), [0054](../../../adr/0054-auth-providers-parse-the-credential-and-the-application-verifies-it.md).

### S15. "Signed in" is `bites.Requires[User]()` (T7, still unbuilt)

**Today** (built): every app with accounts writes `func signedIn(context.Context, bites.Request, struct{ User User }) error { return nil }`, a function whose body is empty and whose meaning is in its parameter. **Proposed:** `app.Group("/notes", bites.Requires[User]())`, documented as "the route runs only when the User Provider answered". **Cost:** none. **ADRs:** 0102.

### S16. A session sends its own cookie (T9, kept, with the familiar library named)

**Today** (built, `auth.go.tmpl`, five handlers):

```go
cookie, err := in.Session.Renew(ctx, Login{UserID: acct.ID})
if err != nil {
	return bites.OK[User]{}, err
}
return bites.OK[User]{Body: acct.User(), Cookies: []bites.SetCookie{cookie}}, nil
```

**Why a model does not write it first.** The shape models know is alexedwards/scs: `sessionManager.RenewToken(ctx)` and `Put(ctx, ...)`, with the cookie written by the session middleware; and gorilla/sessions' `session.Save(r, w)`. Neither hands the cookie back to put in the answer, and forgetting it here is silent (I76).

**Proposed.** `Session.Renew(ctx, v) error`, `Session.Clear(ctx) error`, `Session.Save(ctx, v) error`; the answer carries the cookie of a session the handler changed, whatever the output type. The handler above becomes `return acct.User(), in.Session.Renew(ctx, Login{UserID: acct.ID})`. `sessions.Auth(fn)` registers the session and `User` Providers with the session's own cookie scheme, which removes the `"__Host-session"` string repeated in `SecurityScheme` (I73). **Safety:** a change can no longer be forgotten; the cookie's attributes stay the session's. **Cost:** to measure (a changed-session flag read after the handler, on routes with a `Session` section only). **ADRs:** [0009](../../../adr/0009-the-response-comes-only-from-the-return-value.md) (the one bend, to be argued in place), [0056](../../../adr/0056-a-session-is-sealed-in-a-cookie-and-changed-by-returning-its-cookie.md).

### S17. Sign-in is one call in `modules/auth` (R3), and links are signed from routes

**Today** (built, `auth.go.tmpl`): the 30-line `SignIn` quoted in readability.md, and links signed from strings with the query cut out by hand:

```go
signed, err := a.signer.Sign("POST", "/auth/password-reset/confirm",
	url.Values{"user": {owner(acct.ID)}, "stamp": {stamp(acct.PasswordHash)}}, a.now().Add(resetLife))
_, query, _ := strings.Cut(signed, "?")
```

**Proposed.** R3's `accounts.Attempt(ctx, in.Session, email, password)` (Laravel's `auth.Attempt`), and the module signs from the typed route, `signer.SignURL(confirmReset, func(in *ConfirmReset) { in.Query.User = acct.ID; ... }, expires)`, which ADR 0107 built for this and the skeleton does not use; `Signer.Sign` with a method and a path string is unexported (I72). **Cost:** none. **ADRs:** [0104](../../../adr/0104-bites-new-auth-writes-sign-in-and-a-password-reset-as-the-applications-own-code.md), [0101](../../../adr/0101-a-signed-url-carries-an-expiry-and-a-signature-and-is-checked-before-the-input-is-decoded.md), 0107.

### S18. Security schemes are constructors, not strings (T8, kept)

**Today:** `bites.CustomAuth(bites.SecurityScheme{Type: "apiKey", In: "cookie", Name: "__Host-session"}, auth.User)`. **Proposed:** `bites.APIKeyCookie("__Host-session")`, `bites.APIKeyHeader("X-API-Key")`, `bites.HTTPBearer()`, with the string fields unexported, so a typo in `"apikey"` cannot be written. **Cost:** none. **ADRs:** 0054.

## 4. Building the app: settings, scope and middleware

### S19. App settings are one struct, as `http.Server` is

**Today** (built, `app.go.tmpl`):

```go
func appOptions(d Deps) []bites.Option {
	opts := []bites.Option{
		bites.WithObserver(bites.AccessLog()),
		bites.WithHealth(bites.Health{Live: "/livez", Ready: "/readyz"}),
		bites.WithLimits(bites.Limits{MaxBody: 64 << 10}),
	}
	if d.Logger != nil {
		opts = append(opts, bites.WithLogger(d.Logger))
	}
	if d.Clock != nil {
		opts = append(opts, bites.WithClock(d.Clock))
	}
	if len(d.TrustedProxies) > 0 {
		opts = append(opts, bites.WithTrustedProxies(bites.TrustedProxies{Prefixes: d.TrustedProxies}))
	}
	return opts
}
```

The root has 22 `With*` functions, several of which wrap a struct (`WithHealth(Health{...})`, `WithLimits(Limits{...})`, `WithTrustedProxies(TrustedProxies{...})`), and `WithGzip(Gzip{})` is still a second spelling of `WithCompression` (I70, unbuilt).

**Why a model does not write it first.** Functional options are familiar (grpc, zap), but here each option already wraps a struct, so a reader goes through two layers, and a nil-check ladder is needed because an option given nil is not "the default". The shape every Go programmer writes first for server settings is a struct literal whose zero fields are defaults: `http.Server{Addr, ReadTimeout, ErrorLog}`, `pgxpool.Config`, `slog.HandlerOptions`.

**Proposed:**

```go
app := bites.New(bites.Options{
	Logger:         d.Logger, // nil: slog.Default()
	Clock:          d.Clock,  // nil: the real clock
	TrustedProxies: d.TrustedProxies,
	Limits:         bites.Limits{MaxBody: 64 << 10},
	Observers:      []bites.Observer{bites.AccessLog()},
})
```

Health paths are on by default (T20) and moved or turned off by a field. The two generic options become values in a list: `Types: []bites.TypeInfo{bites.TextFormat[decimal.Decimal]("decimal")}`. The `With*` functions, `Option`, `Gzip` and `WithGzip` are removed. **Safety:** `New` checks the struct as the options are checked now and panics with the caller's line (a `/0` trusted prefix, a limit below its floor); a field left zero is the safe default, which a struct says better than an absent option. **Cost:** start-up only. **ADRs:** [0024](../../../adr/0024-limits-are-on-by-default.md), [0026](../../../adr/0026-no-global-state-and-one-behaviour.md) (unchanged in substance), and I19's open question is closed.

### S20. Scope has one spelling: options on `New`, `Group` and the route (T6, with the familiarity cost stated)

**Today** (built): `app.Use`, `app.Provide`, `app.Policy`, `app.Public`, `group.Use`, `group.UseEach`, `group.Provide`, `group.Override`, `group.Policy`, `group.Public`, and the options `bites.Use`, `bites.Provide`, `bites.Override`, `bites.Policy`, `bites.Public`, `bites.UseEach` all say the same thing; the skeleton mixes them (`app.Use(...)`, `app.Provide(...)`, `app.Group("/auth", bites.Public(), bites.Use(authLimit))`), and the methods are refused after a scope's first route (I1).

**Proposed.** `bites.New(o Options, scope ...RouteOption)` and `app.Group(prefix, scope ...RouteOption)` take the scope; every `App` and `Group` method except the route methods, `Group`, `Static`, `WebSocket`, `OpenAPI` and `Add` is removed:

```go
app := bites.New(opts,
	bites.Use(bites.RequestID(), bites.SecurityHeaders(), perAddress),
	bites.Provide(auth.User),
)
notes := app.Group("/notes", bites.Requires[User]())
```

`Group(prefix, mw...)` is gin's and echo's shape and a trailing option on a route is echo's, so most of the surface stays familiar. **What it costs, honestly:** chi, echo and gin all have `r.Use(mw)`, and a model will write `app.Use(...)` first and meet "app.Use undefined". The mitigation is that the reference's `New` heading and the `RouteOption` doc comment both say "middleware is `bites.Use` given to `New`, `Group` or a route", and the skeleton shows it once. The alternative (keep `app.Use` and drop `bites.Use`) leaves Policy and Provide with no method, so scope would again have two shapes; this sweep recommends options only. **Safety:** the late-call refusals and the `sealed` bookkeeping disappear because a scope is complete when it is built; default-deny is unchanged. **Cost:** none. **ADRs:** [0048](../../../adr/0048-groups-and-the-order-things-run-in.md), 0102.

### S21. The option bundler is renamed

`bites.Options(opts ...RouteOption) RouteOption` collides with `App.Options` (an OPTIONS route) and, after S19, with the `bites.Options` struct. **Proposed:** `bites.Bundle(opts...)`, used as `authed := bites.Bundle(bites.Requires[User](), bites.Tag("notes"))`. **Cost:** none. **ADRs:** none (a name).

### S22. Request ids, CORS and the timeout are settings, not middleware to order (I3, I5)

`bites.RequestID()` must be first or it costs an allocation in silence; `CORS` is refused anywhere but the app; `Timeout(d)` is middleware while `BodyTimeout` is a route option. **Proposed:** `Options.RequestID` (on by default, per T22), `Options.CORS`, and `bites.Timeout(d)` as a route option. What is left for `bites.Use` is middleware whose order the application chooses. **Cost:** to measure for a default request id (T22): the allocation guard is held with no middleware today, and the row of ADR 0003 states the number if it moves. **ADRs:** [0032](../../../adr/0032-four-first-party-middleware.md), 0003.

### S23. A handler adds log attributes through its context (I8)

**Today:** `req.AddLogAttrs(...)` exists on `Request` only, which a handler does not have. **Proposed:** `bites.AddLogAttrs(ctx, attrs...)`, the `Logger(ctx)` family's shape. **Cost:** none beyond today's attribute slab. **ADRs:** none.

### S24. Kept: the `Middleware` interface with `Next` as a value

`Serve(ctx, req, next) (Response, error)` with `next.Call(ctx)` is a gRPC unary interceptor's shape, and `Next` being a struct, not a closure, is what keeps a middleware at no allocation (ADR 0022). `func(next http.Handler) http.Handler` would be more familiar and would cost a closure per request. Kept.

## 5. Starting, running and stopping

### S25. `main` is `signal.NotifyContext` and `app.ListenAndServe(ctx, addr)` (R9 decided)

**Today** (built, `examples/chat/main.go`):

```go
stop, cancelSignals := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
defer cancelSignals()
...
var app *bites.App
broker := pgnotify.New(pgnotify.Options{..., OnState: func(listening bool) { app.SetReady(listening) }})
defer broker.Close()
app = newApp(cfg, store, hub, log)
app.SetReady(false)
go broker.Run(stop)
return app.Run(stop, cfg.ShutdownTimeout+cfg.ShutdownDelay, func() error { return app.Listen(cfg.Addr) })
```

**Why a model does not write it first.** `Run(ctx, grace, serve ...func() error)` with a closure that calls `Listen` is new to every reader; the shape a model writes first is `http.ListenAndServe(":8080", h)`, and since Go 1.16 `signal.NotifyContext` with `srv.Shutdown(ctx)`.

**Proposed:**

```go
func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	app := newApp(...)
	if err := app.ListenAndServe(ctx, ":8080"); err != nil {
		slog.Error("stopped", "err", err)
		os.Exit(1)
	}
}
```

`ListenAndServe(ctx, addr, opts ...ListenOption)` binds, starts the added Components (S26), serves until `ctx` is done, drains within `Options.ShutdownGrace` (25 s by default) and stops the Components in reverse. TLS and the PROXY protocol are `bites.TLS(cfg)` and `bites.ProxyProtocol()`; a Unix socket or several listeners use `app.Serve(ctx, lns ...net.Listener)`, the `http.Server.Serve` shape. `Run`, `Listen`, `ListenTLS`, `ListenUnix`, `ServeTLS` and `SetReady` are removed. Against R9's two candidates: `bites.Main(build)` (T1) hides the signal handling in a helper that must say so, and `bites.Run(newApp)` adds a second entry beside the method; this shape keeps the handler where ADR 0029 wants it (in `main`, visible) and is the one a model already writes. The skeleton's roles (serve, web, work) are a CLI concern and stay in S33. **Safety:** ADR 0029's rule is kept to the letter: the framework installs no handler. **Cost:** start-up only. **ADRs:** [0029](../../../adr/0029-shutdown-drains-and-then-closes.md), [0068](../../../adr/0068-one-app-serves-several-listeners-and-a-unix-socket-is-a-socket-like-tcp.md), T1 withdrawn.

### S26. Everything with a lifetime is added once (T2, T12, kept)

`app.Add(pool, queue.Worker(), sessions, broker)` replaces `app.Service(...)`, the `sets = append(sets, x.Migrations())` and `services = append(services, x.Service())` lines per store, `go broker.Run(ctx)`, `OnState` with its circular capture of `app`, and the hand-ordered `defer`s. A Component is any value with some of `Service()`, `Migrations()`, `Check(ctx)`, `Ready()`: optional interfaces found by assertion, the `io.WriterTo` pattern. A value with none is refused at Registration. **Cost:** none. **ADRs:** [0079](../../../adr/0079-services-start-after-the-app-binds-and-stop-in-reverse-around-shutdown.md), [0081](../../../adr/0081-a-topic-reaches-other-instances-through-a-broker-and-postgres-is-a-module.md), [0098](../../../adr/0098-a-schema-migration-is-a-numbered-set-the-core-describes-and-a-module-runs.md).

### S27. Migrations from an embedded folder in one call (T16, with goose's argument order)

**Today** (built, `main.go.tmpl`): `fs.Sub(files, "migrations")`, a panic on its error, then `migrate.FS(name, sub)`. **Proposed:** `migrate.FS("notes", files, "migrations")`, panicking with the caller's line on a missing directory, the argument order of goose (`goose.SetBaseFS(fs)` with `"migrations"`) and golang-migrate's `iofs.New(fs, "migrations")`. **Cost:** none. **ADRs:** 0098.

### S28. Configuration: one `Sources` value, `Rules` for defaults, and a `Secret` that cannot be converted (T17, reshaped)

**Today** (built, `docs/guide/configuration.md`, `main.go.tmpl`):

```go
func (Settings) Defaults() map[string]string {
	return map[string]string{"Listen": ":8080", "Origins": "http://localhost:3000"}
}

cfg, err := config.Load[Config](
	config.File(os.DirFS("/etc/app"), "app.yaml"),
	config.Env("APP", os.Environ(), "APP_CONFIG"),
	config.OptionalEnvFile(os.DirFS("."), ".env"),
	config.Flags(os.Args[1:]),
	config.SecretFiles(os.DirFS("/")),
	config.Logger(logger),
)
```

`config.Secret` is `type Secret string`, so `string(s)` bypasses `Reveal` (I103).

**Why a model does not write it first.** The libraries models know (kelseyhightower/envconfig `envconfig.Process("app", &cfg)`, caarlos0/env `env.Parse(&cfg)`) take a struct and read the process; here a grab-bag option type mixes origins, a filesystem and a logger, and `Env` carries a prefix and a variadic list of names that are not settings.

**Proposed:**

```go
func (s *Settings) Rules(r *config.Rules) {
	r.Field(&s.Listen, bites.Default(":8080"))
	r.Field(&s.Origins, bites.Default([]string{"http://localhost:3000"}))
}

cfg, err := config.Load[Settings](config.Sources{
	Env:   os.Environ(),
	Args:  os.Args[1:],
	Files: []config.File{{FS: os.DirFS("/etc/app"), Name: "app.yaml", Optional: true}},
})
```

`config.Load` stays pure (ADR 0080: it reads only what it is given). `Sources` is a struct whose zero fields read nothing; the prefix is `Sources.Prefix` and defaults to none (T17's collision check refuses `PATH`, `HOME` and the like). Defaults are S1's `Rules` lines, typed values instead of text. `bites.Secret` is a struct with an unexported field, `config.Secret` an alias, and `bites.Key` decodes 32 bytes from hex or base64 with its length checked, which removes the hand-written `key()` of every generated app. **Cost:** none. **ADRs:** 0080.

## 6. WebSockets, topics and streams

### S29. An Inbox has one type parameter, and its callbacks do not take the socket

**Today** (built, `docs/guide/websockets.md`):

```go
func (c *Chat) Join(ctx context.Context, in JoinChat, s *bites.Socket[Line]) (bites.Inbox[Line, Said], error) {
	if err := c.rooms.Subscribe("lobby", s); err != nil {
		return bites.Inbox[Line, Said]{}, err
	}
	return bites.Inbox[Line, Said]{
		OnMessage: func(ctx context.Context, s *bites.Socket[Line], m Said) error { ... },
		OnMalformed: func(ctx context.Context, s *bites.Socket[Line], raw []byte, err error) error { ... },
		OnClose: func(s *bites.Socket[Line], info bites.CloseInfo) { ... },
	}, nil
}

// a socket that only receives from the server:
return bites.Inbox[Status, struct{}]{}, o.updates.Subscribe(key, s)
```

**Why a model does not write it first.** The socket reaches each callback twice (the handler's `s` and the callback's parameter), so `bites.Socket[Line]` is written five times; the first type parameter repeats the socket's. Every Go WebSocket library a model knows (gorilla, coder/websocket, melody) gives the connection once and lets a closure use it.

**Proposed.** `Inbox[Msg]`: `OnMessage func(ctx, Msg) error`, `OnMalformed func(ctx, raw []byte, err error) error`, `OnClose func(CloseInfo)`; the handler's `s` is in scope. A send-only route returns `bites.SendOnly{}` (a named `Inbox[struct{}]`) so `struct{}` is not written as a type argument:

```go
func (c *Chat) Join(ctx context.Context, in JoinChat, s *bites.Socket[Line]) (bites.Inbox[Said], error) {
	return bites.Inbox[Said]{
		OnMessage: func(ctx context.Context, m Said) error {
			return c.rooms.Publish("lobby", Line{From: in.User.Name, Text: m.Text})
		},
	}, c.rooms.Subscribe("lobby", s)
}
```

**Safety:** unchanged (no user read loop, ADR 0035). **Cost:** to measure on the memory-per-idle-connection axis: a callback that uses `s` now captures it, where today the engine passes it; the guide's examples already capture `in` and `c`, so most sockets already hold a closure, but the row of ADR 0003 must say the number before this is built. **ADRs:** [0035](../../../adr/0035-websockets-are-message-handlers-with-no-user-read-loop.md), [0036](../../../adr/0036-websocket-routes-are-typed-like-http-routes.md).

### S30. Kept: `Events[T]` and `Stream` as a function the framework calls

`Events[T]{Send: func(ctx, e EventSender[T]) error}` and `Stream{Write: func(ctx, w *StreamWriter) error}` are the `io.WriterTo` shape, which ADR 0030 chose so the response still comes from the return value. An `iter.Seq[T]` return was considered: it reads well for a finite feed but cannot send a comment, an event name or a keep-alive, and adds a second shape for the same route. Kept, with one rename: the field `Send` on `Events` beside the method `Send` on `EventSender` reads as one thing; the field becomes `Run`. **Cost:** none. **ADRs:** 0030.

### S31. Kept: `realtime.Topics` keyed by string

A key made from data is a string in every pub/sub library (NATS subjects, Redis channels), and `NewTopics(prefix, broker, opts)` follows the "required identity positional, the rest in Options" rule of I54. Kept.

## 7. The data modules

### S32. A lock waits until its context ends, as `sync.Mutex` does

**Today** (built): `c.Lock(ctx, key, ttl, wait time.Duration)` and `cache.Exclusive(wait)`: two adjacent `time.Duration` parameters, the classic swap. **Proposed:** `c.Lock(ctx, key, ttl)` waits until it holds the lock or `ctx` ends (the wait is `context.WithTimeout`, as every Go blocking call is bounded), and `c.TryLock(ctx, key, ttl)` returns `ErrLocked` at once: `sync.Mutex.Lock` and `TryLock`. `Exclusive()` takes no duration for the same reason. **Cost:** none. **ADRs:** [0105](../../../adr/0105-an-application-cache-and-atomic-locks-are-a-module-over-a-store-memory-postgres-or-redis.md).

### S33. `pg.Open` returns a pool that is a Component, and the stores take it (T3, T4, kept)

`pg.Open(ctx, url, opts) (*pgxpool.Pool, error)`, `pg.Service(pool)` and `pg.Check(ctx, db)` become `pg.Open(url bites.Secret, opts) *pg.Pool`, added with `app.Add`; `pgsession.New(pgsession.Options{DB: db})` and its siblings take the one `pg.DB`. Already decided; listed so the table is complete. **ADRs:** 0099.

### S34. A form file is stored in one call (R4, kept)

`f.store.PutFile(ctx, key, in.Form.File)` opens, copies, closes and stores the sniffed type and size, where today the handler does each by hand. **ADRs:** [0106](../../../adr/0106-file-storage-is-a-module-with-one-interface-three-disks-and-keys-that-cannot-leave-it.md).

### S35. The outbound client gets `Get` and `Post` for JSON

**Today** (built): `req, err := httpclient.NewJSONRequest(ctx, "POST", url, body)`, then `out, err := httpclient.JSON[Out](c, req)`. **Proposed:** keep `JSON[Out](c, req)` as the primitive and add nothing else; the guide shows the two lines together. A `GetJSON`/`PostJSON` pair (resty's shape) was considered and refused as a second way for a saving of one line. Listed as kept. **ADRs:** none.

### S36. Kept in the data modules

`pg.NewQuery[T](sql)` and `findNote.One(ctx, db, id)` (sqlc's declared statements, checked at start); `pg.Tx(ctx, db, pg.TxOptions{}, fn)` (pgx's `BeginTxFunc` exactly); the `db:",default"` tag (sqlx's tag key); `pgjobs` `q.Kind(name, fn, KindOptions)` with `func(ctx, pgjobs.Job[T]) error` and `kind.Enqueue(ctx, tx, args)` (river's shape); `kind.Cron("CRON_TZ=Asia/Jakarta 0 2 * * *", args)` (robfig/cron's spec); `limit.NewRate(...)` and `Allow(ctx, key)` (`x/time/rate`); `cache.Remember[T]` (Laravel's and go-cache's); `jwt.New[C](Config)` with `Verify(ctx, token) (C, error)`; `password.Hasher.Check` returning `Result{OK, NewHash}`.

## 8. Testing

### S37. Assertions on the response, bound to the test at `Start` (R5, made exact)

**Today** (built, `notes_test.go.tmpl`, about 25 times in the skeleton):

```go
srv := bitetest.Start(t, newApp(Deps{DB: testDB(t)}))
r := srv.Do(bitetest.Request{Method: "POST", Target: "/notes", JSON: NoteBody{Title: "milk"}})
if r.Status != 201 {
	t.Fatalf("create: %d %s", r.Status, r.Text())
}
created := bitetest.JSON[Note](t, r)
```

**Why a model does not write it first.** The raw shape is `httptest`'s, which models do write, but every test in the skeleton wraps it in a private `do` helper, which is the sign the primitive is too low. The shapes models reach for in assertion-heavy tests are testify's and httpexpect's (`e.POST("/notes").WithJSON(b).Expect().Status(201)`), and Laravel's `AssertInvalid`.

**Proposed.** `Start(t, app)` already holds `t`, so the request methods do not take it again; `srv.For(t)` gives a server bound to a subtest:

```go
srv := bitetest.Start(t, newApp(deps))
srv.Post("/notes", NoteBody{Title: ""}).AssertInvalid("body.title")
note := bitetest.JSON[Note](srv.Post("/notes", NoteBody{Title: "milk"}).AssertStatus(201))
srv.As(user).Get("/me").AssertOK()
```

Each `Assert` fails with the status, the expected value and the body, and `AssertInvalid` checks the `errors[].location` of the problem+json, not a substring. `Do(Request)` stays the primitive the methods use; `JSON[T]` takes the response and fails the test it is bound to. **Cost:** none in production code. **ADRs:** [0027](../../../adr/0027-an-in-memory-entry-point-runs-the-engine-path.md).

### S38. Probe `testing/synctest` before keeping a `Clock` in every Options struct

**Today:** `bites.Clock` is injected through `WithClock`, and through a `Clock` field in `httpclient.Options`, `jwt.Config`, `jwt.JWKSOptions`, `pgjobs.Options`, `storage.LocalOptions`, `storage.MemoryOptions` and `storage.S3Options`, with `bitetest.NewClock()` to move it. **Why it matters.** Since Go 1.25, `testing/synctest` fakes time for every goroutine in a bubble, and it is what a model writing a Go test in 2026 reaches for. **Proposed:** a probe under `docs/research/` that runs the in-memory engine, a WebSocket heartbeat, a `pgjobs` lease and a cache TTL inside `synctest.Test`. If it holds, the `Clock` fields and `WithClock` go and `time.Now` is the clock; if a real socket or a timer wheel escapes the bubble, the probe says which and `Clock` stays. Not a recommendation until the probe runs. **ADRs:** 0026, 0027.

### S39. `bitetest` names

`bitetest.Kind`, `Message`, `Event` are generic names (`Kind` clashes with `pgjobs.Kind` in a reader's head); `Message.JSON(v any) error` is untyped where `ReadJSON[T]` would cost nothing; `WS.Quiet` and `WS.Pending` are one wait. **Proposed:** `bitetest.FrameKind`, `bitetest.Frame`, `ws.Read[T]()` generic method, one `ws.Pending()`. **ADRs:** 0074.

## 9. The generated skeleton

### S40. The skeleton is rewritten with the items above, and its machinery leaves it

The skeleton is where a model learns bites, so it should be the most familiar code in the repository. With S1, S9, S10, S14 to S16, S19, S20, S25 to S28 and S37, `notes.go` loses its two rule types, its `Defaults` map, its conversions, its `show` field and its row count; `app.go` loses `appOptions` and its ladder; `auth.go` shrinks to the module call of S17; and `main.go` reads as S25. The 397-line `cli.go` (the command table and roles) and the 253-line `check.go` are framework logic the application owns (I77): they move to a module whose one entry, `cli.Run(ctx, cli.App{New: newApp, Commands: commands()})`, the skeleton calls after S25's signal line. The line counts are to be measured on the rewritten skeleton, not estimated here. **ADRs:** [0103](../../../adr/0103-bites-new-writes-an-application-that-builds-tests-and-tells-an-agent-its-rules.md), [0113](../../../adr/0113-a-generated-application-is-one-binary-whose-first-argument-names-what-it-runs-and-its-built-in-commands-are-what-tools-read.md), 0104.

### S41. `stdhttp` mounts with a `ServeMux` pattern

**Today:** `stdhttp.Mount`, `MountGroup`, `MountMethods` (I86). **Proposed:** one `stdhttp.Handle(app, "GET /metrics", h, opts...)`, whose pattern is `http.ServeMux`'s, method included, as the bites router already follows ServeMux rules (ADR 0018); a pattern with no method mounts every method, and a group is a prefix in the pattern. **Cost:** none. **ADRs:** [0019](../../../adr/0019-plain-http-handlers-are-a-slow-path.md), [0018](../../../adr/0018-the-router-follows-servemux-rules.md).

## 10. What stays, and the familiar library it already matches

- **`func(ctx context.Context, in In) (Out, error)`**: Huma, Fuego, Connect and gRPC handlers. The one shape a typed Go handler has.
- **Sections named by where a value comes from** (`Path`, `Query`, `Body`, `Header`, `Cookie`, `Form`): Huma's `Body` field, extended. A flat Input with `path:"id"` tags (Huma's other half) was considered: the tag is refused with a message pointing at the section, which keeps one place per origin and no tag dialect.
- **`r.PathValue("id")` is not offered**: it is net/http's shape and the most familiar of all, but it loses the typed decode, the 400 that names `path.id`, and the Registration check that `{id}` has a field. The section is the nearest shape that keeps them.
- **`app.Get(pattern, h, opts...)` and `Group(prefix, opts...)`** with ServeMux patterns: echo, gin and chi, and Go 1.22's `ServeMux`.
- **`Opt[T]` instead of a pointer**, read with `Get() (T, bool)`: `sql.Null[T]` and the comma-ok idiom; a pointer cannot tell absent from null.
- **A named string type with `Values()` as an enum**: the Go enum idiom, a type with its constants.
- **`bites.NotFound(msg)` and the status constructors**, found with `errors.As` through `HTTPError()`: Huma's `Error404NotFound`, echo's `NewHTTPError`.
- **Wrappers (`OK[T]`, `Created[T]`, `NoContent`, `SeeOther`, `File`) when an answer sets headers or cookies**: Huma's output structs. An interface return would allocate (ADR 0013), and `OneOf2` keeps a two-variant answer typed; its `.A(v)`, `.B(v)` read poorly but every alternative was an allocation or a second mechanism.
- **`SetCookie` with `NotHttpOnly` and `NotSecure`**: the zero value is the safe cookie; an agent writing `HttpOnly: true` gets a compile error naming the field, not a weaker cookie.
- **`bites.Header` as `map[string][]string`**: `http.Header`.
- **The `Middleware` interface with `Next` as a value**: a gRPC interceptor; no allocation (S24).
- **Declared SQL, `pg.Tx`, `db` tags, `pgjobs` kinds, cron specs, `x/time/rate`-shaped limits, `cache.Remember`, `jwt.Verifier`, `password.Hasher`**: sqlc, pgx, sqlx, river, robfig/cron, `x/time/rate`, go-cache (S36).
- **Refusals at Registration with the line**: no other Go framework does this; it is the reason the shapes above can be loose where a library's must be strict.

## 11. Decisions the owner is asked for

1. S1 with the ozzo vocabulary (`Min`, `Max`, `Match`, `Length` for slices and maps), and `CommaSeparated` moving to the field, which differs from readability.md's R1 table.
2. S19's `bites.Options` struct for app settings, which removes 22 `With*` functions.
3. S20's options-only scope, accepting that `app.Use` is a compile error a model will meet.
4. S25's `ListenAndServe(ctx, addr)` over T1's `bites.Main`, which closes R9.
5. S29's single-parameter `Inbox`, after its idle-memory number is measured.
6. Whether S38's `synctest` probe runs before the tag.

## The table

| Item | Current | Proposed | Safety kept by | Cost | ADRs touched |
|---|---|---|---|---|---|
| S1 Rules | 25 magic methods on value types, `Defaults`/`WireNames` maps, `string(in.Body.Title)` | `func (b *T) Rules(r *bites.Rules)` with `r.Field(&b.X, bites.Length(1, 200), bites.Default(50))`, ozzo vocabulary | Registration maps pointers by offset and refuses a foreign pointer, a duplicate line, a rule that does not fit the type, a bad default, naming the `Rules` line | none on requests; one Registration pass | 0021, 0041, 0011, 0083, 0080, 0007 |
| S2 Paging | `After`, `Limit`, a `Defaults` map, two positional `Fetch` arguments per list | embedded `pg.FeedQuery`, `Fetch(ctx, db, in.Query.FeedQuery)` | the embedded struct's own `Rules` | none | 0099 |
| S3 Sort | `type UserSort struct{}` with `SortBy()`, `NewSortedFeed[User, UserSort]`, `pg.Sort[UserSort]` | `NewSortedFeed[User](sql, pg.SortBy{...})`, `r.Field(&q.Sort, usersList.Sorts())` | a `pg.Sort` field with no rule is refused; `Fetch` refuses an unlisted sort | none | 0099 |
| S4 Wire names | `WireNames()` map; unknown tags such as `wire:` ignored in silence | `json` tag in a Body, `bites.Name` in text sections; every other tag key refused there | refusal of unknown tag keys on text sections | none | 0011, 0007 |
| S5 Descriptions | `Descriptions()` map or `bites-doc`; `DeprecatedFields()` | doc comments and `// Deprecated:` only, `bites-doc` from `go generate` | a test that fails on a stale generated file | none | 0020, 0072 |
| S6 Cross-field errors | `bites.Invalid("body.end", ...)`, unchecked string | `Validate` on `*T`, `bites.Invalid(&b.Body.End, ...)`; `InvalidAt(string)` checked against the route's table | offset lookup; an unknown location is logged and fails `bitetest` | failure path only | 0021, 0012 |
| S7 Upload | `Each` and `Next` | `NextPart()` with `io.EOF` | unchanged limits | none | 0044 |
| S8 Rule types | `NonEmpty`, `PositiveInt`, `PositiveInt64` | `bites.Length(1, ...)`, `bites.Min(1)` | S1's checks | none | 0021 |
| S9 201 | `Created[T]` on every return, `CreatedAt(route, v, fill)` | handler returns `(Note, error)`, `bites.Creates(show)` on the route | Registration checks the answer has a field per path parameter of matching type | same URL building as today | 0013, 0107 |
| S10 Delete | `Exec`, row count, `NotFound`, four `NoContent{}` | `Statement.ExecOne` returning `pg.ErrNotFound` | 404 from the error's status | none | 0099 |
| S11 Middleware refusal | `Problem(status, detail)` beside returned errors | return an error only | problem+json as for handlers | none | 0022 |
| S12 Error code | `.With(name, any)` members the document cannot see | `StatusError.Code` and `WithCode`; `WithMembers` typed | the document states `code` | none | 0088, 0012 |
| S13 Stream type | content type in a `Header` map | `Stream.ContentType` | refused empty as `Bytes` | none | 0030 |
| S14 Policy and Provider | `func(ctx, bites.Request, struct{ User User }) error`; `authDeps[D]` in an exported signature | `func(ctx, User) error`, `func(ctx, Session) (User, error)`, unnamed struct for several | Registration resolves `D`, refuses a missing or ambiguous dependency | none (static generic call) | 0102, 0023, 0054 |
| S15 Signed in | empty `signedIn` policy in every app | `bites.Requires[User]()` | the Provider's 401 as now | none | 0102 |
| S16 Session cookie | `Renew` returns a cookie the handler must add | `Renew`, `Clear`, `Save` return `error`; the answer carries the cookie | a change cannot be forgotten | to measure | 0009, 0056 |
| S17 Sign-in and links | 30-line `SignIn`; `signer.Sign("POST", "/path", ...)`, `strings.Cut` | `accounts.Attempt(...)`; `signer.SignURL(route, fill, exp)` | decoy check, one answer, limit, new id in the module; typed route | none | 0104, 0101, 0107 |
| S18 Security schemes | `SecurityScheme{Type: "apiKey", In: "cookie", ...}` | `bites.APIKeyCookie(name)` and siblings | constructors make a bad scheme unwritable | none | 0054 |
| S19 App settings | 22 `With*` options wrapping structs, nil ladder, `WithGzip` duplicate | `bites.New(bites.Options{Logger, Clock, Limits, ...})` | `New` checks the struct and panics with the line | start-up | 0024, 0026 |
| S20 Scope | methods and options for Use, Provide, Policy, Public, Override, UseEach | options on `New`, `Group`, route only | default-deny unchanged; sealed rule unnecessary | none | 0048, 0102 |
| S21 Bundler | `bites.Options(...)` | `bites.Bundle(...)` | none needed | none | none |
| S22 Settings not middleware | `RequestID()` must be first; CORS refused off the app; `Timeout` is middleware | `Options.RequestID`, `Options.CORS`, `bites.Timeout` as a route option | order no longer a rule to keep | to measure (default request id) | 0032, 0003 |
| S23 Log attributes | `req.AddLogAttrs` only | `bites.AddLogAttrs(ctx, ...)` | none needed | none | none |
| S25 Start and stop | `app.Run(ctx, grace, func() error { return app.Listen(addr) })`, five listen methods, `SetReady` | `signal.NotifyContext` in `main`, `app.ListenAndServe(ctx, addr, opts...)`, `app.Serve(ctx, lns...)` | ADR 0029 kept: the framework installs no handler | start-up | 0029, 0068 |
| S26 Components | `app.Service`, per-store `Migrations()` and `Service()` lines, `go broker.Run`, `OnState` | `app.Add(components...)` | a value with no facet refused; order fixed by the framework | none | 0079, 0081, 0098 |
| S27 Migrations | `fs.Sub`, panic, `migrate.FS(name, sub)` | `migrate.FS(name, files, "migrations")` | panic with the line on a missing folder | none | 0098 |
| S28 Config | option grab bag, `Defaults` text map, `type Secret string` | `config.Load[T](config.Sources{...})`, `Rules` defaults, struct `bites.Secret`, `bites.Key` | `Load` stays pure; secret cannot be converted | none | 0080 |
| S29 Inbox | `Inbox[Out, Msg]`, socket passed twice, `Inbox[Status, struct{}]` | `Inbox[Msg]`, callbacks without the socket, `bites.SendOnly{}` | no user read loop, as now | to measure (idle memory) | 0035, 0036, 0003 |
| S30 Events field | `Events{Send: ...}` beside `EventSender.Send` | `Events{Run: ...}` | unchanged | none | 0030 |
| S32 Lock | `Lock(ctx, key, ttl, wait)` | `Lock(ctx, key, ttl)` bounded by ctx, `TryLock` | token release unchanged | none | 0105 |
| S33 Pool and stores | `pg.Open` returns pgx pool plus `pg.Service`, `pg.Check` | `pg.Open(url, opts) *pg.Pool`, a Component; stores take `pg.DB` | `Check` at start | none | 0099 |
| S34 Store a file | open, defer close, copy size and type | `store.PutFile(ctx, key, file)` | the sniffed type stored | none | 0106 |
| S37 Tests | `srv.Do(bitetest.Request{...})`, `if r.Status != 201 { t.Fatalf }`, private `do` helper | `srv.Post(path, body).AssertStatus(201)`, `AssertInvalid("body.title")`, `srv.As(user)` | assertions read problem+json locations | none in production | 0027 |
| S38 Clock | `Clock` in the app and seven module Options, `bitetest.Clock` | `testing/synctest`, if a probe shows the engine fits a bubble | the probe decides | to probe | 0026, 0027 |
| S39 bitetest names | `Kind`, `Message`, `Message.JSON(any)`, `Quiet` and `Pending` | `FrameKind`, `Frame`, `ws.Read[T]()`, one `Pending` | none needed | none | 0074 |
| S40 Skeleton | `cli.go` 397 lines, `check.go` 253, `appOptions` ladder, rule types | rewritten with the items above; `cli.Run` from a module | refusals and tests carried over | none | 0103, 0113, 0104 |
| S41 Mount | `Mount`, `MountGroup`, `MountMethods` | `stdhttp.Handle(app, "GET /metrics", h)` | ServeMux pattern rules | none | 0019, 0018 |
