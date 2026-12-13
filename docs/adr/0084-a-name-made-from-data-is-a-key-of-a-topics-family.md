# A name made from data is a key of a Topics family, and a Topic can leave one Socket out of a message

A topic was first a single `Topic`, a name the code knows: it existed where it had Sockets, and an application that needed a room per id, or the frames of one User, kept a map of Topics of its own and dropped each when it emptied (`examples/chat` had that map). An application built on bites then gave two pieces of feedback. "A Topic's message type must now be all `Opt`, so a frame is written twice": it published bytes it had encoded itself to names it held no Topic for, and asked for `PublishTo(broker, name, v)`. "A Topic delivers one frame to every socket, so something for one socket needs a Topic of its own": the Topic per User, with a `LISTEN` of its own for each. A third item, "A Topic cannot skip a socket, so everyone but the ones who muted is not a Topic", had it leave the Topic and keep a map of Sockets per Space with a mute set, about 60 lines. Decided on 2026-11-04 and built; revised 2026-12-03, when the family became the one type of the package `realtime` ([ADR 0047](0047-a-socket-is-a-handle-and-a-topic-is-a-broadcast.md)).

**Decision.**

- **`realtime.Topics[Out]` is the one family of topics, each named by a key.** A key is known at run time (a room's id, a User's id) or is a constant for a name the code knows (`rooms.Publish("lobby", v)`). Each key is a topic: the Sockets that `Subscribe` added, the event streams that `Events` answered and the functions that `Listen` added, made when its first one joins and dropped when its last leaves. The family keeps only the keys that have one on this instance, and the map itself is set to nil when empty, because a Go map does not shrink and the busiest moment of a family would otherwise stay in memory. Every family is made by `NewTopics[Out](prefix, broker, TopicsOptions[Out]{...})`, whose key `k` is the broker name `prefix+k` on every instance; an application of one process gives it `realtime.NewLocalBroker()` ([ADR 0081](0081-a-topic-reaches-other-instances-through-a-broker-and-postgres-is-a-module.md)). A `Topics` that `NewTopics` did not make returns an error from every method that can fail, saying how to make it.

  ```go
  func NewTopics[Out any](prefix string, broker Broker, o TopicsOptions[Out]) *Topics[Out]
  type TopicsOptions[Out any] struct {
      Resolve    func(key string, v Out) (Out, bool)
      GapNotice  func(key string) Out
      MaxPayload int
      Log        *slog.Logger
  }
  func (ts *Topics[Out]) Subscribe(key string, s *bites.Socket[Out]) error
  func (ts *Topics[Out]) SubscribeUnless(key string, s *bites.Socket[Out], skip func(v Out) bool) error
  func (ts *Topics[Out]) Unsubscribe(key string, s *bites.Socket[Out])
  func (ts *Topics[Out]) Events(key string) (bites.Events[Out], error)
  func (ts *Topics[Out]) Listen(key string, fn func(Out)) (stop func(), err error)
  func (ts *Topics[Out]) Publish(key string, v Out) error
  func (ts *Topics[Out]) PublishLocal(key string, v Out) error
  func (ts *Topics[Out]) Len(key string) int
  func (ts *Topics[Out]) Keys() int
  ```

