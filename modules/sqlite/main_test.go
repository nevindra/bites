package sqlite

import (
	"context"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/migrate"
)

var ctx = context.Background()

// schema is the tables of the tests, every one STRICT, as the module's Check requires.
var schema = migrate.Set{Name: "test", Migrations: []migrate.Migration{{Version: 1, SQL: `
CREATE TABLE users (
	id         INTEGER PRIMARY KEY,
	email      TEXT NOT NULL UNIQUE,
	name       TEXT NOT NULL,
	age        INTEGER,
	created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
	updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
) STRICT;
CREATE TRIGGER users_updated_at AFTER UPDATE ON users FOR EACH ROW WHEN NEW.updated_at IS OLD.updated_at
BEGIN UPDATE users SET updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now') WHERE id = NEW.id; END;
CREATE TABLE orders (
	id         INTEGER PRIMARY KEY,
	user_id    INTEGER NOT NULL REFERENCES users (id),
	total      INTEGER NOT NULL CONSTRAINT total_not_negative CHECK (total >= 0),
	note       TEXT,
	created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
) STRICT;
CREATE INDEX orders_user_created ON orders (user_id, created_at, id);
CREATE TABLE accounts (
	id      INTEGER PRIMARY KEY,
	balance INTEGER NOT NULL
) STRICT;
CREATE TABLE notes (
	id   TEXT PRIMARY KEY,
	body TEXT NOT NULL,
	day  TEXT,
	ref  TEXT
) STRICT;
CREATE TABLE lines (
	id       INTEGER PRIMARY KEY,
	order_id INTEGER NOT NULL REFERENCES orders (id),
	sku      TEXT NOT NULL
) STRICT;
`}}}

// open is a pool on a new file of the test's own, with the tables of schema, closed at the end
// (sqlitetest.Open and Migrate, which cannot be imported here without a cycle).
func open(t testing.TB) *Pool {
	t.Helper()
	return openWith(t, Options{BusyTimeout: time.Second})
}

func openWith(t testing.TB, o Options) *Pool {
	t.Helper()
	p := Open(filepath.Join(t.TempDir(), "test.db"), o)
	t.Cleanup(func() { p.Close() })
	if err := p.Migrate(ctx, schema); err != nil {
		t.Fatal(err)
	}
	return p
}

type User struct {
	ID        int64 `db:",default"`
	Email     string
	Name      string
	Age       bites.Opt[int]
	CreatedAt time.Time `db:",default"`
	UpdatedAt time.Time `db:",updated"`
}

type OrderRow struct {
	ID        int64 `db:",default"`
	UserID    int64
	Total     int64
	Note      bites.Opt[string]
	CreatedAt time.Time `db:",default"`
}

type Account struct {
	ID      int64
	Balance int64
}

type Note struct {
	ID   uuid.UUID
	Body string
	Day  bites.Opt[bites.Date]
	Ref  bites.Opt[bites.ULID]
}

type Line struct {
	ID      int64 `db:",default"`
	OrderID int64
	SKU     string `db:"sku"`
}

var (
	users    = NewTable[User]("users")
	orders   = NewTable[OrderRow]("orders")
	accounts = NewTable[Account]("accounts")
	notes    = NewTable[Note]("notes")
	lines    = NewTable[Line]("lines")

	findUser    = NewQuery[User](`SELECT id, email, name, age, created_at, updated_at FROM users WHERE id = $1`)
	usersNamed  = NewQuery[User](`SELECT id, email, name, age, created_at, updated_at FROM users WHERE name = $1 ORDER BY id`)
	countUsers  = NewQuery[int64](`SELECT count(*) FROM users`)
	usersByAge  = NewQuery[User](`SELECT id, email, name, age, created_at, updated_at FROM users WHERE ($1 IS NULL OR age = $1) ORDER BY id`)
	findAccount = NewQuery[Account](`SELECT id, balance FROM accounts WHERE id = $1`)
	deleteUser  = NewStatement(`DELETE FROM users WHERE id = $1`)
	renameAll   = NewStatement(`UPDATE users SET name = $1 WHERE name = $2`)
	ordersOf    = NewFeed[OrderRow](`SELECT id, user_id, total, note, created_at FROM orders WHERE user_id = $1`, Desc("created_at", "id"))
	ordersByID  = NewPage[OrderRow](`SELECT id, user_id, total, note, created_at FROM orders WHERE user_id = $1`, Asc("id"))
	linesOf     = NewKeyed[int64, Line](`SELECT id, order_id, sku FROM lines WHERE order_id IN (SELECT value FROM json_each($1)) ORDER BY id`, "order_id")
	usersByID   = NewKeyed[int64, User](`SELECT id, email, name, age, created_at, updated_at FROM users WHERE id IN (SELECT value FROM json_each($1))`, "id")
	notesByID   = NewKeyed[uuid.UUID, Note](`SELECT id, body, day, ref FROM notes WHERE id IN (SELECT value FROM json_each($1))`, "id")
)

// theTestDeclarations are the declarations above, which fit schema.
func theTestDeclarations() []declared {
	return []declared{users, orders, accounts, notes, lines, findUser, usersNamed, countUsers, usersByAge, findAccount, deleteUser, renameAll, ordersOf, ordersByID, linesOf, usersByID, notesByID}
}

func mustInsertUser(t testing.TB, db DB, email, name string) User {
	t.Helper()
	u, err := users.Insert(ctx, db, User{Email: email, Name: name})
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func mustContain(t testing.TB, err error, parts ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("no error; want one containing %q", parts)
	}
	for _, p := range parts {
		if !strings.Contains(err.Error(), p) {
			t.Errorf("the error %q does not contain %q", err, p)
		}
	}
}

func mustPanic(t *testing.T, name string, fn func(), want ...string) {
	t.Helper()
	defer func() {
		t.Helper()
		p := recover()
		if p == nil {
			t.Errorf("%s: no panic", name)
			return
		}
		msg := fmt.Sprint(p)
		for _, w := range want {
			if !strings.Contains(msg, w) {
				t.Errorf("%s: the panic %q does not contain %q", name, msg, w)
			}
		}
	}()
	fn()
}

var registryLock sync.Mutex

// withOnly runs fn with the registry holding ds alone, so a check sees the declarations of one test.
func withOnly(t *testing.T, ds []declared, fn func()) {
	registryLock.Lock()
	defer registryLock.Unlock()
	registry.mu.Lock()
	saved := registry.list
	registry.list = ds
	registry.mu.Unlock()
	defer func() {
		registry.mu.Lock()
		registry.list = saved
		registry.mu.Unlock()
	}()
	fn()
}

func TestTheModuleImportsOnlyTheExportedCore(t *testing.T) {
	t.Parallel()
	files, _ := filepath.Glob("*.go")
	more, _ := filepath.Glob("sqlitetest/*.go")
	for _, f := range append(files, more...) {
		af, err := parser.ParseFile(token.NewFileSet(), f, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, im := range af.Imports {
			if strings.Contains(im.Path.Value, "nevindra/bites/internal") {
				t.Errorf("%s imports %s, the core's internal packages (ADR 0070)", f, im.Path.Value)
			}
		}
	}
}

func TestMain(m *testing.M) {
	// The migrations of every test's database log at Info on the default logger; the tests read
	// what they assert, so the lines are dropped.
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	os.Exit(m.Run())
}
