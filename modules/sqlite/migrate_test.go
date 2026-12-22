package sqlite

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nevindra/bites/migrate"
)

// family is version 1 of a database an application brings: a users table that is not STRICT,
// three rows, and two tables whose rows refer to them, one by ON DELETE CASCADE and one by ON
// DELETE SET NULL.
const family = `
CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT NOT NULL);
CREATE TABLE posts (id INTEGER PRIMARY KEY, user_id INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE) STRICT;
CREATE TABLE links (id INTEGER PRIMARY KEY, user_id INTEGER REFERENCES users (id) ON DELETE SET NULL) STRICT;
INSERT INTO users VALUES (1, 'a'), (2, 'b'), (3, 'c');
INSERT INTO posts VALUES (1, 1), (2, 2), (3, 3);
INSERT INTO links VALUES (1, 1), (2, 2), (3, 3);
`

const usersColumns = `(id INTEGER PRIMARY KEY, name TEXT NOT NULL)`

func versionsOf(sqls ...string) migrate.Set {
	s := migrate.Set{Name: "app"}
	for i, q := range sqls {
		s.Migrations = append(s.Migrations, migrate.Migration{Version: i + 1, SQL: q})
	}
	return s
}

// familyPool is a pool on a new file with version 1 of the set applied, told of each statement by o.
func familyPool(t *testing.T, o ...Observer) *Pool {
	t.Helper()
	p := Open(filepath.Join(t.TempDir(), "app.db"), Options{BusyTimeout: time.Second, Observers: o})
	t.Cleanup(func() { p.Close() })
	if err := p.Migrate(ctx, versionsOf(family)); err != nil {
		t.Fatal(err)
	}
	return p
}

// children is the rows of posts and of links, each as id:user_id.
func children(t *testing.T, p *Pool) string {
	t.Helper()
	var out []string
	for _, table := range []string{"posts", "links"} {
		var s string
		q := `SELECT ifnull(group_concat(id || ':' || ifnull(user_id, 'null'), ' '), '') FROM (SELECT * FROM ` + table + ` ORDER BY id)`
		if err := p.QueryRowContext(ctx, q).Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, table+" "+s)
	}
	return strings.Join(out, ", ")
}

const childrenKept = "posts 1:1 2:2 3:3, links 1:1 2:2 3:3"

