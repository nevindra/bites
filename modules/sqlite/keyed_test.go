package sqlite

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/nevindra/bites"
)

var (
	ordersOfUsers  = NewKeyed[int64, OrderRow](`SELECT id, user_id, total, note, created_at FROM orders WHERE user_id IN (SELECT value FROM json_each($1)) ORDER BY id`, "user_id")
	bigOrdersOf    = NewKeyed[int64, OrderRow](`SELECT id, user_id, total, note, created_at FROM orders WHERE user_id IN (SELECT value FROM json_each($1)) AND total >= $2 ORDER BY id`, "user_id")
	ordersLeakKeys = NewKeyed[int64, OrderRow](`SELECT id, user_id, total, note, created_at FROM orders WHERE user_id IN (SELECT value FROM json_each($1)) OR total = 999 ORDER BY id`, "user_id")
)

// keyedSetup is three users, the first with orders of 5, 10 and 15, the second with none, and the
// third with one of 20.
func keyedSetup(t *testing.T) (DB, []User) {
	db := open(t)
	var us []User
	for i := range 3 {
		u, err := users.Insert(ctx, db, User{Email: fmt.Sprintf("keyed%d@x", i), Name: "keyed"})
		if err != nil {
			t.Fatal(err)
		}
		us = append(us, u)
	}
	for _, o := range []OrderRow{{UserID: us[0].ID, Total: 5}, {UserID: us[0].ID, Total: 10}, {UserID: us[2].ID, Total: 20}, {UserID: us[0].ID, Total: 15}} {
		if _, err := orders.Insert(ctx, db, o); err != nil {
			t.Fatal(err)
		}
	}
	return db, us
}

func totals(os []OrderRow) []int64 {
	out := []int64{}
	for _, o := range os {
		out = append(out, o.Total)
	}
	return out
}

