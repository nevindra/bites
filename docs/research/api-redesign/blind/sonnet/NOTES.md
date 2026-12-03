# Design notes

Each choice below says why a model writes it first, and how it keeps the fixed properties. "Build" means `App.Build`, which `Run` and `bitetest.New` call before anything is served; it returns every mistake at once with the registering file and line, so one run shows all of them.

## One input struct, tags say where a value comes from

A model writing Go reaches for struct tags (`path:"id"`, `query:"limit"`, `json`, `validate`) because Echo, Huma, gin and go-playground taught it that. The `Body` and `Form` field names are the one exception: they carry no tag because the body is singular and a field name is read by both a person and an agent.
Start-up catches: a `{id}` in the path with no `path:"id"` field, a `path` tag with no `{id}` in the pattern, a path field that is a type with no decoder, a field with no tag and no provider (`bites: GetNote.ID has no source`), two fields claiming one name, a tag key that is nearly a known one (`querry`).
The input type is the whole contract, so OpenAPI is derived from it, with no handler body to read. Decoding is generated per type at Build from the field list, so a request costs the input struct plus its body buffer: the two allocations, no map, no per-request reflection.

## Handler is `func(ctx, In) (Out, error)`, always

One shape means an agent never chooses. The cost is `bites.None` for a route with no input or no body. I took that over three overloads (`Get`, `GetNoInput`, `GetNoBody`) because an agent that knows one signature knows all.
`context.Context` first is the Go rule. The standard library is used in signatures (`context`, `time`, `io`, `log/slog`), but never `net/http`: the response is the return value, so a handler needs no writer, and this keeps the core free of the package. Headers a handler needs are input fields; headers it sets are fields of the response types.
Keeps: the response comes only from the return value. The error return is the second half of the same rule: `bites.NotFound(...)` is the answer, any other error is a 500 whose cause is logged and never sent.

## Wire names default to lowerCamel of the field, db names to snake_case

The first draft of any Go struct has no tags. If every field needed `json:"createdAt"` the agent writes it wrongly or forgets it, so the default is the one the OpenAPI document and the spec use. The `json` tag still works as an override, because that is what a model writes when it has a reason. The same rule is applied to jsonb columns, so the stored JSON and the wire cannot drift (one naming system, not two).
Start-up catches: two fields that map to one name; a db column the SQL returns that no field maps to (at Check, with the column named).

## Validation tags in go-playground syntax, checked against the type

`validate:"min=1,max=100"` is the syntax a model already knows. The old design needed a named type with a `Length()` method for every bound, which no model guesses.
`min` and `max` mean length for strings and slices and value for numbers, as in the library the model remembers. Start-up catches: `max` on a bool, `email` on an int, `regexp` that does not compile, `min` greater than `max`, `oneof` on a struct, an unknown rule or one at edit distance one from a known rule (`mx=3`: did you mean max), a `default` that does not parse as the field's type or that breaks its own `min`, a `default` on an `Opt`.
The error is a 400 with a location from the wire names: `body.items[2].qty`, `query.limit`, `path.id`, `form.image`.

## Required unless optional, and `Opt[T]` for optional

Absence has to be distinguishable from zero, and a pointer is what a Go developer writes first. I chose `Opt[T]{Value, Set}` instead because a `*T` is one allocation per optional field per request, against the two-allocation budget, and a nil pointer reads as an unchecked dereference. `Opt` has `Or(def)`, encodes to SQL `NULL`, and is the same type everywhere (query, header, body, PATCH).
Start-up catches the pointer anyway: a `*T` field in an input is refused with "use bites.Opt[T]". A field with no `Opt` and no `default` is required, so forgetting a field cannot silently become a zero. Unknown JSON members are rejected by the decoder, which names the member (`body.colour`).

## Policies are route options, and a route without one fails Build

`bites.Public()` and `bites.Need[User]()` sit at the end of the route, where a reviewer reads them, and on a group so the common case costs one line. A model writes `r.Use(auth)` in chi and Echo, so the group form is the familiar one.
`Require(isAdmin)` takes `func(ctx, User) error`: the policy's parameter is the value it needs, so there is no handwritten "ask for the type" idiom and no `func signedIn() error { return nil }`. Because `Require` is generic over `D`, the compiler checks that the function and the type agree; Build checks that a provider for `D` exists.
Policies run before the body is decoded, so a caller with no right never makes the server parse their payload. A provider failing (no session) is the 401 before any policy runs, so `Require(isAdmin)` alone covers "signed in and an admin".
Start-up catches: a route with none, `Public()` under a group that states a policy (a contradiction, not an override), a policy whose dependency has no provider, a provider cycle, `Any()` with no members, a duplicate `Public` and `Need`.

