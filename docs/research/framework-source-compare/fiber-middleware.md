# Fiber v3 middleware: source inventory

- Repo: github.com/gofiber/fiber (v3), cloned shallow at `gofiber_fiber/`
- Commit: `55f3db4051f333b72d83db7f2e8f7ece70fc3fd4`
- Nearest tag: HEAD is after v3.7.0
- Date read: 2026-12-05
- Scope: every package under `gofiber_fiber/middleware/` (33 packages). Core (router, ctx, bind, app, client) is in `fiber-core.md`.
- Method: read only (grep, sed); nothing built or run. Every `file:line` is relative to the repo root, `gofiber_fiber/...`.

## Exported-symbol counts

`grep -rn --include='*.go' --exclude='*_test.go' -E '^func [A-Z]|^func \([^)]*\) [A-Z]|^type [A-Z]' middleware` gives **271** lines across 33 packages (non-test Go lines in parentheses, `wc -l`):

| package | exported func/type lines | non-test lines |
|---|---|---|
| adaptor | 21 | 1296 |
| basicauth | 3 | 571 |
| cache | 19 | 6172 (incl. msgp-generated) |
| compress | 3 | 300 |
| cors | 2 | 423 |
| csrf | 9 | 1058 |
| deprecation | 2 | 223 |
| earlydata | 3 | 131 |
| encryptcookie | 5 | 449 |
| envvar | 3 | 86 |
| etag | 4 | 248 |
| expvar | 2 | 73 |
| favicon | 2 | 200 |
| healthcheck | 3 | 132 |
| helmet | 2 | 267 |
| hostauthorization | 2 | 438 |
| idempotency | 14 | 842 |
| keyauth | 3 | 369 |
| limiter | 12 | 1053 |
| logger | 14 | 1622 |
| paginate | 18 | 486 |
| pprof | 2 | 182 |
| proxy | 18 | 3275 |
| recover | 3 | 108 |
| redirect | 3 | 538 |
| requestid | 3 | 165 |
| responsetime | 2 | 76 |
| rewrite | 3 | 177 |
| session | 72 | 5329 |
| skip | 1 | 22 |
| sse | 14 | 555 |
| static | 2 | 726 |
| timeout | 2 | 469 |

Every package except `skip` and `adaptor` has a `Config` struct in `config.go`, and all of those but `rewrite` a `ConfigDefault` var; `New(config ...Config) fiber.Handler` is the uniform constructor (variadic, so `New()` takes the defaults). Exceptions: `static.New(root string, cfg ...Config)`, `timeout.New(h fiber.Handler, config ...Config)` (wraps one handler), `skip.New(handler, exclude)`, `session.NewWithStore`, `session.NewStore`, `csrf.NewCrossOriginProtection`.

Conventions across packages (they hold unless a subsection says otherwise):

- `Next func(c fiber.Ctx) bool`, default nil: when it returns true the middleware calls `c.Next()` and does nothing.
- A config mistake detected at `New` is a **panic** with a message (cors, csrf, basicauth, keyauth, hostauthorization, deprecation, encryptcookie, helmet, session, redirect, rewrite, proxy, favicon, sse, static).
- Values read from the request are often `utils.UnsafeString` views over fasthttp's buffer unless `Config.Immutable` (e.g. `gofiber_fiber/middleware/basicauth/basicauth.go:104`).
- `DisableValueRedaction` (cache, cors, csrf, idempotency, limiter) defaults false: keys/tokens/origins are masked in logs and panics.
- Storage-backed middleware take a `fiber.Storage` (`Get/Set/Delete/Reset/Close` plus `...WithContext` variants); default is an in-process memory store: `gofiber_fiber/internal/memory/memory.go:41` (cache, csrf, limiter; no size cap, GC ticker at `:127`) or `internal/storage/memory` (session, idempotency).

---

## 1. Routing

See fiber-core.md. Middleware-adjacent: `rewrite` and `redirect` (section 6) rewrite/redirect paths by wildcard rules; `proxy` forwards to other hosts.

## 2. Context / handler model

See fiber-core.md. Middleware notes: values are passed with `fiber.StoreInContext(c, key, v)` and read with `XxxFromContext(ctx any)` helpers accepting `fiber.Ctx`, `fiber.CustomCtx`, `*fasthttp.RequestCtx` or `context.Context` (e.g. `gofiber_fiber/middleware/basicauth/basicauth.go:228`, `requestid/requestid.go:107`, `csrf/csrf.go:254`, `paginate/paginate.go:97`, `session/middleware.go:507`). Pooled objects that do reach user code: `session.Session` (pooled, `session/session.go:59`, user must call `Release()` after `Store.Get`, `session/session.go:99`), `session.Middleware` (pooled, `session/middleware.go:111`), `logger.Data` handed to a custom `LoggerFunc` (`logger/logger.go:65`).

## 3. Request binding and validation

See fiber-core.md. Only middleware-level item: `paginate` parses `page`/`limit`/`offset`/`sort`/`cursor` from the query (section 6.21).

## 4. Responses and rendering

See fiber-core.md. Middleware that answer on their own: healthcheck (text/JSON/XML/MsgPack/CBOR), envvar (JSON), expvar, pprof, favicon, static, sse.

## 5. Error handling

See fiber-core.md. Middleware feeding it: `recover` (6.24) converts a panic into an error for the app's `ErrorHandler`; most refusals return `fiber.Err*` / `*fiber.Error`, some write the status directly (noted per package).

---

## 6. Middleware (one subsection each)

### 6.1 adaptor (net/http interop)

| feature | symbol | file:line | options and defaults | behaviour notes |
|---|---|---|---|---|
| net/http handler as Fiber handler | `HTTPHandlerFunc`, `HTTPHandler` | `gofiber_fiber/middleware/adaptor/adaptor.go:300`, `:305` | none | Converts via fasthttpadaptor; a streamed body is read up to the app's `BodyLimit` (`:339`). |
| same, carrying fiber context | `HTTPHandlerWithContext` | `adaptor/adaptor.go:313` | none | `LocalContextFromHTTPRequest(r)` (`:360`) gets the Fiber-side context back inside the net/http handler. |
| net/http middleware as Fiber middleware | `HTTPMiddleware(func(http.Handler) http.Handler)` | `adaptor/adaptor.go:675` | none | Runs the net/http middleware then continues the Fiber chain. |
| Fiber handler/app as net/http | `FiberHandler`, `FiberHandlerFunc`, `FiberApp` | `adaptor/adaptor.go:824`, `:829`, `:834` | none | Enforces `app.Config().BodyLimit` (`:1038`): 413 on over-limit (`:1099`, `:1126`), 400 on bad request (`:1064`), 431 on oversized headers (`:1172`); `panic(http.ErrAbortHandler)` to abort a stream (`:1246`). |
| request conversion | `ConvertRequest(c, forServer)` | `adaptor/adaptor.go:386` | none | Streamed body over `BodyLimit` returns an error (`:383`). |
| context copy | `CopyContextToFiberContext` | `adaptor/adaptor.go:410` | none | |
| errors | `ErrRemoteAddrEmpty`, `ErrRemoteAddrTooLong` | `adaptor/adaptor.go:295` | | |
| pooling | `ctxPool`, `bufferPool`, `headerScratchPool` | `adaptor/adaptor.go:161`, `:187`, `:195` | | Internal pools; not handed to user code. |

