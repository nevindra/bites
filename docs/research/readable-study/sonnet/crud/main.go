// Command crud keeps notes in Postgres behind an API key.
package main

import (
	"context"
	"crypto/sha256"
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
var migrationFiles embed.FS

var migrations = migrate.FS("app", migrationFiles, "migrations")

// Note is a row of notes and its answer.
type Note struct {
	ID        int64 `db:",default"`
	Title     string
	Body      string
	CreatedAt time.Time `db:",default"`
}

const noteColumns = `id, title, body, created_at`

var (
	insertNote = pg.NewTable[Note]("notes")
	findNote   = pg.NewQuery[Note](`SELECT ` + noteColumns + ` FROM notes WHERE id = $1`)
	listNotes  = pg.NewFeed[Note](`SELECT `+noteColumns+` FROM notes`, pg.Desc("created_at", "id"))
	patchNote  = pg.NewQuery[Note](`UPDATE notes SET title = COALESCE($2, title), body = COALESCE($3, body)
		WHERE id = $1 RETURNING ` + noteColumns)
	deleteNote = pg.NewStatement(`DELETE FROM notes WHERE id = $1`)
)

// NoteID is the input of the routes that name one note.
type NoteID struct {
	ID int64 `path:"id"`
}

// CreateNote is the input of POST /notes.
type CreateNote struct {
	Body struct {
		Title string `validate:"min=1,max=200"`
		Body  string
	}
}

// PatchNote is the input of PATCH /notes/{id}.
type PatchNote struct {
	ID   int64 `path:"id"`
	Body struct {
		Title bites.Opt[string] `validate:"min=1,max=200"`
		Body  bites.Opt[string]
	}
}

// ListNotes is the input of GET /notes.
type ListNotes struct {
	pg.FeedQuery
}

// NoteList is a page of notes.
type NoteList struct {
	Items []Note
	Next  bites.Opt[pg.Cursor]
}

// Notes serves the note routes over a database.
type Notes struct {
	db      pg.DB
	show    bites.Route[NoteID]
	cursors *bites.Sealer[pg.Cursor] // a cursor leaves the service sealed, so an altered one does not open
}

func (h *Notes) create(ctx context.Context, in CreateNote) (bites.Created[Note], error) {
	n, err := insertNote.Insert(ctx, h.db, Note{Title: in.Body.Title, Body: in.Body.Body})
	if err != nil {
		return bites.Created[Note]{}, err
	}
	return bites.Created[Note]{Body: n, Location: h.show.URL(NoteID{ID: n.ID})}, nil
}

func (h *Notes) get(ctx context.Context, in NoteID) (Note, error) {
	return findNote.One(ctx, h.db, in.ID)
}

func (h *Notes) list(ctx context.Context, in ListNotes) (NoteList, error) {
	q := in.FeedQuery
	if sealed, ok := q.After.Get(); ok {
		cur, err := h.cursors.Open(ctx, string(sealed))
		if err != nil {
			return NoteList{}, bites.InvalidAt("query.after", "the cursor was altered or is not one this list gave")
		}
		q.After = bites.Some(cur)
	}
	page, err := listNotes.Fetch(ctx, h.db, q)
	if err != nil {
		return NoteList{}, err
	}
	out := NoteList{Items: page.Items}
	if cur, ok := page.Next.Get(); ok {
		sealed, err := h.cursors.Seal(cur, time.Time{})
		if err != nil {
			return NoteList{}, err
		}
		out.Next = bites.Some(pg.Cursor(sealed))
	}
	return out, nil
}

func (h *Notes) patch(ctx context.Context, in PatchNote) (Note, error) {
	return patchNote.One(ctx, h.db, in.ID, in.Body.Title, in.Body.Body)
}

func (h *Notes) remove(ctx context.Context, in NoteID) (bites.NoContent, error) {
	return bites.NoContent{}, deleteNote.ExecOne(ctx, h.db, in.ID)
}

// cursorKey derives the key that seals cursors from the API key, so no setting is added.
func cursorKey(apiKey bites.Secret) bites.Key {
	return bites.Key(sha256.Sum256([]byte("notes-cursor:" + apiKey.Reveal())))
}

// routes adds the note routes to app, all behind the key.
func routes(app *bites.App, db pg.DB, key bites.Secret) {
	h := &Notes{db: db, cursors: bites.NewSealer[pg.Cursor]("notes-cursor", cursorKey(key))}
	r := app.Require(bites.APIKey("X-API-Key", key))
	r.Post("/notes", h.create)
	h.show = r.Get("/notes/{id}", h.get)
	r.Get("/notes", h.list)
	r.Patch("/notes/{id}", h.patch)
	r.Delete("/notes/{id}", h.remove)
}

// newApp is the whole service: the routes, the pool and the migrations.
func newApp(pool *pg.Pool, key bites.Secret) *bites.App {
	app := bites.New()
	routes(app, pool, key)
	app.Manage(pool, migrations)
	return app
}

func main() {
	addr := os.Getenv("LISTEN")
	if addr == "" {
		addr = ":8080"
	}
	pool := pg.Open(bites.NewSecret(os.Getenv("DATABASE_URL")), pg.Options{})
	app := newApp(pool, bites.NewSecret(os.Getenv("API_KEY")))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := app.ListenAndServe(ctx, addr); err != nil {
		log.Fatal(err)
	}
}
