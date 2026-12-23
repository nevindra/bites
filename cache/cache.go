// Package cache is an application cache and atomic locks: typed values with a lifetime kept in a
// Store, a Remember that computes a missing value once per process (once across instances with
// Exclusive) and serves a stale one while it refreshes, counters, and locks that one holder at a time
// can hold across instances and extend while it works (ADR 0105).
//
// A Cache is made of a Store (NewMemory in this package, modules/pg/cache, modules/redis/cache, or
// one of your own held to cachetest.TestStore) and the limits that keep it bounded. Values are
// encoded with encoding/json, so what Remember returns on a miss is what it returns on a hit:
//
//	c := cache.New(cache.Options{Store: cache.NewMemory(cache.MemoryOptions{})})
//	user, err := c.Remember(ctx, "user:42", 5*time.Minute, func(ctx context.Context) (User, error) {
//		return loadUser(ctx, 42)
//	})
//
// Every call is a method of the Cache. The typed ones are generic methods: Remember infers its type
// from the function, Set from the value, and Get names it (c.Get[User](ctx, "user:42")). Every entry
// has a lifetime, and a ttl that is not positive is an error: nothing is cached forever by leaving a
// number out. An error is never cached; a value that means "nothing there" is, as any other.
package cache

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"math"
	mrand "math/rand/v2"
	"reflect"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/internal/coreapi"
	"github.com/nevindra/bites/internal/place"
	"github.com/nevindra/bites/internal/wire"
)

// DefaultPrefix is the prefix of every key a Cache writes when Options.Prefix is empty.
const DefaultPrefix = "bites:cache"

// DefaultMaxKeyBytes is the longest key a Cache accepts when Options.MaxKeyBytes is zero.
const DefaultMaxKeyBytes = 250

// DefaultMaxValueBytes is the largest encoded value a Cache stores when Options.MaxValueBytes is zero
// (1 MiB).
const DefaultMaxValueBytes = 1 << 20

// A background refresh that failed is tried again after refreshFirst, doubling to refreshMax, and at
// most maxRefreshFailures keys are remembered as waiting.
const (
	refreshFirst       = time.Second
	refreshMax         = 30 * time.Second
	maxRefreshFailures = DefaultMemoryEntries
)

// DefaultComputeTimeout is how long the function of a Remember may run when
// Options.ComputeTimeout is zero.
const DefaultComputeTimeout = 30 * time.Second

// maxPrefix keeps the prefix short enough that a key of MaxKeyBytes still fits a store's own limit.
const maxPrefix = 100

// ErrLocked is the error, found with errors.Is, of a lock that could not be acquired: TryLock found
// another holder, or the ctx of a Lock ended while another holder had it (the error is then the
// ctx's too).
var ErrLocked = errors.New("cache: the lock is held by another holder")

// ErrLockLost is the error, found with errors.Is, of an Extend or a Release that found the lock no
// longer its own: its ttl ended, and it was free or another holder had taken it (or, for Extend, it
// was released).
var ErrLockLost = errors.New("cache: the lock was no longer held by this holder")

// Options are the settings of New.
type Options struct {
	// Store is where the bytes are kept. Required. It is never closed by the Cache: one with a
	// lifetime (pg/cache, redis/cache) is given to app.Manage, and the first use with a context of
	// an app logs at Warn, once, when it was not.
	Store Store
	// Prefix starts every key the Cache writes, before a colon, so applications and caches that
	// share a Redis or a table do not meet. Empty means "bites:cache". At most 100 bytes, without
	// a NUL byte. Two Caches on one Store and one Prefix are one cache.
	Prefix string
	// MaxKeyBytes is the longest key a call accepts, not counting the prefix; a longer one is an
	// error, never cut or hashed in silence. Zero means 250. Negative is refused.
	MaxKeyBytes int
	// MaxValueBytes is the largest encoded value Set and Remember store; a larger one is an error
	// that says so. Zero means 1 MiB. Negative is refused.
	MaxValueBytes int
	// ComputeTimeout bounds the function of a Remember, which runs on a context that no caller can
	// cancel (see Remember). Zero means 30 seconds. Negative is refused.
	ComputeTimeout time.Duration
	// Log receives the entries Remember found unreadable and the refreshes that failed. Nil means
	// slog.Default().
	Log *slog.Logger
}

// Cache is typed values with a lifetime, counters and locks over a Store. Make one with New; the
// zero value is not usable. It is safe for concurrent use, and any number of instances may share a
// Store and a Prefix.
type Cache struct {
	o Options
	// used looks once, at the first call with a context of an app, for a Store app.Manage was not
	// given (ADR 0079).
	used coreapi.FirstUse
	mu   sync.Mutex
	in   map[string]*flight
	// ran counts the runs of this Cache that have ended, any key: a caller that saw it unchanged
	// from before its read to the start of its run knows no run of this process filled the key in
	// between, so the run does not read the Store again. Written under mu.
	ran atomic.Uint64
	// writes counts the Sets and Forgets of the keys this Cache's runs are computing, and failed
	// holds the keys whose background refresh is waiting to be tried again. Both under mu.
	writes watches
	failed map[string]failedRefresh
}