- **`Publish(key, v)` goes straight to the broker under `prefix+key`, whether or not this instance has a subscriber of `key`.** That is what a single Topic could not do, since it existed only where it had Sockets: the instance that publishes to a User's frames is rarely the one that holds the User's Socket. A key with no subscriber anywhere is no error and costs a publish and nothing else. On a `LocalBroker` it reaches this instance's subscribers of the key at once, `Resolve` run on it, and never blocks.
- **A key is checked, not refused at Registration, because it comes from data.** `Subscribe`, `SubscribeUnless`, `Events` and `Listen` return an error for an empty key and for one the broker's `Accepts` refuses, and subscribe nothing; `Publish` returns the same errors. A broker that reads a character in a name as something else refuses it here: `natsbroker` refuses a key with `*`, `>`, a space or an empty part between dots, since NATS would read the first two as wildcards ([ADR 0094](0094-a-nats-broker-is-a-module-with-at-most-once-delivery-and-a-name-is-its-subject.md)), so a key that may hold them is encoded (hex, or `base64.RawURLEncoding`) before it is given to the family. A program whose broker is optional (an App built only to write its API document) gives a `LocalBroker`; a nil broker given to `NewTopics` stays a panic, since in production it is a mistake.
- **`Resolve` and the gap notice are the family's options, given at construction.** `Resolve` applies to every key, including those made later, and is given the key the message was published to (revised 2026-11-05: a resolver of a family must know which room or conversation a reference belongs to, and a message that repeated its key only so it could be resolved would write it twice). Since 2026-12-03 it is a field of `TopicsOptions[Out]`, so no message is delivered before it is set ([ADR 0081](0081-a-topic-reaches-other-instances-through-a-broker-and-postgres-is-a-module.md) has the rule and what it replaced).
- **A gap is told once for each key that has a subscriber here.** The family sends `TopicsOptions.GapNotice(key)` to the Sockets, event readers and functions of each key it holds, usually a message that makes that key's clients read their state again. With no `GapNotice` the gap is logged at Warn, at most once a second whatever the number of keys, so a thousand rooms do not write a thousand lines.
- **A key is read by a browser as well as by a socket.** `Events(key)` returns the `Events[Out]` a handler returns for a Server-Sent Events reader of the key, held to a Socket's bounds ([ADR 0030](0030-streaming-is-a-return-type.md)), and `Listen(key, fn)` lets the server's own code hear the key (below).
- **How a key is dropped without a race.** A `pending` count on each key's entry lets a `Subscribe` that has taken the entry but not yet added its Socket keep the topic from being dropped under it. The family's lock is never held while a Socket joins or leaves: a Socket that has already ended leaves its topic at once, synchronously, and leaving takes the family's lock to drop the topic, so holding it across the join would deadlock.

**`Topics.SubscribeUnless(key, s, skip func(v Out) bool)` leaves one Socket out of a key's messages** (a revision of [ADR 0047](0047-a-socket-is-a-handle-and-a-topic-is-a-broadcast.md), edited there in place). It is for what differs from one Socket to the next on a key they share: the people a User muted or blocked, or the language of a User.

- `skip` reads the User's current state, so muting needs no new subscription. Calling `SubscribeUnless` again replaces the function, and `Subscribe` takes it away. A nil `skip` panics.
- `skip` runs outside the topic's lock, on the goroutine that delivers (the broker's, or the publisher's on a `LocalBroker`), for each message, so it must be quick and must not block or change the message.
- A panic in `skip` is recovered, logged at Error, and leaves that Socket out of that message: it fails closed, because a filter that fails must not let through what it was meant to hold back.
- The message is still encoded and framed once, and a message every Socket skips is not encoded at all. The functions are kept in a second map, only for the Sockets that have one, so a key with none pays one nil map and nothing more per `Publish`.

**Two leaks found by the probe and fixed with it** ([`docs/research/topic-cost`](../research/topic-cost/README.md)). `bitetest.Broker`'s `stop` marked a subscription dead and kept it, holding the Topic (613 B a key left after its last Socket); it now forgets the subscription. The engine's `WS.Forget` shifted a Socket's list of Topics without clearing the last slot, so a Socket kept alive the last Topic it left; it now clears it. Without both, "dropped when its last Socket leaves" would have been false in memory.

**Refusals** (rows of `refusal_test.go`, each ending `registered at <file:line>`):

