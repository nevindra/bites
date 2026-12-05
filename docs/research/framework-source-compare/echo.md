# Echo v5 and echo-contrib: source inventory

- Repos: `github.com/labstack/echo/v5` (cloned as `labstack_echo/`), `github.com/labstack/echo-contrib/v5` (cloned as `labstack_echo-contrib/`).
- Commits: echo `59aacddc4a13904b8a80a76f1ec838c495b5feca` (tag `v5.4.7`, CHANGELOG dated 2026-11-20); echo-contrib `1c1e57f14f9d4117b1cb3755c5b62067f8f0e312` (master, no tag; `go.mod` requires echo `v5.0.4`).
- Date read: 2026-12-05. Read only; nothing was built or run.
- Go: echo `go.mod` says `go 1.25.0`; core deps beyond the stdlib: `golang.org/x/time` (only `middleware/rate_limiter.go:15`), `golang.org/x/net` listed in `go.mod` but no non-test import found (`grep -rn 'golang.org/x' --include=*.go`).
- Exported-symbol counts (`grep -rn --include='*.go' --exclude='*_test.go' -E '^func [A-Z]|^func \([^)]*\) [A-Z]|^type [A-Z]'`):
  - echo core package (`labstack_echo/*.go`): **344**
  - echo `middleware/`: **151**
  - echo `echotest/`: **8**
  - echo total: **503**
  - echo-contrib total: **46** (casbin 2, echoprometheus 11, jaegertracing 9, pprof 1, session 3, zipkintracing 19, internal 1)
- Prior docs checklist: `docs/research/framework-gap/echo.md` (2026-11-03, from echo.labstack.com and pkg.go.dev).
- Not read from source: `labstack/echo-jwt`, `labstack/echo-otel`, `labstack/echo-prometheus` (not cloned). They are named in `labstack_echo/README.md:165-168`. "Echo Pro" (commercial: API key and JWT auth, tenant isolation, quotas, audit, webhooks) is named in `labstack_echo/README.md:60`.

Config structs found (each detailed in its section): `echo.Config` (`echo.go:260`), `echo.RouterConfig` (`router.go:81`), `echo.StartConfig` (`server.go:26`), `echo.TimeOpts` (`binder_generic.go:19`), `echotest.ContextConfig` (`echotest/context.go:20`), middleware: `BasicAuthConfig`, `BodyDumpConfig`, `BodyLimitConfig`, `GzipConfig`, `ContextTimeoutConfig`, `CORSConfig`, `CSRFConfig`, `DecompressConfig`, `KeyAuthConfig`, `MethodOverrideConfig`, `ProxyConfig`, `RateLimiterConfig`, `RateLimiterMemoryStoreConfig`, `RecoverConfig`, `RedirectConfig`, `RequestIDConfig`, `RequestLoggerConfig`, `RewriteConfig`, `SecureConfig`, `AddTrailingSlashConfig`, `RemoveTrailingSlashConfig`, `StaticConfig`; contrib: `casbin.Config`, `session.Config`, `echoprometheus.MiddlewareConfig`/`HandlerConfig`/`PushGatewayConfig`, `jaegertracing.TraceConfig`, `zipkintracing.TraceProxyConfig`/`TraceServerConfig`.

## 0. v5 against v4 (what changed, from `API_CHANGES_V5.md` and `CHANGELOG.md`, checked in source)

| change | v4 | v5 (source) |
|---|---|---|
| Context | `echo.Context` interface | `*echo.Context` concrete struct, pooled (`context.go:64`, `echo.go:865`); `API_CHANGES_V5.md:12,40` |
| handler | `func(c echo.Context) error` | `func(c *Context) error` (`echo.go:131`) |
| logger | custom `Logger` interface (Print/Debug/...), `StdLogger` | `*slog.Logger` on Echo and Context (`echo.go:89`, `context.go:798`); `API_CHANGES_V5.md:83-115` |
| router | concrete `*Router`, `Find`, `Reverse` on router/Echo, `e.Host()` per-host routers | `Router` interface (Add/Remove/Routes/Route, `router.go:26`), `DefaultRouter`, `NewConcurrentRouter`; vhosts via `NewVirtualHostHandler` (`vhost.go:10`); no `Echo.Host`, `Echo.Reverse`, `Echo.URI` |
| route registration | `Add` returns `*Route` | returns `RouteInfo`; `AddRoute(Route) (RouteInfo, error)` panic-free (`echo.go:771`) |
| server | `e.Start/StartTLS/StartAutoTLS/StartH2CServer/Shutdown`, fields `Server`, `TLSServer`, `Listener`, `AutoTLSManager`, `DisableHTTP2`, `Debug`, `HideBanner` | `e.Start(addr)` only as a demo (`echo.go:906`); everything else is `StartConfig{...}.Start(ctx, h)` (`server.go:26`); AutoTLS, H2C and the server fields removed (`API_CHANGES_V5.md:634-647`) |
| HTTPError | `Message interface{}`, `NewHTTPError(code, msg ...interface{})`, `SetInternal` | `Message string`, `NewHTTPError(code, msg string)`, `Wrap(err)`, `HTTPStatusCoder` interface (`httperror.go:44-145`) |
| error sentinels | ~40 exported `ErrXxx` (*HTTPError) | 12 sentinels backed by unexported immutable `httpError` (`httperror.go:13-26`) |
| removed middleware | `Logger`, `LoggerWithConfig`, `Timeout`, `TimeoutWithConfig`, `TrailingSlashConfig`, `JWT` (moved earlier to echo-jwt) | `RequestLogger` and `ContextTimeout` remain; JWT only in the separate `labstack/echo-jwt` module (README only, not read) (`API_CHANGES_V5.md:875-892`) |
| middleware config | `XxxWithConfig` panic on bad config | each config also has `ToMiddleware() (MiddlewareFunc, error)` (`MiddlewareConfigurator`, `echo.go:137`); `Default*Config` vars mostly removed (`API_CHANGES_V5.md:888-891`) |
| BodyLimit | `BodyLimit("2M")` string | `BodyLimit(int64)` (`middleware/body_limit.go:37`) |
| generic helpers | `FormParam[T]`... | renamed `FormValue[T]`... (`API_CHANGES_V5.md:612-626`) |
| path params | `ParamNames/ParamValues/SetParamNames` | `PathValues`/`SetPathValues` (`context.go:282-292`) |
| IP default | v4 default trusted XFF/X-Real-IP | v5 default is the direct peer (`context.go:231-239`, `ip.go:116-120`) |
| removed misc | `GetPath`, exported `NotFoundHandler`/`MethodNotAllowedHandler` vars, `Map` type | gone (`API_CHANGES_V5.md:597-610,688-691`) |

## 1. Routing

