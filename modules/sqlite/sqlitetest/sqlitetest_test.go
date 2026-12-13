package sqlitetest_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/nevindra/bites/migrate"
	"github.com/nevindra/bites/modules/sqlite"
	"github.com/nevindra/bites/modules/sqlite/sqlitetest"
)

type Note struct {
	ID   int64 `db:",default"`
	Text string
}

var (
	notesSchema = migrate.Set{Name: "sqlitetest-notes", Migrations: []migrate.Migration{{Version: 1, SQL: `CREATE TABLE notes (id INTEGER PRIMARY KEY, text TEXT NOT NULL) STRICT`}}}
	notes       = sqlite.NewTable[Note]("notes")
	countText   = sqlite.NewQuery[int64](`SELECT count(*) FROM notes WHERE text = $1`)
)

// pool is a database of the test's own with the notes table.
func pool(t *testing.T) *sqlite.Pool {
	p := sqlitetest.Open(t)
	sqlitetest.Migrate(t, p, notesSchema)
	return p
}

// failRecorder is a testing.TB that records Fatal instead of ending the test.
type failRecorder struct {
	testing.TB
	msg string
}

func (f *failRecorder) Helper()           {}
func (f *failRecorder) Fatal(args ...any) { f.msg = fmt.Sprint(args...) }

// stopRecorder is a testing.TB that records Fatal and stops the goroutine it is called in.
type stopRecorder struct {
	testing.TB
	failed string
}

func (r *stopRecorder) Helper()           {}
func (r *stopRecorder) Fatal(args ...any) { r.failed = fmt.Sprint(args...); runtime.Goexit() }
func (r *stopRecorder) Fatalf(f string, args ...any) {
	r.failed = fmt.Sprintf(f, args...)
	runtime.Goexit()
}

func run(f func()) {
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	<-done
}

func TestOpenGivesEachTestAFileOfItsOwnWithNoTablesAndNeverSkips(t *testing.T) {
	ctx := context.Background()
	var paths []string
	t.Run("two pools", func(t *testing.T) {
		a, b := sqlitetest.Open(t), sqlitetest.Open(t)
		sqlitetest.Migrate(t, a, notesSchema)
		for _, p := range []*sqlite.Pool{a, b} {
			var seq int
			var name, file string
			if err := p.QueryRowContext(ctx, `PRAGMA database_list`).Scan(&seq, &name, &file); err != nil {
				t.Fatal(err)
			}
			paths = append(paths, file)
		}
		if paths[0] == paths[1] {
			t.Fatalf("both pools are on %s; want a file each", paths[0])
		}
		if _, err := countText.One(ctx, a, "x"); err != nil {
			t.Fatalf("the migrated table is not in the first file: %v", err)
		}
		if _, err := countText.One(ctx, b, "x"); err == nil {
			t.Fatal("the second file sees the table of the first")
		}
	})
	for _, p := range paths {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the file %s still exists after its test ended (%v)", p, err)
		}
	}
}

func TestBeginGivesTheTestATransactionRolledBackWhenItEnds(t *testing.T) {
	ctx := context.Background()
	p := pool(t)
	t.Run("writes", func(t *testing.T) {
		db := sqlitetest.Begin(t, p)
		if _, err := notes.Insert(ctx, db, Note{Text: "kept only by the test"}); err != nil {
			t.Fatal(err)
		}
		n, err := countText.One(ctx, db, "kept only by the test")
		if err != nil || n != 1 {
			t.Fatalf("the test sees %d of its rows, %v; want 1", n, err)
		}
		err = sqlite.WithTx(ctx, db, sqlite.TxOptions{}, func(tx sqlite.Tx) error {
			notes.Insert(ctx, tx, Note{Text: "inner"})
			return fmt.Errorf("undo")
		})
		if err == nil || err.Error() != "undo" {
			t.Fatalf("Tx = %v", err)
		}
		_, err = notes.Insert(ctx, p, Note{Text: "beside the transaction"})
		if !errors.Is(err, sqlite.ErrContention) {
			t.Fatalf("a write through the pool beside Begin = %v; want ErrContention after the busy timeout, as Begin's doc says", err)
		}
	})
	n, err := countText.One(ctx, p, "kept only by the test")
	if err != nil || n != 0 {
		t.Errorf("%d rows were kept after the test ended, %v", n, err)
	}
}

func TestMigrateFailsTheTestNamingTheSetAndVersionThatDoesNotApply(t *testing.T) {
	p := sqlitetest.Open(t)
	rec := &stopRecorder{TB: t}
	bad := migrate.Set{Name: "sqlitetest-bad", Migrations: []migrate.Migration{{Version: 1, SQL: `CREATE TABL oops`}}}
	run(func() { sqlitetest.Migrate(rec, p, bad) })
	if !strings.Contains(rec.failed, `set "sqlitetest-bad" version 1 failed`) {
		t.Fatalf("Migrate failed the test with %q; want the set and version", rec.failed)
	}
	db := sqlitetest.Begin(t, p)
	sqlitetest.Migrate(t, db, notesSchema)
	if _, err := countText.One(context.Background(), db, "x"); err != nil {
		t.Fatalf("Migrate on the transaction of Begin did not make the table: %v", err)
	}
}

func TestCheckPassesForDeclarationsThatFitAndFailsTheTestListingThoseThatDoNot(t *testing.T) {
	p := pool(t)
	sqlitetest.Check(t, p)
	sqlitetest.Check(t, sqlitetest.Begin(t, p))
	bad := sqlite.NewQuery[Note](`SELECT id, txt FROM notes`)
	_ = bad
	rec := &failRecorder{TB: t}
	sqlitetest.Check(rec, p)
	if !strings.Contains(rec.msg, "sqlitetest_test.go:") || !strings.Contains(rec.msg, "no such column: txt") {
		t.Fatalf("Check failed the test with %q; want the line and SQLite's words", rec.msg)
	}
}

func TestMain(m *testing.M) {
	// The migrations of every test's database log at Info on the default logger; the tests read
	// what they assert, so the lines are dropped.
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	os.Exit(m.Run())
}
