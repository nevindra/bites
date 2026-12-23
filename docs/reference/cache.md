# cache

**The package that keeps typed values with a lifetime, counters and atomic locks in a Store (memory, Postgres or Redis), with a `Remember` that runs its function once per key at a time (across instances with `Exclusive`), serves a stale value while it refreshes, locks a holder can extend, and bounds keys, values and time by default.**

**Guide:** [Caching and locks](../guide/caching.md) · **Design:** [Caching](../design/caching.md)

`github.com/nevindra/bites/cache` is a package of the core module ([ADR 0070](../adr/0070-optional-features-are-modules-under-modules-each-with-its-own-go-mod.md)) that imports the core only. Its tests are run with `go test ./cache/...` from the root and need no server. The decision is [ADR 0105](../adr/0105-an-application-cache-and-atomic-locks-are-a-module-over-a-store-memory-postgres-or-redis.md); the stores are [`pg/cache`](./pgcache.md) and [`redis/cache`](./rediscache.md), and the lock is held to the spec `specs/cache-lock`.

```go
c := cache.New(cache.Options{Store: cache.NewMemory(cache.MemoryOptions{})})
user, err := c.Remember(ctx, "user:42", 5*time.Minute, func(ctx context.Context) (User, error) {
	return loadUser(ctx, 42)
})
```

What to know before using it:

- **Every call is a method of the `*Cache`.** The typed ones are generic methods: `Remember` infers its type from the function, `Set` from the value, and `Get` names it (`c.Get[User](ctx, "user:42")`).
- **A `ttl` that is not positive is an error**: nothing is cached forever by leaving a number out.
- **Values are encoded with `encoding/json`**, so `Remember` returns on a miss what it returns on a hit: the value as the cache holds it, decoded, never memory shared with another caller.
- **An error is not cached; a value that means nothing is.** `Remember[*User]` returning `nil, nil` stores `null`.
- **Limits are on by default**: 250 bytes a key, 1 MiB a value, 30 seconds for the function of a `Remember`, 10,000 values, 10,000 locks and 64 MiB for the memory store. Each is an error that says what to change.
- **A store that fails returns its error**; no function runs on top of a store that is down. A lock that cannot be taken because the store is down is that error, never `ErrLocked`.
- **Time follows the server in production and the test clock in tests**: `Memory` reads `bites.Now(ctx)`, while distributed stores (`pg/cache`, `redis/cache`) use the server clock (`statement_timestamp()` or Redis `TIME`) by default so instances agree, and switch to `bites.Now(ctx)` whenever `ctx` carries a `bitetest.Clock` so tests move every store.

### `cache.New`

```go
func New(o Options) *Cache
```

New returns a Cache and connects nothing. It panics, `cache.New: <reason>` and `registered at dir/file.go:N` on the next line, for each row of this table:

| Mistake | Message begins |
|---|---|
| `Store` is nil | `Store is nil: give a store, such as cache.NewMemory(cache.MemoryOptions{}), or the one of modules/pg/cache or modules/redis/cache` |
| `Prefix` over 100 bytes or with a NUL byte | `Prefix "<p>" is not usable: give at most 100 bytes without a NUL byte, or leave it empty for "bites:cache"` |
| `MaxKeyBytes` negative | `MaxKeyBytes is -1: give a positive number of bytes, or zero for 250` |
| `MaxValueBytes` negative | `MaxValueBytes is -1: give a positive number of bytes, or zero for 1048576` |
| `ComputeTimeout` negative | `ComputeTimeout is -1s: give a positive duration, or zero for 30s` |

Not refused, because nothing can see it before a call: two Caches on one Store and one Prefix (they are one cache), and a Redis that evicts keys.

