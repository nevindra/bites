# Friction log: cookie-session auth on Postgres

Build attempts to a green `go build`: 2. The first compile (after writing users.go, auth.go and app.go) failed only with `function main is undeclared in the main package`, because main.go was not written yet; the second, with main.go, was clean, and `go vet` was clean at once. Test attempts to green: 3. The first run panicked on a zero session key, the second on an empty group prefix, the third passed (with and without BITES_PG_URL, and under -race).

## Doc lookups and why

I read CLAUDE.md first, as told. Then I tried `docs/guide/getting-started.md`, `security.md` and `policies.md` in one `cat | head -700` and the output was 41 KB and got persisted instead of shown: the guides are too long to read three at a time, so I stopped reading guides top to bottom.

I went to `cmd/bites/templates/auth.go.tmpl` next, because the task named it, and it answered most questions at once (Session[Login], Renew, Clear, the User Provider, CustomAuth, the signedIn policy, `ErrorStatus[pg.Violation](409)`, the rate limiter with a store and a Name). Then `app.go.tmpl`, `main.go.tmpl` and `cli.go.tmpl` for how the stores, the Services, migrations and config fit together, and `users.sql.tmpl` for the table. The guides added little that the skeleton did not already show; I read `policies.md` lines 1 to 110 to confirm that a policy is a Provider with no result and what the missing-policy refusal looks like, and the CSRF section of `security.md` (lines 511 to 557) to learn what a test must send.

`go doc` on the modules failed from the repo root (`main module ... does not contain package .../modules/password`) because each module has its own go.mod; it works only from docs/research/api-redesign (or with the full import path from a module that requires it). I lost one call to that.

`go doc ./bitetest.Client` told me about `Client.Header` and the `Sec-Fetch-Site: same-origin` a CSRF-protected app needs in a test; the testing guide line 222 says the same. I would not have guessed it from `bitetest.Request` alone.

## Compile errors and refusals

1. `runtime.main_main·f: function main is undeclared in the main package`: my ordering, not the framework's.
2. At Registration, in the first test run: `panic: NewSessions: Keys[0] is all zeros, a placeholder and not a key: generate 32 random bytes with crypto/rand` (registered at auth.go:31). Good message, found by a test, but it means a test that builds the app needs a real-looking key and no helper exists for one; the skeleton's tests use `bytes.Repeat([]byte{1}, 32)`, which I copied from main_test.go.tmpl after the refusal.
3. At Registration: `panic: group "": a group prefix starts with a slash, does not end with one, and has no wildcard; ...` (registered at app.go:32). I wanted a group with no prefix to hold the routes that share a policy (`/signup`, `/login` public; `/logout`, `/me` signed in). The skeleton avoids it by putting everything under `/auth`. The spec's paths are at the root, so I fell back to stating `bites.Public()` and `bites.Policy(signedIn)` on each route. The message is accurate but does not say that the way to a root-level group is to state the policy per route. There is no way to write "a group at the root".

## Rules I had to know that the types did not tell me

- The session store, the rate-limit store and the user Provider are not wired by one call: `app.Provide(auth.sessions.Load)` and `app.Provide(bites.CustomAuth(scheme, auth.User))` must both be there, in that order (Session first, since User asks for it), and nothing in the types says so. I copied the order from the skeleton.
- `bites.CustomAuth` needs a `SecurityScheme` whose cookie name (`__Host-session`) must match the cookie the Sessions actually set; the types do not link them, and nothing checks it that I found.
- `ErrorStatus[pg.Violation](409)` on the route is what turns a duplicate email into 409; without it the unique violation would be another status. A guide for the 409 case would be the signup route in the skeleton; I did not find it by searching the database guide.
- The rate limiter's `Name` and the pgratelimit `Options.Name` have to be set to the same string by hand ("login-email" appears twice in my code, once in auth.go and once in main.go and the test). Nothing refuses a mismatch. Two stores that share a table need distinct names; I only have one, but I needed to read the Options doc to learn that.
- Services: `pg.Service(pool)` must be registered first so it stops last; this is a comment in cli.go.tmpl, not something the types enforce.
- Migrations: three sets in order (app, sessions, limits), applied by `pgmigrate.Run`, then `pg.Check`. Each store module has `Migrations()`; forgetting one is a runtime error on the first request, not a refusal. There is no single call that takes the stores.
- The 64-hex-character session key is parsed by hand with `hex.DecodeString` and a length check; config has `Secret` but no type for a key.
- `Account.ID` and `IsAdmin` need `db:",default"` so Insert leaves them to the database; without the tag the insert would send the zero value. I got this from the skeleton.
- The admin flag is not in the spec's table (id, email, password_hash). I added an `is_admin boolean` column to the migration, since "user is admin" needs a source of truth and the test can set it. Nothing set it from the app: there is no admin sign-up path, an operator updates the row.
- Policies run before decoding and a policy that asks for `User` gets the 401 from the Provider first, so `isAdmin` alone covers "signed in AND admin"; I did not need to stack `signedIn` on the admin group, but the docs say this only in a sentence of policies.md and I verified it by the test returning 403 for a signed-in non-admin.
- Email is lower-cased by my own `normal()` method in two places (signup, login). The unique constraint is case-sensitive; the framework gives no case-insensitive email type.

## Lines I think are boilerplate

- The `Settings`, `Defaults`, embed, `migrations()` with `fs.Sub` and the `main` with `signal.NotifyContext`: about 35 lines that every app repeats.
- `key()` parsing in main.go: 4 lines that every cookie-session app needs.
- In newAuth, `Keys: [][]byte{d.SessionKey}`, `MaxAge`: fine, but the skeleton also keeps `now` and `log` fields, and I kept a `log` field only for the rehash warning.
- `Credentials`, `SignUp` and `LogIn` Input structs repeat `Session` and `Body` fields; `LogOut` takes an anonymous struct, which is shorter and what the skeleton does for `Me`.
- The `start` helper in the test (pool, session store, limits store, migrations, Deps) is 20 lines that main.go repeats nearly the same.
- Every handler returns an error with `bites.Created[User]{}, err` and the like; the zero-value return costs a line per branch (about 12 in auth.go).
- The password rehash block (9 lines) is mandatory by spec but has no helper in modules/password that does "check, and rehash if asked".
