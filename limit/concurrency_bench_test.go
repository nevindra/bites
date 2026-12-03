package limit

import (
	"context"
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/internal/servehook"
	"io"
	"testing"
	"time"

	"github.com/nevindra/bites/internal/clock"
	"github.com/nevindra/bites/internal/memconn"
)

// BenchmarkAConcurrencyWithAFreeSlot is the cost of the limiter's fast path under
// parallel load, against a middleware that does nothing, on in-memory connections (ADR 0091).
func BenchmarkAConcurrencyWithAFreeSlot(b *testing.B) {
	pass := bites.MiddlewareFunc(func(ctx context.Context, _ bites.Request, next bites.Next) (bites.Response, error) {
		return next.Call(ctx), nil
	})
	for _, tc := range []struct {
		name string
		mw   bites.Middleware
	}{
		{"empty middleware", pass},
		{"limiter", NewConcurrency(ConcurrencyOptions{Name: "bench", Limit: 1 << 20})},
	} {
		b.Run(tc.name, func(b *testing.B) {
			app := bites.New(bites.Options{Clock: clock.NewFake(time.Now()), Logger: quiet()})

			app.Public().Get("/users/{id}", func(_ context.Context, in GetPlain) (budgetOut, error) { return budgetOut{ID: in.ID}, nil }, bites.Use(tc.mw))
			ln := memconn.Listen(servehook.Clock(app).(bites.Clock))
			go app.Serve(context.Background(), ln)
			defer servehook.Close(app)
			request := []byte("GET /users/42 HTTP/1.1\r\nHost: x\r\n\r\n")
			b.ReportAllocs()
			b.RunParallel(func(pb *testing.PB) {
				c, err := ln.Dial(memconn.Addr{Name: "203.0.113.9:4000"})
				if err != nil {
					b.Error(err)
					return
				}
				defer c.Close()
				buf := make([]byte, 4096)
				want := 0
				for pb.Next() {
					c.Write(request)
					if want == 0 {
						want, _ = c.Read(buf)
						continue
					}
					io.ReadFull(c, buf[:want])
				}
			})
		})
	}
}
