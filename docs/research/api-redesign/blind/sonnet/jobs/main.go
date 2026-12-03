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
	DatabaseURL string `env:"DATABASE_URL"`
	Listen      string `env:"LISTEN" default:":8080"`
	// -role=worker or ROLE=worker: the same binary serves HTTP or runs jobs.
	Role string `env:"ROLE" flag:"role" default:"web" validate:"oneof=web worker"`
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var s Settings
	if err := config.Load(&s); err != nil { // reads env, then flags
		log.Fatal(err)
	}
	db, err := pg.Open(ctx, s.DatabaseURL)
	if err != nil {
		log.Fatal(err)
	}
	st := newStack(db, smtpMailer{})
	if err := pg.Migrate(ctx, db, migrations, "migrations"); err != nil {
		log.Fatal(err)
	}
	opts := []bites.Option{bites.WithAddr(s.Listen), bites.WithHealth()}
	app := st.web(opts...)
	if s.Role == "worker" {
		app = st.worker(opts...)
	}
	if err := app.Run(ctx); err != nil {
		log.Fatal(err)
	}
}

type smtpMailer struct{}

func (smtpMailer) Send(ctx context.Context, idempotencyKey, to, subject string) error {
	return nil // a real one calls the mail provider with the key
}
