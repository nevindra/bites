# The life of a Broker and its subscriptions

**BrokerLifecycle.tla models one Broker of a module, its `Run`, its `Close`, a connection that drops and comes back, a server that refuses the subscription, the `Deliver`, `Gap` and `Fail` of its subscriptions and one publish, so that no `Fail` runs beside a `Deliver`, a gap is told between the payloads of the two connections, a Broker that ended or was refused holds no subscription open, and a refused publish does not return success ([ADR 0081](../../docs/adr/0081-rooms-and-server-sent-events-reach-other-instances-through-a-broker.md), [ADR 0096](../../docs/adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)).**

Last verified against the code: a6ca60c (2026-12-23)

Verified against the change of issue #51 in the commit that follows dbfc352: a gap follows the payloads queued before the loss (natsbroker), a refused subscription ends every subscription of redis/broker as it does of natsbroker, and a publish the NATS server refuses is an error ([#51](https://github.com/nevindra/bites/issues/51) items 1 to 4).

Sources: `modules/pg/notify/notify.go` (Broker.Run, Broker.Close, Broker.shutdown, Broker.Subscribe), `modules/natsbroker/natsbroker.go` (Broker.Run, Broker.Close, Broker.Publish, Broker.runRounds, Broker.write, Broker.send, Broker.tellDropped, Broker.noteRefused, Broker.awaitReport, Broker.dispatch, Broker.catchUp, Broker.lose, Broker.confirm, Broker.arrived, Broker.connected, Broker.refuse, Broker.endSubscriptions), `modules/redis/broker/broker.go` (Broker.Run, Broker.Close, Broker.Subscribe, Broker.refuse, Broker.shutdown, Broker.endSubscriptions)

## What it models

One Broker, its subscriptions and one publish. Each action names the function it stands for:

