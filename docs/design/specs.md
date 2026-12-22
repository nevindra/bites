# Specs

**How a rule that several actors keep together is held true: a small TLA+ model checked in every order, calibrated on bugs planted on purpose, and the real code checked against it by conformance and by mutation.**

**Guide:** none · **Reference:** none (the tooling is in [`specs/`](../../specs/README.md))

## Overview

A test checks the orders someone wrote. The bugs of a job queue, a lease, a lock or a socket are orders nobody wrote: two claims that each read a key as free, a lease that runs out between a check and a commit. A spec is a model of the steps that interleave, checked by tlz in every order at small bounds, and tied to the code so it cannot drift.

```text
specs/<rule>/
  <Name>.tla          the model: one variable per piece of state, one action per step that interleaves
  *.cfg               each opens with its header: expect, tier, why, plant
  README.md           what is modelled and left out, results, calibration, "Last verified", "Sources"
  mutations.json      for each plant, the edits that take its guard out of the code and the test that must fail

go test ./...  (in specs/)      every folder complete, every config gives its expected result,
                                every plant breaks a property, a modelled function changed => its spec changed
go test ./pgjobs-lease          conformance: the real code driven through each planted run, recorded, checked
go run ./cmd/mutate <rule>      each planted bug brought back into the code: its test must fail
```

## Rules

1. **A change to a rule kept by more than one actor writes or keeps its spec.** Instances, workers, transactions, a socket and its frames, a retry, a lock or a lease; a change with none of these needs no spec. The rules of code built before the specs are modelled ahead of any change, in the order of the open list below. [ADR 0096](../adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)
2. **A spec is calibrated before its clean result counts**: it fails on a bug planted on purpose (a plant, a constant TRUE in the code whose FALSE takes a guard out) and, where there is one, on a race the design accepts (a configuration expecting its violation, with why). The tests refuse a folder with neither, and fail a plant that breaks nothing.
3. **A violation is classified before anything changes**: real, a mistake of the model, or an accepted race. A property or a model is never weakened to get a pass.
4. **The code is checked against the spec.** Conformance drives the real code through each planted run and through seeded orders, records the spec's variables from the code's own state, and checks the recording with `tlz conform`; steps inside a SQL statement are played with a transaction the test holds open. Each plant has a mutation of the code whose test must fail, run by `go run ./cmd/mutate`.
5. **A spec moves with its code.** A change to a function its `Sources` names, with nothing changed in its folder, fails the tests until the spec is read again and `Last verified` moves.
6. **The specs are a module of their own**, so the core stays standard-library-only and no module's `go.mod` gains a requirement for its tests. The checker is `tlz` (https://github.com/nevindra/tlz).
7. **An application puts a bites module into its own model through what the module exports**: for `pg/jobs`, `Work` on a goroutine per run, a handler held on a channel, the test's clock past the lease, and a second `Queue` on the table with no kinds as the rescue ([Background jobs](../guide/background-jobs.md)).

## Decisions

