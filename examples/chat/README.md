# chat: the reference workload as a program

A JSON API over Postgres with long-lived WebSockets, the workload of [ADR 0002](../../docs/adr/0002-the-reference-workload.md). It is its own Go module (its `go.mod` replaces the framework and the modules it uses with the folders beside it, [ADR 0070](../../docs/adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md)) so the framework's root module keeps the standard library as its only dependency. It uses the [`pg`](../../docs/reference/pg.md), [`config`](../../docs/guide/configuration.md) and [`pg/notify`](../../docs/reference/pgnotify.md) modules, and `github.com/jackc/pgx/v5` comes with them, pinned at v5.10.0.

The auth is a **toy**: a token is `toy-` and a name, so `Bearer toy-ada` is the user `ada`, and anyone can mint one. It exists to show a Provider. Do not copy `auth.go`'s check; the shape around it (a Provider that takes a `bites.BearerCredential` and gives a `User` to every Input that asks, the routes that write on `app.Require(bites.Authenticated[User]())` while the reads are on `app.Public()`, [policies](../../docs/guide/policies.md)) is what to keep. For a service with accounts, sign-in is [`modules/auth`](../../docs/reference/auth.md).

## What it does

- `POST /rooms` creates a room (`{"name": "general"}`, 3 to 40 characters), `GET /rooms?after=&limit=` lists rooms a page at a time (`limit` 1 to 100, 50 when absent) with a `next` cursor, which is sent back as `after`: both are a `pg.FeedQuery` and a `pg.FeedPage`.
- `POST /rooms/{id}/messages` posts a message (`{"text": "hello"}`, 1 to 1000 characters, not blank), `GET /rooms/{id}/messages?after=&limit=` reads the history newest first, a page at a time as the rooms are. The `Location` of a new room or message is the first page of that history.
- `GET /rooms/{id}/ws` upgrades to a WebSocket. The client receives `{"kind":"message","message":{...}}` for each message of the room as it is committed, and sends `{"text":"..."}` to post one; a message that is blank, over 1000 characters or not JSON closes the socket with status 1007, naming the field. A message posted by a socket is inserted, published to the room's topic and comes back to every socket and event stream in the room on every instance, the sender's included, through the Postgres broker: there is one path from a message to a socket. A `{"kind":"resync"}` frame says notifications may have been missed (the `LISTEN` connection dropped and came back): read the history again.
- `GET /rooms/{id}/events` is the same room as Server-Sent Events, for a client that only reads: each frame a socket gets is one event of JSON, the resync included, and a reader that falls more than the send queue behind is sent the resync and closed, so its `EventSource` reconnects.
- `/openapi.json`, `/metrics` (Prometheus), `/livez` and `/readyz`.

Creating, posting and the socket need `Authorization: Bearer toy-<name>`. Listing, history and the event stream do not.

## Run it with Docker

```sh
docker run -d --name chat-pg -e POSTGRES_PASSWORD=chat -p 127.0.0.1:5432:5432 postgres:18
cd examples/chat
go run .
```

The defaults match that container. In another terminal:

```sh
curl -s -H 'Authorization: Bearer toy-ada' -d '{"name":"general"}' localhost:8080/rooms
curl -s -H 'Authorization: Bearer toy-ada' -d '{"text":"hello"}' localhost:8080/rooms/1/messages
curl -s localhost:8080/rooms/1/messages
websocat -H 'Authorization: Bearer toy-grace' ws://localhost:8080/rooms/1/ws   # any WebSocket client that sets a header
```

Post from `curl` while `websocat` is connected and the message appears there. `SIGTERM` makes `/readyz` answer 503, serves for `CHAT_SHUTDOWN_DELAY` more, then drains, and the sockets get a close with status 1001. Remove the database with `docker rm -f chat-pg`.

| Variable | Default | Meaning |
| --- | --- | --- |
| `CHAT_ADDR` | `:8080` | the address to listen on |
| `CHAT_DATABASE_URL` | `postgres://postgres:chat@127.0.0.1:5432/postgres` | the Postgres to use; the tables are made by the migration in `migrations/` at start, once, whichever instance starts first |
| `CHAT_TRUSTED_PROXIES` | none | comma separated CIDRs of the load balancers; without them the client address is the socket's |
| `CHAT_PUBLIC_URL` | none | where clients reach the API (`https://example.com/chat`) when a proxy in front strips a prefix: the API document's `servers`, and the prefix of every `Location` |
| `CHAT_RATE_LIMIT` | `600` | requests a minute for each client address |
| `CHAT_SHUTDOWN_DELAY` | `2s` | how long to keep serving with `/readyz` failing after SIGTERM |
| `CHAT_SHUTDOWN_TIMEOUT` | `25s` | how long to wait for requests to finish |

The settings are the fields of `Settings` in `settings.go`, read by `config.Load`; a missing or wrong one stops the start and every one is named.

## Tests