type failedRefresh struct {
	until time.Time // on the app's clock
	wait  time.Duration
}

// New returns a Cache. It connects nothing. It panics, naming the line that called it, when Store
// is nil, Prefix is too long or has a NUL byte, or a limit is negative.
//
// Values are stored as encoding/json writes them. A bites.Opt and a bites.Null are read back as
// they were, except that an Opt[Null[T]] field needs `json:",omitzero"`, or an absent one comes
// back as a present null.
func New(o Options) *Cache {
	_, file, line, _ := runtime.Caller(1)
	fail := func(format string, args ...any) {
		panic(fmt.Sprintf("cache.New: %s\n\tregistered at %s", fmt.Sprintf(format, args...), place.Of(file, line)))
	}
	if o.Store == nil {
		fail("Store is nil: give a store, such as cache.NewMemory(cache.MemoryOptions{}), or the one of modules/pg/cache or modules/redis/cache")
	}
	if o.Prefix == "" {
		o.Prefix = DefaultPrefix
	}
	if len(o.Prefix) > maxPrefix || strings.IndexByte(o.Prefix, 0) >= 0 {
		fail("Prefix %q is not usable: give at most %d bytes without a NUL byte, or leave it empty for %q", o.Prefix, maxPrefix, DefaultPrefix)
	}
	switch {
	case o.MaxKeyBytes < 0:
		fail("MaxKeyBytes is %d: give a positive number of bytes, or zero for %d", o.MaxKeyBytes, DefaultMaxKeyBytes)
	case o.MaxValueBytes < 0:
		fail("MaxValueBytes is %d: give a positive number of bytes, or zero for %d", o.MaxValueBytes, DefaultMaxValueBytes)
	case o.ComputeTimeout < 0:
		fail("ComputeTimeout is %v: give a positive duration, or zero for %v", o.ComputeTimeout, DefaultComputeTimeout)
	}
	if o.MaxKeyBytes == 0 {
		o.MaxKeyBytes = DefaultMaxKeyBytes
	}
	if o.MaxValueBytes == 0 {
		o.MaxValueBytes = DefaultMaxValueBytes
	}
	if o.ComputeTimeout == 0 {
		o.ComputeTimeout = DefaultComputeTimeout
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	return &Cache{o: o, in: map[string]*flight{}, writes: watches{}, failed: map[string]failedRefresh{}}
}

// looked holds the Store to app.Manage: New has no app to do it at Registration.
func (c *Cache) looked(ctx context.Context) { c.used.Check(ctx, c.o.Store, "cache.New: Store") }

// key checks a caller's key and returns the key the Store holds it under: values and locks live in
// namespaces of their own, so a lock never reads as a value.
func (c *Cache) key(kind, key string) (string, error) {
	switch {
	case key == "":
		return "", errors.New("cache: the key is empty: give a name such as \"user:42\"")
	case len(key) > c.o.MaxKeyBytes:
		return "", fmt.Errorf("cache: the key is %d bytes, over the limit of %d: use a shorter key, or a hash of the long part, or raise Options.MaxKeyBytes", len(key), c.o.MaxKeyBytes)
	case !utf8.ValidString(key) || strings.IndexByte(key, 0) >= 0:
		return "", fmt.Errorf("cache: the key %q is not valid text: use UTF-8 without a NUL byte", key)
	}
	return c.o.Prefix + ":" + kind + ":" + key, nil
}

func checkTTL(what string, ttl time.Duration) error {
	if ttl <= 0 {
		return fmt.Errorf("cache: %s is %v: an entry lives a positive time, so give how long it may be served, such as 5*time.Minute", what, ttl)
	}
	return nil
}

func encode[T any](c *Cache, key string, v T) ([]byte, error) {
	b, err := marshal(v)
	if err != nil {
		return nil, fmt.Errorf("cache: the value for %q cannot be encoded as JSON: %w", key, err)
	}
	if len(b) > c.o.MaxValueBytes {
		return nil, fmt.Errorf("cache: the value for %q is %d bytes encoded, over the limit of %d: cache a smaller value, or raise Options.MaxValueBytes", key, len(b), c.o.MaxValueBytes)
	}
	return b, nil
}

// Get returns the value cached under key, decoded as T, and whether there was one: a key that is
// missing or has ended is (zero, false, nil). T is named at the call, c.Get[User](ctx, "user:42"),
// since nothing else says it. A value of a struct type is stored with a tag of the shape of T (its JSON
// field names and types): an entry written by another shape of T, such as before a field was added,
// is a miss and is logged, so a new field never reads as zero from an old entry; Remember recomputes
// and overwrites it. A stored value that does not decode as T (the key holds a counter or another
// type) is an error naming the key and T, and the entry is left as it is. A Store failure is an error.
func (c *Cache) Get[T any](ctx context.Context, key string) (T, bool, error) {
	c.looked(ctx)
	var zero T
	k, err := c.key("v", key)
	if err != nil {
		return zero, false, err
	}
	e, ok, err := c.o.Store.Get(ctx, k)
	if err != nil {
		return zero, false, fmt.Errorf("cache: get %q: %w", key, err)
	}
	if !ok {
		return zero, false, nil
	}
	v, err := unmarshal[T](e.Value)
	if errors.Is(err, errShape) {
		c.o.Log.Warn("cache: an entry was written by another shape of the type Get wants, so it is a miss until it ends or is replaced",
			"key", key, "type", fmt.Sprintf("%T", v))
		return zero, false, nil
	}
	if err != nil {
		return zero, false, fmt.Errorf("cache: the entry %q does not decode as %T: %w", key, v, err)
	}
	return v, true, nil
}

// Set caches v under key for ttl, replacing what was there; T is inferred from v. The value is
// encoded as JSON; one that cannot be, or whose encoding is over MaxValueBytes, is an error and
// nothing is stored. A ttl that is not positive is an error. A Remember that is computing the key
// when Set is called does not put its value over v, on this instance or another: its callers get
// what its function returned, and the cache holds v or, when another instance's run stored in
// between, nothing. Call it after the write has committed. A Set of a Store other than Memory is
// two round trips, the first one a note that Remember reads.
func (c *Cache) Set[T any](ctx context.Context, key string, v T, ttl time.Duration) error {
	c.looked(ctx)
	k, err := c.key("v", key)
	if err != nil {
		return err
	}
	if err := checkTTL("ttl", ttl); err != nil {
		return err
	}
	b, err := encode(c, key, v)
	if err != nil {
		return err
	}
	if err := c.write(ctx, k, key, func() error { return c.o.Store.Set(ctx, k, b, ttl) }); err != nil {
		return fmt.Errorf("cache: set %q: %w", key, err)
	}
	return nil
}

// Forget removes the value or counter under key and says whether there was one. Forgetting what is
// not there is (false, nil). A Remember that is computing the key when Forget is called does not
// keep its value, on this instance or another, since it may have read what the write replaced: its
// callers get what its function returned and the next call computes again. So call it after the
// write has committed. A Forget of a Store other than Memory is two round trips, the first one a
// note that Remember reads, kept for twice ComputeTimeout plus a second.
func (c *Cache) Forget(ctx context.Context, key string) (bool, error) {
	c.looked(ctx)
	k, err := c.key("v", key)
	if err != nil {
		return false, err
	}
	var had bool
	if err := c.write(ctx, k, key, func() (err error) {
		had, err = c.o.Store.Delete(ctx, k)
		return err
	}); err != nil {
		return false, fmt.Errorf("cache: forget %q: %w", key, err)
	}
	return had, nil
}

// write makes a change to the value under the store key k and keeps a Remember that is computing it
// from storing over the change. The runs of this Cache are told first, so one that stores after the
// change sees it. A Memory counts its own writes; a Store that other instances share is first given
// a note, a token no earlier write left, which a run reads before it computes and after it stores.
// Once the change is made, a run in flight is detached, so a caller that comes after does not join
// it.
func (c *Cache) write(ctx context.Context, k, key string, change func() error) error {
	c.mu.Lock()
	c.writes.wrote(k)
	delete(c.failed, k)
	c.mu.Unlock()
	if _, private := c.o.Store.(*Memory); !private {
		if err := c.o.Store.Set(ctx, c.noteKey(key), []byte(rand.Text()), add(twice(c.o.ComputeTimeout), time.Second)); err != nil {
			return err
		}
	}
	if err := change(); err != nil {
		return err
	}
	c.mu.Lock()
	delete(c.in, k)
	c.mu.Unlock()
	return nil
}

// add and twice stop at the longest duration: a sum that wraps would end a context at once, and
// would give a note that must outlive a run one that lives a second.
func add(a, b time.Duration) time.Duration {
	if a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

func twice(d time.Duration) time.Duration { return add(d, d) }

// noteKey is the store key of the note of a key that c.key has accepted.
func (c *Cache) noteKey(key string) string { return c.o.Prefix + ":t:" + key }

// Increment adds delta (negative to decrement) to the counter under key and returns the new
// number, atomically across every instance that shares the Store. A key with no counter starts at
// zero and lives ttl from now; a counter that exists keeps the end it had, so ttl is the window
// that opens at the first increment and is not pushed away by the next ones. Read a counter with
// Get[int64]; a key that holds a value that is not an integer is an error.
func (c *Cache) Increment(ctx context.Context, key string, delta int64, ttl time.Duration) (int64, error) {
	c.looked(ctx)
	k, err := c.key("v", key)
	if err != nil {
		return 0, err
	}
	if err := checkTTL("ttl", ttl); err != nil {
		return 0, err
	}
	n, err := c.o.Store.Increment(ctx, k, delta, ttl)
	if err != nil {
		return 0, fmt.Errorf("cache: increment %q: %w", key, err)
	}
	return n, nil
}

// RememberOption changes what Remember does: StaleFor, Exclusive, or both.
type RememberOption func(*rememberOptions)

type rememberOptions struct {
	stale     time.Duration
	exclusive bool
}

// StaleFor lets Remember serve a value that has outlived its ttl for up to d longer while one
// refresh runs in the background: the caller that finds it gets it at once, and the next ones get the
// new value. The entry is kept for ttl plus d. Give every call for one key the same d: a Get, or a
// Remember without StaleFor, treats the stale window as live time. A negative d is an error.
func StaleFor(d time.Duration) RememberOption { return func(o *rememberOptions) { o.stale = d } }

// Exclusive makes a miss run the function on one instance at a time across every instance that
// shares the Store, not only once per process: the run first takes a lock on the key in the Store
// (the Cache.Lock of the same key is a different lock), for Options.ComputeTimeout, and gives it back
// when the value is stored. An instance that finds the lock held does not run the function: it looks
// for the value in the Store, every 10 ms growing to 250 ms, and returns it once it is there, or
// takes the lock itself if the holder gave it back without a value (its function failed) or its
// lock ended. The wait is the context's, as for Cache.Lock and as for any Remember: a caller whose
// ctx ends first gets the ctx's error and the function has not run on its account. The run is
// bounded all the same, since no caller can cancel it: the holder's lock ends ComputeTimeout after
// it was taken and then this instance takes it, so a holder that never lets go cannot keep it
// polling, and a run that ends at that bound returns an error that satisfies ErrLocked and the
// ctx's error. Exclusive promises that the function never runs beside another instance's run, so
// it is never run without the lock.
//
// Use it for a function that must not run twice at once (a costly report, an upstream with a quota);
// it costs a round trip to the Store for the lock on every miss. The lock lasts ComputeTimeout, which
// also bounds the function's context, so a function that returns when its context ends never runs
// past the lock; one that ignores its context may, and the release then logs that the lock was lost.
// Give every call for one key the same options.
func Exclusive() RememberOption {
	return func(o *rememberOptions) { o.exclusive = true }
}

// Remember is a generic method of a Cache, called c.Remember(ctx, key, ttl, fn) and not a package
// function: it returns the value cached under key, or computes it with fn, caches it for ttl and
// returns it; T is inferred from fn. fn is run once per key at a time in this process, however many
// callers miss at once: the others wait for that run and get its value. Across instances every one
// that misses runs it once, unless the call gives Exclusive, which runs it on one instance at a time.
//
// fn runs on a context that keeps the values of the caller's (the app's clock, a trace) and that no
// caller can cancel, bounded by Options.ComputeTimeout, so a client that disconnects does not fail
// the callers waiting on its run; each caller waits only until its own ctx ends and then gets the
// ctx's error. A panic in fn, and a fn that ends its goroutine (runtime.Goexit, as t.FailNow does),
// is an error returned to the callers and logged, never a crash. An error from fn is returned to the callers waiting for it and is not cached, so the next
// call runs fn again. A value that means "nothing" (a nil pointer, a struct with Found false) is a
// value, and is cached.
//
// The result of a miss is what the cache holds, decoded: the same as a later hit returns, never a
// value that shares memory with another caller. An entry that cannot be read (the type changed
// since it was written) is logged and replaced. A Set or a Forget of the key made while fn runs
// wins: the value fn returns goes to its callers and is not kept.
//
// With StaleFor, a value past its ttl and inside the stale window is returned at once and refreshed
// once in the background. A refresh that fails is logged and the stale value is served until its
// window ends; the next one waits 1 s, doubling to 30 s, each wait up to a quarter shorter, so a
// source that is down is not asked at the rate of the hits. A ttl and a StaleFor whose sum is over
// the longest time.Duration are an error.
func (c *Cache) Remember[T any](ctx context.Context, key string, ttl time.Duration, fn func(ctx context.Context) (T, error), opts ...RememberOption) (T, error) {
	c.looked(ctx)
	var zero T
	k, err := c.key("v", key)
	if err != nil {
		return zero, err
	}
	if err := checkTTL("ttl", ttl); err != nil {
		return zero, err
	}
	var ro rememberOptions
	for _, o := range opts {
		o(&ro)
	}
	if ro.stale < 0 {
		return zero, fmt.Errorf("cache: StaleFor is %v: give a positive duration, or leave StaleFor out", ro.stale)
	}
	if ro.stale > math.MaxInt64-ttl {
		return zero, fmt.Errorf("cache: ttl %v plus StaleFor %v is longer than a time.Duration holds, so the entry could not be kept: give a shorter ttl or StaleFor, such as 24*time.Hour", ttl, ro.stale)
	}
	if fn == nil {
		return zero, errors.New("cache: Remember was given a nil function: give the function that computes the value")
	}
	// The job is made only for a run: a fresh hit costs no closure. ran is taken before the read: a
	// run that ended after it was loaded may have filled the key since.
	ran := c.ran.Load()
	newJob := func() *job {
		return &job{
			k: k, key: key, ttl: ttl, ro: ro, ran: ran,
			fn:    func(ctx context.Context) ([]byte, error) { return compute(ctx, fn) },
			valid: func(b []byte) bool { _, err := unmarshal[T](b); return err == nil },
		}
	}
	read, found, fresh, err := c.read(ctx, k, key, ro.stale)
	if err != nil {
		return zero, err
	}
	if found {
		if v, err := unmarshal[T](read); err == nil {
			if !fresh {
				c.refresh(ctx, newJob())
			}
			return v, nil
		} else {
			c.o.Log.Warn("cache: an entry does not decode as the type Remember wants, so it is recomputed and replaced",
				"key", key, "type", fmt.Sprintf("%T", zero), "err", err)
		}
	}
	b, err := c.wait(ctx, newJob())
	if err != nil {
		return zero, err
	}
	v, err := unmarshal[T](b)
	if err != nil {
		return zero, fmt.Errorf("cache: the value computed for %q does not decode as %T: %w", key, v, err)
	}
	return v, nil
}

// job is what a run of Remember needs: the store key and the caller's, the ttl and the options, the
// function (encoding its value) and the check that stored bytes decode as the caller's type.
type job struct {
	k, key string
	ttl    time.Duration
	ro     rememberOptions
	fn     func(context.Context) ([]byte, error)
	valid  func([]byte) bool
	// ran is Cache.ran before the caller read the Store, and reread is set by start when a run
	// ended since: only then may the Store hold a value this process stored after the caller's
	// miss, and the run reads it again before it computes.
	ran        uint64
	reread     bool
	background bool
	// unstored is set when the value was computed and the Store did not take it, which for a
	// background refresh is a failure like the function's.
	unstored bool
}

// compute runs fn and encodes its value; a panic is its error.
func compute[T any](ctx context.Context, fn func(ctx context.Context) (T, error)) (b []byte, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = &panicError{v: r, stack: debug.Stack()}
		}
	}()
	v, err := fn(ctx)
	if err != nil {
		return nil, err
	}
	return marshal(v)
}

