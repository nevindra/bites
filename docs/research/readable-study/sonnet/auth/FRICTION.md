# auth: friction log (model: sonnet)

Started about 03:25 (WIB), green with and without `-race` at about 03:28.

## Build rounds to green: 1 failing run, and it was not the framework's (then green; `-race` passed first time)

Convention (TASKS.md): a round is a run that ended in an error or a failure; the count is the failing runs before the first run that passed, and the run that passed is not counted.

1. `go build`: `missing go.sum entry for module providing package golang.org/x/sync/semaphore (imported by github.com/jackc/puddle/v2); to add: go get github.com/jackc/puddle/v2@v2.2.2`. Not a framework error: I had run `go get` for the modules but a new package needed more sums. Fixed with `go mod tidy` in the program's folder.
2. After that `go build`, `go vet`, `go test` (with `BITES_PG_URL`) and `go test -race` all passed on the first run.

Also, one command of mine ran without `PATH` set (`gofmt: command not found`, `go: command not found`): a mistake of mine in the shell, not counted as a round.

## Compile errors (the Go compiler)

None.

## Registration refusals

None. Every shape I wrote from the docs registered the first time.

## Failed tests

None.

## Lookups (go doc / go list, in order)

1. `go doc -all github.com/nevindra/bites/modules/auth` (after `go get`): `auth.New`, `Accounts.Attempt`, `Accounts.Hash`, `auth.Email`. This page is the one that settles a sign-in: it lists the order of the steps (limit before lookup, decoy hash, same 401, rehash) so I wrote none of them.
2. `go doc -all .../modules/password`: read to confirm the argon2id and the rehash are what `auth` uses (they are; `auth.Options.Hasher` nil is the default).
3. `go doc -all bites.Sessions`, `bites.Session`, `bites.SessionOptions`, `bites.Authenticated`: `NewSessions[Login]`, an untagged `Session[Login]` field in an Input, `Set`/`Clear`, a Provider of the signed-in value, `Authenticated[T]()`.
4. `go doc -all .../limit` (the `Rate` options), `.../modules/pgratelimit`, `.../modules/pgsession`: the stores that make a limit and a session hold across instances; `Store` as a `Component` for `app.Manage`.
5. `go doc bites.CSRFOptions`, `bites.CSRF`, `bites.SecurityHeaders(Options)`, `bites.ParseKey`, `bites.Info`, `bites.Allow`, `bites.CORSOptions`, `bites.ErrorStatuses`: the middleware and policies.
6. `go doc github.com/nevindra/bites/modules/pgsession.Store` and `pgratelimit.Store`: the method list (`Migrations`, `Run`, `Check`).
7. `go doc -all bites.Route` was from `crud` (the URL of a route).

## Names guessed before looking up, and wrong

None this time: after `hello` and `crud` I looked a name up before writing it. The ones I wrote from the docs and that worked: `bites.NewSessions[Login]`, `bites.Authenticated[User]()`, `bites.Allow(fn)`, `app.Provide(func(ctx, Login) (User, error))`, `limit.NewRate(limit.RateOptions{Name, Limit, Period, Store})`, `pgsession.New(db)`, `pgratelimit.New(db)`, `app.Manage(db, migrations, sessions, rates)`, `pub.OpenAPI("/openapi.json", bites.Info{...})`.

## Notes

- Test shape: `build(app, db, cfg)` adds routes, sessions, Providers and middleware; `newApp` adds `Manage`. The "no database" test calls `build` with a pool that is never managed, so nothing connects; the Postgres tests call `newApp(pgtest.Open(t), cfg)` and the whole app (migrations of the users table, the session table and the rate-limit table) is made by `bitetest.New` through `Manage`.
- The cookie name `__Host-session` (the default) is in the API document; the test reads it back from `c.Cookie` and sends a copy of it after logout (401 expected, and got).
- CSRF: from a cookie-carrying request with `Sec-Fetch-Site: cross-site` and an `Origin` not listed, 403; with the listed `Origin`, 204.
- Login with a wrong password and an unknown email give the same 401 through `Attempt`; the 6th attempt in a minute for an email is a 429, across instances through `pgratelimit`.
- I gave the sign-in's `Password` field `validate:"min=1,max=128"` (not the 12 of sign-up) so that a short wrong password is still a 401, not a 400. The task says "the same body", which I read as the same fields.
- The module doc comments say what to bound with `validate:"min=..,max=.."` (taken from the `auth.Accounts.Hash` comment); the `validate` tag on `auth.Email` is not needed (the type checks it).

## Hardest to guess

- None this time; the `auth` module's doc page was complete enough that nothing was guessed. The one question I could not answer from `go doc` was whether the `__Host-` cookie works over `http://localhost` in a browser (the docs say it does, since browsers treat localhost as secure).

## Added after green

- Wire names: the test now checks the raw `/me` answer has `"id":`, `"email":"ada@example.com"`, `"is_admin":false`, and `/admin/stats` is exactly `{"users":1}`.
- CORS is not named in the task. I read "`ORIGINS`: the web origins whose pages may call the API with the cookie" as CORS with credentials for those origins plus CSRF for the same list; it is my reading, not a stated behaviour.
- Removed an unused `Credentials` type.