- `realtime.NewTopics: the prefix is empty: give the start every instance puts before a key, such as "room.", so the names of this family are not those of another`
- `realtime.NewTopics "room.": the broker is nil: give the Broker this family publishes through, realtime.NewLocalBroker() for an application of one process`
- `realtime.NewTopics "room.": MaxPayload is -1, which is not a limit: give a positive number of bytes, or zero for 1 MiB`
- `realtime.NewTopics "room.": the message type <T> cannot be sent through a broker: <the codec's reason>: use a type a Socket can send, without channel or function fields`
- `Topics.SubscribeUnless` with a nil `skip` panics with `realtime: Topics.SubscribeUnless: skip is nil: give the function that leaves this socket out of a message, or use Subscribe for every message`, and `Topics.Listen` with a nil `fn` with `realtime: Topics.Listen: fn is nil: ...`.

**What it costs** ([ADR 0003](0003-the-trade-budget.md)). Neither axis moves: nothing is added to a connection, a route or a request. Allocations of `Publish` are unchanged for a key with no `SubscribeUnless` function (`TestAPublishToManySubscribersBuildsTheFrameOnceAndCostsTheSameForOneAsForAHundred`). Memory, measured with the probe ([`docs/research/topic-cost`](../research/topic-cost/README.md)) on an AMD Ryzen 7 9700X, Go 1.27.3, at commit f7ac6c3 with the working tree of 2026-11-04, pinned to cores 2,3,10,11, three runs, for the types of that date: a zero `Topic` 120 B (104 before, two more words), an idle `NewTopic` 320 B (304 before), a key of a brokered `Topics` with its one Socket 783 B, **0 B left once the last Socket of every key has left**, and a `SubscribeUnless` function 37 B. A topic per User through a `Topics` costs what the hand-made map cost with the code gone. The key of the package `realtime` holds a reader map beside its Socket map, nil until a reader joins. The probe, rewritten to that package and run against its own old version at 2e9ce09 in one session (Go 1.27.4, the same machine and cores, three runs each, every run equal to the byte, 2026-12-03): a key of a brokered `Topics` with its one Socket **735 B** (879 B at 2e9ce09 the same day), a key on a `LocalBroker` with its Socket 511 B, each further Socket in a key 37 B, a `SubscribeUnless` function 37 B, and still **0 B left** once the last Socket of every key has left.

**Scenarios it was put against.**

