# Tools

**The programs of the repository: `bites new`, which writes a new application, `bites ts`, which writes a TypeScript client from its API document, `bites mcp`, which serves it to an agent, `bites vet`, which checks its source, `bites-doc` for the API document's prose, `bites-site` for the static site and `release`, which tags a version, with their flags and what they refuse.**

**Guide:** [a new application](../guide/new-application.md), [doc comments](../guide/doc-comments.md) and [the documentation site](../guide/documentation-site.md) and [releasing](../guide/releasing.md) · **Design:** [New applications](../design/new-application.md), [Documentation tooling](../design/docs-tooling.md)

All of them use the standard library only and live in the core module, so `go install github.com/nevindra/bites/cmd/bites@<version>` and `go run github.com/nevindra/bites/cmd/bites-doc` work from anywhere, and `go run ./cmd/bites-site` from the repository. They are programs, not packages: no Go API is promised.

### `bites new`

```text
bites new [-auth] [-local path] <module-path> [dir]
```

Writes a new application into `dir`, the last element of the module path when it is not given ([ADR 0103](../adr/0103-bites-new-writes-an-application-that-builds-tests-and-tells-an-agent-its-rules.md)): `main.go`, `cli.go`, `check.go`, `jobs.go`, `commands.go`, `app.go`, the example resource `notes.go`, the migrations, the tests, `AGENTS.md`, `CLAUDE.md`, the skills under `.agents/skills/`, a `Dockerfile`, `compose.yaml`, a CI workflow, `README.md`, `.gitignore` and `.dockerignore`. It prints each file and the next commands, starting with `go mod tidy`, and runs none of them.

- `-auth` also writes `auth.go`, `tokens.go`, their tests and the `users` and `api_tokens` migrations: sign-up, sign-in, sign-out here and everywhere, an email verification, a password reset and personal API tokens with Abilities ([ADR 0104](../adr/0104-bites-new-auth-writes-sign-in-and-a-password-reset-as-the-applications-own-code.md)).
- `-local path` requires the core and each module at `v0.0.0` with a `replace` line to the checkout at `path`. Without it, `go.mod` requires the core at the version the binary was built from, and `go mod tidy` adds the modules at their latest.
- A flag may come before or after the arguments, written with one dash or two.
- It exits 2, with the usage, for no module path, a module path `go mod init` would not take, more than two arguments, an unknown flag or subcommand, a `-local` that is not a bites checkout, and a binary built from a checkout (version `(devel)` or `+dirty`) without `-local`. It exits 1, writing nothing, for a directory that exists and is not empty.

The application it writes is one binary whose first argument names what it runs ([ADR 0113](../adr/0113-a-generated-application-is-one-binary-whose-first-argument-names-what-it-runs-and-its-built-in-commands-are-what-tools-read.md)). With no argument it runs `serve`; a flag after the command is a setting's (`app web -listen :9000`). Exit codes: 0, 1 for a command that failed, 2 for a command that does not exist, which is listed on stderr, one line each.

