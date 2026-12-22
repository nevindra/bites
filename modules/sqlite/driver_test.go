package sqlite

import (
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/nevindra/bites"
	msqlite "modernc.org/sqlite"
)

// What modernc does by itself, measured so the wrapper's work is known to be needed: under
// _txlock=immediate a ReadOnly transaction begins deferred (it does not wait for a writer), and
// nothing stops it from writing; the wrapper's PRAGMA query_only is what refuses the write.
func TestModerncBeginsAReadOnlyTransactionDeferredAndLetsItWriteWhichIsWhyThePoolSetsQueryOnly(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "raw.db")
	c, err := msqlite.NewConnector("file:" + path + "?_txlock=immediate&_busy_timeout=2000&_journal_mode=WAL")
	if err != nil {
		t.Fatal(err)
	}
	raw := sql.OpenDB(c)
	defer raw.Close()
	if _, err := raw.ExecContext(ctx, `CREATE TABLE t (n INTEGER) STRICT`); err != nil {
		t.Fatal(err)
	}
	writer, err := raw.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.ExecContext(ctx, `INSERT INTO t VALUES (1)`); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	ro, err := raw.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil || time.Since(start) > time.Second {
		t.Fatalf("a ReadOnly BEGIN beside a writer: %v after %v; want a deferred BEGIN that does not wait", err, time.Since(start))
	}
	var n int
	ro.QueryRowContext(ctx, `SELECT count(*) FROM t`).Scan(&n)
	writer.Commit()
	ro.Rollback()
	ro2, _ := raw.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if _, err := ro2.ExecContext(ctx, `INSERT INTO t VALUES (2)`); err != nil {
		t.Fatalf("modernc refused a write in a ReadOnly transaction (%v): the pool's query_only would no longer be what refuses it", err)
	}
	ro2.Rollback()
}

func TestABoolAnIntAFloatAndBytesBindAndReadAsSQLiteStoresThem(t *testing.T) {
	t.Parallel()
	db := open(t)
	type row struct {
		B bool
		I int
		F float64
		X []byte
		S bites.Opt[string]
	}
	q := NewQuery[row](`SELECT $1 AS b, $2 AS i, $3 AS f, $4 AS x, $5 AS s`)
	got, err := q.One(ctx, db, true, 7, 1.5, []byte{1, 2}, bites.Some("s"))
	if err != nil || !got.B || got.I != 7 || got.F != 1.5 || len(got.X) != 2 || got.S.Or("") != "s" {
		t.Fatalf("One = %+v, %v", got, err)
	}
}

func TestATimeArgumentIsBoundAsUTCTextToTheMillisecondAndAnOptTimeToo(t *testing.T) {
	t.Parallel()
	db := open(t)
	at := time.Date(2026, 12, 6, 10, 11, 12, 123999999, time.FixedZone("WIB", 7*3600))
	q := NewQuery[string](`SELECT $1`)
	for _, arg := range []any{at, bites.Some(at)} {
		got, err := q.One(ctx, db, arg)
		if err != nil || got != "2026-12-06T03:11:12.123Z" {
			t.Errorf("%T bound as %q, %v; want 2026-12-06T03:11:12.123Z", arg, got, err)
		}
	}
	null := NewQuery[int64](`SELECT $1 IS NULL`)
	if isNull, err := null.One(ctx, db, bites.Opt[time.Time]{}); err != nil || isNull != 1 {
		t.Errorf("an absent Opt[time.Time] = %d, %v; want NULL", isNull, err)
	}
	id := uuid.NewV7()
	if got, err := q.One(ctx, db, id); err != nil || got != id.String() {
		t.Errorf("a uuid.UUID bound as %q, %v; want its text", got, err)
	}
	ulid := bites.NewULID(ctx)
	if got, err := q.One(ctx, db, ulid); err != nil || got != uuid.UUID(ulid).String() {
		t.Errorf("a bites.ULID bound as %q, %v; want what its driver.Valuer gives, a uuid's text", got, err)
	}
}

func TestATimeIsReadFromItsStoredFormRFC3339AndSQLitesOwnTextAsUTC(t *testing.T) {
	t.Parallel()
	want := time.Date(2026, 12, 6, 3, 11, 12, 123000000, time.UTC)
	for _, s := range []string{"2026-12-06T03:11:12.123Z", "2026-12-06T10:11:12.123+07:00", "2026-12-06 03:11:12.123", "2026-12-06T03:11:12.123"} {
		got, err := readTime(s)
		if err != nil || !got.Equal(want) || got.Location() != time.UTC {
			t.Errorf("readTime(%q) = %v, %v; want %v in UTC", s, got, err, want)
		}
	}
	if got, err := readTime("2026-12-06"); err != nil || !got.Equal(time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("a date = %v, %v; want its midnight in UTC", got, err)
	}
	_, err := readTime("yesterday")
	mustContain(t, err, `the text "yesterday" is not a time`, "strftime('%Y-%m-%dT%H:%M:%fZ','now')")
	db := open(t)
	type stamp struct{ At time.Time }
	q := NewQuery[stamp](`SELECT $1 AS at`)
	_, err = q.One(ctx, db, int64(5))
	mustContain(t, err, `the column "at" cannot be read into stamp.At (time.Time)`, "a time is stored as text")
}

