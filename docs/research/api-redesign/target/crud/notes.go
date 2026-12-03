//go:build ignore

package main

import (
	"context"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/modules/pg"
)

// Note is one row of the notes table.
type Note struct {
	ID        int64 `db:",default"`
	Title     string
	Body      string
	CreatedAt time.Time `db:",default"`
}

// Title is a note's title, 1 to 200 characters.
type Title string

func (Title) Length() (min, max int) { return 1, 200 }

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
	show bites.Route[GetNote]
}

type CreateNote struct {
	Body struct {
		Title Title
		Body  string
	}
}

func (h *Notes) Create(ctx context.Context, in CreateNote) (bites.Created[Note], error) {
	n, err := notesTable.Insert(ctx, h.db, Note{Title: string(in.Body.Title), Body: in.Body.Body})
	return bites.CreatedAt(h.show, n, func(in *GetNote) { in.Path.ID = n.ID }), err // T15
}

type GetNote struct {
	Path struct{ ID int64 }
}

func (h *Notes) Get(ctx context.Context, in GetNote) (Note, error) {
	return findNote.One(ctx, h.db, in.Path.ID)
}

// Limit is how many notes a page holds, 1 to 100.
type Limit int

func (Limit) Range() (min, max int64) { return 1, 100 }

type ListQuery struct {
	After bites.Opt[pg.Cursor]
	Limit Limit
}

func (ListQuery) Defaults() map[string]string { return map[string]string{"Limit": "50"} }

type ListNotes struct {
	Query ListQuery
}

func (h *Notes) List(ctx context.Context, in ListNotes) (pg.FeedPage[Note], error) {
	return allNotes.Fetch(ctx, h.db, in.Query.After, pg.Limit(in.Query.Limit))
}

type PatchNote struct {
	Path struct{ ID int64 }
	Body struct {
		Title bites.Opt[Title]
		Body  bites.Opt[string]
	}
}

func (h *Notes) Patch(ctx context.Context, in PatchNote) (Note, error) {
	return patchNote.One(ctx, h.db, in.Path.ID, in.Body.Title, in.Body.Body)
}

type DeleteNote struct {
	Path struct{ ID int64 }
}

// T21: Table.Delete by key, pg.ErrNotFound (a 404) when no row was there.
func (h *Notes) Delete(ctx context.Context, in DeleteNote) (bites.NoContent, error) {
	return bites.NoContent{}, notesTable.Delete(ctx, h.db, in.Path.ID)
}
