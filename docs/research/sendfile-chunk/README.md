# sendfile chunks of 64 KiB against 256 KiB

One write deadline covers one `sendfile` call. At 256 KiB a call, the slowest client served was four times faster than the one every other write serves (issue #192). This is what 64 KiB a call costs.

**Run:** `./run.sh` from this folder, on Linux. It builds `main.go` twice from the same tree, once as it is (64 KiB) and once with an overlay of `internal/engine/stream.go` that asks for 256 KiB, serves a 16 MiB file with `FileRoot` over loopback, and runs the two in turn, five times at 1 and at 8 keep-alive connections, five seconds each. The server is pinned to CPUs 2,3,10,11 and the client to 4-7,12-15.

**Taken 2026-12-23** on an AMD Ryzen 7 9700X, Linux 7.3.8, Go 1.27.5, on `aaac696` plus the change of issue #192. No other test run of the repository was going (load average 12 before, 7 after). The output is `result.txt`.

| connections | 64 KiB, median (range) | 256 KiB, median (range) | server CPU for each GiB, 64 against 256 |
|---|---|---|---|
| 1 | 13.7 GiB/s (13.5 to 13.8) | 17.0 GiB/s (16.9 to 17.1) | 48 ms against 40 ms |
| 8 | 39.7 GiB/s (39.5 to 39.8) | 49.8 GiB/s (49.8 to 49.9) | 65 ms against 53 ms |

**What it says:** 64 KiB gives up 20% of the loopback throughput of a large file and costs 8 to 12 ms more server CPU a GiB. Over a network the link is the limit: 10 Gbit/s is 1.16 GiB/s, so the extra CPU there is 1 to 1.5% of one core. A first run beside other test runs spread from 6 to 48 GiB/s and is not kept.
