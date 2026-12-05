# Fiber v3 ecosystem (contrib, storage, template): source inventory

- Repos (shallow clones, read only with grep/sed; nothing built or run):
  - github.com/gofiber/contrib, folder `gofiber_contrib`, scope `v3/` (24 packages, each its own Go module). Commit `be51c1d0748244de1082f0cf03f529bbaafac90e` (2026-12-04). No tag reachable on the shallow clone; every package's `go.mod` requires `github.com/gofiber/fiber/v3 v3.7.0` (e.g. `gofiber_contrib/v3/websocket/go.mod`).
  - github.com/gofiber/storage, folder `gofiber_storage`. Commit `8ce14b6b2c58ba62ac7e8c80d0e9fbd5d3739a01` (2026-12-04). Root module `github.com/gofiber/storage`, `go 1.25.0`; each backend its own module.
  - github.com/gofiber/template, folder `gofiber_template`. Commit `983b598d884ab040d9323274105ee2c4a19315b3` (2026-12-04). Root module `github.com/gofiber/template/v2` (`go 1.26.0`); each engine its own module (e.g. `github.com/gofiber/template/ace/v3`).
- Read: 2026-12-05.
- Fiber core and the core `middleware/` tree are covered in `fiber-core.md` and `fiber-middleware.md` (same folder); this file is the ecosystem around them.
- Checklist diffed against: `docs/research/framework-gap/fiber.md` (docs inventory of 2026-11-03), sections 17 (contrib) and 18 (storage), and the template lines of sections 1, 5 and 10.
- The library under `websocket`, `github.com/fasthttp/websocket v1.5.12`, is not on disk (no module cache; `find / -type d -path '*fasthttp/websocket@*'` found nothing), so its own defaults (read limit, ping handler, compression level) are not verified here; only what the wrapper sets is reported.

## Exported-symbol counts

Command per folder: `grep -rn --include='*.go' --exclude='*_test.go' -E '^func [A-Z]|^func \([^)]*\) [A-Z]|^type [A-Z]'` (top-level exported funcs, exported methods, exported types; interface methods, vars and consts not counted).

### contrib/v3 (total 403)

| Package | Count | Non-test .go files | Main dependency |
|---|---|---|---|
| casbin | 9 | 4 | casbin/casbin/v3 v3.11.0 |
| circuitbreaker | 19 | 1 | none (stdlib + fiber) |
| coraza | 28 | 2 | corazawaf/coraza/v3 v3.8.1 |
| fgprof | 3 | 2 | felixge/fgprof v0.9.5 |
| hcaptcha | 5 | 2 | fasthttp client |
| i18n | 10 | 4 | nicksnyder/go-i18n/v2 v2.7.0 |
| jwt | 4 | 5 | golang-jwt/jwt/v5 v5.4.0, MicahParks/keyfunc/v2 v2.1.0 |
| loadshed | 10 | 2 | shirou/gopsutil v3.21.11 |
| monitor | 2 | 6 | shirou/gopsutil/v4 v4.26.11 |
| newrelic | 10 | 1 | newrelic/go-agent/v3 v3.45.0 |
| opa | 3 | 1 | open-policy-agent/opa v1.23.0 |
| otel | 38 | 8 | go.opentelemetry.io/contrib v1.47.0 |
| paseto | 8 | 4 | o1egl/paseto v1.0.0 |
| prometheus | 3 | 2 | prometheus/client_golang v1.25.0 |
| sentry | 4 | 2 | getsentry/sentry-go v0.50.0 |
| socketio | 39 (includes `legacy/` and `example/`) | 5 | contrib websocket |
| spnego | 30 (includes `utils/` and `example/`) | 13 | jcmturner/gokrb5/v8 v8.4.4 |
| swaggerui | 2 | 1 | go-openapi/runtime/server-middleware v0.33.5 |
| swaggo | 7 | 3 | swaggo/swag v1.16.6, swaggo/files/v2 |
| testcontainers | 11 | 2 | testcontainers-go v0.45.0 |
| uptime | 55 (includes `storage/` and `internal/`) | 10 | gofiber/storage/redis, go-redis/v9 |
| websocket | 66 (includes `event/`) | 4 | fasthttp/websocket v1.5.12 |
| zap | 34 | 3 | go.uber.org/zap v1.28.0 |
| zerolog | 3 | 2 | rs/zerolog v1.35.1 |

### storage (total 555)

Root `storage.go`: 2 (the two interfaces). Backends: aerospike 15, arangodb 16, azureblob 17, badger 14, bbolt 14, cassandra 14, clickhouse 16, cloudflarekv 22, coherence 16, couchbase 14, dynamodb 17, etcd 14, firestore 16, leveldb 14, memcache 14, memory 14, minio 22, mockstorage 17, mongodb 16, mssql 14, mysql 14, nats 17, neo4j 16, pebble 15, postgres 16, redis 17, ristretto 14, rueidis 16, s3 20, scylladb 14, sqlite3 14, surrealdb 16, valkey 16, testhelpers 32. That is 33 backends plus `testhelpers`; the docs inventory lists the same 33 names.

### template (total 68)

Root `template.go`: 19. Engines: ace 5, amber 5, django 7, handlebars 5, html 6, jet 5, mustache 6, pug 5, slim 5.

### Config structs (fields)

`websocket.Config` 10 (`gofiber_contrib/v3/websocket/websocket.go:25`), `event.Config` 9 (`gofiber_contrib/v3/websocket/event/event.go:135`), socketio has no Config struct (package-level vars, `gofiber_contrib/v3/socketio/socketio.go:200-310`, `polling.go:39-60`), `jwtware.Config` 13 (`gofiber_contrib/v3/jwt/config.go:30`), `pasetoware.Config` 8 (`gofiber_contrib/v3/paseto/config.go:18`), otel unexported `config` 20 (18 exported names) behind 22 `With*` options (`gofiber_contrib/v3/otel/config.go:13`), `prometheus.Config` 31 (`gofiber_contrib/v3/prometheus/config.go:32`), `circuitbreaker.Config` 10 (`gofiber_contrib/v3/circuitbreaker/circuitbreaker.go:24`), `loadshed.Config` 3 + `CPULoadCriteria` 4 (`gofiber_contrib/v3/loadshed/loadshed.go:9`, `cpu.go`), `swaggerui.Config` 12 (`gofiber_contrib/v3/swaggerui/swagger.go:19`), `swaggo.Config` 40 (`gofiber_contrib/v3/swaggo/config.go:8`), `casbin.Config` 6, `coraza.Config` 9 exported (+3 unexported), `fgprof.Config` 4, `hcaptcha.Config` 4, `i18n.Config` 7 exported (+2 unexported), `monitor.Config` 11, `newrelic.Config` 8, `opa.Config` 7, `sentry.Config` 3, `spnego.Config` 13, `uptime.Config` 18 (+ `EndpointConfig` 9, `UIConfig`), `testcontainers.Config[T]` 4, `zap.Config` 10 + `zap.LoggerConfig` 4, `zerolog.Config` 13. Storage: `memory.Config` 1, `redis.Config` 16, `postgres.Config` 12, `s3.Config` 7. Template: no Config; the shared `core.Engine` struct has 12 fields (`gofiber_template/template.go:45`).

---

## 1. Routing

See fiber-core.md. In scope only as route-aware helpers: casbin `RoutePermission` enforces `(sub, path, method)` against every spelling of the path the router would accept (as received, slash-trimmed when not `StrictRouting`, lower-cased when not `CaseSensitive`) and adds GET for HEAD unless `DisableHeadAutoRegister` (`gofiber_contrib/v3/casbin/casbin.go:88-141`); opa does the same over the `path` and `method` keys of its input (`gofiber_contrib/v3/opa/fiber.go:113-135`). Both exist so a policy written for one spelling cannot be bypassed by another.

## 2. Context / handler model

See fiber-core.md. Ecosystem notes:
- Middleware stores values with `fiber.StoreInContext(c, key, v)` and reads them with typed `FromContext(ctx any)` accepting `fiber.Ctx`, `*fasthttp.RequestCtx` or `context.Context`: jwt (`gofiber_contrib/v3/jwt/jwt.go:110`, `:375`), paseto (`gofiber_contrib/v3/paseto/paseto.go:56`, `:67`), sentry (`gofiber_contrib/v3/sentry/sentry.go:51`, `:166`), newrelic (`gofiber_contrib/v3/newrelic/fiber.go:109`, `:194`).
- Because the fasthttp `RequestCtx` is recycled, contrib code copies request strings before they can outlive the request: jwt clones the token (`jwt/jwt.go:91`), casbin copies the subject (`casbin/casbin.go:33`), websocket copies params, IP, locals, query, cookies and headers into the `Conn` before the hijack (`websocket/websocket.go:178-189`, `:306-352`), sentry deep-clones the `http.Request` it hands to the Sentry hub (`sentry/sentry.go:89-150`).

