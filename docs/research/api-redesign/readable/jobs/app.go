//go:build ignore

package main

import (
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/modules/cache"
	"github.com/nevindra/bites/modules/pg"
)

// Deps is what the web role is built from; a test gives its own, with its clock.
type Deps struct {
	DB    pg.DB
	Jobs  *Jobs
	Cache *cache.Cache
	Clock bites.Clock // nil is the real clock
}

// newApp registers the routes of the web role.
func newApp(d Deps) *bites.App {
	orders := &Orders{db: d.DB, jobs: d.Jobs, cache: d.Cache}
	app := bites.New(bites.Options{Clock: d.Clock})
	public := app.Public()
	orders.show = public.Get("/orders/{id}", orders.Get)
	public.Post("/orders", orders.Place)
	return app
}
