// Package cache is an application cache and atomic locks: typed values with a lifetime kept in a
// Store, a Remember that computes a missing value once per process and serves a stale one while it
// refreshes, counters, and locks that one holder at a time can hold across instances (ADR 0105).
//
// A Cache is made of a Store (NewMemory in this package, modules/pgcache, modules/rediscache, or
// one of your own held to cachetest.TestStore) and the limits that keep it bounded. Values are
// encoded with encoding/json, so what Remember returns on a miss is what it returns on a hit:
//
//	c := cache.New(cache.Options{Store: cache.NewMemory(cache.MemoryOptions{})})
//	user, err := cache.Remember(ctx, c, "user:42", 5*time.Minute, func(ctx context.Context) (User, error) {
//		return loadUser(ctx, 42)
//	})
//
// Go does not allow a method to have a type parameter of its own, so what is typed is a function
// (Get, Set, Remember) and what is not is a method (Forget, Increment, Lock). Every entry has a
// lifetime, and a ttl that is not positive is an error: nothing is cached forever by leaving a
// number out. An error is never cached; a value that means "nothing there" is, as any other.
package cache

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nevindra/bites"
)

// DefaultPrefix is the prefix of every key a Cache writes when Options.Prefix is empty.
const DefaultPrefix = "bites:cache"

// DefaultMaxKeyBytes is the longest key a Cache accepts when Options.MaxKeyBytes is zero.
const DefaultMaxKeyBytes = 250

// DefaultMaxValueBytes is the largest encoded value a Cache stores when Options.MaxValueBytes is zero
// (1 MiB).
const DefaultMaxValueBytes = 1 << 20

// DefaultComputeTimeout is how long the function of a Remember may run when
// Options.ComputeTimeout is zero.
const DefaultComputeTimeout = 30 * time.Second

// maxPrefix keeps the prefix short enough that a key of MaxKeyBytes still fits a store's own limit.
const maxPrefix = 100

// ErrLocked is the error, found with errors.Is, of a Lock that could not be acquired: another
// holder has it and the wait ended.
var ErrLocked = errors.New("cache: the lock is held by another holder")

// ErrLockLost is the error, found with errors.Is, of a Release that found the lock no longer its
// own: its ttl ended, and it was free or another holder had taken it.
var ErrLockLost = errors.New("cache: the lock was no longer held by this holder")

// Options are the settings of New.
type Options struct {
	// Store is where the bytes are kept. Required. It is never closed by the Cache.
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
	o  Options
	mu sync.Mutex
	in map[string]*flight
}

// New returns a Cache. It connects nothing. It panics, naming the line that called it, when Store
// is nil, Prefix is too long or has a NUL byte, or a limit is negative.
func New(o Options) *Cache {
	_, file, line, _ := runtime.Caller(1)
	fail := func(format string, args ...any) {
		panic(fmt.Sprintf("cache.New: %s\n\tregistered at %s:%d", fmt.Sprintf(format, args...), filepath.Base(file), line))
	}
	if o.Store == nil {
		fail("Store is nil: give a store, such as cache.NewMemory(cache.MemoryOptions{}), or the one of modules/pgcache or modules/rediscache")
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
	return &Cache{o: o, in: map[string]*flight{}}
}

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

func (c *Cache) encode(key string, v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("cache: the value for %q cannot be encoded as JSON: %w", key, err)
	}
	if len(b) > c.o.MaxValueBytes {
		return nil, fmt.Errorf("cache: the value for %q is %d bytes encoded, over the limit of %d: cache a smaller value, or raise Options.MaxValueBytes", key, len(b), c.o.MaxValueBytes)
	}
	return b, nil
}

// Get returns the value cached under key, decoded as T, and whether there was one: a key that is
// missing or has ended is (zero, false, nil). A stored value that does not decode as T (the type
// changed since it was written, or the key holds a counter or another type) is an error naming the
// key and T, and the entry is left as it is; Remember treats the same entry as a miss and
// overwrites it. A Store failure is an error.
func Get[T any](ctx context.Context, c *Cache, key string) (T, bool, error) {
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
	var v T
	if err := json.Unmarshal(e.Value, &v); err != nil {
		return zero, false, fmt.Errorf("cache: the entry %q does not decode as %T: %w", key, v, err)
	}
	return v, true, nil
}

