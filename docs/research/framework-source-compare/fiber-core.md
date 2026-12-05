# Fiber v3 core: source inventory

- Repo: github.com/gofiber/fiber (shallow clone, folder `gofiber_fiber`), scope: the core package and `binder/`, `client/`, `log/`, `addon/retry/`, `extractors/`, user-relevant `internal/`; `middleware/` is excluded (another inventory).
- Commit: `55f3db4051f333b72d83db7f2e8f7ece70fc3fd4`. `git describe` fails on the shallow clone; `app.go` says `const Version = "3.7.0"` (`gofiber_fiber/app.go:40`), so HEAD is at or just after tag v3.7.0.
- Read: 2026-12-05, by grep/sed only (nothing built or run).
- Engine: `github.com/valyala/fasthttp v1.81.0` (`gofiber_fiber/go.mod`). Binding decoder: `github.com/gofiber/schema v1.11.1` (external, not in this repo). Go directive `go 1.26.0`.
- Checklist diffed against: `docs/research/framework-gap/fiber.md` (docs inventory of 2026-11-03), sections 1-15 (16-18 are middleware, contrib, storage: out of scope here).

## Exported-symbol counts

Command: `grep -rn --include='*.go' --exclude='*_test.go' -E '^func [A-Z]|^func \([^)]*\) [A-Z]|^type [A-Z]'` per folder (top-level funcs, methods, types; interface methods are not counted by this regex).

| Folder | Count |
|---|---|
| root package `fiber` | 553 |
| `client/` | 320 |
| `internal/` (not importable; includes test-only helper packages) | 279 |
| `log/` | 67 |
| `binder/` | 50 |
| `extractors/` | 15 |
| `addon/retry/` | 4 |
| Total | 1288 (1009 without `internal/`) |

Interface method sets not counted above: `Ctx` 159 methods (`gofiber_fiber/ctx_interface_gen.go:19`), `Req` 77 (`gofiber_fiber/req_interface_gen.go:14`), `Res` 51 (`gofiber_fiber/res_interface_gen.go:13`), `Router` 18 (`gofiber_fiber/router.go:57-81`), `Register` 13 (`gofiber_fiber/register.go:8`).

Config structs: `fiber.Config` 53 fields (`gofiber_fiber/app.go:210`), `ListenConfig` 20 (`gofiber_fiber/listen.go:52`), `TrustProxyConfig` 5 public (`gofiber_fiber/app.go:624`), `TestConfig` 2 (`gofiber_fiber/app.go:1528`), `RedirectConfig` 2 (`gofiber_fiber/redirect.go:103`), `SendFile` 6 (`gofiber_fiber/res.go:34`), `Cookie` 11 (`gofiber_fiber/res.go:160`), `client.Config` 14 (`gofiber_fiber/client/client.go:954`), `binder.ParserConfig` 4 (`gofiber_fiber/binder/mapping.go:24`), `retry.Config` 4 (`gofiber_fiber/addon/retry/config.go:8`), `log.ContextConfig` 2 (`gofiber_fiber/log/context.go:66`).

### fiber.Config, every field with its default (`gofiber_fiber/app.go:210-618`)

Defaults are applied in `New` (`gofiber_fiber/app.go:786-911`) unless marked "comment only".

| Field | line | Default (where set) | Notes |
|---|---|---|---|
| ServerHeader | 214 | "" (no Server header: `NoDefaultServerHeader = ServerHeader == ""`, app.go init) | |
| StrictRouting | 221 | false | "/foo" and "/foo/" same route; Use on "/foo/" runs for "/foo" either way |
| CaseSensitive | 228 | false | |
| SkipUnmatchedRoutes | 246 | false | 404/405 before middleware; CORS preflight exempt; disabled when >64 RequestMethods |
| DisableHeadAutoRegister | 252 | false | auto HEAD for every GET on by default |
| DisableFlashMessages | 262 | false | flash cookie scan runs on every request by default |
| Immutable | 270 | false | when false, strings from Ctx alias fasthttp buffers (`toString: utils.UnsafeString`, app.go:791); true swaps in `toStringImmutable` (copy) |
| UnescapePath | 280 | false | path always RFC 3986 normalized; true decodes every escape |
| BodyLimit | 286 | 4 MiB (`DefaultBodyLimit`, app.go:664; applied when <=0) | passed to fasthttp `MaxRequestBodySize`; 413 |
| MaxRanges | 292 | 16 | |
| Concurrency | 297 | 256*1024 | fasthttp max concurrent connections |
| Views | 302 | nil | `Load()` called in New; error only logged (`log.Warnf("failed to load views")`, app.go:1706) |
| ViewsLayout | 307 | "" | |
| PassLocalsToViews | 312 | false | |
| PassLocalsToContext | 320 | false | StoreInContext also writes context.Context |
| ReadTimeout | 327 | 0 = unlimited | |
| WriteTimeout | 333 | 0 = unlimited | |
| IdleTimeout | 339 | 0 (falls back to ReadTimeout, so unlimited) | |
| ReadBufferSize | 347 | 8192 | also caps header size (431 on overflow) |
| WriteBufferSize | 352 | 8192 | |
| CompressedFileSuffixes | 362 | gzip ".fiber.gz", br ".fiber.br", zstd ".fiber.zst" | invalid key, path separator, "..", or duplicate suffix panics in New (`normalizeCompressedFileSuffixes`, app.go:742) |
| ProxyHeader | 370 | "" | used by IP() only when proxy trusted |
| GETOnly | 379 | false | 405 with `Allow: GET, HEAD`, no middleware |
| ErrorHandler | 384 | `DefaultErrorHandler` | |
| DisableKeepalive | 390 | false | |
| DisableDefaultDate | 395 | false | |
| DisableDefaultContentType | 400 | false | |
| DisableHeaderNormalizing | 406 | false | |
| AppName | 411 | "" | banner and SharedState prefix |
| SharedStorage | 417 | nil | |
| SharedStatePrefix | 424 | "" -> "gofiber-shared-state-" (+AppName+"-") (`gofiber_fiber/shared_state.go:32`) | |
| StreamRequestBody | 434 | false | only BodyStream sees it unbuffered; Body/FormValue/binders still apply BodyLimit |
| DisablePreParseMultipartForm | 445 | false (forced true when StreamRequestBody) | |
| ReduceMemoryUsage | 455 | false | |
| JSONEncoder / JSONDecoder | 462 / 469 | `encoding/json` Marshal / Unmarshal | |
| MsgPackEncoder / MsgPackDecoder | 476 / 483 | `binder.UnimplementedMsgpack*` (return an error) | |
| CBOREncoder / CBORDecoder | 490 / 497 | `binder.UnimplementedCbor*` (return an error) | the client package defaults to fxamacker/cbor instead |
| XMLEncoder / XMLDecoder | 504 / 511 | `encoding/xml` | |
| TrustProxy | 537 | false | |
| TrustProxyConfig | 542 | `DefaultTrustProxyConfig` (empty) | unparsable entries only `log.Warnf` (`handleTrustedProxy`, app.go:946) |
| EnableIPValidation | 555 | false | without it, IP() returns the raw ProxyHeader value (may be a whole X-Forwarded-For chain) |
| ColorScheme | 560 | `DefaultColors` | |
| StructValidator | 566 | nil (validation step skipped silently) | |
| RequestMethods | 571 | `DefaultMethods`: GET HEAD POST PUT DELETE CONNECT OPTIONS TRACE PATCH QUERY (app.go:687) | method not in list -> 501 |
| EnableSplittingOnParsers | 578 | false | |
| Services | 583 | nil | started inside `New` |
| ServicesStartupContextProvider | 588 | context.Background (comment; `servicesStartupCtx`, `gofiber_fiber/services.go:69`) | |
| ServicesShutdownContextProvider | 593 | context.Background (`gofiber_fiber/services.go:79`) | |
| RegexHandler | 617 | `regexp.MustCompile` (`validateRegexHandler`, `gofiber_fiber/constraint.go:53`) | must be `func(string) T` with `MatchString`; else panics in New |

TrustProxyConfig (`gofiber_fiber/app.go:624-654`): Proxies []string (IPs or CIDRs), LinkLocal, Loopback, Private, UnixSocket; all false/empty by default.

## 1. Routing

