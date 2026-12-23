# New applications

**Why `bites new` writes a skeleton the application owns, how it is held to building and passing its own tests, and why `-auth` writes sign-in as code rather than a library.**

**Guide:** [A new application](../guide/new-application.md) · **Reference:** [`bites new`](../reference/tools.md#bites-new)

## Overview

An application's first hour is wiring it copies forever: the settings, the pool, the migrations, the policies, the tests, the Dockerfile, and for most applications the sign-in. `bites new` writes that wiring once, as files of the application, with the `AGENTS.md` and skills an agent reads before it changes them.

```text
bites new [-auth] [-local path] <module-path> [dir]
  embedded templates ([[ ]]) -> go/format -> files in dir; nothing run, next commands printed
  go.mod: the core at the binary's version (or v0.0.0 + replace with -local); go mod tidy adds the modules

the skeleton (one package main)
  main.go   Settings (tagged struct for config.Load), migrations (migrate.FS), main -> cli.go
  cli.go    first argument: role (serve | web | work) or command (openapi | schema | check | help | the app's own)
            a role: Settings (config.Load) -> pg.Open -> newApp -> app.Manage(pool, migrations, stores, queue, background) -> app.ListenAndServe
            (the pool migrates and checks at start, the stores bring their tables, the Components stop in reverse)
  jobs.go   pg/jobs Queue, registerJobs, background (the Worker and the periodic tasks)      commands.go  the app's own commands
  app.go    Deps, newApp: middleware, every route with its policy
  notes.go  row type, declared statements, Inputs, handlers       (+ auth.go and tokens.go with -auth)
  tests     testDeps: a schema of its own per test from BITES_PG_URL (pgtest.Open), which the tests that need tables fill with pgtest.Migrate; bitetest.New(t, app) for requests

held by cmd/bites/main_test.go: both variants -> go mod tidy, gofmt -l, go vet, go build, go test (Postgres)
```

## Rules

1. **One command, standard library only, in the core module.** `go install github.com/nevindra/bites/cmd/bites@<version>` is all a user needs, and the flags parse the same before or after the arguments. [ADR 0103](../adr/0103-bites-new-writes-an-application-that-builds-tests-and-tells-an-agent-its-rules.md)
2. **It writes files and runs nothing, and refuses a directory that is not empty.** Its output is the list of files and the next commands, so it is deterministic and offline. [ADR 0103](../adr/0103-bites-new-writes-an-application-that-builds-tests-and-tells-an-agent-its-rules.md)
3. **The core is required at the version the binary was built from; a build from a checkout needs `-local`.** The modules are versioned apart, so `go mod tidy` chooses theirs. [ADR 0103](../adr/0103-bites-new-writes-an-application-that-builds-tests-and-tells-an-agent-its-rules.md), [ADR 0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md)
4. **What it writes is held to what a user runs first.** The repository's test generates both variants against the checkout and runs `go mod tidy`, `gofmt -l`, `go vet`, `go build` and `go test` in each, against Postgres when `BITES_PG_URL` is set. [ADR 0103](../adr/0103-bites-new-writes-an-application-that-builds-tests-and-tells-an-agent-its-rules.md)
5. **The skeleton keeps the framework's rules and shows each once**: settings through `config` as a tagged struct with `bites.Secret` and `bites.Key` fields, statements declared and checked by the pool at start, migrations numbered and run by the pool, every route added to a Router from `app.Public()` or `app.Require(policy)` so a route that states neither does not compile, tests that each take a fresh schema of the database `BITES_PG_URL` names (`pgtest.Open`), dropped when the test ends, and skip, saying what to set, without it, requests through `bitetest.New`. [ADR 0103](../adr/0103-bites-new-writes-an-application-that-builds-tests-and-tells-an-agent-its-rules.md)
6. **An agent is told the rules and where the documentation of its version is**, in `AGENTS.md` and four skills, never in a copy of the docs that goes stale. [ADR 0103](../adr/0103-bites-new-writes-an-application-that-builds-tests-and-tells-an-agent-its-rules.md)
7. **The binary's first argument names what it runs, and four built-in commands are what tools read.** `serve`, `web` and `work` are one `app.ListenAndServe` with different Components given to `app.Manage`; `openapi` needs no settings, `schema` and `check` read the database and change nothing, and an unknown command exits 2. [ADR 0113](../adr/0113-a-generated-application-is-one-binary-whose-first-argument-names-what-it-runs-and-its-built-in-commands-are-what-tools-read.md)
8. **Sign-in is the application's code, except what `Accounts.Attempt` of `modules/auth` does.** A session in a cookie kept by `pg/session`, the handler calling `Attempt` with the email and password and opening the session with the account it returns (`Attempt` takes one try from the limit of the account and client address and one from a looser per-account cap, checks an unknown email against a decoy hash so its time matches a wrong password's, answers one 401 for both and stores a stronger hash when the stored one is weak), a limit per address in `pg/ratelimit`, a reset link signed with a stamp of the address and password hash that makes it work once, whose use also verifies the address, and an email verification link signed for its own path, delivered by a job like the reset, which verifies only with the account's password, under sign-in's limits, since the link alone would verify an account a stranger made with the address; bites sends no mail. A client that is not a browser signs in with a personal API token, stored as its SHA-256, carrying abilities, made and revoked only by the session; `signedInWith(ability)` is an `AnyOf` of the session and a token with that ability, so the API document offers each and never a call with neither, and `signedIn()` is the session alone, so a route that names no ability is closed to tokens. [ADR 0104](../adr/0104-bites-new-auth-writes-sign-in-and-a-password-reset-as-the-applications-own-code.md)
9. **An agent can ask the application, and the docs of its own version, through `bites mcp`.** Routes, schema and readiness come from the application's built-in commands, the documentation from the module the application requires, and nothing is cached between calls. [ADR 0115](../adr/0115-bites-mcp-gives-a-coding-agent-the-routes-the-schema-the-readiness-and-the-docs-of-the-version-an-application-uses.md)

## Decisions

| ADR | Decides |
|---|---|
| [0103](../adr/0103-bites-new-writes-an-application-that-builds-tests-and-tells-an-agent-its-rules.md) | `bites new`: the command, its flags and refusals, the version it requires, the flat skeleton, the test database, `AGENTS.md` and the skills, the deployment files |
| [0104](../adr/0104-bites-new-auth-writes-sign-in-and-a-password-reset-as-the-applications-own-code.md) | `-auth`: the routes, the session, sign-in through `Accounts.Attempt` with its decoy, limit and rehash, the limit by address, the reset link and its stamp, the email verification and the password it asks for, the personal API tokens, their abilities and the routes closed to them, what it cannot hide |
| [0113](../adr/0113-a-generated-application-is-one-binary-whose-first-argument-names-what-it-runs-and-its-built-in-commands-are-what-tools-read.md) | the roles, the job queue in the skeleton, `openapi`, `schema` and `check` and their contract, the application's own commands |
| [0115](../adr/0115-bites-mcp-gives-a-coding-agent-the-routes-the-schema-the-readiness-and-the-docs-of-the-version-an-application-uses.md) | `bites mcp`: the MCP server an agent starts for routes, schema, readiness and the docs of the version the application requires, and why it has no logs tool |

## Open questions

- **When to commit the API document.** A new application's document changes with its first resource, so the skeleton holds none; whether `bites new` should write the test and the file once the core can produce the document without running the app is open.
- **Versions of the modules.** The generated `go.mod` takes each module at its latest; if the release tags every module with the core's version, the command can write them all.
- **A second resource generator** (`bites new resource <name>`) is not built: the skill and the example do the job, and a generator would be a second way to write the same file.
