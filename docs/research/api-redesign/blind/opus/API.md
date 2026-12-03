# The API the six programs use

Every name the programs in `hello`, `crud`, `auth`, `upload`, `realtime` and `jobs` spell, with its signature, one line on what it does, and the Go library or framework whose shape it follows ("new" when none). Import paths are placeholders: the core is `bites.dev/bites`, its test helpers `bites.dev/bites/bitetest`, and each module its own path under `bites.dev/`. The core imports the standard library only and never `net/http`; no handler, provider or policy signature names a `net/http` type.

## The Input: struct tags read once, at Registration

An Input is a plain struct, passed to the handler by value. Each field says where it comes from with one tag; the tags are parsed when `App.Check` (or `Run`, or `bitetest.New`) runs, never per request, and every mistake in them is refused there.

- `path:"id"`: the path wildcard `{id}`; a wildcard with no field, or a field with no wildcard, is refused. Follows: huma, echo `param`.
- `query:"name"`: one query parameter; an unknown query parameter is a 400 naming it. Follows: huma, echo `query`.
- `header:"X-Name"` and `cookie:"name"`: one header or cookie (no program needed one). Follows: huma.
- A field named `Body`: the JSON body, decoded with the `json` tags of its type; an unknown member is a 400 naming it, and a `Body` on a GET or DELETE is refused. Follows: huma's `Body` field.
- A field named `Form`: a `multipart/form-data` or urlencoded body, its fields tagged `form:"name"`; the request's size limit is derived from the `maxsize` of its files. Follows: huma's `RawBody`/echo `form`, made a section like `Body`.
- An embedded struct: its fields join the Input (`RoomPath` in realtime). Follows: Go embedding.
- Any other field: filled by the provider of its type (`bites.Provide`), or refused when no provider gives that type. Follows: uber/fx and wire, keyed by type.
- `default:"world"`: the value of an absent query, header or cookie field; parsed and checked against the field's own rules at Registration. Follows: huma `default`.
- `validate:"min=1,max=64"`: the field's rules; an unknown rule, a near-miss name, or a rule that does not fit the field's type is refused. Follows: go-playground/validator.

Every field is required unless it is an `Opt[T]` or has a `default`; an absent required field is a 400 naming it. A failure names the field by wire location: `path.id`, `query.name`, `body.lines[2].qty`, `form.file`.

Rules the programs use (go-playground meanings): `min` and `max` (length for a string, count for a slice, value for a number), `email`, `printascii`; for a `FormFile` only, `maxsize=5MiB` and `accept=image/png|image/jpeg` (matched against the sniffed type).

## Core: bites

### The app

- `func New(opts ...Option) *App`: an app with no routes, with `/livez` and `/readyz` served and listed in the start-up log. Follows: echo `echo.New`, gin `gin.New`.
- `type Option`: a setting of `New`. Follows: functional options (grpc, zap).
- `func WithClock(c Clock) Option`: the clock every part of the app reads, Services included (a test passes a fake once). Follows: new (benbjohnson/clock as the type).
- `type Clock interface { Now() time.Time; After(d time.Duration) <-chan time.Time }`: the source of time. Follows: benbjohnson/clock.
- `func (a *App) Public() *Router`: a router whose routes anyone may call. Follows: chi `r.Group`, made to carry the policy.
- `func (a *App) Require(p ...Policy) *Router`: a router whose routes run every given policy before decoding. Follows: chi `r.With(middleware...)`.
- `func (r *Router) Group(prefix string) *Router`: the same policies under a path prefix. Follows: chi `r.Route`, gin `r.Group`.
- `func (a *App) Use(m ...Middleware)`: middleware for every route, in the order given. Follows: chi, echo `Use`.
- `func (a *App) Service(s Service)`: a thing with a life (a pool, a broker, a worker) started before the listener and stopped after it, in dependency order. Follows: uber/fx `Lifecycle.Append`.
- `type Service interface { Start(ctx context.Context) error; Stop(ctx context.Context) error }`: a Service may also have `DependsOn() []Service` (start after those) and `Ready() error` (feeds `/readyz`). Follows: fx `Hook{OnStart, OnStop}`.
- `func (a *App) Every(name string, interval time.Duration, fn func(context.Context) error)`: an in-process task on every instance, not durable, stopped at shutdown, its errors logged with its name. Follows: robfig/cron `@every`, made a method.
- `func (a *App) Check() error`: runs every Registration check and returns all mistakes at once, each with the file and line it was registered at; nothing is started. Follows: new (`go vet` for the app).
- `func (a *App) Run(addr string) error`: Check, start the Services, listen, and on SIGINT or SIGTERM drain requests, close sockets with 1001, stop the Services in reverse; the grace (25s) is in the start-up log. Follows: gin `r.Run`, echo `e.Start`.

