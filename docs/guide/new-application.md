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
BITES_PG_URL=postgres://postgres:postgres@localhost:5432/postgres go test ./...
APP_DATABASE_URL=postgres://postgres:postgres@localhost:5432/notes go run .
```

The files go into a directory named after the last element of the path, or the one given after it (`bites new example.com/notes ./api`); a directory that exists and is not empty is refused. The command writes files and runs nothing: it prints what it wrote and the commands above. Its `go.mod` requires bites at the version the command was built from, and `go mod tidy` adds each module it imports at its latest. `-local <checkout>` requires bites from a checkout instead, through `replace` lines, which is how you try a change to the framework in a new application.

## What it writes

```text
notes/
  go.mod
  main.go                 Settings, the migrations, main with its signal
  cli.go                  run: a switch over the roles and the commands, and the list help prints
  check.go                the check command: app.Check, the database, and the findings of a deploy
  jobs.go                 the job queue: registerJobs lists the kinds
  commands.go             the application's own commands (one example, notes-count)
  app.go                  Deps, newDeps, roleApp and newApp: the Components, the middleware and every route with its policy
  notes.go                the example resource: row type, declared statements, Inputs, handlers
  notes_test.go
  main_test.go            testDeps (a schema of its own), TestTheAppRegisters, TestEveryStatementFitsTheDatabase
  cli_test.go             the roles and the built-in commands, run in process
  bites_descriptions_gen.go  the doc comments of the types, as the API document's descriptions (go generate)
  migrations/
    0001_create_notes.sql
  AGENTS.md               the commands, the layout and the rules a change keeps
  CLAUDE.md               one line: read AGENTS.md
  .mcp.json               registers bites mcp for MCP clients
  .agents/skills/         add-a-resource, add-a-migration, add-a-job, write-a-test
  Dockerfile              a static binary on distroless, as nonroot
  compose.yaml            Postgres 18 for development
  .github/workflows/ci.yml  gofmt, go vet, go test -race with Postgres, govulncheck
  README.md  .gitignore  .dockerignore
