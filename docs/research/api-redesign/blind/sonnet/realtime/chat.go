//go:build ignore

package main

import (
	"context"
	"time"

	"bites.dev/bites"
	"bites.dev/bites/realtime"
)

// Say is what a client sends over the socket; Line is what everyone receives.
type Say struct {
	Text string `validate:"min=1,max=500"`
}

type Line struct {
	From string
	Text string
	At   time.Time
}

type Chat struct {
	rooms *realtime.Hub[Line]
}

// InRoom is shared by the three routes, so it is one embedded
// section. The room is client data, so it is bounded and restricted.
type InRoom struct {
	Room string `path:"room" validate:"min=1,max=64,regexp=^[a-z0-9-]+$"`
}

type JoinRoom struct {
	InRoom
	Name string `query:"name" default:"anonymous" validate:"min=1,max=32"`
}

// join runs once per socket. The handshake (path, query) is validated before
// the upgrade, so a bad room is an ordinary 400. Each message is validated as
// it arrives; an invalid one closes the socket with 1007 naming "text".
func (c *Chat) join(ctx context.Context, in JoinRoom, ws *bites.Socket[Say, Line]) error {
	lines, err := c.rooms.Subscribe(ctx, in.Room)
	if err != nil {
		return err
	}
	return ws.Serve(ctx, lines, func(ctx context.Context, m Say) error {
		return c.rooms.Publish(ctx, in.Room, Line{From: in.Name, Text: m.Text, At: bites.Now(ctx)})
	})
}

type PostMessage struct {
	InRoom
	Body struct {
		From string `validate:"min=1,max=32"`
		Text string `validate:"min=1,max=500"`
	}
}

func (c *Chat) post(ctx context.Context, in PostMessage) (bites.None, error) {
	err := c.rooms.Publish(ctx, in.Room, Line{From: in.Body.From, Text: in.Body.Text, At: bites.Now(ctx)})
	return bites.None{}, err
}

type Watch struct{ InRoom }

// watch is a server-sent-events stream of the same room. The channel is
// closed when the client leaves or the server shuts down.
func (c *Chat) watch(ctx context.Context, in Watch) (bites.SSE[Line], error) {
	lines, err := c.rooms.Subscribe(ctx, in.Room)
	return bites.SSE[Line]{Events: lines}, err
}
