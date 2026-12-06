package main

import (
	"context"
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

type JoinIn struct {
	Room string `path:"room" validate:"min=1,max=64"`
	Name string `query:"name" validate:"min=1,max=32"`
}

type WatchIn struct {
	Room string `path:"room" validate:"min=1,max=64"`
}

type PostIn struct {
	Room string `path:"room" validate:"min=1,max=64"`
	Name string `query:"name" validate:"min=1,max=32"`
	Body Say
}

type chat struct {
	rooms *realtime.Topics[Line]
}

func (c *chat) say(ctx context.Context, room, name, text string) error {
	return c.rooms.Publish(room, Line{From: name, Text: text, At: bites.Now(ctx)})
}

func (c *chat) join(ctx context.Context, in JoinIn, s *bites.Socket[Line]) (bites.Inbox[Say], error) {
	if err := c.rooms.Subscribe(in.Room, s); err != nil {
		return bites.Inbox[Say]{}, err
	}
	return bites.Inbox[Say]{
		OnMessage: func(ctx context.Context, m Say) error {
			return c.say(ctx, in.Room, in.Name, m.Text)
		},
	}, nil
}

func (c *chat) post(ctx context.Context, in PostIn) (bites.NoContent, error) {
	return bites.NoContent{}, c.say(ctx, in.Room, in.Name, in.Body.Text)
}

func (c *chat) watch(ctx context.Context, in WatchIn) (bites.Events[Line], error) {
	return c.rooms.Events(in.Room)
}

func newApp(broker realtime.Broker) *bites.App {
	app := bites.New(bites.Options{})
	app.Manage(broker)
	c := &chat{rooms: realtime.NewTopics("room.", broker, realtime.TopicsOptions[Line]{
		GapNotice: func(string) Line {
			return Line{From: "server", Text: "messages may have been missed", At: time.Now()}
		},
	})}
	api := app.Public()
	api.WebSocket("/rooms/{room}/ws", c.join)
	api.Post("/rooms/{room}/messages", c.post)
	api.Get("/rooms/{room}/events", c.watch)
	return app
}

func main() {
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		log.Fatal("DATABASE_URL is not set")
	}
	addr := os.Getenv("LISTEN")
	if addr == "" {
		addr = ":8080"
	}
	broker := pgnotify.New(pgnotify.Options{URL: bites.NewSecret(url)})
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := newApp(broker).ListenAndServe(ctx, addr); err != nil {
		log.Fatal(err)
	}
}
