package sqlite

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
)

var (
	createdText   = NewQuery[string](`SELECT created_at FROM users WHERE id = $1`)
	touchUser     = NewStatement(`UPDATE users SET name = $1 WHERE id = $2`)
	updatedOfUser = NewQuery[time.Time](`SELECT updated_at FROM users WHERE id = $1`)
)

func TestInsertLeavesOutAZeroDefaultFieldAndReturnsTheStoredRow(t *testing.T) {
	t.Parallel()
	db := open(t)
	u, err := users.Insert(ctx, db, User{Email: "i@x", Name: "I"})
	if err != nil {
		t.Fatal(err)
	}
	if u.ID == 0 || u.CreatedAt.IsZero() || u.UpdatedAt.IsZero() || u.Email != "i@x" {
		t.Fatalf("Insert = %+v; want the rowid and the defaults back", u)
	}
	at := time.Date(2026, 12, 6, 10, 11, 12, 123456789, time.FixedZone("WIB", 7*3600))
	v, err := users.Insert(ctx, db, User{Email: "j@x", Name: "J", CreatedAt: at})
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 12, 6, 3, 11, 12, 123000000, time.UTC)
	if !v.CreatedAt.Equal(want) || v.CreatedAt.Location() != time.UTC {
		t.Fatalf("a time given in +07:00 with nanoseconds came back as %v; want %v, UTC to the millisecond", v.CreatedAt, want)
	}
	text, err := createdText.One(ctx, db, v.ID)
	if err != nil || text != "2026-12-06T03:11:12.123Z" {
		t.Fatalf("stored %q, %v; want 2026-12-06T03:11:12.123Z", text, err)
	}
}

