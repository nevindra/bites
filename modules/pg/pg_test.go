package pg

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgconn/ctxwatch"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
)

var ctx = context.Background()

// The tests run in a schema of their own process, made by TestMain and dropped at the end, and
// reach it through the pool's search_path, so the declarations below name the tables unqualified
// as an application does, and a run with -race beside a run without does not meet it.
var (
	pool   *pgxpool.Pool
	schema = fmt.Sprintf("pgtest_%d", os.Getpid())
	noDB   string
)

const tables = `
CREATE TABLE users (
	id         bigserial PRIMARY KEY,
	email      text NOT NULL,
	name       text NOT NULL,
	age        integer,
	created_at timestamptz NOT NULL DEFAULT now(),
	CONSTRAINT users_email_key UNIQUE (email)
);
CREATE TABLE orders (
	id         bigserial PRIMARY KEY,
	user_id    bigint NOT NULL REFERENCES users (id),
	total      bigint NOT NULL CONSTRAINT orders_total_check CHECK (total >= 0),
	note       text,
	created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX orders_user_created ON orders (user_id, created_at, id);
CREATE TABLE accounts (
	id      bigint PRIMARY KEY,
	balance bigint NOT NULL
);
CREATE TABLE notes (
	id   uuid PRIMARY KEY,
	body text NOT NULL
);
CREATE TABLE ledger (
	id     bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	amount bigint NOT NULL
);
CREATE TABLE stamps (
	id   bigint PRIMARY KEY,
	at   timestamptz NOT NULL,
	wall timestamp NOT NULL,
	day  date NOT NULL
);
`

func TestMain(m *testing.M) {
	u := os.Getenv("BITES_PG_URL")
	if u == "" {
		if os.Getenv("CI") != "" {
			fmt.Fprintln(os.Stderr, "CI is set, so a missing BITES_PG_URL is a failure and not a skip")
			os.Exit(1)
		}
		noDB = "BITES_PG_URL names no Postgres, so this test that needs one is skipped; for example BITES_PG_URL=postgres://postgres:pg@127.0.0.1:55433/postgres"
		os.Exit(m.Run())
	}
	admin, err := pgxpool.New(ctx, u)
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	if _, err := admin.Exec(ctx, `DROP SCHEMA IF EXISTS `+schema+` CASCADE; CREATE SCHEMA `+schema+`; SET search_path = `+schema+`;`+tables); err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	cfg, _ := pgxpool.ParseConfig(u)
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err = pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	code := m.Run()
	pool.Close()
	admin.Exec(ctx, `DROP SCHEMA IF EXISTS `+schema+` CASCADE`)
	admin.Close()
	os.Exit(code)
}

// begin is the test's own transaction, rolled back when it ends (pgtest.Begin, which cannot be
// imported here without a cycle).
func begin(t *testing.T) DB {
	t.Helper()
	if noDB != "" {
		t.Skip(noDB)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tx.Rollback(context.Background()) })
	return tx
}