| Action | Code |
|---|---|
| `Subscribe(s)` | `Broker.Subscribe`: a `Fail` at once when the Broker is closed or refused, else a subscription, owed a gap while there is no connection |
| `RunStart` | the start of `Broker.Run`, which returns `ErrClosed` when `Close` came first |
| `Connect`, `Drop` | the connection is made and the subscription confirmed, or lost (natsbroker's `lose`) |
| `Arrive(s)` | the client queues a payload of the connection it has |
| `Gap(s)` | natsbroker's `catchUp` after `confirm` or `arrived`, and the `Gap` calls of the two other brokers' listen loops |
| `DeliverStart(s)`, `DeliverEnd(s)` | the dispatch of one payload |
| `Deny`, `Allow` | the server takes the permission to subscribe, or gives it back |
| `Refuse` | `Broker.refuse` of redis/broker and natsbroker |
| `Return` | `Run` returns because its context ended or `Close` was called, and shuts the Broker down |
| `Close`, `CloseReturns` | the two halves of `Broker.Close`: it marks the Broker closed, then waits for `Run` and ends what is left |
| `Send`, `Answer`, `Later`, `Handle` | natsbroker's `Publish` (its message is written by the goroutine of the rounds), the client's reader (the refusal of this round's message, then one that follows its PING, such as the subscription's) and its error handler (`noteRefused`) |
| `ReadLast`, `Register`, `Confirm` | natsbroker's `awaitReport` and `runRounds`; `Register` is a step of its own only with `AwaitUnderLock = FALSE` |

Each property is an invariant:

- `FailNeverBesideDeliver`: no subscription has failed while a `Deliver` of it runs.
- `DeliveredBetweenItsGaps`: a payload is delivered after the gap of every loss before its connection, and before the gap of every loss after it.
- `ReturnedIsClosed`: a `Run` that returned on its own left the Broker closed and no subscription open.
- `NothingAfterClose`: once `Close` returned there is no connection and no open subscription.
- `RefusedHoldsNone`: while the Broker knows the server refuses it, no subscription is open.
- `RefusedIsSaid`: a publish the server refused does not return success.
- `AReportWaitedForComes`: a round never waits for a report the error handler has already passed.

## What it leaves out

- **pg/notify and redis/broker deliver and tell gaps on one goroutine**, so their order holds by construction. The order plants take out natsbroker's guards, whose callbacks run on several goroutines of the client.
- **pg/notify has no subscription a server refuses alone**: a `LISTEN` needs no permission.
- **A connection lost while a gap is being told** is told after the next one, and a gap already under way runs to its end though the connection just dropped.
- **A client's last error that is not the refusal**: a slow consumer between a refused publish and its PONG hides the refusal from that round, and the next publish of the subject reports it.
- **NATS dropping payloads because deliveries ran behind**, whose gap natsbroker tells once the backlog is delivered and at most once a second. It adds no actor to the life of a Broker: the gap goes out under the same locks as any other, so no `Gap` runs after a `Fail`. The count and the timer are held by the module's tests.
- **The pause between two connections**, held by the backoff test of each module.
- **`stop`**, and what a payload holds. The shared conformance suite (`bitetest.TestBroker`) holds them.
- **Delivery across instances**, which is not modelled by this or any other spec.

## Configurations

| File | Expect | Tier | What it checks |
|---|---|---|---|
| `BrokerLifecycle.cfg` | ok | quick | two subscriptions, one loss, a refusing server; plants `ShutdownOnReturn`, `RefuseAfterClose`, `FailWaitsForDeliver`, `GapFirst`, `RefuseFails`; 11,244 distinct states |
| `BrokerLifecycle_order.cfg` | ok | quick | one subscription, two losses, two queued payloads; plants `GapFirst`, `OldFirst`; 1,031 distinct states |
| `BrokerLifecycle_publish.cfg` | ok | quick | one publish the server may refuse and a refusal that follows it; plants `AwaitReport`, `AwaitUnderLock`; 741 distinct states |

## Calibration

- `ShutdownOnReturn = FALSE` (`Run` returns and leaves the Broker open) fails `ReturnedIsClosed`.
- `RefuseAfterClose = FALSE` (a `Run` after `Close` connects) fails `NothingAfterClose`.
- `FailWaitsForDeliver = FALSE` (subscriptions are ended beside a delivery) fails `FailNeverBesideDeliver`.
- `GapFirst = FALSE` (a payload of the new connection is delivered before the gap is told) fails `DeliveredBetweenItsGaps`.
- `OldFirst = FALSE` (a gap is told while payloads queued before the loss wait, the rule until 2026-12-15) fails `DeliveredBetweenItsGaps`.
- `RefuseFails = FALSE` (a refused Broker keeps its subscriptions, redis/broker until 2026-12-15) fails `RefusedHoldsNone`.
- `AwaitReport = FALSE` (a round confirms on the PONG alone) fails `RefusedIsSaid`.
- `AwaitUnderLock = FALSE` (the client's last error is read, and awaited a step later) fails `AReportWaitedForComes`.

## Conformance

`conform_test.go` drives a real `modules/pg/notify` Broker on the Postgres of `BITES_PG_URL` and a real `modules/redis/broker` Broker on the Redis of `BITES_REDIS_URL`. `TestARunWhoseContextEndsClosesTheBrokerAfterADeliveryAndAGap` delivers one payload, terminates the listening connection, waits for the gap, ends the context of `Run` and subscribes again. `TestARunAfterCloseMakesNoConnection` closes the Broker and then runs it. `TestARefusedSubscriptionEndsEverySubscriptionAndTheBrokerRecovers` takes the channels from the Broker's Redis user, subscribes while it is refused and gives them back. Each recorded run is checked to be a behaviour of the spec under `BrokerLifecycle.cfg`. The mutations of `FailWaitsForDeliver`, `GapFirst`, `OldFirst`, `AwaitReport` and `AwaitUnderLock` run natsbroker's own tests, which need `BITES_NATS_URL`.

## How to run it

```sh
cd specs && BITES_PG_URL=... BITES_REDIS_URL=... go test ./broker-lifecycle/... && go test -run Configuration .
cd specs && BITES_PG_URL=... BITES_REDIS_URL=... BITES_NATS_URL=... go run ./cmd/mutate broker-lifecycle
```