| Feature | Symbol | file:line | Options and defaults | Behaviour notes |
|---|---|---|---|---|
| Method helpers | `App.Get/Head/Post/Put/Delete/Connect/Options/Trace/Patch/Query` | `gofiber_fiber/app.go:1206-1263` | handler is `any` | each calls `Add`; `Query` is the RFC QUERY method (`MethodQuery = "QUERY"`, `gofiber_fiber/constants.go:18`) |
| Multi-method | `App.Add(methods, path, handler, handlers...)` | `gofiber_fiber/app.go:1265` | | unknown method panics "add: invalid http method" (`gofiber_fiber/router.go:1331`) |
| All methods | `App.All` | `gofiber_fiber/app.go:1273` | uses `Config.RequestMethods` | |
| Prefix middleware / mount | `App.Use(args ...any)` | `gofiber_fiber/app.go:1150`, arg sorting `useArgs` `gofiber_fiber/app.go:1168` | prefix string, `[]string` of prefixes, handlers, or one `*App` | panics on two prefix args, two sub-apps, or handlers next to a sub-app; unknown arg type panics "use: invalid handler" |
| Handler shapes | `toFiberHandler` | `gofiber_fiber/adapter.go:19` | 17 shapes | `func(Ctx) error`, `func(Ctx)`, 10 Express-style `func(Req, Res[, next])` variants, `http.Handler`, `http.HandlerFunc`, `func(http.ResponseWriter,*http.Request)`, `fasthttp.RequestHandler`, `func(*fasthttp.RequestCtx) error`; anything else panics at registration (`collectHandlers`, `gofiber_fiber/adapter.go:337`). net/http handlers run through an in-core bridge (`wrapHTTPHandler`, `gofiber_fiber/adapter.go:303`), so the core package imports `net/http` |
| Registration checks | `registerForHosts` | `gofiber_fiber/router.go:1293` | | panics: no handler (1296), nil handler (1301), bad method (1331), >30 params (`gofiber_fiber/path.go:1053`, `maxParams = 30` at `gofiber_fiber/ctx.go:33`) |
| Duplicate route | `mergesIntoLastLocked`, `addRoute` | `gofiber_fiber/router.go:1398`, `gofiber_fiber/router.go:1459` | | the same path+method registered twice IN A ROW merges handlers into one route (second handlers run after `Next`); a non-adjacent duplicate is silently added as a second route that is reachable only by `Next` from the first. No refusal either way |
| Matching order | `App.next` | `gofiber_fiber/router.go:664` | | first match in registration order inside a per-method bucket indexed by path prefix hash (`routeTree`, `gofiber_fiber/router.go:157`); `Use` routes are prefix matches and run in order with endpoints |
| Named params | `:name` | `gofiber_fiber/path.go:74-86` (delimiters) | | separators `/ - .` (`routeDelimiter`, `gofiber_fiber/path.go:163`); several params per segment allowed |
| Optional params | `:name?` | `gofiber_fiber/path.go:1378` (`matchBacktrack`) | `maxBacktrackRetries = 16` (`gofiber_fiber/path.go:1374`) | adjacent optional params retried at most 16 times (ReDoS-style bound) |
| Wildcards | `*` (zero or more), `+` (one or more), indexed `*1`, `+2` | `gofiber_fiber/router.go:146` (greedy keys), `Params` maps `*` to `*1` (`gofiber_fiber/req.go:1417`) | | |
| Escapes | `\:` etc. | `RemoveEscapeChar` `gofiber_fiber/path.go:1708`, `RemoveEscapeCharBytes` 1722, `GetTrimmedParam` 1692 | | exported helpers |
| Constraints | `:id<int;min(1)>` | names `gofiber_fiber/path.go:145`, built-ins `gofiber_fiber/constraint.go:156-170`, parsing `gofiber_fiber/path.go:1145` | int, bool, float, alpha, datetime(layout), guid, minLen, maxLen, len, betweenLen, min, max, range, regex(expr) | failing constraint means "route does not match" (404 / next route). An UNKNOWN constraint name is silently dropped (`if handler == nil { continue }`, `gofiber_fiber/path.go:1220-1222`), and an `Analyze` error just leaves typed data empty (`newConstraint`, `gofiber_fiber/constraint.go:219-231`): a typo in a constraint is not refused |
| Custom constraints | `App.RegisterCustomConstraint`, `ConstraintHandler`, `ConstraintAnalyzer`, legacy `CustomConstraint` | `gofiber_fiber/app.go:982`, `gofiber_fiber/constraint.go:73`, `:86`, `:95` | | must be registered before the route that uses it; custom names are looked up first, by exact match, so a custom constraint shadows a built-in of the same spelling (`findConstraintHandler`, `gofiber_fiber/constraint.go:174-179`) |
| Regex engine | `Config.RegexHandler` | `gofiber_fiber/app.go:617` | `regexp.MustCompile` | invoked at registration (may be called more than once per route); reflection-checked signature |
| Path normalization | `normalizeRoutePattern` | `gofiber_fiber/path.go:278` | `UnescapePath` false | request path normalized per RFC 3986 6.2.2 (unreserved escapes decoded, dot segments removed) |
| Pattern test | `RoutePatternMatch(path, pattern, cfg...)` | `gofiber_fiber/path.go:196` | | match without registering |
| Groups | `App.Group(prefix, handlers...)`, `Group` type | `gofiber_fiber/app.go:1281`, `gofiber_fiber/group.go:9` | | handlers become a `Use` on the prefix; nested `Group.Group` (`gofiber_fiber/group.go:166`); `OnGroup` hook |
| Scoped callback | `App.Route(prefix, fn, name...)` | `gofiber_fiber/app.go:1336` | | nil fn panics |
| Route chain | `App.RouteChain(path) Register`, `Registering` | `gofiber_fiber/app.go:1326`, `gofiber_fiber/register.go:30` | | several methods on one path, nestable |
| Host routing | `App.Domain(host)`, `DomainParam(c, key, def...)` | `gofiber_fiber/app.go:1316`, `gofiber_fiber/domain.go:233`, pattern parse `gofiber_fiber/domain.go:55` | max 16 labels (`maxDomainParts`, `gofiber_fiber/domain.go:48`), 253 chars, 63 per label | implemented as a handler wrapper that declines non-matching hosts (`wrapHandlers`, `gofiber_fiber/domain.go:278`); hostname from `c.Hostname()`, so X-Forwarded-Host only with TrustProxy; malformed pattern panics |
| Mount sub-app | `app.Use("/p", subApp)` -> `mount` | `gofiber_fiber/mount.go:180` | | self-mount panics (182); sub-app routes are flattened into the parent at startup (`processSubAppsRoutes`, `gofiber_fiber/mount.go:801`); sub-app ErrorHandler and Views are honoured by path prefix (`App.ErrorHandler`, `gofiber_fiber/app.go:1761`); `MountPath()` (`gofiber_fiber/mount.go:724`); `OnMount` hook |
| Naming | `App.Name`, `Group.Name` | `gofiber_fiber/app.go:1061`, `gofiber_fiber/group.go:22` | | names the latest registration (all its methods, plus its auto HEAD); group name is prefixed; duplicate names are not refused (`GetRoute` returns the first) |
| Lookup / reverse URL | `App.GetRoute(name)`, `Route.URL(Map)`, `Ctx.GetRouteURL(name, Map)` | `gofiber_fiber/app.go:1099`, `gofiber_fiber/router.go:294`, `gofiber_fiber/res.go:1088` | | unknown name returns zero `Route` / `ErrNotFound`; values are path-escaped; `ErrRouteNotRepresentable` for a path starting "//" (`gofiber_fiber/error.go:15-31`) |
| Listing | `App.GetRoutes(filterUse...)`, `App.Stack()`, `App.HandlersCount()` | `gofiber_fiber/app.go:1112`, `:1423`, `:1428` | | `Stack()` returns the live internal slice |
| Route introspection on Ctx | `Route()`, `Endpoint()`, `FullPath()`, `RouteName()`, `Matched()`, `IsMiddleware()`, `IsFinal()`, `OverrideParam()`, `RestartRouting()` | `gofiber_fiber/ctx.go:483-660`, `gofiber_fiber/ctx.go:394` | | `RestartRouting` re-runs routing after a path change |
| Runtime route removal | `RemoveRoute`, `RemoveRouteByName`, `RemoveRouteFunc`, `RebuildTree` | `gofiber_fiber/router.go:1180`, `:1198`, `:1207`, `:1673` | | caller must call RebuildTree; docs call it not thread safe for serving |
| 404 / 405 | `methodNotAllowed`, `ErrNotFound`, `ErrMethodNotAllowed` | `gofiber_fiber/router_skip.go:346`, `gofiber_fiber/router.go:768`, `:944` | | 405 when the path matches under another method, with `Allow` built from the matching methods; both go through ErrorHandler |
| Early 404/405 | `SkipUnmatchedRoutes`, `resolveSkip` | `gofiber_fiber/app.go:246`, `gofiber_fiber/router_skip.go:192`, used at `gofiber_fiber/router.go:976` | off | middleware never runs for unmatched requests (no logs, no rate limiting); preflight exempt |
| Unknown method | `defaultRequestHandler` | `gofiber_fiber/router.go:957` | | method not in `RequestMethods` answers 501 directly, without ErrorHandler |
| Auto HEAD | `ensureAutoHeadRoutesLocked` | `gofiber_fiber/router.go:1543` | on (`DisableHeadAutoRegister`) | HEAD route generated for each GET at startup; explicit Head overrides; per mounted app opt-out |
| Auto OPTIONS | not found | grep `OPTIONS` in `router*.go app.go` found no automatic answer | | an OPTIONS with no route is a 405 with Allow (or handled by cors middleware) |
| Trailing slash / case | `StrictRouting`, `CaseSensitive` | `gofiber_fiber/app.go:221`, `:228` | both false | no redirect: both spellings serve the same handler |

## 2. Context / handler model

| Feature | Symbol | file:line | Options and defaults | Behaviour notes |
|---|---|---|---|---|
| Handler type | `Handler = func(Ctx) error` | `gofiber_fiber/app.go:43` | | returned error goes to ErrorHandler |
| Ctx interface | `Ctx` (159 methods, generated by ifacemaker from DefaultCtx+DefaultReq+DefaultRes) | `gofiber_fiber/ctx_interface_gen.go:19` | | very wide interface; also `Req` and `Res` views via `c.Req()` / `c.Res()` (`gofiber_fiber/ctx.go:448`, `:454`) |
| Context struct | `DefaultCtx` | `gofiber_fiber/ctx.go:58` | holds `values [30]string` param array inline | |
| Pooling | `App.pool sync.Pool` | `gofiber_fiber/app.go:798`, acquire `App.AcquireCtx` `gofiber_fiber/ctx_interface.go:72`, release `App.ReleaseCtx` `gofiber_fiber/ctx_interface.go:130` | | THE POOLED Ctx IS WHAT USER CODE RECEIVES. After the handler returns it is reset (`release`, `gofiber_fiber/ctx.go:953`) and handed to the next request; keeping it, or a string or []byte from it, past the handler is a use-after-reuse. Exported `App.AcquireCtx` / `App.ReleaseCtx` let user code drive the pool |
| Zero-copy strings | `app.toString = utils.UnsafeString` | `gofiber_fiber/app.go:791` | `Immutable` false | `Params`, `Query`, `Get`, `Cookies`, `Path`, `Body()` etc. alias fasthttp's buffers; comments say "only valid within the handler" (`gofiber_fiber/req.go:1412-1416`). `Immutable: true` copies (`toStringImmutable`, `gofiber_fiber/helpers.go:1106`); `App.GetString` / `App.GetBytes` detach on demand, skipping rodata (`gofiber_fiber/app.go:923`, `:935`) |
| Abandon / reclaim | `Abandon`, `IsAbandoned`, `ForceRelease`, `ScheduleReclaim` | `gofiber_fiber/ctx.go:1010`, `:1015`, `:1025`, `:1062` | | an abandoned ctx is not pooled (used by timeout middleware); `ScheduleReclaim` returns it once both handler and request finish |
| Custom context type | `NewWithCustomCtx(fn, cfg...)`, `CustomCtx` | `gofiber_fiber/app.go:915`, `gofiber_fiber/ctx_interface.go:13` | | user type embeds DefaultCtx; separate request handler path (`customRequestHandler`, `gofiber_fiber/router.go:999`) |
| Next | `Ctx.Next()` | `gofiber_fiber/ctx.go:372` | | runs next handler of the route, then continues matching later routes; past the last match returns ErrNotFound / 405 |
| Locals | `Locals(key, value...)`, `SetLocal`, generic `Locals[V]` | `gofiber_fiber/req.go:1198`, `:1225`, `:1247` | | stored as fasthttp user values; removed after the request and `Close()` called on any `io.Closer` value; generic getter returns zero value on type mismatch |
| context.Context | `Context()`, `SetContext()` | `gofiber_fiber/ctx.go:230`, `:243` | | `Context()` returns `context.Background()` unless set: it is NOT cancelled when the client disconnects or the server shuts down |
| Ctx as context.Context | `Deadline`, `Done`, `Err`, `Value` | `gofiber_fiber/ctx.go:258-275`, `:823` | | Ctx satisfies context.Context but can never be cancelled (`Done()` returns nil); `Value` reads Locals |
| Locals bridged to context | `StoreInContext`, `ValueFromContext[T]` | `gofiber_fiber/helpers.go:80`, `:72` | `PassLocalsToContext` false | |
| Request identity | `ID()`, `StartTime()`, `Elapsed()`, `String()` | `gofiber_fiber/ctx.go:736`, `:742`, `:748`, `:783` | | `ID` is fasthttp's per-connection counter, not unique across processes |
| Request ID read | `RequestID()` | `gofiber_fiber/ctx.go:439` | | reads `X-Request-ID` from the response, else the request header (no generation in core) |
| Connection | `LocalAddr`, `RemoteAddr`, `Hijack`, `Hijacked`, `ClientHelloInfo` | `gofiber_fiber/ctx.go:755`, `:762`, `:769`, `:776`, `:363` | | `ClientHelloInfo` recorded per connection by `TLSHandler` (`gofiber_fiber/ctx.go:97`) |
| Raw engine access | `RequestCtx()`, `Request()`, `Response()`, `URI()` | `gofiber_fiber/ctx.go:224`, `:279`, `:290`, `gofiber_fiber/req.go:1375` | | fasthttp types reach user code |
| Method / path override | `Method(override...)`, `Path(override...)` | `gofiber_fiber/req.go:1266`, `:1383` | | invalid override method ignored |