### 6.2 basicauth

`New` at `gofiber_fiber/middleware/basicauth/basicauth.go:34`; Config `basicauth/config.go:48`; ConfigDefault `:106`.

| field | default | notes |
|---|---|---|
| `Next` | nil | |
| `Users map[string]string` | `{}` | Values are **hashes**: `$2…` bcrypt, `{SHA512}`+base64, `{SHA256}`+base64, or bare hex/base64 SHA-256 (`config.go:288`). A malformed hash panics at `New` (`config.go:156`). |
| `Authorizer func(user, pass, c) bool` | nil, then built from Users | Default verifier runs one check per hash tier for every attempt (including unknown users via a dummy) so timing does not reveal which users exist or which tier they use (`config.go:205`, `:252`); constant-time compare for SHA (`config.go:308`). |
| `Unauthorized fiber.Handler` | nil | Wrapped: status 401, `WWW-Authenticate: Basic realm="…", charset="UTF-8"`, `Cache-Control: no-store`, `Vary: Authorization` already set (`config.go:175`). |
| `BadRequest fiber.Handler` | nil | Wrapped: 400, no challenge (`config.go:188`). |
| `Realm` | `"Restricted"` | quoted-string escaped. |
| `Charset` | `"UTF-8"` | Any other value panics (`config.go:146`). |
| `HeaderLimit` | 8192 | Over-limit Authorization answers **431** (`basicauth.go:62`). |

Behaviour: Authorization on more than one line is 400 (`basicauth.go:54`); invalid header bytes, a second space, whitespace in the token, bad base64, invalid UTF-8, missing `:`, or control chars in user/pass are 400 (`:64`-`:118`); credentials NFC-normalized (`:98`). Username stored in context (`UsernameFromContext`, `:228`) and registered as the `${username}` logger tag (unredacted, `:142`).

### 6.3 cache (response cache)

`New` at `gofiber_fiber/middleware/cache/cache.go:278`; Config `cache/config.go:14`; ConfigDefault `:196`; configDefault `:219`.

| field | default | notes |
|---|---|---|
| `Storage` | in-process memory (`cache/manager.go:120`) | Storage errors are logged and the request is answered by the handler instead (`config.go:16`). |
| `Next` | nil | Asked before lookup and again before store. |
| `CacheInvalidator func(c) bool` | nil | true invalidates the entry. |
| `KeyGenerator` | nil, then structured default | Default key: scheme + host + path (≤192 B, else hashed) + raw query (bounded/hashed) + KeyHeaders + KeyCookies (hashed), always partitioned by method (`config.go:33`-`:47`). |
| `ExpirationGenerator func(c, *Config) time.Duration` | nil | per-request TTL. |
| `CacheHeader` | `"X-Cache"` | Values `hit`, `miss`, `unreachable` (`cache.go:67`). |
| `KeyHeaders` | `Accept`, `Accept-Encoding`, `Accept-Language` | lowercased. Empty slice disables. |
| `KeyCookies` | nil | Cookies not in key by default; a response built from a cookie not named is shared unless `private`/`no-store`/`Vary: Cookie`. |
| `KeyCredentialHeaders` | nil | Authorization always counts; hits on credential-keyed entries are `private`, not served stale; a 401/403/407 ends the entry and the credential's variants (`config.go:93`, `credential.go:61`). |
| `Methods` | GET, HEAD | uppercased; empty slice caches nothing. Unsafe method success purges its path's entries. |
| `Expiration` | 5 min | |
| `MaxBytes` | 1 MiB | Counts body + key + stored headers; entry count capped at `MaxBytes/256`, min 1024. Eviction: expired first, then soonest-expiring, via an indexed heap (`cache/heap.go`). |
| `DisableMaxBytes` | false | removes the limit. |
| `DisableQueryKeys` | false | |
| `DisableVaryHeaders` | false | Response `Vary` builds a manifest and partitions lookups (`cache.go:651`). |
| `DisableValueRedaction` | false | |
| `DisableCacheControl` | false | When false, a hit without its own Cache-Control gets `public, max-age=<remaining>` or `private, max-age=…` for credential-keyed entries (`cache.go:51`, `:1059`). |
| `AllowStaleCredentialResponses` | false | |
| `StoreResponseHeaders` | false | When false only body-restricting headers (e.g. Content-Disposition) are stored; `Set-Cookie`, `Proxy-Authorization`, hop-by-hop never stored (`cache.go:178`-`:199`). |

Behaviour: honours request `Cache-Control` (no-cache, no-store, max-age, min-fresh, max-stale, only-if-cached); `only-if-cached` with no entry answers **504** (`cache.go:557`, `:809` and others). Cacheable statuses: 200, 203, 204, 300, 301, 308, 404, 405, 410, 414, 501 (`cache.go:225`). Response `private` / `Set-Cookie` entries are not served to others (`cache.go:815`-`:824`). Key namespace versioned (`cacheKeyVersion`, `cache.go:72`). sync.Pool for entries is internal (`manager.go:95`). Writes `Age`, `ETag`, `Vary` on hits (`cache.go:1089`, `:982`, `:988`).

### 6.4 compress

`New` at `gofiber_fiber/middleware/compress/compress.go:76`; Config `compress/config.go:8`; ConfigDefault `:36`.

| field | default | notes |
|---|---|---|
| `Next` | nil | |
| `Level` | `LevelDefault` (0) | `LevelDisabled` -1 (middleware becomes a pass-through), `LevelBestSpeed` 1, `LevelBestCompression` 2 (`config.go:29`). |

