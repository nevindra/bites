package migrate_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/migrate"
	pgmigrate "github.com/nevindra/bites/modules/pg/migrate"
)

// pgDB has the four methods of modules/pg's DB (which this module does not import), so what
// satisfies it, such as the transaction of pgtest.Begin, is accepted as the DB of an Options.
type pgDB interface {
	Begin(ctx context.Context) (pgx.Tx, error)
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

var (
	_ pgmigrate.DB = (*pgxpool.Pool)(nil)
	_ pgmigrate.DB = pgx.Tx(nil)
	_ pgmigrate.DB = pgDB(nil)
)

var ctx = context.Background()

var seq atomic.Int32

// world is a pool and a name of its own to the test: its sets are named "test/<name>" and its
// tables "<name>_...", removed at the end, so tests that share a database run in parallel.
type world struct {
	t    *testing.T
	pool *pgxpool.Pool
	name string
}

func newWorld(t *testing.T) *world {
	t.Helper()
	u := os.Getenv("BITES_PG_URL")
	if u == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("CI is set, so a missing service is a failure and not a skip: " + "BITES_PG_URL names no Postgres, so this test that needs one is skipped; for example BITES_PG_URL=postgres://postgres:pg@127.0.0.1:55433/postgres")
		}
		t.Skip("BITES_PG_URL names no Postgres, so this test that needs one is skipped; for example BITES_PG_URL=postgres://postgres:pg@127.0.0.1:55433/postgres")
	}
	pool, err := pgxpool.New(ctx, u)
	if err != nil {
		t.Fatal(err)
	}
	w := &world{t: t, pool: pool, name: fmt.Sprintf("m%d_%d", os.Getpid(), seq.Add(1))}
	t.Cleanup(func() {
		pool.Exec(context.Background(), `DELETE FROM `+migrate.Table+` WHERE set_name LIKE $1`, "test/"+w.name+"%")
		pool.Exec(context.Background(), `DROP TABLE IF EXISTS `+w.name+`_a, `+w.name+`_b`)
		pool.Close()
	})
	return w
}

// set is the test's set: version 1 creates table a with a row, version 2 table b. Neither is
// idempotent, so a version applied twice fails.
func (w *world) set() migrate.Set {
	return migrate.Set{Name: "test/" + w.name, Migrations: []migrate.Migration{
		{Version: 1, SQL: `CREATE TABLE ` + w.name + `_a (n int); INSERT INTO ` + w.name + `_a VALUES (1);`},
		{Version: 2, SQL: `CREATE TABLE ` + w.name + `_b (n int);`},
	}}
}

func (w *world) recorded(set string) []string {
	w.t.Helper()
	rows, err := w.pool.Query(ctx, `SELECT version || ':' || checksum FROM `+migrate.Table+` WHERE set_name = $1 ORDER BY version`, set)
	if err != nil {
		w.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		rows.Scan(&s)
		out = append(out, s)
	}
	return out
}

func (w *world) count(table string) int {
	w.t.Helper()
	var n int
	if err := w.pool.QueryRow(ctx, `SELECT count(*) FROM `+table).Scan(&n); err != nil {
		w.t.Fatal(err)
	}
	return n
}

func TestRunAppliesEveryVersionRecordsItsChecksumAndCanRunAgain(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	s := w.set()
	for range 2 {
		if err := pgmigrate.Run(ctx, w.pool, s); err != nil {
			t.Fatal(err)
		}
	}
	got := w.recorded(s.Name)
	want := []string{"1:" + s.Migrations[0].Checksum(), "2:" + s.Migrations[1].Checksum()}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("recorded %v, want %v", got, want)
	}
	if w.count(w.name+"_a") != 1 || w.count(w.name+"_b") != 0 {
		t.Fatal("the tables are not as the two versions make them")
	}
}

func TestInstancesRunningAtOnceApplyEachVersionOnce(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	s := w.set()
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Go(func() { errs <- pgmigrate.Run(ctx, w.pool, s) })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("a Run beside seven others failed: %v", err)
		}
	}
	if n := len(w.recorded(s.Name)); n != 2 || w.count(w.name+"_a") != 1 {
		t.Fatalf("eight Runs at once recorded %d versions and wrote %d rows; want 2 and 1", n, w.count(w.name+"_a"))
	}
}

