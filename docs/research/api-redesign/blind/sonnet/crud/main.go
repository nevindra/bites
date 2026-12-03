//go:build ignore

package main

import (
	"context"
	"embed"
	"log"
	"os"
	"os/signal"
	"syscall"

	"bites.dev/bites"
	"bites.dev/bites/config"
	"bites.dev/bites/pg"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Settings are read from the environment. A field with no default is
// required: config.Load names every missing one at once.
type Settings struct {
	DatabaseURL string        `env:"DATABASE_URL"`
	APIKey      config.Secret `env:"API_KEY"`
	Listen      string        `env:"LISTEN" default:":8080"`
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var s Settings
	if err := config.Load(&s); err != nil {
		log.Fatal(err)
	}
	db, err := pg.Open(ctx, s.DatabaseURL)
	if err != nil {
		log.Fatal(err)
	}
	if err := pg.Migrate(ctx, db, migrations, "migrations"); err != nil {
		log.Fatal(err)
	}
	if err := newApp(db, s.APIKey, bites.WithAddr(s.Listen)).Run(ctx); err != nil {
		log.Fatal(err)
	}
}
