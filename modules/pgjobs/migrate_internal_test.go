package pgjobs

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nevindra/bites/migrate"
)

// ApplyForTest applies c's Migrations as pgmigrate.Run does (the same lock, table and record),
// so the tests need no requirement on pgmigrate in this module's go.mod.
var ApplyForTest = applyForTest

// DropForTest removes c's tables and the record of its Set.
var DropForTest = dropForTest

func applyForTest(ctx context.Context, pool *pgxpool.Pool, s migrate.Set) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	for _, q := range []string{
		`SELECT pg_advisory_xact_lock(hashtextextended('bites/pgmigrate', 0))`,
		`CREATE TABLE IF NOT EXISTS ` + migrate.Table + ` (set_name text NOT NULL, version integer NOT NULL, checksum text NOT NULL, applied_at timestamptz NOT NULL DEFAULT now(), PRIMARY KEY (set_name, version))`,
	} {
		if _, err := tx.Exec(ctx, q); err != nil {
			return err
		}
	}
	var at int
	if err := tx.QueryRow(ctx, `SELECT coalesce(max(version), 0) FROM `+migrate.Table+` WHERE set_name = $1`, s.Name).Scan(&at); err != nil {
		return err
	}
	for _, m := range s.Migrations[at:] {
		if _, err := tx.Exec(ctx, m.SQL); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO `+migrate.Table+` (set_name, version, checksum) VALUES ($1, $2, $3)`, s.Name, m.Version, m.Checksum()); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func dropForTest(pool *pgxpool.Pool, table string) {
	ctx := context.Background()
	pool.Exec(ctx, `DROP TABLE IF EXISTS "`+table+`", "`+table+`_periodic", "`+table+`_migrations", "`+table+`_queues"`)
	pool.Exec(ctx, `DELETE FROM `+migrate.Table+` WHERE set_name = $1`, "pgjobs/"+table)
}
