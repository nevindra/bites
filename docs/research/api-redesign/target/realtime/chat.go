//go:build ignore

package main

import (
	"context"
	"time"

	"github.com/nevindra/bites"
)

// Room is a room's name, taken from the URL.
type Room string

func (Room) Length() (min, max int) { return 1, 64 }

// Name is who is speaking.
type Name string

func (Name) Length() (min, max int) { return 1, 32 }

// Text is one message.
type Text string

func (Text) Length() (min, max int) { return 1, 500 }

// Say is what a client sends on a socket.
type Say struct{ Text Text }

// Line is what every socket and event stream of a room receives.
type Line struct {
	From string
	Text string
	At   time.Time
}

type Chat struct{ rooms *bites.Topics[Line] }

func newChat(broker bites.Broker) *Chat {
	return &Chat{rooms: bites.NewTopics[Line]("room.", broker, bites.TopicsOptions[Line]{
		// T12: what a room hears when the broker may have dropped messages, stated as a value.
		GapNotice: func(room string) Line {
			return Line{From: "server", Text: "messages may have been missed", At: time.Now()}
		},
	})}
}

func (c *Chat) say(room Room, name Name, text Text) error {
	return c.rooms.Publish(string(room), Line{From: string(name), Text: string(text), At: time.Now()})
}

type Join struct {
	Path  struct{ Room Room }
	Query struct{ Name Name }
}

func (c *Chat) Join(ctx context.Context, in Join, s *bites.Socket[Line]) (bites.Inbox[Say], error) {
	if err := c.rooms.Subscribe(string(in.Path.Room), s); err != nil {
		return bites.Inbox[Say]{}, err
	}
	return bites.Inbox[Say]{
		OnMessage: func(ctx context.Context, m Say) error {
			return c.say(in.Path.Room, in.Query.Name, m.Text)
		},
	}, nil
}

type Post struct {
	Path  struct{ Room Room }
	Query struct{ Name Name }
	Body  Say
}

// T12: a broker that is down is a 503 from the framework (bites.ErrBrokerDown carries it).
func (c *Chat) Post(ctx context.Context, in Post) (bites.NoContent, error) {
	return bites.NoContent{}, c.say(in.Path.Room, in.Query.Name, in.Body.Text)
}

type Watch struct {
	Path struct{ Room Room }
}

// T11: a Topic answers an event stream itself: a bounded queue per reader, a slow reader closed,
// the opening comment and the keep-alive, under the same rules as a socket.
func (c *Chat) Watch(ctx context.Context, in Watch) (bites.Events[Line], error) {
	return c.rooms.Events(string(in.Path.Room))
}
