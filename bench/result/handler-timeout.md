# The default handler timeout on the typed JSON reference workload

What `Limits.HandlerTimeout` (30 s by default, [ADR 0024](../../docs/adr/0024-limits-are-on-by-default.md), [ADR 0032](../../docs/adr/0032-four-first-party-middleware.md)) costs: every typed route that states no `Timeout` runs the `Timeout` middleware, so a route with no middleware now has a chain of one. Measured for the row "Default handler timeout" of [ADR 0003](../../docs/adr/0003-the-trade-budget.md).

## What was run

- **Machine:** AMD Ryzen 7 9700X, Linux 7.2.15-1-omarchy, Go 1.27.4, on 2026-12-06.
- **Before:** commit `27d03d0` (no default timeout), extracted with `git archive 27d03d0 | tar -x -C ~/.cache/bites-bench/before` and built with `GOWORK=off`.
- **After:** the working tree on top of `27d03d0` (uncommitted, the default timeout built), built with the workspace.
- **Same session, same flags:** `go build -trimpath -ldflags "-s -w" ./servers/bites` for both, binaries in `~/.cache/bites-bench/cbefore/bin` and `cafter/bin`. The bench server `bench/servers/bites/main.go` sets no `Limits` and no variant by default, so both run the default app and the after really has the default timeout on both routes. It was not changed.
- **Harness:** `bench/run.sh` as it is, one round at a time: `SKIP_BUILD=1 BENCH_CACHE=<cache of the side> SERVERS=bites EXPS="allocs get post" ROUNDS=1 OUT=<dir>`. Server pinned to cores 2,3,10,11, client to 4-7,12-15, 256 connections spread over 127.0.0.2 to 127.0.0.5, 3 s warm-up and 10 s window, a fresh server process per run.
- **Interleaving:** five rounds, the order of the two sides alternating (before first in rounds 1, 3, 5; after first in rounds 2 and 4).
- **Workloads:** `GET /users/7` and `POST /users/7?page=2&expand=true` with the 3-field JSON body of [bench/README.md](../README.md), and the allocations of 50,000 POSTs on one connection.

## Throughput, latency and CPU

Five runs each, in round order. Mean, and the spread as min to max.

| workload | metric | before | after | change |
|---|---|---|---|---|
| GET | req/s | 953,909 (951,996 to 956,368) | 886,414 (885,198 to 887,436) | **-7.1%** |
| GET | p50 us | 249 (248 to 249) | 268 (267 to 269) | +7.8% |
| GET | p99 us | 738 (732 to 742) | 771 (767 to 774) | **+4.4%** |
| GET | CPU ns/request | 2,805 (2,796 to 2,817) | 3,118 (3,106 to 3,127) | +11.1% |
| POST | req/s | 850,360 (848,738 to 852,663) | 791,898 (789,790 to 793,198) | **-6.9%** |
| POST | p50 us | 279 (278 to 279) | 297 (297 to 298) | +6.7% |
| POST | p99 us | 823 (811 to 834) | 904 (901 to 907) | **+9.9%** |
| POST | CPU ns/request | 3,320 (3,312 to 3,326) | 3,685 (3,678 to 3,693) | +11.0% |

Per-run values (req/s, p99 us):

| run | GET before | GET after | POST before | POST after |
|---|---|---|---|---|
| 1 | 953,564 / 740 | 887,436 / 774 | 848,738 / 834 | 793,198 / 905 |
| 2 | 956,368 / 732 | 886,541 / 774 | 852,663 / 811 | 793,153 / 904 |
| 3 | 954,881 / 737 | 885,198 / 772 | 849,737 / 824 | 791,298 / 907 |
| 4 | 951,996 / 741 | 887,086 / 767 | 850,858 / 821 | 789,790 / 905 |
| 5 | 952,737 / 742 | 885,811 / 768 | 849,802 / 823 | 792,050 / 901 |

All runs had 0 errors. The two sides do not overlap on any metric, so the change is real; the POST p99 of +9.9% is the figure nearest the 10% line, and its spread (901 to 907 against 811 to 834) puts it between +8.0% and +11.8% run against run, so it is at the line and not safely under it.

## Allocations

Five runs each of 50,000 POSTs on one connection (the harness's `allocs` experiment):

| | allocations a request | bytes a request |
|---|---|---|
| before | 2.003 (2.00278 to 2.00308) | 304.3 (304.3 to 304.4) |
| after | 2.004 (2.00388 to 2.00428) | 432.7 (432.6 to 432.7) |

The count stays at 2. The heap grows by about **128 B a request**: the slab room a request reserves once its route has a middleware chain ([ADR 0003](../../docs/adr/0003-the-trade-budget.md), [ADR 0032](../../docs/adr/0032-four-first-party-middleware.md)). `go test -count=1 -run 'TestATypedJSONPOSTWithPathQueryAndBodyAndAJSONAnswerAllocatesTwice|TestATypedJSONPOSTBehindTheFirstPartyMiddlewareCostsWhatTheTableOfADR0032Says' .` passes at the working tree: 2 allocations with `Timeout` finished in time.

## The idle gates

`go test -count=1 -run TestTheMarginalHeap .` three times at the working tree, all pass. Marginal heap plus stack of a parked idle connection, 1,200 to 2,200 step (gate 1,370 B plain, 1,480 B PROXY protocol), as the test prints it:

| connection | run 1 | run 2 | run 3 |
|---|---|---|---|
| plain, parked | 1,009 | 1,121 | 1,090 |
| PROXY protocol, parked | 481 | 829 | 804 |

The idle connection does not hold a request, so the middleware chain does not touch this axis.

## Reproducing

```
cd bench
C=~/.cache/bites-bench
mkdir -p $C/before $C/cbefore/bin $C/cafter/bin
git archive 27d03d0 | tar -x -C $C/before
(cd $C/before/bench && GOWORK=off go build -trimpath -ldflags "-s -w" -o $C/cbefore/bin/bites ./servers/bites && GOWORK=off go build -trimpath -ldflags "-s -w" -o $C/cbefore/bin/client ./client)
go build -trimpath -ldflags "-s -w" -o $C/cafter/bin/bites ./servers/bites && go build -trimpath -ldflags "-s -w" -o $C/cafter/bin/client ./client
for r in 1 2 3 4 5; do for s in before after; do   # alternate the order each round
  SKIP_BUILD=1 BENCH_CACHE=$C/c$s SERVERS=bites EXPS="allocs get post" ROUNDS=1 OUT=$C/out/$s-r$r ./run.sh
done; done
```
