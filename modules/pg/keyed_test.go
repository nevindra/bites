package pg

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
	ordersOfUsers  = NewKeyed[int64, OrderRow](`SELECT id, user_id, total, note, created_at FROM orders WHERE user_id = ANY($1) ORDER BY id`, "user_id")
	bigOrdersOf    = NewKeyed[int64, OrderRow](`SELECT id, user_id, total, note, created_at FROM orders WHERE user_id = ANY($1) AND total >= $2 ORDER BY id`, "user_id")
	usersByID      = NewKeyed[int64, User](`SELECT id, email, name, age, created_at FROM users WHERE id = ANY($1)`, "id")
	ordersLeakKeys = NewKeyed[int64, OrderRow](`SELECT id, user_id, total, note, created_at FROM orders WHERE user_id = ANY($1) OR total = 999 ORDER BY id`, "user_id")
)

// keyedSetup is three users, the first with orders of 5, 10 and 15, the second with none, and the
// third with one of 20.
func keyedSetup(t *testing.T) (DB, []User) {
	db := begin(t)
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
	if len(ran) != 1 || !strings.Contains(ran[0], "pg.NewKeyed[int64, pg.OrderRow]") {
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
		{"no $1", func() { NewKeyed[int64, OrderRow](`SELECT * FROM orders`, "user_id") }, []string{"keyed_test.go:", "has no $1", "WHERE user_id = ANY($1)"}},
		{"a scalar T", func() { NewKeyed[int64, int64](`SELECT id FROM orders WHERE id = ANY($1)`, "id") }, []string{"is one value, not a row"}},
		{"a key not in T", func() { NewKeyed[int64, OrderRow](`SELECT * FROM orders WHERE user_id = ANY($1)`, "owner_id") }, []string{`the key column "owner_id" is not a column of pg.OrderRow`}},
		{"a key that may be NULL", func() {
			NewKeyed[int64, keyedOptKey](`SELECT id, user_id FROM orders WHERE user_id = ANY($1)`, "user_id")
		}, []string{"which may be NULL", "make the field int64"}},
		{"a key of another type", func() {
			NewKeyed[int64, keyedTextKey](`SELECT id, user_id FROM orders WHERE user_id = ANY($1)`, "user_id")
		}, []string{"the keys are int64", "pg.NewKeyed[string, pg.keyedTextKey]"}},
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

func TestCheckHoldsTheKeysOfAKeyedToAnArrayOfTheirColumnsType(t *testing.T) {
	db := begin(t)
	var err error
	withOnly(t, nil, func() {
		NewKeyed[int64, OrderRow](`SELECT id, user_id, total, note, created_at FROM orders WHERE user_id = $1`, "user_id")
		NewKeyed[int64, OrderRow](`SELECT id, user_id, total, note, created_at FROM orders WHERE note = ANY($1)`, "user_id")
		NewKeyed[int64, OrderRow](`SELECT id, user_id, total, note, created_at FROM orders WHERE user_id = ANY($1)`, "user_id")
		err = checkDecls(ctx, db)
	})
	msg := fmt.Sprint(err)
	for _, want := range []string{"2 of 3 declarations do not fit", "$1 is int8, one value, and Load sends the keys as an array: write the condition as key_column = ANY($1)", "$1 is an array of text, and the keys are int64"} {
		if !strings.Contains(msg, want) {
			t.Errorf("the error lacks %q:\n%s", want, msg)
		}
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
	notesByID     = NewKeyed[uuid.UUID, keyedNote](`SELECT id, body FROM notes WHERE id = ANY($1)`, "id")
	notesByULID   = NewKeyed[bites.ULID, keyedULIDNote](`SELECT id, body FROM notes WHERE id = ANY($1)`, "id")
	insertKeyNote = NewStatement(`INSERT INTO notes (id, body) VALUES ($1, $2)`)
)

func TestLoadTakesTheKeysAnApplicationMakesForAUUIDColumn(t *testing.T) {
	db := begin(t)
	a, b := bites.NewID(ctx), bites.NewID(ctx)
	for i, id := range []uuid.UUID{a, b} {
		if _, err := insertKeyNote.Exec(ctx, db, id, fmt.Sprint("note ", i)); err != nil {
			t.Fatal(err)
		}
	}
	got, err := notesByID.Load(ctx, db, []uuid.UUID{b, a})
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
	withOnly(t, []declared{notesByID, notesByULID}, func() { cerr = checkDecls(ctx, db) })
	if cerr != nil {
		t.Errorf("Check holds uuid and ULID keys to a uuid[] $1: %v", cerr)
	}
}

type stampRow struct {
	ID int64
	At time.Time
}

var (
	stampsAt   = NewKeyed[time.Time, stampRow](`SELECT id, at FROM stamps WHERE at = ANY($1) ORDER BY id`, "at")
	stampsWall = NewKeyed[time.Time, stampRow](`SELECT id, wall AS at FROM stamps WHERE wall = ANY($1) ORDER BY id`, "at")
	stampsDay  = NewKeyed[time.Time, stampRow](`SELECT id, day AS at FROM stamps WHERE day = ANY($1) ORDER BY id`, "at")
)

func addStamp(t *testing.T, db DB, id int64, at, wall, day time.Time) {
	t.Helper()
	if _, err := db.Exec(ctx, `INSERT INTO stamps (id, at, wall, day) VALUES ($1, $2, $3, $4)`, id, at, wall, day); err != nil {
		t.Fatal(err)
	}
}

func ids(rows []stampRow) []int64 {
	out := []int64{}
	for _, r := range rows {
		out = append(out, r.ID)
	}
	return out
}

func TestATimeKeyOfATimestamptzColumnFindsItsRowsInWhateverZoneAndPrecisionItIsGiven(t *testing.T) {
	db := begin(t)
	zone := time.FixedZone("wib", 7*3600)
	at := time.Date(2026, 3, 4, 5, 6, 7, 123456000, time.UTC)
	now := time.Now() // carries a monotonic reading and, on Linux, nanoseconds
	addStamp(t, db, 1, at, at, at)
	addStamp(t, db, 2, now, at, at)
	for name, key := range map[string]time.Time{
		"a UTC key of the column's precision": at,
		"a key in another zone":               at.In(zone),
		"a key finer than a microsecond":      at.Add(400 * time.Nanosecond),
	} {
		got, err := stampsAt.Load(ctx, db, []time.Time{key})
		if err != nil || !slices.Equal(ids(got[key]), []int64{1}) {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
	got, err := stampsAt.Load(ctx, db, []time.Time{now})
	if err != nil || !slices.Equal(ids(got[now]), []int64{2}) {
		t.Errorf("a key read from the clock: %v %v", got, err)
	}
	twins := []time.Time{at, at.In(zone), at.Add(400 * time.Nanosecond)}
	got, err = stampsAt.Load(ctx, db, twins)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range twins {
		if !slices.Equal(ids(got[k]), []int64{1}) {
			t.Errorf("keys that are one stored instant each get its rows: %v", got)
		}
	}
}

func TestATimeKeyOfATimestampOrDateColumnIsMatchedByTheWallClockPostgresStores(t *testing.T) {
	db := begin(t)
	zone := time.FixedZone("wib", 7*3600)
	// 10:00 in wib is 03:00 UTC: a timestamp column keeps the 10:00, a date column the 4th.
	a := time.Date(2026, 3, 4, 10, 0, 0, 400, zone)
	b := time.Date(2026, 3, 4, 3, 0, 0, 0, time.UTC)
	addStamp(t, db, 1, a, a, a)
	addStamp(t, db, 2, b, b, b.AddDate(0, 0, 1))
	got, err := stampsWall.Load(ctx, db, []time.Time{a, b})
	if err != nil || !slices.Equal(ids(got[a]), []int64{1}) || !slices.Equal(ids(got[b]), []int64{2}) {
		t.Errorf("a timestamp column, two zones of one instant are two stored values: %v %v", got, err)
	}
	got, err = stampsDay.Load(ctx, db, []time.Time{a})
	if err != nil || !slices.Equal(ids(got[a]), []int64{1}) {
		t.Errorf("a date column: %v %v", got, err)
	}
}

type Mood string

type feeling struct {
	ID int64 `db:",key"`
	M  Mood
}

// pgx does not know an enum's OID, so a slice of a named string type has no encode plan: it is
// sent as the []string it is.
func TestASliceOfAStringKindIsSentAsTextToAnEnumArray(t *testing.T) {
	db := begin(t)
	execAll(t, db, `CREATE TYPE mood AS ENUM ('ok', 'sad');
CREATE TABLE feelings (id bigint PRIMARY KEY, m mood NOT NULL, ms mood[] NOT NULL);
INSERT INTO feelings VALUES (1, 'ok', ARRAY['sad']::mood[])`)
	withOnly(t, nil, func() {
		byMood := NewKeyed[Mood, feeling](`SELECT id, m FROM feelings WHERE m = ANY($1) ORDER BY id`, "m")
		any := NewQuery[int64](`SELECT id FROM feelings WHERE ms && $1 ORDER BY id`)
		if err := checkDecls(ctx, db); err != nil {
			t.Fatal(err)
		}
		got, err := byMood.Load(ctx, db, []Mood{"ok", "sad"})
		if err != nil || len(got["ok"]) != 1 || len(got["sad"]) != 0 {
			t.Fatalf("Load by enum keys: %v %v", got, err)
		}
		for name, arg := range map[string]interface{}{"a slice": []Mood{"sad"}, "an Opt of one": bites.Some([]Mood{"sad"})} {
			ids, err := any.All(ctx, db, arg)
			if err != nil || !slices.Equal(ids, []int64{1}) {
				t.Errorf("%s: %v %v", name, ids, err)
			}
		}
	})
}

type textKeyed struct {
	ID   string
	Body string
}

// Postgres answers a uuid in lower case with hyphens, and a char(n) padded with spaces, whatever
// form the key was given in.
func TestLoadMatchesAStringKeyInTheFormItsColumnStores(t *testing.T) {
	db := begin(t)
	id := bites.NewID(ctx)
	if _, err := insertKeyNote.Exec(ctx, db, id, "note"); err != nil {
		t.Fatal(err)
	}
	execAll(t, db, `CREATE TABLE codes (id char(6) PRIMARY KEY, body text NOT NULL); INSERT INTO codes VALUES ('ab', 'code')`)
	withOnly(t, nil, func() {
		byID := NewKeyed[string, textKeyed](`SELECT id, body FROM notes WHERE id = ANY($1)`, "id")
		keys := []string{strings.ToUpper(id.String()), id.String(), strings.ReplaceAll(id.String(), "-", "")}
		got, err := byID.Load(ctx, db, keys)
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range keys {
			if len(got[k]) != 1 {
				t.Errorf("the key %s has %d rows, want 1", k, len(got[k]))
			}
		}
		byCode := NewKeyed[string, textKeyed](`SELECT id, body FROM codes WHERE id = ANY($1)`, "id")
		codes, err := byCode.Load(ctx, db, []string{"ab"})
		if err != nil || len(codes["ab"]) != 1 {
			t.Fatalf("a char(6) key: %v %v", codes, err)
		}
	})
}
