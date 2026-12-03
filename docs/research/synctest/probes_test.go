package synctest_test

import (
	"bufio"
	"context"
	"net"
	"os"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
)

// Negative probes: each is run on its own (PROBE=name), because some are meant to hang or panic.
func probe(t *testing.T, name string, f func(t *testing.T)) {
	if os.Getenv("PROBE") != name {
		t.Skip("PROBE=" + name + " runs this")
	}
	f(t)
}

func slowApp() *bites.App {
	app := bites.New()
	app.Public()
	app.Get("/slow", func(ctx context.Context, _ empty) (user, error) {
		select {
		case <-time.After(10 * time.Second):
			return user{}, nil
		case <-ctx.Done():
			return user{}, context.Cause(ctx)
		}
	}, bites.Use(bites.Timeout(2*time.Second)))
	return app
}

// P1: the server is started OUTSIDE the bubble (a shared helper, TestMain, a package-level var),
// the requests are made inside it.
func TestProbeServerStartedOutsideTheBubble(t *testing.T) {
	probe(t, "outside", func(t *testing.T) {
		srv := bitetest.Start(t, slowApp())
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			r := srv.Do(bitetest.Request{Method: "GET", Target: "/slow"})
			t.Logf("status %d after %v of the bubble's time", r.Status, time.Since(start))
		})
	})
}

// P2: a real TCP listener in the bubble, a real client socket, Timeout 2s.
func TestProbeRealTCPInTheBubble(t *testing.T) {
	probe(t, "tcp", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			app := slowApp()
			go app.Serve(ln)
			c, err := net.Dial("tcp", ln.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			c.Write([]byte("GET /slow HTTP/1.1\r\nHost: x\r\n\r\n"))
			start := time.Now()
			line, err := bufio.NewReader(c).ReadString('\n')
			t.Logf("%q %v after %v of the bubble's time", line, err, time.Since(start))
			c.Close()
			app.Close()
		})
	})
}

// P3: the pgx pool made OUTSIDE the bubble, used inside.
func TestProbePoolOutsideTheBubble(t *testing.T) {
	probe(t, "pool", func(t *testing.T) {
		pool, err := pgxpool.New(context.Background(), os.Getenv("BITES_PG_URL"))
		if err != nil {
			t.Fatal(err)
		}
		defer pool.Close()
		synctest.Test(t, func(t *testing.T) {
			var one int
			if err := pool.QueryRow(context.Background(), `SELECT 1`).Scan(&one); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Hour)
			if err := pool.QueryRow(context.Background(), `SELECT 2`).Scan(&one); err != nil {
				t.Fatal(err)
			}
			t.Logf("ok %d", one)
		})
	})
}

// P4: a goroutine of the application that is never stopped.
func TestProbeLeakedGoroutine(t *testing.T) {
	probe(t, "leak", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			go func() {
				for range time.Tick(time.Second) {
				}
			}()
			go func() { select {} }()
		})
	})
}

// P5: t.Parallel inside the bubble, and a bubble that starts at 2000-01-01.
func TestProbeParallelAndEpoch(t *testing.T) {
	probe(t, "parallel", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			t.Logf("epoch %v", time.Now().UTC())
			t.Parallel()
		})
	})
}

// P6: moving to the date bitetest.NewClock starts at, and past it.
func TestProbeJumpToDate(t *testing.T) {
	probe(t, "jump", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			want := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			time.Sleep(time.Until(want))
			t.Logf("now %v", time.Now().UTC())
		})
	})
}
