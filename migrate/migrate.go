// Package migrate holds what a schema migration is in bites, apart from any database driver
// (ADR 0098): a Set of numbered Migrations that a module or an application gives, read from SQL
// files with FS, and the table a runner records them in. The runner is a module, since it needs a
// driver: modules/pgmigrate runs Sets on Postgres. The modules that keep tables (pgjobs,
// pgsession, pgratelimit) give their Set from a Migrations method and refuse to start on tables
// behind it, with the error of Set.Behind.
//
// A migration only goes forward: there is no down migration, and a migration that was applied
// never changes (a runner compares its checksum and refuses).
package migrate

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Table is the table a runner records each applied migration in, one row per Set and version:
// set_name (the Set's Name), version, checksum (Migration.Checksum) and applied_at. A module reads
// the highest version of its Set from it to tell whether its tables are behind its code.
const Table = "bites_migrations"

// Migration is one step of a Set's schema: Version is its place in the Set, counting from 1, and
// SQL is what moves the tables from the version before to it, one or more statements a runner
// applies in one transaction together with its record.
type Migration struct {
	Version int
	SQL     string
}

// Checksum is the hex SHA-256 of m.SQL, which a runner records with the version and compares on
// every run, so a migration changed after it was applied is refused rather than skipped.
func (m Migration) Checksum() string {
	h := sha256.Sum256([]byte(m.SQL))
	return hex.EncodeToString(h[:])
}

// Set is the migrations of one owner of tables: Name says whose they are ("app", or a module's
// such as "pgjobs/bites_jobs") and is the key of their versions in Table; Migrations are in
// order, versions 1, 2, 3 and on with none missing. Its zero value has no name and is refused by
// Check.
type Set struct {
	Name       string
	Migrations []Migration
}

// Version is the version the Set brings its tables to: its last migration's, or zero for none.
func (s Set) Version() int { return len(s.Migrations) }

var nameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_./-]{0,99}$`)

// Check returns what is wrong with s, or nil: a Name that is not 1 to 100 letters, digits and
// _ . / - (starting with a letter or a digit), a version out of order or missing, and
// a migration with no SQL. A runner checks every Set before it touches the database.
func (s Set) Check() error {
	if !nameRe.MatchString(s.Name) {
		return fmt.Errorf("migrate: the set name %q is not 1 to 100 letters, digits and _ . / - starting with a letter or a digit; name it as \"app\" or \"pgjobs/bites_jobs\"", s.Name)
	}
	for i, m := range s.Migrations {
		if m.Version != i+1 {
			return fmt.Errorf("migrate: set %q: migration %d of the list has version %d, want %d: the versions are 1, 2, 3 and on, in order, with none missing", s.Name, i+1, m.Version, i+1)
		}
		if strings.TrimSpace(m.SQL) == "" {
			return fmt.Errorf("migrate: set %q: migration %d has no SQL", s.Name, m.Version)
		}
	}
	return nil
}

// Behind is the error a module returns when its tables are at version at and its code needs
// s.Version(): what to run, and the versions missing. It returns nil when at is s.Version() or
// higher (an instance of older code during a rolling deploy reads a higher version, and goes on).
func (s Set) Behind(at int) error {
	if at >= s.Version() {
		return nil
	}
	return fmt.Errorf("the tables of set %q are at version %d and this code needs version %d: run pgmigrate.Run with this set before the app starts, which applies versions %d to %d", s.Name, at, s.Version(), at+1, s.Version())
}

var fileRe = regexp.MustCompile(`^(\d+)_[a-z0-9_]+\.sql$`)

// FS reads a Set from the .sql files at the top of fsys (usually an embed.FS of a folder of
// migrations): each file is one migration, named "<version>_<words>.sql", such as
// "0001_create_users.sql", with the version in decimal and the words in lowercase letters, digits
// and underscores. Other files, folders included, are not read.
//
// It panics, naming the file, for a .sql file whose name does not follow that form, two files of
// one version, a version missing, an empty file and a name Check refuses: these are mistakes of
// the program, refused when it starts as a Registration mistake is (ADR 0007).
func FS(name string, fsys fs.FS) Set {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		panic(fmt.Sprintf("migrate.FS(%q): reading the folder: %v", name, err))
	}
	byVersion := map[int]string{}
	var versions []int
	s := Set{Name: name}
	for _, e := range entries {
		if e.IsDir() || path.Ext(e.Name()) != ".sql" {
			continue
		}
		m := fileRe.FindStringSubmatch(e.Name())
		if m == nil {
			panic(fmt.Sprintf("migrate.FS(%q): the file %s is not named <version>_<words>.sql, such as 0001_create_users.sql, with the words in lowercase letters, digits and underscores", name, e.Name()))
		}
		v, err := strconv.Atoi(m[1])
		if err != nil || v < 1 {
			panic(fmt.Sprintf("migrate.FS(%q): the file %s has version %s; versions count from 1", name, e.Name(), m[1]))
		}
		if prev, ok := byVersion[v]; ok {
			panic(fmt.Sprintf("migrate.FS(%q): the files %s and %s are both version %d; give each migration a version of its own", name, prev, e.Name(), v))
		}
		byVersion[v] = e.Name()
		versions = append(versions, v)
	}
	sort.Ints(versions)
	for i, v := range versions {
		if v != i+1 {
			panic(fmt.Sprintf("migrate.FS(%q): version %d is missing (the file after it is %s); the versions are 1, 2, 3 and on with none missing", name, i+1, byVersion[v]))
		}
		b, err := fs.ReadFile(fsys, byVersion[v])
		if err != nil {
			panic(fmt.Sprintf("migrate.FS(%q): reading %s: %v", name, byVersion[v], err))
		}
		if strings.TrimSpace(string(b)) == "" {
			panic(fmt.Sprintf("migrate.FS(%q): the file %s is empty", name, byVersion[v]))
		}
		s.Migrations = append(s.Migrations, Migration{Version: v, SQL: string(b)})
	}
	if err := s.Check(); err != nil {
		panic("migrate.FS: " + strings.TrimPrefix(err.Error(), "migrate: "))
	}
	return s
}
