//go:build ignore

package main

import (
	"bites.dev/bites"
	"bites.dev/bites/config"
	"bites.dev/bites/pg"
)

func newApp(db *pg.DB, key config.Secret, opts ...bites.Option) *bites.App {
	app := bites.New(append(opts, bites.WithHealth())...)
	app.Manage(db) // checked before serving, closed after the last request

	n := &Notes{db: db}
	notes := app.Group("/notes", bites.APIKey("X-API-Key", key.Reveal()))
	bites.Post(notes, "", n.create)
	bites.Get(notes, "", n.list)
	bites.Get(notes, "/{id}", n.get)
	bites.Patch(notes, "/{id}", n.patch)
	bites.Delete(notes, "/{id}", n.delete)
	return app
}
