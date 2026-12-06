# FRICTION: crud

- Model: opus
- Start: Sat Dec  5 22:31:09 WIB 2026
- End: Sat Dec  5 22:32:05 WIB 2026

## What I knew about bites before go doc

Not nothing: the same as in `jobs/FRICTION.md`. My session was loaded with the repository's CLAUDE.md, which names `app.Public()`, `app.Require(policy, ...)`, `app.Check()`, `bitetest.New(t, app)` with `c.Get(target).Expect(200)`, the module `pg` with `pgtest.Open`, and from the commit messages in the git status "a Feed is held to its index", `pg.CheckIndexes`, `pgtest.Check`, SortedFeed and SortedPage. By this program I had read, in jobs and auth, the whole `modules/pg` doc (Feed, FeedQuery, FeedPage, Cursor, Desc, Statement.ExecOne) and the core's `APIKey` policy.

## Lookups, in order

No new `go doc` query: everything came from the dumps read for the earlier programs.

1. `modules/pg` (already read in jobs): NewFeed with pg.Desc("created_at", "id"), FeedQuery embedded in the Input (query.limit 1 to 100, default 50; query.after; an altered cursor a 400 naming query.after from Fetch), FeedPage (Items, Next as Opt[Cursor], absent on the last page), NewQuery/One (ErrNotFound a 404), NewStatement/ExecOne (404 when no row), Pool.Check (refuses a start on an unreachable database or a statement that does not fit), pgtest.Open and pgtest.Check.
2. Core (already read in auth/upload): APIKey(header, Secret) (401 without or with a wrong key, compared in constant time, never in the query), Opt[T] for a PATCH field that may be absent (an absent Opt is NULL as a statement argument, so COALESCE keeps the column), Created with Route.URL, NoContent.

## Guessed names that were wrong

None.

## Compile errors

None.

## Registration refusals

None.

## Failed tests

None.

## Build rounds to green

0 failing rounds: `go build`, `go vet`, `go test` and `go test -race` (with BITES_PG_URL set) passed on their first run.

## Notes

- "The app registers with no database at all": `Config.Pool` nil manages nothing; the 401 of the API key policy answers before any handler. main always gives the pool.
- The flow test also calls `pgtest.Check(t, pool)`, which holds the feed to the index `(created_at, id)` the migration makes.
- A throwaway probe test (written, run, deleted) saw what the task states and the listed tests do not: `?limit=0` is a 400 naming `query.limit`; an altered cursor is `400 {"title":"Bad Request","status":400,"errors":[{"location":"query.after","message":"is not a cursor this list gave (the cursor does not hold 2 values): send the next cursor of an answer of this list unchanged, or none to start from the first page"}]}`; the last page is `{"items":[...]}` with no `next`; an unknown note is `application/problem+json` `{"title":"Not Found","status":404,"detail":"not found"}`.
- Ran the binary (built into the scratch directory) for the start-up refusals. Unreachable database: `crud stopped err="bites: service \"*pg.Pool\": Migrate: pg: cannot reach the database: failed to connect to ...: connection refused"`. After a normal start, with `body` dropped from the table by hand: `pg: 4 of 5 declarations do not fit the database: main.go:31 pg.NewQuery[main.Note]: column "body" of relation "notes" does not exist (SQLSTATE 42703) ...`. I dropped `notes` and `bites_migrations` from the study database afterwards.