### Request accessors (DefaultReq, promoted onto Ctx)

All return strings that alias fasthttp buffers unless `Immutable` (section 2, zero-copy row).

| Feature | Symbol | file:line | Notes |
|---|---|---|---|
| Header read | `Get(key, def...)`, `GetAll(key)`, `GetHeaders()`, `GetReqHeaders()`, `HasHeader(key)`, `HasHeaderValue(key, value)` | `gofiber_fiber/req.go:707`, `:726`, `:781`, `gofiber_fiber/ctx.go:343`, `gofiber_fiber/req.go:349`, `:361` | `Ctx.GetHeaders()` (`gofiber_fiber/ctx.go:336`) is the request's, as `Get` is; `GetAll` joins repeated field lines |
| Response header read | `GetRespHeader(key, def...)`, `GetRespHeaders()` | `gofiber_fiber/ctx.go:351`, `:358` | |
| Content type | `ContentType()`, `MediaType()`, `Charset()`, `Is(ext)`, `IsJSON()`, `IsForm()`, `IsMultipart()` | `gofiber_fiber/req.go:380`, `:385`, `:390`, `:1059`, `:419`, `:424`, `:429` | |
| Body presence / size | `ContentLength()`, `HasBody()` | `gofiber_fiber/req.go:255`, `:1070` | ContentLength -1 chunked, -2 identity (bodyless GET) |
| Common headers | `UserAgent()`, `Referer()`, `Origin()`, `AcceptEncoding()`, `AcceptLanguage()`, `XHR()` | `gofiber_fiber/req.go:296`, `:306`, `:318`, `:342`, `:334`, `:1185` | |
| Query | `Query(key, def...)`, `Queries()` | `gofiber_fiber/req.go:1558`, `:1583` | `Queries` keeps the last value of a repeated key |
| Cookies | `Cookies(key, def...)`, `CookieNames()`, `AllCookies()` | `gofiber_fiber/req.go:458`, `:465`, `:476` | |
| Form | `FormValue(key, def...)` | `gofiber_fiber/req.go:521` | |
| Params | `Params(key, def...)` | `gofiber_fiber/req.go:1417` | case-insensitive key unless CaseSensitive |

## 3. Request binding and validation

Entry: `c.Bind()` returns a pooled `*Bind` (`bindPool`, `gofiber_fiber/bind.go:30`; released with the ctx, `gofiber_fiber/ctx.go:953`).

| Feature | Symbol | file:line | Options and defaults | Behaviour notes |
|---|---|---|---|---|
| Error mode | `WithoutAutoHandling` (default), `WithAutoHandling` | `gofiber_fiber/bind.go:133`, `:142`; default `shouldSkipErrHandling: true` at `gofiber_fiber/bind.go:30-35` | manual by default | manual: returns `*BindError{Err, Source, Field}` (`gofiber_fiber/bind.go:60`); auto: sets 400 and returns `*Error` "Bad request: "+err.Error() (`returnErr`, `gofiber_fiber/bind.go:158`). The handler must still return the error |
| Validation | `Config.StructValidator`, `StructValidator{Validate(any) error}`, `SkipValidation(bool)` | `gofiber_fiber/app.go:566`, `gofiber_fiber/bind.go:26`, `:151`, `validateStruct` `:191` | nil | no validator = no validation, silently; runs only for struct destinations; validator error is returned as-is (not 400 unless auto handling) |
| Path params | `Bind().URI(out)` | `gofiber_fiber/bind.go:364`, `gofiber_fiber/binder/uri.go:12` | tag `uri` | |
| Query | `Bind().Query(out)` | `gofiber_fiber/bind.go:284`, `gofiber_fiber/binder/query.go:19` | tag `query` | struct, `map[string]string`, `map[string][]string` |
| Header | `Bind().Header(out)` | `gofiber_fiber/bind.go:238`, `gofiber_fiber/binder/header.go:20` | tag `header` | |
| Response header | `Bind().RespHeader(out)` | `gofiber_fiber/bind.go:253` | tag `respHeader` | binds the response being built |
| Cookie | `Bind().Cookie(out)` | `gofiber_fiber/bind.go:269`, `gofiber_fiber/binder/cookie.go:19` | tag `cookie` | exact names (`ExactNames`, `gofiber_fiber/binder/mapping.go:112`) |
| Form | `Bind().Form(out)` | `gofiber_fiber/bind.go:345`, `gofiber_fiber/binder/form.go:48` | tag `form` | urlencoded and multipart; `*multipart.FileHeader` / `[]*multipart.FileHeader` fields (`gofiber_fiber/binder/fileheader.go`); a Content-Encoded form is refused (`ErrFormContentEncoding`, `gofiber_fiber/binder/binder.go:26`) |
| JSON | `Bind().JSON(out)` | `gofiber_fiber/bind.go:299` | `Config.JSONDecoder` = encoding/json | unknown fields accepted (std json); body already capped by BodyLimit |
| XML | `Bind().XML(out)` | `gofiber_fiber/bind.go:328` | encoding/xml | |
| CBOR | `Bind().CBOR(out)` | `gofiber_fiber/bind.go:314` | unimplemented by default: `ErrUnimplementedCBOR` (`gofiber_fiber/binder/cbor.go:31`) | |
| MsgPack | `Bind().MsgPack(out)` | `gofiber_fiber/bind.go:378` | unimplemented by default: `ErrMsgPackNotConfigured` (`gofiber_fiber/binder/msgpack.go:9`) | |
| Body by Content-Type | `Bind().Body(out)` | `gofiber_fiber/bind.go:399` | | custom binders by MIME first, then JSON / MsgPack / XML / CBOR / form; any other type returns `ErrUnprocessableEntity` (422) |
| All sources | `Bind().All(out)` | `gofiber_fiber/bind.go:516` | precedence URI > Body > Query > Header > Cookie; `binding_source:"..."` tag on any field reorders (`getBindingPrecedence`, `gofiber_fiber/bind.go:448`) | binds each source into a fresh struct and copies only fields still zero (`mergeStruct`, `gofiber_fiber/bind.go:588`): a zero value from a higher source cannot be told from "absent"; validation once at the end; a bad `binding_source` tag is a run-time 500, not a startup error |
| Custom binders | `RegisterCustomBinder`, `CustomBinder{Name, MIMETypes, Parse}`, `Bind().Custom(name, out)` | `gofiber_fiber/app.go:988`, `gofiber_fiber/bind.go:19`, `:222` | | unknown name returns `ErrCustomBinderNotFound` |
| Tag names | `bindingURI/Form/Query/Header/RespHeader/Cookie` | `gofiber_fiber/binder/binder.go:9-14` | | one tag per source; `ParserConfig.SetAliasTag` is ignored (`gofiber_fiber/binder/mapping.go:24-26`) |
| `default:` and `required` tag options | in `github.com/gofiber/schema` v1.11.1 (external) | documented at `gofiber_fiber/docs/api/bind.md:1288` (`query:"name,default:john"`) and `:1334` (`query:"term,required"`) | | not implemented in this repo's code; `grep -n -i 'default\|required' binder/mapping.go` finds only switch defaults |
| Global decoder options | `binder.SetParserDecoder(ParserConfig)`, `ParserType{CustomType, Converter, ConverterE}` | `gofiber_fiber/binder/mapping.go:97`, `:34` | init: `IgnoreUnknownKeys: true, ZeroEmpty: true` (`gofiber_fiber/binder/mapping.go:370-373`) | process-global, not per app |
| Nested keys | bracket / dot notation, maps | `gofiber_fiber/binder/mapping.go` | `maxKeySegments = 64` (`:398`), `maxSliceIndex = 1000` (`:231`), `maxNestedBytes = 8 MiB` (`:228`), `maxDecoderKeyBytes = 4 MiB` (`:144`), `maxSplitKeyBytes = 1 KiB` (`:1148`) | `ErrKeyTooDeep`, `ErrTooManyElements`, `ErrUnmatchedBrackets` (`gofiber_fiber/binder/binder.go:19-26`) |
| Comma splitting | `EnableSplittingOnParsers` | `gofiber_fiber/app.go:578` | false | |
| Error types re-exported | `ConversionError`, `UnknownKeyError`, `EmptyFieldError`, `MultiError` (schema), json `SyntaxError`, `UnmarshalTypeError`, etc. | `gofiber_fiber/error.go:65-99` | | |
| Typed accessors | `Params[V]`, `Query[V]`, `GetReqHeader[V]`, `Convert[T]`, `GenericType` | `gofiber_fiber/req.go:1456`, `:1615`, `:715`, `gofiber_fiber/helpers.go:1222`, `:1358` | | parse failure returns the default or the zero value, silently (no error) |
| Extractors | `extractors.FromAuthHeader/FromCookie/FromParam/FromForm/FromHeader/FromQuery/FromCustom/Chain`, `Resolve`, `Result`, `Extractor.Walk/Contains`, `Source*` | `gofiber_fiber/extractors/extractors.go:444`, `:513`, `:554`, `:613`, `:653`, `:704`, `:768`, `:829`, `:126`, `:90`, `:332`, `:385`, `:45-67` | | shared by auth middleware; `ErrNotFound`, `ErrChainCycle` (`:71`, `:74`) |
| YAML, TOML, protobuf binding | not found | `grep -rn -i "yaml\|toml\|protobuf" binder/ bind.go` (only a README example of a custom toml binder, `gofiber_fiber/binder/README.md:133`) | | |