| feature | symbol | file:line | options and defaults | behaviour notes |
|---|---|---|---|---|
| method helpers | `Echo.GET/POST/PUT/DELETE/PATCH/HEAD/OPTIONS/CONNECT/TRACE/QUERY` | `echo.go:541-595` | `(path, h, m ...MiddlewareFunc) RouteInfo` | panic on error (`echo.go:807`); same set on `Group` (`group.go:57-102`) |
| extra methods | `PROPFIND`, `REPORT`, `QUERY` constants | `echo.go:178-183` | | router has dedicated slots for them (`router.go:203-217`); any other method goes in `anyOther` map (`router.go:258-266`) |
| generic add | `Echo.Add`, `Echo.AddRoute(Route)` | `echo.go:796`, `echo.go:771` | `Route{Method, Path, Name, Handler, Middlewares}` (`route.go:17`) | `Add` panics, `AddRoute` returns `*AddRouteError{Err, Method, Path}` (`router.go:491`) |
| any method | `Echo.Any` / `RouteAny` | `echo.go:614`, `echo.go:188` | | single `RouteAny` route matching every method, including unknown ones; a method-specific route on the same path wins (`router.go:308-311`) |
| match list | `Echo.Match(methods, path, h, m...) Routes` | `echo.go:620` | | collects errors then `panic(errs)` with a slice |
| patterns | static, `:name`, `*` | `route_path.go:24-64` | | priority static > param > any with backtracking (`router.go:957-1138`); a trailing `:param` that is the last node consumes the rest of the path including `/` (`router.go:1062-1065`) |
| escaped colon, inline verb | `/:name\:verb` | `route_path.go:8-86` | | `\:` is a literal colon; after a plain param name it starts an "inline verb" (Google AIP style `/:id\:cancel`), router tries each colon split (`router.go:1066-1069,1128-1137`) |
| regex/constraints | none | | `grep -n regexp router.go route_path.go` = nothing | no typed params, no regex constraints in the router |
| path params | `c.Param`, `c.ParamOr`, `c.PathValues`, `PathValues.Get/GetOr` | `context.go:265-292`, `router.go:1207-1233` | | values are substrings of `URL.Path` or `URL.RawPath` (`router.go:933-940,1074`); stored in a `PathValues` slice owned by the pooled Context (`context.go:128-129,156`) |
| raw vs decoded path | `RouterConfig.UseEscapedPathForMatching`, `UnescapePathParamValues` | `router.go:96-104` | both false | default matches on `RawPath` when present else `Path`; with `UnescapePathParamValues` values from RawPath are unescaped, unescape errors ignored silently (`router.go:1190-1197`) |
| groups | `Echo.Group(prefix, m...)`, `Group.Group` | `echo.go:819`, `group.go:141` | prefix concatenated without inserting `/` (`echo.go:813-818`) | nested group copies parent middleware |
| group 404 catch-all | `Group.Use` | `group.go:35-54` | `Config.NoGroupAutoRegister404Routes` false | every `Use` with middleware registers `RouteNotFound` routes for `prefix` and `prefix/*` with `allowOverwrite`, so group middleware (CORS, auth) runs on 404s under the prefix; these silently replace earlier NotFound routes on the same path (`group.go:187-199`) |
| mount / sub-app | none besides vhosts | | | no `Mount(prefix, *Echo)`; `WrapHandler` can mount a `http.Handler` (`echo.go:914`) |
| host routing | `NewVirtualHostHandler(map[string]*Echo) *Echo` | `vhost.go:10` | | exact `r.Host` map lookup (port included), unknown hosts served by the returned Echo |
| naming / reverse | `Route.Name`, `RouteInfo.Reverse(values ...any)`, `Routes.Reverse(name, ...)` | `route.go:33-45,83-109,130-137` | default name `METHOD:path` (`route.go:35-37`) | values written with `fmt.Fprint`, not path-escaped; missing values leave `:name` in the URL (`route.go:90-98`) |
| route listing | `Router.Routes()`, `Routes.Clone/FindByMethodPath/FilterByMethod/FilterByPath/FilterByName` | `router.go:386`, `route.go:121-205` | | `DefaultRouter.Routes()` returns the internal slice (not a copy); concurrent router clones (`router_concurrent.go:28-33`) |
| current route | `c.RouteInfo()`, `c.Path()` | `context.go:257`, `context.go:242` | | `RouteInfo` is empty in Pre middleware; 404/405 get `NotFoundRouteName`/`MethodNotAllowedRouteName` (`router.go:52-57`); router also sets `req.Pattern` (`router.go:1202`) |
| remove route / runtime add | `Router.Remove`, `NewConcurrentRouter(r)` | `router.go:391`, `router_concurrent.go:9` | | DefaultRouter is not goroutine-safe (`router.go:64`); concurrent wrapper uses an RWMutex on every `Route` call |
| duplicate routes | `RouterConfig.AllowOverwritingRoute` | `router.go:92-94` | **`New()` sets it true** (`echo.go:413-415`) | a second registration of method+path silently replaces the first; with false it is an `AddRouteError` |
| registration hook | `Echo.OnAddRoute func(Route) error` | `echo.go:87`, `echo.go:776-780` | nil | an error aborts that registration |
| 404 | `ErrNotFound` via default `notFoundHandler`, `RouterConfig.NotFoundHandler`, `Echo.RouteNotFound(path, h)` | `router.go:883`, `echo.go:605` | | per-path NotFound handlers (`RouteNotFound` method) searched along the tree (`router.go:1042-1045,1100-1103,1166-1171`) |
| 405 | `methodNotAllowedHandler` | `router.go:889-897` | | sets `Allow` from `ContextKeyHeaderAllow` context value; allow list built per node, order of non-standard methods is map order (`router.go:314-365`) |
| auto OPTIONS | `optionsMethodHandler` | `router.go:902-910`, `router.go:1177-1179` | `RouterConfig.OptionsMethodHandler` | OPTIONS on a path that has other methods answers **204 with Allow** without any registration |
| auto HEAD | `RouterConfig.AutoHandleHEAD` | `router.go:106-129` | **false** | when true, HEAD runs the GET handler through `headResponseWriter` that drops the body and computes Content-Length (`response.go:228-322`); doc lists the side-effect risks |
| trailing slash | none in router | | | `/a` and `/a/` are different routes; see `AddTrailingSlash`/`RemoveTrailingSlash` middleware |
| case sensitivity | byte compare | `router.go:1005` | | case-sensitive, no option |
| middleware attach points | `Echo.Pre` (before routing), `Echo.Use` (after routing), `Group.Use`, per-route | `echo.go:528-538` | | chains compiled once on `Pre/Use` (`echo.go:427-440`); `PreMiddlewares()`/`Middlewares()` return the live slices (`echo.go:834-844`) |
| net/http interop | `WrapHandler`, `WrapMiddleware` | `echo.go:914`, `echo.go:928` | | both copy path values into `req.SetPathValue` and set `req.Pattern` |

## 2. Context / handler model

| feature | symbol | file:line | notes |
|---|---|---|---|
| handler signature | `HandlerFunc func(c *Context) error`, `MiddlewareFunc func(next HandlerFunc) HandlerFunc` | `echo.go:131-134` | response is written by calling methods on `c`; the returned error goes to `HTTPErrorHandler` (`echo.go:880-882`) |
| pooling | `Echo.contextPool sync.Pool`, `AcquireContext/ReleaseContext` | `echo.go:91`, `echo.go:848-856`, `echo.go:865-866` | **the pooled `*Context` is what handlers receive**; it is `Put` back after `ServeHTTP` returns, so a Context retained by a goroutine is reused by another request. Store map is cleared not freed (`context.go:146-148`), PathValues slice reused (`context.go:156`), a `delayedStatusWriter` lives inside the Context (`context.go:84`) |
| Reset | `c.Reset(r, w)` | `context.go:141` | exported; resets request, response, query cache, store, route, path |
| locals | `c.Get/Set`, `ContextGet[T]`, `ContextGetOr[T]` | `context.go:440-456`, `context_generic.go:16-43` | map guarded by an RWMutex; `ContextGet` returns `ErrNonExistentKey` / `ErrInvalidKeyType` |
| request access | `Request/SetRequest/Response/SetResponse` | `context.go:167-185` | `Response()` returns `http.ResponseWriter`; `UnwrapResponse(rw)` walks `Unwrap()` to the `*echo.Response` (`response.go:136`) |
| abort / next | none | | no `Abort`/`Next`; a middleware returns without calling `next`; v4's `c.Error(err)` is gone (not in `context.go`) |
| query | `QueryParam` (raw scan without building `url.Values`), `QueryParamOr`, `QueryParams`, `QueryString` | `context.go:319-376` | `QueryParamOr` cannot distinguish empty from absent (`context.go:355-356`) |
| form | `FormValue/FormValueOr/FormValues/FormFile/MultipartForm` | `context.go:379-421` | multipart parsed with `formParseMaxMemory` (default 32 MB, `context.go:58`, `Config.FormParseMaxMemory` `echo.go:320`) |
| cookies | `Cookie/SetCookie/Cookies` | `context.go:424-436` | plain `net/http` cookies; `ErrCookieNotFound` declared but unused (`httperror.go:34`) |
| misc | `IsTLS`, `IsWebSocket`, `Scheme`, `RealIP`, `Logger/SetLogger`, `Echo()` | `context.go:188-239,798-813` | |
| test constructor | `echo.NewContext(r, w, opts ...any)` and `Echo.NewContext` | `context.go:98`, `echo.go:446` | |
| unsafe | `stringToBytes` via `unsafe.Slice(unsafe.StringData(s))` | `context.go:34-38` | used only to write `String`/`HTML`/JSONP callback bytes to the response; no unsafe strings handed to user code |

## 3. Request binding and validation

