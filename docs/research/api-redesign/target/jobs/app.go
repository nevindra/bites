//go:build ignore

package main

import (
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/modules/cache"
	"github.com/nevindra/bites/modules/pg"
)

// Deps is what the app is built from; a test gives its own (and its clock with bites.WithClock).
type Deps struct {
	DB    pg.DB
	Jobs  *Jobs
	Cache *cache.Cache
}

// newApp registers the routes of the web role.
func newApp(d Deps, opts ...bites.Option) *bites.App {
	app := bites.New(append(opts, bites.Public())...) // T20: health on by default; WithClock(nil) is a no-op
	orders := &Orders{db: d.DB, jobs: d.Jobs, cache: d.Cache}
	orders.show = app.Get("/orders/{id}", orders.Get)
	app.Post("/orders", orders.Place)
	return app
}
