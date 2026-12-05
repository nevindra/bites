// Command pg-column-origin asks Postgres to describe statements (the Parse and Describe that
// pg.Pool.Check runs) and prints, for each result column, the table OID and attribute number
// Postgres reports as its origin. It answers whether pg can map a described column back to a
// table column through a subquery (the Feed and Page wrappers), joins, views, CTEs and
// expressions. Run: BITES_PG_URL=postgres://... go run .
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/jackc/pgx/v5"
)

func main() {
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, os.Getenv("BITES_PG_URL"))
	if err != nil {
		panic(err)
	}
	defer conn.Close(ctx)
	tx, err := conn.Begin(ctx)
	if err != nil {
		panic(err)
	}
	defer tx.Rollback(ctx)
	for _, s := range []string{
		`CREATE TEMP TABLE o (id bigint PRIMARY KEY, user_id bigint NOT NULL, created_at timestamptz NOT NULL, note text)`,
		`CREATE TEMP TABLE l (id bigint PRIMARY KEY, order_id bigint NOT NULL REFERENCES o, sku text NOT NULL)`,
		`CREATE TEMP VIEW ov AS SELECT id, user_id FROM o`,
	} {
		if _, err := tx.Exec(ctx, s); err != nil {
			panic(err)
		}
	}
	cases := []string{
		`SELECT id, created_at FROM o WHERE user_id = $1`,
		`SELECT q.* FROM (SELECT id, created_at FROM o WHERE user_id = $1) AS q ORDER BY created_at, id LIMIT $2`,
		`SELECT q.*, count(*) OVER () AS bites_total FROM (SELECT id, created_at FROM o) AS q ORDER BY id LIMIT $1 OFFSET $2`,
		`SELECT o.id, l.sku FROM o JOIN l ON l.order_id = o.id`,
		`SELECT o.id, l.sku FROM o LEFT JOIN l ON l.order_id = o.id`,
		`SELECT id, user_id FROM ov`,
		`WITH c AS (SELECT id, note FROM o) SELECT id, note FROM c`,
		`SELECT id + 0 AS id, count(*) AS n, coalesce(note, '') AS note FROM o GROUP BY id`,
		`SELECT id, order_id, sku FROM l WHERE order_id = ANY($1)`,
		`SELECT id, order_id FROM l WHERE order_id = ANY($1) AND sku = $2`,
		`SELECT user_id, count(*) AS n FROM o GROUP BY ROLLUP (user_id)`,
		`SELECT user_id, created_at FROM o GROUP BY GROUPING SETS ((user_id), (created_at))`,
	}
	for _, sql := range cases {
		d, err := tx.Conn().PgConn().Prepare(ctx, "", sql, nil)
		if err != nil {
			fmt.Printf("%s\n  error: %v\n", sql, err)
			continue
		}
		fmt.Printf("%s\n  params:", sql)
		for _, p := range d.ParamOIDs {
			t, _ := conn.TypeMap().TypeForOID(p)
			name := fmt.Sprint(p)
			if t != nil {
				name = t.Name
			}
			fmt.Printf(" %s", name)
		}
		fmt.Println()
		for _, f := range d.Fields {
			var origin string
			if f.TableOID != 0 {
				_ = tx.QueryRow(ctx, `SELECT c.relname || '.' || a.attname || CASE WHEN a.attnotnull THEN ' NOT NULL' ELSE '' END FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid WHERE a.attrelid = $1 AND a.attnum = $2`, f.TableOID, f.TableAttributeNumber).Scan(&origin)
			}
			fmt.Printf("  %-12s table=%d attnum=%d origin=%q\n", f.Name, f.TableOID, f.TableAttributeNumber, origin)
		}
	}
}
