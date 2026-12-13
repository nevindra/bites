# Who is in a topic and whether it listens

**TopicMembership.tla models one key of a `Topics`: the sockets in it, the entry each socket keeps to leave it by (what `MaxKeysPerSocket` counts) and the key's subscription to the broker, so that no call order leaves a socket with an entry for a topic it is not in, an ended socket stays in none, and a socket that joined is in a topic that listens ([ADR 0047](../../docs/adr/0047-a-socket-is-a-handle-and-a-topic-is-a-broadcast.md), [ADR 0081](../../docs/adr/0081-a-topic-reaches-other-instances-through-a-broker-and-postgres-is-a-module.md), [ADR 0096](../../docs/adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)).**

Last verified against the code: 95a667f (2026-12-13)

Verified against the working-tree change of issues #33 and #34 (the commit holding it does not exist yet; move the line above to it). The change is the rule the spec holds: the map and the socket's entry change under the topic's lock, and a join replaces a subscription the broker ended for good ([#34](https://github.com/nevindra/bites/issues/34) items 1 and 2).

Sources: `realtime/topic.go` (topic.subscribe, topic.unsubscribe, topic.leave, topic.changed, topic.sync, topic.fail, topic.closeAll), `internal/engine/ws.go` (WS.Join, WS.Forget, WS.end)

## What it models

Two sockets that are open until they end, two callers on goroutines of their own, one key, one subscription. Each action names the function it stands for:

| Action | Code |
|---|---|
| `Subscribe(c, s)` | `topic.subscribe`: the socket goes into the map and `WS.Join` records its entry, both under the topic's lock |
| `Sync(c)` | `topic.sync(true)` under its own lock: subscribes a topic with members, and replaces a subscription the broker ended for good |
| `Unsubscribe(c, s)` | `topic.unsubscribe`: out of the map and `WS.Forget`, both under the topic's lock |
| `Changed(c)` | `topic.changed`: stops the subscription of a topic with nothing in it, and replaces none |
| `End(s)` | `WS.end`: the socket calls the leave function of each entry it keeps |
| `Fail` | `topic.fail`: the subscription is marked dead |
| `List` | `topic.closeAll`: the sockets in the topic now are listed, to be closed with 1011 |

`Join(c)` and `Forget(c)` are the steps a planted bug splits off.

Each property is an invariant, read when no call is half way:

- `EntryIffMember`: a socket keeps one entry for the topic when it is in it and none when it is not, so no subscription order spends `MaxKeysPerSocket`.
- `EndedIsNowhere`: a socket that has ended is in no topic.
- `JoinedIsSubscribed`: a socket in the topic and not listed to be closed is in a topic whose subscription is live.

## What it leaves out

- **Event readers and `Listen` functions.** They keep a key subscribed and join as a socket does; they keep no entry in a socket.
- **A `LocalBroker`.** A topic on one subscribes to nothing.
- **`SocketOwners`' subscription.** It replaces a failed one by the same rule (`owners.sync`), held by `TestASocketAddedAfterABrokerEndedASocketOwnersSubscriptionForGoodIsClosedByAnOrderFromAPeer`.
- **The order inside `topic.fail`.** The mark is stored before the sockets are listed, so a join between the two sees it; no test can stand between them, so no plant takes them apart.
- **More than one key.** Each has its own lock and its own subscription.

## Configurations

| File | Expect | Tier | What it checks |
|---|---|---|---|
| `TopicMembership.cfg` | ok | quick | two sockets and two callers; plants `JoinUnderLock`, `EndedRefused`, `ResubscribeOnJoin`; 6,408 distinct states |

## Calibration

- `JoinUnderLock = FALSE` (the socket's entry is recorded after the topic's lock is let go) fails `EntryIffMember`: an unsubscribe between the two forgets an entry that does not exist yet.
- `EndedRefused = FALSE` (an ended socket stays in the map) fails `EntryIffMember`.
- `ResubscribeOnJoin = FALSE` (the dead subscription is kept while the key has members) fails `JoinedIsSubscribed`.

## Conformance

`conform_test.go` drives the real app on bitetest's in-memory connections and broker, and records each socket's state as its `OnClose` sees it and the subscription as the broker and `Topics.Len` see it. It plays the run of the third plant: the broker ends the subscription, a second socket joins while the first is closing, the key subscribes again, and both leave. The mutations in `mutations.json` name the test in `realtime` that must fail with each guard gone. The one for `JoinUnderLock` fails a race test, which meets the window within its 300 rounds.

## How to run it

```sh
cd specs && go test ./topic-membership/... && go test -run Configuration .
cd specs && go run ./cmd/mutate topic-membership
```
