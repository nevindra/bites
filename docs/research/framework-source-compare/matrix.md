# Matriks fitur: Fiber, Gin, Echo, Gorilla dan bites, dari source

Ditulis 2026-12-05. Dokumen ini menggabungkan tujuh inventory yang dibaca langsung dari source code (grep, sed, cat) pada 2026-12-05. **Tidak ada yang di-build atau dijalankan**: setiap perilaku di sini adalah apa yang tertulis di source, bukan hasil probe. Kalau sebuah sel bilang "panic" atau "bocor", itu dibaca dari baris kodenya, bukan dari program yang dijalankan.

# 1. Apa yang dibandingkan

| framework | repo dan versi | inventory |
|---|---|---|
| Fiber core | `gofiber/fiber` v3, commit `55f3db4` (`const Version = "3.7.0"`, HEAD di atau sedikit setelah v3.7.0), engine fasthttp v1.81.0 | [`fiber-core.md`](fiber-core.md) |
| Fiber middleware | repo yang sama, 33 package di `middleware/` | [`fiber-middleware.md`](fiber-middleware.md) |
| Fiber ekosistem | `gofiber/contrib` v3 `be51c1d` (24 package), `gofiber/storage` `8ce14b6` (33 backend), `gofiber/template` `983b598` (9 engine) | [`fiber-ecosystem.md`](fiber-ecosystem.md) |
| Gin | `gin-gonic/gin` `eb4d4b5` (v1.12.0 plus HEAD; item bertanda **(HEAD)** tidak ada di CHANGELOG v1.12.0) dan 21 repo gin-contrib (tag masing-masing di inventory) | [`gin.md`](gin.md) |
| Echo | `labstack/echo/v5` v5.4.7 (`59aacdd`) dan `echo-contrib` `1c1e57f` | [`echo.md`](echo.md) |
| Gorilla | mux `db9d1d0`, websocket `e064f32`, sessions v1.4.0 `bb4cd60`, handlers `9c61bd8`, csrf v1.7.3 `9dd6af1`, schema v1.4.1 `cd59f2f`, securecookie v1.1.2 `eae3c18`, rpc `4342b77` | [`gorilla.md`](gorilla.md) |
| bites | `2a01506`, belum ada tag | [`bites.md`](bites.md) |

**Yang tidak dibaca dari source** (jadi selnya ditulis "tidak dibaca", bukan "—"): `labstack/echo-jwt`, `echo-otel`, `echo-prometheus`; gin-contrib `csrf`, `size`, `jwt`, `sentry`, `opengintracing`, `openmetrics` dan `gin-gonic/autotls` (tidak di-clone); library `fasthttp/websocket` yang dipakai Fiber contrib websocket (default-nya sendiri, misalnya read limit, tidak diverifikasi). Repo gin-contrib `brotli` di-clone tapi tidak berisi kode Go sama sekali.

**Koreksi setelah verifikasi.** Satu agent memeriksa 50 sel acak terhadap source (41 cocok). Sembilan sel diperbaiki di tempat: panic di Gin `New()`, Echo dan Gorilla (net/http memulihkan dan menutup koneksi; hanya Fiber yang prosesnya mati), route ganda di bites (ditolak `app.Check()`, bukan panic), `request_id` (hanya kalau `RequestID()` dipasang), 415 dekompresi, timeout header dan idle Echo (efektif 30 s lewat `ReadTimeout`), dan `Redirect` Gin (201 diterima). Baris yang bisa ditutup `stdhttp` ditandai "jalur lambat".

## Cara membaca

- **Sitasi.** file:line ada di inventory masing-masing, bukan di sini. Matriks ini mengutip file dan section inventory. Singkatan: `fc` = fiber-core, `fm` = fiber-middleware, `fe` = fiber-ecosystem, `gin`, `echo`, `gor` = gorilla, `bites`. Contoh `[fm §6.19]` artinya section 6.19 di `fiber-middleware.md`.
- **Aturan sitasi bagian 2.** Sebuah baris di section N dari matriks fitur diambil dari section N di setiap inventory (taksonomi 20 section-nya sama). Kalau sebuah sel berasal dari section lain, section itu ditulis di selnya. Bagian 3, 4 dan 7 mengutip setiap baris. `[x ciri]` menunjuk section "Notable design traits" di inventory x, `[bites ciri]` section "What bites has that frameworks usually do not", `[fm konvensi]` daftar konvensi di awal fiber-middleware.md.
- **"—"** artinya grep inventory tidak menemukan apa-apa di framework itu. "tidak dibaca" artinya repo-nya tidak di-clone. "tidak dicatat" artinya inventory tidak menyebut perilakunya, jadi sel itu sengaja tidak diisi dari ingatan.
- **Status bites** memakai salah satu dari: `core`, `module <nama>`, `roadmap #N`, `not-goal (ADR NNNN)`, `tidak ada, tidak di roadmap`, `beda desain` (kebutuhannya dipenuhi bites dengan cara lain, caranya ditulis di sel bites). Nomor roadmap dan tier-nya dari [`docs/roadmap.md`](../../roadmap.md): item 2 sampai 14 adalah **Fairly important**, item 15 sampai 32 **Nice to have**, tier Important sedang kosong.
- **Penyimpangan dari daftar status itu**, dipetakan sekali di sini supaya tidak ada nomor atau ADR karangan:
  - circuit breaker, metric dan span klien keluar, dan redirect yang diikuti klien ada di bagian roadmap "Reopened, not placed" yang tidak bernomor (`roadmap.md:100`): ditulis `roadmap (tanpa nomor)`;
  - mengirim email adalah Not goal yang diputuskan maintainer tanpa ADR (`roadmap.md:92`): ditulis `not-goal (roadmap.md:92, tanpa ADR)`;
  - status `core (CLI)` dan `core (per-concern interfaces)` di bites.md ditulis `core` dan `beda desain`.
- **Aturan "tidak ada tapi ada cara terdokumentasi".** Kalau bites.md menulis "missing" tapi reference bites menunjukkan cara resmi yang memenuhi kebutuhan yang sama (misalnya header `Deprecation`/`Sunset` lewat `UseEach` yang membaca `RouteInfo.Deprecated`), statusnya `beda desain` dan masuk daftar 5C. Kalau tidak ada cara resmi, statusnya `tidak ada, tidak di roadmap` dan masuk daftar 5A.
- **Roadmap item 5 sudah basi**: `Idempotency-Key` di beberapa instance sudah dibangun sebagai `modules/pgidempotency` dan `modules/redisidempotency` (ada di surface golden), jadi statusnya `module`, bukan `roadmap #5` [bites legend].

---

# 2. Matriks fitur

## 1. Routing

| Fitur | Fiber | Gin | Echo | Gorilla | bites | Status bites |
|---|---|---|---|---|---|---|
| Daftar route per method | `Get/Post/...`, handler bertipe `any` (17 bentuk diterima, selain itu panic saat registrasi) | `GET/POST/...`; `Handle` panic kalau method bukan `^[A-Z]+$` | `GET/POST/...` panic saat error; `AddRoute` mengembalikan error | `Route.Methods(...)` sebagai matcher | `Router.Get/Post/...` mengembalikan `Route[In]` bertipe | core |
| Route hanya ada di Router dari policy | — | — | — | — | `app.Get` dan `app.Require()` tanpa policy tidak compile | core |
| Method `QUERY` (RFC) | `App.Query` | `QUERY` lewat `IQueryRoutes` **(HEAD)** | `QUERY` | lewat `Methods("QUERY")` | `Handle("QUERY", ...)` (token method apa pun) | core |
| Method bebas (PURGE, PROPFIND) | harus ada di `RequestMethods`, selain itu panic; request dengan method asing 501 | `Handle` method huruf besar apa pun | konstanta `PROPFIND`, `REPORT`; sisanya di map `anyOther` | string apa pun | `Handle(method, ...)` token apa pun; method kosong panic | core |
| Satu handler untuk semua method | `All` | `Any` (10 method) | `Any`, termasuk method tak dikenal | route tanpa matcher `Methods` | — | roadmap #18 |
| Param bernama | `:name`, pemisah `/ - .` | `:name`, satu per segmen; nama kosong panic | `:name` | `{name}`, default `[^/]+` | `{name}` plus field `path:"id"`; wildcard tanpa field (dan sebaliknya) ditolak | core |
| Beberapa param dalam satu segmen | ya | tidak (satu wildcard per segmen) | — | tidak dicatat | — | roadmap #18 |
| Param opsional | `:name?`, backtracking dibatasi 16 kali | — | — | — | — | roadmap #18 |
| Wildcard catch-all | `*`, `+`, berindeks `*1`/`+2` | `*name`, hanya di akhir (panic kalau tidak) | `*` | `PathPrefix` (tanpa anchor `$`, "/foo" cocok dengan "/foobar") | `{name...}` | core |
| Wildcard `+` (satu atau lebih) | ya | — | — | — | — | roadmap #18 |
| Constraint regex atau tipe di segmen | `:id<int;min(1)>`; **nama constraint yang salah dibuang diam-diam** | — | — | `{name:regexp}`; capture group di pattern panic | `pattern:"..."` memeriksa nilai setelah match (400, bukan route miss) | roadmap #18 |
| Constraint kustom | `RegisterCustomConstraint` (menimpa built-in dengan nama sama) | — | — | `MatcherFunc` | `Validate()` atau `pattern` setelah match | roadmap #18 |
| Literal setelah param dalam satu segmen (inline verb `/:id\:cancel`) | escape `\:` | escape `\:` | inline verb gaya Google AIP | literal di template | — (wildcard ServeMux harus satu segmen penuh) | tidak ada, tidak di roadmap |
| Routing berdasarkan header | — | — | — | `Headers`, `HeadersRegexp` | — | roadmap #18 |
| Routing berdasarkan query | — | — | — | `Queries` (jumlah pasangan ganjil mengembalikan `*Route` nil) | — | tidak ada, tidak di roadmap |
| Routing berdasarkan scheme atau matcher kustom | — | — | — | `Schemes`, `MatcherFunc` | — | tidak ada, tidak di roadmap |
| Routing berdasarkan host | `Domain(host)`, `DomainParam`; maks 16 label | — | `NewVirtualHostHandler(map)`, cocok persis termasuk port | `Host("{sub}.x")`, default `[^.]+` | — | roadmap #13 |
| Group / prefix | `Group`, `Route(prefix, fn)`, `RouteChain` | `Group`; maks 62 handler per chain; `Use` setelah route tidak berlaku diam-diam | `Group` (prefix digabung tanpa `/`); `Use` di group mendaftarkan route 404 catch-all | `Subrouter` | `Router.Group(prefix)`; prefix wajib diawali `/`, tidak diakhiri `/`; policy, middleware dan Provider ikut | core |
| Mount sub-app | `Use("/p", subApp)`, diratakan saat start | — (pakai `WrapH`) | — (hanya vhost) | `Subrouter` sebagai matcher | — | roadmap #18 |
| Mount handler net/http | 17 bentuk handler termasuk `http.Handler` (core mengimpor `net/http`) | `WrapH`, `WrapF` | `WrapHandler`, `WrapMiddleware` | bawaan | `stdhttp.Handle`, jalur lambat, tetap di belakang policy Router | core |
| App sebagai `http.Handler` | `adaptor.FiberApp` [fm §6.1] | bawaan | bawaan | bawaan | `stdhttp.Handler(app)` lewat koneksi in-memory | core |
| Route bernama | `Name`; nama dobel tidak ditolak (`GetRoute` ambil yang pertama) | — | `Route.Name`, default `METHOD:path` | `Name`; nama kedua jadi error route | tidak dinamai: URL dibangun dari tipe Input, nama operasi `OperationID` | beda desain |
| Reverse URL | `Route.URL(Map)`, `GetRouteURL`; nilai di-escape | — | `Reverse(values...)`; tidak di-escape, nilai hilang meninggalkan `:name` | `Route.URL`; nilai dicek ke pattern, path tidak di-escape | `Route[In].URL(in)` dari tipe Input; `*LinkError` menyebut route dan field | core |
| Daftar route | `GetRoutes`, `Stack()` (slice internal hidup) | `Routes()` | `Routes()` (slice internal) | `Walk` | `App.Routes()` urut registrasi | core |
| Pattern yang cocok, dari request | `FullPath`, `Route()` | `FullPath()` | `c.Path()`, `RouteInfo()` | `CurrentRoute`, `GetPathTemplate` | `RouteInfo` (untuk `UseEach`), `Outcome.Route`, atribut log `route` | core |
| Metadata bebas di route | — | — | — | `Route.Metadata` (`map[any]any`) | — (`RouteInfo` hanya punya field tetap) | tidak ada, tidak di roadmap |
| Hook saat route didaftarkan | `OnRoute`, `OnName`, `OnGroup` | — | `OnAddRoute` (error membatalkan) | — | `UseEach(build func(RouteInfo))` dipanggil Check per route | core |
| Route dihapus atau ditambah saat jalan | `RemoveRoute*` plus `RebuildTree` (tidak thread-safe) | — | `Router.Remove`, `NewConcurrentRouter` | — | — (router dibekukan saat Check) | roadmap #18 |
| Dispatch ulang di dalam request | `RestartRouting` | `HandleContext` | — | — | — | tidak ada, tidak di roadmap |
| Route dobel | dobel berurutan digabung jadi satu chain, tidak berurutan ditambahkan diam-diam (hanya tercapai lewat `Next`) | panic | **`New()` menimpa diam-diam** (`AllowOverwritingRoute: true`) | tidak dideteksi, yang pertama menang | ditolak `app.Check()` (RegistrationError) menyebut kedua pattern dan `file:line`-nya | core |
| Prioritas | match pertama urut registrasi | radix, static > param | static > param > any, backtracking | linier urut registrasi | yang paling spesifik menang (aturan ServeMux) | core |
| 404 | `ErrNotFound` ke ErrorHandler (teks) | teks `404 page not found`, `NoRoute` | `{"message":"Not Found"}`, `RouteNotFound` per path | `http.NotFoundHandler` (teks) | problem+json | core |
| 405 dan `Allow` | ya, `Allow` dari method yang cocok | **mati default** (method salah jadi 404) | ya, urutan method non-standar dari iterasi map | 405 **tanpa body dan tanpa `Allow`** | problem+json dengan `Allow` | core |
| HEAD otomatis dari GET | nyala | — | `AutoHandleHEAD` mati default | — | otomatis, `Content-Length` sama, tanpa body; `Router.Head` eksplisit menang | core |
| OPTIONS otomatis per path | — | — | 204 dengan `Allow` | — (`handlers.MethodHandler` 200 dengan `Allow` [gor §1]) | — (405 dengan `Allow`; preflight dijawab `CORS`) | tidak ada, tidak di roadmap |
| `OPTIONS *` | tidak dicatat | tidak dicatat | tidak dicatat | tidak dicatat | 204 dengan `Allow` berisi method app | core |
| Trailing slash, perilaku default | `/foo` dan `/foo/` handler yang sama (`StrictRouting` false) | redirect nyala (301 GET, 307 lainnya), membaca `X-Forwarded-Prefix` klien | dua route berbeda; middleware terpisah | `StrictSlash` mati; kalau nyala redirect 301 | dua path berbeda, tanpa redirect | core |
| Redirect trailing slash | — (tidak redirect) | ya, default | `AddTrailingSlash`/`RemoveTrailingSlash` [echo §6.20] | `StrictSlash(true)` | — | not-goal (ADR 0018) |
| Case sensitivity | **tidak case-sensitive** default | case-sensitive; `RedirectFixedPath` mati | case-sensitive | case-sensitive | case-sensitive, dicocokkan seperti dikirim | core |
| Pencocokan tanpa case dan perbaikan path | `CaseSensitive: false` default | `RedirectFixedPath`, `RemoveExtraSlash` (mati) | — | — | — | not-goal (ADR 0018) |
| Normalisasi path | selalu dinormalisasi RFC 3986 (dot segment dibuang) | opsional, mati | raw path dipakai; dot segment di static jadi 404 | `path.Clean` nyala, **301 sebelum routing** | tidak ada: `//`, `/./`, `/../` jadi 400 | core |

## 2. Context dan model handler

| Fitur | Fiber | Gin | Echo | Gorilla | bites | Status bites |
|---|---|---|---|---|---|---|
| Signature handler | `func(Ctx) error`, tapi routing menerima `any` | `func(*Context)`, tanpa return | `func(c *Context) error` | `http.Handler` | `func(ctx context.Context, in In) (Out, error)` | core |
| Context yang di-pool sampai ke handler | **ya**, `DefaultCtx`; `AcquireCtx`/`ReleaseCtx` diekspor | **ya**; `Copy()` masih berbagi `*http.Request` | **ya**, `*Context` | tidak | tidak (ADR 0008): Input, string, slice body, context, Socket tidak pernah didaur ulang | core |
| String zero-copy yang aliasing buffer | **ya** kecuali `Immutable: true` (`Params`, `Query`, `Get`, `Body`) | hanya internal; param adalah substring `URL.Path` | hanya internal untuk menulis respons | tidak | tidak | core |
| ctx batal saat klien putus | **tidak**: `Context()` = `context.Background()`, `Done()` nil | **tidak** default (`ContextWithFallback` false); `c.Request.Context()` | tidak dicatat (handler memakai `c.Request().Context()` dari net/http) | tidak dicatat (net/http) | ya; `Cause(ctx)`, `ErrClientGone` | core |
| Respons dari mana | efek samping ke ctx; dua kali tulis tidak dicegah | efek samping; ganti status setelah tulis dibuang | efek samping; `WriteHeader` kedua di-log lalu dibuang | `ResponseWriter` | hanya dari return value; handler tidak pernah memegang writer | core |
| Penyimpanan per request (`Set`/`Get`, Locals) | `Locals`, `Locals[V]` (nol kalau tipe salah) | `Set`/`Get`, getter bertipe nol diam-diam | `Get`/`Set`, `ContextGet[T]` mengembalikan error | `context.WithValue` | — (nilai sampai lewat Provider) | not-goal (ADR 0023) |
| Dependency injection | `State`, `Services` di app | — | — | — | `App.Provide[T, D]`, field tanpa Provider ditolak saat Check | core |
| State dan service yang dipegang app | `State()`, `SharedState()` (lewat Storage) | — | — | — | — (Provider dan Component) | not-goal (ADR 0023) |
| Lanjut / batal di chain | `Next()`, `RestartRouting` | `Next`, `Abort` (index 63, handler saat ini tetap jalan) | tidak ada `Abort`; return tanpa memanggil `next` | tidak memanggil `next.ServeHTTP` | `Next.Call(ctx)` mengembalikan `Response` | core |
| Tipe context kustom | `NewWithCustomCtx` | — | — | — | — (Provider) | beda desain |
| Akses engine mentah | `RequestCtx()` fasthttp | `c.Request`, `c.Writer` | `Request()`, `Response()` | bawaan | `Request` view read-only untuk middleware; tanpa writer | beda desain |
| Hijack koneksi | `Hijack` | `Writer.Hijack` | `Response.Hijack` | bawaan net/http | — (hanya rute WebSocket; `stdhttp` menolak `Hijack`) | beda desain |
| Accessor bertipe | `Params[V]`, `Query[V]`: gagal parse jadi nilai default, diam | getter bertipe: nol diam | generic helper: kosong jadi nol tanpa error, salah jadi `BindingError` | — | field Input bertipe; nilai salah 400 menyebut lokasinya | core |
| Jam app yang bisa dipalsukan | — | — | — | — | `Now(ctx)`, `Options.Clock` | core |
| ID unik | `ID()` (penghitung per koneksi fasthttp) | — | — | — | `NewID` (UUIDv7), `NewULID` pada jam app | core |

