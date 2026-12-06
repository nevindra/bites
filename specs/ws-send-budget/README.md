# The send budget and the sockets of one client address

**WsSendBudget.tla models the sockets of one instance sending against the app's `Limits.SendBudget` and opening against `Limits.MaxSocketsPerAddr`, so that the budget is never passed, the socket holding the largest queue is the one closed when a frame is refused, the honest sender's frame goes through, and no client address holds more than the cap ([ADR 0037](../../docs/adr/0037-each-sockets-send-queue-is-bounded-and-a-reader-that-falls-behind-is-closed.md), [ADR 0096](../../docs/adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)).**

Last verified against the code: 254e079 (2026-12-06)

Verified against the working-tree change of the 2026-12-06 design review, item 41 (the commit holding it does not exist yet; move the line above to it). The change is the rule the spec holds: a frame the budget refuses closes the socket with the largest queue and is tried again once, and an upgrade is counted per client address.

Sources: `internal/engine/ws.go` (WS.send, WS.overBudget, Server.largestSocket, Server.charge, WS.beginClose, WS.flush, WS.end), `websocket.go` (wsRoute.call, wsAddrCount.acquire, wsAddrCount.release, wsHandler.Closed, wsHandler.Aborted)

## What it models

Three sockets that each open once, two client addresses, and a budget counted in frames (a frame is one unit; `SendQueue` is one socket's own bound). A socket is `idle`, `open`, `closing` (closed by the server, not yet ended), `ended` or `refused` (answered 429 at the upgrade). Each action names the function it stands for:

| Action | Code |
|---|---|
| `Arrive(s, a)` | the upgrade: `wsAddrCount.acquire` counts the address, or the 429 answers it; the count lasts until the socket ends |
| `Send(s)` | `WS.send`: over the socket's own bound it is closed with 1008; otherwise `Server.charge` takes the frame's bytes in one compare-and-swap, or refuses it |
| `Send(s)`, refused | `WS.overBudget`: the scan `Server.largestSocket` finds the socket holding the most; when that is the sender it is closed at once, otherwise the choice is kept for `Retry` |
| `Retry(s)` | `WS.overBudget` after the scan: the chosen socket is closed (`beginClose` drops its queue), the frame is charged again once, and the sender is closed when it still does not fit |
| `Flush(s)` | `WS.flush`: a frame is written and its bytes returned |
| `End(s)` | `WS.end`: the queue is given back and `wsAddrCount.release` returns the address's place |

The scan and the close are separate steps, as in the code: the scan reads each socket's queue one at a time, so another sender or a flusher may act between the choice and the close.

Each property is an invariant of every configuration:

- `BudgetNeverExceeded`: the bytes queued on all sockets never pass `Budget`, whatever order the senders and flushers take.
- `UsedIsSum`: the app's counter is the sum of the sockets' queues, so no byte is lost or counted twice by a close, a drop or an end.
- `AddrCap`: no more than `Cap` sockets of one address are open or closing.
- `TheLargestIsClosedFirst`: a refused frame closes the socket holding the largest queue (the sender, when it ties), so a socket with a short queue is never the one that pays for a socket that never reads.
- `HonestFrameGoesThrough`: a sender is not closed when its frame fits once the chosen socket was closed.

## What it leaves out

- **The bytes a closed socket's batch holds in flight.** They return when the write ends or times out (`Limits.WriteTimeout`), so after the largest socket is closed the budget may still refuse the frame, and the sender is closed. The model returns the whole queue at the close; the code keeps the in-flight batch charged. No property claims the frame goes through then, and `HonestFrameGoesThrough` is stated for the case where it fits.
- **The overdraft of a short inline write and of control frames.** The rest of a frame already partly on the wire and a ping or a Close are queued whatever the budget says (ADR 0037), so `used` in the code may pass the budget by those bytes; the model charges data frames only.
- **A frame's size.** Every frame is one unit. The code's frames differ, and a frame larger than what is left is refused as a smaller one would be.
- **The address's /64 and the proxy header.** An IPv6 address counts as its /64 and a trusted proxy's forwarded address counts (`wsAddrKey`, `wsClientAddr`); the model takes the key as given. `TestAnIPv6ClientCountsAsItsSlash64AndAnotherPrefixIsAnotherClient` holds it.
- **A handler that fails or panics, and a 101 that is not written.** The count is given back (`wsRoute.call`'s deferred release, `wsHandler.Aborted`); the model's `End` is the same step.
- **More than one instance.** Both limits count one instance's sockets and its own budget.

## Configurations

| File | Expect | Tier | What it checks |
|---|---|---|---|
| `WsSendBudget.cfg` | ok | quick | three sockets, two addresses, a cap of one, a budget of three frames over a bound of two each; plants `ChargeGuard`, `CloseLargest`, `RetryAfterClose`, `AddrGuard`; 2,223 distinct states |
| `CapTwo.cfg` | ok | quick | the same with two sockets of one address allowed; 9,231 distinct states |

## Calibration

- `ChargeGuard = FALSE` (a send charges the budget without checking it) fails `BudgetNeverExceeded`.
- `CloseLargest = FALSE` (the sender is closed whatever the others hold) fails `TheLargestIsClosedFirst`: a socket with a short queue pays for one that holds three.
- `RetryAfterClose = FALSE` (the frame is not tried again after the largest was closed) fails `HonestFrameGoesThrough`.
- `AddrGuard = FALSE` (an upgrade is counted but never refused) fails `AddrCap`.

## Conformance

`conform_test.go` drives the real app on bitetest's in-memory connections and records each socket's state as its client and its `OnClose` see it. `TestTheSocketHoldingTheMostIsClosedAndTheHonestSendersFrameGoesThrough` plays the run of the first plant: a socket that never reads is sent six frames, an honest socket's frame is refused by the budget, the first is closed with 1013 and the second's frame is read. `TestAnUpgradeAtTheCapIsRefusedAndTheNextOneGetsInOnceASocketEnded` plays the fourth: a second socket of one address is a 429 and a third gets in once the first ended. Each recorded run is checked as a behaviour of the spec. The mutations in `mutations.json` take each guard out of the code and name the core test that must then fail (`TestAFrameThatWouldPassSendBudgetClosesTheSocketHoldingTheMostAndTheHonestSendersFrameGoesThrough`, `TestAFrameThatWouldPassSendBudgetClosesTheSenderWhenItHoldsTheMost`, `TestAnUpgradeThatWouldPassMaxSocketsPerAddrIsA429NamingTheLimitAndAnEndedSocketFreesItsPlace`).

## How to run it

```sh
cd specs && go test ./ws-send-budget/... && go test -run Configuration .
cd specs && go run ./cmd/mutate ws-send-budget
```
