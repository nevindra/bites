# Friction log: orders with background work on Postgres

Build attempts to green: 2 `go vet` runs. The first `go build` of the app files passed with no error; the first `go vet` failed on the test file only (see Compile errors). No Registration refusal was hit, and the Postgres-backed test passed on its first run. Time was spent reading, not fixing.

## Doc lookups and why

Read CLAUDE.md first, as told. Then docs/guide/background-jobs.md in full, to learn Register, Enqueue in a transaction, Service wiring, the retry numbers, Cron on a Kind and the testing helpers. docs/guide/caching.md for Remember and the pgcache wiring. docs/guide/migrations.md for the embed layout and pgmigrate.Run. docs/guide/configuration.md for config.Load and Secret. docs/guide/getting-started.md for app.Run and the shape of newApp. docs/guide/database.md for pg.Open, pg.Check, pg.Tx, NewTable and NewQuery. docs/guide/validation.md (grep only) for how to bound a slice length and a number: needed the `Items()` and `Range()` method names. docs/guide/deploying.md (grep only) for bites.Every. docs/reference/pgcache.md for the Options and the Service rule. `go doc` for Kind.Cron, Kind.Enqueue, Querier, pgjobs.Options, KindOptions, pg.DB, pg.Tx, pgtest, cache.Remember, pgmigrate, bites.Every, EveryOptions, Created, App.Run, config.Secret and config.Load, because the guides do not give signatures. cmd/bites/templates (jobs.go.tmpl, cli.go.tmpl, notes.go.tmpl, main.go.tmpl, app.go.tmpl, main_test.go.tmpl, notes_test.go.tmpl) for the role idea, the Deps struct, the Services order and the test setup. I did not read docs/guide/handlers.md, docs/guide/testing.md or docs/reference/pgjobs.md and pg.md in full: the template and `go doc` answered what I needed, but a newcomer without the templates would have to.

## Compile errors and refusals

One compile error, in the test only: `cannot use bitetest.NewClock() (value of type *bitetest.Clock) as bitetest.Clock value in argument to testStack`. I had guessed `bitetest.Clock` was an interface or a value type; it is a pointer type, `*bitetest.Clock`, while `bites.Clock` (the interface that Options.Clock and WithClock take) is a different thing with a similar name. Two types named Clock in two packages, one an interface and one the concrete fake, is a guess that cost a build.

No Registration refusal. I expected the route with no policy to be refused and wrote `app.Public()` up front from the guide, so the refusal never showed.

## Rules the types did not tell me

Unprefixed environment names are impossible: the brief says DATABASE_URL and LISTEN, but `config.Env` panics on an empty prefix ("the prefix is empty, which would read PATH and HOME"), so the real names are APP_DATABASE_URL and APP_LISTEN. A twelve-factor platform that injects DATABASE_URL needs a copy of the variable under a prefix, or a rewrite of `environ` before `Load`. I did not write that rewrite; I chose the documented form and note the deviation here.

Env and flags need two separate options to read the same setting (`config.Env("APP", environ)` and `config.Flags(args[1:])`). The role is the first argument, so I had to slice it off by hand before giving the rest to Flags, otherwise `web` is an unknown argument. There is no helper for a subcommand.

Ordering of Services is a rule held only in the guide and a comment in the template: `app.Service(pg.Service(pool))` must be registered first so it stops last; the jobs Service must be registered after the pool's. Nothing in the types enforces it. Nothing checks that I registered the pgcache Service in the web role either; I decided to register it in both roles (a sweep is safe on any instance), a choice the docs do not make for me.

The queue Client must register every kind before the app starts, and Kind.Cron is called on the Kind at registration time yet only runs in a process that registers the Client's Service. So `registerJobs` runs in the web role too (it enqueues), schedules `nightly-report` there as a no-op, and only the worker role fires it. This is correct but non-obvious: reading `report.Cron(...)` in a function that the web role runs suggests the web role runs it.

