# auth: friction log

- Model: sonnet
- Start: Sat Dec  5 22:22:42 WIB 2026 (start of the whole study)
- End: Sat Dec  5 22:27:18 WIB 2026 (this program)

## What I knew about bites before go doc

My session loaded the repository's CLAUDE.md (project instructions) before the brief. From it, outside go doc: bites is a Go HTTP framework where a handler's types are the contract; mistakes are refused at Registration by `app.Check()`; `app.Public()` and `app.Require(policy)` make a Router; `bitetest.New(t, app)`; words Policy, Provider, Component, Socket, Topic, `Session[T]`, Upload; modules pg, pgtest, pgjobs, pgsession, pgratelimit named in its list of tests that need Postgres; every error is problem+json. I knew no signature. (Session[T] being "changed by returning its cookie" in one ADR title turned out not to match the API I found: Set/Clear on the session.)

## Lookups (in order)
1. `go doc -all github.com/nevindra/bites/modules/auth` and `.../modules/password`: sign-in as one call (`auth.New`, `Attempt`, `Hash`, `auth.Email`), argon2id.
2. `go doc -all github.com/nevindra/bites/limit`: `limit.NewRate`, `RateOptions.Store`.
3. `go doc -all .../modules/pgratelimit`, `.../modules/pgsession`: the Postgres stores (limit across instances; server-side sessions so a logout revokes).
4. `go doc -all github.com/nevindra/bites.{Sessions,Session,SessionOptions,SessionStore,OwnerSessionStore,NewSessions,Authenticated,CSRFOptions,SecurityHeaders,SecurityHeadersOptions,CORSOptions,NewSigner,Key}`: the session API, the middleware.
5. `go doc github.com/nevindra/bites.CSRF`, `.Info`, `bitetest.Key`, `pgsession.Store`, `pgsession.Store.Migrations`, `bitetest.Request`, `Router.OpenAPI`, `bites.CORS`: the exact signatures and what each says.

## Wrong guesses
None that failed to compile. (Design choice made from docs: `Login` is the session's T, `Authenticated[Login]()` guards logout, a Provider makes `User` from `Login`.)

## Rounds
Compile errors: 0. Registration refusals: 0.

Round 1 (go test): `TestACrossSiteWriteIsRefusedAndHeadersAreSent` failed:
```
main_test.go:85: bitetest: POST /signup answered 500, want 403
body: {"title":"Internal Server Error","status":500}   (handler error: connect 127.0.0.1:1 refused)
```
Cause: I sent a cookie-less JSON POST with a bad `Origin` to /signup. The CSRF doc says a request with no Cookie header carries no ambient credential and passes, so it reached the handler (which has no database in that test). My test was wrong, not the app. Changed to a request with a `Cookie` header, to `/logout`.

Round 2 (go test and go test -race): same test, `POST /logout answered 401, want 403`. I had used `c.WithHeader("Cookie","x=1").WithHeader("Origin","https://evil.example")`. The 401 came from the session policy, so the CSRF middleware let it through. Changed the test to `c.Do(bitetest.Request{... Header: ...})`.

Round 3 (go test): still `POST /logout answered 401, want 403` with `Cookie: x=1` and `Origin: https://evil.example` and no `Sec-Fetch-Site`. The CSRF doc says "Without Sec-Fetch-Site, an Origin passes when it is listed, and is refused otherwise", so I expected 403; I did not find why it passed (a throwaway debug test showed the same request got 403 once `Sec-Fetch-Site: cross-site` was added). I added `Sec-Fetch-Site: cross-site` (what a real browser sends) to the test. This is an unresolved observation: either the doc's second rule does not hold for this request, or I misread a condition. A debug file (`dbg_test.go`) was written and deleted.

Failing rounds: 3 (all in the one cross-site test; the sign-up/sign-in flow, the admin test and the rate-limit test passed first time). Then build, vet, test, test -race green.

Note: my "a copy of the cookie opens nothing after logout" check first used `WithHeader("Cookie", ...)`, which I then saw may not reach the server as a cookie (the same suspicion as round 2), so I wrote it with `Request.Header` from the start of the final version; it passes with 401.
