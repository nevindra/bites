package migrate_test

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/nevindra/bites/migrate"
)

func file(s string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(s)} }

func mustPanic(t *testing.T, want string, f func()) {
	t.Helper()
	defer func() {
		t.Helper()
		r := recover()
		if r == nil {
			t.Fatalf("no panic; want one saying %q", want)
		}
		if msg, _ := r.(string); !strings.Contains(msg, want) {
			t.Fatalf("the panic %q does not say %q", r, want)
		}
	}()
	f()
}

func TestFSReadsTheNumberedSQLFilesInOrderAndNothingElse(t *testing.T) {
	s := migrate.FS("app", fstest.MapFS{
		"migrations/0002_add_email.sql":    file("ALTER TABLE users ADD COLUMN email text;"),
		"migrations/0001_create_users.sql": file("CREATE TABLE users (id bigint PRIMARY KEY);"),
		"migrations/README.md":             file("not a migration"),
		"migrations/seed/0001_x.sql":       file("in a folder, not read"),
		"other/0009_elsewhere.sql":         file("another folder, not read"),
	}, "migrations")
	if s.Name != "app" || s.Version() != 2 || s.Migrations[0].Version != 1 || !strings.Contains(s.Migrations[0].SQL, "CREATE TABLE users") || !strings.Contains(s.Migrations[1].SQL, "ADD COLUMN email") {
		t.Fatalf("FS read %+v", s)
	}
}

func TestFSRefusesAFolderOfMigrationsThatCannotWorkNamingTheFile(t *testing.T) {
	for want, fsys := range map[string]fstest.MapFS{
		"0001_Create.sql is not named":          {"m/0001_Create.sql": file("x")},
		"both version 1":                        {"m/1_a.sql": file("x"), "m/0001_b.sql": file("y")},
		"version 2 is missing":                  {"m/0001_a.sql": file("x"), "m/0003_c.sql": file("z")},
		"the file 0001_a.sql is empty":          {"m/0001_a.sql": file(" \n")},
		"versions count from 1":                 {"m/0000_a.sql": file("x")},
		"create.sql is not named <version>_<wo": {"m/create.sql": file("x")},
	} {
		mustPanic(t, want, func() { migrate.FS("app", fsys, "m") })
	}
	mustPanic(t, `the set name "-app" is not`, func() { migrate.FS("-app", fstest.MapFS{"m/0001_a.sql": file("x")}, "m") })
}

func TestFSRefusesAMissingOrEmptyFolderNamingTheLineOfTheCall(t *testing.T) {
	mustPanic(t, `migrate.FS("app") at migrate/migrate_test.go:`, func() { migrate.FS("app", fstest.MapFS{"m/0001_a.sql": file("x")}, "migrations") })
	mustPanic(t, `reading the folder "migrations"`, func() { migrate.FS("app", fstest.MapFS{"m/0001_a.sql": file("x")}, "migrations") })
	mustPanic(t, `the folder "m" holds no .sql file`, func() { migrate.FS("app", fstest.MapFS{"m/README.md": file("x")}, "m") })
}

func TestFSReadsTheTopOfAFileSystemWhenTheFolderIsADot(t *testing.T) {
	s := migrate.FS("app", fstest.MapFS{"0001_a.sql": file("CREATE TABLE a ()")}, ".")
	if s.Version() != 1 {
		t.Fatalf("FS read %+v", s)
	}
}

func TestCheckRefusesASetWithoutANameOrWithVersionsOutOfOrder(t *testing.T) {
	ok := migrate.Set{Name: "pgjobs/bites_jobs", Migrations: []migrate.Migration{{1, "a"}, {2, "b"}}}
	if err := ok.Check(); err != nil {
		t.Fatal(err)
	}
	for want, s := range map[string]migrate.Set{
		"the set name \"\"":          {},
		"has version 3, want 2":      {Name: "x", Migrations: []migrate.Migration{{1, "a"}, {3, "c"}}},
		"migration 1 has no SQL":     {Name: "x", Migrations: []migrate.Migration{{1, "  "}}},
		"the set name \"has space\"": {Name: "has space"},
	} {
		if err := s.Check(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Check of %+v returned %v; want it to say %q", s, err, want)
		}
	}
}

