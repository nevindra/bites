# The readable-API overhaul against its before

Did waves 1 to 5 of [the readable API](../api-redesign/readable/waves.md) move a guarded axis of [ADR 0003](../../adr/0003-the-trade-budget.md)? This is 6A: the before built from 7f6480f and the after from HEAD (cdbb7ab), measured by one method, on one machine, in one session, interleaved.

**Verdict.** No guarded number rose. Allocations per request: 2 for a typed JSON POST, 304 B, and 1 for a WebSocket echo are the same before and after, and every other row of the table is the same except the ones that fell (a 403 from a policy or a handler 6 to 3, a refusal by a `Concurrency` or a 503 from a middleware 5 to 2, a `StatusError` 5 to 2, a session read 6 to 5 and a read and `Set` 18 to 13). Memory per idle connection, heap plus stack: 917 to 914 B for a connection and 1,641 to 1,641 B for a WebSocket, unchanged. Throughput and p99 of the reference workload are unchanged inside the spread, and the server's CPU per request is within 2% on every route. Two ADR 0003 rows were edited (the policy denial and the `Concurrency` refusal, both lower). What did rise is not guarded and has no established cause: the binary by about 3%, and the server's peak and fixed RSS by 0.5 to 1 MB under load and by about 8 MB for a server holding WebSockets (below).

## Machine, commits, load