## 4. Responses and rendering

The response is written through the pooled Ctx (`c.Status(...).JSON(...)`), not returned. Writers set the body and return nil; nothing stops a handler writing twice (the last body wins).

| Feature | Symbol | file:line | Options and defaults | Behaviour notes |
|---|---|---|---|---|
| Status | `Status(code) Ctx`, `StatusCode()`, `SendStatus(code)`, `NoContent()` | `gofiber_fiber/res.go:1633`, `:1641`, `:1550`, `:1542` | | status outside 100-999 is logged and replaced by 500 (`validStatus`, `gofiber_fiber/helpers.go:1175`); `SendStatus` writes the status text as body if no body yet; 1xx/204/205/304 bodies and Content-Length dropped |
| Headers | `Set`, `Add`, `Append`, `Del`, `Get`, `GetHeaders`, `Vary`, `Links`, `Location`, `Type(ext, charset...)` | `gofiber_fiber/res.go:1602`, `:311`, `:198`, `:731`, `:744`, `:751`, `:1704`, `:1021`, `:1052`, `:1660` | | `Type` maps an extension to a MIME type |
| Raw body | `Send([]byte)`, `SendString`, `Write`, `Writef`, `WriteString`, `Body()`, `ResetBody()`, `Written()` | `gofiber_fiber/res.go:1255`, `:1576`, `:1733`, `:1739`, `:1745`, `:1230`, `:1241`, `:1248` | | Ctx implements io.Writer (`gofiber_fiber/ctx.go:38`) |
| JSON | `JSON(data, ctype...)` | `gofiber_fiber/res.go:770` | `Config.JSONEncoder`; `application/json; charset=utf-8` | encoder error returned to the handler |
| JSONP | `JSONP(data, callback...)` | `gofiber_fiber/res.go:835` | callback default "callback" (`:864`) | callback sanitized (`sanitizeJSONPCallback`, `:878`), nosniff |
| XML / CBOR / MsgPack | `XML`, `CBOR`, `MsgPack` | `gofiber_fiber/res.go:1006`, `:810`, `:790` | CBOR and MsgPack return an error until encoders are configured | |
| Content negotiation | `Format(...ResFmt)` | `gofiber_fiber/res.go:595`, `ResFmt` `:175` | "default" pseudo media type | adds `Vary: Accept`; no Accept -> first non-default handler; no match and no default -> 406 |
| Auto format | `AutoFormat(body)` | `gofiber_fiber/res.go:668` | | html (escaped, wrapped in `<p>`), json, txt, xml, msgpack, cbor; falls back to text/plain |
| Request-side negotiation | `Accepts`, `AcceptsCharsets`, `AcceptsEncodings`, `AcceptsLanguages`, `AcceptsLanguagesExtended`, `AcceptsJSON/HTML/XML/EventStream` | `gofiber_fiber/req.go:70-449` | | q-values and specificity (`getOffer`, `gofiber_fiber/helpers.go:674`) |
| Templates | `Render(name, bind, layouts...)`, `ViewBind(Map)`, `Views{Load, Render}` interface, `App.Render(w, ...)`, `App.ReloadViews()` | `gofiber_fiber/res.go:1096`, `:1073`, `gofiber_fiber/ctx.go:195`, `gofiber_fiber/app.go:1032`, `:994` | `Views` nil, `ViewsLayout` "", `PassLocalsToViews` false | with no engine configured, `Render` reads the file `name` from disk and parses it with html/template on every call (no cache) (`gofiber_fiber/res.go:1198-1202`); mounted app's engine chosen by path prefix; engines guarded by a per-engine RWMutex |
| Files | `SendFile(file, SendFile{...})` | `gofiber_fiber/res.go:1312`, config `:34` | FS nil (OS), Compress false, ByteRange false, Download false, CacheDuration 10s, MaxAge 0 | wraps `fasthttp.FS`; handlers cached per config (max 64, `maxSendFileHandlers`, `:1294`); a control byte in the name is a 404 |
| Download / attachment | `Download(file, name...)`, `Attachment(name...)` | `gofiber_fiber/res.go:565`, `:316` | | adds RFC 5987 `filename*` for non-ASCII |
| Streaming | `SendStream(io.Reader, size...)`, `SendStreamWriter(func(*bufio.Writer))` | `gofiber_fiber/res.go:1583`, `:1594` | | body written after the handler returns; the stream writer runs on fasthttp's goroutine (the SSE building block) |
| Early hints | `SendEarlyHints(hints []string)` | `gofiber_fiber/res.go:1271` | | 103 with Link headers (slice, not variadic) |
| Cookies out | `Cookie(*Cookie)`, `ClearCookie(names...)`, `GetCookie(name)`, `GetCookies()` | `gofiber_fiber/res.go:375`, `:330`, `:464`, `:492`; `Cookie` struct `:160` | fields Name, Value, Path, Domain, Expires, MaxAge, Secure, HTTPOnly, SameSite, Partitioned, SessionOnly; Path "/" when empty | SameSite=None and Partitioned force Secure; an INVALID cookie (bad name, CR/LF, ...) is silently dropped (`hc.Valid()` error -> return, `gofiber_fiber/res.go:417`); `SameSite` is a string |
| Connection control | `Drop()`, `End()` | `gofiber_fiber/res.go:1753`, `:1764` | | Drop closes without a response; End flushes and closes |
| Redirect | `c.Redirect()` returns pooled `*Redirect`: `To`, `Route(name, RedirectConfig{Params, Queries})`, `Back(fallback...)`, `Status(code)` | `gofiber_fiber/redirect.go:344`, `:355`, `:421`, `:162` | 303 See Other (`gofiber_fiber/redirect.go:28`, `:133`) | `To` does not validate the target (open redirect if fed user input); `Back` accepts only a same-origin Referer after WHATWG-style normalization, else the fallback, else 500 `ErrRedirectBackNoFallback` (`gofiber_fiber/error.go:34`) |
| Flash messages | `With(key, value, level...)`, `WithInput()`, `Messages()`, `Message(key)`, `OldInputs()`, `OldInput(key)` | `gofiber_fiber/redirect.go:174`, `:205`, `:235`, `:267`, `:301`, `:328` | cookie `fiber_flash` (`:47`); on unless `DisableFlashMessages` | payload is MessagePack, hex-encoded, NOT signed or encrypted (`processFlashMessages`, `gofiber_fiber/redirect.go:533`), HTTPOnly, Secure only if the request was TLS, session-only; `WithInput` copies the whole form or query (passwords included) into it; every request's headers are scanned for the cookie, which is cleared on read (`gofiber_fiber/redirect.go:499`, called from `gofiber_fiber/router.go:970`) |
| Conditional requests | `Fresh()`, `Stale()`, `IfNoneMatch()`, `IfModifiedSince()` | `gofiber_fiber/req.go:576`, `:1843`, `:684`, `:695` | | helpers only; no ETag is generated by the core |
| Range parsing | `Range(size)` | `gofiber_fiber/req.go:1625` | `MaxRanges` 16 | `ErrRangeMalformed` 400, `ErrRangeTooLarge` 416, `ErrRangeUnsupported`, `ErrRangeUnsatisfiable` (`gofiber_fiber/error.go:42-52`) |

## 5. Error handling

| Feature | Symbol | file:line | Options and defaults | Behaviour notes |
|---|---|---|---|---|
| Error type | `Error{Code, Message}`, `NewError(code, msg...)`, `NewErrorf(code, args...)`, `Ctx.Error(status, msg...)` | `gofiber_fiber/app.go:70`, `:1358`, `:1373`, `gofiber_fiber/ctx.go:720` | message defaults to status text | 40 prebuilt `Err*` status values (`ErrBadRequest` `gofiber_fiber/constants.go:124` ... `ErrUnprocessableEntity` `:144`) |
| Central handler | `Config.ErrorHandler`, `DefaultErrorHandler` | `gofiber_fiber/app.go:384`, `:704` | DefaultErrorHandler | text/plain; code from `*Error` (also wrapped, via errors.As), else 500. For ANY non-`*Error` error the response body is `err.Error()`, so an internal error's text (SQL, file paths) is sent to the client by default |
| Error handler failure | `defaultRequestHandler` | `gofiber_fiber/router.go:993` | | if the ErrorHandler itself returns an error, a bare 500 is sent |
| Sub-app handlers | `App.ErrorHandler(ctx, err)` | `gofiber_fiber/app.go:1761` | | deepest mounted prefix (or domain mount) with its own ErrorHandler wins |
| Protocol errors | `serverErrorHandler`, `answerRefusedRequest` | `gofiber_fiber/app.go:1840`, `:1927`; mapping `:1947-1974` | | fasthttp read errors mapped: small buffer -> 431, body too large -> 413, GETOnly -> 405 + Allow, bad method token -> 400, unknown transfer coding -> 501, timeouts -> 408, other net errors -> 502, else 400 with the parser's message. The app's `Use` middleware chain is REPLAYED for such a refused request (route handlers skipped, body dropped, `errorreplay.Mark`, `:1993`), then the ErrorHandler runs |
| Request framing | `hookHeaderReceived` | `gofiber_fiber/app.go:2102` | always on | a request with both Content-Length and Transfer-Encoding gets `Connection: close` (smuggling guard); >`fieldname.MaxTrailers` trailer names -> 431 (`gofiber_fiber/router.go:963`) |
| Body decode errors | `Req.Body()` | `gofiber_fiber/req.go:189`, error path `:226-239` | | an unknown Content-Encoding sends 415, `compress` 501, oversize 413, and `Body()` RETURNS THE ERROR TEXT AS THE BODY BYTES (`return []byte(err.Error())`, `:239`; same in `getBody`, `:1914`): a handler that ignores it parses the error message |
| Panics | none in core | `grep -rn 'recover()'` outside `middleware/` finds only `gofiber_fiber/shared_state.go:358`, `:388` (codec panics) and `gofiber_fiber/client/core.go:109` | | the request path (`gofiber_fiber/router.go:947-997`) has no recover, and fasthttp's server does not recover either (checked fasthttp@v1.78.0 in the module cache, its only non-test recovers are in `http.go:2681` for a body stream writer and `fasthttpadaptor`): a handler panic crashes the process unless `middleware/recover` is installed |
| Bind errors | `BindError`, `Bind.WithAutoHandling` | `gofiber_fiber/bind.go:60`, `:142` | | see section 3 |