| ADR | What it decides |
|---|---|
| [0096](../adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md) | a rule kept by several actors has a TLA+ spec, calibrated, checked by conformance and mutation, and kept with its code |
| [0090](../adr/0090-a-write-sent-again-with-the-same-idempotency-key-is-answered-with-the-first-answer.md) | the idempotency key's claim, its token, answer and replay, held by `specs/idempotency` |
| [0118](../adr/0118-an-idempotency-store-shared-by-instances-is-a-module-for-postgres-and-one-for-redis-held-to-the-idempotency-spec.md) | the shared idempotency stores `pg/idempotency` and `redis/idempotency`, held to `specs/idempotency` by its runs on two instances and a mutation for each plant a store can break |
| [0091](../adr/0091-a-concurrency-limiter-bounds-the-requests-running-queues-a-few-and-answers-the-rest-503.md) | the `limit.Concurrency`'s slots, backlog, timers and drain, held by `specs/concurrency-limiter` |
| [0122](../adr/0122-sqlite-is-a-module-of-its-own-with-pgs-shape-over-database-sql-and-modernc.md) | the turn on a `sqlite.Pool`'s one writer, given back however a write ends, held by `specs/sqlite-writer-turn` |
| [0037](../adr/0037-a-slow-reader-is-closed-not-buffered-forever.md) | the app-wide send budget that closes the socket or event reader holding the most, and the cap on open sockets of one client address, held by `specs/ws-send-budget` |
| [0047](../adr/0047-a-socket-is-a-handle-and-a-topic-is-a-broadcast.md) | who is in a topic, the entry a socket keeps to leave it by and the key's broker subscription, held by `specs/topic-membership`, and one order for messages published at once, held by `specs/topic-order` |
| [0062](../adr/0062-jwt-verification-is-a-module-whose-key-fixes-the-algorithm.md) | one fetch of a JSON Web Key Set at a time and none inside `MinRefresh`, waiters that leave with their context, and a cached set no failure loses, held by `specs/jwks-fetch` |
| [0029](../adr/0029-shutdown-drains-and-then-closes.md) | a WebSocket handshake beside a Shutdown, held by `specs/ws-upgrade-shutdown` |
| [0056](../adr/0056-a-session-is-sealed-in-a-cookie-and-changed-by-returning-its-cookie.md) | a `Set` and a refresh beside `RevokeOwner`, held by `specs/session-revoke` |
| [0104](../adr/0104-bites-new-auth-writes-sign-in-and-a-password-reset-as-the-applications-own-code.md) | a password reset beside a sign-in and the making of an API token in the application `bites new -auth` writes, held by `specs/password-reset` |
| [0081](../adr/0081-a-topic-reaches-other-instances-through-a-broker-and-postgres-is-a-module.md) | the life of a Broker and its subscriptions (`Run`, `Close`, a lost connection, a refused subscription or publish, `Deliver`, `Gap`, `Fail`), held by `specs/broker-lifecycle` |
| [0082](../adr/0082-a-postgres-session-store-is-a-module.md), [0093](../adr/0093-redis-and-valkey-stores-are-two-modules-and-every-change-is-one-lua-script.md), [0056](../adr/0056-a-session-is-sealed-in-a-cookie-and-changed-by-returning-its-cookie.md) | a session renewed while its owner is revoked does not survive the revocation, a `DeleteOwner` against a `Renew`, a `Save` and a `Touch` on two instances of `pg/session` or `redis/session`, held by `specs/session-store-revoke` |
| [0105](../adr/0105-an-application-cache-and-atomic-locks-are-a-module-over-a-store-memory-postgres-or-redis.md) | one holder inside its lease on a cache lock and a release by token only, held by `specs/cache-lock` |
| [0095](../adr/0095-a-job-queue-in-postgres-is-a-module-whose-jobs-are-claimed-under-a-lease-and-delivered-at-least-once.md) | the job queue whose lease, fence, pause and per-key limit are the first three specs, and `pgjobs-pause-of`, a decision on a queue's pause read with `PauseOf` in the caller's transaction against an operator's Pause |
| [0005](../adr/0005-our-own-http1-engine-with-a-goroutine-per-connection.md) | idle-connection parking, waking, generation filtering, and Linux epoll poller shutdown (`conn.park`, `conn.wake`, `poller.loop`, `poller.close`), held by `specs/poller-park` |
| [0032](../adr/0032-four-first-party-middleware.md), [0049](../adr/0049-errors-are-found-with-errors-as-and-timeouts-wait.md) | `bites.Timeout` pooled timers and late-success handling beside the engine's `Limits.HandlerTimeout` watchdog (`SetDue`, `EndDue`, `Expire`, `dueWake`), held by `specs/handler-timeout` |
| [0022](../adr/0022-middleware-sees-a-request-view-and-returns-a-response-value.md) | a middleware that runs `next.Call` on another goroutine and returns first, against the pooled state the next request takes (`Next.Call`, `chainRun.serveLayer`), held by `specs/middleware-call` |
| [0044](../adr/0044-the-body-type-decides-how-a-body-is-read.md) | a handler that returns while a goroutine it started reads the body (`Multipart.start`, `lockKick`, `finishUpload`): where the next request starts, and an answer that never waits for that read, held by `specs/upload-close` |
| [0079](../adr/0079-services-start-after-the-app-binds-and-stop-in-reverse-around-shutdown.md) | Component start and shutdown (`beginComponents`, `runStarts`, `beforeShutdown`, `stopServices`), held by `specs/app-shutdown` |
| [0122](../adr/0122-sqlite-is-a-module-of-its-own-with-pgs-shape-over-database-sql-and-modernc.md) | `sqlite/jobs` and `sqlite.Pool.Migrate`, held by `specs/sqlitejobs-lease`, `sqlitejobs-pause`, `sqlitejobs-limit` and `sqlite-migrate-run`; their conformance runs on a file in `t.TempDir()`, and five guards of the `pg` specs have no counterpart, nor has `pgjobs-pause-of`, since SQLite's one write lock does the waiting a `pg` statement asks for |

## Open questions

- **The rules of the core that several actors keep and that have no spec yet**, in the order they are modelled: a Topic's delivery across instances through a `Broker` (the life of one Broker and its subscriptions is `specs/broker-lifecycle`; delivery between two is not modelled), a socket's send queue against its close, then the stores of the modules (`pg/ratelimit`, `redis/ratelimit`, `pg/notify`, `natsbroker`, `redis/broker`). Component start and shutdown (`specs/app-shutdown`), handler timeouts and the engine deadline watchdog (`specs/handler-timeout`), and Linux idle-connection parking (`specs/poller-park`) now have theirs. The `Idempotency` key and the `limit.Concurrency` have theirs (2026-12-03). `specs/cron-joblock` was written for `Cron` with a `JobLock` and retired the day the job lock was removed: what remains of `Cron` is one job on one instance (serial runs, a skipped occurrence, a clock that moves, a stop), whose actors are a timer, a run and a Stop under one mutex and are held by the tests of `cron_test.go`, and the rule several instances keep for a schedule is `pg/jobs` `Kind.Cron`'s, held by the `pg/jobs` specs ([ADR 0092](../adr/0092-a-cron-schedule-is-a-service-read-in-a-given-zone-and-one-that-must-run-once-across-instances-is-a-pgjobs-kind-cron.md)).
- **A guard inside one locked section of the core** is held by a test inside the core, since the specs module reaches only what the core exports: five plants of the limiter are.
- **The conformance of `Queue.Work` drives no heartbeat**; the heartbeat is checked by the model only.
- **CI**: `.github/workflows/ci.yml` runs the core, every module from its folder (in the workspace and with `GOWORK=off`) and `go vet`, `go test` (with and without `-race`) and every folder's mutations in `specs/`, with Postgres, Redis and NATS services. The core job also runs an S3 store, and the `modules/redis` job a one-node Redis Cluster. On a push to `master` the drift check compares with the commit before the push. Every action, image and tool is at a fixed version. A test that needs a service skips, saying what to set, and fails instead when `CI` is set, so a green run cannot have tested no store. The output of a change to a spec's code is still quoted in the change.
