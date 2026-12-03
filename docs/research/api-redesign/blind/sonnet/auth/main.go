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

type Settings struct {
	DatabaseURL string     `env:"DATABASE_URL"`
	SessionKey  config.Key `env:"SESSION_KEY"` // 64 hex characters, 32 bytes
	Listen      string     `env:"LISTEN" default:":8080"`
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
	app := newApp(db, s.SessionKey, bites.WithAddr(s.Listen))
	// Migrate applies the application's set and the sets the session and
	// limit stores registered on db when they were built, in that order.
	if err := pg.Migrate(ctx, db, migrations, "migrations"); err != nil {
		log.Fatal(err)
	}
	if err := app.Run(ctx); err != nil {
		log.Fatal(err)
	}
}
