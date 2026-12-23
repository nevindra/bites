# Specs

The TLA+ specs of bites and the tooling that holds them to the code ([ADR 0096](../docs/adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md), design page [Specs](../docs/design/specs.md)). This folder is a Go module of its own, so the core's `go test ./...` never builds it.

| Folder | Rule | Kept by |
|---|---|---|
| [`pgjobs-lease`](pgjobs-lease/README.md) | a job claimed under a lease, a handler's writes fenced or completed in its transaction, the end of an attempt guarded by its claim | runs of one job, the rescue, the heartbeat |
| [`pgjobs-pause`](pgjobs-pause/README.md) | once a `Pause` has committed, through the pool or the caller's transaction, no claim of the queue commits a job | claim statements of every instance, a Pause |
| [`pgjobs-pause-of`](pgjobs-pause-of/README.md) | a Pause or Resume decided on a `PauseOf` read in the caller's transaction commits only while the pause is still what it read, so an operator's Pause is never undone by a decision taken before it | the caller's transaction, an operator's Pause |
| [`pgjobs-limit`](pgjobs-limit/README.md) | no more jobs of one limit key run than the kind's limit | claim transactions of every instance |
| [`sqlitejobs-lease`](sqlitejobs-lease/README.md) | `pgjobs-lease`'s rule on SQLite: a job claimed under a lease, a handler's writes fenced or completed in its transaction, the end of an attempt guarded by its claim, a Cancel that never changes a finished job | runs of one job in one or two processes on the file, the rescue, the heartbeat, the database's one write lock |
| [`sqlitejobs-pause`](sqlitejobs-pause/README.md) | once `Pause` returns no claim of the queue commits a job until `Resume` | the claims of every process on the file, Pause and Resume |
| [`sqlitejobs-limit`](sqlitejobs-limit/README.md) | no more jobs of one limit key run than the kind's limit, a batch included | the claim transactions of every process on the file |
| [`pgmigrate-run`](pgmigrate-run/README.md) | instances that start together apply each version once and none fails on another's work | the `pg/migrate.Run` of every instance |
| [`sqlite-migrate-run`](sqlite-migrate-run/README.md) | processes that start together on one SQLite file apply each version once and none fails on another's work, a new file turned to WAL included | the `sqlite.Pool.Migrate` of every process, the database's one write lock, the file's lock while it becomes WAL |
| [`sqlite-writer-turn`](sqlite-writer-turn/README.md) | one goroutine at a time holds the SQLite pool's writer connection, and the turn is always given back however the write ends | the callers of `sqlite.Pool` writes and transactions, their contexts, `BusyTimeout`, `Close` |
| [`idempotency`](idempotency/README.md) | a write sent again with the same key is answered with the first answer and the handler's work is done once | the requests that carry one key, on one instance or on two sharing `pg/idempotency` or `redis/idempotency`, the store's entry and the token of its claim, time, eviction and a store that fails |
| [`concurrency-limiter`](concurrency-limiter/README.md) | at most Limit requests run behind a `limit.Concurrency`, no slot is lost to a hand-off, a timer or a context that ends, and every request that arrived runs or ends | requests, the waiters' timers, a context that ends, a release, Shutdown |
| [`jwks-fetch`](jwks-fetch/README.md) | one fetch of a JSON Web Key Set runs at a time and none inside `MinRefresh`, a waiting lookup leaves when its context ends, a cached set is never lost and no cached kid is answered unknown | the lookups of one `jwt.JWKS` source, its background refresh, the endpoint, time |
| [`ws-send-budget`](ws-send-budget/README.md) | the app's send budget is never passed, the socket or event reader holding the most is the one closed when a frame is refused, and no client address holds more than `MaxSocketsPerAddr` sockets | the senders and flushers of every socket and event reader, the upgrades of one address |
| [`topic-membership`](topic-membership/README.md) | a socket keeps an entry for a topic only while it is in it, an ended socket is in none, a socket that joined is in a topic that listens to the broker, and a key a `Listen` function holds is retried after its subscription ends | the callers of `Subscribe` and `Unsubscribe`, the socket's end, a `Listen` function, the broker ending the subscription, the retry's timer |
| [`topic-order`](topic-order/README.md) | messages published at once to one key reach every socket and event reader of the instance in one order | the goroutines that publish to the key, the workers that queue one message on its sockets |
| [`ws-upgrade-shutdown`](ws-upgrade-shutdown/README.md) | a socket whose client could read the 101 is in the count of a Shutdown, and every socket that opens is told to go | the goroutines of the handshakes, Shutdown's walk |
| [`broker-lifecycle`](broker-lifecycle/README.md) | a Broker that ended or was refused holds no subscription open, no `Fail` runs beside a `Deliver`, a gap is told between the payloads of the two connections, and a refused publish neither returns success nor waits for a report already made | the goroutine of `Run`, a `Close`, the subscribers, the deliveries and gaps of one Broker, the server that may refuse |
| [`session-store-revoke`](session-store-revoke/README.md) | a session renewed while its owner is revoked does not survive the revocation, a `Renew` from a revoked session writes nothing and a `Touch` brings nothing back | the requests of every instance sharing `pg/session` or `redis/session` |
| [`cache-lock`](cache-lock/README.md) | one instance is inside its lease on a cache lock, a Release never removes and an Extend never extends another holder's lock, an Extend never brings back a lock that ended, a lost lock is reported as `ErrLockLost` | the instances sharing a Store, the ttl, the clock |
| [`cache-fill`](cache-fill/README.md) | a value a `Remember` computed before a `Set` or a `Forget` of its key is not left in a Store the instances share | the writers of the key, the runs of `Remember` on every instance, the note a writer leaves |
| [`password-reset`](password-reset/README.md) | once a password reset of the application `bites new -auth` writes committed, no session or API token made with the old password lets a request in | the sign-in, the request that makes a token and the reset of one account |
| [`session-revoke`](session-revoke/README.md) | once `RevokeOwner` returned no request that loaded a session before it leaves a row, and a refresh never sends the cookie of an ended session | a request that `Set`s and calls `RevokeOthers`, a request that only slides the session, `RevokeOwner`, the store |
| [`app-shutdown`](app-shutdown/README.md) | Shutdown never deadlocks with a failing `Start`, every started Component is stopped once, no unstarted Component is stopped, `stopServices` runs in reverse registration order, and no `Stop` runs beside a `Drain` | the Starter (`beginComponents`/`runStarts`), the Stopper (`beforeShutdown`/`startDrains`/`stopServices`), each `Drain` |
| [`handler-timeout`](handler-timeout/README.md) | a stale `Timeout` timer callback never cancels a reused request, late successes are kept, the engine watchdog ignores external `Timeout` deadlines, `Expire` and `EndDue` agree on cancellation, and no active deadline is stranded | the handler goroutine, the pooled `deadline` timer, the engine watchdog (`SetDue`/`EndDue`/`dueWake`/`Expire`) |
| [`middleware-call`](middleware-call/README.md) | a `next.Call` runs the rest of the chain only for its own request, one at a time, and the request's pooled state is not given back while one runs | the goroutines a middleware calls next on, the middleware's return, the next request on the same pooled state |
| [`upload-close`](upload-close/README.md) | a connection that carries on after an upload starts the next request exactly after the body, and the answer never waits for a read a goroutine left behind | a goroutine the handler left reading the body, the connection's goroutine after the handler returned |
| [`poller-park`](poller-park/README.md) | at most one goroutine owns a connection, no wake during epoll registration is lost, stale generation events are dropped, and `EpollCtl` never runs on a closed `epfd` | the connection owner (`park`/`resume`), `poller.loop`, external wakers (idle timer, Shutdown), `poller.close` |

