# The before of the readable-API overhaul

What bites measured before wave 1 of [the readable API](../api-redesign/readable/waves.md) changed anything, so that the proof (6A) compares against numbers taken by one method on one machine.

- **Commit:** 7f6480f (a worktree of it, nothing edited in the code), Go 1.27.4 linux/amd64.
- **Machine:** AMD Ryzen 7 9700X (8 cores, 16 threads), Linux 7.2.15-1-omarchy, 2026-12-03, between 22:05 and 22:20 (UTC+7).
- **Method** ([CLAUDE.md, Measuring](../../../CLAUDE.md#measuring)): `bench/run.sh` and `bench/ws-run.sh` unchanged. The server pinned to cores 2,3,10,11 and the client to 4-7,12-15 with `taskset`; client connections bound to 127.0.0.2 to 127.0.0.5 in turn; a fresh server process a run; three rounds, each experiment interleaved with the others inside a round; marginal memory from 10,000 to 20,000 connections after a 5 s settle. Binaries and build caches in a scratchpad outside the repository.
- **Load on the machine.** Other agents ran on it during every run, and none of them is pinned away from the cores above. `/proc/loadavg` (1 minute) sampled every 10 s, in `bench/result/readable-before/load.log`: 3.3 to 8.3 (mean 5.6) during the HTTP runs, 5.1 to 8.1 (mean 6.6) during the WebSocket runs, 2.9 to 4.6 during the block rerun, on 16 threads. Throughput and p99 below are therefore the numbers of a busy machine: use them only against a run taken the same way, and read a margin inside the spread as unchanged. The allocation and memory figures do not depend on load.
- **The reference workload** ([ADR 0002](../../adr/0002-the-reference-workload.md)) is a JSON API whose handlers wait on a database, beside idle WebSockets. The harness stands in for it with the typed routes of `bench/README.md` (a POST with path, query and JSON body; a GET), `GET /block` (a handler that sleeps 10 ms, the stand-in for a Postgres call, 1,000 connections), and the WebSocket echo servers. No Postgres is in the loop.

Raw results: `bench/result/readable-before/` (`http/`, `ws/`, `block-rerun/`, `analysis-*.txt`, the `-v` output of every test, `allocs-logged.tsv`). `extract.py` beside this file builds the tsv.

## Throughput and p99 of the reference workload (3 runs, mean [min-max])

| route | req/s | p50 us | p99 us | p999 us | server CPU ns/req | peak RSS MB |
|---|---|---|---|---|---|---|
| GET /users/{id}, 256 connections | 918,486 [914,401-921,055] | 256 [256-256] | 802 [789-818] | 1,635 [1,474-1,836] | 2,884 | 27.1 |
| POST /users/{id}?page&expand, JSON body, 256 connections | 801,503 [759,367-824,280] | 287 [285-290] | 975 [874-1,164] | 2,700 [1,559-4,813] | 3,427 | 26.9 |
| GET /block (10 ms sleep), 1,000 connections, rerun | 88,854 [85,289-91,246] | 10,982 [10,842-11,118] | 15,374 [12,818-20,398] | 19,252 [13,718-27,069] | n/a | 43.6 (VmHWM 44.1) |

The block run of round 2 in the first pass failed all 1,000 connections (`errors: 1000`, nothing served) and is kept as `http/block-bites-2.json`; it is excluded from the table, and the experiment was rerun alone, three rounds, into `block-rerun/` (the first pass' rounds 1 and 3 gave 89,716 to 90,649 req/s, p99 12,591 to 12,752 us, at a load of 6 to 8 against 3 to 4.5 for the rerun). The block p99 spread is wide because the p99 of a 10 ms sleep under 1,000 connections moves with the scheduler and the load; treat 12.6 to 20.4 ms as the band.

## Allocations per request

Server `runtime.MemStats.Mallocs` delta over 50,000 POSTs on one connection (the harness): **2.00 [2.00-2.00]** allocations and **304 B** a request, three runs. WebSocket raw echo of 32 B: **1.00 [1.00-1.00]** a message, 32 B.

Every test that logs an allocation number was run with `go test -count=1 -v ./...` at the root and in every module (`bench/result/readable-before/tests-*-v.txt`); 188 logged numbers are in `allocs-logged.tsv` (module, test, file:line, text). The ones the ADR 0003 table gates:

| case | allocations |
|---|---|
| typed JSON POST (path, query, body, JSON answer), Done not called | 2 |
| the same, Done called over loopback TCP (the slab, the context, its done channel) | 3 (`budget_test.go:227`); `:214`, the epoll-watcher variant, logs 2, and the memconn helper goroutine variant logs 4 |
| typed GET, no body | 2 |
| form POST: plain / percent escapes / one list | 2 / 2 / 3 |
| each list a request fills | +1 (none sent: 2, one list: 3, two: 4) |
| constraint types, Validate returning nil / own types with Length, Range, Check | 2 / 2 |
| Check fails in the body / Validate fails with one Invalid | 4 / 3 |
| one route, three route, one app, app+group+route middleware; Use, UseEach variants | 2 each |
| a 404 behind app middleware | 2 |
| RequestID, CORS, Timeout, AccessLog (alone) | 2 each; RequestID with AccessLog, or all four with a JSON log: 3 |
| Observer (one, three, behind RequestID, real clock) | 2 |
| `/livez`, `/readyz` | 1 |
| traceparent in and out, Metrics | 2 |
| uuid.UUID or ULID in the path, query, body | 2 (a list of Items/Format/uuid: 3) |
| ETag cases (OK, 304, made from the body, Created+Location, PUT with If-Match) | 2 each |
| policies (Public, none, reading the User, three) | 2; a 403 from a policy or a handler: 6 |
| security: trusted proxies, PublicHost, SecurityHeaders, BearerAuth, CSRF, APIKeyAuth, AnyAuth, CustomAuth | 2 each; PublicURL: 3 |
| a session read from its cookie / read and saved | 6 / 18 |
| signed route; Sign(); Seal / Open | 2; 10; 8 / 3 |
| Rate (every variant), Concurrency with a free slot, beside Cron, Service, multipart Form, over PROXY protocol | 2 each |
| Concurrency refusal / a 503 from a middleware | 5 / 5 |
| idempotency: no key / replay / first request of each key | 2 / 19 / 22 |
| multipart: no part / one / three parts | 3 / 4 / 6 |
| multipart Form: text only / one 1 KiB file / two / 100 KiB / 300 KiB spilled | 3 / 5 / 8 / 5 / 12 |
| Events[string] stream, 0, 1 or 100 events | 4 |
| a handler error answered 500 / StatusError / the mapper | 7 / 5 / 5 |
| Logger in the handler, with the request id | 14 |
| File (os.Root) / 304 / 206; br twin | 13 / 5 / 13; 18 |
| Static embed.FS, no twin / br twin | 5 / 7 |
| query map of 1, 8, 9, 100 members | 6, 6, 8, 8 |
| gzip (on, off, identity, under MinSize), brotli and zstd 4 KiB answer | 2 each |
| WebSocket OnMessage read / Send / Publish (1, 10, 100, 300 subscribers) / brokered Publish | 1 / 0 / 1, 1, 3, 3 / 7 |
| stdhttp bridge: GET / POST 1 KiB / three flushes; a typed GET through Handler | 32 / 35 / 39; 64 |
| otel Observer over no Observer (63): no-op provider +7, SDK unsampled +11, sampled +16 | 70, 74, 79 |
| jwt HS256 Verify | 23 |

Not exercised in this run: `modules/pg` and the other modules that need a Postgres, Redis or NATS ran with their tests skipped (no `BITES_PG_URL` and no servers), so their allocation tests, if any, did not log. The pg module's `allocs_test.go` is therefore not part of this before.

Test state at 7f6480f: every package passed except `cmd/bites` `TestANewApplicationFormatsVetsBuildsAndPassesItsOwnTests/plain` (the generated plain application fails its own format, vet, build or test step in this worktree; `/with_-auth` passed). It is unrelated to any number here and is the state the overhaul starts from; the log is `tests-root-v.txt.gz` at line 9036. All module test runs exited 0.

## Memory per idle connection, marginal 10,000 to 20,000, each served one request

| | heap+stack B (3 runs) | RSS B (3 runs) | goroutines at 20,000 |
|---|---|---|---|
| idle HTTP connection (`bench/run.sh idle`) | **931 [927-934]** | 276 [25-539] | 4 |
| idle WebSocket, echoed one message (`ws-run.sh wsidle`) | **1,660 [1,649-1,668]** | **2,878 [2,751-2,943]** | 4 |

Heap plus stack is the number the ADR 0003 gates hold and is the one to compare; it agrees with the ADR (894 B plain, 1,642 B WebSocket). The HTTP RSS marginal is not a measurement of a connection: the Go heap had grown to about 164 MB of address space at 10,000 connections (RSS 170 to 174 MB at 10,000 against 19 MB empty), so the second 10,000 added almost no resident pages, and 25 to 539 B is page noise. Quote the WebSocket RSS (the heap had not yet been touched that far there: RSS 140 to 142 MB at 10,000, 169 to 171 MB at 20,000) and the heap-plus-stack figure for both; do not use the HTTP RSS marginal as the before.

The in-process idle tests (`idle_test.go`, `ws_idle_test.go`, 1,000-connection steps from 200 to 2,200, run three times pinned to the server cores, `idle-tests-gates.txt`), marginal 1,200 to 2,200 connections, heap plus stack:

| test | parked (default) | without parking |
|---|---|---|
| plain connection | 916, 981, 995 | 3,211, 3,234, 3,280 |
| PROXY protocol connection | 986, 1,019, 986 | n/a |
| TLS connection | 7,602, 7,602, 7,602 | 11,521, 11,529, 11,530 |
| WebSocket | 1,153, 1,547, 1,547 | 3,381, 3,375, 3,381 |

(The 200-to-1,200 step is noisier, 333 to 1,547 for WebSocket, and is not the number.)

## WebSocket load (3 runs, mean [min-max])

| case | msg/s | p50 us | p99 us | p999 us | server CPU ns/msg |
|---|---|---|---|---|---|
| raw echo 32 B, 256 sockets | 968,319 [859,787-1,027,760] | 220 [217-226] | 1,273 [865-2,058] | 4,263 [2,992-6,711] | 2,194 |
| raw echo 4 KiB | 615,782 [603,068-624,591] | 342 [341-344] | 1,651 [1,532-1,814] | 3,241 [3,193-3,293] | 4,511 |
| JSON echo 32 B (decoded into a struct, sent back) | 957,083 [852,811-1,014,359] | 226 [223-231] | 1,218 [796-2,031] | 4,284 [3,207-6,350] | 2,308 |
| JSON echo 4 KiB | 464,682 [462,489-467,968] | 470 [468-472] | 1,961 [1,841-2,061] | 3,872 [3,288-4,713] | 6,536 |

The 32 B cases have a spread of about 17% in throughput and a p99 that doubles between runs: with load 5 to 8 on the machine, a margin under 20% on them is "unchanged". The 4 KiB cases are tighter (about 4%).

Binary sizes (stripped): HTTP server 10,293,511 B, WebSocket server 9,871,623 B.

## To rerun

```
cd bench
ulimit -n 524288
SERVERS=bites EXPS="allocs get post block idle" ROUNDS=3 OUT=<dir>/http ./run.sh
SERVERS=bites ROUNDS=3 OUT=<dir>/ws ./ws-run.sh
python3 -I analyze.py <dir>/http; python3 -I analyze.py <dir>/ws
go test -count=1 -v ./... > tests-root-v.txt.gz   # and each module
python3 -I docs/research/readable-before/extract.py tests-*-v.txt
```

Set `BENCH_CACHE` to a directory outside the repository. `extract.py` expects the file names `tests-<module>-v.txt` for its labels.
