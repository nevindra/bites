# crud: friction log

- Model: sonnet
- Start: Sat Dec  5 22:22:42 WIB 2026 (start of the whole study)
- End: Sat Dec  5 22:24:31 WIB 2026 (this program)

## What I knew about bites before go doc

My session loaded the repository's CLAUDE.md (project instructions) before the brief. From it, outside go doc: bites is a Go HTTP framework where a handler's types are the contract; mistakes are refused at Registration by `app.Check()`; `app.Public()` and `app.Require(policy)` make a Router; `bitetest.New(t, app)` runs `app.Check`, serves and gives `c.Get(target).Expect(200)`; words Policy, Provider, Component, Socket, Topic, Session[T], Upload; `modules/pg` with `pg.NewKeyed`, `pg.Describe`, `pg.CheckIndexes`, `pgtest.Open`; the `BITES_PG_URL`/`BITES_REDIS_URL` variables; every error is problem+json. I knew no signature of anything.

## Lookups (in order)
1. `go doc github.com/nevindra/bites` (earlier, for hello): routes, tags, policies, bitetest.
2. `go doc -all github.com/nevindra/bites/modules/pg` (twice, in two parts): looking for how to declare statements, a table, a newest-first paged list with a cursor (found `pg.NewFeed`, `pg.FeedQuery`, `pg.FeedPage`), and the open/Manage pattern.
3. `go doc -all github.com/nevindra/bites/modules/pgmigrate/migrate`: wrong path (see below).
4. `go doc -all github.com/nevindra/bites/modules/pg/pgtest`: a fresh schema for a test.
5. `go doc -all github.com/nevindra/bites/modules/pgmigrate`: where the migration set type lives.
6. `go doc github.com/nevindra/bites.App`, `.Policy`, `.APIKey`, `.Created`: Manage, `APIKey(header, Secret)`, `Created.Location`.
7. `go list github.com/nevindra/bites/...`: to find the package of `migrate.FS`; `go doc -all github.com/nevindra/bites/migrate`; `go doc github.com/nevindra/bites.Route`: to build Location from a Route.

## Wrong guesses
- The package of `migrate`: I assumed `github.com/nevindra/bites/modules/pgmigrate/migrate` (from the example in pgtest's doc, which uses `migrate.FS`); the doc said "no required module provides package". It is `github.com/nevindra/bites/migrate`. This cost one lookup, not a compile error.

## Rounds
Round 1 (go test): FAIL, `TestTheAppRegistersWithNoDatabaseAndWantsTheKey`:
```
main_test.go:21: bitetest.New: the app did not start: bites: service "*pg.Pool": Migrate: pg: cannot reach the database: failed to connect to `user=nobody database=none`: ... connection refused
```
Cause: I gave the pool to `app.Manage` inside `newApp`, and bitetest.New starts components, so it migrates. Fix: `newApp(db pg.DB, key)` registers routes only; `main` calls `app.Manage(db, migrate.FS(...))`; the tests pass nil (no database) or a `pgtest.Open` pool migrated with `pgtest.Migrate`. (The doc said bitetest.New "runs app.Check, serves"; it did not say it also starts the Components; the log line made it clear.)

Compile errors: 0. Registration refusals: 0. Failing rounds: 1 (the test above). Then build, vet, test, test -race all green. `gofmt -l` flagged main.go (struct tag alignment); formatted.