func recorded(t *testing.T, p *Pool) int {
	t.Helper()
	var v int
	if err := p.QueryRowContext(ctx, `SELECT max(version) FROM `+migrate.Table).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// checkRecipe is the statements Check tells the user to run for the loose users table.
func checkRecipe(t *testing.T, p *Pool) string {
	t.Helper()
	var err error
	withOnly(t, nil, func() { err = checkDecls(ctx, p) })
	if err == nil {
		t.Fatal("Check passed a table that is not STRICT")
	}
	m := regexp.MustCompile(`\((CREATE TABLE .*? RENAME TO [^)]*)\)`).FindStringSubmatch(err.Error())
	if m == nil {
		t.Fatalf("Check gives no statements that make the table STRICT: %v", err)
	}
	return strings.Replace(m[1], "(...)", usersColumns, 1)
}

// Not parallel: checkRecipe narrows the registry of declarations.
func TestTheRebuildInTheCheckMessageKeepsTheRowsThatReferToTheTable(t *testing.T) {
	p := familyPool(t)
	recipe := checkRecipe(t, p)
	if err := p.Migrate(ctx, versionsOf(family, recipe)); err != nil {
		t.Fatalf("the statements of Check's message did not apply: %v\n%s", err, recipe)
	}
	if got := children(t, p); got != childrenKept {
		t.Fatalf("after the rebuild Check asks for, %s; want %s", got, childrenKept)
	}
	var err error
	withOnly(t, nil, func() { err = checkDecls(ctx, p) })
	if err != nil {
		t.Fatalf("Check still refuses the rebuilt table: %v", err)
	}
}

func TestTheRebuildInTheReferenceKeepsTheRowsThatReferToTheTable(t *testing.T) {
	t.Parallel()
	doc, err := os.ReadFile("../../docs/reference/sqlite.md")
	if err != nil {
		t.Skipf("the reference is not beside the module: %v", err)
	}
	_, after, ok := strings.Cut(string(doc), "```sql\n-- migrations/0002_users_strict.sql\n")
	recipe, _, closed := strings.Cut(after, "```")
	if !ok || !closed {
		t.Fatal("the reference has no sql block that begins -- migrations/0002_users_strict.sql")
	}
	p := familyPool(t)
	if err := p.Migrate(ctx, versionsOf(family, recipe)); err != nil {
		t.Fatalf("the reference's rebuild did not apply: %v\n%s", err, recipe)
	}
	if got := children(t, p); got != childrenKept {
		t.Fatalf("after the reference's rebuild, %s; want %s", got, childrenKept)
	}
	var strict int
	if err := p.QueryRowContext(ctx, `SELECT "strict" FROM pragma_table_list WHERE name = 'users'`).Scan(&strict); err != nil || strict != 1 {
		t.Fatalf("users strict = %d, %v; want 1", strict, err)
	}
}

func TestAVersionThatLeavesADanglingRowIsRefusedRolledBackAndTheRowsNamed(t *testing.T) {
	t.Parallel()
	p := familyPool(t)
	rebuild := `CREATE TABLE users_new ` + usersColumns + ` STRICT; INSERT INTO users_new SELECT * FROM users WHERE id <> 2; DROP TABLE users; ALTER TABLE users_new RENAME TO users`
	err := p.Migrate(ctx, versionsOf(family, rebuild))
	mustContain(t, err, `set "app" version 2`, "foreign_key_check", `table "posts" rowid 2 refers to no row of "users"`, `table "links" rowid 2 refers to no row of "users"`)
	var users int
	if err := p.QueryRowContext(ctx, `SELECT count(*) FROM users`).Scan(&users); err != nil || users != 3 {
		t.Fatalf("after the refusal users has %d rows, %v; want the 3 of version 1", users, err)
	}
	if got := children(t, p); got != childrenKept || recorded(t, p) != 1 {
		t.Fatalf("after the refusal, %s at version %d; want %s at version 1", got, recorded(t, p), childrenKept)
	}
}

func TestARefusedVersionWithManyDanglingRowsNamesTenAndCountsTheRest(t *testing.T) {
	t.Parallel()
	p := familyPool(t)
	more := `INSERT INTO posts (id, user_id) SELECT value + 100, 1 FROM json_each('[1,2,3,4,5,6,7,8,9,10,11]'); DELETE FROM users WHERE id = 1`
	err := p.Migrate(ctx, versionsOf(family, more))
	// Post 1, link 1 and the 11 new posts.
	mustContain(t, err, "13 rows", "and 3 more")
	if n := strings.Count(err.Error(), "refers to no row"); n != 10 {
		t.Errorf("the refusal names %d rows, want 10: %v", n, err)
	}
}

// The refusals of a version that handles what the module handles itself (the refusal table of
// ADR 0007 for Pool.Migrate).
func TestAVersionThatSetsForeignKeysOrAsksForNoTransactionIsRefusedSayingWhatToRemove(t *testing.T) {
	t.Parallel()
	const pragma, directive = "remove the PRAGMA foreign_keys statement", "remove the -- bites:no-transaction line"
	for name, c := range map[string]struct{ sql, want string }{
		"off":                 {"PRAGMA foreign_keys = OFF;\nDROP TABLE links", pragma},
		"on":                  {"DROP TABLE links; pragma foreign_keys=ON", pragma},
		"with a schema":       {"PRAGMA main.foreign_keys = 0", pragma},
		"a quoted name":       {`PRAGMA "foreign_keys"(0)`, pragma},
		"after a comment":     {"/* rebuild */ PRAGMA -- the keys\n foreign_keys = OFF", pragma},
		"no-transaction":      {"-- bites:no-transaction\nCREATE INDEX posts_user ON posts (user_id)", directive},
		"no-transaction last": {"CREATE INDEX posts_user ON posts (user_id)\n  --bites:no-transaction", directive},
	} {
		t.Run(name, func(t *testing.T) {
			p := familyPool(t)
			err := p.Migrate(ctx, versionsOf(family, c.sql))
			mustContain(t, err, `set "app" version 2 was not run`, c.want)
			if recorded(t, p) != 1 {
				t.Errorf("the version was recorded")
			}
		})
	}
}

// A COMMIT in a version would keep the half before it, and record nothing.
func TestAVersionThatBeginsOrEndsATransactionIsRefusedSayingWhatToRemove(t *testing.T) {
	t.Parallel()
	for name, sql := range map[string]string{
		"wrapped":  "BEGIN;\nCREATE TABLE half (id INTEGER PRIMARY KEY) STRICT;\nCOMMIT;",
		"a COMMIT": "CREATE TABLE half (id INTEGER PRIMARY KEY) STRICT;\nCOMMIT;\nCREATE TABLE more (id nosuchtype) STRICT",
		"ROLLBACK": "CREATE TABLE half (id INTEGER PRIMARY KEY) STRICT; ROLLBACK",
	} {
		t.Run(name, func(t *testing.T) {
			p := familyPool(t)
			err := p.Migrate(ctx, versionsOf(family, sql))
			mustContain(t, err, `set "app" version 2 was not run`, "the statement starts with", "remove the statement")
			if _, err := p.ExecContext(ctx, `SELECT 1 FROM half`); err == nil || recorded(t, p) != 1 {
				t.Errorf("half of the version was applied or it was recorded")
			}
		})
	}
}

// A file of goose or dbmate holds its down part too, so it would be recorded and its table gone.
func TestAVersionWithAGooseOrDbmateDirectiveIsRefusedSayingWhatToRemove(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ sql, want string }{
		"goose":  {"-- +goose Up\nCREATE TABLE half (id INTEGER PRIMARY KEY) STRICT;\n-- +goose Down\nDROP TABLE half;", "is a directive of goose"},
		"dbmate": {"-- migrate:up\nCREATE TABLE half (id INTEGER PRIMARY KEY) STRICT;\n-- migrate:down\nDROP TABLE half;", "is a directive of dbmate"},
	} {
		t.Run(name, func(t *testing.T) {
			p := familyPool(t)
			err := p.Migrate(ctx, versionsOf(family, c.sql))
			mustContain(t, err, `set "app" version 2 was not run`, c.want, "remove the directives")
			if recorded(t, p) != 1 {
				t.Errorf("the version was recorded")
			}
		})
	}
}

