# hello: friction log (model: sonnet)

Started 03:21 (WIB). Green with `go build`, `go vet`, `go test` and `go test -race` at about 03:23 (about 2 minutes of wall clock, mostly go doc reading).

## Build rounds to green: 1 failing run (then green; `-race` passed first time)

Convention (TASKS.md): a round is a run that ended in an error or a failure; the count is the failing runs before the first run that passed, and the run that passed is not counted.

1. `go build` passed on the first write, but `go test` failed (Registration refusal, below). That is the one round.
2. After the fix `go build`, `go vet`, `go test`, `go test -race` all passed.

## Compile errors

None.

## Registration refusals (the message alone told the fix: yes, both)

- `GET /hello: Greet.Query is a Query section, which bites no longer reads: a field says where it comes from with its own tag, so write the fields on Greet itself (or on a struct it embeds, to share them): Name bites.Opt[string] `query:"name"`; and read them as in.Name, not in.Query.Name`
  Changed: removed the `Query struct{...}` section; the field is now `Name bites.Opt[string] `query:"name"``.
- `GET /users/{id}: GetUser.Path is a Path section, which bites no longer reads: ... ID int64 `path:"id"`; and read them as in.ID, not in.Path.ID`
  Changed: the same for the path.

Note: the package doc of `go doc github.com/nevindra/bites` still says "An Input has the Sections Path, Query, Header, ..." and its example shows `Path struct{ ID int64 }`, which is what I wrote first. The doc is stale relative to the refusal. The refusal's wording ("no longer reads") is the only place I learned the tag form.

## Failed tests

All five failed in round 1 for the same reason (the app did not start: the two refusals above). None failed for another reason.

## Lookups (go doc / go list, in order)

1. `go doc github.com/nevindra/bites`: first try failed ("provides package ... and is replaced but not required; to add it: go get ..."), so `go get github.com/nevindra/bites`, then again: the package overview.
2. `go doc -all github.com/nevindra/bites.App`: looking for how to register routes and run (found Public(), Require(), ListenAndServe(ctx, addr)).
3. `go doc -all ...Router`, `...Opt`, `...Options`: the route methods, the optional type, the app settings.
4. `go doc github.com/nevindra/bites.NonEmpty` and `.Length`: looking for a way to bound a string length. Neither exists.
5. `go doc -all github.com/nevindra/bites` written to a file and grepped for Length/Validate/Section: found `Invalid`, `Validate` (an Input method) and a `validate:"min=1"` tag in the Form doc.
6. `go doc -all github.com/nevindra/bites/bitetest`: the test client (Get, ExpectInvalid, JSON, Expect, ExpectHeader). This one page told me everything about testing.
7. `go list github.com/nevindra/bites/...` : the package list.

## Rule break (honest note)

I ran `go doc github.com/nevindra/bites/internal/contract` by mistake while looking at `Describer`. It printed a package comment that names `docs/research/api-redesign/readable/waves.md`. I did not open that file, nor any file. `go list` also lists `examples/...` packages; I did not open them.

## Names guessed before looking up, and wrong

- `bites.NonEmpty`, `bites.Length` (a "constraint type" and a "Length method" are named in the package doc, but no such exported name exists in package bites; `go doc` said "no symbol").
- Input sections `Query struct{...}` and `Path struct{...}` (from the package doc example; refused at Registration).
- First plan for the 64-character bound: a `Validate() error` method with `bites.Invalid(&in.Query.Name, ...)`. Not needed: the tag below worked.

## Names guessed and right without a lookup

- `validate:"max=64"` on a `bites.Opt[string]` query field (guessed from the `validate:"min=1"` example in the Form doc and from `Opt`): it refused 65 characters with a 400 naming `query.name`. I did not find out from `go doc` whether the bound is in bytes or characters.
- `bitetest.New(t, app)`, `c.Get(...)`, `.Expect(404)`, `.ExpectInvalid("query.name")`, `bitetest.JSON[T]`: from the bitetest doc.
- `bites.NotFound(format, args...)` for the 404.
- Output field names snake_case with no tag (`Message` -> `message`).

## Hardest to guess

- How to say "at most 64 characters" (package doc points at names that do not exist; the answer is a `validate` tag that is documented only in the Form section).
- That `Path`/`Query` sections are gone (the package doc still teaches them).

## Added after green (checks that the first tests could not see)

- Wire names: a test now compares the raw body of `/users/1` with `{"id":1,"name":"Ada"}`.
- Characters or bytes: `validate:"max=64"` counts **characters** (64 two-byte letters pass, 65 are a 400 naming `query.name`); tested.
