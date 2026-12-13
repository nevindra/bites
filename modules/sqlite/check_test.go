package sqlite

import (
	"context"
	"strings"
	"testing"
	"time"
)

type wrongTypes struct {
	ID    int64
	Email int64
}

type intIntoText struct {
	ID   string
	Name string
}

type missingColumn struct {
	ID       int64 `db:",default"`
	Email    string
	Name     string
	Nickname string
}

type defaultWithout struct {
	ID      int64
	Balance int64 `db:",default"`
}

type lacksNotNull struct {
	ID    int64 `db:",default"`
	Email string
}

type updatedWithoutTrigger struct {
	ID  int64
	At  time.Time `db:",updated"`
	Raw time.Time `db:",updated"`
}

type mapField struct {
	ID   int64
	Tags map[string]string
}

func TestCheckListsEveryDeclarationThatDoesNotFitWithTheLineThatDeclaredIt(t *testing.T) {
	db := open(t)
	if _, err := db.ExecContext(ctx, `CREATE TABLE stamped (id INTEGER PRIMARY KEY, n INTEGER, at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')), raw TEXT) STRICT`); err != nil {
		t.Fatal(err)
	}
	ds := []declared{
		findUser,
		NewQuery[User](`SELECT id, emial, name, age, created_at, updated_at FROM users`),
		NewQuery[User](`SELECT id, email, name, age, created_at, updated_at FROM usres`),
		NewQuery[User](`SELEC id FROM users`),
		NewQuery[User](`SELECT "id", "emial" FROM users`),
		NewQuery[wrongTypes](`SELECT id, email FROM users`),
		NewQuery[intIntoText](`SELECT id, name FROM users`),
		NewQuery[userNoAge](`SELECT id, email, age FROM users`),
		NewQuery[mapField](`SELECT id, name AS tags FROM users`),
		NewStatement(`SELECT id FROM users`),
		NewQuery[User](`DELETE FROM users`),
		NewTable[missingColumn]("users"),
		NewTable[defaultWithout]("accounts"),
		NewTable[lacksNotNull]("users"),
		NewTable[updatedWithoutTrigger]("stamped"),
		ordersOf,
	}
	var err error
	withOnly(t, ds, func() { err = checkDecls(ctx, db) })
	mustContain(t, err,
		"sqlite: 14 of 16 declarations do not fit the database",
		"no such column: emial",
		"no such table: usres",
		`near "SELEC": syntax error`,
		`the column "email" is TEXT and cannot be read into wrongTypes.Email (int64)`,
		`the column "id" is INTEGER and cannot be read into intIntoText.ID (string)`,
		`answers the column "age", which sqlite.userNoAge has no field for`,
		`the column "tags" cannot be read into mapField.Tags (map[string]string)`,
		`answers rows (id): a statement that answers rows is declared with sqlite.NewQuery[T]`,
		"answers no rows: declare it with sqlite.NewStatement",
		`table users has no column named nickname`,
		`defaultWithout.Balance is tagged default, and the column "balance" of accounts has no default`,
		`the column "name" of users is NOT NULL with no default, and sqlite.lacksNotNull has no field for it`,
		`updatedWithoutTrigger.Raw is tagged updated, and the column "raw" of stamped has no default`,
		`updatedWithoutTrigger.At is tagged updated, and stamped has no UPDATE trigger that sets the column "at"`,
		`CREATE TRIGGER stamped_at AFTER UPDATE ON stamped FOR EACH ROW WHEN NEW.at IS OLD.at BEGIN UPDATE stamped SET at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now') WHERE id = NEW.id; END;`,
	)
	for _, line := range strings.Split(err.Error(), "\n")[1:] {
		if !strings.HasPrefix(strings.TrimSpace(line), "check_test.go:") && !strings.HasPrefix(strings.TrimSpace(line), "main_test.go:") {
			t.Errorf("a line does not start with where it was declared: %q", line)
		}
	}
}