func TestAMigrationChangedAfterItWasAppliedIsRefusedNamingIt(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	s := w.set()
	if err := pgmigrate.Run(ctx, w.pool, s); err != nil {
		t.Fatal(err)
	}
	s.Migrations[0].SQL += " -- edited"
	err := pgmigrate.Run(ctx, w.pool, s)
	if err == nil {
		t.Fatal("a Run with version 1 edited after it was applied succeeded")
	}
	for _, want := range []string{`set "` + s.Name + `"`, "version 1 was changed after it was applied", "add the change as version 3"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%q does not say %q", err, want)
		}
	}
}

func TestAFailingVersionRollsBackAloneAndTheOnesBeforeItStay(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	s := w.set()
	s.Migrations = append(s.Migrations, migrate.Migration{Version: 3, SQL: `INSERT INTO ` + w.name + `_b VALUES (1); SELECT no_such_column FROM ` + w.name + `_b;`})
	err := pgmigrate.Run(ctx, w.pool, s)
	if err == nil || !strings.Contains(err.Error(), "version 3 failed and was rolled back") {
		t.Fatalf("Run returned %v; want the failure of version 3 named", err)
	}
	if n := len(w.recorded(s.Name)); n != 2 || w.count(w.name+"_b") != 0 {
		t.Fatalf("after a failed version 3, %d versions are recorded and table b has %d rows; want 2 and none", n, w.count(w.name+"_b"))
	}
}

// A COMMIT in a version would keep the half before it, and the next start would run it again.
func TestAVersionThatBeginsOrEndsATransactionIsNotRunAndAnAppliedOneIsLeftAlone(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	s := w.set()
	wrapped := migrate.Migration{Version: 3, SQL: "BEGIN;\nINSERT INTO " + w.name + "_b VALUES (1);\nCOMMIT;\nSELECT no_such_column FROM " + w.name + "_b;"}
	s.Migrations = append(s.Migrations, wrapped)
	err := pgmigrate.Run(ctx, w.pool, s)
	if err == nil || !strings.Contains(err.Error(), "version 3 was not run") || !strings.Contains(err.Error(), "line 1: the statement starts with BEGIN") {
		t.Fatalf("Run returned %v; want version 3 refused", err)
	}
	if n := len(w.recorded(s.Name)); n != 2 || w.count(w.name+"_b") != 0 {
		t.Fatalf("%d versions recorded and %d rows in table b; want 2 and none", n, w.count(w.name+"_b"))
	}
	// A database that applied such a version before keeps running: the SQL cannot change any more.
	if _, err := w.pool.Exec(ctx, `INSERT INTO `+migrate.Table+` (set_name, version, checksum) VALUES ($1, 3, $2)`, s.Name, wrapped.Checksum()); err != nil {
		t.Fatal(err)
	}
	if err := pgmigrate.Run(ctx, w.pool, s); err != nil {
		t.Fatalf("a version the database records was refused: %v", err)
	}
}

// A file of goose or dbmate holds its down part too, so it would be recorded and its table gone.
func TestAVersionWithAGooseOrDbmateDirectiveIsNotRun(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	s := w.set()
	s.Migrations = append(s.Migrations, migrate.Migration{Version: 3, SQL: "-- +goose Up\nINSERT INTO " + w.name + "_b VALUES (1);\n-- +goose Down\nDROP TABLE " + w.name + "_b;"})
	err := pgmigrate.Run(ctx, w.pool, s)
	if err == nil || !strings.Contains(err.Error(), "version 3 was not run") || !strings.Contains(err.Error(), "is a directive of goose") {
		t.Fatalf("Run returned %v; want version 3 refused", err)
	}
	if n := len(w.recorded(s.Name)); n != 2 || w.count(w.name+"_b") != 0 {
		t.Fatalf("%d versions recorded and %d rows in table b; want 2 and none", n, w.count(w.name+"_b"))
	}
}

func TestRunRefusesSetsThatCannotWorkAndAppliesNothing(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	good := w.set()
	for want, sets := range map[string][]migrate.Set{
		"has version 3, want 2":  {good, {Name: "test/" + w.name + "x", Migrations: []migrate.Migration{{Version: 1, SQL: "SELECT 1"}, {Version: 3, SQL: "SELECT 1"}}}},
		"two sets are named":     {good, good},
		`the set name "" is not`: {good, {}},
	} {
		err := pgmigrate.Run(ctx, w.pool, sets...)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Run returned %v; want it to say %q", err, want)
		}
	}
	if n := len(w.recorded(good.Name)); n != 0 {
		t.Fatalf("a refused Run applied %d versions of the good set", n)
	}
}

