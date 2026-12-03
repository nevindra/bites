# Why each choice, and how start-up holds it

For each design choice: why it is the shape a Go developer or a model writes first, which of the fixed properties it keeps, and how. "Check" below means `App.Check`, which `App.Run` and `bitetest.New` call before anything is started or listened on; it collects every mistake of the whole app and reports them together, each with the file and line of the registration that made it. Because Check runs after all registration, the order of `Provide`, `Use`, `Service` and the routes in `newApp` never matters, which removes a class of rules a reader cannot see in the types.

## The handler is `func(ctx, In) (Out, error)`, registered by `bites.Get(r, pattern, h)`

Why first: it is the shape of huma, of gRPC generated servers and of every "typed handler" Go library; a model asked for a typed JSON endpoint in Go writes `func(ctx context.Context, in X) (Y, error)` before anything else. Registration is a package function because Go methods cannot have type parameters, and `huma.Get(api, path, handler)` has made that spelling familiar.

Keeps: the response comes only from the return value (there is no writer anywhere in the signature, and the status comes from `Out`'s type); the API document is built from `In` and `Out` at Check; no `net/http` type is in the signature. The decoder for `In` is built once at Check from its fields' offsets and tags, so a request decodes into one `In` value with no map and no reflection; `Opt[T]` is a value, not a pointer, so an optional field costs no allocation.

Start-up catches: a field type the decoder cannot handle (a func, a channel, an interface, a map with non-string keys); two fields with one wire name; an `Out` the encoder cannot handle.

## The Input is a struct with `path`, `query`, `form` tags and a `Body` field

Why first: struct tags are how Go says "this field comes from there" (`json`, `db`, `env`, huma's `path` and `query`, echo's `param`); a model reaches for them without being told. The JSON body as a field named `Body` is huma's, and keeps the body's own type reusable (`NoteFields`, `Credentials`). `Form` is the same idea for multipart, so an upload reads like a JSON route.

Keeps: types are the contract; every field has exactly one source; the 400 names the wire location (`query.name`, `body.lines[2].qty`, `form.file`) because the location is built from the tags. Unknown JSON members and unknown query parameters are 400s naming them. A field is required unless it is `Opt[T]` or has a `default`, so absence is never silently zero.

Start-up catches: a `{id}` in the pattern with no `path:"id"` field, and a `path` field whose name is not in the pattern; a `Body` on a GET or DELETE; both `Body` and `Form`; a `FormFile` outside `Form`; a `default` that does not parse as its field's type or breaks the field's own rules; a `default` on an `Opt` (two ways to say optional). A tag is a string, but it is never looked up at request time: it is parsed once, so a typo is a refusal at Check, not a run-time miss.

## Validation is go-playground's `validate:"min=1,max=64"`

Why first: go-playground/validator is the most used validation library in Go, and its tag is what a model writes for "max 64" without looking anything up. The alternative of a named type with a method (`type Name string; func (Name) Length() (int, int)`) costs three lines and a name per bound and is never the first guess.

Keeps: a 400 that names the exact field; the bounds appear in the OpenAPI document (`maxLength`, `minItems`, `maximum`) because they are read at Check. Rules on a slice element's fields run per element, which gives `body.lines[2].qty`.

Start-up catches: an unknown rule, with the nearest known name suggested (`mxa` → "did you mean max?"); a rule that does not fit the field's type (`email` on an int, `maxsize` on a string, `accept` on anything but a `FormFile`, `min` greater than `max`); a malformed argument (`max=abc`, `maxsize=5Mb`); an `accept` type the sniffer cannot recognise. Where validator itself panics at the first request, this one refuses at Check.

## Optional is `bites.Opt[T]`, shaped like `sql.Null[T]`

Why first: the standard library already answers "a value that may be absent" with `sql.Null[T]` (Go 1.22), and a pointer is the other first guess. `Opt` keeps the comma-ok `Get()` a Go reader knows and adds `Some(v)`.

Keeps: absence is distinct from zero (PATCH sends `{"body": ""}` to empty the body and omits `title` to keep it); a pointer would also distinguish them but costs one allocation per present field, which would break the two-allocation budget for a typed request. As an SQL argument an unset `Opt` is NULL, so a PATCH is one `coalesce` statement with no code per field; in an answer an unset `Opt` is omitted.

## Statuses: a plain type is 200, `Created[T]` is 201, `NoContent` is 204; errors are returned

Why first: returning the body is what huma and gRPC do; `Created[T]{Body, Location}` is the one place a status needs a header, and a struct literal with named fields is readable with no constructor to learn. Errors use the constructors every framework has (`bites.NotFound("no user with id %d", id)`), and a module error carries its own status through `HTTPStatus() int` so `pg.ErrNotFound` is a 404 with no mapping code in the handler.

Keeps: the response comes from the return value; every error answer is problem+json; a 500's detail is logged and not sent. The API document has 201 and Location from the type at Check. Statuses a handler can return through an error cannot be seen in types, so `bites.Returns(409)` declares them; an undeclared one is still answered and is logged as a warning naming the route and the option to add, so the gap is said where an agent reads, not skipped. A route with a path parameter documents 404 without saying so, since it is nearly always true.

## Policies: there is no `app.Get`; a Router comes from `app.Public()` or `app.Require(policy)`

Why first: chi's `r.With(mw).Get(...)` and gin's groups already teach "routes hang off a group that carries middleware". Making the policy the only way to get a group turns "every route states a policy or that it is public" from a start-up check into a compile error: there is nothing to call that registers a route without one. A group at the root is just `app.Require(signedIn)` with no prefix, which the auth program needs for `/logout` and `/me`.

`bites.Allow("admin", func(ctx context.Context, u User) bool { return u.IsAdmin })` is a predicate on a typed value, which is what a model writes when asked "only admins": the type parameter `User` says what the policy needs, and the name is for the log, the 403 detail and the API document. `bites.APIKey("X-API-Key", key)` and `bites.BearerToken(token)` are policies that need no provider, so the common "one shared secret" cases are one line with a constant-time compare the app cannot get wrong. A `*Signer` is itself a policy, so a signed-link route is `app.Require(signer)`.

Keeps: every route is denied by default; a policy may depend on a value provided per request (the signed-in user). Policies run before decoding, so an unauthorised caller never costs a decode.

Start-up catches: a policy asking for a `T` that nothing provides; an empty API key or token; a signer key under 32 bytes or all zeros; a route under `Require(signer)` whose Input also declares `expires` or `signature` (they belong to the policy).

## Per-request values: `bites.Provide` and `bites.ProvideFrom`, keyed by type

Why first: dependency injection by type is how fx and wire work, and a field `User User` in the Input reads as "this handler needs the user" without explanation. `ProvideFrom(app, a.currentUser)` with `currentUser(ctx, *sessions.Session[Login]) (User, error)` builds the user from the session; the dependency is in the signature.

Keeps: types are the contract (the handler's need for a user is in its Input, so the API document marks the route as authenticated); no stringly `ctx.Value` lookup that fails at run time. A provider runs only for a request whose route asks for its type, at most once, and its result is kept in a slot whose index was fixed at Check, not in a map.

Start-up catches: an Input field or policy parameter of a type nothing provides (the message names the field and suggests `bites.Provide(app, func(context.Context, *bites.Request) (T, error))`); two providers of one type; a `ProvideFrom` whose `D` has no provider; a cycle.

## Sessions: `sessions.New[Login]`, `Session.Get/Set/Clear`

Why first: scs and gorilla/sessions have the same three verbs; making the session generic over its data removes the `map[string]any` and the type assertion. `Set` always issues a new session id, so the login handler cannot forget to renew against fixation: there is one call and it is the safe one.

Keeps: the response comes from the return value: the session is a provided value the framework saves and whose cookie it sets after the handler returns, so the handler never touches a header. The cookie name of the session and the API document's cookie scheme come from one `Options.Cookie`, so they cannot disagree. Changes made by the provider on a 401 (clearing a session whose user is gone) are saved too.

Start-up catches: a zero, short or all-zero key; a `__Host-` cookie name with options that break its rules; a pg-backed store built after its DB has started (its table would be missing).

## Cross-site protection is one middleware, `bites.CrossOriginProtection()`

Why first: it is the name and the behaviour of `net/http.CrossOriginProtection` from Go 1.25, which a model that knows current Go reaches for; it needs no token in forms or in tests. The test client sends `Sec-Fetch-Site: same-origin` as a browser would, and a test sends `cross-site` to see the 403.

Keeps: a client error is problem+json naming why (the header it saw). The middleware states its 403 so every unsafe route documents it.

## Rate limit: `limiter.Take(ctx, key)` returns an error that is the 429

Why first: `rate.Limiter.Allow()` is the known verb; returning an error instead of a bool lets the handler write the one-line `if err := ...; err != nil { return User{}, err }` it writes for everything else, and the error carries the status and `Retry-After`. The key is any string, so "per email" is just the email.

Start-up catches: two limiters with one `Name` (they would share counters); a zero `Max` or `Per`.

## Passwords: `password.Hash` and `password.Check(hash, pw) (newHash, err)`

Why first: it is bcrypt's pair of functions; the extra `newHash` return makes the rehash on login a visible `if newHash != ""` instead of a separate call to remember. An empty hash spends a full check, so the "unknown email" path needs no dummy hash in the app and takes as long as a wrong password.

## Uploads: a `Form` section with a `bites.FormFile` and `maxsize`/`accept` rules

Why first: `FormFile` with `Open()` is `multipart.FileHeader`; size and type are rules in the same `validate` tag as every other bound. `Ext()` gives the extension of the sniffed type, so the stored key cannot lie about the content.

Keeps: limits on by default (the request's whole size limit is derived from the files' `maxsize` plus the other fields, never a guess the app writes); a non-image is a 400 naming `form.file`; a too-large file is a 413 before it is read to the end. The file's bytes belong to the handler until it returns; nothing pooled reaches it.

Start-up catches: a `FormFile` without `maxsize`; an `accept` type the sniffer does not know.

## Files out: return `bites.Content`, which `storage.Open` builds

Why first: `http.ServeContent` already taught Go that a seekable body plus a time and a name is enough for ranges and conditional requests; here those are the fields of a returned value.

Keeps: the response is the return value; Range, If-None-Match and HEAD come free; a missing key is `storage.ErrNotFound`, a 404.

## Links: `Route[In].URL(in)`

Why first: `bites.Get` returns the route, and building its path from the same Input type the handler takes is the typed form of gorilla/mux's `Route.URL`. It is how `Location` is built in crud, upload and jobs, and how the signed link names `/dl/{key}` without a second copy of the pattern.

Keeps: types are the contract: a link to a route cannot name a path field the route does not have, because it is built from that route's Input. A zero `Route` (used before registration) panics with a message saying to keep the value `bites.Get` returned.

## Realtime: `Get` returning `Events[T]` or `Socket[Recv, Send]`, fed by `realtime.Topics[T]`

Why first: one registration function for every GET keeps the API small, and the return type already says what the route is: a model writing an SSE handler writes `(bites.Events[Line], error)` and is done. A WebSocket is the same with a typed incoming message and an `OnMessage` callback, which reads like the Phoenix channel or socket.io handler a model has seen. `Topics[T]` with `Publish(ctx, key, v)` and `Subscribe(ctx, key)` is redis pub/sub with types.

Keeps: the response comes from the return value even for a socket: the handler never holds a connection, it returns what to send and what to do on a message, so shutdown, close codes (1001 at shutdown, 1007 for a bad frame naming the field, 1011 for an `OnMessage` error) and back-pressure are the framework's. A frame is validated with the same rules as a JSON body. A subscription is a `Source[T]` the framework closes when the client leaves, so nothing leaks when a handler forgets. Cost to state: a `Source` is a channel, so each open stream holds one; the framework reads it from its own poller rather than a goroutine per idle connection where it can, and the per-connection memory is a number to measure before this is adopted.

Start-up catches: a `Recv` the decoder cannot handle or with an unfit rule; a `Socket` or `Events` route registered with a method other than GET; a broker that is not a Service of the app (its readiness would never be reported).

## Services: `app.Service(s)` in dependency order, readiness from the Service

Why first: fx's `OnStart`/`OnStop` is the known lifecycle; one `Start`/`Stop` interface lets a pool, a broker and a worker be passed as they are. A Service that holds another (`pgnotify.New(db)` holds `db`) says so with `DependsOn`, so the start order is computed, written in the start-up log, and never a rule the app has to know. A Service with `Ready()` feeds `/readyz`, so pgnotify's "not listening" makes the instance unready without a closure over the app.

Start-up catches: a Service whose dependency is not a Service of the app ("pgnotify.Broker depends on pg.DB, which is not registered: add app.Service(db)"); the same Service twice.

## Postgres: `pg.NewQuery[T](sql)` checked when the DB starts, migrations as an `Options` field

Why first: sqlc's generated `:one` and `:many` functions and pgx's `RowToStructByName` are what Go developers use; `NewQuery[T]` is the same without the generator. `db.Tx(ctx, func(tx) error)` is `pgx.BeginFunc`. Migrations are an `fs.FS` in the options because "the app's schema" belongs to the DB, and `//go:embed migrations/*.sql` is the line every Go app already writes.

Keeps: a mistake in SQL or in the struct is refused before the first request: when the DB starts (before the listener) it applies the migrations, then prepares every statement built with `NewQuery` or `NewExec` and compares the result columns to `T`'s fields, so a misspelled column, a missing table (a module whose migrations were never applied) or a type that cannot scan stops the app there with the statement and its file and line. Modules built on a DB (`pgsessions`, `pglimit`, `pgjobs`, `pgcache`) add their tables to its migrations, so main has no list of sets to keep in order. jsonb columns use the `json` tags, so the stored order lines and the wire have one naming. `pg.ErrNotFound` is a 404 by itself.

`pgtest.New(t, opts)` takes the same `pg.Options` as main and gives a fresh schema, so a test does not write its own schema helper and cannot drift from main's wiring.

## Jobs: `pgjobs.NewKind[T]`, `kind.Enqueue(ctx, tx, payload)`, a Worker as a Service, `Worker.Cron`

Why first: it is River's shape (typed args, `InsertTx`, workers registered per kind), the Postgres queue Go developers know. The kind is a package variable so the web role can enqueue and the worker can handle the same value; the cron is declared on the Worker, so only code the worker role runs mentions it and nobody reads a schedule in the web role as if it ran there. The cron spec carries its zone with robfig/cron's `CRON_TZ=` prefix, the form a model already knows, and the run gets the time it was due, so a late run still reports the right day.

Keeps: the job is inserted in the order's transaction, so it exists exactly when the order does; a job runs at least once and `Job.ID` is stable across retries, which the program uses as the mail's idempotency key. The worker takes its clock from the app it serves, so a test sets one clock with `bites.WithClock`.

Start-up catches: a kind in the binary with no handler on a Worker ("kind send-confirmation has no handler: pgjobs.Handle(w, sendConfirmation, ...)"); two kinds with one name; a malformed cron spec; an unknown zone (the message suggests importing `time/tzdata`, which the program does); a missing jobs table, through the DB's statement check.

## In-process work: `app.Every(name, interval, fn)`

Why first: a named periodic function with an interval is the `@every` of robfig/cron; as a method of the app it lives and dies with the app, with no goroutine or ticker in main. It is named so its errors and its runs are logged under a name, and it is distinct from `Worker.Cron` in name and place, so "durable" and "on every instance" are never the same call with a flag.

## Cache: `cache.Remember(ctx, c, key, ttl, fn)`

Why first: Laravel's `Cache::remember` is the best-known spelling of "read through", and Go generics let it return `T` with no assertion. Errors are not cached and one caller computes a key at a time (singleflight), which an app writing it by hand gets wrong.

## Configuration: `config.Load(&cfg)` with `env` tags

Why first: caarlos0/env is the common shape; a struct with `env:"DATABASE_URL"` reads exactly the variable the platform sets, with no prefix rule. `config.Secret` keeps a URL with a password out of logs, `config.Key` reads a 32-byte key from hex and refuses a short or all-zero one, naming the variable.

## Start and shutdown: `app.Run(addr)`

Why first: gin's `r.Run(":8080")` and echo's `e.Start` are one call; graceful shutdown on SIGINT and SIGTERM is what every service needs, so it is the default and its grace is written in the start-up log rather than a closure main must copy. `app.Check()` is exposed so a test with no database (`TestTheAppStarts`) proves the app registers.

## Tests: `bitetest.New(t, app)` and a client whose answers take `t`

Why first: `httptest.NewServer` plus a client is what every Go test of an HTTP service starts from; `Expect(t, 201).JSON(t, &v)` is httpexpect's chain, with `t` passed at each call so it is right inside `t.Run`. `PostForm` with `bitetest.File` removes the hand-built multipart body; `Dial` and `Events` give a WebSocket and an SSE stream over the same in-memory connection; `Shutdown` runs the SIGTERM path so 1001 can be tested; `Problem(t).WantField(t, "query.name")` checks the 400's location in one line.

Keeps: `bitetest.New` runs Check first, so every test of an app also proves it starts; the in-memory connection runs the engine's own path.

## What this design does not catch at start-up

The statuses a handler returns through errors (declared with `Returns`, logged when undeclared); whether a handler uses its job ID as an idempotency key; whether a room key from a URL is safe for the broker beyond its rules (a key the broker refuses is a 500 naming the broker's reason, logged); and the per-connection memory of a `Source`, which is a measurement to take, not a rule.