| feature | symbol | file:line | options and defaults | behaviour notes |
|---|---|---|---|---|
| Binder interface | `Binder.Bind(c, target)`; `Echo.Binder` | `bind.go:21`, `echo.go:72` | default `&DefaultBinder{}` (`echo.go:407`) | `c.Bind(i)` delegates (`context.go:460`) |
| default order | `DefaultBinder.Bind` | `bind.go:137-151` | | path params, then query **only for GET/DELETE/HEAD/QUERY** (`bind.go:157-164`), then body; later sources overwrite; headers are not bound by `Bind` |
| sources | `BindPathValues`, `BindQueryParams`, `BindBody`, `BindHeaders` | `bind.go:53`, `65`, `77`, `127` | tags `param`, `query`, `form`, `header` (cached per type in a `sync.Map`, `bind.go:209-232`) | only fields with an explicit tag are bound (`bind.go:234,307-317`); untagged nested structs are recursed |
| body types | `BindBody` | `bind.go:77-112` | | JSON (via `JSONSerializer`), XML (`application/xml`, `text/xml`), urlencoded form, multipart form; anything else is **415** (`bind.go:109`); `ContentLength == 0` skips the body silently (`bind.go:79-81`); chunked bodies (`-1`) are read |
| not supported | msgpack, CBOR, YAML, TOML, protobuf | `grep -rli 'msgpack\|cbor\|yaml\.\|toml\|protobuf'` hits only MIME constants (`echo.go:162-163`) | | |
| JSON decode | `DefaultJSONSerializer.Deserialize` | `json.go:47-66` | pooled `bytes.Buffer` (returned to pool only if cap <= 64 KiB, `json.go:24,52`) | reads the **entire body** into memory then `json.Unmarshal`; no size limit of its own, doc says use `BodyLimit` (`json.go:43-46`); unknown fields accepted; errors are `ErrBadRequest.Wrap(err)` |
| XML decode | `xml.NewDecoder(req.Body).Decode` | `bind.go:89` | | no limit |
| key matching | | `bind.go:330-342` | | exact key first, then a case-insensitive scan over all keys |
| empty values | `setIntField` etc. | `bind.go:504-546` | | empty string binds as 0 / false / 0.0, no error; keys with no values are skipped (`bind.go:347-357`) |
| custom types | `BindUnmarshaler.UnmarshalParam(string)`, `encoding.TextUnmarshaler`, unexported `bindMultipleUnmarshaler.UnmarshalParams([]string)` | `bind.go:40`, `bind.go:48`, `bind.go:464-502` | | |
| time format tag | `format:"date"`, `"date-time"`, `"date-time-local"` or a Go layout | `bind.go:25-33`, `bind.go:473-491` | | only for path/query/header/form, not JSON/XML |
| maps | bind into `map[string]string`, `map[string][]string`, `map[string]any` | `bind.go:243-277` | | other map value types return `errUnsupportedBindMapValue` (400 since v5.4.7) |
| files | `*multipart.FileHeader`, `[]multipart.FileHeader`, `[]*multipart.FileHeader` fields with `form` tag | `bind.go:548-600` | | non-pointer `multipart.FileHeader` is an error |
| defaults | none | `grep -n 'default:"' bind.go` = nothing | | no `default` tag |
| bind error shape | `ErrBadRequest.Wrap(fmt.Errorf("%s: %w", field, err))` | `bind.go:58-60,365,372` | | the field name is only inside the wrapped error; **`DefaultHTTPErrorHandler(false)` hides it**, so the client sees `{"message":"Bad Request"}` (`echo.go:492-503`) |
| fluent binder | `QueryParamsBinder`, `PathValuesBinder`, `FormFieldBinder` -> `*ValueBinder` | `binder.go:126,142,168` | `FailFast` true (`binder.go:128`) | ~90 typed methods (`Int64`, `MustInt64`, `Int64s`, `Time`, `Duration`, `UnixTime*`, `BindWithDelimiter`, `CustomFunc`, `TextUnmarshaler`, `JSONUnmarshaler`, `BindUnmarshaler`); `BindError()`/`BindErrors()` return then reset (`binder.go:207-225`); `ErrorFunc` pluggable (`binder.go:119`) |
| BindingError | `BindingError{Field, *HTTPError, Values}`, `NewBindingError`, `MarshalJSON` | `binder.go:72-110` | | marshals as `{"field","message"}`; the default handler uses an error's `json.Marshaler` as the body (`echo.go:490-491`), so ValueBinder/generic errors do name the field |
| generic helpers | `PathParam[T]`, `PathParamOr`, `QueryParam[T]`, `QueryParamOr`, `QueryParams[T]`, `QueryParamsOr`, `FormValue[T]`, `FormValueOr`, `FormValues[T]`, `FormValuesOr`, `ParseValue[T]`, `ParseValueOr`, `ParseValues`, `ParseValuesOr` | `binder_generic.go:59-393` | `TimeOpts{Layout (RFC3339Nano), ParseInLocation (UTC), ToInLocation (UTC)}` (`binder_generic.go:19-39`) | missing key -> `ErrNonExistentKey`; **empty value -> zero value, nil error** (`binder_generic.go:51-56,103-111`); bad value -> `BindingError` |
| validation | `Validator` interface `Validate(i any) error`, `Echo.Validator`, `c.Validate`, `c.ValidateCtx` | `echo.go:142`, `context.go:470-496` | nil; `c.Validate` returns `ErrValidatorNotRegistered` (500 category, `httperror.go:30`) | no built-in validator, no `validate` tags (`grep -rn 'validate:"'` = nothing); `ValidateCtx` passes the request context when the validator implements it |

## 4. Responses and rendering

| feature | symbol | file:line | behaviour notes |
|---|---|---|---|
| text/html/blob | `String`, `HTML`, `HTMLBlob`, `Blob`, `NoContent` | `context.go:521-533,698-703,782` | `Content-Type` set only if not already set (`context.go:159-164`) |
| JSON | `JSON`, `JSONPretty(code, i, indent)`, `JSONBlob` | `context.go:594-629` | `Content-Type: application/json` (no charset); status delayed until first write by `delayedStatusWriter` so a serializer error can still become a 500 (`context.go:597-613`) |
| JSON serializer | `JSONSerializer` interface, `DefaultJSONSerializer` | `echo.go:122`, `json.go:13-34` | `json.NewEncoder(...).Encode` (adds trailing newline); swap for sonic/jsoniter |
| JSONP | `JSONP`, `JSONPBlob` | `context.go:640-661` | callback validated as dotted JS identifier, else `400` wrapping `ErrInvalidJSONPCallback`; adds `X-Content-Type-Options: nosniff` (`context.go:535-573`) |
| XML | `XML`, `XMLPretty`, `XMLBlob` | `context.go:663-695` | writes `xml.Header`; status written before encoding (encode errors after commit) |
| stream | `Stream(code, ct, io.Reader)` | `context.go:706` | `io.Copy` |
| files | `File`, `FileFS`, `Attachment`, `Inline` | `context.go:717-779` | `http.ServeContent` (Range, If-Modified-Since, HEAD) on `Echo.Filesystem` (default `NewDefaultFS(os.Getwd())`, `echo.go:402,406`); directory serves `index.html`; open error -> 404; `Content-Disposition` filename quoted with `\` and `"` escaped, no RFC 5987 `filename*` |
| redirect | `Redirect(code, url)` | `context.go:788` | code must be 300..308 else `ErrInvalidRedirectCode` (500); URL not sanitized |
| templates | `Renderer` interface `Render(c, w, name, data)`, `TemplateRenderer{Template}`, `c.Render` | `renderer.go:9-32`, `context.go:500-518` | renders into a fresh `bytes.Buffer` first so a template error does not commit; nil renderer -> `ErrRendererNotRegistered` |
| content negotiation | none | `grep -n 'Accept' context.go` = header constant only | no `Negotiate`/`Format`; `?pretty` is not read anywhere (`grep -rn '"pretty"'` = nothing) |
| Response type | `Response{Status, Size, Committed}`, `Before(fn)`, `After(fn)`, `Flush`, `Hijack`, `Unwrap`, `NewResponse(w, logger)` | `response.go:19-131` | second `WriteHeader` logs `echo: response already written to client` and is dropped (`response.go:51-54`); 1xx passed through without committing (`response.go:55-59`); `After` funcs run after **every** `Write` (`response.go:78-80`); `Flush` **panics** if the writer cannot flush (`response.go:89-101`) |
| status helpers | `ResolveResponseStatus(rw, err)`, `StatusCode(err)` | `httperror.go:50-101` | committed status wins over err |

## 5. Error handling

