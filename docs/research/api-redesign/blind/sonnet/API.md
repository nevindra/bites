# API used by the six programs

Import paths use the placeholder module `bites.dev/bites`. The column after each signature is the shape it follows. "new" means no library I know has this exact shape. Every name below is spelled in at least one program.

## Conventions the types carry

A handler is always `func(ctx context.Context, in In) (Out, error)`. `In` is a struct whose fields say where each value comes from. `Out` is a plain value (200 and JSON) or one of the response types below. A handler never holds a writer and never sees `net/http`. Shape: Huma `func(ctx, *Input) (*Output, error)`, with the pointers removed.

Where a field comes from is a tag or a field name: `path:"id"`, `query:"limit"`, `header:"X-Id"`, `cookie:"c"`; a field named `Body` is the JSON body, a field named `Form` is the multipart or urlencoded body (members read like `Body`); a field whose type is a registered provided type (a `User`, a `session.Session[T]`) is filled by its provider. Any other field is refused at Build. Shape: Huma and Echo binding tags.

Wire names: JSON and OpenAPI names are lowerCamel of the Go field name (`CreatedAt` is `createdAt`, `ID` is `id`), unless a `json:"x"` tag says otherwise. Database column names are snake_case of the field name unless a `db:"x"` tag says otherwise. A jsonb column uses the wire names. Shape: encoding/json tags as an override, new default.

Required and optional: a non-`Opt` field in a body, query or header is required (a missing one is a 400 naming it) unless it has a `default:"v"` tag. `Opt[T]` is optional and keeps absence apart from zero. Unknown JSON members are a 400. Shape: JSON Schema `required`, Huma `required` default.

Validation tag, `validate:"..."`, comma-separated rules: `min=`, `max=` (string length in runes, number value, slice length), `email`, `url`, `uuid`, `oneof=a b`, `regexp=...`, `dive` (the rules after it apply to each element). Struct members and slice elements that are structs validate themselves. Shape: go-playground/validator tag syntax, with refusals added.

## Package bites

```go
func New(opts ...Option) *App
```
Makes an app. Shape: `chi.NewRouter`, `echo.New`, `fiber.New`.

```go
func (a *App) Group(prefix string, opts ...RouteOption) *Group
```
A prefix (may be empty) plus policies shared by the routes registered on it. Shape: chi `Route`, Echo and Gin `Group`.

```go
func (a *App) Manage(x any)
```
Gives a resource's life to the app: if `x` has `Run(ctx) error` it is started and its context is cancelled at shutdown; if it has `Check(ctx) error` it is run before the app listens; if it has `Ready() bool` it is part of readiness; if it has `Close() error` it is closed after everything registered later has stopped. New; the interface set follows `errgroup` and `io.Closer`.

```go
func (a *App) Every(d time.Duration, name string, fn func(ctx context.Context) error)
```
An in-process interval task, on every instance, not durable. Shape: `time.Ticker` loop, robfig/cron `@every`.

```go
func (a *App) Run(ctx context.Context) error
func (a *App) Build() error
```
Run builds, runs the Check of every managed resource, serves until ctx is cancelled, then drains requests and stops resources in reverse order. Build does only the offline checks and returns every Registration mistake in one joined error. Shape: `http.Server.ListenAndServe` plus `Shutdown`, `errgroup`.

```go
type Option
func WithAddr(addr string) Option
func WithClock(c Clock) Option
func WithGzip() Option
func WithHealth() Option
```
App options. `WithHealth` mounts public `/healthz` and `/readyz`. Shape: functional options (`grpc.NewServer`).

```go
func Get[In, Out any](r Router, path string, h func(context.Context, In) (Out, error), opts ...RouteOption) *Route[In]
func Post, Put, Patch, Delete  // same signature
```
Registers a route and returns a typed handle. `Router` is implemented by `*App` and `*Group`. Shape: Huma `huma.Get(api, path, handler)`.

```go
func WS[In, Recv, Send any](r Router, path string, h func(context.Context, In, *Socket[Recv, Send]) error, opts ...RouteOption) *Route[In]
```
A WebSocket route. `In` is decoded and validated from the handshake. Shape: gorilla and nhooyr handlers, typed.

```go
type Route[In any]
func (r *Route[In]) Path(in In) (string, error)
```
Builds the URL of a registered route from its typed input; an error if the route is not registered yet. New; Rails `*_path` helpers.