## 3. Binding dan validasi request

| Fitur | Fiber | Gin | Echo | Gorilla | bites | Status bites |
|---|---|---|---|---|---|---|
| Param path | `Bind().URI`, tag `uri` | `BindUri`, tag `uri`, selalu 400 | tag `param` | `mux.Vars` (`map[string]string`) | `path:"id"`; gagal decode 400 di `path.id` | core |
| Query | `Bind().Query`, tag `query` | `BindQuery`, tag `form` | tag `query`; lewat `Bind` hanya untuk GET/DELETE/HEAD/QUERY | `schema` atas `r.URL.Query()` | `query:"q"` | core |
| Header | `Bind().Header`, tag `header` | `BindHeader`, kunci dikanonikalisasi | `BindHeaders` (tidak lewat `Bind`) | — (net/http) | `header:"X-Token"` | core |
| Cookie | `Bind().Cookie`, tag `cookie` | — (`c.Cookie`) | — (`c.Cookie`) | — | `cookie:"theme"` | core |
| Semua sumber ke satu struct | `Bind().All`: presedensi URI > Body > Query > Header > Cookie, digabung "kalau field masih nol" | `Bind` (pilih binder dari Content-Type) | `Bind`: path, query, body; sumber berikutnya menimpa | — | satu Input datar, tiap field satu sumber; dua sumber di satu field ditolak | core |
| Field tanpa tag | tidak dicatat | **di-bind dengan nama field Go**, diam | hanya field bertag | tidak dicatat | field tanpa source tag diisi Provider tipenya; tidak ada Provider ditolak | core |
| Body JSON | `encoding/json`, dibatasi `BodyLimit` | tanpa batas ukuran, data sisa diabaikan | seluruh body dibaca ke memori, tanpa batas sendiri | — | field `Body`, codec sendiri di `jsontext`; 1 MiB (413), depth 64; `Body` di GET/HEAD/DELETE ditolak | core |
| Member JSON tak dikenal | diterima | diterima (global `EnableDecoderDisallowUnknownFields`) | diterima | — | 400 kecuali `AcceptUnknownMembers()` | core |
| Key query tak dikenal | diabaikan (`IgnoreUnknownKeys` true) | diabaikan | diabaikan | **`UnknownKeyError` default** | diabaikan default; `RejectUnknownQueryKeys` menyarankan key terdekat | core |
| Content-Type tak dikenal | `Bind().Body` jawab 422 | **jatuh ke binder `Form`**, tanpa 415 | 415 | — | 415 menyebut tipe yang diterima | core |
| Form urlencoded | `Bind().Form` | `Form`, `FormPost` | tag `form` | `schema.Decoder` | `Form` dengan tag `form:`, salah di `form.<name>` | core |
| Form multipart dengan file | field `*multipart.FileHeader`; form ter-encode ditolak | `FileHeader`; konstanta 32 MiB sendiri, lepas dari `MaxMultipartMemory` | `FileHeader` | — | `FormFile` (tipe di-sniff, bukan dipercaya); rule `accept`, `maxsize`, `width`, `height` | core |
| Multipart dibaca sambil datang | `StreamRequestBody`, `BodyStream` | — | — | — | `Body Upload`, `NextPart`, `MaxParts` | core |
| Body sebagai reader ukuran berapa pun | `BodyStream()` | `c.Request.Body` | `req.Body` | `r.Body` | `Body BodyReader` | core |
| Body bytes / teks | `Body()` | `Plain` (string atau `[]byte`, tanpa validasi) | — | — | `Body []byte`, `Raw[T]` | core |
| Body XML | `encoding/xml` | `XML` | `xml.Decoder`, tanpa batas | — | — (415) | roadmap #29 |
| Body YAML dan TOML | — | goccy/go-yaml, go-toml/v2 | — | — | — | roadmap #29 |
| Body MsgPack dan CBOR | ada tapi **mengembalikan error sampai codec dipasang** | MsgPack (ugorji, bisa dibuang dengan tag `nomsgpack`) | — | — | — | roadmap #29 |
| Body Protobuf dan BSON | — | `ProtoBuf`, `BSON`, **tanpa validasi** | — | — | — | roadmap #29 |
| Binder kustom per MIME | `RegisterCustomBinder` | `Binding` kustom | interface `Binder` | — | — (format baru kemungkinan berupa tipe body) | roadmap #29 |
| Body NDJSON bertipe | — | — | — | — | — (`BodyReader` memberi bytes) | roadmap #6 |
| JSON Patch | — | — | — | — | — | roadmap #13 |
| List dipisah koma | `EnableSplittingOnParsers` mati | `collection_format` csv/ssv/tsv/pipes | `BindWithDelimiter` | — | `query:"tags,comma"`, `header:"X,comma"` | core |
| Query bersarang / deep object | bracket dan dot; `maxKeySegments` 64, `maxSliceIndex` 1000 | struct datar tanpa prefix; struct/map di-`json.Unmarshal` dari string | bind ke map | path bertitik `a.0.b`, `MaxSize` 16000 | `map[K]V` (`?filter[name]=x`), maks 4 map, `MaxFields` 100 | core |
| Tag default | di modul eksternal `gofiber/schema` | `default=` | — | `default:` (pisah dengan pipa) | `default:"50"` | core |
| Required | `required` di `gofiber/schema` | `binding:"required"` | — | `required` (dicek ke key sumber) | field biasa wajib (400 `required`); kata `required` ditolak, opsional pakai `Opt[T]` | core |
| Absen, nol, null dibedakan | tidak: gabungan "masih nol" tidak bisa membedakan | pointer | kosong jadi nol tanpa error | `ZeroEmpty` | `Opt[T]`, `Null[T]`, `Opt[Null[T]]`; pointer ditolak | core |
| Tanggal dan waktu | tidak dicatat | `time_format`, `unix*`, `time_utc`, `time_location` | tag `format:"date"` dsb. | — | tipe `Date`; rule `date`, `datetime` | core |
| Unmarshaler skalar kustom | `ParserType` global | `BindUnmarshaler`, `TextUnmarshaler` | `BindUnmarshaler`, `TextUnmarshaler`, `UnmarshalParams` | `RegisterConverter`, `TextUnmarshaler` | `Options.Types`: `TextFormat[T]`, `JSONSchemaOf[T]`; tipe yang menulis JSON sendiri tanpa registrasi ditolak | core |
| Union bertanda di body | — | — | — | — | method discriminator di atas varian `Opt` | core |
| Mesin validasi | `StructValidator`; **nil berarti validasi dilewati diam-diam** | go-playground/validator di tag `binding` | interface `Validator`; nil berarti `ErrValidatorNotRegistered` (500) | hanya `required` | tag `validate` diparse bites sekali saat Registration | core |
| Rule salah ditolak sebelum request pertama | — | tidak dicatat | — | — | kata asing, rule yang tak cocok dengan tipe, regex di luar subset RE2/ECMA-262, tag framework lain (`binding`, `minLength`) ditolak | core |
| Rule kustom didaftarkan saat jalan | lewat validator sendiri | `RegisterValidation` | validator sendiri | — | — (method `Validate()`) | not-goal (ADR 0021) |
| Rule lintas field | tidak dicatat | tidak dicatat (go-playground) | tidak dicatat | — | ditolak sebagai tag; ditulis di `Validate()` dengan `Invalid(&in.Field)` | beda desain |
| Error validasi menyebut nama wire | error validator dikembalikan apa adanya | **nama field Go** (`'T.Field'`), error `strconv` tanpa nama field | `Bind`: **disembunyikan** (`{"message":"Bad Request"}`); `ValueBinder` menyebut field | `MultiError` dengan kunci path form | lokasi wire `body.lines[2].qty`, `form.cover` | core |
| Body jawaban bind gagal | dikembalikan ke handler; mode auto: `"Bad request: "` plus teks decoder | 400/413 **tanpa body** | `{"message":...}` | error bertipe, ditulis app | problem+json 400 berisi field | core |
| Codec JSON bisa ditukar | `JSONEncoder`/`JSONDecoder` | build tag sonic, go-json, jsoniter; `json.API` variabel | `JSONSerializer` | — | — | not-goal (ADR 0015) |
| Binder fluent bertipe | `Params[V]` | — | `ValueBinder` (~90 method) | — | Input bertipe | beda desain |

## 4. Respons dan rendering

| Fitur | Fiber | Gin | Echo | Gorilla | bites | Status bites |
|---|---|---|---|---|---|---|
| JSON | `JSON` | `JSON`; **error marshal meninggalkan status (sering 200) dengan body kosong** | `JSON`; status ditunda sampai tulis pertama, jadi error serializer bisa jadi 500 | — | return `T`; 2 alokasi per request JSON bertipe | core |
| Status sebagai tipe | `Status(code)` | argumen `code` | argumen `code` | `WriteHeader` | `OK[T]`, `Created[T]` (`Location`), `Accepted[T]`, `NoContent`, `NotModified` | core |
| Beberapa jawaban dari satu handler, dicek compiler | — | — | — | — | `OneOf2/3/4`, atau interface plus `Returns[T]()` | core |
| JSON indented / `?pretty` | — | `IndentedJSON` | `JSONPretty`; `?pretty` hanya di docs, tidak ada di source | — | — | roadmap #21 |
| JSONP | callback disanitasi, `nosniff` | callback di-escape `JSEscapeString` | callback divalidasi, salah 400 | — | — | roadmap #21 |
| JSON berprefix anti-hijack, ASCII JSON | — | `SecureJSON` (`while(1);`), `AsciiJSON` | — | — | — | roadmap #21 |
| XML | `XML` | `XML` | `XML`, `XMLPretty` (status ditulis sebelum encode) | — | — | roadmap #29 |
| YAML dan TOML | — | `YAML` (`application/yaml`), `TOML` | — | — | — | roadmap #29 |
| Protobuf, BSON, MsgPack, CBOR | `CBOR`, `MsgPack` error sampai dikonfigurasi | `ProtoBuf`, `BSON`, MsgPack (lewat `render`, tidak ada `c.MsgPack`) | — | — | — | roadmap #29 |
| Content negotiation | `Format(...)`, `Vary: Accept`, 406 | `Negotiate`; **q-value diabaikan**, 406 tanpa body | — | — | — | roadmap #29 |
| Format otomatis | `AutoFormat` (html, json, txt, xml, msgpack, cbor) | — | — | — | — | roadmap #29 |
| Teks | `SendString` | `String` | `String` | — | `Text` | core |
| Bytes dengan Content-Type | `Send` | `Data`; `PDF` **(HEAD)** | `Blob` | — | `Bytes{ContentType}` | core |
| String HTML | lewat `Type("html")` | `HTML` (template) | `HTML`, `HTMLBlob` | — | — | not-goal (ADR 0078) |
| Template | `Render` plus 9 engine di `gofiber/template`; tanpa engine, file dibaca dan diparse ulang tiap panggilan | `LoadHTML*`; **mode debug (default) parse ulang tiap request** | interface `Renderer`, dirender ke buffer dulu | — | — | not-goal (ADR 0078) |
| Redirect | `Redirect().To`, default 303, **target tidak dicek** | `Redirect`, panic di luar 300-308 kecuali 201 | `Redirect`, 300-308 selain itu 500, URL tidak disanitasi | — | `Redirect` 307, `RedirectPermanent` 308, `SeeOther` 303; 301/302 sengaja tidak ada; `Location` kosong jadi 500 yang di-log | core |
| Redirect back | `Back` (Referer same-origin) | — | — | — | — | not-goal (ADR 0078) |
| Flash message | cookie `fiber_flash` **tidak ditandatangani**, `WithInput` menyalin seluruh form termasuk password | lewat sessions `AddFlash` | lewat gorilla sessions | `AddFlash`, `Flashes` | — | not-goal (ADR 0078) |
| Kirim file | `SendFile`; `ByteRange` mati default, cache handler 10 s | `File` (path dari pemanggil, tanpa batas root) | `File`, `FileFS` (`http.ServeContent`) | — | `File` (`FileRoot`, `FileFS`, `FileOpen`, `FileBytes`) | core |
| Nama file attachment non-ASCII | RFC 5987 `filename*` | `filename*=UTF-8''` | **tanpa `filename*`** | — | RFC 2231 lewat `mime.FormatMediaType` | core |
| Streaming | `SendStream`, `SendStreamWriter` | `Stream` (pakai `CloseNotifier` yang deprecated) | `Stream` (`io.Copy`) | — | `Stream{Write, Live}`; `*Stream` dan HEAD yang mengembalikan stream ditolak | core |
| Server-sent events | `middleware/sse` [fm §6.31] | `SSEvent` plus encoder gin-contrib/sse | — | — | `Events[T]` JSON bertipe per event | core |
| 103 Early Hints | `SendEarlyHints` | — | — | — | — | roadmap #20 |
| Trailer HTTP | — (trailer masuk dibuang) | — | — | — | — | roadmap #20 |
| Tutup koneksi tanpa jawaban | `Drop()`, `End()` | — | — | — | — | roadmap #20 |
| HTTP/2 server push | — | `Writer.Pusher()` | `Push` di writer gzip [echo §6.4] | — | — | tidak ada, tidak di roadmap |
| Set cookie | struct `Cookie`; **cookie tidak valid dibuang diam**; SameSite string | `SetCookie` meng-`QueryEscape` nilai; SameSite tidak diset default | cookie net/http | `sessions.NewCookie` | `SetCookie`: `Secure` dan `HttpOnly` nyala, `SameSite` Lax default | core |
| Hook sebelum/sesudah tulis | — | — | `Response.Before`, `After` (jalan setelah setiap `Write`) | — | middleware menerima nilai `Response` | beda desain |
| Tabel wire setiap route | — | — | — | — | `App.WriteWireTable` | core |

## 5. Error handling

| Fitur | Fiber | Gin | Echo | Gorilla | bites | Status bites |
|---|---|---|---|---|---|---|
| Handler error terpusat | `Config.ErrorHandler` | — (error menumpuk di `c.Errors`, tidak ada yang menulisnya) | `HTTPErrorHandler` | — | error yang dikembalikan; `Options.ErrorMapper`; tipe dengan `HasStatus` | core |
| Body error default | text/plain; **error selain `*fiber.Error` mengirim `err.Error()` ke klien** | tanpa body; `ErrorLogger()` mengirim error private ke klien | `{"message": ...}`, error dibungkus disembunyikan; `exposeError` menambah teks error | teks polos per package | problem+json; 500 tanpa detail | core |
| problem+json (RFC 9457) | — | — | `ProblemDetailsHTTPErrorHandler`, opt-in, tanpa daftar field | — | selalu, untuk setiap error termasuk 404, 405, 413, 415, 431, 500, 503, dengan `request_id` kalau middleware `RequestID()` dipasang | core |
| Tipe error dengan status | `Error{Code, Message}`, 40 `Err*` | `Error{Err, Type, Meta}`, flag `ErrorTypePrivate/Public` | `HTTPError`, 12 sentinel, `HTTPStatusCoder` | `securecookie.Error`, error schema bertipe | `StatusError`, `NewError`, `BadRequest`... `GatewayTimeout`, `WithMembers[T]` | core |
| Error asing dipetakan ke status | `errors.As` ke `*Error` | — | `HTTPStatusCoder` | — | `Options.ErrorMapper`; 4xx tidak di-log, 5xx di-log dengan aslinya | core |
| Error tak dikenal | 500 plus teks error | tidak dicatat (tidak ada handler) | 500, **handler default tidak me-log** | — | 500 tanpa detail, di-log dengan error-nya | core |
| Panic dipulihkan default | **tidak**: panic mematikan proses kecuali `middleware/recover` | `Default()`: ya, 500 tanpa body (`Recovery`); `New()`: net/http memulihkan: log `http: panic serving`, koneksi ditutup tanpa jawaban, proses tetap jalan | Echo tidak; net/http memulihkan: log `http: panic serving`, koneksi ditutup tanpa jawaban, proses tetap jalan; `Recover` opt-in | Gorilla tidak; net/http memulihkan: log `http: panic serving`, koneksi ditutup tanpa jawaban, proses tetap jalan; `RecoveryHandler` opt-in | selalu, tidak bisa dimatikan; 500 atau koneksi ditutup saat streaming | core |
| Body jawaban panic | lewat ErrorHandler (500) | 500 tanpa body; mode debug me-log dump request, hanya `Authorization` yang disamarkan | `PanicStackError` berisi stack semua goroutine; dengan `exposeError` stack sampai ke klien | 500 tanpa body | 500 tanpa detail; stack di log dan `Outcome.Stack` | core |
| Error setelah body ditulis | ErrorHandler menimpa body | status sudah terkirim, body kosong/sebagian | diabaikan handler default | — | tidak mungkin: respons dari return value | core |
| Error protokol (413, 431, 408) | chain `Use` diputar ulang lalu ErrorHandler | tidak dicatat (net/http) | tidak dicatat (net/http) | — | problem+json (dengan `request_id` kalau `RequestID()` dipasang) | core |
| Body 404/405 kustom | lewat ErrorHandler | `NoRoute`, `NoMethod` | `RouteNotFound`, handler di `RouterConfig` | `NotFoundHandler`, `MethodNotAllowedHandler` | tanpa hook; middleware app menulis ulang `Response` 404/405 | core |
| Halaman error HTML | lewat ErrorHandler | lewat `NoRoute` | lewat handler | lewat handler | — | not-goal (ADR 0078) |
| Kesalahan registrasi | panic satu per satu | panic | panic; `AddRoute` mengembalikan error; `Match` mengumpulkan error satu panggilan | **diam**: route dengan error tidak pernah match | `RegistrationErrors` semuanya sekaligus, tiap item menyebut route, field dan `file:line` | core |
| Status error di OpenAPI | — | — | — | — | `ErrorStatuses`, `ErrorStatus[T]` | core |

## 6. Model middleware

Middleware per fungsi (CORS, logger, recover, ...) ada di bagian 3. Di sini hanya cara middleware ditulis dan dipasang.

| Fitur | Fiber | Gin | Echo | Gorilla | bites | Status bites |
|---|---|---|---|---|---|---|
| Bentuk middleware | `Handler` plus `c.Next()` | `HandlerFunc` | `MiddlewareFunc(next) HandlerFunc` | `func(http.Handler) http.Handler` | `Middleware.Serve(ctx, Request, Next) (Response, error)`; tidak memegang writer | core |
| Middleware sebelum routing | `Use` cocok prefix, urut dengan route; `SkipUnmatchedRoutes` membuatnya tidak jalan untuk 404/405 | `Use` global jalan untuk 404 | `Pre` | middleware router **tidak** jalan untuk 404/405 | `App.Use` sebelum routing, melihat 404/405/preflight | core |
| Middleware per route | handler tambahan | handler tambahan | argumen `m...` | `Route.Use` | opsi route `Use(...)` | core |
| Middleware ditambah setelah route | urut registrasi | **tidak berlaku untuk route yang sudah ada, diam** | chain dikompilasi ulang di `Use` | — | urutan tetap: app, routing, group dan route, Provider dan policy, decoding, handler | core |
| Builder per route | `OnRoute` hook | — | `OnAddRoute` | — | `UseEach(build func(RouteInfo))`, dipanggil Check per route | core |
| Penempatan diperiksa | — | — | — | — | `Placement` (`AppOnly`, `NotOnApp`, `First`); CORS di group ditolak | core |
| Middleware menyatakan jawabannya di OpenAPI | — | — | — | — | `MiddlewareInfo.Answers` | core |
| Predikat skip | `Next func(c) bool` di setiap middleware, `skip.New` | `SkipPaths` di logger | `Skipper` di setiap config | — | — (dipasang di Router atau route yang tepat) | beda desain |
| Config salah | panic di `New` | panic (cors) | `XxxWithConfig` panic, `ToMiddleware()` mengembalikan error | **error opsi CORS dibuang** | refusal di Check atau panic di pemanggilan | core |

