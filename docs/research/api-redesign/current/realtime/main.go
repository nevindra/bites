// Command realtime is a chat room server: sockets, an HTTP post and an SSE stream per room,
// carried between instances by Postgres LISTEN/NOTIFY.
package main

import (
	"cmp"
	"context"
	"errors"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/modules/pgnotify"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context) error {
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		return errors.New("DATABASE_URL is not set")
	}
	listen := cmp.Or(os.Getenv("LISTEN"), ":8080")

	// The broker reports its LISTEN connection to the app, which exists only after the broker does.
	var app *bites.App
	broker := pgnotify.New(pgnotify.Options{
		URL:     dbURL,
		OnState: func(listening bool) { app.SetReady(listening) },
	})
	app = newApp(broker)
	app.SetReady(false) // until the LISTEN connection is up
	app.Service(bites.Service{
		Name:  "pgnotify",
		Start: func(ctx context.Context) error { go broker.Run(ctx); return nil },
		Stop:  func(ctx context.Context) error { return broker.Close() },
	})
	return app.Run(ctx, 20*time.Second, func() error { return app.Listen(listen) })
}
