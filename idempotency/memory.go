package idempotency

import (
	"context"
	"hash/maphash"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nevindra/bites"
)

// memory is the in-memory Store the middleware uses when Options.Store is nil (ADR 0090): maps from
// key to entry, split into shards so that callers of different keys do not wait for one another,
// and bounded by one count of keys and one of bytes for the whole store, so MaxKeys and MaxBytes
// are reached exactly however the keys fall. A claim is held only while a request runs, so what
// grows is the answers, and they are dropped oldest first, a claim never: dropping a claim would
// let a duplicate run beside the request it duplicates.
//
// A shard's lock is never held while another's is taken: room is reserved in the counts under the
// shard's lock, and when there is none the lock is let go, one answer is dropped wherever the
// oldest is, and the caller looks again.
type memory struct {
	shards            [memShards]memShard
	seed              maphash.Seed
	maxKeys, maxBytes int64
	_                 [64]byte      // every request writes the three below and reads the fields above
	keys, bytes       atomic.Int64  // the entries held, claims and answers, and what they weigh; never past the bounds
	seq               atomic.Uint64 // orders the answers across the shards, from 1
	// The answers dropped before their expiry to stay within each bound, since takeEvicted last
	// read them.
	overKeys, overBytes atomic.Int64
	now                 func(context.Context) time.Time // bites.Now; a test of this package sets its own
}

// memShards is how many maps the store's keys are spread over. It has no part in the bounds.
const memShards = 64

type memShard struct {
	mu              sync.Mutex
	m               map[string]*entry
	done            entryList // entries holding an answer, oldest completion at the head
	claims          entryList // entries holding a claim, oldest claim at the head
	claimsUnordered bool      // true if a claim was inserted with an earlier expiry than the tail
	// What another shard's caller reads without the lock, both written under it: the seq of the
	// oldest answer, 0 with none, and when the first claim lapses in unix nanoseconds, 0 with no
	// claim and 1 when the claims are not in the order they lapse.
	oldest atomic.Uint64
	due    atomic.Int64
	_      [64]byte // avoid false sharing between adjacent shards
}

// entryList is an intrusive doubly-linked list of entries, avoiding container/list.Element
// allocations on every Complete and Claim.
type entryList struct {
	head, tail *entry
	n          int
}

func (l *entryList) Len() int { return l.n }

func (l *entryList) pushBack(e *entry) {
	e.prev = l.tail
	e.next = nil
	if l.tail != nil {
		l.tail.next = e
	} else {
		l.head = e
	}
	l.tail = e
	l.n++
}

func (l *entryList) remove(e *entry) {
	if e.prev != nil {
		e.prev.next = e.next
	} else {
		l.head = e.next
	}
	if e.next != nil {
		e.next.prev = e.prev
	} else {
		l.tail = e.prev
	}
	e.prev = nil
	e.next = nil
	l.n--
}

type entry struct {
	key     string
	fp      string
	token   Token // the claim's, the zero Token for an answer
	expires time.Time
	claim   bool
	ans     Answer
	size    int64
	seq     uint64 // an answer's place in the order of completion, 0 for a claim
	prev    *entry
	next    *entry
}

// overhead is what an entry costs besides its strings and its answer: the struct and the map slot,
// rounded up.
const overhead = 208

// entryRoom is what an entry weighs beside its answer, with the middleware's key of 32 characters
// and fingerprint of 64: a store of less than MaxAnswer and this cannot keep one answer.
const entryRoom = overhead + 32 + 64

func newMemory(maxKeys, maxBytes int) *memory {
	m := &memory{seed: maphash.MakeSeed(), maxKeys: int64(maxKeys), maxBytes: int64(maxBytes), now: bites.Now}
	for i := range m.shards {
		m.shards[i].m = make(map[string]*entry)
	}
	return m
}

func (m *memory) shard(key string) *memShard {
	return &m.shards[maphash.String(m.seed, key)%memShards]
}

