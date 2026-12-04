# realtime: friction log (model: sonnet)

Started about 03:29 (WIB), green with and without `-race` (also `-race -count=5`) at about 03:30.

## Build rounds to green: 0 failing runs (the first `go vet`/`go test` run passed; `-race` passed first time)

Convention (TASKS.md): a round is a run that ended in an error or a failure; the count is the failing runs before the first run that passed, and the run that passed is not counted.

## Compile errors

None.

## Registration refusals

None.

## Failed tests

None.

## Lookups (go doc / go list, in order)

1. `go get github.com/nevindra/bites/modules/pgnotify`, `go doc -all github.com/nevindra/bites/realtime`: `NewTopics[Line]("room.", broker, TopicsOptions{GapNotice})`, `Topics.Subscribe`, `Topics.Events`, `Topics.Publish`, `ErrBrokerDown`, `LocalBroker`.
2. `go doc -all .../modules/pgnotify`: `pgnotify.New(Options{URL})` is a Component that feeds `/readyz` with the LISTEN connection state through `app.Manage(broker)`.
3. `go doc -all bites.Inbox`, `bites.Socket`, `bites.Events`, `bites.SendOnly`: what a WebSocket handler returns (`bites.Inbox[Msg]` with `OnMessage`), that a malformed message closes the socket with 1007 by default.
4. `go doc -all .../bitetest` (from `hello`): `Dial`, `WS.Send`, `bitetest.Read[T]`, `WS.ExpectClose`, `WS.ExpectNothing`, `Client.Events`, `EventStream.Next`/`TryNext`, `bitetest.NewBroker`, `Broker.Peer`, `Broker.Gap`, `Broker.Fail`.

## Names guessed before looking up, and wrong

None. One thing I had to verify by running: whether a `validate:"min=1,max=500"` tag on the message type of an `Inbox[Say]` closes the socket with 1007 (the `Inbox` doc only says "a message that did not decode"). It does: the 501-character message closes that socket with 1007 and a second socket in the room hears nothing. I did not write an `OnMalformed` or a `CloseError`.

## Notes

- Tests need no Postgres: `newApp(carrier realtime.Broker)` takes any carrier and does `app.Manage(carrier)`; `bitetest.NewBroker()` is a Component too (it has `Ready()`), and `.Peer()` is a second instance on the same bus. `main` gives it `pgnotify.New`. I did not run `main` against a real Postgres for this task (no test uses one, as the task says).
- The 503 is made by checking `errors.Is(err, realtime.ErrBrokerDown)` and returning `bites.ServiceUnavailable(...)` with my own text; the framework's own 503 for `ErrBrokerDown` says only a generic message ("the client reads a generic message" in the docs), so "saying so" needed my own words.
- The "open" comment of an event stream: `Client.Events` returns after the head; I read one `TryNext(0)` (the `: open` comment) before posting, so the stream has joined the room.
- A socket or stream that cannot keep up: the framework's own bounded queue (`Limits.SendQueue`), closing the socket (1008) or ending the stream; nothing of mine. The gap notice: `TopicsOptions.GapNotice`.
- I did not restrict room names beyond 1 to 64 characters; a room name with a newline would be refused by pgnotify's `Accepts` as the error of `Subscribe`/`Publish` (a 500 to the client). Not tested.

## Hardest to guess

- Nothing hard; the `realtime` package doc has the whole shape in its first example. The one non-obvious thing is the type of the WebSocket handler (`func(ctx, In, *Socket[Out]) (Inbox[Msg], error)`), found in the `Router.WebSocket` doc.

## Added after green

- Wire names: the test now reads the raw socket frame and checks `"from":"cy"`, `"text":"hello"`, `"at":`, and that the event stream's data is the same string as the socket's frame.
