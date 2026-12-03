//go:build ignore

package main

import "github.com/nevindra/bites"

// newApp builds the app over any broker, so a test passes an in-memory one.
func newApp(broker bites.Broker) *bites.App {
	app := bites.New(bites.Public()) // T20: /livez and /readyz are on by default
	chat := newChat(broker)
	app.WebSocket("/rooms/{room}/ws", chat.Join)
	app.Post("/rooms/{room}/messages", chat.Post)
	app.Get("/rooms/{room}/events", chat.Watch)
	return app
}
