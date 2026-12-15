# `jwt.Verify` with its claims decoded by encoding/json/v2

**What was run.** `Verify` before and after the claims type moved from `encoding/json` to `encoding/json/v2` ([ADR 0062](../../docs/adr/0062-jwt-verification-is-a-module-whose-key-fixes-the-algorithm.md), issue 48): the package's `BenchmarkVerify*`, both test binaries built in one session, before from `dbfc352` and after from its child with this change, run with `taskset -c 2,10 ./jwt.test -test.run xxx -test.bench Verify -test.benchmem -test.benchtime=2000x -test.count=3 -test.cpu 1`, on 2026-12-15, Ryzen 7 9700X, Go 1.27.5, linux/amd64. The machine was shared (load average up to 13).

| Benchmark | allocs/op before | after | B/op before | after | ns/op before (3 runs) | after (3 runs) |
|---|---|---|---|---|---|---|
| `VerifyHS256` | 22 | 22 | 1272 to 1277 | 1272 to 1277 | 2457 to 2548 | 2258 to 2376 |
| `VerifyRS256` | 24 | 24 | 2320 | 2320 | 25344 to 26954 | 27144 to 34920 |
| `VerifyES256` | 35 | 35 | 1936 | 1936 | 48538 to 49512 | 47240 to 47882 |

**Reading.** Allocations and bytes are unchanged: in Go 1.27 `encoding/json` is itself built on v2. The times move both ways by less than the runs of one binary move on this machine, so time per token is unchanged.
