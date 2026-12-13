package sqlite

import (
	"context"
	"errors"
	"fmt"
	"strings"

	msqlite "modernc.org/sqlite"
)

// ordered is a declaration read in an order an index should serve: a Feed, and each sort of a
// SortedFeed, which is a Feed of its own.
type ordered interface {
	declaredAt() string
	indexOrder() (sqls []string, o Order)
}

func (f *Feed[T]) indexOrder() ([]string, Order) { return []string{f.first, f.after}, f.order }

// CheckIndexes holds every declared Feed, and every sort of a SortedFeed, to an index that serves
// its order, and returns one error listing each that has none, with the line that declared it and
// the CREATE INDEX to add, or nil when every one has (ADR 0122). A Feed reads a page as "the next
// rows after the cursor in this order", which SQLite answers from an index by reading only the
// page; without one it reads and sorts every row the WHERE matches for each page, which is fast on
// a laptop's ten rows and slow on a table that grows.
//
// It asks SQLite itself: EXPLAIN QUERY PLAN of the Feed's first page and of a page after a
// cursor, and a plan that sorts in a temporary b-tree (USE TEMP B-TREE FOR ORDER BY) has no index
// that serves the order. An index on (created_at, id), or on (user_id, created_at, id) for a feed
// WHERE user_id = $1, serves Desc("created_at", "id"), since SQLite reads an index backwards. A
// Page is not checked, since its total counts every matching row whatever the index.
//
// sqlitetest.Check runs it in the tests; Pool.Check does not, so a missing index never stops an app
// from starting. A statement that does not prepare is left to Check, which reports it. db is the
// pool, a transaction of it, or either wrapped by Observe.
func CheckIndexes(ctx context.Context, db DB) error {
	if err := checkDB(db, "checking the indexes"); err != nil {
		return err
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
		sqls, o := d.indexOrder()
		p, table, err := orderIndexProblem(ctx, db, sqls, o)
		if err != nil {
			return fmt.Errorf("sqlite: checking the index of %s: %w", d.declaredAt(), err)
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
	return fmt.Errorf("sqlite: %s:\n\t%s", head, strings.Join(problems, "\n\t"))
}

// orderIndexProblem asks SQLite for the plan of each of sqls and returns what is wrong when one
// sorts its rows in a temporary b-tree, with the table the order's columns come from; "" when
// every plan reads the rows in order, or a statement does not prepare.
func orderIndexProblem(ctx context.Context, db DB, sqls []string, o Order) (problem, table string, err error) {
	sorts := false
	for _, sql := range sqls {
		s, ok, err := sortsInTemp(ctx, db, sql)
		if err != nil {
			return "", "", err
		}
		if !ok {
			return "", "", nil // Check reports a statement that does not prepare
		}
		sorts = sorts || s
	}
	if !sorts {
		return "", "", nil
	}
	cols, _, err := describe(ctx, db, sqls[0])
	if err != nil {
		return "", "", err
	}
	for _, c := range cols {
		for _, oc := range o.cols {
			if c.name == oc && c.table != "" {
				table = c.table
			}
		}
	}
	on := table
	if on == "" {
		on = "the table its order's columns come from"
	}
	list := strings.Join(o.cols, ", ")
	dir := "ascending"
	if o.desc {
		dir = "descending"
	}
	return fmt.Sprintf("orders the rows of %s by (%s) %s, and SQLite's plan sorts them in a temporary b-tree (USE TEMP B-TREE FOR ORDER BY), so every page reads and sorts every row its WHERE matches: add CREATE INDEX %s_%s ON %s (%s) in a migration, with first any column the WHERE compares with = to a parameter (CREATE INDEX ... ON %s (user_id, %s) for WHERE user_id = $1)", on, list, dir, indexName(table), strings.Join(o.cols, "_"), on, list, on, list), table, nil
}

func indexName(table string) string {
	if table == "" {
		return "t"
	}
	return table
}

// sortsInTemp reports whether SQLite's plan for sql sorts in a temporary b-tree for its ORDER BY;
// ok is false when the statement does not prepare, which is Pool.Check's to say. A database that
// fails or a ctx that ends is err. Every placeholder is bound NULL, which the plan does not depend
// on.
func sortsInTemp(ctx context.Context, db DB, sql string) (sorts, ok bool, err error) {
	args := make([]any, readSQL(sql).params)
	rows, err := db.QueryContext(ctx, "EXPLAIN QUERY PLAN "+sql, args...)
	if err != nil {
		return false, false, unlessRefused(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, parent, unused int64
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			return false, false, err
		}
		if strings.Contains(detail, "TEMP B-TREE") && strings.Contains(detail, "ORDER BY") {
			sorts = true
		}
	}
	if err := rows.Err(); err != nil {
		return false, false, unlessRefused(err)
	}
	return sorts, true, nil
}

// unlessRefused is nil for SQLite refusing a statement (SQLITE_ERROR: a table it does not have, a
// syntax error), and err for anything else.
func unlessRefused(err error) error {
	var se *msqlite.Error
	if errors.As(err, &se) && se.Code()&0xff == 1 {
		return nil
	}
	return err
}