- _A hostile client creating keys._ It cannot: a key comes from the handler (the User's id from a Provider, a room id the handler checked), never from a message, and the family keeps only keys that have a subscriber, which the connection limits bound ([ADR 0005](0005-our-own-http1-engine-with-a-goroutine-per-connection.md)). A handler that passes a client-chosen string straight to `Subscribe` is the application's mistake, and the guide says to check it first.
- _A key with no subscriber anywhere._ `Publish` costs the encoding and one `Broker.Publish`; no topic is made on any instance, and nothing is left behind.
- _A gap with thousands of keys._ The `GapNotice` of each key that has a subscriber here is sent once, and a family with no `GapNotice` writes one Warn line a second at most.
- _A Socket closing while it subscribes._ It leaves at once, synchronously, from inside the join; the `pending` count keeps the topic from being dropped between the entry being taken and the Socket added, and the family's lock is not held across the join. Tested in `realtime/topics_test.go`.
- _A filter that panics._ The Socket is left out of that message and an Error line says why; the other Sockets get it, and the next message runs the filter again.
- _A message every Socket skips._ It is not encoded; `Publish` returns without a frame.

**What it fails at.**

- **The broker subscription churn of a topic per User.** A brokered key has one broker subscription while it has a subscriber, so a family of a topic per User is one `LISTEN` bookkeeping entry per User connected, the same as a hand-made Topic per User was. With `pg/notify` that is a map entry on the one shared channel, not a Postgres `LISTEN`, but every instance still receives and discards the notifications of keys it has no subscriber for ([ADR 0081](0081-a-topic-reaches-other-instances-through-a-broker-and-postgres-is-a-module.md)). A rate the database cannot carry for all instances needs a channel per shard, which is not built.
- **The prefix must not begin another family's.** The key `lobby.7` of a family `room.` and the key `7` of a family `room.lobby.` are the same broker name. Nothing can see another instance's names, so the refusal cannot be made; the doc comment says to give each family a prefix of its own, ending in a separator.
- **A filter is not a security boundary for what the topic carries.** `SubscribeUnless` holds back what a User chose not to see. A message that a non-member must never receive belongs on a key the non-member is not in.
- **`skip` runs on the delivering goroutine for every Socket that has one**, so a slow `skip` slows the delivery for the whole key; a key of ten thousand Sockets each with a filter costs ten thousand calls a message.

**Considered and what was rejected.**

- **`bites.PublishTo[Out](broker, name, v)`** (what the application asked for): it publishes, but each application would still keep its own map of Topics per name and drop them when empty, which is the code every application rewrites, and it would be a second way to publish to a topic's name ([principle 1](0077-four-principles-in-the-order-they-win.md)).
- **Making `NewTopic` itself cheap and leaving the map to the application:** it is cheap (320 B), but the map, the lock, the drop on empty and the race between a join and a drop are the work this ADR is meant to save.
- **`Topic.PublishExcept(v, keep func(*Socket) bool)`:** the publisher would need to know each Socket's User at every call, and on another instance it holds no Socket.
- **One filter in the family's options for every Socket:** it would have to look each Socket's User up on every message; a function given with the Socket already holds the User.
- **Letting `skip` fail open:** a filter that panics would let through what it was meant to hold back; failing closed is the safe side ([principle 2](0077-four-principles-in-the-order-they-win.md)).
- **`Topics.Resolve(fn func(Out) (Out, bool))` without the key** (the first form): the resolver of a family had to find the key inside the message, so every message of a room repeated its room id. A key parameter costs nothing to a program that ignores it.
- **A single `Topic` for a name the code knows, beside the `Topics` for a name made from data** (the rule "when to use which" until 2026-12-03): the two types repeated eight methods, and the rule was about how a name was made, which no signature said. An agent building a room per URL read three sections of the guide to learn that it needed a `Topics`, and the guide's Postgres example showed a single `NewTopic`, the wrong one to copy ([`FRICTION.md`](../research/api-redesign/current/realtime/FRICTION.md), "Rules the types did not tell me"; [redesign I39](../research/api-redesign/redesign.md)). A name the code knows is a constant key of the one family; it costs the key's entry in the family's map, and a key of a constant is as cheap to hold as the Topic was.
- **A zero `Topics` as the family of one process** (the position until 2026-12-03): a mode of the type that `NewTopics` switched off, so the same declaration behaved one way in a test and another in production. A `LocalBroker` is given to the same constructor ([ADR 0081](0081-a-topic-reaches-other-instances-through-a-broker-and-postgres-is-a-module.md)).
- **`TopicsOptions.OnGap(key)` and a `Topics.Resolve(fn)` setter** (the positions until 2026-12-03): see [ADR 0081](0081-a-topic-reaches-other-instances-through-a-broker-and-postgres-is-a-module.md), "Considered and what was rejected".

**A key of a family can be listened to by the server's own code (revised 2026-11-17, from Athena).** `Topics.Listen(key, fn)` makes `fn` hear every message the topic of `key` delivers, after `Resolve`, with no Socket, and the key's `GapNotice` on a gap; the topic is held while it listens and dropped when its last Socket, reader and function have left, as a Socket holds it. It is how a cache drops an entry per key and how a test proves what a family delivers after `Resolve` without a WebSocket route and a dial. It returns an error for an empty key or one the broker does not carry, as `Subscribe` does.

**The keys are bounded** ([design review 2026-12-06](../research/design-review-2026-12-06/README.md), item 42). `TopicsOptions.MaxKeys` (1,000,000) and `MaxKeysPerSocket` (256, counted over every family the Socket is in) are on by default, judgements and not measurements; a `Subscribe`, `SubscribeUnless` or `Listen` past either returns an error wrapping `realtime.ErrTooManyKeys` and adds nothing.

**What was rejected (2026-12-06, [design review 2026-12-06](../research/design-review-2026-12-06/README.md), item 42).** Keys with no bound: a key made from client data let one Socket subscribe without end.
