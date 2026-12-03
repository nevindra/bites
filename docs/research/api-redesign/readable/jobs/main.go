//go:build ignore

// Command orders takes orders over HTTP and does their background work: `orders web` serves the
// API, `orders worker` runs the jobs and the hourly purge.
package main

import (
	"context"
	"embed"
	"fmt"
	"log"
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
)

type Settings struct {
	DatabaseURL bites.Secret `env:"DATABASE_URL"`
	Listen      string       `env:"LISTEN" default:":8080"`
}

//go:embed migrations/*.sql
var files embed.FS

var migrations = migrate.FS("orders", files, "migrations")

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		log.Fatal(err)
	}
}

// run serves the role its first argument names.
func run(ctx context.Context, args []string) error {
	s, err := config.Load[Settings](config.Process())
	if err != nil {
		return err
	}
	db := pg.Open(s.DatabaseURL, pg.Options{})
	queue, store := pgjobs.New(db), pgcache.New(db)
	jobs := registerJobs(queue, db, logSender{})
	var app *bites.App
	switch role := firstOf(args); role {
	case "web":
		app = newApp(Deps{DB: db, Jobs: jobs, Cache: cache.New(cache.Options{Store: store, Prefix: "orders"})})
	case "worker":
		app = bites.New()
		app.Manage(queue.Worker(), bites.Every("purge-old-orders", time.Hour, purgeOld(db)))
	default:
		return fmt.Errorf("the first argument is the role, web or worker, not %q", role)
	}
	app.Manage(db, queue, store, migrations) // the queue and the cache store bring their tables
	return app.ListenAndServe(ctx, s.Listen)
}

func firstOf(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return args[0]
}
