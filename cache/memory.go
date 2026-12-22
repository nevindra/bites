package cache

import (
	"bytes"
	"container/heap"
	"container/list"
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"time"

	"github.com/nevindra/bites"
)

// DefaultMemoryEntries is the most values, and apart from them the most locks, a Memory holds when
// MemoryOptions.MaxEntries is zero.
const DefaultMemoryEntries = 10_000

// DefaultMemoryBytes is the most bytes a Memory holds when MemoryOptions.MaxBytes is zero (64 MiB).
const DefaultMemoryBytes = 64 << 20

// entryOverhead is what an entry costs besides its key and value, counted against MaxBytes: the
// map slot, the list element and the struct.
const entryOverhead = 128

// MemoryOptions are the settings of NewMemory. The zero value is a store of 10,000 values, 10,000
// locks and 64 MiB: a memory store is bounded whatever the options say. A lock is an entry Add made,
// which is how a Cache takes one: it is never dropped to make room, so it ends at its ttl or when it
// is deleted, and when there is no room for another the Add is an error.
type MemoryOptions struct {
	// MaxEntries is the most values held, past which the least recently used goes, and apart from
	// them the most locks held, past which Add is an error. Zero means 10,000. Negative is refused.
	MaxEntries int
	// MaxBytes is the most bytes held, counting each entry's key, value and a fixed 128 bytes of
	// bookkeeping, of values and locks together; past it the least recently used value goes, and an
	// entry that the locks leave no room for is an error. Zero means 64 MiB. Negative is refused.
	// A single entry larger than MaxBytes is an error from Set, since it could never stay.
	MaxBytes int64
}

// MemoryStats is a point-in-time count of a Memory.
type MemoryStats struct {
	// Entries is how many values are held, expired ones that have not been touched included. It is
	// at most MaxEntries.
	Entries int
	// Locks is how many entries made by Add are held, those that ended and have not been touched
	// included. It is at most MaxEntries.
	Locks int
	// Bytes is what values and locks count against MaxBytes.
	Bytes int64
	// Evictions is how many live values were dropped to stay inside MaxEntries or MaxBytes since
	// the store was made. A rising number is a cache too small for its working set.
	Evictions uint64
}

// Memory is a Store in the process's memory, bounded by entries and bytes, dropping the least
// recently used value and never a lock (see MemoryOptions). It is private to one process: two instances do not share it, so use it for a
// cache that may differ between instances (a parsed template, a looked-up setting) and for tests,
// and use modules/pg/cache or modules/redis/cache for one that must not. Make one with NewMemory;
// the zero value is not usable. It starts no goroutine: an expired entry is dropped when it is read,
// written over, or reached by an eviction.
type Memory struct {
	maxEntries int
	maxBytes   int64

	mu        sync.Mutex
	items     map[string]*memEntry
	order     *list.List // the values, front is the most recently used
	locks     lockHeap   // the locks, the next one to end first
	bytes     int64      // of values and locks
	lockBytes int64
	evictions uint64
	writes    watches // the keys a Remember is computing
}

type memEntry struct {
	key     string
	value   []byte
	expires time.Time
	el      *list.Element // its place in order; nil for a lock
	at      int           // its place in locks, for a lock
}

func (e *memEntry) isLock() bool { return e.el == nil }

// lockHeap orders the locks by their end, so the ones that ended are found without reading the rest.
type lockHeap []*memEntry

func (h lockHeap) Len() int           { return len(h) }
func (h lockHeap) Less(i, j int) bool { return h[i].expires.Before(h[j].expires) }
func (h lockHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i]; h[i].at, h[j].at = i, j }
func (h *lockHeap) Push(x any)        { e := x.(*memEntry); e.at = len(*h); *h = append(*h, e) }
func (h *lockHeap) Pop() any {
	old := *h
	e := old[len(old)-1]
	old[len(old)-1] = nil
	*h = old[:len(old)-1]
	return e
}

func (e *memEntry) size() int64 { return int64(len(e.key)+len(e.value)) + entryOverhead }

