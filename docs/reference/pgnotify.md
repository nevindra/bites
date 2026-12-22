# pg/notify

**The module that carries a Topics family and a SocketOwners between the instances of an application over Postgres `LISTEN` and `NOTIFY`, with one listening connection that reconnects, a payload limit that is an error and a gap signal.**

**Guide:** [WebSockets across several instances](../guide/websockets.md#across-several-instances) · **Design:** [WebSockets](../design/websocket.md)

`github.com/nevindra/bites/modules/pg/notify` is a package of the `modules/pg` module ([ADR 0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md)), so the core carries none of it. It depends on `github.com/jackc/pgx/v5` at v5.10.0. Its names are not checked by the documentation tests, which read the root, `bitetest`, `stdhttp` and `migrate`; its own tests are run with `cd modules/pg/notify && go test ./...`, and the tests that need a database run when `BITES_PG_URL` names one and are skipped, with a message naming it, otherwise. The decision is [ADR 0081](../adr/0081-a-topic-reaches-other-instances-through-a-broker-and-postgres-is-a-module.md).

One connection of each instance does `LISTEN` on one Postgres channel and carries every topic; the notification is the topic name, a newline and the payload. Publishing uses a pool and `SELECT pg_notify($1, $2)`.

```go
broker := notify.New(notify.Options{URL: cfg.DatabaseURL, Pool: db}) // db is the app's *pg.Pool; URL is a bites.Secret
rooms := realtime.NewTopics[Frame]("room.", broker, realtime.TopicsOptions[Frame]{})
app.Manage(db, broker) // runs the broker before the app listens, feeds /readyz with its Ready, closes it after the drain
```

A Broker is a [Component](./app.md#appmanage): `Run`, `Ready` and `Close` are found by `app.Manage`, so there is no `go broker.Run(ctx)` and no readiness callback to write ([ADR 0081](../adr/0081-a-topic-reaches-other-instances-through-a-broker-and-postgres-is-a-module.md)). It has no `Listening`: `Ready` is the one word for "the `LISTEN` connection is live", which `/readyz` and a Topics both read.

### `pg/notify.New`

```go
func New(o Options) *Broker
```

New returns a Broker and connects nothing until `Run`. It panics, `pg/notify.New: <reason>` and `registered at file.go:N` on the next line, when `URL` and `Config` are both empty or both given, `URL` is not a Postgres connection string (the message does not repeat the URL, which can hold a password), `Channel` is over 63 bytes, is not valid UTF-8 or holds a NUL, a duration is negative, or `MaxBackoff` is below `MinBackoff`.

### `pg/notify.Options`

```go
type Options struct {
	URL            bites.Secret
	Config         *pgx.ConnConfig
	Channel        string
	Pool           Execer
	Log            *slog.Logger
	MinBackoff     time.Duration
	MaxBackoff     time.Duration
	PublishTimeout time.Duration
	KeepAlive      time.Duration
}
```

`URL` is the Postgres connection string of the `LISTEN` connection, and of the publishing pool when `Pool` is nil, as a [`bites.Secret`](./security.md#secret) so it never prints (read it with `config.Load` into a `bites.Secret` field, or wrap a string with `bites.NewSecret`). `Config` is the same as a `*pgx.ConnConfig`, for a program that already holds one: `Config: db.ConnConfig()` of the application's `pg.Pool` listens on the database the pool reaches, including a field set after parsing (`ConnConfig.Database` on a copied template database), which `ConnString()` would not name. One of the two is required, and giving both is refused, since they could name two databases. The line `pg/notify: listening` names the channel, the database and the host, so a broker listening on the wrong database shows in the log. `Channel` is the Postgres channel every topic is carried on, `bites` when empty: instances that share topics use the same one, applications that share a database use different ones. `Pool` is what Publish sends through: the application's `*pg.Pool`, a `*pgxpool.Pool` or anything with the `Exec` of pgx ([`Execer`](#pgnotifyexecer)); nil makes the Broker open its own pool (no connection until the first Publish) and `Close` closes it, while a pool given is the caller's and stays open. `Log` is `slog.Default()` when nil. The reconnect pause starts at `MinBackoff` (100 ms), doubles on each failed attempt up to `MaxBackoff` (10 s), has 20% jitter and starts over only once a connection has listened for `MaxBackoff`, so one that dies as soon as it listens is retried with a growing pause. `PublishTimeout` (5 s) bounds one Publish. `KeepAlive` (30 s) is how often an idle connection is checked with `SELECT 1`, so one dropped without a reset is found; it is also how long the `LISTEN` itself is given to answer, so a connection that hangs there is given up and made again. The `LISTEN` connection sets `statement_timeout=0` when it connects, so a timeout of the database, the role or the URL does not reach a connection that only waits.

### `pg/notify.Broker`

```go
type Broker struct { /* unexported */ }
```

Broker implements [`realtime.Broker`](./realtime.md#realtimebroker). Make one with `New`; the zero value is not usable. It is safe for concurrent use.

### `pg/notify.Broker.ComponentName`

```go
func (b *Broker) ComponentName() string
```

ComponentName is `"pgnotify"`, what the log and the errors of the app call it by; it makes the value a [`Component`](./app.md#component).

### `pg/notify.Broker.Run`

```go
func (b *Broker) Run(ctx context.Context) error
```

Run keeps the `LISTEN` connection until `ctx` is done or `Close` is called, and then returns nil. A connection that cannot be made or that drops is retried after the pause above; each failure is logged at Warn with `err` and `retry_in`, each success at Info. A connection Postgres refuses (SQLSTATE `28P01`, `28000` or `42501`) is retried too, logged at Error, and ends every subscription: each `Fail` is called with `pg/notify: Postgres refused the LISTEN connection for channel "<channel>", so this instance hears nothing: check the role credentials and permissions: ...`, which wraps [`realtime.ErrBrokerDown`](./realtime.md#realtimeerrbrokerdown), and a later `Subscribe` fails with it until a `LISTEN` succeeds. When the connection is back and listening again, the subscriptions that were live when it dropped, and those made while it was down, are told through their `gap` (a family's `GapNotice`, a SocketOwners' `OnGap`). When it returns, the Broker is closed: every subscription's `Fail` is called with `ErrClosed` and `Publish` returns `ErrClosed`. It returns an error when called twice, and `ErrClosed` when called after `Close`, without connecting. It is the Broker's `Run` facet: `app.Manage` runs it on its own goroutine for the life of the app, so an application does not call it ([ADR 0081](../adr/0081-a-topic-reaches-other-instances-through-a-broker-and-postgres-is-a-module.md)).

### `pg/notify.Broker.Close`

```go
func (b *Broker) Close() error
```

Close stops `Run`, waits for it to return, ends every subscription (each one's `Fail` is called with `ErrClosed`), and closes the pool if the Broker opened it. Publish returns `ErrClosed` afterwards. `app.Manage` calls it after the drain, and in reverse order, so a Broker managed after the pool is closed before it. Safe to call more than once; it returns nil. A `Deliver`, a `Gap` or a `Fail` must not call it, since it waits for them.

### `pg/notify.Broker.ReservePrefix`

```go
func (b *Broker) ReservePrefix(prefix string) error
```

ReservePrefix is [`realtime.PrefixRegistry`](./realtime.md#realtimeprefixregistry): it keeps the prefix of a Topics made on this broker for as long as the broker lives, and refuses one that begins another's or is begun by it, since a key of one family would be a name of the other. `NewTopics` calls it and panics with the error. The families of another process on the same channel cannot be seen.

### `pg/notify.Broker.Ready`

```go
func (b *Broker) Ready() bool
```

Ready reports whether the `LISTEN` connection is live: false before `Run` has connected and while the connection is being re-made, true once it is listening. It makes the Broker a `bites.Readier`, so `app.Manage` fails `/readyz` with a 503 while this instance cannot hear, and a Topics asks it to tell [`ErrBrokerDown`](./realtime.md#realtimeerrbrokerdown) from another failure of a `Publish`. It reads a flag and does no I/O.

### `pg/notify.Broker.Publish`

```go
func (b *Broker) Publish(ctx context.Context, name string, payload []byte) error
```

Publish sends `payload` to every instance listening on the channel, this one included. The notification is the name, a newline and the payload and must be at most `MaxNotification` (7999) bytes: a larger one is a [`*realtime.PayloadError`](./realtime.md#realtimepayloaderror) whose `Size` is the payload and whose `Limit` is what the name leaves it: `realtime: "room.1": the encoded message is 7993 bytes, over the limit of 7992 for this name: send less, or publish a reference and give the Topics a Resolve that reads the whole message on each instance`. It is checked before the pool is used, and nothing is sent. A payload that is not valid UTF-8 or holds a NUL is refused too. Notifications of one publisher that waits for each Publish arrive in order, and two publishers are ordered by Postgres, the same on every instance. A failure to reach Postgres (the pool cannot connect, the statement times out at `PublishTimeout`) wraps [`realtime.ErrBrokerDown`](./realtime.md#realtimeerrbrokerdown) and the cause, so `errors.Is` tells it from a payload that is too large or not text; an answer of the server (a `*pgconn.PgError`) and a caller whose own `ctx` is done are not `ErrBrokerDown`. After `Close`, or once `Run` has returned, it is `ErrClosed` whatever the payload. A Topic calls this; an application calls `Topic.Publish`.

### `pg/notify.Broker.PublishTx`

```go
func (b *Broker) PublishTx(ctx context.Context, tx Execer, name string, payload []byte) error
```

PublishTx is `Publish` sent through `tx`, usually the application's `pgx.Tx`, instead of the pool: Postgres delivers the notification to every instance listening on the channel when `tx` commits and drops it when `tx` rolls back, so a notification exists exactly when the write it announces does, and a crash between the commit and a `Publish` cannot lose it. Within one transaction Postgres sends identical notifications (same name and payload) once. The checks are `Publish`'s (`Accepts`, the size as a `*realtime.PayloadError`, UTF-8 and NUL, `ErrClosed` after `Close`) and are made before `tx` is used; a nil `tx` is an error too. It has no timeout of its own: the statement runs in the caller's transaction under `ctx`, and `PublishTimeout` does not apply. The Broker does not begin, commit or roll back `tx`, and an error from it has aborted the transaction.

**It caps the commits a second.** Postgres holds one lock for the whole server from just before a commit that notifies until its flush, so those transactions get no group commit: about **1,000 a second** on a disk that flushes in a millisecond ([the runs](../research/pgjobs/README.md#the-commits-a-second-with-a-wake-up-2026-12-23)). A slower disk or a synchronous replica lowers it, and one client sees no difference. A Topics does not call this; an application or a module that writes in a transaction does (`pg/jobs` sends its wake-up with it, [ADR 0081](../adr/0081-a-topic-reaches-other-instances-through-a-broker-and-postgres-is-a-module.md)).

### `pg/notify.Execer`

```go
type Execer = interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}
```

Execer is what `PublishTx` sends its notification through: the `Exec` of a pgx connection. A `pgx.Tx`, a `*pgxpool.Conn`, a `*pgx.Conn` and a `*pgxpool.Pool` satisfy it. It is an alias of the interface written out, so that a package that takes a Broker as an interface writes the same `PublishTx` signature without importing this one (`pg/jobs.Notifier` does); a named interface in a signature is a different type from one another package declares.

### `pg/notify.Broker.Subscribe`

```go
func (b *Broker) Subscribe(name string, s realtime.Subscriber) (stop func())
```

Subscribe registers `s` for `name`. Nothing is sent to Postgres: the one connection already carries every name. Deliveries run on the goroutine that reads the connection, one at a time, in the order Postgres sent them. `s.Gap` is called once the connection is back and listening, for a subscription that was live when it dropped or was made while it was down. `s.Fail` is called with `ErrClosed` (which wraps `realtime.ErrBrokerClosed`) when the Broker is closed under the subscription, or already closed when `Subscribe` is called; a lost connection is not a failure, since `Run` opens it again until `Close`. One Postgres refuses is, as [`Run`](#pgnotifybrokerrun) says. A name `Accepts` refuses delivers nothing, is logged at Error and ends the subscription with `Fail`. A Topics calls this; an application does not.

### `pg/notify.Broker.Accepts`

```go
func (b *Broker) Accepts(name string) error
```

Accepts reports whether `name` can be carried: not empty, at most 255 bytes, valid UTF-8, with no newline (the separator) and no NUL. `realtime.NewTopics` and `realtime.NewSocketOwners` call it for their prefix or name, and a family returns the error from `Subscribe` and `Publish` for a key from data, whose text says what to change.

### `pg/notify.MaxNotification`

```go
const MaxNotification = 7999
```

MaxNotification is the largest notification Postgres accepts, in bytes: it refuses 8000 and over. A test against a real Postgres holds the number.

### `pg/notify.ErrClosed`

```go
var ErrClosed = fmt.Errorf("pgnotify: the Broker is closed: %w", realtime.ErrBrokerClosed)
```

ErrClosed is what `Publish` returns after `Close` or after `Run` ended, what `Run` returns when called after `Close`, and what the `Fail` of a subscription receives when the Broker ends under it. It wraps [`realtime.ErrBrokerClosed`](./realtime.md#realtimeerrbrokerclosed), so `errors.Is` finds either, and a handler that returns it answers 503.
