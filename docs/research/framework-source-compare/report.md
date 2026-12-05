# bites dibanding Fiber, Gin, Echo dan Gorilla, dibaca dari source

Ditulis 2026-12-05, di commit bites `2a01506`. Semua fitur keempat framework dibaca dari **source code** (bukan dokumentasi, beda dengan [`framework-gap/`](../framework-gap/report.md) tanggal 2026-11-03), di clone dangkal pada commit berikut. Tidak ada yang di-build atau dijalankan; setiap klaim punya `file:line` di inventory per framework.

| Framework | Repo dan commit | Tag terdekat | Inventory |
|---|---|---|---|
| Fiber core | `gofiber/fiber` `55f3db4` (fasthttp v1.81.0) | setelah v3.7.0 | [`fiber-core.md`](fiber-core.md) |
| Fiber middleware (33 package) | sama | sama | [`fiber-middleware.md`](fiber-middleware.md) |
| Fiber ekosistem | `gofiber/contrib` `be51c1d` (24 package), `gofiber/storage` `8ce14b6` (33 backend), `gofiber/template` `983b598` (9 engine) | contrib pin v3.7.0 | [`fiber-ecosystem.md`](fiber-ecosystem.md) |
| Gin + 21 gin-contrib | `gin-gonic/gin` `eb4d4b5`, SHA tiap contrib di inventory | setelah v1.12.0 | [`gin.md`](gin.md) |
| Echo + echo-contrib | `labstack/echo` `59aacdd`, `labstack/echo-contrib` `1c1e57f` | v5.4.7 | [`echo.md`](echo.md) |
| Gorilla (mux, websocket, sessions, handlers, csrf, schema, securecookie, rpc) | SHA dan tanggal commit terakhir di inventory (2023 sampai 2025-03) | csrf v1.7.3, schema v1.4.1, securecookie v1.1.2, sessions v1.4.0 | [`gorilla.md`](gorilla.md) |
| bites | `2a01506` | belum ada tag | [`bites.md`](bites.md) |

Perbandingannya ada di [**`matrix.md`**](matrix.md):

- 364 baris fitur dalam 20 bagian (routing, binding, respons, error, auth, session, keamanan, limit, kompresi, static, realtime, server, observability, testing, storage, job, OpenAPI, config);
- 74 baris middleware, digabung menurut fungsinya, dengan default masing-masing framework;
- 29 baris default keselamatan (bagian 4 "Default keselamatan");
- daftar gap bites dalam tiga kelompok (bagian 5A, 5B, 5C);
- yang hanya dimiliki bites;
- 89 bug dan kelemahan keempat framework yang terlihat di source, untuk dipakai sebagai skenario uji tekanan.

Cara kerjanya: satu agent per framework membuat inventory dari source dengan taksonomi yang sama (dua agent untuk Fiber, karena core-nya saja sekitar 68 ribu baris), dan agent terpisah membuat inventory bites dari surface golden, reference, module dan roadmap. Inventory luar tidak diizinkan menilai bites, supaya fitur bites yang bernama lain (Policy, Provider, `limit`, Component) tidak dikira tidak ada. Lalu satu agent verifikasi memeriksa 50 sel acak terhadap source (41 cocok, 9 diperbaiki di tempat), saya mengecek sendiri sebagian rujukan `file:line`, dan setiap item "bites tidak punya" di-grep di surface golden dan reference. Pengecekan itu menemukan bahwa beberapa item yang ditandai "tidak ada" sebenarnya bisa dipakai lewat `stdhttp.Handle`, jadi sudah dikoreksi.

## Kesimpulan

**Dari sisi fitur, gap bites terhadap keempat framework ini tidak sebesar yang dikira.** Rasa "gap-nya masih besar" kemungkinan datang dari tiga hal yang memang ada, tapi bukan penghalang rilis:

1. **Lebar ekosistem, bukan kedalaman fitur.** Fiber punya 33 backend storage, 9 engine template, 24 package contrib. Di bites, kebutuhan yang sama dipenuhi dengan satu interface per kebutuhan, masing-masing dengan suite kesesuaian dan store untuk Postgres dan Redis. Jumlah package bites lebih sedikit, tapi setiap kebutuhan yang umum sudah tertutup.
2. **Kenop router dan format.** Regex di segmen, param opsional, `Any`, mount sub-app, routing host, XML/YAML/MsgPack/Protobuf, JSONP, trailing-slash redirect. Hampir semuanya ada di roadmap (item 13, 18, 21, 29) atau sengaja ditolak (ADR 0018, ADR 0078), dan jarang dibutuhkan API JSON.
3. **HTML.** Fiber, Gin dan Echo bisa merender halaman, flash message dan method override. Ini **not-goal** (ADR 0078). Ini perbedaan posisi yang paling terasa bagi pengguna yang datang dari Gin atau Echo, jadi perlu terlihat jelas di README, bukan ditutup.

