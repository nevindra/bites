// Command crud keeps notes in Postgres, behind a shared API key.
package main

import (
	"context"
	"embed"
	"fmt"
	"log/slog"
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

// Note is a note as stored and as answered.
type Note struct {
	ID        int64
	Title     string
	Body      string
	CreatedAt time.Time
}

var (
	insertNote = pg.NewQuery[Note](`INSERT INTO notes (title, body) VALUES ($1, $2) RETURNING id, title, body, created_at`)
	findNote   = pg.NewQuery[Note](`SELECT id, title, body, created_at FROM notes WHERE id = $1`)
	patchNote  = pg.NewQuery[Note](`UPDATE notes SET title = COALESCE($2, title), body = COALESCE($3, body) WHERE id = $1 RETURNING id, title, body, created_at`)
	deleteNote = pg.NewStatement(`DELETE FROM notes WHERE id = $1`)
	listNotes  = pg.NewFeed[Note](`SELECT id, title, body, created_at FROM notes`, pg.Desc("created_at", "id"))
)

// CreateNote is the Input of POST /notes.
type CreateNote struct {
	Body struct {
		Title string `validate:"min=1,max=200" example:"buy milk"`
		Body  string `example:"two litres"`
	}
}

// NoteID is the Input of the routes of one note.
type NoteID struct {
	ID int64 `path:"id"`
}

// PatchNote is the Input of PATCH /notes/{id}: a field left out keeps its value.
type PatchNote struct {
	ID   int64 `path:"id"`
	Body struct {
		Title bites.Opt[string] `validate:"min=1,max=200"`
		Body  bites.Opt[string]
	}
}

// ListNotes is the Input of GET /notes: ?limit= and ?after=.
type ListNotes struct {
	pg.FeedQuery
}

type notes struct {
	db   pg.DB
	show bites.Route[NoteID]
}

func (n *notes) create(ctx context.Context, in CreateNote) (bites.Created[Note], error) {
	note, err := insertNote.One(ctx, n.db, in.Body.Title, in.Body.Body)
	if err != nil {
		return bites.Created[Note]{}, err
	}
	return bites.Created[Note]{Body: note, Location: n.show.URL(NoteID{ID: note.ID})}, nil
}

func (n *notes) get(ctx context.Context, in NoteID) (Note, error) {
	return findNote.One(ctx, n.db, in.ID) // no row is pg.ErrNotFound, a 404
}

func (n *notes) list(ctx context.Context, in ListNotes) (pg.FeedPage[Note], error) {
	return listNotes.Fetch(ctx, n.db, in.FeedQuery)
}

func (n *notes) patch(ctx context.Context, in PatchNote) (Note, error) {
	return patchNote.One(ctx, n.db, in.ID, in.Body.Title, in.Body.Body)
}

func (n *notes) delete(ctx context.Context, in NoteID) (bites.NoContent, error) {
	return bites.NoContent{}, deleteNote.ExecOne(ctx, n.db, in.ID)
}

// Config is what the app is built from.
type Config struct {
	// Pool is the database; nil builds the app with no database, for a test of the key alone.
	Pool   *pg.Pool
	APIKey bites.Secret
}

// newApp builds the service.
func newApp(cfg Config) *bites.App {
	app := bites.New(bites.Options{})
	n := &notes{}
	if cfg.Pool != nil {
		n.db = cfg.Pool
		// the pool migrates, then refuses to start when the database cannot be reached
		// or a statement does not fit the table
		app.Manage(cfg.Pool, migrate.FS("crud", migrations, "migrations"))
	}
	keyed := app.Require(bites.APIKey("X-API-Key", cfg.APIKey))
	n.show = keyed.Get("/notes/{id}", n.get)
	keyed.Post("/notes", n.create)
	keyed.Get("/notes", n.list)
	keyed.Patch("/notes/{id}", n.patch)
	keyed.Delete("/notes/{id}", n.delete)
	return app
}

func main() {
	if err := run(); err != nil {
		slog.Error("crud stopped", "err", err)
		os.Exit(1)
	}
}

func run() error {
	key := os.Getenv("API_KEY")
	if key == "" {
		return fmt.Errorf("API_KEY is not set: give the key every caller sends in X-API-Key")
	}
	addr := os.Getenv("LISTEN")
	if addr == "" {
		addr = ":8080"
	}
	pool := pg.Open(bites.NewSecret(os.Getenv("DATABASE_URL")), pg.Options{})
	app := newApp(Config{Pool: pool, APIKey: bites.NewSecret(key)})

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return app.ListenAndServe(ctx, addr)
}