```sh
docker run -d --name chat-pg-test -e POSTGRES_PASSWORD=chat -p 127.0.0.1:55432:5432 postgres:18
BITES_PG_URL=postgres://postgres:chat@127.0.0.1:55432/postgres go test ./... && BITES_PG_URL=postgres://postgres:chat@127.0.0.1:55432/postgres go test -race ./...
docker rm -f chat-pg-test
```

The tests drive the whole app over memory with `bitetest` against a Postgres, on a schema of its own that `pgtest.Open` makes for each test and drops after, so they run side by side; without `BITES_PG_URL` they are skipped, saying so. Two instances of the app share one database and one in-memory broker (`bitetest.NewBroker` and its `Peer`). `integration_test.go` makes the two instances talk through the real `pg/notify` broker, on a channel of its own, since a channel is shared by the whole database and not by a schema.

## Which file shows what

| File | Framework feature |
| --- | --- |
| `main.go` | `config.Load`, `pg.Open`, the `migrate.FS` set and the `pg/notify` Broker given to `app.Manage(db, migrations, broker)` in the order they start (the pool connects, the migration runs through it, the broker listens, `/readyz` follows them and they stop in reverse after the drain), and the signal handling the framework leaves to the program ([guide: deploying](../../docs/guide/deploying.md#shutting-down-without-dropping-requests)) |
| `settings.go` | `Settings`: one struct of tagged fields (`env`, `default`, `validate`), a `bites.Secret` for the database URL, a `Validate` for a rule across fields |
| `app.go` | Registration in one place: `bites.Options` (`TrustedProxies`, `ShutdownDelay`, `TraceContext`, `Observers`), `RequestID`, `SecurityHeaders`, a `limit.Rate`, the `AccessLog` and `Metrics` Observers with `ServeMetrics`, `OpenAPI` with its `Servers` from `CHAT_PUBLIC_URL`, `Summary` and `Tag`; `newApp` takes the pool and the broker, so a test passes its own ([guide: testing](../../docs/guide/testing.md)) |
| `auth.go` | a Provider that takes a `bites.BearerCredential` ([guide: security](../../docs/guide/security.md), [providers](../../docs/guide/providers.md)) |
| `chat.go` | flat Inputs whose fields carry `path`, `query`, `validate` and `pattern` tags next to a `Body`, `pg.FeedQuery` embedded for paging, status errors (`Conflict`, `NotFound`) chosen from a `pg.ConstraintError`, `Created` with a `Route.URL`, the WebSocket route with an `Inbox` whose functions close over the socket, a `CloseError`, the event stream route that returns `Topics.Events`, and the rooms as one `realtime.Topics` over a Broker: a key per room, made when its first socket or event stream joins, dropped when empty, with a `GapNotice` telling the sockets and readers of a room to resync ([guide: requests](../../docs/guide/requests.md), [validation](../../docs/guide/validation.md), [websockets](../../docs/guide/websockets.md#across-several-instances)) |
| `data.go`, `migrations/` | the tables as `pg.NewTable`, the lists as `pg.NewFeed` and one `pg.NewQuery`, declared at package level so the pool's `Check` prepares them at start, and the SQL that makes the tables ([guide: database](../../docs/guide/database.md), [migrations](../../docs/guide/migrations.md)) |

## Decisions and limits

- **One `LISTEN` connection for the process**, not a connection a socket, owned by [`modules/pg/notify`](../../docs/reference/pgnotify.md) ([ADR 0081](../../docs/adr/0081-a-topic-reaches-other-instances-through-a-broker-and-postgres-is-a-module.md)). Idle sockets cost no database connection, and the pool serves requests only.
- **A message is delivered by the broker only.** The HTTP route and the socket both insert and then publish to the room's topic; neither sends to a socket. The publisher's own sockets hear it through the broker like every other instance's, so it is never delivered twice and every instance hears one order. A failed publish is logged, not the poster's failure: the message is stored.
- **A gap is told, not hidden.** Postgres keeps no notification for a listener that is down. When the connection returns, each room with sockets or readers on the instance is sent its `GapNotice`, `{"kind":"resync"}`, and `/readyz` was 503 meanwhile; the client reads the history route and keys on the message id. The module reconnects with a growing pause and logs each attempt.
- **A text is at most 1000 characters** (`Say`'s `validate` tag) so the notification (the topic name, a newline and the JSON frame) stays under Postgres's limit of 7999 bytes; a `Publish` over it would be an error, never a cut message.
- **Fan-out is across instances.** Several replicas each hold a `LISTEN`, and the integration test runs two instances over one database. The in-memory `bitetest.NewBroker` does the same in the other tests.
- `/metrics` and `/openapi.json` are public here and go through the same rate limit. Put them on an internal listener or behind an auth check in a real deployment ([observability](../../docs/guide/observability.md#counting-requests-for-prometheus)).
- The WebSocket route authenticates by the `Authorization` header, which browsers cannot set on a WebSocket. A browser-facing chat would authenticate with a cookie or a query token ([websockets](../../docs/guide/websockets.md#providers-and-middleware-on-a-socket-route)).