**Di banyak area, bites justru lebih lengkap daripada keempatnya.** Tidak satu pun dari keempatnya punya:

- job queue atau cron;
- OpenAPI yang diturunkan dari tipe (swaggo butuh anotasi dan CLI, dan hasilnya Swagger 2.0);
- broker realtime antar instance;
- idempotency yang dijaga spec;
- session bertipe;
- klien keluar yang tahu apakah request sudah terkirim;
- migrasi;
- klien TypeScript.

Hanya Fiber yang punya idempotency (in-memory, tanpa pengecekan body).

**Default keselamatan adalah pembeda terbesar** (bagian 4 "Default keselamatan" di [`matrix.md`](matrix.md)):

- Fiber, Gin dan Echo memberi context yang di-pool ke handler.
- Tak satu pun dari keempatnya menjawab panic secara default (kecuali `gin.Default()`, yang menjawab 500 tanpa body). Di Fiber, panic mematikan proses. Di Gin `New()`, Echo dan Gorilla, `net/http` yang me-recover: koneksi ditutup tanpa jawaban, prosesnya tetap jalan.
- Gin tidak punya batas body dan mempercayai semua proxy.
- Fiber mengirim `err.Error()` ke klien.
- Error validasi Gin dan Echo tidak menyebut field wire.
- Echo menimpa route ganda tanpa peringatan, dan header serta idle timeout-nya hanya efektif 30 s karena jatuh ke `ReadTimeout`.
- Route mux Gorilla yang salah tidak pernah match, juga tanpa peringatan.

bites tidak punya satu pun dari masalah ini, dan sebagian besar dijaga oleh test atau refusal. Satu agent mengecek ini ke kode bites:

- timeout head 10 s, body 30 s, write 30 s, idle 60 s (`app.go:143-152`);
- panic dijawab 500 problem+json (`internal/engine/conn.go:756`);
- WebSocket 64 KiB per pesan dengan anggaran reassembly 64 MiB;
- member JSON tak dikenal menjadi 400;
- CORS menolak origin kosong;
- cookie session `__Host-` Secure Lax;
- `/livez` dan `/readyz` nyala;
- route ganda ditolak `app.Check()`.

**Yang benar-benar menahan v0.1.0 tetap yang tertulis di roadmap, bukan fitur.** Hasil scan source ini sejalan dengan isi roadmap:

- tier Important kosong;
- tag menunggu study diulang (Sonnet dan Opus), lalu comparison run di mesin bench (`bench/release.sh`);
- setelah itu halaman rilis, lalu tag core dan tiap module.

Tidak ada fitur keempat framework ini yang dibutuhkan "hampir semua aplikasi" dan absen dari bites.

## Gap yang layak dipertimbangkan, urut dari dampak

Ini pendapat, bukan pengukuran: perkiraan berapa banyak aplikasi yang membutuhkannya, dari perbandingan ini.

**Sudah tertutup hari ini lewat `stdhttp`, walau inventory awal menandainya gap.** `stdhttp.Handle` memasang `http.Handler` apa pun di sebuah Router dengan policy-nya. Ini jalur lambat: sekitar 64 alokasi per request, tanpa `Hijack`.

- **pprof dan expvar:** `stdhttp.Handle(app.Require(bites.Allow(operators)), "/debug/pprof/", http.DefaultServeMux)` (guide `mounting-net-http.md`). Lebih aman daripada Fiber, Gin contrib dan Echo contrib, yang ketiganya memasang pprof **tanpa auth**.
- **fgprof, listing direktori, `gorilla/rpc`:** dipasang dengan cara yang sama.
- **Reverse proxy:** `httputil.ReverseProxy`, dengan body dibaca utuh sampai `MaxBody` dan tanpa WebSocket.
- **HTTP/2 dan `autocert`:** bisa kalau seluruh app disajikan lewat `stdhttp.Handler` di server `net/http`.

Yang tersisa di #13, #15, #22 dan #27 adalah versi first-party dan jalur cepatnya. Jadi tidak perlu dinaikkan; cukup pastikan cara ini terlihat di guide observability dan deploying, supaya orang yang datang dari Gin tidak mengira fiturnya tidak ada.

**Sudah di roadmap, layak dipertimbangkan sebelum v0.1.0:**

