# Gorilla toolkit: source inventory

Gorilla is a set of independent packages on `net/http`, not a framework: there is no app object, no context type, no handler signature of its own. Every package takes and returns `http.Handler`, `*http.Request` and `http.ResponseWriter`. Each section below names the repo that covers it, or says "not covered by Gorilla" with the grep that found nothing.

## Header

- **Date read**: 2026-12-05. Read only (grep, sed, cat); nothing built or run. All eight clones are shallow (`git rev-parse --is-shallow-repository` is `true` for each), so `git log` shows one commit per repo.

| repo (under `src/`) | module | SHA | last commit date and subject | tag at HEAD |
|---|---|---|---|---|
| gorilla_mux | github.com/gorilla/mux (go 1.20) | db9d1d0073d27a0a2d9a8c1bc52aa0af4374d265 | 2024-06-19 "added test for router in context" | none |
| gorilla_websocket | github.com/gorilla/websocket (go 1.20) | e064f32e3674d9d79a8fd417b5bc06fa5c6cad8f | 2025-03-19 "Implements HTTPS proxy functionality" | none |
| gorilla_sessions | github.com/gorilla/sessions (go 1.23) | bb4cd60c952a9ce48ea0dc6cc7b282ff79c38263 | 2024-08-20 "chore: Update readme to relect go 1.23 release" | v1.4.0 |
| gorilla_handlers | github.com/gorilla/handlers (go 1.20, needs felixge/httpsnoop v1.0.3) | 9c61bd81e701cf500437e1b516b675cdd3b73ca7 | 2024-01-21 "Support logging Authorization User" | none |
| gorilla_csrf | github.com/gorilla/csrf (go 1.20, needs securecookie v1.1.2) | 9dd6af1f6d30fc79fb0d972394deebdabad6b5eb | 2025-01-23 "Merge commit from fork" | v1.7.3 |
| gorilla_schema | github.com/gorilla/schema (go 1.20) | cd59f2f12cbdfa9c06aa63e425d1fe4a806967ff | 2024-06-30 "Merge pull request from GHSA-3669-72x9-r9p3" | v1.4.1 |
| gorilla_securecookie | github.com/gorilla/securecookie (go 1.20) | eae3c1840ec4adda88a4af683ad0f60bb690e7c2 | 2023-10-18 "update GitHub workflows (#82)" | v1.1.2 |
| gorilla_rpc | github.com/gorilla/rpc (go 1.20); `v2/` has no go.mod of its own | 4342b77e905ec9e64d60a767671d0a8f6fa98d38 | 2024-03-05 "Make request body readable and changeable in interceptFunc and beforeFunc (#81)" | none |

- **Exported-symbol counts**, from `grep -rn --include='*.go' --exclude='*_test.go' --exclude-dir=vendor --exclude-dir=examples -E '^func [A-Z]|^func \([^)]*\) [A-Z]|^type [A-Z]' <repo>`: mux 81, websocket 70, sessions 30, handlers 43, csrf 24, schema 23, securecookie 37, rpc 94 (rpc counts v1 root, `json/`, `protorpc/`, the near-duplicate `v2/` tree and `v2/json2/testapp`). Total 402.
- **No `Config` structs** exist anywhere in scope. The equivalents are: `websocket.Upgrader` (`gorilla_websocket/server.go:27`), `websocket.Dialer` (`gorilla_websocket/client.go:53`), `sessions.Options` (`gorilla_sessions/options.go:12`), csrf's unexported `options` struct set by functional `Option`s (`gorilla_csrf/csrf.go`, `gorilla_csrf/options.go`), handlers' unexported `cors` struct set by `CORSOption`s (`gorilla_handlers/cors.go:12`), mux's unexported `routeConf` (`gorilla_mux/mux.go:82`), and setter methods on `schema.Decoder` and `securecookie.SecureCookie`.
- **Maintenance state.** What the clones show: every LICENSE but websocket's and sessions' reads "Copyright (c) 2023 The Gorilla Authors" (sessions: 2024; websocket keeps "2013 The Gorilla WebSocket Authors"), the READMEs carry the new Gorilla logo and GitHub Actions badges (websocket still shows CircleCI), and commits run to 2025-03 (websocket) and 2025-01 (csrf). No README carries an archive notice. `gorilla_websocket/go.mod` retracts v1.5.2 ("tag accidentally overwritten"). `gorilla_sessions/README.md` says the latest version requires Go 1.23 for the Partitioned cookie attribute and v1.3.0 is the last for older Go. **Claim, not provable from the shallow clones**: the gorilla organisation archived its repositories in December 2022 and they were unarchived under new maintainers in mid-2023; the 2023 relicensing header and the post-2023 commit dates fit that, but the history that would show it is not in the clone.
- **No prior docs inventory** exists for Gorilla, so items are not checked against one; the two closing docs sections are "n/a".

## 1. Routing (gorilla/mux)

The router is a linear list of `*Route`, each a list of matchers, tried in registration order; the first route whose every matcher passes wins (`gorilla_mux/mux.go:151`). There is no tree and no priority: specificity comes only from order.

