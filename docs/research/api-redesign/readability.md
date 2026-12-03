# Readability: the same programs, read side by side

**Why this page exists.** On 2026-12-03, after reading [the comparison with Laravel for Go](../laravel-go-compare/report.md), the owner said Laravel's syntax is much easier to understand than bites's. The comparison agrees: the line counts are about equal, but Laravel reads in one pass and bites does not. This page finds where the reading cost comes from and proposes changes that keep every check bites makes at Registration. Nothing here is built. Each proposal is marked with what it costs and which ADR it reopens, and the owner picks before wave 4 (scope, `Main`, Components, auth), which changes how every application is written anyway.

**The test for a proposal.** It must make the code read in one pass, keep the mistake it guards against a Registration refusal (never a run-time surprise), add no allocation on the request path, and leave one way to write each thing (principle 1 of [ADR 0077](../../adr/0077-four-principles-in-the-order-they-win.md)).

**Familiar shapes are part of agent-first.** The owner's second point (2026-12-03): a shape that is rare in the Go a model was trained on is a shape an agent gets wrong on the first try, however consistent it is, so "agents will write it" is no excuse for an unusual syntax. ADR 0077 already says a standard idiom is used when it is what an agent gets right first; this page applies it to the whole surface, before v0.1.0 locks it. Where a proposal below matches a library common in Go code (ozzo-validation's `validation.Field(&a.Street, validation.Length(5, 50))`, the `json` struct tag, `net/http`'s `ListenAndServe` shape), it says so, because that is the evidence it will be written right.

## Where the reading cost comes from

1. **A form's rules are spread over types.** Each constrained field is a named type with a method somewhere else in the file (`type Title string` plus `func (Title) Length()`), and the section's defaults, wire names and descriptions are three more methods returning `map[string]string`. To know what one form accepts, a reader visits four to eight places. Laravel puts the rules of a form in one list beside its fields.
2. **Generic wrappers in every return.** `return bites.Created[Note]{}, err` on every error path repeats the type the signature already says.
3. **Links built by a closure.** `bites.CreatedAt(h.show, n, func(in *GetNote) { in.Path.ID = n.ID })` is safe (no hand-built URL) but has to be decoded.
4. **Plumbing a module could own.** Sign-in is about 30 lines (decoy check, rehash, renew); an upload opens, defers a close and copies size and type by hand.
5. **Tests written out.** `if r.Status != 400 || !strings.Contains(r.Text(), "body.title")` where Laravel writes `.AssertInvalid("title")`.

None of these buys safety. The safety comes from the checks at Registration, and every proposal below keeps them.

## Program 1: a notes CRUD

### bites today (built, `target/crud/notes.go`)

```go
type Title string

func (Title) Length() (min, max int) { return 1, 200 }

type Limit int

func (Limit) Range() (min, max int64) { return 1, 100 }

type ListQuery struct {
	After bites.Opt[pg.Cursor]
	Limit Limit
}

func (ListQuery) Defaults() map[string]string { return map[string]string{"Limit": "50"} }

type CreateNote struct {
	Body struct {
		Title Title
		Body  string
	}
}

func (h *Notes) Create(ctx context.Context, in CreateNote) (bites.Created[Note], error) {
	n, err := notesTable.Insert(ctx, h.db, Note{Title: string(in.Body.Title), Body: in.Body.Body})
	if err != nil {
		return bites.Created[Note]{}, err
	}
	return bites.CreatedAt(h.show, n, func(in *GetNote) { in.Path.ID = n.ID }), nil
}

notes.show = app.Get("/notes/{id}", notes.Get)
app.Post("/notes", notes.Create)
```

### Laravel for Go (compiled in the comparison)

```go
type NoteForm struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

func (f *NoteForm) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Title, rule.Required, rule.Max(200)),
		rule.Field(&f.Body, rule.Max(10000)),
	)
}

func Store(r *web.Request) *web.Response {
	form, err := r.Validate[NoteForm]()
	if err != nil {
		return web.Fail(err)
	}
	note := models.Note{Title: form.Title, Body: form.Body}
	if err := model.Create(r, &note); err != nil {
		return web.Fail(err)
	}
	return web.Created(note)
}
```

### Proposed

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
	r.Field(&q.Limit, bites.Range(1, 100), bites.Default(50), bites.Name("per_page"))
}

func (h *Notes) Create(ctx context.Context, in struct{ Body NoteBody }) (Note, error) {
	return notesTable.Insert(ctx, h.db, Note{Title: in.Body.Title, Body: in.Body.Body})
}

