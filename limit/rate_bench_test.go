package limit

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/internal/clock"
	"github.com/nevindra/bites/internal/memconn"
	"github.com/nevindra/bites/internal/servehook"
)

// BenchmarkRate is the CPU of a typed JSON POST behind a Rate in memory, over in-memory
// connections on the real clock: one client address, and ten thousand (ADR 0055). These were the
// RateLimiter rows of the core's BenchmarkExploreSecurity before the limiters moved here.
func BenchmarkRate(b *testing.B) {
	const target = "/users/42?expand=true&page=3"
	req := post(target, typedBody)
	b.Run("1key", func(b *testing.B) {
		app := bites.New(bites.Options{Clock: clock.Real(), Logger: quiet()})

		app.Use(NewRate(RateOptions{Name: "bench", Limit: 1_000_000_000, Period: time.Second}))
		app.Public().Post("/users/{id}", budgetHandler)
		ln := memconn.Listen(servehook.Clock(app).(bites.Clock))
		go app.Serve(context.Background(), ln)
		defer servehook.Close(app)
		var mu sync.Mutex
		dial := func() (net.Conn, *bufio.Reader) {
			mu.Lock()
			defer mu.Unlock()
			c, err := ln.Dial(memconn.Addr{Name: "203.0.113.9:4000"})
			if err != nil {
				b.Fatal(err)
			}
			return c, bufio.NewReaderSize(c, 8192)
		}
		c, br := dial()
		c.Write(req)
		if code, err := benchRead(br); err != nil || code != 200 {
			b.Fatalf("first answer: %d %v", code, err)
		}
		c.Close()
		b.ReportAllocs()
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			c, br := dial()
			defer c.Close()
			for pb.Next() {
				c.Write(req)
				if _, err := benchRead(br); err != nil {
					b.Error(err)
					return
				}
			}
		})
	})
	b.Run("10000addrs", func(b *testing.B) {
		const n = 10000
		app := bites.New(bites.Options{Clock: clock.Real(), Logger: quiet()})

		app.Use(NewRate(RateOptions{Name: "bench", Limit: 1_000_000_000, Period: time.Second}))
		app.Public().Post("/users/{id}", budgetHandler)
		ln := memconn.Listen(servehook.Clock(app).(bites.Clock))
		go app.Serve(context.Background(), ln)
		defer servehook.Close(app)
		conns := make([]net.Conn, n)
		brs := make([]*bufio.Reader, n)
		for i := range conns {
			c, err := ln.Dial(memconn.Addr{Name: fmt.Sprintf("10.%d.%d.%d:4000", i>>16&255, i>>8&255, i&255)})
			if err != nil {
				b.Fatal(err)
			}
			conns[i], brs[i] = c, bufio.NewReaderSize(c, 512)
			defer c.Close()
		}
		conns[0].Write(req)
		if code, err := benchRead(brs[0]); err != nil || code != 200 {
			b.Fatalf("%d %v", code, err)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			j := i % n
			conns[j].Write(req)
			if _, err := benchRead(brs[j]); err != nil {
				b.Fatal(err)
			}
		}
	})
}

// benchRead reads one answer with a Content-Length body and returns its status code.
func benchRead(br *bufio.Reader) (int, error) {
	line, err := br.ReadSlice('\n')
	if err != nil {
		return 0, err
	}
	code, _ := strconv.Atoi(string(line[9:12]))
	cl := 0
	for {
		line, err = br.ReadSlice('\n')
		if err != nil {
			return 0, err
		}
		if len(line) == 2 {
			break
		}
		if len(line) > 16 && (line[0] == 'C' || line[0] == 'c') && strings.EqualFold(string(line[:15]), "content-length:") {
			cl, _ = strconv.Atoi(strings.TrimSpace(string(line[15:])))
		}
	}
	_, err = br.Discard(cl)
	return code, err
}
