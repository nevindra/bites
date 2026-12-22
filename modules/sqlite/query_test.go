package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	msqlite "modernc.org/sqlite"
)

func TestOneReadsTheRowIntoTheStructByTheSnakeCaseOfEachField(t *testing.T) {
	t.Parallel()
	db := open(t)
	in := mustInsertUser(t, db, "ana@example.com", "Ana")
	got, err := findUser.One(ctx, db, in.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != in.ID || got.Email != "ana@example.com" || got.Name != "Ana" || got.CreatedAt.IsZero() || got.Age.IsSet() || got.CreatedAt.Location() != time.UTC {
		t.Fatalf("One = %+v", got)
	}
}

func TestOneWithNoRowIsErrNotFoundAndAnswers404WithoutTheSQL(t *testing.T) {
	t.Parallel()
	db := open(t)
	_, err := findUser.One(ctx, db, int64(-1))
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v; want ErrNotFound", err)
	}
	mustContain(t, err, "main_test.go:", "sqlite.NewQuery[sqlite.User]", "SELECT id, email")
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	app.Public().Get("/users/{id}", func(ctx context.Context, in struct {
		ID int64 `path:"id"`
	}) (User, error) {
		return findUser.One(ctx, db, in.ID)
	})
	r := bitetest.New(t, app).Get("/users/12345")
	if r.Status != 404 || !strings.Contains(r.Text(), `"detail":"not found"`) || strings.Contains(r.Text(), "SELECT") {
		t.Fatalf("answer %d %s; want a 404 problem+json without the SQL", r.Status, r.Text())
	}
}

func TestOneWithMoreThanOneRowIsAnErrorAndNotTheFirstRow(t *testing.T) {
	t.Parallel()
	db := open(t)
	mustInsertUser(t, db, "a@x", "Twin")
	mustInsertUser(t, db, "b@x", "Twin")
	u, err := usersNamed.One(ctx, db, "Twin")
	mustContain(t, err, "more than one row", "read the rows with All")
	if u.ID != 0 {
		t.Fatalf("One returned a row with the error: %+v", u)
	}
}

func TestAllReturnsEveryRowInOrderAndAnEmptySliceForNone(t *testing.T) {
	t.Parallel()
	db := open(t)
	none, err := usersNamed.All(ctx, db, "Nobody")
	if err != nil || none == nil || len(none) != 0 {
		t.Fatalf("All = %v, %v; want an empty non-nil slice", none, err)
	}
	a := mustInsertUser(t, db, "1@x", "Same")
	b := mustInsertUser(t, db, "2@x", "Same")
	all, err := usersNamed.All(ctx, db, "Same")
	if err != nil || len(all) != 2 || all[0].ID != a.ID || all[1].ID != b.ID {
		t.Fatalf("All = %+v, %v", all, err)
	}
}

var (
	newestCreated = NewQuery[time.Time](`SELECT created_at FROM users ORDER BY id DESC LIMIT 1`)
	clockNow      = NewQuery[time.Time](`SELECT datetime('now')`)
)

func TestAScalarQueryReadsItsOneColumnAndATimeFromSQLitesOwnText(t *testing.T) {
	t.Parallel()
	db := open(t)
	mustInsertUser(t, db, "s@x", "S")
	n, err := countUsers.One(ctx, db)
	if err != nil || n != 1 {
		t.Fatalf("count = %d, %v", n, err)
	}
	created, err := newestCreated.One(ctx, db)
	if err != nil || time.Since(created) > time.Minute || created.Location() != time.UTC {
		t.Fatalf("created_at = %v, %v; want the time SQLite's default wrote, in UTC", created, err)
	}
	now, err := clockNow.One(ctx, db)
	if err != nil || time.Since(now) > time.Minute || time.Until(now) > time.Minute {
		t.Fatalf("datetime('now') = %v, %v; want the time read as UTC", now, err)
	}
}

type userNoAge struct {
	ID    int64
	Email string
}

type userWithNickname struct {
	ID       int64
	Email    string
	Nickname string
}

type userAgeText struct {
	ID  int64
	Age int
}

func TestAColumnTheTypeHasNoFieldForIsAnErrorNamingTheDeclarationTheColumnAndTheType(t *testing.T) {
	t.Parallel()
	db := open(t)
	q := NewQuery[userNoAge](`SELECT id, email, age FROM users`)
	mustInsertUser(t, db, "c@x", "C")
	_, err := q.All(ctx, db)
	mustContain(t, err, "query_test.go:", `answers the column "age"`, "sqlite.userNoAge has no field", `db:"age"`)
}

func TestAFieldNoColumnFillsIsAnErrorNamingTheField(t *testing.T) {
	t.Parallel()
	db := open(t)
	q := NewQuery[userWithNickname](`SELECT id, email FROM users`)
	mustInsertUser(t, db, "d@x", "D")
	_, err := q.All(ctx, db)
	mustContain(t, err, `answers no column "nickname" for userWithNickname.Nickname`, `db:"-"`)
}

