package pg

import (
	"fmt"
	"testing"

	"github.com/nevindra/bites"
)

var (
	firstN    = NewQuery[User](`SELECT id, email, name, age, created_at FROM users WHERE name = 'alloc' ORDER BY id LIMIT $1`)
	firstNIDs = NewQuery[int64](`SELECT id FROM users WHERE name = 'alloc' ORDER BY id LIMIT $1`)
)

// allocSetup is a transaction holding 101 users named alloc, every other one with an age.
func allocSetup(t *testing.T) DB {
	db := begin(t)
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

// ADR 0099, What it costs: the allocations a row of All costs, with the plan kept by the
// declaration and with a plan built for every call, and what One and Insert cost in all. The
// numbers include pgx's own (the rows, the strings of a text column, the time of a timestamptz);
// the bounds below are the measured numbers, so a change that raises one fails here and states its
// new number in the ADR.
func TestTheAllocationsOfAReadAndAWriteStayWhereTheADRStatesThem(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	db := allocSetup(t)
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
	t.Logf("All of int64: %.1f a further row; One with no row: %.0f; Insert of a User: %.0f; an empty pg.WithTx (a savepoint): %.0f", rowScalar, one, insert, empty)
	for _, c := range []struct {
		name     string
		got, max float64
	}{
		{"a further row of All of User", rowCached, 4.5},
		{"a further row of All of int64", rowScalar, 0.5},
		{"a call of All of one User", oneCall, 24},
		{"One with no row", one, 10},
		{"Insert of a User", insert, 30},
		{"an empty pg.WithTx", empty, 12},
		{"a Keyed.Load of one key", loadOne, 30},
		{"a further key of a Keyed.Load", loadKey, 5.5},
	} {
		if c.got > c.max {
			t.Errorf("%s costs %.1f allocations, more than the %.1f ADR 0099 states: say the new number and why in the ADR, then raise the bound", c.name, c.got, c.max)
		}
	}
}
