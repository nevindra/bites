# Getting started

**Install bites, write a typed app of two routes, and see what a client gets when it is right, when it is wrong, and when you are.**

**Reference:** [`New`, `App`, options](../reference/app.md) · **Design:** [Principles](../design/principles.md)

## Requirements

**bites needs Go 1.27 or later.** Its route methods (`Get`, `Post` and the rest of a [`Router`](../reference/app.md#router)) are generic methods, which Go gained in 1.27, so that the compiler knows a handler's Input and output types at the call ([ADR 0004](../adr/0004-go-1-27-minimum.md)). The core imports the standard library only ([ADR 0006](../adr/0006-no-third-party-dependency-in-the-core.md)), so adding it adds no other module to yours.

## Installing the module

**Add the module and import the package `bites`.** The module path is `github.com/nevindra/bites` and the package is named `bites`, because a Go package name cannot contain a hyphen.

```sh
go get github.com/nevindra/bites
```

**A module under `modules/` is fetched by the commit it is wanted at until the first tag** ([ADR 0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md)): `go get github.com/nevindra/bites/modules/pgjobs@<commit>`, the newest commit of master. Import it in the code first, then fetch it, since `go mod tidy` removes a requirement no package imports. Each module requires the core, and a module beside it, at the commit it was last built against, so `go get` resolves them with no `replace`; ask for the core at the same commit when the application uses both, so the two agree: `go get github.com/nevindra/bites@<commit>`.

**To start a whole application rather than this example, run `bites new`**: it writes the settings, the database, migrations, a resource with its tests, a Dockerfile, a CI workflow and the `AGENTS.md` an agent reads first ([A new application](./new-application.md)). This page builds the pieces by hand, to show what each one is.

Before 1.0 a release may change an API when that makes the design cleaner, and says what to change ([ADR 0034](../adr/0034-versioning-before-1-0.md)).

## Writing a first app

**A route is a plain function that takes a context and one Input struct and returns a value and an error.** The Input names where each field comes from with its own tag: `path:"id"`, `query:"page"`, `header:"X-Token"` or `cookie:"session"`, and a field named `Body` is the body ([ADR 0010](../adr/0010-one-input-struct-with-sections-by-field-name.md)). Nothing else is declared: no binding calls, no schema.

<!-- compiles: decls -->
```go
type Note struct {
	ID    int64
	Title string
}

// GetNote reads {id} from the path and an optional ?shout=true from the query.
type GetNote struct {
	ID int64 `path:"id"`
	Shout bites.Opt[bool] `query:"shout"`
}

// CreateNote reads a JSON body with a required, non-empty title.
type CreateNote struct {
	Body struct{ Title string `validate:"min=1"` }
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
	return bites.Created[Note]{Body: note, Location: n.show.URL(GetNote{ID: note.ID})}, nil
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

`Get` returns a `Note`, which is answered as a 200 with the value as JSON. `Create` returns [`Created`](../reference/responses.md#created), a wrapper that makes the status 201 and sets the `Location` header ([ADR 0013](../adr/0013-other-statuses-are-wrapper-types.md)); `Route.URL` builds that URL from the `Route` that `Get` returned, so it is the route's own ([ADR 0107](../adr/0107-a-route-method-returns-a-typed-route-whose-url-is-built-from-the-routes-own-input-type.md)). `Opt` says a field may be absent ([`Opt`](../reference/input.md#opt)), and a `validate:"min=1"` tag says a string must not be empty ([rule tags](../reference/input.md#rule-tags)). A plain field is required ([ADR 0041](../adr/0041-presence-is-a-type.md)).

The routes are added to a [`Router`](../reference/app.md#router), which comes only from [`App.Public`](../reference/policies.md#apppublic) or [`App.Require`](../reference/policies.md#apprequire), on an app made by [`New`](../reference/app.md#new). **Every route states who may call it by the Router it is on**: `app.Public()` says anyone may, and `app.Require(bites.Allow(fn))` gives the function that decides ([`Allow`](../reference/policies.md#allow)). The app has no `Get` of its own, so a route that states neither does not compile ([ADR 0102](../adr/0102-every-route-states-its-policy-or-that-it-is-public-and-a-route-that-states-neither-is-refused.md)). Keep the Router in a variable to add several routes to it; see [Policies](./policies.md) for signed-in users, admin groups and the rest, and [Routing](./routing.md) for patterns and groups. The handlers are method values of a struct, which is how a handler reaches a database: see [Handlers](./handlers.md#handlers-that-need-a-service).

## Running it

**[`App.ListenAndServe`](../reference/app.md#applistenandserve) listens on an address and serves until the context you give it ends, then drains the app and returns once the requests in flight have finished.** Settings go to `New` in one [`Options`](../reference/app.md#options) struct, and a zero field is its safe default.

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

The context ends on Ctrl-C or SIGTERM, and `ListenAndServe` then gives the requests in flight up to `Options.ShutdownGrace` (25 seconds when zero) to finish, and returns nil. The framework installs no signal handler of its own ([ADR 0029](../adr/0029-shutdown-drains-and-then-closes.md)); `signal.NotifyContext` is the application's. The app also answers `/livez` and `/readyz` with no setting, for an orchestrator's probes. [Deploying](./deploying.md) covers TLS, several listeners, proxies and what shutdown does with requests in flight.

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

{"title":"Bad Request","status":400,"errors":[{"location":"path.id","message":"expected an integer","rule":"type"},{"location":"query.shout","message":"expected true or false","rule":"type"}]}
```

Your handler did not run, and you wrote no code for this answer. The same holds for a body: an empty title, a member the type does not have, and a missing `Content-Type` are each refused before `Create` is called ([Requests](./requests.md), [Errors](./errors.md)).

## What a Registration refusal looks like

**A mistake in the types is refused before the first request, and the program does not start.** The routes are recorded as they are added and compiled by [`App.Check`](../reference/app.md#appcheck), which `ListenAndServe`, `Serve` and `bitetest.New` call first. It returns every mistake at once, as [`RegistrationErrors`](../reference/app.md#registrationerrors), each a [`RegistrationError`](../reference/app.md#registrationerror) whose text names the route, the field and the file and line of the call ([ADR 0007](../adr/0007-mistakes-are-refused-at-registration.md)). Suppose the pattern names `{id}` and the Input forgot to declare it:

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

The same happens for a pointer field (use `Opt[T]` or `Null[T]`), a `Body` on a `GET`, two patterns that match the same requests, an `Upload` route with no `MaxBody`, and every other way a route cannot work. A refusal is output: each one has a row in the refusal table of the tests, so the message is something to read, not something to guess. A mistake that needs no other route to see (a nil handler, a pattern that is not a pattern) panics at the call instead.

## Catching every refusal with one test

**Build the app in a test and call `Check`, and every refusal in the program fails that test.** Keep the routes in one function that returns the app, as `newApp` above does, and check it:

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

[`bitetest.New`](../reference/bitetest.md#bitetestnew) serves the app over memory, through the same engine a socket would reach, so the second test needs no port ([Testing](./testing.md), [ADR 0027](../adr/0027-an-in-memory-entry-point-runs-the-engine-path.md)).

## Where to go next

- [Coming from Gin, Echo or Fiber](./coming-from-gin-echo-fiber.md): what you wrote there, task by task, and what you write here.
- [A new application](./new-application.md): `bites new`, the layout of an application, and sign-in with `-auth`.
- [Handlers](./handlers.md): the handler's shape, services, the context, and what a handler must not do.
- [Requests](./requests.md): everything a request can carry into an Input.
- [Responses](./responses.md): statuses, headers and cookies.
- [Errors](./errors.md): the answers you return on purpose.
- [Deploying](./deploying.md): TLS, shutdown and proxies.
