//go:build ignore

package main

import (
	"strings"
	"testing"

	"github.com/nevindra/bites/bitetest"
)

func TestChat(t *testing.T) {
	t.Run("a message reaches the sockets of its room only", func(t *testing.T) {
		c := bitetest.New(t, newApp(bitetest.NewBroker()))
		ada, bob := c.Dial("/rooms/lobby/ws?name=ada"), c.Dial("/rooms/lobby/ws?name=bob")
		eve := c.Dial("/rooms/other/ws?name=eve")

		ada.Send(Say{Text: "hello"})
		for _, ws := range []*bitetest.WS{ada, bob} {
			if got := bitetest.Read[Line](ws); got.From != "ada" || got.Text != "hello" || got.At.IsZero() {
				t.Fatalf("got %+v", got)
			}
		}
		eve.ExpectNothing()
	})

	t.Run("a message over 500 characters closes the socket with 1007", func(t *testing.T) {
		c := bitetest.New(t, newApp(bitetest.NewBroker()))
		ada, bob := c.Dial("/rooms/lobby/ws?name=ada"), c.Dial("/rooms/lobby/ws?name=bob")

		ada.Send(Say{Text: strings.Repeat("x", 501)})
		ada.ExpectClose(1007)
		bob.ExpectNothing()
	})

	t.Run("an HTTP post reaches the sockets and the event stream", func(t *testing.T) {
		c := bitetest.New(t, newApp(bitetest.NewBroker()))
		ws := c.Dial("/rooms/lobby/ws?name=ada")
		events := c.Events("/rooms/lobby/events")

		c.Post("/rooms/lobby/messages?name=cy", Say{Text: "hi"}).Expect(204)
		if got := bitetest.Read[Line](ws); got.From != "cy" || got.Text != "hi" {
			t.Fatalf("socket got %+v", got)
		}
		// An event of a Topics stream has no event field, which a browser dispatches as "message";
		// bitetest returns the event as it was written, so its Name is empty (decided in wave 3: the
		// program had guessed "message").
		if ev := events.Next(); ev.Name != "" || !strings.Contains(ev.Data, `"text":"hi"`) {
			t.Fatalf("event got %+v", ev)
		}
	})

	t.Run("a message posted on another instance reaches this one", func(t *testing.T) {
		broker := bitetest.NewBroker()
		one, two := bitetest.New(t, newApp(broker)), bitetest.New(t, newApp(broker.Peer()))
		ws := one.Dial("/rooms/lobby/ws?name=ada")

		two.Post("/rooms/lobby/messages?name=cy", Say{Text: "across"}).Expect(204)
		if got := bitetest.Read[Line](ws); got.Text != "across" {
			t.Fatalf("got %+v", got)
		}
	})

	t.Run("a post without a name is a 400 naming query.name", func(t *testing.T) {
		c := bitetest.New(t, newApp(bitetest.NewBroker()))
		c.Post("/rooms/lobby/messages", Say{Text: "hi"}).ExpectInvalid("query.name")
	})
}
