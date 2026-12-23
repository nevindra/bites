# bites

A Go HTTP framework in which a handler's types are the contract: the route, the decoded input, the client errors and the API description all come from the types the handler already declares.

## Routes and handlers

**Typed handler**:
A function that takes a context and one Input and returns an output value and an error; it never sees the connection or the response writer.
_Avoid_: controller, endpoint function

**Input**:
The one flat struct a typed handler takes: each field says where its value comes from with a source tag, is the `Body` or the `Form`, or is a value a Provider gives.
_Avoid_: request struct, params, DTO

**Source tag**:
The tag of a field of an Input that says where its value comes from: `path:"id"`, `query:"page"`, `header:"X-Token"` or `cookie:"session"`, whose value is the exact name a client sends, no naming policy applied. A field named `Body` or `Form` is the body by its name and takes no source tag, and an untagged field of another name is a provided type. The `Path`, `Query`, `Header` and `Cookie` sections of earlier versions are retired and refused ([ADR 0010](docs/adr/0010-one-input-struct-with-sections-by-field-name.md)).
_Avoid_: section, binding, bind tag, `uri` or `param` tag

**Comma-separated list**:
A slice field whose `query` or `header` tag ends in `,comma` (`query:"stage,comma"`), which a client sends as one value (`?stage=won,lost`); a slice field without it is filled from repeated keys, and an element cannot contain a comma.
_Avoid_: CSV (the type of that name is gone), a `CommaSeparated` method (retired), delimited list, split list

**Query map**:
A `map[K]V` field with a `query` tag, read as `?filter[name]=x&filter[age]=3` (the OpenAPI `deepObject` style); a key type that decodes itself decides the keys allowed, a member sent twice is a 400, and the number of members is bounded by `validate:"max=n"` or `MaxFields`.
_Avoid_: deep object, bracket syntax, nested query

**Date**:
`Date`, a calendar date with no time of day and no zone, read and written as `YYYY-MM-DD` and described as `format: date`; it has no instant, so it has no `Time` method and `In(loc)` names the zone.
_Avoid_: civil date type, date-only time

**Route**:
The `Route[In]` a route method returns, the one way to write the URL of that route (`route.URL(in)` from an Input value, or `Signer.SignURL` for a signed one) from the types of its own Input, so a `Location`, a link in a body or the path of a signed URL cannot drift from the route; it has no string name, the value is the name, and a mistake that depends on a value panics with a `*LinkError` ([ADR 0107](docs/adr/0107-a-route-method-returns-a-typed-route-whose-url-is-built-from-the-routes-own-input-type.md)).
_Avoid_: named route, route name, URL helper, path helper, reverse routing, URL generator

**Router**:
The value routes are added to, `*bites.Router`: it comes only from `app.Public()` (anyone may call its routes) or `app.Require(policy, more...)` (its routes run those policies), so a route with no decision about who may call it does not compile; the App has no route method. `r.Group(prefix)` and `r.Require(p, more...)` make a Router from it that keeps its prefix, policies, middleware and Providers and adds its own, and `r.Use`, `r.UseEach` and `r.Provide` give it more, whatever the order of the calls ([ADR 0102](docs/adr/0102-every-route-states-its-policy-or-that-it-is-public-and-a-route-that-states-neither-is-refused.md), [ADR 0048](docs/adr/0048-groups-and-the-order-things-run-in.md)).
_Avoid_: group (the type of that name is gone), sub-router, mux, route group, scope object

**Identifier**:
The key an application shows its clients, made by `bites.NewID(ctx)` (a version 7 `uuid.UUID`) or `bites.NewULID(ctx)` (a `ULID`) from the time on the app's clock and a counter, so it cannot be guessed and sorts in the order it was made; the UUID is for Postgres and other systems' vocabulary, the ULID for one a person or a URL carries, and both are kept in a `uuid` column ([ADR 0109](docs/adr/0109-a-public-id-is-a-uuid-version-7-or-a-ulid-made-on-the-apps-clock-and-ordered-by-when-it-was-made.md)).
_Avoid_: public id, sequence number in a URL, random id, `uuid.New()` for a key, snowflake, KSUID, nanoid

**ULID**:
`bites.ULID`, a 128-bit identifier of 26 Crockford base32 characters (upper case written, either case read) whose first 48 bits are its time in milliseconds, read in every text source and a JSON body, described as `format: ulid` with a pattern, and stored as a `uuid` column; a text that is not one is a 400 saying `expected a ULID`.
_Avoid_: ulid string, short id

**Registered text type**:
A type from another module that the app told the framework has a text form and an OpenAPI format, with `TextFormat[T](format)` in `Options.Types`; it decodes with its own `UnmarshalText` and says the format's sentence when a value does not.
_Avoid_: custom scalar, type adapter

**Registered JSON type**:
A type that writes or reads its own JSON, such as a database timestamp, whose shape the app declared with `JSONSchemaOf[T](JSONSchema{...})` in `Options.Types` because the API document cannot read a method; without that, or `JSONSchema{Type: "any"}` for free-form JSON, a field of it is refused at Registration. `json.RawMessage` is free-form by name.
_Avoid_: custom JSON scalar, schema override

**Form**:
The Input field named `Form`, in place of `Body`: a struct whose members are the form's fields, named by a `form:"name"` tag or the naming policy, read as `application/x-www-form-urlencoded` with the text decoding of a query field when it has no file member (a list is a repeated key, a mistake is located as `body.name`), and as a multipart Form when it holds a file member. A Form and a Body in one Input are refused.
_Avoid_: `Form[T]`, `Multipart[T]`, `.Value` (they were removed)
_Avoid_: form binding, form params

**Provider**:
A function `func(ctx, d D) (T, error)` given to `app.Provide` or `r.Provide` for a type `T`, which fills Input fields of that type, such as the authenticated user. `D` says what it needs: a named type is one dependency (a provided type, `Request` or a Credential) and an unnamed struct is a Bundle of several. A Provider runs only on the routes that ask for its type.
_Avoid_: extractor, injector, resolver, Override (a Router's Provider replaces the app's for its routes, and `Check` logs it; there was a call of that name until 2026-12-04, now gone)

**Scope**:
Where `Use`, `UseEach`, `Provide` and `Require` apply: the app, a Router, a Router made from it, or one route, each enclosing the next. A scope has one Provider for a type; a Router's Provider replaces the app's or an enclosing Router's for its routes. Policies are a Router's: a Router from `app.Public()` has none, and one made by `Require` adds to those around it.
_Avoid_: level, layer, container

**Policy**:
The value that decides who may call a route, a `bites.Policy` made only by the Policy constructors: `bites.Allow(fn)` takes `func(ctx, d D) error`, a Provider that returns no value, whose dependencies come from the route's Providers and whose error is the answer. It is given to `app.Require`; every route is on a Router that states one, or is Public, and the policies of every Router around a route all run, outermost first, and each must allow ([ADR 0102](docs/adr/0102-every-route-states-its-policy-or-that-it-is-public-and-a-route-that-states-neither-is-refused.md)).
_Avoid_: guard for a Policy (a Guard is the Policy compiled for a request that is not an HTTP route, below), authorizer, permission middleware, access rule

**Guard**:
A Policy, or several, compiled by `app.Check` with the app's Providers to check a request that did not come through an HTTP route: `app.Guard(p, more...)` makes a `bites.Guard`, and its `Check(ctx, bites.GuardRequest{...})` returns nil or a `*bites.GuardError` with the status an HTTP route would have answered. It is how `grpcbites` runs the app's policies before a gRPC call, so who may call is written once ([ADR 0121](docs/adr/0121-a-grpc-service-is-served-by-a-module-on-its-own-listener-and-its-policies-are-the-apps-through-a-guard.md)). It decides allow or deny only.
_Avoid_: interceptor or auth middleware for it, a Policy called a guard

**Public**:
The statement that anyone may call a route: `app.Public()` is the Router whose routes run no Policy. Nothing opens a Router that has a policy, so a route can be closed further inside a scope and never opened. A gRPC service is public when it is registered on `srv.Public()` of `grpcbites` ([ADR 0102](docs/adr/0102-every-route-states-its-policy-or-that-it-is-public-and-a-route-that-states-neither-is-refused.md), [ADR 0121](docs/adr/0121-a-grpc-service-is-served-by-a-module-on-its-own-listener-and-its-policies-are-the-apps-through-a-guard.md)).
_Avoid_: anonymous, unauthenticated, allow-all, open route

**Registrar**:
Where a gRPC service is registered in `grpcbites`: `srv.Public()` or `srv.Require(policy)` returns one, and nothing else does, so a service states who may call it as a route does through its Router. It is a `grpc.ServiceRegistrar`, so the generated `RegisterXServer` takes it ([ADR 0121](docs/adr/0121-a-grpc-service-is-served-by-a-module-on-its-own-listener-and-its-policies-are-the-apps-through-a-guard.md)).
_Avoid_: calling the `*grpcbites.Server` a registrar, since it registers nothing

**Wire name**:
The name a client sends or receives for a field: the exact name in its source tag (`query:"per-page"`), a `form` or `json` tag, or for a member with none the Go name turned by the Naming policy.
_Avoid_: key, param name

**Naming policy**:
The one application-wide rule that turns Go field names into Wire names.
_Avoid_: case style, field mapping

**Validate**:
The `Validate() error` method an Input may have, on the Input's pointer receiver, run once after every field has decoded without an error; its located errors (`Invalid(&in.Field, ...)`, found from the field's address, or `InvalidAt("body.sku", ...)` by location from a handler) are answered in the same 400 as decoding errors. The rules of one field are its Rule tags.
_Avoid_: validator, validation method on a copy (a value receiver is refused)

**Rule tag**:
A tag of a field that states its rules, parsed once at Registration: `validate` in go-playground/validator's words (`min`, `max`, `len`, `gt`, `lt`, `multipleof`, `oneof`, `unique`, `dive`, `readonly`, the format words, and a FormFile's `accept`, `maxsize`, `width`, `height`), `pattern`, `default` and `example`. A rule is checked wherever the field decodes and stated in the API description beside it; an unknown word, a rule unfit for the type and a word bites leaves out (`gte`, `required`) are refused naming what to write ([ADR 0021](docs/adr/0021-validation-is-a-method-and-a-few-constraint-types.md)).
_Avoid_: validation tag, constraint method, binding

