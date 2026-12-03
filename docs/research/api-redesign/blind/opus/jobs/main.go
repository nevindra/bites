//go:build ignore

// orders takes orders over HTTP (the web role) and mails confirmations and
// writes a nightly report in the background (the worker role). Both roles are
// the same binary: `orders web` or `orders worker`.
package main

import (
	"embed"
	"log"
	"os"
	_ "time/tzdata" // the nightly report runs in Asia/Jakarta, which a slim image may not have

	"bites.dev/bites"
	"bites.dev/cache"
	"bites.dev/cache/pgcache"
	"bites.dev/config"
	"bites.dev/pg"
	"bites.dev/pgjobs"
)

type Config struct {
	DatabaseURL config.Secret `env:"DATABASE_URL"`
	Listen      string        `env:"LISTEN" default:":8080"`
}

//go:embed migrations/*.sql
var migrations embed.FS

func main() {
	if len(os.Args) != 2 {
		log.Fatal("usage: orders web|worker")
	}

	var cfg Config
	if err := config.Load(&cfg); err != nil {
		log.Fatal(err)
	}

	db, err := pg.Open(cfg.DatabaseURL.Value(), pg.Options{Migrations: migrations})
	if err != nil {
		log.Fatal(err)
	}
	queue := pgjobs.New(db) // adds the jobs tables to db's migrations, in both roles

	var app *bites.App
	switch os.Args[1] {
	case "web":
		app = newWebApp(db, cache.New(pgcache.New(db)))
	case "worker":
		app = newWorkerApp(db, newWorker(queue, db, logMailer{}))
	default:
		log.Fatalf("unknown role %q: use web or worker", os.Args[1])
	}

	if err := app.Run(cfg.Listen); err != nil {
		log.Fatal(err)
	}
}