var _ Store = (*Memory)(nil)

// NewMemory returns a Memory. It panics, naming the line that called it, when MaxEntries or
// MaxBytes is negative.
func NewMemory(o MemoryOptions) *Memory {
	_, file, line, _ := runtime.Caller(1)
	where := fmt.Sprintf("%s:%d", filepath.Base(file), line)
	if o.MaxEntries < 0 {
		panic(fmt.Sprintf("cache.NewMemory: MaxEntries is %d: give a positive number, or zero for %d\n\tregistered at %s", o.MaxEntries, DefaultMemoryEntries, where))
	}
	if o.MaxBytes < 0 {
		panic(fmt.Sprintf("cache.NewMemory: MaxBytes is %d: give a positive number of bytes, or zero for %d\n\tregistered at %s", o.MaxBytes, DefaultMemoryBytes, where))
	}
	if o.MaxEntries == 0 {
		o.MaxEntries = DefaultMemoryEntries
	}
	if o.MaxBytes == 0 {
		o.MaxBytes = DefaultMemoryBytes
	}
	return &Memory{maxEntries: o.MaxEntries, maxBytes: o.MaxBytes, items: map[string]*memEntry{}, order: list.New(), writes: watches{}}
}

// Stats returns the counts of the store now.
func (m *Memory) Stats() MemoryStats {
	m.mu.Lock()
	defer m.mu.Unlock()
	return MemoryStats{Entries: m.order.Len(), Locks: len(m.locks), Bytes: m.bytes, Evictions: m.evictions}
}

// live returns key's entry when it is there and not expired at now; an expired one is dropped. The
// caller holds mu.
func (m *Memory) live(key string, now time.Time) *memEntry {
	e := m.items[key]
	if e == nil {
		return nil
	}
	if !e.expires.After(now) {
		m.remove(e)
		return nil
	}
	return e
}

func (m *Memory) remove(e *memEntry) {
	delete(m.items, e.key)
	m.bytes -= e.size()
	if e.isLock() {
		heap.Remove(&m.locks, e.at)
		m.lockBytes -= e.size()
		return
	}
	m.order.Remove(e.el)
}

// used marks a value as the most recently used; a lock has no place in that order.
func (m *Memory) used(e *memEntry) {
	if !e.isLock() {
		m.order.MoveToFront(e.el)
	}
}

// purgeLocks drops the locks that ended. The caller holds mu.
func (m *Memory) purgeLocks(now time.Time) {
	for len(m.locks) > 0 && !m.locks[0].expires.After(now) {
		m.remove(m.locks[0])
	}
}

// room says whether an entry of size bytes can be stored under key. A lock is never dropped to make
// room, so a new lock needs one of MaxEntries places, and every entry needs the bytes of MaxBytes
// that the other locks do not hold; values are dropped for the rest. The caller holds mu.
func (m *Memory) room(key string, size int64, lock bool, now time.Time) error {
	others := func() (n int, held int64) {
		n, held = len(m.locks), m.lockBytes
		if old := m.items[key]; old != nil && old.isLock() {
			n, held = n-1, held-old.size()
		}
		return n, held
	}
	if n, held := others(); (!lock || n < m.maxEntries) && held+size <= m.maxBytes {
		return nil
	}
	m.purgeLocks(now)
	n, held := others()
	if lock && n >= m.maxEntries {
		return fmt.Errorf("cache: the memory store holds %d locks that have not ended, its MaxEntries, so it takes no more: release locks, give them a shorter ttl, or raise MemoryOptions.MaxEntries", n)
	}
	if held+size > m.maxBytes {
		return fmt.Errorf("cache: the locks the memory store holds take %d of its MaxBytes of %d, so an entry of %d bytes does not fit beside them: release locks, give them a shorter ttl, or raise MemoryOptions.MaxBytes", held, m.maxBytes, size)
	}
	return nil
}

