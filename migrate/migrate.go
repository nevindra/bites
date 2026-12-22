// Package migrate holds what a schema migration is in bites, apart from any database driver
// (ADR 0098): a Set of numbered Migrations that a module or an application gives, read from SQL
// files with FS, and the table a runner records them in. A Set is a Component: give it to
// app.Manage and the app's Migrator, the pg.Pool, applies it at start, in the order given and
// before any Check. The runner is a module, since it needs a driver: modules/pg/migrate runs Sets
// on Postgres, and a tool that is not an app calls pg/migrate.Run itself. The modules that keep
// tables (pg/jobs, pg/session, pg/ratelimit) bring their Set from a Migrations method and refuse to
// start on tables behind it, with the error of Set.Behind.
//
// A migration only goes forward: there is no down migration, and a migration that was applied
// never changes (a runner compares its checksum and refuses; a change of line endings alone is not a change).
package migrate

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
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

// Checksum is the hex SHA-256 of m.SQL with every CRLF read as LF, which a runner records with the
// version and compares on every run, so a migration changed after it was applied is refused rather
// than skipped. A line-ending change alone (Git's autocrlf, an editor) is not a change.
func (m Migration) Checksum() string {
	return sum(strings.ReplaceAll(m.SQL, "\r\n", "\n"))
}

// Check returns what in m.SQL a runner must not run, or nil: a statement that begins or ends a
// transaction (BEGIN, COMMIT, ROLLBACK, ABORT, START TRANSACTION, END TRANSACTION), and a
// directive of goose (a line "-- +goose ...") or of dbmate ("-- migrate:up", "-- migrate:down").
// A version already runs in one transaction with its record, so a COMMIT in it keeps the half
// before it whatever happens next. bites reads no directive, so a file of those tools would run
// whole, its down part after its up part. ROLLBACK TO SAVEPOINT, and the words in a block comment,
// a quoted string or name, a dollar-quoted body and a trigger's BEGIN ... END, are neither. A
// runner calls it on each version it is about to apply, never on one the database has recorded,
// which cannot be changed any more.
func (m Migration) Check() error {
	words, directive, line := refused(m.SQL)
	switch {
	case words != "":
		return fmt.Errorf("migrate: version %d, line %d: the statement starts with %s: a version already runs in one transaction with its record, so a COMMIT in it keeps half of the version and a ROLLBACK undoes it: remove the statement", m.Version, line, words)
	case directive != "":
		tool := "dbmate"
		if strings.Contains(directive, "+goose") {
			tool = "goose"
		}
		return fmt.Errorf("migrate: version %d, line %d: %q is a directive of %s, which bites does not read, so the whole file would run, its down part included: remove the directives and the down part, since a bites migration only goes forward", m.Version, line, directive, tool)
	}
	return nil
}

// refused is what sql holds that a runner must not run, with its line: the first words of a
// statement that begins or ends a transaction, or a line that is a directive of goose or dbmate.
// Both are "" when it holds neither. It reads enough of the SQL of Postgres and of SQLite to tell
// a statement from a word in a comment, a quoted string or name, or a dollar-quoted body. A
// trigger's BEGIN is not the first word of its statement, and the statements between it and END
// are never one of these.
func refused(sql string) (words, directive string, line int) {
	var head [3]string // the first tokens of the statement; "" for one that is not a word
	n, at := 0, 0
	token := func(word string, pos int) {
		if n == 0 {
			at = pos
		}
		if n < len(head) {
			head[n] = word
			n++
		}
	}
	for i := 0; i <= len(sql); {
		if i == len(sql) || sql[i] == ';' {
			if w := transactionWords(head); w != "" {
				return w, "", 1 + strings.Count(sql[:at], "\n")
			}
			head, n = [3]string{}, 0
			i++
			continue
		}
		switch c := sql[i]; {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f':
			i++
		case strings.HasPrefix(sql[i:], "--"):
			end := len(sql)
			if j := strings.IndexByte(sql[i:], '\n'); j >= 0 {
				end = i + j
			}
			if d := strings.TrimRight(sql[i:end], " \t\r"); isDirective(d) && strings.TrimLeft(sql[strings.LastIndexByte(sql[:i], '\n')+1:i], " \t\r") == "" {
				return "", d, 1 + strings.Count(sql[:i], "\n")
			}
			i = end
		case strings.HasPrefix(sql[i:], "/*"):
			i = afterComment(sql, i)
		case c == '\'' || c == '"' || c == '`':
			token("", i)
			i = afterQuoted(sql, i, false)
		case (c == 'e' || c == 'E') && i+1 < len(sql) && sql[i+1] == '\'': // E'it\'s'
			token("", i)
			i = afterQuoted(sql, i+1, true)
		case c == '[':
			// SQLite's [name]; in Postgres an array, which may hold quoted strings.
			token("", i)
			if j := strings.IndexByte(sql[i:], ']'); j >= 0 && !strings.ContainsAny(sql[i:i+j], `'"`) {
				i += j + 1
			} else {
				i++
			}
		case c == '$' && dollarTag(sql[i:]) != "":
			tag := dollarTag(sql[i:])
			token("", i)
			if j := strings.Index(sql[i+len(tag):], tag); j >= 0 {
				i += len(tag) + j + len(tag)
			} else {
				i = len(sql)
			}
		case isWordByte(c):
			j := i + 1
			for j < len(sql) && (isWordByte(sql[j]) || sql[j] == '$') {
				j++
			}
			token(strings.ToUpper(sql[i:j]), i)
			i = j
		default:
			token("", i)
			i++
		}
	}
	return "", "", 0
}

