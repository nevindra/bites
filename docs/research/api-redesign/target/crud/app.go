//go:build ignore

package main

import (
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/modules/pg"
)

// newApp registers every route; main serves it and the tests build it.
// T8: a shared key is a Policy given once, compared in constant time, documented as an apiKey
// scheme; no principal type and no empty policy are needed.
func newApp(db pg.DB, apiKey bites.Secret) *bites.App {
	app := bites.New(bites.KeyAuth(bites.APIKeyHeader("X-API-Key"), apiKey))
	notes := &Notes{db: db}
	notes.show = app.Get("/notes/{id}", notes.Get)
	app.Post("/notes", notes.Create) // T15: a Created[T] answer states its Location, no SetsLocation
	app.Get("/notes", notes.List)
	app.Patch("/notes/{id}", notes.Patch)
	app.Delete("/notes/{id}", notes.Delete)
	return app
}
