package realtime_test

import (
	"bytes"
	"context"
	"net"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/internal/clock"
	"github.com/nevindra/bites/internal/memconn"
	"github.com/nevindra/bites/internal/servehook"
	"github.com/nevindra/bites/realtime"
)

// openReaders serves the event stream of key "1" of rooms over memory and opens n readers of it,
// each drained by a goroutine into a buffer of its own, so reading them allocates nothing.
func openReaders(t *testing.T, rooms *realtime.Topics[wsOut], n int) {
	t.Helper()
	app := bites.New(bites.Options{Clock: clock.NewFake(time.Now()), Logger: quiet()})

	app.Public().Get("/events", func(context.Context, Empty) (bites.Events[wsOut], error) { return rooms.Events("1") })
	ln := memconn.Listen(servehook.Clock(app).(bites.Clock))
	go app.Serve(context.Background(), ln)
	t.Cleanup(func() { servehook.Close(app) })
	for range n {
		c, err := ln.Dial(memconn.Addr{Name: "203.0.113.9:4000"})
		if err != nil {
			t.Fatal(err)
		}
		c.Write([]byte("GET /events HTTP/1.1\r\nHost: x\r\n\r\n"))
		opened := make(chan struct{})
		go drain(c, opened)
		select {
		case <-opened:
		case <-time.After(5 * time.Second):
			t.Fatal("the stream did not open")
		}
	}
	waitFor(t, "every reader to join", func() bool { return rooms.Keys() == 1 })
}

// drain reads c until it ends, closing opened once the stream's opening comment has arrived.
func drain(c net.Conn, opened chan struct{}) {
	buf := make([]byte, 32<<10)
	got := 0
	for {
		n, err := c.Read(buf[got:])
		if err != nil {
			return
		}
		if opened != nil {
			got += n
			if bytes.Contains(buf[:got], []byte(": open\n")) {
				close(opened)
				opened, got = nil, 0
			}
			continue
		}
	}
}

// ADR 0038 and ADR 0003: a message to a key is encoded once for all of its event readers, and a
// reader that keeps up queues it into a slice it reuses, so a Publish costs the one shared frame
// whatever the number of readers.
func TestAPublishToEventReadersEncodesTheEventOnceAndCostsTheSameForOneReaderAsForTen(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	measure := func(n int) float64 {
		rooms := realtime.NewTopics[wsOut]("t.", realtime.NewLocalBroker(), realtime.TopicsOptions[wsOut]{})
		openReaders(t, rooms, n)
		v := wsOut{Text: "hello"}
		for range 200 {
			rooms.Publish("1", v)
		}
		time.Sleep(100 * time.Millisecond)
		return testing.AllocsPerRun(1000, func() { rooms.Publish("1", v) })
	}
	one, ten := measure(1), measure(10)
	t.Logf("allocations per Publish to event readers: 1 reader %v, 10 readers %v", one, ten)
	if one > 1 || ten > 1 {
		t.Fatalf("allocs/Publish is %v for 1 reader and %v for 10, want at most 1 (the event, built once and shared)", one, ten)
	}
}