```

With `-auth` it also writes `auth.go`, `auth_test.go`, `tokens.go`, `tokens_test.go`, `jobs_test.go`, `migrations/0001_create_users.sql` and `migrations/0003_create_api_tokens.sql`, and the notes migration becomes `0002`.

**It is one package `main`, one file a resource.** Every route and its policy are in `newApp`, so the API is read in one function, and every statement of a resource sits at the top of its file. A resource that outgrows its file moves to `internal/<name>/` as a package with the same parts: its row type, its statements, a struct holding a `pg.DB`, its handlers, and a function that registers its routes on a group `newApp` gives it.

## The settings

**Every setting is a field of `Settings` in `main.go`, read by [`config.Load`](./configuration.md)** from a flag (`-listen`), the environment (`APP_LISTEN`) or its `default` tag, in that order; its `env`, `flag`, `default` and `validate` tags say where it is read and what it must be. A missing, malformed or misspelled one stops the start with a message naming each, and `go run . -help` lists them. The database URL is a `bites.Secret` and the keys are `bites.Key`s, which print as `[secret]` and `[key]`, have no flag and are set by their variable. `APP_TRUSTED_PROXIES` names the networks of the load balancers in front of the app: without it, every client has the balancer's address, and the limits by address limit them all together ([Deploying](./deploying.md#behind-a-load-balancer)).

A role opens the pool with `pg.Open` and `newApp` gives `app.Manage` the pool first, then the app's migrations and the modules it uses (the job queue, with `-auth` the session and limit stores): at start the pool applies every migration Set the Components brought and prepares every declared statement, then `ListenAndServe` serves until the context of `signal.NotifyContext` in `main` ends and drains for up to 25 seconds. The pool is first, so it closes last.

## Roles and commands

**The binary's first argument says what it runs** ([ADR 0113](../adr/0113-a-generated-application-is-one-binary-whose-first-argument-names-what-it-runs-and-its-built-in-commands-are-what-tools-read.md)): `serve` (also what runs with no argument) is HTTP and the background work in one process, for development and small deployments; `web` is HTTP only, and can enqueue jobs; `work` is the job queue and its schedules with no route of the application, and still listens, so `/livez` and `/readyz` answer the orchestrator. Every role takes the same settings and applies the migrations when it starts; flags follow the role (`app web -listen :9000`). In production, run `web` and `work` from one image and let the container's command name the role ([Deploying](./deploying.md#roles-of-a-generated-application)).

```sh
go run . help                   # the commands, one line each
go run . openapi > openapi.json # the API document: no settings, no database
go run . schema                 # the database schema as JSON
go run . describe 'SELECT ...'   # the columns of a statement, their Go types and a struct that reads them
go run . check                  # is this configuration ready to deploy?
```

`openapi` and `schema` are how a tool reads the routes with their wire names and the tables without a running server, and `describe` how it learns what a statement answers before it is declared. `check` reads the settings, builds the app and runs `app.Check`, connects to the database and prepares every declared statement and holds every Feed to an index that serves its order (it applies no migration, so it changes nothing), and prints a finding on its own line for each thing the development defaults leave undone (TLS to the database, `APP_TRUSTED_PROXIES`, with `-auth` the keys, `https` origins, reset and verify pages, `deliverReset` and `deliverVerification`), naming the setting and the flag; it exits 1 if there is any. Run it with the production settings before each deploy. [`bites new` in the reference](../reference/tools.md#bites-new) has the contract of each command and its exit codes.

**A command of your own is a function in `commands.go`, a `case` in the `switch` of `run` in `cli.go`, and a line of `commands` there for `help`**: the function takes the writer to print on and the pool, which the case opens from the settings in the environment (a command's arguments are its own, so there are no flags). `notes-count` is the example, with its test. A name two cases share does not compile.

## Background jobs

**The skeleton has a job queue ([`pgjobs`](./background-jobs.md)) and registers no kind, or with `-auth` two: `send-reset` and `send-verification`, which deliver the password reset and the email verification links.** `jobs.go` is where a kind is registered (`registerJobs`) and from where `Deps.Jobs` hands it to a handler, which enqueues with the `DB` of its change so the job exists if and only if the change committed. The queue's tables are migrated with the others; `roleApp` in `app.go` manages the queue's Worker in `serve` and `work` and not in `web`. The skill `.agents/skills/add-a-job` has the steps.

## The routes

**`newApp(Deps)` builds the app; `main` and the tests both call it.** `Deps` is what the app is built from: the pool, the job queue, the clock, and with `-auth` the keys and the stores; `newDeps(pool, settings)` is the one place Settings become Deps, for `main` and for the tests alike. The middleware are `RequestID`, `SecurityHeaders` and a limit of 600 requests a minute per client address; the access log, `/livez` and `/readyz` are options of the app, and the body limit is 64 KiB. `/openapi.json` serves the API document and states `Public()`.

Every route states who may call it ([Policies](./policies.md)). Without `-auth` there is no user, so the notes routes are added to `app.Public()`, with a comment where a policy would go; with it, they are added to `app.Require(signedIn(), can(NotesRead))` and `app.Require(signedIn(), can(NotesWrite))`: a session or an API token, and the ability a token needs.

## The database and the tests

**The tests need a Postgres server, named by `BITES_PG_URL`, and make a schema of their own on it.** Each test calls `testDeps(t)`, which is `pgtest.Open` (a fresh schema, dropped when the test ends) and `newDeps`; `bitetest.New(t, newApp(d))` then migrates it as a role does at start, so each test starts as a deploy to an empty database does, and the tests run in parallel and keep nothing ([Using the database](./database.md#testing)). Without the variable, the tests that need Postgres skip, saying what to set. Two tests run for the whole app: `TestTheAppRegisters` builds it with no database, so a Registration refusal fails `go test`, and `TestEveryStatementFitsTheDatabase` is `pgtest.Check`, so a misspelled column fails it with its line, and so does a Feed no index serves, with the `CREATE INDEX` to add.

## Adding a resource

**Copy the shape of the notes, in four steps**, each done when its check passes; the skill `.agents/skills/add-a-resource` holds the same steps for an agent.

1. A migration, the next number, never an edit of one that ran ([Migrating the database](./migrations.md)).
2. A file with the row type, the Inputs with their fields' rules ([Validation](./validation.md)) and a doc comment on each type and field (the API document's description; `go generate ./...` writes them), the statements declared at package level, the struct holding the `pg.DB`, and one Input and one handler per route ([Using the database](./database.md)). `go vet ./...` is clean.
3. A line per route in `newApp` on the Router that states who may call it. `TestTheAppRegisters` passes.
4. A test file with a test per behaviour. `go test ./...` passes with `BITES_PG_URL` set.

## Signing in

**`bites new -auth` writes sign-up, sign-in, sign-out here and everywhere, an email verification and a password reset, in `auth.go`, and personal API tokens, in `tokens.go`, as the application's code** ([ADR 0104](../adr/0104-bites-new-auth-writes-sign-in-and-a-password-reset-as-the-applications-own-code.md)):

| Route | Who | What it does |
|---|---|---|
| `POST /auth/sign-up` | anyone | makes the account, queues the verification link and signs it in; a taken email is a 409 naming `users_email_key` |
| `POST /auth/sign-in` | anyone | `Accounts.Attempt` of the [auth module](../reference/auth.md): a wrong password and an email with no account are the same 401, in the same time; 5 tries a minute per email, then a 429 |
| `POST /auth/password-reset` | anyone | always 202; for an account, queues a job that hands a signed link to `deliverReset` |
| `POST /auth/password-reset/confirm` | whoever holds the link | sets the new password and ends every session and every API token; a used or older link is a 410 |
| `POST /auth/verify-email/confirm` | whoever holds the link | sets `email_verified_at` if it is NULL and answers 204, the same 204 when used again; a changed or expired link is a 403, one for an address the account no longer has a 410 |
| `POST /auth/verify-email` | signed in | always 202; queues a new verification link unless the email is verified; 5 a minute per user |
| `GET /auth/me` | signed in | the user, with `email_verified` |
| `POST /auth/sign-out` | signed in by the session | ends this session |
| `POST /auth/sign-out-everywhere` | signed in by the session | ends every session of the user, and says how many |
| `POST /auth/tokens` | signed in by the session | makes an API token with a name, its abilities and an optional expiry of 1 to 365 days, and answers the token this once (201); an unknown ability is a 400 naming `body.abilities[i]`; a user with 100 tokens gets a 409 |
| `GET /auth/tokens` | signed in by the session | the user's tokens, newest first, never a token or its hash |
| `DELETE /auth/tokens/{id}` | signed in by the session | revokes a token (204); one revoked already, or another user's, is a 404 |

The session is a [cookie kept in Postgres](./security.md#keeping-a-session) by `pgsession`, for 30 days from its last use, and `CSRF` admits it only from the origins in `APP_ORIGINS`. The routes for callers with no session are limited to 20 a minute per client address, and the limits are kept in Postgres by `pgratelimit`, so they hold for every instance. The keys are `APP_SESSION_KEY` and `APP_SIGN_KEY`, 64 hexadecimal characters each (`openssl rand -hex 32`).

**A client that is not a browser signs in with a personal API token.** A user signed in by the session makes one with `POST /auth/tokens`; the answer holds the token, `bt_` and 43 characters of base64url, and the app keeps only its SHA-256 in `api_tokens`, so a lost token is revoked and made again. The client sends it as `Authorization: Bearer <token>`. "Signed in" is the policy `signedIn()` in `tokens.go`, an `AnyOf` of the session and the token, so the API document offers each on the routes that take them and never a call with neither; the `User` Provider reads the token when one is sent and the session otherwise, so a handler asks for `User` either way, and a token that is unknown, revoked or expired is the one 401 even beside a cookie. A token carries the abilities it was made with (`notes:read`, `notes:write`), and a route states the one it needs with `can(NotesWrite)` after `signedIn()`: a token without it is a 403 that names it, and a session has every ability. Making, listing and revoking tokens, and signing out, take the session alone (`app.Require(bites.Authenticated[Login](), bites.Allow(bySession))`, whose Router provides `SessionUser` as the User): a token is the session's 401 there, or a 403 beside a cookie, so a leaked token cannot make another. The time a token was last used is written at most once a minute. A request with a token passes `CSRF`, with cookies or without, since no browser adds a Bearer header on its own; a session cookie sent with no `Origin` and no token is still a 403. A new ability is a constant in `tokens.go`, a word in the `oneof` of `CreateToken.Body.Abilities` and an entry of `abilities`, which `TestEveryAbilityCanBeGivenToAToken` holds together.

**An email is verified by a signed link, delivered like the reset link.** Sign-up queues a `send-verification` job in the transaction of the insert, and its function calls `deliverVerification` in `jobs.go`, a placeholder that logs the link and that `check` reports until the line that marks it is deleted. The link opens `APP_VERIFY_PAGE`; that page posts the query it was opened with, and no body, to `/auth/verify-email/confirm`. It works for 48 hours and is signed for that route alone, so a reset link verifies nothing and a verification link resets nothing. `User.EmailVerified` is for a banner, and `bites.Allow(verified)`, stated beside `signedIn()` on a route, answers 403 with what to do to a user whose email is not verified; no route of the skeleton states it. Changing a user's email is not written: when you add it, set `email_verified_at` to NULL and queue a new link.

**bites sends no mail, so the reset link is logged until you replace `deliverReset` in `jobs.go`, which the `send-reset` job runs, so a mail that fails is tried again.** The link is kept in the job's arguments until the queue deletes the job; `check` reports the placeholder until the line that marks it is deleted. The link opens `APP_RESET_PAGE`, your front end's page, with a [signed query](./security.md#signed-links); that page posts `{"password": "..."}` to `/auth/password-reset/confirm` with the same query. The query carries a stamp of the password hash, so the link works once, for 30 minutes, and dies with any other password change. Send the mail from a job ([Background jobs](./background-jobs.md)) rather than in the request, since a request that takes longer for an address with an account tells a watcher so.

## Asking the application: `bites mcp`

**`bites mcp` is an MCP server an agent starts in the application's directory**, and `bites new` writes the `.mcp.json` that registers it for Claude Code and similar clients ([ADR 0115](../adr/0115-bites-mcp-gives-a-coding-agent-the-routes-the-schema-the-readiness-and-the-docs-of-the-version-an-application-uses.md)). It gives seven tools: `routes` and `route` (the registered routes, and one operation in full), `schema` (the database, optionally one table), `sql_describe` (what a SQL statement answers, with a struct that reads its rows, before you declare it), `check` (deployment readiness), and `docs_search` and `docs_read` (the bites documentation of the version `go.mod` requires, never the latest one). The first five run the application's own commands, so each is also a plain command when no MCP client is around:

```sh
go run . openapi     # the OpenAPI document
go run . schema      # the database schema as JSON; needs APP_DATABASE_URL
go run . describe 'SELECT id, title FROM notes WHERE id = $1'  # what the statement answers, as JSON; needs APP_DATABASE_URL
go run . check       # deployment readiness: findings, or "ready"
```

A command that fails comes back as an error result with its command line and stderr. Nothing is cached, so a call after an edit shows the edit. There is no logs tool: the application's logs are on its stdout, which you read when you run it.

## What it does not write

No HTML, no mail, no front end: bites is an HTTP/JSON API framework. No committed API document: add [`bitetest.Document`](./testing.md#holding-the-api-document-to-a-file) once the API has the shape you want to hold. No email confirmation, second factor or OAuth with `-auth`.
