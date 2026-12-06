# FRICTION: hello

- Model: opus
- Start: Sat Dec  5 22:32:22 WIB 2026
- End: Sat Dec  5 22:32:41 WIB 2026

## What I knew about bites before go doc

Not nothing: the same as in `jobs/FRICTION.md`. My session was loaded with the repository's CLAUDE.md, which names `app.Public()` and `app.Require(policy, ...)` (and that `app.Get(...)` does not compile), `app.Check()`, `bitetest.New(t, app)` with `c.Get(target).Expect(200)`, "a 400 that names the field" and "Every error answer is problem+json". hello was written last, after the five other programs, so by then I had read the core overview, most of the core and all of bitetest with `go doc -all`.

## Lookups, in order

No new `go doc` query. From what was already read: the package overview (an Input with `query:"name"`, `default:"..."` for an absent field, `validate:"max=64"` counting characters; `path:"id"` as an int64; `bites.NotFound` a 404 problem+json; `app.Public()`), and bitetest (`Response.Text`, `JSON[T]`, `ExpectHeader`, `ExpectInvalid("query.name")`).

## Guessed names that were wrong

None.

## Compile errors

None.

## Registration refusals

None.

## Failed tests

None.

## Build rounds to green

0 failing rounds: `go build`, `go vet`, `go test` and `go test -race` passed on their first run.

## Notes

- The test of the default greeting compares the body byte for byte with `{"message":"hello world"}`.
- The 404's content type is held with `ExpectHeader("Content-Type", "application/problem+json")`.
