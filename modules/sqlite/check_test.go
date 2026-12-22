package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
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
		NewFeed[nullableEvent](`SELECT id, at FROM nullable_events WHERE at IS NOT NULL`, Asc("id"))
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

// checked is what Check says of the declarations declare makes, and of no other.
func checked(t *testing.T, db DB, declare func()) error {
	t.Helper()
	var err error
	withOnly(t, nil, func() {
		declare()
		err = checkDecls(ctx, db)
	})
	return err
}

// nullDB is a database with tables whose columns allow NULL.
func nullDB(t *testing.T) *Pool {
	t.Helper()
	db := open(t)
	if _, err := db.ExecContext(ctx, `
CREATE TABLE people (
	id     INTEGER PRIMARY KEY,
	bio    TEXT,
	email  TEXT,
	author INTEGER,
	used   TEXT,
	meta   TEXT,
	photo  BLOB,
	name   TEXT NOT NULL DEFAULT '',
	shout  TEXT GENERATED ALWAYS AS (upper(name)) STORED
) STRICT;
CREATE TABLE badges (id INTEGER PRIMARY KEY, owner INTEGER NOT NULL, label TEXT) STRICT;
CREATE VIEW people_view AS SELECT id, bio FROM people WHERE bio IS NOT NULL;
CREATE VIRTUAL TABLE docs USING fts5(body)`); err != nil {
		t.Fatal(err)
	}
	return db
}

type plainBio struct {
	ID  int64
	Bio string
}

type plainEmail struct {
	ID    int64
	Email string
}

type plainAuthor struct {
	ID     int64
	Author int64
}

type plainPerson struct {
	ID   int64 `db:",key,default"`
	Bio  string
	Name string
}

// A nullable column read into a plain field works until the first row that holds NULL, which is a
// 500 in production. Check knows the column allows it.
func TestCheckRefusesANullableColumnReadIntoAFieldThatTakesNoNULL(t *testing.T) {
	db := nullDB(t)
	for name, c := range map[string]struct {
		declare func()
		want    []string
	}{
		"a query": {
			func() { NewQuery[plainBio](`SELECT id, bio FROM people WHERE id = $1`) },
			[]string{`the column "bio" is people.bio, which may be NULL`, "plainBio.Bio (string)", "bites.Opt[string]", "pointer", "coalesce(", "bio IS NOT NULL", "rebuild the table"},
		},
		"one column": {
			func() { NewQuery[string](`SELECT bio FROM people WHERE id = $1`) },
			[]string{`the column "bio" is people.bio, which may be NULL`, "a struct with one bites.Opt field", "coalesce("},
		},
		"a time": {
			func() {
				NewQuery[struct {
					ID   int64
					Used time.Time
				}](`SELECT id, used FROM people`)
			},
			[]string{`the column "used" is people.used, which may be NULL`, "bites.Opt[time.Time]"},
		},
		"names in another case and in brackets": {
			func() { NewQuery[plainBio](`SELECT [ID] AS id, "BIO" AS bio FROM PEOPLE`) },
			[]string{`the column "bio" is people.bio, which may be NULL`},
		},
		"an optional filter lets the NULLs through": {
			func() { NewQuery[plainEmail](`SELECT id, email FROM people WHERE ($1 IS NULL OR email = $1)`) },
			[]string{`the column "email" is people.email, which may be NULL`},
		},
		"a WHERE that keeps only the NULLs": {
			func() { NewQuery[plainBio](`SELECT id, bio FROM people WHERE bio IS NULL`) },
			[]string{`which may be NULL`},
		},
		"another table's column of that name": {
			func() {
				NewQuery[plainBio](`SELECT p.id, p.bio FROM people AS p JOIN badges b ON b.owner = p.id WHERE b.label IS NOT NULL`)
			},
			[]string{`which may be NULL`},
		},
		"the ON of a LEFT JOIN filters nothing of its left side": {
			func() {
				NewQuery[plainAuthor](`SELECT p.id, p.author FROM people p LEFT OUTER JOIN badges b ON b.owner = p.author`)
			},
			[]string{`the column "author" is people.author, which may be NULL`},
		},
		"an aggregate's FILTER filters no row": {
			func() {
				NewQuery[struct {
					ID  int64
					Bio string
					N   int64
				}](`SELECT id, bio, (SELECT count(*) FILTER (WHERE bio IS NOT NULL) FROM people) AS n FROM people`)
			},
			[]string{`which may be NULL`},
		},
		"an update that writes another column": {
			func() { NewQuery[plainBio](`UPDATE OR IGNORE people SET email = $2 WHERE id = $1 RETURNING id, bio`) },
			[]string{`which may be NULL`},
		},
		"a table, said once": {
			func() { NewTable[plainPerson]("people") },
			[]string{"1 of 1 declarations", `the column "bio" is people.bio, which may be NULL`, "plainPerson.Bio (string)"},
		},
	} {
		err := checked(t, db, c.declare)
		t.Run(name, func(t *testing.T) {
			mustContain(t, err, c.want...)
			if n := strings.Count(err.Error(), "which may be NULL"); n != 1 {
				t.Errorf("the mistake is said %d times: %v", n, err)
			}
		})
	}
}