## Providers, not middleware that stuffs the context

`bites.Provide(app, fn)` with `fn(ctx, D) (T, error)` is how a per-request value (the user, the session) exists. The alternative, `ctx.Value(userKey)`, can only fail at run time, and a model gets the key and the type assertion wrong. A provider's output type is its identity, so an input field, a policy and another provider all ask for it by type. Registration order does not matter because Build resolves the graph; the old "Provide before the first route" rule is gone.
Only providers a route asks for run for that route, so a public route pays nothing. A provided value is built fresh per request, never pooled, so it can be kept by user code.

## Responses are types: `Created[T]`, `SSE[T]`, `*storage.Object`, `None`

The response type states what the route answers, so the OpenAPI document and the handler cannot disagree: `Created[Note]` documents a 201 with a `Location` header, and an empty Location is a 500 whose message says so. There is no separate `SetsLocation()` option to forget. A returned `*storage.Object` is a file response with ranges and conditional requests; a returned `SSE[T]` is a stream. Both are chosen by the type, and nothing else returns them.
Errors are values (`return Note{}, bites.NotFound(...)`), the Go way, so the model never learns a second error channel. Statuses an error can carry are listed by the constructors used, which the API document reads from the handler's registered options; an undeclared status in a response is logged in development.

## Group paths may be empty, and `Route` is a typed handle

`app.Group("", bites.Public())` is what a model writes to share a policy at the root. It is allowed (the old design refused it). `bites.Get` returns `*Route[In]`, whose `Path(in)` builds a link from the typed input, so a Location or a signed link cannot name a path param that does not exist. A route not yet registered returns an error from `Path`, not an empty string.

## Lifecycle: `app.Manage(x)` and `app.Run(ctx)`

A model writes `defer db.Close()` and `go worker.Run(ctx)`. `Manage` does both from the type's methods (`Run`, `Check`, `Ready`, `Close`) and orders them: resources close in the reverse of the order they were managed, so a pool registered first closes last. That removes three rules that lived in comments (service order, a manual `pg.Check`, readiness wiring). `Run` is the only call for serve-and-shut-down, taking the context from `signal.NotifyContext`, which is how every Go service already starts.
Start-up catches: a Check failure (bad SQL, a missing table, a module set not migrated) stops start-up with the statement and its registering line; a database that cannot be reached is the same failure, so "pg.Open does not connect" is no longer a trap. Readiness is false until every managed `Ready()` is true, which is how the pgnotify broker holds the app out of rotation without a `var app` cycle.

## Clock in the context

`bites.Now(ctx)` is the clock for handlers, jobs, limiters, sessions, signers and caches. The alternative, a `Clock` argument on each, is eight places to forget and the old design's two `Clock` types. A test passes `bites.WithClock(fake)` once to the app. Anything started by `Manage` or by `bitetest.Client.Context()` carries it.
Cost: none per request beyond a pointer in a context the framework already builds.

## Sessions, CSRF, rate limits

`session.Session[Login]` as an input field is what a model writes after seeing the type: `in.Session.Start(...)`. The cookie is written after the handler returns, from the session's state, so the handler holds no writer. `Start` rotates the id, so a model cannot forget to renew on login. The cookie name, `__Host-` prefix and attributes are the manager's, so there is nothing for the policy and the cookie to disagree on.
CSRF protection is on for every unsafe method on a route that reads a session, with no switch, and is stated in the OpenAPI document. A cross-site request is a 403 problem naming the header.
`limit.New("login-email", ...)` takes the name once, and the store is a constructor argument; two with the same name on one store panic at construction. `Allow` returns the 429 as an error, so the handler's `if err := ...; err != nil { return ..., err }` is the whole use.
Password hashing has the check-and-rehash step in one call, and an unknown user costs the same as a known one.

## Uploads: `bites.Upload` with `accept` and `maxsize`

