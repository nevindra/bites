// Package store is what the Stores of pg/session, pg/ratelimit, pg/idempotency and pg/cache share
// at construction and at start: the typed-nil guard and the check of their own tables. It is internal
// so that no application can reach it.
package store

import (
	"context"
	"fmt"
	"reflect"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/nevindra/bites/migrate"
)

// TableSpec names a table and the required columns CheckExternal verifies on it.
type TableSpec struct {
	Name    string
	Columns []string
}

// Querier is the one method Check reads through, which every DB of the Stores has.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// NilPointer reports whether v is a nil pointer held in an interface, which is not == nil.
func NilPointer(v any) bool {
	r := reflect.ValueOf(v)
	return r.Kind() == reflect.Pointer && r.IsNil()
}

// $1 is migrate.Table and $2 the Store's table, both looked up in current_schema() only, the schema
// pg/migrate makes them in, so a table of the same name further down the search_path does not stand
// in. quote_ident of a NULL schema (an empty search_path) is NULL, which to_regclass answers NULL.
const qTables = `SELECT coalesce(current_schema(), ''),
	to_regclass(quote_ident(current_schema()) || '.' || quote_ident($1::text)) IS NOT NULL,
	to_regclass(quote_ident(current_schema()) || '.' || quote_ident($2::text)) IS NOT NULL`

// qExternalTable resolves $1 on the current search_path (matching unqualified queries) and lists
// every required column of $2 that is absent or dropped from pg_attribute.
const qExternalTable = `WITH rel AS (
	SELECT to_regclass(quote_ident($1::text)) AS oid
)
SELECT
	rel.oid IS NOT NULL,
	coalesce(
		(SELECT array_agg(u.col ORDER BY u.ord)
		 FROM unnest($2::text[]) WITH ORDINALITY AS u(col, ord)
		 WHERE NOT EXISTS (
			SELECT 1 FROM pg_attribute a
			WHERE a.attrelid = rel.oid
			  AND a.attname = u.col
			  AND a.attnum > 0
			  AND NOT a.attisdropped
		 )),
		'{}'::text[]
	)
FROM rel`

// Check is a Store's check at start: the schema version of set recorded in migrate.Table of the
// current schema is at least set.Version(), and table is there beside it. The error names pkg, such
// as "pg/session", and says what to change.
func Check(ctx context.Context, db Querier, pkg string, set migrate.Set, table string) error {
	var (
		schema        string
		recorded, own bool
	)
	if err := db.QueryRow(ctx, qTables, migrate.Table, table).Scan(&schema, &recorded, &own); err != nil {
		return fmt.Errorf("%s: read the schema version of %s: %w", pkg, table, err)
	}
	v := 0
	if recorded {
		if err := db.QueryRow(ctx, `SELECT coalesce(max(version), 0) FROM `+migrate.Table+` WHERE set_name = $1`, set.Name).Scan(&v); err != nil {
			return fmt.Errorf("%s: read the schema version of %s: %w", pkg, table, err)
		}
	}
	if err := set.Behind(v); err != nil {
		return fmt.Errorf("%s: %w", pkg, err)
	}
	if !own {
		return fmt.Errorf("%s: the table %s is not in the schema %q, though %s records set %q at version %d: it was dropped, or the search_path changed; make the search_path start with the schema that holds the table, or delete the rows of set %q from %s so the app makes it again at start", pkg, table, schema, migrate.Table, set.Name, v, set.Name, migrate.Table)
	}
	return nil
}

// CheckExternal verifies that every table in tables exists on the current search_path and has every
// required column, without reading migrate.Table. It is used when a store is configured with
// ExternalSchema: true so a missing table or column still fails fast at start with an actionable
// error naming pkg, the table and the missing columns.
func CheckExternal(ctx context.Context, db Querier, pkg string, tables ...TableSpec) error {
	for _, tbl := range tables {
		var (
			exists  bool
			missing []string
		)
		if err := db.QueryRow(ctx, qExternalTable, tbl.Name, tbl.Columns).Scan(&exists, &missing); err != nil {
			return fmt.Errorf("%s: verify external schema of table %q: %w", pkg, tbl.Name, err)
		}
		if !exists {
			return fmt.Errorf("%s: ExternalSchema is true, but table %q does not exist on the current search_path: apply the DDL from %s.Migrations() with your external migration tool before starting the app", pkg, tbl.Name, pkg)
		}
		if len(missing) > 0 {
			return fmt.Errorf("%s: ExternalSchema is true, but table %q is missing required column(s) %s: update your external migrations to match %s.Migrations()", pkg, tbl.Name, strings.Join(missing, ", "), pkg)
		}
	}
	return nil
}
