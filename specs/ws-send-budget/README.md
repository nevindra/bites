# The send budget and the sockets of one client address

**WsSendBudget.tla models the sockets and the event readers of one instance sending against the app's `Limits.SendBudget`, and the sockets opening against `Limits.MaxSocketsPerAddr`, so that the budget is never passed, the queue holding the most is the one closed when a frame is refused, the honest sender's frame goes through, a reader holds no more than its bound and no client address holds more than the cap ([ADR 0037](../../docs/adr/0037-a-slow-reader-is-closed-not-buffered-forever.md), [ADR 0096](../../docs/adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)).**

Last verified against the code: a9e8557 (2026-12-23)

Verified against a9e8557 and the changes after it that queue a frame at its own size, refuse one no queue could take, and (issue #196) send the heartbeat's ping while `OnMessage` runs and end a socket whose client left meanwhile (`WS.lost`, which is the model's `End` after a write that failed).

Sources: `internal/engine/ws.go` (WS.SendFrame, WS.send, WS.overBudget, Server.largest, Server.charge, WS.held, WS.evict, WS.beginClose, WS.flush, WS.end), `internal/engine/queue.go` (NewEventQueue, EventQueue.Push, EventQueue.push, EventQueue.endLocked, EventQueue.drop, EventQueue.Take, EventQueue.Done, EventQueue.Close, EventQueue.held, EventQueue.evict), `internal/realtimehook/realtimehook.go` (Socket.SharedFrame, Events.Frame), `websocket.go` (Socket.Send, wsRoute.call, wsAddrCount.acquire, wsAddrCount.release, wsHandler.Closed, wsHandler.Aborted)

## What it models

Three queues that each open once, two client addresses, and a budget counted in frames (a frame is one unit; `SendQueue` is one queue's own bound). A queue is a socket's or an event reader's (`Readers`). It is `idle`, `open`, `closing` (closed by the server, not yet ended), `ended` or `refused` (a socket answered 429 at the upgrade). Each action names the function it stands for:

| Action | Code |
|---|---|
| `Arrive(s, a)` | the upgrade: `wsAddrCount.acquire` counts the address, or the 429 answers it; the count lasts until the socket ends |
| `Send(s)` | `WS.send`, `EventQueue.push`: over its own bound the socket is closed with 1008 and the reader is ended; otherwise `Server.charge` takes the frame's bytes in one compare-and-swap, or refuses it |
| `Send(s)`, refused | `WS.overBudget`, `EventQueue.push`: the scan `Server.largest` finds the queue holding the most, socket or reader; when that is the sender it is closed at once, otherwise the choice is kept for `Retry` |
| `Retry(s)` | after the scan: the chosen queue is closed (`WS.evict`, `EventQueue.evict` drop what is queued), the frame is charged again once, and the sender is closed when it still does not fit |
| `Flush(s)` | `WS.flush`: a socket's frame is written and its bytes returned |
| `Take(s)` | `EventQueue.Take`: the stream takes all a reader has queued as its next batch |
| `Done(s)` | `EventQueue.Done`: the batch was written and its bytes return, the reader ended meanwhile or not |
| `End(s)` | `WS.end`, `EventQueue.Close`: all it holds is given back and `wsAddrCount.release` returns a socket's address's place |

The scan and the close are separate steps, as in the code: the scan reads each socket's queue one at a time, so another sender or a flusher may act between the choice and the close.

Each property is an invariant of every configuration:

- `BudgetNeverExceeded`: the bytes held by all queues never pass `Budget`, whatever order the senders and flushers take.
- `UsedIsSum`: the app's counter is the sum of what the queues hold, so no byte is lost or counted twice by a close, a drop or an end.
- `AddrCap`: no more than `Cap` sockets of one address are open or closing.
- `TheLargestIsClosedFirst`: a refused frame closes the queue holding the most (the sender's, when it ties), so a short queue is never the one that pays for one that never reads.
- `ReaderBounded`: what waits on a reader, the batch being written included, is within its `SendQueue`.
- `HonestFrameGoesThrough`: a sender is not closed when its frame fits once the chosen socket was closed.

## What it leaves out

- **The bytes a closed socket's batch holds in flight** (a reader's are modelled, `Take` and `Done`). They return when the write ends or times out (`Limits.WriteTimeout`), so after the largest socket is closed the budget may still refuse the frame, and the sender is closed. The model returns the whole queue at the close; the code keeps the in-flight batch charged. No property claims the frame goes through then, and `HonestFrameGoesThrough` is stated for the case where it fits.
- **The overdraft of a short inline write and of a Close.** The rest of a frame already partly on the wire and a Close are queued whatever the budget says (ADR 0037), so `used` in the code may pass the budget by those bytes; the model charges data frames only. A ping and a pong are charged as a frame is and dropped when they do not fit (`WS.control`), so they never pass it, the pings sent while `OnMessage` runs included; a dropped one closes nobody.
- **A frame's size.** Every frame is one unit, and the unit is the bytes the queue holds. The code charges a frame's length, so the two are the same only while a queued frame is in an array of its own length: `WS.SendFrame` copies what it queues and `Socket.SharedFrame` and `Events.Frame` copy a published message once (ADR 0037). The model cannot see a frame that holds more than it is charged; `TestAQueueOfSmallMessagesHoldsTheirBytesAndNotTheBuffersALargeMessageSizedBefore` (package `realtime`) and `TestWhatSendFrameQueuesIsACopyAtTheFramesOwnSizeAndTheQueueIsFullAtSendQueueBytesAndNotBefore` (package `engine`) hold it. The code's frames differ in length, and a frame larger than what is left is refused as a smaller one would be; one larger than `SendQueue` is refused before the queue is looked at and closes nobody (`TestAMessageOverSendQueueIsRefusedNamingTheLimitAndClosesNoSocketAndNoReader`), which in the model is a frame that is never sent.
- **The address's /64 and the proxy header.** An IPv6 address counts as its /64 and a trusted proxy's forwarded address counts (`wsAddrKey`, `wsClientAddr`); the model takes the key as given. `TestAnIPv6ClientCountsAsItsSlash64AndAnotherPrefixIsAnotherClient` holds it.
- **A handler that fails or panics, and a 101 that is not written.** The count is given back (`wsRoute.call`'s deferred release, `wsHandler.Aborted`); the model's `End` is the same step.
- **A reader ended because the broker failed**, which still writes what was queued for it, and the drop of the connection `CloseTimeout` after a reader ends, which is one of the ways `End` happens. `TestAReaderThatNeverReadsItsEndIsDroppedCloseTimeoutLaterAndGivesItsBytesBack` holds the drop.
- **A frame shared by many readers** is charged once for each, as the code charges it.
- **More than one instance.** Both limits count one instance's sockets and its own budget.

## Configurations

| File | Expect | Tier | What it checks |
|---|---|---|---|
| `WsSendBudget.cfg` | ok | quick | three sockets, two addresses, a cap of one, a budget of three frames over a bound of two each; plants `ChargeGuard`, `CloseLargest`, `RetryAfterClose`, `AddrGuard`; 2,223 distinct states |
| `CapTwo.cfg` | ok | quick | the same with two sockets of one address allowed; 9,231 distinct states |
| `Readers.cfg` | ok | quick | one event reader and two sockets; plants `ReaderScanned`, `InFlightCounted`, `ChargeGuard`, `CloseLargest`, `RetryAfterClose`; 5,789 distinct states |

## Calibration

- `ChargeGuard = FALSE` (a send charges the budget without checking it) fails `BudgetNeverExceeded`.
- `CloseLargest = FALSE` (the sender is closed whatever the others hold) fails `TheLargestIsClosedFirst`: a socket with a short queue pays for one that holds three.
- `RetryAfterClose = FALSE` (the frame is not tried again after the largest was closed) fails `HonestFrameGoesThrough`.
- `AddrGuard = FALSE` (an upgrade is counted but never refused) fails `AddrCap`.
- `ReaderScanned = FALSE` (the scan looks at sockets only) fails `TheLargestIsClosedFirst`.
- `InFlightCounted = FALSE` (the batch being written does not count against the reader's bound) fails `ReaderBounded`.

## Conformance

`conform_test.go` drives the real app on bitetest's in-memory connections and records each socket's state as its client and its `OnClose` see it. `TestTheSocketHoldingTheMostIsClosedAndTheHonestSendersFrameGoesThrough` plays the run of the first plant: a socket that never reads is sent six frames, an honest socket's frame is refused by the budget, the first is closed with 1013 and the second's frame is read. `TestAnUpgradeAtTheCapIsRefusedAndTheNextOneGetsInOnceASocketEnded` plays the fourth: a second socket of one address is a 429 and a third gets in once the first ended. `TestTheReaderHoldingTheMostIsEndedAndTheSocketsFrameGoesThrough` plays a run of `Readers.cfg`: an event stream that never reads holds the most, a socket's frame is refused, the stream ends saying so and the frame is read. Each recorded run is checked as a behaviour of the spec. The mutations in `mutations.json` take each guard out of the code and name the core test that must then fail (`TestAFrameThatWouldPassSendBudgetClosesTheSocketHoldingTheMostAndTheHonestSendersFrameGoesThrough`, `TestAFrameThatWouldPassSendBudgetClosesTheSenderWhenItHoldsTheMost`, `TestAnUpgradeThatWouldPassMaxSocketsPerAddrIsA429NamingTheLimitAndAnEndedSocketFreesItsPlace`, and in `realtime` `TestAWebSocketSendThatTheBudgetRefusesEndsTheReaderHoldingTheMostAndGoesThrough` and `TestTheBatchAReaderIsStillWritingCountsAgainstItsSendQueue`).

## How to run it

```sh
cd specs && go test ./ws-send-budget/... && go test -run Configuration .
cd specs && go run ./cmd/mutate ws-send-budget
```