```go
type None struct{}
```
As `In`, no input. As `Out`, no body (204). Shape: `struct{}`.

```go
type Created[T any] struct{ Body T; Location string }
type SSE[T any] struct{ Events <-chan T; KeepAlive time.Duration }
type Content interface{ ... }
```
`Created` is a 201 with a Location (an empty Location is a 500 saying so, and the API document lists the header). `SSE` streams a channel as `text/event-stream`; it ends when the channel closes or the client leaves. `Content` is implemented by `*storage.Object`: returned as `Out` it is served with ranges, ETag and conditional requests. Shape: Huma output structs, Echo `c.Stream`, `http.ServeContent`.

```go
type Opt[T any] struct{ Value T; Set bool }
func Some[T any](v T) Opt[T]
func (o Opt[T]) Or(def T) T
```
Optional value; encodes as absent when unset and as `NULL` for SQL. It refuses a `default` tag. Shape: `sql.Null[T]`, Huma `omittable`.

```go
type Email string
type Upload struct{ Name string; Size int64; ContentType string }
func (u Upload) Open() (io.ReadCloser, error)
func (u Upload) Extension() string
```
`Email` is trimmed, lower-cased and checked when decoded. `Upload` is one file part; `ContentType` is sniffed from the bytes; `accept:"a,b"` and `maxsize:"5MiB"` tags bound it; `Name` is the client's untrusted claim. Shape: `mime/multipart.FileHeader`, Huma `huma.FormFile`.

```go
type Socket[Recv, Send any]
func (s *Socket[Recv, Send]) Serve(ctx context.Context, out <-chan Send, onMessage func(context.Context, Recv) error) error
func (s *Socket[Recv, Send]) Recv(ctx context.Context) (Recv, error)
func (s *Socket[Recv, Send]) Send(ctx context.Context, v Send) error
```
A typed socket. Messages are decoded and validated against `Recv`. `Serve` pumps `out` to the client and calls `onMessage` for each client message until either side ends. An invalid message closes with 1007 and the reason names the field; shutdown closes with 1001. Shape: gorilla `ReadJSON` and `WriteJSON`, nhooyr `wsjson`.

```go
func Provide[T, D any](a *App, fn func(context.Context, D) (T, error))
type Request  // read-only: Header(name), Cookie(name), RemoteAddr()
```
Registers how to build a `T` for a request, from one dependency `D` that is `Request` or another provided type. Order of registration does not matter; a cycle or a missing provider is a Build error. Shape: Huma middleware context values (typed), dependency injection by type (Fx, wire) done by Build.

```go
type RouteOption
func Public() RouteOption
func Need[T any]() RouteOption
func Require[D any](fn func(context.Context, D) error) RouteOption
func APIKey(header, key string) RouteOption
func Bearer(token string) RouteOption
func SignedBy(s *sign.Signer) RouteOption
func Any(opts ...RouteOption) RouteOption
```
Policies, also accepted by `Group`. `Public` says anyone. `Need[T]` says a `T` must be providable (its provider must not fail). `Require` runs `fn` with a provided `D` and an error it returns is the answer. `APIKey` and `Bearer` compare in constant time and describe the scheme in OpenAPI. `SignedBy` accepts a valid unexpired signature. `Any` passes when one of its members does. A route with no policy, a `Public` inside a group with a policy, and a policy needing a type with no provider are Build errors. Shape: Echo and chi middleware groups, Spring `@PreAuthorize`, new typed form.

```go
func NotFound(format string, a ...any) error
func Unauthorized, Forbidden, Conflict, BadRequest, TooManyRequests  // same signature
```
Errors that are the answer: problem+json with that status and a detail. Any other error is a 500 with the cause logged and not sent. Shape: Echo `echo.NewHTTPError`, Huma `huma.Error404NotFound`.

```go
func Now(ctx context.Context) time.Time
func Log(ctx context.Context) *slog.Logger
func NewID() string
type Clock interface{ Now() time.Time }
```
`Now` is the app's clock, carried by the context of a handler, a job or a managed service, so nothing takes a clock argument. `Log` carries the request id. `NewID` is a random URL-safe id. Shape: `context.Context` values, `slog`, Rails `Time.current`.

## Package bitetest

