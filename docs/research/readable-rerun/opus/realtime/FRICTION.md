# FRICTION: realtime

- Model: opus
- Start: Sat Dec  5 22:26:16 WIB 2026
- End: Sat Dec  5 22:27:13 WIB 2026

## What I knew about bites before go doc

Not nothing: the same as in `jobs/FRICTION.md`. My session was loaded with the repository's CLAUDE.md, which names `app.Public()`, `app.Require(policy, ...)`, `app.Check()`, `bitetest.New(t, app)` with `c.Get(target).Expect(200)`, `Session[T]` with `Set`/`Clear`, `AddLogAttrs`, `Form`, `Upload`, `Options.ShutdownGrace`, the module names (`pgnotify`, `redisbroker`, `natsbroker` and the rest), the words Socket and Topic, and from the commit messages in the git status `App.Guard`, `Options.Hosts`, `AccessLogOptions.Skip`, `pg.Describe`, `pg.NewKeyed`. By this program I had also read, in `jobs`, the core overview and much of the core and bitetest `go doc -all`.

## Lookups, in order

1. `go doc -all github.com/nevindra/bites/realtime` (from the scratch dump made during jobs): Topics, NewTopics, Subscribe, Events, Publish, TopicsOptions.GapNotice, ErrBrokerDown (a 503 by itself), the slow-reader rule (queue bound, closed, does not hold the others).
2. `go doc -all .../modules/pgnotify`: New(Options{URL}), a Component, Ready follows the LISTEN connection.
3. Core `-all`: Router.WebSocket's signature, Inbox (OnMessage; a malformed message or one that breaks a validate rule with no OnMalformed closes with 1007), Socket, Events, EventSender.
4. `bitetest` `-all` (already read in jobs): NewBroker, Peer, Dial, WS.Send, Read[T], ExpectClose, ExpectNothing, Client.Events, EventStream.Next, Event.Name/Data.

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

- The tests use `bitetest.NewBroker()` and its `Peer()` as the shared in-memory carrier; the program takes any `realtime.Broker`, and main gives it `pgnotify.New`.
- Ran the binary (built into the scratch directory) against the study Postgres for two seconds: `pgnotify: listening channel=bites`, `/readyz` 200, `POST /rooms/a/messages?name=cy` 204. It creates no table.
- The 503 when the notification connection is down, the 1007 close and the slow-reader bound are all the framework's defaults (ErrBrokerDown, Inbox with no OnMalformed, Topics' send queue); the program writes none of them. Only the 1007 is tested, as the task lists.
- The gap line's `at` is `time.Now()`, since GapNotice gets no context to read the app's clock from.
