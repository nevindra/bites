package sqlite

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/migrate"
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
	mustContain(t, err, "sqlite: 1 table is not STRICT:", `the table "loose" is not STRICT`, `CREATE TABLE "loose_new" (...) STRICT`)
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

func TestCheckOrderColumnRejectsOuterJoinAndFalseNotNullMatches(t *testing.T) {
	db := open(t)
	if _, err := db.ExecContext(ctx, `
CREATE TABLE oj_parent (id INTEGER PRIMARY KEY) STRICT;
CREATE TABLE oj_child (id INTEGER PRIMARY KEY, parent_id INTEGER NOT NULL, at TEXT NOT NULL) STRICT;
CREATE TABLE oj_null (id INTEGER PRIMARY KEY, at TEXT, flag INTEGER NOT NULL) STRICT`); err != nil {
		t.Fatal(err)
	}
	var err error
	withOnly(t, nil, func() {
		NewFeed[nullableEvent](`SELECT p.id, c.at FROM oj_parent p LEFT JOIN oj_child c ON c.parent_id = p.id`, Asc("at", "id"))
		err = checkDecls(ctx, db)
	})
	mustContain(t, err, `the order's column "at"`, "outer join", "at IS NOT NULL")

	withOnly(t, nil, func() {
		NewFeed[nullableEvent](`SELECT p.id, c.at FROM oj_parent p LEFT JOIN oj_child c ON c.parent_id = p.id WHERE c.at IS NOT NULL AND p.id IS NOT NULL`, Asc("at", "id"))
		err = checkDecls(ctx, db)
	})
	if err != nil {
		t.Fatalf("outer WHERE IS NOT NULL should pass: %v", err)
	}

	for _, sql := range []string{
		`SELECT id, at FROM oj_null -- at IS NOT NULL`,
		`SELECT id, at FROM oj_null WHERE 'at IS NOT NULL' <> ''`,
		`SELECT id, at FROM oj_null WHERE at IS NOT NULL OR flag = 1`,
		`SELECT p.id, c.at FROM oj_parent p LEFT JOIN oj_child c ON c.parent_id = p.id AND c.at IS NOT NULL`,
	} {
		withOnly(t, nil, func() {
			NewFeed[nullableEvent](sql, Asc("at", "id"))
			err = checkDecls(ctx, db)
		})
		if err == nil {
			t.Errorf("Check accepted unsafe order column for %q", sql)
		}
	}

	withOnly(t, nil, func() {
		NewFeed[nullableEvent](`SELECT id, at FROM oj_null WHERE at IS NOT NULL AND (flag = 1 OR id > 0)`, Asc("at", "id"))
		err = checkDecls(ctx, db)
	})
	if err != nil {
		t.Fatalf("top-level IS NOT NULL AND (a OR b) should pass: %v", err)
	}
}

func TestSetsOnUpdateAcceptsWhitespaceOptionalBeginAndVerbOfSkipsComments(t *testing.T) {
	t.Parallel()
	trig := `CREATE TRIGGER t_upd AFTER UPDATE ON t FOR EACH ROW WHEN (NEW.updated_at IS OLD.updated_at)BEGIN UPDATE t SET updated_at = 'x' WHERE id = NEW.id; END`
	if !setsOnUpdate(trig, "updated_at") {
		t.Fatalf("setsOnUpdate rejected valid trigger with )BEGIN: %s", trig)
	}
	for sql, want := range map[string]string{
		"SELECT 1":                             "SELECT",
		"-- note\nselect 1":                    "SELECT",
		"/* tag */ /* second */ INSERT INTO t": "INSERT",
		"/* unclosed":                          "",
	} {
		if got := verbOf(sql); got != want {
			t.Errorf("verbOf(%q) = %q; want %q", sql, got, want)
		}
	}
}

func TestSQLiteMigrateValidatesAllSetChecksumsBeforeApplyingSet1(t *testing.T) {
	t.Parallel()
	db := open(t)
	s1 := migrate.Set{Name: "s1", Migrations: []migrate.Migration{
		{Version: 1, SQL: `CREATE TABLE mig_s1a (id INTEGER PRIMARY KEY) STRICT`},
	}}
	s2 := migrate.Set{Name: "s2", Migrations: []migrate.Migration{
		{Version: 1, SQL: `CREATE TABLE mig_s2a (id INTEGER PRIMARY KEY) STRICT`},
	}}
	if err := db.Migrate(ctx, s1, s2); err != nil {
		t.Fatal(err)
	}
	s1Next := migrate.Set{Name: "s1", Migrations: []migrate.Migration{
		s1.Migrations[0],
		{Version: 2, SQL: `CREATE TABLE mig_s1b (id INTEGER PRIMARY KEY) STRICT`},
	}}
	s2Tampered := migrate.Set{Name: "s2", Migrations: []migrate.Migration{
		{Version: 1, SQL: `CREATE TABLE mig_s2a (id INTEGER PRIMARY KEY, x TEXT) STRICT`},
	}}
	err := db.Migrate(ctx, s1Next, s2Tampered)
	mustContain(t, err, "was changed after it was applied")

	var n int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM bites_migrations WHERE set_name = 's1'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("s1 has %d applied versions; version 2 must not be applied when s2 checksum is invalid", n)
	}
}