type panicError struct {
	v     any
	stack []byte
}

func (p *panicError) Error() string {
	return fmt.Sprintf("cache: the function given to Remember panicked: %v (the stack is in the log)", p.v)
}

// read gets the entry under the store key k: its bytes, whether there is a live one, and whether it
// is fresh (more than stale from its end).
func (c *Cache) read(ctx context.Context, k, key string, stale time.Duration) (b []byte, found, fresh bool, err error) {
	e, ok, err := c.o.Store.Get(ctx, k)
	if err != nil {
		return nil, false, false, fmt.Errorf("cache: get %q: %w", key, err)
	}
	if !ok {
		return nil, false, false, nil
	}
	return e.Value, true, e.Expires.Sub(bites.Now(ctx)) > stale, nil
}

// stored returns the fresh entry of j that decodes as the caller's type, if the Store has one.
func (c *Cache) stored(ctx context.Context, j *job) ([]byte, bool, error) {
	b, found, fresh, err := c.read(ctx, j.k, j.key, j.ro.stale)
	if err != nil {
		return nil, false, err
	}
	return b, found && fresh && j.valid(b), nil
}

// flight is one run of a function for a key; callers wait on done.
type flight struct {
	done chan struct{}
	b    []byte
	err  error
}

// errGoexit is the error of a function that ended the goroutine it ran on.
var errGoexit = errors.New("cache: the function given to Remember ended its goroutine without returning (runtime.Goexit, as t.FailNow and require do): return an error instead")

