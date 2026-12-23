# realtime

**The package that fans a message out to the WebSockets and Server-Sent Events readers that want it, on one instance or on every instance of an application: the Topics family, the SocketOwners that closes the sockets of one User, and the Broker that carries both between instances.**

**Guide:** [WebSockets](../guide/websockets.md) · **Design:** [WebSockets](../design/websocket.md)

`github.com/nevindra/bites/realtime` holds what a WebSocket or an event stream needs once more than one connection must hear the same message. A [`Topics`](#realtimetopics) is a family of topics named by a key (a room's id, a User's id, or a constant such as `"lobby"` for a topic the code names): [`Subscribe`](#realtimetopicssubscribe) adds a `bites.Socket` to a key, [`Events`](#realtimetopicsevents) answers an event stream fed by a key, [`Listen`](#realtimetopicslisten) hears a key in the server's own code, and [`Publish`](#realtimetopicspublish) reaches all of them on every instance. A [`SocketOwners`](#realtimesocketowners) closes every Socket of one owner, as when the User is signed out. Both carry their messages through a [`Broker`](#realtimebroker): [`NewLocalBroker`](#realtimenewlocalbroker) for an application of one process, a module for several instances ([`pg/notify`](./pgnotify.md), [`natsbroker`](./natsbroker.md), [`redis/broker`](./redisbroker.md)), [`bitetest.NewBroker`](./bitetest.md#bitetestnewbroker) in a test ([ADR 0047](../adr/0047-a-socket-is-a-handle-and-a-topic-is-a-broadcast.md), [ADR 0081](../adr/0081-a-topic-reaches-other-instances-through-a-broker-and-postgres-is-a-module.md), [ADR 0084](../adr/0084-a-name-made-from-data-is-a-key-of-a-topics-family.md)).

Every method takes a key; there is no topic with no key, and a topic the code names is a key that is a constant. `Resolve` and `GapNotice` are options given when the family is made, so no message is delivered before them. A `Topics` or a `SocketOwners` is made by its constructor: one that was not (the zero value) returns an error from every method that can, saying so. A key comes from what the handler knows (a path parameter its Input checked, the User a Provider gave), never from a message a client sent, or a client chooses what the family holds.

Allocations: a `Publish` to Sockets costs 1 up to 64 subscribers and 3 to 4 beyond (the frame, built once and shared); a `Publish` to event readers costs 1 (the event, built once and shared) for 1 reader or for 10 ([ADR 0038](../adr/0038-a-broadcast-is-framed-once-and-shared.md), [ADR 0003](../adr/0003-the-trade-budget.md)).

What the constructors refuse, as a `*bites.RegistrationError` ending `registered at file.go:N`:

| Mistake | Reason in the message |
|---|---|
| an empty prefix | `realtime.NewTopics: the prefix is empty: give the start every instance puts before a key, such as "room.", so the names of this family are not those of another` |
| a nil broker | `realtime.NewTopics "room.": the broker is nil: give the Broker this family publishes through, realtime.NewLocalBroker() for an application of one process` |
| a negative `MaxPayload` | `realtime.NewTopics "room.": MaxPayload is -1, which is not a limit: give a positive number of bytes, or zero for 1 MiB` |
| an `Out` JSON cannot encode | `realtime.NewTopics "room.": the message type struct { C chan int } cannot be sent through a broker: struct { C chan int }.C: a field of kind chan cannot be encoded: use a type a Socket can send, without channel or function fields` |
| an `Out` with `json:",omitempty"` on a pointer, an interface, an `Opt` or a `Null` | `realtime.NewTopics "room.": the message type Line does not read back from a broker what it writes: Line.Note is tagged ,omitempty on a *string, so a value written as "", [], {} or null is not written and reads back as nil: write json:",omitzero", which leaves out only a nil` |
| an empty owners name | `realtime.NewSocketOwners: the name is empty: give the name every instance uses for these orders, such as "signout"` |
| a nil broker for owners | `realtime.NewSocketOwners "signout": the broker is nil: give the Broker the orders travel through, realtime.NewLocalBroker() for an application of one process` |
| an owners name the broker cannot carry | `realtime.NewSocketOwners "signout": the broker does not carry this name: <the broker's reason>` |

<!-- compiles: decls -->

```go
type Line struct{ Text string }

type Room struct {
	ID int64 `path:"id"`
}

type Chat struct {
	rooms *realtime.Topics[Line]
}

func NewChat() *Chat {
	return &Chat{rooms: realtime.NewTopics[Line]("room.", realtime.NewLocalBroker(), realtime.TopicsOptions[Line]{
		GapNotice: func(key string) Line { return Line{Text: "reload"} },
	})}
}

func (c *Chat) Join(ctx context.Context, in Room, s *bites.Socket[Line]) (bites.Inbox[Line], error) {
	key := strconv.FormatInt(in.ID, 10)
	if err := c.rooms.Subscribe(key, s); err != nil {
		return bites.Inbox[Line]{}, err
	}
	return bites.Inbox[Line]{
		OnMessage: func(ctx context.Context, msg Line) error {
			return c.rooms.Publish(key, msg)
		},
	}, nil
}

func (c *Chat) Watch(ctx context.Context, in Room) (bites.Events[Line], error) {
	return c.rooms.Events(strconv.FormatInt(in.ID, 10))
}
```

Guide: [WebSockets](../guide/websockets.md), [WebSockets across several instances](../guide/websockets.md#across-several-instances). Decisions: [ADR 0047](../adr/0047-a-socket-is-a-handle-and-a-topic-is-a-broadcast.md), [ADR 0081](../adr/0081-a-topic-reaches-other-instances-through-a-broker-and-postgres-is-a-module.md), [ADR 0084](../adr/0084-a-name-made-from-data-is-a-key-of-a-topics-family.md).

## Topics

### `realtime.Topics`

```go
type Topics[Out any] struct {
	// Has unexported fields.
}
```

Topics is a family of topics named by a key: a room per id, the frames of one User, the activity of one Space, or one topic the code names, whose key is a constant. Each key is a topic of its own: the `bites.Socket`s that `Subscribe` added, the event streams that `Events` answered and the functions that `Listen` added, which one `Publish` to the key reaches on every instance. A key is held while it has one of them on this instance and dropped when its last one leaves, so a family of a million keys holds only those in use here and the application keeps no map of topics. `Publish` to a key reaches its Sockets on every instance even when this one has none. It is made by [`NewTopics`](#realtimenewtopics); the zero value is not usable and its methods return an error that says so. It must not be copied and is safe for concurrent use. Every Socket of a family must be a `Socket[Out]` of the same app: the first one's encoder is used. A Socket leaves every key it is in when it closes, so nothing of the application's leaks a closed socket. `Publish` encodes and frames a message once and queues the same frame on every Socket of the key ([ADR 0038](../adr/0038-a-broadcast-is-framed-once-and-shared.md)).

### `realtime.NewTopics`

```go
func NewTopics[Out any](prefix string, broker Broker, o TopicsOptions[Out]) *Topics[Out]
```

NewTopics returns a Topics whose key `k` is the broker name `prefix+k` on every instance, so every instance must use the same prefix and `Out` type, and the prefix must not begin another name the broker carries: give each family one of its own that ends in a separator, such as `"room."`. On a broker that is a [`PrefixRegistry`](#realtimeprefixregistry), as every broker of bites is, a prefix that begins another family's on the same broker value, or is begun by it (the same prefix included), panics here, naming both: make each family once. What another process publishes cannot be checked. `Out` is carried as the JSON a Socket sends, with snake_case names whatever the app's naming, so an `Opt` and a `Null` cross the broker as they are; a member this instance's `Out` does not have is read past. `broker` is [`NewLocalBroker()`](#realtimenewlocalbroker) for an application of one process. It panics with a `*bites.RegistrationError` naming the line when `prefix` is empty, `broker` is nil, `Out` cannot be encoded as JSON or would not be read back as it was written (`omitempty` on a pointer, an interface, an `Opt` or a `Null`), `MaxPayload`, `MaxKeys` or `MaxKeysPerSocket` is negative, or the prefix overlaps another family's. A key the broker does not accept is the error of the `Subscribe`, `Events`, `Listen` or `Publish` that names it, not a panic, since a key comes from data. A program whose broker is optional (an App built only to write its API document) makes a `LocalBroker` and no more.

### `realtime.TopicsOptions`

```go
type TopicsOptions[Out any] struct {
	Resolve    func(key string, v Out) (Out, bool)
	GapNotice  func(key string) Out
	MaxPayload int
	Log        *slog.Logger
	MaxKeys          int
	MaxKeysPerSocket int
}
```

TopicsOptions are the settings of a Topics, given to `NewTopics` so that no message is delivered before them. The zero value is valid.

- `Resolve` is the function each instance runs on every message delivered to a key, before its Sockets, readers and `Listen` functions get it: they get what it returns, and `false` drops the message on this instance. It is given the key the message was published to. It is how a family carries a reference: a message too large for the broker (Postgres takes under 8000 bytes) is published as its id, and each instance reads the full message from its database in `Resolve`. It runs on the broker's delivery goroutine, one message after another, so bound its work (a query with a timeout); a panic in it is recovered, logged at Error with the topic's name, and drops that message. When `Out` is a tagged union, make the reference a variant marked [`readonly`](input.md#a-variant-only-the-server-sends): it crosses the broker, the API document and the clients never see it, and a message that still holds it after `Resolve`, or in a family with no `Resolve`, is not sent to the Sockets and readers (a Warn names the topic and the variant) while `Listen` functions get it. [`PublishLocal`](#realtimetopicspublishlocal) does not run it. Nil means a message is delivered as it was published.
- `GapNotice` is the message this instance sends to every Socket, reader and `Listen` function of a key it holds when the broker reports that messages may have been lost (for Postgres, the `LISTEN` connection dropped and came back), once the family is listening again: usually a message that tells a client to reload its state, and the cue for a cache that listens to clear itself. It is also the last event a reader of [`Events`](#realtimetopicsevents) gets when it fell too far behind and was closed. It is called with the key, on the broker's goroutine, and must not block; a panic in it is recovered and logged, and nothing is sent. Nil means a gap is logged at Warn, one line a second at most whatever the number of keys, and a reader that fell behind gets a comment only.
- `MaxPayload` is the largest encoded message in bytes, checked on Publish (a [`*PayloadError`](#realtimepayloaderror), nothing sent) and on what arrives (dropped and logged). Zero means 1 MiB, whatever the broker accepts: a broker with a lower limit says so in the `*PayloadError` of the Publish that goes over it. A family on a `LocalBroker` encodes nothing and does not check it. Whatever the broker, a message is also bounded by the app's `Limits.SendQueue`, as [`Publish`](#realtimetopicspublish) says. A payload that does not decode as `Out` is dropped and logged at Warn with the topic and the size.
- `Log` receives what happens to a message in silence otherwise: one that did not decode, one over `MaxPayload`, a gap, a reader closed for falling behind. Nil means `slog.Default()`.
- `MaxKeys` is the most keys the family holds at once on this instance: **1,000,000** when zero, a judgement and not a measurement. A `Subscribe`, `SubscribeUnless` or `Listen` that would make a key past it returns an error wrapping [`ErrTooManyKeys`](#realtimeerrtoomanykeys), and an `Events` that would fails when its stream starts, so the client is answered 503; a key already held is always joined. Negative panics in `NewTopics`.
- `MaxKeysPerSocket` is the most topics one Socket is in at once, over every family: **256** when zero, a judgement and not a measurement. A `Subscribe` that would take a Socket past it returns an error wrapping `ErrTooManyKeys`; a key the Socket is in already is not counted again, and neither [`CloseAt`](./websocket.md#socketcloseat) nor [`SocketOwners.Add`](#realtimesocketownersadd) takes one. Concurrent Subscribes of one Socket may pass it by a few. Negative panics in `NewTopics`.

### `realtime.Topics.Subscribe`

```go
func (ts *Topics[Out]) Subscribe(key string, s *bites.Socket[Out]) error
```

Subscribe adds `s` to the topic of `key`, every message of it reaching `s`; the topic is made if this is its first subscriber. Subscribing twice, or a Socket that never opened or has closed, does nothing, and subscribing a Socket that `SubscribeUnless` added takes its function away. It returns an error, and subscribes nothing, for an empty key, for one the broker does not carry, and on a Topics `NewTopics` did not make: return it from the handler and the upgrade is refused.

### `realtime.Topics.SubscribeUnless`

```go
func (ts *Topics[Out]) SubscribeUnless(key string, s *bites.Socket[Out], skip func(v Out) bool) error
```

SubscribeUnless adds `s` to the topic of `key` with a function that decides, for each message, whether `s` is left out: `skip` returns true and `s` does not get that message, which the other Sockets still get. It is for what differs from one Socket to the next on a key they share, such as the people a User muted or blocked: `skip` reads the User's current state, so muting needs no new subscription. The message is still encoded and framed once for every Socket that gets it, and one that every Socket skips is not encoded. `skip` runs for each message on the goroutine that delivers (the broker's), outside the topic's lock, so it must be quick, must not block and must not change `v`. A panic in `skip` is recovered and logged at Error, and `s` does not get that message: a filter that fails leaves the Socket out rather than letting through what it was meant to hold back. Calling it again replaces the function, and [`Subscribe`](#realtimetopicssubscribe) takes it away. It returns `Subscribe`'s errors and panics when `skip` is nil: use `Subscribe`.

### `realtime.Topics.Unsubscribe`

```go
func (ts *Topics[Out]) Unsubscribe(key string, s *bites.Socket[Out])
```

Unsubscribe removes `s` from the topic of `key`; the topic is dropped when `s` was its last subscriber. A Socket that closes leaves by itself.

### `realtime.Topics.Events`

```go
func (ts *Topics[Out]) Events(key string) (bites.Events[Out], error)
```

Events returns the Server-Sent Events answer of `key`: a [`bites.Events[Out]`](./responses.md#events) whose stream gets, as one event each, the messages of `key` a Socket of it would get, until the client leaves or `Shutdown` ends it ([ADR 0030](../adr/0030-streaming-is-a-return-type.md)). A handler returns it as it is:

```go
return c.rooms.Events(in.Room)
```

The stream is held to what a Socket is held to ([ADR 0037](../adr/0037-a-slow-reader-is-closed-not-buffered-forever.md), [ADR 0038](../adr/0038-a-broadcast-is-framed-once-and-shared.md)). It joins the key when it opens and sends the comment `open` at once, so the client's `EventSource` fires its `open` event and every message published after that reaches it; a message published before the stream opened is not sent. The head of the answer goes out with that comment, so a client that has read the head (bitetest's [`Client.Events`](./bitetest.md#bitetestclientevents) returns then) gets every message published after. Each message is encoded once for every reader of the key on this instance, with the app's naming, and queued. A reader whose queue would pass the app's `Limits.SendQueue` (the bound of a Socket's queue), the batch being written included, has fallen behind: it is sent the `GapNotice` of the key when the family has one, then a comment that says why, its stream ends, and a Warn is logged, so a client never loses messages in silence and its `EventSource` reconnects. What waits on a reader counts against `Limits.SendBudget` as a Socket's queue does, and the reader holding the most ends the same way when the budget refuses a frame. The connection of a reader that does not read its end within five seconds is dropped. A comment goes out every `Limits.HeartbeatInterval` (the interval a Socket is pinged at), so a proxy does not close an idle stream. A broker that ends the key's subscription for good ends the stream too, after what was queued, with a comment. The stream's function returns the context's error when its context ends, as when Shutdown cancels it. The caller is checked once, before the stream opens, and nothing of the framework's ends the stream after that: a [`SocketOwners`](#realtimesocketowners) and [`Sessions.RevokeOwner`](./security.md#sessionsessionsrevokeowner) close Sockets, not event streams, so for a key only one User may read wrap the `Run` returned here with a context the application cancels at sign-out and when the credential expires ([Streaming](../guide/streaming.md#ending-a-stream-at-sign-out)). It returns an error, and no stream, for an empty key, for one the broker does not carry, and on a Topics `NewTopics` did not make: the handler returns it as its answer. Allocations: 1 for a `Publish` to 1 reader or to 10 (the event, built once and shared).

### `realtime.Topics.Listen`

```go
func (ts *Topics[Out]) Listen(key string, fn func(Out)) (stop func(), err error)
```

Listen calls `fn` with every message the topic of `key` delivers, until the `stop` it returns is called: every message the broker delivers from any instance, this one's included, after `Resolve`, and the `GapNotice` of a gap. It is how the server's own code hears one key without a Socket: a cache that drops its entry on every instance when one of them publishes its key (with `GapNotice` to clear it when messages may have been lost), or a test of what a family delivers after `Resolve`, which needs no WebSocket route and no dial. The topic of `key` is held while `fn` listens, as it is for a Socket, so a key held only by functions is held in memory and is dropped when its last Socket, reader and function have left.

`fn` runs on the goroutine that delivers and must not block: the broker's, one message after another, so a slow `fn` holds back every later message of the key on this instance (on a `LocalBroker` it is the goroutine that called `Publish`). Every function, Socket and reader gets the same value, so `fn` must not change what a slice or map in it holds. A panic in `fn` is recovered and logged at Error with the topic's name, and the next message still reaches it. `stop` may be called more than once and from any goroutine, `fn` included; a message being delivered while `stop` runs may still reach `fn`, and none delivered after it returns does. `Listen` returns `Subscribe`'s errors, and listens to nothing, and panics when `fn` is nil.

### `realtime.Topics.Publish`

```go
func (ts *Topics[Out]) Publish(key string, v Out) error
```

Publish sends `v` to the Sockets, readers and functions of `key` on every instance, this one's included, whether or not any has one: through the broker, so it returns what the broker says (it may block for the broker's round trip, 5 s at most for `pg/notify`), and a message published here and by another instance arrives in one order everywhere, and never twice on the publisher's own sockets. A `Publish` that fails delivers nothing, locally either. On a `LocalBroker` it reaches this instance's Sockets of `key` at once, `Resolve` run on it, and never blocks: a Socket whose queue is full is closed ([ADR 0037](../adr/0037-a-slow-reader-is-closed-not-buffered-forever.md)) and does not hold the others. Calls at once from many goroutines reach every Socket and reader of the key in one order there too, and the functions of `Listen` at once. A key with none anywhere is no error. It returns an error for an empty key, for one the broker does not carry, on a Topics `NewTopics` did not make, and the encoding's: a [`*PayloadError`](#realtimepayloaderror) over `MaxPayload` or the broker's own limit, which a program finds with `errors.As` to publish a reference instead, and an error wrapping [`ErrBrokerDown`](#realtimeerrbrokerdown) or [`ErrBrokerClosed`](#realtimeerrbrokerclosed) that a handler returns as a 503. A value of a tagged union whose present variant is marked [`readonly`](input.md#a-variant-only-the-server-sends), and which `Resolve` leaves so, is not an error here, whichever the broker: no Socket or reader is sent it, a Warn names the topic and the variant, `Listen` functions get it, and `Publish` returns nil. [`PublishLocal`](#realtimetopicspublishlocal) returns the [`*bites.ServerOnlyError`](./websocket.md#serveronlyerror).

A message larger than `Limits.SendQueue` (1 MiB), as the frame or event a Socket or reader is sent and before compression, reaches no Socket and no reader, and closes none. On a `LocalBroker` `Publish` returns a [`*PayloadError`](#realtimepayloaderror) and nobody gets it. Through another broker `Publish` has returned when an instance finds it: that instance logs a Warn with the size and the limit, and its `Listen` functions get the message.

### `realtime.Topics.PublishLocal`

```go
func (ts *Topics[Out]) PublishLocal(key string, v Out) error
```

PublishLocal sends `v` to this instance's Sockets, readers and functions of `key` only, never through the broker and without `Resolve`, with `Publish`'s guarantees of one frame and no blocking. It is for a message about this instance, such as telling its sockets to reload. A key with none here is no error; a message over `Limits.SendQueue` is a [`*PayloadError`](#realtimepayloaderror), whatever the broker; an empty key, or one the broker does not carry, is `Publish`'s error.

### `realtime.Topics.Len`

```go
func (ts *Topics[Out]) Len(key string) int
```

Len is the number of Sockets of `key` on this instance; readers and functions are not counted, and neither are the Sockets other instances hold. Who is in a room is the application's own table ([presence](../guide/websockets.md#who-is-in-a-room)).

### `realtime.Topics.Keys`

```go
func (ts *Topics[Out]) Keys() int
```

Keys is the number of keys held on this instance, each a topic in memory.

## Closing the sockets of an owner

### `realtime.SocketOwners`

```go
type SocketOwners struct {
	// Has unexported fields.
}
```

SocketOwners holds the open Sockets of each owner, the User a socket belongs to, so that the application can close every Socket of one owner at once, on every instance, as when the User is signed out ([ADR 0047](../adr/0047-a-socket-is-a-handle-and-a-topic-is-a-broadcast.md)). It is made by [`NewSocketOwners`](#realtimenewsocketowners); the zero value is not usable and its methods return an error that says so. A handler records its Socket with `Add` when it opens, and `Close` ends them. A Socket leaves when it ends, and an owner is forgotten with its last Socket, so it holds nothing for a closed socket. It must not be copied and is safe for concurrent use. It holds Sockets only: an event stream of [`Topics.Events`](#realtimetopicsevents) has no owner and stays open after a `Close`. Keep one per meaning of an owner (Users, tenants): the ids would mix.

### `realtime.NewSocketOwners`

```go
func NewSocketOwners(name string, broker Broker, o SocketOwnersOptions) *SocketOwners
```

NewSocketOwners returns a SocketOwners whose [`Close`](#realtimesocketownersclose) reaches every instance of the application through `broker` under `name`: the order `{owner, status, reason}` is published and each instance closes its own Sockets of that owner. Every instance must use the same name, and one name belongs to one SocketOwners. `broker` is `NewLocalBroker()` for an application of one process, where `Close` publishes nothing. It listens to the broker while it holds a Socket and stops when the last one leaves, as a Topics does, so one nobody is in costs the broker nothing and needs no `Close`. When the broker ends its subscription for good, it closes every Socket it holds with [`CloseInternalError`](./websocket.md#closeinternalerror) (1011), and the next `Add` subscribes again. It panics with a `*bites.RegistrationError`, naming the line, for the mistakes in the rows above.

A broker other than the `LocalBroker` is given to [`app.Manage`](./app.md#appmanage). Where the SocketOwners is `SessionOptions.Sockets`, `Check` refuses a broker that was not. Otherwise the first `Add` logs it once, at Warn. A [`Topics`](#realtimetopics) does the same at its first Socket or event reader, since `NewTopics` has no app.

### `realtime.SocketOwnersOptions`

```go
type SocketOwnersOptions struct {
	OnGap func()
	Log   *slog.Logger
}
```

SocketOwnersOptions are the settings of a SocketOwners. The zero value is valid.

`OnGap` replaces what happens when the broker reports that orders may have been lost (for Postgres, the `LISTEN` connection dropped and came back). A missed sign-out cannot be told from none, so the default fails closed: every Socket this SocketOwners holds on this instance is closed with [`CloseServiceRestart`](./websocket.md#closeservicerestart) (1012), each after a random share of a window of 1 ms a socket, at most the app's [`Options.WebSocketCloseSpread`](./websocket.md#optionswebsocketclosespread), so the clients reconnect, are authenticated again by the Provider and are added again, and do not all arrive at once. The default costs a reconnect of every Socket of the family on every gap, and a gap is every reconnect of the broker's connection. Give `OnGap` to log instead, or to check each User in your own database and call `Close` for those signed out; it replaces the default entirely, so a missed sign-out is then yours to catch. It runs on the broker's goroutine, must not block, and a panic in it is recovered and logged at Error. Nil means the default. `Log` receives what happens to an order in silence otherwise (one that did not decode or named a status a server may not send, a gap) and the line of the Sockets an order closed; nil means `slog.Default()`, and the app's logger for that line.

### `realtime.SocketOwners.Add`

```go
func (x *SocketOwners) Add[Out any](owner string, s *bites.Socket[Out]) error
```

Add records `s` as a Socket of `owner`; one SocketOwners holds Sockets of any `Out`. Call it in the handler, with the owner taken from the authenticated Input (the Provider's User), never from a message. It returns an error for an empty owner (a Socket under no owner could not be closed by owner, so return the error from the handler and the upgrade is refused), for a Socket that already has a different owner (a Socket has one), and on a SocketOwners `NewSocketOwners` did not make. Adding it again under the same owner, or a Socket that has ended, does nothing. The owner is logged by `Close`, so it is not a secret.

### `realtime.SocketOwners.Close`

```go
func (x *SocketOwners) Close(owner string, status uint16, reason string) (int, error)
```

Close closes every open Socket of `owner` as [`Socket.Close`](./websocket.md#socketclose) does, with `status` and `reason`, on this instance at once, then publishes the order through the broker so every other instance closes its own, and returns how many it closed here: a Socket already closing is not counted, an owner with none is `(0, nil)`, and the count is this instance's alone. Each Socket's `OnClose` sees `status` and `reason` with `Remote` false. A status a server may not send, or a reason over 123 bytes or not UTF-8, closes nothing and returns the error. When it closed any it logs one Info line, `realtime: closed the sockets of an owner`, with the owner, the count, the status and the reason, to `SocketOwnersOptions.Log` or the app's logger. A Socket added after `Close` copied the list is not closed: disable the User first, so a handshake that begins later is refused. Pick a status the client does not reconnect on (4401, not [`CloseGoingAway`](./websocket.md#closegoingaway) or `CloseServiceRestart`). When the publish fails it returns the count and the error: this instance's Sockets are closed already, and the error says the other instances were not told, so the caller retries or reports it. It wraps [`ErrBrokerDown`](#realtimeerrbrokerdown) when the broker is not delivering. On a `LocalBroker` nothing is published. An instance that hears an order with a status or reason a server may not send drops it and logs a Warn.

```go
n, err := users.Close(userID, 4401, "signed out")
```

### `realtime.SocketOwners.Len`

```go
func (x *SocketOwners) Len(owner string) int
```

Len is the number of open Sockets of `owner` on this instance, those closing included until they end.

## Brokers

### `realtime.Broker`

```go
type Broker interface {
	Accepts(name string) error
	Publish(ctx context.Context, name string, payload []byte) error
	Subscribe(name string, s Subscriber) (stop func())
}
```

Broker carries the messages of a Topics or a SocketOwners between the instances of an application ([ADR 0081](../adr/0081-a-topic-reaches-other-instances-through-a-broker-and-postgres-is-a-module.md)). A Topics publishes through its Broker and delivers to its own Sockets and readers only what the Broker hands back, so a message reaches every instance by one path, the publishing instance's included. It is implemented by modules and by tests, not called by an application: the server's own code hears a key with [`Topics.Listen`](#realtimetopicslisten), which brings `MaxPayload`, decoding, the gap notice and the log with it. Every method must be safe for concurrent use.

`Accepts` reports whether a name can be carried, so a name it cannot carry (too long, a character it refuses) is refused by `NewTopics` or `NewSocketOwners`, or is the error of the `Subscribe` or `Publish` of the key that makes it. `Publish` sends `payload` to every instance subscribed to `name`, this one included, returns once the broker has accepted it, and never truncates: a payload over the broker's own limit is a [`*PayloadError`](#realtimepayloaderror) whose `Limit` is what is left to the payload for `name`, with what the broker counts besides it (the name, a separator) already taken off, so a program never computes it; a failure because the broker cannot reach its server wraps [`ErrBrokerDown`](#realtimeerrbrokerdown), one after the broker was closed wraps [`ErrBrokerClosed`](#realtimeerrbrokerclosed), and any other failure is any other error. `Subscribe` starts delivering every payload published to `name`, in the order the broker received them, one at a time, and returns `stop`; the functions it calls are the [`Subscriber`](#realtimesubscriber). It never returns an error (a connection that dropped is not a failure: the broker delivers again when it is back and calls `Gap`), and neither `Subscribe` nor `stop` blocks on the network; a failure that will not mend is `Fail`. `stop` is safe to call more than once and after a `Fail`, and `Deliver` may call it synchronously, since a Topics calls `stop` from the goroutine of a closing Socket, so a broker must not hold a lock `stop` needs while it delivers. Each payload given to `Deliver` is the delivery's to keep: the broker gives every call bytes of its own and never changes them afterwards.

The interface does not grow. What only some brokers have is an optional interface that a Topics finds with a type assertion on its broker, and a broker that lacks it need not mention it; they are [`BrokerReadiness`](#realtimebrokerreadiness) and [`PrefixRegistry`](#realtimeprefixregistry). A new callback of `Subscribe` is a new field of `Subscriber`, which a broker already written ignores. A broker that has a connection to keep is also a Component ([`Manage`](./app.md#appmanage)): `Run(ctx) error` connects and runs until `ctx` ends, `Ready() bool` is true while the connection is live, and `Close() error` ends it, so the application writes `app.Manage(broker)` and the app starts it before it listens, fails `/readyz` while it cannot hear and stops it after the drain; there is no `go broker.Run` and no state callback. When `Run` returns, for any reason, the broker is closed: every subscription has had its `Fail`, and `Publish` returns an error that wraps [`ErrBrokerClosed`](#realtimeerrbrokerclosed). A `Run` that starts after `Close` returns such an error and connects nothing. The Postgres broker is the module [`pg/notify`](./pgnotify.md), the NATS broker the module [`natsbroker`](./natsbroker.md), and [`bitetest.Broker`](./bitetest.md#bitetestbroker) is the in-memory one with a peer for tests.

### `realtime.Subscriber`

```go
type Subscriber struct {
	Deliver func(payload []byte)
	Gap     func()
	Fail    func(err error)
}
```

Subscriber is what `Broker.Subscribe` is given: the functions a broker calls for one subscription. The zero value delivers nothing.

- `Deliver` is called with every payload published to the name, one call at a time for one subscription, in the broker's order, each payload its own bytes to keep. A nil `Deliver` is a subscription that hears nothing.
- `Gap` is called when payloads may have been lost for this subscription (a connection that dropped and came back), once the broker is delivering again and, for a connection that came back, after the payloads received on the old one and before the first of the new one, so a subscriber that reads its state again is not then given an older payload; it may be called from any goroutine and must not block, and nil means the event is ignored.
- `Fail` is called at most once, from any goroutine (the one of `Subscribe` included, when the broker is already closed), when the broker can no longer deliver the subscription and will not by itself: `Close` was called, a credential was revoked, the server removed the subscription for good. No `Deliver` of the subscription is running when it is called and none starts after, and the subscription is not resubscribed. The error says why, and wraps [`ErrBrokerClosed`](#realtimeerrbrokerclosed) when the broker was closed. It must not block. Nil means the failure is ignored and the subscription is dead.

None of the three may call the broker's `Close`, which waits for them.

A Topics sets all three. On `Fail` it logs the error at Error with the topic's name, closes the Sockets of the key with [`CloseInternalError`](./websocket.md#closeinternalerror) (1011, reason "the broker failed"), spread as a go-away is, and ends its event readers; the next Socket, reader or function to join subscribes again. A SocketOwners closes every Socket it holds with `CloseInternalError`, as it does for a gap.

A function added with `Topics.Listen` has no connection to close, so a key that has one is subscribed again after a wait, unless the error wraps `ErrBrokerClosed`. The waits are **100 ms**, doubled to at most **10 s**, each with up to a fifth of itself added. They start over once a subscription has lasted 10 s. A key subscribed again is told of a gap (the `GapNotice`), since it missed what was published in between. A retry that fails again is logged at Error once a second at most for the family.

A program that calls `Subscribe` itself (a broker's own test, a module) may leave `Gap` and `Fail` nil.

### `realtime.BrokerReadiness`

```go
type BrokerReadiness interface {
	Listening() bool
}
```

BrokerReadiness is the optional capability of a broker that knows whether it can deliver now, found by a type assertion on the `Broker`: `modules/pg/notify`, `modules/natsbroker` and `modules/redis/broker` have it, and a broker with no connection to keep (`LocalBroker`, `bitetest.Broker`) need not. `Listening` reports whether the connection that carries the subscriptions is live, and must be safe for concurrent use and not block. It is how a Topics tells a broker that is down from one that rejected a message: when a `Publish` through a broker that implements it fails with an error that does not wrap `ErrBrokerDown` or `ErrBrokerClosed` while `Listening` is false, the Topics wraps the error with `ErrBrokerDown`, so a third-party broker is told apart from an encoding failure without writing the sentinel. A broker that has `Ready` (see the Component below) and no `Listening` is asked `Ready` instead. Readiness of the app is not wired here: a broker with a connection is a Component, and `app.Manage(broker)` feeds `/readyz` with its `Ready`.

### `realtime.PrefixRegistry`

```go
type PrefixRegistry interface {
	ReservePrefix(prefix string) error
}
```

PrefixRegistry is the optional capability of a broker that remembers the prefixes of the families made on it: `LocalBroker`, `pg/notify`, `natsbroker` and `redis/broker` have it. [`NewTopics`](#realtimenewtopics) calls `ReservePrefix` once, after its other checks, and panics with the error. `ReservePrefix` keeps the prefix for as long as the broker lives, or returns an error naming both prefixes when one begins the other (equal ones included). Only the families of one broker value are compared. It must be safe for concurrent use. A broker without it, as [`bitetest.Broker`](./bitetest.md#bitetestbroker) is, accepts any prefixes, so a test can run two instances on one value.

### `realtime.LocalBroker`

```go
type LocalBroker struct {
	// Has unexported fields.
}
```

LocalBroker is the Broker of one process (a Component that is ready at once, so `app.Manage(broker)` takes it as it takes a broker with a connection): what is published is delivered to the subscriptions of this process only, at once, on the publisher's goroutine, one `Deliver` of a subscription at a time. It is how a Topics or a SocketOwners of an application that runs as one instance is made, and the Broker of a test that needs no second instance (`bitetest.NewBroker` is the one that has a peer). A Topics or a SocketOwners given a LocalBroker does not encode its messages at all: `Publish` hands the value to the Sockets, the readers and the functions of the key as it was published (`Resolve` still runs on it), so `MaxPayload` is not checked and a message costs what a frame costs. Its `Publish` and `Subscribe` also carry bytes, for a program that calls them itself. The zero value is not usable: make one with `NewLocalBroker`. It is safe for concurrent use.

### `realtime.LocalBroker.ComponentName`

```go
func (b *LocalBroker) ComponentName() string
```

ComponentName is `"localbroker"`, what the log and the errors of the app call it by; it makes the value a [`Component`](./app.md#component).

### `realtime.NewLocalBroker`

```go
func NewLocalBroker() *LocalBroker
```

NewLocalBroker returns a Broker of this process only.

### `realtime.LocalBroker.Accepts`

```go
func (b *LocalBroker) Accepts(name string) error
```

Accepts accepts any name that is not empty.

### `realtime.LocalBroker.Publish`

```go
func (b *LocalBroker) Publish(_ context.Context, name string, payload []byte) error
```

Publish delivers a copy of `payload` to every subscription of `name` in this process, one after another, on the calling goroutine, and returns nil, or `Accepts`' error for an empty name. A subscription's `Deliver` runs one call at a time. While it runs, a `Publish` from another goroutine, or from that `Deliver` itself, leaves the payload for it and returns, and the goroutine running `Deliver` gives it next. A payload still waiting when `stop` is called is dropped.

At most **1024** payloads wait for one subscription. A `Publish` past that still returns nil: that subscription does not get the payload, a Warn says so, and its `Gap` is called after the payloads that were already waiting, once however many were dropped until then.

### `realtime.LocalBroker.Ready`

```go
func (b *LocalBroker) Ready() bool
```

Ready reports true: a LocalBroker has no connection to lose, so it is ready from the moment it is made. It lets `app.Manage(broker)` take a LocalBroker as it takes a broker with a connection, so the program does not change when the broker does.

### `realtime.LocalBroker.Subscribe`

```go
func (b *LocalBroker) Subscribe(name string, s Subscriber) (stop func())
```

Subscribe adds `s` to `name` until `stop` is called. A LocalBroker never fails, so `Fail` is never called, and it loses a payload only when more than 1024 wait for `s`, which calls `Gap`.

### `realtime.LocalBroker.ReservePrefix`

```go
func (b *LocalBroker) ReservePrefix(prefix string) error
```

ReservePrefix is [`PrefixRegistry`](#realtimeprefixregistry): it keeps the prefix of a Topics made on this broker, and refuses one that begins another's or is begun by it.

### `realtime.PayloadError`

```go
type PayloadError struct {
	Name  string
	Size  int
	Limit int
}
```

PayloadError is the error of a Publish whose message is larger than the limit that applies to it: a Topics' `MaxPayload`, the limit of the [`Broker`](#realtimebroker) it publishes through, or, where `Publish` reaches the Sockets itself (a `LocalBroker`, `PublishLocal`), `Limits.SendQueue`. It is returned as a `*PayloadError`, found with `errors.As`, so a program can tell a message that is too large, which it answers by publishing a reference and giving the Topics a `Resolve`, from a broker that is down, which it retries or reports. Nothing was sent. `Name` is the name published to (a Topics' prefix and key). `Size` is the encoded payload in bytes. `Limit` is the most bytes the payload of this `Name` may have: the smaller of `MaxPayload` and what the broker leaves the payload for this name (`pg/notify`'s 7999 bytes count the name and a newline, and its `Limit` has them taken off). Over `Limits.SendQueue`, `Limit` is that number and `Size` the bytes of the frame or event a Socket or reader would have been sent, before compression. A payload of `Limit` bytes is carried; one byte more is this error. The zero value is an error about 0 bytes over a limit of 0, for no name; only a Publish makes one.

### `realtime.PayloadError.Error`

```go
func (e *PayloadError) Error() string
```

Error says the topic's name, the size and the limit, and what to do: send less, or publish a reference and give the family a `Resolve`; over `Limits.SendQueue` it names that field, and the reference is one the client fetches.

### `realtime.ErrBrokerDown`

```go
var ErrBrokerDown error
```

ErrBrokerDown is what a `Publish` through a broker wraps when the broker cannot reach its server (Postgres is down, the NATS connection is being re-made, `Run` has not connected yet). Find it with `errors.Is` to tell "retry later" from a message that does not encode or is too large (a `*PayloadError`). It states its HTTP answer ([`HasStatus`](./errors.md#hasstatus)): a handler that returns it answers 503 with the generic detail "realtime messaging is unavailable: try again shortly", and the error's own text, which names the module and the cause, goes to the log. Nothing was sent.

### `realtime.ErrTooManyKeys`

```go
var ErrTooManyKeys error
```

ErrTooManyKeys is wrapped by the error of a `Subscribe`, `SubscribeUnless` or `Listen` that would pass `TopicsOptions.MaxKeys` or `MaxKeysPerSocket`. The stream of an `Events` ends with it when it would pass `MaxKeys`; `Events` itself returns no error for it, since a reader holds its key from the moment the stream starts. Keys made from what a client sends let one Socket subscribe without end, so the bounds are on by default. Test for it with `errors.Is`; return it from the handler and the upgrade is refused. It states its HTTP answer ([`HasStatus`](./errors.md#hasstatus)): 503 with the detail "too many realtime topics are open: try again later", for the handler that returns it and for the stream, which has sent nothing yet. The error's own text, which names the family and the limit, goes to the log.

### `realtime.ErrBrokerClosed`

```go
var ErrBrokerClosed error
```

ErrBrokerClosed is what a `Publish` wraps after `Close` was called on the broker, and the error a `Subscriber`'s `Fail` receives when a broker is closed under it. It is permanent for that broker: make another, or stop publishing. A handler that returns it answers 503 as `ErrBrokerDown` does.