func TestADatabaseAheadOfTheCodeIsLeftAsItIs(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	s := w.set()
	if err := pgmigrate.Run(ctx, w.pool, s); err != nil {
		t.Fatal(err)
	}
	older := migrate.Set{Name: s.Name, Migrations: s.Migrations[:1]}
	if err := pgmigrate.Run(ctx, w.pool, older); err != nil {
		t.Fatalf("an older code's Run on a database ahead of it returned %v", err)
	}
	if n := len(w.recorded(s.Name)); n != 2 {
		t.Fatalf("%d versions recorded, want the 2 left as they were", n)
	}
}

func TestAVersionMarkedNoTransactionRunsAloneAndIsRecorded(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	s := migrate.Set{Name: "test/" + w.name, Migrations: []migrate.Migration{
		{Version: 1, SQL: `CREATE TABLE ` + w.name + `_a (n int)`},
		{Version: 2, SQL: pgmigrate.NoTransaction + "\nCREATE INDEX CONCURRENTLY IF NOT EXISTS " + w.name + `_a_n_idx ON ` + w.name + `_a (n)`},
	}}
	if err := pgmigrate.Run(ctx, w.pool, s); err != nil {
		t.Fatal(err)
	}
	var valid bool
	if err := w.pool.QueryRow(ctx, `SELECT i.indisvalid FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid WHERE c.relname = $1`, w.name+"_a_n_idx").Scan(&valid); err != nil || !valid {
		t.Fatalf("the index of version 2 is not built and valid: %v, %v", valid, err)
	}
	if n := len(w.recorded(s.Name)); n != 2 {
		t.Fatalf("%d versions recorded, want 2", n)
	}
}

func TestAVersionMarkedNoTransactionIsRefusedOnADBThatIsNotOneConnection(t *testing.T) {
	// Not parallel: this test holds a transaction open while Run waits for the one migration lock,
	// and a parallel test running CREATE INDEX CONCURRENTLY under that lock waits for every open
	// transaction to end, so the two wait on each other until the test binary times out (seen on
	// CI, 2026-12-06). A test that is not parallel runs before the parallel ones start.
	w := newWorld(t)
	s := migrate.Set{Name: "test/" + w.name, Migrations: []migrate.Migration{
		{Version: 1, SQL: pgmigrate.NoTransaction + "\nSELECT 1"},
	}}
	tx, err := w.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	err = pgmigrate.Run(ctx, tx, s)
	if err == nil || !strings.Contains(err.Error(), "not one connection") {
		t.Fatalf("Run on a transaction returned %v; want it to say what to give", err)
	}
}

func TestARunOnAppliedSetsWritesNothingSoAReadOnlyTransactionSucceeds(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	s := w.set()
	if err := pgmigrate.Run(ctx, w.pool, s); err != nil {
		t.Fatal(err)
	}
	tx, err := w.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := pgmigrate.Run(ctx, tx, s); err != nil {
		t.Fatalf("a Run on a database already at the set's version wrote something: %v", err)
	}
	s.Migrations = append(s.Migrations, migrate.Migration{Version: 3, SQL: `SELECT 1`})
	if err := pgmigrate.Run(ctx, tx, s); err == nil {
		t.Fatal("a Run on a read-only transaction applied a version it could not write")
	}
}

// source is a MigrationSource that brings one set, as a module that keeps tables does.
type source struct{ set migrate.Set }

func (s source) ComponentName() string   { return "source" }
func (s source) Migrations() migrate.Set { return s.set }

func TestMigratorRunsTheSetsOfAComponentOnAPlainPoolWhenTheAppStarts(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	s := w.set()
	app := bites.New(bites.Options{})
	app.Manage(pgmigrate.Migrator(w.pool), source{s})
	bitetest.New(t, app)
	if got := w.recorded(s.Name); len(got) != 2 {
		t.Fatalf("recorded %v, want both versions", got)
	}
	if w.count(w.name+"_a") != 1 {
		t.Fatal("version 1 did not run once")
	}
	if err := pgmigrate.Migrator(w.pool).Migrate(ctx, s); err != nil {
		t.Fatalf("a second run of applied sets: %v", err)
	}
	if w.count(w.name+"_a") != 1 {
		t.Fatal("an applied version ran again")
	}
}

