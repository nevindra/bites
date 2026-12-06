package sqlite

import (
	"context"
	"fmt"
	"sync/atomic"
)

// Factory makes valid rows of T with defaults, for a test or a seed. Make one with NewFactory at
// package level; its zero value is not usable. It is safe for concurrent use.
type Factory[T any] struct {
	where string
	table *Table[T]
	build func(n int) T
	seq   atomic.Int64
}

// NewFactory declares the rows of table that build makes, at package level, in the test or seed
// file that uses it:
//
//	var userFactory = sqlite.NewFactory(users, func(n int) User {
//		return User{Email: fmt.Sprintf("user%d@example.test", n), Name: "User " + strconv.Itoa(n)}
//	})
//
//	u, err := userFactory.Insert(ctx, db)                                         // the defaults
//	admin, err := userFactory.Insert(ctx, db, func(u *User) { u.Role = "admin" }) // one field changed
//
// build is given n, which is 1 for the first row the factory makes and one more for each next, so
// a column that is unique (an email) is written with it. build sets every field the table needs
// and leaves a field tagged default at its zero value, so the column's default applies. A row of
// another table that this row refers to is made first and given by an override
// (func(o *Order) { o.UserID = u.ID }), which keeps each factory about one table. It panics,
// naming the line, for a nil table or build.
func NewFactory[T any](table *Table[T], build func(n int) T) *Factory[T] {
	where := callerWhere() + " sqlite.NewFactory[" + typeName[T]() + "]"
	if table == nil || build == nil {
		panic(fmt.Errorf("%s: give the table the rows are inserted into and the function that builds a row from its number", where))
	}
	return &Factory[T]{where: where, table: table, build: build}
}

// Make returns a new row of the factory's defaults, with each override applied in order, without
// touching the database; Insert is Make followed by the table's Insert. It panics, naming the
// factory, for a nil override.
func (f *Factory[T]) Make(overrides ...func(*T)) T {
	v := f.build(int(f.seq.Add(1)))
	for i, o := range overrides {
		if o == nil {
			panic(fmt.Errorf("sqlite: %s: override %d of %d is nil: pass func(v *T) { v.Field = ... }, or leave it out", f.where, i+1, len(overrides)))
		}
		o(&v)
	}
	return v
}

// Insert makes a row as Make does and inserts it with the table's Insert, so a field tagged
// default is left to the database, and returns the row as stored. A broken constraint is the
// table's *ConstraintError: a unique column the build wrote the same twice is a KindUnique.
func (f *Factory[T]) Insert(ctx context.Context, db DB, overrides ...func(*T)) (T, error) {
	return f.table.Insert(ctx, db, f.Make(overrides...))
}
