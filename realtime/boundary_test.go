package realtime_test

import (
	"context"
	"errors"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/realtime"
)

// The rows of the boundary table (issue #215) for TopicsOptions: each holds at the number and one
// past it.

// TopicsOptions.MaxPayload: "the largest encoded message in bytes, checked on Publish and on what
// arrives. Zero means 1 MiB, whatever the Broker accepts".
func TestTopicsOptionsMaxPayloadHoldsAtItAndOnePastIt(t *testing.T) {
	const empty = len(`{"text":""}`)
	for _, m := range []struct{ set, stated int }{{64, 64}, {0, 1 << 20}, {4 << 20, 4 << 20}, {math.MaxInt, math.MaxInt}} {
		t.Run("MaxPayload "+strconv.Itoa(m.stated), func(t *testing.T) {
			bus := bitetest.NewBroker()
			rooms := realtime.NewTopics[wsOut]("room.", bus, realtime.TopicsOptions[wsOut]{MaxPayload: m.set, Log: quiet()})
			bitetest.New(t, bites.New(bites.Options{}))
			got := make(chan int, 4)
			stop, err := rooms.Listen("4", func(v wsOut) { got <- len(v.Text) + empty })
			if err != nil {
				t.Fatalf("Listen returned %v", err)
			}
			defer stop()
			arrives := func(what string, n int) {
				t.Helper()
				select {
				case size := <-got:
					if size != n {
						t.Fatalf("%s: a message of %d bytes arrived, want %d", what, size, n)
					}
				case <-time.After(5 * time.Second):
					t.Fatalf("%s: a message of %d bytes, at MaxPayload %d, did not arrive", what, n, m.stated)
				}
			}
			at := min(m.stated, 5<<20)
			if err := rooms.Publish("4", wsOut{Text: strings.Repeat("x", at-empty)}); err != nil {
				t.Fatalf("Publish of %d bytes with MaxPayload %d returned %v", at, m.stated, err)
			}
			arrives("published here", at)
			if at < m.stated {
				return
			}
			var pe *realtime.PayloadError
			if err := rooms.Publish("4", wsOut{Text: strings.Repeat("x", at+1-empty)}); !errors.As(err, &pe) || pe.Limit != m.stated {
				t.Fatalf("Publish of %d bytes, one past MaxPayload %d, returned %v", at+1, m.stated, err)
			}
			// What another instance published is held to the same number.
			for _, n := range []int{at + 1, at} {
				if err := bus.Publish(context.Background(), "room.4", []byte(`{"text":"`+strings.Repeat("y", n-empty)+`"}`)); err != nil {
					t.Fatalf("the broker refused %d bytes: %v", n, err)
				}
			}
			arrives("from the broker, after one past it was dropped", at)
		})
	}
}

// TopicsOptions.MaxKeys: "the most keys the family holds at once on this instance ... 1,000,000
// when zero ... A Subscribe, SubscribeUnless or Listen that would make a key past it returns an
// error wrapping ErrTooManyKeys and adds nothing ... A key already held is always joined." The
// default is not filled here: a million topics is not a cheap row.
func TestTopicsOptionsMaxKeysHoldsAtItAndOnePastIt(t *testing.T) {
	for _, m := range []struct{ set, stated int }{{1, 1}, {100, 100}, {math.MaxInt, math.MaxInt}} {
		t.Run("MaxKeys "+strconv.Itoa(m.stated), func(t *testing.T) {
			rooms := realtime.NewTopics[wsOut]("room.", realtime.NewLocalBroker(), realtime.TopicsOptions[wsOut]{MaxKeys: m.set, Log: quiet()})
			bitetest.New(t, bites.New(bites.Options{}))
			listen := func(key int) error {
				_, err := rooms.Listen(strconv.Itoa(key), func(wsOut) {})
				return err
			}
			n := min(m.stated, 1000)
			for i := range n {
				if err := listen(i); err != nil {
					t.Fatalf("key %d of MaxKeys %d returned %v", i+1, m.stated, err)
				}
			}
			if n < m.stated {
				return
			}
			if err := listen(n); !errors.Is(err, realtime.ErrTooManyKeys) {
				t.Fatalf("key %d, one past MaxKeys %d, returned %v", n+1, m.stated, err)
			}
			if err := listen(0); err != nil {
				t.Fatalf("a key already held was not joined at MaxKeys %d: %v", m.stated, err)
			}
		})
	}
}

// TopicsOptions.MaxKeysPerSocket: "the most topics one Socket is in at once ... A Subscribe that
// would take a Socket past it returns an error wrapping ErrTooManyKeys and adds nothing". 256
// when zero.
func TestTopicsOptionsMaxKeysPerSocketHoldsAtItAndOnePastIt(t *testing.T) {
	for _, m := range []struct{ set, stated int }{{1, 1}, {0, 256}, {1000, 1000}, {math.MaxInt, math.MaxInt}} {
		t.Run("MaxKeysPerSocket "+strconv.Itoa(m.stated), func(t *testing.T) {
			rooms := realtime.NewTopics[wsOut]("room.", realtime.NewLocalBroker(), realtime.TopicsOptions[wsOut]{MaxKeysPerSocket: m.set, Log: quiet()})
			got := make(chan error, 1)
			n := min(m.stated, 1000)
			c, _, _ := startWS(t, func(app *bites.App) {
				app.Public().WebSocket("/ws", func(_ context.Context, _ struct{}, s *bites.Socket[wsOut]) (bites.Inbox[wsMsg], error) {
					var err error
					for i := range n {
						if e := rooms.Subscribe(strconv.Itoa(i), s); e != nil && err == nil {
							err = e
						}
					}
					if err == nil && n == m.stated {
						if e := rooms.Subscribe("one more", s); !errors.Is(e, realtime.ErrTooManyKeys) {
							err = errors.Join(errors.New("one topic past the number was joined"), e)
						} else {
							err = rooms.Subscribe("0", s) // a topic it is already in
						}
					}
					got <- err
					return bites.Inbox[wsMsg]{}, nil
				})
			})
			memWS(t, c, "/ws")
			select {
			case err := <-got:
				if err != nil {
					t.Fatalf("a socket in %d topics with MaxKeysPerSocket %d: %v", n, m.stated, err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the socket did not join its topics")
			}
		})
	}
}
