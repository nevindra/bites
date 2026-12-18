package session

import (
	"testing"

	"github.com/nevindra/bites"
)

func BenchmarkSessionKeyAEADParallel(b *testing.B) {
	var raw bites.Key
	for i := range raw {
		raw[i] = byte(i + 1)
	}
	k := &sessionKey{raw: raw}
	const cur uint32 = 500_000
	const prev uint32 = cur - 1
	// Warm both epochs.
	_ = k.aead("__Host-session", prev, cur-24)
	_ = k.aead("__Host-session", cur, cur-24)
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			ep := cur
			if i&7 == 0 {
				ep = prev
			}
			i++
			if k.aead("__Host-session", ep, cur-24) == nil {
				b.Fatal("nil aead")
			}
		}
	})
}
