# FRICTION: jobs

- Model: opus
- Start: Sat Dec  5 22:22:44 WIB 2026 (start of the study; jobs was the first program)
- End: Sat Dec  5 22:25:53 WIB 2026

## What I knew about bites before go doc

Not nothing. My session was loaded with the repository's CLAUDE.md (project instructions) before the brief, and it names a good part of the API and its rules. Quoted as best I can: "a route is added to a `Router`, and a Router comes only from `app.Public()` or `app.Require(policy, ...)`, so `app.Get(...)` and `app.Require()` with no policy are compile errors"; "Registration is `app.Check()`, which `ListenAndServe`, `Serve` and `bitetest.New` call first"; "through `bitetest.New(t, app)` ... so a test reads `c.Get(target).Expect(200)`"; "a `Session[T]`'s `Set` or `Clear`"; "`AddLogAttrs`", "a multipart `Form`, an `Upload`"; "`Options.ShutdownGrace`"; "The response comes only from the return value"; "Every error answer is problem+json"; the module names `pg`, `pgcache`, `pgidempotency`, `pgsession`, `pgjobs`, `pgmigrate`, `pgnotify`, `pgratelimit`, `otelpg`, `rediscache`, `redisbroker`, `redisidempotency`, `redisratelimit`, `redissession`, `natsbroker`, `grpcbites`, `config`, `stdhttp`; "`pgtest.Open`"; "`modules/config` reading `internal/wire`"; and from the recent commit messages in the session's git status: "`pg.Describe`", "`pg.CheckIndexes`", "`pg.NewKeyed[K, T]`", "a Feed", "SortedFeed", "SortedPage", "`pgtest.Check`", "`AccessLogOptions.Skip`", "`Options.Hosts`", "`App.Guard`", "`Outcome.Route`", "a struct with an XMLName". The glossary words were listed too (Input, Source tag, Router, Policy, Provider, Component, Registration, Socket, Topic). I had no example program, no signature and no doc comment beyond those names.

## Lookups, in order

1. `cat TASKS.md` (the brief).
2. `go list -m all` and `go list github.com/nevindra/bites/...`: which modules and packages exist (found `pgjobs/pgjobstest`, `pg/pgtest`, `cache`, `pgcache`, `migrate`).
3. `go doc github.com/nevindra/bites`: the package overview, the shape of a handler, Input tags, validate rules, Created, Public/Require, bitetest.
4. `go doc -all .../modules/pgjobs` and `.../pgjobs/pgjobstest`: Queue, Kind, Enqueue in a tx, Job.Complete, Kind.Cron for the once-across-workers schedule, KindOptions.MaxAttempts, Worker, Enqueued, RunDue.
5. One batch of `go doc -all` saved to scratch files, then read: `modules/pg`, `pg/pgtest`, `pgmigrate`, `pgcache`, `cache`, `cache/cachetest` (and, for later programs, `pgnotify`, `password`, `pgsession`, `pgratelimit`, `storage`, `storagetest`, and core `bitetest`, `realtime`, `migrate`, `limit`, `idempotency`, `stdhttp`, and the core with `-all`). Looked for: pg.Open, NewTable with `db:",default"`, NewQuery, NewStatement, pg.Tx, ErrNotFound; migrate.FS; pgcache.New; cache.New, Remember, NewMemory.
6. In the core `-all`: App.Manage, App.Check, ListenAndServe, Options (Clock), Clock, Created and Route.URL, Task / Cron / Every / Worker, Health, Now, ScheduledAt, Service.
7. `bitetest` `-all`: New, Client.Post/Get, Response.Get, ExpectInvalid, JSON, NewClock.
8. `go doc uuid`: whether `uuid.UUID` in pgjobs' Job.ID is the standard library's (it is, Go 1.27).

## Guessed names that were wrong

- None reached the compiler. While writing I first planned `pg.Tx(... func(tx pg.DB))` and then `job.Complete(ctx, tx.(pgx.Tx))`; I saw before building that Complete wants a `pgx.Tx` and pg.Tx hands a `pg.DB`, so I used `db.Begin(ctx)` (which returns a `pgx.Tx`) instead. Not a compile error, a design change made from the signatures.

## Compile errors

None.

## Registration refusals

None.

## Failed tests

None.

## Build rounds to green

0 failing rounds. `go build` passed first, then `go vet`, `go test` and `go test -race` (with BITES_PG_URL set) passed first.

## Notes

- I also built the binary into the scratch directory (outside the repository) and ran `orders` with no argument (prints `usage: orders web | orders worker`, exit 2) and `orders worker` against the study database for three seconds: it migrated, logged `job scheduled job=pgjobs-nightly-report spec="0 2 * * *" zone=Asia/Jakarta next=2026-12-06T02:00:00.000+07:00`, answered `/readyz` 200 and `POST /orders` 404, and stopped on SIGINT. That run left its tables in `public` of the study database; I dropped them by hand (`docker exec bites-pg psql ... DROP TABLE ...`).
- The once-per-job mail: the handler inserts a row keyed by `job.ID` (ON CONFLICT DO NOTHING) in a transaction, sends, calls `job.Complete(ctx, tx)` and commits; a delivery that finds the row sends nothing. The job id is also passed to the sender as its idempotency key, as the Kind doc suggests.
- The job's `created_at` comes from the database's clock while the sweep reads the app's clock, as the task asks.
- Multipart, sessions etc. are not used here.