show := app.Get("/notes/{id}", notes.Get)
app.Post("/notes", notes.Create, bites.Creates(show)) // 201, Location /notes/{the answer's ID}
```

What changed, and how each check survives:

- **R1, one `Rules` method per section** holds every field's constraints, default, wire name and description, each a line naming the field by pointer, as Laravel's `rule.Field` does. bites calls it once at Registration on a zero value, maps each pointer to its field, and compiles the checks it does today. A pointer that is not a field of the section, a rule that does not fit the field's type (`Length` on an `int`), a default its own rules refuse, or a second `Rules` line for one field is a Registration refusal naming the line. The request path runs the same compiled checks as now: no allocation added, and `Rules` is never called per request. A field renamed by an IDE renames its rule line, where today a `Defaults` map key silently goes stale until Registration says so.
- **R2, a 201 stated on the route.** `bites.Creates(show)` makes the route answer 201 with a `Location` built from the show route's pattern and the field of the answer with the same name as its path parameter (`Note.ID` for `{id}`). Registration refuses a route whose answer has no such field, or whose field type differs from the show route's parameter, naming both. The handler returns the plain value, so its error paths read `return Note{}, err`, or with the planned `Table.Insert` returning `(Note, error)`, one line.
- **The handler's Input can be an inline struct** (`in struct{ Body NoteBody }`); named Input types stay for the ones a route method's `URL` needs. This is legal today and only needs the docs to show it.

## Program 2: sign-in

### bites today (built in the generated `-auth` app; planned shape in `target/auth/auth.go`)

```go
func (a *Auth) LogIn(ctx context.Context, in LogIn) (User, error) {
	email := in.Body.Email.normal()
	if err := a.perEmail.Allow(ctx, email); err != nil {
		return User{}, err
	}
	acct, err := accountByEmail.One(ctx, a.db, email)
	if err != nil && !errors.Is(err, pg.ErrNotFound) {
		return User{}, err
	}
	res, err := a.passwords.Check(ctx, string(in.Body.Password), acct.PasswordHash)
	if err != nil {
		return User{}, err
	}
	if !res.OK {
		return User{}, errLogIn
	}
	if res.NewHash != "" {
		if _, err := setPassword.Exec(ctx, a.db, acct.ID, res.NewHash); err != nil {
			bites.Logger(ctx).WarnContext(ctx, "the password hash was not upgraded", "error", err)
		}
	}
	return acct.User(), in.Session.Renew(ctx, Login{UserID: acct.ID})
}
```

### Laravel for Go (docs)

```go
if err := auth.Attempt(r, form.Email, form.Password, form.Remember); err != nil {
	return web.Fail(err)
}
return auth.RedirectIntendedRoute("dashboard")
```

### Proposed (R3, `modules/auth`, planned for wave 4)

```go
accounts := auth.New(auth.Options[User]{
	Find:    func(ctx context.Context, email string) (auth.Account[User], error) { ... }, // the row and its hash
	SetHash: func(ctx context.Context, u User, hash string) error { ... },
})

func (a *Auth) LogIn(ctx context.Context, in LogIn) (User, error) {
	return a.accounts.Attempt(ctx, in.Session, in.Body.Email, in.Body.Password)
}
```

`Attempt` does what the 30 lines do and keeps every choice visible where an agent reads: the per-email limit (an option with a default, logged at start), the decoy check for an unknown email, one answer for both failures, the rehash (a failure logged with its reason), and a new session id. Its doc comment lists them, and each has a test in the module. Cost: none on requests that do not sign in. ADR 0104 is already marked for revision by the plan.

## Program 3: an upload

### bites today (built `Form` section, planned storage call)

```go
type Image struct{ bites.FormFile }

func (Image) Accept() []string { return []string{"image/png", "image/jpeg", "image/webp"} }
func (Image) MaxSize() int64   { return 5 << 20 }

type UploadFile struct {
	Form struct {
		Title Title
		File  Image
	}
}

func (f *Files) Upload(ctx context.Context, in UploadFile) (bites.Created[Meta], error) {
	file := in.Form.File
	r, err := file.Open()
	if err != nil {
		return bites.Created[Meta]{}, err
	}
	defer r.Close()
	key := bites.NewID(ctx).String()
	obj, err := f.store.Put(ctx, key, r, storage.PutOptions{Size: file.Size, ContentType: file.Sniffed})
	meta := Meta{Key: key, Title: string(in.Form.Title), ContentType: obj.ContentType, Size: obj.Size}
	return bites.CreatedAt(f.show, meta, func(in *Key) { in.Path.Key = key }), err
}
```

### Laravel for Go (compiled)

```go
type UpdateAvatar struct{ Avatar *web.Upload `json:"avatar"` }

