package job_test

import (
	"context"
	"io"
	"net"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/internal/clock"
	"github.com/nevindra/bites/internal/memconn"
	"github.com/nevindra/bites/internal/servehook"
	"github.com/nevindra/bites/job"
)

func TestARouteBesideACronKeepsTheRequestAllocationsAtTwo(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	// A request sent before the Components have started is answered 503 (ADR 0079), so this one is
	// sent again on a new connection until it is served.
	app := bites.New(bites.Options{Clock: clock.NewFake(time.Now()), Logger: quiet()})
	app.Manage(job.Cron("nightly", "CRON_TZ=UTC 30 2 * * *", func(context.Context) error { return nil }))
	app.Public().Post("/users/{id}", budgetHandler)
	ln := memconn.Listen(servehook.Clock(app).(bites.Clock))
	go app.Serve(context.Background(), ln)
	t.Cleanup(func() { servehook.Close(app) })
	request := post("/users/42?expand=true&page=3", typedBody)
	dial := func() net.Conn {
		c, err := ln.Dial(memconn.Addr{Name: "203.0.113.9:4000"})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	svcEventually(t, "the app to serve its routes", func() bool {
		c := dial()
		defer c.Close()
		c.Write(request)
		status := make([]byte, len("HTTP/1.1 200"))
		_, err := io.ReadFull(c, status)
		return err == nil && string(status) == "HTTP/1.1 200"
	})
	got := keepAlive(t, dial(), request, "HTTP/1.1 200 OK")
	t.Logf("allocations per request, typed JSON POST beside a Cron: %v", got)
	if got != 2 {
		t.Fatalf("allocs/request = %v, want exactly 2 (ADR 0092: a Cron adds nothing to the request path)", got)
	}
}
