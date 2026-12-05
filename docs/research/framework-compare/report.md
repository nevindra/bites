# bites (API baru) dibanding Laravel for Go, Fiber, Gin dan Huma

Ditulis 2026-12-05, di commit `64cfeb1` (setelah wave 6 readable API). Yang dibandingkan: Laravel for Go (`go.laravel.com` v0.1.1, framework dibaca di commit `75a6868`), Fiber v3.6.1, Gin v1.12.0, Huma v2.40.0. Dokumen ini menggantikan [`dx-comparison.md`](https://github.com/nevindra/bites/blob/4d6702cc13c9a65b88cdf6e4248bd63f68cbb756/docs/research/dx-comparison.md) (2026-11-02), yang ditulis sebelum overhaul dan memakai API lama (section `Path`/`Query`, tipe bernama dengan method `Length`, `bites.Public()` sebagai opsi route).

**Asal setiap klaim.**

- **Kode bites** diambil dari program referensi di [`api-redesign/readable/`](../api-redesign/readable/), yang dites terhadap tree ini di wave 5 dan 6 (crud, auth, upload, realtime, jobs), dan dari [`readable-study/`](../readable-study/report.md).
- **Fitur Fiber, Gin dan Huma** dibaca dari dokumentasi resminya pada 2026-11-03 dan dicatat per baris dengan URL di [`framework-gap/`](../framework-gap/report.md) (`fiber.md`, `gin.md`, `huma.md`).
- **Fitur Laravel for Go** dibaca dari 68 halaman Markdown di `docs/` repo `laravel/go-framework` ([`fullstack/laravel-go.md`](../framework-gap/fullstack/laravel-go.md)), karena situs laravel.com/go menolak fetch otomatis.
- **Perilaku yang ditandai [probe]** berasal dari program yang benar-benar dijalankan: Fiber, Gin dan Huma di [`dx-comparison.md`](https://github.com/nevindra/bites/blob/4d6702cc13c9a65b88cdf6e4248bd63f68cbb756/docs/research/dx-comparison.md), Laravel for Go di [`laravel-go-compare/`](../laravel-go-compare/report.md) (v0.1.1, dengan SQLite). Perilaku itu tidak bergantung pada API bites, jadi masih berlaku.
- **Kode Laravel for Go yang ditandai [compiled]** dirakit dari dokumentasinya lalu dikompilasi dan dijalankan di probe yang sama. Yang ditandai [docs] dikutip dari dokumentasinya saja.
- **Potongan kode Fiber, Gin dan Huma** ditulis dari dokumentasinya dan **tidak dikompilasi atau dijalankan di sini**, jadi detailnya bisa sedikit meleset.
- **Angka performa** hanya ada untuk bites dan Huma ([`bench/result/milestone1.md`](../../../bench/result/milestone1.md)), dan pengukuran itu dibuat sebelum overhaul. [`readable-after/`](../readable-after/report.md) menunjukkan overhaul tidak menaikkan angka bites yang dijaga. Fiber, Gin dan Laravel for Go tidak diukur di sini; dokumentasi Laravel for Go sendiri tidak membuat klaim performa.
- **Penilaian "enak dibaca"** adalah pendapat, bukan hasil studi pengguna.

**Tentang "Laravel".** Di seluruh dokumen ini "Laravel" berarti **Laravel for Go**: framework Go dari organisasi Laravel, berstatus beta (v0.1.x), satu module di atas `net/http` dengan handler `func(r *web.Request) *web.Response`. Bukan Laravel PHP.

**Apa yang berubah sejak [`laravel-go-compare/`](../laravel-go-compare/report.md) (2026-12-03).** Laporan itu membandingkan Laravel for Go dengan API bites yang lama, dan menyebut tiga hal yang harus bites ambil dari Laravel: sign-in satu panggilan, test client yang terbaca seperti kalimat, dan aturan validasi satu baris per field. Ketiganya sekarang sudah ada di bites (`auth.Accounts.Attempt`, `bitetest.New` dengan `Expect`/`ExpectInvalid`, tag `validate`), jadi beberapa skor di laporan itu berbalik di sini.

## Ringkasan

**Mana yang lebih baik bergantung pada apa yang dibangun.** Ringkasnya:

- **Untuk API JSON yang dibangun dan dirawat oleh agent AI (target bites), bites unggul.** Di antara kelimanya, hanya bites yang:
  - menolak route tanpa auth saat compile;
  - menolak kesalahan tipe sebelum request pertama, dengan file dan baris;
  - membuat satu struct menjadi routing, decoding, validasi, jawaban 400 yang menyebut field, dan dokumen OpenAPI tanpa anotasi tambahan.
- **Huma paling dekat dengan bites** dan paling matang untuk API yang berpusat pada OpenAPI. Kelebihannya:
  - validasi berbasis JSON Schema yang lebih kaya;
  - bisa dipakai di atas router mana pun, termasuk Gin dan Fiber;
  - komunitas dan versi stabil (v2).

  Kekurangannya: kesalahan tipe tetap jalan diam-diam, default auth terbuka, dan alokasi per request jauh lebih besar.
- **Laravel for Go unggul jauh soal kelengkapan:**
  - ORM generik dengan relasi, query builder, schema builder, factory dan seeder;
  - mail, notifikasi, SMS, Slack, search, feature flag, workflow yang durable, Inertia;
  - test dengan fake untuk hampir setiap subsistem.

  Untuk aplikasi web full-stack (halaman, form, mail) dan tim yang datang dari Laravel PHP, Laravel for Go lebih cepat sampai ke demo pertama. Harganya:
  - semua handler punya satu signature `func(r *web.Request) *web.Response`, jadi compiler tidak memeriksa apa pun tentang input;
  - kesalahan baru muncul saat request mencapai barisnya;
  - route terbuka sampai middleware auth dipasang, dan field asing di body diterima dengan 201 [probe];
  - tidak ada OpenAPI;
  - masih beta (v0.1.x), tanpa angka performa.
- **Gin dan Fiber adalah router plus middleware, bukan kontrak.** Keduanya cepat dipelajari dan punya ekosistem paling besar di Go, tapi:
  - validasi, format error, OpenAPI dan auth disusun sendiri;
  - context yang di-pool bisa bocor ke goroutine [probe].
  
  Untuk tim yang sudah biasa dan ingin kontrol penuh, keduanya masih masuk akal. Untuk agent, keduanya paling banyak meninggalkan jebakan.

**Di mana bites masih kalah:**
- belum ada tag, belum ada pengguna;
- test kurang kaya dibanding Laravel for Go (belum ada factory dan fake untuk mail, HTTP keluar, event);
- ekosistem kecil, dan tidak ada ORM, mail, notifikasi, search, workflow, halaman HTML, atau generator `make:*`;
- validasi lebih sedikit kata kunci dibanding Huma;
- hasil studi blind belum mencapai target v0.1.0 ([`readable-study/`](../readable-study/report.md)).

## Kartu skor

Skor 1 sampai 5. Ini penilaian, dan alasannya ada di bagian per skenario di bawah.

| Kriteria | bites | Huma | Laravel for Go | Gin | Fiber |
|---|---|---|---|---|---|
| Kontrak dari tipe (satu struct = route, decode, validasi, dokumen) | 5 | 4 | 2 | 1 | 2 |
| Kesalahan tertangkap sebelum request pertama | 5 | 3 | 1 | 1 | 2 |
| Jawaban error ke client (format, nama field) | 5 | 5 | 3 | 1 | 1 |
| Aman secara default (auth, limit, field asing) | 5 | 3 | 2 | 1 | 2 |
| Keringkasan handler CRUD | 4 | 3 | 4 | 3 | 3 |
| Auth dan session | 4 | 1 | 5 | 2 | 3 |
| Upload | 4 | 3 | 5 | 3 | 3 |
| Realtime (WebSocket, SSE) | 5 | 3 | 4 | 1 | 3 |
| Job dan cron | 4 | 1 | 5 | 1 | 1 |
| Testing | 4 | 3 | 5 | 2 | 2 |
| OpenAPI | 5 | 5 | 1 | 2 | 2 |
| Performa dan memori | 5 (terukur) | 3 (terukur) | ? (tidak diukur) | 4 (klaim) | 5 (klaim) |
| Ekosistem dan kematangan | 1 | 3 | 3 | 5 | 4 |
| Agent menulisnya benar sekali jalan | 4 | 3 | 3 | 2 | 2 |

Gin di baris "jawaban error" dapat 1 karena defaultnya teks mentah dari library tanpa nama field [probe]. Fiber dapat 1 karena kesalahan binding default-nya **500**, dengan teks error Go di body [probe]. Laravel for Go dapat 3 di "ekosistem dan kematangan": fiturnya paling lengkap dan organisasinya besar, tapi masih beta v0.1.x dan baru dirilis, jadi contoh dan jawaban di internet masih sedikit.

## 1. CRUD: path, query, body, validasi, 201 + Location, 404

### bites (dites, `readable/crud`)

```go
type NoteID struct {
	ID int64 `path:"id"`
}

type CreateNote struct {
	Body struct {
		Title string `validate:"min=1,max=200"`
		Body  string
	}
}

func (h *Notes) Create(ctx context.Context, in CreateNote) (bites.Created[Note], error) {
	n, err := notesTable.Insert(ctx, h.db, Note{Title: in.Body.Title, Body: in.Body.Body})
	return bites.Created[Note]{Body: n, Location: h.show.URL(NoteID{ID: n.ID})}, err
}

func (h *Notes) Get(ctx context.Context, in NoteID) (Note, error) {
	return findNote.One(ctx, h.db, in.ID) // pg.ErrNotFound menjawab 404 sendiri
}

func (h *Notes) List(ctx context.Context, in pg.FeedQuery) (pg.FeedPage[Note], error) {
	return allNotes.Fetch(ctx, h.db, in) // ?after= dan ?limit= (1..100, default 50)
}

// newApp
keyed := app.Require(bites.APIKey("X-API-Key", apiKey))
notes.show = keyed.Get("/notes/{id}", notes.Get)
keyed.Post("/notes", notes.Create)
keyed.Get("/notes", notes.List)
```

Seluruh program CRUD lima route (termasuk PATCH dan keyset paging) adalah 76 baris `notes.go` plus 21 baris `app.go`. Yang diberikan oleh tipe, tanpa kode tambahan:
- `{id}` tanpa field `path:"id"` ditolak oleh `app.Check()`;
- `ID` bukan angka menjadi 400 `path.id`;
- field asing di body ditolak dengan 400 `body.extra: unknown field`;
- `Location` dibangun dari pola route, jadi tidak bisa berbeda dari route-nya;
- dokumen OpenAPI ditulis dari struct yang sama.

### Huma (dari dokumentasi)

```go
type NoteID struct {
	ID int64 `path:"id"`
}

type CreateNoteInput struct {
	Body struct {
		Title string `json:"title" minLength:"1" maxLength:"200"`
		Body  string `json:"body,omitempty"`
	}
}

type NoteOutput struct {
	Location string `header:"Location"`
	Body     Note
}

huma.Register(api, huma.Operation{
	Method: http.MethodPost, Path: "/notes", DefaultStatus: http.StatusCreated,
}, func(ctx context.Context, in *CreateNoteInput) (*NoteOutput, error) {
	n, err := store.Insert(ctx, in.Body.Title, in.Body.Body)
	if err != nil {
		return nil, err
	}
	return &NoteOutput{Location: fmt.Sprintf("/notes/%d", n.ID), Body: n}, nil
})

huma.Get(api, "/notes/{id}", func(ctx context.Context, in *NoteID) (*NoteOutput, error) {
	n, err := store.Find(ctx, in.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, huma.Error404NotFound("note not found")
	}
	return &NoteOutput{Body: n}, err
})
```

Bentuknya paling mirip bites: Input struct, handler `func(ctx, *In) (*Out, error)`, dan OpenAPI dari tipe. Bedanya:
- Status 201 ditulis di `Operation`, bukan di tipe jawaban.
- `Location` disusun dari string, karena tidak ada URL bertipe dari route.
- Body dibungkus `*Output{Body}` pointer.
- Field asing ditolak secara default, sama seperti bites [probe].
- Kalau tag `path` lupa ditulis, handler tetap jalan dengan `ID = 0` dan menjawab 200 [probe]. bites menolak ini sebelum server jalan.

### Laravel for Go [compiled]

Dirakit dari `handlers.md`, `models.md`, `requests.md` dan `validation.md`, lalu dikompilasi dan dijalankan di v0.1.1 dengan SQLite ([`laravel-go-compare/`](../laravel-go-compare/report.md)).

```go
type NoteForm struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

func (f *NoteForm) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Title, rule.Required, rule.Max(200)),
		rule.Field(&f.Body, rule.Max(10000)),
	)
}

func Store(r *web.Request) *web.Response {
	form, err := r.Validate[NoteForm]()
	if err != nil {
		return web.Fail(err)
	}
	note := models.Note{Title: form.Title, Body: form.Body}
	if err := model.Create(r, &note); err != nil {
		return web.Fail(err)
	}
	return web.Created(note)
}

func Show(r *web.Request) *web.Response {
	note, err := model.FromRoute[models.Note](r, "note")
	if err != nil {
		return web.Fail(err)
	}
	return web.JSON(note)
}

route.Resource("notes", routing.Resource{
	Index: notes.Index, Store: notes.Store, Show: notes.Show, Update: notes.Update, Destroy: notes.Destroy,
})
```

Ringkas: `route.Resource` memasang lima route sekaligus, ORM generik menyimpan dan mencari, dan `rule.Field(&f.Title, ...)` adalah referensi yang dicek compiler (field di-rename, build gagal). Yang terlihat saat dijalankan [probe]:
- Field asing di body (`"bogus": 1`) **diterima, 201**.
- `GET /notes/abc` dan `/notes/99` sama-sama `404 {"message":"db: no row in notes matched the query"}`, jadi id yang bukan angka tidak dibedakan dari id yang tidak ada.
- `web.Created(note)` tidak mengirim `Location`; tidak ada URL bertipe dari route.
- Tidak ada dokumen API dari kode ini.

Karena semua handler punya signature yang sama, input baru bertipe di dalam handler lewat `r.Validate[NoteForm]()`, dan path param dibaca dengan nama string (`"note"`).

### Gin (dari dokumentasi)

```go
type CreateNote struct {
	Title string `json:"title" binding:"required,max=200"`
	Body  string `json:"body"`
}

type NoteID struct {
	ID int64 `uri:"id" binding:"required"`
}

api := r.Group("/notes", apiKey())
api.POST("", func(c *gin.Context) {
	var in CreateNote
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	n, err := store.Insert(c.Request.Context(), in)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return
	}
	c.Header("Location", fmt.Sprintf("/notes/%d", n.ID))
	c.JSON(http.StatusCreated, n)
})

api.GET("/:id", func(c *gin.Context) {
	var in NoteID
	if err := c.ShouldBindUri(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	// ...
})
```

Paling familiar bagi programmer Go, tapi semuanya tulisan tangan:
- Format error ditentukan sendiri di setiap handler. `err.Error()` berisi teks validator mentah: `Key: 'J.Name' Error:Field validation for 'Name' failed on the 'required' tag` [probe].
- Lupa `return` setelah `c.JSON` berarti kode setelahnya tetap jalan [probe].
- Field asing diterima, kecuali `EnableJsonDecoderDisallowUnknownFields()` dinyalakan secara global.
- Tidak ada OpenAPI tanpa swag (komentar anotasi yang bisa berbeda dari kode).

### Fiber v3 (dari dokumentasi)

```go
type CreateNote struct {
	Title string `json:"title" validate:"required,min=1,max=200"`
	Body  string `json:"body"`
}

app := fiber.New(fiber.Config{StructValidator: &goPlaygroundValidator{v: validator.New()}})
api := app.Group("/notes", keyauth.New(keyauth.Config{Validator: checkKey}))

api.Post("/", func(c fiber.Ctx) error {
	var in CreateNote
	if err := c.Bind().Body(&in); err != nil {
		return err // tanpa WithAutoHandling: 500 secara default [probe]
	}
	n, err := store.Insert(c, in) // fiber.Ctx juga context.Context di v3
	if err != nil {
		return err
	}
	c.Location(fmt.Sprintf("/notes/%d", n.ID))
	return c.Status(fiber.StatusCreated).JSON(n)
})
```

Bentuknya mirip Gin, tapi handler mengembalikan `error` (lebih aman daripada Gin). Masalahnya:
- Kesalahan binding default-nya **500**, dengan teks error di body. Jadi 400 harus disusun sendiri lewat `ErrorHandler` [probe].
- String yang dibaca dari `Ctx` milik buffer fasthttp, dan bisa berubah menjadi milik request lain kalau disimpan, kecuali `Immutable` dinyalakan [probe].

### Pembacaan

- **Paling ringkas dibaca:** Laravel for Go untuk CRUD penuh (`route.Resource` dan ORM), bites untuk satu handler. Jumlah barisnya hampir sama, tapi bites juga memberi paging, `Location`, 404 yang dibedakan dari 400, dan dokumen API.
- **Paling sedikit boilerplate per handler:** bites. Status, `Location` dan 404 berasal dari tipe; tidak ada `if err != nil { return web.Fail(err) }` atau `c.JSON(...); return`.
- **Huma** menulis sekitar 1,5 kali kode bites untuk hasil yang hampir sama.
- **Gin dan Fiber** sekitar 2 kali, dan hasilnya lebih lemah: format error buatan sendiri, tanpa dokumen.

## 2. Yang diterima client saat input salah

| Framework | Status | Body |
|---|---|---|
| bites | 400 | problem+json, semua kesalahan sekaligus, lokasi wire (`body.title`, `path.id`), nama rule dan batasnya, tidak memantulkan nilai yang dikirim client |
| Huma | 422 (400 untuk JSON rusak) | problem+json, semua kesalahan sekaligus, `location: "path.id"`, dan memantulkan `value` yang dikirim client [probe] |
| Laravel for Go | 422 | `{"message":"The title field is required.","errors":{"title":["The title field is required."]}}` untuk JSON [probe], redirect kembali dengan error untuk form browser; field asing diterima [probe] |
| Gin | sesuai yang ditulis handler | teks error library tanpa nama field wire [probe] |
| Fiber v3 | **500** secara default | `bind "id" from uri: schema: error converting value...`; 400 teks polos hanya dengan `WithAutoHandling()` [probe] |

bites dan Huma setara di sini; Laravel for Go dekat, tapi pesannya tidak menyebut lokasi wire (`title`, bukan `body.title`) dan tidak menolak field asing. bites sedikit lebih aman karena tidak memantulkan nilai dari client: token yang salah tempel tidak muncul lagi di log atau di layar.

## 3. Saat kode salah: kapan ketahuan

Contohnya route `/notes/{id}` dengan field yang lupa diberi tag atau salah nama, output yang tidak bisa jadi JSON, atau route tanpa auth.

| Framework | Kapan | Contoh |
|---|---|---|
| bites | **compile** untuk route tanpa auth (`app.Get` tidak ada; route hanya bisa ditambahkan ke Router dari `app.Public()` atau `app.Require(policy)`); **`app.Check()`** untuk sisanya, semua sekaligus, masing-masing dengan route, field, file dan baris | `GET /notes/{id} (app.go:12): the pattern has {id} and the Input NoteID has no field with path:"id"` |
| Huma | saat registrasi untuk sebagian (min/max/default yang tidak masuk akal panic); tag path yang hilang **tidak** ketahuan | handler jalan dengan `ID = 0`, jawabannya 200 [probe] |
| Laravel for Go | saat request mencapai baris itu, kecuali yang tertangkap compiler (`rule.Field` memakai pointer field) | `r.PathValue("idd")` untuk `{id}` = string kosong, 200; typo kolom (`WhereEq("titel", ...)`) = panic saat request yang menyebut kolom yang ada, dijawab 500; route tanpa `auth.Authenticate{}` = terbuka, dan grup `api` tidak punya middleware secara default [probe, docs] |
| Gin | saat request | `c.Param("idd")` = string kosong, 200 |
| Fiber | saat registrasi untuk bentuk handler yang salah, sisanya saat request | `c.Params("idd")` = string kosong |

Ini perbedaan yang paling besar. Kesalahan yang di framework lain baru muncul di produksi, di bites muncul di `go test` pertama: `bitetest.New` memanggil `app.Check()`.

## 4. Auth: login, session, route terlindungi, admin

### bites (dites, `readable/auth`)

```go
func (a *Auth) LogIn(ctx context.Context, in LogIn) (User, error) {
	acct, err := a.accounts.Attempt(ctx, in.Body.Email, in.Body.Password)
	if err != nil {
		return User{}, err // 401 yang sama untuk email tak dikenal dan password salah; 429 setelah 5 kali per menit
	}
	in.Session.Set(Login{UserID: acct.ID}) // id session baru; cookie-nya dibawa jawaban
	return acct.User(), nil
}

bites.NewSessions[Login](app, bites.SessionOptions{Keys: []bites.Key{d.SessionKey}, Store: d.Sessions})
app.Provide(a.User) // Login -> User; session tanpa Login = 401 sebelum handler

signedIn := app.Require(bites.Authenticated[User]())
signedIn.Get("/me", a.Me) // func(ctx, struct{ User User }) (User, error)
signedIn.Require(bites.Allow(isAdmin)).Get("/admin/stats", a.Stats)
```

`auth.Accounts.Attempt` sudah menangani rate limit per email, hash decoy untuk email tak dikenal, jawaban yang sama untuk kedua kegagalan, dan rehash kalau hash lama lemah. User yang login masuk ke handler sebagai field bertipe, dan skema cookie-nya masuk ke OpenAPI. Router admin dibuat dari router `signedIn`, jadi hanya bisa lebih ketat, tidak bisa dibuka lagi.

### Laravel for Go [docs]

```go
if err := auth.Attempt(r, form.Email, form.Password, form.Remember); err != nil {
	return web.Fail(err) // password salah = error validasi pada email
}
return auth.RedirectIntendedRoute("dashboard")

route.Middleware(auth.Authenticate{}).Group(func(route *routing.Router) {
	route.Get("/dashboard", dashboard.Show).Name("dashboard")
})
```

Paling lengkap di antara kelimanya:
- `Attempt` mencari user, mengecek password, merotasi id session, punya throttle dan rehash.
- Remember-me, logout dari perangkat lain, ganti password, verifikasi email, reset password dan social login (Google, GitHub, Microsoft) masing-masing punya halaman dokumentasi.
- Policy dan ability untuk otorisasi per model.

Tapi guard bersifat opt-in: route terbuka sampai `.Middleware(auth.Authenticate{})` dipasang, dan user yang login dibaca dari context saat jalan, bukan sebagai field bertipe.

### Huma, Gin, Fiber

- **Huma:** tidak punya session atau login. Auth ditulis sebagai middleware `func(ctx huma.Context, next)` yang membaca header, plus `Operation.Security` untuk dokumen. **Keduanya terpisah**: dokumen bisa bilang route dilindungi sementara middleware-nya tidak dipasang.
- **Gin:** `gin.BasicAuth` bawaan; session dan JWT lewat gin-contrib. User yang login disimpan di `c.Set("user", u)` dan dibaca dengan `c.MustGet("user").(User)`, yaitu type assertion saat jalan.
- **Fiber:** middleware `session`, `keyauth`, `csrf` resmi, JWT di contrib. User disimpan di `c.Locals`; v3 punya generic `fiber.Locals[V]`, tapi tetap dibaca saat jalan.

Laravel for Go unggul dari sisi kelengkapan fitur auth. bites unggul dari sisi aman secara default dan tipe, dan untuk login biasa jumlah barisnya sekarang sama dengan Laravel for Go: satu panggilan `Attempt`. Di laporan 2026-12-03 bites masih butuh sekitar 30 baris untuk sign-in. Huma, Gin dan Fiber menyerahkan sebagian besar alur ke developer.

## 5. Upload

### bites (dites, `readable/upload`)

```go
type UploadFile struct {
	Form struct {
		Title string         `validate:"min=1,max=100"`
		File  bites.FormFile `validate:"accept=image/png image/jpeg image/webp,maxsize=5MiB"`
	}
}
```

Batas body route diturunkan dari `maxsize`. Tipe file dicek dari byte-nya (sniff), bukan dari header client, dan dokumen API menulis bentuk multipart-nya. Link download bertanda tangan dibuat dari route bertipe: `signer.SignURL(f.show, in, exp)`.

### Yang lain

- **Laravel for Go [compiled]:** `rule.Field(&f.Avatar, rule.Required, rule.Image, rule.Max(2048))`, lalu `form.Avatar.Store(r, storage.Use("public"), "avatars")`, yang memberi nama acak dengan ekstensi yang benar. Lebih ringkas dari bites; disk lokal, public, S3 dan temporary URL tersedia.
- **Huma:** `huma.MultipartFormFiles[T]` dan `huma.FormFile`, dengan `contentType` di tag. Upload tidak punya batas default (dokumentasinya sendiri bilang begitu).
- **Gin:** `c.FormFile("file")` lalu `c.SaveUploadedFile`. Ringkas, tapi batas, tipe dan validasi ditulis sendiri; `MaxMultipartMemory` hanya mengatur berapa yang disimpan di memori.
- **Fiber:** `c.FormFile("file")` dan `c.SaveFile`. Sama seperti Gin.

## 6. Realtime: WebSocket dan SSE

### bites (dites, `readable/realtime`)

```go
func (c *Chat) Join(ctx context.Context, in Speaker, s *bites.Socket[Line]) (bites.Inbox[Say], error) {
	return bites.Inbox[Say]{
		OnMessage: func(ctx context.Context, m Say) error { return c.say(ctx, in, m.Text) },
	}, c.rooms.Subscribe(in.Room, s)
}

func (c *Chat) Watch(ctx context.Context, in RoomPath) (bites.Events[Line], error) {
	return c.rooms.Events(in.Room)
}
```

WebSocket ada di core, ditulis sendiri tanpa dependensi. Pesan masuk dan keluar bertipe, pesan masuk divalidasi (pesan yang salah menutup socket dengan kode 1007 dan menyebut field-nya), dan antreannya dibatasi. Topic memakai broker lokal, Postgres atau NATS. SSE memakai Topic yang sama.

### Yang lain

- **Laravel for Go [compiled]:** event dengan method `BroadcastOn()` lalu `event.Dispatch(r, NoteShipped{ID: 1})`; channel privat diotorisasi di `routes/channels.go`. Browser memakai Laravel Echo lewat protokol Pusher. Reverb adalah server WebSocket untuk development, dan dokumentasinya mengarahkan produksi ke Reverb terkelola di Laravel Cloud. Arahnya server ke browser; broadcast menunggu commit transaksi. SSE tersedia sebagai respons stream. Pesan tidak bertipe di sisi penerima.
- **Huma:** SSE bertipe lewat `sse.Register` dengan peta tipe event, yang juga masuk ke dokumen. Tidak ada WebSocket.
- **Gin:** tidak ada bawaan; pakai gorilla/websocket atau coder/websocket sendiri.
- **Fiber:** `contrib/websocket` (fasthttp/websocket), dengan pesan `[]byte`. SSE ditulis lewat `SendStreamWriter`.

## 7. Job latar belakang dan cron

### bites (dites, `readable/jobs`)

```go
confirm := q.Kind("send-confirmation", func(ctx context.Context, job pgjobs.Job[Confirmation]) error {
	return mail.Send(ctx, job.ID.String(), job.Args.Email, "Your order is confirmed")
}, pgjobs.KindOptions{MaxAttempts: 5})
report.Cron("CRON_TZ=Asia/Jakarta 0 2 * * *", Report{}) // zona wajib; zona tak dikenal ditolak

err := pg.Tx(ctx, h.db, pg.TxOptions{}, func(tx pg.DB) (err error) {
	if o, err = ordersTable.Insert(ctx, tx, order); err != nil {
		return err
	}
	_, err = h.jobs.Confirm.Enqueue(ctx, tx, Confirmation{OrderID: o.ID, Email: o.Email})
	return err
})
```

Job masuk antrean dalam transaksi yang sama dengan datanya, jadi tidak ada job untuk order yang gagal disimpan. Argumen job bertipe. Lease dan retry punya spec TLA+.

### Yang lain

- **Laravel for Go [compiled]:** job adalah struct dengan `Handle(ctx) error`, didaftarkan di `jobs.All`. `queue.Dispatch(ctx, SendReceipt{NoteID: note.ID})` di dalam `db.Transaction` menunggu commit terluar dan dibuang kalau rollback; event dan broadcast juga begitu. Jadwal: `s.Job(SendReceipt{}).WeeklyOn(time.Monday, "08:00")`, dengan pencegahan overlap dan satu runner. Driver database, Redis dan SQS, plus chain, batch dan workflow yang durable. `make:job` menulis kerangkanya. Lebih lengkap dari bites, dan lebih mudah: transaksi dibawa context, bukan dioper. bites lebih eksplisit, dan lease-nya punya spec TLA+.
- **Huma, Gin, Fiber:** tidak ada. Biasanya dipasang River, Asynq atau robfig/cron secara terpisah.

## 8. Testing

### bites

```go
c := bitetest.New(t, newApp(db, bites.NewSecret(key))).WithHeader("X-API-Key", key)
c.Post("/notes", map[string]string{"title": ""}).ExpectInvalid("body.title")
r := c.Post("/notes", map[string]string{"title": "milk"}).Expect(201)
r.ExpectHeader("Location", "/notes/1")
c.Get("/notes/999").Expect(404)
```

Jalan di koneksi in-memory, lewat jalur engine yang sama dengan produksi. `bitetest.New` menjalankan `app.Check()`, jadi test pertama apa pun sudah menangkap semua kesalahan registrasi. Tersedia juga `pgtest.Open`, yang membuat skema baru per test lalu membuangnya, dan `bitetest.Clock` untuk waktu.

### Yang lain

- **Laravel for Go [docs; test CRUD-nya compiled]:** `client := tests.New(t)`, `client.ActingAs(&user).Get("/dashboard").AssertOK()`, `client.Post(...).AssertInvalid("email", "password").AssertValid("name")`, factory (`client.Create(factories.User)`), database per test, dan fake untuk queue, mail, notifikasi, event, broadcast, storage, proses, HTTP client dan jam. Setiap test membangun app-nya sendiri, jadi `t.Parallel()` aman. Masih yang paling kaya.
- **Huma:** `humatest.New(t)` lalu `api.Post("/notes", map[string]any{...})`, yang mengembalikan `*httptest.ResponseRecorder`. Assertion-nya ditulis sendiri.
- **Gin:** `httptest.NewRecorder()` plus `r.ServeHTTP(w, req)`, dan assertion manual.
- **Fiber:** `app.Test(req)`, yang mengembalikan `*http.Response`, dan assertion manual.

bites jauh di depan Gin, Fiber dan Huma. Dibanding Laravel for Go, bentuk assertion-nya sekarang setara (`Expect(201)`, `ExpectInvalid("body.title")` lawan `AssertCreated()`, `AssertInvalid("title")`). Yang belum ada di bites: factory, fake untuk HTTP keluar dan event, dan `ActingAs` tanpa melewati route login.

## 9. OpenAPI

| Framework | Sumber dokumen | Bisa berbeda dari kode? |
|---|---|---|
| bites | tipe Input dan output, doc comment Go sebagai deskripsi, policy sebagai skema keamanan, `ErrorStatus` sebagai jawaban error | tidak: satu sumber. Doc comment yang usang dicek |
| Huma | tipe, plus tag `doc:`, `example:`; OpenAPI 3.1 dan 3.0, UI dokumentasi bawaan | sebagian: `Operation.Security` terpisah dari middleware auth |
| Laravel for Go | tidak ada: repo-nya tidak punya dukungan OpenAPI | tidak ada dokumen |
| Gin, Fiber | swag (komentar `// @Param id path int true`) | ya: komentar bisa basi tanpa error |

bites dan Huma setara di kualitas dokumen. Huma lebih matang di ekosistem: Restish, autopatch, UI bawaan.

## 10. Keamanan konkuren: data request yang dibawa ke goroutine

| Framework | Hasil [probe] |
|---|---|
| bites | aman: tidak ada objek pool yang sampai ke kode user (ADR 0008) |
| Huma | aman (di atas net/http) |
| Laravel for Go | di atas net/http dan `context.Context`; tidak diprobe |
| Gin | goroutine dari request "first" membaca `Param = "third"`; harus `c.Copy()` |
| Fiber v3 | string yang disimpan berubah menjadi milik request berikutnya kecuali `Immutable`; slice body tetap berubah walaupun `Immutable` |

## 11. Performa dan memori

Yang **terukur** di repo ini, pada `POST /users/{id}` bertipe di mesin yang sama ([`milestone1.md`](../../../bench/result/milestone1.md)). Pengukuran itu dilakukan sebelum overhaul; [`readable-after/`](../readable-after/report.md) menunjukkan angka bites tidak naik sesudahnya.

| | bites | Huma | net/http |
|---|---|---|---|
| Alokasi per request | 2 | 46 | 35 |
| Memori per koneksi idle (heap + stack) | ~3,1 KB | ~18 KB | |
| Throughput relatif | 1,7 sampai 2,4 kali Huma dan net/http | | |
| Ukuran binary (stripped) | 4,05 MB | 7,80 MB | 6,74 MB |

Fiber (fasthttp) dikenal cepat, mungkin di kelas yang sama dengan bites. Gin dan Laravel for Go ada di atas net/http, jadi kemungkinan di kelas net/http atau di bawahnya, karena Laravel for Go melakukan lebih banyak per request (session, context, middleware default). **Ketiganya klaim, belum diukur di sini**, dan dokumentasi Laravel for Go tidak membuat klaim performa (repo-nya punya dua micro benchmark). Kalau ini penting untuk keputusan, jalankan bites, Fiber dan Gin dengan metode di `CLAUDE.md` (core terpisah, interleave, 3 putaran).

## 12. Ekosistem, kematangan, kurva belajar

| | bites | Huma | Laravel for Go | Gin | Fiber |
|---|---|---|---|---|---|
| Status | belum di-tag, satu pengembang | v2 stabil | beta v0.1.x, organisasi Laravel, sekitar 118 ribu baris Go dan 77 ribu baris test | v1, paling banyak dipakai di Go | v3 |
| Database | Postgres (`pg`, migrasi SQL, `pg.Check` saat start) | bebas | ORM generik (`model.Query[T]`) dengan relasi, query builder, schema builder, migrasi Go; Postgres, MySQL, SQLite | bebas (GORM umum) | bebas |
| Mail, HTML, notifikasi | tidak ada (HTML dan mail adalah non-goal) | tidak | lengkap, plus Inertia (React/Vue/Svelte), template engine sendiri, search, workflow | template HTML | template HTML |
| Generator | `bites new` | tidak | `laravel new`, `make:command`, `make:job`, `make:migration` | tidak | tidak |
| Contoh dan jawaban di internet | hampir tidak ada | sedang | sedikit untuk versi Go, tapi konsepnya dari Laravel PHP yang sangat dikenal | sangat banyak | banyak |
| Kurva belajar (dev Go) | kecil setelah paham Input dan Router | kecil | kosakata sebesar framework (`web`, `model`, `db`, `queue`, `cache`, `task`, `workflow`); dangkal untuk orang Laravel PHP | paling kecil | kecil |

## 13. Ramah agent AI

Inilah prinsip pertama bites, dan bukti terbaiknya studi blind [`readable-study/`](../readable-study/report.md):
- Agent Sonnet yang baru, hanya berbekal `go doc` dan compiler, menulis enam program dalam 731 baris. Studi pertama dengan API lama: 1.003 baris.
- Ada satu compile error karena nama tebakan, dan satu refusal yang tidak menyebut cara memperbaikinya (sudah diperbaiki).
- Studi serupa belum dijalankan untuk Huma, Laravel for Go, Gin atau Fiber, jadi perbandingan di bawah adalah penalaran, bukan pengukuran.

Kenapa bites seharusnya lebih mudah untuk agent:
- **Kesalahan agent muncul sebagai output, bukan perilaku diam.** Agent di Gin yang lupa `binding`, lupa `return` atau lupa middleware auth mendapat kode yang jalan dan salah. Di bites ia mendapat compile error atau pesan `app.Check()` yang menyebut baris dan cara memperbaikinya.
- **Satu cara untuk satu hal.** Gin punya `Bind`, `ShouldBind`, `ShouldBindJSON`, `ShouldBindBodyWith` dan `MustBindWith`. Fiber punya sepuluh bentuk handler. Agent harus memilih, dan bisa salah pilih.
- **Laravel for Go dan Huma** ada di tengah:
  - Laravel for Go membawa `AGENTS.md`, `CLAUDE.md`, tujuh skill dan dokumentasi yang tertanam sesuai versi, dan namanya mengikuti Laravel PHP yang sangat dikenal model. Tapi satu signature handler berarti compiler tidak menangkap kesalahan input, dan kesalahan baru terlihat saat request.
  - Huma punya bentuk yang mirip bites, tapi tag yang hilang tidak ditolak.

## Kesimpulan untuk bites

**Yang sudah lebih baik dari semuanya:**
- penolakan saat compile dan `app.Check()`;
- default-deny;
- jawaban error;
- satu struct untuk semuanya;
- WebSocket bertipe;
- job dalam transaksi;
- alokasi dan memori.

**Yang layak diambil:**
1. **Dari Laravel for Go, untuk test:** `ActingAs` di `bitetest` (masuk sebagai user tanpa lewat route login), factory atau fixture bertipe, dan fake untuk HTTP client keluar. Assertion-nya sudah setara; ini selisih terbesar yang tersisa.
2. **Dari Laravel for Go, untuk kelengkapan auth:** reset password, verifikasi email dan remember-me di `modules/auth`, karena Laravel for Go sudah punya semuanya. Cek urutannya di roadmap.
3. **Dari Huma, untuk validasi:** kosakata yang lebih kaya (`format=email/uuid/uri`, `enum`, `multipleOf`, `dependentRequired`) dan UI dokumen bawaan. Cek mana yang sudah ada di `validate` sebelum menambah.
4. **Dari Huma, untuk ekosistem:** generator klien dari OpenAPI. bites sudah membuat klien TypeScript; klien Go mungkin layak.
5. **Untuk bukti:** studi blind yang sama (enam tugas di [`readable-study/TASKS.md`](../readable-study/TASKS.md)) dijalankan dengan Huma, Gin dan Fiber. Hanya itu yang bisa mengubah bagian 13 dari penalaran menjadi angka. Begitu juga benchmark Fiber dan Gin dengan metode repo ini untuk bagian 11.

**Yang sebaiknya tidak ditiru:**
- `route.Resource` dan `model.FromRoute` Laravel for Go adalah konvensi tersembunyi (nama parameter tunggal, kolom dari tag `json`). Keringkasannya dibeli dengan kesalahan yang baru muncul saat request, dan prinsip 2 menolak itu.
- Banyak cara binding ala Gin dan Fiber bertentangan dengan prinsip 1 (satu cara untuk satu hal).
