package pgtest_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pg/pgtest"
)

var (
	noteByText = pg.NewQuery[Note](`SELECT id, text FROM notes WHERE text = $1 ORDER BY id`)
	allNotes   = pg.NewQuery[Note](`SELECT id, text FROM notes ORDER BY id`)
	noteMaker  = pg.NewFactory(notes, func(n int) Note { return Note{Text: fmt.Sprintf("made %d", n)} })

	insertNoteOnce   = pg.NewStatement(`INSERT INTO notes (text) SELECT $1::text WHERE NOT EXISTS (SELECT 1 FROM notes WHERE text = $1::text)`)
	insertNoteAlways = pg.NewStatement(`INSERT INTO notes (text) VALUES ($1)`)
)

func seedOnce(ctx context.Context, tx pg.DB) error {
	_, err := insertNoteOnce.Exec(ctx, tx, "seeded")
	return err
}

func seedAlways(ctx context.Context, tx pg.DB) error {
	_, err := insertNoteAlways.Exec(ctx, tx, "seeded again")
	return err
}

func (f *failRecorder) Fatalf(format string, args ...any) { f.msg += fmt.Sprintf(format, args...) }

// failed runs fn with a TB that records what fails instead of failing, and returns the message.
func failed(t *testing.T, fn func(tb testing.TB)) string {
	rec := &failRecorder{TB: t}
	fn(rec)
	return rec.msg
}

func TestExistsMissingAndRowsAssertWhatTheDeclaredQueryFindsAndNameTheMismatch(t *testing.T) {
	needDB(t)
	db := pgtest.Begin(t, pool)
	pgtest.Insert(t, db, noteMaker, func(n *Note) { n.Text = "present" })
	pgtest.Insert(t, db, noteMaker, func(n *Note) { n.Text = "present" })
	pgtest.Exists(t, db, noteByText, "present")
	pgtest.Missing(t, db, noteByText, "absent")
	pgtest.Rows(t, db, noteByText, 2, "present")
	for name, c := range map[string]struct {
		fn   func(tb testing.TB)
		want string
	}{
		"Exists":  {func(tb testing.TB) { pgtest.Exists(tb, db, noteByText, "absent-secret") }, "found no row for its 1 argument(s)"},
		"Missing": {func(tb testing.TB) { pgtest.Missing(tb, db, noteByText, "present") }, "found 2 row(s)"},
		"Rows":    {func(tb testing.TB) { pgtest.Rows(tb, db, noteByText, 5, "present") }, "found 2 row(s) for its 1 argument(s), want 5"},
	} {
		msg := failed(t, c.fn)
		if !strings.Contains(msg, c.want) || strings.Contains(msg, "secret") {
			t.Errorf("%s failed with %q; want %q and no argument value", name, msg, c.want)
		}
	}
}

func TestInsertOfAFactoryStoresTheRowAndGivesItBackWithItsDefaults(t *testing.T) {
	needDB(t)
	db := pgtest.Begin(t, pool)
	a, b := pgtest.Insert(t, db, noteMaker), pgtest.Insert(t, db, noteMaker)
	if a.ID == 0 || b.ID <= a.ID || !strings.HasPrefix(a.Text, "made ") || a.Text == b.Text {
		t.Fatalf("Insert = %+v, %+v; want two stored notes with their serial ids and their own numbers", a, b)
	}
	if msg := failed(t, func(tb testing.TB) { pgtest.Insert[Note](tb, db, nil) }); !strings.Contains(msg, "the factory is nil") {
		t.Errorf("a nil factory failed with %q", msg)
	}
}

func TestStatementsFailsTheTestListingEachDeclarationThatRanAndHowManyTimes(t *testing.T) {
	needDB(t)
	db := pgtest.Begin(t, pool)
	ctx := context.Background()
	pgtest.Statements(t, db, 2, func(db pg.DB) {
		allNotes.All(ctx, db)
		pg.WithTx(ctx, db, pg.TxOptions{}, func(tx pg.Tx) error { _, err := allNotes.All(ctx, tx); return err })
	})
	msg := failed(t, func(tb testing.TB) {
		pgtest.Statements(tb, db, 1, func(db pg.DB) {
			for range 3 {
				allNotes.All(ctx, db)
			}
			noteByText.All(ctx, db, "x")
			db.Exec(ctx, `SELECT 1`)
		})
	})
	for _, want := range []string{"5 statements ran, want 1", "3 x assert_test.go:", "pg.NewQuery[pgtest_test.Note]", "1 x SELECT (not declared with pg)"} {
		if !strings.Contains(msg, want) {
			t.Errorf("the failure %q lacks %q", msg, want)
		}
	}
}

func TestCheckSeedPassesSeedsThatAreSafeToRunAgainAndFailsOnesThatAddRowsEachRun(t *testing.T) {
	needDB(t)
	pgtest.CheckSeed(t, pool, seedOnce)
	msg := failed(t, func(tb testing.TB) { pgtest.CheckSeed(tb, pool, seedOnce, seedAlways) })
	for _, want := range []string{"not safe to run again", "notes has 2 rows after the first run and 3 after the second", "ON CONFLICT DO NOTHING"} {
		if !strings.Contains(msg, want) {
			t.Errorf("the failure %q lacks %q", msg, want)
		}
	}
	n, err := countText.One(context.Background(), pool, "seeded")
	if err != nil || n != 0 {
		t.Errorf("%d seeded rows were kept after CheckSeed, %v; it runs in a transaction rolled back", n, err)
	}
}
