package main

import (
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/modules/cache"
	"github.com/nevindra/bites/modules/pg"
)

// Deps is what the app is built from; a test gives its own.
type Deps struct {
	DB    pg.DB
	Jobs  *Jobs
	Cache *cache.Cache
	Clock bites.Clock
}

func options(d Deps) []bites.Option {
	opts := []bites.Option{bites.WithHealth(bites.Health{Live: "/livez", Ready: "/readyz"})}
	if d.Clock != nil {
		opts = append(opts, bites.WithClock(d.Clock))
	}
	return opts
}

// newApp registers the routes of the web role.
func newApp(d Deps) *bites.App {
	app := bites.New(options(d)...)
	app.Public() // no sign-in in this app
	orders := &Orders{db: d.DB, jobs: d.Jobs, cache: d.Cache}
	app.Post("/orders", orders.Place, bites.SetsLocation())
	app.Get("/orders/{id}", orders.Get)
	return app
}

// newWorkerApp has no route, only /livez and /readyz.
func newWorkerApp(d Deps) *bites.App { return bites.New(options(d)...) }
