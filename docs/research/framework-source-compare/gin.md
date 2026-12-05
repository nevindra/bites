# Gin and gin-contrib: source inventory

- **Gin**: `src/gin-gonic_gin`, commit `eb4d4b52e5a0cf794e915ac2a62f0b0e3c631fa8` (2026-11-28, "build(deps): upgrade golang.org/x/net to v0.60.0 (#4881)"), nearest tag v1.12.0 (`version.go:8` says `v1.12.0`). The clone is shallow (grafted), so what is post-tag cannot be proven from history; items marked **(HEAD, not in CHANGELOG v1.12.0)** are in the source and absent from the v1.12.0 section of `CHANGELOG.md` (lines 3-51; checked with `grep -nE 'PDF|Scheme\(|ReadHeaderTimeout|MethodQuery|QUERY method|MaxBytesError|time_location|unixnano' CHANGELOG.md`, no hit in any section; the only case-insensitive "query" hits in v1.12.0 are about query strings).
- **gin-contrib** (21 repos, all shallow clones under `src/gin-contrib/`, SHA and `git describe` tag):

| repo | SHA | tag |
|---|---|---|
| authz | e02e28c621e55af5376013c5ece67e5c63c22bf9 | v1.0.11 |
| brotli | 1d7c8ad3ae58d37ca19cf0202c4b8ab4ac34960c | none; the repo holds only README.md, LICENSE, .gitignore (no Go code) |
| cache | b2b3b2daee7b30cefe416e2ab861f22c8f76f638 | v1.4.9 |
| cors | b319528e17fbba27d478c594322ca377cfeb3080 | v1.7.11 |
| expvar | ddc7fbd457da3b8ebe433ab020b52d2db65b0e12 | v1.0.8 |
| graceful | 2f864235d20bfbab0414231fa9b5c91dfa5957a3 | v1.2.5 |
| gzip | 97f40e44ed21780a1fed3d9485ca648fe16d6623 | v1.2.10 |
| httpsign | 4df65dd7a99e525f34bd7e9f83854b5490f71a2c | v1.0.8 |
| i18n | 244a35f2cad7e1c9882e7575c7e6957144bc7131 | v1.3.4 |
| location | ffe130dea780d08f0125465253a6ebaa3ad18f99 | v2.0.5 |
| logger | a11a0c0d3354b774b604fd4866c39b7df63de964 | v1.2.12 |
| multitemplate | aa90bbdc0468deff3fb028089e259550d847f116 | v1.1.6 |
| pprof | 0ec6175f88c5eba36722f1a0b835ddf8765be315 | v1.5.8 |
| requestid | 1195ee8f1b08fd1a6cfaed8bbec208ae73c65c22 | v1.0.10 |
| secure | 4a51c4dd741ff09a225cadafbe26c5990e829f0b | v1.1.7 |
| sessions | 8398d5185416f80016a6077d36209ae87d20eb07 | v1.1.4 |
| slog | 09b58ba590dc98222673a64847a6039e5e785ae7 | v1.2.5 |
| sse | d46b0135fe1f894e3642b7432e9e047de676218e | v1.2.1 |
| static | 643cb0f54085f9d9e8ca47ced1bf9efaeb5fe61d | v1.1.10 |
| timeout | 7c3ca0f8324b614d98856b3cbf3992c2e381eb9d | v1.2.5 |
| zap | e180e9e8d383835fcbdd6af3e98d3c05eca55c7e | v1.1.11 |

- **Date read**: 2026-12-05. Read only (grep, sed, cat); nothing built or run.
- **Docs checklist**: `docs/research/framework-gap/gin.md` (docs-based inventory of 2026-11-03).

## Exported-symbol counts

Command: `grep -rn --include='*.go' --exclude='*_test.go' -E '^func [A-Z]|^func \([^)]*\) [A-Z]|^type [A-Z]'`. The regex also counts exported methods on unexported receivers (for example every `Render`/`WriteContentType` of the render types and the `Bind`/`Name` methods of unexported binders), so it measures surface lines, not distinct reachable names.

| scope | count |
|---|---|
| Gin root package `gin` (`*.go` at repo root) | 271 |
| `binding/` | 55 |
| `render/` | 64 |
| `codec/json/` | 23 |
| `ginS/` (global-engine facade) | 26 |
| `internal/` (bytesconv, fs) | 4 |
| **Gin total excluding testdata** | **443** |
| `testdata/protoexample` (generated protobuf, not API) | 25 (468 with it) |
| authz | 5 |
| brotli | 0 (no `.go` file: `find gin-contrib/brotli -name '*.go'` is empty) |
| cache | 59 |
| cors | 8 |
| expvar | 1 |
| graceful | 25 |
| gzip | 29 |
| httpsign | 25 |
| i18n | 23 |
| location | 6 |
| logger | 20 |
| multitemplate | 32 |
| pprof | 2 |
| requestid | 7 |
| secure | 3 |
| sessions | 60 (15 files incl. 9 stores, mongo having two, and `tester/`) |
| slog | 22 |
| sse | 6 |
| static | 7 |
| timeout | 18 |
| zap | 8 |
| **gin-contrib total** | **366** |

Core dependencies (`gin-gonic_gin/go.mod`): bytedance/sonic, gin-contrib/sse, go-playground/validator/v10, goccy/go-json, goccy/go-yaml, json-iterator/go, mattn/go-isatty, pelletier/go-toml/v2, **quic-go/quic-go** (for `RunQUIC`), ugorji/go/codec (msgpack), **go.mongodb.org/mongo-driver/v2** (BSON), golang.org/x/net (h2c), google.golang.org/protobuf. All of them are linked into every Gin binary except msgpack under the `nomsgpack` tag (`binding/binding.go:5`, `binding/binding_nomsgpack.go`).

---

## 1. Routing

| feature | symbol | file:line | options and defaults | behaviour notes |
|---|---|---|---|---|
| Router | radix tree per method (`methodTrees`, `node`) | `gin-gonic_gin/tree.go:1-3` (copyright Julien Schmidt, httprouter BSD licence), `tree.go:45-110` | one tree per HTTP method, appended on first route of that method (`gin.go:394-399`) | httprouter-derived: node types `static`, `root`, `param`, `catchAll` (`tree.go:92-97`); children ordered by priority (`incrementChildPrio`, `tree.go:111`); backtracking via `skippedNodes` so a static and a param child can coexist (`tree.go:407-418`). |
| Method shortcuts | `GET POST PUT PATCH DELETE OPTIONS HEAD`, `Handle`, `Any`, `Match` | `routergroup.go:129-197` | `Handle` panics unless the method matches `^[A-Z]+$` (`routergroup.go:130`) | `Any` registers GET, POST, PUT, PATCH, HEAD, OPTIONS, DELETE, CONNECT, TRACE and QUERY (`routergroup.go:24-28`). |
| QUERY method **(HEAD, not in CHANGELOG v1.12.0)** | `MethodQuery`, `RouterGroup.QUERY`, `IQueryRoutes` | `routergroup.go:17`, `:176`, `:70-72` | n/a | RFC 10008 QUERY; kept out of `IRoutes` so external implementers do not break; type-assert to `IQueryRoutes`. |
| Path params | `:name` | `tree.go:253-287` (`findWildcard`), `tree.go:500-530` | one wildcard per segment; empty name panics (`tree.go:298-304`) | value is a substring of the request path; optionally `url.QueryUnescape`d when `UseRawPath`/`UseEscapedPath` and `UnescapePathValues` (`tree.go:520-523`, `:573-575`). Unescape errors are ignored silently (raw value kept). |
| Catch-all | `*name` | `tree.go:340-365` | only at end of path, must follow `/` (panics `tree.go:345`, `:353`, `:363`) | value includes the leading slash (`context.go:504-511` doc). |
| Escaped colon | `\:` in a pattern | `tree.go:253-265`, `gin.go:526-544` | invalid escapes panic (`tree.go:262`) | literal colon; the tree is rewritten once at first `ServeHTTP` (`updateRouteTrees`, `gin.go:692-694`) or in `Run`. |
| Conflict detection | panics at registration | `tree.go:230` (wildcard conflict), `tree.go:243` (duplicate handlers) | always on | panic message names the new path, the conflicting wildcard and the existing prefix. Registration errors are panics, never collected. |
| Param types / regex constraints | not found | `grep -n 'regexp' tree.go` empty | none | params are untyped strings; no constraint syntax. |
| Groups | `RouterGroup.Group(prefix, handlers...)`, `Use`, `BasePath` | `routergroup.go:76-107` | n/a | group handlers are copied into each route's chain at registration (`combineHandlers`, `routergroup.go:277-284`). A chain may hold at most 62 handlers: `assert1(finalSize < int(abortIndex))` with `abortIndex = math.MaxInt8 >> 1` = 63 (`routergroup.go:279`, `context.go:57`). |
| Middleware attached after routes | `Engine.Use` | `gin.go:363-368` | n/a | `Use` appends to the group's slice; routes already registered keep their copied chain, so late `Use` silently does not apply to them (except NoRoute/NoMethod chains, which are rebuilt). |
| Mount / sub-apps | not found | `grep -rn --include='*.go' --exclude='*_test.go' -E 'Mount' gin-gonic_gin` empty | none | use `gin.WrapH(handler)` (`utils.go:55`) on a catch-all route. |
| Host routing | not found | `grep -rliE 'Host\(|hostRouting|subdomain'` gin core empty (contrib hits are cors/secure/location reading `Request.Host`) | none | |
| Route naming / reverse URL | not found | `grep -rnE 'Reverse|URLFor|reverse'` hits only comments (`gin.go:518` "reverse order", `context.go:1073` "reverse proxies") | none | |
| Route listing | `Engine.Routes()` → `RoutesInfo{Method, Path, Handler, HandlerFunc}` | `gin.go:74-83`, `gin.go:413-435` | n/a | handler name from `runtime.FuncForPC` (`utils.go:132`). |
| Debug route print | `DebugPrintRouteFunc` | `debug.go:27`, `debug.go:32` | prints `[GIN-debug]` lines in debug mode only | |
| Matched pattern | `Context.FullPath()` | `context.go:186` | empty for not-found | |
| 404 | `Engine.NoRoute(handlers...)` | `gin.go:349-352`, `gin.go:787-808` | body `404 page not found`, `text/plain` (`gin.go:40`, `:800`) | global middleware runs for 404 (`allNoRoute = combineHandlers(noRoute)`); default body written only if handlers did not write and status still 404. |
| 405 | `Engine.HandleMethodNotAllowed`, `NoMethod` | `gin.go:130`, `gin.go:355-358`, `gin.go:767-785` | **off by default** (`gin.go:226`) | when on: probes every other method tree, sets `Allow`, body `405 method not allowed`. When off, a wrong method is a 404. |
| Trailing slash | `RedirectTrailingSlash` | `gin.go:111`, `gin.go:756-758`, `gin.go:810-824` | **on** (`gin.go:224`); 301 for GET, 307 otherwise (`gin.go:854-857`) | honours client-sent `X-Forwarded-Prefix`, sanitised to `[A-Za-z0-9/-]` and de-duplicated slashes (`gin.go:813-818`, `:828-835`). |
| Fixed path / case-insensitive redirect | `RedirectFixedPath` | `gin.go:122`, `gin.go:837-847`, `tree.go:678` | off | cleans `..`/`//` then case-insensitive lookup, then redirect. Routing itself is case-sensitive. |
| Extra slashes | `RemoveExtraSlash` | `gin.go:160`, `gin.go:732-734` | off | `cleanPath` before lookup (`path.go:23`). |
| Raw / escaped path | `UseRawPath`, `UseEscapedPath`, `UnescapePathValues` | `gin.go:147-156`, `gin.go:724-730` | false, false, true | `UseEscapedPath` (1.12) overrides `UseRawPath`. |
| HEAD auto from GET | not found | `handleHTTPRequest` matches only the method's tree (`gin.go:737-765`) | none | HEAD needs its own route (`StaticFile`/`StaticFS` register both, `routergroup.go:221-222`, `:244-245`). |
| OPTIONS auto | not found | same | none | no automatic `Allow` answer for OPTIONS. |
| Internal re-dispatch | `Engine.HandleContext(c)` | `gin.go:709-717` | n/a | resets the context and re-routes on the rewritten `c.Request.URL.Path`; doc warns about loops. |
| Global singleton | package `ginS` | `ginS/gins.go:15` | `sync.OnceValue(gin.Default)` | 26 package-level funcs mirroring Engine methods (GET, POST, Run, ...). |

