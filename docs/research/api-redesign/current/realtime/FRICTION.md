# Friction log: realtime chat

Build attempts to green: 1 compile (`go build` passed on the first try), 1 vet, 2 test runs (the first failed on my test, not on the app).

## Doc lookups and why

CLAUDE.md, for the rules (public routes, no net/http, refusals). Read in full.

docs/guide/websockets.md in full (495 lines, about 37 KB, output was truncated twice and I re-read it by section with sed). Needed to learn Join/Inbox, `Topic` versus `Topics`, `NewTopics` across instances, the pgnotify wiring, `Listen`, and the 1001 at Shutdown. The page is long and the answer for "room per URL, many instances" is in three separate sections ("Broadcasting", "A family of Topics by key", "Across several instances"), so I had to read all three to learn that a room from data is a `Topics` and that the pgnotify snippet (which shows a single `NewTopic("room.7")`) is not the one to copy.

docs/guide/streaming.md in full, for `Events[T]`, `Done`, `Comment`, and Shutdown behaviour of live streams.

docs/reference/pgnotify.md in full, for `Options`, `OnState`, `Run`, `Close` and the lifecycle (`Start: go broker.Run(ctx)`, `Stop: broker.Close`).

docs/guide/getting-started.md (head), for `New`, `Public()`, `Run`, `Listen`.

docs/guide/configuration.md, to read DATABASE_URL and LISTEN. I did not use it (see below).

docs/guide/testing.md "Testing a WebSocket" and docs/reference/bitetest.md (`NewBroker`, `Peer`, `OpenEvents`, `EventStream.Next`), for the in-memory fan-out test.

docs/guide/validation.md and docs/reference/input.md (`Length`), for the 1..500 bound.

docs/reference/app.md (`Service`, `Run`) and observability.md (`SetReady`). `SetReady` is not in app.md, I found it with grep because the guide only says `app.SetReady`.

`go doc` for `Events`, `EventSender`, `Inbox`, `bitetest.Request`, `WSRequest`, `WS`, `Response`: to confirm field names (the reference has them, but `go doc` was faster). `go doc` for the response wrappers: I did not know the name for an empty 204 and found `bites.NoContent` by grepping the `go doc` listing.

examples/chat/main.go, app.go, hub.go for the `var app *bites.App` closure around `OnState` and the Hub shape.

## Compile errors and Registration refusals

None. No compile error, no Registration panic, no vet finding. The first test run failed at runtime for one reason, quoted below.

Test failure on run 1: `event got {ID: Name: Data: Retry:0s Comment:open}`. A `Comment` sent by the SSE function is delivered by `bitetest.EventStream.Next` as an Event with only `Comment` set, so my first `Next()` returned the opening comment, not the message. The fix is a second `Next()` in the test. I only found this because the test failed; the testing guide has no SSE example, and `Next` is documented in reference/bitetest.md only.

## Rules the types did not tell me

`Topic` versus `Topics`: nothing in the signature says a room named by a URL must be a `Topics`. The guide says it in prose ("a name made from data is a key of a Topics"), and the pgnotify example shows a single `NewTopic`, which is the wrong one for this app.

`Topics.Publish` goes through the broker even for a key with no local socket, so the POST handler needs no subscription. Only prose says so. Same for "the publisher's own sockets get it through the broker, there is no local path": with `bitetest.NewBroker()` the same holds, so the test needs no special case.

`Topics.Listen` is how the SSE handler hears a room without a Socket. I found it only because the guide mentions it for caches; there is no SSE-and-Topic example. Its callback must not block, so I put a buffered channel and a non-blocking send between it and the stream. That is boilerplate the framework could own (a `Topics.Events` helper, or `Listen` returning a channel).

`Listen` returns `stop func()` and `Events.Done` is `func()`, so `Done: stop` fits. The guide's "Giving back what the handler took" is where this is taught, and I had to connect it to Listen myself.