| feature | symbol | file:line | options and defaults | behaviour notes |
|---|---|---|---|---|
| Router | `NewRouter`, `Router` | `gorilla_mux/mux.go:32`, `:54` | exported fields `NotFoundHandler`, `MethodNotAllowedHandler`, `KeepContext` (no-op, kept for compatibility) | `ServeHTTP` at `mux.go:188` |
| Route builder | `Router.NewRoute`, `Handle`, `HandleFunc`, `Path`, `PathPrefix`, `Host`, `Headers`, `Methods`, `Queries`, `Schemes`, `MatcherFunc`, `Name`, `BuildVarsFunc` | `mux.go:314-392` | each is `r.NewRoute().X(...)` | new route copies the router's `routeConf` (strictSlash, useEncodedPath, skipClean, regexps, matchers, buildScheme) (`mux.go:113`) |
| Methods | `Route.Methods` | `gorilla_mux/route.go:398` | methods upper-cased | a method-only miss records `ErrMethodMismatch` and keeps trying other routes (`route.go:58`) |
| Path template | `Route.Path` | `route.go:426` | `{name}` default pattern `[^/]+`; `{name:regexp}` | template must start with `/` or the route gets an error (`route.go:253`); a Path on a subrouter route is appended to the parent's path template (`route.go:255`) |
| Path prefix | `Route.PathPrefix` | `route.go:442` | no `$` anchor | "/foo" also matches "/foobar"; StrictSlash has no effect on it (doc at `route.go:434-441`) |
| Host | `Route.Host` | `route.go:366` | `{name}` default pattern `[^.]+` (`gorilla_mux/regexp.go:54`) | if the template has no `:` the request host's port is stripped before matching (`regexp.go:146`, `:189`); host comes from `r.URL.Host` when absolute else `r.Host` (`regexp.go:399`) |
| Headers | `Route.Headers`, `Route.HeadersRegexp` | `route.go:312`, `:338` | key/value pairs; empty value means "header present" | keys canonicalised; odd pair count is a route error |
| Queries | `Route.Queries` | `route.go:466` | pairs; value may hold `{name}` / `{name:pattern}`, default pattern `.*` (`regexp.go:52`); empty value means "key present, any value" | matches the first occurrence of the key in RawQuery (`regexp.go:257`); a query mismatch makes the whole match `ErrNotFound` even when another route would only differ by method (`route.go:69`); odd pair count sets the error and **returns a nil `*Route`** (`route.go:471`), so a chained call panics with a nil dereference |
| Schemes | `Route.Schemes` | `route.go:512` | lower-cased; first one is the build scheme | uses `r.URL.Scheme`, else `http`/`https` from `r.TLS` (doc says set it with handlers.ProxyHeaders) |
| Custom matcher | `MatcherFunc` type and `Route.MatcherFunc` | `route.go:374`, `:382` | `func(*http.Request, *RouteMatch) bool` | any matcher can also set `match.Vars` |
| Regex vars | `newRouteRegexp` | `regexp.go:41` | `regexp.Compile` replaceable via the package var `RegexpCompileFunc` (`mux.go:26`) | a capture group inside a user pattern **panics** at registration ("Only non-capturing groups are accepted") (`regexp.go:138-139`); unbalanced braces and empty name/pattern are route errors |
| Duplicate var names | `uniqueVars` | `mux.go:550` | | duplicate names across host/path/query are a route error |
| Path vars | `Vars(r)` | `mux.go:466` | `map[string]string` in the request context | `nil` when no vars; values are the raw matched substrings (decoded path unless `UseEncodedPath`) |
| Subrouter | `Route.Subrouter` | `route.go:557` | inherits the parent route's conf, shares the named-routes map | subrouter is added as a matcher of the parent route; inner routes are tried only if the parent's matchers pass |
| StrictSlash | `Router.StrictSlash` | `mux.go:261` | default false | when true, `/path` and `/path/` both match; the non-canonical one gets a 301 redirect to the template's form (`regexp.go:369-380`); 301 turns POST into GET in browsers (doc comment) |
| Path cleaning | `Router.SkipClean` | `mux.go:274` | default false (clean on) | `path.Clean` of the path (or EscapedPath with UseEncodedPath); if it changed, **301** with `Location` to the cleaned URL, before any route match (`mux.go:189-198`) |
| Encoded path | `Router.UseEncodedPath` | `mux.go:304` | default off | match against `URL.EscapedPath()` so `%2F` stays one segment |
| Omit route from context | `OmitRouteFromContext`, `OmitRouterFromContext` | `mux.go:284`, `:293` | default false (both stored) | saves the `context.WithValue` allocations |
| Current route/router | `CurrentRoute`, `CurrentRouter` | `mux.go:477`, `:484` | | from context |
| Naming and reverse URL | `Route.Name`, `Router.Get`/`GetRoute`, `Route.URL`, `URLHost`, `URLPath` | `route.go:212`, `mux.go:232`, `route.go:606`, `:648`, `:676` | pairs of var/value; `BuildVarsFunc` (`route.go:530`) composes transforms before building | every variable required; value checked against its pattern; **path values are not escaped**, query values are `url.QueryEscape`d (`regexp.go:220`); a second `Name` on a route is a route error (`route.go:214`); scheme is `http` unless `Schemes` gave one |
| Build-only route | `Route.BuildOnly` | `route.go:126` | | never matches, only builds URLs |
| Route metadata | `Route.Metadata`, `GetMetadata`, `MetadataContains`, `GetMetadataValue`, `GetMetadataValueOr` | `route.go:134-165` | `map[any]any` | `ErrMetadataKeyNotFound` (`mux.go:28`) |
| Route listing | `Router.Walk`, `WalkFunc`, `SkipRouter` | `mux.go:397`, `:408`, `:403` | | depth-first over routes and subrouters with ancestors |
| Introspection | `GetPathTemplate`, `GetPathRegexp`, `GetQueriesRegexp`, `GetQueriesTemplates`, `GetMethods`, `GetHostTemplate`, `GetVarNames`, `GetName`, `GetHandler`, `GetHandlerWithMiddlewares`, `GetError` | `route.go:701-796`, `:121` | | doc comments name API docs and instrumentation as the use |
| 404 | `Router.NotFoundHandler` | `mux.go:57`, `:174`, `:224` | default `http.NotFoundHandler()` (text "404 page not found") | |
| 405 | `Router.MethodNotAllowedHandler` | `mux.go:61`, `:220`, `:670` | default writes status 405 with **no body and no `Allow` header** | |
| Route errors | `Route.GetError` | `route.go:121` | | a build error (bad template, duplicate var, odd pairs, second name) is stored on the route and the route **silently never matches** (`route.go:48`); nothing is raised at `ServeHTTP` or at startup |
| HEAD / OPTIONS auto | none | | | no automatic HEAD for GET and no automatic OPTIONS; `CORSMethodMiddleware` covers only `Access-Control-Allow-Methods` (see 6) |
| Case sensitivity | | `regexp.go:41`, `route.go:398` | | path and host regexps are case-sensitive; methods are upper-cased at registration |
| Test helper | `SetURLVars` | `gorilla_mux/test_helpers.go:17` | | puts vars in a request's context for handler unit tests |

A second, simpler method dispatcher lives in handlers: `MethodHandler` (`map[string]http.Handler`) answers 405 "Method not allowed" with a sorted `Allow` header, and OPTIONS with 200 and `Allow` (`gorilla_handlers/handlers.go:26-44`).

## 2. Context / handler model

