# bites: source inventory

- **bites**: `/root/development/bites`, commit `2a01506375c175326bbfb1eb5738d7ce342f9aa7` ("bites: the readable API's D items closed except the study's rerun, and Important is empty"), branch `master`, no tag yet (roadmap, "The first tag").
- **Date read**: 2026-12-05. Read only (grep, sed, cat); nothing built or run, no test run.
- **Sources read**: `CLAUDE.md`, `docs/README.md`, `docs/roadmap.md` (all of it), `GLOSSARY.md` (the _Avoid_ lines), the surface goldens `testdata/surface/*.txt` (core, `bitetest`, `idempotency`, `limit`, `migrate`, `realtime`, `stdhttp` and every module), `docs/reference/*.md` (headings and the pages cited), `docs/guide/first-party-middleware.md`, `docs/guide/routing.md`, `docs/guide/middleware.md`, the core's `*.go` doc comments, `cmd/bites`, `cmd/bites-doc`, `specs/README.md`, and the ADRs cited.
- **Layout**: the core is the root package `github.com/nevindra/bites` plus `bitetest`, `idempotency`, `limit`, `migrate`, `realtime`, `stdhttp` (standard library only, never `net/http` except `stdhttp`, ADR 0006, ADR 0019). Each of the 26 folders under `modules/` is a Go module of its own (ADR 0070). Tools are under `cmd/` (`bites`, `bites-doc`, `bites-site`, `release`).


> **Koreksi (2026-12-05, setelah verifikasi; dipakai `matrix.md`):** baris pprof, expvar, fgprof, listing direktori, JSON-RPC dan reverse proxy di bawah tidak menyebut bahwa `stdhttp.Handle` sudah memasang `http.Handler` apa pun di belakang policy hari ini (jalur lambat). Begitu juga HTTP/2 dan `autocert` lewat `stdhttp.Handler`. Route ganda ditolak oleh `app.Check()` (`register.go:570`), bukan panic di pemanggilan. `request_id` ada di problem+json hanya kalau `RequestID()` dipasang (`problem.go:294`).

## Legend

