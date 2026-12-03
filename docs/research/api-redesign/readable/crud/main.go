//go:build ignore

// Command crud is a notes service on Postgres.
package main

import (
	"context"
	"embed"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/migrate"
	"github.com/nevindra/bites/modules/config"
	"github.com/nevindra/bites/modules/pg"
)

type Settings struct {
	DatabaseURL bites.Secret `env:"DATABASE_URL"`
	APIKey      bites.Secret `env:"API_KEY"`
	Listen      string       `env:"LISTEN" default:":8080"`
}

//go:embed migrations/*.sql
var files embed.FS

var migrations = migrate.FS("notes", files, "migrations")

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	s, err := config.Load[Settings](config.Process())
	if err != nil {
		log.Fatal(err)
	}
	db := pg.Open(s.DatabaseURL, pg.Options{})
	app := newApp(db, s.APIKey)
	// The app connects db, runs the migrations through it, checks every declared statement against
	// the schema, then listens; it stops in reverse.
	app.Manage(db, migrations)
	if err := app.ListenAndServe(ctx, s.Listen); err != nil {
		log.Fatal(err)
	}
}
