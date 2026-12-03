//go:build ignore

package main

import (
	"context"
	"time"

	"bites.dev/bites"
	"bites.dev/realtime"
)

// Line is one chat message as every member of the room sees it.
type Line struct {
	From string    `json:"from"`
	Text string    `json:"text"`
	At   time.Time `json:"at"`
}

// Say is what a socket sends. A frame that does not decode, has an unknown
// member or breaks a rule closes the socket with 1007 naming the field.
type Say struct {
	Text string `json:"text" validate:"min=1,max=500"`
}

type Chat struct {
	rooms *realtime.Topics[Line]
}

type RoomPath struct {
	Room string `path:"room" validate:"min=1,max=64,printascii"`
}

type Join struct {
	RoomPath
	Name string `query:"name" validate:"min=1,max=32"`
}

func (c *Chat) join(ctx context.Context, in Join) (bites.Socket[Say, Line], error) {
	sub, err := c.rooms.Subscribe(ctx, in.Room)
	if err != nil {
		return bites.Socket[Say, Line]{}, err
	}
	return bites.Socket[Say, Line]{
		From: sub, // every Line published to the room is sent; closed with the socket
		OnMessage: func(ctx context.Context, m Say) error {
			return c.rooms.Publish(ctx, in.Room, Line{From: in.Name, Text: m.Text, At: time.Now()})
		},
	}, nil
}

type Post struct {
	RoomPath
	Body struct {
		Name string `json:"name" validate:"min=1,max=32"`
		Text string `json:"text" validate:"min=1,max=500"`
	}
}

func (c *Chat) post(ctx context.Context, in Post) (bites.NoContent, error) {
	err := c.rooms.Publish(ctx, in.Room, Line{From: in.Body.Name, Text: in.Body.Text, At: time.Now()})
	return bites.NoContent{}, err
}

func (c *Chat) watch(ctx context.Context, in RoomPath) (bites.Events[Line], error) {
	sub, err := c.rooms.Subscribe(ctx, in.Room)
	if err != nil {
		return bites.Events[Line]{}, err
	}
	return bites.Events[Line]{From: sub}, nil
}
