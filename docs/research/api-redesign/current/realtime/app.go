package main

import "github.com/nevindra/bites"

// newApp builds the app over any broker, so a test passes an in-memory one.
func newApp(broker bites.Broker) *bites.App {
	app := bites.New(bites.WithHealth(bites.Health{Live: "/livez", Ready: "/readyz"}))
	app.Public()
	chat := newChat(broker)
	app.WebSocket("/rooms/{room}/ws", chat.Join)
	app.Post("/rooms/{room}/messages", chat.Post)
	app.Get("/rooms/{room}/events", chat.Watch)
	return app
}