## 6. Middleware

Out of scope for this file (the `middleware/` folder has its own inventory). Core primitives that middleware is built on:

| Feature | Symbol | file:line | Notes |
|---|---|---|---|
| Registration | `Use`, `Group(prefix, handlers...)`, `Router` interface | `gofiber_fiber/app.go:1150`, `:1281`, `gofiber_fiber/router.go:57` | prefix-matched, ordered with routes |
| Chain | `Ctx.Next()`, `RestartRouting()` | `gofiber_fiber/ctx.go:372`, `:394` | middleware calls Next; returning without Next ends the chain |
| Native handlers as middleware | net/http and fasthttp handler shapes | `gofiber_fiber/adapter.go:19` | a net/http handler used with `Use` runs on the routed path |
| Refused-request replay | `answerRefusedRequest` | `gofiber_fiber/app.go:1927` | `Use` middleware also runs for protocol-level refusals (413, 431, ...) so loggers and CORS see them |
| Context abandonment | `Abandon` / `ScheduleReclaim` | `gofiber_fiber/ctx.go:1010`, `:1062` | the hook the timeout middleware uses |

## Note on "not in core" sections

Sections 7, 10, 13, 15, 17, 18, 19 and 20 were checked with one batch, run from the repo root:

```
for p in 'jwt|paseto|oauth|casbin' 'csrf' 'ratelimit|rate limit|circuit|loadshed' 'websocket|Upgrade' \
         'prometheus|metric|opentelemetry|tracing|pprof|expvar' 'cron|schedule|queue|pubsub|broker' \
         'openapi|swagger' 'os.Getenv|i18n|locale' 'session'; do
  grep -rlni --include='*.go' --exclude='*_test.go' --exclude-dir=middleware --exclude-dir=internal --exclude-dir=docs -E "$p" .
done
```

Every hit was read and is incidental: comments, `IsWebSocket`, `ScheduleReclaim`, the TERM/NO_COLOR color check, the word "metric" in router comments, session/csrf named in comments about context values. Plus `grep -rn -i 'http2|h2c|http3|quic|proxy protocol'` (only comments and the word "quick") and `grep -rn 'recover()'` (section 5). Where a section below says `grep ...`, it is this batch.

## 7. Auth

Not in core. Command: `grep -rlni --include='*.go' --exclude='*_test.go' --exclude-dir=middleware --exclude-dir=internal -E 'jwt|paseto|oauth|casbin' .` matches only a comment mentioning a "JWT-sized credential" (`gofiber_fiber/extractors/extractors.go:940`). Core primitives that exist:

| Feature | Symbol | file:line | Notes |
|---|---|---|---|
| Authorization header split | `Authorization() (scheme, credentials)` | `gofiber_fiber/req.go:743` | |
| Bearer token | `Bearer()` | `gofiber_fiber/req.go:767` | token of a `Bearer` scheme, "" otherwise |
| Value extraction | `extractors.FromAuthHeader(scheme)` and the rest | `gofiber_fiber/extractors/extractors.go:444` | used by basicauth / keyauth / csrf / session middleware |

## 8. Sessions and cookies

Sessions are middleware (out of scope). Core:

| Feature | Symbol | file:line | Notes |
|---|---|---|---|
| Read cookies | `Cookies(key, def...)`, `CookieNames()`, `AllCookies()` | `gofiber_fiber/req.go:458`, `:465`, `:476` | zero-copy strings unless Immutable |
| Write cookies | `Cookie(*Cookie)`, `ClearCookie`, `GetCookie`, `GetCookies` | `gofiber_fiber/res.go:375`, `:330`, `:464`, `:492` | no signing or encryption in core; invalid cookie dropped silently (see section 4) |
| SameSite constants | `CookieSameSiteDisabled/Lax/Strict/None` | `gofiber_fiber/constants.go:322-325` | |
| Flash | `fiber_flash` cookie | `gofiber_fiber/redirect.go:47` | unsigned (section 4) |

## 9. Security

| Feature | Symbol | file:line | Options and defaults | Behaviour notes |
|---|---|---|---|---|
| Proxy trust | `TrustProxy`, `TrustProxyConfig`, `IsProxyTrusted()` | `gofiber_fiber/app.go:537`, `:542`, `gofiber_fiber/req.go:1850` | off | when off, Scheme/Host/IP ignore X-Forwarded-*; unix socket trusted only with `UnixSocket` |
| Client IP | `IP()`, `IPs()`, `ProxyHeader`, `EnableIPValidation` | `gofiber_fiber/req.go:875`, `:1053`, `gofiber_fiber/app.go:370`, `:555` | ProxyHeader "", validation off | with a trusted proxy and no validation, `IP()` returns the raw header value (whole chain); with validation the chain is walked right to left skipping trusted proxies |
| Scheme / host | `Scheme()`, `Protocol()`, `Secure()`, `Host()`, `Hostname()`, `Port()`, `BaseURL()`, `FullURL()`, `OriginalURL()`, `Subdomains()` | `gofiber_fiber/req.go:1466`, `:1549`, `:1176`, `:819`, `:834`, `:841`, `:118`, `:267`, `:1368`, `:1786` | | forwarded scheme read from X-Forwarded-Proto / -Protocol / -Ssl / X-Url-Scheme only when trusted |
| Local / unix checks | `IsFromLocal()`, `IsFromUnixSocket()` | `gofiber_fiber/req.go:1898`, `:1906` | | |
| Body limit | `BodyLimit` | `gofiber_fiber/app.go:286` | 4 MiB | 413; also bounds decompression output of `Body()` (`decodeContentCoding`, `gofiber_fiber/req.go:164`) and `SaveFileToStorage` (`gofiber_fiber/ctx.go:676`) |
| Header size | `ReadBufferSize` | `gofiber_fiber/app.go:347` | 8 KiB | 431 |
| Timeouts / slowloris | `ReadTimeout`, `WriteTimeout`, `IdleTimeout` | `gofiber_fiber/app.go:327`, `:333`, `:339` | ALL UNLIMITED by default | no read deadline means a slow client holds a connection indefinitely; Shutdown docs warn keep-alive connections are not closed unless ReadTimeout is set (`gofiber_fiber/app.go:1445`) |
| Connections | `Concurrency` | `gofiber_fiber/app.go:297` | 262144 | per-IP limits (fasthttp `MaxConnsPerIP`) not exposed in Config, only via `App.Server()` (`gofiber_fiber/app.go:1504`) |
| Method allowlist | `RequestMethods`, `GETOnly` | `gofiber_fiber/app.go:571`, `:379` | 10 methods; GETOnly off | unknown method 501 |
| Request smuggling | `hookHeaderReceived` | `gofiber_fiber/app.go:2102` | on | CL+TE -> connection closed after the request |
| Trailers | `dropTrailers` | `gofiber_fiber/router.go:1049` | on | received trailers dropped before handlers; too many -> 431 |
| Content-Encoding bombs | `tryDecodeBodyInOrder` | `gofiber_fiber/req.go:130` | at most `mediatype.MaxContentCodings` codings (`gofiber_fiber/req.go:32`), each bounded by BodyLimit | |
| Redirect safety | `Redirect().Back` | `gofiber_fiber/redirect.go:421` | | same-origin Referer check (open-redirect guard); `To` unchecked |
| JSONP | `sanitizeJSONPCallback` | `gofiber_fiber/res.go:878` | | |
| CSRF, CORS, security headers, host authorization | not in core | middleware (`middleware/csrf`, `cors`, `helmet`, `hostauthorization`) | | `IsPreflight()` helper in core (`gofiber_fiber/req.go:1165`) |
| TLS minimum | `ListenConfig.TLSMinVersion` | `gofiber_fiber/listen.go:165` | TLS 1.2 | only 1.2 or 1.3 accepted, else panic (`validateTLSMinVersion`, `gofiber_fiber/listen.go:226`) |

## 10. Rate limiting, idempotency, circuit breaking, load shedding

Not in core (all middleware or contrib). `grep ... -E 'ratelimit|rate limit|circuit|loadshed'` outside `middleware/` matches only comments (`gofiber_fiber/app.go:238`). Core helpers: `IsMethodSafe`, `IsMethodIdempotent` (`gofiber_fiber/helpers.go:1193`, `:1208`), `Ctx.IsSafe()`, `Ctx.IsIdempotent()` (`gofiber_fiber/req.go:1333`, `:1340`). The client has retry with exponential backoff (section 20).

## 11. Compression and caching

| Feature | Symbol | file:line | Options and defaults | Behaviour notes |
|---|---|---|---|---|
| Request decompression | `Req.Body()` | `gofiber_fiber/req.go:189`, codings `:164-187` | always on | gzip / x-gzip, br, deflate, zstd, identity; `compress` -> 501; unknown -> 415; stacked codings undone in reverse, each capped at BodyLimit; `BodyRaw()` (`:125`) skips it. Form binder refuses an encoded form (`ErrFormContentEncoding`) |
| Pre-compressed static files | `SendFile{Compress: true}`, `CompressedFileSuffixes` | `gofiber_fiber/res.go:47`, `gofiber_fiber/app.go:362` | Compress false | fasthttp.FS writes and caches compressed siblings (gzip, br, zstd) next to the file |
| Response compression | not in core | `middleware/compress` | | |
| Response cache / ETag generation | not in core | `middleware/cache`, `middleware/etag` | | `Fresh()` / `Stale()` evaluate If-None-Match / If-Modified-Since against the response's ETag / Last-Modified (`gofiber_fiber/req.go:576`), `internal/etag` parses entity tags |
| Encoding negotiation | `AcceptsEncodings` | `gofiber_fiber/req.go:86` | | |

## 12. Static files, uploads, ranges

