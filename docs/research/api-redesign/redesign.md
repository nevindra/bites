# API redesign: the issues found before v0.1.0

Taken on 2026-12-03 at commit `e0aa12a`. Seven readers went through the public surface in parallel (core handler and response, middleware and security, realtime and jobs, OpenAPI and tooling and the skeleton, the data modules, the other modules, and the cross-cutting view from an application author), each from `go doc -all`, the source in its scope, the guides and the examples. The claims marked **[checked]** were confirmed against the source afterwards; the rest are a reader's finding from the code and docs, `[code]` but not yet checked line by line. Nothing in here is decided: it is the list a redesign starts from, so none of it is lost.

**Size of the surface at this commit** (`go doc -all`, counting `func`, `type`, `var`, `const` and methods): the root package `bites` 463, `bitetest` 82, `stdhttp` and `migrate` 13, all modules with their test helpers 416, about 975 in all. The generated skeleton (`cmd/bites/templates`) and the examples' `main.go` files are about 3,200 lines the application owns.

**Ranks.** MUST: an interface or shape that becomes a breaking change once anyone depends on it, so it is settled before the tag. SHOULD: ugly syntax, a second spelling or a small trap, cheap now. NIT: naming and polish.

**Not read, or read only in part:** `examples/users` and `examples/described` (skimmed), `cmd/bites-site` (not read), the module test helpers `pgtest`, `cachetest`, `storagetest`, `jwttest`, `pgjobstest` and `httpclienttest` (read through `go doc` only), `internal/` (not public, but it leaks through the aliases of `reexport.go`), and most of the 113 ADRs (each reader read the ones of its scope). A follow-up pass covers these.

## 1. Scope, middleware and Providers

**I1 [MUST] [checked] Scope has three spellings, and the method spelling has an order trap.** `App.Use`, `App.UseEach`, `App.Provide`, `App.Policy`, `App.Public` (`app.go:726,755`, `provide.go:59`, `policy.go:71,84`), `Group.Use`, `Group.UseEach`, `Group.Provide`, `Group.Override`, `Group.Policy`, `Group.Public` (`register.go:488,495`, `provide.go:84,92`, `policy.go:92,104`), and the options `bites.Use`, `bites.Provide`, `bites.Override`, `bites.Policy`, `bites.Public` (`register.go:172`, `provide.go:42,51`, `policy.go:57,67`) do the same thing. The methods panic after the scope's first route (sealed), except `App.Use`; the options have no such rule. The skeleton mixes both (`app.Use(...)`, `app.Provide(...)`, `app.Group("/auth", bites.Public(), bites.Use(...))`). No ADR argues the second spelling, against principle 1. Proposal: options only, given at construction: `bites.New(bites.WithDefaults(bites.Public(), bites.Use(mw)))` and `app.Group("/x", opts...)`, which deletes the late-call refusals and the `sealed` bookkeeping. One reader preferred keeping the Group methods and the route options and dropping only the App duplicates; to decide.

**I2 [MUST] [checked] First-party middleware is recognised by its code pointer, so `Middleware` is closed to everyone else.** `sameCode(m, (*cors)(nil).serve)` in `openapi.go` (4 uses), `register.go` (2), `app.go`, `csrf.go`, `idempotency.go`, `concurrency.go`, `middleware.go` (2), and `AnyAuth` by `reflect.ValueOf(fn).Pointer()` (`auth.go:615-642`). That identity drives the 429 and 403 entries in the API document, the CORS-only-on-app and Idempotency-not-on-app refusals, the RequestID slab sizing and the security-scheme discovery. A user who wraps `limiter.Middleware()` in a logging closure loses the 429 from the document and the refusal, silently (principle 2). A module (jwt, otel) can never declare what it answers. Proposal: an explicit declaration that the first-party middleware uses too, `bites.Described(mw, bites.MiddlewareInfo{Statuses: []int{429}, Placement: ...})` or a `Middleware` interface with an optional `Describe()`; auth constructors return a type carrying its `SecurityScheme` so `AnyAuth` is checked by the compiler.

**I3 [SHOULD] `RequestID` and `CORS` are app configuration dressed as middleware.** RequestID must be first (its slab sizing is found by identity, and inside another middleware it silently costs an allocation); CORS is refused anywhere but the app. Idempotency and ConcurrencyLimiter order rules live in prose and a wrong order is not refused. Proposal: `bites.WithRequestID(o)` and `bites.WithCORS(o)` as app options; `Use` keeps the middleware the application orders itself.

**I4 [SHOULD] "Signed in" is a no-op Policy every app writes.** The skeleton ships `func signedIn(context.Context, bites.Request, struct{ User User }) error { return nil }` only to make the `User` Provider run. Proposal: `bites.Requires[User]()`. The duplicate `Group("/auth", Public())` and `Group("/auth", Policy(signedIn))` should be shown in `docs/guide/policies.md` as the one pattern.

**I5 [SHOULD] `Timeout(d)` is a Middleware while `MaxBody`, `BodyTimeout` and `Decompress` are route options.** Only if I1 lands, give it the option spelling.

**I6 [SHOULD] `bites.Options(...)` (bundles route options) and `App.Options[In, Out]` (an OPTIONS route) share a name.** The bundler exists because `RouteOption`'s parameter cannot be named outside the package (the same holds for `Option` and `ListenOption`). Proposal: rename the bundler, or make the option types nameable.

**I7 [SHOULD] Route-only options are accepted where they do nothing.** `MaxMessage` on a non-WebSocket route and `MaxInFlight` on a route whose Body is not an Upload are silent no-ops on a single route (`register.go:118`, `websocket.go:1236`). `Summary`, `Description`, `OperationID`, `SetsLocation` are refused on groups only at Registration. Proposal: refuse the no-op on a route; consider a `GroupOption` subset type so the rest is a compile error.

**I8 [SHOULD] A handler cannot add log attributes.** `AddLogAttrs` exists only on `Request`; a handler has `ctx`. Proposal: `bites.AddLogAttrs(ctx, attrs...)`.

