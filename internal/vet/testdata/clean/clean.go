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
		Title     string `validate:"min=1"`
		FirstName string `validate:"max=40"`
		Lo, Hi    int
		Lines     []Line
	}
}

// Line is one line of a Create.
type Line struct {
	Qty  int
	Name string
}

// Validate splits the rules across helpers that point into the Input.
func (c *Create) Validate() error {
	if err := c.check(); err != nil {
		return err
	}
	b := &c.Body
	for i := range b.Lines {
		if err := checkLine(&b.Lines[i]); err != nil {
			return err
		}
	}
	if err := checkLines(c.Body.Lines); err != nil {
		return err
	}
	var rule rule = titleRule{}
	if err := rule.apply(&c.Body.Title); err != nil {
		return err
	}
	for _, f := range nameRules {
		if err := f(&c.Body.FirstName); err != nil {
			return err
		}
	}
	return each(c.Body.Lines, checkName)
}

func (c *Create) check() error { return atLeast(&c.Body.Hi, c.Body.Lo) }

func atLeast(hi *int, lo int) error {
	if *hi < lo {
		return bites.Invalid(hi, "must not be below lo")
	}
	return nil
}

func checkLine(l *Line) error {
	if l.Qty < 0 {
		return bites.Invalid(&l.Qty, "must not be negative")
	}
	return nil
}

func checkLines(ls []Line) error {
	for i := range ls {
		if ls[i].Qty > 99 {
			return bites.Invalid(&ls[i].Qty, "must be at most 99")
		}
	}
	return nil
}

type rule interface{ apply(*string) error }

type titleRule struct{}

func (titleRule) apply(s *string) error { return bites.Invalid(s, "x") }

var nameRules = []func(*string) error{notAdmin}

func notAdmin(s *string) error {
	if *s == "admin" {
		return bites.Invalid(s, "is reserved")
	}
	return nil
}

func each(ls []Line, f func(*Line) error) error {
	for i := range ls {
		if err := f(&ls[i]); err != nil {
			return err
		}
	}
	return nil
}

func checkName(l *Line) error {
	if l.Name == "" {
		return bites.Invalid(&l.Name, "must not be empty")
	}
	return nil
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
	if in.Body.FirstName == "x" {
		return bites.Created[Note]{}, bites.InvalidAt("body.first_name", "is reserved")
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
