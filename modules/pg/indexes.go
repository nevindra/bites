package pg

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// ordered is a declaration read in an order an index should serve: a Feed, and each sort of a
// SortedFeed, which is a Feed of its own.
type ordered interface {
	declaredAt() string
	indexOrder() (sql string, o Order)
}

func (f *Feed[T]) indexOrder() (string, Order) { return f.first, f.order }

// CheckIndexes holds every declared Feed, and every sort of a SortedFeed, to an index that serves
// its order, and returns one error listing each that has none, with the line that declared it and
// the CREATE INDEX to add, or nil when every one has (ADR 0099). A Feed reads a page as "the next
// rows after the cursor in this order", which Postgres answers from an index by reading only the
// page; without one it reads and sorts every row the WHERE matches for each page, which is fast on
// a laptop's ten rows and slow on a table that grows.
//
// An order is served by a valid btree index of its table whose key columns hold the order's
// columns next to each other, in the order's order and in one direction (an index can be read
// backwards, so one index serves Asc and Desc): (created_at, id) is served by an index on
// (created_at, id) and by one on (user_id, created_at, id), the second being the one a feed
// WHERE user_id = $1 wants. A key column with NULLS FIRST while ascending (or NULLS LAST while
// descending), an operator class other than the type's default (text_pattern_ops) or a collation
// other than the column's does not count, since Postgres sorts past it. A partial index does not count, since it covers only rows matching its predicate. What cannot be checked is skipped: an order
// column that is an expression, comes from a view, or comes from another table than the rest of
// the order. A Page is not checked, since its total counts every matching row whatever the index.
//
// pgtest.Check runs it in the tests and the generated application's check command before a deploy;
// Pool.Check does not, so a missing index never stops an app from starting. It prepares each
// Feed in a transaction rolled back after it, as Check does, and a statement that does not
// prepare is left to Check, which reports it.
func CheckIndexes(ctx context.Context, db DB) error {
	if db == nil {
		return errors.New("pg: checking the indexes: the DB is nil: give the pool")
	}
	mine, _ := databaseOf(db)
	registry.mu.Lock()
	var list []ordered
	for _, d := range registry.list {
		if o, ok := d.(ordered); ok && d.forDatabase() == mine {
			list = append(list, o)
		}
	}
	registry.mu.Unlock()
	var problems []string
	said := map[string]bool{} // a SortedFeed's name and -name want the same index: one line
	for _, d := range list {
		sql, o := d.indexOrder()
		p, table, err := orderIndexProblem(ctx, db, sql, o)
		if err != nil {
			return fmt.Errorf("pg: checking the index of %s: %w", d.declaredAt(), err)
		}
		if p == "" {
			continue
		}
		base, _, _ := strings.Cut(d.declaredAt(), " sort ")
		if key := base + "|" + table + "|" + strings.Join(o.cols, ","); !said[key] {
			said[key] = true
			problems = append(problems, d.declaredAt()+": "+p)
		}
	}
	if len(problems) == 0 {
		return nil
	}
	head := fmt.Sprintf("%d Feeds have no index that serves their order", len(problems))
	if len(problems) == 1 {
		head = "1 Feed has no index that serves its order"
	}
	return fmt.Errorf("pg: %s:\n\t%s", head, strings.Join(problems, "\n\t"))
}

