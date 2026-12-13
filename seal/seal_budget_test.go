package seal_test

import (
	"context"
	"testing"
	"time"

	"github.com/nevindra/bites/seal"
)

// The cost of a sealed value (ADR 0108, a row of ADR 0003): the Sealer is not on the request path
// unless the application opens a value in a handler or a Provider, and then it costs what it
// allocates. Nothing is pooled and nothing is kept.

type sealBenchValue struct {
	UserID int64  `json:"user_id"`
	Scope  string `json:"scope"`
}

func sealBenchSealer() *seal.Sealer[sealBenchValue] {
	return seal.NewSealer[sealBenchValue]("bench", sealKey(1), sealKey(2))
}

func TestSealingAndOpeningAValueAllocateASmallFixedNumber(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	s := sealBenchSealer()
	v := sealBenchValue{UserID: 42, Scope: "read write"}
	exp := time.Now().Add(time.Hour)
	text, _ := s.Seal(v, exp)
	ctx := context.Background()
	sealed := testing.AllocsPerRun(1000, func() { s.Seal(v, exp) })
	opened := testing.AllocsPerRun(1000, func() { s.Open(ctx, text) })
	t.Logf("Seal: %v allocations, Open: %v allocations", sealed, opened)
	if sealed > 8 {
		t.Errorf("Seal allocs = %v, want at most 8", sealed)
	}
	if opened > 3 {
		t.Errorf("Open allocs = %v, want at most 3", opened)
	}
}

func BenchmarkSeal(b *testing.B) {
	s := sealBenchSealer()
	v := sealBenchValue{UserID: 42, Scope: "read write"}
	exp := time.Now().Add(time.Hour)
	b.ReportAllocs()
	for b.Loop() {
		s.Seal(v, exp)
	}
}

func BenchmarkOpen(b *testing.B) {
	s := sealBenchSealer()
	text, _ := s.Seal(sealBenchValue{UserID: 42, Scope: "read write"}, time.Now().Add(time.Hour))
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		s.Open(ctx, text)
	}
}