func TestCheckAcceptsANullableColumnThatCannotOrMayNotReachAPlainFieldAsNULL(t *testing.T) {
	db := nullDB(t)
	err := checked(t, db, func() {
		NewQuery[struct {
			ID    int64
			Bio   bites.Opt[string]
			Email *string
			Meta  json.RawMessage
			Photo []byte
			Used  sql.NullString
		}](`SELECT id, bio, email, meta, photo, used FROM people`)
		NewQuery[plainBio](`SELECT id, bio FROM people WHERE bio IS NOT NULL`)
		NewQuery[plainBio](`SELECT id, bio FROM people WHERE bio NOT NULL`)
		NewQuery[plainBio](`SELECT id, bio FROM people WHERE bio NOTNULL`)
		NewQuery[plainBio](`SELECT id, bio FROM people WHERE bio = $1`)
		NewQuery[plainBio](`SELECT id, bio FROM people NOT INDEXED WHERE length(bio) > 0`)
		NewQuery[plainBio](`SELECT id, coalesce(bio, '') AS bio FROM people`)
		NewQuery[plainEmail](`SELECT p.id, p.email FROM people p JOIN badges b ON b.label = p.email`)
		NewQuery[plainAuthor](`SELECT p.id, p.author FROM people p JOIN badges b ON b.owner = p.author`)
		NewQuery[struct {
			ID    int64
			About string
		}](`SELECT id, bio AS about FROM people WHERE about IS NOT NULL`)
		NewQuery[plainBio](`SELECT id, bio FROM (SELECT id, bio FROM people WHERE bio IS NOT NULL)`)
		NewQuery[plainBio](`WITH w AS (SELECT id, bio FROM people WHERE bio > '') SELECT id, bio FROM w`)
		NewQuery[plainBio](`SELECT id, bio FROM people_view`)
		NewQuery[plainBio](`SELECT rowid AS id, body AS bio FROM docs`)
		NewQuery[plainBio](`SELECT id, shout AS bio FROM people`)
		NewQuery[string](`SELECT name FROM sqlite_schema WHERE type = 'table'`)
		NewQuery[plainBio](`SELECT id, upper(bio) AS bio FROM people`)
		NewQuery[plainBio](`UPDATE people SET bio = $2 WHERE id = $1 RETURNING id, bio`)
		NewQuery[plainBio](`INSERT INTO people (bio) VALUES ($1) RETURNING id, bio`)
		NewQuery[plainBio](`INSERT OR REPLACE INTO people (id, bio) VALUES ($1, $2) RETURNING id, bio`)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A Page's order field takes no Opt and no pointer, so the message does not advise one.
func TestCheckRefusesAPageOrderedByANullableColumnWithoutAdvisingAnOpt(t *testing.T) {
	db := nullDB(t)
	err := checked(t, db, func() { NewPage[plainBio](`SELECT id, bio FROM people`, Asc("bio", "id")) })
	mustContain(t, err, `the column "bio" is people.bio, which may be NULL`, "select coalesce(bio, ...) AS bio", "bio IS NOT NULL")
	if strings.Contains(err.Error(), "Opt") {
		t.Errorf("an Opt cannot be an order field: %v", err)
	}
}

func TestCheckReadsTheTableOfAnISNOTNULLAndNotOnlyItsColumnsName(t *testing.T) {
	db := nullDB(t)
	if _, err := db.ExecContext(ctx, `
CREATE TABLE calls (id INTEGER PRIMARY KEY, at TEXT) STRICT;
CREATE TABLE visits (id INTEGER PRIMARY KEY, call INTEGER NOT NULL, at TEXT) STRICT`); err != nil {
		t.Fatal(err)
	}
	err := checked(t, db, func() {
		NewFeed[nullableEvent](`SELECT c.id, v.at FROM calls c JOIN visits v ON v.call = c.id WHERE c.at IS NOT NULL`, Asc("at", "id"))
	})
	mustContain(t, err, `the order's column "at" is visits.at, which may be NULL`)
	err = checked(t, db, func() {
		NewFeed[nullableEvent](`SELECT c.id, v.at FROM calls c JOIN visits v ON v.call = c.id WHERE v.at IS NOT NULL`, Asc("at", "id"))
		NewFeed[nullableEvent](`SELECT c.id, v.at FROM calls c JOIN Visits AS V ON V.call = c.id WHERE "V".[at] IS NOT NULL`, Desc("at", "id"))
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A CHECK can tie one column's NULL to another's, which the statement's condition is then about.
func TestCheckSaysNothingOfAColumnACHECKTiesToOneTheSQLFilters(t *testing.T) {
	db := open(t)
	if _, err := db.ExecContext(ctx, `CREATE TABLE stops (id INTEGER PRIMARY KEY, at TEXT, "Bio" TEXT, CHECK ((at IS NULL) = ([bio] IS NULL)), CHECK (length(bio) > 0)) STRICT`); err != nil {
		t.Fatal(err)
	}
	if err := checked(t, db, func() { NewQuery[plainBio](`SELECT id, "Bio" AS bio FROM stops WHERE at IS NOT NULL`) }); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{`SELECT id, Bio AS bio FROM stops`, `SELECT id, Bio AS bio FROM stops WHERE at IS NULL`, `SELECT id, Bio AS bio FROM stops WHERE id > 0`} {
		err := checked(t, db, func() { NewQuery[plainBio](sql) })
		mustContain(t, err, `the column "bio" is stops.Bio, which may be NULL`)
	}
}
