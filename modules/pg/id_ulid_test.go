package pg

import (
	"testing"

	"github.com/nevindra/bites"
)

// A NoteULID is the same table with a ULID key: stored as the uuid column through ULID's Value and
// Scan (ADR 0109).
type NoteULID struct {
	ID   bites.ULID
	Body string
}

var (
	notesULID     = NewTable[NoteULID]("notes")
	notesULIDById = NewQuery[NoteULID](`SELECT id, body FROM notes WHERE id >= $1 ORDER BY id`)
	noteULIDByID  = NewQuery[NoteULID](`SELECT id, body FROM notes WHERE id = $1`)
)

func TestAULIDKeyIsStoredInAUUIDColumnReadBackAndOrderedByItAsItWasMade(t *testing.T) {
	t.Parallel()
	db := begin(t)
	var made []bites.ULID
	for _, body := range []string{"first", "second", "third", "fourth"} {
		n, err := notesULID.Insert(ctx, db, NoteULID{ID: bites.NewULID(ctx), Body: body})
		if err != nil {
			t.Fatal(err)
		}
		made = append(made, n.ID)
	}
	rows, err := notesULIDById.All(ctx, db, made[0])
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 4 {
		t.Fatalf("%d rows, want 4", len(rows))
	}
	for i, r := range rows {
		if r.ID != made[i] {
			t.Fatalf("row %d is %s, want the ULIDs in the order they were made: %v", i, r.ID, made)
		}
	}
	one, err := noteULIDByID.One(ctx, db, made[2])
	if err != nil || one.Body != "third" {
		t.Fatalf("find by ULID: %+v, %v", one, err)
	}
	if n, err := notesULID.Update(ctx, db, NoteULID{ID: made[1], Body: "changed"}); err != nil || n.Body != "changed" {
		t.Fatalf("Update by the ULID key: %+v, %v", n, err)
	}
	var column string
	if err := db.QueryRow(ctx, `SELECT pg_typeof(id)::text FROM notes LIMIT 1`).Scan(&column); err != nil || column != "uuid" {
		t.Fatalf("the column is %s, %v, want uuid", column, err)
	}
}

// Check cannot refuse a text column for a ULID: Scan reads the 26 characters too, so a column that
// was text keeps reading, but Value writes uuid text, so the guide says to use a uuid column.
func TestAULIDOverATextColumnPassesCheckAndIsWrittenAsUUIDText(t *testing.T) {
	t.Parallel()
	db := begin(t)
	if _, err := db.Exec(ctx, `CREATE TEMP TABLE zulid (id text PRIMARY KEY, body text NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	q := NewQuery[NoteULID](`SELECT id, body FROM zulid`)
	var err error
	withOnly(t, []declared{q}, func() { err = checkDecls(ctx, db) })
	if err != nil {
		t.Fatalf("Check over a text column: %v", err)
	}
	id := bites.NewULID(ctx)
	if _, err := db.Exec(ctx, `INSERT INTO zulid VALUES ($1, 'x')`, id); err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := db.QueryRow(ctx, `SELECT id FROM zulid`).Scan(&stored); err != nil || len(stored) != 36 {
		t.Fatalf("a ULID written to a text column is %q, %v, want the 36 characters of uuid text", stored, err)
	}
	got, err := q.One(ctx, db)
	if err != nil || got.ID != id {
		t.Fatalf("read back from the text column: %v, %v", got.ID, err)
	}
}