```go
func New(t testing.TB, app *App) *Client
func Body[T any](r *Response) T
func Header(k, v string) RequestOption
func Multipart(fields map[string]string, files ...FilePart) any
type FilePart struct{ Field, Name string; Data []byte }
func NewClock(start time.Time) *Clock
func (c *Clock) Advance(d time.Duration)
func Dial[Send, Recv any](c *Client, path string, opts ...RequestOption) *Dialed[Send, Recv]
func Events[T any](c *Client, path string, opts ...RequestOption) *Stream[T]
```
`New` builds the app (failing the test with every Build error), starts it on the in-memory transport and shuts it down at cleanup. The client keeps cookies, and sends `Sec-Fetch-Site: same-origin` unless a request says otherwise. `Dialed` has `Send`, `Recv`, `RecvNothing`, `Closed() (code, reason)`; `Stream` has `Next` (skips comments). Shape: `httptest.NewServer`, `net/http/cookiejar`.

```go
func (c *Client) Get, Post, Patch, Delete (path string, ...)  // Post and Patch take (path, body any, opts...)
func (c *Client) Header(k, v string)   // default header; empty value removes
func (c *Client) Fresh() *Client       // same app, no headers, no cookies
func (c *Client) Context() context.Context  // carries the app, for calling jobs and stores
func (c *Client) Shutdown()
func (r *Response) Expect(status int) *Response
func (r *Response) Problem(status int) *Problem
func (r *Response) Header(name string) string
func (r *Response) Body() []byte
func (p *Problem) HasLocation(loc string)
```
`Expect` and `Problem` fail the test with the body when the status differs. `Problem` has `Status`, `Title`, `Detail`, `Errors []{Location, Message}`. Shape: `httptest.ResponseRecorder`, Huma `humatest`.

## Package config

```go
func Load(dst any, opts ...LoadOption) error
func FromMap(m map[string]string) LoadOption
type Secret string   // String() is redacted; Reveal() returns the value
type Key []byte      // 32 bytes from 64 hex characters, all zeros refused
func TestKey() Key
```
Fills a struct from `env:"NAME"` and `flag:"name"` tags, then `default:"v"`; a field with no default is required; `validate` applies. Every problem is reported at once, naming the variable. Shape: caarlos0/env, kelseyhightower/envconfig.

## Package pg

```go
func Open(ctx context.Context, url string) (*DB, error)
func Migrate(ctx context.Context, db *DB, files fs.FS, dir string) error
func Query[Row any](sql string) *Stmt[Row]
func (s *Stmt[Row]) One(ctx context.Context, q Querier, args ...any) (Row, error)
func (s *Stmt[Row]) All(ctx context.Context, q Querier, args ...any) ([]Row, error)
func Exec(sql string) *Cmd
func (c *Cmd) Run(ctx context.Context, q Querier, args ...any) (rows int64, err error)
func (d *DB) Tx(ctx context.Context, fn func(context.Context, Tx) error) error
func (d *DB) Exec(ctx context.Context, sql string, args ...any) (int64, error)
var ErrNoRows, ErrUnique error
```
`Query` and `Exec` are declared at package level; the app's Check prepares each against the database and fails start-up if the SQL is wrong, the argument count is, or a returned column has no field in `Row`. `Querier` is implemented by `*DB` and `Tx`. `Migrate` applies the files in order, plus the sets that session, limit, jobs and cache stores registered on the `DB`, and logs each one it applies. Shape: pgx `CollectOneRow`, sqlc generated functions, `sql.Tx` via a callback as in `pgx.BeginFunc`.

```go
package pgtest
func New(t testing.TB, files fs.FS, dir string) *pg.DB
```
A fresh schema, migrated, dropped at cleanup; skips the test saying why when `BITES_PG_URL` is unset. Shape: testcontainers helpers, new.

## Package session

```go
func New[T any](store Store, opts Options) *Manager[T]
func PG(db *pg.DB) Store
func (m *Manager[T]) Provider(ctx context.Context, r bites.Request) (Session[T], error)
type Options struct{ Key config.Key; MaxAge time.Duration }
type Session[T any]
func (s *Session[T]) Get() (T, bool)
func (s *Session[T]) Start(v T)   // new id, so a pre-login cookie is useless
func (s *Session[T]) End()
```
A server-side session in a cookie (`__Host-`, Secure, HttpOnly, SameSite=Lax). The cookie is set from the session's state after the handler returns. Unsafe methods on a route that reads a session are refused unless `Sec-Fetch-Site` or `Origin` is same-origin (CSRF). Shape: gorilla/sessions, scs, with generics.