func (f *UpdateAvatar) Rules() validation.Rules {
	return validation.For(f, rule.Field(&f.Avatar, rule.Required, rule.Image, rule.Max(2048)))
}

form, err := r.Validate[UpdateAvatar]()
path, err := form.Avatar.Store(r, storage.Use("public"), "avatars")
```

### Proposed

```go
type UploadForm struct {
	Title string
	File  bites.FormFile
}

func (f *UploadForm) Rules(r *bites.Rules) {
	r.Field(&f.Title, bites.Length(1, 100))
	r.Field(&f.File, bites.Accept("image/png", "image/jpeg", "image/webp"), bites.MaxSize(5<<20))
}

func (f *Files) Upload(ctx context.Context, in struct{ Form UploadForm }) (Meta, error) {
	obj, err := f.store.PutFile(ctx, bites.NewID(ctx).String(), in.Form.File) // R4
	return Meta{Key: obj.Key, Title: in.Form.Title, ContentType: obj.ContentType, Size: obj.Size}, err
}

app.Post("/files", files.Upload, bites.Creates(show))
```

- **R1 again**: `Accept` and `MaxSize` become rule lines, so a plain `bites.FormFile` field needs no wrapper type. The derived `MaxBody` still works, since `Rules` runs at Registration.
- **R4, `storage.PutFile(ctx, key, f bites.FormFile)`** opens, copies, closes, and stores the sniffed content type and size. It is a function of the module beside `Put`, the way `storage.Serve` sits beside `Get`.

## Program 4: a test

### bites today

```go
r := do("POST", "/notes", NoteBody{Title: ""})
if r.Status != 400 || !strings.Contains(r.Text(), `"body.title"`) {
	t.Fatalf("%d %s", r.Status, r.Text())
}
r = do("POST", "/notes", NoteBody{Title: "milk"})
if r.Status != 201 {
	t.Fatalf("create: %d %s", r.Status, r.Text())
}
created := bitetest.JSON[Note](t, r)
```

### Laravel for Go

```go
client.Post("/sign-up", url.Values{"email": {"not-an-email"}}).AssertInvalid("email").AssertValid("name")
client.ActingAs(&user).Get("/dashboard").AssertOK()
```

### Proposed (R5)

```go
srv.Post(t, "/notes", NoteBody{Title: ""}).AssertInvalid("body.title")
note := bitetest.JSON[Note](srv.Post(t, "/notes", NoteBody{Title: "milk"}).AssertStatus(201).AssertLocation("/notes/1"))
srv.As(user).Get(t, "/me").AssertOK()
```

Each `Assert` fails the test with the status, the location it looked for and the body it got, so a failure reads like the refusal it checks. `Do` stays the primitive the assertions are built on, so there is one way to send a request and one way to check it.

## Shapes that are rare in Go code

A pass over the surface for what an agent trained on ordinary Go would not write unprompted, with what replaces it or why it stays.

- **R1 matches ozzo-validation.** `validation.ValidateStruct(&a, validation.Field(&a.Street, validation.Required, validation.Length(5, 50)))` is among the most used validation shapes in Go; `r.Field(&b.Title, bites.Length(1, 200))` is the same shape, checked at Registration instead of at the call.
- **R7, the `json` tag names a field on the wire.** Today `json:"title"` is refused (`refuseJSONRename`, `compile.go`) and the wire name comes from the app's naming policy or a `WireNames` map. Every Go developer and every model writes `json:"..."` first, and the standard library's encoder reads it. Proposal: the `json` tag's name (and `omitempty`, `-`) is the wire name in a Body, and the naming policy applies only to fields without one; `query:"..."`, `path:"..."` and `validate:"..."` tags stay refused, each with a message that points to the field name or the `Rules` line. With R1's `bites.Name`, a wire name has two spellings (tag and rule) unless `bites.Name` is limited to `Query`, `Header`, `Cookie` and `Form`, which have no standard tag: that is the recommendation. Reopens [ADR 0042](../../adr/0042-text-values-are-decoded-by-type.md)'s naming rule and the tag refusals of ADR 0007's table.
- **R8, a policy names what it needs as its parameter.** Today `func isAdmin(_ context.Context, _ bites.Request, in struct{ User User }) error`: three parameters, two unused, and a struct to carry one value. Proposal: `func isAdmin(ctx context.Context, u User) error`, where the second parameter is one provided type (or a struct of several, when a policy needs more); a policy that reads the request asks for `bites.Request` as a provided value like any other. Registration still refuses a dependency nothing provides. The same shape for `Provide`: `bites.Provide(func(ctx context.Context, s bites.Session[Login]) (User, error))`. Reopens [ADR 0102](../../adr/0102-every-route-states-its-policy-or-that-it-is-public-and-a-route-that-states-neither-is-refused.md)'s signature and the Provider ADR.
- **R9, starting the app reads like `net/http`.** The plan's `bites.Main(build func(ctx, bites.Process) (*bites.App, error))` (T1) is new to every reader. Wave 4 should measure it against `func main() { bites.Run(newApp) }` with `newApp(ctx, env) (*bites.App, error)`, keeping the roles, the `check` command and the ordered shutdown T1 exists for. To decide when wave 4 starts, with both written out.
- **Kept on purpose, with the reason written in the reference:** `Opt[T]` instead of a pointer (a pointer cannot tell absent from null, and `*string` in a Body is the bug it prevents); the `Path`, `Query`, `Body` sections (Huma's shape, common in typed Go HTTP code); declared SQL statements (sqlc's shape); `func(ctx, In) (Out, error)` (Huma, Fuego and Connect use it).

## The decisions

| | Change | Cost | ADR | Recommendation |
|---|---|---|---|---|
| R1 | One `Rules(r *bites.Rules)` method per section: constraints, default, wire name and description, one line per field by pointer. The rule methods on value types (`Length`, `Range`, `Accept`, `MaxSize`...) and the `Defaults`, `WireNames` and `Descriptions` maps are removed, so it stays one way. A type's own meaning stays on the type where Go needs it: `Values()` for an enum, `UnmarshalText` for a parsed value, `CommaSeparated()` for a list's wire form. | No request cost; a reflection pass at Registration. Every rule refusal is reworded to name the `Rules` line. A rule a type carried everywhere (a `Title` used in five Inputs) is now written in each section, or kept in a helper function that adds the lines. | 0021 revised, 0041 (defaults) revised | **Yes.** It is the largest reading gain and it moves stringly maps to compile-checked pointers. |
| R2 | `bites.Creates(show)` on the route: 201 and Location from the answer's field named like the show route's parameter, checked at Registration. `Created[T]` stays for an answer that also sets headers or cookies. | None on the request path. Two spellings for a 201 (option or wrapper) unless `Created[T]` loses `Location` and keeps only headers, which is the way to keep one. | 0013 revised | **Yes**, with `Created[T]` keeping `Header` and `Cookies` but not `Location`. |
| R3 | `modules/auth` with `Attempt`. | None. | 0104 revised (planned) | **Yes**, already wave 4. |
| R4 | `storage.PutFile` for a `FormFile`. | None. | 0106, a line | **Yes.** |
| R5 | Assertions on `bitetest.Response`, `srv.As(user)`. | None in production code. | 0027, a paragraph | **Yes.** |
| R7 | The `json` tag is a Body field's wire name; `bites.Name` only for sections with no standard tag; other tags refused with a pointer to the fix. | None on the request path (the name is resolved at Registration as now). | 0042 revised, refusal table | **Yes.** The most common thing an agent writes in a Go struct stops being a refusal. |
| R8 | A policy or Provider takes `(ctx, dep)`: the one provided type it needs, or a struct of several; `bites.Request` is a provided value. | None: the dependency is resolved at Registration as now. | 0102 and the Provider ADR revised | **Yes.** |
| R9 | `bites.Main` measured against a `bites.Run(newApp)` shape before T1 is built. | None decided yet. | T1 of `target/API.md` | **Decide in wave 4**, with both written out. |
| R6 | A shorter answer for an error path, for the wrappers that remain (`return bites.Fail[Note](err)`). | None, but a helper whose only job is to spell a zero value. With R2 most handlers return a plain value and Go's own `return Note{}, err` reads fine. | none | **No.** R2 removes most of the need. |

## What this does not change

The Input as the contract, the sections, the refusals at Registration, problem+json naming the field, policies denied by default, the allocation budget and the specs. bites stays stricter than Laravel for Go where the comparison found it safer (an unknown member is a 400, a route without a policy does not start, a column typo stops the start). The proposals only move where things are written so a reader finds them in one place.

## How to decide

Read the four "Proposed" blocks against the "today" blocks. For each of R1 to R9, answer yes, no or change. R1, R2, R7 and R8 change the most code (every Input with a rule, every 201, every renamed field, every policy), so they go first in wave 4, and the six target programs are rewritten with them before the rest of the wave starts. After the wave, the six-program study of [`report.md`](report.md) is run again with fresh agents that have not read bites's docs, as the measure of whether the shapes are now the ones an agent writes first.
