package sqlite

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"reflect"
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

func TestKeyAndDefaultAllowsNonIDPrimaryKey(t *testing.T) {
	db := open(t)
	if _, err := db.ExecContext(ctx, `CREATE TABLE custom_events (event_id INTEGER PRIMARY KEY, label TEXT NOT NULL) STRICT`); err != nil {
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
		t.Fatalf("Check failed for key+default non-id PK: %v", err)
	}
	got, err := tbl.Insert(ctx, db, customEvent{Label: "first"})
	if err != nil {
		t.Fatalf("Insert: %v", err)
	}
	if got.EventID <= 0 || got.Label != "first" {
		t.Fatalf("Insert = %+v; want generated EventID > 0", got)
	}
	got.Label = "updated"
	upd, err := tbl.Update(ctx, db, got)
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if upd.EventID != got.EventID || upd.Label != "updated" {
		t.Fatalf("Update = %+v", upd)
	}
	if err := tbl.Delete(ctx, db, got.EventID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
}

func TestPointerFieldsPassCheckAndRoundTripInSQLite(t *testing.T) {
	db := open(t)
	if _, err := db.ExecContext(ctx, `CREATE TABLE ptr_rows (
		id INTEGER PRIMARY KEY,
		s TEXT,
		n INTEGER,
		f REAL,
		b INTEGER,
		raw BLOB,
		at TEXT,
		uid TEXT,
		day TEXT
	) STRICT`); err != nil {
		t.Fatal(err)
	}
	type ptrRow struct {
		ID  int64 `db:",default"`
		S   *string
		N   *int64
		F   *float64
		B   *bool
		Raw *[]byte
		At  *time.Time
		UID *uuid.UUID
		Day *bites.Date
	}
	var tbl *Table[ptrRow]
	var q *Query[ptrRow]
	var err error
	withOnly(t, nil, func() {
		tbl = NewTable[ptrRow]("ptr_rows")
		q = NewQuery[ptrRow](`SELECT id, s, n, f, b, raw, at, uid, day FROM ptr_rows WHERE id = $1`)
		err = checkDecls(ctx, db)
	})
	if err != nil {
		t.Fatalf("Check failed for pointer fields: %v", err)
	}

	// Non-nil round trip.
	sVal := "hello"
	nVal := int64(42)
	fVal := 3.5
	bVal := true
	rawVal := []byte{1, 2, 3}
	atVal := time.Date(2026, 4, 5, 6, 7, 8, 123000000, time.UTC)
	uidVal := bites.NewID(ctx)
	dayVal, err := bites.NewDate(2026, 4, 5)
	if err != nil {
		t.Fatal(err)
	}
	ins, err := tbl.Insert(ctx, db, ptrRow{
		S: &sVal, N: &nVal, F: &fVal, B: &bVal, Raw: &rawVal, At: &atVal, UID: &uidVal, Day: &dayVal,
	})
	if err != nil {
		t.Fatalf("Insert non-nil: %v", err)
	}
	got, err := q.One(ctx, db, ins.ID)
	if err != nil {
		t.Fatalf("One non-nil: %v", err)
	}
	if got.S == nil || *got.S != sVal || got.N == nil || *got.N != nVal || got.F == nil || *got.F != fVal ||
		got.B == nil || !*got.B || got.Raw == nil || string(*got.Raw) != string(rawVal) ||
		got.At == nil || !got.At.Equal(atVal) || got.UID == nil || *got.UID != uidVal ||
		got.Day == nil || *got.Day != dayVal {
		t.Fatalf("non-nil round trip mismatch: %+v", got)
	}

	// Nil/NULL round trip.
	insNil, err := tbl.Insert(ctx, db, ptrRow{})
	if err != nil {
		t.Fatalf("Insert nil: %v", err)
	}
	gotNil, err := q.One(ctx, db, insNil.ID)
	if err != nil {
		t.Fatalf("One nil: %v", err)
	}
	if gotNil.S != nil || gotNil.N != nil || gotNil.F != nil || gotNil.B != nil ||
		gotNil.Raw != nil || gotNil.At != nil || gotNil.UID != nil || gotNil.Day != nil {
		t.Fatalf("expected all nil pointers for NULLs, got %+v", gotNil)
	}

	// Check refuses mismatched pointer type (e.g. *int64 on TEXT column) and double pointer.
	type badPtr struct{ S *int64 }
	withOnly(t, nil, func() {
		NewQuery[badPtr](`SELECT s FROM ptr_rows`)
		err = checkDecls(ctx, db)
	})
	mustContain(t, err, `the column "s" is TEXT and cannot be read into badPtr.S (*int64)`)

	type doublePtr struct{ S **string }
	withOnly(t, nil, func() {
		NewQuery[doublePtr](`SELECT s FROM ptr_rows`)
		err = checkDecls(ctx, db)
	})
	mustContain(t, err, `cannot be read into doublePtr.S (**string)`)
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

type document struct {
	ID    int64 `db:",default"`
	Meta  json.RawMessage
	Extra bites.Opt[json.RawMessage]
	Ref   *json.RawMessage
}

var (
	documents    = "documents"
	documentMeta = `SELECT id, meta, extra, ref FROM documents WHERE id = $1`
)

func TestARawMessageIsStoredAsTextAndReadFromIt(t *testing.T) {
	t.Parallel()
	db := open(t)
	if _, err := db.ExecContext(ctx, `CREATE TABLE documents (id INTEGER PRIMARY KEY, meta TEXT, extra TEXT, ref TEXT) STRICT`); err != nil {
		t.Fatal(err)
	}
	var tb *Table[document]
	var find *Query[document]
	var blob *Query[json.RawMessage]
	var err error
	withOnly(t, nil, func() {
		tb, find = NewTable[document](documents), NewQuery[document](documentMeta)
		blob = NewQuery[json.RawMessage](`SELECT CAST(meta AS BLOB) FROM documents WHERE id = $1`)
		err = checkDecls(ctx, db)
	})
	if err != nil {
		t.Fatal(err)
	}
	ref := json.RawMessage(`[1]`)
	in := document{Meta: json.RawMessage(`{"a":1}`), Extra: bites.Some(json.RawMessage(`"x"`)), Ref: &ref}
	stored, err := tb.Insert(ctx, db, in)
	if err != nil {
		t.Fatal(err)
	}
	got, err := find.One(ctx, db, stored.ID)
	if err != nil {
		t.Fatal(err)
	}
	extra, _ := got.Extra.Get()
	if string(got.Meta) != `{"a":1}` || string(extra) != `"x"` || got.Ref == nil || string(*got.Ref) != `[1]` {
		t.Fatalf("read %s, %s, %v", got.Meta, extra, got.Ref)
	}
	var kind string
	var a int
	if err := db.QueryRowContext(ctx, `SELECT typeof(meta), json_extract(meta, '$.a') FROM documents`).Scan(&kind, &a); err != nil || kind != "text" || a != 1 {
		t.Fatalf("stored as %s with a = %d, %v; want text", kind, a, err)
	}
	if raw, err := blob.One(ctx, db, stored.ID); err != nil || string(raw) != `{"a":1}` {
		t.Fatalf("a BLOB read into a RawMessage: %s, %v", raw, err)
	}
	// Absent, nil and nil are NULL, and NULL reads back as each.
	empty, err := tb.Insert(ctx, db, document{})
	if err != nil {
		t.Fatal(err)
	}
	if empty.Meta != nil || empty.Extra.IsSet() || empty.Ref != nil {
		t.Fatalf("a row of NULLs read %s, %v, %v", empty.Meta, empty.Extra, empty.Ref)
	}
}

type mistyped struct {
	ID    int64 `db:",default"`
	Body  []byte
	Price float64
	Meta  json.RawMessage
}

// The refusals of a Table whose field SQLite's STRICT column does not take (the refusal table of
// ADR 0007 for Pool.Check). Not parallel: it narrows the registry of declarations.
func TestCheckRefusesATableFieldWhoseColumnWouldRefuseItsWrites(t *testing.T) {
	db := open(t)
	if _, err := db.ExecContext(ctx, `CREATE TABLE mistyped (id INTEGER PRIMARY KEY, body TEXT, price INTEGER, meta BLOB) STRICT`); err != nil {
		t.Fatal(err)
	}
	var err error
	withOnly(t, nil, func() {
		NewTable[mistyped]("mistyped")
		err = checkDecls(ctx, db)
	})
	mustContain(t, err, "table_test.go:",
		`the column "body" of mistyped is TEXT and mistyped.Body ([]byte) is written as a BLOB`,
		`the column "price" of mistyped is INTEGER and mistyped.Price (float64) is written as a REAL`,
		`the column "meta" of mistyped is BLOB and mistyped.Meta (jsontext.Value) is written as TEXT`)
	// A query only reads, so the same columns are accepted.
	withOnly(t, nil, func() {
		NewQuery[mistyped](`SELECT id, body, price, meta FROM mistyped WHERE price IS NOT NULL`)
		err = checkDecls(ctx, db)
	})
	if err != nil {
		t.Fatalf("a query that reads a TEXT column into []byte, an INTEGER one into float64 and a BLOB into JSON: %v", err)
	}
}