type User struct {
	ID        int64 `db:",default"`
	Email     string
	Name      string
	Age       bites.Opt[int]
	CreatedAt time.Time `db:",default"`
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

type LedgerRow struct {
	ID     int64 `db:",default"`
	Amount int64
}

// untaggedLedgerRow forgets to tag the identity column, so Insert would write the id.
type untaggedLedgerRow struct {
	ID     int64
	Amount int64
}

var (
	ledger   = NewTable[LedgerRow]("ledger")
	users    = NewTable[User]("users")
	orders   = NewTable[OrderRow]("orders")
	accounts = NewTable[Account]("accounts")

	findUser     = NewQuery[User](`SELECT id, email, name, age, created_at FROM users WHERE id = $1`)
	usersNamed   = NewQuery[User](`SELECT id, email, name, age, created_at FROM users WHERE name = $1 ORDER BY id`)
	countUsers   = NewQuery[int64](`SELECT count(*) FROM users`)
	usersByAge   = NewQuery[User](`SELECT id, email, name, age, created_at FROM users WHERE ($1::int IS NULL OR age = $1) ORDER BY id`)
	lockAccount  = NewQuery[Account](`SELECT id, balance FROM accounts WHERE id = $1 FOR UPDATE`)
	lockNowait   = NewQuery[Account](`SELECT id, balance FROM accounts WHERE id = $1 FOR UPDATE NOWAIT`)
	deleteUser   = NewStatement(`DELETE FROM users WHERE id = $1`)
	renameAll    = NewStatement(`UPDATE users SET name = $1 WHERE name = $2`)
	serializeErr = NewStatement(`DO $$ BEGIN RAISE EXCEPTION 'busy' USING ERRCODE = '40001'; END $$`)
	ordersOf     = NewFeed[OrderRow](`SELECT id, user_id, total, note, created_at FROM orders WHERE user_id = $1`, Desc("created_at", "id"))
	ordersByID   = NewPage[OrderRow](`SELECT id, user_id, total, note, created_at FROM orders WHERE user_id = $1`, Asc("id"))
)

func mustInsertUser(t *testing.T, db DB, email, name string) User {
	t.Helper()
	u, err := users.Insert(ctx, db, User{Email: email, Name: name})
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func mustContain(t *testing.T, err error, parts ...string) {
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

// ---- reading

func TestOneReadsTheRowIntoTheStructByTheSnakeCaseOfEachField(t *testing.T) {
	t.Parallel()
	db := begin(t)
	in := mustInsertUser(t, db, "ana@example.com", "Ana")
	got, err := findUser.One(ctx, db, in.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != in.ID || got.Email != "ana@example.com" || got.Name != "Ana" || got.CreatedAt.IsZero() || got.Age.IsSet() {
		t.Fatalf("One = %+v", got)
	}
}

func TestOneWithNoRowIsErrNotFoundAndAnswers404WithoutTheSQL(t *testing.T) {
	t.Parallel()
	db := begin(t)
	_, err := findUser.One(ctx, db, int64(-1))
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v; want ErrNotFound", err)
	}
	mustContain(t, err, "pg_test.go:", "pg.NewQuery[pg.User]", "SELECT id, email")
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
	db := begin(t)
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
	db := begin(t)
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

func TestAScalarQueryReadsItsOneColumn(t *testing.T) {
	t.Parallel()
	db := begin(t)
	mustInsertUser(t, db, "s@x", "S")
	n, err := countUsers.One(ctx, db)
	if err != nil || n < 1 {
		t.Fatalf("count = %d, %v", n, err)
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
	db := begin(t)
	q := NewQuery[userNoAge](`SELECT id, email, age FROM users`)
	mustInsertUser(t, db, "c@x", "C")
	_, err := q.All(ctx, db)
	mustContain(t, err, "pg_test.go:", `answers the column "age"`, "pg.userNoAge has no field", `db:"age"`)
}

func TestAFieldNoColumnFillsIsAnErrorNamingTheField(t *testing.T) {
	db := begin(t)
	q := NewQuery[userWithNickname](`SELECT id, email FROM users`)
	mustInsertUser(t, db, "d@x", "D")
	_, err := q.All(ctx, db)
	mustContain(t, err, `answers no column "nickname" for userWithNickname.Nickname`, `db:"-"`)
}

func TestAColumnThatCannotBeReadIntoItsFieldNamesTheColumnAndTheField(t *testing.T) {
	db := begin(t)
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
	db := begin(t)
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
	if err != nil || len(every) < 2 {
		t.Fatalf("an absent filter read %d rows, %v; want every row", len(every), err)
	}
}

func TestTheNumberOfArgumentsIsCheckedAgainstThePlaceholdersBeforeSending(t *testing.T) {
	t.Parallel()
	db := begin(t)
	_, err := findUser.One(ctx, db)
	mustContain(t, err, "takes 1 arguments ($1 to $1) and was given 0")
	_, err = renameAll.Exec(ctx, db, "x")
	mustContain(t, err, "takes 2 arguments", "was given 1")
}

func TestReadSQLFindsPlaceholdersAndLocksOnlyOutsideLiteralsQuotedNamesAndComments(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		sql     string
		params  int
		lock    string
		problem string
	}{
		{`SELECT $1, $2::int`, 2, "", ""},
		{`SELECT '$3', "$4", $1 -- $5`, 1, "", ""},
		{`SELECT /* $9 /* nested $8 */ still */ $2`, 2, "", ""},
		{`SELECT $tag$ $7 FOR UPDATE $tag$, $$ $6 $$, $1`, 1, "", ""},
		{`SELECT E'it\'s $4', 'it''s $5', a$1 FROM t`, 0, "", ""},
		{`SELECT * FROM t WHERE id = $1 FOR UPDATE`, 1, "FOR UPDATE", ""},
		{`SELECT * FROM t for no key update skip locked`, 0, "FOR NO KEY UPDATE", ""},
		{`SELECT * FROM t FOR KEY SHARE NOWAIT`, 0, "FOR KEY SHARE", ""},
		{`SELECT * FROM t FOR SHARE`, 0, "FOR SHARE", ""},
		{`SELECT 'for update' -- FOR UPDATE`, 0, "", ""},
		{`SELECT substring(name FOR 3) FROM t`, 0, "", ""},
		{`SELECT 'open`, 0, "", "a string literal ' is never closed"},
		{`SELECT "open`, 0, "", `a quoted name " is never closed`},
		{`SELECT /* open`, 0, "", "a /* comment is never closed"},
		{`SELECT $x$ open`, 0, "", "a dollar-quoted string $x$ is never closed"},
	} {
		f := readSQL(c.sql)
		if f.params != c.params || f.lock != c.lock || f.problem != c.problem {
			t.Errorf("readSQL(%q) = %+v; want params %d, lock %q, problem %q", c.sql, f, c.params, c.lock, c.problem)
		}
	}
}

func TestARowLockOutsideATransactionIsRefusedWithTheAdvice(t *testing.T) {
	if noDB != "" {
		t.Skip(noDB)
	}
	t.Parallel()
	_, err := lockAccount.One(ctx, pool, int64(1))
	mustContain(t, err, "takes a row lock (FOR UPDATE)", "run it inside pg.WithTx")
	db := begin(t)
	if _, err := accounts.Insert(ctx, db, Account{ID: 1, Balance: 10}); err != nil {
		t.Fatal(err)
	}
	if _, err := lockAccount.One(ctx, db, int64(1)); err != nil {
		t.Fatalf("a lock inside a transaction: %v", err)
	}
}

// ---- writing

func TestInsertLeavesOutAZeroDefaultFieldAndReturnsTheStoredRow(t *testing.T) {
	t.Parallel()
	db := begin(t)
	u := mustInsertUser(t, db, "i@x", "I")
	if u.ID == 0 || u.CreatedAt.IsZero() {
		t.Fatalf("Insert returned %+v; want the id and created_at the database gave", u)
	}
	at := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	v, err := users.Insert(ctx, db, User{ID: 777777, Email: "j@x", Name: "J", CreatedAt: at})
	if err != nil {
		t.Fatal(err)
	}
	if v.ID != 777777 || !v.CreatedAt.Equal(at) {
		t.Fatalf("a set default field was not written: %+v", v)
	}
}

func TestDeleteRemovesTheRowOfTheKeyAndAMissingRowIsErrNotFound(t *testing.T) {
	t.Parallel()
	db := begin(t)
	u := mustInsertUser(t, db, "gone@x", "Gone")
	if err := users.Delete(ctx, db, u.ID); err != nil {
		t.Fatalf("Delete of a row = %v; want nil", err)
	}
	if _, err := findUser.One(ctx, db, u.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("One after Delete = %v; want ErrNotFound", err)
	}
	err := users.Delete(ctx, db, u.ID)
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("a second Delete = %v; want ErrNotFound", err)
	}
	mustContain(t, err, "pg_test.go:", "pg.NewTable[pg.User]", ".Delete")
}

func TestDeleteWithTheWrongNumberOfKeyValuesOrNoDBSaysWhatToGive(t *testing.T) {
	t.Parallel()
	db := begin(t)
	mustContain(t, users.Delete(ctx, db), "0 key value(s) given", "(id)", "give one value for each")
	mustContain(t, users.Delete(ctx, db, 1, 2), "2 key value(s) given", "(id)")
	mustContain(t, users.Delete(ctx, nil, 1), "the DB is nil")
}

func TestUpdateWritesEveryFieldButTheKeyAndAMissingRowIsErrNotFound(t *testing.T) {
	t.Parallel()
	db := begin(t)
	u := mustInsertUser(t, db, "u@x", "Before")
	created := u.CreatedAt
	u.Name, u.Age, u.CreatedAt = "After", bites.Some(31), time.Time{}
	got, err := users.Update(ctx, db, u)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "After" || got.Age.Or(0) != 31 || !got.CreatedAt.Equal(created) {
		t.Fatalf("Update = %+v; want the new name and age, and created_at kept", got)
	}
	_, err = users.Update(ctx, db, User{ID: -5, Email: "z@x", Name: "Z"})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("Update of a missing row = %v; want ErrNotFound", err)
	}
	n, err := deleteUser.Exec(ctx, db, u.ID)
	if err != nil || n != 1 {
		t.Fatalf("Exec = %d, %v; want 1 row", n, err)
	}
}

// ADR 0099 (ExecOne): a statement that must change one row answers 404 for none and refuses many.
func TestExecOneAnswersNotFoundForNoRowAndRefusesAStatementThatChangedManyRowsRollingItBackInATx(t *testing.T) {
	t.Parallel()
	db := begin(t)
	u := mustInsertUser(t, db, "execone@x", "E")
	if err := deleteUser.ExecOne(ctx, db, u.ID); err != nil {
		t.Fatalf("ExecOne of a row that exists = %v; want nil", err)
	}
	err := deleteUser.ExecOne(ctx, db, u.ID)
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("ExecOne of a row that is gone = %v; want ErrNotFound", err)
	}
	mustContain(t, err, "pg_test.go:", "pg.NewStatement", "no row was changed")
	var hs bites.HasStatus
	if !errors.As(err, &hs) || hs.HTTPError().Status != 404 {
		t.Fatalf("error %v states no 404 answer", err)
	}
	mustInsertUser(t, db, "execone-a@x", "many")
	mustInsertUser(t, db, "execone-b@x", "many")
	err = WithTx(ctx, db, TxOptions{}, func(tx Tx) error { return renameAll.ExecOne(ctx, tx, "renamed", "many") })
	mustContain(t, err, "pg.NewStatement", "changed 2 rows", "ExecOne is for a statement that changes one", "rolls the change back")
	if n, err := countUsers.One(ctx, db); err != nil || n < 2 {
		t.Fatalf("users = %d, %v", n, err)
	}
	var left int64
	if err := db.QueryRow(ctx, `SELECT count(*) FROM users WHERE name = 'many'`).Scan(&left); err != nil || left != 2 {
		t.Fatalf("after the refused statement inside Tx %d rows are still named many (%v); want both, since Tx rolled it back", left, err)
	}
}

// newWriteApp is an app whose routes write through db, as an application's would.
func newWriteApp(db DB) *bites.App {
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

	g := app.Public().Group("/api")
	conflicts := []bites.RouteOption{bites.ErrorStatus[Violation](409), bites.ErrorStatus[Violation](422)}
	g.Post("/users", func(ctx context.Context, in struct{ Body User }) (bites.Created[User], error) {
		var out User
		err := WithTx(ctx, db, TxOptions{}, func(tx Tx) error {
			var err error
			out, err = users.Insert(ctx, tx, in.Body)
			return err
		})
		return bites.Created[User]{Body: out, Location: "/users/1"}, err
	}, conflicts...)
	g.Post("/orders", func(ctx context.Context, in struct{ Body OrderRow }) (bites.Created[OrderRow], error) {
		var out OrderRow
		err := WithTx(ctx, db, TxOptions{}, func(tx Tx) error {
			var err error
			out, err = orders.Insert(ctx, tx, in.Body)
			return err
		})
		return bites.Created[OrderRow]{Body: out, Location: "/orders/1"}, err
	}, conflicts...)
	return app
}

func TestADuplicateIsA409AndAMissingReferredRowA422CarryingTheConstraintAndColumnsAndNoValues(t *testing.T) {
	t.Parallel()
	db := begin(t)
	srv := bitetest.New(t, newWriteApp(db))
	if r := srv.Post("/api/users", User{Email: "dup@secret.example", Name: "A"}); r.Status != 201 {
		t.Fatalf("first insert: %d %s", r.Status, r.Text())
	}
	r := srv.Post("/api/users", User{Email: "dup@secret.example", Name: "B"})
	if r.Status != 409 || !strings.Contains(r.Text(), `"constraint":"users_email_key"`) || !strings.Contains(r.Text(), `"columns":["email"]`) || strings.Contains(r.Text(), "secret") {
		t.Fatalf("duplicate: %d %s; want a 409 naming users_email_key and email, without the value", r.Status, r.Text())
	}
	r = srv.Post("/api/orders", OrderRow{UserID: 999999, Total: 1})
	if r.Status != 422 || !strings.Contains(r.Text(), `"constraint":"orders_user_id_fkey"`) || !strings.Contains(r.Text(), `"columns":["user_id"]`) || strings.Contains(r.Text(), "999999") {
		t.Fatalf("missing user: %d %s; want a 422 naming orders_user_id_fkey", r.Status, r.Text())
	}
	_, err := users.Insert(ctx, pool, User{Email: "dup2@x", Name: "C"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Exec(context.Background(), `DELETE FROM users WHERE email = 'dup2@x'`) })
	_, err = users.Insert(ctx, pool, User{Email: "dup2@x", Name: "D"})
	var ce *ConstraintError
	if !errors.As(err, &ce) || ce.Kind != KindUnique || ce.Table != "users" || ce.Constraint != "users_email_key" || len(ce.Columns) != 1 || ce.Columns[0] != "email" {
		t.Fatalf("errors.As = %+v from %v", ce, err)
	}
	mustContain(t, err, "unique violation of users_email_key on users (email)", `pg.NewTable[pg.User]("users").Insert`)
}

func TestADeleteOfAReferredRowIsA409AndNotNullOrCheckIsA500(t *testing.T) {
	t.Parallel()
	db := begin(t)
	u := mustInsertUser(t, db, "ref@x", "R")
	if _, err := orders.Insert(ctx, db, OrderRow{UserID: u.ID, Total: 5}); err != nil {
		t.Fatal(err)
	}
	var ce *ConstraintError
	err := WithTx(ctx, db, TxOptions{}, func(tx Tx) error { _, err := deleteUser.Exec(ctx, tx, u.ID); return err })
	if !errors.As(err, &ce) || ce.Kind != KindReferenced {
		t.Fatalf("delete of a referred user = %v; want KindReferenced", err)
	}
	if se := statusOf(err); se == nil || se.Status != 409 {
		t.Fatalf("status %v; want 409", se)
	}
	err = WithTx(ctx, db, TxOptions{}, func(tx Tx) error { _, err := orders.Insert(ctx, tx, OrderRow{UserID: u.ID, Total: -1}); return err })
	if !errors.As(err, &ce) || ce.Kind != KindCheck || ce.Constraint != "orders_total_check" {
		t.Fatalf("a negative total = %v; want KindCheck", err)
	}
	if se := statusOf(err); se != nil {
		t.Fatalf("a check violation carries the status %d; want none, a 500", se.Status)
	}
	nullName := NewStatement(`INSERT INTO users (email, name) VALUES ($1, NULL)`)
	err = WithTx(ctx, db, TxOptions{}, func(tx Tx) error { _, err := nullName.Exec(ctx, tx, "nn@x"); return err })
	if !errors.As(err, &ce) || ce.Kind != KindNotNull || ce.Constraint != "name" || statusOf(err) != nil {
		t.Fatalf("a NULL name = %v; want KindNotNull with no status", err)
	}
}

// statusOf is the status error the app would answer err with, as the core finds it.
func statusOf(err error) *bites.StatusError {
	var se *bites.StatusError
	if errors.As(err, &se) {
		return se
	}
	return nil
}

// ---- transactions

func TestTxCommitsWhenTheFunctionReturnsNilAndRollsBackOnAnErrorOrAPanic(t *testing.T) {
	if noDB != "" {
		t.Skip(noDB)
	}
	t.Parallel()
	email := func(s string) string { return s + strconv.Itoa(os.Getpid()) + "@tx" }
	t.Cleanup(func() { pool.Exec(context.Background(), `DELETE FROM users WHERE email LIKE '%@tx'`) })
	err := WithTx(ctx, pool, TxOptions{}, func(tx Tx) error { _, err := users.Insert(ctx, tx, User{Email: email("kept"), Name: "K"}); return err })
	if err != nil {
		t.Fatal(err)
	}
	boom := errors.New("boom")
	err = WithTx(ctx, pool, TxOptions{}, func(tx Tx) error {
		users.Insert(ctx, tx, User{Email: email("gone"), Name: "G"})
		return boom
	})
	if err != boom {
		t.Fatalf("Tx = %v; want fn's own error", err)
	}
	func() {
		defer func() {
			if p := recover(); p != "panicked" {
				t.Fatalf("recover = %v; want the panic to go on", p)
			}
		}()
		WithTx(ctx, pool, TxOptions{}, func(tx Tx) error {
			users.Insert(ctx, tx, User{Email: email("panic"), Name: "P"})
			panic("panicked")
		})
	}()
	cancelled, cancel := context.WithCancel(ctx)
	err = WithTx(cancelled, pool, TxOptions{}, func(tx Tx) error {
		users.Insert(cancelled, tx, User{Email: email("cancel"), Name: "C"})
		cancel()
		return context.Canceled
	})
	if err != context.Canceled {
		t.Fatalf("Tx = %v", err)
	}
	var n int
	pool.QueryRow(ctx, `SELECT count(*) FROM users WHERE email IN ($1, $2, $3, $4)`, email("kept"), email("gone"), email("panic"), email("cancel")).Scan(&n)
	if n != 1 {
		t.Fatalf("%d rows kept; want the committed one only", n)
	}
}

func TestTxInsideATransactionIsASavepointThatRollsBackAlone(t *testing.T) {
	t.Parallel()
	db := begin(t)
	outer := mustInsertUser(t, db, "outer@x", "O")
	err := WithTx(ctx, db, TxOptions{}, func(tx Tx) error {
		users.Insert(ctx, tx, User{Email: "inner@x", Name: "I"})
		_, err := users.Insert(ctx, tx, User{Email: "outer@x", Name: "dup"})
		return err
	})
	var ce *ConstraintError
	if !errors.As(err, &ce) {
		t.Fatalf("Tx = %v; want the duplicate", err)
	}
	if _, err := findUser.One(ctx, db, outer.ID); err != nil {
		t.Fatalf("the outer transaction was lost with the savepoint: %v", err)
	}
	inner, _ := usersNamed.All(ctx, db, "I")
	if len(inner) != 0 {
		t.Fatal("the savepoint's insert was kept")
	}
	err = WithTx(ctx, db, TxOptions{Isolation: Serializable}, func(tx Tx) error { return nil })
	mustContain(t, err, "a transaction inside a transaction", "pg.TxOptions{}")
	err = WithTx(ctx, db, TxOptions{}, func(tx Tx) error {
		users.Insert(ctx, tx, User{Email: "outer@x", Name: "swallowed"})
		return nil
	})
	mustContain(t, err, "the savepoint was rolled back", "return the statement's error from fn")
	if _, err := findUser.One(ctx, db, outer.ID); err != nil {
		t.Fatalf("the outer transaction was lost: %v", err)
	}
}

func TestATransactionWithOptionsIsReadOnlyAndSerializable(t *testing.T) {
	if noDB != "" {
		t.Skip(noDB)
	}
	t.Parallel()
	level := NewQuery[string](`SELECT current_setting('transaction_isolation')`)
	err := WithTx(ctx, pool, TxOptions{Isolation: Serializable, ReadOnly: true}, func(tx Tx) error {
		l, err := level.One(ctx, tx)
		if err != nil || l != "serializable" {
			t.Errorf("isolation %q, %v", l, err)
		}
		_, err = users.Insert(ctx, tx, User{Email: "ro@x", Name: "RO"})
		return err
	})
	mustContain(t, err, "read-only transaction")
}

func TestASerializationFailureAndALockNotAvailableAreErrContentionAnswering503WithRetryAfter(t *testing.T) {
	if noDB != "" {
		t.Skip(noDB)
	}
	t.Parallel()
	_, err := serializeErr.Exec(ctx, pool)
	if !errors.Is(err, ErrContention) {
		t.Fatalf("40001 = %v; want ErrContention", err)
	}
	if se := statusOf(err); se == nil || se.Status != 503 {
		t.Fatalf("status %v; want 503", se)
	}
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

	app.Public().Post("/busy", func(ctx context.Context, in struct{}) (bites.NoContent, error) {
		_, err := serializeErr.Exec(ctx, pool)
		return bites.NoContent{}, err
	})
	r := bitetest.New(t, app).Post("/busy", nil)
	if r.Status != 503 || r.Get("retry-after") != "1" {
		t.Fatalf("answer %d retry-after %q; want 503 with Retry-After 1", r.Status, r.Get("retry-after"))
	}
	id := int64(os.Getpid())
	pool.Exec(ctx, `INSERT INTO accounts VALUES ($1, 0) ON CONFLICT DO NOTHING`, id)
	t.Cleanup(func() { pool.Exec(context.Background(), `DELETE FROM accounts WHERE id = $1`, id) })
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if _, err := lockAccount.One(ctx, holder, id); err != nil {
		t.Fatal(err)
	}
	err = WithTx(ctx, pool, TxOptions{}, func(tx Tx) error { _, err := lockNowait.One(ctx, tx, id); return err })
	if !errors.Is(err, ErrContention) {
		t.Fatalf("NOWAIT on a held row = %v; want ErrContention", err)
	}
}

// A NUL or a text longer than its column is what a client sent, not a fault of the server.
func TestAValueAColumnCannotTakeIsA400(t *testing.T) {
	db := freshPool(t)
	execAll(t, db, `CREATE TABLE codes (code varchar(3) NOT NULL, meta jsonb NOT NULL)`)
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	withOnly(t, nil, func() {
		insert := NewStatement(`INSERT INTO codes (code, meta) VALUES ($1, $2)`)
		find := NewQuery[int64](`SELECT count(*) FROM codes WHERE code = $1`)
		app.Public().Post("/codes", func(ctx context.Context, in struct {
			Body struct {
				Code string
				Note string
			}
		}) (bites.NoContent, error) {
			_, err := insert.Exec(ctx, db, in.Body.Code, map[string]string{"note": in.Body.Note})
			return bites.NoContent{}, err
		})
		app.Public().Get("/codes", func(ctx context.Context, in struct {
			Code string `query:"code"`
		}) (int64, error) {
			return find.One(ctx, db, in.Code)
		})
		c := bitetest.New(t, app)
		c.Post("/codes", map[string]string{"code": "abc", "note": "fine"}).Expect(204)
		for name, r := range map[string]*bitetest.Response{
			"a NUL in the body":   c.Post("/codes", map[string]string{"code": "a\x00", "note": ""}),
			"a NUL in the query":  c.Get("/codes?code=a%00b"),
			"a NUL in jsonb":      c.Post("/codes", map[string]string{"code": "a", "note": "\x00"}),
			"longer than varchar": c.Post("/codes", map[string]string{"code": "abcd", "note": ""}),
		} {
			if r.Status != 400 || r.Get("content-type") != "application/problem+json" || !strings.Contains(r.Text(), "cannot take") {
				t.Errorf("%s: %d %s %s; want a 400 problem+json", name, r.Status, r.Get("content-type"), r.Text())
			}
		}
	})
}

// ---- pages

func TestAFeedPagesInKeysetOrderAndItsLastPageHasNoNext(t *testing.T) {
	t.Parallel()
	db := begin(t)
	u := mustInsertUser(t, db, "feed@x", "F")
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range 5 {
		// two orders share each time, so the id decides between them
		if _, err := orders.Insert(ctx, db, OrderRow{UserID: u.ID, Total: int64(i), CreatedAt: base.Add(time.Duration(i/2) * time.Hour)}); err != nil {
			t.Fatal(err)
		}
	}
	var seen []int64
	q := FeedQuery{Limit: 2}
	for page := 0; ; page++ {
		got, err := ordersOf.Fetch(ctx, db, q, u.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range got.Items {
			seen = append(seen, o.Total)
		}
		c, ok := got.Next.Get()
		if !ok {
			break
		}
		if page > 5 {
			t.Fatal("the feed never ended")
		}
		q.After = bites.Some(c)
	}
	if fmt.Sprint(seen) != "[4 3 2 1 0]" {
		t.Fatalf("read %v; want [4 3 2 1 0], newest first with the id deciding a tie", seen)
	}
}

func TestATamperedCursorIsA400AndNeverA500(t *testing.T) {
	t.Parallel()
	db := begin(t)
	u := mustInsertUser(t, db, "tamper@x", "T")
	for range 3 {
		orders.Insert(ctx, db, OrderRow{UserID: u.ID, Total: 1})
	}
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

	app.Public().Get("/users/{id}/orders", func(ctx context.Context, in struct {
		ID int64 `path:"id"`
		FeedQuery
	}) (FeedPage[OrderRow], error) {
		return ordersOf.Fetch(ctx, db, in.FeedQuery, in.ID)
	})
	srv := bitetest.New(t, app)
	base := "/users/" + strconv.FormatInt(u.ID, 10) + "/orders?limit=1"
	first := srv.Get(base).Expect(200).JSON[FeedPage[OrderRow]]()
	if !first.Next.IsSet() {
		t.Fatalf("first page: %+v; want a next cursor", first)
	}
	other := foreignCursor(t)
	for _, bad := range []string{"not*base64", "bm90IGpzb24", "WyJ4Il0", other, strings.Repeat("A", 2000)} {
		r := srv.Get(base + "&after=" + bad)
		if r.Status != 400 {
			t.Errorf("after=%s: %d %s; want a 400", bad, r.Status, r.Text())
		}
	}
	// Altered inside the base64url alphabet, so the FeedQuery tag lets it through to Fetch, which
	// names the parameter all the same.
	for _, bad := range []string{"not_base64url_json", "bm90IGpzb24", "WyJ4Il0", other, string(first.Next.Or("")) + "A", "A" + string(first.Next.Or(""))[1:]} {
		srv.Get(base + "&after=" + bad).Expect(400).ExpectInvalid("query.after")
	}
	r := srv.Get(base + "&after=bad*")
	if !strings.Contains(r.Text(), "query.after") {
		t.Errorf("a cursor that is not base64url does not name the parameter: %s", r.Text())
	}
	r = srv.Get("/users/1/orders?limit=101")
	if r.Status != 400 || !strings.Contains(r.Text(), "query.limit") {
		t.Errorf("limit=101: %d %s; want a 400 naming query.limit", r.Status, r.Text())
	}
}

func TestFeedQueryAndPageQueryStateTheirRulesAsTagsWhetherEmbeddedOrUsedAsTheInput(t *testing.T) {
	t.Parallel()
	db := begin(t)
	u := mustInsertUser(t, db, "tags@x", "T")
	for i := range 3 {
		orders.Insert(ctx, db, OrderRow{UserID: u.ID, Total: int64(i)})
	}
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

	app.Public().Get("/embedded", func(ctx context.Context, in struct {
		ID int64 `query:"id"`
		FeedQuery
	}) (FeedPage[OrderRow], error) {
		return ordersOf.Fetch(ctx, db, in.FeedQuery, in.ID)
	})
	app.Public().Get("/input", func(ctx context.Context, in FeedQuery) (FeedPage[OrderRow], error) {
		return ordersOf.Fetch(ctx, db, in, u.ID)
	})
	app.Public().Get("/offset", func(ctx context.Context, in PageQuery) (OffsetPage[OrderRow], error) {
		return ordersByID.Fetch(ctx, db, in, u.ID)
	})
	srv := bitetest.New(t, app)
	id := "id=" + strconv.FormatInt(u.ID, 10)
	if got := srv.Get("/embedded?" + id).Expect(200).JSON[FeedPage[OrderRow]](); len(got.Items) != 3 || got.Next.IsSet() {
		t.Errorf("no limit sent: %+v; want the default 50, so all 3 rows and no next page", got)
	}
	for _, target := range []string{"/embedded?" + id + "&limit=101", "/embedded?" + id + "&limit=0"} {
		srv.Get(target).Expect(400).ExpectInvalid("query.limit")
	}
	srv.Get("/embedded?" + id + "&after=bad*").Expect(400).ExpectInvalid("query.after")
	if got := srv.Get("/input?limit=2").Expect(200).JSON[FeedPage[OrderRow]](); len(got.Items) != 2 || !got.Next.IsSet() {
		t.Errorf("FeedQuery as the Input, limit 2: %+v; want 2 rows and a next cursor", got)
	}
	srv.Get("/input?limit=101").Expect(400).ExpectInvalid("query.limit")
	if got := srv.Get("/offset?limit=2&offset=1").Expect(200).JSON[OffsetPage[OrderRow]](); len(got.Items) != 2 || got.Total != 3 || got.Offset != 1 {
		t.Errorf("offset 1 limit 2: %+v; want 2 rows of 3", got)
	}
	srv.Get("/offset?offset=10001").Expect(400).ExpectInvalid("query.offset")
	srv.Get("/offset?limit=101").Expect(400).ExpectInvalid("query.limit")
	if got := srv.Get("/offset").Expect(200).JSON[OffsetPage[OrderRow]](); len(got.Items) != 3 || got.Offset != 0 {
		t.Errorf("nothing sent: %+v; want offset 0 and the default limit 50", got)
	}
}

func TestFetchRefusesAQueryBuiltByHandWithoutALimitSayingWhichStructToGive(t *testing.T) {
	t.Parallel()
	db := begin(t)
	_, err := ordersOf.Fetch(ctx, db, FeedQuery{}, int64(1))
	mustContain(t, err, "pg.NewFeed[pg.OrderRow]", "the limit 0 is outside 1 to 100", "pg.FeedQuery the request decoded")
	_, err = ordersOf.Fetch(ctx, db, FeedQuery{Limit: 101}, int64(1))
	mustContain(t, err, "the limit 101 is outside 1 to 100")
	_, err = ordersByID.Fetch(ctx, db, PageQuery{}, int64(1))
	mustContain(t, err, "pg.NewPage[pg.OrderRow]", "the limit 0 or the offset 0 is outside its range", "pg.PageQuery the request decoded")
	_, err = ordersByID.Fetch(ctx, db, PageQuery{Limit: 10, Offset: 10001}, int64(1))
	mustContain(t, err, "the offset 10001")
	_, err = ordersByID.Fetch(ctx, db, PageQuery{Limit: 10, Offset: -1}, int64(1))
	mustContain(t, err, "the offset -1")
}

// foreignCursor is a cursor of the right shape made by another list: its tag is not ordersOf's.
func foreignCursor(t *testing.T) string {
	f := NewFeed[OrderRow](`SELECT id, user_id, total, note, created_at FROM orders`, Desc("created_at", "id"))
	c, err := f.encode(OrderRow{ID: 1, CreatedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	return string(c)
}

func TestAPageCountsTheTotalInTheSameStatementAndPastTheLastRow(t *testing.T) {
	t.Parallel()
	db := begin(t)
	u := mustInsertUser(t, db, "page@x", "P")
	for i := range 5 {
		orders.Insert(ctx, db, OrderRow{UserID: u.ID, Total: int64(i)})
	}
	p, err := ordersByID.Fetch(ctx, db, PageQuery{Offset: 2, Limit: 2}, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if p.Total != 5 || p.Offset != 2 || len(p.Items) != 2 || p.Items[0].Total != 2 {
		t.Fatalf("page = %+v; want rows 2 and 3 of 5", p)
	}
	past, err := ordersByID.Fetch(ctx, db, PageQuery{Offset: 50, Limit: 2}, u.ID)
	if err != nil || past.Total != 5 || len(past.Items) != 0 || past.Items == nil {
		t.Fatalf("past the end = %+v, %v; want no rows and the total 5", past, err)
	}
}

// ADR 0099: the Feed's wrapping is flattened by Postgres, so the index on (user_id, created_at, id)
// serves the page after a cursor. With sequential scans off the planner shows it can use the index
// through the subquery; docs/research/pg-keyset-plan/ has the plan on a table of 200000 rows with
// the planner left as it is.
func TestTheFeedsWrappedQueryIsServedByTheIndex(t *testing.T) {
	t.Parallel()
	db := begin(t)
	if _, err := db.Exec(ctx, `SET LOCAL enable_seqscan = off`); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query(ctx, `EXPLAIN `+ordersOf.after, int64(1), time.Now(), int64(1), int64(3))
	if err != nil {
		t.Fatal(err)
	}
	var plan []string
	for rows.Next() {
		var line string
		rows.Scan(&line)
		plan = append(plan, line)
	}
	rows.Close()
	text := strings.Join(plan, "\n")
	if !strings.Contains(text, "orders_user_created") || strings.Contains(text, "Subquery Scan") {
		t.Fatalf("the plan does not use the index through the subquery:\n%s", text)
	}
}

// ---- Check

// withOnly runs fn with the registry holding only the given declarations, so a test of Check sees
// what it declared and not the other tests'.
var registryLock sync.Mutex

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

type wrongTypes struct {
	ID    int64
	Email int64
}

type missingColumn struct {
	ID       int64
	Email    string
	Name     string
	Nickname string
}

type defaultWithout struct {
	ID      int64
	Balance int64 `db:",default"`
}

type lacksNotNull struct {
	ID    int64 `db:",default"`
	Email string
}

func TestCheckListsEveryDeclarationThatDoesNotFitWithTheLineThatDeclaredIt(t *testing.T) {
	db := begin(t)
	ds := []declared{
		findUser,
		NewQuery[User](`SELECT id, emial, name, age, created_at FROM users`),
		NewQuery[User](`SELECT id, email, name, age, created_at FROM usres`),
		NewQuery[wrongTypes](`SELECT id, email FROM users`),
		NewQuery[userNoAge](`SELECT id, email, age FROM users`),
		NewStatement(`SELECT id FROM users`),
		NewQuery[User](`DELETE FROM users`),
		NewTable[missingColumn]("users"),
		NewTable[defaultWithout]("accounts"),
		NewTable[lacksNotNull]("users"),
		ordersOf,
	}
	var err error
	withOnly(t, ds, func() { err = checkDecls(ctx, db) })
	mustContain(t, err,
		"pg: 9 of 11 declarations do not fit the database",
		`column "emial" does not exist (SQLSTATE 42703)`,
		`relation "usres" does not exist`,
		`the column "email" is text and cannot be read into wrongTypes.Email (int64)`,
		`answers the column "age", which pg.userNoAge has no field for`,
		`answers rows (id): a statement that answers rows is declared with pg.NewQuery[T]`,
		"answers no rows: declare it with pg.NewStatement",
		`column "nickname" of relation "users" does not exist`,
		`defaultWithout.Balance is tagged default, and the column "balance" of accounts has no default`,
		`the column "name" of users is NOT NULL with no default, and pg.lacksNotNull has no field for it`,
	)
	for _, line := range strings.Split(err.Error(), "\n")[1:] {
		if !strings.HasPrefix(strings.TrimSpace(line), "pg_test.go:") {
			t.Errorf("a line does not start with where it was declared: %q", line)
		}
	}
	if _, err := findUser.One(ctx, db, int64(-1)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the test's transaction was lost to a failed prepare: %v", err)
	}
}

func TestCheckPassesForATableWhoseIDIsAGeneratedAlwaysIdentityAndInsertStillWorks(t *testing.T) {
	db := begin(t)
	var err error
	withOnly(t, []declared{ledger}, func() { err = checkDecls(ctx, db) })
	if err != nil {
		t.Fatalf("Check refused a GENERATED ALWAYS AS IDENTITY id that Insert never writes: %v", err)
	}
	row, err := ledger.Insert(ctx, db, LedgerRow{Amount: 5})
	if err != nil || row.ID == 0 || row.Amount != 5 {
		t.Fatalf("Insert = %+v, %v", row, err)
	}
}

func TestCheckRefusesAGeneratedAlwaysIdentityFieldThatIsNotTaggedDefaultSinceInsertWouldWriteIt(t *testing.T) {
	db := begin(t)
	var err error
	withOnly(t, []declared{NewTable[untaggedLedgerRow]("ledger")}, func() { err = checkDecls(ctx, db) })
	mustContain(t, err, `the column "id" of ledger is GENERATED ALWAYS AS IDENTITY, which refuses a value, and untaggedLedgerRow.ID is not tagged default`, `tag the field db:",default"`)
}

func TestCheckPassesWhenEveryDeclarationOfTheTestsFits(t *testing.T) {
	db := begin(t)
	var err error
	withOnly(t, []declared{users, orders, accounts, findUser, usersNamed, countUsers, usersByAge, lockAccount, deleteUser, renameAll, serializeErr, ordersOf, ordersByID}, func() { err = checkDecls(ctx, db) })
	if err != nil {
		t.Fatal(err)
	}
}

// ---- declarations that cannot work

type twoOfOneColumn struct {
	UserID int64
	User   int64 `db:"user_id"`
}

type noKey struct{ Email string }

type badTag struct {
	ID int64 `db:"Id"`
}

type badOption struct {
	ID int64 `db:",auto"`
}

type unexported struct{ id int64 }

func TestDeclarationsThatCannotWorkPanicNamingTheLineAndTheFix(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		fn   func()
		want []string
	}{
		{"empty SQL", func() { NewQuery[User](" ") }, []string{"pg_test.go:", "the SQL is empty"}},
		{"an open literal", func() { NewStatement(`UPDATE t SET a = 'x`) }, []string{"pg.NewStatement", "is never closed"}},
		{"a pointer", func() { NewQuery[*User](`SELECT 1`) }, []string{"*pg.User is a pointer", "bites.Opt"}},
		{"no exported field", func() { NewQuery[unexported](`SELECT 1`) }, []string{"has no exported field"}},
		{"two fields of one column", func() { NewQuery[twoOfOneColumn](`SELECT 1`) }, []string{`are both the column "user_id"`}},
		{"a tag in capitals", func() { NewQuery[badTag](`SELECT 1`) }, []string{`column "Id" is not a lower-case SQL name`}},
		{"an unknown option", func() { NewQuery[badOption](`SELECT 1`) }, []string{`option "auto" is not one pg knows`}},
		{"a table name in capitals", func() { NewTable[User]("Users") }, []string{`the table name "Users" is not a lower-case SQL name`}},
		{"a table with no key", func() { NewTable[noKey]("t") }, []string{"has no key", `db:",key"`}},
		{"a scalar table", func() { NewTable[int64]("t") }, []string{"is one value, not a row"}},
		{"an order with no column", func() { NewFeed[OrderRow](`SELECT * FROM orders`, Desc()) }, []string{"the order has no column"}},
		{"an order column not in T", func() { NewFeed[OrderRow](`SELECT * FROM orders`, Asc("placed_at")) }, []string{`the order's column "placed_at" is not a column of pg.Order`}},
		{"an order column that may be NULL", func() { NewPage[OrderRow](`SELECT * FROM orders`, Asc("note", "id")) }, []string{`"note" is OrderRow.Note, which may be NULL`}},
	} {
		func() {
			defer func() {
				p := recover()
				if p == nil {
					t.Errorf("%s: no panic", c.name)
					return
				}
				msg := fmt.Sprint(p)
				for _, w := range c.want {
					if !strings.Contains(msg, w) {
						t.Errorf("%s: the panic %q does not contain %q", c.name, msg, w)
					}
				}
			}()
			c.fn()
		}()
	}
}

// ---- Open and the module's rules

func TestOpenSetsTheTimeoutsByDefaultAndKeepsTheURLsOwn(t *testing.T) {
	t.Parallel()
	p := Open(bites.NewSecret("postgres://u:p@127.0.0.1:1/app"), Options{})
	defer p.Close()
	c := p.ConnConfig()
	if c.ConnectTimeout != 5*time.Second || c.RuntimeParams["statement_timeout"] != "30000" || c.RuntimeParams["idle_in_transaction_session_timeout"] != "60000" {
		t.Fatalf("defaults: %v %v", c.ConnectTimeout, c.RuntimeParams)
	}
	p2 := Open(bites.NewSecret("postgres://u:p@127.0.0.1:1/app?statement_timeout=1000&connect_timeout=2"), Options{IdleInTransactionTimeout: -1, MaxConns: 3})
	defer p2.Close()
	c2 := p2.pool.Config()
	if c2.ConnConfig.ConnectTimeout != 2*time.Second || c2.ConnConfig.RuntimeParams["statement_timeout"] != "1000" || c2.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"] != "0" || c2.MaxConns != 3 {
		t.Fatalf("the URL's settings or the Options were not kept: %v %v %d", c2.ConnConfig.ConnectTimeout, c2.ConnConfig.RuntimeParams, c2.MaxConns)
	}
}

func TestTheModuleImportsOnlyTheExportedCore(t *testing.T) {
	t.Parallel()
	files, _ := filepath.Glob("*.go")
	more, _ := filepath.Glob("pgtest/*.go")
	for _, f := range append(files, more...) {
		af, err := parser.ParseFile(token.NewFileSet(), f, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, im := range af.Imports {
			if strings.Contains(im.Path.Value, "bites/internal") {
				t.Errorf("%s imports %s, the core's internal packages (ADR 0070)", f, im.Path.Value)
			}
		}
	}
}

func TestAForeignKeyViolationIsToldFromTheStatementNotTheLanguageOfTheMessage(t *testing.T) {
	// The detail is in Indonesian: nothing in it says "still referenced".
	pe := &pgconn.PgError{Code: "23503", TableName: "orders", ConstraintName: "orders_user_id_fkey", Detail: "Kunci (user_id)=(1) masih dirujuk dari tabel \"orders\"."}
	for _, tc := range []struct {
		sql  string
		want ConstraintKind
	}{
		{`DELETE FROM "users" WHERE id = $1`, KindReferenced},
		{`INSERT INTO orders (user_id) VALUES ($1)`, KindForeignKey},
		{`UPDATE users SET id = $1 WHERE id = $2`, KindReferenced},
		{`UPDATE "orders" SET user_id = $1 WHERE id = $2`, KindForeignKey},
		{"-- old ones\nWITH x AS (SELECT 1) DELETE FROM users", KindReferenced},
		{`WITH x AS (DELETE FROM orders RETURNING id) DELETE FROM users`, KindForeignKey}, // two writes, so an unknown statement: the English detail decides, and this one is not English
	} {
		var ce *ConstraintError
		if err := translate(pe, "test", tc.sql); !errors.As(err, &ce) || ce.Kind != tc.want {
			t.Errorf("%s: kind = %v (%v); want %s", tc.sql, ce, err, tc.want)
		}
	}
	var ce *ConstraintError
	if err := translate(pe, "test"); !errors.As(err, &ce) || ce.Kind != KindForeignKey || len(ce.Columns) != 1 || ce.Columns[0] != "user_id" {
		t.Errorf("without a statement the kind is read from the English detail and the columns from its parentheses: %v, %v", ce, err)
	}
	en := &pgconn.PgError{Code: "23503", TableName: "orders", Detail: `Key (id)=(1) is still referenced from table "orders".`}
	if err := translate(en, "test"); !errors.As(err, &ce) || ce.Kind != KindReferenced {
		t.Errorf("the English detail without a statement: %v, %v", ce, err)
	}
}

func TestStatementTimeoutIsANamedServiceUnavailableThatNamesTheDeclaration(t *testing.T) {
	pe := &pgconn.PgError{Code: "57014", Message: "canceling statement due to statement timeout"}
	err := translate(pe, "users.go:12 pg.NewQuery[User] (SELECT ...)")
	if !errors.Is(err, ErrStatementTimeout) {
		t.Fatalf("translate = %v; want pg.ErrStatementTimeout", err)
	}
	var st *bites.StatusError
	if !errors.As(err, &st) || st.Status != 503 {
		t.Errorf("status = %v; want a 503", st)
	}
	if !strings.Contains(err.Error(), "users.go:12") || !strings.Contains(err.Error(), "statement_timeout") || !strings.Contains(err.Error(), "Options.StatementTimeout") {
		t.Errorf("error = %q; want the declaration and the setting that ended it", err)
	}
	cancelled := translate(fmt.Errorf("%w: %w", context.Canceled, pe), "users.go:12 pg.NewQuery[User]")
	if errors.Is(cancelled, ErrStatementTimeout) || !errors.Is(cancelled, context.Canceled) {
		t.Errorf("a statement cancelled with the caller's context = %v; want the context's error, not a timeout", cancelled)
	}
}

// ---- transactions, statements and cursors

func TestAnIsolationThatIsNotOneOfTheThreeLevelsIsRefusedBeforeAnythingIsSent(t *testing.T) {
	if noDB != "" {
		t.Skip(noDB)
	}
	t.Parallel()
	for _, level := range []Isolation{"serializable; CREATE TABLE injected_by_isolation (x int); --", "SERIALIZABLE", "read uncommitted"} {
		ran := false
		err := WithTx(ctx, pool, TxOptions{Isolation: level}, func(Tx) error { ran = true; return nil })
		mustContain(t, err, "is not an isolation level", "pg.ReadCommitted, pg.RepeatableRead or pg.Serializable")
		if ran {
			t.Errorf("%q: the function ran", level)
		}
	}
	var made bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('injected_by_isolation') IS NOT NULL`).Scan(&made); err != nil || made {
		t.Fatalf("the statement in the isolation level ran: %v, %v", made, err)
	}
}

func TestAFunctionThatEndsItsGoroutineRollsBackItsTransactionAndItsSavepoint(t *testing.T) {
	if noDB != "" {
		t.Skip(noDB)
	}
	t.Parallel()
	goexit := func(db DB, email string) {
		done := make(chan struct{})
		go func() {
			defer close(done)
			WithTx(ctx, db, TxOptions{}, func(tx Tx) error {
				if _, err := users.Insert(ctx, tx, User{Email: email, Name: "goexit"}); err != nil {
					t.Error(err)
				}
				runtime.Goexit()
				return nil
			})
		}()
		<-done
	}
	email := "goexit" + strconv.Itoa(os.Getpid()) + "@tx"
	goexit(pool, email)
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM users WHERE email = $1`, email).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d rows of the ended transaction, %v", n, err)
	}
	// The transaction is over, so its lock on the email is gone and the same insert does not wait.
	if err := WithTx(ctx, pool, TxOptions{}, func(tx Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '2s'`); err != nil {
			return err
		}
		_, err := users.Insert(ctx, tx, User{Email: email, Name: "after"})
		if err != nil {
			return err
		}
		return errors.New("undo")
	}); err == nil || err.Error() != "undo" {
		t.Fatalf("an insert after the ended transaction = %v", err)
	}
	db := begin(t)
	goexit(db, "goexit-savepoint@x")
	found, err := usersNamed.All(ctx, db, "goexit")
	if err != nil || len(found) != 0 {
		t.Fatalf("the savepoint's insert was kept: %v, %v", found, err)
	}
}

type manyDefaults struct {
	ID                                                         int64
	C00, C01, C02, C03, C04, C05, C06, C07, C08, C09           int64 `db:",default"`
	C10, C11, C12, C13, C14, C15, C16, C17, C18, C19           int64 `db:",default"`
	C20, C21, C22, C23, C24, C25, C26, C27, C28, C29           int64 `db:",default"`
	C30, C31, C32, C33, C34, C35, C36, C37, C38, C39           int64 `db:",default"`
	C40, C41, C42, C43, C44, C45, C46, C47, C48, C49           int64 `db:",default"`
	C50, C51, C52, C53, C54, C55, C56, C57, C58, C59, C60, C61 int64 `db:",default"`
}

func TestTheSQLOfAnInsertIsNeverThatOfADeleteHoweverManyDefaultFieldsAreLeftOut(t *testing.T) {
	var table *Table[manyDefaults]
	withOnly(t, nil, func() { table = NewTable[manyDefaults]("many_defaults") })
	del := table.deleteSQL()
	// Fields 56, 58 and 59 left out: the verb and this mask were one number with the delete's.
	ins := table.insertSQL(0x0d << 56)
	if ins == del || !strings.HasPrefix(ins, "INSERT ") || !strings.HasPrefix(del, "DELETE ") {
		t.Fatalf("insert = %q\ndelete = %q", ins, del)
	}
	if up := table.updateSQL(0x1c << 56); !strings.HasPrefix(up, "UPDATE ") {
		t.Fatalf("update = %q", up)
	}
}

type dupRow struct {
	ID   int64
	Name string
}

func TestUpdateOfAKeyThatFindsMoreThanOneRowIsAnError(t *testing.T) {
	db := begin(t)
	if _, err := db.Exec(ctx, `CREATE TABLE dup_rows (id bigint NOT NULL, name text NOT NULL); INSERT INTO dup_rows VALUES (1, 'a'), (1, 'b')`); err != nil {
		t.Fatal(err)
	}
	var table *Table[dupRow]
	withOnly(t, nil, func() { table = NewTable[dupRow]("dup_rows") })
	_, err := table.Update(ctx, db, dupRow{ID: 1, Name: "c"})
	mustContain(t, err, "pg.NewTable[pg.dupRow]", "found more than one row")
}

type curRow struct {
	ID   string
	N    int64
	Name string
}

func TestACursorHoldingAValueItsColumnDoesNotTakeIsA400AndNeverA500(t *testing.T) {
	if noDB != "" {
		t.Skip(noDB)
	}
	t.Parallel()
	if _, err := pool.Exec(ctx, `CREATE TABLE cur_rows (id uuid PRIMARY KEY, n integer NOT NULL, name text NOT NULL);
INSERT INTO cur_rows VALUES ('00000000-0000-0000-0000-000000000001', 1, 'a'), ('00000000-0000-0000-0000-000000000002', 2, 'b')`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Exec(context.Background(), `DROP TABLE cur_rows`) })
	var feed *Feed[curRow]
	withOnly(t, nil, func() { feed = NewFeed[curRow](`SELECT id, n, name FROM cur_rows`, Asc("n", "name", "id")) })
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	app.Public().Get("/rows", func(ctx context.Context, in FeedQuery) (FeedPage[curRow], error) {
		return feed.Fetch(ctx, pool, in)
	})
	srv := bitetest.New(t, app)
	first := srv.Get("/rows?limit=1").Expect(200).JSON[FeedPage[curRow]]()
	second := srv.Get("/rows?limit=1&after=" + string(first.Next.Or(""))).Expect(200).JSON[FeedPage[curRow]]()
	if len(second.Items) != 1 || second.Items[0].N != 2 {
		t.Fatalf("second page = %+v", second)
	}
	const id = "00000000-0000-0000-0000-000000000001"
	for name, vals := range map[string][]any{
		"a null":                       {nil, "a", id},
		"a number too big for int4":    {int64(1) << 40, "a", id},
		"a string with a NUL byte":     {1, "a\x00b", id},
		"a string that is not a uuid":  {1, "a", "junk"},
		"a string where a number goes": {"one", "a", id},
	} {
		b, err := json.Marshal(append([]any{feed.tag}, vals...))
		if err != nil {
			t.Fatal(err)
		}
		r := srv.Get("/rows?limit=1&after=" + base64.RawURLEncoding.EncodeToString(b))
		if r.Status != 400 || !strings.Contains(r.Text(), "query.after") {
			t.Errorf("%s: %d %s; want a 400 naming query.after", name, r.Status, r.Text())
		}
	}
}

type nullOrderRow struct {
	ID int64
	N  sql.NullInt64
}

func TestANullInTheOrderOfTheLastRowOfAPageIsAnErrorAndNotACursor(t *testing.T) {
	db := begin(t)
	if _, err := db.Exec(ctx, `CREATE TABLE null_order (id bigint PRIMARY KEY, n bigint); INSERT INTO null_order VALUES (1, NULL), (2, 1)`); err != nil {
		t.Fatal(err)
	}
	var feed *Feed[nullOrderRow]
	withOnly(t, nil, func() { feed = NewFeed[nullOrderRow](`SELECT id, n FROM null_order`, Desc("n", "id")) })
	got, err := feed.Fetch(ctx, db, FeedQuery{Limit: 1})
	mustContain(t, err, `the order's column "n" is NULL in the last row of the page`, "NOT NULL")
	if got.Next.IsSet() {
		t.Errorf("a cursor was given: %+v", got)
	}
}

type nullableEvent struct {
	ID int64
	At time.Time
}

func TestCheckRefusesAFeedOrderedByAColumnThatMayBeNull(t *testing.T) {
	db := begin(t)
	if _, err := db.Exec(ctx, `CREATE TABLE nullable_events (id bigint PRIMARY KEY, at timestamptz);
CREATE VIEW nullable_events_view AS SELECT id, at FROM nullable_events`); err != nil {
		t.Fatal(err)
	}
	var err error
	withOnly(t, nil, func() {
		NewFeed[nullableEvent](`SELECT id, at FROM nullable_events`, Desc("at", "id"))
		err = checkDecls(ctx, db)
	})
	mustContain(t, err, `the order's column "at" is nullable_events.at, which may be NULL`, "SET NOT NULL", "at IS NOT NULL")
	withOnly(t, nil, func() {
		NewFeed[nullableEvent](`SELECT id, at FROM nullable_events WHERE at IS NOT NULL`, Desc("at", "id"))
		NewFeed[nullableEvent](`SELECT id, at FROM nullable_events WHERE "at"  is not null`, Asc("at", "id"))
		NewFeed[nullableEvent](`SELECT id, at FROM nullable_events_view`, Asc("at", "id"))
		NewFeed[nullableEvent](`SELECT id, coalesce(at, now()) AS at FROM nullable_events`, Asc("id"))
		err = checkDecls(ctx, db)
	})
	if err != nil {
		t.Fatalf("a NOT NULL order, one the SQL keeps the NULLs out of and a view are accepted: %v", err)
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

func TestOnlyBitesOptIsReadAsAnOptionalColumnAndOneAloneIsRefusedAsTheRow(t *testing.T) {
	if isOpt(reflect.TypeFor[Opt[int]]()) || !isOpt(reflect.TypeFor[bites.Opt[int]]()) {
		t.Fatal("a type of the application named Opt is read as bites.Opt, or bites.Opt is not")
	}
	defer func() {
		p := fmt.Sprint(recover())
		for _, want := range []string{"is one optional value", "a struct with one bites.Opt field", "coalesce"} {
			if !strings.Contains(p, want) {
				t.Errorf("the panic %q lacks %q", p, want)
			}
		}
	}()
	withOnly(t, nil, func() { NewQuery[bites.Opt[int]](`SELECT max(id) FROM users`) })
}

func TestTheKindAndTableOfAStatementAreReadPastCommentsAndAWithClause(t *testing.T) {
	for _, c := range []struct{ sql, kind, table string }{
		{"-- what it does\nDELETE FROM users WHERE id = $1", "delete", "users"},
		{"/* a */ UPDATE ONLY app.users SET name = $1", "update", "users"},
		{`WITH old AS (SELECT id FROM users WHERE name = $1) DELETE FROM "orders" WHERE user_id IN (SELECT id FROM old)`, "delete", "orders"},
		{"WITH RECURSIVE t(n) AS (VALUES (1)) INSERT INTO ledger (amount) SELECT n FROM t", "insert", "ledger"},
		{"WITH gone AS (DELETE FROM orders RETURNING user_id) UPDATE users SET name = 'x'", "", ""},
		{"SELECT 1", "", ""},
	} {
		if kind, table := statementOf(c.sql); kind != c.kind || table != c.table {
			t.Errorf("%q: (%q, %q); want (%q, %q)", c.sql, kind, table, c.kind, c.table)
		}
	}
}

func TestAStatementCancelledBecauseItsContextEndedIsTheContextsErrorAndNotStatementTimeout(t *testing.T) {
	if noDB != "" {
		t.Skip(noDB)
	}
	t.Parallel()
	cfg, err := pgx.ParseConfig(os.Getenv("BITES_PG_URL"))
	if err != nil {
		t.Fatal(err)
	}
	// With this handler the server cancels the statement and its error is what pgx returns.
	cfg.BuildContextWatcherHandler = func(c *pgconn.PgConn) ctxwatch.Handler {
		return &pgconn.CancelRequestContextWatcherHandler{Conn: c, DeadlineDelay: 3 * time.Second}
	}
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var slow *Query[int64]
	withOnly(t, nil, func() { slow = NewQuery[int64](`SELECT count(*) FROM pg_sleep(3)`) })
	c, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	_, err = slow.One(c, conn)
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrStatementTimeout) {
		t.Fatalf("err = %v; want context.DeadlineExceeded and not ErrStatementTimeout", err)
	}
}

func TestRowTypeOfAndIsValueAreSafeUnderConcurrentAccess(t *testing.T) {
	type r0 struct{ A int64 }
	type r1 struct{ B string }
	type r2 struct{ C time.Time }
	type r3 struct{ D bool }
	type r4 struct{ E float64 }
	type r5 struct{ F []byte }
	type r6 struct{ G int32 }
	type r7 struct{ H bites.Opt[string] }
	types := []reflect.Type{
		reflect.TypeFor[r0](),
		reflect.TypeFor[r1](),
		reflect.TypeFor[r2](),
		reflect.TypeFor[r3](),
		reflect.TypeFor[r4](),
		reflect.TypeFor[r5](),
		reflect.TypeFor[r6](),
		reflect.TypeFor[r7](),
	}
	var wg sync.WaitGroup
	start := make(chan struct{})
	for _, rt := range types {
		for range 4 {
			wg.Add(1)
			go func(ty reflect.Type) {
				defer wg.Done()
				<-start
				_ = isValue(ty)
				if _, err := rowTypeOf(ty); err != nil {
					t.Errorf("rowTypeOf(%s): %v", ty, err)
				}
			}(rt)
		}
	}
	close(start)
	wg.Wait()
}

type fakeTxDB struct {
	beginErr            error
	commitErr           error
	execErr             error
	rollbackCalled      bool
	rollbackErrAtCall   error
	rollbackHasDeadline bool
}

func (f *fakeTxDB) Begin(ctx context.Context) (pgx.Tx, error) {
	if f.beginErr != nil {
		return nil, f.beginErr
	}
	return &fakeTx{db: f}, nil
}
func (f *fakeTxDB) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, f.execErr
}
func (f *fakeTxDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return nil, errors.New("unused")
}
func (f *fakeTxDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return errRow{errors.New("unused")}
}

type fakeTx struct {
	pgx.Tx
	db                  *fakeTxDB
	execCalls           int
	failOnExecN         int
	rollbackCalled      bool
	rollbackErrAtCall   error
	rollbackHasDeadline bool
}

func (f *fakeTx) Commit(ctx context.Context) error { return f.db.commitErr }
func (f *fakeTx) Rollback(ctx context.Context) error {
	f.db.rollbackCalled = true
	f.db.rollbackErrAtCall = ctx.Err()
	_, f.db.rollbackHasDeadline = ctx.Deadline()
	f.rollbackCalled = true
	f.rollbackErrAtCall = ctx.Err()
	_, f.rollbackHasDeadline = ctx.Deadline()
	return nil
}
func (f *fakeTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	f.execCalls++
	if strings.HasPrefix(sql, "ROLLBACK TO SAVEPOINT") {
		f.rollbackCalled = true
		f.rollbackErrAtCall = ctx.Err()
		_, f.rollbackHasDeadline = ctx.Deadline()
		return pgconn.CommandTag{}, nil
	}
	if strings.HasPrefix(sql, "RELEASE SAVEPOINT") && f.rollbackCalled {
		return pgconn.CommandTag{}, nil
	}
	if f.failOnExecN == 0 || f.execCalls == f.failOnExecN {
		return pgconn.CommandTag{}, f.db.execErr
	}
	return pgconn.CommandTag{}, nil
}

func TestWithTxContextCancellationIsNotMisclassifiedAsStatementTimeout(t *testing.T) {
	cancel57014 := &pgconn.PgError{Code: "57014", Message: "canceling statement due to user request"}
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	t.Run("begin", func(t *testing.T) {
		db := &fakeTxDB{beginErr: cancel57014}
		err := WithTx(canceledCtx, db, TxOptions{}, func(tx Tx) error { return nil })
		if !errors.Is(err, context.Canceled) || errors.Is(err, ErrStatementTimeout) {
			t.Fatalf("begin err = %v; want context.Canceled and not ErrStatementTimeout", err)
		}
	})

	t.Run("commit and bounded rollback", func(t *testing.T) {
		db := &fakeTxDB{commitErr: cancel57014}
		err := WithTx(canceledCtx, db, TxOptions{}, func(tx Tx) error { return nil })
		if !errors.Is(err, context.Canceled) || errors.Is(err, ErrStatementTimeout) {
			t.Fatalf("commit err = %v; want context.Canceled and not ErrStatementTimeout", err)
		}
		if !db.rollbackCalled {
			t.Fatal("rollback was not called")
		}
		if db.rollbackErrAtCall != nil {
			t.Fatalf("rollback ctx already ended at call: %v", db.rollbackErrAtCall)
		}
		if !db.rollbackHasDeadline {
			t.Fatal("rollback ctx has no deadline; expected bounded cleanup timeout")
		}
	})

	t.Run("savepoint", func(t *testing.T) {
		outer := &fakeTx{db: &fakeTxDB{execErr: cancel57014}, failOnExecN: 1}
		err := WithTx(canceledCtx, outer, TxOptions{}, func(tx Tx) error { return nil })
		if !errors.Is(err, context.Canceled) || errors.Is(err, ErrStatementTimeout) {
			t.Fatalf("savepoint err = %v; want context.Canceled and not ErrStatementTimeout", err)
		}
	})

	t.Run("release savepoint and bounded rollback", func(t *testing.T) {
		outer := &fakeTx{db: &fakeTxDB{execErr: cancel57014}, failOnExecN: 2}
		err := WithTx(canceledCtx, outer, TxOptions{}, func(tx Tx) error { return nil })
		if !errors.Is(err, context.Canceled) || errors.Is(err, ErrStatementTimeout) {
			t.Fatalf("release savepoint err = %v; want context.Canceled and not ErrStatementTimeout", err)
		}
		if !outer.rollbackCalled {
			t.Fatal("savepoint rollback was not called")
		}
		if outer.rollbackErrAtCall != nil {
			t.Fatalf("savepoint rollback ctx already ended at call: %v", outer.rollbackErrAtCall)
		}
		if !outer.rollbackHasDeadline {
			t.Fatal("savepoint rollback ctx has no deadline; expected bounded cleanup timeout")
		}
	})
}

func TestTranslateDoesNotDoubleWrapTimeoutError(t *testing.T) {
	orig := translate(&pgconn.PgError{Code: "57014", Message: "canceling statement due to statement timeout"}, "first.go:10 query")
	if !errors.Is(orig, ErrStatementTimeout) {
		t.Fatalf("orig = %v; want ErrStatementTimeout", orig)
	}
	again := translate(orig, "second.go:20 outer")
	if again != orig {
		t.Fatalf("translate double-wrapped timeoutError: got %q, want %q", again.Error(), orig.Error())
	}
}

func TestKeyAndDefaultAllowsNonIDIdentityPrimaryKey(t *testing.T) {
	db := begin(t)
	if _, err := db.Exec(ctx, `CREATE TEMP TABLE custom_events (event_id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, label text NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	type customEvent struct {
		EventID int64 `db:",key,default"`
		Label   string
	}
	var tbl *Table[customEvent]
	var err error
	withOnly(t, nil, func() {
		tbl = NewTable[customEvent]("custom_events")
		err = checkDecls(ctx, db)
	})
	if err != nil {
		t.Fatalf("Check failed for key+default non-id identity PK: %v", err)
	}
	got, err := tbl.Insert(ctx, db, customEvent{Label: "first"})
	if err != nil {
		t.Fatalf("Insert: %v", err)
	}
	if got.EventID <= 0 || got.Label != "first" {
		t.Fatalf("Insert = %+v; want generated EventID > 0 and label first", got)
	}
	got.Label = "updated"
	upd, err := tbl.Update(ctx, db, got)
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if upd.EventID != got.EventID || upd.Label != "updated" {
		t.Fatalf("Update = %+v; want label updated", upd)
	}
	if err := tbl.Delete(ctx, db, got.EventID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
}

func TestGeneratedStoredColumnWorksWithUpdatedTagAndRefusesWritableTag(t *testing.T) {
	db := begin(t)
	if _, err := db.Exec(ctx, `CREATE TEMP TABLE gen_items (
		id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
		first_name text NOT NULL,
		last_name text NOT NULL,
		full_name text GENERATED ALWAYS AS (first_name || ' ' || last_name) STORED NOT NULL
	)`); err != nil {
		t.Fatal(err)
	}
	type genItem struct {
		ID        int64 `db:",default"`
		FirstName string
		LastName  string
		FullName  string `db:",updated"`
	}
	var tbl *Table[genItem]
	var err error
	withOnly(t, nil, func() {
		tbl = NewTable[genItem]("gen_items")
		err = checkDecls(ctx, db)
	})
	if err != nil {
		t.Fatalf("Check refused GENERATED ALWAYS AS (...) STORED tagged updated: %v", err)
	}
	row, err := tbl.Insert(ctx, db, genItem{FirstName: "Ada", LastName: "Lovelace"})
	if err != nil {
		t.Fatalf("Insert: %v", err)
	}
	if row.FullName != "Ada Lovelace" {
		t.Fatalf("Insert full_name = %q; want Ada Lovelace", row.FullName)
	}
	row.LastName = "Byron"
	row, err = tbl.Update(ctx, db, row)
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if row.FullName != "Ada Byron" {
		t.Fatalf("Update full_name = %q; want Ada Byron", row.FullName)
	}

	// Tagging a generated column default (or leaving it untagged) must be refused by Check.
	type badGenItem struct {
		ID        int64 `db:",default"`
		FirstName string
		LastName  string
		FullName  string `db:",default"`
	}
	withOnly(t, nil, func() {
		NewTable[badGenItem]("gen_items")
		err = checkDecls(ctx, db)
	})
	if err == nil {
		t.Fatal("Check accepted GENERATED ALWAYS AS (...) STORED tagged default; want refusal")
	}
}

type customTagText struct {
	v string
}

func (c customTagText) MarshalText() ([]byte, error) { return []byte(c.v), nil }
func (c *customTagText) UnmarshalText(b []byte) error {
	c.v = string(b)
	return nil
}

func TestBitesDateAndTextMarshalerRoundTripInPostgres(t *testing.T) {
	db := begin(t)
	if _, err := db.Exec(ctx, `CREATE TEMP TABLE date_rows (
		id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
		day date NOT NULL,
		opt_day date,
		ptr_day date,
		tag text NOT NULL
	)`); err != nil {
		t.Fatal(err)
	}
	type dateRow struct {
		ID     int64 `db:",default"`
		Day    bites.Date
		OptDay bites.Opt[bites.Date]
		PtrDay *bites.Date
		Tag    customTagText
	}
	var tbl *Table[dateRow]
	var findByDay *Query[dateRow]
	var scalarDay *Query[bites.Date]
	var err error
	withOnly(t, nil, func() {
		tbl = NewTable[dateRow]("date_rows")
		findByDay = NewQuery[dateRow](`SELECT id, day, opt_day, ptr_day, tag FROM date_rows WHERE day = $1 AND tag = $2`)
		scalarDay = NewQuery[bites.Date](`SELECT day FROM date_rows WHERE id = $1`)
		err = checkDecls(ctx, db)
	})
	if err != nil {
		t.Fatalf("Check failed for bites.Date / TextMarshaler: %v", err)
	}
	d1, err := bites.NewDate(2026, 3, 15)
	if err != nil {
		t.Fatal(err)
	}
	d2, err := bites.NewDate(2026, 12, 31)
	if err != nil {
		t.Fatal(err)
	}
	in := dateRow{
		Day:    d1,
		OptDay: bites.Some(d2),
		PtrDay: &d2,
		Tag:    customTagText{v: "alpha"},
	}
	got, err := tbl.Insert(ctx, db, in)
	if err != nil {
		t.Fatalf("Insert: %v", err)
	}
	if got.Day != d1 || !got.OptDay.IsSet() || got.OptDay.Or(bites.Date{}) != d2 || got.PtrDay == nil || *got.PtrDay != d2 || got.Tag.v != "alpha" {
		t.Fatalf("Insert = %+v", got)
	}
	found, err := findByDay.One(ctx, db, d1, customTagText{v: "alpha"})
	if err != nil {
		t.Fatalf("One: %v", err)
	}
	if found.ID != got.ID || found.Day != d1 {
		t.Fatalf("One = %+v", found)
	}
	sd, err := scalarDay.One(ctx, db, got.ID)
	if err != nil {
		t.Fatalf("scalar One: %v", err)
	}
	if sd != d1 {
		t.Fatalf("scalar date = %v; want %v", sd, d1)
	}

	// NULL OptDay and nil PtrDay round-trip cleanly.
	gotNull, err := tbl.Insert(ctx, db, dateRow{Day: d1, Tag: customTagText{v: "beta"}})
	if err != nil {
		t.Fatalf("Insert NULL: %v", err)
	}
	if gotNull.OptDay.IsSet() || gotNull.PtrDay != nil {
		t.Fatalf("expected absent OptDay and nil PtrDay, got %+v", gotNull)
	}

	// Check refuses bites.Date on an integer column.
	type wrongDateRow struct {
		ID bites.Date
	}
	withOnly(t, nil, func() {
		NewQuery[wrongDateRow](`SELECT id FROM date_rows`)
		err = checkDecls(ctx, db)
	})
	mustContain(t, err, `column "id"`, "cannot be read into")
}

func TestEmbeddedStructFieldShadowingFollowsGoPromotionRules(t *testing.T) {
	t.Parallel()
	type inner struct {
		ID   int64
		Name string
		Drop string
	}
	type outer struct {
		inner
		ID   int64  `db:",key,default"`
		Drop string `db:"-"`
	}
	rt, err := rowTypeOf(reflect.TypeFor[outer]())
	if err != nil {
		t.Fatalf("outer shadowing inner failed: %v", err)
	}
	if len(rt.fields) != 2 {
		t.Fatalf("fields = %+v; want 2 (name, id)", rt.fields)
	}
	idIdx, ok := rt.byCol["id"]
	if !ok || !rt.fields[idIdx].key || !rt.fields[idIdx].def || len(rt.fields[idIdx].index) != 1 {
		t.Fatalf("expected outer ID to shadow inner ID, got %+v", rt.fields[idIdx])
	}
	if _, hasDrop := rt.byCol["drop"]; hasDrop {
		t.Fatal("outer db:\"-\" should shadow and drop inner Drop")
	}

	// Same-depth embedded conflict must still be refused.
	type a struct{ ID int64 }
	type b struct{ ID int64 }
	type both struct {
		a
		b
	}
	if _, err := rowTypeOf(reflect.TypeFor[both]()); err == nil {
		t.Fatal("same-depth duplicate embedded fields should be refused")
	}
}

func TestCheckAcceptsNewKeyedOverCustomPostgresEnumColumn(t *testing.T) {
	db := begin(t)
	if _, err := db.Exec(ctx, `
CREATE TYPE ticket_status AS ENUM ('open', 'closed');
CREATE TEMP TABLE enum_tickets (id bigint PRIMARY KEY, status ticket_status NOT NULL);
INSERT INTO enum_tickets VALUES (1, 'open'), (2, 'closed')`); err != nil {
		t.Fatal(err)
	}
	type ticket struct {
		ID     int64
		Status string
	}
	var err error
	withOnly(t, nil, func() {
		NewKeyed[string, ticket](`SELECT id, status FROM enum_tickets WHERE status = ANY($1) ORDER BY id`, "status")
		err = checkDecls(ctx, db)
	})
	if err != nil {
		t.Fatalf("Check refused NewKeyed on custom ENUM column: %v", err)
	}

	// Wrong key type (int64) on an ENUM array must still be refused.
	type badTicket struct {
		ID     int64
		Status int64
	}
	withOnly(t, nil, func() {
		NewKeyed[int64, badTicket](`SELECT id, status FROM enum_tickets WHERE status = ANY($1) ORDER BY id`, "status")
		err = checkDecls(ctx, db)
	})
	mustContain(t, err, "$1 is an array of ticket_status", "cannot be written to it")
}

func TestCheckOrderColumnRejectsOuterJoinAndFalseNotNullMatches(t *testing.T) {
	db := begin(t)
	if _, err := db.Exec(ctx, `
CREATE TEMP TABLE oj_parent (id bigint PRIMARY KEY);
CREATE TEMP TABLE oj_child (id bigint PRIMARY KEY, parent_id bigint NOT NULL, at timestamptz NOT NULL);
CREATE TEMP TABLE oj_null (id bigint PRIMARY KEY, at timestamptz, flag boolean NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	type ojRow struct {
		ID int64
		At time.Time
	}
	// LEFT JOIN makes child.at nullable even though oj_child.at is NOT NULL.
	var err error
	withOnly(t, nil, func() {
		NewFeed[ojRow](`SELECT p.id, c.at FROM oj_parent p LEFT JOIN oj_child c ON c.parent_id = p.id`, Asc("at", "id"))
		err = checkDecls(ctx, db)
	})
	mustContain(t, err, `the order's column "at"`, "outer join", "at IS NOT NULL")

	// Outer WHERE c.at IS NOT NULL AND p.id IS NOT NULL satisfies the outer-join check.
	withOnly(t, nil, func() {
		NewFeed[ojRow](`SELECT p.id, c.at FROM oj_parent p LEFT JOIN oj_child c ON c.parent_id = p.id WHERE c.at IS NOT NULL AND p.id IS NOT NULL`, Asc("at", "id"))
		err = checkDecls(ctx, db)
	})
	if err != nil {
		t.Fatalf("outer WHERE IS NOT NULL should pass: %v", err)
	}

	// Comments, string literals, JOIN ON, and top-level OR must NOT satisfy saysNotNull.
	for _, sql := range []string{
		`SELECT id, at FROM oj_null -- at IS NOT NULL`,
		`SELECT id, at FROM oj_null WHERE 'at IS NOT NULL' <> ''`,
		`SELECT id, at FROM oj_null WHERE at IS NOT NULL OR flag`,
		`SELECT p.id, c.at FROM oj_parent p LEFT JOIN oj_child c ON c.parent_id = p.id AND c.at IS NOT NULL`,
	} {
		withOnly(t, nil, func() {
			NewFeed[ojRow](sql, Asc("at", "id"))
			err = checkDecls(ctx, db)
		})
		if err == nil {
			t.Errorf("Check accepted unsafe order column for %q", sql)
		}
	}

	// Top-level IS NOT NULL combined with a parenthesized OR is still safe.
	withOnly(t, nil, func() {
		NewFeed[ojRow](`SELECT id, at FROM oj_null WHERE at IS NOT NULL AND (flag OR id > 0)`, Asc("at", "id"))
		err = checkDecls(ctx, db)
	})
	if err != nil {
		t.Fatalf("top-level IS NOT NULL AND (a OR b) should pass: %v", err)
	}
}

func TestVerbOfSkipsLeadingComments(t *testing.T) {
	t.Parallel()
	for sql, want := range map[string]string{
		"SELECT 1":                                   "SELECT",
		"-- find user\nselect * from users":          "SELECT",
		"/* tag */ /* /* nested */ */ INSERT INTO t": "INSERT",
		"  -- a\n  /* b */\n  update t set x = 1":    "UPDATE",
		"/* unclosed":                                "",
	} {
		if got := verbOf(sql); got != want {
			t.Errorf("verbOf(%q) = %q; want %q", sql, got, want)
		}
	}
}