## 2. Context / handler model

| feature | symbol | file:line | options and defaults | behaviour notes |
|---|---|---|---|---|
| Handler signature | `type HandlerFunc func(*Context)` | `gin.go:58` | n/a | no return value; the response is written through the context. Middleware and handlers share the type; chain is `HandlersChain` (`gin.go:64`). |
| Context struct | `Context{Request, Writer, Params, Keys, Errors, Accepted, ...}` | `context.go:61-96` | n/a | exported mutable fields; `Keys map[any]any` guarded by an `RWMutex` (`context.go:73-77`). |
| **Pooling** | `Engine.pool sync.Pool` | `gin.go:196`, `gin.go:243-245`, `gin.go:696-703` | always on | `ServeHTTP` does `pool.Get()`, resets, runs the chain, then `pool.Put(c)`. **The pooled `*gin.Context` is the value every handler receives.** Retaining it past the handler (goroutine, closure) reads a context that may already serve another request. Nothing prevents it. |
| Reset | `Context.reset` | `context.go:103-118` | n/a | truncates `Params`, `Errors`, internal params and skippedNodes slices in place (backing arrays reused); sets `Keys = nil`, `Accepted = nil`, caches nil. |
| Copy for goroutines | `Context.Copy()` | `context.go:122-156` | n/a | new `Context` with `Request` **shared** (same pointer), writer detached (`ResponseWriter = nil`), `index = abortIndex`, `Keys` shallow-cloned (`maps.Clone`), Params/Errors/Accepted copied. Doc: "This has to be used when the context has to be passed to a goroutine." |
| Flow | `Next`, `Abort`, `IsAborted`, `AbortWithStatus`, `AbortWithStatusJSON`, `AbortWithStatusPureJSON`, `AbortWithError` | `context.go:197-252` | n/a | `Abort` sets index to 63; does not stop the current handler. `AbortWithStatus` writes the header immediately with no body (`context.go:222-226`). |
| Locals | `Set`, `Get`, `MustGet` (panics), `Delete`, typed getters `GetString`…`GetStringMapStringSlice` (generic `getTyped`) | `context.go:285-495` | n/a | keys are `any`; typed getters return the zero value on a missing key or a wrong type, silently (`res, _ = val.(T)`, `context.go:312-318`). |
| Handler identity | `HandlerName`, `HandlerNames`, `Handler` | `context.go:158-181` | | |
| context.Context | `Deadline`, `Done`, `Err`, `Value` | `context.go:1494-1543` | **`ContextWithFallback` false** (`gin.go:186`) | with the default, `Done()` returns nil, `Err()` nil and `Deadline()` none: a `*gin.Context` passed as `context.Context` is never cancelled when the client goes away. `Value` answers `ContextRequestKey` → `*http.Request`, `ContextKey` → the `*Context` itself, string keys from `Keys`, then falls back only if enabled (`context.go:1527-1543`). |
| Request metadata | `ClientIP`, `RemoteIP`, `ContentType`, `IsWebsocket`, `Scheme` **(HEAD, not in CHANGELOG v1.12.0)**, `GetHeader`, `GetRawData`, `Cookie` | `context.go:997-1199` | | `Scheme()` returns https when TLS, else **trusts `X-Forwarded-Proto`, `X-Forwarded-Protocol`, `X-Forwarded-Ssl: on`, `X-Url-Scheme` from any client** with no trusted-proxy check (`context.go:1077-1097`). `GetRawData` is `io.ReadAll` with no cap (`context.go:1143-1148`). |
| Test-only param add | `AddParam` | `context.go:521` | | appends a Param. |
| `http.Handler` adapters | `WrapF`, `WrapH` | `utils.go:48-59` | | pass `c.Writer` and `c.Request`. |
| Bind middleware | `gin.Bind(val)` | `utils.go:30-45` | panics if `val` is a pointer | per request `reflect.New(type)`, `c.Bind` (aborts 400 on error), stores under `BindKey` (`utils.go:20`). |

## 3. Request binding and validation

### Validator wiring

- `binding.Validator StructValidator = &defaultValidator{}` (`binding/binding.go:72`); `StructValidator{ValidateStruct(any) error; Engine() any}` (`binding/binding.go:55-67`).
- `defaultValidator` lazily builds `validator.New()` from **go-playground/validator/v10** (v10.30.3 in go.mod) and calls `SetTagName("binding")` once (`binding/default_validator.go:93-98`). So rules live in the `binding:"..."` tag, not `validate:`.
- Validation walks pointers, structs, and slices/arrays element by element, returning `SliceValidationError` (`binding/default_validator.go:21-76`); other kinds are skipped silently.
- Customisation: `binding.Validator.Engine().(*validator.Validate)` to `RegisterValidation`, `RegisterStructValidation`, `RegisterTagNameFunc` (`default_validator.go:88-91`). No `RegisterTagNameFunc` is set by default, so validator error messages name **Go struct field names** (`Key: 'T.Field' Error:Field validation for 'Field' failed on the 'required' tag`), not the json/form/query names the client sent.
- `gin.DisableBindValidation()` sets `binding.Validator = nil` (`mode.go:81-83`); then `validate()` returns nil (`binding/binding.go:122-127`).
- **Binders that skip validation**: protobuf (`binding/protobuf.go:29-39`, comment says gen-proto structs cannot carry `binding:` tags), BSON (`binding/bson.go:28`, returns `bson.Unmarshal` directly), Plain (`binding/plain.go:31-50`, no `validate` call).

### Binders

| source | binder var | file:line | decoder | notes |
|---|---|---|---|---|
| auto | `binding.Default(method, contentType)` | `binding/binding.go:95-120` | GET → `Form`; else by exact Content-Type (parameters stripped by `filterFlags`, `utils.go:92`) | **unknown Content-Type falls through to `Form`** (`binding.go:117-118`); no 415. |
| JSON | `JSON` | `binding/json.go:44-55` | `codec/json.API.NewDecoder` | `EnableDecoderUseNumber`, `EnableDecoderDisallowUnknownFields` package globals, both false (`json.go:19`, `:25`); **unknown fields accepted by default**; one `Decode` call so trailing data is ignored; no size cap. |
| XML | `XML` | `binding/xml.go:28` | `encoding/xml` | |
| YAML | `YAML` | `binding/yaml.go:29` | goccy/go-yaml | |
| TOML | `TOML` | `binding/toml.go:29` | pelletier/go-toml/v2 | |
| Protobuf | `ProtoBuf` | `binding/protobuf.go:29` | `proto.Unmarshal` after `io.ReadAll` | obj must be `proto.Message`; no validation. |
| MsgPack | `MsgPack` | `binding/msgpack.go:31` | ugorji `MsgpackHandle` | removed by `nomsgpack` tag. |
| BSON | `BSON` | `binding/bson.go:28` | mongo-driver/v2 `bson.Unmarshal` after `io.ReadAll` | no validation. |
| Plain | `Plain` | `binding/plain.go:31-50` | `io.ReadAll` | into `string` (zero-copy `BytesToString` of the freshly read slice, `plain.go:46`) or `[]byte`. |
| Form (query + body) | `Form` | `binding/form.go:24-37` | `req.ParseForm` + `ParseMultipartForm(defaultMemory)` | **`defaultMemory = 32 << 20` is a binding-package constant (`form.go:12`), independent of `Engine.MaxMultipartMemory`**. |
| Form POST only | `FormPost` | `binding/form.go:41` | `req.PostForm` | |
| Multipart | `FormMultipart` | `binding/form.go:55-62` | `ParseMultipartForm(defaultMemory)` | files into `*multipart.FileHeader`, `multipart.FileHeader`, `[]*multipart.FileHeader` or fixed arrays (length must match, `ErrMultiFileHeaderLenInvalid`) (`binding/multipart_form_mapping.go:20-70`). |
| Query only | `Query` | `binding/query.go:15` | `req.URL.Query()` | |
| Header | `Header` | `binding/header.go:19-37` | `header:"name"` canonicalised with `textproto.CanonicalMIMEHeaderKey` | missing headers leave zero values. |
| URI | `Uri` (`BindingUri`) | `binding/uri.go:13`, `context.go:929-936` | `uri:"name"` from `c.Params` | |
| Custom tag | `binding.MapFormWithTag(ptr, form, tag)` | `binding/form_mapping.go:40` | | for user-defined `Binding` implementations (`Binding{Name, Bind}`, `BindingBody{BindBody}`, `binding/binding.go:32-49`). |

### Struct-tag mapping (`binding/form_mapping.go`)