func TestAVersionThatOnlyMentionsForeignKeysRuns(t *testing.T) {
	t.Parallel()
	p := familyPool(t)
	err := p.Migrate(ctx, versionsOf(family, `-- PRAGMA foreign_keys is the module's; so is bites:no-transaction
/* PRAGMA foreign_keys */
PRAGMA defer_foreign_keys = ON;
PRAGMA foreign_key_check;
UPDATE users SET name = 'PRAGMA foreign_keys -- bites:no-transaction' WHERE id = 1`))
	if err != nil {
		t.Fatal(err)
	}
}

func TestAVersionAppliedBeforeIsNotHeldToTheRefusals(t *testing.T) {
	t.Parallel()
	p := familyPool(t)
	old := "PRAGMA foreign_keys = OFF; CREATE TABLE old (id INTEGER PRIMARY KEY) STRICT"
	if _, err := p.ExecContext(ctx, `INSERT INTO `+migrate.Table+` (set_name, version, checksum) VALUES ('app', 2, $1)`, migrate.Migration{Version: 2, SQL: old}.Checksum()); err != nil {
		t.Fatal(err)
	}
	if err := p.Migrate(ctx, versionsOf(family, old, `UPDATE users SET name = 'd' WHERE id = 1`)); err != nil {
		t.Fatalf("a version the database records was refused or run again: %v", err)
	}
	if recorded(t, p) != 3 {
		t.Fatalf("version %d, want 3", recorded(t, p))
	}
}

func TestForeignKeysAreOnOnTheWriterAfterEveryWayAVersionCanEnd(t *testing.T) {
	t.Parallel()
	const update = `UPDATE users SET name = 'x' WHERE id = 3`
	for name, c := range map[string]struct {
		sql     string
		onWrite func(cancel context.CancelFunc) // run as the version's UPDATE is observed
	}{
		"applied":                  {sql: update},
		"a statement that fails":   {sql: update + `; INSERT INTO nowhere VALUES (1)`},
		"refused by the check":     {sql: `DELETE FROM users WHERE id = 2`},
		"the context is cancelled": {sql: update, onWrite: func(cancel context.CancelFunc) { cancel() }},
		"a panic":                  {sql: update, onWrite: func(context.CancelFunc) { panic("observer") }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mctx, cancel := context.WithCancel(ctx)
			defer cancel()
			var armed bool
			p := familyPool(t, func(_ context.Context, e Event) {
				if armed && e.Verb == "UPDATE" && c.onWrite != nil {
					armed = false
					c.onWrite(cancel)
				}
			})
			armed = true
			func() {
				defer func() { recover() }()
				p.Migrate(mctx, versionsOf(family, c.sql))
			}()
			var on int
			if err := p.db.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&on); err != nil || on != 1 {
				t.Fatalf("foreign_keys on the writer = %d, %v; want 1", on, err)
			}
			// The writer's turn was given back, and a delete cascades again.
			if _, err := p.ExecContext(ctx, `DELETE FROM users WHERE id = 1`); err != nil {
				t.Fatalf("a write after the migration: %v", err)
			}
			var posts int
			if err := p.QueryRowContext(ctx, `SELECT count(*) FROM posts WHERE user_id = 1`).Scan(&posts); err != nil || posts != 0 {
				t.Fatalf("after deleting a user its posts are %d, %v; want 0 by ON DELETE CASCADE", posts, err)
			}
		})
	}
}