| Feature | Symbol | file:line | Options and defaults | Behaviour notes |
|---|---|---|---|---|
| Send one file | `SendFile` | `gofiber_fiber/res.go:1312` | see section 4 | `fs.FS` supported; byte ranges only when `ByteRange: true`; multi-range requests get the whole file |
| Directory serving | not in core | `middleware/static` | | |
| Multipart | `FormFile(key)`, `FormValue(key, def...)`, `MultipartForm()` | `gofiber_fiber/req.go:501`, `:521`, `:1351` | pre-parsed unless `DisablePreParseMultipartForm` or `StreamRequestBody` | whole body within BodyLimit; fasthttp parses |
| Save upload | `SaveFile(fh, path)`, `SaveFileToStorage(fh, key, Storage)` | `gofiber_fiber/ctx.go:668`, `:676` | | `SaveFile` writes to the given path as-is (no sanitizing of `fh.Filename` because the caller supplies the path); `SaveFileToStorage` reads at most BodyLimit into memory then `Storage.SetWithContext` |
| Range header | `Range(size)` | `gofiber_fiber/req.go:1625` | MaxRanges 16 | parser for handlers; serving ranges is fasthttp.FS's |
| Streaming request body | `StreamRequestBody`, `BodyStream()` | `gofiber_fiber/app.go:434`, `gofiber_fiber/req.go:248` | off | |

## 13. Realtime

Not in core: WebSocket is `gofiber/contrib/websocket`, SSE is `middleware/sse`. Core primitives: `IsWebSocket()` (`gofiber_fiber/req.go:1131`), `Hijack()` (`gofiber_fiber/ctx.go:769`), `SendStreamWriter` (`gofiber_fiber/res.go:1594`), `AcceptsEventStream()` (`gofiber_fiber/req.go:449`). The TLSHandler forgets a connection on `StateHijacked` (`hookConnState`, app.go) so upgraded connections do not leak records.

## 14. Server and lifecycle

| Feature | Symbol | file:line | Options and defaults | Behaviour notes |
|---|---|---|---|---|
| Engine | fasthttp `Server` built in `init` | `gofiber_fiber/app.go:1711` (`app.server = &fasthttp.Server{...}`) | fasthttp logger disabled (`disableLogger`) | HTTP/1.1 only; no HTTP/2, h2c or HTTP/3 anywhere in the core (grep `http2|h2c|http3|quic` hits only comments and the word "quick") |
| Listen | `App.Listen(addr, ListenConfig...)` | `gofiber_fiber/listen.go:238` | network `tcp4` (IPv4 only by default), TLS 1.2 min | half a cert pair -> `ErrCertFileAndKeyRequired` (`gofiber_fiber/listen.go:49`); AutoCert with cert files -> `ErrAutoCertWithCertFile`; OnListen hooks, banner, `BeforeServeFunc` then serve |
| Custom listener | `App.Listener(ln, ListenConfig...)` | `gofiber_fiber/listen.go:447` | | TLS fields ignored with a warning; prefork ignored with a warning |
| Handler for other servers | `App.Handler()` | `gofiber_fiber/app.go:1409` | | returns `fasthttp.RequestHandler` |
| Underlying server | `App.Server()` | `gofiber_fiber/app.go:1504` | | full fasthttp server for unexposed options |
| TLS | `CertFile`, `CertKeyFile`, `CertClientFile` (mTLS), `TLSConfig`, `TLSConfigFunc`, `TLSMinVersion` | `gofiber_fiber/listen.go:115`, `:121`, `:128`, `:85`, `:78`, `:165` | | a supplied TLSConfig supersedes the cert fields, with a log warning (`warnSupersededTLSFields`) |
| Autocert | `AutoCertManager *autocert.Manager` | `gofiber_fiber/listen.go:103` | nil | NextProtos `http/1.1`, `acme-tls/1`; core imports golang.org/x/crypto |
| ClientHello capture | `TLSHandler`, `App.SetTLSHandler` | `gofiber_fiber/ctx.go:97`, `gofiber_fiber/app.go:1053` | | per-connection record, released on close or hijack |
| Unix sockets | `ListenerNetwork: "unix"`, `UnixSocketFileMode` | `gofiber_fiber/listen.go:109`, `:155` | 0770 | stale socket file removed before bind (`createListener`, `gofiber_fiber/listen.go:483`) |
| Listener address | `ListenerAddrFunc` | `gofiber_fiber/listen.go:92` | | |
| Prefork | `EnablePrefork`, `PreforkRecoverThreshold`, `PreforkRecoverInterval`, `PreforkShutdownGracePeriod`, `PreforkLogger`, `IsChild()` | `gofiber_fiber/listen.go:175`, `:182`, `:142`, `:150`, `:71`, `gofiber_fiber/prefork.go:24`; impl `gofiber_fiber/prefork.go:30` | threshold max(1, GOMAXPROCS/2) (set in code, `prefork.go:36-38`); interval 0 and grace period 5s are stated in comments and passed through to `fasthttp/prefork` unchanged | SO_REUSEPORT children; master never serves; child exits when master dies; crashed children respawned up to the threshold; `OnFork` hook gets each child PID |
| Graceful shutdown | `Shutdown()`, `ShutdownWithTimeout(d)`, `ShutdownWithContext(ctx)` | `gofiber_fiber/app.go:1445`, `:1456`, `:1467` | Shutdown waits without limit | closes listeners, waits for in-flight requests; idle keep-alive connections are not closed; on timeout, active connections are left open; `ErrNotRunning` if not serving |
| Context-driven shutdown | `ListenConfig.GracefulContext`, `ShutdownTimeout` | `gofiber_fiber/listen.go:65`, `:136`; `gracefulRun.shutdown` `:820` | ShutdownTimeout 10s (zero -> default); negative disables the timeout, so the drain waits without limit (`gofiber_fiber/listen.go:133`) | with prefork each process watches its own context |
| Lifecycle hooks | `Hooks`: `OnRoute`, `OnName`, `OnGroup`, `OnGroupName`, `OnListen`, `OnPreStartupMessage`, `OnPostStartupMessage`, `OnPreShutdown`, `OnPostShutdown`, `OnFork`, `OnMount` | `gofiber_fiber/hooks.go:241-321`, types `:9-31` | | registration hooks returning an error panic; OnPostShutdown receives the shutdown error; services and SharedStorage are closed from an OnPostShutdown hook (`gofiber_fiber/app.go:1741-1750`) |
| Startup banner | `PreStartupMessageData{BannerHeader, PreventDefault}`, `AddInfo/AddWarning/AddError/EntryKeys/ResetEntries/DeleteEntry`, `PostStartupMessageData`, `ListenData` | `gofiber_fiber/hooks.go:94-206`, `:76` | banner on; `DisableStartupMessage`, `EnablePrintRoutes` (`gofiber_fiber/listen.go:170`, `:187`) | colors off for `TERM=dumb`, `NO_COLOR=1` or non-TTY (`gofiber_fiber/listen.go:573`) |
| Services | `Config.Services`, `Service{Start, String, State, Terminate}`, `GetService[T]`, `MustGetService[T]` | `gofiber_fiber/app.go:583`, `gofiber_fiber/services.go:14`, `gofiber_fiber/state.go:354`, `:361` | | started INSIDE `fiber.New` (`initServices`, `gofiber_fiber/services.go:57`), so construction does I/O and panics on a start error; names must be unique (else panic); terminated in reverse order after shutdown |
| Proxy protocol | not found | grep `proxyproto|proxy protocol` | | |

## 15. Observability

| Feature | Symbol | file:line | Options and defaults | Behaviour notes |
|---|---|---|---|---|
| Logger package | `log.Trace/Debug/Info/Warn/Error/Fatal/Panic` + `f` and `w` (key-value) variants | `gofiber_fiber/log/fiberlog.go:8-115` | std `log.Logger` to stderr, flags date+time+microseconds+short file (`gofiber_fiber/log/log.go:19-22`) | text lines, not structured JSON; `Fatal` exits, `Panic` panics |
| Logger control | `SetLogger[T](AllLogger[T])`, `SetOutput(w)`, `SetLevel(Level)`, `DefaultLogger[T]()` | `gofiber_fiber/log/fiberlog.go:128`, `:133`, `:140`, `gofiber_fiber/log/default.go:344` | | global, process-wide |
| Interfaces | `Logger`, `FormatLogger`, `WithLogger`, `CommonLogger`, `ConfigurableLogger[T]`, `AllLogger[T]`, `Level` | `gofiber_fiber/log/log.go:25-92` | | adapters for zap / zerolog / slog live in contrib |
| Context fields | `log.WithContext(ctx)`, `SetContextTemplate(ContextConfig)`, `RegisterContextTag`, `MustSet...`, formats `DefaultFormat` "", `RequestIDFormat`, `KeyValueFormat` | `gofiber_fiber/log/fiberlog.go:121`, `gofiber_fiber/log/context.go:102`, `:143`, `:40-45` | DefaultFormat "" (no context fields) | middleware registers tags (requestid, csrf, session ...); `value:` tag reserved |
| Request ID | `Ctx.RequestID()` reads X-Request-ID only | `gofiber_fiber/ctx.go:439` | | generation is middleware |
| Timing | `StartTime()`, `Elapsed()` | `gofiber_fiber/ctx.go:742`, `:748` | | |
| Route table | `EnablePrintRoutes`, `GetRoutes` | `gofiber_fiber/listen.go:187`, `gofiber_fiber/app.go:1112` | | |
| Metrics, tracing, pprof, expvar, health | not in core | middleware (`pprof`, `expvar`, `healthcheck`) and contrib (`otel`, `prometheus`, `monitor`) | | |
| Internal errors | `log.Errorf` calls | e.g. `gofiber_fiber/app.go` ErrorHandler failure, invalid status (`gofiber_fiber/helpers.go:1186`) | | framework diagnostics go to the global logger |

## 16. Testing support

| Feature | Symbol | file:line | Options and defaults | Behaviour notes |
|---|---|---|---|---|
| In-memory request | `App.Test(*http.Request, TestConfig...) (*http.Response, error)` | `gofiber_fiber/app.go:1544`, `TestConfig` `:1528` | Timeout 1s, FailOnTimeout true; Timeout 0 waits forever | dumps the net/http request to bytes and feeds it to `fasthttp.Server.ServeConn` over an in-memory `testConn` (`gofiber_fiber/helpers.go:1039`): the real engine path, including startup (`startupProcess`, route tree build); TLS requests served over `testTLSConn`; interim 1xx skipped; on timeout with FailOnTimeout false it waits 1s more; `ErrTestGotEmptyResponse`; a handler panic surfaces as `ErrHandlerExited` only if the goroutine exits without crashing (no recover, so a panic still kills the test binary) |
| Assertion helpers | not found | | | tests use testify against `*http.Response` |
| Pattern check | `RoutePatternMatch` | `gofiber_fiber/path.go:196` | | |