// start returns the run in progress for j's key (and false), or begins one (and true): a goroutine
// that, on a context no caller can cancel, runs fn, stores what it returned and publishes the
// result. It looks once more at the store first only when a run of this Cache ended after the
// caller's read (that run may have filled the key while this caller was between its miss and here);
// otherwise the caller's miss is as recent as a second read would be, give or take a write of
// another instance, which a second read could miss just as well, so the miss costs one read. The run is bounded by ComputeTimeout, and with Exclusive by twice that: up to
// ComputeTimeout for the holder's lock to end, and up to ComputeTimeout for its own run. A
// background run of a key whose last refresh failed is not started until its wait has passed.
func (c *Cache) start(ctx context.Context, j *job) (*flight, bool) {
	c.mu.Lock()
	if f, ok := c.in[j.k]; ok {
		c.mu.Unlock()
		return f, false
	}
	if j.background && bites.Now(ctx).Before(c.failed[j.k].until) {
		c.mu.Unlock()
		return nil, false
	}
	f := &flight{done: make(chan struct{})}
	c.in[j.k] = f
	j.reread = c.ran.Load() != j.ran
	c.mu.Unlock()
	runCtx := context.WithoutCancel(ctx)
	go func() {
		bound := c.o.ComputeTimeout
		if j.ro.exclusive {
			bound = twice(bound)
		}
		runCtx, cancel := context.WithTimeout(runCtx, bound)
		defer cancel()
		returned := false
		// Deferred, so a fn that calls runtime.Goexit still ends the flight.
		defer func() {
			if !returned {
				f.err = errGoexit
				c.o.Log.Error("cache: the function given to Remember ended its goroutine without returning", "key", j.key)
			}
			c.end(runCtx, j, f)
		}()
		f.b, f.err = c.run(runCtx, j)
		returned = true
	}()
	return f, true
}

