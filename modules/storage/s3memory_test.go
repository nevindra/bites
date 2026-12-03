package storage_test

import (
	"context"
	"io"
	"runtime"
	"testing"
	"time"

	"github.com/nevindra/bites/modules/storage"
)

func TestAnS3PutAndOpenOfALargeObjectHoldOnlyTheBufferOfAPart(t *testing.T) {
	if testing.Short() {
		t.Skip("-short")
	}
	const size = 128 << 20
	ctx := context.Background()
	for name, put := range map[string]int64{"a known size streams in one request": size, "an unknown size streams in parts of 8 MiB": 0} {
		t.Run(name, func(t *testing.T) {
			s := newS3(0)(t)
			var peak uint64
			stop, done := make(chan struct{}), make(chan struct{})
			runtime.GC()
			var base runtime.MemStats
			runtime.ReadMemStats(&base)
			go func() {
				defer close(done)
				var m runtime.MemStats
				for {
					select {
					case <-stop:
						return
					case <-time.After(5 * time.Millisecond):
						runtime.ReadMemStats(&m)
						peak = max(peak, m.HeapAlloc)
					}
				}
			}()
			_, err := s.Put(ctx, "big.bin", io.LimitReader(patternReader{}, size), storage.PutOptions{Size: put})
			if err != nil {
				t.Fatal(err)
			}
			r, err := s.Open(ctx, "big.bin")
			if err != nil {
				t.Fatal(err)
			}
			n, err := io.Copy(io.Discard, r)
			r.Close()
			close(stop)
			<-done
			if err != nil || n != size {
				t.Fatalf("read %d, %v", n, err)
			}
			grown := int64(peak) - int64(base.HeapAlloc)
			t.Logf("%s: a Put and an Open of %d MiB grew the heap by at most %d KiB", name, size>>20, grown>>10)
			if grown > 40<<20 {
				t.Fatalf("heap grew by %d bytes for a %d byte object", grown, size)
			}
		})
	}
}