## 17. Storage, cache backends, database integration

| Feature | Symbol | file:line | Options and defaults | Behaviour notes |
|---|---|---|---|---|
| Storage interface | `Storage{Get, Set, Delete, Reset, Close}` + `...WithContext` | `gofiber_fiber/storage_interface.go:10` | | missing key = `nil, nil`; empty key or value ignored without error; exp 0 = no expiry; drivers live in github.com/gofiber/storage |
| In-memory storage | `internal/storage/memory.New(Config{GCInterval})` | `gofiber_fiber/internal/storage/memory/memory.go:36`, config `gofiber_fiber/internal/storage/memory/config.go:12-17` | GCInterval 10s | internal: the default backend of middleware, not importable by apps |
| Process state | `App.State()`: `Set/Get/MustGet/Has/Delete/Reset/Keys/Len/Services/ServicesLen`, typed getters `GetString`, `GetInt`, `GetBool`, `GetFloat64`, `GetUint`, `GetInt8/16/32/64`, `GetUint8/16/32/64`, `GetUintptr`, `GetFloat32`, `GetComplex64/128`, generics `GetState[T]`, `MustGetState[T]`, `GetStateWithDefault[T]` | `gofiber_fiber/state.go:21-361` | | process-local; `MustGet*` panic on absence |
| Shared state | `App.SharedState()`: `Set/Get/Delete/Has/Reset/Close` and `SetJSON/GetJSON`, `SetMsgPack/GetMsgPack`, `SetCBOR/GetCBOR`, `SetXML/GetXML`, all with `WithContext` variants | `gofiber_fiber/shared_state.go:19-267` | needs `Config.SharedStorage`, else `ErrSharedStorageNotConfigured` (`:17`) | prefork-safe because it lives in the external store; codec panics recovered into errors (`:358`, `:388`); closed after services terminate |
| Database integration | not in core | | | |

## 18. Jobs, queues, cron, events

Not in core. `grep ... -E 'cron|schedule|queue|pubsub|broker'` outside `middleware/` matches only `ScheduleReclaim` (`gofiber_fiber/ctx.go:1062`). The nearest primitive is `Service` start/terminate around the app's life (section 14).

## 19. OpenAPI / docs / Swagger

Not in core: `grep ... -E 'openapi|swagger'` outside `middleware/` returns nothing. Swagger UI is contrib (`swaggerui`, `swaggo`); there is no route metadata for schemas.

## 20. Config, env, i18n, CLI, code generation, misc

| Feature | Symbol | file:line | Options and defaults | Behaviour notes |
|---|---|---|---|---|
| Read-back config | `App.Config()` | `gofiber_fiber/app.go:1404` | | value copy |
| Env / config files / i18n / CLI | not in core | `grep -E 'os.Getenv|i18n|locale'` finds only TERM / NO_COLOR for colors (`gofiber_fiber/listen.go:573`, `:715`) | | i18n is contrib; no CLI in this repo |
| Code generation | `//go:generate ifacemaker` for `Ctx`, `Req`, `Res` | `gofiber_fiber/ctx.go:57`, `gofiber_fiber/res.go:182` | | internal use; msgp for flash payloads (`gofiber_fiber/redirect_msgp.go`) |
| Constants | HTTP methods, 63 status codes, MIME types, header names, `Network*`, `Str*` content codings, `CookieSameSite*`, `Constraint*` names | `gofiber_fiber/constants.go` (e.g. `MethodQuery` `:18`, `NetworkTCP4` `:303`, `StrGzip` `:310`, `CookieSameSiteLaxMode` `:323`, `ConstraintInt` `:330`) | | |
| Colors | `Colors`, `DefaultColors` | `gofiber_fiber/color.go:8`, `:56` | | banner and route list |
| `Map` | `type Map map[string]any` | `gofiber_fiber/app.go:46` | | |
| HTTP client | `client.New()`, `NewWithClient`, `NewWithHostClient`, `NewWithLBClient`, default `C()`, `Replace(c)`, package `Get/Post/Head/Put/Delete/Options/Patch/Query` | `gofiber_fiber/client/client.go:1056`, `:1071`, `:1079`, `:1087`, `:1122`, `:1127`, `:1142-1177` | User-Agent "fiber"; JSON/XML std, CBOR fxamacker (works by default, unlike the server); MaxResponseBodySize 100 MiB (`gofiber_fiber/client/transport.go:32`); no default timeout | built on fasthttp clients; `Client` has ~90 methods (headers, params, path params, cookies, base URL, TLS incl. `SetCertificates`, `SetRootCertificate(FromString)`, `SetProxyURL`, `SetDial`, debug logging, cookie jar, codecs, `Do/DoTimeout/DoDeadline/DoRedirects`, `CloseIdleConnections`); engine access `FasthttpClient()` / `HostClient()` / `LBClient()` (`gofiber_fiber/client/client.go:130-146`), `SetCookieJar` (`:823`), `SetStreamResponseBody` (`:800`), `SetTLSConfig` (`:334`), `Debug` / `DisableDebug` (`:774`, `:783`) |
| Client request | `Request` (78 methods): `SetMethod/SetURL/SetContext`, header / param / cookie / path-param setters incl. `...WithStruct`, `SetJSON/SetXML/SetCBOR/SetRawBody`, form data, files (`File`, `AddFile`, `AddFileWithReader`, `FileByPath`), `SetTimeout`, `SetMaxRedirects`, `SetRedirectSensitiveHeaders`, `SetDisablePathNormalizing`, `Get/Post/.../Custom/Send`; `AcquireRequest/ReleaseRequest` | `gofiber_fiber/client/request.go` (e.g. `AcquireRequest` `:1092`), per-call `client.Config` `gofiber_fiber/client/client.go:954` | MaxRedirects 0 | redirects followed only when MaxRedirects > 0 AND method is GET, HEAD or QUERY (`gofiber_fiber/client/core.go:87-88`); Authorization, Proxy-Authorization, Cookie, Cookie2 and auth headers stripped when a redirect leaves the host or its subdomains (`gofiber_fiber/client/transport.go:700-735`, `gofiber_fiber/internal/crosshost/crosshost.go:20-28`); HTTPS->HTTP redirect refused (`ErrRedirectDowngrade`, `gofiber_fiber/client/errors.go:18`); path params substituted with segment-escaping |
| Client response | `Response`: `Status`, `StatusCode`, `Protocol`, `Header`, `Headers()` (iter.Seq2), `Cookies`, `Body`, `BodyStream`, `IsStreaming`, `String`, `JSON`, `CBOR`, `XML`, `Save(path or io.Writer)`, `Reset`, `Close` | `gofiber_fiber/client/response.go:91-319` | | pooled (`AcquireResponse`/`ReleaseResponse`, `:342`, `:352`) |
| Client hooks | `AddRequestHook`, `AddFinalRequestHook`, `AddResponseHook`; built-ins `parserRequestURL`, `parserRequestHeader` (request), `parserResponseCookie`, `logger` (response); `parserRequestBody` called directly by the core (`gofiber_fiber/client/core.go:352`) | `gofiber_fiber/client/client.go:174`, `:192`, `:209`, `gofiber_fiber/client/hooks.go:75`, `:427`, `:524`, `:661`, `:732`; built-in lists set in `newClient` (`gofiber_fiber/client/client.go:1107`, `:1110`) | | the client recovers a panic in its worker and returns "client panic" (`gofiber_fiber/client/core.go:109`) |
| Cookie jar | `CookieJar`: `Get`, `Set`, `SetByHost`, `SetKeyValue(Bytes)`, `Release`; `AcquireCookieJar` | `gofiber_fiber/client/cookiejar.go:76-974` | | |
| Retry | `retry.Config{InitialInterval, MaxBackoffTime, Multiplier, MaxRetryCount}`, `DefaultConfig`, `NewExponentialBackoff` | `gofiber_fiber/addon/retry/config.go:8`, `:38`, `gofiber_fiber/addon/retry/exponential_backoff.go:29` | 1s, 32s, 2.0, 10 | client retries only when `SetRetryConfig` was called (`gofiber_fiber/client/client.go:440`, used at `gofiber_fiber/client/core.go:121`) |

## Docs checklist pass (fiber.md sections 1-15)

Status per docs section; every item not listed as an exception was found in source at the line cited in the sections above.

| fiber.md section | Status | Exceptions and corrections |
|---|---|---|
| 1. App configuration | confirmed, every Config field and App method listed | "TLSMinVersion" is on `ListenConfig`, not `Config`. Docs omit `Config.ServicesStartupContextProvider` semantics (it is called inside `New`). `ReduceMemoryUsage`, `Concurrency` are pass-throughs to fasthttp. `RegexHandler` is typed `any` and checked by reflection at `New` |
| 2. Listening, TLS, prefork, shutdown | confirmed | "negative ShutdownTimeout disables" confirmed: the drain then waits without limit (`gofiber_fiber/listen.go:133`, `:820`). `PreforkRecoverInterval` 0 and `PreforkShutdownGracePeriod` 5s are comment defaults passed through to `fasthttp/prefork`, not set in `listenConfigDefault`. HTTP/2 and HTTP/3 mentioned in the reverse-proxy guide are not served by the core |
| 3. Routing | confirmed | "Route Matcher" is a docs-site tool, no code. "Constraints ... failure => 404": true, but an unknown constraint name is silently dropped, which the docs do not say. `Mount()` is indeed unexported (`mount`, `gofiber_fiber/mount.go:180`) |
| 4. Ctx request API | confirmed | `Body()` returns the error text as bytes on a decode failure (not documented as such). `RequestID()` only reads the header |
| 5. Ctx response API | confirmed | `SendEarlyHints(hints []string)` takes a slice, not `links...` |
| 6. Binding and validation | confirmed | `default:` and `required` are implemented in the external `gofiber/schema` module, not in this repo; `ParserConfig.SetAliasTag` is ignored (`gofiber_fiber/binder/mapping.go:25`) |
| 7. Redirect and flash | confirmed | flash cookie is unsigned (docs do not say) |
| 8. Error handling | confirmed | `DefaultErrorHandler` echoes `err.Error()` of non-Fiber errors to the client; docs call it "plain text" |
| 9. Hooks | confirmed, incl. client hooks | client `parserRequestBody` (`gofiber_fiber/client/hooks.go:524`) is not in the built-in hook list; the client core calls it directly (`gofiber_fiber/client/core.go:352`) |
| 10. Templates | confirmed | no-engine fallback re-reads and re-parses the file each call |
| 11. Services and state | confirmed | services start in `fiber.New`, not at Listen |
| 12. Logging | confirmed | |
| 13. Testing | confirmed | |
| 14. HTTP client | confirmed | client CBOR codec defaults to fxamacker/cbor (works without setup), unlike the server; MaxResponseBodySize defaults to 100 MiB; redirects off by default |
| 15. Adaptor | out of scope (`middleware/adaptor`) except "direct registration of net/http handlers on router methods", confirmed (`gofiber_fiber/adapter.go:200`) | |