### Routes

- `func Get[In, Out any](r *Router, pattern string, h func(context.Context, In) (Out, error), opts ...RouteOption) Route[In]`: a GET route; the type of `Out` decides the answer: JSON, `Content`, `Events[T]` (SSE) or `Socket[Recv, Send]` (WebSocket). Follows: huma `huma.Get(api, path, handler)`.
- `func Post`, `func Patch`, `func Delete` (and `Put`): the same signature for their method. Follows: huma.
- `type Route[In any]`: a registered route, kept to build its links. Follows: gorilla/mux `*Route`.
- `func (r Route[In]) URL(in In) string`: the path of the route with the path fields of `in` escaped in. Follows: gorilla/mux `Route.URL`, Django `reverse`, typed.
- `type RouteOption`: a setting of one route. Follows: functional options.
- `func Returns(statuses ...int) RouteOption`: error statuses the handler may answer, for the API document; an undeclared one is still answered and logged as a warning naming this option. Follows: huma `Operation.Errors`.

### Values in an Input or an answer

- `type Opt[T any] struct { Value T; Set bool }`: a field that may be absent; absent is distinct from zero, an absent Opt in an answer is omitted, and as an SQL argument it is NULL. Follows: `database/sql.Null[T]`.
- `func Some[T any](v T) Opt[T]`: a set Opt. Follows: Rust/`samber/mo` Some.
- `func (o Opt[T]) Get() (T, bool)`: the value and whether it is set. Follows: map lookup comma-ok.
- `type FormFile struct { Name, ContentType string; Size int64 }`: an uploaded file; `ContentType` is sniffed from the bytes, `Name` is the client's and only informative. Follows: `mime/multipart.FileHeader`.
- `func (f FormFile) Open() (io.ReadSeekCloser, error)`: the file's bytes, owned by the handler until it returns. Follows: `multipart.FileHeader.Open`.
- `func (f FormFile) Ext() string`: the extension of the sniffed type (".png"). Follows: `mime.ExtensionsByType`, made single-valued.

### Answers

