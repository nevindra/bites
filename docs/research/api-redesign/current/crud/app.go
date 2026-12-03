package main

import (
	"context"
	"crypto/subtle"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/modules/pg"
)

// Caller is whoever sent the configured API key.
type Caller struct{}

// newApp registers every route; main serves it and the tests build it.
func newApp(db pg.DB, apiKey string) *bites.App {
	app := bites.New(bites.WithObserver(bites.AccessLog()))
	app.Provide(bites.APIKeyAuth(func(_ context.Context, key string) (Caller, error) {
		if subtle.ConstantTimeCompare([]byte(key), []byte(apiKey)) != 1 {
			return Caller{}, bites.ErrInvalidCredentials
		}
		return Caller{}, nil
	}))

	notes := &Notes{db: db}
	g := app.Group("/notes", bites.Policy(keyed))
	g.Post("", notes.Create, bites.SetsLocation())
	g.Get("", notes.List)
	g.Get("/{id}", notes.Get)
	g.Patch("/{id}", notes.Patch)
	g.Delete("/{id}", notes.Delete)
	return app
}

// keyed lets through whoever the API key Provider lets through.
func keyed(context.Context, bites.Request, struct{ Caller Caller }) error { return nil }
