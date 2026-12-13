# The life of a Broker and its subscriptions

**BrokerLifecycle.tla models one Broker of a module, its `Run`, its `Close`, a connection that drops and comes back, and the `Deliver`, `Gap` and `Fail` of its subscriptions, so that no `Fail` runs beside a `Deliver`, a gap is told before the payloads that follow it, and a Broker that ended leaves no subscription waiting and no connection open ([ADR 0081](../../docs/adr/0081-rooms-and-server-sent-events-reach-other-instances-through-a-broker.md), [ADR 0096](../../docs/adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)).**

Last verified against the code: 95a667f (2026-12-13)

Verified against the working-tree change of 2026-12-13 for issues 35 and 36 (the commit holding it does not exist yet; move the line above to it). The change is the rule the spec holds: `Run` closes the Broker when it returns, a `Run` after `Close` does not connect, subscriptions are ended only while no `Deliver` runs (natsbroker), and an owed gap is told before the next payload (natsbroker).

Sources: `modules/pg/notify/notify.go` (Broker.Run, Broker.Close, Broker.shutdown, Broker.Subscribe), `modules/natsbroker/natsbroker.go` (Broker.Run, Broker.Close, Broker.dispatch, Broker.catchUp, Broker.endSubscriptions), `modules/redis/broker/broker.go` (Broker.Run, Broker.Close, Broker.shutdown, Broker.endSubscriptions)

## What it models

One Broker and two subscriptions. Each action names the function it stands for:

| Action | Code |
|---|---|
| `Subscribe(s)` | `Broker.Subscribe`: a `Fail` at once when the Broker is closed, else a subscription, owed a gap while there is no connection |
| `RunStart` | the start of `Broker.Run`, which returns `ErrClosed` when `Close` came first |
| `Connect`, `Drop` | the connection is made, or lost: every open subscription is then owed a gap |
| `Gap(s)` | natsbroker's `catchUp`, and the `Gap` calls of the two other brokers' listen loops |
| `DeliverStart(s)`, `DeliverEnd(s)` | the dispatch of one payload |
| `Return` | `Run` returns because its context ended or `Close` was called, and shuts the Broker down |
| `Close`, `CloseReturns` | the two halves of `Broker.Close`: it marks the Broker closed, then waits for `Run` and ends what is left |

Each property is an invariant:

- `FailNeverBesideDeliver`: no subscription has failed while a `Deliver` of it runs.
- `GapBeforeDeliver`: no payload of a new connection is delivered to a subscription that has not been told of the gap.
- `ReturnedIsClosed`: a `Run` that returned on its own left the Broker closed and no subscription open.
- `NothingAfterClose`: once `Close` returned there is no connection and no open subscription.

## What it leaves out

- **pg/notify and redis/broker end subscriptions from the goroutine that delivers**, so their `FailNeverBesideDeliver` and `GapBeforeDeliver` hold by construction. The guards the two plants take out are natsbroker's, whose callbacks run on several goroutines of the client.
- **A subscription the server refuses** (natsbroker): every subscription fails and the Broker connects again. `TestASubscriptionTheServerRefusesMakesTheBrokerNotReadyAndFailsItsSubscriptionsUntilItIsAccepted` holds it.
- **The pause between two connections**, held by the backoff test of each module.
- **`stop`**, a `Publish`, and what a payload holds. The shared conformance suite (`bitetest.TestBroker`) holds them.
- **Payloads queued before a drop and delivered after its gap.** The contract allows it.
- **Delivery across instances**, which is not modelled by this or any other spec.

## Configurations

| File | Expect | Tier | What it checks |
|---|---|---|---|
| `BrokerLifecycle.cfg` | ok | quick | two subscriptions; plants `ShutdownOnReturn`, `RefuseAfterClose`, `FailWaitsForDeliver`, `GapFirst` |

## Calibration

- `ShutdownOnReturn = FALSE` (`Run` returns and leaves the Broker open) fails `ReturnedIsClosed`.
- `RefuseAfterClose = FALSE` (a `Run` after `Close` connects) fails `NothingAfterClose`.
- `FailWaitsForDeliver = FALSE` (subscriptions are ended beside a delivery) fails `FailNeverBesideDeliver`.
- `GapFirst = FALSE` (a payload of the new connection is delivered before the gap is told) fails `GapBeforeDeliver`.

## Conformance

`conform_test.go` drives a real `modules/pg/notify` Broker on the Postgres of `BITES_PG_URL`. `TestARunWhoseContextEndsClosesTheBrokerAfterADeliveryAndAGap` delivers one payload, terminates the listening connection, waits for the gap, ends the context of `Run` and subscribes again. `TestARunAfterCloseMakesNoConnection` closes the Broker and then runs it. Each recorded run is checked to be a behaviour of the spec. The mutations of `FailWaitsForDeliver` and `GapFirst` run natsbroker's own tests, which need `BITES_NATS_URL`.

## How to run it

```sh
cd specs && BITES_PG_URL=... go test ./broker-lifecycle/... && go test -run Configuration .
cd specs && BITES_PG_URL=... BITES_NATS_URL=... go run ./cmd/mutate broker-lifecycle
```
