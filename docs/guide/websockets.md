# WebSockets

**A WebSocket route is a typed route whose handler receives a `Socket` to send on and returns an `Inbox` of functions that the engine calls with each message; there is no read loop in your code.**

**Reference:** [WebSockets](../reference/websocket.md) · **Design:** [WebSockets](../design/websocket.md)

The Input, its [Providers](./providers.md), `Validate` and the middleware around the route run before the upgrade, so a refused handshake is an ordinary problem+json answer and a socket exists only for a request that passed ([ADR 0036](../adr/0036-websocket-routes-are-typed-like-http-routes.md)). After the 101 the engine owns the connection: it reads, reassembles, decodes and hands your function one message at a time ([ADR 0035](../adr/0035-websockets-are-message-handlers-with-no-user-read-loop.md)). This page builds a small chat room.

<!-- compiles: decls -->
```go
type User struct{ Name string }

type Said struct {
	Text string
}

type Line struct {
	From string
	Text string
}

func userFromHeader(ctx context.Context, d struct {
	Name string `header:"X-User"`
}) (User, error) {
	name := d.Name
	if name == "" {
		return User{}, bites.Unauthorized("no user")
	}
	return User{Name: name}, nil
}

// Chat holds one family of topics; the chat room is its key "lobby", a constant.
type Chat struct {
	rooms *realtime.Topics[Line]
}

func newChat() *Chat {
	return &Chat{rooms: realtime.NewTopics("chat.", realtime.NewLocalBroker(), realtime.TopicsOptions[Line]{})}
}

type JoinChat struct {
	User User
}
```

## Receiving messages and replying