Migration order and the module sets: `pgmigrate.Run(ctx, pool, migrations(), queue.Migrations(), store.Migrations())` must be called with each module's Set by hand, and the Run must come after the pgjobs.New and pgcache.New calls but before app start. Forgetting a Set is caught only at Service start. Both roles must run it, so it sits in the shared path.

`time.LoadLocation("Asia/Jakarta")` needs zoneinfo on the machine; a slim container has none. I added `_ "time/tzdata"` from the standard library. The Cron docs say a nil or the machine's own zone is refused but do not warn that the zone must exist on the deploy image.

pg.Tx hands a `pg.DB`, and `Kind.Enqueue` takes a `pgjobs.Querier`. They line up only because both have Exec and QueryRow; the guide shows `pool.Begin` and a raw pgx.Tx, not `pg.Tx`, so I had to confirm by reading both signatures that the pg.Tx function value can be passed to Enqueue.

A jsonb column read into a Go slice of structs worked, but the JSON names inside the column come from `encoding/json` (hence the `json:"sku"` tags I added), while the wire names come from bites's own naming policy. Two naming systems touch the same struct. I added the tags so the stored JSON matches the wire; the compiler would not have said if I forgot.

Pg tests: the jobs table is persistent. The guide says the test creates its table from `Migrations()` and drops it after, but `pgmigrate` records the set as applied in bites_migrations, so a dropped table is not recreated on the next run. I used a fixed table name and TRUNCATE before the test instead. This is a trap the guide's sentence leads into. Also the test must run `pgmigrate.Run` for the orders table itself; there is no test helper for the application's own set.

`bitetest.Start` of the web app with a clock: I passed the same clock to `WithClock` (through Deps.Clock) and to the Client. Forgetting one of them is silent. The guide mentions it in one line.

`Created[T]` plus `bites.SetsLocation()`: the route option is needed for the Location header to be documented; I took it from the template. The guide's getting-started page does not mention SetsLocation.

A job runs at least once; the handler must key on `job.ID`. My stub EmailSender has a `key` parameter for that, because the guide says so. Nothing enforces it.

Graceful shutdown needed only `signal.NotifyContext` plus `app.Run(ctx, 25*time.Second, ...)`. I smoke-ran both roles against Postgres and killed them with SIGTERM: services stopped in reverse order and the pool closed last, as the guide says.

## Boilerplate

Every line of main.go's `run`: the role check, the config load, pg.Open, pgjobs.New, pgcache.New, cache.New, registerJobs, pgmigrate.Run with three sets, pg.Check, building the right app, then four or five app.Service calls with ordering comments. About 40 lines that every application of this shape repeats, with no part of it the application's own idea.

The migrations embed block (`//go:embed`, `fs.Sub`, `migrate.FS`) with a panic on an error that cannot happen: seven lines for a folder.

The Deps struct plus `options(d)` plus `newWorkerApp`: the worker has no routes but still needs the app, the health paths and the clock option; three functions to say "an app with health checks".

`testStack` in the test file: opening a pool that does not connect, building a queue on a custom table and clock, registering the kinds, and a memory cache. The same wiring as `run`, written a second time, in a different shape, so the two can drift.

`Orders.Place`: the closure in pg.Tx with a named return `err`, the `o` declared outside it, and the Enqueue after the Insert. The pattern is idiomatic but three statements of plumbing for one insert and one enqueue.

The Summary computation in the Remember closure: a Go loop over the lines to total the units; there is no cheaper way to say it in types.

## Five worst points

1. The unprefixed DATABASE_URL and LISTEN cannot be read: `config.Env` panics on an empty prefix.
2. The wiring in `run` (pool, queue, store, cache, migrations with three sets, check, services in a fixed order) is about forty hand-ordered lines that the types do not check.
3. Persistent jobs table in tests: the guide's "created before and dropped after" does not hold with pgmigrate's record; I had to TRUNCATE a fixed table.
4. Kind.Cron registered in the web role reads as if the web role runs it; only the Client's Service in the worker does.
5. Two `Clock` types (`bites.Clock` interface, `*bitetest.Clock` fake) and the need to give the same clock to the Client and to the app by hand.