// end publishes the result of the run f of j.
func (c *Cache) end(ctx context.Context, j *job, f *flight) {
	var wait time.Duration
	c.mu.Lock()
	if c.in[j.k] == f {
		delete(c.in, j.k)
	}
	c.ran.Add(1)
	switch {
	case errors.Is(f.err, errRefreshHeld): // nothing ran here
	case f.err == nil && !j.unstored:
		delete(c.failed, j.k)
	case j.background:
		wait = c.backOff(bites.Now(ctx), j.k)
	}
	c.mu.Unlock()
	close(f.done)
	if wait > 0 && f.err != nil {
		c.o.Log.Warn("cache: refreshing a stale entry failed; the stale value is served until its window ends", "key", j.key, "err", f.err, "next_try_in", wait)
	}
}

// backOff notes that the refresh of k failed and returns how long the next one waits. The caller
// holds mu.
func (c *Cache) backOff(now time.Time, k string) time.Duration {
	f, ok := c.failed[k]
	if !ok && len(c.failed) >= maxRefreshFailures {
		for other := range c.failed { // any one: it is only tried again sooner
			delete(c.failed, other)
			break
		}
	}
	f.wait = min(max(2*f.wait, refreshFirst), refreshMax)
	wait := f.wait - mrand.N(f.wait/4)
	f.until = now.Add(wait)
	c.failed[k] = f
	return wait
}