- Tag name per source: `form`, `uri`, `header`; `-` skips (`form_mapping.go:85`).
- **Untagged exported fields bind by Go field name** (`tagValue = field.Name`, `form_mapping.go:153`), silently.
- Options after the name: `default=<v>` (for slices `;`-separated converted to `,`, `form_mapping.go:163-172`), `parser=encoding.TextUnmarshaler` (`form_mapping.go:174-176`, `:201-211`).
- `collection_format`: `multi` (default), `csv`, `ssv`, `tsv`, `pipes`; anything else is an error (`form_mapping.go:213-231`).
- Custom scalar: `BindUnmarshaler{UnmarshalParam(string) error}` (`form_mapping.go:183-197`).
- Kinds: ints, uints, bools, floats, string, `time.Duration` (`setTimeDuration`), `time.Time` (`time_format` default `time.RFC3339`, or `unix`/`unixmilli`/`unixmicro`/`unixnano`; `time_utc`; `time_location` (`form_mapping.go:434-488`)), pointers allocated on demand; **struct and map field kinds are decoded by `json.Unmarshal` of the string value** (`form_mapping.go:376-378`). Non-string values are `TrimSpace`d (`form_mapping.go:333`).
- Nested and embedded structs are flattened (no prefix) (`form_mapping.go:118-130`).
- Map targets: `map[string]string` takes the last value, `map[string][]string` copies (`form_mapping.go:528-550`).
- Errors are raw `strconv` errors or `errUnknownType` (`form_mapping.go:23`): they do not name the field or the source.
- No struct metadata cache: every bind re-walks the struct with reflection (`grep -n 'sync\.\|cache' binding/form_mapping.go` empty).

### Context binding API (`context.go`)

| family | methods | file:line | on error |
|---|---|---|---|
| Must | `Bind`, `BindJSON`, `BindXML`, `BindQuery`, `BindYAML`, `BindTOML`, `BindPlain`, `BindHeader`, `BindUri`, `MustBindWith`, deprecated `BindWith` | `context.go:779-850`, `deprecated.go:17` | `MustBindWith` aborts with **413 if the error is `*http.MaxBytesError`, else 400**, error typed `ErrorTypeBind` (`context.go:832-849`); `BindUri` has its own path and always answers 400 (`context.go:821-826`). The status is written with **no body** (`AbortWithStatus` → `WriteHeaderNow`); the doc comment's "sets Content-Type text/plain" (`context.go:778`) is not what the code does. The 413 mapping notes sonic and go-json do not propagate `MaxBytesError` (`context.go:837-839`). |
| Should | `ShouldBind`, `ShouldBindJSON/XML/Query/YAML/TOML/Plain/Header/Uri`, `ShouldBindWith` | `context.go:860-944` | returns error, writes nothing. |
| Body reuse | `ShouldBindBodyWith(obj, BindingBody)` + JSON/XML/YAML/TOML/Plain shortcuts | `context.go:950-991` | caches `io.ReadAll(body)` under `Keys[BodyBytesKey]` (`context.go:47`), unbounded. |
| Raw access | `Query`, `DefaultQuery`, `GetQuery`, `QueryArray`, `GetQueryArray`, `QueryMap`, `GetQueryMap`; `PostForm`, `DefaultPostForm`, `GetPostForm`, `PostFormArray`, `GetPostFormArray`, `PostFormMap`, `GetPostFormMap`; `FormFile`, `MultipartForm`, `SaveUploadedFile` | `context.go:534-775` | form parse errors are only `debugPrint`ed (`context.go:647-659`) and the accessors return empty. |

## 4. Responses and rendering

