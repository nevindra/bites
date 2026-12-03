// The memory a topic costs, for a design that counts them (a topic per User, per room, per
// conversation): a key of a realtime.Topics with its first Socket, what is left once it leaves,
// each further Socket in a key, and a SubscribeUnless function. Run:
//
//	go test -run TestTopicsKeyCost -v -count=1
package topiccost

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"runtime"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/realtime"
)

type frame struct {
	Kind string `json:"kind"`
	Text string `json:"text,omitempty"`
}

func heap() uint64 {
	var m runtime.MemStats
	for range 3 {
		runtime.GC()
	}
	runtime.ReadMemStats(&m)
	return m.HeapAlloc
}

// sockets opens n sockets and returns their server ends.
func sockets(t *testing.T, n int) []*bites.Socket[frame] {
	got := make(chan *bites.Socket[frame], n)
	app := bites.New(bites.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	app.Public()
	app.WebSocket("/ws", func(_ context.Context, _ struct{}, s *bites.Socket[frame]) (bites.Inbox[frame, struct{}], error) {
		got <- s
		return bites.Inbox[frame, struct{}]{}, nil
	})
	srv := bitetest.Start(t, app)
	out := make([]*bites.Socket[frame], 0, n)
	for range n {
		srv.DialWS(bitetest.WSRequest{Target: "/ws", Timeout: 30 * time.Second})
		out = append(out, <-got)
	}
	return out
}

// TestTopicsKeyCost is what a key of a Topics costs while it has a Socket here, on a brokered
// family and on a LocalBroker, what is left once its last Socket leaves, what each further Socket
// in a key adds, and what a SubscribeUnless function adds to a Socket already in a key.
func TestTopicsKeyCost(t *testing.T) {
	const n = 2000
	socks := sockets(t, n)
	bus := bitetest.NewBroker()
	realtime.NewTopics("warm.", bus, realtime.TopicsOptions[frame]{}) // the payload plans, compiled once per type
	skip := func(frame) bool { return false }
	keys := make([]string, n)
	for i := range keys {
		keys[i] = fmt.Sprint(i)
	}
	var keep []*realtime.Topics[frame]
	for round := range 5 {
		users := realtime.NewTopics(fmt.Sprintf("user.%d.", round), bus, realtime.TopicsOptions[frame]{})
		local := realtime.NewTopics(fmt.Sprintf("local.%d.", round), realtime.NewLocalBroker(), realtime.TopicsOptions[frame]{})
		rooms := realtime.NewTopics(fmt.Sprintf("room.%d.", round), bus, realtime.TopicsOptions[frame]{})
		h0 := heap()
		for i, s := range socks { // a topic per User: each socket is the first of its own key, made here as an application would
			users.Subscribe(fmt.Sprint(i), s)
		}
		h1 := heap()
		for i, s := range socks {
			users.Unsubscribe(keys[i], s)
		}
		h2 := heap()
		for i, s := range socks {
			local.Subscribe(keys[i], s)
		}
		h3 := heap()
		rooms.Subscribe("1", socks[0])
		h4 := heap()
		for _, s := range socks[1:] { // one room every socket is in
			rooms.Subscribe("1", s)
		}
		h5 := heap()
		for _, s := range socks {
			rooms.SubscribeUnless("1", s, skip)
		}
		h6 := heap()
		per := func(a, b uint64, k int) float64 { return float64(int64(b)-int64(a)) / float64(k) }
		t.Logf("round %d: a key of a brokered Topics with its Socket %.0f B, left after its last Socket leaves %.0f B (keys %d), a key on a LocalBroker with its Socket %.0f B, each further Socket in a key %.0f B, a SubscribeUnless function %.0f B",
			round, per(h0, h1, n), per(h0, h2, n), users.Keys(), per(h2, h3, n), per(h4, h5, n-1), per(h5, h6, n))
		for i, s := range socks {
			local.Unsubscribe(keys[i], s)
			rooms.Unsubscribe("1", s)
		}
		keep = append(keep, users, local, rooms)
	}
	runtime.KeepAlive(keep)
}
