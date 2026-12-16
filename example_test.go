package bites_test

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
)

// The types and handlers of the package documentation's first example, compiled here so that what
// `go doc github.com/nevindra/bites` teaches is held by `go test`.

type GetNote struct {
	ID    int64           `path:"id"`
	Shout bites.Opt[bool] `query:"shout"` // may be absent; a plain field is required
}

type CreateNote struct {
	Body struct {
		Title string `validate:"min=1,max=200" example:"buy milk"`
	}
}

type Note struct {
	ID    int64
	Title string
}

func getNote(ctx context.Context, in GetNote) (Note, error) {
	if in.ID != 1 {
		return Note{}, bites.NotFound("no note %d", in.ID) // a 404 problem+json
	}
	return Note{ID: 1, Title: "buy milk"}, nil // a 200 with the value as JSON
}

func createNote(ctx context.Context, in CreateNote) (bites.Created[Note], error) {
	return bites.Created[Note]{Body: Note{ID: 2, Title: in.Body.Title}, Location: "/notes/2"}, nil
}

// newApp registers every route, so main and the tests build the same app.
func newApp() *bites.App {
	app := bites.New(bites.Options{})
	api := app.Public()
	api.Get("/notes/{id}", getNote)
	api.Post("/notes", createNote)
	return app
}

// An app is built by adding routes to a Router from app.Public() or app.Require(policy), and
// app.Check() returns every mistake in the types at once, before the first request.
func Example() {
	app := newApp()
	if err := app.Check(); err != nil {
		fmt.Println(err)
		return
	}
	for _, r := range app.Routes() {
		fmt.Println(r.Method, r.Pattern)
	}
	// Output:
	// GET /notes/{id}
	// POST /notes
}

func TestTheNotesAppOfThePackageDocAnswersAsItSays(t *testing.T) {
	c := bitetest.New(t, newApp()) // runs app.Check, then serves
	c.Get("/notes/1").Expect(200)
	c.Get("/notes/abc").Expect(400).ExpectInvalid("path.id")
	c.Get("/notes/2").Expect(404)
	c.Post("/notes", map[string]any{"title": ""}).Expect(400).ExpectInvalid("body.title")
	note := c.Get("/notes/1").Expect(200).JSON[Note]()
	if note.ID != 1 || note.Title != "buy milk" {
		t.Fatalf("note = %+v", note)
	}
	c.Post("/notes", map[string]any{"title": "walk"}).Expect(201).ExpectHeader("Location", "/notes/2")
}

// ListNotes pages with defaults and bounds stated as tags, and checks a rule across two fields.
type ListNotes struct {
	Since bites.Opt[string] `query:"since" pattern:"^[0-9]{4}-[0-9]{2}-[0-9]{2}$"`
	Until bites.Opt[string] `query:"until" pattern:"^[0-9]{4}-[0-9]{2}-[0-9]{2}$"`
	Limit int               `query:"limit" default:"50" validate:"min=1,max=100"`
}

// Validate runs after every field has decoded, on the pointer receiver, and names the field.
func (in *ListNotes) Validate() error {
	since, hasSince := in.Since.Get()
	until, hasUntil := in.Until.Get()
	if hasSince && hasUntil && until < since {
		return bites.InvalidAt("query.until", "must not be before query.since")
	}
	return nil
}

func listNotes(ctx context.Context, in ListNotes) ([]Note, error) { return nil, nil }

func deleteNote(ctx context.Context, in GetNote) (bites.NoContent, error) {
	return bites.NoContent{}, nil
}

// onlyAdmins is a policy: it asks for the header it reads as its second parameter, and its error is
// the answer. A missing X-Role is a 400 naming header.X-Role before onlyAdmins runs.
func onlyAdmins(ctx context.Context, d struct {
	Role string `header:"X-Role"`
}) error {
	if d.Role != "admin" {
		return bites.Forbidden("this route is for administrators")
	}
	return nil
}

// A route is public, or states the policy that decides who may call it, on its Router.
func ExampleApp_Require() {
	app := bites.New(bites.Options{})
	app.Public().Get("/notes", listNotes)
	admin := app.Require(bites.Allow(onlyAdmins))
	admin.Delete("/notes/{id}", deleteNote)
	if err := app.Check(); err != nil {
		fmt.Println(err)
		return
	}
	for _, r := range app.Routes() {
		fmt.Println(r.Method, r.Pattern)
	}
	// Output:
	// GET /notes
	// DELETE /notes/{id}
}

// Pool is a Component: it checks its database at start and closes it at stop.
type Pool struct{ closed atomic.Bool }

func (p *Pool) ComponentName() string { return "pool" }

func (p *Pool) Check(ctx context.Context) error { return nil }
func (p *Pool) Close() error                    { p.closed.Store(true); return nil }

// Consumer runs until the app stops, and says when it is not ready to take traffic.
type Consumer struct{ connected atomic.Bool }

func (c *Consumer) ComponentName() string { return "consumer" }

func (c *Consumer) Run(ctx context.Context) error {
	c.connected.Store(true)
	<-ctx.Done() // the app is stopping: finish what is in hand and return
	c.connected.Store(false)
	return nil
}

func (c *Consumer) Ready() bool { return c.connected.Load() }

// A Component has a ComponentName and Migrate, Check, Run, Ready or Close methods. The app runs them
// before any route is served, in the order given, and stops them in reverse after the drain.
func ExampleApp_Manage() {
	app := bites.New(bites.Options{})
	app.Manage(&Pool{}, &Consumer{}) // the pool first: it stops last
	app.Public().Get("/notes/{id}", getNote)
	fmt.Println(app.Check())
	// Output: <nil>
}