**Register the route with [`app.WebSocket`](../reference/websocket.md#routerwebsocket); the handler returns an [`Inbox`](../reference/websocket.md#inbox) whose `OnMessage` receives each message already decoded; the functions use the `s` your handler was given.**

<!-- compiles: decls -->
```go
func (c *Chat) Join(ctx context.Context, in JoinChat, s *bites.Socket[Line]) (bites.Inbox[Said], error) {
	if err := c.rooms.Subscribe("lobby", s); err != nil {
		return bites.Inbox[Said]{}, err
	}
	return bites.Inbox[Said]{
		OnMessage: func(ctx context.Context, m Said) error {
			return c.rooms.Publish("lobby", Line{From: in.User.Name, Text: m.Text})
		},
		OnMalformed: func(ctx context.Context, raw []byte, err error) error {
			return s.Send(Line{From: "server", Text: "that was not a message"})
		},
		OnClose: func(info bites.CloseInfo) {
			slog.Info("left", "user", in.User.Name, "status", info.Status, "by_client", info.Remote)
		},
	}, nil
}
```

<!-- compiles: body -->
```go
chat := newChat()
app.Provide(userFromHeader)
app.Public().WebSocket("/chat", chat.Join)
```

A client sends the upgrade request, then frames. The first exchange is HTTP and the rest is WebSocket:

```http
GET /chat HTTP/1.1
Host: example.com
Upgrade: websocket
Connection: Upgrade
Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==
Sec-WebSocket-Version: 13
X-User: ada

HTTP/1.1 101 Switching Protocols
Upgrade: websocket
Connection: Upgrade
Sec-WebSocket-Accept: s3pPLMBiTxaQ9kYGzzhZRbK+xOo=
```

```text
client -> {"text":"hello"}
server -> {"from":"ada","text":"hello"}
```

**The three type parameters are the Input, what the server sends and what it receives; the `Inbox` names the last, `Inbox[Msg]`; the first two are the handler's own.** `Msg` (here `Said`) is decoded from the JSON of each text message and a message that does not decode is [`OnMalformed`](../reference/websocket.md#inbox)'s; `Out` (`Line`) is encoded as JSON for each send. When `Msg` or `Out` is `[]byte` the route takes and sends bytes, a binary frame in either direction, and a `Raw[T]` message keeps the exact bytes beside the decoded value. A mistake in those types is a panic at Registration ([ADR 0007](../adr/0007-mistakes-are-refused-at-registration.md)). Each function of the `Inbox` closes over the handler's `in` and `s`, as any closure does; the context it is given carries the app's clock and logger, so `bites.Now(ctx)` is the app's time in `OnMessage` as it is in the handler. `app.WebSocket` returns the route's [`Route`](../reference/app.md#route), which builds its URL as an HTTP route's does.

**`OnMessage` runs one message at a time, in order, on the connection's own goroutine, and may block.** A database call in it pauses reading from this socket alone, which is the inbound backpressure. An error it returns closes the socket with [`CloseInternalError`](../reference/websocket.md#closeinternalerror) (1011), and so does a panic, which is recovered ([ADR 0028](../adr/0028-panics-are-recovered-by-the-engine.md)); the error text is not sent to the client. To close with a status of your own, return a [`*bites.CloseError`](../reference/websocket.md#closeerror), wrapped or not: `&bites.CloseError{Status: 4001, Reason: "token expired"}` sends 4001 and that reason. A status a server may not send closes with `CloseInternalError` and is logged. The context is cancelled when the socket starts to close.

**`OnMalformed` decides what a bad message costs.** It receives the message's own bytes and a [`*MalformedError`](../reference/websocket.md#malformederror) (matched by `errors.Is(err, bites.ErrMalformedMessage)`) naming the fields in the message's wire names. Returning `nil` drops the message and keeps the socket; returning an error closes it with `CloseInternalError`, or with the status of a `CloseError`. Without an `OnMalformed`, a malformed message closes the socket with `CloseInvalidData` (1007) and a reason that names the field. A binary frame to a route whose message is not `[]byte` closes with `CloseUnsupportedData` (1003).

**`OnClose` is called once, after the last `OnMessage`, with how the socket ended.** [`CloseInfo`](../reference/websocket.md#closeinfo) has the `Status` and `Reason`, `Remote` (true when the client started the close) and `Err` (why a connection ended with no handshake, status 1006). A nil function in the `Inbox` is skipped, except `OnMessage` (below).

## A protocol of several kinds of frame

**Make each direction a tagged union: a struct of `Opt` variants with a `Discriminator` method.** A route has one client type and one server type, and a protocol has a dozen frames; a struct whose every field is an `Opt` of the struct of one frame, with `func (ClientFrame) Discriminator() string { return "type" }`, reads `{"type":"join","room":7}` into its `Join` and refuses a `type` it does not know, naming the ones it has. Each frame's fields are its own, so the API document and a generated client know that a `join` has a `room` and a `say` has a `text`:

<!-- compiles: decls -->
```go
type JoinFrame struct{ Room int64 }
type SayFrame struct{ Text string }

type ClientFrame struct {
	Join bites.Opt[JoinFrame]
	Say  bites.Opt[SayFrame]
}

func (ClientFrame) Discriminator() string { return "type" }

type SaidFrame struct{ Text, By string }
type ErrorFrame struct{ Message string }

type ServerFrame struct {
	Said  bites.Opt[SaidFrame]
	Error bites.Opt[ErrorFrame]
}

func (ServerFrame) Discriminator() string { return "type" }

func frames(s *bites.Socket[ServerFrame]) bites.Inbox[ClientFrame] {
	return bites.Inbox[ClientFrame]{OnMessage: func(_ context.Context, f ClientFrame) error {
		if m, ok := f.Say.Get(); ok {
			var out ServerFrame
			out.Said.Set(SaidFrame{Text: m.Text, By: "ada"})
			return s.Send(out)
		}
		return nil
	}}
}
```

**Write one constructor function for each variant of a server frame**, so a value is not spelled with its variant twice at every call: `func Activity(a ActivityFrame) ServerFrame { return ServerFrame{Activity: bites.Some(a)} }`, then `s.Send(Activity(a))` and `rooms.Publish(key, Activity(a))`. It is a pattern of the application's own code, not an API of bites.

**Mark the variants only the server carries `readonly`.** A family of topics that carries a reference ([Across several instances](#across-several-instances)) needs the reference to be a value of its `Out`, so with a union it is a variant, and a client would be told about a frame it never receives. `validate:"readonly"` on its field marks it: the API document and a generated client leave it out, a client that sends its tag is refused, `Send` returns an error naming it and writes nothing, and a topic does not send it to its Sockets or event readers (it logs a Warn naming the topic and the variant, and `Listen` functions still get it). Marking every variant is refused at Registration ([A variant only the server sends](../reference/input.md#a-variant-only-the-server-sends)).

A union with only one variant is refused, so a server type with one frame today is a plain struct; add the method when it gains a second. Sending a frame with no variant set, or two, is an error from `Send`, never `{}`. The rules and the refusals are under [Discriminator method](../reference/input.md#discriminator-method).

## A socket that only sends

**A route that only pushes to the client (a status feed, a notification stream) returns `bites.SendOnly{}`, an `Inbox` with no `OnMessage`.** The socket is subscribed or kept for sending as any other is; a message the client sends anyway closes it with `CloseUnsupportedData` (1003) and the reason `this socket takes no messages`, so a client that expected to be heard learns it was not ([ADR 0035](../adr/0035-websockets-are-message-handlers-with-no-user-read-loop.md)).

<!-- compiles: decls -->
```go
type Watch struct {
	ID int64 `path:"id"`
}

type Status struct {
	Order int64
	State string
}

type Orders struct{ updates *realtime.Topics[Status] } // keyed by the order's id

func (o *Orders) Watch(ctx context.Context, in Watch, s *bites.Socket[Status]) (bites.SendOnly, error) {
	return bites.SendOnly{}, o.updates.Subscribe(strconv.FormatInt(in.ID, 10), s)
}
```

A client that may send something harmless (a keep-alive of its own) is given an `OnMessage` that ignores it: `bites.SendOnly{OnMessage: func(context.Context, struct{}) error { return nil }}`, with an `Inbox[[]byte]` if what it sends is not JSON.

## Sending from anywhere

**A [`Socket`](../reference/websocket.md#socket) is a handle that is safe to keep and to use from any goroutine.** It is never reused for another connection, so a handle kept after its connection closed only returns [`ErrSocketClosed`](../reference/websocket.md#errsocketclosed) ([ADR 0047](../adr/0047-a-socket-is-a-handle-and-a-topic-is-a-broadcast.md)).

- [`Send(v)`](../reference/websocket.md#socketsend) encodes `v` on the calling goroutine and queues the frame. It never blocks.
- [`Close(status, reason)`](../reference/websocket.md#socketclose) starts the close handshake. The status is one of the named ones ([`CloseNormal`](../reference/websocket.md#closenormal) and the others) or one of your own from 3000 to 4999; it must be one a server may send (1000 to 1003, 1007 to 1014, 3000 to 4999) and the reason at most 123 bytes; the connection ends when the client answers or after five seconds.
- [`Context()`](../reference/websocket.md#socketcontext) is cancelled when the socket starts to close.

Server push from outside a request, such as a database `LISTEN` loop, is a goroutine of yours calling `Send` or `Publish`.

## Broadcasting to many sockets

**A [`realtime.Topics`](../reference/realtime.md#realtimetopics) is a family of topics by key, and a topic is a set of sockets that one published message reaches.** A name made from data (a room per id, the frames of one User) is a key; a name the code knows (a lobby, a cache every instance clears) is a key that is a constant, as `"lobby"` is above. There is one type for both, made with [`realtime.NewTopics`](../reference/realtime.md#realtimenewtopics)`(prefix, broker, options)`. An application of one process gives it [`realtime.NewLocalBroker()`](../reference/realtime.md#realtimenewlocalbroker), which carries every message inside the process; an application of several instances gives it a broker every instance shares ([below](#across-several-instances)), and nothing else changes.

<!-- compiles: decls -->
```go
type RoomFrame struct{ Text string }

type Rooms struct{ frames *realtime.Topics[RoomFrame] }

func newRooms(broker realtime.Broker) *Rooms {
	return &Rooms{frames: realtime.NewTopics("room.", broker, realtime.TopicsOptions[RoomFrame]{
		GapNotice: func(key string) RoomFrame { return RoomFrame{Text: "resync"} },
	})}
}

// in the socket's handler, once the user is known to be a member of room:
func (r *Rooms) join(room string, s *bites.Socket[RoomFrame]) error {
	return r.frames.Subscribe(room, s)
}

// anywhere, such as the handler of a POST:
func (r *Rooms) say(room, text string) error {
	return r.frames.Publish(room, RoomFrame{Text: text})
}
```

[`Subscribe(key, s)`](../reference/realtime.md#realtimetopicssubscribe) adds a socket, [`Unsubscribe`](../reference/realtime.md#realtimetopicsunsubscribe) removes it, [`Len(key)`](../reference/realtime.md#realtimetopicslen) counts and [`Keys()`](../reference/realtime.md#realtimetopicskeys) counts the keys held, and [`Publish(key, v)`](../reference/realtime.md#realtimetopicspublish) sends `v` to every socket of the key on every instance. Each key is a topic made when its first socket subscribes and dropped when its last leaves, so the family holds only the keys that have a socket on this instance and you keep no map and no lock. `Subscribe` returns an error for an empty key, and for one the broker does not carry, so return it from the handler. Take the key from what the handler knows (the User from a Provider, a room id it checked against the database), never straight from a client's message: the family holds a key for as long as a socket is in it.

A publish encodes and frames the message once and queues the same frame on every subscriber ([ADR 0038](../adr/0038-a-broadcast-is-framed-once-and-shared.md)). It never blocks: a subscriber whose queue is full is closed and does not hold the others. A socket leaves every topic when it closes, so your own registry never leaks a closed socket.

**A message for one user, or for the members of a private room only, goes on a key of their own.** A publish is one frame for every subscriber, so it cannot carry something meant for one of them (the sender's own acknowledgement, a private room's activity that another member of the Space must not see): give each User a key of a family (`user.` and `42`) and each private room one, subscribe a socket to its User's key and to the rooms it may see, and publish to the key whose subscribers are exactly the readers. A socket of a non-member is then never in the topic, which is the check, and a test proves it with [`ExpectNothing`](../reference/bitetest.md#bitetestwsexpectnothing) on that socket.

**The prefix is the start of every name of the family, the same on every instance.** Key `7` is the broker name `room.7`, so the prefix must not begin another name the broker carries: give each family a prefix of its own that ends in a separator. `Publish(key, v)` goes straight to the broker whether or not this instance has a socket of that key, so the instance that handles a POST need not hold the room's sockets. Topics are cheap enough to count by the hundred per socket (measured in [`docs/research/topic-cost`](../research/topic-cost/README.md)): a key with its one socket is 735 B on a brokered family and 511 B on a `LocalBroker`, nothing once its last socket has left, and each further socket in a key 37 B, beside the 1695 B an idle socket costs. The design is [ADR 0084](../adr/0084-a-name-made-from-data-is-a-key-of-a-topics-family.md).

**The server's own code hears one key of the family with [`Listen`](../reference/realtime.md#realtimetopicslisten).** `stop, err := rooms.Listen("7", func(f RoomFrame) { ... })` calls the function with every message of key `7`, after `Resolve`, with no Socket: for a cache that drops an entry per key, and for a test of what the family delivers that needs no WebSocket route. The key is held while a function listens, as it is while a Socket is subscribed.

## Streaming a topic as Server-Sent Events

**A client that only reads, or cannot open a WebSocket, watches the same key as an event stream: the handler returns [`Topics.Events`](../reference/realtime.md#realtimetopicsevents)`(key)`.** The stream gets each message a socket of the key gets, as one event whose data is its JSON, on every instance:

<!-- compiles: decls -->
```go
type WatchRoom struct {
	Room string `path:"room"`
}

func (r *Rooms) Watch(ctx context.Context, in WatchRoom) (bites.Events[RoomFrame], error) {
	return r.frames.Events(in.Room)
}
```

A reader is held to what a socket is held to ([ADR 0037](../adr/0037-a-slow-reader-is-closed-not-buffered-forever.md), [ADR 0038](../adr/0038-a-broadcast-is-framed-once-and-shared.md)): the stream opens with the comment `open`; each message is encoded once for every reader of the key on the instance; a reader's queue is bounded by `Limits.SendQueue`, and a reader that falls behind it is sent the family's `GapNotice`, then a comment that says why, and its stream ends with a Warn, so its `EventSource` reconnects and reads the history; and a keep-alive comment goes out every `Limits.HeartbeatInterval`. An empty key, or one the broker does not carry, is the handler's error, before the stream opens. The rest of event streams is the [streaming guide](./streaming.md).

## Compressing the frames

**Turn on permessage-deflate and the JSON frames go compressed to every browser that asks.** A protocol of presence snapshots, collaborative operations or streamed text repeats the same keys, and compresses well:

<!-- compiles: decls -->
```go
func newChatApp() *bites.App {
	return bites.New(bites.Options{WebSocketCompression: &bites.WebSocketCompression{MinSize: 256}})
}
```

It is off by default and keeps no memory for a socket: every message is compressed on its own (no context takeover), so a thousand idle sockets cost what they did. A message under `MinSize` is sent plain. A topic compresses a message once for all its sockets. A message a client sends compressed is held to the route's [`MaxMessage`](../reference/websocket.md#maxmessage) once inflated, so a small message cannot hold more than a plain one. See [`Options.WebSocketCompression`](../reference/websocket.md#optionswebsocketcompression) and [ADR 0040](../adr/0040-no-permessage-deflate-for-now.md).

## Leaving one socket out of a message

**A message that every socket of a topic should get, except the ones whose user muted its sender, is one topic with [`SubscribeUnless`](../reference/realtime.md#realtimetopicssubscribeunless).** Subscribe the socket with a function that returns true for the messages it must not get; the others still get them, and the message is still framed once. The function reads the user's current state, so a mute needs no new subscription:

<!-- compiles: decls -->
```go
type SpaceMsg struct {
	From int64
	Text string
}

type Mutes struct {
	mu    sync.RWMutex
	muted map[int64]bool
}

func (m *Mutes) has(from int64) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.muted[from]
}

func joinSpace(spaces *realtime.Topics[SpaceMsg], space string, s *bites.Socket[SpaceMsg], mutes *Mutes) error {
	return spaces.SubscribeUnless(space, s, func(v SpaceMsg) bool { return mutes.has(v.From) })
}
```

`Subscribe` on the same socket takes the function away, and `SubscribeUnless` again replaces it. The function runs on the goroutine that delivers (the publisher's with a `LocalBroker`, the broker's otherwise), outside the topic's lock, so keep it quick and never block in it. A panic in it is logged at Error and leaves that socket out of that message: a filter that fails holds the message back, it does not let it through. This is for what a user chose not to see; a message a non-member must never receive belongs on a key the non-member is not in. Decision: [ADR 0084](../adr/0084-a-name-made-from-data-is-a-key-of-a-topics-family.md).

## Across several instances

**To reach the sockets and event streams of every instance, give `NewTopics` a [`realtime.Broker`](../reference/realtime.md#realtimebroker) every instance shares, in place of the `LocalBroker`.** The Postgres broker is the module [`pgnotify`](../reference/pgnotify.md), which uses the database the application already has:

```go
broker := pgnotify.New(pgnotify.Options{
	URL: cfg.DatabaseURL, Pool: db, // a bites.Secret; db is the app's *pg.Pool, which Publish uses (nil opens one from URL)
})
// Run holds the one LISTEN connection and reopens it when it drops; Close ends it, after the drain
// and before the pool it publishes on is closed; Ready makes /readyz follow the connection.
app.Manage(db, broker)

rooms := realtime.NewTopics("room.", broker, realtime.TopicsOptions[Frame]{
	GapNotice: func(key string) Frame { return Frame{Kind: "resync"} },
})
```

**Where the instances share NATS and not a database, the broker is the module [`natsbroker`](../reference/natsbroker.md)**, which has the same lifecycle and is held to the same suite:

```go
broker := natsbroker.New(natsbroker.Options{
	URL:    cfg.NatsURL, // a bites.Secret, such as nats://nats-1:4222,nats://nats-2:4222
	Prefix: "myapp", // the subject of "room.7" is "myapp.room.7"; applications on one server use different prefixes
})
app.Manage(broker)
```

It delivers at most once, so the gap of the third point below is how an application learns it missed a message, and a `Publish` made while the connection is down returns `natsbroker.ErrNotConnected`, which is a [`realtime.ErrBrokerDown`](../reference/realtime.md#realtimeerrbrokerdown), and sends nothing, so the same "treat a failed publish as a log line" applies. A key with a space, a `*` or `>`, or an empty part between dots is refused, because NATS would read it as something else: encode a key that comes from data (hex, or `base64.RawURLEncoding`) before it is given to a `Topics`. Decision: [ADR 0094](../adr/0094-a-nats-broker-is-a-module-with-at-most-once-delivery-and-a-name-is-its-subject.md).

**Where the instances share Redis or Valkey, the broker is the module [`redisbroker`](../reference/redisbroker.md)**, which takes the application's go-redis client, as the Redis cache and session stores do, and has the same lifecycle and suite:

```go
client := redis.NewClient(&redis.Options{Addr: cfg.RedisAddr}) // the app's client; the broker never closes it
broker := redisbroker.NewWith(client, redisbroker.Options{
	Prefix: "myapp", // the channel of "room.7" is "myapp:room.7"; applications on one server use different prefixes
})
app.Manage(broker)
```

It delivers at most once, as NATS does, with the gap of the third point below when its subscription connection was lost; a `Publish` that cannot reach Redis wraps `realtime.ErrBrokerDown`. It carries any key that is text, a payload over `MaxPayload` (1 MiB) is a `*realtime.PayloadError`, and a `*redis.Ring` is refused at `NewWith`. go-redis sends a `PUBLISH` again when its reply was lost, which can deliver a message twice: give the client `MaxRetries: -1` when a duplicate matters. Decision: [ADR 0117](../adr/0117-a-redis-broker-is-a-module-over-publish-and-subscribe-with-one-pattern-subscription-an-instance.md).

A broker is a Component with a `Run`, a `Ready` and a `Close`, so `Manage` is all the wiring it needs: it starts the connection before the app listens, fails `/readyz` while the connection is down and closes it after the drain. A `realtime.NewLocalBroker()` is a Component too, ready at once, so the same line serves a program of one instance.

**A broker that is closed or loses its credential ends its subscriptions, and the family says so.** A connection that drops and returns is a gap (the third point below); a failure that will not mend, such as `Close` or a revoked credential, is reported once to the topic, which logs it at Error with the topic's name, closes its sockets with [`CloseInternalError`](../reference/websocket.md#closeinternalerror) and ends its event streams with a comment, so a client reconnects and the next socket subscribes again, instead of every socket silently hearing nothing. A `Publish` that fails because the broker is down wraps `realtime.ErrBrokerDown`, and one after `Close` wraps `realtime.ErrBrokerClosed`; a handler that returns either answers 503, and `errors.Is` tells them from a message that is too large (`*realtime.PayloadError`). `Ready` is also how a failed `Publish` is told to be the broker's being down: a `Topics` asks a broker that has `Ready` (or the older [`realtime.BrokerReadiness`](../reference/realtime.md#realtimebrokerreadiness) `Listening`), and `/readyz` follows the same word through `Manage`. A broker you write implements `Subscribe(name, realtime.Subscriber)` and is held to the contract by `bitetest.TestBroker`.

Four things hold, and the design is [ADR 0081](../adr/0081-a-topic-reaches-other-instances-through-a-broker-and-postgres-is-a-module.md):

- **`Publish` goes through the broker, and the broker delivers to every instance's sockets, the publisher's own included.** There is no second, local path, so a message is never delivered twice to the sockets of the instance that published it, and every instance hears the same order. A `Publish` that fails delivers nothing and returns the error: post to the database first, then publish, and treat a failed publish as a log line, because the message is stored.
- **A message too big is an error, never cut.** Postgres limits a notification to 7999 bytes, the topic's name and a newline included; `Publish` over it returns a [`*realtime.PayloadError`](../reference/realtime.md#realtimepayloaderror), found with `errors.As`, whose `Limit` is what is left to the payload of that name (the name and the newline already taken off), so you never compute it, and a failed broker is a different error. Keep the message small, or publish a reference and give the family a `Resolve` that reads the full message on each instance before its sockets get it: `TopicsOptions.Resolve` is given the key and the message, `func(key string, f Frame) (Frame, bool)`, and runs on the delivery goroutine, so give its query a timeout. `TopicsOptions.MaxPayload` (1 MiB) bounds every broker; the broker's own lower limit is the `*PayloadError` of the `Publish` that goes over it.

  ```go
  var pe *realtime.PayloadError
  if err := rooms.Publish(key, frame); errors.As(err, &pe) {
	err = rooms.Publish(key, Frame{Ref: frame.ID}) // too big for the broker: send the reference
  }
  ```
- **Notifications can be missed, and the family says so.** Postgres keeps none for a listener that is not connected. When the connection comes back, each key held on this instance is sent its `TopicsOptions.GapNotice`: the framework does not know your message type, so you say what the clients are told, a message that makes them read the history again, and its sockets, event readers and `Listen` functions get it. Without a `GapNotice` the gap is only logged at Warn, one line a second at most.
- **A key listens while it has a socket, a reader or a function.** A key nobody is in costs the broker nothing. `/readyz` fails while the broker's `Ready` is false, so a balancer sends new sockets to an instance that hears.

**When a family's message is a [tagged union](#a-protocol-of-several-kinds-of-frame), make the reference a variant that only servers carry**, so no client is told of it: it crosses the broker as any variant, `Resolve` turns it into the one the sockets get, and one that is still there is not sent (a Warn names the topic and the variant):

<!-- compiles: decls -->
```go
type NoteRef struct{ ID string }
type Note struct{ ID, Text string }

type RelayedFrame struct {
	Note bites.Opt[Note]
	Ref  bites.Opt[NoteRef] `validate:"readonly"` // published when the message is too big for the broker
}

func (RelayedFrame) Discriminator() string { return "type" }

func notes(broker realtime.Broker, load func(id string) (Note, error)) *realtime.Topics[RelayedFrame] {
	return realtime.NewTopics("notes.", broker, realtime.TopicsOptions[RelayedFrame]{
		Resolve: func(key string, f RelayedFrame) (RelayedFrame, bool) {
			ref, ok := f.Ref.Get()
			if !ok {
				return f, true
			}
			full, err := load(ref.ID)
			return RelayedFrame{Note: bites.Some(full)}, err == nil
		}, // the reference never reaches the API document or a socket
	})
}
```

**A cache that must drop an entry on every instance at once (a revoked session, a suspended tenant) is a family of functions only**, heard with `Listen`: each instance listens to a constant key, the instance that changes an entry publishes its id, and the `GapNotice` tells the listener to clear the whole cache, since an eviction may have been missed. The key listens to its broker while it has a function, with no socket:

<!-- compiles: decls -->
```go
type Evict struct{ Key string } // an empty Key clears every entry

func evictions(broker realtime.Broker, cache *sync.Map) (*realtime.Topics[Evict], func(), error) {
	t := realtime.NewTopics("cache.", broker, realtime.TopicsOptions[Evict]{
		GapNotice: func(string) Evict { return Evict{} },
	})
	stop, err := t.Listen("sessions", func(e Evict) {
		if e.Key == "" {
			cache.Clear()
			return
		}
		cache.Delete(e.Key)
	})
	return t, stop, err // on a revocation, on any instance: t.Publish("sessions", Evict{Key: id})
}
```

The function runs on the broker's delivery goroutine, one message after another, so it must not block: one that has slow work starts its own goroutine. A panic in it is logged and the next message still arrives.

A test uses [`bitetest.NewBroker`](../reference/bitetest.md#bitetestbroker), with `Peer()` for a second instance, `Gap()` and `Fail`. The whole program is `examples/chat`.

## Choosing which sites may open a socket

**Every WebSocket route checks `Origin` before any Provider runs, and an origin of another site is a 403.** A browser attaches cookies to a handshake from any site and CORS does not apply to WebSockets, so without the check a page on another site could open a socket that a cookie-reading Provider authenticates as the victim ([ADR 0046](../adr/0046-websocket-origins-and-inbound-limits.md)).

By default the origin's host and port must equal the request's `Host`, or, behind a proxy that rewrites the host, the `X-Forwarded-Host` it wrote when you set [`ForwardedHost`](./deploying.md#behind-a-load-balancer). A handshake with no `Origin` header is accepted, because browsers always send one, so its absence means a client that is not a browser. Other origins are listed:

<!-- compiles: body -->
```go
// for every WebSocket route of the app
app = bites.New(bites.Options{WebSocketOrigins: []string{"https://app.example.com"}})

// for one route; the route's list replaces the app's
app.Public().WebSocket("/chat", (&Chat{}).Join, bites.AllowOrigins("https://app.example.com", "http://localhost:5173"))
```

[`Options.WebSocketOrigins`](../reference/websocket.md#optionswebsocketorigins) sets the app's list, the origins of your own pages: [`CSRF`](../reference/security.md#csrfoptions) with no `Origins` takes the same list, so a page with forms and sockets is named once ([security guide](./security.md#refusing-cross-site-forgeries)). [`AllowOrigins`](../reference/websocket.md#alloworigins) sets a route's or a group's and narrows the app's: when the app has a list, an origin outside it panics at Registration (`WebSocket /chat: AllowOrigins("https://other.example") is not in the app's list ...`); to give one route an origin of its own, add it to the app's list, or give the app no list and list origins per route. Each entry is a full origin, `scheme://host[:port]`, compared exactly after lower-casing. [`AllowAnyOrigin`](../reference/websocket.md#allowanyorigin) and [`Options.AnyWebSocketOrigin`](../reference/websocket.md#optionswebsocketorigins) let any site in; they are separate names so the choice shows in review, and a route that authenticates by cookie is then open to cross-site hijacking. `AllowOrigins("*")`, `"null"`, an entry with no scheme, a path or a wildcard, and `AllowAnyOrigin` beside a list are refused at Registration.

```http
GET /chat HTTP/1.1
Host: api.example.com
Upgrade: websocket
Connection: Upgrade
Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==
Sec-WebSocket-Version: 13
Origin: https://evil.example

HTTP/1.1 403 Forbidden
Content-Type: application/problem+json
```

The other handshake answers are 405 with `Allow: GET` for another method, 400 for a malformed handshake, and 426 with `Sec-WebSocket-Version: 13` for another version. Each has a `detail` that names the route as a WebSocket route.

## Limits, slow readers and heartbeats

**Everything a client sends and everything queued for it is bounded, and a socket that passes a bound is closed with the status RFC 6455 gives.** The defaults are on the [limits page](./limits.md#websocket-limits).

- [`MaxMessage(n)`](../reference/websocket.md#maxmessage) sets the most bytes of one reassembled message on a route (64 KiB by default); over it the socket is closed with `CloseMessageTooBig` (1009). It cannot exceed the app-wide reassembly budget, which is refused at Registration.
- A message not finished within the message timeout closes with `ClosePolicyViolation` (1008), and the memory all sockets hold for messages being assembled is one app-wide budget; a socket that would pass it closes with `CloseTryAgainLater` (1013).
- **A socket's send queue is bounded, 1 MiB by default.** `Send` and `Publish` never block; a message that would overflow the queue makes `Send` return [`ErrSendQueueFull`](../reference/websocket.md#errsendqueuefull) and closes the socket with `ClosePolicyViolation`. The bytes queued on all sockets together are bounded too (64 MiB), and a socket that would pass that closes with `CloseTryAgainLater` ([ADR 0037](../adr/0037-a-slow-reader-is-closed-not-buffered-forever.md)). A reader that falls behind loses its connection and does not grow the server's memory.
- **The server pings every socket every 30 seconds and closes it at the second ping in a row that goes unanswered**, with `ClosePolicyViolation`. Any pong, solicited or not, counts. All sockets share one timer wheel, so an idle socket holds no timer of its own ([ADR 0039](../adr/0039-heartbeats-run-on-one-timer-wheel.md)). A burst of more than 32 pings or pongs closes with `ClosePolicyViolation`.

All of these are fields of [`Limits`](../reference/app.md#limits) given to [`Options.Limits`](../reference/app.md#options).

## Closing, and the 1001 at Shutdown

**Close a socket with `s.Close(status, reason)`, or by returning an error from `OnMessage`.** The server sends the close frame, waits for the client's answer, and ends the connection after five seconds if none comes; `OnClose` sees the server's status with `Remote` false.

**[`Shutdown`](../reference/app.md#applistenandserve) sends every open WebSocket a close with [`CloseGoingAway`](../reference/websocket.md#closegoingaway) (1001).** Each is sent after a short random delay, 1 ms a socket and at most 3 seconds, so thousands of clients do not reconnect in the same millisecond; [`Options.GoAwaySpread`](../reference/websocket.md#optionsgoawayspread) raises the 3 seconds for an app with more sockets than the other instances can take at once ([ADR 0029](../adr/0029-shutdown-drains-and-then-closes.md), [deploying](./deploying.md#spreading-the-websocket-closes-of-a-rolling-deploy)). `OnClose` sees `CloseGoingAway` whether the client answers or not. Write the client so that 1001 and 1006 mean "reconnect with a back-off".

## Closing every socket of one user

**A [`realtime.SocketOwners`](../reference/realtime.md#realtimesocketowners) closes all the sockets of one user at once**, as when the user is signed out. Make one with [`realtime.NewSocketOwners`](../reference/realtime.md#realtimenewsocketowners)`(name, broker, options)` in your service, record each socket under the user's id when it opens, and close by id. It replaces a map of your own from users to sockets, and forgets a socket when it ends, so it never holds a closed one.

<!-- compiles: decls -->
```go
type Account struct{ ID int64 }

type Event struct{ Kind string }

// Login is the session type; its owner is the account's id (see security).
type Login struct{ UserID int64 }

func (l Login) SessionOwner() string { return strconv.FormatInt(l.UserID, 10) }

type Feed struct {
	sockets  *realtime.SocketOwners
	sessions *bites.Sessions[Login]
}

func NewFeed(b realtime.Broker, sessions *bites.Sessions[Login]) *Feed {
	return &Feed{sockets: realtime.NewSocketOwners("signout", b, realtime.SocketOwnersOptions{}), sessions: sessions}
}

func (f *Feed) Join(ctx context.Context, in struct{ Me Account }, s *bites.Socket[Event]) (bites.SendOnly, error) {
	return bites.SendOnly{}, f.sockets.Add(strconv.FormatInt(in.Me.ID, 10), s)
}

// Disable signs a user out everywhere: sessions first, so no new request is let in, then sockets.
func (f *Feed) Disable(ctx context.Context, in struct{ ID int64 `path:"id"` }) (bites.NoContent, error) {
	owner := strconv.FormatInt(in.ID, 10)
	if _, err := f.sessions.RevokeOwner(ctx, owner); err != nil {
		return bites.NoContent{}, err
	}
	_, err := f.sockets.Close(owner, 4401, "signed out")
	return bites.NoContent{}, err
}
```

- **`Add` returns an error for an empty owner**; return it from the handler, so a socket that could not be closed later is never opened. Take the owner from the Provider's `User`, never from a message.
- **`Close` returns how many sockets it closed** and logs one line with the owner, the count and the status. Each socket's `OnClose` sees the status and reason you gave. Use a status your client does not reconnect on (4401, not `CloseGoingAway`).
- **A socket that opens while you revoke** can be missed, for the length of one handshake. Disable the user in your database before you revoke, so a handshake that begins afterwards is refused by your `User` Provider.
- **With a `LocalBroker` it reaches this process's sockets.** With several instances, give it the broker they share, as below.

**With several instances, every instance uses the same name and the shared broker, and `Close` on any of them closes the owner's sockets on all of them**: it closes this instance's at once and publishes the order, and every instance closes its own (the one that published finds nothing left). Nothing else changes: `Add` and `Len` are the same, and no database connection of your own is needed.

- **The count `Close` returns is this instance's.** The other instances answer nobody.
- **A failed publish closes this instance's sockets and returns the count and the error.** The error says the other instances were not told: retry the `Close`, which is safe to repeat, or report it.
- **It listens while it holds a socket**, as a key of a `Topics` does, so an instance with no socket of the family holds no broker subscription and needs no `Close`.
- **A gap closes every socket of the family by default.** A broker that reports it may have lost orders (for Postgres, the `LISTEN` connection dropped and came back) cannot say whether a sign-out was among them, so each socket this instance holds is closed with [`CloseServiceRestart`](../reference/websocket.md#closeservicerestart) (1012), spread over a window of 1 ms a socket, at most the app's [`Options.GoAwaySpread`](../reference/websocket.md#optionsgoawayspread). The client reconnects, your Provider authenticates it again and a disabled user is refused. It costs a reconnect of every socket of the family on every reconnect of the broker's connection. `SocketOwnersOptions.OnGap` replaces it, for an application that would rather log, or check its users in its own database and `Close` the ones signed out; then a missed sign-out is yours to catch.
- **A server that hears an order for the sockets of other code**, such as a cache that drops an entry, uses a `Topics` and [`Listen`](../reference/realtime.md#realtimetopicslisten) ([across several instances](#across-several-instances)), not `SocketOwners`.

## Providers and middleware on a socket route

**A Provider or a middleware refuses a handshake exactly as it refuses a request.** The order is: the origin check, then the middleware around the route, the Providers, Input decoding and `Validate`, the handler, and then the 101 ([ADR 0048](../adr/0048-groups-and-the-order-things-run-in.md)). A Provider that returns `bites.Unauthorized` answers 401 with no upgrade, and a middleware can add a header to the 101. An error returned by the handler before it returns the `Inbox` is the answer in place of the upgrade, and the `Socket` it was given is dead. A message sent through the socket before the handler returned goes out after the 101.

A Provider runs once at the handshake, not for each message; a message handler reads what the Provider gave from the closure, as `in.User` is read above, or from the application's own map keyed by the socket. Browsers cannot set headers on a WebSocket, so a browser-facing route authenticates with a cookie or a query ticket, which is why the origin check comes first.

## A browser and its credential

**A browser's `new WebSocket(url)` and `new EventSource(url)` send no header the page chose, so a route they open takes its credential from a cookie or from a ticket in the query.** A cookie needs nothing more: the session user of [security](./security.md#keeping-a-session) is a Provider like any other and works here as on any route. A token kept by the page's script is exchanged first for a short-lived ticket, which the page puts in the URL, and a Provider reads it from a field of its dependencies tagged `query` (a Provider's dependency struct names the source of each field with a `header`, `query` or `cookie` tag). A Provider may read a `query` field only on a WebSocket route or a route that answers `Events`; it is decoded and checked as the Input's query is, and a strict query (`RejectUnknownQueryKeys`) lets its keys through:

<!-- compiles: decls -->
```go
type Viewer struct{ Name string }

func viewerFromTicket(ctx context.Context, d struct {
	Ticket bites.Opt[string] `query:"ticket"`
}) (Viewer, error) {
	t, ok := d.Ticket.Get()
	if !ok || t == "" {
		return Viewer{}, bites.Unauthorized("open the socket with ?ticket=, from POST /tickets")
	}
	return Viewer{Name: t}, nil // look the ticket up, and forget it: it is good once
}
```

<!-- compiles: body -->
```go
app.Provide(viewerFromTicket)
```

Make the ticket good once and for a minute: a URL is kept by proxies and, for a page, by the browser's history, though bites' access log writes the path without the query. The `ticket` is stated in the API document as a query parameter of an event stream route, since the Provider's `query` field is a parameter of every route that runs it; WebSocket routes are not in it.

The [OpenAPI document](./openapi.md#what-is-left-out) states a WebSocket route as the `get` of its handshake, with its parameters (the ticket above as a query parameter), its refusals and its messages under `x-websocket`; a [test](./testing.md#testing-a-websocket) speaks the frames over the in-memory connections.