A model reads the field and writes `Image bites.Upload` with an `accept` tag. The type is sniffed from bytes. `MaxBody` is derived from the sum of `maxsize` plus framing (64 KiB), so no number to guess. Start-up catches: `accept` on a non-`Upload`, `maxsize` that does not parse, an `accept` type the sniffer cannot recognise, `accept` and a dimension rule that cannot be checked together, `Form` and `Body` in one input, a multipart route on `Get`.
One download route allows either credential: `bites.Any(bites.Bearer(t), bites.SignedBy(s))`. Alternatives are an explicit combinator, so both are visible on one line and the old "two routes sharing one handler" workaround is not needed.

## Realtime: channels

`hub.Subscribe(ctx, key) (<-chan T, error)` is a Go channel, the thing a model already writes for fan-out; it ends when ctx ends, so there is no stop function to forget. A WebSocket handler gets the typed `*Socket[Recv, Send]`, and `ws.Serve(ctx, lines, onMessage)` is the entire pump. An SSE handler returns `bites.SSE[T]{Events: ch}`. A hub keyed by data replaces the Topic versus Topics split: there is one family, and a key is client data so Build cannot check it, but the path field's `validate` bounds it (shown in the program) and a key the broker cannot carry is an error at Subscribe, returned as the handler's error and logged with the key.
Start-up catches: a `WS` handler whose `Recv` has a field the codec cannot decode; an input with a body on a socket route (the handshake is a GET); a missing policy. Per message, the socket validates `Recv` and closes with 1007 and a reason naming the field. Shutdown closes sockets with 1001 and ends SSE streams.

## Jobs: Kind at package level, one transaction

`var sendConfirmation = jobs.Kind[Confirmation]("send_confirmation", jobs.Retry{...})` reads like `var ErrX = errors.New(...)`, and `Enqueue(ctx, tx, args)` takes the transaction, so the atomic enqueue is the only spelling. `jobs.Handle(q, kind, fn)` is typed by the kind's argument, so a handler of another type does not compile. The cron spec is a string with a `TZ=` prefix, as robfig/cron has taught; it is parsed at Build, so a bad spec, an unknown zone (zone data is embedded) and a kind with no handler stop start-up.
Roles are two apps built from one stack: the web app has no `Worker` managed, so it can enqueue but nothing runs there; the worker app has no routes. The difference is visible in two functions, not in a flag read inside the queue. The in-process sweep is `app.Every`, named differently from the durable `Schedule` on purpose, because the guarantees differ.
Delivery is at least once, and `Job.ID` is passed to the mailer as an idempotency key in the program.

## Config

`config.Load(&settings)` with `env` and `flag` tags reads names exactly as written (no forced prefix). A field with no default is required, every problem is reported together, `Secret` redacts in logs, and `Key` is 64 hex characters checked at load, so a placeholder key fails there and not at the first request.

## Tests

`bitetest.New(t, app)` builds and starts the app on the in-memory transport and fails the test with every Build error, so a Registration mistake is found by any test, not just a dedicated one. The client holds cookies and sends the same-origin header, so a session test reads like a user session. `Expect(201)`, `Problem(400).HasLocation("body.title")` read as the sentence the test name says. Multipart, WebSocket and SSE each have one helper (the old tests wrote twelve lines for a multipart body). `pgtest.New` gives a fresh migrated schema and skips with a reason when no database is configured.

## Properties kept, in one place

Types are the contract, caught at Build: path and tag mismatches, rules that do not fit a type, undecodable fields, pointers, defaults, duplicate names, missing providers, missing policies, bad cron, unknown zones, missing job handlers, bad SQL. Not catchable at start-up, stated: a path value's content (a room name), a header's content, which are bounded by `validate` tags and answered as 400 or closed with 1007.
Every route states a policy or `Public()`. The response is the return value. The core imports no `net/http`: `Request` is a small read-only view, and responses are types. A typed JSON request costs the input struct and one body buffer; sessions and providers add one allocation each only on the routes that ask for them. No string lookup of a request value exists in a handler (`r.PathValue` has no counterpart).
Unknown JSON members are a 400 naming the member; absence is `Opt`.

## Where I am least sure

`validate` tags are strings, so a typo is caught at Build, not by the compiler. `Provide[T, D]` takes one dependency (use a struct provider to combine). `bites.Any` composes only policies of the same kind of answer. `Manage(x any)` takes an `any`: it is the one stringly-shaped spot in the API, so Build refuses a value with none of the four methods ("Manage(x): x has no Run, Check, Ready or Close").