**I9 [NIT] The Provider signature is long everywhere.** `func(ctx, req bites.Request, _ struct{}) (T, error)` in every user file and in `BearerAuth`'s return type. A named `type Provider[T, D any] func(...)` shortens godoc without a second spelling.

**I10 [NIT] Two ways for middleware to refuse:** `Problem(status, detail)` as a Response and `NotFound(...)` as an error.

**I11 [NIT] `Request.SetRequestID`, `SetTrace` sit on a view documented as read-only.** Move them to a writer for first-party and module middleware, or document them as such.

## 2. Store interfaces implemented by modules

**I12 [MUST] [checked] The store interfaces are positional and disagree on the clock.** `RateLimitStore.Take(ctx, key, now, burst, interval)` (`ratelimit.go:55`), `IdempotencyStore.Claim(ctx, key, fingerprint, now, inFlight)`, `Complete(ctx, key, fingerprint, answer, now, ttl)` (`idempotency.go:100,106`) take `now`; `SessionStore` reads `bites.Now(ctx)`. A cost, a tenant or a per-key policy later is a signature change breaking pgratelimit, redisratelimit, pgsession, redissession and every third-party store. Proposal: one request struct and one result, the clock from `Now(ctx)`: `Take(ctx, RateLimitTake{Key, Burst, Interval, Cost}) (RateLimitDecision, error)`.

**I13 [MUST] [checked] `IdempotencyStore.Release(ctx, key)` has no claim token: a correctness hole.** (`idempotency.go:110`) Request A claims; A's claim expires after `InFlight`; B claims the same key; A fails and releases, removing B's claim; C claims and runs beside B. The work runs twice. The fingerprint cannot be the token, since identical retries share it. This is known: `specs/idempotency/README.md` states it as going one step past ADR 0090, with `InFlight` set above the longest the route takes as the mitigation, so it is an accepted race, not an unknown bug. Proposal: `Claim` returns a `Token`, `Release(ctx, key, token)`, which closes the race instead of configuring around it; the spec gains the plant `ReleaseWithoutToken` and `Lapse.cfg` then holds `NoRunBesideARun`.

**I14 [MUST] [checked] A rate limiter has two names kept equal by hand.** `pgratelimit.Options.Name` and `redisratelimit.Options.Name` (`pgratelimit.go:83`, `redisratelimit.go:69`) must match the core's `RateLimitOptions.Name`; forget the store's and two limiters on one table share buckets, with nothing refusing it (an empty name is a name like any other). Proposal: the core mixes its limiter name into the key before `Take`; the store `Name` is deleted; two limiters with one name in an app are refused at Registration.

**I15 [SHOULD] `Idempotency` is an object with one method.** `NewIdempotency(o).Middleware()`; `bites.Idempotency(o)` returning a Middleware would match `CORS(o)`. A limiter shared by several scopes is one shared limit, said only in prose.

**I16 [NIT] Three constants for one number.** `SealKeyLen`, `SessionKeyLen`, `SignKeyLen` are all 32 (`seal.go:25`, `session.go:28`, `signed.go:22`).

## 3. Running the app

**I17 [MUST] [checked] `Run` and the `Listen*` family are positional and not extensible, and every `main` copies them.** `app.Run(ctx, 25*time.Second, func() error { return app.Listen(":8080") })` (`run.go:42`), five listener methods `Listen`, `ListenTLS`, `ListenUnix`, `Serve`, `ServeTLS` (`app.go:944,964,1006,1053,1074`), and `ListenOption` with one member, `ProxyProtocol`. The smallest app imports `context`, `log`, `os`, `os/signal`, `syscall`, `time`. Proposal: `Listen(addr, TLS(cfg), ProxyProtocol())`, `Run(ctx, bites.Listen(":8080"), bites.Grace(25*time.Second))`, and one helper for the whole `main` whose doc says it installs SIGINT and SIGTERM handling (ADR 0029 forbids installing one silently, not a helper that says so). `Serve(ln)` stays for tests.

**I18 [SHOULD] The template's app options grow a nil-check ladder.** `appOptions` has four `if x != nil { opts = append(...) }` blocks; `WithLogger(nil)`, `WithClock(nil)` behaviour is to state; `TrustedProxies` wraps a slice in a struct. `Settings`, `Deps` and `stack` repeat the same fields three times.

**I19 [SHOULD] App options and route options mirror each other under different names.** `WithRejectUnknownQueryKeys` and `RejectUnknownQueryKeys`, `WithAllowOrigins` and `AllowOrigins`, `WithLimits(Limits{MaxBody})` and `MaxBody(n)`, and the app level is two layers (`WithHealth(Health{...})`, `WithGzip(Gzip{...})`). One reader proposes `bites.New(bites.Config{...})` with functional options only for rare knobs; the largest taste change, to weigh.

## 4. Handler input

**I20 [SHOULD] `Form[T]`, `Multipart[T]` and `Raw[T]` stutter.** `in.Body.Value.Name` (`form.go:21`, `multipart.go:45`, `compile.go:897`) where JSON reads `in.Body.Name`. Proposal: sections named `Form` and `Multipart` (`in.Form.Name`), which fits the glossary rule that a section's name says where a value comes from, and removes the rule that a Form must be a Body.

**I21 [SHOULD] A rule method with a typo is silently ignored.** `func (Slug) Lenght() (int, int)` or `Item()` does nothing; a wrong signature on an exact name is refused. Proposal: refuse a method within edit distance 1 of a rule name (the "did you mean" code exists in `form.go:202`). Also say in the refusal that `Defaults` and `WireNames` need a named section type, since an inline `Query struct{}` cannot carry them.

**I22 [SHOULD] `CSV[T]` is a marker an app cannot reuse.** `type Stages bites.CSV[Stage]` loses the marker and is read from repeated keys, changing the wire format silently. Proposal: decide comma-separated reading by a rule method, as the other constraints are.