func TestMigratorRunsWithNoStatementTimeoutEvenWhenThePoolSetsOne(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	cfg := w.pool.Config()
	cfg.ConnConfig.RuntimeParams["statement_timeout"] = "100"
	short, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer short.Close()
	s := migrate.Set{Name: "test/" + w.name, Migrations: []migrate.Migration{
		{Version: 1, SQL: `SELECT pg_sleep(0.5); CREATE TABLE ` + w.name + `_a (n int);`},
	}}
	if err := pgmigrate.Migrator(short).Migrate(ctx, s); err != nil {
		t.Fatalf("the Migrator stopped a slow statement the pool's timeout would have stopped: %v", err)
	}
	if w.count(w.name+"_a") != 0 {
		t.Fatal("the table was not made")
	}
	s2 := migrate.Set{Name: "test/" + w.name + "b", Migrations: []migrate.Migration{
		{Version: 1, SQL: `SELECT pg_sleep(0.5); CREATE TABLE ` + w.name + `_b (n int);`},
	}}
	if err := pgmigrate.Run(ctx, short, s2); err == nil {
		t.Fatal("Run on the pool itself was not stopped by the pool's timeout, so this test shows nothing")
	}
}

func TestMigratorGivesAVersionMarkedNoTransactionTheConnectionItNeedsOnAPool(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	s := migrate.Set{Name: "test/" + w.name, Migrations: []migrate.Migration{
		{Version: 1, SQL: `CREATE TABLE ` + w.name + `_a (n int);`},
		{Version: 2, SQL: pgmigrate.NoTransaction + "\nCREATE INDEX CONCURRENTLY IF NOT EXISTS " + w.name + "_a_n ON " + w.name + `_a (n);`},
	}}
	if err := pgmigrate.Migrator(w.pool).Migrate(ctx, s); err != nil {
		t.Fatal(err)
	}
	if got := w.recorded(s.Name); len(got) != 2 {
		t.Fatalf("recorded %v", got)
	}
}

func TestMigratorAnswersAMigrationThatOutlastsTheAppsTimeWithTheOptionToRaise(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	s := migrate.Set{Name: "test/" + w.name, Migrations: []migrate.Migration{{Version: 1, SQL: `SELECT pg_sleep(2)`}}}
	c, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	err := pgmigrate.Migrator(w.pool).Migrate(c, s)
	if err == nil || !strings.Contains(err.Error(), "Options.ComponentTimeout") {
		t.Fatalf("%v", err)
	}
}

func TestMigratorWithNoDBPanicsAtTheCallNamingWhatToGive(t *testing.T) {
	defer func() {
		if r := recover(); r == nil || !strings.Contains(fmt.Sprint(r), "*pgxpool.Pool") {
			t.Fatalf("recovered %v", r)
		}
	}()
	pgmigrate.Migrator(nil)
}

// invalidIndex leaves an invalid index behind, as a CREATE INDEX CONCURRENTLY that fails does.
func (w *world) invalidIndex(table, name string) {
	w.t.Helper()
	if _, err := w.pool.Exec(ctx, `INSERT INTO `+table+` VALUES (1), (1)`); err != nil {
		w.t.Fatal(err)
	}
	if _, err := w.pool.Exec(ctx, `CREATE UNIQUE INDEX CONCURRENTLY `+name+` ON `+table+` (n)`); err == nil {
		w.t.Fatal("a unique index over two equal rows was built")
	}
}

// indexState is "valid", "invalid" or "" for no index of the name in the schema.
func (w *world) indexState(schema, name string) string {
	w.t.Helper()
	var valid bool
	err := w.pool.QueryRow(ctx, `SELECT i.indisvalid FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = $1 AND c.relname = $2`, schema, name).Scan(&valid)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return ""
	case err != nil:
		w.t.Fatal(err)
	case valid:
		return "valid"
	}
	return "invalid"
}