func TestATimeWrittenByTheAppAndOneWrittenBySQLitesClockCompareAsText(t *testing.T) {
	t.Parallel()
	db := open(t)
	old, err := users.Insert(ctx, db, User{Email: "old@x", Name: "T", CreatedAt: time.Now().Add(-time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	fresh := mustInsertUser(t, db, "new@x", "T") // created_at from strftime(...)
	q := NewQuery[int64](`SELECT id FROM users WHERE name = 'T' ORDER BY created_at`)
	ids, err := q.All(ctx, db)
	if err != nil || len(ids) != 2 || ids[0] != old.ID || ids[1] != fresh.ID {
		t.Fatalf("ORDER BY created_at = %v, %v; want the hour-old row first", ids, err)
	}
}

func TestUpdateWritesEveryFieldButTheKeyAndAMissingRowIsErrNotFound(t *testing.T) {
	t.Parallel()
	db := open(t)
	u := mustInsertUser(t, db, "u@x", "Before")
	u.Name = "After"
	u.Age = bites.Some(41)
	got, err := users.Update(ctx, db, u)
	if err != nil || got.Name != "After" || got.Age.Or(0) != 41 || !got.CreatedAt.Equal(u.CreatedAt) {
		t.Fatalf("Update = %+v, %v", got, err)
	}
	u.ID = -1
	if _, err := users.Update(ctx, db, u); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Update of a missing row = %v; want ErrNotFound", err)
	}
}

func TestAnUpdatedFieldIsSetByUpdateAndByTheTriggerAndUpdateReturnsWhatIsStored(t *testing.T) {
	t.Parallel()
	db := open(t)
	u := mustInsertUser(t, db, "up@x", "Up")
	time.Sleep(5 * time.Millisecond)
	u.Name = "Up2"
	u.UpdatedAt = time.Time{} // whatever the field holds, it is never written
	got, err := users.Update(ctx, db, u)
	if err != nil {
		t.Fatal(err)
	}
	if !got.UpdatedAt.After(u.CreatedAt) {
		t.Fatalf("Update returned updated_at %v, not after created_at %v", got.UpdatedAt, u.CreatedAt)
	}
	stored, err := updatedOfUser.One(ctx, db, u.ID)
	if err != nil || !stored.Equal(got.UpdatedAt) {
		t.Fatalf("the row Update returned has updated_at %v and the table %v (%v): the trigger set it again", got.UpdatedAt, stored, err)
	}
	time.Sleep(5 * time.Millisecond)
	if _, err := touchUser.Exec(ctx, db, "Up3", u.ID); err != nil {
		t.Fatal(err)
	}
	byTrigger, err := updatedOfUser.One(ctx, db, u.ID)
	if err != nil || !byTrigger.After(stored) {
		t.Fatalf("a declared UPDATE left updated_at at %v (was %v, %v): the trigger did not set it", byTrigger, stored, err)
	}
}

func TestDeleteRemovesTheRowOfTheKeyAndAMissingRowIsErrNotFound(t *testing.T) {
	t.Parallel()
	db := open(t)
	u := mustInsertUser(t, db, "del@x", "Del")
	if err := users.Delete(ctx, db, u.ID); err != nil {
		t.Fatal(err)
	}
	if err := users.Delete(ctx, db, u.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a second Delete = %v; want ErrNotFound", err)
	}
	mustContain(t, users.Delete(ctx, db), "0 key value(s) given", "1 key column(s) (id)")
	mustContain(t, users.Delete(ctx, nil, int64(1)), "the DB is nil")
}

func TestAUUIDADateAndAULIDAreStoredAsTheirTextAndReadBack(t *testing.T) {
	t.Parallel()
	db := open(t)
	id := uuid.NewV7()
	day, _ := bites.NewDate(2026, 12, 6)
	ref := bites.NewULID(ctx)
	n, err := notes.Insert(ctx, db, Note{ID: id, Body: "b", Day: bites.Some(day), Ref: bites.Some(ref)})
	if err != nil {
		t.Fatal(err)
	}
	if n.ID != id || n.Day.Or(bites.Date{}) != day || n.Ref.Or(bites.ULID{}) != ref {
		t.Fatalf("Insert = %+v; want the uuid, the date and the ULID back", n)
	}
	q := NewQuery[string](`SELECT id || '|' || day || '|' || ref FROM notes WHERE id = $1`)
	text, err := q.One(ctx, db, id)
	if err != nil || text != id.String()+"|2026-12-06|"+uuid.UUID(ref).String() {
		t.Fatalf("stored %q, %v; want the uuid's text, YYYY-MM-DD and the ULID as a uuid's text", text, err)
	}
	byID := NewQuery[uuid.UUID](`SELECT id FROM notes WHERE id = $1`)
	got, err := byID.One(ctx, db, id)
	if err != nil || got != id {
		t.Fatalf("a scalar uuid = %v, %v", got, err)
	}
	none, err := notes.Insert(ctx, db, Note{ID: uuid.NewV7(), Body: "c"})
	if err != nil || none.Day.IsSet() || none.Ref.IsSet() {
		t.Fatalf("absent Opts = %+v, %v; want them stored NULL and read absent", none, err)
	}
}

func TestADuplicateIsA409AndAMissingReferredRowA422CarryingTheColumnsAndNoValues(t *testing.T) {
	t.Parallel()
	db := open(t)
	mustInsertUser(t, db, "dup@x", "A")
	_, err := users.Insert(ctx, db, User{Email: "dup@x", Name: "B"})
	var ce *ConstraintError
	if !errors.As(err, &ce) || ce.Kind != KindUnique || ce.Table != "users" || strings.Join(ce.Columns, ",") != "email" {
		t.Fatalf("a duplicate = %#v (%v); want a KindUnique on users (email)", ce, err)
	}
	mustContain(t, err, "main_test.go:", `sqlite.NewTable[sqlite.User]("users").Insert`, "unique violation on users (email)")
	_, err = orders.Insert(ctx, db, OrderRow{UserID: 999, Total: 1})
	if !errors.As(err, &ce) || ce.Kind != KindForeignKey || ce.Table != "" || len(ce.Columns) != 0 {
		t.Fatalf("a missing parent = %#v (%v); want a KindForeignKey with no table or columns", ce, err)
	}
	app := bites.New(bites.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	app.Public().Post("/users/{email}", func(ctx context.Context, in struct {
		Email string `path:"email"`
	}) (User, error) {
		return users.Insert(ctx, db, User{Email: in.Email, Name: "x"})
	})
	app.Public().Post("/orders/{user}", func(ctx context.Context, in struct {
		UserID int64 `path:"user"`
	}) (OrderRow, error) {
		return orders.Insert(ctx, db, OrderRow{UserID: in.UserID, Total: 1})
	})
	c := bitetest.New(t, app)
	r := c.Post("/users/dup@x", nil)
	if r.Status != 409 || !strings.Contains(r.Text(), `"columns":["email"]`) || strings.Contains(r.Text(), "dup@x") {
		t.Fatalf("answer %d %s; want a 409 naming the column and not its value", r.Status, r.Text())
	}
	r = c.Post("/orders/999", nil)
	if r.Status != 422 {
		t.Fatalf("answer %d %s; want a 422", r.Status, r.Text())
	}
}

func TestADeleteOfAReferredRowIsA409AndNotNullOrCheckIsA500Kind(t *testing.T) {
	t.Parallel()
	db := open(t)
	u := mustInsertUser(t, db, "p@x", "Parent")
	if _, err := orders.Insert(ctx, db, OrderRow{UserID: u.ID, Total: 5}); err != nil {
		t.Fatal(err)
	}
	err := users.Delete(ctx, db, u.ID)
	var ce *ConstraintError
	if !errors.As(err, &ce) || ce.Kind != KindReferenced {
		t.Fatalf("deleting a referred row = %v; want a KindReferenced", err)
	}
	if err := deleteUser.ExecOne(ctx, db, u.ID); !errors.As(err, &ce) || ce.Kind != KindReferenced {
		t.Fatalf("a declared DELETE of a referred row = %v; want a KindReferenced", err)
	}
	var st *bites.StatusError
	if !errors.As(err, &st) || st.Status != 409 {
		t.Fatalf("a referred row answers %v; want 409", st)
	}
	_, err = orders.Insert(ctx, db, OrderRow{UserID: u.ID, Total: -1})
	if !errors.As(err, &ce) || ce.Kind != KindCheck || ce.Constraint != "total_not_negative" || errors.As(err, &st) {
		t.Fatalf("a CHECK = %#v (%v); want a KindCheck named total_not_negative with no status", ce, err)
	}
	insertNull := NewStatement(`INSERT INTO users (email, name) VALUES ($1, NULL)`)
	_, err = insertNull.Exec(ctx, db, "nn@x")
	if !errors.As(err, &ce) || ce.Kind != KindNotNull || ce.Table != "users" || ce.Constraint != "name" {
		t.Fatalf("a NOT NULL = %#v (%v); want a KindNotNull of users.name", ce, err)
	}
}

func TestAWrongTypeIntoAStrictColumnIsAnErrorOfTheStatement(t *testing.T) {
	t.Parallel()
	db := open(t)
	setAge := NewStatement(`UPDATE users SET age = $1 WHERE id = $2`)
	u := mustInsertUser(t, db, "w@x", "W")
	_, err := setAge.Exec(ctx, db, "forty", u.ID)
	mustContain(t, err, "table_test.go:", "cannot store TEXT value in INTEGER column users.age")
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

func TestUpdateOfAKeyThatFindsMoreThanOneRowIsAnErrorAndATransactionRollsItBack(t *testing.T) {
	t.Parallel()
	db := open(t)
	if _, err := db.ExecContext(ctx, `CREATE TABLE dup_rows (id INTEGER NOT NULL, name TEXT NOT NULL) STRICT; INSERT INTO dup_rows VALUES (1, 'a'), (1, 'b')`); err != nil {
		t.Fatal(err)
	}
	var table *Table[dupRow]
	withOnly(t, nil, func() { table = NewTable[dupRow]("dup_rows") })
	err := WithTx(ctx, db, TxOptions{}, func(tx Tx) error {
		_, err := table.Update(ctx, tx, dupRow{ID: 1, Name: "c"})
		return err
	})
	mustContain(t, err, "sqlite.NewTable[sqlite.dupRow]", "found more than one row", "make the key column unique")
	var n int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM dup_rows WHERE name = 'c'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("rows changed after the rollback: %d, %v", n, err)
	}
}
