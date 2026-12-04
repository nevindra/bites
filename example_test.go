package bites_test

import (
	"context"
	"fmt"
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
	note := bitetest.JSON[Note](c.Get("/notes/1").Expect(200))
	if note.ID != 1 || note.Title != "buy milk" {
		t.Fatalf("note = %+v", note)
	}
	c.Post("/notes", map[string]any{"title": "walk"}).Expect(201).ExpectHeader("Location", "/notes/2")
}
