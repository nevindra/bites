package sqlite

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

type idxRow struct {
	ID        int64
	UserID    int64
	Name      string
	CreatedAt time.Time
}

type idxSort struct{}

func (idxSort) SortBy() SortBy { return SortBy{Unique: "id", Columns: []string{"name", "created_at"}} }

// checkIndexesOf declares what declare makes with the registry holding only it, and returns what
// CheckIndexes says.
func checkIndexesOf(t *testing.T, db DB, declare func()) string {
	t.Helper()
	var err error
	withOnly(t, nil, func() {
		declare()
		err = CheckIndexes(ctx, db)
	})
	if err == nil {
		return ""
	}
	return err.Error()
}

const idxTable = `CREATE TABLE idx_events (id INTEGER PRIMARY KEY, user_id INTEGER NOT NULL, name TEXT NOT NULL, created_at TEXT NOT NULL) STRICT`

func TestAFeedWhosePlanSortsInATemporaryBTreeIsNamedWithTheIndexToCreate(t *testing.T) {
	db := open(t)
	if _, err := db.ExecContext(ctx, idxTable); err != nil {
		t.Fatal(err)
	}
	msg := checkIndexesOf(t, db, func() {
		NewFeed[idxRow](`SELECT id, user_id, name, created_at FROM idx_events WHERE user_id = $1`, Desc("created_at", "id"))
	})
	for _, want := range []string{"1 Feed has no index that serves its order", "indexes_test.go:", "sqlite.NewFeed[sqlite.idxRow]", "orders the rows of idx_events by (created_at, id) descending", "USE TEMP B-TREE FOR ORDER BY", "add CREATE INDEX idx_events_created_at_id ON idx_events (created_at, id) in a migration", "(user_id, created_at, id) for WHERE user_id = $1"} {
		if !strings.Contains(msg, want) {
			t.Errorf("the error lacks %q:\n%s", want, msg)
		}
	}
	if msg := checkIndexesOf(t, db, func() {
		NewFeed[idxRow](`SELECT id, user_id, name, created_at FROM idx_events`, Asc("id"))
	}); msg != "" {
		t.Errorf("the rowid serves an order by id: %s", msg)
	}
}

func TestAnIndexThePlannerReadsInOrderServesAFeedInEitherDirectionAfterAnEqualityColumn(t *testing.T) {
	db := open(t)
	if _, err := db.ExecContext(ctx, idxTable+`; CREATE INDEX idx_events_user_created ON idx_events (user_id, created_at)`); err != nil {
		t.Fatal(err)
	}
	for _, o := range []Order{Desc("created_at", "id"), Asc("created_at", "id")} {
		if msg := checkIndexesOf(t, db, func() {
			NewFeed[idxRow](`SELECT id, user_id, name, created_at FROM idx_events WHERE user_id = $1`, o)
		}); msg != "" {
			t.Errorf("an index on (user_id, created_at), whose rows end with the rowid, serves %v: %s", o, msg)
		}
	}
	if msg := checkIndexesOf(t, db, func() {
		NewFeed[idxRow](`SELECT id, user_id, name, created_at FROM idx_events WHERE name = $1`, Desc("created_at", "id"))
	}); !strings.Contains(msg, "1 Feed has no index") {
		t.Errorf("an index led by user_id does not serve a feed WHERE name = $1: %q", msg)
	}
}

func TestASortedFeedNamesEachSortedColumnNoIndexServesOnceForBothDirections(t *testing.T) {
	db := open(t)
	if _, err := db.ExecContext(ctx, idxTable+`; CREATE INDEX idx_events_name ON idx_events (name)`); err != nil {
		t.Fatal(err)
	}
	msg := checkIndexesOf(t, db, func() {
		NewSortedFeed[idxRow, idxSort](`SELECT id, user_id, name, created_at FROM idx_events`)
	})
	if !strings.Contains(msg, "1 Feed has no index") || !strings.Contains(msg, "by (created_at, id)") || strings.Contains(msg, "by (name, id)") || strings.Count(msg, "\n\t") != 1 {
		t.Errorf("want one line, for created_at:\n%s", msg)
	}
}

func TestCheckIndexesLeavesAFeedThatDoesNotPrepareToCheckAndRefusesANilDB(t *testing.T) {
	db := open(t)
	if msg := checkIndexesOf(t, db, func() {
		NewFeed[idxRow](`SELECT id, user_id, name, created_at FROM no_such_table`, Asc("id"))
	}); msg != "" {
		t.Errorf("a Feed that does not prepare: %s", msg)
	}
	mustContain(t, CheckIndexes(ctx, nil), "the DB is nil")
}

func TestCheckIndexesWhoseContextEndedReturnsItsErrorAndNotNothingWrong(t *testing.T) {
	db := open(t)
	c, cancel := context.WithCancel(ctx)
	cancel()
	var err error
	withOnly(t, []declared{ordersOf}, func() { err = CheckIndexes(c, db) })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("CheckIndexes = %v; want context.Canceled", err)
	}
}
