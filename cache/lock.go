package cache

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

const (
	pollFirst = 10 * time.Millisecond
	pollMax   = 250 * time.Millisecond
)

// Lock is a lock a Cache holds for one caller. Get one with Cache.Lock, extend it with Extend while
// the work goes on, and give it back with Release. It is safe to call from several goroutines.
type Lock struct {
	c        *Cache
	key      string // the caller's
	k        string // the store's
	token    []byte
	mu       sync.Mutex
	released atomic.Bool
}

// Lock acquires the lock named key for ttl and returns it, waiting until it holds it or ctx ends.
// One holder at a time has a lock, across every instance that shares the Store: the acquisition is
// one atomic Add of a random token, and Extend and Release change the lock only while it still
// holds that token. While another holder has it, Lock tries again every 10 ms growing to 250 ms;
// when ctx ends first, the error wraps both ErrLocked and ctx's error, so errors.Is finds either
// (give the ctx a deadline to bound the wait: Lock without one waits for as long as the holder
// does). Use TryLock to try once. The poll interval runs in real time; what the lock lasts, and
// whether it has ended, is judged by the Store: on its server's clock for pg/cache and redis/cache,
// on the app's (bites.Now(ctx)) for Memory and in a test with a bitetest.Clock. A Memory holds at
// most MemoryOptions.MaxEntries locks and Lock and TryLock are an error past that.
//
// ttl is how long the lock holds if its holder never releases (a crashed process): a lock whose
// work takes longer than ttl is taken by the next caller while the work still runs, and Extend and
// Release then return ErrLockLost, so make ttl longer than the longest the work can take, or call
// Extend before it ends. A ttl that is not positive is an error. A lock is a name in the Store,
// apart from the values: Lock("user:42") never reads as Get of "user:42".
func (c *Cache) Lock(ctx context.Context, key string, ttl time.Duration) (*Lock, error) {
	return c.acquire(ctx, "l", key, ttl, true)
}

// TryLock acquires the lock named key for ttl if no other holder has it, and otherwise returns at
// once an error that satisfies errors.Is(err, ErrLocked): use it for work that should run on one
// instance only, and is skipped by the others. It is Lock that does not wait; ttl and the lock
// are as there.
func (c *Cache) TryLock(ctx context.Context, key string, ttl time.Duration) (*Lock, error) {
	return c.acquire(ctx, "l", key, ttl, false)
}

// acquire is Lock and TryLock in the namespace kind: "l" for the caller's locks, "r" for the ones
// Remember takes with Exclusive, so a caller's Lock("k") and a Remember of "k" never wait on each
// other.
func (c *Cache) acquire(ctx context.Context, kind, key string, ttl time.Duration, wait bool) (*Lock, error) {
	c.looked(ctx)
	k, err := c.key(kind, key)
	if err != nil {
		return nil, err
	}
	if err := checkTTL("the lock's ttl", ttl); err != nil {
		return nil, err
	}
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return nil, fmt.Errorf("cache: lock %q: the random token: %w", key, err)
	}
	token := []byte(hex.EncodeToString(raw))
	delay := pollFirst
	for {
		ok, err := c.o.Store.Add(ctx, k, token, ttl)
		if err != nil {
			return nil, fmt.Errorf("cache: lock %q: %w", key, err)
		}
		if ok {
			return &Lock{c: c, key: key, k: k, token: token}, nil
		}
		if !wait {
			return nil, fmt.Errorf("cache: lock %q is held by another holder; TryLock tried once and does not wait (Lock waits until its ctx ends): %w", key, ErrLocked)
		}
		t := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil, fmt.Errorf("cache: lock %q is held by another holder and ctx ended while waiting for it: %w: %w", key, ErrLocked, ctx.Err())
		case <-t.C:
		}
		delay = min(delay*2, pollMax)
	}
}

// Token is the random text this holder's Lock stored, which only it knows: log it to follow one
// lock in the Store.
func (l *Lock) Token() string { return string(l.token) }

// Extend makes the lock end ttl from now, for work that turned out longer than the ttl it was taken
// with: call it before the lock ends, as often as the work needs. It changes the lock only while the
// Store still holds this holder's token and the lock has not ended, so a holder whose ttl ran out
// never brings back a lock that ended, nor extends the lock of the one that took it after. When the
// lock is no longer this holder's (it ended, was released, or another holder has it), nothing changes
// and the error satisfies errors.Is(err, ErrLockLost): stop the work, since another holder may be
// doing it now. A ttl that is not positive is an error. The ttl is from now, not added to what was
// left, so Extend can shorten a lock too.
func (l *Lock) Extend(ctx context.Context, ttl time.Duration) error {
	if err := checkTTL("the lock's ttl", ttl); err != nil {
		return err
	}
	if l.released.Load() {
		return fmt.Errorf("cache: extend lock %q: it was released: %w", l.key, ErrLockLost)
	}
	ok, err := l.c.o.Store.ExtendIf(ctx, l.k, l.token, ttl)
	if err != nil {
		return fmt.Errorf("cache: extend lock %q: %w", l.key, err)
	}
	if !ok {
		return fmt.Errorf("cache: extend lock %q: it ended before Extend and %s: %w", l.key, "is free or held by another holder", ErrLockLost)
	}
	return nil
}

// Release gives the lock back. It removes the lock only while the Store still holds this holder's
// token, so a holder whose ttl ended never frees the lock of the one that took it after. When the
// lock was no longer this holder's, nothing is removed and the error satisfies
// errors.Is(err, ErrLockLost): the work the lock guarded may have overlapped another holder's, which
// a longer ttl prevents. A second Release does nothing and returns nil. Release with a done ctx
// removes nothing and returns the ctx's error, and the lock then ends by its ttl; release on a
// context that outlives the request (context.WithoutCancel) to avoid that.
func (l *Lock) Release(ctx context.Context) error {
	if l.released.Load() {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.released.Load() {
		return nil
	}
	ok, err := l.c.o.Store.DeleteIf(ctx, l.k, l.token)
	if err != nil {
		return fmt.Errorf("cache: release lock %q: %w", l.key, err)
	}
	l.released.Store(true)
	if !ok {
		return fmt.Errorf("cache: release lock %q: it ended before Release and %s: %w", l.key, "is free or held by another holder", ErrLockLost)
	}
	return nil
}
