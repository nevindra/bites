# cache

**The module that keeps typed values with a lifetime, counters and atomic locks in a Store (memory, Postgres or Redis), with a `Remember` that runs its function once per key at a time, serves a stale value while it refreshes, and bounds keys, values and time by default.**

**Guide:** [Caching and locks](../guide/caching.md) · **Design:** [Caching](../design/caching.md)

`github.com/nevindra/bites/modules/cache` is a module of its own ([ADR 0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md)) that imports the core only. Its names are not checked by the documentation tests; its own tests are run with `cd modules/cache && go test ./...` and need no server. The decision is [ADR 0105](../adr/0105-an-application-cache-and-atomic-locks-are-a-module-over-a-store-memory-postgres-or-redis.md); the stores are [`pgcache`](./pgcache.md) and [`rediscache`](./rediscache.md), and the lock is held to the spec `specs/cache-lock`.

```go
c := cache.New(cache.Options{Store: cache.NewMemory(cache.MemoryOptions{})})
user, err := cache.Remember(ctx, c, "user:42", 5*time.Minute, func(ctx context.Context) (User, error) {
	return loadUser(ctx, 42)
})
```

What to know before using it:

- **Go does not allow a method a type parameter**, so what is typed is a function (`Get`, `Set`, `Remember`, with the `*Cache` first) and what is not is a method (`Forget`, `Increment`, `Lock`).
- **A `ttl` that is not positive is an error**: nothing is cached forever by leaving a number out.
- **Values are encoded with `encoding/json`**, so `Remember` returns on a miss what it returns on a hit: the value as the cache holds it, decoded, never memory shared with another caller.
- **An error is not cached; a value that means nothing is.** `Remember[*User]` returning `nil, nil` stores `null`.
- **Limits are on by default**: 250 bytes a key, 1 MiB a value, 30 seconds for the function of a `Remember`, 10,000 entries and 64 MiB for the memory store. Each is an error that says what to change.
- **A store that fails returns its error**; no function runs on top of a store that is down. A lock that cannot be taken because the store is down is that error, never `ErrLocked`.
- **Time is the app's clock** (`bites.Now(ctx)`): a test on a `bitetest.Clock` moves every store.

### `cache.New`

```go
func New(o Options) *Cache
```

New returns a Cache and connects nothing. It panics, `cache.New: <reason>` and `registered at file.go:N` on the next line, for each row of this table:

| Mistake | Message begins |
|---|---|
| `Store` is nil | `Store is nil: give a store, such as cache.NewMemory(cache.MemoryOptions{}), or the one of modules/pgcache or modules/rediscache` |
| `Prefix` over 100 bytes or with a NUL byte | `Prefix "<p>" is not usable: give at most 100 bytes without a NUL byte, or leave it empty for "bites:cache"` |
| `MaxKeyBytes` negative | `MaxKeyBytes is -1: give a positive number of bytes, or zero for 250` |
| `MaxValueBytes` negative | `MaxValueBytes is -1: give a positive number of bytes, or zero for 1048576` |
| `ComputeTimeout` negative | `ComputeTimeout is -1s: give a positive duration, or zero for 30s` |

Not refused, because nothing can see it before a call: two Caches on one Store and one Prefix (they are one cache), and a Redis that evicts keys.

### `cache.Options`

```go
type Options struct {
	Store          Store
	Prefix         string
	MaxKeyBytes    int
	MaxValueBytes  int
	ComputeTimeout time.Duration
	Log            *slog.Logger
}
```

`Store` is where the bytes are kept; required, never closed. `Prefix` starts every key before a colon, `bites:cache` when empty, so applications and caches that share a Redis or a table do not meet. `MaxKeyBytes` is the longest key a call accepts, not counting the prefix, 250 when zero. `MaxValueBytes` is the largest encoded value stored, 1 MiB when zero. `ComputeTimeout` bounds the function of a `Remember`, 30 seconds when zero. `Log` receives the entries `Remember` found unreadable, the panics of its function and the refreshes that failed; nil means `slog.Default()`.

### `cache.Cache`

```go
type Cache struct { /* unexported */ }
```

Cache is typed values with a lifetime, counters and locks over a Store. Make one with `New`; the zero value is not usable. It is safe for concurrent use, and any number of instances may share a Store and a Prefix.

