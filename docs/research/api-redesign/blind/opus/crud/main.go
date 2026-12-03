//go:build ignore

// notes is a CRUD service for notes on Postgres, behind one shared API key.
package main

import (
	"embed"
	"log"

	"bites.dev/bites"
	"bites.dev/config"
	"bites.dev/pg"
)

type Config struct {
	DatabaseURL config.Secret `env:"DATABASE_URL"`
	APIKey      config.Secret `env:"API_KEY"`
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

	if err := newApp(db, cfg.APIKey.Value()).Run(cfg.Listen); err != nil {
		log.Fatal(err)
	}
}

func newApp(db *pg.DB, apiKey string) *bites.App {
	app := bites.New()
	app.Service(db)

	n := &Notes{db: db}

	api := app.Require(bites.APIKey("X-API-Key", apiKey))
	bites.Get(api, "/notes", n.list)
	bites.Post(api, "/notes", n.create)
	n.show = bites.Get(api, "/notes/{id}", n.get)
	bites.Patch(api, "/notes/{id}", n.update)
	bites.Delete(api, "/notes/{id}", n.delete)

	return app
}
