// Command realtime serves chat rooms over WebSocket, HTTP and server-sent events.
package main

import (
	"context"
	"errors"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/modules/pgnotify"
	"github.com/nevindra/bites/realtime"
)

// Line is what a room hears.
type Line struct {
	From string
	Text string
	At   time.Time
}

// Say is what a client sends on a socket.
type Say struct {
	Text string `validate:"min=1,max=500"`
}

// Join is the input of the socket.
type Join struct {
	Room string `path:"room" validate:"min=1,max=64"`
	Name string `query:"name" validate:"min=1,max=32"`
}

// Watch is the input of GET /rooms/{room}/events.
type Watch struct {
	Room string `path:"room" validate:"min=1,max=64"`
}

// Post is the input of POST /rooms/{room}/messages.
type Post struct {
	Room string `path:"room" validate:"min=1,max=64"`
	Name string `query:"name" validate:"min=1,max=32"`
	Body Say
}

// Chat serves the rooms.
type Chat struct {
	rooms *realtime.Topics[Line]
}

func (c *Chat) say(ctx context.Context, room, name, text string) error {
	err := c.rooms.Publish(room, Line{From: name, Text: text, At: bites.Now(ctx)})
	if errors.Is(err, realtime.ErrBrokerDown) {
		return bites.ServiceUnavailable("the notification connection to Postgres is down, so the message was not sent")
	}
	return err
}

func (c *Chat) socket(ctx context.Context, in Join, s *bites.Socket[Line]) (bites.Inbox[Say], error) {
	if err := c.rooms.Subscribe(in.Room, s); err != nil {
		return bites.Inbox[Say]{}, err
	}
	return bites.Inbox[Say]{
		OnMessage: func(ctx context.Context, m Say) error { return c.say(ctx, in.Room, in.Name, m.Text) },
	}, nil
}

func (c *Chat) post(ctx context.Context, in Post) (bites.NoContent, error) {
	return bites.NoContent{}, c.say(ctx, in.Room, in.Name, in.Body.Text)
}

func (c *Chat) events(ctx context.Context, in Watch) (bites.Events[Line], error) {
	return c.rooms.Events(in.Room)
}

// newApp is the whole service over a message carrier shared by its instances.
func newApp(carrier realtime.Broker) *bites.App {
	app := bites.New()
	c := &Chat{rooms: realtime.NewTopics("room.", carrier, realtime.TopicsOptions[Line]{
		GapNotice: func(string) Line {
			return Line{From: "server", Text: "messages may have been missed", At: time.Now()}
		},
	})}
	r := app.Public()
	r.WebSocket("/rooms/{room}/ws", c.socket)
	r.Post("/rooms/{room}/messages", c.post, bites.ErrorStatuses(503))
	r.Get("/rooms/{room}/events", c.events)
	app.Manage(carrier)
	return app
}

func main() {
	addr := os.Getenv("LISTEN")
	if addr == "" {
		addr = ":8080"
	}
	carrier := pgnotify.New(pgnotify.Options{URL: bites.NewSecret(os.Getenv("DATABASE_URL"))})
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := newApp(carrier).ListenAndServe(ctx, addr); err != nil {
		log.Fatal(err)
	}
}
