package sqlite

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
)

var (
	seedAccount = NewStatement(`INSERT INTO accounts (id, balance) VALUES ($1, $2) ON CONFLICT (id) DO NOTHING`)
	accountByID = NewQuery[Account](`SELECT id, balance FROM accounts WHERE id = $1`)
)

func seedTwoAccounts(ctx context.Context, tx DB) error {
	for _, id := range []int64{9001, 9002} {
		if _, err := seedAccount.Exec(ctx, tx, id, int64(10)); err != nil {
			return err
		}
	}
	return nil
}

func seedFailing(ctx context.Context, tx DB) error {
	if _, err := seedAccount.Exec(ctx, tx, int64(9003), int64(10)); err != nil {
		return err
	}
	return errors.New("the plans file was not found")
}

func TestSeedRunsTheSeedsInOneTransactionAndRunningThemAgainChangesNothing(t *testing.T) {
	t.Parallel()
	db := open(t)
	for range 2 {
		if err := Seed(ctx, db, seedTwoAccounts); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := accountByID.All(ctx, db, int64(9001))
	if err != nil || len(rows) != 1 || rows[0].Balance != 10 {
		t.Fatalf("account 9001 = %v, %v; want the one row the seed wrote", rows, err)
	}
}

func TestSeedThatFailsLeavesNoneOfTheSeedsAppliedAndNamesTheFunctionThatFailed(t *testing.T) {
	t.Parallel()
	db := open(t)
	err := Seed(ctx, db, seedTwoAccounts, seedFailing)
	mustContain(t, err, "seed_test.go:", "sqlite.Seed", "seed 2 of 2", "seedFailing", "none of them was applied", "the plans file was not found")
	for _, id := range []int64{9001, 9003} {
		if rows, _ := accountByID.All(ctx, db, id); len(rows) != 0 {
			t.Errorf("account %d was kept by a seed that did not complete", id)
		}
	}
}

func TestSeedRefusesANilDBNoSeedAndANilSeedBeforeRunningAnything(t *testing.T) {
	t.Parallel()
	db := open(t)
	mustContain(t, Seed(ctx, nil, seedTwoAccounts), "the DB is nil")
	mustContain(t, Seed(ctx, db), "no seed was given")
	mustContain(t, Seed(ctx, db, seedTwoAccounts, nil), "seed 2 of 2 is nil")
	if rows, _ := accountByID.All(ctx, db, int64(9001)); len(rows) != 0 {
		t.Error("a seed ran before the nil one was refused")
	}
}

// ---- factories

var userFactory = NewFactory(users, func(n int) User {
	return User{Email: fmt.Sprintf("factory%d@example.test", n), Name: fmt.Sprintf("Factory %d", n)}
})

func TestAFactoryNumbersEachRowFromOneAndAppliesTheOverridesInOrder(t *testing.T) {
	t.Parallel()
	f := NewFactory(users, func(n int) User { return User{Email: fmt.Sprintf("n%d@x", n), Name: "N"} })
	a, b := f.Make(), f.Make(func(u *User) { u.Name = "first" }, func(u *User) { u.Name += " then second" })
	if a.Email != "n1@x" || b.Email != "n2@x" || b.Name != "first then second" || a.Name != "N" {
		t.Fatalf("Make = %+v, %+v", a, b)
	}
}

func TestAFactoryNumbersAreDistinctWhenRowsAreMadeFromManyGoroutines(t *testing.T) {
	t.Parallel()
	f := NewFactory(users, func(n int) User { return User{Email: fmt.Sprint(n)} })
	var mu sync.Mutex
	seen := map[string]bool{}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				e := f.Make().Email
				mu.Lock()
				if seen[e] {
					t.Errorf("number %s was given twice", e)
				}
				seen[e] = true
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if len(seen) != 400 {
		t.Fatalf("%d distinct numbers, want 400", len(seen))
	}
}

func TestAFactoryInsertsThroughTheTableAndReturnsTheRowAsStoredWithItsDefaults(t *testing.T) {
	t.Parallel()
	db := open(t)
	u, err := userFactory.Insert(ctx, db, func(u *User) { u.Name = "Overridden" })
	if err != nil {
		t.Fatal(err)
	}
	if u.ID == 0 || u.CreatedAt.IsZero() || u.Name != "Overridden" || !strings.HasSuffix(u.Email, "@example.test") {
		t.Fatalf("Insert = %+v; want the stored row with its serial id and created_at", u)
	}
	o, err := orderFactory.Insert(ctx, db, func(o *OrderRow) { o.UserID = u.ID })
	if err != nil || o.UserID != u.ID || o.Total != 100 {
		t.Fatalf("an order of the user = %+v, %v", o, err)
	}
	_, err = orderFactory.Insert(ctx, db, func(o *OrderRow) { o.UserID = -1 })
	var ce *ConstraintError
	if !errors.As(err, &ce) || ce.Kind != KindForeignKey {
		t.Fatalf("an order of no user = %v; want the table's foreign key error", err)
	}
}

var orderFactory = NewFactory(orders, func(n int) OrderRow { return OrderRow{Total: 100} })

func TestAFactoryThatBuildsTheSameUniqueValueTwiceFailsWithTheTablesUniqueError(t *testing.T) {
	t.Parallel()
	db := open(t)
	f := NewFactory(users, func(n int) User { return User{Email: "same@x", Name: "S"} })
	if _, err := f.Insert(ctx, db); err != nil {
		t.Fatal(err)
	}
	err := WithTx(ctx, db, TxOptions{}, func(tx Tx) error { _, err := f.Insert(ctx, tx); return err })
	var ce *ConstraintError
	if !errors.As(err, &ce) || ce.Kind != KindUnique {
		t.Fatalf("a second row with the same email = %v; want a KindUnique", err)
	}
}

func TestAFactoryRefusesANilTableBuildAndOverrideNamingTheLine(t *testing.T) {
	t.Parallel()
	for name, fn := range map[string]func(){
		"a nil table": func() { NewFactory[User](nil, func(int) User { return User{} }) },
		"a nil build": func() { NewFactory(users, nil) },
		"a nil override": func() {
			NewFactory(users, func(int) User { return User{} }).Make(func(*User) {}, nil)
		},
	} {
		func() {
			defer func() {
				p := recover()
				if p == nil || !strings.Contains(fmt.Sprint(p), "seed_test.go:") && !strings.Contains(fmt.Sprint(p), "sqlite.NewFactory[sqlite.User]") {
					t.Errorf("%s: panic = %v; want one naming the factory and the line", name, p)
				}
			}()
			fn()
		}()
	}
}
