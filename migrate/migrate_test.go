package migrate_test

import (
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
		"0002_add_email.sql":    file("ALTER TABLE users ADD COLUMN email text;"),
		"0001_create_users.sql": file("CREATE TABLE users (id bigint PRIMARY KEY);"),
		"README.md":             file("not a migration"),
		"seed/0001_x.sql":       file("in a folder, not read"),
	})
	if s.Name != "app" || s.Version() != 2 || s.Migrations[0].Version != 1 || !strings.Contains(s.Migrations[0].SQL, "CREATE TABLE users") || !strings.Contains(s.Migrations[1].SQL, "ADD COLUMN email") {
		t.Fatalf("FS read %+v", s)
	}
}

func TestFSRefusesAFolderOfMigrationsThatCannotWorkNamingTheFile(t *testing.T) {
	for want, fsys := range map[string]fstest.MapFS{
		"0001_Create.sql is not named":          {"0001_Create.sql": file("x")},
		"both version 1":                        {"1_a.sql": file("x"), "0001_b.sql": file("y")},
		"version 2 is missing":                  {"0001_a.sql": file("x"), "0003_c.sql": file("z")},
		"the file 0001_a.sql is empty":          {"0001_a.sql": file(" \n")},
		"versions count from 1":                 {"0000_a.sql": file("x")},
		"create.sql is not named <version>_<wo": {"create.sql": file("x")},
	} {
		mustPanic(t, want, func() { migrate.FS("app", fsys) })
	}
	mustPanic(t, `the set name "-app" is not`, func() { migrate.FS("-app", fstest.MapFS{"0001_a.sql": file("x")}) })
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

func TestBehindNamesTheRunnerAndTheMissingVersionsAndIsNilWhenTheTablesAreCurrentOrAhead(t *testing.T) {
	s := migrate.Set{Name: "app", Migrations: []migrate.Migration{{1, "a"}, {2, "b"}, {3, "c"}}}
	err := s.Behind(1)
	if err == nil {
		t.Fatal("Behind(1) of a set at version 3 returned nil")
	}
	for _, want := range []string{`set "app"`, "at version 1", "needs version 3", "pgmigrate.Run", "versions 2 to 3"} {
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