**I23 [SHOULD] `Defaults() map[string]string` is keyed by Go field name.** A typo is refused at Registration (`compile.go:635`) [checked], so it is not a hole, but the default sits far from its field and a `time.Duration` becomes text. The same method shape is in `modules/config`. ADR 0041 and 0080 rejected the alternatives (`defaults-on-route/`); one reader proposes `func (ListQuery) Defaults() ListQuery`, which ADR 0080 argues cannot tell "required" from "defaulted". Keep unless the redesign finds a typed form.

**I24 [SHOULD] Three conversion idioms:** `Some`, `NonNull`, `OptOf`, `DateOf`, `ULIDOf` against `ParseDate`, `ParseULID` against `NewX`.

**I25 [NIT] Hand-written locations.** `bites.Invalid("body.items[%d].product_id", ...)` takes a string the framework cannot check.

## 5. Responses and errors

**I26 [MUST] [checked] `HasStatus` is a closed tuple users implement.** `HTTPStatus() (status int, message string)` (`problem.go:110`). Adding headers, members or a code later breaks every implementer. An error can state its status five ways: `NotFound(msg)`, `NewError(404, msg)`, a `&StatusError{}` literal, `HasStatus`, `WithErrorMapper`. Proposal: `HTTPError() *StatusError`; drop the literal path from the guides. ADR 0049's lookup (`errors.As`, nearest wins) stays.

**I27 [SHOULD] Return types that are zero-value traps, found only at the first request.** `Redirect{}` (Status 0 is a 500), `File{}` (none of Root, FS, Open, Content set, or more than one; `Size` only with Open, `ModTime` only with Open and Content, `file.go:70`), `Bytes{}` with no ContentType, `ETag{}`, `SSE{}`, `Events{}`, `Stream{}` with a nil `Func`, a OneOf with no variant. `Stream.Status` 0 means 200 while `Redirect.Status` 0 means 500. `Redirect` forbids 303 so `SeeOther` exists: two types for one idea. Proposal: constructors that make the invalid state unrepresentable (`bites.FileFS`, `FileRoot`, `FileOpen`, `FileBytes`), `Redirect` 307, `RedirectPermanent` 308, `SeeOther` 303, `bites.ETagOf(version)`.

**I28 [SHOULD] The wrapper matrix cannot compose.** `Created` has `Location`, `Accepted` has none; `Tagged` is always 200, so a 201 with an ETag is inexpressible; every wrapper repeats `Header`, `Cookies` and three repeat `Attachment`, so a shared field touches 14 types. ADR 0013's reason (the type states the status at Registration, and an interface return costs an allocation) holds. Proposal: an `ETag` field on `OK`, `Created`, `Accepted` folding `Tagged` in; `Location` on `Accepted`.

**I29 [SHOULD] [checked] `Header` is a bare map whose `Set` and `Add` panic on nil.** (`output.go:16,19`) `out := bites.OK[T]{Body: b}; out.Header.Set(...)` panics. Proposal: methods that allocate on first use, or a struct that never panics.

**I30 [SHOULD] `SetsLocation()` repeats what `Created[T]` says.** A `Created` with an empty Location on such a route is a logged 500. Proposal: infer it when the output is exactly `Created[T]`. The skeleton builds the URL by concatenation (`"/notes/" + strconv.FormatInt(...)`) though `Route[In].URL` exists for it (ADR 0107).

**I31 [SHOULD] `StatusError` constructors are an arbitrary subset.** Present: 400, 401, 403, 404, 409, 410, 412, 422, 428, 429, 503; missing 405, 408, 413, 415, 500, 501, 502, 504 (the shop example uses `NewError(http.StatusBadGateway, ...)`). Complete the family or keep a small one and point at `NewError`. `StatusError.With(name, any)` writes members the document cannot see; `WithMembers[T]` is a free function while other generics are methods.

**I32 [SHOULD] The error-to-status rule differs between modules.** `storage` and `pg` errors carry a status; `password.ErrTooLong` and `ErrEmpty` do not (a 500); `jwt` wraps `bites.ErrInvalidCredentials`; `pgjobs.ErrNotFound` is a plain `errors.New`; `httpclient` and `config` have their own `*Error`. State one rule: a module error that blames the client carries a status.

**I33 [NIT] `OneOf2..4` are capped at four, and the letters say nothing.** ADR 0013 weighed it against allocations honestly; past four the user falls back to an interface plus `Returns[T]()`, a second mechanism.

**I34 [NIT] `Response.Header(name)` returns the first value only**, awkward for `Set-Cookie`.

**I35 [NIT] `bites.Cookie` and `bites.Header` (output types) share names with the `Cookie` and `Header` sections.**

## 6. Streaming and realtime

**I36 [MUST] [checked] Brokers are not Services.** `pgnotify.Broker` and `natsbroker.Broker` have `Run` and `Close` only (`pgnotify.go:299,432`, `natsbroker.go:371,566`). The docs teach `go broker.Run(ctx)` (its error dropped), `OnState: func(l bool) { app.SetReady(l) }` (a circular capture of `app`) and `defer` ordering by hand (`examples/chat/main.go:53`, `docs/guide/websockets.md:274`). ADR 0081 says the broker becomes a Service once ADR 0079 is built; 0079 is built. Proposal: `broker.Service() bites.Service` that runs, stops after the app drains and sets readiness; core sentinels `bites.ErrBrokerClosed`, `bites.ErrBrokerDown`.

**I37 [MUST] [checked] `Topic.Resolve` and `Topics.Resolve` are post-construction mutators.** (`broker.go:250`, `topics.go:302`) A message delivered before the call goes out unresolved (a reference id can leak to clients); a second call or a zero Topic panics. Proposal: `TopicOptions{Resolve: fn}`, `TopicsOptions{Resolve: fn}`.

