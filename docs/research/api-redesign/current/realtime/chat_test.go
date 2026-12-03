package main

import (
	"strings"
	"testing"

	"github.com/nevindra/bites/bitetest"
)

func TestChat(t *testing.T) {
	t.Run("a message reaches the sockets of its room only", func(t *testing.T) {
		srv := bitetest.Start(t, newApp(bitetest.NewBroker()))
		ada := srv.DialWS(bitetest.WSRequest{Target: "/rooms/lobby/ws?name=ada"})
		bob := srv.DialWS(bitetest.WSRequest{Target: "/rooms/lobby/ws?name=bob"})
		eve := srv.DialWS(bitetest.WSRequest{Target: "/rooms/other/ws?name=eve"})

		ada.SendJSON(Say{Text: "hello"})
		for _, ws := range []*bitetest.WS{ada, bob} {
			var got Line
			ws.ReadJSON(&got)
			if got.From != "ada" || got.Text != "hello" || got.At.IsZero() {
				t.Fatalf("got %+v", got)
			}
		}
		eve.Quiet()
	})

	t.Run("a message over 500 characters is refused", func(t *testing.T) {
		srv := bitetest.Start(t, newApp(bitetest.NewBroker()))
		ada := srv.DialWS(bitetest.WSRequest{Target: "/rooms/lobby/ws?name=ada"})
		bob := srv.DialWS(bitetest.WSRequest{Target: "/rooms/lobby/ws?name=bob"})

		ada.SendJSON(Say{Text: Text(strings.Repeat("x", 501))})
		ada.ExpectClose(1007)
		bob.Quiet()
	})

	t.Run("an HTTP post reaches the sockets and the event stream", func(t *testing.T) {
		srv := bitetest.Start(t, newApp(bitetest.NewBroker()))
		ws := srv.DialWS(bitetest.WSRequest{Target: "/rooms/lobby/ws?name=ada"})
		events := srv.OpenEvents(bitetest.Request{Target: "/rooms/lobby/events"})
		events.Next() // the comment that opened the stream

		r := srv.Do(bitetest.Request{Method: "POST", Target: "/rooms/lobby/messages?name=cy", JSON: Say{Text: "hi"}})
		if r.Status != 204 {
			t.Fatalf("status %d %s", r.Status, r.Text())
		}
		var got Line
		ws.ReadJSON(&got)
		if got.From != "cy" || got.Text != "hi" {
			t.Fatalf("socket got %+v", got)
		}
		ev := events.Next()
		if ev.Name != "message" || !strings.Contains(ev.Data, `"text":"hi"`) {
			t.Fatalf("event got %+v", ev)
		}
	})

	t.Run("a message posted on another instance reaches this one", func(t *testing.T) {
		broker := bitetest.NewBroker()
		one := bitetest.Start(t, newApp(broker))
		two := bitetest.Start(t, newApp(broker.Peer()))
		ws := one.DialWS(bitetest.WSRequest{Target: "/rooms/lobby/ws?name=ada"})

		two.Do(bitetest.Request{Method: "POST", Target: "/rooms/lobby/messages?name=cy", JSON: Say{Text: "across"}})
		var got Line
		ws.ReadJSON(&got)
		if got.Text != "across" {
			t.Fatalf("got %+v", got)
		}
	})

	t.Run("a post without a name is a 400 naming query.name", func(t *testing.T) {
		srv := bitetest.Start(t, newApp(bitetest.NewBroker()))
		r := srv.Do(bitetest.Request{Method: "POST", Target: "/rooms/lobby/messages", JSON: Say{Text: "hi"}})
		if r.Status != 400 || !strings.Contains(r.Text(), "query.name") {
			t.Fatalf("status %d %s", r.Status, r.Text())
		}
	})
}
