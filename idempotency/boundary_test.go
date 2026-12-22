package idempotency

import (
	"context"
	"math"
	"strconv"
	"testing"
	"time"
)

// The rows of the boundary table (issue #215) for the numbers of Options that bound the in-memory
// store. MaxKeyLength, TTL, InFlight and MaxAnswer reach every Store, and their rows are in
// bitetest.TestIdempotencyStore.

// Options.MaxKeys: "the most keys the in-memory store holds, running and answered together: 10,000
// when zero. One more drops the oldest answer."
func TestOptionsMaxKeysHoldsAtItAndOnePastIt(t *testing.T) {
	for _, m := range []struct{ set, stated int }{{1, 1}, {2, 2}, {0, 10_000}, {math.MaxInt, math.MaxInt}} {
		t.Run("MaxKeys "+strconv.Itoa(m.stated), func(t *testing.T) {
			s := New(Options{MaxKeys: m.set}).(*middleware).mem
			fill := min(m.stated, 20_000)
			for i := range fill {
				answerFor(t, s, "k"+strconv.Itoa(i), 0)
			}
			if got := s.keys.Load(); got != int64(fill) {
				t.Fatalf("after %d answers with MaxKeys %d the store holds %d keys", fill, m.stated, got)
			}
			if m.stated > fill {
				return
			}
			answerFor(t, s, "one more", 0)
			if got := s.keys.Load(); got != int64(m.stated) {
				t.Fatalf("after one answer past MaxKeys %d the store holds %d keys", m.stated, got)
			}
			if held(s, "k0") {
				t.Fatalf("one past MaxKeys %d kept the oldest answer", m.stated)
			}
			if !held(s, "one more") || (m.stated > 1 && !held(s, "k1")) {
				t.Fatalf("one past MaxKeys %d dropped more than the oldest answer", m.stated)
			}
		})
	}
}

// Options.MaxBytes: "the most the in-memory store holds, each key's answer (headers and body) and
// about 300 bytes beside it counted: 16 MiB when zero (twice MaxAnswer when that is more), at
// least twice MaxAnswer."
func TestOptionsMaxBytesHoldsAtItAndOnePastIt(t *testing.T) {
	// weight is what one of the answers below weighs: the body and what is counted beside it.
	const body = 1<<20 - overhead - 3 - 1
	const weight = 1 << 20
	for _, m := range []struct {
		name          string
		set           int
		stated, holds int
	}{
		{"of four answers", 4 * weight, 4 * weight, 4},
		{"one byte under four answers", 4*weight - 1, 4*weight - 1, 3},
		{"at the default", 0, 16 << 20, 16},
		{"at MaxInt64", math.MaxInt, math.MaxInt, 32},
	} {
		t.Run("MaxBytes "+m.name, func(t *testing.T) {
			s := New(Options{MaxBytes: m.set}).(*middleware).mem
			one := Answer{Body: make([]byte, body)}
			for i := range m.holds + 1 {
				complete(t, s, "k"+strconv.Itoa(10+i), one)
				if got := s.bytes.Load(); got > int64(m.stated) {
					t.Fatalf("the store holds %d bytes with MaxBytes %d", got, m.stated)
				}
			}
			want := m.holds
			if m.stated == math.MaxInt {
				want++
			}
			if got := int(s.keys.Load()); got != want {
				t.Fatalf("after %d answers of %d bytes with MaxBytes %d the store holds %d, want %d", m.holds+1, weight, m.stated, got, want)
			}
		})
	}
}

// "MaxBytes is 16 MiB when zero (twice MaxAnswer when that is more), at least twice MaxAnswer":
// New refuses what is under it, however large MaxAnswer is.
func TestOptionsMaxBytesUnderTwiceMaxAnswerIsRefused(t *testing.T) {
	for _, m := range []struct {
		name    string
		o       Options
		refused bool
	}{
		{"twice MaxAnswer", Options{MaxAnswer: 1000, MaxBytes: 2000}, false},
		{"one byte under twice MaxAnswer", Options{MaxAnswer: 1000, MaxBytes: 1999}, true},
		{"the default and half of the largest MaxAnswer", Options{MaxAnswer: math.MaxInt / 2}, false},
		{"the default and one byte more", Options{MaxAnswer: math.MaxInt/2 + 1}, true},
		{"the default and a MaxAnswer of MaxInt64", Options{MaxAnswer: math.MaxInt}, true},
		{"1 MiB and a MaxAnswer of MaxInt64", Options{MaxAnswer: math.MaxInt, MaxBytes: 1 << 20}, true},
		{"MaxInt64 and a MaxAnswer of MaxInt64", Options{MaxAnswer: math.MaxInt, MaxBytes: math.MaxInt}, true},
	} {
		t.Run(m.name, func(t *testing.T) {
			defer func() {
				if r := recover(); (r != nil) != m.refused {
					t.Fatalf("MaxAnswer %d and MaxBytes %d: refused %v, want %v (%v)", m.o.MaxAnswer, m.o.MaxBytes, r != nil, m.refused, r)
				}
			}()
			New(m.o)
		})
	}
}

func complete(t *testing.T, s *memory, key string, a Answer) {
	t.Helper()
	if err := s.Complete(context.Background(), Completion{Key: key, Fingerprint: "f", Answer: a, TTL: time.Hour}); err != nil {
		t.Fatalf("Complete(%q) returned the error %v", key, err)
	}
}

// answerFor claims key and completes it with a body of n bytes.
func answerFor(t *testing.T, s *memory, key string, n int) {
	t.Helper()
	if _, err := s.Claim(context.Background(), Claim{Key: key, Fingerprint: "f", InFlight: time.Hour}); err != nil {
		t.Fatalf("Claim(%q) returned the error %v", key, err)
	}
	complete(t, s, key, Answer{Status: 200, Body: make([]byte, n)})
}

// held reports whether s keeps an answer for key, without claiming it.
func held(s *memory, key string) bool {
	sh := s.shard(key)
	sh.mu.Lock()
	defer sh.mu.Unlock()
	return sh.m[key] != nil
}
