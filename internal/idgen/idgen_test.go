package idgen

import (
	"sync"
	"testing"
	"time"
	"uuid"
)

var t0 = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func msOf(u uuid.UUID) int64 {
	return int64(u[0])<<40 | int64(u[1])<<32 | int64(u[2])<<24 | int64(u[3])<<16 | int64(u[4])<<8 | int64(u[5])
}

func TestAnIdentifierIsVersion7WithTheVariantOfRFC9562AndTheMillisecondOfTheClock(t *testing.T) {
	var g Gen
	u := g.New(t0.Add(1500 * time.Microsecond))
	if u[6]>>4 != 7 || u[8]>>6 != 0b10 {
		t.Fatalf("%s: version %d variant %b, want 7 and 10", u, u[6]>>4, u[8]>>6)
	}
	if got := msOf(u); got != t0.UnixMilli()+1 {
		t.Fatalf("%s holds %d ms, want %d", u, got, t0.UnixMilli()+1)
	}
}

func TestIdentifiersMadeOnAClockThatNeverMovesAreStrictlyIncreasingPastTheCounter(t *testing.T) {
	var g Gen
	prev := g.New(t0)
	for i := range 20000 {
		u := g.New(t0)
		if u.Compare(prev) <= 0 {
			t.Fatalf("identifier %d (%s) does not sort after %s", i, u, prev)
		}
		prev = u
	}
	if got, base := msOf(prev), t0.UnixMilli(); got <= base || got > base+6 {
		t.Fatalf("20001 identifiers on one millisecond ended at +%d ms, want a few borrowed milliseconds (4096 to a millisecond)", got-base)
	}
}

func TestAClockThatReadsABitBehindKeepsTheOrderAndOneSetBackFurtherIsTrusted(t *testing.T) {
	var g Gen
	first := g.New(t0.Add(10 * time.Second))
	small := g.New(t0.Add(10*time.Second - 900*time.Millisecond))
	if small.Compare(first) <= 0 {
		t.Fatalf("a clock 900 ms behind made %s, which sorts before %s", small, first)
	}
	big := g.New(t0)
	if got := msOf(big); got != t0.UnixMilli() {
		t.Fatalf("a clock set back 10 s made %d ms, want the clock's %d", got, t0.UnixMilli())
	}
}

func TestIdentifiersMadeByManyGoroutinesAreAllDistinct(t *testing.T) {
	var g Gen
	const n, per = 8, 5000
	out := make([][]uuid.UUID, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range per {
				out[i] = append(out[i], g.New(t0))
			}
		}()
	}
	wg.Wait()
	seen := map[uuid.UUID]bool{}
	for _, s := range out {
		for _, u := range s {
			if seen[u] {
				t.Fatalf("%s was made twice", u)
			}
			seen[u] = true
		}
	}
}

func TestMakingAnIdentifierAllocatesNothing(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	var g Gen
	if got := testing.AllocsPerRun(1000, func() { g.New(t0) }); got != 0 {
		t.Fatalf("allocs = %v, want 0", got)
	}
}
