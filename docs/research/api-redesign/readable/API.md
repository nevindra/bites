# The readable API: the whole public surface

Written on 2026-12-03 against the working tree at `7f6480f`, as the target that every later wave implements before v0.1.0. It settles the six owner decisions of [`sweep.md`](sweep.md) and the R-items of [`../readability.md`](../readability.md); the reasons, the alternatives and the evidence are in [`decisions.md`](decisions.md) (D1 to D16), the order of the work in [`waves.md`](waves.md), and the six programs written on it in `readable/<app>/`. Nothing here is built.

**How to read an entry.** Each line is `signature`: what it does, the library whose shape it follows, and a status. "Kept" means the name and signature stay as in `testdata/surface/`. "Changed from X" means the name stays or replaces X with a new shape. "New" means it does not exist today. Names that leave are listed at the end of each package under **Removed**, each with what replaces it, so the surface golden of every package can be checked against this page line by line. The import path is `github.com/nevindra/bites`; modules keep their paths under `modules/`.

**What never changes in this redesign.** The handler is `func(ctx context.Context, in In) (Out, error)`; the response comes only from the return value (with the one stated bend of D10 for a session's cookie); every route states a policy or that it is public, now by construction (D3); a client error is problem+json naming the wire location; nothing pooled reaches user code; the core imports the standard library only and never `net/http`; a typed JSON request costs 2 allocations (the slab and the context, `budget_test.go:186`).

## 1. The Input: where a value comes from, and its rules

An Input is a plain struct. Each field says where it comes from with **one source tag** or **its field name**, and what it must hold with **rule tags**. Registration (the first call to `App.Check`, which `ListenAndServe`, `Serve` and `bitetest.New` make) reads every tag once, compiles the same decoding plan the sections compile today (offsets, decoders, constraints) and refuses every mistake with the file and line of the route. Nothing is read per request. This is Huma's input shape (`path:"id"`, `query:"limit"`, a `Body` field) with go-playground/validator's rule words, which both blind models wrote unprompted (D1, D2).

### Sources

| Field | Comes from | Wire location in a 400 | Status |
|---|---|---|---|
| `ID int64 \`path:"id"\`` | the `{id}` wildcard; a wildcard with no field, or a field with no wildcard, is refused | `path.id` | changed from a field of a `Path` section |
| `Limit int \`query:"limit"\`` | one query parameter; `query:"tags,comma"` reads one comma-separated value into a slice | `query.limit` | changed from a field of a `Query` section; `,comma` changed from a `CommaSeparated` method |
| `Token string \`header:"X-Token"\`` | one header, by its canonical name | `header.X-Token` | changed from a `Header` section |
| `Theme string \`cookie:"theme"\`` | one cookie | `cookie.theme` | changed from a `Cookie` section |
| a field named `Body` | the request body: JSON for a struct, slice or map (members named by their `json` tag, else the app's naming policy), or read as its type says (`Raw[T]`, `BodyReader`, `Upload`) | `body.title`, `body.lines[2].qty` | kept |
| a field named `Form` | a urlencoded body, or multipart when it holds a `FormFile`; members named by a `form:"name"` tag, else the naming policy | `body.file` | kept (wave 3), member tag `form` new |
| an untagged field of a provided type (`User User`, `Session bites.Session[Login]`) | the Provider of that type (D4) | none | kept |
| an embedded struct | its fields join the Input with their own tags (a shared `RoomPath`, `pg.FeedQuery`) | as its fields | kept |

A source name is always written: `query:""` is refused. Any other untagged field is refused ("Join.Room has no source: give it a path, query, header or cookie tag, name it Body or Form, or provide its type with app.Provide"). On a top-level Input field, a tag key that is not one of `path`, `query`, `header`, `cookie`, `default`, `validate`, `pattern`, `example` is refused with the nearest key (`querry` names `query`), which closes the silent `wire:` tag the sweep found (S4). Inside a Body or a Form, `json` or `form`, `validate`, `pattern` and `example` are read, `db` and `gorm` are left alone for shared types, and a source tag is refused ("a Body member takes its name from json, not query").

### Rules

| Tag | Meaning | Status |
|---|---|---|
| `validate:"min=1,max=200"` | a string's length in characters, a slice's or map's count, a number's value; inclusive | changed from `Length`, `Range`, `Items`, `Members` methods |
| `validate:"len=26"` | an exact length or count | new |
| `validate:"gt=0,lt=1"` | exclusive bounds on a float (an integer's is `min` or `max` with the next integer, as today) | changed from `ExclusiveMin`, `ExclusiveMax` |
| `validate:"multipleof=0.01"` | a number's step | changed from `MultipleOf` |
| `validate:"oneof=draft published"` | the values a string or integer may hold, space-separated | changed from a `Values` method on the type |
| `validate:"email"`, `url`, `uri`, `uuid`, `hostname`, `ipv4`, `ipv6`, `ip` | a checked format | changed from a `Format` method |
| `validate:"unique"` | a slice holds no value twice | changed from `Unique` |
| `validate:"max=10,dive,min=1,max=32"` | rules after `dive` apply to each element | new (go-playground's word) |
| `validate:"readonly"` | a Body member a client may not send (a 400 naming it); in a union, a variant only the server sends | changed from `ServerOnly` |
| `validate:"accept=image/png image/jpeg,maxsize=5MiB"` on a `FormFile` | the sniffed media types allowed and the largest size; the route's `MaxBody` is derived from them | changed from `Accept` and `MaxSize` methods on a wrapper type |
| `validate:"width=64-4096,height=64-4096"` on a `FormFile` | an image's pixel bounds | changed from `Dimensions` |
| `pattern:"^[a-z0-9-]+$"` | a regular expression in the RE2 and ECMA-262 subset, checked at Registration | changed from a `Pattern` method |
| `default:"50"` | the value of an absent query, header, cookie or form field, decoded by the field's own decoder and checked against its rules at Registration | changed from a `Defaults() map[string]string` method |
| `example:"ada@example.com"` | an example for the API document | changed from an `Example` method |
| `// Title is the note's title.` and `// Deprecated: use X` | the field's description and deprecation, read by `bites-doc` | changed from `Descriptions` and `DeprecatedFields` maps |

A field is required unless it is an `Opt[T]` or has a `default`. `validate:"required"` and `validate:"omitempty"` are refused with that sentence. A rule on an `Opt[T]` applies to the value when it is set. Refused at Registration, naming the field and the tag: an unknown rule word, with the nearest one (`mx` names `max`); `gte` and `lte` (write `min` and `max`); a rule that does not fit the field's type (`email` on an int, `maxsize` on a string, `dive` on a scalar); a malformed argument (`max=abc`, `maxsize=5Mb`); `min` above `max`; a pattern outside the subset; an `accept` type the sniffer cannot recognise; a `FormFile` without `maxsize`; a `default` on an `Opt`, on a path field or in a Body; a `default` its own rules refuse. Every rule compiles to the `wire.Constraint` the decoders check today, attached to the field instead of the type.

**What stays on a type, because it is the type's meaning, not a field's rule:** `UnmarshalText` and `UnmarshalJSON` (a type that parses and checks itself, the standard library's way: its error is the 400's message), `Discriminator() string` on a tagged union, `JSONSchema() JSONSchema` on a type that writes its own JSON (ADR 0076). A `pg.Sort[P]` field keeps its sort list on the type, because the same list drives the SQL (D1).

**Cross-field rules** are one method on the Input or on any struct that decodes:

- `func (in *Booking) Validate() error`: runs after decoding succeeds and before the handler, on the Input the framework holds (the slab, so the pointer receiver costs nothing). Changed from a value receiver.
- `func Invalid[F any](field *F, format string, args ...any) error`: a 400 entry for the field `field` points to, located by its offset in the Input (`bites.Invalid(&in.Body.End, "must be after body.start")`). Changed from `Invalid(location, message string)`, whose string location nothing checked.
- `func InvalidAt(location, format string, args ...any) error`: a 400 entry by wire location, for a handler or Provider that finds a field wrong after a lookup; a location the route's Input does not have is logged as a warning and fails a `bitetest` test. New.

## 2. Package bites

### The app and starting it

- `func New(opts ...Options) *App`: an app with no routes, serving `/livez` and `/readyz` (public, listed in the start-up log). Zero or one `Options`; two are refused. Shape: `fiber.New(fiber.Config{...})`, `http.Server{...}`. Changed from `New(opts ...Option)` with 22 `With*` functions.
- `type Options struct`: the app's settings; a zero field is the safe default, written in its doc comment and in the start-up log. New. Fields:
  - `Logger *slog.Logger`: nil is `slog.Default()`. Changed from `WithLogger`.
  - `Clock Clock`: nil is the real clock; every Component and module reads `bites.Now(ctx)`. Changed from `WithClock`.
  - `Limits Limits`: a zero field is its default (ADR 0024); a value that switches a limit off is refused. Changed from `WithLimits`.
  - `TrustedProxies TrustedProxies`: zero trusts no proxy. Changed from `WithTrustedProxies`.
  - `Health Health`: zero serves `/livez` and `/readyz`; `Health{Off: true}` serves neither. Changed from `WithHealth`; `Off` new.
  - `Naming NamingPolicy`: the wire names of untagged Body and Form members; nil is `SnakeCase`. Changed from `WithNaming`.
  - `Compression *Compression`: nil is off (ADR 0031); `&Compression{}` is gzip from 1 KiB. Changed from `WithCompression` and `WithGzip`.
  - `Decompression []Decoder`: the codings every route decodes; a route's `Decompress` replaces it. Changed from `WithDecompression`.
  - `Observers []Observer`: called at the start and end of every request. Changed from `WithObserver`.
  - `ErrorMapper func(error) *StatusError`: the answer of an error type the application does not own. Changed from `WithErrorMapper`.
  - `TraceContext TraceContext`: how W3C trace context is read. Changed from `WithTraceContext`.
  - `WebSocketOrigins []string`, `AnyWebSocketOrigin bool`: the origins every WebSocket route accepts. Changed from `WithAllowOrigins`, `WithAllowAnyOrigin`.
  - `WebSocketCompression *WebSocketCompression`: nil is off. Changed from `WithWebSocketCompression`.
  - `RejectUnknownQueryKeys bool`: a query key no field names is a 400 on every route. Changed from `WithRejectUnknownQueryKeys`.
  - `Types []TypeInfo`: how a type of another package is described or decoded. Changed from `WithTextFormat`, `WithJSONSchema`.
  - `ShutdownGrace time.Duration`: how long a drain may take after the context ends; 0 is 25 s. New (was the `grace` argument of `Run`).
  - `ShutdownDelay time.Duration`: readiness fails and serving goes on for this long before the listener closes. Changed from `WithShutdownDelay`.
  - `ComponentTimeout time.Duration`: the longest a Component's `Check`, `Migrate` or `Close` may take; 0 is 30 s. Changed from `WithServiceTimeout`.
  - `GoAwaySpread time.Duration`, `NoParking bool`. Changed from `WithGoAwaySpread`, `WithoutParking`.
  - `AuthRealm string`: the realm a Basic challenge names; empty is the app's OpenAPI title. Changed from `AuthOptions.Realm`.
- `type TypeInfo struct`: one registration of `Options.Types`. New.
- `func TextFormat[T any](format string) TypeInfo`: `T` decodes from text and is described as a string of that format. Changed from `WithTextFormat`.
- `func JSONSchemaOf[T any](s JSONSchema) TypeInfo`: the schema of a type that writes its own JSON. Changed from `WithJSONSchema`.
- `func (a *App) Use(mw ...Middleware)`: middleware for every route, in the order given, wherever the call sits (D5). Shape: chi, echo, gin `Use`. Kept; the order rule and the "after the first route" refusal are removed.
- `func (a *App) UseEach(build func(r RouteInfo) (Middleware, error))`: a middleware built for each route. Kept, with no order rule.
- `func (a *App) Provide[T, D any](fn func(ctx context.Context, d D) (T, error))`: makes `T` available to Inputs, Policies and other Providers (D4). Shape: uber/fx `fx.Provide(NewUser)`. Changed from `Provide(fn func(ctx, Request, D) (T, error))`.
- `func (a *App) Manage(components ...any)`: gives the app what has a lifetime: it is migrated, checked, run and closed around serving, in the order given and in reverse (D9). A value with none of the facets below is refused at the call, naming it. Shape: Sonnet's blind `Manage`, uber/fx `Lifecycle`. Changed from `Service(s Service)` and the hand-wired `Migrations()`, `Service()`, `go broker.Run` and `OnState` of every store.
- `func (a *App) Public() *Router`: a Router whose routes anyone may call. New (D3).
- `func (a *App) Require(p Policy, more ...Policy) *Router`: a Router whose routes run every given policy, in order, before decoding. Giving no policy is a compile error. New (D3).
- `func (a *App) Check() error`: runs Registration for the whole app and returns every mistake at once, each with the file and line of the call that made it; nothing is started. Later calls return the first result. New (Opus's blind `App.Check`).
- `func (a *App) ListenAndServe(ctx context.Context, addr string, opts ...ListenOption) error`: Check, migrate, check and run the Components, listen on `addr`, serve until `ctx` is done, drain within `ShutdownGrace`, then stop the Components in reverse. It installs no signal handler (ADR 0029): `main` passes `signal.NotifyContext`. Returns nil after a clean drain. Shape: `http.ListenAndServe`, `srv.Shutdown(ctx)`. Changed from `Run(ctx, grace, serve ...func() error)` with `Listen`, `ListenTLS`, `ListenUnix`.
- `func (a *App) Serve(ctx context.Context, ln net.Listener, opts ...ListenOption) error`: the same on a listener the caller made (a Unix socket, a systemd socket). It may be called for several listeners with one `ctx`: the Components start before the first serves and stop after the last returns (ADR 0068). Shape: `http.Server.Serve`. Changed from `Serve(ln, opts...)` and `ServeTLS`.
- `type ListenOption`: a setting of one listener. Kept.
- `func TLS(cfg *tls.Config) ListenOption`: serve TLS with `cfg`. New (was `ListenTLS`, `ServeTLS`).
- `func ProxyProtocol() ListenOption`: read the PROXY protocol header from a trusted proxy. Kept.
- `func ListenUnix(path string, perm fs.FileMode) (net.Listener, error)`: a Unix socket with its mode set, for `Serve`. Changed from `App.ListenUnix`.
- `func (a *App) Routes() []RouteInfo`: every route, after Check. Kept.
- `func (a *App) OpenAPIDocument() ([]byte, error)`: the API document, after Check. Kept.
- `func (a *App) WriteWireTable(w io.Writer) error`: every Input field's wire name, for review. Kept.
- `type Limits struct`, `type Health struct{ Live, Ready string; Off bool }`, `type TrustedProxies struct`, `type Compression struct`, `type WebSocketCompression struct`, `type TraceContext struct`, `type NamingPolicy func(goName string) string`, `func SnakeCase(goName string) string`, `func CamelCase(goName string) string`: kept (Health gains `Off`).
- `type Certs struct`, `func LoadCerts(certFile, keyFile string) (*Certs, error)`, `Certs.GetCertificate`, `Certs.Reload`, `Certs.Set`, `var ErrNoCertFiles`: a reloadable certificate for `TLS`. Kept.
- `var ErrServerClosed`: what `Serve` returns for an app already stopped. Kept.

**Removed:** `Option`, `WithAllowAnyOrigin`, `WithAllowOrigins`, `WithClock`, `WithCompression`, `WithDecompression`, `WithErrorMapper`, `WithGoAwaySpread`, `WithGzip`, `Gzip`, `WithHealth`, `WithJSONSchema`, `WithLimits`, `WithLogger`, `WithNaming`, `WithObserver`, `WithRejectUnknownQueryKeys`, `WithServiceTimeout`, `WithShutdownDelay`, `WithTextFormat`, `WithTraceContext`, `WithTrustedProxies`, `WithWebSocketCompression`, `WithoutParking` (all fields of `Options`); `App.Run`, `App.Listen`, `App.ListenTLS`, `App.ListenUnix`, `App.ServeTLS` (`ListenAndServe`, `Serve`, `TLS`); `App.Shutdown`, `App.Close` (the context ends serving); `App.SetReady` (readiness is the AND of the Components' `Ready`); `App.Service`, `Service` (`Manage`, `Task`); `App.Clock` (`bites.Now(ctx)`); `App.Get` and every route method on `App`, `App.Group`, `App.Policy`, `App.Public()` as a scope switch, `App.Static`, `App.OpenAPI`, `App.ServeMetrics`, `App.WebSocket`, `App.Handle` (all on `Router`); `Group` (`Router`).

### Routers and routes

- `type Router struct`: where routes are added; the only way to get one is `App.Public` or `App.Require`, so a route that states no policy does not compile (D3). A nil Router panics at the call, naming it. New.
- `func (r *Router) Get[In, Out any](pattern string, h func(context.Context, In) (Out, error), opts ...RouteOption) Route[In]`: a GET route; `Out` decides the answer. Shape: echo, gin, chi, Huma. Changed from `App.Get` and `Group.Get` (same signature).
- `Post`, `Put`, `Patch`, `Delete`, `Head`, `Options`: the same for their method. Changed from `App` and `Group` methods.
- `func (r *Router) Handle[In, Out any](method, pattern string, h func(context.Context, In) (Out, error), opts ...RouteOption) Route[In]`: any other method. Changed from `App.Handle`.
- `func (r *Router) WebSocket[In, Out, Msg any](pattern string, h func(context.Context, In, *Socket[Out]) (Inbox[Msg], error), opts ...RouteOption) Route[In]`: a WebSocket route; the handshake's Input is decoded before the upgrade. Changed from `App.WebSocket` with `Inbox[Out, Msg]` (D12).
- `func (r *Router) Group(prefix string) *Router`: the same policies, middleware and Providers under a path prefix. Shape: chi `Route`, gin and echo `Group`. Changed from `Group(prefix, opts...)`.
- `func (r *Router) Require(p Policy, more ...Policy) *Router`: a Router whose routes also run these policies, after the ones it already has. Shape: chi `With`. New.
- `func (r *Router) Use(mw ...Middleware)`: middleware for this Router's routes and the Routers made from it, after the app's. Changed from `Group.Use`.
- `func (r *Router) UseEach(build func(r RouteInfo) (Middleware, error))`: kept from `Group.UseEach`.
- `func (r *Router) Provide[T, D any](fn func(ctx context.Context, d D) (T, error))`: a Provider for this Router's routes; one for a type the app also provides replaces it here, and Check logs each replacement with both lines. Changed from `Group.Provide` and `Group.Override`.
- `func (r *Router) Static(prefix string, s Static, opts ...RouteOption)`: files from an `fs.FS`. Changed from `App.Static`.
- `func (r *Router) OpenAPI(path string, info Info, opts ...RouteOption)`: serves the API document. Changed from `App.OpenAPI`.
- `func (r *Router) ServeMetrics(path string, m *Metrics, opts ...RouteOption)`: serves Prometheus text. Changed from `App.ServeMetrics`.
- `type Route[In any] struct`: a registered route, kept to build its links. Kept.
- `func (r Route[In]) URL(in In) string`: the route's path with `in`'s path fields escaped in and its set query fields appended; an empty path value panics, naming the route and the field (a handler panic is a logged 500). Shape: gorilla/mux `Route.URL`, Opus's blind `Route.URL(in)`. Changed from `URL(fill func(*In)) (string, error)`.
- `func (r Route[In]) Info() RouteInfo`: the method, the pattern and the operation id. New.
- `type RouteInfo struct`: kept. `type Static struct`, `type Info struct`, `type Server struct`: kept.

**Removed:** `Group` and its methods; `Options(opts ...RouteOption)` (a `[]RouteOption` and `opts...` do it); `Public() RouteOption`, `Policy[D]`, `Provide[T, D]`, `Override[T, D]` as route options (Routers and `Provide` methods).

### Route options

- `type RouteOption func(*routeConfig)`: a setting of one route, given last to a route method. Kept.
- `func Use(mw ...Middleware) RouteOption`: middleware for this route only, after the Router's. Kept.
- `func UseEach(build func(r RouteInfo) (Middleware, error)) RouteOption`: kept.
- `func MaxBody(n int64) RouteOption`, `func BodyTimeout(d time.Duration) RouteOption`, `func MaxInFlight(n int) RouteOption`, `func MaxParts(n int) RouteOption`, `func MaxMessage(n int) RouteOption`: the route's limits. Kept.
- `func Timeout(d time.Duration) RouteOption`: the handler's context ends after `d` and the route answers 503 (and states it in the document). Changed from a `Middleware` (S22).
- `func AcceptUnknownMembers() RouteOption`, `func RejectUnknownQueryKeys() RouteOption`, `func AcceptUnknownQueryKeys() RouteOption`: kept.
- `func Decompress(decoders ...Decoder) RouteOption`: kept.
- `func AllowOrigins(origins ...string) RouteOption`, `func AllowAnyOrigin() RouteOption`: a WebSocket route's origins. Kept.
- `func ErrorStatuses(statuses ...int) RouteOption`: error statuses the handler may answer, for the document. Kept.
- `func ErrorStatus[T any](status int) RouteOption`: an error type that answers `status` on this route (`ErrorStatus[pg.Violation](409)`). Kept.
- `func Returns[T any]() RouteOption`: a type a handler returning an interface may return. Kept.
- `func SendsHeader[T any](name, description string) RouteOption`, `func MediaType(media string) RouteOption`: kept.
- `func Summary(s string) RouteOption`, `func Description(s string) RouteOption`, `func Tag(names ...string) RouteOption`, `func OperationID(id string) RouteOption`, `func Deprecated() RouteOption`, `func Undocumented() RouteOption`: kept.

### Policies

- `type Policy struct`: a check run before the Input is decoded; a nil error allows, an error is the answer. Made only by the constructors below. Changed from `Policy[D](fn)` as a `RouteOption`.
- `func Allow[D any](fn func(ctx context.Context, d D) error) Policy`: `fn` decides with the provided `D` (one provided type, `Request`, or an unnamed struct of several). `bites.Allow(isAdmin)` with `func isAdmin(ctx context.Context, u User) error`. Shape: Sonnet's blind `Require(fn)`. Changed from `func(ctx, Request, struct{ User User }) error` (D4).
- `func Authenticated[T any]() Policy`: allows when the Provider of `T` answers; its error (a 401) otherwise. Changed from the empty `signedIn` function every app wrote, and from T7's `Requires[T]`.
- `func APIKey(header string, key Secret) Policy`: allows when `header` equals `key`, compared in constant time over hashes, else 401; documented as an apiKey scheme. An empty key is refused. Shape: both blind models. New (T8's `KeyAuth`).
- `func BearerToken(token Secret) Policy`: the same for `Authorization: Bearer`. Both blind models. New.
- `func SignedURL(s *Signer) Policy`: allows a request whose `expires` and `signature` sign its method, path and query and have not expired; a present but bad or expired signature is a 403; no signature is an absent credential. Changed from `SignedBy(s) RouteOption`.
- `func AnyOf(p Policy, more ...Policy) Policy`: allows when one allows, trying in order. A policy whose credential is absent (its error wraps `ErrNoCredential`) passes to the next; any other refusal is the answer at once, so a bad signature never falls back to the token. With every credential absent, the first one's answer. Shape: Sonnet's blind `Any`. New.
- `var ErrNoCredential`: wrapped by a policy's or credential's error when the request carries no credential of its kind. New.

**Removed:** `Policy[D](fn) RouteOption`, `App.Policy`, `Group.Policy`, `Public() RouteOption`, `SignedBy`, `CustomAuth`, `AnyAuth`, `AuthProvider`, `AuthOptions`, `SecurityScheme`, `BasicAuth`, `BearerAuth`, `APIKeyAuth`, `var ErrInvalidCredentials` (`Unauthorized(...)`).

### Providers, credentials and the request view

- A Provider is any `func(ctx context.Context, d D) (T, error)` given to `App.Provide` or `Router.Provide`. `D` is one provided type, `Request`, a credential type below, or an unnamed struct of several whose fields are those or tagged `header`, `cookie` or `query` fields; a named type is one dependency and an unnamed struct is a bundle. A field `Opt[T]` of a bundle is absent when `T`'s Provider fails with `ErrNoCredential`. It runs once per request that asks for `T`, never for one that does not, and its value fills a slot fixed at Registration. Refused: a type nothing provides (naming the field and suggesting `app.Provide`), two Providers of one type in one scope, a cycle, a `T` that is an unnamed struct. Changed (D4).
- `type Request struct`: the read-only request view a Provider, Policy or middleware may ask for: `Method`, `Path`, `RawQuery`, `Host`, `Scheme`, `Header`, `Headers`, `Cookie`, `ClientAddr`, `RemoteAddr`, `PublicHost`, `PublicPrefix`, `PublicURL`, `RequestID`, `VerifiedChains`, `AppendLogAttrs`. Kept.
- `Request.SetRequestID`, `Request.SetTrace`, `Request.AddLogAttrs`: for middleware. Kept.
- `type BearerCredential string`: provided by the framework from `Authorization: Bearer`, absent is a 401 wrapping `ErrNoCredential` with the challenge; a Provider that asks for it documents an http bearer scheme. `func (a *Auth) User(ctx context.Context, tok bites.BearerCredential) (User, error)`. New (replaces `BearerAuth`).
- `type BasicCredential struct{ User, Password string }`: the same for Basic. New (replaces `BasicAuth`).
- `type APIKeyCredential string`: a credential read from the `header` or `cookie` its bundle field's tag names, documented as an apiKey scheme: `func(ctx context.Context, d struct{ Key bites.APIKeyCredential \`header:"X-API-Key"\` }) (Client, error)`. New (replaces `APIKeyAuth`).

### Sessions

- `func NewSessions[T any](app *App, o SessionOptions) *Sessions[T]`: cookie sessions holding a `T`. It provides `Session[T]` and `T` to the app (a request whose session holds no `T` is a 401 wrapping `ErrNoCredential` for whoever asks for `T`), and documents its cookie as the app's apiKey scheme, so the cookie name is written once. Shape: alexedwards/scs `scs.New()`, typed. Changed from `NewSessions(o)` plus a hand-written `Provide(sessions.Load)` and `CustomAuth` with the cookie name repeated (I73).
- `type SessionOptions struct`: `Keys []Key`, `Store SessionStore` (nil keeps the session sealed in its cookie, ADR 0056), `MaxAge`, `RefreshAfter`, `Cookie` (default `__Host-session`), `Domain`, `Path`, `SameSite`, `NotSecure`. Changed (`Keys` are `Key`).
- `type Session[T any] struct`: the request's session, an untagged Input field. New per request, never pooled. Kept.
- `func (s Session[T]) Get() (T, bool)`: the value and whether the session holds one. Shape: scs `Get`, comma-ok. Changed from the `Value` field.
- `func (s Session[T]) Set(v T)`: stores `v` under a new session id (no fixation, so a sign-in cannot forget to renew); the store is written and the cookie set after the handler returns, whatever its answer type (D10). Shape: scs `Put` with `RenewToken` folded in, as both blind models wrote. Changed from `Renew(ctx, v) (SetCookie, error)` and `Save`.
- `func (s Session[T]) Clear()`: deletes the session from the store and expires the cookie, after the handler. Changed from `Clear(ctx) (SetCookie, error)`.
- `func (s Session[T]) IsNew() bool`, `func (s Session[T]) StoreID() string`: kept.
- `func (s Session[T]) RevokeOthers(ctx context.Context) (int, error)`: ends every other session of the same owner now. Kept.
- `func (s *Sessions[T]) RevokeOwner(ctx context.Context, owner string) (int, error)`: kept.
- `type SessionStore interface`, `type OwnerSessionStore interface`: kept.

**Removed:** `Sessions.Load` as a public Provider (registered by `NewSessions`), `Session.Value`, `Session.Renew`, `Session.Save`, `SessionKeyLen`.

### Values in an Input or an answer

- `type Opt[T any] struct`: a value that may be absent; absent is distinct from zero and from null; an unset Opt in an answer is omitted, as an SQL argument it is NULL. Shape: `sql.Null[T]`. Kept, with `Get() (T, bool)`, `IsSet`, `Or(def T) T`, `Set(v T)`, `Ptr() *T`, `String`, `GoString`, `Some[T](v T) Opt[T]`, `OptOf[T](p *T) Opt[T]`.
- `type Null[T any] struct`, `func NonNull[T any](v T) Null[T]`, `Get`, `IsNull`, `String`, `GoString`: a JSON value that may be null. Kept.
- `type FormFile struct`: one uploaded file of a `Form`. Changed: `FileName string` (the client's, informative), `ContentType string` (sniffed from the bytes, the one to trust; was `Sniffed`), `DeclaredType string` (the client's claim; was `ContentType`), `Size int64`. The `Name` field is removed.
- `func (f FormFile) Open() (io.ReadSeekCloser, error)`: the bytes, the handler's until it returns. Shape: `multipart.FileHeader.Open`. Kept.
- `func (f FormFile) Ext() string`: the extension of the sniffed type (".png"). New (Opus's blind program).
- `type Upload struct`, `func (u Upload) NextPart() (Part, error)` (returns `io.EOF` after the last), `type Part struct`, `Part.Read`, `var ErrUploadClosed`, `var ErrPartClosed`: a streamed multipart Body. Shape: `multipart.Reader.NextPart`. Changed from `Each` and `Next` (S7).
- `type BodyReader struct`, `BodyReader.Read`, `type Raw[T any] struct`, `Raw.Bytes`, `type RawJSON[T any] struct`, `MarshalJSON`, `UnmarshalJSON`, `var ErrDecodedTooLarge`: kept.
- `type OneOf2[A, B any]`, `OneOf3`, `OneOf4` with `A(v)`, `B(v)`, `C(v)`, `D(v)`, `Value() any`: a typed answer of several kinds. Kept.
- `type Date struct` with `DateOf`, `NewDate`, `ParseDate`, `AddDays`, `After`, `Before`, `Compare`, `Day`, `Equal`, `In`, `IsZero`, `Month`, `Year`, `Sub`, `String`, `AppendText`, `MarshalText`, `UnmarshalText`, `var ErrInvalidDate`: a calendar date. Kept.
- `type IfMatch struct`, `Check`, `Present`, `UnmarshalText`: an `If-Match` header field (`header:"If-Match"`). Kept.
- `type Header map[string][]string`, `Add`, `Set`: kept.

**Removed:** `NonEmpty`, `PositiveInt`, `PositiveInt64` (`validate:"min=1"`); `Dimensions` (the `width` and `height` rules); `Upload.Each`, `Upload.Next`.

### Answers

A plain `T` is 200 with `T` as JSON. A wrapper says another status, its headers and cookies; each is a struct literal with named fields (Huma's output structs, the shape both blind models wrote for a 201). A handler never holds a writer.

- `type OK[T any] struct{ Body T; ETag ETag; Header Header; Cookies []SetCookie }`: 200 with headers. Kept.
- `type Created[T any] struct{ Body T; Location string; ETag ETag; Header Header; Cookies []SetCookie }`: 201; `Location` is built with `route.URL(in)`; an empty Location on a route that documents one is a logged 500 naming the route. Kept (D6).
- `type Accepted[T any] struct`: 202, the same fields. Kept.
- `type NoContent struct{ Header Header; Cookies []SetCookie }`, `type NotModified struct`: kept.
- `type SeeOther struct`, `type Redirect struct`, `type RedirectPermanent struct`: a redirect with its `Location`. Kept.
- `type File struct` with `FileBytes`, `FileFS`, `FileOpen`, `FileRoot`: a file answering its own Range and conditional requests. Kept.
- `type Bytes struct{ Body []byte; ContentType string; ... }`, `type Text struct`: kept.
- `type Stream struct{ ContentType string; Write func(ctx context.Context, w *StreamWriter) error; ... }`: a streamed answer; an empty `ContentType` is refused at the first answer, as `Bytes` is. Changed: `ContentType` field new, the type left the `Header` map (S13).
- `type StreamWriter`, `var ErrStreamClosed`: kept.
- `type Events[T any] struct{ Run func(ctx context.Context, e EventSender[T]) error; Done func(); Header Header; Cookies []SetCookie }`: Server-Sent Events. Changed: the field `Send` is renamed `Run` (S30).
- `type EventSender[T any]`, `Send(v T) error`, `SendEvent(ev Event, v T) error`, `Comment(text string) error`, `type Event struct{ ID, Name string; Retry time.Duration }`, `var ErrBadEvent`, `var ErrClientGone`: kept.
- `type SetCookie struct`, `type SameSite`, `Lax`, `Strict`, `NoSameSite`: the zero cookie is the safe one (HttpOnly, Secure, Lax). Kept.
- `type ETag struct`, `func ETagOf(version string) ETag`, `func WeakETagOf(version string) ETag`, `func ETagOfBody() ETag`: kept.
- `type Response struct` with `NewResponse`, `Status`, `SetStatus`, `Header`, `HeaderValues`, `SetHeader`, `AddHeader`, `ContentType`, `SetBody`, `Size`, `Streaming`: the value a middleware sees and returns. Kept.

**Removed:** `CreatedAt` (`Created{Location: route.URL(in)}`), `Problem(status, detail) Response` (a middleware returns an error, S11).

### Errors

- `type StatusError struct{ Status int; Message string }`, `Error()`: an error that is its own answer. Kept.
- `func NotFound(format string, args ...any) *StatusError`: a 404 problem+json with the message as detail. Shape: `fmt.Errorf`, echo `NewHTTPError`, both blind models. Changed from `NotFound(message string)`. The same change for `BadRequest`, `Unauthorized` (with the route's challenge), `Forbidden`, `MethodNotAllowed`, `Conflict`, `Gone`, `PreconditionFailed`, `PreconditionRequired`, `PayloadTooLarge`, `UnsupportedMediaType`, `UnprocessableEntity`, `TooManyRequests`, `RequestTimeout`, `InternalServerError`, `NotImplemented`, `BadGateway`, `ServiceUnavailable`, `GatewayTimeout`, and `NewError(status int, format string, args ...any)`.
- `func (e *StatusError) WithCode(code string) *StatusError`: a machine-readable `code` member, stated in every route's problem schema. New (S12).
- `func (e *StatusError) WithHeader(name, value string) *StatusError`: kept.
- `func WithMembers[T any](e *StatusError, members T) *StatusError`: typed extra members, declared with `ErrorStatus[T]`. Kept.
- `type HasStatus interface{ HTTPError() *StatusError }`: a module's error states its answer (`pg.ErrNotFound` is a 404). Kept.
- `type FieldError struct{ Location, Message string }`, `type MalformedError struct`, `Is`, `type LinkError struct`, `type RegistrationError struct`, `type CloseError struct`: kept.
- `type RegistrationErrors []*RegistrationError`: every mistake `Check` found, each with its line; `Error()` lists them one per line. New.

**Removed:** `StatusError.With(name string, value any)` (`WithCode` or `WithMembers`), `Invalid(location, message string)` (now `Invalid[F]` and `InvalidAt`).

### Middleware

- `type Middleware interface{ Serve(ctx context.Context, req Request, next Next) (Response, error) }`: wraps a route; returns an error to refuse (the same problem+json as a handler). Shape: a gRPC unary interceptor; `Next` is a value so a middleware costs no allocation (S24). Kept.
- `type MiddlewareFunc func(...)`, `type Next struct`, `Next.Call(ctx) Response`, `type Describer interface{ Describe() MiddlewareInfo }`, `type MiddlewareInfo struct{ Name string; Answers []int; Place Placement }`, `type Placement`, `AnyScope`, `AppOnly`, `NotOnApp`, `func Wrap(inner Middleware, fn ...) Middleware`: kept.
- `func RequestID(opts ...RequestIDOptions) Middleware`, `type RequestIDOptions struct`, `func RequestIDFrom(ctx) string`: kept; it states the new placement `First`, so placing it after another middleware is refused instead of costing an allocation in silence. Changed: `const First Placement` is new (S22).
- `func SecurityHeaders(opts ...SecurityHeadersOptions) Middleware`, `type SecurityHeadersOptions struct`, `DefaultCSP`, `DefaultPermissionsPolicy`: kept.
- `func CORS(o CORSOptions) Middleware`, `type CORSOptions struct`: app only, by its placement. Kept.
- `func CSRF(o CSRFOptions) Middleware`, `type CSRFOptions struct`: kept.
- `type Decoder interface`, `type Encoder interface`, `func GzipDecoder() Decoder`, `func GzipEncoder() Encoder`, `MinCompressSize`: kept.

**Removed:** `Timeout(d) Middleware` (a route option), `Problem`.

### Observing: logs, traces, metrics

- `func Logger(ctx context.Context) *slog.Logger`: the request's logger. Kept.
- `func AddLogAttrs(ctx context.Context, attrs ...slog.Attr)`: attributes for the access log line of this request, from a handler. New (S23).
- `func Cause(ctx context.Context) error`: why the request's context ended. Kept.
- `type Observer interface{ Start; End }`, `type Outcome struct`, `type SocketObserver interface`: kept.
- `func AccessLog(opts ...AccessLogOptions) Observer`, `type AccessLogOptions struct`: kept.
- `func NewMetrics(opts ...MetricsOptions) *Metrics`, `type Metrics struct` (`Start`, `End`, `SocketOpened`, `SocketClosed`, `SocketPongMissed`, `WriteTo`), `type MetricsOptions struct`, `MetricsContentType`, `BuiltinMetrics`, `BuiltinOpenAPI`: kept.
- `type Trace struct`, `TraceID`, `SpanID`, `ParseTraceparent`, `TraceFrom`, `ContextWithTrace`, `Trace.Child`, `Trace.Sampled`, `Trace.Traceparent`, `Trace.AppendTraceparent`, `TraceID.String`, `SpanID.String`: kept.

### WebSockets

- `type Socket[Out any] struct`, `Send(v Out) error`, `Close(status uint16, reason string) error`, `Context() context.Context`: the handle a WebSocket handler gets; the framework owns the read loop (ADR 0035). Kept.
- `type Inbox[Msg any] struct{ OnMessage func(ctx context.Context, m Msg) error; OnMalformed func(ctx context.Context, raw []byte, err error) error; OnClose func(info CloseInfo) }`: what to do with what a client sends; the handler's `s` is in scope of the callbacks. A message that breaks `Msg`'s rules closes with 1007 naming the field. Changed from `Inbox[Out, Msg]` whose callbacks took the socket again (S29, D12).
- `type SendOnly = Inbox[struct{}]`: the answer of a socket the client only listens on. New.
- `type CloseInfo`, `type CloseCause`, `CauseClient`, `CauseClientFault`, `CauseHandlerError`, `CauseLost`, `CausePongTimeout`, `CauseQueueFull`, `CauseServer`, `CauseShutdown`, `CloseNormal`, `CloseGoingAway`, `CloseInvalidData`, `ClosePolicyViolation`, `CloseMessageTooBig`, `CloseInternalError`, `CloseServiceRestart`, `CloseTryAgainLater`, `CloseUnsupportedData`, `DefaultWebSocketCompressionMinSize`, `ErrSocketClosed`, `ErrSendQueueFull`, `ErrMalformedMessage`: kept.

### Components and background work

A Component is any value given to `App.Manage` with one or more of these methods, found by assertion as `io.WriterTo` is (D9). At start the app runs, in `Manage` order: every `Migrate` (one Migrator per app), every set of every `Migrations`, every `Check`, then every `Run` in its own goroutine; then it listens. `/readyz` is the AND of every `Ready`. At stop it drains, cancels the `Run` contexts in reverse, waits for them, then calls every `Close` in reverse.

- `type Runner interface{ Run(ctx context.Context) error }`: runs until `ctx` ends; an error before that stops the app with the Component's name. New.
- `type Checker interface{ Check(ctx context.Context) error }`: a start-up check (a database reachable, every declared statement fits the schema, a storage directory writable). New.
- `type Readier interface{ Ready() bool }`: feeds `/readyz`. New (replaces `SetReady` and `OnState`).
- `type Migrator interface{ Migrate(ctx context.Context, sets ...migrate.Set) error }`: runs the migration sets (a `*pg.Pool`). New.
- `type MigrationSource interface{ Migrations() migrate.Set }`: a set to run (a store's tables, the app's own set). New.
- `type MigrationTarget interface{ MigrationSource; MigrationTarget() Migrator }`: a store's tables are in a second database, whose pool it returns (nil is the app's own). New 2026-12-15.
- `type SecondaryDatabase interface{ Component; SecondaryMigrator() Migrator }`: a second database (`pool.Secondary()`), which runs the sets of the targets that name it and is never the app's Migrator. New 2026-12-15.
- `io.Closer`: closed after serving.
- `type Task struct`, `Task.Run`: a Component made by the functions below. Changed from `Service`.
- `func Every(name string, interval time.Duration, fn func(ctx context.Context) error, opts ...EveryOptions) Task`: an in-process task on every instance, not durable; its errors are logged with its name. Shape: robfig/cron `@every`. Kept (returns `Task`).
- `type EveryOptions struct{ AtStart bool }`: kept.
- `func Cron(name, spec string, fn func(ctx context.Context) error) Task`: an in-process schedule read in the spec's `CRON_TZ=` zone, required; a durable one is a `pgjobs` kind's `Cron`. Kept (returns `Task`).
- `func Worker(name string, run func(ctx context.Context) error) Task`: one long-running loop. Kept (returns `Task`).
- `func ScheduledAt(ctx context.Context) time.Time`: the time a run was due. Kept.

**Removed:** `Service` and its fields, `App.Service`.

### Secrets, keys, signing and sealing

- `type Secret struct`: a value that prints as `[secret]` in `%v`, logs and JSON; read with `Reveal`. A struct with an unexported field, so `string(s)` does not compile. Changed from `config.Secret string` (T17, I103).
- `func NewSecret(s string) Secret`, `func (s Secret) Reveal() string`, `String`, `GoString`, `Format`, `LogValue`, `MarshalJSON`, `MarshalText`, `UnmarshalText`: new in the core.
- `type Key [32]byte`: a 32-byte key, decoded by `UnmarshalText` (and `config.Load`) from 64 hex characters or base64; a wrong length or all zeros is an error naming the setting. New (T17).
- `func ParseKey(s string) (Key, error)`: the same for a string. New.
- `func NewSigner(keys ...Key) *Signer`: signs links; the first key signs, every key checks. Changed from `keys ...[]byte`.
- `func (s *Signer) SignURL[In any](route Route[In], in In, expires time.Time) (string, error)`: a link to `route` with `in`'s path and query and an expiry. Changed from `SignURL(route, fill func(*In), expires)`.
- `func NewSealer[T any](purpose string, keys ...Key) *Sealer[T]`, `Seal(v T, expires time.Time) (string, error)`, `Open(ctx, text) (T, error)`, `ErrSealExpired`, `ErrSealInvalid`, `SealMaxLen`: kept (keys are `Key`).

**Removed:** `Signer.Sign(method, path, query, expires)` (unexported, I72), `SignKeyLen`, `SealKeyLen`, `SessionKeyLen` (a `Key` is 32 bytes).

### Ids and time

- `func NewID(ctx context.Context) uuid.UUID`, `func NewULID(ctx context.Context) ULID`, `type ULID [16]byte` with `ParseULID`, `ULIDOf`, `AppendText`, `Compare`, `IsZero`, `MarshalText`, `UnmarshalText`, `Scan`, `Value`, `String`, `UUID`, `ErrInvalidULID`: kept.
- `func Now(ctx context.Context) time.Time`: the app's clock. Kept.
- `type Clock interface{ Now() time.Time; AfterFunc(d time.Duration, f func()) Timer }`, `type Timer`: kept until the `synctest` probe of wave 0 decides (D16).
- `func SniffMediaType(r io.Reader) (string, io.Reader, error)`, `func SniffedTypes() []string`: kept.

### The API document

- `type JSONSchema struct`, `type JSONProperty struct`, `JSONSchema.Check`: kept.

## 3. Package bitetest

Tests read as sentences, bound to the test at `New` (Laravel's `AssertInvalid`, httpexpect's chain, `httptest.NewServer`), with `Do` kept as the primitive every method is built on (D15).

- `func New(t testing.TB, app *bites.App) *Client`: runs `app.Check` (failing `t` with every mistake), starts the managed Components, serves over the in-memory connection and stops at cleanup. The client keeps cookies and sends `Sec-Fetch-Site: same-origin` as a page's own fetch does. Shape: `httptest.NewServer`, both blind models' `bitetest.New`. Changed from `Start(tb, app) *Server`.
- `type Client struct`: changed (it is what `Server` and `Client` were).
- `func (c *Client) Get(target string) *Response`, `Delete(target string)`, `Head(target string)`: one request. New.
- `func (c *Client) Post(target string, body any) *Response`, `Put`, `Patch`: `body` sent as JSON, nil sends none. New.
- `func (c *Client) PostForm(target string, f Form) *Response`: urlencoded, or multipart when `f` holds a `File`. Shape: `http.Client.PostForm`. New.
- `type Form map[string]any`, `func File(name string, data []byte) FileField`, `type FileField struct`: form values. Changed from `File struct`.
- `func (c *Client) Do(r Request) *Response`, `type Request struct`: the primitive. Kept.
- `func (c *Client) WithHeader(name, value string) *Client`: a client sending this header on every request and sharing the cookies; an empty value removes it. Shape: resty `SetHeader`. New.
- `func (c *Client) Fresh() *Client`: another client on the same app with no cookies and no headers. New.
- `func (c *Client) For(t testing.TB) *Client`: the same client bound to a subtest. New.
- `func (c *Client) Cookie(name string) (Cookie, bool)`, `Cookies() []Cookie`, `type Cookie struct`: kept.
- `func ActingAs[T any](c *Client, s *bites.Sessions[T], v T) *Client`: a client whose session holds `v`. Changed from `ActingAs(srv, ...)`.
- `type Response struct{ Status int; Header bites.Header; Body []byte }`: kept.
- `func (r *Response) Expect(status int) *Response`: fails the test with the status and the body when it differs. Shape: httpexpect `Status`, both blind models. New.
- `func (r *Response) ExpectInvalid(locations ...string) *Response`: fails unless the answer is a 400 problem+json whose `errors` name every location. Shape: Laravel `AssertInvalid`. New.
- `func (r *Response) ExpectHeader(name, value string) *Response`: new.
- `func (r *Response) Get(name string) string`, `Text() string`: kept.
- `func JSON[T any](r *Response) T`: decodes the body, failing the bound test. Changed from `JSON[T](tb, r)`.
- `func (c *Client) Dial(target string) *WS`, `TryDial(target string) (*WS, *Response)`: a WebSocket. Changed from `Server.DialWS(WSRequest)`.
- `func (ws *WS) Send(v any)`, `SendText`, `SendBinary`, `SendFragments`, `Ping`, `Pong`, `Close`, `Leave`: kept (`Send` was `SendJSON`).
- `func Read[T any](ws *WS) T`: the next data frame decoded as `T`. New (replaces `ReadJSON(v any)`).
- `func (ws *WS) ExpectClose(code uint16) string`, `ExpectEOF`, `ReadText`, `ReadPing`, `ReadClose`, `TryRead`: kept.
- `func (ws *WS) ExpectNothing()`: fails if a frame arrives before the quiet period ends. Changed from `Quiet` and `Pending` (one wait, S39).
- `type Frame struct`, `type FrameKind`: one frame. Changed from `Message`, `Kind`.
- `func (c *Client) Events(target string) *EventStream`, `EventStream.Next() Event` (skipping comments), `TryNext`, `Close`, `type Event struct`: changed from `Server.OpenEvents`; `Next` no longer returns the opening comment.
- `func (c *Client) Shutdown()`: runs the app's drain as a SIGTERM would. New (both blind models).
- `func NewClock() *Clock`, `Advance`, `AfterFunc`, `Next`, `Now`, `Pending`: kept until D16.
- `func Key() bites.Key`: a fixed key for tests. New.
- `func NewBroker() *Broker`, `Peer`, `Async`, `Settle`, `Gap`, `Fail`, `FailSubscriptions`, `Limit`, `Subscriptions`, `Accepts`, `Publish`, `Subscribe`: kept.
- `func Document(tb testing.TB, app *bites.App, path string)`, `func DiffDocuments(before, after []byte) ([]string, error)`: kept.
- `TestBroker`, `BrokerSuite`, `TestSessionStore`, `TestOwnerSessionStore`, `OwnerSessionSuite`, `TestRateLimitStore`, `TestIdempotencyStore`: the store conformance suites. Kept.

**Removed:** `Start`, `Server` and its `Do`, `Dial`, `DialWS`, `TryDialWS`, `OpenEvents`, `Read`, `WaitEnded`, `Close`, `Client` methods on `Server`; `WSRequest`; `WS.ReadJSON`, `WS.Quiet`, `WS.Pending`, `WS.Read`, `WS.ReadData`, `Message`, `Kind`; `Response.JSON(v any)`.

## 4. Package realtime

Kept from wave 3, with the brokers as Components.

- `func NewTopics[Out any](prefix string, broker Broker, o TopicsOptions[Out]) *Topics[Out]`: a family of topics keyed by a string. Kept.
- `type TopicsOptions[Out any] struct{ GapNotice func(key string) Out; Resolve func(key string, v Out) (Out, bool); MaxPayload int; Log *slog.Logger }`: kept.
- `Topics.Publish(key string, v Out) error`, `PublishLocal`, `Subscribe(key string, s *bites.Socket[Out]) error`, `SubscribeUnless`, `Unsubscribe`, `Events(key string) (bites.Events[Out], error)`, `Listen(key string, fn func(Out)) (stop func(), err error)`, `Keys`, `Len`: kept.
- `type Broker interface{ Publish; Subscribe; Accepts }`, `type BrokerReadiness interface{ Listening() bool }`, `type Subscriber struct`, `type PayloadError struct`: kept; a broker added with `Manage` feeds `/readyz` through `Ready` (it implements `bites.Readier`).
- `func NewLocalBroker() *LocalBroker`: one process. Kept.
- `func NewSocketOwners(name string, broker Broker, o SocketOwnersOptions) *SocketOwners`, `SocketOwners.Add[Out]`, `Close`, `Len`, `type SocketOwnersOptions struct`: kept.

## 5. Packages limit, idempotency, migrate, stdhttp

- `limit.NewRate(o RateOptions) *Rate`, `Rate.Allow(ctx, key string) error` (a 429 with `Retry-After`), `Rate.Serve`, `Rate.Describe`, `type RateOptions struct{ Name string; Limit int; Period time.Duration; Burst int; Key func(bites.Request) string; MaxKeys int; Store Store }` (nil `Store` counts in memory): kept. Shape: `x/time/rate`.
- `limit.NewConcurrency`, `Concurrency`, `ConcurrencyOptions`, `ConcurrencyStats`, `Store`, `Take`, `Decision`: kept.
- `idempotency.New(o Options) bites.Middleware` and its `Store`, `Claim`, `Completion`, `Entry`, `Token`, `State`, `Answer`, `Header`, `Options`: kept.
- `func migrate.FS(name string, fsys fs.FS, dir string) Set`: the numbered `.sql` files of `dir` in `fsys`; a missing or empty directory panics with the caller's line. Shape: goose `SetBaseFS` with a directory, golang-migrate `iofs.New(fs, dir)`. Changed from `FS(name, fsys)` after a hand-written `fs.Sub`.
- `type Set struct` (`Behind`, `Check`, `Version`, `Migrations`), `type Migration struct`, `Checksum`: kept; `Set.Migrations() Set` makes a set a Component. Changed (the method is new).
- `func stdhttp.Handle(r *bites.Router, pattern string, h http.Handler, opts ...bites.RouteOption)`: mounts a `net/http` handler with a `ServeMux` pattern, method included ("GET /metrics"); a pattern with no method mounts every method. Changed from `Mount`, `MountGroup`, `MountMethods` (S41).
- `func stdhttp.Methods() []string`: kept. `func stdhttp.Handler(app *bites.App) http.Handler`: removed on 2026-12-23, after this overhaul ([ADR 0019](../../../adr/0019-plain-http-handlers-are-a-slow-path.md)).

## 6. modules/auth (new)

Sign-in as one call, what Laravel's `auth.Attempt` is (R3). The module owns the decoy check, the rehash and the per-email limit, and its doc comment lists each; the session stays in the handler (`in.Session.Set`), so the cookie is still the visible part of the answer.

- `type Email string`: an email address that trims, lower-cases and checks itself as it is decoded (`UnmarshalText`), 3 to 254 characters, documented as `format: email`; sign-up and sign-in store and look up the same form. New.
- `type Options[A any] struct`: `Find func(ctx context.Context, email Email) (A, string, error)` (the account and its hash; `pg.ErrNotFound` or any `HasStatus` 404 when none), `SetHash func(ctx context.Context, a A, hash string) error` (a stronger hash after a sign-in), `PerEmail *limit.Rate` (required: limits are on by default), `Hasher *password.Hasher` (nil is the module's default parameters). New.
- `func New[A any](o Options[A]) *Accounts[A]`: refuses a nil `Find`, `SetHash` or `PerEmail` with the caller's line. New.
- `func (a *Accounts[A]) Attempt(ctx context.Context, email Email, password string) (A, error)`: takes one try from the email's limit (a 429), finds the account, checks the password (an unknown email is checked against a decoy, so it takes as long), answers the same 401 for a wrong password and an unknown email, and stores a stronger hash when the stored one is weak (a failure to store is logged as a warning and the sign-in succeeds). New.
- `func (a *Accounts[A]) Hash(ctx context.Context, password string) (string, error)`: the hash to store at sign-up. New.
- `var ErrInvalidCredentials`: the 401 of a failed attempt. New (moved from the core).

## 7. modules/config

- `func Load[T any](src Sources) (T, error)`: fills `T` from the sources, then from `default` tags, then checks `validate` tags; every missing or malformed setting is listed at once by its variable name. Pure: it reads only `src` (ADR 0080). Shape: caarlos0/env with `env` tags. Changed from `Load[T](opts ...Option)`.
- Fields are read by tag: `env:"DATABASE_URL"` (required unless `default` or `Opt[T]`), `default:":8080"`, `validate:"..."`, and `flag:"listen"` for a field also read from `-listen`. A field with no `env` and no `flag` tag is refused. Changed from names derived from the field with a prefix.
- `type Sources struct{ Env []string; Args []string; Files []File }`: what `Load` reads; a zero field reads nothing. New.
- `func Process() Sources`: `os.Environ()` and `os.Args[1:]`. New.
- `type File struct{ FS fs.FS; Name string; Optional bool }`: a `.env`, JSON or YAML file read before the environment. Changed from `File`, `OptionalFile`, `EnvFile`, `OptionalEnvFile`, `SecretFiles`.
- `type Error struct`, `type Problem struct`: kept.
- `type Secret = bites.Secret`: an alias for programs that only import config. Changed.

**Removed:** `Option`, `Env`, `Flags`, `Logger`, `EnvFile`, `OptionalEnvFile`, `File` as an option, `OptionalFile`, `SecretFiles`, `Secret` as a string type, the `Defaults()` method.

## 8. modules/pg and pg/pgtest

- `func Open(url bites.Secret, o Options) *Pool`: a pool that connects in its `Check` (a malformed URL or a database that is down fails start, naming the setting), runs migration sets as the app's `Migrator`, checks every declared statement against the schema, and closes last. Shape: `sql.Open`, `pgxpool.New`. Changed from `Open(ctx, url, opts) (*pgxpool.Pool, error)`, `Service`, `Check`.
- `type Pool struct`: a `DB` and a Component (`Check`, `Migrate`, `Close`, `Ready`). New.
- `type DB interface`, `type Options struct`, `type TxOptions struct`, `type Isolation`, `func Tx(ctx, db DB, opts TxOptions, fn func(tx DB) error) error`: kept. Shape: pgx `BeginTxFunc`.
- `func NewQuery[T any](sql string) *Query[T]`, `One`, `All`: kept. Shape: sqlc `:one`, `:many`.
- `func NewStatement(sql string) *Statement`, `Exec(ctx, db, args...) (int64, error)`: kept.
- `func (s *Statement) ExecOne(ctx context.Context, db DB, args ...any) error`: `ErrNotFound` (a 404) when no row changed, an error when more than one did. New (S10).
- `func NewTable[T any](name string) *Table[T]`, `Insert`, `Update`, `Delete(ctx, db, key...) error`: kept.
- `type FeedQuery struct{ After bites.Opt[Cursor] \`query:"after"\`; Limit int \`query:"limit" default:"50" validate:"min=1,max=100"\` }`: the paging fields of a list route, embedded in an Input or used as one. New (S2).
- `type PageQuery struct{ Offset int \`query:"offset" default:"0" validate:"min=0"\`; Limit int \`...\` }`: the same for offset paging. New.
- `func NewFeed[T any](sql string, order Order) *Feed[T]`, `func (f *Feed[T]) Fetch(ctx context.Context, db DB, q FeedQuery, args ...any) (FeedPage[T], error)`: changed from `Fetch(ctx, db, after, limit, args...)`.
- `func NewPage[T any](sql string, order Order) *Page[T]`, `Fetch(ctx, db, q PageQuery, args...) (OffsetPage[T], error)`: changed likewise.
- `func NewSortedFeed[T any, P SortSpec](sql string) *SortedFeed[T, P]`, `NewSortedPage`, `type Sort[P SortSpec] string`, `type SortSpec interface{ SortBy() SortBy }`, `type SortBy struct`, `Sort.Values`: kept, the one rule that stays on a type because the same list drives the SQL (D1). `Fetch` takes `(ctx, db, sort, q FeedQuery, args...)`. Changed (the query struct).
- `type FeedPage[T any] struct`, `type OffsetPage[T any] struct`, `type Cursor string`, `type Order struct`, `Asc`, `Desc`: kept; `Cursor`, `Limit` and `Offset` lose their `Length`, `Pattern` and `Range` methods (the rules are tags of `FeedQuery` and `PageQuery`). Changed.
- `type Violation struct`, `type ConstraintError struct`, `type ConstraintKind`, `var ErrNotFound`: kept.
- `type Factory[T any]`, `NewFactory`, `Make`, `Insert`, `SeedFunc`, `Seed`, `Observe`, `Observer`, `Event`, `ReadSchema`, `Schema` and its parts: kept.
- `func pgtest.Open(t testing.TB) *pg.Pool`: a pool on a fresh schema of `BITES_PG_URL`, dropped at cleanup; the test is skipped, saying so, without the variable. Shape: testcontainers' role, both blind models. New.
- `func pgtest.Migrate(t testing.TB, db pg.DB, sets ...migrate.Set)`: runs the sets, failing `t`. New.
- `pgtest.Begin`, `Check`, `CheckSeed`, `Exists`, `Insert`, `Missing`, `Rows`, `Statements`: kept.

**Removed:** `pg.Service`, `pg.Check` (the Pool's `Check`), `pg.Limit`, `pg.Offset` (fields of the query structs).

## 9. modules/pgjobs and pgjobstest

Kept in River's shape: a kind is made with its handler, so a kind with no handler cannot exist (D13).

- `func New(db pg.DB) *Queue`: a durable queue; a Component bringing its tables (`Migrations`). Changed from `New(Options{Pool, ...})` (T4); `NewWith(db, Options)` for the knobs. New.
- `func (q *Queue) Kind[T any](name string, handle func(ctx context.Context, job Job[T]) error, opts ...KindOptions) *Kind[T]`, `Kind.Enqueue(ctx, q Querier, args T, opts ...EnqueueOptions) (Enqueued, error)`, `Kind.Cron(spec string, args T, opts ...ScheduleOptions)`, `Kind.Every`, `Kind.Name`: kept.
- `func (q *Queue) Worker() *Worker`: the Component that claims and runs jobs and schedules; managing the queue alone runs nothing. Changed from `Worker() bites.Service`.
- `type Job[T any] struct{ ID uuid.UUID; Args T; Attempt, MaxAttempts int; ScheduledAt, CreatedAt time.Time; ... }`, `Complete`, `Fence`, `Fail`, `Snooze`, `DefaultBackoff`, and the admin methods `Cancel`, `Counts`, `Get`, `List`, `Pause`, `Pauses`, `Prune`, `Resume`, `Retry`, `Work`, `Named`: kept.
- `pgjobstest.Enqueued[A](t, q, k) []Entry[A]`, `pgjobstest.RunDue(t, q) int`: kept.

## 10. The other modules

- `cache.New(o Options) *Cache`, `Remember[T]`, `Get[T]`, `Set[T]`, `Forget`, `Increment`, `StaleFor`, `Exclusive()`: kept; `Exclusive` loses its duration (the wait is the context's). Changed.
- `func (c *Cache) Lock(ctx context.Context, key string, ttl time.Duration) (*Lock, error)`: waits until it holds the lock or `ctx` ends. Shape: `sync.Mutex.Lock`. Changed from `Lock(ctx, key, ttl, wait)` (S32).
- `func (c *Cache) TryLock(ctx context.Context, key string, ttl time.Duration) (*Lock, error)`: `ErrLocked` at once when held. Shape: `sync.Mutex.TryLock`. New.
- `Lock.Extend`, `Lock.Release`, `Lock.Token`, `NewMemory`, `Store`, `Entry`, `MemoryOptions`, `MemoryStats`: kept.
- `pgcache.New(db pg.DB) *Store`, `pgsession.New(db pg.DB) *Store`, `pgratelimit.New(db pg.DB) *Store`: one required DB, a Component bringing its tables and its sweep; `NewWith(db, Options)` where a store has knobs. Changed (T4).
- `rediscache`, `redissession`, `redisratelimit`: the same shape over a Redis client. Changed (T4).
- `pgnotify.New(o Options) *Broker`: a Component (`Run`, `Ready`, `Close`). Changed (its `Run` and `Listening` become facets).
- `natsbroker.New(o Options) *Broker`: the same. Changed.
- `storage.NewLocal(dir string) *Local`: a Component whose `Check` fails on a missing or unwritable directory. Changed from `NewLocal(dir, o) (*Local, error)`; `NewLocalWith(dir, LocalOptions)` for the knobs.
- `func (l *Local) PutFile(ctx context.Context, key string, f bites.FormFile) (Object, error)`, and on `Memory`, `S3` and the `Store` interface: opens, copies, closes and stores the sniffed type and size. New (R4, S34).
- `storage.Store` (`Put`, `Open`, `Stat`, `Delete`, `List`, `PutFile`), `Serve`, `Copy`, `NewMemory`, `NewS3`, `Object`, `PutOptions`, `Presigner`, `GetURL`, `PutURL`, `Signed`, `Credentials`, `CredentialsFunc`, `StaticCredentials`, `Error`: kept.
- `password.Hasher`, `Hash(ctx, plain)`, `Check(ctx, plain, encoded) (Result, error)`, `Result{OK bool; NewHash string}`, `Verifier`: kept.
- `httpclient.New`, `JSON[Out]`, `NewJSONRequest`, `Idempotent`, `Client`, `Doer`, `Error`, `StatusError`, `Problem`, `ProblemField`, `Reason`, `Retry`, `Options`: kept.
- `jwt.New[C](Config) *Verifier[C]`, `Verify`, `HS256`, `RS256`, `ES256`, `Keys`, `JWKS`, `Scopes`: kept; a Provider asks for `bites.BearerCredential` and calls `Verify`.
- `otel`, `docsui`, `brotli`, `zstd`, `pgmigrate`: kept (`pgmigrate.Run` stays for tools; an app runs sets through `pg.Pool`).
