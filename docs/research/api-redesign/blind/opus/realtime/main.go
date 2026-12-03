//go:build ignore

// chat runs chat rooms over WebSocket, with an HTTP post and an SSE feed per
// room, fanned out across instances through Postgres LISTEN/NOTIFY.
package main

import (
	"log"

	"bites.dev/bites"
	"bites.dev/config"
	"bites.dev/pg"
	"bites.dev/realtime"
	"bites.dev/realtime/pgnotify"
)

type Config struct {
	DatabaseURL config.Secret `env:"DATABASE_URL"`
	Listen      string        `env:"LISTEN" default:":8080"`
}

func main() {
	var cfg Config
	if err := config.Load(&cfg); err != nil {
		log.Fatal(err)
	}

	db, err := pg.Open(cfg.DatabaseURL.Value(), pg.Options{})
	if err != nil {
		log.Fatal(err)
	}

	// The broker is a Service that depends on db, so it starts after the
	// pool and stops before it; /readyz is 503 while it is not listening.
	broker := pgnotify.New(db)

	app := newApp(broker)
	app.Service(db)
	if err := app.Run(cfg.Listen); err != nil {
		log.Fatal(err)
	}
}

func newApp(broker realtime.Broker) *bites.App {
	app := bites.New()
	app.Service(broker)

	c := &Chat{rooms: realtime.NewTopics[Line](broker, "room")}

	pub := app.Public()
	bites.Get(pub, "/rooms/{room}/ws", c.join)      // a WebSocket: the return type says so
	bites.Get(pub, "/rooms/{room}/events", c.watch) // SSE: the return type says so
	bites.Post(pub, "/rooms/{room}/messages", c.post)

	return app
}