func TestBehindNamesWhereTheSetIsAppliedAndTheMissingVersionsAndIsNilWhenTheTablesAreCurrentOrAhead(t *testing.T) {
	s := migrate.Set{Name: "app", Migrations: []migrate.Migration{{1, "a"}, {2, "b"}, {3, "c"}}}
	err := s.Behind(1)
	if err == nil {
		t.Fatal("Behind(1) of a set at version 3 returned nil")
	}
	for _, want := range []string{`set "app"`, "at version 1", "needs version 3", "app.Manage", "pg.Pool", "versions 2 to 3"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%q does not say %q", err, want)
		}
	}
	if s.Behind(3) != nil || s.Behind(4) != nil {
		t.Error("Behind returned an error for tables at or ahead of the code")
	}
}

func TestAChecksumChangesWithTheSQLAndOnlyWithIt(t *testing.T) {
	a, b := migrate.Migration{1, "CREATE TABLE t ()"}, migrate.Migration{2, "CREATE TABLE t ()"}
	if a.Checksum() != b.Checksum() || len(a.Checksum()) != 64 {
		t.Fatalf("checksums %s %s", a.Checksum(), b.Checksum())
	}
	if (migrate.Migration{1, "CREATE TABLE u ()"}).Checksum() == a.Checksum() {
		t.Fatal("two texts gave one checksum")
	}
}

func TestAChangeOfLineEndingsAloneIsNotAChangeOfTheMigration(t *testing.T) {
	lf, crlf := migrate.Migration{1, "CREATE TABLE t (\n  id int\n);\n"}, migrate.Migration{1, "CREATE TABLE t (\r\n  id int\r\n);\r\n"}
	if lf.Checksum() != crlf.Checksum() {
		t.Fatalf("checksums differ for one text in two line endings: %s %s", lf.Checksum(), crlf.Checksum())
	}
	if (migrate.Migration{1, "CREATE TABLE t (id int);"}).Checksum() == (migrate.Migration{1, "CREATE TABLE t (id  int);"}).Checksum() {
		t.Fatal("a changed space gave one checksum")
	}
}

func TestAChecksumRecordedOverTheRawBytesStillMatches(t *testing.T) {
	m := migrate.Migration{1, "CREATE TABLE t (\r\n  id int\r\n);\r\n"}
	raw := sha256.Sum256([]byte(m.SQL))
	if !m.Matches(hex.EncodeToString(raw[:])) || !m.Matches(m.Checksum()) {
		t.Fatal("Matches refused the checksum of the raw bytes or the normalised one")
	}
	if m.Matches(migrate.Migration{1, "SELECT 1"}.Checksum()) {
		t.Fatal("Matches accepted the checksum of another text")
	}
}

func TestTheMessageOfABehindSetNamesBothDatabasePoolsAndNotOnlyPostgres(t *testing.T) {
	s := migrate.Set{Name: "x", Migrations: []migrate.Migration{{1, "SELECT 1"}, {2, "SELECT 2"}}}
	err := s.Behind(0)
	if err == nil {
		t.Fatal("Behind(0) returned nil")
	}
	for _, want := range []string{"app.Manage beside the database pool", "pg.Pool", "sqlite.Pool", "versions 1 to 2"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Behind = %q; want it to say %q", err, want)
		}
	}
}

func TestAStatementThatBeginsOrEndsATransactionIsRefusedNamingItsLine(t *testing.T) {
	for _, c := range []struct{ sql, want string }{
		{"BEGIN;\nCREATE TABLE a (id int);\nCOMMIT;", "line 1: the statement starts with BEGIN"},
		{"CREATE TABLE a (id int);\nCOMMIT;\nCREATE TABLE b (id int)", "line 2: the statement starts with COMMIT"},
		{"CREATE TABLE a (id int);\n  rollback", "line 2: the statement starts with ROLLBACK"},
		{"ROLLBACK TRANSACTION", "starts with ROLLBACK"},
		{"-- undo\n/* all of it */ Commit transaction;", "line 2: the statement starts with COMMIT"},
		{"SELECT 1; BEGIN IMMEDIATE", "starts with BEGIN"},
		{"START TRANSACTION; SELECT 1", "starts with START TRANSACTION"},
		{"SELECT 1; END TRANSACTION", "starts with END TRANSACTION"},
		{"SELECT 1; ABORT", "starts with ABORT"},
		{"SELECT 'a;b', \"c;d\", `e;f`, [g;h]; COMMIT", "starts with COMMIT"},
		{"SELECT E'it\\'s'; COMMIT", "starts with COMMIT"},
		{"SELECT $$;$$; COMMIT", "starts with COMMIT"},
		{"/* a /* b */ SELECT 1; COMMIT", "starts with COMMIT"}, // not nested, as SQLite reads it
		{"SELECT ARRAY['a]']; COMMIT", "starts with COMMIT"},
	} {
		err := migrate.Migration{Version: 3, SQL: c.sql}.Check()
		if err == nil || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "version 3") || !strings.Contains(err.Error(), "remove the statement") {
			t.Errorf("Check(%q) = %v; want %q", c.sql, err, c.want)
		}
	}
}

