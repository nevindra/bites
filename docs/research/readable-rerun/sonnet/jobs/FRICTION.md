# jobs: friction log

- Model: sonnet
- Start: Sat Dec  5 22:22:42 WIB 2026 (start of the whole study)
- End: Sat Dec  5 22:31:30 WIB 2026 (this program)

## What I knew about bites before go doc

My session loaded the repository's CLAUDE.md (project instructions) before the brief. From it, outside go doc: bites is a Go HTTP framework where a handler's types are the contract; mistakes are refused at Registration by `app.Check()`; `app.Public()`/`app.Require(policy)`; `bitetest.New(t, app)`; the words Component, Provider, Policy; module names `pg`, `pgjobs`, `pgcache`, `pgmigrate` (in a list of modules whose tests need Postgres), and `pg.NewKeyed`, `pg.Describe`, `pgtest.Open` from a commit message. I knew no signature. I had also already read, in the earlier programs of this study, `pg`, `pgtest`, `migrate` and `Every`/`Task` through go doc.

## Lookups (in order)
1. `go doc -all github.com/nevindra/bites/modules/pgjobs` (long; read in parts from the saved output): `Queue`, `Queue.Kind`, `Kind.Enqueue`, `Kind.Cron`, `Queue.Work` (for a test), `Queue.Worker`, `Job.ID`, `Job.ScheduledAt`, `KindOptions.MaxAttempts`, `Options.Clock`.
2. `go doc -all github.com/nevindra/bites/modules/cache` and `go doc github.com/nevindra/bites/modules/pgcache`: `Cache.Remember`, `NewMemory`, the Postgres store.
3. `go doc -all github.com/nevindra/bites.Every`, `.EveryOptions`, `.Task`, `.Clock`, `bitetest.Clock`, `bites.Health`, `bites.Now`: the hourly sweep, the test clock (`Advance`, `Settle`).
4. `go doc github.com/nevindra/bites/modules/pgjobs.State`: `StateAvailable`.

## Wrong guesses
Two names written before I looked them up properly, both from a half-remembered sketch rather than from the doc I had just read; both were compile errors:
- `pgjobs.Kind(queue, name, handler, opts)` as a package function. It is a generic method `queue.Kind(name, handler, opts)`.
- `pgjobs.Cron(queue, name, spec, args, handler)`. There is no such function: the schedule is a method of the registered kind, `kind.Cron(spec, args)`.

## Rounds
Round 1 (go build): two compile errors:
```
./main.go:99:14: cannot use generic type pgjobs.Kind without instantiation
./main.go:175:9: undefined: pgjobs.Cron
```
Fixed from the `go doc` text already read (`Queue.Kind`, `Kind.Cron`): `s.queue.Kind("confirmation-mail", s.sendConfirmation, pgjobs.KindOptions{MaxAttempts: 5})` and `s.queue.Kind("nightly-report", s.report).Cron("CRON_TZ=Asia/Jakarta 0 2 * * *", Report{})`.

After that: build, vet, test and test -race passed with no failure and no Registration refusal. Failing rounds: 1 (the build). Compile errors: 2, both guessed names (`pgjobs.Kind`, `pgjobs.Cron`).

Design notes (not friction): the confirmation job claims `job.ID` in a `mail_sent` table in the same transaction as the send, and passes `job.ID.String()` as the mailer's key, so a second delivery sends nothing (tested by `Queue.Retry` on a completed job); the zone works with no system files by `import _ "time/tzdata"` (the `Cron` doc says so). The `time/tzdata` import was not tested on a machine without zoneinfo. The sweep is registered only in the worker role; its test uses `bitetest.Clock.Advance` and `Settle`. Role selection by `os.Args[1]` was checked by hand (`go run . bogus` prints the usage and exits 2), not by a test.
