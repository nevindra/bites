// Package clean is an idiomatic application: bites vet has nothing to say about it.
package clean

import (
	"context"
	"net/http"

	"github.com/nevindra/bites"
)

// Domain types with methods that share retired names but have domain signatures must not trigger findings.
type OwnLen string

func (OwnLen) Length() int                 { return 3 }
func (OwnLen) Format(layout string) string { return layout }
func (OwnLen) Values() []int               { return []int{1, 2} }

// A Component with Check(context.Context) error and an http.Client must not trigger findings.
type DepComponent struct {
	Client *http.Client
}

func (*DepComponent) Check(ctx context.Context) error { return nil }
func (*DepComponent) Defaults() DepComponent          { return DepComponent{} }

// An unrelated type never referenced by a route, WebSocket, Topic or config.Load must not trigger findings.
type UnusedHelper string

func (UnusedHelper) Length() (int, int) { return 1, 2 }
func (UnusedHelper) Check() error       { return nil }

type Note struct {
	ID    int64  `json:"id"`
	Title OwnLen `json:"title"`
}

func (Note) Length() (int, int) { return 1, 2 }
func (Note) ServerOnly() []int  { return nil }
func (Note) Defaults() Note     { return Note{} }

type ByID struct {
	Org string `path:"org"`
	ID  int64  `path:"id"`
	Dep *DepComponent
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