| feature | symbol | file:line | defaults | notes |
|---|---|---|---|---|
| Generic | `Context.Render(code, render.Render)` | `context.go:1201-1215` | | sets status, skips body for 1xx/204/304 (`bodyAllowedForStatus`, `context.go:1109-1120`). **On a render error (e.g. JSON marshal failure) the error is pushed to `c.Errors` and the chain aborted; the status already set (e.g. 200) is then flushed with an empty or partial body** by `WriteHeaderNow` in `gin.go:752`. Nothing is logged unless an error-logging middleware reads `c.Errors`. |
| JSON family | `JSON`, `IndentedJSON`, `SecureJSON`, `JSONP`, `AsciiJSON`, `PureJSON` | `context.go:1234-1273`, `render/json.go` | content type `application/json; charset=utf-8` (`render/json.go:51`), AsciiJSON `application/json` (`:53`), JSONP `application/javascript` (`:52`) | `WriteJSON` marshals the whole value then writes (`render/json.go:67-75`). SecureJSON prefixes `while(1);` only when output starts with `[` and ends with `]` (`render/json.go:94-109`, prefix `gin.go:238`). JSONP callback from `?callback=`, escaped with `template.JSEscapeString` (`render/json.go:117-148`). PureJSON uses an encoder with `SetEscapeHTML(false)` (`render/json.go:184-190`). |
| JSON codec | `codec/json.API` | `codec/json/api.go:10` | `encoding/json` unless build tags `go_json` (`go_json.go:5`), `jsoniter` (`jsoniter.go:5`), `sonic` on linux/windows/darwin (`sonic.go:5`) | `API` is an exported variable; can be swapped at run time. |
| Other formats | `XML`, `YAML` (`application/yaml`), `TOML`, `ProtoBuf`, `BSON`, `MsgPack` (render only), `PDF` **(HEAD, not in CHANGELOG v1.12.0)** | `context.go:1277-1306`, `render/*.go` | | `PDF(code, []byte)` sets `application/pdf` (`render/pdf.go:14`). |
| Text / bytes | `String`, `Data`, `Status`, `Header` (empty value deletes) | `context.go:1122-1136`, `:1308`, `:1322` | text/plain; charset=utf-8 | |
| Reader | `DataFromReader(code, len, ctype, reader, extraHeaders)` | `context.go:1330`, `render/reader.go:22-48` | | `contentLength < 0` omits Content-Length; extra headers do not override existing ones. |
| Redirect | `Context.Redirect(code, location)` | `context.go:1313-1319`, `render/redirect.go:20-26` | | **panics** for codes outside 300-308 except 201. No open-redirect check (any location string). |
| Files | `File`, `FileFromFS`, `FileAttachment` | `context.go:1340-1371` | | `http.ServeFile` (ranges, If-Modified-Since via stdlib). `FileAttachment` quotes ASCII names and uses `filename*=UTF-8''` otherwise. `File(path)` has no root confinement (caller's path). |
| Streaming | `Stream(step func(io.Writer) bool) bool` | `context.go:1382-1398` | | loops until `step` returns false or `CloseNotify` fires; flushes each step. Uses deprecated `http.CloseNotifier`. |
| SSE | `SSEvent(name, message)` | `context.go:1373-1378` | content type `text/event-stream;charset=utf-8` from gin-contrib/sse (`sse/sse-encoder.go:21`) | renders `sse.Event{Event, Data}` (see section 13). |
| Templates | `LoadHTMLGlob`, `LoadHTMLFiles`, `LoadHTMLFS`, `SetHTMLTemplate`, `SetFuncMap`, `Delims`, `HTMLRender` field, `HTML(code, name, data)` | `gin.go:282-346`, `context.go:1220-1228`, `render/html.go` | delims `{{ }}` (`gin.go:237`) | html/template. **In debug mode (the default mode) `LoadHTML*` installs `render.HTMLDebug`, which re-parses the templates on every `c.HTML` call** (`gin.go:300-303`, `render/html.go:66-87`); release mode parses once (`HTMLProduction`). `template.Must` panics on parse errors. `SetHTMLTemplate` is documented not thread-safe (`debug.go:100-108`). |
| Negotiation | `Negotiate(code, Negotiate{Offered, HTMLName, HTMLData, JSONData, XMLData, YAMLData, TOMLData, PROTOBUFData, BSONData, Data})`, `NegotiateFormat`, `SetAccepted` | `context.go:1404-1488` | | Accept parsed by splitting on `,` and dropping parameters, **q-values ignored**, order of the header wins (`utils.go:111-123`); no match → `AbortWithError(406)` with no body (`context.go:1449-1450`). Empty Accept → first offer. |
| Response writer | `ResponseWriter` interface: `http.ResponseWriter`, `Hijacker`, `Flusher`, `CloseNotifier`, `Status`, `Size`, `WriteString`, `Written`, `WriteHeaderNow`, `Pusher` | `response_writer.go:23-47` | status 200 until written (`response_writer.go:15-18`) | `WriteHeader` is deferred until first write; a later status change after the write is dropped with only a debug-mode warning (`response_writer.go:67-75`). `Hijack` allowed before body bytes (`:111-126`). `Flush` no-ops if the underlying writer lacks `Flusher` (`:136-141`). `Unwrap` exposed (`:57`). |
| Cookies | `SetCookie(name, value, maxAge, path, domain, secure, httpOnly)`, `SetCookieData(*http.Cookie)`, `SetSameSite`, `Cookie(name)` | `context.go:1151-1199` | path `/` if empty; SameSite from `SetSameSite` (default `0` = unset) | `SetCookie` **`url.QueryEscape`s the value** and `Cookie` unescapes it (`context.go:1164`, `:1196`), so values are not byte-identical to what other stacks write. Invalid cookies are silently dropped by `net/http`. |
| `gin.H` | `type H map[string]any` | `utils.go:62-84` | | with `MarshalXML`. |
| HTTP/2 push | `Writer.Pusher()` | `response_writer.go:143` | | nil when unsupported. |

## 5. Error handling

| feature | symbol | file:line | notes |
|---|---|---|---|
| Error list | `Context.Error(err) *Error`, `Context.Errors errorMsgs` | `context.go:261-278`, `errors.go:38` | panics on nil error. Errors not already `*Error` become `ErrorTypePrivate` (`context.go:271-274`). |
| Error type | `Error{Err, Type, Meta}`, `SetType`, `SetMeta`, `JSON`, `MarshalJSON`, `IsType`, `Unwrap` | `errors.go:32-95` | `ErrorType` bit flags: `ErrorTypeBind` (1<<63), `ErrorTypeRender` (1<<62), `ErrorTypePrivate` (1), `ErrorTypePublic` (2), `ErrorTypeAny` (`errors.go:16-29`). `JSON()` returns `Meta` if a struct, merges a map, else `{"error": msg}`. |
| Error collections | `ByType`, `Last`, `Errors`, `JSON`, `String` | `errors.go:98-170` | |
| Central error handler | not found (no `ErrorHandler` hook) | `grep -rn --include='*.go' 'ErrorHandler' gin-gonic_gin` empty | Errors accumulate in `c.Errors`; nothing writes them by default. |
| `ErrorLogger`, `ErrorLoggerT(type)` | middleware | `logger.go:207-221` | after `c.Next()`, writes `c.Errors.ByType(typ)` as JSON with `c.JSON(-1, ...)` (status unchanged). `ErrorLogger()` uses `ErrorTypeAny`, so **private errors are sent to the client**. |
| Panics | `Recovery`, `CustomRecovery`, `RecoveryWithWriter`, `CustomRecoveryWithWriter`, `RecoveryFunc` | `recovery.go:32-96` | not installed by `New()`; installed by `Default()` (`gin.go:250-255`). Default handler: `c.Error(e)` + `AbortWithStatus(500)`, no body (`recovery.go:109-116`). Broken pipe, ECONNRESET and `http.ErrAbortHandler` are not treated as panics: no stack, error recorded, abort (`recovery.go:63-85`). Debug mode logs the request dump with only `Authorization` masked (`recovery.go:98-107`), so `Cookie` and other credentials headers are logged. Stack frames include source lines read from disk (`recovery.go:119-175`). Log colour escape `\x1b[31m` prefix (`recovery.go:56`). |
| Status mapping | built in only for binding (400/413), negotiation (406), 404/405 | as above | no mapping from error values to statuses. |

## 6. Middleware (built into Gin)

### 6.1 Logger (`logger.go`)
- `Logger()`, `LoggerWithFormatter(f)`, `LoggerWithWriter(out, skipPaths...)`, `LoggerWithConfig(LoggerConfig)` (`logger.go:224-245`).
- `LoggerConfig{Formatter LogFormatter (default defaultLogFormatter), Output io.Writer (default gin.DefaultWriter = os.Stdout, mode.go:42), SkipPaths []string, SkipQueryString bool (default false), Skip Skipper}` (`logger.go:39-60`).
- `LogFormatterParams{Request, TimeStamp, StatusCode, Latency, ClientIP, Method, Path, ErrorMessage, isTerm, BodySize, Keys}` with colour helpers `StatusCodeColor`, `LatencyColor`, `MethodColor`, `ResetColor`, `IsOutputColor` (`logger.go:68-165`).
- Default line: `[GIN] 2006/01/02 - 15:04:05 | 200 | latency | clientIP | METHOD "path"` plus private errors (`logger.go:167-195`). **Query string logged by default** (`logger.go:306-308`), so tokens in query strings reach the log unless `SkipQueryString`. Skip check is on `URL.Path` exact match.
- Colour mode: auto by TTY and `TERM != dumb`; `DisableConsoleColor`, `ForceConsoleColor` (`logger.go:197-205`, `:258-263`).
- `Keys` passes the live `c.Keys` map of the pooled context to the formatter (`logger.go:292-296`).

### 6.2 Recovery (`recovery.go`): see section 5.

### 6.3 BasicAuth (`auth.go`)
- `BasicAuth(Accounts)`, `BasicAuthForRealm(accounts, realm)`, `BasicAuthForProxy(accounts, realm)`; `type Accounts map[string]string` (`auth.go:23`, `:48-115`).
- Defaults: realm `Authorization Required` / `Proxy Authorization Required`.
- Precomputes `"Basic " + base64(user:pass)` per account and compares the whole header with `subtle.ConstantTimeCompare`, linearly over accounts (`auth.go:32-42`, `:76-95`). The scheme must be exactly `Basic ` (case-sensitive) because the full header string is compared.
- Failure: `WWW-Authenticate` / `Proxy-Authenticate` and `AbortWithStatus(401/407)`, no body. Success: `c.Set(AuthUserKey="user")` or `AuthProxyUserKey="proxy_user"` (`auth.go:17-20`).
- Empty account list or empty user panics at construction (`auth.go:78-82`).

### 6.4 Others in core
- `gin.Bind(val)` (section 2), `ErrorLogger` (section 5), `WrapF`/`WrapH`. Nothing else: no CORS, CSRF, rate limit, body limit, timeout, compression, request ID or security headers in the core.

Subsections 6.5 to 6.25 are the 21 gin-contrib repositories. Paths below are relative to `src/gin-contrib/`.

### 6.5 cors (gin-contrib)
- API: `Config`, `DefaultConfig()`, `Default()`, `New(Config)`, `Config.Validate()`, `AddAllowMethods`, `AddAllowHeaders`, `AddExposeHeaders`; schema lists `DefaultSchemas` (`http://`, `https://`), `ExtensionSchemas`, `FileSchemas`, `WebSocketSchemas` (`cors/cors.go:17-228`, `cors/config.go:24-42`).
- `Config` fields (`cors/cors.go:17-76`): `AllowAllOrigins`, `AllowOrigins []string` (exact, `*` wildcard when `AllowWildcard`, or `/regex/` syntax), `AllowOriginFunc(origin)`, `AllowOriginWithContextFunc(c, origin)`, `AllowMethods`, `AllowPrivateNetwork`, `AllowHeaders`, `AllowCredentials`, `ExposeHeaders`, `MaxAge`, `AllowWildcard`, `AllowBrowserExtensions`, `CustomSchemas`, `AllowWebSockets`, `AllowFiles`, `OptionsResponseStatusCode`.
- `DefaultConfig()` (`cors/cors.go:198-213`): methods GET, POST, PUT, PATCH, DELETE, HEAD, OPTIONS; headers Origin, Content-Length, Content-Type; credentials false; MaxAge 12h. `Default()` adds `AllowAllOrigins = true` (`cors/cors.go:216-220`). `OptionsResponseStatusCode` 0 becomes 204 (`cors/config.go:55-57`).
- Construction: `Validate()` errors become a **panic** in `New` (`cors/config.go:44-47`): conflicting all-origins plus a list or func, no origin source at all, an origin without a known scheme; more than one `*` in a wildcard origin panics (`cors/cors.go:179`). An `"*"` entry in `AllowOrigins` turns on `AllowAllOrigins` (`cors/config.go:49-53`).
- Request: no `Origin` → pass through; `Origin` equal to `http(s)://` + `Host` → pass through without CORS headers (`cors/config.go:73-84`). **Disallowed origin → `AbortWithStatus(403)`, empty body** (`cors/config.go:86-88`). **Any OPTIONS with an Origin is treated as a preflight** (no `Access-Control-Request-Method` check), answered with the precomputed preflight headers and aborted with 204 after the rest of the middleware body (`cors/config.go:91-93`). Matching origins are echoed in `Access-Control-Allow-Origin` (`cors/config.go:98-100`).
- Regex origins are recompiled with `regexp.MustCompile` on **every request** for every regex entry (`cors/config.go:139-141`).
- `AllowAllOrigins` + `AllowCredentials` is not refused: it emits `Access-Control-Allow-Origin: *` with `Allow-Credentials: true` (`cors/utils.go:12-27`), which browsers reject. `Vary: Origin` set only when not all-origins (`cors/utils.go:21-25`, `:49-61`).

### 6.6 secure (gin-contrib)
- API: `Config`, `DefaultConfig()`, `New(Config)` (`secure/secure.go:6`, `:82`, `:100`).
- `Config` fields (`secure/secure.go:6-66`): `AllowedHosts []string`, `SSLRedirect`, `SSLTemporaryRedirect`, `SSLHost`, `STSSeconds int64`, `STSIncludeSubdomains`, `STSPreload`, `FrameDeny`, `CustomFrameOptionsValue`, `ContentTypeNosniff`, `BrowserXssFilter`, `ContentSecurityPolicy`, `ReferrerPolicy`, `IsDevelopment`, `BadHostHandler gin.HandlerFunc`, `IENoOpen`, `FeaturePolicy`, `DontRedirectIPV4Hostnames`, `SSLProxyHeaders map[string]string`.
- Zero `Config{}` does nothing. `DefaultConfig()` (`secure/secure.go:82-97`): `SSLRedirect` true, `STSSeconds` 315360000 (10 years), `STSIncludeSubdomains` true, `STSPreload` true, `FrameDeny` true, `ContentTypeNosniff` true, `BrowserXssFilter` true (`X-Xss-Protection: 1; mode=block`), CSP `default-src 'self'`, `IENoOpen` true, `SSLProxyHeaders {"X-Forwarded-Proto": "https"}`. No `ReferrerPolicy`, no `AllowedHosts`.
- Bug, read from source: when both `STSIncludeSubdomains` and `STSPreload` are set, `stsSub` is **overwritten** with `"; preload"` (`secure/policy.go:65-72`), so `DefaultConfig()` sends `max-age=315360000; preload` without `includeSubDomains`.
- Headers are written on every response, including plain-HTTP ones (HSTS on http) (`secure/policy.go:99-118`). `IsDevelopment` disables everything.
- Host check: case-insensitive exact match on `Request.Host` (port included); mismatch → `BadHostHandler` or `AbortWithStatus(403)` (`secure/policy.go:120-143`).
- SSL redirect: request is "SSL" if `URL.Scheme` https, TLS, or a `SSLProxyHeaders` header matches from any client; else 301 (or 307) to `https://` + **`Request.Host`** unless `SSLHost` is set (`secure/policy.go:151-203`). Without `AllowedHosts`, the redirect target host comes from the client.
- `Feature-Policy` (obsolete name; no `Permissions-Policy`, no COOP/COEP/CORP): `secure/policy.go:87-89`.

### 6.7 gzip (gin-contrib)
- API: `Gzip(level, options...)` (`gzip/gzip.go:24`); levels `BestCompression`, `BestSpeed`, `DefaultCompression`, `NoCompression`, `HuffmanOnly` (`gzip/gzip.go:15-22`); options `WithExcludedExtensions`, `WithExcludedPaths` (prefix match), `WithExcludedPathsRegexs`, `WithDecompressFn`, `WithDecompressOnly`, `WithCustomShouldCompressFn`, `WithMinLength` (panics if negative) (`gzip/options.go:56-145`); `DefaultDecompressHandle` (`gzip/options.go:243`).
- Defaults: excluded extensions `.png .gif .jpeg .jpg` (`gzip/options.go:18-20`); `minLength` 0; **an invalid level is silently replaced by 4** (`gzip/handler.go:42-45`).
- `gzip.Writer`s pooled per handler (`gzip/handler.go:47-55`); the pool never reaches user code.
- Compress decision: `Accept-Encoding` substring `gzip` (q=0 not honoured) and no `Connection: Upgrade` (`gzip/handler.go:123-138`). Sets `Content-Encoding: gzip`, `Vary: Accept-Encoding`, weakens an existing ETag to `W/` (`gzip/handler.go:81-87`).
- Writer (`gzip/gzip.go:47-111`): status >= 400 → headers removed, uncompressed; existing non-gzip `Content-Encoding` → pass through; already-gzipped bytes (magic `1f 8b`) → pass through; buffers until `minLength`. Content type is not checked (images other than the four extensions, already-compressed archives, `text/event-stream` are compressed).
- Request decompression `DefaultDecompressHandle` (`gzip/options.go:243-302`): supports stacked `gzip, gzip`; **no limit on decompressed size or layer count** (gzip bomb); for a non-gzip coding it calls `AbortWithError(415)` but **does not return**, and goes on to `gzip.NewReader` (`gzip/options.go:270-286`).

### 6.8 sessions (gin-contrib)
- API (`sessions/sessions.go`): `Sessions(name, store)` (`:55`), `SessionsMany(names, store)` (`:65`), `SessionsManyStores([]SessionStore)` (`:78`), `Default(c)` (`:174`, `MustGet` panics without the middleware), `DefaultMany(c, name)` (`:179`); `Session` interface `ID, Get, Set, Delete, Clear, AddFlash, Flashes, Options, Save` (`:24-47`); `Store` = gorilla `sessions.Store` + `Options(Options)` (`:17-20`); `DefaultKey = "github.com/gin-contrib/sessions"` (`:13`).
- `Options{Path, Domain, MaxAge, Secure, HttpOnly, SameSite}` (`sessions/session_options_go1.11.go:13-26`) mapped to gorilla options (`:28-37`). `store.Options(o)` replaces the whole option struct.
- Behaviour: lazy load on first access (`sessions.go:156-167`); **a store error is logged with `slog.Error` and the returned session is used anyway** (`sessions.go:156-167`; whether gorilla returns a usable new session alongside the error is gorilla behaviour, not read here). **Not saved automatically: the handler must call `Save()`**, which writes `Set-Cookie` through the writer; after the body is written the cookie is silently lost (`sessions.go:145-154`). `Flashes` marks the session dirty (`:135-138`). `defer context.Clear(c.Request)` (gorilla/context) (`:59`).
- Signing/encryption: gorilla `securecookie` key pairs (`keyPairs ...[]byte`): first key HMAC, optional second key AES; with one key the cookie is signed, not encrypted (doc on `sessions/redis/redis.go:22-28`). Cookie store defaults come from gorilla: in the sibling clone `gorilla_sessions` at `bb4cd60c952a9ce48ea0dc6cc7b282ff79c38263`, `NewCookieStore` sets Path `/`, MaxAge 30 days, `SameSite=None`, `Secure=true`, no HttpOnly (`gorilla_sessions/store.go:53-65`); sessions' `go.mod` pins gorilla/sessions **v1.4.0**, which may differ from that HEAD.
- Stores (each a sub-package): `cookie.NewStore(keyPairs...)` (`sessions/cookie/cookie.go:22`), `redis.NewStore(size, network, address, username, password, keyPairs...)`, `NewStoreWithDB`, `NewStoreWithPool`, `GetRedisStore`, `SetKeyPrefix` (`sessions/redis/redis.go:29-128`, boj/redistore + redigo), `memcached.NewStore`, `NewMemcacheStore` (`sessions/memcached/memcached.go:16`, `:25`), `mongodriver.NewStore(coll, maxAge, ensureTTL, keyPairs...)` (`sessions/mongo/mongodriver/mongodriver.go:12`), `mongomgo.NewStore` (`sessions/mongo/mongomgo/mongomgo.go:12`, globalsign/mgo, unmaintained driver), `memstore.NewStore` (`sessions/memstore/memstore.go:22`), `gorm.NewStore(db, expiredSessionCleanup, keyPairs...)` (`sessions/gorm/gorm.go:16`), `postgres.NewStore(db, keyPairs...)` (`sessions/postgres/postgres.go:21`, antonlindstrom/pgstore), `filesystem.NewStore(path, keyPairs...)` (`sessions/filesystem/filesystem.go:22`).
- Flash: gorilla flashes (`AddFlash`, `Flashes`). No session ID rotation helper, no CSRF token.

### 6.9 cache (gin-contrib) (response cache)
- API (`cache/cache.go`): `CachePage(store, expire, handle)` (`:228`), `CachePageWithoutQuery` (`:266`, key = path only), `CachePageAtomic` (`:298`), `CachePageWithoutHeader` (`:317`), `SiteCache(store, expire)` (`:204`), `Cache(store)` (`:193`, puts the store in `Keys`), `CreateKey(u)` (`:65`), `RegisterResponseCacheGob()` (`:43`), `PageCachePrefix = "gincontrib.page.cache"` (`:28`), `CACHE_MIDDLEWARE_KEY` (`:25`).
- Key: `prefix:` + hex xxhash of `URL.RequestURI()` (`cache/cache.go:91-106`). **Method, `Vary`, `Accept`, auth and cookies are not part of the key.** Responses with status < 300 are stored **with all headers, including `Set-Cookie`**, and replayed to every later client (`cache/cache.go:147-170`, `:250-257`).
- `cachedWriter.Write` appends to any entry already in the store (`cache/cache.go:152-154`), while `WriteString` overwrites with only the last chunk (`cache/cache.go:175-188`). Store errors on `Set` are discarded.
- `CachePage` deletes the entry if the handler aborted (`:247-249`); `CachePageAtomic` wraps it in **one mutex for all requests of that route** (`:303-308`). **`SiteCache` never installs the caching writer**: it only serves entries something else stored (`cache/cache.go:204-221`).
- No ETag, no conditional request, no stale-while-revalidate, no `Cache-Control` parsing.
- Stores (`cache/persistence`): `CacheStore` interface `Get, Set, Add, Replace, Delete, Increment, Decrement, Flush` (`persistence/cache_store.go:21`); `DEFAULT = 0`, `FOREVER = -1` (`:9-10`); errors `ErrCacheMiss`, `ErrNotStored`, `ErrNotSupport` (`:15-17`). `NewInMemoryStore(defaultExpiration)` (robfig/go-cache with a 1-minute janitor, `cache.New(defaultExpiration, time.Minute)`; no size or entry limit is passed, so it is bounded only by expiry) (`persistence/inmemory.go:8`, `:19-21`); `NewRedisCache(host, password, exp)`, `NewRedisCacheWithURL`, `NewRedisCacheWithPool` (redigo) (`persistence/redis.go:22-89`); `NewMemcachedStore(hosts, exp)` (`persistence/memcached.go:20`); `NewMemcachedBinaryStore`, `NewMemcachedBinaryStoreWithConfig` (`persistence/memcached_binary.go:21-29`). Serialisation by `encoding/gob` (`cache/utils/serializer.go:11-24`).

### 6.10 timeout (gin-contrib)
- API: `New(opts...)` (`timeout/timeout.go:27`), `WithTimeout(d)` (`timeout/option.go:14`), `WithResponse(h)` (`timeout/option.go:21`), `Writer`, `NewWriter`, `BufferPool`.
- Defaults: 5 s (`timeout/timeout.go:16-18`); response `c.String(408, "Request Timeout")` (`timeout/option.go:27-29`). A nil option panics.
- Mechanism: buffers the whole response in a pooled `bytes.Buffer` (`timeout/timeout.go:48-52`), derives a request context with deadline (`:56-58`), and **runs `c.Next()` on a new goroutine with the same `*gin.Context`** (`:65-77`). On finish, copies buffered headers/status/body out (`:105-123`).
- On timeout (`timeout/timeout.go:125-149`): marks the writer timed out (later writes discarded), writes the 408 through a `c.Copy()` with the original writer, then **waits for the handler goroutine to finish anyway** (`:142-145`): a handler that ignores `ctx.Done()` still holds the request and its goroutine; the 408 is sent but the connection is busy until it ends.
- Panics in the handler goroutine: in **debug mode the panic value and full stack trace are written to the client** with 500 (`timeout/timeout.go:91-100`); otherwise re-panicked on the request goroutine (`:103`).
- `bufPool` is a **package global reassigned by every `New()`** (`timeout/timeout.go:14`, `:44`).

### 6.11 requestid (gin-contrib)
- API: `New(opts...)` (`requestid/requestid.go:22`), `Get(c)` (`:53`), `WithGenerator`, `WithCustomHeaderStrKey`, `WithHandler(func(c, id))` (`requestid/options.go:18-36`).
- Defaults: header `X-Request-ID`, generator `uuid.New().String()` (v4) (`requestid/requestid.go:23-28`).
- **Accepts the client's `X-Request-ID` as is**: no length, charset or format check (`requestid/requestid.go:38-42`); echoes it in the response.
- The header name is stored in a **package-level variable overwritten by each `New()`** (`requestid/requestid.go:8`, `:34`), so two instances with different headers interfere; `Get` reads the request header, not a context value.

### 6.12 logger (gin-contrib) (zerolog)
- API: `SetLogger(opts...)` (`logger/logger.go:125`), `Get(c) zerolog.Logger` (`:266`, panics if absent), `ParseLevel` (`:219`); types `Fn`, `EventFn`, `Skipper` (`:20-33`). Options (`logger/options.go`): `WithLogger` (`:46`), `WithSkipPathRegexps` (`:64`), `WithUTC` (`:86`), `WithSkipPath` (`:104`), `WithPathLevel` (`:122`), `WithWriter` (`:140`), `WithDefaultLevel` (`:158`), `WithClientErrorLevel` (`:176`), `WithServerErrorLevel` (`:194`), `WithSkipper` (`:212`), `WithContext` (`:231`), `WithMessage` (`:249`), `WithSpecificLogLevelByStatusCode` (`:267`).
- Defaults (`logger/logger.go:126-132`): info / warn (4xx) / error (5xx), output **`os.Stderr`** (the doc comment at `:105` says `gin.DefaultWriter`), message `Request`. **Output always goes through `zerolog.ConsoleWriter`** (human-readable, not JSON) with colour by TTY of stdout (`logger/logger.go:146-150`, `:95`).
- Fields: method, path **including the raw query**, ip (`ClientIP`), user_agent, status, latency, body_size; errors appended to the message (`logger/logger.go:159-205`). Stores a request-scoped logger under `_gin-contrib/logger_` (`:175`).

### 6.13 slog (gin-contrib)
- API: `SetLogger(opts...)` (`slog/slog.go:85`), `Get(c) *slog.Logger` (`:266`), `ParseLevel` (`:198`). Options (`slog/options.go:25-130`): `WithLogger`, `WithContext(func(c, *slog.Record) *slog.Record)`, `WithUTC`, `WithSkipPath`, `WithSkipPathRegexps`, `WithSkipper`, `WithWriter`, `WithDefaultLevel`, `WithClientErrorLevel`, `WithServerErrorLevel`, `WithPathLevel`, `WithMessage`, `WithSpecificLogLevelByStatusCode`, `WithRequestHeader`, `WithHiddenRequestHeaders`.
- Defaults (`slog/slog.go:86-101`): Info/Warn/Error, output `os.Stderr`, message `Request`, request headers off; hidden headers authorization, cookie, set-cookie, x-auth-token, x-csrf-token, x-xsrf-token, user-agent.
- Uses `slog.NewTextHandler` with `Level: defaultLevel` (`slog/slog.go:116-118`): records below the default level are dropped, so a client-error level set below the default is filtered out. Fields: status, method, path, **query** (separate field), route (`FullPath`), ip, latency, referer, user_agent, body_size, optional headers (`slog/slog.go:158-176`).

### 6.14 zap (gin-contrib)
- API: `Ginzap(logger, timeFormat, utc)` (`zap/zap.go:53`), `GinzapWithConfig(logger, *Config)` (`:70`), `RecoveryWithZap(logger, stack)` (`:150`), `CustomRecoveryWithZap(logger, stack, recovery)` (`:159`); `ZapLogger` interface (Info, Error); `Fn`, `Skipper`.
- `Config{TimeFormat, UTC, SkipPaths, SkipPathRegexps, Context Fn, DefaultLevel zapcore.Level, Skipper}` (`zap/zap.go:33`); `Ginzap` uses `InfoLevel`.
- Logs status, method, path, query, ip, user-agent, latency (`zap/zap.go:105-115`); one `Error` entry per `c.Errors` item instead of the access line.
- Recovery: **dumps the request with `httputil.DumpRequest` unredacted (Authorization and Cookie included)** into the log (`zap/zap.go:182`); broken-pipe detection by string match on `*net.OpError` (`:168-178`); default handler `AbortWithStatus(500)`.

### 6.15 authz (gin-contrib) (Casbin)
- API: `NewAuthorizer(*casbin.Enforcer)` (`authz/authz.go:15`), `BasicAuthorizer{GetUserName, CheckPermission, RequirePermission}` (`:26-55`).
- Subject = **Basic-auth username from the `Authorization` header, password not verified** (`authz/authz.go:32-35`): it must run after an authenticator. Object = `URL.Path`, action = method (`:39-49`). Enforcer error **panics** (`:45-47`). Deny → `AbortWithStatus(403)`, no body (`:53-55`). Not configurable (no subject extractor option).

### 6.16 httpsign (gin-contrib) (HTTP Signatures, draft-cavage style)
- API: `NewAuthenticator(Secrets, opts...)` (`httpsign/authenticator.go:55`), `Authenticator.Authenticated()` (`:77`), `WithValidator(...)`, `WithRequiredHeaders([]string)` (`:38-51`); `Secrets map[KeyID]*Secret{Key string, Algorithm crypto.Crypto}` (`httpsign/secret.go`); `crypto.Crypto{Name, Sign(msg, secret)}` with HMAC-SHA256 and HMAC-SHA512 (`httpsign/crypto/*.go`); validators `NewDateValidator` (TimeGap 30 s, `httpsign/validator/datevalidate.go:11`, `:31-50`), `NewDigestValidator` (`validator/digestvalidate.go:26-60`).
- Defaults: required signed headers `(request-target)`, `date`, `digest` (`httpsign/authenticator.go:24`); validators date + digest (`:62-67`).
- Signature source: the `Signature` header, else `Authorization: Signature ...` (prefix required, `ErrInvalidAuthorizationHeader`) (`httpsign/signatureheader.go:71-87`).
- Order: parse the signature (401), **run validators before the signature check** (400), check required headers (400), look up key (401) and algorithm (400), recompute and compare (`httpsign/authenticator.go:77-116`). **Signature compared with `!=` on base64 strings**, not constant time (`httpsign/authenticator.go:111`). Errors are `gin.Error` with `ErrorTypePublic` (`httpsign/errors.go`) and are not written to the body.
- The digest validator **reads the whole body with `io.ReadAll` before authentication** (comment: "TODO: Read body using buffer"), then restores it (`validator/digestvalidate.go:43-60`); `ContentLength == 0` yields an empty digest that matches an absent `Digest` header. Replay protection is only the ±30 s date window. Only HMAC: no RSA/ECDSA/Ed25519.

### 6.17 location (gin-contrib)
- API: `Config{Scheme, Host, Base, Headers{Scheme, Host}}`, `DefaultConfig()`, `Default()`, `New(Config)`, `Get(c) *url.URL` (`location/location.go:18-85`).
- Defaults: scheme `http`, host `localhost:8080`, headers `X-Forwarded-Proto`, `X-Forwarded-Host` (`location/location.go:43-52`).
- Scheme: forwarded header == `https`, URL scheme, TLS, proto prefix, else default (`location/config.go:37-50`). Host: **`X-Forwarded-Host`, then `X-Host`, then `Host`** (`location/config.go:52-66`), all from any client (no trusted-proxy check). Stores a `*url.URL` in `Keys["location"]` per request.

### 6.18 i18n (gin-contrib)
- API: `Localize(opts...)` (`i18n/i18n.go:32`, stores the instance under `Keys["i18n"]`), `GetMessage`, `MustGetMessage`, `HasLang`, `GetDefaultLanguage`, `GetCurrentLanguage` (`i18n/i18n.go:50-95`); `WithBundle(*BundleCfg)`, `WithGetLngHandle(handler)` (`i18n/option.go:29-45`); `BundleCfg{DefaultLanguage, FormatBundleFile, AcceptLanguage, FallbackLanguages, RootPath, UnmarshalFunc, Loader}` (`i18n/option.go:9-17`); `EmbedLoader{FS embed.FS}` (`i18n/embed.go:7-13`). Built on nicksnyder/go-i18n and x/text.
- Defaults (`i18n/constant.go:10-33`): format `yaml`, **root path `./testdata/localize`**, languages en, de, fr, default en, loader `os.ReadFile`. Bundles are loaded at construction, files `<root>/<lang>.<format>`.
- Language pick (`i18n/ginContext.go:6-22`): the **raw `Accept-Language` header string** if present, else `?lng=`, else default. No q-value parsing: `en-US,en;q=0.9` is looked up as one string, misses, and falls back to the default localizer (`i18n/ginI18n.go:250-257`).

### 6.19 multitemplate (gin-contrib)
- API: `New() Render` (`multitemplate/multitemplate.go:66`), `NewDynamic() DynamicRender` (`multitemplate/dynamic.go:22`), `NewRenderer()` (`dynamic.go:28`: dynamic in debug mode, static otherwise), `Add`, `AddFromFiles`, `AddFromGlob`, `AddFromFS`, `AddFromFSFuncs`, `AddFromString`, `AddFromStringsFuncs(WithOptions)`, `AddFromFilesFuncs(WithOptions)`, `Instance`; `TemplateOptions{LeftDelimiter, RightDelimiter}`, `WithLeftDelimiter`, `WithRightDelimiter`, `Delims` (`multitemplate/multitemplate.go:13-60`). Implements `render.HTMLRender`. `DynamicRender.Instance` calls `buildTemplate()` on every render, which re-parses files/globs from disk (`multitemplate/dynamic.go:64-70`, `:263-272`); an unknown template name **panics** (`:265-267`).

### 6.20 pprof (gin-contrib)
- API: `Register(r, prefix...)`, `RouteRegister(rg, prefix...)`, `DefaultPrefix = "/debug/pprof"` (`pprof/pprof.go:11-50`). Registers index, cmdline, profile, symbol (GET and POST), trace, allocs, block, goroutine, heap, mutex, threadcreate. **No auth**; importing `net/http/pprof` also registers on `http.DefaultServeMux`.

### 6.21 expvar (gin-contrib)
- API: `Handler()` (`expvar/expvar.go:11-27`): writes `expvar.Do` as JSON, then `AbortWithStatus(200)`. No auth; route chosen by the user.

### 6.22 graceful (gin-contrib)
- API: `Default(opts...)` (`graceful/graceful.go:121`, wraps `gin.Default()`), `New(engine, opts...)` (`:126`), `Run`, `RunTLS`, `RunUnix`, `RunFd`, `RunListener` (`:142-190`), `RunWithContext(ctx)` (`:194`), `Shutdown(ctx)` (`:239`), `Start()` (`:275`), `Stop()` (`:303`), `Close()` (`:345`); `Hook func(context.Context) error`; errors `ErrAlreadyStarted`, `ErrNotStarted` (`:55-58`). Options (`graceful/options.go`): `WithAddr` (`:29`), `WithTLS` (`:41`), `WithServer` (`:57`), `WithUnix` (`:74`), `WithFd` (`:90`), `WithListener` (`:106`), `WithShutdownTimeout` (`:115`), `WithServerTimeouts(read, write, idle)` (`:131`), `WithBeforeShutdown` (`:152`), `WithAfterShutdown` (`:168`).
- Defaults (`graceful/graceful.go:20-32`): shutdown 30 s, read 15 s, write 30 s, idle 60 s, read-header 5 s (fixed). With no listener option, `:8080` (does not read `PORT`) (`:414-427`).
- `WithServer(srv)` uses the user's server as is (its own timeouts) and overwrites `srv.Handler` (`graceful/options.go:57-71`, `graceful.go:403-410`). Handler is the `*gin.Engine` directly, so `UseH2C` is ignored (`graceful.go:385-399`).
- **No signal handling**: shutdown happens when the context passed to `RunWithContext` is cancelled (`graceful.go:194-237`); the user wires `signal.NotifyContext`. Before-hooks, `srv.Shutdown` for each server, after-hooks, errors joined (`:239-273`).

### 6.23 sse (gin-contrib)
- API: `Encode(w, Event)` (`sse/sse-encoder.go:45`), `Event{Event, Id, Retry uint, Data any}` (`:38-43`), `Event.Render`, `WriteContentType` (`:101-113`: `ContentType = "text/event-stream;charset=utf-8"` (`:21`), `Cache-Control: no-cache` if unset), `Decode(r)` (`sse/sse-decoder.go:16`).
- Encoding: `id` and `event` have `\n`/`\r` escaped (`:28-31`); data newlines become `\ndata:` and `\r` is escaped (`:33-36`); struct, slice and map data are JSON-encoded with `encoding/json` (`:77-99`). No keep-alive comments, no Last-Event-ID.

### 6.24 static (gin-contrib)
- API: `Serve(urlPrefix, ServeFileSystem)` (`static/serve.go:19`), `ServeRoot(prefix, root)` (`:14`), `LocalFile(root, indexes)` (`static/local_file.go:21`), `EmbedFolder(embed.FS, path)` (`static/embed_folder.go:30`), `ServeFileSystem{http.FileSystem; Exists(prefix, path) bool}` (`serve.go:9-12`).
- Middleware form: if `Exists` is true, serve with `http.FileServer` (+`StripPrefix`) and `Abort`; else fall through to routes (`static/serve.go:19-30`). `LocalFile` wraps `gin.Dir(root, indexes)`; its `Exists` stats `filepath.Join(root, trimmedPath)` with no containment check (`static/local_file.go:29-49`), so `..` in an uncleaned path can make `Exists` probe outside the root, while serving itself stays confined by `http.Dir`.

### 6.25 brotli (gin-contrib)
- **No source**: the repo at `1d7c8ad3ae58d37ca19cf0202c4b8ab4ac34960c` contains only `README.md` ("Package brotli is a middleware that provides brotli compression to responses for Gin"), `LICENSE`, `.gitignore`. `find gin-contrib/brotli -name '*.go'` returns nothing.

---

## 7. Auth
- Core: BasicAuth only (6.3).
- gin-contrib: authz (Casbin) and httpsign (HTTP Signatures) in sections 6.15 (authz) and 6.16 (httpsign). JWT, OAuth, PASETO, key auth: not found (`grep -rliE 'jwt|oauth|paseto'` over both trees empty).

## 8. Sessions and cookies
- Core: cookie helpers only (section 4). Sessions are gin-contrib/sessions (gin-contrib subsections of section 6).

## 9. Security

| feature | symbol | file:line | default | notes |
|---|---|---|---|---|
| Trusted proxies | `SetTrustedProxies([]string)`, `ForwardedByClientIP`, `RemoteIPHeaders`, `TrustedPlatform` | `gin.go:474-477`, `gin.go:136`, `:166`, `:170`, `context.go:997-1046` | **trusts all proxies** (`0.0.0.0/0`, `::/0`, `gin.go:46-55`, `:239-240`); `ForwardedByClientIP` true; headers `X-Forwarded-For`, `X-Real-IP` (`gin.go:227-228`) | `Run*` print a debug-mode warning when all proxies are trusted (`gin.go:569-572` etc). XFF walked right to left, stopping at the first untrusted hop (`gin.go:505-524`). `TrustedPlatform` header (`X-Appengine-Remote-Addr`, `CF-Connecting-IP`, `Fly-Client-IP`, `gin.go:86-95`) is returned **without IP validation and without checking the peer** (`context.go:999-1004`). **Requests on a Unix socket are always trusted** (`context.go:1019-1022`). `appengine` build tag sets the platform default (`context_appengine.go:5-10`). Deprecated `AppEngine` flag logs with `log.Println` on every call (`context.go:1007-1011`). |
| Scheme | `Context.Scheme()` | `context.go:1077-1097` | | forwarded headers trusted unconditionally (section 2). |
| CSRF | not found in core | `grep -rliE 'csrf|xsrf'` gin core empty | | gin-contrib/csrf is not among the clones. |
| CORS | not in core | | | gin-contrib/cors, the gin-contrib subsections of section 6. |
| Security headers / host allow-list | not in core | | | gin-contrib/secure, the gin-contrib subsections of section 6. |
| Body limit | not found | `grep -rn 'MaxBytesReader'` in gin and contrib: no use; only the `*http.MaxBytesError` → 413 mapping (`context.go:835-842`) | **none** | every body binder reads to EOF or decodes without a cap; `GetRawData`, `ShouldBindBodyWith`, protobuf/BSON/plain binders `io.ReadAll`. |
| Multipart memory | `MaxMultipartMemory` | `gin.go:174`, `gin.go:27` | 32 MiB in memory, the rest spills to temp files | used by `FormFile`, `MultipartForm`, `PostForm*` (`context.go:651`, `:709`, `:723`), **not** by the `Form`/`FormMultipart` binders (own 32 MiB constant, section 3). No limit on total upload size or file count beyond net/http's. |
| Slowloris | `ReadHeaderTimeout` **(HEAD, not in CHANGELOG v1.12.0)** | `gin.go:33-37`, `gin.go:176-180`, `gin.go:274-279` | 10 s for `Run`, `RunTLS`, `RunListener` | **not applied by `RunUnix`** (`gin.go:625-627`), `RunQUIC` (`gin.go:667`) or a user's own `http.Server`. No `ReadTimeout`, `WriteTimeout`, `IdleTimeout`, `MaxHeaderBytes` set anywhere. |
| Upload filename | `SaveUploadedFile(file, dst, perm...)` | `context.go:733-775` | dir mode 0750 | uses `dst` as given; no sanitisation of `file.Filename`. |
| Static listing | `gin.Dir(root, listDirectory)`, `OnlyFilesFS` | `fs.go:13-50` | `Static`/`StaticFS` use `Dir(root, false)` (no listing) | |

## 10. Rate limiting, idempotency, circuit breaking, load shedding
- Not found in Gin or gin-contrib. `grep -rliE 'RateLimit|ratelimit|rate\.Limiter|limiter'` hits only `Delimiter` names in `render/html.go` and multitemplate; `grep -rliE 'idempoten|circuit|breaker|shed'` hits only comments (QUERY "idempotent", "finished").

## 11. Compression and caching
- Core: none. `ETag`, `If-None-Match`: not found in core (`grep -rliE 'ETag|If-None-Match|If-Modified-Since'` gin core empty); conditional requests only through `http.ServeFile`/`http.FileServer`.
- gin-contrib gzip and cache: the gin-contrib subsections of section 6. zstd, deflate, brotli: not found (`grep -rliE 'zstd|flate\.|deflate|brotli'` over both trees empty; the brotli repo has no Go code).

## 12. Static files, uploads, ranges

| feature | symbol | file:line | notes |
|---|---|---|---|
| Directory | `Static(rel, root)`, `StaticFS(rel, fs)` | `routergroup.go:232-250` | registers GET and HEAD on `rel/*filepath`; panics if `rel` contains `:` or `*`. The handler `fs.Open`s first and on error **switches the chain to the engine's `noRoute` handlers** (`c.handlers = group.engine.noRoute`, index reset; the global middleware already ran in the route's chain and is not re-run) with status 404 (`routergroup.go:252-275`). `http.FileServer` underneath: ranges, `If-Modified-Since`, index.html redirect. |
| Single file | `StaticFile(rel, path)`, `StaticFileFS(rel, path, fs)` | `routergroup.go:201-229` | GET + HEAD. |
| Uploads | `FormFile`, `MultipartForm`, `SaveUploadedFile`, binding to `*multipart.FileHeader` | `context.go:707-775`, `binding/multipart_form_mapping.go` | |
| Ranges | via `http.ServeFile`/`FileServer` only | `context.go:1340-1371` | no range support for `Data`/`DataFromReader`. |

