# argon2id parameters and the cost of a hash

Measured 2026-12-03 on the Ryzen 7 9700X (16 threads), Go 1.27.4, `golang.org/x/crypto` v0.58.0, at commit 629e8f3 plus the working tree of ADR 0100. Pinned with `taskset -c 2,3`, three runs of ten hashes each, one password of 21 bytes, a 16 byte salt, a 32 byte key. The program is `candidates_test.go` here: `cd docs/research/password && taskset -c 2,3 go test -bench . -benchtime=10x -count=3`.

| Parameters | Time per hash (ms, 3 runs) | Memory per hash |
|---|---|---|
| m=19 MiB, t=2, p=1 (OWASP's minimum) | 12.1, 12.2, 13.1 | 19 MiB |
| m=46 MiB, t=1, p=1 (OWASP) | 16.7, 17.0, 17.2 | 46 MiB |
| m=32 MiB, t=3, p=1 | 32.9, 33.4, 33.7 | 32 MiB |
| **m=64 MiB, t=3, p=1 (chosen)** | 70.5, 70.9, 100.3 (the spread is one outlier; 20 runs in the module: 70.0 to 72.7) | 64 MiB |
| m=64 MiB, t=3, p=4 (RFC 9106 second recommendation) | 41.2, 41.6, 42.3 | 64 MiB, on 4 cores |

The module's own `go test -bench . -benchtime=20x -count=5` (`taskset -c 2,3`): `Hash` 70.0 to 72.6 ms, 67.1 MB and 37 allocations a call; `Check` 70.0 to 74.7 ms, 67.1 MB and 36 allocations. Peak heap with 8 hashes running together (`SetConcurrency(8)`, `runtime.ReadMemStats` every 2 ms, three runs): 513 MiB, which is 8 x 64 MiB.

The hostile ceiling: a stored hash with m=128 MiB, t=8, p=16 took 220 ms on 2 pinned CPUs, and with p=1 about 410 ms (three runs each: 220, 220, 220 and 406, 413, 408), each holding 128 MiB.