func TestOnlyTheInvalidIndexThatTheStatementBuildsIsDropped(t *testing.T) {
	// Not parallel: CREATE INDEX CONCURRENTLY waits for every open transaction, and a parallel
	// test may hold one while it waits for the migration lock.
	w := newWorld(t)
	other := w.name + "_other"
	if _, err := w.pool.Exec(ctx, `CREATE SCHEMA `+other+`; CREATE TABLE `+other+`.t (n int); CREATE TABLE `+w.name+`_a (n int); CREATE TABLE `+w.name+`_b (n int)`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.pool.Exec(context.Background(), `DROP SCHEMA `+other+` CASCADE`) })
	idx := w.name + "_a_n_idx"
	w.invalidIndex(other+".t", idx)     // the same name, in another schema
	w.invalidIndex(w.name+"_b", w.name) // a name that is part of the statement's text
	w.invalidIndex(w.name+"_a", idx)    // the statement's own
	if _, err := w.pool.Exec(ctx, `DELETE FROM `+w.name+`_a`); err != nil {
		t.Fatal(err)
	}
	s := migrate.Set{Name: "test/" + w.name, Migrations: []migrate.Migration{
		{Version: 1, SQL: pgmigrate.NoTransaction + "\nCREATE INDEX CONCURRENTLY IF NOT EXISTS " + idx + ` ON ` + w.name + `_a (n)`},
	}}
	if err := pgmigrate.Run(ctx, w.pool, s); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ schema, name, want string }{
		{"public", idx, "valid"},
		{"public", w.name, "invalid"},
		{other, idx, "invalid"},
	} {
		if got := w.indexState(c.schema, c.name); got != c.want {
			t.Errorf("index %s.%s is %q; want %q", c.schema, c.name, got, c.want)
		}
	}
}

// cancelAfter cancels a context when a statement holding match has ended.
type cancelAfter struct {
	match  string
	cancel context.CancelFunc
}

type sqlOf struct{}

func (c cancelAfter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, sqlOf{}, d.SQL)
}

func (c cancelAfter) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if sql, _ := ctx.Value(sqlOf{}).(string); strings.Contains(sql, c.match) {
		c.cancel()
	}
}

func TestAVersionMarkedNoTransactionThatRanIsRecordedThoughTheContextEndsAfterIt(t *testing.T) {
	// Not parallel, as TestOnlyTheInvalidIndexThatTheStatementBuildsIsDropped is not.
	w := newWorld(t)
	if _, err := w.pool.Exec(ctx, `CREATE TABLE `+w.name+`_a (n int)`); err != nil {
		t.Fatal(err)
	}
	cfg, err := pgx.ParseConfig(os.Getenv("BITES_PG_URL"))
	if err != nil {
		t.Fatal(err)
	}
	c, cancel := context.WithCancel(ctx)
	defer cancel()
	cfg.Tracer = cancelAfter{match: "CREATE INDEX CONCURRENTLY IF NOT EXISTS " + w.name, cancel: cancel}
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	s := migrate.Set{Name: "test/" + w.name, Migrations: []migrate.Migration{
		{Version: 1, SQL: pgmigrate.NoTransaction + "\nCREATE INDEX CONCURRENTLY IF NOT EXISTS " + w.name + `_a_n_idx ON ` + w.name + `_a (n)`},
	}}
	err = pgmigrate.Run(c, conn, s)
	if c.Err() == nil {
		t.Fatalf("the context was not cancelled by the index's statement: %v", err)
	}
	if got := w.recorded(s.Name); len(got) != 1 {
		t.Fatalf("recorded %v after the version ran (Run = %v); want version 1", got, err)
	}
}