type stampedEvent struct {
	ID        int64     `db:",default"`
	CreatedAt time.Time `db:",default"`
}

type maybeStamped struct {
	ID        int64 `db:",default"`
	CreatedAt bites.Opt[time.Time]
}

// stampedDB is a database with one table, stamped, whose created_at has the default given.
func stampedDB(t *testing.T, def string) *Pool {
	t.Helper()
	db := open(t)
	if def != "" {
		def = " DEFAULT " + def
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE stamped (id INTEGER PRIMARY KEY, created_at TEXT`+def+`) STRICT`); err != nil {
		t.Fatal(err)
	}
	return db
}

// The refusal of a time column whose default is not in the stored form (the refusal table of ADR
// 0007 for Pool.Check). Not parallel: it narrows the registry of declarations.
func TestCheckRefusesATimeColumnDefaultedInAFormThatDoesNotSortAsTime(t *testing.T) {
	for _, def := range []string{
		"CURRENT_TIMESTAMP",
		"CURRENT_DATE",
		"CURRENT_TIME",
		"(datetime('now'))",
		"(date('now'))",
		"(strftime('%Y-%m-%d %H:%M:%f', 'now'))",
		"(strftime('%Y-%m-%dT%H:%M:%SZ', 'now'))",
		"(unixepoch())",
		"'2026-01-01 00:00:00'",
	} {
		db := stampedDB(t, def)
		var err error
		withOnly(t, nil, func() {
			NewTable[stampedEvent]("stamped")
			err = checkDecls(ctx, db)
		})
		mustContain(t, err, "check_test.go:", `the column "created_at" of stamped`, "stampedEvent.CreatedAt (time.Time)", "DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))")
		if err != nil && strings.Count(err.Error(), `the column "created_at" of stamped`) != 1 {
			t.Errorf("%s: the table's statements report the default more than once: %v", def, err)
		}
		withOnly(t, nil, func() {
			NewFeed[maybeStamped](`SELECT id, created_at FROM stamped`, Desc("id"))
			err = checkDecls(ctx, db)
		})
		mustContain(t, err, `the column "created_at" of stamped`, "maybeStamped.CreatedAt (bites.Opt[time.Time])")
	}
}

// Not parallel: it narrows the registry of declarations.
func TestCheckAcceptsATimeColumnWhoseDefaultIsInTheStoredForm(t *testing.T) {
	for _, def := range []string{
		"",
		"NULL",
		"(strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))",
		"(strftime('%Y-%m-%dT%H:%M:%fZ', 'now', '+30 days'))",
		"'9999-12-31T23:59:59.999Z'",
	} {
		db := stampedDB(t, def)
		var err error
		withOnly(t, nil, func() {
			NewFeed[maybeStamped](`SELECT id, created_at FROM stamped`, Desc("id"))
			err = checkDecls(ctx, db)
		})
		if err != nil {
			t.Errorf("DEFAULT %s: %v", def, err)
		}
	}
}

type cased struct {
	ID        int64     `db:",default"`
	UpdatedAt time.Time `db:",updated"`
}

// Not parallel: it narrows the registry of declarations.
func TestCheckFindsATableWhateverTheCaseOfItsName(t *testing.T) {
	db := open(t)
	if _, err := db.ExecContext(ctx, `CREATE TABLE "Cased2" (id INTEGER PRIMARY KEY, updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))) STRICT;
CREATE TRIGGER cased_updated AFTER UPDATE ON "Cased2" FOR EACH ROW WHEN NEW.updated_at IS OLD.updated_at BEGIN UPDATE "Cased2" SET updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now') WHERE id = NEW.id; END`); err != nil {
		t.Fatal(err)
	}
	var err error
	withOnly(t, nil, func() {
		NewTable[cased]("cased2")
		err = checkDecls(ctx, db)
	})
	if err != nil {
		t.Fatal(err)
	}
}
