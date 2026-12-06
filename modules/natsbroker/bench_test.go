package natsbroker_test

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/modules/natsbroker"
)

// BenchmarkPublish measures confirmed publishes: each op is one Publish that returned nil, with 1
// and 64 publishers at once (the 64 case is where flushes are shared).
func BenchmarkPublish(b *testing.B) {
	u := os.Getenv("BITES_NATS_URL")
	if u == "" {
		b.Skip("BITES_NATS_URL names no NATS server, so this benchmark that needs one is skipped")
	}
	for _, par := range []int{1, 64} {
		b.Run(fmt.Sprintf("publishers=%d", par), func(b *testing.B) {
			br := natsbroker.New(natsbroker.Options{URL: bites.NewSecret(u), Prefix: fmt.Sprintf("bench%d", os.Getpid()), Log: slog.New(slog.DiscardHandler)})
			go br.Run(context.Background())
			defer br.Close()
			for !br.Ready() {
				time.Sleep(5 * time.Millisecond)
			}
			payload := []byte("hello")
			b.SetParallelism(max(1, par/runtime.GOMAXPROCS(0)))
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					if err := br.Publish(context.Background(), "bench.x", payload); err != nil {
						b.Error(err)
						return
					}
				}
			})
		})
	}
}