### `cache.DefaultPrefix`

```go
const DefaultPrefix = "bites:cache"
```

DefaultPrefix is the prefix of every key a Cache writes when `Options.Prefix` is empty.

### `cache.DefaultMaxKeyBytes`

```go
const DefaultMaxKeyBytes = 250
```

DefaultMaxKeyBytes is the longest key a Cache accepts when `Options.MaxKeyBytes` is zero.

### `cache.DefaultMaxValueBytes`

```go
const DefaultMaxValueBytes = 1 << 20
```

DefaultMaxValueBytes is the largest encoded value a Cache stores when `Options.MaxValueBytes` is zero.

### `cache.DefaultComputeTimeout`

```go
const DefaultComputeTimeout = 30 * time.Second
```

DefaultComputeTimeout is how long the function of a `Remember` may run when `Options.ComputeTimeout` is zero.

### `cache.Get`

```go
func Get[T any](ctx context.Context, c *Cache, key string) (T, bool, error)
```

Get returns the value cached under `key`, decoded as `T`, and whether there was one: a key that is missing or has ended is `(zero, false, nil)`. A stored value that does not decode as `T` is an error naming the key and `T`, and the entry is left as it is. A key that is empty, over the limit or not UTF-8, and a failure of the Store, are errors.

### `cache.Set`

```go
func Set[T any](ctx context.Context, c *Cache, key string, v T, ttl time.Duration) error
```

Set caches `v` under `key` for `ttl`, replacing what was there. The value is encoded as JSON; one that cannot be, or whose encoding is over `MaxValueBytes`, is an error and nothing is stored. A `ttl` that is not positive is an error: `an entry lives a positive time, so give how long it may be served, such as 5*time.Minute`.

### `cache.Remember`

```go
func Remember[T any](ctx context.Context, c *Cache, key string, ttl time.Duration, fn func(ctx context.Context) (T, error), opts ...RememberOption) (T, error)
```

Remember returns the value cached under `key`, or computes it with `fn`, caches it for `ttl` and returns it. `fn` is run once per key at a time in this process, however many callers miss at once: the others wait for that run and get its value, each decoded into a value of its own. Across instances every one that misses runs it once; take a [`Lock`](#cachecachelock) around `Remember` when `fn` must not run on two at once.

`fn` runs on a context that keeps the caller's values (the app's clock, a trace) and that no caller can cancel, bounded by `Options.ComputeTimeout`, so a client that disconnects does not fail the callers waiting on its run; each caller waits only until its own `ctx` ends and then gets its error (`cache: waiting for the value of "k": context canceled`), and the run goes on and fills the cache. A panic in `fn` is an error returned to the callers (`the function given to Remember panicked: <value>`) and a log with the stack. An error from `fn` is returned to the callers waiting for it and is not cached. An entry that does not decode as `T` is logged at Warn and replaced. With `StaleFor`, a value past its `ttl` and inside the stale window is returned at once and refreshed once in the background; a failed refresh is logged and the stale value is served until its window ends.

### `cache.RememberOption`

```go
type RememberOption func(*rememberOptions)
```

RememberOption changes what `Remember` does. The one there is is `StaleFor`.

### `cache.StaleFor`

```go
func StaleFor(d time.Duration) RememberOption
```

StaleFor lets `Remember` serve a value that has outlived its `ttl` for up to `d` longer while one refresh runs in the background. The entry is kept for `ttl` plus `d`. Give every call for one key the same `d`: a `Get`, or a `Remember` without `StaleFor`, treats the stale window as live time. A negative `d` is an error: `StaleFor is -1s: give a positive duration, or leave StaleFor out`.

### `cache.Cache.Forget`

```go
func (c *Cache) Forget(ctx context.Context, key string) (bool, error)
```

Forget removes the value or counter under `key` and says whether there was one. Forgetting what is not there is `(false, nil)`.

### `cache.Cache.Increment`

```go
func (c *Cache) Increment(ctx context.Context, key string, delta int64, ttl time.Duration) (int64, error)
```

