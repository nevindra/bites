//go:build ignore

// accounts signs users up and in with a password and a cookie session on
// Postgres, and keeps an admin area for users marked as admins.
package main

import (
	"embed"
	"log"

	"bites.dev/config"
	"bites.dev/pg"
)

type Config struct {
	DatabaseURL config.Secret `env:"DATABASE_URL"`
	SessionKey  config.Key    `env:"SESSION_KEY"` // 32 bytes, as 64 hex characters
	Listen      string        `env:"LISTEN" default:":8080"`
}

//go:embed migrations/*.sql
var migrations embed.FS

func main() {
	var cfg Config
	if err := config.Load(&cfg); err != nil {
		log.Fatal(err)
	}

	db, err := pg.Open(cfg.DatabaseURL.Value(), pg.Options{Migrations: migrations})
	if err != nil {
		log.Fatal(err)
	}

	if err := newApp(db, cfg.SessionKey).Run(cfg.Listen); err != nil {
		log.Fatal(err)
	}
}
