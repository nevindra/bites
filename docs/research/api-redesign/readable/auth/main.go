//go:build ignore

// Command auth is a cookie-session sign-in API on Postgres.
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
	"github.com/nevindra/bites/modules/pgratelimit"
	"github.com/nevindra/bites/modules/pgsession"
)

type Settings struct {
	Listen      string       `env:"LISTEN" default:":8080"`
	DatabaseURL bites.Secret `env:"DATABASE_URL"`
	SessionKey  bites.Key    `env:"SESSION_KEY"` // 64 hex characters: openssl rand -hex 32
	Origins     []string     `env:"ORIGINS" default:"http://localhost:3000"`
}

//go:embed migrations/*.sql
var files embed.FS

var migrations = migrate.FS("auth", files, "migrations")

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	s, err := config.Load[Settings](config.Process())
	if err != nil {
		log.Fatal(err)
	}
	db := pg.Open(s.DatabaseURL, pg.Options{})
	sessions, limits := pgsession.New(db), pgratelimit.New(db)
	app := newApp(Deps{DB: db, Sessions: sessions, Limits: limits, SessionKey: s.SessionKey, Origins: s.Origins})
	app.Manage(db, sessions, limits, migrations) // the stores bring their tables and their sweeps
	if err := app.ListenAndServe(ctx, s.Listen); err != nil {
		log.Fatal(err)
	}
}
