//go:build ignore

package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"bites.dev/bites"
	"bites.dev/bites/pg"
)

// Note is both the row (db names are snake_case of the field) and the wire
// object (json names are lowerCamel of the field).
type Note struct {
	ID        int64
	Title     string
	Body      string
	CreatedAt time.Time
}

// Statements are package-level: the app checks every one against the
// database, and its columns against Note, before it serves.
var (
	insertNote = pg.Query[Note](`INSERT INTO notes (title, body) VALUES ($1, $2)
		RETURNING id, title, body, created_at`)
	findNote  = pg.Query[Note](`SELECT id, title, body, created_at FROM notes WHERE id = $1`)
	listNotes = pg.Query[Note](`SELECT id, title, body, created_at FROM notes
		WHERE id > $1 ORDER BY id LIMIT $2`)
	patchNote = pg.Query[Note](`UPDATE notes
		SET title = coalesce($2, title), body = coalesce($3, body)
		WHERE id = $1 RETURNING id, title, body, created_at`)
	deleteNote = pg.Exec(`DELETE FROM notes WHERE id = $1`)
)

type Notes struct{ db *pg.DB }

type NewNote struct {
	Title string `validate:"min=1,max=100"`
	Body  string `validate:"max=10000"`
}

type CreateNote struct {
	Body NewNote
}

func (n *Notes) create(ctx context.Context, in CreateNote) (bites.Created[Note], error) {
	note, err := insertNote.One(ctx, n.db, in.Body.Title, in.Body.Body)
	if err != nil {
		return bites.Created[Note]{}, err
	}
	return bites.Created[Note]{Body: note, Location: fmt.Sprintf("/notes/%d", note.ID)}, nil
}

type NoteID struct {
	ID int64 `path:"id"`
}

func (n *Notes) get(ctx context.Context, in NoteID) (Note, error) {
	note, err := findNote.One(ctx, n.db, in.ID)
	return note, notFound(err, in.ID)
}

type ListNotes struct {
	After bites.Opt[int64] `query:"after"`
	Limit int              `query:"limit" default:"20" validate:"min=1,max=100"`
}

type NotePage struct {
	Items []Note
	Next  bites.Opt[int64] // the cursor for the next page, absent on the last one
}

func (n *Notes) list(ctx context.Context, in ListNotes) (NotePage, error) {
	// Ask for one more row than the page to learn whether there is a next page.
	rows, err := listNotes.All(ctx, n.db, in.After.Or(0), in.Limit+1)
	if err != nil {
		return NotePage{}, err
	}
	page := NotePage{Items: rows}
	if len(rows) > in.Limit {
		page.Items = rows[:in.Limit]
		page.Next = bites.Some(rows[in.Limit-1].ID)
	}
	return page, nil
}

// PatchFields are all optional: absent means "leave it alone".
type PatchFields struct {
	Title bites.Opt[string] `validate:"min=1,max=100"`
	Body  bites.Opt[string] `validate:"max=10000"`
}

type PatchNote struct {
	ID   int64 `path:"id"`
	Body PatchFields
}

func (n *Notes) patch(ctx context.Context, in PatchNote) (Note, error) {
	// An unset Opt is passed to SQL as NULL, which coalesce() keeps.
	note, err := patchNote.One(ctx, n.db, in.ID, in.Body.Title, in.Body.Body)
	return note, notFound(err, in.ID)
}

func (n *Notes) delete(ctx context.Context, in NoteID) (bites.None, error) {
	rows, err := deleteNote.Run(ctx, n.db, in.ID)
	if err == nil && rows == 0 {
		err = bites.NotFound("note %d does not exist", in.ID)
	}
	return bites.None{}, err
}

func notFound(err error, id int64) error {
	if errors.Is(err, pg.ErrNoRows) {
		return bites.NotFound("note %d does not exist", id)
	}
	return err
}
