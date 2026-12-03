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
	c := &Chat{}
	c.rooms = bites.NewTopics[Line]("room.", broker, bites.TopicsOptions{
		OnGap: func(room string) {
			c.rooms.PublishLocal(room, Line{From: "server", Text: "messages may have been missed", At: time.Now()})
		},
	})
	return c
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

func (c *Chat) Post(ctx context.Context, in Post) (bites.NoContent, error) {
	if err := c.say(in.Path.Room, in.Query.Name, in.Body.Text); err != nil {
		return bites.NoContent{}, bites.ServiceUnavailable("the message was not sent to the room")
	}
	return bites.NoContent{}, nil
}

type Watch struct {
	Path struct{ Room Room }
}

func (c *Chat) Watch(ctx context.Context, in Watch) (bites.Events[Line], error) {
	lines := make(chan Line, 32)
	stop, err := c.rooms.Listen(string(in.Path.Room), func(l Line) {
		select {
		case lines <- l:
		default: // a reader this far behind misses lines rather than holding the room
		}
	})
	if err != nil {
		return bites.Events[Line]{}, err
	}
	return bites.Events[Line]{Done: stop, Func: func(ctx context.Context, e bites.EventSender[Line]) error {
		beat := time.NewTicker(25 * time.Second)
		defer beat.Stop()
		if err := e.Comment("open"); err != nil { // opens the response for EventSource
			return err
		}
		for {
			select {
			case <-ctx.Done():
				return nil
			case l := <-lines:
				if err := e.Send("message", l); err != nil {
					return err
				}
			case <-beat.C:
				if err := e.Comment("keep-alive"); err != nil {
					return err
				}
			}
		}
	}}, nil
}
