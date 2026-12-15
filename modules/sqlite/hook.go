package sqlite

import (
	"context"
	"fmt"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/migrate"
	"github.com/nevindra/bites/modules/sqlite/internal/hook"
)

func init() {
	hook.Isolate = func(pool any) {
		if p, ok := pool.(*Pool); ok {
			pools.mu.Lock()
			p.test = true
			pools.mu.Unlock()
		}
	}
	hook.DatabaseOf = func(db any) any {
		d, _ := db.(DB)
		at, _ := databaseOf(d)
		return at
	}
	hook.Target = func(db any) bites.Migrator {
		d, _ := db.(DB)
		for {
			o, ok := observedOf(d)
			if !ok {
				break
			}
			d = o.DB
		}
		if p, ok := d.(*Pool); ok && p != nil && p.database != nil {
			return p
		}
		return nil
	}
	hook.Decls = func(ctx context.Context, db any) error {
		d, ok := db.(DB)
		if !ok {
			return fmt.Errorf("sqlite: checking the declarations: %T is not a sqlite.DB: give the pool or the transaction of sqlitetest.Begin", db)
		}
		return checkDecls(ctx, d)
	}
	hook.Migrate = func(ctx context.Context, db any, sets []migrate.Set) error {
		d, ok := db.(DB)
		if !ok {
			return fmt.Errorf("sqlite: migrate: %T is not a sqlite.DB: give the pool of sqlitetest.Open", db)
		}
		if err := checkDB(d, "migrate"); err != nil {
			return err
		}
		return runMigrations(ctx, d, sets)
	}
}