// evict drops the least recently used values until the store is within MaxEntries values and
// MaxBytes. An expired one is dropped without counting as an eviction. The caller holds mu and
// asked room first, so the entry just stored stays.
func (m *Memory) evict(now time.Time) {
	if m.bytes > m.maxBytes {
		m.purgeLocks(now)
	}
	for m.order.Len() > 0 && (m.order.Len() > m.maxEntries || m.bytes > m.maxBytes) {
		e := m.order.Back().Value.(*memEntry)
		if e.expires.After(now) {
			m.evictions++
		}
		m.remove(e)
	}
}

// put stores a copy of value under key, replacing what was there, and drops the values that no longer
// fit. The caller holds mu and has asked room.
func (m *Memory) put(key string, value []byte, lock bool, now, expires time.Time) {
	if e := m.items[key]; e != nil {
		m.remove(e)
	}
	e := &memEntry{key: key, value: bytes.Clone(value), expires: expires}
	m.items[key] = e
	m.bytes += e.size()
	if lock {
		heap.Push(&m.locks, e)
		m.lockBytes += e.size()
	} else {
		e.el = m.order.PushFront(e)
	}
	m.evict(now)
}

// write is put once there is room for it. The caller holds mu.
func (m *Memory) write(key string, value []byte, lock bool, now, expires time.Time) error {
	if err := m.room(key, int64(len(key)+len(value))+entryOverhead, lock, now); err != nil {
		return err
	}
	m.writes.wrote(key)
	m.put(key, value, lock, now, expires)
	return nil
}

// watch starts counting the writes of key, for a run of Remember that computes its value; unwatch
// ends it.
func (m *Memory) watch(key string) (*watched, uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.writes.open(key)
}

func (m *Memory) unwatch(key string, w *watched) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.writes.close(key, w)
}

// setUnwritten is Set, done only when key was not written since seen was read from w: one step, so
// a value computed before a Set or a Delete never comes after it.
func (m *Memory) setUnwritten(ctx context.Context, key string, value []byte, ttl time.Duration, w *watched, seen uint64) (bool, error) {
	if err := m.check(ctx, key, value, ttl); err != nil {
		return false, err
	}
	now := bites.Now(ctx)
	m.mu.Lock()
	defer m.mu.Unlock()
	if w.writes != seen {
		return false, nil
	}
	if err := m.room(key, int64(len(key)+len(value))+entryOverhead, false, now); err != nil {
		return false, err
	}
	m.put(key, value, false, now, now.Add(ttl))
	return true, nil
}

func (m *Memory) checkSize(key string, value []byte) error {
	if n := int64(len(key)+len(value)) + entryOverhead; n > m.maxBytes {
		return fmt.Errorf("cache: an entry of %d bytes (key %q and its value, counted with %d of bookkeeping) is larger than the memory store's MaxBytes of %d: cache a smaller value or raise MaxBytes", n, key, entryOverhead, m.maxBytes)
	}
	return nil
}

func (m *Memory) check(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if ttl <= 0 {
		return fmt.Errorf("cache: ttl is %v: an entry must live a positive time", ttl)
	}
	return m.checkSize(key, value)
}

// Get returns the live entry under key and marks it recently used. The Value is the slice the store
// keeps: do not change it.
func (m *Memory) Get(ctx context.Context, key string) (Entry, bool, error) {
	if err := ctx.Err(); err != nil {
		return Entry{}, false, err
	}
	now := bites.Now(ctx)
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.live(key, now)
	if e == nil {
		return Entry{}, false, nil
	}
	m.used(e)
	return Entry{Value: e.value, Expires: e.expires}, true, nil
}

// Set stores a copy of value under key for ttl, as a value. An entry too large for MaxBytes alone,
// or for what the locks leave of it, is an error.
func (m *Memory) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	if err := m.check(ctx, key, value, ttl); err != nil {
		return err
	}
	now := bites.Now(ctx)
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.write(key, value, false, now, now.Add(ttl))
}

