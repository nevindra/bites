package idgen

import (
	"testing"
	"time"
	"uuid"
)

func BenchmarkNewUUIDv7(b *testing.B) {
	var g Gen
	b.ReportAllocs()
	for b.Loop() {
		g.New(t0)
	}
}

func BenchmarkNewULID(b *testing.B) {
	var g Gen
	b.ReportAllocs()
	for b.Loop() {
		g.ULID(t0)
	}
}

func BenchmarkStandardLibraryNewV7(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		uuid.NewV7()
	}
}

func BenchmarkNewUUIDv7Parallel(b *testing.B) {
	var g Gen
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			g.New(time.Now())
		}
	})
}
