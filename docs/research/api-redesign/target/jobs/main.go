//go:build ignore

// Command orders takes orders over HTTP and does their background work: `orders web` serves the
// API, `orders worker` runs the jobs and the sweep.
package main

import (
	"context"
	"embed"
	"fmt"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/migrate"
	"github.com/nevindra/bites/modules/cache"
	"github.com/nevindra/bites/modules/config"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pgcache"
	"github.com/nevindra/bites/modules/pgjobs"
)

// Settings are read from DATABASE_URL and LISTEN, or the flags -database-url and -listen.
type Settings struct {
	Listen      string
	DatabaseURL bites.Secret
}

func (Settings) Defaults() map[string]string { return map[string]string{"Listen": ":8080"} }

//go:embed migrations/*.sql
var files embed.FS

// build starts the role the first argument names (T1: p.Role).
func build(ctx context.Context, p bites.Process) (*bites.App, error) {
	s, err := config.Load[Settings](p)
	if err != nil {
		return nil, err
	}
	db := pg.Open(s.DatabaseURL, pg.Options{})
	queue, store := pgjobs.New(db), pgcache.New(db)
	d := Deps{
		DB:    db,
		Jobs:  registerJobs(queue, db, logSender{}),
		Cache: cache.New(cache.Options{Store: store, Prefix: "orders"}),
	}
	var app *bites.App
	switch p.Role {
	case "web":
		app = newApp(d)
	case "worker":
		app = bites.New()
		app.Add(queue.Worker(), bites.Every("purge-old-orders", time.Hour, purgeOld(db)))
	default:
		return nil, fmt.Errorf("the first argument is the role, web or worker, not %q", p.Role)
	}
	// T2: the queue and the cache store bring their tables; the order of Add is the start order.
	app.Add(db, queue, store, migrate.Dir("orders", files, "migrations"), bites.Listen(s.Listen))
	return app, nil
}

func main() { bites.Main(build) }
