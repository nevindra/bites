//go:build ignore

package main

import (
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/modules/pg"
)

// newApp registers every route; main serves it and the tests build it.
func newApp(db pg.DB, apiKey bites.Secret) *bites.App {
	notes := &Notes{db: db}
	app := bites.New()
	keyed := app.Require(bites.APIKey("X-API-Key", apiKey))
	notes.show = keyed.Get("/notes/{id}", notes.Get)
	keyed.Post("/notes", notes.Create)
	keyed.Get("/notes", notes.List)
	keyed.Patch("/notes/{id}", notes.Patch)
	keyed.Delete("/notes/{id}", notes.Delete)
	return app
}