- **Status** is one of: `core` (root package or a core subpackage); `module <name>` (under `modules/`); `roadmap #N` (the numbered item of `docs/roadmap.md`, with its trigger quoted briefly); `not-goal (ADR NNNN)` (the "Not goals" of the roadmap, or an ADR's "What was rejected"); `missing, not on roadmap`.
- **Three deviations from that list**, flagged where used: the circuit breaker (and the outbound client's metric and span) sits in the roadmap's unnumbered section "Reopened, not placed" (`docs/roadmap.md:100`), written `roadmap (unnumbered, roadmap.md:100)`; compile-time refusals through code generation sit under "The definition of finished" (`docs/roadmap.md:82`), written `roadmap (definition of finished, unnumbered)`; and "Sending mail" is a Not goal decided by the maintainer with no ADR (`docs/roadmap.md:92`), written `not-goal (roadmap.md:92, no ADR)`.
- **Triggers**: Fairly important items (2 to 14) each have a written trigger, quoted in the section rows; the Nice to have items 17 to 27 have none written beyond "when an application shows the need" (`docs/roadmap.md:57`). The checklist rows cite the roadmap line, and the trigger is in the section row.
- **A row that spans two statuses is split** into one row per status.
- **Roadmap numbering starts at 2** in the current file (item 1 was built and removed). Item 5 (`Idempotency-Key` shared by several instances) is stale: `modules/pgidempotency` and `modules/redisidempotency` are in the surface goldens, so this inventory marks that feature `module`. Where the roadmap and the surface disagree, the surface wins.
- **Refusals**: "Refused:" in the defaults column names what Registration (`app.Check()`, `router.go:394`) or the constructor refuses, or what does not compile (`testdata/compilefail/*`). Every refusal message has a row in a `refusal_*_test.go` table (11 files).
- **File:line** are from `grep -n` at the commit above. "ref" is the reference page under `docs/reference/`.

## Exported-symbol counts

From the surface goldens (`testdata/surface/*.txt`, one line per exported const, var, type, func, method, field and embed; held by `TestTheExportedSurfaceOfEveryPackageMatchesItsGoldenFile`, `surface_test.go:38`):

| package | lines |
|---|---|
| root `bites` | 715 |
| `bitetest` | 145 |
| `idempotency` | 47 |
| `limit` | 48 |
| `realtime` | 47 |
| `migrate` | 12 |
| `stdhttp` | 3 |
| all 32 module goldens together (`modules-*.txt`) | 909 |
| total | 1,926 (`wc -l testdata/surface/*.txt`) |

## 1. Routing

| feature | bites name(s) | where | defaults / limits on by default | status |
|---|---|---|---|---|
| Route registration by method | `Router.Get`, `Post`, `Put`, `Patch`, `Delete`, `Head`, `Options`, `Handle(method, ...)` (any method token, e.g. `PURGE`) | `router.go:219-256`; ref `app.md#routerget` | each returns a typed `Route[In]`. **Refused:** an empty method panics; a route whose method has no handler error return does not compile (`testdata/compilefail/handler-without-error`) | core |
| A Router comes only from a policy statement | `App.Public()`, `App.Require(p, more...)`, `Router.Require` | `router.go:46`, `:55`, `:64`; ref `policies.md#apppublic` | **does not compile**: `app.Get(...)` (no route methods on `App`, `testdata/compilefail/route-on-app`) and `app.Require()` with no policy (`testdata/compilefail/require-no-policy`) (ADR 0102). A Router made from another keeps its policies and can only be closed further | core |
| Pattern syntax | `http.ServeMux` syntax: `{name}`, `{name...}`, `{$}` | `docs/guide/routing.md:9`; ADR 0018 | **Refused:** a `{id}` with no `path:"id"` field and a `path` field with no wildcard; two patterns that match the same requests panic naming both and where each was registered | core |
| Path params bound by type | field tagged `path:"id"` on the Input | ref `input.md#source-tags` | a value that does not decode is a 400 located `path.id`; `Opt` or a list in a path field refused | core |
| Precedence | most specific pattern wins (ServeMux rule) | `docs/guide/routing.md:55` | conflict panics at Registration | core |
| Groups / prefixes | `Router.Group(prefix)` | `router.go:74`; ref `policies.md#routergroup` | prefix must start with `/` and not end with one; keeps policies, middleware, Providers of the parent | core |
| Route options | `RouteOption` (`Use`, `UseEach`, `Timeout`, `MaxBody`, `BodyTimeout`, `MaxInFlight`, `MaxParts`, `Decompress`, `AcceptUnknownMembers`, `RejectUnknownQueryKeys`, `AcceptUnknownQueryKeys`, OpenAPI options) | `register.go:20-247`; ref `app.md#routeoption` | a second `Timeout` on one route refused | core |
| Route listing | `App.Routes() []RouteInfo` | `register.go:297`; ref `app.md#approutes` | in registration order; same `RouteInfo` a `UseEach` builder gets | core |
| Typed reverse URL | `Route[In].URL(in In)`, `Route.Info()`, `LinkError` | `route.go:24`, `:49`, `:74`, `:123`; ref `app.md#routeurl`; ADR 0107 | builds the path and query from the route's own Input type; panics with `*LinkError` naming route and field for an empty path value; refuses a route behind `SignedURL` (use `Signer.SignURL`) | core |
| Absolute URL behind proxies | `Request.PublicURL(path)`, `PublicHost`, `PublicPrefix`, `Scheme` | `proxies.go:210-321` | believes forwarded headers only from `TrustedProxies` | core |
| 404 / 405 | produced by the router as problem+json; 405 carries `Allow` | `docs/guide/routing.md:76-90`; ADR 0048, ADR 0012 | always on; no handler hook, but app middleware (`app.Use`) runs before routing and sees the 404/405 `Response` | core |
| HEAD for GET | implicit | `docs/guide/routing.md:90` | same status and headers incl. `Content-Length`, no body; an explicit `Router.Head` wins | core |
| `OPTIONS *` | lists the app's methods with `Allow` (204) | `app.go:959`, `routing_test.go:54` | built when serving starts | core |
| `OPTIONS` to a path, answered automatically | not built: a path with no `OPTIONS` route answers 405 with `Allow` (the router's rule, `docs/guide/routing.md:78`); `CORS` answers a preflight before routing (`cors.go:392`) | | | missing, not on roadmap |
| Path normalisation | none: `//`, `/./`, `/../` are a 400; `/users` and `/users/` are two paths | `docs/guide/routing.md:65`; ADR 0018 | strict by default | core |
| Trailing-slash redirect, case-insensitive match, path repair | none | roadmap "Not goals" `docs/roadmap.md:90` | refused on purpose: a proxy that normalises differently bypasses routing | not-goal (ADR 0018) |
| Regex / typed segment, several params in a segment, optional param, `+` wildcard | not built; a `pattern:"..."` tag on a `path` field checks the value after the match (a 400, not a route miss) | roadmap item 18; ref `input.md#pattern-tag` | | roadmap #18 (no trigger written; Nice to have, built in order) |
| One handler for every method (`Any`) | not built | roadmap item 18 | | roadmap #18 |
| App mounted inside another | not built (a plain `http.Handler` is mounted with `stdhttp.Handle`, below) | roadmap item 18 | | roadmap #18 |
| Routes changed while serving | not built; the router is frozen at Check (`app.go:945`) | roadmap item 18 | | roadmap #18 |
| Routing by header or extension | not built | roadmap item 18 | | roadmap #18 |
| Routing by host | not built | roadmap item 13, first sub-item | | roadmap #13 (trigger: "when applications share one app by hostname") |
| Rewrites, redirects by rule, to HTTPS, to/from `www` | not built | roadmap item 19 | | roadmap #19 (Nice to have, no trigger) |
| net/http handler mount | `stdhttp.Handle(r *Router, pattern, h http.Handler, opts...)` | `stdhttp/stdhttp.go:82`; ref `stdhttp.md`; guide `mounting-net-http.md`; ADR 0019 | a slow path, registered once per method it serves (`stdhttp.Methods()`, `stdhttp/stdhttp.go:62`); still behind the Router's policy | core |
| bites app as an `http.Handler` | `stdhttp.Handler(app)` | `stdhttp/handler.go:48` | runs the engine over an in-memory connection | core |
| Method override (`_method`) | none | roadmap "Not goals" `docs/roadmap.md:93` ("a form's method override") | | not-goal (ADR 0078) |

## 2. Context / handler model

| feature | bites name(s) | where | defaults / limits on by default | status |
|---|---|---|---|---|
| Handler signature | `func(ctx context.Context, in In) (Out, error)` | `router.go:219`; ADR 0010, ADR 0009 | no `*Context` object, no writer; the response comes only from the return value | core |
| Input | one flat struct per handler; fields say their source by tag | ref `input.md`; ADR 0010 | **Refused:** Input taken by pointer, not a struct, pointer field anywhere, unknown tag key (`querry`, with "did you mean query?"), two sources on one field, ... (table at `docs/reference/input.md`, "What Registration refuses") | core |
| Context cancellation on disconnect | handler `ctx` cancelled when the client goes or the handler returns; `Cause(ctx)`, `ErrClientGone` | `cause.go:24`; ref `errors.md#cause`; ADR 0016 | always on | core |
| Values reaching a handler (DI) | Providers: `App.Provide[T, D](fn func(ctx, d D) (T, error))`, `Router.Provide` | `provide.go:64`, `router.go:106`; ref `providers.md`; ADR 0023 | a field with no source tag is filled by the Provider of its type. **Refused:** a field no Provider covers, at Check | core |
| Per-request store / `c.Set`/`c.Get` / app state container | none: a value reaches a handler through a Provider | roadmap Not goals `docs/roadmap.md:91` | | not-goal (ADR 0023) |
| Request view for middleware | `Request` (`Method`, `Path`, `RawQuery`, `Host`, `Header`, `Headers`, `Cookie`, `RemoteAddr`, `ClientAddr`, `Scheme`, `PublicHost`, `VerifiedChains`, `RequestID`, `SetRequestID`, `AddLogAttrs`, `SetTrace`) | `middleware.go:68-229`, `proxies.go:154`, `tls.go:24`; ref `middleware.md#request` | read-only view; nothing pooled escapes (ADR 0008) | core |
| App clock | `Now(ctx)`, `Options.Clock`, `Clock`, `Timer` | `app.go:732`, `clock.go:8`; ref `app.md#now` | real clock when nil; `bitetest.Clock` in tests | core |
| IDs on the app's clock | `NewID(ctx) uuid.UUID` (v7), `NewULID(ctx)`, `ULID`, `ParseULID`, `ULIDOf` | `id.go:29`, `:46`, `ulid.go:22`; ADR 0109 | | core |
| Logger in context | `Logger(ctx)`, `AddLogAttrs(ctx, ...)` | `logger.go:23`, `:63`; ref `observability.md#logger` | carries `request_id`, `method`, `route` | core |
| Nothing pooled reaches user code | Input, strings in it, body slices, context, Socket are never recycled | ADR 0008 | always | core |

## 3. Request binding and validation

| feature | bites name(s) | where | defaults / limits on by default | status |
|---|---|---|---|---|
| Path, query, header, cookie | `path:"id"`, `query:"q"`, `header:"X-Token"`, `cookie:"theme"` | ref `input.md#source-tags` | plain field required (400 `required`); repeated key for a non-slice is a 400; empty number is a 400 | core |
| Comma lists | `query:"tags,comma"`, `header:"X-Tags,comma"` | ref `input.md#source-tags` | `,comma` elsewhere refused | core |
| Deep-object query maps | `map[K]V` with a `query` tag, `?filter[name]=x` | ref `input.md#source-tags` | at most 4 maps an Input; members bounded by `Limits.MaxFields` (100) | core |
| Unknown query keys | ignored by default; `Options.RejectUnknownQueryKeys`, route `RejectUnknownQueryKeys()`/`AcceptUnknownQueryKeys()` | `register.go:154`, `:162`; `app.go:203` (Options) | a rejected key's 400 suggests the nearest declared key (`form.go:269`) | core |
| JSON body | field named `Body` (struct, slice or map) | ref `input.md#body-types`; ADR 0015 (own codec on `encoding/json/jsontext`) | unknown members are a 400 unless `AcceptUnknownMembers()` (`register.go:140`); `Limits.MaxBody` 1 MiB (413); `Limits.MaxDepth` 64 (400). **Refused:** `Body` on GET, HEAD, DELETE | core |
| Swappable JSON codec | none | roadmap Not goals `docs/roadmap.md:88` | | not-goal (ADR 0015) |
| urlencoded / multipart form | field named `Form`; `form:"name"` tags | ref `input.md#form`; ADR 0044 | mistakes located at `form.<name>`; `MaxFields` 100 (413), `MaxFieldBytes` 64 KiB, `MaxFormBytes` 1 MiB | core |
| File fields | `FormFile` (`ContentType` sniffed, `DeclaredType`, `FileName`, `Size`, `Open`, `Ext`); rules `accept`, `maxsize`, `width`, `height` | `multipart.go:65`; ref `input.md#formfile` | content type sniffed, not believed; `Limits.UploadMemory` 32 MiB app-wide then temp file in `Limits.UploadDir` | core |
| Streamed multipart | `Body Upload`, `Upload.NextPart`, `Part` | `upload.go:61-112`; ref `input.md#upload` | `MaxParts(n)` route option | core |
| Raw body | `Body []byte`, `Body Raw[T]`, `Body BodyReader` (read as it arrives) | `compile.go:1138`, `bodyreader.go:46`; ref `input.md#raw` | `BodyReader` for any size | core |
| App-owned raw JSON | `RawJSON[T]` | `rawjson.go:11`; ADR 0087 | documented as `T` in OpenAPI | core |
| Presence | `Opt[T]`, `Null[T]`, `Opt[Null[T]]` for PATCH; `Some`, `OptOf`, `NonNull` | `presence.go:11-120`; ADR 0041 | pointers refused everywhere | core |
| Tagged unions in a body | discriminator method over `Opt` variants | ref `input.md#discriminator-method`; ADR 0083 | `oneOf` + `discriminator` in OpenAPI | core |
| Calendar date | `Date`, `NewDate`, `DateOf`, `ParseDate` | `date.go:19-92` | | core |
| Types of other packages | `Options.Types`: `TextFormat[T](format)`, `JSONSchemaOf[T](schema)` | `app.go:309-347`; ADR 0076 | **Refused:** a type that writes its own JSON with no registration | core |
| Validation by tags | `validate:"..."` (go-playground words: `min`, `max`, `len`, `gt`, `lt`, `multipleof`, `oneof`, `unique`, `dive`, `readonly`, `email`, `url`, `uri`, `uuid`, `hostname`, `ipv4`, `ipv6`, `ip`, `date`, `datetime`, file `accept`/`maxsize`/`width`/`height`), `pattern:"re"`, `default:"50"`, `example:"..."` | ref `input.md#rule-tags`; ADR 0021 | parsed once at Registration. **Refused:** unknown words, `required`/`gte`/`omitempty`, cross-field rules, a rule unfit for the type, a pattern outside the RE2/ECMA-262 common subset, tags of other frameworks (`binding`, `minLength`, ...) | core |
| Validation method | `Validate() error` on the Input's pointer receiver; `Invalid(&in.Field, ...)`, `InvalidAt(location, ...)` | `validate.go:84`, `:96`; ref `errors.md#invalid` | **Refused:** value receiver, on a Body or Form type | core |
| go-playground/validator package, rules registered at run time | none | roadmap Not goals `docs/roadmap.md:89` | | not-goal (ADR 0021) |
| Conditional write precondition | `IfMatch` Input field, `IfMatch.Check(version)` | `etag.go:242-286`; ADR 0089 | 412 / 428 | core |
| Typed NDJSON request body | not built (`BodyReader` gives the bytes) | roadmap item 6 | | roadmap #6 (trigger: "a client sends a large batch of records as NDJSON") |
| XML, YAML, TOML, msgpack, CBOR, protobuf, BSON bodies | none; only JSON, form, multipart, raw bytes | roadmap item 29; ADR 0044 | a coded or other body is a 415 | roadmap #29 (trigger: "a client or another service sends, or asks for, a body that is not JSON") |
| JSON Patch / autopatch | not built | roadmap item 13 sub-item | | roadmap #13 (trigger: "when a client sends one") |

## 4. Responses and rendering

| feature | bites name(s) | where | defaults / limits on by default | status |
|---|---|---|---|---|
| JSON 200 | return a plain `T` | ref `responses.md`; ADR 0009 | 2 allocations a typed JSON request (ADR 0003) | core |
| Status wrappers | `OK[T]`, `Created[T]` (`Location`), `Accepted[T]`, `NoContent`, `NotModified` | `output.go:179-241`; ADR 0013 | each has `Header`, `Cookies`; `OK`/`Created`/`Accepted` an `ETag` | core |
| Redirects | `Redirect` (307), `RedirectPermanent` (308), `SeeOther` (303) | `output.go:255-277`; ADR 0013 | 301 and 302 not offered on purpose; an empty `Location` is a logged 500 | core |
| Text and bytes | `Text`, `Bytes` (`ContentType`, `Attachment`) | `output.go:288`, `:304`; ADR 0043 | | core |
| Several answers from one handler | `OneOf2/3/4`, or an interface plus `Returns[T]()` | `oneof.go:29-105`, `openapi.go:132` | **Refused:** an interface output with no `Returns`; a OneOf that is not the whole return type | core |
| Headers and cookies | `Header` (`Set`, `Add`), `SetCookie` (`SameSite` Lax default, `Secure` and `HttpOnly` on unless `NotSecure`/`NotHttpOnly`) | `output.go:23-59` | safe flags by default | core |
| File download / attachment | `File` (`FileRoot`, `FileFS`, `FileOpen`, `FileBytes`), `File.Attachment`, `Bytes.Attachment`, `Stream.Attachment` | `file.go:75-150`; ADR 0043, ADR 0064 | name encoded by `mime.FormatMediaType`, RFC 2231 for non-ASCII | core |
| Streams | `Stream` (`Write func(ctx, *StreamWriter) error`, `Live`, `Status`) | `stream.go:61`; ADR 0030 | **Refused:** `*Stream`, a Stream as a wrapper's Body, a HEAD route returning a stream | core |
| Server-sent events | `Events[T]`, `EventSender[T]` (`Send`, `SendEvent`, `Comment`), `Event` | `stream.go:109-204`; ref `responses.md#events` | typed JSON per event | core |
| Error statuses | from the returned error, never from the output type | ref `errors.md` | | core |
| HTML templates, views, layouts | none; bites serves no HTML page | roadmap Not goals `docs/roadmap.md:93` | | not-goal (ADR 0078) |
| Content negotiation (`Accept`) | not built (compression negotiates `Accept-Encoding`; static twins too) | roadmap item 29 | | roadmap #29 |
| XML / YAML / TOML / msgpack / CBOR / protobuf answers | none | roadmap item 29 | | roadmap #29 |
| JSONP, prefixed JSON, ASCII JSON, `?pretty` | none | roadmap item 21 | | roadmap #21 (Nice to have, no trigger) |
| 103 Early Hints, trailers, `Drop` (close with no answer) | none | roadmap item 20 | | roadmap #20 |
| `$schema` member, `Link rel=describedby`, field selection transformers | none | roadmap item 26 | | roadmap #26 |
| Wire table (every route's wire names) | `App.WriteWireTable(w)` | `wire.go:32` | | core |

## 5. Error handling

| feature | bites name(s) | where | defaults / limits on by default | status |
|---|---|---|---|---|
| problem+json for every error | `StatusError` (`Status`, `Message`, `WithCode`, `WithHeader`), `WithMembers[T]` | `problem.go:31-91`; ADR 0012, ADR 0088 | every framework error (404, 405, 413, 415, 431, 500, 503) is problem+json, with `request_id` when set | core |
| Constructors | `NewError(status, format, ...)`, `BadRequest`, `Unauthorized`, `Forbidden`, `NotFound`, `Gone`, `Conflict`, `PreconditionFailed`, `PreconditionRequired`, `UnprocessableEntity`, `TooManyRequests`, `ServiceUnavailable`, `MethodNotAllowed`, `RequestTimeout`, `PayloadTooLarge`, `UnsupportedMediaType`, `InternalServerError`, `NotImplemented`, `BadGateway`, `GatewayTimeout` | `problem.go:175-277` | printf-style | core |
| Error types mapping themselves | `HasStatus` (`HTTPError() *StatusError`) | `problem.go:113`; ADR 0049 | found with `errors.As` | core |
| Foreign errors mapped | `Options.ErrorMapper func(error) *StatusError` | `app.go:203` (Options); ref `errors.md#optionserrormapper` | mapped 4xx not logged, mapped 5xx logged with the original | core |
| Field-located 400 | `FieldError` (`Location`, `Message`), `MalformedError` | `validate.go:32`, `websocket.go:79` | location is the wire path (`body.lines[2].qty`) | core |
| Error statuses in OpenAPI | `ErrorStatuses(...)`, `ErrorStatus[T](status)` | `openapi.go:162`, `:199` | | core |
| Unknown error | 500 with no detail, logged with the error | ADR 0012 | | core |
| Panic recovery | engine recovers every panic in handler, Provider, middleware: 500 or close if streaming; logged with stack; `Outcome.Panicked`, `Outcome.Stack` | `internal/engine/conn.go:758`, `:917`; ADR 0028 | cannot be turned off | core |
| Custom 404/405 body | no hook; app middleware may rewrite the `Response` it gets back from `next` (it sees 404 and 405) | `docs/guide/middleware.md:89`; ADR 0048 | | core |
| HTML error pages | none: every error answer is problem+json | roadmap Not goals `docs/roadmap.md:93` | | not-goal (ADR 0078) |
| Registration errors | `RegistrationError`, `RegistrationErrors` (all at once, each with route, field and `file:line`) | `refusal.go:19`, `router.go:362-394`; ADR 0007 | | core |

## 6. Middleware

How middleware is shaped, then one subsection per first-party piece. bites ships four pieces in the root package (`CORS`, `RequestID`, the route option `Timeout`, the Observer `AccessLog`; ADR 0032) plus `CSRF`, `SecurityHeaders`, `limit.Rate`, `limit.Concurrency` and `idempotency.New`; the rest of what other frameworks call middleware is an engine behaviour, an `Options` field or a route option.

### 6.0 How user middleware, Providers and Policies are written

| feature | bites name(s) | where | defaults / limits on by default | status |
|---|---|---|---|---|
| Middleware interface | `Middleware` (`Serve(ctx, req Request, next Next) (Response, error)`), `MiddlewareFunc`, `Next.Call(ctx) Response` | `middleware.go:32`, `:40`, `:49`, `middlewareinfo.go:28`; ref `middleware.md#middleware`; ADR 0022 | sees a `Request` view and returns a `Response` value (`Status`, `SetStatus`, `Header`, `SetHeader`, `AddHeader`, `SetBody`, `Size`, `Streaming`); never holds a writer | core |
| Placement and self-description | `Describer` (`Describe() MiddlewareInfo`), `MiddlewareInfo` (`Name`, `Place`, `Answers`), `Placement` (`AnyScope`, `AppOnly`, `NotOnApp`, `First`), `Wrap(inner, fn)` | `middlewareinfo.go:39-150` | **Refused:** an `AppOnly` middleware on a group or route (CORS), a `First` that is not first; `Answers` go into each route's OpenAPI responses (ADR 0069) | core |
| Registration scopes | `App.Use` (before routing, sees 404/405/preflight), `Router.Use`, route option `Use(...)`; `App.UseEach`, `Router.UseEach`, option `UseEach(build func(RouteInfo) (Middleware, error))` | `app.go:885`, `:924`, `router.go:89`, `:97`, `register.go:169`, `:247`; ADR 0048 | order fixed: app middleware, routing, group and route middleware, Providers and policies, decoding with `Validate`, handler. `UseEach` is called by Check once per route (default-deny) | core |
| Providers | `App.Provide[T, D]`, `Router.Provide[T, D]` | `provide.go:64`, `router.go:106`; ref `providers.md`; ADR 0023 | `D` is a struct of the request values it reads; a Router's Provider replaces the app's for its routes and Check logs it | core |
| Policies | `Policy`, `Allow[D](fn)`, `Authenticated[T]()`, `APIKey(header, key)`, `BearerToken(token)`, `SignedURL(s)`, `AnyOf(p, more...)` | `router.go:38`, `policy.go:74-390`; ref `policies.md`; ADR 0102 | run before the handler; a zero `Policy` panics at the call | core |
| Built-in middleware listing per route | `RouteInfo.Builtin` (`BuiltinOpenAPI`, `BuiltinMetrics`) | `register.go:188` | so `UseEach` reaches the document and metrics routes too | core |

### 6.1 CORS

| feature | bites name(s) | where | defaults / limits on by default | status |
|---|---|---|---|---|
| CORS | `CORS(CORSOptions)`: `Origins` (exact or `https://*.example.com`, label by label), `AllowOrigin func(origin) bool`, `Methods`, `Headers`, `ExposeHeaders`, `Credentials`, `MaxAge`, `Paths` | `cors.go:12`, `:110`; ref `middleware.md#cors`; guide `first-party-middleware.md`; ADR 0032 | Methods GET, HEAD, POST when empty; no extra headers when empty; `Vary: Origin` always with a listed origin. **Refused:** no origin, a non-origin (`/`, path, `null`), `"*"` with others or with `Credentials`, a wildcard over fewer than two labels (`https://*.com`), a non-token method or header, sub-second `MaxAge`; CORS on a group or route (it is `AppOnly`) | core |
| `Access-Control-Allow-Private-Network` | not built | roadmap item 23 | | roadmap #23 (Nice to have) |

### 6.2 CSRF

| feature | bites name(s) | where | defaults / limits on by default | status |
|---|---|---|---|---|
| CSRF | `CSRF(CSRFOptions)`: `Origins`, `Cookie`, `Header`, `NotSecure` | `csrf.go:14`, `:71`; ref `security.md#csrf`; ADR 0057 | `Sec-Fetch-Site`/`Origin` first, double-submit token as fallback; cookie `__Host-csrf`, header `X-CSRF-Token`; a Bearer request passes; a request with no cookie and no Basic passes (login-CSRF form exception). **Refused:** empty `Origins` with no `Options.WebSocketOrigins` | core |

### 6.3 Security headers

| feature | bites name(s) | where | defaults / limits on by default | status |
|---|---|---|---|---|
| Helmet / secure | `SecurityHeaders(SecurityHeadersOptions)`; `DefaultCSP`, `DefaultPermissionsPolicy` | `secheaders.go:21`, `:105`; ref `security.md#securityheaders`; ADR 0053 | zero value is the safe one: CSP `DefaultCSP` (nothing loads, no framing), X-Frame-Options from `frame-ancestors`, `nosniff`, `Referrer-Policy: no-referrer`, Permissions-Policy, CORP `same-site`, HSTS 365 days on https only; COOP/COEP only when given. **Refused:** a CSP without `frame-ancestors`, `HSTSPreload` without subdomains and a year | core |

### 6.4 Request ID

| feature | bites name(s) | where | defaults / limits on by default | status |
|---|---|---|---|---|
| Request ID | `RequestID(RequestIDOptions{Header})`, `RequestIDFrom(ctx)`, `Request.RequestID`, `SetRequestID` | `requestid.go:12`, `:53`, `:135`; ref `middleware.md#requestid` | header `X-Request-ID`; a client ID kept when 1-64 bytes of `[A-Za-z0-9-_.:]`, else replaced with 16 hex digits; carried in every problem+json as `request_id`; declared `First` | core |

### 6.5 Access log

| feature | bites name(s) | where | defaults / limits on by default | status |
|---|---|---|---|---|
| Access log | `AccessLog(AccessLogOptions{Logger, Level, Path})` (an Observer, given in `Options.Observers`) | `accesslog.go:9`, `:54`; ref `observability.md#accesslog`; ADR 0051 | one `slog` record at the real end of the request (after the last byte), with status, size, duration, `request_id`, `trace_id`, `streaming`, `abandoned`, `panicked`; `Path` redacts a secret in a path. 2 allocations up to five attributes | core |
| Shaped access log (fields chosen, paths skipped, bodies dumped up to a bound, ECS/OTel/GCP schemas) | not built | roadmap item 7 | | roadmap #7 (trigger: "the log is too noisy or missing a field someone searches for") |

### 6.6 Recover / panic

| feature | bites name(s) | where | defaults / limits on by default | status |
|---|---|---|---|---|
| Recover | engine behaviour, not a middleware | `internal/engine/conn.go:758`; ADR 0028 | always on, cannot be turned off; 500 with no detail, or the connection closed mid-stream; logged with the stack | core |

### 6.7 Timeout

| feature | bites name(s) | where | defaults / limits on by default | status |
|---|---|---|---|---|
| Handler timeout | route option `Timeout(d)` | `timeout.go:49`; ref `middleware.md#timeout` | cancels the context, waits for the handler to return, answers 503 (stated in OpenAPI); a stream's function is not under it once returned. **Refused:** zero or negative, a second `Timeout` on one route | core |
| Read/write/idle timeouts | `Limits.HeadTimeout` 10 s, `BodyTimeout` 30 s (408, also a route option `BodyTimeout`), `IdleTimeout` 60 s, `WriteTimeout` 30 s, `HandshakeTimeout` 10 s | `app.go:42-84` | on by default; **Refused:** a negative limit (no limit can be switched off, `app.go:98`) | core |

### 6.8 Compression

| feature | bites name(s) | where | defaults / limits on by default | status |
|---|---|---|---|---|
| Response compression | `Options.Compression *Compression{Encoders, MinSize}`, `GzipEncoder()`, `Encoder` interface, `MinCompressSize` | `compress.go:19-43`; ref `app.md#compression`; ADR 0031, ADR 0061 | **off by default** (nil); `&Compression{}` is gzip for bodies of 1 KiB or more; the encoder the client weighs highest, app order on a tie. **Refused:** `MinSize` below 1 KiB | core |
| Brotli, zstd encoders | `brotli.Encoder()`, `zstd.Encoder()` | `modules/brotli`, `modules/zstd`; ref `brotli.md`, `zstd.md` | brotli level 1; zstd fastest, 1 MiB window | module brotli, module zstd |

### 6.9 Decompression

| feature | bites name(s) | where | defaults / limits on by default | status |
|---|---|---|---|---|
| Request decompression | `Options.Decompression []Decoder`, route option `Decompress(decoders...)`, `GzipDecoder()`, `Decoder`, `ErrDecodedTooLarge` | `decompress.go:30-89`; ref `app.md#decoder` | off by default: a coded body is a 415 naming the codings the route takes; `MaxBody` counts the decoded size (413 at the limit). **Refused:** `Decompress` on a multipart/Upload/BodyReader route, a coding listed twice | core |
| Brotli, zstd decoders | `brotli.Decoder()`, `zstd.Decoder()` | `modules/brotli`, `modules/zstd` | | module brotli, module zstd |

### 6.10 Body limit

| feature | bites name(s) | where | defaults / limits on by default | status |
|---|---|---|---|---|
| Body limit | `Limits.MaxBody` (1 MiB), route option `MaxBody(n)`; `Limits.MaxHead` 8 KiB (431), `MaxFields` 100, `MaxDepth` 64, multipart `MaxParts` 128, `MaxFieldBytes`, `MaxFormBytes` | `app.go:42-84`, `register.go:88`, `:128`; ADR 0024 | on by default; 413 over it | core |
| Uploads in flight per route | route option `MaxInFlight(n)` | `register.go:117` | no default (log says "unlimited"); 503 with `Retry-After` before `100 Continue` | core |

### 6.11 ETag and conditional requests

| feature | bites name(s) | where | defaults / limits on by default | status |
|---|---|---|---|---|
| ETag on JSON answers | `OK/Created/Accepted.ETag`: `ETagOf(version)`, `WeakETagOf`, `ETagOfBody()` | `etag.go:51-74`; ref `responses.md#etag`; ADR 0089 | zero `ETag` sends none; `If-None-Match` answered 304 | core |
| Write preconditions | `IfMatch` Input field, `IfMatch.Check` | `etag.go:242-286` | 412, 428 | core |
| Files | `File`, `Static`: Last-Modified, strong ETag, If-Match/If-Unmodified-Since/If-None-Match/If-Modified-Since in RFC 9110 order | `file.go:55-74`; ADR 0064 | always | core |
| `If-None-Match: *` on a write, date validators on a JSON answer | not built | roadmap item 4 | | roadmap #4 (trigger: "a client needs create-only writes or revalidates by date") |

### 6.12 Rate limit

| feature | bites name(s) | where | defaults / limits on by default | status |
|---|---|---|---|---|
| Rate limit | `limit.NewRate(RateOptions{Name, Limit, Period, Burst, Key, Store, MaxKeys})`, `Rate.Allow(ctx, key)` (for a handler), `limit.Store`, `Take`, `Decision` | `limit/rate.go:19-214`; ref `limit.md#rate-limiting`; ADR 0055 | token bucket per key; key is the client address (IPv6 by /64) when nil; in-memory store bounded to 100,000 keys (about 5 MB); 429 with `Retry-After`, `RateLimit` and `RateLimit-Policy` headers. **Refused:** empty or long Name, non-positive Limit/Period, Period not whole seconds, `MaxKeys` with `Store` | core |
| Shared stores | `pgratelimit.New(db)`, `redisratelimit.New(client)` | `modules/pgratelimit`, `modules/redisratelimit`; ADR 0085, ADR 0093 | held by `bitetest.TestRateLimitStore` | module pgratelimit, module redisratelimit |

### 6.13 Concurrency limit / load shedding

| feature | bites name(s) | where | defaults / limits on by default | status |
|---|---|---|---|---|
| Concurrency limiter | `limit.NewConcurrency(ConcurrencyOptions{Name, Limit, Backlog, MaxWait, NoBacklog})`, `Concurrency.Stats()`, `limit.ErrShed` | `limit/concurrency.go:25-228`; ref `limit.md#concurrency-limit`; ADR 0091 | Backlog defaults to Limit (never unbounded), MaxWait 1 s; refused requests get 503 with `Retry-After` naming the limiter; counted in `bites_requests_shed_total`; held to the TLA+ spec `specs/concurrency-limiter` | core |

### 6.14 Idempotency

| feature | bites name(s) | where | defaults / limits on by default | status |
|---|---|---|---|---|
| Idempotency-Key | `idempotency.New(Options{Header, Required, MaxKeyLength, Scope, TTL, InFlight, MaxAnswer, Store, MaxKeys, MaxBytes})`, `idempotency.Store` (`Claim`, `Complete`, `Release`) | `idempotency/idempotency.go:36-347`; ref `idempotency.md`; ADR 0090 | header `Idempotency-Key`, key up to 255 bytes, scope is the request's `Authorization` and `Cookie` when nil, TTL 24 h, in-flight claim 1 min (a duplicate meanwhile is a 409), answers kept up to 64 KiB, memory store 10,000 keys and 16 MiB; fails closed on a store error; held to the TLA+ spec `specs/idempotency` | core |
| Shared stores | `pgidempotency.New(db)`, `redisidempotency.New(client)` | `modules/pgidempotency`, `modules/redisidempotency`; ADR 0118 | held by `bitetest.TestIdempotencyStore` and the idempotency spec (roadmap item 5 is stale here) | module pgidempotency, module redisidempotency |

### 6.15 Proxies / real IP

| feature | bites name(s) | where | defaults / limits on by default | status |
|---|---|---|---|---|
| Trusted proxies | `Options.TrustedProxies` (`Prefixes`, `Header`, `ForwardedHost`, `ForwardedPrefix`, `UnixSockets`), `Request.ClientAddr`, `Scheme`, `PublicHost`, `PublicPrefix` | `proxies.go:16-321`; ref `app.md#trustedproxies`; ADR 0025 | **no proxy trusted by default**; `X-Forwarded-For` read from the right; `X-Real-IP`, `CF-Connecting-IP` as one address. **Refused:** a /0 prefix, `Forwarded`, `X-Forwarded-Proto/Host/Prefix` as the address header | core |
| PROXY protocol | `ProxyProtocol()` listen option | `proxies.go:566`; ADR 0058 | per listener, accepted only from a trusted proxy | core |
| RFC 7239 `Forwarded`, opt-in `X-Forwarded-Proto`, public host allow-list | not built | roadmap item 12 | | roadmap #12 (trigger: "a deployment needs one of them") |
| `Host` allow-list (DNS rebinding) | not built | roadmap item 13 sub-item | | roadmap #13 (trigger: "an application must refuse a `Host` it does not serve") |

### 6.16 Static

See section 12 (`Router.Static`).

### 6.17 Health

| feature | bites name(s) | where | defaults / limits on by default | status |
|---|---|---|---|---|
| Liveness and readiness | `Options.Health` (`Live`, `Ready`, `Off`), `Readier` Component, `Options.ShutdownDelay` | `health.go:32`; ref `observability.md#health`; ADR 0052 | **on by default** at `/livez` and `/readyz`, answered before app middleware, not observed, out of the API document; readiness 503 from the start of the drain or while a Component's `Ready` is false; checks no dependency by itself | core |

### 6.18 Other common middleware

| feature | bites name(s) | where | defaults / limits on by default | status |
|---|---|---|---|---|
| Response time / `Server-Timing` | not built | roadmap item 23 | | roadmap #23 |
| Pagination read from the query | not built as middleware (pages are `modules/pg`, section 17) | roadmap item 23 | | roadmap #23 |
| Encrypted cookie (any cookie) | not built as middleware; `Sealer[T]` seals any value (section 8) | roadmap item 23 | | roadmap #23 |
| Response cache | not built | roadmap item 9 | | roadmap #9 (trigger: "an expensive read is asked for repeatedly") |
| pprof, expvar, favicon, env vars | not built; pprof and expvar served through `stdhttp.Handle` | roadmap item 22 | | roadmap #22 |
| Basic auth, key auth | credential types and policies, section 7 | | | core |

## 7. Auth

| feature | bites name(s) | where | defaults / limits on by default | status |
|---|---|---|---|---|
| Every route states who may call it | `App.Public()`, `App.Require(policy, ...)` | `router.go:46`, `:55`; ADR 0102 | **compile-time**: a route with neither does not compile (`testdata/compilefail/route-on-app`, `require-no-policy`); no switch to turn it off | core |
| Bearer token parsing | `BearerCredential` (a Provider or Policy asks for it in `D`) | `auth.go:54`; ref `providers.md#bearercredential`; ADR 0054 | missing: 401 with `WWW-Authenticate: Bearer realm=...` wrapping `ErrNoCredential`; malformed: 400 `invalid_request`; a 401 from the Provider gets `error="invalid_token"`; any other Provider error is a 500 | core |
| Basic auth | `BasicCredential{User, Password}` | `auth.go:63` | 401 with `Basic realm, charset="UTF-8"`; the application's Provider compares (constant time advised) | core |
| Key auth (many keys) | `APIKeyCredential` | `auth.go:85` | Provider looks the key up | core |
| Key auth (one shared key) | `APIKey(header, key Secret)` policy | `policy.go:271` | compared in constant time over hashes; key in the query never read. **Refused:** empty key, `Authorization` or `Cookie` as the header | core |
| Static bearer token | `BearerToken(token Secret)` policy | `policy.go:312` | constant time | core |
| Session-authenticated routes | `Authenticated[T]()` | `policy.go:92` | T from a Provider (e.g. `NewSessions[T]`) | core |
| Custom authorization | `Allow[D](fn func(ctx, d D) error)`, `AnyOf(p, more...)`, per-route `UseEach` | `policy.go:74`, `:390` | | core |
| Realm | `Options.AuthRealm` | `app.go:203` (Options) | the API document's title, else `"api"` | core |
| Client certificates (mTLS) | `TLS(cfg)` with `ClientAuth`, `Request.VerifiedChains()` | `tls.go:24`; ADR 0066 | **Refused:** `ClientAuth` with no `ClientCAs` | core |
| Signed URLs | `NewSigner(keys...)`, `Signer.SignURL(route, in, expires)`, `SignedURL(s)` policy | `signed.go:73`, `route.go:103`, `policy.go:367`; ADR 0101 | expiry and signature checked before the Input is decoded. **Refused:** a query field that also reads `signature` | core |
| JWT verification | `jwt.New[C](Config{Keys, Issuers, Audiences, Leeway, MaxSize, Clock})`, `HS256`, `RS256`, `ES256`, `JWKS(url, JWKSOptions)`, `Keys(...)`, `Scopes.Has/HasAll`, `jwttest.Token` | `modules/jwt`; ref `jwt.md`; ADR 0062 | the key fixes the algorithm, the token header never chooses it; errors `ErrExpired`, `ErrAudience`, ... | module jwt |
| JWT issuing, refresh, PS256, EdDSA, verified-token cache | not built | roadmap item 13 sub-item | | roadmap #13 (trigger: "an application issues tokens to another system" / "is its own identity provider") |
| PASETO, HTTP Signatures, Kerberos/SPNEGO | not built | roadmap item 24 | | roadmap #24 (Nice to have) |
| Password hashing | `password.Hasher` (`Hash`, `Check` returning `Result{OK, NewHash}`, `Legacy`), `MaxLen` | `modules/password`; ref `password.md`; ADR 0100 | argon2id PHC string; bounded memory and concurrency; refuses a stored hash asking for too much memory | module password |
| bcrypt verifier for imported users | not built (door: `Hasher.Legacy`) | roadmap item 13 sub-item | | roadmap #13 (trigger: "two applications import users from bcrypt") |
| Sign-in with throttling and decoy hash | `auth.New[A](Options{Find, SetHash, Hasher, PerEmail})`, `Accounts.Attempt(ctx, email, plain)`, `Email`, `ErrInvalidCredentials` | `modules/auth`; ref `auth.md`; ADR 0104 | same 401 for every failure; rehashes a weak hash | module auth |
| Sign-up, sign-in, reset, email verification, personal API tokens as app code | `bites new -auth` templates (`auth.go.tmpl`, `tokens.go.tmpl`, `api_tokens.sql.tmpl`, `users.sql.tmpl`) | `cmd/bites/templates`; ADR 0104 | tokens `bt_` + 32 random bytes, only the SHA-256 kept, abilities per route | core (CLI) |
| OAuth2 / OIDC login (redirect, callback, provider list) | none; an OIDC provider's tokens can be verified with `jwt.JWKS`, and OAuth 2 in the API document is an open question (roadmap `:107`), which is not login | | | missing, not on roadmap |
| Casbin / OPA | not built (a `UseEach` function today) | roadmap item 13 sub-item | | roadmap #13 (trigger: "the permission table outgrows a `UseEach` function") |

## 8. Sessions and cookies

| feature | bites name(s) | where | defaults / limits on by default | status |
|---|---|---|---|---|
| Sessions | `NewSessions[T](app, SessionOptions{Keys, Cookie, MaxAge, Path, Domain, SameSite, NotSecure, Store, RefreshAfter})`, `Session[T]` (`Get`, `Set`, `Clear`, `IsNew`, `StoreID`, `RevokeOthers`), `Sessions.RevokeOwner` | `session.go:36-698`; ref `security.md#sessions`; ADR 0056 | with no Store, the value is sealed (AES-256-GCM) in the cookie; cookie `__Host-session`, MaxAge 24 h, SameSite Lax, Secure; `Set`/`Clear` saved after the handler returns as the answer's Set-Cookie. **Refused:** no key, zero key, same key twice | core |
| Session store interface | `SessionStore` (`Load`, `Save`, `Delete`, `Touch`), `OwnerSessionStore` (`SaveOwned`, `DeleteOwner`) | `session.go:88`, `:116` | held by `bitetest.TestSessionStore`, `TestOwnerSessionStore` | core |
| Session store: cookie (sealed) | default, no store | `session.go` (`Store` nil) | cannot be revoked before expiry | core |
| Session store: in-memory server-side | none exported (grep of the surface goldens) | | | missing, not on roadmap |
| Session store: Postgres | `pgsession.New(db)`, `Store.On(db)` (`Bound`, in a transaction) | `modules/pgsession`; ADR 0082 | | module pgsession |
| Session store: Redis / Valkey | `redissession.New(client)` | `modules/redissession`; ADR 0093 | | module redissession |
| Other session stores (Memcached, Mongo, SQLite, ...) | none | roadmap item 2 covers another SQL database and an app Redis client, not session stores | | missing, not on roadmap |
| Reading cookies | `cookie:"name"` Input tag, `Request.Cookie(name)` | ref `input.md`, `middleware.go:127` | | core |
| Setting cookies | `SetCookie` in a wrapper's `Cookies` | `output.go:59` | Secure and HttpOnly unless `NotSecure`/`NotHttpOnly`; SameSite Lax | core |
| Sealed / encrypted values | `NewSealer[T](purpose, keys...)`, `Sealer.Seal(v, expires)`, `Sealer.Open`, `ErrSealInvalid`, `ErrSealExpired`, `SealMaxLen` (64 KiB) | `seal.go:27-227`; ADR 0108 | AES-GCM bound to a purpose; key rotation by order | core |
| Encrypt-cookie middleware | not built (use `Sealer`) | roadmap item 23 | | roadmap #23 |
| Flash messages | none | roadmap Not goals `docs/roadmap.md:93` | | not-goal (ADR 0078) |

## 9. Security

| feature | bites name(s) | where | defaults / limits on by default | status |
|---|---|---|---|---|
| Security headers | `SecurityHeaders` (6.3) | `secheaders.go:105` | | core |
| CSRF | `CSRF` (6.2) | `csrf.go:71` | | core |
| CORS | `CORS` (6.1) | `cors.go:110` | | core |
| Secrets that do not print | `Secret` (`Reveal`; `String`, `GoString`, `Format`, `LogValue`, `MarshalJSON` all print `[secret]`), `NewSecret`, `Key` (32 bytes), `ParseKey` | `secret.go:32-114`; ref `security.md#secret` | | core |
| HTTP/1.1 strictness (anti request smuggling) | engine parser | ADR 0045 | refuses anything two servers could read two ways | core |
| Limits on by default | `Limits` (head 8 KiB, fields 100, body 1 MiB, depth 64, timeouts, `MaxConns` 90% of the fd limit, WebSocket budgets) | `app.go:42-84`; ADR 0024 | **Refused:** a negative limit; no limit can be switched off | core |
| Path normalisation attacks | path not normalised is a 400 | ADR 0018 | | core |
| Upload content sniffing | `FormFile.ContentType` sniffed, `SniffMediaType`, `SniffedTypes` | `multipart.go:65`, `:456`, `:475` | declared type not believed | core |
| Static files cannot leave their root | `os.Root`, `fs.ValidPath`, symlink out refused | `static.go:26-34` | | core |
| Storage keys cannot leave the store | `modules/storage` | ADR 0106 | `ErrInvalidKey` | module storage |
| WebSocket origin check | `Options.WebSocketOrigins`, `AnyWebSocketOrigin`, route `AllowOrigins`, `AllowAnyOrigin` | `websocket.go:560`, `:589`; ADR 0046 | own host only by default | core |
| Redaction | `Secret`, `Key`, `AccessLogOptions.Path`; credentials never logged | | | core |
| Captcha (hCaptcha, reCAPTCHA, Turnstile) | none | not in roadmap or `docs/research/framework-gap/` dispositions | | missing, not on roadmap |
| WAF (Coraza) | none | recorded in `docs/research/framework-gap/fiber.md:266` as a Fiber contrib, with no disposition | | missing, not on roadmap |
| TLS 1.3 early data guard (425) | not built | roadmap item 25 | | roadmap #25 (Nice to have) |

## 10. Rate limiting, idempotency, circuit breaking, load shedding

| feature | bites name(s) | where | defaults / limits on by default | status |
|---|---|---|---|---|
| Rate limit | `limit.Rate` (6.12) | `limit/rate.go:118` | | core |
| Rate limit stores | `pgratelimit`, `redisratelimit` | | | module pgratelimit, module redisratelimit |
| Idempotency | `idempotency.New` (6.14) | `idempotency/idempotency.go:266` | | core |
| Idempotency stores | `pgidempotency`, `redisidempotency` | | | module pgidempotency, module redisidempotency |
| Concurrency limit / load shedding | `limit.Concurrency` (6.13) | `limit/concurrency.go:141` | | core |
| Per-route upload admission | `MaxInFlight(n)` | `register.go:117` | | core |
| Connection cap | `Limits.MaxConns` | `app.go:50` | 90% of the fd limit | core |
| Retries on outbound calls | `httpclient.Retry{MaxAttempts, BaseDelay, MaxDelay}` | `modules/httpclient`; ADR 0097 | opt-in, bounded; a sent request repeated only when idempotent; honours `Retry-After` on 429/502/503/504; every retry a log line | module httpclient |
| Circuit breaker | not built | roadmap "Reopened, not placed" `docs/roadmap.md:100` | trigger: calls to a failing dependency pile up work after timeout times attempts, shown by a measurement | roadmap (unnumbered, roadmap.md:100) |

## 11. Compression and caching

| feature | bites name(s) | where | defaults / limits on by default | status |
|---|---|---|---|---|
| gzip responses | `Options.Compression`, `GzipEncoder` | `compress.go:19-43` | off by default; 1 KiB floor | core |
| brotli, zstd | modules | `modules/brotli`, `modules/zstd` | | module brotli, module zstd |
| Precompressed static twins | `.br`, `.zst`, `.gz` beside a file | `static.go:39-43`; ADR 0065 | chosen by `Accept-Encoding` weights | core |
| Request decompression | `Decompress`, `Options.Decompression` | `decompress.go:89` | off by default (415) | core |
| ETag / 304 | `ETagOf`, `ETagOfBody`, files | `etag.go` | | core |
| Cache-Control for static | `Static.MaxAge`, `Static.Immutable` | `static.go:72-81` | hashed names a year `immutable`; others and the Index `no-cache` | core |
| Application cache (typed, TTL) | `cache.New(Options)`, `Cache.Get/Set/Forget/Increment`, `Cache.Remember(ctx, key, ttl, fn, Exclusive(), StaleFor(d))` | `modules/cache`; ref `cache.md`; ADR 0105 | key 250 B, value 1 MiB, compute 30 s; memory store 10,000 entries / 64 MiB | module cache |
| Atomic locks | `Cache.Lock`, `TryLock`, `Lock.Extend/Release`, `ErrLocked`, `ErrLockLost` | `modules/cache` | held to the TLA+ spec `specs/cache-lock` | module cache |
| Cache stores | `cache.NewMemory`, `pgcache.New`, `rediscache.New` | `modules/cache`, `modules/pgcache`, `modules/rediscache` | `cachetest.TestStore`, `TestLock` | module cache, module pgcache, module rediscache |
| Response cache middleware, request coalescing | not built (`Cache.Remember` coalesces in code) | roadmap item 9 | | roadmap #9 (trigger: "an expensive read is asked for repeatedly") |

## 12. Static files, uploads, ranges

| feature | bites name(s) | where | defaults / limits on by default | status |
|---|---|---|---|---|
| Static directory | `Router.Static(prefix, Static{Root, FS, Index, Fallback, MaxAge, Immutable})` | `router.go:323`, `static.go:55`; ref `responses.md#static`; ADR 0065 | Index `index.html`; a directory without the slash is a 404, never a redirect; goes through the Router's policy | core |
| embed.FS | `Static.FS` with an `embed.FS` | `static.go:46-50` | read once at Registration, every file SHA-256 hashed into a strong ETag, no stat per request | core |
| SPA fallback | `Static.Fallback` | `static.go:63-69` | only for a navigation (GET/HEAD, `Accept: text/html`, no extension, a first segment no other route uses), so an API 404 is never hidden | core |
| Directory browse | none | recorded in `docs/research/framework-gap/fiber.md:251` (Fiber static `Browse`), no disposition | | missing, not on roadmap |
| Favicon middleware | none (a `Static` or a `File` route serves one) | roadmap item 22 | | roadmap #22 |
| Single file | `File` answer: `FileRoot`, `FileFS`, `FileOpen`, `FileBytes` | `file.go:75-150` | | core |
| Download / attachment | `File.Attachment` | `file.go:88` | RFC 2231 name | core |
| Range requests (single) | `File` and `Static` | `file.go:67-72`; ADR 0064 | 206 / 416; `Accept-Ranges: bytes`; `If-Range` | core |
| multipart/byteranges (several ranges) | not built: answered whole | roadmap item 12 sub-item | | roadmap #12 (trigger: "a deployment needs one of them") |
| Multipart form with files | `Form` with `FormFile` fields | `multipart.go:65`; ADR 0044 | rules `accept`, `maxsize`, `width`, `height`; 32 MiB app-wide memory then an unlinked temp file | core |
| Streamed upload | `Body Upload`, `Part`, `MaxParts`, `MaxInFlight` | `upload.go:61-112` | | core |
| Body of any size as a reader | `Body BodyReader` | `bodyreader.go:46` | | core |
| File storage (local, S3, memory), presigned URLs | `storage.NewLocal`, `NewS3(S3Options)`, `NewMemory`, `Store` (`Put`, `PutFile`, `Open`, `Stat`, `List`, `Delete`), `Presigner` (`PresignGet`, `PresignPut`), `storage.Serve(ctx, s, key) (bites.File, error)`, `Copy` | `modules/storage`; ref `storage.md`; ADR 0106 | max object 1 GiB (memory 64 MiB), presigned URL 15 min, list limit 1000 | module storage |

## 13. Realtime

| feature | bites name(s) | where | defaults / limits on by default | status |
|---|---|---|---|---|
| WebSocket routes, typed | `Router.WebSocket[In, Out, Msg](pattern, h func(ctx, In, *Socket[Out]) (Inbox[Msg], error))`, `Inbox{OnMessage, OnMalformed, OnClose}`, `SendOnly`, `Socket.Send/Close/Context` | `router.go:304`, `websocket.go:177-279`; ref `websocket.md`; ADR 0035, ADR 0036 | no user read loop; messages are JSON both ways; a malformed message is 1007. **Refused:** a `Validate` on a message type | core |
| WebSocket limits | `Limits.MaxMessage` 64 KiB (1009), `MessageTimeout` 30 s, `ReassemblyBudget` 64 MiB, `SendQueue` 1 MiB, `SendBudget` 64 MiB, `HeartbeatInterval` 30 s, `MissedPongs` 2; route `MaxMessage(n)` | `app.go:57-75`, `websocket.go:649`; ADR 0037, ADR 0039, ADR 0046 | slow reader closed, not buffered forever | core |
| WebSocket origins | `AllowOrigins`, `AllowAnyOrigin`, `Options.WebSocketOrigins` | ADR 0046 | own host only | core |
| WebSocket compression | `Options.WebSocketCompression *WebSocketCompression{MinSize}` | `decompress.go:210`; ADR 0040 | permessage-deflate, no-context-takeover; off by default | core |
| WebSocket subprotocols | not built | roadmap item 13 sub-item | | roadmap #13 (trigger: "when a client needs one") |
| Raw-text WebSocket messages, WebSocket behind a reverse proxy | not built | roadmap item 17 (and 11, Autobahn) | | roadmap #17 |
| Socket.IO | not built | roadmap item 17 | | roadmap #17 |
| Close on shutdown | `Options.GoAwaySpread` (3 s) | ADR 0029 | Close 1001 spread over the window | core |
| Broadcast / topics | `realtime.NewTopics[Out](prefix, broker, TopicsOptions)`, `Topics.Subscribe/SubscribeUnless/Unsubscribe/Publish/PublishLocal/Listen/Events` | `realtime/topics.go:32-337`; ref `realtime.md`; ADR 0047, ADR 0038, ADR 0084 | a broadcast is framed once and shared | core |
| Close a user's sockets everywhere | `realtime.NewSocketOwners`, `SocketOwners.Add/Close/Len` | `realtime/owners.go:30-317` | | core |
| Broker interface, local broker | `realtime.Broker`, `Subscriber`, `LocalBroker`, `ErrBrokerDown`, `PayloadError` | `realtime/broker.go:61-264` | | core |
| Brokers across instances | `pgnotify.New` (LISTEN/NOTIFY, `PublishTx`), `redisbroker.New`, `natsbroker.New` | `modules/pgnotify`, `modules/redisbroker`, `modules/natsbroker`; ADR 0081, ADR 0117, ADR 0094 | at most once, gap signal, payload limit an error; `bitetest.TestBroker` | module pgnotify, module redisbroker, module natsbroker |
| SSE | `Events[T]` return type, `Topics.Events(key)` | `stream.go:136`, `realtime/events.go:40` | | core |
| Long-lived streams (NDJSON etc.) | `Stream{Live: true}` | `stream.go:61` | | core |

## 14. Server and lifecycle

| feature | bites name(s) | where | defaults / limits on by default | status |
|---|---|---|---|---|
| HTTP/1.1 engine of its own | goroutine per connection, idle connections parked on epoll after 100 ms (`Options.NoParking` to keep them on a goroutine) | ADR 0005; `app.go:203` (Options) | never `net/http` in the core (ADR 0006, ADR 0019) | core |
| Listen and serve | `App.ListenAndServe(ctx, addr, opts...)`, `App.Serve(ctx, ln, opts...)`, `ErrServerClosed` | `run.go:36`, `:60`; ref `app.md#applistenandserve` | runs `Check` first; installs no signal handler (`signal.NotifyContext` in main) | core |
| Several listeners on one app | `Serve` called per listener | ADR 0068 | | core |
| TLS | `TLS(*tls.Config)` listen option | `run.go:265`; ADR 0017 | handshake on its own goroutine within `HandshakeTimeout` 10 s; only HTTP/1.1 negotiated. **Refused:** nil config, no certificate source, `h2` in `NextProtos`, `acme-tls/1` with static certificates, `ClientAuth` without `ClientCAs` | core |
| Certificate reload | `LoadCerts(cert, key)`, `Certs.Reload`, `Certs.Set`, `Certs.GetCertificate`, `ErrNoCertFiles` | `tls.go:47-117`; ADR 0067 | a failed reload changes nothing | core |
| ACME tls-alpn-01 | `acme-tls/1` answered by the handshake when `GetCertificate` is given (e.g. `autocert.Manager`'s config) | `run.go:259-262`, `app.go:1149` | never run against a real CA (roadmap item 27) | core |
| autocert / ACME in one call | not built; `TLS(autocertManager.TLSConfig())` works today | roadmap item 27 | | roadmap #27 (Nice to have, no trigger) |
| Unix socket | `ListenUnix(path, perm)` | `run.go:280`; ADR 0068 | stale socket file removed; **Refused:** perm zero or beyond 0o777 | core |
| PROXY protocol | `ProxyProtocol()` | `proxies.go:566`; ADR 0058 | accepted only from a trusted proxy | core |
| Graceful shutdown | context given to `ListenAndServe`; `Options.ShutdownGrace` (25 s), `ShutdownDelay` (readiness fails first), `GoAwaySpread` (3 s) | `run.go:18-35`, `app.go:203` (Options); ADR 0029, ADR 0052 | drains in-flight requests then closes; Components stopped in reverse. **Refused:** grace under twice the delay | core |
| Components (lifecycle hooks) | `App.Manage(components...)`; interfaces `Runner`, `Checker`, `Readier`, `Migrator`, `MigrationSource`; `Service{Name, Start, Stop, BeforeShutdown}`; `Options.ComponentTimeout` (30 s) | `service.go:32-134`; ref `app.md#appmanage`; ADR 0079 | Components are migrated, checked and started after the bind and before the first accept; stopped in reverse around Shutdown | core |
| OnListen / OnShutdown hooks | `Service.Start` (after bind), `Service.BeforeShutdown`, `Service.Stop` | `service.go:78` | | core |
| OnRoute hook | `UseEach(build func(RouteInfo) ...)` called once per route by Check; `App.Routes()` | `register.go:247`, `:297` | | core |
| Background work in process | `Worker(name, run)`, `Every(name, interval, fn, EveryOptions{AtStart})`, `Cron(name, spec, fn)`, `ScheduledAt(ctx)` | `service.go:711`, `:787`, `cron.go:30`, `:79`; ADR 0079, ADR 0092 | on the app's clock; serial; a missed tick dropped and logged; cron needs `CRON_TZ=` (Local and no zone refused) | core |
| HTTP/2 (h2 over ALPN) and h2c | not built (`h2` in `NextProtos` refused) | roadmap item 15 | | roadmap #15 (trigger: "an application served to browsers directly, without a proxy in front that speaks HTTP/2") |
| HTTP/3 | not built | roadmap item 31 | | roadmap #31 (trigger: "the standard library exposes QUIC, or ... HTTP/3 measurably helps") |
| gRPC beside HTTP | not built | roadmap item 16 | | roadmap #16 (trigger: "other services call an application over gRPC") |
| Prefork / `SO_REUSEPORT` | not built | roadmap item 25 | | roadmap #25 (Nice to have) |
| Service registration and discovery | not built | roadmap item 28 | | roadmap #28 (trigger: "services deployed where the platform does not resolve them by name") |
| Start-up log of settings | every `Options` field, default or given, one line each | `app.go:200-202` | | core |

## 15. Observability

| feature | bites name(s) | where | defaults / limits on by default | status |
|---|---|---|---|---|
| Observer hook | `Observer` (`Start`, `End(ctx, req, Outcome)`), `SocketObserver`, `Outcome` (`Status`, `Duration`, `Read`, `Written`, `Err`, `Panic`, `Panicked`, `Stack`, `Streamed`, `Upgraded`, `Abandoned`, `Route`), `Options.Observers` | `observer.go:34-78`; ADR 0051 | End is called when the request has really ended | core |
| Structured logging | `Options.Logger` (`*slog.Logger`), `Logger(ctx)`, `AddLogAttrs`, `Request.AddLogAttrs` | `logger.go:23`, `:63` | | core |
| Access log | `AccessLog` (6.5) | `accesslog.go:54` | | core |
| Prometheus metrics | `NewMetrics(MetricsOptions{Buckets, MaxSeries})`, `Router.ServeMetrics(path, m)`, `MetricsContentType` | `metrics.go:22-276`; ref `observability.md#metrics`; ADR 0060 | no dependency; text format 0.0.4; labels method, route pattern, code; `MaxSeries` 10,000 with `bites_metrics_dropped_total`; WebSocket gauges and counters; served behind a Router's policy | core |
| W3C trace context | `Options.TraceContext{On, Begin}`, `Trace`, `TraceID`, `SpanID`, `ParseTraceparent`, `TraceFrom`, `ContextWithTrace`, `Request.SetTrace` | `trace.go:14-308`; ADR 0059 | reads none by default; the core records no span | core |
| OpenTelemetry server spans | `otelbites.Tracing(Config{TracerProvider, Skip})` | `modules/otel`; ref `otel.md`; ADR 0063 | only the SQLSTATE of a database error on a 5xx span | module otel |
| OTel spans for SQL statements and job attempts | `otelpg.Statements(cfg)`, `otelpg.Jobs(cfg)` | `modules/otelpg`; ADR 0116 | no argument, no error text | module otelpg |
| OTel HTTP metrics, WebSocket metrics in OTel, trace restart at the edge | not built | roadmap item 12 | | roadmap #12 (trigger: "a deployment needs one of them") |
| Outbound call metric and client span | not built | roadmap "Reopened, not placed" `docs/roadmap.md:100` | | roadmap (unnumbered, roadmap.md:100) |
| pprof, expvar | not built as first-party endpoints; served through `stdhttp.Handle` | roadmap item 22 | | roadmap #22 (Nice to have) |
| Monitor dashboard (Fiber `monitor`) | none; bites serves no HTML page (ADR 0078) and its roadmap Not goal names "an admin UI" for views, not a metrics dashboard | `docs/research/framework-gap/fiber.md:265`, no disposition | | missing, not on roadmap |
| Health | `Options.Health` (6.17) | `health.go:32` | | core |
| SQL statement observer and slow-statement log | `pg.Observe(db, fn)`, `pg.Observer`, `pg.Event`, `Options` slow-statement log | `modules/pg`; ADR 0116 | | module pg |

## 16. Testing support

| feature | bites name(s) | where | defaults / limits on by default | status |
|---|---|---|---|---|
| In-memory test client on the engine path | `bitetest.New(t, app) *Client` (`Get`, `Post`, `Put`, `Patch`, `Delete`, `Head`, `PostForm`, `Do`, `WithHeader`, `Fresh`, `For`, `Cookies`, `Cookie`, `Shutdown`, `Close`, `WaitEnded`, `Conn`) | `bitetest/bitetest.go:178`, `bitetest/client.go:45-470`; ref `bitetest.md`; ADR 0027 | runs `app.Check` first, fails `t` on a refusal; serves over an in-memory connection through the real engine | core |
| Fluent assertions | `Response.Expect(status)`, `ExpectInvalid(locations...)`, `ExpectHeader`, `JSON[T](r)`, `Text`, `Get` | `bitetest/bitetest.go:354-470` | | core |
| Signed-in client | `ActingAs[T](c, sessions, value)` | `bitetest/client.go:130` | | core |
| Multipart in tests | `Form`, `FileField`, `File(name, data)` | `bitetest/request.go:25-43` | | core |
| WebSocket test client | `Client.Dial`, `TryDial`, `WS` (`Send`, `SendText`, `SendFragments`, `Ping`, `ReadText`, `ExpectClose`, `ExpectNothing`, ...), `Read[T](ws)` | `bitetest/websocket.go:27-502`; ADR 0074 | reads on its own goroutine, times out in real time | core |
| SSE test client | `Client.Events(target)`, `EventStream.Next/TryNext/Close` | `bitetest/events.go:18-158` | | core |
| Fake clock | `NewClock()`, `Clock.Advance`, `Settle` (waits for `Every` and `Cron` runs), `Pending`, `Next` | `bitetest/bitetest.go:54-106` | | core |
| Test key | `bitetest.Key()` | `bitetest/bitetest.go:114` | | core |
| API document golden | `bitetest.Document(tb, app, path)`, `DiffDocuments`, `UpdateEnv` (`BITETEST_UPDATE`) | `bitetest/document.go:21-117`; ADR 0075 | structural diff | core |
| Broker for multi-instance tests | `NewBroker()`, `Broker.Peer`, `Async`, `Settle`, `Fail`, `Gap`, `Limit` | `bitetest/broker.go:19-287` | | core |
| Store conformance suites (core stores) | `TestSessionStore`, `TestOwnerSessionStore`, `TestRateLimitStore`, `TestIdempotencyStore`, `TestBroker` | `bitetest/stores.go:43-955`, `bitetest/idempotency.go:26`; ADR 0086 | | core |
| Store conformance suites (cache) | `cachetest.TestStore`, `TestLock` | `modules/cache/cachetest` | | module cache |
| Store conformance suites (file storage) | `storagetest.TestStore`, `TestPutFile`, `TestPresigner` | `modules/storage/storagetest` | | module storage |
| net/http handler of the app (for httptest) | `stdhttp.Handler(app)` | `stdhttp/handler.go:48` | | core |
| Outbound HTTP fake | `httpclienttest.New(t)`, `Fake.Handle(pattern, replies...)`, `JSON`, `Status`, `Text`, `Hang`, `Lost`, `Refused`, `Reply.Times` | `modules/httpclient/httpclienttest` | an unexpected call fails the test | module httpclient |
| Database test helpers | `pgtest.Open(t)` (a schema of its own in `BITES_PG_URL`, dropped at the end), `Begin`, `Migrate`, `Check`, `CheckSeed`, `Insert`, `Rows`, `Exists`, `Missing`, `Statements` | `modules/pg/pgtest/pgtest.go:37`; ref `pg.md` | skipped, saying how, without `BITES_PG_URL`; starts no container | module pg |
| Job test helpers | `pgjobstest.Enqueued`, `RunDue` | `modules/pgjobs/pgjobstest` | | module pgjobs |
| JWT test tokens | `jwttest.Token(tb, secret, kid, claims)` | `modules/jwt/jwttest` | | module jwt |
| Cache test context | `cachetest.Context(t)` | `modules/cache/cachetest` | | module cache |
| Compile-fail tests of the API | programs under `testdata/compilefail` | `compilefail_test.go:16` | | core (repo practice) |

## 17. Storage, cache backends, database integration

| feature | bites name(s) | where | defaults / limits on by default | status |
|---|---|---|---|---|
| Postgres, SQL declared at package level and checked at start | `pg.Open(url Secret, Options)`, `Pool` (a Component: `Check` prepares every declared statement against the schema), `NewQuery[T]`, `Query.One/All`, `NewStatement`, `Statement.Exec/ExecOne`, `NewTable[T]` (`Insert`, `Update`, `Delete`), `Tx(ctx, db, TxOptions, fn)`, `ErrNotFound`, `ErrContention`, `ConstraintError` | `modules/pg`; ref `pg.md`; ADR 0099 | rows read into structs by name; constraint violations answered with their status; slow-statement log | module pg |
| Pagination (keyset and offset, client-chosen order from a list) | `NewFeed`, `NewPage`, `NewSortedFeed`, `NewSortedPage`, `Cursor`, `Asc`, `Desc`, `SortSpec` | `modules/pg` | a cursor that does not decode is a 400 naming `query.after` | module pg |
| Seeds and factories | `pg.Seed`, `SeedFunc`, `NewFactory[T]`, `Factory.Make/Insert` | `modules/pg` | | module pg |
| Schema reading | `pg.ReadSchema`, `Schema` | `modules/pg` | | module pg |
| ORM, chained query builder | none | ADR 0099 "What was rejected" (`docs/adr/0099-...md:80`, `:82`) | | not-goal (ADR 0099) |
| MySQL, SQLite (same declared statements) | not built | roadmap item 2 | | roadmap #2 (trigger: "an application on a database other than Postgres") |
| Redis client for the app's own keys | not built (the Redis modules take the app's `redis.UniversalClient`) | roadmap item 2 | | roadmap #2 (trigger: "one that keeps its own data in Redis") |
| Migration description | `migrate.Set`, `migrate.FS(name, fsys, dir)`, `migrate.Migration`, `migrate.Table`; a `Set` is a Component given to `App.Manage` | `migrate/migrate.go:36-52`; ref `migrate.md`; ADR 0098 | runs nothing itself | core |
| Migration runner | `pg.Pool.Migrate`, `pgmigrate.Run(ctx, db, sets...)` | `modules/pgmigrate`, `modules/pg` | each version in its own transaction under an advisory lock, checksum recorded, a changed migration refused; held to the TLA+ spec `specs/pgmigrate-run` | module pgmigrate |
| Cache backends | memory (`cache.NewMemory`), Postgres (`pgcache`), Redis/Valkey (`rediscache`) | modules | | module cache, module pgcache, module rediscache |
| Session, rate-limit, idempotency backends | `pgsession`, `redissession`, `pgratelimit`, `redisratelimit`, `pgidempotency`, `redisidempotency` | modules; ADR 0082, 0085, 0093, 0118 | every Redis change is one Lua script (ADR 0093) | module pgsession, module redissession, module pgratelimit, module redisratelimit, module pgidempotency, module redisidempotency |
| Generic key-value storage interface (Fiber `Storage`) | none as one interface; each concern has its own store interface (`SessionStore`, `limit.Store`, `idempotency.Store`, `cache.Store`, `realtime.Broker`, `storage.Store`) | | | core (per-concern interfaces) |
| File storage (local, S3, memory) | `modules/storage` (section 12) | ADR 0106 | | module storage |
| S3 credentials from an instance role, IRSA, web identity | not built (`storage.CredentialsFunc` written by the app) | roadmap item 13 sub-item | | roadmap #13 (trigger: "two applications write the same one") |

## 18. Jobs, queues, cron, scheduling, pub/sub

| feature | bites name(s) | where | defaults / limits on by default | status |
|---|---|---|---|---|
| In-process worker, interval, cron | `Worker`, `Every`, `Cron` Tasks given to `App.Manage` | `service.go:711`, `:787`, `cron.go:79`; ADR 0079, ADR 0092 | one instance each; cron spec must name its zone | core |
| Durable job queue | `pgjobs.New(db)`, `Queue.Kind[T](name, handle, KindOptions)`, `Kind.Enqueue(ctx, q, args, EnqueueOptions)` (in the caller's transaction), `Job.Complete(ctx, tx)`, `Job.Fence`, `Fail`, `Snooze`, `Queue.Cancel/Retry/Get/List/Counts/Prune/Pause/Resume/Work/Worker` | `modules/pgjobs`; ref `pgjobs.md`; ADR 0095 | lease 30 s with heartbeat, 10 workers, 20 attempts, timeout 1 min, poll 1 s, completed kept 24 h, failed 7 days; at least once; unique while waiting or running; a limit per limit key across instances; held to the TLA+ specs `pgjobs-lease`, `pgjobs-pause`, `pgjobs-limit` | module pgjobs |
| Cron once across instances | `Kind.Cron(spec, args)`, `Kind.Every(interval, args)` | `modules/pgjobs` | once per period across instances | module pgjobs |
| Job queue next steps (claim-and-run now by key, cancel by key, queue-wide limit, at-most-once kinds, coalescing) | not built | roadmap item 13 sub-item | | roadmap #13 (trigger: "an application whose work needs it") |
| River parity (DB clock, rescued job backoff, error history, bulk insert, retried completion write, idle spread, fast cancel, delete) | not built | roadmap item 14 | | roadmap #14 (trigger: "an application runs `pgjobs` on several instances or under load") |
| Pub/sub fan-out to sockets and listeners | `realtime.Topics.Publish`/`Listen`/`Subscribe`, `realtime.LocalBroker` | `realtime/topics.go:270-318` | at most once | core |
| Pub/sub between instances | Brokers `pgnotify`, `redisbroker`, `natsbroker` | section 13 | at most once, gap signal | module pgnotify, module redisbroker, module natsbroker |
| Typed consumers of a message queue (Kafka, NATS, RabbitMQ, cloud pub/sub) | not built | roadmap item 8 | | roadmap #8 (trigger: "an application consumes events another service publishes") |
| In-process event bus / domain events | none: a reaction to a change is a pgjobs Kind enqueued in the change's transaction | ADR 0112 | | not-goal (ADR 0112) |
| Email / mail sending | none | roadmap Not goals `docs/roadmap.md:92` | | not-goal (roadmap.md:92, no ADR) |

## 19. OpenAPI / docs

| feature | bites name(s) | where | defaults / limits on by default | status |
|---|---|---|---|---|
| OpenAPI 3.1 from the handler types | `Router.OpenAPI(path, Info{Title, Version, Description, Servers, SchemaName})`, `App.OpenAPIDocument()` | `router.go:337`, `openapi.go:35`, `:664`; ref `openapi.md`; ADR 0020, ADR 0069 | Input, rules, Providers' credentials (security schemes), middleware `Answers`, error statuses all stated; served behind the Router's policy | core |
| Operation description | `Summary`, `Description`, `Tag`, `Deprecated`, `OperationID`, `ErrorStatuses`, `ErrorStatus[T]`, `MediaType`, `SendsHeader[T]`, `Returns[T]`, `Undocumented` | `openapi.go:70-389` | **Refused:** two routes whose made operationIds a generator cannot tell apart (open question, roadmap `:109`) | core |
| Descriptions from doc comments | `bites-doc` writes `Descriptions` and `DeprecatedFields` methods; `-check` for staleness | `cmd/bites-doc/main.go:1-13`; ADR 0072 | | core (CLI) |
| Examples, defaults in the document | `example:"..."`, `default:"..."` tags | ref `input.md#example-tag` | a default for a JSON `Body` member refused (open question, roadmap `:108`) | core |
| Document held to a committed file | `bitetest.Document`, `DiffDocuments` | ADR 0075 | | core |
| Swagger UI, Scalar | `docsui.Mount(r, path, Config{UI, Version, CDN, ScriptIntegrity, StyleIntegrity, SpecURL, Title})`, `docsui.Page` | `modules/docsui`; ref `docsui.md`; ADR 0071 | pinned CDN version, CSP with no inline script | module docsui |
| Typed TypeScript client | `bites ts [-o path] [document.json]` | `cmd/bites/ts.go`; ref `tools.md#bites-ts`; ADR 0114 | refuses what it cannot type, all at once | core (CLI) |
| Agent access to routes, schema, docs | `bites mcp [-dir]` (MCP over stdio: `routes`, `route`, `schema`, `check`, `docs_search`, `docs_read`) | `cmd/bites/mcp.go`; ADR 0115 | | core (CLI) |
| Wire table | `App.WriteWireTable` | `wire.go:32` | | core |
| OpenAPI 3.0.3, YAML, tag descriptions, `externalDocs`, `x-`, callbacks, webhooks, OAuth 2 flows | not built | roadmap item 10 | | roadmap #10 (trigger: "a program that reads the document cannot read 3.1 JSON, or needs one of these") |
| Schema computed from the codec (Huma `SchemaProvider`) | not built (`JSONSchema` method and `JSONSchemaOf` exist) | roadmap item 3 | | roadmap #3 (trigger: "a type no method can describe") |
| Documentation site | `bites-site` renders the docs to static HTML | `cmd/bites-site/main.go`; ADR 0073 | not published yet (definition of finished) | core (CLI) |

## 20. Config, env, i18n, CLI, code generation, misc

| feature | bites name(s) | where | defaults / limits on by default | status |
|---|---|---|---|---|
| Typed configuration | `config.Load[T](Sources{Args, Env, Files})`, `config.Process()`, `File{Name, FS, Optional}`, `Error{Problems}`, `config.Secret` | `modules/config`; ref `config.md`; ADR 0080 | flags, env, dotenv, JSON and YAML files (no TOML); the same `validate` rules as an Input; every wrong setting in one error. Reads `internal/wire` (the one documented exception to ADR 0070) | module config |
| Env var exposure endpoint | not built | roadmap item 22 | | roadmap #22 (Nice to have) |
| i18n of framework messages and an app bundle | not built | roadmap item 30 | | roadmap #30 (trigger: "an application shows the framework's error messages to people in more than one language") |
| Wire naming policy | `Options.Naming`, `SnakeCase` (default), `CamelCase`, `NamingPolicy` | `naming.go:8-14`; ADR 0011 | | core |
| Project generator | `bites new [-auth] [-local path] <module> [dir]` | `cmd/bites/main.go`; ref `tools.md#bites-new`; ADR 0103 | writes main, app, an example resource with tests, migrations, a job queue, Dockerfile, `compose.yaml`, CI, AGENTS.md, CLAUDE.md and skills | core (CLI) |
| Generated app's built-in commands | `serve`, `web`, `work`, `openapi`, `schema`, `check`, `help` | `cmd/bites/templates/cli.go.tmpl`; ref `tools.md`; ADR 0113 | | core (CLI template) |
| Code generated from an IDL (Thrift, protobuf, `hz`) | none | roadmap Not goals `docs/roadmap.md:94` | `.proto` as a gRPC route's source is an open question | not-goal (ADR 0007) |
| Compile-time refusals through code generation | not built | "The definition of finished" `docs/roadmap.md:82` | trigger: "if refusing at start-up proves not enough" | roadmap (definition of finished, unnumbered) |
| Outbound HTTP client | `httpclient.New(Options{Timeout, MaxResponseBody, Retry, Transport, Log, Clock, IdempotencyHeader, NoTraceparent})`, `Client.Do`, `JSON[Out](c, req)`, `NewJSONRequest`, `Idempotent(ctx, bool)`, `Error{Sent, Reason, Attempts}`, `StatusError{Problem}` | `modules/httpclient`; ref `httpclient.md`; ADR 0097 | timeout 30 s and never none, body cap 10 MiB, retries off unless given, `traceparent` propagated | module httpclient |
| Reverse proxy, load balancing | not built | roadmap item 13 sub-item | | roadmap #13 (trigger: "an application fronts another service") |
| Release tooling | `release` (tags core then modules) | `cmd/release/main.go`; ADR 0070 | | core (CLI) |
| Public IDs | `NewID` (UUIDv7), `NewULID` | `id.go:29`, `:46`; ADR 0109 | on the app's clock | core |

## Features commonly found in Go frameworks: bites status

Each was grepped in the surface goldens and `docs/` before a "missing" was written. Compound entries are split where their parts differ.

| feature | status | citation |
|---|---|---|
| Regex route constraints | roadmap #18 | `docs/roadmap.md:62`; a `pattern:"..."` tag on a `path` field validates after the match (core, ref `input.md#pattern-tag`) |
| Route naming and reverse URL | core | typed, not named: `Route[In].URL(in)`, `route.go:49`, ADR 0107; `OperationID` names the operation (`openapi.go:389`) |
| Host routing | roadmap #13 | `docs/roadmap.md:52` (trigger: applications share one app by hostname) |
| Mount sub-app (bites in bites) | roadmap #18 | `docs/roadmap.md:62` ("an app mounted inside another") |
| Mount a net/http handler | core | `stdhttp.Handle`, `stdhttp/stdhttp.go:82`, ADR 0019 |
| bites as a net/http handler | core | `stdhttp.Handler`, `stdhttp/handler.go:48` |
| Trailing slash redirect | not-goal (ADR 0018) | `docs/roadmap.md:90` |
| Method override | not-goal (ADR 0078) | `docs/roadmap.md:93` |
| HEAD auto | core | `docs/guide/routing.md:90` |
| OPTIONS auto (`OPTIONS *`) | core | `app.go:959`, `routing_test.go:54` |
| OPTIONS auto per path | missing, not on roadmap | a path with no `OPTIONS` route is a 405 with `Allow`; preflights are answered by `CORS` (`cors.go:392`) |
| Custom 404/405 | core | no dedicated hook; app middleware sees the 404/405 `Response` (`docs/guide/middleware.md:89`); answers are problem+json (ADR 0012) |
| XML request/response | roadmap #29 | `docs/roadmap.md:73` |
| YAML request/response | roadmap #29 | `docs/roadmap.md:73` |
| TOML request/response | roadmap #29 | `docs/roadmap.md:73` |
| msgpack request/response | roadmap #29 | `docs/roadmap.md:73` |
| CBOR request/response | roadmap #29 | `docs/roadmap.md:73` |
| protobuf request/response | roadmap #29 | `docs/roadmap.md:73` |
| HTML templates / views | not-goal (ADR 0078) | `docs/roadmap.md:93` |
| Content negotiation | roadmap #29 | `docs/roadmap.md:73` ("an answer chosen by `Accept`") |
| Flash messages | not-goal (ADR 0078) | `docs/roadmap.md:93` |
| File download / attachment | core | `File.Attachment`, `file.go:88`, ADR 0043 |
| Range requests | core | single range on `File`/`Static`, `file.go:67-72`, ADR 0064; several ranges roadmap #12 |
| Static with embed.FS | core | `Static.FS`, `static.go:46-50`, ADR 0065 |
| SPA fallback | core | `Static.Fallback`, `static.go:63-69` |
| Directory browse | missing, not on roadmap | Fiber `Browse` recorded at `docs/research/framework-gap/fiber.md:251`, no disposition |
| Favicon | roadmap #22 | `docs/roadmap.md:66` |
| HTTP client | module httpclient | ADR 0097 |
| Reverse proxy | roadmap #13 | `docs/roadmap.md:52` ("a reverse proxy with balancers") |
| Load balancing | roadmap #13 | same sub-item as the reverse proxy |
| WebSocket compression | core | `Options.WebSocketCompression`, `decompress.go:210`, ADR 0040 |
| WebSocket subprotocols | roadmap #13 | `docs/roadmap.md:52` |
| SSE | core | `Events[T]`, `stream.go:136` |
| Socket.IO | roadmap #17 | `docs/roadmap.md:61` |
| HTTP/2 | roadmap #15 | `docs/roadmap.md:59`; `h2` refused in `TLS` (`run.go:259`) |
| h2c | roadmap #15 | `docs/roadmap.md:59` |
| HTTP/3 | roadmap #31 | `docs/roadmap.md:75` |
| autocert / ACME | roadmap #27 | `docs/roadmap.md:71`; `acme-tls/1` answered today (`run.go:259-262`) |
| Prefork | roadmap #25 | `docs/roadmap.md:69` (`SO_REUSEPORT`) |
| Unix socket | core | `ListenUnix`, `run.go:280`, ADR 0068 |
| PROXY protocol | core | `ProxyProtocol`, `proxies.go:566`, ADR 0058 |
| Graceful shutdown | core | `run.go:18-35`, ADR 0029 |
| Hooks: OnRoute | core | `UseEach` builder per route at Check, `register.go:247`; `App.Routes`, `register.go:297` |
| Hooks: OnListen | core | `Service.Start` after bind, `service.go:78`, ADR 0079 |
| Hooks: OnShutdown | core | `Service.BeforeShutdown`, `Service.Stop`, `service.go:78` |
| pprof | roadmap #22 | `docs/roadmap.md:66` (served today through `stdhttp.Handle`) |
| expvar | roadmap #22 | `docs/roadmap.md:66` |
| Prometheus | core | `NewMetrics`, `ServeMetrics`, `metrics.go:114`, ADR 0060 |
| OTel tracing | module otel | ADR 0063 |
| OTel metrics | roadmap #12 | `docs/roadmap.md:51` |
| Health / readiness | core | `Options.Health`, `health.go:32`, ADR 0052 |
| Monitor dashboard | missing, not on roadmap | Fiber contrib `monitor` at `docs/research/framework-gap/fiber.md:265`, no disposition |
| i18n | roadmap #30 | `docs/roadmap.md:74` |
| Env var exposure | roadmap #22 | `docs/roadmap.md:66` |
| Casbin / OPA | roadmap #13 | `docs/roadmap.md:52` |
| JWT verify | module jwt | ADR 0062 |
| JWT issue / refresh | roadmap #13 | `docs/roadmap.md:52` |
| PASETO | roadmap #24 | `docs/roadmap.md:68` |
| OAuth2 / OIDC login | missing, not on roadmap | only OAuth 2 in the API document is an open question (`docs/roadmap.md:107`) and roadmap #10's OAuth flows are the document's; no login flow |
| Basic auth | core | `BasicCredential`, `auth.go:63` |
| Key auth | core | `APIKey`, `policy.go:271`; `APIKeyCredential`, `auth.go:85` |
| Captcha | missing, not on roadmap | Fiber contrib `hcaptcha` at `docs/research/framework-gap/fiber.md:269`, no disposition |
| WAF (Coraza) | missing, not on roadmap | Fiber contrib `coraza` at `docs/research/framework-gap/fiber.md:266`, no disposition |
| Circuit breaker | roadmap (unnumbered, roadmap.md:100) | "Reopened, not placed", left of `modules/httpclient` with its trigger |
| Load shedding | core | `limit.Concurrency`, `limit/concurrency.go:141`, ADR 0091 |
| Response cache | roadmap #9 | `docs/roadmap.md:48` |
| ETag | core | `etag.go:51-74`, ADR 0089 |
| Early data (425) | roadmap #25 | `docs/roadmap.md:69` |
| Deprecation in the API document | core | `Deprecated()`, `openapi.go:124`; `RouteInfo.Deprecated`, `register.go:203` |
| Deprecation / Sunset headers sent | missing, not on roadmap | the framework sends no header by design; the documented way is a `UseEach` function reading `RouteInfo.Deprecated` (`openapi.go:119-120`) |
| Pagination helper | module pg | `NewFeed`, `NewPage`, sorted variants; a query-reading paginate middleware is roadmap #23 (`docs/roadmap.md:67`) |
| Body dump | roadmap #7 | `docs/roadmap.md:46` ("bodies dumped up to a bound") |
| Request/response logging redaction | core | `Secret`/`Key` print `[secret]` (`secret.go:45-96`), `AccessLogOptions.Path` (`accesslog.go:9`); field choice roadmap #7 |
| Encrypt cookie | roadmap #23 | `docs/roadmap.md:67`; sessions are sealed already and `Sealer[T]` seals any value (core, `seal.go:126`) |
| Session store: cookie | core | sealed cookie, `SessionOptions.Store` nil, `session.go:70` |
| Session store: memory (server side) | missing, not on roadmap | no exported memory `SessionStore` in any surface golden |
| Session store: Redis | module redissession | ADR 0093 |
| Session store: Postgres | module pgsession | ADR 0082 |
| Session store: others (Memcached, Mongo, SQLite, ...) | missing, not on roadmap | roadmap item 2 names other SQL databases for `pg`'s statements, not session stores |
| Storage backends (Fiber-style generic KV) | core (per-concern interfaces) | `SessionStore`, `limit.Store`, `idempotency.Store`, `cache.Store`; Postgres and Redis implementations are modules |
| Testcontainers-style helpers | module pg | `pgtest.Open` gives each test its own schema in `BITES_PG_URL` and drops it (`modules/pg/pgtest/pgtest.go:37`); it starts no container (`bites new` writes a `compose.yaml`) |
| Job queue | module pgjobs | ADR 0095 |
| Cron | core | `Cron`, `cron.go:79`, ADR 0092; once across instances `pgjobs` `Kind.Cron` |
| Pub/sub in process (Topics, LocalBroker) | core | `realtime/topics.go:32`, `realtime/broker.go:194` |
| Pub/sub across instances | module pgnotify, module redisbroker, module natsbroker | ADR 0081, ADR 0117, ADR 0094; typed queue consumers are roadmap #8 |
| Email / mail sending | not-goal (roadmap.md:92, no ADR) | maintainer decision 2026-12-03 |
| File storage (S3) | module storage | ADR 0106 |
| Migrations (description) | core | `migrate` package, ADR 0098 |
| Migrations (runner) | module pgmigrate | `pgmigrate.Run`, `pg.Pool.Migrate`, ADR 0098 |
| ORM / query builder | not-goal (ADR 0099) | ADR 0099 "What was rejected" |
| Validation library | core | `validate` tags parsed by bites (ADR 0021); the go-playground package itself is a not-goal (`docs/roadmap.md:89`) |
| OpenAPI generation | core | `Router.OpenAPI`, `router.go:337`, ADR 0020, ADR 0069 |
| Swagger UI | module docsui | ADR 0071 (also Scalar) |
| Code generation CLI | core (CLI) | `bites new`, `bites ts`, `bites mcp`, `bites-doc` (`cmd/bites`, `cmd/bites-doc`), ADR 0103, 0114, 0115, 0072 |

## What bites has that frameworks usually do not

| trait | where | citation |
|---|---|---|
| A route that states no policy does not compile: routes exist only on a `Router` from `app.Public()` or `app.Require(policy, ...)`; `app.Get` and `app.Require()` are compile errors, and a Router can be closed further, never opened | `router.go:46-64`; `testdata/compilefail/route-on-app`, `require-no-policy` | ADR 0102 |
| A handler with no error return does not compile against the route methods | `testdata/compilefail/handler-without-error` | ADR 0009 |
| Registration returns every mistake at once, each naming the route, the field and the `file:line` of the call; `ListenAndServe`, `Serve` and `bitetest.New` call `Check` first; each refusal message is a row of a refusal table test | `router.go:362-433`, `refusal.go:19`, `refusal_*_test.go` (11 files) | ADR 0007 |
| Refusals that say what to change: an unknown tag key with "did you mean query?", a tag another framework reads (`binding`, `minLength`) told the bites spelling, a misspelled query key answered with the nearest declared one | ref `input.md` refusal table; `form.go:269` | ADR 0077 principle 1 |
| One typed Input struct is routing, decoding, the 400 naming the field (`path.id`, `body.lines[2].qty`, `form.cover`) and the OpenAPI document | ref `input.md`; `openapi.go` | ADR 0010, ADR 0020, ADR 0069 |
| Rules as `validate` tags in go-playground's words but parsed at Registration: an unknown word, a rule unfit for the type, a regex outside the RE2/ECMA-262 common subset are refused before the first request, and each rule is stated in the document | ref `input.md#rule-tags` | ADR 0021 |
| Presence is a type: `Opt[T]`, `Null[T]`, `Opt[Null[T]]` for PATCH; pointers refused in Inputs | `presence.go` | ADR 0041 |
| The response comes only from the return value; status is a type (`Created[T]`, `SeeOther`), several answers are `OneOf2/3/4` checked by the compiler | `output.go`, `oneof.go` | ADR 0009, ADR 0013 |
| Every error answer is problem+json with wire names and the request ID, including the router's 404/405 and the engine's 413/431/500; no HTML page ever | `problem.go`; ref `errors.md` | ADR 0012, ADR 0078 |
| Limits on by default and impossible to switch off (a negative limit panics): head, fields, body, JSON depth, timeouts, connections, WebSocket message, queue and budgets, upload memory | `app.go:42-115` | ADR 0024 |
| Nothing pooled reaches user code (Input, its strings, body slices, context, Socket) | | ADR 0008 |
| Allocation and idle-memory budgets held by tests: 2 allocations a typed JSON request, a row in ADR 0003 for each opt-in feature | `budget_test.go:182`, `:194`; `*_budget_test.go` | ADR 0003 |
| Own HTTP/1.1 engine, standard library only, no `net/http` in the core; strict parser against request smuggling; idle connections parked on epoll | ADR 0005, ADR 0006, ADR 0045 | |
| No proxy trusted by default; `Forwarded`-style headers that carry no address refused as the address header | `proxies.go:16` | ADR 0025 |
| Middleware placement checked: CORS on a group is refused because the router would answer the preflight 405 first; `RequestID` must be first | `middlewareinfo.go:39-99` | ADR 0048, ADR 0032 |
| Middleware and Providers state what they answer and ask, so the API document lists a middleware's 401/429/503 and a Provider's security scheme per route | `MiddlewareInfo.Answers`; ref `openapi.md` | ADR 0069 |
| Typed reverse URLs built from the route's own Input type, and signed URLs checked before decoding | `route.go:49`, `route.go:103`, `signed.go` | ADR 0107, ADR 0101 |
| Sessions changed by `Set`/`Clear` and saved by the framework after the handler, sealed with AES-256-GCM, `__Host-` cookie by default, sliding refresh and revoke-others with an owner store | `session.go` | ADR 0056 |
| Secrets and keys that print `[secret]` in every formatter, logger and JSON encoder | `secret.go` | |
| Typed WebSockets with no user read loop, a broadcast framed once and shared, a slow reader closed rather than buffered, heartbeats on one timer wheel, origin check on by default | `websocket.go`, `realtime/` | ADR 0035 to ADR 0039, ADR 0046 |
| Health and readiness tied to shutdown: readiness fails first for `ShutdownDelay`, WebSocket close spread over `GoAwaySpread` | `health.go`, `run.go` | ADR 0029, ADR 0052 |
| Components migrated, checked and started after the bind and stopped in reverse; `pg.Pool.Check` prepares every declared SQL statement against the live schema before the first request | `service.go:134`; `modules/pg` | ADR 0079, ADR 0099 |
| TLA+ specs of every rule kept by several actors, each calibrated with planted bugs, a conformance test against the real code and a mutation per plant: `idempotency`, `concurrency-limiter`, `cache-lock`, `pgjobs-lease`, `pgjobs-pause`, `pgjobs-limit`, `pgmigrate-run` | `specs/README.md` | ADR 0096 |
| Store conformance suites in `bitetest`, so a third-party session, rate-limit, idempotency or broker store is held to the same contract | `bitetest/stores.go` | ADR 0086 |
| An in-memory test client that runs the real engine path and `app.Check`, with a fake clock that the app, its Tasks and its stores all read | `bitetest/` | ADR 0027 |
| The API document held to a committed file by a structural diff | `bitetest.Document` | ADR 0075 |
| Outbound client whose every failure says whether the request was sent, and that never retries a sent non-idempotent request | `modules/httpclient` | ADR 0097 |
| Job queue claimed under a lease with a heartbeat and a claim token fencing late finishers, jobs enqueued and completed in the caller's transaction | `modules/pgjobs` | ADR 0095 |
| Cron that refuses a schedule without a time zone | `cron.go:35-45` | ADR 0092 |
| Agent-facing tooling: `bites new` writes AGENTS.md, CLAUDE.md and skills; `bites mcp` serves routes, schema, readiness and the docs of the version in use; `go doc` examples compile as tests | `cmd/bites`; ADR 0103, ADR 0115 | ADR 0077 |
| The exported surface held to a golden file per package, and every exported name required to have a reference heading | `surface_test.go:38`, `docs_test.go` | ADR 0050 |
| A typed TypeScript client generated from the document that refuses what it cannot type | `bites ts`, ADR 0114 | |