New has no app, so it cannot refuse a `Store` with a lifetime (`pg/cache`, `redis/cache`) that [`app.Manage`](./app.md#appmanage) was not given. The first call of `Get`, `Set`, `Forget`, `Increment`, `Remember`, `Lock` or `TryLock` with a context of an app logs that once, at Warn, with the line to add. A call after it costs one atomic load. An app of `bitetest` logs nothing.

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

### `cache.Cache.Get`

```go
func (c *Cache) Get[T any](ctx context.Context, key string) (T, bool, error)
```

Get returns the value cached under `key`, decoded as `T`, and whether there was one: a key that is missing or has ended is `(zero, false, nil)`. `T` is named at the call, `c.Get[User](ctx, "user:42")`, since nothing else says it. A value of a struct type is stored after a tag of the shape of `T` (its JSON field names, options and types): an entry written by another shape of `T`, such as before a field was added, is a miss and is logged at Warn, so a new field never reads as zero from an old entry. An [`Opt` or a `Null`](./input.md#opt) is stored with its value and its tag holds the shape of that value; an `Opt[Null[T]]` field needs `json:",omitzero"`, or an absent one is read back as a present null. A number, a string and a collection of them carry no tag, and neither does a counter. A stored value that does not decode as `T` (the key holds a counter or another type) is an error naming the key and `T`, and the entry is left as it is. A key that is empty, over the limit or not UTF-8, and a failure of the Store, are errors.

### `cache.Cache.Set`

```go
func (c *Cache) Set[T any](ctx context.Context, key string, v T, ttl time.Duration) error
```

Set caches `v` under `key` for `ttl`, replacing what was there; `T` is inferred from `v`, so the call is `c.Set(ctx, "user:42", u, time.Hour)`. The value is encoded as JSON; one that cannot be, or whose encoding is over `MaxValueBytes`, is an error and nothing is stored. A `ttl` that is not positive is an error: `an entry lives a positive time, so give how long it may be served, such as 5*time.Minute`.

A `Remember` that is computing the key when `Set` is called does not put its value over `v`, on this instance or another: its callers get what its function returned, and the cache holds `v` or, when another instance's run stored in between, nothing. Call `Set` after the write has committed. Two writers that `Set` one key in another order than they committed leave the older value, so `Forget` a key that several writers change. A `Set` on a Store other than `Memory` is two round trips: a note that a running `Remember` reads, then the value.

### `cache.Cache.Remember`

```go
func (c *Cache) Remember[T any](ctx context.Context, key string, ttl time.Duration, fn func(ctx context.Context) (T, error), opts ...RememberOption) (T, error)
```

Remember returns the value cached under `key`, or computes it with `fn`, caches it for `ttl` and returns it; `T` is inferred from `fn`. `fn` is run once per key at a time in this process, however many callers miss at once: the others wait for that run and get its value, each decoded into a value of its own. Across instances every one that misses runs it once, unless the call gives [`Exclusive`](#cacheexclusive), which runs it on one instance at a time.

A hit is one round trip to the Store. A miss on a Store other than `Memory` is four: the caller's `Get`, the read of the note before `fn` runs, the `Set` of the value and the read of the note after it. The run reads the Store once more before it computes only when another run of the same `Cache` ended after the caller's miss, so it does not compute what that run just stored.

`fn` runs on a context that keeps the caller's values (the app's clock, a trace) and that no caller can cancel, bounded by `Options.ComputeTimeout`, so a client that disconnects does not fail the callers waiting on its run; each caller waits only until its own `ctx` ends and then gets its error (`cache: waiting for the value of "k": context canceled`), and the run goes on and fills the cache. A panic in `fn` is an error returned to the callers (`the function given to Remember panicked: <value>`) and a log with the stack. A `fn` that ends its goroutine (`runtime.Goexit`, as `t.FailNow` and `require` do) is an error too (`the function given to Remember ended its goroutine without returning`), logged, and the next call runs it again. A `Set` or a `Forget` of the key made while `fn` runs wins: the value goes to the callers and is not kept, logged at Info. A `ttl` and a `StaleFor` whose sum is over the longest `time.Duration` are an error naming both. An error from `fn` is returned to the callers waiting for it and is not cached. An entry that does not decode as `T`, or that was written by another shape of `T`, is logged at Warn and replaced. When only the write of the computed value fails, the value is returned and the failure is logged at Warn: the caller is owed what `fn` returned, and the next caller pays. When the run's read of the Store, made again in that case, fails, `fn` is not run and the Store's error is returned. With `StaleFor`, a value past its `ttl` and inside the stale window is returned at once and refreshed once in the background; a failed refresh is logged and the stale value is served until its window ends.

A refresh that failed (the function returned an error or panicked, or the value could not be stored) is not tried again at once. The next one waits 1 s, doubling to 30 s, each wait up to a quarter shorter, on the app's clock, so it is logged once an interval. A success, a `Set` or a `Forget` of the key starts over. A `Cache` remembers this for at most 10,000 keys, and past that a key may be tried again sooner.

### `cache.RememberOption`

```go
type RememberOption func(*rememberOptions)
```

RememberOption changes what `Remember` does: `StaleFor`, `Exclusive`, or both.

### `cache.StaleFor`

```go
func StaleFor(d time.Duration) RememberOption
```

StaleFor lets `Remember` serve a value that has outlived its `ttl` for up to `d` longer while one refresh runs in the background. The entry is kept for `ttl` plus `d`. When combined with `Exclusive`, a background refresh that finds another instance already holding the refresh lock steps aside instead of polling or logging a warning, avoiding background refresh storms. Give every call for one key the same `d`: a `Get`, or a `Remember` without `StaleFor`, treats the stale window as live time. A negative `d` is an error: `StaleFor is -1s: give a positive duration, or leave StaleFor out`.

### `cache.Exclusive`

```go
func Exclusive() RememberOption
```

Exclusive makes a miss run the function on one instance at a time across every instance that shares the Store, not only once per process. The run takes a lock on the key in the Store (apart from `Cache.Lock` of the same name) for `ComputeTimeout`, runs the function and stores its value, and gives the lock back. An instance that finds the lock held never runs the function: it reads the Store, every 10 ms growing to 250 ms, and returns the value once it is there, or takes the lock itself when the holder gave it back without a value (its function failed) or its lock ended. The wait is the context's, as for `Cache.Lock` and for any `Remember`: a caller whose `ctx` ends first gets the `ctx`'s error and the function has not run on its account. The run itself, which no caller can cancel, is bounded at twice `ComputeTimeout` (up to `ComputeTimeout` for the holder's lock to end, and up to `ComputeTimeout` for its own run), so a holder that never lets go cannot keep it polling; a run that ends at that bound returns an error that satisfies both `errors.Is(err, ErrLocked)` and `errors.Is(err, context.DeadlineExceeded)`.

It costs a round trip to the Store for the lock on every miss. The function's context ends no later than the lock, so a function that returns when its context ends never runs beside another instance's; one that ignores its context may, and the release then logs at Warn that the lock was lost. The lock is the one of the spec `specs/cache-lock`, and the waiting is held by `cachetest.TestLock`.

### `cache.Cache.Forget`

```go
func (c *Cache) Forget(ctx context.Context, key string) (bool, error)
```

Forget removes the value or counter under `key` and says whether there was one. Forgetting what is not there is `(false, nil)`. A `Remember` that is computing the key when `Forget` is called does not keep its value, on this instance or another, since it may have read what the write replaced. So call it after the write has committed. On `Memory` the store counts the writes of the keys being computed and stores the value only when there was none, in one step. On a Store that other instances share, `Forget` first leaves a note under the key, a random token kept for twice `ComputeTimeout` plus a second, and a run reads it before `fn` and after it stores: when the note changed, the run removes the value it stored (and only that value). No clock is compared, so instances whose clocks differ agree. It also detaches any in-flight `Remember` of the key in this process, so callers that come after start a fresh run. Between a run's store and its check the old value can be read, on a shared Store. `Forget` costs one more round trip on such a Store, and none on `Memory`.

### `cache.Cache.Increment`

```go
func (c *Cache) Increment(ctx context.Context, key string, delta int64, ttl time.Duration) (int64, error)
```

Increment adds `delta` (negative to decrement) to the counter under `key` and returns the new number, atomically across every instance that shares the Store. A key with no counter starts at zero and lives `ttl` from now; a counter that exists keeps the end it had, so `ttl` is the window that opens at the first increment and is not pushed away by the next ones. Read a counter with `c.Get[int64]`. A key that holds a value that is not an integer, and a sum that overflows an int64, are errors that change nothing.

### `cache.Cache.Lock`

```go
func (c *Cache) Lock(ctx context.Context, key string, ttl time.Duration) (*Lock, error)
```

Lock acquires the lock named `key` for `ttl` and returns it, waiting until it holds it or `ctx` ends: shape of `sync.Mutex.Lock`. One holder at a time has a lock across every instance that shares the Store: the acquisition is one atomic `Add` of a random token, and `Extend` and `Release` change the lock only while it still holds that token ([spec](../../specs/cache-lock/README.md)). While another holder has it, `Lock` tries again every 10 ms growing to 250 ms, in real time; whether the holder's lock has ended is judged by the Store (a shared one on its server's clock, `Memory` on `bites.Now(ctx)`, every Store on a test clock), so a test that moves a `bitetest.Clock` past the holder's `ttl` lets the waiting `Lock` take the lock. When `ctx` ends first the error wraps both `ErrLocked` and the `ctx`'s error, so `errors.Is` finds either. A `ctx` with no deadline waits for as long as the holder does: give one to bound the wait, or use `TryLock`.

`ttl` is how long the lock holds if its holder never releases: a lock whose work takes longer is taken by the next caller while the work still runs, and `Extend` and `Release` then return `ErrLockLost`, so make `ttl` longer than the longest the work can take, or call `Extend` before it ends. A `ttl` that is not positive is an error. A lock is a name apart from the values: `Lock("user:42")` never reads as `Get("user:42")`, and apart from the lock of a `Remember` with `Exclusive` of the same key.

### `cache.Cache.TryLock`

```go
func (c *Cache) TryLock(ctx context.Context, key string, ttl time.Duration) (*Lock, error)
```

TryLock acquires the lock named `key` for `ttl` if no other holder has it, and otherwise returns at once an error that satisfies `errors.Is(err, ErrLocked)`: `cache: lock "k" is held by another holder; TryLock tried once and does not wait (Lock waits until its ctx ends)`. Shape of `sync.Mutex.TryLock`. Use it for work that runs on one instance only and is skipped by the others. The lock, `ttl` and the namespace are those of `Lock`.

### `cache.Lock`

```go
type Lock struct { /* unexported */ }
```

Lock is a lock a Cache holds for one caller, from `Cache.Lock`; extend it with `Extend` while the work goes on and give it back with `Release`. It is safe to call from several goroutines.

### `cache.Lock.Token`

```go
func (l *Lock) Token() string
```

Token is the random text this holder stored, which only it knows: log it to follow one lock in the Store.

### `cache.Lock.Extend`

```go
func (l *Lock) Extend(ctx context.Context, ttl time.Duration) error
```

Extend makes the lock end `ttl` from now, for work that turned out longer than the ttl it was taken with: call it before the lock ends, as often as the work needs. It is `Store.ExtendIf` of the token, so it changes the lock only while the Store still holds this holder's token and the lock has not ended: a holder whose ttl ran out never brings back a lock that ended, nor extends the lock of the one that took it after. When the lock is no longer this holder's (it ended, was released, or another holder has it), nothing changes and the error satisfies `errors.Is(err, ErrLockLost)` (`cache: extend lock "job": it ended before Extend and is free or held by another holder`, or `it was released`): stop the work, since another holder may be doing it now. The ttl is from now, not added to what was left. A `ttl` that is not positive is an error.

### `cache.Lock.Release`

```go
func (l *Lock) Release(ctx context.Context) error
```

Release gives the lock back. It removes the lock only while the Store still holds this holder's token, so a holder whose `ttl` ended never frees the lock of the one that took it after. When the lock was no longer this holder's, nothing is removed and the error satisfies `errors.Is(err, ErrLockLost)`. `Release` is serialized and concurrency-safe: concurrent or repeated `Release` calls on the same `*Lock` do not race or return a false `ErrLockLost`, and any call after the first does nothing and returns nil. With a done `ctx` nothing is removed and the lock ends by its `ttl`; release on a context that outlives the request (`context.WithoutCancel`) to avoid that.

### `cache.ErrLocked`

```go
var ErrLocked = errors.New("cache: the lock is held by another holder")
```

ErrLocked is the error, found with `errors.Is`, of a lock that could not be acquired: `TryLock` found another holder, or the `ctx` of a `Lock` ended while another holder had it (the error is then the `ctx`'s too). The message says the key.

### `cache.ErrLockLost`

```go
var ErrLockLost = errors.New("cache: the lock was no longer held by this holder")
```

ErrLockLost is the error, found with `errors.Is`, of an `Extend` or a `Release` that found the lock no longer its own: its `ttl` ended, and the key was free or another holder had taken it (or, for `Extend`, the lock was released).

### `cache.Store`

```go
type Store interface {
	Get(ctx context.Context, key string) (Entry, bool, error)
	Set(ctx context.Context, key string, value []byte, ttl time.Duration) error
	Add(ctx context.Context, key string, value []byte, ttl time.Duration) (bool, error)
	Delete(ctx context.Context, key string) (bool, error)
	DeleteIf(ctx context.Context, key string, value []byte) (bool, error)
	ExtendIf(ctx context.Context, key string, value []byte, ttl time.Duration) (bool, error)
	Increment(ctx context.Context, key string, delta int64, ttl time.Duration) (int64, error)
}
```

Store is where a Cache keeps its bytes. It knows keys, bytes and time, and nothing of types. Every method is safe for concurrent use, and every method that changes a key is atomic for that key across every instance that shares the Store. Whether an entry has ended is judged on one clock for every instance: a shared server's own (`statement_timestamp()` or Redis `TIME`), or `bites.Now(ctx)` for a Store private to the process. When `ctx` carries a test clock (`bitetest.Clock`), every Store judges with `bites.Now(ctx)`, so tests move time without sleeping. What a Store returns is on the app's clock ([`Entry.Expires`](#cacheentry)). A `ttl` that is not positive is an error. A call with a done `ctx` changes nothing and returns its error. An error is an infrastructure failure, never "not found" or "not acquired".

`Get` returns the live entry, and `(Entry{}, false, nil)` for none. `Set` replaces what the key held. `Add` sets the key only when no live entry holds it, and of any number of callers racing exactly one gets true. `Delete` says whether a live entry was removed. `DeleteIf` removes the key only when its live entry holds exactly `value`, and is how a lock is released by its owner and by no one else. `ExtendIf` makes the live entry end `ttl` from now only when it holds exactly `value`, keeping the value; a different value, a missing key and an entry that ended are `(false, nil)` and change nothing, so an entry that ended is never brought back: it is how a lock's holder extends its own lease. `Increment` adds to the integer under the key, stored as decimal text, starting an absent or expired key at the delta with the new `ttl` and keeping the end of a live one. Test an implementation with [`cachetest.TestStore`](#cachetestteststore) and [`cachetest.TestLock`](#cachetesttestlock).

The seven methods are the whole interface and it does not grow: a capability added after v0.1.0 (a batch read, a touch) is an optional interface of its own that a Store may implement and the Cache looks for, so a Store written today keeps compiling ([ADR 0105](../adr/0105-an-application-cache-and-atomic-locks-are-a-module-over-a-store-memory-postgres-or-redis.md)).

### `cache.Entry`

```go
type Entry struct {
	Value   []byte
	Expires time.Time
}
```

`Value` is the bytes that were stored, read-only: a Store may hand out the slice it keeps. `Expires` is the instant the entry ends, on the app's clock: `bites.Now(ctx)` of the call plus the life the entry has left. A Store that judges expiry on another clock answers the life left on its own clock added to the app's now, never an instant of its own, since `Remember` compares `Expires` with the app's now to tell fresh from stale.

### `cache.NewMemory`

```go
func NewMemory(o MemoryOptions) *Memory
```

NewMemory returns a Memory. It panics, `cache.NewMemory: <reason>` and `registered at dir/file.go:N`, when `MaxEntries` is negative (`MaxEntries is -1: give a positive number, or zero for 10000`) or `MaxBytes` is negative (`MaxBytes is -5: give a positive number of bytes, or zero for 67108864`).

### `cache.Memory`

```go
type Memory struct { /* unexported */ }
```

Memory is a Store in the process's memory, bounded by entries and bytes, dropping the least recently used value and never a lock. It is private to one process: two instances do not share it, so use it for a cache that may differ between instances and for tests, and a [`pg/cache`](./pgcache.md) or [`redis/cache`](./rediscache.md) store for one that must not. It starts no goroutine: an expired entry is dropped when it is read, written over, or reached by an eviction (and purged expired entries are not counted in `MemoryStats.Evictions`). An entry `Add` made is a lock (that is how a `Cache` takes one, for `Lock` and for `Exclusive`), whatever its key or the `Cache`'s `Prefix`. It is never dropped to make room, so it ends at its `ttl` or when it is deleted. At most `MaxEntries` locks are held apart from the values: an `Add` past that is an error (`cache: the memory store holds N locks that have not ended, its MaxEntries, so it takes no more`). Locks count against `MaxBytes` too, and an entry they leave no room for is an error (`cache: the locks the memory store holds take N of its MaxBytes of M`). A `Cache` on a `Memory` writes no note for `Set` or `Forget`. A `Set`, `Add`, or `Increment` of an entry larger than `MaxBytes` is an error: `an entry of N bytes (...) is larger than the memory store's MaxBytes of M: cache a smaller value or raise MaxBytes`.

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

`MaxEntries` is the most values held, 10,000 when zero; past it the least recently used goes. It is also, apart from them, the most locks held; past it `Add` is an error. `MaxBytes` is the most bytes held by values and locks together, counting each entry's key, value and a fixed 128 bytes of bookkeeping, 64 MiB when zero; past it the least recently used value goes, and an entry the locks leave no room for is an error. The zero value is bounded.

### `cache.MemoryStats`

```go
type MemoryStats struct {
	Entries   int
	Locks     int
	Bytes     int64
	Evictions uint64
}
```

`Entries` is how many values are held, expired ones that have not been touched included; it is at most `MaxEntries`. `Locks` is how many entries made by `Add` are held, ended ones not yet touched included; it is at most `MaxEntries` too. `Bytes` is what both count against `MaxBytes`. `Evictions` is how many live values were dropped to stay inside the limits since the store was made (expired entries purged during eviction are not counted); a rising number is a cache too small for its working set.

### `cache.DefaultMemoryEntries`

```go
const DefaultMemoryEntries = 10_000
```

DefaultMemoryEntries is the most values, and apart from them the most locks, a Memory holds when `MemoryOptions.MaxEntries` is zero.

### `cache.DefaultMemoryBytes`

```go
const DefaultMemoryBytes = 64 << 20
```

DefaultMemoryBytes is the most bytes a Memory holds when `MemoryOptions.MaxBytes` is zero.

### `cachetest.TestStore`

```go
func TestStore(t *testing.T, newStore func(t *testing.T) cache.Store)
```

TestStore checks a `cache.Store` against the contract of its doc comment, one subtest a promise, named as a sentence about behaviour. `newStore` is called once for each subtest and must return a store with no state of any earlier one. The subtests hand the store a context that carries a `bitetest.Clock` and move it, so the suite never sleeps and a store that reads its own clock fails at once. Two more hand it an app clock that runs 2 s ahead of and behind the machine's, and hold `Entry.Expires` to the app's clock. The suite lives in `bites/cache/cachetest` and not in [`bitetest`](./bitetest.md) because the interface is the module's ([ADR 0105](../adr/0105-an-application-cache-and-atomic-locks-are-a-module-over-a-store-memory-postgres-or-redis.md)).

### `cachetest.TestLock`

```go
func TestLock(t *testing.T, newStore func(t *testing.T) cache.Store)
```

TestLock holds a Store to the rule of the spec `specs/cache-lock` through `Cache.TryLock` and `Cache.Lock`: at most one instance inside its lease on a moving clock with the holder extending at random, a `Release` that never removes and an `Extend` that never extends another holder's lock, an `Extend` after the ttl that never brings the lock back, `ErrLockLost` for a lock that ended, a `Lock` that takes the lock once it is free and gives up with `ErrLocked` and its `ctx`'s error when its `ctx` ends, and a `Remember` with `Exclusive` that runs its function on one of three instances.

### `cachetest.Context`

```go
func Context(t *testing.T) (context.Context, *bitetest.Clock)
```

Context returns a context that carries an app on a new `bitetest.Clock`, which `bites.Now` reads, and the clock: a test of a Cache or a Store that moves time uses it as the suite does. The app is stopped when the test ends.

### `cache.Memory.Get`, `cache.Memory.Set`, `cache.Memory.Add`, `cache.Memory.Delete`, `cache.Memory.DeleteIf`, `cache.Memory.ExtendIf`, `cache.Memory.Increment`

```go
func (m *Memory) Get(ctx context.Context, key string) (Entry, bool, error)
func (m *Memory) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error
func (m *Memory) Add(ctx context.Context, key string, value []byte, ttl time.Duration) (bool, error)
func (m *Memory) Delete(ctx context.Context, key string) (bool, error)
func (m *Memory) DeleteIf(ctx context.Context, key string, value []byte) (bool, error)
func (m *Memory) ExtendIf(ctx context.Context, key string, value []byte, ttl time.Duration) (bool, error)
func (m *Memory) Increment(ctx context.Context, key string, delta int64, ttl time.Duration) (int64, error)
```

The seven methods of [`cache.Store`](#cachestore) on the memory store, with the behaviour the Store documents, each atomic under the store's one lock. `Get` marks the entry recently used and returns the slice the store keeps: do not change it. `Set` stores a copy of the value, and an entry too large for `MaxBytes` alone is an error.
