// Package bites is an HTTP framework in which a handler's types are the contract (ADR 0010): a
// function func(ctx context.Context, in In) (Out, error) is a route, and its types produce the
// routing, the decoding, a 400 that names the field a client got wrong, the response and the
// OpenAPI document. A mistake in those types is refused when the route is registered, before the
// first request.
//
// An Input is one flat struct. Each field names where its value comes from with a path, query,
// header or cookie tag; the JSON body is the field named Body and a form is the field named Form;
// the rules of a value are tags (validate, pattern, default, example). A route is added to a Router
// from app.Public() (anyone may call) or app.Require(policy) (the policy decides); the App has no
// route methods, so a route that states neither does not compile.
//
//	type GetNote struct {
//		ID    int64           `path:"id"`
//		Shout bites.Opt[bool] `query:"shout"` // may be absent; a plain field is required
//	}
//
//	type CreateNote struct {
//		Body struct {
//			Title string `validate:"min=1,max=200" example:"buy milk"`
//		}
//	}
//
//	type Note struct {
//		ID    int64
//		Title string
//	}
//
//	func getNote(ctx context.Context, in GetNote) (Note, error) {
//		if in.ID != 1 {
//			return Note{}, bites.NotFound("no note %d", in.ID) // a 404 problem+json
//		}
//		return Note{ID: 1, Title: "buy milk"}, nil // a 200 with the value as JSON
//	}
//
//	func createNote(ctx context.Context, in CreateNote) (bites.Created[Note], error) {
//		return bites.NewCreated(Note{ID: 2, Title: in.Body.Title}, "/notes/2"), nil
//	}
//
//	func main() {
//		app := bites.New(bites.Options{})
//		api := app.Public()
//		api.Get("/notes/{id}", getNote)
//		api.Post("/notes", createNote)
//
//		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
//		defer stop()
//		if err := app.ListenAndServe(ctx, ":8080"); err != nil {
//			log.Fatal(err)
//		}
//	}
//
// A request for /notes/abc is a 400 whose problem+json lists
// {"location":"path.id","message":"expected an integer","rule":"type"} and the handler never runs.
// Go field names are written snake_case on the wire (CreatedAt is created_at), and a name that no
// rule produces is written in the field's own tag (header:"X-Api-Key").
//
// # Registration
//
// Get, Post, Put, Patch, Delete and Handle are generic methods (Go 1.27) of a Router, so that the
// Input and Output types are known to the compiler at the call and read once, by reflection, when
// the route is added (ADR 0007). Everything that does not fit is refused there, with the route, the
// field and the file and line of the registration (RegistrationError), and nothing is left for the
// first request to find. App.Check returns every refusal at once as RegistrationErrors; it is what
// ListenAndServe, Serve and bitetest.New call first, and a test that calls app.Check() on the
// function that builds the app catches them all. A mistake that needs no other route to see (a
// nil handler, a pattern that is not a pattern) panics at the call instead. Per request there is no
// reflection on the hot path, and a typed JSON request costs two allocations (ADR 0003).
//
// # What a route can take
//
// A field of an Input is one of:
//
//   - a value with a source tag: path:"id", query:"page", header:"X-Token" or cookie:"session". A
//     plain field is required, Opt[T] may be absent (Some, OptOf), Null[T] may be JSON null, and a
//     pointer is refused because it cannot say which. A slice reads a repeated key (?tag=a&tag=b),
//     not one value a,b, unless it is tagged query:"tags,comma" (a header slice is always a comma
//     list). A plain slice is required like any plain field, so a GET without the key is a 400
//     required, and Opt[[]string] is the optional form. A map with a query tag reads
//     ?filter[name]=x.
//   - the field named Body, the request body: a struct, slice or map read as JSON, a struct with
//     an XMLName field read as XML, or Raw[T], []byte, Upload (a file streamed to disk) or
//     BodyReader. A string is refused, and so is a Body on a GET, HEAD or DELETE route.
//   - the field named Form, a struct of urlencoded members tagged form:"name", or multipart when a
//     member is a FormFile.
//   - a value some Provider makes (App.Provide, Router.Provide): a signed-in User, a database
//     handle. It carries no tag.
//   - a field of type Request, the read-only view of the request head (ClientAddr, Method, Header),
//     for what has no field of its own. It carries no tag and needs no Provider.
//
// A tag key that is not one of those is refused with the one to write instead, so a habit from
// another framework (json on an Input field, binding:"required") stops at Registration. The rules
// are tags in the words of go-playground/validator, comma-separated in validate:"...", checked
// where the field decodes and stated in the API document:
//
//   - min=, max=, len=: a string's length in characters (not bytes), a slice's or map's count of
//     items, or a number's value, inclusive: validate:"min=1,max=200".
//   - gt=, lt=: a float's exclusive bounds (an integer's bounds are written min= and max=, both
//     included, and gt= or lt= on one is refused); multipleof=: a number's step.
//   - oneof=a b c: the values allowed, space-separated, for a string or a number.
//   - email, url, uri, uuid, hostname, ipv4, ipv6, ip, date, datetime: a string's format.
//   - unique: a slice's items are distinct. dive: the rules after it apply to each item of a slice
//     or map, as validate:"max=10,dive,min=1,max=32".
//   - readonly: a member of a Body the server sends and a client may not.
//   - accept=image/png image/jpeg, maxsize=5MiB, width=64-4096, height=64-4096: a FormFile's type
//     read from its content, its size and an image's pixel bounds.
//
// Beside validate, pattern:"^[a-z]+$" is a regular expression a string must match (the subset that
// Go and a browser agree on), default:"50" the value of an absent field, and example:"..." what the
// API document shows. A plain field is required and an Opt[T] may be absent, so required and
// omitempty are not words; gte and lte are min and max, eq is oneof, alpha and its kin are a
// pattern, and a word that is not a rule is refused naming the nearest one. A rule across fields
// (eqfield, required_if) is the Input's Validate() error method on the pointer receiver, which
// returns bites.Invalid(&in.Body.End, "must be after the start") or bites.InvalidAt("query.until",
// "must not be before query.since") to name the field. MaxBody, MaxParts and the other route
// options bound what a client may send.
//
// # What a route returns
//
// A handler answers by what it returns: a value (200, JSON), a status wrapper such as Created,
// Accepted, NoContent, Redirect, Text, Bytes, File, Stream or Events, or a OneOf2 to OneOf4 of them
// for a handler with more than one answer (Returns declares the types of an interface return).
// Created, OK and Accepted hold the value in a Body field. An error answers as the status it carries:
// bites.NotFound("..."), BadRequest, Conflict, Forbidden, Unauthorized and the rest of the
// constructors of a StatusError, or NewError(status, ...) for another; any other error is a 500
// with no message, logged. Every error answer is application/problem+json. A handler never holds a
// writer: the response comes only from the return value (ADR 0009).
//
// # Policies and Providers
//
// app.Require(bites.Allow(fn)) says who may call: fn asks for what it needs as its second
// parameter, as a Provider does, and its error is the answer:
//
//	func onlyAdmins(ctx context.Context, d struct {
//		Role string `header:"X-Role"` // a missing header is a 400 naming header.X-Role
//	}) error {
//		if d.Role != "admin" {
//			return bites.Forbidden("this route is for administrators")
//		}
//		return nil
//	}
//
//	app.Require(bites.Allow(onlyAdmins)).Delete("/notes/{id}", deleteNote)
//
// Authenticated[User](), APIKey, BearerToken and AnyOf make the common ones (seal.SignedURL one for a
// signed link), and Public() states that none is needed. Router.Group(prefix) shares a prefix, and
// Router.Use or the route option Use(...) adds Middleware.
//
// # Running it
//
// bites.New takes one Options struct (Limits, Logger, Observers, TrustedProxies, ShutdownGrace and
// the rest), and a zero field is its safe default. app.ListenAndServe(ctx, addr) serves until ctx
// ends, then drains the requests in flight and returns; Serve takes a listener (ListenUnix makes
// one for a unix socket), and the ListenOption values TLS and ProxyProtocol serve TLS and read a
// proxy's header. The framework installs no signal handler: signal.NotifyContext is the
// application's. /livez and /readyz are answered with no setting.
//
// A database pool, a queue consumer or a scheduler is a Component, given to app.Manage in the order
// it must start: a value with ComponentName and Migrate, Migrations, Check, Run, Ready or Close
// methods, which the app runs before any route is served and stops, in reverse, after the drain. job.Every and job.Cron
// run a function on a schedule, and job.Worker runs one until the app stops, each as a Component.
//
// # Around the handler
//
// Middleware (middleware.CORS, CSRF, RequestID and SecurityHeaders, or your own, combined with Wrap)
// and Observers (observe.AccessLog, observe.NewMetrics, or your own) watch each request from its
// start to its real end; Timeout, MaxInFlight and BodyTimeout are route options. Router.WebSocket registers a route whose Socket and Inbox carry typed messages,
// which package realtime fans out to every instance. Router.OpenAPI serves the API document
// (App.OpenAPIDocument returns it as bytes, and App.OpenAPIInfo serves nothing), Options.Limits bounds what a client may send, and the
// route options Summary, Description, Tag, Deprecated, ErrorStatus and ErrorBody describe a route in it. The
// engine, the router and the JSON codec are in this repository and the core imports the standard
// library only.
//
// # Packages for the features an app opts into
//
// Sessions are in bites/session, sealed values and signed URLs in bites/seal, the first-party
// middleware in bites/middleware, schedules and workers in bites/job, and the access log, metrics
// and trace context in bites/observe. Rate limits are in bites/limit, idempotency keys in
// bites/idempotency and fan-out to sockets in bites/realtime (ADR 0124).
//
// # Testing
//
// Package bitetest runs an App over in-memory connections, through the same engine a socket would
// reach, with a fake Clock and no port:
//
//	func TestGetNote(t *testing.T) {
//		c := bitetest.New(t, newApp()) // runs app.Check, then serves
//		c.Get("/notes/1").Expect(200)
//		c.Get("/notes/abc").Expect(400).ExpectInvalid("path.id")
//		c.Post("/notes", map[string]any{"title": ""}).Expect(400).ExpectInvalid("body.title")
//		note := c.Get("/notes/1").Expect(200).JSON[Note]()
//		_ = note
//	}
//
// # More
//
// The guide (docs/guide), the reference (docs/reference) and the design pages (docs/design) are
// written in the repository and held true by its tests, as docs/README.md maps them; the
// decisions are in docs/adr and what is not built yet is in docs/roadmap.md.
package bites