**I38 [MUST] The `Broker` interface has no stated way to grow.** `Subscribe(name, deliver func([]byte), gap func()) (stop func())` never fails and takes no ctx, so a revoked credential can only be logged; no ack, replay position, key or headers. Proposal: state in the `Broker` doc and ADR 0081 that capabilities are optional interfaces found by assertion; define `interface{ Listening() bool }` now; decide whether `Subscribe` may report a fatal error (`fail func(error)` beside `gap`).

**I39 [SHOULD] `Topic` and `Topics` are one type twice, each with two modes.** `Len`, `Listen`, `Publish`, `PublishLocal`, `Resolve`, `Subscribe`, `SubscribeUnless`, `Unsubscribe` are repeated; the rule "a name the code knows is Topic, a name from data is Topics" is about how a name was made. A zero Topic is process-local and `NewTopic` is brokered, and some methods panic on the wrong one. `SocketOwners` repeats the pattern. Proposal: one family (`topics.Key("lobby")`), and a documented `bites.LocalBroker` instead of the zero-value mode.

**I40 [SHOULD] An SSE route has no fan-out.** A Topic takes only `*Socket`; SSE can only `Topic.Listen(fn)`, with no per-client queue, slow-client close or frame-once sharing. Either subscribe an `EventSender[T]` under the same rules, or state in ADR 0030 that broadcast goes to WebSocket.

**I41 [SHOULD] `SSE` (string events) and `Events[T]` are two spellings.** ADR 0030 covers it; keep only `Events[T]`.

**I42 [SHOULD] `EventSender.Send(name, v)` forces `Send("", v)` in the common case.** (`stream.go:250`) `EventWriter.Send(ev Event)` and `SendEvent(ev, v)` have other shapes. Proposal: `Send(v)` and `SendEvent(ev, v)`. Rename the field `Func` on `Stream`, `SSE`, `Events`.

**I43 [SHOULD] `Inbox` is a bag of closures that all capture the socket.** `Inbox[Msg]{OnMessage, OnMalformed, OnClose}`; state lives in captured variables; `Msg` is inferred from the return type only, so a send-only handler needs `struct{}`. Deliberate (ADR 0035, 0036). Proposal: pass the socket to the callbacks, `OnMessage func(ctx, s *Socket[Out], msg Msg) error`.

**I44 [NIT] `WebSocket`, `Static` and `OpenAPI` return nothing**, while route methods return `Route[In]`, so a WebSocket's URL cannot be built from its types.

**I45 [NIT] Close statuses are bare `uint16`.** No named values for 1008, 1011, 1012, 1013, which the framework itself uses.

## 7. Background work

**I46 [MUST] `JobLock` is an exported interface with only an in-memory implementation, and its name is wrong.** (`joblock.go`, `CronOptions.Lock`, ADR 0092) In one process it does nothing; the only multi-instance schedule that works is `pgjobs.Kind.Cron`, so `bites.Cron` with `Lock` is a second way with no usable store. Its doc says "a claim is not a lease" and "nothing releases it", beside `cache.Lock` (a real lock), pgjobs leases and `ConcurrencyKey`: four lock-like ideas under three words. `bites.Every` has no `Lock`, so the skeleton's sweeps run on every instance. Proposal: remove `JobLock`, `CronOptions.Lock`, `MemoryJobLock` from v0.1.0 and add them with the first real store, or rename (`OccurrenceClaim`) and ship a Postgres one in pgjobs.

**I47 [SHOULD] [checked] `pgjobs.Options.Notify` takes the concrete `*pgnotify.Broker`.** (`pgjobs.go:158`) natsbroker or a Redis broker cannot wake workers, and it pins pgjobs to pgnotify, forcing a pgjobs tag on any breaking pgnotify change. Proposal: a two-method interface (`PublishTx`, `Subscribe`) in pgjobs.

**I48 [SHOULD] `Kind.Every` and `Kind.Cron` repeat the name.** `sweep := pgjobs.Register(jobs, "sweep-sessions", f); sweep.Every("sweep-sessions", 15*time.Minute, Sweep{})`: a typo makes a new schedule. Proposal: derive the schedule name; take one only for a second schedule. `bites.Cron` (volatile) and `Kind.Cron` (durable) share a name but not semantics.

**I49 [SHOULD] `bites.Cron(name, spec, loc, fn, opts...)` has a positional `loc`.** (`cron.go:92`) Required and refusing nil is good; the position is not.

**I50 [SHOULD] `pgjobs.ID` is a custom `[16]byte`** beside the core's UUID, `NewID(ctx)` and `ULID` (ADR 0109): three identifier types.

**I51 [NIT] `pgjobs.Register(client, ...)` is a package function** where generic methods exist (`jobs.Register(...)` would read like `app.Get(...)`).

**I52 [NIT] Queue names are strings in three places**; `EnqueueOptions.Queue` is checked only at run time, inside the caller's transaction.

**I53 [NIT] `ConcurrencyLimiter` (in-flight requests) and pgjobs `ConcurrencyKey`, `MaxRunningPerKey` (jobs per key) share a word for different things.**

## 8. Configuration style across the whole surface

**I54 [MUST] Four configuration styles.** A required options struct (`CORS(o)`, `CSRF(o)`, `NewSessions(o)`, `NewRateLimiter(o)`); a variadic options struct refused when more than one is given (`RequestID(opts...)`, `SecurityHeaders`, `AccessLog`, `NewMetrics`, `BearerAuth(verify, opts...)`, `APIKeyAuth`, `Cron`, `Every`, `pgjobs.Register`, `Kind.Enqueue`, `Kind.Cron`); functional options (`New`, routes); positional values (`Timeout(d)`, `NewSealer(purpose, keys...)`, `NewSigner(keys...)` against `SessionOptions.Keys [][]byte`). The variadic form turns a compile error into a run-time panic. Proposal: one rule, decided once.

