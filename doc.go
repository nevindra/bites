// Package bites is an HTTP framework in which a handler's types are the contract (ADR 0010): a
// plain function taking one Input struct and returning one value and an error is a route, and its
// types produce the routing, the decoding, a 400 that names the field a client got wrong, the
// response and the OpenAPI document.
//
//	type GetUser struct {
//		Path  struct{ ID int64 }
//		Query struct{ Expand bites.Opt[bool] }
//	}
//
//	app := bites.New()
//	app.Get("/users/{id}", users.Get)
//	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
//	defer stop()
//	if err := app.Run(ctx, 25*time.Second, func() error { return app.Listen(":8080") }); err != nil {
//		log.Fatal(err)
//	}
//
// # Registration
//
// Get, Post and the other route methods are generic methods (Go 1.27) so that the Input and
// Output types are known to the compiler at the call and read once, by reflection, when the
// route is added (ADR 0007). Everything that does not fit panics there, with the route, the
// field and the file and line of the registration (RegistrationError), and nothing is left for
// the first request to find. Per request there is no reflection on the hot path: the plans are
// walked with offsets, and a typed JSON request costs two allocations (ADR 0003).
//
// # What a route can take and return
//
// An Input has the Sections Path, Query, Header, Cookie, Form and Body, and fields of any other name
// are filled by a Provider (Provide, Override). Presence is a type (Opt, Null); a few constraint
// types (NonEmpty, PositiveInt), the Length, Range, Items, Unique, Members, MultipleOf, Values and Check methods of an
// application's own named types, and a Validate method cover what types cannot. A Body may be
// JSON, Raw, bytes, Upload or BodyReader, and a Form is urlencoded, or multipart when it holds a
// FormFile, with a MaxBody derived from its files. A handler answers by what it returns: a value, a status
// wrapper such as Created, Text, Bytes, File, Stream or Events, or a OneOf2 to OneOf4 of them for a
// handler with more than one answer (Returns declares the types of an interface return, the
// fallback). Every error answer is application/problem+json.
//
// # Around the handler
//
// Middleware, Use and the first-party middleware (CORS, RequestID, Timeout) wrap the chain,
// Observers (Options.Observers: AccessLog, NewMetrics, your own) watch each request from its start to
// its real end, groups share a prefix and options, and WebSocket registers a route whose Socket
// and Inbox carry typed messages, which package realtime fans out. App.OpenAPI serves the API
// document, Options.Limits and the route options bound what a client may send, App.ListenTLS serves TLS, and App.Shutdown drains
// connections. The engine, the router and the JSON codec are in this repository and the core
// imports the standard library only. Package bitetest runs an App over in-memory connections and
// a fake Clock, with no port.
//
// # More
//
// The guide (docs/guide), the reference (docs/reference) and the design pages (docs/design) are
// written in the repository and held true by its tests, as docs/README.md maps them; the
// decisions are in docs/adr and what is not built yet is in docs/roadmap.md.
package bites
