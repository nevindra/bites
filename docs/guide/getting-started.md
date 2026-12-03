# Getting started

**Install bites, write a typed app of two routes, and see what a client gets when it is right, when it is wrong, and when you are.**

**Reference:** [`New`, `App`, options](../reference/app.md) · **Design:** [Principles](../design/principles.md)

## Requirements

**bites needs Go 1.27 or later.** Its route methods (`app.Get`, `app.Post`) are generic methods, which Go gained in 1.27, so that the compiler knows a handler's Input and output types at the call ([ADR 0004](../adr/0004-go-1-27-minimum.md)). The core imports the standard library only ([ADR 0006](../adr/0006-no-third-party-dependency-in-the-core.md)), so adding it adds no other module to yours.

## Installing the module

**Add the module and import the package `bites`.** The module path is `github.com/nevindra/bites` and the package is named `bites`, because a Go package name cannot contain a hyphen.

```sh
go get github.com/nevindra/bites
```

**A module under `modules/` is fetched by the commit it is wanted at until the first tag** ([ADR 0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md)): `go get github.com/nevindra/bites/modules/pgjobs@<commit>`, the newest commit of master. Import it in the code first, then fetch it, since `go mod tidy` removes a requirement no package imports. Each module requires the core, and a module beside it, at the commit it was last built against, so `go get` resolves them with no `replace`; ask for the core at the same commit when the application uses both, so the two agree: `go get github.com/nevindra/bites@<commit>`.

**To start a whole application rather than this example, run `bites new`**: it writes the settings, the database, migrations, a resource with its tests, a Dockerfile, a CI workflow and the `AGENTS.md` an agent reads first ([A new application](./new-application.md)). This page builds the pieces by hand, to show what each one is.

Before 1.0 a release may change an API when that makes the design cleaner, and says what to change ([ADR 0034](../adr/0034-versioning-before-1-0.md)).

## Writing a first app

**A route is a plain function that takes a context and one Input struct and returns a value and an error.** The Input names where each field comes from by the name of its section: `Path`, `Query`, `Header`, `Cookie` or `Body` ([ADR 0010](../adr/0010-one-input-struct-with-sections-by-field-name.md)). Nothing else is declared: no tags, no binding calls, no schema.

<!-- compiles: decls -->
```go
type Note struct {
	ID    int64
	Title string
}

// GetNote reads {id} from the path and an optional ?shout=true from the query.
type GetNote struct {
	Path  struct{ ID int64 }
	Query struct{ Shout bites.Opt[bool] }
}

// CreateNote reads a JSON body with a required, non-empty title.
type CreateNote struct {
	Body struct{ Title bites.NonEmpty }
}

// Notes holds what the handlers need: here, the route of one note, which Create builds the
// Location of a new note from.
type Notes struct {
	show bites.Route[GetNote]
}

func (*Notes) Get(ctx context.Context, in GetNote) (Note, error) {
	title := "a note"
	if in.Query.Shout.Or(false) {
		title = "A NOTE"
	}
	return Note{ID: in.Path.ID, Title: title}, nil
}

func (n *Notes) Create(ctx context.Context, in CreateNote) (bites.Created[Note], error) {
	note := Note{ID: 1, Title: string(in.Body.Title)}
	return bites.CreatedAt(n.show, note, func(in *GetNote) { in.Path.ID = note.ID }), nil
}

func newApp() *bites.App {
	app := bites.New()
	notes := &Notes{}
	notes.show = app.Get("/notes/{id}", notes.Get, bites.Public())
	app.Post("/notes", notes.Create, bites.Public())
	return app
}
```

