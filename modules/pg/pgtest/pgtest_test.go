package pgtest_test

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nevindra/bites/migrate"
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
		if os.Getenv("CI") != "" {
			fmt.Fprintln(os.Stderr, "CI is set, so a missing BITES_PG_URL is a failure and not a skip")
			os.Exit(1)
		}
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
		if os.Getenv("CI") != "" {
			t.Fatal("CI is set, so a missing service is a failure and not a skip: " + "BITES_PG_URL names no Postgres, so this test that needs one is skipped; for example BITES_PG_URL=postgres://postgres:pg@127.0.0.1:55433/postgres")
		}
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
			err = pg.WithTx(ctx, db, pg.TxOptions{}, func(tx pg.Tx) error {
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

// skipRecorder is a testing.TB that records Skip and Fatal and stops the goroutine it is called in.
type skipRecorder struct {
	testing.TB
	skipped, failed string
}

func (r *skipRecorder) Helper()           {}
func (r *skipRecorder) Cleanup(func())    {}
func (r *skipRecorder) Skip(args ...any)  { r.skipped = fmt.Sprint(args...); runtime.Goexit() }
func (r *skipRecorder) Fatal(args ...any) { r.failed = fmt.Sprint(args...); runtime.Goexit() }
func (r *skipRecorder) Fatalf(f string, args ...any) {
	r.failed = fmt.Sprintf(f, args...)
	runtime.Goexit()
}

func run(f func()) {
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	<-done
}

var notesSet = migrate.Set{Name: "pgtest-notes", Migrations: []migrate.Migration{{Version: 1, SQL: `CREATE TABLE pgtest_notes (id bigint PRIMARY KEY)`}}}

func TestOpenGivesEachTestASchemaOfItsOwnWithNoTablesAndDropsItWhenTheTestEnds(t *testing.T) {
	needDB(t)
	ctx := context.Background()
	var names []string
	t.Run("two pools", func(t *testing.T) {
		a, b := pgtest.Open(t), pgtest.Open(t)
		pgtest.Migrate(t, a, notesSet)
		for _, p := range []*pg.Pool{a, b} {
			var name string
			if err := p.QueryRow(ctx, `SELECT current_schema()`).Scan(&name); err != nil {
				t.Fatal(err)
			}
			names = append(names, name)
		}
		if names[0] == names[1] || !strings.HasPrefix(names[0], "pgtest_") {
			t.Fatalf("the schemas are %v; want two of their own", names)
		}
		var n int
		if err := a.QueryRow(ctx, `SELECT count(*) FROM pgtest_notes`).Scan(&n); err != nil {
			t.Fatalf("the migrated table is not in the schema: %v", err)
		}
		if err := b.QueryRow(ctx, `SELECT count(*) FROM pgtest_notes`).Scan(&n); err == nil {
			t.Fatal("the other schema sees the table of the first")
		}
	})
	for _, name := range names {
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_namespace WHERE nspname = $1`, name).Scan(&n); err != nil || n != 0 {
			t.Errorf("the schema %s still exists after its test ended (%d, %v)", name, n, err)
		}
	}
}

func TestOpenSkipsTheTestSayingHowToRunItWhenNoDatabaseIsNamed(t *testing.T) {
	t.Setenv("BITES_PG_URL", "")
	t.Setenv("CI", "") // under CI a missing database fails instead, which the next test holds
	rec := &skipRecorder{TB: t}
	run(func() { pgtest.Open(rec) })
	if !strings.Contains(rec.skipped, "BITES_PG_URL names no Postgres") || !strings.Contains(rec.skipped, "for example BITES_PG_URL=postgres://") {
		t.Fatalf("Open skipped with %q; want it to say what to set", rec.skipped)
	}
}

func TestOpenFailsTheTestUnderCIWhenNoDatabaseIsNamedSoAMissingServiceIsNotASkip(t *testing.T) {
	t.Setenv("BITES_PG_URL", "")
	t.Setenv("CI", "true")
	rec := &skipRecorder{TB: t}
	run(func() { pgtest.Open(rec) })
	if rec.skipped != "" || !strings.Contains(rec.failed, "CI is set") || !strings.Contains(rec.failed, "for example BITES_PG_URL=postgres://") {
		t.Fatalf("Open skipped with %q and failed with %q; want a failure saying CI is set and what to set", rec.skipped, rec.failed)
	}
}

func TestMigrateFailsTheTestNamingTheSetAndVersionThatDoesNotApply(t *testing.T) {
	needDB(t)
	p := pgtest.Open(t)
	rec := &skipRecorder{TB: t}
	bad := migrate.Set{Name: "pgtest-bad", Migrations: []migrate.Migration{{Version: 1, SQL: `CREATE TABL oops`}}}
	run(func() { pgtest.Migrate(rec, p, bad) })
	if !strings.Contains(rec.failed, `set "pgtest-bad" version 1 failed`) {
		t.Fatalf("Migrate failed the test with %q; want the set and version", rec.failed)
	}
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

func TestATableOfTheTestSchemaIsNeverFoundInPublic(t *testing.T) {
	needDB(t)
	ctx := context.Background()
	var ext bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_extension e JOIN pg_namespace n ON n.oid = e.extnamespace WHERE n.nspname = 'public')`).Scan(&ext); err != nil {
		t.Fatal(err)
	}
	if ext {
		t.Skip("an extension is installed in public, so public is on the test's search path by design")
	}
	if _, err := pool.Exec(ctx, `CREATE TABLE public.pgtest_leftover (id int)`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Exec(ctx, `DROP TABLE public.pgtest_leftover`) })
	p := pgtest.Open(t)
	var n int
	if err := p.QueryRow(ctx, `SELECT count(*) FROM pgtest_leftover`).Scan(&n); err == nil {
		t.Fatal("a table left in public was found through the test's search path: a table the test did not make must be an error")
	}
}

// The pool connects when it is first used, so a test that opens many holds no connection for each:
// the server has a fixed number of them.
func TestOpenHoldsNoConnectionOfItsOwnWhileTheTestRuns(t *testing.T) {
	needDB(t)
	base, name := os.Getenv("BITES_PG_URL"), fmt.Sprintf("pgtest_admin_%d", os.Getpid())
	u, err := url.Parse(base)
	if err != nil || u.Scheme == "" {
		t.Skip("BITES_PG_URL is not a URL")
	}
	q := u.Query()
	q.Set("application_name", name)
	u.RawQuery = q.Encode()
	t.Setenv("BITES_PG_URL", u.String())
	pgtest.Open(t)
	var n int
	// A closed connection leaves pg_stat_activity once its backend has ended.
	for range 100 {
		if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM pg_stat_activity WHERE application_name = $1`, name).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%d connections are open after Open", n)
}