- A plain type `T`: 200 with `T` as JSON. Follows: huma, gRPC.
- `type Created[T any] struct { Body T; Location string }`: 201, `Location` sent when not empty. Follows: new (huma output struct, made generic).
- `type NoContent struct{}`: 204. Follows: new.
- `type Content struct { Body io.ReadSeekCloser; Type string; Size int64; ModTime time.Time; ETag string }`: a file answer with Range, If-None-Match, If-Modified-Since and HEAD handled. Follows: `http.ServeContent`'s arguments.
- `type Events[T any] struct { From Source[T] }`: a Server-Sent Events answer: each value is one event as JSON, keep-alive comments are sent, `From` is closed when the client leaves or the app shuts down. Follows: new.
- `type Socket[Recv, Send any] struct { From Source[Send]; OnMessage func(context.Context, Recv) error }`: a WebSocket answer: values from `From` are sent as JSON frames, each frame received is decoded and validated into `Recv` (a bad frame closes with 1007 naming the field), an error from `OnMessage` closes with 1011. Follows: new (the callbacks of Phoenix channels).
- `type Source[T any] interface { Messages() <-chan T; Close() }`: values to stream, closed by the framework. Follows: new (`time.Ticker`'s C and Stop).

### Errors

- `func NotFound(format string, args ...any) error`: a 404 problem+json with the message as detail. Follows: huma `Error404NotFound`, echo `NewHTTPError`.
- `func Conflict(format string, args ...any) error`: a 409. Follows: the same.
- `func Unauthorized(format string, args ...any) error`: a 401 with the provider's challenge. Follows: the same.
- Any error with a method `HTTPStatus() int` answers that status (`pg.ErrNotFound`, `storage.ErrNotFound`, `*limit.Exceeded` do); any other error is a 500 whose detail is logged, not sent. Follows: grpc `status.FromError`.

### Who may call

- `type Policy interface{ ... }`: a check run before decoding; a Router cannot be had without one, so a route without a policy does not compile. Follows: new.
- `func Allow[T any](name string, fn func(context.Context, T) bool) Policy`: allows when `fn` is true for the request's provided `T`; false is a 403, a provider error (no `T`) is its own status, usually 401. Follows: new (Pundit/casbin as a typed predicate).
- `func APIKey(header, key string) Policy`: allows when the header equals `key` (constant time), else 401; an empty key is refused. Follows: huma's API key security scheme, made a policy.
- `func BearerToken(token string) Policy`: allows when `Authorization: Bearer` carries `token`, else 401. Follows: the same.
- `func NewSigner(key []byte) *Signer`: signs and checks links; a key shorter than 32 bytes or all zeros is refused. Follows: AWS S3 presigned URLs.
- `func (s *Signer) Sign(path string, expires time.Time) string`: `path` with `expires` and `signature` query parameters. Follows: S3 `PresignGetObject`.
- `*Signer` is a Policy: a request passes when its `expires` and `signature` sign its path and it has not expired, else 403. Follows: new.

### Values per request

- `type Request struct{ ... }`: what a provider may read: `Header(name) string`, `Cookie(name) (string, bool)`, `Method() string`, `Path() string`; copies, never pooled. Follows: a read-only `*http.Request`.
- `func Provide[T any](a *App, fn func(context.Context, *Request) (T, error))`: makes `T` available to Inputs and policies; run once per request that asks, never for one that does not. Follows: uber/fx `Provide`.
- `func ProvideFrom[T, D any](a *App, fn func(context.Context, D) (T, error))`: the same, built from another provided value `D`; a missing `D` or a cycle is refused. Follows: fx `Provide` with a parameter.

### Middleware

- `type Middleware interface{ ... }`: wraps every route; states the statuses it may answer for the API document. Follows: chi/echo middleware.
- `func CrossOriginProtection() Middleware`: a POST, PUT, PATCH or DELETE whose `Sec-Fetch-Site` (or `Origin`) is cross-site is a 403. Follows: `net/http.CrossOriginProtection` (Go 1.25).
- `func Gzip() Middleware`: compresses answers a client accepts gzip for, skipping already-compressed types and ranges. Follows: echo `middleware.Gzip`.

## bitetest

- `func New(t testing.TB, app *bites.App) *Client`: runs `Check` (failing the test with every mistake), starts the Services, serves over an in-memory connection, stops at cleanup; the client keeps cookies and sends `Sec-Fetch-Site: same-origin`. Follows: `httptest.NewServer`.
- `func (c *Client) Get(path string) *Response`, `Delete(path)`, `Post(path string, body any)`, `Patch(path string, body any)`: one request, `body` sent as JSON (nil sends none). Follows: `http.Client.Get/Post`.
- `func (c *Client) PostForm(path string, f Form) *Response`: a multipart request. Follows: `http.Client.PostForm`, multipart.
- `type Form map[string]any`: form values: a string or a `File`. Follows: `url.Values`.
- `func File(name string, data []byte) FileField`: one file part, its type left for the server to sniff. Follows: new.
- `func (c *Client) WithHeader(name, value string) *Client`: a client sending this header on every request, sharing cookies; an empty value removes it. Follows: resty `SetHeader`.
- `func (c *Client) NewClient() *Client`: another client on the same app with its own cookies. Follows: new.
- `type Response struct { Status int; Header Header; Body []byte }`: the answer. Follows: `http.Response`.
- `func (r *Response) Expect(t testing.TB, status int) *Response`: fails the test, printing the body, when the status differs. Follows: gavv/httpexpect `Status`.
- `func (r *Response) JSON(t testing.TB, v any) *Response`: decodes the body into `v`. Follows: httpexpect `JSON`.
- `func (r *Response) Problem(t testing.TB) Problem`: the problem+json body. Follows: new.
- `type Problem struct { Status int; Title, Detail string; Errors []FieldError }`, `type FieldError struct { Location, Message string }`: RFC 9457 with field errors. Follows: RFC 9457.
- `func (p Problem) WantField(t testing.TB, location string)`: fails unless an error names `location`. Follows: new.
- `func (c *Client) Dial(t testing.TB, path string) *Conn`: a WebSocket to the app. Follows: gorilla `Dialer.Dial`.
- `func (c *Conn) Send(t testing.TB, v any)`, `Receive(t testing.TB, v any)`, `WantClose(t testing.TB, code int)`: one JSON frame out, one in, the close code. Follows: gorilla `WriteJSON`/`ReadJSON`.
- `func (c *Client) Events(t testing.TB, path string) *EventStream`: an SSE stream. Follows: new.
- `func (s *EventStream) Next(t testing.TB) Event`, `WantEnd(t testing.TB)`: the next event, skipping comments; that the stream ended. Follows: new.
- `func (e Event) JSON(t testing.TB, v any)`: decodes the event's data. Follows: new.
- `func (c *Client) Shutdown(t testing.TB)`: runs the app's shutdown as SIGTERM would. Follows: `http.Server.Shutdown`.
- `func NewClock(at time.Time) *Clock`, `func (c *Clock) Advance(d time.Duration)`: a fake `bites.Clock`. Follows: benbjohnson/clock `Mock`.

## config

- `func Load(dst any) error`: fills a struct from environment variables named by `env` tags, `default` for the optional, every missing or malformed one listed in the error by its variable name. Follows: caarlos0/env.
- `type Secret string`, `func (s Secret) Value() string`: a value that prints as `***` in logs and `%v`. Follows: new.
- `type Key []byte`: 32 bytes read from 64 hex characters; a wrong length or all zeros is an error naming the variable. Follows: new.

## pg

- `func Open(url string, opts Options) (*DB, error)`: a pool that connects when it starts as a Service; a malformed URL is an error here. Follows: `pgxpool.ParseConfig` and `sql.Open`.
- `type Options struct { Migrations fs.FS }`: the app's `.sql` files, applied in name order at start before modules' own sets. Follows: golang-migrate's source, made a field.
- `type DB`: a Service: Start connects, applies migrations (the app's and every module's that took this DB), then prepares every `NewQuery` and `NewExec` and compares columns to fields; it may serve several apps and closes after the last stops. Follows: `pgxpool.Pool`.
- `func (db *DB) Tx(ctx context.Context, fn func(tx *Tx) error) error`: commits when `fn` returns nil, else rolls back. Follows: `pgx.BeginFunc`.
- `type Tx`: a transaction. Follows: `pgx.Tx`.
- `type Querier interface{ ... }`: what a statement runs on, `*DB` or `*Tx`. Follows: sqlc `DBTX`.
- `func (db *DB) Exec(ctx context.Context, sql string, args ...any) (int64, error)` and `QueryRow(ctx, sql, args...) Row`: unchecked SQL for tests and scripts. Follows: pgx.
- `func NewQuery[T any](sql string) Query[T]`: a statement whose rows scan into `T` by column name (`db` tag, else `json` tag, else snake_case), jsonb columns through the `json` tags. Follows: sqlc output plus `pgx.RowToStructByName`.
- `func (q Query[T]) One(ctx context.Context, db Querier, args ...any) (T, error)`: one row, or `ErrNotFound`. Follows: sqlc `:one`.
- `func (q Query[T]) All(ctx context.Context, db Querier, args ...any) ([]T, error)`: every row, an empty slice for none. Follows: sqlc `:many`.
- `func NewExec(sql string) Exec`, `func (e Exec) Exec(ctx context.Context, db Querier, args ...any) (int64, error)`: a statement with no rows; the count it changed. Follows: sqlc `:execrows`.
- `var ErrNotFound`: no row; answers 404. Follows: `sql.ErrNoRows`.
- `var ErrUniqueViolation`: a unique constraint failed (matched with `errors.Is`). Follows: new (pgconn code 23505 as a sentinel).

## pg/pgtest

- `func New(t testing.TB, opts pg.Options) *pg.DB`: a DB in a fresh schema of `TEST_DATABASE_URL`, dropped at cleanup; the test is skipped, saying so, without the variable. Follows: new (testcontainers' role).

## sessions and sessions/pgsessions

- `func New[T any](store Store, opts Options) *Manager[T]`: cookie sessions holding a `T`. Follows: alexedwards/scs, typed.
- `type Options struct { Cookie string; Key []byte; MaxAge time.Duration }`: a `__Host-` cookie name is held to its rules (Secure, Path=/, no Domain). Follows: gorilla/sessions `Options`.
- `func (m *Manager[T]) Load(ctx context.Context, r *bites.Request) (*Session[T], error)`: the session of the request, for `bites.Provide`; saved and its cookie set after the handler returns. Follows: scs `LoadAndSave`.
- `func (s *Session[T]) Get() (T, bool)`, `Set(v T)`, `Clear()`: read; store with a new session id (no fixation); delete and expire the cookie. Follows: scs `Get/Put/Destroy` plus `RenewToken` folded into `Set`.
- `type Store interface{ ... }`, `func pgsessions.New(db *pg.DB) Store`: sessions in Postgres, its table added to `db`'s migrations. Follows: scs `pgxstore.New`.

## limit and limit/pglimit

- `func New(store Store, opts Options) *Limiter`: a limit shared by every instance using `store`; two limiters with one `Name` are refused. Follows: ulule/limiter.
- `type Options struct { Name string; Max int; Per time.Duration }`: at most `Max` takes per key in any window of `Per`. Follows: ulule/limiter `Rate`.
- `func (l *Limiter) Take(ctx context.Context, key string) error`: nil, or a `*Exceeded` that answers 429 with `Retry-After`. Follows: `rate.Limiter.Allow`, made an error.
- `func pglimit.New(db *pg.DB) Store`: counts in Postgres. Follows: ulule/limiter stores.

## password

- `func Hash(password string) (string, error)`: an argon2id hash in PHC form. Follows: `bcrypt.GenerateFromPassword`.
- `func Check(hash, password string) (newHash string, err error)`: nil or `ErrMismatch`; `newHash` is not empty when the hash's parameters are out of date; an empty `hash` costs one full check and mismatches. Follows: `bcrypt.CompareHashAndPassword`, plus the rehash Django does.
- `var ErrMismatch`. Follows: `bcrypt.ErrMismatchedHashAndPassword`.

## storage

- `type Store interface { Put; Open; Stat }`: an object store. Follows: gocloud.dev/blob `Bucket`.
- `func NewLocal(dir string) (*Local, error)`: a Store in a directory that must exist; a key with `/`, `..` or a NUL is refused. Follows: gocloud `fileblob.OpenBucket`.
- `Put(ctx context.Context, key string, r io.Reader, opts PutOptions) error`: writes atomically (temporary file then rename). Follows: blob `WriteAll`.
- `type PutOptions struct { ContentType string; Metadata map[string]string }`. Follows: blob `WriterOptions`.
- `Open(ctx context.Context, key string) (bites.Content, error)`: the object as an answer. Follows: blob `NewReader`, typed for serving.
- `Stat(ctx context.Context, key string) (Info, error)`: size, type, time, metadata. Follows: blob `Attributes`.
- `var ErrNotFound`: answers 404. Follows: `fs.ErrNotExist`.

## realtime and realtime/pgnotify

- `type Broker interface{ ... }`: carries topic messages between instances; also a `bites.Service`. Follows: watermill `Publisher`/`Subscriber`.
- `func NewTopics[T any](b Broker, prefix string) *Topics[T]`: a family of topics keyed by a string, carrying `T` as JSON. Follows: Phoenix PubSub topics.
- `func (t *Topics[T]) Publish(ctx context.Context, key string, v T) error`: to every subscriber of `key` on every instance, the sender's own included. Follows: redis `PUBLISH`.
- `func (t *Topics[T]) Subscribe(ctx context.Context, key string) (*Subscription[T], error)`: a `bites.Source[T]`; a slow subscriber loses the oldest and is told by a log line. Follows: redis `SUBSCRIBE`.
- `func NewMemoryBroker() Broker`: one process, for tests and single instances. Follows: watermill `gochannel`.
- `func pgnotify.New(db *pg.DB) *Broker`: LISTEN/NOTIFY; depends on `db`, not ready while not listening. Follows: new.

## pgjobs

- `func New(db *pg.DB) *Queue`: a durable queue in Postgres, its tables added to `db`'s migrations. Follows: riverqueue `river.NewClient`.
- `func NewKind[T any](name string, opts KindOptions) Kind[T]`: a job kind with a JSON payload `T`; two kinds with one name are refused. Follows: river `JobArgs.Kind`.
- `type KindOptions struct { MaxAttempts int }`: retries with exponential backoff, then the job is kept as failed. Follows: river `InsertOpts.MaxAttempts`.
- `func (k Kind[T]) Enqueue(ctx context.Context, tx pg.Querier, payload T) error`: inserted in `tx`, so it exists only if `tx` commits. Follows: river `InsertTx`.
- `func (q *Queue) Worker(opts WorkerOptions) *Worker`, `type WorkerOptions struct { Concurrency int }`: runs jobs when started as a Service; refuses to start while a kind in the binary has no handler. Follows: river `Workers`.
- `func Handle[T any](w *Worker, k Kind[T], fn func(context.Context, Job[T]) error)`: the handler of a kind. Follows: river `AddWorker`.
- `type Job[T any] struct { ID string; Payload T; Attempt int }`: one run; `ID` is stable across retries. Follows: river `Job[T]`.
- `func (w *Worker) Cron(name, spec string, fn func(context.Context, CronRun) error)`: durable: one run per due time across all workers, a missed time run on return; the spec (with `CRON_TZ=`) and its zone are checked at Registration. Follows: robfig/cron spec, river periodic jobs.
- `type CronRun struct { At time.Time }`: the time the run was due, in the spec's zone. Follows: new.
- `func (w *Worker) Drain(ctx context.Context) error`: runs every due job and cron in the caller, for tests. Follows: river `rivertest`.

## cache and cache/pgcache

- `func New(store Store) *Cache`. Follows: eko/gocache.
- `func Remember[T any](ctx context.Context, c *Cache, key string, ttl time.Duration, fn func(context.Context) (T, error)) (T, error)`: the cached value, or `fn`'s, stored when nil error; one caller computes a key at a time. Follows: Laravel `Cache::remember`, singleflight.
- `func (c *Cache) Sweep(ctx context.Context) error`: deletes expired entries; the store does not sweep by itself. Follows: new.
- `func NewMemory() Store`, `func pgcache.New(db *pg.DB) Store`: in process; in Postgres with its table added to `db`'s migrations. Follows: gocache stores.