// isDirective says whether a line comment is one goose or dbmate reads: "+goose" or "migrate:up"
// and "migrate:down" right after the dashes, spaces between them apart.
func isDirective(comment string) bool {
	rest := strings.TrimLeft(comment[2:], " \t")
	for _, d := range []string{"+goose", "migrate:up", "migrate:down"} {
		if after, ok := strings.CutPrefix(rest, d); ok && (after == "" || after[0] == ' ' || after[0] == '\t') {
			return true
		}
	}
	return false
}

func transactionWords(head [3]string) string {
	switch head[0] {
	case "BEGIN", "COMMIT", "ABORT":
		return head[0]
	case "ROLLBACK":
		to := head[1]
		if to == "TRANSACTION" || to == "WORK" {
			to = head[2]
		}
		if to != "TO" {
			return head[0]
		}
	case "START", "END":
		if head[1] == "TRANSACTION" || head[0] == "END" && head[1] == "WORK" {
			return head[0] + " " + head[1]
		}
	}
	return ""
}

func isWordByte(c byte) bool {
	return c == '_' || c >= 0x80 || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// afterQuoted is where the string or name quoted at sql[i] ends: a doubled quote is one of its
// characters, and so is what follows a backslash in a Postgres E string.
func afterQuoted(sql string, i int, backslash bool) int {
	q := sql[i]
	for i++; i < len(sql); i++ {
		switch {
		case backslash && sql[i] == '\\':
			i++
		case sql[i] != q:
		case i+1 < len(sql) && sql[i+1] == q:
			i++
		default:
			return i + 1
		}
	}
	return len(sql)
}

// afterComment is where the block comment at sql[i] ends. Postgres nests them and SQLite does not:
// one that does not close when nested ends at the first */, as SQLite reads it.
func afterComment(sql string, i int) int {
	depth := 0
	for j := i; j+1 < len(sql); j++ {
		switch sql[j : j+2] {
		case "/*":
			depth++
			j++
		case "*/":
			depth--
			j++
			if depth == 0 {
				return j + 1
			}
		}
	}
	if j := strings.Index(sql[i+2:], "*/"); j >= 0 {
		return i + 2 + j + 2
	}
	return len(sql)
}

// dollarTag is the $tag$ that opens a dollar-quoted string at the start of s, or "".
func dollarTag(s string) string {
	for j := 1; j < len(s); j++ {
		if s[j] == '$' {
			return s[:j+1]
		}
		if !isWordByte(s[j]) || j == 1 && s[j] >= '0' && s[j] <= '9' {
			break
		}
	}
	return ""
}

// Matches reports whether recorded is the checksum a runner recorded for m: Checksum, or the
// SHA-256 of m.SQL exactly as it is, which is what a runner recorded before line endings were
// normalised. A runner compares with Matches, never with Checksum, so a set applied by an earlier
// version is not refused for its line endings.
func (m Migration) Matches(recorded string) bool {
	return recorded == m.Checksum() || recorded == sum(m.SQL)
}

func sum(s string) string {
	h := sha256.Sum256([]byte(s))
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

// ComponentName is "migrations " and the Name, which makes a Set a Component of the app
// (bites.Component).
func (s Set) ComponentName() string { return "migrations " + s.Name }

// Version is the version the Set brings its tables to: its last migration's, or zero for none.
func (s Set) Version() int { return len(s.Migrations) }

var nameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_./-]{0,99}$`)

// Check returns what is wrong with s, or nil: a Name that is not 1 to 100 letters, digits and
// _ . / - (starting with a letter or a digit), a version out of order or missing, and
// a migration with no SQL. A runner checks every Set before it touches the database. It does not
// look inside the SQL: Migration.Check does, on each version a runner is about to apply.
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
	return fmt.Errorf("the tables of set %q are at version %d and this code needs version %d: give the set to app.Manage beside the database pool (the pg.Pool or the sqlite.Pool), which applies versions %d to %d when the app starts (on Postgres, a tool runs pg/migrate.Run with it)", s.Name, at, s.Version(), at+1, s.Version())
}

var fileRe = regexp.MustCompile(`^(\d+)_[a-z0-9_]+\.sql$`)

// FS reads a Set from the .sql files in the folder dir of fsys (usually an embed.FS holding the
// application's migrations folder):
//
//	//go:embed migrations/*.sql
//	var files embed.FS
//
//	app.Manage(pool, migrate.FS("app", files, "migrations"))
//
// Each file is one migration, named "<version>_<words>.sql", such as "0001_create_users.sql", with
// the version in decimal and the words in lowercase letters, digits and underscores. Other files,
// folders included, are not read. Use "." for dir when the .sql files are at the top of fsys.
//
// It panics, naming the line of the call, for a dir that is missing or holds no .sql file, a .sql
// file whose name does not follow that form, two files of one version, a version missing, an empty
// file and a name Check refuses: these are mistakes of the program, refused when it starts as a
// Registration mistake is (ADR 0007). A Set is a Component: give it to app.Manage and the app's
// Migrator applies it at start.
func FS(name string, fsys fs.FS, dir string) Set {
	where := callerWhere()
	fail := func(format string, a ...any) {
		panic(fmt.Sprintf("migrate.FS(%q) at %s: ", name, where) + fmt.Sprintf(format, a...))
	}
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		fail("reading the folder %q: %v: give the folder of the .sql files inside the embedded or opened file system, such as \"migrations\" for //go:embed migrations/*.sql", dir, err)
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
			fail("the file %s is not named <version>_<words>.sql, such as 0001_create_users.sql, with the words in lowercase letters, digits and underscores", e.Name())
		}
		v, err := strconv.Atoi(m[1])
		if err != nil || v < 1 {
			fail("the file %s has version %s; versions count from 1", e.Name(), m[1])
		}
		if prev, ok := byVersion[v]; ok {
			fail("the files %s and %s are both version %d; give each migration a version of its own", prev, e.Name(), v)
		}
		byVersion[v] = e.Name()
		versions = append(versions, v)
	}
	if len(versions) == 0 {
		fail("the folder %q holds no .sql file: a Set with no migration brings no table; put 0001_<words>.sql in it, or check that the //go:embed pattern matches the files", dir)
	}
	sort.Ints(versions)
	for i, v := range versions {
		if v != i+1 {
			fail("version %d is missing (the file after it is %s); the versions are 1, 2, 3 and on with none missing", i+1, byVersion[v])
		}
		b, err := fs.ReadFile(fsys, path.Join(dir, byVersion[v]))
		if err != nil {
			fail("reading %s: %v", byVersion[v], err)
		}
		if strings.TrimSpace(string(b)) == "" {
			fail("the file %s is empty", byVersion[v])
		}
		s.Migrations = append(s.Migrations, Migration{Version: v, SQL: string(b)})
	}
	if err := s.Check(); err != nil {
		fail("%s", strings.TrimPrefix(err.Error(), "migrate: "))
	}
	return s
}

// callerWhere is the file and line of the call of FS.
func callerWhere() string {
	if _, file, line, ok := runtime.Caller(2); ok {
		return fmt.Sprintf("%s:%d", path.Base(filepath.ToSlash(file)), line)
	}
	return "unknown"
}
