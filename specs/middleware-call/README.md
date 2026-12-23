# A middleware that returns before its next.Call

**MiddlewareCall.tla models a middleware that runs `next.Call` on goroutines of its own, so that a Call runs the rest of the chain only for the request its Next was made for and only until that request's pooled state is given back, one Call at a time, and a middleware that waits for a Call is always woken ([ADR 0022](../../docs/adr/0022-middleware-sees-a-request-view-and-returns-a-response-value.md), [ADR 0008](../../docs/adr/0008-no-pooled-object-reaches-the-user.md), [ADR 0096](../../docs/adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)).**

Last verified against the code: fe014b4 (2026-12-18)

Written with the change that made the rule hold, which comes after the commit above: the code before it had none of the five guards but a look at the request's generation when a Call began.

Read again for the idempotency middleware that asks whether the route lets a duplicate in ([ADR 0090](../../docs/adr/0090-a-write-sent-again-with-the-same-idempotency-key-is-answered-with-the-first-answer.md)): `chainRun.release` also clears the `probe` of the run, under the same lock and after the same new generation as the other fields, and `chainRun.serveRoute` runs the Providers alone while it is set. Who may call and when the request ends are the same, so the model is unchanged.

Sources: `middleware.go` (Next.Call, layer.leave, chainRun.makeLayers, chainRun.serveLayer, chainRun.release)

## What it models

One middleware's place in the chain, its layer, over two requests that use the same pooled state, and two goroutines that hold the Next of the first. The layer has one word: the turn it was opened for, and closed, open or busy.

| Action | Code |
|---|---|
| `Enter(g)` | `Next.Call`: the compare and swap of the word, open in the Next's turn to busy |
| `Leave(g)`, `Wake(g)` | `layer.leave`: busy back to open, or, when the layer was closed meanwhile, the wake of the middleware's goroutine |
| `Close`, `Woken` | the deferred end of `chainRun.serveLayer`: the word is swapped to closed, and a word that was busy makes the goroutine wait |
| `Release`, `Open2` | `chainRun.release`, and `chainRun.serveLayer` opening the same layer for the next request |
| `Look(g)`, `Mark(g)` | the bug of `EntersInOneStep = FALSE`, not in the code |

Each property is an invariant:

- `InsideItsRequest`: a goroutine is inside a Call only for request 1 and only while its middleware serves or waits.
- `OneCall`: two goroutines are never inside at once.
- `NoLostWake`: a middleware that waits has a Call that is still inside, or its wake.

## What it leaves out

- **The layers around and inside this one.** An inner layer's Serve runs inside the Call of this one, so its close comes before this Call leaves; an outer one waits for the Call this layer is in.
- **The engine's buffer.** What a Call writes is safe because no other goroutine is past the close; which of two Calls one after the other is answered is a count on one goroutine (`chainRun.answer`), held by `TestAMiddlewareThatCallsNextTwiceAnswersWithTheLastResponseAndNeverMixesTwo`.
- **A panic**, whose unwinding runs the same `leave` and the same close.
- **The deadline of `bites.Timeout`**, which cancels a context and calls next on its own goroutine ([`handler-timeout`](../handler-timeout/README.md)).

## Configurations

| File | Expect | Tier | What it checks |
|---|---|---|---|
| `MiddlewareCall.cfg` | ok | quick | two goroutines, two requests; plants `EntersInOneStep`, `ChecksTurn`, `WaitsForCall`, `OneAtATime`, `LeaveWakes`; 65 distinct states |

## Calibration

- `EntersInOneStep = FALSE` (a look at the word, then the mark) fails `InsideItsRequest`.
- `ChecksTurn = FALSE` (the word says open or not, and not for which turn) fails `InsideItsRequest`.
- `WaitsForCall = FALSE` (the middleware's return does not wait) fails `InsideItsRequest`.
- `OneAtATime = FALSE` (a busy layer admits a Call) fails `OneCall`.
- `LeaveWakes = FALSE` (a Call that finds its layer closed says nothing) fails `NoLostWake`.

## Conformance

`conform_test.go` serves a real app over the in-memory connection, with one route whose middleware hands its Next to goroutines and answers a 503. A run for each of `WaitsForCall` (with `LeaveWakes`), `ChecksTurn` and `OneAtATime` holds the handler on a channel; 400 seeded runs let the return fall anywhere among two calls and send a second request on the connection. The tests in `middleware_test.go` named in `mutations.json` hold each guard on its own.

## How to run it

```sh
cd specs && go test ./middleware-call/... && go test -run Configuration .
cd specs && go run ./cmd/mutate middleware-call
```