func answerSize(a Answer) int {
	n := len(a.ContentType) + len(a.Body)
	for _, h := range a.Headers {
		n += len(h.Name) + len(h.Value) + 32
	}
	return n
}

// forget drops e from its shard s, which the caller holds, and from the counts.
func (m *memory) forget(s *memShard, e *entry) {
	s.unlink(e)
	m.keys.Add(-1)
	m.bytes.Add(-e.size)
}

// unlink drops e from the map and its list, leaving the counts, which the caller of a replacement
// has already moved.
func (s *memShard) unlink(e *entry) {
	delete(s.m, e.key)
	if e.claim {
		s.claims.remove(e)
		if s.claims.n <= 1 {
			s.claimsUnordered = false
		}
		s.noteDue()
	} else {
		s.done.remove(e)
		s.noteOldest()
	}
}

func (s *memShard) noteOldest() {
	var v uint64
	if s.done.head != nil {
		v = s.done.head.seq
	}
	if v != s.oldest.Load() {
		s.oldest.Store(v)
	}
}

func (s *memShard) noteDue() {
	var v int64
	switch {
	case s.claims.head == nil:
	case s.claimsUnordered:
		v = 1
	default:
		v = s.claims.head.expires.UnixNano()
	}
	if v != s.due.Load() {
		s.due.Store(v)
	}
}

// take adds n to c unless that would pass limit, and reports whether it did.
func take(c *atomic.Int64, n, limit int64) bool {
	if n <= 0 {
		if n < 0 {
			c.Add(n)
		}
		return true
	}
	for {
		v := c.Load()
		if n > limit-v {
			return false
		}
		if c.CompareAndSwap(v, v+n) {
			return true
		}
	}
}

// reserve counts keys more entries and n more bytes, or neither. It returns nil when it did, and
// else the count of answers dropped for the bound there was no room under.
func (m *memory) reserve(keys, n int64) *atomic.Int64 {
	if !take(&m.keys, keys, m.maxKeys) {
		return &m.overKeys
	}
	if !take(&m.bytes, n, m.maxBytes) {
		m.keys.Add(-keys)
		return &m.overBytes
	}
	return nil
}

// evict drops the oldest answer of the store, or, when it holds none, the claims past their
// InFlight, which no request holds any more, and reports whether it dropped anything. keep is
// never dropped, so a Complete that finds no room leaves the entry it would replace as it was. It
// is called with no shard held.
func (m *memory) evict(now time.Time, keep *entry, dropped *atomic.Int64) bool {
	for {
		var from *memShard
		var first uint64
		for i := range m.shards {
			s := &m.shards[i]
			v := s.oldest.Load()
			if v != 0 && keep != nil && v == keep.seq {
				v = s.after(keep)
			}
			if v != 0 && (from == nil || v < first) {
				from, first = s, v
			}
		}
		if from == nil {
			return m.sweep(now, keep)
		}
		from.mu.Lock()
		e := from.done.head
		if e != nil && e == keep {
			e = e.next
		}
		if e != nil {
			if now.Before(e.expires) {
				dropped.Add(1)
			}
			m.forget(from, e)
		}
		from.mu.Unlock()
		if e != nil {
			return true
		}
	}
}

// after is the seq of the oldest answer of s that is not keep, 0 with none.
func (s *memShard) after(keep *entry) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.done.head
	if e != nil && e == keep {
		e = e.next
	}
	if e == nil {
		return 0
	}
	return e.seq
}

