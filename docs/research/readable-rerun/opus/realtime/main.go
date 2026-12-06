// Command realtime is a chat whose rooms are named by their URL, carried
// between instances through Postgres notifications.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/modules/pgnotify"
	"github.com/nevindra/bites/realtime"
)

// Line is one line said in a room, on a socket and in an event stream alike.
type Line struct {
	From string
	Text string
	At   time.Time
}

// Say is what a client sends on its socket.
type Say struct {
	Text string `validate:"min=1,max=500"`
}

// JoinRoom is the Input of the WebSocket route.
type JoinRoom struct {
	Room string `path:"room" validate:"min=1,max=64"`
	Name string `query:"name" validate:"min=1,max=32"`
}

// PostMessage is the Input of POST /rooms/{room}/messages.
type PostMessage struct {
	Room string `path:"room" validate:"min=1,max=64"`
	Name string `query:"name" validate:"min=1,max=32"`
	Body Say
}

// WatchRoom is the Input of the event stream.
type WatchRoom struct {
	Room string `path:"room" validate:"min=1,max=64"`
}

type chat struct {
	rooms *realtime.Topics[Line]
}

func (c *chat) join(ctx context.Context, in JoinRoom, s *bites.Socket[Line]) (bites.Inbox[Say], error) {
	if err := c.rooms.Subscribe(in.Room, s); err != nil {
		return bites.Inbox[Say]{}, err
	}
	return bites.Inbox[Say]{
		OnMessage: func(ctx context.Context, msg Say) error {
			return c.rooms.Publish(in.Room, Line{From: in.Name, Text: msg.Text, At: bites.Now(ctx)})
		},
		// a message over 500 characters, or otherwise invalid, closes this socket with 1007
	}, nil
}

func (c *chat) post(ctx context.Context, in PostMessage) (bites.NoContent, error) {
	// a broker that is down is an error wrapping realtime.ErrBrokerDown: a 503 saying so
	return bites.NoContent{}, c.rooms.Publish(in.Room, Line{From: in.Name, Text: in.Body.Text, At: bites.Now(ctx)})
}

func (c *chat) watch(ctx context.Context, in WatchRoom) (bites.Events[Line], error) {
	return c.rooms.Events(in.Room)
}

// newApp builds the chat over broker, which carries the rooms between instances.
func newApp(broker realtime.Broker, opts bites.Options) *bites.App {
	app := bites.New(opts)
	app.Manage(broker) // /readyz follows the broker's connection
	c := &chat{rooms: realtime.NewTopics("room.", broker, realtime.TopicsOptions[Line]{
		GapNotice: func(key string) Line {
			return Line{From: "server", Text: "messages may have been missed", At: time.Now()}
		},
	})}
	api := app.Public() // no sign-in: every route is public
	api.WebSocket("/rooms/{room}/ws", c.join)
	api.Post("/rooms/{room}/messages", c.post)
	api.Get("/rooms/{room}/events", c.watch)
	return app
}

func main() {
	addr := os.Getenv("LISTEN")
	if addr == "" {
		addr = ":8080"
	}
	broker := pgnotify.New(pgnotify.Options{URL: bites.NewSecret(os.Getenv("DATABASE_URL"))})
	app := newApp(broker, bites.Options{})
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := app.ListenAndServe(ctx, addr); err != nil {
		slog.Error("chat stopped", "err", err)
		os.Exit(1)
	}
}
