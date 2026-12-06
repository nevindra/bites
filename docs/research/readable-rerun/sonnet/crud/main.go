package main

import (
	"context"
	"embed"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/migrate"
	"github.com/nevindra/bites/modules/pg"
)

//go:embed migrations/*.sql
var migrations embed.FS

type Note struct {
	ID        int64 `db:",default"`
	Title     string
	Body      string
	CreatedAt time.Time `db:",default"`
}

var notes = pg.NewTable[Note]("notes")

var notesNewestFirst = pg.NewFeed[Note](`SELECT id, title, body, created_at FROM notes`, pg.Desc("created_at", "id"))

var patchNote = pg.NewQuery[Note](`UPDATE notes SET title = COALESCE($2, title), body = COALESCE($3, body)
	WHERE id = $1 RETURNING id, title, body, created_at`)

var findNote = pg.NewQuery[Note](`SELECT id, title, body, created_at FROM notes WHERE id = $1`)

type NoteID struct {
	ID int64 `path:"id"`
}

type CreateNote struct {
	Body struct {
		Title string `validate:"min=1,max=200"`
		Body  string
	}
}

type ListNotes struct {
	pg.FeedQuery
}

type UpdateNote struct {
	ID   int64 `path:"id"`
	Body struct {
		Title bites.Opt[string] `validate:"min=1,max=200"`
		Body  bites.Opt[string]
	}
}

type notesAPI struct {
	db   pg.DB
	show bites.Route[NoteID]
}

func (h *notesAPI) create(ctx context.Context, in CreateNote) (bites.Created[Note], error) {
	n, err := notes.Insert(ctx, h.db, Note{Title: in.Body.Title, Body: in.Body.Body})
	if err != nil {
		return bites.Created[Note]{}, err
	}
	return bites.Created[Note]{Body: n, Location: h.show.URL(NoteID{ID: n.ID})}, nil
}

func (h *notesAPI) get(ctx context.Context, in NoteID) (Note, error) {
	return findNote.One(ctx, h.db, in.ID)
}

func (h *notesAPI) list(ctx context.Context, in ListNotes) (pg.FeedPage[Note], error) {
	return notesNewestFirst.Fetch(ctx, h.db, in.FeedQuery)
}

func (h *notesAPI) patch(ctx context.Context, in UpdateNote) (Note, error) {
	return patchNote.One(ctx, h.db, in.ID, in.Body.Title, in.Body.Body)
}

func (h *notesAPI) remove(ctx context.Context, in NoteID) (bites.NoContent, error) {
	return bites.NoContent{}, notes.Delete(ctx, h.db, in.ID)
}

func newApp(db pg.DB, key bites.Secret) *bites.App {
	app := bites.New(bites.Options{})
	h := &notesAPI{db: db}
	api := app.Require(bites.APIKey("X-API-Key", key))
	api.Post("/notes", h.create)
	h.show = api.Get("/notes/{id}", h.get)
	api.Get("/notes", h.list)
	api.Patch("/notes/{id}", h.patch)
	api.Delete("/notes/{id}", h.remove)
	return app
}

func main() {
	key := os.Getenv("API_KEY")
	if key == "" {
		log.Fatal("API_KEY is not set")
	}
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		log.Fatal("DATABASE_URL is not set")
	}
	addr := os.Getenv("LISTEN")
	if addr == "" {
		addr = ":8080"
	}
	db := pg.Open(bites.NewSecret(url), pg.Options{})
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	app := newApp(db, bites.NewSecret(key))
	app.Manage(db, migrate.FS("app", migrations, "migrations"))
	if err := app.ListenAndServe(ctx, addr); err != nil {
		log.Fatal(err)
	}
}
