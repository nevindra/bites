package synctest_test

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
)

type wsIn struct{ Path struct{ ID int64 } }
type wsMsg struct{ Text string }
type wsOut struct {
	Text string `json:"text"`
}

func startEcho(t *testing.T) *bitetest.Server {
	app := bites.New()
	app.Public()
	app.WebSocket("/rooms/{id}", func(_ context.Context, _ wsIn, s *bites.Socket[wsOut]) (bites.Inbox[wsOut, wsMsg], error) {
		return bites.Inbox[wsOut, wsMsg]{
			OnMessage: func(_ context.Context, _ *bites.Socket[wsOut], m wsMsg) error { return s.Send(wsOut{Text: m.Text}) },
		}, nil
	})
	return bitetest.Start(t, app)
}

// time.Sleep replaces clk.Advance: the wheel's one timer is a time.AfterFunc made in the bubble.
func TestWebSocketHeartbeatInABubble(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		srv := startEcho(t)
		alive := srv.DialWS(bitetest.WSRequest{Target: "/rooms/1"})
		for range 5 {
			time.Sleep(30 * time.Second)
			alive.ReadPing()
			alive.SendText(`{"text":"alive"}`)
			alive.ReadText()
		}
		dead := srv.DialWS(bitetest.WSRequest{Target: "/rooms/2", NoAutoPong: true})
		for range 2 {
			time.Sleep(30 * time.Second)
			dead.ReadPing()
		}
		time.Sleep(30 * time.Second)
		dead.ExpectClose(1008)
	})
}