// Set caches v under key for ttl, replacing what was there. The value is encoded as JSON; one that
// cannot be, or whose encoding is over MaxValueBytes, is an error and nothing is stored. A ttl that
// is not positive is an error.
func Set[T any](ctx context.Context, c *Cache, key string, v T, ttl time.Duration) error {
	k, err := c.key("v", key)
	if err != nil {
		return err
	}
	if err := checkTTL("ttl", ttl); err != nil {
		return err
	}
	b, err := c.encode(key, v)
	if err != nil {
		return err
	}
	if err := c.o.Store.Set(ctx, k, b, ttl); err != nil {
		return fmt.Errorf("cache: set %q: %w", key, err)
	}
	return nil
}

// Forget removes the value or counter under key and says whether there was one. Forgetting what is
// not there is (false, nil).
func (c *Cache) Forget(ctx context.Context, key string) (bool, error) {
	k, err := c.key("v", key)
	if err != nil {
		return false, err
	}
	ok, err := c.o.Store.Delete(ctx, k)
	if err != nil {
		return false, fmt.Errorf("cache: forget %q: %w", key, err)
	}
	return ok, nil
}

// Increment adds delta (negative to decrement) to the counter under key and returns the new
// number, atomically across every instance that shares the Store. A key with no counter starts at
// zero and lives ttl from now; a counter that exists keeps the end it had, so ttl is the window
// that opens at the first increment and is not pushed away by the next ones. Read a counter with
// Get[int64]; a key that holds a value that is not an integer is an error.
func (c *Cache) Increment(ctx context.Context, key string, delta int64, ttl time.Duration) (int64, error) {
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

// RememberOption changes what Remember does.
type RememberOption func(*rememberOptions)

type rememberOptions struct{ stale time.Duration }

// StaleFor lets Remember serve a value that has outlived its ttl for up to d longer while one
// refresh runs in the background: the caller that finds it gets it at once, and the next ones get the
// new value. The entry is kept for ttl plus d. Give every call for one key the same d: a Get, or a
// Remember without StaleFor, treats the stale window as live time. A negative d is an error.
func StaleFor(d time.Duration) RememberOption { return func(o *rememberOptions) { o.stale = d } }

// Remember returns the value cached under key, or computes it with fn, caches it for ttl and
// returns it. fn is run once per key at a time in this process, however many callers miss at once:
// the others wait for that run and get its value (across instances every one that misses runs it
// once; use a Lock around Remember when fn must not run on two instances at once).
//
// fn runs on a context that keeps the values of the caller's (the app's clock, a trace) and that no
// caller can cancel, bounded by Options.ComputeTimeout, so a client that disconnects does not fail
// the callers waiting on its run; each caller waits only until its own ctx ends and then gets the
// ctx's error. A panic in fn is an error returned to the callers and logged with its stack, never a
// crash. An error from fn is returned to the callers waiting for it and is not cached, so the next
// call runs fn again. A value that means "nothing" (a nil pointer, a struct with Found false) is a
// value, and is cached.
//
// The result of a miss is what the cache holds, decoded: the same as a later hit returns, never a
// value that shares memory with another caller. An entry that cannot be read (the type changed
// since it was written) is logged and replaced. With StaleFor, a value past its ttl and inside the
// stale window is returned at once and refreshed once in the background; a failed refresh is
// logged and the stale value is served until its window ends.
func Remember[T any](ctx context.Context, c *Cache, key string, ttl time.Duration, fn func(ctx context.Context) (T, error), opts ...RememberOption) (T, error) {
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
	if fn == nil {
		return zero, errors.New("cache: Remember was given a nil function: give the function that computes the value")
	}
	valid := func(b []byte) bool { var v T; return json.Unmarshal(b, &v) == nil }
	read, found, fresh, err := c.read(ctx, k, key, ro.stale)
	if err != nil {
		return zero, err
	}
	if found {
		var v T
		if err := json.Unmarshal(read, &v); err == nil {
			if !fresh {
				c.refresh(ctx, k, key, ttl, ro.stale, func(ctx context.Context) ([]byte, error) { return compute(ctx, fn) }, valid)
			}
			return v, nil
		} else {
			c.o.Log.Warn("cache: an entry does not decode as the type Remember wants, so it is recomputed and replaced",
				"key", key, "type", fmt.Sprintf("%T", v), "err", err)
		}
	}
	b, err := c.wait(ctx, k, key, ttl, ro.stale, func(ctx context.Context) ([]byte, error) { return compute(ctx, fn) }, valid)
	if err != nil {
		return zero, err
	}
	var v T
	if err := json.Unmarshal(b, &v); err != nil {
		return zero, fmt.Errorf("cache: the value computed for %q does not decode as %T: %w", key, v, err)
	}
	return v, nil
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
	return json.Marshal(v)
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

// flight is one run of a function for a key; callers wait on done.
type flight struct {
	done chan struct{}
	b    []byte
	err  error
}

// start returns the run in progress for k (and false), or begins one (and true): a goroutine that, on a context no caller
// can cancel, looks once more at the store (another caller or instance may have filled it while this
// one was queued), runs fn, stores what it returned and publishes the result.
func (c *Cache) start(ctx context.Context, k, key string, ttl, stale time.Duration, fn func(context.Context) ([]byte, error), valid func([]byte) bool) (*flight, bool) {
	c.mu.Lock()
	if f, ok := c.in[k]; ok {
		c.mu.Unlock()
		return f, false
	}
	f := &flight{done: make(chan struct{})}
	c.in[k] = f
	c.mu.Unlock()
	runCtx := context.WithoutCancel(ctx)
	go func() {
		runCtx, cancel := context.WithTimeout(runCtx, c.o.ComputeTimeout)
		defer cancel()
		f.b, f.err = c.run(runCtx, k, key, ttl, stale, fn, valid)
		c.mu.Lock()
		delete(c.in, k)
		c.mu.Unlock()
		close(f.done)
	}()
	return f, true
}

func (c *Cache) run(ctx context.Context, k, key string, ttl, stale time.Duration, fn func(context.Context) ([]byte, error), valid func([]byte) bool) ([]byte, error) {
	if b, found, fresh, err := c.read(ctx, k, key, stale); err == nil && found && fresh && valid(b) {
		return b, nil
	}
	b, err := fn(ctx)
	if err != nil {
		var p *panicError
		if errors.As(err, &p) {
			c.o.Log.Error("cache: the function given to Remember panicked", "key", key, "panic", fmt.Sprint(p.v), "stack", string(p.stack))
		}
		return nil, err
	}
	if len(b) > c.o.MaxValueBytes {
		return nil, fmt.Errorf("cache: the value computed for %q is %d bytes encoded, over the limit of %d: cache a smaller value, or raise Options.MaxValueBytes", key, len(b), c.o.MaxValueBytes)
	}
	if err := c.o.Store.Set(ctx, k, b, ttl+stale); err != nil {
		return nil, fmt.Errorf("cache: set %q: %w", key, err)
	}
	return b, nil
}

// wait joins the run for k and returns its result, or the ctx's error when ctx ends first (the run
// goes on and fills the cache).
func (c *Cache) wait(ctx context.Context, k, key string, ttl, stale time.Duration, fn func(context.Context) ([]byte, error), valid func([]byte) bool) ([]byte, error) {
	f, _ := c.start(ctx, k, key, ttl, stale, fn, valid)
	select {
	case <-f.done:
		return f.b, f.err
	case <-ctx.Done():
		return nil, fmt.Errorf("cache: waiting for the value of %q: %w", key, ctx.Err())
	}
}

// refresh starts the background refresh of a stale entry and logs its failure.
func (c *Cache) refresh(ctx context.Context, k, key string, ttl, stale time.Duration, fn func(context.Context) ([]byte, error), valid func([]byte) bool) {
	f, started := c.start(ctx, k, key, ttl, stale, fn, valid)
	if !started {
		return
	}
	go func() {
		<-f.done
		if f.err != nil {
			c.o.Log.Warn("cache: refreshing a stale entry failed; the stale value is served until its window ends", "key", key, "err", f.err)
		}
	}()
}