Behaviour: response compression only (no request decompression). Encodings br, zstd, gzip, deflate, chosen by Accept-Encoding q-values with `*` support, ties go to that preference order (`compress.go:162`-`:211`). Compression is done by fasthttp's `CompressHandlerBrotliLevel` (`:90`). Skips: HEAD, status <200, 204, 205, 304, 206, a request with `Range`, request or response `Cache-Control: no-transform`, unwritten body, existing `Content-Encoding`, `text/event-stream` (`compress.go:16`-`:47`). Always appends `Vary: Accept-Encoding` (`:62`). A strong ETag on a compressed body is regenerated (or made weak for a stream) (`:144`). The "skip bodies under 200 B" threshold of the docs is not in Fiber's source (it would be fasthttp's).

### 6.5 cors

`New` at `gofiber_fiber/middleware/cors/cors.go:89`; Config `cors/config.go:8`; ConfigDefault `:93`.

| field | default | notes |
|---|---|---|
| `Next` | nil | |
| `AllowOriginsFunc func(origin) bool` | nil | Called only when AllowOrigins did not match; a true result is only honoured for a serialized origin or `"null"`. |
| `AllowOrigins` | `["*"]` | `https://*.example.com` subdomain wildcards; invalid origin panics (`cors.go:121`). Empty list also means all (unless AllowOriginsFunc). |
| `AllowMethods` | GET, POST, HEAD, PUT, DELETE, PATCH, QUERY | |
| `AllowHeaders` | `[]` | Empty: request's `Access-Control-Request-Headers` is reflected (`cors.go:265`). |
| `ExposeHeaders` | `[]` | |
| `MaxAge` | 0 | 0 sends nothing; negative sends `Access-Control-Max-Age: 0` (`cors.go:307`-`:309`). |
| `AllowCredentials` | false | With `*` in AllowOrigins it **panics** at New (`cors.go:126`). |
| `AllowPrivateNetwork` | false | Sets `Access-Control-Allow-Private-Network: true` on preflight (`cors.go:247`). |
| `DisableValueRedaction` | false | |

Behaviour: OPTIONS without `Access-Control-Request-Method` is not CORS (passes to next with Vary). Preflight always answers **204** (`cors.go:270`), with or without allow headers for a disallowed origin. Simple requests set ACAO and continue. Vary: Origin (and request-method/headers on preflight) set.

### 6.6 csrf

`New` at `gofiber_fiber/middleware/csrf/csrf.go:80`; Config `csrf/config.go:14`; ConfigDefault `:136`; `HeaderName = "X-Csrf-Token"` (`config.go:133`).

| field | default | notes |
|---|---|---|
| `Storage` | memory (`storage_manager.go:34`) | Used when Session is nil. |
| `Next` | nil | |
| `Session *session.Store` | nil | Token kept in the session instead of Storage. A session Store with a Codec panics (`csrf.go:97`). |
| `KeyGenerator` | `utils.SecureToken` | |
| `ErrorHandler` | returns `fiber.ErrForbidden` (403) (`config.go:147`) | |
| `CookieName` | `"csrf_"` | |
| `CookieDomain`, `CookiePath` | `""` | |
| `CookieSameSite` | `"Lax"` | |
| `CookieSecure` | false | |
| `CookieHTTPOnly` | false | |
| `CookieSessionOnly` | false | |
| `TrustedOrigins` | `[]` | supports `*.` subdomain wildcards; invalid panics (`csrf.go:382`). |
| `Extractor` | `extractors.FromHeader("X-Csrf-Token")` | An extractor reading the CSRF cookie itself panics (`config.go:194`, `:203`). |
| `IdleTimeout` | 30 min | |
| `SingleUseToken` | false | Token deleted after one use. |
| `DisableValueRedaction` | false | |

Behaviour: safe methods GET, HEAD, OPTIONS, TRACE, QUERY issue/refresh the token (`csrf.go:128`). Unsafe methods: validate `Sec-Fetch-Site` value; `Origin` must match host or TrustedOrigins; with no Origin, `Referer` is required and checked **only on HTTPS** (`csrf.go:142`-`:170`, `:391`-`:451`); then double-submit: extracted token must equal cookie token (constant time, `helpers.go:12`) and exist in storage. Errors: `ErrTokenNotFound`, `ErrTokenInvalid`, `ErrFetchSiteInvalid`, `ErrRefererNotFound`, `ErrRefererInvalid`, `ErrRefererNoMatch`, `ErrOriginInvalid`, `ErrOriginNoMatch` (`csrf.go:47`-`:54`). `Vary: Cookie` set. `TokenFromContext` (`:254`), `HandlerFromContext` (`:265`), `Handler.DeleteToken` (`:334`). Logger tag `${csrf-token}` redacted to a 4-byte prefix (`csrf.go:242`).

Tokenless variant: `NewCrossOriginProtection(CrossOriginConfig{Next, ErrorHandler, TrustedOrigins})` (`csrf/cross_origin.go:18`, `:42`) follows `net/http.CrossOriginProtection.Check` (Sec-Fetch-Site then Origin vs Host) (`cross_origin.go:64`).

### 6.7 deprecation (RFC 9745 / RFC 8594)

`New` at `gofiber_fiber/middleware/deprecation/deprecation.go:13`; Config `deprecation/config.go:12`; `ConfigDefault = Config{}` (`:50`, using it panics).

| field | default | notes |
|---|---|---|
| `Deprecation time.Time` | zero (not sent) | `Deprecation` header as Structured Field Date. |
| `Sunset time.Time` | zero | `Sunset` HTTP-date; must not be earlier than Deprecation (panic `config.go:85`). |
| `Next` | nil | |
| `Link` | `""` | `Link: <…>; rel="deprecation"`; must be a URI reference. |
| `SunsetLink` | `""` | `rel="sunset"`. |

At least one of the four is required, else panic (`config.go:68`). Headers set before the chain runs (`deprecation.go:27`-`:36`). Not in the docs inventory.

### 6.8 earlydata (TLS 1.3 0-RTT)

`New` at `gofiber_fiber/middleware/earlydata/earlydata.go:23`; Config `earlydata/config.go:17`; ConfigDefault `:40`.

| field | default |
|---|---|
| `Next` | nil |
| `IsEarlyData` | true when any `Early-Data` request header line is present (`config.go:41`) |
| `AllowEarlyData` | `c.IsSafe()` (safe methods only) (`config.go:46`) |
| `Error` | `fiber.ErrTooEarly` (425) |

Behaviour: an early-data request from an **untrusted proxy** is refused with `Error` (`earlydata.go:39`, needs `TrustProxy`); allowed ones set a local read by `IsEarly(c)` (`:17`).

### 6.9 encryptcookie

`New` at `gofiber_fiber/middleware/encryptcookie/encryptcookie.go:16`; Config `encryptcookie/config.go:10`; ConfigDefault `:40`.

| field | default | notes |
|---|---|---|
| `Next` | nil | |
| `Encryptor` | `EncryptCookie` (AES-GCM) | |
| `Decryptor` | `DecryptCookie` (AES-GCM) | |
| `Key` | `""` | **Required**, base64 of 16/24/32 bytes; empty panics (`config.go:78`). `GenerateKey(length)` (`utils.go:124`). |
| `Except` | `[]` | cookie names left in plaintext. |

Behaviour: AES-GCM with random nonce, the cookie **name as AAD** so a value cannot be moved to another cookie (`utils.go:74`-`:89`). Request cookies decrypted before the handler; a cookie that fails to decrypt is dropped (`decryptRequestCookies`). Each `Set-Cookie` line re-written on the way out, deferred so a response sent by `recover` after a panic is also encrypted (`encryptcookie.go:41`). Errors `ErrInvalidKeyLength`, `ErrInvalidEncryptedValue` (`utils.go:16`).

### 6.10 envvar

`New` at `gofiber_fiber/middleware/envvar/envvar.go:23`; Config `envvar/config.go:4`. Only field `ExportVars map[string]string` (default `{}`), no `Next`. Serves the named variables (value from env, else the map value) as JSON; non GET/HEAD gets **405** with `Allow` (`envvar.go:29`); encode error 500 with the error text (`:36`).

### 6.11 etag

`New` at `gofiber_fiber/middleware/etag/etag.go:49`; Config `etag/config.go:8`. Fields `Next` (nil), `Weak` (false). `Generate(body)` / `GenerateWeak(body)` exported (`etag.go:24`, `:40`): `"<len>-<crc32>"` with Castagnoli-like poly 0xD5828281 (`:20`).

Behaviour: only status 200 (`etag.go:75`), skips SSE and unknown-length streams, skips if any ETag already set, skips empty body; body >4 GiB answers **413** (`:102`); `If-None-Match` match on GET/HEAD answers **304** (`:130`). Docs claim ETag on 304 too, which source confirms (`:112`).

### 6.12 expvar

`New` at `gofiber_fiber/middleware/expvar/expvar.go:11`; Config only `Next`. Serves `/debug/vars` via fasthttp's `expvarhandler` (`:25`); sub-paths `/debug/vars/...` redirect to `/debug/vars`; other paths pass. No auth.

### 6.13 favicon

`New` at `gofiber_fiber/middleware/favicon/favicon.go:23`; Config `favicon/config.go:10`; ConfigDefault `:49`.

| field | default |
|---|---|
| `FileSystem fs.FS` | nil |
| `Next` | nil |
| `File` | `""` (empty: answer 204 with no icon) |
| `URL` | `"/favicon.ico"` |
| `CacheControl` | `"public, max-age=31536000"` |
| `Data []byte` | nil |
| `MaxBytes` | 1 MiB (read limit, panic if exceeded/unreadable at New, `favicon.go:44`-`:61`) |

Behaviour: OPTIONS answers 200 with `Allow`; other non GET/HEAD answer **405** (`favicon.go:84`); no icon configured answers **204** (`:101`).

### 6.14 healthcheck

`New` at `gofiber_fiber/middleware/healthcheck/healthcheck.go:14`; Config `healthcheck/config.go:24`; ConfigDefault `:62`.

| field | default |
|---|---|
| `Next` | nil |
| `Probe func(c) bool` | always true |
| `ResponseFormat` | `FormatText`; also `FormatJSON`, `FormatXML`, `FormatMsgPack`, `FormatCBOR` (`config.go:10`) |

Constants `LivenessEndpoint="/livez"`, `ReadinessEndpoint="/readyz"`, `StartupEndpoint="/startupz"` (`config.go:45`), conventions only: the user mounts the handler on the path. Answers 200 `OK` or **503** `Service Unavailable` (`healthcheck.go:28`-`:32`); non GET/HEAD passes to next. No per-check detail, timeout or caching of probe results.

### 6.15 helmet (security headers)

`New` at `gofiber_fiber/middleware/helmet/helmet.go:11`; Config `helmet/config.go:8`; ConfigDefault `:85`.

| field | default | header |
|---|---|---|
| `XSSProtection` | `"0"` | X-XSS-Protection |
| `ContentTypeNosniff` | `"nosniff"` | X-Content-Type-Options |
| `XFrameOptions` | `"SAMEORIGIN"` | X-Frame-Options |
| `ContentSecurityPolicy` | `""` (not sent) | CSP, or CSP-Report-Only with `CSPReportOnly` (false) |
| `ReferrerPolicy` | `"no-referrer"` | |
| `PermissionPolicy` | `""` | Permissions-Policy |
| `CrossOriginEmbedderPolicy` | `"require-corp"` | |
| `CrossOriginOpenerPolicy` | `"same-origin"` | |
| `CrossOriginResourcePolicy` | `"same-origin"` | |
| `OriginAgentCluster` | `"?1"` | |
| `XDNSPrefetchControl` | `"off"` | |
| `XDownloadOptions` | `"noopen"` | |
| `XPermittedCrossDomain` | `"none"` | |
| `HSTSMaxAge` | 0 (HSTS off) | negative panics (`config.go:110`) |
| `HSTSExcludeSubdomains` | false | |
| `HSTSPreloadEnabled` | false | requires subdomains included, else panic (`config.go:114`) |

HSTS only sent on TLS (`helmet.go:83`). Headers set before `c.Next()`.

### 6.16 hostauthorization

`New` at `gofiber_fiber/middleware/hostauthorization/hostauthorization.go:348`; Config `hostauthorization/config.go:13`; `ConfigDefault = Config{}` (`:56`).

| field | default | notes |
|---|---|---|
| `Next` | nil | |
| `AllowedHosts []string` | none | Exact or `*.example.com` (subdomains only, not apex). Normalized at New: port stripped, trailing dot, lowercase, IDN to Punycode, IPv6 RFC 5952, RFC 1035 length limits; a URL, `%`, bad port, bad brackets, wildcard on IP all **panic** (`hostauthorization.go:45`-`:119`). |
| `AllowedHostsFunc func(host) bool` | nil | |
| `ErrorHandler` | 403 Forbidden | error `ErrForbiddenHost` (`:361`). |

One of the two is required, else panic (`config.go:65`). Matches `c.Host()` (which reads X-Forwarded-Host only behind a trusted proxy).

### 6.17 idempotency

`New` at `gofiber_fiber/middleware/idempotency/idempotency.go:92`; Config `idempotency/config.go:15`; ConfigDefault `:75`.

| field | default | notes |
|---|---|---|
| `Lock Locker` | `NewMemoryLock()` (in-process) | `Locker{Lock(key) error; Unlock(key) error}` (`locker.go:16`). |
| `Storage` | memory, no size limit | |
| `Next` | skip safe methods (`c.IsSafe()`) | |
| `KeyHeaderValidate` | length must be 36 (UUID) | returns `ErrInvalidIdempotencyKey`, a plain error, so the app's ErrorHandler decides the status (500 by default). |
| `KeyScope func(c) string` | nil | Scope digest+key used as storage key (e.g. per user). |
| `KeyHeader` | `"X-Idempotency-Key"` | |
| `KeepResponseHeaders` | nil = all but cookies | |
| `Lifetime` | 30 min | |
| `DisableValueRedaction` | false | |

Behaviour: no key, pass through. Check storage, lock, re-check, run handler; handler error is not stored (`idempotency.go:241`); dropped/hijacked connections not stored; streamed bodies over 1 MiB or of unknown length not stored (`:42`, `:253`). Stored: status, headers, body (msgp). Replay sets status/headers/body; `IsFromCache(c)` / `WasPutToCache(c)` (`:76`, `:82`). Concurrent duplicates **wait** on the lock; over 100 waiters answers **409** `ErrTooManyWaiters` (`locker.go:10`, `:13`). No request body fingerprint: same key with a different body replays the first response (no grep hit for fingerprint/body hash).

### 6.18 keyauth

`New` at `gofiber_fiber/middleware/keyauth/keyauth.go:31`; Config `keyauth/config.go:19`; ConfigDefault `:93`.

| field | default | notes |
|---|---|---|
| `Next` | nil | |
| `SuccessHandler` | `c.Next()` | |
| `ErrorHandler` | 401 body `"missing or invalid API Key"` (`config.go:98`) | |
| `Validator func(c, key) (bool, error)` | **required**, panic if nil (`config.go:108`) | Comparison is the user's job: no constant-time helper in the package. |
| `Realm` | `"Restricted"` | |
| `Challenge` | `ApiKey realm="…"` or built from extractor schemes | |
| `Error`, `ErrorDescription`, `ErrorURI`, `Scope` | `""` | RFC 6750 Bearer challenge params; `Error` limited to `invalid_request`/`invalid_token`/`insufficient_scope` (`config.go:12`); inconsistent combinations panic (`config.go:139`-`:163`). |
| `Extractor` | `extractors.FromAuthHeader("Bearer")` | Others: `FromCookie`, `FromParam`, `FromForm`, `FromHeader`, `FromQuery`, `FromCustom`, `Chain` (`gofiber_fiber/extractors/extractors.go:444`-`:829`). |

Behaviour: on 401/407 the `WWW-Authenticate`/`Proxy-Authenticate` challenge is added even if a custom ErrorHandler set the status (`keyauth.go:71`-`:79`). `TokenFromContext` (`:170`); logger tag `${api-key}`, redacted prefix (`:162`).

### 6.19 limiter

`New` at `gofiber_fiber/middleware/limiter/limiter.go:54`; Config `limiter/config.go:14`; ConfigDefault `:105`.

| field | default | notes |
|---|---|---|
| `Storage` | memory (`manager.go:92`) | key prefix kept apart from other users of the Storage (`manager.go:102`). |
| `LimiterMiddleware Handler` | `FixedWindow{}` | also `SlidingWindow{}` (`limiter_sliding.go:11`), weighted previous window. |
| `Next` | nil | |
| `Max` | 5 | ≤0 takes the default. |
| `MaxFunc func(c) int` | returns Max | a 0 result skips limiting for the request (`limiter.go:75`-`:80`). |
| `Expiration` | 1 min | |
| `ExpirationFunc` | returns Expiration | |
| `KeyGenerator` | `c.IP()` | |
| `LimitReached` | `SendStatus(429)` | Wrapped: status 429 and `Retry-After` set first (`limiter.go:96`-`:110`). |
| `SkipFailedRequests` | false | status ≥400 gives the hit back. |
| `SkipSuccessfulRequests` | false | |
| `DisableHeaders` | false | `X-RateLimit-Limit`, `X-RateLimit-Remaining`, `X-RateLimit-Reset`, `Retry-After`. |
| `DisableValueRedaction` | false | |

Behaviour: per-key `sync.Mutex` around get-increment-set (`limiter_fixed.go:29`); with a shared external Storage the read-modify-write is not atomic across instances (no CAS in the Storage interface). Storage set errors return an error (`:60`).

### 6.20 logger (access log)

`New` at `gofiber_fiber/middleware/logger/logger.go:30`; Config `logger/config.go:13`; ConfigDefault `:114`.

| field | default |
|---|---|
| `Stream io.Writer` | `os.Stdout` |
| `Next` | nil |
| `Skip func(c) bool` | nil (decides after the handler whether to write) |
| `Done func(c, logString []byte)` | nil |
| `CustomTags map[string]LogFunc` | nil |
| `BeforeHandlerFunc func(*Config)` | built-in |
| `LoggerFunc func(c, *Data, *Config) error` | built-in `defaultLogger`; replace to bridge zerolog/zap/logrus |
| `Format` | `DefaultFormat` = `[${time}] ${ip} ${status} - ${latency} ${method} ${path} ${error}\n` (`format.go:5`) |
| `TimeFormat` | `"15:04:05"` |
| `TimeZone` | `"Local"` |
| `TimeInterval` | 500 ms (time string refreshed by a goroutine, `logger.go:195`) |
| `DisableColors`, `ForceColors` | false (colors auto-off on non-TTY, `TERM=dumb`, `NO_COLOR=1`, `default_logger.go:187`) |

Predefined formats `CommonFormat`, `CombinedFormat`, `JSONFormat`, `ECSFormat` (`format.go:7`-`:13`). Tags (`tags.go:20`-`:57`): pid, time, referer, protocol, scheme, port, ip, ips, host, method, path, url, ua, latency, status, resBody, reqHeaders, queryParams, body, bytesSent, bytesReceived, route, error, `reqHeader:`, `respHeader:`, `locals:`, `query:`, `form:`, `cookie:`, colors. Unknown tag panics at New (`logger.go:86`, `UnknownTagError` `errors.go:19`). `RegisterTag`/`MustRegisterTag` (`tags.go:75`, `:88`), `RegisterContextTag` (`context_tag.go:48`) used by basicauth (`username`), keyauth (`api-key`), csrf (`csrf-token`), requestid (`requestid`, `request-id`), session (`session-id`, `session/middleware.go:240`). `SanitizeValue` (`utils.go:216`) scrubs ASCII controls from request-derived values; built-in tags apply it. `${reqHeaders}` dumps every request header including Authorization and Cookie, unredacted (`tags.go:223`). `LoggerToWriter(logger, level)` adapts a fiberlog logger as `io.Writer` (`utils.go:86`). `Data` objects are pooled (`logger.go:65`) and given to a custom `LoggerFunc`.

### 6.21 paginate

`New` at `gofiber_fiber/middleware/paginate/paginate.go:27`; Config `paginate/config.go:10`; ConfigDefault `:71`.

| field | default |
|---|---|
| `Next` | nil |
| `PageKey` | `"page"` |
| `LimitKey` | `"limit"` |
| `SortKey` | `""` (sorting from query disabled) |
| `DefaultSort` | `"id"` |
| `CursorKey` | `"cursor"` |
| `OffsetKey` | `"offset"` |
| `CursorParam` | `""` (alias for cursor) |
| `AllowedSorts` | nil |
| `DefaultPage` | 1 |
| `DefaultLimit` | 10 |
| `MaxLimit` | 100 (`DefaultMaxLimit`, `paginate.go:21`) |

Behaviour: non-numeric or <1 limit silently becomes the default, >MaxLimit silently clamped; page <1 becomes 1 (`paginate.go:37`-`:82`). Cursor is base64url JSON, **unsigned** (client can forge it); >2048 chars or undecodable answers **400** (`:24`, `:59`-`:68`). `FromContext` gives `*PageInfo` (`page_info.go:41`) with `Start`, `SortBy`, `NextPageURL[WithKeys]`, `PreviousPageURL[WithKeys]`, `NextCursorURL[WithKeys]`, `CursorValues`, `SetNextCursor`; `SortOrderFromString`, `SortField`.

### 6.22 pprof

`New` at `gofiber_fiber/middleware/pprof/pprof.go:24`; Config `Next` (nil), `Prefix` (`""`, prepended to `/debug/pprof`). Serves index, cmdline, profile, symbol, trace, allocs, block, goroutine, heap, mutex, threadcreate and custom named profiles via fasthttpadaptor over `net/http/pprof`. No auth.

### 6.23 proxy

Config `gofiber_fiber/middleware/proxy/config.go:12`; ConfigDefault `:113`; `Balancer(config ...Config)` at `proxy/balancer.go:21`.

| field | default | notes |
|---|---|---|
| `Next` | nil | |
| `ModifyRequest`, `ModifyResponse` | nil | |
| `TLSConfig *tls.Config` | nil | |
| `Client *fasthttp.LBClient` | nil | Replaces Servers and per-host options. |
| `SecurityPolicy *SecurityPolicy` | nil = global policy | |
| `Servers []string` | required unless Client; empty panics (`config.go:146`) | round-robin; entry with path/userinfo/query panics `ErrUpstreamNotOrigin`. |
| `Timeout` | 1 s (`fasthttp.DefaultLBClientTimeout`) | |
| `MaxConnsPerHost` | 1024 | |
| `ReadBufferSize`, `WriteBufferSize` | 0 (fasthttp default) | |
| `MaxResponseBodySize` | 100 MiB (`client.go:19`) | negative removes; also bounds streamed bodies. |
| `KeepConnectionHeader` | false | |
| `DialDualStack` | false | |

Helpers: `Forward(addr)` (`proxy.go:61`), `Do`, `DoRedirects`, `DoDeadline`, `DoTimeout` (`:92`-`:151`), `BalancerForward(servers)` (round robin, `:354`), `DomainForward(hostname, addr)` (`domain.go:38`), `WithClient` (`client.go:64`), `WithSecurityPolicy` (atomic swap, `security.go:206`), `DefaultSecurityPolicy()` (`:165`).

`SecurityPolicy` (`security.go:67`), all defaults restrictive: `AllowedSchemes` (http, https), `RedirectSensitiveHeaders` (nil), `AllowPrivateIPs` false (blocks loopback, RFC 1918, link-local, multicast, CGNAT, metadata ranges; re-validated at dial time against DNS rebinding; unresolvable fails closed), `AllowHTTPSDowngrade` false, `KeepHopByHopHeaders` false, `AllowAmbiguousSlashes` false, `AllowPathParameters` false, `AllowQueryMerge` false. Errors `ErrUpstreamSchemeNotAllowed`, `ErrUpstreamHostInvalid`, `ErrUpstreamHostBlocked`, `ErrUpstreamHostUnresolvable`, `ErrUpstreamNotOrigin`, `ErrRedirectDowngrade` (`security.go:26`-`:60`). Upstream status outside 200-599 answers **502** (`headers.go:118`-`:125`); transport errors map to 502/504/413 etc. in the app's error mapping (`gofiber_fiber/app.go:1940`). Sets `X-Real-IP` (`balancer.go:170`); X-Forwarded-* are left as the app/client sent them (`headers.go:30`-`:52`). No `Via` header is written (grep `HeaderVia|"Via"` in non-test proxy files: none).

### 6.24 recover

`New` at `gofiber_fiber/middleware/recover/recover.go:26`; Config `recover/config.go:8`; ConfigDefault `:31`.

| field | default |
|---|---|
| `Next` | nil |
| `PanicHandler func(c, r any) error` | `DefaultPanicHandler`: r if error, else `fmt.Errorf("%v", r)` (`recover.go:18`) |
| `StackTraceHandler func(c, e any)` | prints `recovered panic: …` + stack to stderr (`recover.go:10`) |
| `EnableStackTrace` | false |

The error goes to the app ErrorHandler (default 500). Not installed by default: a panic without this middleware is not recovered by Fiber's handler chain (see fiber-core.md).

### 6.25 redirect

`New` at `gofiber_fiber/middleware/redirect/redirect.go:176`; Config `redirect/config.go:22`; ConfigDefault `:56`.

| field | default |
|---|---|
| `Next` | nil |
| `Rules map[string]string` | deprecated; map order resolved by a specificity heuristic |
| `RuleList []Rule{From, To}` | ordered, first match wins; `*` captures as `$1`, `$2` |
| `StatusCode` | 302 |

Both Rules and RuleList set panics (`config.go:71`). Open-redirect guard: a rule whose capture could land in the target's host is not compiled at all (`redirect.go:181`-`:193`). Query string preserved.

### 6.26 requestid

`New` at `gofiber_fiber/middleware/requestid/requestid.go:25`; Config `requestid/config.go:9`; ConfigDefault `:28`.

| field | default |
|---|---|
| `Next` | nil |
| `Generator` | `utils.SecureToken` |
| `Header` | `"X-Request-ID"` |

Incoming header value is **reused** if non-empty visible ASCII (0x20-0x7E), with no length cap (`requestid.go:49`-`:77`); otherwise generator (up to 3 tries, then SecureToken). Set on the response and stored in context (`FromContext`, `:107`); logger tags `requestid`, `request-id`.

### 6.27 responsetime

`New` at `gofiber_fiber/middleware/responsetime/responsetime.go:10`; Config `Next` (nil), `Header` (`"X-Response-Time"`). Writes `time.Since(start).String()` (Go duration string, e.g. `1.234ms`) after the chain.

### 6.28 rewrite

`New` at `gofiber_fiber/middleware/rewrite/rewrite.go:22`; Config `rewrite/config.go:22` (no ConfigDefault var). Fields `Next`, `Rules` (deprecated map), `RuleList []Rule{From, To}` ordered, `$1` captures. Both set panics (`config.go:60`). Rewrites the request path in place before routing continues; dot segments from captures resolved so they cannot climb out of To's prefix (`rewrite.go:52`).

### 6.29 session

Store pattern: `NewStore(config ...Config) *Store` (`gofiber_fiber/middleware/session/store.go:171`). Middleware pattern: `New` (`session/middleware.go:133`), `NewWithStore` (`:154`), `FromContext(c) *Middleware` (`:507`). Config `session/config.go:16`; ConfigDefault `:171`.

| field | default | notes |
|---|---|---|
| `Storage` | memory | typed nil panics (`store.go:175`). |
| `Codec` | nil = gob of whole session | `JSONCodec` (`codec.go:74`), `NewCodec(name, marshal, unmarshal)` (`codec.go:114`); per-value encoding, string keys. |
| `Store *Store` | nil | middleware options for storage are ignored with a logged warning when set. |
| `Next` | nil | |
| `ErrorHandler func(c, error)` | `DefaultErrorHandler`: logs, 500 `Internal Server Error` (`config.go:187`) | |
| `KeyGenerator` | `utils.SecureToken` | |
| `CookieDomain`, `CookiePath` | `""` | |
| `CookieSameSite` | `"Lax"` | invalid panics (`config.go:240`). |
| `StorageKeyPrefix` | `""` | |
| `Extractor` | `extractors.FromCookie("session_id")` | header/query extractors possible; read-only sources never get the ID written back. |
| `IdleTimeout` | 30 min | |
| `AbsoluteTimeout` | 0 (none) | must be ≥ IdleTimeout, else panic (`config.go:223`). |
| `CookieSecure` | **false** | |
| `CookieHTTPOnly` | **false** | |
| `CookieSessionOnly` | false | |
| `SkipEmptySessions` | false | when false every cookie-less request writes a record (documented storage-fill risk, `config.go:138`). |
| `HashStorageKeys` | false | stores SHA-256 of the ID. |

Behaviour: an ID not found in storage gets a **new server-generated ID** (`store.go:350`-`:354`); an attacker-supplied ID from a read-only source is never promoted to the cookie (fixation guard, `session.go:728`-`:740`). Middleware saves automatically after the handler (`middleware.go:221`, `:316`). Methods on `Session`/`Middleware`: `Get`, `GetInto`, `GetAs[V]` (`session.go:1070`), `Set`, `Delete`, `Keys`, `ID`, `Fresh`, `Regenerate`, `Reset`, `Destroy`, `Save` (Store pattern), `SetIdleTimeout`, `IdleTimeout`, `AbsoluteExpiry`, `Release`, plus `...WithContext`. Store: `Get`, `GetByID` (`:769`), `Delete(ctx,id)` (`:690`), `Reset` (`:663`), `RegisterType` (gob, `:215`), `FromContext`. Errors `ErrEmptySessionID`, `ErrSessionAlreadyLoadedByMiddleware`, `ErrSessionIDNotFoundInStore`, `ErrKeyNotFound` (`store.go:27`-`:31`). Session and Middleware objects are pooled and reach user code (`session.go:59`, `middleware.go:111`). No flash messages here (flash is in core Redirect).

### 6.30 skip

`New(handler, exclude func(c) bool)` at `gofiber_fiber/middleware/skip/skip.go:10`: runs `c.Next()` instead of handler when exclude is true; nil exclude returns handler unchanged. No Config.

### 6.31 sse (Server-Sent Events)

`New` at `gofiber_fiber/middleware/sse/sse.go:38`; Config `sse/config.go:13`; ConfigDefault `:45`.

| field | default |
|---|---|
| `Handler` | required, nil panics (`sse.go:41`) |
| `OnClose func(c, err)` | nil |
| `Retry` | 0 (no initial retry field) |
| `HeartbeatInterval` | 15 s (comment heartbeat) |
| `DisableHeartbeat` | false |

Sets `Content-Type: text/event-stream`, `Cache-Control: no-cache`, `Connection: keep-alive`, `X-Accel-Buffering: no` (`sse.go:45`-`:48`); calls `c.Abandon()` so the ctx is not pooled and streams via `SendStream` (`:51`). `Stream` (`:129`): `Context`, `Done`, `LastEventID` (copied from request), `Err`, `Event(Event{Data, ID, Name, Retry})`, `Comment`, `Retry`. Non-string `Data` is JSON-encoded with the app's encoder; ID/name validated before writing (`event.go`). Disconnect noticed through flush errors. No broadcast/hub, no connection limit.

### 6.32 static

`New(root string, cfg ...Config)` at `gofiber_fiber/middleware/static/static.go:226`; Config `static/config.go:11`; ConfigDefault `:80`.

| field | default |
|---|---|
| `FS fs.FS` | nil (disk) |
| `Next` | nil |
| `ModifyResponse` | nil |
| `NotFoundHandler` | nil (404) |
| `IndexNames` | `["index.html"]` |
| `CacheDuration` | 10 s (fasthttp open-file cache) |
| `MaxAge` | 0 (no Cache-Control; when set, `max-age` without `public`, `:247`) |
| `Compress` | false (fasthttp compressed-file cache, br/zstd/gzip, `:325`-`:327`) |
| `ByteRange` | false (multi-range or failing If-Range gets the whole file) |
| `Browse` | false (directory listing) |
| `Download` | false (Content-Disposition attachment) |
| `AllowSymlinksOutsideRoot` | false |

Empty root panics (`errEmptyRoot`, `:232`) because fasthttp would serve `/` unconfined. Answers 404 / 403 / 304 / 200 (`:333`-`:538`). Traversal handled by fasthttp path normalization plus `fspath.Valid`. No dotfile filter (grep `dotfile|hidden` in static.go: none).

### 6.33 timeout

`New(h fiber.Handler, config ...Config)` at `gofiber_fiber/middleware/timeout/timeout.go:59`; Config `timeout/config.go:10`; ConfigDefault `:35`.

| field | default |
|---|---|
| `Next` | nil |
| `OnTimeout fiber.Handler` | nil = `fiber.ErrServiceUnavailable` (503) |
| `Errors []error` | nil (extra errors treated as timeout) |
| `Timeout` | **0 = no timeout** (handler called inline, `timeout.go:67`) |

Behaviour: runs the handler in a goroutine with `context.WithTimeout`; on deadline answers 503 (or OnTimeout) at once through fasthttp's `TimeoutErrorWithResponse`, **abandons** the ctx, and reclaims it to the pool only after the handler goroutine exits (`timeout.go:147`-`:153`). The handler keeps running; it must watch `c.Context().Done()`. A panic in the handler goroutine becomes 500 (`:360`). Nested timeouts defer to the enclosing one when it fires first.

---

## 7. Auth

Cross-reference section 6: basicauth (6.2), keyauth (6.18, with RFC 6750 Bearer challenges and the `extractors` package). JWT, PASETO, Casbin, OPA, OAuth: not in `middleware/` (grep `-ril 'jwt\|paseto\|casbin\|oauth' middleware --include=*.go` finds no package; they live in gofiber/contrib, see the contrib inventory).

## 8. Sessions and cookies

session (6.29), encryptcookie (6.9), csrf cookie (6.6). Flash messages: not in middleware (core `Redirect().With`, see fiber-core.md).

## 9. Security

CSRF (6.6, incl. `NewCrossOriginProtection`), CORS (6.5), helmet (6.15), hostauthorization (6.16), earlydata (6.8), proxy SSRF policy (6.23). Proxy trust / real IP, body limits, read/write timeouts: core config, see fiber-core.md. Handler timeout: 6.33.

## 10. Rate limiting, idempotency, circuit breaking, load shedding

limiter (6.19), idempotency (6.17). Circuit breaker / load shedding: not found in `middleware/` (`grep -rli 'circuit\|breaker\|shed' middleware --include=*.go` returns no package; contrib has them).

## 11. Compression and caching

compress (6.4, response only; request decompression not in middleware), cache (6.3), etag (6.11), static `Compress` (6.32).

## 12. Static files, uploads, ranges

static (6.32), favicon (6.13). Uploads: core (fiber-core.md).

## 13. Realtime

sse (6.31). WebSocket and Socket.IO: not in `middleware/` (contrib).

## 14. Server and lifecycle

See fiber-core.md.

## 15. Observability

logger (6.20), requestid (6.26), responsetime (6.27), pprof (6.22), expvar (6.12), healthcheck (6.14). Prometheus, OTel, monitor: not in `middleware/` (`ls middleware` has no monitor/otel/prometheus; contrib has them).

## 16. Testing support

See fiber-core.md.

## 17. Storage, cache backends, database integration

Middleware consume `fiber.Storage`; built-in defaults are in-process memory (`internal/memory`, `internal/storage/memory`). External drivers are in gofiber/storage (separate inventory).

## 18. Jobs, queues, cron

Not found in `middleware/`.

## 19. OpenAPI / docs / Swagger

Not found in `middleware/` (`grep -rli 'openapi\|swagger' middleware --include=*.go`: none).

## 20. Config, env, i18n, CLI, misc

envvar (6.10), deprecation (6.7), paginate (6.21), skip (6.30), rewrite (6.28), redirect (6.25).

---

## Notable design traits

- Config mistakes panic at `New` with a readable message (CORS credentials with `*`, keyauth without Validator, bad hosts, bad bcrypt/SHA hash, encryptcookie without key, session AbsoluteTimeout < IdleTimeout, HSTS preload with excluded subdomains, empty static root). There is no single "check the app" step; each middleware validates itself on construction.
- `recover` is opt-in: panics are not recovered unless the middleware is installed.
- `timeout` defaults to no timeout (0), and on expiry the handler goroutine keeps running with an abandoned ctx; the ctx goes back to the pool only after it exits.
- Several security defaults are permissive: CORS `AllowOrigins ["*"]`; session and CSRF cookies `Secure=false`, `HTTPOnly=false`; `SkipEmptySessions=false` (every cookie-less request stores a session record); idempotency in-memory store has no size limit; limiter/csrf in-memory stores have no entry cap.
- Others are strict by default: cache MaxBytes 1 MiB with entry cap, credential-aware cache partitioning, `X-Cache`; proxy blocks private IPs and HTTPS-to-HTTP redirect downgrades, re-validates DNS at dial; basicauth constant-work verification across hash tiers; redirect refuses rules that could make an open redirect.
- Unsafe zero-copy strings: request-derived values are `utils.UnsafeString` unless `Immutable`; middleware copy what they keep (`utils.CopyString`, `entryKey`), with comments at each site.
- Pooled objects reach user code: `session.Session` (must `Release()` after `Store.Get`), `session.Middleware`, `logger.Data` in a custom `LoggerFunc`.
- Refusal statuses are mostly written directly (basicauth 401/400/431, limiter 429, cache 504, etag 304/413, favicon 405/204, healthcheck 503, cors 204), not routed through a uniform error body; CSRF/hostauthorization/earlydata/timeout/paginate return `*fiber.Error` to the app ErrorHandler. Plain-text bodies, no problem+json.
- Idempotency: invalid key returns a plain error (500 under the default ErrorHandler); concurrent duplicates block on a lock (409 only past 100 waiters); no request-body fingerprint.
- Limiter's increment is a per-process mutex around Storage get/set: not atomic across instances on a shared store.
- requestid trusts any visible-ASCII incoming `X-Request-ID` of any length.
- logger `${reqHeaders}` writes Authorization and Cookie unredacted; built-in tags strip control chars (`SanitizeValue`), custom tags and `LoggerFunc` must call it themselves.
- paginate silently clamps/defaults bad `limit`/`page`; its cursor is unsigned base64url JSON.
- Many middleware register logger tags at first `New` through a global registry (`RegisterContextTag`, `sync.Once`).
- pprof and expvar have no built-in protection; `Next` or route placement is the only guard.
- Heavy RFC citation in comments (RFC 9110/9111 caching, 6750, 7617, 8470, 8594, 9745), and many fixes documented as comments at the site (multi-line Authorization refusal, Vary merging, cache key versioning).
- SSE uses `c.Abandon()` and `SendStream`; heartbeat 15 s by default; no broadcast hub.

## Docs-claimed but not in source

- compress "skips bodies <200B": no such threshold in `middleware/compress`; any minimum size would be fasthttp's, not visible here.
- proxy "Via header": no `Via` is written (`grep -n 'HeaderVia\|"Via"'` over non-test proxy files: none).
- Every other docs item in section 16 of `fiber.md` was found in source.

## In source but not in the docs inventory

- `deprecation` middleware (Deprecation / Sunset / Link headers, RFC 9745 / 8594), whole package.
- csrf: `NewCrossOriginProtection` / `CrossOriginConfig` (tokenless, `net/http.CrossOriginProtection` model); `Sec-Fetch-Site` validation; Referer check on HTTPS only; `HandlerFromContext`, `Handler.DeleteToken`; panic when the Extractor reads the CSRF cookie.
- cache: `DisableMaxBytes`; entry-count cap `MaxBytes/256` (min 1024); cacheable status list; credential refusal (401/403/407) ending entries; `cacheKeyVersion`.
- basicauth: `{SHA512}` hashes and bare hex/base64 SHA-256; 431 on HeaderLimit; multi-line Authorization refused; NFC normalization; `${username}` log tag.
- session: `Codec`, `JSONCodec`, `NewCodec`, `GetInto`, `GetAs[V]`, `SkipEmptySessions`, `HashStorageKeys`, `StorageKeyPrefix`, `AbsoluteExpiry`, `IdleTimeout()`; fixation guard on read-only extractors.
- proxy: `SecurityPolicy` fields `AllowedSchemes`, `RedirectSensitiveHeaders`, `KeepHopByHopHeaders`, `AllowAmbiguousSlashes`, `AllowPathParameters`, `AllowQueryMerge`; dial-time DNS rebinding check; sentinel errors; `X-Real-IP` set.
- idempotency: `MemoryLock`/`NewMemoryLock`, `ErrTooManyWaiters` (409, 100 waiters), 1 MiB cap on stored streams, `IsFromCache`/`WasPutToCache`.
- limiter: `MaxFunc` returning 0 disables limiting for that request; LimitReached is wrapped to set 429 and Retry-After first.
- logger: `RegisterTag`, `MustRegisterTag`, `RegisterContextTag`, `SanitizeValue`, `LoggerToWriter`, `UnknownTagError` (unknown tag panics).
- sse: `Stream.Comment`, `Stream.Retry`, `Stream.LastEventID`, `Stream.Done`, `Stream.Err`; `X-Accel-Buffering: no`.
- encryptcookie: cookie name as AES-GCM additional data; deferred encryption of responses sent after a panic.
- earlydata: `IsEarly(c)`; refusal when the proxy is untrusted.
- redirect: open-redirect guard that refuses to compile host-capturing rules.
- requestid: reuse of a valid incoming ID, `request-id`/`requestid` log tags.
- paginate: `maxCursorLen` 2048 and 400 on bad cursor; `SortOrderFromString`.
