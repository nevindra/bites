package cache

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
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
	released atomic.Bool
}

// Lock acquires the lock named key for ttl and returns it, or an error that satisfies
// errors.Is(err, ErrLocked) when another holder has it for the whole of wait. One holder at a time
// has a lock, across every instance that shares the Store: the acquisition is one atomic Add of a
// random token, and Extend and Release change the lock only while it still holds that token.
//
// wait is how long to keep trying, in real time, and is required: zero tries once and gives up (a
// job that should run on one instance only); a positive wait polls, every 10 ms growing to 250 ms,
// until the lock is free, the wait is over or ctx ends (then the ctx's error). There is no way to
// wait without a bound. ttl is how long the lock holds if its holder never releases (a crashed
// process): a lock whose work takes longer than ttl is taken by the next caller while the work
// still runs, and Extend and Release then return ErrLockLost, so make ttl longer than the longest
// the work can take, or call Extend before it ends. A negative wait and a ttl that is not positive
// are errors. A lock is a name in the Store, apart from the values: Lock("user:42") never reads as
// Get of "user:42".
func (c *Cache) Lock(ctx context.Context, key string, ttl, wait time.Duration) (*Lock, error) {
	return c.lock(ctx, "l", key, ttl, wait)
}

// lock is Lock in the namespace kind: "l" for the caller's locks, "r" for the ones Remember takes
// with Exclusive, so a caller's Lock("k") and a Remember of "k" never wait on each other.
func (c *Cache) lock(ctx context.Context, kind, key string, ttl, wait time.Duration) (*Lock, error) {
	k, err := c.key(kind, key)
	if err != nil {
		return nil, err
	}
	if err := checkTTL("the lock's ttl", ttl); err != nil {
		return nil, err
	}
	if wait < 0 {
		return nil, fmt.Errorf("cache: wait is %v: give how long to keep trying, or zero to try once", wait)
	}
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return nil, fmt.Errorf("cache: lock %q: the random token: %w", key, err)
	}
	token := []byte(hex.EncodeToString(raw))
	deadline := time.Now().Add(wait)
	delay := pollFirst
	for {
		ok, err := c.o.Store.Add(ctx, k, token, ttl)
		if err != nil {
			return nil, fmt.Errorf("cache: lock %q: %w", key, err)
		}
		if ok {
			return &Lock{c: c, key: key, k: k, token: token}, nil
		}
		left := time.Until(deadline)
		if left <= 0 {
			return nil, fmt.Errorf("cache: lock %q is held by another holder%s: %w", key, waited(wait), ErrLocked)
		}
		t := time.NewTimer(min(delay, left))
		select {
		case <-ctx.Done():
			t.Stop()
			return nil, fmt.Errorf("cache: lock %q: %w", key, ctx.Err())
		case <-t.C:
		}
		delay = min(delay*2, pollMax)
	}
}

func waited(wait time.Duration) string {
	if wait == 0 {
		return " (wait was zero, so it tried once)"
	}
	return fmt.Sprintf(" (waited %v)", wait)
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