## 7. Auth

| Fitur | Fiber | Gin | Echo | Gorilla | bites | Status bites |
|---|---|---|---|---|---|---|
| Setiap route menyatakan siapa yang boleh | — | — | — | — | route tanpa policy atau `Public()` tidak compile, tanpa saklar | core |
| Basic auth | `basicauth` [fm §6.2]: user berisi hash, verifikasi kerja konstan | `BasicAuth` [gin §6.3]: compare header utuh konstan, scheme `Basic ` case-sensitive | `BasicAuth` [echo §6.1]: validator milik app | — | `BasicCredential` plus Provider app; 401 `Basic realm, charset="UTF-8"` | core |
| API key, satu kunci bersama | `keyauth`: validator wajib, tanpa helper constant-time | — | `KeyAuth`: validator wajib | — | policy `APIKey(header, key)`, constant time atas hash; key di query tidak dibaca | core |
| API key, banyak kunci | `keyauth` validator | — | `KeyAuth` validator | — | `APIKeyCredential`, Provider mencarinya | core |
| Parsing Bearer | `Bearer()`, `extractors.FromAuthHeader` | — | `KeyAuth` default `Authorization: Bearer` | — | `BearerCredential`; hilang 401 dengan `WWW-Authenticate`, rusak 400 `invalid_request` | core |
| Challenge RFC 6750 | `keyauth`, contrib `jwt` [fe §6.4] | — | — | — | `error="invalid_token"` pada 401 dari Provider | core |
| Verifikasi JWT | contrib `jwt` [fe §6.4]: algoritma dipin; **token hilang jadi 400** | tidak dibaca (gin-contrib/jwt) | tidak dibaca (`echo-jwt`) | — | `jwt.New[C]`; kunci menentukan algoritma, header token tidak pernah memilih | module jwt |
| JWKS | contrib `jwt`: refresh 1 jam, batas 5 menit, 10 s, 1 MiB | tidak dibaca | tidak dibaca | — | `jwt.JWKS(url, ...)` | module jwt |
| Menerbitkan dan refresh JWT | — | — | — | — | — | roadmap #13 |
| PASETO | contrib `paseto` [fe §6.5]: hanya v2, audience tetap `"gofiber.gophers"` | — | — | — | — | roadmap #24 |
| HTTP Signatures | — | `httpsign` [gin §6.16]: hanya HMAC | — | — | — | roadmap #24 |
| Kerberos / SPNEGO | contrib `spnego` [fe §6.9] | — | — | — | — | roadmap #24 |
| Casbin | contrib `casbin` [fe §6.6] | `authz` [gin §6.15] | contrib `casbin` [echo §7] | — | `UseEach` atau `Allow[D]` | roadmap #13 |
| Open Policy Agent | contrib `opa` [fe §6.7] | — | — | — | — | roadmap #13 |
| Policy kustom dan kombinasi | — | — | — | — | `Allow[D](fn)`, `AnyOf(p, more...)`, `Authenticated[T]()` | core |
| Login OAuth2 / OIDC (redirect, callback) | — (grep hanya menemukan `OAuthConfig` Swagger UI) | — | — | — | — (token OIDC bisa diverifikasi dengan `jwt.JWKS`) | tidak ada, tidak di roadmap |
| mTLS | `CertClientFile` [fc §14] | tidak dicatat | `TLSConfig` [echo §14] | — | `TLS(cfg)` dengan `ClientAuth`, `VerifiedChains()`; `ClientAuth` tanpa `ClientCAs` ditolak | core |
| URL bertanda tangan | — | — | — | — | `NewSigner`, `SignURL`, policy `SignedURL`; dicek sebelum Input di-decode | core |
| Hash password | `basicauth` memverifikasi bcrypt dan SHA | — | — | — | `password.Hasher` argon2id, memori dibatasi | module password |
| Sign-in dengan throttling | — | — | — | — | `auth.Accounts.Attempt`, hash umpan, 401 yang sama untuk setiap kegagalan | module auth |
| Scaffolding auth dan token API pribadi | — | — | — | — | `bites new -auth` (token `bt_`, hanya SHA-256 disimpan) | core |
| Captcha | contrib `hcaptcha` [fe §6.8]: verifikasi tanpa timeout | — | — | — | — | tidak ada, tidak di roadmap |

## 8. Session dan cookie

| Fitur | Fiber | Gin | Echo | Gorilla | bites | Status bites |
|---|---|---|---|---|---|---|
| Middleware session | `session` [fm §6.29]: disimpan otomatis setelah handler; `Session` di-pool, wajib `Release()` setelah `Store.Get` | `sessions` [gin §6.8]: **tidak disimpan kecuali `Save()`**, cookie hilang kalau body sudah ditulis | contrib `session` [echo §8]: hanya menaruh store gorilla di context, handler wajib `Save` | `sessions`: wajib `Save(r, w)` sebelum body | `NewSessions[T]`, `Session[T]`; `Set`/`Clear` disimpan framework setelah handler sebagai Set-Cookie jawaban | core |
| Nilai session bertipe | `GetAs[V]` di atas map | map tak bertipe | map tak bertipe (gorilla) | `map[interface{}]interface{}` dengan gob | `T` | core |
| Flag cookie session default | **Secure false, HttpOnly false**, SameSite Lax | dari gorilla: Secure true, **SameSite None**, tanpa HttpOnly | dari gorilla | CookieStore: Secure, **SameSite None, HttpOnly false**; FilesystemStore: tanpa ketiganya | `__Host-session`, Secure, SameSite Lax, MaxAge 24 jam | core |
| Session di dalam cookie | — (session selalu di Storage; `encryptcookie` terpisah) | `cookie.NewStore`: ditandatangani, terenkripsi kalau ada key kedua | lewat gorilla | `CookieStore` (securecookie) | default tanpa store: disegel AES-256-GCM di cookie | core |
| Store session in-memory di server | memory (default, tanpa batas ukuran) | `memstore` | lewat store pihak ketiga | — | — | tidak ada, tidak di roadmap |
| Store session Redis | `gofiber/storage/redis` [fe §17] | `redis` (redistore, redigo) | pihak ketiga | pihak ketiga | `redissession.New` | module redissession |
| Store session Postgres | `gofiber/storage/postgres` [fe §17] | `postgres` (pgstore) | pihak ketiga | pihak ketiga | `pgsession.New`, `Store.On(db)` dalam transaksi | module pgsession |
| Store session Memcached, Mongo, filesystem, SQL lain | storage `memcache`, `mongodb`, `mysql`, `sqlite3`, `mssql` [fe §17] | `memcached`, `mongodriver`, `mongomgo`, `gorm`, `filesystem` | pihak ketiga | `FilesystemStore` (eksperimental, tanpa GC file kedaluwarsa) | — | tidak ada, tidak di roadmap |
| Masa berlaku dan sliding | `IdleTimeout` 30 menit, `AbsoluteTimeout` 0 | `MaxAge` | gorilla `MaxAge` | `MaxAge` 30 hari | `MaxAge` 24 jam, `RefreshAfter` | core |
| Cabut session lain / semua milik satu user | `Destroy`, `Store.Delete(ctx, id)` | — | — | `MaxAge < 0` | `RevokeOthers`, `Sessions.RevokeOwner` (dengan `OwnerSessionStore`) | core |
| Uji kesesuaian store session | — | `sessions/tester` (`GetSet`, `Flashes`, ...) | — | — | `bitetest.TestSessionStore`, `TestOwnerSessionStore` | core |
| Membaca cookie | `Cookies(key)` (zero-copy) | `Cookie(name)` (di-unescape) | `Cookie(name)` | net/http | tag `cookie:"name"`, `Request.Cookie` | core |
| Nilai tersegel atau bertanda tangan | — di core; `encryptcookie` | — | — | `securecookie`: encrypt-then-MAC (AES-CTR plus HMAC-SHA256), nama cookie masuk MAC | `NewSealer[T](purpose, keys...)`, AES-GCM terikat purpose | core |
| Rotasi kunci | — | pasangan `keyPairs` | gorilla | `CodecsFromPairs`, `DecodeMulti` | kunci pertama menyegel, semua kunci membuka | core |
| Middleware enkripsi cookie apa pun | `encryptcookie` [fm §6.9] | — | — | — | — (`Sealer[T]` dipanggil di kode) | roadmap #23 |

## 9. Keamanan

CORS, CSRF dan header keamanan ada di bagian 3 (middleware). Baris di sini adalah perilaku core.

| Fitur | Fiber | Gin | Echo | Gorilla | bites | Status bites |
|---|---|---|---|---|---|---|
| Proxy dipercaya, default | tidak ada (`TrustProxy` false) | **semua** (`0.0.0.0/0`, `::/0`), hanya warning mode debug | v5: peer langsung; extractor XFF default percaya loopback, link-local, private | tidak membaca header apa pun default; begitu `ProxyHeaders` dipasang, **klien dipercaya** (tanpa daftar proxy) | tidak ada | core |
| Arah membaca X-Forwarded-For | tanpa `EnableIPValidation`, `IP()` mengembalikan header mentah (seluruh rantai) | kanan ke kiri, berhenti di hop tak dipercaya | kanan ke kiri | **entri paling kiri** (yang ditulis klien) | dari kanan; `X-Real-IP`, `CF-Connecting-IP` sebagai satu alamat | core |
| Header platform (CF-Connecting-IP, dsb.) | — | `TrustedPlatform` **tanpa validasi IP dan tanpa cek peer** | — | — | hanya dari `TrustedProxies` | core |
| Scheme dari header forwarded | hanya dari proxy dipercaya | `Scheme()` **percaya klien mana pun** **(HEAD)** | hanya dari peer private/loopback/unix | `ProxyHeaders` percaya klien | dari `TrustedProxies` saja; `X-Forwarded-Proto` sebagai header alamat ditolak | core |
| Unix socket dipercaya | hanya kalau `UnixSocket` | **selalu dipercaya** | — | — | `TrustedProxies.UnixSockets` | core |
| `Forwarded` RFC 7239 | — | — | middleware proxy membuangnya | `ProxyHeaders` membaca `Forwarded: for=` | ditolak sebagai header alamat | roadmap #12 |
| PROXY protocol | — | — | — | — | `ProxyProtocol()` per listener, hanya dari proxy dipercaya | core |
| URL publik di balik proxy | `BaseURL`, `Hostname` | contrib `location` (`X-Forwarded-Host`, `X-Host` dari klien mana pun) [gin §6.17] | — | — | `Request.PublicURL`, `PublicHost`, `PublicPrefix` | core |
| Allow-list `Host` (DNS rebinding) | `hostauthorization` [fm §6.16] | `secure.AllowedHosts` [gin §6.6] | — | — (`CanonicalHost` hanya redirect) | — | roadmap #13 |
| Batas body default | **4 MiB** (413) | **tidak ada** | **tidak ada** (`BodyLimit` opt-in) | tidak ada | **1 MiB** (413) | core |
| Batas ukuran header | `ReadBufferSize` 8 KiB (431) | tidak diset (net/http) | tidak diset | — | `MaxHead` 8 KiB (431) | core |
| Penjaga request smuggling | CL dan TE bersamaan: koneksi ditutup | tidak dicatat (net/http) | tidak dicatat | tidak dicatat | parser HTTP/1.1 ketat yang menolak apa pun yang bisa dibaca dua cara (ADR 0045) | core |
| Path traversal di file statis | `fspath.Valid`; root kosong panic | `http.Dir`; contrib `static` `Exists` bisa mengintip di luar root [gin §6.24] | dot dan segmen kosong ditolak | — | `os.Root`, `fs.ValidPath`, symlink keluar ditolak | core |
| Nama file upload | `SaveFile` memakai path pemanggil apa adanya | `SaveUploadedFile` apa adanya | — | — | key storage tidak bisa keluar store (`ErrInvalidKey`) [bites §9] | module storage |
| Tipe isi upload di-sniff | — | — | — | — | `FormFile.ContentType` di-sniff, tipe deklarasi tidak dipercaya | core |
| Bom dekompresi | setiap coding dibatasi `BodyLimit`, jumlah coding dibatasi | contrib gzip **tanpa batas** | `Decompress` 100 MB | — | `MaxBody` menghitung ukuran setelah decode | core |
| Rahasia yang tidak tercetak | — | — | — | — | `Secret`, `Key` mencetak `[secret]` di setiap formatter, logger, JSON | core |
| Penjaga TLS 1.3 early data (425) | `earlydata` [fm §6.8] | — | — | — | — | roadmap #25 |
| WAF | contrib `coraza` [fe §6.12]: tanpa rule default, respons tidak diperiksa | — | — | — | — | tidak ada, tidak di roadmap |

## 10. Rate limit, idempotency, circuit breaker, load shedding

| Fitur | Fiber | Gin | Echo | Gorilla | bites | Status bites |
|---|---|---|---|---|---|---|
| Rate limiter | `limiter` [fm §6.19]: fixed window 5 per menit default | — | `RateLimiter` [echo §6.13]: token bucket, store wajib | — | `limit.NewRate`: token bucket per key, IPv6 per /64, store memori 100.000 key | core |
| Sliding window | `SlidingWindow{}` | — | — | — | — (token bucket) | beda desain |
| Header rate limit | `X-RateLimit-*`, `Retry-After` | — | `X-RateLimit-*`, `Retry-After` lewat `AllowContext` | — | `RateLimit`, `RateLimit-Policy`, `Retry-After` | core |
| Store rate limit bersama | `Storage` apa pun; **increment tidak atomik antar instance** | — | interface saja (Redis di Echo Pro, tidak dibaca) | — | `pgratelimit`, `redisratelimit` (satu skrip Lua) | module pgratelimit, module redisratelimit |
| Idempotency-Key | `idempotency` [fm §6.17]: `X-Idempotency-Key` 36 karakter, duplikat menunggu lock | — | — | — | `idempotency.New`: `Idempotency-Key`, duplikat saat berjalan 409, gagal tertutup saat store error, spec TLA+ | core |
| Store idempotency bersama | `Storage` plus `Locker` in-process | — | — | — | `pgidempotency`, `redisidempotency` | module pgidempotency, module redisidempotency |
| Circuit breaker | contrib `circuitbreaker` [fe §6.10] | — | — | — | — | roadmap (tanpa nomor) |
| Load shedding | contrib `loadshed` [fe §6.11]: CPU host | — | — | — | `limit.Concurrency`: antrean terbatas, `MaxWait` 1 s, 503 dengan `Retry-After` | core |
| Batas koneksi | `Concurrency` 262.144 | — | — | — | `Limits.MaxConns` 90% batas fd | core |
| Upload berjalan per route | — | — | — | — | `MaxInFlight(n)`, 503 sebelum `100 Continue` | core |
| Retry panggilan keluar | addon `retry` di klien, opt-in [fc §20] | — | `ProxyConfig.RetryCount` (hanya 502) [echo §6.12] | — | `httpclient.Retry`; request terkirim diulang hanya kalau idempotent | module httpclient |

## 11. Kompresi dan caching

| Fitur | Fiber | Gin | Echo | Gorilla | bites | Status bites |
|---|---|---|---|---|---|---|
| Kompresi respons gzip | `compress` [fm §6.4] | contrib `gzip` [gin §6.7]: level salah diganti 4 diam-diam, `q=0` tidak dihormati | `Gzip` [echo §6.4] | `CompressHandler` [gor §6]: token persis, `gzip;q=0.8` mematikan kompresi | `Options.Compression`, **mati default**; gzip untuk body 1 KiB ke atas | core |
| Brotli | `compress` | repo contrib `brotli` **kosong** | — | — | `brotli.Encoder()` | module brotli |
| zstd | `compress` | — | — | — | `zstd.Encoder()` | module zstd |
| deflate | `compress` | — | — | `CompressHandler` | — | tidak ada, tidak di roadmap |
| Ukuran minimum | tidak ada di source Fiber | `minLength` 0 | `MinLength` 0 | tidak ada | 1 KiB; di bawahnya ditolak | core |
| Dekompresi request | **selalu nyala** di `Body()` (gzip, br, deflate, zstd) | `DefaultDecompressHandle` opt-in, tanpa batas | `Decompress` gzip, 100 MB | — | mati default (415: kirim tanpa kompresi); dengan `Decompression` 415 menyebut coding yang diterima; gzip di core, br/zstd di module | core |
| File statis pra-kompresi | `Compress: true`, sibling dibuat dan di-cache | — | — | — | kembaran `.br`, `.zst`, `.gz` dipilih dari bobot `Accept-Encoding` | core |
| ETag pada jawaban JSON | middleware `etag` [fm §6.11]: crc32 body, hanya 200 | — | — | — | `ETagOf(version)`, `WeakETagOf`, `ETagOfBody()` | core |
| `If-None-Match` 304 | middleware `etag`, `Fresh()` | hanya lewat `http.ServeFile` | hanya lewat `http.ServeContent` | — | 304 untuk JSON dan file | core |
| `If-Match` 412 / 428 | — | — | — | — | Input `IfMatch`, `IfMatch.Check` | core |
| `If-None-Match: *` saat tulis, validator tanggal di JSON | — | — | — | — | — | roadmap #4 |
| Cache-Control file statis | `MaxAge` 0 (tanpa `public`) | — | — | — | nama ber-hash setahun `immutable`, lainnya `no-cache` | core |
| Cache respons | `cache` [fm §6.3]: ketat, sadar kredensial, 1 MiB | contrib `cache` [gin §6.9]: key URI saja, **memutar ulang `Set-Cookie`** | — | — | — | roadmap #9 |
| Cache aplikasi bertipe dengan TTL | lewat `Storage` | `persistence` (go-cache, Redis, memcached) | — | — | `cache.New`, `Remember(..., Exclusive(), StaleFor(d))` | module cache |
| Lock atomik | — | — | — | — | `Cache.Lock`, `TryLock`; spec TLA+ `cache-lock` | module cache |
| Penggabungan request (coalescing) sebagai middleware | — | `CachePageAtomic` (satu mutex per route) | — | — | — (`Remember` menggabungkan di kode) | roadmap #9 |

## 12. File statis, upload, range