func (c *Cache) run(ctx context.Context, j *job) ([]byte, error) {
	if j.reread {
		if b, ok, err := c.stored(ctx, j); err != nil {
			return nil, err
		} else if ok {
			return b, nil
		}
	}
	if j.ro.exclusive {
		return c.runExclusive(ctx, j)
	}
	return c.fill(ctx, ctx, j)
}

// fill runs the function on fnCtx and stores its value on ctx, unless the key was written (Set or
// Forget) while the function ran: the function may have read what that write replaced.
func (c *Cache) fill(ctx, fnCtx context.Context, j *job) ([]byte, error) {
	// The writes are counted from before the function runs, so from before it reads anything.
	mem, _ := c.o.Store.(*Memory)
	var (
		w    *watched
		seen uint64
		note []byte
	)
	if mem != nil {
		w, seen = mem.watch(j.k)
		defer mem.unwatch(j.k, w)
	} else {
		c.mu.Lock()
		w, seen = c.writes.open(j.k)
		c.mu.Unlock()
		defer func() {
			c.mu.Lock()
			c.writes.close(j.k, w)
			c.mu.Unlock()
		}()
		e, ok, err := c.o.Store.Get(ctx, c.noteKey(j.key))
		if err != nil {
			return nil, fmt.Errorf("cache: get %q: %w", j.key, err)
		}
		if ok {
			note = e.Value
		}
	}
	b, err := j.fn(fnCtx)
	if err != nil {
		var p *panicError
		if errors.As(err, &p) {
			c.o.Log.Error("cache: the function given to Remember panicked", "key", j.key, "panic", fmt.Sprint(p.v), "stack", string(p.stack))
		}
		return nil, err
	}
	if len(b) > c.o.MaxValueBytes {
		return nil, fmt.Errorf("cache: the value computed for %q is %d bytes encoded, over the limit of %d: cache a smaller value, or raise Options.MaxValueBytes", j.key, len(b), c.o.MaxValueBytes)
	}
	var kept bool
	switch {
	case mem != nil:
		kept, err = mem.setUnwritten(ctx, j.k, b, j.ttl+j.ro.stale, w, seen)
	case !c.wroteSince(w, seen):
		if err = c.o.Store.Set(ctx, j.k, b, j.ttl+j.ro.stale); err == nil {
			kept = c.keptAfterStore(ctx, j, b, note, w, seen)
		}
	}
	switch {
	case err != nil:
		// The value is computed and the caller is owed it: only the next caller pays for the failure.
		j.unstored = true
		c.o.Log.Warn("cache: the value was computed but could not be stored, so it is returned and not cached", "key", j.key, "err", err)
	case !kept:
		c.o.Log.Info("cache: the key was set or forgotten while its value was being computed, so the computed value is not kept and only its callers got it", "key", j.key)
	}
	return b, nil
}

