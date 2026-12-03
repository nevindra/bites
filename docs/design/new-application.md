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
  main.go   Settings (config) -> pg.Open -> pgmigrate.Run -> pg.Check -> newApp -> Services -> app.Run
  app.go    Deps, newApp: middleware, every route with its policy
  notes.go  row type, declared statements, Inputs, handlers       (+ auth.go with -auth)
  tests     TestMain: <name>_test made afresh from TEST_DATABASE_URL; pgtest.Begin per test

held by cmd/bites/main_test.go: both variants -> go mod tidy, gofmt -l, go vet, go build, go test (Postgres)
```

## Rules

1. **One command, standard library only, in the core module.** `go install github.com/nevindra/bites/cmd/bites@<version>` is all a user needs, and the flags parse the same before or after the arguments. [ADR 0103](../adr/0103-bites-new-writes-an-application-that-builds-tests-and-tells-an-agent-its-rules.md)
2. **It writes files and runs nothing, and refuses a directory that is not empty.** Its output is the list of files and the next commands, so it is deterministic and offline. [ADR 0103](../adr/0103-bites-new-writes-an-application-that-builds-tests-and-tells-an-agent-its-rules.md)
3. **The core is required at the version the binary was built from; a build from a checkout needs `-local`.** The modules are versioned apart, so `go mod tidy` chooses theirs. [ADR 0103](../adr/0103-bites-new-writes-an-application-that-builds-tests-and-tells-an-agent-its-rules.md), [ADR 0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md)
4. **What it writes is held to what a user runs first.** The repository's test generates both variants against the checkout and runs `go mod tidy`, `gofmt -l`, `go vet`, `go build` and `go test` in each, against Postgres when `BITES_PG_URL` is set. [ADR 0103](../adr/0103-bites-new-writes-an-application-that-builds-tests-and-tells-an-agent-its-rules.md)
5. **The skeleton keeps the framework's rules and shows each once**: settings through `config` with secrets, statements declared and checked, migrations numbered, every route stating its policy, tests on their own transaction of a database made afresh. [ADR 0103](../adr/0103-bites-new-writes-an-application-that-builds-tests-and-tells-an-agent-its-rules.md)
6. **An agent is told the rules and where the documentation of its version is**, in `AGENTS.md` and three skills, never in a copy of the docs that goes stale. [ADR 0103](../adr/0103-bites-new-writes-an-application-that-builds-tests-and-tells-an-agent-its-rules.md)
7. **Sign-in is the application's code.** A session in a cookie kept by `pgsession`, a password checked by the `Hasher` with `CheckNone` for an unknown email, limits per account and per address in `pgratelimit`, and a reset link signed with a stamp of the password hash that makes it work once; bites sends no mail. [ADR 0104](../adr/0104-bites-new-auth-writes-sign-in-and-a-password-reset-as-the-applications-own-code.md)

## Decisions

| ADR | Decides |
|---|---|
| [0103](../adr/0103-bites-new-writes-an-application-that-builds-tests-and-tells-an-agent-its-rules.md) | `bites new`: the command, its flags and refusals, the version it requires, the flat skeleton, the test database, `AGENTS.md` and the skills, the deployment files |
| [0104](../adr/0104-bites-new-auth-writes-sign-in-and-a-password-reset-as-the-applications-own-code.md) | `-auth`: the routes, the session, sign-in with `CheckNone`, the limits, the reset link and its stamp, what it cannot hide |

## Open questions

- **When to commit the API document.** A new application's document changes with its first resource, so the skeleton holds none; whether `bites new` should write the test and the file once the core can produce the document without running the app is open.
- **Versions of the modules.** The generated `go.mod` takes each module at its latest; if the release tags every module with the core's version, the command can write them all.
- **A second resource generator** (`bites new resource <name>`) is not built: the skill and the example do the job, and a generator would be a second way to write the same file.