## 13. Realtime
- WebSocket: no upgrade code in core or contrib (`grep -rliE 'websocket\.Upgrade|Upgrader'` empty). Core offers `IsWebsocket()` (`context.go:1064-1070`) and `Hijack` on the writer (`response_writer.go:111-126`).
- SSE: `c.SSEvent`, `c.Stream`, `c.Writer.Flush` in core; encoder in gin-contrib/sse (gin-contrib subsections of section 6). No heartbeat, no broadcast hub, no Last-Event-ID handling.
- Socket.IO: not found (`grep -rliE 'socket\.io|socketio'` empty over both trees).

## 14. Server and lifecycle

| feature | symbol | file:line | notes |
|---|---|---|---|
| Engine | `net/http` `http.Handler` | `gin.go:691-704` | `ServeHTTP`; `Handler()` wraps with h2c when `UseH2C` (`gin.go:257-264`). |
| Run | `Run(addr...)` | `gin.go:566-583` | address from arg, else `PORT` env, else `:8080` (`utils.go:148-163`); more than one arg panics. |
| TLS | `RunTLS(addr, cert, key)` | `gin.go:588-604` | |
| Unix socket | `RunUnix(file)` | `gin.go:609-630` | removes the socket file on return; no `ReadHeaderTimeout`. |
| fd / listener | `RunFd(fd)`, `RunListener(l)` | `gin.go:635-688` | |
| HTTP/3 | `RunQUIC(addr, cert, key)` | `gin.go:658-669` | `http3.ListenAndServeQUIC` (quic-go); no timeouts configured. |
| h2c | `UseH2C` | `gin.go:183`, `:257-264` | default false. |
| Graceful shutdown | not in core | | gin-contrib/graceful, the gin-contrib subsections of section 6; otherwise `http.Server.Shutdown` by the user. |
| Autocert | not found | `grep -rliE 'autocert|acme'` empty | `gin-gonic/autotls` is a separate repository, not cloned. |
| Hooks | not found in core | `grep -rliE 'OnShutdown|OnStart|Hook'` hits only gin-contrib/graceful | gin-contrib/graceful has before/after-shutdown hooks (section 6.22). |
| Prefork / proxy protocol | not found | `grep -rliE 'Prefork|prefork|proxyproto|PROXY protocol'` empty over both trees | |
| Options | `OptionFunc`, `Engine.With`, `New(opts...)`, `Default(opts...)` | `gin.go:61`, `:215-255`, `:371-377` | no built-in `WithXxx` options. |
| Modes | `SetMode`, `Mode`, `DebugMode`/`ReleaseMode`/`TestMode`, `GIN_MODE` | `mode.go:17-100` | default **debug** unless `GIN_MODE` is set; `test` when running under `go test` (`flag.Lookup("test.v")`, `mode.go:58-63`); unknown mode panics. Debug mode prints warnings and routes, and enables `HTMLDebug` reloading and verbose recovery dumps. |

