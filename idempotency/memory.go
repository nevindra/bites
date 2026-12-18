package idempotency

import (
	"context"
	"hash/maphash"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nevindra/bites"
)

// memory is the in-memory Store the middleware uses when Options.Store is nil (ADR 0090): sharded
// maps from key to entry, bounded in keys and in bytes. A claim is held only while a request runs,
// so what grows is the answers, and they are dropped oldest first, a claim never: dropping a claim
// would let a duplicate run beside the request it duplicates.
type memory struct {
	shards  []memShard
	mask    uint64
	seed    maphash.Seed
	evicted atomic.Int64                    // answers dropped before their expiry, since takeEvicted last read it
	now     func(context.Context) time.Time // bites.Now; a test of this package sets its own
}

type memShard struct {
	mu              sync.Mutex
	m               map[string]*entry
	done            entryList // entries holding an answer, oldest completion at the head
	claims          entryList // entries holding a claim, oldest claim at the head
	claimsUnordered bool      // true if a claim was inserted with an earlier expiry than the tail
	bytes           int
	maxKeys         int
	maxBytes        int
	evicted         *atomic.Int64
	_               [64]byte // avoid false sharing between adjacent shards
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
	size    int
	prev    *entry
	next    *entry
}

// overhead is what an entry costs besides its strings and its answer: the struct and the map slot,
// rounded up.
const overhead = 208

func shardCount(maxKeys, maxBytes int) int {
	switch {
	case maxKeys >= 4096 && maxBytes >= 16<<20:
		return 64
	case maxKeys >= 512 && maxBytes >= 1<<20:
		return 16
	case maxKeys >= 128 && maxBytes >= 256<<10:
		return 4
	default:
		return 1
	}
}

func newMemory(maxKeys, maxBytes int) *memory {
	n := shardCount(maxKeys, maxBytes)
	m := &memory{
		shards: make([]memShard, n),
		mask:   uint64(n - 1),
		seed:   maphash.MakeSeed(),
		now:    bites.Now,
	}
	baseKeys, remKeys := maxKeys/n, maxKeys%n
	baseBytes, remBytes := maxBytes/n, maxBytes%n
	for i := range n {
		k := baseKeys
		if i < remKeys {
			k++
		}
		b := baseBytes
		if i < remBytes {
			b++
		}
		m.shards[i] = memShard{
			m:        make(map[string]*entry),
			maxKeys:  k,
			maxBytes: b,
			evicted:  &m.evicted,
		}
	}
	return m
}

func (m *memory) shard(key string) *memShard {
	if m.mask == 0 {
		return &m.shards[0]
	}
	return &m.shards[maphash.String(m.seed, key)&m.mask]
}

func answerSize(a Answer) int {
	n := len(a.ContentType) + len(a.Body)
	for _, h := range a.Headers {
		n += len(h.Name) + len(h.Value) + 32
	}
	return n
}

// forget drops e from the map, its intrusive list and the byte count.
func (s *memShard) forget(e *entry) {
	delete(s.m, e.key)
	if e.claim {
		s.claims.remove(e)
		if s.claims.n <= 1 {
			s.claimsUnordered = false
		}
	} else {
		s.done.remove(e)
	}
	s.bytes -= e.size
}

// makeRoom drops answers, oldest first, until an entry of need bytes fits, and reports whether it
// does. old is the entry the new one replaces, nil for a new key: its key and its bytes count as
// free, and it is never dropped here, so a Complete that finds no room leaves it as it was. A claim
// is never dropped, except one past its InFlight, which no request holds any more.
func (s *memShard) makeRoom(old *entry, need int, now time.Time) bool {
	keys, freed := 1, 0
	if old != nil {
		keys, freed = 0, old.size
	}
	for len(s.m)+keys > s.maxKeys || s.bytes-freed+need > s.maxBytes {
		e := s.done.head
		if e != nil && e == old {
			e = e.next
		}
		if e == nil {
			if !s.sweepClaims(old, now) {
				return false
			}
			continue
		}
		if now.Before(e.expires) {
			s.evicted.Add(1)
		}
		s.forget(e)
	}
	return true
}

// sweepClaims drops the claims whose time has passed, but keep, and reports whether it dropped any.
// When claims are inserted with a constant InFlight (the middleware's case), s.claims is ordered by
// expiry so the walk stops at the first live claim in O(1).
func (s *memShard) sweepClaims(keep *entry, now time.Time) bool {
	dropped := false
	for e := s.claims.head; e != nil; {
		next := e.next
		if e != keep && e.claim && !now.Before(e.expires) {
			s.forget(e)
			dropped = true
		} else if e != keep && !s.claimsUnordered {
			break
		}
		e = next
	}
	return dropped
}

func (m *memory) Claim(ctx context.Context, c Claim) (Entry, error) {
	return m.shard(c.Key).claim(m.now(ctx), c)
}

func (s *memShard) claim(now time.Time, c Claim) (Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.m[c.Key]; e != nil {
		if now.Before(e.expires) {
			if e.claim {
				return Entry{State: Running, Fingerprint: e.fp}, nil
			}
			return Entry{State: Done, Fingerprint: e.fp, Answer: e.ans}, nil
		}
		s.forget(e)
	}
	need := overhead + len(c.Key) + len(c.Fingerprint)
	if !s.makeRoom(nil, need, now) {
		return Entry{}, ErrStoreFull
	}
	exp := now.Add(c.InFlight)
	if s.claims.tail != nil && exp.Before(s.claims.tail.expires) {
		s.claimsUnordered = true
	}
	e := &entry{key: c.Key, fp: c.Fingerprint, token: c.Token, expires: exp, claim: true, size: need}
	s.claims.pushBack(e)
	s.m[c.Key] = e
	s.bytes += need
	return Entry{State: Claimed}, nil
}

func (m *memory) Complete(ctx context.Context, c Completion) error {
	return m.shard(c.Key).complete(m.now(ctx), c)
}

func (s *memShard) complete(now time.Time, c Completion) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ans := c.Answer
	need := overhead + len(c.Key) + len(c.Fingerprint) + answerSize(ans)
	if need > s.maxBytes {
		// Larger than the shard: keep only that the work was done.
		ans = Answer{TooLarge: true}
		need = overhead + len(c.Key) + len(c.Fingerprint)
	}
	old := s.m[c.Key]
	if !s.makeRoom(old, need, now) {
		return ErrStoreFull
	}
	if old != nil {
		s.forget(old)
	}
	e := &entry{key: c.Key, fp: c.Fingerprint, expires: now.Add(c.TTL), ans: ans, size: need}
	s.done.pushBack(e)
	s.m[c.Key] = e
	s.bytes += need
	return nil
}

func (m *memory) Release(_ context.Context, key string, token Token) error {
	return m.shard(key).release(key, token)
}

func (s *memShard) release(key string, token Token) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.m[key]; e != nil && e.claim && e.token == token {
		s.forget(e)
	}
	return nil
}

// takeEvicted returns how many answers were dropped before their expiry since it was last called.
func (m *memory) takeEvicted() int64 {
	if m.evicted.Load() == 0 {
		return 0
	}
	return m.evicted.Swap(0)
}

func (m *memory) len() int {
	n := 0
	for i := range m.shards {
		n += len(m.shards[i].m)
	}
	return n
}

func (m *memory) totalBytes() int {
	n := 0
	for i := range m.shards {
		n += m.shards[i].bytes
	}
	return n
}

func (m *memory) doneLen() int {
	n := 0
	for i := range m.shards {
		n += m.shards[i].done.Len()
	}
	return n
}