## 3. Request binding and validation

See fiber-core.md. No contrib package adds a binder. hcaptcha's default token reader decodes the whole body as JSON `{"hcaptcha_token": ...}` (`gofiber_contrib/v3/hcaptcha/config.go:34-50`).

## 4. Responses and rendering (template engines)

Fiber core's `Views` interface (`Load() error`, `Render(io.Writer, name, binding, layouts...) error`) is documented in fiber-core.md. The engines implementing it live in `gofiber_template`.

### Shared core (`gofiber_template/template.go`)

| feature | symbol | file:line | options and defaults | behaviour notes |
|---|---|---|---|---|
| Engine interface | `IEngine` = `IEngineCore` + `Load()` + `Render(out, template, binding, layout...)` | `gofiber_template/template.go:26` | | what fiber's `Views` sees |
| Core options | `IEngineCore`: `AddFunc`, `AddFuncMap`, `Debug`, `Delims`, `FuncMap`, `Layout`, `Reload`, `PreRenderCheck` | `gofiber_template/template.go:33` | all chainable | `AddFunc`/`AddFuncMap` write `Funcmap` under the mutex; they take effect at the next `Load` |
| Shared state | `Engine{Left, Right, Directory, FileSystem http.FileSystem, Extension, LayoutName, Loaded, ShouldReload, Verbose, Mutex, Funcmap}` | `gofiber_template/template.go:45` | all exported fields | embed FS is supported through `http.FileSystem` (wrap `embed.FS` with `http.FS`) |
| Reload | `Reload(true)` | `gofiber_template/template.go:122`, `PreRenderCheck` `:133` | off | when on, every `Render` sets `Loaded=false` and re-parses the whole tree under the write lock; the steady state is one RLock |
| Binding to map | `AcquireViewContext`, `NewViewContext`, `RangeViewContext`, `ViewContextLen` | `gofiber_template/template.go:157-215` | | accepts `map[string]any`, named map types (`fiber.Map`) and pointers to string-keyed maps; anything else (a struct) yields an empty map for the engines that use these helpers |
| File helpers | `HasExtension`, `TemplateName`, `ReadFile`, `Walk` | `gofiber_template/template.go:270-309` | | template name = path relative to Directory without the extension (`partials/footer`) |

Loading is lazy: no engine constructor parses anything; `Load` runs at fiber's `New` (error only logged, per fiber-core.md) or at the first `Render` (`PreRenderCheck`). A template syntax error is therefore a log line at startup and an error on the request, not a refusal.

### Engines

| engine | package / library | constructors | file:line | layouts | funcs | escaping | notes |
|---|---|---|---|---|---|---|---|
| html | stdlib `html/template` | `New(dir, ext)`, `NewFileSystem(fs, ext)`; extra `Option(opts...)` (template options such as `missingkey=error`) | `gofiber_template/html/html.go:31`, `:36`, `:66`; Load `:75`; Render `:154` | layout name `embed`: a layout calls `{{embed}}` to render the child; several layouts nest | `Funcs(e.Funcmap)` at Load | contextual autoescape (html/template) | a render with layouts clones the parsed set (pooled in a `sync.Pool`) because the `embed` func holds this render's writer (`html.go:179-201`); missing template is an error `render: template %s does not exist` |
| ace | `github.com/yosssi/ace v0.0.5` on html/template | `New`, `NewFileSystem` | `gofiber_template/ace/ace.go:31`, `:47`; Load `:70`; Render `:155` | `embed` | yes | html/template | delims passed as `DelimLeft/DelimRight` |
| amber | `github.com/eknkc/amber` (2017 commit) on html/template | `New`, `NewFileSystem` | `gofiber_template/amber/amber.go:31`, `:45`; Load `:66`; Render `:152` | `embed` | yes (`amber.go:81`) | html/template | library unmaintained since 2017 |
| django | `github.com/flosch/pongo2/v6 v6.1.0` | `New`, `NewFileSystem`, `NewPathForwardingFileSystem(fs, dir, ext)` | `gofiber_template/django/django.go:43`, `:50`, `:58`; Load `:65`; Render `:281` | `embed` variable plus pongo2's own `{% extends %}` | `pongoset.Globals.Update(e.Funcmap)` (`django.go:89`) | `SetAutoEscape(bool)`, default true (`django.go:38`, `:230`) | pongo2's autoescape flag is package-global, so the engine gates renders with different settings behind a process-wide counter and condition variable (`django.go:237-260`); binding keys failing `isValidKey` are skipped (`django.go:206-228`) |
| handlebars | `github.com/mailgun/raymond/v2 v2.0.48` | `New`, `NewFileSystem` | `gofiber_template/handlebars/handlebars.go:27`, `:40`; Load `:54`; Render `:128` | `embed` | `raymond.RegisterHelpers(e.Funcmap)` inside a `sync.Once` (`handlebars.go:63-65`): raymond helpers are process-global, and functions added after the first Load are never registered | raymond's `{{x}}` escaping (library, not verified here) | every template is registered as a partial of every other (`:118`); Render takes the exclusive lock because raymond lazily parses partials without a lock (`:136`) |
| jet | `github.com/CloudyKit/jet/v6 v6.3.3` | `New`, `NewFileSystem` | `gofiber_template/jet/jet.go:26`, `:45`; Load `:65`; Render `:152` | `embed` | `AddGlobal` per func (`jet.go:98-99`) | jet's default escaper (library, not verified here) | `Debug(true)` switches on `jet.InDevelopmentMode()` (`jet.go:85-90`); with a FileSystem jet's `httpfs` loader is used (`jet.go:77`), otherwise the files are walked into an in-memory loader (`jet.go:82`, `:132`) |
| mustache | `github.com/cbroglie/mustache v1.4.2` | `New`, `NewFileSystem`, `NewFileSystemPartials(fs, ext, partialsFS)` | `gofiber_template/mustache/mustache.go:37`, `:49`, `:54`; Load `:69`; Render `:259` | `embed` | n/a (logic-less) | mustache's `{{x}}` escaping (library, not verified here) | every template is also a partial; partials resolve only to loaded files, so includes stay inside the root (`mustache.go:77-107`) |
| pug | `github.com/Joker/jade v1.1.3` on html/template | `New`, `NewFileSystem` | `gofiber_template/pug/pug.go:31`, `:36`; Load `:66`; Render `:146` | `embed` | `Funcs(e.Funcmap)` (`pug.go:76`) | html/template | |
| slim | `github.com/mattn/go-slim v0.0.5` | `New`, `NewFileSystem` | `gofiber_template/slim/slim.go:27`, `:32`; Load `:53`; Render `:126` | `embed` | copied into `slim.Funcs` (`slim.go:93-94`) | go-slim's own (not verified here) | |

Every engine defaults `LayoutName` to `"embed"` and `Delims` to `{{`/`}}` where the language has delimiters.

## 5. Error handling

See fiber-core.md. Ecosystem-specific error behaviour is listed per package below; the recurring pattern is a package-level default handler that writes plain text (`SendString`) or `fiber.NewError`, not a structured body. Exceptions that answer JSON: circuitbreaker (`{"error": ...}`), websocket's panic frame (`{"error":"internal error"}`), socketio's EIO version refusal (`{"code":5,...}`).

## 6. Middleware (contrib)

Each subsection: purpose, config with defaults, behaviour.

### 6.1 websocket (`gofiber_contrib/v3/websocket`)

Upgrades a Fiber request to RFC 6455 over `github.com/fasthttp/websocket` (a gorilla/websocket fork). Handler model: `websocket.New(func(*websocket.Conn), Config) fiber.Handler` (`websocket.go:124`); the handler runs on the hijacked connection after the Fiber chain has unwound.