func TestLoadReadsTheRowsOfEveryKeyInOneStatementInTheSQLsOrderWithEveryKeyPresent(t *testing.T) {
	db, us := keyedSetup(t)
	var ran []string
	obs := Observe(db, func(_ context.Context, e Event) { ran = append(ran, e.Where) })
	got, err := ordersOfUsers.Load(ctx, obs, []int64{us[0].ID, us[1].ID, us[2].ID, us[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(ran) != 1 || !strings.Contains(ran[0], "sqlite.NewKeyed[int64, sqlite.OrderRow]") {
		t.Errorf("three keys are one statement: %v", ran)
	}
	if len(got) != 3 || !slices.Equal(totals(got[us[0].ID]), []int64{5, 10, 15}) || !slices.Equal(totals(got[us[2].ID]), []int64{20}) {
		t.Errorf("the rows of each key in the SQL's order: %v", got)
	}
	if none, ok := got[us[1].ID]; !ok || none == nil || len(none) != 0 {
		t.Errorf("a key with no row is present with an empty slice, never nil: %#v %v", none, ok)
	}
	big, err := bigOrdersOf.Load(ctx, db, []int64{us[0].ID}, int64(10))
	if err != nil || !slices.Equal(totals(big[us[0].ID]), []int64{10, 15}) {
		t.Errorf("the arguments after the keys fill $2: %v %v", big, err)
	}
	authors, err := usersByID.Load(ctx, db, []int64{us[2].ID, us[0].ID})
	if err != nil || len(authors[us[2].ID]) != 1 || authors[us[2].ID][0].Email != "keyed2@x" {
		t.Errorf("one row of each key: %v %v", authors, err)
	}
}

func TestLoadOfNoKeySendsNothingAndARowOfAKeyNotAskedOrTooManyKeysIsAnError(t *testing.T) {
	db, us := keyedSetup(t)
	var ran int
	obs := Observe(db, func(context.Context, Event) { ran++ })
	got, err := ordersOfUsers.Load(ctx, obs, nil)
	if err != nil || got == nil || len(got) != 0 || ran != 0 {
		t.Errorf("no key: %v %v, %d statements", got, err, ran)
	}
	if _, err := orders.Insert(ctx, db, OrderRow{UserID: us[1].ID, Total: 999}); err != nil {
		t.Fatal(err)
	}
	_, err = ordersLeakKeys.Load(ctx, db, []int64{us[0].ID})
	if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("read a row whose user_id is %d, which was not among the keys", us[1].ID)) || !strings.Contains(err.Error(), "keyed_test.go:") {
		t.Errorf("a row of another key: %v", err)
	}
	_, err = ordersOfUsers.Load(ctx, db, make([]int64, MaxKeys+1))
	if err == nil || !strings.Contains(err.Error(), "given 10001 keys, more than the 10000 one load takes") {
		t.Errorf("too many keys: %v", err)
	}
	if _, err := bigOrdersOf.Load(ctx, db, []int64{1}); err == nil || !strings.Contains(err.Error(), "takes 2 arguments") {
		t.Errorf("a missing $2: %v", err)
	}
	if _, err := ordersOfUsers.Load(ctx, nil, []int64{1}); err == nil || !strings.Contains(err.Error(), "the DB is nil") {
		t.Errorf("a nil DB: %v", err)
	}
}

type keyedOptKey struct {
	ID     int64
	UserID bites.Opt[int64]
}

type keyedTextKey struct {
	ID     int64
	UserID string
}

func TestNewKeyedRefusesWhatCannotGroupRowsByTheKeyNamingTheLine(t *testing.T) {
	for _, c := range []struct {
		name string
		fn   func()
		want []string
	}{
		{"no $1", func() { NewKeyed[int64, OrderRow](`SELECT * FROM orders`, "user_id") }, []string{"keyed_test.go:", "does not read json_each($1)", "WHERE user_id IN (SELECT value FROM json_each($1))"}},
		{"a scalar T", func() {
			NewKeyed[int64, int64](`SELECT id FROM orders WHERE id IN (SELECT value FROM json_each($1))`, "id")
		}, []string{"is one value, not a row"}},
		{"a key not in T", func() {
			NewKeyed[int64, OrderRow](`SELECT * FROM orders WHERE user_id IN (SELECT value FROM json_each($1))`, "owner_id")
		}, []string{`the key column "owner_id" is not a column of sqlite.OrderRow`}},
		{"a key that may be NULL", func() {
			NewKeyed[int64, keyedOptKey](`SELECT id, user_id FROM orders WHERE user_id IN (SELECT value FROM json_each($1))`, "user_id")
		}, []string{"which may be NULL", "make the field int64"}},
		{"a key of another type", func() {
			NewKeyed[int64, keyedTextKey](`SELECT id, user_id FROM orders WHERE user_id IN (SELECT value FROM json_each($1))`, "user_id")
		}, []string{"the keys are int64", "sqlite.NewKeyed[string, sqlite.keyedTextKey]"}},
	} {
		func() {
			defer func() {
				msg := fmt.Sprint(recover())
				for _, w := range c.want {
					if !strings.Contains(msg, w) {
						t.Errorf("%s: the panic %q does not contain %q", c.name, msg, w)
					}
				}
			}()
			withOnly(t, nil, c.fn)
		}()
	}
}

func TestAKeyedThatReadsItsKeysWithJSONEachFitsTheDatabase(t *testing.T) {
	db := open(t)
	var err error
	withOnly(t, nil, func() {
		NewKeyed[int64, OrderRow](`SELECT id, user_id, total, note, created_at FROM orders WHERE user_id IN (SELECT value FROM json_each( $1 )) ORDER BY id`, "user_id")
		NewKeyed[int64, OrderRow](`SELECT o.id, o.user_id, o.total, o.note, o.created_at FROM orders o JOIN json_each($1) k ON k.value = o.user_id`, "user_id")
		err = checkDecls(ctx, db)
	})
	if err != nil {
		t.Fatal(err)
	}
}

type keyedNote struct {
	ID   uuid.UUID
	Body string
}

type keyedULIDNote struct {
	ID   bites.ULID
	Body string
}

var (
	notesByIDOnly = NewKeyed[uuid.UUID, keyedNote](`SELECT id, body FROM notes WHERE id IN (SELECT value FROM json_each($1))`, "id")
	notesByULID   = NewKeyed[bites.ULID, keyedULIDNote](`SELECT id, body FROM notes WHERE id IN (SELECT value FROM json_each($1))`, "id")
	insertKeyNote = NewStatement(`INSERT INTO notes (id, body) VALUES ($1, $2)`)
)

func TestLoadTakesTheKeysAnApplicationMakesForAUUIDColumn(t *testing.T) {
	db := open(t)
	a, b := bites.NewID(ctx), bites.NewID(ctx)
	for i, id := range []uuid.UUID{a, b} {
		if _, err := insertKeyNote.Exec(ctx, db, id, fmt.Sprint("note ", i)); err != nil {
			t.Fatal(err)
		}
	}
	got, err := notesByIDOnly.Load(ctx, db, []uuid.UUID{b, a})
	if err != nil || len(got[a]) != 1 || got[a][0].Body != "note 0" || len(got[b]) != 1 {
		t.Fatalf("uuid.UUID keys: %v %v", got, err)
	}
	u := bites.NewULID(ctx)
	if _, err := insertKeyNote.Exec(ctx, db, u, "a ulid"); err != nil {
		t.Fatal(err)
	}
	byULID, err := notesByULID.Load(ctx, db, []bites.ULID{u})
	if err != nil || len(byULID[u]) != 1 || byULID[u][0].Body != "a ulid" {
		t.Fatalf("bites.ULID keys: %v %v", byULID, err)
	}
	var cerr error
	withOnly(t, []declared{notesByIDOnly, notesByULID}, func() { cerr = checkDecls(ctx, db) })
	if cerr != nil {
		t.Errorf("Check of uuid and ULID keys: %v", cerr)
	}
}

type meeting struct {
	At   time.Time
	Name string
}

func TestLoadGivesTheRowsOfATimeKeyToTheTimeThatWasGiven(t *testing.T) {
	t.Parallel()
	db := open(t)
	if _, err := db.ExecContext(ctx, `CREATE TABLE meetings (at TEXT NOT NULL, name TEXT NOT NULL) STRICT`); err != nil {
		t.Fatal(err)
	}
	var meetings *Keyed[time.Time, meeting]
	withOnly(t, nil, func() {
		meetings = NewKeyed[time.Time, meeting](`SELECT at, name FROM meetings WHERE at IN (SELECT value FROM json_each($1))`, "at")
	})
	// The clock's reading, below a millisecond and in a zone of its own.
	now := time.Now().In(time.FixedZone("wib", 7*3600)).Truncate(time.Second).Add(123456789)
	utc := now.UTC()
	absent := now.Add(time.Hour)
	if _, err := db.ExecContext(ctx, `INSERT INTO meetings VALUES ($1, 'standup')`, now); err != nil {
		t.Fatal(err)
	}
	got, err := meetings.Load(ctx, db, []time.Time{now, utc, absent})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || len(got[now]) != 1 || len(got[utc]) != 1 || got[absent] == nil || len(got[absent]) != 0 {
		t.Fatalf("got %v; want the meeting under both forms of its instant and an empty slice for the other", got)
	}
}
