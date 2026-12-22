# The order of one key's messages on one instance

**TopicOrder.tla models the goroutines that queue messages of one key of a `Topics` on the sockets and event readers of one instance, so that calls at once reach every subscriber in one order ([ADR 0047](../../docs/adr/0047-a-socket-is-a-handle-and-a-topic-is-a-broadcast.md), [ADR 0081](../../docs/adr/0081-a-topic-reaches-other-instances-through-a-broker-and-postgres-is-a-module.md), [ADR 0096](../../docs/adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)).**

Last verified against the code: 5972dad (2026-12-23)

Verified against the change of issue #196 in the commits that follow 5972dad: the topic's `order` lock is new in it ([#196](https://github.com/nevindra/bites/issues/196) realtime-7).

Sources: `realtime/topic.go` (topic.publishLocal, topic.loadSnap), `realtime/topics.go` (Topics.Publish, Topics.PublishLocal), `internal/engine/ws.go` (Broadcast, sendAll, Deflated, WS.send), `internal/engine/queue.go` (EventQueue.Push)

## What it models

Three publishers with one message each and three subscribers, a subscriber being a socket or an event reader. On a `LocalBroker` each publisher is the goroutine that called `Publish`; with another broker it is the broker's delivery and any `PublishLocal` beside it. Each action names the code it stands for:

| Action | Code |
|---|---|
| `Lock(p)` | `t.order.Lock()` in `topic.publishLocal`, after the message is framed and compressed |
| `Queue(p, s)` | `WS.send` of one socket by a worker of `engine.Broadcast`, or `EventQueue.Push` of one reader, in any order between the subscribers |
| `Unlock(p)` | `t.order.Unlock()`, once `Broadcast` has waited for its workers and every reader has the event |

Each property is an invariant:

- `OneOrder`: two subscribers that were both given two messages were given them in one order, half way through a publish included.
- `NoneTwice`: no subscriber is given a message twice.

## What it leaves out

- **Joining and leaving.** A publish reaches the subscribers it read when it began, so a socket that joins while two publishes run may miss the one that began first and get the other. What it is given is still in the order the others see. Who is in a topic is [`topic-membership`](../topic-membership/README.md)'s.
- **A subscriber closed for a full queue, and one a `SubscribeUnless` function leaves out.** Each is given fewer messages, in the same order.
- **The order inside one socket's queue, and what the flusher writes.** `WS.send` appends under the socket's lock and the flusher writes from the front ([`ws-send-budget`](../ws-send-budget/README.md)).
- **The functions of `Listen`.** They run outside the lock, so on a `LocalBroker` two publishes at once call them at once, as `Topics.Listen` says.
- **The order between instances**, which is the broker's (ADR 0081).

## Configurations

| File | Expect | Tier | What it checks |
|---|---|---|---|
| `TopicOrder.cfg` | ok | quick | three publishers and three subscribers; plants `OrderLock`; 136 distinct states |

## Calibration

- `OrderLock = FALSE` (each publisher queues with no lock, the code until 2026-12-23) fails `OneOrder`: two publishers each reach a different subscriber first.

## Conformance

`conform_test.go` drives the real app over in-memory connections: two sockets and an event reader of one key, three `Publish` calls at once on a `LocalBroker`, and what each subscriber was sent, checked as a behaviour of the spec. One run shows one order, which may come out right without the lock, so the mutation runs `TestTwoSocketsAndAnEventReaderOfAKeySeeOneOrderUnderFourConcurrentPublishers` (package `realtime`): four publishers of 300 messages each, compared position by position.