| field | file:line | default | notes |
|---|---|---|---|
| Next | `websocket.go:28` | nil | skip |
| HandshakeTimeout | `websocket.go:34` | 0 (no deadline) | bounds only the write of the 101; the server's WriteTimeout applies instead when set (`coalesce.go:467-471`) |
| Subprotocols | `websocket.go:39` | nil | negotiated in the server's order of preference (first configured one the client offered), not the client's; with nil, a `Sec-WebSocket-Protocol` set on the response by earlier middleware is kept (`coalesce.go:402-419`) |
| Origins | `websocket.go:44` | empty = **every origin allowed** | case-insensitive exact match; `"*"` also allows all (`websocket.go:146-162`) |
| AllowEmptyOrigin | `websocket.go:50` | false | only consulted when Origins is non-empty and has no `*`; with the default empty Origins a request with no Origin header is accepted, despite the field comment saying absent-Origin is rejected by default (`websocket.go:146-154`) |
| ReadBufferSize, WriteBufferSize | `websocket.go:55` | 1024 each (`websocket.go:134-139`) | do not limit message size |
| WriteBufferPool | `websocket.go:66` | nil (buffer held for the connection's life) | |
| EnableCompression | `websocket.go:72` | false | passed to the upgrader (`coalesce.go:426`); permessage-deflate, "no context takeover" only |
| RecoverHandler | `websocket.go:78` | `defaultRecover`: prints panic and stack to stderr, sends `{"error":"internal error"}` with a 5 s write deadline (`websocket.go:94-104`) | after RecoverHandler the socket is closed; a normal return leaves it open (`websocket.go:195-210`) |

Behaviour:
- No upgrade headers at all: 426 `ErrUpgradeRequired` before any copy (`websocket.go:173-175`). A partial or bad handshake: the upgrader's status, 403 bad Origin, 400 malformed, 405 non-GET, wrapped in `*UpgradeError` (`websocket.go:219-283`) which goes through Fiber's ErrorHandler; `Sec-WebSocket-Version: 13` is added on refusal (`websocket.go:281`). An application-set `Sec-WebSocket-Extensions` is a 500 (`coalesce.go:437-443`).
- The handshake runs the library's net/http `Upgrader` against a fasthttp-backed hijacker, then mirrors the 101 headers onto the fasthttp response (`coalesce.go:20-24`, `:444-466`). The wrapper sets `server.KeepHijackedConns = true` once per server, mutating the Fiber server (`websocket.go:112-120`).
- Writes are coalesced: a reply to a burst of pipelined frames is held up to 1 ms or 64 KiB and sent in one write (`coalesce.go:26-33`).
- **No read limit by default**: `New` never calls `SetReadLimit`; the wrapper's `ReadMessage`/`ReadJSON` enforce `SetReadLimit` also on the inflated size of a compressed message and send close 1009 on overflow (`read.go:29-80`). The underlying library's own default (gorilla: 0 = unlimited) is not on disk to confirm.
- No ping/pong, idle timeout or write timeout is set by the wrapper; all are the application's (or the `event` helper's).
- `Conn` accessors: `Locals`, `Params`, `Query`, `Cookies`, `Headers`, `IP` (`websocket.go:383-447`), copied snapshots of the request; a `Conn` is allocated per upgrade and never pooled (`websocket.go:299-302`). Re-exports close codes, message types, `IsCloseError`, `IsUnexpectedCloseError`, `FormatCloseMessage`, `JoinMessages`, `IsWebSocketUpgrade(c)` (`websocket.go:457-551`).

### 6.2 websocket/event (`gofiber_contrib/v3/websocket/event/event.go`)