- Plain `http.Handler`. Gorilla has no context type; every package stores values with `context.WithValue` and returns a new `*http.Request` via `r.WithContext` (mux `mux.go:493-516`, csrf `gorilla_csrf/context.go:20`), except sessions, whose `GetRegistry` **overwrites the caller's `*http.Request` in place** (`*r = *r.WithContext(...)`, `gorilla_sessions/sessions.go:119`).
- Nothing is pooled that reaches user code. The pools that exist are internal: websocket's flate reader/writer pools (`gorilla_websocket/compression.go:22-23`) and the optional `Upgrader.WriteBufferPool` whose value type is wrapped so applications cannot depend on it (`gorilla_websocket/conn.go:238`).
- Middleware: `mux.MiddlewareFunc func(http.Handler) http.Handler` (`gorilla_mux/middleware.go:11`), `Router.Use` (`middleware.go:24`), `Route.Use` (`middleware.go:38`). Router middleware wraps only a matched handler; it is not run for 404/405 (`mux.go:155-158`). Route middleware runs after router middleware.
- Abort/next: by not calling `next.ServeHTTP`. No locals beyond the request context.

## 3. Request binding and validation (gorilla/schema)

| feature | symbol | file:line | options and defaults | behaviour notes |
|---|---|---|---|---|
| Decoder | `NewDecoder`, `Decoder.Decode(dst, map[string][]string)` | `gorilla_schema/decoder.go:20`, `:82` | `maxSize` 16000 (`decoder.go:16`), tag `schema` (`cache.go:22`) | dst must be pointer to struct; iterates the source map, so error order is map order; returns `MultiError` (map path to error) |
| Struct tags | `schema:"name,required,default:a|b,omitempty"`; `-` skips | `cache.go:156`, `:199-200`, `:278-311` | `SetAliasTag` changes tag name (`decoder.go:34`) | dotted paths for nested structs, `a.0.b` for slices of structs (`cache.go:46`, `:77`) |
| required | `EmptyFieldError` | `decoder.go:194`, `:584` | | checked after decode against the **source map keys** (a present but empty key counts as empty) |
| default | `setDefaults` | `decoder.go:110` | `default:` value, `|` separates slice items | only bool, ints, uints, floats, string and pointers/slices of them; `required` plus `default` is an error |
| Unknown keys | `IgnoreUnknownKeys` | `decoder.go:58` | **default false**: an unknown key is an `UnknownKeyError` | |
| Empty values | `ZeroEmpty` | `decoder.go:46` | default false: empty string leaves the field unchanged | |
| Index cap | `MaxSize` | `decoder.go:65` | 16000 | caps the index in `items.N.field` (slice-of-struct paths) so a client cannot make a huge slice (`decoder.go:318`); inferred from the HEAD commit subject (GHSA-3669-72x9-r9p3) to be that advisory's fix |
| Converters | `builtinConverters`, `RegisterConverter`, `Converter` | `converter.go:33`, `decoder.go:70`, `converter.go:12` | bool, int*, uint*, float*, string; bool accepts `"on"` | `encoding.TextUnmarshaler` honoured on fields and slice elements (`decoder.go:334`, `:488`); a field of an unsupported type (no converter, not struct) is **dropped from the struct info**, so its key then reports as unknown (`cache.go:186`) |
| Errors | `ConversionError{Key, Type, Index, Err}`, `UnknownKeyError`, `EmptyFieldError`, `MultiError` | `decoder.go:550-620` | | `MultiError.Error()` shows one error "(and N other errors)" |
| Encoder | `NewEncoder`, `Encode(src, map[string][]string)`, `RegisterEncoder`, `SetAliasTag` | `gorilla_schema/encoder.go:19-39` | `omitempty` honoured | struct to url.Values |
| Cache | `cache` with `sync.RWMutex` | `cache.go:29` | | struct metadata cached per type |

Sources: schema decodes only a `map[string][]string`; the caller calls `r.ParseForm()` and passes `r.PostForm` or `r.URL.Query()`. Path vars come from `mux.Vars` (map[string]string), headers and cookies from `net/http`. JSON, XML, msgpack, CBOR, YAML, TOML, protobuf binding: **not covered by Gorilla** (the user calls `encoding/json` themselves). Validation beyond `required`: **not covered by Gorilla** (`grep -rniE 'validat'` over the eight repos finds only csrf doc text and `handlers.OriginValidator`).

## 4. Responses and rendering

Not covered by Gorilla: handlers write to `http.ResponseWriter` directly. No JSON/XML render helpers, templates, negotiation, or redirect helpers beyond `net/http`. The only response-shaped helpers are websocket's `Conn.WriteJSON`/`ReadJSON` (`gorilla_websocket/json.go:23`, `:49`), csrf's `TemplateField` (an `html/template.HTML` hidden input, `gorilla_csrf/helpers.go:59`) and `TemplateTag = "csrfField"` (`gorilla_csrf/csrf.go:48`), and rpc's codecs (section 20).

## 5. Error handling

- No framework error handler; each package answers errors itself as plain text:
  - mux: 404 via `http.NotFoundHandler`, 405 empty (section 1); route build errors silent (`route.go:48`).
  - websocket handshake: `http.Error(w, StatusText(status), status)` plus `Sec-Websocket-Version: 13`, or `Upgrader.Error` if set (`gorilla_websocket/server.go:76`); returns `HandshakeError`.
  - csrf: 403 `"Forbidden - <reason>"` via `unauthorizedHandler` (`gorilla_csrf/csrf.go:374`), replaceable with `ErrorHandler`; reason readable by `FailureReason(r)` (`helpers.go:29`).
  - handlers: CORS writes bare 400/403/405 with no body (`cors.go:67`, `:73`, `:86`); `ContentTypeHandler` 415 text naming expected types (`handlers.go:114`).
  - schema: typed errors (section 3).
  - securecookie: `Error` interface with `IsUsage`, `IsDecode`, `IsInternal`, `Cause` (`gorilla_securecookie/securecookie.go:27-76`); `ErrMacInvalid` (`:112`).
- **Panics**: nothing recovers by default; mux, schema, csrf, sessions do not recover. `handlers.RecoveryHandler` (section 6) is opt-in. Panics Gorilla itself raises: mux capture group in a pattern (`regexp.go:139`), websocket concurrent write (`conn.go:626`) and 1000 reads after a failed read (`conn.go:1040`).

## 6. Middleware (gorilla/handlers unless noted)

