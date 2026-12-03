//go:build ignore

// Command realtime is a chat room server: sockets, an HTTP post and an SSE stream per room,
// carried between instances by Postgres LISTEN/NOTIFY.
package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/modules/config"
	"github.com/nevindra/bites/modules/pgnotify"
)

type Settings struct {
	DatabaseURL bites.Secret `env:"DATABASE_URL"`
	Listen      string       `env:"LISTEN" default:":8080"`
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	s, err := config.Load[Settings](config.Process())
	if err != nil {
		log.Fatal(err)
	}
	broker := pgnotify.New(pgnotify.Options{URL: s.DatabaseURL})
	app := newApp(broker)
	app.Manage(broker) // runs it; /readyz follows its connection
	if err := app.ListenAndServe(ctx, s.Listen); err != nil {
		log.Fatal(err)
	}
}