func TestUpToDateWorksWithMultiSchemaSearchPathAndValidatesAllSetsBeforeApplying(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	s1 := migrate.Set{Name: "test/" + w.name + "_s1", Migrations: []migrate.Migration{
		{Version: 1, SQL: `CREATE TABLE ` + w.name + `_s1a (n int);`},
	}}
	s2 := migrate.Set{Name: "test/" + w.name + "_s2", Migrations: []migrate.Migration{
		{Version: 1, SQL: `CREATE TABLE ` + w.name + `_s2a (n int);`},
	}}
	if err := pgmigrate.Run(ctx, w.pool, s1, s2); err != nil {
		t.Fatal(err)
	}

	// 1. Multi-schema search_path where current_schema() is an empty schema (or nonexistent) and
	// bites_migrations lives in public: Run on a read-only tx must detect upToDate via to_regclass.
	emptySchema := w.name + "_empty"
	if _, err := w.pool.Exec(ctx, `CREATE SCHEMA `+emptySchema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.pool.Exec(context.Background(), `DROP SCHEMA IF EXISTS `+emptySchema+` CASCADE`) })

	for _, sp := range []string{emptySchema + ", public", "nonexistent_" + w.name + ", public"} {
		tx, err := w.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `SET LOCAL search_path = `+sp); err != nil {
			tx.Rollback(ctx)
			t.Fatal(err)
		}
		if err := pgmigrate.Run(ctx, tx, s1, s2); err != nil {
			tx.Rollback(ctx)
			t.Fatalf("Run on read-only tx with search_path=%q failed: %v", sp, err)
		}
		tx.Rollback(ctx)
	}

	// 2. If s1 has a new pending migration AND s2 has a tampered checksum, Run must reject s2's
	// checksum BEFORE applying s1's version 2.
	s1Next := migrate.Set{Name: s1.Name, Migrations: []migrate.Migration{
		s1.Migrations[0],
		{Version: 2, SQL: `CREATE TABLE ` + w.name + `_s1b (n int);`},
	}}
	s2Tampered := migrate.Set{Name: s2.Name, Migrations: []migrate.Migration{
		{Version: 1, SQL: `CREATE TABLE ` + w.name + `_s2a (n bigint);`}, // changed!
	}}
	err := pgmigrate.Run(ctx, w.pool, s1Next, s2Tampered)
	if err == nil || !strings.Contains(err.Error(), "was changed after it was applied") {
		t.Fatalf("Run with tampered s2 = %v; want checksum mismatch error", err)
	}
	if got := w.recorded(s1.Name); len(got) != 1 {
		t.Fatalf("s1 recorded %v; s1 version 2 must not be applied when s2 checksum is invalid", got)
	}
}

// latencyProxy forwards to the Postgres at addr, each way delay later, as a database across a
// network answers: the gap between two statements of one instance is then long enough for another
// instance to act in it.
func latencyProxy(t *testing.T, addr string, delay time.Duration) (host string, port uint16) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	pipe := func(dst, src net.Conn) {
		defer dst.Close()
		b := make([]byte, 32<<10)
		for {
			n, err := src.Read(b)
			if n > 0 {
				time.Sleep(delay)
				if _, werr := dst.Write(b[:n]); werr != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			up, err := net.Dial("tcp", addr)
			if err != nil {
				c.Close()
				continue
			}
			go pipe(up, c)
			go pipe(c, up)
		}
	}()
	a := l.Addr().(*net.TCPAddr)
	return a.IP.String(), uint16(a.Port)
}

func TestInstancesThatStartApartAcrossANetworkAllBuildAnIndexWithoutADeadlock(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	real := w.pool.Config().ConnConfig
	cfg := real.Copy()
	cfg.Host, cfg.Port = latencyProxy(t, net.JoinHostPort(real.Host, strconv.Itoa(int(real.Port))), 500*time.Microsecond)
	cfg.TLSConfig, cfg.Fallbacks = nil, nil
	if _, err := w.pool.Exec(ctx, `CREATE TABLE `+w.name+`_a AS SELECT g AS id FROM generate_series(1, 1000) g`); err != nil {
		t.Fatal(err)
	}
	failed, rounds, first := 0, 60, error(nil)
	for round := range rounds {
		s := migrate.Set{Name: fmt.Sprintf("test/%s/%d", w.name, round), Migrations: []migrate.Migration{
			{Version: 1, SQL: pgmigrate.NoTransaction + "\nCREATE INDEX CONCURRENTLY IF NOT EXISTS " + w.name + "_idx ON " + w.name + "_a (id)"},
		}}
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i := range errs {
			wg.Go(func() {
				c, err := pgx.ConnectConfig(ctx, cfg.Copy())
				if err != nil {
					errs[i] = err
					return
				}
				defer c.Close(ctx)
				time.Sleep(time.Duration(rand.IntN(30)) * time.Millisecond)
				errs[i] = pgmigrate.Run(ctx, c, s)
			})
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			failed++
			if first == nil {
				first = err
			}
		}
		if _, err := w.pool.Exec(ctx, `DROP INDEX IF EXISTS `+w.name+`_idx`); err != nil {
			t.Fatal(err)
		}
	}
	if failed > 0 {
		t.Fatalf("%d of %d starts had an instance fail; the first: %v", failed, rounds, first)
	}
}
