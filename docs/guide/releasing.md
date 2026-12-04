# Working in the repository and releasing it

**The root `go.work` joins the core and every module so one change spans them, `GOWORK=off` shows what an application would build, `BITES_SURFACE_UPDATE=1` records an intended change to the exported API, and `go run ./cmd/release` tags the core and the modules for one version in dependency order.**

**Reference:** [`release`](../reference/tools.md#release) · **Design:** [Principles](../design/principles.md)

This page is for a contributor to bites. An application never needs it: it fetches a module with `go get` ([ADR 0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md)).

## One change across the core and a module

The `go.work` at the root lists the core, every folder under `modules/`, `examples/shop`, `examples/chat`, `bench` and `specs`. Inside it a module imports the core beside it, so a change to both is tested with no tag between:

```text
go test ./...                        the core only: a nested module is not entered
cd modules/pgjobs && go test ./...   the module, against the core and pg beside it
```

A probe under `docs/research/` is a module of its own and is not in the workspace, so `go test ./...` at the root never builds it. Do not run `go work sync`: it raises the requirements of every module to the highest in the workspace and rewrites the `go.mod` an application resolves.

## Test what an application would build

A module's `go.mod` requires the core at a pushed commit and has no `replace`. The workspace ignores that pin, so a module can pass in it and fail for an application that gets the pinned core. Turn the workspace off to see what the application sees:

```text
cd modules/pgjobs && GOWORK=off go test ./...
```

A failure there means the module uses something the pinned core lacks: push the core, then move the pin in that module's `go.mod` to the pushed commit and run `GOWORK=off go mod tidy`, which also writes the module's `go.sum`.

## Record a change to the exported API

`surface_test.go` compares the exported names of each package with `testdata/surface/<package>.txt`, one file for each package of the core and of every module. A name added, removed or changed fails the test and is named in the failure. When the change is meant, rewrite the files and read the diff:

```text
BITES_SURFACE_UPDATE=1 go test -run TestTheExportedSurface .
```

The files are part of the change, so a reviewer sees the API move in the same diff as the code. An exported name also needs its heading in the reference, which `go test` checks separately.

## Release

A release is one version for the core and every module, on one commit. State the version first: before 1.0 a bug fix is a patch bump and a feature a minor one, whatever word is used for it ([ADR 0034](../adr/0034-versioning-before-1-0.md)).

1. Print the plan. It creates nothing and says what would stop a release:

   ```text
   go run ./cmd/release v0.1.0
   ```

2. Write the version into every module's requires and drop any `replace` of a module of the repository, then read the diff and commit it. The version does not exist yet, which `go.mod` allows:

   ```text
   go run ./cmd/release -pin v0.1.0
   ```

3. Create the tags. The command states the version and the commit, then tags the core first, then each module after the modules it requires (`pgmigrate` before `pg`, `pg` before `pgjobs`, `pgcache`, `pgsession` and `pgratelimit`, `cache` before `pgcache` and `rediscache`, `password` before `auth`):

   ```text
   go run ./cmd/release -create v0.1.0
   ```

4. Push the tags in the order the command printed, the core first. Nothing is pushed for you.

The command refuses a working tree with uncommitted changes, a version for which any of the tags exists, a version not written `vMAJOR.MINOR.PATCH`, a module whose go.mod requires the core or a module beside it at another version, and a module that still replaces one of them. A tag is permanent once the Go module proxy has fetched it, so there is no command to move or delete one.
