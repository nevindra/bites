package idempotency

import (
	"container/list"
	"context"
	"sync"
	"time"

	"github.com/nevindra/bites"
)

// memory is the in-memory Store the middleware uses when Options.Store is nil (ADR 0090): one map
// from key to entry under one lock, bounded in keys and in bytes. A claim is held only while a
// request runs, so what grows is the answers, and they are dropped oldest first, a claim never:
// dropping a claim would let a duplicate run beside the request it duplicates. The lock is held
// for a map operation and a list move, a claim of tens of nanoseconds, and only requests that
// carry a key reach it.
type memory struct {
	mu       sync.Mutex
	m        map[string]*entry
	done     list.List // the entries that hold an answer, oldest completion at the front
	bytes    int
	maxKeys  int
	maxBytes int
	evicted  int64                           // answers dropped before their expiry, since takeEvicted last read it
	now      func(context.Context) time.Time // bites.Now; a test of this package sets its own
}

type entry struct {
	key     string
	fp      string
	token   Token // the claim's, the zero Token for an answer
	expires time.Time
	claim   bool
	ans     Answer
	size    int
	el      *list.Element // in done, nil for a claim
}

// overhead is what an entry costs besides its strings and its answer: the struct, the map slot
// and the list element, rounded up.
const overhead = 208

func newMemory(maxKeys, maxBytes int) *memory {
	return &memory{m: make(map[string]*entry), maxKeys: maxKeys, maxBytes: maxBytes, now: bites.Now}
}

func answerSize(a Answer) int {
	n := len(a.ContentType) + len(a.Body)
	for _, h := range a.Headers {
		n += len(h.Name) + len(h.Value) + 32
	}
	return n
}

// forget drops e from the map, the list and the byte count.
func (s *memory) forget(e *entry) {
	delete(s.m, e.key)
	if e.el != nil {
		s.done.Remove(e.el)
		e.el = nil
	}
	s.bytes -= e.size
}

// makeRoom drops answers, oldest first, until an entry of need bytes fits, and reports whether it
// does. old is the entry the new one replaces, nil for a new key: its key and its bytes count as
// free, and it is never dropped here, so a Complete that finds no room leaves it as it was. A claim
// is never dropped, except one past its InFlight, which no request holds any more.
func (s *memory) makeRoom(old *entry, need int, now time.Time) bool {
	keys, freed := 1, 0
	if old != nil {
		keys, freed = 0, old.size
	}
	for len(s.m)+keys > s.maxKeys || s.bytes-freed+need > s.maxBytes {
		front := s.done.Front()
		if front != nil && front.Value.(*entry) == old {
			front = front.Next()
		}
		if front == nil {
			if !s.sweepClaims(old, now) {
				return false
			}
			continue
		}
		e := front.Value.(*entry)
		if now.Before(e.expires) {
			s.evicted++
		}
		s.forget(e)
	}
	return true
}

// sweepClaims drops the claims whose time has passed, but keep, and reports whether it dropped any.
func (s *memory) sweepClaims(keep *entry, now time.Time) bool {
	dropped := false
	for _, e := range s.m {
		if e != keep && e.claim && !now.Before(e.expires) {
			s.forget(e)
			dropped = true
		}
	}
	return dropped
}

func (s *memory) Claim(ctx context.Context, c Claim) (Entry, error) {
	now := s.now(ctx)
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
	s.m[c.Key] = &entry{key: c.Key, fp: c.Fingerprint, token: c.Token, expires: now.Add(c.InFlight), claim: true, size: need}
	s.bytes += need
	return Entry{State: Claimed}, nil
}

func (s *memory) Complete(ctx context.Context, c Completion) error {
	now := s.now(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	ans := c.Answer
	need := overhead + len(c.Key) + len(c.Fingerprint) + answerSize(ans)
	if need > s.maxBytes {
		// Larger than the whole store: keep only that the work was done.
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
	e.el = s.done.PushBack(e)
	s.m[c.Key] = e
	s.bytes += need
	return nil
}

func (s *memory) Release(_ context.Context, key string, token Token) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.m[key]; e != nil && e.claim && e.token == token {
		s.forget(e)
	}
	return nil
}

// takeEvicted returns how many answers were dropped before their expiry since it was last called.
func (s *memory) takeEvicted() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := s.evicted
	s.evicted = 0
	return n
}