## Notable design traits

- The pooled `*DefaultCtx` is the value handed to every handler (`gofiber_fiber/app.go:798`, `gofiber_fiber/ctx_interface.go:130`); it is reset and reused after the handler returns, and `App.AcquireCtx` / `ReleaseCtx` are exported. Retaining the Ctx (for example in a goroutine) is a silent data race, and the type cannot prevent it.
- Strings and byte slices returned by `Params`, `Query`, `Get`, `Cookies`, `Body` alias fasthttp's reusable buffers through `utils.UnsafeString` (`gofiber_fiber/app.go:791`); they change under the user after the handler returns unless `Immutable: true` (default false), and only doc comments say so.
- No panic recovery anywhere on the request path, and fasthttp does not recover either: a panicking handler terminates the process unless `middleware/recover` is added.
- `DefaultErrorHandler` sends `err.Error()` as a text/plain body for any error that is not a `*fiber.Error` (`gofiber_fiber/app.go:704-717`): internal error text reaches clients by default. Errors are plain text, never problem+json.
- `Ctx` implements `context.Context` but is never cancelled, and `c.Context()` is `context.Background()` unless set: a client disconnect or a server shutdown does not cancel request work.
- Read, write and idle timeouts are all unlimited by default (`gofiber_fiber/app.go:327-339`); BodyLimit 4 MiB and 8 KiB header buffer are on.
- Default listener network is `tcp4` (`gofiber_fiber/listen.go:195`): an app listening on ":3000" does not accept IPv6 unless configured.
- HTTP/1.1 only (fasthttp): no HTTP/2, h2c, HTTP/3 or proxy protocol in the core.
- Many mistakes are silent rather than refused: an unknown route constraint is dropped (`gofiber_fiber/path.go:1220-1222`), an invalid response cookie is dropped (`gofiber_fiber/res.go:417`), a trusted-proxy entry that does not parse is only logged (`gofiber_fiber/app.go:946`), a missing StructValidator skips validation, a view engine that fails to load is only logged (`gofiber_fiber/app.go:1706`), duplicate route names and duplicate routes are accepted.
- Registration mistakes that are caught panic at the call (nil handler, bad method, more than 30 params, bad Use args, bad Domain pattern, bad RegexHandler, bad CompressedFileSuffixes): one at a time, not collected.
- The handler type is `any` in every routing method: 17 shapes are accepted (Fiber, Express-style, net/http, fasthttp) and anything else is a run-time panic at registration, so the signature itself documents nothing. The core imports `net/http` for this bridge and for `App.Test`.
- The response is written through Ctx side effects (`c.Status(..).JSON(..)` returns nil); nothing stops two writes, a write after `Next`, or returning an error after writing a body (ErrorHandler then overwrites it).
- `Bind().All` merges sources by "field still zero", so an explicit zero in a higher-precedence source is overwritten by a lower one; a bad `binding_source` tag is a 500 at request time. Binding errors are returned, not answered, unless `WithAutoHandling`, and then the message is "Bad request: " + decoder error text.
- `Body()` decompresses gzip / br / deflate / zstd request bodies transparently (bounded by BodyLimit per coding, at most `MaxContentCodings` codings) and returns the error text as the body on failure while also writing 415/413/501 to the response.
- Protocol-level refusals (413, 431, 408, 501) replay the app's `Use` middleware chain before the ErrorHandler (`gofiber_fiber/app.go:1927-2010`), so loggers and CORS see them; route handlers are skipped. `SkipUnmatchedRoutes` does the opposite (no middleware for 404/405).
- Flash messages are an unsigned hex-MessagePack cookie that `WithInput` fills with the whole submitted form; the flash-cookie scan runs on every request unless `DisableFlashMessages`.
- `Services` are started synchronously inside `fiber.New` and a start error panics; constructing an app therefore performs I/O.
- Route matching is a linear first-match scan within a per-method prefix bucket, with handlers merged into the previous route when the same path is registered twice in a row; the router is mutable at run time (`RemoveRoute*` + `RebuildTree`).
- Process-global state: `binder.SetParserDecoder`, the logger (`log.SetLogger/SetLevel`), the default client `client.C()`, and the views lock store (`globalViewsLocks`, `gofiber_fiber/app.go:155`) are package-level.
- Typed accessors (`Params[int]`, `Query[V]`, `GetReqHeader[V]`) return the default or zero value on a parse failure with no error, so a malformed client value is indistinguishable from an absent one.

## Docs-claimed but not in source

- Route Matcher (`https://docs.gofiber.io/extra/route-matcher`): a docs-site tool; no code in this repo.
- `default:` and `required` tag options: real, but implemented in the external `github.com/gofiber/schema` module (v1.11.1), not in this repository.
- Everything else in fiber.md sections 1-15 was found (HTTP/2 and HTTP/3 appear in fiber.md only as a reverse-proxy guide topic, so they are noted in the checklist table, not here).

## In source but not in the docs inventory

- Startup banner customization: `PreStartupMessageData` with `BannerHeader`, `PreventDefault`, `AddInfo/AddWarning/AddError/EntryKeys/ResetEntries/DeleteEntry`, and `PostStartupMessageData{Disabled, IsChild, Prevented}` (`gofiber_fiber/hooks.go:94-206`).
- `ErrCertFileAndKeyRequired` (half a key pair refuses to start instead of serving plaintext) and `validateTLSMinVersion` panicking for anything but TLS 1.2/1.3 (`gofiber_fiber/listen.go:49`, `:226`).
- Request smuggling guard: Content-Length plus Transfer-Encoding closes the connection (`hookHeaderReceived`, `gofiber_fiber/app.go:2102`); received trailers are dropped and more than `fieldname.MaxTrailers` names is a 431 (`gofiber_fiber/router.go:1049`, `:963`).
- Middleware replay for refused requests (`answerRefusedRequest`, `gofiber_fiber/app.go:1927`) and the full fasthttp-error-to-status mapping (`:1947-1974`).
- `Body()` returning the error text as bytes on decode failure (`gofiber_fiber/req.go:239`, `:1914`); `maxContentCodings` bound (`gofiber_fiber/req.go:32`).
- Silent drops: unknown constraint names (`gofiber_fiber/path.go:1220-1222`), invalid response cookies (`gofiber_fiber/res.go:417`).
- Duplicate-route merge rule (`mergesIntoLastLocked`, `gofiber_fiber/router.go:1398`) and the 30-parameter cap (`gofiber_fiber/ctx.go:33`, `gofiber_fiber/path.go:1053`); domain pattern caps (16 labels, 253 chars, 63 per label, `gofiber_fiber/domain.go:48-128`); optional-param backtracking cap 16 (`gofiber_fiber/path.go:1374`).
- Binder limits: `maxKeySegments` 64, `maxSliceIndex` 1000, `maxNestedBytes` 8 MiB, `maxDecoderKeyBytes` 4 MiB, `maxSplitKeyBytes` 1 KiB (`gofiber_fiber/binder/mapping.go`); `ErrFormContentEncoding`; `ParserConfig.SetAliasTag` ignored; decoder defaults `IgnoreUnknownKeys` and `ZeroEmpty` true.
- `Route.URL(Map)` and `ErrRouteNotRepresentable` (`gofiber_fiber/router.go:294`, `gofiber_fiber/error.go:15-31`).
- Exported path helpers `GetTrimmedParam`, `RemoveEscapeChar`, `RemoveEscapeCharBytes` (`gofiber_fiber/path.go:1692-1722`).
- Render without a view engine falls back to reading and parsing the named file with html/template on every call (`gofiber_fiber/res.go:1198-1202`).
- `ErrHeaderNotFound`, file errors `ErrFileHeaderNil/Open/Read/Store` (`gofiber_fiber/error.go`), `SaveFileToStorage` reading at most BodyLimit.
- Status validation: a code outside 100-999 is logged and replaced by 500 (`gofiber_fiber/helpers.go:1175-1190`).
- Client: `MaxResponseBodySize` default 100 MiB, cross-host stripping of Authorization / Proxy-Authorization / Cookie / Cookie2 on redirect, HTTPS-to-HTTP redirect refusal (`ErrRedirectDowngrade`), `ErrRedirectTrailers`, panic recovery in the client worker, redirects only for GET/HEAD/QUERY (`gofiber_fiber/client/core.go:87-88`, `gofiber_fiber/client/errors.go:18-23`).
- `internal/storage/memory` default backend with a 10 s GC interval (`gofiber_fiber/internal/storage/memory/config.go:17`), not importable by apps.
- `log` context templates: `SetContextTemplate`, `RegisterContextTag`, `MustSetContextTemplate`, `MustRegisterContextTag`, formats `RequestIDFormat`, `KeyValueFormat`, errors `ErrContextTagInvalid`, `ErrContextTagReserved` (`gofiber_fiber/log/context.go:40-172`).
- Pool entry points exported to users: `AcquireBind` / `ReleaseBind` (`gofiber_fiber/bind.go:103`, `:113`), `AcquireRedirect` / `ReleaseRedirect` (`gofiber_fiber/redirect.go:109`, `:122`), `NewDefaultCtx` (`gofiber_fiber/ctx_interface.go:59`), `binder.GetFromThePool` / `PutToThePool` and the per-source `*BinderPool` vars (`gofiber_fiber/binder/binder.go:31-103`), client `AcquireRequest` / `AcquireResponse` / `AcquireFile` / `AcquireCookieJar`.
- Types not named in the docs inventory: `Range` / `RangeSet` (`gofiber_fiber/req.go:51`, `:57`), `FlashMessage` / `OldInputData` (`gofiber_fiber/redirect.go:87`, `:81`), `StartupMessageLevel` (`gofiber_fiber/hooks.go:53`), deprecated `TypeConstraint` (`gofiber_fiber/path.go:93`), `Constraint.CheckConstraint` (`gofiber_fiber/path.go:1735`), `GenericType*` type-set constraints (`gofiber_fiber/helpers.go:1358-1378`).
- TLSHandler connection tracking released on close or hijack (`hookConnState`, `gofiber_fiber/app.go`).
