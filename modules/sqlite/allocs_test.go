package sqlite

import (
	"context"
	"fmt"
	"testing"

	"github.com/nevindra/bites"
)

var (
	firstN    = NewQuery[User](`SELECT id, email, name, age, created_at, updated_at FROM users WHERE name = 'alloc' ORDER BY id LIMIT $1`)
	firstNIDs = NewQuery[int64](`SELECT id FROM users WHERE name = 'alloc' ORDER BY id LIMIT $1`)
)

// allocSetup is a pool, with Open's default Options, holding 101 users named alloc, every other
// one with an age.
func allocSetup(t *testing.T, o Options) *Pool {
	db := openWith(t, o)
	for i := range 101 {
		u := User{Email: fmt.Sprintf("alloc%d@x", i), Name: "alloc"}
		if i%2 == 0 {
			u.Age = bites.Some(i)
		}
		if _, err := users.Insert(ctx, db, u); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

// ADR 0122, What it costs: the allocations a row of All costs, with the plan kept by the
// declaration and with a plan built for every call, and what One, Insert, Tx and Load cost in
// all, through a pool with Open's default Options (its log of slow statements on). The numbers
// include database/sql's and modernc's own (the rows, the strings of a text column, the
// arguments), which are 22 for a QueryRow of an integer and a text
// (docs/research/sqlite-modernc); the bounds below are the measured numbers, so a change that
// raises one fails here and states its new number in the ADR.
func TestTheAllocationsOfAReadAndAWriteStayWhereTheADRStatesThem(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	if testing.Short() {
		t.Skip("a measurement, skipped by -short")
	}
	db := allocSetup(t, Options{})
	per := func(fn func(n int64)) (one, perRow float64) {
		one = testing.AllocsPerRun(50, func() { fn(1) })
		hundredAndOne := testing.AllocsPerRun(50, func() { fn(101) })
		return one, (hundredAndOne - one) / 100
	}
	all := func(n int64) {
		if _, err := firstN.All(ctx, db, n); err != nil {
			t.Fatal(err)
		}
	}
	ids := func(n int64) {
		if _, err := firstNIDs.All(ctx, db, n); err != nil {
			t.Fatal(err)
		}
	}
	oneCall, rowCached := per(all)
	noPlanCache = true
	oneUncached, rowUncached := per(all)
	noPlanCache = false
	_, rowScalar := per(ids)
	one := testing.AllocsPerRun(50, func() {
		if _, err := findUser.One(ctx, db, int64(-1)); err == nil {
			t.Fatal("found user -1")
		}
	})
	emails := make([]string, 60)
	for i := range emails {
		emails[i] = fmt.Sprintf("insert%d@x", i)
	}
	next := 0
	insert := testing.AllocsPerRun(50, func() {
		if _, err := users.Insert(ctx, db, User{Email: emails[next], Name: "b"}); err != nil {
			t.Fatal(err)
		}
		next++
	})
	empty := testing.AllocsPerRun(50, func() {
		if err := WithTx(ctx, db, TxOptions{}, func(tx Tx) error { return nil }); err != nil {
			t.Fatal(err)
		}
	})
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	savepoint := testing.AllocsPerRun(50, func() {
		if err := WithTx(ctx, tx, TxOptions{}, func(tx Tx) error { return nil }); err != nil {
			t.Fatal(err)
		}
	})
	tx.Rollback()
	allocIDs, err := firstNIDs.All(ctx, db, 101)
	if err != nil {
		t.Fatal(err)
	}
	loadOne := testing.AllocsPerRun(50, func() {
		if _, err := usersByID.Load(ctx, db, allocIDs[:1]); err != nil {
			t.Fatal(err)
		}
	})
	loadAll := testing.AllocsPerRun(50, func() {
		if _, err := usersByID.Load(ctx, db, allocIDs); err != nil {
			t.Fatal(err)
		}
	})
	loadKey := (loadAll - loadOne) / 100
	t.Logf("Keyed.Load of User by id: %.0f allocations for one key, %.1f a further key with its row", loadOne, loadKey)
	t.Logf("All of User: %.0f allocations for a call of one row, %.1f a further row with the plan kept; %.0f and %.1f with a plan built for each call", oneCall, rowCached, oneUncached, rowUncached)
	t.Logf("All of int64: %.1f a further row; One with no row: %.0f; Insert of a User: %.0f; an empty sqlite.WithTx: %.0f, as a savepoint: %.0f", rowScalar, one, insert, empty, savepoint)
	for _, c := range []struct {
		name     string
		got, max float64
	}{
		{"a further row of All of User", rowCached, maxFurtherUserRow},
		{"a further row of All of int64", rowScalar, maxFurtherIntRow},
		{"a call of All of one User", oneCall, maxAllOfOneUser},
		{"One with no row", one, maxOneNoRow},
		{"Insert of a User", insert, maxInsertUser},
		{"an empty sqlite.WithTx", empty, maxEmptyTx},
		{"an empty sqlite.WithTx as a savepoint", savepoint, maxEmptySavepoint},
		{"a Keyed.Load of one key", loadOne, maxLoadOne},
		{"a further key of a Keyed.Load", loadKey, maxFurtherKey},
	} {
		if c.got > c.max {
			t.Errorf("%s costs %.1f allocations, more than the %.1f ADR 0122 states: say the new number and why in the ADR, then raise the bound", c.name, c.got, c.max)
		}
	}
}

// ADR 0122: what observing costs, measured with a statement of one row through the pool.
func TestTheAllocationsOfObservingAStatementStayWhereTheADRStatesThem(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	if testing.Short() {
		t.Skip("a measurement, skipped by -short")
	}
	bare := openWith(t, Options{SlowQuery: -1})
	seeded := mustInsertUser(t, bare, "observe-allocs@x", "alloc-observe")
	measure := func(db DB) float64 {
		return testing.AllocsPerRun(100, func() {
			if _, err := findUser.One(ctx, db, seeded.ID); err != nil {
				t.Fatal(err)
			}
		})
	}
	logged := Open(bare.path, Options{})
	defer logged.Close()
	var m int
	both := Open(bare.path, Options{Observers: []Observer{func(context.Context, Event) { m++ }}})
	defer both.Close()
	var n int
	counted := Observe(bare, func(context.Context, Event) { n++ })
	base, withLog, withBoth, wrapped := measure(bare), measure(logged), measure(both), measure(counted)
	raw := testing.AllocsPerRun(100, func() {
		var e, nm string
		var id int64
		var age, c, u any
		if err := bare.db.QueryRowContext(ctx, `SELECT id, email, name, age, created_at, updated_at FROM users WHERE id = $1`, seeded.ID).Scan(&id, &e, &nm, &age, &c, &u); err != nil {
			t.Fatal(err)
		}
	})
	t.Logf("One of a User through the pool: %.0f allocations with nothing observing, %.0f with the default log of Open (nothing slow), %.0f with the log and one of Options.Observers, %.0f through Observe; database/sql's own QueryRow of the same row: %.0f", base, withLog, withBoth, wrapped, raw)
	if d := withLog - base; d > maxObservedByLog {
		t.Errorf("the default log of Open adds %.0f allocations to a statement, more than the %.0f ADR 0122 states: say the new number and why in the ADR, then raise the bound", d, float64(maxObservedByLog))
	}
	if d := wrapped - base; d > maxObserveWrapper {
		t.Errorf("Observe adds %.0f allocations to a statement, more than the %.0f ADR 0122 states: say the new number and why in the ADR, then raise the bound", d, float64(maxObserveWrapper))
	}
	if d := withBoth - withLog; d > 0 {
		t.Errorf("an Observer of Options.Observers beside the default log adds %.0f allocations to a statement, more than the 0 ADR 0122 states", d)
	}
	if n == 0 || m == 0 {
		t.Error("Observe or Options.Observers told its function of nothing")
	}
}

// The bounds, measured on the dev machine (Go 1.27.4, modernc.org/sqlite v1.63.0) and stated in
// ADR 0122: the same in three runs, and with -race but where a line says otherwise.
const (
	maxFurtherUserRow = 10.5 // measured 10.1: database/sql copies each text column, and two times are parsed
	maxFurtherIntRow  = 0.5  // measured 0.1
	maxAllOfOneUser   = 51   // measured 51
	maxOneNoRow       = 32   // measured 32
	maxInsertUser     = 61   // measured 61
	maxEmptyTx        = 16   // measured 16
	maxEmptySavepoint = 18   // measured 17 while fewer than 100 savepoints were made, 18 after: strconv gives a static string below 100
	maxLoadOne        = 61   // measured 61
	maxFurtherKey     = 11.5 // measured 11.1
	maxObservedByLog  = 1    // measured 1: the rows the pool's Observers count
	maxObserveWrapper = 1    // measured 0
)
