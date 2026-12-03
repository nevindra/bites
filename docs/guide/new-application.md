# A new application

**Start an application with `bites new`, and see how it is laid out: where the settings, the routes, the statements, the migrations and the tests go, what `-auth` adds, and the files an agent reads first.**

**Reference:** [`bites new`](../reference/tools.md#bites-new) · **Design:** [New applications](../design/new-application.md)

`bites new` writes the skeleton every application starts from, as code the application owns ([ADR 0103](../adr/0103-bites-new-writes-an-application-that-builds-tests-and-tells-an-agent-its-rules.md)). What it writes builds, passes `go vet` and its own tests, and is `gofmt`-clean: the repository's test generates it and runs all of that against Postgres.

## Making one

**Install the command at the version of bites you want, and give it the module path:**

```sh
go install github.com/nevindra/bites/cmd/bites@latest
bites new example.com/notes          # or: bites new -auth example.com/notes
cd notes
go mod tidy
docker compose up -d
TEST_DATABASE_URL=postgres://postgres:postgres@localhost:5432/postgres go test ./...
APP_DATABASE_URL=postgres://postgres:postgres@localhost:5432/notes go run .
```

The files go into a directory named after the last element of the path, or the one given after it (`bites new example.com/notes ./api`); a directory that exists and is not empty is refused. The command writes files and runs nothing: it prints what it wrote and the commands above. Its `go.mod` requires bites at the version the command was built from, and `go mod tidy` adds each module it imports at its latest. `-local <checkout>` requires bites from a checkout instead, through `replace` lines, which is how you try a change to the framework in a new application.

## What it writes

```text
notes/
  go.mod
  main.go                 Settings, the pool, the migrations, pg.Check, the Services, app.Run
  app.go                  Deps and newApp: the middleware and every route with its policy
  notes.go                the example resource: row type, declared statements, Inputs, handlers
  notes_test.go
  main_test.go            TestMain (a fresh test database), testDB, TestTheAppRegisters, pgtest.Check
  migrations/
    0001_create_notes.sql
  AGENTS.md               the commands, the layout and the rules a change keeps
  CLAUDE.md               one line: read AGENTS.md
  .agents/skills/         add-a-resource, add-a-migration, write-a-test
  Dockerfile              a static binary on distroless, as nonroot
  compose.yaml            Postgres 18 for development
  .github/workflows/ci.yml  gofmt, go vet, go test -race with Postgres, govulncheck
  README.md  .gitignore  .dockerignore
```

With `-auth` it also writes `auth.go`, `auth_test.go` and `migrations/0001_create_users.sql`, and the notes migration becomes `0002`.

**It is one package `main`, one file a resource.** Every route and its policy are in `newApp`, so the API is read in one function, and every statement of a resource sits at the top of its file. A resource that outgrows its file moves to `internal/<name>/` as a package with the same parts: its row type, its statements, a struct holding a `pg.DB`, its handlers, and a function that registers its routes on a group `newApp` gives it.

## The settings

**Every setting is a field of `Settings` in `main.go`, read by [`config.Load`](./configuration.md)** from a flag (`-listen`), the environment (`APP_LISTEN`) or its default, in that order. A missing, malformed or misspelled one stops the start with a message naming each, and `go run . -help` lists them. The database URL and the keys are `config.Secret`s, printed as `[redacted]` and settable from a file with `APP_DATABASE_URL_FILE`. `APP_TRUSTED_PROXIES` names the networks of the load balancers in front of the app: without it, every client has the balancer's address, and the limits by address limit them all together ([Deploying](./deploying.md#behind-a-load-balancer)).

`main` opens the pool, runs the migrations of the app and of the modules it uses with `pgmigrate.Run`, prepares every declared statement with `pg.Check`, and serves until SIGTERM, then drains for up to 25 seconds. The pool is a Service registered first, so it closes last.

## The routes

**`newApp(Deps)` builds the app; `main` and the tests both call it.** `Deps` is what the app is built from: the `pg.DB` (the pool in `main`, a transaction in a test), the logger, the clock, and with `-auth` the keys, the stores and the function that delivers a reset link. The middleware are `RequestID`, `SecurityHeaders` and a limit of 600 requests a minute per client address; the access log, `/livez` and `/readyz` are options of the app, and the body limit is 64 KiB. `/openapi.json` serves the API document and states `Public()`.

Every route states who may call it ([Policies](./policies.md)). Without `-auth` there is no user, so the notes group states `bites.Public()`, with a comment where a policy would go; with it, the group states `bites.Policy(signedIn)`.

## The database and the tests

**The tests need a Postgres server, named by `TEST_DATABASE_URL`, and make their own database on it.** `TestMain` drops and creates `<name>_test` and runs every migration into it, so each run starts as a deploy to an empty database does; each test takes a transaction from `pgtest.Begin` that is rolled back when it ends, so the tests run in parallel and keep nothing ([Using the database](./database.md#testing)). Without the variable, the tests that need Postgres skip and `TestMain` says what to set. Two tests run for the whole app: `TestTheAppRegisters` builds it with no database, so a Registration refusal fails `go test`, and `TestEveryStatementFitsTheDatabase` is `pgtest.Check`, so a misspelled column fails it with its line.

## Adding a resource

**Copy the shape of the notes, in four steps**, each done when its check passes; the skill `.agents/skills/add-a-resource` holds the same steps for an agent.

1. A migration, the next number, never an edit of one that ran ([Migrating the database](./migrations.md)).
2. A file with the row type, the types that carry the fields' rules ([Validation](./validation.md)), the statements declared at package level, the struct holding the `pg.DB`, and one Input and one handler per route ([Using the database](./database.md)). `go vet ./...` is clean.
3. A group in `newApp` with its policy, and a line per route. `TestTheAppRegisters` passes.
4. A test file with a test per behaviour. `go test ./...` passes with `TEST_DATABASE_URL` set.

## Signing in

**`bites new -auth` writes sign-up, sign-in, sign-out here and everywhere, and a password reset, in `auth.go`, as the application's code** ([ADR 0104](../adr/0104-bites-new-auth-writes-sign-in-and-a-password-reset-as-the-applications-own-code.md)):

| Route | Who | What it does |
|---|---|---|
| `POST /auth/sign-up` | anyone | makes the account and signs it in; a taken email is a 409 naming `users_email_key` |
| `POST /auth/sign-in` | anyone | checks the password; a wrong one and an email with no account are the same 401, in the same time; 5 tries a minute per account |
| `POST /auth/password-reset` | anyone | always 202; for an account, hands a signed link to `deliverReset` |
| `POST /auth/password-reset/confirm` | whoever holds the link | sets the new password and ends every session; a used or older link is a 410 |
| `GET /auth/me` | signed in | the user |
| `POST /auth/sign-out` | signed in | ends this session |
| `POST /auth/sign-out-everywhere` | signed in | ends every session of the user, and says how many |

The session is a [cookie kept in Postgres](./security.md#keeping-a-session) by `pgsession`, for 30 days from its last use, and `CSRF` admits it only from the origins in `APP_ORIGINS`. The routes for callers with no session are limited to 20 a minute per client address, and the limits are kept in Postgres by `pgratelimit`, so they hold for every instance. The keys are `APP_SESSION_KEY` and `APP_SIGN_KEY`, 64 hexadecimal characters each (`openssl rand -hex 32`).

**bites sends no mail, so the reset link is logged until you replace `deliverReset` in `main.go`.** The link opens `APP_RESET_PAGE`, your front end's page, with a [signed query](./security.md#signed-links); that page posts `{"password": "..."}` to `/auth/password-reset/confirm` with the same query. The query carries a stamp of the password hash, so the link works once, for 30 minutes, and dies with any other password change. Send the mail from a job ([Background jobs](./background-jobs.md)) rather than in the request, since a request that takes longer for an address with an account tells a watcher so.

## What it does not write

No HTML, no mail, no front end: bites is an HTTP/JSON API framework. No committed API document: add [`bitetest.Document`](./testing.md#holding-the-api-document-to-a-file) once the API has the shape you want to hold. No email confirmation, second factor or OAuth with `-auth`.