| Fitur | Fiber | Gin | Echo | Gorilla | bites | Status bites |
|---|---|---|---|---|---|---|
| Direktori statis | `static` [fm §6.32]: root kosong panic, cache 10 s | `Static`, `StaticFS` (GET dan HEAD) | `Static` dan middleware `Static`; **middleware di `Use` jalan sebelum guard route** | — (`http.FileServer` di contoh) | `Router.Static(prefix, Static{...})`, lewat policy Router | core |
| `embed.FS` | `FS` | `StaticFS`, contrib `EmbedFolder` | `StaticFS`, `MustSubFS` | — | `Static.FS`: dibaca sekali saat Registration, tiap file di-hash SHA-256 jadi ETag kuat | core |
| Fallback SPA | `NotFoundHandler` | — | `HTML5` | — | `Fallback` hanya untuk navigasi, jadi 404 API tidak tertutup | core |
| Listing direktori | `Browse` (mati) | `Dir(root, true)` | `Browse` (mati) | — | `http.FileServer` lewat `stdhttp.Handle` (jalur lambat) | beda desain (jalur lambat stdhttp) |
| Direktori tanpa slash | tidak dicatat | redirect `index.html` (`http.FileServer`) | redirect `prefix` ke `prefix/` | — | 404, tidak pernah redirect | core |
| Satu file sebagai route | `SendFile` | `StaticFile` | `File` | — | jawaban `File` | core |
| Range satu rentang | `ByteRange` mati default | lewat `http.ServeFile` | lewat `http.ServeContent` | — | `File` dan `Static`: 206, 416, `If-Range` | core |
| Beberapa rentang (multipart/byteranges) | dijawab utuh | tidak dicatat | tidak dicatat | — | dijawab utuh | roadmap #12 |
| Batas memori multipart | seluruh body di dalam `BodyLimit` | `MaxMultipartMemory` 32 MiB (binder punya konstanta sendiri) | `FormParseMaxMemory` 32 MB | — | `UploadMemory` 32 MiB untuk seluruh app, lalu file temp di `UploadDir` | core |
| Batas jumlah dan ukuran upload | `BodyLimit` | **tidak ada** | **tidak ada** | — | `MaxParts` 128, `MaxFields` 100, rule `maxsize` | core |
| Simpan upload | `SaveFile`, `SaveFileToStorage` | `SaveUploadedFile` | — | — | `storage.Store.PutFile` | module storage |
| Object storage (S3, lokal, memori) | storage `s3`, `minio` sebagai KV; objek kedaluwarsa tetap tinggal | — | — | — | `storage.NewS3`, `NewLocal`, `NewMemory`; objek maks 1 GiB | module storage |
| Presigned URL | — | — | — | — | `PresignGet`, `PresignPut` (15 menit) | module storage |
| Favicon | `favicon` [fm §6.13] | — | — | — | — (`Static` atau `File` bisa) | roadmap #22 |

## 13. Realtime

| Fitur | Fiber | Gin | Echo | Gorilla | bites | Status bites |
|---|---|---|---|---|---|---|
| Server WebSocket | contrib `websocket` [fe §6.1] (fork gorilla) | — | — (middleware proxy meneruskan upgrade) | `websocket.Upgrader`, RFC 6455 penuh, lolos Autobahn (README) | `Router.WebSocket[In, Out, Msg]`, tanpa read loop milik user | core |
| Cek Origin default | **semua origin diterima** kalau `Origins` kosong | — | — | same-origin; Origin kosong lolos; `Upgrade` yang deprecated menerima semua | host sendiri saja | core |
| Batas ukuran pesan default | **tidak ada** (wrapper); `event` 1 MiB | — | — | **0 = tanpa batas**, dihitung dari byte terkompresi | `MaxMessage` 64 KiB (1009), `ReassemblyBudget` 64 MiB | core |
| Heartbeat / ping | tidak ada; `event` 25 s plus 20 s | — | — | tugas app (pola di contoh chat) | `HeartbeatInterval` 30 s, `MissedPongs` 2 | core |
| Pembaca lambat / timeout tulis | tidak ada; `event` 10 s | — | — | deadline diset app | `SendQueue` 1 MiB, `SendBudget` 64 MiB; pembaca lambat ditutup, tidak di-buffer selamanya | core |
| permessage-deflate | `EnableCompression` mati | — | — | `EnableCompression` mati, hanya no-context-takeover | `Options.WebSocketCompression`, mati, no-context-takeover | core |
| Subprotocol | urutan preferensi server | — | — | urutan klien (komentar field bilang preferensi server) | — | roadmap #13 |
| Format pesan | mentah | — | — | mentah, plus `ReadJSON`/`WriteJSON` | JSON bertipe dua arah; pesan rusak 1007 | core |
| Pesan teks mentah | ya | — | — | ya | — | roadmap #17 |
| Broadcast dibingkai sekali | — | — | — | `PreparedMessage` | `realtime.Topics` dibingkai sekali dan dibagi | core |
| Topik / room | `websocket/event` pool lokal proses; socketio tanpa room | — | — | — (hub ada di `examples/`) | `realtime.NewTopics`, `Subscribe`, `Publish` | core |
| Broker antar instance | — | — | — | — | `pgnotify`, `redisbroker`, `natsbroker` | module pgnotify, module redisbroker, module natsbroker |
| Tutup semua socket milik satu user | — | — | — | — | `realtime.NewSocketOwners` | core |
| Socket.IO | contrib `socketio` [fe §6.3]: dikonfigurasi lewat variabel global, tanpa room, polling mati | — | — | — | — | roadmap #17 |
| Tutup saat shutdown | `event.CloseAll`, `socketio.Shutdown` dipanggil manual | — | — | — | `GoAwaySpread` 3 s, Close 1001 disebar | core |
| WebSocket lewat reverse proxy | tidak dicatat | — | `Proxy` meneruskan upgrade | — | — | roadmap #17 |
| Klien WebSocket keluar | — | — | — | `Dialer`, proxy HTTPS | — (hanya klien uji `bitetest`) | tidak ada, tidak di roadmap |
| Server-sent events | `sse` [fm §6.31]: heartbeat 15 s, tanpa broadcast | `SSEvent`, contrib `sse`: tanpa heartbeat, tanpa Last-Event-ID | — | — | `Events[T]`, `Topics.Events(key)` | core |

## 14. Server dan lifecycle

| Fitur | Fiber | Gin | Echo | Gorilla | bites | Status bites |
|---|---|---|---|---|---|---|
| Engine | fasthttp, HTTP/1.1 saja | net/http | net/http | net/http (milik user) | engine HTTP/1.1 sendiri, stdlib saja, koneksi idle diparkir di epoll | core |
| Listen | `Listen`, **default `tcp4`** (tanpa IPv6) | `Run`: argumen, lalu env `PORT`, lalu `:8080` | `StartConfig.Start(ctx, h)` | `http.Server` sendiri | `ListenAndServe(ctx, addr)`, menjalankan `Check` dulu | core |
| Beberapa listener | `Listener(ln)` | `RunListener`, `RunFd` | `Listener` | — | `Serve` per listener | core |
| Timeout header | `ReadTimeout` 0 = **tanpa batas** | `ReadHeaderTimeout` 10 s **(HEAD)**, tidak untuk `RunUnix`/`RunQUIC` | `ReadHeaderTimeout` tidak diset; efektif 30 s lewat `ReadTimeout` (fallback net/http) | milik user | `HeadTimeout` 10 s | core |
| Timeout baca body | 0 = tanpa batas | tidak ada | `ReadTimeout` 30 s (satu-satunya) | milik user | `BodyTimeout` 30 s (408), juga opsi route | core |
| Timeout tulis | 0 = tanpa batas | tidak ada | tidak diset | milik user | `WriteTimeout` 30 s | core |
| Timeout idle | 0 (jatuh ke `ReadTimeout`, jadi tanpa batas) | tidak ada | tidak diset; efektif 30 s (fallback ke `ReadTimeout`) | milik user | `IdleTimeout` 60 s | core |
| Timeout handshake TLS | tidak dicatat | tidak dicatat | tidak dicatat | — | `HandshakeTimeout` 10 s, handshake di goroutine sendiri | core |
| Limit yang bisa dimatikan | 0 = tanpa batas | — | `BodyLimit(0)` berarti nol byte | — | tidak ada yang bisa dimatikan; limit negatif ditolak | core |
| TLS | `CertFile`, `TLSConfig`; minimal TLS 1.2; setengah pasangan cert ditolak | `RunTLS` | `StartTLS`; TLS 1.2, ALPN `h2` | — | `TLS(*tls.Config)`; config nil, tanpa sumber cert, `h2` di `NextProtos` ditolak | core |
| Reload sertifikat | tidak dicatat | — | — | — | `LoadCerts`, `Certs.Reload`; reload gagal tidak mengubah apa pun | core |
| Tangkap ClientHello | `TLSHandler`, `ClientHelloInfo` | — | — | — | — | tidak ada, tidak di roadmap |
| Autocert / ACME | `AutoCertManager` | tidak dibaca (`autotls`) | — (dihapus di v5; hanya README) | — | `acme-tls/1` dijawab lewat `GetCertificate`; helper satu panggilan belum; `autocert` bisa dipakai kalau app disajikan lewat `stdhttp.Handler` di server net/http | roadmap #27 |
| HTTP/2 lewat ALPN | — | tidak dicatat (net/http) | ALPN `h2` saat `TLSConfig` nil | — | — (`h2` ditolak di engine); h2 bisa lewat `stdhttp.Handler` di server net/http (jalur lambat) | roadmap #15 |
| h2c | — | `UseH2C` (mati) | — (dihapus di v5) | — | — | roadmap #15 |
| HTTP/3 | — | `RunQUIC` (quic-go), tanpa timeout | — | — | — | roadmap #31 |
| Unix socket | `ListenerNetwork: "unix"`, mode 0770 | `RunUnix` (tanpa `ReadHeaderTimeout`) | `ListenerNetwork` apa pun | — | `ListenUnix(path, perm)`; perm 0 atau lebih dari 0o777 ditolak | core |
| Prefork / `SO_REUSEPORT` | `EnablePrefork` | — | — | — | — | roadmap #25 |
| PROXY protocol | — | — | — | — | `ProxyProtocol()` | core |
| Graceful shutdown | `Shutdown` menunggu tanpa batas; `GracefulContext`, `ShutdownTimeout` 10 s | contrib `graceful` [gin §6.22]: 30 s | `GracefulTimeout` 10 s | `srv.Shutdown` milik user | ctx `ListenAndServe`; `ShutdownGrace` 25 s; grace kurang dari dua kali delay ditolak | core |
| Readiness gagal sebelum drain | — | — | — | — | `ShutdownDelay`: `/readyz` 503 dari awal drain | core |
| Penanganan sinyal | tidak dicatat | contrib `graceful`: tidak ada | `Start` demo memakai `signal.NotifyContext` | — | tidak dipasang; `signal.NotifyContext` di `main` | core |
| Hook lifecycle | `OnListen`, `OnPreShutdown`, `OnPostShutdown`, `OnFork`, `OnMount` | contrib `graceful`: before/after shutdown | `BeforeServeFunc`, `OnShutdownError` | — | `Service{Start, BeforeShutdown, Stop}` | core |
| Service / Component dijalankan bersama app | `Config.Services` **dijalankan di dalam `fiber.New`** (I/O saat konstruksi, panic kalau gagal) | — | — | — | `App.Manage`: migrasi, cek dan start setelah bind, stop terbalik | core |
| Log pengaturan saat start | banner, `EnablePrintRoutes` | cetak route di mode debug | banner | — | setiap field `Options` satu baris, default atau diisi | core |
| Mode debug / release | — | `GIN_MODE`, **debug default** | — | — | — (satu perilaku) | beda desain |

## 15. Observability

| Fitur | Fiber | Gin | Echo | Gorilla | bites | Status bites |
|---|---|---|---|---|---|---|
| Logger terstruktur | package `log` global, baris teks | `DefaultWriter` teks | `*slog.Logger` JSON | — | `Options.Logger` (`*slog.Logger`), `Logger(ctx)` dengan `request_id`, `method`, `route` | core |
| Adapter zap, zerolog | contrib `zap`, `zerolog` [fe §6.17-6.18] | contrib `zap`, `logger` (zerolog), `slog` | — | — | — (slog saja) | beda desain |
| Hook di akhir request yang sebenarnya | — | — | — | — | `Observer` (`Start`, `End(ctx, req, Outcome)`) | core |
| Metrik Prometheus | contrib `prometheus` [fe §6.13]: registry privat, label pattern route, **endpoint tanpa auth** | — | contrib `echoprometheus` [echo §15] (deprecated): label `host` dari klien dan path mentah untuk 404, kardinalitas tanpa batas | — | `NewMetrics` tanpa dependensi, `MaxSeries` 10.000, `bites_metrics_dropped_total`, disajikan di belakang policy | core |
| Push gateway Prometheus | — | — | `RunPushGatewayGatherer` | — | — | tidak ada, tidak di roadmap |
| Exemplar trace di metrik | ya (default nyala) | — | — | — | — | tidak ada, tidak di roadmap |
| W3C traceparent di core | — | — | — | — | `Options.TraceContext`, `ParseTraceparent`, `TraceFrom` | core |
| Span OpenTelemetry server | contrib `otel` [fe §6.14]: panic dicatat tapi **tidak dipulihkan** | tidak dibaca (`opengintracing`) | tidak dibaca (`echo-otel`) | — | `otelbites.Tracing`; hanya SQLSTATE error database di span 5xx | module otel |
| Metrik HTTP OpenTelemetry | contrib `otel` | — | — | — | — | roadmap #12 |
| Jaeger, Zipkin | — | — | contrib (deprecated) `jaegertracing`, `zipkintracing` | — | — (module otel) | beda desain |
| Span SQL dan job | — | — | — | — | `otelpg.Statements`, `otelpg.Jobs` | module otelpg |
| Pelaporan error (Sentry) | contrib `sentry` [fe §6.15]: **panic ditelan**, jadi 200 | tidak dibaca | — | — | — | tidak ada, tidak di roadmap |
| APM (New Relic) | contrib `newrelic` [fe §6.16] | — | — | — | — | tidak ada, tidak di roadmap |
| pprof | `pprof` [fm §6.22], tanpa auth | contrib `pprof`, tanpa auth | contrib `pprof`, tanpa auth | — | `stdhttp.Handle(app.Require(...), "/debug/pprof/", http.DefaultServeMux)`, di belakang policy (guide `mounting-net-http.md`) | core (lewat stdhttp); endpoint first-party roadmap #22 |
| fgprof | contrib `fgprof` [fe §6.22] | — | — | — | `fgprof.Handler()` lewat `stdhttp.Handle` di Router `Require(policy)` | beda desain (jalur lambat stdhttp) |
| expvar | `expvar` [fm §6.12] | contrib `expvar` | — | — | `stdhttp.Handle` dengan `expvar.Handler()`, di belakang policy | core (lewat stdhttp); endpoint first-party roadmap #22 |
| Health / readiness | `healthcheck` [fm §6.14]: konstanta path, user yang memasang | — | — | — | `/livez`, `/readyz` **nyala default**, terikat ke drain dan `Readier` | core |
| Dashboard monitor | contrib `monitor` [fe §6.20], tanpa auth | — | — | — | — | tidak ada, tidak di roadmap |
| Uptime / status page | contrib `uptime` [fe §6.21] | — | — | — | — | tidak ada, tidak di roadmap |
| Cetak tabel route | `EnablePrintRoutes` | mode debug | — | — | `App.Routes()`, `bites mcp` tool `routes` | core |
| Dump body | tag `${body}`, `${resBody}` di logger | — | `BodyDump` [echo §6.2] (5 MB) | — | — | roadmap #7 |

## 16. Dukungan testing

| Fitur | Fiber | Gin | Echo | Gorilla | bites | Status bites |
|---|---|---|---|---|---|---|
| Request in-memory lewat engine asli | `App.Test`: jalur engine asli; panic handler tetap mematikan binary test | `httptest` plus `engine.ServeHTTP` | `httptest` plus `e.ServeHTTP` | `httptest` | `bitetest.New(t, app)`: jalankan `Check`, layani lewat koneksi in-memory | core |
| Builder context untuk uji handler | — | `CreateTestContext` | `echotest.ContextConfig`, `ServeWithHandler` | `SetURLVars` | — (selalu lewat engine) | beda desain |
| Asersi fluent | — | — | — | — | `Expect(status)`, `ExpectInvalid(locations...)`, `JSON[T]` | core |
| Klien uji WebSocket dan SSE | — | — | — | — (`Dialer` bisa dipakai) | `Client.Dial`, `Client.Events` | core |
| Jam palsu | — | — | — | — | `bitetest.NewClock`, `Advance`, `Settle` | core |
| Uji kesesuaian store | `gofiber/storage/testhelpers` (suite backend) | `sessions/tester` | — | — | `TestSessionStore`, `TestRateLimitStore`, `TestIdempotencyStore`, `TestBroker`, `cachetest`, `storagetest` | core |
| Database untuk test | contrib `testcontainers` [fe §16]: container sebagai Service | — | — | — | `pgtest.Open`: schema sendiri di `BITES_PG_URL`, dibuang di akhir, tanpa container | beda desain |
| Fake HTTP keluar | — | — | — | — | `httpclienttest.New(t)` | module httpclient |
| Golden dokumen API | — | — | — | — | `bitetest.Document`, `DiffDocuments` | core |

## 17. Storage, backend cache, database

| Fitur | Fiber | Gin | Echo | Gorilla | bites | Status bites |
|---|---|---|---|---|---|---|
| Interface KV generik | `Storage` [fe §17]: tanpa CAS, tanpa list key; **key atau value kosong diabaikan tanpa error** | `CacheStore` (cache) | — | `sessions.Store` | satu interface per kebutuhan (`SessionStore`, `limit.Store`, `idempotency.Store`, `cache.Store`, `realtime.Broker`, `storage.Store`) | beda desain |
| KV in-memory | `memory`: map tanpa batas, GC 10 s | go-cache, tanpa batas | — | — | `cache.NewMemory`: 10.000 entri, 64 MiB | module cache |
| Redis / Valkey | `redis`, `rueidis`, `valkey`; **`Reset` = `FLUSHDB`** | `redis` (cache, sessions) | — | pihak ketiga | `rediscache`, `redissession`, `redisratelimit`, `redisidempotency`, `redisbroker` | module rediscache, module redissession, module redisratelimit, module redisidempotency, module redisbroker |
| Postgres | `postgres`: membuat tabel saat `New`, panic kalau gagal | `postgres` (sessions) | — | pihak ketiga | `modules/pg` dan `pgcache`, `pgsession`, `pgratelimit`, `pgidempotency`, `pgnotify`, `pgjobs` | module pg |
| MySQL, MSSQL, SQLite | `mysql`, `mssql`, `sqlite3` sebagai KV | `gorm` (sessions) | — | — | — | roadmap #2 |
| Memcached | `memcache` (`Reset` mengosongkan seluruh server) | `memcached` (cache, sessions) | — | — | — | tidak ada, tidak di roadmap |
| MongoDB | `mongodb` | `mongodriver`, `mongomgo` (sessions) | — | — | — | tidak ada, tidak di roadmap |
| KV tertanam (badger, bbolt, pebble, leveldb) | ada; **bbolt mengabaikan TTL** | — | — | — | — | tidak ada, tidak di roadmap |
| KV cloud dan lainnya (DynamoDB, Firestore, Cloudflare KV, Cassandra, ScyllaDB, ClickHouse, Aerospike, Couchbase, etcd, NATS KV, Neo4j, SurrealDB, ArangoDB, Coherence, Ristretto, Azure Blob) | 20-an backend; Cloudflare KV menaikkan TTL di bawah 60 s jadi 60 s | — | — | — | — | tidak ada, tidak di roadmap |
| Layer SQL | — | — | — | — | SQL dideklarasikan di level package, disiapkan terhadap schema saat start (`pg.Pool.Check`) | module pg |
| ORM / query builder | — | — | — | — | — | not-goal (ADR 0099) |
| Deskripsi migrasi | — | — | — | — | `migrate.Set`, `migrate.FS` | core |
| Runner migrasi | — | — | — | — | `pgmigrate.Run`, advisory lock, checksum; spec TLA+ | module pgmigrate |
| Paginasi | middleware `paginate` [fm §6.21]: **cursor tanpa tanda tangan**, limit salah dijepit diam | — | — | — | `NewFeed`, `NewPage`, varian sorted; cursor rusak 400 `query.after` | module pg |
| Seed dan factory | — | — | — | — | `pg.Seed`, `NewFactory[T]` | module pg |
| Client Redis untuk data app sendiri | `StorageWithConn.Conn()` | — | — | — | — | roadmap #2 |

