# What recording a sqlite/jobs attempt in a transaction costs

Issue #50 moved `Queue.record` of `modules/sqlite/jobs` from one autocommit statement into `sqlite.WithTx`, so the times it writes are read once the write lock is held. This is the cost of that change.

Run on 2026-12-15: Ryzen 7 9700X, go1.27.5, the change on top of `dbfc352`, the database in the test's temporary directory with the default `synchronous=NORMAL`. `before` is the same tree with `modules/sqlite/jobs/service.go` of `dbfc352`. Both binaries were built in one session and run in turn, pinned to one physical core (`taskset -c 2,10`), with other work on the machine (load average 15), so the spread is wide.

```sh
go test -c -o before.test ./jobs/   # in modules/sqlite, then again for after.test
./before.test -test.run '^$' -test.bench 'BenchmarkEnqueueAndWork$' -test.benchtime 3000x -test.benchmem
```

One iteration is an Enqueue, the claim, the handler and the record of one job.

| Round | before µs/op | after µs/op |
|---|---|---|
| 1 | 868 | 835 |
| 2 | 458 | 458 |
| 3 | 456 | 471 |
| 4 | 449 | 446 |
| 5 | 433 | 442 |
| 6 | 431 | 546 |

| Per job | before | after |
|---|---|---|
| allocations | 404 | 433 |
| bytes | 17,650 | 19,337 |

The time is unchanged within the spread: the medians are 452 and 465 µs, 3% apart, with runs of one build from 431 to 868 µs. The 29 allocations and 1.7 KB, the same in all six runs, are the transaction.
