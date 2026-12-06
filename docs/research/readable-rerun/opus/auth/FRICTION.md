# FRICTION: auth

- Model: opus
- Start: Sat Dec  5 22:28:46 WIB 2026
- End: Sat Dec  5 22:30:44 WIB 2026

## What I knew about bites before go doc

Not nothing: the same as in `jobs/FRICTION.md`. My session was loaded with the repository's CLAUDE.md, which names `app.Public()`, `app.Require(policy, ...)`, `app.Check()`, `bitetest.New(t, app)`, "a `Session[T]`'s `Set` or `Clear`, whose cookie the framework adds after the handler returns", the modules `pgsession`, `pgratelimit` and the rest, and the glossary words Policy and Provider. That is directly relevant here: I knew before looking that a session is `Session[T]` changed with `Set`/`Clear`. By this program I had also read, in the earlier programs, the core overview and much of the core and bitetest `go doc -all`.

## Lookups, in order

1. `go doc -all .../modules/password` (scratch dump): Hasher (zero value ready), Hash, Check with "" for an unknown account, Result.NewHash for a weaker stored hash.
2. `go doc -all .../modules/pgsession`: New(pool), a Component with its own Migrations.
3. Core `-all`: Session[T] (Get/Set/Clear, Clear deletes from the Store), SessionOptions (Keys, MaxAge, Store), NewSessions (registers the Providers of Session[T] and of T), SetCookie.
4. `go doc -all .../modules/pgratelimit` and core `limit`: limit.NewRate(RateOptions{Name, Limit, Period, Store}), Rate.Allow(ctx, key) for a key read from the body, a 429.
5. Core `-all`: CORSOptions/CORS, CSRFOptions/CSRF (Sec-Fetch-Site and Origin rules, bearer and cookie-less clients pass), SecurityHeaders, Middleware order of App.Use, Router.OpenAPI, Info.
6. Core `-all`: Invalid / InvalidAt (Invalid from an Input's Validate method, pointing into the receiver), BasicCredential / BearerCredential (to see what a Provider can ask for), Allow, Authenticated, App.Provide.
7. `bitetest` `-all` (already read): Key(), Fresh, ExpectHeader, Post with a nil body.

## Guessed names that were wrong

None.

## Compile errors

None.

## Registration refusals

None. (I had expected a refusal for the handler whose Input is `struct{}`, or for `bites.ErrorStatuses(409)` on a route; neither was refused.)

## Failed tests

None.

## Build rounds to green

0 failing rounds: `go build`, `go vet`, `go test` and `go test -race` (with BITES_PG_URL set) passed on their first run.

## Notes

- The email is trimmed and lower-cased in the Input's `Validate` method, which writes the normalised value back into the Input and checks it with `net/mail`; the test's second sign-up as `ADA@Example.com` answering 409 shows the handler saw the normalised value.
- "The app builds with no database": `Config.Pool` nil builds the app with sessions sealed in the cookie and the login limit in memory and manages nothing; main always gives the pool, which brings pgsession (so logout forgets the session on the server) and pgratelimit (the limit across instances).
- Beyond the listed tests I ran one throwaway test (written, run, deleted; not part of the program) to see the behaviours the task states but does not list: `Content-Security-Policy` and `X-Content-Type-Options: nosniff` on a 201; a cross-site `POST /logout` from an unlisted Origin is 403; a same-site POST from `http://localhost:3000` is 200; four wrong logins are 401 and the sixth attempt is 429; `/openapi.json` names the `__Host-session` cookie. All held on the first run.
- The study database's `public` schema had no table left afterwards.
