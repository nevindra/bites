//go:build ignore

package main

import (
	"strings"
	"testing"

	"bites.dev/bites/bitetest"
	"bites.dev/realtime"
)

func TestChat(t *testing.T) {
	c := bitetest.New(t, newApp(realtime.NewMemoryBroker()))

	t.Run("a line said on a socket reaches every member of the room", func(t *testing.T) {
		ann := c.Dial(t, "/rooms/general/ws?name=ann")
		bob := c.Dial(t, "/rooms/general/ws?name=bob")

		ann.Send(t, Say{Text: "hi"})

		for _, ws := range []*bitetest.Conn{ann, bob} {
			var l Line
			ws.Receive(t, &l)
			if l.From != "ann" || l.Text != "hi" {
				t.Errorf("line is %+v", l)
			}
		}
	})

	t.Run("a line in another room is not received", func(t *testing.T) {
		ann := c.Dial(t, "/rooms/general/ws?name=ann")
		c.Post("/rooms/random/messages", map[string]any{"name": "bob", "text": "elsewhere"}).Expect(t, 204)
		c.Post("/rooms/general/messages", map[string]any{"name": "bob", "text": "here"}).Expect(t, 204)

		var l Line
		ann.Receive(t, &l)
		if l.Text != "here" {
			t.Errorf("received %q first", l.Text)
		}
	})

	t.Run("a post reaches the SSE feed of its room", func(t *testing.T) {
		feed := c.Events(t, "/rooms/general/events")
		c.Post("/rooms/general/messages", map[string]any{"name": "bob", "text": "hello"}).Expect(t, 204)

		var l Line
		feed.Next(t).JSON(t, &l)
		if l.From != "bob" || l.Text != "hello" {
			t.Errorf("event is %+v", l)
		}
	})

	t.Run("a line over 500 characters closes the socket with 1007", func(t *testing.T) {
		ws := c.Dial(t, "/rooms/general/ws?name=ann")
		ws.Send(t, Say{Text: strings.Repeat("x", 501)})
		ws.WantClose(t, 1007)
	})

	t.Run("a join without a name is a 400 naming query.name", func(t *testing.T) {
		c.Get("/rooms/general/ws").Expect(t, 400).Problem(t).WantField(t, "query.name")
	})

	t.Run("a post with an empty text is a 400 naming body.text", func(t *testing.T) {
		c.Post("/rooms/general/messages", map[string]any{"name": "bob", "text": ""}).
			Expect(t, 400).Problem(t).WantField(t, "body.text")
	})

	t.Run("shutting down closes sockets with 1001 and ends feeds", func(t *testing.T) {
		ws := c.Dial(t, "/rooms/general/ws?name=ann")
		feed := c.Events(t, "/rooms/general/events")
		c.Shutdown(t)
		ws.WantClose(t, 1001)
		feed.WantEnd(t)
	})
}
