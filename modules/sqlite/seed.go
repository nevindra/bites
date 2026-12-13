package sqlite

import (
	"context"
	"fmt"
	"reflect"
	"runtime"
)

// SeedFunc is one seed: a function that writes rows through declared statements and tables, in
// the transaction Seed gives it. It must be safe to run again, which the statements it runs make
// so: INSERT ... ON CONFLICT DO NOTHING, or a lookup before the insert.
type SeedFunc func(ctx context.Context, tx DB) error

// Seed runs the seeds in the order given, all in one transaction (a savepoint when db is one), so
// a seed that fails leaves none of them applied, and the error names the seed by its function:
//
//	func seedPlans(ctx context.Context, tx sqlite.DB) error {
//		_, err := insertPlan.Exec(ctx, tx, "free", 0) // INSERT ... ON CONFLICT (code) DO NOTHING
//		return err
//	}
//
//	err := sqlite.Seed(ctx, pool, seedPlans, seedAdmin)
//
// Seed is the one way to load the data a development database or a test starts from, and it is a
// function the application calls, from a main of its own (cmd/seed) that a production image does
// not build, or behind a flag of its main: bites has no notion of an environment, so nothing here
// can know it is run against production, and what protects it is that a seed is safe to run again
// (sqlitetest.CheckSeed holds a seed to that). Run it after the migrations. It returns an error
// without running anything for a nil db, no seed and a nil seed.
func Seed(ctx context.Context, db DB, seeds ...SeedFunc) error {
	where := callerWhere() + " sqlite.Seed"
	if db == nil {
		return fmt.Errorf("sqlite: %s: the DB is nil: give the pool", where)
	}
	if len(seeds) == 0 {
		return fmt.Errorf("sqlite: %s: no seed was given: pass the functions that write the rows, in the order they run", where)
	}
	for i, s := range seeds {
		if s == nil {
			return fmt.Errorf("sqlite: %s: seed %d of %d is nil: pass the function that writes the rows", where, i+1, len(seeds))
		}
	}
	return WithTx(ctx, db, TxOptions{}, func(tx Tx) error {
		for i, s := range seeds {
			if err := s(ctx, tx); err != nil {
				return fmt.Errorf("sqlite: %s: seed %d of %d (%s) failed, and none of them was applied: %w", where, i+1, len(seeds), seedName(s), err)
			}
		}
		return nil
	})
}

func seedName(s SeedFunc) string {
	if f := runtime.FuncForPC(reflect.ValueOf(s).Pointer()); f != nil {
		return f.Name()
	}
	return "unnamed"
}
