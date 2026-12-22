# Who is in a topic and whether it listens

**TopicMembership.tla models one key of a `Topics`: the sockets in it, the entry each socket keeps to leave it by (what `MaxKeysPerSocket` counts), a `Listen` function and the key's subscription to the broker, so that no call order leaves a socket with an entry for a topic it is not in, an ended socket stays in none, a socket that joined is in a topic that listens, and a function is not left unheard ([ADR 0047](../../docs/adr/0047-a-socket-is-a-handle-and-a-topic-is-a-broadcast.md), [ADR 0081](../../docs/adr/0081-a-topic-reaches-other-instances-through-a-broker-and-postgres-is-a-module.md), [ADR 0096](../../docs/adr/0096-a-rule-kept-by-several-actors-has-a-tla-spec-the-code-is-held-to.md)).**

Last verified against the code: 0d0ebbb (2026-12-17)

Verified against the change of issue #52 in the commit that follows dbfc352: a subscription the broker ends, and not because it was closed, is retried for a key that a `Listen` function holds ([#52](https://github.com/nevindra/bites/issues/52) item 3).

Read again for the change of issue #196 (2026-12-23): the topic gained the `order` lock, held over the queueing of one message and never together with the topic's own; its rule is [`topic-order`](../topic-order/README.md)'s.

Sources: `realtime/topic.go` (topic.subscribe, topic.unsubscribe, topic.leave, topic.changed, topic.sync, topic.listen, topic.listenToBroker, topic.fail, topic.retryListeners, topic.resubscribe, topic.closeAll), `internal/engine/ws.go` (WS.Join, WS.Forget, WS.end)

## What it models

Two sockets that are open until they end, two callers on goroutines of their own, one `Listen` function that comes and goes, one key, one subscription. Each action names the function it stands for:

| Action | Code |
|---|---|
| `Subscribe(c, s)` | `topic.subscribe`: the socket goes into the map and `WS.Join` records its entry, both under the topic's lock |
| `Sync(c)` | `topic.sync(true)` under its own lock: subscribes a topic with members, and replaces a subscription the broker ended for good |
| `Unsubscribe(c, s)` | `topic.unsubscribe`: out of the map and `WS.Forget`, both under the topic's lock |
| `Changed(c)` | `topic.changed`: stops the subscription of a topic with nothing in it, and replaces none |
| `End(s)` | `WS.end`: the socket calls the leave function of each entry it keeps |
| `Listen`, `Unlisten` | `topic.listen` and the `stop` it returns |
| `Fail(r)` | `topic.fail`: the subscription is marked dead; `r` is false when the broker was closed |
| `List` | `topic.retryListeners`, which arms the retry, and `topic.closeAll`: the sockets in the topic now are listed, to be closed with 1011 |
| `Retry` | `topic.resubscribe`: the timer replaces the ended subscription of a key a function still holds |

`Join(c)` and `Forget(c)` are the steps a planted bug splits off.

Each property is an invariant, read when no call is half way:

- `EntryIffMember`: a socket keeps one entry for the topic when it is in it and none when it is not, so no subscription order spends `MaxKeysPerSocket`.
- `EndedIsNowhere`: a socket that has ended is in no topic.
- `JoinedIsSubscribed`: a socket in the topic and not listed to be closed is in a topic whose subscription is live.
- `ListenedIsHeld`: a key with a function has a subscription, live or ended.
- `ListenedHearsAgain`: a key with a function whose subscription ended, and not because the broker was closed, has a retry waiting.

## What it leaves out

- **Event readers.** They keep a key subscribed and join as a socket does; they keep no entry in a socket.
- **The waits between retries, and the gap notice after one.** The spec says that a retry waits, not for how long.
- **A second function.** One is enough to keep the key.
- **A `LocalBroker`.** A topic on one subscribes to nothing.
- **`SocketOwners`' subscription.** It replaces a failed one by the same rule (`owners.sync`), held by `TestASocketAddedAfterABrokerEndedASocketOwnersSubscriptionForGoodIsClosedByAnOrderFromAPeer`.
- **The order inside `topic.fail`.** The mark is stored before the sockets are listed, so a join between the two sees it; no test can stand between them, so no plant takes them apart.
- **More than one key.** Each has its own lock and its own subscription.

## Configurations

| File | Expect | Tier | What it checks |
|---|---|---|---|
| `TopicMembership.cfg` | ok | quick | two sockets and two callers; plants `JoinUnderLock`, `EndedRefused`, `ResubscribeOnJoin`, `RetryForListeners`; 25,400 distinct states |

## Calibration

- `JoinUnderLock = FALSE` (the socket's entry is recorded after the topic's lock is let go) fails `EntryIffMember`: an unsubscribe between the two forgets an entry that does not exist yet.
- `EndedRefused = FALSE` (an ended socket stays in the map) fails `EntryIffMember`.
- `ResubscribeOnJoin = FALSE` (the dead subscription is kept while the key has members) fails `JoinedIsSubscribed`.
- `RetryForListeners = FALSE` (nothing retries for a function, the rule until 2026-12-15) fails `ListenedHearsAgain`.

## Conformance

`conform_test.go` drives the real app on bitetest's in-memory connections and broker, and records each socket's state as its `OnClose` sees it and the subscription as the broker and `Topics.Len` see it. It plays the run of the third plant (the broker ends the subscription, a second socket joins while the first is closing, the key subscribes again, and both leave) and the run of the fourth: a key only a function holds is ended for a revoked credential, subscribes again, is ended by a closed broker, and is left. The mutations in `mutations.json` name the test in `realtime` that must fail with each guard gone. The one for `JoinUnderLock` fails a race test, which meets the window within its 300 rounds.

## How to run it

```sh
cd specs && go test ./topic-membership/... && go test -run Configuration .
cd specs && go run ./cmd/mutate topic-membership
```