### LoggingHandler / CombinedLoggingHandler / CustomLoggingHandler
- `gorilla_handlers/logging.go:242`, `:223`, `:248`; `LogFormatter func(io.Writer, LogFormatterParams)` (`:31`); `LogFormatterParams{Request, URL, TimeStamp, StatusCode, Size}` (`:22`).
- Formats: Apache Common Log (`host - user [02/Jan/2006:15:04:05 -0700] "METHOD uri proto" status size`, `logging.go:151-196`) and Combined (adds quoted Referer and User-Agent, `:207`). URI and header strings are escaped (control bytes as `\x..`).
- Default status 200 if `WriteHeader` is never called (`logging.go:71`); a successful Hijack records 101 (`handlers.go:78`). Wraps the writer with `httpsnoop` so Flusher/Hijacker/ReaderFrom survive.
- Username: from `URL.User`; the code copies `req.URL.User` back after the handler runs (`logging.go:55`), so an auth middleware below can set it (inferred from the HEAD commit subject "Support logging Authorization User" to be that commit's change).
- Timestamp is request start; no latency field. Logs after the handler returns, with **no defer**: a panic in the handler means no line. If `MultipartForm.RemoveAll()` fails the line is **skipped silently** (`logging.go:49`).

### RecoveryHandler
- `gorilla_handlers/recovery.go:45`; options `RecoveryLogger(RecoveryHandlerLogger)` (`:54`, interface `Println(...interface{})`), `PrintRecoveryStack(bool)` (`:64`, default false).
- On panic: `w.WriteHeader(500)` with **no body** (`recovery.go:75`) and `log.Println(err)` (or the logger), stack only if enabled. Does not special-case `http.ErrAbortHandler`; if headers were already sent the 500 is a superfluous WriteHeader.

### CompressHandler / CompressHandlerLevel
- `gorilla_handlers/compress.go:63`, `:73`; default level `gzip.DefaultCompression`, out-of-range level falls back to it (`:74`).
- Picks the first of `gzip` or `deflate` in `Accept-Encoding` by **exact token equality** after trimming spaces (`compress.go:86-88`): `gzip;q=0.8` does not match, so a q-value disables compression; q=0 is never read either. No brotli/zstd.
- Always adds `Vary: Accept-Encoding` (`:95`); skips requests with an `Upgrade` header (`:104`); sets `Content-Encoding`, deletes `Content-Length` on write, sniffs `Content-Type` with `http.DetectContentType` if unset (`:32`); deletes the request's `Accept-Encoding` so inner handlers do not double-compress.
- **No minimum size, no content-type filter, no skip for already-compressed bodies or 204/304**. Writers are allocated per request (no pool). Flush flushes the compressor then the writer.

### ProxyHeaders
- `gorilla_handlers/proxy_headers.go:43`. Sets `r.RemoteAddr` from `X-Forwarded-For` (the text before the first `", "`, i.e. the **left-most, client-supplied** entry, `:71-80`), else `X-Real-IP`, else `Forwarded: for=` (regex `:25`); `r.URL.Scheme` from `X-Forwarded-Proto`, `X-Forwarded-Scheme`, or `Forwarded: proto=` (`:101`); `r.Host` from `X-Forwarded-Host` (`:56`).
- **No trusted-proxy list or hop count**: whatever a client sends is believed. Doc comment says to use it only behind a proxy that sets these headers.

### CORS
- `gorilla_handlers/cors.go:157`, options: `AllowedHeaders` (append; always allows `Accept`, `Accept-Language`, `Content-Language`, `Origin`, `:31`), `AllowedMethods` (replace; default GET, HEAD, POST, `:30`), `AllowedOrigins` (`:232`; `*` collapses to match-all), `AllowedOriginValidator(func(string) bool)` (`:248`), `OptionStatusCode` (default 200, `:29`), `ExposedHeaders`, `MaxAge` (capped at **600** seconds, `:295`; unset means no header), `IgnoreOptions`, `AllowCredentials`. Option errors are discarded (`parseCORSOptions`, `:165`).
- **Default with no options: every origin allowed**, answered `Access-Control-Allow-Origin: *` (`:117-118`, `isOriginAllowed` `:331`).
- Preflight: no `Access-Control-Request-Method` is a bare 400; method not allowed is a bare 405; a requested header not allowed is a bare 403 (`:66-86`); success writes `OptionStatusCode` and does not call the next handler.
- An OPTIONS request with no or a disallowed Origin is **answered 200 empty and not passed on** unless `IgnoreOptions` (`:52-56`).
- `Vary: Origin` is set only when more than one origin is listed (`:113`), not when a validator echoes the origin. With no origins configured, `AllowCredentials` still sends `*` together with `Allow-Credentials: true`.

### CanonicalHost
- `gorilla_handlers/canonical.go:29`, `CanonicalHost(domain string, code int)`. Redirects with `code` to `scheme://host + path + ?query` when `r.Host` (cut at space or `/`) differs case-insensitively (`:52-58`). An unparsable domain or one without scheme and host passes requests through silently. The port in `r.Host` counts in the comparison.

### HTTPMethodOverrideHandler
- `gorilla_handlers/handlers.go:137`. For POST only: reads form key `_method` (this parses the body via `FormValue`, `:140`) then header `X-HTTP-Method-Override`; only PUT, PATCH, DELETE are accepted (`:144`); case-sensitive.

### ContentTypeHandler
- `gorilla_handlers/handlers.go:98`. For PUT, POST, PATCH only: Content-Type (before `;`, exact case) must be in the list, else 415 with a message naming the expected types.

### MethodHandler
- `gorilla_handlers/handlers.go:26`, see end of section 1.

### mux.CORSMethodMiddleware
- `gorilla_mux/middleware.go:55`. For a matched route that has an OPTIONS method matcher, sets `Access-Control-Allow-Methods` to all methods of routes matching the same request (`getAllMethodsForRoute`, `:74`). Does not set any other CORS header and does not answer the preflight; routes without OPTIONS are untouched.

### csrf.Protect
- Section 9.

## 7. Auth

Not covered by Gorilla. `grep -rniE 'jwt|BasicAuth|bearer'` over the eight repos (excluding vendor, examples, tests): 0 non-comment hits. mux's README has an example authentication middleware only (`gorilla_mux/example_authentication_middleware_test.go`, a test file).

## 8. Sessions and cookies (gorilla/sessions, gorilla/securecookie)

### sessions
| feature | symbol | file:line | defaults | notes |
|---|---|---|---|---|
| Store interface | `Store{Get, New, Save}` | `gorilla_sessions/store.go:25` | | custom backends implement it |
| Cookie store | `NewCookieStore(keyPairs...)` | `store.go:53` | `Path "/"`, `MaxAge 86400*30`, **`SameSite None`, `Secure true`, HttpOnly false** (`:57-60`) | whole `Values` map is gob-encoded into the cookie via securecookie (`:107`); decode failure returns a **new session plus the error** (`:90-103`) |
| Filesystem store | `NewFilesystemStore(path, keyPairs...)` | `store.go:142` | path `os.TempDir()` when empty (`:144`); `Path "/"`, `MaxAge 86400*30`, **no Secure, no SameSite, HttpOnly false** | ID is base32 of 32 random bytes (`:231`); file `session_<ID>` written 0600 under a package-global RWMutex (`:261-270`); `MaxAge <= 0` deletes the file and the cookie (`:220`); **no garbage collection of expired files**; doc says "still experimental and not well tested" |
| MaxLength | `FilesystemStore.MaxLength` | `store.go:173` | doc says 4096 (it is securecookie's default) | `0` means unlimited |
| MaxAge | `CookieStore.MaxAge`, `FilesystemStore.MaxAge` | `store.go:121`, `:249` | | also sets every codec's MaxAge |
| Options | `Options{Path, Domain, MaxAge, Secure, HttpOnly, Partitioned, SameSite}` | `gorilla_sessions/options.go:12` | | MaxAge 0 = session cookie, <0 = delete now |
| Session | `Session{ID, Values map[interface{}]interface{}, Options, IsNew}`, `NewSession`, `Save`, `Name`, `Store` | `gorilla_sessions/sessions.go:21-90` | | `Values` is untyped; custom types need `gob.Register` (package registers `[]interface{}` at init, `:169`) |
| Flash | `Session.AddFlash(v, key...)`, `Session.Flashes(key...)` | `sessions.go:65`, `:47` | key `_flash` (`:16`) | `Flashes` deletes the key but the caller must `Save` for it to stick |
| Registry | `GetRegistry`, `Registry.Get`, `Registry.Save`, package `Save(r, w)` | `sessions.go:109`, `:132`, `:148`, `:173` | | one decoded session per name per request; invalid cookie name is an error (`lex.go:97`); `Save` aggregates errors into `MultiError` (`:197`) |
| Cookie helper | `NewCookie(name, value, *Options)` | `sessions.go:180` | | also sets `Expires` from MaxAge (IE compatibility); `Expires = Unix(1,0)` when MaxAge < 0 |

Nothing writes the cookie automatically: the handler must call `session.Save(r, w)` (or `sessions.Save`) before writing the body.

### securecookie
| feature | symbol | file:line | defaults | notes |
|---|---|---|---|---|
| Codec | `New(hashKey, blockKey)`, `SecureCookie`, `Codec{Encode, Decode}` | `gorilla_securecookie/securecookie.go:135`, `:155`, `:116` | HMAC `sha256.New`, `maxAge 86400*30`, `maxLength 4096`, serializer `GobEncoder` (`:139-142`); `blockKey` nil means sign only; non-nil selects AES via `aes.NewCipher` (`:148`, key 16/24/32 bytes) | a missing hash key is stored as `s.err` and returned at every Encode/Decode, not at `New` (`:145`) |
| Format | `Encode` | `:259` | | serialize, optionally encrypt (AES-CTR, random IV prepended, `encrypt` `:396`), base64, MAC over `name|timestamp|value` (cookie name bound into the MAC), base64 again; length checked after encoding (`:288`) |
| Decode | `Decode` | `:303` | | length check first (`:312`), MAC compared with `subtle.ConstantTimeCompare` (`:384`), then timestamp: `minAge` (`:336`) and `maxAge` (`:339`), then decrypt, then deserialize. Encrypt-then-MAC |
| Options | `MaxLength`, `MaxAge`, `MinAge`, `HashFunc`, `BlockFunc`, `SetSerializer` | `:194-241` | `MinAge` 0 | `MaxAge(0)` disables expiry |
| Serializers | `GobEncoder`, `JSONEncoder`, `NopEncoder` (raw `[]byte`) | `:179-189`, `:430-477` | gob | |
| Key rotation | `CodecsFromPairs(hash1, block1, hash2, block2, ...)`, `EncodeMulti`, `DecodeMulti` | `:547`, `:565`, `:587` | each codec gets defaults | encode uses the first codec that succeeds; decode tries each in order, returns a `MultiError` of all failures (`:604`) |
| Keys | `GenerateRandomKey(n)` | `:515` | | `crypto/rand`; returns nil on failure; doc warns keys are not persisted |

## 9. Security

### CSRF (gorilla/csrf v1.7.3)
| feature | symbol | file:line | defaults | notes |
|---|---|---|---|---|
| Middleware | `Protect(authKey []byte, opts ...Option) func(http.Handler) http.Handler` | `gorilla_csrf/csrf.go:160` | ErrorHandler `unauthorizedHandler` (403), MaxAge 12h (`defaultAge = 3600*12`, `:39`), field `gorilla.csrf.Token`, cookie `_gorilla_csrf` (`:23`), header `X-CSRF-Token` (`:41`) | `MaxAge < 0` resets to 12h; `MaxAge(0)` means session cookie and no securecookie expiry |
| Cookie flags | `Secure`, `HttpOnly`, `SameSite`, `Domain`, `Path`, `MaxAge`, `CookieName` options | `gorilla_csrf/options.go:13-119` | **Secure true, HttpOnly true, SameSite Lax** (`options.go:152-157`); **Path unset**, so the browser scopes the cookie to the issuing path's directory (doc at `options.go:30`) | |
| Token design | `tokenLength = 32` | `csrf.go:15` | | 32 random bytes kept in a securecookie-signed (HMAC only, JSON serializer) cookie (`store.go:39-80`); the token handed to pages is masked per request: base64(otp ‖ otp XOR token) (`helpers.go:77`), a BREACH mitigation; compared with `subtle.ConstantTimeCompare` after length check (`helpers.go:163`). Not tied to a session: a stateless signed-cookie synchronizer token |
| Safe methods | `safeMethods` | `csrf.go:43` | GET, HEAD, OPTIONS, TRACE | skip all checks but still issue the cookie and put the token in context |
| Origin check | | `csrf.go:280-299` | | if `Origin` is present it must equal scheme+host of the request URL, where the scheme is **assumed https** unless the request was marked with `PlaintextHTTPRequest` (`:367`, `:258-273`), or its host must be in `TrustedOrigins` (host only, no scheme) |
| Referer check | | `csrf.go:301-326` | | only when `Origin` is absent and the request is not marked plaintext: empty Referer is `ErrNoReferer`, an `http` Referer is `ErrBadReferer`, a different host not in `TrustedOrigins` is `ErrBadReferer` |
| Token lookup | `requestToken` | `helpers.go:107` | | header, then `PostFormValue` (this **parses the request body**; any size limit is net/http's, outside this scope), then an already-parsed `MultipartForm` |
| Errors | `ErrNoReferer`, `ErrBadOrigin`, `ErrBadReferer`, `ErrNoToken`, `ErrBadToken` | `csrf.go:53-64` | | stored in context; `FailureReason(r)` (`helpers.go:29`) |
| Helpers | `Token(r)`, `TemplateField(r)`, `UnsafeSkipCheck(r)`, `PlaintextHTTPRequest(r)` | `helpers.go:16`, `:59`, `:45`; `csrf.go:367` | | `UnsafeSkipCheck` must run before Protect; meant for token-authenticated APIs |
| Response | | `csrf.go:355` | | adds `Vary: Cookie` |
| Legacy store | `store_legacy.go` | build tag `!go1.11` | | dead code on any supported Go |

The code comment at `csrf.go:264-268` says scheme and host are set on a copy of the URL "as these are not populated by default for server requests", hence the HTTPS assumption. Claim, not provable from the shallow clone: the v1.7.3 HEAD commit ("Merge commit from fork", a GitHub security-advisory merge) is the fix that introduced this assumption and `PlaintextHTTPRequest`.

### websocket origin
- `Upgrader.CheckOrigin` nil means same-origin: an absent `Origin` passes, a present one must have host equal (ASCII case-fold) to `r.Host` (`gorilla_websocket/server.go:88`). Failure is 403. The deprecated package-level `Upgrade` allows every origin (`server.go:321`).

### CORS, proxy trust, host
- CORS: handlers.CORS (section 6). Proxy trust: handlers.ProxyHeaders, untrusted by design (section 6). Host canonicalisation: handlers.CanonicalHost. Host allow-listing: not covered (mux `Host` matching is routing, not a guard).

### Not covered by Gorilla
- Security headers (CSP, HSTS, X-Frame-Options): `grep -rnE 'Content-Security|Strict-Transport|X-Frame'` 0 hits. The only such header set is rpc's `x-content-type-options: nosniff` (`gorilla_rpc/v2/server.go:251`).
- Body limits and timeouts: `grep -rnE 'MaxBytesReader'` 0 hits; server timeouts are left to `http.Server` (mux doc example sets 15 s Read/Write, `gorilla_mux/doc.go:166-167`). schema's `MaxSize` and securecookie's `MaxLength` are the only size limits; rpc reads the whole body with `io.ReadAll` (section 20).

## 10. Rate limiting, idempotency, circuit breaking, load shedding

Not covered by Gorilla. `grep -rniE 'ratelimit|rate limit|limiter'`: 0 non-comment hits; idempotency and circuit breakers likewise absent.

## 11. Compression and caching

- Response compression: handlers.CompressHandler (gzip, deflate), section 6. WebSocket permessage-deflate: section 13. rpc v2 `CompressionSelector` gzips/deflates rpc responses by `Accept-Encoding` (`gorilla_rpc/v2/compression_selector.go:64`).
- Request decompression, response cache, ETag, conditional requests: not covered by Gorilla (`grep -rnE 'ETag|If-None-Match|If-Modified|Cache-Control'`: 0 non-comment hits).

## 12. Static files, uploads, ranges

Not covered by Gorilla. `grep -rnE 'FileServer|ServeContent|ServeFile|"Range"'` finds only doc examples using `http.FileServer` under `PathPrefix` (`gorilla_mux/doc.go:160`). Uploads: none beyond the logging handler cleaning `MultipartForm` temp files.

## 13. Realtime (gorilla/websocket)

Gorilla websocket is a full RFC 6455 client and server (README says it passes the Autobahn server tests). No SSE (`grep -rniE 'event-stream|Server-Sent'`: 0 non-comment hits), no Socket.IO, no broadcast/hub in the library (the hub is in `examples/chat/hub.go`).

### Upgrader (`gorilla_websocket/server.go:27`)
| field | default (zero value) | behaviour |
|---|---|---|
| `HandshakeTimeout` | 0 | when >0, a **write** deadline for sending the 101 response only, cleared again after it (`server.go:259`, `:273`); when 0 the HTTP server's deadlines are cleared (`SetDeadline(time.Time{})`, `server.go:265`). In either branch no deadline is left on the conn after upgrade unless the app sets one |
| `ReadBufferSize`, `WriteBufferSize` | 0 | 0 reuses the hijacked `bufio.Reader` (if >256 bytes) and the HTTP server's write buffer (`server.go:186-207`); otherwise 4096 each (`conn.go:36-37`); read buffer at least 125. Buffer sizes do not limit message size |
| `WriteBufferPool` | nil | buffer held for the life of the conn; with a pool, taken at `NextWriter` and returned when the message ends (`conn.go:509`, `:557`) |
| `Subprotocols` | nil | first client-offered protocol that the server lists, in **client** order (`server.go:100`), although the field's doc comment says server preference order; if nil, the app may set `Sec-Websocket-Protocol` in `responseHeader` |
| `Error` | nil | `http.Error` with status text and `Sec-Websocket-Version: 13` |
| `CheckOrigin` | nil | same-origin check (section 9) |
| `EnableCompression` | false | negotiate permessage-deflate |

Upgrade checks, in order (`server.go:124-160`): `Connection: upgrade` (400), `Upgrade: websocket` (426 with `Upgrade` header), method GET (405), `Sec-Websocket-Version: 13` (400), an app-supplied `Sec-Websocket-Extensions` response header is refused (500), origin (403), `Sec-WebSocket-Key` must be base64 of 16 bytes (400). Hijack via `http.NewResponseController` (`:175`). Response header values have bytes <= 31 replaced by space (response-splitting guard, `:248`). `IsWebSocketUpgrade(r)` and `Subprotocols(r)` helpers. Package-level `Upgrade(...)` is deprecated, accepts every origin and swallows errors.

### Conn
| feature | symbol | file:line | defaults | notes |
|---|---|---|---|---|
| Read limit | `SetReadLimit` | `conn.go:1123` | **0 = unlimited** | exceeding it sends close 1009 and returns `ErrReadLimit` (`conn.go:933-936`); the count is **frame payload bytes on the wire**, so with compression the decompressed size is not bounded |
| Read API | `NextReader`, `ReadMessage`, `ReadJSON`, `JoinMessages` | `conn.go:1009`, `:1102`; `json.go:49`; `join.go:15` | | one open reader; `NextReader` discards an unread previous message; errors are permanent; after 1000 calls on a failed conn it **panics** "repeated read on failed websocket connection" (`conn.go:1040`) |
| Write API | `NextWriter`, `WriteMessage`, `WriteJSON`, `WritePreparedMessage`, `WriteControl` | `conn.go:527`, `:767`; `json.go:23`; `conn.go:744`, `:415` | | one open writer; `NextWriter` streams a message as frames, each flushed when the write buffer fills (`flushFrame`, `conn.go:565`) |
| Concurrency | | `doc.go:122-135`, `conn.go:626` | | one concurrent reader and one concurrent writer; `Close` and `WriteControl` may be called from any goroutine (write path serialised by a 1-slot channel, `conn.go:247`); concurrent data writes are detected best-effort and **panic** "concurrent write to websocket connection" |
| Deadlines | `SetReadDeadline`, `SetWriteDeadline` | `conn.go:1116`, `:796` | none | a timed-out read corrupts the conn; all later reads fail |
| Ping | `SetPingHandler`, `PingHandler` | `conn.go:1170`, `:1159` | replies pong with the same data, deadline `writeWait` 1 s (`conn.go:34`) | handlers run only inside the app's read calls: an app that never reads never answers pings |
| Pong | `SetPongHandler` | `conn.go:1193` | no-op | the keepalive pattern (pong handler extending the read deadline, ticker pings) is in `examples/chat/client.go:18-27`, `:61-63`, not in the library |
| Close | `SetCloseHandler`, `CloseHandler`, `Close`, `FormatCloseMessage`, `CloseError`, `IsCloseError`, `IsUnexpectedCloseError`, Close* codes | `conn.go:1146`, `:1128`, `:343`, `:1235`, `:104`, `:150`, `:163`, `:44-58` | default handler echoes the code with no text | `Close()` closes the TCP conn **without** a close frame; close frame text must be valid UTF-8 and the code in the valid set (`conn.go:976`, `:203`); after sending a close frame writes return `ErrCloseSent` |
| UTF-8 | | `conn.go:976` | | only close-frame text is validated; **text message payloads are not checked for UTF-8** |
| Control frames | | `conn.go:32`, `:419` | max 125 bytes payload | |
| Compression | `EnableCompression` (Upgrader, Dialer), `Conn.EnableWriteCompression`, `Conn.SetCompressionLevel` | `compression.go:28`, `:48`, `conn.go:1217`, `:1225` | level 1 (`compression.go:18`); write compression on once negotiated | server accepts any client `permessage-deflate` offer and always answers `server_no_context_takeover; client_no_context_takeover` (`server.go:237`); only no-context-takeover is implemented; flate writers pooled per level, readers pooled (`compression.go:22-23`) |
| Prepared messages | `NewPreparedMessage`, `PreparedMessage` | `prepared.go:43` | | frames the payload once per (server/client, compress, level) key and reuses the bytes for every conn: the broadcast optimisation |
| Masking | `maskBytes` | `mask.go:14` (`!appengine`, word-at-a-time via unsafe), `mask_safe.go:10` (`appengine`) | | client frames masked with `crypto/rand` keys |
| Net conn | `NetConn`, `UnderlyingConn` (deprecated), `LocalAddr`, `RemoteAddr`, `Subprotocol` | `conn.go:1203` | | |

### Dialer (client) (`gorilla_websocket/client.go:53`)
Fields: `NetDial`, `NetDialContext`, `NetDialTLSContext`, `Proxy`, `TLSClientConfig`, `HandshakeTimeout`, `ReadBufferSize`, `WriteBufferSize`, `WriteBufferPool`, `Subprotocols`, `EnableCompression`, `Jar`. `DefaultDialer` = `Proxy: http.ProxyFromEnvironment`, `HandshakeTimeout: 45s` (`client.go:156-158`). HTTP and HTTPS proxies via CONNECT (`gorilla_websocket/proxy.go:31`, `client.go:417`; the HEAD commit subject is "Implements HTTPS proxy functionality"). `Dial`, `DialContext` (`client.go:131`, `:175`).

## 14. Server and lifecycle

Not covered by Gorilla: users run `http.Server` themselves (`grep -rniE 'autocert|Shutdown|ListenAndServe'` finds only doc examples, `gorilla_mux/doc.go:170`). mux's README shows graceful shutdown with `srv.Shutdown` (`gorilla_mux/README.md:444-500`). TLS, HTTP/2, h2c, HTTP/3, prefork, unix sockets, proxy protocol: none. The websocket Dialer is the only network client code.

## 15. Observability

- Access logs: handlers.LoggingHandler family (section 6).
- Route templates for metrics labels: mux `GetPathTemplate` and `CurrentRoute` (section 1); nothing emits metrics.
- rpc v2 `RegisterBeforeFunc`/`RegisterAfterFunc` give hooks with method, error and status (section 20).
- Request ID, metrics, tracing, pprof, expvar, health checks: not covered by Gorilla (`grep -rniE 'prometheus|opentelemetry|otel|expvar|pprof'`: 0 non-comment hits; `grep -rniE 'request.?id|X-Request-ID'` finds only JSON-RPC `Id` fields).

## 16. Testing support

- mux `SetURLVars(r, vars)` (`gorilla_mux/test_helpers.go`) for unit-testing handlers that read `mux.Vars`; README shows `httptest` usage.
- securecookie has an unexported injectable timestamp for tests (`securecookie.go:364`).
- No in-memory server or client helper otherwise (users use `net/http/httptest`).

## 17. Storage, cache backends, database integration

- sessions: CookieStore and FilesystemStore only; other backends (Redis, SQL, Mongo, etc.) are third-party implementations of `sessions.Store` (listed in the README, not in this repo).
- Database, cache backends: not covered by Gorilla.

## 18. Jobs, queues, cron, scheduling, pub/sub, events

Not covered by Gorilla. `grep -rniE 'cron|schedul|queue'`: 0 non-comment hits. The websocket chat example's hub is the nearest thing to broadcast, and it lives in `examples/`.

## 19. OpenAPI / docs / Swagger

Not covered by Gorilla. `grep -rniE 'openapi|swagger'`: 0 non-comment hits. mux's introspection methods (`GetPathTemplate`, `GetMethods`, `GetQueriesTemplates`, `Walk`) are documented as material for "simple REST API documentation" (`gorilla_mux/route.go:697-700`).

## 20. Config, env, i18n, CLI, code generation, misc

### gorilla/rpc (JSON-RPC over HTTP)
| feature | symbol | file:line | notes |
|---|---|---|---|
| Server | `NewServer`, `RegisterCodec(codec, contentType)`, `RegisterService(receiver, name)`, `HasMethod` | `gorilla_rpc/v2/server.go:44`, `:74`, `:132`, `:139`; v1 `gorilla_rpc/server.go:41-118` (v1 adds `RegisterTCPService`) | net/rpc-style reflection: methods `func (s *T) M(r *http.Request, args *A, reply *R) error`; methods of other shapes are **skipped silently**, error only when none fit (`gorilla_rpc/v2/map.go:76-113`); method addressed as `"Service.Method"` |
| Dispatch | `Server.ServeHTTP` | `v2/server.go:147` | non-POST is 405 text; codec chosen by Content-Type (without params, lower-cased), or the only codec when Content-Type is empty, else 415; method lookup errors 400; method error status 400; sets `x-content-type-options: nosniff`; **no panic recovery** |
| Hooks | `RegisterInterceptFunc` (may return a replacement request), `RegisterBeforeFunc`, `RegisterValidateRequestFunc(func(*RequestInfo, interface{}) error)`, `RegisterAfterFunc` | `v2/server.go:84-112` | one function each, later calls overwrite; the validate hook runs after decode and before the method; the request is re-decoded after intercept/before (`v2/server.go`, the `codecReq = codec.NewRequest(r)` after the hooks; the HEAD commit subject names this change) |
| Codecs | `v2/json` (JSON-RPC 1.0), `v2/json2` (JSON-RPC 2.0), `v2/protorpc` (ProtoRPC-style JSON, not protobuf), v1 `json`, `protorpc` | `v2/json/server.go:65`, `v2/json2/server.go:83`, `v2/protorpc/server.go:55` | json2 checks `"jsonrpc": "2.0"` (`E_INVALID_REQ`), error codes `E_PARSE -32700` ... `E_SERVER -32000` (`v2/json2/error.go:15-20`), `NewCustomCodecWithErrorMapper` (`:75`), notifications (null id) get no response; **json2 never writes the HTTP status** (always 200 on error); **no batch requests**: the body is unmarshalled into one request object (`v2/json2/server.go:121`; `grep -ci batch` on the file is 0) |
| Body | | `v2/json/server.go:87`, `v2/json2/server.go:107`, `v2/protorpc/server.go:84` | whole body read with `io.ReadAll`, **no size cap** |
| Write failure | | `v2/json/server.go:166`, `v2/protorpc/server.go:160`, `protorpc/server.go:142` | if `w.Write` of the response fails (for example the client went away), the codec calls **`log.Fatal`, exiting the process** |
| Clients | `EncodeClientRequest`, `DecodeClientResponse` | `v2/json/client.go:41`, `v2/json2/client.go:45` | encode failure is `log.Fatal` too (`v2/json2/client.go:48`) |
| Response encoding | `EncoderSelector`, `CompressionSelector`, `DefaultEncoderSelector` | `v2/encoder_selector.go:32`, `:43`, `v2/compression_selector.go:60` | |

### Others
- Config, env, i18n, CLI, code generation: not covered by Gorilla (`grep -rniE 'i18n|locale'`: 0 non-comment hits outside template words).

## Notable design traits

- **Nothing is checked at startup.** A mux route with a bad template, duplicate variable, odd Queries pairs or a second Name stores the error on the route and the route silently never matches (`route.go:48`); only `Route.GetError` reveals it. The one registration-time panic is a capture group in a pattern (`regexp.go:139`). `Route.Queries` with odd pairs even returns a nil `*Route`.
- **Matching is linear and order-dependent**: every request walks the route list and runs regexps; there is no tree, no conflict detection, no specificity ranking.
- **Path cleaning is on by default and answers 301** before routing (`mux.go:189-198`), and StrictSlash redirects are 301 as well; both change POST to GET in browsers.
- **The default 405 has no body and no `Allow` header**, and there is no automatic HEAD or OPTIONS; router middleware does not run on 404/405.
- **Reverse URL building does not escape path values** (only query values), so a value with `/` or `?` produces a different URL if the pattern allows it.
- **No panic recovery anywhere by default**; `RecoveryHandler` is opt-in and answers a bodiless 500. Three rpc codecs (`v2/json`, `v2/protorpc`, v1 `protorpc`; not `v2/json2` or v1 `json`) go further and **`log.Fatal` on a failed response write**, so a disconnecting client can stop the process.
- **Limits are mostly off by default**: websocket `SetReadLimit` is 0 (unbounded) and counts compressed bytes; `HandshakeTimeout` 0 clears all deadlines on the hijacked conn; rpc reads bodies with `io.ReadAll`; CompressHandler has no size floor. The limits that are on: schema's slice index cap 16000, securecookie's 4096-byte value cap, CORS MaxAge capped at 600 s.
- **Security defaults are uneven across packages**: csrf cookies default to Secure, HttpOnly, SameSite=Lax; sessions' CookieStore defaults to Secure and **SameSite=None with HttpOnly false**; FilesystemStore defaults to none of Secure, SameSite or HttpOnly.
- **handlers.CORS with no options allows every origin**, and swallows any OPTIONS request without an allowed Origin as an empty 200; `Vary: Origin` is only set with two or more listed origins.
- **ProxyHeaders trusts the client**: no trusted-proxy list, and it takes the left-most X-Forwarded-For entry.
- **websocket's same-origin default is safe but the deprecated `Upgrade` allows all**, and the library leaves keepalive to the app: ping replies happen only inside read calls, and the read-deadline-plus-pong pattern lives in the chat example.
- **Concurrency misuse is detected by panic, not prevented**: concurrent websocket writes panic best-effort (`conn.go:626`), and a read loop that ignores errors panics after 1000 calls.
- **csrf is a stateless signed-cookie token, masked per request** (BREACH), checking Origin first and Referer only when Origin is missing; v1.7.3 assumes HTTPS unless the request is marked with `PlaintextHTTPRequest`. Its token lookup parses the form body, and its cookie Path defaults to the issuing path.
- **securecookie is encrypt-then-MAC (AES-CTR + HMAC-SHA256)** with the cookie name bound into the MAC, a signed timestamp for MaxAge, constant-time compare, and key rotation by trying codecs in order; a missing key surfaces only at the first Encode/Decode.
- **Sessions are untyped** (`map[interface{}]interface{}` with gob), must be saved explicitly before the body is written, and `GetRegistry` mutates the caller's `*http.Request` in place.
- **schema rejects unknown keys by default** and reports errors as a map keyed by form path, but a field whose type it cannot convert is dropped from the struct info and its key then reports as "invalid path" rather than as an unsupported type.
- **Toolkit, not framework**: no shared context, error model, config or lifecycle; each package invents its own error answer (plain text 403/415/400, bare status codes, or none).
- **Values in context only, nothing pooled reaches user code**: the only pools are websocket's internal flate pools and the opt-in write-buffer pool.

## Docs-claimed but not in source

n/a (no prior docs inventory for Gorilla).

## In source but not in the docs inventory

n/a (no prior docs inventory for Gorilla).