`Get` returns a `Note`, which is answered as a 200 with the value as JSON. `Create` returns [`Created`](../reference/responses.md#created), a wrapper that makes the status 201 and sets the `Location` header ([ADR 0013](../adr/0013-other-statuses-are-wrapper-types.md)); [`CreatedAt`](../reference/responses.md#createdat) builds that URL from the `Route` that `app.Get` returned, so it is the route's own ([ADR 0107](../adr/0107-a-route-method-returns-a-typed-route-whose-url-is-built-from-the-routes-own-input-type.md)). `Opt` says a field may be absent ([`Opt`](../reference/input.md#opt)), and [`NonEmpty`](../reference/input.md#nonempty) says a string must not be empty. A plain field is required ([ADR 0041](../adr/0041-presence-is-a-type.md)).

The routes are added with [`App.Get`](../reference/app.md#appget) and [`App.Post`](../reference/app.md#apppost) on an app made by [`New`](../reference/app.md#new). **Every route states who may call it**: [`Public()`](../reference/policies.md#public) says anyone may, and [`Policy(fn)`](../reference/policies.md#policy) gives the function that decides; a route that says neither is refused at start with a message that says which to add ([ADR 0102](../adr/0102-every-route-states-its-policy-or-that-it-is-public-and-a-route-that-states-neither-is-refused.md)). An app whose every route is open writes `app.Public()` once; see [Policies](./policies.md) for signed-in users, admin groups and the rest. The handlers are method values of a struct, which is how a handler reaches a database: see [Handlers](./handlers.md#handlers-that-need-a-service).

## Running it

**[`App.Run`](../reference/app.md#apprun) serves until the context you give it ends, then shuts the app down and returns once the requests in flight have finished.** Its last argument says where to listen: a function that calls [`App.Listen`](../reference/app.md#applisten) with the address.

<!-- compiles: decls -->
```go
func main() {
	app := newApp()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := app.Run(ctx, 20*time.Second, func() error { return app.Listen(":8080") }); err != nil {
		log.Fatal(err)
	}
}
```

The context ends on Ctrl-C or SIGTERM, and `Run` then gives the requests in flight up to 20 seconds to finish. The framework installs no signal handler of its own ([ADR 0029](../adr/0029-shutdown-drains-and-then-closes.md)); `signal.NotifyContext` is the application's. [Deploying](./deploying.md) covers TLS, several listeners, proxies and what shutdown does with requests in flight.

## What a client sees for a good request

**A route that returns a value answers 200 with the JSON of that value.**

```http
GET /notes/7?shout=true HTTP/1.1
Host: localhost:8080

HTTP/1.1 200 OK
Content-Type: application/json
Content-Length: 25

{"id":7,"title":"A NOTE"}
```

A `POST` with a title answers the 201 the wrapper declared:

```http
POST /notes HTTP/1.1
Host: localhost:8080
Content-Type: application/json

{"title":"buy milk"}

HTTP/1.1 201 Created
Location: /notes/1
Content-Type: application/json

{"id":1,"title":"buy milk"}
```

## What a client sees for a bad request

**A mistake in the input is a 400 that names every field the client got wrong, in the names the client uses.** The body is `application/problem+json` ([ADR 0012](../adr/0012-client-errors-are-400-problem-json.md)), and each entry of `errors` has a `location` and a `message`. The message never contains the value the client sent.

```http
GET /notes/abc?shout=maybe HTTP/1.1
Host: localhost:8080

HTTP/1.1 400 Bad Request
Content-Type: application/problem+json

{"title":"Bad Request","status":400,"errors":[{"location":"path.id","message":"expected an integer"},{"location":"query.shout","message":"expected true or false"}]}
```

Your handler did not run, and you wrote no code for this answer. The same holds for a body: an empty title, a member the type does not have, and a missing `Content-Type` are each refused before `Create` is called ([Requests](./requests.md), [Errors](./errors.md)).

## What a Registration refusal looks like

**A mistake in the types is refused when the route is registered, before the first request, and the program stops.** The panic is a [`RegistrationError`](../reference/app.md#registrationerror) whose text names the route, the field and the file and line of the call ([ADR 0007](../adr/0007-mistakes-are-refused-at-registration.md)). Suppose the pattern names `{id}` and the Input forgot to declare it:

```go
type GetNote struct {
	Path struct{ Name string } // the pattern says {id}
}

app.Get("/notes/{id}", notes.Get)
```

```text
panic: GET /notes/{id}: the pattern has {id}, but GetNote.Path has no field for it
	registered at main.go:14
```

The same happens for a pointer field (use `Opt[T]` or `Null[T]`), a `Body` on a `GET`, two patterns that match the same requests, an `Upload` route with no `MaxBody`, and every other way a route cannot work. A refusal is output: each one has a row in the refusal table of the tests, so the message is something to read, not something to guess.

## Catching every refusal with one test

**Build the app in a test, and every refusal in the program fails that test.** Registration happens when the routes are added, not when a request arrives, so building the app is all it takes. Keep the routes in one function that returns the app, as `newApp` above does, and call it:

<!-- compiles: decls -->
```go
func TestTheAppRegisters(t *testing.T) {
	newApp() // a Registration mistake panics here, naming the route and the line
}

func TestGettingANote(t *testing.T) {
	srv := bitetest.Start(t, newApp())
	resp := srv.Do(bitetest.Request{Method: "GET", Target: "/notes/7"})
	if resp.Status != 200 {
		t.Fatalf("status %d: %s", resp.Status, resp.Text())
	}
}
```

[`bitetest.Start`](../reference/bitetest.md#biteteststart) serves the app over memory, through the same engine a socket would reach, so the second test needs no port ([Testing](./testing.md), [ADR 0027](../adr/0027-an-in-memory-entry-point-runs-the-engine-path.md)).

## Where to go next

- [A new application](./new-application.md): `bites new`, the layout of an application, and sign-in with `-auth`.
- [Handlers](./handlers.md): the handler's shape, services, the context, and what a handler must not do.
- [Requests](./requests.md): everything the five sections can read.
- [Responses](./responses.md): statuses, headers and cookies.
- [Errors](./errors.md): the answers you return on purpose.
- [Deploying](./deploying.md): TLS, shutdown and proxies.