1. **Access log yang bisa dibentuk** (#7, Fairly important): skip path, pilih field, dump body terbatas dengan redaksi. Fiber, Echo dan Gin punya, dan Fiber `${reqHeaders}` menulis `Authorization` tanpa redaksi. Ini hal pertama yang diminta orang begitu log mulai bising.
2. **Response cache dan coalescing** (#9). Fiber dan Gin punya, keduanya dengan bug di source: cache gin-contrib memutar ulang `Set-Cookie` ke klien lain dan `SiteCache` tidak pernah menyimpan. Bisa ditunda; `cache.Remember` sudah menutup cache di level data.
3. **Database selain Postgres** (#2). Bukan dari keempat framework ini (tak satu pun punya lapisan database), tapi penghalang adopsi terbesar untuk aplikasi yang bukan Postgres. Untuk 0.x boleh ditunda asalkan README bilang terang-terangan bahwa bites adalah framework untuk Postgres.

**Tidak ada dan tidak di roadmap, layak ditambahkan ke roadmap** (lengkapnya di bagian 5A [`matrix.md`](matrix.md): 22 item, 19 setelah koreksi `stdhttp`):

4. **Pelaporan error ke Sentry atau APM.** Fiber contrib punya `sentry` dan `newrelic`. Banyak aplikasi produksi memakai Sentry. Bisa ditulis sebagai `Observer` hari ini, tapi tidak ada module dan tidak ada item roadmap.
5. **Login OAuth2 / OIDC** (redirect, callback, daftar provider). Keempatnya juga tidak punya, tapi `bites new -auth` sudah menulis login password, jadi "login dengan Google" adalah langkah berikut yang wajar. Hari ini hanya OAuth di dokumen API yang ada di roadmap (pertanyaan terbuka).
6. **Klien WebSocket keluar** (Gorilla `Dialer`), dan **literal setelah param** gaya Google AIP (`/:id:cancel`, Echo). Keduanya kecil; dicatat supaya tercatat sebagai keputusan.

Sisanya (captcha, WAF, deflate, server push, dashboard monitor, routing per query) dibutuhkan sedikit aplikasi atau biasanya ditangani di edge.

## Yang ditemukan tentang roadmap bites sendiri

Roadmap menulis daftar "yang punya" dari dokumentasi 2026-11-03. Source menunjukkan beberapa sudah basi:

- **#5** masih bilang store idempotency bersama belum ada, padahal `modules/pgidempotency` dan `modules/redisidempotency` sudah dibangun (ADR 0118).
- **#21** menyebut `?pretty` milik Echo; source Echo v5.4.7 tidak punya.
- **#27** menyebut Echo untuk ACME; Echo v5 sudah menghapus autocert dari core (hanya disebut di README). Gin `autotls` tidak dibaca di sini.
- Deprecation/Sunset: `bites.md` menandainya tidak ada, tapi reference `openapi.md` mendokumentasikan cara mengirimnya lewat `UseEach` dan `RouteInfo.Deprecated`, jadi matrix menandainya "beda desain".

Tidak ada yang diedit di roadmap atau ADR; perbaikan ini menunggu keputusan maintainer.

## Yang tidak bisa dipastikan

- Clone-nya dangkal (satu commit), jadi riwayat pemeliharaan Gorilla ("diarsipkan 2022, dihidupkan lagi 2023") tidak bisa dibaca dari git. Yang terlihat hanya commit terakhir per repo (2023 sampai 2025-03).
- Yang tidak di-clone sehingga tidak dibaca dari source: `fasthttp/websocket` (pustaka di bawah websocket Fiber); `labstack/echo-jwt`, `echo-otel` dan `echo-prometheus`; gin-contrib `csrf`, `jwt` dan `autotls`. Yang disebut tentang paket-paket ini berasal dari README dan ditandai di inventory.
- Tidak ada yang dijalankan, jadi 89 bug di bagian 7 [`matrix.md`](matrix.md) adalah bacaan source yang belum direproduksi. Tiga sudah dicek ulang ke source dan cocok: cache gin-contrib yang memutar ulang `Set-Cookie` dengan key URI saja, `SiteCache` yang tidak pernah menyimpan, dan `${reqHeaders}` Fiber yang tanpa redaksi. Sisanya perlu probe sebelum dikutip sebagai fakta di ADR.
- Klaim bahwa fasthttp tidak me-recover panic dicek ke v1.78.0 dari module cache, sedangkan Fiber mem-pin v1.81.0.
- Penilaian "berapa banyak aplikasi yang butuh" adalah pendapat.
