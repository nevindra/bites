//go:build ignore

package main

import (
	"bites.dev/bites"
	"bites.dev/bites/realtime"
)

func newApp(broker realtime.Broker, opts ...bites.Option) *bites.App {
	app := bites.New(opts...)
	app.Manage(broker) // run, closed last, and part of the readiness check

	c := &Chat{rooms: realtime.NewHub[Line](broker)}
	rooms := app.Group("/rooms/{room}", bites.Public())
	bites.WS(rooms, "/ws", c.join)
	bites.Post(rooms, "/messages", c.post)
	bites.Get(rooms, "/events", c.watch)
	return app
}
