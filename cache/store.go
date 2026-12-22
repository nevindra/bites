package cache

import (
	"context"
	"time"
)

// Entry is what a Store holds under a key.
type Entry struct {
	// Value is the bytes that were stored. It is read-only: a Store may hand out the slice it
	// keeps, so a caller that changes it changes the cache. The Cache never exposes it; it decodes it.
	Value []byte
	// Expires is the instant the entry ends, on the app's clock: bites.Now(ctx) of the call plus the
	// life the entry has left. A Store never returns an entry whose Expires is not after that now.
	// A Store that judges expiry on another clock answers the life left on its own clock added to the
	// app's now, never an instant of its own, which the Cache would compare with the app's.
	Expires time.Time
}

// Store is where a Cache keeps its bytes: memory (NewMemory), Postgres (modules/pg/cache) or Redis
// and Valkey (modules/redis/cache), or an application's own. It knows keys, bytes and time, and
// nothing of types: the Cache encodes, bounds and names. Every method is safe for concurrent use,
// and every method that changes a key is atomic for that key across every instance that shares the
// Store. Test an implementation with cachetest.TestStore.
//
// Whether an entry has ended is judged on one clock for every instance that shares the Store: a
// shared server's own (Postgres, Redis), so instances whose clocks differ agree on every lock and
// ttl, or bites.Now(ctx) for a Store private to the process. A Store whose ctx carries a test clock
// (bitetest.Clock) judges on bites.Now(ctx), so a test that moves the clock moves every store. What
// a Store returns is on the app's clock (Entry.Expires). A ttl is always positive when the Cache calls (it refuses the
// rest before it gets here); a Store called directly with a ttl that is not positive returns an
// error saying so. A key is any non-empty text without a NUL byte; the Cache bounds its length. A
// call with a done ctx changes nothing and returns the ctx's error. An error from a Store is an
// infrastructure failure (the server is down), never "not found" or "not acquired", and the Cache
// returns it, wrapped, to its caller.
//
// The seven methods are the whole interface and it does not grow: a capability added after
// v0.1.0 (a batch read, a touch) is an optional interface of its own that a Store may implement
// and the Cache looks for, so a Store written today keeps compiling (ADR 0105).
type Store interface {
	// Get returns the live entry under key, and false when there is none (never set, deleted or
	// expired). A miss is (Entry{}, false, nil).
	Get(ctx context.Context, key string) (Entry, bool, error)
	// Set replaces whatever key held with value, ending ttl from now.
	Set(ctx context.Context, key string, value []byte, ttl time.Duration) error
	// Add sets key only when no live entry holds it, and says whether it did. Of any number of
	// callers racing on one key exactly one gets true: this is what an atomic lock is made of.
	Add(ctx context.Context, key string, value []byte, ttl time.Duration) (bool, error)
	// Delete removes key and says whether a live entry was removed; deleting what is not there is
	// (false, nil).
	Delete(ctx context.Context, key string) (bool, error)
	// DeleteIf removes key only when its live entry holds exactly value, and says whether it did;
	// a different value, a missing key and an expired entry are (false, nil) and change nothing.
	// It is how a lock is released by its owner and by no one else.
	DeleteIf(ctx context.Context, key string, value []byte) (bool, error)
	// ExtendIf makes the live entry under key end ttl from now, only when it holds exactly value,
	// and says whether it did; the value is kept. A different value, a missing key and an expired
	// entry are (false, nil) and change nothing: an entry that ended is never brought back, even
	// when it still holds value. It is how a lock's holder extends its own lease and no one else's.
	ExtendIf(ctx context.Context, key string, value []byte, ttl time.Duration) (bool, error)
	// Increment adds delta to the integer under key and returns the new number. A key with no live
	// entry starts at zero, so the result is delta, and the entry ends ttl from now; an entry that
	// exists keeps its Expires, so a counter is a window that opens at its first increment. The
	// integer is stored as its decimal text, so Get returns it and a JSON decode reads it as a
	// number. An entry that is not an integer, and a sum that overflows an int64, is an error that
	// changes nothing.
	Increment(ctx context.Context, key string, delta int64, ttl time.Duration) (int64, error)
}
