# What the pgjobs queue costs

The questions, from [ADR 0095](../../adr/0095-a-job-queue-in-postgres-is-a-module-whose-jobs-are-claimed-under-a-lease-and-delivered-at-least-once.md): how fast one instance enqueues and completes jobs, with one worker and with eight, and whether the claim stays an index scan when the table keeps a million completed jobs.

## The runs

Both are in `modules/pgjobs/bench_test.go` and need `BITES_PG_URL`. Machine: AMD Ryzen 7 9700X, Linux, Go 1.27.4, not pinned. Postgres 18.7 in Docker on the same machine, over loopback, started with `fsync=off` and `synchronous_commit=off`, so a commit is cheaper than on a durable server and the figures are the queue's own cost over a fast database, not what a production server gives. The working tree is the one of 2026-11-24 on commit 0bce130, two sessions of three runs each.

- `BenchmarkEnqueue` is one `Kind.Enqueue` through the pool at a time, without and with `Options.Notify` (a second statement, the `pg_notify`).
- `BenchmarkComplete` stores N jobs first, then starts the Service with one queue of 1 or 8 workers and times from the start to the last completion an Observer sees. The handler returns nil at once, so this is the claim, the UPDATE that records each completion and the heartbeat.

```sh
cd modules/pgjobs
BITES_PG_URL=postgres://... go test -run '^$' -bench . -benchtime 3000x -count 3 .
```

## The numbers

The second session, as printed:

```
cpu: AMD Ryzen 7 9700X 8-Core Processor
BenchmarkEnqueue/notify=false-16         	    3000	     28395 ns/op	     35218 jobs/s
BenchmarkEnqueue/notify=false-16         	    3000	     27463 ns/op	     36413 jobs/s
BenchmarkEnqueue/notify=false-16         	    3000	     27767 ns/op	     36014 jobs/s
BenchmarkEnqueue/notify=true-16          	    3000	     46658 ns/op	     21432 jobs/s
BenchmarkEnqueue/notify=true-16          	    3000	     46381 ns/op	     21561 jobs/s
BenchmarkEnqueue/notify=true-16          	    3000	     51263 ns/op	     19507 jobs/s
BenchmarkComplete/workers=1-16           	    3000	     83525 ns/op	     11972 jobs/s
BenchmarkComplete/workers=1-16           	    3000	     89704 ns/op	     11148 jobs/s
BenchmarkComplete/workers=1-16           	    3000	     91505 ns/op	     10928 jobs/s
BenchmarkComplete/workers=8-16           	    3000	     29294 ns/op	     34136 jobs/s
BenchmarkComplete/workers=8-16           	    3000	     26864 ns/op	     37224 jobs/s
BenchmarkComplete/workers=8-16           	    3000	     27969 ns/op	     35754 jobs/s
```

Over both sessions (six runs each):

| What | Per job | Jobs a second |
|---|---|---|
| Enqueue through the pool | 27 to 31 µs | 32,400 to 36,400 |
| Enqueue with the wake-up | 46 to 54 µs | 18,600 to 21,600 |
| Complete, 1 worker | 84 to 92 µs | 10,800 to 12,000 |
| Complete, 8 workers | 27 to 33 µs | 30,000 to 37,200 |

One worker waits for each round trip, so it is bound by latency; eight share a claim statement and overlap their completions, about three times as many. The wake-up costs a second statement, about 20 µs.

## The claim on a million completed jobs

`TestTheClaimQueryIsAnIndexScanOnATableOfAMillionCompletedJobs`, run with `PGJOBS_EXPLAIN=1`, fills a table with 1,000,000 completed and 1,000 available jobs (3.3 s), runs `ANALYZE`, and prints `EXPLAIN (ANALYZE, BUFFERS)` of the claim of ten, the rescue probe and a prune batch, failing when the claim is not an index scan of the claim index. The claim, from the 2026-11-24 run:

```
Update on t_jobs_1396587_1 (actual time=0.085..0.139 rows=10.00 loops=1)
  Buffers: shared hit=128 dirtied=2 written=1
  ->  Nested Loop (actual time=0.040..0.070 rows=10.00 loops=1)
        Buffers: shared hit=56
        ->  HashAggregate (actual time=0.035..0.037 rows=10.00 loops=1)
              Group Key: "ANY_subquery".id
              Buffers: shared hit=16
              ->  Subquery Scan on "ANY_subquery" (actual time=0.025..0.031 rows=10.00 loops=1)
                    ->  Limit (actual time=0.020..0.026 rows=10.00 loops=1)
                          ->  LockRows (actual time=0.020..0.024 rows=10.00 loops=1)
                                Buffers: shared hit=16
                                ->  Index Scan using t_jobs_1396587_1_claim_idx on t_jobs_1396587_1 t_jobs_1396587_1_1 (actual time=0.016..0.018 rows=10.00 loops=1)
                                      Index Cond: ((queue = 'default'::text) AND (run_at <= '2026-11-24 16:16:04.625098+00'::timestamp with time zone))
                                      Filter: ((kind = ANY ('{send}'::text[])) AND (state = 'available'::text))
                                      Buffers: shared hit=6
        ->  Index Scan using t_jobs_1396587_1_pkey on t_jobs_1396587_1 (actual time=0.003..0.003 rows=1.00 loops=10)
              Index Cond: (id = "ANY_subquery".id)
              Buffers: shared hit=40
Planning Time: 0.300 ms
Execution Time: 0.182 ms
```

The claim index is partial on `state = 'available'`, so the million completed rows are not in it: the claim reads 16 shared buffers to find and lock ten jobs, 0.18 ms here and 0.24 ms in the first session. The rescue probe is an index scan of the running index, 0.008 ms. A prune batch is a sequential scan in this table, because the planner sees that half the completed rows match and the first thousand are found in 52 pages, 0.49 ms. `Counts` reads the whole table, 41 to 45 ms over the 1,001,000 rows; `Work` ran the 1,000 available jobs one at a time in 252 to 277 ms.

## What this does not say

- A durable server (`fsync=on`, `synchronous_commit=on`) pays a WAL flush per commit, which on this kind of disk is the larger part of a round trip; the figures here are an upper bound for one instance.
- Several instances share the claim index and contend on the same rows only as `SKIP LOCKED` lets them; the throughput of several instances was not measured.
- A prune on a table where few rows match uses the finished index; only the case above was run.

## The pause, the fence and the versions (2026-12-03)

Run again after `Job.Fence`, `Job.Complete`, `Client.Pause` and the schema's versions were added ([ADR 0095](../../adr/0095-a-job-queue-in-postgres-is-a-module-whose-jobs-are-claimed-under-a-lease-and-delivered-at-least-once.md), revised in place), to see what the claim's new sub-select costs: every claim now reads the queue's row `FOR SHARE`, and the writes that end an attempt check `state = 'running'`. Machine: AMD Ryzen 7 9700X, Linux, Go 1.27.4. Postgres 18.7 in Docker (`postgres:18`) with `fsync=off` and `synchronous_commit=off`, its container pinned to cores 2,3,10,11 and the benchmark to 4-7,12-15. Before is commit c3bdda1 built in a worktree of its own, after is the working tree on top of it, both built in the same session; three rounds, before and after interleaved, `-test.benchtime 3000x`.

```sh
BITES_PG_URL=postgres://... go test -c -o after.test .      # and before.test from c3bdda1
taskset -c 4-7,12-15 ./after.test -test.run '^$' -test.bench 'Enqueue|Complete' -test.benchtime 3000x
```

| Benchmark | Before (3 rounds) | After (3 rounds) | Change |
|---|---|---|---|
| Enqueue, no notify | 39,298 to 39,676 jobs/s | 38,211 to 38,634 jobs/s | -2% to -4%, about the spread |
| Enqueue, with notify | 22,672 to 23,789 jobs/s | 22,805 to 23,471 jobs/s | inside the spread |
| Complete, 1 worker | 13,419 to 14,008 jobs/s | 12,902 to 12,966 jobs/s | -4% to -8% |
| Complete, 8 workers | 35,649 to 37,482 jobs/s | 33,742 to 34,592 jobs/s | -5% to -10% |

The enqueue writes one more column (`concurrency_key`, NULL) and is otherwise the same statement. The completion's loss is the claim's: the sub-select on `<table>_queues` is one more index lookup and row lock per claim statement, which a claim of one job (one worker) pays per job and a claim of eight shares. Not measured here: the claim of a queue with a kind limited per key, measured in the next section; and the plan of the claim on a million completed jobs, which `TestTheClaimQueryIsAnIndexScanOnATableOfAMillionCompletedJobs` checks and was not rerun.

## The claim of a kind limited per key, on a deep backlog (2026-12-03)