// sweep drops the claims whose time has passed, but keep, and reports whether it dropped any. When
// claims are inserted with a constant InFlight (the middleware's case), the claims of a shard are
// ordered by expiry, so a shard whose first claim is live is not locked.
func (m *memory) sweep(now time.Time, keep *entry) bool {
	dropped := false
	at := now.UnixNano()
	for i := range m.shards {
		s := &m.shards[i]
		if due := s.due.Load(); due == 0 || due > at {
			continue
		}
		s.mu.Lock()
		for e := s.claims.head; e != nil; {
			next := e.next
			if e != keep && !now.Before(e.expires) {
				m.forget(s, e)
				dropped = true
			} else if e != keep && !s.claimsUnordered {
				break
			}
			e = next
		}
		s.mu.Unlock()
	}
	return dropped
}

func (m *memory) Claim(ctx context.Context, c Claim) (Entry, error) {
	now := m.now(ctx)
	s := m.shard(c.Key)
	need := int64(overhead + len(c.Key) + len(c.Fingerprint))
	for last := false; ; {
		s.mu.Lock()
		if e := s.m[c.Key]; e != nil {
			if now.Before(e.expires) {
				found := Entry{State: Done, Fingerprint: e.fp, Answer: e.ans}
				if e.claim {
					found = Entry{State: Running, Fingerprint: e.fp}
				}
				s.mu.Unlock()
				return found, nil
			}
			m.forget(s, e)
		}
		full := m.reserve(1, need)
		if full == nil {
			e := &entry{key: c.Key, fp: c.Fingerprint, token: c.Token, expires: now.Add(c.InFlight), claim: true, size: need}
			if s.claims.tail != nil && e.expires.Before(s.claims.tail.expires) {
				s.claimsUnordered = true
			}
			s.claims.pushBack(e)
			s.m[c.Key] = e
			s.noteDue()
			s.mu.Unlock()
			return Entry{State: Claimed}, nil
		}
		s.mu.Unlock()
		if last {
			return Entry{}, ErrStoreFull
		}
		// With nothing to drop, look once more: another caller may have made the room meanwhile.
		last = !m.evict(now, nil, full)
	}
}

func (m *memory) Complete(ctx context.Context, c Completion) error {
	now := m.now(ctx)
	s := m.shard(c.Key)
	ans := c.Answer
	need := int64(overhead + len(c.Key) + len(c.Fingerprint) + answerSize(ans))
	if need > m.maxBytes {
		// Larger than the store: keep only that the work was done.
		ans = Answer{TooLarge: true}
		need = int64(overhead + len(c.Key) + len(c.Fingerprint))
	}
	e := &entry{key: c.Key, fp: c.Fingerprint, expires: now.Add(c.TTL), ans: ans, size: need}
	for last := false; ; {
		s.mu.Lock()
		old := s.m[c.Key]
		keys, more := int64(1), need
		if old != nil {
			keys, more = 0, need-old.size
		}
		full := m.reserve(keys, more)
		if full == nil {
			if old != nil {
				s.unlink(old)
			}
			e.seq = m.seq.Add(1)
			s.done.pushBack(e)
			s.m[c.Key] = e
			s.noteOldest()
			s.mu.Unlock()
			return nil
		}
		s.mu.Unlock()
		if last {
			return ErrStoreFull
		}
		last = !m.evict(now, old, full)
	}
}

func (m *memory) Release(_ context.Context, key string, token Token) error {
	s := m.shard(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.m[key]; e != nil && e.claim && e.token == token {
		m.forget(s, e)
	}
	return nil
}

// takeEvicted returns how many answers were dropped before their expiry for MaxKeys and for
// MaxBytes since it was last called.
func (m *memory) takeEvicted() (forKeys, forBytes int64) {
	return m.overKeys.Swap(0), m.overBytes.Swap(0)
}

// evicted reports whether takeEvicted has anything to return, without writing.
func (m *memory) evicted() bool { return m.overKeys.Load() != 0 || m.overBytes.Load() != 0 }

func (m *memory) len() int { return int(m.keys.Load()) }

func (m *memory) totalBytes() int { return int(m.bytes.Load()) }

func (m *memory) doneLen() int {
	n := 0
	for i := range m.shards {
		n += m.shards[i].done.Len()
	}
	return n
}
