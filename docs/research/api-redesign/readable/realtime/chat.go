//go:build ignore

package main

import (
	"context"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/realtime"
)

// Say is what a client sends, on a socket or in a POST.
type Say struct {
	Text string `validate:"min=1,max=500"`
}

// Line is what every socket and event stream of a room receives.
type Line struct {
	From string
	Text string
	At   time.Time
}

// RoomPath is the room a route is about, taken from the URL.
type RoomPath struct {
	Room string `path:"room" validate:"min=1,max=64"`
}

// Speaker is a room and who speaks in it.
type Speaker struct {
	RoomPath
	Name string `query:"name" validate:"min=1,max=32"`
}

type Chat struct{ rooms *realtime.Topics[Line] }

func newChat(broker realtime.Broker) *Chat {
	return &Chat{rooms: realtime.NewTopics("room.", broker, realtime.TopicsOptions[Line]{
		// What a room hears when the broker may have dropped messages. It has no At: it runs on the
		// broker's goroutine, with no request and so no app clock to read (bites.Now takes a
		// context), and a notice that tells a client to reload needs no time.
		GapNotice: func(room string) Line {
			return Line{From: "server", Text: "messages may have been missed"}
		},
	})}
}

func (c *Chat) say(ctx context.Context, who Speaker, text string) error {
	return c.rooms.Publish(who.Room, Line{From: who.Name, Text: text, At: bites.Now(ctx)})
}

// Join subscribes the socket to its room; each message it sends is published to the room. A
// message over 500 characters closes the socket with 1007, naming the field.
func (c *Chat) Join(ctx context.Context, in Speaker, s *bites.Socket[Line]) (bites.Inbox[Say], error) {
	return bites.Inbox[Say]{
		OnMessage: func(ctx context.Context, m Say) error { return c.say(ctx, in, m.Text) },
	}, c.rooms.Subscribe(in.Room, s)
}

type Post struct {
	Speaker
	Body Say
}

// Post publishes to the room; a broker that is down is a 503.
func (c *Chat) Post(ctx context.Context, in Post) (bites.NoContent, error) {
	return bites.NoContent{}, c.say(ctx, in.Speaker, in.Body.Text)
}

// Watch is the room as Server-Sent Events, with the same bounded queue a socket has.
func (c *Chat) Watch(ctx context.Context, in RoomPath) (bites.Events[Line], error) {
	return c.rooms.Events(in.Room)
}
