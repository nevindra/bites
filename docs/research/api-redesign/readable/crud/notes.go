//go:build ignore

package main

import (
	"context"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/modules/pg"
)

// Note is one row of the notes table and what the API answers.
type Note struct {
	ID        int64 `db:",default"`
	Title     string
	Body      string
	CreatedAt time.Time `db:",default"`
}

var (
	notesTable = pg.NewTable[Note]("notes")
	findNote   = pg.NewQuery[Note](`SELECT id, title, body, created_at FROM notes WHERE id = $1`)
	allNotes   = pg.NewFeed[Note](`SELECT id, title, body, created_at FROM notes`, pg.Desc("id"))
	patchNote  = pg.NewQuery[Note](`UPDATE notes SET title = coalesce($2, title), body = coalesce($3, body)
		WHERE id = $1 RETURNING id, title, body, created_at`)
)

// Notes holds what the handlers need; its methods are the handlers.
type Notes struct {
	db   pg.DB
	show bites.Route[NoteID]
}

// NoteID is the input of every route of one note.
type NoteID struct {
	ID int64 `path:"id"`
}

type CreateNote struct {
	Body struct {
		Title string `validate:"min=1,max=200"`
		Body  string
	}
}

func (h *Notes) Create(ctx context.Context, in CreateNote) (bites.Created[Note], error) {
	n, err := notesTable.Insert(ctx, h.db, Note{Title: in.Body.Title, Body: in.Body.Body})
	return bites.Created[Note]{Body: n, Location: h.show.URL(NoteID{ID: n.ID})}, err
}

func (h *Notes) Get(ctx context.Context, in NoteID) (Note, error) {
	return findNote.One(ctx, h.db, in.ID) // pg.ErrNotFound answers 404 by itself
}

// List takes ?after= and ?limit= (1 to 100, 50 when absent) from pg.FeedQuery.
func (h *Notes) List(ctx context.Context, in pg.FeedQuery) (pg.FeedPage[Note], error) {
	return allNotes.Fetch(ctx, h.db, in)
}

type PatchNote struct {
	ID   int64 `path:"id"`
	Body struct {
		Title bites.Opt[string] `validate:"min=1,max=200"`
		Body  bites.Opt[string]
	}
}

// Patch changes what the body sends; an absent field is NULL in SQL, which coalesce keeps.
func (h *Notes) Patch(ctx context.Context, in PatchNote) (Note, error) {
	return patchNote.One(ctx, h.db, in.ID, in.Body.Title, in.Body.Body)
}

func (h *Notes) Delete(ctx context.Context, in NoteID) (bites.NoContent, error) {
	return bites.NoContent{}, notesTable.Delete(ctx, h.db, in.ID)
}
