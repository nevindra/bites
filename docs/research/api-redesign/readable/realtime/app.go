//go:build ignore

package main

import (
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/realtime"
)

// newApp builds the app over any broker, so a test passes an in-memory one.
func newApp(broker realtime.Broker) *bites.App {
	chat := newChat(broker)
	app := bites.New()
	public := app.Public()
	public.WebSocket("/rooms/{room}/ws", chat.Join)
	public.Post("/rooms/{room}/messages", chat.Post)
	public.Get("/rooms/{room}/events", chat.Watch)
	return app
}
