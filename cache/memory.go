package cache

import (
	"bytes"
	"container/list"
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nevindra/bites"
)

// DefaultMemoryEntries is the most entries a Memory holds when MemoryOptions.MaxEntries is zero.
const DefaultMemoryEntries = 10_000

// DefaultMemoryBytes is the most bytes a Memory holds when MemoryOptions.MaxBytes is zero (64 MiB).
const DefaultMemoryBytes = 64 << 20

// entryOverhead is what an entry costs besides its key and value, counted against MaxBytes: the
// map slot, the list element and the struct.
const entryOverhead = 128

// MemoryOptions are the settings of NewMemory. The zero value is a store of 10,000 entries and
// 64 MiB: a memory store is bounded whatever the options say.
type MemoryOptions struct {
	// MaxEntries is the most entries held; past it the least recently used goes. Zero means
	// 10,000. Negative is refused.
	MaxEntries int
	// MaxBytes is the most bytes held, counting each entry's key, value and a fixed 128 bytes of
	// bookkeeping; past it the least recently used goes. Zero means 64 MiB. Negative is refused.
	// A single entry larger than MaxBytes is an error from Set, since it could never stay.
	MaxBytes int64
}

// MemoryStats is a point-in-time count of a Memory.
type MemoryStats struct {
	// Entries is how many entries are held, expired ones that have not been touched included.
	Entries int
	// Bytes is what they count against MaxBytes.
	Bytes int64
	// Evictions is how many live entries were dropped to stay inside MaxEntries or MaxBytes since
	// the store was made. A rising number is a cache too small for its working set.
	Evictions uint64
}

// Memory is a Store in the process's memory, bounded by entries and bytes, dropping the least
// recently used. It is private to one process: two instances do not share it, so use it for a
// cache that may differ between instances (a parsed template, a looked-up setting) and for tests,
// and use modules/pg/cache or modules/redis/cache for one that must not. Make one with NewMemory;
// the zero value is not usable. It starts no goroutine: an expired entry is dropped when it is read,
// written over, or reached by an eviction.
type Memory struct {
	maxEntries int
	maxBytes   int64

	mu        sync.Mutex
	items     map[string]*list.Element
	order     *list.List // front is the most recently used
	bytes     int64
	evictions uint64
}

type memEntry struct {
	key     string
	value   []byte
	expires time.Time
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
	return &Memory{maxEntries: o.MaxEntries, maxBytes: o.MaxBytes, items: map[string]*list.Element{}, order: list.New()}
}

// Stats returns the counts of the store now.
func (m *Memory) Stats() MemoryStats {
	m.mu.Lock()
	defer m.mu.Unlock()
	return MemoryStats{Entries: len(m.items), Bytes: m.bytes, Evictions: m.evictions}
}

// live returns key's entry when it is there and not expired at now; an expired one is dropped. The
// caller holds mu.
func (m *Memory) live(key string, now time.Time) (*list.Element, *memEntry) {
	el, ok := m.items[key]
	if !ok {
		return nil, nil
	}
	e := el.Value.(*memEntry)
	if !e.expires.After(now) {
		m.remove(el)
		return nil, nil
	}
	return el, e
}

func (m *Memory) remove(el *list.Element) {
	e := m.order.Remove(el).(*memEntry)
	delete(m.items, e.key)
	m.bytes -= e.size()
}

// isControlKey reports whether key belongs to a non-value control namespace (locks "l:",
// Remember Exclusive locks "r:", or Forget notes "t:") rather than cached values ("v:").
func isControlKey(key string) bool {
	if len(key) >= 2 && key[1] == ':' {
		switch key[0] {
		case 'l', 'r', 't':
			return true
		case 'v':
			return false
		}
	}
	best := len(key)
	control := false
	if i := strings.Index(key, ":v:"); i >= 0 && i < best {
		best = i
		control = false
	}
	if i := strings.Index(key, ":l:"); i >= 0 && i < best {
		best = i
		control = true
	}
	if i := strings.Index(key, ":r:"); i >= 0 && i < best {
		best = i
		control = true
	}
	if i := strings.Index(key, ":t:"); i >= 0 && i < best {
		best = i
		control = true
	}
	return control
}

// evict drops entries from the tail until the store is within MaxEntries and MaxBytes. Expired
// entries are purged without counting as live evictions; unexpired control entries (locks and
// Forget notes) and keep are skipped so value-cache churn never drops an active lock or note. The
// caller holds mu.
func (m *Memory) evict(now time.Time, keep *list.Element) {
	for el := m.order.Back(); el != nil && (len(m.items) > m.maxEntries || m.bytes > m.maxBytes); {
		prev := el.Prev()
		if el == keep {
			el = prev
			continue
		}
		e := el.Value.(*memEntry)
		if !e.expires.After(now) {
			m.remove(el)
			el = prev
			continue
		}
		if isControlKey(e.key) {
			el = prev
			continue
		}
		m.remove(el)
		m.evictions++
		el = prev
	}
}

// put stores value under key, which has no live entry or is being replaced, and evicts what no
// longer fits. The caller holds mu and has checked that the entry fits alone.
func (m *Memory) put(key string, value []byte, now, expires time.Time) {
	if el, ok := m.items[key]; ok {
		m.remove(el)
	}
	e := &memEntry{key: key, value: bytes.Clone(value), expires: expires}
	el := m.order.PushFront(e)
	m.items[key] = el
	m.bytes += e.size()
	m.evict(now, el)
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
	el, e := m.live(key, now)
	if e == nil {
		return Entry{}, false, nil
	}
	m.order.MoveToFront(el)
	return Entry{Value: e.value, Expires: e.expires}, true, nil
}

// Set stores a copy of value under key for ttl. An entry too large for MaxBytes alone is an error.
func (m *Memory) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	if err := m.check(ctx, key, value, ttl); err != nil {
		return err
	}
	now := bites.Now(ctx)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.put(key, value, now, now.Add(ttl))
	return nil
}

// Add stores value under key only when no live entry holds it.
func (m *Memory) Add(ctx context.Context, key string, value []byte, ttl time.Duration) (bool, error) {
	if err := m.check(ctx, key, value, ttl); err != nil {
		return false, err
	}
	now := bites.Now(ctx)
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, e := m.live(key, now); e != nil {
		return false, nil
	}
	m.put(key, value, now, now.Add(ttl))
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
	el, e := m.live(key, now)
	if e == nil {
		return false, nil
	}
	m.remove(el)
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
	el, e := m.live(key, now)
	if e == nil || !bytes.Equal(e.value, value) {
		return false, nil
	}
	m.remove(el)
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
	el, e := m.live(key, now) // an entry that ended is never revived
	if e == nil {
		return false, nil
	}
	if !bytes.Equal(e.value, value) {
		return false, nil // another holder's token
	}
	e.expires = now.Add(ttl)
	m.order.MoveToFront(el)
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
	el, e := m.live(key, now)
	if e == nil {
		encoded := strconv.AppendInt(nil, delta, 10)
		if err := m.checkSize(key, encoded); err != nil {
			return 0, err
		}
		m.put(key, encoded, now, now.Add(ttl))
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
	m.bytes -= e.size()
	e.value = encoded
	m.bytes += e.size()
	m.order.MoveToFront(el)
	m.evict(now, el)
	return sum, nil
}
