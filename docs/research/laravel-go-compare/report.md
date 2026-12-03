# bites and Laravel for Go: the developer experience side by side

**What was asked:** compare the developer experience, the syntax and how enjoyable each framework is to build with, and say which is better and where. Read and run on 2026-12-03.

**Read:** Laravel for Go, the framework `github.com/laravel/go-framework` at commit `75a68687cebc4d996d1615b210d33f5819f1127a` (2026-12-03 00:32:19 -0800; the clone was shallow, so one commit was visible) and its application skeleton `github.com/laravel/go` at `37f23314e35af2cbd8ee928cb2bb922aaa2207ce` (2026-12-03 01:44:01 +0000). The framework's `docs/` (about 38,000 lines of Markdown, 70 pages) was read at that commit. bites at commit `c472e9c` plus the uncommitted working tree of the same day (the API redesign: part built, part only in [`target/API.md`](../api-redesign/target/API.md)).

**Run:** the Laravel probes ran against `go.laravel.com v0.1.1`, the version the skeleton's `go.mod` requires and the module proxy served, which may differ from the commit read. The bites probes ran against the working tree through a `replace` line, Go 1.27.4, Linux. Nothing here is a benchmark; a number that was not run here is written as a claim. The probe programs stayed in the session scratchpad.

**Labels.** Every bites example is **built** (in the working tree, compiled or run by the repository's tests or by a probe here) or **planned** (only in `target/API.md` and the `target/*/` programs, which carry `//go:build ignore`). Every Laravel example is **docs** (quoted from its Markdown) or **compiled** (assembled from the documented API, built and run by a probe here). Realtime (`bites/realtime`) is being reshaped as this is written, so its target shape is described from `target/API.md` and the current guide and will change.

## Verdict

Laravel for Go is the more pleasant framework to start a product in and live in for its first months, if the product is a full-stack web application (pages, forms, mail, an ORM) and the developer comes from Laravel. One `Attempt` call signs a user in, one `route.Resource` line wires seven routes, `make:migration` writes the file, the test client reads like a sentence, and the batteries (mail, notifications, search, workflows, feature flags, Inertia, a WebSocket server) sit behind one import path. bites is the better framework for an HTTP API whose correctness matters more than time to a first demo, and the one a coding agent gets right with less supervision. The handler's types are the route, the decoder, the validation, the API document and a TypeScript client. A mistake is refused when the route is registered, with the line it was registered at. A route nobody guarded does not start. Where Laravel for Go accepted an unknown member with a 201 in my probe, bites answers a 400 naming the field. The cost is a thinner shelf: no ORM, no mail, no HTML, hand-written SQL and migrations, a sign-in flow that is generated code the application owns until `modules/auth` lands, more types per field, and tests that are still raw `if r.Status != 201` where Laravel's read as assertions. Neither is mature: bites is untagged, Laravel for Go is a 0.1.x beta. For bites's own stated target (an API built and maintained largely by agents), bites. For enjoyment in the first hour and for breadth, Laravel for Go, and bites should take its test client, its generators and its one-call sign-in.

## Scorecard

| Criterion | bites | Laravel for Go | Who wins | Why |
|---|---|---|---|---|
| Syntax and line count, CRUD | `func(ctx, In) (Out, error)`; 97 lines of Go and 9 of SQL for five routes with keyset paging and a Location header (measured on `bites new` output) | `func(r *web.Request) *web.Response`; 90 lines of handlers, 11 of model, 16 of migration, 14 of routes for five routes, no paging (compiled) | Tie | Same lines; bites buys paging, Location, the API document and a typed 404, Laravel buys a migration builder and an ORM |
| Syntax, auth | About 30 lines for sign-in in generated code (decoy check, rehash, `Renew`, cookie in the answer); `modules/auth` and `sessions.Auth` planned | `auth.Attempt(r, email, password, remember)` plus `auth.RedirectIntendedRoute`, 5 lines | Laravel | One call against a screen of code the application owns |
| Syntax, tests | `srv.Do(bitetest.Request{...})`, then `if r.Status != 201`; `bitetest.JSON[T]` | `client.Post(...).AssertInvalid("email").AssertValid("name")`, `queuetest.New`, factories, `ActingAs`, `RefreshDatabase` | Laravel | Fluent assertions, fakes and factories |
| Type safety | The Input struct is the route; the output type is the answer and the document; a wrong handler signature does not compile | One handler signature, so the compiler checks nothing about input; `r.Validate[T]()` types the body at the call; columns and path parameters are strings | bites | Types carry the contract from route to client |
| When a mistake is caught | At Registration: no policy, a `{slug}` with no field, an output that cannot be JSON, an unusable field type. SQL typos at start through `pg.Check` (claim, needs Postgres, not run) | At the request: a wrong `rule.Field` pointer, a column typo, a missing session middleware are 500s on the first hit; `r.PathValue("idd")` is an empty string and a 200 | bites | A test that builds the app finds every Registration mistake; Laravel's need a request that reaches the line |
| Error messages on a mistake | Names route, field, the registration line, and what to change | Most panics also name cause and fix (probed), at request time, with a trace in debug | bites, narrowly | Both good; bites's come earlier and with the line |
| Error answers to a client | problem+json listing every mistaken field by wire location (`body.title`) and rule | `422 {"message": "... (and 1 more error)", "errors": {...}}` for JSON, a redirect back with errors for web forms | bites for APIs, Laravel for forms | Laravel's answer follows the kind of request, right for pages, wrong for a pure API |
| Magic against explicit | Section names (`Path`, `Query`, `Body`) read by reflection, every result checked at Registration | Convention: singular resource parameter, `json` tag is the column, `services.From(r)`, middleware groups by file, the request is a `context.Context` | Tie | Both reflect; bites refuses what it could not read, Laravel reads by convention and fails later |
| Security defaults | Every route denied unless it states a Policy or `Public()`; limits and timeouts on by default; unknown fields refused | A route is open until `.Middleware(auth.Authenticate{})`; the `api` group is empty by default (`routing.md`); unknown fields ignored (probed) | bites | A forgotten guard is a start-up failure, not a live route |
| Breadth of batteries | Postgres, jobs, cache and locks, storage, sessions, rate limits, idempotency, WebSocket and SSE topics, OpenAPI, TS client; no mail, HTML, ORM, search, workflows | All of that class plus ORM and relationships, schema builder, mail, notifications, SMS, Slack, search, feature flags, workflows, tasks, Inertia, social login, Reverb, factories, seeders | Laravel | Mail and HTML are decided non-goals of bites ([roadmap](../../roadmap.md)) |
| Learning curve, Laravel or PHP developer | Steeper: sections, Providers, Policies, declared SQL, no ORM | Shallow: `route:list`, `make:job`, `RefreshDatabase`, `Remember`, `Resource` | Laravel | Names transfer (claim: less than it looks, since handlers and tests are Go-shaped) |
| Learning curve, Go developer | Steep at first (the section model), then small | A framework-sized vocabulary (`web`, `model`, `db`, `queue`, `cache`, `task`, `workflow`) | bites (claim) | A Go developer reads a bites handler without a guide |
| Pleasure: flow, ceremony | A field with a rule is a type with a method; a route is a struct and a function; tight refusal loop | One line per rule, ORM and `Resource` remove plumbing | Laravel first hours, bites later | A judgement, not a measurement |
| Discoverability | `go doc`, a reference heading per exported name held by `go test`, `bites mcp`, four skills, refusals | Skeleton `AGENTS.md`, seven skills under `.agents/skills`, docs inside the module so the version matches | Tie | Both ship agent files |
| Maturity and docs | Pre-1.0, untagged, 49 commits since 2026-11-05, 113 ADRs, one author | `v0.1.1` beta, Laravel organisation behind it, 70 doc pages; 118k lines of source Go and 77.5k of tests | Laravel on reach, bites on rigour | bites's README claims fuzzing, TLA+ specs and a test per refusal (read, not rerun) |
| Performance | Own HTTP/1.1 engine: 894k GET req/s, 2 allocations per typed POST, 894 B per idle connection, from `bench/result` (claim, not rerun) | On `net/http`; its docs make no performance claim; two micro benchmarks in the repo | bites, on evidence | Absence of Laravel numbers is a gap in evidence, not a measurement |
| Dependencies | Core is stdlib only; drivers live in modules with their own `go.mod` | One module requiring pgx, MySQL, go-redis, OpenTelemetry, x/crypto and more | bites on cost, Laravel on convenience | One `go get` against many |

## The same tasks side by side

### 1. A typed CRUD resource with path, query and body input

**Laravel for Go (compiled, run in a probe on `v0.1.1` with SQLite)**, assembled from `handlers.md`, `models.md`, `requests.md`, `validation.md`:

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
// Update: FromRoute, Validate, model.Update(r, &note, db.Values{"title": form.Title, "body": form.Body})

route.Resource("notes", routing.Resource{
	Index: notes.Index, Store: notes.Store, Show: notes.Show, Update: notes.Update, Destroy: notes.Destroy,
})
```

Run: an empty title gave `422 {"message":"The title field is required.","errors":{"title":["The title field is required."]}}`. A body with a member the form does not have (`"bogus": 1`) was **accepted, 201**. `GET /api/notes/abc` and `/api/notes/99` were both `404 {"message":"db: no row in notes matched the query"}` (with `APP_DEBUG=true` as `tests.New` sets it; production not checked). There is no API document: the repository has no OpenAPI support.

**bites (built)**, from `bites new` (measured: 97 lines in `notes.go`, 9 of SQL, about 8 of routes in `newApp`):

```go
type Title string
func (Title) Length() (min, max int) { return 1, 200 }

var (
	notesTable = pg.NewTable[Note]("notes")
	findNote   = pg.NewQuery[Note](`SELECT id, title, body, created_at, updated_at FROM notes WHERE id = $1`)
	allNotes   = pg.NewFeed[Note](`SELECT id, title, body, created_at, updated_at FROM notes`, pg.Desc("id"))
)

type CreateNote struct{ Body NoteBody }

func (h *Notes) Create(ctx context.Context, in CreateNote) (bites.Created[Note], error) {
	n, err := notesTable.Insert(ctx, h.db, Note{Title: string(in.Body.Title), Body: string(in.Body.Body)})
	if err != nil {
		return bites.Created[Note]{}, err
	}
	return bites.CreatedAt(h.show, n, func(in *GetNote) { in.Path.ID = n.ID }), nil
}

type GetNote struct{ Path struct{ ID int64 } }
func (h *Notes) Get(ctx context.Context, in GetNote) (Note, error) { return findNote.One(ctx, h.db, in.Path.ID) }

n := app.Group("/notes", bites.Public())
n.Post("", notes.Create)
notes.show = n.Get("/{id}", notes.Get)
```

Run (a `Title` of 1 to 5 characters): too long gave `400 ... {"location":"body.title","message":"must be between 1 and 5 characters","rule":"length","min":1,"max":5}`; `"votes":"abc"` gave `body.votes: expected an integer`; an unknown member gave `body.extra: unknown field`; `GET /x/abc` gave `path.id: expected an integer`.

**Planned (T21):** `notesTable.Delete(ctx, db, key)` returns `pg.ErrNotFound` (404), so delete is one line (`target/crud/notes.go`).

**Honest reading.** Line counts are equal. bites's `Title` is a type plus a method for one rule where Laravel's rule is one line beside the others; for six fields with rules that is six types against six lines, and Laravel reads better. bites's type is reusable across the Input, the output and the document. `rule.Field(&f.Title, ...)` is a compile-checked reference (rename the field and it stops building), a good property.

### 2. Auth: sign in, a session, a protected route

**Laravel for Go (docs, `authentication.md`):**

```go
if err := auth.Attempt(r, form.Email, form.Password, form.Remember); err != nil {
	return web.Fail(err)
}
return auth.RedirectIntendedRoute("dashboard")

route.Middleware(auth.Authenticate{}).Group(func(route *routing.Router) {
	route.Get("/dashboard", dashboard.Show).Name("dashboard")
})
```

`Attempt` finds the user, checks the password, rotates the session id and stores the user; a wrong password is a validation error on `email`; it rehashes on new bcrypt rounds. Throttling, remember-me, log out other devices, password change and email verification have a section each. The guard is opt-in.

**bites (built, generated by `bites new -auth`, `auth.go.tmpl`):**

```go
func (a *Auth) SignIn(ctx context.Context, in SignIn) (bites.OK[User], error) {
	email := in.Body.Email.normal()
	if err := a.perAccount.Allow(ctx, "sign-in:"+email); err != nil { return bites.OK[User]{}, err }
	acct, err := accountByEmail.One(ctx, a.db, email)
	if err != nil && !errors.Is(err, pg.ErrNotFound) { return bites.OK[User]{}, err }
	res, err := a.passwords.Check(ctx, string(in.Body.Password), acct.PasswordHash) // "" hash: decoy, never OK
	if err != nil { return bites.OK[User]{}, err }
	if !res.OK { return bites.OK[User]{}, errSignIn }
	if res.NewHash != "" { /* store it; a failure is logged and sign-in goes on */ }
	cookie, err := in.Session.Renew(ctx, Login{UserID: acct.ID})
	if err != nil { return bites.OK[User]{}, err }
	return bites.OK[User]{Body: acct.User(), Cookies: []bites.SetCookie{cookie}}, nil
}
account := app.Group("/auth", bites.Policy(signedIn))
```

The handler is about 30 lines; the whole flow is 435 lines of generated code the application owns, and a security fix never reaches an app that already has it (the reason `modules/auth` is planned).

**bites (planned, T7, T9, T10):** `sessions.Auth(fn)` registers the session and `User` Providers with the session's own cookie, so `Renew` and `Clear` set the cookie whatever the output type; `bites.Requires[User]()` as a Policy; `Hasher.Check` returns `Result{OK, NewHash}`. `modules/auth` takes the flow into a module.

**Honest reading.** Laravel wins this clearly today. bites's version is safer by design (decoy check, one answer for both failures, per-account limiter, new session id) and states each choice, but it is a screen to read. In bites a route with no policy cannot ship; in Laravel the guard is the developer's to remember.

### 3. A database query and a migration

**Laravel for Go (docs; migration compiled and run):**

```go
posts, err := model.Query[models.Post]().WhereGt("votes", 100).WhereNotNull("published_at").Latest("published_at").Get(r)

func createNotesTable(ctx context.Context) error {
	return schema.Create(ctx, "notes", func(table *schema.Blueprint) {
		table.ID()
		table.String("title")
		table.Text("body")
		table.Timestamps()
	})
}
```

Listed in `migrations.All`; `laravel make:migration create_notes_table` writes it and guesses the table. A column typo (`WhereEq("titel", "x")`) was a request-time panic listing the columns (`model: Post has no column "titel": its columns are id, title`), answered 500. One builder runs on PostgreSQL, MySQL, MariaDB and SQLite; migrations are forward-only and can be squashed.

**bites (built; SQL checked at start through `pg.Check`, not run here):**

```go
findNote = pg.NewQuery[Note](`SELECT id, title, body, created_at, updated_at FROM notes WHERE id = $1`)
```
```sql
-- migrations/0001_create_notes.sql
CREATE TABLE notes (
	id bigserial PRIMARY KEY, title text NOT NULL, body text NOT NULL,
	created_at timestamptz NOT NULL DEFAULT now(), updated_at timestamptz NOT NULL DEFAULT now()
);
```

Numbered SQL files embedded in the binary, applied once for all instances, refused when an applied file changes. No generator, no schema builder: a new migration is a new file whose number you pick.

**Honest reading.** Laravel's builder is nicer to type and portable; its queries are strings that fail at the request, with a good message. bites's SQL is what runs and is checked before serving, for Postgres only. A conditional filter in bites is another declared statement. Mostly a preference; bites's check-before-serving is the one hard advantage.

### 4. A background job after a write, and a cron schedule

**Laravel for Go (compiled):**

```go
type SendReceipt struct{ NoteID int64 }
func (j SendReceipt) Handle(ctx context.Context) error { return nil }

err := db.Transaction(r, func(ctx context.Context) error {
	if err := model.Create(ctx, &note); err != nil { return err }
	_, err := queue.Dispatch(ctx, SendReceipt{NoteID: note.ID})
	return err
})

func Schedule(ctx context.Context, s *schedule.Schedule) {
	s.Job(SendReceipt{}).WeeklyOn(time.Monday, "08:00")
}
```

Dispatch with the transaction's `ctx` waits for the outermost commit and drops the job on rollback; events and broadcasts do the same. Schedules have fluent frequencies, overlap prevention, one-runner and sub-minute tasks.

**bites (built; `pg.Tx` and `Enqueue(ctx, tx, args)` are built names, form from `target/jobs/orders.go`):**

```go
err := pg.Tx(ctx, h.db, pg.TxOptions{}, func(tx pg.DB) (err error) {
	if o, err = ordersTable.Insert(ctx, tx, Order{...}); err != nil { return err }
	_, err = h.jobs.Confirm.Enqueue(ctx, tx, Confirmation{OrderID: o.ID, Email: string(o.Email)})
	return err
})
confirm := q.Kind("send-confirmation", func(ctx context.Context, job pgjobs.Job[Confirmation]) error {
	return mail.Send(ctx, job.ID.String(), job.Args.Email, "Your order is confirmed")
}, pgjobs.KindOptions{MaxAttempts: 5})
report.Cron("CRON_TZ=Asia/Jakarta 0 2 * * *", Report{})
```

**Honest reading.** bites puts the job row in the same transaction, passed explicitly; Laravel carries the transaction in the context and delays the push. Laravel's is easier and also covers events and broadcasts; bites's is explicit and exact, but a non-row side effect (a broadcast, a cache `Forget`) has no after-commit hook. Laravel's `Handle` method plus `make:job` beats hand-registering a Kind, and `WeeklyOn(time.Monday, "08:00")` reads better than a cron string with a zone. bites's cron across instances is held by a TLA+ spec (README claim).

### 5. Caching with a lock

**Laravel for Go (compiled):**

```go
lock := cache.Lock(r, "reports", 10*time.Second)
acquired, err := lock.Run(r, func(ctx context.Context) error { return nil })
if err != nil { return web.Fail(err) }
if !acquired { return web.Text("busy") }

titles, err := cache.Remember(r, "posts:titles", time.Hour, func(ctx context.Context) ([]string, error) {
	return db.Table("notes").Pluck[string](ctx, "title")
})
```

`Run` releases on return or panic; `BlockRun` waits and returns a `*cache.LockTimeoutError` (423); `cache.Flexible` serves stale while refreshing.

**bites (built, `docs/guide/caching.md`):**

```go
report, err := c.Remember(ctx, "report:daily", time.Hour, buildReport, cache.Exclusive(30*time.Second))
// errors.Is(err, cache.ErrLocked): another instance was still building it after 30s

l, err := c.Lock(ctx, "nightly-report", 10*time.Minute, 0) // 0: try once
if errors.Is(err, cache.ErrLocked) { return nil }
defer l.Release(context.WithoutCancel(ctx))
```

**Honest reading.** Close. Laravel's `Run` removes the `defer Release` and the `context.WithoutCancel` an agent can forget. bites makes the lease explicit (the ttl is a lease, `Release` returns `ErrLockLost`, `Extend` exists) and `Exclusive` makes a Remember compute once across instances. bites's cache and lock are held to a TLA+ spec.

### 6. Real-time broadcast to subscribers

**Laravel for Go (compiled):**

```go
type NoteShipped struct{ ID int64 `json:"id"` }
func (e NoteShipped) BroadcastOn() []broadcast.Channel {
	return []broadcast.Channel{broadcast.Private(fmt.Sprintf("notes.%d", e.ID))}
}
err := event.Dispatch(r, NoteShipped{ID: 1}) // broadcast, then listeners
channel.Private("orders.{order}", order)     // routes/channels.go authorizes the subscription
```

The browser uses Laravel Echo over the Pusher protocol; Reverb is a local WebSocket server for development and the docs point to managed Reverb on Laravel Cloud for production. Broadcasts are queued, wait for a transaction's commit, and a failed broadcast does not stop listeners. Server to browser; a client that is not Echo or Pusher-compatible needs the protocol.

**bites (built today, `bites/realtime`, `docs/guide/websockets.md`):**

```go
func (c *Chat) Join(ctx context.Context, in JoinChat, s *bites.Socket[Line]) (bites.Inbox[Line, Said], error) {
	if err := c.rooms.Subscribe("lobby", s); err != nil { return bites.Inbox[Line, Said]{}, err }
	return bites.Inbox[Line, Said]{
		OnMessage: func(ctx context.Context, s *bites.Socket[Line], m Said) error {
			return c.rooms.Publish("lobby", Line{From: in.User.Name, Text: m.Text})
		},
	}, nil
}
app.WebSocket("/chat", chat.Join)
```

**bites (planned, T11, T12, `target/realtime/chat.go`; being reshaped):** `return c.rooms.Events(string(in.Path.Room))` answers an SSE stream from a topic (about 20 lines fewer than today's `Watch`); brokers become `app.Add` components with `/readyz` following their connection; `GapNotice` states what a room hears when a broker may have dropped messages.

**Honest reading.** Laravel is one method away from "tell the browsers" and has the client library. bites's topic is typed end to end, bidirectional, bounded and works across instances (Postgres `LISTEN`/`NOTIFY`, NATS), but a developer wires a socket route, an Inbox and a Topics value. Laravel's production story is a cloud product; bites's is the app.

### 7. A file upload

**Laravel for Go (compiled):**

```go
type UpdateAvatar struct{ Avatar *web.Upload `json:"avatar"` }
func (f *UpdateAvatar) Rules() validation.Rules {
	return validation.For(f, rule.Field(&f.Avatar, rule.Required, rule.Image, rule.Max(2048)))
}
form, err := r.Validate[UpdateAvatar]()
path, err := form.Avatar.Store(r, storage.Use("public"), "avatars") // random name, right extension
```

**bites (built `Form` section; the storage call is from planned `target/upload/files.go`):**

```go
type Image struct{ bites.FormFile }
func (Image) Accept() []string { return []string{"image/png", "image/jpeg", "image/webp"} }
func (Image) MaxSize() int64   { return 5 << 20 }

type UploadFile struct{ Form struct { Title Title; File Image } }

func (f *Files) Upload(ctx context.Context, in UploadFile) (bites.Created[Meta], error) {
	file := in.Form.File
	r, err := file.Open()
	if err != nil { return bites.Created[Meta]{}, err }
	defer r.Close()
	key := bites.NewID(ctx).String()
	obj, err := f.store.Put(ctx, key, r, storage.PutOptions{Size: file.Size, ContentType: file.Sniffed})
	/* meta from obj, CreatedAt(f.show, ...) */
}
```

**Honest reading.** Laravel's is shorter and `Store` names the file. bites's decisions are visible: media types checked against the content, the size cap on the type (planned T13 derives `MaxBody` from it; today the route states one), the content type kept, signed links through `signer.SignURL` (planned T14). `Upload` and `BodyReader` stream without buffering.

### 8. A test of an endpoint

**Laravel for Go (docs; the CRUD test compiled and run, using `AssertCreated()` and `AssertOK().AssertJSON(...)`):**

```go
client := tests.New(t)
user := client.Create(factories.User)
client.ActingAs(&user).Get("/dashboard").AssertOK()

client.Post("/sign-up", url.Values{"name": {"Taylor"}, "email": {"not-an-email"}}).
	AssertInvalid("email", "password").AssertValid("name").AssertInvalidMessage("email", "valid email")

queued := queuetest.New(client)
client.Post("/podcasts", ...).AssertRedirect("/podcasts")
queued.AssertPushed[jobs.ProcessPodcast]()
```

`tests.New` builds the whole app with in-memory sessions, cache and queue and a database per test (`RefreshDatabase`); each test builds its own app so `t.Parallel()` is safe. Fakes exist for queue, mail, notifications, events, broadcasts, storage, processes and the clock.

**bites (built, `notes_test.go.tmpl`):**

```go
do := startNotes(t)
r := do("POST", "/notes", NoteBody{Title: "milk", Body: "buy two"})
if r.Status != 201 { t.Fatalf("create: %d %s", r.Status, r.Text()) }
created := bitetest.JSON[Note](t, r)
if r := do("POST", "/notes", NoteBody{Title: ""}); r.Status != 400 || !strings.Contains(r.Text(), `"body.title"`) {
	t.Fatalf("%d %s", r.Status, r.Text())
}
```

`bitetest.Start(t, newApp(deps))` runs the same engine path in memory with a client that keeps cookies, follows redirects and acts as a signed-in user; `bitetest.Clock` moves time; `pgjobstest.Enqueued` and `RunDue` read and run jobs.

**Honest reading.** Laravel wins on writing: chained assertions say what failed and fakes plus factories remove setup. bites's tests are plain Go and exercise the real engine, but each check is written out, and a "400 naming the field" test is a `strings.Contains` on JSON. This is the largest cheap win available to bites.

### 9. Starting a new project with the CLI

**Laravel for Go (docs `installation.md`; skeleton built here):**

```sh
curl -fsSL https://laravel.com/install.sh | sh
laravel new example-app
```

It writes `.env`, generates `APP_KEY`, installs frontend dependencies (Node required) and compiles. The skeleton is 394 lines of non-test Go (bootstrap, routes, a welcome handler, three migrations) plus a React/TypeScript/Tailwind Inertia front end, 61 files; it ships `AGENTS.md`, `CLAUDE.md` and seven skills. `go build ./...` passed first time. `make:` offers only `command`, `job` and `migration` (no handler, model or resource); `route:list`, `migrate`, `queue:work`, `schedule:work` and others exist.

**bites (built):**

```sh
go install github.com/nevindra/bites/cmd/bites@latest
bites new -auth example.com/notes
cd notes && go mod tidy && docker compose up -d
```

Run here with `-local` (not tagged yet): 26 files for the plain variant (872 lines of non-test Go, 458 of tests), 30 for `-auth` (1,545 and 1,088), plus Dockerfile, compose, CI, `AGENTS.md`, `CLAUDE.md`, `.mcp.json`, four skills. The binary takes roles (`serve`, `web`, `work`) and commands (`check`, `openapi`, `schema`); `bites ts` writes the TS client; `bites mcp` serves routes, schema, readiness and docs to an agent.

**Honest reading.** Laravel's start needs Node and ends in a full-stack page; bites's ends in a tested, containerised API with CI and a production check. Neither has a one-command generator for the next resource (bites has an `add-a-resource` skill). bites's generated code is a lot to own, which is why modules are planned.

## What a mistake looks like

| Mistake | bites | Laravel for Go |
|---|---|---|
| No policy or guard | Registration panic: `GET /x/{id}: the route states no policy: add bites.Policy(fn) to say who may call it, or bites.Public() if anyone may; a group or the app can state it for all its routes (g.Policy(fn), app.Public())` plus `registered at main_test.go:38` | None; the route is open, the `api` group has no middleware by default |
| Pattern with no field | `GET /x/{slug}: the pattern has {slug}, but Get.Path has no field for it` | `r.PathValue("idd")` for `{id}`: a 200 with an empty string |
| Field with no pattern | `GET /x: Get.Path.ID has no {id} in the pattern` | Not applicable |
| Output that cannot be JSON | Registration: `the output type cannot be written as JSON: chan int: a field of kind chan cannot be encoded` | Not checked ahead |
| A struct as a query value | Registration: `...Query.N: main.Mistyped is a struct; text holds one scalar, give it an UnmarshalText method or use a type of its own` | Validation panics at request time |
| Wrong handler signature | Compile error: `type func(x int) of func(x int) {} does not match func(context.Context, In) (Out, error) (cannot infer In and Out)` | Compiles: one signature |
| Rule on a non-field | Not applicable | 500 on first request: `validation: field pointer of type *string does not point to a field of routes.Bad (pass pointers to fields of the struct given to validation.For)` |
| Column typo | Stops at start through `pg.Check` (claim, not run) | 500 on first request: `model: Post has no column "titel": its columns are id, title` |
| Session read with no middleware | Registration refusal for a `Session` section with no Provider (not probed) | 500: `web: GET /api/nosession has no session: add the StartSession middleware to its route` |
| Client sends `votes: "abc"` | 400 `body.votes: expected an integer` | 422 `The votes field must be an integer.` |
| Client sends an unknown member | 400 `body.extra: unknown field` | Accepted, 201 |

Every Laravel panic I triggered named the cause and the fix. What it lacks is the moment: all of them wait for a request that reaches the line.

## What bites should take from Laravel for Go

Ranked by value for the principles in `CLAUDE.md` (1 agent first, 2 safe, 3 breadth, 4 fast).

1. **A fluent test client and fakes for bitetest.** `srv.Post("/notes", body).AssertStatus(201).AssertProblem("body.title")`, `AssertLocation`, a one-call acting-as, and `pgjobstest` assertions of the same shape. Serves 1 and 3. Conflicts with 1's "one way to do a thing" only if the raw `Do` stops being the primitive; keep it as the primitive and layer assertions on its `Response`. No hot-path cost. Biggest gain for least design.
2. **Generators for the next thing: `bites add resource`, `add migration`, `add job`.** `make:migration` writes a timestamped file and guesses the table; `make:job` registers the type. Serves 3 and 1 (an agent runs a command instead of copying a template and numbering migrations by hand, where a missing number panics at start). The plan already lists a migrate command (I77 to I80); take the detail that the command also edits the registration list. Conflict: generated code is owned code, so generate wiring and leave behaviour to modules.
3. **One call for sign-in as the module's public surface.** `auth.Attempt(ctx, creds)` doing the decoy check, rehash, session renewal and cookie. This is what `modules/auth` and T9 aim at; Laravel's lesson is the size of the surface a developer sees. Serves 1 and 3. Conflicts with 2 only if the call hides choices; keep the refusals and log lines that say what it did, and note T9 bends [ADR 0009](../../adr/0009-the-response-comes-only-from-the-return-value.md).
4. **After-commit work for side effects that are not rows.** `pg.Tx` plus `Enqueue(ctx, tx, ...)` already gives the stronger guarantee for jobs, but a broadcast, a cache `Forget` or a webhook of a rolled-back change has no hook. An `AfterCommit(func(ctx))` on `pg.Tx` serves 2 and costs nothing on a request with no transaction. Conflict: one more way beside the enqueue; make it the only way for non-row effects.
5. **Shorter rules inside the existing spelling.** One line per field (`rule.Field(&f.Title, rule.Required, rule.Max(255))`) against a type and a method per field. A second spelling is refused by principle 1 without an ADR, so reopen [ADR 0021](../../adr/0021-validation-is-a-method-and-a-few-constraint-types.md) with the line counts above as evidence. A helper type such as a bounded string (Go has no value type parameters, so it would need generated or hand-made types per bound) is a proposal, not a change.
6. **`Resource` only if it can be typed.** `route.Resource("photos", routing.Resource{...})` gives names, the `{photo}` parameter and named routes free. In bites each route has its own `In` type, a struct of untyped fields would lose it, and it saves about five lines; it would also be a second spelling. The generator in idea 2 gets the benefit without the API.
7. **Skills per area.** The skeleton ships seven skills whose first rule is "never guess the API, read the docs of the installed version". bites has four skills plus `bites mcp`; add auth, realtime and uploads as those modules land. Serves 1, no conflict.

Not to take: the full-stack parts (Inertia, templates, redirect-back with flashed errors) are non-goals ([ADR 0078](../../adr/0078-a-page-for-a-browser-is-a-page-and-a-form-it-shows-again-is-a-submitted-body.md)); a string-column ORM, whose typos are request-time panics where declared SQL is checked first; mail, decided against on 2026-12-03 ([roadmap](../../roadmap.md)), though it is the largest battery gap and a typical application meets it in week one.

## What bites does better

- **A mistake in the types is refused at Registration, with the line.** Six of the eleven probes above are a Registration panic or a compile error in bites and a request-time 500 or silence in Laravel for Go (two more bites entries are claims or not probed).
- **The Input type is the route, the document and the client.** Laravel for Go has no OpenAPI (no match in the repository), and a handler's input is a `r.Validate[T]()` call away from its route, so the contract is not readable at registration. bites derives an OpenAPI 3.1 document and a TypeScript client from the same types.
- **Denied by default.** A route with no stated policy does not start; in Laravel for Go it is open until a guard is attached. The largest safety difference.
- **Unknown input is not silently accepted.** A 400 naming the member, against a 201 in the probe.
- **Limits, timeouts and body bounds on by default**, each logged at start with its value and source (the probe log printed `max body bytes`, `head timeout` and the rest).
- **An engine of its own with numbers behind it, and specs for rules several actors keep** (job lease, idempotency, migrations, cache lock, cron). README claims, not rerun here; Laravel for Go has no comparable claim.
- **A core with no dependencies** and modules with their own `go.mod`, against one module requiring every driver.
- **Typed answers.** `Created[T]`, `NoContent`, `CreatedAt` building a Location from the typed route; Laravel's `*web.Response` says nothing about what a handler answers.

## Where each fits

Laravel for Go for a product with pages, forms, mail and an admin, built by developers who know Laravel, with an Inertia and React front end, where speed of first delivery outweighs a machine-checked contract, or where a team wants auth, queues, mail, search and workflows decided and documented by one organisation. bites for a JSON API behind a front end of your choosing, a service other services call (the document and client are the interface), a codebase agents will extend (the refusals are the guard rails), and anywhere a forgotten guard or a silent unknown field costs something.

## Limits of this comparison

- Laravel for Go is a 0.1.x beta whose docs say APIs may break before 1.0; this is one day's snapshot.
- The probes ran on `go.laravel.com v0.1.1` from the proxy; the docs were read at the commit above; the two may differ.
- bites's `pg.Check` and performance numbers, the TLA+ specs and the fuzz targets were read, not rerun. The session-without-Provider refusal was not probed.
- Laravel's CRUD (task 1) and the extras of tasks 4 to 7 were assembled from documented API, compiled, and for the CRUD run through its test client on SQLite; real use is PostgreSQL.
- "Pleasure" is a judgement. [`../api-redesign/report.md`](../api-redesign/report.md) timed six programs on the current and target bites API; the same method on Laravel for Go would give numbers.
- A feature inventory of Laravel for Go from its docs, with what bites lacks, is [`../framework-gap/fullstack/laravel-go.md`](../framework-gap/fullstack/laravel-go.md); this report does not repeat it.