`cron-joblock` is retired (2026-12-03): it modelled `job.Cron` against a shared `JobLock`, which was removed before the first tag. What is left of `Cron` is one job on one instance, held by its tests in `cron_test.go`, and a schedule shared by instances is `pg/jobs` `Kind.Cron`, held by the `pg/jobs` specs ([design](../docs/design/specs.md)).

## Running them

```sh
curl -fsSL https://raw.githubusercontent.com/nevindra/tlz/v0.6.0/install.sh | TLZ_VERSION=0.6.0 sh  # once: tlz (https://github.com/nevindra/tlz), the release CI installs
go test ./...                                            # folders, configurations, plants, drift
BITES_PG_URL=postgres://postgres:pg@127.0.0.1:55433/postgres go test ./...   # and the conformance against Postgres
BITES_PG_URL=... go run ./cmd/mutate pgjobs-lease pgjobs-pause pgjobs-pause-of pgjobs-limit pgmigrate-run   # every planted bug fails its test
go run ./cmd/mutate concurrency-limiter ws-send-budget topic-membership topic-order ws-upgrade-shutdown jwks-fetch session-revoke app-shutdown handler-timeout middleware-call upload-close poller-park cache-fill   # the specs of the core, no Postgres needed
go run ./cmd/mutate sqlitejobs-lease sqlitejobs-pause sqlitejobs-limit sqlite-migrate-run sqlite-writer-turn   # SQLite files in t.TempDir(), no server needed
BITES_PG_URL=... go run ./cmd/mutate password-reset   # writes the application of bites new -auth and runs it
BITES_PG_URL=... BITES_REDIS_URL=... go run ./cmd/mutate idempotency session-store-revoke cache-lock   # shared stores on Postgres and Redis
BITES_PG_URL=... BITES_NATS_URL=... go run ./cmd/mutate broker-lifecycle   # pg/notify and natsbroker
go test -run Configuration . -specs.all                  # the configurations of tier full too
```

