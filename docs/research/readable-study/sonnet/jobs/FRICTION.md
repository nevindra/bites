# jobs: friction log (model: sonnet)

Started about 03:30 (WIB), green with and without `-race` (also `-race -count=3`) at about 03:33.

## Build rounds to green: 1 failing run (one `go build` that ended in a compile error, then every run passed; `-race` passed first time)

Convention (TASKS.md): a round is a run that ended in an error or a failure; the count is the failing runs before the first run that passed, and the run that passed is not counted.

## Compile errors

1. `./main.go:132:15: undefined: cache.Remember`
   I wrote `cache.Remember(s.cache, ctx, key, ttl, fn)`, a package function. It is a generic **method**: `s.cache.Remember(ctx, key, ttl, fn)` (the doc says "Every call is a method of the Cache. The typed ones are generic methods"; I had read that and still wrote the function form, because a free generic function `Remember[T]` is the usual shape when a method cannot be generic; Go 1.27 allows generic methods). Changed to the method.

## Registration refusals

None.

## Failed tests

None.

## Lookups (go doc / go list, in order)

1. `go get .../modules/pgjobs` and `.../pgcache`, then `go doc -all .../modules/pgjobs`: `pgjobs.NewWith(db, Options{Clock})`, `Queue.Kind`, `Kind.Enqueue(ctx, tx, args)` in the caller's `pg.Tx`, `Kind.Cron` (spec with `CRON_TZ=`, enqueues once across workers; "a process that does not add the Worker runs no schedule"), `Queue.Worker()`, `Queue.Work` (a test needs no sleep), `Queue.List`, `Queue.Retry`, `Job.ID`/`ScheduledAt`, `pgjobs.Fail`.
2. `go doc github.com/nevindra/bites/idempotency`: looked for a store to key the mail on; it is for HTTP writes, not jobs, so not used.
3. `go doc -all .../modules/pgcache` and `go get`, `go doc -all .../modules/cache`: `pgcache.New(pool)` (a Component) as the store, `cache.New(cache.Options{Store})`, `Cache.Remember`, `cache.NewMemory(cache.MemoryOptions{})` for tests.
4. `go doc -all bites.Task`, `bites.Every`, `bites.EveryOptions`, `bites.Clock`, `bites.Health`, `bites.Cron`: the hourly sweep is `bites.Every("sweep-orders", time.Hour, fn)` given to `Manage` in the worker role only; `bites.Now(ctx)` is the app's clock; `/livez` and `/readyz` are served by every app with no route added.
5. `go doc -all .../modules/pg/pgtest` (from `crud`).

## Names guessed before looking up, and wrong

- `cache.Remember(c, ctx, ...)` (a package function) instead of the method `c.Remember(ctx, ...)`.
- `validate:"min=1,max=50"` on a slice (guessed from the string case; it counts the items), and nested `validate` tags on the elements of a slice of structs: both worked, and the 400 names `body.items` and `body.items[0].qty`.
- `validate:"email"` on a string (named in the `auth.Email` doc as the core's check): worked.

## Notes

- What the docs offered for the keyed send, and why I did not use it: the `Queue.Kind` doc says "key what it writes on job.ID or job.ScheduledAt", and `Job.Complete(ctx, tx)` / `Job.Fence(ctx, tx)` let a handler's own writes commit together with the job's completion. I read them and used the first advice (key on `job.ID`) but not `Complete`/`Fence`: they make a *database* write and the completion atomic, and a mail is not a database write, so a crash between the send and the commit still gives a second delivery that sends again. The claim row in the same transaction narrows that window but does not close it, which is why the `Mailer` also gets the job id as its key (for a sender that can deduplicate). Whether the reference does more, I cannot tell.
- Delivery is at least once and "the send keyed by the job's identity": I claim the mail under `job.ID` in a table `sent_mails (job_id uuid primary key)` with `INSERT ... ON CONFLICT DO NOTHING` inside the same `pg.Tx` as the send, so a failed send frees the claim; the `Mailer` interface also takes the job id as a key, for a sender that can deduplicate. The test runs the completed job again with `Queue.Retry` + `Work` and checks one mail only. The docs name no helper for it beyond the advice above.
- The nightly report is `Kind.Cron("CRON_TZ=Asia/Jakarta 0 2 * * *", Report{})` with `_ "time/tzdata"` imported in main (the `bites.Cron` doc says so). The 24 hours before the scheduled time are counted from `job.ScheduledAt`. Not exercised by a time-travelling test (the worker role is built and started in a test, which proves the zone loads at Registration).
- The hourly sweep is tested on `bitetest.NewClock()`: two orders inserted with `created_at` of 2025-09-01 and 2025-12-31, the clock advanced an hour at a time until the old one is gone. It needs a short real sleep per hour advanced because the Task runs on its own goroutine (`Clock.Advance` runs the function, but the Task's loop wakes up asynchronously).
- The summary cache: `cache.NewMemory` in the tests of the flow, `pgcache` (the default when `Config.Cache` is nil) in the registration test (`GET /orders/1` is a 404 through it: the error of the compute function reaches the client as the 404 `pg.ErrNotFound` stands for).
- `jsonb` for `[]LineItem` worked with no extra code in `pg.NewTable` and `pg.NewQuery`; `pgtest.Check` (via the `Pool.Check` at `Manage`) accepted it.
- `Config.DB` is a `*pg.Pool` and is `Manage`d first, then the app's `migrate.FS` set, then the queue: the order the docs give.
- Tool use that is not `go`: `docker exec bites-pg psql -U postgres -c "select ... from pg_tables"` to look at which schemas my tests had left in the test database (read-only; logged because the rules list the tools allowed).
- Left-over schemas in the test database: after the runs there are `pgtest_*` schemas holding `t_jobs_*` tables. They are not made by these programs (no table of mine is in them); they look like the framework's own `pgjobs` test runs from other processes, so I left them alone.

## Hardest to guess

- Whether `Remember` is a function or a method (method).
- How to key a send on the job's identity: the `Queue.Kind` doc says to key writes on `job.ID`; no helper exists for a non-database effect, so I wrote the claim table myself.

## Added after green

- Wire names: the tests now check the raw order answer has `"id":`, `"email":"ada@example.com"`, `"items":[{"sku":"A-1","qty":2},{"sku":"B-2","qty":3}]`, `"created_at":`, and the summary has `"id":`, `"lines":2`, `"units":5`, `"created_at":`.
