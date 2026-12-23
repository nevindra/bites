# WebSockets

**The WebSocket routes, the Socket a handler sends on, the Inbox that receives messages, the close statuses, compression, and the limits and origin checks of a route.**

**Guide:** [WebSockets](../guide/websockets.md) · **Design:** [WebSockets](../design/websocket.md)

Broadcasting to many sockets and event readers, and closing the sockets of one User, are in [realtime](./realtime.md).

A WebSocket route is typed like an HTTP route, and so are its messages ([ADR 0036](../adr/0036-websocket-routes-are-typed-like-http-routes.md)). Its handler is `func(ctx context.Context, in In, s *Socket[Out]) (Inbox[Msg], error)`. The upgrade request is an HTTP request: the Input is decoded and checked exactly as an HTTP route's is (its tagged fields, its Providers, `Validate`, the refusals at Registration and the 400 policy), and the middleware around the route runs, all before the 101 and after the Origin check, so a request that would be refused is never upgraded. An error the handler returns before the Inbox is the answer in place of the upgrade, and the Socket it was given is dead. The returned Inbox carries the functions the engine calls with the socket's messages and its close, which use the handler's `s` and `in` as any closure does (`bites.SendOnly{}` for a socket the client only listens on); there is no `Read` for user code, because the engine owns the read loop and an idle socket holds no goroutine ([ADR 0035](../adr/0035-websockets-are-message-handlers-with-no-user-read-loop.md)).