func (c *Cache) wroteSince(w *watched, seen uint64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return w.writes != seen
}

// keptAfterStore removes the value b a run just stored when the key was written while the run was in
// flight, by this Cache (counted in w) or by another instance (which changed the note), and says
// whether b stayed. It removes b only, never a value another caller stored after it.
func (c *Cache) keptAfterStore(ctx context.Context, j *job, b, note []byte, w *watched, seen uint64) bool {
	cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if !c.wroteSince(w, seen) {
		e, ok, err := c.o.Store.Get(cleanCtx, c.noteKey(j.key))
		if err != nil {
			c.o.Log.Warn("cache: could not check whether the key was set or forgotten while its value was computed", "key", j.key, "err", err)
			return true
		}
		if !ok || bytes.Equal(e.Value, note) {
			return true
		}
	}
	if _, err := c.o.Store.DeleteIf(cleanCtx, j.k, b); err != nil {
		c.o.Log.Warn("cache: the key was set or forgotten while its value was computed, and the value could not be removed", "key", j.key, "err", err)
		return true
	}
	return false
}

// errRefreshHeld marks a background Exclusive refresh that stepped aside because another instance
// already holds the refresh lock.
var errRefreshHeld = errors.New("cache: another instance holds the exclusive refresh lock")

// runExclusive is the run of a Remember with Exclusive: it runs the function only while it holds the
// key's lock in the Store, and otherwise waits for the value the holder stores. ctx is the run's,
// bounded by start, so the wait ends when the holder's lock has.
func (c *Cache) runExclusive(ctx context.Context, j *job) ([]byte, error) {
	delay := pollFirst
	for {
		// The function's deadline is set before the lock is taken, so the lock, which ends
		// ComputeTimeout after the Store's now, never ends before the function's context does.
		fnCtx, cancel := context.WithTimeout(ctx, c.o.ComputeTimeout)
		l, err := c.acquire(ctx, "r", j.key, c.o.ComputeTimeout, false)
		if err == nil {
			b, err := c.holding(ctx, fnCtx, j, l)
			cancel()
			return b, err
		}
		cancel()
		if !errors.Is(err, ErrLocked) {
			return nil, fmt.Errorf("cache: remember %q with Exclusive: %w", j.key, err)
		}
		if j.background {
			return nil, errRefreshHeld
		}
		t := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil, fmt.Errorf("cache: the value of %q is being computed on another instance (Exclusive) and was not stored before the wait ended, so the function was not run here: %w: %w", j.key, ErrLocked, ctx.Err())
		case <-t.C:
		}
		delay = min(delay*2, pollMax)
		if b, ok, err := c.stored(ctx, j); err != nil {
			return nil, err
		} else if ok {
			return b, nil
		}
	}
}

// holding runs the function under the lock l and gives the lock back: it looks at the Store once
// more first, since the holder before it may have stored the value just before it released.
func (c *Cache) holding(ctx, fnCtx context.Context, j *job, l *Lock) ([]byte, error) {
	defer func() {
		if err := l.Release(context.WithoutCancel(ctx)); err != nil {
			c.o.Log.Warn("cache: the lock of a Remember with Exclusive was lost before it was released: the function ran past ComputeTimeout, and may have run beside another instance's", "key", j.key, "err", err)
		}
	}()
	if b, ok, err := c.stored(ctx, j); err != nil {
		return nil, err
	} else if ok {
		return b, nil
	}
	return c.fill(ctx, fnCtx, j)
}

// wait joins the run for j's key and returns its result, or the ctx's error when ctx ends first (the
// run goes on and fills the cache).
func (c *Cache) wait(ctx context.Context, j *job) ([]byte, error) {
	for {
		f, _ := c.start(ctx, j)
		select {
		case <-f.done:
			if errors.Is(f.err, errRefreshHeld) {
				continue
			}
			return f.b, f.err
		case <-ctx.Done():
			return nil, fmt.Errorf("cache: waiting for the value of %q: %w", j.key, ctx.Err())
		}
	}
}

