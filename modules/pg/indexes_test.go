package pg

import (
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

func TestAFeedWhoseOrderNoIndexHoldsIsNamedWithTheIndexToCreate(t *testing.T) {
	db := begin(t)
	if _, err := db.Exec(ctx, `CREATE TABLE idx_events (id bigint PRIMARY KEY, user_id bigint NOT NULL, name text NOT NULL, created_at timestamptz NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	msg := checkIndexesOf(t, db, func() {
		NewFeed[idxRow](`SELECT id, user_id, name, created_at FROM idx_events WHERE user_id = $1`, Desc("created_at", "id"))
	})
	for _, want := range []string{"1 Feed has no index that serves its order", "indexes_test.go:", "pg.NewFeed[pg.idxRow]", "orders the rows of idx_events by (created_at, id) descending", "-- bites:no-transaction", "CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_events_created_at_id_idx ON idx_events (created_at, id)", "(user_id, created_at, id) for WHERE user_id = $1"} {
		if !strings.Contains(msg, want) {
			t.Errorf("the error lacks %q:\n%s", want, msg)
		}
	}
	if msg := checkIndexesOf(t, db, func() {
		NewFeed[idxRow](`SELECT id, user_id, name, created_at FROM idx_events`, Asc("id"))
	}); msg != "" {
		t.Errorf("the primary key serves an order by id: %s", msg)
	}
}

func TestAnIndexServesAFeedWhenItHoldsTheOrderNextToEachOtherInOneDirectionAfterOtherColumns(t *testing.T) {
	db := begin(t)
	if _, err := db.Exec(ctx, `CREATE TABLE idx_a (id bigint PRIMARY KEY, user_id bigint NOT NULL, name text NOT NULL, created_at timestamptz NOT NULL);
CREATE INDEX ON idx_a (user_id, created_at, id);
CREATE TABLE idx_b (id bigint PRIMARY KEY, user_id bigint NOT NULL, name text NOT NULL, created_at timestamptz NOT NULL);
CREATE INDEX ON idx_b (created_at DESC, id ASC);
CREATE TABLE idx_c (id bigint PRIMARY KEY, user_id bigint NOT NULL, name text NOT NULL, created_at timestamptz NOT NULL);
CREATE INDEX ON idx_c (created_at, user_id, id);
CREATE INDEX ON idx_c (lower(name), id);
CREATE TABLE idx_d (id bigint PRIMARY KEY, user_id bigint NOT NULL, name text NOT NULL, created_at timestamptz NOT NULL);
CREATE INDEX ON idx_d (created_at DESC, id DESC) WHERE user_id > 0;
CREATE VIEW idx_v AS SELECT id, user_id, name, created_at FROM idx_c`); err != nil {
		t.Fatal(err)
	}
	msg := checkIndexesOf(t, db, func() {
		NewFeed[idxRow](`SELECT id, user_id, name, created_at FROM idx_a WHERE user_id = $1`, Desc("created_at", "id"))
		NewFeed[idxRow](`SELECT id, user_id, name, created_at FROM idx_b`, Asc("created_at", "id"))
		NewFeed[idxRow](`SELECT id, user_id, name, created_at FROM idx_c`, Asc("created_at", "id"))
		NewFeed[idxRow](`SELECT id, user_id, name, created_at FROM idx_c`, Asc("name", "id"))
		NewFeed[idxRow](`SELECT id, user_id, name, created_at FROM idx_d WHERE user_id > 0`, Asc("created_at", "id"))
		NewFeed[idxRow](`SELECT id, user_id, name, created_at FROM idx_v`, Asc("name", "id"))
		NewFeed[idxRow](`SELECT id, user_id, lower(name) AS name, created_at FROM idx_c`, Asc("name", "id"))
	})
	if strings.Contains(msg, "idx_a ") {
		t.Errorf("an index after an equality column serves the order:\n%s", msg)
	}
	for _, want := range []string{"orders the rows of idx_b by (created_at, id) ascending", "orders the rows of idx_c by (created_at, id)", "orders the rows of idx_c by (name, id)", "orders the rows of idx_d by (created_at, id) ascending", "4 Feeds have no index that serve"} {
		if !strings.Contains(msg, want) {
			t.Errorf("mixed directions, columns apart, partial indexes and expression indexes do not serve the order; the error lacks %q:\n%s", want, msg)
		}
	}
	if strings.Contains(msg, "idx_v") {
		t.Errorf("an order through a view or of an expression is not checked:\n%s", msg)
	}
}

func TestASortedFeedNamesEachSortedColumnNoIndexServesOnceForBothDirections(t *testing.T) {
	db := begin(t)
	if _, err := db.Exec(ctx, `CREATE TABLE idx_users (id bigint PRIMARY KEY, user_id bigint NOT NULL, name text NOT NULL, created_at timestamptz NOT NULL);
CREATE INDEX ON idx_users (created_at, id)`); err != nil {
		t.Fatal(err)
	}
	msg := checkIndexesOf(t, db, func() {
		NewSortedFeed[idxRow, idxSort](`SELECT id, user_id, name, created_at FROM idx_users`)
	})
	if !strings.Contains(msg, "1 Feed has no index that serves its order") || strings.Count(msg, "by (name, id)") != 1 || strings.Contains(msg, "created_at, id") {
		t.Errorf("only the sort by name lacks an index, said once:\n%s", msg)
	}
	if !strings.Contains(msg, "pg.NewSortedFeed[pg.idxRow, pg.idxSort] sort name") {
		t.Errorf("the line names the sort:\n%s", msg)
	}
}

func TestCheckIndexesLeavesAFeedThatDoesNotPrepareToCheckAndRefusesANilDB(t *testing.T) {
	db := begin(t)
	if msg := checkIndexesOf(t, db, func() {
		NewFeed[idxRow](`SELECT id, user_id, name, created_at FROM idx_missing`, Asc("id"))
	}); msg != "" {
		t.Errorf("a feed whose table is missing is Check's to report: %s", msg)
	}
	if err := CheckIndexes(ctx, nil); err == nil || !strings.Contains(err.Error(), "the DB is nil") {
		t.Errorf("a nil DB: %v", err)
	}
}

func TestAnIndexInAnotherNullsOrderOperatorClassOrCollationDoesNotServeAFeed(t *testing.T) {
	db := begin(t)
	if _, err := db.Exec(ctx, `CREATE TABLE idx_nulls (id bigint PRIMARY KEY, user_id bigint NOT NULL, name text NOT NULL, created_at timestamptz NOT NULL);
CREATE INDEX ON idx_nulls (created_at ASC NULLS FIRST, id);
CREATE TABLE idx_pattern (id bigint PRIMARY KEY, user_id bigint NOT NULL, name text NOT NULL, created_at timestamptz NOT NULL);
CREATE INDEX ON idx_pattern (name text_pattern_ops, id);
CREATE TABLE idx_last (id bigint PRIMARY KEY, user_id bigint NOT NULL, name text NOT NULL, created_at timestamptz NOT NULL);
CREATE INDEX ON idx_last (created_at DESC NULLS LAST, id DESC);
CREATE TABLE idx_collate (id bigint PRIMARY KEY, user_id bigint NOT NULL, name text NOT NULL, created_at timestamptz NOT NULL);
CREATE INDEX ON idx_collate (name COLLATE "C", id);
CREATE TABLE idx_desc (id bigint PRIMARY KEY, user_id bigint NOT NULL, name text NOT NULL, created_at timestamptz NOT NULL);
CREATE INDEX ON idx_desc (created_at DESC, id DESC)`); err != nil {
		t.Fatal(err)
	}
	msg := checkIndexesOf(t, db, func() {
		NewFeed[idxRow](`SELECT id, user_id, name, created_at FROM idx_nulls`, Asc("created_at", "id"))
		NewFeed[idxRow](`SELECT id, user_id, name, created_at FROM idx_pattern`, Asc("name", "id"))
		NewFeed[idxRow](`SELECT id, user_id, name, created_at FROM idx_last`, Desc("created_at", "id"))
		NewFeed[idxRow](`SELECT id, user_id, name, created_at FROM idx_collate`, Asc("name", "id"))
		NewFeed[idxRow](`SELECT id, user_id, name, created_at FROM idx_desc`, Asc("created_at", "id"))
	})
	for _, want := range []string{"4 Feeds have no index that serve", "rows of idx_nulls", "rows of idx_pattern", "rows of idx_last", "rows of idx_collate"} {
		if !strings.Contains(msg, want) {
			t.Errorf("the error lacks %q:\n%s", want, msg)
		}
	}
	if strings.Contains(msg, "idx_desc") {
		t.Errorf("an index of the default NULLS order, read either way, serves:\n%s", msg)
	}
}