Messages: `Msg` is a struct, slice or map (decoded from the JSON of each text message), `[]byte` (the bytes of a text or binary frame, copied), or `Raw[T]` (decoded, with the exact bytes kept). `Out` is any type JSON can write, sent as a text frame, or `[]byte`, sent as a binary frame. Any `Msg` other than `[]byte` answers a binary frame with a close of [`CloseUnsupportedData`](#closeunsupporteddata) (1003).

The handshake answers are 405 with `Allow: GET` for another method, 400 problem+json for a malformed handshake, 426 with `Sec-WebSocket-Version: 13` for another version and 403 problem+json for a refused Origin. The handshake needs no `Origin` header: a request with none is accepted, because browsers always send one.

Allocations: an `OnMessage` costs 1 (the message's slab) plus 1 for each list the message fills; a `Send` costs 1 (the frame); a [`realtime.Topics.Publish`](./realtime.md#realtimetopicspublish) to Sockets costs 1 up to 64 subscribers and 3 to 4 beyond ([ADR 0003](../adr/0003-the-trade-budget.md)).

What Registration refuses (rows of the refusal table, after the label `WebSocket /x:`):

| Mistake | Reason in the message |
|---|---|
| a nil handler | `the handler is nil` |
| a wildcard and no `path` field | ``the pattern has {id}, but Empty has no field tagged path:"id": add one, as ID string `path:"id"` `` |
| an Input with a `Body` | `BodyOnGet.Body is the request body, but a GET route has no request body: put the values in the query (a field tagged query:"name"); what a client sends after the handshake is a message of the Socket` |
| an untagged Input field no Provider covers | `WithAuth.Auth has no source: give it a path, query, header or cookie tag, name it Body or Form, or provide its type string with app.Provide` |
| a Socket that sends a status wrapper | `the handler's Socket sends OK[...], one of the framework's response types; a WebSocket message is a plain value, written as JSON (or []byte, written as a binary frame), and has no status or headers` |
| an `Out` that cannot be written as JSON | `the Socket's message type cannot be written as JSON: chan int: a field of kind chan cannot be encoded` |
| a `Msg` with a `Validate` method, which a message does not run | `the Inbox's message type validatedMsg has a Validate method, which is not run on a message: state a rule of one field in its validate or pattern tag (a message that breaks one is malformed, 1007), and check across fields in OnMessage, returning &bites.CloseError{Status: bites.CloseInvalidData, Reason: "..."} to close the socket or sending an answer to keep it` |
| a tag another framework reads on a member of `Out` or `Msg`, and a source tag on one of `Msg` | `movedFrame.Room has a query tag, but a member of a message takes its name from json, not query: write json:"room", or move the field onto the Input, which is read from the handshake` |
| `json:",omitempty"` on a pointer, an interface, an `Opt` or a `Null` of `Out` | `Frame.Note is tagged ,omitempty on a *string, so a value written as "", [], {} or null is left out, not only a nil: write json:",omitzero", which leaves out only a nil` |
| a `Msg` that is a number or other scalar | `the Inbox's message type is int; a message is a struct, slice or map (read as JSON), []byte or Raw[T]` |
| a `Msg` that holds a `Form` or an `Upload` | `the Inbox's message type holds UploadInJSON, which is a kind of request body; a message is JSON, []byte or Raw[T]` |
| a `Msg` JSON cannot decode into | `the Inbox's message type cannot be read from JSON: struct { C chan int }.C: a field of kind chan cannot be decoded` |
| `Returns` | `Returns lists the answers of a handler that returns an interface, but a WebSocket handler returns an Inbox and answers 101: its messages are the Socket's and the Inbox's types` |
| `MediaType` or `SendsHeader` | `SendsHeader states what a handler's answer sends, but a WebSocket route answers 101 with no body, and its messages are the Socket's type` |
| `Options.WebSocketCloseSpread` below zero | `Options.WebSocketCloseSpread: the window is -1s, which is not a window: give a positive duration such as 10*time.Second, or zero for the default of 3s` |
| `MaxMessage` of zero or below | `MaxMessage(0) is not a limit: it must be a positive number of bytes` |
| `MaxMessage` above the reassembly budget | `MaxMessage is 134217728 bytes, above the app's reassembly budget of 67108864 bytes (Limits.ReassemblyBudget), so a message of that size could never be assembled: lower MaxMessage or raise the budget` |

The origin refusals are under [`AllowOrigins`](#alloworigins).

<!-- compiles: decls -->

```go
type JoinRoom struct {
	ID int64 `path:"id"`
}

type ChatIn struct{ Text string }

type ChatOut struct {
	From string
	Text string
}

type Rooms struct {
	rooms *realtime.Topics[ChatOut]
}

func (r *Rooms) Join(ctx context.Context, in JoinRoom, s *bites.Socket[ChatOut]) (bites.Inbox[ChatIn], error) {
	key := strconv.FormatInt(in.ID, 10)
	if err := r.rooms.Subscribe(key, s); err != nil {
		return bites.Inbox[ChatIn]{}, err
	}
	return bites.Inbox[ChatIn]{
		OnMessage: func(ctx context.Context, msg ChatIn) error {
			return r.rooms.Publish(key, ChatOut{From: "someone", Text: msg.Text})
		},
		OnMalformed: func(ctx context.Context, raw []byte, err error) error {
			return s.Send(ChatOut{From: "server", Text: "could not read that"})
		},
		OnClose: func(info bites.CloseInfo) {},
	}, nil
}
```

<!-- compiles: body -->

```go
rooms := &Rooms{rooms: realtime.NewTopics[ChatOut]("room.", realtime.NewLocalBroker(), realtime.TopicsOptions[ChatOut]{})}
route := app.Public().WebSocket("/rooms/{id}", rooms.Join, bites.MaxMessage(8<<10), bites.AllowOrigins("https://app.example.com"))
_ = route
```

Guide: [WebSockets](../guide/websockets.md). Decisions: [ADR 0035](../adr/0035-websockets-are-message-handlers-with-no-user-read-loop.md), [ADR 0036](../adr/0036-websocket-routes-are-typed-like-http-routes.md), [ADR 0047](../adr/0047-a-socket-is-a-handle-and-a-topic-is-a-broadcast.md).

## Registering

### `Router.WebSocket`

```go
func (r *Router) WebSocket[In, Out, Msg any](pattern string, h func(context.Context, In, *Socket[Out]) (Inbox[Msg], error), opts ...RouteOption) Route[In]
```

WebSocket adds a WebSocket route at GET `pattern`, below the Router's prefix and under its policies: the handshake runs the pipeline of a typed route. The `Origin` is checked first, before the Providers and the Input run ([`AllowOrigins`](#alloworigins)). The route options it takes are `MaxMessage`, `AllowOrigins`, `AllowAnyOrigin`, `Use`, `UseEach`, `Tag`, `Summary`, `Description`, `OperationID`, `Deprecated`, `ErrorStatuses`, `ErrorStatus` and `Undocumented`. `Returns`, `MediaType` and `SendsHeader` are refused, since a WebSocket route answers 101 with no body. A message sent from the handler before it returns goes out after the 101. A mistake in the types is returned by `Check`. It returns the route's [`Route`](./app.md#route), the one way to write its URL ([`Route.URL`](./app.md#routeurl)), as `Get` does: a page that opens the socket is given `join.URL(in)`, with the `ws:` or `wss:` scheme in front.

A protocol of several kinds of frame is a tagged union in each direction, a struct of `Opt` variants with a [`Discriminator`](./input.md#discriminator-method) method: `Inbox[ClientFrame]` reads `{"type":"join","room":7}` into `ClientFrame.Join`, and `Socket[ServerFrame]` writes the one variant set ([ADR 0083](../adr/0083-a-json-value-of-several-kinds-is-a-tagged-union-of-opt-variants.md)).

## The Socket

### `Socket`

```go
type Socket[Out any] struct {
	// Has unexported fields.
}
```

Socket is the handle a WebSocket route's handler is given for sending to one client. It is safe to use from any goroutine and safe to keep: it is never reused for another connection, so a Socket kept after its connection closed only returns [`ErrSocketClosed`](#errsocketclosed) ([ADR 0008](../adr/0008-no-pooled-object-reaches-the-user.md)). Server push from outside a request, such as a Postgres `LISTEN` loop, is a goroutine of the application's calling `Send` or a [`realtime.Topics`](./realtime.md#realtimetopics) `Publish`.

### `Socket.Send`

```go
func (s *Socket[Out]) Send(v Out) error
```

Send encodes `v` on the calling goroutine and queues the frame; it never blocks. An `Out` of `[]byte` is sent as a binary frame and every other `Out` as a text frame holding its JSON. It fails with `ErrSocketClosed` once the socket is closing or closed, and with [`ErrSendQueueFull`](#errsendqueuefull), closing the socket with [`ClosePolicyViolation`](#closepolicyviolation) (1008), when its queue would pass `Limits.SendQueue`. A message whose frame alone is larger than `Limits.SendQueue`, compressed when the client agreed to compression, is an error that names both sizes, and is not `ErrSendQueueFull`: nothing is sent and the socket stays open. It returns an encoding error for a value JSON cannot write, and for a value of a [tagged union](input.md#discriminator-method) whose present variant is marked [`readonly`](input.md#a-variant-only-the-server-sends): the error is a [`*ServerOnlyError`](#serveronlyerror), found with `errors.As`, which names the union, the variant's tag and its field; nothing is sent and the socket stays open.


### `ServerOnlyError`

```go
type ServerOnlyError = jsoncodec.ServerOnlyError // fields: Union reflect.Type; Variant, Field string
```

ServerOnlyError is what `Socket.Send`, a [`realtime.Topics`](./realtime.md#realtimetopics) publish to its sockets and an answer's encoding return when a [tagged union](input.md#discriminator-method) holds a variant marked [`readonly`](input.md#a-variant-only-the-server-sends): such a variant is never sent to a client. `Union` is the union's type, `Variant` the tag of the variant that was set and `Field` its Go field. Find it with `errors.As`; turn the value into a variant a client may receive first, which the `Resolve` of its [`TopicsOptions`](./realtime.md#realtimetopicsoptions) does ([ADR 0083](../adr/0083-a-json-value-of-several-kinds-is-a-tagged-union-of-opt-variants.md)).
### `Socket.Close`

```go
func (s *Socket[Out]) Close(status uint16, reason string) error
```

Close starts the close handshake with a status and a reason. The status must be one a server may send (1000 to 1003, 1007 to 1014, 3000 to 4999; the [named ones](#closenormal) are constants) and the reason at most 123 bytes of UTF-8; otherwise it returns an error and leaves the socket open. Later sends fail with `ErrSocketClosed`; the connection ends when the client answers or after five seconds.

### `Socket.CloseAt`

```go
func (s *Socket[Out]) CloseAt(t time.Time, status uint16, reason string) error
```

CloseAt closes the socket as [`Close`](#socketclose) does when the app's clock (`Options.Clock`) reaches `t`, and at once when `t` has passed. A socket is authenticated once, at the handshake, so a socket that outlives its credential must be closed by the handler: call `CloseAt` with the credential's expiry and [`CloseUnauthorized`](#closeunauthorized), and the client connects again with a new token. The status and reason are checked as `Close` checks them and the error is returned at once; a socket that is closing or has ended returns `ErrSocketClosed`. The timer exists only for a socket that calls `CloseAt` and is stopped when the socket ends; it does not count against [`MaxKeysPerSocket`](./realtime.md#realtimetopicsoptions). A socket keeps the earliest time it was given, with its status and reason: a later one changes nothing.

```go
func joinWithToken(ctx context.Context, in struct{ Claims TokenClaims }, s *bites.Socket[Frame]) (bites.SendOnly, error) {
	if err := s.CloseAt(in.Claims.ExpiresAt(), bites.CloseUnauthorized, "token expired"); err != nil {
		return bites.SendOnly{}, err
	}
	return bites.SendOnly{}, nil
}
```

Guide: [WebSockets](../guide/websockets.md). Decision: [ADR 0047](../adr/0047-a-socket-is-a-handle-and-a-topic-is-a-broadcast.md).

### `Socket.Context`

```go
func (s *Socket[Out]) Context() context.Context
```

Context is cancelled when the socket starts to close, so it has ended when `OnClose` runs: cleanup there uses `context.WithoutCancel(s.Context())`, with a timeout. It is the context `OnMessage` is given, which also ends when the client's connection closes while `OnMessage` runs. It carries the app's clock and logger, so [`Now(s.Context())`](./app.md#now) and [`Logger(s.Context())`](./observability.md#logger) answer with them, and [`Cause(s.Context())`](./errors.md#cause) returns the close cause.

### `ErrSocketClosed`

```go
var ErrSocketClosed = engine.ErrWSClosed
```

ErrSocketClosed is what a Socket returns once its connection is closed or closing, and what a Socket kept after its connection ended always returns. Test with `errors.Is(err, bites.ErrSocketClosed)`.

### `ErrSendQueueFull`

```go
var ErrSendQueueFull = engine.ErrWSQueueFull
```

ErrSendQueueFull is what `Send` returns when the message would overflow the socket's send queue (`Limits.SendQueue`, 1 MiB) or the app's (`Limits.SendBudget`, 64 MiB, which the [event readers](./realtime.md#realtimetopicsevents) of a topic share) while the sender holds the most, or still does not fit after the one holding the most was closed; the sender is closed, with `ClosePolicyViolation` (1008) for its own queue and [`CloseTryAgainLater`](#closetryagainlater) (1013) for the app's budget ([ADR 0037](../adr/0037-a-slow-reader-is-closed-not-buffered-forever.md)). Test with `errors.Is(err, bites.ErrSendQueueFull)`.

## Receiving

### `Inbox`

```go
type Inbox[Msg any] struct {
	OnMessage   func(ctx context.Context, msg Msg) error
	OnMalformed func(ctx context.Context, raw []byte, err error) error
	OnClose     func(info CloseInfo)
}
```

Inbox is what a WebSocket route's handler returns on upgrade: the functions the engine calls with the socket's messages and its close ([ADR 0035](../adr/0035-websockets-are-message-handlers-with-no-user-read-loop.md), [ADR 0047](../adr/0047-a-socket-is-a-handle-and-a-topic-is-a-broadcast.md)). The handler was given the Socket and the functions close over it, as they close over the Input, so a function that answers or closes uses the handler's `s`; the engine passes nothing else. `Msg` is the type a message from the client is decoded into; the type the server sends is the Socket's. A function that is nil is skipped, with two exceptions: a malformed message with no `OnMalformed` closes the socket with [`CloseInvalidData`](#closeinvaliddata) (1007), and any message to an Inbox with no `OnMessage` closes it with [`CloseUnsupportedData`](#closeunsupporteddata) (1003) and the reason `this socket takes no messages`. A socket the client only listens on returns [`SendOnly`](#sendonly).

- `OnMessage` receives each message, decoded from JSON into `Msg` (a `[]byte` `Msg` receives the bytes of a text or binary frame, a `Raw[T]` keeps the exact bytes). It runs for one socket's messages one at a time and in order, on the connection's own goroutine, and may block: that pauses reading from this socket alone (inbound backpressure). The server goes on pinging meanwhile and does not count the pongs, which cannot be read until `OnMessage` returns. An error closes the socket with [`CloseInternalError`](#closeinternalerror) (1011) and is logged at Error with the route, its text never sent to the client; a [`CloseError`](#closeerror) in its chain chooses the status instead and is not logged; a panic closes with 1011 too, recovered and logged. The context is cancelled when the socket starts to close, and while `OnMessage` runs also when the client closes its connection or the connection is reset, on Linux, where [`Cause(ctx)`](./errors.md#cause) is then [`ErrClientGone`](./errors.md#errclientgone); returning `ctx.Err()` then is not logged, and `OnClose` is told of a lost connection (1006). Work that must finish takes `context.WithoutCancel(ctx)`. A Close frame of a client that keeps its connection open is seen when `OnMessage` returns, and a client that vanished without a word when a ping cannot be delivered, so slow work has a timeout of its own. The context carries the app's clock and logger, so [`Now(ctx)`](./app.md#now) and [`Logger(ctx)`](./observability.md#logger) answer as in the handler.
- `OnMalformed` receives a message that did not decode, or that broke a rule of `Msg`'s `validate` or `pattern` tags (its bytes, which are its own) and the `*MalformedError`, with the same context. Returning nil drops the message and keeps the socket; an error closes it as `OnMessage`'s does.
- `OnClose` is called once, after the last `OnMessage`, when the connection has ended, on the connection's goroutine, with how it ended. The Socket the handler was given then only returns `ErrSocketClosed`, and it is the same pointer, so a function that closes over it finds it in the application's own sets. The handler's context and the Socket's [`Context`](#socketcontext) have both ended by then, so a query given either fails with `context.Canceled`: cleanup runs on `context.WithTimeout(context.WithoutCancel(s.Context()), 5*time.Second)`. A panic in it is recovered and logged.

### `SendOnly`

```go
type SendOnly = Inbox[struct{}]
```

SendOnly is what the handler of a socket the client only listens on returns: an Inbox with no `OnMessage`, so a message from the client closes the socket with [`CloseUnsupportedData`](#closeunsupporteddata) (1003) and the reason `this socket takes no messages`. Its zero value is the whole answer, `return bites.SendOnly{}, topic.Subscribe(key, s)`; set `OnClose` on it when the socket's end matters.

The inbound limits close the socket with the status RFC 6455 gives: a message over `MaxMessage` with [`CloseMessageTooBig`](#closemessagetoobig) (1009), one not finished in `MessageTimeout` with [`ClosePolicyViolation`](#closepolicyviolation) (1008), messages being assembled over `ReassemblyBudget` with [`CloseTryAgainLater`](#closetryagainlater) (1013), a binary frame to a route whose message is not `[]byte` with `CloseUnsupportedData`, a text message that is not UTF-8 with `CloseInvalidData`, a frame that is not masked with 1002 ([ADR 0046](../adr/0046-websocket-origins-and-inbound-limits.md)).

### `CloseError`

```go
type CloseError struct {
	Status uint16
	Reason string
}
```

CloseError is an error `OnMessage` or `OnMalformed` returns to close the socket with a status of its own instead of `CloseInternalError` ([ADR 0047](../adr/0047-a-socket-is-a-handle-and-a-topic-is-a-broadcast.md)). It is found through wrapping with `errors.As`, as a [`StatusError`](./errors.md#statuserror) is. The status must be one a server may send (1000 to 1003, 1007 to 1014, 3000 to 4999; the [named ones](#closenormal) are constants) and the reason at most 123 bytes of UTF-8. One that is not cannot be caught before it is returned, so the socket is then closed with `CloseInternalError` and the mistake is logged at Error. The reason is sent to the client, so it holds nothing internal.

```go
return &bites.CloseError{Status: 4001, Reason: "token expired"}
```

### `CloseError.Error`

```go
func (e *CloseError) Error() string
```

Error is `bites: close the socket with ` followed by the status and the reason.

### `CloseNormal`

```go
const CloseNormal uint16 = 1000
```

CloseNormal (1000): the purpose of the connection is fulfilled. The close statuses of RFC 6455 that the framework itself sends have a name, for [`Socket.Close`](#socketclose), [`CloseError`](#closeerror), [`realtime.SocketOwners.Close`](./realtime.md#realtimesocketownersclose) and a comparison with `CloseInfo.Status`; they are typed `uint16`, so they pass where a status goes. Any other status a server may send (1000 to 1003, 1007 to 1014, 3000 to 4999) is written as its number.

### `CloseUnauthorized`

`CloseUnauthorized` (4401): the credential that opened the socket is no longer good: the User signed out (`Sessions.RevokeOwner` sends it), was disabled, or the token expired (`Socket.CloseAt` at the token's `exp`). A client does not reconnect with the same credential.

### `CloseGoingAway`

`CloseGoingAway` (1001): the server is going away; `Shutdown` sends it to every socket.

### `CloseUnsupportedData`

`CloseUnsupportedData` (1003): the socket takes no message of this kind; sent for any message to an Inbox with no `OnMessage`, and for a binary frame to a route whose message is not `[]byte`.

### `CloseInvalidData`

`CloseInvalidData` (1007): a message did not decode and the Inbox has no `OnMalformed`, or a text message is not valid UTF-8.

### `ClosePolicyViolation`

`ClosePolicyViolation` (1008): the client broke a rule of the server: a send queue it let fill (`Limits.SendQueue`), missed pongs, a message not finished in time.

### `CloseMessageTooBig`

`CloseMessageTooBig` (1009): a message over `MaxMessage`.

### `CloseInternalError`

`CloseInternalError` (1011): `OnMessage` or `OnMalformed` failed or panicked, or the broker ended a topic's subscription for good.

### `CloseServiceRestart`

`CloseServiceRestart` (1012): reconnect; a [`realtime.SocketOwners`](./realtime.md#realtimesocketowners) sends it to every socket it holds when its broker may have lost a sign-out.

### `CloseTryAgainLater`

`CloseTryAgainLater` (1013): the server is over a budget of its own (`Limits.SendBudget`, `Limits.ReassemblyBudget`); reconnect later.

### `CloseInfo`

```go
type CloseInfo struct {
	Status uint16
	Cause  CloseCause
	Reason string
	Remote bool
	Err    error
}
```

CloseInfo says how a WebSocket ended. Its fields are:

- `Status uint16`: the close status, the client's when it closed, the server's when the server did, and 1006 for a connection that ended with no close handshake.
- `Reason string`: the text that came with the status.
- `Remote bool`: true when the client started the close.
- `Cause CloseCause`: why it ended, one of the [causes](#closecause) below; set on every socket that ends.
- `Err error`: why a connection ended with no close handshake, the read or write error.

A `Shutdown` ends every socket with [`CloseGoingAway`](#closegoingaway) (1001, `server is shutting down`) and `Remote` false ([ADR 0029](../adr/0029-shutdown-drains-and-then-closes.md)).

### `CloseCause`

```go
type CloseCause = engine.WSCause
```

CloseCause says why a WebSocket ended, as `CloseInfo.Cause` and as an Observer's `SocketClosed` is told ([ADR 0063](../adr/0063-opentelemetry-is-a-module-whose-observer-records-the-server-span-and-names-it-to-the-core.md)). The set is fixed, so `String` is safe as a metric label; the zero value is not a cause. Its one method is `String() string`, the label: `client`, `server`, `handler_error`, `queue_full`, `pong_timeout`, `shutdown`, `client_fault`, `lost`, and `unknown` for the zero value. The first thing to start the close stands: a client's close that arrives after the server's own is not the cause.

### `CauseClient`

`CauseClient` (`client`): the client started the close handshake.

### `CauseServer`

`CauseServer` (`server`): the application closed the socket, with `Socket.Close` or a returned `CloseError`.

### `CauseHandlerError`

`CauseHandlerError` (`handler_error`): `OnMessage` or `OnMalformed` returned an error or panicked; the status is `CloseInternalError`.

### `CauseQueueFull`

`CauseQueueFull` (`queue_full`): a send overflowed the socket's queue (`Limits.SendQueue`) or the app's send budget (`Limits.SendBudget`), the case [`Send`](#socketsend) reports as `ErrSendQueueFull`: a reader too slow.

### `CausePongTimeout`

`CausePongTimeout` (`pong_timeout`): the client missed `Limits.MissedPongs` pings in a row.

### `CauseShutdown`

`CauseShutdown` (`shutdown`): the server was shutting down; the status is `CloseGoingAway`.

### `CauseClientFault`

`CauseClientFault` (`client_fault`): the client broke the protocol or a limit on what it may send: a message too large or unfinished, a binary frame to a text route, a malformed message with no `OnMalformed`, a message to a socket that takes none.

### `CauseLost`

`CauseLost` (`lost`): the connection ended with no close handshake; the status is 1006.

### `MalformedError`

```go
type MalformedError struct{ Errors []FieldError }
```

MalformedError is why a message did not decode into the route's message type: the located errors, in the message's wire names, located as `message.<field>` and not `body.<field>`. A message that is JSON for the type and breaks a rule of its tags is malformed too, so with no `OnMalformed` it closes the socket with 1007. `OnMalformed` receives it as its `err`; read it with `errors.As(err, &me)` with `var me *bites.MalformedError`, and test for the kind with `errors.Is(err, bites.ErrMalformedMessage)`.

### `MalformedError.Error`

```go
func (e *MalformedError) Error() string
```

Error returns `bites: malformed message`, followed by a colon and the first located error when there is one.

### `MalformedError.Is`

```go
func (e *MalformedError) Is(target error) bool
```

Is reports whether `target` is `ErrMalformedMessage`.

### `ErrMalformedMessage`

```go
var ErrMalformedMessage = errors.New("bites: malformed message")
```

ErrMalformedMessage is matched by `errors.Is` on the error an Inbox's `OnMalformed` receives.

## Compression

### `Options.WebSocketCompression`

```go
WebSocketCompression *WebSocketCompression
```

WebSocketCompression is the field of [`Options`](./app.md#options) that offers permessage-deflate (RFC 7692) to every client that asks for it, which browsers do, so that the JSON frames of a chatty protocol (presence, collaborative operations, streamed text) go compressed. Nil is off. It negotiates the one mode that keeps no memory for a socket, `server_no_context_takeover` and `client_no_context_takeover`: every message is compressed and inflated on its own, with a pooled state held only while it runs, so an idle socket costs what it cost before. When the client offers `server_max_window_bits=15`, the 101 `Sec-WebSocket-Extensions` response echoes `server_max_window_bits=15`. A message published to a key is compressed once for all its sockets. A message under `MinSize`, one that compressing does not make smaller, and every control frame are sent as they are, which the RFC allows. A client that does not offer the extension, or offers it only with a `server_max_window_bits` other than 15, gets plain frames.

What a client sends is held to the same limits as a plain message: the route's [`MaxMessage`](#maxmessage) is counted on the inflated message, so one that inflates past it closes the socket with `CloseMessageTooBig`; inflated buffer growth above 4 KiB is accounted against `Limits.ReassemblyBudget`, and exceeding the budget closes the socket with `CloseTryAgainLater` (1013); data that is not valid deflate and a text message that is not valid UTF-8 close it with `CloseInvalidData`; RSV1 on a continuation or a control frame, and RSV2 or RSV3, close it with 1002. It panics at `New`, naming the line, for a negative `MinSize`. Measured cost and what it does not cover: [ADR 0040](../adr/0040-no-permessage-deflate-for-now.md).

### `WebSocketCompression`

```go
type WebSocketCompression struct {
	MinSize int
}
```

WebSocketCompression is what `Options.WebSocketCompression` points to. `MinSize` is the smallest message payload, in bytes, that is compressed: a smaller message is sent as it is, because compressing a few dozen bytes costs more CPU than it saves. Zero is [`DefaultWebSocketCompressionMinSize`](#defaultwebsocketcompressionminsize); a negative value is refused.

### `DefaultWebSocketCompressionMinSize`

```go
const DefaultWebSocketCompressionMinSize = 256
```

DefaultWebSocketCompressionMinSize is the `MinSize` of a `WebSocketCompression` that leaves it zero.

## Limits and origins

### `MaxMessage`

```go
func MaxMessage(n int) RouteOption
```

MaxMessage sets the most bytes of one message, reassembled, this WebSocket route accepts; over it the socket is closed with `CloseMessageTooBig`. It must be positive and not above the app's `Limits.ReassemblyBudget`. The default is `Limits.MaxMessage`, 64 KiB. It is [refused](./app.md#routerdefaults) on a route that is not a WebSocket.

### `AllowOrigins`

```go
func AllowOrigins(origins ...string) RouteOption
```

AllowOrigins lets the listed origins open a WebSocket on this route besides the request's own host. A browser attaches cookies to a WebSocket handshake from any site and CORS does not apply to WebSockets, so every WebSocket route checks `Origin` before its Providers run, and a refused one is a 403 problem+json. By default the Origin's authority must equal the request's `Host`, or the `X-Forwarded-Host` a trusted proxy wrote when [`TrustedProxies.ForwardedHost`](./app.md#trustedproxies) is set (what [`Request.PublicHost`](./middleware.md#requestpublichost) reads), compared without case, dropping a port only when it is the default of the Origin's own scheme; the Origin's scheme must also equal the connection's when the app knows it (`https` over its own TLS, or the rightmost `X-Forwarded-Proto` a trusted proxy wrote), and is not compared when it knows neither, because behind a TLS-terminating proxy the engine sees plain HTTP and the scheme is never guessed. Each origin listed is a full origin, `scheme://host[:port]`, compared exactly after lower-casing, so a host with a trailing dot is another origin. A nearer scope's list replaces an enclosing one's. On a route that is not a WebSocket it is [refused](./app.md#routerdefaults); [`middleware.CORS`](./middleware.md#middlewarecors) is what lets another site call an HTTP route.

Refused at Registration (after the label `WebSocket /x:`):

| Mistake | Message |
|---|---|
| `"*"` | `AllowOrigins("*") is refused: an Origin check that lets every site in is AllowAnyOrigin(), which says so in the code; use it if that is what you mean` |
| `"null"` | `AllowOrigins("null") is refused: a sandboxed iframe or a file:// page sends Origin: null, so every such page would pass; list the sites that may connect` |
| no scheme | `AllowOrigins("app.example.com") has no scheme: an origin is scheme://host[:port], such as https://app.example.com` |
| a path, trailing slash, userinfo or space | `AllowOrigins("https://a.io/chat") has a path, a trailing slash, a userinfo or a space: an origin is scheme://host[:port] and nothing after it` |
| the default port of its scheme | `AllowOrigins("https://app.example.com:443") is not a full origin: drop :443, which a browser leaves out of the Origin` |
| a wildcard | `AllowOrigins("https://*.example.com") has a wildcard, which is not supported: list each origin in full` |
| no origin | `AllowOrigins is given no origin: list the sites that may connect, or use AllowAnyOrigin() to say any may` |
| `AllowAnyOrigin` in the same scope | `AllowAnyOrigin() and AllowOrigins are both given in this scope: AllowAnyOrigin lets every site in, so the list would mean nothing; keep one` |

Decision: [ADR 0046](../adr/0046-websocket-origins-and-inbound-limits.md).

### `AllowAnyOrigin`

```go
func AllowAnyOrigin() RouteOption
```

AllowAnyOrigin lets a page on any site open a WebSocket on this route. It is its own name, not `AllowOrigins("*")`, so the choice shows in review and in a search: a browser attaches cookies to a WebSocket handshake from any site, so a route that authenticates by cookie is then open to cross-site hijacking. Given with `AllowOrigins` in one scope it is refused (above). On a route that is not a WebSocket it is [refused](./app.md#routerdefaults) too.

### `Options.Origins`

```go
Origins   []string
AnyOrigin bool
```

Origins is the field of [`Options`](./app.md#options) that lists the origins of the app's own pages: `AllowOrigins` for every WebSocket route of the app, and the origins of a `CSRF` given none ([security](./security.md#middlewarecsrfoptions)), so a page that holds forms and sockets is named once. A route's own `AllowOrigins` replaces it for that route and must be within it: a list outside the app's is refused at Registration (`WebSocket /x: AllowOrigins("https://other.example") is not in the app's list (Options.Origins at app.go:12): add it there, or give the app no list and list origins per route`). A bad entry panics in `New`, naming the field (`Options.Origins: "b.example" has no scheme: ...`, `Options.Origins: "ftp://files.example" is not a full origin: it must start with http:// or https://`), and so does an empty non-nil list (`Options.Origins is empty: list the sites that may connect, set AnyOrigin to say any may, or leave it nil for the route's own host only`). It does not set CORS's origins, which name a different trust. Both fields zero accept the route's own host only.

`AnyOrigin` is `AllowAnyOrigin` for every WebSocket route of the app. Beside a `Origins` list it panics in `New`: the list would mean nothing, because every site is let in; keep one.

### `Options.WebSocketCloseSpread`

```go
WebSocketCloseSpread time.Duration
```

WebSocketCloseSpread is the field of [`Options`](./app.md#options) that sets the longest window over which the drain spreads the Close [`CloseGoingAway`](#closegoingaway) (1001) it sends every open WebSocket, so the clients do not all reconnect to the next instance in the same moment. The window is 1 ms for each open socket, at most `WebSocketCloseSpread`, and at most half of what is left of `Options.ShutdownGrace`, whichever is shortest; each socket is told after a random share of it. Zero is 3 seconds. It is a ceiling and not a delay: fewer sockets still get 1 ms each. The drain logs `bites: shutdown: WebSocket Close 1001 spread` with `sockets`, `window` and `asked`, as a warning that says `cut short by half of what is left of the grace` when it was shortened. It has no effect on an app with no WebSocket route, and is not `ShutdownDelay`. The start-up log lists `websocket shutdown close spread, at most` as `default` or `custom`. It panics in `New` for a negative value (`Options.WebSocketCloseSpread: the window is -1s, which is not a window: give a positive duration such as 10*time.Second, or zero for the default of 3s`).

Guide: [deploying](../guide/deploying.md#spreading-the-websocket-closes-of-a-rolling-deploy). Decision: [ADR 0029](../adr/0029-shutdown-drains-and-then-closes.md).