## 15. Observability
- Logging: `Logger` (6.1), `DebugPrintFunc`, `DebugPrintRouteFunc` (`debug.go:27-30`), `DefaultWriter`, `DefaultErrorWriter` (`mode.go:42-45`).
- Request ID, metrics, tracing, health checks: not found in core (`grep -rliE 'prometheus|otel|opentelemetry|metric'` and `'healthz|readyz|liveness'` empty over both trees). gin-contrib: requestid, logger (zerolog), slog, zap, pprof, expvar (gin-contrib subsections of section 6).

## 16. Testing support
- `CreateTestContext(w) (*Context, *Engine)`, `CreateTestContextOnly(w, engine)` (`test_helpers.go:17-36`): build an unpooled context; tests otherwise use `httptest.NewRecorder` + `engine.ServeHTTP`.
- `TestMode` auto-selected under `go test` (`mode.go:60`).
- gin-contrib/sessions ships `tester` with store conformance funcs `GetSet`, `DeleteKey`, `Flashes`, `Clear`, `Options`, `Many`, `ManyStores` (`gin-contrib/sessions/tester/tester.go:25-320`).

## 17. Storage, cache backends, database integration
- Core: none. gin-contrib/cache `persistence` (in-memory, Redis, memcached) and gin-contrib/sessions stores (gin-contrib subsections of section 6) are the only stores.