func TestCheckPassesWhenEveryDeclarationOfTheTestsFitsAndThroughATransactionToo(t *testing.T) {
	db := open(t)
	var err error
	withOnly(t, theTestDeclarations(), func() { err = checkDecls(ctx, db) })
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `CREATE TABLE tags (id INTEGER PRIMARY KEY, label TEXT NOT NULL) STRICT`); err != nil {
		t.Fatal(err)
	}
	type Tag struct {
		ID    int64
		Label string
	}
	withOnly(t, append(theTestDeclarations(), NewTable[Tag]("tags")), func() { err = checkDecls(ctx, tx) })
	if err != nil {
		t.Fatalf("Check through a transaction does not see its own table: %v", err)
	}
}

func TestCheckReportsATableThatIsNotStrictWithTheMigrationThatMakesItSo(t *testing.T) {
	db := open(t)
	if _, err := db.ExecContext(ctx, `CREATE TABLE loose (id INTEGER PRIMARY KEY, n INTEGER)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO loose (n) VALUES ('abc')`); err != nil {
		t.Fatalf("SQLite refused text in a loose INTEGER column, which the rule rests on: %v", err)
	}
	var err error
	withOnly(t, theTestDeclarations(), func() { err = checkDecls(ctx, db) })
	mustContain(t, err, "sqlite: 1 table is not STRICT:", `the table "loose" is not STRICT`, "CREATE TABLE loose_new (...) STRICT")
	if strings.Contains(err.Error(), "bites_migrations") || strings.Contains(err.Error(), "declarations do not fit") {
		t.Fatalf("Check reported more than the loose table: %v", err)
	}
}

func TestCheckRefusesADBItCannotDescribeAStatementThrough(t *testing.T) {
	t.Parallel()
	db := open(t)
	mustContain(t, checkDecls(ctx, struct{ DB }{db}), "is not a DB of sqlite.Open")
	mustContain(t, checkDecls(ctx, nil), "the DB is nil")
	if err := checkDB(Observe(db, func(context.Context, Event) {}), "x"); err != nil {
		t.Fatalf("an observed pool: %v", err)
	}
}

type nullableEvent struct {
	ID int64
	At time.Time
}

func TestCheckRefusesAFeedOrderedByAColumnThatMayBeNull(t *testing.T) {
	db := open(t)
	if _, err := db.ExecContext(ctx, `CREATE TABLE nullable_events (id INTEGER PRIMARY KEY, at TEXT) STRICT;
CREATE TABLE keyed_events (id TEXT, at TEXT NOT NULL, PRIMARY KEY (at, id)) STRICT`); err != nil {
		t.Fatal(err)
	}
	var err error
	withOnly(t, nil, func() {
		NewFeed[nullableEvent](`SELECT id, at FROM nullable_events`, Desc("at", "id"))
		err = checkDecls(ctx, db)
	})
	mustContain(t, err, `the order's column "at" is nullable_events.at, which may be NULL`, "rebuild the table", "at IS NOT NULL")
	withOnly(t, nil, func() {
		NewFeed[nullableEvent](`SELECT id, at FROM nullable_events WHERE at IS NOT NULL`, Desc("at", "id"))
		NewFeed[nullableEvent](`SELECT id, at FROM nullable_events WHERE "at"  is not null`, Asc("at", "id"))
		NewFeed[nullableEvent](`SELECT id, at FROM nullable_events`, Asc("id"))
		NewFeed[Note](`SELECT id, body, day, ref FROM notes`, Asc("id"))
		NewFeed[nullableEvent](`SELECT 1 AS id, at FROM keyed_events`, Asc("at", "id"))
		err = checkDecls(ctx, db)
	})
	if err != nil {
		t.Fatalf("a NOT NULL order, a primary key and a SQL that keeps the NULLs out are accepted: %v", err)
	}
}
