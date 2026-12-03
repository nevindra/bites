// Command orders takes orders over HTTP and does their background work: `orders web` serves the
// API, `orders worker` runs the jobs and the sweep.
package main

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/migrate"
	"github.com/nevindra/bites/modules/cache"
	"github.com/nevindra/bites/modules/config"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pgcache"
	"github.com/nevindra/bites/modules/pgjobs"
	"github.com/nevindra/bites/modules/pgmigrate"
)

// Settings are read from APP_DATABASE_URL and APP_LISTEN, or the flags -database-url and -listen.
type Settings struct {
	Listen      string
	DatabaseURL config.Secret
}

func (Settings) Defaults() map[string]string { return map[string]string{"Listen": ":8080"} }

//go:embed migrations/*.sql
var files embed.FS

func migrations() migrate.Set {
	sub, err := fs.Sub(files, "migrations")
	if err != nil {
		panic(err)
	}
	return migrate.FS("orders", sub)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Environ()); err != nil {
		fmt.Fprintln(os.Stderr, "orders:", err)
		os.Exit(1)
	}
}

// run starts the role the first argument names and serves until ctx ends.
func run(ctx context.Context, args, environ []string) error {
	if len(args) == 0 || (args[0] != "web" && args[0] != "worker") {
		return fmt.Errorf("the first argument is the role, web or worker")
	}
	role := args[0]
	s, err := config.Load[Settings](config.Env("APP", environ), config.Flags(args[1:]))
	if err != nil {
		return err
	}
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(logger)

	pool, err := pg.Open(ctx, s.DatabaseURL.Reveal(), pg.Options{})
	if err != nil {
		return err
	}
	queue := pgjobs.New(pgjobs.Options{Pool: pool, Log: logger})
	store := pgcache.New(pgcache.Options{Pool: pool, Log: logger})
	d := Deps{
		DB:    pool,
		Jobs:  registerJobs(queue, pool, logSender{logger}),
		Cache: cache.New(cache.Options{Store: store, Prefix: "orders"}),
	}
	if err := pgmigrate.Run(ctx, pool, migrations(), queue.Migrations(), store.Migrations()); err != nil {
		return err
	}
	if err := pg.Check(ctx, pool); err != nil {
		return err
	}

	app := newApp(d)
	if role == "worker" {
		app = newWorkerApp(d)
	}
	app.Service(pg.Service(pool)) // first, so it stops last
	app.Service(store.Service())
	if role == "worker" {
		app.Service(queue.Service())
		app.Service(bites.Every("purge-old-orders", time.Hour, purgeOld(pool)))
	}
	return app.Run(ctx, 25*time.Second, func() error { return app.Listen(s.Listen) })
}