| feature | symbol | file:line | options and defaults | behaviour notes |
|---|---|---|---|---|
| central handler | `Echo.HTTPErrorHandler`, `HTTPErrorHandler func(c, err)` | `echo.go:88,128` | `DefaultHTTPErrorHandler(false)` (`echo.go:416`) | called once with the error from the chain (`echo.go:880-882`) |
| default handler | `DefaultHTTPErrorHandler(exposeError bool)` | `echo.go:474-524` | exposeError false | skips if committed; status from `HTTPStatusCoder` else 500; body `{"message": ...}` (or the error's own `json.Marshaler`); with exposeError adds `"error": err.Error()`; removes Content-Encoding/Length/Disposition (`echo.go:460-464`); HEAD -> no body; **does not log** (`echo.go:469`) |
| RFC 9457 | `ProblemDetailsHTTPErrorHandler(exposeError)`, `ProblemError{Type, Title, Status, Detail, Instance}`, `ProblemErrorer` | `rfc9457.go:14-134` | Type `about:blank`, Title status text | `application/problem+json`; precedence `*ProblemError` > `ProblemErrorer` > status coder; `*HTTPError.Message` becomes `detail`; no extension members (no `errors`/field list); `BindingError.Field` is lost (it is found as `*HTTPError`) |
| HTTPError | `HTTPError{Code, Message, err}`, `NewHTTPError`, `Wrap`, `Unwrap`, `StatusCode` | `httperror.go:104-147` | | |
| sentinels | `ErrBadRequest`, `ErrUnauthorized`, `ErrForbidden`, `ErrNotFound`, `ErrMethodNotAllowed`, `ErrRequestTimeout`, `ErrStatusRequestEntityTooLarge`, `ErrUnsupportedMediaType`, `ErrTooManyRequests`, `ErrInternalServerError`, `ErrBadGateway`, `ErrServiceUnavailable` | `httperror.go:13-26` | | unexported `*httpError{code}`, immutable; `.Wrap(err)` makes a new `*HTTPError` |
| plain errors | `ErrValidatorNotRegistered`, `ErrRendererNotRegistered`, `ErrInvalidRedirectCode`, `ErrCookieNotFound`, `ErrInvalidCertOrKeyType`, `ErrInvalidListenerNetwork`, `ErrInvalidJSONPCallback` | `httperror.go:29-41` | | map to 500 in the default handler; `ErrInvalidListenerNetwork` is declared but never returned |
| panics | not recovered by default | `echo.go:864-883` | | no `recover` in `serveHTTP`; a panic propagates to `net/http`, which logs and closes the connection; `middleware.Recover` must be added |
| committed responses | | `echo.go:470-473` | | an error returned after the handler wrote a response is ignored by the default handler (only logged by RequestLogger if used) |

## 6. Middleware

Common: every config has `Skipper Skipper` (`middleware/middleware.go:17`; `DefaultSkipper` returns false, `:135`), and every `XxxWithConfig` calls `ToMiddleware()` and **panics** on a config error (`middleware/middleware.go:139-145`). `BeforeFunc` type (`middleware.go:20`).

### 6.1 BasicAuth (`middleware/basic_auth.go`)
- `BasicAuth(fn)`, `BasicAuthWithConfig(BasicAuthConfig)` (`:87`, `:92`).
- Config (`:21`): `Validator BasicAuthValidator` required (error if nil, `:98-100`); `Realm` default `"Restricted"` (`:80,104-108`, quoted with `strconv.Quote`); `AllowedCheckLimit uint` default 1 (`:109`).
- Behaviour: iterates `Authorization` headers whose scheme is case-insensitive `basic` (`:120-127`); bad base64 -> `400` (`:131-135`); validator error is returned as-is; failure sets `WWW-Authenticate: basic realm="..."` and returns `401` (`:152-153`). Credentials comparison is left to the validator; doc demands `subtle.ConstantTimeCompare` (`:41-76`). The authenticated user is not stored on the Context.

### 6.2 BodyDump (`middleware/body_dump.go`)
- `BodyDump(handler)`, `BodyDumpWithConfig` (`:59`, `:69`).
- Config (`:19`): `Handler BodyDumpHandler(c, reqBody, resBody []byte, err)` required; `MaxRequestBytes` default 5 MB, `MaxResponseBytes` default 5 MB, `-1` = unlimited (`:81-86`).
- Behaviour: copies the request body prefix and re-attaches it with `io.MultiReader` so the handler still gets the full body (`:98-114`); response is teed into a **pooled** `bytes.Buffer`; `resBody` passed to the callback is `resBuf.Bytes()` from `bodyDumpBufferPool` (`:117-142,172`), returned to the pool after the callback, so a callback must not retain it. Wraps response writer with Flush (panics if unsupported, `:157-162`) and Hijack.

### 6.3 BodyLimit (`middleware/body_limit.go`)
- `BodyLimit(limitBytes int64)`, `BodyLimitWithConfig` (`:37`, `:45`).
- Config (`:14`): `LimitBytes int64` (negative -> error; **0 is a valid limit of zero bytes**, not "unset").
- Behaviour: `Content-Length > limit` -> `413` immediately (`:66-68`); otherwise wraps `req.Body` in a reader that returns `ErrStatusRequestEntityTooLarge` stickily once more than the limit is read (`:79-109`); unlike `http.MaxBytesReader` it does not tell net/http to close the connection (`:22-24`). **Not on by default**; there is no default body limit anywhere in core.

### 6.4 Gzip / compress (`middleware/compress.go`)
- `Gzip()`, `GzipWithConfig` (`:60`, `:65`).
- Config (`:25`): `Level` default -1 (0 maps to -1; valid -2..9 else error, `:74-79`); `MinLength` default 0 (`:44,80-82`).
- Behaviour: always adds `Vary: Accept-Encoding` (`:94`); compresses when `Accept-Encoding` allows gzip/x-gzip or `*` with q>0 (`:305-351`); buffers until `MinLength` then sets `Content-Encoding: gzip` and drops `Content-Length` (`:230-236`); sniffs `Content-Type` with `http.DetectContentType` if unset (`:181-183`); passes through responses that already carry a `Content-Encoding` (`:238-254`); no content-type allow list (images etc. are compressed); gzip writers and buffers pooled per middleware instance (`:284-303`); Flush forces compression start (`:208-227`); `Push` supported (`:277`). Only gzip: no brotli, zstd or deflate (`grep -rli 'brotli\|zstd\|deflate'` = nothing).

### 6.5 ContextTimeout (`middleware/context_timeout.go`)
- `ContextTimeout(d)`, `ContextTimeoutWithConfig` (`:28`, `:33`).
- Config (`:15`): `Timeout` required (0 -> error, `:39-41`); `ErrorHandler` default maps an error wrapping `context.DeadlineExceeded` to `503` (`ErrServiceUnavailable.Wrap`, `:45-52`).
- Behaviour: only sets `context.WithTimeout` on the request (`:60-63`); the handler must honour `ctx.Done()`; nothing interrupts a handler that ignores it. The v4 `Timeout` middleware (goroutine plus buffered writer) is removed (`API_CHANGES_V5.md:880-881`).

### 6.6 CORS (`middleware/cors.go`)
- `CORS(allowOrigins ...string)`, `CORSWithConfig` (`:137`, `:146`).
- Config (`:17`): `AllowOrigins` **mandatory** (error if empty and no func, `:173-175`); each origin validated as `scheme://host[:port]` (`:185-187`, `util.go:118-130`); `"*"` plus `AllowCredentials` -> error (`:178-181`); `UnsafeAllowOriginFunc(c, origin) (string, bool, error)` overrides the list; `AllowMethods` default GET,HEAD,PUT,PATCH,POST,DELETE, and when left default the preflight uses the router's `Allow` list instead (`:156-160,268-272`); `AllowHeaders` default empty -> **reflects `Access-Control-Request-Headers`** (`:274-281`); `AllowCredentials` false; `ExposeHeaders` empty; `MaxAge` 0 = header not sent, negative sends `0` (`:166-169,282-284`).
- Behaviour: adds `Vary: Origin` always (`:202`); origin compare is case-insensitive (`:305-312`); disallowed origin: preflight answered `204` without CORS headers, simple requests continue to the handler (`:230-244`); preflight is OPTIONS + Origin + Access-Control-Request-Method (`:295-299`) and always ends with `204` (`:285`); no Private Network Access header support.

### 6.7 CSRF (`middleware/csrf.go`)
- `CSRF()`, `CSRFWithConfig` (`:117`, `:122`); `DefaultCSRFConfig` (`:105`); `ErrCSRFInvalid` 403 (`:102`); const `CSRFUsingSecFetchSite` (`:24`).
- Config (`:27`): `TrustedOrigins` (validated origins, `:153-158`); `AllowSecFetchSiteFunc`; `TokenLength` 32; `TokenLookup` `"header:X-CSRF-Token"` (header/query/form; extractor limit 1, `:160`); `Generator` default 32-char random from `crypto/rand` letters only (`util.go:38-107`); `ContextKey` `"csrf"`; `CookieName` `"_csrf"` (the field comment says `"csrf"`, `:70`, the default is `_csrf`, `:110`); `CookieDomain`/`CookiePath` empty; `CookieMaxAge` 86400; `CookieSecure` false (forced true when SameSite=None, `:150-152`); `CookieHTTPOnly` false; `CookieSameSite` `SameSiteDefaultMode` (attribute not written, `:239-241`); `ErrorHandler`.
- Behaviour, first layer: `Sec-Fetch-Site` (`:267-314`): if present, an Origin in `TrustedOrigins` passes; safe methods (GET/HEAD/OPTIONS/TRACE) and `same-origin`/`none` pass and set context value `CSRFUsingSecFetchSite`; `same-site`/`cross-site` state-changing requests -> `AllowSecFetchSiteFunc` or **403** with "same-site/cross-site request blocked by CSRF".
- Second layer when the header is absent: double-submit cookie. Token reused from cookie or generated; unsafe methods compare with `subtle.ConstantTimeCompare` (`:258-263`); missing token -> `400` (wrapped extractor error), mismatch -> `403`; cookie is re-set with a fresh `Expires` on every passing request (`:230-245`), token stored in context, `Vary: Cookie` added. Token is not signed or masked (BREACH masking absent).

### 6.8 Decompress (`middleware/decompress.go`)
- `Decompress()`, `DecompressWithConfig` (`:53`, `:61`); `GZIPEncoding` const (`:33`).
- Config (`:17`): `GzipDecompressPool Decompressor` default `DefaultGzipDecompressPool` (the interface has an unexported method, so it cannot be implemented outside the package, `:36-38`); `MaxDecompressedSize` default 100 MB, `-1` unlimited (`:74-76`).
- Behaviour: only `Content-Encoding: gzip` (case-insensitive); empty body passes; over the limit -> `413` (`:144-171`); sets `ContentLength = -1`. Only gzip.

### 6.9 Extractor helpers (`middleware/extractor.go`)
- `CreateExtractors(lookups, limit)` (`:74`), `ValuesExtractor`, `ExtractorSource` (`header`, `query`, `param`, `cookie`, `form`, `:23-34`), `ValueExtractorError` (`:37`).
- Lookup syntax `source:name[:prefix]`, comma-separated; limit 0 -> 1, capped at 20 (`:15-17,82-86`). **An unknown source name is silently skipped** (switch without default, `:96-111`). Header prefix match case-insensitive (`:144`). Form source triggers `ParseMultipartForm` (`:240-242`).

### 6.10 KeyAuth (`middleware/key_auth.go`)
- `KeyAuth(fn)`, `KeyAuthWithConfig` (`:122`, `:133`); `DefaultKeyAuthConfig` (`:112`); `ErrKeyMissing` and `ErrInvalidKey`, both **401** (`:106-109`).
- Config (`:19`): `KeyLookup` default `"header:Authorization:Bearer "`; `AllowedCheckLimit` default 1; `Validator(c, key, source)` required; `ErrorHandler`; `ContinueOnIgnoredError`.
- Behaviour: validator errors take priority over extraction errors (`:187-191`); without ErrorHandler: missing -> 401 "missing key", invalid -> 401 (`:199-202`). The function comments say "missing key, it sends 400" (`:121,132`), but the code sends 401. If `ErrorHandler` returns nil and `ContinueOnIgnoredError` is false, the middleware returns nil without calling next or writing anything, so the client gets an empty 200 (`:192-198`).

### 6.11 MethodOverride (`middleware/method_override.go`)
- `MethodOverride()`, `MethodOverrideWithConfig` (`:44`, `:49`); getters `MethodFromHeader`, `MethodFromForm`, `MethodFromQuery` (`:94-114`).
- Config (`:14`): `Getter` default header `X-HTTP-Method-Override` (`:30-33`).
- Behaviour: only POST is overridden; override to GET/HEAD/OPTIONS/TRACE/CONNECT is refused silently (request stays POST, `:70-89`); no case normalisation; must be in `Pre` to affect routing.

### 6.12 Proxy (`middleware/proxy.go`)
- `Proxy(balancer)`, `ProxyWithConfig` (`:234`, `:243`); `ProxyTarget{Name, URL, Meta}` (`:91`); `ProxyBalancer{AddTarget, RemoveTarget, Next}` (`:98`); `NewRandomBalancer` (math/rand, `:129`), `NewRoundRobinBalancer` (`:139`); `StatusCodeContextCanceled = 499` (`:361`).
- Config (`:27`): `Balancer` required; `RetryCount` 0; `RetryFilter` default retries only `502` (`:258-265`); `ErrorHandler` default passthrough; `Rewrite` (glob `*` -> `$1`) and `RegexRewrite`; `ContextKey` `"target"`; `Transport` default `http.DefaultTransport`; `ModifyResponse`.
- Behaviour: `httputil.NewSingleHostReverseProxy` per request (`:373`); always overwrites `X-Real-IP` with `c.RealIP()` and `X-Forwarded-Proto` with `c.Scheme()`, deletes `X-Forwarded-Ssl`, `X-Forwarded-Protocol`, `X-Url-Scheme` and `Forwarded` (`:298-312`), and re-sets the two headers at the transport so `Connection:` cannot strip them (`:429-440`); after routing, a `.`/`..` segment -> `400` (`:290-293`); rewrite targets applied literally after routing (`middleware.go:52-116`); upstream unreachable -> `502`, client cancel -> `499` (`:375-396`); WebSocket upgrades proxied via ReverseProxy with half-close hidden (`:412-459`); `ws`/`wss` targets mapped to http/https (`:366-372`). Non-2xx upstream responses are passed through and cannot be retried.

### 6.13 RateLimiter (`middleware/rate_limiter.go`)
- `RateLimiter(store)`, `RateLimiterWithConfig` (`:86`, `:119`); `RateLimiterStore{Allow(id)}` (`:25`); optional `RateLimiterStoreContext{AllowContext(c, id)}` (`:33`); `ErrRateLimitExceeded` 429 (`:55`), `ErrExtractorError` **403** (`:58`); headers `X-RateLimit-Limit`, `X-RateLimit-Remaining` (`:20-21`).
- Config (`:38`): `Store` required; `IdentifierExtractor` default `c.RealIP()` (`:63-66`); `BeforeFunc`; `ErrorHandler` default 403; `DenyHandler` default 429.
- `RateLimiterMemoryStore` (`:170`), `NewRateLimiterMemoryStore(rate float64)` (`:200`), `NewRateLimiterMemoryStoreWithConfig(RateLimiterMemoryStoreConfig{Rate, Burst, ExpiresIn})` (`:225-248`): token bucket from `golang.org/x/time/rate`; Burst default `ceil(rate)` min 1; ExpiresIn default 3 min (`:251-253`); one mutex over a map keyed by identifier; stale visitors swept inline at most once per ExpiresIn (`:281-283,307-314`), so the map is unbounded between sweeps. `AllowContext` sets `X-RateLimit-Limit` (=burst), `X-RateLimit-Remaining` and `Retry-After` on deny (`:263-301`).
- Behaviour: a store error with `allow=true` is ignored; with `allow=false` the error reaches `DenyHandler` (`:154-163`). No distributed store in this repo (README/docs: Redis store is in Echo Pro, not read).

### 6.14 Recover (`middleware/recover.go`)
- `Recover()`, `RecoverWithConfig` (`:43`, `:48`); `DefaultRecoverConfig` (`:34`); `PanicStackError{Stack, Err}` (`:92-103`).
- Config (`:15`): `StackSize` 4 KB; `DisableStackAll` false (so **all goroutines'** stacks are captured, `runtime.Stack(buf, !DisableStackAll)`, `:79`); `DisablePrintStack` false.
- Behaviour: re-panics `http.ErrAbortHandler` (`:70-72`); converts the panic to an error, wrapped with the stack in `PanicStackError` whose `Error()` includes the stack (`:97-99`); returns it to the error handler. **It does not log** (v4's `LogLevel`/`LogErrorFunc` are gone). With `DefaultHTTPErrorHandler(true)` the stack text goes into the client response `error` field.

### 6.15 Redirect (`middleware/redirect.go`)
- `HTTPSRedirect`, `HTTPSWWWRedirect`, `HTTPSNonWWWRedirect`, `WWWRedirect`, `NonWWWRedirect` and `...WithConfig` (`:52-116`); preset configs `RedirectHTTPSConfig` etc. (`:34-46`).
- Config (`:15`): `Code` default 301 (`:123-125`); embedded `Skipper`.
- Behaviour: uses `c.Scheme()` (trusted-proxy aware); ws/wss mapped; `OPTIONS *` passes; host empty, starting `:`/`.`, or containing `%` -> `400` (`:176-186`, GHSA-3f6j-cw5h-qw9c); `www.` match case-insensitive; target built from `req.Host` (no allow list of hosts).

### 6.16 RequestID (`middleware/request_id.go`)
- `RequestID()`, `RequestIDWithConfig` (`:30`, `:37`).
- Config (`:11`): `Generator` default 32 random letters (`:46-48`); `RequestIDHandler(c, id)`; `TargetHeader` default `X-Request-Id`.
- Behaviour: an incoming header value is trusted and echoed as-is (no length or charset check, `:61-65`); the ID is put on the response header and given to the callback only, not stored on the Context.

### 6.17 RequestLogger (`middleware/request_logger.go`)
- `RequestLogger()` (`:395`), `RequestLoggerWithConfig` (`:237`); `RequestLoggerValues` (`:189`).
- Config (`:124`): `LogValuesFunc` required (`:255-257`); `BeforeNextFunc`; `HandleError` (calls the global error handler itself so status is known, `:281-285`); booleans `LogLatency`, `LogProtocol`, `LogRemoteIP`, `LogHost`, `LogMethod`, `LogURI`, `LogURIPath`, `LogRoutePath`, `LogRequestID`, `LogReferer`, `LogUserAgent`, `LogStatus`, `LogContentLength`, `LogResponseSize`; lists `LogHeaders`, `LogQueryParams`, `LogFormValues`. All off by default.
- `RequestLogger()` preset turns on latency, remote IP, host, method, URI, request ID, user agent, status, content length, response size and `HandleError: true`, and logs via `c.Logger()` at Info `REQUEST` or Error `REQUEST_ERROR` (`:395-445`).
- Behaviour: status via `ResolveResponseStatus`; request ID read from request header then response header; returns the original error even when `HandleError` already wrote it (`:381-389`); a `LogValuesFunc` error replaces the handler error. `LogFormValues` reads `req.Form` only if it was already parsed. The old `middleware.Logger` (template-based) is removed in v5.

### 6.18 Rewrite (`middleware/rewrite.go`)
- `Rewrite(rules)`, `RewriteWithConfig` (`:40`, `:49`).
- Config (`:15`): `Rules map[string]string` (glob `*`, `^` anchor, `$1..`), `RegexRules map[*regexp.Regexp]string`; one of them required (`:58-60`).
- Behaviour: map iteration order means rule precedence is undefined when several match (`middleware.go:79`); in `Pre` the target is resolved with `URL.Parse`; after routing it is applied literally and a target with dot segments or leading `//` -> `400` (`middleware.go:58-116`).

### 6.19 Secure (`middleware/secure.go`)
- `Secure()`, `SecureWithConfig` (`:91`, `:96`); `DefaultSecureConfig` (`:79`).
- Config (`:13`): `XSSProtection` `"1; mode=block"`, `ContentTypeNosniff` `"nosniff"`, `XFrameOptions` `"SAMEORIGIN"`, `HSTSMaxAge` 0, `HSTSExcludeSubdomains` false, `ContentSecurityPolicy` "", `CSPReportOnly` false, `HSTSPreloadEnabled` false, `ReferrerPolicy` "".
- Behaviour: the defaults live only in `DefaultSecureConfig`; `SecureWithConfig(SecureConfig{...})` does **not** fill zero fields (`:101-105`), so a partial config silently drops nosniff/XFO. HSTS only when `c.Scheme()=="https"`; `includeSubdomains` added unless excluded (`:110-119`). No COOP/COEP/CORP, no Permissions-Policy.

### 6.20 Trailing slash (`middleware/slash.go`)
- `AddTrailingSlash`, `RemoveTrailingSlash` and `...WithConfig` (`:29-108`).
- Config: `RedirectCode` default 0 = **rewrite the request internally** instead of redirecting (`:68-77,137-146`); non-zero must be 300..308.
- Behaviour: keeps escaped segments; redirect targets sanitised against `//host` open redirect and control chars (`:153-190`). Must run in `Pre` to affect routing.

### 6.21 Static (`middleware/static.go`, `static_other.go`)
- `Static(root)`, `StaticWithConfig` (`:176`, `:183`); `DefaultStaticConfig` (`:160`).
- Config (`:24`): `Root` default `"."`; `Filesystem` default `Echo.Filesystem` (resolved lazily once); `Index` `"index.html"`; `HTML5` false (SPA fallback to index on router 404, `:300-311`); `Browse` false (HTML listing via `html/template`, `:355-388`); `IgnoreBase` false; `EnablePathUnescaping` false; `DisablePathUnescaping` deprecated and ignored (`:56-58`); `DirectoryListTemplate`.
- Behaviour: path taken from `RawPath` when present (no decoding by default); paths with `.`, `..` or empty segments are treated as missing (`:238-244`); a missing file calls `next`; `http.ServeContent` (Range, If-Modified-Since). Documented hazard: as a `Use` middleware it runs before route/group guards (`:165-175`, GHSA-5hp7-4fcm-57f9).

### 6.22 Router-level static (core, listed here for completeness)
- `Echo.Static/StaticFS/File/FileFS`, `Group.*`, `StaticDirectoryHandler(fs, disablePathUnescaping)`, `StaticFileHandler`, `MustSubFS`, `NewDefaultFS` (`echo.go:646-768,966-1018`, `group.go:150-185`). `Config.EnablePathUnescapingStaticFiles` default false (`echo.go:322-345`). Mount `prefix` registers `prefix/*` plus a `prefix` route that redirects to `prefix/` (`echo.go:664-688`, GHSA-76qj-xf66-r429). Unclean paths -> 404 (`echo.go:707-719`).

### 6.23 Not present as middleware
Not found in `middleware/`: JWT (separate module echo-jwt), Logger (removed), Timeout (removed), ETag, cache, idempotency, health check, favicon, expvar, session, i18n, request size for headers, IP allow/deny filter, `Forwarded` (RFC 7239) parsing, compression other than gzip. Grep: `ls labstack_echo/middleware/*.go` lists exactly the files above.

## 7. Auth

| feature | where | notes |
|---|---|---|
| Basic | `middleware/basic_auth.go` | §6.1 |
| API key / bearer | `middleware/key_auth.go` | §6.10; lookup from header/query/form/cookie/param |
| JWT | `labstack/echo-jwt` (README `:165`) | **not read from source**; docs inventory lists `JWT(key)`/`WithConfig` with `SigningKey`, `SigningMethod HS256`, `TokenLookup`, `ContextKey "user"`, 401/400 |
| Casbin (RBAC/ABAC) | `labstack_echo-contrib/casbin/casbin.go` | `Middleware(enforcer)` (`:99`), `MiddlewareWithConfig(Config)` (`:107`); Config (`:61`): `Enforcer` or `EnforceHandler(c, user)` (one required, else **panic**, `:108-110`), `UserGetter` default **basic-auth username without checking the password** (`:85-88`), `ErrorHandler(c, internal, proposedStatus)` default `NewHTTPError(status, internal.Error())` so the internal message reaches the client (`:89-91`); default enforce is `(user, URL.Path, Method)` on the raw path (`:121-123`); UserGetter error -> 403, enforcer error -> 500, deny -> 403 |
| OAuth / OIDC / PASETO / OPA | not found | `grep -rli 'oauth\|oidc\|paseto\|opa'` over both repos: no implementation |

## 8. Sessions and cookies

| feature | symbol | file:line | notes |
|---|---|---|---|
| session middleware | `session.Middleware(store)`, `session.MiddlewareWithConfig(Config{Skipper, Store})` | `labstack_echo-contrib/session/session.go:48`, `:56` | nil store -> **panic** (`:61-63`); only puts the `gorilla/sessions` `Store` into the context under `_session_store` (`:27,70`) |
| get session | `session.Get(name, c)` | `session.go:38` | returns `*sessions.Session`; the handler must call `sess.Save(c.Request(), c.Response())` itself; stores, signing and encryption come from gorilla/sessions + securecookie (dependency, `go.mod`), not this repo |
| flash | none in this repo | | gorilla/sessions `Flashes` only |
| cookies | `c.Cookie/SetCookie/Cookies` | `context.go:424-436` | no signed/encrypted cookie helper in core (`grep -rli 'securecookie\|Encrypt'` = nothing in echo) |

## 9. Security

| feature | where | defaults / notes |
|---|---|---|
| CSRF | §6.7 | Sec-Fetch-Site first, double-submit cookie fallback |
| CORS | §6.6 | origins mandatory, reflects request headers by default |
| security headers | §6.19 | XSS-Protection, nosniff, SAMEORIGIN only through `Secure()` |
| host authorization | none | `grep -rn 'AllowedHosts\|HostAuthorization'` = nothing; vhost handler only routes |
| real IP | `Echo.IPExtractor`; `ExtractIPDirect`, `ExtractIPFromXFFHeader(opts)`, `ExtractIPFromRealIPHeader(opts)`, `LegacyIPExtractor` | `ip.go:203-322`; default (nil) = direct peer, zone stripped (`context.go:231-239`, `ip.go:211-228`) |
| trust options | `TrustLoopback`, `TrustLinkLocal`, `TrustPrivateNet` (all **true** by default), `TrustIPRange(*net.IPNet)` | `ip.go:144-198`; XFF read right to left returning the first untrusted, any unparsable entry falls back to the direct peer (`ip.go:256-281`); Real-IP header used only if the peer is trusted (`ip.go:232-251`) |
| scheme | `Echo.SchemeExtractor`; `ExtractSchemeDirect`, `ExtractSchemeFromHeaders(opts)` (default), `LegacySchemeExtractor` | `scheme.go:16-134`; headers trusted only from loopback/link-local/private/unix-socket peers; `X-Forwarded-Proto` last value wins and excludes the other headers |
| body limits | `middleware.BodyLimit` | off by default; core JSON/XML decoders have no limit; multipart memory 32 MB then temp files (stdlib) |
| decompression bomb | `middleware.Decompress` | 100 MB default when used |
| server timeouts | `StartConfig.start` | `ReadTimeout: 30s` only; **no `ReadHeaderTimeout`, `WriteTimeout`, `IdleTimeout` or `MaxHeaderBytes`** set (`server.go:108-117`; comment cites gosec G112 but sets ReadTimeout); `BeforeServeFunc(*http.Server)` to change them (`server.go:58-60,138-143`) |
| TLS defaults | `StartConfig.StartTLS` | `MinVersion: TLS 1.2`, `NextProtos: ["h2"]` when `TLSConfig` nil (`server.go:88-94`) |
| path traversal | static handlers | dot/empty segments rejected, raw path by default (`echo.go:701-739`, `middleware/static.go:230-260`) |
| open redirect | `sanitizeURI` | `echo.go:1020-1031`, `middleware/slash.go:153-164` |
| JSONP | callback validation | `context.go:538-573` |
| security advisories | CHANGELOG | v5.4.4-v5.4.7 list GHSA fixes for proxy identity, static guards bypass, redirect host, rewrite after routing (`CHANGELOG.md:3-66`) |

## 10. Rate limiting, idempotency, circuit breaking, load shedding

- Rate limiting: §6.13 (in-memory token bucket per identifier; custom store interface).
- Idempotency keys: not found (`grep -rli idempoten` hits only comments about the QUERY method, `bind.go:157`, `echo.go:181`).
- Circuit breaker, bulkhead, load shedding, concurrency limit: not found (`grep -rli circuit` hits only a URL in a cors.go comment).
- Proxy retries: `ProxyConfig.RetryCount`/`RetryFilter` (§6.12).

## 11. Compression and caching

- Response gzip: §6.4. Request gzip: §6.8. No brotli/zstd/deflate.
- Response cache: not found (`grep -rli 'cache' middleware/*.go` hits only comments).
- ETag generation: not found (`ETag` appears only in an `echo.go:458` comment). Conditional requests only through `http.ServeContent` for files (`If-Modified-Since`, `If-None-Match` against a handler-set ETag, Range) (`context.go:754`, `middleware/static.go:351`).

## 12. Static files, uploads, ranges

- Static: §6.21, §6.22. Embedded FS via `StaticFS`/`MustSubFS` (`echo.go:656,1012`).
- Uploads: `c.FormFile`, `c.MultipartForm` (`context.go:408-421`); binding into `*multipart.FileHeader` fields (`bind.go:548-600`). No size or count limit beyond `FormParseMaxMemory` (memory threshold, not a cap) and an optional `BodyLimit`. `FormFile` closes the opened file and returns only the header (`context.go:409-414`).
- Ranges: via `http.ServeContent` only.

## 13. Realtime

- WebSocket: no server implementation (`grep -rli 'Upgrader'` hits only `middleware/proxy.go`). `c.IsWebSocket()` (`context.go:193`), `Response.Hijack` (`response.go:108`); docs cookbook uses gorilla/websocket or x/net/websocket. Proxy middleware forwards upgrades (§6.12).
- SSE: no helper (`grep -rli 'text/event-stream'` = nothing); `Response.Flush` plus `BeforeServeFunc` to zero `WriteTimeout`.
- Socket.IO, broadcast, pub/sub: not found.

## 14. Server and lifecycle

| feature | symbol | file:line | defaults / notes |
|---|---|---|---|
| engine | `net/http` | `server.go:108` | Echo is an `http.Handler` (`echo.go:859`) |
| demo start | `Echo.Start(address)` | `echo.go:906-911` | `signal.NotifyContext(SIGINT, SIGTERM)` then `StartConfig{Address}.Start` |
| StartConfig | `Address`, `HideBanner`, `HidePort`, `CertFilesystem`, `TLSConfig`, `Listener`, `ListenerNetwork` (default `"tcp"`, any `net.Listen` network so `unix` works), `ListenerAddrFunc`, `GracefulTimeout` (default 10 s; negative disables the shutdown goroutine), `OnShutdownError`, `BeforeServeFunc` | `server.go:26-61` | banner and address logged with the Echo slog logger (`server.go:144-150`); `http.Server.ErrorLog` bridged to slog at Error (`server.go:110`) |
| TLS | `StartConfig.StartTLS(ctx, h, cert, key any)` | `server.go:71-97` | cert/key as file path (read from `CertFilesystem`, default `os.DirFS(".")`) or `[]byte` |
| graceful shutdown | `gracefulShutdown` | `server.go:181-200` | on ctx cancel, `server.Shutdown` with timeout; error to `OnShutdownError` or logged |
| HTTP/2 | via TLS ALPN `h2` | `server.go:91` | no h2c (`grep -rli 'h2c'` = nothing); v4's `StartH2CServer` removed |
| HTTP/3 | not found | | |
| autocert | not in v5 source | `grep -rn autocert --include=*.go` = nothing | README `:56` still mentions autocert (cookbook uses `autocert.Manager` with a custom server) |
| prefork | not found | | |
| proxy protocol | not found | | |
| hooks | `OnAddRoute`, `BeforeServeFunc`, `ListenerAddrFunc`, `OnShutdownError`, `Response.Before/After` | see above | no OnStart/OnShutdown lifecycle hooks on Echo |

## 15. Observability

| feature | where | notes |
|---|---|---|
| app logger | `Echo.Logger *slog.Logger` | `New()` uses `slog.NewJSONHandler(os.Stdout, nil)` (`echo.go:403`); the `Config.Logger` comment says "TextHandler" (`echo.go:262`), the code is JSON |
| access log | `middleware.RequestLogger` | §6.17 |
| request id | `middleware.RequestID` | §6.16 |
| body dump | `middleware.BodyDump` | §6.2 |
| Prometheus (contrib, deprecated) | `labstack_echo-contrib/echoprometheus/prometheus.go` | `NewMiddleware(subsystem)`, `NewMiddlewareWithConfig` (panics), `MiddlewareConfig.ToMiddleware` (`:146-313`); config (`:45`): `Namespace`, `Subsystem` default `echo`, `LabelFuncs`, `HistogramOptsFunc`, `CounterOptsFunc`, `Registerer` default `prometheus.DefaultRegisterer`, `BeforeNext`, `AfterNext`, `DoNotUseRequestPathFor404` false, `StatusCodeResolver` default `helpers.DefaultStatusResolver`; metrics `requests_total`, `request_duration_seconds` (DefBuckets), `response_size_bytes`, `request_size_bytes` (1KB..10MB buckets); labels `code, method, host, url`; **`host` is the client-sent Host header and `url` is the raw request path for unmatched routes**, both unbounded label cardinality by default (`:270-283`); request size is approximate from headers + Content-Length (`:359-381`); `NewHandler`/`NewHandlerWithConfig{Gatherer}` (`:122-141`); `RunPushGatewayGatherer(ctx, PushGatewayConfig{PushGatewayURL, PushInterval 1m, Gatherer, ErrorHandler, ClientTransport})` (`:401`); `WriteGatheredMetrics` (`:460`). README says it moved to `labstack/echo-prometheus` (not read) |
| Jaeger / OpenTracing (contrib, deprecated) | `labstack_echo-contrib/jaegertracing/jaegertracing.go` | `New(e, skipper) io.Closer` builds a Jaeger tracer from env with const sampler 1 and `LogSpans: true`, sets it global, `e.Use`s the middleware; panics on config error (`:97-125`); `Trace(tracer)`, `TraceWithConfig(TraceConfig{Skipper, Tracer (required, panic), ComponentName "echo/v5", IsBodyDump false, LimitHTTPBody true, LimitSize 60000, OperationNameFunc "HTTP <method> URL: <route path>"})` (`:54-155`); extracts/injects OpenTracing headers; tags client IP and `X-Request-Id` (or a random id); with IsBodyDump the request body is read fully with `io.ReadAll` (no cap, `:192-203`). **The middleware always returns nil (`:247`, comment refers to v4's `ctx.Error`), so a handler error is never passed to the error handler and the client gets an empty 200**. Helpers `TraceFunction` (reflect call, panics on arity mismatch), `CreateChildSpan`, `NewTracedRequest` (`:292-364`) |
| Zipkin (contrib, deprecated) | `labstack_echo-contrib/zipkintracing/tracing.go` | `TraceServer(tracer)`, `TraceServerWithConfig(TraceServerConfig{Skipper, Tracer, SpanTags})`, `TraceProxy`, `TraceProxyWithConfig`, `TraceFunc`, `StartChildSpan`, `DoHTTP` (`:56-182`); B3 extract/inject. Calls the global error handler itself and returns nil (`:153-155,167`). It creates `NewResponseWriter(c.Response())` but never installs it with `c.SetResponse`, so `nrw.Status()` is always 0 and every span is tagged `http.status_code=0` with no error tag (`:152-166`). `WithConfig` with a nil `Skipper` panics on the first request (no default applied, `:89-92,138-141`) |
| OpenTelemetry | `labstack/echo-otel` (README `:167`) | not read from source |
| pprof (contrib) | `pprof.Register(e, prefix...)` | `labstack_echo-contrib/pprof/pprof.go:26-44`; default prefix `/debug/pprof`; registers index, allocs, block, cmdline, goroutine, heap, mutex, profile, symbol (GET+POST), threadcreate, trace; **no auth** |
| expvar, health checks, monitor | not found | `grep -rli 'expvar\|healthz\|HealthCheck'` = nothing |

## 16. Testing support

| feature | symbol | file:line | notes |
|---|---|---|---|
| test context builder | `echotest.ContextConfig{Request, Response, QueryValues, Headers, PathValues, RouteInfo, FormValues, MultipartForm, JSONBody}` | `labstack_echo/echotest/context.go:20-59` | body options mutually exclusive; sets Content-Type and POST when the default request is used |
| to context | `ToContext(t)`, `ToContextRecorder(t)` | `echotest/context.go:75-81` | uses `echo.NewContext(req, rec, echo.New())` |
| serve one handler | `ServeWithHandler(t, handler, opts...)` | `echotest/context.go:167` | runs a handler (and error handler) against a recorder |
| multipart | `MultipartForm{Fields, Files}`, `MultipartFormFile{Fieldname, Filename, Content}` | `echotest/context.go:62-72` | |
| fixtures | `LoadBytes(t, name, opts...)`, `TrimNewlineEnd` | `echotest/reader.go:16,26` | |
| in-memory server | none | | tests use `httptest` against `e.ServeHTTP`; no in-memory listener |

## 17. Storage, cache backends, database

Not found in either repo (`grep -rli 'database/sql\|redis\|memcache'` over both: no implementation). Only `RateLimiterMemoryStore` (§6.13) and gorilla session stores via dependency.

## 18. Jobs, queues, cron, pub/sub, events

Not found (`grep -rli 'cron\|schedul\|queue\|pubsub'` over both repos: no implementation). `RunPushGatewayGatherer` is the only background loop (`echoprometheus/prometheus.go:401`).

## 19. OpenAPI / docs / Swagger

Not found. `grep -rli 'openapi\|swagger'` hits only a comment in `bind.go:377` ("weird OpenAPI generators") and the `format` tag names borrowed from OpenAPI (`bind.go:25-33`). No route metadata beyond `RouteInfo{Name, Method, Path, Parameters}`.

## 20. Config, env, i18n, CLI, codegen, misc

- Config/env loading: not found in echo (only jaegertracing reads Jaeger env vars via `cfg.FromEnv()`, `jaegertracing.go:110`).
- i18n: not found (`grep -rli 'i18n\|locale'` = nothing).
- CLI / codegen: not found.
- Size constants `KB`, `MB`, `GB`, `TB`, `PB`, `EB` (`middleware/util.go:16-30`).
- `HandlerName(h)` via `runtime.FuncForPC` (`route.go:112`).
- `llms.txt` / `llms-full.txt` and `CLAUDE.md` ship in the repo root (agent-facing docs).

## Notable design traits

- **The pooled `*Context` is the handler's argument.** `serveHTTP` gets it from a `sync.Pool` and puts it back with `defer` (`echo.go:865-866`); a goroutine that keeps `c` sees another request's data. The path-values slice, the store map and a `delayedStatusWriter` are reused inside it (`context.go:84,146-156`).
- **Panics are not recovered by default.** No `recover` in `serveHTTP`; `Recover` is opt-in and does not log, it returns a `PanicStackError` whose message contains the stack of all goroutines by default (`recover.go:77-81,97`).
- **The default error handler does not log** and hides the wrapped error: a bind error becomes `{"message":"Bad Request"}` with no field name (`echo.go:469,492-503`); only `ValueBinder`/generic helpers produce a `{"field","message"}` body via `BindingError.MarshalJSON` (`binder.go:98`).
- **Duplicate route registration silently overwrites**: `New()` sets `AllowOverwritingRoute: true` (`echo.go:413-415`); group `Use` also silently replaces NotFound routes on its prefix (`group.go:48-53`).
- **No limits on by default**: no body limit, the JSON and XML decoders read the whole body (`json.go:56`, `bind.go:89`), and `StartConfig` sets only `ReadTimeout: 30s`, leaving `ReadHeaderTimeout`, `WriteTimeout`, `IdleTimeout`, `MaxHeaderBytes` at net/http defaults (`server.go:108-117`).
- **Trust defaults are safe in v5**: `RealIP` is the direct peer unless an extractor is set; scheme headers are trusted only from private/loopback/unix peers (`context.go:231-239`, `scheme.go:72-98`). v4 trusted XFF by default.
- **Empty means zero**: an empty query/form value binds to 0/false with no error, both in the struct binder (`bind.go:504-546`) and the generic helpers (`binder_generic.go:51-56`); JSON unknown fields are accepted.
- **Body binding is skipped silently when `Content-Length` is 0** and query params are not bound for POST/PUT/PATCH (`bind.go:79-81,157-164`).
- **Every middleware config is validated at construction**: `ToMiddleware()` returns an error and `XxxWithConfig` panics (`middleware.go:139-145`), e.g. CORS without origins, `*` with credentials, CSRF bad TokenLookup. But some mistakes are silent: unknown extractor source names are dropped (`extractor.go:96-111`), `SecureWithConfig` does not apply defaults to zero fields (`secure.go:101-105`), `BodyLimit(0)` means zero bytes.
- **KeyAuth's comments say 400 for a missing key, the code returns 401** (`key_auth.go:106,121,200`), and an ErrorHandler that returns nil without `ContinueOnIgnoredError` produces an empty 200 (`key_auth.go:192-198`).
- **Many security fixes are path-shape fixes**: dot/empty segments, raw vs decoded path, `prefix/*` vs `prefix*`, rewrite-after-routing (CHANGELOG v5.4.4-v5.4.7). Static middleware on `Use` runs before route guards (`middleware/static.go:165-175`).
- **ContextTimeout only sets a deadline**; nothing stops a handler that ignores `ctx.Done()` (`context_timeout.go:60-63`).
- **Gzip compresses every content type** above `MinLength` (default 0) and sniffs Content-Type; only gzip exists (`compress.go:176-206`).
- **CSRF combines Fetch Metadata with an unsigned double-submit cookie** whose defaults are not Secure, not HttpOnly, no SameSite attribute (`csrf.go:105-113,230-245`).
- **echo-contrib tracing middlewares swallow handler errors**: jaegertracing returns nil without calling the error handler (`jaegertracing.go:229-247`); zipkintracing never installs its status-recording writer, so status is always 0 (`zipkintracing/tracing.go:152-166`).
- **echoprometheus labels by client Host and by raw path on 404**, an unbounded cardinality by default (`prometheus.go:270-283`).
- **pprof routes are registered without any guard** (`pprof/pprof.go:26-44`); Casbin's default user is the basic-auth username without password check (`casbin.go:85-88`) and its default error handler returns the internal error message to the client (`casbin.go:89-91`).
- **Rate limiter memory store is one mutex over an unbounded map**, swept inline every ExpiresIn (3 min) (`rate_limiter.go:269-314`); it sets `X-RateLimit-*` and `Retry-After` only via `AllowContext`.
- **Extension points are interfaces**: `Router`, `Binder`, `JSONSerializer`, `Renderer`, `Validator`, `IPExtractor`, `SchemeExtractor`, `HTTPErrorHandler`, `OnAddRoute`, `RateLimiterStore`, `ProxyBalancer`; but `Decompressor` has an unexported method and cannot be implemented outside the package (`decompress.go:36-38`).

## Docs-claimed but not in source

- `?pretty` query parameter making XML/JSON pretty: not in v5 source (`grep -rn '"pretty"'` = nothing).
- `Response.After` "does not run if Content-Length unknown": the source runs `afterFuncs` after every `Write` call with no Content-Length check (`response.go:69-81`).
- KeyAuth "400 missing": the code answers 401 for a missing key (`key_auth.go:106,200`).
- JWT middleware fields and 400/401 statuses: in `labstack/echo-jwt`, not cloned, not verified.
- OpenTelemetry middleware (`echo-otel`) and `echo-prometheus` repository: not cloned, not verified; only contrib's deprecated `echoprometheus` was read.
- Redis/Valkey rate limiter store: Echo Pro, not in source.
- Session API names `NewSessionMiddleware(store)` / `GetSession(c, name)`: source names are `session.Middleware(store)` / `session.Get(name, c)` (`session/session.go:38,48`). Casbin `NewCasbinMiddleware(enforcer, userGetter)` is a docs example; source is `casbin.Middleware(enforcer)` / `MiddlewareWithConfig(Config{...UserGetter})`.
- v4-only items listed by the docs are absent from v5: `Echo.Host`, `Echo.Reverse/URI/URL`, `Echo.Routers`, `GetPath`, `c.Error`, `StartAutoTLS`, `StartH2CServer`, `Echo.Server/TLSServer/Listener/AutoTLSManager/DisableHTTP2/Debug/HideBanner` fields, `SetInternal/WithInternal`, the large `ErrXxx` set (v5 has 12), `middleware.Logger`, `middleware.Timeout`.
- Auto TLS via autocert: no autocert code in v5 (only README text `README.md:56`); it is a cookbook pattern with a custom `http.Server`/`TLSConfig`.
- ROADMAP lists "Automatic HEAD for GET routes" and "rate limiter response metadata" as under consideration (`ROADMAP.md`), but both exist already (`RouterConfig.AutoHandleHEAD`, `RateLimiterStoreContext`).

## In source but not in the docs inventory

- Group middleware auto-registers `RouteNotFound` catch-alls for `prefix` and `prefix/*` and `Config.NoGroupAutoRegister404Routes` turns it off (`group.go:35-54`, `echo.go:347-351`).
- `New()` defaults `AllowOverwritingRoute: true` (`echo.go:413-415`).
- Inline verb routes `/:id\:cancel` and escaped colons (`route_path.go`, `router.go:1066-1137`).
- `PROPFIND` and `REPORT` method constants with router slots (`echo.go:178-180`).
- Automatic OPTIONS answer: 204 with `Allow` for any path that has routes (`router.go:902-910,1177-1179`).
- `DefaultRouter.Remove` and the `Router.Remove` contract (`router.go:391`).
- Binder details: `format` tag for time fields, map destinations, case-insensitive key fallback, multipart file fields, `UnmarshalParams([]string)` multi-value unmarshaler, query bound only for GET/DELETE/HEAD/QUERY, zero-Content-Length skip (`bind.go`).
- JSON decoding into a pooled buffer with a 64 KiB return cap and full-body read (`json.go:15-66`).
- `ResolveResponseStatus`, `StatusCode(err)` helpers (`httperror.go:50-101`); `DefaultHTTPErrorHandler(exposeError)` parameter and representation-header clearing (`echo.go:460-524`).
- `Response` passes 1xx through and `Flush` panics when unsupported (`response.go:55-101`).
- `StartConfig` server defaults: `ReadTimeout 30s` only, TLS 1.2 minimum, `h2` ALPN, `GracefulTimeout < 0` disables shutdown handling (`server.go:88-163`).
- `Config.EnablePathUnescapingStaticFiles` and `StaticConfig.EnablePathUnescaping` replacing `DisablePathUnescaping` (`echo.go:322-345`, `middleware/static.go:56-80`).
- Middleware: `MiddlewareConfigurator.ToMiddleware()` on every config; `CreateExtractors` exported with a cap of 20 values; `PanicStackError`; Recover re-panics `http.ErrAbortHandler`; `CSRFUsingSecFetchSite`; Proxy `StatusCodeContextCanceled = 499`, `ws`/`wss` target mapping and `Forwarded` removal; Gzip passthrough for pre-encoded responses and `Push`; MethodOverride refusal of safe-method targets; trailing-slash middleware rewrites internally unless `RedirectCode` is set; `RateLimiterStoreContext` and `X-RateLimit-*` headers.
- `echotest.ContextConfig` fields `Request`, `Response`, `QueryValues`, `FormValues`, `RouteInfo`; `echotest.TrimNewlineEnd`.
- contrib: casbin `EnforceHandler` and `ErrorHandler(c, internal, proposedStatus)`; echoprometheus `StatusCodeResolver`, `WriteGatheredMetrics`; jaegertracing `New(e, skipper)` from env, `TraceFunction`, `CreateChildSpan`, `NewTracedRequest`; zipkintracing `NewResponseWriter`/`ResponseWriter` interface; the error-swallowing and status-0 behaviours of the two tracing middlewares.
