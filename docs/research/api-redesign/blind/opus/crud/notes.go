//go:build ignore

package main

import (
	"context"
	"time"

	"bites.dev/bites"
	"bites.dev/pg"
)

type Note struct {
	ID        int64     `json:"id"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"created_at"`
}

// The statements are checked against the database when db starts: a column
// that matches no field of Note, or a missing table, stops the app there.
var (
	insertNote = pg.NewQuery[Note](`
		INSERT INTO notes (title, body) VALUES ($1, $2)
		RETURNING id, title, body, created_at`)

	findNote = pg.NewQuery[Note](`
		SELECT id, title, body, created_at FROM notes WHERE id = $1`)

	listNotes = pg.NewQuery[Note](`
		SELECT id, title, body, created_at FROM notes
		WHERE $1::bigint IS NULL OR id < $1
		ORDER BY id DESC
		LIMIT $2`)

	updateNote = pg.NewQuery[Note](`
		UPDATE notes SET title = coalesce($2, title), body = coalesce($3, body)
		WHERE id = $1
		RETURNING id, title, body, created_at`)

	deleteNote = pg.NewExec(`DELETE FROM notes WHERE id = $1`)
)

type Notes struct {
	db   *pg.DB
	show bites.Route[NoteID]
}

type NoteID struct {
	ID int64 `path:"id"`
}

type NoteFields struct {
	Title string `json:"title" validate:"min=1,max=200"`
	Body  string `json:"body" validate:"max=10000"`
}

type CreateNote struct {
	Body NoteFields
}

func (n *Notes) create(ctx context.Context, in CreateNote) (bites.Created[Note], error) {
	note, err := insertNote.One(ctx, n.db, in.Body.Title, in.Body.Body)
	if err != nil {
		return bites.Created[Note]{}, err
	}
	return bites.Created[Note]{Body: note, Location: n.show.URL(NoteID{ID: note.ID})}, nil
}

func (n *Notes) get(ctx context.Context, in NoteID) (Note, error) {
	// pg.ErrNotFound answers 404 by itself.
	return findNote.One(ctx, n.db, in.ID)
}

type ListNotes struct {
	Limit  int              `query:"limit" default:"20" validate:"min=1,max=100"`
	Cursor bites.Opt[int64] `query:"cursor"`
}

type NotePage struct {
	Items      []Note           `json:"items"`
	NextCursor bites.Opt[int64] `json:"next_cursor"`
}

func (n *Notes) list(ctx context.Context, in ListNotes) (NotePage, error) {
	// One row more than asked tells whether there is a next page.
	notes, err := listNotes.All(ctx, n.db, in.Cursor, in.Limit+1)
	if err != nil {
		return NotePage{}, err
	}
	page := NotePage{Items: notes}
	if len(notes) > in.Limit {
		page.Items = notes[:in.Limit]
		page.NextCursor = bites.Some(page.Items[in.Limit-1].ID)
	}
	return page, nil
}

type UpdateNote struct {
	ID   int64 `path:"id"`
	Body struct {
		Title bites.Opt[string] `json:"title" validate:"min=1,max=200"`
		Body  bites.Opt[string] `json:"body" validate:"max=10000"`
	}
}

func (n *Notes) update(ctx context.Context, in UpdateNote) (Note, error) {
	// An absent field is NULL in SQL, so coalesce keeps the stored value.
	return updateNote.One(ctx, n.db, in.ID, in.Body.Title, in.Body.Body)
}

func (n *Notes) delete(ctx context.Context, in NoteID) (bites.NoContent, error) {
	deleted, err := deleteNote.Exec(ctx, n.db, in.ID)
	if err != nil {
		return bites.NoContent{}, err
	}
	if deleted == 0 {
		return bites.NoContent{}, bites.NotFound("no note with id %d", in.ID)
	}
	return bites.NoContent{}, nil
}