## 18. Jobs, queues, cron, pub/sub
- Not found (`grep -rliE 'cron|schedul|job queue'` over both trees empty).

## 19. OpenAPI / docs
- Not found (`grep -rliE 'openapi|swagger|OpenAPI'` over both trees empty).

## 20. Config, env, i18n, CLI, misc
- Env read by the core: `GIN_MODE` (`mode.go:17`, `:52-55`), `PORT` (`utils.go:151`), `TERM` (`logger.go:260`).
- JSON decoder globals: `EnableJsonDecoderUseNumber`, `EnableJsonDecoderDisallowUnknownFields` (`mode.go:87-95`) set package-wide `binding` globals.
- MIME constants (`binding/binding.go:12-27`, re-exported in `context.go:31-44`).
- Zero-copy helpers: `internal/bytesconv` `StringToBytes`/`BytesToString` via `unsafe` (`internal/bytesconv/bytesconv.go`), used for routing indices, Basic auth compare, render writes, plain binding.
- i18n: gin-contrib/i18n (gin-contrib subsections of section 6). CLI / code generation: not found (`grep -rliE 'cobra|flag\.Parse|go:generate'` empty over both trees; the core only uses `flag.Lookup("test.v")`).

## Notable design traits

1. **The pooled `*gin.Context` is what every handler gets** (`gin.go:696-703`). Holding it after the handler returns is a silent data race with the next request; the only guard is the `Copy()` doc comment, and `Copy()` itself shares `*http.Request` (`context.go:122-156`). gin-contrib/timeout runs the chain on a second goroutine with the same context (`timeout/timeout.go:65-77`).
2. **`*gin.Context` as `context.Context` is never cancelled by default**: `ContextWithFallback` is false, so `Done()` is nil (`context.go:1494-1515`). Code that passes `c` to a DB call gets no client-disconnect cancellation unless the flag is set or `c.Request.Context()` is used.
3. **No request body limit anywhere**: no `MaxBytesReader` in Gin or contrib; JSON/XML/YAML decode, protobuf/BSON/plain `io.ReadAll`, `GetRawData`, `ShouldBindBodyWith`, httpsign's digest and gin-contrib/gzip request decompression (opt-in via `WithDecompressFn(DefaultDecompressHandle)`; a gzip bomb when on) are all unbounded. Gin only maps a user-installed `MaxBytesError` to 413 (`context.go:835-842`).
4. **Trusted proxies default to everything** (`0.0.0.0/0`, `::/0`), with only a debug-mode warning; `TrustedPlatform` headers and Unix-socket peers are trusted without checks; `Scheme()`, contrib `location` and `secure`'s SSL detection trust forwarded headers from any client.
5. **Validation errors speak Go field names**: the validator is go-playground v10 on the `binding` tag with no tag-name function (`binding/default_validator.go:93-98`); form-mapping errors are raw `strconv` errors without the field; untagged fields bind by Go field name; unknown JSON fields are accepted. `Bind*` answers 400/413 with an empty body.
6. **Validation is skipped silently** for protobuf, BSON and plain binders, for unknown Content-Types (which fall to `Form`, no 415), and globally after `DisableBindValidation()`.
7. **Render errors leave the status already chosen**: a JSON marshal failure records `c.Errors`, aborts, and the response goes out as the requested status (often 200) with an empty body (`context.go:1201-1215`, `gin.go:752`).
8. **Errors are collected, not handled**: `c.Errors` has no default consumer; `ErrorLogger()` writes all of them, private ones included, to the client.
9. **Registration mistakes panic** at the call (route conflicts, bad wildcards, invalid method, > 62 handlers, static path with params, CORS config conflicts); there is no collected "check" step. Middleware added with `Use` after routes silently misses them.
10. **Recovery is opt-in** (only `Default()` installs it). In debug mode it logs the request dump with only `Authorization` masked; `zap`'s recovery logs the whole unredacted dump; `timeout` writes the panic stack to the client in debug mode.
11. **Debug is the default mode** (no `GIN_MODE`): route prints, warnings, `HTMLDebug` re-parsing templates per request, verbose recovery dumps.
12. **Slowloris defaults are partial**: `ReadHeaderTimeout` 10 s only on `Run`, `RunTLS`, `RunListener`; none on `RunUnix`, `RunQUIC`; no read/write/idle timeouts; gin-contrib/graceful sets 15/30/60/5 s.
13. **No auto HEAD or OPTIONS, 405 off by default** (wrong method → 404). Routing is case-sensitive; trailing-slash redirect is on and honours a sanitised client `X-Forwarded-Prefix`.
14. **Package globals change behaviour process-wide**: `binding.Validator`, `binding.EnableDecoder*`, `codec/json.API`, `gin.DefaultWriter`, mode; and in contrib, `requestid`'s header name and `timeout`'s buffer pool are overwritten by every `New()`.
15. **gin-contrib/cache keys on the URI only** and stores and replays all headers including `Set-Cookie`, across methods and users; `SiteCache` never stores; `CachePageAtomic` serialises all requests of a route.
16. **Security-middleware defects visible in source**: `secure.DefaultConfig()` drops `includeSubDomains` when `preload` is set; `cors` 403s disallowed origins, treats every Origin-bearing OPTIONS as a preflight, recompiles regex origins per request and allows `*` with credentials; `httpsign` compares signatures with `!=` and reads the body before authenticating; `gzip`'s decompressor continues after its 415; `authz` trusts the Basic username without the password.
17. **Sessions are not saved unless `Save()` is called**, store load errors are only logged, and the cookie is lost if the body was written first.
18. **Unsafe zero-copy** (`internal/bytesconv`) is used internally (Basic auth compare, render writes, plain binding of a fresh buffer); path params are substrings of `URL.Path` (not pooled memory), so no pooled bytes reach handlers through strings.
19. **Heavy core dependency set**: quic-go, mongo-driver (BSON), protobuf, ugorji msgpack, sonic, go-json, jsoniter, go-yaml, go-toml are linked into every Gin build (msgpack removable by tag).