Increment adds `delta` (negative to decrement) to the counter under `key` and returns the new number, atomically across every instance that shares the Store. A key with no counter starts at zero and lives `ttl` from now; a counter that exists keeps the end it had, so `ttl` is the window that opens at the first increment and is not pushed away by the next ones. Read a counter with `Get[int64]`. A key that holds a value that is not an integer, and a sum that overflows an int64, are errors that change nothing.

### `cache.Cache.Lock`

```go
func (c *Cache) Lock(ctx context.Context, key string, ttl, wait time.Duration) (*Lock, error)
```

Lock acquires the lock named `key` for `ttl` and returns it, or an error that satisfies `errors.Is(err, ErrLocked)` when another holder has it for the whole of `wait`. One holder at a time has a lock across every instance that shares the Store: the acquisition is one atomic `Add` of a random token, and `Release` removes the lock only while it still holds that token ([spec](../../specs/cache-lock/README.md)).

`wait` is required, in real time: zero tries once and gives up; a positive wait polls, every 10 ms growing to 250 ms, until the lock is free, the wait is over or `ctx` ends (then its error, not `ErrLocked`). `ttl` is how long the lock holds if its holder never releases: a lock whose work takes longer is taken by the next caller while the work still runs, and `Release` then returns `ErrLockLost`, so make `ttl` longer than the longest the work can take. A negative `wait` and a `ttl` that is not positive are errors. A lock is a name apart from the values: `Lock("user:42")` never reads as `Get("user:42")`.

### `cache.Lock`

```go
type Lock struct { /* unexported */ }
```

Lock is a lock a Cache holds for one caller, from `Cache.Lock`. It is safe to call from several goroutines.

### `cache.Lock.Token`

```go
func (l *Lock) Token() string
```

Token is the random text this holder stored, which only it knows: log it to follow one lock in the Store.

### `cache.Lock.Release`

```go
func (l *Lock) Release(ctx context.Context) error
```

Release gives the lock back. It removes the lock only while the Store still holds this holder's token, so a holder whose `ttl` ended never frees the lock of the one that took it after. When the lock was no longer this holder's, nothing is removed and the error satisfies `errors.Is(err, ErrLockLost)`. A second `Release` does nothing and returns nil. With a done `ctx` nothing is removed and the lock ends by its `ttl`; release on a context that outlives the request (`context.WithoutCancel`) to avoid that.

### `cache.ErrLocked`

```go
var ErrLocked = errors.New("cache: the lock is held by another holder")
```

ErrLocked is the error, found with `errors.Is`, of a `Lock` that could not be acquired: another holder has it and the wait ended. The message says the key and how long it waited.

### `cache.ErrLockLost`

```go
var ErrLockLost = errors.New("cache: the lock was no longer held by this holder")
```

ErrLockLost is the error, found with `errors.Is`, of a `Release` that found the lock no longer its own: its `ttl` ended, and the key was free or another holder had taken it.

### `cache.Store`

```go
type Store interface {
	Get(ctx context.Context, key string) (Entry, bool, error)
	Set(ctx context.Context, key string, value []byte, ttl time.Duration) error
	Add(ctx context.Context, key string, value []byte, ttl time.Duration) (bool, error)
	Delete(ctx context.Context, key string) (bool, error)
	DeleteIf(ctx context.Context, key string, value []byte) (bool, error)
	Increment(ctx context.Context, key string, delta int64, ttl time.Duration) (int64, error)
}
```

Store is where a Cache keeps its bytes. It knows keys, bytes and time, and nothing of types. Every method is safe for concurrent use, and every method that changes a key is atomic for that key across every instance that shares the Store. Every method judges an entry with `bites.Now(ctx)`, never the clock of the database or the server. A `ttl` that is not positive is an error. A call with a done `ctx` changes nothing and returns its error. An error is an infrastructure failure, never "not found" or "not acquired".

