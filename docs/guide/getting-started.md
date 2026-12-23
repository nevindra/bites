# Getting started

**Write a typed HTTP API with `bites.New`, serve it with `App.ListenAndServe`, and test it with `bitetest`.**

**Reference:** [`New`, `App`, options](../reference/app.md) · **Design:** [Principles](../design/principles.md)

## Install

```sh
go get github.com/nevindra/bites
```

Requires Go 1.27+. The core has no dependencies outside the standard library.

To scaffold a full application (settings, database, migrations, tests, Dockerfile, CI), run `bites new` instead. See [A new application](./new-application.md).

## Basic setup

<!-- compiles: decls -->
```go
type Note struct {
	ID    int64
	Title string
}

// GetNote reads {id} from the path and an optional ?shout=true from the query.
type GetNote struct {
	ID    int64           `path:"id"`
	Shout bites.Opt[bool] `query:"shout"`
}

// CreateNote reads a JSON body with a required, non-empty title.
type CreateNote struct {
	Body struct {
		Title string `validate:"min=1"`
	}
}

// Notes holds what the handlers need: here, the route of one note, which Create builds the
// Location of a new note from.
type Notes struct {
	show bites.Route[GetNote]
}

func (*Notes) Get(ctx context.Context, in GetNote) (Note, error) {
	title := "a note"
	if in.Shout.Or(false) {
		title = "A NOTE"
	}
	return Note{ID: in.ID, Title: title}, nil
}

func (n *Notes) Create(ctx context.Context, in CreateNote) (bites.Created[Note], error) {
	note := Note{ID: 1, Title: in.Body.Title}
	return bites.NewCreated(note, n.show.URL(GetNote{ID: note.ID})), nil
}

func newApp() *bites.App {
	app := bites.New()
	notes := &Notes{}
	api := app.Public()
	notes.show = api.Get("/notes/{id}", notes.Get)
	api.Post("/notes", notes.Create)
	return app
}
```

A handler is `func(ctx context.Context, in In) (Out, error)`. `In` is a struct whose tags say where each field comes from. `Out` is the response, encoded as JSON with a 200.

| Tag or field | Reads | Example |
|---|---|---|
| `path:"id"` | a path segment | `/notes/7` |
| `query:"shout"` | a query parameter | `?shout=true` |
| `header:"X-Token"` | a request header | `X-Token: abc` |
| `cookie:"session"` | a cookie | `session=...` |
| a field named `Body` | the JSON body | `{"title":"buy milk"}` |

A plain field is required. `Opt[T]` may be absent. `validate:"min=1"` rejects an empty string.

To answer with a status other than 200, return a wrapper. `NewCreated` answers 201 with a `Location` header; `Route.URL` builds it from the route `Get` returned.

---

## Public and protected routes

Routes are added to a `Router`, never to the `App` directly. A `Router` comes from one of two methods:

<!-- compiles-with: var isAdmin func(context.Context, bites.Request) error -->
<!-- compiles: body -->
```go
api := app.Public()                        // anyone may call these routes
admin := app.Require(bites.Allow(isAdmin)) // only callers isAdmin allows
```

There is no `app.Get`. A route that does not state who may call it does not compile. See [Policies](./policies.md).

---

## Starting the server

<!-- compiles: decls -->
```go
func main() {
	app := newApp()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := app.ListenAndServe(ctx, ":8080"); err != nil {
		log.Fatal(err)
	}
}
```

`ListenAndServe` serves until `ctx` ends, then drains. Requests in flight get **25 seconds** to finish by default; change it with `Options.ShutdownGrace`. bites installs no signal handler of its own.

**Health checks:** `/livez` and `/readyz` are served by default.

**First run:** the log warns that `Options.Hosts` is nil. List the hosts the app serves there. Behind a proxy that checks `Host`, set `Options.TrustProxyHost` instead ([Security](./security.md#serving-only-your-own-hosts)).

For TLS, multiple listeners and proxies, see [Deploying](./deploying.md).

---

## Responses

### Success

```http
GET /notes/7?shout=true HTTP/1.1

HTTP/1.1 200 OK
Content-Type: application/json

{"id":7,"title":"A NOTE"}
```

```http
POST /notes HTTP/1.1
Content-Type: application/json

{"title":"buy milk"}

HTTP/1.1 201 Created
Location: /notes/1
Content-Type: application/json

{"id":1,"title":"buy milk"}
```

### Invalid input

Input that does not match the struct is a **400** in `application/problem+json`. The handler is not called. Every invalid field is listed, by the name the client sent:

```http
GET /notes/abc?shout=maybe HTTP/1.1

HTTP/1.1 400 Bad Request
Content-Type: application/problem+json

{"title":"Bad Request","status":400,"detail":"path.id: expected an integer (and 1 more)","errors":[{"location":"path.id","message":"expected an integer","rule":"type"},{"location":"query.shout","message":"expected true or false","rule":"type"}]}
```

The message never echoes the value the client sent. Bodies are checked the same way: an empty title or an unknown member is a 400. A body with no `Content-Type` is a **415**. See [Requests](./requests.md) and [Errors](./errors.md).

---

## Registration errors

A route whose types cannot work is refused before the first request. `App.Check` returns every such mistake at once; `ListenAndServe`, `Serve` and `bitetest.New` call it first.

<!-- compiles-with: var notes struct{ Get func(context.Context, struct{}) (int, error) } -->
<!-- compiles: body -->
```go
type GetNote struct {
	Name string `path:"name"` // the pattern says {id}
}

app.Public().Get("/notes/{id}", notes.Get)
```

```text
GET /notes/{id}: the pattern has {id}, but GetNote has no field tagged path:"id": add one, as ID string `path:"id"`
	registered at main.go:14
```

Also refused: a pointer field (use `Opt[T]` or `Null[T]`), a `Body` on a `GET`, two patterns matching the same requests, an `Upload` without `MaxBody`. A mistake visible from a single call, such as a nil handler, panics at that call.

---

## Testing

<!-- compiles: decls -->
```go
func TestTheAppRegisters(t *testing.T) {
	if err := newApp().Check(); err != nil {
		t.Fatal(err) // every mistake, each naming the route and the line
	}
}

func TestGettingANote(t *testing.T) {
	c := bitetest.New(t, newApp())
	c.Get("/notes/7").Expect(200)
}
```

`bitetest.New` serves the app in memory through the same engine as a socket. No port is opened. See [Testing](./testing.md).

---

## Modules

A feature with no third-party dependency is a package of the core module: `go get github.com/nevindra/bites` brings `cache`, `jwt`, `httpclient`, `storage` and `docsui`. A feature with one is in a module under `modules/`, one for each dependency: `modules/pg` holds `pg/jobs`, `pg/session` and the other Postgres packages. A module and the core are tagged together. `go get` of a module brings the core it needs:

```sh
go get github.com/nevindra/bites/modules/pg@latest
```

Import the package before running `go get`; `go mod tidy` removes a module nothing imports.

## Next

- [Coming from Gin, Echo or Fiber](./coming-from-gin-echo-fiber.md)
- [Coming from Huma](./coming-from-huma.md)
- [Handlers](./handlers.md)
- [Requests](./requests.md)
- [Errors](./errors.md)
- [Deploying](./deploying.md)