// Add stores value under key only when no live entry holds it. What it stores is a lock: it is
// never dropped to make room, and Add is an error when MaxEntries locks are held or they leave no
// room in MaxBytes.
func (m *Memory) Add(ctx context.Context, key string, value []byte, ttl time.Duration) (bool, error) {
	if err := m.check(ctx, key, value, ttl); err != nil {
		return false, err
	}
	now := bites.Now(ctx)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.live(key, now) != nil {
		return false, nil
	}
	if err := m.write(key, value, true, now, now.Add(ttl)); err != nil {
		return false, err
	}
	return true, nil
}

// Delete removes key.
func (m *Memory) Delete(ctx context.Context, key string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	now := bites.Now(ctx)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.writes.wrote(key) // of an absent key too: a value being computed for it must not appear after
	e := m.live(key, now)
	if e == nil {
		return false, nil
	}
	m.remove(e)
	return true, nil
}

// DeleteIf removes key when its live entry holds exactly value.
func (m *Memory) DeleteIf(ctx context.Context, key string, value []byte) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	now := bites.Now(ctx)
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.live(key, now)
	if e == nil || !bytes.Equal(e.value, value) {
		return false, nil
	}
	m.writes.wrote(key)
	m.remove(e)
	return true, nil
}

// ExtendIf makes key's live entry end ttl from now when it holds exactly value; see
// Store.ExtendIf.
func (m *Memory) ExtendIf(ctx context.Context, key string, value []byte, ttl time.Duration) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if ttl <= 0 {
		return false, fmt.Errorf("cache: ttl is %v: an entry must live a positive time", ttl)
	}
	now := bites.Now(ctx)
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.live(key, now) // an entry that ended is never revived
	if e == nil {
		return false, nil
	}
	if !bytes.Equal(e.value, value) {
		return false, nil // another holder's token
	}
	e.expires = now.Add(ttl)
	if e.isLock() {
		heap.Fix(&m.locks, e.at)
	}
	m.used(e)
	return true, nil
}

// Increment adds delta to the integer under key; see Store.Increment.
func (m *Memory) Increment(ctx context.Context, key string, delta int64, ttl time.Duration) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if ttl <= 0 {
		return 0, fmt.Errorf("cache: ttl is %v: an entry must live a positive time", ttl)
	}
	now := bites.Now(ctx)
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.live(key, now)
	if e == nil {
		encoded := strconv.AppendInt(nil, delta, 10)
		if err := m.checkSize(key, encoded); err != nil {
			return 0, err
		}
		if err := m.write(key, encoded, false, now, now.Add(ttl)); err != nil {
			return 0, err
		}
		return delta, nil
	}
	cur, err := strconv.ParseInt(string(e.value), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("cache: Increment of %q: the entry is not an integer: increment only keys that Increment made", key)
	}
	sum := cur + delta
	if (delta > 0 && sum < cur) || (delta < 0 && sum > cur) {
		return 0, fmt.Errorf("cache: Increment of %q: %d plus %d overflows an int64", key, cur, delta)
	}
	encoded := strconv.AppendInt(nil, sum, 10)
	if err := m.checkSize(key, encoded); err != nil {
		return 0, err
	}
	if err := m.room(key, int64(len(key)+len(encoded))+entryOverhead, e.isLock(), now); err != nil {
		return 0, err
	}
	m.writes.wrote(key)
	grown := int64(len(encoded) - len(e.value))
	e.value = encoded
	m.bytes += grown
	if e.isLock() {
		m.lockBytes += grown
	}
	m.used(e)
	m.evict(now)
	return sum, nil
}

// watches are the keys a run of Remember is computing, each with a count of the writes of it since.
// A key nobody watches costs a write one map lookup, and there are never more keys than runs.
type watches map[string]*watched

type watched struct {
	runs   int
	writes uint64
}

func (w watches) open(key string) (*watched, uint64) {
	e := w[key]
	if e == nil {
		e = &watched{}
		w[key] = e
	}
	e.runs++
	return e, e.writes
}

func (w watches) close(key string, e *watched) {
	if e.runs--; e.runs == 0 {
		delete(w, key)
	}
}

func (w watches) wrote(key string) {
	if e := w[key]; e != nil {
		e.writes++
	}
}
