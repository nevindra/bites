# natsbroker

**The module that carries a Topics family and a SocketOwners between the instances of an application over core NATS, with delivery at most once, a gap signal, a payload limit that is an error and a name that is its subject.**

**Guide:** [WebSockets across several instances](../guide/websockets.md#across-several-instances) · **Design:** [WebSockets](../design/websocket.md)

`github.com/nevindra/bites/modules/natsbroker` is a module of its own ([ADR 0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md)), so the core carries none of it. It depends on `github.com/nats-io/nats.go` at v1.53.1. Its names are not checked by the documentation tests, which read the root, `bitetest`, `stdhttp` and `migrate`; its own tests are run with `cd modules/natsbroker && go test ./...`, and the tests that need a server run when `BITES_NATS_URL` names one (for example `nats://127.0.0.1:54222` for a throwaway `docker run -p 54222:4222 nats:2`) and are skipped, with a message naming it, otherwise. The decision is [ADR 0094](../adr/0094-a-nats-broker-is-a-module-with-at-most-once-delivery-and-a-name-is-its-subject.md).

**Delivery is at most once.** A message reaches each instance that is subscribed and connected when the server routes it, once, and no one else: NATS core keeps nothing for an instance that is down and drops messages for one that reads too slowly. The Broker tells the Topics and SocketOwners when it knows it lost some, through their `gap` (a family's `GapNotice`, a SocketOwners' `OnGap`): when the connection dropped and came back, and when NATS dropped messages because the deliveries ran behind (once for a backlog, not once for a message). The application keeps a place to read what was missed (a history route), as it does with [`pg/notify`](./pgnotify.md). A `Publish` that returns nil says the server has the message, not that an instance heard it.

**A name is its subject under a prefix.** A key `7` of a family whose prefix is `room.` is the name `room.7`, which under the default `Prefix` is the subject `bites.room.7`, unchanged, so `nats sub "bites.>"` shows the traffic. One subscription to `Prefix.>` carries every name of an instance, and a name nothing listens to is dropped on arrival, so a key that starts listening hears the next message with no round trip to wait for.

```go
broker := natsbroker.New(natsbroker.Options{URL: cfg.NatsURL, Prefix: "myapp"}) // URL is a bites.Secret
rooms := realtime.NewTopics[Frame]("room.", broker, realtime.TopicsOptions[Frame]{})
app.Manage(broker) // runs the broker before the app listens, feeds /readyz with its Ready, closes it after the drain
```

A Broker is a [Component](./app.md#appmanage): `Run`, `Ready` and `Close` are found by `app.Manage`, so there is no `go broker.Run(ctx)` and no readiness callback to write ([ADR 0094](../adr/0094-a-nats-broker-is-a-module-with-at-most-once-delivery-and-a-name-is-its-subject.md)). It has no `Listening` and no `OnState`: `Ready` is the one word for "the connection is live and the subscription is made", which `/readyz` and a Topics both read.

### `natsbroker.New`

```go
func New(o Options) *Broker
```

New returns a Broker and connects nothing until `Run`. It panics, `natsbroker.New: <reason>` and `registered at file.go:N` on the next line, when `URL` is empty, or an entry of it has no scheme or one other than `nats`, `tls`, `ws` and `wss`, or has no host (the message names the entry by its place and never repeats the URL, which can hold a user, a password or a token); when `Prefix` is over 64 bytes, has a wildcard (`*`, `>`), a space or control character, an empty part, a leading `$`, or is `_INBOX` or begins with `_INBOX.`; when a duration is negative; or when `MaxBackoff` is below `MinBackoff`.

### `natsbroker.Options`

```go
type Options struct {
	URL            bites.Secret
	Prefix         string
	ConnectOptions []nats.Option
	Log            *slog.Logger
	MinBackoff     time.Duration
	MaxBackoff     time.Duration
	PublishTimeout time.Duration
	KeepAlive      time.Duration
}
```

`URL` is the NATS server, such as `nats://127.0.0.1:4222`, or several servers of a cluster separated by commas; user and password or a token in the URL are read by the client, so it is a [`bites.Secret`](./security.md#secret), which never prints: read it with `config.Load` into a `bites.Secret` field, or wrap a string with `bites.NewSecret`. It is required. `Prefix` is put before every name to make the subject, `Prefix + "." + name`: instances that share names use the same one, applications that share a server use different ones, so a subject permission `bites.>` fits one application. Empty means `bites`. `ConnectOptions` are `nats.Option`s applied before the Broker's own, for what the Broker does not decide: TLS (`nats.RootCAs`, `nats.ClientCert`), credentials (`nats.UserCredentials`, `nats.Nkey`, `nats.UserInfo`, `nats.Token`) and `nats.Name`. The Broker sets reconnection (forever, with `MinBackoff` and `MaxBackoff`), publish buffering (off), echo (on, so it hears its own publishes), the ping interval, the write timeout (`PublishTimeout`) and every handler after yours, so an option of yours for those is replaced. `Log` is `slog.Default()` when nil. The reconnect pause starts at `MinBackoff` (100 ms), doubles on each failed attempt up to `MaxBackoff` (10 s), has 20% jitter and starts over only once a connection has held for `MaxBackoff`. `PublishTimeout` (5 s) bounds one Publish: handing the message to the client and the round trip that confirms the server has it. It also bounds one write to the server: a write that does not finish in it, to a server that stopped reading, drops the connection, which is made again with its gap. `KeepAlive` (30 s) is how often an idle connection is pinged, so one dropped without a reset is found in at most three periods.

### `natsbroker.Broker`

```go
type Broker struct { /* unexported */ }
```

Broker implements [`realtime.Broker`](./realtime.md#realtimebroker). Make one with `New`; the zero value is not usable. It is safe for concurrent use.

### `natsbroker.Broker.ComponentName`

```go
func (b *Broker) ComponentName() string
```

ComponentName is `"natsbroker"`, what the log and the errors of the app call it by; it makes the value a [`Component`](./app.md#component).

### `natsbroker.Broker.Run`

```go
func (b *Broker) Run(ctx context.Context) error
```

Run connects to NATS and keeps the connection until `ctx` is done or `Close` is called, and then returns nil. A server that cannot be reached, at the start or later, is retried forever; each failure is logged at Warn with the error, the attempt and `retry_in`, each connection at Info. `Run` does not wait for the first connection: `Ready` is false until it is live, and `app.Manage` answers `/readyz` 503 meanwhile. When the connection is live again after it dropped, the subscriptions that were live, and those made while it was down or before the first connection, are told through their `gap` once, after every message that had arrived on the old connection and before any message of the new one. A refused subscription (below) does not end `Run`. `Run` returns an error when called twice, when `ConnectOptions` are invalid, and when the client gives up for good; `ErrClosed` when called after `Close`, without connecting. When it returns, the Broker is closed: every subscription's `Fail` is called and `Publish` returns `ErrClosed`. `app.Manage` runs it; an application does not ([ADR 0081](../adr/0081-a-topic-reaches-other-instances-through-a-broker-and-postgres-is-a-module.md)).

A server can refuse the one subscription, to `Prefix.>`: the account has no permission for it, or is at its limit of subscriptions. The Broker then hears nothing, so:

- `Ready` is false.
- Every subscription's `Fail` is called, and a later `Subscribe` fails at once, with an error that wraps [`realtime.ErrBrokerDown`](./realtime.md#realtimeerrbrokerdown) and the server's text.
- The Broker connects again after the pause above, logged at Error with `retry_in`. `Publish` returns `ErrNotConnected` while it connects.
- Once the server accepts the subscription, `Ready` is true and new subscriptions are delivered.

A permission violation of a `Publish` ends nothing: it is logged at Warn and is the error of that [`Publish`](#natsbrokerbrokerpublish).

### `natsbroker.Broker.Close`

```go
func (b *Broker) Close() error
```

Close stops `Run`, waits for it to return and closes the connection, and ends every subscription (each one's `Fail` is called with `ErrClosed`). `Publish` returns `ErrClosed` afterwards and `Subscribe` ends its subscription with `Fail`. It returns once no goroutine of the Broker's is left. Safe to call more than once; it returns nil. A `Deliver`, a `Gap` or a `Fail` must not call it, since it waits for them.

### `natsbroker.Broker.Ready`

```go
func (b *Broker) Ready() bool
```

Ready reports whether the connection to a NATS server is live and the subscription to the prefix is made: false before `Run` has connected, while the client reconnects and while the server refuses the subscription. It makes the Broker a `bites.Readier`, so `app.Manage` fails `/readyz` with a 503 while this instance cannot hear, and a Topics asks it to tell [`ErrBrokerDown`](./realtime.md#realtimeerrbrokerdown) from another failure of a `Publish`. It reads a flag and does no I/O.

### `natsbroker.Broker.Publish`

```go
func (b *Broker) Publish(ctx context.Context, name string, payload []byte) error
```

Publish sends `payload` to every instance subscribed to `name`, this one included, and returns once the server has confirmed it holds the message, within `PublishTimeout`. Publishes that are waiting at the same time share one confirmation round trip: a message is confirmed only by a round trip begun after it was written, so a nil return always means the server has it. Every call returns by `ctx`'s end or `PublishTimeout`, also against a server that stopped reading, and the others waiting on the same round trip are not affected. An error that says the message `was not sent` means nothing of it left the process; one that says it `may or may not have been routed` means it did. `payload` is not read after `Publish` returns. Delivery is at most once. A payload over the server's `max_payload` (1 MiB unless the server is set otherwise) is a [`*realtime.PayloadError`](./realtime.md#realtimepayloaderror) whose `Limit` is that number, found with `errors.As`, and nothing is sent; NATS counts the payload only, so nothing is taken off for the name. With no live connection (before `Run` has connected, or while it reconnects) it returns an error that `errors.Is` finds as `ErrNotConnected`, says the state of the client and that the message was not sent and is not kept, and sends nothing: a message is never queued to be sent after the gap. A `ctx` that is already done sends nothing and returns its error. After `Close`, or once `Run` has returned, it returns `ErrClosed`. A name `Accepts` refuses is an error.

**A subject the account may not publish to** is an error too: `natsbroker: publish "room.7": the server refused the message, which reached no one: give the account permission to publish to "bites.room.7": ...`. It wraps `nats.ErrPermissionViolation` and not `ErrBrokerDown`, since the server is up. If another error of the connection (a slow consumer) arrives between the refusal and the confirmation, that call can still return nil; the refusal is logged and the next `Publish` of the subject reports it.

Messages of one publisher to one name arrive in the order of its Publish calls; on one server every instance hears one order for a name, and in a cluster only a publisher's own order is held. A Topic calls this; an application calls `Topic.Publish`.

### `natsbroker.Broker.Subscribe`

```go
func (b *Broker) Subscribe(name string, s realtime.Subscriber) (stop func())
```

Subscribe registers `s` for `name`. Nothing is sent to NATS: the one subscription to every name of the prefix is made with the connection, so a subscription made while the connection is up hears the next message published to the name. Deliveries run one at a time on a goroutine of the NATS client, in the order the server sent them; each payload is the subscriber's to keep. `s.Gap` is called once when the connection came back after a drop, after the last message that had arrived before it dropped, and for a subscription made while it was down; a loss with no message since the one before is the same gap. It is also called for every subscription when NATS dropped messages because the deliveries ran behind (65536 messages or 64 MiB pending): once, when the messages queued at the first drop have been delivered, and no sooner than a second after the last such call. Drops after it are told by the next one. A Warn at the first drop and an Info line at the call count the dropped messages. `s.Gap` must not block. `s.Fail` is called with `ErrClosed` (which wraps `realtime.ErrBrokerClosed`) when the Broker is closed under the subscription, when the NATS client closes the connection for good (the error then also wraps the client's last error), when `Subscribe` is called on a closed Broker, and when the server refuses the subscription (see [`Run`](#natsbrokerbrokerrun)); a lost connection is never a failure, since the client reconnects until `Close`. A name `Accepts` refuses delivers nothing, is logged at Error and ends the subscription with `Fail`. A Topic calls this; an application does not.

### `natsbroker.Broker.ReservePrefix`

```go
func (b *Broker) ReservePrefix(prefix string) error
```

ReservePrefix is the Broker's [`realtime.PrefixRegistry`](./realtime.md#realtimeprefixregistry): `realtime.NewTopics` calls it and panics with its error, when `prefix` begins the prefix of another Topics made on this Broker or is begun by one. It cannot see the families of another process on the same `Options.Prefix`. An application does not call it.

### `natsbroker.Broker.Accepts`

```go
func (b *Broker) Accepts(name string) error
```

Accepts reports whether `name` can be carried: not empty, at most 255 bytes, valid UTF-8, with no space or control character, no `*` or `>` (NATS wildcards) and no empty part (a leading, trailing or doubled dot). A name is never escaped or changed: `realtime.NewTopics` and `realtime.NewSocketOwners` call `Accepts` for their prefix or name, and a [`realtime.Topics`](./realtime.md#realtimetopics) family returns the error from `Subscribe` and `Publish` for a key from data, whose text says what to change (remove the character, or encode the key with hex or `base64.RawURLEncoding` before it is put in a name).

### `natsbroker.ErrClosed`

```go
var ErrClosed = fmt.Errorf("natsbroker: the Broker is closed: %w", realtime.ErrBrokerClosed)
```

ErrClosed is what `Publish` returns after `Close` or after `Run` ended, what `Run` returns when called after `Close`, and what the `Fail` of a subscription receives when the Broker ends under it. It wraps [`realtime.ErrBrokerClosed`](./realtime.md#realtimeerrbrokerclosed), so `errors.Is` finds either.

### `natsbroker.ErrNotConnected`

```go
var ErrNotConnected = fmt.Errorf("natsbroker: not connected to a NATS server: %w", realtime.ErrBrokerDown)
```

ErrNotConnected is what `Publish` wraps while there is no live connection to a server: nothing was sent and nothing is kept to send later. Find it with `errors.Is`. It wraps [`realtime.ErrBrokerDown`](./realtime.md#realtimeerrbrokerdown), so a handler that returns it answers 503, and so does any other `Publish` failure that is not the caller's own context ending (the client refused the message, the server did not confirm it).
