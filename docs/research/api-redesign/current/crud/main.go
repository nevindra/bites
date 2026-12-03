// Command crud is a notes service on Postgres.
package main

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/nevindra/bites/migrate"
	"github.com/nevindra/bites/modules/config"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pgmigrate"
)

// Settings are read from DATABASE_URL, API_KEY and LISTEN.
type Settings struct {
	DatabaseURL config.Secret
	APIKey      config.Secret
	Listen      string
}

func (Settings) Defaults() map[string]string { return map[string]string{"Listen": ":8080"} }

//go:embed migrations/*.sql
var files embed.FS

func migrations() migrate.Set {
	sub, _ := fs.Sub(files, "migrations")
	return migrate.FS("notes", sub)
}

// environ renames the three variables to the prefix config.Env requires.
func environ() []string {
	var env []string
	for _, k := range []string{"DATABASE_URL", "API_KEY", "LISTEN"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, "APP_"+k+"="+v)
		}
	}
	return env
}

func main() {
	cfg, err := config.Load[Settings](config.Env("APP", environ()))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := pg.Open(ctx, cfg.DatabaseURL.Reveal(), pg.Options{})
	if err != nil {
		log.Fatal(err)
	}
	if err := pgmigrate.Run(ctx, pool, migrations()); err != nil {
		log.Fatal(err)
	}
	if err := pg.Check(ctx, pool); err != nil {
		log.Fatal(err)
	}
	app := newApp(pool, cfg.APIKey.Reveal())
	app.Service(pg.Service(pool))
	if err := app.Run(ctx, 20*time.Second, func() error { return app.Listen(cfg.Listen) }); err != nil {
		log.Fatal(err)
	}
}