| Command | Reads | Writes on stdout | Exit |
|---|---|---|---|
| `serve` | settings | the JSON log; HTTP and the background work in one process | 0 when stopped by SIGTERM; a second SIGINT or SIGTERM ends it at once |
| `web` | settings | the JSON log; HTTP only, no job Service and no schedule | 0 when stopped |
| `work` | settings | the JSON log; the job Service and the schedules, no route of the application, `/livez` and `/readyz` on `APP_LISTEN` | 0 when stopped |
| `openapi` | nothing | the API document as JSON, as `App.OpenAPIDocument` returns it | 0 |
| `schema` | settings, the database | the database schema as JSON ([`pg.Schema`](./pg.md#pgschema)), indented; it migrates nothing | 0 |
| `describe 'SQL'` | settings, the database | what the one statement answers as JSON ([`pg.Description`](./pg.md#pgdescription)): its columns with their Go types and NULL, its parameters, a struct that reads its rows, and notes; it runs nothing | 0; 1 for a statement Postgres refuses, its words on stderr, or not one argument |
| `check` | settings, the database | one finding per line, then nothing; or `ready: every check passed` | 1 with any finding, else 0 |
| `help` | nothing | the list of commands | 0 |

A line of `check` is `APP_NAME (-name): what to change` for a setting, as `config` names it, or `routes:`, `database:`, `deliverReset (jobs.go):` or `deliverVerification (jobs.go):` for the part of the setup. The checks: the settings load (each problem is a finding, and nothing else is checked then); `app.Check` accepts the routes (`routes:` with its error, every mistake at once); the pool's `Check` connects and prepares every declared statement against the schema (`database:` with its error), and when it passes `pg.CheckIndexes` holds every Feed to an index that serves its order (`database:` with each Feed and the `CREATE INDEX` to add); the database URL has `sslmode=require`, `verify-ca` or `verify-full` unless its host is this machine; `TrustedProxies` is stated; and with `-auth` the session and signing keys differ, `Origins`, `ResetPage` and `VerifyPage` are `https`, and `deliverReset` and `deliverVerification` are not the placeholder. `check` applies no migration, so on a database no role has started against, the `database:` finding names the missing tables and says to start a role once. A command of the application is an entry of `commands()` in `commands.go`, run as `app <name> [args]` with the `Deps` of the app; a name that a role or a built-in command has stops the binary at start, naming both.
### `bites ts`

```text
bites ts [-o path] [document.json]
```

Writes one TypeScript client from the API document ([ADR 0114](../adr/0114-bites-ts-writes-a-typed-typescript-client-from-the-api-document-and-refuses-what-it-cannot-type.md), [guide](../guide/openapi.md#a-typescript-client)). The document is `document.json`, or, with no file, what `go run . openapi` prints in the current directory.

- `-o path` writes the client to `path`; without it the client goes to standard output. A flag may come before or after the document.
- The file has no dependency, uses `fetch` and has no timestamp. Each operation is a method named by its operationId, each schema a type, and each answer that is not 2xx a thrown `ProblemError`. A WebSocket route has no method and is named on standard error as `bites ts: left out: <operationId> (...)`.
- It exits 2, with the usage, for more than one document, an unknown flag or a missing value for `-o`, and 1 for a document it cannot read or map: an operation with no operationId, no 2xx answer, a keyword with no TypeScript type, or a schema named like one of the client's own (`Problem`, `Client`) or a global type the file uses (`Array`, `Blob`, `BodyInit`, `Error`, `FormData`, `Headers`, `HeadersInit`, `Parameters`, `Promise`, `Record`, `RequestCredentials`, `Response`, `ReturnType`, `URLSearchParams`), each named with what to change, all at once.

### `bites mcp`

```text
bites mcp [-dir path]
```

Serves the Model Context Protocol over stdio (JSON-RPC 2.0, a message a line, version `2025-06-18`) for the application in `-dir`, the current directory by default ([ADR 0115](../adr/0115-bites-mcp-gives-a-coding-agent-the-routes-the-schema-the-readiness-and-the-docs-of-the-version-an-application-uses.md)). Its tools are `routes` (`filter`), `route` (`operationId`), `schema` (`table`), `sql_describe` (`sql`), `check`, `vet` (`packages`, the findings of [`bites vet`](#bites-vet)), `docs_search` (`query`, `count`) and `docs_read` (`path`, `heading`); the first five run `go run . openapi`, `schema`, `describe <sql>` and `check` in the application (a statement Postgres refuses is `sql_describe`'s error result in Postgres's words alone), and the last two read the documentation of the bites version `go list -m -json` finds.

- A failing command, an unknown tool and a bad argument are results with `isError` true that say what failed and what to change; an unknown method is the JSON-RPC method-not-found error and a line that is not JSON a parse error.
- Logs go to stderr. It exits 1 at start for a directory with no `go.mod`, and 2 for an unknown flag.

### `bites vet`

```text
bites vet [-json] [-dir path] [packages...]
```

Reads the source of an application and reports the mistakes the compiler and `app.Check` do not find before the first request ([ADR 0125](../adr/0125-bites-vet-reads-the-source-for-the-mistakes-the-compiler-and-app-check-cannot-see.md)). The packages are `./...` by default, of the module or workspace in `-dir`. Each finding is a line `file:line:col: check: message` that says what to change; `-json` prints an array of `{file, line, column, check, message}`.

| Check | Reports |
| --- | --- |
| `path-params` | a `{name}` of a route's pattern and a `path:"name"` field that do not pair up, the Router's prefix included |
| `invalid-at` | a constant [`InvalidAt`](./errors.md#invalidat) location the route's Input does not have; an untagged member is spelled as the app's naming policy spells it |
| `invalid-outside-validate` | [`Invalid`](./errors.md#invalid) called in a function no `Validate` method reaches: a helper `Validate` gives the Input, or a pointer into it, may call it |
| `context-cause` | `context.Cause` called instead of `bites.Cause` in an HTTP handler, middleware, provider, policy, or a callee reachable from them in a package importing `bites` (skipping checks against `pg/jobs.ErrStopping` or `sqlite/jobs.ErrStopping`) |
| `oneof-zero` | a `OneOf` returned with no variant chosen and a nil error |
| `error-status` | an error status a handler returns that its route does not state with [`ErrorStatuses`](./openapi.md#errorstatuses) or `ErrorStatus[T]`; the statuses the framework states itself are never reported |
| `content-type` | a `File` literal, which names no file, and a `Bytes` literal with no `ContentType` |
| `retired-method` | a retired pre-v0.1.0 constraint or config method (`Length`, `Range`, `Items`, `Members`, `MultipleOf`, `ExclusiveMin`, `ExclusiveMax`, `Unique`, `Pattern`, `Format`, `Values`, `Check`, `Example`, `ServerOnly`, `Defaults`, `WireNames`) on a route Input or Output, WebSocket `Inbox`/`Socket`, `realtime.Topics`, or `config.Load` settings type, naming the replacement struct tag |
| `dropped-task` | a [`job.Every`](./app.md#jobevery), `job.Cron` or `job.Worker` made as a statement or into `_`: the Task is never given to [`Manage`](./app.md#appmanage), so it never runs |

- It exits 0 with no finding, 1 with findings and 2 when the packages cannot be read, one that does not compile included.
- What it cannot read for certain it does not report: a route whose prefix or options are built at run time, a status from an error it cannot trace, a location built from strings.
- Test files are not read. It is not a `go vet` analyzer; run it beside `go vet`.

**Not found:** a run with no finding is not a proof. These are not reported:

- an error held in a local variable (`err := bites.Conflict("x"); return v, err`);
- an `InvalidAt` location built by a helper the handler calls;
- an error from a helper whose status depends on an argument that is not a constant.

### `bites-doc`

```text
bites-doc [-dir d] [-types A,B] [-check]
```

Writes `bites_descriptions_gen.go` in the package directory `-dir` (the current one): for each named struct type, exported or not, with a documented, exported field, a `Descriptions() map[string]string` method keyed by Go field name, and a `DeprecatedFields() []string` method naming the fields whose comment has a `Deprecated:` paragraph ([ADR 0072](../adr/0072-descriptions-are-generated-from-doc-comments-by-bites-doc.md), [guide](../guide/doc-comments.md)). It is meant for a `//go:generate go run github.com/nevindra/bites/cmd/bites-doc` line.

- It reads the files the build compiles: one left out by its `//go:build` line (a `//go:build ignore` script) or by its `_GOOS` or `_GOARCH` name is not read. A struct with commented fields that only such a file declares is named on standard error.
- A description is the comment above a field, or after it on the same line, read with `go/doc/comment` and written as Markdown: the lines of a paragraph are joined with one space and the paragraphs with a blank line, a list stays a list, a code block a fenced one and a link `[text](url)`. The text is kept as written. A list is indented as Go writes one (`//   - one`); `// - one` at the margin is part of the paragraph.
- A paragraph that starts with `Deprecated:` marks the field deprecated; the paragraph stays in its description.
- A paragraph that starts with `Internal:` is left out of the description, with everything after it to the end of the comment. A `Deprecated:` paragraph after it still marks the field and is still published. A field whose whole comment is internal has no description.
- A published paragraph that starts `internal:`, `INTERNAL:` or `Internal note:`, and a line inside a paragraph that starts `Internal:`, are named on standard error with the type and the field: they look meant to be withheld and are not.
- Fields of a struct embedded by value from the same package are included in the outer type, unless the embedded field has a `json` name, which makes it a field of its own. A comment on an embedded field is no description.
- `-types` limits the types written, and the types held to the hand-written check. `-check` writes nothing and exits 1 when the file on disk is not what would be written, saying which methods differ (`NoteBody.Descriptions has other text`, a missing file, a leftover one) and what to run.
- A struct with an `env` or `flag` tag, and the structs its fields are made of, are described like any other: `config.Load` reads the generated `Descriptions` and `DeprecatedFields` for its `-h` usage and refuses a name that is no field of the struct.
- The fields of an anonymous `Body` or `Form` of an Input are written in the Input's `Descriptions` under their dotted names (`Body.Title`, `Body.Inner.N`), and a `Deprecated:` paragraph puts the dotted name in `DeprecatedFields`.
- A field with `json:"-"`, a commented field of any other anonymous struct (with the dotted names of the fields and the type to declare) and a comment on an embedded field are named on standard error and skipped; the run still succeeds.
- A type defined from a struct with commented fields (`type B A`, `type H G[int]`) is named there too: Go gives it the fields and no method. `type B struct{ A }` is described.
- It exits 1 for a directory with no Go files, with two packages, or that does not parse, and for a struct type that declares `Descriptions` or `DeprecatedFields` by hand (the message names the type and the file, and says to write the comment and delete the method). When nothing is left to describe, a stale generated file is deleted.

### `bites-site`

```text
bites-site [-src .] [-out site] [-repo-url URL] [-branch main] [-title bites]
```

Renders `README.md`, `GLOSSARY.md` and everything under `docs/` to static HTML in `-out` ([ADR 0073](../adr/0073-the-documentation-is-rendered-to-a-static-site-by-a-program-in-the-repository.md)). Links between pages, layers and ADRs are rewritten and every anchor is checked; it exits 1 and lists each link or anchor that does not resolve. A link to a file that is not documentation points to `-repo-url` on `-branch` when given, and otherwise stays text with its target in a `title`. The site is relative-linked, has one stylesheet and no script, and nothing is published.

### `release`

```text
release [-pin | -create] vX.Y.Z
```

Tags the core and every module under `modules/` for one version, in dependency order: the core as `vX.Y.Z`, then each module as `modules/<name>/vX.Y.Z` after every module it requires, all on `HEAD` ([ADR 0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md)). Run from the repository root with `go run ./cmd/release`.

- With no flag it prints the plan and the reasons the release would be refused, and creates nothing; it exits 1 when there are any.
- `-pin` runs `go mod edit` in each module to require the core and the modules beside it at `vX.Y.Z` and to drop every `replace` of a module of the repository. It writes the same version into each module under `examples/`, which keeps its `replace` lines and is never tagged. It changes `go.mod` files only and commits nothing.
- `-create` states the version and the commit, then creates the tags and prints the order to push them in. It pushes nothing, and a tag it created before a failure stays for you to delete.
- It refuses a version that is not `vMAJOR.MINOR.PATCH` (a prerelease suffix is allowed), a working tree with uncommitted changes or untracked files, a version for which any of the tags already exists, a module or an example whose `go.mod` requires a module of the repository at another version, and a module that still has a `replace` for one.
