# Contributing to bites

Issues and pull requests are welcome. For anything larger than a fix, open an issue first: most "why not X?" questions already have an answer under "What was rejected" in an [ADR](docs/adr/), and a change that reverses one edits that ADR.

## Running the tests

```sh
go test ./...                         # the core
go test -race ./...                   # and with the race detector
cd specs && go test ./...             # the TLA+ specs: needs tlz in PATH (or BITES_TLZ) and the variables specs/README.md names
```

Each module under `modules/` is its own Go module holding the packages that share a third-party dependency, tested from its folder (`cd modules/pg && go test -p 1 ./...`; `-p 1` because the packages of a module share one database); `go.work` joins them to the core, and `GOWORK=off go test ./...` in a module tests that its pin of the core is enough. A feature with no dependency is a package of the core module.

Tests that need a store read its URL from the environment and are skipped, saying so, without it:

| variable | read by |
|---|---|
| `BITES_PG_URL` | the specs' conformance, `pg`, `pg/cache`, `pg/idempotency`, `pg/session`, `pg/jobs`, `pg/migrate`, `pg/notify`, `pg/ratelimit`, `otelpg`, `examples/chat` |
| `BITES_REDIS_URL` | the `cache-lock` and `idempotency` conformance, `redis/cache`, `redis/broker`, `redis/idempotency`, `redis/ratelimit`, `redis/session` |
| `BITES_NATS_URL` | `natsbroker` |

[`specs/README.md`](specs/README.md) has the one-line containers to run.

## What a change carries

A change is ready when it carries its tests (named as sentences about behaviour), its refusals, the number of any budget it moves, its spec when it touches a rule several actors keep, and its documentation: the guide or reference pages it touches and the ADR it changes, edited in place. [`CLAUDE.md`](CLAUDE.md) lists these in full and is written for human and AI contributors alike. Use the words of the [glossary](GLOSSARY.md).