func TestAColumnThatCannotBeReadIntoItsFieldNamesTheColumnAndTheField(t *testing.T) {
	t.Parallel()
	db := open(t)
	mustInsertUser(t, db, "e@x", "E") // age is NULL
	q := NewQuery[userAgeText](`SELECT id, age FROM users WHERE email = 'e@x'`)
	_, err := q.One(ctx, db)
	mustContain(t, err, `the column "age" cannot be read into userAgeText.Age (int)`, "bites.Opt")
	q2 := NewQuery[userAgeText](`SELECT id, name AS age FROM users WHERE email = 'e@x'`)
	_, err = q2.One(ctx, db)
	mustContain(t, err, `the column "age" cannot be read into userAgeText.Age (int)`, "cast the column")
}

func TestAnOptFieldIsAbsentForNullAndAnOptArgumentIsNullWhenAbsent(t *testing.T) {
	t.Parallel()
	db := open(t)
	young, err := users.Insert(ctx, db, User{Email: "y@x", Name: "Young", Age: bites.Some(20)})
	if err != nil {
		t.Fatal(err)
	}
	mustInsertUser(t, db, "n@x", "NoAge")
	if a, ok := young.Age.Get(); !ok || a != 20 {
		t.Fatalf("Age = %v; want 20", young.Age)
	}
	only20, err := usersByAge.All(ctx, db, bites.Some(20))
	if err != nil || len(only20) != 1 || only20[0].ID != young.ID {
		t.Fatalf("by age 20 = %+v, %v", only20, err)
	}
	every, err := usersByAge.All(ctx, db, bites.Opt[int]{})
	if err != nil || len(every) != 2 || every[1].Age.IsSet() {
		t.Fatalf("an absent filter read %+v, %v; want every row, the second with no age", every, err)
	}
}

func TestTheNumberOfArgumentsIsCheckedAgainstThePlaceholdersBeforeSendingSinceSQLiteDropsAnExtraOne(t *testing.T) {
	t.Parallel()
	db := open(t)
	_, err := findUser.One(ctx, db)
	mustContain(t, err, "takes 1 arguments ($1 to $1) and was given 0")
	_, err = findUser.One(ctx, db, int64(1), int64(2))
	mustContain(t, err, "takes 1 arguments ($1 to $1) and was given 2")
	_, err = renameAll.Exec(ctx, db, "x")
	mustContain(t, err, "takes 2 arguments", "was given 1")
	_, err = findUser.One(ctx, nil, int64(1))
	mustContain(t, err, "the DB is nil")
}

func TestExecOneAnswersNotFoundForNoRowAndRefusesAStatementThatChangedManyRows(t *testing.T) {
	t.Parallel()
	db := open(t)
	if err := deleteUser.ExecOne(ctx, db, int64(-1)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ExecOne of no row = %v; want ErrNotFound", err)
	}
	u := mustInsertUser(t, db, "one@x", "One")
	if err := deleteUser.ExecOne(ctx, db, u.ID); err != nil {
		t.Fatal(err)
	}
	mustInsertUser(t, db, "m1@x", "Many")
	mustInsertUser(t, db, "m2@x", "Many")
	err := WithTx(ctx, db, TxOptions{}, func(tx Tx) error { return renameAll.ExecOne(ctx, tx, "Renamed", "Many") })
	mustContain(t, err, "changed 2 rows", "ExecOne is for a statement that changes one")
	if n, _ := usersNamed.All(ctx, db, "Many"); len(n) != 2 {
		t.Fatalf("the change was not rolled back with the transaction: %d rows still named Many", len(n))
	}
	n, err := renameAll.Exec(ctx, db, "Renamed", "Many")
	if err != nil || n != 2 {
		t.Fatalf("Exec = %d, %v; want 2", n, err)
	}
}

func TestADeclarationRunOnARawSQLDBIsRefused(t *testing.T) {
	t.Parallel()
	c, err := msqlite.NewConnector("file:" + filepath.Join(t.TempDir(), "raw.db"))
	if err != nil {
		t.Fatal(err)
	}
	raw := sql.OpenDB(c)
	defer raw.Close()
	const want = "a *sql.DB is not a DB of this module"
	for name, db := range map[string]DB{"the *sql.DB": raw, "observed": Observe(raw, func(context.Context, Event) {})} {
		_, err := countUsers.One(ctx, db)
		mustContain(t, err, want, "give the *sqlite.Pool")
		_, err = users.Insert(ctx, db, User{Email: name})
		mustContain(t, err, want)
		mustContain(t, users.Delete(ctx, db, 1), want)
		_, err = deleteUser.Exec(ctx, db, 1)
		mustContain(t, err, want)
	}
}