- **Machine:** Intel Xeon Processor (Cascadelake), 4 vCPUs on KVM, one thread a core (`lscpu -e`: CPUs 0 to 3, one core each), 7.7 GB RAM, Linux 7.0.0-30-generic, Go 1.27.4 linux/amd64. It is not the machine of [the before](../readable-before/report.md) (a Ryzen 7 9700X, 16 threads): that report's throughput and p99 are not comparable with anything here, and none is compared. The before in this report is a new one, built in this session.
- **Commits:** the before is a `git worktree` of 7f6480f, nothing edited; the after is the main checkout at cdbb7ab, clean. The harness scripts and the client are HEAD's for both (`bench/client`, `bench/common`, `bench/wsclient` and the scripts are identical in the two trees: `git diff 7f6480f HEAD -- bench` touches only `servers/bites/main.go` and `servers/ws-bites/main.go`, the two servers' registration lines for the new API). So only the server binary differs: each side's own `servers/bites` and `servers/ws-bites` were built from its own tree. `versions.json` in the raw results names cdbb7ab for both for that reason (it reads the checkout the script lives in); the before binaries are 7f6480f. The before's stripped sizes (10,293,511 B and 9,871,623 B) are byte for byte those of the earlier before report, which says the build is reproducible.
- **Dates:** 2026-12-05, 02:31 to 03:14 (UTC+7).
- **Method** ([CLAUDE.md, Measuring](../../../CLAUDE.md#measuring)): `bench/run.sh` and `bench/ws-run.sh` unchanged, with `SRV_CPUS=0,1 CLI_CPUS=2,3` (the server on two cores, the client on the other two), `SKIP_BUILD=1` and `BENCH_CACHE` pointing at each side's binaries. Client connections bound to 127.0.0.2 to 127.0.0.5 in turn by the client itself. A fresh server a run. One driver (`bench/result/readable/drive.sh`) ran every experiment of a round for both sides before the next experiment, alternating which side goes first (round 1 before first, round 2 after first, round 3 before first), three rounds, `http` then `ws`. Idle memory is the marginal cost from 10,000 to 20,000 connections after a 5 s settle; 20,000 connections fit this machine (0 failed connections on either side), so no smaller step was needed for the harness numbers. Binaries and the build cache stayed outside the repository.
- **Load.** Nothing else ran on the machine during the runs. `/proc/loadavg` (1 minute), sampled every 10 s in `bench/result/readable/load-http.log` and `load-ws.log`: 1.6 to 3.6 during the HTTP runs and 2.0 to 3.9 during the WebSocket runs, on 4 vCPUs. That is the harness itself (the server and the client keep four cores busy), not another tenant.
- **A caution on the throughput rows.** At 80,000 requests a second the server uses about 1.56 of its two cores (requests a second times server CPU per request; the same 1.56 before and after), and the 10 ms `/block` route shows a p50 of 20 ms, so the client, which has two cores, is a large share of what is measured. The req/s and latency rows can therefore hide a modest server regression on this machine. The server CPU a request is measured on the server's own `utime + stime` and does not have that problem: it is the row to trust, and it is within 2% (mostly under 1%) on every route.
- **"Ranges apart" is a flag, not a finding.** With three runs a side, two identical distributions have ranges that do not overlap about one time in ten. The tables below call two sides *unchanged* when the ranges of their three runs overlap, and mark the others; `bench/result/readable/analysis-compare.txt` (built by [`compare.py`](compare.py)) has every metric. Eight of the 53 comparisons are marked, and none of the eight is a guarded number.

Raw results: `bench/result/readable/` (`http-before/`, `http-after/`, `ws-before/`, `ws-after/`, `analysis-*.txt`, `load-*.log`, `idle-tests-gates-*.txt`, `block-stacks/`, `ws-idle-steps/`, `allocs-rerun/`, `programs/`, `wire-*.txt`, the `-v` output of every test gzipped as `tests-<side>-*.gz`, `allocs-logged-<side>.tsv`).

## Allocations per request

The harness: server `runtime.MemStats.Mallocs` delta over 50,000 POSTs on one connection, three runs a side. Typed JSON POST: **2.00 [2.00-2.00]** allocations and **304 B** a request, before and after. WebSocket raw echo of 32 B: **1.00 [1.00-1.00]** a message and 32 B, before and after.

Every test that logs an allocation number was run with `go test -count=1 -v ./...` at the root and in each of the 22 modules, on both trees, with `BITES_PG_URL` and `BITES_REDIS_URL` set (`extract.py` of [the before](../readable-before/extract.py) builds the tsv): 190 logged numbers on the before, 197 on the after. The before here gives the same numbers as the earlier before's tsv, except where a number is not stable from run to run (the idempotency replay 19 on the Ryzen and 20 to 21 here, the chunked-body ratio 2.65 and 2.72, a 322-B reading of the slab bytes) and the two pg tests that now log because Postgres is up. Rows with a number that is not a whole count, or that varied, were run again, the root, `limit` and `stdhttp` test binaries three times a side, interleaved (`allocs-rerun/`).

Everything the ADR 0003 table gates is the same: the typed JSON POST at 2 and, with its done channel used, 3 (`budget_test.go`); the typed GET 2; the form POST 2, 2 and 3; a list +1; maps 6, 6, 8 and 8; constraint types 2; the first-party middleware, observers, metrics, trace context, services and health probes, uuid and ETag cases, security middleware and providers, gzip, brotli, zstd 2 each (health 1); multipart 3 to 12 and an `Upload` 3, 4 and 6; `Events` 4; a 500 from a handler 7; `Logger` in a handler 14; `File`, `Static` 13, 5, 13, 18, 5 and 7; the idempotency 2, a replay and the first request of a key (in three interleaved runs each, replay 20, 21, 20 before and 20, 22, 21 after, first request 23, 22, 23 before and 22, 22, 22 after: the count wanders by one or two from run to run on both sides, and the after's 22 touches the test's ceiling of 22 for a replay once; the ADR states 19 and 22 from the Ryzen, and 19 was not seen here on either side); WebSocket read 1, `Send` 0, `Publish` 1, 1, 3, 3 and 7 brokered; the jwt Verify 23. The tests that were renamed by the waves (`SignedBy` to `SignedURL`, `BearerAuth` to a Provider of a `BearerCredential`, `AnyAuth` to `AnyOf`, the `Each` loop of an upload removed) log the same numbers under their new names. What changed, with the before measured in this session:

| case | before (7f6480f) | after (HEAD) | how it was measured |
|---|---|---|---|
| a 403 from a handler, and from a policy | 6 and 6 | 3 and 3 | `TestADenialByAPolicyCostsNoMoreThanAForbiddenFromTheHandler`, 3 runs each, no spread |
| a typed POST refused by a `Concurrency`, and a ready 503 from a middleware | 5 and 5 | 2 and 2 | `TestARequestRefusedByAConcurrencyCostsWhatAnErrorAnswerCosts`, 3 runs each, no spread |
| a `StatusError` the handler returned, and the same from the error mapper | 5 and 5 | 2 and 2 | `TestAnErrorMapperCosts...`, 3 runs each, no spread |
| a session read from its cookie, and read and saved | 6 and 18 | 5 and 13 | `TestASessionCostsTheAllocationsADR0056Names`, 3 runs each, no spread; ADR 0003 already states 5 and 13 |
| a new session read, and made with `Set` | the test's own words: 2 and 13 | 3 and 10 | only the after logs them (`TestARouteThatReadsOrSetsItsSession...`, 3 runs); the before figures are those the test prints, not measured here |
| a request waiting in a `Concurrency` backlog, extra over a free slot | 3.5, 3.5, 3.4 | 3.2, 3.6, 3.8 | unchanged: "about 3 to 4 more" |
| a handler error answered 500 | 7 | 7 | unchanged |
| stdhttp bridge, GET with three flushes | 39 | 38 | `TestAMountedRequestAllocationsAreMeasuredAndStated`, 3 runs each, no spread; GET 32 and POST 35 are the same; the row is not budgeted (slow path) |
| otel Observer, the app's allocations a request with the SDK and without an Observer | 63 | 71 | the Observer's own cost, the number ADR 0003 and the module gate, is the same: **+7, +11 and +16** before and after (a no-op provider, the SDK unsampled, sampled). The base moved by 8 because the test counts the in-memory test client's cost as well (`srv.Do`; the test's own comment says "client side included"), and `bitetest.New` was rewritten in wave 3A. That the 8 are the client is my reading of the test, not measured apart |
| a typed GET with flat header fields | not logged | 2 | new test |

The wire answers of the three that fell are the same bytes: a raw TCP request to the same three routes on each tree (`Forbidden("no")`, `NotFound("no such thing")`, `ServiceUnavailable("busy")`) gives the same status line, `Content-Type: application/problem+json`, `Content-Length` and body, with `request_id` and `Date` removed (`wire-before.txt`, `wire-after.txt`). The cause of the fall is not isolated here. `StatusError`'s map of members and its `With` method were replaced by a single `code` string (`problem.go`, wave 2), which is a candidate for the `StatusError` and policy cases; I did not measure it, and the `Concurrency` refusal and a middleware's 503 go through the same answer.

The ADR 0003 rows for a policy denial (6) and a `Concurrency` refusal (5) were therefore stale and are edited with these numbers. The sessions row already had them.

## Memory per idle connection and per idle WebSocket, marginal 10,000 to 20,000 (harness, 3 runs a side, mean [min-max])

| | before | after | verdict |
|---|---|---|---|
| idle HTTP connection, heap + stack B | **917** [909-923] | **914** [906-923] | unchanged |
| idle HTTP connection, RSS B, marginal | 1,495 [1,296-1,717] | 1,708 [1,326-1,937] | not a measure of a connection (see below), unchanged inside the spread |
| idle WebSocket, heap + stack B | **1,641** [1,638-1,644] | **1,641** [1,639-1,644] | unchanged |
| idle WebSocket, RSS B, marginal | 2,450 [2,401-2,493] | 2,356 [2,252-2,544] | unchanged |
| goroutines at 20,000 | 4 | 4 | |
| failed connections | 0 | 0 | |

Heap plus stack is the number the ADR 0003 gates hold (894 B plain, 1,642 B WebSocket in the ADR, gates 1,400 B and 1,800 B), and both agree with it. The HTTP RSS marginal is page noise, as in the earlier before: the heap's address space has been touched by 10,000 connections already. The allocation volume of a connection is the same too: 2,000 to 2,200 B and 18.0 to 18.5 allocations to open and serve one request on a plain connection and about 3,050 B and 29 for a WebSocket, before and after.

The in-process gates (`idle_test.go`, `ws_idle_test.go`, 1,000-connection steps, pinned to two cores, three runs a side interleaved, marginal 1,200 to 2,200 connections, heap plus stack, `idle-tests-gates-*.txt`):

| test | before | after |
|---|---|---|
| plain connection, parked (default) | 915, 906, 906 | 924, 906, 955 |
| plain connection, without parking | 3,159, 3,304, 3,032 | 3,231, 3,121, 3,233 |
| PROXY protocol connection | 986, 986, 986 | 986, 986, 986 |
| TLS connection, parked | 7,602, 7,602, 7,569 | 7,602, 7,602, 7,602 |
| TLS connection, without parking | 11,551, 11,488, 11,554 | 11,490, 11,516, 11,487 |
| WebSocket, parked | 1,514, 1,514, 1,514 | 1,514, 1,514, 1,514 |
| WebSocket, without parking | 3,408, 3,405, 3,406 | 3,404, 3,405, 3,371 |

All the in-process gate tests passed on both sides. The paragraphs of ADR 0003 on idle memory (894, 7,581 and 1,642 B) stay as they are: they are the same numbers.

**RSS of a server holding WebSockets: a fixed step, cause not established.** The process's RSS with 10,000 sockets is 54.6 [53.5-55.7] MB before and 62.6 [61.1-63.5] MB after, and at 20,000 it is 79.1 [78.1-79.7] against 86.1 [85.9-86.5] MB, while the marginal per socket is unchanged, so the difference is a step of about 7 to 8 MB. It is already there at 2,000 sockets (29.1 to 31.8 against 35.5 to 39.6 MB) and at 5,000 (37.9 to 40.0 against 45.1 to 50.7 MB, `ws-idle-steps/`), so it does not grow with the count, and the plain HTTP server shows nothing of it (54.2 against 53.8 MB at 10,000). The live heap does not explain it: heap objects at 10,000 are 17.43 to 17.48 MB before and 17.50 to 17.58 MB after, heap plus stack the same, the allocation volume the same, and the `gctrace` of a 2,000 to 4,000 run is the same line for line within noise (`ws-idle-steps/gctrace-*`); what differs is the memory the Go runtime holds from the system (`sys`), 8 MB higher. Whether that is the collector's headroom, something the upgraded connection or the realtime hook keeps, or the kernel, I did not establish: it is not a guarded number and I stopped there. It deserves one memory-class profile of `ws-bites` at 2,000 sockets before it is called harmless.

## Throughput and p99 of the reference workload (3 runs a side, mean [min-max])

The workload is the harness's stand-in for [ADR 0002](../../adr/0002-the-reference-workload.md): the typed GET and POST of `bench/README.md`, `GET /block` (a handler that sleeps 10 ms, 1,000 connections) and the WebSocket echo, with no Postgres in the loop. 256 connections unless stated; the throughput of this machine is about a tenth of the Ryzen's.

| route | metric | before | after | delta of means |
|---|---|---|---|---|
| GET /users/{id} | req/s | 80,419 [79,966-80,870] | 80,147 [78,647-82,540] | -0.3%, unchanged |
| | server CPU ns/req | 19,420 [19,283-19,624] | 19,480 [19,081-19,697] | +0.3%, unchanged |
| | p50 / p99 us | 2,576 / 11,323 [10,897-11,631] | 2,616 / 10,808 [10,488-11,008] | +1.6% / -4.5%, unchanged |
| | p999 us | 19,112 [18,397-19,543] | 17,213 [16,384-17,996] | -9.9%, ranges apart (lower; not a finding) |
| POST /users/{id}?page&expand, JSON body | req/s | 75,329 [74,261-77,192] | 76,294 [75,452-76,831] | +1.3%, unchanged |
| | server CPU ns/req | 21,329 [21,190-21,564] | 21,310 [20,918-21,612] | -0.1%, unchanged |
| | p50 / p99 us | 2,819 / 11,413 [10,923-11,845] | 2,790 / 11,165 [10,852-11,430] | -1.0% / -2.2%, unchanged |
| | p999 us | 19,268 [19,069-19,568] | 19,134 [18,118-19,962] | -0.7%, unchanged |
| GET /block, 10 ms sleep, 1,000 connections | req/s | 47,547 [46,366-48,158] | 47,608 [46,690-48,619] | +0.1%, unchanged |
| | p50 / p99 us | 19,945 / 39,261 [37,696-41,001] | 19,967 / 38,939 [37,529-39,837] | +0.1% / -0.8%, unchanged |
| | p999 us | 52,012 [45,793-55,919] | 47,074 [44,975-48,890] | -9.5%, unchanged |
| WS raw echo 32 B | msg/s | 80,342 [78,711-81,979] | 78,859 [77,060-81,440] | -1.8%, unchanged |
| | server CPU ns/msg | 17,793 [17,434-18,113] | 17,861 [17,444-18,295] | +0.4%, unchanged |
| | p50 / p99 us | 2,521 / 13,530 [13,278-13,863] | 2,574 / 13,820 [13,198-14,315] | +2.1% / +2.1%, unchanged |
| WS raw echo 4 KiB | msg/s | 37,844 [35,933-40,047] | 38,379 [35,771-41,722] | +1.4%, unchanged |
| | server CPU ns/msg | 34,897 [33,421-36,456] | 35,047 [32,510-37,871] | +0.4%, unchanged |
| | p50 / p99 us | 5,294 / 27,873 [27,256-28,583] | 5,233 / 26,612 [24,777-27,835] | -1.1% / -4.5%, unchanged |
| WS JSON echo 32 B | msg/s | 78,046 [76,385-79,448] | 77,031 [74,867-78,183] | -1.3%, unchanged |
| | server CPU ns/msg | 18,242 [18,048-18,592] | 18,509 [18,308-18,686] | +1.5%, unchanged |
| | p50 / p99 us | 2,596 / 14,271 [14,249-14,301] | 2,630 / 14,427 [14,197-14,883] | +1.3% / +1.1%, unchanged |
| WS JSON echo 4 KiB | msg/s | 32,364 [31,435-32,945] | 31,544 [30,547-32,102] | -2.5%, unchanged |
| | server CPU ns/msg | 41,648 [40,713-43,094] | 42,543 [41,952-43,482] | +2.1%, unchanged |
| | p50 / p99 us | 6,405 / 31,076 [30,009-32,759] | 6,588 / 30,791 [28,973-31,979] | +2.9% / -0.9%, unchanged |

Nothing moved beyond its spread on a metric ADR 0003 allows 10% on, and no mean differs by more than 2.5% on throughput, 4.5% on p99 or 2.1% on server CPU. The ADR's allowance of 10% was not needed. Two notes on method: the GET and POST requests per second were within one another's spread only because the spread is 2 to 5%, so a loss under that on this machine could not be seen in req/s, which is why the CPU row is the one that carries the claim; and the run of block's first pass (the one the earlier before report had to redo) did not fail here: all 10 block runs (6 of the rounds, 4 of the stack-sampler runs) had 0 errors.

**Peak RSS under load**, which ADR 0003 does not guard, rose in the cases where the ranges are apart: GET 21.0 [20.8-21.1] to 21.6 [21.5-21.7] MB (+2.9%), POST 21.4 to 21.9 MB (+2.2%), `/block` with 1,000 blocked handlers 37.3 [37.1-37.5] to 40.7 [40.3-41.4] MB (+9.2%), WebSocket raw echo 32 B 19.5 to 20.6 MB (+5.9%) and JSON echo 32 B 19.5 to 20.4 MB (+4.6%). The `/block` rise is the widest and is partly noise: two more runs of each side with the goroutine-stack sampler (`block-stacks/`) gave 39.0 and 35.1 MB before and 40.0 and 40.1 MB after, with the stack bytes at the peak 9.6 and 7.5 MB before against 9.9 and 9.9 MB after, about 1,015 goroutines in both. The fixed part (0.5 to 1 MB) fits a larger binary and more initialisation and is consistent in every case; I did not find the rest.

**Binary size** (stripped, `-trimpath -ldflags "-s -w"`), recorded as ADR 0003 asks: the HTTP server 10,293,511 to 10,612,999 B (+319,488 B, +3.1%) and the WebSocket server 9,871,623 to 10,154,247 B (+282,624 B, +2.9%).

## The six programs of `docs/research/api-redesign/readable/`

Each copied to `docs/research/api-redesign/zz_scratch_<name>/` (since deleted) with its `//go:build ignore` lines removed, then `GOWORK=off go vet .`, `go test -count=1 -v .` and `go test -count=1 -race -v .`, with `BITES_PG_URL` and `BITES_REDIS_URL` set (output in `bench/result/readable/programs/`):

| program | vet | tests (top-level passed) | `-race` | skipped |
|---|---|---|---|---|
| hello | clean | 5 | pass | 0 |
| crud | clean | 2 | pass | 0 |
| auth | clean | 2 | pass | 0 |
| upload | clean | 4 | pass | 0 |
| realtime | clean | 1 (with its subtests) | pass | 0 |
| jobs | clean | 3 | pass | 0 |

## Test state

At HEAD, `go test -count=1 -v ./...` passed at the root (including `cmd/bites`, whose generated applications build and pass their own tests, plain and `-auth`) and in all 22 modules, exit 0 everywhere. At 7f6480f, with the same environment in the same session, `cmd/bites` `TestANewApplicationFormatsVetsBuildsAndPassesItsOwnTests/with_-auth` failed (the generated application's tests waited 5 s for a response on this machine), as the earlier before had it failing for `/plain`; every other package passed. The first pass of the before's root and `modules/storage` also hit "no space left on device" on `/tmp` (a tmpfs, 94% full of build caches); those two were rerun with the build cache on disk and the logs here are the reruns, so the first pass' log is not kept.

Skipped, and why: the NATS tests (`BITES_NATS_URL` names no server; 14 subtests of `modules/natsbroker`), the three Redis Cluster tests (`BITES_REDIS_CLUSTER_ADDR`), the S3 tests of `modules/storage` (`BITES_S3_URL`), `pgjobs` `PGJOBS_EXPLAIN`, and the TypeScript check of the generated client (`tsc` not installed). None logs an allocation number, so none of them could move a guarded one; the NATS broker's brokered `Publish` row (7 allocations) is held by a test in the root package that does pass.

## What was not measured

- Throughput and p99 against the before's Ryzen numbers: the machine differs, so only the same-session before is used.
- The TLS and PROXY-protocol variants of the harness (`TLS=1`, `BITES_VARIANT`): neither was part of the before's run, and the in-process idle gates for both passed and are the same.
- The server's CPU per request on a machine where the client is not a large share: the CPU-per-request row stands in for it.
- The cause of the peak and fixed RSS rises and of the error answers' fall in allocations.

## To rerun

```
export PATH=/root/sdk/go1.27.4/bin:$PATH
git worktree add --detach <scratch>/before 7f6480f
# build servers/bites, servers/ws-bites, client, wsclient of each tree into <cache>-before/bin and <cache>-after/bin
cd bench && ulimit -n 524288
# for each round and experiment, both trees, alternating which goes first:
SRV_CPUS=0,1 CLI_CPUS=2,3 SKIP_BUILD=1 SERVERS=bites ROUNDS=1 BENCH_CACHE=<cache>-<side> OUT=<tmp> EXPS=<exp> ./run.sh   # or ws-run.sh
python3 -I ../docs/research/readable-after/compare.py result/readable
```

`bench/result/readable/drive.sh` is the driver that was used and `tests.sh` the test runner; both name this session's scratch directory in their first lines.
