package pgtest_test

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pg/pgtest"
)

var (
	pool   *pgxpool.Pool
	schema = fmt.Sprintf("pgtesttest_%d", os.Getpid())
)

type Note struct {
	ID   int64 `db:",default"`
	Text string
}

var (
	notes     = pg.NewTable[Note]("notes")
	countText = pg.NewQuery[int64](`SELECT count(*) FROM notes WHERE text = $1`)
)

func TestMain(m *testing.M) {
	u := os.Getenv("BITES_PG_URL")
	if u == "" {
		os.Exit(m.Run())
	}
	ctx := context.Background()
	cfg, _ := pgxpool.ParseConfig(u)
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	var err error
	if pool, err = pgxpool.NewWithConfig(ctx, cfg); err == nil {
		_, err = pool.Exec(ctx, `CREATE SCHEMA `+schema+`; CREATE TABLE `+schema+`.notes (id bigserial PRIMARY KEY, text text NOT NULL)`)
	}
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	code := m.Run()
	pool.Exec(ctx, `DROP SCHEMA `+schema+` CASCADE`)
	pool.Close()
	os.Exit(code)
}

func needDB(t *testing.T) {
	if pool == nil {
		t.Skip("BITES_PG_URL names no Postgres, so this test that needs one is skipped; for example BITES_PG_URL=postgres://postgres:pg@127.0.0.1:55433/postgres")
	}
}

func TestBeginGivesEachTestATransactionRolledBackWhenItEnds(t *testing.T) {
	needDB(t)
	ctx := context.Background()
	for i := range 4 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			db := pgtest.Begin(t, pool)
			if _, err := notes.Insert(ctx, db, Note{Text: "kept only by the test"}); err != nil {
				t.Fatal(err)
			}
			n, err := countText.One(ctx, db, "kept only by the test")
			if err != nil || n != 1 {
				t.Fatalf("the test sees %d of its rows, %v; want 1, not another test's", n, err)
			}
			err = pg.Tx(ctx, db, pg.TxOptions{}, func(tx pg.DB) error {
				notes.Insert(ctx, tx, Note{Text: "inner"})
				return fmt.Errorf("undo")
			})
			if err == nil || err.Error() != "undo" {
				t.Fatalf("Tx = %v", err)
			}
		})
	}
	t.Cleanup(func() {
		n, err := countText.One(ctx, pool, "kept only by the test")
		if err != nil || n != 0 {
			t.Errorf("%d rows were kept after the tests ended, %v", n, err)
		}
	})
}

// failRecorder is a testing.TB that records Fatal instead of ending the test.
type failRecorder struct {
	testing.TB
	msg string
}

func (f *failRecorder) Helper() {}
func (f *failRecorder) Fatal(args ...any) {
	f.msg = fmt.Sprint(args...)
}

func TestCheckPassesForDeclarationsThatFitAndFailsTheTestListingThoseThatDoNot(t *testing.T) {
	needDB(t)
	pgtest.Check(t, pool)
	bad := pg.NewQuery[Note](`SELECT id, txt FROM notes`)
	_ = bad
	rec := &failRecorder{TB: t}
	pgtest.Check(rec, pool)
	if !strings.Contains(rec.msg, "pgtest_test.go:") || !strings.Contains(rec.msg, `column "txt" does not exist`) {
		t.Fatalf("Check failed the test with %q; want the line and Postgres's words", rec.msg)
	}
}