// orderIndexProblem prepares sql, finds the table its order columns come from and returns what is
// wrong when none of that table's indexes serves o, with the table; "" when one does or it cannot
// be checked.
func orderIndexProblem(ctx context.Context, db DB, sql string, o Order) (problem, table string, err error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return "", "", err
	}
	defer func() {
		c, cancel := cleanupCtx(ctx)
		defer cancel()
		tx.Rollback(c)
	}()
	desc, err := tx.Conn().PgConn().Prepare(ctx, "", sql, nil)
	if err != nil {
		return "", "", nil // Check reports a statement that does not prepare
	}
	origin := map[string][2]uint32{}
	for _, f := range desc.Fields {
		origin[f.Name] = [2]uint32{f.TableOID, uint32(f.TableAttributeNumber)}
	}
	var oid uint32
	atts := make([]int16, len(o.cols))
	for i, c := range o.cols {
		g := origin[c]
		if g[0] == 0 || (oid != 0 && g[0] != oid) {
			return "", "", nil // an expression, or columns of several tables: not checked
		}
		oid, atts[i] = g[0], int16(g[1])
	}
	var kind string
	if err := tx.QueryRow(ctx, `SELECT c.oid::regclass::text, c.relkind::text FROM pg_class c WHERE c.oid = $1`, oid).Scan(&table, &kind); err != nil {
		return "", "", err
	}
	if kind != "r" && kind != "p" {
		return "", "", nil // a view has no index of its own
	}
	// A key column whose operator class is not the type's default (text_pattern_ops) or whose
	// collation is not the column's does not hold the column's order, so it is read as 0, the number
	// of an expression. oidvector and int2vector count from 0.
	rows, err := tx.Query(ctx, `SELECT ARRAY(SELECT CASE WHEN oc.opcdefault AND i.indcollation[n-1] = a.attcollation THEN i.indkey[n-1] ELSE 0 END
			FROM generate_series(1, i.indnkeyatts) n
			JOIN pg_opclass oc ON oc.oid = i.indclass[n-1]
			LEFT JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = i.indkey[n-1]
			ORDER BY n)::int2[], i.indoption::int2[]
		FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid JOIN pg_am am ON am.oid = c.relam
		WHERE i.indrelid = $1 AND i.indisvalid AND i.indpred IS NULL AND am.amname = 'btree'`, oid)
	if err != nil {
		return "", "", err
	}
	defer rows.Close()
	for rows.Next() {
		var keys, opts []int16
		if err := rows.Scan(&keys, &opts); err != nil {
			return "", "", err
		}
		if serves(keys, opts, atts) {
			return "", "", nil
		}
	}
	if err := rows.Err(); err != nil {
		return "", "", err
	}
	cols := strings.Join(o.cols, ", ")
	dir := "ascending"
	if o.desc {
		dir = "descending"
	}
	idx := indexName(table, o.cols)
	return fmt.Sprintf("orders the rows of %s by (%s) %s, and no index of %s holds those columns in that order, so every page reads and sorts every row its WHERE matches: add a migration whose first line is -- bites:no-transaction and whose one statement is CREATE INDEX CONCURRENTLY IF NOT EXISTS %s ON %s (%s) (a plain CREATE INDEX blocks writes to the table while it builds), with first any column the WHERE compares with = to a parameter (ON %s (user_id, %s) for WHERE user_id = $1)", table, cols, dir, table, idx, table, cols, table, cols), table, nil
}

// serves reports whether an index whose key columns are keys (attribute numbers, 0 for one that
// does not hold its column's order) with the options opts (bit 1 DESC, bit 2 NULLS FIRST) holds atts
// next to each other in that order, all in one direction with the NULLS that direction has by
// default: ascending NULLS LAST or descending NULLS FIRST, the two readings of one index. Postgres
// sorts for any other, even over NOT NULL columns.
func serves(keys, opts []int16, atts []int16) bool {
	for start := 0; start+len(atts) <= len(keys); start++ {
		ok := true
		for i, a := range atts {
			if keys[start+i] != a || opts[start+i]&3 != opts[start]&3 || opts[start]&3 != 0 && opts[start]&3 != 3 {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

// indexName is a name for the index CheckIndexes advises on table over cols: the table's own name
// (without schema or quotes), the columns and _idx, lower case, with every other character an
// underscore. IF NOT EXISTS needs a name.
func indexName(table string, cols []string) string {
	if i := strings.LastIndexByte(table, '.'); i >= 0 {
		table = table[i+1:]
	}
	var b strings.Builder
	for _, part := range append([]string{table}, append(cols, "idx")...) {
		for _, r := range strings.ToLower(part) {
			if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' {
				b.WriteRune(r)
			} else if r != '"' {
				b.WriteByte('_')
			}
		}
		b.WriteByte('_')
	}
	return strings.TrimSuffix(b.String(), "_")
}
