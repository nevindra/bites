//go:build ignore

package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"

	"bites.dev/bites"
	"bites.dev/bites/config"
	"bites.dev/bites/pg"
	"bites.dev/bites/realtime/pgnotify"
)

type Settings struct {
	DatabaseURL string `env:"DATABASE_URL"`
	Listen      string `env:"LISTEN" default:":8080"`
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
	// The broker carries every room's messages between instances over
	// LISTEN/NOTIFY. The app is not ready until it is connected.
	app := newApp(pgnotify.New(db), bites.WithAddr(s.Listen), bites.WithHealth())
	app.Manage(db)
	if err := app.Run(ctx); err != nil {
		log.Fatal(err)
	}
}
