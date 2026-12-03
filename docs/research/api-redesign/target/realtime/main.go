//go:build ignore

// Command realtime is a chat room server: sockets, an HTTP post and an SSE stream per room,
// carried between instances by Postgres LISTEN/NOTIFY.
package main

import (
	"context"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/modules/config"
	"github.com/nevindra/bites/modules/pgnotify"
)

// Settings are read from DATABASE_URL and LISTEN, or their flags.
type Settings struct {
	DatabaseURL bites.Secret
	Listen      string
}

func (Settings) Defaults() map[string]string { return map[string]string{"Listen": ":8080"} }

func build(ctx context.Context, p bites.Process) (*bites.App, error) {
	s, err := config.Load[Settings](p)
	if err != nil {
		return nil, err
	}
	broker := pgnotify.New(pgnotify.Options{URL: s.DatabaseURL})
	app := newApp(broker)
	app.Add(broker, bites.Listen(s.Listen)) // T12: a Component; /readyz follows its connection
	return app, nil
}

func main() { bites.Main(build) }