A plain-WebSocket event bus (the former `socketio` package's API). `New(callback, websocket.Config...)` and `NewWithConfig(callback, event.Config, websocket.Config...)` (`event.go:409`, `:415`).

| field | file:line | default (`resolveSettings`, `event.go:181`) |
|---|---|---|
| PingInterval | `event.go:139` | package var `PongTimeout` (deprecated), then 25 s (`event.go:106`) |
| PingTimeout | `event.go:142` | 20 s |
| ReadIdleTimeout | `event.go:145` | PingInterval + PingTimeout (45 s) |
| WriteTimeout | `event.go:148` | 10 s |
| MaxMessageSize | `event.go:152` | **1 MiB**, after decompression (`event.go:209`); `math.MaxInt64` to opt out |
| SendQueueSize | `event.go:155` | package var `SendQueueSize` = 100 |
| MaxSendRetry | `event.go:158` | 5 |
| RetrySendTimeout | `event.go:161` | 20 ms |
| RecoverHandler | `event.go:165` | nil: listener panics recovered **silently**; a panic in an EventConnect listener refuses the connection |

Behaviour: sets `SetReadLimit`, read deadline, ping and pong handlers that extend the deadline (`event.go:933-966`). Events `message`, `ping`, `pong`, `disconnect`, `connect`, `close`, `error` (`event.go:41-62`). Global, process-local connection pool keyed by UUID: `EmitTo`, `EmitToList`, `Broadcast`, `Fire`, `On`, `Off` exist as package functions and as methods (`event.go:577-704`, `:1256-1263`). Attributes per connection (`SetAttribute`, `GetIntAttribute`, ...). Graceful shutdown: `Drain()` only sets a flag the caller must check (`event.go:1279`), `CloseAll(ctx, code, reason)` sends close frames and force-closes on ctx expiry (`event.go:1298`). No rooms, no cross-instance adapter.

### 6.3 socketio (`gofiber_contrib/v3/socketio`)

A Socket.IO v5 / Engine.IO v4 wire-protocol server on top of contrib websocket, for `socket.io-client`. `New(callback, websocket.Config...)` (`socketio.go:917`). **Configured by package-level variables**, read once per connection, not safe to change while connections are open (`socketio.go:196`):

| var | file:line | default | notes |
|---|---|---|---|
| PingInterval | `socketio.go:228` | 25 s | EIO PING packets |
| PingTimeout | `socketio.go:233` | 20 s | dropped after PingInterval+PingTimeout with no frame (`ErrHeartbeatTimeout`) |
| HandshakeTimeout | `socketio.go:237` | 10 s | wait for SIO CONNECT after EIO OPEN |
| CloseTimeout | `socketio.go:246` | 5 s | closing handshake drain |
| WriteTimeout | `socketio.go:251` | 0 (none) | per frame |
| MaxPayload | `socketio.go:258` | 1,000,000 bytes, after decompression | advertised in OPEN and enforced with `conn.SetReadLimit` (`socketio.go:1066-1067`); <=0 disables |
| MaxAuthPayload | `socketio.go:265` | 8 KiB | CONNECT auth JSON; must be an object |
| OutboundAckTimeout | `socketio.go:269` | 30 s | for `EmitWithAck` |
| MaxBatchPackets | `socketio.go:275` | 256 | 0x1E-separated packets per frame |
| MaxEventNameLength, MaxNamespaceLength, MaxEventArgs | `socketio.go:280`, `:285`, `:293` | 256 each | |
| SendQueueSize | `socketio.go:297` | 100 | |
| DropFramesOnOverflow | `socketio.go:304` | false: a full queue **tears down the connection** (`ErrSendQueueClosed`); true drops the frame and fires EventError |
| PongTimeout, RetrySendTimeout, MaxSendRetry, ReadTimeout | `socketio.go:205-223` | | deprecated no-ops |
| Logger | `socketio.go:330` | nil: internal warnings and errors (handshake failure, overflow, ack timeout) are **silent** unless set |
| EnablePolling | `polling.go:39` | **false**: HTTP long-polling transport off; when on, polling sessions never upgrade to WebSocket |
| PollingMaxBufferSize | `polling.go:44` | 1,000,000 | |
| MaxPollWait | `polling.go:50` | 30 s | |
| PollQueueMaxFrames | `polling.go:60` | 1024 | |

Behaviour: `EIO` query other than `4` answers 400 `{"code":5,"message":"Unsupported protocol version"}` before upgrade (`socketio.go:1010-1014`); unknown `transport` is 400 `{"code":0,...}` when polling is on. Handshake is synchronous before the user callback (`socketio.go:945`); a callback panic is recovered and logged through `Logger` (`socketio.go:969-975`). API: `EmitEvent`, `EmitArgs`, `EmitWithAck`, `EmitWithAckTimeout`, `EmitWithAckArgs`, `EventPayload.Ack`, `HandshakeAuth()`, `IsPolling()`, package `On` (listeners cannot be unregistered), `Shutdown(ctx)` (`socketio.go:1492-1877`, `:2778`, `:2794`). Namespaces are parsed and validated per connection but **rooms, `join`/`to(room)` and a multi-node adapter are not found** (`grep -rn -i 'room\b\|rooms\|Join\b\|adapter' socketio/*.go` matches only comments). Binary events: packet types are defined (`sioBinaryEvent`, `socketio.go:50`). `socketio/legacy` re-exports the old event-bus API, deprecated in favour of `websocket/event` (`socketio/legacy/README.md`).

### 6.4 jwt (`gofiber_contrib/v3/jwt`, package `jwtware`)

| field | file:line | default |
|---|---|---|
| Next | `config.go:34` | nil |
| SuccessHandler | `config.go:38` | `c.Next()` |
| ErrorHandler | `config.go:43` | missing token (`extractors.ErrNotFound`) -> **400** "missing or malformed JWT"; a `*fiber.Error` keeps its code; anything else 401 "Invalid or expired JWT" (`config.go:141-156`) |
| Realm | `config.go:51` | "Restricted" |
| SigningKey {JWTAlg, Key} | `config.go:56` | required unless one of the next three |
| SigningKeys map[kid]SigningKey | `config.go:61` | wins over JWKS for the same kid |
| Claims | `config.go:65` | `jwt.MapClaims{}`; a struct type is instantiated fresh per request by reflection resolved once (`jwt.go:349-370`) |
| Extractor | `config.go:69` | `extractors.FromAuthHeader("Bearer")` |
| TokenProcessorFunc | `config.go:73` | nil |
| KeyFunc | `config.go:79` | built from keys/JWKS |
| JWKSetURLs | `config.go:90` | none; refresh every 1 h, on unknown kid, rate-limited to 5 min, 10 s timeout, 1 MiB max (`config.go:302-312`) |
| ParserOptions | `config.go:100` | nil; audience/issuer checks are the app's (`jwt.WithAudience`) |
| KnownCriticalHeaders | `config.go:116` | nil: any `crit` token rejected (RFC 7515 4.1.11); naming `b64` panics at New |

Behaviour: config mistakes panic at `New` (no key source, nil key, non-http(s) JWKS URL, `b64` in crit: `config.go:161-218`). Algorithms pinned from configured `JWTAlg`s via `jwt.WithValidMethods` (`jwt.go:31-42`, `config.go:240-271`). The token is cloned off the request buffer (`jwt.go:91`). On rejection a `WWW-Authenticate: Bearer realm=..., error=...` challenge is added unless the response already has one (`challenge.go:72-200`). When the token came from the URL (query/form/param extractor), the response gets `Cache-Control: private` (RFC 6750 2.3) (`jwt.go:112-114`, `:231-270`). Token in context: `jwtware.FromContext(c)` (`jwt.go:375`).

### 6.5 paseto (`gofiber_contrib/v3/paseto`, package `pasetoware`)

| field | file:line | default |
|---|---|---|
| Next | `config.go:22` | nil |
| SuccessHandler | `config.go:26` | `c.Next()` |
| ErrorHandler | `config.go:31` | `defaultErrorHandler`: 400 for missing token and any decrypt/verify failure, 401 for unmarshal or expiry; body is `err.Error()` (`config.go:70-77`) |
| Validate | `config.go:36` | `defaultValidateFunc`: JSON payload, `exp`, `ValidAt(now)`, subject `"user-token"`, audience **`"gofiber.gophers"`** (hard-coded, `payload.go:11`), returns the `data` field (`config.go:79-97`) |
| SymmetricKey | `config.go:42` | required (32 bytes, panics otherwise) unless key pair set |
| PrivateKey, PublicKey | `config.go:48`, `:54` | public mode **requires both** even to verify (`config.go:141`) |
| Extractor | `config.go:58` | `FromAuthHeader("Bearer")` |

Only PASETO **v2** (`paseto.NewV2()`, `helpers.go:22`; library `o1egl/paseto v1.0.0`); no v3/v4. Helper `CreateToken(key, data, duration, purpose)` builds tokens with the same fixed audience and subject (`helpers.go:35`, `payload.go:15-34`). Payload in context: `FromContext` (`paseto.go:67`).

### 6.6 casbin (`gofiber_contrib/v3/casbin`)

Config (`config.go:13`): `ModelFilePath` default `"./model.conf"` (`config.go:44`), `PolicyAdapter` default file adapter `"./policy.csv"` (`config.go:45`), `Enforcer` (built from the two when nil), `Lookup` default returns `""` (`config.go:46`), so with no Lookup **every request is 401**; `Unauthorized` 401, `Forbidden` 403. Enforcer construction error panics at `New` (`casbin.go:26-29`). Handlers: `RequiresPermissions(perms, opts...)` with `MatchAllRule` (default) or `AtLeastOneRule` and `PermissionParserWithSeperator(":")` (`casbin.go:43`, `options.go:6-12`); `RoutePermission()` (`casbin.go:88`, path-spelling aware, see section 1); `RequiresRoles(roles, opts...)` (`casbin.go:145`). Enforcer errors answer a bare 500.

### 6.7 opa (`gofiber_contrib/v3/opa/fiber.go`)

Config (`fiber.go:21`): `RegoQuery` (required, else panic), `RegoPolicy io.Reader`, `IncludeHeaders`, `IncludeQueryString`, `DeniedStatusCode` default **400** (`fiber.go:165`), `DeniedResponseMessage` default "Bad Request", `InputCreationMethod` default `{method, path}` (`fiber.go:179-185`). The policy is prepared once at `New` (`fiber.go:40-46`). A header listed in IncludeHeaders that arrives on several lines is denied (except Cookie) (`fiber.go:66-80`). Eval runs with `context.Background()`, not the request's (`fiber.go:84`, `:88`). Eval error: logged, 500 "Error evaluating rego policy" (`fiber.go:93-98`).

### 6.8 hcaptcha (`gofiber_contrib/v3/hcaptcha`)

Config: `SecretKey`, `ResponseKeyFunc` (default reads JSON body `hcaptcha_token`), `SiteVerifyURL` (default `https://api.hcaptcha.com/siteverify`, `config.go:13`), `ValidateFunc(success, c)`. Token over 32 KiB is 400 (`hcaptcha.go:17`, `:47`). Verification uses package `fasthttp.Do` (`hcaptcha.go:67`), the default fasthttp client, with **no timeout set** by the middleware. Failure: 403 with "unable to check that you are not a robot".

### 6.9 spnego (`gofiber_contrib/v3/spnego`)

Kerberos/SPNEGO (`Authorization: Negotiate`) through gokrb5. `New(cfg) (fiber.Handler, error)` returns an error rather than panicking (`spnego.go:396`). Config (`config.go:40-115`): `Next`, `KeytabLookup` (`NewKeytabFileLookupFunc(files...)`, `NewSystemKeytabLookupFunc()`, `config.go:405`, `:419`; file keytabs re-read when size/mtime change), `Log` (nil keeps gokrb5 diagnostics off the log), `UseFiberLogger`, `Unauthorized`, `FallbackToSystemKeytab`, `KeytabPrincipal`, `MaxClockSkew` (0 = gokrb5's 5 min), `DisablePACDecoding` (false), `RequireHostAddress` (false), `SessionManager` (nil: every request fully validated), `OnSuccess`, `OnError`. Identity via `GetAuthenticatedIdentityFromContext` (`identity.go:17`). Test helper `utils.NewMockKeytab` (`utils/mock_keytab.go:104`).

### 6.10 circuitbreaker (`gofiber_contrib/v3/circuitbreaker/circuitbreaker.go`)

`New(Config) *CircuitBreaker` (`:137`), `Middleware(cb)` (`:189`). `DefaultConfig` (`:65`):

| field | default |
|---|---|
| FailureThreshold | 5 |
| Timeout | 5 s (open duration, and the longest a half-open probe holds its slot) |
| SuccessThreshold | 1 |
| HalfOpenMaxConcurrent | 1 |
| Interval | 0 (failures accumulate until open) |
| Clock | `time.Now` (recovery derived from the clock, no timer goroutine; `Stop()` is a no-op, `:573`) |
| IsFailure | status >= 500, or a non-request error; a 4xx `*fiber.Error` and a request bind error are neutral (`:72-85`, `:248-251`) |
| OnOpen | 503 `{"error":"service unavailable"}` (`:86-90`) |
| OnHalfOpen | **429** `{"error":"service under recovery"}` when half-open slots are full (`:91-95`) |
| OnClose | no-op notification after the closing probe |

Outcomes are matched to the generation of the circuit that admitted the request, so a slow request cannot count against a later circuit (`:116-118`, `:198-215`). State is per process (in memory). Extras: `GetState`, `IsOpen`, `Reset`, `ForceOpen`, `ForceClose`, `SetTimeout`, `Metrics`, `GetStateStats`, `HealthHandler` (503 JSON when open, `:667-682`), deprecated manual protocol `AllowRequest`/`ReleaseSemaphore`/`ReportSuccess`/`ReportFailure` (`:580-616`).

### 6.11 loadshed (`gofiber_contrib/v3/loadshed`)

Config (`loadshed.go:9`): `Next`, `Criteria LoadCriteria` (interface `Metric(ctx)`, `ShouldShed(metric)`, `cpu.go`), `OnShed`. Default criteria `CPULoadCriteria{LowerThreshold 0.90, UpperThreshold 0.95, Interval 10 s, Getter gopsutil}` (`loadshed.go:24-31`). Metric is **host-wide CPU percent** from `gopsutil cpu.PercentWithContext` (`cpu.go:178`), sampled by a background goroutine started lazily on the first request and stopped only by `Stop()` (`cpu.go:38-75`). Between the thresholds the shed probability rises linearly; above Upper every request is shed (`cpu.go:160-170`). Shed answer: `OnShed` or 503 `fiber.NewError` (`loadshed.go:95-100`). A metric error lets the request through (`loadshed.go:90`).

### 6.12 coraza (`gofiber_contrib/v3/coraza/coraza.go`)

OWASP Coraza WAF. `New(Config)` (`:169`) or `NewEngine(cfg)` + `Engine.Middleware(MiddlewareConfig)` (`:188`, `:258`) with `Reload()` (`:464`), `SetBlockMessage`, `Metrics()`. Config (`:50`): `Next`, `BlockHandler` (default sets `X-WAF-Blocked: true` and returns `fiber.NewError(status, message)`, `:634-637`), `ErrorHandler`, `DirectivesFile []string` (none: engine starts **without rules**), `RootFS`, `BlockMessage`, `LogLevel` (Info), `RequestBodyAccess` (**true**, `:79`), `MetricsCollector` (in-memory default, `metrics.go`). Request phases only: the response is not inspected (`grep -n 'ProcessResponse' coraza.go` finds nothing). Multipart bodies are inspected through a copy (`:811-908`).

### 6.13 prometheus (`gofiber_contrib/v3/prometheus`)

One middleware both instruments and serves the scrape endpoint. Config (`config.go:32-188`), `ConfigDefault` (`config.go:203`):

| field | default |
|---|---|
| ServiceName | "" (const label `service` omitted) |
| Namespace | "http" |
| Subsystem | "" |
| MetricsPath | "/metrics" (exact path, trailing slashes ignored) |
| Labels | none; reserved/`__` names panic |
| Registerer / Gatherer | a **private registry** (not the global default) |
| DisableGoCollector / DisableProcessCollector | false |
| RequestDurationBuckets | 0.005 ... 60 s, 16 buckets (`config.go:192`) |
| Request/ResponseSizeBuckets | 256 B ... 5 MiB |
| NativeHistogramBucketFactor / MaxBucketNumber / MinResetDuration | 0 / 0 / 0 (classic only) |
| TrackUnmatchedRequests | false (unmatched routes not recorded) |
| UnmatchedRouteLabel | "/__unmatched__" |
| EnableOpenMetrics / EnableOpenMetricsTextCreatedSamples | false |
| DisableExemplars | false (trace exemplars on sampled spans) |
| DisableCompression | false (gzip/zstd scrape) |
| MetricsMaxRequestsInFlight / MetricsTimeout | 0 / 0 (unlimited) |
| MetricsErrorLog | nil (errors not logged) |
| MetricsErrorHandling | `promhttp.HTTPErrorOnError` |
| DisabledMetrics | none |
| SkipURIs / SkipStatusCodes / SkipStatusClasses | none |
| DynamicLabels | none (each value a new series) |
| Next | nil |

Families: `requests_total`, `requests_status_class_total`, `request_duration_seconds`, `request_size_bytes`, `response_size_bytes`, `requests_in_progress` (`config.go:23-28`), labels `status_code|status_class, method, path` where path is the **route pattern** (`prometheus.go:625-633`). The scrape answer carries `Cache-Control: no-store`, GET/HEAD only (`prometheus.go:852-864`). The endpoint has **no authentication**; gating is the app's `Next`. Bundled Grafana dashboards (`prometheus/grafana/*.json`). Config errors panic at New.

### 6.14 otel (`gofiber_contrib/v3/otel`)

`New(opts ...Option)` (`fiber.go:71`; `Middleware` deprecated alias `:85`). Options (`config.go:49-226`): `WithNext`, `WithTracerProvider` (default global), `WithMeterProvider` (global), `WithLoggerProvider` (none: no OTel log record), `WithPropagators` (global), `WithResponsePropagators`, `WithTraceResponseHeader`, `WithSpanNameFormatter` (default `"METHOD /route/:pattern"`, method only when unmatched, `fiber.go:478-484`), `WithPort`, `WithCustomAttributes`, `WithCustomMetricAttributes`, `WithCustomResponseAttributes`, `WithCustomResponseMetricAttributes`, `WithPublicEndpoint`/`WithPublicEndpointFn` (new root span, incoming context only linked), `WithSpanStartOptions`, `WithCapturedRequestHeaders`, `WithCapturedResponseHeaders`, `WithRedactedQueryParams` (on top of semconv's sensitive list, value "REDACTED", `semconv.go:426-449`), `WithClientIP` (default **true**, `fiber.go:73`), `WithCollectClientIP` (alias), `WithoutMetrics`.

Behaviour: server span kind; status from the HTTP code (5xx = Error); a panic is recorded with stack (`span.End(WithStackTrace)`), marked `error.type=panic` and **not recovered** (`fiber.go:59-64`, `:399-415`); errors are added as an exception event with copied text rather than `RecordError` (`fiber.go:279-281`). Metrics: `http.server.request.duration` (s, semconv buckets 5 ms to 10 s), `http.server.request.body.size`, `http.server.response.body.size`, `http.server.active_requests` (`fiber.go:31-56`, `metrics.go:49-97`). Logs: one record per request with severity by status (`logs.go:14-88`).

### 6.15 sentry (`gofiber_contrib/v3/sentry`)

Config: `Repanic` false, `WaitForDelivery` false, `Timeout` 2 s (`config.go:33-37`). Per request: clones the global hub, sets the converted request and the **first 10 KiB of the body** on the scope (`sentry.go:18`, `:34-50`); hub in context (`GetHubFromContext`, `MustGetHubFromContext`, `sentry.go:155-172`). Recovers panics and reports them; with the default `Repanic: false` the panic is **swallowed** and the handler returns nil, so Fiber answers with whatever response was already set (status 200 when nothing was written) (`sentry.go:54-73`). Returned errors are not reported (only panics). Header scrubbing is left to sentry-go (not verified here).

### 6.16 newrelic (`gofiber_contrib/v3/newrelic/fiber.go`)

Config (`:25`): `License` (required unless `Application`, else panic `:78-80`), `AppName`, `Enabled` (default false), `TransportType` (**declared but never read**: `grep -n TransportType` finds only the field, `:34`), `Application`, `ErrorStatusCodeHandler`, `Next`, `RequestHeaderFilter` (default filter). Transaction named `METHOD /route` (`:208-214`), stored in Fiber context and in `c.Context()`; returned errors noticed with class/attributes/stack when the error provides them.

### 6.17 zap (`gofiber_contrib/v3/zap`)

Request logger. Config (`config.go:10`): `Next`, `SkipBody`, `SkipResBody`, `GetResBody`, `SkipURIs` (exact path), `Logger` (default `zap.NewProduction()` created at package init, `config.go:74`), `Fields` default `ip, latency, status, method, url`, `FieldsFunc`, `Messages` ("Server error", "Client error", "Success"), `Levels` (Error, Warn, Info) (`config.go:77-84`). Calls the app ErrorHandler itself so the logged status is final (`zap.go:73`), the same pattern as core logger. Sensitive request headers (`authorization`, `proxy-authorization`, `cookie`, `x-api-key`, `x-auth-token`) redacted as `[REDACTED]` (`zap.go:280-300`). Also `NewLogger(LoggerConfig{CoreConfigs, ZapOptions, ExtraKeys, SetLogger})` implementing Fiber's `log.AllLogger` (`logger.go:16-336`).

### 6.18 zerolog (`gofiber_contrib/v3/zerolog/config.go`)

Config (`:49`): `Next`, `Skip`, `SkipField`, `GetResBody`, `Logger` (default stderr logger), `GetLogger(c)`, `Fields` default `ip, latency, status, method, url, error` (`:426`), `SkipHeader`, `RedactHeader` (default redacts sensitive headers, `:427`), `WrapHeaders`, `FieldsSnakeCase`, `Messages`, `Levels`. 23 field constants (`:15-37`) including `body`, `resBody`, `reqHeaders`, `queryParams`, `requestId`.

### 6.19 i18n (`gofiber_contrib/v3/i18n`)

`New(*Config) *I18n` (`i18n.go:22`); `Localize(c, id | *i18n.LocalizeConfig)` and `MustLocalize` (panics) (`i18n.go:94`, `:115`). Config defaults (`config.go:64-72`): `RootPath "./example/localize"` (the package's own example folder), `DefaultLanguage` English, `AcceptLanguages` [Chinese, English], `FormatBundleFile "yaml"`, `UnmarshalFunc yaml.Unmarshal`, `Loader os.ReadFile` (or `EmbedLoader`), `LangHandler` = `?lang=` then the raw `Accept-Language` header (`config.go:77-91`). The raw header value (e.g. `en-US,en;q=0.9`) is used as the map key with no q-value parsing or matching, so anything but an exact tag falls back to the default language (`i18n.go:121-126`). Bundle files are loaded at New; a missing file panics (`i18n.go:47-56`). Adds `Vary: Accept-Language`.

### 6.20 monitor (`gofiber_contrib/v3/monitor`)

Dashboard and JSON of process, runtime, system (gopsutil) and HTTP stats. Config (`config.go:28-81`): `Next`, `Title` "Fiber Monitor", `Description`, `Footer`, `FaviconURL`, `Refresh` 3 s (min 1 s), `APIOnly` false, `EnableGCPauseMetrics` false, `CustomHead`, `FontURL` (Google Fonts), `ChartJSURL` (jsDelivr chart.js 2.9) (`config.go:19-21`). Inverted `Next` contract: requests where `Next` returns true are instrumented as app traffic, the rest are served the monitor (`monitor.go:76-84`). JSON when `Accept` prefers it or `APIOnly` (`monitor.go:125-134`). No auth.

### 6.21 uptime (`gofiber_contrib/v3/uptime`)

Probes configured endpoints on a schedule and stores heartbeats for a status page. Config (`config.go:49`): `App` (required), `Next`, `ServiceID/Name/Description`, `Endpoints []EndpointConfig{ID, Name, URL, Method, Headers, ExpectedStatusCodes, Interval, Timeout (5 s)}`, `OnProbeResult`, `SampleInterval` 3 s, `RetentionDays` 90, `DaysToShow` 30, `Timezone`, `NodeID/InstanceID/IDGenerator`, `Store *fiberredis.Storage` or `Storage uptimestorage.Store` (one required, `uptime.go:105-118`), `StorageKeyPrefix "fiber:uptime"`, `UI{Path "/uptime", ...}` (`config.go:19-30`). Probe client does not follow redirects (`uptime.go:284-290`); stops on `OnPreShutdown` (`uptime.go:296`). Serves dashboard and status JSON, GET/HEAD only. `RemoveService` deletes a retired service's history (`uptime.go:144`).

### 6.22 fgprof (`gofiber_contrib/v3/fgprof`)

Serves `Prefix + "/debug/fgprof"` (`fgprof.go:64`). Config: `Next`, `Prefix` "", `MaxConcurrent` 4, `MaxSeconds` 60 (`config.go:31-35`). `?seconds=` default 30, above MaxSeconds is 400, above MaxConcurrent concurrent profiles 503 (`fgprof.go:30-58`). No auth.

### 6.23 swaggerui and swaggo

See section 19.

### 6.24 testcontainers

See section 16.

## 7. Auth

Contrib provides: JWT (6.4), PASETO v2 (6.5), Kerberos/SPNEGO (6.9), hCaptcha (6.8), Casbin RBAC/ABAC (6.6), OPA/Rego (6.7). Basic auth, key auth, CSRF, session: see fiber-middleware.md. OAuth2/OIDC login flow: not found (`grep -rli 'oauth2\|oidc' gofiber_contrib/v3 --include='*.go'` matches swaggo's Swagger UI `OAuthConfig`, `gofiber_contrib/v3/swaggo/config.go:217`, and nothing else).

## 8. Sessions and cookies

See fiber-middleware.md (session middleware). The ecosystem's part is the storage backends of section 17, which back session, csrf, limiter, cache and idempotency.

## 9. Security

See fiber-middleware.md for CSRF, CORS, helmet, proxy trust. Ecosystem: Coraza WAF (6.12); websocket Origin check (6.1, allow-all by default).

## 10. Rate limiting, idempotency, circuit breaking, load shedding

Circuit breaker (6.10) and CPU load shedding (6.11) are contrib. Limiter and idempotency: see fiber-middleware.md; their distributed state comes from a storage backend (section 17).

## 11. Compression and caching

See fiber-middleware.md. Ecosystem: WebSocket permessage-deflate (6.1, off by default); prometheus scrape gzip/zstd (6.13).

## 12. Static files, uploads, ranges

See fiber-core.md / fiber-middleware.md.

## 13. Realtime

Covered in 6.1 (websocket), 6.2 (websocket/event) and 6.3 (socketio). Summary:

| concern | websocket | websocket/event | socketio |
|---|---|---|---|
| read limit | none unless `SetReadLimit` | 1 MiB default | 1,000,000 default |
| ping / liveness | none | ping 25 s, dead after 45 s | EIO ping 25 s, dead after 45 s |
| write timeout | none | 10 s | 0 (none) |
| compression | `EnableCompression` false | inherits | inherits |
| subprotocols | server-preference order | inherits | n/a |
| origin | all allowed when `Origins` empty | inherits | inherits |
| broadcast | none | process-local pool | process-local pool |
| rooms / multi-node | none | none | none |
| SSE | not found in contrib (`grep -rln 'text/event-stream' gofiber_contrib/v3 --include='*.go'` matches only `otel/otel_test.go`, a test); see fiber-core.md for `SendStreamWriter` | | |

## 14. Server and lifecycle

See fiber-core.md. Ecosystem hooks into it: websocket flips `fasthttp.Server.KeepHijackedConns` (6.1); uptime registers `OnPreShutdown` (6.21); `event.CloseAll` and `socketio.Shutdown` are meant to be called from a shutdown hook (6.2, 6.3); testcontainers registers Services (section 16).

## 15. Observability

Contrib: otel (6.14), prometheus (6.13), sentry (6.15), newrelic (6.16), zap (6.17), zerolog (6.18), monitor (6.20), uptime (6.21), fgprof (6.22), circuit breaker `HealthHandler` (6.10). Request id, pprof, expvar, healthcheck and core logger: see fiber-middleware.md.

## 16. Testing support

| feature | symbol | file:line | notes |
|---|---|---|---|
| Testcontainers as Fiber Services | `AddService[T](cfg *fiber.Config, Config[T]) (*ContainerService[T], error)` | `gofiber_contrib/v3/testcontainers/testcontainers.go:181` | appends to `fiber.Config.Services`, so the app starts the container on boot and terminates it on shutdown; `Config[T]{ServiceKey, Image, Run, Options}` (`config.go:10`), helpers `NewModuleConfig` (`config.go:35`) and `NewContainerConfig` (`config.go:59`); `ContainerService` has `Key`, `Container`, `Start`, `State`, `Terminate` (`testcontainers.go:86-151`) |
| Mock storage | `mockstorage` | `gofiber_storage/mockstorage/mockstorage.go` | in-memory Storage whose every method can be overridden by a func field (`SetFunc`, `ResetWithContext`, ...) |
| Storage test helpers | `testhelpers` | `gofiber_storage/testhelpers/` | testcontainers-based helpers for the backend test suites |
| Mock Kerberos keytab | `utils.NewMockKeytab` | `gofiber_contrib/v3/spnego/utils/mock_keytab.go:104` | |

## 17. Storage, cache backends, database integration

### Interface (`gofiber_storage/storage.go`)

`Storage` (`storage.go:17`): `Get`/`GetWithContext(key) ([]byte, error)` (missing key = `nil, nil`), `Set`/`SetWithContext(key, val, exp)` (exp 0 = no expiry; **empty key or value is ignored without an error**, `storage.go:32`), `Delete`/`DeleteWithContext` (missing key not an error), `Reset`/`ResetWithContext` (delete all keys), `Close`. `StorageWithConn[T]` adds `Conn() T` (`storage.go:8`). Fiber's core declares the same interface as `fiber.Storage` (`gofiber_fiber/storage_interface.go:10`). No atomic operations (increment, compare-and-set, set-if-absent) and no key listing are in the interface; some backends add `Keys()` outside it.

### memory (`gofiber_storage/memory`)

`Config{GCInterval}` default 10 s (`config.go:15`). Map plus RWMutex; values copied on Set and Get (`memory.go:66-128`); expiry checked on Get and swept by a GC goroutine every GCInterval (`memory.go:203-233`); `Reset` swaps the map; `Close` stops the GC; after Close every call returns `ErrClosed`. **No size limit and no eviction**. Extras: `Conn()` returns a cloned map, `Keys()` (`memory.go:236`, `:244`).

### redis (`gofiber_storage/redis`, go-redis/v9 v9.24.1)

Config (`config.go:9`, defaults `config.go:96-113`): `Host 127.0.0.1`, `Port 6379`, `Username`, `Password`, `Database 0`, `URL` (overrides), `Addrs` (cluster/sentinel/ring via `UniversalClient`), `MasterName`, `ClientName`, `SentinelUsername/Password`, `Reset false` (flush at start), `TLSConfig`, `PoolSize 10*GOMAXPROCS`, `IsClusterMode false`, `SkipConnectionCheck false`. `New` pings and **panics** on failure (`redis.go:115-117`). TTL passed to go-redis `Set(ctx, key, val, exp)` (`redis.go:174`). `Reset` is **`FLUSHDB` on every node**: it wipes the whole logical database, not only Fiber's keys; there is no key prefix option (`redis.go:199-207`). Extras: `NewFromConnection`, `Conn()`, `Keys()` via SCAN (`redis.go:242`).

### postgres (`gofiber_storage/postgres`, pgx/v5 v5.13.0)

Config (`config.go:13`, defaults `config.go:78-88`): `DB *pgxpool.Pool` (reuse), `ConnectionURI`, `Host 127.0.0.1`, `Port 5432`, `Username`, `Password`, `Database "fiber"`, `Table "fiber_storage"`, `SSLMode "disable"`, `Reset false`, `Unlogged false`, `GCInterval 10 s`. At New: creates the table `k TEXT PRIMARY KEY, v BYTEA, e BIGINT` and an index on `e` if missing, checks the schema and **panics** on mismatch or connection error (`postgres.go:42-52`, `:107-210`). Upsert with `ON CONFLICT`; expiry in Unix seconds checked on Get; GC `DELETE ... WHERE e <= now AND e != 0` every GCInterval (`postgres.go:201`, `:333`); `Reset` = `TRUNCATE` (`postgres.go:200`).

### s3 (`gofiber_storage/s3`, aws-sdk-go-v2)

Config (`config.go:6`, defaults `config.go:43-51`): `Bucket`, `Endpoint`, `Region`, `RequestTimeout 0` (none), `Reset false`, `Credentials{AccessKey, SecretAccessKey}`, `MaxAttempts 3`. Expiry stored as object metadata `x-amz-meta-exp` and checked only on Get (`s3.go:32`, `:101-130`): **expired objects stay in the bucket** (no GC; a bucket lifecycle rule is the operator's). `Reset` lists and batch-deletes every object in the bucket (`s3.go:204-240`). Extras: `CreateBucket`, `DeleteBucket`, `DeleteMany`, `SetWithChecksum` (`s3_methods.go:16-74`). New panics on SDK config error.

### Other backends (one line each)

TTL column: how expiry is implemented. "GC" means a sweeper goroutine with a `GCInterval`.

| backend | driver | TTL | Reset / notes |
|---|---|---|---|
| aerospike | aerospike-client-go/v8 | record TTL in whole seconds, rounded up (`aerospike/aerospike.go:323-335`) | |
| arangodb | arangodb/go-driver | `exp` field + GC (AQL remove) | collection `Truncate` |
| azureblob | azure-sdk-for-go azblob | `exp` metadata, checked on Get, no GC | list + delete each blob |
| badger | dgraph-io/badger/v3 | expiry on Set (`badger.go:172-174`); has a GCInterval | embedded |
| bbolt | go.etcd.io/bbolt | **none: `exp` is accepted and silently ignored**, the value is stored forever (`bbolt/bbolt.go:149-167`) | embedded; `ErrReadOnly` in read-only mode |
| cassandra | gocql | `expires_at` column, `ErrKeyExpired` | `TRUNCATE TABLE` |
| clickhouse | clickhouse-go/v2 | expiration column + GC | |
| cloudflarekv | cloudflare-go | native `expiration_ttl`, **minimum 60 s, shorter TTLs rounded up** (`cloudflarekv.go:21`, `:102-104`) | list + delete keys |
| coherence | Oracle coherence-go-client/v2 | `PutWithExpiry`; optional near cache | `Truncate` |
| couchbase | couchbase/gocb/v2 | native `Expiry` | `FlushBucket` (whole bucket) |
| dynamodb | aws-sdk-go-v2 | `exp` attribute for DynamoDB TTL, also checked on Get (TTL deletion is eventual) | scan + delete |
| etcd | etcd client/v3 | leases | delete prefix "" (all keys) |
| firestore | cloud.google.com/go/firestore | `exp_at` field, checked on Get (expired doc deleted then) | bulk delete |
| leveldb | syndtr/goleveldb | JSON envelope `expire_at` + GC | embedded |
| memcache | bradfitz/gomemcache | native expiration | `DeleteAll`: flushes **every** key on the servers (`memcache.go:44`) |
| minio | minio-go/v7 | `exp` metadata, checked on Get | list + delete |
| mockstorage | none | in-memory, overridable funcs | testing |
| mongodb | mongo-driver/v2 | `exp` field + TTL index `expireAfterSeconds 0` | `DeleteMany({})` |
| mssql | go-mssqldb | `e` column + GC; table name validated by regex | `sqlReset` |
| mysql | go-sql-driver/mysql | `e` column + GC; warns when the index on `e` cannot be added | `sqlReset` |
| nats | nats.go v1.56.0 | `Expiry` in the stored envelope, checked on read (`nats.go:73`, `:439-445`) | New panics if bucket setup fails when Reset is requested |
| neo4j | neo4j-go-driver/v5 | node property `e` + GC (Cypher delete) | Cypher reset |
| pebble | cockroachdb/pebble | `expires` envelope + GC scan | embedded |
| ristretto | dgraph-io/ristretto v0.2.0 | TTL passed to the cache (a cache library, so entries may be evicted; library behaviour not verified here) | `Clear` |
| rueidis | redis/rueidis | native TTL; optional client-side cache `CacheTTL` | `FLUSHDB` per node |
| scylladb | gocql | `USING TTL`, capped at 20 years | reset query |
| sqlite3 | mattn/go-sqlite3 (cgo) | `e` column + GC; table name regex | `sqlReset` |
| surrealdb | surrealdb.go | `exp` field + GC | delete table |
| valkey | valkey-io/valkey-go | native TTL; optional client-side cache | `FLUSHDB` per node |

postgres, mysql, mssql and sqlite3 carry a `CREATE TABLE` statement run at New (`mysql/mysql.go:56`, `mssql/mssql.go:45`, `sqlite3/sqlite3.go:47`); postgres, redis, s3 and mysql constructors panic on failure (`mysql/mysql.go:96-131`); the others were not checked one by one. Database integration beyond KV (ORM, migrations, query builder): not in this ecosystem (`ls gofiber_storage` lists only KV drivers).

## 18. Jobs, queues, cron, scheduling, pub/sub

Not found in contrib or storage (`grep -rli 'cron\|job queue\|scheduler' gofiber_contrib/v3 gofiber_storage --include='*.go' | grep -v _test` matches only a comment in `socketio/socketio.go:1626` about the Go scheduler). The only background loops are the storage GC tickers, loadshed's CPU sampler and uptime's prober. The websocket event pool and socketio pool are process-local broadcast, not pub/sub across instances.

## 19. OpenAPI / docs / Swagger

Neither package derives OpenAPI from handler types; both only serve a document produced elsewhere.

### swaggo (`gofiber_contrib/v3/swaggo`)

Serves Swagger UI plus `doc.json` from what `swag init` generated: the user annotates handlers with swaggo comments (`@Summary`, `@Param`, `@Router`, ...), runs the `swag` CLI, which writes a `docs` package that registers itself with `swag.Register`; the middleware reads it with `swag.ReadDoc(InstanceName)` (`swagger.go:73`; README `swaggo/README.md:46`). swag v1.16.6 emits Swagger 2.0. Route: mount on a wildcard (`app.Get("/swagger/*", swaggo.HandlerDefault)`, `swagger.go:26`); `""` and `/` redirect 301 to `index.html` (`swagger.go:79`); assets from embedded `swaggo/files/v2` (`swagger.go:87`); `X-Forwarded-Prefix` honoured only from a trusted proxy (`swagger.go:134`). Config (`config.go:8-186`) mirrors Swagger UI options (40 fields: `URL`, `DeepLinking` true, `DocExpansion "list"`, `DefaultModelsExpandDepth 1`, `SyntaxHighlight agate`, `OAuth`, `PersistAuthorization`, `CustomStyle`, `CustomScript`, ...; defaults `config.go:257-277`). No auth.

### swaggerui (`gofiber_contrib/v3/swaggerui/swagger.go`)

Serves a user-supplied OpenAPI/Swagger file (JSON or YAML) and a Swagger UI page via go-openapi `docui`. Config (`:19`), defaults (`:71-78`): `BasePath "/"`, `FilePath "./swagger.json"`, `FileContent` (overrides FilePath), `Path "docs"`, `Title "Fiber API documentation"`, `CacheAge 3600` (spec served with `Cache-Control: public, max-age=3600`, `:145`), `SwaggerURL`, `SwaggerPresetURL`, `SwaggerStylesURL`, `Favicon32/16`. The spec URL is `BasePath + FilePath`, so the file path appears in the URL (`:138`). A missing file panics; an unreadable or unparseable file calls **`log.Fatalf`, exiting the process** before the panic line (`:118`, `:130`). UI assets come from the docui default (a CDN) unless `SwaggerURL` is set.

## 20. Config, env, i18n, CLI, code generation, misc

- i18n: 6.19.
- Code generation: only external (`swag init` for swaggo, section 19).
- Env/config loading, CLI: not found in contrib (`ls gofiber_contrib/v3`).
- Templates' function maps and engine options: section 4.

---

## Notable design traits

- **Origin check is open by default**: websocket with empty `Origins` accepts every Origin, including none; `AllowEmptyOrigin`'s "default false" only bites once a list is set (`gofiber_contrib/v3/websocket/websocket.go:146-154`).
- **Raw websocket has no message-size limit, no ping, no idle or write timeout** unless the handler sets them; the `event` helper and socketio add 1 MiB / 1 MB limits and 25 s + 20 s heartbeats.
- socketio is configured through **mutable package-level globals** (`socketio.go:200-310`, `polling.go:39-60`) and has a nil `Logger` by default, so handshake failures and queue overflows are silent; a full send queue disconnects the client by default.
- Realtime state (connection pools, Broadcast, `On` listeners) is **process-global and single-node**; no rooms, no Redis/NATS adapter.
- Config mistakes are mostly **panics at New**, sometimes `log.Fatalf` (swaggerui exits the process on a bad spec), sometimes a returned error (spnego); there is no aggregated startup check.
- Defaults that look like sample data ship as real defaults: casbin `./model.conf` + `./policy.csv` and a `Lookup` returning "" (every request 401), i18n `RootPath "./example/localize"` with [zh, en], PASETO audience `"gofiber.gophers"` for every app.
- Status choices differ from common practice: jwt answers a missing token with **400** (not 401), PASETO decrypt failures 400, OPA denial **400** by default, circuit breaker half-open saturation **429**.
- Error bodies are plain text by default (`SendString`), not a structured error format; PASETO's default handler echoes the library's error text to the client.
- **sentry swallows panics by default** (`Repanic: false`), leaving a 200 if nothing was written; otel records panics but deliberately does not recover.
- Contrib code is careful about fasthttp buffer reuse (copies before retaining, websocket snapshots request data before hijack), which shows the underlying hazard: values from `fiber.Ctx` alias buffers recycled after the handler returns.
- Observability endpoints (`/metrics`, monitor, fgprof, swagger UI, uptime) have **no authentication**; gating is left to `Next` or route placement. monitor's `Next` is inverted (true = instrument, false = serve the dashboard).
- Storage `Set` with an empty key or value is **silently ignored** (`gofiber_storage/storage.go:32`); `Reset` on redis/valkey/rueidis/memcache/couchbase wipes the entire database/bucket/server, not just the app's keys, and there is no key-prefix option on redis.
- Object-store backends (s3, minio, azureblob) only check expiry on read and never delete expired objects; cloudflarekv silently raises TTLs under 60 s to 60 s; bbolt ignores the expiration argument altogether.
- memory storage is an unbounded map with a 10 s sweeper; no size cap or eviction.
- Template engines parse lazily (first Render or fiber's New, where an error is only logged); handlebars helpers and pongo2 autoescape are process-global, which the engines work around with a `sync.Once` and a global gate.
- OpenAPI is never derived from types: swaggo needs annotations plus the `swag` CLI (Swagger 2.0 output), swaggerui serves a hand-written file.
- loadshed sheds on **host-wide** CPU (gopsutil), not process CPU or queue depth, and a sampler goroutine runs from the first request until `Stop()`.
- hcaptcha calls `fasthttp.Do` without a timeout; newrelic's `TransportType` field is declared but never read.

## Docs-claimed but not in source

Method: each line of `docs/research/framework-gap/fiber.md` sections 17 and 18 (lines 255-284) and the template lines (34, 48, 58, 146, 185-186) checked against the Config fields and exported functions found above.

- None of the claimed packages or options is missing from source. Claims that hold only in part:
  - websocket `AllowEmptyOrigin`: docs list it as an option without qualification; in source it has no effect unless `Origins` is non-empty (`websocket.go:146-154`).
- Storage: docs line 282 says `Set` takes an expiration (0 none) as the interface contract; bbolt accepts it and ignores it, so a value set with a TTL on bbolt never expires (`gofiber_storage/bbolt/bbolt.go:149-167`).
- The docs' list of 33 storage names matches the source.

## In source but not in the docs inventory

- `websocket/event`: a separate event-bus package with its own `Config` (PingInterval, PingTimeout, ReadIdleTimeout, WriteTimeout, MaxMessageSize 1 MiB, SendQueueSize, MaxSendRetry, RetrySendTimeout, RecoverHandler), `Drain`, `IsDraining`, `CloseAll` (`event.go:135-170`, `:1267-1344`).
- `socketio/legacy` shim, socketio HTTP long-polling (`EnablePolling`, `PollingMaxBufferSize`, `MaxPollWait`, `PollQueueMaxFrames`), `HandshakeAuth`, `IsPolling`, `Shutdown`, `Logger` hook, `MaxNamespaceLength`, `CloseTimeout`, `HandshakeTimeout`.
- websocket: `UpgradeError`/`NewUpgradeError`, write coalescing, `SetReadLimit` covering inflated size, `IsWebSocketUpgrade`.
- jwt: RFC 6750 `WWW-Authenticate` challenges, automatic `Cache-Control: private` for URL-borne tokens, JWKS refresh policy (1 h, 5 min rate limit, 10 s timeout, 1 MiB cap), algorithm pinning from `JWTAlg`.
- otel: `WithLoggerProvider` (OTel log record per request), `WithCollectClientIP` alias, semconv query redaction list.
- prometheus: `Namespace`, `DisableGoCollector`, `DisableProcessCollector`, `TrackUnmatchedRequests`, `UnmatchedRouteLabel`, `DisableExemplars`, `DisableCompression`, `MetricsErrorLog`, `MetricsErrorHandling`, `DisabledMetrics`, `SkipStatusCodes`, `SkipStatusClasses`, `DynamicLabels`, bundled Grafana dashboards.
- circuitbreaker: `IsOpen`, `GetStateStats`, deprecated `AllowRequest`/`ReleaseSemaphore`/`ReportSuccess`/`ReportFailure`, no-op `Stop`.
- coraza: `Engine` API with `Reload`, `SetBlockMessage`, `Metrics`, `MiddlewareConfig`, `X-WAF-Blocked` header.
- monitor: `Description`, `Footer`, `CustomHead`, `FontURL`, `ChartJSURL`; inverted `Next` semantics.
- fgprof: `MaxConcurrent` 4, `MaxSeconds` 60.
- spnego: `NewKeytabFileLookupFunc`, `NewSystemKeytabLookupFunc`, `FallbackToSystemKeytab`, `KeytabPrincipal`, `MaxClockSkew`, `DisablePACDecoding`, `RequireHostAddress`, `SessionManager`, `OnSuccess`, `OnError`, mock keytab utils.
- uptime: `RemoveService`, `NewRedisStore`, pluggable `uptimestorage.Store`, `OnProbeResult`.
- zap: `NewLogger(LoggerConfig)` implementing Fiber's logger interface, `FieldsFunc`, `SkipBody`, `SkipResBody`, built-in header redaction.
- zerolog: `FieldsSnakeCase`, 23 field constants.
- casbin: `RoutePermission` path-spelling enforcement; opa the same over its input.
- storage: `StorageWithConn[T]` interface, per-backend `Conn()`, `Keys()` on some, `ErrClosed` after Close; s3 `CreateBucket`/`DeleteBucket`/`DeleteMany`/`SetWithChecksum`.
- template: shared `core.Engine` with `Reload`, `Debug`, `Delims`, `Layout`, `AddFunc(Map)`; html `Option(...)`; django `SetAutoEscape` and `NewPathForwardingFileSystem`; mustache `NewFileSystemPartials`; binding helpers `AcquireViewContext` and friends.