// refresh starts the background refresh of a stale entry, unless one is running or the last one
// failed too recently; its failure is logged by end.
func (c *Cache) refresh(ctx context.Context, j *job) {
	j.background = true
	c.start(ctx, j)
}

// errShape is the error of a stored value tagged with another shape of the type asked for.
var errShape = errors.New("cache: the entry was written by another shape of the type")

// shapes holds the tag of each type: a reflect.Type to its string, "" for a type with no struct.
var shapes sync.Map

// shapeTag is "~" and 16 hex digits of a hash of the JSON shape of T (field names, options and
// types, through slices, maps and pointers) when T holds a struct, and "" for a number, a string or a
// collection of them. JSON never starts with "~", and a counter is a number, so a tag can precede a
// value without a counter or a scalar ever carrying one.
func shapeTag[T any]() string {
	t := reflect.TypeFor[T]()
	if s, ok := shapes.Load(t); ok {
		return s.(string)
	}
	var sb strings.Builder
	tag := ""
	if writeShape(&sb, t, map[reflect.Type]bool{}) {
		h := fnv.New64a()
		h.Write([]byte(sb.String()))
		tag = fmt.Sprintf("~%016x~", h.Sum64())
	}
	shapes.Store(t, tag)
	return tag
}

var (
	jsonMarshaler = reflect.TypeFor[json.Marshaler]()
	textMarshaler = reflect.TypeFor[encoding.TextMarshaler]()
)

// writeShape writes the shape of t to sb and says whether a struct was met.
func writeShape(sb *strings.Builder, t reflect.Type, seen map[reflect.Type]bool) bool {
	// An Opt and a Null have JSON methods, and their shape is the shape of the value they hold.
	if k, elem, _, _ := wire.PresenceOf(t); k != wire.None {
		sb.WriteString(k.String() + "[")
		writeShape(sb, elem, seen)
		sb.WriteString("]")
		return true
	}
	pt := reflect.PointerTo(t)
	if t.Implements(jsonMarshaler) || pt.Implements(jsonMarshaler) || t.Implements(textMarshaler) || pt.Implements(textMarshaler) {
		sb.WriteString("custom:" + t.String() + ";")
		return false
	}
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array:
		sb.WriteString(t.Kind().String() + "[")
		r := writeShape(sb, t.Elem(), seen)
		sb.WriteString("]")
		return r
	case reflect.Map:
		sb.WriteString("map[")
		kStruct := writeShape(sb, t.Key(), seen)
		if t.Key().PkgPath() != "" {
			sb.WriteString("(" + t.Key().PkgPath() + "." + t.Key().Name() + ")")
		}
		sb.WriteString("]")
		eStruct := writeShape(sb, t.Elem(), seen)
		return kStruct || eStruct
	case reflect.Interface:
		sb.WriteString("any;")
		return false
	case reflect.Struct:
		if seen[t] {
			sb.WriteString("recursive:" + t.String() + ";")
			return true
		}
		seen[t] = true
		sb.WriteString("{")
		for i := range t.NumField() {
			f := t.Field(i)
			if !f.IsExported() && !f.Anonymous {
				continue
			}
			tag := f.Tag.Get("json")
			if tag == "-" {
				continue
			}
			name, opts, _ := strings.Cut(tag, ",")
			if name == "" {
				name = f.Name
			}
			sb.WriteString(name + "," + opts + ":")
			writeShape(sb, f.Type, seen)
			sb.WriteString(";")
		}
		sb.WriteString("}")
		delete(seen, t)
		return true
	default:
		sb.WriteString(t.Kind().String() + ";")
		return false
	}
}

// marshal encodes v as JSON, after its shape tag when its type has one.
func marshal[T any](v T) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	tag := shapeTag[T]()
	if tag == "" {
		return b, nil
	}
	return append([]byte(tag), b...), nil
}

// unmarshal decodes b as T. A b that carries a tag and a T that has another is an error satisfying
// errors.Is(err, errShape). An untagged b that decodes as a tagged T (such as JSON written before
// shape tags or through map[string]any) is also errShape, while an untagged b that does not decode
// as T (a counter or scalar read as a struct) returns the JSON decode error.
func unmarshal[T any](b []byte) (T, error) {
	var v T
	have := ""
	if len(b) >= 18 && b[0] == '~' && b[17] == '~' {
		have, b = string(b[:18]), b[18:]
	}
	want := shapeTag[T]()
	if want != "" && have != "" && want != have {
		return v, errShape
	}
	err := json.Unmarshal(b, &v)
	if err != nil {
		return v, err
	}
	if want != "" && have == "" {
		var zero T
		return zero, errShape
	}
	return v, nil
}
