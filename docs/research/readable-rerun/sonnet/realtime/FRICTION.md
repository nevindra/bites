# realtime: friction log

- Model: sonnet
- Start: Sat Dec  5 22:22:42 WIB 2026 (start of the whole study)
- End: Sat Dec  5 22:29:30 WIB 2026 (this program)

## What I knew about bites before go doc

My session loaded the repository's CLAUDE.md (project instructions) before the brief. From it, outside go doc: bites is a Go HTTP framework where a handler's types are the contract; mistakes are refused at Registration by `app.Check()`; `app.Public()`/`app.Require(policy)`; `bitetest.New(t, app)`; the words Socket, Topic, Component; a mention of `realtime` and `Router.WebSocket` ("package realtime fans out to every instance" is only in go doc). I knew no signature.

## Lookups (in order)
1. `go list github.com/nevindra/bites/...`: find the `realtime` package.
2. `go doc -all github.com/nevindra/bites/realtime`: `Topics`, `NewTopics`, `Subscribe`, `Events`, `Publish`, `TopicsOptions.GapNotice`, `Broker`, `LocalBroker`.
3. `go doc -all github.com/nevindra/bites/modules/pgnotify`: the Postgres Broker (a Component whose Ready feeds /readyz).
4. `go doc -all github.com/nevindra/bites.Socket`, `.Inbox`, `go doc bites.Router.WebSocket`: handler shape and the validated incoming message (a malformed one closes with 1007 by default).
5. `go doc -all github.com/nevindra/bites/bitetest.{WS,EventStream,Broker,Event}`, `bitetest.Client.Dial`, `bitetest.Read`, `bites.Events`: in-memory broker with `Peer()` for two instances, `ExpectClose`, `ExpectNothing`, `Gap`.

## Wrong guesses
None.

## Rounds
Compile errors: 0. Registration refusals: 0. Failed tests: 0. Failing rounds: 0 (build, vet, test, test -race green the first time).
Notes: besides the five required tests I added one for the gap line (`bus.Gap()`), since the task states the behaviour. The 503 when the broker is down is by `realtime.ErrBrokerDown` returned from `Publish`, which the framework answers as 503; I did not add a test of it (not in the task's list).