## Package limit

```go
func New(name string, r Rate, store Store) *Limiter
type Rate struct{ Count int; Per time.Duration }
func PG(db *pg.DB) Store
func (l *Limiter) Allow(ctx context.Context, key string) error
```
Fixed window per key. A second limiter with the same name on one store panics at construction. `Allow` returns a 429 with `Retry-After`. Shape: `golang.org/x/time/rate`, go-redis/redis_rate.

## Package password

```go
func Hash(pw string) (string, error)
func Check(hash, pw string) (ok bool, newHash string, err error)
```
Argon2id in PHC format. `newHash` is non-empty when the stored hash used weaker parameters and should be replaced; an empty `hash` spends the same time and returns false. Shape: `bcrypt.CompareHashAndPassword`, alexedwards/argon2id.

## Package storage

```go
func Local(dir string) (*LocalStore, error)
func Memory() Store
type Store interface { Put; Open; Stat; Delete }
func (s Store) Put(ctx context.Context, key string, r io.Reader, o PutOptions) error
func (s Store) Open(ctx context.Context, key string) (*Object, error)
func (s Store) Stat(ctx context.Context, key string) (Info, error)
type PutOptions struct{ ContentType string; Metadata map[string]string }
var ErrNotFound error
```
Keys with `..` or a leading slash are refused. `*Object` implements `bites.Content`. Shape: gocloud.dev blob `Bucket`, `os.Root`.

## Package sign

```go
func New(key config.Key) *Signer
func (s *Signer) URL(ctx context.Context, path string, ttl time.Duration) string
```
Appends `expires` and `sig` (HMAC-SHA256 over method-less path and expiry). Shape: S3 presigned URLs, Rails `signed_id`.

## Package realtime

```go
type Broker interface{ Publish(ctx, topic string, data []byte) error; Subscribe(ctx, topic string) (<-chan []byte, error) }
func Memory() Broker
func NewHub[T any](b Broker) *Hub[T]
func (h *Hub[T]) Publish(ctx context.Context, key string, v T) error
func (h *Hub[T]) Subscribe(ctx context.Context, key string) (<-chan T, error)
// package pgnotify
func New(db *pg.DB) realtime.Broker
```
A hub is a family of topics keyed by data. `Subscribe` returns a channel that closes when `ctx` ends; a slow subscriber is dropped with a log line, never blocks a publisher. A publisher's own subscribers get the message through the broker. Shape: Go channels, Watermill pub/sub, Redis pub/sub clients.

## Packages jobs, pgjobs, cache, pgcache

```go
func Kind[A any](name string, r Retry) *KindOf[A]
func (k *KindOf[A]) Enqueue(ctx context.Context, q pg.Querier, args A) error
func Handle[A any](q *Queue, k *KindOf[A], fn func(context.Context, Job[A]) error)
func (q *Queue) Schedule(name, spec string, fn func(context.Context) error)
func (q *Queue) Worker() *Worker
func (q *Queue) Drain(ctx context.Context) error   // for tests: run what is due, now
type Job[A any] struct{ ID string; Args A; Attempt int }
type Retry struct{ Max int; Backoff func(attempt int) time.Duration }
func Exponential(base time.Duration) func(int) time.Duration
// package pgjobs
func New(db *pg.DB) *jobs.Queue
func Remember[T any](ctx context.Context, s Store, key string, ttl time.Duration, fn func(context.Context) (T, error)) (T, error)
func Sweeper(s Sweepable) func(context.Context) error
// package pgcache
func New(db *pg.DB) *Store
```
`Enqueue` takes the transaction, so the job exists if and only if the order does. Delivery is at least once; `Job.ID` is the idempotency key. `Schedule` takes a cron spec with an optional `TZ=Zone ` prefix (zone data embedded); durable, one run per tick across workers. A kind with no handler, an unknown zone or a bad spec are Build errors. `Worker` is only managed in the worker role. `Remember` runs `fn` once for concurrent misses. Shape: River `Client` and `JobArgs`, Asynq handlers, robfig/cron spec, `singleflight`, `cache.Remember` of Laravel.
