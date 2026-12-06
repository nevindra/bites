# hello: friction log

- Model: sonnet
- Start: Sat Dec  5 22:22:42 WIB 2026 (start of the whole study)
- End: Sat Dec  5 22:23:30 WIB 2026 (this program)

## What I knew about bites before go doc

My session loaded the repository's CLAUDE.md (project instructions) before the brief, so I had this from outside go doc: bites is a Go HTTP framework where a handler's types are the contract; one Input struct; mistakes refused at Registration by `app.Check()`; `app.Public()` and `app.Require(policy)` give a Router and `app.Get` does not exist; `bitetest.New(t, app)` with `c.Get(target).Expect(200)`; names such as Policy, Provider, Component, Socket, Topic, Session[T], Upload, `Options.ShutdownGrace`, `AccessLogOptions`, `modules/pg` (`pg.NewKeyed`, `pg.Describe`, `pgtest.Open`), `modules/grpcbites`, `App.Guard`; the env vars `BITES_PG_URL`/`BITES_REDIS_URL`; every error answer is problem+json; ADR numbers. I did not know the exact signatures of anything. Nothing about the tag names came from CLAUDE.md except what the quoted sentences above say.

## Lookups (in order)
1. `go doc github.com/nevindra/bites` (package doc, whole): how a route, Input, tags and validation, errors and bitetest look.
2. `go doc github.com/nevindra/bites.Router`, `.Secret`, `.Options`: router methods, not needed further.
3. `go doc github.com/nevindra/bites/bitetest`, `.Response`, `.Client`: test helpers (`ExpectInvalid`, `JSON`).

## Wrong guesses
None.

## Rounds
Compile errors: 0. Refusals: 0. Failed tests: 0. Failing rounds: 0 (first build/vet/test/test -race all passed).
