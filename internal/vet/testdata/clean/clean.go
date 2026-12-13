// Package clean is an idiomatic application: bites vet has nothing to say about it.
package clean

import (
	"context"

	"github.com/nevindra/bites"
)

type Note struct {
	ID    int64  `json:"id"`
	Title string `json:"title"`
}

type ByID struct {
	Org string `path:"org"`
	ID  int64  `path:"id"`
}

type Create struct {
	Org  string `path:"org"`
	Body struct {
		Title string `validate:"min=1"`
	}
}

type Store struct{}

func (s *Store) Get(ctx context.Context, in ByID) (Note, error) {
	if in.ID == 0 {
		return Note{}, bites.NotFound("no note %d", in.ID)
	}
	return Note{ID: in.ID}, nil
}

func (s *Store) Create(ctx context.Context, in Create) (bites.Created[Note], error) {
	if in.Body.Title == "x" {
		return bites.Created[Note]{}, bites.InvalidAt("body.title", "is reserved")
	}
	return bites.NewCreated(Note{}, ""), nil
}

func (s *Store) Routes(r *bites.Router) {
	notes := r.Group("/notes")
	notes.Get("/{id}", s.Get, bites.ErrorStatuses(404))
	notes.Post("", s.Create)
}

func New() *bites.App {
	app := bites.New()
	s := &Store{}
	s.Routes(app.Public().Group("/orgs/{org}"))
	return app
}