**Member**:
One name and value of a JSON object, and what `validate:"max=n"` counts on a map ([ADR 0021](docs/adr/0021-validation-is-a-method-and-a-few-constraint-types.md)). A list has items and an object has members, as RFC 8259 says.
_Avoid_: property, entry, field (for a map's), key (for the whole pair), a `Members` method (retired)

**Error mapper**:
A function given in `Options.ErrorMapper` that turns an error of a type the application does not own (a driver's) into the `StatusError` it stands for. It is asked only when the error's chain has no status of its own (ADR 0049).
_Avoid_: error handler, error middleware, recoverer

**Status wrapper**:
A generic output type such as `Created[T]` that gives a success response a status other than 200.
_Avoid_: response object, result type

**Validator**:
The version of what an answer holds, sent as an `ETag` so a client can ask whether it changed: an `ETag` made by `ETagOf(version)` and carried in the `ETag` field of an `OK[T]`, a `Created[T]` or an `Accepted[T]`, answered with a 304 when a GET of an `OK` already has it, and sent back by a write in `If-Match`. A version of a record the application owns, or `ETagOfBody()` when it has none.
_Avoid_: etag middleware, cache key, checksum

**SetCookie**:
The output type of one cookie an answer sets, a `Set-Cookie` header with safe defaults, in the `Cookies` field of a wrapper. Named for the header it becomes, so it is not taken for a `cookie` field, which reads what a request sends back.
_Avoid_: Cookie (the field), response cookie

**IfMatch**:
An Input field, `IfMatch`, tagged `header:"If-Match"`, that carries the version the client read; the handler checks it against the current version with `Check`, a 412 when it is stale and a 428 when the request sent none.
_Avoid_: precondition field, optimistic lock, version header

**Stream**:
A response whose body is written over time by a function the handler returns, after its status and headers are fixed. The function runs after the handler and every middleware have returned, and receives a StreamWriter that works only while it runs.
_Avoid_: chunked response, writer

**StreamWriter**:
The writer a Stream's function receives. It buffers up to 64 KiB, sends a chunk on `Flush`, when full and when the function returns, and fails every write after the function has returned.
_Avoid_: response writer, ResponseWriter

**Events**:
The one Server-Sent Events response, `Events[T]`: a Stream that is live by construction, whose events carry a value of one type `T`, written as JSON by an encoder compiled at Registration. Its function `Run` sends values through an EventSender (`Send(v)`, `SendEvent(Event{ID, Name, Retry}, v)`, `Comment`), a stream of text is an `Events[string]`, and the API document states `T` as the data of each event ([ADR 0030](docs/adr/0030-streaming-is-a-return-type.md)).
_Avoid_: SSE as the name of a type (the protocol is Server-Sent Events, the type is Events; the `SSE` type and its `EventWriter` were removed), typed SSE, JSON stream, event stream handler

**Event reader**:
One Server-Sent Events stream of a key of a Topics, the answer `Topics.Events(key)` returns: it opens with a comment, gets each message of the key encoded once for every reader, holds a queue bounded in bytes by `Limits.SendQueue`, is sent the GapNotice and ended when it falls behind, and gets a keep-alive comment every `Limits.HeartbeatInterval` ([ADR 0030](docs/adr/0030-streaming-is-a-return-type.md)).
_Avoid_: SSE subscriber, SSE client, listener (a function that hears a key is `Listen`'s)

**Going away**:
The Close 1001 that Shutdown sends every WebSocket, each after its own random share of a window (1 ms a socket, at most 3 s, at most half of Shutdown's context), so that the clients do not reconnect together; `OnClose` sees status 1001 with `Remote` false.
_Avoid_: shutdown close, kick

**Live stream**:
A Stream with no end of its own (every Events stream, a Stream declared `Live`, and a gRPC stream of a `Live` Registrar, of the health service or of reflection), whose context is cancelled with `ErrServerClosed` when the drain starts; a plain Stream is drained instead.
_Avoid_: infinite stream, long-poll

**Upload**:
A Body type whose handler reads a multipart/form-data request part by part while it arrives, never buffered whole. The route must state MaxBody. A Part, and the Upload it came from, work only while the handler runs.
_Avoid_: multipart body, file upload handler

**BodyReader**:
A Body type whose handler reads the request body as an `io.Reader` while it arrives, never buffered whole, whatever its media type: Upload for a body that is not multipart. The route must state MaxBody. It works only while the handler runs.
_Avoid_: body stream, streaming body

**Part**:
One part of an Upload: a name, a file name and a content type, all data the client sent and never paths, and a body read with `Read`. It stops working when the Upload moves to the next part.
_Avoid_: file header

**Multipart Form**:
A Form that holds a file member, read as multipart/form-data and decoded into its struct before the handler runs: text members as a urlencoded Form decodes them, and file members as FormFiles. The route's MaxBody is derived at Registration when none is given: the maxsize of every file member (times the max of a list), plus MaxFormBytes for the text, plus 1 KiB of framing for each of MaxParts parts; a given MaxBody smaller than that is refused, and a list of files with no max cannot be derived from. Choose it when the handler wants the fields and files together as values, and an Upload when it needs the bytes while they arrive.
_Avoid_: form upload, MultipartFormFiles, Multipart

**FormFile**:
One file received by a multipart Form: the file name and the declared type the client sent (`FileName` and `DeclaredType`: data, never a path, never checked), the media type of its first bytes (`ContentType`), the bytes actually received, an `Ext` that gives the extension of the sniffed type, and an `Open` that returns a reader over this request's copy, in memory or in an unlinked temporary file. A FormFile works only while the handler runs; afterwards `Open` returns `ErrUploadClosed`.
_Avoid_: file header, multipart.FileHeader, upload file

**Sniffed type**:
The media type bites names from the first 512 bytes of a file by its signature (`image/png`, `application/pdf`, `text/plain` for bytes with no binary byte, `application/octet-stream` for the rest), kept as `FormFile.ContentType`. It is what a file is, where `DeclaredType` is what the client claimed. The `accept` rule of a file's `validate` tag checks it, and `SniffMediaType` gives it for an Upload part ([ADR 0044](docs/adr/0044-the-body-type-decides-how-a-body-is-read.md)).
_Avoid_: detected type, real type, MIME check, magic bytes

**Pixel bounds**:
The pixels an image in a file member may have: the `width` and `height` rules of the file's `validate` tag (`width=64-4096`), read from the image's header and never by decoding it, so a decompression bomb is refused before it allocates. PNG, JPEG and GIF only.
_Avoid_: image rules, size rules, ImageSize, Dimensions (the type is gone)

**File**:
An output type: a file sent with its length, its validators (ETag, Last-Modified) and one Range from an `os.Root` or an `fs.FS` (so its name cannot name anything outside the directory), from an `Open` function that receives the request's context (a blob store), or from bytes in memory (`FileRoot`, `FileFS`, `FileOpen` and `FileBytes` are the only ways to say where it is); it answers its own conditional requests.
_Avoid_: static file handler, ServeFile

**Static**:
A directory of files served under a path prefix by one route, every file but a hidden one (a part of its path starts with a dot, `.well-known` aside) answered as a File is, with precompressed twins, a cache rule by name and an optional single-page-app fallback.
_Avoid_: file server, asset handler, static middleware

**Twin**:
A precompressed copy of a file beside it (`app.js.br`, `app.js.zst`, `app.js.gz`) that Static answers instead of the file when the client's Accept-Encoding weighs it highest.
_Avoid_: variant, sidecar, precompressed asset

**Fallback**:
The file Static answers for a browser navigation that names no file, so a single-page application's own router shows the page; never for a path whose first segment another route uses.
_Avoid_: catch-all, SPA mode, history fallback

**Registration**:
The moment the routes and their typed handlers are compiled and their types checked against their patterns: `App.Check`, which `ListenAndServe`, `Serve` and `bitetest.New` call. A route method only records the route and its line ([ADR 0007](docs/adr/0007-mistakes-are-refused-at-registration.md)).
_Avoid_: mounting, binding

**Check**:
`App.Check() error`: Registration, run once for the whole app. It compiles every route with every option of its scopes, judges the Components against each other (one Migrator), and returns `RegistrationErrors`, every mistake at once, each with its line; nil when there is none. Anything added after it panics. Not `pg.Pool.Check` (Check of declarations), and not a Component's `Check` method, which runs at start against the world ([ADR 0007](docs/adr/0007-mistakes-are-refused-at-registration.md)).
_Avoid_: build, compile (for the call), validate, freeze

**Refusal**:
A Registration mistake answered with an exact message naming the route, the field and the line of the call that made it: a `RegistrationError` among those `Check` returns, or a panic at the call for a mistake that depends only on the call; each has a row in the refusal table (the `refusal_*_test.go` files, one per area) that holds its message like any other output ([ADR 0007](docs/adr/0007-mistakes-are-refused-at-registration.md)).
_Avoid_: validation error (that is a client's 400), startup check

**Problem+json**:
The shape of every error answer, `application/problem+json` with `title`, `status`, an optional `detail`, the request ID, for a 400 `errors`, and for an error that carries data the fields of a struct given with `StatusError.WithMembers` ([ADR 0012](docs/adr/0012-client-errors-are-400-problem-json.md), [ADR 0088](docs/adr/0088-an-error-that-carries-data-states-its-type-with-error-status-and-sends-it-with-members.md)).
_Avoid_: error envelope, error JSON

**Rule method**:
A method of a fixed name and shape that Registration reads on a type an Input reaches: `Validate` on the Input, and `Discriminator` and `JSONSchema` on a type whose meaning they state. The rules of a field's value are Rule tags; a type that still declares one of the rule methods they replaced (`Length`, `Range`, `Items`, `Members`, `MultipleOf`, `ExclusiveMin`, `ExclusiveMax`, `Unique`, `Pattern`, `Format`, `Values`, `Check`, `Example`, `ServerOnly`) is refused naming the tag ([ADR 0021](docs/adr/0021-validation-is-a-method-and-a-few-constraint-types.md)).
_Avoid_: marker, marker type, validation tag

**Rule code**:
The optional `rule` member of an entry in a 400's `errors` (`type`, `required`, `length`, `range`, `items`, `members`, `unique`, `multiple`, `pattern`, `values`, `check`; `nonempty` and `positive` went with the types that answered them, and a `validate:"min=1"` answers `length` or `range`), with `min` and `max` for `length`, `range`, `items` and `members`: a short code a client translates instead of parsing the English `message` ([ADR 0012](docs/adr/0012-client-errors-are-400-problem-json.md)).
_Avoid_: error code, error key, validation tag

**Wire location**:
Where a client's mistake is, as the `location` of an entry in a 400's `errors`: the source and the wire names on the way to the value, such as `path.id`, `query.page` or `body.items[2].qty`.
_Avoid_: field path, JSON pointer

**Middleware**:
A value whose `Serve` wraps the rest of the chain: it sees a Request view, calls `next.Call(ctx)` or does not, and returns a Response value; a function becomes one with `MiddlewareFunc`. App middleware runs before routing; group and route middleware after it.
_Avoid_: filter, interceptor, handler wrapper, hook

**MiddlewareInfo**:
What a Middleware states about itself through its `Describe` method: a `Name` for refusals, the statuses it may answer (into the API document) and its `Place` (`AnyScope`, `AppOnly`, `NotOnApp`). The first-party middleware state theirs the same way, and `Wrap` keeps it when a middleware is wrapped in a function ([ADR 0022](docs/adr/0022-middleware-sees-a-request-view-and-returns-a-response-value.md)). Not a Declaration, which is a pg statement.
_Avoid_: declaration, middleware metadata, annotation

**RouteInfo**:
The copy of a route's identity (method, pattern with its groups' prefixes, operation ID, tags, whether it is a WebSocket, a Static or a mounted route, and which built-in route it is, if one) that Registration gives the function of `UseEach`, which returns the Middleware for that route, none, or a refusal. It is how a middleware learns its route, since app middleware runs before the match ([ADR 0048](docs/adr/0048-groups-and-the-order-things-run-in.md)).
_Avoid_: route object, route handle

**Request view**:
The read-only `Request` a middleware is given: the method, path, query, headers and remote address, copied once into the request's slab and never the engine's buffer.
_Avoid_: context, request object

**Response value**:
The small `Response` a middleware sees and returns: a status, a content type, the headers middleware added and the size of a body that is already encoded; the body bytes are not part of it.
_Avoid_: writer, response object

**Request ID**:
The id a middleware gives a request with `SetRequestID`; every problem+json answer then carries it as `request_id`.
_Avoid_: correlation id, trace id

**First-party middleware**:
The first-party pieces of [ADR 0032](docs/adr/0032-four-first-party-middleware.md): the middleware `CORS` and `RequestID`, the route option `Timeout`, and the `AccessLog` Observer, made by constructors that refuse a configuration that cannot work.
_Avoid_: plugin, built-in filter

**Preflight**:
The `OPTIONS` request with `Origin` and `Access-Control-Request-Method` a browser sends before a cross-origin request; `CORS` answers it with a 204 before routing.
_Avoid_: CORS request, options request

**Access log**:
The one slog record, `request`, that the `AccessLog` Observer writes for each request when it has really ended, with the status and size that were sent and the attributes Providers added.
_Avoid_: request log, audit log

**Observer**:
What `Options.Observers` holds ([ADR 0051](docs/adr/0051-a-request-is-observed-when-it-starts-and-when-it-has-really-ended.md)): told when a request starts, before app middleware, and when it has really ended, after the last byte or after the connection was given up, with an `Outcome`. It watches and never answers; metrics, tracing and the access log are built on it.
_Avoid_: hook, interceptor, listener, middleware (for this)

**Outcome**:
What an Observer's End is told: the route pattern, the status sent, the body bytes read and written, the duration, and whether the request streamed, upgraded, panicked or was abandoned.
_Avoid_: result, response info, stats

**Trace context**:
The W3C `traceparent` and `tracestate` a request carries; with `Options.TraceContext` on the app reads them, gives the request a span id of its own, and `TraceFrom(ctx)` returns the `Trace`. The core records no span ([ADR 0059](docs/adr/0059-the-core-carries-w3c-trace-context-and-records-no-span.md)).
_Avoid_: correlation id (for this), span context, trace header

**Server span**:
The OpenTelemetry span `modules/otel` records for one request from Observer Start to End, the child of the caller's span, and named to the core with `observe.SetTrace` ([ADR 0063](docs/adr/0063-opentelemetry-is-a-module-whose-observer-records-the-server-span-and-names-it-to-the-core.md)).
_Avoid_: request span, root span (it is a root only when no caller sent a trace)

**Statement span**:
The OpenTelemetry client span `modules/otelpg` records for one statement of `modules/pg` run inside a span, its start set back by the statement's duration, named for its verb and declaration and holding neither its arguments nor an error's text ([ADR 0116](docs/adr/0116-statements-and-job-attempts-are-spans-of-a-module-of-their-own-and-the-pools-log-stays.md)).
_Avoid_: query span, SQL span, db span

**Job span**:
The OpenTelemetry consumer span `modules/otelpg` records for one attempt of a job of `modules/pg/jobs`, the child of the span that enqueued the job and linked to it, or a root when none did ([ADR 0116](docs/adr/0116-statements-and-job-attempts-are-spans-of-a-module-of-their-own-and-the-pools-log-stays.md)).
_Avoid_: worker span, task span

**SocketObserver**:
What an Observer also implements to be told of the app's WebSockets ([ADR 0051](docs/adr/0051-a-request-is-observed-when-it-starts-and-when-it-has-really-ended.md)): a socket opened, closed with its cause, and a pong missed, by route. `Metrics` is one.
_Avoid_: socket hook, WebSocket listener

**Close cause**:
Why a WebSocket ended, one of eight fixed values (`CloseCause`: client, server, handler error, queue full, pong timeout, shutdown, client fault, lost). It is not the close status, which is the wire's word.
_Avoid_: close reason (that is the text sent with the status), close code

**App origins**:
The list `Options.Origins` gives, the origins of the app's own pages: the default of its WebSocket routes and of a `CSRF` with no `Origins`, which a route's own socket list (`AllowOrigins`) may only narrow ([ADR 0057](docs/adr/0057-csrf-trusts-the-browsers-origin-and-falls-back-to-a-double-submit-token.md)). CORS's origins are not taken from it.
_Avoid_: allow list, whitelist, trusted origins

**Decoder**:
One content coding the framework can decode a request body from, the counterpart of an Encoder: `GzipDecoder` from the core, `zstd.Decoder` and `brotli.Decoder` from the modules. A route opts in with `Decompress` and the app with `Options.Decompression`; the decoded size, never the compressed one, is counted against `MaxBody` ([ADR 0044](docs/adr/0044-the-body-type-decides-how-a-body-is-read.md)).
_Avoid_: request decompression middleware, inflater

**Metrics**:
The Observer `observe.NewMetrics` returns, which counts requests by method, route pattern and status code and is served in the Prometheus text format by `observe.ServeMetrics` ([ADR 0060](docs/adr/0060-metrics-are-an-observer-in-the-prometheus-text-format-labelled-by-what-the-app-bounds.md)).
_Avoid_: stats, telemetry (for this), monitoring

**Series**:
One label set (method, route, code) of `Metrics`, with its histogram and counters; how many there are is bounded by the app's routes, never by a client, and capped by `MaxSeries`.
_Avoid_: metric (for one label set), time series key

**Gzip**:
The response compression of [ADR 0031](docs/adr/0031-gzip-only-and-off-by-default.md): `Options.Compression` set to `&Compression{MinSize}` turns it on (a `Compression` with no `Encoders` is gzip alone), and the engine compresses a finished body of at least `MinSize` bytes (1 KiB at least) for a client whose `Accept-Encoding` accepts gzip, with a pooled writer and a pooled scratch buffer. A middleware sees the uncompressed Response value.
_Avoid_: compression middleware, deflate, encoder

**Vary: Accept-Encoding**:
The header every answer carries once Gzip is on, compressed or not, so a cache keeps the two representations apart.
_Avoid_: cache key header

**Undocumented route**:
A route served as any other but left out of the API document by `Undocumented()`, on the route or its group ([ADR 0069](docs/adr/0069-the-api-document-states-what-a-routes-providers-and-middleware-ask-and-answer-and-a-route-can-be-left-out.md)); mounted handlers and the docs UI page are undocumented routes. It hides the route from the document, not from a client.
_Avoid_: hidden route, private route (it is not access control)

**API document**:
The OpenAPI 3.1 document of the app's typed routes, built once from the route records when the app starts serving and served as fixed bytes at the path `OpenAPI` was given. A WebSocket route is in it as its handshake, with its messages under `x-websocket`.
_Avoid_: swagger file, spec, API schema

**Contract check**:
The check `bitetest` makes of every answer of a route in the API document against that document: status, headers, media type and body. An answer the document does not describe fails the test as contract drift, and `Client.WithoutContractCheck` turns it off where a test provokes one on purpose ([ADR 0126](docs/adr/0126-bitetest-holds-every-answer-to-the-api-document.md)).
_Avoid_: response validation (nothing validates a response in a running app), schema test, contract test

**Route record**:
What Registration keeps of a typed route for the API document: its operation, built from the same plans and types the route was compiled from, so a mistake in what it describes is refused at the line that registered the route.
_Avoid_: route metadata, route table entry

**operationId**:
The name of an operation in the API document, which a client generator turns into the name of the method that calls it: made from the method and path (`getUsersById`) unless `OperationID` gives one, and unique as a generator compares names ([ADR 0020](docs/adr/0020-descriptions-come-from-registration-and-later-from-doc-comments.md)).
_Avoid_: route name, handler name, operation name

**Component name**:
The name of a schema under `components.schemas` in the API document, which a client generator turns into the name of a type: the Go type's name, qualified by package only when two types share it, with `.Request`, `.RequestOpen` or `.Response` after it when the schemas of one type differ by mode, or the name `Info.SchemaName` gives the type ([ADR 0020](docs/adr/0020-descriptions-come-from-registration-and-later-from-doc-comments.md)). Not the `ComponentName` method of a Component.
_Avoid_: model name, schema id, definition name

**Descriptions**:
The `Descriptions() map[string]string` method of a struct type, giving its fields' prose by Go field name, which `bites-doc` writes from the doc comments of the fields and nothing else may: a hand-written one is refused by the generator. Registration checks each name against the type's fields so a description cannot outlive its field.
_Avoid_: doc tag, hand-written `Descriptions` (the comment on the field is the one spelling)

**DeprecatedFields**:
The `DeprecatedFields() []string` method of a struct type, naming the fields whose doc comment has a paragraph that starts `Deprecated:`, which `bites-doc` writes beside Descriptions; a tagged field of an Input is a deprecated parameter, and Registration checks each name against the type's fields.
_Avoid_: deprecated tag, deprecated marker, hand-written `DeprecatedFields`

**Default tag**:
The `default:"50"` tag of a query, header, cookie or Form field, saying what an omitted field means, as text a client would send; the field stays a plain type, is no longer required, and the API document states `default` ([ADR 0041](docs/adr/0041-presence-is-a-type.md)). The `Defaults` method of earlier versions is retired.
_Avoid_: `Default()` on a type, a `Defaults` method, `Or(50)` in the handler for a documented default

**OneOf**:
The return type of a handler with more than one answer, `OneOf2[A, B]` to `OneOf4[A, B, C, D]`: it holds one of its type arguments, chosen with the method of that variant's letter (`Answer{}.B(v)`), each compiled at Registration as if the handler returned it alone ([ADR 0013](docs/adr/0013-other-statuses-are-wrapper-types.md)).
_Avoid_: Either, union (a JSON value of several kinds is a Tagged union), variant type (a variant is one of its type arguments)

**RawJSON**:
A member whose JSON the application owns and does not decode: `RawJSON[T]` holds the bytes exactly as sent in its one field `JSON` (`null` included, and an empty one is written as `null`) and the API document describes it as `T`, nullable, with `T` never checked against the bytes ([ADR 0087](docs/adr/0087-a-json-value-the-app-owns-is-raw-json-bytes-documented-as-a-type.md)). It is a member, where `Raw[T]` is a request Body that decodes `T` and keeps the bytes beside it.
_Avoid_: raw message with a schema, schema hint, typed RawMessage

**Tagged union**:
A struct whose `Discriminator() string` method names the member that carries its tag, and whose every field is an `Opt` of a struct, one **variant**, tagged by the field's wire name: a JSON value of several kinds, such as a WebSocket protocol's frames, with exactly one variant set ([ADR 0083](docs/adr/0083-a-json-value-of-several-kinds-is-a-tagged-union-of-opt-variants.md)).
_Avoid_: OneOf (a handler's answers), polymorphic body, a struct of a `type` enum and optional fields

**Server-only variant**:
A variant of a Tagged union whose field is marked `validate:"readonly"`: carried between servers (a Topic's reference crosses its broker as one) and never described to, sent to or read from a client, so the API document leaves it out and `Socket.Send` refuses it ([ADR 0083](docs/adr/0083-a-json-value-of-several-kinds-is-a-tagged-union-of-opt-variants.md)).
_Avoid_: internal variant, hidden variant, reference variant (it is what a Topic's reference is, not what the variant is)

**Returns**:
The route option, `Returns[T]()`, that declares one type a handler returning an interface may hold; the route's statuses, its schemas and its plans come from the list. It is the fallback for a handler that a OneOf cannot describe.
_Avoid_: Produces, response map

**Slow path**:
A route served by a plain `http.Handler` through `stdhttp.Handle`, whose request builds `net/http` objects and so is outside the allocation budget of ADR 0003.
_Avoid_: compatibility mode, adapter, legacy handler

**Mount**:
Serving a plain `http.Handler` on a Router with `stdhttp.Handle(router, pattern, h)`, one typed route a method, as the slow path; the routes are undocumented and state the policy of the Router they are added to.
_Avoid_: bridge, adapter, wrap, `stdhttp.Handler` (gone, the App is never an `http.Handler`), `stdhttp.Mount`, `MountGroup` and `MountMethods` (gone, `Handle` takes a Router and a pattern with an optional method)

**Module**:
A Go module under `modules/` holding every package that shares one third-party dependency (`modules/pg`, `modules/redis`, `modules/sqlite`), so the core never imports it; a feature with no dependency is a package of the core module, not a Module ([ADR 0070](docs/adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md)).
_Avoid_: plugin, extension, contrib

**Pin**:
The version a module's `go.mod` requires of the core, or of a module beside it: a pseudo-version of a pushed commit between releases, and the release version once `cmd/release -pin` has written it. It is what an application resolves, and `GOWORK=off` builds against it ([ADR 0070](docs/adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md)).
_Avoid_: lock, replace, version bump

**Surface**:
The exported names of a package, with the methods and fields of its exported types, as `testdata/surface/<package>.txt` records them; a name added, removed or changed fails `surface_test.go` until the file is rewritten with `BITES_SURFACE_UPDATE=1`.
_Avoid_: API snapshot, public API list

**Inbox**:
The value a WebSocket route returns on upgrade, `Inbox[Msg]`: the functions the engine calls with the socket's messages (`OnMessage`, `OnMalformed`) and its close (`OnClose`); they close over the handler's `s` and `in`, and `SendOnly` is the one a socket with no `OnMessage` returns.
_Avoid_: session (Session means a cookie session), handlers, connection, client, `Inbox[Out, Msg]` (the first form, whose functions were given the socket again)

**Reassembly budget**:
The app-wide cap on the memory held for WebSocket messages that did not arrive whole; a socket that would exceed it is closed with 1013.
_Avoid_: buffer pool, message cache

**Flusher**:
The goroutine that writes a WebSocket's queued frames when a Send could not write them inline; it starts when the queue is non-empty and exits when it is empty, so an idle socket has none.
_Avoid_: writer goroutine, write loop

**Send budget**:
The app-wide cap on the bytes queued to be sent on all WebSockets together; a socket that would exceed it is closed with 1013. The per-socket cap (`SendQueue`) closes with 1008.
_Avoid_: output buffer, outbound limit

**Close error**:
A `*CloseError{Status, Reason}` returned from `OnMessage` or `OnMalformed`, wrapped or not, which closes the socket with that status instead of `CloseInternalError` (1011) ([ADR 0047](docs/adr/0047-a-socket-is-a-handle-and-a-topic-is-a-broadcast.md)).
_Avoid_: WSError, close code error

**Close status**:
The number of RFC 6455 a WebSocket's Close frame carries, a `uint16`. Those the framework itself sends are named constants: `CloseNormal` (1000), `CloseGoingAway` (1001), `CloseUnsupportedData` (1003), `CloseInvalidData` (1007), `ClosePolicyViolation` (1008), `CloseMessageTooBig` (1009), `CloseInternalError` (1011), `CloseServiceRestart` (1012) and `CloseTryAgainLater` (1013); any other is written as its number ([ADR 0046](docs/adr/0046-websocket-origins-and-inbound-limits.md)).
_Avoid_: close code, magic number

**Socket**:
The typed handle a WebSocket route is given for sending to one client; it is never reused for another connection.
_Avoid_: conn, peer, client

**Owner**:
The string that names whose a Session or a Socket is, usually the User's id: a session type states it with a `SessionOwner` method, every `session.SessionStore` records it beside the session and finds every session of one with `DeleteOwner`, and a `realtime.SocketOwners` closes every Socket of one, on every instance its Broker reaches ([ADR 0056](docs/adr/0056-a-session-is-sealed-in-a-cookie-and-changed-by-returning-its-cookie.md), [ADR 0047](docs/adr/0047-a-socket-is-a-handle-and-a-topic-is-a-broadcast.md)).
_Avoid_: principal, subject, user key

**Component**:
A value that lives as long as the app and is given to `app.Manage`: a `bites.Component`, which has `ComponentName() string`, the word the log and the errors call it by, so a value without it does not compile there. What the app does with it is decided by its other methods: `Run(ctx) error` (run on its own goroutine; one that returns before the app stops stops it), `Check(ctx) error` (a start-up check), `Ready() bool` (`/readyz` is the AND of them), `Migrate(ctx, ...migrate.Set) error` (the one Migrator), `Migrations() migrate.Set`, `MigrationTarget() Migrator` (beside `Migrations`: the second database the set is for), `SecondaryMigrator() Migrator` (a second database) and `Close() error`, at least one of them. Migrated, checked and started in `Manage` order after the listener is bound and before the first connection is accepted, and stopped in reverse after the drain; a `Task` from `Every`, `Cron` or `Worker` is one ([ADR 0079](docs/adr/0079-services-start-after-the-app-binds-and-stop-in-reverse-around-shutdown.md)).
_Avoid_: service (for this; a `Service` is the function form of one), lifecycle hook, plugin, dependency, bean

**Service**:
The Component made of functions, for what has no type of its own: a name and up to four functions (`Start`, `BeforeShutdown`, `Drain`, `Stop`), started in `Manage` order after the listener is bound and stopped in reverse after the drain; `Drain` empties a listener of the Component's own beside the drain of the requests. Until 2026-12-04 it was the only shape, given to `app.Service`, which is gone ([ADR 0079](docs/adr/0079-services-start-after-the-app-binds-and-stop-in-reverse-around-shutdown.md)).
_Avoid_: lifecycle hook, plugin, daemon

**Worker**:
A Task that runs one function on its own goroutine for the life of the app, made with `job.Worker`; `job.Every` makes the one that calls a function once per interval on the app's clock. Neither is restarted when it fails.
_Avoid_: daemon, background job

**Cron job**:
A Task made with `job.Cron` that calls a function at the times of a cron spec read in the time zone the spec starts with (`"CRON_TZ=Asia/Jakarta 0 2 * * *"`, required, never the machine's), on the app's clock; `job.Every` is the one for an interval. A time of day is run once through the nights the zone's offset changes, and a run that is still going or a time that passed in a pause is skipped and logged; it runs on every instance that registers it, and a schedule that must run once across instances is a `pg/jobs` Kind.Cron ([ADR 0092](docs/adr/0092-a-cron-schedule-is-a-service-read-in-a-given-zone-and-one-that-must-run-once-across-instances-is-a-pgjobs-kind-cron.md)).
_Avoid_: scheduler, timer, task

**Occurrence**:
One time a Cron job is due, named by its due instant: `ScheduledAt(ctx)` inside a run, and the key an idempotent write of the run is made on.
_Avoid_: tick, firing, execution

**Job**:
One piece of work kept in Postgres by the `pg/jobs` module until it has run: a row with its Job kind, its arguments as JSON, its state (available, running, completed, failed, cancelled), its attempts and its last error. It is enqueued in the transaction of the write it belongs to, so it exists exactly when that write does, and it runs at least once ([ADR 0095](docs/adr/0095-a-job-queue-in-postgres-is-a-module-whose-jobs-are-claimed-under-a-lease-and-delivered-at-least-once.md)). A Cron job keeps nothing; a Job is kept. A test reads the Jobs a handler enqueued and runs them on the real table with `pg/jobs/jobstest.Enqueued` and `pg/jobs/jobstest.RunDue`; there is no in-memory queue.
_Avoid_: task, message, background job (a Worker is not one)

**Job kind**:
A name registered with `queue.Kind` (a generic method of the Job queue) with the Go type of its Jobs' arguments and the function that runs one; the `Kind[T]` it returns is the only way to enqueue them, so the arguments are checked by the compiler. It carries the defaults of its Jobs: their queue, attempts, timeout and back-off.
_Avoid_: job type, handler name, task name, event, domain event, listener (a reaction to a change is one Job kind, enqueued in the change's transaction, [ADR 0112](docs/adr/0112-a-domain-event-is-a-function-that-enqueues-in-the-changes-transaction-and-the-framework-has-no-event-bus.md))

**Job queue**:
A `pg/jobs.Queue`: the Job kinds registered on one table, `Enqueue`, the Job worker that runs the Jobs and the schedules of their kinds (`queue.Worker()`, a `*pg/jobs.Worker`), and what an operator reads and changes. It is a Component that brings its tables and checks them. An application has one (`pg/jobs.New(db)`, `NewWith(db, Options)` for the knobs), in every role that enqueues or runs a Job; only the roles that run them give `Manage` its Worker. It was a `Client` until the API redesign of 2026-12-03.
_Avoid_: client, channel, topic, pool, broker (that carries Topics)

**Named queue**:
A name in `pg/jobs.Options.Queues` with how many of its Jobs one instance runs at once, as a `pg/jobs.NamedQueue` (`queue.Named("mail")`, refused at Registration when it is not declared). A Job kind belongs to one, and an enqueue may name another. It is a limit on workers, not a separate table.
_Avoid_: channel, topic, pool, lane

**Lease**:
The time a worker holds a running Job before another may take it: set when the Job is claimed and extended by the worker's heartbeat every third of it. A lease that runs out because its instance died gives the Job back to the queue, which is why a Job runs at least once.
_Avoid_: lock, visibility timeout, reservation

**Fence**:
`Job.Fence(ctx, tx)`: a check, in the handler's own transaction, that the Job still runs under this attempt's claim, with a row lock held until the transaction ends that keeps the Job from being taken back meanwhile; the transaction's writes then commit only while this run holds the Job. `Job.Complete` is a fence that also completes the Job in that transaction ([ADR 0095](docs/adr/0095-a-job-queue-in-postgres-is-a-module-whose-jobs-are-claimed-under-a-lease-and-delivered-at-least-once.md)).
_Avoid_: token check, guard (for the method), fencing token (there is no token to pass)

**Pause**:
`Queue.Pause(ctx, q, queue, reason)`: a stop of a Named queue, by an operator or by the app, recorded with its reason through the pool or the caller's transaction, after which, once it commits, no instance claims the queue's Jobs until `Resume`; Jobs already running go on and new ones wait. A Pause of a paused queue replaces its reason, keeps its time and says so. `Queue.PauseOf` reads a queue's pause and locks it in the caller's transaction, so a Pause or Resume decided on it lands on the pause it read.
_Avoid_: suspend, disable, freeze

**Limit key**:
`EnqueueOptions.LimitKey`: the key of a Job whose kind limits how many of its Jobs with one key run at once across every instance (`KindOptions.MaxRunningPerKey`). Unlike a unique key it stores every Job and keeps them from running together.
_Avoid_: concurrency key (Concurrency is the word for requests in flight, the Concurrency limiter, and for nothing else), group, partition, mutex key, unique key (that is the other one)

**Snooze**:
What a Job's function returns with `pg/jobs.Snooze(d)` to run the Job again after `d` without counting the attempt: a wait for something outside, not a failure.
_Avoid_: defer, postpone, retry (a retry counts the attempt)

**Periodic job**:
A Job kind with a schedule (`Kind.Every` for an interval, `Kind.Cron` for a cron spec with its zone), named by its kind unless `ScheduleOptions.Name` gives a second one: each period becomes one Job, enqueued by whichever instance records the period first, with no leader, and run, retried and kept as any Job is. A Cron job runs a function on each instance's schedule and keeps nothing.
_Avoid_: scheduled task, recurring job, cron job (that is `job.Cron`)

**Topic**:
One key of a Topics: the Sockets, event readers and `Listen` functions that one published message reaches, framed once. There is no type of its own: a name the code knows is a constant key of a family ([ADR 0047](docs/adr/0047-a-socket-is-a-handle-and-a-topic-is-a-broadcast.md)).
_Avoid_: hub, room, channel, broadcaster, event bus, subscriber (a topic reaches connected Sockets and readers, not application code), `Topic` or `NewTopic` as a type or a constructor (removed: a single name is a key of a Topics)

**Topics**:
The one family of topics, `realtime.Topics[Out]`, made by `NewTopics(prefix, broker, TopicsOptions[Out]{...})`: each key is a topic made when its first Socket, event reader or function joins and dropped when its last leaves, and `Publish(key, v)` reaches the key's subscribers on every instance even when this one has none ([ADR 0084](docs/adr/0084-a-name-made-from-data-is-a-key-of-a-topics-family.md)). Its options are given at construction: `Resolve`, `GapNotice`, `MaxPayload`, `Log`.
_Avoid_: topic map, room registry, topic per user, zero Topics (one that `NewTopics` did not make returns an error from every method)

**Key**:
The string that names one topic of a Topics: a constant (`"lobby"`) for a name the code knows, or a value from the handler's Input (a room's id, the User's id) for a name made from data, never from a client's message. The broker carries it as the name `prefix+key`; an empty key, or one the broker does not carry, is the error of the call that gives it.
_Avoid_: topic name, subject (NATS's word for the broker's name), channel

**LocalBroker**:
The Broker of one process, `realtime.NewLocalBroker()`: what is published is delivered to this process's subscriptions at once, on the publisher's goroutine, and a Topics or a SocketOwners given it encodes nothing, so a message costs what a frame costs ([ADR 0081](docs/adr/0081-a-topic-reaches-other-instances-through-a-broker-and-postgres-is-a-module.md)).
_Avoid_: local mode, zero Topic, in-memory broker (that is `bitetest.Broker`, which has peers)

**GapNotice**:
The message of type `Out` that a family sends, from `TopicsOptions.GapNotice(key)`, to each key's Sockets, event readers and `Listen` functions on this instance when its Broker reports a Gap, and as the last event of an event reader that fell behind; usually one that tells a client to read its state again.
_Avoid_: OnGap (removed), resync callback

**Broker**:
What carries the messages of a Topics or a SocketOwners between the instances of an application ([ADR 0081](docs/adr/0081-a-topic-reaches-other-instances-through-a-broker-and-postgres-is-a-module.md)): the interface `realtime.Broker`, implemented by LocalBroker for one process, by a module for several (`pg/notify` for Postgres `LISTEN`/`NOTIFY`, `natsbroker` for core NATS, [ADR 0094](docs/adr/0094-a-nats-broker-is-a-module-with-at-most-once-delivery-and-a-name-is-its-subject.md), `redis/broker` for Redis or Valkey publish and subscribe, [ADR 0117](docs/adr/0117-a-redis-broker-is-a-module-over-publish-and-subscribe-with-one-pattern-subscription-an-instance.md)), and by `bitetest.Broker` in tests. It delivers a message to every instance, the publisher's included.
_Avoid_: bus, pubsub, message queue, hub

**Tx**:
A database transaction as a value: `pg.Tx` or `sqlite.Tx`, the DB that also has Commit and Rollback, so a pool is not one and a function that needs a transaction says so in its parameter. `pg.WithTx` and `sqlite.WithTx` run a function in one and own its Commit and Rollback.
_Avoid_: `pg.Tx` as the name of the function (it is `WithTx`), unit of work, session (for this)

**Conformance suite**:
A function of `bitetest` (`TestRateLimitStore`, `TestSessionStore`, `TestIdempotencyStore`, `TestBroker`) that a store's or a Broker's own test calls to hold it to the promises of its interface's doc comment, one subtest each ([ADR 0086](docs/adr/0086-a-store-is-held-to-its-interface-by-a-conformance-suite-in-bitetest.md)).
_Avoid_: contract test, compliance test, TCK

**Gap**:
The signal that a Broker may have lost messages (a `LISTEN` connection that dropped and came back): a Topics sends each key's GapNotice, and a SocketOwners closes its Sockets with `CloseServiceRestart` unless its `OnGap` says otherwise.
_Avoid_: missed event, resync (that is what the application sends in answer)

## Calling other services

**Sent**:
`httpclient.Error.Sent`: whether the request of a failed outbound call may have reached the server, false only when no attempt got as far as handing the request's head to the connection (refused connection, name not resolved, TLS handshake failed), and true when in doubt; a call that was not sent is safe to repeat for any method, one that was sent has an unknown outcome ([ADR 0097](docs/adr/0097-an-outbound-http-client-is-a-module-whose-every-failure-says-whether-the-request-was-sent.md)).
_Avoid_: delivered, reached, written

**Idempotent request**:
An outbound request whose repeat after it was sent does the work once, as `httpclient` reads it: one declared with `httpclient.Idempotent(ctx, true)`, one that carries an Idempotency key header, or a `GET`, `HEAD`, `OPTIONS` or `TRACE`; `PUT` and `DELETE` need the declaration. Only such a request is retried after it was sent.
_Avoid_: safe request, replayable request (that is a body with `GetBody`), retryable request

**Status error**:
`httpclient.StatusError`: what `httpclient.JSON` returns for a response whose status is not 2xx, carrying the status and, when the answer is problem+json, its `Problem` (detail, request id, the fields of a 400). It is a response the server sent; `httpclient.Error` is a call that got none.
_Avoid_: HTTP error, response error, API error

**Stray call**:
A call of the code under test that no route of the `httpclienttest.Fake` it runs against matches, or that comes after the last reply of its route: it fails the test, naming the call and every route declared, and the fake never passes it to the network ([ADR 0097](docs/adr/0097-an-outbound-http-client-is-a-module-whose-every-failure-says-whether-the-request-was-sent.md)).
_Avoid_: unexpected request, unmatched request, leaked call

## Storing files

**Store**:
`storage.Store`: where an application keeps files, an interface of `Put`, `PutFile`, `Open`, `Stat`, `Delete` and `List` that every disk keeps the same promises of (more is an optional interface such as `Presigner` and `Copier`); an object is named by a key and stored with the content type, Cache-Control and metadata `PutOptions` gave, or the type of the key's extension when none was.
_Avoid_: bucket (that is S3's), filesystem, blob store, Drive

**Disk**:
One implementation of a `Store`: `Local` (a directory), `S3` (an S3-compatible store: AWS, R2, MinIO) or `Memory` (for tests). A disk is a value the application makes and holds in a field, not a name looked up in a registry.
_Avoid_: driver, adapter, backend, filesystem (Laravel's word for a disk)

**Key**:
The name of an object in a `Store`, `avatars/42.png`: 1 to 1024 bytes of UTF-8 whose `/`-separated parts are not empty and do not start with a dot, checked the same way by every disk and never changed. An application makes it from an id and an extension, never from a client's file name.
_Avoid_: path, file name, object name, filename

**Temporary URL**:
An address a client uses against the store itself until it expires, from a `storage.Presigner`: `PresignGet` to download, `PresignPut` to upload exactly the size signed. On S3 a signed query string; on Local the bites signed URL that the application's `GetLink` and `PutLink` functions build for the two routes it registers.
_Avoid_: presigned URL (S3's word, kept for the method names), signed link, share link, upload token

## Migrations

**Migration**:
One numbered step of a schema, `migrate.Migration`: a version, counting from 1, and the SQL that moves the tables from the version before to it, applied in one transaction with its record and never changed once applied.
_Avoid_: schema change, patch, up (there is no down)

**Migration set**:
The migrations of one owner of tables, `migrate.Set`: the application's own (read with `migrate.FS`) or a module's (`Migrations()`), named so their versions are recorded apart in `bites_migrations`.
_Avoid_: migration group, schema (for the set), plan

## Database

**Declaration**:
A statement of the `pg` module made once at package level, `pg.NewQuery[T]`, `pg.NewStatement`, `pg.NewTable[T]`, `pg.NewFeed[T]`, `pg.NewPage[T]`, their sorted forms or `pg.NewKeyed[K, T]`, recording the line that made it, which `pg.Pool.Check` prepares against the database and every error of the statement names.
_Avoid_: raw query, inline SQL, ORM, model, repository (for the declaration), query builder

**Database (a handle)**:
A `pg.Database` made by `pg.NewDatabase("analytics")` (and `sqlite.NewDatabase`): the name of a database an app reaches besides its default one. A Declaration is bound to it with `pg.On(db)`, a pool is opened for it with `pg.Options{Database: db}`, and each pool's Check prepares only the Declarations of its own database. A Declaration with no `On` belongs to the default database. Not the database server or a schema, which the URL names.
_Avoid_: connection name, data source, tenant

**Check (of declarations)**:
`pg.Pool.Check`: every Declaration prepared against the live database (Postgres's parse and describe, nothing read or written) and held to its Go type, with one error listing each that does not fit; the app runs it when it starts the `pg.Pool` given to `app.Manage`, and a test runs `pgtest.Check`.
_Avoid_: schema validation, introspection, dry run

**Row type**:
The `T` a Declaration reads into or writes from: a struct whose exported fields are columns by the snake_case of their names or a `db` tag, or one scalar for a statement of one column.
_Avoid_: model, entity, record (for the type), DTO

**Constraint violation**:
A statement that broke a unique, exclusion, foreign key, NOT NULL or CHECK constraint, a `*pg.ConstraintError`: 409 for a duplicate or a still-referenced row, 422 for a missing referred row, each naming the constraint and its columns and never their values, and 500 for NOT NULL and CHECK.
_Avoid_: duplicate key error, integrity error, conflict error (for the type)

**Contention**:
Postgres giving up on a statement because of other transactions (a serialization failure, a deadlock, a lock `NOWAIT` could not take), `pg.ErrContention`, answered 503 with `Retry-After` and never run again by `pg` itself.
_Avoid_: retryable error, transient error

**Keyed (declaration)**:
A Declaration that reads the rows of many keys in one statement, `pg.NewKeyed[K, T](sql, key)` with `$1` the keys as an array (`WHERE order_id = ANY($1)`), read with `Load` into a map holding every key asked; how a list and the rows each item holds are read in two statements instead of one per item (the N+1).
_Avoid_: relation, association, eager loading, preload, data loader, batch (pgx's word for something else)

**Description (of a statement)**:
What Postgres says a statement answers before it runs, `pg.Describe`: its columns with their Postgres and Go types and whether each may be NULL (`no`, `yes`, `unknown`), its placeholders' types and a struct that reads its rows; the generated `describe` command prints it and `bites mcp`'s `sql_describe` tool reads it.
_Avoid_: introspection, explain (that is a plan), schema (that is the database's tables)

**Index check**:
`pg.CheckIndexes`: every Feed's order held to a btree index of its table that holds the order's columns next to each other in one direction, run by `pgtest.Check` and the generated `check` command and not at start, each Feed without one a finding with the `CREATE INDEX` to add.
_Avoid_: query plan check, EXPLAIN check, index advisor

**Feed**:
A Declaration read a page at a time after a Cursor in a fixed order (keyset paging), so a deep page costs what the first does; `pg.NewFeed`, answering `pg.FeedPage`.
_Avoid_: infinite scroll, seek pagination, cursor pagination (for the declaration)

**Cursor**:
The opaque text a Feed's page gives for the next page, `pg.Cursor`, holding the last row's order values, readable and not signed, sent back by the client in a query parameter.
_Avoid_: page token, continuation token, bookmark

**Page (of a query)**:
A Declaration read by offset with its total counted in the same statement, `pg.NewPage`, answering `pg.OffsetPage`, for a list a person pages through by number; bounded at an offset of 10000.
_Avoid_: paginator, offset pagination (for the declaration)

**Sort (of a list)**:
The order a client chooses for a Feed or a Page from the columns its declaration allows, `pg.NewSortedFeed` and `pg.NewSortedPage`: a value of `pg.Sort` of a spec that lists the columns (`pg.SortBy`), `name` ascending or `-name` descending, a 400 naming the field for any other, every order ending with a unique column.
_Avoid_: order by (for what a client sends), sort key, sort parameter

**Seed**:
A `pg.SeedFunc`: a function that writes the rows a development database or a test starts from through Declarations, run by `pg.Seed` in one transaction and safe to run again, which `pgtest.CheckSeed` holds; the application calls it from a main of its own, since bites has no environment to refuse it in.
_Avoid_: seeder, fixture (a test's rows are a Factory's), database seed file

**Factory**:
`pg.NewFactory(table, build)`: a function from a number to a valid row of a table, with overrides, that `Make`s a row or `Insert`s it, for a test or a seed; its values are deterministic, and a row another table must refer to is made first and given by an override.
_Avoid_: fixture, fake, builder, generator

## Configuration

**Setting**:
One value an application reads at start-up from outside its code (a listen address, a pool size, a key): a field of the struct given to `config.Load`, named by its `env` or `flag` tag and read from an origin ([ADR 0080](docs/adr/0080-configuration-is-a-module-that-fills-a-typed-struct-from-flags-environment-and-files.md)).
_Avoid_: option (for a setting; the `bites.Options` struct is the app's own), parameter, env var (for the setting itself)

**Origin**:
Where a setting is read from: a flag, the environment, a file given as a `config.File` or its `default` tag, tried in that order (the files with the last one given first), the first that has it winning. The error names the origin of each wrong value.
_Avoid_: source (a source tag is already the word for where a value of a request comes from), provider (a Provider is another thing)

**Dotenv file**:
A file of `NAME=value` lines given to `config.Load` as a `config.File` (a `FS` and a name such as `.env`) and read as an environment of its own: the variables the `env` tags name are settings, and the real environment wins over the file for a setting both have. Its syntax is a subset that refuses what it does not read, with the line number, and it expands no variable ([ADR 0080](docs/adr/0080-configuration-is-a-module-that-fills-a-typed-struct-from-flags-environment-and-files.md)).
_Avoid_: env file (the thing is a dotenv file), .env (a name, not the concept), environment file

**Secret**:
A setting of type `config.Secret`, which is `bites.Secret`: its text prints as `[secret]` everywhere and is reached only by `Reveal()`. It has no flag, and it is read from the environment, from a dotenv file or from a JSON or YAML file like any text setting; a `NAME_FILE` variable naming a path is refused.
_Avoid_: credential (for the type), sensitive string, password

## Specs

**Spec**:
A TLA+ model of a rule that several actors keep together, in a folder of `specs/` with its configurations, README and mutations, checked by everystate in every order at small bounds and held to the code by conformance and mutation ([ADR 0096](docs/adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)).
_Avoid_: formal proof (a spec is checked at bounds, not proved), model test, design doc

**Plant**:
A constant of a Spec that is TRUE in the code and whose FALSE takes one guard out, so the Spec shows the bug the guard prevents; each has a mutation of the code whose test must fail. Listed on a configuration's `\* plant:` line.
_Avoid_: flag, switch, fault injection

**Conformance**:
The check that the real code behaves as its Spec allows: a test drives the code through the Spec's run for each Plant and through seeded orders, records the Spec's variables from the code's own state, and `everystate conform` checks the recording. Not the conformance suite of a store in `bitetest`, which holds an implementation to an interface.
_Avoid_: trace test, replay

**Mutation**:
An edit in `mutations.json` that brings a Plant's bug back into the code, applied by `go run ./cmd/mutate` with the test that must then fail; a mutation the test survives means the test guards nothing.
_Avoid_: mutant (for the edit as a file), sabotage

## New applications

**Role**:
What one process of a generated application runs, named by its first argument: `serve` (HTTP and the background work), `web` (HTTP only) or `work` (the job queue and the schedules, with no route of the application) ([ADR 0113](docs/adr/0113-a-generated-application-is-one-binary-whose-first-argument-names-what-it-runs-and-its-built-in-commands-are-what-tools-read.md)).
_Avoid_: mode, process type, worker (for the role; a Worker is a Task)

**Command**:
What a generated application's first argument names when it is not a Role: a built-in one (`openapi`, `schema`, `check`, `help`) or an entry of `commands()` in the application's `commands.go`, run with the app's Deps and its own arguments ([ADR 0113](docs/adr/0113-a-generated-application-is-one-binary-whose-first-argument-names-what-it-runs-and-its-built-in-commands-are-what-tools-read.md)).
_Avoid_: subcommand, task, script

**Skeleton**:
The files `bites new` writes for a new application: settings, the pool, the migrations, one example resource with its tests, the deployment files, and the `AGENTS.md` and skills an agent reads first. Written once and then the application's own code, never a dependency that changes under it ([ADR 0103](docs/adr/0103-bites-new-writes-an-application-that-builds-tests-and-tells-an-agent-its-rules.md)).
_Avoid_: scaffold, boilerplate, starter kit, template (for the result; the templates are what the command embeds)

**MCP server**:
`bites mcp`: a Model Context Protocol server over stdio that answers an agent with an application's routes, schema and readiness, and the documentation of the bites version it requires ([ADR 0115](docs/adr/0115-bites-mcp-gives-a-coding-agent-the-routes-the-schema-the-readiness-and-the-docs-of-the-version-an-application-uses.md)).
_Avoid_: agent server, dev server, language server

**Stamp**:
A short fingerprint of the current password hash, signed into a password reset link and compared, under a row lock, when the link is used: the reset changes the hash, so the link works once and dies with any other password change ([ADR 0104](docs/adr/0104-bites-new-auth-writes-sign-in-and-a-password-reset-as-the-applications-own-code.md)).
_Avoid_: nonce, reset token (it is not stored), version

**API token**:
A personal token a signed-in user of a generated application makes for a client that is not a browser (a script, a CLI, another service), sent as `Authorization: Bearer <token>`: `bt_` and 32 random bytes in base64url, answered once and stored as its SHA-256, carrying its Abilities and an optional expiry, made and revoked only by the session ([ADR 0104](docs/adr/0104-bites-new-auth-writes-sign-in-and-a-password-reset-as-the-applications-own-code.md)).
_Avoid_: access token (a word of OAuth), personal access token, PAT, API key (an `APIKeyCredential` is read from a header of its own, and `APIKey` is one shared secret)

**Ability**:
One thing an API token may do (`notes:read`), chosen from the application's list when the token is made and stated by a route with the policy `can(ability)`. A session has every Ability; a token without the route's is a 403 that names it ([ADR 0104](docs/adr/0104-bites-new-auth-writes-sign-in-and-a-password-reset-as-the-applications-own-code.md)).
_Avoid_: scope (a word of OAuth, which bites does not state), permission, role (a role is a user's, an Ability a token's)

## Documentation

**Documentation layer**:
One of the three layers of the documentation, the guide, the reference and the design pages ([ADR 0050](docs/adr/0050-the-documentation-is-three-layers-held-by-tests.md)): a guide page says how to do a task, a reference page has a heading for every exported name of its area, and a design page joins the ADRs of one topic. `docs/README.md` is the map that joins them.
_Avoid_: manual, API docs (for the reference alone), architecture doc

## Engine and workload

**Engine**:
The part that accepts connections, reads requests and writes responses; everything below the router.
_Avoid_: server, transport

**Parked connection**:
A connection idle for 100 ms that has no goroutine: it is registered with the engine's poller for one event and its goroutine has ended. Bytes, a hangup, its idle timeout on the timer wheel, Shutdown or the close of a WebSocket wake it, which starts one goroutine for it again ([ADR 0005](docs/adr/0005-our-own-http1-engine-with-a-goroutine-per-connection.md)).
_Avoid_: sleeping connection, event-loop connection, detached connection

**Wake**:
What gives a parked connection a goroutine again, exactly once however many causes arrive together; the woken goroutine reads what woke it at once.
_Avoid_: resume (in prose), unpark, notify

**Poller**:
The engine's one epoll instance and goroutine where idle connections park, beside the disconnect watcher of [ADR 0016](docs/adr/0016-the-handler-context-is-cancelled-on-disconnect.md).
_Avoid_: event loop, reactor, netpoller (the Go runtime's own)

**Challenge**:
The `WWW-Authenticate` value of a 401, naming the scheme and realm a client must answer with.
_Avoid_: auth header, prompt

**Session**:
A value of the application's type kept for a browser across requests, sealed in a cookie or held in a store, read as `Session[T]` through the Provider `NewSessions` registers (`Get`) and changed by `Set` and `Clear`, which the framework saves after the handler returns and sends as the answer's `Set-Cookie`; a session that slides (`RefreshAfter`) still ends `MaxLifetime` after its `Set`, and an answer made for one is `Cache-Control: private, no-store` ([ADR 0056](docs/adr/0056-a-session-is-sealed-in-a-cookie-and-changed-by-returning-its-cookie.md)).
_Avoid_: session for a WebSocket's value (that is `Inbox`), session bag, flash

**Signer**:
The holder of the keys that signs a URL with an expiry (`Signer.SignURL`, for a typed route) and, given to the policy `SignedURL`, checks one before the Input is decoded: a link that must not be forged or kept past its time, never one that works once ([ADR 0101](docs/adr/0101-a-signed-url-carries-an-expiry-and-a-signature-and-is-checked-before-the-input-is-decoded.md)).
_Avoid_: signed route, presigned URL, token URL, Verifier (that is the value a Provider of a token calls)

**Sealer**:
The holder of the keys that seals a value of the application's type for one purpose (`Sealer.Seal`) and opens it (`Sealer.Open`): a secret or tamper-evident value kept outside a session, such as a token in a URL, a refresh token in a column or a cookie of its own, as one base64url string with an optional expiry ([ADR 0108](docs/adr/0108-an-application-secret-is-sealed-with-aes-gcm-for-one-purpose-and-opened-with-any-key-it-has.md)).
_Avoid_: encrypter, crypt, vault, cipher, MessageEncryptor, verifier (a Sealer hides and checks; a Signer only checks a URL)

**Purpose**:
The short name of what a sealed value is for, given to `NewSealer`; a value sealed for one purpose never opens as another ([ADR 0108](docs/adr/0108-an-application-secret-is-sealed-with-aes-gcm-for-one-purpose-and-opened-with-any-key-it-has.md)).
_Avoid_: context, scope, salt, audience

**Verifier**:
The value of `bites/jwt` whose `Verify` method checks a token's algorithm, signature and claims and decodes the claims into the application's type; a Provider that asks for a `BearerCredential` calls it with the token ([ADR 0062](docs/adr/0062-jwt-verification-is-a-module-whose-key-fixes-the-algorithm.md)).
_Avoid_: token parser, validator (a token that fails is an invalid credential, not invalid input)

**Key source**:
What finds the key a token names by `kid`: a fixed set (`jwt.Keys`) or a fetched JWKS (`jwt.JWKS`). Its failure to look is a 500, never a 401 ([ADR 0062](docs/adr/0062-jwt-verification-is-a-module-whose-key-fixes-the-algorithm.md)).
_Avoid_: keyring, keystore

**Security scheme**:
The kind of credential the API document says a route needs (`bearerAuth`, `basicAuth`, `apiKeyAuth`, `cookieAuth.sid`), read at Registration from the credential types the route's Providers and policies ask for and from the policies `APIKey` and `BearerToken`; a Provider that reads a credential from a `Request` by hand states none ([ADR 0069](docs/adr/0069-the-api-document-states-what-a-routes-providers-and-middleware-ask-and-answer-and-a-route-can-be-left-out.md)).
_Avoid_: auth type, security definition (OpenAPI 2's word)

**Optional credential**:
An Input field or bundle field `Opt[T]` whose Provider of `T` answers an error that wraps `ErrNoCredential` when the request sends none (whoever wrote that Provider, a credential type's or the application's own): the field is absent then, and any other error is the answer, so a credential that is sent and not good is still a 401. The API document adds the empty requirement `{}` ([ADR 0069](docs/adr/0069-the-api-document-states-what-a-routes-providers-and-middleware-ask-and-answer-and-a-route-can-be-left-out.md)).
_Avoid_: anonymous auth, soft auth, guest mode

**Password hash**:
The PHC string `Hasher.Hash` of `modules/auth/password` returns, `$argon2id$v=19$m=65536,t=3,p=1$salt$key`, stored whole in one column: the algorithm, its parameters, the salt and the key travel together, so `Hasher.Check` reads them from it and hands back a `Result.NewHash` when they are weaker than the current ones.
_Avoid_: password digest, encrypted password, bcrypt hash

**Scopes**:
`jwt.Scopes`: the scopes a token grants, a claim of the application's claims type that reads a space-separated string (`scope`) or an array (`scp`) alike and answers `Has` and `HasAll`.
_Avoid_: permissions, roles (those are the application's own type, in a nested claim), grants

**Credentials function**:
`storage.CredentialsFunc`: the function an S3 disk calls for the keys that sign each request, so rotating credentials are the function's to cache. `storage.StaticCredentials` is the one for a key from configuration.
_Avoid_: credential provider, credentials chain, auth config

**Legacy hash**:
A stored password hash that is not argon2id, read through `Hasher.Legacy` and always replaced: a match is `OK` with a `NewHash`.
_Avoid_: old hash, imported hash, bcrypt hash (that is one kind)

**Rate limiter**:
`limit.Rate`: a token bucket per key (the client address by default, or a user's id through `Allow` in a Provider), held in a bounded in-memory store or a shared `limit.Store`, which for Postgres is the module `pg/ratelimit` and for Redis or Valkey the module `redis/ratelimit`. Each has a `Name`, which its `RateLimit` headers carry and a shared store keeps its buckets under; two different ones of one Name given to the app are refused at Registration ([ADR 0055](docs/adr/0055-rate-limiting-is-a-token-bucket-per-key-with-a-bounded-store.md), [ADR 0085](docs/adr/0085-a-postgres-rate-limit-store-is-a-module.md), [ADR 0093](docs/adr/0093-redis-and-valkey-stores-are-two-modules-and-every-change-is-one-lua-script.md)).
_Avoid_: throttle, quota manager

**Take**:
`limit.Take`: what a `limit.Rate` asks of a shared `limit.Store` for one request: the limiter's Name, the key, the bucket (`Burst`, `Interval`) and the `Cost` to spend. The store reads the time from `bites.Now(ctx)`, so a test clock reaches it ([ADR 0055](docs/adr/0055-rate-limiting-is-a-token-bucket-per-key-with-a-bounded-store.md)).
_Avoid_: hit, increment, consume

**Idempotency key**:
The value of the `Idempotency-Key` header with which a client marks a write it may send again (a retry after a timeout, a redelivered webhook); the middleware of `bites/idempotency` claims it in an `idempotency.Store` before the handler runs, keeps the answer of a request that did its work, and answers the same request sent again with that answer and `Idempotent-Replayed: true`. A key belongs to the credentials that sent it, or to what `idempotency.Options.Scope` returns, and to one route ([ADR 0090](docs/adr/0090-a-write-sent-again-with-the-same-idempotency-key-is-answered-with-the-first-answer.md)). Instances behind one balancer share their claims and answers through `pg/idempotency` or `redis/idempotency` ([ADR 0118](docs/adr/0118-an-idempotency-store-shared-by-instances-is-a-module-for-postgres-and-one-for-redis-held-to-the-idempotency-spec.md)).
_Avoid_: request id, dedupe key, replay token, nonce

**Claim**:
What an `idempotency.Store` records for a key while a request runs: the key is held until `InFlight` passes, a duplicate that arrives meanwhile is answered 409, and the claim is completed with the answer or released, by its claim token, when the request did not do its work. Not a lock the handler holds ([ADR 0090](docs/adr/0090-a-write-sent-again-with-the-same-idempotency-key-is-answered-with-the-first-answer.md)).
_Avoid_: lock, lease, reservation

**Claim token**:
The `idempotency.Token`, 16 random bytes the middleware makes for each claim and the store keeps beside it, so `Release` removes only the claim it names: a request whose claim passed its `InFlight` never frees the claim of the request that took the key after it. Never a secret and never sent to a client ([ADR 0090](docs/adr/0090-a-write-sent-again-with-the-same-idempotency-key-is-answered-with-the-first-answer.md)).
_Avoid_: lock token, fencing token, nonce

**Concurrency limiter**:
`limit.Concurrency`: a middleware made by `limit.NewConcurrency`, given with `Use` to the app, a Router or a route, that lets at most `Limit` requests run behind it, holds `Backlog` more for at most `MaxWait` in arrival order, and answers the rest 503 with `Retry-After`. One limiter given to several scopes is one limit shared by them, and two different ones of one Name are refused at Registration ([ADR 0091](docs/adr/0091-a-concurrency-limiter-bounds-the-requests-running-queues-a-few-and-answers-the-rest-503.md)).
_Avoid_: throttle, bulkhead, semaphore, max connections

**Backlog**:
The requests of a `limit.Concurrency` that wait for a slot when `Limit` are running, bounded in number by `Backlog` and in time by `MaxWait`, served in the order they arrived. A request that finds it full is shed at once ([ADR 0091](docs/adr/0091-a-concurrency-limiter-bounds-the-requests-running-queues-a-few-and-answers-the-rest-503.md)).
_Avoid_: queue, buffer, pool

**Shed**:
To refuse a request with a 503 and `Retry-After` because a `limit.Concurrency` cannot take it now: its backlog is full, it waited `MaxWait`, or the server is shutting down. A shed request has `errors.Is(out.Err, limit.ErrShed)` in its `Outcome` and is counted by `Metrics` as `bites_requests_shed_total`; a request whose client left while it waited is not shed, it leaves the backlog and gives its place back ([ADR 0091](docs/adr/0091-a-concurrency-limiter-bounds-the-requests-running-queues-a-few-and-answers-the-rest-503.md)).
_Avoid_: drop, reject, throttle

**Trusted proxy**:
A load balancer or proxy whose network the app lists in `Options.TrustedProxies`, by CIDR; only a connection from one may name the client's address or scheme in a forwarding header, and the public host and prefix when the app says its proxies write them ([ADR 0025](docs/adr/0025-no-proxy-is-trusted-by-default.md)). No proxy is trusted by default.
_Avoid_: real IP middleware, proxy headers, proxy depth, trusted hops

**Public host**:
`Request.PublicHost`: the host, with its port, that the client asked for: the `X-Forwarded-Host` a trusted proxy wrote when the app says its proxies write it (`ForwardedHost`), the `Host` header otherwise. The `Host` header itself is what this hop was sent. With the public prefix (`Request.PublicPrefix`, the path a proxy strips, from `X-Forwarded-Prefix` under `ForwardedPrefix`) and the scheme it makes `Request.PublicURL` ([ADR 0025](docs/adr/0025-no-proxy-is-trusted-by-default.md)).
_Avoid_: external host, real host, base path (for the prefix)

**Client (of a test app)**:
`bitetest.Client`, made by `bitetest.New(t, app)`, `Client.Fresh`, `Client.WithHeader` or `Client.ActingAs`: a browser of the app a test started that keeps the cookies the app sets, sends them back by a browser's rules and follows redirects when the Request says `Follow` ([ADR 0027](docs/adr/0027-an-in-memory-entry-point-runs-the-engine-path.md)). Not the outbound `httpclient` module, and not a Client address.
_Avoid_: cookie jar (for the type), test browser, session helper

**Acting as**:
`c.ActingAs(sessions, value)`: a Client signed in as `value` with no sign-in request, by saving the session the sign-in handler would save, through the application's own `Sessions`, so every Provider and Policy still runs ([ADR 0027](docs/adr/0027-an-in-memory-entry-point-runs-the-engine-path.md)). It is a function of `bitetest` and nothing in the core turns a Policy off for it.
_Avoid_: login helper, force login, impersonate, test user, auth bypass

**Client address**:
`Request.ClientAddr`: the peer of the connection or, when the peer is a trusted proxy, the rightmost address of `X-Forwarded-For` that is not a trusted proxy. The peer itself is the remote address.
_Avoid_: real IP, remote IP, client IP (in prose)

**Readiness**:
Whether the app wants traffic: 200 on the Ready path while it serves, 503 from the moment the drain starts or while a Component's `Ready` returns false ([ADR 0052](docs/adr/0052-health-and-readiness-follow-shutdown.md)). It checks no dependency. Liveness is the other path, 200 for as long as the app serves.
_Avoid_: health check (for readiness alone), up, status endpoint

**Certs**:
The server certificate in force behind a `tls.Config`'s GetCertificate, replaced while serving by Reload or Set; a failed reload changes nothing.
_Avoid_: cert store, keypair reloader, hot reload

**Shutdown delay**:
What `Options.ShutdownDelay` adds before the drain stops accepting: readiness fails and the app keeps serving for its length, bounded by half of what is left of the grace period, so a balancer stops sending first ([ADR 0052](docs/adr/0052-health-and-readiness-follow-shutdown.md)).
_Avoid_: grace period (that is the drain's whole bound), pre-stop sleep, drain delay

**Grace period**:
`Options.ShutdownGrace`, 25 s when zero: how long the drain may take once the context given to `ListenAndServe` or `Serve` has ended, which the shutdown delay, the drain and the Components' stops all spend; shorter than the orchestrator's kill timeout ([ADR 0029](docs/adr/0029-shutdown-drains-and-then-closes.md)).
_Avoid_: shutdown timeout (for this one number), drain timeout, kill timeout (that is the orchestrator's)

**Reference workload**:
The application shape every design is judged against first: a JSON API over Postgres, with long-lived WebSockets.
_Avoid_: benchmark, use case

## Caching

**Cache**:
`cache.Cache`, typed JSON values with a lifetime, counters and locks over a Store, from the package `bites/cache`; every entry has a positive ttl and every limit is on by default ([ADR 0105](docs/adr/0105-an-application-cache-and-atomic-locks-are-a-module-over-a-store-memory-postgres-or-redis.md)).
_Avoid_: cache store (that is the Store), memoizer, KV

**Cache Store**:
`cache.Store`, the seven methods (`Get`, `Set`, `Add`, `Delete`, `DeleteIf`, `ExtendIf`, `Increment`) a Cache keeps its bytes with, implemented by `cache.NewMemory`, `pg/cache` and `redis/cache` and held to its contract by `cachetest.TestStore`; it knows keys, bytes and time (an entry's end answered on the app's clock), and no types.
_Avoid_: cache driver, backend, adapter

**Remember**:
`Cache.Remember`, the one way to read a cached value or compute it on a miss: the function runs once per key at a time in the process (across instances with `cache.Exclusive`), on a context no caller can cancel, and an error is not cached.
_Avoid_: fetch, get-or-set, memoize, single flight (that is how it is done)

**Stale window**:
The time `cache.StaleFor` keeps an entry after its ttl: a caller that finds it gets the old value at once and one background refresh runs.
_Avoid_: grace, soft ttl, stale-while-revalidate (that is the name of the technique)

**Exclusive**:
`cache.Exclusive()`, the option that makes a `Remember` run its function only under the key's lock in the Store, so once at a time across instances; an instance that finds it held waits, for as long as its context lasts, for the value, never running the function beside the holder's.
_Avoid_: distributed single flight, global lock, stampede lock

**Cache lock**:
`cache.Lock`, a name one holder at a time has across instances, taken with a random token and a ttl, extended (`Lock.Extend`) and released only by that token while it is live; a lock that ended before `Extend` or `Release` is `ErrLockLost`, and an extend never brings it back. A lease, not a fence ([ADR 0105](docs/adr/0105-an-application-cache-and-atomic-locks-are-a-module-over-a-store-memory-postgres-or-redis.md), `specs/cache-lock`).
_Avoid_: mutex (that is in-process), semaphore, distributed lock, Redlock

## Credentials, secrets and keys

**Credential**:
A type a Provider or a policy asks for in its dependencies and the framework reads from the request: `BearerCredential` (the token of `Authorization: Bearer`), `BasicCredential` (the user-id and password of `Authorization: Basic`) and `APIKeyCredential` (the value of the header or cookie its field's `header` or `cookie` tag names). The framework answers an absent one (a 401 that wraps `ErrNoCredential`, with the challenge) and a malformed one (a 400), and states the scheme in the API document; the application's Provider decides whether it is good ([ADR 0054](docs/adr/0054-auth-providers-parse-the-credential-and-the-application-verifies-it.md)).
_Avoid_: token type, auth type, principal (that is who the credential stands for), auth Provider and verification function (the words of the `BearerAuth`, `BasicAuth` and `APIKeyAuth` constructors, which are gone: a Provider that asks for a Credential is a Provider, and what it does with it is its own code)

**ErrNoCredential**:
The error a Provider's or a policy's 401 wraps when the request carries no credential of the kind it reads. It is what makes "absent" differ from "bad": an `Opt[T]` is absent and an `AnyOf` passes to its next policy on it, and any other error is the answer ([ADR 0054](docs/adr/0054-auth-providers-parse-the-credential-and-the-application-verifies-it.md), [ADR 0023](docs/adr/0023-provided-sections-are-checked-at-registration.md)).
_Avoid_: ErrUnauthenticated, ErrAnonymous

**Bundle**:
The form of a Provider's or a policy's dependencies that is an unnamed struct: one dependency per exported field, each a provided type, `Request`, a credential, or a value read from the request by a `header`, `cookie` or `query` tag. A named type is one dependency, so the two never mean the same thing ([ADR 0023](docs/adr/0023-provided-sections-are-checked-at-registration.md)).
_Avoid_: deps struct, parameter object, section (a Provider's dependencies no longer have sections)

**Soft Provider**:
A Provider that only an `Opt[T]` field or an alternative of an `AnyOf` asks for: its failure is kept for those consumers, who read it as "absent" and pass on, or answer it, and every other Provider is hard and answers its failure at once ([ADR 0023](docs/adr/0023-provided-sections-are-checked-at-registration.md)).
_Avoid_: optional Provider, lazy Provider

**Secret**:
`bites.Secret`: a value that must not be printed, held in an unexported field so that `string(s)` does not compile, and written as `[secret]` by every `fmt` verb, `slog`, JSON and text; the one way out is `Reveal`. `APIKey` and `BearerToken` take one and compare it in constant time ([ADR 0108](docs/adr/0108-an-application-secret-is-sealed-with-aes-gcm-for-one-purpose-and-opened-with-any-key-it-has.md)).
_Avoid_: password string, sensitive string, redacted

**Key**:
`bites.Key`: the 32 random bytes of a `Signer`, a `Sealer` and the sessions, read from 64 hexadecimal characters or base64 by `UnmarshalText` and `ParseKey` and refused when the length is wrong or all bytes are zero; it prints as `[key]` ([ADR 0108](docs/adr/0108-an-application-secret-is-sealed-with-aes-gcm-for-one-purpose-and-opened-with-any-key-it-has.md)).
_Avoid_: secret key, signing key (the Signer's, the Sealer's and the sessions' keys are one type), SignKeyLen, SealKeyLen

**Policy constructors**:
`Allow` (a function of the application's), `Authenticated[T]` (the Provider of `T` answers), `APIKey` and `BearerToken` (one shared secret), `SignedURL` (a link a `Signer` signed) and `AnyOf` (the first that finds its credential and allows): the only ways to make a `Policy` ([ADR 0102](docs/adr/0102-every-route-states-its-policy-or-that-it-is-public-and-a-route-that-states-neither-is-refused.md), [ADR 0101](docs/adr/0101-a-signed-url-carries-an-expiry-and-a-signature-and-is-checked-before-the-input-is-decoded.md)).
_Avoid_: guard, filter, authorizer, a route option that checks a policy (the policy is given to `Require`)

**SendOnly**:
`bites.SendOnly`, an `Inbox[struct{}]`: what the handler of a WebSocket the client only listens on returns, `return bites.SendOnly{}, topic.Subscribe(key, s)`. It has no `OnMessage`, so a message from the client closes the socket with 1003 and the reason `this socket takes no messages`.
_Avoid_: `Inbox[struct{}]` written out, a no-op `OnMessage` to ignore the client, listen-only

**Pool**:
`pg.Pool`, the database of an application: a `pg.DB` that is also a Component made by `pg.Open(url, o)`. Given to `app.Manage`, it applies the migration Sets (it is the app's Migrator), connects and prepares every Declaration in its `Check`, feeds readiness with `Ready` and closes after the drain ([ADR 0099](docs/adr/0099-sql-is-declared-at-package-level-checked-against-the-database-and-read-into-structs-by-name.md)).
_Avoid_: connection pool in prose about the Pool of bites (pgx's own pool is inside it), `pg.Service`, a `pg.Check` call in `main`

**FeedQuery**:
`pg.FeedQuery`, the paging parameters of a Feed as the query struct a client sends (`after`, `limit`), with their rules as tags, embedded in an Input and given to `Fetch` whole; `pg.PageQuery` is the same for a Page (`offset`, `limit`).
_Avoid_: `pg.Limit` and `pg.Offset` as types, passing the cursor and the limit to `Fetch` apart

**Job worker**:
`pg/jobs.Worker`, the Component `queue.Worker()` returns: its `Run` claims the due Jobs of the Job queue, extends their leases, takes back the ones whose lease ran out and runs the schedules of the Job kinds, until the app stops it; then it waits `Options.StopWait` for the running Jobs and puts back the ones it could not wait for. Giving `Manage` the Job queue and not its Job worker migrates the tables and runs nothing.
_Avoid_: Worker alone for it (a `job.Worker` is a Task that runs one function), service, consumer, runner

**TryLock**:
`cache.Cache.TryLock(ctx, key, ttl)`: take a lock if no one holds it and otherwise return `ErrLocked` at once; `Cache.Lock` is the same lock that waits until it holds it or its context ends (the shapes of `sync.Mutex.TryLock` and `Lock`). There is no wait argument: the wait is the context's.
_Avoid_: lock with a zero wait, `wait`, `block` (Laravel's), non-blocking lock

**Accounts**:
`auth.Accounts[A]`, made by `auth.New(auth.Options[A]{Find, SetHash, PerClient, PerEmail})` in `modules/auth`: the one call that signs a user in, `Attempt(ctx, client, email, password)`, and the one that hashes a new password, `Hash`. `A` is the application's own account type, found and stored through its two functions; the session stays in the handler ([ADR 0104](docs/adr/0104-bites-new-auth-writes-sign-in-and-a-password-reset-as-the-applications-own-code.md)).
_Avoid_: user store, authenticator, auth service, login manager, user provider (a Provider is the thing that makes a `User` from a session)

**Attempt**:
`Accounts.Attempt`, a sign-in: it takes one try from the limit of the email and client address and one from the email's looser cap, finds the account, checks the password (an email with no account against a decoy hash, so it takes as long), answers `ErrInvalidCredentials` for every failure, and stores a stronger hash when the stored one is weak, logging a failure to store it. Its doc comment lists each choice, and a test holds each.
_Avoid_: authenticate, verify credentials, check password (the `Hasher`'s `Check` is one step of it)

**Email**:
`auth.Email`, a string type that trims, lower-cases and checks itself as it is decoded (the core's `validate:"email"` is its check), so sign-up and sign-in store and look up one form of an address; documented as `format: email`. A field `string` with `validate:"email"` checks an address and keeps what the client wrote.
_Avoid_: email string, normalised email, `strings.ToLower` in the handler