func TestADescribeThroughAConnectionAnswersTheColumnsOfAStatementWithoutRunningIt(t *testing.T) {
	t.Parallel()
	db := open(t)
	c, err := db.rdb.Conn(ctx) // a reader, where Check describes
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	cols, problem, err := describe(ctx, c, `DELETE FROM users RETURNING id, email, length(name) AS n`)
	if err != nil || problem != "" || len(cols) != 3 || cols[1].table != "users" || cols[1].declType != "TEXT" || cols[2].table != "" {
		t.Fatalf("describe = %+v, %q, %v", cols, problem, err)
	}
	mustInsertUser(t, db, "kept@x", "K")
	if n, _ := countUsers.One(ctx, db); n != 1 {
		t.Fatal("describing a DELETE ran it")
	}
	_, problem, _ = describe(ctx, c, `SELECT nope FROM users`)
	if !strings.Contains(problem, "no such column: nope") || strings.Contains(problem, "(1)") {
		t.Fatalf("problem = %q; want SQLite's words alone", problem)
	}
}

type ownOpt[T any] struct {
	Value T
	Valid bool
}

type Opt[T any] struct{ ownOpt[T] }

func (o Opt[T]) Get() (T, bool) { return o.Value, o.Valid }
func (o Opt[T]) IsSet() bool    { return o.Valid }
func (o *Opt[T]) Set(v T)       { o.Value, o.Valid = v, true }

func TestOnlyBitesOptIsReadAsAnOptionalColumn(t *testing.T) {
	if isOpt(reflect.TypeFor[Opt[int]]()) || !isOpt(reflect.TypeFor[bites.Opt[int]]()) {
		t.Fatal("a type of the application named Opt is read as bites.Opt, or bites.Opt is not")
	}
}

func TestAPointerIsBoundAsItsValueAndANilPointerAsNull(t *testing.T) {
	t.Parallel()
	db := open(t)
	at := time.Date(2026, 1, 2, 3, 4, 5, 678_900_000, time.FixedZone("wib", 7*3600))
	var stored string
	if err := db.QueryRowContext(ctx, `SELECT $1`, &at).Scan(&stored); err != nil || stored != "2026-01-01T20:04:05.678Z" {
		t.Errorf("*time.Time is bound as %q, %v; want the stored form of a time", stored, err)
	}
	for _, nilPointer := range []any{(*time.Time)(nil), (*bites.Date)(nil), (*int)(nil)} {
		var null bool
		if err := db.QueryRowContext(ctx, `SELECT $1 IS NULL`, nilPointer).Scan(&null); err != nil || !null {
			t.Errorf("%T(nil): %v, %v; want NULL", nilPointer, null, err)
		}
	}
}

func TestADuplicateRowidIsAUniqueViolation(t *testing.T) {
	t.Parallel()
	db := open(t)
	if _, err := db.ExecContext(ctx, `CREATE TABLE bare (x INTEGER) STRICT; INSERT INTO bare (rowid, x) VALUES (1, 1)`); err != nil {
		t.Fatal(err)
	}
	var insert *Statement
	withOnly(t, nil, func() { insert = NewStatement(`INSERT INTO bare (rowid, x) VALUES ($1, 2)`) })
	_, err := insert.Exec(ctx, db, 1)
	var ce *ConstraintError
	if !errors.As(err, &ce) || ce.Kind != KindUnique || !strings.Contains(err.Error(), "bare") {
		t.Fatalf("err = %v; want a unique violation, a 409", err)
	}
}

func TestATimeOutsideTheYearsAStoredTimeHoldsIsRefusedAndNothingIsStored(t *testing.T) {
	t.Parallel()
	db := open(t)
	u := mustInsertUser(t, db, "never@x", "N")
	for _, at := range []time.Time{time.Date(12026, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(-1, 1, 1, 0, 0, 0, 0, time.UTC)} {
		_, err := orders.Insert(ctx, db, OrderRow{UserID: u.ID, CreatedAt: at})
		mustContain(t, err, "outside the years 0000 to 9999", "9999-12-31T23:59:59.999Z")
		_, err = db.ExecContext(ctx, `SELECT $1`, &at)
		mustContain(t, err, "outside the years")
	}
	var n int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM orders`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d rows were stored, %v", n, err)
	}
	last := time.Date(9999, 12, 31, 23, 59, 59, 999_999_999, time.UTC)
	if o, err := orders.Insert(ctx, db, OrderRow{UserID: u.ID, CreatedAt: last}); err != nil || o.CreatedAt != last.Truncate(time.Millisecond) {
		t.Fatalf("the last time of the year 9999: %v, %v", o.CreatedAt, err)
	}
}
