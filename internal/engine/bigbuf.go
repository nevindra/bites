package engine

import (
	"math/bits"
	"sync"
)

// Body buffers past maxPooled. A scratch keeps only a buffer of at most maxPooled, so one large
// answer does not stay with a scratch that then serves small ones; a larger body buffer goes back
// to one of these pools by its size class instead of to the garbage collector, and Reserve takes
// one for an answer whose size the framework expects. A sync.Pool lets go of what was not taken
// again within two collections, so the pools hold what the current load uses and no more.
const (
	bigMinShift = 17 // the smallest class, 128 KiB: twice maxPooled
	bigMaxShift = 23 // the largest class, 8 MiB; a larger buffer is not kept
)

var (
	bigBufs    [bigMaxShift - bigMinShift + 1]sync.Pool
	bigHdrPool = sync.Pool{New: func() any { return new([]byte) }}
)

// takeBig returns an empty buffer whose capacity is at least n.
func takeBig(n int) []byte {
	n = max(n, 1) // uint(n-1) of 0 is every bit set
	k := max(bits.Len(uint(n-1)), bigMinShift)
	if k > bigMaxShift {
		return make([]byte, 0, n)
	}
	if p, ok := bigBufs[k-bigMinShift].Get().(*[]byte); ok {
		b := (*p)[:0]
		*p = nil
		bigHdrPool.Put(p)
		return b
	}
	return make([]byte, 0, 1<<k)
}

// putBig gives b back to the class its capacity fills; a buffer below the smallest class or
// above the largest is left to the collector.
func putBig(b []byte) {
	k := bits.Len(uint(cap(b))) - 1 // the largest class b can hold
	// The second test is on the capacity and not on k: k is bigMaxShift for every capacity under
	// twice the largest class, which takeBig could hand out only half of.
	if k < bigMinShift || cap(b) > 1<<bigMaxShift {
		return
	}
	p := bigHdrPool.Get().(*[]byte)
	*p = b[:0]
	bigBufs[k-bigMinShift].Put(p)
}