**I55 [MUST] Naming of the options types drifts.** `Config` in jwt, otel and docsui; `Options` in httpclient, pg, pgnotify; `LocalOptions`, `S3Options`, `MemoryOptions`, `JWKSOptions`; in the core `*Options` (`CORSOptions`, `SessionOptions`) beside bare nouns (`Compression`, `TrustedProxies`, `Health`, `TraceContext`, `WebSocketCompression`). Constructors fail differently: `storage.NewLocal(dir, o) (*Local, error)` returns an error, `NewS3(o) *S3` panics and needs `Check`; `jwt.JWKS(rawURL, o)` takes a positional string. Proposal: `Options` everywhere, the required identifier inside the struct, one failure mode (panic with the caller's line, per ADR 0007).

**I56 [SHOULD] Constructor names:** `New` against `NewX` against a bare name against `Open` against `Load` (`pg.Open` does not connect; `bites.NewRateLimiter` against `bites.CORS`; `GzipEncoder()`). Proposal: `New` in a module named for its one type, `NewX` in the root, `Open` only if it connects.

**I57 [SHOULD] Lifecycle has three shapes.** `Service()` (pgjobs, pgsession, pgratelimit, pgcache, pg), `Run` and `Close` (brokers), `Close` only (`storage.Local`), `CloseIdleConnections` (httpclient), nothing (`S3`, `Memory`). Proposal: anything with a lifetime is a `Service`.

**I58 [SHOULD] Plug-in points are not stated in one place.** Provider, Observer, Middleware, `Service`, a method on App, a function taking `*App` (`docsui.Mount` is the only one). State the shapes once in the docs.

**I59 [SHOULD] Two clock mechanisms.** A `Clock bites.Clock` field in httpclient, jwt, pgjobs, storage against `bites.Now(ctx)` in cache and the redis stores. Prefer `Now(ctx)` where a context exists.

**I60 [SHOULD] Logger naming.** `AccessLogOptions.Logger` against `Log` in 14 other options structs, `WithLogger`, `config.Logger(l)`.

**I61 [NIT] Same name, different meaning.** `bites.Problem` (a Response) and `config.Problem` (a type); `bites.Observer` (interface), `pg.Observer` (func), `pgjobs.Observer` (interface); `bites.File`, `storage.File`, `config.File`; `pg.Items[T]` and the `Items()` constraint method; `Store` for `SessionStore`, `cache.Store`, `storage.Store`; `NamingPolicy` beside `Policy`.

**I62 [NIT] Context getters:** `Logger(ctx)`, `Now(ctx)`, `Cause(ctx)` beside `RequestIDFrom(ctx)`, `TraceFrom(ctx)`.

**I63 [NIT] Negative booleans** (`NotSecure`, `NoHSTS`, `NoPermissionsPolicy`, `NoBacklog`) are zero-value-safe and fine, except `NoBacklog`, which exists only because a zero `Backlog` means "equal to Limit" (a refusal triangle with `MaxWait`).

**I64 [NIT] Generic top-level names** `Lax`, `Strict`, `NoSameSite`, `Info`, `Server`, `Health`, `Event`, `Static`, `Part`, `Text`, `Bytes`, `Raw` (a gRPC `Server` would clash with the OpenAPI `Server`). Integer widths in `Limits`: `MaxBody int64`, `MaxMessage` and `MaxFormBytes` int.

**I65 [NIT] Refusal prefixes differ** (`app: Use: ...`, `WithLimits: ...`, `group "/x": ...`, `GET /users/{id}: ...`), and `registered at` uses `filepath.Base` (`refusal.go:46`), so two `routes.go` in different packages look the same.

## 9. Package shape and exported mutable state

**I66 [MUST] The root package has 284 top-level identifiers (463 with methods).** Clusters a minority of apps use: idempotency (10 names), rate and concurrency limits (7), realtime (`Topic`, `Topics`, `SocketOwners`, `Broker`, `Socket`, `Inbox`, `CloseInfo`, `CloseCause`, 8 `CauseX`, `CloseError`, two errors), sessions and sealing, tracing (7), compression (7). Every exported interface there (`Broker`, `SessionStore`, `RateLimitStore`, `IdempotencyStore`, `JobLock`) is a promise that cannot gain a method. Splitting costs imports, reference headings, `docs_test.go` and the skeleton; it is now or never. Smaller trims: one `KeyLen`; `MetricsContentType`, `BuiltinOpenAPI`, `DefaultCSP`, `DefaultPermissionsPolicy` if nothing outside needs them.

**I67 [SHOULD] [checked] Aliases to `internal/` hide methods from `go doc` and pkg.go.dev.** `Opt`, `Null`, `CSV`, `Date`, `ULID`, `RawJSON`, `NonEmpty`, `StreamWriter`, `Clock`, `CloseInfo`, `CloseCause` (`reexport.go`, `websocket.go`, `stream.go`); `go doc . Opt.Get` reports no method. The method tables in doc comments are hand-copied (`alias_doc_test.go` guards part of it). Proposal: real types in the root, or a public subpackage. `Opt.Set` is public "for modules/config", which could import `internal/` under the same path prefix.

**I68 [SHOULD] [checked] `bitetest.Clock` embeds an internal type.** `type Clock struct{ *clock.Fake }` (`bitetest/bitetest.go:42`): `Advance` is invisible to an agent. Declare the methods on `Clock`.

**I69 [SHOULD] Exported mutable globals against ADR 0026.** `var SniffedTypes = sniff.Types` (`multipart.go:407`, "do not change the slice"), `var stdhttp.Methods` (`stdhttp/stdhttp.go:56`). Make them functions returning a copy.

**I70 [SHOULD] `WithGzip(Gzip{MinSize})` is a second spelling of `WithCompression(Compression{MinSize})`.** [checked] (`app.go:375`, `compress.go:49`) Delete `WithGzip` and `Gzip`.

## 10. Security helpers

**I71 [SHOULD] `Sealer.Seal(v, expires)` takes no ctx while `Open(ctx, text)` does.** It cannot use the app clock (`seal.go:189,239`), so a test Clock does not reach it.

**I72 [SHOULD] `Signer.Sign(method, path, query, expires)` is a second, untyped way to sign** beside `SignURL(route, fill, ...)` (ADR 0107). Unexport or document its case.

**I73 [SHOULD] Session and auth are coupled by a string.** The skeleton repeats `__Host-session` in `SecurityScheme{Type: "apiKey", In: "cookie", Name: ...}` and `SessionOptions{Cookie: ...}`. Proposal: `sessions.Scheme()`.

**I74 [SHOULD] `SecurityScheme` and the security-header options are stringly typed.** `Type`, `In`, `Scheme` (`auth.go:346`), `ReferrerPolicy`, `CrossOrigin*Policy`. OAuth 2 flows and scopes cannot be stated; the TS client has a `query` mode `In` cannot express. Proposal: typed constructors (`bites.APIKeyHeader`, `APIKeyCookie`, `HTTPBearer`) with room for OAuth 2.

**I75 [SHOULD] `ServeMetrics(path, m)` does not check that `m` was given to `WithObserver`.** A forgotten `WithObserver` serves a valid empty page.

**I76 [NIT] Saving a session returns `(Cookie, error)` the handler must add to its answer.** Forgetting it is silent (ADR 0009 forbids a writer). A guide note or a helper.

## 11. OpenAPI, tooling and the skeleton

**I77 [MUST] The skeleton puts framework logic in code the application owns.** `cli.go.tmpl` (397 lines, the command table and role machinery), `check.go.tmpl` (253, the readiness rules, hardwired to auth's `deliverReset`), `main_test.go.tmpl` (249, the Postgres test harness), `auth.go.tmpl` (442). ADR 0104 says it does not change when bites is upgraded, so a new role, check rule, command or security fix reaches existing apps only as a manual diff; nothing records which template wrote a file. Proposal: the dispatcher, roles and checks in a module; the skeleton keeps a thin table; a version marker in generated files and `bites new -diff`.

**I78 [MUST] There is no migrate command.** Migrations run at the start of every role (`cli.go.tmpl:6`), but ADR 0098 says a long migration runs before the deploy. N instances wait on one advisory lock and a liveness probe can kill one mid-migration; the app's database role needs DDL rights. Proposal: a built-in `migrate` command and a `MigrateOnStart=false` setting (ADR 0113 rejected it as a second way; the gap outweighs that).

**I79 [MUST] The TypeScript client's result shape changes with an additive server change.** `_send` returns `op.multi ? { status, body } : answer` (`cmd/bites/ts_runtime.go`): a method returning `User` returns `{status, body}` the day the handler becomes a `OneOf2`. No `AbortSignal`, per-call headers or response headers (`ETag`, `Location`, `X-Total-Count` are in the document but unreachable). Proposal: a stable return and a `CallOptions { signal?, headers? }` argument.

**I80 [MUST] `docsui` ships CDN versions its own comment says were never fetched** (`modules/docsui/docsui.go:42`), and `Config.SpecURL` repeats the path given to `app.OpenAPI(path)`. Proposal: pin versions with SRI hashes checked by a probe; read the path from the app.

**I81 [SHOULD] OpenAPI customisation has several spellings and no escape hatch.** Field prose from `Descriptions() map[string]string` or from `bites-doc`; operation prose from `Summary`, `Description`, `Tag`; examples only from `Example() T`; `DeprecatedFields() []string`. Missing: tag descriptions, `Info.Contact`, `License`, `TermsOfService`, `externalDocs`, per-response examples, `x-` extensions. Proposal: add the `Info` fields (additive), name one canonical prose spelling, consider one extension hook.

**I82 [SHOULD] `bites-doc` flattens prose and cannot describe an anonymous section.** It keeps Go style's leading field name ("Page counts from 1."), flattens lists, does not map `// Deprecated:`; `Path struct{ ID int64 }` (the idiom of every guide) cannot be described (ADR 0072); the skeleton never runs it.

**I83 [SHOULD] CLI naming is inconsistent.** `bites new`, `bites ts`, `bites mcp` are subcommands but `bites-doc` and `bites-site` are binaries; `bites ts -o` has no `-dir`, `bites mcp -dir` does, `bites new` takes the directory positionally; `bites ts` has no `-check`. Proposal: `bites doc [-check] [dir]`, `bites ts [-check] [-dir d] [-o file]`. `bites new -local path` is a contributor flag in the user usage.

**I84 [SHOULD] Default operation ids read badly in the TS client.** `postNotes`, `getNotesById`, `putNotesById`; the skeleton sets none. Set `OperationID` in the skeleton or improve the default.

**I85 [SHOULD] `bitetest` ergonomics.** Three things named `JSON` (`Request.JSON` field, `Response.JSON(v) error`, `JSON[T](tb, r) T`); `Response.Header` lower-cased on read and `Request.Header` sent as written, both plain maps; no status assertion, so the skeleton has about 25 `if r.Status != 201 { t.Fatalf(...) }` and a private `do(method, target, body)` helper; `Server.Dial`, `Read(c, head)`, `WaitEnded` beside `Do`; the WebSocket client mixes `Read`, `ReadData`, `ReadText`, `ReadJSON`, `ReadClose`, `ReadPing` with `ExpectClose`, `ExpectEOF`, and `Quiet` and `Pending` are one wait under two names; `bitetest.Kind`, `Message`, `Event` are generic (and `Kind` clashes with `pgjobs.Kind`); `Message.JSON(v any)` is untyped where `ReadAs[T]` would cost nothing.

**I86 [SHOULD] `stdhttp.Mount`, `MountGroup`, `MountMethods` are three names for one operation.** One `Mount(r, pattern, h, opts...)` with a `Methods(...)` option.

**I87 [SHOULD] MCP tools.** `routes` and `route` differ by a letter, `docs_search` and `docs_read` use underscores, parameters mix `operationId` and `heading`; every call runs `go run .` (a compile, 5-minute timeout), and `schema` and `check` need a live database.

**I88 [SHOULD] Migration version collisions surface at app start.** Two branches adding `0002_a.sql` and `0002_b.sql` merge cleanly and panic at start. The skeleton's own test should build the Set; consider a `bites new migration <name>` helper. `migrate.FS` panics while `Set.Check` returns an error: say which a caller uses.

**I89 [NIT]** Application commands get no settings flags while roles do. The conformance suites are exported `Test*` functions in non-test packages (`bitetest.TestBroker`, `cachetest.TestStore`); `StoreSuite` or `CheckBroker` would not read as test entry points. `Info.Version` is hard-coded `"0.1.0"` in `app.go.tmpl:95`. `Undocumented()` and `SetsLocation()` read differently; `Returns[T]` is OpenAPI-only. `bites.Opt[ []netip.Prefix]` in `main.go.tmpl` has a stray space. The examples configure themselves three ways.

## 12. Data modules

**I90 [MUST] The pg-backed stores take `*pgxpool.Pool`, and there are five database interfaces.** `pgcache.go:65`, `pgsession.go:66`, `pgratelimit.go:73` take `Pool`; `pg.DB`, `pgmigrate.DB`, `pgsession.Querier`, `pgjobs.Querier`, `pgnotify.Execer` each declare a slice of pgx. `pgtest.Begin` and `pg.Observe` cannot reach the stores. Proposal: one field `DB` of one small interface across the pg modules; a pool and a `pg.DB` both satisfy it.

**I91 [MUST] Two ways to carry a transaction.** `pg.Tx(ctx, db, opts, func(tx DB) error)` passes it explicitly (ADR 0099); `pgsession.WithTx(ctx, q)` (`pgsession.go:195`) hides it in the context, and forgetting it revokes sessions outside the transaction silently. pgcache and pgratelimit have no transaction story. Proposal: a store bound to a DB as a value (`sessions.On(tx)`).

**I92 [MUST] `Sorted*` take positional strings.** `pg.NewSortedFeed[User, UserSort](sql, "id", "name", "created_at")` (`pg/sort.go:111,146`): the first string is the unique tiebreaker, nothing says so. The `Values()` method makes the sort type refer back to the package variable, and `S` is spelled twice. Proposal: `pg.SortBy{Unique: "id", Columns: ...}`, and a self-describing sort type.

**I93 [SHOULD] Page types.** `pg.Items[T]{Items, Next}` (`page.go:99`) stutters; `pg.Counted[T]{Items, Total, Offset}` (`:244`) does not say page. Proposal: `pg.FeedPage[T]`, `pg.OffsetPage[T]`, keeping the JSON members.

**I94 [SHOULD] A pg store's Service has a fixed name.** `bites.Every("pgratelimit", ...)` (`pgratelimit.go:282`), `pgcache.go:310`, `pgsession.go:313`: two stores of one kind clash at run time on a duplicate name. `pg.Service` is `pg/<database>`. Proposal: name by table (`pgcache/<table>`).

**I95 [SHOULD] Swapping pgX for redisX is not one line.** `Prefix` sits on `cache.Options` for caches but on the store for sessions and rate limits; `Table` and `Prefix` are one idea under two names; only the pg ones have `Migrations()` and `Service()`. Proposal: a table in each guide, or optional interfaces so `main` wires any store the same way.

**I96 [SHOULD] Store wiring is three lines per store.** `x := pgsession.New(...)`, `sets = append(sets, x.Migrations())`, `services = append(services, x.Service())`; a forgotten one is silent until a table is missing or a sweep never runs. Proposal: `pgmigrate.Run` takes anything with `Migrations()`; `app.Service` takes anything with `Service()`.

**I97 [SHOULD] `cache.Store` is narrow for a second-generation backend.** No `Touch`, batch read or lease extension; `Lock` has `Release` and `Token` but no `Extend`, though the docs call the TTL a lease. Adding a method later breaks every third-party Store. Proposal: `ExtendIf(key, value, ttl)` and `Lock.Extend`, or record the refusal in ADR 0105.

**I98 [SHOULD] `Remember` is single-flight per process only.** Cross-instance needs a hand-written Lock around it. Proposal: `cache.Exclusive(wait)` as a `RememberOption` (additive).

**I99 [SHOULD] `cache.Get`, `Set`, `Remember[T](ctx, c, key, ...)` are functions where the core uses generic methods.** Proposal: `c.Remember[T](ctx, key, ttl, fn)`.

**I100 [SHOULD] `Table[T].Update` overwrites every column, and there is no Delete or Upsert.** A read-modify-write without `FOR UPDATE` loses a concurrent change quietly; the guide's own example does it. Say it loudly; add `Table.Delete`.

**I101 [NIT]** pgx types leak through `pg.DB` and `Open` (`pgx.Tx`, `pgconn.CommandTag`, `*pgxpool.Pool`): keep it (ADR 0099), but say in the ADR that a fake is out of scope, and that pgx v6 means a major bump of every pg module. `pgcache.go:68` doc mentions Prefixes it does not have. `docs/guide/migrations.md` misses `pgcache.Store.Migrations`. `DefaultTable`, `DefaultSweepEvery`, `SweepGrace` are exported in three modules each. `pgsession.Save` takes an absolute `expires` while `cache.Set` takes a `ttl`. `cache.Memory.Stats()` is not on `Store`.

## 13. Other modules

**I102 [MUST] [checked] `storage.Store.Put(ctx, key, r, size)` has no options.** (`storage/storage.go:79`) Content type is never stored (it comes from the key's extension), `Object` has no `ContentType`, and there is no Cache-Control, metadata, checksum or create-only; the size is a sentinel `-1`. A third-party disk (GCS, Azure) breaks on the first change. Proposal: `Put(ctx, key, r, PutOptions{Size, ContentType, CacheControl, Metadata, IfNoneMatch})`, `Object.ContentType`, new capabilities as optional interfaces like `Presigner`. Decide whether `Copy` and `List` stay mandatory.

**I103 [SHOULD] [checked] `config.Secret` is `type Secret string`.** (`modules/config/secret.go:18`) `string(s)` bypasses the redaction its doc says only `Reveal` allows. It lives in config, so `storage` (`S3Options.AccessKey`, `SecretKey`, `SessionToken string`), `jwt` (`HS256(id, []byte)`) and `pg` take bare strings, and a `%+v` of `S3Options` leaks a key. Every generated app hand-writes `key()` to decode a hex secret (`cli.go.tmpl:248`). Proposal: a struct with an unexported field, defined as `bites.Secret` with `config.Secret` an alias; a hex key type in config.

**I104 [SHOULD] S3 and JWKS take a concrete `*http.Client`.** (`storage/s3.go:54`, `jwt/jwks.go:23`) Three modules build their own clients; `storage.Error.Sent` duplicates `httpclient.Error.Sent`. Proposal: an `interface{ Do(*http.Request) (*http.Response, error) }` field, so `*httpclient.Client` fits.

**I105 [SHOULD] S3 takes only static credentials.** Instance roles, IRSA and web identity are refused (`s3.go:46`). Proposal: a credentials provider with a `StaticCredentials` helper; decide now whether the three string fields stay.

**I106 [SHOULD] httpclient has no typed response.** Every call is about 14 lines (build, `Do`, `defer Close`, status, decode), and a non-2xx from a bites service cannot be read as problem+json. Proposal: `httpclient.JSON[Out](ctx, c, req) (Out, error)` with a `*StatusError{Status, Problem}`, beside `Do` (revise ADR 0097's "no JSON helpers"). The guide teaches a package-level `var charges = httpclient.New(...)`, against ADR 0026. `Idempotent(ctx, bool)` is a hidden context channel.

**I107 [SHOULD] `config.Option` is a grab bag.** Origins (`File`, `Env`, `Flags`), a filesystem (`SecretFiles`) and a logger share one type; a later `File` beats an earlier one though order "does not matter"; `EnvFile` borrows `Env`'s prefix (`Env("APP", nil)` exists only to carry it); `File`, `OptionalFile`, `EnvFile`, `OptionalEnvFile` are four for two ideas. Proposal: a prefix at `Load` level and one `Optional(opt)` wrapper.

**I108 [SHOULD] The `otel` package name collides with `go.opentelemetry.io/otel`.** Any app that sets up the SDK needs an alias. Rename (`otelbites`), keep the path. `otel.Config` has one field and no way to skip noisy routes; there are no OTel metrics.

**I109 [SHOULD] Claims-to-policy glue is hand-written per app.** `strings.Fields(d.Caller.Scope)` (`examples/shop/catalog/app.go:185`); `scope`, `scp` and Keycloak roles differ. `jwt.Audience` and `Issuer` are single strings. Proposal: a scopes helper, `Audiences []string`, `Issuers []string`. Decide whether issuing is out of scope before `jwt.Key` (a verification key) needs a private-key sibling.

**I110 [SHOULD] password has no legacy-hash path.** bcrypt, scrypt and argon2i are refused, so imported users cannot be verified and upgraded with `Rehash`; parameters and the concurrency bound of 4 cannot be tuned. Additive (`Hasher` zero value is usable); write the extension point into the ADR.

**I111 [NIT]** `password.Hasher.CheckNone` is cryptic (`CheckDecoy`). `brotli.Level`, `zstd.Window` are exported constants acting as documentation. `storage.File(ctx, store, key)` reads like a type. Six storage constants exported where two are needed (`Unknown`, `MaxExpires`). `storage.Memory` is in the main package while other doubles are in `*test` packages. `jwttest` signs HS256 only. `config.Problem.Key` means three things. `storage.ListOptions` has no delimiter and no batch delete.

## 14. Releasing

**I112 [MUST] Module versioning is a two-push ritual.** All 19 `modules/*/go.mod` (password excepted) plus `examples/*` and `bench` carry `require core v0.0.0-<date>-<hash>` and `replace ... => ../..`; a module change needing a newer core is two pushes (ADR 0070). Proposal: a committed `go.work`, `require` lines at the lowest core each module needs, and a release script tagging in dependency order: core; `cache`, `pgnotify`; `pgcache`, `rediscache`, `pgjobs`; the rest. The edges are three (`pgjobs` to `pgnotify`, `pgcache` and `rediscache` to `cache`), and I47 removes one.

## Checked and found good (keep)

The handler `func(ctx, In) (Out, error)` and the generic route methods with `Route[In].URL` (ADR 0107). Sections, `Opt`, `Null`, presence as a type (ADR 0041). Method-based constraints over tags (ADR 0021) and the foreign-tag refusals. Safe `Cookie` zero values. `RegistrationError` with its location. Policy default-deny, AND-only, `Public` never opening inside a Policy (ADR 0102). Providers filled by type with missing and cyclic ones refused (ADR 0023). `Next` as a value and an 80-byte `Response`. Fail-closed idempotency with states from `iota + 1`. Sealer purposes, rotation, and 403 against 410. CSRF from Origin and Sec-Fetch-Site first. `TrustedProxies` opt-in with `/0` refused. `OwnerSessionStore` and `SocketObserver` as optional-interface extensions. `Socket[Out]` never reused, `Send` never blocking, limits on by default. `pgjobs.Kind[T]` with `Enqueue` in the caller's transaction and a two-method `Querier`. Cron requiring a location. `Service` ordering. ADR 0112 (no event bus). pg's declared statements, errors carrying a status, `pg.Tx` savepoints, `pgtest.Begin`. jwt (the key fixes the algorithm), password (one algorithm, PHC, `Rehash`), httpclient's `Sent` rule and no followed redirect, `config.Load` being pure, storage keys validated before any disk and `Local` confined by `os.Root`. `bitetest.Document` failing on a missing golden file; `ActingAs` refusing outside a test binary. `migrate` forward-only with checksums and a spec.