## Docs-claimed but not in source

- **brotli**: the docs list it as a gin-contrib middleware; the cloned repo has no Go code at `1d7c8ad` (section 6.25).
- **`Bind*` "writes a 400 error and sets Content-Type text/plain"** (docs section 8, and the code comment at `context.go:778`): the code writes a bare status (400 or 413) with no body and no Content-Type (`context.go:832-849`).
- **timeout "recovers panics"**: only in debug mode does it answer 500 (with the stack in the body); in release mode the panic is re-raised (`timeout/timeout.go:91-103`).
- **gin-contrib/logger and slog default output `gin.DefaultWriter`** (their own doc comments): the code uses `os.Stderr` (`logger/logger.go:130`, `slog/slog.go:90`).
- **gin-contrib/secure "STSIncludeSubdomains"** as a working default: with `STSPreload` also true (as in `DefaultConfig`) the directive is not emitted (`secure/policy.go:65-72`).
- **`c.MsgPack`** (docs section 9 lists "c.MsgPack (render.MsgPack)"): no `Context.MsgPack` method exists (`grep -n 'func (c \*Context) MsgPack' context.go` empty); only `render.MsgPack`/`WriteMsgPack` (`render/msgpack.go:22-39`), usable through `c.Render`.
- **`c.YAML` as `application/x-yaml`** (docs section 9): the render sets `application/yaml; charset=utf-8` (`render/yaml.go:18`); `application/x-yaml` is only accepted for binding (`binding/binding.go:23`).
- **Not cloned, out of scope** (named by the docs, not among the 21 repos, so neither confirmed nor refuted): gin-contrib/csrf, size, sentry, rollbar, opengintracing, openmetrics, jwt, and gin-gonic/autotls, gin-gonic/examples.

## In source but not in the docs inventory

- **HTTP QUERY method**: `MethodQuery`, `RouterGroup.QUERY`, `IQueryRoutes`, and `Any` including QUERY (`routergroup.go:17-72`, `:176`) **(HEAD, not in CHANGELOG v1.12.0)**.
- **`Context.Scheme()`** trusting X-Forwarded-Proto and friends (`context.go:1077-1097`) **(HEAD, not in CHANGELOG v1.12.0)**.
- **`Context.PDF`** and `render.PDF` (`context.go:1283`, `render/pdf.go`) **(HEAD, not in CHANGELOG v1.12.0)**.
- **`Engine.ReadHeaderTimeout`** listed by the docs, but its scope is narrower than implied: not applied by `RunUnix`/`RunQUIC` (`gin.go:625-627`, `:667`).
- **413 for `*http.MaxBytesError` in `MustBindWith`** (`context.go:835-842`) **(HEAD, not in CHANGELOG v1.12.0)**.
- **`time_location` struct tag** and `unixnano` time format (`binding/form_mapping.go:446-475`).
- **`binding.MIMEMSGPACK`, `MIMEMSGPACK2`** and msgpack in `binding.Default` (`binding/binding.go:21-22`, `:107-108`).
- **`ContextRequestKey`/`ContextKeyType`** and `Value` returning the `*http.Request` or the `*gin.Context` itself (`context.go:52-54`, `:1527-1534`).
- **`ginS` package**: a process-global `gin.Default()` engine with 26 package functions (`ginS/gins.go:15`).
- **`codec/json` `Core`, `Encoder`, `Decoder` interfaces** (`codec/json/api.go`); the docs have `json.API` and the build tags but not these types.
- **`RouteInfo.HandlerFunc`**, `ResponseWriter.Unwrap` (`gin.go:75-80`, `response_writer.go:57`).
- **Static handler 404 path runs `noRoute` without global middleware** (`routergroup.go:264-270`).
- **`HTMLDebug` per-request template re-parse in debug mode** (`render/html.go:66-87`).
- **`X-Forwarded-Prefix` honoured in trailing-slash redirects** (`gin.go:813-818`).
- **Deprecated `AppEngine` flag still read**, logging on each `ClientIP` call (`context.go:1007-1011`); `appengine` build tag (`context_appengine.go`).
- **Escaped colon `\:` in route patterns** (`tree.go:253-265`).
- gin-contrib extras the docs list missed: cors regex-origin syntax `/re/` and the schema lists; secure `CustomFrameOptionsValue`, `SSLTemporaryRedirect`, `DontRedirectIPV4Hostnames`, `FeaturePolicy`, `BadHostHandler`, `STSPreload`; zap `Config.DefaultLevel`, `CustomRecoveryWithZap`; gzip `WithDecompressFn`, `WithDecompressOnly`, `WithCustomShouldCompressFn`, `DefaultDecompressHandle`; cache `CachePageWithoutQuery`, `CachePageAtomic`, `CachePageWithoutHeader`, `SiteCache`, memcached binary store; timeout `Writer`/`BufferPool`; requestid `WithHandler`; httpsign `WithValidator`, `WithRequiredHeaders`, date window 30 s; i18n `Loader`/`EmbedLoader`, `?lng=`; multitemplate `NewDynamic` and the `*Funcs`/`WithOptions` adders; graceful `Start`/`Stop`/`RunWithContext`, read-header 5 s; sse `Decode`; static `LocalFile`, `ServeRoot`; sessions `SetKeyPrefix`, `GetRedisStore`, `tester` package.
