# redis/session

**The module that keeps sessions in Redis or Valkey as a `session.SessionStore`, so a session can be ended at once and every session of one User with `RevokeOwner`, with the session id and the owner stored only as SHA-256 hashes and expired sessions deleted by Redis.**

**Guide:** [Security](../guide/security.md) · **Design:** [Security](../design/security.md)

`github.com/nevindra/bites/modules/redis/session` is a package of the `modules/redis` module ([ADR 0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md)), so the core carries none of it. It depends on `github.com/redis/go-redis/v9` at v9.23.0 and works with Redis 4.0 or later and with Valkey. Its names are not checked by the documentation tests, which read the root, `bitetest`, `stdhttp` and `migrate`; its own tests are run with `cd modules/redis/session && go test ./...`, and the tests that need a server run when `BITES_REDIS_URL` names one (`redis://127.0.0.1:56379/0`) and are skipped, with a message naming it, otherwise; `BITES_REDIS_CLUSTER_ADDR` names a Redis Cluster node for the test that runs the suites against a cluster. The decision is [ADR 0093](../adr/0093-redis-and-valkey-stores-are-two-modules-and-every-change-is-one-lua-script.md); the interface it implements is [`SessionStore`](./security.md#sessionsessionstore) ([ADR 0056](../adr/0056-a-session-is-sealed-in-a-cookie-and-changed-by-returning-its-cookie.md)), and it passes [`bitetest.TestSessionStore`](./bitetest.md#bitetesttestsessionstore).

<!-- compiles-with: var cfg struct{ DatabaseURL bites.Secret; DatabasePath string }; var keys []bites.Key; type Login struct{ UserID string }; func (l Login) SessionOwner() string { return l.UserID } -->
<!-- compiles: body -->
```go
import redissession "github.com/nevindra/bites/modules/redis/session"

client := redis.NewClient(&redis.Options{Addr: "localhost:6379", ContextTimeoutEnabled: true}) // Valkey too
store := redissession.New(client)
app.Manage(store) // an unreachable Redis stops the start, naming the Store
logins := session.NewSessions[Login](app, session.SessionOptions{Keys: keys, Store: store})
```

There is no table to create and nothing to sweep: Redis deletes a session when its TTL ends. A Store is a [Component](./app.md#appmanage) with one facet, [`Check`](#redissessionstorecheck), and it is given to `app.Manage`: a Redis that does not answer is then a refusal of the start instead of a 500 on the first request that asks for a session. `Check` refuses an app whose `NewSessions` was given a Store that `Manage` was not. What a Store keeps, for the default prefix:

| Key | Type | Holds |
|---|---|---|
| `{bites:session}:id:<base64url SHA-256 of the id>` | hash | `e` the expiry in Unix microseconds, `o` the base64url SHA-256 of the owner (empty for none), `g` the owner's generation when it was written, `d` the data; the key has a TTL of the time to the expiry |
| `{bites:session}:owner:<base64url SHA-256 of the owner>` | sorted set | the hashes of the owner's sessions, each scored by its expiry in microseconds; the key has a TTL of its longest session |
| `{bites:session}:rev:<base64url SHA-256 of the owner>` | string | the owner's revocation generation, a number `DeleteOwner` raises; it exists once an owner was revoked, and lives at least 400 days from then and at least as long as the owner's sessions |

What to know before using it:

- **One round trip** for `Load`, `Save` and `Renew`; **two** for `Delete`, and for a `Touch`, which happens only when a session slides ([`RefreshAfter`](./security.md#sessionsessionoptions)); **three** for a `DeleteOwner` of up to 500 sessions, and for a `Renew` to another owner. A request that does not read the Session does not touch Redis.
- **A revoke holds from its first script.** `DeleteOwner` raises the owner's generation before it deletes, whether or not the owner's set is there, so no instance can `Load`, `Renew` or `Touch` a session written before it, between its batches included. During a rolling deploy from an earlier version, an instance not yet replaced does not check the generation in all of these.
- **A session saved by an earlier version stays signed in** until its owner is revoked.
- **An expiry past the year 2255** is an error from `Save`, `Renew` and `Touch`: Lua holds microseconds exactly only up to there.
- **Expiry is judged on the application's clock**, `bites.Now(ctx)`, against the expiry kept in the session, never on Redis's. The TTL of the key only frees the space, so an application on a test clock and a server whose clock drifts do not disagree with the sealed cookie.
- **The id and the owner are stored only as hashes**, so a dump of the keyspace holds no id a cookie could be forged from and no owner. The data is kept in the clear: a session that holds a secret should not hold it in the data.
- **Every key starts with `{prefix}`, a Redis Cluster hash tag**, so a Store lives on one shard and its scripts run on a cluster. Sessions of one Store do not spread over a cluster's shards; give Stores different prefixes to spread them.
- **Redis must not evict.** A server with `maxmemory-policy allkeys-lru` (or any eviction under memory pressure) signs users out early when it drops a session. A dropped owner's set loses only `DeleteOwner`'s count: the sessions are still revoked. A generation dropped after a revoke, together with that set, signs the revoked sessions in again. A restart without persistence, or a failover to a replica that was behind, loses the sessions written since. Turn on persistence (AOF) if that is not acceptable.
- **Do not read sessions from replicas.** A client configured to (`ReadOnly`, `RouteByLatency` on a cluster, `ReplicaOnly`) may act on what a revoke has already ended.
- **Two `Sessions` types over one prefix share owners** ([ADR 0056](../adr/0056-a-session-is-sealed-in-a-cookie-and-changed-by-returning-its-cookie.md)): give each its own `Prefix`.

### `redis/session.New`

```go
func New(client redis.UniversalClient) *Store
```

New returns a Store on `client`, the application's: any `redis.UniversalClient`, a `*redis.Client` for one server (Redis or Valkey), a Sentinel client from `redis.NewFailoverClient`, a `*redis.ClusterClient` or a `*redis.Ring`. It uses the default prefix and connects nothing. The Store never closes the client; the application closes it after the app has stopped. [`NewWith`](#redissessionnewwith) takes the settings. It panics, `redis/session.New: <reason>` (`redis/session.NewWith: <reason>` from `NewWith`) and `registered at file.go:N` on the next line, for each row of this table:

| Mistake | Message begins |
|---|---|
| `client` is nil | `client is nil: give the application's client, such as redis.NewClient(&redis.Options{Addr: "localhost:6379", ContextTimeoutEnabled: true})` |
| `Prefix` contains `{` or `}` | `Prefix "<p>" contains a brace: the Store puts the prefix inside braces, a Redis Cluster hash tag, so give a prefix such as "<p without braces>" without '{' or '}', or leave it empty for "bites:session"` |

### `redis/session.NewWith`

```go
func NewWith(client redis.UniversalClient, o Options) *Store
```

NewWith is `New` with the settings of `o`; the rows above are its refusals.

### `redis/session.Options`

```go
type Options struct {
	Prefix string
}
```

`Prefix` is what every key starts with, inside braces, `bites:session` when empty; it must not contain `{` or `}`. Applications that share a Redis and want separate sessions use different prefixes. The client is not an option: it is the first argument of `New` and `NewWith`.

### `redis/session.DefaultPrefix`

```go
const DefaultPrefix = "bites:session"
```

DefaultPrefix is the prefix used when `Options.Prefix` is empty. A session's key is `{bites:session}:id:` and the base64url of a SHA-256.

### `redis/session.Store`

```go
type Store struct { /* unexported */ }
```

Store implements `session.SessionStore` over Redis or Valkey. Make one with `New`; the zero value is not usable. It is safe for concurrent use, and any number of instances may share a Redis. A Redis error is returned wrapped, `redis/session: <operation>: <error>`, with `errors.Is` and `errors.As` working through it; the framework answers a store error with a 500.

### `redis/session.Store.ComponentName`

```go
func (s *Store) ComponentName() string
```

ComponentName is what the log and the errors of a failed start call the Store by: `redissession/<prefix>`, `redissession/bites:session` by default.

### `redis/session.Store.Check`

```go
func (s *Store) Check(ctx context.Context) error
```

Check pings Redis. It is the Store's check at start, run by `app.Manage` before the app serves its first request: an unreachable server, or credentials it refuses, stops the start with `redis/session: Redis does not answer PING: <error>: check the address and the credentials of the client given to redis/session.New`, naming the Store. It logs at Warn, without stopping the start, when the client has `ContextTimeoutEnabled` off: go-redis then leaves a context's deadline out of its reads and writes.

### `redis/session.Store.Load`

```go
func (s *Store) Load(ctx context.Context, id string) ([]byte, bool, error)
```

Load returns the data saved for `id`, and false when there is none, it has expired or a `DeleteOwner` of its owner has revoked it. It is one script, so one round trip. A session has expired when its expiry is not after `bites.Now(ctx)`, the application's clock (`Options.Clock`, `bitetest.Clock`): the clock that computed the expiry and that checks the one sealed in the cookie ([ADR 0056](../adr/0056-a-session-is-sealed-in-a-cookie-and-changed-by-returning-its-cookie.md)) decides, never Redis's. A ctx that carries no app reads `time.Now()`.

### `redis/session.Store.Save`

```go
func (s *Store) Save(ctx context.Context, id, owner string, data []byte, expires time.Time) error
```

Save keeps `data` for `id` until `expires` under `owner`, replacing what `id` had, its owner included. It is one script that writes the session and adds it to its owner's set, and the session's key gets a TTL of `expires` minus `bites.Now(ctx)`, rounded up to a millisecond. An `expires` that is not after now keeps nothing and deletes what `id` had. The session is stamped with the owner's present generation. An empty owner is kept as none: the session is kept and `DeleteOwner` never finds it.

### `redis/session.Store.Renew`

```go
func (s *Store) Renew(ctx context.Context, old, id, owner string, data []byte, expires time.Time) (bool, error)
```

Renew keeps `data` for `id` until `expires` under `owner`, as `Save` does, only when `old` holds a session that has not expired on `bites.Now(ctx)` and that no `DeleteOwner` of its owner has revoked, and says whether it did; it leaves `old` as it was. The check and the write are one script, which Redis runs without running another, so a `Delete` or `DeleteOwner` of `old` before it is seen and nothing is written, and one after it finds `id` in the owner's set. It is the `Renew` of [`session.SessionStore`](./security.md#sessionsessionstore). It is one round trip when `old` has the owner given, and three when it has another (a sign-in as someone else), since that owner's generation is a key the script must be given. The framework's `Set` from a loaded session is four commands: the load, the script, and the two of `Delete` on the old id.

### `redis/session.Store.Touch`

```go
func (s *Store) Touch(ctx context.Context, id string, expires time.Time) (bool, error)
```

Touch moves the expiry of `id` to `expires`, and the TTL of its key with it, and changes nothing else, owner and data included. It writes only to a session that is live on `bites.Now(ctx)` and never creates one, so a session that was deleted, ended by `RevokeOwner` or has expired stays gone and Touch returns false. An `expires` that is not after now deletes the session and returns false: the framework calls it to slide a session ([`RefreshAfter`](./security.md#sessionsessionoptions)), so a slide that races `Sessions.RevokeOwner` cannot bring the session back. It is two round trips, one to read the session's owner and one script that moves the expiry only if the owner is still that one (it reads again, three times at most, when another call changed it in between). The script also trims the owner's set of expired sessions.

### `redis/session.Store.Delete`

```go
func (s *Store) Delete(ctx context.Context, id string) error
```

Delete forgets `id` and takes it out of its owner's set. Deleting an id that has nothing is not an error. It is two round trips, one to read the session's owner and one script.

### `redis/session.Store.DeleteOwner`

```go
func (s *Store) DeleteOwner(ctx context.Context, owner, keep string) (int, error)
```

DeleteOwner forgets every session of `owner` but the one whose id is `keep` and returns how many it deleted, sessions that expired and that Redis had not yet deleted included. An empty `keep` keeps none (`Sessions.RevokeOwner`); a `keep` that is a session of `owner` is the one `Session.RevokeOthers` leaves. It counts a session only if its own owner is `owner`, so one that changed owner and is still a member of the set is removed from the set and not counted. An owner with no session is `(0, nil)`. The empty owner names no one: it is `(0, nil)` without a call to Redis, and `Sessions.RevokeOwner` refuses it before it gets here. Its first script raises the owner's generation, which revokes every session saved for the owner before it: `Load`, `Renew` and `Touch` refuse them from then on. Then it reads the set and deletes them in scripts of 500, so a session saved for the owner after the first script is kept. An error after the first script leaves revoked sessions in Redis until a second call or their expiry deletes them; none of them is served. The count is of the sessions the owner's set names, so it is 0 when Redis has evicted the set, and the sessions are revoked all the same.
