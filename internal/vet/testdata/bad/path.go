package bad

import (
	"context"

	"github.com/nevindra/bites"
)

type ByID struct {
	ID int64 `path:"id"`
}

type Typo struct {
	ID int64 `path:"idd"` // want path-params "has no {idd}"
}

type NoField struct{}

type InGroup struct {
	Org  string `path:"org"` // want path-params "has no {org}"
	Item string `path:"item"`
}

func get(ctx context.Context, in ByID) (bites.NoContent, error)     { return bites.NoContent{}, nil }
func typo(ctx context.Context, in Typo) (bites.NoContent, error)    { return bites.NoContent{}, nil }
func none(ctx context.Context, in NoField) (bites.NoContent, error) { return bites.NoContent{}, nil }
func both(ctx context.Context, in InGroup) (bites.NoContent, error) { return bites.NoContent{}, nil }

const itemPath = "/items/{item}"

func paths(app *bites.App) {
	r := app.Public()
	r.Get("/a/{id}", get)
	r.Get("/b/{id}", typo)    // want path-params "has {id}, but Typo has no field"
	r.Delete("/c/{id}", none) // want path-params "no field tagged path:\"id\""
	orgs := r.Group("/orgs/{org}")
	orgs.Get(itemPath, both)
	r.Get(itemPath, both)
	register(orgs)
}

// register is given the Router, whose prefix its caller fixes.
func register(r *bites.Router) {
	r.Put("/again/{item}", both)
}