An SSE function that waits for its first event does not open the response until something is written. I send `e.Comment("open")` first. The streaming guide states this under `Stream` ("calls Flush to open the response") but `EventSender` has no `Flush`, so the way to do it on `Events` is `Comment`, which I inferred.

Validation of a socket message: a `Text` with `Length` 1..500 on the `Say` message type is checked. An over-long message is not a 400 (there is none after the 101); it closes the socket with 1007 unless `OnMalformed` takes it. The Inbox doc comment says so, but the over-long case being "malformed" is an inference from the test passing. The app as written closes the sender for a long message, which a real chat would soften with `OnMalformed` sending an error line, but `Out` is `Line` only so there is no error frame type without a union. Left as the default.

Wire names: `Line{From, Text, At}` and `Say{Text}` encode as `from`, `text`, `at` and `text` with no tags, which matched the spec. I verified it only through the test's `ReadJSON` into the same Go type, which uses the same codec, so the test would also pass if the names were wrong. The test does assert `"text":"hi"` in the raw SSE data.

Lifecycle: the broker needs the app (`OnState` calls `app.SetReady`) and the app needs the broker (via the Topics), so `main` has `var app *bites.App` assigned after `pgnotify.New`. It works because `OnState` runs from `Run`, which starts later. A reader has to trust that; nothing in the types says `OnState` cannot fire before `app` is assigned. `app.SetReady(false)` before the first connection is also a rule from prose (the app starts ready).

The `Service` `Start` ctx is the service's life ("`go run(ctx)` is the correct body of a worker"), so `Start: go broker.Run(ctx)` is right, and `Stop: broker.Close`. This is in the pgnotify reference. `Close` is documented to be safe if Run was never started. `Run` returns nil on a cancelled context, but I discard its error in `go broker.Run(ctx)`; if it returned an error for a second call it would vanish. `go vet` did not complain.

`SetReady` has effect only with `WithHealth`; without it the call is silent. I set both.

Room key safety: the docs say take a Topics key from what the handler knows, never from a client message. A URL path is client data, so I bounded `Room` with `Length(1, 64)`. A key with a newline (pgnotify refuses it) is returned as the error of `Subscribe` and so becomes a 500 on the handshake or a 500 on Watch, not a 400. I did not test that and did not find where the docs say what status it gets.

Graceful shutdown: nothing to write. `Run` plus `Service` gives the 1001 to every socket and cancels live SSE with `ErrServerClosed` by the guide. I did not test it; the testing guide does not show how to call `Shutdown` in a test with open sockets.

Config: spec asked for `DATABASE_URL` and `LISTEN`. The config module refuses an empty prefix (`config.Env: the prefix is empty, which would read PATH and HOME`) so it would give `CHAT_DATABASE_URL` and `CHAT_LISTEN`, not the names asked for. I used `os.Getenv` and `cmp.Or` for two settings. This is a spec mismatch with the module, not a bug.

## Lines I think are boilerplate

`var app *bites.App` plus the `OnState` closure plus `app.SetReady(false)` (3 lines): the broker-to-readiness link is the same in every pgnotify app and the guide shows the same closure.

The `Service` literal with `Start: go broker.Run(ctx); return nil` and `Stop: broker.Close` wrapped to the `ctx` signature (4 lines): every pgnotify app writes it.

The `Listen` callback with a buffered channel and a non-blocking send, the `Done: stop`, the ticker for `keep-alive` and the opening comment (about 20 lines in `Watch`): all of it is generic "stream a Topics key as SSE".

The `Chat.Join` Subscribe-then-return-Inbox shape, and the matching `say` wrapper that adds `From` and `At`: needed, but the Subscribe error return and the empty-Inbox on error is a pattern.

The three one-line `Length` types (`Room`, `Name`, `Text`): the only way to bound a string, by the guide. Each is also a name an agent must invent and a method it must know.

`In` structs repeated three times with `Path struct{ Room Room }` (Join, Post, Watch).

`newApp(broker bites.Broker)` exists only so a test can pass `bitetest.NewBroker()`.