A risk review of the per-key limit found its claim slow on a deep backlog: it ranked every due job of the queue with a window function and counted the running jobs of each one's key with a sub-select per row. `limitclaim/` times it. It makes a table with one kind (`MaxRunningPerKey: 1`), puts each of 10 keys at its limit with one running job, enqueues 200,000 due jobs over those keys, and times `Client.Work` (its rescue, then one claim of one job): first with every key at its limit (the claim takes nothing), then with one job of a free key behind the whole backlog (the claim takes it and `Work` claims once more, finding nothing, so two claims). Same machine, Postgres and pinning as the section above; before is the claim of the section above, after is the claim that counts the running jobs once with a `GROUP BY`, leaves a key at its limit out before anything is sorted, and ranks only the first `4 × batch` due jobs of the other keys. Fifteen runs a scenario, three rounds, before and after interleaved, at c3bdda1 plus the working tree.

```sh
cd docs/research/pgjobs/limitclaim
BITES_PG_URL=postgres://... go build -o after .     # before: the same, with pgjobs replaced by a copy of the code before
taskset -c 4-7,12-15 ./after -reps 15
```

| Scenario (median of 15) | Before (3 rounds) | After (3 rounds) |
|---|---|---|
| every key at its limit, 200,000 due | 479 to 547 ms | 75.5 to 76.4 ms |
| one free key behind them (two claims) | 978 to 1,110 ms | 151 to 154 ms |

The worst run of a round was 652 to 801 ms before and 79 to 81 ms after for the first scenario. What is left after is a read of every due job of the queue, filtered against the few running keys: a claim of a queue whose every due job belongs to a full key still reads them all, in about 0.4 µs a job here. A prefix of the claim's order holds each job's rank among all due jobs of its key, since the rank follows the same order, so the limit holds; a prefix filled by one key's jobs gives a batch smaller than the free workers (that key's free places), never an empty one, and the key is left out of the next claim once it is full.

## The claim whose limit holds (2026-12-23)

Issue #202: the claim was `UPDATE ... WHERE state = 'available' AND id IN (SELECT ... LIMIT n FOR UPDATE SKIP LOCKED)`, and with statistics that say few jobs are available Postgres ran the limited select again for each row of an outer scan, so a claim of one took every due job. It is now `WHERE id = ANY(ARRAY(SELECT ... LIMIT n FOR UPDATE SKIP LOCKED))`. Machine: AMD Ryzen 7 9700X, Linux, Go 1.27.5, Postgres 18.7 in Docker over loopback with `fsync=off` and `synchronous_commit=off`, its container not pinned. Before is commit fe014b4, after is the working tree on top of it.

**Stored jobs completed** (`BenchmarkComplete`, 3,000 jobs a run, client pinned to cores 4-7,12-15, six rounds, before and after interleaved, each run started when the machine was under 8% busy, since other work shared it):

| Benchmark | Before (6 rounds) | After (6 rounds) | Change |
|---|---|---|---|
| Complete, 1 worker | 10,754 to 12,802 jobs/s | 11,619 to 13,117 jobs/s | inside the spread |
| Complete, 8 workers | 23,311 to 32,169 jobs/s | 27,679 to 34,729 jobs/s | inside the spread |

The figures of the sections above were not taken with the plan that broke the limit: on a table that holds only due jobs, a claim of one or of eight in the old form took all of 300, and took its one or eight of 1,000, 3,000 and 10,000.

**One claim of ten** beside 50,000 completed jobs, with `ANALYZE` run before the due jobs arrived and autovacuum off for the table, so the statistics say that none is available. Five runs of each form in a transaction rolled back, the median:

| Due jobs | `id = ANY(ARRAY(...))` | `MATERIALIZED` CTE | CTE, outer `state` kept | `id IN (...)`, before |
|---|---|---|---|---|
| 2,000 | 0.18 ms | 0.21 ms | 2.0 ms | 570 ms, took 2,000 |
| 5,000 | 0.21 ms | 0.24 ms | 4.6 ms | 3,550 ms, took 5,000 |
| 20,000 | 0.29 ms | 0.27 ms | 20 ms | past 30 s, took none |
| 200,000 | 0.29 ms | 0.23 ms | 210 ms | not run |

The first run of the array form was the slowest of its five, 0.8 to 2.7 ms: it was the first claim on the table. `TestTheClaimReadsNoMoreWhenTheTableKeepsMoreFinishedJobs` holds the plan (the claim index, then the primary key) and that a claim reads no more buffers beside 100,000 completed jobs than beside 10,000. On a million, `TestTheClaimQueryIsAnIndexScanOnATableOfAMillionCompletedJobs`, now in `claim_internal_test.go` and explaining the statement the Queue runs instead of a copy of it, printed 0.22 ms and 15 buffers of the claim index.

