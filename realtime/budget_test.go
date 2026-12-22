package realtime_test

import (
	"bytes"
	"context"
	"net"
	"runtime"
	"strings"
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

// ADR 0037: a queue is charged the bytes it makes the server hold. A route that has sent one large
// message sizes its buffers by it, so a small message queued in such a buffer would hold 4 KiB and be
// charged fourteen bytes, and a client that never reads would hold hundreds of MiB under a 1 MiB
// SendQueue. What a queued message may hold beyond its own bytes is a constant, the queue's own
// record of it, whether 5,000 are waiting or 50,000.
func TestAQueueOfSmallMessagesHoldsTheirBytesAndNotTheBuffersALargeMessageSizedBefore(t *testing.T) {
	const overhead = 96 // a queued message's slice, the room its queue grew by, and the allocator's rounding
	compress := func(o *bites.Options) { o.WebSocketCompression = &bites.WebSocketCompression{MinSize: 16} }
	for _, c := range []struct {
		name  string
		small string // the message queued many times
		size  int    // the bytes one takes on the wire
		opts  []func(*bites.Options)
		ext   []string
		send  func(rooms *realtime.Topics[wsOut], s *bites.Socket[wsOut]) func(wsOut) error
	}{
		{"Socket.Send", "a", 14, nil, nil, func(_ *realtime.Topics[wsOut], s *bites.Socket[wsOut]) func(wsOut) error { return s.Send }},
		{"Socket.Send with compression", strings.Repeat("a", 200), 20, []func(*bites.Options){compress}, []string{"Sec-WebSocket-Extensions: permessage-deflate"},
			func(_ *realtime.Topics[wsOut], s *bites.Socket[wsOut]) func(wsOut) error { return s.Send }},
		{"Topics.Publish to a Socket", "a", 14, nil, nil, func(rooms *realtime.Topics[wsOut], _ *bites.Socket[wsOut]) func(wsOut) error {
			return func(v wsOut) error { return rooms.Publish("1", v) }
		}},
		{"Topics.Publish to a Socket with compression", strings.Repeat("a", 200), 20, []func(*bites.Options){compress}, []string{"Sec-WebSocket-Extensions: permessage-deflate"},
			func(rooms *realtime.Topics[wsOut], _ *bites.Socket[wsOut]) func(wsOut) error {
				return func(v wsOut) error { return rooms.Publish("1", v) }
			}},
		{"Topics.Publish to an event reader", "a", 20, nil, nil, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, n := range []int{5_000, 50_000} {
				rooms := local[wsOut]()
				socks := make(chan *bites.Socket[wsOut], 1)
				srv, _, _ := startWS(t, func(app *bites.App) {
					app.Public().Get("/rooms/{room}/events", func(_ context.Context, in watchIn) (bites.Events[wsOut], error) { return rooms.Events(in.Room) })
					app.Public().WebSocket("/ws", func(_ context.Context, _ Empty, s *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
						socks <- s
						return bites.Inbox[wsMsg]{}, rooms.Subscribe("1", s)
					})
				}, c.opts...)
				var send func(wsOut) error
				if c.send == nil {
					stalled(t, srv, rooms, "1")
					send = func(v wsOut) error { return rooms.Publish("1", v) }
				} else {
					w := memWS(t, srv, "/ws", c.ext...)
					if c.ext != nil && w.hdr["sec-websocket-extensions"] == "" {
						t.Fatal("compression was not negotiated")
					}
					send = c.send(rooms, <-socks)
				}
				if err := send(wsOut{Text: strings.Repeat("x", 4000)}); err != nil {
					t.Fatal(err)
				}
				before := liveHeap()
				for i := range n {
					if err := send(wsOut{Text: c.small}); err != nil {
						t.Fatalf("message %d, within Limits.SendQueue, was refused: %v", i, err)
					}
				}
				held, most := liveHeap()-before, int64(n)*int64(c.size+overhead)
				t.Logf("%d messages of at most %d bytes hold %d bytes, %d each", n, c.size, held, held/int64(n))
				if rooms.Keys() != 1 {
					t.Fatal("the reader was closed while it was within Limits.SendQueue")
				}
				if held > most {
					t.Fatalf("%d queued messages of at most %d bytes hold %d bytes, want at most %d", n, c.size, held, most)
				}
				runtime.KeepAlive(srv)
			}
		})
	}
}

// liveHeap is the bytes of the objects a collection leaves.
func liveHeap() int64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return int64(m.HeapAlloc)
}