func TestAWordInACommentAStringABodyOrATriggerIsNotATransactionStatement(t *testing.T) {
	for _, sql := range []string{
		"",
		"-- COMMIT;\nCREATE TABLE a (id int) -- ; BEGIN",
		"/* ;COMMIT; */ /* a /* b */ ;ROLLBACK; */ SELECT 1",
		"INSERT INTO a VALUES ('; COMMIT;', 'it''s; ROLLBACK')",
		"CREATE TABLE \"x;\" (\"begin\" int, [commit;] int, `rollback;` int)",
		"CREATE TRIGGER t AFTER INSERT ON a BEGIN\n  UPDATE a SET n = CASE WHEN 1 THEN 2 END;\n  SELECT RAISE(ROLLBACK, 'no');\nEND;",
		"CREATE TRIGGER t AFTER INSERT ON a FOR EACH ROW BEGIN DELETE FROM b; END",
		"CREATE FUNCTION f() RETURNS trigger LANGUAGE plpgsql AS $body$\nBEGIN\n  COMMIT;\n  RETURN NEW;\nEND;\n$body$;",
		"DO $$ BEGIN END $$; SELECT $1",
		"SAVEPOINT s; ROLLBACK TO s; ROLLBACK TO SAVEPOINT s; ROLLBACK TRANSACTION TO SAVEPOINT s; RELEASE s",
		"INSERT INTO a (b) VALUES (1) ON CONFLICT ROLLBACK",
		"SELECT E'a\\';COMMIT'",
		"SELECT 'unterminated; COMMIT",
	} {
		if err := (migrate.Migration{Version: 1, SQL: sql}).Check(); err != nil {
			t.Errorf("Check(%q) = %v", sql, err)
		}
	}
}

// A file written for goose or dbmate holds its down part below its up part, and bites reads neither
// marker, so the whole file would run: the version would be recorded and its table dropped.
func TestAVersionWithAGooseOrDbmateDirectiveIsRefusedNamingItsLine(t *testing.T) {
	for _, c := range []struct{ sql, want string }{
		{"-- +goose Up\nCREATE TABLE a (id int);\n-- +goose Down\nDROP TABLE a;", `line 1: "-- +goose Up" is a directive of goose`},
		{"CREATE TABLE a (id int);\n  --+goose Down\nDROP TABLE a;", `line 2: "--+goose Down" is a directive of goose`},
		{"-- +goose NO TRANSACTION\r\nCREATE TABLE a (id int)", `"-- +goose NO TRANSACTION" is a directive of goose`},
		{"-- +goose StatementBegin\nSELECT 1", `directive of goose`},
		{"-- migrate:up\nCREATE TABLE a (id int);\n\n-- migrate:down\nDROP TABLE a;", `line 1: "-- migrate:up" is a directive of dbmate`},
		{"SELECT 1;\n-- migrate:down transaction:false\nDROP TABLE a;", `line 2: "-- migrate:down transaction:false" is a directive of dbmate`},
		{"/* header */\n-- migrate:up", `line 2: "-- migrate:up" is a directive of dbmate`},
	} {
		err := migrate.Migration{Version: 3, SQL: c.sql}.Check()
		if err == nil || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "version 3") || !strings.Contains(err.Error(), "remove the") {
			t.Errorf("Check(%q) = %v; want %q", c.sql, err, c.want)
		}
	}
}

func TestACommentThatOnlySpeaksOfGooseOrDbmateRuns(t *testing.T) {
	for _, sql := range []string{
		"-- moved from +goose files\nSELECT 1",
		"SELECT 1 -- +goose Down is what this was\n",
		"-- migrate:upgrade notes are in the wiki\nSELECT 1",
		"-- we no longer migrate:down\nSELECT 1",
		"SELECT '\n-- +goose Down\n'",
		"CREATE FUNCTION f() RETURNS int LANGUAGE sql AS $$\n-- migrate:down\nSELECT 1 $$",
		"/*\n-- +goose Down\n*/\nSELECT 1",
	} {
		if err := (migrate.Migration{Version: 1, SQL: sql}).Check(); err != nil {
			t.Errorf("Check(%q) = %v", sql, err)
		}
	}
}