`Get` returns the live entry, and `(Entry{}, false, nil)` for none. `Set` replaces what the key held. `Add` sets the key only when no live entry holds it, and of any number of callers racing exactly one gets true. `Delete` says whether a live entry was removed. `DeleteIf` removes the key only when its live entry holds exactly `value`, and is how a lock is released by its owner and by no one else. `Increment` adds to the integer under the key, stored as decimal text, starting an absent or expired key at the delta with the new `ttl` and keeping the end of a live one. Test an implementation with [`cachetest.TestStore`](#cachetestteststore) and [`cachetest.TestLock`](#cachetesttestlock).

### `cache.Entry`

```go
type Entry struct {
	Value   []byte
	Expires time.Time
}
```

`Value` is the bytes that were stored, read-only: a Store may hand out the slice it keeps. `Expires` is the instant the entry ends, on the app's clock: `Set`'s now plus its `ttl`.

### `cache.NewMemory`

```go
func NewMemory(o MemoryOptions) *Memory
```

NewMemory returns a Memory. It panics, `cache.NewMemory: <reason>` and `registered at file.go:N`, when `MaxEntries` is negative (`MaxEntries is -1: give a positive number, or zero for 10000`) or `MaxBytes` is negative (`MaxBytes is -5: give a positive number of bytes, or zero for 67108864`).

### `cache.Memory`

```go
type Memory struct { /* unexported */ }
```

Memory is a Store in the process's memory, bounded by entries and bytes, dropping the least recently used. It is private to one process: two instances do not share it, so use it for a cache that may differ between instances and for tests, and a [`pgcache`](./pgcache.md) or [`rediscache`](./rediscache.md) store for one that must not. It starts no goroutine: an expired entry is dropped when it is read, written over, or reached by an eviction. A `Set` of an entry larger than `MaxBytes` is an error: `an entry of N bytes (...) is larger than the memory store's MaxBytes of M: cache a smaller value or raise MaxBytes`.

### `cache.Memory.Stats`

```go
func (m *Memory) Stats() MemoryStats
```

Stats returns the counts of the store now.

### `cache.MemoryOptions`

```go
type MemoryOptions struct {
	MaxEntries int
	MaxBytes   int64
}
```

`MaxEntries` is the most entries held, 10,000 when zero; past it the least recently used goes. `MaxBytes` is the most bytes held, counting each entry's key, value and a fixed 128 bytes of bookkeeping, 64 MiB when zero. The zero value is bounded.

### `cache.MemoryStats`

```go
type MemoryStats struct {
	Entries   int
	Bytes     int64
	Evictions uint64
}
```

`Entries` is how many entries are held, expired ones that have not been touched included. `Bytes` is what they count against `MaxBytes`. `Evictions` is how many live entries were dropped to stay inside the limits since the store was made; a rising number is a cache too small for its working set.

### `cache.DefaultMemoryEntries`

```go
const DefaultMemoryEntries = 10_000
```

DefaultMemoryEntries is the most entries a Memory holds when `MemoryOptions.MaxEntries` is zero.

### `cache.DefaultMemoryBytes`

```go
const DefaultMemoryBytes = 64 << 20
```

DefaultMemoryBytes is the most bytes a Memory holds when `MemoryOptions.MaxBytes` is zero.

### `cachetest.TestStore`

```go
func TestStore(t *testing.T, newStore func(t *testing.T) cache.Store)
```

TestStore checks a `cache.Store` against the contract of its doc comment, one subtest a promise, named as a sentence about behaviour. `newStore` is called once for each subtest and must return a store with no state of any earlier one. Each subtest hands the store a context that carries a `bitetest.Clock` and moves it, so the suite never sleeps and a store that reads its own clock fails at once. The suite lives in `modules/cache/cachetest` and not in [`bitetest`](./bitetest.md) because the interface is the module's ([ADR 0105](../adr/0105-an-application-cache-and-atomic-locks-are-a-module-over-a-store-memory-postgres-or-redis.md)).

### `cachetest.TestLock`

```go
func TestLock(t *testing.T, newStore func(t *testing.T) cache.Store)
```

TestLock holds a Store to the rule of the spec `specs/cache-lock` through `Cache.Lock`: at most one instance inside its lease on a moving clock, a `Release` that never removes another holder's lock, `ErrLockLost` for a lock that ended, and a waiting `Lock` that takes the lock once it is free.

### `cachetest.Context`

```go
func Context(t *testing.T) (context.Context, *bitetest.Clock)
```

Context returns a context that carries an app on a new `bitetest.Clock`, which `bites.Now` reads, and the clock: a test of a Cache or a Store that moves time uses it as the suite does. The app is stopped when the test ends.
