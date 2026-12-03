package pg

import (
	"slices"
	"testing"
	"time"
	"uuid"

	"github.com/nevindra/bites"
)

// A Note is a row whose key is a uuid column filled by bites.NewID (ADR 0109).
type Note struct {
	ID   uuid.UUID
	Body string
}

var (
	notes     = NewTable[Note]("notes")
	notesById = NewQuery[Note](`SELECT id, body FROM notes ORDER BY id`)
)

func TestAUUIDKeyMadeByNewIDRoundTripsThroughATableAndASelectOrderedByItIsTheOrderOfCreation(t *testing.T) {
	t.Parallel()
	db := begin(t)
	var made []uuid.UUID
	for _, body := range []string{"first", "second", "third", "fourth"} {
		n, err := notes.Insert(ctx, db, Note{ID: bites.NewID(ctx), Body: body})
		if err != nil {
			t.Fatal(err)
		}
		made = append(made, n.ID)
	}
	rows, err := notesById.All(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	var got []uuid.UUID
	for _, r := range rows {
		got = append(got, r.ID)
	}
	if !slices.Equal(got, made) {
		t.Fatalf("select ... order by id returned %v, want the ids in the order they were made %v", got, made)
	}
	n, err := notes.Update(ctx, db, Note{ID: made[1], Body: "changed"})
	if err != nil || n.Body != "changed" {
		t.Fatalf("Update by the uuid key: %+v, %v", n, err)
	}
}

func TestAUUIDv7MadeByNewIDAndOneMadeByTheDatabaseSortInTheSameColumn(t *testing.T) {
	t.Parallel()
	db := begin(t)
	var version int
	if err := db.QueryRow(ctx, `SELECT current_setting('server_version_num')::int`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version < 180000 {
		t.Skip("uuidv7() is Postgres 18's")
	}
	// Two milliseconds apart: inside one millisecond each side orders its own ids and not the other's.
	before := bites.NewID(ctx)
	time.Sleep(2 * time.Millisecond)
	var fromDB uuid.UUID
	if err := db.QueryRow(ctx, `SELECT uuidv7()`).Scan(&fromDB); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	after := bites.NewID(ctx)
	if fromDB[6]>>4 != 7 || before.Compare(fromDB) >= 0 || fromDB.Compare(after) >= 0 {
		t.Fatalf("uuidv7() %s does not sort between %s and %s", fromDB, before, after)
	}
}