## 18. Job, antrean, cron, pub/sub

| Fitur | Fiber | Gin | Echo | Gorilla | bites | Status bites |
|---|---|---|---|---|---|---|
| Worker dan interval di proses | — (hanya `Services`) | — | — | — | `Worker`, `Every` | core |
| Cron | — | — | — | — | `Cron`; spec tanpa zona (`CRON_TZ=`) ditolak | core |
| Cron sekali antar instance | — | — | — | — | `pgjobs` `Kind.Cron`, `Kind.Every` | module pgjobs |
| Antrean job durable | — | — | — | — | `pgjobs`: lease 30 s dengan heartbeat, at least once, enqueue di transaksi pemanggil; spec TLA+ | module pgjobs |
| Pub/sub di proses | `websocket/event` pool lokal | — | — | — | `realtime.Topics`, `LocalBroker` | core |
| Pub/sub antar instance | — | — | — | — | broker `pgnotify`, `redisbroker`, `natsbroker` | module pgnotify, module redisbroker, module natsbroker |
| Consumer antrean pesan bertipe (Kafka, NATS, RabbitMQ) | — | — | — | — | — | roadmap #8 |
| Event bus di proses | — | — | — | — | — (reaksi adalah Kind `pgjobs` di transaksi perubahan) | not-goal (ADR 0112) |
| Kirim email | — | — | — | — | — | not-goal (roadmap.md:92, tanpa ADR) |

## 19. OpenAPI dan dokumentasi

| Fitur | Fiber | Gin | Echo | Gorilla | bites | Status bites |
|---|---|---|---|---|---|---|
| OpenAPI dari tipe handler | — (swaggo butuh anotasi dan CLI `swag`, keluaran Swagger 2.0) | — | — | — | OpenAPI 3.1 dari Input, rule, Provider, `Answers` middleware | core |
| Swagger UI | contrib `swaggo`, `swaggerui` [fe §19]: tanpa auth; **`log.Fatalf` kalau spec rusak** | — | — | — | `docsui.Mount`: versi CDN dipin, CSP tanpa script inline | module docsui |
| Scalar | — | — | — | — | `docsui` | module docsui |
| Deskripsi dari doc comment | — (anotasi swaggo) | — | — | — | `bites-doc` menulis `Descriptions`, `-check` untuk basi | core |
| Introspeksi route untuk dokumentasi | — | `Routes()` | `Routes()` | `GetPathTemplate`, `GetMethods`, `Walk` | `App.Routes()`, `OpenAPIDocument()` | core |
| OpenAPI 3.0.3, YAML, webhook, flow OAuth 2 | `swaggerui` menyajikan file YAML tulisan tangan | — | — | — | — | roadmap #10 |
| Klien TypeScript bertipe | — | — | — | — | `bites ts`, menolak yang tidak bisa ditipekan | core |
| Akses agent ke route, schema, docs | — | — | `llms.txt`, `CLAUDE.md` di repo Echo sendiri [echo §20] | — | `bites mcp` (MCP over stdio) | core |
| Dokumen dipegang ke file commit | — | — | — | — | `bitetest.Document` | core |

## 20. Config, env, i18n, CLI, lain-lain

| Fitur | Fiber | Gin | Echo | Gorilla | bites | Status bites |
|---|---|---|---|---|---|---|
| Config bertipe | — | — | — | — | `config.Load[T]`: flag, env, dotenv, JSON, YAML; rule `validate` yang sama | module config |
| Endpoint env var | `envvar` [fm §6.10] | — | — | — | — | roadmap #22 |
| i18n | contrib `i18n` [fe §6.19]: header `Accept-Language` mentah tanpa q-value | contrib `i18n` [gin §6.18]: sama | — | — | — | roadmap #30 |
| Kebijakan penamaan wire | — | — | — | — | `Options.Naming`, `SnakeCase` default | core |
| Generator proyek | — | — | — | — | `bites new [-auth]` | core |
| Klien HTTP keluar | `client` [fc §20]: fasthttp, **tanpa timeout default**, body respons maks 100 MiB | — | — | — | `httpclient.New`: timeout 30 s (tidak pernah tanpa), body maks 10 MiB | module httpclient |
| Klien mengikuti redirect | mati default; hanya GET/HEAD/QUERY; header auth dibuang lintas host; HTTPS ke HTTP ditolak | — | — | — | — | roadmap (tanpa nomor) |
| Cookie jar klien | `CookieJar` | — | — | — | — | tidak ada, tidak di roadmap |
| Reverse proxy | `proxy` [fm §6.23]: kebijakan SSRF ketat default | — | `Proxy` [echo §6.12]: balancer, retry 502 | — | `httputil.ReverseProxy` lewat `stdhttp.Handle` (body dibaca utuh sampai `MaxBody`, tanpa WebSocket); balancer belum | roadmap #13 (jalur lambat hari ini) |
| Load balancer | `Balancer`, `LBClient` | — | `NewRoundRobinBalancer`, `NewRandomBalancer` | — | — | roadmap #13 |
| JSON-RPC | — | — | — | `gorilla/rpc` (JSON-RPC 1.0 dan 2.0) | `gorilla/rpc` (sebuah `http.Handler`) lewat `stdhttp.Handle`; tidak bertipe dan tidak di OpenAPI | beda desain (jalur lambat stdhttp) |
| gRPC | — | — | — | — | — | roadmap #16 |
| Service discovery | — | — | — | — | — | roadmap #28 |

---

# 3. Matriks middleware

Satu baris per kebutuhan, digabung dari semua middleware yang dikirim salah satu dari keempatnya atau contrib-nya: 33 package `middleware/` Fiber, 24 package contrib Fiber, middleware bawaan Gin dan 21 repo gin-contrib, 22 middleware Echo dan 6 package echo-contrib, serta gorilla/handlers, gorilla/csrf dan `mux.CORSMethodMiddleware`. Kolom "Default aman?" menilai default tanpa konfigurasi tiap framework: **ya**, **tidak** (dengan alasan singkat), atau "—" kalau tidak ada.

