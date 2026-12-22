# redis/broker

**The module that carries a Topics family and a SocketOwners between the instances of an application over Redis or Valkey publish and subscribe, with delivery at most once, a gap signal, a payload limit that is an error and a name that is its channel.**

**Guide:** [WebSockets across several instances](../guide/websockets.md#across-several-instances) · **Design:** [WebSockets](../design/websocket.md)

`github.com/nevindra/bites/modules/redis/broker` is a package of the `modules/redis` module ([ADR 0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md)), so the core carries none of it. It depends on `github.com/redis/go-redis/v9` at v9.23.0 and takes the application's client, as the other Redis modules do ([ADR 0093](../adr/0093-redis-and-valkey-stores-are-two-modules-and-every-change-is-one-lua-script.md)). Its names are not checked by the documentation tests, which read the root, `bitetest`, `stdhttp` and `migrate`; its own tests are run with `cd modules/redis/broker && go test ./...`, and the tests that need a server run when `BITES_REDIS_URL` names one (for example `redis://127.0.0.1:56379/0` for a throwaway `docker run -p 56379:6379 redis:7`) and are skipped, with a message naming it, otherwise. The decision is [ADR 0117](../adr/0117-a-redis-broker-is-a-module-over-publish-and-subscribe-with-one-pattern-subscription-an-instance.md).

**Delivery is at most once.** A message reaches each instance whose subscription is live when Redis runs the `PUBLISH`, once, and no one else: Redis keeps nothing for an instance that is disconnected, and closes the connection of a subscriber that reads too slowly (`client-output-buffer-limit pubsub`, 32 MiB by default). The Broker tells the Topics and SocketOwners when it lost the connection, through their `gap` (a family's `GapNotice`, a SocketOwners' `OnGap`), once its subscription is confirmed again. The application keeps a place to read what was missed (a history route), as it does with [`pg/notify`](./pgnotify.md) and [`natsbroker`](./natsbroker.md). One exception is the client's: go-redis sends a `PUBLISH` again when the connection dropped before its reply (`MaxRetries`, 3 by default), so an instance may hear that message twice; on one server give the client `MaxRetries: -1` to rule it out. A `*redis.ClusterClient` sends it again whatever that says.

**A name is its channel under a prefix.** A key `7` of a family whose prefix is `room.` is the name `room.7`, which under the default `Prefix` is the channel `bites:room.7`, unchanged, so `redis-cli PSUBSCRIBE 'bites:*'` shows the traffic and `redis-cli PUBLISH bites:room.7 '"hi"'` reaches the Sockets of the key. One pattern subscription to `Prefix:*`, on a connection of its own, carries every name of an instance, and a name nothing listens to is dropped on arrival, so a key that starts listening hears the next message with no round trip to wait for.

```go
client := redis.NewClient(&redis.Options{Addr: "localhost:6379", ContextTimeoutEnabled: true}) // the application's, also used by its cache or sessions
events := broker.NewWith(client, broker.Options{Prefix: "myapp"})
rooms := realtime.NewTopics[Frame]("room.", events, realtime.TopicsOptions[Frame]{})
app.Manage(events) // runs the events before the app listens, feeds /readyz with its Ready, closes it after the drain
```

A Broker is a [Component](./app.md#appmanage): `Run`, `Ready` and `Close` are found by `app.Manage`, so there is no `go broker.Run(ctx)` and no readiness callback to write. The client is the application's: the Broker never closes it, and the application closes it after the app has stopped.

**Which client.** A `*redis.Client` for one server or a Sentinel group (`redis.NewFailoverClient`), or a `*redis.ClusterClient`, where a `PUBLISH` reaches every node, so the pattern subscription on whichever node go-redis picks hears every channel. A `*redis.Ring` is refused, since it would publish and subscribe on different servers. Sharded pub/sub (`SPUBLISH`) is not used: it has no pattern subscription. A cluster and Sentinel follow from the commands' documented behaviour and were not run by the tests, which use one server.

### `redis/broker.New`

```go
func New(client redis.UniversalClient) *Broker
```

New returns a Broker over `client` with the default `Options` and connects nothing until `Run`. It panics, `redis/broker.New: <reason>` and `registered at file.go:N` on the next line, when `client` is nil (or a nil pointer in the interface) or a `*redis.Ring`.

### `redis/broker.NewWith`

```go
func NewWith(client redis.UniversalClient, o Options) *Broker
```

NewWith is `New` with the settings of `o`. Besides `New`'s, it panics, `redis/broker.NewWith: <reason>` and the line, when `Prefix` is over 64 bytes, is not valid UTF-8, or has a space or control character, a `:` or one of `*?[]\`; when `MaxPayload` is negative or over 512 MiB; when a duration is negative; or when `MaxBackoff` is below `MinBackoff`.

### `redis/broker.Options`

```go
type Options struct {
	Prefix         string
	MaxPayload     int
	Log            *slog.Logger
	MinBackoff     time.Duration
	MaxBackoff     time.Duration
	PublishTimeout time.Duration
	KeepAlive      time.Duration
}
```

`Prefix` is put before every name to make the channel, `Prefix + ":" + name`: instances that share names use the same one, applications that share a server use different ones. Empty means `bites`. It has no `:`, so the channels of two prefixes never meet, and none of `*?[]\`, which the pattern subscription would read as a glob. `MaxPayload` is the largest payload a `Publish` carries, `DefaultMaxPayload` (1 MiB) when zero and at most 512 MiB; keep it well under the subscribers' `client-output-buffer-limit pubsub` (32 MiB hard, 8 MiB for 60 s, by default), since a message over it makes Redis close every subscriber at once. `Log` is `slog.Default()` when nil. The pause before the subscription connection is made again starts at `MinBackoff` (100 ms), doubles on each failed attempt up to `MaxBackoff` (10 s), has 20% jitter and starts over only once a connection has been subscribed for `MaxBackoff`. `PublishTimeout` (5 s) bounds one `Publish`, on a client with `ContextTimeoutEnabled` off too: there the `PUBLISH` is left behind on a goroutine of its own, and may still be delivered until the client's own timeouts end it. `KeepAlive` (30 s) is the period of the watchdog of the subscription connection: after a period in which nothing was read it sends a `PING`, and after another with still nothing it takes the connection as lost, so one dropped without a reset is found in at most three periods; the read itself has no deadline, so a message that arrives slowly is never cut. It also bounds the wait for Redis to confirm the subscription.

### `redis/broker.DefaultMaxPayload`

```go
const DefaultMaxPayload = 1 << 20
```

DefaultMaxPayload is the largest payload a `Publish` carries when `Options.MaxPayload` is zero: 1 MiB, the default limit of a NATS server and of [`TopicsOptions.MaxPayload`](./realtime.md#realtimetopicsoptions).

### `redis/broker.Broker`

```go
type Broker struct { /* unexported */ }
```

Broker implements [`realtime.Broker`](./realtime.md#realtimebroker). Make one with `New` or `NewWith`; the zero value is not usable. It is safe for concurrent use.

### `redis/broker.Broker.ComponentName`

```go
func (b *Broker) ComponentName() string
```

ComponentName is `"redisbroker/<prefix>"` (`redisbroker/bites` by default), what the log and the errors of the app call it by; it makes the value a [`Component`](./app.md#component).

### `redis/broker.Broker.Run`

```go
func (b *Broker) Run(ctx context.Context) error
```

Run holds the pattern subscription `PSUBSCRIBE Prefix:*` on a connection of its own until `ctx` is done or `Close` is called, and then returns nil. A connection that cannot be made, that drops, or that does not answer the watchdog's `PING` (see `KeepAlive`) is made again after the pause of `MinBackoff` and `MaxBackoff`; each failure is logged at Warn with the error and `retry_in`, each confirmed subscription at Info. `Run` does not wait for the first one: `Ready` is false until Redis has confirmed it, and `app.Manage` answers `/readyz` 503 meanwhile. When the subscription is confirmed again after it dropped, the subscriptions that were live, and those made while it was down or before the first confirmation, are told through their `gap` once, before any message of the new connection. `Run` returns an error when called twice and when the application closed the client (`redis.ErrClosed`, which no retry mends: close the client after the app has stopped); `ErrClosed` when called after `Close`, without connecting. When it returns, the Broker is closed and every subscription's `Fail` is called with `ErrClosed`. `app.Manage` runs it; an application does not.

Redis can refuse the pattern subscription, with `NOPERM`, `NOAUTH` or `WRONGPASS`: an ACL that does not give the user the channel pattern (`+psubscribe &bites:*` under the default `Prefix`). The Broker then hears nothing, so:

- `Ready` is false.
- Every subscription's `Fail` is called, and a later `Subscribe` fails at once, with an error that wraps [`realtime.ErrBrokerDown`](./realtime.md#realtimeerrbrokerdown), names the pattern and holds the server's text.
- `Run` asks again after the pause above, logged at Error with `retry_in`.
- Once Redis confirms the subscription, `Ready` is true and new subscriptions are delivered.

### `redis/broker.Broker.Close`

```go
func (b *Broker) Close() error
```

Close stops `Run`, waits for it to return, which closes the subscription connection at once even while it waits on an idle connection, and ends every subscription (each one's `Fail` is called with `ErrClosed`). `Publish` returns `ErrClosed` afterwards and `Subscribe` ends its subscription with `Fail`. The client stays open. Safe to call more than once; it returns nil. A `Deliver`, a `Gap` or a `Fail` must not call it, since it waits for them.

### `redis/broker.Broker.Ready`

```go
func (b *Broker) Ready() bool
```

Ready reports whether Redis has confirmed the pattern subscription on a live connection: false before `Run` has subscribed and while it makes the connection again. It makes the Broker a `bites.Readier`, so `app.Manage` fails `/readyz` with a 503 while this instance cannot hear, and a Topics asks it to tell [`ErrBrokerDown`](./realtime.md#realtimeerrbrokerdown) from another failure of a `Publish`. It reads a flag and does no I/O.

### `redis/broker.Broker.Publish`

```go
func (b *Broker) Publish(ctx context.Context, name string, payload []byte) error
```

Publish sends `payload` to every instance subscribed to `name`, this one included, with one `PUBLISH` on the application's client, and returns once Redis has run it, within `PublishTimeout`. A `Publish` that reaches it is an `ErrBrokerDown`, and the message may or may not have been delivered. Set `ContextTimeoutEnabled: true` on the client: without it go-redis leaves a context's deadline out of its reads and writes, `New` logs that at Warn, and `Publish` bounds itself with a goroutine, at 4 more allocations. Delivery is at most once (and twice when the client retries a `PUBLISH` whose reply was lost, unless it is a client of one server with `MaxRetries: -1`). A payload over `MaxPayload` is a [`*realtime.PayloadError`](./realtime.md#realtimepayloaderror) whose `Limit` is `MaxPayload`, found with `errors.As`, and nothing is sent; Redis counts the payload only, so nothing is taken off for the name. It does not wait for `Run` and does not refuse while the subscription is down: the client publishes on its own pool, so the other instances hear it. A failure to reach Redis, or an answer that the server cannot take writes now (`LOADING`, `READONLY`, `MASTERDOWN`, `TRYAGAIN`, `CLUSTERDOWN`), wraps [`realtime.ErrBrokerDown`](./realtime.md#realtimeerrbrokerdown) and answers 503; another answer of the server (`NOPERM`) is an error of its own, and a caller whose context ended gets that context's error. After `Close`, or once `Run` has returned, it returns `ErrClosed` whatever the payload. A name `Accepts` refuses is an error. Messages of one publisher that waits for each `Publish` arrive in its order; on one server every instance hears one order for a name, and on a cluster only a publisher's own order is held. A Topic calls this; an application calls `Topics.Publish`.

### `redis/broker.Broker.Subscribe`

```go
func (b *Broker) Subscribe(name string, s realtime.Subscriber) (stop func())
```

Subscribe registers `s` for `name`. Nothing is sent to Redis: the one pattern subscription is made by `Run`, so a subscription made while it is up hears the next message published to the name. Deliveries run one at a time on `Run`'s goroutine, in the order Redis sent them, and each payload is the subscriber's to keep; a `Deliver` that blocks holds every name of the instance, and past the server's output buffer Redis closes the connection, which is a gap. `s.Gap` is called once when the subscription is confirmed again after the connection was lost, and for a subscription made while it was down; it must not block. `s.Fail` is called with `ErrClosed` (which wraps `realtime.ErrBrokerClosed`) when the Broker is closed or `Run` ends under the subscription, and when `Subscribe` is called on a closed Broker. While Redis refuses the pattern subscription (see [`Run`](#redisbrokerbrokerrun)) it is called with an error that wraps `realtime.ErrBrokerDown`. A lost connection is never a failure, since `Run` makes it again until `Close`. A name `Accepts` refuses delivers nothing, is logged at Error and ends the subscription with `Fail`. A Topic calls this; an application does not.

### `redis/broker.Broker.ReservePrefix`

```go
func (b *Broker) ReservePrefix(prefix string) error
```

ReservePrefix is the Broker's [`realtime.PrefixRegistry`](./realtime.md#realtimeprefixregistry): `realtime.NewTopics` calls it and panics with its error, when `prefix` begins the prefix of another Topics made on this Broker or is begun by one. It cannot see the families of another process on the same `Options.Prefix`. An application does not call it.

### `redis/broker.Broker.Accepts`

```go
func (b *Broker) Accepts(name string) error
```

Accepts reports whether `name` can be carried: not empty, at most 255 bytes, valid UTF-8 and with no control character (a newline, a NUL). A Redis channel carries any bytes and `PUBLISH` reads no wildcard, so a `*`, a space or an empty part between dots are carried, though [`natsbroker`](./natsbroker.md#natsbrokerbrokeraccepts) refuses them; the rule is never stricter than `pg/notify`'s, so a name that works on Postgres works here. A name is never escaped or changed: a [`realtime.Topics`](./realtime.md#realtimetopics) family returns the error from `Subscribe` and `Publish` for a key from data, and `realtime.NewSocketOwners` panics with it at Registration for its name.

### `redis/broker.ErrClosed`

```go
var ErrClosed = fmt.Errorf("redisbroker: the Broker is closed: %w", realtime.ErrBrokerClosed)
```

ErrClosed is what `Publish` returns after `Close` or after `Run` ended, what `Run` returns when called after `Close`, and what the `Fail` of a subscription receives when the Broker ends under it. It wraps [`realtime.ErrBrokerClosed`](./realtime.md#realtimeerrbrokerclosed), so `errors.Is` finds either.