A mutation is caught only when its test passed on the code as it is and then fails with the bug back by an assertion of its own, in the test `mutations.json` names or a subtest of it. A test that skips, panics, times out, fails elsewhere or cannot reach a service is reported as `FAIL`, so set the URLs the folder needs.

A Postgres for the conformance: `docker run -d --name bites-pg -e POSTGRES_PASSWORD=pg -p 127.0.0.1:55433:5432 postgres:18`. Results that matched their header are kept in the user cache (`bites-specs`) under the hash of the spec, the configuration and the checker; `BITES_SPECS_NO_CACHE=1` runs everything. The drift check compares with the merge base of `origin/master`, or `BITES_SPECS_BASE`.

## In CI

The `specs` job of `.github/workflows/ci.yml` runs with Postgres, Redis and NATS. It installs tlz at a fixed release and checks its checksum, then runs `go vet`, `go build`, `go test`, `go test -race` and `go run ./cmd/mutate` over every folder that has a `mutations.json`.

For the drift check, a pull request compares with the merge base of `origin/master`. A push to `master` sets `BITES_SPECS_BASE` to the commit the branch was at before the push, since there the merge base is `HEAD` and nothing would differ. When that commit is all zeros or not an ancestor of `HEAD`, it takes the first parent.

## Writing one

1. **The protocol first**: the actors and what each holds, every step and what it writes, the orders that are guaranteed and those that are not, each fact with the function it was read at.
2. **The model, small**: bounds start at two of each; a run past about two minutes gets smaller bounds or `-simulate`. A property is named in the words a person would say (`NoClaimAfterPause`).
3. **Calibration**: a plant for each guard (a constant TRUE in the code), a configuration for each accepted race, and a mutation of the code for each plant in `mutations.json`.
4. **Conformance**: a test that drives the real code through `spectest.PlantedRun` for each plant, records with `spectest.Recorder` what the code's own state says after each step, and checks it with `spectest.Conform`.
5. **The README** with `Last verified against the code: <commit> (<date>)` and ``Sources: `path` (Func, Type.Method)``.