| Middleware | Fiber | Gin | Echo | Gorilla | bites | Default aman? (per framework) | Status bites |
|---|---|---|---|---|---|---|---|
| CORS | `cors` [fm §6.5]: `AllowOrigins ["*"]`, header yang diminta dipantulkan, preflight selalu 204, `*` plus credentials panic | contrib `cors` [gin §6.5]: `Default()` semua origin; origin ditolak 403 kosong; setiap OPTIONS ber-Origin dianggap preflight; regex dikompilasi ulang tiap request; `*` plus credentials **tidak ditolak** | `CORS` [echo §6.6]: origin **wajib**, `*` plus credentials error, header diminta dipantulkan | `handlers.CORS` [gor §6]: tanpa opsi semua origin `*`; OPTIONS tanpa Origin yang diizinkan dijawab 200 kosong; `Vary: Origin` hanya kalau 2+ origin; error opsi dibuang. `mux.CORSMethodMiddleware` hanya `Allow-Methods` | `CORS(CORSOptions)` [bites §6.1]: origin wajib; `*` dengan origin lain atau credentials, wildcard di bawah dua label, `null` ditolak; `AppOnly`; `Vary: Origin` selalu | Fiber tidak (`*`); Gin tidak (`*` dengan credentials lolos); Echo ya; Gorilla tidak (`*`); bites ya | core |
| CORS Private Network Access | `AllowPrivateNetwork` | `AllowPrivateNetwork` | — | — | — | — | roadmap #23 |
| CSRF | `csrf` [fm §6.6]: `Sec-Fetch-Site`, Origin, Referer hanya di HTTPS, lalu double-submit; cookie `csrf_` **Secure false, HttpOnly false**, Lax; varian tanpa token `NewCrossOriginProtection` | tidak dibaca (gin-contrib/csrf) | `CSRF` [echo §6.7]: `Sec-Fetch-Site` lalu double-submit; cookie `_csrf` **tidak Secure, tidak HttpOnly, tanpa SameSite**; token tidak di-mask | `csrf.Protect` [gor §9]: token bertanda tangan dan di-mask per request (BREACH); cookie Secure, HttpOnly, Lax, Path tidak diset; asumsi HTTPS | `CSRF(CSRFOptions)` [bites §6.2]: `Sec-Fetch-Site`/Origin dulu, double-submit `__Host-csrf` sebagai cadangan; request Bearer lolos; `Origins` kosong ditolak | Fiber tidak (flag cookie); Gin tidak dibaca; Echo tidak (flag cookie); Gorilla ya; bites ya | core |
| Header keamanan (helmet / secure) | `helmet` [fm §6.15]: nosniff, XFO SAMEORIGIN, COOP/COEP/CORP, Referrer `no-referrer`; **CSP kosong**, HSTS mati (hanya di TLS) | contrib `secure` [gin §6.6]: `Config{}` kosong tidak berbuat apa-apa; `DefaultConfig` HSTS 10 tahun tapi **`includeSubDomains` hilang saat `preload`**; HSTS dikirim juga di HTTP | `Secure` [echo §6.19]: defaults hanya di `DefaultSecureConfig`; **`SecureWithConfig` tidak mengisi field nol** | — | `SecurityHeaders` [bites §6.3]: nilai nol yang aman: `DefaultCSP` (tidak memuat apa pun, tanpa framing), nosniff, `no-referrer`, Permissions-Policy, CORP `same-site`, HSTS 365 hari hanya di https; CSP tanpa `frame-ancestors` ditolak | Fiber sebagian (tanpa CSP); Gin tidak (zero value kosong, bug HSTS); Echo sebagian (config parsial menjatuhkan header); Gorilla —; bites ya | core |
| Otorisasi host | `hostauthorization` [fm §6.16]: daftar host wajib, salah panic | `secure.AllowedHosts` (403) | — | — | — | Fiber ya (wajib diisi) | roadmap #13 |
| Redirect host kanonik | — | — | — | `CanonicalHost` [gor §6]: domain tak bisa diparse lolos diam | — (paling dekat: redirect ke/dari www di roadmap #19) | Gorilla tidak (diam) | roadmap #19 |
| Redirect ke HTTPS dan www | — | `secure.SSLRedirect` (301 ke `Request.Host` dari klien) | `HTTPSRedirect`, `WWWRedirect`, `NonWWWRedirect` [echo §6.15]: host aneh 400 | — | — | Gin tidak (host dari klien); Echo ya | roadmap #19 |
| Redirect berdasarkan rule | `redirect` [fm §6.25]: rule yang bisa jadi open redirect tidak dikompilasi | — | — | — | — | Fiber ya | roadmap #19 |
| Rewrite | `rewrite` [fm §6.28]: dot segment dari capture diselesaikan | — | `Rewrite` [echo §6.18]: **urutan rule tak tentu** (iterasi map) | — | — | Fiber ya; Echo tidak (urutan) | roadmap #19 |
| Trailing slash | — (`StrictRouting`) | — (router) | `AddTrailingSlash`, `RemoveTrailingSlash` [echo §6.20]: rewrite internal default | — | — | — | not-goal (ADR 0018) |
| Method override | — | — | `MethodOverride` [echo §6.11]: hanya POST, target aman ditolak diam | `HTTPMethodOverrideHandler` [gor §6]: `_method` dan header, hanya PUT/PATCH/DELETE | — | — | not-goal (ADR 0078) |
| Recover panic | `recover` [fm §6.24], **opt-in**; stack tidak dicetak default | `Recovery` [gin §5], hanya di `Default()`; mode debug me-log dump request (hanya `Authorization` disamarkan); contrib `zap` `RecoveryWithZap` dump **tanpa redaksi** | `Recover` [echo §6.14], opt-in; **tidak me-log**; stack semua goroutine di error | `RecoveryHandler` [gor §6], opt-in; 500 tanpa body; tidak membedakan `ErrAbortHandler` | perilaku engine [bites §6.6], selalu, tidak bisa dimatikan | Fiber tidak (proses mati); Gin `New()`, Echo, Gorilla: tidak oleh framework, tapi net/http menutup koneksi dan proses tetap jalan; bites ya (500 problem+json) | core |
| Access log | `logger` [fm §6.20]: `${reqHeaders}` menulis `Authorization` dan `Cookie` **tanpa redaksi**; format Common, Combined, JSON, ECS | `Logger` [gin §6.1]: **query string ikut dicatat** default; contrib `logger` (zerolog, ke stderr), `slog` (header sensitif disembunyikan), `zap` | `RequestLogger` [echo §6.17]: semua field mati sampai dipilih | `LoggingHandler`, `CombinedLoggingHandler` [gor §6]: Apache; **tidak ada baris kalau handler panic** | Observer `AccessLog` [bites §6.5]: satu record slog di akhir request sebenarnya; `Path` menyamarkan rahasia di path | Fiber tidak (header mentah kalau dipilih); Gin tidak (query); Echo ya; Gorilla ya; bites ya | core |
| Adapter logger zap / zerolog / logrus | contrib `zap`, `zerolog` [fe §6.17-6.18] (header sensitif `[REDACTED]`) | contrib `zap`, `logger` | — | — | — (slog) | Fiber ya | beda desain |
| Log error dari `c.Errors` | — | `ErrorLogger` [gin §5]: **error private dikirim ke klien** | — | — | error 5xx di-log engine [bites §5] | Gin tidak | core |
| Request ID | `requestid` [fm §6.26]: ID masuk dipakai ulang kalau ASCII terlihat, **tanpa batas panjang** | contrib `requestid` [gin §6.11]: ID klien diterima apa adanya; nama header variabel global | `RequestID` [echo §6.16]: ID masuk dipercaya apa adanya, tidak disimpan di context | — | `RequestID` [bites §6.4]: ID klien disimpan kalau 1-64 byte `[A-Za-z0-9-_.:]`, selain itu diganti; masuk setiap problem+json; `First` | Fiber tidak (tanpa batas); Gin tidak; Echo tidak; bites ya | core |
| Timeout handler | `timeout` [fm §6.33]: **default 0 = tanpa timeout**; saat habis, ctx ditinggal, handler tetap jalan | contrib `timeout` [gin §6.10]: 5 s, 408; chain dijalankan di goroutine kedua dengan `*gin.Context` yang sama; mode debug menulis stack panic ke klien | `ContextTimeout` [echo §6.5]: wajib diisi, hanya memasang deadline, 503 | — | opsi route `Timeout(d)` [bites §6.7]: batalkan ctx, tunggu handler kembali, 503 tercantum di OpenAPI; nol atau dobel ditolak | Fiber tidak (0); Gin tidak (goroutine kedua); Echo ya; bites ya | core |
| Batas body | core `BodyLimit` 4 MiB [fc §9] | — (tidak ada `MaxBytesReader` di Gin maupun contrib) | `BodyLimit` [echo §6.3], opt-in; `0` berarti nol byte | — | `Limits.MaxBody` 1 MiB dan opsi route `MaxBody` [bites §6.10] | Fiber ya; Gin tidak; Echo tidak (opt-in); Gorilla tidak; bites ya | core |
| Dump body | tag logger `${body}` | — | `BodyDump` [echo §6.2]: 5 MB tiap arah; slice respons dari pool, callback tidak boleh menyimpan | — | — | Echo ya (dibatasi) | roadmap #7 |
| Kompresi respons | `compress` [fm §6.4]: br, zstd, gzip, deflate; lewati SSE dan `no-transform` | contrib `gzip` [gin §6.7]: tidak cek content type (SSE ikut dikompres) | `Gzip` [echo §6.4]: semua content type, gzip saja | `CompressHandler` [gor §6]: tanpa ukuran minimum, tanpa filter, q-value mematikan | `Options.Compression` [bites §6.8], mati default, 1 KiB minimum | — (fitur opt-in di semua) | core |
| Brotli | di `compress` | contrib `brotli`: **repo tanpa kode Go** | — | — | `modules/brotli` | — | module brotli |
| Dekompresi request | core `Body()` selalu [fc §11] | `DefaultDecompressHandle` (opt-in): **tanpa batas**, lanjut setelah 415 | `Decompress` [echo §6.8]: gzip, 100 MB | — | `Decompress(...)` route, `Options.Decompression` [bites §6.9]: mati default | Fiber ya (dibatasi `BodyLimit`); Gin tidak; Echo ya | core |
| ETag | `etag` [fm §6.11]: crc32 body, hanya 200 | — | — | — | `ETagOf`, `ETagOfBody` di wrapper [bites §6.11] | — | core |
| Cache respons | `cache` [fm §6.3]: key terstruktur, dipartisi kredensial, `Set-Cookie` tidak disimpan, 1 MiB | contrib `cache` [gin §6.9]: key URI saja (tanpa method, Vary, auth), **`Set-Cookie` disimpan dan diputar ke klien lain**; `SiteCache` tidak pernah menyimpan | — | — | — | Fiber ya; Gin tidak | roadmap #9 |
| Rate limit | `limiter` [fm §6.19]: memori tanpa batas entri; increment tidak atomik antar instance | — | `RateLimiter` [echo §6.13]: satu mutex atas map tanpa batas, error extractor 403 | — | `limit.NewRate` [bites §6.12]: store memori 100.000 key; store Postgres/Redis atomik | Fiber sebagian; Echo sebagian; bites ya | core |
| Idempotency | `idempotency` [fm §6.17]: key salah jadi **500**, tanpa sidik jari body, store memori tanpa batas | — | — | — | `idempotency.New` [bites §6.14]: memori 10.000 key / 16 MiB, gagal tertutup | Fiber tidak | core |
| Circuit breaker | contrib `circuitbreaker` [fe §6.10]: half-open penuh 429 | — | — | — | — | — | roadmap (tanpa nomor) |
| Load shedding | contrib `loadshed` [fe §6.11]: CPU seluruh host, goroutine sampler sampai `Stop()` | — | — | — | `limit.NewConcurrency` [bites §6.13]: antrean = Limit, `MaxWait` 1 s, spec TLA+ | Fiber tidak (metrik host) | core |
| Basic auth | `basicauth` [fm §6.2] | `BasicAuth` [gin §6.3] | `BasicAuth` [echo §6.1]: compare diserahkan ke validator | — | `BasicCredential` plus Provider [bites §7] | Fiber ya; Gin ya; Echo tergantung validator | core |
| Key auth | `keyauth` [fm §6.18]: compare diserahkan ke user | — | `KeyAuth` [echo §6.10]: ErrorHandler yang mengembalikan nil memberi **200 kosong** | — | policy `APIKey`, `BearerToken` (constant time) [bites §7] | Fiber tergantung user; Echo tidak (200 kosong) | core |
| JWT | contrib `jwt` [fe §6.4] | tidak dibaca | tidak dibaca (`echo-jwt`) | — | `modules/jwt` [bites §7] | Fiber ya (algoritma dipin) | module jwt |
| PASETO | contrib `paseto` [fe §6.5]: audience tetap, teks error ke klien | — | — | — | — | Fiber tidak | roadmap #24 |
| SPNEGO / Kerberos | contrib `spnego` [fe §6.9]: `New` mengembalikan error | — | — | — | — | Fiber ya | roadmap #24 |
| HTTP Signatures | — | contrib `httpsign` [gin §6.16]: signature dibandingkan dengan `!=`, body dibaca sebelum auth | — | — | — | Gin tidak | roadmap #24 |
| Casbin | contrib `casbin` [fe §6.6]: tanpa `Lookup` semua 401 | contrib `authz` [gin §6.15]: subjek = username Basic **tanpa cek password**; error enforcer panic | contrib `casbin` [echo §7]: sama, error internal ke klien | — | `UseEach` atau `Allow[D]` [bites §7] | Fiber ya (menolak); Gin tidak; Echo tidak | roadmap #13 |
| OPA | contrib `opa` [fe §6.7]: ditolak 400 default, eval dengan `context.Background()` | — | — | — | — | Fiber sebagian | roadmap #13 |
| hCaptcha | contrib `hcaptcha` [fe §6.8]: tanpa timeout | — | — | — | — | Fiber tidak | tidak ada, tidak di roadmap |
| WAF Coraza | contrib `coraza` [fe §6.12]: mulai **tanpa rule** | — | — | — | — | Fiber tidak (tanpa rule) | tidak ada, tidak di roadmap |
| Session | `session` [fm §6.29] | contrib `sessions` [gin §6.8] | contrib `session` [echo §8] | `sessions` [gor §8] | `NewSessions[T]` [bites §8] | Fiber tidak (cookie tidak Secure/HttpOnly); Gin tidak (SameSite None); Echo tidak (gorilla); Gorilla tidak (SameSite None, HttpOnly false); bites ya | core |
| Enkripsi cookie | `encryptcookie` [fm §6.9]: AES-GCM, nama cookie sebagai AAD; key wajib | — | — | `securecookie` (library, bukan middleware) [gor §8] | `Sealer[T]` dipanggil di kode [bites §8] | Fiber ya; Gorilla ya | roadmap #23 |
| Early data (425) | `earlydata` [fm §6.8] | — | — | — | — | Fiber ya | roadmap #25 |
| Header proxy / IP asli | core `TrustProxy` [fc §9] | contrib `location` [gin §6.17]: percaya `X-Forwarded-Host` dari klien | `IPExtractor` [echo §9] | `ProxyHeaders` [gor §6]: percaya XFF paling kiri dari klien | `Options.TrustedProxies` [bites §6.15] | Fiber ya; Gin tidak; Echo ya; Gorilla tidak; bites ya | core |
| Reverse proxy | `proxy` [fm §6.23]: IP private diblokir, cek ulang DNS saat dial | — | `Proxy` [echo §6.12]: `X-Real-IP`, `X-Forwarded-Proto` ditimpa | — | `httputil.ReverseProxy` lewat `stdhttp.Handle` | Fiber ya; Echo ya | roadmap #13 (jalur lambat hari ini) |
| File statis | `static` [fm §6.32] | contrib `static` [gin §6.24] | `Static` [echo §6.21]: di `Use` jalan sebelum guard route | — | `Router.Static` [bites §12] | Fiber ya; Gin sebagian; Echo tidak (bypass guard); bites ya | core |
| Favicon | `favicon` [fm §6.13] | — | — | — | — | Fiber ya | roadmap #22 |
| Health check | `healthcheck` [fm §6.14] | — | — | — | `Options.Health` [bites §6.17] | Fiber ya; bites ya (nyala default) | core |
| pprof | `pprof` [fm §6.22] | contrib `pprof` [gin §6.20] (juga mendaftar ke `DefaultServeMux`) | contrib `pprof` [echo §15] | — | `stdhttp.Handle` di Router `Require(policy)` | ketiganya tidak (tanpa auth); bites ya (route tanpa policy tidak compile) | core (lewat stdhttp); roadmap #22 |
| fgprof | contrib `fgprof` [fe §6.22]: maks 4 profil bersamaan, 60 s | — | — | — | `stdhttp.Handle` di Router `Require(policy)` | Fiber tidak (tanpa auth); bites ya | beda desain (jalur lambat stdhttp) |
| expvar | `expvar` [fm §6.12] | contrib `expvar` [gin §6.21] | — | — | `stdhttp.Handle` di Router `Require(policy)` | ketiganya tidak (tanpa auth); bites ya | core (lewat stdhttp); roadmap #22 |
| Env var | `envvar` [fm §6.10] | — | — | — | — | Fiber ya (hanya yang didaftar) | roadmap #22 |
| Dashboard monitor | contrib `monitor` [fe §6.20]: `Next` terbalik | — | — | — | — | Fiber tidak (tanpa auth) | tidak ada, tidak di roadmap |
| Uptime | contrib `uptime` [fe §6.21] | — | — | — | — | Fiber tidak (tanpa auth) | tidak ada, tidak di roadmap |
| Prometheus | contrib `prometheus` [fe §6.13] | — | contrib `echoprometheus` [echo §15] (deprecated) | — | `NewMetrics`, `ServeMetrics` [bites §15] | Fiber tidak (endpoint tanpa auth); Echo tidak (label tak terbatas); bites ya | core |
| OpenTelemetry | contrib `otel` [fe §6.14] | tidak dibaca | tidak dibaca | — | `modules/otel` [bites §15] | Fiber ya | module otel |
| Jaeger | — | — | contrib `jaegertracing` [echo §15]: **error handler ditelan, klien dapat 200 kosong** | — | — | Echo tidak | beda desain |
| Zipkin | — | — | contrib `zipkintracing` [echo §15]: status selalu 0; `Skipper` nil panic | — | — | Echo tidak | beda desain |
| Sentry | contrib `sentry` [fe §6.15]: **`Repanic: false` menelan panic** | tidak dibaca | — | — | — | Fiber tidak | tidak ada, tidak di roadmap |
| New Relic | contrib `newrelic` [fe §6.16]: `TransportType` tidak pernah dibaca | — | — | — | — | Fiber ya | tidak ada, tidak di roadmap |
| Response time / `Server-Timing` | `responsetime` [fm §6.27] | — | — | — | — | Fiber ya | roadmap #23 |
| Paginasi dari query | `paginate` [fm §6.21]: cursor tanpa tanda tangan | — | — | — | `modules/pg` `NewFeed`, `NewPage` [bites §17] | Fiber tidak (cursor bisa dipalsu) | roadmap #23 |
| Deprecation / Sunset | `deprecation` [fm §6.7] (RFC 9745, 8594) | — | — | — | `Deprecated()` di OpenAPI; header ditulis `UseEach` yang membaca `RouteInfo.Deprecated` [bites, tabel "Features commonly found"] | Fiber ya | beda desain |
| Skip | `skip` [fm §6.30] | — | `Skipper` di setiap config | — | — (pasang di Router yang tepat) | — | beda desain |
| Adaptor net/http | `adaptor` [fm §6.1]: kedua arah, `BodyLimit` dihormati | `WrapH`, `WrapF` [gin §2] | `WrapHandler`, `WrapMiddleware` [echo §1] | bawaan | `stdhttp.Handle`, `stdhttp.Handler` [bites §1] | — | core |
| Bind ke context | — | `gin.Bind(val)` [gin §2] | — | — | Input handler [bites §3] | — | core |
| Cek Content-Type | — | — | — | `ContentTypeHandler` [gor §6]: 415 | 415 dari tipe body [bites §3] | Gorilla ya | core |
| Dispatcher method | — | — | — | `MethodHandler` [gor §1]: 405 dengan `Allow`, OPTIONS 200 | 405 dengan `Allow` dari router [bites §1] | Gorilla ya | core |
| Server-sent events | `sse` [fm §6.31] | contrib `sse` [gin §6.23] | — | — | `Events[T]` [bites §13] | — | core |
| WebSocket | contrib `websocket` [fe §6.1], `websocket/event` [fe §6.2] | — | — | `websocket` [gor §13] | `Router.WebSocket` [bites §13] | Fiber tidak (semua origin, tanpa batas); Gorilla sebagian (origin aman, tanpa batas baca); bites ya | core |
| Socket.IO | contrib `socketio` [fe §6.3] | — | — | — | — | Fiber sebagian (1 MB, tapi logger nil membuat error senyap) | roadmap #17 |
| i18n | contrib `i18n` [fe §6.19]: root path default folder contoh | contrib `i18n` [gin §6.18]: root path default `./testdata/localize` | — | — | — | Fiber tidak; Gin tidak (default contoh) | roadmap #30 |
| Swagger UI | contrib `swaggo`, `swaggerui` [fe §19] | — | — | — | `modules/docsui` [bites §19] | Fiber tidak (tanpa auth, `log.Fatalf`) | module docsui |
| Testcontainers | contrib `testcontainers` [fe §16] | — | — | — | `pgtest.Open` [bites §16] | — | beda desain |
| Banyak template | `gofiber/template` [fe §4] | contrib `multitemplate` [gin §6.19]: nama tak dikenal panic | — | — | — | — | not-goal (ADR 0078) |
| Graceful | core [fc §14] | contrib `graceful` [gin §6.22]: timeout 15/30/60/5 s, tanpa sinyal | core [echo §14] | — | core [bites §14] | Gin ya (timeout diset) | core |

---

# 4. Default keselamatan

Yang terjadi kalau app ditulis paling pendek: konstruktor default, tanpa middleware tambahan, tanpa opsi. Fiber berarti `fiber.New()` plus `Listen`; Gin berarti `gin.Default()` (yang memasang Logger dan Recovery) kecuali disebut `New()`; Echo berarti `echo.New()` plus `StartConfig.Start`; Gorilla berarti `mux.NewRouter()` di `http.Server` milik user.

| Pertanyaan | Fiber | Gin | Echo | Gorilla | bites |
|---|---|---|---|---|---|
| Panic dipulihkan default? | **tidak**, proses mati kecuali `middleware/recover` [fc §5] | `Default()`: ya, 500 tanpa body; `New()`: net/http memulihkan: log `http: panic serving`, koneksi ditutup tanpa jawaban, proses tetap jalan [gin §5] | Echo tidak; net/http memulihkan: log `http: panic serving`, koneksi ditutup tanpa jawaban, proses tetap jalan [echo §5] | Gorilla tidak; net/http memulihkan: log `http: panic serving`, koneksi ditutup tanpa jawaban, proses tetap jalan [gor §5] | ya, selalu, tidak bisa dimatikan [bites §5] |
| Batas body default | 4 MiB [fc §9] | **tidak ada** [gin §9] | **tidak ada** [echo §9] | **tidak ada** [gor §9] | 1 MiB, JSON depth 64, 100 field [bites §6.10] |
| Batas header | 8 KiB (431) [fc §9] | tidak diset di Gin [gin §9] | tidak diset [echo §9] | milik user [gor §14] | 8 KiB (431) [bites §6.10] |
| Timeout header | **tanpa batas** [fc §9] | 10 s untuk `Run`, `RunTLS`, `RunListener` **(HEAD)**; tidak ada untuk `RunUnix`, `RunQUIC` [gin §9] | tidak diset; efektif 30 s lewat `ReadTimeout` [echo §9] | milik user [gor §14] | 10 s [bites §6.7] |
| Timeout baca | **tanpa batas** [fc §9] | tidak ada [gin §9] | 30 s [echo §9] | milik user | body 30 s (408) [bites §6.7] |
| Timeout tulis | **tanpa batas** [fc §9] | tidak ada [gin §9] | tidak diset [echo §9] | milik user | 30 s [bites §6.7] |
| Timeout idle | **tanpa batas** [fc §9] | tidak ada [gin §9] | tidak diset; efektif 30 s lewat `ReadTimeout` [echo §9] | milik user | 60 s [bites §6.7] |
| Context yang di-pool sampai ke handler? | **ya** [fc §2] | **ya** [gin §2] | **ya** [echo §2] | tidak [gor §2] | tidak (ADR 0008) [bites §2] |
| String tidak aman (aliasing buffer)? | **ya** kecuali `Immutable` [fc §2] | tidak ke user (hanya internal) [gin §20] | tidak ke user [echo §2] | tidak | tidak [bites §2] |
| ctx batal saat klien putus? | **tidak** (`Done()` nil) [fc §2] | **tidak** untuk `*gin.Context` (`ContextWithFallback` false); `c.Request.Context()` milik net/http [gin §2] | tidak dicatat inventory [echo §2] | tidak dicatat inventory (net/http) | ya, dengan `Cause` [bites §2] |
| Proxy dipercaya default | tidak ada [fc §9] | **semua** [gin §9] | peer langsung; extractor XFF percaya jaringan private [echo §9] | tidak membaca header default; dengan `ProxyHeaders` klien dipercaya [gor §6] | tidak ada [bites §6.15] |
| Format body error | text/plain [fc §5] | tanpa body (status saja) [gin §5] | JSON `{"message"}` [echo §5] | teks polos per package [gor §5] | problem+json selalu [bites §5] |
| Teks error internal bocor ke klien? | **ya**: `err.Error()` dari error apa pun yang bukan `*fiber.Error` [fc §5] | tidak dengan default; **ya** dengan `ErrorLogger()` [gin §5] | tidak; **ya** dengan `DefaultHTTPErrorHandler(true)` (termasuk stack dari `Recover`) [echo §5, §6.14] | tergantung handler | tidak: 500 tanpa detail [bites §5] |
| Error validasi menyebut nama field wire? | tidak (error validator apa adanya) [fc §3] | **tidak**: nama field Go [gin §3] | **tidak** lewat `Bind` (disembunyikan); ya lewat `ValueBinder` [echo §3] | ya, path form [gor §3] | ya, `body.lines[2].qty` [bites §3] |
| Field JSON tak dikenal | diterima [fc §3] | diterima [gin §3] | diterima [echo §3] | — | 400 [bites §3] |
| Route dobel | digabung atau ditambahkan diam-diam [fc §1] | panic [gin §1] | **ditimpa diam-diam** [echo §1] | tidak dideteksi [gor §1] | ditolak `app.Check()` menyebut keduanya dengan `file:line` [bites §1] |
| Kesalahan registrasi | panic satu per satu [fc ciri] | panic satu per satu [gin ciri 9] | panic; `AddRoute` mengembalikan error [echo §1] | **diam**: route tidak pernah match [gor §1] | `app.Check()` mengumpulkan semua kesalahan sekaligus dengan `file:line`; termasuk konflik pattern; hanya kesalahan yang bergantung pada pemanggilannya sendiri (handler nil, Policy nol, pattern rusak) panic di pemanggilan itu [bites §1, §5] |
| Route tanpa auth | terbuka [fc §1] | terbuka | terbuka | terbuka | tidak compile [bites §7] |
| 405 untuk method salah | ya, dengan `Allow` [fc §1] | **404** (405 mati) [gin §1] | ya, dengan `Allow` [echo §1] | 405 tanpa `Allow` [gor §1] | ya, dengan `Allow` [bites §1] |
| Mode default | — | **debug** (template diparse ulang tiap request, dump recovery verbose) [gin §14] | — | — | satu perilaku [bites §14] |
| CORS default | `AllowOrigins ["*"]` [fm §6.5] | `Default()` semua origin [gin §6.5] | origin wajib [echo §6.6] | semua origin [gor §6] | origin wajib, `AppOnly` [bites §6.1] |
| Flag cookie session | Secure false, HttpOnly false, Lax [fm §6.29] | dari gorilla: Secure, SameSite None, tanpa HttpOnly [gin §6.8] | dari gorilla [echo §8] | CookieStore: Secure, SameSite None, HttpOnly false [gor §8] | `__Host-`, Secure, Lax [bites §8] |
| Flag cookie CSRF | Secure false, HttpOnly false, Lax [fm §6.6] | tidak dibaca | Secure false, HttpOnly false, tanpa SameSite [echo §6.7] | Secure, HttpOnly, Lax [gor §9] | `__Host-csrf` [bites §6.2] |
| Cek Origin WebSocket | semua origin kalau `Origins` kosong [fe §6.1] | — (tidak ada WebSocket) | — (tidak ada WebSocket) | same-origin [gor §9] | host sendiri [bites §13] |
| Batas baca WebSocket | tidak ada (wrapper) [fe §6.1] | — | — | 0 = tanpa batas, dihitung terkompresi [gor §13] | 64 KiB per pesan, anggaran reassembly 64 MiB [bites §13] |
| Kompresi | `compress` opt-in [fm §6.4] | opt-in | opt-in | opt-in | opt-in, 1 KiB minimum [bites §6.8] |
| Dekompresi request | **selalu nyala** (dibatasi `BodyLimit`) [fc §11] | opt-in tanpa batas [gin §6.7] | opt-in, 100 MB [echo §6.8] | — | mati, 415 [bites §6.9] |
| Endpoint debug (pprof, metrics) | tanpa auth [fm §6.22, fe §6.13] | tanpa auth [gin §6.20] | tanpa auth [echo §15] | — | di belakang policy Router [bites §15] |
| Health check | user memasang [fm §6.14] | — | — | — | `/livez` `/readyz` nyala [bites §6.17] |

---

# 5. Daftar gap bites

Setiap item menyebut framework yang punya (dari inventory, bukan dari roadmap: tanda kurung di roadmap ditulis dari dokumentasi 2026-11-03 dan sebagian sudah basi terhadap source) dan seberapa banyak aplikasi yang butuh. Penilaian "berapa banyak aplikasi" adalah pendapat, bukan pengukuran.

## 5A. Tidak ada, tidak di roadmap

Setiap item dicek ke `bites.md`, lalu di-grep di `testdata/surface/*.txt`, `docs/reference/*.md` dan `docs/roadmap.md` (2026-12-05). Tidak satu pun punya nama di surface golden atau heading di reference.

**Koreksi setelah verifikasi (2026-12-05):** tiga item di bawah (7 listing direktori, 9 fgprof, 12 JSON-RPC) ternyata bisa dipakai hari ini lewat `stdhttp.Handle`, yang memasang `http.Handler` apa pun di sebuah Router dengan policy-nya (jalur lambat, sekitar 64 alokasi per request, tanpa `Hijack`; guide `mounting-net-http.md`). Jadi gap yang benar-benar tersisa di daftar ini 19 item. Hal yang sama berlaku untuk pprof dan expvar (#22), reverse proxy dengan `httputil.ReverseProxy` (#13, tanpa balancer dan tanpa WebSocket), serta HTTP/2 dan `autocert` kalau seluruh app disajikan lewat `stdhttp.Handler` di server `net/http` (#15, #27).

1. **Login OAuth2 / OIDC (redirect, callback, daftar provider).** Keempatnya juga tidak punya di source (contrib Fiber hanya `OAuthConfig` Swagger UI) [fe §7]. Banyak aplikasi web butuh "login dengan Google"; API murni biasanya cukup memverifikasi token (`jwt.JWKS` sudah ada). Satu-satunya OAuth di roadmap adalah OAuth 2 di dokumen API (pertanyaan terbuka).
2. **Store session in-memory di server.** Fiber (default), Gin `memstore` [fm §6.29, gin §6.8]. Sedikit aplikasi produksi: cookie tersegel menutup kebutuhan tanpa infrastruktur, Postgres/Redis menutup yang perlu dicabut. Berguna untuk dev dan satu instance yang butuh revoke.
3. **Store session Memcached, Mongo, filesystem, MySQL/SQLite.** Fiber storage, Gin sessions, Gorilla `FilesystemStore` [fe §17, gin §6.8, gor §8]. Sedikit; roadmap #2 menyebut database lain untuk statement `pg`, bukan store session.
4. **Backend KV yang luas (Memcached, Mongo, DynamoDB, Firestore, KV tertanam, 20-an lainnya).** Fiber storage, 33 backend [fe §17]. Sedikit per backend; bites sengaja memberi interface per kebutuhan.
5. **Captcha.** Fiber contrib `hcaptcha` [fe §6.8]. Aplikasi dengan form publik (daftar, kontak); kecil untuk API.
6. **WAF.** Fiber contrib `coraza` [fe §6.12]. Sedikit; biasanya di edge/CDN.
7. **Listing direktori.** Fiber, Gin, Echo (mati default di ketiganya) [fm §6.32, gin §9, echo §6.21]. Sedikit, dan berlawanan dengan arah bites (tidak menyajikan HTML). **Koreksi:** `http.FileServer` lewat `stdhttp.Handle` sudah memberi listing hari ini (jalur lambat), jadi bukan gap.
8. **Dashboard monitor dan status page uptime.** Fiber contrib `monitor`, `uptime` [fe §6.20-6.21]. Sedikit; biasanya Grafana atau layanan luar.
9. **fgprof.** Fiber contrib [fe §6.22]. Sedikit. **Koreksi:** `fgprof.Handler()` adalah `http.Handler`, jadi bisa dipasang hari ini lewat `stdhttp.Handle` di belakang policy; bukan gap.
10. **Pelaporan error dan APM (Sentry, New Relic).** Fiber contrib `sentry`, `newrelic` [fe §6.15-6.16]. Cukup banyak aplikasi produksi memakai Sentry. Di bites bisa ditulis sebagai `Observer` (`Outcome.Panic`, `Outcome.Err`), tapi tidak ada module dan tidak ada item roadmap.
11. **Push gateway Prometheus dan exemplar trace di metrik.** Echo contrib, Fiber contrib [echo §15, fe §6.13]. Sedikit (job batch, korelasi trace).
12. **JSON-RPC.** Gorilla `rpc` [gor §20]. Sedikit. **Koreksi:** `gorilla/rpc` sendiri bisa dipasang lewat `stdhttp.Handle`; yang tidak ada hanya JSON-RPC bertipe dan terdokumentasi di OpenAPI.
13. **Routing berdasarkan query, scheme atau matcher kustom.** Gorilla [gor §1]. Sedikit; roadmap #18 hanya menyebut header dan ekstensi.
14. **Literal setelah param dalam satu segmen (`/:id:cancel`, gaya Google AIP).** Echo [echo §1]. Sedikit, tapi API yang mengikuti AIP memakainya; roadmap #18 menyebut "beberapa param dalam satu segmen", bukan literal setelah param.
15. **Metadata bebas di route.** Gorilla `Route.Metadata` [gor §1]. Sedikit; `RouteInfo` plus `UseEach` menutup sebagian.
16. **Dispatch ulang di dalam request.** Fiber `RestartRouting`, Gin `HandleContext` [fc §2, gin §1]. Sedikit; dekat dengan rewrite (#19).
17. **OPTIONS otomatis per path.** Echo (204 dengan `Allow`), Gorilla `MethodHandler` [echo §1, gor §1]. Sedikit: preflight CORS sudah dijawab `CORS`, dan 405 membawa `Allow`.
18. **Kompresi deflate.** Fiber, Gorilla [fm §6.4, gor §6]. Sangat sedikit (gzip, br, zstd sudah ada).
19. **HTTP/2 server push.** Gin, Echo [gin §4, echo §6.4]. Hampir tidak ada; browser sudah meninggalkannya.
20. **Tangkap ClientHello TLS.** Fiber `TLSHandler` [fc §14]. Sedikit (fingerprinting).
21. **Cookie jar di klien HTTP keluar.** Fiber client [fc §20]. Sedikit (scraping, integrasi berbasis session).
22. **Klien WebSocket keluar.** Gorilla `Dialer` [gor §13]. Sedikit sampai ada service yang berlangganan ke service lain lewat WebSocket.

## 5B. Di roadmap

Tier dari heading roadmap: item 2-14 **Fairly important**, 15-32 **Nice to have**. Tier Important kosong.

| # | Tier | Apa | Yang punya (source) | Berapa banyak aplikasi |
|---|---|---|---|---|
| 2 | Fairly | MySQL dan SQLite untuk statement `pg`, client Redis untuk data app | Fiber storage `mysql`, `sqlite3` (KV saja), Gin `gorm` (store session) [fe §17, gin §6.8] | banyak: setiap app yang bukan Postgres |
| 3 | Fairly | Schema penuh sebuah tipe saat method tidak bisa | tidak satu pun dari keempatnya (tanpa OpenAPI dari tipe) | sedikit |
| 4 | Fairly | `If-None-Match: *` saat tulis, validator tanggal di JSON | tidak satu pun | sedikit |
| 6 | Fairly | Body NDJSON bertipe | tidak satu pun | sedikit (impor batch) |
| 7 | Fairly | Access log yang bisa dibentuk, dump body, skema ECS/OTel | Fiber `logger` (format ECS, JSON, tag `${body}`), Echo `BodyDump`, Gin `SkipPaths`, contrib zap/zerolog/slog [fm §6.20, echo §6.2, gin §6.1] | banyak, begitu log jadi bising |
| 8 | Fairly | Consumer antrean pesan bertipe | tidak satu pun | banyak di arsitektur microservice |
| 9 | Fairly | Cache respons dan coalescing | Fiber `cache`, Gin contrib `cache` [fm §6.3, gin §6.9] | cukup banyak (read mahal) |
| 10 | Fairly | OpenAPI 3.0.3, YAML, webhook, flow OAuth 2 | Fiber `swaggerui` (menyajikan YAML tulisan tangan), `swaggo` (Swagger 2.0) [fe §19] | cukup (tool lama) |
| 11 | Fairly | Autobahn | Gorilla websocket lolos Autobahn (README) [gor §13] | sedikit |
| 12 | Fairly | Metrik HTTP OTel, `Forwarded` RFC 7239, allow-list host publik, multipart/byteranges | Fiber contrib `otel` (metrik), Gorilla `ProxyHeaders` (`Forwarded`), Fiber (multi-range dijawab utuh juga) [fe §6.14, gor §6] | sedang |
| 13 | Fairly | Routing host, allow-list `Host`, reverse proxy, JSON Patch, subprotocol WebSocket, Casbin/OPA, menerbitkan JWT, langkah lanjut `pgjobs`, kredensial S3 | host: Fiber, Echo, Gorilla; allow-list: Fiber, Gin secure; proxy: Fiber, Echo; subprotocol: Fiber, Gorilla; Casbin: Fiber, Gin, Echo; OPA: Fiber [fc §1, echo §1, gor §1, fm §6.16, fm §6.23, echo §6.12, fe §6.6-6.7] | masing-masing sedang |
| 14 | Fairly | `pgjobs` disamakan dengan River | tidak satu pun dari keempatnya | sedang (multi-instance) |
| 15 | Nice | HTTP/2 dan h2c | Echo ALPN `h2`; Gin `UseH2C` [echo §14, gin §14] | sedikit di balik proxy; hari ini bisa lewat `stdhttp.Handler` di server net/http (jalur lambat, sekitar 64 alokasi per request) |
| 16 | Nice | gRPC di samping HTTP | tidak satu pun | sedang di microservice |
| 17 | Nice | Pesan WebSocket teks mentah, WebSocket di balik reverse proxy, Socket.IO | teks mentah: Fiber, Gorilla; proxy: Echo; Socket.IO: Fiber contrib [fe §6.1-6.3, echo §6.12] | sedikit |
| 18 | Nice | Regex/tipe di segmen, beberapa param per segmen, param opsional, `+`, `Any`, mount app, route saat jalan, routing header/ekstensi | Fiber (hampir semua), Gorilla (regex, header), Gin/Echo (`Any`), Echo (`Remove`) [fc §1, gor §1, gin §1, echo §1] | sedikit |
| 19 | Nice | Rewrite dan redirect berdasarkan rule, ke HTTPS dan www | Fiber `rewrite`, `redirect`; Echo `Rewrite`, `HTTPSRedirect`; Gin `secure.SSLRedirect`; Gorilla `CanonicalHost` (paling dekat) [fm §6.25, §6.28, echo §6.15, §6.18, gin §6.6, gor §6] | sedikit (biasanya di proxy) |
| 20 | Nice | 103 Early Hints, trailer, `Drop` | Fiber `SendEarlyHints`, `Drop` [fc §4] | sedikit |
| 21 | Nice | JSONP, JSON berprefix, ASCII JSON, `?pretty` | Fiber `JSONP`; Gin `JSONP`, `SecureJSON`, `AsciiJSON`, `IndentedJSON`; Echo `JSONP`, `JSONPretty`. `?pretty` **tidak ada di source Echo** (roadmap menyebut Echo) [fc §4, gin §4, echo §4] | sedikit |
| 22 | Nice | pprof, expvar, favicon, env var | Fiber `pprof`, `expvar`, `favicon`, `envvar`; Gin contrib `pprof`, `expvar`; Echo contrib `pprof` [fm §6, gin §6.20-6.21, echo §15] | sedang (pprof) |
| 23 | Nice | `Server-Timing`, paginasi dari query, enkripsi cookie apa pun, `Access-Control-Allow-Private-Network` | Fiber `responsetime`, `paginate`, `encryptcookie`, CORS PNA; Gin contrib cors PNA [fm §6.27, §6.21, §6.9, §6.5, gin §6.5] | sedikit |
| 24 | Nice | PASETO, HTTP Signatures, SPNEGO | Fiber contrib `paseto`, `spnego`; Gin `httpsign` [fe §6.5, §6.9, gin §6.16] | sedikit |
| 25 | Nice | Prefork `SO_REUSEPORT`, early data 425 | Fiber `EnablePrefork`, `earlydata` [fc §14, fm §6.8] | sedikit |
| 26 | Nice | `$schema`, `Link rel=describedby`, transformer | tidak satu pun dari keempatnya | sedikit |
| 27 | Nice | ACME satu panggilan | Fiber `AutoCertManager` [fc §14]. **Echo v5 tidak punya** (dihapus, hanya README) dan Gin `autotls` tidak dibaca, padahal roadmap menyebut Gin, Echo dan Fiber | sedang untuk app tanpa proxy |
| 28 | Nice | Service discovery | tidak satu pun | sedikit |
| 29 | Nice | XML, YAML, TOML, Protobuf, MsgPack, CBOR, BSON, negosiasi `Accept` | Gin (hampir semua), Fiber (XML; MsgPack/CBOR perlu codec), Echo (XML) [gin §3-4, fc §3-4, echo §3-4] | sedang (XML untuk integrasi lama, Protobuf antar service) |
| 30 | Nice | i18n pesan framework dan bundle app | Fiber contrib, Gin contrib (keduanya tanpa parsing q-value) [fe §6.19, gin §6.18] | sedang di luar pasar berbahasa Inggris |
| 31 | Nice | HTTP/3 | Gin `RunQUIC` [gin §14] | sedikit |
| 32 | Nice | Sisa optimasi engine | tidak berlaku | — |
| tanpa nomor | Reopened | Circuit breaker; metric dan span klien keluar; klien mengikuti redirect | circuit breaker: Fiber contrib [fe §6.10]; redirect: Fiber client [fc §20] | sedang (circuit breaker di microservice) |

## 5C. Not-goal atau beda desain

| Apa | Yang punya (source) | Status bites | Catatan |
|---|---|---|---|
| Template HTML, view, layout | Fiber (9 engine), Gin `LoadHTML*`, Echo `Renderer`, Gin `multitemplate` [fe §4, gin §4, echo §4] | not-goal (ADR 0078) | bites framework HTTP murni; frontend program terpisah |
| Flash message, redirect back | Fiber `With`, `Back`; Gin/Echo/Gorilla lewat sessions [fc §4, gor §8] | not-goal (ADR 0078) | flash Fiber tidak ditandatangani dan menyalin password |
| Method override | Echo `MethodOverride`, Gorilla `HTTPMethodOverrideHandler` [echo §6.11, gor §6] | not-goal (ADR 0078) | |
| Halaman error HTML | semua lewat error handler | not-goal (ADR 0078) | setiap error problem+json |
| Redirect trailing slash, pencocokan tanpa case, perbaikan path | Gin (default nyala), Gorilla (`path.Clean` 301 default), Fiber (case-insensitive default), Echo middleware [gin §1, gor §1, fc §1, echo §6.20] | not-goal (ADR 0018) | proxy yang menormalisasi berbeda adalah cara routing di-bypass |
| Codec JSON ditukar | Fiber, Gin, Echo [fc §3, gin §4, echo §4] | not-goal (ADR 0015) | 400 yang menyebut field bergantung pada codec sendiri |
| Package go-playground/validator dan rule saat jalan | Gin (tag `binding`), Fiber dan Echo lewat validator yang dipasang [gin §3] | not-goal (ADR 0021) | kata-katanya dipakai, tapi diparse saat Registration |
| `Set`/`Get` per request, state dan service di app | Fiber `Locals`, `State`, `SharedState`; Gin `Set`/`Get`; Echo `Get`/`Set` [fc §2, §17, gin §2, echo §2] | not-goal (ADR 0023) | nilai sampai lewat Provider |
| ORM / query builder | tidak satu pun dari keempatnya (Gin `gorm` hanya store session) | not-goal (ADR 0099) | |
| Event bus di proses | tidak satu pun | not-goal (ADR 0112) | |
| Kirim email | tidak satu pun | not-goal (roadmap.md:92, tanpa ADR) | |
| Route bernama | Fiber, Echo, Gorilla [fc §1, echo §1, gor §1] | beda desain | `Route[In].URL(in)` bertipe; `OperationID` |
| Header `Deprecation` / `Sunset` | Fiber `deprecation` [fm §6.7] | beda desain | `UseEach` membaca `RouteInfo.Deprecated` (reference `openapi.md`); framework sendiri tidak mengirim header |
| Hijack, akses writer mentah | Fiber, Gin, Echo [fc §2, gin §4, echo §4] | beda desain | respons hanya dari return value (ADR 0009); WebSocket punya route sendiri |
| Context kustom | Fiber `NewWithCustomCtx` [fc §2] | beda desain | Provider |
| Predikat skip per middleware | Fiber `Next`, Echo `Skipper` [fm konvensi, echo §6] | beda desain | middleware dipasang di Router atau route yang tepat |
| Adapter zap / zerolog | Fiber contrib, Gin contrib [fe §6.17-6.18, gin §6.12-6.14] | beda desain | `*slog.Logger` |
| Interface Storage KV generik | Fiber `Storage` [fe §17] | beda desain | interface per kebutuhan, masing-masing dengan suite kesesuaian |
| Builder context untuk uji unit handler | Gin `CreateTestContext`, Echo `echotest`, Gorilla `SetURLVars` [gin §16, echo §16, gor §16] | beda desain | `bitetest.New` selalu lewat engine |
| Testcontainers | Fiber contrib [fe §16] | beda desain | `pgtest.Open` memakai `BITES_PG_URL` dan schema sendiri; `bites new` menulis `compose.yaml` |
| Rule lintas field | Gin lewat go-playground (tidak dicatat rinci) [gin §3] | beda desain | ditulis di `Validate()` dengan `Invalid(&in.Field)` |
| Binder fluent bertipe | Echo `ValueBinder`, Fiber `Params[V]` [echo §3, fc §3] | beda desain | Input bertipe |
| Hook sebelum/sesudah tulis | Echo `Response.Before/After` [echo §4] | beda desain | middleware menerima nilai `Response` |
| Rate limit sliding window | Fiber `SlidingWindow` [fm §6.19] | beda desain | token bucket |
| Jaeger, Zipkin | Echo contrib (deprecated) [echo §15] | beda desain | `modules/otel` |
| Mode debug / release | Gin [gin §14] | beda desain | satu perilaku; log pengaturan saat start |

**Dua hal yang sering dikira not-goal tapi bukan**: XML (dan format lain selain JSON) adalah **roadmap #29**, bukan not-goal; dan session bites tidak hanya di cookie, karena ada store `pgsession` dan `redissession` di samping cookie tersegel [bites §8].

---

# 6. Yang bites punya dan keempatnya tidak

Diambil dari bagian terakhir `bites.md`, lalu dicek ke keempat inventory. Trait yang ternyata dimiliki salah satu dari keempatnya dibuang atau dipersempit ke bagian yang tetap unik; alasannya ada di kolom terakhir.

| Trait | Sitasi bites | Dicek terhadap keempatnya |
|---|---|---|
| Route yang tidak menyatakan policy tidak compile; Router hanya dari `Public()` atau `Require(policy)`, bisa ditutup lebih lanjut, tidak bisa dibuka | [bites §7], ADR 0102 | keempatnya terbuka default |
| Satu struct Input bertipe menjadi routing, decoding, 400 yang menyebut field wire dan dokumen OpenAPI | [bites §3, §19] | Fiber/swaggo butuh anotasi dan CLI; tak satu pun menurunkan OpenAPI dari tipe. Dipersempit: signature handler yang mengembalikan error **bukan** unik (Echo juga `func(*Context) error`) |
| Registration mengembalikan semua kesalahan app sekaligus, masing-masing dengan route, field dan `file:line`, dan dijalankan oleh `ListenAndServe`, `Serve` dan `bitetest.New` | [bites §5] | Echo `Match` hanya mengumpulkan error satu pemanggilan; lainnya panic satu per satu atau diam |
| Refusal yang bilang harus diubah jadi apa ("did you mean query?", tag `binding` diberi ejaan bites, key query yang salah eja diberi yang terdekat) | [bites §3] | tidak ditemukan di keempatnya |
| Tag `validate` dengan kata-kata go-playground tapi diparse saat Registration: kata asing, rule yang tak cocok dengan tipe, regex di luar subset RE2/ECMA-262 ditolak sebelum request pertama, dan dicantumkan di dokumen | [bites §3] | Gin memvalidasi saat jalan; Fiber dan Echo melewati atau 500 tanpa validator |
| Kehadiran sebagai tipe: `Opt[T]`, `Null[T]`, `Opt[Null[T]]`; pointer di Input ditolak | [bites §3] | Fiber tidak bisa membedakan nol dan absen; Echo kosong jadi nol; Gorilla `ZeroEmpty` |
| Respons hanya dari return value; status adalah tipe; beberapa jawaban `OneOf2/3/4` dicek compiler | [bites §4] | keempatnya menulis lewat ctx atau writer |
| Setiap jawaban error problem+json tanpa opsi, termasuk 404/405 router dan 413/431/500 engine, dengan daftar field (dan `request_id` kalau `RequestID()` dipasang) | [bites §5] | dipersempit: Echo punya `ProblemDetailsHTTPErrorHandler`, tapi opt-in dan tanpa daftar field |
| Semua limit nyala dan tidak bisa dimatikan (head, field, body, depth JSON, timeout, koneksi, pesan dan anggaran WebSocket, memori upload); limit negatif ditolak | [bites §9] | dipersempit: Fiber juga punya batas body 4 MiB dan header 8 KiB default, tapi timeout-nya tanpa batas dan 0 berarti tanpa batas |
| Anggaran alokasi dan memori idle yang dijaga test (2 alokasi per request JSON bertipe) | ADR 0003 [bites ciri] | tidak dicatat di inventory mana pun (inventory tidak membaca file test) |
| Engine HTTP/1.1 sendiri, stdlib saja, tanpa `net/http` di core, parser ketat anti-smuggling, koneksi idle diparkir di epoll | [bites §14] | dipersempit: Fiber (fasthttp) juga engine non-net/http dengan penjaga CL+TE, tapi bukan stdlib saja |
| Penempatan middleware diperiksa (CORS di group ditolak, `RequestID` harus pertama) | [bites §6.0] | tidak ada di keempatnya |
| Middleware dan Provider menyatakan apa yang mereka jawab dan minta, jadi 401/429/503 middleware dan skema keamanan Provider tercantum per route di dokumen | [bites §6.0, §19] | tidak ada |
| Reverse URL **bertipe** dari tipe Input route, dan URL bertanda tangan yang dicek sebelum decode | [bites §1, §7] | dipersempit: Fiber, Echo, Gorilla punya reverse URL berdasarkan nama dan map; tak satu pun bertipe atau bertanda tangan |
| Session bertipe `T`, tersegel AES-256-GCM default dengan cookie `__Host-`, `RefreshAfter`, dan cabut-yang-lain dengan store pemilik | [bites §8] | dipersempit: Fiber juga menyimpan session otomatis setelah handler, dan gorilla securecookie juga mengenkripsi; yang unik adalah tipe, default `__Host-` dan cabut per pemilik |
| `Secret` dan `Key` yang mencetak `[secret]` di setiap formatter, logger dan encoder JSON | [bites §9] | tidak ada |
| WebSocket bertipe tanpa read loop milik user, pembaca lambat ditutup dengan anggaran, broker antar instance, tutup socket milik satu user di semua instance | [bites §13] | dipersempit: Gorilla punya same-origin default dan `PreparedMessage` (dibingkai sekali); Fiber `event` punya heartbeat |
| Health dan readiness terikat ke shutdown: readiness gagal dulu selama `ShutdownDelay`, close WebSocket disebar `GoAwaySpread` | [bites §6.17, §14] | Fiber `healthcheck` tidak terikat ke shutdown |
| Component dimigrasi, dicek dan distart setelah bind dan dihentikan terbalik; `pg.Pool.Check` menyiapkan setiap SQL yang dideklarasikan terhadap schema hidup | [bites §14, §17] | Fiber menjalankan `Services` di dalam `New`, sebelum bind |
| Spec TLA+ untuk aturan yang dijaga beberapa aktor (idempotency, concurrency limiter, cache lock, lease/pause/limit pgjobs, pgmigrate), dikalibrasi dan dengan test kesesuaian | [bites ciri], ADR 0096 | tidak dicatat di inventory mana pun |
| Suite kesesuaian untuk store rate limit, idempotency, broker, cache dan file storage | [bites §16] | dipersempit: Gin `sessions/tester` dan Fiber `storage/testhelpers` sudah ada untuk session dan backend KV |
| Klien uji yang menjalankan `app.Check` dulu, asersi fluent (`Expect`, `ExpectInvalid`), klien WebSocket dan SSE, dan jam palsu yang dibaca app, Task dan store | [bites §16] | dipersempit: Fiber `App.Test` juga lewat engine in-memory; yang unik adalah Check, asersi, klien realtime dan jam |
| Dokumen API dipegang ke file commit dengan diff struktural | [bites §19] | tidak ada |
| Klien keluar yang setiap kegagalannya bilang apakah request terkirim, dan tidak pernah mengulang request terkirim yang tidak idempotent | [bites §20] | tidak dicatat di inventory Fiber client [fc §20] |
| Antrean job dengan lease, heartbeat dan token klaim, enqueue dan complete di transaksi pemanggil | [bites §18] | tidak ada antrean di keempatnya |
| Cron yang menolak jadwal tanpa zona waktu | [bites §18] | tidak ada cron di keempatnya |
| Tool untuk agent yang ditulis **untuk aplikasi**: `bites new` menulis `AGENTS.md`, `CLAUDE.md` dan skill; `bites mcp` menyajikan route, schema, readiness dan docs versi yang dipakai | [bites §20, §19] | dipersempit: Echo menyertakan `llms.txt` dan `CLAUDE.md` di repo-nya sendiri, bukan untuk aplikasi pemakai |
| Surface terekspor dipegang golden per package, setiap nama wajib punya heading reference | [bites ciri] | tidak dicatat di inventory mana pun |
| Klien TypeScript bertipe yang menolak yang tidak bisa ditipekan | [bites §19] | tidak ada |

**Dibuang** dari daftar `bites.md` karena salah satu dari keempatnya juga punya:

- "Tidak ada objek pool yang sampai ke kode user": Gorilla juga tidak memberi objek pool ke user [gor §2].
- "Tidak ada proxy yang dipercaya default": Fiber (`TrustProxy` false) dan Echo v5 (peer langsung) juga [fc §9, echo §9]. Yang tetap unik hanya penolakan header tanpa alamat (`Forwarded`, `X-Forwarded-Proto`) sebagai header alamat, terlalu kecil untuk baris sendiri.
- "Handler tanpa return error tidak compile": tipe handler Echo juga `func(*Context) error` [echo §2].

---

# 7. Bug dan kelemahan di framework lain yang terlihat di source

Semua dibaca dari source, tidak ada yang direproduksi. Berguna sebagai skenario uji tekanan untuk bites: setiap baris adalah "apa yang terjadi di bites kalau klien atau agent melakukan hal yang sama?".

## Fiber core

- Nama constraint route yang salah ketik **dibuang diam-diam**, dan error `Analyze` meninggalkan data bertipe kosong [fc §1].
- `DefaultErrorHandler` mengirim `err.Error()` sebagai body untuk error apa pun yang bukan `*fiber.Error`, jadi teks SQL atau path file sampai ke klien [fc §5].
- `Req.Body()` **mengembalikan teks error sebagai bytes body** saat decode gagal, sambil menulis 415/413/501 [fc §5, §11].
- Tidak ada `recover` di jalur request dan fasthttp juga tidak: satu panic mematikan proses [fc §5].
- `Ctx` adalah `context.Context` yang tidak pernah batal; `c.Context()` = `Background()` [fc §2].
- Timeout baca, tulis dan idle tanpa batas default; `Shutdown` tidak menutup koneksi keep-alive idle tanpa `ReadTimeout` [fc §9, §14].
- Listener default `tcp4`, jadi `":3000"` tidak menerima IPv6 [fc ciri].
- Cookie respons yang tidak valid dibuang diam-diam [fc §4].
- Flash message: cookie hex-MessagePack **tanpa tanda tangan**, dan `WithInput` menyalin seluruh form termasuk password ke dalamnya [fc §4].
- `Redirect().To` tidak memvalidasi target (open redirect kalau diisi input user) [fc §4].
- `Bind().All` menggabungkan sumber berdasarkan "field masih nol", jadi nol eksplisit dari sumber prioritas tinggi ditimpa sumber rendah; tag `binding_source` yang salah baru jadi 500 saat request [fc §3].
- Accessor bertipe (`Params[int]`) mengembalikan default saat parse gagal tanpa error [fc §3].
- `StructValidator` nil berarti validasi dilewati diam-diam [fc §3].
- Entri trusted proxy yang tidak bisa diparse hanya di-log; view engine yang gagal load hanya di-log [fc ciri].
- `Services` dijalankan di dalam `fiber.New`: konstruksi app melakukan I/O dan panic kalau gagal [fc §14].
- Route dobel digabung atau ditambahkan diam-diam; nama route dobel tidak ditolak [fc §1].

## Fiber middleware

- CORS default `AllowOrigins ["*"]` dan header yang diminta dipantulkan [fm §6.5].
- Cookie session dan CSRF default `Secure=false`, `HTTPOnly=false`; `SkipEmptySessions=false` menulis satu record untuk setiap request tanpa cookie [fm §6.29, §6.6].
- CSRF hanya memeriksa Referer di HTTPS [fm §6.6].
- Idempotency: key yang tidak valid jadi **500** di ErrorHandler default; tanpa sidik jari body, jadi key sama dengan body berbeda memutar jawaban pertama; store memori tanpa batas [fm §6.17].
- Limiter: get-increment-set di bawah mutex per proses, tidak atomik di store bersama [fm §6.19].
- `requestid` memakai ulang ID masuk tanpa batas panjang [fm §6.26].
- Tag logger `${reqHeaders}` menulis `Authorization` dan `Cookie` tanpa redaksi [fm §6.20].
- `paginate`: cursor tanpa tanda tangan, limit salah dijepit diam-diam [fm §6.21].
- `timeout` default 0 (tanpa timeout); saat habis handler tetap jalan dengan ctx yang ditinggal [fm §6.33].
- `pprof`, `expvar` tanpa proteksi [fm §6.22, §6.12].
- `session.Session` di-pool dan sampai ke user; wajib `Release()` [fm §2].

## Fiber ekosistem

- WebSocket menerima **semua origin** saat `Origins` kosong; `AllowEmptyOrigin` tidak berpengaruh kecuali daftar diisi, berlawanan dengan komentar field-nya [fe §6.1].
- WebSocket mentah tanpa batas pesan, tanpa ping, tanpa timeout idle atau tulis [fe §6.1].
- socketio dikonfigurasi lewat variabel global yang bisa diubah, `Logger` nil membuat kegagalan handshake dan overflow senyap, antrean penuh memutus klien [fe §6.3].
- `sentry` default `Repanic: false` **menelan panic**, klien dapat 200 kalau belum ada yang ditulis [fe §6.15].
- `otel` mencatat panic tapi sengaja tidak memulihkannya [fe §6.14].
- `jwt`: token hilang dijawab **400**, bukan 401 [fe §6.4].
- `opa`: penolakan default 400; eval memakai `context.Background()`, bukan ctx request [fe §6.7].
- `casbin`: `Lookup` default mengembalikan `""`, jadi setiap request 401; default path `./model.conf` dan `./policy.csv` [fe §6.6].
- `paseto`: audience `"gofiber.gophers"` tertanam untuk setiap app; handler error menggemakan teks error library [fe §6.5].
- `i18n`: header `Accept-Language` mentah dipakai sebagai key, tanpa parsing q-value; root path default folder contoh [fe §6.19].
- `hcaptcha` memanggil `fasthttp.Do` tanpa timeout [fe §6.8].
- `newrelic`: field `TransportType` dideklarasikan tapi tidak pernah dibaca [fe §6.16].
- `swaggerui`: file spec yang tidak bisa dibaca memanggil `log.Fatalf` dan mematikan proses [fe §19].
- Storage: `Set` dengan key atau value kosong diabaikan tanpa error; `Reset` di redis/valkey/rueidis/memcache/couchbase mengosongkan seluruh database; bbolt mengabaikan TTL; Cloudflare KV menaikkan TTL di bawah 60 s; s3/minio/azureblob tidak pernah menghapus objek kedaluwarsa; memory tanpa batas [fe §17].
- `loadshed` membaca CPU seluruh host, bukan proses [fe §6.11].
- Endpoint observability (`/metrics`, monitor, fgprof, Swagger UI, uptime) tanpa autentikasi; `Next` monitor terbalik [fe ciri].

## Gin dan gin-contrib

- `secure.DefaultConfig()`: saat `STSPreload` dan `STSIncludeSubdomains` sama-sama nyala, `includeSubDomains` ditimpa `"; preload"` sehingga HSTS terkirim tanpa `includeSubDomains`; HSTS juga dikirim di HTTP; redirect SSL ke `Request.Host` dari klien [gin §6.6].
- `cors`: origin ditolak 403 kosong; setiap OPTIONS ber-Origin dianggap preflight; regex origin dikompilasi ulang tiap request; `AllowAllOrigins` plus `AllowCredentials` tidak ditolak [gin §6.5].
- `httpsign`: signature dibandingkan dengan `!=` (tidak constant time); validator jalan sebelum cek signature; digest validator membaca seluruh body sebelum autentikasi [gin §6.16].
- `gzip`: dekompresi tanpa batas ukuran atau jumlah lapis (bom gzip); untuk coding non-gzip memanggil `AbortWithError(415)` tapi **tidak return** dan lanjut ke `gzip.NewReader`; level salah diganti 4 diam-diam; `q=0` diabaikan [gin §6.7].
- `authz`: subjek adalah username Basic **tanpa cek password**; error enforcer panic [gin §6.15].
- `cache`: key hanya URI (tanpa method, Vary, auth), `Set-Cookie` disimpan dan diputar ke klien lain; `Write` menambah ke entri yang ada sementara `WriteString` menimpa; `SiteCache` tidak pernah menyimpan [gin §6.9].
- `timeout`: chain dijalankan di goroutine kedua dengan `*gin.Context` yang sama; mode debug menulis nilai panic dan stack ke klien; buffer pool variabel global yang ditimpa setiap `New()` [gin §6.10].
- `requestid`: ID klien diterima tanpa cek; nama header variabel global yang ditimpa setiap `New()` [gin §6.11].
- `sessions`: tidak disimpan kecuali `Save()`; error store hanya di-log dan session tetap dipakai; cookie hilang kalau body sudah ditulis [gin §6.8].
- `zap` recovery men-dump request **tanpa redaksi** [gin §6.14]; recovery core mode debug hanya menyamarkan `Authorization` [gin §5].
- `logger` dan `slog` contrib menulis ke `os.Stderr`, berlawanan dengan doc comment (`gin.DefaultWriter`) [gin §6.12-6.13].
- Core: error render meninggalkan status yang sudah dipilih (sering 200) dengan body kosong [gin §4]; `ErrorLogger()` mengirim error private ke klien [gin §5]; error validasi memakai nama field Go [gin §3]; Content-Type tak dikenal jatuh ke `Form` tanpa 415 [gin §3]; binder protobuf, BSON, plain melewati validasi [gin §3]; tidak ada batas body di mana pun [gin §9]; semua proxy dipercaya, `Scheme()` percaya header forwarded dari klien mana pun, header `TrustedPlatform` tanpa cek peer, unix socket selalu dipercaya [gin §9]; `ReadHeaderTimeout` tidak berlaku untuk `RunUnix`/`RunQUIC` [gin §9]; `Use` setelah route tidak berlaku diam-diam [gin §1]; mode debug default [gin §14]; `Bind*` menulis status tanpa body, berlawanan dengan doc comment [gin §3]; field tanpa tag di-bind dengan nama field Go [gin §3]; `SetCookie` meng-`QueryEscape` nilai [gin §4].
- Repo `gin-contrib/brotli` tidak berisi kode Go meskipun didokumentasikan sebagai middleware [gin §6.25].

## Echo dan echo-contrib

- `New()` memasang `AllowOverwritingRoute: true`: route dobel menimpa diam-diam; `Group.Use` juga menimpa route NotFound di prefix-nya [echo §1].
- `jaegertracing` selalu mengembalikan nil, jadi error handler tidak pernah dipanggil dan klien dapat **200 kosong** [echo §15].
- `zipkintracing` tidak pernah memasang writer pencatat status, jadi setiap span bertag `http.status_code=0`; `Skipper` nil panic di request pertama [echo §15].
- `echoprometheus` memberi label `host` dari header klien dan path mentah untuk 404: kardinalitas tanpa batas [echo §15].
- Contrib `casbin`: user default adalah username Basic tanpa cek password; error handler default mengirim pesan error internal ke klien [echo §7].
- `KeyAuth`: komentar bilang 400 untuk key hilang, kode mengirim 401; ErrorHandler yang mengembalikan nil tanpa `ContinueOnIgnoredError` memberi 200 kosong [echo §6.10].
- `SecureWithConfig` tidak mengisi field nol dengan default, jadi config parsial menjatuhkan nosniff dan XFO [echo §6.19].
- `BodyLimit(0)` berarti batas nol byte, bukan "tidak diset" [echo §6.3].
- Nama sumber extractor yang tidak dikenal dilewati diam-diam [echo §6.9].
- `Recover` tidak me-log; `PanicStackError` berisi stack semua goroutine, yang sampai ke klien dengan `DefaultHTTPErrorHandler(true)` [echo §6.14].
- Handler error default tidak me-log dan menyembunyikan field yang salah di error bind [echo §5, §3].
- Nilai query/form kosong di-bind jadi nol tanpa error; body dilewati diam-diam saat `Content-Length` 0; query tidak di-bind untuk POST/PUT/PATCH [echo §3].
- Tanpa batas body dan hanya `ReadTimeout` 30 s yang diset [echo §9].
- Cookie CSRF default tidak Secure, tidak HttpOnly, tanpa SameSite; token tidak di-mask [echo §6.7].
- Prioritas rule `Rewrite` tidak tentu (iterasi map) [echo §6.18].
- Middleware `Static` di `Use` jalan sebelum guard route atau group (GHSA-5hp7-4fcm-57f9) [echo §6.21].
- `Response.Flush` panic kalau writer tidak bisa flush [echo §4].
- Store memori rate limiter: satu mutex atas map tanpa batas, disapu inline tiap 3 menit [echo §6.13].
- `ContextTimeout` hanya memasang deadline; handler yang mengabaikan `ctx.Done()` tidak dihentikan [echo §6.5].
- Komentar `Config.Logger` bilang TextHandler, kodenya JSON; `ErrCookieNotFound` dan `ErrInvalidListenerNetwork` dideklarasikan tapi tidak dipakai; `Decompressor` punya method unexported sehingga tidak bisa diimplementasikan dari luar [echo §15, §4, §5, §6.8].

## Gorilla

- `gorilla/rpc`: tiga codec (`v2/json`, `v2/protorpc`, v1 `protorpc`) memanggil **`log.Fatal` saat menulis respons gagal**, jadi klien yang putus bisa menghentikan proses; `json2` selalu menjawab HTTP 200 untuk error; body dibaca `io.ReadAll` tanpa batas; tanpa recover panic; tanpa batch; method dengan bentuk lain dilewati diam-diam [gor §20].
- mux: route dengan template buruk, variabel dobel, pasangan `Queries` ganjil atau `Name` kedua menyimpan error dan **diam-diam tidak pernah match**; `Queries` dengan pasangan ganjil mengembalikan `*Route` nil sehingga chaining panic [gor §1].
- mux: reverse URL tidak meng-escape nilai path [gor §1]; 405 tanpa body dan tanpa `Allow` [gor §1]; `path.Clean` menjawab 301 sebelum routing (POST jadi GET di browser) [gor §1]; middleware router tidak jalan untuk 404/405 [gor §2].
- `handlers.ProxyHeaders` percaya entri `X-Forwarded-For` paling kiri tanpa daftar proxy [gor §6].
- `handlers.CORS` tanpa opsi mengizinkan semua origin, menelan OPTIONS tanpa Origin yang diizinkan sebagai 200 kosong, `Vary: Origin` hanya dengan 2+ origin, credentials dengan `*`, dan error opsi dibuang [gor §6].
- `CompressHandler`: `gzip;q=0.8` tidak cocok sehingga q-value mematikan kompresi; tanpa ukuran minimum, tanpa skip untuk body yang sudah terkompres atau 204/304 [gor §6].
- `LoggingHandler` tidak menulis baris saat handler panic, dan melewati baris diam-diam kalau `MultipartForm.RemoveAll()` gagal [gor §6].
- `RecoveryHandler` tidak membedakan `http.ErrAbortHandler` [gor §6].
- websocket: `SetReadLimit` default 0 (tanpa batas) dan menghitung byte terkompresi, jadi ukuran setelah inflate tidak dibatasi; payload teks tidak dicek UTF-8; `HandshakeTimeout` 0 menghapus semua deadline koneksi; tulis bersamaan dan 1000 baca setelah gagal **panic**; subprotocol dipilih dalam urutan klien padahal komentar field bilang preferensi server; `Upgrade` yang deprecated menerima semua origin [gor §13].
- sessions: `CookieStore` default SameSite None dan HttpOnly false; `FilesystemStore` tanpa Secure, SameSite atau HttpOnly dan tanpa GC file kedaluwarsa; `GetRegistry` menimpa `*http.Request` milik pemanggil di tempat [gor §8, §2].
- securecookie: hash key yang hilang baru muncul di `Encode`/`Decode` pertama, bukan di `New` [gor §8].
- csrf v1.7.3 mengasumsikan HTTPS kecuali request ditandai `PlaintextHTTPRequest`; Path cookie tidak diset; pencarian token mem-parse body form [gor §9].
- schema: field bertipe yang tidak didukung dibuang dari info struct, sehingga key-nya dilaporkan sebagai "invalid path", bukan tipe tak didukung [gor §3].