**The sweeps of the other stores** (`pg/cache`, `pg/idempotency`, `pg/ratelimit`, `pg/session`) are `DELETE ... WHERE key IN (SELECT key ... LIMIT 1000 FOR UPDATE SKIP LOCKED)` with no filter on the outer table. Tried on tables of their shape, fresh, or analyzed with 0, 1, 2, 10, 200 and 50,000 live rows, then given 1,001, 3,000 and 20,000 expired rows, under a custom and a generic plan: 168 statements, each deleted exactly 1,000. They were left as they are.

## A limited kind registered on another queue (2026-12-23)

Issue #206: a kind limited per key is now limited in every queue that holds its jobs. The question is what the queues that hold none pay on an instance that registers one. A test stored 20,000 due jobs of a kind with no limit on `default`, analyzed the table, then started one or three Workers in one process with one or eight workers on `default`, and timed to the last handler; "beside" also registers a second kind with `MaxRunningPerKey: 1` on another queue. Four interleaved rounds of each, Postgres 18.7 in Docker over loopback, Ryzen 7 9700X, Go 1.27, on fbadf2d plus the change, not pinned and with other builds running on the machine, so the spread is wide and only the comparison is meant. Jobs a second, lowest to highest:

| Workers | No limited kind | Beside, the lock for every claim (rejected) | No limited kind, second session | Beside, as built |
|---|---|---|---|---|
| 1 instance, 1 worker | 3,061 to 4,929 | 1,395 to 1,955 | 3,945 to 5,228 | 2,881 to 5,314 |
| 1 instance, 8 workers | 7,742 to 17,724 | 4,489 to 6,362 | 7,059 to 18,585 | 10,714 to 16,816 |
| 3 instances, 1 worker | 5,327 to 12,015 | 1,594 to 2,105 | 6,143 to 11,582 | 7,117 to 11,459 |
| 3 instances, 8 workers | 22,103 to 29,275 | 5,592 to 7,078 | 9,931 to 28,924 | 7,982 to 28,992 |

As built, a queue that is no limited kind's own is claimed by the statement with no lock, which passes over a limited kind's jobs with a key, and under the lock only when that claim takes nothing. sqlite/jobs has one claim statement and one write lock, and gives it every limited kind: 1,059 to 1,930 jobs a second without and 1,024 to 2,057 with one worker, 4,558 to 6,009 and 5,102 to 5,627 with eight, four rounds of 10,000 jobs.

## The commits a second with a wake-up (2026-12-23)

Issue #206: `Options.Notify` sends `pg_notify` in the enqueuing transaction, and Postgres holds one lock for the whole server from just before the commit of such a transaction until its flush, so these commits cannot share a flush. The figures above cannot show it: their server does not flush, and their enqueues are one at a time. These are from the audit of commit fe014b4, plain SQL with `pgbench` in the container of a Postgres 18.7 of its own, `fsync=on` and `synchronous_commit=on`, on an encrypted NVMe disk, Ryzen 7 9700X, not pinned, three interleaved rounds. Commits a second.

One insert per transaction, 32 clients: 15,945 / 15,780 / 16,005 without, 1,025 / 1,001 / 966 with a `pg_notify`. At one client the two did not differ.

A business insert and a job insert per transaction, the second with the wake-up in the statement as `insertNotify` has it:

| Clients | Without | With `pg_notify` |
|---|---|---|
| 1 | 1,023 / 1,011 / 943 | 943 / 998 / 613 |
| 4 | 1,821 / 1,797 / 1,844 | 1,027 / 999 / 998 |
| 8 | 4,152 / 3,760 / 4,006 | 1,049 / 1,027 / 983 |
| 32 | 15,017 / 15,010 / 14,412 | 938 / 976 / 924 |

At 32 clients the mean latency of a transaction went from 2.1 ms to 34 ms. With `synchronous_commit=off` the two are the same within a wide spread (49,000 to 184,000 both ways), so the cost is the flush under the lock. The scripts, run as `pgbench -n -M prepared -c <clients> -j 4 -T 4 -f <script>`:

```sql
create table j (id uuid primary key default gen_random_uuid(), kind text, args jsonb, state text, run_at timestamptz default now());
create index on j(run_at) where state='available';
create table u (id bigserial primary key, email text);

-- without
begin;
insert into u(email) values ('a@b.c');
insert into j(kind,args,state) values ('k','{"n":1}','available');
commit;

-- with
begin;
insert into u(email) values ('a@b.c');
with ins as (insert into j(kind,args,state) values ('k','{"n":1}','available') returning id, true as due) select id from ins where case when due then pg_notify('bites', 'pgjobsx') is not null else true end;
commit;
```

A network disk and a synchronous replica were not measured: the ceiling is one flush per commit, so a slower flush lowers it.
