# Contributing to bites

Issues and pull requests are welcome. For anything larger than a fix, open an issue first: most "why not X?" questions already have an answer under "What was rejected" in an [ADR](docs/adr/), and a change that reverses one edits that ADR.

## Running the tests

```sh
go test ./...                         # the core
go test -race ./...                   # and with the race detector
cd specs && npm ci && go test ./...   # the TLA+ specs (needs Node.js)
```

Each module under `modules/` is its own Go module, tested from its folder (`cd modules/pg && go test ./...`); `go.work` joins them to the core, and `GOWORK=off go test ./...` in a module tests that its pin of the core is enough.

Tests that need a store read its URL from the environment and are skipped, saying so, without it:

| variable | read by |
|---|---|
| `BITES_PG_URL` | the specs' conformance, `pg`, `pgcache`, `pgidempotency`, `pgsession`, `pgjobs`, `pgmigrate`, `pgnotify`, `pgratelimit`, `otelpg`, `examples/chat` |
| `BITES_REDIS_URL` | the `cache-lock` and `idempotency` conformance, `rediscache`, `redisbroker`, `redisidempotency`, `redisratelimit`, `redissession` |
| `BITES_NATS_URL` | `natsbroker` |

[`specs/README.md`](specs/README.md) has the one-line containers to run.

## What a change carries

A change is ready when it carries its tests (named as sentences about behaviour), its refusals, the number of any budget it moves, its spec when it touches a rule several actors keep, and its documentation: the guide or reference pages it touches and the ADR it changes, edited in place. [`CLAUDE.md`](CLAUDE.md) lists these in full and is written for human and AI contributors alike. Use the words of the [glossary](GLOSSARY.md).
